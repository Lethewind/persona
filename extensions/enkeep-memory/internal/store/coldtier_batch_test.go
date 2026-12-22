package store

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestColdLookupBatch_NoPerMissFullScan(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	const asOf = "2026-12-15"

	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-01", asOf}

	// Seed 40 cold dormant entries (half with evidence, half without) and 5 hot stable entries.
	wantCold := make(map[string]*entry.Entry, 40)
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("synth-cold-item-%03d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic build rule %03d", i),
			First:  "2026-08-01",
			Last:   "2026-08-05",
			Count:  1,
		}
		if i%2 == 0 {
			e.Evidence = []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    fmt.Sprintf("chats/synth-cold-%03d", i),
				Day:    "2026-08-05",
				N:      i + 1,
				Who:    entry.WhoSelf,
				Role:   "user",
				Quote:  fmt.Sprintf("Synthetic quote %03d", i),
			}}
		}
		st.S.Entries[id] = e
		wantCold[id] = e
	}
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("synth-hot-item-%03d", i)
		st.S.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic hot rule %03d", i),
			First:  "2026-12-01",
			Last:   asOf,
			Count:  3,
		}
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	if !st2.S.HasColdStore() {
		t.Fatal("expected unloaded cold store after reopen")
	}

	var scans atomic.Int64
	var coldLookups atomic.Int64
	st2.S.ColdScanHook = func() { scans.Add(1) }
	st2.S.ColdLookupHook = func(string) { coldLookups.Add(1) }

	cache := NewEntryLookupCache(st2.S)
	if cache == nil {
		t.Fatal("NewEntryLookupCache returned nil")
	}

	// Hot-only hits must trigger zero cold scans and zero cold lookups.
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("synth-hot-item-%03d", i)
		if got := cache.Lookup(id); got == nil || got.ID != id {
			t.Fatalf("hot lookup %s = %+v, want non-nil", id, got)
		}
	}
	if scans.Load() != 0 || coldLookups.Load() != 0 {
		t.Fatalf("hot-only lookups triggered scans=%d coldLookups=%d, want 0/0", scans.Load(), coldLookups.Load())
	}

	// Perform 200 mixed cold hits, repeated cold hits, and missing IDs.
	for round := 0; round < 3; round++ {
		for i := 0; i < 40; i++ {
			id := fmt.Sprintf("synth-cold-item-%03d", i)
			got := cache.Lookup(id)
			if got == nil {
				t.Fatalf("round %d: missing cold entry %s", round, id)
			}
			want := wantCold[id]
			if got.ID != want.ID || got.Text != want.Text || got.Status != want.Status || !reflect.DeepEqual(got.Evidence, want.Evidence) {
				t.Fatalf("round %d: cold entry %s mismatch:\ngot:  %+v\nwant: %+v", round, id, got, want)
			}
		}
		for i := 0; i < 30; i++ {
			missID := fmt.Sprintf("synth-missing-id-%03d", i)
			if got := cache.Lookup(missID); got != nil {
				t.Fatalf("round %d: missing ID %s unexpectedly returned %+v", round, missID, got)
			}
		}
	}

	if gotScans := scans.Load(); gotScans != 0 {
		t.Fatalf("ColdScanHook calls with persisted entries_index = %d, want 0", gotScans)
	}
	// Each distinct cold/missing ID hits batch.Lookup at most once thanks to the pass cache.
	if gotLookups := coldLookups.Load(); gotLookups != 70 {
		t.Fatalf("ColdLookupHook calls = %d, want 70 (40 cold + 30 missing, cached on repeat)", gotLookups)
	}

	// Verify Close releases file handles and transient index state cleanly.
	cache.Close()
	if got := cache.Lookup("synth-cold-item-000"); got != nil {
		t.Fatalf("lookup after Close = %+v, want nil", got)
	}
	if scans.Load() != 0 {
		t.Fatalf("lookup after Close triggered extra scan: %d", scans.Load())
	}

	// Verify EntryLookupWithBatch with an explicitly closed batch stays safe.
	batch := st2.S.NewColdEntryBatchLookup()
	if batch == nil {
		t.Fatal("NewColdEntryBatchLookup returned nil")
	}
	fn := EntryLookupWithBatch(st2.S, batch)
	if got := fn("synth-cold-item-001"); got == nil || got.ID != "synth-cold-item-001" {
		t.Fatalf("EntryLookupWithBatch cold hit = %+v", got)
	}
	if got := fn("synth-absent-id"); got != nil {
		t.Fatalf("EntryLookupWithBatch missing ID = %+v, want nil", got)
	}
	if scans.Load() != 0 {
		t.Fatalf("second independent indexed batch expected scans=0, got %d", scans.Load())
	}
	batch.Close()
	if batch.idxFile != nil || batch.idxBlocks != nil || batch.entryFile != nil || batch.evFile != nil || batch.offsets != nil {
		t.Fatal("ColdEntryBatchLookup.Close did not release file handles and index state")
	}
	if got := batch.Lookup("synth-cold-item-002"); got != nil {
		t.Fatalf("batch.Lookup after Close = %+v, want nil", got)
	}

	// Legacy fallback (manifest without entries_index) must still perform at most 1 full scan per batch.
	stripColdEntriesIndexForTest(t, dir)
	stLegacy, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stLegacy.Close() })
	var legacyScans atomic.Int64
	stLegacy.S.ColdScanHook = func() { legacyScans.Add(1) }
	legacyCache := NewEntryLookupCache(stLegacy.S)
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("synth-cold-item-%03d", i)
		if got := legacyCache.Lookup(id); got == nil || got.ID != id {
			t.Fatalf("legacy lookup %s = %+v, want entry", id, got)
		}
	}
	if got := legacyScans.Load(); got != 1 {
		t.Fatalf("legacy ColdScanHook calls = %d, want 1", got)
	}
	legacyCache.Close()
}

func makeColdBatchFixture(t *testing.T, coldEntries []*entry.Entry, hotEntries []*entry.Entry) *Store {
	t.Helper()
	t.Setenv("ENKEEP_COLD_TIER", "on")
	const asOf = "2026-12-15"
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-01", asOf}
	for _, e := range coldEntries {
		st.S.Entries[e.ID] = e
	}
	for _, e := range hotEntries {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	if !st2.S.HasColdStore() {
		t.Fatal("expected unloaded cold store after reopen")
	}
	return st2
}

func TestColdLookupBatch_TruncatedShortReadNoStaleBuffer(t *testing.T) {
	makeTwoCold := func() []*entry.Entry {
		return []*entry.Entry{
			{
				ID: "synth-trunc-a", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
				Status: entry.Dormant, Origin: entry.Behavior,
				Text: "Synthetic record alpha", First: "2026-08-01", Last: "2026-08-05", Count: 1,
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-trunc-a", Day: "2026-08-05", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Quote alpha"}},
			},
			{
				ID: "synth-trunc-b", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
				Status: entry.Dormant, Origin: entry.Behavior,
				Text: "Synthetic record beta", First: "2026-08-01", Last: "2026-08-05", Count: 1,
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-trunc-b", Day: "2026-08-05", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "Quote beta"}},
			},
		}
	}

	t.Run("truncated_entries_segment_never_returns_stale_buf", func(t *testing.T) {
		st2 := makeColdBatchFixture(t, makeTwoCold(), nil)
		batch := st2.S.NewColdEntryBatchLookup()
		defer batch.Close()

		// Warm the index and identify first vs second record by file offset.
		if got := batch.Lookup("synth-trunc-a"); got == nil || got.ID != "synth-trunc-a" {
			t.Fatalf("initial warmup lookup failed: %+v", got)
		}
		firstID, secondID := "synth-trunc-a", "synth-trunc-b"
		batch.mu.Lock()
		firstLoc, _ := batch.lookupOffsetLocked(firstID)
		secondLoc, _ := batch.lookupOffsetLocked(secondID)
		batch.mu.Unlock()
		if firstLoc.entryOff > secondLoc.entryOff {
			firstID, secondID = secondID, firstID
			firstLoc, secondLoc = secondLoc, firstLoc
		}
		// Ensure batch.buf holds firstID's valid JSON bytes right before truncation.
		if got := batch.Lookup(firstID); got == nil || got.ID != firstID {
			t.Fatalf("lookup %s before truncation failed: %+v", firstID, got)
		}
		entPath := batch.cs.path(batch.cs.man.segment(coldKindEntries))
		secondOff := secondLoc.entryOff

		// Partial short read (n > 0 && n < entryLen, err == io.EOF).
		if err := os.Truncate(entPath, secondOff+5); err != nil {
			t.Fatal(err)
		}
		if got := batch.Lookup(secondID); got != nil {
			t.Fatalf("partial truncated lookup(%s) = %+v, want nil", secondID, got)
		}

		// Re-warm batch.buf with firstID, then truncate to exact boundary (n == 0, err == io.EOF).
		if got := batch.Lookup(firstID); got == nil || got.ID != firstID {
			t.Fatalf("lookup %s after partial truncate failed: %+v", firstID, got)
		}
		if err := os.Truncate(entPath, secondOff); err != nil {
			t.Fatal(err)
		}
		if got := batch.Lookup(secondID); got != nil {
			t.Fatalf("zero-byte EOF lookup(%s) returned stale entry %+v, want nil", secondID, got)
		}
	})

	t.Run("truncated_evidence_segment_never_attaches_stale_evidence", func(t *testing.T) {
		st2 := makeColdBatchFixture(t, makeTwoCold(), nil)
		batch := st2.S.NewColdEntryBatchLookup()
		defer batch.Close()

		if got := batch.Lookup("synth-trunc-a"); got == nil || got.ID != "synth-trunc-a" {
			t.Fatalf("initial warmup lookup failed: %+v", got)
		}
		firstID, secondID := "synth-trunc-a", "synth-trunc-b"
		batch.mu.Lock()
		firstLoc, _ := batch.lookupOffsetLocked(firstID)
		secondLoc, _ := batch.lookupOffsetLocked(secondID)
		batch.mu.Unlock()
		if firstLoc.evOff > secondLoc.evOff {
			firstID, secondID = secondID, firstID
			firstLoc, secondLoc = secondLoc, firstLoc
		}
		if got := batch.Lookup(firstID); got == nil || got.ID != firstID || len(got.Evidence) != 1 {
			t.Fatalf("lookup %s before evidence truncation failed: %+v", firstID, got)
		}
		evPath := batch.cs.path(batch.cs.man.segment(coldKindEvidence))
		if err := os.Truncate(evPath, secondLoc.evOff); err != nil {
			t.Fatal(err)
		}
		if got := batch.Lookup(secondID); got != nil {
			t.Fatalf("truncated evidence lookup(%s) = %+v, want nil", secondID, got)
		}
	})
}

func TestColdLookupBatch_DuplicateIDFirstWins(t *testing.T) {
	st2 := makeColdBatchFixture(t, []*entry.Entry{{
		ID: "synth-dup-cold", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Dormant, Origin: entry.Behavior,
		Text: "Synthetic first record", First: "2026-08-01", Last: "2026-08-05", Count: 1,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-dup-1", Day: "2026-08-05", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Synthetic first quote"}},
	}}, nil)

	cs, ok := st2.S.coldStore.(*segColdStore)
	if !ok {
		t.Fatal("expected *segColdStore")
	}
	// Append duplicate entry and evidence records with the same ID.
	dupEnt, err := json.Marshal(&entry.Entry{
		ID: "synth-dup-cold", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Dormant, Origin: entry.Behavior,
		Text: "Synthetic second record", First: "2026-08-01", Last: "2026-08-06", Count: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	ef, err := os.OpenFile(cs.path(cs.man.segment(coldKindEntries)), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ef.Write(append(dupEnt, '\n')); err != nil {
		_ = ef.Close()
		t.Fatal(err)
	}
	_ = ef.Close()

	dupEv, err := json.Marshal(coldEvidenceRec{
		ID:       "synth-dup-cold",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-dup-2", Day: "2026-08-06", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "Synthetic second quote"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	vf, err := os.OpenFile(cs.path(cs.man.segment(coldKindEvidence)), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vf.Write(append(dupEv, '\n')); err != nil {
		_ = vf.Close()
		t.Fatal(err)
	}
	_ = vf.Close()

	want := st2.S.ColdEntryByID("synth-dup-cold")
	batch := st2.S.NewColdEntryBatchLookup()
	defer batch.Close()
	got := batch.Lookup("synth-dup-cold")
	if got == nil || want == nil {
		t.Fatalf("dup lookup nil: got=%+v want=%+v", got, want)
	}
	if got.Text != "Synthetic first record" || len(got.Evidence) != 1 || got.Evidence[0].Quote != "Synthetic first quote" {
		t.Fatalf("expected first-wins record, got text=%q evidence=%+v", got.Text, got.Evidence)
	}
	if got.Text != want.Text || !reflect.DeepEqual(got.Evidence, want.Evidence) {
		t.Fatalf("batch lookup diverged from ColdEntryByID: got=%+v want=%+v", got, want)
	}
}

func TestEntryLookupCache_CloseBlocksHotAndConcurrentRace(t *testing.T) {
	cold := make([]*entry.Entry, 12)
	for i := range cold {
		cold[i] = &entry.Entry{
			ID: fmt.Sprintf("synth-race-cold-%02d", i), Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Dormant, Origin: entry.Behavior,
			Text: fmt.Sprintf("Synthetic race cold %02d", i), First: "2026-08-01", Last: "2026-08-05", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: fmt.Sprintf("chats/synth-race-%02d", i), Day: "2026-08-05", N: 1, Who: entry.WhoSelf, Role: "user"}},
		}
	}
	hot := []*entry.Entry{{
		ID: "synth-race-hot-00", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior,
		Text: "Synthetic race hot", First: "2026-12-01", Last: "2026-12-15", Count: 3,
	}}
	st2 := makeColdBatchFixture(t, cold, hot)

	// Close must block both hot and cold lookups uniformly.
	c := NewEntryLookupCache(st2.S)
	if got := c.Lookup("synth-race-hot-00"); got == nil || got.ID != "synth-race-hot-00" {
		t.Fatalf("pre-Close hot lookup = %+v, want non-nil", got)
	}
	if got := c.Lookup("synth-race-cold-00"); got == nil || got.ID != "synth-race-cold-00" {
		t.Fatalf("pre-Close cold lookup = %+v, want non-nil", got)
	}
	c.Close()
	if got := c.Lookup("synth-race-hot-00"); got != nil {
		t.Fatalf("post-Close hot lookup = %+v, want nil", got)
	}
	if got := c.Lookup("synth-race-cold-00"); got != nil {
		t.Fatalf("post-Close cold lookup = %+v, want nil", got)
	}

	// Concurrent Lookup + Close race test on EntryLookupCache.
	cRace := NewEntryLookupCache(st2.S)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				if i == 20 && gid == 0 {
					cRace.Close()
				}
				id := fmt.Sprintf("synth-race-cold-%02d", (gid+i)%len(cold))
				if got := cRace.Lookup(id); got != nil && got.ID != id {
					t.Errorf("concurrent cold lookup mismatch: got %q, want %q", got.ID, id)
					return
				}
				if got := cRace.Lookup("synth-race-hot-00"); got != nil && got.ID != "synth-race-hot-00" {
					t.Errorf("concurrent hot lookup mismatch: got %q", got.ID)
					return
				}
				if got := cRace.Lookup("synth-race-missing"); got != nil {
					t.Errorf("concurrent missing lookup returned %+v", got)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	cRace.Close()

	// Concurrent Lookup + Close race test on ColdEntryBatchLookup directly.
	bRace := st2.S.NewColdEntryBatchLookup()
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				if i == 20 && gid == 0 {
					bRace.Close()
				}
				id := fmt.Sprintf("synth-race-cold-%02d", (gid+i)%len(cold))
				if got := bRace.Lookup(id); got != nil && got.ID != id {
					t.Errorf("concurrent batch lookup mismatch: got %q, want %q", got.ID, id)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	bRace.Close()
}
