package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func buildLazyTestSplitStore(t *testing.T, entries []*entry.Entry) string {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st.Lock()
	for _, e := range entries {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save: %v", err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return dir
}

func TestApplyLiveDeltaOverlayConcurrentWithTransientCacheRace(t *testing.T) {
	baseEntry := &entry.Entry{
		ID:         "ent-overlay-race-1",
		Facet:      entry.Interaction,
		Grain:      entry.Action,
		Type:       "rule",
		Status:     entry.Stable,
		Origin:     entry.Behavior,
		Text:       "Always check overlay slice isolation under concurrency",
		First:      "2026-11-10",
		Last:       "2026-12-01",
		Count:      3,
		ActiveDays: []string{"2026-11-10", "2026-11-20", "2026-12-01"},
		Kinds:      []string{entry.SrcChat},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/base-1", Day: "2026-11-10", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, Quote: "Quote one."},
			{Source: entry.SrcChat, Ref: "chats/base-2", Day: "2026-11-20", N: 2, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, Quote: "Quote two."},
			{Source: entry.SrcChat, Ref: "chats/base-3", Day: "2026-12-01", N: 3, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Quote three."},
		},
	}
	untouchedEntry := &entry.Entry{
		ID:         "ent-overlay-race-2",
		Facet:      entry.Workflow,
		Grain:      entry.Action,
		Type:       "rule",
		Status:     entry.Stable,
		Origin:     entry.Behavior,
		Text:       "Untouched entry keeps lazy transient caching active on overlay snapshots",
		First:      "2026-11-12",
		Last:       "2026-12-02",
		Count:      3,
		ActiveDays: []string{"2026-11-12", "2026-11-22", "2026-12-02"},
		Kinds:      []string{entry.SrcChat},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/other-1", Day: "2026-11-12", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Other quote one."},
			{Source: entry.SrcChat, Ref: "chats/other-2", Day: "2026-11-22", N: 2, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Other quote two."},
			{Source: entry.SrcChat, Ref: "chats/other-3", Day: "2026-12-02", N: 3, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Other quote three."},
		},
	}
	dir := buildLazyTestSplitStore(t, []*entry.Entry{baseEntry, untouchedEntry})

	lazyStore, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions lazy: %v", err)
	}
	defer lazyStore.Close()
	base := lazyStore.ReadProjection(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if !base.IsEvidenceLazy(base.Entries[baseEntry.ID]) || !base.IsEvidenceLazy(base.Entries[untouchedEntry.ID]) {
		t.Fatalf("expected both entries to be lazy in base snapshot")
	}

	// Keep transient evidence cache actively populated with baseEntry.ID across concurrent overlays.
	release := base.AcquireEvidenceTransient()
	defer release()
	base.PrefetchEvidenceTransient([]string{baseEntry.ID})
	gotCached := base.EntryEvidence(base.Entries[baseEntry.ID])
	if len(gotCached) != 3 {
		t.Fatalf("prefetched evidence len = %d, want 3", len(gotCached))
	}
	if cap(gotCached) != len(gotCached) {
		t.Fatalf("cached evidence slice must be capacity-capped: len=%d cap=%d", len(gotCached), cap(gotCached))
	}

	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers*2)
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for iter := 0; iter < 5; iter++ {
				cand := baseEntry.Clone()
				cand.Evidence = []entry.Evidence{
					{
						Source:    entry.SrcChat,
						Ref:       fmt.Sprintf("chats/delta-%d-%d", idx, iter),
						Day:       "2026-12-10",
						N:         10 + idx*10 + iter,
						Who:       entry.WhoSelf,
						Role:      "user",
						Authority: entry.AuthDirectSelfStatement,
						Quote:     fmt.Sprintf("Delta quote %d-%d", idx, iter),
					},
				}
				snap := &LiveDeltaSnapshot{
					Gen: uint64(idx*100 + iter + 1),
					Events: []LiveDeltaEvent{
						{
							EventID: fmt.Sprintf("ev-%d-%d", idx, iter),
							Kind:    LiveDeltaFastObserve,
							Day:     "2026-12-10",
							At:      "2026-12-10T10:00:00Z",
							Entry:   cand,
						},
					},
				}
				out, _, _ := ApplyLiveDeltaOverlay(base, snap)
				if out.transient == nil || out.transient == base.transient {
					errCh <- fmt.Errorf("worker %d: overlay must allocate an isolated serveTransientCache", idx)
					return
				}
				merged := out.Entries[baseEntry.ID]
				if merged == nil || len(merged.Evidence) != 4 {
					errCh <- fmt.Errorf("worker %d: merged evidence len = %d, want 4", idx, len(merged.Evidence))
					return
				}
				// Verify the overlay's own transient cache works concurrently for untouched lazy entries
				// without sharing state with base.
				relOut := out.AcquireEvidenceTransient()
				out.PrefetchEvidenceTransient([]string{untouchedEntry.ID})
				otherRows := out.EntryEvidence(out.Entries[untouchedEntry.ID])
				relOut()
				if len(otherRows) != 3 || otherRows[0].Ref != "chats/other-1" {
					errCh <- fmt.Errorf("worker %d: overlay untouched entry rows = %+v, want 3", idx, otherRows)
					return
				}
				// Concurrent reader on base must still see the exact 3 unmodified rows.
				baseRows := base.EntryEvidence(base.Entries[baseEntry.ID])
				if len(baseRows) != 3 || baseRows[2].Ref != "chats/base-3" {
					errCh <- fmt.Errorf("worker %d: base evidence corrupted: %+v", idx, baseRows)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	// Also stress a single shared overlay snapshot across concurrent readers using its transient cache.
	sharedCand := baseEntry.Clone()
	sharedCand.Evidence = []entry.Evidence{
		{
			Source:    entry.SrcChat,
			Ref:       "chats/delta-shared",
			Day:       "2026-12-10",
			N:         99,
			Who:       entry.WhoSelf,
			Role:      "user",
			Authority: entry.AuthDirectSelfStatement,
			Quote:     "Shared overlay delta quote.",
		},
	}
	sharedOverlay, _, _ := ApplyLiveDeltaOverlay(base, &LiveDeltaSnapshot{
		Gen: 999,
		Events: []LiveDeltaEvent{
			{
				EventID: "ev-shared",
				Kind:    LiveDeltaFastObserve,
				Day:     "2026-12-10",
				At:      "2026-12-10T11:00:00Z",
				Entry:   sharedCand,
			},
		},
	})
	if sharedOverlay.transient == nil || sharedOverlay.transient == base.transient {
		t.Fatal("shared overlay must own an isolated serveTransientCache")
	}
	relShared := sharedOverlay.AcquireEvidenceTransient()
	readsBefore := sharedOverlay.evSidecar.ReadCount()
	sharedOverlay.PrefetchEvidenceTransient([]string{untouchedEntry.ID})
	readsAfterPrefetch := sharedOverlay.evSidecar.ReadCount()
	if readsAfterPrefetch <= readsBefore {
		relShared()
		t.Fatalf("expected prefetch on shared overlay to populate transient cache (reads %d -> %d)", readsBefore, readsAfterPrefetch)
	}
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for iter := 0; iter < 10; iter++ {
				rel := sharedOverlay.AcquireEvidenceTransient()
				sharedOverlay.PrefetchEvidenceTransient([]string{untouchedEntry.ID})
				rows := sharedOverlay.EntryEvidence(sharedOverlay.Entries[untouchedEntry.ID])
				merged := sharedOverlay.EntryEvidence(sharedOverlay.Entries[baseEntry.ID])
				rel()
				if len(rows) != 3 || rows[2].Ref != "chats/other-3" {
					errCh <- fmt.Errorf("shared worker %d: untouched rows = %+v", idx, rows)
					return
				}
				if len(merged) != 4 || merged[3].Ref != "chats/delta-shared" {
					errCh <- fmt.Errorf("shared worker %d: merged rows = %+v", idx, merged)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	readsAfterCached := sharedOverlay.evSidecar.ReadCount()
	relShared()
	if readsAfterCached != readsAfterPrefetch {
		t.Fatalf("expected shared overlay transient cache to serve concurrent reads with 0 extra disk lookups (got %d -> %d)",
			readsAfterPrefetch, readsAfterCached)
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestEvidenceSidecarCorruptionReturnsError(t *testing.T) {
	e1 := &entry.Entry{
		ID:     "ent-corrupt-1",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "rule",
		Status: entry.Stable,
		Text:   "Keep sidecar reads fail-loud on corrupted records",
		First:  "2026-11-10",
		Last:   "2026-12-01",
		Count:  2,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/c-1", Day: "2026-11-10", N: 1, Who: entry.WhoSelf, Quote: "First quote."},
			{Source: entry.SrcChat, Ref: "chats/c-2", Day: "2026-12-01", N: 2, Who: entry.WhoSelf, Quote: "Second quote."},
		},
	}
	e2 := &entry.Entry{
		ID:     "ent-corrupt-2",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "rule",
		Status: entry.Stable,
		Text:   "Second entry sharing sorted sidecar block",
		First:  "2026-11-11",
		Last:   "2026-12-02",
		Count:  2,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/c-3", Day: "2026-11-11", N: 3, Who: entry.WhoSelf, Quote: "Third quote."},
			{Source: entry.SrcChat, Ref: "chats/c-4", Day: "2026-12-02", N: 4, Who: entry.WhoSelf, Quote: "Fourth quote."},
		},
	}
	dir := buildLazyTestSplitStore(t, []*entry.Entry{e1, e2})

	lazyStore, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true})
	if err != nil {
		t.Fatalf("OpenWithOptions lazy: %v", err)
	}
	defer lazyStore.Close()
	st := lazyStore.S
	if st.evSidecar == nil {
		t.Fatal("expected evSidecar to be initialized")
	}

	// Corrupt the sidecar JSON payload in place (same byte length so committed size matches).
	evPath := evidenceGenPath(st.evSidecar.dataDir, st.evSidecar.gen)
	raw, err := os.ReadFile(evPath)
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	corrupt := append([]byte(nil), raw...)
	if len(corrupt) < 20 {
		t.Fatalf("unexpected tiny sidecar (%d bytes)", len(corrupt))
	}
	for i := 5; i < 15; i++ {
		corrupt[i] = '{'
	}
	if err := os.WriteFile(evPath, corrupt, 0o600); err != nil {
		t.Fatalf("write corrupt sidecar: %v", err)
	}

	if _, _, err := st.evSidecar.lookup(e1.ID); err == nil {
		t.Fatal("lookup must return an error on corrupted sidecar JSON")
	}
	if _, err := st.evSidecar.lookupBatch([]string{e1.ID, e2.ID}); err == nil {
		t.Fatal("lookupBatch must return an error on corrupted sidecar JSON")
	}
	if err := st.evSidecar.streamLazy(nil, func(string, []entry.Evidence) {}); err == nil {
		t.Fatal("streamLazy must return an error on corrupted sidecar JSON")
	}
	if err := st.ForEachEntryEvidenceE(nil, func(*entry.Entry, []entry.Evidence) {}); err == nil {
		t.Fatal("ForEachEntryEvidenceE must return an error on corrupted sidecar JSON")
	}

	// Truncating the file mid-record (shorter than committed size) must also error explicitly.
	if err := os.WriteFile(evPath, raw[:len(raw)/2], 0o600); err != nil {
		t.Fatalf("write truncated sidecar: %v", err)
	}
	if _, _, err := st.evSidecar.lookup(e1.ID); err == nil {
		t.Fatal("lookup must return an error on truncated sidecar file")
	}
	if _, err := st.evSidecar.lookupBatch([]string{e1.ID, e2.ID}); err == nil {
		t.Fatal("lookupBatch must return an error on truncated sidecar line")
	}
	if err := st.evSidecar.streamLazy(nil, func(string, []entry.Evidence) {}); err == nil {
		t.Fatal("streamLazy must return an error on truncated sidecar line")
	}

	// Same byte length as committed size but missing trailing newline must also error on lookupRLocked.
	noNL := append([]byte(nil), raw...)
	if idx := bytes.IndexByte(noNL, '\n'); idx >= 0 {
		noNL = bytes.ReplaceAll(noNL, []byte{'\n'}, []byte{' '})
	}
	if err := os.WriteFile(evPath, noNL, 0o600); err != nil {
		t.Fatalf("write newline-stripped sidecar: %v", err)
	}
	if _, _, err := st.evSidecar.lookup(e1.ID); err == nil {
		t.Fatal("lookup must return an error when sorted record lacks trailing newline")
	}
}

func TestLazyEvidenceMinDayAndPtrIsolation(t *testing.T) {
	e := &entry.Entry{
		ID:     "ent-minday-ptr-1",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "rule",
		Status: entry.Stable,
		Text:   "Ignore malformed non-YYYY-MM-DD day strings in minDay",
		First:  "2026-11-10",
		Last:   "2026-12-05",
		Count:  3,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/m-0", Day: "2025", N: 1, Who: entry.WhoSelf, Quote: "Short malformed day."},
			{Source: entry.SrcChat, Ref: "chats/m-1", Day: "2026-11-10", N: 2, Who: entry.WhoSelf, Quote: "Valid earlier day."},
			{Source: entry.SrcChat, Ref: "chats/m-2", Day: "2026-12-05", N: 3, Who: entry.WhoSelf, Quote: "Valid later day."},
		},
	}
	dir := buildLazyTestSplitStore(t, []*entry.Entry{e})

	eagerStore, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: false})
	if err != nil {
		t.Fatalf("OpenWithOptions eager: %v", err)
	}
	defer eagerStore.Close()
	lazyStore, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true})
	if err != nil {
		t.Fatalf("OpenWithOptions lazy: %v", err)
	}
	defer lazyStore.Close()

	gotEager := eagerStore.S.EntryEvidenceMinDay(eagerStore.S.Entries[e.ID])
	gotLazy := lazyStore.S.EntryEvidenceMinDay(lazyStore.S.Entries[e.ID])
	if gotEager != "2026-11-10" || gotLazy != "2026-11-10" {
		t.Fatalf("EntryEvidenceMinDay mismatch: eager=%q lazy=%q want 2026-11-10", gotEager, gotLazy)
	}

	// Pointer binding check: a fresh *entry.Entry with the same ID must NOT match stale evLazy metadata.
	fresh := lazyStore.S.Entries[e.ID].Clone()
	if lazyStore.S.IsEvidenceLazy(fresh) {
		t.Fatal("cloned entry with distinct pointer must not match original state's evLazy metadata")
	}

	// State.Clone() must clone evLazy independently and rebind ptr to cloned Entries[id].
	cloned, err := lazyStore.S.Clone(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("State.Clone: %v", err)
	}
	if !cloned.IsEvidenceLazy(cloned.Entries[e.ID]) {
		t.Fatal("cloned state entry must remain lazy with rebound ptr")
	}
	if got := cloned.EntryEvidenceCount(cloned.Entries[e.ID]); got != 3 {
		t.Fatalf("cloned EntryEvidenceCount = %d, want 3", got)
	}
	delete(cloned.evLazy, e.ID)
	if !lazyStore.S.IsEvidenceLazy(lazyStore.S.Entries[e.ID]) {
		t.Fatal("mutating cloned.evLazy must not affect source state's evLazy")
	}
}

func buildV3SplitFixture(t *testing.T, entries []*entry.Entry) string {
	t.Helper()
	dir := buildLazyTestSplitStore(t, entries)
	rep, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{
		TargetVersion: SplitV3ReaderVersion,
	})
	if err != nil {
		t.Fatalf("RehydrateSplitWithOptions(v3): %v", err)
	}
	if !rep.Rehydrated || rep.MinReaderVersion != SplitV3ReaderVersion {
		t.Fatalf("unexpected v3 rehydrate report: %+v", rep)
	}
	return dir
}

func TestV3ToV5HotUpgradePreservesEvidenceSparseIndexInProcess(t *testing.T) {
	makeEntries := func() []*entry.Entry {
		return []*entry.Entry{
			{
				ID:                 "ent-upgrade-alpha",
				Facet:              entry.Interaction,
				Grain:              entry.Action,
				Type:               "rule",
				Status:             entry.Stable,
				Origin:             entry.Behavior,
				Text:               "Always verify storage upgrades without restarting serve",
				First:              "2026-11-01",
				Last:               "2026-12-05",
				Count:              3,
				ActiveDays:         []string{"2026-11-01", "2026-11-18", "2026-12-05"},
				ObservedUserWeeks:  []string{"2026-W44", "2026-W47", "2026-W49"},
				ObservedSceneTypes: []string{"assistant_chat"},
				Impact:             entry.Impact{Moment: "before_release", Action: "Run upgrade verification"},
				Evidence: []entry.Evidence{
					{Source: entry.SrcChat, Ref: "chats/upg-1", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, Quote: "First upgrade verification quote."},
					{Source: entry.SrcChat, Ref: "chats/upg-2", Day: "2026-11-18", N: 2, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, Quote: "Second upgrade verification quote."},
					{Source: entry.SrcAgent, Ref: "agent/upg-3", Day: "2026-12-05", N: 3, Who: "other", Role: "assistant", Quote: "Third weak trailing observation."},
				},
			},
			{
				ID:     "ent-upgrade-beta",
				Facet:  entry.Workflow,
				Grain:  entry.Action,
				Type:   "rule",
				Status: entry.Stable,
				Origin: entry.Behavior,
				Text:   "Keep sidecar index intact across cross-version save",
				First:  "2026-11-02",
				Last:   "2026-12-06",
				Count:  3,
				Evidence: []entry.Evidence{
					{Source: entry.SrcChat, Ref: "chats/upg-b1", Day: "2026-11-02", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Beta row one."},
					{Source: entry.SrcChat, Ref: "chats/upg-b2", Day: "2026-11-19", N: 2, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Beta row two."},
					{Source: entry.SrcChat, Ref: "chats/upg-b3", Day: "2026-12-06", N: 3, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Beta row three."},
				},
			},
			{
				ID:     "ent-upgrade-inline",
				Facet:  entry.Workflow,
				Grain:  entry.Action,
				Type:   "rule",
				Status: entry.Stable,
				Origin: entry.Behavior,
				Text:   "Single-evidence inline entry for cross-version save trigger",
				First:  "2026-12-01",
				Last:   "2026-12-01",
				Count:  1,
				Evidence: []entry.Evidence{
					{Source: entry.SrcChat, Ref: "chats/upg-inline", Day: "2026-12-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Single inline evidence."},
				},
			},
		}
	}

	t.Run("MigrateToSplit", func(t *testing.T) {
		dir := buildV3SplitFixture(t, makeEntries())
		st, err := OpenWithOptions(dir, OpenOptions{
			LazyEvidence:      true,
			LazyLedgers:       true,
			LazyMemberSummary: true,
			SlimServeEntries:  true,
		})
		if err != nil {
			t.Fatalf("OpenWithOptions v3: %v", err)
		}
		defer st.Close()
		if got := st.SplitReaderVersionOnDisk(); got != SplitV3ReaderVersion {
			t.Fatalf("initial split version = %d, want %d", got, SplitV3ReaderVersion)
		}

		// Exercise concurrent lazy reads against the pre-upgrade sidecar while cloneForUpgrade runs.
		preSnap := st.ReadProjection(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
		var stop atomic.Bool
		var rwg sync.WaitGroup
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			for !stop.Load() {
				_ = preSnap.EntryEvidence(preSnap.Entries["ent-upgrade-alpha"])
			}
		}()

		st.Lock()
		rep, err := st.MigrateToSplit(SplitMigrateOptions{})
		st.Unlock()
		stop.Store(true)
		rwg.Wait()
		if err != nil {
			t.Fatalf("MigrateToSplit(v3->v5): %v", err)
		}
		if !rep.Migrated || st.SplitReaderVersionOnDisk() != SplitReaderVersion {
			t.Fatalf("unexpected upgrade state: rep=%+v ver=%d", rep, st.SplitReaderVersionOnDisk())
		}

		// Same process, NO restart, NO reopen: sparse index must be preserved immediately.
		if st.S.evSidecar == nil || st.S.evSidecar.sortedBytes == 0 || len(st.S.evSidecar.sparse) == 0 {
			t.Fatalf("evSidecar sparse index lost after in-process v3->v5 upgrade: %+v", st.S.evSidecar)
		}
		for _, id := range []string{"ent-upgrade-alpha", "ent-upgrade-beta"} {
			e := st.S.Entries[id]
			if !st.S.IsEvidenceLazy(e) || len(st.S.EntryResidentEvidence(e)) != 1 {
				t.Fatalf("expected %s dehydrated after upgrade (lazy=%v resident=%d)", id, st.S.IsEvidenceLazy(e), len(st.S.EntryResidentEvidence(e)))
			}
			got := st.S.EntryEvidence(e)
			if len(got) != 3 {
				t.Fatalf("EntryEvidence(%s) len = %d, want 3 (truncated after hot upgrade)", id, len(got))
			}
		}

		rel := st.S.AcquireEvidenceTransient()
		st.S.PrefetchEvidenceTransient([]string{"ent-upgrade-alpha", "ent-upgrade-beta"})
		gotAlpha := st.S.EntryEvidence(st.S.Entries["ent-upgrade-alpha"])
		gotBeta := st.S.EntryEvidence(st.S.Entries["ent-upgrade-beta"])
		rel()
		if len(gotAlpha) != 3 || gotAlpha[0].Ref != "chats/upg-1" || len(gotBeta) != 3 || gotBeta[0].Ref != "chats/upg-b1" {
			t.Fatalf("PrefetchEvidenceTransient returned incomplete rows: alpha=%d beta=%d", len(gotAlpha), len(gotBeta))
		}

		// MutateEntry + Save on an externalized entry must succeed without tripping hydrateErr.
		st.Lock()
		mut := st.MutateEntry("ent-upgrade-alpha")
		if mut == nil || len(mut.Evidence) != 3 {
			st.Unlock()
			t.Fatalf("MutateEntry(ent-upgrade-alpha) did not hydrate 3 rows: got=%+v", mut)
		}
		mut.Text = "Updated after in-process v3 to v5 hot upgrade"
		if st.hydrateErr != nil {
			err := st.hydrateErr
			st.Unlock()
			t.Fatalf("unexpected hydrateErr after MutateEntry: %v", err)
		}
		err = st.Save()
		hErr := st.hydrateErr
		st.Unlock()
		if err != nil || hErr != nil {
			t.Fatalf("Save after hot-upgrade MutateEntry failed: saveErr=%v hydrateErr=%v", err, hErr)
		}
	})

	t.Run("CrossVersionSave", func(t *testing.T) {
		dir := buildV3SplitFixture(t, makeEntries())
		st, err := OpenWithOptions(dir, OpenOptions{
			LazyEvidence:      true,
			LazyLedgers:       true,
			LazyMemberSummary: true,
			SlimServeEntries:  true,
		})
		if err != nil {
			t.Fatalf("OpenWithOptions v3: %v", err)
		}
		defer st.Close()

		// Trigger cross-version Save without modifying any externalized evidence record
		// so cloneForUpgrade() is reused without evidence compaction.
		st.Lock()
		inl := st.MutateEntry("ent-upgrade-inline")
		inl.Text = "Updated inline entry triggers cross-version save"
		err = st.Save()
		st.Unlock()
		if err != nil {
			t.Fatalf("cross-version Save: %v", err)
		}
		if st.SplitReaderVersionOnDisk() != SplitReaderVersion {
			t.Fatalf("split version after cross-version Save = %d, want %d", st.SplitReaderVersionOnDisk(), SplitReaderVersion)
		}
		if st.S.evSidecar == nil || len(st.S.evSidecar.sparse) == 0 {
			t.Fatalf("evSidecar sparse index lost after cross-version Save: %+v", st.S.evSidecar)
		}
		if got := st.S.EntryEvidence(st.S.Entries["ent-upgrade-alpha"]); len(got) != 3 {
			t.Fatalf("EntryEvidence after cross-version Save len = %d, want 3", len(got))
		}
		st.Lock()
		mut := st.MutateEntry("ent-upgrade-alpha")
		if mut == nil || len(mut.Evidence) != 3 {
			st.Unlock()
			t.Fatalf("post-save MutateEntry(ent-upgrade-alpha) did not hydrate 3 rows: got=%+v", mut)
		}
		mut.Text = "Mutated externalized entry after cross-version save"
		err = st.Save()
		hErr := st.hydrateErr
		st.Unlock()
		if err != nil || hErr != nil {
			t.Fatalf("post-save MutateEntry+Save failed: err=%v hydrateErr=%v", err, hErr)
		}
		if got := st.S.EntryEvidence(st.S.Entries["ent-upgrade-alpha"]); len(got) != 3 {
			t.Fatalf("EntryEvidence after post-upgrade MutateEntry+Save len = %d, want 3", len(got))
		}
	})
}

func TestEvidenceSidecarEnsureLazyFallbackAndFailClosed(t *testing.T) {
	e := &entry.Entry{
		ID:     "ent-fallback-1",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "rule",
		Status: entry.Stable,
		Text:   "Verify sparse index fallback and fail-closed errors",
		First:  "2026-11-10",
		Last:   "2026-12-05",
		Count:  3,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/fb-1", Day: "2026-11-10", N: 1, Who: entry.WhoSelf, Quote: "Fallback row one."},
			{Source: entry.SrcChat, Ref: "chats/fb-2", Day: "2026-11-20", N: 2, Who: entry.WhoSelf, Quote: "Fallback row two."},
			{Source: entry.SrcChat, Ref: "chats/fb-3", Day: "2026-12-05", N: 3, Who: entry.WhoSelf, Quote: "Fallback row three."},
		},
	}
	dir := buildLazyTestSplitStore(t, []*entry.Entry{e})
	st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer st.Close()
	es := st.S.evSidecar
	if es == nil || es.sortedBytes == 0 || len(es.sparse) == 0 {
		t.Fatalf("expected populated sorted sidecar, got %+v", es)
	}

	// 1. Missing in-memory sparse index must reload from disk .idx inside ensureLazy().
	es.ioMu.Lock()
	es.sparse = nil
	es.lazyReset()
	es.ioMu.Unlock()
	got, ok, err := es.lookup(e.ID)
	if err != nil || !ok || len(got) != 3 {
		t.Fatalf("ensureLazy disk fallback lookup failed: len=%d ok=%v err=%v", len(got), ok, err)
	}
	if es.lazyErr != nil || len(es.sparse) == 0 {
		t.Fatalf("expected sparse restored with nil lazyErr, got len=%d err=%v", len(es.sparse), es.lazyErr)
	}

	// 2. If lazyReady is already true yet sparse is missing while sortedBytes > 0,
	// both lookupRLocked and lookupBatch must fail-closed with an explicit error.
	es.ioMu.Lock()
	savedSparse := es.sparse
	es.sparse = nil
	es.lazyReady = true
	es.ioMu.Unlock()
	if _, _, err := es.lookup(e.ID); err == nil {
		t.Fatal("lookup must fail-closed when sortedBytes > 0 and sparse is empty")
	}
	if _, err := es.lookupBatch([]string{e.ID}); err == nil {
		t.Fatal("lookupBatch must fail-closed when sortedBytes > 0 and sparse is empty")
	}
	es.ioMu.Lock()
	es.sparse = savedSparse
	es.ioMu.Unlock()

	// 3. Corrupt / mismatched .idx on disk must set es.lazyErr and return an error.
	idxPath := evidenceIdxPath(es.dataDir, es.gen)
	origIdx, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatalf("read idx: %v", err)
	}
	var badIdx evidenceIndexFile
	if err := json.Unmarshal(origIdx, &badIdx); err != nil {
		t.Fatalf("unmarshal idx: %v", err)
	}
	badIdx.SortedBytes++
	badBytes, err := json.Marshal(badIdx)
	if err != nil {
		t.Fatalf("marshal bad idx: %v", err)
	}
	if err := os.WriteFile(idxPath, badBytes, 0o600); err != nil {
		t.Fatalf("write bad idx: %v", err)
	}
	es.ioMu.Lock()
	es.sparse = nil
	es.lazyReset()
	es.ioMu.Unlock()
	if err := es.ensureLazy(); err == nil || es.lazyErr == nil {
		t.Fatalf("expected ensureLazy error and lazyErr on mismatched SortedBytes (err=%v lazyErr=%v)", err, es.lazyErr)
	}

	// Missing .idx file on disk must also fail-closed and record lazyErr.
	if err := os.Remove(idxPath); err != nil {
		t.Fatalf("remove idx: %v", err)
	}
	es.ioMu.Lock()
	es.sparse = nil
	es.lazyReset()
	es.ioMu.Unlock()
	if err := es.ensureLazy(); err == nil || es.lazyErr == nil {
		t.Fatalf("expected ensureLazy error and lazyErr when .idx is missing (err=%v lazyErr=%v)", err, es.lazyErr)
	}
}

func TestCompactStateHydratesLazyColdArchiveAndPrunesOrphans(t *testing.T) {
	retiredEntry := &entry.Entry{
		ID:                 "ent-compact-retired-1",
		Facet:              entry.Workflow,
		Grain:              entry.Action,
		Type:               "rule",
		Status:             entry.Retired,
		Origin:             entry.Behavior,
		Text:               "Retired rule whose full evidence must survive cold archival",
		First:              "2026-03-01",
		Last:               "2026-04-01",
		Count:              3,
		ActiveDays:         []string{"2026-03-01", "2026-03-15", "2026-04-01"},
		ObservedUserWeeks:  []string{"2026-W09", "2026-W11"},
		ObservedSceneTypes: []string{"assistant_chat"},
		Impact:             entry.Impact{Moment: "review", Action: "Archive complete retired records"},
		MemberSummary: &entry.MemberSummary{
			Resolved:          1,
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims:        []entry.ColdClaimMember{{ID: "ent-sub-1", RefID: "ent-sub-1"}},
		},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/ret-1", Day: "2026-03-01", N: 1, Who: entry.WhoSelf, Quote: "Retired quote one."},
			{Source: entry.SrcChat, Ref: "chats/ret-2", Day: "2026-03-15", N: 2, Who: entry.WhoSelf, Quote: "Retired quote two."},
			{Source: entry.SrcChat, Ref: "chats/ret-3", Day: "2026-04-01", N: 3, Who: entry.WhoSelf, Quote: "Retired quote three."},
		},
	}
	liveEntry := &entry.Entry{
		ID:     "ent-compact-live-1",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "rule",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "Live rule that remains hot after compaction",
		First:  "2026-11-01",
		Last:   "2026-12-05",
		Count:  3,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/live-1", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Quote: "Live quote one."},
			{Source: entry.SrcChat, Ref: "chats/live-2", Day: "2026-11-20", N: 2, Who: entry.WhoSelf, Quote: "Live quote two."},
			{Source: entry.SrcChat, Ref: "chats/live-3", Day: "2026-12-05", N: 3, Who: entry.WhoSelf, Quote: "Live quote three."},
		},
	}
	dir := buildLazyTestSplitStore(t, []*entry.Entry{retiredEntry, liveEntry})

	st, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer st.Close()

	// Confirm the retired entry starts lazy across all three dimensions.
	retPtr := st.S.Entries[retiredEntry.ID]
	if !st.S.IsEvidenceLazy(retPtr) || len(st.S.EntryResidentEvidence(retPtr)) != 1 {
		t.Fatalf("expected retired entry to start evidence-lazy (resident=%d)", len(st.S.EntryResidentEvidence(retPtr)))
	}
	if _, ok := st.S.msLazy[retiredEntry.ID]; !ok {
		t.Fatal("expected retired entry to start msLazy")
	}
	if _, ok := st.S.coldLazy[retiredEntry.ID]; !ok {
		t.Fatal("expected retired entry to start coldLazy")
	}

	st.Lock()
	rep, err := st.CompactState("2026-12-10", false)
	st.Unlock()
	if err != nil {
		t.Fatalf("CompactState: %v", err)
	}
	if rep.ColdEntriesArchived != 1 {
		t.Fatalf("ColdEntriesArchived = %d, want 1", rep.ColdEntriesArchived)
	}

	// Verify archived JSONL record carries all 3 complete evidence rows, MemberSummary, and cold fields.
	raw, err := os.ReadFile(st.coldEntriesPath())
	if err != nil {
		t.Fatalf("read cold-entries.jsonl: %v", err)
	}
	var archived *entry.Entry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e entry.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("unmarshal cold entry: %v", err)
		}
		if e.ID == retiredEntry.ID {
			archived = &e
		}
	}
	if archived == nil {
		t.Fatalf("archived cold entry %s not found", retiredEntry.ID)
	}
	if len(archived.Evidence) != 3 || archived.Evidence[0].Ref != "chats/ret-1" {
		t.Fatalf("archived evidence truncated: len=%d rows=%+v", len(archived.Evidence), archived.Evidence)
	}
	if archived.MemberSummary == nil || len(archived.MemberSummary.ColdClaims) != 1 {
		t.Fatalf("archived MemberSummary missing: %+v", archived.MemberSummary)
	}
	if archived.Impact.Action != "Archive complete retired records" || len(archived.ActiveDays) != 3 {
		t.Fatalf("archived cold fields missing: impact=%+v days=%+v", archived.Impact, archived.ActiveDays)
	}

	// Verify lazy maps have no leftover keys for the deleted entry.
	if _, ok := st.S.evLazy[retiredEntry.ID]; ok {
		t.Fatal("retired entry still present in evLazy after CompactState")
	}
	if _, ok := st.S.msLazy[retiredEntry.ID]; ok {
		t.Fatal("retired entry still present in msLazy after CompactState")
	}
	if _, ok := st.S.coldLazy[retiredEntry.ID]; ok {
		t.Fatal("retired entry still present in coldLazy after CompactState")
	}

	// Inject synthetic orphan keys not in s.S.Entries, take a published snapshot, and verify
	// dehydrateServeEntriesImpl prunes all three orphan keys CoW-safely without mutating snap.
	const orphanID = "ent-orphan-deleted"
	st.Lock()
	if st.S.evLazy == nil {
		st.S.evLazy = map[string]lazyEvidenceMeta{}
	}
	if st.S.msLazy == nil {
		st.S.msLazy = map[string]msLazyMeta{}
	}
	if st.S.coldLazy == nil {
		st.S.coldLazy = map[string]coldLazyMeta{}
	}
	st.S.evLazy[orphanID] = lazyEvidenceMeta{ptr: retiredEntry, count: 3}
	st.S.msLazy[orphanID] = msLazyMeta{ptr: retiredEntry}
	st.S.coldLazy[orphanID] = coldLazyMeta{ptr: retiredEntry}
	st.Unlock()

	snap := st.ReadProjection(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	st.Lock()
	st.DehydrateServeEntriesLocked()
	_, evOrphan := st.S.evLazy[orphanID]
	_, msOrphan := st.S.msLazy[orphanID]
	_, coldOrphan := st.S.coldLazy[orphanID]
	st.Unlock()
	if evOrphan || msOrphan || coldOrphan {
		t.Fatalf("dehydrateServeEntriesImpl failed to prune orphan keys: ev=%v ms=%v cold=%v", evOrphan, msOrphan, coldOrphan)
	}
	if _, ok := snap.evLazy[orphanID]; !ok {
		t.Fatal("dehydrateServeEntriesImpl mutated previously published snapshot's evLazy map in place")
	}
}

func TestStateCloneRejectsStaleLazyPtrs(t *testing.T) {
	e := &entry.Entry{
		ID:                 "ent-stale-clone-1",
		Facet:              entry.Workflow,
		Grain:              entry.Action,
		Type:               "rule",
		Status:             entry.Stable,
		Text:               "Original lazy entry before direct map replacement",
		First:              "2026-11-01",
		Last:               "2026-12-01",
		Count:              3,
		ActiveDays:         []string{"2026-11-01", "2026-11-15", "2026-12-01"},
		ObservedUserWeeks:  []string{"2026-W44"},
		ObservedSceneTypes: []string{"assistant_chat"},
		Impact:             entry.Impact{Moment: "review", Action: "Reject stale lazy metadata"},
		MemberSummary: &entry.MemberSummary{
			Resolved:          1,
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims:        []entry.ColdClaimMember{{ID: "ent-m1", RefID: "ent-m1"}},
		},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/sc-1", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Quote: "Quote one."},
			{Source: entry.SrcChat, Ref: "chats/sc-2", Day: "2026-11-15", N: 2, Who: entry.WhoSelf, Quote: "Quote two."},
			{Source: entry.SrcChat, Ref: "chats/sc-3", Day: "2026-12-01", N: 3, Who: entry.WhoSelf, Quote: "Quote three."},
		},
	}
	dir := buildLazyTestSplitStore(t, []*entry.Entry{e})
	st, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer st.Close()

	// Replace s.Entries[id] directly (bypassing PutNewEntry) with a distinct pointer so all
	// existing lazy map entries become stale (meta.ptr != s.Entries[id]).
	replacement := &entry.Entry{
		ID:     e.ID,
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "rule",
		Status: entry.Stable,
		Text:   "Freshly replaced entry with only one evidence row",
		First:  "2026-12-05",
		Last:   "2026-12-05",
		Count:  1,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/sc-new", Day: "2026-12-05", N: 1, Who: entry.WhoSelf, Quote: "Replacement quote."},
		},
	}
	st.S.Entries[e.ID] = replacement

	cloned, err := st.S.Clone(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("State.Clone: %v", err)
	}
	if _, ok := cloned.evLazy[e.ID]; ok {
		t.Fatal("State.Clone must not revive stale evLazy metadata whose source ptr mismatches")
	}
	if _, ok := cloned.msLazy[e.ID]; ok {
		t.Fatal("State.Clone must not revive stale msLazy metadata whose source ptr mismatches")
	}
	if _, ok := cloned.coldLazy[e.ID]; ok {
		t.Fatal("State.Clone must not revive stale coldLazy metadata whose source ptr mismatches")
	}
	if cloned.IsEvidenceLazy(cloned.Entries[e.ID]) {
		t.Fatal("cloned replacement entry must not be marked evidence-lazy")
	}
}
