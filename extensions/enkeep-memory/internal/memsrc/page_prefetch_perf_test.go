package memsrc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestFusedRecallLazy_SkipsFoldCacheHashAndParallelPrefetchMatchesSerial verifies:
//   - fusedRecallLazy.resolveSlot bypasses ClaimsReadCache.folds (zero SHA-256
//     fold-hash cache writes for unique recall slots) while keeping container
//     ReadingFromEntriesResolved caching active on pageReadCache.readings;
//   - bounded parallel page-window prefetching produces 100% byte-identical JSON
//     output, cursors, HasMore, and deterministic sorted WireAudit compared to
//     serial execution, including across NoSend/dropped refills and concurrent -race reads.
func TestFusedRecallLazy_SkipsFoldCacheHashAndParallelPrefetchMatchesSerial(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)

	const asOf = "2026-12-14"
	const totalRecall = 520
	const pageLimit = 120

	mkLeaf := func(id, proj, day, text, validTo string) *entry.Entry {
		ev := []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/" + id,
			Day:          day,
			N:            1,
			Workspace:    proj,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		}}
		cl := entry.NewClaims()
		var sc []entry.ClaimScope
		ss := entry.ClaimDefaulted
		if proj != "" {
			sc = []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}
			ss = entry.ClaimStated
		}
		var ct *entry.ClaimTime
		if validTo != "" {
			ct = &entry.ClaimTime{U: validTo}
		}
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: sc, Ss: ss, D: proj != "", T: ct},
			"", "", "chats/"+id, day, false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: proj, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Observe(obs); err != nil {
			t.Fatal(err)
		}
		cl.SetSeen(ev)
		return &entry.Entry{
			ID:       id,
			Facet:    entry.Workflow,
			Kind:     entry.KindRule,
			Grain:    entry.Action,
			Status:   entry.Stable,
			Origin:   entry.Behavior,
			Text:     text,
			First:    day,
			Last:     day,
			Count:    2,
			Evidence: ev,
			Claims:   cl,
		}
	}

	st := &store.State{
		ActiveDays: []string{"2026-11-01", asOf},
		Entries:    make(map[string]*entry.Entry, totalRecall+16),
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "proj-maple", Name: "project-maple"},
				{ID: "proj-cedar", Name: "project-cedar"},
			},
		},
	}

	// Shared hot member leaves to form multi-group containers.
	leaves := []*entry.Entry{
		mkLeaf("synth-pf-leaf-1", "project-maple", "2026-11-10", "Synthetic shared leaf one", ""),
		mkLeaf("synth-pf-leaf-2", "project-cedar", "2026-11-12", "Synthetic shared leaf two", ""),
		mkLeaf("synth-pf-leaf-3", "", "2026-11-14", "Synthetic shared leaf three", ""),
	}
	for _, lf := range leaves {
		st.Entries[lf.ID] = lf
	}

	var corrLog []settle.ApplicabilityLogEvent
	for i := 0; i < totalRecall; i++ {
		id := fmt.Sprintf("synth-pf-rec-%04d", i)
		switch {
		case i%29 == 3:
			e := mkLeaf(id, "project-maple", asOf, fmt.Sprintf("Synthetic excluded prefetch item %04d", i), "")
			st.Entries[id] = e
			corrLog = append(corrLog, settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
				At:        "2026-12-05T00:00:00Z",
				Type:      settle.ApplicabilityNotHere,
				Group:     id,
				Dimension: settle.CorrectionDimensionPlace,
				All:       true,
				By:        settle.ApplicabilityByUser,
				Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/corr-" + id, Day: "2026-12-05", N: 1},
			}))
		case i%31 == 5:
			st.Entries[id] = mkLeaf(id, "project-cedar", asOf, fmt.Sprintf("Synthetic expired prefetch item %04d", i), "2026-11-01")
		case i%37 == 7:
			st.Entries[id] = mkLeaf(id, "", asOf, "【硬】---", "")
		case i%4 == 0:
			// Multi-group hot container (len(Groups) > 1).
			st.Entries[id] = &entry.Entry{
				ID:      id,
				Facet:   entry.Workflow,
				Kind:    entry.KindRule,
				Grain:   entry.Class,
				Status:  entry.Stable,
				Origin:  entry.Behavior,
				Text:    fmt.Sprintf("Synthetic multi-group container item %04d", i),
				Members: []string{leaves[0].ID, leaves[1].ID, leaves[2].ID},
				First:   "2026-11-10",
				Last:    asOf,
				Count:   3,
			}
		default:
			proj := ""
			if i%3 == 0 {
				proj = "project-maple"
			}
			st.Entries[id] = mkLeaf(id, proj, asOf, fmt.Sprintf("Synthetic regular prefetch item %04d", i), "")
		}
	}

	known := []string{"project-maple", "project-cedar"}
	knownSet := settle.BindKnownProjectSet(known)
	placeIdx := BuildWirePlaceIndex(st.Exits.Projects, nil, nil, nil)
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)
	src := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(st),
		HotLookup:         store.HotEntryLookup(st),
		Corrections:       corrLog,
		CorrectionIndex:   corrIdx,
		CorrectionsLoaded: true,
		KnownProjects:     known,
		KnownProjectSet:   knownSet,
	}
	baseParams := Params{
		Contribution:      "enkeep",
		Limit:             pageLimit,
		ResidentBytes:     ApplicabilityMaxResidentBytes,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      src,
		WireApplicability: true,
		WireHubReincluded: true,
		WirePlaceIndex:    placeIdx,
		WireBase:          WireReadingBase{KnownProjects: known, KnownProjectSet: knownSet},
		WireSource:        src,
	}

	// 1. Direct check: resolveSlot on multi-group container slots keeps pageCache.readings
	// populated for container reads while writing 0 entries to pageCache.folds.
	ClearPagePoolCache()
	_, view := pagePoolView(st, nil, nil, ApplicabilityMaxResidentBytes, true, asOf, 0, false, StandingProfileApplicability, true, false, nil, src, true, "test-skip-fold-cache", &WireFoldOptions{
		Now:           asOf,
		HubReincluded: true,
		Base:          baseParams.WireBase,
		Source:        src,
		UnifiedLine:   true,
		PlaceIndex:    placeIdx,
	}, false)
	if view.wireState == nil || view.wireState.lazy == nil {
		t.Fatal("expected lazy wirePoolState for multi-group recall pool")
	}
	pageCache := exitline.NewContainerClaimsReadCache(128)
	defer pageCache.Clear()
	resolvedContainers := 0
	for i, ci := range view.wireState.baseRef {
		if ci.e != nil && len(ci.e.Members) > 0 && view.wireState.lazy.isSlotPending(i) {
			view.wireState.lazy.resolveSlot(i, pageCache)
			resolvedContainers++
			if resolvedContainers >= 16 {
				break
			}
		}
	}
	if resolvedContainers == 0 {
		t.Fatal("expected at least one pending multi-group container slot")
	}
	readingsLen, foldsLen := pageCache.Len()
	if readingsLen == 0 {
		t.Fatal("expected container ReadingFromEntriesResolved caching to remain active in pageCache.readings")
	}
	if foldsLen != 0 {
		t.Fatalf("resolveSlot populated pageCache.folds with %d entries, want 0 (skip wasted SHA-256 fold hash)", foldsLen)
	}

	// 2. Serial baseline (GOMAXPROCS=1) vs parallel prefetch (GOMAXPROCS>=4) full pagination byte parity.
	collectAllPages := func() ([][]byte, WireApplicabilityAudit) {
		ClearPagePoolCache()
		var pages [][]byte
		after := ""
		for {
			p := baseParams
			p.After = after
			res, _, err := HubPageWith(st, nil, nil, p)
			if err != nil {
				t.Fatalf("HubPageWith(after=%q): %v", after, err)
			}
			raw, err := json.Marshal(res)
			if err != nil {
				t.Fatal(err)
			}
			pages = append(pages, raw)
			if !res.HasMore {
				break
			}
			after = res.After
		}
		var audit WireApplicabilityAudit
		pAudit := baseParams
		pAudit.WireAudit = &audit
		if _, _, err := HubPageWith(st, nil, nil, pAudit); err != nil {
			t.Fatalf("HubPageWith(WireAudit): %v", err)
		}
		return pages, audit
	}

	// This test intentionally does not call t.Parallel() because it toggles process-wide GOMAXPROCS.
	prevProcs := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prevProcs)
	serialPages, serialAudit := collectAllPages()
	runtime.GOMAXPROCS(max(4, prevProcs))

	parallelPages, parallelAudit := collectAllPages()
	if len(parallelPages) != len(serialPages) {
		t.Fatalf("page count mismatch: parallel=%d serial=%d", len(parallelPages), len(serialPages))
	}
	for i := range serialPages {
		if !bytes.Equal(parallelPages[i], serialPages[i]) {
			t.Fatalf("page %d JSON byte mismatch between parallel prefetch and serial baseline", i+1)
		}
	}
	if !reflect.DeepEqual(parallelAudit, serialAudit) {
		t.Fatalf("WireAudit mismatch:\nparallel=%#v\nserial=%#v", parallelAudit, serialAudit)
	}

	// 3. Concurrent -race pagination over a fresh lazy pool produces byte-identical pages.
	ClearPagePoolCache()
	p1, _, err := HubPageWith(st, nil, nil, baseParams)
	if err != nil || !p1.HasMore {
		t.Fatalf("fresh p1 failed: hasMore=%v err=%v", p1.HasMore, err)
	}
	p2Params := baseParams
	p2Params.After = p1.After
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, _, err := HubPageWith(st, nil, nil, p2Params)
			if err != nil {
				errs <- err
				return
			}
			raw, err := json.Marshal(res)
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(raw, serialPages[1]) {
				errs <- fmt.Errorf("concurrent p2 byte mismatch vs serial baseline")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// TestFusedRecallLazy_ElseBranchReusesWireFoldWithoutDoubleFold verifies the
// resolveSlot else-branch skipFoldCache and wire-fold reuse invariants:
//   - container slot (ci.cx != nil, ci.e == nil) skips pageCache.folds and folds once;
//   - non-fusable base (canFuseBase == false) uses pageCache.folds when wantUnified
//     is true so unified formatting hits the fold cache, and skips pageCache.folds
//     when wantUnified is false.
func TestFusedRecallLazy_NonFusableBaseFoldCachePolicy(t *testing.T) {
	const asOf = "2026-12-14"
	ev := []entry.Evidence{
		{
			Source:       entry.SrcAssistant,
			Ref:          "chats/synth-else-1",
			Day:          asOf,
			N:            1,
			Workspace:    "project-maple",
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		},
		{
			Source:       entry.SrcAssistant,
			Ref:          "chats/synth-else-2",
			Day:          asOf,
			N:            1,
			Workspace:    "project-cedar",
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		},
	}
	cl := entry.NewClaims()
	for i, proj := range []string{"project-maple", "project-cedar"} {
		ref := fmt.Sprintf("chats/synth-else-%d", i+1)
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{
				Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: proj}},
				Ss: entry.ClaimStated,
				D:  true,
			},
			"", "", ref, asOf, false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: proj, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Observe(obs); err != nil {
			t.Fatal(err)
		}
	}
	cl.SetSeen(ev)

	e := &entry.Entry{
		ID:       "synth-else-live",
		Facet:    entry.Workflow,
		Kind:     entry.KindRule,
		Grain:    entry.Action,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Text:     "Synthetic garden rule for resolveSlot else-branch reuse check",
		First:    asOf,
		Last:     asOf,
		Count:    2,
		Evidence: ev,
		Claims:   cl,
	}
	st := &store.State{
		ActiveDays: []string{asOf},
		Entries:    map[string]*entry.Entry{e.ID: e},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "proj-maple", Name: "project-maple"},
				{ID: "proj-cedar", Name: "project-cedar"},
			},
		},
	}
	known := []string{"project-maple", "project-cedar"}
	knownSet := settle.BindKnownProjectSet(known)
	src := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(st),
		HotLookup:         store.HotEntryLookup(st),
		CorrectionsLoaded: true,
		KnownProjects:     known,
		KnownProjectSet:   knownSet,
	}
	placeIdx := BuildWirePlaceIndex(st.Exits.Projects, nil, nil, nil)

	runCase := func(t *testing.T, item compactItem, wantUnified, canFuseBase, canReuseFoldBase bool, wantFolds int64, wantCacheFolds int) {
		t.Helper()
		baseItems := []compactItem{item}
		ws := newWirePoolState(baseItems, len(baseItems))
		ws.baseTriples[0] = wireTriplePending
		var meta *unifiedRecallMeta
		if wantUnified {
			meta = &unifiedRecallMeta{
				baseRef: baseItems,
				slots:   []unifiedRecallSlot{{flags: unifiedSlotPending}},
			}
		}
		fused := &fusedRecallLazy{
			st:   st,
			ws:   ws,
			meta: meta,
			wireOpts: WireFoldOptions{
				Now:           asOf,
				HubReincluded: true,
				Base:          WireReadingBase{KnownProjects: known, KnownProjectSet: knownSet},
				Source:        src,
				UnifiedLine:   true,
				PlaceIndex:    placeIdx,
			},
			effSrc: src,
			uOpts: exitline.Options{
				Now:                  asOf,
				MaxBytes:             MaxText,
				HubReincluded:        true,
				SuppressUnstatedTail: true,
			},
			canFuseBase:      canFuseBase,
			canReuseFoldBase: canReuseFoldBase,
			intern:           newWirePoolInterner(),
		}
		ws.lazy = fused
		if meta != nil {
			meta.fused = fused
		}

		var foldCount atomic.Int64
		restoreHook := setTestFoldForWireHook(func() { foldCount.Add(1) })
		defer restoreHook()

		pageCache := exitline.NewContainerClaimsReadCache(32)
		defer pageCache.Clear()

		fused.resolveSlot(0, pageCache)

		if got := foldCount.Load(); got != wantFolds {
			t.Fatalf("resolveSlot folded %d times, want %d", got, wantFolds)
		}
		_, foldsLen := pageCache.Len()
		if foldsLen != wantCacheFolds {
			t.Fatalf("resolveSlot wrote %d entries to pageCache.folds, want %d", foldsLen, wantCacheFolds)
		}
		if ws.baseTriples[0] == wireTriplePending {
			t.Fatal("wire slot remained pending after resolveSlot")
		}
		if meta != nil && meta.slots[0].flags&unifiedSlotPending != 0 {
			t.Fatal("unified slot remained pending after resolveSlot")
		}
	}

	t.Run("container_cx_skips_fold_cache", func(t *testing.T) {
		item := compactItem{
			cx:    &compactExtra{x: Entry{ID: "synth-cx-1"}, backingIDs: []string{e.ID}},
			rank:  500,
			flags: compactActive,
		}
		runCase(t, item, true, true, true, 1, 0)
	})

	t.Run("non_fusable_with_unified_shares_fold_cache", func(t *testing.T) {
		item := compactItem{e: e, rank: 500, flags: compactActive}
		runCase(t, item, true, false, false, 1, 1)
	})

	t.Run("non_fusable_without_unified_skips_fold_cache", func(t *testing.T) {
		item := compactItem{e: e, rank: 500, flags: compactActive}
		runCase(t, item, false, false, false, 1, 0)
	})
}

// TestFusedRecallLazy_PrefetchWorkerPanicPropagatesToCaller verifies that a
// panic raised inside a prefetchPageWindow worker goroutine is recovered and
// re-panicked on the caller goroutine rather than crashing the process.
func TestFusedRecallLazy_PrefetchWorkerPanicPropagatesToCaller(t *testing.T) {
	// Intentionally does not call t.Parallel() because it ensures GOMAXPROCS >= 2.
	prevProcs := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	defer runtime.GOMAXPROCS(prevProcs)

	const asOf = "2026-12-14"
	const sentinel = "synthetic prefetch worker panic"
	baseItems := make([]compactItem, 6)
	entries := make(map[string]*entry.Entry, 6)
	for i := range baseItems {
		id := fmt.Sprintf("synth-panic-%02d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic panic propagation fixture %02d", i),
			First:  asOf,
			Last:   asOf,
			Count:  1,
		}
		entries[id] = e
		baseItems[i] = compactItem{e: e, rank: int32(500 - i), flags: compactActive}
	}
	st := &store.State{ActiveDays: []string{asOf}, Entries: entries}
	ws := newWirePoolState(baseItems, len(baseItems))
	for i := range ws.baseTriples {
		ws.baseTriples[i] = wireTriplePending
	}
	fused := &fusedRecallLazy{
		st: st,
		ws: ws,
		wireOpts: WireFoldOptions{
			Now: asOf,
			Reader: func(_ *exitline.ClaimsSource, id string, _ []*entry.Entry, _ settle.ClaimsContext) exitline.ResolvedReading {
				if id == "synth-panic-02" {
					panic(sentinel)
				}
				return exitline.ResolvedReading{}
			},
		},
		intern: newWirePoolInterner(),
	}
	ws.lazy = fused

	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		fused.prefetchPageWindow(context.Background(), 0, len(baseItems), nil, len(baseItems), nil)
	}()
	if recovered != sentinel {
		t.Fatalf("prefetchPageWindow recovered = %v, want %q", recovered, sentinel)
	}
}
