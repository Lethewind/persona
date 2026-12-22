package idleclose

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func testSession(at time.Time) proto.Session {
	return proto.Session{
		SessionID: "session-a", MachineID: "machine-a", Agent: "claude", PaneID: "pane-a",
		Status: proto.StatusIdle, StartedByPersona: true, UpdatedAt: at,
	}
}

func TestRetirableAfter(t *testing.T) {
	now := time.Now()
	done := now.Add(-time.Hour)
	old := now.Add(-time.Hour)
	cases := []struct {
		name string
		edit func(*proto.Session)
		done time.Time
		want bool
	}{
		{"idle long enough", func(*proto.Session) {}, done, true},
		{"done status", func(s *proto.Session) { s.Status = proto.StatusDone }, done, true},
		{"done, unread", func(s *proto.Session) { s.State = proto.StateUnread }, done, true},
		{"codex", func(s *proto.Session) { s.Agent = "codex" }, done, true},
		{"agy in a pane", func(s *proto.Session) { s.Agent = "agy" }, done, true},
		{"agy run by its runtime", func(s *proto.Session) { s.Agent, s.SourceKind = "agy", "runtime" }, done, false},
		{"cursor", func(s *proto.Session) { s.Agent = "cursor" }, done, false},
		{"task done just now", func(*proto.Session) {}, now.Add(-time.Second), false},
		{"active just now", func(s *proto.Session) { s.UpdatedAt = now.Add(-time.Second) }, done, false},
		{"working", func(s *proto.Session) { s.Status = proto.StatusWorking }, done, false},
		{"blocked", func(s *proto.Session) { s.Status = proto.StatusBlocked }, done, false},
		{"unknown status", func(s *proto.Session) { s.Status = proto.StatusUnknown }, done, false},
		{"needs you", func(s *proto.Session) { s.State = proto.StateNeedsYou }, done, false},
		{"awaits reply", func(s *proto.Session) { s.AwaitsReply = true }, done, false},
		{"pending question", func(s *proto.Session) { s.PendingInteractions = 1 }, done, false},
		{"queued", func(s *proto.Session) { s.Queued = []string{"next"} }, done, false},
		{"background shell", func(s *proto.Session) { s.Background = []proto.BackgroundTask{{}} }, done, false},
		{"subagent running", func(s *proto.Session) { s.Subagents = []proto.Subagent{{Running: true}} }, done, false},
		{"subagent finished", func(s *proto.Session) { s.Subagents = []proto.Subagent{{}} }, done, true},
		{"workflow running", func(s *proto.Session) { s.Workflows = []proto.Workflow{{TaskID: "workflow-a", Running: true}} }, done, false},
		{"workflow ended", func(s *proto.Session) {
			s.Workflows = []proto.Workflow{{TaskID: "workflow-a", Status: proto.WorkflowCompleted}}
		}, done, true},
		{"loop", func(s *proto.Session) { s.Loop = &proto.LoopInfo{} }, done, false},
		{"serving a port", func(s *proto.Session) { s.Ports = []proto.Port{{}} }, done, false},
		{"offline", func(s *proto.Session) { s.Status, s.PaneID = proto.StatusOffline, "" }, done, false},
		{"starting", func(s *proto.Session) { s.Starting = true }, done, false},
		{"assistant", func(s *proto.Session) { s.Assistant = true }, done, false},
		{"another tool's", func(s *proto.Session) { s.SourceKind = "external-app" }, done, false},
		{"not started by the hub", func(s *proto.Session) { s.StartedByPersona = false }, done, false},
		{"a runtime's agent", func(s *proto.Session) { s.Agent = "runtime-agent" }, done, false},
	}
	for _, c := range cases {
		s := testSession(old)
		c.edit(&s)
		if got := RetirableAfter(s, c.done, now, time.Hour); got != c.want {
			t.Errorf("%s: RetirableAfter = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCloseableTiersAndProtections(t *testing.T) {
	now := time.Now()
	old := now.Add(-13 * time.Hour)
	recent := now.Add(-5 * time.Minute)
	wake := now.Add(time.Hour)
	idle := 12 * time.Hour
	doneDelay := 30 * time.Minute
	cases := []struct {
		name string
		edit func(*proto.Session)
		idle time.Duration
		done time.Duration
		task TaskProtection
		want Decision
	}{
		{
			name: "done ignores recent open decision-wait update",
			edit: func(s *proto.Session) {
				s.Status = proto.StatusDone
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
			},
			idle: idle, done: doneDelay,
			task: NewTaskProtection(true, now.Add(-time.Hour), false).WithDecisionWait(true),
			want: Decision{close: true, tier: TierDone, quiet: 13 * time.Hour},
		},
		{
			name: "done still waits for its own quiet period",
			edit: func(s *proto.Session) {
				s.Status, s.UpdatedAt = proto.StatusDone, recent
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
			},
			idle: 0, done: doneDelay,
			want: Decision{},
		},
		{
			name: "done tier off and ordinary tier off",
			edit: func(s *proto.Session) { s.Status = proto.StatusDone },
			idle: 0, done: 0,
			want: Decision{},
		},
		{
			name: "done keeps user acceptance protection",
			edit: func(s *proto.Session) {
				s.Status = proto.StatusDone
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
			},
			idle: idle, done: doneDelay,
			task: NewTaskProtection(true, now, true),
			want: Decision{},
		},
		{
			name: "done keeps session wake protection",
			edit: func(s *proto.Session) {
				s.Status = proto.StatusDone
				s.Work = &proto.WorkState{Phase: proto.WorkDone, WakeAt: wake}
			},
			idle: idle, done: doneDelay,
			want: Decision{},
		},
		{
			name: "done keeps blocked work protection",
			edit: func(s *proto.Session) {
				s.Status = proto.StatusDone
				s.Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal}
			},
			idle: idle, done: doneDelay,
			want: Decision{},
		},
		{
			name: "done status without work evidence cannot bypass open task protection",
			edit: func(s *proto.Session) { s.Status = proto.StatusDone },
			idle: idle, done: doneDelay,
			task: NewTaskProtection(true, now.Add(-time.Hour), false),
			want: Decision{},
		},
		{
			name: "no open todo with ordinary idle off still needs work evidence",
			edit: func(s *proto.Session) { s.Status = proto.StatusDone },
			idle: 0, done: doneDelay,
			want: Decision{},
		},
		{
			name: "empty work phase is not done evidence",
			edit: func(s *proto.Session) {
				s.Status = proto.StatusDone
				s.Work = &proto.WorkState{}
			},
			idle: 0, done: doneDelay,
			want: Decision{},
		},
		{
			name: "done evidence on an active open todo stays under the ordinary protection",
			edit: func(s *proto.Session) {
				s.Status = proto.StatusDone
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
			},
			idle: idle, done: doneDelay,
			task: NewTaskProtection(true, now.Add(-time.Hour), false),
			want: Decision{},
		},
		{
			name: "viewed idle terminal with done evidence uses the completed tier",
			edit: func(s *proto.Session) {
				s.Status = proto.StatusIdle
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
			},
			idle: 0, done: doneDelay,
			want: Decision{close: true, tier: TierDone, quiet: 13 * time.Hour},
		},
		{
			name: "ordinary idle keeps recent open task protection",
			edit: func(*proto.Session) {},
			idle: idle, done: 0,
			task: NewTaskProtection(true, now.Add(-time.Hour), false),
			want: Decision{},
		},
		{
			name: "ordinary idle closes a stalled open task",
			edit: func(*proto.Session) {},
			idle: idle, done: 0,
			task: NewTaskProtection(true, now.Add(-40*time.Hour), false),
			want: Decision{close: true, tier: TierIdle, quiet: 13 * time.Hour},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := testSession(old)
			c.edit(&s)
			got := Closeable(s, old, now, c.idle, c.done, c.task)
			if got.ShouldClose() != c.want.close || got.Tier() != c.want.tier {
				t.Fatalf("Closeable = %+v, want close=%v tier=%q", got, c.want.close, c.want.tier)
			}
			if got.ShouldClose() && got.Quiet() < c.want.quiet {
				t.Fatalf("quiet = %s, want at least %s", got.Quiet(), c.want.quiet)
			}
		})
	}
}

func TestDoneWorkingBackgroundStartsQuietOnlyAfterItEnds(t *testing.T) {
	now := time.Now()
	busyAt := now.Add(-2 * time.Hour)
	s := testSession(busyAt)
	s.Status = proto.StatusDone
	s.State = proto.StateWorking
	s.Background = []proto.BackgroundTask{{}}
	if !Busy(s) {
		t.Fatal("running background work was not observed as busy")
	}
	if got := Closeable(s, busyAt, now, 12*time.Hour, 30*time.Minute, TaskProtection{}); got.ShouldClose() {
		t.Fatalf("done session with working state and background work closed: %+v", got)
	}

	// The root restarts its observation clock while busy. When the background task ends, the session is idle and its
	// work phase is done, but the quiet period starts at that transition.
	ended := now
	s.State = proto.StateIdle
	s.Work = &proto.WorkState{Phase: proto.WorkDone}
	s.Background = nil
	if Busy(s) {
		t.Fatal("idle session after background work still counted as busy")
	}
	if got := Closeable(s, ended, ended, 12*time.Hour, 30*time.Minute, TaskProtection{}); got.ShouldClose() {
		t.Fatalf("closed immediately after background work ended: %+v", got)
	}
	later := ended.Add(31 * time.Minute)
	got := Closeable(s, ended, later, 12*time.Hour, 30*time.Minute, TaskProtection{})
	if !got.ShouldClose() || got.Tier() != TierDone {
		t.Fatalf("after the quiet period, decision = %+v, want done close", got)
	}
}

func TestEvaluateTodoGate(t *testing.T) {
	now := time.Now()
	older := NewTodoGateFact(now.Add(-time.Hour), true, false)
	newerActive := NewTodoGateFact(now, false, false)
	userCheck := NewTodoGateFact(now, false, true)

	open, touched, check, waiting := EvaluateTodoGate(nil, false)
	if open || !waiting || !touched.IsZero() || check {
		t.Fatalf("no open todo: open=%v touched=%v check=%v waiting=%v", open, touched, check, waiting)
	}
	open, touched, check, waiting = EvaluateTodoGate([]TodoGateFact{older, NewTodoGateFact(now, true, false)}, false)
	if !open || !waiting || !touched.Equal(now) || check {
		t.Fatalf("all decision waits: open=%v touched=%v check=%v waiting=%v", open, touched, check, waiting)
	}
	if _, _, _, waiting = EvaluateTodoGate([]TodoGateFact{older, newerActive}, false); waiting {
		t.Fatal("one active open todo must defeat the decision-wait exemption")
	}
	if _, _, check, _ = EvaluateTodoGate([]TodoGateFact{userCheck}, false); !check {
		t.Fatal("user acceptance was not aggregated")
	}
	if open, _, _, waiting = EvaluateTodoGate(nil, true); !open || waiting {
		t.Fatal("a missing active todo row must fail closed")
	}
}

func TestSettingsDefaultsAndValidation(t *testing.T) {
	if got := DoneAfter(nil); got != 30*time.Minute {
		t.Fatalf("unset done_close_minutes = %s, want 30m", got)
	}
	zero, seven, negative := 0, 7, -1
	if got := DoneAfter(&zero); got != 0 {
		t.Fatalf("zero = %s, want off", got)
	}
	if got := DoneAfter(&seven); got != 7*time.Minute {
		t.Fatalf("seven minutes = %s", got)
	}
	if got := DoneAfter(&negative); got != 30*time.Minute {
		t.Fatalf("negative stored value = %s, want the default", got)
	}
	if got := IdleAfter(nil); got != 12*time.Hour {
		t.Fatalf("unset idle_close_hours = %s, want 12h", got)
	}
	for _, valid := range []int{0, 30, MaxDoneCloseMinutes} {
		if !ValidDoneMinutes(valid) {
			t.Fatalf("%d should be accepted", valid)
		}
	}
	if ValidDoneMinutes(-1) || ValidDoneMinutes(MaxDoneCloseMinutes+1) {
		t.Fatal("invalid done_close_minutes was accepted")
	}
}

func testRuntimeSession(agent string, at time.Time, canClose bool) proto.Session {
	return proto.Session{
		SessionID:        agent + "-11111111-2222-4333-8444-555555555555",
		MachineID:        "machine-a",
		Agent:            agent,
		SourceKind:       proto.SourceRuntime,
		Status:           proto.StatusDone,
		StartedByPersona: true,
		UpdatedAt:        at,
		Capabilities:     &proto.SessionCapabilities{Read: true, Send: true, Terminal: false, Close: proto.Bool(canClose), ReversibleClose: canClose},
	}
}

func TestRuntimeIdleAndDoneClosePolicies(t *testing.T) {
	now := time.Now()
	quietDone := now.Add(-45 * time.Minute)
	quietIdle := now.Add(-13 * time.Hour)
	idle := 12 * time.Hour
	doneDelay := 30 * time.Minute

	for _, tc := range []struct {
		name  string
		build func() proto.Session
		since time.Time
		task  TaskProtection
		want  bool
		tier  string
	}{
		{
			name: "agy runtime done tier",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietDone, true)
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietDone, want: true, tier: TierDone,
		},
		{
			name: "agy runtime idle tier without work state",
			build: func() proto.Session {
				return testRuntimeSession("agy", quietIdle, true)
			},
			since: quietIdle, want: true, tier: TierIdle,
		},
		{
			name: "antigravity-desktop runtime done tier",
			build: func() proto.Session {
				s := testRuntimeSession("antigravity-desktop", quietDone, true)
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietDone, want: true, tier: TierDone,
		},
		{
			name: "antigravity-desktop runtime idle tier",
			build: func() proto.Session {
				return testRuntimeSession("antigravity-desktop", quietIdle, true)
			},
			since: quietIdle, want: true, tier: TierIdle,
		},
		{
			name: "close false is skipped",
			build: func() proto.Session {
				s := testRuntimeSession("antigravity-desktop", quietIdle, false)
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "assistant runtime is protected",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.Assistant = true
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "non-persona desktop session is protected",
			build: func() proto.Session {
				s := testRuntimeSession("antigravity-desktop", quietIdle, true)
				s.StartedByPersona = false
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "runtime awaits reply is protected",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.AwaitsReply = true
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "runtime working is protected",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.Status = proto.StatusWorking
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "runtime pending interaction is protected",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.PendingInteractions = 1
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "runtime queued message is protected",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.Queued = []string{"follow up"}
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "runtime wake due is protected",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.Work = &proto.WorkState{Phase: proto.WorkDone, WakeAt: now.Add(time.Hour)}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "runtime blocked work is protected",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.Work = &proto.WorkState{Phase: proto.WorkBlocked}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "runtime user check todo is protected",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, task: NewTaskProtection(true, now, true), want: false,
		},
		{
			name: "irreversible close runtime (e.g. ACP/Grok/Paseo) is NOT auto-retired",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.Capabilities.ReversibleClose = false
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "interrupted runtime status is skipped (aligned with node runtimeCloseTarget)",
			build: func() proto.Session {
				s := testRuntimeSession("antigravity-desktop", quietIdle, true)
				s.Status = proto.StatusInterrupted
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "held undelivered owner input is protected",
			build: func() proto.Session {
				s := testRuntimeSession("antigravity-desktop", quietIdle, true)
				held := []proto.UndeliveredMessage{{ID: "m1", Text: "follow up", State: proto.UndeliveredWaiting}}
				s.Undelivered = &held
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, want: false,
		},
		{
			name: "missing active todo record vetoes BOTH done and 13h idle tiers",
			build: func() proto.Session {
				s := testRuntimeSession("antigravity-desktop", quietIdle, true)
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, task: EvaluateTodoGateProtection(nil, true), want: false,
		},
		{
			name: "runtime active open todo is protected",
			build: func() proto.Session {
				s := testRuntimeSession("agy", quietIdle, true)
				s.Work = &proto.WorkState{Phase: proto.WorkDone}
				return s
			},
			since: quietIdle, task: NewTaskProtection(true, now.Add(-time.Hour), false), want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.build()
			got := Closeable(s, tc.since, now, idle, doneDelay, tc.task)
			if got.ShouldClose() != tc.want || (tc.want && got.Tier() != tc.tier) {
				t.Fatalf("Closeable = (close=%v tier=%q), want (close=%v tier=%q)", got.ShouldClose(), got.Tier(), tc.want, tc.tier)
			}
		})
	}

	// RetirableAfter directly enforces WorkBlocked and WakeAt for completed-task sweeps too.
	blocked := testRuntimeSession("antigravity-desktop", quietIdle, true)
	blocked.Work = &proto.WorkState{Phase: proto.WorkBlocked}
	if RetirableAfter(blocked, quietIdle, now, idle) {
		t.Fatal("RetirableAfter admitted WorkBlocked runtime")
	}
	waking := testRuntimeSession("antigravity-desktop", quietIdle, true)
	waking.Work = &proto.WorkState{WakeAt: now.Add(time.Hour)}
	if RetirableAfter(waking, quietIdle, now, idle) {
		t.Fatal("RetirableAfter admitted WakeAt runtime")
	}

	// Trackable admits reversible closeable runtime sessions and terminal panes, excluding irreversible, offline, interrupted, and close:false runtimes.
	if !Trackable(testRuntimeSession("antigravity-desktop", quietIdle, true)) {
		t.Fatal("Trackable rejected reversible antigravity-desktop runtime")
	}
	irreversible := testRuntimeSession("agy", quietIdle, true)
	irreversible.Capabilities.ReversibleClose = false
	if Trackable(irreversible) {
		t.Fatal("Trackable admitted irreversible runtime")
	}
	interrupted := testRuntimeSession("antigravity-desktop", quietIdle, true)
	interrupted.Status = proto.StatusInterrupted
	if Trackable(interrupted) {
		t.Fatal("Trackable admitted interrupted runtime")
	}
	if Trackable(testRuntimeSession("antigravity-desktop", quietIdle, false)) {
		t.Fatal("Trackable admitted close:false runtime")
	}
	offline := testRuntimeSession("antigravity-desktop", quietIdle, true)
	offline.Status = proto.StatusOffline
	if Trackable(offline) {
		t.Fatal("Trackable admitted offline runtime")
	}
	if !Busy(proto.Session{Status: proto.StatusIdle, AwaitsReply: true}) {
		t.Fatal("Busy must treat AwaitsReply as active")
	}
}

func TestSessionPinned(t *testing.T) {
	same := func(a, b string) bool { return a == b || (a == "alias" && b == "box") }
	fleetPins := []string{"box/agy-1", "alias/agy-2", "box/agy-pane-old"}
	convPins := []assistantwire.ConversationPin{
		{MachineID: "box", ConversationID: "agy-3"},
		{ConversationID: "agy-4"},
	}
	for _, sid := range []string{"agy-1", "agy-2", "agy-3", "agy-4"} {
		if !SessionPinned("box", sid, fleetPins, convPins, same) {
			t.Errorf("SessionPinned(box, %s) = false, want true", sid)
		}
	}
	aliased := proto.Session{SessionID: "desktop-agy-1"}
	aliased.SetAliases([]string{"agy-pane-old"})
	if !SessionOrAliasPinned("box", aliased, fleetPins, convPins, same) {
		t.Error("SessionOrAliasPinned missed pinned alias")
	}
	if SessionPinned("box", "agy-5", fleetPins, convPins, same) {
		t.Error("SessionPinned(box, agy-5) = true, want false")
	}
	if SessionPinned("other", "agy-1", fleetPins, convPins, same) {
		t.Error("SessionPinned(other, agy-1) = true, want false")
	}
}

func TestAliasWideProtectionHelpers(t *testing.T) {
	now := time.Now()
	s := proto.Session{SessionID: "desktop-agy-1", MachineID: "box"}
	s.SetAliases([]string{"agy-pane-old"})

	// TaskProtection helpers: HasActiveOrUnknownTask and BlocksIdle.
	if (TaskProtection{}).HasActiveOrUnknownTask() || (TaskProtection{}).BlocksIdle() {
		t.Fatal("empty TaskProtection must not block")
	}
	noOpen := EvaluateTodoGateProtection(nil, false)
	if noOpen.HasActiveOrUnknownTask() || noOpen.BlocksIdle() {
		t.Fatalf("EvaluateTodoGateProtection(nil, false) must not block: active=%v blocksIdle=%v", noOpen.HasActiveOrUnknownTask(), noOpen.BlocksIdle())
	}
	openOnly := NewTaskProtection(true, now, false)
	if !openOnly.HasActiveOrUnknownTask() || openOnly.BlocksIdle() {
		t.Fatalf("openOnly: active=%v blocksIdle=%v", openOnly.HasActiveOrUnknownTask(), openOnly.BlocksIdle())
	}
	userCheck := NewTaskProtection(false, now, true)
	if !userCheck.HasActiveOrUnknownTask() || !userCheck.BlocksIdle() {
		t.Fatalf("userCheck: active=%v blocksIdle=%v", userCheck.HasActiveOrUnknownTask(), userCheck.BlocksIdle())
	}
	unknown := EvaluateTodoGateProtection(nil, true)
	if !unknown.HasActiveOrUnknownTask() || !unknown.BlocksIdle() {
		t.Fatalf("unknown: active=%v blocksIdle=%v", unknown.HasActiveOrUnknownTask(), unknown.BlocksIdle())
	}

	// HeldForSession aggregates across primary ID and aliases.
	held := map[string][]proto.UndeliveredMessage{
		"agy-pane-old": {{ID: "m1", State: proto.UndeliveredWaiting}, {ID: "m2", State: proto.UndeliveredWaiting}},
	}
	if got := HeldForSession(held, s); len(got) != 2 {
		t.Fatalf("HeldForSession = %d, want 2", len(got))
	}

	// LatestSeenRunning picks the latest running timestamp across primary ID and aliases.
	t0 := now.Add(-20 * time.Minute)
	t1 := now.Add(-10 * time.Minute)
	t2 := now.Add(-2 * time.Minute)
	if got := LatestSeenRunning(t0, s, func(sid string) time.Time {
		if sid == "desktop-agy-1" {
			return t1
		}
		if sid == "agy-pane-old" {
			return t2
		}
		return time.Time{}
	}); !got.Equal(t2) {
		t.Fatalf("LatestSeenRunning = %v, want %v", got, t2)
	}

	// IsPaneNotFoundError detects pane_not_found errors cleanly.
	if !IsPaneNotFoundError("pane_not_found", "gone") || !IsPaneNotFoundError("", "pane_not_found: w1:p1") {
		t.Fatal("IsPaneNotFoundError failed on pane-not-found error")
	}
	if IsPaneNotFoundError("not_retirable", "session active") || IsPaneNotFoundError("", "other error") {
		t.Fatal("IsPaneNotFoundError false positive")
	}

	// BlockedAtTaskStartup vs Busy: a never-updated blocked startup pane is Busy AND BlockedAtTaskStartup.
	stuck := testSession(time.Time{})
	stuck.Status = proto.StatusBlocked
	if !Busy(stuck) || !BlockedAtTaskStartup(stuck) {
		t.Fatalf("stuck startup pane: Busy=%v BlockedAtTaskStartup=%v, want both true", Busy(stuck), BlockedAtTaskStartup(stuck))
	}

	// RetireGuardedParams always sets runtime_only=true and close_terminal=false so node never closes a terminal.
	params := RetireGuardedParams(s, proto.StopIdle)
	if params["runtime_only"] != true || params["close_terminal"] != false || params["stop_cause"] != proto.StopIdle {
		t.Fatalf("RetireGuardedParams = %+v, want runtime_only=true close_terminal=false stop_cause=idle", params)
	}

	// MaxTime returns the later of two timestamps.
	if got := MaxTime(t1, t2); !got.Equal(t2) {
		t.Fatalf("MaxTime(t1, t2) = %v, want %v", got, t2)
	}
	if got := MaxTime(t2, t1); !got.Equal(t2) {
		t.Fatalf("MaxTime(t2, t1) = %v, want %v", got, t2)
	}
}

func TestCollectForceConfirmationsAndDesktopCheckR7(t *testing.T) {
	deskRow := proto.Session{SessionID: "desktop-agy-11111111-2222-4333-8444-555555555555", Agent: "antigravity-desktop"}
	if !IsAntigravityDesktop(deskRow, proto.Session{}, deskRow.SessionID) {
		t.Fatal("IsAntigravityDesktop returned false for Desktop row")
	}
	if IsAntigravityDesktop(proto.Session{Agent: "claude"}, proto.Session{Agent: "claude"}, "claude-1") {
		t.Fatal("IsAntigravityDesktop returned true for Claude session")
	}

	pending := []proto.Interaction{
		{ID: "ix-1", MachineID: "m1", SessionID: deskRow.SessionID, Kind: proto.IxPermission},
		{ID: "ix-other", MachineID: "m1", SessionID: "other", Kind: proto.IxQuestion},
		{ID: "ix-2", MachineID: "m1", SessionID: deskRow.SessionID, Kind: proto.IxPlan},
	}
	ids, hasQ := CollectForceConfirmations(pending, "m1", deskRow.SessionID)
	if hasQ || len(ids) != 2 || ids[0] != "ix-1" || ids[1] != "ix-2" {
		t.Fatalf("CollectForceConfirmations = (%v, %v), want ([ix-1 ix-2], false)", ids, hasQ)
	}
	captured := CapturedIDSet(ids)
	if !captured["ix-1"] || !captured["ix-2"] || captured["ix-new"] {
		t.Fatalf("CapturedIDSet = %+v", captured)
	}

	pendingWithQ := append(pending, proto.Interaction{ID: "ix-q", MachineID: "m1", SessionID: deskRow.SessionID, Kind: proto.IxQuestion})
	if ids, hasQ := CollectForceConfirmations(pendingWithQ, "m1", deskRow.SessionID); !hasQ || len(ids) != 0 {
		t.Fatalf("CollectForceConfirmations(with question) = (%v, %v), want (nil, true)", ids, hasQ)
	}
	if ids, hasQ := CollectForceConfirmations(nil, "m1", deskRow.SessionID); hasQ || len(ids) != 0 {
		t.Fatalf("CollectForceConfirmations(empty) = (%v, %v), want (nil, false)", ids, hasQ)
	}
}

func TestAnySessionLiveAndHelpersR10(t *testing.T) {
	livePane := proto.Session{SessionID: "pane-1", PaneID: "w1:p1", Status: proto.StatusIdle}
	livePane.SetAliases([]string{"alias-1"})
	offlineRow := proto.Session{SessionID: "offline-1", Status: proto.StatusOffline}
	closeableRT := proto.Session{
		SessionID: "desktop-agy-1", SourceKind: proto.SourceRuntime, Status: proto.StatusDone,
		Capabilities: &proto.SessionCapabilities{Close: proto.Bool(true), ReversibleClose: true},
	}
	nonCloseableRT := proto.Session{
		SessionID: "agy-resumed-1", SourceKind: proto.SourceRuntime, Status: proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{Read: true},
	}
	rows := []proto.Session{livePane, offlineRow, closeableRT, nonCloseableRT}
	byID := map[string]proto.Session{"pane-1": livePane, "offline-1": offlineRow, "desktop-agy-1": closeableRT, "agy-resumed-1": nonCloseableRT}

	aliasTarget := proto.Session{SessionID: "alias-1"}
	rtTarget := proto.Session{SessionID: "desktop-agy-1"}
	nonCloseTarget := proto.Session{SessionID: "agy-resumed-1"}
	offTarget := proto.Session{SessionID: "offline-1"}
	if !AnySessionLive(rows, aliasTarget) {
		t.Fatal("AnySessionLive missed live pane by alias")
	}
	if !AnySessionLive(rows, rtTarget) || !AnySessionLive(rows, nonCloseTarget) {
		t.Fatal("AnySessionLive missed live runtime session")
	}
	if AnySessionLive(rows, offTarget) {
		t.Fatal("AnySessionLive treated offline session as live")
	}
	if !AnySessionLiveMap(byID, aliasTarget) || !AnySessionLiveMap(byID, rtTarget) || !AnySessionLiveMap(byID, nonCloseTarget) {
		t.Fatal("AnySessionLiveMap missed live pane alias or runtime session")
	}
	if AnySessionLiveMap(byID, offTarget) {
		t.Fatal("AnySessionLiveMap treated offline session as live")
	}

	if cause, ex := RetireCauseAndExclude("idle"); cause != proto.StopIdle || ex != "" {
		t.Fatalf("RetireCauseAndExclude(idle) = (%q, %q)", cause, ex)
	}
	if cause, ex := RetireCauseAndExclude("task todo_1"); cause != proto.StopTaskCompleted || ex != "" {
		t.Fatalf("RetireCauseAndExclude(task) = (%q, %q)", cause, ex)
	}
	if cause, ex := RetireCauseAndExclude("spawned todo_2"); cause != proto.StopTaskCompleted || ex != "todo_2" {
		t.Fatalf("RetireCauseAndExclude(spawned) = (%q, %q)", cause, ex)
	}
	if p := StopIfIdleParams("s1", proto.StopIdle, true); p["session_id"] != "s1" || p["retire"] != true || p["stop_cause"] != proto.StopIdle || p["close_terminal"] != true {
		t.Fatalf("StopIfIdleParams = %+v", p)
	}

	now := time.Now()
	done := now.Add(-time.Hour)
	outDone, outRun, outStopped, outResumed := StepDoneSeen(time.Time{}, time.Time{}, false, false, done, closeableRT, now, false)
	if !outDone.Equal(done) || !outRun.Equal(now) || outStopped || outResumed {
		t.Fatalf("StepDoneSeen(first running) = (%v, %v, %v, %v)", outDone, outRun, outStopped, outResumed)
	}
	_, outRun, outStopped, outResumed = StepDoneSeen(outDone, outRun, outStopped, outResumed, done, offlineRow, now.Add(time.Minute), false)
	if !outRun.IsZero() || !outStopped || outResumed {
		t.Fatalf("StepDoneSeen(stopped) = (%v, %v, %v)", outRun, outStopped, outResumed)
	}
	_, outRun, outStopped, outResumed = StepDoneSeen(outDone, outRun, outStopped, outResumed, done, closeableRT, now.Add(2*time.Minute), false)
	if !outRun.Equal(now.Add(2*time.Minute)) || !outStopped || !outResumed {
		t.Fatalf("StepDoneSeen(resumed) = (%v, %v, %v)", outRun, outStopped, outResumed)
	}

	caps := RetiredCapabilities(&proto.SessionCapabilities{Read: true, Send: true, Terminal: true, Close: proto.Bool(true), ReversibleClose: true}, proto.StopIdle, true)
	if !caps.Read || !caps.Terminal || caps.Send || caps.ReversibleClose || caps.Close != nil || caps.StopCause != proto.StopIdle {
		t.Fatalf("RetiredCapabilities = %+v", caps)
	}

	// ExpectedArchiveGen context round-trip.
	if _, ok := ExpectedArchiveGen(t.Context()); ok {
		t.Fatal("bare context unexpectedly carried ExpectedArchiveGen")
	}
	gen := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	if got, ok := ExpectedArchiveGen(WithExpectedArchiveGen(t.Context(), gen)); !ok || !got.Equal(gen) {
		t.Fatalf("ExpectedArchiveGen = (%v, %v), want (%v, true)", got, ok, gen)
	}

	// ArchiveWriteVetoed classifies generation changes and owner-activity cancels without swallowing transient errors or deadlines.
	storeErr := errors.New("db busy")
	if ArchiveWriteVetoed(nil, nil, nil, time.Time{}) {
		t.Fatal("nil error must not be classified as vetoed")
	}
	if ArchiveWriteVetoed(storeErr, nil, nil, time.Time{}) {
		t.Fatal("transient storage error must not be classified as vetoed")
	}
	if ArchiveWriteVetoed(storeErr, nil, context.DeadlineExceeded, time.Time{}) {
		t.Fatal("deadline expiration must not be classified as vetoed")
	}
	if ArchiveWriteVetoed(storeErr, context.Canceled, context.Canceled, time.Time{}) {
		t.Fatal("outer parent cancellation must not be classified as vetoed")
	}
	if ArchiveWriteVetoed(ErrArchiveGenerationChanged, nil, nil, gen) {
		t.Fatal("post-commit error with non-zero changedAt must not be classified as vetoed")
	}
	if !ArchiveWriteVetoed(ErrArchiveGenerationChanged, nil, nil, time.Time{}) {
		t.Fatal("zero-gen ErrArchiveGenerationChanged must be classified as vetoed")
	}
	if !ArchiveWriteVetoed(storeErr, nil, context.Canceled, time.Time{}) {
		t.Fatal("zero-gen owner-activity watch cancellation must be classified as vetoed")
	}

	// SortArchivedSessions sorts newest-first with deterministic key tie-breaking.
	t1 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	rowsSort := []proto.Session{
		{MachineID: "m2", SessionID: "s2", UpdatedAt: t1},
		{MachineID: "m1", SessionID: "s2", UpdatedAt: t2},
		{MachineID: "m1", SessionID: "s1", UpdatedAt: t2},
	}
	SortArchivedSessions(rowsSort, func(m, s string) string { return m + "/" + s })
	if rowsSort[0].SessionID != "s1" || rowsSort[1].SessionID != "s2" || rowsSort[1].MachineID != "m1" || rowsSort[2].MachineID != "m2" {
		t.Fatalf("SortArchivedSessions order = %+v", rowsSort)
	}

	// RetirementToken / WithAutoArchiveGuard / WatchVetoed / RequiresRetirementToken (R14).
	if got := RetirementToken(t.Context()); got != "" {
		t.Fatalf("bare RetirementToken = %q, want empty", got)
	}
	guardedCtx := WithAutoArchiveGuard(t.Context(), gen, "  tok-r14  ")
	if got, ok := ExpectedArchiveGen(guardedCtx); !ok || !got.Equal(gen) {
		t.Fatalf("WithAutoArchiveGuard ExpectedArchiveGen = (%v, %v), want (%v, true)", got, ok, gen)
	}
	if got := RetirementToken(guardedCtx); got != "tok-r14" {
		t.Fatalf("WithAutoArchiveGuard RetirementToken = %q, want tok-r14", got)
	}
	if !WatchVetoed(nil, context.Canceled) || WatchVetoed(nil, context.DeadlineExceeded) || WatchVetoed(context.Canceled, context.Canceled) || WatchVetoed(nil, nil) {
		t.Fatal("WatchVetoed classification mismatch")
	}
	deskSess := proto.Session{
		SessionID:    "desktop-agy-14141414-1111-4111-8111-111111111111",
		Agent:        "antigravity-desktop",
		SourceKind:   proto.SourceRuntime,
		Capabilities: &proto.SessionCapabilities{Close: proto.Bool(true), ReversibleClose: true},
	}
	// Production passes archive snapshots whose Close/ReversibleClose capabilities have been stripped.
	strippedDesk := proto.Session{
		SessionID:    deskSess.SessionID,
		Agent:        deskSess.Agent,
		SourceKind:   proto.SourceRuntime,
		Status:       proto.StatusOffline,
		Capabilities: &proto.SessionCapabilities{Read: true, StopCause: proto.StopIdle},
	}
	for _, sample := range []proto.Session{deskSess, strippedDesk} {
		if !RequiresRetirementToken(sample, &proto.ArchiveSource{Kind: proto.ArchiveSourceTaskRetired}) {
			t.Fatalf("Desktop task_retired archive must require retirement token for %+v", sample)
		}
		if !RequiresRetirementToken(sample, &proto.ArchiveSource{Kind: proto.ArchiveSourceAutoClosed}) {
			t.Fatalf("Desktop auto_closed archive must require retirement token for %+v", sample)
		}
		if RequiresRetirementToken(sample, &proto.ArchiveSource{Kind: proto.ArchiveSourceUser}) {
			t.Fatalf("user-initiated Desktop archive must not require retirement token for %+v", sample)
		}
	}
	nonDesk := deskSess
	nonDesk.SessionID = "agy-14141414-1111-4111-8111-111111111111"
	nonDesk.Agent = "agy"
	if RequiresRetirementToken(nonDesk, &proto.ArchiveSource{Kind: proto.ArchiveSourceTaskRetired}) {
		t.Fatal("non-Desktop session must not require Desktop retirement token")
	}
}

func TestStopCannotRejectByHandingBackAScreen(t *testing.T) {
	screen := proto.Interaction{MachineID: "box", SessionID: "thread", Kind: proto.IxScreen, ID: "screen"}
	permission := proto.Interaction{MachineID: "box", SessionID: "thread", Kind: proto.IxPermission, ID: "permission"}
	same := func(m string) bool { return m == "box" }
	reject := func(id string, r proto.Resolution) error {
		if id != permission.ID || r.Allow == nil || *r.Allow {
			t.Errorf("unexpected resolution of %q: %+v", id, r)
		}
		return nil
	}
	fail := func(id string, err error) { t.Fatalf("resolve %q: %v", id, err) }
	if CancelPendingConfirmations([]proto.Interaction{screen}, same, "thread", reject, fail) {
		t.Fatal("a local dismissal would mask a refused interrupt")
	}
	if !CancelPendingConfirmations([]proto.Interaction{screen, permission}, same, "thread", reject, fail) {
		t.Fatal("a real rejection should still count")
	}
	var dismissed bool
	CancelCapturedConfirmations([]proto.Interaction{screen}, "box", "thread", []string{screen.ID}, func(id string, r proto.Resolution) error {
		dismissed = id == screen.ID && r.Dismiss
		return nil
	}, fail)
	if !dismissed {
		t.Fatal("a confirmed close must still clear the captured dialog")
	}
}

func TestInterruptNeedsCurrentTerminalEvidence(t *testing.T) {
	target := proto.Session{Agent: "codex", PaneID: "w1:p1", Status: proto.StatusBlocked}
	for _, row := range []proto.Session{
		target,
		{Agent: "codex", SourceKind: "codex_history", Status: proto.StatusOffline},
		{Agent: "codex", SourceKind: "codex_app_server", PaneID: target.PaneID, Status: proto.StatusIdle},
		{Agent: "codex", PaneID: target.PaneID, Status: proto.StatusUnknown},
		{Agent: "codex", PaneID: target.PaneID, Status: proto.StatusIdle},
		{Agent: "codex", PaneID: target.PaneID, Status: proto.StatusOffline},
		{Agent: "codex", PaneID: "w2:p1", Status: proto.StatusDone},
	} {
		if InterruptConfirmed(target, row) {
			t.Fatalf("unconfirmed stop: %s %s", row.SourceKind, row.Status)
		}
	}
	target.Rev = 5
	after := target
	after.Status, after.Rev = proto.StatusInterrupted, 4
	if InterruptConfirmed(target, after) {
		t.Fatal("an older interruption confirmed the current stop")
	}
	after = target
	after.Status = proto.StatusIdle
	target.Status = proto.StatusUnknown
	if InterruptConfirmed(target, after) {
		t.Fatal("a transient idle row cannot settle an unknown turn")
	}
	after.Rev++
	if !InterruptConfirmed(target, after) {
		t.Fatal("the original terminal confirmed idle")
	}
}

func TestInterruptCannotSettleOnHistoryInsteadOfTheServer(t *testing.T) {
	target := proto.Session{Agent: "codex", SourceKind: "codex_app_server", SourceInstanceID: "server", Status: proto.StatusWorking}
	current := target
	current.Status = proto.StatusIdle
	if !InterruptConfirmed(target, current) {
		t.Fatal("the original server confirmed idle")
	}
	current.SourceInstanceID = "other"
	if InterruptConfirmed(target, current) {
		t.Fatal("a different server confirmed the stop")
	}
	current.SourceInstanceID = target.SourceInstanceID
	current.SourceKind, current.Status = "codex_history", proto.StatusOffline
	if InterruptConfirmed(target, current) {
		t.Fatal("a history fallback confirmed the stop")
	}
}
