package orchestrator_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
	"pgregory.net/rapid"
)

// TestRapidIdentityCacheClockOracle differentially checks the IdentityCache
// state machine against an independent reference model over randomized clock
// walks (forward, backward and exact-TTL steps) and scripted loader outcomes.
// It asserts reload call counts, the returned ok and the value on every step.
// No time.Sleep: the clock is fully controlled.
func TestRapidIdentityCacheClockOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ttl := time.Duration(rapid.Int64Range(1, 30).Draw(rt, "ttl-minutes")) * time.Minute
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")

		type loadResult struct {
			id orchestrator.Identity
			ok bool
		}
		// Pre-draw enough loader outcomes for every possible reload.
		script := make([]loadResult, steps+1)
		for i := range script {
			ok := rapid.Bool().Draw(rt, "load-ok")
			hasName := rapid.Bool().Draw(rt, "has-name")
			hasKey := rapid.Bool().Draw(rt, "has-key")
			name, key := "", ""
			if hasName {
				name = "user" + string(rune('a'+i%26)) + "@example.com"
			}
			if hasKey {
				key = "key-" + string(rune('a'+i%26))
			}
			id := orchestrator.NewIdentity(name, "Pro", key)
			script[i] = loadResult{id: id, ok: ok}
		}

		cache := orchestrator.NewIdentityCache()
		loadIdx := 0
		calls := 0
		load := func() (orchestrator.Identity, bool) {
			r := script[loadIdx]
			loadIdx++
			calls++
			return r.id, r.ok
		}

		// Independent reference state.
		refChecked := false
		var refAt time.Time
		var refVal orchestrator.Identity
		refCalls := 0

		now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
		for i := 0; i < steps; i++ {
			// Draw a clock delta spanning backward jumps and the TTL edges.
			var delta time.Duration
			switch rapid.IntRange(0, 6).Draw(rt, "delta-kind") {
			case 0:
				delta = 0
			case 1:
				delta = -time.Nanosecond
			case 2:
				delta = ttl
			case 3:
				delta = ttl - time.Nanosecond
			case 4:
				delta = -ttl - time.Second
			default:
				delta = time.Duration(rapid.Int64Range(-int64(ttl)-60, int64(ttl)+60).Draw(rt, "delta-ns"))
			}
			now = now.Add(delta)

			refReload := !refChecked
			if refChecked {
				age := now.Sub(refAt)
				refReload = age < 0 || age >= ttl
			}
			var wantID orchestrator.Identity
			var wantOK bool
			if refReload {
				refCalls++
				r := script[refCalls-1]
				refAt = now
				refChecked = true
				if r.ok {
					refVal = r.id
				} else {
					refVal = orchestrator.Identity{}
				}
				wantID, wantOK = r.id, r.ok
			} else {
				wantID = refVal
				wantOK = refVal.Name() != "" || refVal.AccountKey() != ""
			}

			gotID, gotOK := cache.Get(now, ttl, load)
			if calls != refCalls {
				rt.Fatalf("step %d: calls=%d want %d (now=%v ttl=%v)", i, calls, refCalls, now, ttl)
			}
			if gotOK != wantOK {
				rt.Fatalf("step %d: ok=%v want %v (now=%v)", i, gotOK, wantOK, now)
			}
			if gotID != wantID {
				rt.Fatalf("step %d: id=%+v want %+v", i, gotID, wantID)
			}
		}
	})
}
