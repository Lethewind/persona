package kb

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// orderPaths is a search order as paths: the files, the days and the Moments posts.
type orderPaths [3][]string

func pathsOf(o searchOrder) orderPaths {
	var out orderPaths
	for i, l := range [][]*dirEnt{o.files, o.days, o.moments} {
		for _, d := range l {
			out[i] = append(out[i], d.rel)
		}
	}
	return out
}

// rankedByWalk is rankedFiles as it was before its order was kept between searches: every directory read from disk a
// level at a time, and the days sorted, on every call.
func rankedByWalk(e *Engine, kind string, messages bool) orderPaths {
	var o searchOrder
	dirs := []*dirEnt{{}}
	for depth := 0; len(dirs) > 0; depth++ {
		var next []*dirEnt
		for _, dir := range dirs {
			des, _ := os.ReadDir(filepath.Join(e.Store.Dir, filepath.FromSlash(dir.rel)))
			for _, de := range des {
				d := newDirEnt(dir.rel, de.Name(), de.IsDir())
				if de.Type()&os.ModeSymlink != 0 && isProjectLogShardRel(d.rel) {
					continue
				}
				switch {
				case d.dir:
					if searchSubdir(&d, depth, kind, messages) {
						next = append(next, &d)
					}
				case d.day:
					if messages && d.kind() == KindChat {
						o.days = append(o.days, &d)
					}
				case d.moment:
					if kind == "" && strings.HasSuffix(d.name, ".md") {
						o.moments = append(o.moments, &d)
					}
				case d.file:
					o.files = append(o.files, &d)
				}
			}
		}
		dirs = next
	}
	slices.SortFunc(o.days, func(a, b *dirEnt) int {
		return cmp.Or(cmp.Compare(b.name, a.name), cmp.Compare(a.rel, b.rel))
	})
	return pathsOf(o)
}

// orderTree is a data dir that tests change a step at a time.
type orderTree struct {
	t   testing.TB
	dir string
	at  time.Time
}

func newOrderTree(t testing.TB, chats, days int) (*Engine, *orderTree) {
	t.Helper()
	e, dir := tierTestEngine(t)
	o := &orderTree{t: t, dir: dir, at: time.Now().Add(-48 * time.Hour)}
	for i := range chats {
		for d := range days {
			o.write(fmt.Sprintf("chats/c%03d/messages/%s.md", i, orderDay(d)))
		}
		o.write(fmt.Sprintf("chats/c%03d/summary.md", i))
	}
	for _, rel := range []string{
		"projects/p1/summary.md", "projects/p1/logs/2026-01.md", "projects/p2/log.md", "topics/t1/summary.md",
		"people/u1/summary.md", "docs/a.md", "docs/sub/deep/b.md", "meetings/m1.md", "events/e1.md",
		"moments/posts/001.md", "moments/posts/002.md", "recordings/r1/summary.md", "README.md",
	} {
		o.write(rel)
	}
	o.settle()
	return e, o
}

func orderDay(i int) string {
	return time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
}

func (o *orderTree) path(rel string) string { return filepath.Join(o.dir, filepath.FromSlash(rel)) }

func (o *orderTree) write(rel string) {
	o.t.Helper()
	tierWrite(o.t, o.dir, rel, "- 09:00 Sam: alpha note in "+rel+"\n")
}

func (o *orderTree) must(err error) {
	o.t.Helper()
	if err != nil {
		o.t.Fatal(err)
	}
}

// settle gives each directory changed since the last call a modification time of its own in the past. Listings are
// kept from then on, and only that time says that they changed.
func (o *orderTree) settle() {
	o.t.Helper()
	recent := time.Now().Add(-time.Hour)
	o.must(filepath.WalkDir(o.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if err != nil || fi.ModTime().Before(recent) {
			return err
		}
		o.at = o.at.Add(time.Second)
		return os.Chtimes(p, o.at, o.at)
	}))
}

type orderArgs struct {
	kind     string
	messages bool
}

var orderArgSets = []orderArgs{{"", true}, {"", false}, {KindChat, true}, {KindChat, false}, {KindProject, true}, {KindDoc, false}, {"nothing", true}}

// checkSearchOrder compares the engine's order for each set of arguments with a walk from scratch, twice in a row and then
// in turn, and what Find walks on the same cache with what it walks on an empty one.
func checkSearchOrder(t *testing.T, step string, e *Engine) {
	t.Helper()
	check := func(a orderArgs, how string) {
		t.Helper()
		if got, want := pathsOf(e.rankedFiles(a.kind, a.messages)), rankedByWalk(e, a.kind, a.messages); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s, %s, kind %q messages %v:\n got %v\nwant %v", step, how, a.kind, a.messages, got, want)
		}
	}
	for _, a := range orderArgSets {
		check(a, "first")
		check(a, "again")
	}
	for _, a := range orderArgSets {
		check(a, "in turn")
	}
	got, want := e.files(), (&Engine{Store: e.Store}).files()
	if !reflect.DeepEqual(walkPaths(e.Store.Dir, got.all), walkPaths(e.Store.Dir, want.all)) {
		t.Fatalf("%s: Find's walk differs from one from scratch", step)
	}
	check(orderArgSets[0], "after Find")
}

// The order kept between searches is the one a walk gives after any change of the tree, whether or not the changed
// directories' listings may be kept yet.
func TestSearchOrderFollowsEveryChange(t *testing.T) {
	steps := []struct {
		name string
		do   func(o *orderTree)
	}{
		{"nothing changed", func(o *orderTree) {}},
		{"day added", func(o *orderTree) { o.write("chats/c001/messages/2026-02-01.md") }},
		{"same day added elsewhere", func(o *orderTree) { o.write("chats/c000/messages/2026-02-01.md") }},
		{"day removed", func(o *orderTree) { o.must(os.Remove(o.path("chats/c001/messages/2026-02-01.md"))) }},
		{"day renamed", func(o *orderTree) {
			o.must(os.Rename(o.path("chats/c000/messages/2026-02-01.md"), o.path("chats/c000/messages/2025-02-01.md")))
		}},
		{"day moved to another chat", func(o *orderTree) {
			o.must(os.Rename(o.path("chats/c000/messages/2025-02-01.md"), o.path("chats/c002/messages/2025-02-01.md")))
		}},
		{"new chat", func(o *orderTree) { o.write("chats/a-new/messages/2026-01-02.md") }},
		{"chat renamed", func(o *orderTree) { o.must(os.Rename(o.path("chats/a-new"), o.path("chats/z-new"))) }},
		{"chat removed", func(o *orderTree) { o.must(os.RemoveAll(o.path("chats/c002"))) }},
		{"chat removed and written again", func(o *orderTree) {
			o.must(os.RemoveAll(o.path("chats/c001")))
			o.write("chats/c001/messages/2026-01-09.md")
		}},
		{"messages directory replaced by a file", func(o *orderTree) {
			o.must(os.RemoveAll(o.path("chats/z-new/messages")))
			o.write("chats/z-new/messages")
		}},
		{"chat replaced by a file", func(o *orderTree) {
			o.must(os.RemoveAll(o.path("chats/z-new")))
			o.write("chats/z-new")
		}},
		{"file replaced by a chat", func(o *orderTree) {
			o.must(os.Remove(o.path("chats/z-new")))
			o.write("chats/z-new/messages/2026-01-03.md")
		}},
		{"document replaced by a directory", func(o *orderTree) {
			o.must(os.Remove(o.path("docs/a.md")))
			o.write("docs/a.md/inner.md")
		}},
		{"kind directory removed", func(o *orderTree) { o.must(os.RemoveAll(o.path("topics"))) }},
		{"kind directory back", func(o *orderTree) { o.write("topics/t2/summary.md") }},
		{"log shard added", func(o *orderTree) { o.write("projects/p2/logs/2026-02.md") }},
		{"log shard replaced by a symlink", func(o *orderTree) {
			o.must(os.Remove(o.path("projects/p2/logs/2026-02.md")))
			if err := os.Symlink(o.path("README.md"), o.path("projects/p2/logs/2026-02.md")); err != nil {
				o.t.Log("no symlinks here:", err)
			}
		}},
		{"chat reached through a symlink", func(o *orderTree) {
			if err := os.Symlink(o.path("chats/c000"), o.path("chats/link")); err != nil {
				o.t.Log("no symlinks here:", err)
			}
		}},
		{"post added", func(o *orderTree) { o.write("moments/posts/003.md") }},
		{"hidden and attached files", func(o *orderTree) {
			o.write("chats/.hidden/messages/2026-01-01.md")
			o.write("chats/c000/messages/.draft.md")
			o.write("chats/c000/attachments/x.md")
			o.write("attachments/y.md")
		}},
		{"directory only Find visits", func(o *orderTree) { o.write("docs/sub/deep/c.md") }},
		{"directory only Find visits removed", func(o *orderTree) { o.must(os.RemoveAll(o.path("docs/sub/deep"))) }},
		{"file at the root", func(o *orderTree) { o.write("NOTES.md") }},
		{"chats emptied", func(o *orderTree) {
			o.must(os.RemoveAll(o.path("chats")))
			o.must(os.Mkdir(o.path("chats"), 0o755))
		}},
	}
	for _, settled := range []bool{true, false} {
		e, tree := newOrderTree(t, 3, 4)
		for _, s := range steps {
			s.do(tree)
			if settled {
				tree.settle()
			}
			checkSearchOrder(t, fmt.Sprintf("%s (settled %v)", s.name, settled), e)
		}
	}
}

// change does one random thing to the tree. A target that is not there is left alone.
func (o *orderTree) change(r *rand.Rand) string {
	o.t.Helper()
	chat := func() string { return fmt.Sprintf("chats/c%03d", r.IntN(6)) }
	day := func() string { return chat() + "/messages/" + orderDay(r.IntN(6)) + ".md" }
	other := []string{"docs/a.md", "docs/sub/b.md", "projects/p1/log.md", "projects/p3/logs/2026-03.md", "topics/t1/summary.md", "moments/posts/004.md", "TODO.md"}
	name := ""
	switch r.IntN(8) {
	case 0, 1:
		rel := day()
		o.write(rel)
		name = "write " + rel
	case 2:
		rel := day()
		_ = os.Remove(o.path(rel))
		name = "remove " + rel
	case 3:
		from, to := day(), day()
		_ = os.Rename(o.path(from), o.path(to))
		name = "rename " + from + " to " + to
	case 4:
		rel := chat()
		_ = os.RemoveAll(o.path(rel))
		name = "remove " + rel
	case 5:
		from, to := chat(), chat()
		_ = os.Rename(o.path(from), o.path(to))
		name = "rename " + from + " to " + to
	case 6:
		rel := other[r.IntN(len(other))]
		o.write(rel)
		name = "write " + rel
	default:
		rel := other[r.IntN(len(other))]
		_ = os.RemoveAll(o.path(rel))
		name = "remove " + rel
	}
	if r.IntN(4) > 0 {
		o.settle()
		name += ", settled"
	}
	return name
}

// The same for random changes, arguments and byte caps, with several changes between two searches.
func TestSearchOrderFollowsRandomChanges(t *testing.T) {
	for seed := range uint64(6) {
		r := rand.New(rand.NewPCG(seed, 1))
		e, tree := newOrderTree(t, 3, 4)
		var log []string
		for range 60 {
			for range r.IntN(3) {
				log = append(log, tree.change(r))
			}
			if r.IntN(8) == 0 {
				limit := []int64{0, 1, 2 << 10, 8 << 10, 16 << 10}[r.IntN(5)]
				e.SetFindDirsCacheBytes(limit)
				log = append(log, fmt.Sprint("cap ", limit))
			}
			if r.IntN(4) == 0 {
				e.files()
				log = append(log, "Find")
			}
			a := orderArgSets[r.IntN(len(orderArgSets))]
			if r.IntN(2) == 0 {
				a = orderArgSets[0]
			}
			log = append(log, fmt.Sprint("search ", a))
			if got, want := pathsOf(e.rankedFiles(a.kind, a.messages)), rankedByWalk(e, a.kind, a.messages); !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d after\n%s\n got %v\nwant %v", seed, strings.Join(log, "\n"), got, want)
			}
		}
	}
}

// A directory changed so recently that its next change may leave the same stat is read again by every search.
func TestSearchOrderIsNotKeptWhileADirectorySettles(t *testing.T) {
	e, tree := newOrderTree(t, 2, 2)
	dir := tree.path("chats/c000/messages")
	soon := time.Now().Add(time.Hour) // still settling however slow the test is
	names := []string{"2026-03-01.md", "2026-03-02.md"}
	tree.write("chats/c000/messages/" + names[0])
	for i := range 6 {
		tree.must(os.Chtimes(dir, soon, soon))
		checkSearchOrder(t, fmt.Sprint("swap ", i), e)
		tree.must(os.Rename(filepath.Join(dir, names[i%2]), filepath.Join(dir, names[(i+1)%2])))
	}
}

// Two engines' worth of data dirs behind one cache: an order belongs to the directory it was walked from.
func TestSearchOrderBelongsToItsDataDir(t *testing.T) {
	e, _ := newOrderTree(t, 2, 2)
	other, _ := newOrderTree(t, 3, 1)
	checkSearchOrder(t, "first", e)
	e.Store = other.Store
	checkSearchOrder(t, "second", e)
}

// Every date among the days has its rank, whichever order they come in and however many chats share it.
func TestDayRanksCoverEveryDate(t *testing.T) {
	e, tree := newOrderTree(t, 3, 5)
	tree.write("chats/c001/messages/2025-12-31.md")
	tree.write("chats/c002/messages/not-a-date.md")
	tree.settle()
	req := newSearchRequest(context.Background(), e, "", true, nil)
	req.prepare(nil)
	days := slices.Clone(req.order.days)
	if len(days) < 16 {
		t.Fatalf("%d days", len(days))
	}
	want, ranks := map[string]time.Time{}, map[string]time.Time{}
	s := &tieredScan{engine: e, ctx: context.Background(), now: e.now(), zone: e.Store.Zone()}
	for _, d := range days {
		date := strings.TrimSuffix(d.name, ".md")
		want[d.name], _ = time.ParseInLocation(time.DateOnly, date, e.Store.Zone())
		ranks[d.name] = s.calendarRank(date)
	}
	if !reflect.DeepEqual(req.dayRanks, want) {
		t.Fatalf("request:\n got %v\nwant %v", req.dayRanks, want)
	}
	r := rand.New(rand.NewPCG(1, 1))
	for range 5 {
		if s.rankDays(days); !reflect.DeepEqual(s.dayRanks, ranks) {
			t.Fatalf("scan of %v:\n got %v\nwant %v", days, s.dayRanks, ranks)
		}
		r.Shuffle(len(days), func(i, j int) { days[i], days[j] = days[j], days[i] })
	}
}

// countdownContext ends after its Err was asked a number of times, so a test can stop a search at each place it asks.
type countdownContext struct {
	context.Context
	left atomic.Int64
}

func newCountdown(n int) *countdownContext {
	c := &countdownContext{Context: context.Background()}
	c.left.Store(int64(n))
	return c
}

func (c *countdownContext) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

func (c *countdownContext) ended() bool { return c.left.Load() < 0 }

// A walk canceled at any point returns part of the order, and the next one is whole again.
func TestCanceledSearchOrderLeavesTheNextOneWhole(t *testing.T) {
	e, tree := newOrderTree(t, 4, 3)
	want := rankedByWalk(e, "", true)
	finished := 0
	for n := 0; finished < 3; n++ {
		if n > 1000 {
			t.Fatal("the walk asks its context without end")
		}
		if n%2 == 1 { // go on from a kept order that no longer holds
			tree.at = tree.at.Add(time.Second)
			tree.must(os.Chtimes(tree.path("chats/c002/messages"), tree.at, tree.at))
		}
		ctx := newCountdown(n)
		got := pathsOf(e.rankedFilesContext(ctx, "", true))
		if !ctx.ended() {
			finished++
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("stopped after %d: finished with\n got %v\nwant %v", n, got, want)
			}
		}
		if len(got[0]) > len(want[0]) || !slices.Equal(got[0], want[0][:len(got[0])]) {
			t.Fatalf("stopped after %d: files %v are not the first of %v", n, got[0], want[0])
		}
		for i := 1; i < len(got); i++ {
			for _, rel := range got[i] {
				if !slices.Contains(want[i], rel) {
					t.Fatalf("stopped after %d: unexpected %s", n, rel)
				}
			}
		}
		if got := pathsOf(e.rankedFiles("", true)); !reflect.DeepEqual(got, want) {
			t.Fatalf("after a walk stopped after %d:\n got %v\nwant %v", n, got, want)
		}
	}
}

// A canceled walk may give part of the order, but never the kept one once a directory of it has changed.
func TestCanceledSearchNeverGivesAStaleOrder(t *testing.T) {
	e, tree := newOrderTree(t, 3, 2)
	gone := "chats/c001/messages/" + orderDay(1) + ".md"
	for n, finished := 0, 0; finished < 3; n++ {
		if n > 1000 {
			t.Fatal("the walk asks its context without end")
		}
		if got := pathsOf(e.rankedFiles("", true)); !slices.Contains(got[1], gone) {
			t.Fatalf("%s is not in the order to keep: %v", gone, got)
		}
		// The order still holds here, but a search that has ended gets none of it.
		if got := pathsOf(e.rankedFilesContext(newCountdown(0), "", true)); len(got[0])+len(got[1])+len(got[2]) != 0 {
			t.Fatalf("a search that had ended was given %v", got)
		}
		tree.must(os.Remove(tree.path(gone)))
		tree.settle()
		ctx := newCountdown(n)
		if got := pathsOf(e.rankedFilesContext(ctx, "", true)); slices.Contains(got[1], gone) {
			t.Fatalf("stopped after %d: %s was removed before the walk began", n, gone)
		}
		if !ctx.ended() {
			finished++
		}
		tree.write(gone)
		tree.settle()
	}
}

// A search canceled while it checks the directories, or later, says so unless its result is whole. It has no hit
// that the whole search does not.
func TestCanceledSearchReportsThePartialOrder(t *testing.T) {
	e, _ := newOrderTree(t, 4, 3)
	at := time.Now()
	e.clock = func() time.Time { return at } // scores decay with age
	for _, q := range []string{"alpha", "alpha note"} {
		search := func(ctx context.Context) (searchReport, bool) {
			stats := newSearchRunStats()
			rep := e.searchTieredCovered(contextWithSearchStats(ctx, stats), nil, q, "", true, 100, nil)
			return rep, stats.interrupted.Load()
		}
		want, stopped := search(context.Background())
		if stopped || len(want.Hits) < 15 {
			t.Fatalf("%q: interrupted %v with %d hits", q, stopped, len(want.Hits))
		}
		lines := map[string]bool{}
		for _, h := range want.Hits {
			lines[h.Path+"\n"+h.Line] = true
		}
		for n := range 120 {
			ctx := newCountdown(n)
			got, stopped := search(ctx)
			if stopped && !ctx.ended() {
				t.Fatalf("%q stopped after %d: reported before the context ended", q, n)
			}
			// The context may also end after the last file was read; nothing is missing then.
			if !stopped && !reflect.DeepEqual(got, want) {
				t.Fatalf("%q stopped after %d, not reported:\n got %+v\nwant %+v", q, n, got, want)
			}
			for _, h := range got.Hits {
				if !lines[h.Path+"\n"+h.Line] {
					t.Fatalf("%q stopped after %d: unexpected hit %+v", q, n, h)
				}
			}
		}
	}
}

// Searches share the order: none may change it, nor write past its end.
func TestSearchesLeaveTheSharedOrderAlone(t *testing.T) {
	e, tree := newOrderTree(t, 6, 8)
	extra := t.TempDir()
	tierWrite(t, extra, "guide.md", "alpha guide\n")
	for _, messages := range []bool{true, false} {
		e.rankedFiles("", messages)
		shared := e.rankedFiles("", messages)
		groups := func(o searchOrder) [][]*dirEnt { return [][]*dirEnt{o.files, o.days, o.moments} }
		var before [][]*dirEnt
		var values [][]dirEnt
		for _, g := range groups(shared) {
			before = append(before, slices.Clone(g))
			var v []dirEnt
			for _, d := range g {
				v = append(v, *d)
			}
			values = append(values, v)
		}
		for _, q := range []string{"alpha", "alpha note", "c001", "nowhere", "note 2026-01-03 absent"} {
			for _, dirs := range [][]string{nil, {extra}} {
				e.ExtraDirs = dirs
				for _, kind := range []string{"", KindChat, KindProject} {
					e.searchTieredCovered(context.Background(), &searchCoverage{ids: []string{}}, q, kind, messages, 5, nil)
					e.searchTieredCovered(newCountdown(40), nil, q, kind, messages, 5, func(rel string) bool { return strings.Contains(rel, "c002") })
				}
			}
			e.Search(q, messages, 5)
			e.Find(q, 5)
		}
		for i, g := range groups(shared) {
			if !slices.Equal(g, before[i]) {
				t.Fatalf("messages %v: a search changed group %d of the shared order", messages, i)
			}
			for j, d := range g {
				if *d != values[i][j] {
					t.Fatalf("messages %v: a search changed %s", messages, values[i][j].rel)
				}
			}
		}
	}
	checkSearchOrder(t, "after the searches", e)
	tree.write("chats/c001/messages/2026-04-01.md")
	tree.settle()
	checkSearchOrder(t, "after a change", e)
}

// Searches of every shape share one cache while directories change and its byte cap moves. Every completed search
// finds the lines that were there all along, any search interrupted by a concurrent removal returns no partial hits,
// and once the writers stop the order is a fresh walk's.
func TestConcurrentSearchesShareTheOrder(t *testing.T) {
	e, tree := newOrderTree(t, 5, 4)
	tierWrite(t, tree.dir, "projects/p1/summary.md", "stable marker stands here\n")
	tierWrite(t, tree.dir, "chats/c004/messages/2026-01-20.md", "- 09:00 Sam: stable marker of the day\n")
	tree.settle()
	const rounds = 25
	const searchers = 6
	turns := make(chan struct{}, searchers*rounds) // one for each search done: the writers make a change for each
	var completed atomic.Int64
	var searches, writers sync.WaitGroup
	for g := range searchers {
		searches.Go(func() {
			for i := range rounds {
				q := []string{"marker", "stable marker"}[i%2]
				kind := []string{"", "", KindProject, KindChat}[(g+i)%4]
				stats := newSearchRunStats()
				rep := e.searchTieredCovered(contextWithSearchStats(context.Background(), stats), nil, q, kind, true, 20, nil)
				if stats.interrupted.Load() {
					if len(rep.Hits) != 0 {
						t.Errorf("%q in %q returned %d hits despite interruption", q, kind, len(rep.Hits))
					}
				} else {
					completed.Add(1)
					for path, in := range map[string]string{"projects/p1/summary.md": KindProject, "chats/c004/messages/2026-01-20.md": KindChat} {
						if (kind == "" || kind == in) && !slices.ContainsFunc(rep.Hits, func(h tieredHit) bool { return filepath.ToSlash(h.Path) == path }) {
							t.Errorf("%q in %q misses %s", q, kind, path)
						}
					}
				}
				if g == 0 {
					e.Find("marker", 5)
				}
				turns <- struct{}{}
			}
		})
	}
	// Each writer owns a chat, and gives its directory a time of its own so that listings and orders are kept.
	for g := range 2 {
		writers.Go(func() {
			dir := tree.path(fmt.Sprintf("chats/c%03d/messages", g))
			i := 0
			for range turns {
				p := filepath.Join(dir, "2026-03-01.md")
				var err error
				if i%2 == 0 {
					err = os.WriteFile(p, []byte("- 09:00 Sam: passing note\n"), 0o600)
				} else {
					err = os.Remove(p)
				}
				i++
				at := tree.at.Add(time.Duration(i) * time.Minute)
				if err == nil {
					err = os.Chtimes(dir, at, at)
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	writers.Go(func() {
		i := 0
		for range turns {
			e.SetFindDirsCacheBytes([]int64{0, 4 << 10, 12 << 10}[i%3])
			i++
		}
		e.SetFindDirsCacheBytes(0)
	})
	searches.Wait()
	close(turns)
	writers.Wait()
	if completed.Load() == 0 {
		t.Fatal("no concurrent search completed")
	}
	checkSearchOrder(t, "after the writers", e)
}

// BenchmarkSearchOrder is what a search spends on finding which files there are, on an archive of 120 chats with 30
// days each: with nothing changed, after a change of one chat's days, and for one kind only.
func BenchmarkSearchOrder(b *testing.B) {
	e, tree := newOrderTree(b, 120, 30)
	run := func(name, kind string, before func()) {
		b.Run(name, func(b *testing.B) {
			e.rankedFiles(kind, true)
			b.ReportAllocs()
			for b.Loop() {
				before()
				if o := e.rankedFiles(kind, true); len(o.days) != 120*30 {
					b.Fatalf("%d days", len(o.days))
				}
			}
		})
	}
	run("unchanged", "", func() {})
	changed := tree.path("chats/c060/messages")
	run("one_directory_changed", "", func() {
		tree.at = tree.at.Add(time.Millisecond)
		tree.must(os.Chtimes(changed, tree.at, tree.at))
	})
	run("chats_only", KindChat, func() {})
}

// BenchmarkSearchTieredManyDays is a whole warm search on the same archive, without an index.
func BenchmarkSearchTieredManyDays(b *testing.B) {
	e, _ := newOrderTree(b, 120, 30)
	e.searchTiered("alpha", true, 40, nil)
	b.ReportAllocs()
	for b.Loop() {
		if rep := e.searchTiered("alpha", true, 40, nil); len(rep.Hits) == 0 {
			b.Fatal("no hits")
		}
	}
}

// A directory probe or read failure interrupts the ranked walk, drops any retained order and walk, never caches or
// reuses a failed order, and leaves cache byte accounting consistent.
func TestRankedOrderFailureInterruptsAndDropsCachedOrder(t *testing.T) {
	emptyOrder := func(o searchOrder) bool {
		return len(o.files) == 0 && len(o.days) == 0 && len(o.moments) == 0
	}

	t.Run("lost_root_after_cached_order", func(t *testing.T) {
		e, tree := newOrderTree(t, 2, 2)
		e.rankedFiles("", true)
		e.files()
		if e.find.ranked == nil || e.find.walk == nil {
			t.Fatal("expected cached ranked order and walk before removal")
		}
		tree.must(os.RemoveAll(tree.dir))

		stats := newSearchRunStats()
		got := e.rankedFilesContext(contextWithSearchStats(context.Background(), stats), "", true)
		if !emptyOrder(got) || !stats.interrupted.Load() {
			t.Fatalf("lost root: empty=%v interrupted=%v", emptyOrder(got), stats.interrupted.Load())
		}
		if e.find.ranked != nil || e.find.walk != nil || e.find.walked || !e.find.incomplete {
			t.Fatalf("lost root left stale cache state: ranked=%v walk=%v walked=%v incomplete=%v",
				e.find.ranked != nil, e.find.walk != nil, e.find.walked, e.find.incomplete)
		}
		checkDirsCharge(t, "lost root", &e.find)

		if text, _, _, _, _, partial, err := e.SearchCoverageContext(context.Background(), "alpha", "", true, 10, nil); text != "" || partial || !errors.Is(err, ErrSearchIncomplete) {
			t.Fatalf("lost root coverage search: text=%q partial=%v err=%v", text, partial, err)
		}
	})

	t.Run("read_only_absent_then_present_then_lost", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "archive")
		st, err := OpenReadOnly(root)
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: st}

		stats := newSearchRunStats()
		got := e.rankedFilesContext(contextWithSearchStats(context.Background(), stats), "", true)
		if !emptyOrder(got) || stats.interrupted.Load() || e.find.ranked != nil || !e.find.incomplete {
			t.Fatalf("initially absent root: empty=%v interrupted=%v ranked=%v incomplete=%v",
				emptyOrder(got), stats.interrupted.Load(), e.find.ranked != nil, e.find.incomplete)
		}
		checkDirsCharge(t, "initially absent root", &e.find)

		tierWrite(t, root, "docs/a.md", "alpha note\n")
		past := time.Now().Add(-2 * time.Hour)
		for _, p := range []string{filepath.Join(root, "docs"), root} {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
		}

		stats = newSearchRunStats()
		got = e.rankedFilesContext(contextWithSearchStats(context.Background(), stats), "", true)
		if stats.interrupted.Load() || len(got.files) != 1 || e.find.ranked == nil {
			t.Fatalf("present root: interrupted=%v files=%d ranked=%v",
				stats.interrupted.Load(), len(got.files), e.find.ranked != nil)
		}
		kept := e.find.ranked
		checkDirsCharge(t, "present root", &e.find)

		stats = newSearchRunStats()
		got = e.rankedFilesContext(contextWithSearchStats(context.Background(), stats), "", true)
		if stats.interrupted.Load() || len(got.files) != 1 || e.find.ranked != kept {
			t.Fatalf("reused present root: interrupted=%v files=%d reused=%v",
				stats.interrupted.Load(), len(got.files), e.find.ranked == kept)
		}

		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
		stats = newSearchRunStats()
		got = e.rankedFilesContext(contextWithSearchStats(context.Background(), stats), "", true)
		if !emptyOrder(got) || !stats.interrupted.Load() || e.find.ranked != nil || !e.find.incomplete {
			t.Fatalf("lost read-only root: empty=%v interrupted=%v ranked=%v incomplete=%v",
				emptyOrder(got), stats.interrupted.Load(), e.find.ranked != nil, e.find.incomplete)
		}
		checkDirsCharge(t, "lost read-only root", &e.find)
	})

	t.Run("unreadable_subdir_interrupts_and_recovers", func(t *testing.T) {
		e, tree := newOrderTree(t, 2, 2)
		e.rankedFiles("", true)
		e.files()
		if e.find.ranked == nil || e.find.walk == nil {
			t.Fatal("expected cached ranked order and walk before failure")
		}
		locked := tree.path("chats/c999/messages")
		tree.must(os.MkdirAll(locked, 0o755))
		tree.settle()
		tree.must(os.Chmod(locked, 0))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		if _, err := os.ReadDir(locked); err == nil {
			t.Skip("filesystem ignores chmod 0 on directories")
		}

		for attempt := range 2 {
			stats := newSearchRunStats()
			got := e.rankedFilesContext(contextWithSearchStats(context.Background(), stats), "", true)
			if !emptyOrder(got) || !stats.interrupted.Load() {
				t.Fatalf("attempt %d: empty=%v interrupted=%v", attempt, emptyOrder(got), stats.interrupted.Load())
			}
			if e.find.ranked != nil || e.find.walk != nil || e.find.walked || !e.find.incomplete {
				t.Fatalf("attempt %d left stale cache state: ranked=%v walk=%v walked=%v incomplete=%v",
					attempt, e.find.ranked != nil, e.find.walk != nil, e.find.walked, e.find.incomplete)
			}
			checkDirsCharge(t, fmt.Sprintf("unreadable subdir attempt %d", attempt), &e.find)
		}
		if text, _, _, _, _, partial, err := e.SearchCoverageContext(context.Background(), "alpha", "", true, 10, nil); text != "" || partial || !errors.Is(err, ErrSearchIncomplete) {
			t.Fatalf("unreadable subdir coverage search: text=%q partial=%v err=%v", text, partial, err)
		}

		tree.must(os.Chmod(locked, 0o755))
		stats := newSearchRunStats()
		got := e.rankedFilesContext(contextWithSearchStats(context.Background(), stats), "", true)
		if stats.interrupted.Load() || e.find.ranked == nil {
			t.Fatalf("recovery failed: interrupted=%v ranked=%v", stats.interrupted.Load(), e.find.ranked != nil)
		}
		if gotPaths, wantPaths := pathsOf(got), rankedByWalk(e, "", true); !reflect.DeepEqual(gotPaths, wantPaths) {
			t.Fatalf("recovered order mismatch:\n got %v\nwant %v", gotPaths, wantPaths)
		}
		checkDirsCharge(t, "recovered unreadable subdir", &e.find)
	})

	t.Run("failed_listing_never_cached_or_reused", func(t *testing.T) {
		var e Engine
		c := &e.find
		c.walkMu.Lock()
		defer c.walkMu.Unlock()
		c.beginWalkLocked()
		failed := &dirListing{failed: true, stat: fileStat{path: "docs"}, ents: []dirEnt{{rel: "docs/a.md", file: true}}}
		failed.bytes = dirListingBytes("docs", failed)
		c.keepRankedLocked(&rankedWalk{root: "root", dirs: []*dirListing{failed}, order: searchOrder{files: []*dirEnt{&failed.ents[0]}}})
		if c.ranked != nil || failed.ranked || c.walkBytes != 0 {
			t.Fatal("keepRankedLocked retained a walk containing a failed listing")
		}
		c.ranked = &rankedWalk{root: "root", dirs: []*dirListing{failed}, order: searchOrder{files: []*dirEnt{&failed.ents[0]}}}
		if _, ok := c.currentRankedLocked(context.Background(), "root", "", false, 1); ok {
			t.Fatal("currentRankedLocked reused a walk containing a failed listing")
		}
		c.ranked = nil
	})
}
