package memsrc

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func makeSynthStandingState(t *testing.T, nStanding int) (*store.State, *exitline.ClaimsSource, *WirePlaceIndex, []string, settle.BoundStringSet) {
	t.Helper()
	const asOf = "2026-12-14"
	known := []string{"orchard-north", "orchard-south", "library-east", "kitchen-west"}
	kpSet := settle.BindKnownProjectSet(known)
	entries := make(map[string]*entry.Entry, nStanding*2+4)

	// Shared hot leaf referenced by multiple containers.
	sharedLeafEv := []entry.Evidence{{
		Source:       entry.SrcAssistant,
		Ref:          "chats/synth-shared-leaf",
		Day:          asOf,
		N:            1,
		Workspace:    "orchard-north",
		Who:          entry.WhoSelf,
		Role:         "user",
		SessionClass: entry.SessionDirectHuman,
		Authority:    entry.AuthDirectSelfStatement,
	}}
	sharedLeafClaims := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "orchard-north"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-shared-leaf", asOf, false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: "orchard-north", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sharedLeafClaims.Observe(obs); err != nil {
		t.Fatal(err)
	}
	sharedLeafClaims.SetSeen(sharedLeafEv)
	sharedLeaf := &entry.Entry{
		ID:       "synth-shared-leaf",
		Facet:    entry.Workflow,
		Kind:     entry.KindRule,
		Grain:    entry.Action,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Text:     "【合成样例】果园共享叶子条目",
		First:    asOf,
		Last:     asOf,
		Count:    3,
		Evidence: sharedLeafEv,
		Claims:   sharedLeafClaims,
	}
	entries[sharedLeaf.ID] = sharedLeaf

	for i := 0; i < nStanding; i++ {
		id := fmt.Sprintf("synth-stand-%02d", i)
		proj := known[i%len(known)]
		ev := []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          fmt.Sprintf("chats/synth-stand-%02d", i),
			Day:          asOf,
			N:            1,
			Workspace:    proj,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		}}
		cl := entry.NewClaims()
		o, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}, Ss: entry.ClaimStated, D: true},
			"", "", fmt.Sprintf("chats/synth-stand-%02d", i), asOf, false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: proj, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Observe(o); err != nil {
			t.Fatal(err)
		}
		cl.SetSeen(ev)

		e := &entry.Entry{
			ID:       id,
			Facet:    entry.Workflow,
			Kind:     entry.KindRule,
			Grain:    entry.Action,
			Status:   entry.Stable,
			Origin:   entry.Behavior,
			Text:     fmt.Sprintf("【合成样例】图书馆整理清单第%02d条：按编号归架", i),
			First:    asOf,
			Last:     asOf,
			Count:    5,
			Evidence: ev,
			Claims:   cl,
		}
		if i%3 == 0 {
			// Turn every 3rd entry into a container with shared hot + cold members.
			e.Grain = entry.Class
			e.Members = []string{sharedLeaf.ID, fmt.Sprintf("cold-leaf-%02d", i)}
			e.MemberSummary = &entry.MemberSummary{
				ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
				ColdClaims: []entry.ColdClaimMember{{
					ID:     fmt.Sprintf("cold-leaf-%02d", i),
					Groups: cl.G,
				}},
			}
		}
		entries[id] = e
	}

	st := &store.State{
		ActiveDays: []string{asOf},
		Entries:    entries,
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "p-on", Name: "orchard-north"},
				{ID: "p-os", Name: "orchard-south"},
				{ID: "p-le", Name: "library-east"},
				{ID: "p-kw", Name: "kitchen-west"},
			},
		},
	}
	exclPlace := settle.Place{System: settle.SystemPersona, Project: "orchard-north"}
	corrLog := []settle.ApplicabilityLogEvent{
		{
			V:         1,
			ID:        "corr-1",
			At:        "2026-12-13",
			Group:     settle.DefaultCorrectionGroupID("synth-stand-01"),
			Type:      settle.ApplicabilityNotHere,
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &exclPlace,
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Ref: "chats/synth-corr-1", Day: "2026-12-13"},
		},
	}
	src := &exitline.ClaimsSource{
		Mode:               exitline.ClaimsReadOn,
		Lookup:             store.EntryLookup(st),
		HotLookup:          store.HotEntryLookup(st),
		CorrectionsLoaded:  true,
		CorrectionsVersion: "v1",
		Corrections:        corrLog,
		CorrectionIndex:    settle.NewApplicabilityCorrectionIndex(corrLog),
		KnownProjects:      known,
		KnownProjectSet:    kpSet,
		MainSpaceNames:     []string{"main"},
		MainSpaceNameSet:   settle.BindMainSpaceNameSet([]string{"main"}),
	}
	placeIdx := BuildWirePlaceIndex(st.Exits.Projects, nil, nil, nil)
	return st, src, placeIdx, known, kpSet
}

func TestStandingWireConcurrentMatchesSerialByteForByteAndAudit(t *testing.T) {
	// Intentionally does not call t.Parallel() because it toggles GOMAXPROCS.
	prevProcs := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prevProcs)

	const asOf = "2026-12-14"
	st, src, placeIdx, known, kpSet := makeSynthStandingState(t, 24)

	standing := make([]item, 0, 25)
	for i := 0; i < 24; i++ {
		id := fmt.Sprintf("synth-stand-%02d", i)
		e := st.Entries[id]
		standing = append(standing, item{e: e, standing: true, rank: 800 - i, last: asOf})
	}
	// Include one synthetic item with no backing to exercise NoBacking audit merge.
	standing = append(standing, item{x: &Entry{ID: "synth-nobacking", Status: "active", Standing: true}, standing: true, rank: 100})

	runEval := func(procs int) ([]byte, WireApplicabilityAudit) {
		runtime.GOMAXPROCS(procs)
		rc := exitline.NewContainerClaimsReadCache(128)
		defer rc.Clear()
		srcCopy := *src
		srcCopy.ReadCache = rc
		opts := WireFoldOptions{
			Now:           asOf,
			HubReincluded: true,
			Base: WireReadingBase{
				KnownProjects:    known,
				KnownProjectSet:  kpSet,
				MainSpaceNames:   []string{"main"},
				MainSpaceNameSet: settle.BindMainSpaceNameSet([]string{"main"}),
			},
			Source:      &srcCopy,
			UnifiedLine: true,
			PlaceIndex:  placeIdx,
		}
		ws := newWirePoolState(nil, 0)
		intern := newWirePoolInterner()
		seen := make(map[string]int, len(standing))
		personCold := wirePersonColdLookup{st: st}
		defer personCold.close()
		evalStandingWireItems(st, standing, seen, opts, ws, intern, &personCold)
		ws.finish()

		outEntries := make([]Entry, 0, len(standing))
		for _, it := range standing {
			ent := Entry{ID: it.id(), Text: it.id(), Standing: true, Status: "active"}
			if applied, keep := applyWirePoolState(ent, ws, true); keep {
				outEntries = append(outEntries, applied)
			}
		}
		raw, err := json.Marshal(outEntries)
		if err != nil {
			t.Fatal(err)
		}
		return raw, ws.audit.Clone()
	}

	serialJSON, serialAudit := runEval(1)
	concJSON, concAudit := runEval(max(4, prevProcs))

	if string(concJSON) != string(serialJSON) {
		t.Fatalf("concurrent standing JSON differs from serial:\nconc:   %s\nserial: %s", concJSON, serialJSON)
	}
	if !reflect.DeepEqual(concAudit, serialAudit) {
		t.Fatalf("concurrent WireAudit differs from serial:\nconc:   %+v\nserial: %+v", concAudit, serialAudit)
	}
	if serialAudit.Evaluated == 0 || serialAudit.NoBacking != 1 {
		t.Fatalf("unexpected audit counts: %+v", serialAudit)
	}
}

func TestEvalStandingWireItemsWorkerPanicPropagates(t *testing.T) {
	// Intentionally does not call t.Parallel() because it ensures GOMAXPROCS >= 2.
	prevProcs := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	defer runtime.GOMAXPROCS(prevProcs)

	const asOf = "2026-12-14"
	const sentinel = "synthetic standing worker panic"
	st, src, placeIdx, known, kpSet := makeSynthStandingState(t, 8)
	standing := make([]item, 0, 8)
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("synth-stand-%02d", i)
		standing = append(standing, item{e: st.Entries[id], standing: true, rank: 800 - i, last: asOf})
	}
	opts := WireFoldOptions{
		Now:           asOf,
		HubReincluded: true,
		Base:          WireReadingBase{KnownProjects: known, KnownProjectSet: kpSet},
		Source:        src,
		UnifiedLine:   true,
		PlaceIndex:    placeIdx,
		Reader: func(_ *exitline.ClaimsSource, id string, _ []*entry.Entry, _ settle.ClaimsContext) exitline.ResolvedReading {
			if id == "synth-stand-03" {
				panic(sentinel)
			}
			return exitline.ResolvedReading{}
		},
	}
	ws := newWirePoolState(nil, 0)
	intern := newWirePoolInterner()
	seen := make(map[string]int, len(standing))

	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		evalStandingWireItemsWithOptions(st, standing, seen, opts, ws, intern, nil, true)
	}()
	if recovered != sentinel {
		t.Fatalf("evalStandingWireItems recovered = %v, want %q", recovered, sentinel)
	}
}

func TestFusedRecallLazy_CommitPhasePanicUnderLockDoesNotDeadlock(t *testing.T) {
	// Intentionally does not call t.Parallel() because it ensures GOMAXPROCS >= 2.
	prevProcs := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	defer runtime.GOMAXPROCS(prevProcs)

	const asOf = "2026-12-14"
	const sentinel = "synthetic locked commit panic"
	baseItems := make([]compactItem, 8)
	entries := make(map[string]*entry.Entry, 8)
	for i := range baseItems {
		id := fmt.Sprintf("synth-lock-panic-%02d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("【合成样例】仓库盘点锁内异常样例 %02d", i),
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
			Reader: func(_ *exitline.ClaimsSource, _ string, _ []*entry.Entry, _ settle.ClaimsContext) exitline.ResolvedReading {
				return exitline.ResolvedReading{}
			},
		},
		intern: newWirePoolInterner(),
		testOnCommitLocked: func(slotIdx int) {
			if slotIdx == 2 {
				panic(sentinel)
			}
		},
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
		t.Fatalf("prefetchPageWindow locked commit panic recovered = %v, want %q", recovered, sentinel)
	}
	// Verify f.mu was released via defer so subsequent lock acquisitions never hang.
	_ = fused.isSlotPending(0)
}

func TestSharedClaimsReadCacheAcrossPoolBuildAndConcurrentRace(t *testing.T) {
	ClearPagePoolCache()
	defer ClearPagePoolCache()

	const asOf = "2026-12-14"
	st, src, placeIdx, known, kpSet := makeSynthStandingState(t, 12)

	rc := exitline.NewContainerClaimsReadCache(128)
	srcCopy := *src
	srcCopy.ReadCache = rc

	params := Params{
		Contribution:      "memory.entries",
		Limit:             200,
		ResidentBytes:     30720,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      &srcCopy,
		WireApplicability: true,
		WireHubReincluded: true,
		WirePlaceIndex:    placeIdx,
		WireBase: WireReadingBase{
			KnownProjects:    known,
			KnownProjectSet:  kpSet,
			MainSpaceNames:   []string{"main"},
			MainSpaceNameSet: settle.BindMainSpaceNameSet([]string{"main"}),
		},
		WireSource:    &srcCopy,
		WireReaderKey: "on|v1",
	}

	sum := &profile.Summary{
		Version:     profile.CurrentVersion,
		Day:         asOf,
		SourceCount: 1,
		Sections: []profile.Section{{
			Facet:       entry.Workflow,
			Group:       "smooth",
			SourceCount: 1,
			Points: []profile.Point{{
				ID:   "synth-stand-00",
				Text: "【合成样例】图书馆整理汇总：按编号归架",
				Last: asOf,
			}},
		}},
	}

	res1, counts1, err := HubPageWithContext(context.Background(), st, sum, nil, params)
	if err != nil {
		t.Fatalf("HubPageWithContext failed: %v", err)
	}
	rLen, _ := rc.Len()
	mLen, _ := rc.MemberStats()
	if rLen == 0 || mLen == 0 {
		t.Fatalf("expected caller's ClaimsReadCache to be shared and populated during pool build, got readings=%d members=%d", rLen, mLen)
	}
	// Caller Clear immediately reclaims all transient entries.
	rc.Clear()
	if r2, f2 := rc.Len(); r2 != 0 || f2 != 0 {
		t.Fatalf("expected rc.Clear() to release all readings/folds, got %d/%d", r2, f2)
	}
	if m2, b2 := rc.MemberStats(); m2 != 0 || b2 != 0 {
		t.Fatalf("expected rc.Clear() to release member cache, got %d/%d", m2, b2)
	}

	// Concurrent HubPageWithContext calls sharing the built pool must be -race clean and deterministic.
	wantBytes, err := json.Marshal(res1)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gotRes, gotCounts, err := HubPageWithContext(context.Background(), st, sum, nil, params)
			if err != nil {
				t.Errorf("concurrent HubPageWithContext error: %v", err)
				return
			}
			gotBytes, err := json.Marshal(gotRes)
			if err != nil {
				t.Errorf("marshal error: %v", err)
				return
			}
			if string(gotBytes) != string(wantBytes) {
				t.Errorf("concurrent page JSON mismatch")
			}
			if gotCounts.Entries != counts1.Entries {
				t.Errorf("concurrent counts mismatch: %d vs %d", gotCounts.Entries, counts1.Entries)
			}
		}()
	}
	wg.Wait()
}
