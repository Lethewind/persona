package noderecovery

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCutOff(t *testing.T) {
	interrupted := func(cause proto.StopCause, caps bool) proto.Session {
		s := proto.Session{Status: proto.StatusInterrupted}
		if caps {
			s.Capabilities = &proto.SessionCapabilities{StopCause: cause}
		}
		return s
	}
	for _, c := range []struct {
		name             string
		rebooted, listed bool
		session          proto.Session
		want             bool
	}{
		{"no reboot", false, true, interrupted(proto.StopRestart, true), false},
		{"no reboot, not listed", false, false, proto.Session{}, false},
		{"not listed again yet", true, false, proto.Session{}, true},
		{"stopped by the restart", true, true, interrupted(proto.StopRestart, true), true},
		{"stop cause unknown", true, true, interrupted(proto.StopUnknown, false), true},
		{"stopped by the user", true, true, interrupted(proto.StopUser, true), false},
		{"idle, not interrupted", true, true, proto.Session{Status: proto.StatusIdle}, false},
	} {
		if got := CutOff(c.rebooted, c.listed, c.session); got != c.want {
			t.Errorf("%s: CutOff = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestReportQueued(t *testing.T) {
	r := NewReport(false)
	r.Queued("running unit tests")
	r.Queued("rebasing branch")
	want := []string{
		"running unit tests (wake queued behind the current turn; delivery not confirmed — do not send it again)",
		"rebasing branch (wake queued behind the current turn; delivery not confirmed — do not send it again)",
	}
	got := r.QueuedNotes()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("QueuedNotes = %q, want %q", got, want)
	}
	if r.NeedsSignal() {
		t.Fatal("queued wakes alone need no signal")
	}
}

func TestReportDetail(t *testing.T) {
	const (
		header    = "computer back after 20m"
		resumable = "; these Agents were interrupted by the reboot, not closed by the user or for being idle; " +
			"they can be resumed with agent_send resume: true"
	)
	restarted := proto.Session{Status: proto.StatusInterrupted, Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart}}
	userStopped := proto.Session{Status: proto.StatusInterrupted, Capabilities: &proto.SessionCapabilities{StopCause: proto.StopUser}}
	for _, c := range []struct {
		name     string
		rebooted bool
		notes    func(r *Report)
		want     string
		cut      bool
	}{
		{"every Agent cut off and listed", true, func(r *Report) {
			r.NotWoken("compile", "interrupted", nil, true, restarted)
			r.NotWoken("test", "interrupted", nil, true, restarted)
		}, header + "; affected step: compile (interrupted); test (interrupted)" + resumable, true},
		{"one not listed again yet", true, func(r *Report) {
			r.NotWoken("compile", "interrupted", nil, true, restarted)
			r.NotWoken("test", "missing", nil, false, proto.Session{})
		}, header + "; affected step: compile (interrupted); test (missing)" + resumable + " (a missing one only once its computer lists it again)", true},
		{"one stopped otherwise", true, func(r *Report) {
			r.NotWoken("compile", "interrupted", nil, true, restarted)
			r.NotWoken("test", "stopped", nil, true, userStopped)
		}, header + "; affected step: compile (interrupted); test (stopped)", false},
		{"a failed wake", true, func(r *Report) { r.WakeFailed("sync", errors.New("pane busy")) },
			header + "; affected step: sync (auto-wake failed: pane busy)", false},
		{"a failed freeze is not the reboot's doing", true, func(r *Report) {
			r.NotWoken("compile", "interrupted", errors.New("interrupt rpc timeout"), true, restarted)
		}, header + "; affected step: compile (freeze failed before resume (interrupt rpc timeout); interrupted)", false},
		{"no reboot", false, func(r *Report) { r.NotWoken("compile", "interrupted", nil, true, restarted) },
			header + "; affected step: compile (interrupted)", false},
		{"a queued wake beside one cut off", true, func(r *Report) {
			r.Queued("rebase")
			r.NotWoken("compile", "interrupted", nil, true, restarted)
		}, header + "; affected step: compile (interrupted); rebase (wake queued behind the current turn; delivery not confirmed — do not send it again)" + resumable, true},
	} {
		r := NewReport(c.rebooted)
		c.notes(r)
		if !r.NeedsSignal() {
			t.Errorf("%s: an Agent the sweep could not resume needs a signal", c.name)
		}
		if got, cut := r.Detail(header); got != c.want || cut != c.cut {
			t.Errorf("%s: Detail = %q, %v; want %q, %v", c.name, got, cut, c.want, c.cut)
		}
	}
}
