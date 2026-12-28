package livesnapshot

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/proto"
)

// A task whose agent ended its turn but waits on its own background work or on something the hub wakes it for is
// "waiting", not "followup" (#3274): only an agent that stopped with nothing to bring it back is a follow-up.
func TestTaskStateWaitingApartFromRunningAndStopped(t *testing.T) {
	now := time.Date(2026, 11, 10, 16, 16, 0, 0, time.UTC)
	running := proto.Session{MachineID: "m", SessionID: "run", State: proto.StateWorking, UpdatedAt: now}
	background := proto.Session{MachineID: "m", SessionID: "bg", State: proto.StateWorking, BackgroundWorking: true,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: "后台 1 个任务在跑，跑完会自己接着做"}, UpdatedAt: now}
	woken := proto.Session{MachineID: "m", SessionID: "ci", State: proto.StateIdle,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Wait: "CI 跑完"}, UpdatedAt: now}
	onAgent := proto.Session{MachineID: "m", SessionID: "sub", State: proto.StateIdle,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitAgent}, UpdatedAt: now}
	stopped := proto.Session{MachineID: "m", SessionID: "stop", State: proto.StateIdle,
		Work: &proto.WorkState{Phase: proto.WorkDone}, UpdatedAt: now}
	onUser := proto.Session{MachineID: "m", SessionID: "user", State: proto.StateIdle,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser}, UpdatedAt: now}
	finished := proto.Session{MachineID: "m", SessionID: "fin", State: proto.StateUnread,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal}, UpdatedAt: now}

	for _, c := range []struct {
		name   string
		agents []proto.Session
		want   string
	}{
		{"running", []proto.Session{running}, "working"},
		{"running beats waiting", []proto.Session{background, running}, "working"},
		{"background commands", []proto.Session{background}, "waiting"},
		{"hub wakes it for CI", []proto.Session{woken}, "waiting"},
		{"hub wakes it for another agent", []proto.Session{onAgent, stopped}, "waiting"},
		{"stopped", []proto.Session{stopped}, "followup"},
		{"no work state", []proto.Session{{MachineID: "m", SessionID: "x", State: proto.StateIdle}}, "followup"},
		{"waits for the user, no card", []proto.Session{onUser}, "followup"},
		{"finished unseen", []proto.Session{finished}, "unread"},
	} {
		if got := AgentState(c.agents, now); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if lead := Lead("waiting", []proto.Session{stopped, background}); lead.SessionID != "bg" {
		t.Fatalf("a waiting task is shown with the agent that waits, got %s", lead.SessionID)
	}
	if label := TaskStateLabel("waiting"); label == "" || label == TaskStateLabel("followup") {
		t.Fatalf("waiting needs its own words for the assistant: %q", label)
	}
}

// The task's state for the assistant: an agent waiting for its usage limit to reset makes it usage_limit, and is the
// one it is shown with; one cut off otherwise still makes it interrupted.
func TestUsageLimitTaskState(t *testing.T) {
	now := time.Now()
	turnEnd := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	const limitText = "You've hit your session limit · resets 4:20pm (UTC)"
	limitTurn := func(id string, reset time.Time) proto.Session {
		return proto.Session{
			SessionID: id, Title: "修登录", Cwd: "/code/app", Status: proto.StatusDone, State: proto.StateUnread,
			UpdatedAt: turnEnd, LastText: limitText, TurnError: limitText,
			TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset,
		}
	}
	limited := limitTurn("s1", now.Add(time.Hour))
	cut := proto.Session{
		SessionID: "s2", Title: "修登录", Cwd: "/code/app", Status: proto.StatusDone, State: proto.StateUnread,
		UpdatedAt: turnEnd, LastText: "API Error: 503 upstream", TurnError: "API Error: 503 upstream",
	}
	done := proto.Session{
		SessionID: "s3", Title: "修登录", Cwd: "/code/app", Status: proto.StatusDone, State: proto.StateUnread,
		UpdatedAt: turnEnd.Add(time.Hour), LastText: "改好了",
	}
	if st := TaskStatus(false, false, false, "", "timed_out", []proto.Session{limited, done}, now); st != "usage_limit" {
		t.Fatalf("state %q", st)
	}
	if lead := Lead("usage_limit", []proto.Session{limited, done}); lead.SessionID != "s1" {
		t.Fatalf("shown with %s", lead.SessionID)
	}
	if st := TaskStatus(false, false, false, "", "timed_out", []proto.Session{limited, cut}, now); st != "interrupted" {
		t.Fatalf("with one cut off: %q", st)
	}
	past := limitTurn("s1", now.Add(-usagelimit.ResumeGrace-time.Minute))
	if st := TaskStatus(false, false, false, "", "timed_out", []proto.Session{past}, now); st != "interrupted" {
		t.Fatalf("long past its reset: %q", st)
	}
}
