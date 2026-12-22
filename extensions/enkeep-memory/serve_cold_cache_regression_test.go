package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func openSyntheticColdState(t *testing.T, count int, asOf string) (*store.Store, string) {
	t.Helper()
	t.Cleanup(memsrc.ClearPagePoolCache)
	dir := t.TempDir()
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stFile.Lock()
	for i := 0; i < count; i++ {
		cid := fmt.Sprintf("cold-member-%03d", i)
		stFile.S.Entries[cid] = &entry.Entry{
			ID:     cid,
			Text:   fmt.Sprintf("Archived member observation %03d for workspace alpha", i),
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Origin: entry.Behavior,
			Status: entry.Dormant,
			First:  "2026-08-01",
			Last:   "2026-08-05",
			Count:  1,
		}
		hid := fmt.Sprintf("hot-class-%03d", i)
		stFile.S.Entries[hid] = &entry.Entry{
			ID:      hid,
			Text:    fmt.Sprintf("Prefer concise status updates for module %03d", i),
			Facet:   entry.Workflow,
			Kind:    entry.KindRule,
			Origin:  entry.Behavior,
			Grain:   entry.Class,
			Members: []string{cid},
			Pinned:  i < 5,
			Status:  entry.Stable,
			First:   asOf,
			Last:    asOf,
			Count:   1,
		}
	}
	stFile.S.ActiveDays = []string{asOf}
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
	return reopened, dir
}

func TestAttachScopedClaimsCachesLifecycleAndIdempotence(t *testing.T) {
	const coldCount = 20
	reopened, dir := openSyntheticColdState(t, coldCount, "2026-12-14")

	var scans atomic.Int64
	reopened.S.ColdScanHook = func() { scans.Add(1) }

	claimsIn := buildSharedClaimsInput(reopened.S, dir, curate.ClaimsReadOn, nil, nil, false)
	if claimsIn.Source == nil || !claimsIn.Source.Active() {
		t.Fatalf("expected active ClaimsSource, got %+v", claimsIn.Source)
	}
	origSrc := claimsIn.Source
	if !origSrc.LookupUncached || origSrc.ReadCache != nil {
		t.Fatalf("fresh buildSharedClaimsInput should mark bare lookup uncached and not pre-attach long-lived caches")
	}

	cleanupOuter := attachScopedClaimsCaches(reopened.S, &claimsIn)
	if claimsIn.Source == origSrc {
		cleanupOuter()
		t.Fatal("expected attachScopedClaimsCaches to attach caches on a shallow copy")
	}
	if claimsIn.Source.LookupUncached || claimsIn.Source.ReadCache == nil {
		cleanupOuter()
		t.Fatal("expected LookupUncached=false and non-nil ReadCache after attachScopedClaimsCaches")
	}
	if refs := store.ScopedEntryLookupLeaseRefs(reopened.S); refs != 1 {
		cleanupOuter()
		t.Fatalf("ScopedEntryLookupLeaseRefs = %d, want 1", refs)
	}

	// Second call must be a no-op reusing the same cached ClaimsSource.
	cachedSrc := claimsIn.Source
	cleanupInner := attachScopedClaimsCaches(reopened.S, &claimsIn)
	if claimsIn.Source != cachedSrc {
		cleanupInner()
		cleanupOuter()
		t.Fatal("nested attachScopedClaimsCaches should reuse existing pass-scoped caches")
	}

	for round := 0; round < 2; round++ {
		for i := 0; i < coldCount; i++ {
			id := fmt.Sprintf("cold-member-%03d", i)
			if got := claimsIn.Source.Lookup(id); got == nil || got.ID != id {
				cleanupInner()
				cleanupOuter()
				t.Fatalf("round %d lookup(%q) = %v, want entry", round, id, got)
			}
		}
	}
	if got := scans.Load(); got != 0 {
		cleanupInner()
		cleanupOuter()
		t.Fatalf("ColdScanHook calls with persisted entries_index = %d, want 0", got)
	}

	cleanupInner()
	cleanupOuter()

	if refs := store.ScopedEntryLookupLeaseRefs(reopened.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after cleanup = %d, want 0", refs)
	}
	if claimsIn.Source != origSrc {
		t.Fatal("expected cleanup to restore original ClaimsSource")
	}
	if !origSrc.LookupUncached || origSrc.ReadCache != nil {
		t.Fatal("original ClaimsSource was mutated")
	}
	// Closed pass-scoped lookup must not retain open handles or serve stale entries.
	if got := cachedSrc.Lookup("cold-member-000"); got != nil {
		t.Fatalf("closed pass-scoped lookup returned %v, want nil", got)
	}
}

func TestServeMemoryPageColdCacheBoundedScansAndConcurrency(t *testing.T) {
	const coldCount = 30
	asOf := "2026-12-14"
	reopened, dir := openSyntheticColdState(t, coldCount, asOf)

	var scans atomic.Int64
	reopened.S.ColdScanHook = func() { scans.Add(1) }

	a := &app{
		c: &curate.Curator{
			St: reopened,
			Cfg: curate.Config{
				ClaimsRead:        curate.ClaimsReadOn,
				StandingProfile:   memsrc.StandingProfileApplicability,
				WireApplicability: true,
				ResidentBytes:     memsrc.ApplicabilityMaxResidentBytes,
			},
			Live: &curate.Live{},
		},
		dataDir: dir,
	}
	a.setHubCapabilities([]string{
		wire.HubCapabilityMemoryApplicability,
		wire.HubCapabilityMemoryApplicabilityReincluded,
	})
	a.c.Publish()
	snap := a.c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		t.Fatal("expected published snapshot")
	}
	snap.State.ColdScanHook = func() { scans.Add(1) }

	// 1. Pre-aggregated state (ColdClaimsVersion >= 1 after Retier) must serve
	// concurrent memoryPageCtx and exitTraces with 0 cold segment scans.
	const workers = 4
	limits := []int{20, 30, 40, 50}
	runConcurrentPages := func() {
		t.Helper()
		var wg sync.WaitGroup
		errs := make(chan error, workers)
		for i := 0; i < workers; i++ {
			lim := limits[i]
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
					Contribution:  memorySourceID,
					Limit:         lim,
					ResidentBytes: memsrc.ApplicabilityMaxResidentBytes,
					AsOfDay:       asOf,
				})
				if err != nil {
					errs <- err
					return
				}
				if len(res.Entries) == 0 {
					errs <- fmt.Errorf("expected non-empty memory.entries result")
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent memoryPageCtx failed: %v", err)
		}
	}

	runConcurrentPages()
	if got := scans.Load(); got != 0 {
		t.Fatalf("pre-aggregated ColdScanHook during %d concurrent requests over %d cold entries = %d, want 0",
			workers, coldCount, got)
	}
	if refs := store.ScopedEntryLookupLeaseRefs(snap.State); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after pre-aggregated memoryPageCtx = %d, want 0", refs)
	}

	// 2. Simulate an unmigrated legacy snapshot (ColdClaimsVersion == 0):
	// concurrent cold requests (including heterogeneous Limit values) must share
	// the single ref-counted cold offset index and scan the cold segment once.
	for _, e := range reopened.S.Entries {
		if e != nil {
			e.InvalidateColdClaimsSummary()
		}
	}
	memsrc.ClearPagePoolCache()
	a.c.Publish()
	snap = a.c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		t.Fatal("expected republished legacy snapshot")
	}
	scans.Store(0)
	snap.State.ColdScanHook = func() { scans.Add(1) }

	runConcurrentPages()
	if got := scans.Load(); got != 0 {
		t.Fatalf("indexed legacy-ColdClaims ColdScanHook during %d concurrent requests over %d cold entries = %d, want 0",
			workers, coldCount, got)
	}
	if refs := store.ScopedEntryLookupLeaseRefs(snap.State); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after concurrent legacy memoryPageCtx = %d, want 0", refs)
	}

	// Subsequent warm page reads must hit the cached pool with zero cold scans.
	scans.Store(0)
	if _, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         50,
		ResidentBytes: memsrc.ApplicabilityMaxResidentBytes,
		AsOfDay:       asOf,
	}); err != nil {
		t.Fatalf("warm memoryPageCtx failed: %v", err)
	}
	if warmScans := scans.Load(); warmScans != 0 {
		t.Fatalf("warm memoryPageCtx triggered %d ColdScanHook calls, want 0", warmScans)
	}

	// Concurrent exitTraces must coalesce via singleflight, trigger exactly 1
	// cold scan on the state passed in, and release leases.
	scans.Store(0)
	reopened.S.ColdScanHook = func() { scans.Add(1) }
	var traceWG sync.WaitGroup
	for i := 0; i < 3; i++ {
		traceWG.Add(1)
		go func() {
			defer traceWG.Done()
			_, _ = a.exitTraces(reopened.S)
		}()
	}
	traceWG.Wait()
	if got := scans.Load(); got != 0 {
		t.Fatalf("concurrent exitTraces with persisted entries_index triggered %d ColdScanHook calls, want 0", got)
	}
	if refs := store.ScopedEntryLookupLeaseRefs(reopened.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after exitTraces = %d, want 0", refs)
	}
}

func TestEntryAllowedInSynthesisUsesFoldForWireCache(t *testing.T) {
	rc := exitline.NewClaimsReadCache(64)
	defer rc.Clear()

	src := &exitline.ClaimsSource{
		Mode:      exitline.ClaimsReadOn,
		ReadCache: rc,
	}
	e := &entry.Entry{
		ID:     "synth-entry-001",
		Text:   "Always keep release notes concise",
		Facet:  entry.Workflow,
		Kind:   entry.KindRule,
		Grain:  entry.Action,
		Origin: entry.Behavior,
		Status: entry.Stable,
		First:  "2026-12-10",
		Last:   "2026-12-14",
		Count:  1,
	}
	base := settle.ClaimsContext{}

	ok1, reason1 := exitline.EntryAllowedInSynthesis(src, e, base, "2026-12-14")
	if !ok1 || reason1 != "" {
		t.Fatalf("first EntryAllowedInSynthesis = (%v, %q), want (true, \"\")", ok1, reason1)
	}
	readings1, folds1 := rc.Len()
	if readings1 == 0 || folds1 != 0 {
		t.Fatalf("expected EntryAllowedInSynthesis to populate readings cache without running FoldForWire (readings=%d, folds=%d), want readings>0 folds=0", readings1, folds1)
	}

	ok2, reason2 := exitline.EntryAllowedInSynthesis(src, e, base, "2026-12-14")
	if !ok2 || reason2 != "" {
		t.Fatalf("second EntryAllowedInSynthesis = (%v, %q), want (true, \"\")", ok2, reason2)
	}
	readings2, folds2 := rc.Len()
	if readings2 != readings1 || folds2 != 0 {
		t.Fatalf("expected second EntryAllowedInSynthesis to reuse cached readings without invoking FoldForWire (readings %d->%d, folds %d->%d)",
			readings1, readings2, folds1, folds2)
	}
}

func TestApplicabilityProfileShadowAndFailClosedOffUseScopedColdCache(t *testing.T) {
	const coldCount = 24
	const asOf = "2026-12-14"

	cases := []struct {
		name           string
		claimsRead     string
		corruptCorrLog bool
	}{
		{name: "shadow", claimsRead: curate.ClaimsReadShadow},
		{name: "off", claimsRead: curate.ClaimsReadOff},
		{name: "fail_closed_corrupt_log", claimsRead: curate.ClaimsReadOn, corruptCorrLog: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reopened, dir := openSyntheticColdState(t, coldCount, asOf)
			if tc.corruptCorrLog {
				corrPath := filepath.Join(dir, store.ApplicabilityCorrectionsFile)
				if err := os.WriteFile(corrPath, []byte("{malformed-json-line\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			// Seed ledger rules and overview patterns backed by the cold entries so
			// unifiedLine=true exercises backingEntriesOfWithLookup across all cold IDs
			// even when claims_read is shadow or fail-closed off.
			ls := ledger.NewState()
			ovH, err := overview.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < coldCount; i++ {
				cid := fmt.Sprintf("cold-member-%03d", i)
				rid := fmt.Sprintf("lr-synth-%03d", i)
				ls.Rules[rid] = &ledger.LedgerRule{
					ID:          rid,
					Status:      ledger.StatusActive,
					Text:        fmt.Sprintf("Synthetic active rule %03d for module alpha", i),
					EvidenceIDs: []string{cid},
				}
			}
			if err := ledger.SaveState(dir, ls); err != nil {
				t.Fatal(err)
			}
			ledH, err := ledger.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := ovH.Update(func(s *overview.State) (bool, error) {
				for i := 0; i < 6; i++ {
					cid := fmt.Sprintf("cold-member-%03d", i)
					pid := fmt.Sprintf("ov:synth-pat-%03d", i)
					s.Patterns[pid] = &overview.Pattern{
						ID:           pid,
						Facet:        string(entry.Workflow),
						Kind:         overview.KindPrinciple,
						Lifecycle:    overview.Core,
						Text:         fmt.Sprintf("Synthetic overview principle %03d", i),
						EvidenceIDs:  []string{cid},
						ScenesCount:  3,
						SourcesCount: 2,
						UniqueQuotes: 2,
						LastEvidence: asOf,
					}
				}
				return true, nil
			}); err != nil {
				t.Fatal(err)
			}

			var scans atomic.Int64
			a := &app{
				c: &curate.Curator{
					St: reopened,
					Cfg: curate.Config{
						ClaimsRead:        tc.claimsRead,
						StandingProfile:   memsrc.StandingProfileApplicability,
						WireApplicability: true,
						ResidentBytes:     memsrc.ApplicabilityMaxResidentBytes,
					},
					Live: &curate.Live{},
				},
				ov:      ovH,
				led:     ledH,
				dataDir: dir,
			}
			a.setHubCapabilities([]string{
				wire.HubCapabilityMemoryApplicability,
				wire.HubCapabilityMemoryApplicabilityReincluded,
			})
			a.c.Publish()
			snap := a.c.Live.Snapshot()
			if snap == nil || snap.State == nil {
				t.Fatal("expected published snapshot")
			}
			snap.State.ColdScanHook = func() { scans.Add(1) }

			res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
				Contribution:  memorySourceID,
				Limit:         50,
				ResidentBytes: memsrc.ApplicabilityMaxResidentBytes,
				AsOfDay:       asOf,
			})
			if err != nil {
				t.Fatalf("memoryPageCtx(%s) failed: %v", tc.name, err)
			}
			if len(res.Entries) == 0 {
				t.Fatalf("memoryPageCtx(%s) returned empty entries", tc.name)
			}
			if got := scans.Load(); got > 1 {
				t.Fatalf("ColdScanHook calls under applicability + %s = %d, want <= 1 (no bare ColdEntryByID rescan)", tc.name, got)
			}
			if refs := store.ScopedEntryLookupLeaseRefs(snap.State); refs != 0 {
				t.Fatalf("ScopedEntryLookupLeaseRefs after %s = %d, want 0", tc.name, refs)
			}
		})
	}
}

func TestLegacyProfileWireApplicabilityShadowAndOffUseScopedColdCache(t *testing.T) {
	const coldCount = 24
	const asOf = "2026-12-14"

	for _, mode := range []string{curate.ClaimsReadShadow, curate.ClaimsReadOff} {
		t.Run("legacy_wire_"+mode, func(t *testing.T) {
			reopened, dir := openSyntheticColdState(t, coldCount, asOf)

			ls := ledger.NewState()
			ovH, err := overview.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < coldCount; i++ {
				cid := fmt.Sprintf("cold-member-%03d", i)
				rid := fmt.Sprintf("lr-legacy-wire-%03d", i)
				ls.Rules[rid] = &ledger.LedgerRule{
					ID:          rid,
					Status:      ledger.StatusActive,
					Text:        fmt.Sprintf("Synthetic legacy wire rule %03d", i),
					EvidenceIDs: []string{cid},
				}
			}
			if err := ledger.SaveState(dir, ls); err != nil {
				t.Fatal(err)
			}
			ledH, err := ledger.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := ovH.Update(func(s *overview.State) (bool, error) {
				for i := 0; i < 6; i++ {
					cid := fmt.Sprintf("cold-member-%03d", i)
					pid := fmt.Sprintf("ov:legacy-wire-pat-%03d", i)
					s.Patterns[pid] = &overview.Pattern{
						ID:           pid,
						Facet:        string(entry.Workflow),
						Kind:         overview.KindPrinciple,
						Lifecycle:    overview.Core,
						Text:         fmt.Sprintf("Synthetic legacy wire pattern %03d", i),
						EvidenceIDs:  []string{cid},
						ScenesCount:  3,
						SourcesCount: 2,
						UniqueQuotes: 2,
						LastEvidence: asOf,
					}
				}
				return true, nil
			}); err != nil {
				t.Fatal(err)
			}

			var scans atomic.Int64
			a := &app{
				c: &curate.Curator{
					St: reopened,
					Cfg: curate.Config{
						ClaimsRead:        mode,
						StandingProfile:   memsrc.StandingProfileLegacy,
						WireApplicability: true,
						ResidentBytes:     memsrc.MaxResidentBytes,
					},
					Live: &curate.Live{},
				},
				ov:      ovH,
				led:     ledH,
				dataDir: dir,
			}
			a.setHubCapabilities([]string{
				wire.HubCapabilityMemoryApplicability,
				wire.HubCapabilityMemoryApplicabilityReincluded,
			})
			a.c.Publish()
			snap := a.c.Live.Snapshot()
			if snap == nil || snap.State == nil {
				t.Fatal("expected published snapshot")
			}
			snap.State.ColdScanHook = func() { scans.Add(1) }

			res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
				Contribution:  memorySourceID,
				Limit:         50,
				ResidentBytes: memsrc.MaxResidentBytes,
				AsOfDay:       asOf,
			})
			if err != nil {
				t.Fatalf("memoryPageCtx(legacy+wire+%s) failed: %v", mode, err)
			}
			if len(res.Entries) == 0 {
				t.Fatalf("memoryPageCtx(legacy+wire+%s) returned empty entries", mode)
			}
			if got := scans.Load(); got > 1 {
				t.Fatalf("ColdScanHook calls under legacy + wire + %s = %d, want <= 1", mode, got)
			}
			if refs := store.ScopedEntryLookupLeaseRefs(snap.State); refs != 0 {
				t.Fatalf("ScopedEntryLookupLeaseRefs after legacy+wire+%s = %d, want 0", mode, refs)
			}
		})
	}
}
