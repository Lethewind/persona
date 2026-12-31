package kb

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// barrierScan is the scan as it was with a fixed group of one file per worker: the reference the groups that grow
// are compared with. It shares only the lanes and the reading of one file with them.
func barrierScan(p *searchPlan, order searchOrder, extraDirs []string) {
	s := p.stages[0]
	extra, _ := s.extraFiles(extraDirs, order)
	lanes := s.lanes(order, extra)
	for !s.stopped() {
		batch := lanes.next(nil)
		if len(batch) == 0 {
			return
		}
		barrierScanBatch(p, batch)
	}
}

func barrierScanBatch(p *searchPlan, batch []*scanCandidate) {
	s := p.stages[0]
	workers := min(scanWorkers, runtime.GOMAXPROCS(0))
	var group [scanWorkers]*scanCandidate
	var texts [scanWorkers]*findText
	var countOnly [scanWorkers]bool
	read := func(i int) { texts[i], countOnly[i] = s.readCandidate(group[i]) }
	var pending sync.WaitGroup
	var skipDate string
	sampledDay := false
	for len(batch) > 0 && !s.stopped() {
		n, days := 0, 0
		for len(batch) > 0 && n < workers {
			c := batch[0]
			d := c.d
			if d.day {
				if d.name == skipDate {
					batch = batch[1:]
					continue
				}
				b := s.buckets[bucketKey{KindChat, layerOriginal}]
				if !s.dayCanRank(d) {
					if b != nil && len(b.hits) == s.limit {
						worst := b.hits[s.limit-1]
						at := s.dayRanks[d.name]
						if at.Before(worst.Recency) || at.Equal(worst.Recency) && d.rel >= worst.Path {
							skipDate = d.name
						}
					}
					batch = batch[1:]
					continue
				}
				remaining := s.limit
				if b != nil {
					remaining -= len(b.hits)
				}
				if days > 0 && (days >= remaining || !sampledDay && slices.ContainsFunc(group[:n], func(prev *scanCandidate) bool { return prev.d.day && prev.d.id == d.id })) {
					break
				}
				days++
			}
			batch = batch[1:]
			if !c.extra && !s.kindAllowed(d.rel) {
				continue
			}
			group[n] = c
			n++
		}
		for i := 1; i < n; i++ {
			pending.Go(func() { read(i) })
		}
		if n > 0 {
			read(0)
		}
		pending.Wait()
		sampledDay = sampledDay || days > 0
		for i, t := range texts[:n] {
			if t == nil {
				continue
			}
			rel := group[i].d.rel
			p.consume(rel, t, !countOnly[i])
			if h := s.req.handoff; h != nil && s.req.ready {
				kind, _ := searchEntity(rel)
				if b := s.buckets[bucketKey{kind, searchLayerOf(rel)}]; b != nil && len(b.hits) >= s.limit {
					s.req.handoff = nil
				} else {
					h.remember(s, rel, t)
				}
			}
		}
	}
}

// scanCase is one search as searchTieredOnce sets it up, with the scan left to the caller.
type scanCase struct {
	query, kind string
	limit       int
	count       int // the coverage's maxCount, 0 for no coverage
	skipPath    func(string) bool
	scrub       func(rel, raw string) string
	handoff     bool
	extra       []string
}

type scanOutcome struct {
	Report     searchReport
	Buckets    []map[bucketKey][]tieredHit
	Totals     []int
	IDs        [][]string
	Handoff    bool
	Promoted   searchReport
	PromotedOK bool
	PromotedN  int
	PromotedID []string
}

func (c scanCase) plan(ctx context.Context, e *Engine) *searchPlan {
	var coverage *searchCoverage
	if c.count > 0 {
		coverage = &searchCoverage{maxCount: c.count, ids: []string{}}
	}
	stats := newSearchRunStats()
	if c.skipPath != nil {
		stats.redactForVisibility()
	}
	req := newSearchRequest(ctx, e, c.kind, true, c.skipPath)
	base := tieredScan{engine: e, ctx: ctx, stats: stats, req: req, kindFilter: c.kind, skipPath: c.skipPath, scrubText: c.scrub, coverage: coverage,
		limit: c.limit, entityCap: max(3, c.limit/8), now: e.now(), zone: e.Store.Zone()}
	ws := words(c.query)
	plan := base.plan(searchReport{Query: c.query, Words: ws}, e.aliasQueryFor(ws))
	filter := e.searchFilterAnyContext(ctx, plan.terms)
	req.prepare(filter)
	for _, s := range plan.stages {
		s.filter, s.folded, s.gen, s.recording, s.dayRanks = filter, req.folded, req.gen, req.recording, req.dayRanks
	}
	if c.handoff {
		req.handoff = newSearchHandoff(req.recording)
	}
	return plan
}

// run scans with the given scan and returns all a caller can see of it, and the first stage's count of matches.
func (c scanCase) run(ctx context.Context, e *Engine, scan func(*searchPlan, searchOrder, []string)) (scanOutcome, int) {
	epoch := e.Store.search.purgeEpoch.Load()
	plan := c.plan(ctx, e)
	req := plan.stages[0].req
	scan(plan, req.order, c.extra)
	var o scanOutcome
	for _, s := range plan.stages {
		hits := make(map[bucketKey][]tieredHit)
		for key, b := range s.buckets {
			hits[key] = slices.Clone(b.hits)
		}
		o.Buckets = append(o.Buckets, hits)
		if s.coverage != nil {
			o.Totals = append(o.Totals, s.coverage.total)
			o.IDs = append(o.IDs, s.coverage.ids)
		}
	}
	report := searchReport{Query: c.query, Words: words(c.query)}
	matched := plan.stages[0].matched
	o.Report = plan.finish(report, nil)
	o.Handoff = req.handoff != nil
	if o.Handoff && ctx.Err() == nil {
		var coverage *searchCoverage
		if c.count > 0 {
			coverage = &searchCoverage{maxCount: c.count, ids: []string{}}
		}
		ctx = context.WithValue(ctx, searchHandoffKey{}, req.handoff)
		o.Promoted, o.PromotedOK = e.searchHybrid(ctx, epoch, report, coverage, c.kind, true, c.limit, c.skipPath, nil)
		if coverage != nil {
			o.PromotedN, o.PromotedID = coverage.total, coverage.ids
		}
	}
	return o, matched
}

func groupedScan(p *searchPlan, order searchOrder, extraDirs []string) { p.scan(order, extraDirs) }

func reopen(t testing.TB, dir string) *Engine {
	t.Helper()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	e.SetClock(func() time.Time { return time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC) })
	return e
}

// roomDays writes files message days of 30 chats, newest first: the order a scan reads them in. text gives the
// content of the i-th.
func roomDays(t testing.TB, files int, text func(i int) string) string {
	t.Helper()
	_, dir := tierTestEngine(t)
	if err := os.Remove(filepath.Join(dir, "README.md")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for i := range files {
		tierWrite(t, dir, roomDay(i), text(i))
	}
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	return dir
}

func roomDay(i int) string {
	day := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(i / 30))
	return fmt.Sprintf("chats/room-%02d/messages/%s.md", i%30, day.Format(time.DateOnly))
}

// groupArchive has words in the places that decide what a scan may leave out: nowhere, in every file, only in the
// newest or the oldest, in a run in the middle, often enough in one chat to fill its share, and only outside chats.
func groupArchive(t testing.TB, seed uint64) string {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 7))
	const files = 420
	from := 60 + rng.IntN(200)
	filler := func(b *strings.Builder) {
		b.WriteString("everywhere amber\n")
		if rng.IntN(40) == 0 {
			b.WriteString("sparse reed\n")
		}
		switch rng.IntN(60) {
		case 0:
			b.WriteString("orchard and quartz\n")
		case 1:
			b.WriteString("orchard\nbasalt\nquartz\n")
		case 2:
			b.WriteString("quartz\n")
		case 3:
			b.WriteString("\u6d77\u5cb8 and \u8a18\u9332\n")
		}
	}
	dir := roomDays(t, files, func(i int) string {
		var b strings.Builder
		filler(&b)
		if i < 5 {
			b.WriteString("newest\n")
		}
		if i == files-1 {
			b.WriteString("oldest\n")
		}
		if i >= from && i < from+50 {
			b.WriteString("middle\nmiddle again\n")
		}
		if i%30 == 3 && i >= from {
			b.WriteString(strings.Repeat("crowded (pier)\n", 9))
		}
		return b.String()
	})
	for i := range 60 {
		var b strings.Builder
		filler(&b)
		text := strings.ReplaceAll(strings.TrimSpace(b.String()), "\n", " ")
		body := "outside " + text
		if i%4 == 0 {
			body = "" // known by its title only
		}
		tierWrite(t, dir, fmt.Sprintf("docs/doc-%02d.json", i), fmt.Sprintf(`{"id":"doc-%02d","title":"outside %s","content":%q,"modified_at":"2025-%02d-11T00:00:00Z"}`, i, text, body, 1+rng.IntN(12)))
		if i%3 == 0 {
			tierWrite(t, dir, fmt.Sprintf("projects/field-%02d/summary.md", i), "outside\n"+b.String())
			tierWrite(t, dir, fmt.Sprintf("moments/posts/%03d.md", i), b.String())
		}
	}
	at := time.Now().Add(-time.Hour)
	for _, pattern := range []string{"docs/*.json", "projects/*/summary.md", "moments/posts/*.md"} {
		paths, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil || len(paths) == 0 {
			t.Fatal(pattern, err)
		}
		for _, path := range paths {
			old := at.Add(-time.Duration(rng.IntN(9000)) * time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func TestScanGroupParity(t *testing.T) {
	queries := []string{"nowhere", "everywhere", "newest", "oldest", "middle", "crowded", "outside", "sparse", "sparse reed", "orchard quartz", "quartz nowhere", "\u6d77\u5cb8\u8a18\u9332"}
	for seed := range uint64(3) {
		dir := groupArchive(t, seed)
		extra := t.TempDir()
		for i := range 20 {
			tierWrite(t, extra, fmt.Sprintf("note-%02d.md", i), "everywhere sparse outside\n")
		}
		e := reopen(t, dir)
		rng := rand.New(rand.NewPCG(seed, 11))
		ids, promoted := 0, 0
		for _, indexed := range []bool{false, true} {
			if indexed {
				updateIndex(t, e)
			}
			for _, query := range queries {
				for _, limit := range []int{1, 10, 50} {
					c := scanCase{query: query, limit: limit, count: []int{0, 20, 500}[rng.IntN(3)], handoff: rng.IntN(2) == 0}
					c.kind = []string{"", "", KindChat, KindDoc}[rng.IntN(4)]
					hidden := ""
					if rng.IntN(3) == 0 {
						hidden = fmt.Sprintf("room-%02d", rng.IntN(5))
						c.skipPath = func(rel string) bool { return strings.Contains(rel, hidden) || strings.HasSuffix(rel, "7.json") }
					}
					if c.kind == "" && !c.handoff && rng.IntN(2) == 0 {
						c.extra = []string{extra}
					}
					ctx := t.Context()
					walk := rng.IntN(2) == 0
					if walk {
						ctx = context.WithValue(ctx, forceSearchWalk{}, true)
					}
					want, a := c.run(ctx, e, barrierScan)
					got, b := c.run(ctx, e, groupedScan)
					name := fmt.Sprintf("seed=%d indexed=%t query=%q limit=%d count=%d kind=%q hidden=%q handoff=%t extra=%d walk=%t", seed, indexed, query, limit, c.count, c.kind, hidden, c.handoff, len(c.extra), walk)
					if !reflect.DeepEqual(want, got) {
						t.Fatalf("%s\nwant %+v\ngot  %+v", name, want, got)
					}
					// How many matches past the cutoff are counted depends on the group. That there are any does not.
					if (a == 0) != (b == 0) {
						t.Fatalf("%s: %d matches, want %d", name, b, a)
					}
					for _, l := range got.IDs {
						ids += len(l)
					}
					if got.PromotedOK {
						promoted++
					}
				}
			}
		}
		if ids == 0 || promoted == 0 {
			t.Fatalf("the cases cover %d ids and %d promoted searches", ids, promoted)
		}
	}
}

// The public search against the cascade, which reads every file and prunes only days. It reads them in another order,
// so the ids are compared as a set.
func TestScanGroupCascadeParity(t *testing.T) {
	e := reopen(t, groupArchive(t, 9))
	for _, indexed := range []bool{false, true} {
		if indexed {
			updateIndex(t, e)
		}
		for _, query := range []string{"nowhere", "everywhere", "oldest", "middle", "crowded", "outside", "sparse reed", "orchard quartz"} {
			for _, limit := range []int{1, 10, 50} {
				a, b := &searchCoverage{maxCount: 500, ids: []string{}}, &searchCoverage{maxCount: 500, ids: []string{}}
				want := cascadeReference(e, query, limit, a)
				got := e.searchTieredCoveredWithScrub(t.Context(), b, query, "", true, limit, nil, nil, true)
				slices.Sort(a.ids)
				slices.Sort(b.ids)
				if !reflect.DeepEqual(want, got) || a.total != b.total || !slices.Equal(a.ids, b.ids) {
					t.Fatalf("indexed=%t query=%q limit=%d\nwant %+v %+v\ngot  %+v %+v", indexed, query, limit, want, a, got, b)
				}
			}
		}
	}
}

func coldReads(t testing.TB, dir string, ctx context.Context, c scanCase, scan func(*searchPlan, searchOrder, []string)) int {
	t.Helper()
	e := reopen(t, dir)
	e.SetFindCacheLimits(1, 1)
	c.run(ctx, e, scan)
	return int(e.find.reads.Load())
}

// A group reads ahead of a match it cannot know of. It may do so for no more texts than were read without one, and
// never for more than a full group.
func TestScanGroupReadAhead(t *testing.T) {
	const files = 700
	for _, first := range []int{0, 5, 40, 200, 400, 650, files} {
		dir := roomDays(t, files, func(i int) string {
			if i >= first {
				return "harbor-light\n"
			}
			return "amber\n"
		})
		for _, limit := range []int{1, 10, 50} {
			c := scanCase{query: "harbor-light", limit: limit}
			want := coldReads(t, dir, t.Context(), c, barrierScan)
			got := coldReads(t, dir, t.Context(), c, groupedScan)
			t.Logf("first=%d limit=%d: %d reads, %d with a fixed group", first, limit, got, want)
			// The reads under way when a group is full come on top.
			if ahead := min(first+scanWorkers, 128) + 2*scanWorkers; got > want+ahead || first == 0 && got != want {
				t.Errorf("first=%d limit=%d: %d reads, %d with a fixed group", first, limit, got, want)
			}
		}
		if first != 400 {
			continue
		}
		// The index rules out all before the first match, which is early in a full group: those are no reads, and so
		// no reason to read ahead.
		updateIndex(t, reopen(t, dir))
		ctx := context.WithValue(t.Context(), forceSearchWalk{}, true)
		c := scanCase{query: "harbor-light", limit: 10}
		want, got := coldReads(t, dir, ctx, c, barrierScan), coldReads(t, dir, ctx, c, groupedScan)
		t.Logf("indexed: %d reads, %d with a fixed group", got, want)
		if want == 0 || want > 100 || got > want+3*scanWorkers {
			t.Errorf("indexed: %d reads, %d with a fixed group", got, want)
		}
	}
}

// A match that fills a chat's share makes the days read ahead useless to the scan, not to the search it hands over to.
func TestScanGroupHandoffReadsOnce(t *testing.T) {
	_, dir := tierTestEngine(t)
	for i := range 300 {
		text := "amber\n"
		if i >= 130 {
			text = strings.Repeat("harbor (pier)\n", 4)
		}
		day := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -i)
		tierWrite(t, dir, "chats/room/messages/"+day.Format(time.DateOnly)+".md", text)
	}
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	want, _ := scanCase{query: "harbor", limit: 10, handoff: true}.run(t.Context(), reopen(t, dir), barrierScan)
	if !want.PromotedOK || len(want.Report.Hits) == 0 || len(want.Report.Hits) >= 10 {
		t.Fatalf("the search is not handed over: %+v", want)
	}
	e := reopen(t, dir)
	e.SetFindCacheLimits(1, 1)
	checkSingleRead(t, func() {
		if got := e.searchTiered("harbor", true, 10, nil); !reflect.DeepEqual(got, want.Promoted) {
			t.Errorf("want %+v\ngot  %+v", want.Promoted, got)
		}
	})
}

// However large the files are, the texts waiting for a merge stay near the group's limit.
func TestScanGroupHeldBytes(t *testing.T) {
	const size = 128 << 10
	text := strings.Repeat("amber ledger\n", size/13)
	dir := roomDays(t, 160, func(int) string { return text })
	e := reopen(t, dir)
	e.SetFindCacheLimits(1, 1)
	var held, most atomic.Int64
	prior := findReadHook
	findReadHook = func(path string) {
		if filepath.Base(path) == "README.md" { // the store's own
			return
		}
		n := held.Add(int64(len(text)))
		for old := most.Load(); n > old && !most.CompareAndSwap(old, n); old = most.Load() {
		}
	}
	defer func() { findReadHook = prior }()
	merged := 0
	c := scanCase{query: "nowhere", limit: 10, scrub: func(rel, raw string) string {
		if rel != "README.md" {
			held.Add(-int64(len(raw)))
			merged++
		}
		return raw
	}}
	c.run(t.Context(), e, groupedScan)
	if merged != 160 || held.Load() != 0 {
		t.Fatalf("merged %d files, %d bytes left", merged, held.Load())
	}
	if most.Load() > 4<<20+2*scanWorkers*size {
		t.Fatalf("held %d bytes", most.Load())
	}
}

// A canceled scan starts no further read, and still ranks what a large group had read.
func TestScanGroupCancel(t *testing.T) {
	dir := roomDays(t, 600, func(i int) string {
		if i == 150 {
			return "harbor-light\n"
		}
		return "amber\n"
	})
	evidence := filepath.Join(dir, filepath.FromSlash(roomDay(150)))
	for _, scan := range []func(*searchPlan, searchOrder, []string){barrierScan, groupedScan} {
		e := reopen(t, dir)
		e.SetFindCacheLimits(1, 1)
		ctx, cancel := context.WithCancel(t.Context())
		var reads, late atomic.Int64
		var seen atomic.Bool
		prior := findReadHook
		findReadHook = func(path string) {
			if ctx.Err() != nil {
				late.Add(1)
			}
			if path == evidence {
				seen.Store(true)
			}
			if reads.Add(1) >= 180 && seen.Load() {
				cancel()
			}
		}
		got, _ := scanCase{query: "harbor-light", limit: 10}.run(ctx, e, scan)
		findReadHook = prior
		cancel()
		if late.Load() >= scanWorkers || reads.Load() >= 600 {
			t.Fatalf("%d of %d reads began after the cancellation", late.Load(), reads.Load())
		}
		if len(got.Report.Hits) != 1 || got.Report.Hits[0].Path != roomDay(150) {
			t.Fatalf("lost what was read: %+v", got.Report.Hits)
		}
	}
}

func TestEachReturnsAfterEveryCall(t *testing.T) {
	for _, workers := range []int{0, 1, 2, 8, 40} {
		for n := range 40 {
			calls := make([]int, n) // unsynchronized: the race detector checks that each waits
			each(n, workers, func(i int) { calls[i]++ })
			for i, c := range calls {
				if c != 1 {
					t.Fatalf("n=%d workers=%d: %d calls for %d", n, workers, c, i)
				}
			}
		}
	}
}

// f may end its goroutine, as a test's hook does by t.Fatal: each must neither hang nor leave a call running.
func TestEachSurvivesGoexit(t *testing.T) {
	for _, exits := range []func(i int) bool{func(int) bool { return true }, func(i int) bool { return i == 0 }, func(i int) bool { return i%3 == 1 }} {
		for range 50 {
			var running atomic.Int64
			ended := make(chan int64)
			go func() {
				defer func() { ended <- running.Load() }()
				each(20, 4, func(i int) {
					running.Add(1)
					defer running.Add(-1)
					runtime.Gosched()
					if exits(i) {
						runtime.Goexit()
					}
				})
			}()
			select {
			case n := <-ended:
				if n != 0 {
					t.Fatalf("%d calls outlived each", n)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("each hangs")
			}
		}
	}
}

func TestEachRunsWorkersCallsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, n := range []int{2, 7, 8, 9, 64} {
			start := time.Now()
			each(n, 8, func(int) { <-time.After(time.Second) })
			if took, want := time.Since(start), time.Duration((n+7)/8)*time.Second; took != want {
				t.Fatalf("%d calls took %s, want %s", n, took, want)
			}
		}
	})
}

// BenchmarkScanGroups searches an archive without an index. The queries hold a character that keeps the search from
// handing over to the ranked view, so that it is the scan that is measured.
func BenchmarkScanGroups(b *testing.B) {
	const files = 4000
	dir := roomDays(b, files, func(i int) string {
		text := strings.Repeat("amber ledger with a line of ordinary text\n", 16) + "dense-word\n"
		if i >= files/2 {
			text += "older-word\n"
		}
		return text
	})
	cases := map[string]scanCase{
		"absent": {query: "absent-word"}, "older": {query: "older-word"}, "dense": {query: "dense-word"}, "dense_counted": {query: "dense-word", count: 500},
	}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		c := cases[name]
		for _, warm := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/warm=%t", name, warm), func(b *testing.B) {
				e := reopen(b, dir)
				if !warm {
					e.SetFindCacheLimits(1, 1)
				}
				run := func() {
					var coverage *searchCoverage
					if c.count > 0 {
						coverage = &searchCoverage{maxCount: c.count, ids: []string{}}
					}
					e.searchTieredCovered(b.Context(), coverage, c.query, "", true, 10, nil)
				}
				run()
				before := e.find.reads.Load()
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					run()
				}
				b.StopTimer()
				b.ReportMetric(float64(e.find.reads.Load()-before)/float64(b.N), "reads/op")
			})
		}
	}
}

func BenchmarkEachShort(b *testing.B) {
	for _, n := range []int{8, 128} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var sum atomic.Int64
			b.ReportAllocs()
			for range b.N {
				each(n, 8, func(i int) { sum.Add(int64(i)) })
			}
		})
	}
}
