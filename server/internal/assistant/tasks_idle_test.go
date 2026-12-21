//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func assertFakeRetired(t *testing.T, f *fakeHub, want ...string) {
	t.Helper()
	if got := f.retires(); !slices.Equal(got, want) {
		t.Fatalf("retired %v, want %v", got, want)
	}
}
func idleCloseable(c proto.Session, since, now time.Time, idle time.Duration, openTask bool, taskTouched time.Time) bool {
	return idleclose.Closeable(c, since, now, idle, 0, idleclose.NewTaskProtection(openTask, taskTouched, false)).ShouldClose()
}
func TestIdleAgentIsClosed(t *testing.T) {
	ctx := context.Background()
	s, f := newTaskService(t)
	todo := startedTask(t, s, f)
	free, taskAgent := idleAgent(time.Now().Add(-48*time.Hour)), idleAgent(time.Now().Add(-48*time.Hour))
	free.SessionID, free.PaneID = "free", "w2:p1"
	taskAgent.Work = &proto.WorkState{Phase: proto.WorkDone}
	f.setSessions("box", taskAgent, free)
	refused, seen := taskCloseRefused{}, idleSeen{idlePrimed("box"): time.Now()}
	s.closeIdleAgents(ctx, refused, nil, seen)
	assertFakeRetired(t, f)
	if len(seen) != 3 {
		t.Fatalf("seen %v", seen)
	}
	for k := range seen {
		seen[k] = time.Now().Add(-13 * time.Hour)
	}
	s.closeIdleAgents(ctx, refused, nil, seen)
	assertFakeRetired(t, f, "free")
	if a := todoNow(s, todo.ID).Agents; len(a) != 1 || a[0].ReleasedAt != nil {
		t.Fatalf("the todo lost its agent: %+v", a)
	}
	off := 0
	setSettings(t, s, func(v *Settings) { v.IdleCloseHours = &off })
	seen[[2]string{"box", "free"}] = time.Now().Add(-100 * time.Hour)
	s.closeIdleAgents(ctx, refused, nil, seen)
	assertFakeRetired(t, f, "free")
}

func TestIdleClockSurvivesAHubRestart(t *testing.T) {
	ctx := context.Background()
	s, f := newTaskService(t)
	still := idleAgent(time.Now().Add(-13 * time.Hour))
	still.SessionID, still.PaneID = "still", "w2:p1"
	f.setSessions("box", still)
	refused, seen := taskCloseRefused{}, idleSeen{}
	s.closeIdleAgents(ctx, refused, nil, seen)
	if got := f.retires(); len(got) != 1 || got[0] != "still" {
		t.Fatalf("after a restart retired %v, want [still]", got)
	}
	resumed := idleAgent(time.Now().Add(-13 * time.Hour))
	resumed.SessionID, resumed.PaneID = "resumed", "w3:p1"
	f.setSessions("box", resumed)
	s.closeIdleAgents(ctx, refused, nil, seen)
	if got, since := f.retires(), seen[[2]string{"box", "resumed"}]; len(got) != 1 || time.Since(since) > time.Minute {
		t.Fatalf("resumed retired=%v since=%v", got, since)
	}
}

func TestIdleClockRestartsWhenBusyWorkEnds(t *testing.T) {
	ctx, start, s, f := context.Background(), time.Now(), (*Service)(nil), (*fakeHub)(nil)
	s, f = newTaskService(t)
	clock, old := start, start.Add(-2*time.Hour)
	s.taskActivity.now = func() time.Time { return clock }
	row, key := idleAgent(old), [2]string{"box", "busy-a"}
	row.SessionID, row.Status, row.State, row.Background = "busy-a", proto.StatusDone, proto.StateWorking, []proto.BackgroundTask{{}}
	f.setSessions("box", row)
	seen := idleSeen{key: old, idlePrimed("box"): start}
	s.closeIdleAgents(ctx, taskCloseRefused{}, nil, seen)
	assertFakeRetired(t, f)
	row.State, row.Background, row.Work = proto.StateIdle, nil, &proto.WorkState{Phase: proto.WorkDone}
	f.setSessions("box", row)
	clock = start.Add(time.Minute)
	s.closeIdleAgents(ctx, taskCloseRefused{}, nil, seen)
	assertFakeRetired(t, f)
	clock = start.Add(31 * time.Minute)
	s.closeIdleAgents(ctx, taskCloseRefused{}, nil, seen)
	assertFakeRetired(t, f, "busy-a")
}

func TestDoneCloseOpenTodoGateRefusesUnsafeSessions(t *testing.T) {
	for _, tc := range []struct {
		name, state     string
		second, missing bool
		reviews         []TaskReview
	}{
		{name: "active open todo"},
		{name: "second active open todo", state: reviewParked, second: true, reviews: []TaskReview{{Verdict: reviewParked, Until: time.Now().Add(time.Hour), WaitingOn: parkExternalEvent}}},
		{name: "user acceptance", state: reviewUserCheck, reviews: []TaskReview{{Verdict: reviewUserCheck, UserCheck: true}}},
		{name: "missing todo row", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newTaskService(t)
			todo, now, key := startedTask(t, s, f), time.Now(), [2]string{"box", "s1"}
			s.todos.mu.Lock()
			td := s.todos.todos[todo.ID]
			td.UpdatedAt, td.Supervision = now, nil
			if tc.state != "" {
				td.Supervision = &Supervision{State: tc.state, Reviews: tc.reviews}
			}
			if tc.missing {
				delete(s.todos.todos, todo.ID)
				s.todos.activeBySession[key] = "missing-todo"
			}
			s.todos.mu.Unlock()
			if tc.second {
				putTodo(s, Todo{ID: "second-open", Origin: "conv1", UpdatedAt: now, Agents: []TodoAgent{{MachineID: "box", SessionID: "s1"}}})
				s.todos.mu.Lock()
				s.todos.activeBySession[key] = todo.ID
				s.todos.mu.Unlock()
			}
			row := idleAgent(now.Add(-2 * time.Hour))
			row.Status, row.State, row.Work = proto.StatusDone, proto.StateIdle, &proto.WorkState{Phase: proto.WorkDone}
			f.setSessions("box", row)
			s.closeIdleAgents(t.Context(), taskCloseRefused{}, nil, idleSeen{key: now.Add(-2 * time.Hour), idlePrimed("box"): now})
			assertFakeRetired(t, f)
			if !tc.missing {
				s.orphanWatch(t.Context(), now.Add(time.Minute))
				if o, ok := s.orphanOf(todo.ID); ok {
					t.Fatalf("the still-running Agent was reported as an orphan: %+v", o)
				}
			}
		})
	}
}

func TestDoneCloseOnParkedTodoLeavesNoOrphan(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	s, f := newTaskService(t)
	todo, old, key := startedTask(t, s, f), now.Add(-13*time.Hour), [2]string{"box", "session-a"}
	s.todos.mu.Lock()
	td := s.todos.todos[todo.ID]
	td.Agents[0].SessionID = "session-a"
	delete(s.todos.activeBySession, [2]string{"box", "s1"})
	s.todos.activeBySession[key] = todo.ID
	td.Origin, td.Phase, td.DoneAt = "conv1", assistantwire.TaskPhaseDone, nil
	td.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Until: now.Add(time.Hour)}
	td.Supervision = &Supervision{State: reviewParked, Reviews: []TaskReview{{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), WaitingOn: parkExternalEvent}}}
	s.todos.mu.Unlock()
	if got := s.doneTaskAgents(); len(got) != 0 {
		t.Fatalf("phase=done with done_at=null was treated as completed: %+v", got)
	}
	open, touched, userCheck := s.openTaskOf(key)
	row := idleAgent(old)
	row.Status, row.State, row.SessionID, row.Work = proto.StatusIdle, proto.StateIdle, "session-a", &proto.WorkState{Phase: proto.WorkDone}
	if !open || userCheck || idleCloseable(row, old, now, 12*time.Hour, open, touched) {
		t.Fatal("the 13h-idle session lost the recent open-to-do protection")
	}
	f.setSessions("box", row)
	s.closeIdleAgents(ctx, taskCloseRefused{}, nil, idleSeen{key: old, idlePrimed("box"): now})
	assertFakeRetired(t, f, "session-a")
	if cur, ok := s.openTodoOfAgent("box", "session-a"); !ok || cur.ID != todo.ID {
		t.Fatalf("retirement cut the resume link: todo=%q active=%v", todo.ID, ok)
	}
	row.Status, row.PaneID = proto.StatusOffline, ""
	row.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
	f.setSessions("box", row)
	s.orphanWatch(ctx, now.Add(3*time.Minute))
	cur, _ := s.openTodoOfAgent("box", "session-a")
	if o, ok := s.orphanOf(todo.ID); ok {
		t.Fatalf("orphan watch recorded a false orphan: %+v", o)
	}
	if sig, ok := s.orphanSignal(cur); ok {
		t.Fatalf("false orphan could wake the supervisor and repeat dispatch: %+v", sig)
	}
	resumingNode(f)
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "session-a", "text": "Continue", "resume": true, "resume_why": "reuse transcript"}); err != nil {
		t.Fatalf("resume after parked completion close: %v", err)
	}
	if calls := startCalls(f); len(calls) == 0 || calls[len(calls)-1]["resume_session_id"] != "session-a" {
		t.Fatalf("resume did not reuse session-a: %+v", calls)
	}
}

func TestIdleCloseRetiresNonPaneRuntimesAndProtectsUnsafeSessions(t *testing.T) {
	now, idleAt := time.Now(), time.Now().Add(-13*time.Hour)
	s, f := newTaskService(t)
	s.taskActivity.now = func() time.Time { return now }
	held, doneWork := []proto.UndeliveredMessage{{ID: "u1", Text: "wait", State: proto.UndeliveredWaiting}}, func(r *proto.Session) { r.Work = &proto.WorkState{Phase: proto.WorkDone} }
	mk := func(id, ag string, at time.Time, rev bool, fn func(*proto.Session)) proto.Session {
		r := proto.Session{SessionID: id, Agent: ag, SourceKind: proto.SourceRuntime, Status: proto.StatusDone, StartedByPersona: true, UpdatedAt: at, Rev: 7, Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Close: proto.Bool(true), ReversibleClose: rev}}
		if fn != nil {
			fn(&r)
		}
		return r
	}
	rows := []proto.Session{
		mk("desktop-agy-done", "antigravity-desktop", now.Add(-45*time.Minute), true, doneWork), mk("agy-acp-irrev", "agy", idleAt, false, doneWork),
		mk("desktop-agy-intr", "antigravity-desktop", idleAt, true, func(r *proto.Session) { r.Status = proto.StatusInterrupted }),
		mk("desktop-agy-fpin", "antigravity-desktop", idleAt, true, func(r *proto.Session) { r.SetAliases([]string{"agy-alias-pin"}) }),
		mk("desktop-agy-held", "antigravity-desktop", idleAt, true, func(r *proto.Session) { r.Undelivered = &held }),
		mk("desktop-agy-todo", "antigravity-desktop", idleAt, true, doneWork),
	}
	for _, id := range []string{"desktop-agy-idle", "desktop-agy-main", "desktop-agy-sup", "desktop-agy-cpin", "desktop-agy-miss"} {
		rows = append(rows, mk(id, "antigravity-desktop", idleAt, true, nil))
	}
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID, v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "desktop-agy-main", "box", "desktop-agy-sup", "box"
		v.PinnedConversations = []assistantwire.ConversationPin{{MachineID: "box", ConversationID: "desktop-agy-cpin"}}
	})
	s.agentPrefs().SetPins(assistantwire.Pins{Sessions: []string{"box/agy-alias-pin"}})
	putTodo(s, Todo{ID: "todo-open", Origin: "conv1", UpdatedAt: now, Agents: []TodoAgent{{MachineID: "box", SessionID: "desktop-agy-todo"}}})
	s.todos.mu.Lock()
	s.todos.activeBySession[[2]string{"box", "desktop-agy-miss"}] = "missing-todo-id"
	s.todos.mu.Unlock()
	var guardedIDs []string
	f.answerNode(deviceSessionRetireGuarded, func(_ string, raw json.RawMessage) (any, error) {
		var in map[string]any
		_ = json.Unmarshal(raw, &in)
		guardedIDs = append(guardedIDs, in["session_id"].(string))
		return map[string]any{"closed": true, "guard_verified": true}, nil
	})
	f.setSessions("box", rows...)
	s.closeIdleAgents(t.Context(), taskCloseRefused{}, nil, idleSeen{})
	if slices.Sort(guardedIDs); !slices.Equal(guardedIDs, []string{"desktop-agy-done", "desktop-agy-idle"}) || len(f.retires()) != 0 {
		t.Fatalf("runtime idle close: retire_guarded=%v stop_if_idle=%v", guardedIDs, f.retires())
	}
}
