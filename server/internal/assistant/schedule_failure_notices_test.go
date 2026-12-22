//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/i18n"
)

func failureNoticeTask() schedule.Task {
	return schedule.Task{ID: "p", Title: "Patrol", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, MachineID: "server"}
}

func failureNoticeRun(at time.Time, text string) schedule.ScheduleRun {
	return schedule.ScheduleRun{ID: "run_" + randomHex(6), RefID: "p", Title: "Patrol", Status: schedule.RunFailed, Error: text, At: at, Of: at}
}

func successNoticeRun(at time.Time) schedule.ScheduleRun {
	return schedule.ScheduleRun{ID: "run_" + randomHex(6), RefID: "p", Title: "Patrol", Status: schedule.RunOK, At: at, Of: at}
}

func checkNoticeRoute(t *testing.T, s *Service, task schedule.Task, machine, session, target string) {
	t.Helper()
	now := time.Now().UTC()
	failed, success := failureNoticeRun(now, "API Error: 503"), successNoticeRun(now.Add(time.Minute))
	failed.MachineID, failed.SessionID = machine, session
	success.MachineID, success.SessionID = machine, session
	check := func(source string) {
		t.Helper()
		if !hasRelayFrom(s, target, source, "Patrol") || hasRelayFrom(s, "conv1", source, "Patrol") {
			t.Fatalf("%s should reach %s only: target=%+v main=%+v", source, target, laterFor(s, target), laterFor(s, "conv1"))
		}
	}
	s.schedule().SettleFailureNoticeFailure(t.Context(), task, failed, failed.Error, false)
	check(cardScheduleFailed)
	s.schedule().SettleFailureNoticeSuccess(t.Context(), task, success)
	check(cardScheduleRecovered)
}

func TestFailureAndRecoveryNoticesUseTheTaskOriginSession(t *testing.T) {
	s, _ := newQuietService(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead-origin"} })
	task := failureNoticeTask()
	task.SessionID = "lead-origin"
	checkNoticeRoute(t, s, task, "", "task-own", task.SessionID)
}

func TestFailureAndRecoveryNoticesUseTheTaskOriginMachine(t *testing.T) {
	s, _ := newQuietService(t)
	putTodo(s, Todo{
		ID: "todo-origin", Title: "Patrol", Origin: "origin-session",
		Agents:      []TodoAgent{{MachineID: "source-box", SessionID: "origin-session"}},
		Supervision: &Supervision{Supervisor: "supervisor"},
	})
	task := failureNoticeTask()
	task.MachineID, task.SessionID = "source-box", "origin-session"
	checkNoticeRoute(t, s, task, "run-box", "run-session", "supervisor")
}

func TestScheduleFailureTargetHonorsOnlyActiveBindings(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	for _, td := range []Todo{
		{ID: "accepted", Supervision: &Supervision{State: reviewAccepted}},
		{ID: "cancelled", Supervision: &Supervision{State: reviewCancelled}},
		{ID: "done", DoneAt: new(time.Now()), Supervision: &Supervision{}},
		{ID: "withdrawn", CancelledAt: new(time.Now()), Supervision: &Supervision{}},
		{ID: "active", Supervision: &Supervision{}},
	} {
		td.Supervision.Supervisor = "bound"
		putTodo(e.s, td)
		for session, want := range map[string]string{"": "conv1", "lead1": "lead1", "worker-1": "lead1"} {
			if td.ID == "active" {
				want = "bound"
			}
			task := schedule.Task{TodoID: td.ID, SessionID: session, MachineID: "mac"}
			if got, ok := e.s.scheduleFailureTarget(t.Context(), task); !ok || got != want {
				t.Fatalf("%s/%s routed to %q, want %q", td.ID, session, got, want)
			}
		}
	}
}

func TestScheduleFailurePushRedactsTaskName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts bool
		src   string
	}{
		{name: "owner failure", src: cardScheduleFailed},
		{name: "default push", facts: true, src: cardBriefFallback},
		{name: "recovery", src: cardScheduleRecovered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.setLocale(string(i18n.En))
			s := newStorelessService(t, f)
			setSettings(t, s, func(v *Settings) { v.Main = "" })
			task := schedule.Task{ID: "p", Title: "private diagnosis", Prompt: "go", Repeat: schedule.RepeatInterval,
				EveryMinutes: 30, Enabled: true, Facts: tc.facts, Space: "unknown-sensitive"}
			run := schedule.ScheduleRun{ID: "run", RefID: "p", Title: task.Title, Status: schedule.RunFailed,
				SessionID: "run-session", MachineID: "server"}
			if tc.src == cardScheduleRecovered {
				s.schedule().DeliverScheduleFailure(t.Context(), task, run, nil, "raw title", "body", tc.src)
			} else {
				s.schedule().NotifyScheduleFailed(t.Context(), task, run, nil, "body")
			}
			p := f.pushed()
			if len(p) != 1 {
				t.Fatalf("push count = %d: %+v", len(p), p)
			}
			if strings.Contains(p[0].Title, task.Title) {
				t.Fatalf("the push title leaked the task name: %q", p[0].Title)
			}
			safeName := i18n.T(i18n.En, "assistant-health.sensitive_notice_title")
			want := i18n.T(i18n.En, "assistant-schedule.run_failed", i18n.Args{"name": safeName})
			if tc.src == cardScheduleRecovered {
				want = i18n.T(i18n.En, "assistant-schedule.run_recovered", i18n.Args{"name": safeName})
			}
			if p[0].Title != want {
				t.Fatalf("push title = %q, want %q", p[0].Title, want)
			}
		})
	}
}

func TestRunTaskFailureNoticeKeepsOriginAcrossDispatchMutations(t *testing.T) {
	base := failureNoticeTask()
	base.Prompt, base.MachineID, base.SessionID, base.Space = "go", "source-box", "origin-session", "missing-space"
	fresh := base
	fresh.FreshEachRun = true
	quiet := schedule.Task{ID: "quiet", Title: "Quiet", Prompt: "go", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
		Enabled: true, Push: schedule.PushAsked, RunSessionID: "origin-session"}
	for _, tc := range []struct {
		name   string
		task   schedule.Task
		extra  []schedule.Task
		former []FormerMain
	}{
		{"fresh run", fresh, nil, nil},
		{"quiet conversation", base, []schedule.Task{quiet}, nil},
		{"pre-dispatch with an unmutated source", base, nil, nil},
		{"former main handover", base, nil, []FormerMain{{SessionID: "origin-session"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newQuietService(t)
			setSettings(t, s, func(v *Settings) { v.Main, v.Former = "wrong-main", tc.former })
			putTodo(s, Todo{
				ID: "todo-origin", Title: "Patrol", Origin: "origin-session",
				Agents:      []TodoAgent{{MachineID: "source-box", SessionID: "origin-session"}},
				Supervision: &Supervision{Supervisor: "supervisor"},
			})
			tasks := append([]schedule.Task{tc.task}, tc.extra...)
			setTasks(s, tasks...)
			task, _ := taskByID(s, "p")
			now := time.Now()
			if _, err := s.schedule().RunTask(task, now, now, false, false); err == nil {
				t.Fatal("the configured failure reported success")
			}
			if !hasRelayFrom(s, "supervisor", cardScheduleFailed, "Patrol") {
				t.Fatalf("the failure lost the origin after %s: supervisor=%+v wrong-main=%+v",
					tc.name, laterFor(s, "supervisor"), laterFor(s, "wrong-main"))
			}
			if hasRelayFrom(s, "wrong-main", cardScheduleFailed, "Patrol") {
				t.Fatalf("the failure fell back to main after %s: %+v", tc.name, laterFor(s, "wrong-main"))
			}
		})
	}
}

func TestFailureNoticePendingKeepsOriginAcrossCoalescingAndRestart(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	st := &memStore{}
	s := newServiceOn(t, f, st)
	setSettings(t, s, func(v *Settings) { v.Main = "" })
	now := time.Now().UTC()
	s.schedule().SetFailureNoticeNow(func() time.Time { return now })
	task := failureNoticeTask()
	task.MachineID, task.SessionID = "source-box", "origin-session"
	run := failureNoticeRun(now, "API Error: 503")
	run.MachineID, run.SessionID = "run-box", "run-session"
	f.failNotify = 1
	s.schedule().SettleFailureNoticeFailure(t.Context(), task, run, run.Error, false)
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("the first delivery unexpectedly succeeded: %+v", p)
	}

	second := failureNoticeRun(now.Add(time.Minute), "API Error: 503 request_id=second")
	second.MachineID, second.SessionID = "run-box", "run-session"
	s.schedule().SettleFailureNoticeFailure(t.Context(), task, second, second.Error, false)
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("the coalesced retry delivered before its backoff: %+v", p)
	}

	restarted := newServiceOn(t, f, st)
	putTodo(restarted, Todo{
		ID: "todo-origin", Title: "Patrol", Origin: "origin-session",
		Agents:      []TodoAgent{{MachineID: "source-box", SessionID: "origin-session"}},
		Supervision: &Supervision{Supervisor: "supervisor"},
	})
	setSettings(t, restarted, func(v *Settings) { v.Main = "wrong-main" })
	restarted.schedule().SweepFailureNotices(t.Context(), now.Add(schedule.FailureNoticeMaxDelay))
	if !hasRelayFrom(restarted, "supervisor", cardScheduleFailed, "Patrol") {
		t.Fatalf("the restarted pending notice lost the origin machine: supervisor=%+v wrong-main=%+v",
			laterFor(restarted, "supervisor"), laterFor(restarted, "wrong-main"))
	}
	if hasRelayFrom(restarted, "wrong-main", cardScheduleFailed, "Patrol") {
		t.Fatalf("the restarted pending notice fell back to main: %+v", laterFor(restarted, "wrong-main"))
	}
}

func TestFailureNoticeConfirmsPreDispatchFailureOnce(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	s := newStorelessService(t, f)
	s.runRetry = 10 * time.Millisecond
	f.failAssistant = errors.New("machine is offline")
	setTasks(s, schedule.Task{ID: "p", Title: "Patrol", Prompt: "go", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
		At: time.Now().Add(-time.Minute), Enabled: true, MachineID: "server"})
	for i := 0; i < 2; i++ {
		if _, err := runNow(t, s, "p"); err == nil {
			t.Fatal("the pre-dispatch failure reported success")
		}
	}
	want := i18n.T(i18n.En, "assistant-schedule.run_failed", i18n.Args{"name": "Patrol"})
	n := 0
	for _, p := range f.pushed() {
		if p.Title == want && !p.Asked && strings.HasPrefix(p.RelatedKey, "schedule:p:") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("wanted one keyed routine push for the pre-dispatch failure, got %d: %+v", n, f.pushed())
	}
}

func TestPreDispatchFailureCoveredByTheStreakDoesNotDuplicate(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	s := newStorelessService(t, f)
	s.runRetry = time.Millisecond
	f.failAssistant = errors.New("machine is offline")
	task := schedule.Task{ID: "p", Title: "Patrol", Prompt: "go", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
		At: time.Now().Add(-time.Minute), Enabled: true, MachineID: "server"}
	setTasks(s, task)
	for i := 0; i < schedule.StreakLimit-1; i++ {
		s.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Title: "Patrol", Status: schedule.RunFailed, Error: "machine is offline",
			At: time.Now().Add(-time.Duration(i+1) * time.Minute)})
	}
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("the first two failures are the history's business: %+v", p)
	}
	if _, err := runNow(t, s, "p"); err == nil {
		t.Fatal("the pre-dispatch failure reported success")
	}
	p := f.pushed()
	streakTitle := i18n.T(i18n.En, "assistant-schedule.streak", i18n.Args{"name": "Patrol", "count": schedule.StreakLimit})
	if len(p) != 1 || p[0].Title != streakTitle {
		t.Fatalf("the third failure got both a streak and a generic failure notice: %+v", p)
	}
}
