package proto

import "slices"

// BlocksPlannedSwitch uses the raw status. State can be absent before the
// manager derives it. Any supplied state must also be conclusively quiet.
func BlocksPlannedSwitch(s Session) bool {
	switch s.Status {
	case StatusInterrupted:
		// The raw status is authoritative: its process has stopped. The UI
		// projects that stopped state as unknown. Still check every busy flag.
		if s.State == StateUnknown {
			s.State = ""
		}
	case StatusIdle, StatusDone, StatusOffline:
	default:
		return true
	}
	switch s.State {
	case "", StateIdle, StateUnread, StateOffline:
	default:
		return true
	}
	return s.SessionID == "" || s.Starting || s.BlocksSteer() || len(s.Background) != 0 || len(s.Queued) != 0 ||
		slices.ContainsFunc(s.Subagents, func(a Subagent) bool { return a.Running })
}
