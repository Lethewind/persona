package kb

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestFindCacheTextLRUBoundAndConcurrency(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	// Create 4 aged text files (~1 KiB each).
	paths := make([]string, 4)
	for i := range 4 {
		c := &Chat{ID: fmt.Sprintf("chat-%d", i), Name: fmt.Sprintf("Chat %d", i), Kind: "group"}
		if err := st.PutChat(c); err != nil {
			t.Fatal(err)
		}
		p := st.path(KindChat, c.ID, "summary.md")
		body := fmt.Sprintf("needle-%d %s\n", i, strings.Repeat("x", 1024))
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}

	// Measure one entry's exact cost, then cap text cache to fit 2 entries but not 3.
	firstText, _, ok := e.find.text(paths[0], 1)
	if !ok {
		t.Fatal("failed to read first file")
	}
	singleCost := int64(firstText.cost())
	limit := singleCost*2 + singleCost/2
	e.SetFindCacheLimits(limit, defaultFindKnownCacheBytes)

	// Load file 1 -> cache holds [0, 1] and is now full for another entry of singleCost.
	if _, _, ok := e.find.text(paths[1], 1); !ok {
		t.Fatal("failed to read file 1")
	}
	// Promote file 0. Each subsequent first touch must evict the cold tail.
	if _, _, ok := e.find.text(paths[0], 2); !ok {
		t.Fatal("failed to promote file 0")
	}
	if _, _, ok := e.find.text(paths[2], 2); !ok {
		t.Fatal("failed to read file 2")
	}
	e.find.mu.Lock()
	replacedLRU := e.find.texts[paths[0]] != nil && e.find.texts[paths[1]] == nil && e.find.texts[paths[2]] != nil
	e.find.mu.Unlock()
	if !replacedLRU {
		t.Fatal("admission did not replace the least recently used file")
	}
	if _, _, ok := e.find.text(paths[3], 2); !ok {
		t.Fatal("failed to read file 3")
	}
	e.find.mu.Lock()
	_, has0 := e.find.texts[paths[0]]
	_, has1 := e.find.texts[paths[1]]
	_, has2 := e.find.texts[paths[2]]
	_, has3 := e.find.texts[paths[3]]
	curBytes := int64(e.find.bytes)
	e.find.mu.Unlock()
	if has0 || has1 || !has2 || !has3 {
		t.Fatalf("expected the most recent files [2,3]: has0=%v has1=%v has2=%v has3=%v", has0, has1, has2, has3)
	}
	if curBytes > limit {
		t.Fatalf("text cache bytes %d exceeded cap %d", curBytes, limit)
	}

	// Re-reading file 2 hits cache without disk read.
	readsBefore := e.find.reads.Load()
	if _, _, ok := e.find.text(paths[2], 3); !ok {
		t.Fatal("failed to re-read file 2")
	}
	if e.find.reads.Load() != readsBefore {
		t.Fatal("expected cache hit on file 2")
	}

	// Lowering the cap trims cached bytes immediately.
	e.SetFindCacheLimits(singleCost, defaultFindKnownCacheBytes)
	e.find.mu.Lock()
	trimmedBytes := int64(e.find.bytes)
	e.find.mu.Unlock()
	if trimmedBytes > singleCost {
		t.Fatalf("trimmed text cache bytes %d exceeded new cap %d", trimmedBytes, singleCost)
	}

	// Concurrent readers under tight byte limit remain race-free and stay within budget.
	e.SetFindCacheLimits(limit, defaultFindKnownCacheBytes)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				p := paths[(id+i)%len(paths)]
				if _, _, ok := e.find.text(p, uint64(i+10)); !ok {
					t.Errorf("concurrent read failed for %s", p)
				}
			}
		}(g)
	}
	wg.Wait()
	e.find.mu.Lock()
	finalBytes := int64(e.find.bytes)
	e.find.mu.Unlock()
	if finalBytes > limit {
		t.Fatalf("concurrent text cache bytes %d exceeded cap %d", finalBytes, limit)
	}
}

func TestFindCacheDirsNoThrashingAndKnownSafetyCap(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		c := &Chat{ID: fmt.Sprintf("chat-%02d", i), Name: fmt.Sprintf("Chat %02d", i), Kind: "group"}
		if err := st.PutChat(c); err != nil {
			t.Fatal(err)
		}
		p := st.path(KindChat, c.ID, "summary.md")
		if err := os.WriteFile(p, []byte("shared-token alpha\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	// Default caps retain both directory listings and known entries across repeated walks without thrashing.
	if results := e.Find("shared-token", 50); len(results) != 12 {
		t.Fatalf("first Find returned %d results, want 12", len(results))
	}
	dirReadsAfterFirst := e.find.dirReads.Load()
	if dirReadsAfterFirst == 0 {
		t.Fatal("expected initial Find to read directories")
	}
	e.find.mu.Lock()
	retainedKnown := e.find.known != nil
	e.find.mu.Unlock()
	if !retainedKnown || e.find.knownOverBudget.Load() != 0 {
		t.Fatalf("expected default cap to retain known map without over-budget drops: retained=%v overBudget=%d",
			retainedKnown, e.find.knownOverBudget.Load())
	}

	if results := e.Find("shared-token", 50); len(results) != 12 {
		t.Fatalf("second Find returned %d results, want 12", len(results))
	}
	if got := e.find.dirReads.Load(); got != dirReadsAfterFirst {
		t.Fatalf("second steady-state Find re-read directories: before=%d after=%d", dirReadsAfterFirst, got)
	}
	e.find.walkMu.Lock()
	walked := e.find.walked
	e.find.walkMu.Unlock()
	if !walked {
		t.Fatal("expected steady-state walk to remain cached (walked=true)")
	}

	// An explicitly tightened known safety cap skips retaining an oversized known map and records the counter.
	const knownLimit int64 = 512
	e.SetFindCacheLimits(int64(findCacheBytes), knownLimit)
	if results := e.Find("shared-token", 50); len(results) != 12 {
		t.Fatalf("tight-cap Find returned %d results, want 12", len(results))
	}
	e.find.mu.Lock()
	known := e.find.known
	e.find.mu.Unlock()
	if known != nil {
		t.Fatalf("expected oversized known map not to be retained under cap %d", knownLimit)
	}
	if e.find.knownOverBudget.Load() == 0 {
		t.Fatal("expected knownOverBudget counter to increment when known map exceeded cap")
	}
}

// While no directory changes a search reuses the order itself, also with Find in between, and reads no directory.
func TestRankedOrderIsReusedWhileNothingChanges(t *testing.T) {
	e, tree := newOrderTree(t, 3, 4)
	tree.must(os.RemoveAll(tree.path("docs/sub"))) // only Find visits it, so the two walks would drop each other's
	tree.settle()
	first := e.rankedFiles("", true)
	e.files()
	reads := e.find.dirReads.Load()
	same := func() bool {
		o := e.rankedFiles("", true)
		return &o.files[0] == &first.files[0] && &o.days[0] == &first.days[0]
	}
	for range 3 {
		if !same() {
			t.Fatal("the order was made again")
		}
		if w := e.files(); w != e.files() || !e.find.walked {
			t.Fatal("a search made Find walk again")
		}
	}
	if got := e.find.dirReads.Load(); got != reads {
		t.Fatalf("%d directories read again", got-reads)
	}
	tree.write("chats/c001/messages/2026-05-01.md")
	tree.settle()
	if same() {
		t.Fatal("the order outlived a change")
	}
	if got := e.find.dirReads.Load(); got != reads+1 {
		t.Fatalf("%d directories read after a change of one", got-reads)
	}
}

// A search that reuses the order leaves the cache as the walk it saves would: the same listings, those visited marked,
// Find's walk as valid. So neither Find nor a later eviction can tell, and listings nothing visits do not pile up.
func TestReusedOrderLeavesTheCacheAsAWalkDoes(t *testing.T) {
	state := func(c *findCache) []string {
		var out []string
		for dir, l := range c.dirs {
			out = append(out, fmt.Sprintf("%s visited %v, %d bytes", dir, l.gen == c.walkGen, l.bytes))
		}
		slices.Sort(out)
		return append(out, fmt.Sprintf("%d bytes, walked %v, incomplete %v", c.dirBytes, c.walked, c.incomplete))
	}
	for seed := range uint64(4) {
		r := rand.New(rand.NewPCG(seed, 3))
		e, tree := newOrderTree(t, 3, 4)
		walks := &Engine{Store: e.Store} // never reuses an order
		reused := 0
		for i := range 120 {
			step := ""
			switch n := r.IntN(8); {
			case n == 0:
				step = tree.change(r)
				tree.settle()
				continue
			case n == 1:
				step = "Find"
				e.files()
				walks.files()
			default:
				a := orderArgSets[0]
				if n == 2 {
					a = orderArgSets[r.IntN(len(orderArgSets))]
				}
				step = fmt.Sprint("search ", a)
				before := e.find.ranked
				e.rankedFiles(a.kind, a.messages)
				if before != nil && before == e.find.ranked {
					reused++
				}
				walks.find.dropRankedLocked()
				walks.rankedFiles(a.kind, a.messages)
			}
			if got, want := state(&e.find), state(&walks.find); !slices.Equal(got, want) {
				t.Fatalf("seed %d step %d, %s:\n got %v\nwant %v", seed, i, step, got, want)
			}
		}
		if reused < 20 {
			t.Fatalf("seed %d: only %d orders reused", seed, reused)
		}
	}
}

func TestEntryIndexByteLevelLRUEvictionAndCompleteness(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	const total = 20
	for i := range total {
		slug := fmt.Sprintf("proj-%02d", i)
		if err := s.PutProject(&Project{
			Slug:    slug,
			Name:    fmt.Sprintf("Project %02d", i),
			OneLine: strings.Repeat("summary ", 32),
			Tagging: Tagging{Tags: []string{"bounded", slug}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Cap entryIndex to hold only a subset of the 20 projects.
	const capBytes int64 = 4096
	s.SetEntryIndexCacheBytes(capBytes)

	page, _, count, err := e.ListPage(context.Background(), KindProject, "bounded", false, nil, time.Time{}, time.Time{}, 0, 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	if count != total || len(page) != total {
		t.Fatalf("ListPage returned count=%d len=%d, want %d", count, len(page), total)
	}

	s.metaMu.Lock()
	retainedBytes := s.projectList.bytes + s.projectList.catalogBytes
	retainedRows := len(s.projectList.rows)
	retainedRanked := s.projectList.ranked
	complete := s.projectList.complete
	s.metaMu.Unlock()

	if retainedBytes > capBytes {
		t.Fatalf("entryIndex retained %d bytes > cap %d", retainedBytes, capBytes)
	}
	if retainedRows >= total {
		t.Fatalf("expected LRU eviction to drop rows below %d, got %d", total, retainedRows)
	}
	if complete || retainedRanked != nil {
		t.Fatalf("evicted entryIndex must not pin ranked slice: complete=%v rankedLen=%d", complete, len(retainedRanked))
	}

	// Concurrent readers under tight byte cap stay race-free and complete.
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				got, _, n, listErr := e.ListPage(context.Background(), KindProject, "bounded", false, nil, time.Time{}, time.Time{}, 0, 50, nil)
				if listErr != nil || n != total || len(got) != total {
					t.Errorf("concurrent ListPage: n=%d len=%d err=%v", n, len(got), listErr)
				}
			}
		}()
	}
	wg.Wait()
}

func TestMetaCacheByteBoundAndChatFactsParity(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 6 {
		cid := fmt.Sprintf("chat-%d", i)
		c := &Chat{
			ID:           cid,
			Source:       "chat",
			SourceID:     cid,
			Kind:         "pr",
			Name:         fmt.Sprintf("PR %d", i),
			SourceURL:    fmt.Sprintf("https://example.com/org/repo/pull/%d", i+1),
			State:        "open",
			StateAt:      now,
			CompressedAt: now.Add(-time.Duration(i) * time.Minute),
			Pending:      i + 1,
			Messages:     100 + i,
			LastAt:       now,
			People:       []string{"alice", "bob", "carol"},
			OneLine:      strings.Repeat("n", 512),
			Tagging: Tagging{
				Tags: []string{"t1", "t2"},
				Provenance: map[string]kbwire.Provenance{
					"tags": {By: "pipeline", Evidence: []kbwire.Evidence{{Chat: cid, Day: "2026-12-23", Note: strings.Repeat("e", 256)}}},
				},
			},
		}
		if err := st.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}

	// Verify chatFacts matches Chat scalar fields.
	full, ok := st.Chat("chat-0")
	if !ok {
		t.Fatal("missing chat-0")
	}
	facts, ok := st.chatFacts("chat-0")
	if !ok {
		t.Fatal("missing chatFacts for chat-0")
	}
	if facts.id != full.ID || facts.kind != full.Kind || facts.sourceURL != full.SourceURL ||
		facts.state != full.State || !facts.stateAt.Equal(full.StateAt) ||
		!facts.compressedAt.Equal(full.CompressedAt) || facts.pending != full.Pending || facts.messages != full.Messages {
		t.Fatalf("chatFacts mismatch: got %+v vs full %+v", facts, full)
	}

	// Cap metaCache bytes so only a subset of the 6 large chats fit.
	const capBytes int64 = 4096
	st.SetMetaCacheBytes(capBytes)
	for i := range 6 {
		if _, ok := st.chatFacts(fmt.Sprintf("chat-%d", i)); !ok {
			t.Fatalf("chatFacts chat-%d failed", i)
		}
	}
	st.meta.mu.Lock()
	metaBytes := st.meta.bytes
	metaCount := len(st.meta.entries)
	st.meta.mu.Unlock()
	if metaBytes > capBytes {
		t.Fatalf("metaCache bytes %d exceeded cap %d", metaBytes, capBytes)
	}
	if metaCount >= 6 {
		t.Fatalf("expected metaCache byte cap to evict entries, still have %d", metaCount)
	}
}

func BenchmarkChatFactsVsFullChatClone(b *testing.B) {
	st, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	c := &Chat{
		ID:           "bench-chat",
		Source:       "chat",
		SourceID:     "bench",
		Kind:         "group",
		Name:         "Synthetic Benchmark Chat",
		People:       []string{"u1", "u2", "u3", "u4", "u5", "u6", "u7", "u8"},
		Projects:     []string{"p1", "p2", "p3", "p4"},
		SourceURL:    "https://example.com/org/repo/pull/42",
		State:        "open",
		StateAt:      now,
		CompressedAt: now,
		Pending:      3,
		Messages:     250,
		LastAt:       now,
		Tagging: Tagging{
			Tags:                []string{"alpha", "beta", "gamma"},
			SensitiveCategories: []string{"finance"},
			LockedFields:        []string{"tags"},
			Provenance: map[string]kbwire.Provenance{
				"tags": {By: "pipeline", Evidence: []kbwire.Evidence{{Chat: "bench-chat", Day: "2026-12-23", Note: "synthetic evidence"}}},
			},
			Excluded: map[string][]string{"projects": {"old-proj"}},
		},
		ReactionRefs: []ReactionRef{
			{At: now, Sender: "u1", Snippet: "synthetic", MessageID: "m1", Reactions: []string{"thumbsup"}},
		},
	}
	if err := st.PutChat(c); err != nil {
		b.Fatal(err)
	}
	// Warm metaCache.
	if _, ok := st.Chat("bench-chat"); !ok {
		b.Fatal("warm Chat failed")
	}

	b.Run("Store.Chat_full_clone", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := st.Chat("bench-chat"); !ok {
				b.Fatal("Chat failed")
			}
		}
	})
	b.Run("Store.chatFacts_zero_clone", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := st.chatFacts("bench-chat"); !ok {
				b.Fatal("chatFacts failed")
			}
		}
	})
}

func TestEntryIndexCatalogRefreshesWhenOmittedUnderTightCap(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	now := time.Now().UTC().Truncate(time.Second)

	// Create enough chats so the shared catalog snapshot exceeds maxBytes/2 while the project row itself still fits.
	const url = "https://example.com/org/repo/pull/77"
	for i := range 25 {
		cid := fmt.Sprintf("chat-%02d", i)
		c := &Chat{ID: cid, Source: "chat", SourceID: cid, Kind: "group", Name: cid}
		if i == 0 {
			c.Kind = "pr"
			c.SourceURL = url
			c.State = "open"
			c.StateAt = now
		}
		if err := s.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutProject(&Project{
		Slug:       "proj-cat",
		Name:       "Catalog Project",
		SourceURLs: []string{url},
	}); err != nil {
		t.Fatal(err)
	}

	// Set a cap large enough for the single project row (~1.5 KiB) but smaller than 2*catalog (~6 KiB).
	s.SetEntryIndexCacheBytes(2400)
	page1, _, _, err := e.ListPage(context.Background(), KindProject, "", false, nil, time.Time{}, time.Time{}, 0, 10, nil)
	if err != nil || len(page1) != 1 || len(page1[0].Sources) != 1 || page1[0].Sources[0].DeliveryState != "open" {
		t.Fatalf("initial ListPage: %+v (%v)", page1, err)
	}
	s.metaMu.Lock()
	catNil := s.projectList.catalog == nil
	rowRetained := s.projectList.rows["proj-cat"] != nil
	s.metaMu.Unlock()
	if !catNil || !rowRetained {
		t.Fatalf("expected catalog omitted and project row retained: catNil=%v rowRetained=%v", catNil, rowRetained)
	}

	// Update the unlinked PR chat to merged; ListPage must recompute the catalog-dependent project row.
	if err := s.PutChat(&Chat{
		ID:        "chat-00",
		Source:    "chat",
		SourceID:  "chat-00",
		Kind:      "pr",
		Name:      "chat-00",
		SourceURL: url,
		State:     "merged",
		StateAt:   now.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	page2, _, _, err := e.ListPage(context.Background(), KindProject, "", false, nil, time.Time{}, time.Time{}, 0, 10, nil)
	if err != nil || len(page2) != 1 || len(page2[0].Sources) != 1 || page2[0].Sources[0].DeliveryState != "merged" {
		t.Fatalf("after catalog update ListPage served stale state: %+v (%v)", page2, err)
	}
}

func TestStoreMutationVersionBumpsOnDirectWriters(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)

	v0 := st.MutationVersion()
	if err := st.PutMomentPost(&MomentPost{
		ID:     "post-old",
		Author: "author",
		Text:   "synthetic post",
		At:     now.Add(-48 * time.Hour),
	}, nil); err != nil {
		t.Fatal(err)
	}
	v1 := st.MutationVersion()
	if v1 <= v0 {
		t.Fatalf("PutMomentPost did not bump MutationVersion: before=%d after=%d", v0, v1)
	}

	if pruned := st.PruneMoments(now); pruned != 1 {
		t.Fatalf("PruneMoments removed %d, want 1", pruned)
	}
	v2 := st.MutationVersion()
	if v2 <= v1 {
		t.Fatalf("PruneMoments did not bump MutationVersion: before=%d after=%d", v1, v2)
	}

	// Rezone into a distinct timezone bumps MutationVersion.
	if _, err := st.Rezone(time.FixedZone("UTC+2", 2*3600)); err != nil {
		t.Fatal(err)
	}
	v3 := st.MutationVersion()
	if v3 <= v2 {
		t.Fatalf("Rezone did not bump MutationVersion: before=%d after=%d", v2, v3)
	}
}

func TestDiskUseWithYieldStopsOnCancelAndInvokesYield(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Create enough files to trigger diskUseCheckEvery at least twice.
	sub := filepath.Join(dir, "docs")
	for i := range diskUseCheckEvery*2 + 5 {
		if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f-%04d.txt", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var yieldCalls int
	files, index, err := st.DiskUseWithYield(context.Background(), func(context.Context) error {
		yieldCalls++
		return nil
	})
	if err != nil || files <= 0 || index != 0 || yieldCalls < 2 {
		t.Fatalf("DiskUseWithYield: files=%d index=%d yieldCalls=%d err=%v", files, index, yieldCalls, err)
	}

	// Canceling the context during a yield stops the walk promptly with context.Canceled.
	ctx, cancel := context.WithCancel(context.Background())
	var canceledYields int
	_, _, cancelErr := st.DiskUseWithYield(ctx, func(wctx context.Context) error {
		canceledYields++
		cancel()
		return wctx.Err()
	})
	if !errors.Is(cancelErr, context.Canceled) {
		t.Fatalf("canceled DiskUseWithYield err = %v, want context.Canceled", cancelErr)
	}
	if canceledYields != 1 {
		t.Fatalf("canceled DiskUseWithYield continued past first yield: calls=%d", canceledYields)
	}
}
