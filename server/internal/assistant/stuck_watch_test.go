//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue/integration"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// autoRetryTask plans one supervised task whose start fails with startErr until fail starts have been tried, and
// waits for its start to settle: linked to an Agent, or failed for good.
func autoRetryTask(t *testing.T, s *Service, f *fakeHub, startErr error, fail int) Todo {
	t.Helper()
	s.startAutoRetry = []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond}
	s.taskRetry = time.Millisecond
	f.mu.Lock()
	f.failStart = startErr
	f.onStart = func(f *fakeHub, _ map[string]any) {
		if len(f.starts) > fail {
			f.failStart = nil // the passing failure is over
		}
	}
	f.mu.Unlock()
	t.Cleanup(func() {
		f.mu.Lock()
		f.failStart, f.onStart = nil, nil
		f.mu.Unlock()
	})
	known := map[string]bool{}
	for _, todo := range s.todosOf(context.Background(), "conv1") {
		known[todo.ID] = true
	}
	raw, err := json.Marshal(briefTask(map[string]any{"title": "build the sample report"}))
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, supervisionEditError(s.toolTaskPlan(context.Background(), "conv1", raw)))
	var found Todo
	waitFor(t, "the task's start to settle", func() bool {
		if s.taskStarting.Load() != 0 {
			return false
		}
		for _, todo := range s.todosOf(context.Background(), "conv1") {
			if known[todo.ID] {
				continue
			}
			if len(todo.Agents) == 1 {
				found = todo
				return true
			}
			if todo.StartError != "" && todo.DoneAt != nil {
				if p, i, err := s.currentPlanAssignment(context.Background(), todo); err == nil && p.Tasks[i].Error != "" {
					found = todo
					return true
				}
			}
		}
		return false
	})
	return found
}

func stuckSignals(list []superviseSignal, kind string) []superviseSignal {
	var out []superviseSignal
	for _, g := range list {
		if g.Kind == kind {
			out = append(out, g)
		}
	}
	return out
}

func TestAutoRetryableStartSortsPassingFromDefinite(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{context.DeadlineExceeded, true},
		{errors.New("session.start: context deadline exceeded"), true},
		{rpc.ErrClosed, true},
		{machineOffline("box"), true},
		{errors.New("upstream answered status 503: service unavailable"), true},
		{errors.New("gateway: HTTP 404 page not found"), true},
		{errors.New("node busy: too many concurrent starts, try again"), true},
		{errors.New("read tcp: connection reset by peer"), true},
		{errors.New("session.start: directory /code/none does not exist"), false},
		{errors.New("open /code/app: permission denied"), false},
		{errors.New("invalid launcher sample-launcher"), false},
		{errors.New("unknown launcher sample-launcher"), false},
		{errors.New("Failed to authenticate"), false},
		{errors.New("synthetic start failure"), false},
		{&rpc.Error{Code: "bad_request", Message: "session.start: missing cwd"}, false},
		{taskworkspace.Failure("operation_unknown", "start", "op1", "", "/ws"), false},
		{taskworkspace.FailureReason("operation_unknown", "start", "op1", "", "/ws", errors.New(proto.CodeAgentStartStalled+": Codex exited\nCould not stop pane: context deadline exceeded")), false},
		{taskworkspace.FailureReason("operation_unknown", "start", "op1", "", "/ws", errors.New("Codex exited during startup")), false},
		{taskworkspace.FailureReason("operation_unknown", "start", "op1", "", "/ws", errors.New("context deadline exceeded")), true},
		{taskworkspace.Failure("engine_start_failed", "start", "op1", "", "/ws"), false},
		{nil, false},
	} {
		if got := autoRetryableStart(tc.err); got != tc.want {
			t.Errorf("autoRetryableStart(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// A start that fails for a passing reason is retried by the hub after a wait, with no conversation involved; the
// second try starts it, the task never reads failed, nobody is woken, and its history keeps the retry and its reason.
func TestPassingStartFailureRetriesUntilItStarts(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	todo := autoRetryTask(t, s, f, errors.New("upstream answered status 503: service unavailable"), 1)
	failSupervisionIf(t, len(todo.Agents) != 1 || todo.StartError != "" || todo.DoneAt != nil, "todo = %+v, want started on the automatic retry", todo)
	requireSupervisionEqual(t, startCount(f), 2, "starts = %d, want the first and one automatic retry")
	r := s.startAutoRetriesOf(context.Background(), todo.ID)
	failSupervisionIf(t, r == nil || r.Count != 1 || len(r.Reasons) != 1 || !strings.Contains(r.Reasons[0], "503"), "recorded retries = %+v", r)
	p, i, err := s.currentPlanAssignment(context.Background(), todo)
	if err != nil || !strings.Contains(p.Tasks[i].Why, "503") {
		t.Fatalf("plan task why = %q (%v), want the automatic retry noted", p.Tasks[i].Why, err)
	}
	if got := s.stuckWatch(context.Background(), time.Now(), nil); len(got) != 0 {
		t.Fatalf("a started task woke someone: %+v", got)
	}
}

// Passing failures that outlast every automatic retry fail the task, which then wakes its own supervisor (not only
// the main conversation's snapshot), saying how many retries ran and why.
func TestPassingStartFailureExhaustsRetriesThenWakesTheSupervisor(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	todo := autoRetryTask(t, s, f, errors.New("session.start: context deadline exceeded"), 99)
	failSupervisionIf(t, todo.StartError == "" || todo.DoneAt == nil, "todo = %+v, want a failed start", todo)
	if n := startCount(f); n != 1+len(s.startAutoRetry) {
		t.Fatalf("starts = %d, want the first and %d automatic retries", n, len(s.startAutoRetry))
	}
	if r := s.startAutoRetriesOf(context.Background(), todo.ID); r == nil || r.Count != 3 {
		t.Fatalf("recorded retries = %+v", r)
	}
	// The failed event records its wake off the start's goroutine; the watch shares it once it is in the ledger
	// (noteFailedStartWake). Wait for it, or the watch can be first and take the one wake itself.
	var detail string
	waitFor(t, "the failed start's wake in the stuck ledger", func() bool {
		s.readStuckLedger(context.Background(), func(doc *stuckLedger) {
			if inc := doc.Incidents[todo.ID]; inc != nil {
				detail = inc.Detail
			}
		})
		return detail != ""
	})
	if woke := s.stuckWatch(context.Background(), time.Now(), nil); len(woke) != 0 {
		t.Fatalf("failure already notified, duplicate watch wake = %+v", woke)
	}
	failSupervisionIf(t, !strings.Contains(detail, "retried the start automatically 3 time(s)"), "missing retry history: %s", detail)
}

// A definite failure is not retried: its supervisor is woken at once, and when it does nothing with the task within
// stuckEscalateAfter, the main conversation is woken, once.
func TestDefiniteStartFailureWakesTheSupervisorThenEscalatesToMain(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	// The wake's digest waits until the supervisor is set and the escalation queued, as when this all runs at once: under
	// load it went first, to the main conversation, and left the escalation for a time 31 minutes ahead (#28071).
	s.supervise.digestMu.Lock()
	release := sync.OnceFunc(s.supervise.digestMu.Unlock)
	t.Cleanup(release) // a failure before the release must not leave the digest locked
	todo := autoRetryTask(t, s, f, errors.New("session.start: directory /code/none does not exist"), 99)
	requireSupervisionEqual(t, startCount(f), 1, "starts = %d, want no automatic retry of a definite failure")
	assignSupervisor(t, s, todo.ID, "conv_lead")
	ctx := context.Background()
	now := time.Now()
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool { doc.Incidents[todo.ID].Supervisor = "conv_lead"; return true })
	if woke := s.stuckWatch(ctx, now, nil); len(woke) != 0 {
		t.Fatalf("failed event already woke the supervisor: %+v", woke)
	}
	if got := s.stuckWatch(ctx, now.Add(time.Minute), nil); len(got) != 0 {
		t.Fatalf("the same stretch woke again: %+v", got)
	}
	if got := s.stuckWatch(ctx, now.Add(stuckEscalateAfter-time.Minute), nil); len(got) != 0 {
		t.Fatalf("escalated before the supervisor's time: %+v", got)
	}
	up := s.stuckWatch(ctx, now.Add(stuckEscalateAfter+time.Minute), nil)
	failSupervisionIf(t, len(up) != 1 || up[0].Kind != sigStuckEscalated || up[0].To != "conv1" || up[0].Recipient != "conv_lead", "escalation = %+v", up)
	requireSupervisionEqual(t, s.digestTo(ctx, s.settings(ctx), up[0]), "conv1", "the escalation goes to %q, want the main conversation")
	if got := s.stuckWatch(ctx, now.Add(stuckEscalateAfter+10*time.Minute), nil); len(got) != 0 {
		t.Fatalf("escalated twice: %+v", got)
	}
	release()
	waitFor(t, "the escalation in the main conversation", func() bool {
		for _, n := range f.notices() {
			if strings.Contains(n, todo.ID) && strings.Contains(n, "升级给主对话") { // i18n-ignore: the supervision prompt's words
				return true
			}
		}
		return false
	})
}

func TestStuckEscalationUsesOriginalWakeReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, blocker, wording string
		phase                  supervisequeue.WakePhase
	}{
		{"hub queue", "still running a turn", "has yet to receive", supervisequeue.WakeQueued()},
		{"legacy node queue", "receiving conversation’s queue", "has yet to receive", supervisequeue.WakeQueued()},
		{"delivered", "waiting for the supervisor to act", "received the reminder", supervisequeue.WakeDelivered()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietServiceOn(t, &memStore{})
			stopSupervisionTimers(s)
			ctx := t.Context()
			f.setLocale("en")
			main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			lead := proto.Session{SessionID: "conv_lead", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			f.mu.Lock()
			f.known[lead.SessionID] = true
			if tc.name == "legacy node queue" {
				f.omitSentItems = true
				f.assistantAnswer = func(map[string]any) map[string]any { return map[string]any{"queued": true} }
			}
			f.mu.Unlock()
			if tc.name == "hub queue" {
				lead.Status = proto.StatusWorking
			}
			f.setSessions("server", main, lead)
			todo, err := s.createTodo(ctx, "Overdue sample", "Review the sample", main.SessionID, "")
			requireSupervisionOK(t, err)
			requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, main.SessionID, []string{"Reviewed the sample"}, 0))
			assignSupervisor(t, s, todo.ID, lead.SessionID)
			wakeAt := time.Now().Add(-time.Minute)
			setTodoDue(t, s, todo.ID, wakeAt.Add(-time.Minute))
			if woke := s.stuckWatch(ctx, wakeAt, nil); len(woke) != 1 || woke[0].Kind != sigStuck {
				t.Fatalf("initial wake = %+v", woke)
			}
			s.sendDigest(ctx)
			at := wakeAt.Add(stuckEscalateAfter + time.Minute)
			up := s.stuckWatch(ctx, at, nil)
			failSupervisionIf(t, len(up) != 1 || up[0].Kind != sigStuckEscalated || up[0].To != main.SessionID, "escalation = %+v", up)
			wake := up[0].WakeDelivery
			failSupervisionIf(t, wake == nil || wake.Phase != tc.phase || wake.QueueAgeSeconds <= 0 || !strings.Contains(wake.Blocker, tc.blocker), "wake delivery = %+v", wake)
			entry, ok := s.digestEntry(ctx, up[0], "")
			failSupervisionIf(t, !ok || !strings.Contains(s.renderQueuedDigest(ctx, main.SessionID, []prompts.SuperviseEntry{entry}), tc.wording), "main conversation escalation = %+v", entry)
			if tc.name == "hub queue" {
				g, _ := pendingSuperviseSignal(s, todo.ID, sigStuck)
				lead.Status = proto.StatusIdle
				integration.CheckDeadlineRelay(t, func() time.Time {
					pending, ok := pendingSuperviseSignal(s, todo.ID, sigStuck)
					stored := storedSupervisePending(t, s)[g.id()]
					failSupervisionIf(t, !ok || !stored.NotBefore.Equal(pending.NotBefore), "pending deadline mismatch")
					return pending.NotBefore
				}, func() { s.releaseHolds([]proto.Session{lead}) }, func() {
					s.restoreDeferred([]superviseSignal{g}, time.Now(), time.Time{}, lead.SessionID)
				}, func() {
					simulateSupervisionRestart(t, s)
					s.restoreSupervisePending(ctx)
				}, func() bool {
					setSettings(t, s, func(v *Settings) { v.MainBackgroundHoldsTurn = new(true) })
					return s.deliverDigest(ctx, s.settings(ctx), main.SessionID, up, "", time.Now(), time.Time{}) && f.sentTo(main.SessionID) == 1
				})
			}
			if tc.name == "legacy node queue" {
				// The receiving conversation resumes manually and writes the input, with its original relay ID.
				texts := f.sentTexts(lead.SessionID)
				if len(texts) != 1 {
					t.Fatalf("send count = %d, want one", len(texts))
				}
				f.setItems(proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: texts[0], TS: time.Now()})
				advanceRelayLook(t, s, lead.SessionID, 0)
				drainRelayTest(t, s, lead)
				failSupervisionIf(t, s.queuedFor(lead.SessionID) != 0 || f.sentTo(lead.SessionID) != 1, "recovery did not confirm the original wake without resending")
			}
			s.stuck.mu.Lock()
			s.stuck.loaded = false // read the incident from storage on the next pass
			s.stuck.mu.Unlock()
			if again := s.stuckWatch(ctx, at.Add(time.Minute), nil); len(again) != 0 {
				t.Fatalf("repeat escalation after reload = %+v", again)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			failSupervisionIf(t, len(f.stopped) != 0, "escalation stopped a conversation: %v", f.stopped)
		})
	}
}

// A supervisor that acts on the woken task in time keeps the incident from escalating.
func TestStuckWakeHandledInTimeIsNotEscalated(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	todo := autoRetryTask(t, s, f, errors.New("session.start: directory /code/none does not exist"), 99)
	ctx := context.Background()
	now := time.Now()
	if got := s.stuckWatch(ctx, now, nil); len(got) != 0 {
		t.Fatalf("duplicate first pass = %+v", got)
	}
	acted := now.Add(10 * time.Minute)
	requireSupervisionOK(t, supervisionChangeError(s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.FollowedUpAt = &acted; return true })))
	if got := s.stuckWatch(ctx, now.Add(stuckEscalateAfter+time.Minute), nil); len(got) != 0 {
		t.Fatalf("a handled wake was escalated or repeated: %+v", got)
	}
	// Handling the failed attempt retires it even if no replacement has started yet.
	again := stuckSignals(s.stuckWatch(ctx, acted.Add(stuckAfter+time.Minute), nil), sigStuck)
	failSupervisionIf(t, len(again) != 0, "handled failure woke again: %+v", again)
}

func TestStuckOfOpenTasks(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	worker := TodoAgent{MachineID: "box", SessionID: "s1", LinkedAt: now.Add(-3 * time.Hour)}
	session := func(state string, moved time.Duration) proto.Session {
		return proto.Session{MachineID: "box", SessionID: "s1", State: state, UpdatedAt: now.Add(-moved)}
	}
	for _, tc := range []struct {
		name     string
		edit     func(*Todo)
		agents   []proto.Session
		starting bool
		progress time.Time
		want     string // "" not stuck
	}{
		{name: "never started for over an hour", want: stuckNotStarted},
		{name: "a start still queued or on its way", starting: true},
		{name: "handed out under an hour ago", edit: func(t *Todo) { t.CreatedAt = now.Add(-50 * time.Minute) }},
		{name: "its agent stopped long ago", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateIdle, 70*time.Minute)}, want: stuckStopped},
		{name: "its agent waits for a usage limit reset", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} }, agents: []proto.Session{limitTurn("s1", now.Add(time.Hour), false)}},
		{name: "its agent was closed", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} }, want: stuckStopped},
		{name: "working with no progress for over an hour", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateWorking, 65*time.Minute)}, want: stuckNoProgress},
		{name: "working and moved recently", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateWorking, 5*time.Minute)}},
		{name: "real progress seen recently", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateWorking, 65*time.Minute)}, progress: now.Add(-10 * time.Minute)},
		{name: "a report recently", edit: func(t *Todo) {
			t.Agents = []TodoAgent{worker}
			t.Supervision.Progress = &TaskProgress{Kind: "progress", At: now.Add(-5 * time.Minute)}
		}, agents: []proto.Session{session(proto.StateWorking, 65*time.Minute)}},
		{name: "waiting for an answer", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateNeedsYou, 3*time.Hour)}},
		{name: "parked until a time still to come", edit: func(t *Todo) {
			t.Supervision.State = reviewParked
			t.Supervision.Reviews = []TaskReview{{At: now.Add(-3 * time.Hour), Verdict: reviewParked, Until: now.Add(2 * time.Hour)}}
		}},
		{name: "parked and its time long gone", edit: func(t *Todo) {
			t.Supervision.State = reviewParked
			t.Supervision.Reviews = []TaskReview{{At: now.Add(-3 * time.Hour), Verdict: reviewParked, Until: now.Add(-2 * time.Hour)}}
		}, want: stuckNotStarted},
		{name: "parked, its time came only minutes ago", edit: func(t *Todo) {
			t.Supervision.State = reviewParked
			t.Supervision.Reviews = []TaskReview{{At: now.Add(-3 * time.Hour), Verdict: reviewParked, Until: now.Add(-5 * time.Minute)}}
		}},
		{name: "a decision with the owner", edit: func(t *Todo) { t.Supervision.State = reviewNeedsUser }},
		{name: "the owner's check", edit: func(t *Todo) { t.Supervision.State = reviewUserCheck }},
		{name: "waiting for review", edit: func(t *Todo) { t.Supervision.State = reviewPending }},
		{name: "its supervisor acted recently", edit: func(t *Todo) {
			at := now.Add(-20 * time.Minute)
			t.Supervision.FollowedUpAt = &at
		}},
		{name: "not supervised", edit: func(t *Todo) { t.Supervision = nil }},
		{name: "cancelled", edit: func(t *Todo) {
			at := now.Add(-2 * time.Hour)
			t.CancelledAt = &at
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			todo := stuckLedgerTask(now)
			if tc.edit != nil {
				tc.edit(&todo)
			}
			c, ok := stuckOf(todo, tc.agents, tc.starting, tc.progress, now)
			if got := map[bool]string{true: c.cause}[ok]; got != tc.want {
				t.Fatalf("stuck = %q (%+v), want %q", got, c, tc.want)
			}
		})
	}
}

// An open supervised task with no Agent progress for over an hour wakes its supervisor, then the main conversation 30 minutes later; parking it until a time still to come ends the stretch and wakes nobody.
func TestStuckWatchWakesForASilentOpenTaskThenEscalates(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	start := time.Now()
	plan := &TaskPlan{ID: "plan_silent", Conversation: "conv1", State: planStarted, CreatedAt: start, UpdatedAt: start}
	task := pendingRecoveryTask(t, s, plan.ID)
	plan.Tasks = []PlanTask{task}
	requireSupervisionOK(t, s.savePlan(ctx, plan))
	requireSupervisionOK(t, s.superviseTodo(ctx, task.TodoID, "conv1", []string{"the sample is done"}, 0))
	assignSupervisor(t, s, task.TodoID, "conv_lead")
	if got := s.stuckWatch(ctx, start.Add(30*time.Minute), nil); len(got) != 0 {
		t.Fatalf("woke before an hour without progress: %+v", got)
	}
	woke := s.stuckWatch(ctx, start.Add(stuckAfter+time.Minute), nil)
	failSupervisionIf(t, len(woke) != 1 || woke[0].Kind != sigStuck || !strings.Contains(woke[0].Detail, "no Agent has started"), "wake = %+v", woke)
	requireSupervisionEqual(t, s.digestTo(ctx, s.settings(ctx), woke[0]), "conv_lead", "the wake goes to %q, want its supervisor")
	up := s.stuckWatch(ctx, start.Add(stuckAfter+stuckEscalateAfter+2*time.Minute), nil)
	failSupervisionIf(t, len(up) != 1 || up[0].Kind != sigStuckEscalated || up[0].To != "conv1", "escalation = %+v", up)

	parked, err := s.createTodo(ctx, "sample parked task", "wait for the sample event", "conv1", "")
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, s.superviseTodo(ctx, parked.ID, "conv1", []string{"the event came"}, 0))
	late := start.Add(3 * time.Hour)
	if _, _, err := s.updateSupervision(ctx, parked.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: start, Verdict: reviewParked, Until: late.Add(time.Hour), WaitingOn: parkSomeoneElse, Parks: 1})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	for _, g := range s.stuckWatch(ctx, late, nil) {
		failSupervisionIf(t, g.Todo == parked.ID, "a task parked until a time still to come was told stuck: %+v", g)
	}
}

func TestFailedStartSharesOneInitialWakeWithWatch(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	todo := autoRetryTask(t, s, f, errors.New("session.start: directory /code/none does not exist"), 99)
	now := time.Now()
	if got := s.stuckWatch(t.Context(), now, nil); len(got) != 0 {
		t.Fatalf("failed event was followed by another wake: %+v", got)
	}
	var incident *stuckIncident
	s.readStuckLedger(t.Context(), func(doc *stuckLedger) { incident = doc.Incidents[todo.ID] })
	failSupervisionIf(t, incident == nil || incident.Cause != stuckFailed, "missing escalation backstop: %+v", incident)
	if got := s.stuckWatch(t.Context(), now.Add(stuckEscalateAfter+time.Minute), nil); len(got) != 1 || got[0].Kind != sigStuckEscalated {
		t.Fatalf("unhandled failure lost escalation: %+v", got)
	}
}

func TestQueuedStuckRechecksHandlingAndRestartBeforeWatch(t *testing.T) {
	for _, action := range []string{"followup", "retry", "continues", "new failure"} {
		t.Run(action, func(t *testing.T) {
			s, _, _ := failedStartReviewService(t, false)
			now := time.Now()
			todo, err := s.createTodo(t.Context(), "Repair a task", "", "conv1", "")
			requireSupervisionOK(t, err)
			assignSupervisor(t, s, todo.ID, "conv1")
			old := now.Add(-time.Hour)
			s.updateStuckLedger(t.Context(), func(doc *stuckLedger) bool {
				doc.Incidents = map[string]*stuckIncident{todo.ID: {Key: "old", Cause: stuckFailed, WokeAt: old}}
				return true
			})
			s.todos.mu.Lock()
			task := s.todos.todos[todo.ID]
			task.DoneAt, task.StartError = &old, "launch failed"
			switch action {
			case "followup":
				task.Supervision.FollowedUpAt = &now
			case "retry":
				task.DoneAt, task.StartError, task.ReopenedAt = nil, "", &now
			case "continues":
				task.DoneAt, task.StartError = nil, ""
				task.Agents = []TodoAgent{{MachineID: "box", SessionID: "replacement", LinkedAt: now}}
			case "new failure":
				task.DoneAt = &now
			}
			s.todos.mu.Unlock()
			for _, kind := range []string{sigStuck, sigStuckEscalated} {
				key := "old"
				if kind == sigStuckEscalated {
					key = "escalated@old"
				}
				failSupervisionIf(t, s.stuckSignalHolds(t.Context(), superviseSignal{Todo: todo.ID, Kind: kind, Key: key}), "%s survived %s before watch reconciliation", kind, action)
			}
		})
	}
}

func TestUserCheckSuppressesQueuedAndFreshStuck(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	holdDigest(s)
	now := time.Now().UTC()
	for _, cause := range []string{stuckOverdue, stuckStopped} {
		t.Run(cause, func(t *testing.T) {
			s.updateStuckLedger(t.Context(), func(doc *stuckLedger) bool {
				doc.Incidents = map[string]*stuckIncident{todo.ID: {Key: cause, Cause: cause, WokeAt: now}}
				return true
			})
			setState := func(state string) {
				t.Helper()
				if _, _, err := s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool {
					v.State = state
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			signals := []superviseSignal{
				{Todo: todo.ID, Kind: sigStuck, Key: cause},
				{Todo: todo.ID, Kind: sigStuckEscalated, Key: "escalated@" + cause},
			}
			setState(reviewRework)
			failSupervisionIf(t, !s.stuckSignalHolds(t.Context(), signals[0]), "fixture must have a live stuck incident")
			setState(reviewUserCheck)
			for _, g := range signals {
				if _, ok, _ := s.digestEntryRecheck(t.Context(), g, "", true); ok {
					t.Fatalf("%s survived user verification", g.Kind)
				}
			}
			if got := s.stuckWatch(t.Context(), now.Add(2*time.Hour), nil); len(got) != 0 {
				t.Fatalf("watch emitted during owner verification: %+v", got)
			}
		})
	}
}

func TestFailedStartRetryDiscardsQueuedFailureAndStuck(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	todo := autoRetryTask(t, s, f, errors.New("session.start: directory /code/none does not exist"), 99)
	var key string
	s.readStuckLedger(t.Context(), func(doc *stuckLedger) { key = doc.Incidents[todo.ID].Key })
	failedAt := time.Now()
	failure := superviseSignal{Todo: todo.ID, Kind: sigFailed, At: failedAt, Generation: failedAt}
	if _, ok := s.digestEntry(t.Context(), failure, ""); !ok {
		t.Fatal("current failure was hidden")
	}
	f.mu.Lock()
	f.failStart = nil
	f.onStart = nil
	f.mu.Unlock()
	requireSupervisionOK(t, supervisionEditError(s.retryTask(t.Context(), todo.ID)))
	waitFor(t, "replacement agent", func() bool { return len(todoNow(s, todo.ID).Agents) > 0 })
	if _, ok := s.digestEntry(t.Context(), failure, ""); ok {
		t.Fatal("old failure survived retry")
	}
	failSupervisionIf(t, s.stuckSignalHolds(t.Context(), superviseSignal{Todo: todo.ID, Kind: sigStuck, Key: key}), "old stuck survived retry")
}

func r3Deadline(t *testing.T, mode string) (*Service, Todo, time.Time) {
	s, f, todo := plannedTask(t, nil)
	t0 := time.Now().UTC()
	at, old := t0.Add(70*time.Minute), t0.Add(-time.Hour).Truncate(time.Minute)
	longTurn(s, f, "working", "")
	setTodoDue(t, s, todo.ID, old)
	p, i, err := s.currentPlanAssignmentIn(t.Context(), todoNow(s, todo.ID), nil)
	mustDo(t, err)
	failSupervisionIf(t, p == nil || i < 0, "no current plan task")
	mustDo(t, s.patchPlanTask(t.Context(), p.ID, i, func(pt *PlanTask) { pt.Due, pt.DueSource = old.Format(time.RFC3339), dueAuto }))
	if mode == "reassign" {
		waitFor(t, "initial start to settle", func() bool { return !s.tasks.starts.TaskStartOnWay(todo.ID) })
		f.setSessions("box", proto.Session{SessionID: longAgent, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusOffline})
		_, err := s.toolTaskPlan(t.Context(), "conv1", continuesArgs(todo.ID))
		mustDo(t, err)
		fresh := roundAgentOn(t, s, todo.ID, longAgent)
		f.setSessions("box", proto.Session{SessionID: fresh, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: t0})
		s.taskWorking(t.Context(), "box", fresh, startRow{})
		waitFor(t, "replacement start to settle", func() bool { return !s.tasks.starts.TaskStartOnWay(todo.ID) })
	} else {
		s.todos.mu.Lock()
		for k := range s.todos.todos[todo.ID].Agents {
			s.todos.todos[todo.ID].Agents[k].LinkedAt = t0.Add(-8 * time.Hour)
		}
		s.todos.mu.Unlock()
		if mode == "resume" {
			_, _, _ = s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool { v.ResumedAt = &t0; return true })
		}
	}
	_, _, err = s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool {
		until := at.Add(30 * time.Minute)
		v.QuietSince, v.QuietUntil = &t0, &until
		return true
	})
	mustDo(t, err)
	return s, todo, at
}
func r3Check(t *testing.T, mode string) {
	s, todo, at := r3Deadline(t, mode)
	if mode == "resume" {
		g := superviseSignal{Todo: todo.ID, Kind: sigStuck, Key: "overdue@previous"}
		s.updateStuckLedger(t.Context(), func(doc *stuckLedger) bool {
			doc.Incidents = supervisequeue.Incidents{todo.ID: {Key: g.Key, Cause: stuckOverdue, WokeAt: time.Now().Add(-time.Minute)}}
			return true
		})
		failSupervisionIf(t, s.stuckSignalHolds(t.Context(), g), "resumed auto deadline retained a stale wake")
	}
	for _, g := range s.stuckWatch(t.Context(), at, nil) {
		if g.Todo == todo.ID && (strings.HasPrefix(g.Key, stuckOverdue+"@") || strings.HasPrefix(g.Key, stuckNoProgress+"@")) {
			t.Fatal(mode + " reset missing")
		}
	}
}
func TestStuckWatchReassignViaTaskPlanRestartsHubDeadline(t *testing.T) { r3Check(t, "reassign") }
func TestStuckWatchResumeRestartsHubDeadline(t *testing.T)              { r3Check(t, "resume") }
func TestQuietWindowWiringChain(t *testing.T) {
	s, f := newQuietService(t)
	now := time.Now().UTC()
	c := proto.Session{SessionID: "qchain01", MachineID: "box", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: now}
	f.setSessions("box", c)
	_, err := runJSON(t, s, "conv1", "agent_supervise", map[string]any{"machine": "box", "session_id": "qchain01", "expect_minutes": 30})
	mustDo(t, err)
	id := onlyTodo(s).ID
	raw, _ := json.Marshal(map[string]any{"kind": "progress", "text": "build", "quiet_until": now.Add(90 * time.Minute).Format(time.RFC3339)})
	_, err = s.reportToSupervisor(t.Context(), "box", "qchain01", raw, now)
	mustDo(t, err)
	q := todoNow(s, id)
	failSupervisionIf(t, q.Supervision.QuietUntil == nil || q.Supervision.QuietSince == nil, "M5")
	c.UpdatedAt = now.Add(-3 * time.Hour)
	for _, g := range watchSignals(q, []proto.Session{c}, now) {
		failSupervisionIf(t, g.Kind == sigStalled, "M3 %+v", g)
	}
	u, si := now.Add(90*time.Minute), now.Add(-30*time.Minute)
	qt := Todo{ID: "tq", Supervision: &Supervision{ExpectMinutes: 30, QuietUntil: &u, QuietSince: &si}}
	for _, off := range []int{-60, -12, -9, -6, -3, 0} {
		at := now.Add(time.Duration(off) * time.Minute)
		if _, told := s.noProgressSignal(qt, spinning(at, 0), at); told {
			t.Fatal("M4")
		}
	}
	s.startSupervisionRound(t.Context(), id)
	if z := todoNow(s, id).Supervision; z.QuietUntil != nil || z.QuietSince != nil {
		t.Fatal("M6")
	}
	_, _, err = s.updateSupervision(t.Context(), id, func(v *Supervision) bool {
		su, uu := now.Add(-10*time.Minute), now.Add(time.Hour)
		v.State, v.Round, v.QuietSince, v.QuietUntil = reviewPending, 1, &su, &uu
		return true
	})
	mustDo(t, err)
	s.supervisedWorking(t.Context(), todoNow(s, id))
	if z := todoNow(s, id).Supervision; z.QuietUntil != nil || z.QuietSince != nil {
		t.Fatal("M7")
	}
}
