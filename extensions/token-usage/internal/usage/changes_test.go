package usage

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func comparisonDay(date, machine string, buckets ...store.Bucket) store.Day {
	return store.Day{Date: date, Machine: machine, Buckets: buckets}
}

func compareFixture(t *testing.T, st *store.State, q ChangeQuery) ChangeReport {
	t.Helper()
	got, err := Compare(st, today(), loc, q)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCompareThroughLastDayBeforeSkippedDate(t *testing.T) {
	zone, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatal(err)
	}
	// December 30 did not exist here. Adding a local day to the 29th
	// would give the wrong exclusive boundary for the stored date labels.
	now := time.Date(2011, time.December, 31, 1, 0, 0, 0, zone)
	q := ChangeQuery{Days: 1, Dim: "model", Metric: "tokens", N: 1,
		Through: time.Date(2011, time.December, 29, 12, 0, 0, 0, zone)}
	r, err := Compare(&store.State{}, now, zone, q)
	if err != nil || r.Previous.EndDate != "2011-12-28" || r.Recent.EndDate != "2011-12-29" {
		t.Fatalf("wrong calendar dates: %+v, %v", r, err)
	}
	q.Through = now
	if _, err := Compare(&store.State{}, now, zone, q); err == nil {
		t.Fatal("accepted a partial day")
	}
}

func TestCompareRetainsBothSidesOfAnOffsettingChange(t *testing.T) {
	st := &store.State{Days: []store.Day{
		comparisonDay("2026-11-11", "a",
			store.Bucket{Model: "steady", Input: 10000, Requests: 30},
			store.Bucket{Model: "old", CacheRead: 110, Output: 40, Requests: 2},
			store.Bucket{Model: "shared", Input: 100, Requests: 3}),
		comparisonDay("2026-11-12", "a",
			store.Bucket{Model: "steady", Input: 9990, Output: 10, Requests: 25},
			store.Bucket{Model: "shared", Input: 75, CacheWrite: 75, Requests: 2}),
		comparisonDay("2026-11-12", "b", store.Bucket{Model: "new", Output: 100, Requests: 4}),
		comparisonDay("2026-11-13", "a", store.Bucket{Model: "today", Input: 90000}),
	}}
	got := compareFixture(t, st, ChangeQuery{Days: 1, Dim: "model", Metric: "tokens", N: 5})
	if got.Previous.Total.TokenCount != 10250 || got.Recent.Total.TokenCount != 10250 ||
		got.Delta.TokenCount != 0 || got.Delta.Requests != -4 || got.Recent.RecordedDays != 1 ||
		got.Previous.RecordedDays != 1 || got.TotalGroups != 4 {
		t.Fatalf("wrong scope or change: %+v", got)
	}
	up, down := got.Increases, got.Decreases
	if up.Groups != 2 || down.Groups != 1 || got.Unchanged.Groups != 1 || len(up.Top) != 2 || len(down.Top) != 1 ||
		up.Delta.TokenCount != 150 || down.Delta.TokenCount != -150 {
		t.Fatalf("lost offsetting groups: %+v", got)
	}
	first, second, old := up.Top[0], up.Top[1], down.Top[0]
	if first.Name != "new" || first.Seen != "recent_only" || first.MetricDelta != 100 ||
		second.Name != "shared" || second.Seen != "both" || second.MetricDelta != 50 ||
		second.Delta.Input != -25 || second.Delta.CacheWrite != 75 || second.Previous.TokenCount != 100 ||
		second.Recent.TokenCount != 150 || old.Name != "old" || old.Seen != "previous_only" || old.Delta.Output != -40 {
		t.Fatalf("wrong contributors: %+v, %+v, %+v", first, second, old)
	}
	if got.Unchanged.Delta.Input != -10 || got.Unchanged.Delta.Output != 10 || got.Unchanged.Delta.Requests != -5 {
		t.Fatalf("stable token total conceals a different mix: %+v", got.Unchanged)
	}
}

func TestCompareRanksBothTailsAndAccountsForTies(t *testing.T) {
	st := &store.State{}
	for i, name := range []string{"z", "b", "a", "d", "c", "e", "f", "g"} {
		change := []int64{30, 10, 10, -12, -12, -40, 5, -5}[i]
		st.Days = append(st.Days,
			comparisonDay("2026-11-11", name, store.Bucket{Input: 50, Requests: 1}),
			comparisonDay("2026-11-12", name, store.Bucket{Input: 50 + change, Requests: 2}))
	}
	q := ChangeQuery{Days: 1, Dim: "machine", Metric: "in", N: 2}
	got := compareFixture(t, st, q)
	up, down := got.Increases, got.Decreases
	if len(up.Top) != 2 || len(down.Top) != 2 || up.Top[0].Name != "z" || up.Top[1].Name != "a" ||
		down.Top[0].Name != "e" || down.Top[1].Name != "c" || up.OtherGroups != 2 || down.OtherGroups != 2 ||
		up.OmittedTies != 1 || down.OmittedTies != 1 ||
		up.OtherDelta.Input != 15 || down.OtherDelta.Input != -17 || down.OtherDelta.Requests != 2 ||
		up.Delta.Input != 55 || down.Delta.Input != -69 || got.Delta.Input != -14 || got.Delta.Requests != 8 {
		t.Fatalf("bounded report: %+v", got)
	}
	slices.Reverse(st.Days)
	if !reflect.DeepEqual(got, compareFixture(t, st, q)) {
		t.Fatal("ordering depends on store or map traversal")
	}
	q.N = 1
	small := compareFixture(t, st, q)
	if small.Increases.OtherDelta.Input != 25 || small.Decreases.OtherDelta.Input != -29 ||
		small.Increases.OmittedTies != 0 || small.Decreases.OmittedTies != 0 ||
		small.Increases.Top[0] != up.Top[0] || small.Decreases.Top[0] != down.Top[0] ||
		small.Increases.Delta != up.Delta || small.Decreases.Delta != down.Delta || small.Delta != got.Delta {
		t.Fatalf("changing the limit changed the accounting: %+v", small)
	}
}

func TestDirectionTracksTiesAsTheCutoffMoves(t *testing.T) {
	// A map can yield equal changes in any name order. Exercise both a new
	// row falling outside the limit and a visible row becoming hidden.
	steps := []struct {
		name   string
		change int64
		hidden int
	}{
		{"b", 5, 0}, {"c", 5, 0}, {"d", 5, 1}, {"a", 5, 2},
		{"e", 8, 3}, {"f", 1, 3}, {"g", 9, 0}, {"h", 8, 1},
	}
	for _, sign := range []int64{1, -1} {
		var side Direction
		for _, step := range steps {
			side.include(Contributor{Name: step.name, MetricDelta: sign * step.change}, 2)
			if side.OmittedTies != step.hidden || len(side.Top) > 2 {
				t.Fatalf("after %s (sign %d): got %d hidden, want %d, top %v", step.name, sign, side.OmittedTies, step.hidden, side.Top)
			}
		}
	}
}

func TestCompareMetricSelectsDirectionWithoutDroppingOtherCounters(t *testing.T) {
	st := &store.State{Days: []store.Day{
		comparisonDay("2026-11-11", "a", store.Bucket{Model: "m", Input: 20, CacheRead: 12, CacheWrite: 5, Output: 2, Requests: 1}),
		comparisonDay("2026-11-12", "a", store.Bucket{Model: "m", Input: 10, CacheRead: 14, CacheWrite: 2, Output: 4, Requests: 3}),
	}}
	for metric, delta := range map[string]int64{"tokens": -9, "in": -10, "out": 2, "cache_write": -3, "cache_read": 2, "req": 2} {
		got := compareFixture(t, st, ChangeQuery{Days: 1, Dim: "model", Metric: metric, N: 1})
		side, other := got.Increases, got.Decreases
		if delta < 0 {
			side, other = other, side
		}
		if len(side.Top) != 1 || side.Top[0].MetricDelta != delta || side.Top[0].Delta != got.Delta ||
			got.Delta.TokenCount != -9 || got.Delta.Requests != 2 || other.Groups != 0 || len(other.Top) != 0 {
			t.Errorf("%s: %+v", metric, got)
		}
	}
}

func TestCompareCalendarWindowsUseStoredDatesAcrossClockChanges(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ at, old, prior, start, end string }{
		{"2024-03-11T04:01:00Z", "2024-03-07", "2024-03-08", "2024-03-09", "2024-03-10"},
		{"2024-11-04T04:59:00Z", "2024-10-30", "2024-10-31", "2024-11-01", "2024-11-02"},
		{"2024-03-01T05:00:00Z", "2024-02-26", "2024-02-27", "2024-02-28", "2024-02-29"},
		{"2027-01-02T06:00:00Z", "2026-12-29", "2026-12-30", "2026-12-31", "2027-01-01"},
	} {
		now, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		st := &store.State{Days: []store.Day{
			comparisonDay(tc.old, "a", store.Bucket{Input: 8}),
			comparisonDay(tc.prior, "a", store.Bucket{Input: 4}),
			comparisonDay(tc.start, "a", store.Bucket{Input: 2}),
			comparisonDay(tc.end, "a", store.Bucket{Input: 1}),
			comparisonDay(now.In(zone).Format(time.DateOnly), "a", store.Bucket{Input: 500}),
			comparisonDay("2024-02-30", "a", store.Bucket{Input: 1000}),
		}}
		r, err := Compare(st, now, zone, ChangeQuery{Days: 2, Dim: "machine", Metric: "tokens", N: 1})
		if err != nil || r.TimeZone != zone.String() || r.Previous.StartDate != tc.old || r.Previous.EndDate != tc.prior ||
			r.Recent.StartDate != tc.start || r.Recent.EndDate != tc.end || r.Delta.TokenCount != -9 ||
			r.Recent.RecordedDays != 2 || r.Previous.RecordedDays != 2 {
			t.Errorf("at %s: %+v, %v", tc.at, r, err)
		}
	}
}

func TestCompareFiltersCountOnlyMatchingDaysAndPreserveTerminal(t *testing.T) {
	model, machine, terminal := "m", "a", ""
	st := &store.State{Days: []store.Day{
		comparisonDay("2026-10-30", "a", store.Bucket{Model: "m", Input: 100}),
		comparisonDay("2026-11-03", "a", store.Bucket{Model: "other", Input: 900}),
		comparisonDay("2026-11-04", "a", store.Bucket{Model: "m", Input: 20, Launcher: "cli"}),
		comparisonDay("2026-11-12", "a", store.Bucket{Model: "m", Input: 50}, store.Bucket{Model: "m", Launcher: "cli", Input: 100}),
		comparisonDay("2026-11-12", "b", store.Bucket{Model: "m", Input: 200}),
		comparisonDay("2026-11-11", "b", store.Bucket{Model: "m", Input: 300}),
		comparisonDay("2026-10-29", "a", store.Bucket{Model: "m", Input: 1000}),
	}}
	st.Days[0].Hourly, st.Days[1].Hourly = true, true
	q := ChangeQuery{Days: 7, Dim: "launcher", Metric: "tokens", N: 3, ExactFilter: ExactFilter{Machine: &machine, Model: &model, Launcher: &terminal}}
	r := compareFixture(t, st, q)
	if r.Previous.RecordedDays != 1 || r.Previous.HourlyDays != 1 || r.Recent.RecordedDays != 1 || r.Recent.HourlyDays != 0 ||
		r.Delta.TokenCount != -50 || r.TotalGroups != 1 || len(r.Decreases.Top) != 1 || r.Decreases.Top[0].Name != "" {
		t.Fatalf("terminal scope: %+v", r)
	}
	q.Launcher = nil
	r = compareFixture(t, st, q)
	if r.Previous.RecordedDays != 2 || r.Recent.RecordedDays != 1 || r.Delta.TokenCount != 30 ||
		len(r.Increases.Top) != 1 || r.Increases.Top[0].Name != "cli" {
		t.Fatalf("all launchers: %+v", r)
	}
	q.Machine = nil
	r = compareFixture(t, st, q)
	if r.Recent.RecordedDays != 2 || r.Recent.Total.TokenCount != 650 || r.Previous.Total.TokenCount != 120 {
		t.Fatalf("computer/date deduplication: %+v", r)
	}
	unseen := "unrecorded"
	q.Model = &unseen
	r = compareFixture(t, st, q)
	if r.Previous.RecordedDays != 0 || r.Recent.RecordedDays != 0 || r.TotalGroups != 0 ||
		r.Increases.Top == nil || r.Decreases.Top == nil {
		t.Fatalf("no matches are not evidence of activity: %+v", r)
	}
}

func TestCompareExactIntegersAndRejectedCounters(t *testing.T) {
	q := ChangeQuery{Days: 1, Dim: "model", Metric: "tokens", N: 2}
	st := &store.State{Days: []store.Day{
		comparisonDay("2026-11-11", "a", store.Bucket{Model: "a", Input: math.MaxInt64, Requests: math.MaxInt}),
		comparisonDay("2026-11-12", "b", store.Bucket{Model: "b", Output: math.MaxInt64 - 1, Requests: math.MaxInt - 1}),
	}}
	got := compareFixture(t, st, q)
	if got.Delta.TokenCount != -1 || got.Delta.Requests != -1 || got.Decreases.Delta.TokenCount != -math.MaxInt64 ||
		got.Increases.Delta.TokenCount != math.MaxInt64-1 {
		t.Fatalf("integer precision lost: %+v", got)
	}
	for _, invalid := range []store.Bucket{
		{Input: -1}, {Output: -1}, {CacheRead: -1}, {CacheWrite: -1}, {Requests: -1},
		{CacheRead: 1}, {Requests: 1}, {Input: math.MaxInt64, Output: 1},
	} {
		st.Days[0].Buckets = append(st.Days[0].Buckets[:1], invalid)
		if report, err := Compare(st, today(), loc, q); err == nil || !reflect.DeepEqual(report, ChangeReport{}) {
			t.Errorf("accepted invalid totals or returned a partial report for %+v", invalid)
		}
	}
}

func TestCompareRejectsUnboundedGroupNamesAndCounts(t *testing.T) {
	q := ChangeQuery{Days: 1, Dim: "model", Metric: "tokens", N: 1}
	day := comparisonDay("2026-11-12", "a", store.Bucket{Model: strings.Repeat("z", maxChangeNameBytes+1), Input: 1})
	st := &store.State{Days: []store.Day{day}}
	if _, err := Compare(st, today(), loc, q); err == nil || strings.Contains(err.Error(), "zzz") {
		t.Fatalf("unbounded or reflected label: %v", err)
	}
	st.Days[0].Buckets = nil
	for i := 0; i <= maxChangeGroups; i++ {
		st.Days[0].Buckets = append(st.Days[0].Buckets, store.Bucket{Model: "m" + string(rune(0x4e00+i)), Input: 1})
	}
	if _, err := Compare(st, today(), loc, q); err == nil {
		t.Fatal("silently returned partial rankings beyond the group limit")
	}
}

// Compare against the independent summary path on a small, mixed history.
// Even the columns that were not used for ranking must reconcile.
func TestChangeReportsReconcileWithExistingUsageTotals(t *testing.T) {
	st := &store.State{}
	for daysAgo := 0; daysAgo <= 15; daysAgo++ {
		if daysAgo == 2 || daysAgo == 12 {
			continue
		}
		for i, machine := range []string{"one", "two", "three"} {
			day := store.Day{Machine: machine, Date: today().AddDate(0, 0, -daysAgo).Format(time.DateOnly), Hourly: daysAgo > 8}
			for j, model := range []string{"a", "b", "c", "d"} {
				k := int64(daysAgo*11 + i*7 + j*13)
				day.Buckets = append(day.Buckets, store.Bucket{
					Model: model, Launcher: []string{"", "cli", "editor"}[(daysAgo+i+j)%3],
					Input: k % 17, Output: k % 7, CacheWrite: k % 11, CacheRead: k % 23, Requests: 1 + int(k%3),
				})
			}
			st.Days = append(st.Days, day)
		}
	}
	sum := func(a, b Tokens) Tokens {
		return Tokens{Input: a.Input + b.Input, Output: a.Output + b.Output, CacheRead: a.CacheRead + b.CacheRead,
			CacheWrite: a.CacheWrite + b.CacheWrite, Requests: a.Requests + b.Requests}
	}
	baseline := Summarize(st, today().AddDate(0, 0, -1), 7, loc, Filter{})
	for _, dim := range ChangeDimensions() {
		for _, metric := range ChangeMetrics() {
			r := compareFixture(t, st, ChangeQuery{Dim: dim, Metric: metric, N: 1, Days: 7})
			if r.Previous.Total.Tokens != baseline.Before || r.Recent.Total.Tokens != baseline.Total ||
				r.Previous.RecordedDays != 6 || r.Recent.RecordedDays != 6 {
				t.Fatalf("%s/%s disagrees with summary: %+v", dim, metric, r)
			}
			total := sum(baseline.Before, r.Unchanged.Delta.Tokens)
			groups := r.Unchanged.Groups
			for _, side := range []Direction{r.Increases, r.Decreases} {
				subtotal := side.OtherDelta.Tokens
				for _, row := range side.Top {
					subtotal = sum(subtotal, row.Delta.Tokens)
				}
				if subtotal != side.Delta.Tokens || side.OtherGroups+len(side.Top) != side.Groups {
					t.Fatalf("%s/%s truncated counts: %+v", dim, metric, side)
				}
				total = sum(total, subtotal)
				groups += side.Groups
			}
			if total != baseline.Total || groups != r.TotalGroups {
				t.Fatalf("%s/%s did not reconcile: %+v", dim, metric, r)
			}
		}
	}
}
