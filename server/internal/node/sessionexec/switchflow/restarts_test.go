package switchflow

import (
	"errors"
	"io"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A restart that cannot go now is put off, longer each time; done or failed drops it; one picked too long ago goes.
func TestRestartsBackoff(t *testing.T) {
	var r Restarts
	now := time.Now()
	proc := NewProcess(4101, "linux:4101", "", 0)
	r.Set("x", proto.ModeBypass, now, proc)
	if r.Take("x", now, RestartMaxAge) != proto.ModeBypass {
		t.Fatal("not due")
	}
	if r.Take("x", now, RestartMaxAge) != "" {
		t.Fatal("taken twice")
	}
	r.Settle("x", proto.ModeBypass, ErrRestartLater, now)
	if r.Take("x", now.Add(RestartRetry-time.Millisecond), RestartMaxAge) != "" {
		t.Fatal("tried again before its retry")
	}
	if r.Take("x", now.Add(RestartRetry), RestartMaxAge) == "" {
		t.Fatal("not tried again after its retry")
	}
	r.Settle("x", proto.ModeBypass, ErrRestartLater, now)
	if r.Take("x", now.Add(RestartRetry), RestartMaxAge) != "" {
		t.Fatal("the second wait is not longer")
	}
	for range 10 {
		now = now.Add(RestartMaxRetry)
		r.Take("x", now, RestartMaxAge)
		r.Settle("x", proto.ModeBypass, ErrRestartLater, now)
	}
	if ticket := r.Ticket("x"); ticket.delay != RestartMaxRetry {
		t.Errorf("delay grew to %v", ticket.delay)
	}
	now = now.Add(RestartMaxRetry)
	r.Take("x", now, RestartMaxAge)
	r.Settle("x", proto.ModeBypass, errors.New("did not come up"), now)
	if r.Ticket("x").mode != "" {
		t.Error("a failed restart still waits")
	}
	r.Set("y", proto.ModeBypass, now.Add(-RestartMaxAge-time.Minute), proc)
	if r.Take("y", now, RestartMaxAge) != "" || r.Ticket("y").mode != "" {
		t.Errorf("a restart picked over %v ago still runs", RestartMaxAge)
	}
	// Picked again for another process (#10296): bound to that one, waiting from now.
	r.Set("z", proto.ModeBypass, now.Add(-time.Hour), proc)
	other := NewProcess(4202, "linux:4202", "", 0)
	r.Set("z", proto.ModeBypass, now, other)
	ticket := r.Ticket("z")
	if ticket.proc.pid != 4202 || ticket.proc.start != "linux:4202" {
		t.Errorf("a pick for another process kept the old one: %+v", ticket)
	}
	if !ticket.at.Equal(now) {
		t.Errorf("the replaced pick kept the old time: %+v", ticket)
	}
}

// A user's cancellation owns the withdrawn try: a no-op completion from it must not publish a done event.
func TestRestartsSettleRejectsAWithdrawnTry(t *testing.T) {
	var r Restarts
	now := time.Now()
	r.Set("x", proto.ModeBypass, now, NewProcess(4101, "linux:4101", "", 0))
	if r.Take("x", now, RestartMaxAge) == "" {
		t.Fatal("the restart was not taken")
	}
	r.Drop("x")
	if r.Settle("x", proto.ModeBypass, nil, now) {
		t.Fatal("a withdrawn restart claimed a completion")
	}
}

// A restart that did not work says how, in a code the apps put in words; one the node cannot name says nothing.
func TestRestartFailureReasons(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&rpc.Error{Code: proto.CodeSwitchNotStopped, Message: "the agent did not quit"}, proto.ModeRestartReasonNotStopped},
		{&rpc.Error{Code: proto.CodeSwitchFailed, Message: "did not come up"}, proto.ModeRestartReasonStartFailed},
		{&rpc.Error{Code: proto.CodeSwitchFailedStopped, Message: "it has stopped"}, proto.ModeRestartReasonStopped},
		{&rpc.Error{Code: proto.CodeClaudeNotLoggedIn, Message: "not signed in"}, proto.ModeRestartReasonClaudeNotLoggedIn},
		{&rpc.Error{Code: proto.CodeSwitchUnsupported, Message: "no"}, ""},
		{io.ErrUnexpectedEOF, ""},
	} {
		if got := RestartFailure(c.err); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}

// Which process a restart was picked for decides whether it still stands (#10296).
func TestRestartTicketGone(t *testing.T) {
	host := RestartTicket{mode: proto.ModeBypass, proc: NewProcess(4101, "a", "", 0)}
	foreign := RestartTicket{mode: proto.ModeBypass, proc: NewProcess(0, "", "w1:p1", 7)}
	for _, c := range []struct {
		name      string
		t         RestartTicket
		alive     bool
		pane      string
		hookPID   int
		hookStart string
		hookAlive bool
		want      string
	}{
		{"running", host, true, "", 4101, "a", true, ""},
		{"running, no hooks", host, true, "", 0, "", false, ""},
		{"exited", host, false, "", 0, "", false, proto.ModeRestartReasonProcessExited},
		{"resumed in another process", host, true, "", 4202, "b", true, proto.ModeRestartReasonProcessReplaced},
		{"the pid used again", host, true, "", 4101, "b", true, proto.ModeRestartReasonProcessReplaced},
		{"in a namespace of its own", foreign, false, "w1:p1", 0, "", false, ""},
		{"its pane is another's", foreign, false, "w1:p2", 0, "", false, proto.ModeRestartReasonProcessExited},
		{"left for a process of this machine", foreign, false, "w1:p1", 4202, "b", true, proto.ModeRestartReasonProcessReplaced},
		{"no process", RestartTicket{mode: proto.ModeBypass}, false, "", 0, "", false, proto.ModeRestartReasonProcessUnknown},
	} {
		if why, code := c.t.Gone(c.alive, c.pane, c.hookPID, c.hookStart, c.hookAlive); code != c.want || (why == "") != (code == "") {
			t.Errorf("%s: %q (%s), want %q", c.name, code, why, c.want)
		}
	}
}

func TestProcessIdentityAndRestartGoneCode(t *testing.T) {
	p := NewProcess(42, "start", "w1:p1", 7)
	if !p.Known() || p.PID() != 42 || p.Start() != "start" || p.Pane() != "w1:p1" || p.PanePID() != 7 {
		t.Fatalf("Process mismatch: %+v", p)
	}
	var empty Process
	if empty.Known() {
		t.Fatal("zero Process must be unknown")
	}
	gone := NewRestartGoneError("gone", "process_exited")
	if gone.Error() != "gone" || gone.Code() != "process_exited" {
		t.Fatalf("RestartGoneError mismatch: %+v", gone)
	}
}
