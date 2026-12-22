package proto

import "testing"

func TestBlocksPlannedSwitch(t *testing.T) {
	for _, tc := range []struct {
		status, state string
		busy          bool
	}{
		{StatusIdle, "", false}, {StatusDone, StateUnread, false}, {StatusOffline, StateOffline, false},
		{StatusUnknown, StateIdle, true}, {StatusIdle, StateUnknown, true}, {StatusDone, StateWorking, true},
		{StatusWorking, StateIdle, true}, {StatusBlocked, "", true}, {"", "", true}, {"future", "", true},
		{StatusIdle, "future", true}, {StatusInterrupted, StateOffline, false},
		{StatusInterrupted, "", true}, {StatusInterrupted, StateIdle, true}, {StatusInterrupted, StateUnread, true},
		{StatusInterrupted, StateUnknown, true}, {StatusInterrupted, StateNeedsYou, true},
	} {
		if BlocksPlannedSwitch(Session{SessionID: "s", Status: tc.status, State: tc.state}) != tc.busy {
			t.Errorf("status %q state %q", tc.status, tc.state)
		}
	}
	for _, s := range []Session{{Starting: true}, {Queued: []string{"pending"}}, {PendingInteractions: 1},
		{BackgroundWorking: true}, {BackgroundWaiting: true},
		{Workflows: []Workflow{{Running: true, Status: WorkflowCompleted}}}, {Workflows: []Workflow{{Status: WorkflowRunning}}},
		{Workflows: []Workflow{{Status: WorkflowCompleted, AgentsRunning: 1}}}, {Workflows: []Workflow{{Status: "future"}}},
		{Subagents: []Subagent{{Running: true}}}, {Background: []BackgroundTask{{ID: "task"}}}} {
		s.SessionID = "s"
		s.Status, s.State = StatusInterrupted, StateOffline
		if !BlocksPlannedSwitch(s) {
			t.Fatal("stopped projection hid active work")
		}
		s.Status, s.State = StatusIdle, ""
		if !BlocksPlannedSwitch(s) {
			t.Fatal("secondary activity invisible")
		}
	}
}

func TestPlannedSwitchRequiresWorkflowToEnd(t *testing.T) {
	for _, tc := range []struct {
		flow  Workflow
		block bool
	}{
		{Workflow{Status: WorkflowCompleted, Agents: []WorkflowAgent{{Status: WorkflowAgentDone}}}, false},
		{Workflow{Status: WorkflowKilled}, false},
		{Workflow{Status: WorkflowFailed}, false},
		{Workflow{Status: WorkflowStalled}, true},
		{Workflow{Status: WorkflowFailed, PhaseStats: []WorkflowPhaseStats{{Running: 1}}}, true},
		{Workflow{Status: WorkflowCompleted, Agents: []WorkflowAgent{{Status: WorkflowAgentRunning}}}, true},
		{Workflow{Status: WorkflowCompleted, Agents: []WorkflowAgent{{Status: WorkflowAgentDone, Running: true}}}, true},
		{Workflow{Status: WorkflowCompleted, Agents: []WorkflowAgent{{Status: "future"}}}, true},
	} {
		if BlocksPlannedSwitch(Session{SessionID: "s", Status: StatusInterrupted, State: StateOffline, Workflows: []Workflow{tc.flow}}) != tc.block {
			t.Errorf("workflow %+v, want block=%t", tc.flow, tc.block)
		}
	}
}

func TestPlannedSwitchRequiresKnownCompactionResult(t *testing.T) {
	for _, state := range []string{"", "future", CompactionRunning, CompactionDone, CompactionFailed} {
		s := Session{SessionID: "s", Status: StatusInterrupted, State: StateOffline, Compaction: &Compaction{State: state}}
		if BlocksPlannedSwitch(s) != (state != CompactionDone && state != CompactionFailed) {
			t.Errorf("compaction %q", state)
		}
	}
}
