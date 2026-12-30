package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSearchOrderHasMatchesSortRanked(t *testing.T) {
	var o searchOrder
	paths := []string{
		"README.md",
		"docs/alpha.json",
		"docs/zeta.json",
		"projects/p1/meta.json",
		"projects/p1/summary.md",
		"projects/p2/summary.md",
		"chats/a/messages/2026-03-01.md",
		"chats/b/messages/2026-03-01.md",
		"chats/a/messages/2026-03-05.md",
		"moments/posts/m-01.md",
		"moments/posts/m-03.md",
	}
	for _, rel := range paths {
		d := rankedEntry(rel)
		if d == nil {
			t.Fatalf("rankedEntry(%q) = nil", rel)
		}
		o.addRanked(d, "", true)
	}
	o.sortRanked()

	for _, rel := range paths {
		if !searchOrderHas(&o, rel) {
			t.Fatalf("searchOrderHas(%q) = false, want true", rel)
		}
		allocs := testing.AllocsPerRun(20, func() {
			if !searchOrderHas(&o, rel) {
				t.Fatalf("searchOrderHas(%q) = false", rel)
			}
		})
		if allocs != 0 {
			t.Fatalf("searchOrderHas(%q) allocs = %v, want 0", rel, allocs)
		}
	}

	absent := []string{
		"OTHER.md",
		"docs/middle.json",
		"projects/p1/log.md",
		"chats/a/messages/2026-03-03.md",
		"chats/c/messages/2026-03-01.md",
		"moments/posts/m-02.md",
		"docs/sub/nested.md",
	}
	for _, rel := range absent {
		if searchOrderHas(&o, rel) {
			t.Fatalf("searchOrderHas(%q) = true, want false", rel)
		}
	}
}

func TestSearchSnapshotDirtyModifiedReusesOrderAndStatsOnlyDirty(t *testing.T) {
	e, dir := stage1Engine(t)
	const n = 40
	for i := range n {
		stage1Doc(t, dir, fmt.Sprintf("file-%03d", i), fmt.Sprintf("Ordinary note %03d", i), "copperleaf violetstone filler")
	}
	tierWrite(t, dir, "chats/c1/messages/2026-03-01.md", "baseline chat line\n")
	tierWrite(t, dir, "moments/posts/m1.md", "baseline moment line\n")
	if err := ageFiles(dir, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	stage1Index(t, e)

	v := e.Store.search.directory.Load()
	if v == nil {
		t.Skip("filesystem has no synchronous directory watch")
	}

	// Warm the hybrid v2 snapshot while clean.
	warm := stage1SearchCoverage(e, "copperleaf violetstone", nil)
	if warm.hitCount == 0 {
		t.Fatalf("warm hybrid search failed: %+v", warm)
	}

	// Modify one existing file without running UpdateSearchIndex.
	dirtyRel := "docs/file-010.json"
	writeOld(t, e, dirtyRel, `{"id":"file-010","title":"amberquartz horizon","content":"updated dirty body","modified_at":"2026-01-02T03:04:05Z"}`, 3*time.Hour)

	dirReadsBefore := e.find.dirReads.Load()
	logs := stage1Logs(e)
	res := stage1SearchCoverage(e, "amberquartz horizon", nil)
	if res.hitCount != 1 || !strings.Contains(res.text, dirtyRel) {
		t.Fatalf("expected updated dirty file hit, got %+v", res)
	}
	if e.find.dirReads.Load() != dirReadsBefore {
		t.Fatalf("dirty file triggered directory walk: dirReads %d -> %d", dirReadsBefore, e.find.dirReads.Load())
	}
	line := stage1LogText(logs)
	if got := slowField(t, line, "stat_checked"); got > 4 {
		t.Fatalf("stat_checked = %d, want only dirty file stat (<= 4) instead of O(N=%d):\n%s", got, n, line)
	}

	// Verify hybridOrder populated req.directory, req.snap, and req.dirty.
	req := newSearchRequest(t.Context(), e, "", true, nil)
	scan := tieredScan{engine: e, ctx: t.Context(), req: req}
	order := scan.hybridOrder(true)
	if scan.req.directory != v || scan.req.snap != v.snap || !scan.req.dirty[dirtyRel] {
		t.Fatalf("hybridOrder did not retain directory/snap/dirty: dir=%v snap=%v dirty=%v", scan.req.directory, scan.req.snap, scan.req.dirty)
	}
	if len(order.files) != len(v.order.files) {
		t.Fatalf("modified existing file changed order len: %d vs %d", len(order.files), len(v.order.files))
	}
}

func TestSearchSnapshotDirtyNewFileAppendedWithoutMutatingVOrder(t *testing.T) {
	e, dir := stage1Engine(t)
	stage1Doc(t, dir, "doc-01", "Doc 01", "baseline filler")
	stage1Doc(t, dir, "doc-03", "Doc 03", "baseline filler")
	tierWrite(t, dir, "chats/c1/messages/2026-03-01.md", "baseline chat 01\n")
	tierWrite(t, dir, "chats/c1/messages/2026-03-05.md", "baseline chat 05\n")
	tierWrite(t, dir, "moments/posts/m-01.md", "baseline moment 01\n")
	tierWrite(t, dir, "moments/posts/m-03.md", "baseline moment 03\n")
	if err := ageFiles(dir, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	stage1Index(t, e)

	v := e.Store.search.directory.Load()
	if v == nil {
		t.Skip("filesystem has no synchronous directory watch")
	}
	origFiles := slices.Clone(v.order.files)
	origDays := slices.Clone(v.order.days)
	origMoments := slices.Clone(v.order.moments)

	// Create new files in existing watched directories.
	writeOld(t, e, "docs/doc-02.json", `{"id":"doc-02","title":"newdoc alpha","content":"fresh doc body","modified_at":"2026-01-02T03:04:05Z"}`, 2*time.Hour)
	writeOld(t, e, "chats/c1/messages/2026-03-03.md", "newday beta message\n", 2*time.Hour)
	writeOld(t, e, "moments/posts/m-02.md", "newmoment gamma note\n", 2*time.Hour)

	dirReadsBefore := e.find.dirReads.Load()
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"newdoc alpha", "docs/doc-02.json"},
		{"newday beta", "chats/c1/messages/2026-03-03.md"},
		{"newmoment gamma", "moments/posts/m-02.md"},
	} {
		rep := e.SearchTieredResultsContext(t.Context(), tc.query, "", true, 10, nil)
		found := false
		for _, r := range rep {
			for _, h := range r.Hits {
				if h.Path == tc.want {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("query %q did not find %s in %+v", tc.query, tc.want, rep)
		}
	}
	if e.find.dirReads.Load() != dirReadsBefore {
		t.Fatalf("new dirty files triggered directory walk: dirReads %d -> %d", dirReadsBefore, e.find.dirReads.Load())
	}

	// Verify v.order was never mutated.
	if !slices.Equal(v.order.files, origFiles) || !slices.Equal(v.order.days, origDays) || !slices.Equal(v.order.moments, origMoments) {
		t.Fatalf("v.order mutated by dirty hybridOrder")
	}

	// Verify returned order is properly sorted and independent of v.order.
	req := newSearchRequest(t.Context(), e, "", true, nil)
	scan := tieredScan{engine: e, ctx: t.Context(), req: req}
	got := scan.hybridOrder(true)
	want := got
	want.files = slices.Clone(got.files)
	want.days = slices.Clone(got.days)
	want.moments = slices.Clone(got.moments)
	want.sortRanked()
	if !slices.Equal(got.files, want.files) || !slices.Equal(got.days, want.days) || !slices.Equal(got.moments, want.moments) {
		t.Fatalf("returned hybridOrder is not sorted according to sortRanked")
	}
	if len(got.files) != len(origFiles)+1 || len(got.days) != len(origDays)+1 || len(got.moments) != len(origMoments)+1 {
		t.Fatalf("unexpected counts: files=%d days=%d moments=%d", len(got.files), len(got.days), len(got.moments))
	}

	// Check filtered kindFilter / messages combinations.
	for _, tc := range []struct {
		kind     string
		messages bool
		wantFile string
		wantDay  bool
		wantMom  bool
	}{
		{KindDoc, false, "docs/doc-02.json", false, false},
		{KindChat, true, "", true, false},
		{KindChat, false, "", false, false},
		{"", false, "docs/doc-02.json", false, true},
	} {
		req := newSearchRequest(t.Context(), e, tc.kind, tc.messages, nil)
		sc := tieredScan{engine: e, ctx: t.Context(), kindFilter: tc.kind, req: req}
		ord := sc.hybridOrder(tc.messages)
		hasFile := slices.ContainsFunc(ord.files, func(d *dirEnt) bool { return d.rel == "docs/doc-02.json" })
		hasDay := slices.ContainsFunc(ord.days, func(d *dirEnt) bool { return d.rel == "chats/c1/messages/2026-03-03.md" })
		hasMom := slices.ContainsFunc(ord.moments, func(d *dirEnt) bool { return d.rel == "moments/posts/m-02.md" })
		if hasFile != (tc.wantFile != "") || hasDay != tc.wantDay || hasMom != tc.wantMom {
			t.Fatalf("filter(%q, %v): got file=%v day=%v mom=%v", tc.kind, tc.messages, hasFile, hasDay, hasMom)
		}
	}
}

func TestSearchSnapshotDirtyDeletedFileOmittedCleanly(t *testing.T) {
	e, dir := stage1Engine(t)
	stage1Doc(t, dir, "keep", "Keep Note", "cobalt glacier present")
	stage1Doc(t, dir, "todelete", "Delete Note", "cobalt glacier removed")
	tierWrite(t, dir, "chats/c1/messages/2026-03-01.md", "cobalt glacier chat\n")
	if err := ageFiles(dir, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	stage1Index(t, e)

	v := e.Store.search.directory.Load()
	if v == nil {
		t.Skip("filesystem has no synchronous directory watch")
	}

	// Warm v2Snapshot before deletion.
	before := e.SearchTieredResultsContext(t.Context(), "cobalt glacier", "", true, 10, nil)
	if len(before) != 3 {
		t.Fatalf("expected 3 results before delete, got %d (%+v)", len(before), before)
	}

	if err := os.Remove(filepath.Join(dir, "docs/todelete.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "chats/c1/messages/2026-03-01.md")); err != nil {
		t.Fatal(err)
	}

	dirReadsBefore := e.find.dirReads.Load()
	after := e.SearchTieredResultsContext(t.Context(), "cobalt glacier", "", true, 10, nil)
	if len(after) != 1 || len(after[0].Hits) == 0 || after[0].Hits[0].Path != "docs/keep.json" {
		t.Fatalf("expected only docs/keep.json after delete, got %+v", after)
	}
	if e.find.dirReads.Load() != dirReadsBefore {
		t.Fatalf("deleted dirty files triggered directory walk: dirReads %d -> %d", dirReadsBefore, e.find.dirReads.Load())
	}
}

func TestSearchSnapshotDirtyConcurrentReadersAndUpdates(t *testing.T) {
	e, dir := stage1Engine(t)
	for i := range 20 {
		stage1Doc(t, dir, fmt.Sprintf("base-%02d", i), fmt.Sprintf("Base %02d", i), "quartz beacon baseline")
	}
	tierWrite(t, dir, "chats/c1/messages/2026-03-01.md", "quartz beacon chat\n")
	if err := ageFiles(dir, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	stage1Index(t, e)
	if e.Store.search.directory.Load() == nil {
		t.Skip("filesystem has no synchronous directory watch")
	}

	var stop atomic.Bool
	var wg sync.WaitGroup
	for r := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			queries := []string{"quartz beacon", "dynamic flare", "quartz baseline"}
			for i := 0; !stop.Load(); i++ {
				q := queries[(id+i)%len(queries)]
				res := e.SearchTieredResultsContext(t.Context(), q, "", i%2 == 0, 10, nil)
				for _, item := range res {
					if item.Entry.ID == "" && len(item.Hits) == 0 {
						t.Errorf("empty result item: %+v", item)
					}
				}
			}
		}(r)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer stop.Store(true)
		for i := range 30 {
			rel := fmt.Sprintf("docs/dyn-%02d.json", i%6)
			writeOld(t, e, rel, fmt.Sprintf(`{"id":"dyn-%02d","title":"dynamic flare %d","content":"quartz beacon update","modified_at":"2026-01-02T03:04:05Z"}`, i%6, i), 2*time.Hour)
			if i%5 == 4 {
				_ = os.Remove(filepath.Join(dir, rel))
			}
			if i%10 == 9 {
				if _, err := e.UpdateSearchIndex(t.Context()); err != nil {
					t.Errorf("UpdateSearchIndex: %v", err)
				}
			}
		}
	}()

	wg.Wait()
}
