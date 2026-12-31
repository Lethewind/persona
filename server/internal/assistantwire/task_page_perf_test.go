package assistantwire

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"
)

// sliceTaskPageByValue is the slices.SortFunc version of TaskPage.Slice, which sorted the rows by value.
func sliceTaskPageByValue(p TaskPage, rows []TaskSummary, more bool) ([]TaskSummary, TaskPageCursor) {
	key := func(t TaskSummary) taskPageKey {
		return taskPageKey{UpdatedAt: t.UpdatedAt, Manager: t.Manager, ID: t.ID}
	}
	compare := func(a, b taskPageKey) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.Manager, b.Manager), cmp.Compare(a.ID, b.ID))
	}
	slices.SortFunc(rows, func(a, b TaskSummary) int { return compare(key(a), key(b)) })
	if p.after != nil {
		rows = rows[sort.Search(len(rows), func(i int) bool { return compare(key(rows[i]), *p.after) > 0 }):]
	}
	more = more || len(rows) > p.limit
	rows = rows[:min(len(rows), p.limit)]
	if !more || len(rows) == 0 {
		return rows, ""
	}
	last := key(rows[len(rows)-1])
	last.Search = taskSearchKey(p.words)
	last.RelatedConversation = taskSearchKey(p.conversation)
	last.OwnerRows = p.ownerKey()
	last.Planning = p.planning
	last.Snapshot = p.snapshot
	raw, _ := json.Marshal(last)
	return rows, TaskPageCursor(base64.RawURLEncoding.EncodeToString(raw))
}

func readTaskPage(t testing.TB, q url.Values) TaskPage {
	t.Helper()
	page, err := ReadTaskPage(q)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// checkTaskPageSlice compares the page, its cursor and the order left in the caller's whole slice.
func checkTaskPageSlice(t *testing.T, page TaskPage, rows []TaskSummary, more bool) TaskPageCursor {
	t.Helper()
	gotAll, wantAll := slices.Clone(rows), slices.Clone(rows)
	got, gotNext := page.Slice(gotAll, more)
	want, wantNext := sliceTaskPageByValue(page, wantAll, more)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("page of %d rows differs: got %d rows, want %d", len(rows), len(got), len(want))
	}
	if gotNext != wantNext {
		t.Fatalf("cursor over %d rows: got %q, want %q", len(rows), gotNext, wantNext)
	}
	if !reflect.DeepEqual(gotAll, wantAll) {
		t.Fatalf("the caller's %d rows are ordered differently", len(rows))
	}
	return gotNext
}

// tiedTaskRows draws n rows from few instants and managers, so many are told apart only by ID. One instant is the zero
// time; the others are written in mixed zones.
func tiedTaskRows(rng *rand.Rand, n, instants int) []TaskSummary {
	zones := []*time.Location{time.UTC, time.FixedZone("east", 5*3600+45*60), time.FixedZone("west", -8*3600)}
	managers := []TaskManagerID{AssistantID, "devices", "extmgr"}
	start := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	rows := make([]TaskSummary, n)
	for i := range rows {
		rows[i] = TaskSummary{
			ID: TaskID(fmt.Sprintf("t%d", i*7919%n)), Manager: managers[rng.IntN(len(managers))],
			Title: TaskTitle(fmt.Sprintf("row %d", i)),
		}
		if k := rng.IntN(instants); k > 0 {
			rows[i].UpdatedAt = start.Add(time.Duration(k)).In(zones[rng.IntN(len(zones))])
		}
	}
	return rows
}

// productionTaskRows is the order a manager lists tasks in: newest created first, each updated an uneven time later.
func productionTaskRows(n int) []TaskSummary {
	rng := rand.New(rand.NewPCG(20, 26))
	created := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	rows := make([]TaskSummary, n)
	for i := range rows {
		created = created.Add(-time.Duration(rng.IntN(5400)) * time.Second)
		rows[i] = TaskSummary{
			ID: TaskID(fmt.Sprintf("todo_%016x", rng.Uint64())), Manager: AssistantID,
			Title: TaskTitle(fmt.Sprintf("Task %d", i)), Phase: CoreTaskPhaseIdle,
			CreatedAt: created, UpdatedAt: created.Add(time.Duration(rng.ExpFloat64() * float64(12*time.Hour))),
		}
	}
	return rows
}

func TestTaskPageSliceMatchesSortByValue(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	pages := []TaskPage{
		readTaskPage(t, url.Values{}),
		readTaskPage(t, url.Values{"limit": {"1"}, "q": {"row"}}),
		readTaskPage(t, url.Values{"limit": {"200"}, "include": {"owner_rows,planning"}, "related_conversation_id": {"c1"}}).WithSnapshot("snap"),
	}
	// The sizes straddle the sort's own thresholds (12 and 50) and the page limits.
	for _, n := range []int{1, 2, 12, 13, 49, 50, 51, 200, 201, 1000} {
		for _, instants := range []int{1, 2, 8, 4 * n} {
			rows := tiedTaskRows(rng, n, instants)
			sorted := slices.Clone(rows)
			sliceTaskPageByValue(pages[0], sorted, false)
			reversed := slices.Clone(sorted)
			slices.Reverse(reversed)
			for _, order := range [][]TaskSummary{rows, sorted, reversed} {
				for _, page := range pages {
					checkTaskPageSlice(t, page, order, false)
					checkTaskPageSlice(t, page, order, true)
				}
			}
		}
	}
}

// TestTaskPageSliceMatchesSortByValueAcrossCursors walks every page, each from the cursor of the one before.
func TestTaskPageSliceMatchesSortByValueAcrossCursors(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	tied := slices.DeleteFunc(tiedTaskRows(rng, 1000, 40), func(row TaskSummary) bool { return row.UpdatedAt.IsZero() })
	for _, rows := range [][]TaskSummary{tied, productionTaskRows(1000)} {
		q := url.Values{"limit": {"37"}, "q": {"row"}}
		for next := checkTaskPageSlice(t, readTaskPage(t, q), rows, false); next != ""; {
			q.Set("cursor", next.String())
			next = checkTaskPageSlice(t, readTaskPage(t, q), rows, false)
		}
		// The last cursor again, with a manager that has more, and over fewer rows than it was made from.
		checkTaskPageSlice(t, readTaskPage(t, q), rows, true)
		checkTaskPageSlice(t, readTaskPage(t, q), rows[:5], true)
	}
}

func TestTaskPageSliceMatchesSortByValueWithoutRows(t *testing.T) {
	first := readTaskPage(t, url.Values{})
	next := first.cursor(productionTaskRows(1)[0])
	for _, page := range []TaskPage{first, readTaskPage(t, url.Values{"cursor": {next.String()}})} {
		for _, rows := range [][]TaskSummary{nil, {}} {
			checkTaskPageSlice(t, page, rows, false)
			checkTaskPageSlice(t, page, rows, true)
		}
	}
}

// TestTaskPageSliceConcurrently shares one page, cursor included, between requests that each sort their own rows.
func TestTaskPageSliceConcurrently(t *testing.T) {
	rows := productionTaskRows(200)
	next := readTaskPage(t, url.Values{}).cursor(rows[100])
	page := readTaskPage(t, url.Values{"cursor": {next.String()}})
	want, wantNext := sliceTaskPageByValue(page, slices.Clone(rows), false)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if got, gotNext := page.Slice(slices.Clone(rows), false); gotNext != wantNext || !reflect.DeepEqual(got, want) {
					t.Error("a concurrent page differs")
				}
			}
		})
	}
	wg.Wait()
}

// BenchmarkTaskPageSliceProductionOrder: the first page of a manager's whole list. Each round also copies the unsorted
// rows back, because Slice sorts in place.
func BenchmarkTaskPageSliceProductionOrder(b *testing.B) {
	page := readTaskPage(b, url.Values{})
	for _, n := range []int{200, 1000} {
		b.Run(fmt.Sprintf("rows=%d", n), func(b *testing.B) {
			listed := productionTaskRows(n)
			rows := make([]TaskSummary, n)
			b.ReportAllocs()
			for b.Loop() {
				copy(rows, listed)
				page.Slice(rows, false)
			}
		})
	}
}
