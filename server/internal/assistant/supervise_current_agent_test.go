//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A handed-over to-do keeps its earlier link. Supervision follows the Agent that took over when the earlier session
// is offline (#6483) or is a stale hostless unknown row.

func handedOver(now time.Time) Todo {
	return Todo{ID: "t", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 40}, Agents: []TodoAgent{
		{MachineID: "box", SessionID: "old", LinkedAt: now.Add(-20 * time.Hour)},
		{MachineID: "box", SessionID: "new", LinkedAt: now.Add(-2 * time.Hour)},
	}}
}

func TestSupersededAgents(t *testing.T) {
	now := time.Date(2026, 11, 13, 8, 0, 0, 0, time.UTC)
	todo := handedOver(now)
	offline := proto.Session{MachineID: "box", SessionID: "old", Status: proto.StatusOffline, State: proto.StateOffline}
	idle := proto.Session{MachineID: "box", SessionID: "new", Status: proto.StatusIdle, State: proto.StateIdle}
	oldUnknown := proto.Session{MachineID: "box", SessionID: "old", SourceKind: proto.SourceRuntime,
		Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: now.Add(-15 * time.Hour)}
	withUnknown := func(edit func(*proto.Session)) []proto.Session {
		c := oldUnknown
		edit(&c)
		return []proto.Session{c, idle}
	}
	latest := todo.Agents[1].LinkedAt
	newOffline := idle
	newOffline.Status, newOffline.State = proto.StatusOffline, proto.StateOffline
	oldIdle := offline
	oldIdle.Status, oldIdle.State = proto.StatusIdle, proto.StateIdle
	laterUnknown := oldUnknown
	laterUnknown.SessionID = "later"
	withLaterUnknown := handedOver(now)
	withLaterUnknown.Agents = append(withLaterUnknown.Agents, TodoAgent{MachineID: "box", SessionID: "later", LinkedAt: now})
	released := handedOver(now)
	at := now
	released.Agents[1].ReleasedAt = &at
	lone := Todo{ID: "t", Agents: todo.Agents[:1]}
	for _, c := range []struct {
		name   string
		todo   Todo
		agents []proto.Session
		want   string
	}{
		{"old offline, new listed", todo, []proto.Session{offline, idle}, "old"},
		{"old no longer listed, new listed", todo, []proto.Session{idle}, "old"},
		{"both offline: no takeover to follow", todo, []proto.Session{offline, newOffline}, ""},
		{"old still live: two agents", todo, []proto.Session{oldIdle, idle}, ""},
		{"the later one released", released, []proto.Session{offline, idle}, ""},
		{"a lone offline agent", lone, []proto.Session{offline}, ""},
		{"a lone unknown runtime agent", lone, []proto.Session{oldUnknown}, ""},
		{"unknown runtime last updated before takeover", todo, []proto.Session{oldUnknown, idle}, "old"},
		{"unknown runtime last updated at takeover", todo, withUnknown(func(c *proto.Session) { c.UpdatedAt = latest }), "old"},
		{"unknown runtime updated after takeover", todo, withUnknown(func(c *proto.Session) { c.UpdatedAt = latest.Add(time.Second) }), ""},
		{"unknown runtime without a state", todo, withUnknown(func(c *proto.Session) { c.State = "" }), "old"},
		{"unknown runtime with a working state", todo, withUnknown(func(c *proto.Session) { c.State = proto.StateWorking }), ""},
		{"unknown runtime with a host", todo, withUnknown(func(c *proto.Session) { c.Host = "herdr" }), ""},
		{"unknown runtime with a pane", todo, withUnknown(func(c *proto.Session) { c.PaneID = "pane-1" }), ""},
		{"unknown runtime starting", todo, withUnknown(func(c *proto.Session) { c.Starting = true }), ""},
		{"unknown runtime with a pending interaction", todo, withUnknown(func(c *proto.Session) { c.PendingInteractions = 1 }), ""},
		{"unknown runtime with background work", todo, withUnknown(func(c *proto.Session) {
			c.Background = []proto.BackgroundTask{{Kind: "shell"}}
		}), ""},
		{"hostless unknown joined after a live agent", withLaterUnknown, []proto.Session{oldIdle, newOffline, laterUnknown}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for k := range supersededAgents(c.todo, c.agents) {
				got = append(got, k[1])
			}
			if strings.Join(got, ",") != c.want {
				t.Errorf("superseded %v, want %q", got, c.want)
			}
		})
	}
	failSupervisionIf(t, taskAgentsSettled(lone, []proto.Session{oldUnknown}), "a lone unknown runtime agent settles without transcript evidence")
}

func TestHandedOverAgentDoesNotHoldTheTaskOrStall(t *testing.T) {
	now := time.Date(2026, 11, 13, 8, 0, 0, 0, time.UTC)
	todo := handedOver(now)
	old := proto.Session{MachineID: "box", SessionID: "old", Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: now.Add(-15 * time.Hour)}
	stopped := proto.Session{MachineID: "box", SessionID: "new", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: now.Add(-time.Minute)}
	failSupervisionIf(t, !taskAgentsSettled(todo, []proto.Session{old, stopped}), "the current agent stopped, but the to-do does not settle because of the agent it was handed over from")
	working := stopped
	working.Status, working.State = proto.StatusWorking, proto.StateWorking
	failSupervisionIf(t, taskAgentsSettled(todo, []proto.Session{old, working}), "settled while the current agent works")
	if got := watchSignals(todo, []proto.Session{old, stopped}, now); len(got) != 0 {
		t.Fatalf("signals from the agent it was handed over from: %+v", got)
	}
	// Unchanged for a lone offline agent: it is still the task's agent, and its silence is told.
	lone := Todo{ID: "t", Supervision: todo.Supervision, Agents: todo.Agents[:1]}
	if got := watchSignals(lone, []proto.Session{old}, now); len(got) != 1 || got[0].Kind != sigStalled {
		t.Fatalf("a lone offline agent: %+v", got)
	}
	failSupervisionIf(t, taskAgentsSettled(lone, []proto.Session{old}), "a lone offline agent settles")
}

// End to end: the agent that took the task over stops with the work unfinished; the supervisor hears it stopped short,
// although the offline agent it took over from is still linked.
func TestTakeoverStopTellsTheSupervisor(t *testing.T) {
	fastJudgeRetry(t)
	s, f, todo := newSupervisedService(t)
	f.pageTurns = true
	f.judge = `{"verdict":"not_done","reason":"还剩两项没查"}`
	ctx := context.Background()
	requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "box", "s2", "接手", "/code/app", "codex"))
	waitFor(t, "the second link", func() bool { return len(todoNow(s, todo.ID).Agents) == 2 })
	old := proto.Session{MachineID: "box", SessionID: "s1", Cwd: "/code/app", Status: proto.StatusOffline, State: proto.StateOffline,
		UpdatedAt: time.Now().Add(-15 * time.Hour)}
	turn := func(status, state, last string) {
		f.setSessions("box", old, proto.Session{MachineID: "box", SessionID: "s2", Cwd: "/code/app", Agent: "codex", Status: status,
			State: state, LastText: last, UpdatedAt: time.Now()})
	}
	f.setItems(text("assistant", "查了一半，没有全部解决。"))
	turn(proto.StatusWorking, proto.StateWorking, "")
	s.taskWorking(ctx, "box", "s2", startRow{})
	turn(proto.StatusDone, proto.StateUnread, "查了一半，没有全部解决。")
	s.taskTurnEnded(ctx, "box", "s2")
	waitFor(t, "the stopped-short message", func() bool { return len(f.notices()) == 1 })
	if n := entryLine(f.notices()[0]); !strings.Contains(n, "没做完") {
		t.Fatalf("message:\n%s", n)
	}
}

func TestStaleUnknownTakeoverStopTellsTheSupervisor(t *testing.T) {
	for _, path := range []string{"turn end event", "supervision sweep"} {
		t.Run(path, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.ownModels = true // The supervisor gets the stopped turn even without a completion judge configured.
			f.pageTurns = true
			f.settings = &Settings{Main: "conv1"}
			f.known["conv1"] = true
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			s := newStorelessService(t, f)
			shortSupervise(t, s)
			ctx := t.Context()
			todo, err := s.createTaskTodo(ctx, "Review the example change", "Check both cases.", "conv1", "", "")
			requireSupervisionOK(t, err)
			requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, "conv1", []string{"Both cases checked"}, 30))
			requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "box", "s1", "", "/code/app", "codex"))
			old := proto.Session{MachineID: "box", SessionID: "s1", Cwd: "/code/app", SourceKind: proto.SourceRuntime,
				Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: todoNow(s, todo.ID).Agents[0].LinkedAt}
			requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "box", "s2", "", "/code/app", "codex"))
			working := turnRow(proto.StatusWorking, 1, "")
			working.SessionID = "s2"
			f.setSessions("box", old, working)
			s.taskWorking(ctx, "box", "s2", startRow{})
			if path == "supervision sweep" {
				sweeps(t, s, todo.ID, 1) // The ledger is kept before the transcript's turn ends.
			}
			const reply = "I checked the first case. The second is still open."
			f.setItems(turnPage("takeover", reply, true)...)
			stopped := turnRow(proto.StatusDone, 2, reply)
			stopped.SessionID = "s2"
			f.setSessions("box", old, stopped)
			if path == "supervision sweep" {
				sweeps(t, s, todo.ID, 1)
			} else {
				s.taskTurnEnded(ctx, "box", "s2")
			}
			if got := recoveryReceipts(t, s, todo.ID); len(got) != 1 || got[0].SessionID != "s2" || got[0].State != "done" {
				t.Fatalf("receipts = %+v, want one finished turn from s2", got)
			}
			waitFor(t, "the supervision notice", func() bool { return len(f.notices()) == 1 })
			if n := entryLine(f.notices()[0]); !strings.Contains(n, todo.ID) || !strings.Contains(n, "signal="+sigUnjudged) {
				t.Fatalf("expected the supervisor to hear of the stopped turn, got %q", n)
			}
		})
	}
}
