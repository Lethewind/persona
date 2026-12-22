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
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// stopGateHub extends rrHub with programmable holds/overrides for DeviceCall, AppCall and HubBuild.
type stopGateHub struct {
	*rrHub

	hookMu       sync.Mutex
	onDeviceCall func(ctx context.Context, p assistant.DeviceCall) (handled bool, res json.RawMessage, err error)
	onAppCall    func(ctx context.Context, p assistant.AppCall) (handled bool, res json.RawMessage, err error)
	onTell       func(event string, params any)
	hubCommit    string
}

func newStopGateHub(t *testing.T) *stopGateHub {
	t.Helper()
	h := &stopGateHub{rrHub: newRRHub(t, `{"verdict":"done","reason":"verified"}`)}
	h.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	return h
}

func (h *stopGateHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	h.hookMu.Lock()
	fn := h.onDeviceCall
	h.hookMu.Unlock()
	if fn != nil {
		if handled, res, err := fn(ctx, p); handled {
			return res, err
		}
	}
	return h.rrHub.DeviceCall(ctx, p)
}

func (h *stopGateHub) AppCall(ctx context.Context, p assistant.AppCall) (json.RawMessage, error) {
	h.hookMu.Lock()
	fn := h.onAppCall
	h.hookMu.Unlock()
	if fn != nil {
		if handled, res, err := fn(ctx, p); handled {
			return res, err
		}
	}
	return h.rrHub.AppCall(ctx, p)
}

func (h *stopGateHub) Tell(event string, params any) error {
	h.hookMu.Lock()
	fn := h.onTell
	h.hookMu.Unlock()
	if fn != nil {
		fn(event, params)
	}
	return h.rrHub.Tell(event, params)
}

func (h *stopGateHub) HubBuild(ctx context.Context) (string, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	h.hookMu.Lock()
	c := h.hubCommit
	h.hookMu.Unlock()
	return "", c, nil
}

// stopGateGitHubExt implements assistant.ExtensionTools + GitHubGet/GitHubConnected for real-Postgres forge tests.
type stopGateGitHubExt struct {
	assistant.ExtensionTools
	connected bool
	onGet     func(ctx context.Context, path string, out any) (bool, error)
}

func (e *stopGateGitHubExt) GitHubConnected(context.Context) bool { return e.connected }
func (e *stopGateGitHubExt) GitHubGet(ctx context.Context, path string, out any) (bool, error) {
	if e.onGet != nil {
		return e.onGet(ctx, path, out)
	}
	return false, nil
}

type stopGateDevices struct {
	*rrDevices
	sgHub *stopGateHub
}

func (d *stopGateDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.sgHub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func (d *stopGateDevices) Summary(id string) (devices.Summary, bool) {
	if s, ok := d.rrDevices.Summary(id); ok {
		return s, true
	}
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, true
}

type testTaskTimings struct {
	ReportDelay, ReportRetry, AcceptTick, DeployTick, CloseEvery, CloseIdle, QuietMarkKeep time.Duration
}

func newStopGateService(t *testing.T, hub *stopGateHub, st assistant.Store, timings *testTaskTimings, fence writerlease.Fence) *assistant.Service {
	t.Helper()
	base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	opts := assistant.Options{
		Hub:              hub,
		Devices:          &stopGateDevices{rrDevices: &rrDevices{settleIntegrationDevices: base, rr: hub.rrHub}, sgHub: hub},
		Store:            func() assistant.Store { return st },
		Logf:             safeTestLogf(t),
		WriterLeaseFence: fence,
	}
	if timings != nil {
		opts.TaskTimings = *timings
	}
	s := assistant.New(opts)
	t.Cleanup(s.Close)
	return s
}

func createStopGateTodo(t *testing.T, s *assistant.Service, hub *stopGateHub, parentID, title string) string {
	t.Helper()
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setSessions("box", rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t0, 10))
	hub.setItems(parentID, closedCodexItems(t0, parentID+"-t0", "Ready.")...)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Work on task",
		"task": map[string]any{"title": title, "done_when": []string{"done"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	return soleTodoID(t, s)
}

// TestManagerStopGatesSuperviseDedupRollbackAndClear proves that supervise_dedup writes (reservation, rollback on failed
// send, delivery ACK, and reopen dedup clearing) go through Judging.Write and never overwrite Postgres
// assistant.supervision_dedup after BusHub.Run stops.
func TestManagerStopGatesSuperviseDedupRollbackAndClear(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	runSendCase := func(t *testing.T, returnErr, seedSuccessor bool) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, "01a27901-dedup-a", "Dedup stop gate task")
		// Put task into pending_review so superviseWatch emits a sigReview digest to main0001.
		rows, err := database.ListTodoSupervision(t.Context())
		if err != nil {
			t.Fatalf("ListTodoSupervision: %v", err)
		}
		var sup db.TodoSupervisionRow
		for _, r := range rows {
			if r.TodoID == todoID {
				sup = r
				break
			}
		}
		sup.State = "pending_review"
		sup.Reviews = json.RawMessage(`[{"verdict":"pending_review","at":"2026-12-20T12:00:00Z","note":"ready"}]`)
		if err := database.PutTodoSupervision(t.Context(), sup); err != nil {
			t.Fatalf("PutTodoSupervision: %v", err)
		}
		s0.Close()

		entered, release := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		rel := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(rel)
		hub.hookMu.Lock()
		hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
			if p.Method == "assistant.send" {
				enteredOnce.Do(func() { close(entered) })
				<-release
				if returnErr {
					return true, nil, errors.New("send aborted at stop")
				}
				return true, json.RawMessage(`{"ok":true}`), nil
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		var failRelays atomic.Bool
		st1 := &failKeyStore{DB: database, key: "assistant.relay", fail: &failRelays}
		s1 := newStopGateService(t, hub, st1, nil, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		waitChan(t, "supervise digest assistant.send", 8*time.Second, entered)

		// Stop Manager 1; wait until stopTasks has ended Judging (observable via done-check returning 503).
		stopMgr()
		if !pollUntil(5*time.Second, func() bool {
			code, _ := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", nil)
			return code == http.StatusServiceUnavailable
		}) {
			t.Fatal("Manager 1 Judging did not stop")
		}
		if seedSuccessor {
			var cur map[string]json.RawMessage
			if _, err := database.Setting(t.Context(), "assistant.supervision_dedup", &cur); err != nil {
				t.Fatalf("read supervise_dedup: %v", err)
			}
			if cur == nil {
				cur = map[string]json.RawMessage{}
			}
			cur["successor_dedup_key"] = json.RawMessage(`{"hash":"h-succ","at":"2026-12-20T14:00:00Z","permanent":true}`)
			if err := database.PutSetting(t.Context(), "assistant.supervision_dedup", cur); err != nil {
				t.Fatalf("seed successor supervise_dedup: %v", err)
			}
		}

		// When testing rollback, fail relay queue admission so accepted stays false and rollback() executes at stop.
		if returnErr {
			failRelays.Store(true)
		}
		rel()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		s1.Close()

		var after map[string]json.RawMessage
		if ok, err := database.Setting(t.Context(), "assistant.supervision_dedup", &after); err != nil || !ok {
			t.Fatalf("read supervise_dedup after stop: ok=%v err=%v", ok, err)
		}
		if seedSuccessor {
			if len(after["successor_dedup_key"]) == 0 {
				t.Fatalf("returnErr=%v: stopped Manager 1 clobbered successor_dedup_key in Postgres assistant.supervision_dedup", returnErr)
			}
		} else if len(after) != 0 {
			t.Fatalf("graceful stop refused dedup rollback; reservation left stranded in Postgres: %v", after)
		}
	}

	t.Run("graceful_stop_rolls_back_reservation", func(t *testing.T) { runSendCase(t, true, false) })
	t.Run("stale_rollback_does_not_clobber_successor", func(t *testing.T) { runSendCase(t, true, true) })
	t.Run("ack_after_stop", func(t *testing.T) { runSendCase(t, false, true) })

	t.Run("reopen_clear_dedup_after_stop", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, "01a27901-dedup-reopen", "Dedup reopen task")
		if code, body := resumeHTTPJSON(t, s0, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true}); code != http.StatusOK {
			t.Fatalf("close todo: %d %s", code, body)
		}
		s0.Close()

		// Seed assistant.supervision_dedup with the task's todo_ready fingerprint and a successor entry.
		readyKey := `["` + todoID + `","todo_ready"]`
		seed := map[string]json.RawMessage{
			readyKey:              json.RawMessage(`{"hash":"h1","at":"2026-12-20T12:00:00Z","todo":"` + todoID + `"}`),
			"successor_dedup_key": json.RawMessage(`{"hash":"h-succ","at":"2026-12-20T14:00:00Z"}`),
		}
		if err := database.PutSetting(t.Context(), "assistant.supervision_dedup", seed); err != nil {
			t.Fatalf("seed supervise_dedup: %v", err)
		}
		var postStopWrites atomic.Int64
		counting := &putCountingStore{DB: database, key: "assistant.supervision_dedup", count: &postStopWrites}
		s1 := newStopGateService(t, hub, counting, nil, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)

		postStopWrites.Store(0)
		_, _ = resumeHTTPJSON(t, s1, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": false})
		s1.Close()

		if n := postStopWrites.Load(); n > 0 {
			t.Fatalf("stopped Manager 1 performed %d PutSetting write(s) to assistant.supervision_dedup during reopen", n)
		}
	})
}

type failKeyStore struct {
	*db.DB
	key  string
	fail *atomic.Bool
}

func (s *failKeyStore) PutSetting(ctx context.Context, key string, v any) error {
	if s.fail.Load() && key == s.key {
		return errors.New("injected store write failure")
	}
	return s.DB.PutSetting(ctx, key, v)
}

func (s *failKeyStore) CompareSettingRevision(ctx context.Context, key string, expected int64, v any) (int64, bool, error) {
	if s.fail.Load() && key == s.key {
		return 0, false, errors.New("injected store write failure")
	}
	return s.DB.CompareSettingRevision(ctx, key, expected, v)
}

type putCountingStore struct {
	*db.DB
	key   string
	count *atomic.Int64
}

func (s *putCountingStore) PutSetting(ctx context.Context, key string, v any) error {
	if s.key == "" || key == s.key || strings.HasPrefix(key, s.key) {
		s.count.Add(1)
	}
	return s.DB.PutSetting(ctx, key, v)
}

// TestManagerStopGatesSupervisionHoldsAndStallsHandled proves that supervise_hold writes (assistant.supervision_holds
// and assistant.supervision_stalls_handled) go through Judging.Write and never write Postgres after BusHub.Run stops.
func TestManagerStopGatesSupervisionHoldsAndStallsHandled(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	s0 := newStopGateService(t, hub, database, nil, nil)
	todoID := createStopGateTodo(t, s0, hub, "01a27901-hold-a", "Hold stop gate task")
	s0.Close()

	now := time.Now().UTC()
	seedHold := map[string]any{
		"main0001": map[string]any{
			"at":       now.Format(time.RFC3339Nano),
			"machine":  "server",
			"relay_id": "relay-hold-1",
			"stalled": []map[string]any{{
				"todo": todoID, "kind": "stalled", "key": "stall-k1", "machine": "box", "session": "01a27901-hold-a",
			}},
		},
	}
	if err := database.PutSetting(t.Context(), "assistant.supervision_holds", seedHold); err != nil {
		t.Fatalf("seed supervision_holds: %v", err)
	}

	s1 := newStopGateService(t, hub, database, nil, nil)
	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
	stopMgr()
	waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)

	// Successor writes its own holds and handled-stalls documents.
	seedHold["successor_conv"] = map[string]any{"at": now.Add(time.Second).Format(time.RFC3339Nano), "machine": "server"}
	if err := database.PutSetting(t.Context(), "assistant.supervision_holds", seedHold); err != nil {
		t.Fatalf("seed successor supervision_holds: %v", err)
	}
	if err := database.PutSetting(t.Context(), "assistant.supervision_stalls_handled", map[string]any{
		"todo_successor|stalled|sess-b": map[string]any{"key": "succ-k", "at": now.Format(time.RFC3339Nano)},
	}); err != nil {
		t.Fatalf("seed successor supervision_stalls_handled: %v", err)
	}

	// Trigger supervision_finish (markStalledHandledLocked -> saveStallsHandledLocked) and UserSpoke (releasePushes -> saveSupervisionHoldsLocked) on stopped Manager 1.
	_, _ = runToolOn(t, s1, "server", "main0001", "supervision_finish", map[string]any{"summary": "done"})
	s1.UserSpoke(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "main0001"})
	s1.Close()

	var afterHolds map[string]json.RawMessage
	if ok, err := database.Setting(t.Context(), "assistant.supervision_holds", &afterHolds); err != nil || !ok || len(afterHolds["successor_conv"]) == 0 {
		t.Fatalf("stopped Manager 1 clobbered successor_conv in assistant.supervision_holds: ok=%v err=%v got=%v", ok, err, afterHolds)
	}
	var afterStalls map[string]json.RawMessage
	if ok, err := database.Setting(t.Context(), "assistant.supervision_stalls_handled", &afterStalls); err != nil || !ok {
		t.Fatalf("read supervision_stalls_handled: ok=%v err=%v", ok, err)
	}
	if len(afterStalls[todoID+"|stalled|01a27901-hold-a"]) > 0 || len(afterStalls["todo_successor|stalled|sess-b"]) == 0 {
		t.Fatalf("stopped Manager 1 mutated assistant.supervision_stalls_handled after stop: got=%v", afterStalls)
	}
}

// TestManagerStopGatesBackgroundRoundForks proves that supervise_round.go saveBackgroundForks goes through
// Judging.Write and never overwrites Postgres assistant.background_round_forks after BusHub.Run stops.
func TestManagerStopGatesBackgroundRoundForks(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server", "main": "main0001", "background_supervisor": "bg0001",
		"background_supervisor_machine_id": "server", "background_supervisor_at": time.Now().UTC().Format(time.RFC3339Nano), "done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	hub.setSessions("server",
		proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"},
		proto.Session{SessionID: "bg0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"},
	)
	s0 := newStopGateService(t, hub, database, nil, nil)
	todoID := createStopGateTodo(t, s0, hub, "01a27901-bgfork-a", "Background fork stop gate task")
	rows, err := database.ListTodoSupervision(t.Context())
	if err != nil {
		t.Fatalf("ListTodoSupervision: %v", err)
	}
	for _, r := range rows {
		if r.TodoID == todoID {
			r.Supervisor = "bg0001"
			r.State = "pending_review"
			r.Reviews = json.RawMessage(`[{"verdict":"pending_review","at":"2026-12-20T12:00:00Z","note":"ready"}]`)
			if err := database.PutTodoSupervision(t.Context(), r); err != nil {
				t.Fatalf("PutTodoSupervision: %v", err)
			}
		}
	}
	s0.Close()

	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	rel := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(rel)
	hub.hookMu.Lock()
	hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &args)
		if p.Method == assistantwire.DeviceSessionGet && args.SessionID == "bg0001" {
			raw, _ := json.Marshal(map[string]any{
				"ok": true,
				"session": proto.Session{
					SessionID: "bg0001", MachineID: "server", Assistant: true,
					Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
				},
			})
			return true, raw, nil
		}
		if p.Method == "assistant.send" && args.SessionID == "bg0001" {
			enteredOnce.Do(func() { close(entered) })
			<-release
			return true, json.RawMessage(`{"session_id":"bg-fork-stale","context":"fresh"}`), nil
		}
		return false, nil, nil
	}
	hub.hookMu.Unlock()

	s1 := newStopGateService(t, hub, database, nil, nil)
	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
	if _, err := s1.QueueWake(t.Context(), "bg0001", "main0001", "Main", "supervise", "check", "Check task "+todoID, time.Now()); err != nil {
		t.Fatalf("QueueWake bg0001: %v", err)
	}
	rr5NodeSessions(s1, "server",
		proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"},
		proto.Session{SessionID: "bg0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"},
	)
	waitChan(t, "background supervisor assistant.send", 8*time.Second, entered)

	stopMgr()
	if !pollUntil(5*time.Second, func() bool {
		code, _ := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", nil)
		return code == http.StatusServiceUnavailable
	}) {
		t.Fatal("Manager 1 Judging did not stop")
	}
	if err := database.PutSetting(t.Context(), "assistant.background_round_forks", map[string]any{
		"bg-fork-successor": map[string]any{"base": "bg0001", "machine": "server", "at": time.Now().UTC().Format(time.RFC3339Nano)},
	}); err != nil {
		t.Fatalf("seed successor background_round_forks: %v", err)
	}

	rel()
	waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
	s1.Close()

	var after map[string]json.RawMessage
	if ok, err := database.Setting(t.Context(), "assistant.background_round_forks", &after); err != nil || !ok {
		t.Fatalf("read background_round_forks: ok=%v err=%v", ok, err)
	}
	if len(after["bg-fork-stale"]) > 0 || len(after["bg-fork-successor"]) == 0 {
		t.Fatalf("stopped Manager 1 overwrote assistant.background_round_forks after stop: got=%v", after)
	}
}

// TestManagerStopGatesSentinelRecovery proves that supervise_sentinel_recovery cancels in-flight nudge sends on stop
// and never writes Postgres assistant.sentinel_recovery after BusHub.Run stops.
func TestManagerStopGatesSentinelRecovery(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	s0 := newStopGateService(t, hub, database, nil, nil)
	todoID := createStopGateTodo(t, s0, hub, "01a27901-sent-a", "Sentinel stop gate task")
	s0.Close()

	now := time.Now().UTC()
	if err := database.PutSetting(t.Context(), "assistant.sentinel_recovery", map[string]any{
		todoID: map[string]any{
			"episode_key": now.Add(-time.Minute).Format(time.RFC3339Nano),
			"work_key":    now.Add(-time.Minute).Format(time.RFC3339Nano),
			"attempts":    0,
			"pending":     true,
		},
	}); err != nil {
		t.Fatalf("seed sentinel_recovery: %v", err)
	}

	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	var ctxCancelled atomic.Bool
	rel := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(rel)
	hub.hookMu.Lock()
	hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
		if p.Method == assistantwire.DeviceSessionSend {
			var args struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(p.Params, &args)
			if strings.Contains(args.Text, "[sentinel-recovery]") {
				enteredOnce.Do(func() { close(entered) })
				select {
				case <-ctx.Done():
					ctxCancelled.Store(true)
					return true, nil, ctx.Err()
				case <-release:
					return true, json.RawMessage(`{"ok":true}`), nil
				}
			}
		}
		return false, nil, nil
	}
	hub.hookMu.Unlock()

	s1 := newStopGateService(t, hub, database, nil, nil)
	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
	waitChan(t, "sentinel recovery nudge DeviceSessionSend", 8*time.Second, entered)

	// Seed successor entry before stop triggers nudge settlement.
	if err := database.PutSetting(t.Context(), "assistant.sentinel_recovery", map[string]any{
		"todo_successor_s": map[string]any{"episode_key": "succ-ep", "attempts": 1, "pending": true},
	}); err != nil {
		t.Fatalf("seed successor sentinel_recovery: %v", err)
	}

	stopMgr()
	waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
	rel()
	s1.Close()

	if !ctxCancelled.Load() {
		t.Errorf("in-flight sentinel nudge DeviceSessionSend context was not cancelled by stopTasks")
	}
	var after map[string]json.RawMessage
	if ok, err := database.Setting(t.Context(), "assistant.sentinel_recovery", &after); err != nil || !ok {
		t.Fatalf("read sentinel_recovery: ok=%v err=%v", ok, err)
	}
	if len(after["todo_successor_s"]) == 0 || len(after[todoID]) > 0 {
		t.Fatalf("stopped Manager 1 wrote assistant.sentinel_recovery after stop: got=%v", after)
	}
}

// TestManagerStopGatesTaskReviewDismissals proves that task_review_dismissals.go (lines 110, 122, 220) routes all
// writes through Judging.Write and refuses post-stop writes via both decision-dismiss and answer completion.
func TestManagerStopGatesTaskReviewDismissals(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	reviewAt := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	seedNeedsUser := func(t *testing.T, database *db.DB, hub *stopGateHub, parentID string) string {
		t.Helper()
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, parentID, "Dismissal stop gate task")
		rows, err := database.ListTodoSupervision(t.Context())
		if err != nil {
			t.Fatalf("ListTodoSupervision: %v", err)
		}
		for _, r := range rows {
			if r.TodoID == todoID {
				r.State = "needs_user"
				r.Reviews = json.RawMessage(`[{"verdict":"needs_user","at":"` + reviewAt.Format(time.RFC3339Nano) + `","note":"choose"}]`)
				if err := database.PutTodoSupervision(t.Context(), r); err != nil {
					t.Fatalf("PutTodoSupervision: %v", err)
				}
			}
		}
		s0.Close()
		return todoID
	}

	t.Run("dismiss_after_stop", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		hub := newStopGateHub(t)
		todoID := seedNeedsUser(t, database, hub, "01a27901-dism-a")

		s1 := newStopGateService(t, hub, database, nil, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)

		if err := database.PutSetting(t.Context(), "assistant.task_review_dismissals", map[string]any{
			"todo_successor_d": map[string]any{"review_at": reviewAt.Format(time.RFC3339Nano), "dismissal_id": "dismiss_succ"},
		}); err != nil {
			t.Fatalf("seed successor dismissals: %v", err)
		}

		code, body := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoID+"/decision-dismiss", map[string]any{
			"review_at": reviewAt.Format(time.RFC3339Nano),
		})
		s1.Close()

		if code != http.StatusServiceUnavailable {
			t.Errorf("POST decision-dismiss on stopped manager = HTTP %d (%s), want 503", code, string(body))
		}
		var after map[string]json.RawMessage
		if ok, err := database.Setting(t.Context(), "assistant.task_review_dismissals", &after); err != nil || !ok {
			t.Fatalf("read dismissals: ok=%v err=%v", ok, err)
		}
		if len(after["todo_successor_d"]) == 0 || len(after[todoID]) > 0 {
			t.Fatalf("stopped Manager 1 mutated assistant.task_review_dismissals: got=%v", after)
		}
	})

	t.Run("answer_completion_after_stop", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		hub := newStopGateHub(t)
		todoID := seedNeedsUser(t, database, hub, "01a27901-dism-b")

		entered, release := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		rel := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(rel)

		s1 := newStopGateService(t, hub, database, nil, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))

		// Dismiss while running so prepareDismissalForAnswer returns the completion closure.
		if code, body := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoID+"/decision-dismiss", map[string]any{
			"review_at": reviewAt.Format(time.RFC3339Nano),
		}); code != http.StatusOK {
			t.Fatalf("initial dismiss = %d: %s", code, body)
		}

		// Hold DeviceSessionSend (or assistant.send) while answering the task decision via task_decided.
		hub.hookMu.Lock()
		hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
			if p.Method == "assistant.send" || p.Method == assistantwire.DeviceSessionSend {
				enteredOnce.Do(func() { close(entered) })
				<-release
				return true, json.RawMessage(`{"ok":true}`), nil
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		doneAnswer := make(chan struct{})
		go func() {
			defer close(doneAnswer)
			_, _ = runToolOn(t, s1, "server", "main0001", "task_decided", map[string]any{
				"todo_id": todoID, "question": "Which approach?", "choice": "Option A",
			})
		}()
		waitChan(t, "task_decided send", 8*time.Second, entered)

		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)

		// Successor writes its own dismissal row after Manager 1 stopped.
		if err := database.PutSetting(t.Context(), "assistant.task_review_dismissals", map[string]any{
			"todo_successor_d2": map[string]any{"review_at": reviewAt.Format(time.RFC3339Nano), "dismissal_id": "dismiss_succ2"},
		}); err != nil {
			t.Fatalf("seed successor dismissals: %v", err)
		}

		rel()
		waitChan(t, "task_decided return", 8*time.Second, doneAnswer)

		// A fresh answer attempt after stop must also fail pre-check write (:110).
		_, _ = runToolOn(t, s1, "server", "main0001", "task_decided", map[string]any{
			"todo_id": todoID, "question": "Which approach?", "choice": "Option B",
		})
		s1.Close()

		var after map[string]json.RawMessage
		if ok, err := database.Setting(t.Context(), "assistant.task_review_dismissals", &after); err != nil || !ok {
			t.Fatalf("read dismissals: ok=%v err=%v", ok, err)
		}
		if len(after["todo_successor_d2"]) == 0 {
			t.Fatalf("stopped Manager 1 clobbered todo_successor_d2 via prepareDismissalForAnswer completion: got=%v", after)
		}
	})
}

// TestManagerStopGatesCompletedTaskStops proves that tasks_close_stops.go saveTaskCloseStops routes through
// Judging.Write and never overwrites Postgres assistant.completed_task_stops after BusHub.Run stops.
func TestManagerStopGatesCompletedTaskStops(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	parentID := "01a27901-close-stop-a"
	s0 := newStopGateService(t, hub, database, nil, nil)
	todoID := createStopGateTodo(t, s0, hub, parentID, "Close stop gate task")
	if code, body := resumeHTTPJSON(t, s0, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true}); code != http.StatusOK {
		t.Fatalf("close todo: %d %s", code, body)
	}
	s0.Close()

	// Hold and fail the first PutSetting to assistant.completed_task_stops (inline at tasks_close.go:221) so
	// taskCloseStops stays dirty; stop Manager 1 while it is held, seed successor, then release so defer
	// s.saveTaskCloseStops(ctx) (tasks_close.go:153) runs AFTER BusHub.Run stopped.
	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	rel := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(rel)
	var firstWrite atomic.Bool
	firstWrite.Store(true)
	st1 := &hookPutStore{
		DB:  database,
		key: "assistant.completed_task_stops",
		onPut: func(ctx context.Context) error {
			if firstWrite.CompareAndSwap(true, false) {
				enteredOnce.Do(func() { close(entered) })
				<-release
				return errors.New("injected first completed_task_stops failure")
			}
			return nil
		},
	}

	// Make agent idle and old enough to retire immediately under TaskTimings{close_every: 15ms, close_idle: 1ms}.
	old := time.Now().UTC().Add(-2 * time.Hour)
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", Launcher: "codex",
		PaneID: "pane-1", StartedByPersona: true, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: old, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true},
	})
	hub.hookMu.Lock()
	hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
		if p.Method == "session.stop_if_idle" || p.Method == "session.stop" || p.Method == "session.retire" {
			return true, json.RawMessage(`{"stopped":true,"closed":false}`), nil
		}
		return false, nil, nil
	}
	hub.hookMu.Unlock()

	s1 := newStopGateService(t, hub, st1, &testTaskTimings{
		CloseEvery: 15 * time.Millisecond,
		CloseIdle:  time.Millisecond,
	}, nil)
	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
	waitChan(t, "completed_task_stops first PutSetting", 8*time.Second, entered)

	// Stop Manager 1, wait until Judging stopped, seed successor completed_task_stops, then release call 1.
	stopMgr()
	if !pollUntil(5*time.Second, func() bool {
		code, _ := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", nil)
		return code == http.StatusServiceUnavailable
	}) {
		t.Fatal("Manager 1 Judging did not stop")
	}
	if err := database.PutSetting(t.Context(), "assistant.completed_task_stops", map[string]any{
		"todo_successor_c/box/" + parentID: time.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatalf("seed successor completed_task_stops: %v", err)
	}

	rel()
	waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
	clobbered := pollUntil(500*time.Millisecond, func() bool {
		var after map[string]json.RawMessage
		ok, err := database.Setting(t.Context(), "assistant.completed_task_stops", &after)
		return err == nil && ok && len(after["todo_successor_c/box/"+parentID]) == 0
	})
	s1.Close()

	if clobbered {
		t.Fatalf("stopped Manager 1 clobbered successor completed_task_stops after BusHub.Run stopped")
	}
}

type hookPutStore struct {
	*db.DB
	key   string
	onPut func(ctx context.Context) error
}

func (s *hookPutStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == s.key && s.onPut != nil {
		if err := s.onPut(ctx); err != nil {
			return err
		}
	}
	return s.DB.PutSetting(ctx, key, v)
}

// TestManagerStopGatesExternalParkPRStatusClaim proves that pr_status.go applyExternalParkOnlyPRStatus routes its
// claim PutSetting through Judging.Write and never writes assistant.todo_pr_claim/... after BusHub.Run stops.
func TestManagerStopGatesExternalParkPRStatusClaim(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	s0 := newStopGateService(t, hub, database, nil, nil)
	todoID := createStopGateTodo(t, s0, hub, "01a27901-extpr-a", "External park PR claim stop test")
	prURL := "https://github.com/org/repo/pull/777"
	rows, err := database.ListTodoSupervision(t.Context())
	if err != nil {
		t.Fatalf("ListTodoSupervision: %v", err)
	}
	parkAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	for _, r := range rows {
		if r.TodoID == todoID {
			r.State = "parked"
			r.Criteria = []db.TodoCriterion{{
				Criterion: "done",
				State:     "pending",
				Artifacts: []assistantwire.CriterionArtifact{{Kind: "pr", URL: prURL}},
			}}
			r.Reviews = json.RawMessage(`[{"verdict":"parked","at":"` + parkAt + `","waiting_on":"external_event","evidence":{"kind":"external_event","url":"` + prURL + `","pr_event":"merged"}}]`)
			if err := database.PutTodoSupervision(t.Context(), r); err != nil {
				t.Fatalf("PutTodoSupervision: %v", err)
			}
		}
	}
	s0.Close()

	var postStopClaimWrites atomic.Int64
	counting := &putCountingStore{DB: database, key: "assistant.todo_pr_claim/", count: &postStopClaimWrites}
	s1 := newStopGateService(t, hub, counting, nil, nil)
	s1.SetExtensions(&stopGateGitHubExt{
		connected: true,
		onGet: func(ctx context.Context, path string, out any) (bool, error) {
			if strings.Contains(path, "/pulls/777") {
				raw := `{"state":"closed","merged":true,"draft":false,"title":"Fix PR","head":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`
				return true, json.Unmarshal([]byte(raw), out)
			}
			return true, nil
		},
	})
	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
	stopMgr()
	waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)

	postStopClaimWrites.Store(0)
	code, body := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoID+"/evidence/refresh", map[string]any{"url": prURL})
	s1.Close()

	if code != http.StatusServiceUnavailable {
		t.Errorf("POST evidence/refresh on stopped manager = HTTP %d (%s), want 503", code, string(body))
	}
	if n := postStopClaimWrites.Load(); n > 0 {
		t.Fatalf("stopped Manager 1 performed %d PutSetting write(s) to assistant.todo_pr_claim/ after stop", n)
	}
}

// TestManagerStopGatesAllReceiptRecheckWrites proves through the real Service production paths (taskTurnSettled ->
// releaseReceipt -> taskTurnEndedAfter -> persistReceiptRecheck, and armed runReceiptRecheck timers) that receipt
// recheck writes to Postgres assistant.delayed_waits are gated by Judging.Write and stop after BusHub.Run stops.
func TestManagerStopGatesAllReceiptRecheckWrites(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("persist_after_stop", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		parentID := "01a27901-rcpt-p"
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, parentID, "Receipt recheck persist stop gate task")
		s0.Close()

		entered, release := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		rel := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(rel)
		var armed atomic.Bool
		hub.hookMu.Lock()
		hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
			if armed.Load() && p.Method == assistantwire.DeviceSessionItems {
				var params struct {
					Turns      int  `json:"turns"`
					LazyImages bool `json:"lazy_images"`
				}
				_ = json.Unmarshal(p.Params, &params)
				if params.Turns == 1 && !params.LazyImages {
					enteredOnce.Do(func() { close(entered) })
					<-release
					return true, nil, errors.New("node unreachable at stop")
				}
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		var afterStop atomic.Bool
		var postStopDelayedWaitOps atomic.Int64
		st1 := &delayedWaitAccessStore{DB: database, after: &afterStop, count: &postStopDelayedWaitOps}
		s1 := newStopGateService(t, hub, st1, nil, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		_ = readStaleTodo(t, s1, todoID) // ensure todos are loaded before TurnStarted records s.tasks.working

		now := time.Now().UTC()
		hub.setConnectedAt("box", now)
		working := rr5Codex(parentID, "box", "Parent", proto.StatusWorking, proto.StateWorking, now, 11)
		hub.setSessions("box", working)
		rr5NodeSessions(s1, "box", working)
		s1.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

		armed.Store(true)
		idle := rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, now.Add(time.Second), 12)
		hub.setSessions("box", idle)
		rr5NodeSessions(s1, "box", idle)
		waitChan(t, "taskTurnSettled DeviceSessionItems", 8*time.Second, entered)

		stopMgr()
		if !pollUntil(5*time.Second, func() bool {
			code, _ := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", nil)
			return code == http.StatusServiceUnavailable
		}) {
			t.Fatal("Manager 1 Judging did not stop")
		}
		afterStop.Store(true)
		// Mark the agent working again before releasing DeviceSessionItems so !taskRuntimeSettled triggers
		// releaseReceipt -> taskTurnEndedAfter -> persistReceiptRecheck post-stop.
		working2 := rr5Codex(parentID, "box", "Parent", proto.StatusWorking, proto.StateWorking, now.Add(2*time.Second), 13)
		hub.setSessions("box", working2)
		rr5NodeSessions(s1, "box", working2)
		s1.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
		rel()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		s1.Close()

		if n := postStopDelayedWaitOps.Load(); n > 0 {
			t.Fatalf("stopped Manager 1 accessed assistant.delayed_waits %d time(s) after Judging.Stop (bypassing Judging.Write)", n)
		}
		var doc schedule.DelayedWaitDoc
		if ok, err := database.Setting(t.Context(), schedule.DelayedWaitsKey, &doc); err != nil {
			t.Fatalf("read delayed_waits: %v", err)
		} else if ok && len(doc.Waits) > 0 {
			t.Fatalf("stopped Manager 1 persisted %d receipt recheck(s) into Postgres assistant.delayed_waits: %+v", len(doc.Waits), doc.Waits)
		}
	})

	t.Run("armed_recheck_disarmed_on_stop", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		parentID := "01a27901-rcpt-c"
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, parentID, "Receipt recheck claim stop gate task")
		s0.Close()

		rec := schedule.ReceiptRecheckFor("box", parentID)
		rec.TodoID = todoID
		rec.LinkedAt = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		dueAt := time.Now().UTC().Add(120 * time.Millisecond).Truncate(time.Microsecond)
		seed := schedule.DelayedWaitDoc{
			Revision: 1,
			Waits: []schedule.DelayedWait{{
				ID:      "rcpt-stop-disarm-1",
				Kind:    schedule.DelayedReceiptRecheck,
				At:      dueAt,
				Receipt: rec,
			}},
		}
		if err := database.PutSetting(t.Context(), schedule.DelayedWaitsKey, seed); err != nil {
			t.Fatalf("seed delayed_waits: %v", err)
		}
		var postStopWrites atomic.Int64
		st1 := &putCountingStore{DB: database, key: schedule.DelayedWaitsKey, count: &postStopWrites}
		s1 := newStopGateService(t, hub, st1, nil, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		postStopWrites.Store(0)
		if pollUntil(250*time.Millisecond, func() bool { return postStopWrites.Load() > 0 }) {
			t.Fatalf("stopped Manager 1 performed %d post-stop write(s) to assistant.delayed_waits", postStopWrites.Load())
		}
		s1.Close()

		var after schedule.DelayedWaitDoc
		if ok, err := database.Setting(t.Context(), schedule.DelayedWaitsKey, &after); err != nil || !ok {
			t.Fatalf("read delayed_waits: ok=%v err=%v", ok, err)
		}
		if len(after.Waits) != 1 || after.Waits[0].ID != "rcpt-stop-disarm-1" || after.Waits[0].Claim != "" {
			t.Fatalf("Postgres delayed_waits mutated after stop: %+v", after.Waits)
		}
	})
}

type delayedWaitAccessStore struct {
	*db.DB
	after *atomic.Bool
	count *atomic.Int64
}

func (s *delayedWaitAccessStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == schedule.DelayedWaitsKey && s.after.Load() {
		s.count.Add(1)
	}
	return s.DB.Setting(ctx, key, out)
}

func (s *delayedWaitAccessStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	if key == schedule.DelayedWaitsKey && s.after.Load() {
		s.count.Add(1)
	}
	return s.DB.SettingWithRevision(ctx, key, out)
}

func (s *delayedWaitAccessStore) CompareSettingRevision(ctx context.Context, key string, expectedRev int64, v any) (int64, bool, error) {
	if key == schedule.DelayedWaitsKey && s.after.Load() {
		s.count.Add(1)
	}
	return s.DB.CompareSettingRevision(ctx, key, expectedRev, v)
}

func (s *delayedWaitAccessStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == schedule.DelayedWaitsKey && s.after.Load() {
		s.count.Add(1)
	}
	return s.DB.PutSetting(ctx, key, v)
}
