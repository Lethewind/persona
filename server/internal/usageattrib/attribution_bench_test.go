package usageattrib

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/usageattribwire"
)

func buildRealScaleAttributionFixture() ([]Record, []Binding) {
	base := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	const (
		nBindings = 2400
		nOpen     = 2300
		nRecords  = 50000
	)
	bindings := make([]Binding, 0, nBindings)
	for i := 0; i < nBindings; i++ {
		todo := usageattribwire.TodoID(fmt.Sprintf("todo_%04d", i%1500))
		sess := usageattribwire.SessionID(fmt.Sprintf("sess_%04d", i))
		start := base.Add(time.Duration(i%10080) * time.Minute)
		var end time.Time
		if i >= nOpen {
			end = start.Add(time.Duration(30+(i%120)) * time.Minute)
		}
		bindings = append(bindings, Binding{
			TodoID:         todo,
			AttemptOrdinal: 1,
			MachineID:      "m1",
			SessionID:      sess,
			Start:          start,
			End:            end,
		})
	}

	records := make([]Record, 0, nRecords)
	for i := 0; i < nRecords; i++ {
		minute := base.Add(time.Duration((i*7)%10080) * time.Minute)
		switch {
		case i%5 == 0:
			// 20%: attributed session shard (WholeMinute=true, matching session)
			b := bindings[i%nOpen]
			t := b.Start.Add(time.Duration(1+(i%60)) * time.Minute)
			records = append(records, Record{
				Source:      "usage_session_shard",
				MachineID:   "m1",
				SessionID:   b.SessionID,
				Start:       t,
				WholeMinute: true,
				Tokens:      Tokens{In: 100, CacheRead: 1000, Out: 20, Requests: 1},
			})
		case i%5 == 1:
			// 20%: aggregated machine_usage bucket (no session, Contains fallback)
			records = append(records, Record{
				Source:    "usage_bucket",
				MachineID: "m1",
				Start:     minute,
				Tokens:    Tokens{In: 100, CacheRead: 1000, Out: 20, Requests: 1},
			})
		default:
			// 60%: unbound session shard (WholeMinute=true, CoversMinute fallback)
			records = append(records, Record{
				Source:      "usage_session_shard",
				MachineID:   "m1",
				SessionID:   usageattribwire.SessionID(fmt.Sprintf("unbound_sess_%04d", i%500)),
				Start:       minute,
				WholeMinute: true,
				Tokens:      Tokens{In: 100, CacheRead: 1000, Out: 20, Requests: 1},
			})
		}
	}
	return records, bindings
}

// BenchmarkAttributeRealScale50kRecords2400Bindings measures Attribute on a
// 7-day real-scale workload (50,000 records x 2,400 mostly open bindings).
func BenchmarkAttributeRealScale50kRecords2400Bindings(b *testing.B) {
	records, bindings := buildRealScaleAttributionFixture()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := Attribute(records, bindings)
		if len(res) != len(records) {
			b.Fatalf("got %d results, want %d", len(res), len(records))
		}
	}
}

// bruteForceAttributeOne is the naive O(B) reference implementation used only
// in tests to prove exact semantic equivalence of the sweep-line index.
func bruteForceAttributeOne(r Record, bindings []Binding) Result {
	res := Result{Record: r}
	if r.SummaryOnly {
		res.Reason = ReasonSummaryOnly
		return res
	}
	if r.MachineID == "" {
		res.Reason = ReasonNoBinding
		return res
	}
	if r.MissingEvidence {
		res.Reason = ReasonMissingEvidence
		return res
	}
	collectTodos := func(bs []Binding) []usageattribwire.TodoID {
		seen := map[usageattribwire.TodoID]bool{}
		var out []usageattribwire.TodoID
		for _, b := range bs {
			if b.TodoID == "" || seen[b.TodoID] {
				continue
			}
			seen[b.TodoID] = true
			out = append(out, b.TodoID)
		}
		return out
	}
	if r.SessionID != "" {
		var sm []Binding
		for _, b := range bindings {
			if b.MachineID != r.MachineID || b.SessionID != r.SessionID {
				continue
			}
			if r.WholeMinute {
				if b.CoversMinute(r.Start) {
					sm = append(sm, b)
				}
			} else if b.Contains(r.Start) {
				sm = append(sm, b)
			}
		}
		if len(sm) > 0 {
			todos := collectTodos(sm)
			if len(todos) > 1 {
				res.Reason = ReasonMultiBinding
				res.Candidates = todos
				return res
			}
			res.Reason = ReasonAttributed
			res.TodoID = sm[0].TodoID
			res.Attempt = sm[0].AttemptOrdinal
			res.MatchLevel = MatchSession
			if r.RequestID != "" {
				res.MatchLevel = MatchRequest
			}
			return res
		}
		if r.WholeMinute {
			var om []Binding
			for _, b := range bindings {
				if b.MachineID == r.MachineID && b.SessionID == r.SessionID && overlapsMinute(b, r.Start) {
					om = append(om, b)
				}
			}
			if len(om) == 0 {
				res.Reason = ReasonNoBinding
				return res
			}
			todos := collectTodos(om)
			if len(todos) > 1 {
				res.Reason = ReasonMultiBinding
				res.Candidates = todos
				return res
			}
			res.Reason = ReasonMissingEvidence
			res.Candidates = todos
			return res
		}
		res.Reason = ReasonNoBinding
		return res
	}
	var mm []Binding
	for _, b := range bindings {
		if b.MachineID == r.MachineID && b.Contains(r.Start) {
			mm = append(mm, b)
		}
	}
	if len(mm) == 0 {
		res.Reason = ReasonNoBinding
		return res
	}
	todos := collectTodos(mm)
	res.Reason = ReasonMissingEvidence
	res.Candidates = todos
	res.MatchLevel = MatchMachineTime
	return res
}

func TestAttributeSweepMatchesBruteForce(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	bindings := []Binding{
		// Exact 1-minute closed binding
		{TodoID: "t1", AttemptOrdinal: 1, MachineID: "m1", SessionID: "s1", Start: base, End: base.Add(time.Minute)},
		// Sub-minute closed binding (cannot cover whole minute)
		{TodoID: "t2", AttemptOrdinal: 2, MachineID: "m1", SessionID: "s2", Start: base.Add(30 * time.Second), End: base.Add(89 * time.Second)},
		// Overlapping 3-minute closed binding
		{TodoID: "t3", AttemptOrdinal: 1, MachineID: "m1", SessionID: "s3", Start: base.Add(2 * time.Minute), End: base.Add(5 * time.Minute)},
		// Same todo duplicate binding with later attempt
		{TodoID: "t3", AttemptOrdinal: 2, MachineID: "m1", SessionID: "s3", Start: base.Add(3 * time.Minute), End: base.Add(6 * time.Minute)},
		// Open-ended binding
		{TodoID: "t4", AttemptOrdinal: 1, MachineID: "m1", SessionID: "s4", Start: base.Add(4 * time.Minute)},
		// Empty TodoID binding (still counts as covering binding)
		{TodoID: "", AttemptOrdinal: 1, MachineID: "m2", SessionID: "s-empty", Start: base, End: base.Add(2 * time.Minute)},
		// Zero-length / inverted bindings (must never match)
		{TodoID: "t-zero", AttemptOrdinal: 1, MachineID: "m1", SessionID: "sz", Start: base.Add(10 * time.Minute), End: base.Add(10 * time.Minute)},
		{TodoID: "t-inv", AttemptOrdinal: 1, MachineID: "m1", SessionID: "si", Start: base.Add(12 * time.Minute), End: base.Add(11 * time.Minute)},
		// Multi-todo session overlap
		{TodoID: "t-a", AttemptOrdinal: 1, MachineID: "m3", SessionID: "sm", Start: base, End: base.Add(5 * time.Minute)},
		{TodoID: "t-b", AttemptOrdinal: 1, MachineID: "m3", SessionID: "sm", Start: base.Add(time.Minute), End: base.Add(4 * time.Minute)},
		{TodoID: "t-c", AttemptOrdinal: 1, MachineID: "m3", SessionID: "sm", Start: base.Add(2 * time.Minute), End: base.Add(3 * time.Minute)},
	}

	// Probe every critical boundary +/- 1ns across machines, sessions, and WholeMinute modes.
	times := []time.Time{
		base.Add(-time.Minute),
		base.Add(-1),
		base,
		base.Add(1),
		base.Add(30 * time.Second),
		base.Add(time.Minute - 1),
		base.Add(time.Minute),
		base.Add(time.Minute + 1),
		base.Add(89 * time.Second),
		base.Add(2*time.Minute - 1),
		base.Add(2 * time.Minute),
		base.Add(2*time.Minute + 1),
		base.Add(3 * time.Minute),
		base.Add(4*time.Minute - 1),
		base.Add(4 * time.Minute),
		base.Add(5*time.Minute - 1),
		base.Add(5 * time.Minute),
		base.Add(6 * time.Minute),
		base.Add(10 * time.Minute),
		base.Add(11 * time.Minute),
		base.Add(20 * time.Minute),
	}
	machines := []usageattribwire.MachineID{"", "m1", "m2", "m3", "m-other"}
	sessions := []usageattribwire.SessionID{"", "s1", "s2", "s3", "s4", "s-empty", "sm", "unbound"}

	var records []Record
	for _, m := range machines {
		for _, s := range sessions {
			for _, ts := range times {
				for _, wm := range []bool{false, true} {
					records = append(records, Record{
						Source:      "test",
						MachineID:   m,
						SessionID:   s,
						Start:       ts,
						WholeMinute: wm,
					})
				}
			}
		}
	}

	got := Attribute(records, bindings)
	for i, r := range records {
		want := bruteForceAttributeOne(r, bindings)
		g := got[i]
		if g.Reason != want.Reason || g.TodoID != want.TodoID || g.Attempt != want.Attempt || g.MatchLevel != want.MatchLevel {
			t.Fatalf("rec[%d] (m=%q s=%q wm=%v t=%s): got (%s todo=%q att=%d ml=%s cands=%v), want (%s todo=%q att=%d ml=%s cands=%v)",
				i, r.MachineID, r.SessionID, r.WholeMinute, r.Start.Format(time.RFC3339Nano),
				g.Reason, g.TodoID, g.Attempt, g.MatchLevel, g.Candidates,
				want.Reason, want.TodoID, want.Attempt, want.MatchLevel, want.Candidates)
		}
		// Candidate cardinality check: 0 -> 0, 1 -> exact 1, >=2 -> 2 distinct sorted valid candidates.
		switch {
		case len(want.Candidates) == 0:
			if len(g.Candidates) != 0 {
				t.Fatalf("rec[%d]: got candidates %v, want empty", i, g.Candidates)
			}
		case len(want.Candidates) == 1:
			if len(g.Candidates) != 1 || g.Candidates[0] != want.Candidates[0] {
				t.Fatalf("rec[%d]: got candidates %v, want %v", i, g.Candidates, want.Candidates)
			}
		default:
			if len(g.Candidates) != 2 || g.Candidates[0] == g.Candidates[1] || !(g.Candidates[0] < g.Candidates[1]) {
				t.Fatalf("rec[%d]: got multi candidates %v, want 2 sorted distinct", i, g.Candidates)
			}
			wantSet := map[usageattribwire.TodoID]bool{}
			for _, c := range want.Candidates {
				wantSet[c] = true
			}
			for _, c := range g.Candidates {
				if !wantSet[c] {
					t.Fatalf("rec[%d]: candidate %q not in oracle set %v", i, c, want.Candidates)
				}
			}
		}
	}
}
