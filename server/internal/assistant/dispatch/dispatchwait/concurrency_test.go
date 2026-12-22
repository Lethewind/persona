package dispatchwait

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// TestConcurrentResumesExactlyOneWake hammers the same open wait from many callbacks and sweep replays; the
// CAS transition must authorize exactly one wake even when all calls carry different event ids.
func TestConcurrentResumesExactlyOneWake(t *testing.T) {
	r := &fakeReader{obs: Observation{Value: "open"}}
	s, _, _ := newTestService(t, r)
	req := baseRequest()
	reg, err := s.Register(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	const n = 32
	var wg sync.WaitGroup
	var mu sync.Mutex
	wakes := 0
	errs := make([]error, 0)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ev := Event{
				Key: reg.Key, Generation: 1, SourceEventID: EventID("cb-" + itoa(i)),
				Observation: Observation{Cursor: "c", Value: "merged"},
			}
			rr, err := s.Resume(context.Background(), ev)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if rr.Woke {
				wakes++
			}
		}(i)
	}
	close(start)
	wg.Wait()
	for _, e := range errs {
		t.Fatalf("concurrent resume error: %v", e)
	}
	if wakes != 1 {
		t.Fatalf("wakes = %d, want exactly 1 under concurrency", wakes)
	}
}

// TestReadFaultKeepsWaitOpen proves an unavailable observation source is not judged as a failed condition and the
// wait can still wake on a later good read.
func TestReadFaultKeepsWaitOpen(t *testing.T) {
	r := &fakeReader{err: errors.New("source unavailable")}
	s, st, _ := newTestService(t, r)
	req := baseRequest()
	reg, err := s.Register(context.Background(), req)
	if err != nil || reg.State != "waiting" {
		t.Fatalf("register with read fault = %+v err=%v, want waiting", reg, err)
	}
	rec, _ := st.Load(context.Background(), reg.Key)
	if rec.LastFault == "" {
		t.Fatal("read fault should be recorded as health evidence")
	}
	if rec.Outcome != OutcomeOpen {
		t.Fatalf("read fault must not terminate the wait, outcome=%s", rec.Outcome)
	}
	// Source recovers; a sweep recovery wakes.
	r.err = nil
	r.obs = Observation{Cursor: "c-2", Value: "merged"}
	wakes, err := s.Recover(context.Background())
	if err != nil || len(wakes) != 1 {
		t.Fatalf("recovery after fault = %d wakes err=%v", len(wakes), err)
	}
}

// TestDuplicateRegistrationReturnsGuidance verifies a repeated Register of the same logical wait is idempotent
// and carries the end-turn guidance code rather than creating a second record.
func TestDuplicateRegistrationReturnsGuidance(t *testing.T) {
	r := &fakeReader{obs: Observation{Value: "open"}}
	s, st, _ := newTestService(t, r)
	req := baseRequest()
	first, err := s.Register(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Register(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if second.State != "already_waiting" || second.Code != CodeAlreadyWaiting {
		t.Fatalf("duplicate register = %+v, want already_waiting guidance", second)
	}
	if first.Key != second.Key || first.WaitID != second.WaitID {
		t.Fatal("duplicate registration must resolve to the same wait")
	}
	if got := len(st.All()); got != 1 {
		t.Fatalf("store records = %d, want exactly 1", got)
	}
	if GuidanceFor(second.Code) == "" {
		t.Fatal("every guidance code needs a nonempty hub-facing instruction")
	}
}

// TestExpiredRecoveryWithoutDeadlineSweep covers Recover expiring past-deadline records.
func TestExpiredRecoveryWithoutDeadlineSweep(t *testing.T) {
	cl := &clock{t: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
	st := NewMemoryStore()
	s, _ := New(st, WithReader(&fakeReader{obs: Observation{Value: "pending"}}), WithClock(cl.now))
	req := baseRequest()
	reg, _ := s.Register(context.Background(), req)
	cl.t = req.Deadline.Add(time.Second)
	wakes, err := s.Recover(context.Background())
	if err != nil || len(wakes) != 0 {
		t.Fatalf("expired recover = %d wakes err=%v", len(wakes), err)
	}
	rec, _ := st.Load(context.Background(), reg.Key)
	if rec.Outcome != OutcomeTimeout {
		t.Fatalf("outcome=%s want timeout", rec.Outcome)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	n := len(b)
	for i > 0 {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
	}
	return string(b[n:])
}
