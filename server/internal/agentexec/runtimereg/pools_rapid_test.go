package runtimereg_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
	"pgregory.net/rapid"
)

// oracleCleanPoolReports is the independent specification of CleanPoolReports,
// written straight from the rule rather than sharing its implementation: trim
// each name, keep a record iff it is well formed, and retain the first eight
// accepted records.
func oracleCleanPoolReports(in []runtimereg.PoolReport) []runtimereg.PoolReport {
	var want []runtimereg.PoolReport
	for _, p := range in {
		name := strings.TrimSpace(p.Name)
		if name == "" || len(name) > runtimereg.MaxPoolNameLength || p.Limit <= 0 || p.Busy < 0 || p.Waiting < 0 {
			continue
		}
		p.Name = name
		want = append(want, p)
		if len(want) == runtimereg.MaxPoolReports {
			break
		}
	}
	return want
}

// TestRapidCleanPoolReportsOracle is a differential property: the core matches
// the independent oracle over randomized reports, and always returns only
// well-formed, trimmed, bounded records in report order.
func TestRapidCleanPoolReportsOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 40).Draw(rt, "n")
		in := make([]runtimereg.PoolReport, n)
		for i := range in {
			// Mix blank/overlong names and non-positive counts into the generator
			// so the rejection branches are exercised, not only happy paths.
			name := rapid.StringMatching(`[ a-z]{0,70}`).Draw(rt, "name")
			if rapid.Bool().Draw(rt, "blankName") {
				name = strings.Repeat(" ", rapid.IntRange(0, 4).Draw(rt, "spaces"))
			}
			limit := rapid.IntRange(-2, 12).Draw(rt, "limit")
			busy := rapid.IntRange(-2, 20).Draw(rt, "busy")
			waiting := rapid.IntRange(-2, 20).Draw(rt, "waiting")
			in[i] = runtimereg.PoolReport{Name: name, Limit: limit, Busy: busy, Waiting: waiting}
		}

		got := runtimereg.CleanPoolReports(in)
		want := oracleCleanPoolReports(in)

		if len(got) > runtimereg.MaxPoolReports {
			t.Fatalf("clean returned %d pools, cap is %d", len(got), runtimereg.MaxPoolReports)
		}
		if len(got) != len(want) {
			t.Fatalf("clean kept %d, oracle kept %d for %+v", len(got), len(want), in)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("clean[%d]=%+v want %+v (in=%+v)", i, got[i], want[i], in)
			}
			if got[i].Name != strings.TrimSpace(got[i].Name) {
				t.Fatalf("name %q was not trimmed", got[i].Name)
			}
			if got[i].Limit <= 0 || got[i].Busy < 0 || got[i].Waiting < 0 || got[i].Name == "" {
				t.Fatalf("malformed record survived: %+v", got[i])
			}
		}

		// The cleaned report is already canonical: cleaning it again is a no-op.
		if again := runtimereg.CleanPoolReports(got); len(again) != len(got) {
			t.Fatalf("clean is not idempotent: %d -> %d", len(got), len(again))
		}
	})
}
