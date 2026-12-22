package runtimeextras

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func boolPtr(v bool) *bool { return &v }

func row(status string, queued []string, caps *proto.SessionCapabilities) proto.Session {
	if caps == nil {
		caps = &proto.SessionCapabilities{QueueSendNow: boolPtr(true)}
	}
	return proto.Session{SessionID: "agy-11111111-2222-4333-8444-555555555555", Status: status, Queued: queued, Capabilities: caps}
}

func TestEvaluateGate(t *testing.T) {
	q := []string{"queued"}
	cases := []struct {
		name  string
		s     proto.Session
		cause proto.StopCause
		want  bool
	}{
		{"idle queued send-now", row(proto.StatusIdle, q, nil), "", true},
		{"done queued send-now", row(proto.StatusDone, q, nil), "", true},
		{"no queue", row(proto.StatusIdle, nil, nil), "", false},
		{"working", row(proto.StatusWorking, q, nil), "", false},
		{"blocked", row(proto.StatusBlocked, q, nil), "", false},
		{"missing cap", row(proto.StatusIdle, q, &proto.SessionCapabilities{}), "", false},
		{"cap false", row(proto.StatusIdle, q, &proto.SessionCapabilities{QueueSendNow: boolPtr(false)}), "", false},
		{"cap user stop", row(proto.StatusOffline, q, &proto.SessionCapabilities{QueueSendNow: boolPtr(true), StopCause: proto.StopUser}), "", false},
		{"state user stop", row(proto.StatusIdle, q, nil), proto.StopUser, false},
		{"state exit stop", row(proto.StatusIdle, q, nil), proto.StopExit, false},
		{"pending interaction", func() proto.Session {
			s := row(proto.StatusIdle, q, nil)
			s.PendingInteractions = 1
			return s
		}(), "", false},
		{"needs you", func() proto.Session {
			s := row(proto.StatusIdle, q, nil)
			s.State = proto.StateNeedsYou
			return s
		}(), "", false},
		{"inbox origin", func() proto.Session {
			s := row(proto.StatusIdle, q, nil)
			s.Origin = "inbox"
			return s
		}(), "", false},
		{"archived", func() proto.Session {
			s := row(proto.StatusIdle, q, nil)
			s.Archived = true
			return s
		}(), "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Evaluate(tc.s, tc.cause); got != tc.want {
				t.Fatalf("Evaluate = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestErrorCodeClassification(t *testing.T) {
	if !Retryable("busy") || !Retryable("agy_prompt_busy") || !Retryable("runtime_away") {
		t.Fatal("transient codes must be retryable")
	}
	if Retryable("queue_changed") || Retryable("echo_unconfirmed") || Retryable("") {
		t.Fatal("review/drift codes must not be retryable")
	}
	if !Settled("") || !Settled("nothing_queued") || !Settled("no_sendable_head") {
		t.Fatal("gone-queue codes must settle")
	}
	if Settled("queue_changed") {
		t.Fatal("review barrier is not settled")
	}
	if got := RPCCode(&rpc.Error{Code: "queue_changed"}); got != "queue_changed" {
		t.Fatalf("ErrorCode = %q", got)
	}
	if got := RPCCode(errors.New("plain")); got != "" {
		t.Fatalf("plain error code = %q", got)
	}
}

type fakeSender struct {
	codes []string
	calls int
}

func (f *fakeSender) send(_ string) error {
	i := f.calls
	f.calls++
	if i >= len(f.codes) {
		return nil
	}
	if f.codes[i] == "" {
		return nil
	}
	return &rpc.Error{Code: f.codes[i]}
}

// newSyncTracker builds a tracker whose retry loop runs inline, so each Observe
// returns only after the attempt chain settles; no timing-based waiting.
func newSyncTracker() *Tracker {
	tr := &Tracker{
		opts: resumeOptions{maxAttempts: 3, backoff: []time.Duration{time.Nanosecond, time.Nanosecond}},
		m:    map[string]*state{},
	}
	tr.start = tr.drive
	tr.wait = func(time.Duration) {}
	return tr
}

func TestObserveSendsOnceAndDedupes(t *testing.T) {
	tr := newSyncTracker()
	sender := &fakeSender{codes: []string{""}}
	s := row(proto.StatusDone, []string{"queued"}, nil)
	tr.Observe(7, []proto.Session{s}, nil, sender.send)
	tr.Observe(7, []proto.Session{s}, nil, sender.send)
	if sender.calls != 1 {
		t.Fatalf("send calls = %d, want exactly 1", sender.calls)
	}
	if !tr.BlockingDone(7, s.SessionID) {
		t.Fatal("entry must be done after the successful send")
	}
}

func (t *Tracker) BlockingDone(serial int, id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.m[Key(serial, id)]
	return st != nil && st.done
}

func TestObserveRetriesTransientBusyAndParksReview(t *testing.T) {
	tr := newSyncTracker()
	sender := &fakeSender{codes: []string{"busy", "", ""}}
	s := row(proto.StatusDone, []string{"queued"}, nil)
	tr.Observe(1, []proto.Session{s}, nil, sender.send)
	if sender.calls != 2 {
		t.Fatalf("send calls = %d, want busy then success (2)", sender.calls)
	}
	if !tr.BlockingDone(1, s.SessionID) {
		t.Fatal("transient busy followed by success must settle done")
	}

	review := newSyncTracker()
	reviewSender := &fakeSender{codes: []string{"queue_changed"}}
	review.Observe(2, []proto.Session{s}, nil, reviewSender.send)
	if reviewSender.calls != 1 {
		t.Fatalf("review gate retried %d times", reviewSender.calls)
	}
	if !review.Blocked(2, s.SessionID) {
		t.Fatal("review gate must be marked blocked")
	}
}

func TestForgetSerial(t *testing.T) {
	tr := newSyncTracker()
	sender := &fakeSender{codes: []string{""}}
	s := row(proto.StatusDone, []string{"queued"}, nil)
	tr.Observe(9, []proto.Session{s}, nil, sender.send)
	tr.ForgetSerial(9)
	if tr.Attempts(9, s.SessionID) != 0 {
		t.Fatal("ForgetSerial must drop the connection's state")
	}
}
