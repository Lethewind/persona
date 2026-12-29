//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// #10089: an agent that only sleeps and checks a status keeps its session moving, so `stalled` never comes; the
// no_progress signal reads what moved it.

// spinning is a working agent's session at minute i of a loop: its transcript written just now, its latest tool call
// a sleep (even minutes) or the same status check (odd minutes), started just now.
func spinning(base time.Time, i int, activity ...string) proto.Session {
	at := base.Add(time.Duration(i) * time.Minute)
	line := "在等待" // i18n-ignore: the node's activity line for a sleep (transcript.Activity)
	if i%2 == 1 {
		line = "在跑 ./scripts/status.sh" // i18n-ignore: the node's activity line for a shell command
	}
	if len(activity) > 0 {
		line = activity[0]
	}
	return proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusWorking,
		State: proto.StateWorking, UpdatedAt: at, Activity: line, ActivityAt: &at}
}

func kindsOf(list []superviseSignal) []string {
	var out []string
	for _, g := range list {
		out = append(out, g.Kind)
	}
	return out
}

// The regression: a session that keeps writing while its agent only sleeps and checks a status is no_progress once
// max(30 minutes, 1.5 × expect) passed, never stalled; the same stretch keeps one key.
func TestNoProgressWhileOnlySleepingAndPolling(t *testing.T) {
	s := withKnowledge(&Service{})
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	task := Todo{ID: "t", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}} // 30 minutes
	var first superviseSignal
	for i := 0; i <= 40; i++ {
		now := base.Add(time.Duration(i) * time.Minute)
		c := spinning(base, i)
		if got := kindsOf(watchSignals(task, []proto.Session{c}, now)); len(got) != 0 {
			t.Fatalf("minute %d: watchSignals = %v; the session moves, so it is not stalled", i, got)
		}
		g, ok := s.noProgressSignal(task, c, now)
		switch {
		case i < 30 && ok:
			t.Fatalf("minute %d: no_progress before 30 minutes: %+v", i, g)
		case i >= 30 && !ok:
			t.Fatalf("minute %d: no no_progress after %d minutes of sleeping and polling", i, i)
		case ok && first.Key == "":
			first = g
		case ok && g.Key != first.Key:
			t.Fatalf("minute %d: the same stretch changed its key: %q, then %q", i, first.Key, g.Key)
		}
	}
	if first.Kind != sigNoProgress || first.Minutes != 30 || first.Calls != 30 || first.Waits != 30 ||
		!strings.Contains(first.Detail, "./scripts/status.sh") || !strings.Contains(first.Detail, "在等待") {
		t.Fatalf("the signal = %+v", first)
	}
	failSupervisionIf(t, !s.noProgressHolds(first), "the stretch it names should still hold")
	s.progressMade("box", "s1", base.Add(41*time.Minute)) // its supervisor told it something
	failSupervisionIf(t, s.noProgressHolds(first), "a message to the agent should end the stretch the signal names: it is dropped before delivery")
}

// Real progress starts a new stretch; reading, searching and testing different things is not spinning; an agent that
// went silent is stalled's, not this signal's.
func TestNoProgressNotRaisedOnRealProgress(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	task := Todo{ID: "t", Supervision: &Supervision{Supervisor: "main"}}
	type step func(s *Service, now time.Time, c *proto.Session)
	cases := []struct {
		name string
		at20 step // what happens at minute 20
		want bool // a signal at minute 40 (10 minutes past the 30 from the start, 20 from minute 20)
	}{
		{"nothing", nil, true},
		{"an edit", func(_ *Service, _ time.Time, c *proto.Session) { c.Activity = "在改 main.go" }, false}, // i18n-ignore: node activity
		{"a commit", func(_ *Service, _ time.Time, c *proto.Session) { c.Activity = "在提交代码" }, false},     // i18n-ignore: node activity
		{"a report with evidence", func(s *Service, now time.Time, _ *proto.Session) { s.progressReported("box", "s1", 1, 0, now) }, false},
		{"a report naming a later step", func(s *Service, now time.Time, _ *proto.Session) { s.progressReported("box", "s1", 0, 2, now) }, false},
		{"a report with nothing in it", func(s *Service, now time.Time, _ *proto.Session) { s.progressReported("box", "s1", 0, 0, now) }, true},
		{"a criterion reading changed", func(s *Service, now time.Time, _ *proto.Session) { s.progressMade("box", "s1", now) }, false},
		{"a plan step done", func(_ *Service, _ time.Time, c *proto.Session) { c.Plan = &proto.PlanInfo{Done: 2, Total: 4} }, false},
	}
	for _, tc := range cases {
		s := withKnowledge(&Service{})
		raised := false
		for i := 0; i <= 40; i++ {
			now := base.Add(time.Duration(i) * time.Minute)
			c := spinning(base, i)
			c.Plan = &proto.PlanInfo{Done: 1, Total: 4}
			if i == 20 && tc.at20 != nil {
				tc.at20(s, now, &c)
			}
			if i > 20 && c.Plan != nil && tc.name == "a plan step done" {
				c.Plan = &proto.PlanInfo{Done: 2, Total: 4}
			}
			_, ok := s.noProgressSignal(task, c, now)
			raised = raised || ok
		}
		if raised != tc.want {
			t.Errorf("%s: raised = %v, want %v", tc.name, raised, tc.want)
		}
	}

	// Investigating: a different file or test every minute, for an hour.
	s := withKnowledge(&Service{})
	for i := 0; i <= 60; i++ {
		now := base.Add(time.Duration(i) * time.Minute)
		lines := []string{"在读 f" + string(rune('a'+i%26)) + ".go", "在搜 handler" + string(rune('a'+i%26)), "在跑测试"} // i18n-ignore: node activity
		if g, ok := s.noProgressSignal(task, spinning(base, i, lines[i%3]), now); ok {
			t.Fatalf("minute %d: varied investigation raised %+v", i, g)
		}
	}

	// Silent: its last call was long ago; stalled says so if the transcript stops too.
	s = withKnowledge(&Service{})
	for i := 0; i <= 10; i++ {
		s.noProgressSignal(task, spinning(base, i), base.Add(time.Duration(i)*time.Minute))
	}
	quiet := spinning(base, 10)
	if g, ok := s.noProgressSignal(task, quiet, base.Add(2*time.Hour)); ok {
		t.Fatalf("an agent whose last call is two hours old raised %+v", g)
	}

	// Not working (stopped, waiting for the owner): nothing.
	stopped := spinning(base, 0)
	stopped.State = proto.StateIdle
	if _, ok := (withKnowledge(&Service{})).noProgressSignal(task, stopped, base.Add(time.Hour)); ok {
		t.Fatal("a stopped agent raised no_progress")
	}
}

// After a delivery PR exists, alternating sleep and read-only PR status checks are polling, not progress, and use the
// short post-PR window. A bare act_pr_create is not a PR identity and must not start it.
func TestNoProgressPostPRPollingUsesShortWindow(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		task Todo
	}{
		{
			name: "recorded open PR",
			task: Todo{ID: "t", PRURL: "https://github.com/o/r/pull/123",
				PRStatus:    &TodoPRStatus{URL: "https://github.com/o/r/pull/123", State: "open"},
				Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}},
		},
		{
			name: "recorded PR URL without status",
			task: Todo{ID: "t", PRURL: "https://github.com/o/r/pull/123",
				Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := withKnowledge(&Service{})
			for i := 0; i <= 10; i++ {
				activity := pollActivity(i)
				c := spinning(base, i, activity)
				now := base.Add(time.Duration(i) * time.Minute)
				g, ok := s.noProgressSignal(tc.task, c, now)
				switch {
				case i < 10 && ok:
					t.Fatalf("minute %d: post-PR polling raised early: %+v", i, g)
				case i == 10 && !ok:
					t.Fatalf("minute %d: post-PR polling did not raise", i)
				}
			}
		})
	}
}

func TestNoProgressPrePRGitHubResearchIsNeutral(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	task := Todo{ID: "t", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	reads := []string{
		transcript.Activity("Bash", json.RawMessage(`{"command":"gh issue view 101"}`)),
		transcript.Activity("Bash", json.RawMessage(`{"command":"gh pr view 202"}`)),
		transcript.Activity("Bash", json.RawMessage(`{"command":"gh issue list --state open"}`)),
		transcript.Activity("Bash", json.RawMessage(`{"command":"gh pr list --state open"}`)),
	}
	s := withKnowledge(&Service{})
	for i, read := range reads {
		c := spinning(base, i, read)
		if g, ok := s.noProgressSignal(task, c, base.Add(time.Duration(i)*time.Minute)); ok {
			t.Fatalf("pre-PR research call %d raised no_progress: %+v", i, g)
		}
	}
	s.supervise.progress.mu.Lock()
	w := s.supervise.progress.m[[2]string{"box", "s1"}]
	s.supervise.progress.mu.Unlock()
	failSupervisionIf(t, w == nil || !w.HasCounts(0, 0), "pre-PR research entered the polling denominator: %+v", w)
	if g, ok := s.noProgressSignal(task, spinning(base, 30, reads[0]), base.Add(30*time.Minute)); ok {
		t.Fatalf("one repeated research call after 30 minutes raised: %+v", g)
	}
}

func TestNoProgressPrePRRepeatedGitHubReadIsPolling(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	task := Todo{ID: "t", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	read := transcript.Activity("Bash", json.RawMessage(`{"command":"gh pr view 202"}`))
	s := withKnowledge(&Service{})
	for i := 0; i <= 4; i++ {
		c := spinning(base, i, read)
		if g, ok := s.noProgressSignal(task, c, base.Add(time.Duration(i)*time.Minute)); ok {
			t.Fatalf("repeated pre-PR read raised before 30 minutes: %+v", g)
		}
	}
	if g, ok := s.noProgressSignal(task, spinning(base, 30, read), base.Add(30*time.Minute)); !ok {
		t.Fatal("repeated pre-PR GitHub read did not count as polling after the ordinary window")
	} else if g.Calls < 4 || g.Waits != g.Calls {
		t.Fatalf("repeated pre-PR GitHub read did not accumulate waits: %+v", g)
	}
}

func TestNoProgressPostPRNeutralReadsDoNotDiluteWaitRatio(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	task := Todo{ID: "t", PRURL: "https://github.com/o/r/pull/123",
		PRStatus:    &TodoPRStatus{URL: "https://github.com/o/r/pull/123", State: "open"},
		Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	s := withKnowledge(&Service{})
	for i := 0; i <= 10; i++ {
		var activity string
		switch i % 4 {
		case 0:
			activity = transcript.Activity("sleep", json.RawMessage(`{"duration":"1s"}`))
		case 1:
			activity = transcript.Activity("Bash", json.RawMessage(fmt.Sprintf(`{"command":"rg pattern-%d"}`, i)))
		case 2:
			activity = transcript.Activity("Bash", json.RawMessage(`{"command":"gh pr view 123"}`))
		default:
			if (i/4)%2 == 0 {
				activity = transcript.Activity("Bash", json.RawMessage(fmt.Sprintf(`{"command":"cat file-%d.md"}`, i)))
			} else {
				activity = transcript.Activity("Bash", json.RawMessage(`{"command":"git status"}`))
			}
		}
		g, ok := s.noProgressSignal(task, spinning(base, i, activity), base.Add(time.Duration(i)*time.Minute))
		switch {
		case i < 10 && ok:
			t.Fatalf("minute %d: neutral reads raised early: %+v", i, g)
		case i == 10 && !ok:
			t.Fatal("neutral reads diluted the post-PR wait ratio")
		case i == 10 && (g.Calls < 4 || g.Waits != g.Calls):
			t.Fatalf("neutral reads were not accumulated as waits: %+v", g)
		}
	}
}

func TestNoProgressFailedOrDryRunCreateDoesNotStartShortWindow(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	for _, command := range []string{"gh pr create --dry-run", "gh pr create --title x"} {
		t.Run(command, func(t *testing.T) {
			task := Todo{ID: "t", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
			create := transcript.Activity("Bash", json.RawMessage(fmt.Sprintf(`{"command":%q}`, command)))
			s := withKnowledge(&Service{})
			for i := 0; i <= 10; i++ {
				activity := pollActivity(i)
				if i == 0 {
					activity = create
				}
				if g, ok := s.noProgressSignal(task, spinning(base, i, activity), base.Add(time.Duration(i)*time.Minute)); ok {
					t.Fatalf("minute %d: create without a PR used the short window: %+v", i, g)
				}
			}
			if g, ok := s.noProgressSignal(task, spinning(base, 10, pollActivity(10)), base.Add(30*time.Minute)); !ok {
				t.Fatal("create without a PR did not retain the ordinary no-progress window")
			} else if g.Minutes != 30 {
				t.Fatalf("create without a PR signal = %+v", g)
			}
		})
	}
}

func TestNoProgressDryRunCreateAt25MinutesDoesNotResetWindow(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	task := Todo{ID: "t", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	create := transcript.Activity("Bash", json.RawMessage(`{"command":"gh pr create --dry-run"}`))
	s := withKnowledge(&Service{})
	for i := 0; i <= 24; i++ {
		c := spinning(base, i, pollActivity(i))
		if g, ok := s.noProgressSignal(task, c, base.Add(time.Duration(i)*time.Minute)); ok {
			t.Fatalf("minute %d: raised before the dry-run: %+v", i, g)
		}
	}
	at25 := spinning(base, 25, create)
	if g, ok := s.noProgressSignal(task, at25, base.Add(25*time.Minute)); ok {
		t.Fatalf("dry-run create raised immediately: %+v", g)
	}
	if g, ok := s.noProgressSignal(task, at25, base.Add(30*time.Minute)); !ok {
		t.Fatal("dry-run create reset the ordinary 30-minute window")
	} else if g.Minutes != 30 {
		t.Fatalf("dry-run signal = %+v", g)
	}
}

func TestNoProgressPostPRWindowIsTaskBoundWithinOneStretch(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	withPR := Todo{ID: "with-pr", PRURL: "https://github.com/o/r/pull/1",
		Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	withoutPR := Todo{ID: "without-pr", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	s := withKnowledge(&Service{})
	for i := 0; i <= 10; i++ {
		c := spinning(base, i, pollActivity(i))
		if _, ok := s.noProgressSignal(withPR, c, base.Add(time.Duration(i)*time.Minute)); i == 10 && !ok {
			t.Fatal("the task with an open PR did not raise")
		}
	}
	if g, ok := s.noProgressSignal(withoutPR, spinning(base, 10, pollActivity(10)), base.Add(10*time.Minute)); ok {
		t.Fatalf("the same-session task without a PR inherited the short window: %+v", g)
	}
	if g, ok := s.noProgressSignal(withoutPR, spinning(base, 10, pollActivity(10)), base.Add(30*time.Minute)); !ok {
		t.Fatal("the same-session task without a PR did not use the ordinary window")
	} else if g.Minutes != 30 {
		t.Fatalf("same-session task without a PR signal = %+v", g)
	}
}

func TestNoProgressTaskBindingPrecedesObservation(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	withPR := Todo{ID: "with-pr", PRURL: "https://github.com/o/r/pull/1",
		Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	withoutPR := Todo{ID: "without-pr", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	s := withKnowledge(&Service{})

	// The first task binds the session watch to its post-PR window.
	if _, ok := s.noProgressSignal(withPR, spinning(base, 0, pollActivity(0)), base); ok {
		t.Fatal("the first task raised immediately")
	}
	// The second task's new activity must be classified after binding it away from the first task's PR.
	if _, ok := s.noProgressSignal(withoutPR, spinning(base, 1, transcript.Activity("Bash", json.RawMessage(`{"command":"rg first-read"}`))), base.Add(time.Minute)); ok {
		t.Fatal("the second task raised immediately")
	}
	s.supervise.progress.mu.Lock()
	w := s.supervise.progress.m[[2]string{"box", "s1"}]
	s.supervise.progress.mu.Unlock()
	failSupervisionIf(t, w == nil || !w.HasCounts(1, 1), "the second task inherited post-PR classification: %+v", w)

	// Alternate new activities for both tasks; none of the second task's calls may inherit the first task's short window.
	for i := 2; i <= 9; i++ {
		task := withPR
		if i%2 == 0 {
			task = withoutPR
		}
		if g, ok := s.noProgressSignal(task, spinning(base, i, pollActivity(i)), base.Add(time.Duration(i)*time.Minute)); ok {
			t.Fatalf("minute %d: task %s raised during alternating work: %+v", i, task.ID, g)
		}
	}
	if g, ok := s.noProgressSignal(withoutPR, spinning(base, 10, transcript.Activity("Bash", json.RawMessage(`{"command":"rg second-read"}`))), base.Add(10*time.Minute)); ok {
		t.Fatalf("the second task used the other task's short window: %+v", g)
	}
	if g, ok := s.noProgressSignal(withoutPR, spinning(base, 30, pollActivity(30)), base.Add(30*time.Minute)); !ok {
		t.Fatal("the second task did not use its ordinary 30-minute window")
	} else if g.Minutes != 30 {
		t.Fatalf("second task signal = %+v", g)
	}
}

// An open delivery PR shortens the no-progress window to the post-PR one (10 minutes, not a second earlier); a closed
// or merged one is not a post-PR wait, and the ordinary 30-minute window still applies.
func TestNoProgressPostPRWindow(t *testing.T) {
	for _, tc := range []struct {
		state      string
		quiet      int // the last minute polled with no signal
		window     time.Duration
		earlyCheck bool
	}{{"open", 9, 10 * time.Minute, true}, {"merged", 10, 30 * time.Minute, false}} {
		t.Run(tc.state, func(t *testing.T) {
			base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
			task := Todo{ID: "t", PRURL: "https://github.com/o/r/pull/123",
				PRStatus:    &TodoPRStatus{URL: "https://github.com/o/r/pull/123", State: tc.state},
				Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
			s := withKnowledge(&Service{})
			var c proto.Session
			for i := 0; i <= tc.quiet; i++ {
				c = spinning(base, i, pollActivity(i))
				if g, ok := s.noProgressSignal(task, c, base.Add(time.Duration(i)*time.Minute)); ok {
					t.Fatalf("minute %d: raised before the window: %+v", i, g)
				}
			}
			if tc.earlyCheck {
				if g, ok := s.noProgressSignal(task, c, base.Add(tc.window-time.Second)); ok {
					t.Fatalf("a second before the window raised early: %+v", g)
				}
			}
			if g, ok := s.noProgressSignal(task, c, base.Add(tc.window)); !ok {
				t.Fatalf("%s did not raise", tc.window)
			} else if g.Minutes != int(tc.window/time.Minute) {
				t.Fatalf("%s signal = %+v", tc.window, g)
			}
		})
	}
}

// Test/build work remains real progress even after a PR exists: the short post-PR window restarts at the build/test and
// must not kill a legitimate active task.
func TestNoProgressPostPRDoesNotPenalizeActiveWork(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	task := Todo{ID: "t", PRURL: "https://github.com/o/r/pull/123",
		Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	for _, active := range []string{"在跑测试", "在编译"} { // i18n-ignore: node activity
		t.Run(active, func(t *testing.T) {
			s := withKnowledge(&Service{})
			for i := 0; i <= 20; i++ {
				activity := pollActivity(i)
				if i == 10 {
					activity = active
				}
				c := spinning(base, i, activity)
				g, ok := s.noProgressSignal(task, c, base.Add(time.Duration(i)*time.Minute))
				switch {
				case i < 20 && ok:
					t.Fatalf("minute %d: active work did not reset the post-PR window: %+v", i, g)
				case i == 20 && !ok:
					t.Fatal("polling after the active work did not raise")
				}
			}
		})
	}
}

// A reused Agent session starts a new task without inheriting the previous task's post-PR window.
func TestNoProgressPostPRWindowDoesNotLeakAcrossTasks(t *testing.T) {
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	first := Todo{ID: "first", PRURL: "https://github.com/o/r/pull/1",
		Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	second := Todo{ID: "second", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 10}}
	s := withKnowledge(&Service{})
	for i := 0; i <= 10; i++ {
		c := spinning(base, i, pollActivity(i))
		if _, ok := s.noProgressSignal(first, c, base.Add(time.Duration(i)*time.Minute)); i == 10 && !ok {
			t.Fatal("the first task's post-PR polling did not raise")
		}
	}
	s.progressMade("box", "s1", base.Add(10*time.Minute))
	for i := 11; i <= 20; i++ {
		c := spinning(base, i, pollActivity(i))
		if g, ok := s.noProgressSignal(second, c, base.Add(time.Duration(i)*time.Minute)); ok {
			t.Fatalf("minute %d: the next task inherited the prior task's post-PR window: %+v", i, g)
		}
	}
}

func pollActivity(i int) string {
	if i%2 == 0 {
		return transcript.Activity("sleep", json.RawMessage(`{"duration":"1s"}`))
	}
	return transcript.Activity("Bash", json.RawMessage(`{"command":"gh pr view 123"}`))
}

// Through the hub's supervision loop: a supervised task's agent that only sleeps and polls reaches its supervisor as
// no_progress (not stalled) once the threshold passed, in one message; an edit midway puts it off.
func TestNoProgressReachesTheSupervisor(t *testing.T) {
	for _, edit := range []bool{false, true} {
		s, f, todo := newSupervisedService(t) // expect 30: max(30, 45) = 45 minutes
		ctx := context.Background()
		base := time.Now()
		raisedAt := -1
		for i := 0; i <= 60 && raisedAt < 0; i++ {
			now := base.Add(time.Duration(i) * time.Minute)
			c := spinning(base, i)
			if edit && i == 20 {
				c.Activity = "在改 login.swift" // i18n-ignore: node activity
			}
			f.setSessions("box", c)
			s.superviseWatch(ctx, now)
			seen := supervisionOf(s, f, todo.ID)
			failSupervisionIf(t, slices.Contains(seen.pending, sigStalled) || seen.told[todo.ID+"|"+sigStalled] != "", "edit=%v minute %d: stalled for a session that moves", edit, i)
			if slices.Contains(seen.pending, sigNoProgress) || seen.told[todo.ID+"|"+sigNoProgress] != "" {
				raisedAt = i
			}
		}
		want := 45
		if edit {
			want = -1 // 20 + 45 = 65: past the hour watched
		}
		failSupervisionIf(t, raisedAt != want, "edit=%v: no_progress raised at minute %d, want %d", edit, raisedAt, want)
		if edit {
			continue
		}
		waitFor(t, "the supervision message", func() bool {
			for _, n := range f.notices() {
				if strings.Contains(n, todo.ID) && strings.Contains(n, "signal=no_progress") {
					return true
				}
			}
			return false
		})
	}
}

// The production prepare pass must bind the task before it observes a new activity. A closed task's post-PR state
// must not classify the next task's neutral read, and a dry-run create must still leave the ordinary window at 30m.
func TestNoProgressSuperviseWatchBindsSharedSessionByTask(t *testing.T) {
	s, f, first := newSupervisedService(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second)
	firstPR := "https://github.com/o/r/pull/1"

	s.todos.mu.Lock()
	s.todos.todos[first.ID].PRURL = firstPR
	s.todos.todos[first.ID].PRStatus = &TodoPRStatus{URL: firstPR, State: "open"}
	s.todos.todos[first.ID].Supervision.ExpectMinutes = 10
	second := Todo{
		ID: "second", Title: "second", Origin: "conv1", CreatedAt: base, UpdatedAt: base,
		Agents:      slices.Clone(s.todos.todos[first.ID].Agents),
		Supervision: &Supervision{Supervisor: "conv1", ExpectMinutes: 10},
	}
	closed := base
	second.DoneAt = &closed
	s.todos.todos[second.ID] = &second
	s.todos.mu.Unlock()

	// The first task is observed with its open PR, then closed as the second task begins on the same agent session.
	f.setSessions("box", spinning(base, 0, pollActivity(0)))
	s.superviseWatch(ctx, base)
	s.todos.mu.Lock()
	s.todos.todos[first.ID].DoneAt = &closed
	s.todos.todos[second.ID].DoneAt = nil
	s.todos.mu.Unlock()
	s.supervise.progress.mu.Lock()
	before := s.supervise.progress.m[[2]string{"box", "s1"}]
	if before == nil {
		s.supervise.progress.mu.Unlock()
		t.Fatal("the first supervision pass did not create the session watch")
	}
	beforeLastCall, beforeCalls := before.ActivityCheckpoint()
	s.supervise.progress.mu.Unlock()

	// This is a new ActivityAt for the second task. Its neutral read must not inherit the first task's post-PR state.
	next := spinning(base, 1, transcript.Activity("Bash", json.RawMessage(`{"command":"rg first-read"}`)))
	f.setSessions("box", next)
	s.SessionsChanged(ctx, DeviceSessions{MachineID: "box", Sessions: []proto.Session{next}})
	s.supervise.progress.mu.Lock()
	afterEvent := s.supervise.progress.m[[2]string{"box", "s1"}]
	s.supervise.progress.mu.Unlock()
	if at, n := afterEvent.ActivityCheckpoint(); n < 0 || !at.Equal(beforeLastCall) {
		t.Fatalf("SessionsChanged advanced the task's ActivityAt before binding: before=%v after=%v", beforeLastCall, at)
	}
	s.superviseWatch(ctx, base.Add(time.Minute))
	s.supervise.progress.mu.Lock()
	w := s.supervise.progress.m[[2]string{"box", "s1"}]
	s.supervise.progress.mu.Unlock()
	if _, calls := w.ActivityCheckpoint(); calls != beforeCalls {
		t.Fatalf("prepare pass classified the second task's neutral read under the first task: %+v", w)
	}

	for i := 2; i <= 24; i++ {
		f.setSessions("box", spinning(base, i, pollActivity(i)))
		s.superviseWatch(ctx, base.Add(time.Duration(i)*time.Minute))
	}
	f.setSessions("box", spinning(base, 25, transcript.Activity("Bash", json.RawMessage(`{"command":"gh pr create --dry-run"}`))))
	s.superviseWatch(ctx, base.Add(25*time.Minute))
	f.setSessions("box", spinning(base, 30, pollActivity(30)))
	s.superviseWatch(ctx, base.Add(30*time.Minute))

	var got superviseSignal
	s.supervise.mu.Lock()
	for _, g := range s.supervise.pending {
		if g.Todo == second.ID && g.Kind == sigNoProgress {
			got = g
		}
	}
	s.supervise.mu.Unlock()
	failSupervisionIf(t, got.Kind == "", "the second task did not raise no_progress after the dry-run")
	failSupervisionIf(t, got.Minutes != 30, "dry-run reset the second task's ordinary window: %+v", got)
}

func TestNoProgressTracksBackgroundWorkflowAndSubagentProgress(t *testing.T) {
	s := withKnowledge(&Service{})
	base := time.Now()
	task := Todo{ID: "t", Supervision: &Supervision{Supervisor: "main"}}
	for i := 0; i <= 40; i++ {
		now := base.Add(time.Duration(i) * time.Minute)
		row := spinning(base, i)
		row.Workflows = []proto.Workflow{{RunID: "wf_1", Status: proto.WorkflowRunning, AgentsDone: min(i/20, 1), UpdatedAt: base}}
		if _, ok := s.noProgressSignal(task, row, now); ok {
			t.Fatal("live workflow raised no_progress")
		}
		failSupervisionIf(t, i == 0 && !s.lastProgressAt("box", "s1").IsZero(), "initial observation counted")
	}
	if got := s.lastProgressAt("box", "s1"); !got.Equal(base.Add(20 * time.Minute)) {
		t.Fatal(got)
	}
	row := spinning(base, 41)
	row.Workflows = []proto.Workflow{{RunID: "wf_1", Status: proto.WorkflowStalled, AgentsDone: 1, UpdatedAt: base}}
	s.observeProgress(row, base.Add(41*time.Minute))
	failSupervisionIf(t, taskprojection.AliveBackgroundWork(row, base.Add(41*time.Minute)) || !s.lastProgressAt("box", "s1").Equal(base.Add(20*time.Minute)), "stalled workflow counted")
	row.Workflows[0].Status = proto.WorkflowCompleted
	row.Workflows[0].EndedAt = base.Add(42 * time.Minute)
	s.observeProgress(row, row.Workflows[0].EndedAt)
	failSupervisionIf(t, !s.lastProgressAt("box", "s1").Equal(row.Workflows[0].EndedAt), "missing completion")
	row.Subagents = []proto.Subagent{{ID: "a", Running: true, Steps: 3}}
	s.observeProgress(row, base.Add(43*time.Minute))
	row.Subagents[0].Steps = 5
	if _, ok := s.noProgressSignal(task, row, base.Add(44*time.Minute)); ok || !s.lastProgressAt("box", "s1").Equal(base.Add(44*time.Minute)) {
		t.Fatal("subagent progress")
	}
}
