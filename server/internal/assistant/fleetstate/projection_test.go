package fleetstate_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentState(t *testing.T) {
	now := time.Now()
	cases := []struct {
		s    proto.Session
		seen time.Time
		want string
	}{
		{proto.Session{Status: proto.StatusBlocked}, time.Time{}, proto.StateNeedsYou},
		{proto.Session{Status: proto.StatusWorking, PendingInteractions: 1}, time.Time{}, proto.StateNeedsYou},
		{proto.Session{Status: proto.StatusWorking}, time.Time{}, proto.StateWorking},
		{proto.Session{Status: proto.StatusDone, UpdatedAt: now}, time.Time{}, proto.StateUnread},
		{proto.Session{Status: proto.StatusDone, UpdatedAt: now}, now.Add(-time.Minute), proto.StateUnread},
		{proto.Session{Status: proto.StatusDone, UpdatedAt: now}, now.Add(time.Second), proto.StateIdle},
		{proto.Session{Status: proto.StatusDone, Archived: true, UpdatedAt: now}, time.Time{}, proto.StateIdle},
		{proto.Session{Status: proto.StatusIdle, UpdatedAt: now}, time.Time{}, proto.StateIdle},
		{proto.Session{Status: proto.StatusOffline}, time.Time{}, proto.StateOffline},
		{proto.Session{Status: proto.StatusUnknown}, time.Time{}, proto.StateUnknown},
		{proto.Session{Status: proto.StatusInterrupted}, time.Time{}, proto.StateUnknown},
		{proto.Session{Status: proto.StatusInterrupted, State: proto.StateOffline}, time.Time{}, proto.StateOffline},
		{proto.Session{Status: proto.StatusInterrupted, State: proto.StateNeedsYou}, time.Time{}, proto.StateNeedsYou},
		{proto.Session{Status: proto.StatusInterrupted, State: proto.StateWorking}, time.Time{}, proto.StateWorking},
		{proto.Session{Status: proto.StatusInterrupted, State: proto.StateUnknown}, time.Time{}, proto.StateUnknown},
		{proto.Session{Status: proto.StatusInterrupted, State: "future"}, time.Time{}, proto.StateUnknown},
		{proto.Session{Status: proto.StatusInterrupted, PendingInteractions: 1}, time.Time{}, proto.StateNeedsYou},
		{proto.Session{Status: proto.StatusInterrupted, Subagents: []proto.Subagent{{Running: true}}}, time.Time{}, proto.StateWorking},
		{proto.Session{Status: proto.StatusInterrupted, Starting: true}, time.Time{}, proto.StateWorking},
	}
	for i, c := range cases {
		if got := fleetstate.AgentState(c.s, c.seen); got != c.want {
			t.Errorf("case %d: %s, want %s", i, got, c.want)
		}
	}
}

// A turn that ended with background commands or subagents still running is working (#2228), including for assistant
// conversations so they do not appear plainly idle while background work runs; needs-you and offline keep their state,
// and a subagent that finished is no background work.
func TestBackgroundDaemons(t *testing.T) {
	s := proto.Session{Background: []proto.BackgroundTask{{Kind: "monitor", Daemon: true}, {Kind: "shell", Daemon: true}}}
	for _, host := range []string{proto.StateIdle, proto.StateUnread} {
		if state, bg := fleetstate.StateWithBackground(host, s); state != host || bg {
			t.Fatalf("daemon changed %s to %s (background %v)", host, state, bg)
		}
	}
	s.Background = append(s.Background, proto.BackgroundTask{Kind: "shell"})
	s.State, s.BackgroundWorking = fleetstate.StateWithBackground(proto.StateIdle, s)
	s.BackgroundWaiting = true
	if s.State != proto.StateWorking || !fleetstate.BackgroundWaiting(s) {
		t.Fatal("daemon hid a waiting command")
	}
	s.BackgroundWaiting, s.BackgroundStalledSince = false, 1
	if state, bg := fleetstate.StateWithBackground(proto.StateUnread, s); state != proto.StateUnread || bg {
		t.Fatal("daemon kept a stalled command working")
	}
}

func TestBackgroundState(t *testing.T) {
	shell := []proto.BackgroundTask{{ID: "b1", Kind: "shell"}}
	running := []proto.Subagent{{ID: "a1", Running: true}}
	cases := []struct {
		name  string
		state string
		s     proto.Session
		want  string
	}{
		{"unread with a background command", proto.StateUnread, proto.Session{Background: shell}, proto.StateWorking},
		{"seen with a background command", proto.StateIdle, proto.Session{Background: shell}, proto.StateWorking},
		{"unknown with a subagent running", proto.StateUnknown, proto.Session{Subagents: running}, proto.StateWorking},
		{"a finished subagent", proto.StateIdle, proto.Session{Subagents: []proto.Subagent{{ID: "a1"}}}, proto.StateIdle},
		{"nothing in the background", proto.StateUnread, proto.Session{}, proto.StateUnread},
		{"needs you first", proto.StateNeedsYou, proto.Session{Background: shell}, proto.StateNeedsYou},
		{"offline", proto.StateOffline, proto.Session{Background: shell}, proto.StateOffline},
		{"the assistant's own tasks", proto.StateIdle, proto.Session{Assistant: true, Background: shell, Subagents: running}, proto.StateWorking},
		// #2935: a turn that ended to wait for its workflow's notification is not done.
		{"unread with a workflow running", proto.StateUnread, proto.Session{Workflows: []proto.Workflow{{TaskID: "w1",
			Status: proto.WorkflowRunning, Running: true}}}, proto.StateWorking},
		{"a workflow that ended", proto.StateUnread, proto.Session{Workflows: []proto.Workflow{{TaskID: "w1",
			Status: proto.WorkflowCompleted}}}, proto.StateUnread},
		{"a stalled workflow", proto.StateIdle, proto.Session{Workflows: []proto.Workflow{{TaskID: "w1",
			Status: proto.WorkflowStalled}}}, proto.StateIdle},
		{"a Monitor watching", proto.StateUnread, proto.Session{Background: []proto.BackgroundTask{{ID: "b2", Kind: "monitor"}}},
			proto.StateWorking},
	}
	for _, c := range cases {
		if got := fleetstate.BackgroundState(c.state, c.s); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		// background_working: working only because of the background
		if got, bg := fleetstate.StateWithBackground(c.state, c.s); bg != (got == proto.StateWorking && c.state != proto.StateWorking) {
			t.Errorf("%s: background_working %v", c.name, bg)
		}
	}
	if _, bg := fleetstate.StateWithBackground(proto.StateWorking, proto.Session{Background: shell}); bg {
		t.Error("a turn still running with background work is plain working")
	}
	if st, bg := fleetstate.StateWithBackground(proto.StateUnread, proto.Session{Workflows: []proto.Workflow{{TaskID: "w", Running: true}}}); st != proto.StateWorking || !bg {
		t.Errorf("a turn waiting for its workflow: %s %v", st, bg)
	}
}

// Waiting in the background (#6045): working only because of background commands that the node found only waiting;
// a running subagent or workflow, or a turn that goes on, is work.
func TestBackgroundWaiting(t *testing.T) {
	shell := []proto.BackgroundTask{{ID: "b1", Kind: "shell"}}
	for _, c := range []struct {
		name  string
		state string // the agent's own state, before the background
		s     proto.Session
		want  bool
	}{
		{"its background commands only wait", proto.StateIdle, proto.Session{Background: shell, BackgroundWaiting: true}, true},
		{"they work", proto.StateIdle, proto.Session{Background: shell}, false},
		{"its turn goes on", proto.StateWorking, proto.Session{Background: shell, BackgroundWaiting: true}, false},
		{"a subagent runs too", proto.StateUnread, proto.Session{Background: shell, BackgroundWaiting: true,
			Subagents: []proto.Subagent{{ID: "a1", Running: true}}}, false},
		{"a workflow runs too", proto.StateUnread, proto.Session{Background: shell, BackgroundWaiting: true,
			Workflows: []proto.Workflow{{TaskID: "w", Running: true}}}, false},
		{"needs you comes first", proto.StateNeedsYou, proto.Session{Background: shell, BackgroundWaiting: true}, false},
	} {
		s := c.s
		s.State, s.BackgroundWorking = fleetstate.StateWithBackground(c.state, s)
		if got := fleetstate.BackgroundWaiting(s); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		if got := fleetstate.BackgroundWaiting(s); got && s.State != proto.StateWorking {
			t.Errorf("%s: waiting in the background is a working state for older apps, got %s", c.name, s.State)
		}
	}
}

// An OpenCode session whose foreground turn ended (done or idle) while background shell jobs remain running projects
// to working with background_working=true, and settles back once those shells move to background_ended (#32087).
func TestOpencodeBackgroundShellProjection(t *testing.T) {
	now := time.Now().UTC()
	endedAt := now.Add(-time.Minute)
	running := []proto.BackgroundTask{{
		ID:          "sh_run_1",
		Kind:        proto.BackgroundTaskKindShell,
		Description: "Run integration tests",
		Command:     "npm test",
		StartedAt:   now.Add(-5 * time.Minute),
	}}
	for _, tc := range []struct {
		name      string
		status    string
		wantIdle  string
		withShell bool
	}{
		{"done turn with running shell", proto.StatusDone, proto.StateUnread, true},
		{"idle turn with running shell", proto.StatusIdle, proto.StateIdle, true},
		{"done turn after shell ended", proto.StatusDone, proto.StateUnread, false},
		{"idle turn after shell ended", proto.StatusIdle, proto.StateIdle, false},
	} {
		sess := proto.Session{
			Agent:     "opencode",
			SessionID: "ses_oc_bg",
			Status:    tc.status,
			UpdatedAt: now,
		}
		if tc.withShell {
			sess.Background = running
		} else {
			sess.SetBackgroundEnded([]proto.BackgroundTask{{
				ID:        "sh_run_1",
				Kind:      proto.BackgroundTaskKindShell,
				Status:    proto.BackgroundTaskStatusCompleted,
				StartedAt: now.Add(-5 * time.Minute),
				EndedAt:   &endedAt,
			}})
		}
		hostState := fleetstate.AgentState(sess, time.Time{})
		state, bgWorking := fleetstate.StateWithBackground(hostState, sess)
		if tc.withShell {
			if state != proto.StateWorking || !bgWorking {
				t.Errorf("%s: got state=%q background_working=%v, want working/true", tc.name, state, bgWorking)
			}
		} else {
			if state != tc.wantIdle || bgWorking {
				t.Errorf("%s: got state=%q background_working=%v, want %s/false", tc.name, state, bgWorking, tc.wantIdle)
			}
		}
	}
}

func TestInterruptedProjectionCannotClearUnknownSwitchEvidence(t *testing.T) {
	for _, tc := range []struct {
		source  string
		blocked bool
	}{
		{"", true}, {proto.StateOffline, false}, {proto.StateUnknown, true}, {"future", true}, {proto.StateNeedsYou, true}, {proto.StateWorking, true},
	} {
		s := proto.Session{SessionID: "example", Status: proto.StatusInterrupted, State: tc.source}
		s.State = fleetstate.AgentState(s, time.Time{})
		if proto.BlocksPlannedSwitch(s) != tc.blocked {
			t.Errorf("source=%q projected=%q expected blocked=%v", tc.source, s.State, tc.blocked)
		}
	}
}

// Older clients have no Session.view. Only the original interrupted/unknown
// pair preserves their restart action on a row with no host-supplied state.
func TestInterruptedWirePreservesLegacyRestart(t *testing.T) {
	s := proto.Session{SessionID: "s", Status: proto.StatusInterrupted}
	s.State = fleetstate.AgentState(s, time.Time{})
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var legacy struct{ Status, State string }
	if err := json.Unmarshal(b, &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Status != "interrupted" || legacy.State != "unknown" {
		t.Fatalf("legacy restart fields changed: %+v", legacy)
	}
	if !proto.BlocksPlannedSwitch(s) {
		t.Fatal("a legacy unknown must not authorize maintenance")
	}
}
