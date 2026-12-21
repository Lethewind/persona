//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func custodyNames(levels []custodyadapt.Record) []string {
	out := make([]string, 0, len(levels))
	for _, l := range levels {
		name := l.Kind + ":" + l.Session
		if l.Machine != "" {
			name = l.Kind + ":" + l.Machine + "/" + l.Session
		}
		out = append(out, name)
	}
	return out
}

func TestCustodyChainClimbsToMainThroughTheSpaceLead(t *testing.T) {
	s, ctx := custodyWorld(t), t.Context()
	lead, _ := s.spaceSupervisorOf(ctx, "trip")
	dir, _ := s.activeSupervisor(ctx, "writing")
	track, _ := s.trackEntryOf(ctx, "trip")
	if !lead.IsSpace() || !dir.IsDirection() || !s.supervisionRoleOf(ctx, lead.ID).IsLeader() ||
		!s.canGovern(ctx, lead.ID, supervisionstore.NewTarget("trip", "research", "")) || wireTrack(track).Supervisor == nil || string(wireTrack(track).Supervisor.ConversationID) != lead.ID ||
		!slices.Equal(s.supervisionChainAbove(ctx, "research"), []string{"research", "lead", "main"}) {
		t.Fatal("in-memory supervisor projection", lead, dir)
	}
	for _, tc := range []struct {
		agent string
		want  []string
	}{
		{"by-main", []string{"main:main"}},
		{"by-research", []string{"session:research", "lead:lead", "main:main"}},
		{"helper", []string{"agent:box/by-research", "session:research", "lead:lead", "main:main"}},
		{"by-lead", []string{"lead:lead", "main:main"}},
		{"by-loner", []string{"session:loner", "main:main"}},
		{"by-writing", []string{"session:writing", "lead:lead", "main:main"}}, // a to-do's agent: its supervisor
		{"started-by-hand", nil},
	} {
		if got := custodyNames(s.custodyLevels(ctx, "box", tc.agent)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: chain %v, want %v", tc.agent, got, tc.want)
		}
	}
}

// A conversation covers only the agents it started itself; the space's lead covers every
// conversation's and every agent in its space; main covers everything.
func TestCustodyCoversTheDispatcherTheSpaceLeadAndMain(t *testing.T) {
	s, ctx := custodyWorld(t), t.Context()
	for _, tc := range []struct {
		name, callerMachine, caller, agent string
		want                               bool
	}{
		{"the dispatching conversation", "", "research", "by-research", true},
		{"the dispatching conversation over its agent's helper", "", "research", "helper", true},
		{"the helper's parent agent", "box", "by-research", "helper", true},
		{"the space lead over a member's agent", "", "lead", "by-research", true},
		{"the space lead over a to-do's agent", "", "lead", "by-writing", true},
		{"another member of the space", "", "writing", "by-research", false},
		{"a member over the lead's own agent", "", "research", "by-lead", false},
		{"the space lead over a conversation in no space", "", "lead", "by-loner", false},
		{"main over any agent", "", "main", "by-research", true},
		{"main over an agent no record names", "", "main", "started-by-hand", true},
		{"a conversation over an agent no record names", "", "research", "started-by-hand", false},
	} {
		if got := s.custodyCovers(ctx, tc.callerMachine, tc.caller, "box", tc.agent); got != tc.want {
			t.Errorf("%s: covers %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A to-do's agents follow its supervisor: a move to the space's lead moves the chain without a custody write.
func TestCustodyFollowsATodosSupervisorMove(t *testing.T) {
	s, ctx := custodyWorld(t), t.Context()
	s.todos.mu.Lock()
	s.todos.todos["todo_w"].Supervision.Supervisor = "lead"
	s.todos.mu.Unlock()
	if got, want := custodyNames(s.custodyLevels(ctx, "box", "by-writing")), []string{"lead:lead", "main:main"}; !slices.Equal(got, want) {
		t.Errorf("chain %v, want %v", got, want)
	}
	if s.custodyCovers(ctx, "", "writing", "box", "by-writing") {
		t.Error("the conversation that gave the task away still covers its agent")
	}
}

// Every launch path's record and a to-do link also write the custody table; a stored record is read before the older
// ones, and a to-do's agent still answers to the to-do's supervisor.
func TestCustodyIsRecordedBesideEveryLaunchRecord(t *testing.T) {
	database := todoTestDB(t)
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, database)
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "research", Assistant: true})
	ctx := context.Background()
	s.recordSubagentLink("box", "by-research", "server", "research", proto.SubagentOriginDispatch)
	s.recordSubagentLink("box", "helper", "box", "by-research", proto.SubagentOriginSpawned)
	s.recordA2ASubagent(&a2aTask{A2ARow: db.A2ARow{ID: "task_1", TargetMachine: "box", TargetSession: "by-main",
		SourceMachine: "server", SourceSession: "main"}, TaskBody: a2aBody{Launch: &a2aLaunch{}}})
	for _, tc := range []struct {
		agent, kind, parentMachine, parent, origin, task string
	}{
		{"by-research", db.CustodyParentConversation, "server", "research", proto.SubagentOriginDispatch, ""},
		{"helper", db.CustodyParentAgent, "box", "by-research", proto.SubagentOriginSpawned, ""},
		{"by-main", db.CustodyParentConversation, "server", "main", proto.SubagentOriginA2A, "task_1"},
	} {
		got, err := database.Custody(ctx, "box", tc.agent)
		if err != nil || got == nil || got.ParentKind != tc.kind || got.ParentMachine != tc.parentMachine ||
			got.ParentSession != tc.parent || got.Origin != tc.origin || got.A2ATaskID != tc.task {
			t.Errorf("%s: stored %+v, %v", tc.agent, got, err)
		}
	}
	// A stored record wins over the subagent index: a transfer names the new parent.
	if err := database.PutCustody(ctx, db.CustodyRow{ChildMachine: "box", ChildSession: "by-research",
		ParentKind: db.CustodyParentConversation, ParentSession: "main"}); err != nil {
		t.Fatal(err)
	}
	if got, want := custodyNames(s.custodyLevels(ctx, "box", "helper")), []string{"agent:box/by-research", "main:main"}; !slices.Equal(got, want) {
		t.Errorf("chain after the transfer %v, want %v", got, want)
	}
}
