package memsrc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestIsSyntheticCarrierIDBoundaries(t *testing.T) {
	synthetic := []string{
		"ov:0123456789",
		"ov:pattern:alpha",
		"ov:guardrail:beta",
		"ov:profile:gamma",
		"profile:overview",
		"profile:workflow",
		"profile:cat:health",
		"portrait:overview",
		"portrait:claim:c1",
		"person:p-synth",
		"person:portrait:p-synth",
		"ledger:rule-1",
	}
	for _, id := range synthetic {
		if !store.IsSyntheticCarrierID(id) {
			t.Errorf("IsSyntheticCarrierID(%q) = false, want true", id)
		}
	}

	native := []string{
		"",
		"i-0123456789",
		"e-synth-01",
		"pt-act-1",
		"pt-cls-1",
		"lr-0123456789",
		"lg-0123456789",
		"lp-0123456789",
		"synth-leaf-01",
		"overview-note-1",
	}
	for _, id := range native {
		if store.IsSyntheticCarrierID(id) {
			t.Errorf("IsSyntheticCarrierID(%q) = true, want false", id)
		}
	}
}

// TestProfileItemsSinglePassZeroSyntheticColdLookupAndParity verifies:
//  1. A cold HubPageWith build invokes profileItems at most once (buildStandingItems
//     reuses poolBase profile IDs instead of running profileItems a second time).
//  2. Unmapped ov:* synthetic IDs in profile.Summary never trigger cold lookups.
//  3. Mapped ov:* points backed by hot containers with ColdClaimsReady resolve
//     cold members strictly in memory with zero cold scans and zero cold lookups.
//  4. Genuine cold native entry IDs in profile.Summary still resolve from cold
//     storage, and emitted page output is 100% byte-for-byte identical to the
//     legacy unindexed cold-lookup path.
func TestProfileItemsSinglePassZeroSyntheticColdLookupAndParity(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)

	dir := t.TempDir()
	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	makeLeaf := func(id string, status entry.Status, day, text, validTo string) *entry.Entry {
		ev := []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/" + id,
			Day:          day,
			N:            1,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		}}
		cl := entry.NewClaims()
		var ct *entry.ClaimTime
		if validTo != "" {
			ct = &entry.ClaimTime{U: validTo}
		}
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Ss: entry.ClaimDefaulted, T: ct},
			"", "", "chats/"+id, day, false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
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
			Status:   status,
			Origin:   entry.Behavior,
			Text:     text,
			First:    day,
			Last:     day,
			Count:    2,
			Evidence: ev,
			Claims:   cl,
		}
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}
	st.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{{ID: "proj-orchard", Name: "project-orchard"}},
	}

	// Cold leaves belonging to ready hot containers:
	// - goodCold1, goodCold2 are live & allowed;
	// - expiredCold is expired before asOf so any ov:* point backed by it must drop;
	// - mergedCold is merged into goodCold1 (non-live, must be skipped);
	// - nativeColdPoint is a genuine cold native entry referenced directly in profile.Summary.
	goodCold1 := makeLeaf("synth-prof-cold-ok-1", entry.Dormant, oldDay, "Synthetic cold leaf ok one", "")
	goodCold2 := makeLeaf("synth-prof-cold-ok-2", entry.Dormant, oldDay, "Synthetic cold leaf ok two", "")
	expiredCold := makeLeaf("synth-prof-cold-exp-1", entry.Dormant, oldDay, "Synthetic expired cold leaf", "2026-10-01")
	mergedCold := &entry.Entry{
		ID: "synth-prof-cold-merged-1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Retired, MergedInto: goodCold1.ID, Text: "Synthetic merged cold leaf",
		First: oldDay, Last: oldDay, Count: 1,
	}
	nativeColdPoint := makeLeaf("synth-prof-cold-native-1", entry.Dormant, oldDay, "Synthetic genuine cold native profile leaf", "")

	hotStandalone := makeLeaf("synth-prof-hot-stand-1", entry.Stable, asOf, "Synthetic standing hot rule for profile test", "")
	hotStandalone.Pinned = true

	hotContainerOK := &entry.Entry{
		ID: "synth-prof-cont-ok", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic container with live cold members",
		Members: []string{goodCold1.ID, goodCold2.ID, mergedCold.ID, "synth-prof-dangling"},
		First:   oldDay, Last: asOf, Count: 3,
	}
	hotContainerMixed := &entry.Entry{
		ID: "synth-prof-cont-mixed", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic container with one expired cold member",
		Members: []string{goodCold1.ID, expiredCold.ID},
		First:   oldDay, Last: asOf, Count: 3,
	}

	for _, e := range []*entry.Entry{
		goodCold1, goodCold2, expiredCold, mergedCold, nativeColdPoint,
		hotStandalone, hotContainerOK, hotContainerMixed,
	} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Build overview extras with expanded CoveredIDs (hot container + cold members,
	// mirroring overview.expandedCoveredIDs).
	extras := []Extra{
		{
			Entry: Entry{
				ID:     "ov:pattern:ok-shared",
				Facet:  string(entry.Workflow),
				Text:   "Synthetic overview pattern backed by healthy container",
				Status: "active",
				Rank:   920,
			},
			Last:       asOf,
			Score:      80,
			Kind:       entry.KindUnderstanding,
			CoveredIDs: []string{hotContainerOK.ID, goodCold1.ID, goodCold2.ID, mergedCold.ID, "synth-prof-dangling"},
			Evidence:   []string{hotContainerOK.ID},
		},
		{
			Entry: Entry{
				ID:     "ov:pattern:expired-member",
				Facet:  string(entry.Workflow),
				Text:   "Synthetic overview pattern with expired cold member",
				Status: "active",
				Rank:   910,
			},
			Last:       asOf,
			Score:      75,
			Kind:       entry.KindUnderstanding,
			CoveredIDs: []string{hotContainerMixed.ID, goodCold1.ID, expiredCold.ID},
			Evidence:   []string{hotContainerMixed.ID},
		},
	}

	// Build profile.Summary combining:
	// - active ov:* points (mapped via extras, including duplicate IDs across sections),
	// - active ov:* point whose cold member expired (must drop),
	// - 35 stale unmapped ov:* synthetic IDs (absent from hot & extras; must trigger 0 cold lookups),
	// - 1 genuine cold native entry ID (must still resolve from cold tier),
	// - 1 hot native entry ID.
	workflowPoints := []profile.Point{
		{ID: "ov:ok-shared", Text: "Keep deterministic build checks repeatable", Last: asOf, Pattern: true},
		{ID: "ov:expired-member", Text: "Legacy rule whose cold backing expired", Last: asOf, Pattern: true},
		{ID: nativeColdPoint.ID, Text: "Genuine cold native preference stays traceable", Last: oldDay},
		{ID: hotStandalone.ID, Text: "Hot standing preference stays traceable", Last: asOf},
	}
	for i := 0; i < 35; i++ {
		workflowPoints = append(workflowPoints, profile.Point{
			ID:      fmt.Sprintf("ov:stale-synth-%03d", i),
			Text:    fmt.Sprintf("Stale retired synthetic overview point %03d", i),
			Last:    oldDay,
			Pattern: true,
		})
	}
	sum := &profile.Summary{
		Version:     profile.CurrentVersion,
		GeneratedAt: asOf + "T00:00:00Z",
		Day:         asOf,
		Mode:        profile.ModeDeterministic,
		SourceCount: len(workflowPoints) + 2,
		Overview:    "Synthetic cached overview prose.",
		Sections: []profile.Section{
			{
				Facet:       entry.Workflow,
				Group:       "smooth",
				Summary:     "Synthetic cached workflow summary.",
				Points:      workflowPoints,
				SourceCount: len(workflowPoints),
			},
			{
				Facet: entry.Judgement,
				Group: "smooth",
				Points: []profile.Point{
					// Duplicate ov:ok-shared + stale ov:* in a second section to verify pointCache memoization.
					{ID: "ov:ok-shared", Text: "Repeated healthy overview point in judgement", Last: asOf, Pattern: true},
					{ID: "ov:stale-synth-000", Text: "Repeated stale synthetic point", Last: oldDay, Pattern: true},
				},
				SourceCount: 2,
			},
		},
	}

	readyStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readyStore.Close() }()

	legacyStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = legacyStore.Close() }()
	// Strip ColdClaimsVersion on legacyStore so it represents the unoptimized
	// direct cold-lookup reference path.
	for _, e := range legacyStore.S.Entries {
		if e.MemberSummary != nil {
			e.MemberSummary.ColdClaimsVersion = 0
			e.MemberSummary.ColdClaims = nil
		}
	}

	// Verify retier actually moved the cold entries off hot heap.
	for _, cid := range []string{goodCold1.ID, goodCold2.ID, expiredCold.ID, nativeColdPoint.ID} {
		if readyStore.S.Entries[cid] != nil {
			t.Fatalf("expected %s to be tiered to cold, still hot", cid)
		}
	}
	if !readyStore.S.Entries[hotContainerOK.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected readyStore hotContainerOK to have ColdClaimsReady()==true")
	}

	var (
		readyScans   atomic.Int64
		lookupMu     sync.Mutex
		readyLookups []string
		profileCalls atomic.Int64
	)
	readyStore.S.ColdScanHook = func() { readyScans.Add(1) }
	readyStore.S.ColdLookupHook = func(id string) {
		lookupMu.Lock()
		readyLookups = append(readyLookups, id)
		lookupMu.Unlock()
	}

	makeParams := func(stState *store.State) Params {
		src := &exitline.ClaimsSource{
			Mode:              exitline.ClaimsReadOn,
			Lookup:            store.EntryLookup(stState),
			HotLookup:         store.HotEntryLookup(stState),
			CorrectionsLoaded: true,
			KnownProjects:     []string{"project-orchard"},
			KnownProjectSet:   settle.BindKnownProjectSet([]string{"project-orchard"}),
		}
		return Params{
			Contribution:      "enkeep",
			Limit:             100,
			ResidentBytes:     ApplicabilityMaxResidentBytes,
			AsOfDay:           asOf,
			StandingProfile:   StandingProfileApplicability,
			UnifiedLine:       true,
			ClaimsSource:      src,
			WireApplicability: true,
			WireHubReincluded: true,
			WireSource:        src,
			WirePlaceIndex:    BuildWirePlaceIndex(stState.Exits.Projects, nil, nil, nil),
			WireBase: WireReadingBase{
				KnownProjects:   []string{"project-orchard"},
				KnownProjectSet: settle.BindKnownProjectSet([]string{"project-orchard"}),
			},
		}
	}

	ClearPagePoolCache()
	restoreProfileHook := setTestProfileItemsHook(func() { profileCalls.Add(1) })
	readyRes, readyCounts, err := HubPageWith(readyStore.S, sum, extras, makeParams(readyStore.S))
	restoreProfileHook()
	if err != nil {
		t.Fatalf("ready HubPageWith: %v", err)
	}

	// Hard assertion 1: profileItems must execute at most once during poolBase + poolRoomView build.
	if got := profileCalls.Load(); got != 1 {
		t.Fatalf("single HubPageWith cold build invoked profileItems %d times, want 1", got)
	}
	// Hard assertion 2: zero cold segment full scans.
	if got := readyScans.Load(); got != 0 {
		t.Fatalf("readyStore triggered %d ColdScanHook calls, want 0", got)
	}
	// Hard assertion 3: zero cold lookups for any ov:* synthetic ID or any ready container's cold members.
	forbiddenCold := map[string]bool{
		goodCold1.ID:          true,
		goodCold2.ID:          true,
		expiredCold.ID:        true,
		mergedCold.ID:         true,
		"synth-prof-dangling": true,
	}
	sawNativeCold := false
	for _, id := range readyLookups {
		if strings.HasPrefix(id, "ov:") || store.IsSyntheticCarrierID(id) {
			t.Fatalf("synthetic carrier ID %q triggered ColdLookupHook; want 0 synthetic cold lookups", id)
		}
		if forbiddenCold[id] {
			t.Fatalf("ready container cold member %q triggered ColdLookupHook; want 0 cold lookups via ColdClaimsReady", id)
		}
		if id == nativeColdPoint.ID {
			sawNativeCold = true
		}
	}
	if !sawNativeCold {
		t.Fatalf("expected genuine cold native point %q to be resolved from cold tier, lookups=%v", nativeColdPoint.ID, readyLookups)
	}

	// Hard assertion 4: 100% byte-for-byte parity with legacy direct-cold-lookup path.
	ClearPagePoolCache()
	legacyRes, legacyCounts, err := HubPageWith(legacyStore.S, sum, extras, makeParams(legacyStore.S))
	if err != nil {
		t.Fatalf("legacy HubPageWith: %v", err)
	}
	readyJSON, _ := json.Marshal(readyRes)
	legacyJSON, _ := json.Marshal(legacyRes)
	if !bytes.Equal(readyJSON, legacyJSON) {
		t.Fatalf("ready vs legacy HubPageWith JSON mismatch:\nready:  %s\nlegacy: %s", readyJSON, legacyJSON)
	}
	if readyCounts.Entries != legacyCounts.Entries || readyCounts.Standing != legacyCounts.Standing {
		t.Fatalf("counts mismatch: ready=%+v legacy=%+v", readyCounts, legacyCounts)
	}

	// Confirm the rebuilt profile:workflow entry kept healthy + genuine cold native points
	// and omitted expired-member + stale ov:* points.
	foundProfileWorkflow := false
	for _, ent := range readyRes.Entries {
		if ent.ID != "profile:workflow" {
			continue
		}
		foundProfileWorkflow = true
		if !strings.Contains(ent.Text, "Keep deterministic build checks repeatable") {
			t.Fatalf("profile:workflow missing healthy ov:* point: %q", ent.Text)
		}
		if !strings.Contains(ent.Text, "Genuine cold native preference stays traceable") {
			t.Fatalf("profile:workflow missing genuine cold native point: %q", ent.Text)
		}
		if strings.Contains(ent.Text, "Legacy rule whose cold backing expired") {
			t.Fatalf("profile:workflow leaked expired-member ov:* point: %q", ent.Text)
		}
		if strings.Contains(ent.Text, "Stale retired synthetic overview point") {
			t.Fatalf("profile:workflow leaked stale unmapped ov:* point: %q", ent.Text)
		}
	}
	if !foundProfileWorkflow {
		t.Fatalf("expected profile:workflow entry in result, got %d entries", len(readyRes.Entries))
	}
}

// TestCheckSynthesisSourcesRealRetierBoundaryParity verifies end-to-end on a
// synthetic store.Retier cold fixture (with RefID != ID merged chains, Dead cold
// members, mutual CycleRef cold containers, HotRefID merges into hot entries,
// and dangling members) that CheckSynthesisSources via ready ColdClaims +
// shared SynthesisEvalCache matches HotLookup==nil direct lookup on every
// (ok, reason, audit) across cross-call reuse.
func TestCheckSynthesisSourcesRealRetierBoundaryParity(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	makeLeaf := func(id string, status entry.Status, mergedInto, validTo string) *entry.Entry {
		ev := []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/" + id,
			Day:          oldDay,
			N:            1,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		}}
		cl := entry.NewClaims()
		var ct *entry.ClaimTime
		if validTo != "" {
			ct = &entry.ClaimTime{U: validTo}
		}
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Ss: entry.ClaimDefaulted, T: ct},
			"", "", "chats/"+id, oldDay, false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Observe(obs); err != nil {
			t.Fatal(err)
		}
		cl.SetSeen(ev)
		return &entry.Entry{
			ID:         id,
			Facet:      entry.Workflow,
			Kind:       entry.KindRule,
			Grain:      entry.Action,
			Status:     status,
			Origin:     entry.Behavior,
			MergedInto: mergedInto,
			Text:       "Synthetic real-retier boundary entry " + id,
			First:      oldDay,
			Last:       oldDay,
			Count:      2,
			Evidence:   ev,
			Claims:     cl,
		}
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}

	hotTarget := makeLeaf("synth-rt-hot-target", entry.Stable, "", "")
	hotTarget.Last = asOf
	coldLive := makeLeaf("synth-rt-cold-live", entry.Dormant, "", "")
	coldExpired := makeLeaf("synth-rt-cold-expired", entry.Dormant, "", "2026-10-01")
	coldDead := makeLeaf("synth-rt-cold-dead", entry.Retired, "", "")
	coldMergedCold := makeLeaf("synth-rt-cold-merged-cold", entry.Retired, coldLive.ID, "")
	coldMergedHot := makeLeaf("synth-rt-cold-merged-hot", entry.Retired, hotTarget.ID, "")
	coldCycleA := &entry.Entry{
		ID: "synth-rt-cycle-a", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Dormant, Origin: entry.Behavior, Text: "Synthetic cycle container A",
		Members: []string{"synth-rt-cycle-b", coldLive.ID}, First: oldDay, Last: oldDay, Count: 2,
	}
	coldCycleB := &entry.Entry{
		ID: "synth-rt-cycle-b", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Dormant, Origin: entry.Behavior, Text: "Synthetic cycle container B",
		Members: []string{"synth-rt-cycle-a"}, First: oldDay, Last: oldDay, Count: 2,
	}
	hotCont := &entry.Entry{
		ID: "synth-rt-hot-cont", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic ready boundary container",
		Members: []string{
			coldLive.ID, coldDead.ID, coldMergedCold.ID, coldMergedHot.ID,
			coldCycleA.ID, coldCycleB.ID, "synth-rt-dangling",
		},
		First: oldDay, Last: asOf, Count: 3,
	}
	hotContExp := &entry.Entry{
		ID: "synth-rt-hot-cont-exp", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic ready expired container",
		Members: []string{coldLive.ID, coldExpired.ID},
		First:   oldDay, Last: asOf, Count: 3,
	}

	for _, e := range []*entry.Entry{
		hotTarget, coldLive, coldExpired, coldDead, coldMergedCold, coldMergedHot,
		coldCycleA, coldCycleB, hotCont, hotContExp,
	} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()

	if !reopened.S.Entries[hotCont.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected hotCont to have ColdClaimsReady()==true after Retier")
	}

	readySrc := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(reopened.S),
		HotLookup:         store.HotEntryLookup(reopened.S),
		CorrectionsLoaded: true,
	}
	directSrc := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(reopened.S),
		HotLookup:         nil,
		CorrectionsLoaded: true,
	}

	specs := []exitline.SynthesisSourceSpec{
		{ItemID: "ov:rt-cont-ok", SourceIDs: []string{hotCont.ID, coldLive.ID, coldDead.ID, coldMergedCold.ID, coldMergedHot.ID, coldCycleA.ID, coldCycleB.ID, "synth-rt-dangling"}},
		{ItemID: "ov:rt-cont-exp", SourceIDs: []string{hotContExp.ID, coldLive.ID, coldExpired.ID}},
		{ItemID: "ov:rt-solo-live", SourceIDs: []string{coldLive.ID}},
		{ItemID: "ov:rt-solo-exp", SourceIDs: []string{coldExpired.ID}},
		{ItemID: "ov:rt-solo-dead", SourceIDs: []string{coldDead.ID}},
		{ItemID: "ov:rt-solo-merged-cold", SourceIDs: []string{coldMergedCold.ID}},
		{ItemID: "ov:rt-solo-merged-hot", SourceIDs: []string{coldMergedHot.ID}},
		{ItemID: "ov:rt-solo-cycle-a", SourceIDs: []string{coldCycleA.ID}},
		{ItemID: "ov:rt-solo-cycle-b", SourceIDs: []string{coldCycleB.ID}},
		{ItemID: "ov:rt-solo-dangling", SourceIDs: []string{"synth-rt-dangling"}},
	}

	sharedCache := exitline.NewSynthesisEvalCache()
	var readyAudit, directAudit exitline.SynthesisFilterAudit
	for _, sp := range specs {
		rSpec := sp
		rSpec.Cache = sharedCache
		rOK, rReason := exitline.CheckSynthesisSources(readySrc, settle.ClaimsContext{}, asOf, rSpec, &readyAudit)
		dOK, dReason := exitline.CheckSynthesisSources(directSrc, settle.ClaimsContext{}, asOf, sp, &directAudit)
		if rOK != dOK || rReason != dReason {
			t.Fatalf("spec=%s: ready=(%v,%q) != direct=(%v,%q)", sp.ItemID, rOK, rReason, dOK, dReason)
		}
	}
	if !reflect.DeepEqual(readyAudit, directAudit) {
		t.Fatalf("real-Retier SynthesisFilterAudit mismatch:\nready:  %+v\ndirect: %+v", readyAudit, directAudit)
	}
}
