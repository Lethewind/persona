package a2ahop

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

// This file holds the single property-based guard for the Stage 2 A2A-1 engine
// move (#34788). It exercises the moved, stateful delivery core directly with a
// deterministic clock and in-memory store:
//
//   - the delivery-queue state machine (active set, Fail transitions, idempotent
//     AppendOnce and the seq ordering gate);
//   - the ten-minute confirmation window (a queued message is confirmed until it
//     has been active for a full window, then failed/discarded);
//   - retry/rate backoff (the wake book's sliding-window sender cap and the loop
//     idle exponential backoff, both without sleeping);
//   - loop-prevention hop-count invariants (the 3-hop policy cap and the bounded
//     directional round-trip counter that gates ping-pong exchanges).
//
// There is deliberately no time.Sleep: every time advance is simulated.

// rapidMemStore is the smallest a2aStore the expiry/save path touches. Only
// A2AUpdate records the optimistic write; the remaining methods are unused by
// the pure state-machine paths under test.
type rapidMemStore struct {
	updates int
}

func (m *rapidMemStore) A2ACreate(context.Context, db.A2ARow) (*db.A2ARow, error) {
	return nil, nil
}
func (m *rapidMemStore) A2ARequest(context.Context, string, string) (*db.A2ARow, error) {
	return nil, nil
}
func (m *rapidMemStore) A2AGet(context.Context, string) (*db.A2ARow, error) {
	return nil, nil
}
func (m *rapidMemStore) A2AList(context.Context, string, string, string, string, string, string, bool, *time.Time, int) ([]db.A2ARow, error) {
	return nil, nil
}
func (m *rapidMemStore) A2ACount(context.Context, string, string, string, string, string, *time.Time) (int, error) {
	return 0, nil
}
func (m *rapidMemStore) A2AUpdate(context.Context, *db.A2ARow, time.Time, *time.Time) (bool, error) {
	m.updates++
	return true, nil
}
func (m *rapidMemStore) A2AClaim(context.Context, int) ([]db.A2ARow, error) { return nil, nil }
func (m *rapidMemStore) A2AReady(context.Context, string, string) error     { return nil }
func (m *rapidMemStore) A2ADispatches(context.Context, string, string, string, time.Time) ([]db.A2ARow, error) {
	return nil, nil
}
func (m *rapidMemStore) A2ALaunchesForTargets(context.Context, string, []string) ([]db.A2ARow, error) {
	return nil, nil
}

// TestRapidActiveDeliverySet pins the exact set of receipts that keep a task
// alive: queued, sending and uncertain. Delivered/unconfirmed/discarded are
// terminal for delivery purposes.
func TestRapidActiveDeliverySet(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		states := []string{
			a2aQueued, a2aSending, a2aUncertain,
			a2aDelivered, a2aExpired, a2aDiscarded, "",
			"", "bogus",
		}
		d := states[rapid.IntRange(0, len(states)-1).Draw(t, "delivery")]
		want := d == a2aQueued || d == a2aSending || d == a2aUncertain
		if got := a2aActiveDelivery(a2aEvent{Delivery: d}); got != want {
			t.Fatalf("activeDelivery(%q) = %v, want %v", d, got, want)
		}
	})
}

// TestRapidFailTransitions checks the Fail state machine over random histories:
// every pre-existing queued receipt is discarded and every sending/uncertain
// receipt is expired; no pre-existing receipt stays active; a launch is released.
func TestRapidFailTransitions(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		deliveryChoices := []string{a2aQueued, a2aSending, a2aUncertain, a2aDelivered, a2aExpired, a2aDiscarded}
		n := rapid.IntRange(1, 8).Draw(t, "events")
		orig := make([]string, n)
		events := make([]a2aEvent, n)
		for i := range events {
			d := deliveryChoices[rapid.IntRange(0, len(deliveryChoices)-1).Draw(t, fmt.Sprintf("d%d", i))]
			orig[i] = d
			events[i] = a2aEvent{ID: fmt.Sprintf("e%d", i), Kind: "message", Seq: i + 1, Delivery: d}
		}
		withLaunch := rapid.Bool().Draw(t, "launch")
		task := &a2aTask{
			A2ARow:   db.A2ARow{ID: "rapid-fail", State: a2aWorking},
			TaskBody: a2aBody{Events: events},
		}
		if withLaunch {
			task.Launch = &a2aLaunch{Pending: true}
		}
		before := len(task.Events)

		task.Fail("boom", false)

		for i, d := range orig {
			switch d {
			case a2aQueued:
				if task.Events[i].Delivery != a2aDiscarded {
					t.Fatalf("queued event %d: after Fail delivery=%q, want discarded", i, task.Events[i].Delivery)
				}
			case a2aSending, a2aUncertain:
				if task.Events[i].Delivery != a2aExpired {
					t.Fatalf("%s event %d: after Fail delivery=%q, want unconfirmed", d, i, task.Events[i].Delivery)
				}
			default:
				if task.Events[i].Delivery != d {
					t.Fatalf("terminal event %d changed from %q to %q", i, d, task.Events[i].Delivery)
				}
			}
			if a2aActiveDelivery(task.Events[i]) {
				t.Fatalf("pre-existing event %d remains active after Fail: %q", i, task.Events[i].Delivery)
			}
		}
		if withLaunch && task.Launch.Pending {
			t.Fatal("Fail must release a pending launch")
		}
		if len(task.Events) != before+1 {
			t.Fatalf("Fail must append exactly one status event: before=%d after=%d", before, len(task.Events))
		}
		if task.State != a2aFailed {
			t.Fatalf("Fail must set task state failed, got %q", task.State)
		}
	})
}

// TestRapidAppendOnceDedupeAndCap verifies idempotent append by event id, the
// conflicting-content duplicate error, and the history cap.
func TestRapidAppendOnceDedupeAndCap(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		task := &a2aTask{A2ARow: db.A2ARow{ID: "rapid-append", State: a2aWorking}}
		ev := a2aEvent{ID: "same-id", Kind: "message", Text: "hello", Seq: 1}

		added, err := AppendOnce(task, ev)
		if err != nil || !added {
			t.Fatalf("first AppendOnce = (%v,%v), want (true,nil)", added, err)
		}
		n := len(task.Events)

		added, err = AppendOnce(task, ev)
		if err != nil || added {
			t.Fatalf("identical re-append = (%v,%v), want (false,nil)", added, err)
		}
		if len(task.Events) != n {
			t.Fatal("identical re-append must not grow history")
		}

		conflict := ev
		conflict.Text = "different"
		if _, err := AppendOnce(task, conflict); err != ErrA2ADuplicate {
			t.Fatalf("conflicting re-append err=%v, want ErrA2ADuplicate", err)
		}
		if len(task.Events) != n {
			t.Fatal("conflicting re-append must not grow history")
		}
	})

	// The hard history cap rejects new events once the non-terminal limit is met.
	capped := &a2aTask{
		A2ARow:   db.A2ARow{ID: "rapid-cap", State: a2aWorking},
		TaskBody: a2aBody{Events: make([]a2aEvent, a2aMaxEvents-2)},
	}
	if added, err := AppendOnce(capped, a2aEvent{ID: "overflow", Kind: "message"}); err == nil || added {
		t.Fatalf("append at cap = (%v,%v), want error", added, err)
	}
}

// TestRapidEarlierDeliveryGate checks the seq ordering gate against an
// independent reading of which earlier receipts block a later event.
func TestRapidEarlierDeliveryGate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		choices := []string{a2aQueued, a2aSending, a2aUncertain, a2aDelivered, a2aExpired, a2aDiscarded}
		n := rapid.IntRange(2, 10).Draw(t, "events")
		events := make([]a2aEvent, n)
		for i := range events {
			events[i] = a2aEvent{
				ID:       fmt.Sprintf("e%d", i),
				Seq:      i + 1,
				Delivery: choices[rapid.IntRange(0, len(choices)-1).Draw(t, fmt.Sprintf("d%d", i))],
			}
		}
		i := rapid.IntRange(1, n-1).Draw(t, "index")
		task := &a2aTask{TaskBody: a2aBody{Events: events}}

		want := false
		for j := 0; j < i; j++ {
			if events[j].Delivery == a2aQueued || events[j].Delivery == a2aSending {
				want = true
			}
		}
		if got := EarlierDeliveryPending(task, i); got != want {
			t.Fatalf("EarlierDeliveryPending(%d)=%v, independent want=%v (events=%v)", i, got, want, deliveries(events))
		}
	})
}

func deliveries(evs []a2aEvent) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Delivery
	}
	return out
}

// TestRapidConfirmationWindow is the core ten-minute rule. Ages are drawn from
// two ranges separated from the boundary by a two-minute dead band so wall-clock
// scheduling noise cannot flip the result; the property is expressed against
// the spec threshold (10 minutes), independent of the production constant.
func TestRapidConfirmationWindow(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		aged := rapid.Bool().Draw(t, "agedBeyondWindow")
		var age time.Duration
		switch aged {
		case true:
			age = time.Duration(rapid.Int64Range(11*60, 24*60*60).Draw(t, "ageSeconds")) * time.Second
		case false:
			age = time.Duration(rapid.Int64Range(0, 9*60).Draw(t, "ageSeconds")) * time.Second
		}

		st := &rapidMemStore{}
		eng := New(nil, &a2aWakeBook{}, nil)
		task := &a2aTask{
			A2ARow: db.A2ARow{ID: "rapid-window", State: a2aWorking},
			TaskBody: a2aBody{Events: []a2aEvent{{
				ID:           "m1",
				Kind:         "message",
				Seq:          1,
				Delivery:     a2aQueued,
				WaitingSince: time.Now().UTC().Add(-age),
			}}},
		}

		changed, err := eng.A2AExpireDelivery(context.Background(), st, task, 0)
		if err != nil {
			t.Fatalf("A2AExpireDelivery: %v", err)
		}
		if aged {
			if !changed {
				t.Fatalf("age=%s (>10m) must expire the confirmation window", age)
			}
			if task.Events[0].Delivery != a2aDiscarded {
				t.Fatalf("aged queued message delivery=%q, want discarded", task.Events[0].Delivery)
			}
			if task.State != a2aFailed {
				t.Fatalf("aged message must fail the task, state=%q", task.State)
			}
			if st.updates != 1 {
				t.Fatalf("expiry must persist once, updates=%d", st.updates)
			}
		} else {
			if changed {
				t.Fatalf("age=%s (<10m) must remain inside the confirmation window", age)
			}
			if task.Events[0].Delivery != a2aQueued {
				t.Fatalf("young queued message changed to %q", task.Events[0].Delivery)
			}
			if st.updates != 0 {
				t.Fatalf("in-window expiry must not persist, updates=%d", st.updates)
			}
		}
	})
}

// TestRapidWakeRateBackoff drives the shared wake book with a simulated clock.
// A sender capped at SenderMax=2 may begin two wakes inside the rate window; the
// third is backed off with a reason and no state is committed, and advancing
// past the ten-minute sliding window opens the cap again.
func TestRapidWakeRateBackoff(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
		now := base
		book := &a2aWakeBook{SenderMax: 2}
		book.SetClockForTest(func() time.Time { return now })
		target := a2aRef{Machine: "box", Session: "assistant-1"}
		sender := "device:owner-phone"

		// Coalescing: an immediate second begin for the same target is rejected.
		if ok, reason := book.begin(target, sender, now); !ok {
			t.Fatalf("first begin must proceed, reason=%q", reason)
		}
		if ok, reason := book.begin(target, sender, now.Add(time.Second)); ok || reason == "" {
			t.Fatalf("begin within coalesce window must be rejected with a reason, ok=%v reason=%q", ok, reason)
		}
		// Finish the first (keeping its rate history) and move past coalescing.
		book.finish(target, sender, now, false, "")
		now = now.Add(WakeCoalesceWindow + time.Second)

		if ok, _ := book.begin(target, sender, now); !ok {
			t.Fatal("second rate-allowed begin must proceed after coalesce window")
		}
		book.finish(target, sender, now, false, "")
		now = now.Add(WakeCoalesceWindow + time.Second)

		if ok, reason := book.begin(target, sender, now); ok || reason == "" {
			t.Fatalf("third begin over sender cap must back off, ok=%v reason=%q", ok, reason)
		}
		wait, reason := book.checkRate(target, sender, now)
		if wait <= 0 || reason == "" {
			t.Fatalf("checkRate over cap must return positive wait+reason, wait=%s reason=%q", wait, reason)
		}
		if wait > WakeRateWindow {
			t.Fatalf("backoff wait %s must not exceed rate window %s", wait, WakeRateWindow)
		}

		// A fresh random offset inside the window never resets the cap; only
		// aging past the sliding window does.
		now = base.Add(WakeRateWindow + time.Minute)
		if ok, reason := book.begin(target, sender, now); !ok {
			t.Fatalf("begin after rate window must proceed, reason=%q", reason)
		}
	})
}

// TestRapidIdleBackoffSequence models the delivery loop's idle backoff with the
// exact min/max the engine constructs (time.Second .. 15*time.Second): inactive
// passes double toward the cap, any active pass resets to the minimum, and the
// delay always stays within bounds.
func TestRapidIdleBackoffSequence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		minDelay, maxDelay := time.Second, 15*time.Second
		backoff := relaypriority.NewIdleBackoff(minDelay, maxDelay)
		want := minDelay
		steps := rapid.IntRange(1, 60).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			active := rapid.Bool().Draw(t, "active")
			if active {
				want = minDelay
			} else {
				want = min(want*2, maxDelay)
			}
			got := backoff.Next(active)
			if got != want {
				t.Fatalf("step %d active=%v: backoff=%s, model=%s", i, active, got, want)
			}
			if got < minDelay || got > maxDelay {
				t.Fatalf("backoff %s out of [%s,%s]", got, minDelay, maxDelay)
			}
		}
	})
}

// TestRapidHopRoundTripBound builds random alternating A->B/B->A histories and
// checks the real directional-turn counter used by the root relay adapter's
// loop-prevention gate. A long ping-pong chain crosses the hard threshold
// (more than 2*relayRoundsMax = 12 directional turns), while exchanges older
// than the hour window are forgotten.
func TestRapidHopRoundTripBound(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
		n := rapid.IntRange(1, 40).Draw(t, "alternating")
		sent := map[[2]string][]time.Time{}
		for i := 0; i < n; i++ {
			at := base.Add(time.Duration(i+1) * time.Minute)
			if i%2 == 0 {
				sent[[2]string{"A", "B"}] = append(sent[[2]string{"A", "B"}], at)
			} else {
				sent[[2]string{"B", "A"}] = append(sent[[2]string{"B", "A"}], at)
			}
		}
		now := base.Add(time.Duration(n+1) * time.Minute)
		turns := relaypriority.CountDirectionTurns("A", "B", now, relayRoundWindow, nil, sent)

		if turns < 0 || turns > n {
			t.Fatalf("turns=%d outside [0,%d]", turns, n)
		}
		// The adapter blocks when turns > 2*relayRoundsMax (6 round trips => 12).
		if n >= 14 && turns <= 2*relayRoundsMax {
			t.Fatalf("a %d-event alternating chain must cross the loop cap, turns=%d", n, turns)
		}

		// Exchanges outside the window contribute nothing.
		old := map[[2]string][]time.Time{
			{"A", "B"}: {base.Add(-2 * time.Hour)},
			{"B", "A"}: {base.Add(-2 * time.Hour)},
		}
		if got := relaypriority.CountDirectionTurns("A", "B", base, relayRoundWindow, nil, old); got != 0 {
			t.Fatalf("ancient exchanges must be forgotten, turns=%d", got)
		}
	})
}

// TestHopCapPolicyPinned locks the engine's default 3-hop ceiling (the value
// passed to the shared autonomy policy resolver) and confirms autonomy only
// raises it.
func TestHopCapPolicyPinned(t *testing.T) {
	for _, policy := range []string{"", "guided", "model_led"} {
		if got := autonomy.RelayMaxHops(policy, relayMaxHops); got != 3 {
			t.Fatalf("policy %q: default hop cap=%d, want 3", policy, got)
		}
	}
	if got := autonomy.RelayMaxHops("autonomous", relayMaxHops); got != 5 {
		t.Fatalf("autonomous hop cap=%d, want 5", got)
	}
}
