package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// gatedHub is rrHub whose watch checks exit with watchExit, and whose transcript read of a session can be held once
// (holdItems) so that concurrent link writes line up without waiting on a clock.
type gatedHub struct {
	*rrHub
	watchExit atomic.Int32
	mu        sync.Mutex
	holds     map[string]itemHold
}

type itemHold struct{ entered, release chan struct{} }

func newGatedHub(t *testing.T, judgeReply string) *gatedHub {
	t.Helper()
	h := &gatedHub{rrHub: newRRHub(t, judgeReply), holds: map[string]itemHold{}}
	h.watchExit.Store(1)
	return h
}

// holdItems holds the next transcript read of sid: entered closes as it starts, release lets it go on.
func (h *gatedHub) holdItems(sid string) (entered <-chan struct{}, release func()) {
	hold := itemHold{entered: make(chan struct{}), release: make(chan struct{})}
	h.mu.Lock()
	h.holds[sid] = hold
	h.mu.Unlock()
	var once sync.Once
	return hold.entered, func() { once.Do(func() { close(hold.release) }) }
}

func (h *gatedHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case proto.MethodWatchCheck:
		return json.Marshal(proto.RoutineCheckResult{ExitCode: int(h.watchExit.Load()), Summary: "observed",
			OutputHash: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"})
	case assistantwire.DeviceSessionItems:
		var args struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(raw, &args)
		h.mu.Lock()
		hold, held := h.holds[args.SessionID]
		delete(h.holds, args.SessionID)
		h.mu.Unlock()
		if held {
			close(hold.entered)
			select {
			case <-hold.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return h.rrHub.DeviceCall(ctx, p)
}

type gatedDevices struct {
	*rrDevices
	hub *gatedHub
}

func (d *gatedDevices) NodeAnnounced(string, string) bool { return true }

func (d *gatedDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: raw})
}

func newGatedService(t *testing.T, hub *gatedHub, st assistant.Store) *assistant.Service {
	t.Helper()
	base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: &gatedDevices{rrDevices: &rrDevices{settleIntegrationDevices: base, rr: hub.rrHub}, hub: hub},
		Store:   func() assistant.Store { return st },
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(s.Close)
	return s
}

// gatedTask is a database with main as main0001 (settings: more of them), a gated hub whose box has the live parent
// session and peers, each with a closed turn, and the task the parent was given; it gives the service, the hub, the
// database and the todo.
func gatedTask(t *testing.T, judgeReply string, st func(*db.DB) assistant.Store, settings map[string]any, parentID string, peers ...string) (*assistant.Service, *gatedHub, *db.DB, string) {
	t.Helper()
	database := openIsolatedManagerDB(t)
	conf := map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}
	for k, v := range settings {
		conf[k] = v
	}
	if err := database.PutSetting(t.Context(), "assistant", conf); err != nil {
		t.Fatal(err)
	}
	rr5BackdateLedger(t, database) // before the service reads it: a ledger written behind a live service is another service's
	hub := newGatedHub(t, judgeReply)
	hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	var rows []proto.Session
	for _, id := range append([]string{parentID}, peers...) {
		rows = append(rows, rr5Codex(id, "box", "Session "+id, proto.StatusIdle, proto.StateIdle, t0, 10))
		hub.setItems(id, closedCodexItems(t0, id+"-turn0", "Ready.")...)
	}
	hub.setSessions("box", rows...)
	store := assistant.Store(database)
	if st != nil {
		store = st(database)
	}
	s := newGatedService(t, hub, store)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Do the task",
		"task": map[string]any{"title": "Round close task", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &list) != nil || len(list.Todos) != 1 {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	return s, hub, database, list.Todos[0].ID
}

func reviewPendingAgain(s *assistant.Service, t *testing.T, todoID string) func() bool {
	return func() bool {
		cur := readStaleTodo(t, s, todoID)
		return cur.Supervision.State == "pending_review" && cur.Supervision.ResumedAt == nil
	}
}

// TestWatchWakeKeepsTheParkRoundStart: a park's watch that fires asks for the review again without opening a round, so
// the start read as the park opened its round still stands: the parent's next clean end, after the wake and next to an
// aborted child, is judged once.
func TestWatchWakeKeepsTheParkRoundStart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, childID := "01a27901-wake-parent", "01a27901-wake-child"
	s, hub, database, todoID := gatedTask(t, `{"verdict":"done","reason":"work verified"}`, nil,
		map[string]any{"park_watch_auto_approve": true}, parentID)

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 waits for review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "parked", "reason": "Wait for deploy", "until": "1h", "waiting_on": "external_event",
		"evidence": map[string]any{"kind": "watch", "target": "DEPLOY.md", "wake": "deploy finishes", "next_actor": "external",
			"watch": map[string]any{"machine": "box", "command": "stat -c %Y /tmp/deploy.md", "trigger": "exit_code",
				"exit_code": 0, "interval_s": 60, "timeout_s": 10}},
	}); err != nil {
		t.Fatalf("task_review(parked): %v (%s)", err, res)
	}
	waitSettleUntil(t, "parked", 3*time.Second, func() bool { return readStaleTodo(t, s, todoID).Supervision.State == "parked" })
	linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
	hub.setConnectedAt("box", time.Now().UTC())

	hub.watchExit.Store(0) // the watch fires: the task waits for its review again
	got := readStaleTodo(t, s, todoID)
	if got.Supervision == nil || len(got.Supervision.Reviews) == 0 {
		t.Fatalf("no park review: %+v", got.Supervision)
	}
	parkAt, err := time.Parse(time.RFC3339Nano, got.Supervision.Reviews[len(got.Supervision.Reviews)-1].At)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/check", map[string]any{
		"park_at": parkAt.UTC().Format(time.RFC3339Nano),
	}); code != http.StatusAccepted && code != http.StatusOK {
		t.Fatalf("POST watch/check = %d: %s", code, body)
	}
	waitSettleUntil(t, "the wake asks for the review again", 5*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	before := hub.judgeCalls.Load()

	// After the wake the parent ends a clean turn and exits; the child aborts.
	t3 := time.Now().UTC().Add(time.Second)
	t4 := t3.Add(time.Second)
	hub.setItems(childID, abortedCodexItems(t3, "wake-c2-abort", "Child aborted in round 2")...)
	hub.setItems(parentID, closedCodexItems(t4, "wake-p2", "Round 2 post-watch fix complete.")...)
	child := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t3, 8)
	parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t4, 21)
	hub.setSessions("box", child, parent)
	rr5NodeSessions(s, "box", child, parent)
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)

	ok := runLoopFor(t, s, 2*time.Second, func() bool { return hub.judgeCalls.Load()-before >= 1 && reviewPendingAgain(s, t, todoID)() })
	if judged := hub.judgeCalls.Load() - before; !ok || judged != 1 {
		cur := readStaleTodo(t, s, todoID)
		t.Fatalf("the parent's round 2 end after the wake was not judged once: judged=%d state=%q resumed=%v receipts=%+v",
			judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, readTodoReceipts(t, database, todoID))
	}
	if !strings.Contains(lastJudgeBody(hub.rrHub), "Round 2 post-watch fix complete") {
		t.Fatalf("judge did not see the parent's round 2 reply: %s", lastJudgeBody(hub.rrHub))
	}
	if err := acceptTask(t, s, todoID); err != nil {
		t.Fatalf("accept after round 2: %v", err)
	}
}

// TestConcurrentLinksKeepARelinkedStart: a link written while another link's start is being read, and a relink of the
// parent written while that Mark still waits, are each taken by a Mark that reads the task as it is: the parent's
// carried start stands, its round 2 end releases the aborted child, and the round is judged once.
func TestConcurrentLinksKeepARelinkedStart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peer0, peer1, childID := "01a27901-cl-parent", "01a27901-cl-peer0", "01a27901-cl-peer1", "01a27901-cl-child"
	s, hub, database, todoID := gatedTask(t, `{"verdict":"done","reason":"round 2 done"}`, nil, nil, parentID, peer0, peer1)
	ctx := t.Context()

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 waits for review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	reworkTask(t, s, todoID, "Fix round 2")
	linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
	hub.setConnectedAt("box", time.Now().UTC())
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool { return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil })
	before := hub.judgeCalls.Load()

	// The parent ends round 2 and exits while the child still works.
	t2 := time.Now().UTC()
	hub.setItems(parentID, closedCodexItems(t2, "cl-p2", "Round 2 parent finished cleanly.")...)
	parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t2, 21)
	working := proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
		IsSubagent: true, ParentSessionID: parentID, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t2, Rev: 7}
	p0 := rr5Codex(peer0, "box", "Session "+peer0, proto.StatusIdle, proto.StateIdle, t2.Add(-time.Minute), 10)
	p1 := rr5Codex(peer1, "box", "Session "+peer1, proto.StatusIdle, proto.StateIdle, t2.Add(-time.Minute), 10)
	hub.setSessions("box", working, parent, p0, p1)
	rr5NodeSessions(s, "box", working, parent, p0, p1)

	put := func(sid string) chan int {
		done := make(chan int, 1)
		go func() {
			code, _ := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+sid, nil)
			done <- code
		}()
		return done
	}
	linkedAt := func(sid string) time.Time {
		agents, _ := rr5RawTodo(t, s, todoID)["agents"].([]any)
		for _, item := range agents {
			if m, _ := item.(map[string]any); m["session_id"] == sid {
				at, _ := time.Parse(time.RFC3339Nano, m["linked_at"].(string))
				return at
			}
		}
		return time.Time{}
	}
	// peer0's Mark holds the task's marks while it reads peer0; peer1 is linked, and then the parent again.
	entered, release := hub.holdItems(peer0)
	defer release()
	g0 := put(peer0)
	if !pollUntil(5*time.Second, func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("peer0's start was not read")
	}
	g1 := put(peer1)
	waitSettleUntil(t, "peer1 linked", 3*time.Second, func() bool { return !linkedAt(peer1).IsZero() })
	g2 := put(parentID)
	waitSettleUntil(t, "the parent linked again after peer1", 3*time.Second, func() bool {
		return !linkedAt(parentID).Before(linkedAt(peer1))
	})
	release()
	for name, g := range map[string]chan int{"peer0": g0, "peer1": g1, "parent": g2} {
		if code := <-g; code != http.StatusOK {
			t.Fatalf("PUT %s = %d", name, code)
		}
	}
	for _, sid := range []string{peer0, peer1} {
		if code, body := resumeHTTPJSON(t, s, http.MethodDelete, "/api/v1/todos/"+todoID+"/agents/box/"+sid, nil); code != http.StatusOK {
			t.Fatalf("DELETE %s = %d: %s", sid, code, body)
		}
	}

	// The child aborts: the parent's round 2 end releases it.
	t3 := t2.Add(time.Second)
	hub.setItems(childID, abortedCodexItems(t3, "cl-c2-abort", "Child aborted")...)
	child := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t3, 8)
	hub.setSessions("box", child, parent)
	rr5NodeSessions(s, "box", child, parent)
	ok := runLoopFor(t, s, 4*time.Second, func() bool { return hub.judgeCalls.Load()-before >= 1 && reviewPendingAgain(s, t, todoID)() })
	if judged := hub.judgeCalls.Load() - before; !ok || judged != 1 {
		cur := readStaleTodo(t, s, todoID)
		t.Fatalf("concurrent links lost the parent's round 2 start: judged=%d state=%q resumed=%v receipts=%+v accept=%v",
			judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, readTodoReceipts(t, database, todoID), acceptTask(t, s, todoID))
	}
}

// outageStore is the database whose writes all fail once the judgment's check is written (armed), until healed; it
// counts the writes it refused.
type outageStore struct {
	*db.DB
	armed, down atomic.Bool
	refused     atomic.Int32
}

func (w *outageStore) PutSetting(ctx context.Context, key string, v any) error {
	if err := w.refuse(key, v); err != nil {
		return err
	}
	return w.DB.PutSetting(ctx, key, v)
}

// CompareSettingRevision is how the turn ledger is written: it is refused as PutSetting is.
func (w *outageStore) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	if err := w.refuse(key, v); err != nil {
		return 0, false, err
	}
	return w.DB.CompareSettingRevision(ctx, key, rev, v)
}

// refuse is the error a write of v under key is refused with, nil when it is stored.
func (w *outageStore) refuse(key string, v any) error {
	if key == db.TodoStagesKey && w.armed.Load() {
		if raw, err := json.Marshal(v); err == nil && strings.Contains(string(raw), `"check":{`) && w.armed.CompareAndSwap(true, false) {
			w.down.Store(true)
		}
	}
	if w.down.Load() {
		w.refused.Add(1)
		return errors.New("simulated transient database write outage")
	}
	return nil
}

func (w *outageStore) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if w.down.Load() {
		w.refused.Add(1)
		return errors.New("simulated transient database error writing todo_supervision")
	}
	return w.DB.PutTodoSupervision(ctx, r)
}

// TestUnstoredJudgmentLeavesTheRoundOpen: a judgment whose write the store refused (the turn's judgment) closes no
// round and asks for no review, so a sweep after the store heals stores no close either, and after a restart the same
// parent end next to the aborted child is judged and the task waits for its review.
func TestUnstoredJudgmentLeavesTheRoundOpen(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, childID := "01a27901-outage-parent", "01a27901-outage-child"
	var st *outageStore
	s, hub, database, todoID := gatedTask(t, `{"verdict":"done","reason":"round 1 verified"}`,
		func(d *db.DB) assistant.Store { st = &outageStore{DB: d}; return st }, nil, parentID)
	ctx := t.Context()

	linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, now, 11)
	cWork := proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
		IsSubagent: true, ParentSessionID: parentID, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 5}
	hub.setSessions("box", pWork, cWork)
	rr5NodeSessions(s, "box", pWork, cWork)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

	st.armed.Store(true) // every write fails from the judgment's check on
	t1, t2 := now.Add(time.Second), now.Add(2*time.Second)
	hub.setItems(parentID, closedCodexItems(t1, "outage-p1", "Round 1 completed cleanly.")...)
	hub.setItems(childID, abortedCodexItems(t2, "outage-c1-abort", "Child aborted")...)
	parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 21)
	child := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
	hub.setSessions("box", child, parent)
	rr5NodeSessions(s, "box", child, parent)
	if !runLoopFor(t, s, 5*time.Second, func() bool { return hub.judgeCalls.Load() >= 1 && !st.armed.Load() && st.refused.Load() >= 1 }) {
		t.Fatalf("the judgment did not meet the outage: judged=%d refused=%d", hub.judgeCalls.Load(), st.refused.Load())
	}
	if state := readStaleTodo(t, s, todoID).Supervision.State; state == "pending_review" {
		t.Fatalf("review asked for during the outage: state=%q", state)
	}

	st.down.Store(false) // the store heals; sweeps write what failed
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 2)
	s.Close()
	s = newGatedService(t, hub, st)
	_ = readStaleTodo(t, s, todoID)
	rr5NodeSessions(s, "box", child, parent)
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)
	ok := runLoopFor(t, s, 4*time.Second, reviewPendingAgain(s, t, todoID))
	cur := readStaleTodo(t, s, todoID)
	if err := acceptTask(t, s, todoID); !ok || err != nil {
		t.Fatalf("an unstored judgment closed its round, stranding recovery: state=%q resumed=%v judged=%d accept=%v receipts=%+v",
			cur.Supervision.State, cur.Supervision.ResumedAt != nil, hub.judgeCalls.Load(), err, readTodoReceipts(t, database, todoID))
	}
}

// TestRoundCloseAcrossReopenAndDeferredReview: a task reopened before the sweep forgets its rounds, and the hub
// restarted, still holds the old round's parent end next to an aborted child and judges the reopened round's end once;
// a review deferred for the owner's recent input closes no round until it is asked for, so the owner's "send now" next
// to an aborted child asks for it at once.
func TestRoundCloseAcrossReopenAndDeferredReview(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("reopened_before_the_sweep_then_restarted", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
		ctx := t.Context()
		childID := "01a27901-reopen-child"
		t1 := time.Now().UTC().Add(-time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "reopen-p1", "Round 1 completed.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 waits for review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		if err := acceptTask(t, s, todoID); err != nil {
			t.Fatalf("accept round 1: %v", err)
		}
		waitSettleUntil(t, "closed", 3*time.Second, func() bool { return readStaleTodo(t, s, todoID).DoneAt != nil })
		if code, body := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": false}); code != http.StatusOK {
			t.Fatalf("PATCH reopen = %d: %s", code, body)
		}
		waitSettleUntil(t, "reopened", 3*time.Second, func() bool { return readStaleTodo(t, s, todoID).DoneAt == nil })
		linkSpawnedChild(t, s, todoID, "box", childID, "Reopened child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool { return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil })

		s.Close()
		s = rr5Restart(t, hub, database, true)
		_ = readStaleTodo(t, s, todoID)
		before := hub.judgeCalls.Load()
		t2 := time.Now().UTC()
		hub.setItems(childID, abortedCodexItems(t2, "reopen-c2-abort", "Child aborted in reopened round")...)
		old := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 20)
		child := exitedRow("box", childID, "Reopened child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", child, old)
		rr5NodeSessions(s, "box", child, old)
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 3)
		runLoopFor(t, s, 600*time.Millisecond, func() bool { return hub.judgeCalls.Load() > before })
		if got := hub.judgeCalls.Load() - before; got != 0 {
			t.Fatalf("round 1's parent end released the reopened round: judged=%d", got)
		}

		t3 := t2.Add(time.Second)
		hub.setItems(parentID, closedCodexItems(t3, "reopen-p2", "Round 2 reopened work complete.")...)
		fresh := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t3, 31)
		hub.setSessions("box", child, fresh)
		rr5NodeSessions(s, "box", child, fresh)
		if !runLoopFor(t, s, 5*time.Second, func() bool { return hub.judgeCalls.Load()-before >= 1 && reviewPendingAgain(s, t, todoID)() }) {
			t.Fatal("the reopened round's end was not judged")
		}
		if got := hub.judgeCalls.Load() - before; got != 1 {
			t.Fatalf("judged %d times, want once", got)
		}
	})

	t.Run("deferred_review_sent_now_next_to_an_aborted_child", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
		ctx := t.Context()
		rr5BackdateLedger(t, database)
		childID := "01a27901-deferred-child"
		linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
		now := time.Now().UTC()
		hub.setConnectedAt("box", now)
		pWork := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, now, 11)
		cWork := proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			IsSubagent: true, ParentSessionID: parentID, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 5}
		hub.setSessions("box", pWork, cWork)
		rr5NodeSessions(s, "box", pWork, cWork)
		s.UserSpoke(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID}) // the owner spoke: the review waits
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		before := hub.judgeCalls.Load()

		t1, t2 := now.Add(time.Second), now.Add(2*time.Second)
		hub.setItems(parentID, closedCodexItems(t1, "deferred-p1", "Round 1 deferred delivery.")...)
		hub.setItems(childID, abortedCodexItems(t2, "deferred-c1-abort", "Child aborted")...)
		parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 21)
		child := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", child, parent)
		rr5NodeSessions(s, "box", child, parent)
		var resultID string
		if !runLoopFor(t, s, 5*time.Second, func() bool {
			report, _ := rr5RawTodo(t, s, todoID)["result_report"].(map[string]any)
			resultID, _ = report["id"].(string)
			return hub.judgeCalls.Load()-before >= 1 && resultID != ""
		}) {
			t.Fatal("no deferred result to send")
		}
		if state := readStaleTodo(t, s, todoID).Supervision.State; state == "pending_review" {
			t.Fatal("the review was not deferred for the owner's recent input")
		}
		if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/send-result", map[string]any{"result_id": resultID}); code != http.StatusOK && code != http.StatusAccepted {
			t.Fatalf("POST send-result = %d: %s", code, body)
		}
		if !pollUntil(2*time.Second, reviewPendingAgain(s, t, todoID)) {
			cur := readStaleTodo(t, s, todoID)
			t.Fatalf("send now did not ask for the review: state=%q resumed=%v receipts=%+v",
				cur.Supervision.State, cur.Supervision.ResumedAt != nil, readTodoReceipts(t, database, todoID))
		}
	})
}
