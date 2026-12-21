package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fallbackHost is the transient harness's host with the launcher fallback's capability (LauncherFallbackHost) and
// what a run on a new conversation of its own needs: each start on a launcher fails with that launcher's error in
// starts, or starts conversation fb-<launcher>.
type fallbackHost struct {
	*transientTestHost
	on        bool
	relay     bool // assistant.schedule_conclusion_relay in effect as well (#30415)
	launchers []assistantwire.ModelBinding

	fmu     sync.Mutex
	starts  map[string]error
	started []string // the launchers a conversation was started on, in order
	asked   []string // tier@machine FallbackLaunchers was asked for
	kept    []keptFallback
	inboxed []keptFallback
}

type keptFallback struct{ to, src, title, text string }

func (h *fallbackHost) ScheduleLauncherFallback(context.Context) (string, *bool) {
	if h.on {
		return "", new(true)
	}
	return "", nil
}

func (h *fallbackHost) ScheduleConclusionRelay(context.Context) (string, *bool) {
	if h.relay {
		return "", new(true)
	}
	return "", nil
}

func (h *fallbackHost) ConversationLink(_ context.Context, machine, sid string) (string, string) {
	return machine + "/" + sid, ""
}

func (h *fallbackHost) FallbackLaunchers(_ context.Context, tier, machine string) []assistantwire.ModelBinding {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	h.asked = append(h.asked, tier+"@"+machine)
	return h.launchers
}

func (h *fallbackHost) EscalateScheduleFailure(_ context.Context, machine, session, title, text string) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	h.inboxed = append(h.inboxed, keptFallback{to: machine + "/" + session, title: title, text: text})
}

func (h *fallbackHost) KeepNoticeLater(to, src, title, text string) (int, bool) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	h.kept = append(h.kept, keptFallback{to: to, src: src, title: title, text: text})
	return len(h.kept), true
}

func (h *fallbackHost) KeepConclusionLater(to, src, title, text, _ string) (int, bool) {
	return h.KeepNoticeLater(to, src, title, text)
}

func (h *fallbackHost) PrepareSpace(context.Context, string, string) (string, error) { return "", nil }
func (h *fallbackHost) MachineFallbackScheduleMachine(_ context.Context, def string, _ time.Time) string {
	return def
}
func (h *fallbackHost) MissingAssistantMachine(context.Context) error {
	return errors.New("no machine")
}
func (h *fallbackHost) TaskOwnOrigin(context.Context, Task) bool     { return true }
func (h *fallbackHost) TitleFixed(string, string, time.Time, string) {}

func (h *fallbackHost) StartTaskConversation(_ context.Context, _ Task, _ string, ex TaskExecution, _ string) (proto.Session, error) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	h.started = append(h.started, ex.Launcher)
	if err := h.starts[ex.Launcher]; err != nil {
		return proto.Session{}, err
	}
	return proto.Session{MachineID: ex.MachineID, SessionID: "fb-" + ex.Launcher, Launcher: ex.Launcher}, nil
}

func (h *fallbackHost) snapshot() (started, asked []string, kept, inboxed []keptFallback) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	return append([]string(nil), h.started...), append([]string(nil), h.asked...),
		append([]keptFallback(nil), h.kept...), append([]keptFallback(nil), h.inboxed...)
}

// fallbackModelsHost is busyModelsHost on the test platform base whose nodes never answer: a launcher catalog that
// cannot be read, which a run on a new conversation goes past (CheckTaskLauncher: unknown).
type fallbackModelsHost struct {
	*busyModelsHost
	*platformtest.FakeBase
}

func (h fallbackModelsHost) Store() platform.Store                                      { return h.busyModelsHost.Store() }
func (h fallbackModelsHost) Lang(ctx context.Context) i18n.Lang                         { return h.busyModelsHost.Lang(ctx) }
func (fallbackModelsHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context { return ctx }
func (fallbackModelsHost) Canonical(machine string) string                              { return machine }
func (fallbackModelsHost) DeviceLayer() models.DeviceLayer                              { return nil }
func (fallbackModelsHost) Call(context.Context, string, string, any, any) error {
	return errors.New("the node does not answer in this test")
}

func newFallbackHarness(t *testing.T, on bool, runCtx context.Context) (*Component, *fallbackHost) {
	t.Helper()
	_, th, base := newTransientHarness(t, "job", runCtx)
	th.models = models.New(fallbackModelsHost{&busyModelsHost{store: base.MemStore(), taskID: "job"}, base})
	h := &fallbackHost{transientTestHost: th, on: on, starts: map[string]error{},
		launchers: []assistantwire.ModelBinding{{Provider: "launcher.claude"}, {Provider: "launcher.codex"}}}
	c := NewWithFeatures(h, nil, nil, h.PushRoutine)
	c.sched.Loaded = true
	c.setTransientRandForTest(func(int64) int64 { return 0 })
	c.SetTransientRetryPolicy(0, 0, time.Second, time.Second, time.Second, time.Second)
	return c, h
}

func fallbackTask(now time.Time) Task {
	return Task{ID: "job", Title: "Life digest", Prompt: "Summarize", Repeat: RepeatInterval, EveryMinutes: 60,
		Enabled: true, MachineID: "mac", LastRun: now, RunMachineID: "mac", RunSessionID: "own-1", RunLauncher: "claude"}
}

func limitErr() error { return rpc.NotSent(errors.New("usage limit reached")) }

func TestLauncherFallbackOffChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c, h := newFallbackHarness(t, false, runCtx)
		h.starts["claude"] = limitErr()
		now := time.Now().UTC()
		task := fallbackTask(now)
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}
		if _, err := c.RunTask(task, now, now, false, false); err == nil {
			t.Fatal("the run should fail")
		}
		started, asked, kept, inboxed := h.snapshot()
		if len(started) != 1 || len(asked) != 0 || len(kept) != 0 || len(inboxed) != 0 {
			t.Fatalf("switch off: started %v, asked %v, kept %v, inboxed %v; want one start and nothing else", started, asked, kept, inboxed)
		}
		cancel()
		synctest.Wait()
	})
}

// With assistant.schedule_conclusion_relay on too, the main conversation still gets the escalation alone: neither the
// rerun run nor the failed rerun is relayed as well (#30415).
func TestLauncherFallbackRerunsOnceOnTheNextLauncherThenEscalates(t *testing.T) {
	for _, relay := range []bool{false, true} {
		t.Run(fmt.Sprintf("relay=%v", relay), func(t *testing.T) { fallbackRerunsOnceThenEscalates(t, relay) })
	}
}

func fallbackRerunsOnceThenEscalates(t *testing.T, relay bool) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c, h := newFallbackHarness(t, true, runCtx)
		h.relay = relay
		h.starts["claude"], h.starts["codex"] = limitErr(), errors.New("codex: not signed in")
		h.sendUnknown = func(error) bool { return false }
		now := time.Now().UTC()
		task := fallbackTask(now)
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}
		if _, err := c.RunTask(task, now, now, false, false); err == nil {
			t.Fatal("the run should fail")
		}
		started, asked, kept, inboxed := h.snapshot()
		if strings.Join(started, ",") != "claude,codex" {
			t.Fatalf("started %v, want claude then codex once (rerun once, on the role's next launcher)", started)
		}
		if strings.Join(asked, ",") != "@mac" {
			t.Fatalf("asked %v, want the default role on mac once", asked)
		}
		if len(kept) != 1 || kept[0].to != "main-chat" || kept[0].src != cardScheduleFailed {
			t.Fatalf("kept %+v, want one quiet escalation for the main conversation", kept)
		}
		for _, want := range []string{"Life digest", "task=job", "claude", "codex: not signed in"} {
			if !strings.Contains(kept[0].text, want) {
				t.Fatalf("escalation %q lacks %q", kept[0].text, want)
			}
		}
		if len(inboxed) != 1 || inboxed[0].text != kept[0].text {
			t.Fatalf("inboxed %+v, want the same escalation once", inboxed)
		}
		runs := c.sched.Runs
		if len(runs) != 2 || runs[0].Retried || !runs[1].Retried || runs[1].fallbackFrom != "claude" ||
			runs[1].Execution == nil || runs[1].Execution.Launcher != "codex" {
			t.Fatalf("runs %+v, want the failed run and one retried fallback run on codex", runs)
		}
		cancel()
		synctest.Wait()
	})
}

// A failure the fallback neither reruns nor escalates (the role has no other launcher, first failure) is relayed once.
func TestLauncherFallbackLeavesAFailureItDoesNotHandleToTheRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c, h := newFallbackHarness(t, true, runCtx)
		h.relay, h.launchers = true, []assistantwire.ModelBinding{{Provider: "launcher.claude"}}
		h.starts["claude"] = limitErr()
		now := time.Now().UTC()
		task := fallbackTask(now)
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}
		if _, err := c.RunTask(task, now, now, false, false); err == nil {
			t.Fatal("the run should fail")
		}
		started, _, kept, inboxed := h.snapshot()
		lang := h.Lang(context.Background())
		relayed := i18n.T(lang, "assistant-schedule.conclusion_failed", i18n.Args{"name": task.LabelIn(lang)})
		if len(started) != 1 || len(inboxed) != 0 || len(kept) != 1 || kept[0].to != "main-chat" ||
			kept[0].title != relayed || !strings.Contains(kept[0].text, "task=job") {
			t.Fatalf("started %v, kept %+v, inboxed %+v; want one start and the failure relayed once", started, kept, inboxed)
		}
		cancel()
		synctest.Wait()
	})
}

func TestLauncherFallbackRoundGoesIntoANewConversationAndTheTaskKeepsItsOwn(t *testing.T) {
	c, h := newFallbackHarness(t, true, context.Background())
	h.starts["codex"] = rpc.NotSent(errors.New("codex refused"))
	now := time.Now().UTC()
	task := fallbackTask(now)
	task.SessionID = "chat-1" // bound to a conversation on the launcher that failed
	c.sched.Tasks = []Task{task}
	// The run on the bound conversation failed on its usage limit: the watcher hands it here.
	run := ScheduleRun{ID: "run_a", RefID: "job", MachineID: "mac", SessionID: "chat-1", Status: RunFailed,
		Execution: &TaskExecution{MachineID: "mac", Launcher: "claude"}}
	c.sched.Runs = []ScheduleRun{run}
	if reran, _ := c.fallBackOrEscalate(context.Background(), task, run, "mac", "usage limit", true); !reran {
		t.Fatal("a usage-limited run should fall back")
	}
	started, _, _, _ := h.snapshot()
	if strings.Join(started, ",") != "codex" {
		t.Fatalf("started %v, want a new conversation on codex", started)
	}
	if times, _ := h.sendRecords(); len(times) != 0 {
		t.Fatalf("the fallback round was sent into the bound conversation %d times", len(times))
	}
	got := c.sched.Tasks[0]
	if got.SessionID != "chat-1" || got.RunSessionID != "own-1" || got.RunLauncher != "claude" {
		t.Fatalf("task %+v: its own conversation and launcher must stay for the next runs", got)
	}
}

func TestLauncherFallbackLeavesOutWhatItMustNot(t *testing.T) {
	now := time.Now().UTC()
	ex := &TaskExecution{MachineID: "mac", Launcher: "claude"}
	cases := []struct {
		name    string
		on      bool
		task    func(*Task)
		run     ScheduleRun
		limited bool
		list    []assistantwire.ModelBinding
	}{
		{name: "switch off", run: ScheduleRun{ID: "r", Execution: ex}, limited: true},
		{name: "not a limit", on: true, run: ScheduleRun{ID: "r", Execution: ex}},
		{name: "already a retry", on: true, run: ScheduleRun{ID: "r", Execution: ex, Retried: true}, limited: true},
		{name: "run now", on: true, run: ScheduleRun{ID: "r", Execution: ex, Manual: true}, limited: true},
		{name: "dashboard routine", on: true, task: func(t *Task) { t.PageID = "page" }, run: ScheduleRun{ID: "r", Execution: ex}, limited: true},
		{name: "unconfirmed", on: true, run: ScheduleRun{ID: "r", Execution: ex, DeliveryUnknown: true}, limited: true},
		{name: "no other launcher", on: true, run: ScheduleRun{ID: "r", Execution: ex}, limited: true,
			list: []assistantwire.ModelBinding{{Provider: "launcher.claude"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newFallbackHarness(t, tc.on, context.Background())
			if tc.list != nil {
				h.launchers = tc.list
			}
			task := fallbackTask(now)
			if tc.task != nil {
				tc.task(&task)
			}
			c.sched.Tasks = []Task{task}
			if reran, escalated := c.fallBackOrEscalate(context.Background(), task, tc.run, "mac", "usage limit", tc.limited); reran || escalated {
				t.Fatal("fell back")
			}
			started, _, kept, inboxed := h.snapshot()
			if len(started) != 0 || len(kept) != 0 || len(inboxed) != 0 {
				t.Fatalf("started %v, kept %v, inboxed %v; want nothing", started, kept, inboxed)
			}
		})
	}
}

func TestLauncherFallbackEscalatesTheSecondFailureInARowOnce(t *testing.T) {
	for _, on := range []bool{false, true} {
		c, h := newFallbackHarness(t, on, context.Background())
		now := time.Now().UTC()
		task := fallbackTask(now)
		c.sched.Tasks = []Task{task}
		first := ScheduleRun{ID: "run_1", RefID: "job", Status: RunFailed, Error: "boom"}
		second := ScheduleRun{ID: "run_2", RefID: "job", Status: RunFailed, Error: "boom again"}
		c.sched.Runs = []ScheduleRun{first}
		c.fallBackOrEscalate(context.Background(), task, first, "mac", "boom", false)
		if _, _, kept, _ := h.snapshot(); len(kept) != 0 {
			t.Fatalf("on=%t: one failure escalated: %+v", on, kept)
		}
		c.sched.Runs = append(c.sched.Runs, second)
		c.fallBackOrEscalate(context.Background(), task, second, "mac", "boom again", false)
		c.fallBackOrEscalate(context.Background(), task, second, "mac", "boom again", false)
		_, _, kept, inboxed := h.snapshot()
		want := 0
		if on {
			want = 1
		}
		if len(kept) != want || len(inboxed) != want {
			t.Fatalf("on=%t: kept %+v, inboxed %+v; want %d each", on, kept, inboxed, want)
		}
		if on && !strings.Contains(kept[0].text, i18n.T(h.Lang(context.Background()), "assistant-schedule.fallback_twice")) {
			t.Fatalf("escalation %q should say it failed twice in a row", kept[0].text)
		}
	}
}

func TestLauncherFallbackNeedsItsHost(t *testing.T) {
	c := New(serviceHostStub{})
	run := ScheduleRun{ID: "r", Execution: &TaskExecution{Launcher: "claude"}}
	if reran, escalated := c.fallBackOrEscalate(context.Background(), Task{ID: "job"}, run, "mac", "usage limit", true); reran || escalated {
		t.Fatal("a host without LauncherFallbackHost fell back")
	}
}
