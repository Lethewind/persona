package historyread

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

var base = time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)

// item makes an item of source src at minute m before base.
func item(src string, m int, id string) sessionhistory.Item[string] {
	return sessionhistory.NewItem(sessionhistory.NewKey(base.Add(-time.Duration(m)*time.Minute).UnixMilli(), src+"\x00"+id), src+"/"+id)
}

// pager is a source with its own (offset) cursor, newest first, answering at most each page's limit.
func pager(all []sessionhistory.Item[string]) Fetch[string] {
	all = sessionhistory.Sorted(all)
	return func(_ context.Context, q historywire.Query, cursor string) (Page[string], error) {
		var in []sessionhistory.Item[string]
		for _, it := range all {
			if it.Key.Millis >= q.Since.UnixMilli() && it.Key.Millis < q.Until.UnixMilli() {
				in = append(in, it)
			}
		}
		from, _ := strconv.Atoi(cursor)
		to := min(len(in), from+q.Limit)
		page := Page[string]{items: in[from:to], complete: true}
		if to < len(in) {
			page.next = strconv.Itoa(to)
		}
		return page, nil
	}
}

// Several sources merged page by page, each paged with its own cursor: every item once, in order, whatever the
// page size, ties on the same millisecond included.
func TestHistoryCollectAndMergeListEverySourceInFull(t *testing.T) {
	var sources [][]sessionhistory.Item[string]
	want := 0
	for s, n := range []int{450, 3, 0, 120} {
		var list []sessionhistory.Item[string]
		for i := 0; i < n; i++ {
			list = append(list, item(fmt.Sprint("src", s), i/5+s, fmt.Sprintf("%04d", i))) // five share each minute
		}
		sources = append(sources, list)
		want += n
	}
	q, _ := historywire.Parse(base.Add(-90*24*time.Hour).Format(time.RFC3339), base.Add(time.Minute).Format(time.RFC3339), "", 50, base)
	for _, limit := range []int{1, 7, 50, 500} {
		q.Limit = limit
		var got []sessionhistory.Item[string]
		q.After = nil
		for page := 0; ; page++ {
			if page > 1000 {
				t.Fatal("no last page")
			}
			var parts []sessionhistory.Part[string]
			for _, list := range sources {
				part, complete, err := Collect(context.Background(), pager(list), q)
				if err != nil || !complete {
					t.Fatal(err, complete)
				}
				parts = append(parts, part)
			}
			items, next := sessionhistory.Merge(parts, limit)
			if len(items) == 0 && next != nil {
				t.Fatal("an empty page that says there is more")
			}
			got = append(got, items...)
			if next == nil {
				break
			}
			q.After = &historywire.Cursor{T: next.Millis, K: next.Name}
		}
		if len(got) != want {
			t.Fatalf("limit %d: %d items, want %d", limit, len(got), want)
		}
		seen := map[string]bool{}
		for i, it := range got {
			if seen[it.V] {
				t.Fatalf("limit %d: %s twice", limit, it.V)
			}
			seen[it.V] = true
			if i > 0 && !got[i-1].Key.Before(it.Key) {
				t.Fatalf("limit %d: out of order at %d", limit, i)
			}
		}
	}
}

// A source that never ends its pages is read a bounded number of times and said to have more.
func TestHistoryCollectIsBounded(t *testing.T) {
	calls := 0
	fetch := func(_ context.Context, q historywire.Query, cursor string) (Page[string], error) {
		calls++
		return Page[string]{next: fmt.Sprint(calls)}, nil
	}
	q, _ := historywire.Parse("2026-08-21T00:00:00Z", "", "", 10, base)
	part, _, err := Collect(context.Background(), fetch, q)
	if err != nil || !part.More || calls != collectPages {
		t.Fatalf("calls %d more %v err %v", calls, part.More, err)
	}
}

// Collect keeps how far a source read when every row past its last item was left out, over its bounded pages.
func TestHistoryCollectReachesPastRowsLeftOut(t *testing.T) {
	calls := 0
	fetch := func(_ context.Context, q historywire.Query, cursor string) (Page[string], error) {
		calls++
		k := item("a", calls, "x").Key
		return Page[string]{next: fmt.Sprint(calls), reached: &k}, nil
	}
	q, _ := historywire.Parse("2026-08-21T00:00:00Z", "", "", 10, base)
	part, _, err := Collect(context.Background(), fetch, q)
	if err != nil || !part.More || len(part.Items) != 0 || part.Reached == nil || *part.Reached != item("a", collectPages, "x").Key {
		t.Fatalf("more %v items %d reached %v err %v", part.More, len(part.Items), part.Reached, err)
	}
}

func TestHistoryCollectRepeatedCursorMarksIncomplete(t *testing.T) {
	calls := 0
	fetch := func(_ context.Context, _ historywire.Query, cursor string) (Page[string], error) {
		calls++
		p := NewPage[string]("stuck", true)
		if calls == 1 {
			p.Add(item("a", 1, "1").Key, "a/1")
		}
		return p, nil
	}
	q, _ := historywire.Parse("2026-08-21T00:00:00Z", "", "", 10, base)
	part, complete, err := Collect(context.Background(), fetch, q)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 calls before detecting repeated cursor, got %d", calls)
	}
	if complete {
		t.Fatal("repeated non-empty cursor must report complete=false")
	}
	if part.More || len(part.Items) != 1 {
		t.Fatalf("more=%v items=%d, want more=false items=1", part.More, len(part.Items))
	}
}

func TestHistoryCollectCyclingCursorStopsEarlyAndMarksIncomplete(t *testing.T) {
	calls := 0
	fetch := func(_ context.Context, _ historywire.Query, cursor string) (Page[string], error) {
		calls++
		switch cursor {
		case "":
			p := NewPage[string]("c1", true)
			p.Add(item("a", 1, "1").Key, "a/1")
			return p, nil
		case "c1":
			p := NewPage[string]("c2", true)
			p.Add(item("a", 2, "2").Key, "a/2")
			return p, nil
		default:
			return NewPage[string]("c1", true), nil
		}
	}
	q, _ := historywire.Parse("2026-08-21T00:00:00Z", "", "", 10, base)
	part, complete, err := Collect(context.Background(), fetch, q)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if calls != 3 {
		t.Fatalf("expected 3 calls before detecting cursor cycle, got %d", calls)
	}
	if complete {
		t.Fatal("cycling cursor must report complete=false")
	}
	if part.More || len(part.Items) != 2 {
		t.Fatalf("more=%v items=%d, want more=false items=2", part.More, len(part.Items))
	}
}

func TestHistoryCollectAndAnswerNonPositiveLimit(t *testing.T) {
	since := base.Add(-time.Hour)
	until := base.Add(time.Minute)
	rowKey := sessionhistory.NewKey(base.UnixMilli(), "src\x00s1")
	reachedKey := sessionhistory.NewKey(base.Add(-time.Minute).UnixMilli(), "src\x00s2")
	nonEmptyPart := sessionhistory.After([]sessionhistory.Item[historywire.Row]{
		sessionhistory.NewItem(rowKey, historywire.Row{
			Session:  proto.Session{SessionID: "s1"},
			Source:   historywire.SourceClaude,
			ActiveAt: base,
		}),
	}, nil)
	nonEmptyPart.More = true
	nonEmptyPart.Reached = &reachedKey
	sources := []historywire.SourceState{{Source: historywire.SourceClaude, Honored: true, Complete: true}}

	for _, limit := range []int{0, -1, -100} {
		for _, withAfter := range []bool{false, true} {
			t.Run(fmt.Sprintf("limit_%d_after_%v", limit, withAfter), func(t *testing.T) {
				calls := 0
				fetch := func(_ context.Context, sub historywire.Query, _ string) (Page[historywire.Row], error) {
					calls++
					t.Fatalf("unexpected fetch call when q.Limit=%d (sub.Limit=%d)", limit, sub.Limit)
					return Page[historywire.Row]{}, nil
				}
				q := historywire.Query{
					Since: since,
					Until: until,
					Limit: limit,
				}
				if withAfter {
					q.After = &historywire.Cursor{T: base.UnixMilli(), K: "src\x00s0"}
				}

				part, complete, err := Collect(context.Background(), fetch, q)
				if err != nil {
					t.Fatalf("Collect(limit=%d) err=%v, want nil", limit, err)
				}
				if !complete {
					t.Fatalf("Collect(limit=%d) complete=false, want true", limit)
				}
				if calls != 0 {
					t.Fatalf("Collect(limit=%d) calls=%d, want 0", limit, calls)
				}
				if len(part.Items) != 0 || part.More || part.Reached != nil {
					t.Fatalf("Collect(limit=%d) part=%+v, want empty Part", limit, part)
				}

				ansFromCollect := Answer([]sessionhistory.Part[historywire.Row]{part}, sources, limit)
				if len(ansFromCollect.Rows) != 0 || ansFromCollect.NextCursor != "" || !ansFromCollect.Complete {
					t.Fatalf("Answer(fromCollect, limit=%d) = %+v, want empty rows and cursor", limit, ansFromCollect)
				}

				ansFromNonEmpty := Answer([]sessionhistory.Part[historywire.Row]{nonEmptyPart}, sources, limit)
				if len(ansFromNonEmpty.Rows) != 0 || ansFromNonEmpty.NextCursor != "" || !ansFromNonEmpty.Complete {
					t.Fatalf("Answer(nonEmpty, limit=%d) = %+v, want empty rows and cursor", limit, ansFromNonEmpty)
				}
			})
		}
	}
}

func TestHistoryCollectAndAnswerSameMillisecondPaginationBoundary(t *testing.T) {
	sameTime := base.Add(-10 * time.Minute)
	sameMS := sameTime.UnixMilli()
	since := base.Add(-time.Hour)
	until := base.Add(time.Minute)

	makeRow := func(src, id string, at time.Time) sessionhistory.Item[historywire.Row] {
		row := historywire.Row{
			Session:  proto.Session{SessionID: id},
			Source:   src,
			ActiveAt: at,
		}
		return sessionhistory.NewItem(sessionhistory.NewKey(at.UnixMilli(), src+"\x00"+id), row)
	}

	// Verify Collect brings sub.Until to after.Millis+1 and breaks same-millisecond ties by Name.
	var gotSubUntil time.Time
	singleFetch := func(_ context.Context, sub historywire.Query, _ string) (Page[historywire.Row], error) {
		gotSubUntil = sub.Until
		p := NewPage[historywire.Row]("", true)
		for _, it := range []sessionhistory.Item[historywire.Row]{
			makeRow("claude", "a", sameTime),
			makeRow("claude", "m", sameTime),
			makeRow("claude", "z", sameTime),
			makeRow("claude", "older", sameTime.Add(-time.Millisecond)),
		} {
			if it.Key.Millis >= sub.Since.UnixMilli() && it.Key.Millis < sub.Until.UnixMilli() {
				p.Add(it.Key, it.V)
			}
		}
		return p, nil
	}
	part, complete, err := Collect(context.Background(), singleFetch, historywire.Query{
		Since: since,
		Until: until,
		After: &historywire.Cursor{T: sameMS, K: "claude\x00m"},
		Limit: 2,
	})
	if err != nil || !complete {
		t.Fatalf("Collect err=%v complete=%v", err, complete)
	}
	if wantUntil := time.UnixMilli(sameMS + 1); !gotSubUntil.Equal(wantUntil) {
		t.Fatalf("sub.Until=%v, want %v (sameMS+1)", gotSubUntil, wantUntil)
	}
	if len(part.Items) != 2 || part.Items[0].V.Session.SessionID != "z" || part.Items[1].V.Session.SessionID != "older" {
		t.Fatalf("same-ms Collect items=%+v, want [z, older]", part.Items)
	}

	// Full multi-source pagination across same-millisecond boundaries via Collect + Answer.
	srcA := []sessionhistory.Item[historywire.Row]{
		makeRow("claude", "00_new", sameTime.Add(time.Millisecond)),
		makeRow("claude", "01_a", sameTime),
		makeRow("claude", "03_c", sameTime),
		makeRow("claude", "05_e", sameTime),
		makeRow("claude", "07_old", sameTime.Add(-time.Millisecond)),
	}
	srcB := []sessionhistory.Item[historywire.Row]{
		makeRow("codex", "02_b", sameTime),
		makeRow("codex", "04_d", sameTime),
		makeRow("codex", "06_f", sameTime),
	}
	rowPager := func(all []sessionhistory.Item[historywire.Row]) Fetch[historywire.Row] {
		sorted := sessionhistory.Sorted(append([]sessionhistory.Item[historywire.Row](nil), all...))
		return func(_ context.Context, q historywire.Query, cursor string) (Page[historywire.Row], error) {
			var in []sessionhistory.Item[historywire.Row]
			for _, it := range sorted {
				if it.Key.Millis >= q.Since.UnixMilli() && it.Key.Millis < q.Until.UnixMilli() {
					in = append(in, it)
				}
			}
			from, _ := strconv.Atoi(cursor)
			to := min(len(in), from+1) // force source paging across ties
			p := Page[historywire.Row]{items: in[from:to], complete: true}
			if to < len(in) {
				p.next = strconv.Itoa(to)
			}
			return p, nil
		}
	}

	wantOrder := []string{
		"claude:00_new",
		"claude:01_a",
		"claude:03_c",
		"claude:05_e",
		"codex:02_b",
		"codex:04_d",
		"codex:06_f",
		"claude:07_old",
	}
	for _, limit := range []int{1, 2} {
		var got []string
		q := historywire.Query{Since: since, Until: until, Limit: limit}
		for page := 0; ; page++ {
			if page > 20 {
				t.Fatalf("limit %d: exceeded expected page count", limit)
			}
			pA, cA, err := Collect(context.Background(), rowPager(srcA), q)
			if err != nil || !cA {
				t.Fatalf("srcA err=%v complete=%v", err, cA)
			}
			pB, cB, err := Collect(context.Background(), rowPager(srcB), q)
			if err != nil || !cB {
				t.Fatalf("srcB err=%v complete=%v", err, cB)
			}
			ans := Answer(
				[]sessionhistory.Part[historywire.Row]{pA, pB},
				[]historywire.SourceState{
					{Source: historywire.SourceClaude, Honored: true, Complete: cA},
					{Source: historywire.SourceCodex, Honored: true, Complete: cB},
				},
				limit,
			)
			if !ans.Complete {
				t.Fatalf("limit %d page %d: Complete=false", limit, page)
			}
			for _, r := range ans.Rows {
				got = append(got, r.Source+":"+r.Session.SessionID)
			}
			if ans.NextCursor == "" {
				break
			}
			cur, err := historywire.DecodeCursor(ans.NextCursor)
			if err != nil || cur == nil {
				t.Fatalf("limit %d page %d: DecodeCursor(%q) err=%v", limit, page, ans.NextCursor, err)
			}
			q.After = cur
		}
		if len(got) != len(wantOrder) {
			t.Fatalf("limit %d: got %v, want %v", limit, got, wantOrder)
		}
		for i := range wantOrder {
			if got[i] != wantOrder[i] {
				t.Fatalf("limit %d at %d: got %v, want %v", limit, i, got, wantOrder)
			}
		}
	}
}
