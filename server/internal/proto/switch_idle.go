package proto

import "slices"

// BlocksPlannedSwitch uses the raw status. State can be absent before the
// manager derives it. Any supplied state must also be conclusively quiet.
func BlocksPlannedSwitch(s Session) bool {
	switch s.Status {
	case StatusIdle, StatusDone, StatusOffline:
	case StatusInterrupted:
		// The manager derives unknown from an interrupted row without an
		// explicit offline state. A fresh node check must agree with it.
		if s.State != StateOffline {
			return true
		}
	default:
		return true
	}
	switch s.State {
	case "", StateIdle, StateUnread, StateOffline:
	default:
		return true
	}
	if c := s.Compaction; c != nil && c.State != CompactionDone && c.State != CompactionFailed {
		return true
	}
	return s.SessionID == "" || s.Starting || s.BlocksSteer() || s.BackgroundWorking || s.BackgroundWaiting ||
		len(s.Background) != 0 || len(s.Queued) != 0 || slices.ContainsFunc(s.Workflows, workflowBlocksSwitch) ||
		slices.ContainsFunc(s.Subagents, func(a Subagent) bool { return a.Running })
}

// A workflow may outlive the foreground turn without a separate Background
// entry. Its summary and its individual agents must agree that it ended.
func workflowBlocksSwitch(w Workflow) bool {
	switch w.Status {
	case WorkflowCompleted, WorkflowFailed, WorkflowKilled:
	default:
		return true
	}
	return w.Running || w.AgentsRunning != 0 ||
		slices.ContainsFunc(w.PhaseStats, func(p WorkflowPhaseStats) bool { return p.Running != 0 }) ||
		slices.ContainsFunc(w.Agents, func(a WorkflowAgent) bool {
			return a.Running || a.Status == WorkflowAgentRunning || !a.Status.Valid()
		})
}
