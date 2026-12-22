package integration_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestManagerStopEndsTheAcceptanceAskUnderWay: a manager stopped while a deployed task's "Please verify" ask waits on
// the model (askAcceptance, run by Judging.Go) ends the model call with the stop, well inside its drain, and keeps no
// ask and no verified stage after it.
func TestManagerStopEndsTheAcceptanceAskUnderWay(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r3acc-parent", "01a27901-r3acc-peer"
	s0, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"deployed"}`, nil, parentID, peerID)
	s0.Close()

	// A bound PR on the task's stage: a "deployed" reply moves it to deploy and asks for the check.
	if err := database.PutSetting(t.Context(), db.TodoStagesKey, map[string]any{
		todoID: map[string]any{"stage": "merge", "pr": "https://github.com/org/repo/pull/42"},
	}); err != nil {
		t.Fatalf("seed todo_stages: %v", err)
	}
	s := restartOnStore(t, hub, database)

	entered, releaseCh := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		if strings.Contains(body, "verdict") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": []any{map[string]any{"type": "text", "text": `{"verdict":"done","reason":"deployed"}`}}, "stop_reason": "end_turn",
			})
			return
		}
		if strings.Contains(body, "Deployed to production") {
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-releaseCh:
			case <-r.Context().Done():
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": []any{map[string]any{"type": "text", "text": `{"changed":"Deployed PR 42","how":"Check live"}`}}, "stop_reason": "end_turn",
		})
	}))
	t.Cleanup(srv.Close)
	hub.resumeFakeHub.mu.Lock()
	hub.hello.Models.AI.BaseURL = srv.URL
	hub.resumeFakeHub.mu.Unlock()

	stopMgr, stopped, _ := startBusHubRun(t, s, helloHub(t))

	// A round ending with a deployed reply: the acceptance ask runs (judging.Go) and asks the model for its lines.
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Parent", proto.StatusWorking, proto.StateWorking, now, 11)
	aWork := rr5Codex(peerID, "box", "Peer", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork, aWork)
	rr5NodeSessions(s, "box", pWork, aWork)
	s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

	doneAt := now.Add(20 * time.Millisecond)
	reply := "Deployed to production and ready."
	hub.setItems(parentID, closedCodexItems(doneAt, "r3acc-parent", reply)...)
	hub.setItems(peerID, closedCodexItems(doneAt, "r3acc-peer", reply)...)
	pDone := exitedRow("box", parentID, "Parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, doneAt, 21)
	aDone := exitedRow("box", peerID, "Peer", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, doneAt, 21)
	hub.setSessions("box", pDone, aDone)
	rr5NodeSessions(s, "box", pDone, aDone)
	s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

	waitChan(t, "the acceptance ask's model call", 8*time.Second, entered)

	var beforeAsks map[string]json.RawMessage
	if ok, err := database.Setting(t.Context(), "assistant.acceptance", &beforeAsks); err == nil && ok && len(beforeAsks[todoID]) > 0 {
		t.Fatal("assistant.acceptance was already written before stop")
	}

	// The manager stops while the model call is held: the stop ends its context, so the call ends at once.
	stopAt := time.Now()
	stopMgr()
	waitChan(t, "BusHub.Run stop", 10*time.Second, stopped)
	elapsed := time.Since(stopAt)

	// The model answers only once BusHub.Run returned.
	release()
	wroteAfterStop := pollUntil(2*time.Second, func() bool {
		var asks map[string]json.RawMessage
		ok, err := database.Setting(t.Context(), "assistant.acceptance", &asks)
		return err == nil && ok && len(asks[todoID]) > 0
	})
	s.Close()

	if elapsed >= 3*time.Second {
		t.Errorf("shutdown drain overrun (%s >= 3s): the acceptance ask's model call outlived the stop", elapsed)
	}
	if wroteAfterStop {
		t.Errorf("the acceptance ask wrote assistant.acceptance after BusHub.Run stopped")
	}
	var stages map[string]struct {
		Stage    string `json:"stage"`
		Verified bool   `json:"verified"`
	}
	if ok, err := database.Setting(t.Context(), db.TodoStagesKey, &stages); err == nil && ok && stages[todoID].Verified {
		t.Errorf("the acceptance ask wrote the verified stage %q after BusHub.Run stopped", stages[todoID].Stage)
	}
}

// TestManagerStopEndsTheReviewEndUnderWay: a manager stopped while a running review's reviewer turn end reads the
// reviewer's transcript (autoReviewTurnEnded, task supervision's like the rest) writes no review state after the stop.
// Every read of the reviewer's transcript is held until then: the sweep's review watch reads it too, and would end the
// review before the stop when its read came first.
func TestManagerStopEndsTheReviewEndUnderWay(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, reviewerID := "01a27901-r3rev-parent", "01a27901-r3rev-reviewer"
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	baseHub := newRRHub(t, `{"verdict":"done","reason":"verified"}`)
	hub := &holdingHub{rrHub: baseHub}
	hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setSessions("box",
		rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t0, 10),
		rr5Codex(reviewerID, "box", "Reviewer", proto.StatusIdle, proto.StateIdle, t0, 10),
	)
	hub.setItems(parentID, closedCodexItems(t0, parentID+"-t0", "Done.")...)
	hub.setItems(reviewerID, closedCodexItems(t0, reviewerID+"-t0", "Clean review: no blocking issues found.")...)

	s1, _ := restartOnHoldingHub(t, hub, database)
	if _, err := runToolOn(t, s1, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Implement change",
		"task": map[string]any{"title": "AutoReview stop test", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	code, body := resumeHTTPJSON(t, s1, http.MethodGet, "/api/v1/todos", nil)
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &list) != nil || len(list.Todos) != 1 {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	todoID := list.Todos[0].ID
	s1.Close()

	// A running review of the task, on the ledger in the database.
	rows, err := database.ListTodoSupervision(t.Context())
	if err != nil {
		t.Fatalf("ListTodoSupervision: %v", err)
	}
	var target db.TodoSupervisionRow
	found := false
	for _, r := range rows {
		if r.TodoID == todoID {
			target = r
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("supervision row for %s not found", todoID)
	}
	now := time.Now().UTC()
	autoRevJSON, err := json.Marshal(map[string]any{
		"id":          "rv_r3test01",
		"state":       "running",
		"work":        t0.Format(time.RFC3339Nano),
		"round":       target.Round,
		"judged":      "done",
		"machine_id":  "box",
		"cwd":         "/home/u/work",
		"session_id":  reviewerID,
		"started_at":  now.Add(-5 * time.Second).Format(time.RFC3339Nano),
		"deadline_at": now.Add(10 * time.Minute).Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	target.AutoReview = autoRevJSON
	if err := database.PutTodoSupervision(t.Context(), target); err != nil {
		t.Fatalf("PutTodoSupervision: %v", err)
	}

	// The next manager, with the reviewer transcript's reads held.
	s2, _ := restartOnHoldingHub(t, hub, database)
	entered, release := hub.armHoldEvery(assistantwire.DeviceSessionItems, reviewerID)
	t.Cleanup(release)
	stopMgr, stopped, _ := startBusHubRun(t, s2, helloHub(t))

	s2.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: reviewerID})
	waitChan(t, "the reviewer transcript's read", 5*time.Second, entered)
	if state := readStaleTodo(t, s2, todoID).Supervision.State; state == "pending_review" {
		t.Fatal("pending_review already set before stop")
	}

	stopMgr()
	waitChan(t, "BusHub.Run stop", 8*time.Second, stopped)

	// The read ends only once BusHub.Run returned.
	release()
	wroteReview := pollUntil(1500*time.Millisecond, func() bool {
		curRows, err := database.ListTodoSupervision(t.Context())
		if err != nil {
			return false
		}
		for _, r := range curRows {
			if r.TodoID == todoID && r.State == "pending_review" {
				return true
			}
		}
		return false
	})
	s2.Close()
	if wroteReview {
		t.Fatalf("the review's end wrote Supervision.State=pending_review after BusHub.Run stopped")
	}
}

// TestStoppedManagerRefusesSendResultAndKeepsTheSuccessorsTurns: a send-result that reaches a manager stopped for good
// is refused (503) and writes nothing; least of all its turn ledger, read before its successor wrote its own turns.
func TestStoppedManagerRefusesSendResultAndKeepsTheSuccessorsTurns(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentA, peerA := "01a27901-r3sr-parentA", "01a27901-r3sr-peerA"
	parentB, peerB := "01a27901-r3sr-parentB", "01a27901-r3sr-peerB"
	s1, hub, database, todoA := ledgerTask(t, `{"verdict":"done","reason":"verified"}`, nil, parentA, peerA)
	stopMgr1, stopped1, _ := startBusHubRun(t, s1, helloHub(t))

	// A deferred result on task A under the first manager.
	ctx := t.Context()
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentA, "box", "ParentA", proto.StatusWorking, proto.StateWorking, now, 11)
	aWork := rr5Codex(peerA, "box", "PeerA", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork, aWork)
	rr5NodeSessions(s1, "box", pWork, aWork)
	s1.UserSpoke(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentA})
	s1.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentA})
	endRound(s1, hub, parentA, peerA, "r3sr-a", now)

	var resultID string
	if !pollUntil(5*time.Second, func() bool {
		report, _ := rr5RawTodo(t, s1, todoA)["result_report"].(map[string]any)
		resultID, _ = report["id"].(string)
		return hub.judgeCalls.Load() >= 1 && resultID != ""
	}) {
		t.Fatal("no deferred result created on todoA")
	}

	stopMgr1()
	waitChan(t, "the first manager's BusHub.Run stop", 5*time.Second, stopped1)

	// The successor on the same database: task B, and a turn of B on the ledger.
	tB := now.Add(time.Second)
	hub.setSessions("box",
		rr5Codex(parentA, "box", "ParentA", proto.StatusIdle, proto.StateIdle, tB, 25),
		rr5Codex(peerA, "box", "PeerA", proto.StatusIdle, proto.StateIdle, tB, 25),
		rr5Codex(parentB, "box", "ParentB", proto.StatusIdle, proto.StateIdle, tB, 10),
		rr5Codex(peerB, "box", "PeerB", proto.StatusIdle, proto.StateIdle, tB, 10),
	)
	hub.setItems(parentB, closedCodexItems(tB, parentB+"-t0", "Ready.")...)
	hub.setItems(peerB, closedCodexItems(tB, peerB+"-t0", "Ready.")...)

	s2 := restartOnStore(t, hub, database)
	stopMgr2, stopped2, _ := startBusHubRun(t, s2, helloHub(t))
	if _, err := runToolOn(t, s2, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentB, "text": "Work on B",
		"task": map[string]any{"title": "Successor task B", "done_when": []string{"done"}},
	}); err != nil {
		t.Fatalf("agent_send todoB: %v", err)
	}
	code, body := resumeHTTPJSON(t, s2, http.MethodGet, "/api/v1/todos", nil)
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &list) != nil {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var todoB string
	for _, item := range list.Todos {
		if item.ID != todoA {
			todoB = item.ID
			break
		}
	}
	if todoB == "" {
		t.Fatal("todoB not found")
	}
	if c, b := resumeHTTPJSON(t, s2, http.MethodPut, "/api/v1/todos/"+todoB+"/agents/box/"+peerB, nil); c != http.StatusOK {
		t.Fatalf("PUT peerB = %d: %s", c, b)
	}
	roundEnds(t, s2, hub, todoB, parentB, peerB, "r3sr-b", false)
	if !pollUntil(5*time.Second, func() bool {
		doc, ok := readTaskTurnsDoc(t, database)
		return ok && doc.Turns[todoB].Key != ""
	}) {
		t.Fatal("the successor never kept todoB's turn in assistant.task_turns")
	}

	// A late send-result for task A reaches the stopped first manager.
	srCode, srBody := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoA+"/send-result", map[string]any{"result_id": resultID})

	stopMgr2()
	waitChan(t, "the successor's BusHub.Run stop", 5*time.Second, stopped2)
	s2.Close()
	s1.Close()

	afterDoc, ok := readTaskTurnsDoc(t, database)
	if !ok {
		t.Fatal("no assistant.task_turns after send-result")
	}
	if afterDoc.Turns[todoB].Key == "" {
		t.Fatalf("the stopped first manager took send-result (HTTP %d: %s) and wrote over the successor's turn of %s in assistant.task_turns", srCode, string(srBody), todoB)
	}
	if srCode != http.StatusServiceUnavailable {
		t.Errorf("the stopped first manager answered send-result with HTTP %d, want 503", srCode)
	}
}

// holdingWaitsStore is a database whose read of the delayed waits after a claim was written (the one
// CompleteDelayedWait makes) is held until released (armAfterClaim), or until its context ends.
type holdingWaitsStore struct {
	*db.DB
	mu           sync.Mutex
	armOnClaim   bool
	holdNextRead bool
	entered      chan struct{}
	release      chan struct{}
}

func (s *holdingWaitsStore) armAfterClaim() (entered <-chan struct{}, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armOnClaim = true
	s.holdNextRead = false
	s.entered = make(chan struct{})
	s.release = make(chan struct{})
	rel := s.release
	var once sync.Once
	return s.entered, func() { once.Do(func() { close(rel) }) }
}

func (s *holdingWaitsStore) maybeArmOnWrite(key string, v any) {
	if key != schedule.DelayedWaitsKey {
		return
	}
	raw, _ := json.Marshal(v)
	if !strings.Contains(string(raw), `"claim":"`) {
		return
	}
	s.mu.Lock()
	if s.armOnClaim {
		s.armOnClaim = false
		s.holdNextRead = true
	}
	s.mu.Unlock()
}

func (s *holdingWaitsStore) CompareSetting(ctx context.Context, key string, expected int64, v any) (bool, error) {
	ok, err := s.DB.CompareSetting(ctx, key, expected, v)
	if err == nil && ok {
		s.maybeArmOnWrite(key, v)
	}
	return ok, err
}

func (s *holdingWaitsStore) PutSetting(ctx context.Context, key string, v any) error {
	err := s.DB.PutSetting(ctx, key, v)
	if err == nil {
		s.maybeArmOnWrite(key, v)
	}
	return err
}

func (s *holdingWaitsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	match := s.holdNextRead && key == schedule.DelayedWaitsKey
	var entered, release chan struct{}
	if match {
		s.holdNextRead = false
		entered, release = s.entered, s.release
	}
	s.mu.Unlock()
	if match {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return s.DB.Setting(ctx, key, out)
}

// TestManagerStopEndsTheReceiptRecheckUnderWay: a manager stopped while a receipt recheck it claimed finishes its
// delayed wait (completeReceiptRecheck, on the recheck's context) ends it with the stop: the drain waits for it, and
// the claimed wait is still there after BusHub.Run returned, left to the next service's recovery.
func TestManagerStopEndsTheReceiptRecheckUnderWay(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r3rcpt-parent", "01a27901-r3rcpt-peer"
	s1, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"verified"}`, nil, parentID, peerID)
	s1.Close()

	// A kept receipt recheck whose link no longer matches the task's agent: claimed, found not current, finished.
	waitID := "rcpt-r3test-stop"
	rec := schedule.ReceiptRecheckFor("box", parentID)
	rec.TodoID = todoID
	rec.LinkedAt = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	doc := schedule.DelayedWaitDoc{
		Revision: 1,
		Waits: []schedule.DelayedWait{
			{
				ID:      waitID,
				Kind:    schedule.DelayedReceiptRecheck,
				At:      time.Now().UTC().Add(50 * time.Millisecond),
				Receipt: rec,
			},
		},
	}
	if err := database.PutSetting(t.Context(), schedule.DelayedWaitsKey, doc); err != nil {
		t.Fatalf("seed delayed_waits: %v", err)
	}

	st2 := &holdingWaitsStore{DB: database}
	entered, release := st2.armAfterClaim()
	t.Cleanup(release)

	s2 := restartOnStore(t, hub, st2)
	stopMgr, stopped, _ := startBusHubRun(t, s2, helloHub(t))

	waitChan(t, "the recheck's finishing read", 8*time.Second, entered)

	var beforeDoc schedule.DelayedWaitDoc
	if ok, err := database.Setting(t.Context(), schedule.DelayedWaitsKey, &beforeDoc); err != nil || !ok || len(beforeDoc.Waits) != 1 {
		t.Fatalf("expected 1 claimed wait before stop, got ok=%v err=%v waits=%+v", ok, err, beforeDoc.Waits)
	}

	stopMgr()
	waitChan(t, "BusHub.Run stop", 8*time.Second, stopped)

	// The read ends only once BusHub.Run returned.
	release()
	deletedAfterStop := pollUntil(1500*time.Millisecond, func() bool {
		var afterDoc schedule.DelayedWaitDoc
		ok, err := database.Setting(t.Context(), schedule.DelayedWaitsKey, &afterDoc)
		return err == nil && ok && len(afterDoc.Waits) == 0
	})
	s2.Close()
	if deletedAfterStop {
		t.Fatalf("the receipt recheck removed its delayed wait %q after BusHub.Run stopped", waitID)
	}
}
