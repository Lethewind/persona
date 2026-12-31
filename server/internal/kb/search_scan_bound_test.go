package kb

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// boundScope is what a reader may see. The zero value sees everything.
type boundScope struct {
	name  string
	kind  string
	deny  func(rel string) bool
	scrub func(rel, raw string) string
	skips []func(line string) bool
}

// exhaustiveReference reads and ranks every eligible file in the order the
// scan visits them. It never asks whether a file could be left out.
func exhaustiveReference(e *Engine, query string, limit int, coverage *searchCoverage, scope boundScope) searchReport {
	ctx := context.Background()
	ws := words(query)
	report := searchReport{Query: query, Words: ws}
	req := newSearchRequest(ctx, e, scope.kind, true, e.archiveSkip(scope.deny))
	base := tieredScan{engine: e, ctx: ctx, req: req, kindFilter: scope.kind, skipPath: req.skipPath, scrubText: scope.scrub, skips: scope.skips, coverage: coverage, limit: limit, entityCap: max(3, limit/8), now: e.now(), zone: e.Store.Zone()}
	plan := base.plan(report, e.aliasQueryFor(ws))
	req.prepare(nil)
	for _, s := range plan.stages {
		s.folded, s.gen, s.recording, s.dayRanks = req.folded, req.gen, req.recording, req.dayRanks
	}
	first := plan.stages[0]
	lanes := first.lanes(req.order, nil)
	for batch := lanes.next(nil); len(batch) > 0; batch = lanes.next(nil) {
		for _, c := range batch {
			if !first.eligible(c.d.rel) {
				continue
			}
			if text, _, ok := e.searchText(c.d.fullPath(e.Store.Dir), req.gen, req.recording); ok {
				plan.consume(c.d.rel, text, true)
			}
		}
	}
	return plan.finish(report, coverage)
}

func checkBoundParity(t *testing.T, e *Engine, query string, limit, count int, scope boundScope) searchReport {
	t.Helper()
	var a, b *searchCoverage
	if count > 0 {
		a, b = &searchCoverage{maxCount: count, ids: []string{}}, &searchCoverage{maxCount: count, ids: []string{}}
	}
	want := exhaustiveReference(e, query, limit, a, scope)
	got := e.searchTieredCoveredWithScrub(t.Context(), b, query, scope.kind, true, limit, scope.deny, scope.scrub, true, scope.skips...)
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("%s %q limit=%d count=%d\nwant %+v\ngot  %+v", scope.name, query, limit, count, want, got)
	}
	if count > 0 && (a.total != b.total || !slices.Equal(a.ids, b.ids)) {
		t.Fatalf("%s %q limit=%d count=%d coverage: want %d %v, got %d %v", scope.name, query, limit, count, a.total, a.ids, b.total, b.ids)
	}
	return got
}

var boundNow = time.Date(2026, 3, 12, 9, 0, 0, 0, time.UTC)

func boundEngine(t testing.TB) (*Engine, string) {
	e, dir := tierTestEngine(t)
	if err := os.Remove(filepath.Join(dir, "README.md")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	e.SetClock(func() time.Time { return boundNow })
	// Directory watches are a limited resource. Do not hold them until a collection.
	t.Cleanup(func() { e.Store.search.replaceDirectory(nil) })
	return e, dir
}

func writeStamped(t testing.TB, dir, rel, text string, at time.Time) {
	t.Helper()
	tierWrite(t, dir, rel, text)
	if err := os.Chtimes(filepath.Join(dir, rel), at, at); err != nil {
		t.Fatal(err)
	}
}

// boundCorpus mixes every source that is ranked by another rule. Dates come
// from a handful of values, so ties at the cutoff are the normal case.
func boundCorpus(t testing.TB, r *rand.Rand, dir string) (rewrite func()) {
	t.Helper()
	ages := []time.Duration{-time.Hour, time.Hour, time.Hour, 24 * time.Hour, 30 * 24 * time.Hour, 60 * 24 * time.Hour}
	date := func() time.Time { return boundNow.Add(-ages[r.IntN(len(ages))]) }
	phrases := []string{"harbor", "harbor lights", "Harbor lights and quay", "lights", "quay", "reimbursement", "plain", "hidden harbor"}
	phrase := func() string { return phrases[r.IntN(len(phrases))] }
	body := func() string {
		var b strings.Builder
		for i := range 1 + r.IntN(7) {
			fmt.Fprintf(&b, "%s %d\n", phrase(), i)
		}
		return b.String()
	}
	item := func(id string) string {
		var b strings.Builder
		fmt.Fprintf(&b, "{\n  \"id\": %q", id)
		for _, field := range []string{"title", "summary", "content"} {
			if r.IntN(2) == 0 {
				fmt.Fprintf(&b, ",\n  %q: %q", field, phrase())
			}
		}
		for _, field := range []string{"modified_at", "at"} {
			if r.IntN(3) > 0 {
				fmt.Fprintf(&b, ",\n  %q: %q", field, date().Format(time.RFC3339))
			}
		}
		b.WriteString("\n}\n")
		if r.IntN(3) == 0 {
			return strings.ReplaceAll(strings.ReplaceAll(b.String(), "\n  ", ""), "\n", "")
		}
		return b.String()
	}
	var files []func()
	add := func(rel string, text func() string) {
		write := func() { writeStamped(t, dir, rel, text(), date()) }
		write()
		files = append(files, write)
	}
	for i := range 6 {
		add(fmt.Sprintf("projects/field-%d/summary.md", i), body)
		add(fmt.Sprintf("projects/field-%d/log.md", i), body)
		add(fmt.Sprintf("projects/field-%d/meta.json", i), func() string { return fmt.Sprintf("{\n  \"name\": %q,\n  \"note\": %q\n}\n", phrase(), phrase()) })
		add(fmt.Sprintf("topics/shore-%d/summary.md", i), body)
		add(fmt.Sprintf("people/mate-%d/summary.md", i), body)
		add(fmt.Sprintf("chats/pier-%d/summary.md", i), body)
		add(fmt.Sprintf("chats/pier-%d/messages/2026-03-0%d.md", i%3, 1+i), body)
		add(fmt.Sprintf("docs/note-%d.md", i), body)
		add(fmt.Sprintf("moments/posts/%d.md", i), body)
		add(fmt.Sprintf("recordings/call-%d/summary.md", i), body)
		started := date().Format(time.RFC3339)
		add(fmt.Sprintf("recordings/call-%d/meta.json", i), func() string {
			return fmt.Sprintf(`{"id":"call-%d","title":%q,"started_at":%q}`, i, phrase(), started)
		})
	}
	for i := range 5 {
		add(fmt.Sprintf("projects/field-0/logs/2026-0%d.md", 1+i), body)
	}
	for i := range 12 {
		id := fmt.Sprintf("file-%02d", i)
		add("docs/"+id+".json", func() string { return item(id) })
		add("events/"+id+".json", func() string { return item(id) })
	}
	return func() {
		for range 4 {
			files[r.IntN(len(files))]()
		}
	}
}

// Leaving files unread must not change a page, its order, or its counts, for
// any mix of dates, sources, scopes, limits and index states.
func TestScanBoundParity(t *testing.T) {
	scopes := []boundScope{
		{name: "open"},
		{name: "docs", kind: KindDoc},
		{name: "projects", kind: KindProject},
		{name: "recordings", kind: KindRecording},
		{name: "denied", deny: func(rel string) bool {
			return strings.Contains(rel, "field-0/") || strings.HasPrefix(rel, "docs/file-03.") || strings.HasPrefix(rel, "recordings/call-1/meta")
		}},
		{name: "masked", skips: []func(string) bool{func(line string) bool {
			return strings.Contains(line, "hidden") || strings.Contains(line, "modified_at")
		}}},
		{name: "scrubbed", scrub: func(rel, raw string) string {
			return strings.ReplaceAll(strings.ReplaceAll(raw, "modified_at", "withheld"), "hidden harbor", "hidden")
		}},
	}
	seeds := uint64(2)
	if raceEnabled {
		seeds = 1
	}
	for seed := range seeds {
		r := rand.New(rand.NewPCG(seed, 1))
		e, dir := boundEngine(t)
		rewrite := boundCorpus(t, r, dir)
		for _, state := range []string{"unindexed", "indexed", "edited"} {
			switch state {
			case "indexed":
				updateIndex(t, e)
			case "edited":
				rewrite()
			}
			for _, scope := range scopes {
				scope.name = fmt.Sprintf("seed=%d %s %s", seed, state, scope.name)
				for _, query := range []string{"harbor", "harbor lights", "quay hidden", "reimbursement"} {
					for _, limit := range []int{1, 4, 30} {
						for _, count := range []int{0, 5, 500} {
							checkBoundParity(t, e, query, limit, count, scope)
						}
					}
				}
			}
			e.AliasExpand = true
			for _, limit := range []int{1, 4, 30} {
				checkBoundParity(t, e, "报销", limit, 0, boundScope{name: "alias " + state})
			}
			e.AliasExpand = false
		}
	}
}

// uncachedReads counts the files one search opens.
func uncachedReads(e *Engine, search func()) int {
	e.SetFindCacheLimits(1, 1)
	before := e.find.reads.Load()
	search()
	return int(e.find.reads.Load() - before)
}

// Files restored together share one mtime, and a clock behind the archive
// gives every file the same score. The path then settles the order.
func TestScanBoundStopsAtEqualDates(t *testing.T) {
	const files, limit, perFile = 120, 40, 5
	for name, at := range map[string]time.Time{"restored": boundNow.Add(-48 * time.Hour), "ahead of the clock": boundNow.Add(time.Hour)} {
		t.Run(name, func(t *testing.T) {
			e, dir := boundEngine(t)
			for i := range files {
				writeStamped(t, dir, fmt.Sprintf("topics/shore-%03d/summary.md", i), tierRepeatLine("digest", "harbor", 8), at)
			}
			reads := uncachedReads(e, func() {
				if got := e.searchTiered("harbor", true, limit, nil); len(got.Hits) != limit || got.Hits[0].Path != "topics/shore-000/summary.md" {
					t.Fatal(got.Hits)
				}
			})
			// The group in flight when the page fills is read as well.
			if most := limit/perFile + min(scanWorkers, runtime.GOMAXPROCS(0)); reads > most {
				t.Errorf("read %d of %d files, want at most %d", reads, files, most)
			}
			checkBoundParity(t, e, "harbor", limit, 0, boundScope{name: name})
			checkBoundParity(t, e, "harbor", limit, 1000, boundScope{name: name})
		})
	}
}

// An entity that has its share of a page that is not full keeps only better
// hits. Its older log shards are settled by the hits already kept.
func TestScanBoundStopsAtFullEntity(t *testing.T) {
	const shards = 60
	for _, tc := range []struct {
		name            string
		summary, newest time.Duration
		top             string
	}{
		{"summary leads", 24 * time.Hour, 24 * time.Hour, "projects/field/summary.md"},
		{"recent shard leads", 90 * 24 * time.Hour, time.Hour, "projects/field/logs/059.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, dir := boundEngine(t)
			writeStamped(t, dir, "projects/field/summary.md", tierRepeatLine("digest", "dock-7", 8), boundNow.Add(-tc.summary))
			for i := range shards {
				at := boundNow.Add(-tc.newest - time.Duration(shards-i)*time.Hour)
				writeStamped(t, dir, fmt.Sprintf("projects/field/logs/%03d.md", i), tierRepeatLine("entry", "dock-7", 8), at)
			}
			reads := uncachedReads(e, func() {
				if got := e.searchTiered("dock-7", true, 40, nil); len(got.Hits) != 5 || got.Hits[0].Path != tc.top {
					t.Fatal(got.Hits)
				}
			})
			if most := 2 * min(scanWorkers, runtime.GOMAXPROCS(0)); reads > most {
				t.Errorf("read %d of %d files, want at most %d", reads, shards+1, most)
			}
			checkBoundParity(t, e, "dock-7", 40, 0, boundScope{name: tc.name})
			got := checkBoundParity(t, e, "dock-7", 40, 1000, boundScope{name: tc.name})
			if len(got.Hits) != 5 {
				t.Fatal(got.Hits)
			}
		})
	}
}

// Records rank by the date they state, not by the mtime that orders reads. A
// record read late can still win a tie on its path, and must be opened.
func TestScanBoundReadsLateWinner(t *testing.T) {
	e, dir := boundEngine(t)
	const records = 40
	stated := boundNow.Add(-10 * 24 * time.Hour).Format(time.RFC3339)
	for i := range records {
		// The first path has the oldest mtime.
		writeStamped(t, dir, fmt.Sprintf("docs/file-%02d.json", i), fmt.Sprintf(`{"id":"file-%02d","title":"harbor","modified_at":%q}`, i, stated),
			boundNow.Add(time.Duration(i-records)*time.Hour))
	}
	for _, indexed := range []bool{false, true} {
		if indexed {
			updateIndex(t, e)
		}
		for _, limit := range []int{1, 4} {
			got := checkBoundParity(t, e, "harbor", limit, 0, boundScope{name: fmt.Sprint("indexed=", indexed)})
			if len(got.Hits) != limit || got.Hits[0].Path != "docs/file-00.json" {
				t.Fatal(got.Hits)
			}
			checkBoundParity(t, e, "harbor", limit, records/2, boundScope{name: "counted"})
		}
	}
}

// A recording ranks by the start its metadata states. The mtime of its summary
// says nothing about that, so the summary read last can lead the page.
func TestScanBoundIgnoresRecordingMtime(t *testing.T) {
	e, dir := boundEngine(t)
	const recordings = 40
	for i := range recordings {
		id := fmt.Sprintf("call-%02d", i)
		started := boundNow.Add(-time.Duration(recordings-i) * 24 * time.Hour)
		writeStamped(t, dir, "recordings/"+id+"/meta.json", fmt.Sprintf(`{"id":%q,"title":"Weekly","started_at":%q}`, id, started.Format(time.RFC3339)), boundNow.Add(-time.Hour))
		writeStamped(t, dir, "recordings/"+id+"/summary.md", "harbor\n", boundNow.Add(-time.Duration(1+i)*30*24*time.Hour))
	}
	for _, indexed := range []bool{false, true} {
		if indexed {
			updateIndex(t, e)
		}
		for _, limit := range []int{1, 4} {
			for _, count := range []int{0, 5} {
				got := checkBoundParity(t, e, "harbor", limit, count, boundScope{name: fmt.Sprint("indexed=", indexed)})
				if len(got.Hits) != limit || got.Hits[0].Path != "recordings/call-39/summary.md" {
					t.Fatal(got.Hits)
				}
			}
		}
	}
}

// Hiding the stated date of a record makes it rank by its mtime. The date in
// the index is then no bound, whichever way the reader's scope hides it.
func TestScanBoundIgnoresHiddenDate(t *testing.T) {
	e, dir := boundEngine(t)
	const records = 40
	for i := range records {
		stated := boundNow.Add(-60 * 24 * time.Hour)
		if i == records-1 {
			stated = boundNow.Add(-400 * 24 * time.Hour)
		}
		writeStamped(t, dir, fmt.Sprintf("docs/file-%02d.json", i), fmt.Sprintf("{\n  \"id\": \"file-%02d\",\n  \"title\": \"harbor\",\n  \"modified_at\": %q\n}\n", i, stated.Format(time.RFC3339)),
			boundNow.Add(-time.Duration(1+i)*time.Hour))
	}
	updateIndex(t, e)
	const last = "docs/file-39.json"
	for _, scope := range []boundScope{
		{name: "scrubbed", scrub: func(rel, raw string) string {
			if rel == last {
				return strings.ReplaceAll(raw, "modified_at", "withheld")
			}
			return raw
		}},
		{name: "masked", skips: []func(string) bool{func(line string) bool { return strings.Contains(line, `"2025-`) }}},
	} {
		for _, count := range []int{0, 5} {
			got := checkBoundParity(t, e, "harbor", 4, count, scope)
			if len(got.Hits) != 4 || got.Hits[0].Path != last {
				t.Fatal(scope.name, got.Hits)
			}
		}
	}
}

// A record without a body is named in the coverage even if it has no chance
// to rank and the count is already full.
func TestScanBoundReportsBodylessRecord(t *testing.T) {
	e, dir := boundEngine(t)
	const records = 40
	for i := range records {
		at := boundNow.Add(-time.Duration(1+i) * 24 * time.Hour)
		content := "Full text"
		if i == records-1 {
			content = ""
		}
		writeStamped(t, dir, fmt.Sprintf("docs/file-%02d.json", i), fmt.Sprintf(`{"id":"file-%02d","title":"harbor","content":%q,"modified_at":%q}`, i, content, at.Format(time.RFC3339)), at)
	}
	updateIndex(t, e)
	checkBoundParity(t, e, "harbor", 4, 5, boundScope{name: "bodyless"})
	coverage := &searchCoverage{maxCount: 5, ids: []string{}}
	e.searchTieredCovered(t.Context(), coverage, "harbor", "", true, 4, nil)
	if coverage.total != 5 || !slices.Equal(coverage.ids, []string{"file-39"}) {
		t.Fatal(coverage.total, coverage.ids)
	}
}

// An edit can keep the size and the mtime of a record. The date noted when it
// was indexed no longer holds, though the stamp still matches.
func TestScanBoundIgnoresDateOfEditedRecord(t *testing.T) {
	e, dir := boundEngine(t)
	const records = 40
	record := func(i int, stated time.Time) {
		writeStamped(t, dir, fmt.Sprintf("docs/file-%02d.json", i), fmt.Sprintf(`{"id":"file-%02d","title":"harbor","modified_at":%q}`, i, stated.Format(time.RFC3339)),
			boundNow.Add(-time.Duration(1+i)*time.Hour))
	}
	for i := range records {
		record(i, boundNow.Add(-time.Duration(1+i)*24*time.Hour))
	}
	updateIndex(t, e)
	if e.Store.search.directory.Load() == nil {
		t.Log("no directory watch: every record is read and the noted date is never used")
	}
	record(records-1, boundNow.Add(-time.Hour))
	for _, count := range []int{0, 5} {
		// A new engine holds no text of the record from before the edit.
		fresh := &Engine{Store: e.Store}
		fresh.SetClock(e.now)
		got := checkBoundParity(t, fresh, "harbor", 4, count, boundScope{name: "edited"})
		if len(got.Hits) != 4 || got.Hits[0].Path != "docs/file-39.json" {
			t.Fatal(got.Hits)
		}
	}
}

func BenchmarkScanBound(b *testing.B) {
	equalDates := func(b *testing.B) (*Engine, string) {
		e, dir := boundEngine(b)
		for i := range 400 {
			writeStamped(b, dir, fmt.Sprintf("topics/shore-%03d/summary.md", i), tierRepeatLine("digest", tierPerfTerm, 50), boundNow.Add(-48*time.Hour))
		}
		return e, tierPerfTerm
	}
	logShards := func(b *testing.B) (*Engine, string) {
		e, dir := boundEngine(b)
		writeStamped(b, dir, "projects/field/summary.md", tierRepeatLine("digest", "dock-7", 50), boundNow.Add(-24*time.Hour))
		for i := range 200 {
			writeStamped(b, dir, fmt.Sprintf("projects/field/logs/%03d.md", i), tierRepeatLine("entry", "dock-7", 50), boundNow.Add(-time.Duration(1+i)*24*time.Hour))
		}
		return e, "dock-7"
	}
	budget := func(b *testing.B) (*Engine, string) {
		e := buildTierPerfEngine(b)
		return e, tierPerfTerm
	}
	for _, corpus := range []struct {
		name  string
		build func(*testing.B) (*Engine, string)
	}{{"equal-dates", equalDates}, {"log-shards", logShards}, {"budget-corpus", budget}} {
		for _, cached := range []bool{true, false} {
			b.Run(fmt.Sprintf("%s/cached=%t", corpus.name, cached), func(b *testing.B) {
				e, query := corpus.build(b)
				if corpus.name == "budget-corpus" {
					if err := ageFiles(e.Store.Dir, time.Hour); err != nil {
						b.Fatal(err)
					}
				}
				if !cached {
					e.SetFindCacheLimits(1, 1)
				}
				_ = e.searchTiered(query, true, 40, nil)
				before := e.find.reads.Load()
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					_ = e.searchTiered(query, true, 40, nil)
				}
				b.ReportMetric(float64(e.find.reads.Load()-before)/float64(b.N), "reads/op")
			})
		}
	}
}
