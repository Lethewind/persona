package usagequota_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"pgregory.net/rapid"
)

// TestFreshMonotonicTTLBoundaries pins the two off-by-one edges the cache state
// machine relies on: age zero is fresh (inclusive lower bound), age exactly TTL
// is stale (exclusive upper bound), and any backward step is stale.
func TestFreshMonotonicTTLBoundaries(t *testing.T) {
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	ttl := 5 * time.Minute
	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"same instant", at, true},
		{"just under ttl", at.Add(ttl - time.Nanosecond), true},
		{"exact ttl is due", at.Add(ttl), false},
		{"just over ttl", at.Add(ttl + time.Nanosecond), false},
		{"one nanosecond backward", at.Add(-time.Nanosecond), false},
		{"one minute backward", at.Add(-time.Minute), false},
		{"far future", at.Add(48 * time.Hour), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := usagequota.Fresh(at, tc.now, ttl); got != tc.want {
				t.Fatalf("Fresh(%s, %s, %s) = %v, want %v", at, tc.now, ttl, got, tc.want)
			}
		})
	}
}

// TestRapidFreshOracle is an independent-oracle property test for the monotonic
// TTL predicate. The oracle expresses the rule through Unix nanosecond integers
// rather than time.Sub, so a unit error or a dropped lower-bound guard is visible.
func TestRapidFreshOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
		// Draw the age in nanoseconds around the TTL and across the zero edge,
		// including negative (backward clock) values and exact boundaries.
		ttl := time.Duration(rapid.Int64Range(1, 120).Draw(rt, "ttl-minutes")) * time.Minute
		ageNS := rapid.Int64Range(-ttl.Nanoseconds()-int64(time.Minute), ttl.Nanoseconds()+int64(time.Minute)).
			Draw(rt, "age-ns")
		// Bias a few draws onto the exact edges so off-by-one mutations fire.
		switch rapid.IntRange(0, 3).Draw(rt, "edge") {
		case 0:
			ageNS = 0
		case 1:
			ageNS = ttl.Nanoseconds()
		case 2:
			ageNS = -1
		case 3:
			ageNS = ttl.Nanoseconds() - 1
		}
		at := base
		now := base.Add(time.Duration(ageNS))

		want := ageNS >= 0 && ageNS < ttl.Nanoseconds()
		if got := usagequota.Fresh(at, now, ttl); got != want {
			rt.Fatalf("Fresh ageNS=%d ttlNS=%d = %v, oracle %v", ageNS, ttl.Nanoseconds(), got, want)
		}
	})
}
