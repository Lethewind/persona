package desktop

import (
	"context"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// scriptClock is a deterministic clock for the deadline loops. Its Sleep
// advances the clock instantly; the tests never block on wall time.
type scriptClock struct{ now time.Time }

func (c *scriptClock) Now() time.Time { return c.now }

func (c *scriptClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	c.now = c.now.Add(d)
	return nil
}

// firstNonEmpty mirrors cmp.Or for the independent oracle.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// TestRapidDesktopNewPlanTransition drives the resume plan-state transition
// against an independent model of the node update closure.
func TestRapidDesktopNewPlanTransition(t *testing.T) {
	modes := []string{"", "default", "acceptEdits", "auto", "plan"}
	rapid.Check(t, func(rt *rapid.T) {
		currentPlan := rapid.Bool().Draw(rt, "currentPlan")
		currentThen := rapid.SampledFrom(modes).Draw(rt, "currentThen")
		askedThen := rapid.SampledFrom(modes).Draw(rt, "askedThen")

		gotPlan, gotThen, gotChanged := DesktopNewPlanTransition(currentPlan, currentThen, askedThen)

		wantThen := firstNonEmpty(askedThen, currentThen)
		wantChanged := !currentPlan || currentThen != wantThen
		if !gotPlan {
			rt.Fatalf("plan flag must become true")
		}
		if gotThen != wantThen {
			rt.Fatalf("then = %q, want %q (cur=%q asked=%q)", gotThen, wantThen, currentThen, askedThen)
		}
		if gotChanged != wantChanged {
			rt.Fatalf("changed = %v, want %v", gotChanged, wantChanged)
		}
	})
}

// TestRapidDesktopOpenReadiness drives the open/inbox-grace decision against an
// independent oracle of the node loop's branch logic.
func TestRapidDesktopOpenReadiness(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		live := rapid.Bool().Draw(rt, "live")
		plugin := rapid.Bool().Draw(rt, "pluginInput")
		peerKnown := rapid.Bool().Draw(rt, "peerKnown")
		reachable := rapid.Bool().Draw(rt, "reachable")
		inbox := rapid.Bool().Draw(rt, "inbox")
		owner := rapid.Bool().Draw(rt, "owner")
		slash := rapid.Bool().Draw(rt, "slash")
		graceMs := rapid.Int64Range(1, 1000).Draw(rt, "graceMs")
		ageMs := rapid.Int64Range(0, 2000).Draw(rt, "ageMs")
		zeroAnchor := rapid.Bool().Draw(rt, "zeroAnchor")

		now := time.Unix(1_700_000_000, 0).UTC()
		grace := time.Duration(graceMs) * time.Millisecond
		var anchor time.Time
		if !zeroAnchor {
			anchor = now.Add(-time.Duration(ageMs) * time.Millisecond)
		}
		probe := NewDesktopOpenProbe(live, plugin, peerKnown, reachable, inbox)

		gotReady, gotAnchor := DesktopOpenReadiness(probe, owner, slash, anchor, now, grace)

		// Independent oracle.
		wantReady := false
		wantAnchor := anchor
		if live {
			ready := owner && plugin
			if !slash && !ready {
				switch {
				case peerKnown:
					ready = reachable && inbox
				case anchor.IsZero():
					ready, wantAnchor = false, now
				case now.Sub(anchor) >= grace:
					ready = true
				}
			}
			wantReady = ready
		}
		if gotReady != wantReady {
			rt.Fatalf("ready = %v, want %v (live=%v plugin=%v peer=%v/%v/%v owner=%v slash=%v age=%dms grace=%dms zero=%v)",
				gotReady, wantReady, live, plugin, peerKnown, reachable, inbox, owner, slash, ageMs, graceMs, zeroAnchor)
		}
		if !gotAnchor.Equal(wantAnchor) {
			rt.Fatalf("anchor = %v, want %v", gotAnchor, wantAnchor)
		}
	})
}

// TestRapidDesktopAwaitIndex drives the deadline poll loop with a scripted
// clock and a scripted index appearance, comparing to a hand-written oracle.
// No real time is consumed.
func TestRapidDesktopAwaitIndex(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		timeoutMs := rapid.Int64Range(1, 5000).Draw(rt, "timeoutMs")
		intervalMs := rapid.Int64Range(1, 500).Draw(rt, "intervalMs")
		// flipAt is the 1-based poll check on which the index first appears; a
		// large value means it never appears before the deadline.
		flipAt := rapid.IntRange(1, 40).Draw(rt, "flipAt")

		timeout := time.Duration(timeoutMs) * time.Millisecond
		interval := time.Duration(intervalMs) * time.Millisecond

		clock := &scriptClock{now: time.Unix(1_700_000_000, 0).UTC()}
		checks := 0
		has := func() bool {
			checks++
			return checks >= flipAt
		}
		got := DesktopNewAwaitIndex(context.Background(), timeout, interval, clock, has)

		// Oracle replicating the exact check -> deadline -> sleep order.
		want := oracleAwaitIndex(timeout, interval, flipAt)
		if got != want {
			rt.Fatalf("awaited = %v, want %v (timeout=%dms interval=%dms flipAt=%d checks=%d)",
				got, want, timeoutMs, intervalMs, flipAt, checks)
		}
	})
}

// oracleAwaitIndex is the independent model of DesktopNewAwaitIndex.
func oracleAwaitIndex(timeout, interval time.Duration, flipAt int) bool {
	now := time.Time{}
	deadline := now.Add(timeout)
	checks := 0
	for {
		checks++
		if checks >= flipAt {
			return true
		}
		if now.After(deadline) {
			return false
		}
		now = now.Add(interval)
	}
}

// TestDesktopAwaitIndexContextCanceled proves an injected ctx cancellation ends
// the loop without waiting out the deadline.
func TestDesktopAwaitIndexContextCanceled(t *testing.T) {
	clock := &scriptClock{now: time.Unix(1_700_000_000, 0).UTC()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if DesktopNewAwaitIndex(ctx, time.Hour, time.Second, clock, func() bool { return false }) {
		t.Fatal("canceled context must not report import")
	}
}
