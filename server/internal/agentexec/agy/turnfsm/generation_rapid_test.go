package turnfsm

import (
	"pgregory.net/rapid"
	"testing"
)

// TestTurnGeneration_SteerInvalidatesMarkerAtomically_Rapid covers I2/I3 and
// the #35511 atomic reset. A random admit/steer/settle/apply sequence must
// never expose a marker that belongs to a generation other than the current
// round, and a steer must clear the latch in the same transition that advances
// the round. The M1 mutation (steer keeps the old marker) kills this test.
func TestTurnGeneration_SteerInvalidatesMarkerAtomically_Rapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		g := NewTurnGeneration()
		steps := rapid.IntRange(1, 80).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			switch rapid.IntRange(0, 3).Draw(t, "op") {
			case 0:
				g.AdmitFresh()
			case 1:
				g.Steer()
			case 2:
				g.Settle(rapid.IntRange(1, 200).Draw(t, "step"), rapid.Bool().Draw(t, "bg"))
			case 3:
				_ = g.Apply(g.Current())
			}

			// I3: a present marker must belong to the current generation.
			if !g.FenceSafe() {
				t.Fatalf("I3 violated after step %d: marker gen %d != current %d",
					i, g.Marker().gen.n, g.Current().n)
			}
			// I5: applied generation never leads the round.
			if g.Applied().n > g.Current().n {
				t.Fatalf("I5 violated after step %d: applied %d > current %d",
					i, g.Applied().n, g.Current().n)
			}
			// The durable completion must not be a future generation.
			if c := g.Completion(); c.gen.n > g.Current().n {
				t.Fatalf("I5 violated after step %d: completion gen %d > current %d",
					i, c.gen.n, g.Current().n)
			}
		}

		// Deterministic atomicity anchor: background settle then steer.
		g = NewTurnGeneration()
		g.AdmitFresh()
		g.Settle(7, true)
		if !g.Marker().Active() || g.Marker().gen.n != 1 {
			t.Fatalf("setup: expected active marker gen 1, got %+v", g.Marker())
		}
		before := g.Current()
		after := g.Steer()
		if after.n != before.n+1 {
			t.Fatalf("steer advanced %d -> %d, want %d", before.n, after.n, before.n+1)
		}
		if g.Marker().Active() {
			t.Fatalf("steer left stale marker %+v (the #35511 defect)", g.Marker())
		}
		if g.Floor() != 7 {
			t.Fatalf("floor = %d, want old marker step 7", g.Floor())
		}

		// The cleared latch must unblock the production settle gate for the new
		// cycle: a latch with no marker and aligned evidence settles.
		latch := SettleLatch{foregroundAt: 0}
		ev := SettleEvidence{
			now: 1000, quietMs: 10, hasBase: true, hasCompletedReply: true,
			stepAligned: true,
		}
		if d := SelectCompletion(latch, ev); !d.allowed {
			t.Fatalf("new cycle should settle after atomic steer, got %+v", d)
		}
	})
}

// TestTurnGeneration_StaleCompletionRejected_Rapid covers I5 / M2: stale and
// future completion generations are rejected, and applying the same current
// generation twice is an idempotent duplicate.
func TestTurnGeneration_StaleCompletionRejected_Rapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		g := NewTurnGeneration()
		g.AdmitFresh() // current = 1

		for i := 0; i < rapid.IntRange(1, 40).Draw(t, "steps"); i++ {
			switch rapid.IntRange(0, 2).Draw(t, "op") {
			case 0:
				g.Steer()
			case 1:
				g.Settle(rapid.IntRange(1, 100).Draw(t, "step"), rapid.Bool().Draw(t, "bg"))
			case 2:
				_ = g.Apply(g.Current())
			}
		}

		// The mixed loop above only asserts invariants. The strict apply
		// semantics are pinned on a fresh, known generation so a prior apply in
		// the loop cannot make the "first apply" assertion order-dependent.
		g = NewTurnGeneration()
		g.AdmitFresh() // current = 1
		cur := g.Current()

		// A future generation is always rejected.
		ahead := rapid.IntRange(1, 5).Draw(t, "ahead")
		future := g.Apply(RoundOf(cur.n + uint64(ahead)))
		if future.accepted || future.reason != ReasonFutureGeneration {
			t.Fatalf("future apply accepted: %+v (current %d)", future, cur.n)
		}

		// The current generation applies exactly once.
		first := g.Apply(cur)
		if !first.accepted || first.duplicate {
			t.Fatalf("first current apply = %+v", first)
		}
		second := g.Apply(cur)
		if !second.accepted || !second.duplicate || second.reason != ReasonDuplicate {
			t.Fatalf("second apply must be idempotent duplicate, got %+v", second)
		}

		// Advancing the round makes the previous generation stale.
		g.Steer()
		stale := g.Apply(cur)
		if stale.accepted || stale.reason != ReasonStaleGeneration {
			t.Fatalf("old generation %d after steer to %d: %+v", cur.n, g.Current().n, stale)
		}

		// The recorded durable completion can only be applied at its own gen.
		g.Settle(42, false)
		rec := g.ApplyRecorded()
		if !rec.accepted {
			t.Fatalf("recorded current completion should apply: %+v", rec)
		}
		if g.Applied().n > g.Current().n {
			t.Fatalf("applied %d leads current %d", g.Applied().n, g.Current().n)
		}
	})
}
