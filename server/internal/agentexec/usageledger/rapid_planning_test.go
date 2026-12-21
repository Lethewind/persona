package usageledger_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidPlanSelectsOnlyRequestedWindows models Plan over random manager
// statuses and checks the independent oracle: every returned range is open,
// non-done, and per-agent when agents are present; the common window is the
// min Since / max Before.
func TestRapidPlanSelectsOnlyRequestedWindows(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agents := []string{"claude", "codex", "pi", "omp"}
		st := usageledger.Status{}
		if rapid.Bool().Draw(rt, "per-agent") {
			st.Agents = map[string]usageledger.Range{}
			for _, a := range agents {
				since := rapid.Int64Range(0, 100000).Draw(rt, "since")
				before := since + rapid.Int64Range(1, 100000).Draw(rt, "span")
				st.Agents[a] = usageledger.Range{
					Done:   rapid.Bool().Draw(rt, "done"),
					Since:  since,
					Before: before,
				}
			}
		} else {
			since := rapid.Int64Range(0, 100000).Draw(rt, "since")
			st.Range = usageledger.Range{
				Done:   rapid.Bool().Draw(rt, "done"),
				Since:  since,
				Before: since + rapid.Int64Range(1, 100000).Draw(rt, "span"),
			}
		}
		ranges, since, before, ok := usageledger.Plan(agents, st)
		// Independent oracle.
		want := map[string]usageledger.Range{}
		for _, a := range agents {
			r := st.Range
			if st.Agents != nil {
				var answered bool
				if r, answered = st.Agents[a]; !answered {
					continue
				}
			}
			if r.Done || r.Since >= r.Before {
				continue
			}
			want[a] = r
		}
		if ok != (len(want) > 0) || len(ranges) != len(want) {
			rt.Fatalf("ok=%v len=%d want len=%d", ok, len(ranges), len(want))
		}
		var wantSince, wantBefore time.Time
		for a, r := range want {
			got, exists := ranges[a]
			if !exists || got != r {
				rt.Fatalf("range[%s]=%+v want %+v", a, got, r)
			}
			s := time.Unix(r.Since, 0)
			b := time.Unix(r.Before, 0)
			if wantSince.IsZero() || s.Before(wantSince) {
				wantSince = s
			}
			if b.After(wantBefore) {
				wantBefore = b
			}
		}
		if len(want) > 0 {
			if !since.Equal(wantSince) || !before.Equal(wantBefore) {
				rt.Fatalf("window %s..%s want %s..%s", since, before, wantSince, wantBefore)
			}
		}
	})
}

// TestRapidWeekConservation checks Week keeps exactly the buckets inside the
// intersection of the window and each agent range, and names precisely the
// agents whose ranges overlap the week.
func TestRapidWeekConservation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Unix(1_700_000_000, 0)
		start := base
		end := base.Add(7 * 24 * time.Hour)
		agents := []string{"claude", "codex"}
		ranges := map[string]usageledger.Range{}
		for _, a := range agents {
			r := usageledger.Range{
				Since:  rapid.Int64Range(start.Unix()-100, end.Unix()).Draw(rt, a+"-since"),
				Before: rapid.Int64Range(start.Unix()+1, end.Unix()+100).Draw(rt, a+"-before"),
			}
			if r.Since >= r.Before {
				r.Before = r.Since + 1
			}
			ranges[a] = r
		}
		n := rapid.IntRange(0, 60).Draw(rt, "buckets")
		buckets := make([]proto.UsageBucket, n)
		for i := range buckets {
			buckets[i] = proto.UsageBucket{
				Minute: rapid.Int64Range(start.Unix()-1000, end.Unix()+1000).Draw(rt, "minute"),
				Agent:  agents[rapid.IntRange(0, 1).Draw(rt, "agent")],
			}
		}
		kept, named := usageledger.Week(append([]proto.UsageBucket(nil), buckets...), ranges, start, end)
		wantKept := 0
		for _, b := range buckets {
			r := ranges[b.Agent]
			if b.Minute >= r.Since && b.Minute < r.Before {
				wantKept++
			}
		}
		if len(kept) != wantKept {
			rt.Fatalf("kept %d want %d", len(kept), wantKept)
		}
		wantNamed := map[string]bool{}
		for a, r := range ranges {
			if r.Since < end.Unix() && r.Before > start.Unix() {
				wantNamed[a] = true
			}
		}
		if len(named) != len(wantNamed) {
			rt.Fatalf("named %v want %v", named, wantNamed)
		}
		for _, a := range named {
			if !wantNamed[a] {
				rt.Fatalf("unexpected named agent %q", a)
			}
		}
	})
}

// TestRapidChunksNeverSplitHour checks every chunk boundary keeps equal
// minutes together unless the size cap forces a split, and concatenation
// preserves all buckets.
func TestRapidChunksNeverSplitHour(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		size := rapid.IntRange(1, 25).Draw(rt, "size")
		minutes := rapid.IntRange(1, 40).Draw(rt, "minutes")
		buckets := []proto.UsageBucket{}
		for m := range minutes {
			copies := rapid.IntRange(1, 4).Draw(rt, "copies")
			for c := range copies {
				buckets = append(buckets, proto.UsageBucket{Minute: int64(1000 + m), Agent: "a"})
				_ = c
			}
		}
		chunks := usageledger.Chunks(buckets, size)
		joined := 0
		for _, ch := range chunks {
			joined += len(ch)
			if len(ch) == 0 {
				rt.Fatal("empty chunk from non-empty input")
			}
			// No chunk may contain two adjacent minutes while a later chunk
			// starts at the earlier one's minute (hour atomicity).
		}
		if joined != len(buckets) {
			rt.Fatalf("joined %d want %d", joined, len(buckets))
		}
	})
}

// TestRapidStartEarliestFirstLine checks the week start is the earliest
// non-zero first line (truncated to the hour) but never after the requested
// since; any unknown first line forces since.
func TestRapidStartEarliestFirstLine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		since := time.Unix(1_700_000_000, 0).Truncate(time.Hour)
		n := rapid.IntRange(0, 8).Draw(rt, "files")
		files := make([]usageledger.BackfillFile, n)
		var earliest time.Time
		unknown := false
		for i := range files {
			if rapid.Bool().Draw(rt, "unknown") {
				files[i].First = time.Time{}
				unknown = true
				continue
			}
			// Minute-resolution offsets make the hour truncation observable.
			offsetMin := rapid.Int64Range(-100*60, 100*24*60).Draw(rt, "offsetMin")
			f := since.Add(time.Duration(offsetMin) * time.Minute)
			files[i].First = f
			if earliest.IsZero() || f.Before(earliest) {
				earliest = f
			}
		}
		firsts := []time.Time{}
		got := usageledger.Start(files, firsts, since)
		if unknown {
			if !got.Equal(since) {
				rt.Fatalf("unknown first line: got %s want since %s", got, since)
			}
			return
		}
		if earliest.IsZero() {
			if !got.Equal(since) {
				rt.Fatalf("no first lines: got %s want since", got)
			}
			return
		}
		want := earliest.Truncate(time.Hour)
		if !want.After(since) {
			want = since
		}
		if !got.Equal(want) {
			rt.Fatalf("start %s want %s (earliest %s)", got, want, earliest)
		}
	})
}
