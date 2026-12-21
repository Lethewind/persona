package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	batchSessA = "01a27901-batch-a"
	batchSessB = "01a27901-batch-b"
)

// pausingHub holds the first transcript read of one session once armed, and only that one, until resumed: the links of
// a task can change while its reconnect batch is being read. It counts the reconnect batches the service would not
// take as a turn end (refused).
type pausingHub struct {
	*rrHub
	pauseSID         string
	armed            atomic.Bool
	entered, release chan struct{}
	resumed          sync.Once
	refused          atomic.Int32
}

// resume lets the held read go on.
func (h *pausingHub) resume() { h.resumed.Do(func() { close(h.release) }) }

func (h *pausingHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionItems && h.armed.Load() {
		var args struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(raw, &args)
		if args.SessionID == h.pauseSID && h.armed.CompareAndSwap(true, false) {
			close(h.entered)
			<-h.release
		}
	}
	return h.rrHub.DeviceCall(ctx, p)
}

// batchTask creates task A on box's sessions batchSessA and batchSessB, created and linked two minutes ago, and has
// both work. It gives the service, the hub, the database, A, and the two sessions as box lists them once it connects
// again: stopped, each last turn closed (batchSessB's later, so a batch of both picks it).
func batchTask(t *testing.T) (*assistant.Service, *pausingHub, *db.DB, string, []proto.Session) {
	t.Helper()
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	database, dsn := openIsolatedManagerDBWithURL(t)
	ctx := t.Context()
	if err := database.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := &pausingHub{rrHub: newRRHub(t, `{"verdict":"done","reason":"verified"}`), pauseSID: batchSessA,
		entered: make(chan struct{}), release: make(chan struct{})}
	hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setItems(batchSessA, closedCodexItems(t0, "init-a", "Ready A.")...)
	hub.setItems(batchSessB, closedCodexItems(t0, "init-b", "Ready B.")...)
	hub.setSessions("box", rr5Codex(batchSessA, "box", "Session A", proto.StatusIdle, proto.StateIdle, t0, 10),
		rr5Codex(batchSessB, "box", "Session B", proto.StatusIdle, proto.StateIdle, t0, 10))
	start := func() *assistant.Service {
		base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
		logf := safeTestLogf(t)
		s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return database },
			Devices: &rrDevices{settleIntegrationDevices: base, rr: hub.rrHub}, Logf: func(format string, args ...any) {
				if strings.Contains(format, "listed stopped as its node connected again") {
					hub.refused.Add(1)
				}
				logf(format, args...)
			}})
		t.Cleanup(s.Close)
		return s
	}
	s := start()
	todoA := newTaskOn(t, s, batchSessA, "Task A")
	if c, b := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoA+"/agents/box/"+batchSessB, nil); c != http.StatusOK {
		t.Fatalf("link %s to task A = %d: %s", batchSessB, c, b)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE todos SET created_at = $1, updated_at = $1 WHERE id = $2`, `UPDATE todo_agents SET linked_at = $1 WHERE todo_id = $2`} {
		if _, err := conn.Exec(ctx, q, t0, todoA); err != nil {
			_ = conn.Close(ctx)
			t.Fatalf("backdate task A (%s): %v", q, err)
		}
	}
	_ = conn.Close(ctx)
	rr5BackdateLedger(t, database)
	s.Close()
	s = start()
	_ = readStaleTodo(t, s, todoA)

	workAt := time.Now().UTC().Add(-20 * time.Second)
	hub.setConnectedAt("box", workAt)
	aWork := rr5Codex(batchSessA, "box", "Session A", proto.StatusWorking, proto.StateWorking, workAt, 11)
	bWork := rr5Codex(batchSessB, "box", "Session B", proto.StatusWorking, proto.StateWorking, workAt, 11)
	hub.setSessions("box", aWork, bWork)
	rr5NodeSessions(s, "box", aWork, bWork)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: batchSessA})

	endA := time.Now().UTC().Add(-10 * time.Second)
	endB := endA.Add(2 * time.Second)
	hub.setItems(batchSessA, closedCodexItems(endA, "turn-a1", "Task A primary finished.")...)
	hub.setItems(batchSessB, closedCodexItems(endB, "turn-b1", "Task A helper finished.")...)
	hub.setConnectedAt("box", endB.Add(time.Second))
	stopped := []proto.Session{rr5Codex(batchSessA, "box", "Session A", proto.StatusDone, proto.StateIdle, endA, 21),
		rr5Codex(batchSessB, "box", "Session B", proto.StatusDone, proto.StateIdle, endB, 22)}
	hub.setSessions("box", stopped...)
	return s, hub, database, todoA, stopped
}

// newTaskOn has the assistant hand a new task to box's session and gives the task's id.
func newTaskOn(t *testing.T, s *assistant.Service, session, title string) string {
	t.Helper()
	before := map[string]bool{}
	for _, id := range todoIDs(t, s) {
		before[id] = true
	}
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{"machine": "box", "session_id": session,
		"text": "Work on " + title, "task": map[string]any{"title": title, "done_when": []string{title + " done"}}}); err != nil {
		t.Fatalf("create %s: %v", title, err)
	}
	for _, id := range todoIDs(t, s) {
		if !before[id] {
			return id
		}
	}
	t.Fatalf("%s was not created", title)
	return ""
}

func todoIDs(t *testing.T, s *assistant.Service) []string {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &list) != nil {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var ids []string
	for _, td := range list.Todos {
		ids = append(ids, td.ID)
	}
	return ids
}

// moveToNewTask releases sessions from task from and links them to a task created now on the first of them, B, whose
// id it gives: their turns all ended before B, so none of them may settle it.
func moveToNewTask(t *testing.T, s *assistant.Service, from string, sessions ...string) string {
	t.Helper()
	for _, sid := range sessions {
		if c, b := resumeHTTPJSON(t, s, http.MethodDelete, "/api/v1/todos/"+from+"/agents/box/"+sid, nil); c != http.StatusOK {
			t.Fatalf("release %s from task A = %d: %s", sid, c, b)
		}
	}
	todoB := newTaskOn(t, s, sessions[0], "Task B")
	for _, sid := range sessions[1:] {
		if c, b := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoB+"/agents/box/"+sid, nil); c != http.StatusOK {
			t.Fatalf("link %s to task B = %d: %s", sid, c, b)
		}
	}
	return todoB
}

// settledBy runs the supervision loop until cond holds and several sweeps have passed, or a receipt reaches task B,
// and fails when B has one or waits for review: a turn that ended before B's links settled it.
func settledBy(t *testing.T, s *assistant.Service, hub *pausingHub, database *db.DB, todoB string, cond func() bool) {
	t.Helper()
	lists := hub.listCalls.Load()
	runLoopFor(t, s, 8*time.Second, func() bool {
		return len(readTodoReceipts(t, database, todoB)) > 0 || cond() && hub.listCalls.Load() >= lists+6
	})
	if receipts, cur := readTodoReceipts(t, database, todoB), readStaleTodo(t, s, todoB); len(receipts) != 0 || cur.Supervision.State == "pending_review" {
		t.Fatalf("a turn that ended before task B settled it: receipts=%d state=%q", len(receipts), cur.Supervision.State)
	}
}

// settles says whether task id waits for review.
func settles(t *testing.T, s *assistant.Service, id string) bool {
	t.Helper()
	return readStaleTodo(t, s, id).Supervision.State == "pending_review"
}

// TestReconnectBatchMovedWhileReadSettlesNothing: a reconnect batch of task A is read while some or all of its sessions
// move to a new task B. The batch is no longer one task's, so it concludes nothing: B, whose links came after every turn
// in it, gets no receipt, and A, when it keeps a session, settles on its own.
func TestReconnectBatchMovedWhileReadSettlesNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		moved []string
	}{
		{"one_session_moved", []string{batchSessB}},
		{"whole_batch_moved", []string{batchSessB, batchSessA}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoA, stopped := batchTask(t)
			t.Cleanup(hub.resume) // before the service closes
			hub.armed.Store(true)
			rr5NodeSessions(s, "box", stopped...)
			read, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			select {
			case <-hub.entered:
			case <-read.Done():
				t.Fatal("the reconnect batch was never read")
			}
			todoB := moveToNewTask(t, s, todoA, tc.moved...)
			hub.resume()
			keeps := len(tc.moved) < len(stopped)
			settledBy(t, s, hub, database, todoB, func() bool { return keeps && settles(t, s, todoA) || !keeps && hub.refused.Load() > 0 })
			if keeps && !settles(t, s, todoA) {
				t.Fatalf("task A, keeping %s, did not settle: %+v", batchSessA, readStaleTodo(t, s, todoA).Supervision)
			}
		})
	}
}

// TestReconnectRecheckOfAMixedBatchSettlesNothing: a reconnect batch of task A that could not be read is looked at
// again later, by which time one of its sessions has moved to a new task B. The look concludes nothing, B gets no
// receipt, and A settles on its own.
func TestReconnectRecheckOfAMixedBatchSettlesNothing(t *testing.T) {
	s, hub, database, todoA, stopped := batchTask(t)
	ctx := t.Context()
	hub.failItemsCount.Store(1) // the batch's first read, of batchSessA: the look again is for it, still A's
	rr5NodeSessions(s, "box", stopped...)
	var doc struct {
		Revision int64            `json:"revision"`
		Waits    []map[string]any `json:"waits"`
	}
	waits := func() bool {
		var raw json.RawMessage
		ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw)
		return err == nil && ok && json.Unmarshal(raw, &doc) == nil
	}
	waitSettleUntil(t, "a recheck of task A's reconnect batch", 3*time.Second, func() bool {
		return waits() && slices.ContainsFunc(doc.Waits, func(w map[string]any) bool {
			rec, _ := w["receipt"].(map[string]any)
			return rec["reconnect_confirm"] == true && rec["todo_id"] == todoA && rec["session_id"] == batchSessA
		})
	})
	todoB := moveToNewTask(t, s, todoA, batchSessB)
	if !waits() || len(doc.Waits) != 1 {
		t.Fatalf("the recheck of task A's batch is gone: %v", doc.Waits)
	}
	doc.Waits[0]["at"] = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	if err := database.PutSetting(ctx, "assistant.delayed_waits", doc); err != nil {
		t.Fatal(err)
	}
	settledBy(t, s, hub, database, todoB, func() bool { return waits() && len(doc.Waits) == 0 && settles(t, s, todoA) })
	if !waits() || len(doc.Waits) != 0 || !settles(t, s, todoA) {
		t.Fatalf("task A, keeping %s, did not settle once its batch was looked at again: waits=%v %+v", batchSessA, doc.Waits,
			readStaleTodo(t, s, todoA).Supervision)
	}
}
