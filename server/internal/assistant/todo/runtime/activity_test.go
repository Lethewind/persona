package runtime_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func TestSessionActiveRequiresCurrentWork(t *testing.T) {
	tests := []struct {
		name    string
		session proto.Session
		want    bool
	}{
		{name: "working state", session: proto.Session{State: proto.StateWorking}, want: true},
		{name: "working status fallback", session: proto.Session{Status: proto.StatusWorking}, want: true},
		{name: "starting", session: proto.Session{State: proto.StateIdle, Starting: true}, want: true},
		{name: "background task", session: proto.Session{State: proto.StateIdle, Background: []proto.BackgroundTask{{}}}, want: true},
		{name: "finished with a daemon", session: proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{Kind: "shell", Daemon: true}}}},
		{name: "idle link", session: proto.Session{State: proto.StateIdle, Status: proto.StatusIdle}},
		{name: "unread finished turn", session: proto.Session{State: proto.StateUnread, Status: proto.StatusDone}},
		{name: "external wait is not work", session: proto.Session{State: proto.StateIdle, Work: &proto.WorkState{Phase: proto.WorkBlocked}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := todoruntime.SessionActive(test.session); got != test.want {
				t.Fatalf("SessionActive() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestObserveJourneyRunsDoesNotReviveOldLinks(t *testing.T) {
	linked := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	released, dismissed := linked.Add(time.Hour), linked.Add(2*time.Hour)
	in := assistantwire.TodoJourneyInput{Todo: assistantwire.TodoJourneyTodo{
		ID:          "todo_synthetic_wait",
		Supervision: &assistantwire.TodoJourneySupervision{State: "parked", Parked: &assistantwire.TodoJourneyParked{Reason: "External result", Until: linked.Add(20 * 24 * time.Hour)}},
		Agents: []assistantwire.TodoJourneyAgent{
			{MachineID: "machine-a", SessionID: "session-old", LinkedAt: linked},
			{MachineID: "machine-a", SessionID: "session-live", LinkedAt: linked},
			{MachineID: "machine-a", SessionID: "session-released", LinkedAt: linked, ReleasedAt: released},
			{MachineID: "machine-a", SessionID: "session-live", LinkedAt: linked, ReleasedAt: released},
			{MachineID: "machine-a", SessionID: "session-live", LinkedAt: linked, DismissedAt: dismissed},
			{MachineID: "machine-a", SessionID: "session-live", LinkedAt: linked, StartError: "synthetic launch failure"},
		},
	}}
	reader := func(_ context.Context, machine string, want map[string]bool) ([]proto.Session, error) {
		if machine != "machine-a" || len(want) != 2 || want["session-released"] {
			t.Fatalf("session read = %s %+v", machine, want)
		}
		return []proto.Session{
			{SessionID: "session-old", State: proto.StateIdle, Status: proto.StatusIdle},
			{SessionID: "session-live", State: proto.StateWorking, Status: proto.StatusWorking},
		}, nil
	}
	todoruntime.ObserveJourneyRuns(context.Background(), &in, reader)
	if in.Todo.Agents[0].ObservedActive || !in.Todo.Agents[1].ObservedActive {
		t.Fatalf("current observed activity = %+v", in.Todo.Agents)
	}
	for i := 2; i < len(in.Todo.Agents); i++ {
		if in.Todo.Agents[i].ObservedActive {
			t.Fatalf("historical link %d inherited current activity: %+v", i, in.Todo.Agents[i])
		}
	}

	todoruntime.ObserveJourneyRuns(context.Background(), &in, func(context.Context, string, map[string]bool) ([]proto.Session, error) {
		return nil, errors.New("session read unavailable")
	})
	for _, agent := range in.Todo.Agents {
		if agent.ObservedActive {
			t.Fatalf("failed read fabricated active work: %+v", agent)
		}
	}
}

func TestCarriesWork(t *testing.T) {
	running := proto.Session{State: proto.StateWorking}
	stopped := proto.Session{State: proto.StateIdle}
	if !todoruntime.CarriesWork(running, true, false) || todoruntime.CarriesWork(stopped, true, false) || todoruntime.CarriesWork(running, false, false) || todoruntime.CarriesWork(running, true, true) {
		t.Fatal("worker must be active and making progress")
	}
}

func TestStartingWithoutProgressTimestamp(t *testing.T) {
	if !todoruntime.CarriesWork(proto.Session{Starting: true}, false, false) {
		t.Fatal("launch lost before first activity")
	}
}

func TestRecentlyActiveGrace(t *testing.T) {
	now := time.Now()
	const grace = 30 * time.Minute
	recent := proto.Session{State: proto.StateIdle, Status: proto.StatusDone, UpdatedAt: now.Add(-time.Minute)}
	stale := proto.Session{State: proto.StateIdle, Status: proto.StatusDone, UpdatedAt: now.Add(-grace)}
	if !todoruntime.CleanlyStopped(recent) || !todoruntime.RecentlyActive(recent, now, grace) {
		t.Fatal("recently stopped session should stay within grace")
	}
	if todoruntime.RecentlyActive(stale, now, grace) {
		t.Fatal("stale stopped session should not stay within grace")
	}
}

func TestAgentsListRowHeldAndCardLine(t *testing.T) {
	workingView := proto.Session{State: proto.StateNeedsYou}
	workingView.SetView(&agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseWorking})
	countedView := proto.Session{State: proto.StateNeedsYou}
	countedView.SetView(&agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseNeedsYou, Counted: true})
	silent := proto.Session{State: proto.StateIdle, TurnError: "silent", TurnErrorKind: proto.TurnErrorStopped}

	if !todoruntime.AgentsListRowHeld(proto.Session{State: proto.StateNeedsYou}, 1, false) {
		t.Fatal("expected held when pending cards exist and none belong to the user")
	}
	if todoruntime.AgentsListRowHeld(proto.Session{State: proto.StateNeedsYou}, 1, true) {
		t.Fatal("expected owner-wait when any pending card is not delegating")
	}
	if todoruntime.AgentsListRowHeld(proto.Session{State: proto.StateNeedsYou}, 0, false) {
		t.Fatal("expected terminal wait without cards or working view not to be marked held")
	}
	if !todoruntime.AgentsListRowHeld(workingView, 0, false) || todoruntime.AgentsListRowHeld(countedView, 0, false) {
		t.Fatal("expected uncounted working AgentView to mark row held and counted view not to")
	}
	if todoruntime.AgentsListRowHeld(silent, 1, false) {
		t.Fatal("expected silent row never to be rewritten as held")
	}
	if got := todoruntime.AgentsListLabel(workingView, true, textfmt.StateNames); got != "工作中（督办审核中）" {
		t.Fatalf("AgentsListLabel held = %q", got)
	}
	if got := todoruntime.AgentsListCardLine(true, "Bash"); got != "    由督办审核中（非等你）：Bash\n" {
		t.Fatalf("AgentsListCardLine delegating = %q", got)
	}
	if got := todoruntime.AgentsListCardLine(false, "Bash"); got != "    等你：Bash\n" {
		t.Fatalf("AgentsListCardLine owner = %q", got)
	}
}
