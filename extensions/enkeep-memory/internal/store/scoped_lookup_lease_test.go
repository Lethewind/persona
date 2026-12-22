package store

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestAcquireScopedEntryLookupCacheConcurrentAndIdempotentRelease(t *testing.T) {
	dir := t.TempDir()
	stFile, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const coldCount = 16
	asOf := "2026-12-14"
	stFile.Lock()
	for i := 0; i < coldCount; i++ {
		cid := fmt.Sprintf("cold-lease-%03d", i)
		stFile.S.Entries[cid] = &entry.Entry{
			ID:     cid,
			Text:   fmt.Sprintf("Archived lease test entry %03d", i),
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Origin: entry.Behavior,
			Status: entry.Dormant,
			First:  "2026-08-01",
			Last:   "2026-08-05",
			Count:  1,
		}
	}
	if err := stFile.Save(); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	if err := stFile.Retier(asOf); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	stFile.Unlock()
	if err := stFile.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if !reopened.S.HasColdStore() {
		t.Fatal("expected cold store after Retier")
	}

	var scans atomic.Int64
	reopened.S.ColdScanHook = func() { scans.Add(1) }

	const workers = 6
	caches := make([]*EntryLookupCache, workers)
	releases := make([]func(), workers)

	var acquiredWG sync.WaitGroup
	startLookup := make(chan struct{})
	var lookupWG sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		idx := i
		acquiredWG.Add(1)
		lookupWG.Add(1)
		go func() {
			defer lookupWG.Done()
			c, rel := AcquireScopedEntryLookupCache(reopened.S)
			caches[idx] = c
			releases[idx] = rel
			acquiredWG.Done()

			<-startLookup
			for j := 0; j < coldCount; j++ {
				id := fmt.Sprintf("cold-lease-%03d", j)
				if got := c.Lookup(id); got == nil || got.ID != id {
					errs <- fmt.Errorf("worker %d lookup(%q) = %v, want entry", idx, id, got)
					return
				}
			}
		}()
	}

	acquiredWG.Wait()
	if refs := ScopedEntryLookupLeaseRefs(reopened.S); refs != workers {
		close(startLookup)
		lookupWG.Wait()
		t.Fatalf("active ScopedEntryLookupLeaseRefs = %d, want %d", refs, workers)
	}
	for i := 1; i < workers; i++ {
		if caches[i] != caches[0] {
			close(startLookup)
			lookupWG.Wait()
			t.Fatalf("worker %d received distinct cache instance, want shared lease", i)
		}
	}

	close(startLookup)
	lookupWG.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	if got := scans.Load(); got != 0 {
		t.Fatalf("indexed concurrent ColdScanHook calls = %d, want 0", got)
	}

	// Repeated release calls by one borrower must be idempotent and must not
	// decrement other borrowers' refcounts prematurely.
	releases[0]()
	releases[0]()
	releases[0]()
	if refs := ScopedEntryLookupLeaseRefs(reopened.S); refs != workers-1 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after repeated release[0] = %d, want %d", refs, workers-1)
	}
	// Remaining borrowers must still be able to read from the active lease.
	if got := caches[1].Lookup("cold-lease-000"); got == nil || got.ID != "cold-lease-000" {
		t.Fatalf("active borrower lookup after sibling release = %v, want entry", got)
	}

	for i := 1; i < workers; i++ {
		releases[i]()
	}
	if refs := ScopedEntryLookupLeaseRefs(reopened.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after all releases = %d, want 0", refs)
	}
	if got := caches[0].Lookup("cold-lease-000"); got != nil {
		t.Fatalf("closed lease lookup returned %v, want nil", got)
	}
}
