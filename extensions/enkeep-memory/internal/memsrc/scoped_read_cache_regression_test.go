package memsrc

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestWithScopedReadCachesWrapsUncachedLookup verifies that passing a non-nil
// uncached Lookup (such as bare store.EntryLookup) does not bypass creation of
// the pass-scoped EntryLookupCache, keeping multi-entry cold lookups bounded to
// a single cold segment index scan.
func TestWithScopedReadCachesWrapsUncachedLookup(t *testing.T) {
	dir := t.TempDir()
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := "2026-12-14"
	stFile.Lock()
	for i := 0; i < 24; i++ {
		cid := fmt.Sprintf("cold-entry-%03d", i)
		ce := &entry.Entry{
			ID:     cid,
			Text:   fmt.Sprintf("Archived checkpoint record %03d", i),
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Origin: entry.Behavior,
			Status: entry.Dormant,
			First:  "2026-08-01",
			Last:   "2026-08-05",
			Count:  1,
		}
		stFile.S.Entries[cid] = ce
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

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if !reopened.S.HasColdStore() {
		t.Fatal("expected cold store after Retier")
	}

	var scans atomic.Int64
	var lookups atomic.Int64
	reopened.S.ColdScanHook = func() { scans.Add(1) }
	reopened.S.ColdLookupHook = func(string) { lookups.Add(1) }

	// Case 1: caller provides bare uncached store.EntryLookup (LookupUncached=true).
	uncachedSrc := &exitline.ClaimsSource{
		Mode:           exitline.ClaimsReadOn,
		Lookup:         store.EntryLookup(reopened.S),
		LookupUncached: true,
	}
	eff, cleanup := withScopedReadCachesForSize(reopened.S, uncachedSrc, 64)
	if eff.LookupUncached {
		cleanup()
		t.Fatal("expected withScopedReadCachesForSize to attach cached lookup when LookupUncached is true")
	}
	if eff.ReadCache == nil {
		cleanup()
		t.Fatal("expected withScopedReadCachesForSize to attach ReadCache")
	}
	for round := 0; round < 2; round++ {
		for i := 0; i < 24; i++ {
			id := fmt.Sprintf("cold-entry-%03d", i)
			if got := eff.Lookup(id); got == nil || got.ID != id {
				cleanup()
				t.Fatalf("round %d lookup(%q) = %v, want entry", round, id, got)
			}
		}
	}
	if gotScans := scans.Load(); gotScans != 0 {
		cleanup()
		t.Fatalf("ColdScanHook calls = %d, want 0 (sparse entries_index active)", gotScans)
	}
	if gotLookups := lookups.Load(); gotLookups != 24 {
		cleanup()
		t.Fatalf("ColdLookupHook calls across 2 rounds = %d, want 24 (cached on repeat)", gotLookups)
	}
	cleanup()
	// Verify caller's source was not mutated.
	if !uncachedSrc.LookupUncached || uncachedSrc.ReadCache != nil {
		t.Fatal("caller ClaimsSource was mutated by withScopedReadCachesForSize")
	}

	// Case 2: caller already attached ReadCache but still has uncached Lookup.
	scans.Store(0)
	rc := exitline.NewClaimsReadCache(0)
	defer rc.Clear()
	partialSrc := &exitline.ClaimsSource{
		Mode:           exitline.ClaimsReadOn,
		Lookup:         store.EntryLookup(reopened.S),
		LookupUncached: true,
		ReadCache:      rc,
	}
	eff2, cleanup2 := withScopedReadCachesForSize(reopened.S, partialSrc, 64)
	defer cleanup2()
	if eff2.LookupUncached {
		t.Fatal("expected withScopedReadCachesForSize to attach EntryLookupCache even when ReadCache is already set")
	}
	for i := 0; i < 24; i++ {
		id := fmt.Sprintf("cold-entry-%03d", i)
		if got := eff2.Lookup(id); got == nil || got.ID != id {
			t.Fatalf("case 2 lookup(%q) = %v, want entry", id, got)
		}
	}
	if gotScans := scans.Load(); gotScans != 0 {
		t.Fatalf("case 2 ColdScanHook calls = %d, want 0 (sparse entries_index active)", gotScans)
	}

	// Case 3: caller provides an explicit custom Lookup (LookupUncached=false);
	// withScopedReadCachesForSize must preserve it and never overwrite it.
	scans.Store(0)
	var customCalls atomic.Int64
	customSrc := &exitline.ClaimsSource{
		Mode: exitline.ClaimsReadOn,
		Lookup: func(id string) *entry.Entry {
			customCalls.Add(1)
			return &entry.Entry{ID: id}
		},
	}
	eff3, cleanup3 := withScopedReadCachesForSize(reopened.S, customSrc, 64)
	defer cleanup3()
	if got := eff3.Lookup("cold-entry-000"); got == nil || got.ID != "cold-entry-000" {
		t.Fatalf("case 3 custom lookup returned %v, want entry", got)
	}
	if customCalls.Load() != 1 {
		t.Fatalf("case 3 custom Lookup calls = %d, want 1", customCalls.Load())
	}
	if gotScans := scans.Load(); gotScans != 0 {
		t.Fatalf("case 3 ColdScanHook calls = %d, want 0 (custom lookup must not be replaced)", gotScans)
	}
}
