package screencard

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestScreenEligibilityAfterExit(t *testing.T) {
	waiting := proto.Session{Status: proto.StatusBlocked, Agent: "claude", PaneID: "pane"}
	for _, tc := range []struct {
		name string
		edit func(*proto.Session)
		want bool
	}{
		{"live terminal", func(*proto.Session) {}, true},
		{"offline", func(s *proto.Session) { s.Status = proto.StatusOffline }, false},
		{"archived", func(s *proto.Session) { s.Archived = true }, false},
		{"stale blocked pane after exit", func(s *proto.Session) {
			s.Capabilities = &proto.SessionCapabilities{Terminal: true, StopCause: proto.StopExit}
		}, false},
		{"pane-less held message", func(s *proto.Session) { s.PaneID, s.SourceKind = "", "external" }, true},
		{"unknown stop cause", func(s *proto.Session) {
			s.Capabilities = &proto.SessionCapabilities{Terminal: true, StopCause: "future"}
		}, true},
		{"live input after a stop", func(s *proto.Session) {
			s.Capabilities = &proto.SessionCapabilities{Send: true, Terminal: true, StopCause: proto.StopExit}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := waiting
			tc.edit(&s)
			if got := CanProbe(s); got != tc.want {
				t.Fatalf("eligible = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestStaleTaskWaitKeepsNewAndLiveWork(t *testing.T) {
	done := time.Now()
	now := done.Add(time.Hour)
	row := proto.Session{Status: proto.StatusBlocked, UpdatedAt: done.Add(-time.Minute)}
	for _, status := range []string{proto.StatusBlocked, proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted} {
		row.Status = status
		if !StaleTaskWait(row, done, now, time.Minute) {
			t.Fatalf("an old inactive screen in %s survived the task's grace period", status)
		}
	}
	row.Status = proto.StatusBlocked
	if StaleTaskWait(row, done, done.Add(-time.Second), time.Minute) || StaleTaskWait(row, time.Time{}, now, time.Minute) {
		t.Fatal("clock rollback or missing task closure removed a screen")
	}
	for _, edit := range []func(*proto.Session){
		func(s *proto.Session) { s.UpdatedAt = done.Add(time.Nanosecond) },
		func(s *proto.Session) { s.Starting = true },
		func(s *proto.Session) { s.State = proto.StateWorking },
		func(s *proto.Session) { s.BackgroundWaiting = true },
		func(s *proto.Session) { s.Subagents = []proto.Subagent{{Running: true}} },
		func(s *proto.Session) { s.Queued = []string{"next turn"} },
		func(s *proto.Session) { s.Ports = []proto.Port{{}} },
	} {
		s := row
		edit(&s)
		if StaleTaskWait(s, done, now, time.Minute) {
			t.Fatalf("withdrew an active or newer terminal wait: %+v", s)
		}
	}
}

func TestActiveTaskSibling(t *testing.T) {
	current := proto.Session{MachineID: "m1", SessionID: "s1"}
	peers := []TaskPeer{NewTaskPeer("closed", "m1", "s1"), NewTaskPeer("closed", "m1", "s2")}
	sameMachine := func(a, b string) bool { return a == b }
	for _, tc := range []struct {
		name   string
		status string
		want   bool
	}{
		{"working", proto.StatusWorking, true},
		{"waiting", proto.StatusBlocked, true},
		{"unknown", proto.StatusUnknown, true},
		{"idle", proto.StatusIdle, false},
		{"done", proto.StatusDone, false},
		{"offline", proto.StatusOffline, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(machine, session string) (proto.Session, bool) {
				return proto.Session{MachineID: machine, SessionID: session, Status: tc.status}, true
			}
			if got := ActiveTaskSibling(peers, current, sameMachine, lookup); got != tc.want {
				t.Fatalf("active sibling = %t, want %t", got, tc.want)
			}
		})
	}
	lookup := func(machine, session string) (proto.Session, bool) {
		return proto.Session{MachineID: machine, SessionID: session, Status: proto.StatusWorking}, true
	}
	unrelated := []TaskPeer{peers[0], NewTaskPeer("other", "m1", "s3")}
	if ActiveTaskSibling(unrelated, current, sameMachine, lookup) {
		t.Fatal("an active agent of another task held this screen")
	}
}
