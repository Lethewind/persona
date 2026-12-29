package background

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/prompts"
)

type testHost struct{}

func (testHost) TaskFact(string) (TaskFact, bool) {
	return NewTaskFact(false, true, "", 0, time.Time{}), true
}
func (testHost) Logf(string, ...any) {}

func clockAt(at time.Time) func() time.Time { return func() time.Time { return at } }

func TestAuthBreakerTripFallbackSuppressAndRecover(t *testing.T) {
	now := time.Unix(200, 0)
	b := &Book{}
	b.Denied(clockAt(now), "task_review", "s1", testHost{})

	d := b.DecideWake(now, "bg", "todo-1", "sig", "main", false, testHost{})
	if fb := d.Fallback(); fb == nil || d.To() != "main" || fb.Tool() != "task_review" {
		t.Fatalf("first open decision should fall back to main: %+v", d)
	}
	d2 := b.DecideWake(now, "bg", "todo-1", "sig", "main", false, testHost{})
	if fb := d2.Fallback(); fb != nil || d2.To() != "" {
		t.Fatalf("second decision while alerted must suppress: %+v", d2)
	}
	// Progress resets the auth breaker and the signal passes through unchanged.
	b.Progress(b.RoundRef(), "task_review", "todo-1")
	d3 := b.DecideWake(now, "bg", "todo-1", "sig", "main", false, testHost{})
	if fb := d3.Fallback(); fb != nil || d3.To() != "bg" {
		t.Fatalf("after recovery the signal must pass: %+v", d3)
	}
}

func TestAllStoppedBreakerTripsAfterNoOpsAndRecovers(t *testing.T) {
	now := time.Unix(300, 0)
	b := &Book{}
	snap := map[string]Snapshot{"t1": NewSnapshot("k1", false, "", 0, time.Time{})}
	for i := 0; i < NoOpMax; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		b.DeliverRound(at, snap, Delivery{})
		b.TurnEnded(at, testHost{}, "", nil, false)
	}
	d := b.DecideWake(now.Add(time.Second), "bg", "t1", SignalAllStopped, "main", false, testHost{})
	if fb := d.Fallback(); fb == nil || d.To() != "main" || fb.Kind() != prompts.BreakerAllStopped {
		t.Fatalf("all-stopped breaker should fall back once: %+v", d)
	}
	b.Progress(b.RoundRef(), "task_review", "t1")
	if d := b.DecideWake(now.Add(time.Second), "bg", "t1", SignalAllStopped, "main", false, testHost{}); d.Fallback() != nil {
		t.Fatalf("progress must clear the all-stopped breaker: %+v", d)
	}
}

// A tool can outlive its round: the receipt then answers nothing, also while no newer round is open (#48547).
func TestReceiptOfAnEndedRoundChangesNothing(t *testing.T) {
	now := time.Unix(400, 0)
	b := &Book{}
	b.DeliverRound(now, map[string]Snapshot{"t1": NewSnapshot("k1", false, "", 0, time.Time{})}, Delivery{})
	ref := b.RoundRef()
	b.TurnEnded(now, testHost{}, "", nil, false)
	for _, tool := range []string{"supervision_finish", "task_review"} {
		b.Progress(ref, tool, "t1")
		if st := b.rounds.breaker.byTodo["t1"]; st == nil || st.noOps != 1 {
			t.Fatalf("a late %s cleared the ended round's no-op count: %+v", tool, st)
		}
	}
}

// Finishing with no round open is not progress on one, so the authorization backoff stays (#48547).
func TestFinishOutsideARoundKeepsTheAuthBackoff(t *testing.T) {
	now := time.Unix(500, 0)
	b := &Book{}
	b.Denied(clockAt(now), "task_review", "s1", testHost{})
	b.Progress(b.RoundRef(), "supervision_finish", "")
	if br := &b.rounds.breaker; br.authTrips != 1 || br.authUntil.IsZero() || br.lastDeniedTool != "task_review" {
		t.Fatalf("an idle finish cleared the authorization backoff: trips %d until %v tool %q", br.authTrips, br.authUntil, br.lastDeniedTool)
	}
}

// An independent review waits out the backoff: it never falls back to the main conversation, and the one fallback stays
// available to other work (#48845). The all_stopped backoff of its task holds only its all_stopped signal.
func TestAnIndependentReviewWaitsOutTheBackoff(t *testing.T) {
	now := time.Unix(600, 0)
	b := &Book{}
	for range NoOpMax {
		b.DeliverRound(now, map[string]Snapshot{"t1": NewSnapshot("k1", false, "", 0, time.Time{})}, Delivery{})
		b.TurnEnded(now, testHost{}, "", nil, false)
	}
	wake := func(at time.Time, kind string, independent bool) WakeDecision {
		return b.DecideWake(at, "bg", "t1", kind, "main", independent, testHost{})
	}
	held := func(at time.Time, kind string, until time.Time) {
		t.Helper()
		if d := wake(at, kind, true); d.To() != "" || d.Fallback() != nil || !d.HeldUntil().Equal(until) {
			t.Fatalf("%s at %v: %+v, want held until %v", kind, at, d, until)
		}
	}
	stopped := now.Add(BreakerBase)
	held(now, SignalAllStopped, stopped)
	if d := wake(now, "review", true); d.To() != "bg" || !d.HeldUntil().IsZero() {
		t.Fatalf("the task's stop backoff held its review: %+v", d)
	}
	b.Denied(clockAt(now.Add(time.Minute)), "task_review", "s1", testHost{})
	denied := now.Add(time.Minute + BreakerBase)
	held(now.Add(time.Minute), "review", denied)
	held(now.Add(time.Minute), SignalAllStopped, denied)
	if d := wake(now.Add(time.Minute), "review", false); d.To() != "main" || d.Fallback() == nil {
		t.Fatalf("a held review spent the fallback: %+v", d)
	}
	if d := wake(denied, "review", true); d.To() != "bg" || !d.HeldUntil().IsZero() {
		t.Fatalf("still held after the backoff: %+v", d)
	}
}

func TestLateProgressKeepsNewerBackoff(t *testing.T) {
	now := time.Unix(650, 0)
	until := now.Add(30 * time.Minute)
	for _, tc := range []struct {
		name     string
		endFirst bool
		denied   bool
	}{
		{name: "denied-before-end", denied: true},
		{name: "denied-after-end", denied: true, endFirst: true},
		{name: "same-task-no-op", endFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &Book{}
			host := testHost{}
			deliver := func() *supervisequeue.Receipt {
				receipt := &supervisequeue.Receipt{}
				d := NewDelivery("bg", receipt, false, func(time.Time) bool { return true }, nil)
				b.DeliverRound(now, map[string]Snapshot{"t1": {}}, d)
				return receipt
			}
			end := func(receipt *supervisequeue.Receipt) {
				b.TurnEnded(now, host, "bg", receipt, false)
			}
			old := deliver()
			b.Progress(b.RoundRef(), "task_scope", "t1")
			next := deliver()
			kind, fallback := SignalAllStopped, prompts.BreakerAllStopped
			if tc.denied {
				b.Denied(clockAt(now), "task_review", "bg", host)
				kind, fallback = "review", prompts.BreakerAuth
			}
			if tc.endFirst {
				end(next)
			}
			if !tc.denied {
				// The second no-op must still trip the task breaker.
				end(deliver())
			}
			br := &b.rounds.breaker
			if len(br.waiting) != 1 || br.waiting[0].delivery.receipt != old || !br.waiting[0].progressed {
				t.Fatal("missing the parked round with progress")
			}
			end(old)
			if len(br.waiting) != 0 {
				t.Fatal("the old receipt was not consumed")
			}
			at := now.Add(time.Second)
			wake := func(independent bool) WakeDecision {
				return b.DecideWake(at, "bg", "t1", kind, "main", independent, host)
			}
			if d := wake(true); d.To() != "" || d.Fallback() != nil || !d.HeldUntil().Equal(until) {
				t.Errorf("independent %s at %v: %+v, want held until %v", kind, at, d, until)
			}
			if tc.denied && (br.authTrips != 1 || !br.authUntil.Equal(until) || br.lastDeniedTool != "task_review") {
				t.Errorf("auth trips=%d until=%v tool=%q", br.authTrips, br.authUntil, br.lastDeniedTool)
			}
			if st := br.byTodo["t1"]; st == nil || st.trips != 1 || !st.trippedUntil.Equal(until) {
				t.Errorf("task backoff after late end: %+v, want one trip until %v", st, until)
			}
			if d := wake(false); d.To() != "main" || d.Fallback() == nil || d.Fallback().Kind() != fallback {
				t.Fatalf("first follow-up: %+v, want one %s fallback", d, fallback)
			}
			if !tc.endFirst {
				b.TurnEnded(at, host, "bg", next, false)
			}
			if d := wake(false); d.To() != "" || d.Fallback() != nil {
				t.Fatalf("second follow-up escaped suppression: %+v", d)
			}
			if tc.endFirst {
				b.Progress(b.RoundRef(), "task_scope", "t1")
			} else {
				at = until
			}
			if d := wake(true); d.To() != "bg" || d.Fallback() != nil || !d.HeldUntil().IsZero() {
				t.Fatalf("wake after recovery: %+v", d)
			}
		})
	}
}

// A denial can wait for the lock past the end of the backoff it was raised in. The time is read once the lock is held, so
// it backs off again instead of passing for a repeat inside the old window.
func TestADenialIsTimedUnderTheLock(t *testing.T) {
	now := time.Unix(700, 0)
	b := &Book{}
	b.Denied(clockAt(now), "task_review", "s1", testHost{})
	ended := b.rounds.breaker.authUntil
	reads := 0
	b.Denied(func() time.Time {
		reads++
		if b.rounds.mu.TryLock() {
			b.rounds.mu.Unlock()
			t.Error("the time was read before the lock was held")
		}
		return ended
	}, "agent_send", "s1", testHost{})
	if br := &b.rounds.breaker; reads != 1 || br.authTrips != 2 || !br.authUntil.Equal(ended.Add(backoff(2))) || br.lastDeniedTool != "agent_send" {
		t.Fatalf("after the window: %d clock reads, %d trips, until %v, tool %q", reads, br.authTrips, br.authUntil, br.lastDeniedTool)
	}
}
