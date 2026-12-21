package logicalhistory

// Rapid state-machine invariants for the LOGICAL-1 cut (#34788): the sweep admission book, the lease clock and
// lost-cause fence, the authenticated Live proof, the clear envelope decode, and the undelivered projection/deadline
// bounds. Every check is deterministic or driven by rapid over a small key/duration pool; none sleeps.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func sweepKey(machine, session string) [2]string { return [2]string{machine, session} }

// TestRapidSweepStateMachine checks BeginSweep/EndSweep against an independent reference model. The implementation
// tests the running limit before the duplicate key, so a full table reports cap even for a key already running.
func TestRapidSweepStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		c := New(nil, nil)
		keys := [][2]string{
			sweepKey("m1", "s1"), sweepKey("m1", "s2"),
			sweepKey("m2", "s1"), sweepKey("m2", "s2"),
		}
		running := map[[2]string]bool{}
		var after [2]string

		for i := 0; i < rapid.IntRange(1, 120).Draw(t, "steps"); i++ {
			limit := rapid.IntRange(1, 5).Draw(t, "limit")
			key := keys[rapid.IntRange(0, len(keys)-1).Draw(t, "key")]
			if rapid.Bool().Draw(t, "end") {
				c.EndSweep(key)
				delete(running, key)
			} else {
				cap, busy := c.BeginSweep(key, limit)
				wantCap, wantBusy := false, false
				switch {
				case len(running) >= limit:
					wantCap = true
				case running[key]:
					wantBusy = true
				default:
					running[key] = true
					after = key
				}
				if cap != wantCap || busy != wantBusy {
					t.Fatalf("BeginSweep(%v,%d)=cap=%v,busy=%v want cap=%v,busy=%v", key, limit, cap, busy, wantCap, wantBusy)
				}
			}
			if got := c.SweepIdle(); got != (len(running) == 0) {
				t.Fatalf("SweepIdle=%v want %v (running=%d)", got, len(running) == 0, len(running))
			}
			if got := c.SweepResumeKey(); got != after {
				t.Fatalf("SweepResumeKey=%v want %v", got, after)
			}
		}
	})
}

// TestSweepCapAtLimit is the explicit boundary sequence the property also draws: at the running limit the next
// distinct key is capped rather than admitted.
func TestSweepCapAtLimit(t *testing.T) {
	c := New(nil, nil)
	k1, k2 := sweepKey("m", "a"), sweepKey("m", "b")
	if cap, busy := c.BeginSweep(k1, 1); cap || busy {
		t.Fatalf("first admit = cap=%v busy=%v, want false,false", cap, busy)
	}
	if cap, busy := c.BeginSweep(k2, 1); !cap || busy {
		t.Fatalf("second key at limit = cap=%v busy=%v, want cap=true", cap, busy)
	}
	if c.SweepIdle() {
		t.Fatal("SweepIdle reported idle while one sweep is running")
	}
	c.EndSweep(k1)
	c.EndSweep(k2) // ending an unadmitted key is a no-op
	if !c.SweepIdle() {
		t.Fatal("SweepIdle not true after ending the admitted key")
	}
}

// TestSetSessionWatchCopiesAndClears verifies the watch payload is copied at write time (later caller mutation cannot
// alias stored bytes) and that unwatch removes the entry.
func TestSetSessionWatchCopiesAndClears(t *testing.T) {
	c := New(nil, nil)
	key := sweepKey("m", "s")
	raw := json.RawMessage(`{"tokens":[1,2]}`)
	c.SetSessionWatch("m", "s", raw, true)
	raw[0] = '[' // mutate the caller's slice after the copy
	got := c.logical.watches[key]
	if string(got) != `{"tokens":[1,2]}` {
		t.Fatalf("watch payload aliased caller memory: %q", got)
	}
	c.SetSessionWatch("m", "s", nil, false)
	if _, ok := c.logical.watches[key]; ok {
		t.Fatal("unwatch left the session watch in the map")
	}
}

// TestRapidLeaseClockMonotonic checks extend is monotonic and valid is the strict before-boundary of the deadline.
func TestRapidLeaseClockMonotonic(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var clk leaseClock
		base := time.Unix(1_700_000_000, 0)
		deadline := time.Time{}
		for i := 0; i < rapid.IntRange(1, 40).Draw(t, "steps"); i++ {
			// Extend from a base offset that may go backwards; the deadline must never shrink.
			offset := rapid.IntRange(-60, 600).Draw(t, "offset-seconds")
			from := base.Add(time.Duration(offset) * time.Second)
			clk.extend(from)
			want := from.Add(LogicalLeaseTTL - LogicalLeaseOpTimeout)
			if want.After(deadline) {
				deadline = want
			}
			if got := clk.valid(deadline.Add(-time.Nanosecond)); !got {
				t.Fatal("deadline minus one nanosecond must still be valid")
			}
			if got := clk.valid(deadline); got {
				t.Fatal("at the exact deadline the lease must no longer be valid")
			}
			if got := clk.valid(deadline.Add(time.Second)); got {
				t.Fatal("after the deadline must be invalid")
			}
		}
	})
}

// testHeldLease builds a live, unheartbeated lease without a store, for this package's own tests.
func testHeldLease(ctx context.Context, epoch int64) *HeldLease {
	execCtx, cancel := context.WithCancelCause(ctx)
	h := &HeldLease{lease: &db.ConversationLease{Epoch: epoch}, ctx: execCtx, cancel: cancel,
		stop: make(chan struct{}), done: make(chan struct{})}
	h.clock.extend(time.Now())
	return h
}

// TestTestHeldLeaseFence covers the unheartbeated test lease: it is live at birth, carries its epoch/context, and
// becomes invalid only when the cause is the lost-lease sentinel.
func TestTestHeldLeaseFence(t *testing.T) {
	h := testHeldLease(context.Background(), 42)
	if h.LeaseEpoch() != 42 {
		t.Fatalf("epoch=%d want 42", h.LeaseEpoch())
	}
	if h.LeaseCtx() == nil {
		t.Fatal("lease context is nil")
	}
	if !h.ValidNow() {
		t.Fatal("fresh test lease must be valid")
	}
	h.cancel(ErrLogicalLeaseLost)
	if !errors.Is(context.Cause(h.LeaseCtx()), ErrLogicalLeaseLost) {
		t.Fatal("lease cause is not the lost sentinel")
	}
	if h.ValidNow() {
		t.Fatal("lost lease must not be valid")
	}
}

// TestRapidAuthenticatedLive checks the Current() fence across nil/open/closed channels.
func TestRapidAuthenticatedLive(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var zero LogicalAuthenticated
		if zero.Current() {
			t.Fatal("nil Live proof must not be current")
		}
		live := make(chan struct{})
		a := LogicalAuthenticated{Live: live}
		if !a.Current() {
			t.Fatal("open Live channel must be current")
		}
		if rapid.Bool().Draw(t, "close") {
			close(live)
			if a.Current() {
				t.Fatal("closed Live channel must not be current")
			}
		}
	})
}

// TestClearIntentEnvelope decodes only the direction_clear envelope and is nil for absent/malformed/nil ops.
func TestClearIntentEnvelope(t *testing.T) {
	if ClearIntent(nil) != nil {
		t.Fatal("nil switch op must yield nil intent")
	}
	if got := ClearIntent(&db.ConversationSwitch{Request: json.RawMessage(`{not-json`)}); got != nil {
		t.Fatalf("malformed request yielded %+v", got)
	}
	if got := ClearIntent(&db.ConversationSwitch{Request: json.RawMessage(`{"target":{"operation":"switch"}}`)}); got != nil {
		t.Fatal("a plain switch envelope must not decode as a clear intent")
	}
	op := &db.ConversationSwitch{Request: json.RawMessage(`{"direction_clear":{"signed_out":"profile-a"}}`)}
	got := ClearIntent(op)
	if got == nil || got.SignedOut != "profile-a" {
		t.Fatalf("clear envelope not decoded: %+v", got)
	}
}

// TestRapidDeliveryStateProjection checks the working overlay rule against an independent predicate over every
// idle-family base state and reason/state combination.
func TestRapidDeliveryStateProjection(t *testing.T) {
	baseStates := []string{proto.StateIdle, proto.StateUnread, proto.StateUnknown, proto.StateWorking, proto.StateOffline}
	reasons := []proto.UndeliveredReason{
		proto.UndeliveredAwaitingReceipt, proto.UndeliveredBehindUnconfirmed,
		proto.UndeliveredSwitchPending, proto.UndeliveredQueued, proto.UndeliveredReceiptExpired,
		proto.UndeliveredReason(""), proto.UndeliveredReason("bogus"),
	}
	msgStates := []string{proto.UndeliveredWaiting, proto.UndeliveredFailed}

	for _, base := range baseStates {
		for _, reason := range reasons {
			for _, mstate := range msgStates {
				row := proto.Session{State: base}
				msgs := []proto.UndeliveredMessage{{Reason: reason, State: mstate}}
				row.Undelivered = &msgs
				want := base
				if (base == proto.StateIdle || base == proto.StateUnread || base == proto.StateUnknown) &&
					reason.Valid() && mstate == proto.UndeliveredWaiting {
					want = proto.StateWorking
				}
				if got := LogicalDeliveryState(row); got != want {
					t.Fatalf("base=%s reason=%q mstate=%s: got %s want %s", base, reason, mstate, got, want)
				}
			}
		}
	}

	// No undelivered slice leaves the runtime state untouched.
	for _, base := range baseStates {
		if got := LogicalDeliveryState(proto.Session{State: base}); got != base {
			t.Fatalf("empty undelivered changed %s to %s", base, got)
		}
	}
}

// TestRapidInputDeadlineBounds restores the bounds coverage moved out of the root package with the cut: parse errors
// and values outside [30s,30m] are refused; both boundaries and a typical override are accepted exactly.
func TestRapidInputDeadlineBounds(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"10s", 0, false},
		{"29s", 0, false},
		{"30s", 30 * time.Second, true},
		{"3m", 3 * time.Minute, true},
		{"30m", 30 * time.Minute, true},
		{"31m", 0, false},
		{"not-a-duration", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := LogicalInputDeadlineFrom(tc.in)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("LogicalInputDeadlineFrom(%q)=(%v,%v), want (%v,%v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
