package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ledgerStore is the database with the faults a judgment's writes can meet: the write that takes a resumed mark off
// failing once (failClear); a write of the turn ledger carrying a judgment, or of a pending review, stored and then
// answered with an error once (turnsErr, reviewErr), or refused once (turnsRefuse); every write failing from the
// judgment's check on until healed (outage, down), and the turn ledger's reads with them (unreadDown); reads of the
// round record failing (roundsUnread); and the turn ledger's first write after a pending review is stored, or the next
// read of a task's run (a judgment's first), held until released (holdTurnsAfterReview, holdRun).
type ledgerStore struct {
	*db.DB
	failClear, turnsErr, turnsRefuse, reviewErr, outage, down, unreadDown, roundsUnread atomic.Bool
	cleared, turnsErred, reviewErred, refused, roundsRefused                            atomic.Int32

	mu                                        sync.Mutex
	armed, holding, holdingRun, holdIgnoreCtx bool
	entered, letGo                            chan struct{}
	postCloseWrites                           atomic.Int32
	trackPostClose                            atomic.Bool
}

// holdTurnsAfterReview holds the turn ledger's first write after the next pending review is stored: entered closes as
// it is held, release lets it go on.
func (w *ledgerStore) holdTurnsAfterReview() (entered <-chan struct{}, release func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.armed, w.entered, w.letGo = true, make(chan struct{}), make(chan struct{})
	letGo := w.letGo
	var once sync.Once
	return w.entered, func() { once.Do(func() { close(letGo) }) }
}

// holdRun holds the next read of a task's run, as a judgment begins: entered closes as it is held, release lets it go
// on.
func (w *ledgerStore) holdRun() (entered <-chan struct{}, release func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.holdingRun, w.holdIgnoreCtx, w.entered, w.letGo = true, false, make(chan struct{}), make(chan struct{})
	letGo := w.letGo
	var once sync.Once
	return w.entered, func() { once.Do(func() { close(letGo) }) }
}

// holdRunUntilRelease holds the next read of a task's run without aborting on ctx.Done(), simulating an in-flight
// read begun before Close that does not observe cancellation until it returns.
func (w *ledgerStore) holdRunUntilRelease() (entered <-chan struct{}, release func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.holdingRun, w.holdIgnoreCtx, w.entered, w.letGo = true, true, make(chan struct{}), make(chan struct{})
	letGo := w.letGo
	var once sync.Once
	return w.entered, func() { once.Do(func() { close(letGo) }) }
}

func (w *ledgerStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if err := w.readFault(key); err != nil {
		return false, err
	}
	return w.DB.Setting(ctx, key, out)
}

// SettingWithRevision is how the turn ledger is read: it fails as Setting does.
func (w *ledgerStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	if err := w.readFault(key); err != nil {
		return 0, false, err
	}
	return w.DB.SettingWithRevision(ctx, key, out)
}

// readFault is the error a read of key fails with, nil when it is read.
func (w *ledgerStore) readFault(key string) error {
	if key == "assistant.task_turns" && w.down.Load() && w.unreadDown.Load() {
		return errors.New("simulated transient database outage reading the turn ledger")
	}
	if key == "assistant.task_rounds" && w.roundsUnread.Load() {
		w.roundsRefused.Add(1)
		return errors.New("simulated transient error reading the round record")
	}
	return nil
}

func (w *ledgerStore) PutSetting(ctx context.Context, key string, v any) error {
	if w.trackPostClose.Load() {
		w.postCloseWrites.Add(1)
	}
	_, err := w.write(ctx, key, v, func() (bool, error) { return true, w.DB.PutSetting(ctx, key, v) })
	return err
}

// CompareSettingRevision is how the turn ledger is written: it fails and holds as PutSetting does.
func (w *ledgerStore) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	if w.trackPostClose.Load() {
		w.postCloseWrites.Add(1)
	}
	var next int64
	saved, err := w.write(ctx, key, v, func() (saved bool, err error) {
		next, saved, err = w.DB.CompareSettingRevision(ctx, key, rev, v)
		return saved, err
	})
	return next, saved, err
}

// write stores v under key through store, the database's own write, unless a fault refuses or holds it first.
func (w *ledgerStore) write(ctx context.Context, key string, v any, store func() (bool, error)) (bool, error) {
	raw, _ := json.Marshal(v)
	if key == db.TodoStagesKey && strings.Contains(string(raw), `"check":{`) && w.outage.CompareAndSwap(true, false) {
		w.down.Store(true)
	}
	if w.down.Load() {
		w.refused.Add(1)
		return false, errors.New("simulated transient database write outage")
	}
	if key != "assistant.task_turns" {
		return store()
	}
	judged := strings.Contains(string(raw), `"judged":{`)
	if judged && w.turnsRefuse.CompareAndSwap(true, false) {
		w.refused.Add(1)
		return false, errors.New("simulated transient error: the turn ledger was not stored")
	}
	w.mu.Lock()
	hold, entered, letGo := w.holding, w.entered, w.letGo
	w.holding = false
	w.mu.Unlock()
	if hold {
		close(entered)
		select {
		case <-letGo:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	saved, err := store()
	if err == nil && saved && judged && w.turnsErr.CompareAndSwap(true, false) {
		w.turnsErred.Add(1)
		return true, errors.New("simulated connection reset after the turn ledger was stored")
	}
	return saved, err
}

func (w *ledgerStore) ReadTodoRun(ctx context.Context, id string) (db.TodoRun, error) {
	w.mu.Lock()
	hold, ignoreCtx, entered, letGo := w.holdingRun, w.holdIgnoreCtx, w.entered, w.letGo
	w.holdingRun, w.holdIgnoreCtx = false, false
	w.mu.Unlock()
	if hold {
		close(entered)
		if ignoreCtx {
			<-letGo
		} else {
			select {
			case <-letGo:
			case <-ctx.Done():
				return db.TodoRun{}, ctx.Err()
			}
		}
	}
	return w.DB.ReadTodoRun(ctx, id)
}

func (w *ledgerStore) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if w.trackPostClose.Load() {
		w.postCloseWrites.Add(1)
	}
	if w.down.Load() {
		w.refused.Add(1)
		return errors.New("simulated transient database error writing todo_supervision")
	}
	if r.State != "pending_review" && r.ResumedAt == nil && w.failClear.CompareAndSwap(true, false) {
		w.cleared.Add(1)
		return errors.New("simulated transient error taking the resumed mark off")
	}
	err := w.DB.PutTodoSupervision(ctx, r)
	if err == nil && r.State == "pending_review" {
		w.mu.Lock()
		w.holding, w.armed = w.holding || w.armed, false
		w.mu.Unlock()
		if w.reviewErr.CompareAndSwap(true, false) {
			w.reviewErred.Add(1)
			return errors.New("simulated connection reset after the pending review was stored")
		}
	}
	return err
}

// ledgerTask is a database with main as main0001, a hub whose box has the idle parent and peers, each with a closed
// turn, and the task the parent was given with the peers linked to it, on a service over st (nil: the database).
func ledgerTask(t *testing.T, judgeReply string, st func(*db.DB) assistant.Store, parentID string, peers ...string) (*assistant.Service, *rrHub, *db.DB, string) {
	t.Helper()
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	// A hub that kept its ledger since before the task: written before the service reads it, as one written behind its
	// back is another service's (the service's next write of its own is refused, and it reads the ledger again).
	rr5BackdateLedger(t, database)
	hub := newRRHub(t, judgeReply)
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
	s := restartOnStore(t, hub, store)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Do the task",
		"task": map[string]any{"title": "Round ledger task", "done_when": []string{"tests pass"}},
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
	for _, pid := range peers {
		if c, b := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+list.Todos[0].ID+"/agents/box/"+pid, nil); c != http.StatusOK {
			t.Fatalf("PUT peer %s = %d: %s", pid, c, b)
		}
	}
	return s, hub, database, list.Todos[0].ID
}

func judgeSays(hub *rrHub, reply string) {
	hub.mu.Lock()
	hub.judgeReply = reply
	hub.mu.Unlock()
}

// roundEnds has the parent and its peer work (resumed: wait for the round's resumed mark, after a rework), and then
// end their turns cleanly (the parent first), exited: they give the rows as they end.
func roundEnds(t *testing.T, s *assistant.Service, hub *rrHub, todoID, parentID, peerID, round string, resumed bool) (parent, peer proto.Session) {
	t.Helper()
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, now, 11)
	aWork := rr5Codex(peerID, "box", "Peer", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork, aWork)
	rr5NodeSessions(s, "box", pWork, aWork)
	s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
	if resumed {
		waitSettleUntil(t, "round resumed", 3*time.Second, func() bool { return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil })
	}
	return endRound(s, hub, parentID, peerID, round, now)
}

func endRound(s *assistant.Service, hub *rrHub, parentID, peerID, round string, now time.Time) (parent, peer proto.Session) {
	t1, t2 := now.Add(time.Second), now.Add(2*time.Second)
	hub.setItems(parentID, closedCodexItems(t1, round+"-p1", "Parent "+round+" done.")...)
	hub.setItems(peerID, closedCodexItems(t2, round+"-a1", "Peer "+round+" done.")...)
	parent = exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 21)
	peer = exitedRow("box", peerID, "Peer", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t2, 21)
	hub.setSessions("box", peer, parent)
	rr5NodeSessions(s, "box", peer, parent)
	return parent, peer
}

// abortedNextToParent unlinks the peer and links a child of the parent that aborts, the parent still at the end of
// the round judged before: no judgment may follow (that round was judged), and none does within the sweeps.
func abortedNextToParent(t *testing.T, s *assistant.Service, hub *rrHub, database *db.DB, todoID, peerID, childID string, parent proto.Session) {
	t.Helper()
	if c, b := resumeHTTPJSON(t, s, http.MethodDelete, "/api/v1/todos/"+todoID+"/agents/box/"+peerID, nil); c != http.StatusOK {
		t.Fatalf("DELETE peer = %d: %s", c, b)
	}
	linkSpawnedChild(t, s, todoID, "box", childID, "Late child", "box/"+parent.SessionID)
	before := hub.judgeCalls.Load()
	at := time.Now().UTC()
	hub.setItems(childID, abortedCodexItems(at, childID+"-abort", "Child aborted")...)
	child := exitedRow("box", childID, "Late child", "codex", "codex_history", true, parent.SessionID, proto.SessionCapabilities{Read: true}, at, 8)
	hub.setSessions("box", child, parent)
	rr5NodeSessions(s, "box", child, parent)
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)
	runLoopFor(t, s, 800*time.Millisecond, func() bool { return hub.judgeCalls.Load() > before })
	if judged := hub.judgeCalls.Load() - before; judged != 0 {
		t.Fatalf("the judged round's parent end released a later aborted child: judged=%d receipts=%+v", judged, readTodoReceipts(t, database, todoID))
	}
}

// TestJudgmentClosesItsRoundWhateverItsReviewWrites: a judgment the turn ledger stored closes its round, whatever
// becomes of the writes it asks for next: the resumed mark it fails to take off (taken off later by recovery), or the
// review stored with an error and the hub restarted. The parent's end it judged never releases a later aborted child.
func TestJudgmentClosesItsRoundWhateverItsReviewWrites(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("resumed_mark_not_taken_off", func(t *testing.T) {
		parentID, peerID := "01a27901-clear-parent", "01a27901-clear-peer"
		var st *ledgerStore
		s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 done"}`,
			func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 waits for review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		reworkTask(t, s, todoID, "Start round 2")
		judgeSays(hub, `{"verdict":"not_done","reason":"needs follow-up tests"}`)
		st.failClear.Store(true)
		before := hub.judgeCalls.Load()
		parent, _ := roundEnds(t, s, hub, todoID, parentID, peerID, "clear", true)
		if !runLoopFor(t, s, 5*time.Second, func() bool { return hub.judgeCalls.Load() > before && st.cleared.Load() >= 1 }) {
			t.Fatalf("round 2 was not judged with its resumed mark failing: judged=%d cleared=%d", hub.judgeCalls.Load()-before, st.cleared.Load())
		}
		if !runLoopFor(t, s, 5*time.Second, func() bool { return readStaleTodo(t, s, todoID).Supervision.ResumedAt == nil }) {
			t.Fatal("recovery did not take the resumed mark off")
		}
		judgeSays(hub, `{"verdict":"done","reason":"round 2 judged again"}`)
		abortedNextToParent(t, s, hub, database, todoID, peerID, "01a27901-clear-child", parent)
	})

	t.Run("review_stored_with_an_error_then_restarted", func(t *testing.T) {
		parentID, peerID := "01a27901-review-parent", "01a27901-review-peer"
		var st *ledgerStore
		s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 done"}`,
			func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
		st.reviewErr.Store(true)
		parent, _ := roundEnds(t, s, hub, todoID, parentID, peerID, "review", false)
		if !runLoopFor(t, s, 5*time.Second, func() bool { return hub.judgeCalls.Load() >= 1 && st.reviewErred.Load() >= 1 }) {
			t.Fatalf("the review was not stored with an error: judged=%d", hub.judgeCalls.Load())
		}
		s.Close()
		s = restartOnStore(t, hub, st)
		if state := readStaleTodo(t, s, todoID).Supervision.State; state != "pending_review" {
			t.Fatalf("the review stored with an error is not there after the restart: state=%q", state)
		}
		abortedNextToParent(t, s, hub, database, todoID, peerID, "01a27901-review-child", parent)
	})
}

// TestJudgmentStoredWithAnErrorClosesItsRound: a write of the turn ledger that the store keeps and answers with an
// error is read back: the judgment and the close of its round stand, across a restart, so the round is not judged again
// next to a later aborted child.
func TestJudgmentStoredWithAnErrorClosesItsRound(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-stored-parent", "01a27901-stored-peer"
	var st *ledgerStore
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"not_done","reason":"incomplete"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	st.turnsErr.Store(true)
	parent, _ := roundEnds(t, s, hub, todoID, parentID, peerID, "stored", false)
	if !runLoopFor(t, s, 5*time.Second, func() bool {
		return hub.judgeCalls.Load() >= 1 && st.turnsErred.Load() >= 1 && readStaleTodo(t, s, todoID).Supervision.ResumedAt == nil
	}) {
		t.Fatalf("the judgment was not stored with an error: judged=%d", hub.judgeCalls.Load())
	}
	if judged := hub.judgeCalls.Load(); judged != 1 {
		t.Fatalf("a judgment the store kept was judged again: judged=%d", judged)
	}
	s.Close()
	s = restartOnStore(t, hub, st)
	_ = readStaleTodo(t, s, todoID)
	judgeSays(hub, `{"verdict":"done","reason":"round 1 judged again"}`)
	abortedNextToParent(t, s, hub, database, todoID, peerID, "01a27901-stored-child", parent)
}

// TestUnstoredJudgmentIsJudgedAgain: a judgment whose write of the turn ledger failed in an outage is not kept in
// memory either, and asks for no review: once the store heals the turn is judged again and its review asked for, with
// no restart, when another task's write of the ledger comes first and the hub restarts, and when the outage kept the
// ledger from being read back too.
func TestUnstoredJudgmentIsJudgedAgain(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	for _, c := range []struct {
		name            string
		restart, unread bool
	}{
		{"healed_without_a_restart", false, false},
		{"another_task_writes_the_ledger_then_restart", true, false},
		{"ledger_unreadable_too", false, true},
	} {
		restart := c.restart
		t.Run(c.name, func(t *testing.T) {
			parentID, childID := "01a27901-unstored-parent", "01a27901-unstored-child"
			var st *ledgerStore
			s, hub, _, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 verified"}`,
				func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID)
			linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
			now := time.Now().UTC()
			hub.setConnectedAt("box", now)
			pWork := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, now, 11)
			cWork := proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
				IsSubagent: true, ParentSessionID: parentID, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 5}
			hub.setSessions("box", pWork, cWork)
			rr5NodeSessions(s, "box", pWork, cWork)
			s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

			st.outage.Store(true)
			st.unreadDown.Store(c.unread)
			t1, t2 := now.Add(time.Second), now.Add(2*time.Second)
			hub.setItems(parentID, closedCodexItems(t1, "unstored-p1", "Round 1 completed cleanly.")...)
			hub.setItems(childID, abortedCodexItems(t2, "unstored-c1-abort", "Child aborted")...)
			parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 21)
			child := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
			hub.setSessions("box", child, parent)
			rr5NodeSessions(s, "box", child, parent)
			if !runLoopFor(t, s, 5*time.Second, func() bool { return hub.judgeCalls.Load() >= 1 && st.refused.Load() >= 1 }) {
				t.Fatalf("the judgment did not meet the outage: judged=%d", hub.judgeCalls.Load())
			}
			if state := readStaleTodo(t, s, todoID).Supervision.State; state == "pending_review" {
				t.Fatalf("an unstored judgment asked for its review: state=%q", state)
			}
			st.down.Store(false)
			if restart {
				otherID := "01a27901-unstored-other"
				at := time.Now().UTC()
				hub.setItems(otherID, closedCodexItems(at, "other-p0", "Other ready.")...)
				hub.setSessions("box", child, parent, rr5Codex(otherID, "box", "Other", proto.StatusWorking, proto.StateWorking, at, 10))
				if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
					"machine": "box", "session_id": otherID, "text": "Do the other task",
					"task": map[string]any{"title": "Other task", "done_when": []string{"done"}},
				}); err != nil {
					t.Fatalf("agent_send other: %v", err)
				}
				s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: otherID})
				done := rr5Codex(otherID, "box", "Other", proto.StatusIdle, proto.StateIdle, at.Add(time.Second), 11)
				hub.setItems(otherID, closedCodexItems(at.Add(time.Second), "other-p1", "Other done.")...)
				hub.setSessions("box", child, parent, done)
				rr5NodeSessions(s, "box", child, parent, done)
				before := hub.judgeCalls.Load()
				if !runLoopFor(t, s, 5*time.Second, func() bool { return hub.judgeCalls.Load() > before }) {
					t.Fatal("the other task's turn was not taken up")
				}
				s.Close()
				s = restartOnStore(t, hub, st)
				_ = readStaleTodo(t, s, todoID)
				hub.setSessions("box", child, parent)
				rr5NodeSessions(s, "box", child, parent)
			}
			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)
			if !runLoopFor(t, s, 3*time.Second, func() bool {
				cur := readStaleTodo(t, s, todoID)
				return cur.Supervision.State == "pending_review" && cur.Supervision.ResumedAt == nil
			}) {
				cur := readStaleTodo(t, s, todoID)
				t.Fatalf("an unstored judgment stranded the task: state=%q resumed=%v judged=%d",
					cur.Supervision.State, cur.Supervision.ResumedAt != nil, hub.judgeCalls.Load())
			}
		})
	}
}

// TestRoundCloseOutlivesAnUnreadableRecordAndARestart: a judgment whose round record cannot be read as it closes the
// round, the hub restarted before it can be, still closes it: the turn ledger keeps the close with the judgment.
func TestRoundCloseOutlivesAnUnreadableRecordAndARestart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-unread-parent", "01a27901-unread-peer"
	var st *ledgerStore
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	s.Close()
	s = restartOnStore(t, hub, st) // the round record is read again only when needed
	_ = readStaleTodo(t, s, todoID)
	st.roundsUnread.Store(true)
	parent, _ := roundEnds(t, s, hub, todoID, parentID, peerID, "unread", false)
	if !runLoopFor(t, s, 5*time.Second, func() bool {
		return hub.judgeCalls.Load() >= 1 && st.roundsRefused.Load() >= 1 && readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	}) {
		t.Fatalf("round 1 was not judged with its record unreadable: judged=%d refused=%d", hub.judgeCalls.Load(), st.roundsRefused.Load())
	}
	s.Close()
	s = restartOnStore(t, hub, database) // the store heals after the restart: the first hub's memory is gone
	_ = readStaleTodo(t, s, todoID)
	abortedNextToParent(t, s, hub, database, todoID, peerID, "01a27901-unread-child", parent)
}

// TestDeferredReviewClosesBeforeAReworkThatFollowsIt: a review deferred for the owner's input and then sent closes its
// round as it is sent, before the review is asked for, so a rework that lands while the review is being written still
// opens round 2 where it read the parent, and the parent's round 2 end next to an aborted child is judged once.
func TestDeferredReviewClosesBeforeAReworkThatFollowsIt(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, childID := "01a27901-defer-parent", "01a27901-defer-child"
	var st *ledgerStore
	s, hub, _, todoID := ledgerTask(t, `{"verdict":"done","reason":"verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID)
	ctx := t.Context()
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork)
	rr5NodeSessions(s, "box", pWork)
	s.UserSpoke(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID}) // the owner spoke: the review waits
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	t1 := now.Add(time.Second)
	hub.setItems(parentID, closedCodexItems(t1, "defer-p1", "Round 1 deferred.")...)
	idle := rr5Codex(parentID, "box", "Codex parent", proto.StatusIdle, proto.StateIdle, t1, 21)
	hub.setSessions("box", idle)
	rr5NodeSessions(s, "box", idle)
	var resultID string
	if !runLoopFor(t, s, 5*time.Second, func() bool {
		report, _ := rr5RawTodo(t, s, todoID)["result_report"].(map[string]any)
		resultID, _ = report["id"].(string)
		return hub.judgeCalls.Load() >= 1 && resultID != ""
	}) {
		t.Fatal("no deferred result to send")
	}

	entered, release := st.holdTurnsAfterReview()
	defer release()
	if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/send-result", map[string]any{"result_id": resultID}); code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("POST send-result = %d: %s", code, body)
	}
	if !pollUntil(3*time.Second, func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("sending the result did not ask for the review")
	}
	reworkTask(t, s, todoID, "Fix round 2") // while the review asked for is still being written
	linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
	t3 := time.Now().UTC()
	hub.setItems(parentID, closedCodexItems(t3, "defer-p2", "Round 2 parent done.")...)
	parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t3, 31)
	cWork := proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
		IsSubagent: true, ParentSessionID: parentID, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3, Rev: 9}
	hub.setSessions("box", cWork, parent)
	rr5NodeSessions(s, "box", cWork, parent)
	release()
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 2)

	before := hub.judgeCalls.Load()
	t4 := time.Now().UTC()
	hub.setItems(childID, abortedCodexItems(t4, "defer-c2-abort", "Child aborted in round 2")...)
	child := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t4, 10)
	hub.setSessions("box", child, parent)
	rr5NodeSessions(s, "box", child, parent)
	var resultID2 string
	ok := runLoopFor(t, s, 4*time.Second, func() bool {
		if hub.judgeCalls.Load()-before < 1 {
			return false
		}
		cur := readStaleTodo(t, s, todoID)
		report, _ := rr5RawTodo(t, s, todoID)["result_report"].(map[string]any)
		resultID2, _ = report["id"].(string)
		return cur.Supervision.State == "pending_review" && cur.Supervision.ResumedAt == nil || resultID2 != "" && resultID2 != resultID
	})
	if judged := hub.judgeCalls.Load() - before; !ok || judged != 1 {
		cur := readStaleTodo(t, s, todoID)
		t.Fatalf("the deferred review's close took round 2's start: judged=%d state=%q resumed=%v", judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil)
	}
}

// TestJudgmentWrittenAgainBeforeItsReview: a write of the turn ledger carrying a judgment that the store refuses once is
// written again before anything the judgment causes: the turn is judged once, and its round stays closed across a
// restart, so the parent's end is not judged again next to a later aborted child.
func TestJudgmentWrittenAgainBeforeItsReview(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-again-parent", "01a27901-again-peer"
	var st *ledgerStore
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"not_done","reason":"needs follow-up"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	st.turnsRefuse.Store(true)
	parent, _ := roundEnds(t, s, hub, todoID, parentID, peerID, "again", false)
	if !runLoopFor(t, s, 5*time.Second, func() bool {
		return hub.judgeCalls.Load() >= 1 && st.refused.Load() >= 1 && readStaleTodo(t, s, todoID).Supervision.ResumedAt == nil
	}) {
		t.Fatalf("the judgment refused once was not written again: judged=%d refused=%d", hub.judgeCalls.Load(), st.refused.Load())
	}
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)
	runLoopFor(t, s, 1200*time.Millisecond, func() bool { return hub.judgeCalls.Load() > 1 })
	if judged := hub.judgeCalls.Load(); judged != 1 {
		t.Fatalf("a judgment written again was judged %d times, want 1", judged)
	}
	s.Close()
	s = restartOnStore(t, hub, st)
	_ = readStaleTodo(t, s, todoID)
	abortedNextToParent(t, s, hub, database, todoID, peerID, "01a27901-again-child", parent)
}

// TestRecheckStoresItsCloseBeforeItsReview: a Re-check of a task with no turn on the ledger closes the round alone; in an
// outage that refuses that close it asks for no review and says it applied nothing. Once the store heals, the next
// Re-check stores the close and asks for the review, and the parent's end it judged is not judged again next to a later
// aborted child after a restart.
func TestRecheckStoresItsCloseBeforeItsReview(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-recheck-parent", "01a27901-recheck-peer"
	var st *ledgerStore
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	t1 := time.Now().UTC()
	hub.setConnectedAt("box", t1)
	hub.setItems(parentID, closedCodexItems(t1, "recheck-p1", "Parent round 1 done.")...)
	hub.setItems(peerID, closedCodexItems(t1, "recheck-a1", "Peer round 1 done.")...)
	parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 21)
	peer := exitedRow("box", peerID, "Peer", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 21)
	hub.setSessions("box", peer, parent)
	recheck := func() bool {
		t.Helper()
		code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", map[string]any{"apply": true})
		var out struct {
			Applied bool `json:"applied"`
		}
		if code != http.StatusOK || json.Unmarshal(body, &out) != nil {
			t.Fatalf("POST done-check = %d: %s", code, body)
		}
		return out.Applied
	}
	st.outage.Store(true)
	if recheck() {
		t.Fatal("a Re-check whose close the store refused says it applied")
	}
	if state := readStaleTodo(t, s, todoID).Supervision.State; state == "pending_review" || st.refused.Load() == 0 {
		t.Fatalf("a Re-check whose close the store refused asked for the review: state=%q refused=%d", state, st.refused.Load())
	}
	st.down.Store(false)
	if !recheck() {
		t.Fatal("the Re-check did not apply once the store healed")
	}
	waitSettleUntil(t, "the review asked for", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	s.Close()
	s = restartOnStore(t, hub, st)
	_ = readStaleTodo(t, s, todoID)
	abortedNextToParent(t, s, hub, database, todoID, peerID, "01a27901-recheck-child", parent)
}

// TestDeferredReviewClosesAfterARelinkWhileItWaits: a parent written again while its review waits for the owner keeps
// the start read before (it stayed linked); the review sent then closes the round as it is sent, after that write, so
// the start is read again at the parent's judged end, which is not judged again next to a later aborted child.
func TestDeferredReviewClosesAfterARelinkWhileItWaits(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-waits-parent", "01a27901-waits-peer"
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"verified"}`, nil, parentID, peerID)
	ctx := t.Context()
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, now, 11)
	aWork := rr5Codex(peerID, "box", "Peer", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork, aWork)
	rr5NodeSessions(s, "box", pWork, aWork)
	s.UserSpoke(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID}) // the owner spoke: the review waits
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	parent, _ := endRound(s, hub, parentID, peerID, "waits", now)
	var resultID string
	if !runLoopFor(t, s, 5*time.Second, func() bool {
		report, _ := rr5RawTodo(t, s, todoID)["result_report"].(map[string]any)
		resultID, _ = report["id"].(string)
		return hub.judgeCalls.Load() >= 1 && resultID != ""
	}) {
		t.Fatal("no deferred result to send")
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+parentID, nil); code != http.StatusOK {
		t.Fatalf("PUT parent while the review waits = %d: %s", code, body)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/send-result", map[string]any{"result_id": resultID}); code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("POST send-result = %d: %s", code, body)
	}
	waitSettleUntil(t, "the review asked for", 5*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	s.Close()
	s = restartOnStore(t, hub, database)
	_ = readStaleTodo(t, s, todoID)
	abortedNextToParent(t, s, hub, database, todoID, peerID, "01a27901-waits-child", parent)
}

// TestCloseStopsTheJudgmentBeingMade: a service closed while a judgment of it is being made waits for that judgment,
// which, ending after the close, applies nothing: the service started next judges the turn and asks for its review,
// which can be accepted (no write of the closed service came after the next one read the store).
func TestCloseStopsTheJudgmentBeingMade(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-closing-parent", "01a27901-closing-peer"
	var st *ledgerStore
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	entered, release := st.holdRunUntilRelease()
	defer release()
	roundEnds(t, s, hub, todoID, parentID, peerID, "closing", false)
	if !pollUntil(5*time.Second, func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("no judgment began")
	}
	callsAtClose := hub.judgeCalls.Load()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		s.Close()
	}()
	if pollUntil(300*time.Millisecond, func() bool {
		select {
		case <-closed:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("the service closed while a judgment of it was being made")
	}
	release()
	<-closed
	st.trackPostClose.Store(true)
	if pollUntil(300*time.Millisecond, func() bool {
		return hub.judgeCalls.Load()-callsAtClose != 0 || st.postCloseWrites.Load() != 0
	}) {
		t.Fatalf("the closed service remained active after Close returned: model_calls=%d store_writes=%d",
			hub.judgeCalls.Load()-callsAtClose, st.postCloseWrites.Load())
	}
	st.trackPostClose.Store(false)
	s = restartOnStore(t, hub, st)
	if state := readStaleTodo(t, s, todoID).Supervision.State; state == "pending_review" {
		t.Fatalf("the closed service's judgment asked for its review: state=%q", state)
	}
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)
	ok := runLoopFor(t, s, 4*time.Second, reviewPendingAgain(s, t, todoID))
	if err := acceptTask(t, s, todoID); !ok || err != nil {
		cur := readStaleTodo(t, s, todoID)
		t.Fatalf("the turn was not judged again after the close: state=%q judged=%d accept=%v receipts=%+v",
			cur.Supervision.State, hub.judgeCalls.Load(), err, readTodoReceipts(t, database, todoID))
	}
}

// TestCloseWaitsForTheOwnersResultRelease: the owner sends a deferred result, and the service is closed while the
// release is being written (held at the turn ledger's write after its pending review). Closing waits for the release,
// as for a judgment, so nothing of the closed service is written after the next one reads the store; that one finds
// the review asked for, and its supervisor's next review is written over it.
func TestCloseWaitsForTheOwnersResultRelease(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-release-parent", "01a27901-release-peer"
	var st *ledgerStore
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	ctx := t.Context()
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, now, 11)
	aWork := rr5Codex(peerID, "box", "Peer", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork, aWork)
	rr5NodeSessions(s, "box", pWork, aWork)
	s.UserSpoke(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID}) // the owner spoke: the review waits
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	endRound(s, hub, parentID, peerID, "release", now)
	var resultID string
	if !runLoopFor(t, s, 5*time.Second, func() bool {
		report, _ := rr5RawTodo(t, s, todoID)["result_report"].(map[string]any)
		resultID, _ = report["id"].(string)
		return hub.judgeCalls.Load() >= 1 && resultID != ""
	}) {
		t.Fatal("no deferred result to send")
	}
	entered, release := st.holdTurnsAfterReview()
	defer release()
	if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/send-result", map[string]any{"result_id": resultID}); code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("POST send-result = %d: %s", code, body)
	}
	if !pollUntil(5*time.Second, func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("the release never reached its pending review")
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		s.Close()
	}()
	if pollUntil(500*time.Millisecond, func() bool {
		select {
		case <-closed:
			return true
		default:
			return false
		}
	}) {
		release()
		t.Fatal("the service closed while the owner's result release was still being written")
	}
	release()
	<-closed
	s = restartOnStore(t, hub, database)
	if state := readStaleTodo(t, s, todoID).Supervision.State; state != "pending_review" {
		t.Fatalf("the released review is not what the next service reads: state=%q", state)
	}
	res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "rework", "note": "One more check after the restart",
	})
	if state := readStaleTodo(t, s, todoID).Supervision.State; err != nil || state != "rework" {
		t.Fatalf("a review after the close: state=%q err=%v res=%s", state, err, res)
	}
}

// TestCloseEndsTheRetryOfAFailedJudgment: a judgment whose model call fails (a reply with no verdict) as the service
// closes is not asked again, and nothing of it is written. Close does not wait out the three seconds before the
// second ask, longer than its two-second drain, and the turn ledger counts no failed judgment for the next service.
func TestCloseEndsTheRetryOfAFailedJudgment(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-retryclose-parent", "01a27901-retryclose-peer"
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"unused"}`, nil, parentID, peerID)
	asked, answer, calls := heldJudge(t, hub)
	roundEnds(t, s, hub, todoID, parentID, peerID, "retryclose", false)
	if !pollUntil(5*time.Second, func() bool { return isClosed(asked) }) {
		t.Fatal("no judgment asked the model")
	}
	closing, closed := time.Now(), make(chan struct{})
	go func() {
		defer close(closed)
		s.Close()
	}()
	answer() // before or after Close stops the judgments: either way the failed call is not asked again
	<-closed
	if took := time.Since(closing); took >= 2*time.Second {
		pollUntil(3*time.Second, func() bool { return calls.Load() > 1 }) // the judgment Close gave up on goes on
		t.Errorf("Close waited %s, its whole drain, for a failed judgment's second ask", took)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the closed service asked the model %d times, want only the call made before the close", n)
	}
	var doc struct {
		Turns map[string]struct {
			JudgeFailures int    `json:"judge_failures"`
			JudgeError    string `json:"judge_error"`
		} `json:"turns"`
	}
	if ok, err := database.Setting(t.Context(), "assistant.task_turns", &doc); err != nil {
		t.Fatal(err)
	} else if e := doc.Turns[todoID]; ok && (e.JudgeFailures != 0 || e.JudgeError != "") {
		t.Errorf("the closed service counted a failed judgment in the turn ledger: %d (%q)", e.JudgeFailures, e.JudgeError)
	}
}

// heldJudge has hub's model answer the done judge with no verdict, its first call (asked: it came) only once answer
// is called; calls counts the judge's calls.
func heldJudge(t *testing.T, hub *rrHub) (asked <-chan struct{}, answer func(), calls *atomic.Int32) {
	t.Helper()
	came, held := make(chan struct{}), make(chan struct{})
	answer = sync.OnceFunc(func() { close(held) })
	calls = new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); strings.Contains(string(body), "verdict") && calls.Add(1) == 1 {
			close(came)
			<-held
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": []any{map[string]any{"type": "text", "text": "no verdict here"}}, "stop_reason": "end_turn",
		})
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(answer) // runs first: the call held ends before the server closes
	hub.resumeFakeHub.mu.Lock()
	hub.hello.Models.AI.BaseURL = srv.URL
	hub.resumeFakeHub.mu.Unlock()
	return came, answer, calls
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// TestRecheckOvertakenByAParkAppliesNothing: a Re-check reads the task, and its supervisor parks the task while the
// Re-check is still judging (held at its read of the task's run). A park writes a review without a new rework round, so
// the Re-check's judgment is of a round that is over: it applies nothing, says so, and the task stays parked. The
// sweep that looks at the round's ends next keeps them as ended before the park, and judges nothing.
func TestRecheckOvertakenByAParkAppliesNothing(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-parked-parent", "01a27901-parked-peer"
	var st *ledgerStore
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	t1 := time.Now().UTC()
	hub.setConnectedAt("box", t1)
	hub.setItems(parentID, closedCodexItems(t1, "parked-p1", "Parent round 1 done.")...)
	hub.setItems(peerID, closedCodexItems(t1, "parked-a1", "Peer round 1 done.")...)
	parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 21)
	peer := exitedRow("box", peerID, "Peer", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 21)
	hub.setSessions("box", peer, parent)
	entered, release := st.holdRun()
	defer release()
	applied := make(chan bool, 1)
	go func() {
		code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", map[string]any{"apply": true})
		var out struct {
			Applied bool `json:"applied"`
		}
		if code != http.StatusOK || json.Unmarshal(body, &out) != nil {
			t.Errorf("POST done-check = %d: %s", code, body)
		}
		applied <- out.Applied
	}()
	if !pollUntil(5*time.Second, func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("the Re-check never began its judgment")
	}
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "parked", "until": "2h", "waiting_on": "external_event", "reason": "Waiting on CI",
		"evidence": map[string]any{"kind": "external_event", "target": "CI pipeline", "url": "https://example.com/ci/runs/1",
			"wake": "CI pipeline turns green", "next_actor": "external"},
	}); err != nil {
		release()
		t.Fatalf("park while the Re-check judges: %v (%s)", err, res)
	}
	release()
	if <-applied {
		t.Fatal("a Re-check overtaken by a park says it applied")
	}
	if state := readStaleTodo(t, s, todoID).Supervision.State; state != "parked" {
		t.Fatalf("a Re-check overtaken by a park wrote over it: state=%q", state)
	}
	// Run until the sweep took up one of the round's ends (as ended before the park, or as a turn to judge), and then
	// stop it: the end of Run waits for the recoveries and judgments it began, so whatever it does with that end is done.
	calls := hub.judgeCalls.Load()
	runCtx, stopRun := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		s.Run(runCtx)
	}()
	tookUp := pollUntil(10*time.Second, func() bool {
		doc, _ := readTaskTurnsDoc(t, database)
		key := doc.Turns[todoID].Key
		return key == "parked-p1" || key == "parked-a1"
	})
	stopRun()
	<-ran
	if !tookUp {
		t.Fatal("the sweep never took up the parked round's ends")
	}
	if state := readStaleTodo(t, s, todoID).Supervision.State; state != "parked" || hub.judgeCalls.Load() != calls {
		t.Fatalf("the sweep judged the parked round again: state=%q judged=%d", state, hub.judgeCalls.Load()-calls)
	}
}
