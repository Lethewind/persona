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

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// holdingDevices is rrDevices whose next Sessions call for a machine is held until released (armSessionsHold): the read
// taskCompletionCurrent makes.
type holdingDevices struct {
	*rrDevices
	mu      sync.Mutex
	active  bool
	target  string
	entered chan struct{}
	release chan struct{}
}

func (d *holdingDevices) armSessionsHold(machine string) (entered <-chan struct{}, release func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.active = true
	d.target = machine
	d.entered = make(chan struct{})
	d.release = make(chan struct{})
	rel := d.release
	var once sync.Once
	return d.entered, func() { once.Do(func() { close(rel) }) }
}

func (d *holdingDevices) Sessions(id string) ([]proto.Session, bool) {
	d.mu.Lock()
	match := d.active && (d.target == "" || d.target == id)
	var entered, release chan struct{}
	if match {
		d.active = false
		entered, release = d.entered, d.release
	}
	d.mu.Unlock()
	if match {
		close(entered)
		<-release
	}
	return d.rrDevices.Sessions(id)
}

// restartOnHoldingHub starts a service on hub and st whose devices can hold a sessions read.
func restartOnHoldingHub(t *testing.T, hub *holdingHub, st assistant.Store) (*assistant.Service, *holdingDevices) {
	t.Helper()
	base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	devs := &holdingDevices{rrDevices: &rrDevices{settleIntegrationDevices: base, rr: hub.rrHub}}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(s.Close)
	return s, devs
}

// holdingHub is rrHub whose next node call of a method, for one session, is held until released (armHold), or every
// such call (armHoldEvery).
type holdingHub struct {
	*rrHub

	holdMu         sync.Mutex
	holdMethod     string
	holdTargetSess string
	holdActive     bool
	holdEvery      bool
	holdEntered    chan struct{}
	holdIn         bool // holdEntered is closed
	holdRelease    chan struct{}
}

func (h *holdingHub) armHold(method, sessionID string) (entered <-chan struct{}, release func()) {
	h.holdMu.Lock()
	defer h.holdMu.Unlock()
	h.holdMethod = method
	h.holdTargetSess = sessionID
	h.holdActive, h.holdEvery, h.holdIn = true, false, false
	h.holdEntered = make(chan struct{})
	h.holdRelease = make(chan struct{})
	rel := h.holdRelease
	var once sync.Once
	return h.holdEntered, func() { once.Do(func() { close(rel) }) }
}

// armHoldEvery is armHold for every call of method for sessionID until released, not only the next one: entered
// closes as the first is held.
func (h *holdingHub) armHoldEvery(method, sessionID string) (entered <-chan struct{}, release func()) {
	entered, release = h.armHold(method, sessionID)
	h.holdMu.Lock()
	h.holdEvery = true
	h.holdMu.Unlock()
	return entered, release
}

func (h *holdingHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	h.holdMu.Lock()
	match := h.holdActive && p.Method == h.holdMethod
	if match && h.holdTargetSess != "" {
		var args struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(raw, &args)
		match = args.SessionID == h.holdTargetSess
	}
	var release chan struct{}
	if match {
		h.holdActive = h.holdEvery
		release = h.holdRelease
		if !h.holdIn {
			h.holdIn = true
			close(h.holdEntered)
		}
	}
	h.holdMu.Unlock()
	if match {
		<-release
	}
	return h.rrHub.DeviceCall(ctx, p)
}

// waitChan waits up to d for ch to close, and fails the test otherwise.
func waitChan(t *testing.T, what string, d time.Duration, ch <-chan struct{}) {
	t.Helper()
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ch:
	case <-tm.C:
		t.Fatalf("timed out waiting for %s", what)
	}
}

// startBusHubRun runs s under BusHub.Run against hubURL until stop is called; stopped closes once Run returned.
func startBusHubRun(t *testing.T, s *assistant.Service, hubURL string) (stop func(), stopped <-chan struct{}, errCh <-chan error) {
	t.Helper()
	mgrCtx, cancelMgr := context.WithCancel(t.Context())
	t.Cleanup(cancelMgr)
	b := assistant.NewBusHub(assistant.BusOptions{Hub: hubURL, Token: "test-only", Backoff: 10 * time.Millisecond})
	done := make(chan struct{})
	res := make(chan error, 1)
	go func() {
		defer close(done)
		res <- b.Run(mgrCtx, s)
	}()
	if err := b.Wait(mgrCtx); err != nil {
		t.Fatalf("BusHub.Wait: %v", err)
	}
	return cancelMgr, done, res
}

// taskTurnsDocView is what the tests read of the turn ledger (assistant.task_turns).
type taskTurnsDocView struct {
	Turns map[string]struct {
		State         string `json:"state"`
		Key           string `json:"key"`
		JudgeFailures int    `json:"judge_failures"`
		JudgeError    string `json:"judge_error"`
	} `json:"turns"`
}

// readTaskTurnsDoc reads the turn ledger from the database; false: there is none.
func readTaskTurnsDoc(t *testing.T, database *db.DB) (taskTurnsDocView, bool) {
	t.Helper()
	var doc taskTurnsDocView
	ok, err := database.Setting(t.Context(), "assistant.task_turns", &doc)
	if err != nil {
		t.Fatalf("read assistant.task_turns: %v", err)
	}
	return doc, ok
}

// TestManagerStopEndsTheRetryOfAFailedJudgment: a manager stopped while a judgment's model call fails ends the wait
// before asking again at once, well inside its drain: no second model call, and no failure written to the turn ledger.
func TestManagerStopEndsTheRetryOfAFailedJudgment(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r2retry-parent", "01a27901-r2retry-peer"
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"unused"}`, nil, parentID, peerID)
	stopMgr, stopped, _ := startBusHubRun(t, s, helloHub(t))

	asked, answer, calls := heldJudge(t, hub)
	roundEnds(t, s, hub, todoID, parentID, peerID, "r2retry", false)
	waitChan(t, "first judgeTaskDone model call", 5*time.Second, asked)

	stopAt := time.Now()
	stopMgr()
	answer()
	waitChan(t, "BusHub.Run stop", 5*time.Second, stopped)
	if elapsed := time.Since(stopAt); elapsed >= 2*time.Second {
		t.Errorf("BusHub.Run waited %s (hit drain timeout on retry wait)", elapsed)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("stopped manager asked model %d times, want 1", n)
	}
	if doc, ok := readTaskTurnsDoc(t, database); ok {
		if e := doc.Turns[todoID]; e.JudgeFailures != 0 || e.JudgeError != "" {
			t.Errorf("stopped manager wrote JudgeFailures=%d (%q) to Postgres", e.JudgeFailures, e.JudgeError)
		}
	}
}

// TestSupersededManagerStopsTheJudgmentBeingMade: a manager the hub replaces (bus.CloseReplaced, its own context not
// ended) returns bus.ErrSuperseded at once, and its supervision of tasks stops as on any stop: a judgment it held asks
// no model and asks for no review.
func TestSupersededManagerStopsTheJudgmentBeingMade(t *testing.T) {
	t.Setenv(bus.EnvEpochMode, "enforce")
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r2sup-parent", "01a27901-r2sup-peer"
	var st *ledgerStore
	s, hub, _, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)

	kick := make(chan struct{})
	var kickOnce sync.Once
	doKick := func() { kickOnce.Do(func() { close(kick) }) }
	t.Cleanup(doKick)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("test-hub", conn)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == assistantwire.MethodHello {
				return map[string]any{"owner": "Owner", "locale": "en", "bus_epoch": 1, "assistant": map[string]any{"machine_id": "server"}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		serveDone := make(chan error, 1)
		go func() { serveDone <- peer.Serve(r.Context(), conn) }()
		select {
		case <-kick:
			_ = ws.Close(bus.CloseReplaced, bus.FormatReplacedReason(2, 1, "otherinst", false))
		case <-r.Context().Done():
		}
		<-serveDone
	}))
	t.Cleanup(srv.Close)

	// The manager's own context does not end: BusHub.Run ends its run itself when the hub replaces it.
	outerCtx, outerCancel := context.WithCancel(t.Context())
	t.Cleanup(outerCancel)
	b := assistant.NewBusHub(assistant.BusOptions{Hub: srv.URL, Token: "test-only", Backoff: 10 * time.Millisecond})
	errCh := make(chan error, 1)
	go func() { errCh <- b.Run(outerCtx, s) }()
	if err := b.Wait(outerCtx); err != nil {
		t.Fatalf("BusHub.Wait: %v", err)
	}

	entered, release := st.holdRun()
	defer release()
	roundEnds(t, s, hub, todoID, parentID, peerID, "r2sup", false)
	waitChan(t, "judgment holdRun", 5*time.Second, entered)

	callsAtKick := hub.judgeCalls.Load()
	doKick()

	tm := time.NewTimer(10 * time.Second)
	defer tm.Stop()
	select {
	case err := <-errCh:
		if !errors.Is(err, bus.ErrSuperseded) {
			t.Fatalf("BusHub.Run returned %v, want bus.ErrSuperseded", err)
		}
	case <-tm.C:
		outerCancel()
		t.Fatal("BusHub.Run deadlocked on bus.ErrSuperseded with held judgment")
	}

	release()
	pollUntil(500*time.Millisecond, func() bool { return hub.judgeCalls.Load() > callsAtKick })
	s.Close()
	if calls := hub.judgeCalls.Load() - callsAtKick; calls != 0 {
		t.Fatalf("superseded manager asked model %d time(s) after BusHub.Run stopped", calls)
	}
	if state := readStaleTodo(t, s, todoID).Supervision.State; state == "pending_review" {
		t.Fatalf("superseded manager applied pending_review after BusHub.Run stopped")
	}
}

// TestManagerStopAfterAFailedJudgmentCountsNoFailure: both model calls of a judgment fail, and the manager stops while
// the judgment checks the task's agents again before it counts the failure (taskCompletionCurrent), outlasting the
// drain: once that read ends, no failure is written to the turn ledger (deferTaskDoneJudgment).
func TestManagerStopAfterAFailedJudgmentCountsNoFailure(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r2postj-parent", "01a27901-r2postj-peer"
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	baseHub := newRRHub(t, `{"verdict":"done","reason":"unused"}`)
	hub := &holdingHub{rrHub: baseHub}
	hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setSessions("box",
		rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t0, 10),
		rr5Codex(peerID, "box", "Peer", proto.StatusIdle, proto.StateIdle, t0, 10),
	)
	hub.setItems(parentID, closedCodexItems(t0, parentID+"-t0", "Ready.")...)
	hub.setItems(peerID, closedCodexItems(t0, peerID+"-t0", "Ready.")...)
	s, devs := restartOnHoldingHub(t, hub, database)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Do task",
		"task": map[string]any{"title": "Post-judge stop test", "done_when": []string{"tests pass"}},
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
	todoID := list.Todos[0].ID
	rr5BackdateLedger(t, database)
	if c, b := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+peerID, nil); c != http.StatusOK {
		t.Fatalf("PUT peer = %d: %s", c, b)
	}

	// The model answers no verdict both times; the second call arms the hold of the next read of box's sessions, the
	// judgment's check of its agents after the call.
	var calls atomic.Int32
	holdArmed := make(chan struct{})
	var entered <-chan struct{}
	var release func()
	var armMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, _ := io.ReadAll(r.Body); strings.Contains(string(b), "verdict") {
			if calls.Add(1) == 2 {
				armMu.Lock()
				entered, release = devs.armSessionsHold("box")
				armMu.Unlock()
				close(holdArmed)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": []any{map[string]any{"type": "text", "text": "not json"}}, "stop_reason": "end_turn",
		})
	}))
	t.Cleanup(srv.Close)
	hub.resumeFakeHub.mu.Lock()
	hub.hello.Models.AI.BaseURL = srv.URL
	hub.resumeFakeHub.mu.Unlock()

	stopMgr, stopped, _ := startBusHubRun(t, s, helloHub(t))
	roundEnds(t, s, baseHub, todoID, parentID, peerID, "r2postj", false)
	waitChan(t, "2nd judge attempt to arm sessions.list hold", 10*time.Second, holdArmed)
	armMu.Lock()
	ent, rel := entered, release
	armMu.Unlock()
	t.Cleanup(rel)
	waitChan(t, "post-judge taskCompletionCurrent sessions.list RPC", 5*time.Second, ent)

	// The manager stops while the judgment is past its model calls and held in that read.
	stopMgr()
	waitChan(t, "BusHub.Run stop", 8*time.Second, stopped)

	// The read ends on the stopped service, and the judgment with it.
	rel()
	pollUntil(1*time.Second, func() bool {
		doc, ok := readTaskTurnsDoc(t, database)
		return ok && doc.Turns[todoID].JudgeFailures > 0
	})
	s.Close()

	if doc, ok := readTaskTurnsDoc(t, database); ok {
		if e := doc.Turns[todoID]; e.JudgeFailures != 0 || e.JudgeError != "" {
			t.Fatalf("stopped manager wrote JudgeFailures=%d (%q) to Postgres after BusHub.Run stopped",
				e.JudgeFailures, e.JudgeError)
		}
	}
}

// TestManagerStopDisarmsTheSettleTimers: a turn end arms its settle timer (scheduleTaskTurnSettle), and the manager
// stops before it fires: it never fires, and the stopped service writes no turn and no receipt.
func TestManagerStopDisarmsTheSettleTimers(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r2timer-parent", "01a27901-r2timer-peer"
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"verified"}`, nil, parentID, peerID)
	// A 350ms settle delay: the timer TurnEnded arms would fire after BusHub.Run has returned.
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 350}); err != nil {
		t.Fatal(err)
	}
	hub.resumeFakeHub.mu.Lock()
	hub.hello.DoneDelayMS = 350
	hub.resumeFakeHub.mu.Unlock()

	stopMgr, stopped, _ := startBusHubRun(t, s, helloHub(t))

	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Parent", proto.StatusWorking, proto.StateWorking, now, 11)
	aWork := rr5Codex(peerID, "box", "Peer", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork, aWork)
	rr5NodeSessions(s, "box", pWork, aWork)
	s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

	doneAt := now.Add(20 * time.Millisecond)
	hub.setItems(parentID, closedCodexItems(doneAt, "r2timer-parent", "Work done.")...)
	hub.setItems(peerID, closedCodexItems(doneAt, "r2timer-peer", "Peer done.")...)
	pDone := exitedRow("box", parentID, "Parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, doneAt, 21)
	aDone := exitedRow("box", peerID, "Peer", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, doneAt, 21)
	hub.setSessions("box", pDone, aDone)
	rr5NodeSessions(s, "box", pDone, aDone)

	receiptsBefore := len(readTodoReceipts(t, database, todoID))
	// Arms the 350ms settle timer.
	s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

	// The manager stops while the timer is armed.
	stopMgr()
	waitChan(t, "BusHub.Run stop", 5*time.Second, stopped)

	// Past the timer's 350ms: had it fired, its turn and receipt would be written.
	fired := pollUntil(900*time.Millisecond, func() bool {
		doc, ok := readTaskTurnsDoc(t, database)
		return len(readTodoReceipts(t, database, todoID)) > receiptsBefore ||
			ok && doc.Turns[todoID].Key == "r2timer-parent"
	})
	s.Close()
	if fired {
		doc, _ := readTaskTurnsDoc(t, database)
		t.Fatalf("armed taskSettleTimer fired AFTER BusHub.Run returned and wrote to Postgres: receipts=%d->%d turn=%+v",
			receiptsBefore, len(readTodoReceipts(t, database, todoID)), doc.Turns[todoID])
	}
}

// TestManagerStopEndsTheResultReleaseUnderWay: the owner sends a result held back, and the manager stops while its
// release reads the task's run (resumeDeferredTaskAction), outlasting the drain: once the read ends, the stopped
// service asks for no review.
func TestManagerStopEndsTheResultReleaseUnderWay(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r2rel-parent", "01a27901-r2rel-peer"
	var st *ledgerStore
	s, hub, _, todoID := ledgerTask(t, `{"verdict":"done","reason":"verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	stopMgr, stopped, _ := startBusHubRun(t, s, helloHub(t))

	ctx := t.Context()
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Parent", proto.StatusWorking, proto.StateWorking, now, 11)
	aWork := rr5Codex(peerID, "box", "Peer", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork, aWork)
	rr5NodeSessions(s, "box", pWork, aWork)
	s.UserSpoke(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	endRound(s, hub, parentID, peerID, "r2rel", now)

	var resultID string
	if !pollUntil(5*time.Second, func() bool {
		report, _ := rr5RawTodo(t, s, todoID)["result_report"].(map[string]any)
		resultID, _ = report["id"].(string)
		return hub.judgeCalls.Load() >= 1 && resultID != ""
	}) {
		t.Fatal("no deferred result created")
	}

	// send-result reads the run once itself, and its release reads it again: the second read is held.
	var readCount atomic.Int32
	hold2Entered, hold2Release := make(chan struct{}), make(chan struct{})
	var relOnce sync.Once
	release2 := func() { relOnce.Do(func() { close(hold2Release) }) }
	t.Cleanup(release2)

	// The next manager, on a store that holds its second read of a run.
	stopMgr()
	waitChan(t, "initial BusHub.Run stop", 5*time.Second, stopped)

	st2 := &readNthRunStore{DB: st.DB, holdOn: 2, entered: hold2Entered, release: hold2Release, count: &readCount}
	s2 := restartOnStore(t, hub, st2)
	stopMgr2, stopped2, _ := startBusHubRun(t, s2, helloHub(t))

	if code, body := resumeHTTPJSON(t, s2, http.MethodPost, "/api/v1/todos/"+todoID+"/send-result", map[string]any{"result_id": resultID}); code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("POST send-result = %d: %s", code, body)
	}
	waitChan(t, "resumeDeferredTaskAction ReadTodoRun hold", 5*time.Second, hold2Entered)
	if state := readStaleTodo(t, s2, todoID).Supervision.State; state == "pending_review" {
		t.Fatal("the result was released before its read was held: the test holds the wrong read")
	}

	// The manager stops while the release is held in that read.
	stopMgr2()
	waitChan(t, "BusHub.Run stop while result-release is blocked", 8*time.Second, stopped2)

	// The read ends after BusHub.Run has returned.
	release2()
	wroteReview := pollUntil(1*time.Second, func() bool {
		return readStaleTodo(t, s2, todoID).Supervision.State == "pending_review"
	})
	s2.Close()
	if wroteReview {
		t.Fatalf("result-release goroutine wrote pending_review to Postgres AFTER BusHub.Run stopped and returned")
	}
}

// readNthRunStore holds its holdOn-th read of a run until release is closed.
type readNthRunStore struct {
	*db.DB
	holdOn  int32
	count   *atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (r *readNthRunStore) ReadTodoRun(ctx context.Context, id string) (db.TodoRun, error) {
	if r.count.Add(1) == r.holdOn {
		close(r.entered)
		<-r.release
	}
	return r.DB.ReadTodoRun(ctx, id)
}

// TestManagerStopEndsTheRecoveryUnderWay: a manager starts with a result the owner released on the one before it, and
// stops while its sweep's recovery reads the agent's transcript (watchTurn), outlasting the drain: once the read ends,
// the stopped service asks for no review.
func TestManagerStopEndsTheRecoveryUnderWay(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r2rec-parent", "01a27901-r2rec-peer"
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
		rr5Codex(peerID, "box", "Peer", proto.StatusIdle, proto.StateIdle, t0, 10),
	)
	hub.setItems(parentID, closedCodexItems(t0, parentID+"-t0", "Ready.")...)
	hub.setItems(peerID, closedCodexItems(t0, peerID+"-t0", "Ready.")...)
	s, _ := restartOnHoldingHub(t, hub, database)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Do task",
		"task": map[string]any{"title": "Recovery stop test", "done_when": []string{"tests pass"}},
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
	todoID := list.Todos[0].ID
	rr5BackdateLedger(t, database)
	if c, b := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+peerID, nil); c != http.StatusOK {
		t.Fatalf("PUT peer = %d: %s", c, b)
	}

	// A result held back; the service closes with the owner's send-result taken and nothing released (a send-result on
	// a stopped service is refused now: the ledger says so instead), for the next one to release.
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Parent", proto.StatusWorking, proto.StateWorking, now, 11)
	aWork := rr5Codex(peerID, "box", "Peer", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork, aWork)
	rr5NodeSessions(s, "box", pWork, aWork)
	s.UserSpoke(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
	s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
	pDone, aDone := endRound(s, baseHub, parentID, peerID, "r2rec", now)

	var resultID string
	if !runLoopFor(t, s, 5*time.Second, func() bool {
		report, _ := rr5RawTodo(t, s, todoID)["result_report"].(map[string]any)
		resultID, _ = report["id"].(string)
		return hub.judgeCalls.Load() >= 1 && resultID != ""
	}) {
		t.Fatal("no deferred result created")
	}
	s.Close()
	markResultReleased(t, database, todoID, resultID)

	// The next manager, whose sweep's recovery reads the peer's transcript first (the round's representative): that
	// read is held, before anything is released.
	entered, release := hub.armHold(assistantwire.DeviceSessionItems, peerID)
	t.Cleanup(release)

	s2, _ := restartOnHoldingHub(t, hub, database)
	rr5NodeSessions(s2, "box", pDone, aDone)
	stopMgr2, stopped2, _ := startBusHubRun(t, s2, helloHub(t))
	waitChan(t, "watchTurn recovery goroutine session.items RPC", 8*time.Second, entered)
	if state := readStaleTodo(t, s2, todoID).Supervision.State; state == "pending_review" {
		t.Fatal("the result was released before the recovery's read was held: the test holds the wrong read")
	}

	stopMgr2()
	waitChan(t, "BusHub.Run stop while recovery goroutine is blocked", 8*time.Second, stopped2)

	// The read ends after BusHub.Run has returned.
	release()
	wroteReview := pollUntil(1*time.Second, func() bool {
		return readStaleTodo(t, s2, todoID).Supervision.State == "pending_review"
	})
	s2.Close()
	if wroteReview {
		t.Fatalf("in-flight watchTurn recovery goroutine wrote pending_review to Postgres AFTER BusHub.Run stopped and returned")
	}
}

// markResultReleased marks task id's held result released on the turn ledger in the database, as a send-result taken
// before its service stopped leaves it: the next service releases it.
func markResultReleased(t *testing.T, database *db.DB, id, resultID string) {
	t.Helper()
	var doc map[string]any
	if ok, err := database.Setting(t.Context(), "assistant.task_turns", &doc); err != nil || !ok {
		t.Fatalf("read assistant.task_turns: ok=%v err=%v", ok, err)
	}
	turns, _ := doc["turns"].(map[string]any)
	turn, _ := turns[id].(map[string]any)
	judged, _ := turn["judged"].(map[string]any)
	deferred, _ := judged["deferred"].(map[string]any)
	if deferred == nil || deferred["result_id"] != resultID {
		t.Fatalf("no held result %s on the ledger: %v", resultID, turn)
	}
	deferred["released"] = true
	if err := database.PutSetting(t.Context(), "assistant.task_turns", doc); err != nil {
		t.Fatalf("mark the result released: %v", err)
	}
}

// TestManagerStopEndsTheReCheckUnderWay: the owner's Re-check (POST done-check with apply) reads the task's run when the
// manager stops: it asks no model and asks for no review after the stop.
func TestManagerStopEndsTheReCheckUnderWay(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	parentID, peerID := "01a27901-r2dc-parent", "01a27901-r2dc-peer"
	var st *ledgerStore
	s, hub, _, todoID := ledgerTask(t, `{"verdict":"done","reason":"recheck verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	stopMgr, stopped, _ := startBusHubRun(t, s, helloHub(t))

	// The agents stopped with a closed turn whose end was not heard.
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	hub.setItems(parentID, closedCodexItems(now, "r2dc-parent", "Done.")...)
	hub.setItems(peerID, closedCodexItems(now, "r2dc-peer", "Done.")...)
	pDone := exitedRow("box", parentID, "Parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, now, 21)
	aDone := exitedRow("box", peerID, "Peer", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, now, 21)
	hub.setSessions("box", pDone, aDone)
	rr5NodeSessions(s, "box", pDone, aDone)

	entered, release := st.holdRun()
	t.Cleanup(release)
	callsAtStart := hub.judgeCalls.Load()
	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		_, _ = resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", map[string]any{"apply": true})
	}()
	waitChan(t, "done-check ReadTodoRun hold", 5*time.Second, entered)

	stopMgr()
	waitChan(t, "BusHub.Run stop", 5*time.Second, stopped)

	release()
	waitChan(t, "done-check request completion", 5*time.Second, reqDone)
	s.Close()

	if calls := hub.judgeCalls.Load() - callsAtStart; calls != 0 {
		t.Errorf("done-check called model %d time(s) AFTER BusHub.Run stopped", calls)
	}
	if state := readStaleTodo(t, s, todoID).Supervision.State; state == "pending_review" {
		t.Errorf("done-check wrote pending_review to Postgres AFTER BusHub.Run stopped")
	}
}
