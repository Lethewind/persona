package kb

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestUpdateSearchIndexDedupsLargeDocsUpTo4096Keys(t *testing.T) {
	e, dir := tierTestEngine(t)

	// Build two realistic 2-16 KiB documents whose unique n-gram counts sit well above the old 256-key cap
	// while staying within the raised 4096-key limit.
	var sb4k, sb12k strings.Builder
	for i := range 90 {
		fmt.Fprintf(&sb4k, "section_%03d alpha_%03d beta_%03d token_%03d summary line.\n", i, i*3+1, i*5+2, i*7+3)
	}
	for i := range 220 {
		fmt.Fprintf(&sb12k, "record_%03d module_%03d handler_%03d payload_%03d detail entry.\n", i, i*11+1, i*13+2, i*17+3)
	}
	doc4k := sb4k.String()
	doc12k := sb12k.String()
	if len(doc4k) < 2<<10 || len(doc4k) > 16<<10 || len(doc12k) < 2<<10 || len(doc12k) > 16<<10 {
		t.Fatalf("unexpected test doc sizes: %d, %d", len(doc4k), len(doc12k))
	}
	keys4k := fileGrams(fold(doc4k))
	keys12k := fileGrams(fold(doc12k))
	if len(keys4k) <= 256 || len(keys4k) > indexedContentKeyMax {
		t.Fatalf("doc4k key count=%d, want (256, %d]", len(keys4k), indexedContentKeyMax)
	}
	if len(keys12k) <= 256 || len(keys12k) > indexedContentKeyMax {
		t.Fatalf("doc12k key count=%d, want (256, %d]", len(keys12k), indexedContentKeyMax)
	}

	rel4k := "docs/large-4k.md"
	rel12k := "docs/large-12k.md"
	writeOld(t, e, rel4k, doc4k, 2*time.Hour)
	writeOld(t, e, rel12k, doc12k, 2*time.Hour)

	first := updateIndex(t, e)
	if first.Read != 2 || first.Unchanged != 0 {
		t.Fatalf("initial build = %+v, want read=2 unchanged=0", first)
	}

	// First metadata-only rewrite warms the SHA-256 digest.
	writeOld(t, e, rel4k, doc4k, 90*time.Minute)
	writeOld(t, e, rel12k, doc12k, 90*time.Minute)
	warm := updateIndex(t, e)
	if warm.Read != 2 || warm.Unchanged != 0 {
		t.Fatalf("first metadata-only rewrite = %+v, want read=2 unchanged=0", warm)
	}

	// Second metadata-only rewrite hits Unchanged for both 2-16 KiB documents without re-tokenizing.
	writeOld(t, e, rel4k, doc4k, 60*time.Minute)
	writeOld(t, e, rel12k, doc12k, 60*time.Minute)
	dedup := updateIndex(t, e)
	if dedup.Unchanged != 2 || dedup.Read != 0 {
		t.Fatalf("second metadata-only rewrite = %+v, want unchanged=2 read=0", dedup)
	}

	// Verify both documents remain searchable after dedup log/segment updates.
	if got := e.SearchTieredText("module_056", false, 5, nil); !strings.Contains(got, "module_056") {
		t.Fatalf("expected module_056 in search output after dedup, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel4k))); err != nil {
		t.Fatal(err)
	}
}

func TestSearchIndexDedupFIFOCapAndByteBudget(t *testing.T) {
	assertInvariants := func(t *testing.T, ix *searchIndex) {
		t.Helper()
		if len(ix.contentOrder) != len(ix.content) {
			t.Fatalf("contentOrder len=%d != content len=%d", len(ix.contentOrder), len(ix.content))
		}
		if ix.contentBytes > indexedContentMaxBytes {
			t.Fatalf("contentBytes=%d exceeds cap=%d", ix.contentBytes, indexedContentMaxBytes)
		}
		seen := make(map[string]struct{}, len(ix.contentOrder))
		var sumBytes int64
		for _, name := range ix.contentOrder {
			if _, dup := seen[name]; dup {
				t.Fatalf("duplicate entry %q in contentOrder", name)
			}
			seen[name] = struct{}{}
			c, ok := ix.content[name]
			if !ok {
				t.Fatalf("contentOrder entry %q missing from content map", name)
			}
			sumBytes += int64(len(c.keys)) * 8
		}
		if sumBytes != ix.contentBytes {
			t.Fatalf("contentBytes=%d != actual sum=%d", ix.contentBytes, sumBytes)
		}
	}

	t.Run("entry_cap_fifo_and_overwrite_delta", func(t *testing.T) {
		var ix searchIndex
		keys10 := make([]uint64, 10)
		keys25 := make([]uint64, 25)
		digest := sha256.Sum256([]byte("sample"))

		total := indexedContentMax + 120
		for i := range total {
			name := fmt.Sprintf("f-%05d.md", i)
			ix.rememberContent(name, digest, true, keys10)
		}
		assertInvariants(t, &ix)
		if len(ix.content) != indexedContentMax {
			t.Fatalf("len(content)=%d, want %d", len(ix.content), indexedContentMax)
		}
		for i := range 120 {
			if _, ok := ix.cachedContent(fmt.Sprintf("f-%05d.md", i)); ok {
				t.Fatalf("oldest entry f-%05d.md should have been evicted by FIFO", i)
			}
		}
		if _, ok := ix.cachedContent(fmt.Sprintf("f-%05d.md", 120)); !ok {
			t.Fatal("expected f-00120.md to remain cached")
		}

		// Overwrite existing entry with larger key slice, then smaller, then oversize (>4096 keys -> nil).
		target := fmt.Sprintf("f-%05d.md", 120)
		ix.rememberContent(target, digest, true, keys25)
		assertInvariants(t, &ix)
		ix.rememberContent(target, digest, true, keys10[:3])
		assertInvariants(t, &ix)
		ix.rememberContent(target, digest, true, make([]uint64, indexedContentKeyMax+1))
		assertInvariants(t, &ix)
		if c, ok := ix.cachedContent(target); !ok || c.keys != nil {
			t.Fatalf("expected nil retained keys for oversize overwrite, got ok=%v keys=%v", ok, c.keys)
		}
	})

	t.Run("byte_cap_fifo_eviction", func(t *testing.T) {
		var ix searchIndex
		bigKeys := make([]uint64, 4000) // 32,000 bytes per entry -> ~262 entries fit in 8 MiB
		digest := sha256.Sum256([]byte("big"))

		const inserts = 300
		for i := range inserts {
			ix.rememberContent(fmt.Sprintf("big-%04d.md", i), digest, true, bigKeys)
			assertInvariants(t, &ix)
		}
		if len(ix.content) >= inserts {
			t.Fatalf("expected byte cap eviction below %d entries, got %d", inserts, len(ix.content))
		}
		if _, ok := ix.cachedContent("big-0000.md"); ok {
			t.Fatal("expected big-0000.md to be evicted under 8 MiB byte cap")
		}
		if _, ok := ix.cachedContent("big-0299.md"); !ok {
			t.Fatal("expected newest entry big-0299.md to remain cached")
		}

		// Overwriting the current oldest entry with more keys must evict neighbors rather than self-evicting
		// or overflowing the 8 MiB budget.
		oldest := ix.contentOrder[0]
		ix.rememberContent(oldest, digest, true, make([]uint64, indexedContentKeyMax))
		assertInvariants(t, &ix)
		if _, ok := ix.cachedContent(oldest); !ok {
			t.Fatalf("overwritten entry %q should remain cached", oldest)
		}
	})
}

type cancelOnHookYieldContext struct {
	context.Context
	cancel context.CancelFunc
	ready  *atomic.Bool
}

func (c *cancelOnHookYieldContext) Done() <-chan struct{} {
	if c.ready.Load() {
		c.cancel()
	}
	return c.Context.Done()
}

func TestUpdateSearchIndexCancelPreservesCommittedDropsUncommitted(t *testing.T) {
	e, _ := tierTestEngine(t)
	committedRel := "docs/committed.md"
	committedBody := "committed stable document body for search index dedup test"
	writeOld(t, e, committedRel, committedBody, 2*time.Hour)

	// Build and then warm digest for committed.md.
	updateIndex(t, e)
	writeOld(t, e, committedRel, committedBody, 90*time.Minute)
	warm := updateIndex(t, e)
	if warm.Read != 1 {
		t.Fatalf("warm update = %+v, want read=1", warm)
	}
	if _, ok := e.Store.search.cachedContent(committedRel); !ok {
		t.Fatal("expected committed.md to be cached in ix.content")
	}

	// Add two new files and use readChunk=1 so chunk 0 reads uncommitted-a into batch/pending,
	// and chunk 1's u.yield(ctx) cancels before appendLog can publish.
	uncommittedA := "docs/uncommitted-a.md"
	uncommittedB := "docs/uncommitted-b.md"
	writeOld(t, e, uncommittedA, "alpha uncommitted file content", 2*time.Hour)
	writeOld(t, e, uncommittedB, "beta uncommitted file content", 2*time.Hour)

	indexSizesFor(t, func() {
		indexSizes.readChunk = 1
	})

	var readyToCancel atomic.Bool
	var seenRead atomic.Bool
	e.Store.search.hook = func(at, name string) {
		if at == hookRead && (name == uncommittedA || name == uncommittedB) {
			seenRead.Store(true)
			readyToCancel.Store(true)
		}
	}
	defer func() { e.Store.search.hook = nil }()

	baseCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &cancelOnHookYieldContext{Context: baseCtx, cancel: cancel, ready: &readyToCancel}

	_, err := e.UpdateSearchIndex(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if !seenRead.Load() {
		t.Fatal("test did not reach hookRead for uncommitted file before cancellation")
	}

	// Committed entry must stay warm; uncommitted entry must not be cached.
	if _, ok := e.Store.search.cachedContent(committedRel); !ok {
		t.Fatal("committed.md was wiped from ix.content on transient cancellation")
	}
	if _, ok := e.Store.search.cachedContent(uncommittedA); ok {
		t.Fatal("uncommitted-a.md should not be retained in ix.content before publication")
	}
	if _, ok := e.Store.search.cachedContent(uncommittedB); ok {
		t.Fatal("uncommitted-b.md should not be retained in ix.content before publication")
	}

	// Rewrite committed.md metadata-only and finish indexing uncommitted files.
	e.Store.search.hook = nil
	writeOld(t, e, committedRel, committedBody, 45*time.Minute)
	next := updateIndex(t, e)
	if next.Unchanged != 1 || next.Read != 2 {
		t.Fatalf("recovery update = %+v, want unchanged=1 read=2", next)
	}
	if _, ok := e.Store.search.cachedContent(uncommittedA); !ok {
		t.Fatal("expected uncommitted-a.md to be cached after successful publication")
	}
}

func TestDiscardSearchIndexWakesQueuedReadersAndPurgesCaches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, dir := tierTestEngine(t)
		const query = "obsidian lantern"
		if err := e.Store.PutItem(&Item{Kind: KindDoc, ID: "lamp", Title: query, Source: "vault"}); err != nil {
			t.Fatal(err)
		}
		if err := ageFiles(dir, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := e.UpdateSearchIndex(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := e.SearchKindText(query, KindDoc, true, 5, nil); !strings.Contains(got, query) {
			t.Fatalf("expected pre-discard hit, got %q", got)
		}

		// Force a rebuild of the hybrid view so a leader blocks in the gate while readers queue.
		e.Store.search.hybrid.mu.Lock()
		clear(e.Store.search.hybrid.slots[:])
		e.Store.search.hybrid.mu.Unlock()

		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		const n = 5
		entered := make(chan struct{}, n+2)
		leader := make(chan bool, 1)
		queued := make(chan bool, n)
		read := func(out chan<- bool) {
			other := &Engine{Store: e.Store}
			hold := sync.OnceFunc(func() { entered <- struct{}{}; <-release })
			gate := func(line string) bool {
				if strings.Contains(line, query) {
					hold()
				}
				return false
			}
			c := &searchCoverage{maxCount: 500, ids: []string{}}
			r := other.searchTieredCovered(context.Background(), c, query, KindDoc, true, 1, nil, gate)
			out <- len(r.Hits) > 0 || c.total != 0 || len(c.ids) > 0 || r.AliasExpanded
		}

		go read(leader)
		synctest.Wait()
		if len(entered) != 1 || len(leader) != 0 {
			t.Fatal("builder did not block")
		}
		for range n {
			go read(queued)
		}
		synctest.Wait()
		if len(entered) != 1 || len(queued) != 0 {
			t.Fatal("readers did not queue")
		}

		// Delete the artifact on disk and discard the search index.
		if err := os.Remove(filepath.Join(dir, KindDoc, "lamp.json")); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.DiscardSearchIndex(); err != nil {
			t.Fatal(err)
		}

		synctest.Wait()
		if len(queued) != n {
			t.Fatalf("DiscardSearchIndex woke %d queued readers, want %d", len(queued), n)
		}
		for range n {
			if <-queued {
				t.Fatal("queued reader returned stale cached data after DiscardSearchIndex")
			}
		}

		unblock()
		synctest.Wait()
		if len(leader) != 1 || <-leader {
			t.Fatal("in-flight builder returned stale data after DiscardSearchIndex")
		}

		ix := &e.Store.search
		if ix.directory.Load() != nil {
			t.Fatal("expected ix.directory to be cleared")
		}
		if ix.content != nil || ix.contentOrder != nil || ix.contentBytes != 0 {
			t.Fatalf("expected content cache cleared, got len=%d order=%d bytes=%d", len(ix.content), len(ix.contentOrder), ix.contentBytes)
		}
		if ix.hybrid.slots != [4]*v2Snapshot{} || len(ix.hybrid.sources) != 0 || ix.hybrid.bytes != 0 {
			t.Fatal("expected hybrid cache slots and sources cleared")
		}
		if _, err := os.Stat(e.Store.searchDir()); !os.IsNotExist(err) {
			t.Fatalf("expected .search dir removed, stat err=%v", err)
		}
		if got := e.SearchKindText(query, KindDoc, true, 5, nil); got != "" {
			t.Fatalf("deleted content still served after DiscardSearchIndex: %q", got)
		}
	})
}

func TestLockMutexContextAdaptiveBackoffAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		mu.Lock()
		time.AfterFunc(120*time.Microsecond, mu.Unlock)
		start := time.Now()
		if !lockMutexContext(context.Background(), &mu) {
			t.Fatal("expected lockMutexContext to acquire unlocked mutex")
		}
		elapsed := time.Since(start)
		mu.Unlock()
		// Adaptive backoff starts at 50us -> 100us -> wakes at 150us (well under 10ms fixed poll).
		if elapsed >= time.Millisecond {
			t.Fatalf("lockMutexContext took %s, expected sub-millisecond adaptive wakeup", elapsed)
		}
	})

	t.Run("cancellation", func(t *testing.T) {
		var mu sync.Mutex
		mu.Lock()
		defer mu.Unlock()

		canceledCtx, cancelNow := context.WithCancel(context.Background())
		cancelNow()
		if lockMutexContext(canceledCtx, &mu) {
			t.Fatal("expected false for already-canceled context")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		defer cancel()
		start := time.Now()
		if lockMutexContext(ctx, &mu) {
			t.Fatal("expected false when mutex stays locked past deadline")
		}
		if took := time.Since(start); took > 500*time.Millisecond {
			t.Fatalf("cancellation waited too long: %s", took)
		}
	})
}

func TestUpdateSearchIndexBulkBatchCommitAndCancel(t *testing.T) {
	e, _ := tierTestEngine(t)
	files := []string{"docs/bulk-0.md", "docs/bulk-1.md", "docs/bulk-2.md", "docs/bulk-3.md"}
	for i, rel := range files {
		writeOld(t, e, rel, fmt.Sprintf("bulk document %d stable indexed text", i), 2*time.Hour)
	}

	indexSizesFor(t, func() {
		indexSizes.logFiles = 1
		indexSizes.batchFiles = 2
		indexSizes.readChunk = 1
	})

	var readCount atomic.Int32
	var readyToCancel atomic.Bool
	e.Store.search.hook = func(at, name string) {
		if at == hookRead {
			if readCount.Add(1) == 3 {
				readyToCancel.Store(true)
			}
		}
	}
	defer func() { e.Store.search.hook = nil }()

	baseCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &cancelOnHookYieldContext{Context: baseCtx, cancel: cancel, ready: &readyToCancel}

	_, err := e.UpdateSearchIndex(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if readCount.Load() != 3 {
		t.Fatalf("readCount=%d, want 3 (batch 1 + 1 uncommitted file)", readCount.Load())
	}

	// Batch 1 (published segment) must be cached in ix.content; batch 2 (uncommitted) must not.
	if _, ok := e.Store.search.cachedContent(files[0]); !ok {
		t.Fatalf("expected published %s in ix.content", files[0])
	}
	if _, ok := e.Store.search.cachedContent(files[1]); !ok {
		t.Fatalf("expected published %s in ix.content", files[1])
	}
	if _, ok := e.Store.search.cachedContent(files[2]); ok {
		t.Fatalf("uncommitted %s must not be in ix.content", files[2])
	}
	if _, ok := e.Store.search.cachedContent(files[3]); ok {
		t.Fatalf("unread %s must not be in ix.content", files[3])
	}
}

func TestDiscardSearchIndexConcurrentReadersAndWriter(t *testing.T) {
	e, dir := tierTestEngine(t)
	for i := range 6 {
		rel := fmt.Sprintf("projects/p%d/summary.md", i)
		tierWrite(t, dir, rel, fmt.Sprintf("cobalt beacon project %d", i))
	}
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	updateIndex(t, e)

	var stop atomic.Bool
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for !stop.Load() {
				_ = e.SearchTieredText("cobalt beacon", true, 5, nil)
			}
		})
	}
	for i := range 4 {
		tierWrite(t, dir, fmt.Sprintf("projects/p%d/summary.md", i), fmt.Sprintf("cobalt beacon updated %d", i))
		_ = ageFiles(dir, time.Hour)
		if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("UpdateSearchIndex: %v", err)
		}
		if err := e.Store.DiscardSearchIndex(); err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("DiscardSearchIndex: %v", err)
		}
	}
	stop.Store(true)
	wg.Wait()
}
