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
		{StatusIdle, "future", true}, {StatusInterrupted, StateUnknown, false}, {StatusInterrupted, StateNeedsYou, true},
	} {
		if BlocksPlannedSwitch(Session{SessionID: "s", Status: tc.status, State: tc.state}) != tc.busy {
			t.Errorf("status %q state %q", tc.status, tc.state)
		}
	}
	for _, s := range []Session{{Starting: true}, {Queued: []string{"pending"}}, {PendingInteractions: 1},
		{Subagents: []Subagent{{Running: true}}}, {Background: []BackgroundTask{{ID: "task"}}}} {
		s.SessionID = "s"
		s.Status, s.State = StatusInterrupted, StateUnknown
		if !BlocksPlannedSwitch(s) {
			t.Fatal("stopped projection hid active work")
		}
		s.Status, s.State = StatusIdle, ""
		if !BlocksPlannedSwitch(s) {
			t.Fatal("secondary activity invisible")
		}
	}
}
