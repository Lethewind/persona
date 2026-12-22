package todolist

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

type row struct {
	id       string
	active   bool
	done     *time.Time
	parents  []string
	requires []string
	provides []string
}

func meta(r *row) Meta {
	m := NewMeta(r.id, r.active, r.done, r.parents)
	for _, token := range r.requires {
		m.RequireLeader(token)
	}
	for _, token := range r.provides {
		m.ProvideLeader(token)
	}
	return m
}

func ids(rows []*row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.id
	}
	return out
}

func TestParseAndCutoff(t *testing.T) {
	for _, raw := range []string{"", "all"} {
		if hot, err := Parse(raw); err != nil || hot {
			t.Fatalf("Parse(%q) = %v, %v", raw, hot, err)
		}
	}
	if hot, err := Parse("30d"); err != nil || !hot {
		t.Fatalf("Parse(30d) = %v, %v", hot, err)
	}
	if _, err := Parse("forever"); err == nil {
		t.Fatal("invalid window was accepted")
	}
	now := time.Date(2026, 12, 31, 23, 59, 59, 123, time.FixedZone("test", 3600))
	want := now.UTC().Truncate(time.Hour).Add(-30 * 24 * time.Hour)
	if got := Cutoff(now); !got.Equal(want) || got.Location() != time.UTC {
		t.Fatalf("Cutoff = %v, want %v", got, want)
	}
}

func TestSelectRetainsClosedAncestorsAndLeaderChain(t *testing.T) {
	now := time.Now()
	cutoff := now.Round(0).Add(-30 * 24 * time.Hour)
	old := cutoff.Add(-24 * time.Hour)
	recent := cutoff.Add(time.Hour)
	rows := []*row{
		{id: "old-unrelated", done: &old, provides: []string{"leader:other"}},
		{id: "old-root", done: &old, provides: []string{"leader:private"}},
		{id: "old-parent", done: &old, parents: []string{"old-root"}},
		{id: "active-child", active: true, parents: []string{"old-parent"}, requires: []string{"leader:private"}},
		{id: "recent-closed", done: &recent},
	}
	selected, boundary, more := Select(rows, cutoff, meta)
	if got, want := ids(selected), []string{"old-root", "old-parent", "active-child", "recent-closed"}; !slices.Equal(got, want) {
		t.Fatalf("selected ids = %v, want %v", got, want)
	}
	if !more || boundary != nil {
		t.Fatalf("boundary = %v, more = %v; the first row is omitted", boundary, more)
	}
}

func TestSelectRetainsEveryMatchingOwnerCandidate(t *testing.T) {
	old := time.Now().Add(-100 * 24 * time.Hour)
	rows := []*row{
		{id: "cold-unrelated", done: &old},
		{id: "leader-z", done: &old, provides: []string{"agent:m1/s1"}},
		{id: "leader-a", done: &old, provides: []string{"agent:m1/s1"}},
		{id: "worker", active: true, requires: []string{"agent:m1/s1"}},
	}
	selected, _, more := Select(rows, old.Add(90*24*time.Hour), meta)
	if got, want := ids(selected), []string{"leader-z", "leader-a", "worker"}; !more || !slices.Equal(got, want) {
		t.Fatalf("owner candidates = %v, more %v", got, more)
	}
}

func TestSelectRoundZeroBoundaryAndCycles(t *testing.T) {
	now := time.Now()
	cutoff := now.Round(0)
	before := cutoff.Add(-time.Nanosecond)
	rows := []*row{
		{id: "a", done: &cutoff, parents: []string{"b"}},
		{id: "b", done: &before, parents: []string{"a"}},
		{id: "cold", done: &before},
	}
	selected, _, more := Select(rows, cutoff, meta)
	if got, want := ids(selected), []string{"a", "b"}; !more || !slices.Equal(got, want) {
		t.Fatalf("boundary/cycle selection = %v, more %v", got, more)
	}
	all, _, more := Select(rows, time.Time{}, meta)
	if more || len(all) != len(rows) {
		t.Fatalf("explicit full read returned %d rows, more %v", len(all), more)
	}
}

func TestSelectActiveFailedStartSurvives(t *testing.T) {
	old := time.Now().Add(-365 * 24 * time.Hour)
	rows := []*row{{id: "failed-but-active", active: true, done: &old}, {id: "closed", done: &old}}
	selected, _, more := Select(rows, old.Add(24*time.Hour), meta)
	if !more || len(selected) != 1 || selected[0].id != "failed-but-active" {
		t.Fatalf("active selection = %v, more %v", ids(selected), more)
	}
}

func TestLimitClosedKeepsOpenRowsAndBoundary(t *testing.T) {
	rows := []*row{{id: "closed-1"}, {id: "open", active: true}, {id: "closed-2"}, {id: "closed-3"}}
	closed := func(r *row) bool { return !r.active }
	selected, boundary, more := LimitClosed(rows, 2, closed)
	if got, want := ids(selected), []string{"closed-1", "open", "closed-2"}; !more || boundary.id != "closed-2" || !slices.Equal(got, want) {
		t.Fatalf("limited rows = %v, boundary %q, more %v", got, boundary.id, more)
	}
	all, _, more := LimitClosed(rows, 3, closed)
	if more || len(all) != len(rows) {
		t.Fatalf("complete limit returned %d rows, more %v", len(all), more)
	}
}

func benchmarkRows(n int) []*row {
	rows := make([]*row, 0, n+2)
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		rows = append(rows, &row{id: fmt.Sprintf("closed-%04d", i), done: &old, parents: []string{fmt.Sprintf("closed-%04d", max(0, i-1))}})
	}
	rows = append(rows, &row{id: "active", active: true, parents: []string{fmt.Sprintf("closed-%04d", n-1)}})
	return rows
}

func BenchmarkSelect5000Hot(b *testing.B) {
	rows := benchmarkRows(5000)
	cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	b.ReportAllocs()
	for b.Loop() {
		selected, _, more := Select(rows, cutoff, meta)
		if more || len(selected) != len(rows) {
			b.Fatalf("selected %d rows", len(selected))
		}
	}
}

func BenchmarkSelect5000Cold(b *testing.B) {
	rows := benchmarkRows(5000)
	cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rows[len(rows)-1].parents = nil
	b.ReportAllocs()
	for b.Loop() {
		selected, _, more := Select(rows, cutoff, meta)
		if !more || len(selected) != 1 {
			b.Fatalf("selected %d rows", len(selected))
		}
	}
}

func TestSelectBoundaryPrecedesFirstOmittedRow(t *testing.T) {
	cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	old := cutoff.Add(-10 * 24 * time.Hour)
	recent := cutoff.Add(24 * time.Hour)
	// Newest first: a long-lived row closed recently sits below cold rows created after it.
	rows := []*row{
		{id: "new-active", active: true},
		{id: "cold-1", done: &old},
		{id: "cold-2", done: &old},
		{id: "long-lived-recent", done: &recent},
		{id: "cold-3", done: &old},
	}
	selected, boundary, more := Select(rows, cutoff, meta)
	if got, want := ids(selected), []string{"new-active", "long-lived-recent"}; !more || !slices.Equal(got, want) {
		t.Fatalf("selected = %v, more %v", got, more)
	}
	// A continuation after the boundary must still reach every omitted row.
	if boundary.id != "new-active" {
		t.Fatalf("boundary = %q, want the row before the first omitted row", boundary.id)
	}
	index := slices.IndexFunc(rows, func(r *row) bool { return r.id == boundary.id })
	for i, r := range rows {
		if !slices.ContainsFunc(selected, func(s *row) bool { return s.id == r.id }) && i <= index {
			t.Fatalf("omitted row %q is not after the boundary", r.id)
		}
	}
}

func TestSelectBoundaryEmptyWhenFirstRowIsOmitted(t *testing.T) {
	cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	old := cutoff.Add(-time.Hour)
	rows := []*row{{id: "cold", done: &old}, {id: "open", active: true}}
	_, boundary, more := Select(rows, cutoff, meta)
	if !more || boundary != nil {
		t.Fatalf("boundary = %v, more %v; an empty boundary means continue from the start", boundary, more)
	}
}

func TestParseQueryRejectsCombinations(t *testing.T) {
	if hot, err := ParseQuery("30d", false); err != nil || !hot {
		t.Fatalf("30d alone = %v, %v", hot, err)
	}
	if hot, err := ParseQuery("", true); err != nil || hot {
		t.Fatalf("paged read without a window = %v, %v", hot, err)
	}
	for _, raw := range []string{"30d", "bogus", "-1", "0", "9999999999d", "30D"} {
		if _, err := ParseQuery(raw, true); err == nil {
			t.Fatalf("ParseQuery(%q, combined) was accepted", raw)
		}
	}
	for _, raw := range []string{"bogus", "-1", "0", "9999999999d", "30D", " 30d"} {
		if _, err := ParseQuery(raw, false); err == nil {
			t.Fatalf("ParseQuery(%q) was accepted", raw)
		}
	}
}

func TestColdComparesAgainstTheHourlyCutoff(t *testing.T) {
	now := time.Now()
	if Cold(now.Add(-29 * 24 * time.Hour)) {
		t.Fatal("work created 29 days ago is inside the window")
	}
	if !Cold(now.Add(-32 * 24 * time.Hour)) {
		t.Fatal("work created 32 days ago is outside the window")
	}
}
