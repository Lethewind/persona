package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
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

// The settings below are written whole: a manager that writes its copy after the next one wrote its own wipes that out.
// These tests stop a manager (or leave it running next to the next one) and check that it never writes over the next
// manager's assistant.task_rounds, assistant.sends_out or assistant.task_turns, and asks no node anything after its stop.

// readCountingHub is holdingHub counting the transcript reads (DeviceSessionItems) while counting is set.
type readCountingHub struct {
	*holdingHub
	counting atomic.Bool
	reads    atomic.Int64
}

func (h *readCountingHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if h.counting.Load() && p.Method == assistantwire.DeviceSessionItems {
		h.reads.Add(1)
	}
	return h.holdingHub.DeviceCall(ctx, p)
}

// restartOnCountingHub starts a service on hub and st.
func restartOnCountingHub(t *testing.T, hub *readCountingHub, st assistant.Store) *assistant.Service {
	t.Helper()
	base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: &rrDevices{settleIntegrationDevices: base, rr: hub.rrHub},
		Store:   func() assistant.Store { return st },
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(s.Close)
	return s
}

// armOnReworkStore calls onPut once, as the first rework is stored for a task.
type armOnReworkStore struct {
	*db.DB
	once  sync.Once
	onPut func()
}

func (s *armOnReworkStore) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	err := s.DB.PutTodoSupervision(ctx, r)
	if err == nil && r.State == "rework" && s.onPut != nil {
		s.once.Do(s.onPut)
	}
	return err
}

// writeSuccessorRound writes a round start of another task into assistant.task_rounds, as the next manager would.
func writeSuccessorRound(t *testing.T, database *db.DB) {
	t.Helper()
	var rounds map[string]json.RawMessage
	if _, err := database.Setting(t.Context(), "assistant.task_rounds", &rounds); err != nil {
		t.Fatalf("read assistant.task_rounds: %v", err)
	}
	if rounds == nil {
		rounds = map[string]json.RawMessage{}
	}
	rounds["todo_successor_b"] = json.RawMessage(`{"links":[{"machine":"box","session":"sess-b","end":"end-b","at":"2026-12-20T14:00:00Z"}]}`)
	if err := database.PutSetting(t.Context(), "assistant.task_rounds", rounds); err != nil {
		t.Fatalf("write the successor's assistant.task_rounds: %v", err)
	}
}

// TestManagerStopEndsTheRoundMarkUnderWay: a rework opens a round, and the record of where it starts (markRound) is
// reading the agent's transcript as the manager stops. The fake node answers only once released, whatever the call's
// context (a real one gives up on an ended context), so the drain gives up on it; the next manager writes its round
// starts, and the read is answered after that. What the stopped manager does with it writes nothing.
func TestManagerStopEndsTheRoundMarkUnderWay(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID := "01a27901-r5mark-parent"
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := &readCountingHub{holdingHub: &holdingHub{rrHub: newRRHub(t, `{"verdict":"done","reason":"verified"}`)}}
	hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setSessions("box", rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t0, 10))
	hub.setItems(parentID, closedCodexItems(t0, "r5mark-t0", "Initial turn.")...)

	armed := make(chan struct{})
	var entered <-chan struct{}
	var release func()
	st := &armOnReworkStore{DB: database, onPut: func() {
		entered, release = hub.armHold(assistantwire.DeviceSessionItems, parentID)
		close(armed)
	}}
	s := restartOnCountingHub(t, hub, st)
	stopMgr, stopped, _ := startBusHubRun(t, s, helloHub(t))

	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Implement feature",
		"task": map[string]any{"title": "Round mark stop test", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	todoID := soleTodoID(t, s)
	hub.setItems(parentID, closedCodexItems(time.Now().UTC(), "r5mark-t1", "Round 1 reply.")...)

	reviewed := make(chan error, 1)
	go func() {
		_, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "rework", "note": "Need another pass",
		})
		reviewed <- err
	}()
	waitChan(t, "the rework stored", 5*time.Second, armed)
	t.Cleanup(release)
	waitChan(t, "the round mark's transcript read", 5*time.Second, entered)

	stopMgr()
	waitChan(t, "the manager's stop", 15*time.Second, stopped)
	writeSuccessorRound(t, database)
	release()
	if err := <-reviewed; err != nil {
		t.Fatalf("task_review rework: %v", err)
	}
	clobbered := pollUntil(2*time.Second, func() bool {
		var after map[string]json.RawMessage
		ok, err := database.Setting(t.Context(), "assistant.task_rounds", &after)
		return err == nil && ok && len(after["todo_successor_b"]) == 0
	})
	s.Close()
	if clobbered {
		t.Fatal("the round mark under way at the stop wrote assistant.task_rounds after it, over the next manager's round starts")
	}
}

// TestStoppedManagerLinksNoRoundStart: a link of an agent sent to a manager that stopped already asks no node for the
// agent's transcript, and writes no round starts over the next manager's.
func TestStoppedManagerLinksNoRoundStart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r5link-parent", "01a27901-r5link-peer"
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := &readCountingHub{holdingHub: &holdingHub{rrHub: newRRHub(t, `{"verdict":"done","reason":"verified"}`)}}
	hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setSessions("box",
		rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t0, 10),
		rr5Codex(peerID, "box", "Peer", proto.StatusIdle, proto.StateIdle, t0, 10),
	)
	hub.setItems(parentID, closedCodexItems(t0, "r5link-p0", "Parent ready.")...)
	hub.setItems(peerID, closedCodexItems(t0, "r5link-a0", "Peer ready.")...)

	s := restartOnCountingHub(t, hub, database)
	stopMgr, stopped, _ := startBusHubRun(t, s, helloHub(t))
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Work on A",
		"task": map[string]any{"title": "Stopped link test", "done_when": []string{"done"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	todoID := soleTodoID(t, s)
	if !pollUntil(3*time.Second, func() bool {
		var rounds map[string]json.RawMessage
		ok, err := database.Setting(t.Context(), "assistant.task_rounds", &rounds)
		return err == nil && ok && len(rounds[todoID]) > 0
	}) {
		t.Fatal("the manager never wrote the task's round start")
	}

	stopMgr()
	waitChan(t, "the manager's stop", 8*time.Second, stopped)
	writeSuccessorRound(t, database)

	hub.reads.Store(0)
	hub.counting.Store(true)
	code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+peerID, nil)
	hub.counting.Store(false)
	var after map[string]json.RawMessage
	ok, err := database.Setting(t.Context(), "assistant.task_rounds", &after)
	s.Close()
	if err != nil || !ok {
		t.Fatalf("read assistant.task_rounds after the link: ok=%v err=%v", ok, err)
	}
	if n := hub.reads.Load(); n > 0 {
		t.Errorf("the stopped manager read %d transcript(s) for a link (HTTP %d: %s)", n, code, body)
	}
	if len(after["todo_successor_b"]) == 0 {
		t.Fatalf("the stopped manager wrote its round starts over the next manager's for a link (HTTP %d: %s)", code, body)
	}
}

// TestStoppedManagerReopensNothingOnALateStart: a turn start reaching a manager that stopped already, of the agent of a
// task accepted with a send of more still out, neither opens the task again nor writes its sends of more over the next
// manager's.
func TestStoppedManagerReopensNothingOnALateStart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID := "01a27901-r5sends-parent"
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newRRHub(t, `{"verdict":"done","reason":"verified"}`)
	hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setSessions("box", rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t0, 10))
	hub.setItems(parentID, closedCodexItems(t0, "r5sends-t0", "Done.")...)

	s0 := restartOnStore(t, hub, database)
	if _, err := runToolOn(t, s0, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Ship it",
		"task": map[string]any{"title": "Sends of more stop test", "done_when": []string{"done"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	todoID := soleTodoID(t, s0)
	if res, err := runToolOn(t, s0, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "reason": "Verified",
		"checks": []map[string]any{{"criterion": "done", "met": true, "evidence": "verified in test"}},
	}); err != nil {
		t.Fatalf("task_review accepted: %v (%s)", err, res)
	}
	rows, err := database.ListTodos(t.Context())
	if err != nil {
		t.Fatalf("ListTodos: %v", err)
	}
	var doneAt time.Time
	for _, r := range rows {
		if r.ID == todoID && r.DoneAt != nil {
			doneAt = *r.DoneAt
		}
	}
	if doneAt.IsZero() {
		t.Fatal("the task was not accepted")
	}
	s0.Close()

	now := time.Now().UTC()
	sendOf := func(task, session string, done time.Time) map[string]any {
		return map[string]any{"machine": "box", "session": session, "sends": []map[string]any{{
			"task": task, "done_at": done.UTC().Format(time.RFC3339Nano), "from": "main0001",
			"at": now.Format(time.RFC3339Nano), "until": now.Add(10 * time.Minute).Format(time.RFC3339Nano),
		}}}
	}
	kept := []map[string]any{sendOf(todoID, parentID, doneAt)}
	if err := database.PutSetting(t.Context(), "assistant.sends_out", kept); err != nil {
		t.Fatalf("write assistant.sends_out: %v", err)
	}

	// The next manager reads the send of more and stops; then the one after it writes its own.
	s := restartOnStore(t, hub, database)
	stopMgr, stopped, _ := startBusHubRun(t, s, helloHub(t))
	stopMgr()
	waitChan(t, "the manager's stop", 8*time.Second, stopped)
	if err := database.PutSetting(t.Context(), "assistant.sends_out", append(kept, sendOf("todo_successor_b", "01a27901-r5sends-other", now))); err != nil {
		t.Fatalf("write the successor's assistant.sends_out: %v", err)
	}

	s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
	s.Close()

	afterRows, err := database.ListTodos(t.Context())
	if err != nil {
		t.Fatalf("ListTodos after the start: %v", err)
	}
	for _, r := range afterRows {
		if r.ID == todoID && r.DoneAt == nil {
			t.Errorf("the stopped manager opened accepted task %s again on a late turn start", todoID)
		}
	}
	var sends []struct {
		Sends []struct {
			Task string `json:"task"`
		} `json:"sends"`
	}
	if ok, err := database.Setting(t.Context(), "assistant.sends_out", &sends); err != nil || !ok {
		t.Fatalf("read assistant.sends_out: ok=%v err=%v", ok, err)
	}
	for _, rec := range sends {
		for _, sn := range rec.Sends {
			if sn.Task == "todo_successor_b" {
				return
			}
		}
	}
	t.Fatalf("the stopped manager wrote its sends of more over the next manager's on a late turn start: %+v", sends)
}

// TestOverlappingManagersWriteNoStaleLedger: a manager still running after the next one took over keeps no stale turn
// ledger over the next one's when it releases a task's result. With a writer lease, the database refuses its write and
// the release fails; with none, the ledger's revision check refuses it.
func TestOverlappingManagersWriteNoStaleLedger(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	runCase := func(t *testing.T, withLease bool) {
		db1, dsn := openIsolatedManagerDBWithURL(t)
		db2, err := db.Open(t.Context(), dsn, db.ManagerSet)
		if err != nil {
			t.Fatalf("open the next manager's database: %v", err)
		}
		t.Cleanup(db2.Close)
		if err := db1.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		if withLease {
			l1, err := db1.AcquireManagerWriterLease(t.Context(), "mgr-1", time.Minute)
			if err != nil || l1 == nil {
				t.Fatalf("acquire the first lease: lease=%v err=%v", l1, err)
			}
			db1.SetWriterLease(l1)
		}

		parentA, peerA := "01a27901-r5ov-parentA", "01a27901-r5ov-peerA"
		parentB, peerB := "01a27901-r5ov-parentB", "01a27901-r5ov-peerB"
		hub := newRRHub(t, `{"verdict":"done","reason":"verified"}`)
		hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
		t0 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setConnectedAt("box", t0)
		hub.setSessions("box",
			rr5Codex(parentA, "box", "ParentA", proto.StatusIdle, proto.StateIdle, t0, 10),
			rr5Codex(peerA, "box", "PeerA", proto.StatusIdle, proto.StateIdle, t0, 10),
		)
		hub.setItems(parentA, closedCodexItems(t0, parentA+"-t0", "Ready.")...)
		hub.setItems(peerA, closedCodexItems(t0, peerA+"-t0", "Ready.")...)

		s1 := restartOnStore(t, hub, db1)
		stop1, stopped1, _ := startBusHubRun(t, s1, helloHub(t))
		if _, err := runToolOn(t, s1, "server", "main0001", "agent_send", map[string]any{
			"machine": "box", "session_id": parentA, "text": "Work on A",
			"task": map[string]any{"title": "Overlap task A", "done_when": []string{"done"}},
		}); err != nil {
			t.Fatalf("agent_send A: %v", err)
		}
		todoA := soleTodoID(t, s1)
		if c, b := resumeHTTPJSON(t, s1, http.MethodPut, "/api/v1/todos/"+todoA+"/agents/box/"+peerA, nil); c != http.StatusOK {
			t.Fatalf("PUT peer A = %d: %s", c, b)
		}

		// A result of task A held for its release, on the first manager (which reads the ledger).
		now := time.Now().UTC()
		hub.setConnectedAt("box", now)
		pWork := rr5Codex(parentA, "box", "ParentA", proto.StatusWorking, proto.StateWorking, now, 11)
		aWork := rr5Codex(peerA, "box", "PeerA", proto.StatusWorking, proto.StateWorking, now, 11)
		hub.setSessions("box", pWork, aWork)
		rr5NodeSessions(s1, "box", pWork, aWork)
		s1.UserSpoke(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentA})
		s1.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentA})
		endRound(s1, hub, parentA, peerA, "r5ov-a", now)
		var resultID string
		if !pollUntil(5*time.Second, func() bool {
			report, _ := rr5RawTodo(t, s1, todoA)["result_report"].(map[string]any)
			resultID, _ = report["id"].(string)
			return hub.judgeCalls.Load() >= 1 && resultID != ""
		}) {
			t.Fatal("no result of task A held")
		}

		// The next manager takes over while the first one still runs, and keeps a turn of task B.
		if withLease {
			l2, err := db2.TakeoverManagerWriterLease(t.Context(), "mgr-2", time.Minute)
			if err != nil || l2 == nil {
				t.Fatalf("take the lease over: lease=%v err=%v", l2, err)
			}
			db2.SetWriterLease(l2)
		}
		tB := now.Add(time.Second)
		hub.setSessions("box",
			rr5Codex(parentA, "box", "ParentA", proto.StatusIdle, proto.StateIdle, tB, 25),
			rr5Codex(peerA, "box", "PeerA", proto.StatusIdle, proto.StateIdle, tB, 25),
			rr5Codex(parentB, "box", "ParentB", proto.StatusIdle, proto.StateIdle, tB, 10),
			rr5Codex(peerB, "box", "PeerB", proto.StatusIdle, proto.StateIdle, tB, 10),
		)
		hub.setItems(parentB, closedCodexItems(tB, parentB+"-t0", "Ready.")...)
		hub.setItems(peerB, closedCodexItems(tB, peerB+"-t0", "Ready.")...)
		s2 := restartOnStore(t, hub, db2)
		stop2, stopped2, _ := startBusHubRun(t, s2, helloHub(t))
		if _, err := runToolOn(t, s2, "server", "main0001", "agent_send", map[string]any{
			"machine": "box", "session_id": parentB, "text": "Work on B",
			"task": map[string]any{"title": "Overlap task B", "done_when": []string{"done"}},
		}); err != nil {
			t.Fatalf("agent_send B: %v", err)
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
			}
		}
		if todoB == "" {
			t.Fatal("task B not found")
		}
		if c, b := resumeHTTPJSON(t, s2, http.MethodPut, "/api/v1/todos/"+todoB+"/agents/box/"+peerB, nil); c != http.StatusOK {
			t.Fatalf("PUT peer B = %d: %s", c, b)
		}
		roundEnds(t, s2, hub, todoB, parentB, peerB, "r5ov-b", false)
		if !pollUntil(5*time.Second, func() bool {
			doc, ok := readTaskTurnsDoc(t, db2)
			return ok && doc.Turns[todoB].Key != ""
		}) {
			t.Fatal("the next manager never kept task B's turn")
		}

		// The first manager, not stopped yet, releases task A's result.
		srCode, srBody := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoA+"/send-result", map[string]any{"result_id": resultID})
		stop1()
		waitChan(t, "the first manager's stop", 8*time.Second, stopped1)
		stop2()
		waitChan(t, "the next manager's stop", 8*time.Second, stopped2)
		s1.Close()
		s2.Close()

		doc, ok := readTaskTurnsDoc(t, db2)
		if !ok {
			t.Fatal("no turn ledger")
		}
		if doc.Turns[todoB].Key == "" {
			t.Fatalf("the first manager (send-result HTTP %d: %s) wrote its stale turn ledger over the next manager's turn of task B", srCode, srBody)
		}
		if withLease && (srCode == http.StatusAccepted || srCode == http.StatusOK) {
			t.Errorf("with a writer lease, the first manager's release went through: HTTP %d: %s", srCode, srBody)
		}
	}
	t.Run("with_writer_lease", func(t *testing.T) { runCase(t, true) })
	t.Run("without_writer_lease", func(t *testing.T) { runCase(t, false) })
}

// soleTodoID is the one to-do s has.
func soleTodoID(t *testing.T, s *assistant.Service) string {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &list) != nil || len(list.Todos) != 1 {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	return list.Todos[0].ID
}
