package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// busyCallRecord is one DeviceAssistantSend (or other host Call) captured by the test host.
type busyCallRecord struct {
	method string
	params map[string]any
}

// busyScheduleHost is the focused schedule.Host for the busy-defer tests: a real in-memory platform store and a real
// models.Component over a tiny models.Host (only the task-purpose model resolution the dispatch snapshot reads),
// with the delivery Call scripted and the notification/presence seams recorded. The embedded nil Host supplies the
// rest of the 126-method interface; every method the exercised paths reach is overridden below.
type busyScheduleHost struct {
	Host
	t      *testing.T
	base   *platformtest.FakeBase
	models *models.Component
	store  platform.Store

	mu     sync.Mutex
	calls  []busyCallRecord
	sendFn func(rec busyCallRecord) error
	pushes []assistantwire.Notification
	// pushRunArgs records the runID/runStatus each PushRoutine carried, in push order.
	pushRunArgs []busyPushRunArg

	startConvCalls atomic.Int32
}

// busyPushRunArg is the run linkage of one PushRoutine call.
type busyPushRunArg struct {
	runID     string
	runStatus assistantwire.NotificationRunStatus
	taskID    string
}

// busyModelsHost answers the narrow models.Host surface taskRunSnapshot reaches for a task purpose.
type busyModelsHost struct {
	models.Host
	store  platform.Store
	taskID string
}

func (h *busyModelsHost) Store() platform.Store                   { return h.store }
func (h *busyModelsHost) PhysicalDeviceLayer() models.DeviceLayer { return nil }
func (h *busyModelsHost) Lang(context.Context) i18n.Lang {
	return i18n.En
}
func (h *busyModelsHost) Settings(context.Context) models.SettingsView { return models.SettingsView{} }
func (h *busyModelsHost) TaskViews(context.Context) []assistantwire.TaskView {
	return []assistantwire.TaskView{{ID: h.taskID, Label: "Busy task", Repeat: "once", Enabled: true, MachineID: "mac"}}
}
func (h *busyModelsHost) TaskModelOn(context.Context, string, assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	return assistantwire.ModelBinding{Provider: "launcher.claude"}, nil
}

func newBusyScheduleHarness(t *testing.T, taskID string, sessions ...proto.Session) (*Component, *busyScheduleHost, *platformtest.FakeBase) {
	t.Helper()
	base := platformtest.NewBase(t)
	base.SetDevices(assistantwire.Device{ID: "mac", Name: "mac", Online: true})
	if len(sessions) > 0 {
		base.SetSessions("mac", sessions...)
	}
	mh := &busyModelsHost{store: base.MemStore(), taskID: taskID}
	mc := models.New(mh)
	h := &busyScheduleHost{t: t, base: base, models: mc}
	c := NewWithFeatures(h, nil, nil, h.PushRoutine)
	c.sched.Loaded = true
	// Fast backoff ladder for the in-process retry tests; production uses scheduledrun.BusyRetryDelay.
	c.busyRetryDelay = func(int) time.Duration { return 15 * time.Millisecond }
	c.busyBudget = func(string, int) time.Duration { return 30 * time.Minute }
	return c, h, base
}

func (h *busyScheduleHost) RunCtx() context.Context { return h.base.RunCtx() }

// The host methods the schedule component calls on the platform base or the root seams.
func (h *busyScheduleHost) Store() platform.Store {
	if h.store != nil {
		return h.store
	}
	return h.base.Store()
}
func (h *busyScheduleHost) Lang(ctx context.Context) i18n.Lang { return h.base.Lang(ctx) }
func (h *busyScheduleHost) Location(ctx context.Context) *time.Location {
	return h.base.Location(ctx)
}
func (h *busyScheduleHost) Hello(ctx context.Context) assistantwire.Hello { return h.base.Hello(ctx) }
func (h *busyScheduleHost) WebBase(ctx context.Context) string            { return h.base.WebBase(ctx) }
func (h *busyScheduleHost) AppCall(ctx context.Context, app, method string, params, out any) error {
	return h.base.AppCall(ctx, app, method, params, out)
}
func (h *busyScheduleHost) Logf(format string, args ...any)              { h.t.Logf(format, args...) }
func (h *busyScheduleHost) Publish(ctx context.Context)                  { h.base.Publish(ctx) }
func (h *busyScheduleHost) Event(ctx context.Context, ev map[string]any) { h.base.Event(ctx, ev) }
func (h *busyScheduleHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return h.base.Session(ctx, machine, id)
}
func (h *busyScheduleHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return h.base.Device(ctx, id)
}
func (h *busyScheduleHost) KnownMain(context.Context) (string, bool) { return "main-chat", true }
func (h *busyScheduleHost) OwnerHold(time.Time) func(Task, time.Time) time.Duration {
	return noOwnerHold
}
func (h *busyScheduleHost) Models() *models.Component { return h.models }
func (h *busyScheduleHost) DefaultPermissionMode(context.Context) string {
	return "default"
}
func (h *busyScheduleHost) TaskKnowledge(context.Context) (string, bool) { return "", false }
func (h *busyScheduleHost) IsStopping() bool                             { return false }
func (h *busyScheduleHost) StoreInstalled() bool                         { return true }
func (h *busyScheduleHost) SnapshotOld()                                 {}
func (h *busyScheduleHost) PublishSessions(string)                       {}
func (h *busyScheduleHost) NoteReportTurn(string)                        {}
func (h *busyScheduleHost) NoteAsked(string)                             {}
func (h *busyScheduleHost) ClearConversationOriginDevice(string)         {}
func (h *busyScheduleHost) DirectionClearInProgress(context.Context, string, string) bool {
	return false
}
func (h *busyScheduleHost) DirectionTaskPrompt(context.Context, Task, time.Time, time.Time, *time.Location, bool, bool) string {
	return "scheduled test prompt"
}
func (h *busyScheduleHost) SendModel(context.Context, string, string, map[string]any, i18n.Lang) error {
	return nil
}
func (h *busyScheduleHost) ValidateTaskSelections(context.Context, string, string, map[string]any, bool) error {
	return nil
}
func (h *busyScheduleHost) ScheduledWake(string, time.Time) {}
func (h *busyScheduleHost) ObserveStoreWriteErr(error)      {}
func (h *busyScheduleHost) Muted(string, string) bool       { return false }
func (h *busyScheduleHost) ExitRedact(context.Context, string, string, string) bool {
	return false
}
func (h *busyScheduleHost) WaitKey(string, string, proto.Session) string { return "wait-key" }
func (h *busyScheduleHost) RunRetry() time.Duration                      { return 0 }
func (h *busyScheduleHost) LoadWork(context.Context) bool                { return true }
func (h *busyScheduleHost) ErrNotReady() error                           { return nil }
func (h *busyScheduleHost) ScheduleFailureTarget(context.Context, Task) (string, bool) {
	return "", false
}
func (h *busyScheduleHost) PushRoutine(_ context.Context, _ string, n assistantwire.Notification, taskID, _, runID string, runStatus assistantwire.NotificationRunStatus, _ string, _ bool) error {
	h.mu.Lock()
	h.pushes = append(h.pushes, n)
	h.pushRunArgs = append(h.pushRunArgs, busyPushRunArg{runID: runID, runStatus: runStatus, taskID: taskID})
	h.mu.Unlock()
	return nil
}

func (h *busyScheduleHost) pushRunArgAt(i int) busyPushRunArg {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pushRunArgs[i]
}
func (h *busyScheduleHost) StartTaskConversation(context.Context, Task, string, TaskExecution, string) (proto.Session, error) {
	h.startConvCalls.Add(1)
	return proto.Session{}, errors.New("test harness: new conversation must not be started on busy defer")
}
func (h *busyScheduleHost) LastTurnItems(context.Context, string, string) ([]proto.Item, bool) {
	return nil, false
}

// Full-dispatch path seams: the real root Service supplies these; the focused harness uses safe defaults so the
// RunDue -> runTaskTracked -> source-send path reaches the scripted Call without a nil embedded Host dispatch.
func (h *busyScheduleHost) GateRun(context.Context, Task) error                         { return nil }
func (h *busyScheduleHost) RetargetFormerMainTask(context.Context, *Task, *ScheduleRun) {}
func (h *busyScheduleHost) PrepareWorkoutRun(_ context.Context, t Task) (Task, WorkoutRouting, error) {
	return t, WorkoutRouting{}, nil
}
func (h *busyScheduleHost) SettingsMachineID(context.Context) string { return "mac" }

// Watcher-tail seams: safe empty defaults so a delivered run's watcher goroutine settles without a real Service.
func (h *busyScheduleHost) DecoratedSession(machine, id string) (proto.Session, bool) {
	return h.base.DecoratedSession(machine, id)
}
func (h *busyScheduleHost) WorkEntry([2]string) (db.SessionWork, bool) {
	return db.SessionWork{}, false
}
func (h *busyScheduleHost) TransientTriageOn(context.Context) bool { return false }
func (h *busyScheduleHost) QuietRow(proto.Session) func(proto.Session) bool {
	return func(proto.Session) bool { return false }
}
func (h *busyScheduleHost) QuietRowAt(int64, time.Time) func(proto.Session) bool {
	return func(proto.Session) bool { return false }
}
func (h *busyScheduleHost) SameTurn(proto.Session, time.Time) bool { return false }
func (h *busyScheduleHost) StateWithBackground(_ string, c proto.Session) (string, bool) {
	return c.State, true
}
func (h *busyScheduleHost) AgentState(c proto.Session, _ time.Time) string {
	return c.State
}
func (h *busyScheduleHost) ManagerCardsOf(string, string) (int, bool) { return 0, false }

func (h *busyScheduleHost) Call(_ context.Context, _ string, method string, params any, _ any) error {
	rec := busyCallRecord{method: method}
	if pm, ok := params.(map[string]any); ok {
		rec.params = pm
	}
	h.mu.Lock()
	h.calls = append(h.calls, rec)
	fn := h.sendFn
	h.mu.Unlock()
	if method == assistantwire.DeviceAssistantSend && fn != nil {
		return fn(rec)
	}
	return nil
}

func (h *busyScheduleHost) sendCalls() []busyCallRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []busyCallRecord
	for _, c := range h.calls {
		if c.method == assistantwire.DeviceAssistantSend {
			out = append(out, c)
		}
	}
	return out
}

func (h *busyScheduleHost) sendCount() int { return len(h.sendCalls()) }

func (h *busyScheduleHost) pushCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.pushes)
}

// busyRPCError builds the structured node busy refusal the new Node layer returns.
func busyRPCError(reason string) error {
	raw, _ := json.Marshal(map[string]any{
		"delivered": "none",
		"retryable": true,
		"reason":    reason,
	})
	return &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "runner conversation still running", Data: raw}
}

// waitForBusyCondition polls without fixed sleeps (the sleep ratchet gives new test files a zero baseline).
func waitForBusyCondition(t *testing.T, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if fn() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-t.Context().Done():
			t.Fatalf("test context ended while waiting for %s", what)
		}
	}
}

func settleBusyNoMoreCalls(t *testing.T, h *busyScheduleHost, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if h.sendCount() != 1 {
			t.Fatalf("expected exactly one send, got %d", h.sendCount())
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-t.Context().Done():
			return
		}
	}
}

func busyTaskRuns(c *Component, taskID string) []ScheduleRun {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	out := []ScheduleRun{}
	for _, r := range c.sched.Runs {
		if r.RefID == taskID {
			out = append(out, r)
		}
	}
	return out
}

func busyDispatchDoc(t *testing.T, c *Component, taskID string) (DelayedWait, bool) {
	t.Helper()
	doc, err := c.ReadDelayedWaits(t.Context())
	if err != nil {
		t.Fatalf("read delayed waits: %v", err)
	}
	for _, w := range doc.Waits {
		if w.Dispatch != nil && w.Dispatch.TaskID == taskID {
			return w, true
		}
	}
	return DelayedWait{}, false
}

// A one-off source follow-up whose target conversation is working is held by RunDue without consuming
// Enabled; the SessionsUpdated idle edge followed by another RunDue delivers it exactly once with the source session.
func TestOneOffSourceFollowupHoldsWhileWorkingAndWakesOnIdle(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	task := Task{
		ID: "fu-hold", Title: "Hold follow-up", Prompt: "follow up", Repeat: RepeatOnce, Enabled: true,
		At: base.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
	}
	working := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking, State: proto.StateWorking}
	c, h, b := newBusyScheduleHarness(t, task.ID, working)
	c.sched.Tasks = []Task{task}

	c.RunDue(t.Context(), base)
	if got := h.sendCount(); got != 0 {
		t.Fatalf("send while source working: %d calls", got)
	}
	sc, err := c.LockedSchedule(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	enabled := sc.Tasks[0].Enabled
	sc.Mu.Unlock()
	if !enabled {
		t.Fatal("one-off task was consumed while its source conversation was busy")
	}
	if _, ok := busyDispatchDoc(t, c, task.ID); ok {
		t.Fatal("a dispatch wait was persisted during the pre-dispatch hold")
	}

	idle := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusIdle, State: proto.StateIdle}
	b.SetSessions("mac", idle)
	c.SessionsUpdated("mac", []proto.Session{idle})
	c.RunDue(t.Context(), base.Add(time.Second))

	waitForBusyCondition(t, 5*time.Second, "the single follow-up send", func() bool { return h.sendCount() == 1 })
	settleBusyNoMoreCalls(t, h, 200*time.Millisecond)

	calls := h.sendCalls()
	pm := calls[0].params
	if pm["session_id"] != "chat-1" {
		t.Fatalf("session_id = %v, want chat-1 (source conversation)", pm["session_id"])
	}
	wantOnce := scheduledrun.DispatchOnceID(task.ID, task.At, base.Add(time.Second))
	if pm["once_id"] != wantOnce {
		t.Fatalf("once_id = %v, want deterministic %s", pm["once_id"], wantOnce)
	}
	waitForBusyCondition(t, 5*time.Second, "the recorded source run", func() bool {
		for _, r := range busyTaskRuns(c, task.ID) {
			if r.Status == RunOK && r.Conversation == "source" {
				return true
			}
		}
		return false
	})
	if h.startConvCalls.Load() != 0 {
		t.Fatal("busy/hold path fell back to a brand-new conversation")
	}
}

// RunDue admits the occurrence while idle; the node answers a confirmed busy refusal (structured code and the
// legacy bare text in subtests). The run is not failed, the DelayedScheduledDispatch CAS claim is released with
// BusyAttempts=1, and the bounded retry (or a rebuilt component after restart) redelivers with the same once_id and
// never opens a replacement conversation.
func TestOneOffSourceFollowupTOCTOUBusyDefersDurablyAcrossRestart(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	newTask := func(id string) Task {
		return Task{
			ID: id, Title: "TOCTOU follow-up", Prompt: "follow up", Repeat: RepeatOnce, Enabled: true,
			At: base.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
	}
	idle := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusIdle, State: proto.StateIdle}

	t.Run("structured busy defers and retries with same once id", func(t *testing.T) {
		task := newTask("fu-toctou")
		c, h, _ := newBusyScheduleHarness(t, task.ID, idle)
		c.sched.Tasks = []Task{task}
		var attempts atomic.Int32
		h.sendFn = func(busyCallRecord) error {
			if attempts.Add(1) == 1 {
				return busyRPCError("runner_still_running")
			}
			return nil
		}

		c.RunDue(t.Context(), base)
		waitForBusyCondition(t, 5*time.Second, "released busy dispatch with attempts=1", func() bool {
			w, ok := busyDispatchDoc(t, c, task.ID)
			return ok && w.Claim == "" && w.Dispatch.BusyAttempts == 1 && !w.Dispatch.BusySince.IsZero()
		})
		for _, r := range busyTaskRuns(c, task.ID) {
			if r.Status == RunFailed {
				t.Fatalf("busy defer recorded RunFailed: %+v", r)
			}
		}
		waitForBusyCondition(t, 5*time.Second, "the bounded retry send", func() bool { return h.sendCount() >= 2 })
		calls := h.sendCalls()
		if calls[0].params["once_id"] != calls[1].params["once_id"] {
			t.Fatalf("once_id changed across busy retry: %v vs %v", calls[0].params["once_id"], calls[1].params["once_id"])
		}
		if h.startConvCalls.Load() != 0 {
			t.Fatal("busy defer fell back to a new conversation")
		}
	})

	t.Run("legacy bare runner text defers", func(t *testing.T) {
		task := newTask("fu-legacy-busy")
		c, h, _ := newBusyScheduleHarness(t, task.ID, idle)
		c.sched.Tasks = []Task{task}
		var attempts atomic.Int32
		h.sendFn = func(busyCallRecord) error {
			if attempts.Add(1) == 1 {
				return errors.New("runner conversation still running")
			}
			return nil
		}
		c.RunDue(t.Context(), base)
		waitForBusyCondition(t, 5*time.Second, "legacy busy released with attempts=1", func() bool {
			w, ok := busyDispatchDoc(t, c, task.ID)
			return ok && w.Claim == "" && w.Dispatch.BusyAttempts == 1
		})
		waitForBusyCondition(t, 5*time.Second, "legacy retry send", func() bool { return h.sendCount() >= 2 })
	})

	// A Codex conversation whose turn still holds its thread's writer refuses to reopen it (-32600 active writer).
	// Nothing was delivered: the follow-up waits like conversation_send's queue instead of failing.
	for _, writer := range []struct {
		name string
		err  error
	}{
		{"codex writer busy defers", &rpc.Error{Code: assistantwire.CodeCodexWriterBusy, Message: "writer busy",
			Data: json.RawMessage(`{"delivered":"none"}`)}},
		{"older node's codex active writer text defers", &rpc.Error{Code: "internal",
			Message: "codex (codex app-server) did not start: codex: thread example already has an active writer (-32600)"}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			task := newTask("fu-" + strings.ReplaceAll(writer.name, " ", "-"))
			c, h, _ := newBusyScheduleHarness(t, task.ID, idle)
			c.sched.Tasks = []Task{task}
			var attempts atomic.Int32
			h.sendFn = func(busyCallRecord) error {
				if attempts.Add(1) == 1 {
					return writer.err
				}
				return nil
			}
			c.RunDue(t.Context(), base)
			waitForBusyCondition(t, 5*time.Second, "writer refusal released with attempts=1", func() bool {
				w, ok := busyDispatchDoc(t, c, task.ID)
				return ok && w.Claim == "" && w.Dispatch.BusyAttempts == 1
			})
			for _, r := range busyTaskRuns(c, task.ID) {
				if r.Status == RunFailed {
					t.Fatalf("writer refusal recorded RunFailed: %+v", r)
				}
			}
			waitForBusyCondition(t, 5*time.Second, "the retry after the writer refusal", func() bool { return h.sendCount() >= 2 })
			calls := h.sendCalls()
			if calls[0].params["once_id"] != calls[1].params["once_id"] || calls[1].params["session_id"] != "chat-1" {
				t.Fatalf("retry changed its target or once_id: %v vs %v", calls[0].params, calls[1].params)
			}
			if h.startConvCalls.Load() != 0 {
				t.Fatal("writer refusal fell back to a new conversation")
			}
		})
	}

	t.Run("rebuilt component recovers the persisted wait and delivers", func(t *testing.T) {
		task := newTask("fu-restart-busy")
		// One base/store shared by the pre-restart seed and the rebuilt component.
		baseStore := platformtest.NewBase(t)
		baseStore.SetDevices(assistantwire.Device{ID: "mac", Name: "mac", Online: true})
		baseStore.SetSessions("mac", idle)
		mem := baseStore.MemStore()
		started := base
		due := base.Add(-time.Minute)
		task.Enabled = false // RunDue consumed the one-off before the crash
		task.LastRun = started
		if err := mem.PutSetting(t.Context(), TasksKey, []Task{task}); err != nil {
			t.Fatal(err)
		}
		w := DelayedWait{
			ID:   scheduledrun.DispatchWaitID(task.ID, due, started),
			Kind: DelayedScheduledDispatch,
			At:   time.Now().Add(-time.Second),
			Dispatch: &ScheduledRunDispatch{
				TaskID: task.ID, Kind: "followup", Repeat: RepeatOnce, Title: task.Title,
				Due: due.UTC(), StartedAt: started.UTC(), MachineID: "mac", SessionID: "chat-1",
				BusySince: time.Now().Add(-31 * time.Minute), BusyAttempts: 1,
			},
		}
		if err := mem.PutSetting(t.Context(), DelayedWaitsKey, DelayedWaitDoc{Waits: []DelayedWait{w}}); err != nil {
			t.Fatal(err)
		}
		mh := &busyModelsHost{store: mem, taskID: task.ID}
		h2 := &busyScheduleHost{t: t, base: baseStore, models: models.New(mh)}
		c2 := NewWithFeatures(h2, nil, nil, h2.PushRoutine)
		c2.busyRetryDelay = func(int) time.Duration { return 15 * time.Millisecond }
		c2.busyBudget = func(string, int) time.Duration { return 30 * time.Minute }
		if !c2.RestoreDelayedWaits(t.Context()) {
			t.Fatal("RestoreDelayedWaits did not complete")
		}
		waitForBusyCondition(t, 5*time.Second, "post-restart delivery", func() bool { return h2.sendCount() == 1 })
		pm := h2.sendCalls()[0].params
		wantOnce := scheduledrun.DispatchOnceID(task.ID, due, started)
		if pm["once_id"] != wantOnce {
			t.Fatalf("post-restart once_id = %v, want %s", pm["once_id"], wantOnce)
		}
		if pm["session_id"] != "chat-1" {
			t.Fatalf("post-restart session = %v, want chat-1", pm["session_id"])
		}
		if h2.startConvCalls.Load() != 0 {
			t.Fatal("restart recovery started a replacement conversation")
		}
	})
}

func TestOneOffSourceFollowupRuntimeRefusalWaitsForIdleEdge(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	task := Task{
		ID: "fu-runtime-refusal", Title: "Runtime unavailable", Prompt: "follow up", Repeat: RepeatOnce, Enabled: true,
		At: now.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
	}
	idle := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusIdle, State: proto.StateIdle}
	c, h, b := newBusyScheduleHarness(t, task.ID, idle)
	c.busyRetryDelay = func(int) time.Duration { return 10 * time.Minute }
	c.sched.Tasks = []Task{task}
	var attempts atomic.Int32
	h.sendFn = func(busyCallRecord) error {
		if attempts.Add(1) == 1 {
			return &rpc.Error{
				Code: "agy_mcp_unavailable", Message: "MCP unavailable",
				Data: json.RawMessage(`{"delivered":"none","retryable":true}`),
			}
		}
		return nil
	}

	c.RunDue(t.Context(), now)
	key := [2]string{task.MachineID, task.SessionID}
	var wake *busyWake
	waitForBusyCondition(t, 5*time.Second, "released dispatch and registered waiter", func() bool {
		w, ok := busyDispatchDoc(t, c, task.ID)
		if !ok || w.Claim != "" || w.Dispatch.BusyAttempts != 1 {
			return false
		}
		c.busyMu.Lock()
		defer c.busyMu.Unlock()
		for waiter := range c.busyWaiters[key] {
			wake = waiter
			return true
		}
		return false
	})
	for range 3 {
		c.SessionsUpdated("mac", []proto.Session{idle})
	}
	settleBusyNoMoreCalls(t, h, 200*time.Millisecond)

	working := idle
	working.Status, working.State = proto.StatusWorking, proto.StateWorking
	b.SetSessions("mac", working)
	c.SessionsUpdated("mac", []proto.Session{working})
	select {
	case <-wake.ch:
		t.Fatal("retry woke before the target went from working to idle")
	default:
	}
	b.SetSessions("mac", idle)
	c.SessionsUpdated("mac", []proto.Session{idle})

	waitForBusyCondition(t, 5*time.Second, "the recorded source run after the idle edge", func() bool {
		return len(busyTaskRuns(c, task.ID)) > 0
	})
	if got := h.sendCount(); got != 2 {
		t.Fatalf("send count after idle edge = %d, want 2", got)
	}
	if runs := busyTaskRuns(c, task.ID); len(runs) != 1 || runs[0].Status != RunOK || runs[0].SessionID != task.SessionID {
		t.Fatalf("expected one successful run in the source conversation, got %+v", runs)
	}
}

// A busy refusal that persists past the 30m budget settles explicitly: one RunFailed with
// DeliveryUnknown=false and a failure alert, and the delayed dispatch is removed instead of retrying forever.
func TestOneOffBusyBudgetExhaustedAlertsExplicitly(t *testing.T) {
	task := Task{
		ID: "fu-budget", Title: "Budget follow-up", Prompt: "follow up", Repeat: RepeatOnce, Enabled: false,
		At: time.Now().Add(-time.Hour), LastRun: time.Now(), MachineID: "mac", SessionID: "chat-1",
	}
	// An idle snapshot lets this case exercise a refusal at the node. The local
	// still-working case is checked by TestClaimedFollowupStillBusyAfterRestart.
	c, h, _ := newBusyScheduleHarness(t, task.ID, proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusIdle})
	c.sched.Tasks = []Task{task}
	h.sendFn = func(busyCallRecord) error { return busyRPCError("runner_still_running") }

	started := task.LastRun
	w := DelayedWait{
		ID: "wait-budget-exhausted", Kind: DelayedScheduledDispatch, Claim: "token-budget", At: time.Now().Add(time.Hour),
		Dispatch: &ScheduledRunDispatch{
			TaskID: task.ID, Kind: "followup", Repeat: RepeatOnce, Title: task.Title,
			Due: started.Add(-time.Minute), StartedAt: started, MachineID: "mac", SessionID: "chat-1",
			BusySince: time.Now().Add(-31 * time.Minute), BusyAttempts: 3,
		},
	}
	if err := c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
		doc.Waits = append(doc.Waits, w)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	c.dispatchClaimedScheduledRun(t.Context(), task, w, "token-budget", false)

	var failed *ScheduleRun
	for i := range c.sched.Runs {
		r := &c.sched.Runs[i]
		if r.RefID == task.ID && r.Status == RunFailed {
			failed = r
		}
	}
	if failed == nil {
		t.Fatal("budget exhaustion did not record RunFailed")
	}
	if failed.DeliveryUnknown {
		t.Fatal("budget-exhausted busy failure must be DeliveryUnknown=false (nothing was delivered)")
	}
	if h.pushCount() == 0 {
		t.Fatal("budget exhaustion did not send the explicit failure alert")
	}
	if h.sendCount() != 1 {
		t.Fatalf("expected exactly the one busy attempt, got %d sends", h.sendCount())
	}
	doc, err := c.ReadDelayedWaits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, ww := range doc.Waits {
		if ww.ID == w.ID {
			t.Fatal("exhausted dispatch wait was not removed")
		}
	}
}

// Recurring source tasks deduplicate to one pending occurrence while the source is busy (no consumption, no
// pileup); an interval task catches up once and advances At to now+every; a daily task past dailyCatchUp records one
// RunSkipped(missed).
func TestRecurringSourceTaskBusyDedupNoPileup(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	working := proto.Session{MachineID: "mac", SessionID: "src-rec", Status: proto.StatusWorking, State: proto.StateWorking}
	idle := proto.Session{MachineID: "mac", SessionID: "src-rec", Status: proto.StatusIdle, State: proto.StateIdle}

	t.Run("interval holds one pending and catches up once", func(t *testing.T) {
		task := Task{
			ID: "rt-interval", Title: "Interval routine", Prompt: "routine", Repeat: RepeatInterval, EveryMinutes: 10,
			Enabled: true, At: base.Add(-35 * time.Minute), MachineID: "mac", SessionID: "src-rec",
		}
		c, h, b := newBusyScheduleHarness(t, task.ID, working)
		c.sched.Tasks = []Task{task}

		c.RunDue(t.Context(), base)
		c.RunDue(t.Context(), base.Add(30*time.Minute)) // still busy 30 minutes later
		if h.sendCount() != 0 {
			t.Fatalf("interval dispatched while source busy: %d", h.sendCount())
		}
		if _, ok := busyDispatchDoc(t, c, task.ID); ok {
			t.Fatal("interval created a dispatch while held")
		}
		c.sched.Mu.Lock()
		atWhileBusy := c.sched.Tasks[0].At
		c.sched.Mu.Unlock()
		if !atWhileBusy.Equal(task.At) {
			t.Fatalf("interval At advanced while busy: %v vs %v", atWhileBusy, task.At)
		}

		b.SetSessions("mac", idle)
		c.SessionsUpdated("mac", []proto.Session{idle})
		c.RunDue(t.Context(), base.Add(35*time.Minute))
		waitForBusyCondition(t, 5*time.Second, "single interval catch-up send", func() bool { return h.sendCount() == 1 })
		settleBusyNoMoreCalls(t, h, 200*time.Millisecond)

		c.sched.Mu.Lock()
		nextAt := c.sched.Tasks[0].At
		c.sched.Mu.Unlock()
		wantAt := base.Add(35 * time.Minute).Add(10 * time.Minute)
		if !nextAt.Equal(wantAt) {
			t.Fatalf("interval next At = %v, want %v (now+every)", nextAt, wantAt)
		}
		if h.startConvCalls.Load() != 0 {
			t.Fatal("interval catch-up started a replacement conversation")
		}
	})

	t.Run("daily past catch-up records one missed skip", func(t *testing.T) {
		// Daily 11:25 UTC with last run yesterday 12:00 makes today's occurrence 11:25 = base-35m at base 12:00.
		task := Task{
			ID: "rt-daily", Title: "Daily routine", Prompt: "daily", Repeat: RepeatDaily, Time: "11:25",
			Enabled: true, LastRun: base.Add(-24 * time.Hour), MachineID: "mac", SessionID: "src-rec",
		}
		c, h, b := newBusyScheduleHarness(t, task.ID, working)
		c.sched.Tasks = []Task{task}

		c.RunDue(t.Context(), base) // busy: held, no skip yet
		if h.sendCount() != 0 {
			t.Fatalf("daily dispatched while busy: %d", h.sendCount())
		}
		b.SetSessions("mac", idle)
		c.SessionsUpdated("mac", []proto.Session{idle})
		c.RunDue(t.Context(), base) // idle but 35m past the daily slot: dailyCatchUp skips once

		waitForBusyCondition(t, 5*time.Second, "the missed daily skip run", func() bool {
			for _, r := range busyTaskRuns(c, task.ID) {
				if r.Status == RunSkipped {
					return true
				}
			}
			return false
		})
		skips := 0
		for _, r := range busyTaskRuns(c, task.ID) {
			if r.Status == RunSkipped {
				skips++
			}
		}
		if skips != 1 {
			t.Fatalf("daily recorded %d skips, want exactly 1", skips)
		}
		if h.sendCount() != 0 {
			t.Fatalf("missed daily task must not dispatch, got %d sends", h.sendCount())
		}
	})
}

// A recurring task whose own dedicated conversation is still on its previous round (or waiting on the user)
// keeps the ErrTaskBusy RunSkipped + TellWaitingSkip behavior; the busy-defer change must not route it to durable
// deferral or a new conversation.
func TestRecurringOwnSessionStillSkipsOnOwnRun(t *testing.T) {
	task := Task{
		ID: "rt-own", Title: "Own-session routine", Prompt: "routine", Repeat: RepeatInterval, EveryMinutes: 30,
		Enabled: true, MachineID: "mac", RunMachineID: "mac", RunSessionID: "own-1",
	}
	needsYou := proto.Session{MachineID: "mac", SessionID: "own-1", Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1}
	c, h, _ := newBusyScheduleHarness(t, task.ID, needsYou)
	c.sched.Tasks = []Task{task}
	run := ScheduleRun{ID: "run-own-1", Kind: task.Kind(), RefID: task.ID, Title: task.Label(), At: time.Now(), Status: RunOK}

	// skipOwnSessionBusy returns the zero Session like the original inline branch did (the destination is carried
	// by the recorded Run, not the return value); the ErrTaskBusy error is the skip signal.
	_, err := c.skipOwnSessionBusy(t.Context(), task, run, assistantwire.Device{ID: "mac", Name: "mac"}, false)
	if err == nil {
		t.Fatal("skipOwnSessionBusy must return ErrTaskBusy")
	}
	var skipped *ScheduleRun
	for i := range c.sched.Runs {
		if c.sched.Runs[i].RefID == task.ID && c.sched.Runs[i].Status == RunSkipped {
			skipped = &c.sched.Runs[i]
		}
	}
	if skipped == nil {
		t.Fatal("own-session busy did not record RunSkipped")
	}
	if skipped.SessionID != "own-1" || skipped.MachineID != "mac" {
		t.Fatalf("skip run destination = %s/%s, want mac/own-1", skipped.MachineID, skipped.SessionID)
	}
	if h.pushCount() != 1 {
		t.Fatalf("TellWaitingSkip did not push the waiting-skip notice: %d pushes", h.pushCount())
	}
	if h.pushes[0].ID == "" || h.pushes[0].Title == "" {
		t.Fatalf("waiting-skip push incomplete: %+v", h.pushes[0])
	}
	// The notice must attach to this exact skipped run (not be left empty for session/time inference), carry the
	// skipped status, and use the deterministic per-run notification id.
	wantNotifID := waitingSkipNotifID("run-own-1")
	if got := string(h.pushes[0].ID); got != wantNotifID {
		t.Fatalf("skip notification id = %q, want deterministic %q", got, wantNotifID)
	}
	if got := h.pushRunArgAt(0); got.runID != "run-own-1" || got.runStatus != assistantwire.NotificationRunStatusSkipped {
		t.Fatalf("skip push run linkage = %+v, want run-own-1/skipped", got)
	}
	if got := waitingSkipNotifID("run-own-1"); got != wantNotifID {
		t.Fatalf("skip id not deterministic: %q vs %q", got, wantNotifID)
	}
	if got := waitingSkipNotifID("run-own-2"); got == wantNotifID {
		t.Fatal("different skipped runs must get different notification ids")
	}
	if got := waitingSkipNotifID(""); got == "" || got == wantNotifID {
		t.Fatalf("empty run id must keep a fresh random ntf id, got %q", got)
	}

	// Manual "Run now" takes the same skip record but does not push the owner notice.
	h.mu.Lock()
	h.pushes = nil
	h.pushRunArgs = nil
	h.mu.Unlock()
	run2 := ScheduleRun{ID: "run-own-2", Kind: task.Kind(), RefID: task.ID, Title: task.Label(), At: time.Now(), Status: RunOK, Manual: true}
	if _, err := c.skipOwnSessionBusy(t.Context(), task, run2, assistantwire.Device{ID: "mac", Name: "mac"}, true); err == nil {
		t.Fatal("manual own-session busy must still return the busy skip")
	}
	if h.pushCount() != 0 {
		t.Fatalf("manual run must not send TellWaitingSkip push, got %d", h.pushCount())
	}
}

// The production runTaskOnce shape leaves ScheduleRun.ID empty; SkipRunID/RecordRun assigns the id, and the
// waiting-skip notice must carry that exact recorded id (not an empty string that record-time inference would resolve
// to the previous run).
func TestSkipOwnSessionBusyThreadsAssignedRunID(t *testing.T) {
	task := Task{
		ID: "rt-own-gen", Title: "Own-session routine", Prompt: "routine", Repeat: RepeatInterval, EveryMinutes: 30,
		Enabled: true, MachineID: "mac", RunMachineID: "mac", RunSessionID: "own-gen",
	}
	needsYou := proto.Session{MachineID: "mac", SessionID: "own-gen", Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1}
	c, h, _ := newBusyScheduleHarness(t, task.ID, needsYou)
	c.sched.Tasks = []Task{task}

	run := ScheduleRun{Kind: task.Kind(), RefID: task.ID, Title: task.Label(), At: time.Now(), Status: RunOK} // no ID, as runTaskOnce builds it
	if _, err := c.skipOwnSessionBusy(t.Context(), task, run, assistantwire.Device{ID: "mac", Name: "mac"}, false); err == nil {
		t.Fatal("skipOwnSessionBusy must return ErrTaskBusy")
	}
	var recordedID string
	for i := range c.sched.Runs {
		if c.sched.Runs[i].RefID == task.ID && c.sched.Runs[i].Status == RunSkipped {
			recordedID = c.sched.Runs[i].ID
		}
	}
	if recordedID == "" {
		t.Fatal("recorded skip run has no id")
	}
	if h.pushCount() != 1 {
		t.Fatalf("push count = %d, want 1", h.pushCount())
	}
	if got := h.pushRunArgAt(0).runID; got != recordedID {
		t.Fatalf("push runID = %q, want the recorded skip run %q", got, recordedID)
	}
	if got := h.pushRunArgAt(0).runStatus; got != assistantwire.NotificationRunStatusSkipped {
		t.Fatalf("push runStatus = %q, want skipped", got)
	}
	if got := string(h.pushes[0].ID); got != waitingSkipNotifID(recordedID) {
		t.Fatalf("notification id = %q, want deterministic %q for run %q", got, waitingSkipNotifID(recordedID), recordedID)
	}
}

// The durable busy-defer budget-exhausted recurring path records a RunSkipped whose id is "run_<waitID>"; its
// TellWaitingSkip must thread that same id and the deterministic notice id.
func TestBusyBudgetExhaustedRecurringThreadsRunID(t *testing.T) {
	task := Task{
		ID: "rt-exhaust-skip", Title: "Exhausted routine", Prompt: "routine", Repeat: RepeatInterval, EveryMinutes: 30,
		Enabled: true, MachineID: "mac", SessionID: "chat-ex", RunMachineID: "mac", RunSessionID: "chat-ex",
	}
	needsYou := proto.Session{MachineID: "mac", SessionID: "chat-ex", Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1}
	c, h, _ := newBusyScheduleHarness(t, task.ID, needsYou)
	c.sched.Tasks = []Task{task}

	started := time.Now().Add(-31 * time.Minute)
	w := DelayedWait{
		ID: "wait-exhaust-rec", Kind: DelayedScheduledDispatch, Claim: "token-ex", At: time.Now().Add(time.Hour),
		Dispatch: &ScheduledRunDispatch{
			TaskID: task.ID, Kind: task.Kind(), Repeat: task.Repeat, Title: task.Title,
			Due: started.Add(-time.Minute), StartedAt: started, MachineID: "mac", SessionID: "chat-ex",
			BusySince: time.Now().Add(-31 * time.Minute), BusyAttempts: 3,
		},
	}
	if err := c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
		doc.Waits = append(doc.Waits, w)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	c.settleBusyBudgetExhausted(t.Context(), task, w, "token-ex", errors.New("runner_still_running"), time.Now().UTC())

	wantRunID := "run_" + w.ID
	var found bool
	for i := range c.sched.Runs {
		if r := &c.sched.Runs[i]; r.RefID == task.ID && r.Status == RunSkipped {
			found = true
			if r.ID != wantRunID {
				t.Fatalf("exhausted skip run id = %q, want %q", r.ID, wantRunID)
			}
		}
	}
	if !found {
		t.Fatal("budget-exhausted recurring path did not record RunSkipped")
	}
	if h.pushCount() != 1 {
		t.Fatalf("push count = %d, want 1", h.pushCount())
	}
	if got := h.pushRunArgAt(0); got.runID != wantRunID || got.runStatus != assistantwire.NotificationRunStatusSkipped {
		t.Fatalf("exhausted push linkage = %+v, want %s/skipped", got, wantRunID)
	}
	if got := string(h.pushes[0].ID); got != waitingSkipNotifID(wantRunID) {
		t.Fatalf("exhausted notification id = %q, want %q", got, waitingSkipNotifID(wantRunID))
	}
}

// Every scheduled source send carries the deterministic once_id derived from (task, due, startedAt), and a
// redelivery of the same persisted occurrence carries the identical key (node-side idempotency).
func TestScheduledDispatchCarriesDeterministicOnceID(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	task := Task{
		ID: "fu-onceid", Title: "Once id follow-up", Prompt: "follow up", Repeat: RepeatOnce, Enabled: true,
		At: base.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
	}
	idle := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusIdle, State: proto.StateIdle}
	c, h, _ := newBusyScheduleHarness(t, task.ID, idle)
	c.sched.Tasks = []Task{task}
	var attempts atomic.Int32
	h.sendFn = func(busyCallRecord) error {
		if attempts.Add(1) == 1 {
			return busyRPCError("runner_still_running")
		}
		return nil
	}

	c.RunDue(t.Context(), base)
	waitForBusyCondition(t, 5*time.Second, "redelivery after a confirmed busy refusal", func() bool { return h.sendCount() == 2 })
	wantOnce := scheduledrun.DispatchOnceID(task.ID, task.At, base)
	if got := h.sendCalls()[0].params["once_id"]; got != wantOnce {
		t.Fatalf("first once_id = %v, want %s", got, wantOnce)
	}

	if got := h.sendCalls()[1].params["once_id"]; got != wantOnce {
		t.Fatalf("redelivery once_id = %v, want same %s", got, wantOnce)
	}
}

func TestFutureOneOffSourceTaskNotBusyHeldBeforeDue(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	dueAt := base.Add(20 * time.Minute)
	task := Task{
		ID: "fu-future", Title: "Future follow-up", Prompt: "follow up later", Repeat: RepeatOnce, Enabled: true,
		At: dueAt, MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
	}
	working := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking, State: proto.StateWorking}
	c, h, _ := newBusyScheduleHarness(t, task.ID, working)
	c.busyBudget = func(string, int) time.Duration { return 10 * time.Minute }
	c.sched.Tasks = []Task{task}

	// 20 minutes before the task is due: must not be busy-held or start its hold budget early.
	c.RunDue(t.Context(), base)
	c.sched.Mu.Lock()
	_, heldEarly := c.sched.held[task.ID]
	c.sched.Mu.Unlock()
	if heldEarly {
		t.Fatal("future one-off task was added to sc.held 20 minutes before due")
	}
	c.busyMu.Lock()
	earlySince, hasEarlySince := c.busyHoldSince[task.ID]
	heldCount := len(c.busyHeld[[2]string{"mac", "chat-1"}])
	c.busyMu.Unlock()
	if hasEarlySince || heldCount != 0 {
		t.Fatalf("future task recorded busy hold early: since=%v heldCount=%d", earlySince, heldCount)
	}

	// At due time while still working: must hold with a fresh budget starting at dueAt, not exhaust immediately.
	c.RunDue(t.Context(), dueAt)
	if h.sendCount() != 0 {
		t.Fatalf("future task dispatched immediately at due time while source working: %d sends", h.sendCount())
	}
	c.sched.Mu.Lock()
	stillEnabled := c.sched.Tasks[0].Enabled
	c.sched.Mu.Unlock()
	if !stillEnabled {
		t.Fatal("future one-off task exhausted busy budget before due time and was consumed while working")
	}
	c.busyMu.Lock()
	gotSince := c.busyHoldSince[task.ID]
	c.busyMu.Unlock()
	if !gotSince.Equal(dueAt) {
		t.Fatalf("busyHoldSince = %v, want %v", gotSince, dueAt)
	}
}

func TestExpiredRecurringTaskDisablesWhileSourceWorking(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	task := Task{
		ID: "rt-expired", Title: "Expired interval", Prompt: "ping", Repeat: RepeatInterval, EveryMinutes: 10,
		Enabled: true, At: base.Add(-2 * time.Minute), Until: base.Add(-time.Minute),
		MachineID: "mac", SessionID: "chat-1",
	}
	working := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking, State: proto.StateWorking}
	c, h, _ := newBusyScheduleHarness(t, task.ID, working)
	c.sched.Tasks = []Task{task}

	c.RunDue(t.Context(), base)
	if h.sendCount() != 0 {
		t.Fatalf("expired task dispatched: %d sends", h.sendCount())
	}
	c.sched.Mu.Lock()
	enabled := c.sched.Tasks[0].Enabled
	c.sched.Mu.Unlock()
	if enabled {
		t.Fatal("Until-expired recurring task stayed enabled because source session was working")
	}
}

func TestSessionsUpdatedWakesOnExitedSession(t *testing.T) {
	cases := []struct {
		name string
		list []proto.Session
	}{
		{name: "empty session list", list: nil},
		{name: "only unrelated working session", list: []proto.Session{
			{MachineID: "mac", SessionID: "other-chat", Status: proto.StatusWorking, State: proto.StateWorking},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			working := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking, State: proto.StateWorking}
			c, _, _ := newBusyScheduleHarness(t, "fu-exit", working)
			key := [2]string{"mac", "chat-1"}
			wake := c.registerBusyWaiter(key, true)
			t.Cleanup(func() { c.unregisterBusyWaiter(key, wake) })
			c.addBusyHold(key, "fu-exit")
			// Drain any initial wakeup before triggering SessionsUpdated.
			wakeupCh := c.sched.wakeup()
			select {
			case <-wakeupCh:
			default:
			}

			// An unrelated machine's empty list must not wake mac's waiter.
			c.SessionsUpdated("other-mac", nil)
			select {
			case <-wake.ch:
				t.Fatal("unrelated machine update woke mac busyWaiter")
			default:
			}

			c.SessionsUpdated("mac", tc.list)

			select {
			case <-wake.ch:
			default:
				t.Fatal("busyWaiter was not signaled when working session exited from session list")
			}
			select {
			case <-wakeupCh:
			default:
				t.Fatal("schedule wakeup was not signaled for busyHeld task when working session exited")
			}
		})
	}
}

func TestRunDuePrunesStaleBusyHoldsWhenDisabled(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	task := Task{
		ID: "fu-prune", Title: "Prune hold", Prompt: "ping", Repeat: RepeatOnce, Enabled: true,
		At: base.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
	}
	working := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking, State: proto.StateWorking}
	c, _, _ := newBusyScheduleHarness(t, task.ID, working)
	c.sched.Tasks = []Task{task}

	c.RunDue(t.Context(), base)
	c.busyMu.Lock()
	beforeHeld := len(c.busyHeld[[2]string{"mac", "chat-1"}])
	_, beforeSince := c.busyHoldSince[task.ID]
	c.busyMu.Unlock()
	if beforeHeld != 1 || !beforeSince {
		t.Fatalf("expected active busy hold before disable: held=%d since=%v", beforeHeld, beforeSince)
	}

	c.sched.Mu.Lock()
	c.sched.Tasks[0].Enabled = false
	c.sched.Mu.Unlock()
	c.RunDue(t.Context(), base.Add(time.Second))

	c.busyMu.Lock()
	afterHeld := len(c.busyHeld[[2]string{"mac", "chat-1"}])
	_, afterSince := c.busyHoldSince[task.ID]
	c.busyMu.Unlock()
	if afterHeld != 0 || afterSince {
		t.Fatalf("stale busy hold not pruned after disable: held=%d since=%v", afterHeld, afterSince)
	}
}

// busyFaultStore wraps platform.Store to inject a one-shot write failure on DelayedWaitsKey.
type busyFaultStore struct {
	platform.Store
	failNextWrite atomic.Bool
	failedWrites  atomic.Int32
}

func (s *busyFaultStore) PutSetting(ctx context.Context, key string, val any) error {
	if key == DelayedWaitsKey && s.failNextWrite.CompareAndSwap(true, false) {
		s.failedWrites.Add(1)
		return errors.New("injected delayed waits store failure")
	}
	return s.Store.PutSetting(ctx, key, val)
}

func (s *busyFaultStore) CompareSetting(ctx context.Context, key string, expected int64, val any) (bool, error) {
	if key == DelayedWaitsKey && s.failNextWrite.CompareAndSwap(true, false) {
		s.failedWrites.Add(1)
		return false, errors.New("injected delayed waits CAS failure")
	}
	if cas, ok := s.Store.(scheduledrun.CASStore); ok {
		return cas.CompareSetting(ctx, key, expected, val)
	}
	if err := s.Store.PutSetting(ctx, key, val); err != nil {
		return false, err
	}
	return true, nil
}

// Busy-deferred retries must revalidate live schedule state via scheduledDispatchDecision before dispatching,
// so disabling, deleting, re-arming, or expiring a task while waiting drops or skips the stale occurrence (#29065).
func TestBusyDeferredRetryRevalidatesLiveScheduleState(t *testing.T) {
	idle := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusIdle, State: proto.StateIdle}

	t.Run("disabled_recurring_dropped", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		task := Task{
			ID: "rt-busy-disable", Title: "Disabled while busy", Prompt: "ping", Repeat: RepeatInterval, EveryMinutes: 10,
			Enabled: true, At: now.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1",
		}
		c, h, _ := newBusyScheduleHarness(t, task.ID, idle)
		c.busyRetryDelay = func(int) time.Duration { return 10 * time.Minute }
		c.sched.Tasks = []Task{task}
		var attempts atomic.Int32
		h.sendFn = func(busyCallRecord) error {
			if attempts.Add(1) == 1 {
				return busyRPCError("runner_still_running")
			}
			return nil
		}

		c.RunDue(t.Context(), now)
		waitForBusyCondition(t, 5*time.Second, "busy dispatch released", func() bool {
			w, ok := busyDispatchDoc(t, c, task.ID)
			return ok && w.Claim == "" && w.Dispatch.BusyAttempts == 1
		})

		c.sched.Mu.Lock()
		c.sched.Tasks[0].Enabled = false
		c.sched.Mu.Unlock()
		c.SessionsUpdated("mac", []proto.Session{idle})

		waitForBusyCondition(t, 5*time.Second, "disabled busy wait removed", func() bool {
			_, ok := busyDispatchDoc(t, c, task.ID)
			return !ok
		})
		if got := h.sendCount(); got != 1 {
			t.Fatalf("disabled recurring task dispatched on busy retry: got %d sends, want 1", got)
		}
		if runs := busyTaskRuns(c, task.ID); len(runs) != 0 {
			t.Fatalf("disabled recurring task recorded unexpected runs: %+v", runs)
		}
	})

	t.Run("deleted_task_dropped_without_alert", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		task := Task{
			ID: "fu-busy-delete", Title: "Deleted while busy", Prompt: "ping", Repeat: RepeatOnce, Enabled: true,
			At: now.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, _ := newBusyScheduleHarness(t, task.ID, idle)
		c.busyRetryDelay = func(int) time.Duration { return 10 * time.Minute }
		c.sched.Tasks = []Task{task}
		var attempts atomic.Int32
		h.sendFn = func(busyCallRecord) error {
			if attempts.Add(1) == 1 {
				return busyRPCError("runner_still_running")
			}
			return nil
		}

		c.RunDue(t.Context(), now)
		waitForBusyCondition(t, 5*time.Second, "busy dispatch released", func() bool {
			w, ok := busyDispatchDoc(t, c, task.ID)
			return ok && w.Claim == "" && w.Dispatch.BusyAttempts == 1
		})

		c.sched.Mu.Lock()
		c.sched.Tasks = nil
		c.sched.Mu.Unlock()
		c.SessionsUpdated("mac", []proto.Session{idle})

		waitForBusyCondition(t, 5*time.Second, "deleted task wait removed", func() bool {
			_, ok := busyDispatchDoc(t, c, task.ID)
			return !ok
		})
		if got := h.sendCount(); got != 1 {
			t.Fatalf("deleted task dispatched on busy retry: got %d sends, want 1", got)
		}
		if got := h.pushCount(); got != 0 {
			t.Fatalf("deleted task sent failure alert: got %d pushes, want 0", got)
		}
		if runs := busyTaskRuns(c, task.ID); len(runs) != 0 {
			t.Fatalf("deleted task recorded unexpected runs: %+v", runs)
		}
	})

	t.Run("rearmed_oneoff_dropped", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		task := Task{
			ID: "fu-busy-rearm", Title: "Re-armed while busy", Prompt: "ping", Repeat: RepeatOnce, Enabled: true,
			At: now.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, _ := newBusyScheduleHarness(t, task.ID, idle)
		c.busyRetryDelay = func(int) time.Duration { return 10 * time.Minute }
		c.sched.Tasks = []Task{task}
		var attempts atomic.Int32
		h.sendFn = func(busyCallRecord) error {
			if attempts.Add(1) == 1 {
				return busyRPCError("runner_still_running")
			}
			return nil
		}

		c.RunDue(t.Context(), now)
		waitForBusyCondition(t, 5*time.Second, "busy dispatch released", func() bool {
			w, ok := busyDispatchDoc(t, c, task.ID)
			return ok && w.Claim == "" && w.Dispatch.BusyAttempts == 1
		})

		c.sched.Mu.Lock()
		c.sched.Tasks[0].Enabled = true
		c.sched.Tasks[0].At = now.Add(2 * time.Hour)
		c.sched.Mu.Unlock()
		c.SessionsUpdated("mac", []proto.Session{idle})

		waitForBusyCondition(t, 5*time.Second, "re-armed one-off wait removed", func() bool {
			_, ok := busyDispatchDoc(t, c, task.ID)
			return !ok
		})
		if got := h.sendCount(); got != 1 {
			t.Fatalf("re-armed one-off dispatched stale occurrence: got %d sends, want 1", got)
		}
	})

	t.Run("expired_until_records_skip", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		task := Task{
			ID: "rt-busy-until", Title: "Expired while busy", Prompt: "ping", Repeat: RepeatInterval, EveryMinutes: 10,
			Enabled: true, At: now.Add(-time.Minute), Until: now.Add(time.Hour), MachineID: "mac", SessionID: "chat-1",
		}
		c, h, _ := newBusyScheduleHarness(t, task.ID, idle)
		c.busyRetryDelay = func(int) time.Duration { return 10 * time.Minute }
		c.sched.Tasks = []Task{task}
		var attempts atomic.Int32
		h.sendFn = func(busyCallRecord) error {
			if attempts.Add(1) == 1 {
				return busyRPCError("runner_still_running")
			}
			return nil
		}

		c.RunDue(t.Context(), now)
		waitForBusyCondition(t, 5*time.Second, "busy dispatch released", func() bool {
			w, ok := busyDispatchDoc(t, c, task.ID)
			return ok && w.Claim == "" && w.Dispatch.BusyAttempts == 1
		})

		c.sched.Mu.Lock()
		c.sched.Tasks[0].Until = now.Add(-time.Second)
		c.sched.Mu.Unlock()
		c.SessionsUpdated("mac", []proto.Session{idle})

		waitForBusyCondition(t, 5*time.Second, "until-expired busy wait removed", func() bool {
			_, ok := busyDispatchDoc(t, c, task.ID)
			return !ok
		})
		if got := h.sendCount(); got != 1 {
			t.Fatalf("expired recurring task dispatched on busy retry: got %d sends, want 1", got)
		}
		var skipped int
		for _, r := range busyTaskRuns(c, task.ID) {
			if r.Status == RunSkipped {
				skipped++
			}
		}
		if skipped != 1 {
			t.Fatalf("expired recurring task recorded %d RunSkipped runs, want 1", skipped)
		}
	})
}

// Transient store write errors during busy release or busy-retry claim must recover via rearm/retry instead of
// stranding the persisted wait (#29065).
func TestBusyDeferredRetryRecoversFromTransientStoreErrors(t *testing.T) {
	idle := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusIdle, State: proto.StateIdle}

	t.Run("transient_release_error_retries_and_delivers", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		task := Task{
			ID: "fu-busy-rel-err", Title: "Release error", Prompt: "ping", Repeat: RepeatOnce, Enabled: true,
			At: now.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, base := newBusyScheduleHarness(t, task.ID, idle)
		fs := &busyFaultStore{Store: base.Store()}
		h.store = fs
		c.sched.RecoveryWait = 15 * time.Millisecond
		c.sched.RetryWait = 15 * time.Millisecond
		c.sched.Tasks = []Task{task}
		var attempts atomic.Int32
		h.sendFn = func(busyCallRecord) error {
			if attempts.Add(1) == 1 {
				// Fail the next DelayedWaitsKey write (the busy release) once.
				fs.failNextWrite.Store(true)
				return busyRPCError("runner_still_running")
			}
			return nil
		}

		c.RunDue(t.Context(), now)
		waitForBusyCondition(t, 5*time.Second, "redelivery after transient release failure", func() bool {
			return fs.failedWrites.Load() == 1 && h.sendCount() == 2
		})
	})

	t.Run("transient_claim_error_rearms_and_delivers", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		task := Task{
			ID: "fu-busy-claim-err", Title: "Claim error", Prompt: "ping", Repeat: RepeatOnce, Enabled: true,
			At: now.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, base := newBusyScheduleHarness(t, task.ID, idle)
		fs := &busyFaultStore{Store: base.Store()}
		h.store = fs
		c.busyRetryDelay = func(int) time.Duration { return 10 * time.Minute }
		c.sched.RecoveryWait = 15 * time.Millisecond
		c.sched.RetryWait = 15 * time.Millisecond
		c.sched.Tasks = []Task{task}
		var attempts atomic.Int32
		h.sendFn = func(busyCallRecord) error {
			if attempts.Add(1) == 1 {
				return busyRPCError("runner_still_running")
			}
			return nil
		}

		c.RunDue(t.Context(), now)
		waitForBusyCondition(t, 5*time.Second, "busy dispatch released", func() bool {
			w, ok := busyDispatchDoc(t, c, task.ID)
			return ok && w.Claim == "" && w.Dispatch.BusyAttempts == 1
		})

		// Fail the next DelayedWaitsKey write (ClaimDelayedWait inside runBusyDeferredRetry) once, then wake.
		fs.failNextWrite.Store(true)
		c.SessionsUpdated("mac", []proto.Session{idle})

		waitForBusyCondition(t, 5*time.Second, "redelivery after transient claim failure", func() bool {
			return fs.failedWrites.Load() == 1 && h.sendCount() == 2
		})
	})
}
