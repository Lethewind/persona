package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHybridWorkingSet(t *testing.T) {
	e, dir := tierTestEngine(t)
	for i := range 4 {
		tierWrite(t, dir, fmt.Sprintf("projects/p%d/summary.md", i), fmt.Sprintf("Aster aka Pearl%d\nPearl%d schedule", i, i))
	}
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	cache := &e.Store.search.hybrid
	var slots [4]*v2Snapshot
	start := time.Now()
	for i := range 100 {
		n := i % len(slots)
		denied := fmt.Sprintf("projects/p%d/", n)
		text := e.SearchTieredText("Aster schedule", true, 10, func(p string) bool { return strings.HasPrefix(p, denied) })
		if text == "" || strings.Contains(text, denied) {
			t.Fatal(i, text)
		}
		x := cache.slots[0]
		if i < 4 {
			slots[n] = x
		} else if slots[n] != x {
			t.Fatalf("scope %d rebuilt on turn %d", n, i)
		}
	}
	t.Logf("100 alternating searches in %s, 4 initial builds, 96 pointer matches", time.Since(start))
	// Two independent views both include p0.
	if slots[1].files[0].parsed != slots[2].files[0].parsed {
		t.Fatal("did not reuse parsed file across scopes")
	}
	path := filepath.Join(dir, "projects/p0/summary.md")
	if err := os.WriteFile(path, []byte("Zinnia aka Flint\nFlint schedule"), 0600); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	got := e.SearchTieredText("Zinnia schedule", true, 10, func(p string) bool { return strings.HasPrefix(p, "projects/p3/") })
	x := cache.slots[0]
	if !strings.Contains(got, "Flint schedule") || x.files[0].parsed == slots[3].files[0].parsed || x.files[1].parsed != slots[3].files[1].parsed || x.files[2].parsed != slots[3].files[2].parsed {
		t.Fatal("expected just the changed file to be parsed", got)
	}
	t.Logf("edit and search took %s", time.Since(start))
}

func TestHybridLargeArchive(t *testing.T) {
	if testing.Short() {
		t.Skip("large on-disk archive")
	}
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "projects/garden/summary.md", "Foxglove aka Tansy\nTansy watering")
	tierWrite(t, dir, "chats/hall/meta.json", `{"kind":"group"}`)
	day := func(i int) string {
		return "chats/hall/messages/" + time.Date(2025, 1, 1+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly) + ".md"
	}
	// More than 30 MiB. Only the oldest day contains the literal.
	body := strings.Repeat(strings.Repeat("garden ", 18)+"\n", 2100)
	const days = 120
	for i := range days {
		extra := ""
		if i == 0 {
			extra = "past attendance\n"
		}
		if i == days-1 {
			extra = "Lilac aka Ginger\nGinger harvest\n"
		}
		tierWrite(t, dir, day(i), extra+body)
	}
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(t.Context()); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	// The first two targets contain only an alias, so a disk-only
	// literal scan cannot pass either positive control.
	for _, tc := range []struct{ q, want string }{{"Foxglove", "Tansy watering"}, {"Lilac", "Ginger harvest"}, {"past attendance", day(0)}} {
		q, want := tc.q, tc.want
		if got := e.SearchTieredText(q, true, 10, nil); !strings.Contains(got, want) {
			t.Fatalf("%s: %s", q, got)
		}
	}
	elapsed := time.Since(start)
	x := e.Store.search.hybrid.slots[0]
	if x == nil {
		t.Fatal("no active ranking snapshot")
	}
	var bytes, tokens int
	for _, f := range x.files {
		if f.rel == day(0) {
			t.Fatal("oldest day should be streamed")
		}
		bytes += len(f.parsed.raw)
		tokens += f.parsed.tokens
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(e)
	t.Logf("archive >= %d bytes, admitted %d files %d bytes %d rows %d tokens, heap delta %d bytes, 3 queries %s", days*len(body), len(x.files), bytes, len(x.rows), tokens, int64(after.HeapAlloc)-int64(before.HeapAlloc), elapsed)
	if days*len(body) < 30<<20 || bytes > v2MaxBytes || len(x.rows) > v2MaxRows || tokens > v2MaxTokens || len(x.files) > v2MaxFiles {
		t.Fatal("archive budget exceeded")
	}
}

func TestHybridLRUEviction(t *testing.T) {
	e, dir := tierTestEngine(t)
	for i := range 5 {
		tierWrite(t, dir, fmt.Sprintf("projects/item%d/summary.md", i), "harbor lighthouse")
	}
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	c := &e.Store.search.hybrid
	read := func(i int) *v2Snapshot {
		deny := fmt.Sprintf("item%d/", i)
		e.SearchTieredText("harbor lighthouse", true, 10, func(p string) bool { return strings.Contains(p, deny) })
		return c.slots[0]
	}
	a, b := read(0), read(1)
	read(2)
	read(3)
	if read(0) != a {
		t.Fatal("miss on promotion")
	}
	read(4)
	for _, slot := range c.slots {
		if slot == b {
			t.Fatal("least recently used scope still cached")
		}
	}
	if read(0) != a {
		t.Fatal("recently used view evicted")
	}
	e.Store.SearchIndexPurge()
	for _, slot := range c.slots {
		if slot != nil {
			t.Fatal("purge left a live scope")
		}
	}
}

func TestHybridStrictFastPathMatchesFullLex(t *testing.T) {
	e, dir := tierTestEngine(t)
	// Mix body, summary, title, asymmetric TF, and CJK lines with no aliases.
	tierWrite(t, dir, "projects/a/summary.md", "# Harbor Beacon\nharbor beacon short\nharbor beacon extra words filler line\nharbor harbor beacon\n")
	tierWrite(t, dir, "docs/b.md", "harbor beacon body line\n海风 灯塔 巡检\n海风 灯塔\n")
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"harbor beacon", "海风 灯塔"} {
		// Query 1: uses lazy strict fast path (or falls back to full lex on asymmetric TF).
		e.Store.SearchIndexPurge()
		got1 := e.SearchTieredText(q, true, 10, nil)
		// Query 2: force full lex build first, then re-run exact same query.
		x := e.Store.search.hybrid.slots[0]
		if x == nil {
			t.Fatalf("%q: missing snapshot", q)
		}
		x.ensureLex()
		got2 := e.SearchTieredText(q, true, 10, nil)
		if got1 != got2 {
			t.Fatalf("%q: fast path != full lex:\ngot1:\n%s\ngot2:\n%s", q, got1, got2)
		}
	}
}

func TestHybridCacheByteBudgetEvictsLRU(t *testing.T) {
	c := &v2Cache{}
	makeSnap := func(bytes int64) *v2Snapshot {
		x := &v2Snapshot{baseBytes: bytes}
		x.memBytes.Store(bytes)
		return x
	}
	s1 := makeSnap(25 << 20)
	s2 := makeSnap(25 << 20)
	s3 := makeSnap(25 << 20)
	c.slots = [4]*v2Snapshot{s3, s2, s1, nil}
	c.trimBudgetLocked()
	// 25 + 25 <= 64 MiB keeps s3 and s2; adding s1 would be 75 MiB > 64 MiB so s1 is evicted.
	if c.slots[0] != s3 || c.slots[1] != s2 || c.slots[2] != nil {
		t.Fatalf("unexpected budget eviction: %+v", c.slots)
	}
	// A single snapshot larger than the budget is still retained in slots[0].
	huge := makeSnap(v2MaxCacheBytes + (1 << 20))
	c.slots = [4]*v2Snapshot{huge, s3, nil, nil}
	c.trimBudgetLocked()
	if c.slots[0] != huge || c.slots[1] != nil {
		t.Fatalf("slots[0] must be retained and tail evicted: %+v", c.slots)
	}
}

func TestHybridLiteralCandidates(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "docs/notes.md", strings.Repeat("routine activity\n", 1000)+"abcXYZdef mixed\n")
	const q = "XYZ mixed"
	if got := e.SearchTieredText(q, true, 5, nil); !strings.Contains(got, "abcXYZdef") {
		t.Fatal(got)
	}
	x := e.Store.search.hybrid.slots[0]
	if ids := x.candidates(words(q)); len(ids) != 1 || len(x.rows) < 1001 {
		t.Fatalf("sparse candidates %d/%d", len(ids), len(x.rows))
	}
}

// More profiles than slots must not force a recent day behind inactive chats.
func TestHybridDayOrder(t *testing.T) {
	var order searchOrder
	for i := range v2MaxFiles + 1 {
		d := newDirEnt(KindChat+"/"+fmt.Sprint(i), "meta.json", false)
		order.files = append(order.files, &d)
	}
	project := newDirEnt(KindProject+"/sample", "summary.md", false)
	summary := &project
	order.files = append(order.files, summary)
	message := newDirEnt(KindChat+"/"+fmt.Sprint(v2MaxFiles)+"/messages", "2025-01-01.md", false)
	day := &message
	order.days = append(order.days, day)
	got := v2Order(order)
	if len(got) != len(order.files)+1 || got[0] != summary || got[1] != order.files[v2MaxFiles] || got[2] != day {
		t.Fatal("recent chat starved by inactive profiles")
	}
}

func TestHybridSettlingRewrite(t *testing.T) {
	e, dir := tierTestEngine(t)
	const path = "projects/tree/summary.md"
	now := time.Now().Add(time.Minute)
	for _, name := range []string{"copper", "silver"} {
		tierWrite(t, dir, path, name+" leaves")
		if err := os.Chtimes(filepath.Join(dir, path), now, now); err != nil {
			t.Fatal(err)
		}
		if got := e.SearchTieredText(name+" leaves", true, 3, nil); !strings.Contains(got, name+" leaves") {
			t.Fatal(got)
		}
	}
	if got := e.SearchTieredText("copper leaves", true, 3, nil); strings.Contains(got, "copper leaves") {
		t.Fatal(got)
	}
}
