package exitline

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestEntryAllowedInSynthesisUsesCheckFoldNoSendWithoutFoldCache(t *testing.T) {
	rc := NewClaimsReadCache(64)
	defer rc.Clear()

	// 1. Live unrestricted entry -> allowed, populates readings cache only (zero fold cache entries).
	eLive := &entry.Entry{
		ID:     "synth-s-live",
		Text:   "Keep weekly status notes brief",
		Facet:  entry.Workflow,
		Kind:   entry.KindRule,
		Grain:  entry.Action,
		Origin: entry.Behavior,
		Status: entry.Stable,
		First:  "2026-12-01",
		Last:   "2026-12-10",
		Count:  1,
	}
	src := &ClaimsSource{
		Mode:      ClaimsReadOn,
		ReadCache: rc,
	}
	ok, reason := EntryAllowedInSynthesis(src, eLive, settle.ClaimsContext{}, "2026-12-15")
	if !ok || reason != "" {
		t.Fatalf("live entry = (%v, %q), want (true, \"\")", ok, reason)
	}
	readings, folds := rc.Len()
	if readings == 0 || folds != 0 {
		t.Fatalf("ReadCache after EntryAllowedInSynthesis: readings=%d folds=%d, want readings>0 folds=0", readings, folds)
	}

	// 2. Entry excluded everywhere -> blocked with FoldNoSendExcludedEverywhere.
	eExclAll := &entry.Entry{
		ID:     "synth-s-excl-all",
		Text:   "Synthetic globally excluded preference",
		Facet:  entry.Workflow,
		Kind:   entry.KindRule,
		Grain:  entry.Action,
		Origin: entry.Behavior,
		Status: entry.Stable,
		First:  "2026-12-01",
		Last:   "2026-12-10",
		Count:  1,
	}
	exclAllEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-11T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     eExclAll.ID,
		Dimension: settle.CorrectionDimensionPlace,
		All:       true,
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-ea-1", Day: "2026-12-11", N: 1},
	})
	srcExclAll := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Corrections:       []settle.ApplicabilityLogEvent{exclAllEv},
		CorrectionsLoaded: true,
	}
	ok, reason = EntryAllowedInSynthesis(srcExclAll, eExclAll, settle.ClaimsContext{}, "2026-12-15")
	if ok || reason != settle.FoldNoSendExcludedEverywhere {
		t.Fatalf("excluded-everywhere entry = (%v, %q), want (false, %q)", ok, reason, settle.FoldNoSendExcludedEverywhere)
	}

	// 3. Entry with >32 user exclusions -> blocked with FoldNoSendUserExclusionsOver32.
	eOver32 := &entry.Entry{
		ID:     "synth-s-over32",
		Text:   "Synthetic over-32 exclusions rule",
		Facet:  entry.Workflow,
		Kind:   entry.KindRule,
		Grain:  entry.Action,
		Origin: entry.Behavior,
		Status: entry.Stable,
		First:  "2026-12-01",
		Last:   "2026-12-10",
		Count:  1,
	}
	over32 := make([]settle.ApplicabilityLogEvent, 0, 33)
	for i := 0; i < 33; i++ {
		p := settle.Place{System: settle.SystemPersona, Project: fmt.Sprintf("project-synth-%02d", i)}
		over32 = append(over32, settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        fmt.Sprintf("2026-12-11T00:%02d:00Z", i),
			Type:      settle.ApplicabilityNotHere,
			Group:     eOver32.ID,
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &p,
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: fmt.Sprintf("chats/synth-u33-%02d", i), Day: "2026-12-11", N: i + 1},
		}))
	}
	srcOver32 := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Corrections:       over32,
		CorrectionsLoaded: true,
	}
	ok, reason = EntryAllowedInSynthesis(srcOver32, eOver32, settle.ClaimsContext{}, "2026-12-15")
	if ok || reason != settle.FoldNoSendUserExclusionsOver32 {
		t.Fatalf("over-32 exclusions entry = (%v, %q), want (false, %q)", ok, reason, settle.FoldNoSendUserExclusionsOver32)
	}
}

func TestColdClaimMemberAllowedInSynthesis_UnstatedPersonFactParity(t *testing.T) {
	// Unstated core-profile leaf entry (no Claims groups, no Evidence, PersonFact=true)
	// vs its ColdClaimMember projection must produce identical synthesis decisions
	// across no-correction, partial place-exclusion, and global exclusion cases.
	hotLeaf := &entry.Entry{
		ID:          "synth-pf-leaf",
		Text:        "Synthetic core profile leaf note",
		Facet:       entry.Persona,
		Grain:       entry.Action,
		MemoryClass: entry.ClassCoreProfile,
		Origin:      entry.Behavior,
		Status:      entry.Stable,
		First:       "2026-12-01",
		Last:        "2026-12-10",
		Count:       1,
	}
	coldLeaf := &entry.ColdClaimMember{
		ID:         hotLeaf.ID,
		PersonFact: true,
	}

	// Non-person unstated leaf for contrast.
	hotPlain := &entry.Entry{
		ID:     "synth-plain-leaf",
		Text:   "Synthetic workflow leaf note",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Origin: entry.Behavior,
		Status: entry.Stable,
		First:  "2026-12-01",
		Last:   "2026-12-10",
		Count:  1,
	}
	coldPlain := &entry.ColdClaimMember{
		ID:         hotPlain.ID,
		PersonFact: false,
	}

	makePlaceNotHere := func(groupID string) settle.ApplicabilityLogEvent {
		return settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-11T00:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     groupID,
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-pf-1", Day: "2026-12-11", N: 1},
		})
	}
	makeAllNotHere := func(groupID string) settle.ApplicabilityLogEvent {
		return settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-11T00:01:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     groupID,
			Dimension: settle.CorrectionDimensionPlace,
			All:       true,
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-pf-2", Day: "2026-12-11", N: 1},
		})
	}

	cases := []struct {
		name  string
		hot   *entry.Entry
		cold  *entry.ColdClaimMember
		corrs []settle.ApplicabilityLogEvent
	}{
		{name: "person_fact_clean", hot: hotLeaf, cold: coldLeaf},
		{name: "person_fact_partial_place_excl", hot: hotLeaf, cold: coldLeaf, corrs: []settle.ApplicabilityLogEvent{makePlaceNotHere(hotLeaf.ID)}},
		{name: "person_fact_all_excl", hot: hotLeaf, cold: coldLeaf, corrs: []settle.ApplicabilityLogEvent{makeAllNotHere(hotLeaf.ID)}},
		{name: "plain_clean", hot: hotPlain, cold: coldPlain},
		{name: "plain_partial_place_excl", hot: hotPlain, cold: coldPlain, corrs: []settle.ApplicabilityLogEvent{makePlaceNotHere(hotPlain.ID)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &ClaimsSource{
				Mode:              ClaimsReadOn,
				Corrections:       tc.corrs,
				CorrectionIndex:   settle.NewApplicabilityCorrectionIndex(tc.corrs),
				CorrectionsLoaded: true,
				KnownProjects:     []string{"project-orchard"},
			}
			hotOK, hotReason := EntryAllowedInSynthesis(src, tc.hot, settle.ClaimsContext{}, "2026-12-15")
			coldOK, coldReason := ColdClaimMemberAllowedInSynthesis(src, tc.cold, settle.ClaimsContext{}, "2026-12-15")
			if coldOK != hotOK || coldReason != hotReason {
				t.Fatalf("%s: ColdClaimMemberAllowedInSynthesis=(%v,%q) != EntryAllowedInSynthesis=(%v,%q)",
					tc.name, coldOK, coldReason, hotOK, hotReason)
			}
		})
	}

	// Verify the underlying synthetic unstated group actually carries PersonFact=true
	// (base place unlimited) for the cold person-fact leaf.
	member, ok := settle.BuildColdClaimMemberWithHotLookup(coldLeaf, nil, nil, nil, entry.ClaimBirthChannel)
	if !ok {
		t.Fatal("expected BuildColdClaimMemberWithHotLookup to succeed")
	}
	reading := settle.ReadClaimsMembers([]settle.ClaimsMember{member}, settle.ClaimsContext{ID: coldLeaf.ID, PersonFact: coldLeaf.PersonFact})
	if len(reading.Groups) != 1 || !reading.Groups[0].Input.PersonFact || reading.Groups[0].App.Place.Value != settle.TriUnlimited {
		t.Fatalf("expected unstated person-fact cold leaf to produce PersonFact=true unlimited place, got %+v", reading.Groups)
	}
}

// TestSynthesisEvalCacheOnlyCachesContextIndependentDecisions verifies that
// CheckSynthesisSources never writes container-projection-dependent decisions
// (Dead, CycleRef, RefID != ID, HotRefID, coldCovered, or ColdClaims entries)
// into cross-call SynthesisEvalCache, and that ready-container (HotLookup != nil)
// evaluation matches direct Lookup (HotLookup == nil) on (ok, reason, audit)
// across all boundary shapes and cross-call cache reuse orders.
func TestSynthesisEvalCacheOnlyCachesContextIndependentDecisions(t *testing.T) {
	const asOf = "2026-12-15"
	const oldDay = "2026-08-05"

	makeEntry := func(id string, status entry.Status, mergedInto, validTo string) *entry.Entry {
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
			Text:       "Synthetic synthesis parity entry " + id,
			First:      oldDay,
			Last:       oldDay,
			Count:      2,
			Evidence:   ev,
			Claims:     cl,
		}
	}

	hotTarget := makeEntry("synth-se-hot-target", entry.Stable, "", "")
	hotDeadTarget := makeEntry("synth-se-hot-dead", entry.Retired, "", "")
	coldLive := makeEntry("synth-se-cold-live", entry.Dormant, "", "")
	coldExpired := makeEntry("synth-se-cold-expired", entry.Dormant, "", "2026-10-01")
	coldDead := makeEntry("synth-se-cold-dead", entry.Retired, "", "")
	coldMergedToCold := makeEntry("synth-se-cold-merged-cold", entry.Retired, coldLive.ID, "")
	coldMergedToHot := makeEntry("synth-se-cold-merged-hot", entry.Retired, hotTarget.ID, "")
	coldCycleA := makeEntry("synth-se-cold-cycle-a", entry.Retired, "", "")
	coldCycleA.Members = []string{"synth-se-cold-cycle-b"}

	hotContainerOK := &entry.Entry{
		ID:      "synth-se-hot-cont",
		Facet:   entry.Workflow,
		Kind:    entry.KindRule,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Synthetic ready container",
		First:   oldDay,
		Last:    asOf,
		Count:   3,
		Members: []string{coldLive.ID, coldDead.ID, coldMergedToCold.ID, coldMergedToHot.ID, coldCycleA.ID, "synth-se-dangling"},
		MemberSummary: &entry.MemberSummary{
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims: []entry.ColdClaimMember{
				{ID: coldLive.ID, Groups: coldLive.Claims.G},
				{ID: coldDead.ID, Dead: true},
				{ID: coldLive.ID, RefID: coldMergedToCold.ID, Groups: coldLive.Claims.G},
				{ID: hotTarget.ID, RefID: coldMergedToHot.ID, HotRefID: hotTarget.ID},
				{ID: coldCycleA.ID, CycleRef: true},
			},
		},
	}
	hotContainerExpired := &entry.Entry{
		ID:      "synth-se-hot-cont-exp",
		Facet:   entry.Workflow,
		Kind:    entry.KindRule,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Synthetic ready expired container",
		First:   oldDay,
		Last:    asOf,
		Count:   3,
		Members: []string{coldLive.ID, coldExpired.ID},
		MemberSummary: &entry.MemberSummary{
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims: []entry.ColdClaimMember{
				{ID: coldLive.ID, Groups: coldLive.Claims.G},
				{ID: coldExpired.ID, Groups: coldExpired.Claims.G},
			},
		},
	}

	hotEntries := map[string]*entry.Entry{
		hotTarget.ID:           hotTarget,
		hotDeadTarget.ID:       hotDeadTarget,
		hotContainerOK.ID:      hotContainerOK,
		hotContainerExpired.ID: hotContainerExpired,
	}
	allEntries := map[string]*entry.Entry{
		hotTarget.ID:           hotTarget,
		hotDeadTarget.ID:       hotDeadTarget,
		hotContainerOK.ID:      hotContainerOK,
		hotContainerExpired.ID: hotContainerExpired,
		coldLive.ID:            coldLive,
		coldExpired.ID:         coldExpired,
		coldDead.ID:            coldDead,
		coldMergedToCold.ID:    coldMergedToCold,
		coldMergedToHot.ID:     coldMergedToHot,
		coldCycleA.ID:          coldCycleA,
	}

	readySrc := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Lookup:            func(id string) *entry.Entry { return allEntries[id] },
		HotLookup:         func(id string) *entry.Entry { return hotEntries[id] },
		CorrectionsLoaded: true,
	}
	directSrc := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Lookup:            func(id string) *entry.Entry { return allEntries[id] },
		HotLookup:         nil,
		CorrectionsLoaded: true,
	}

	// Container-backed spec followed by standalone specs for every boundary ID
	// (testing cross-call reuse with a shared SynthesisEvalCache).
	specs := []SynthesisSourceSpec{
		{
			ItemID:    "ov:container-ok",
			SourceIDs: []string{hotContainerOK.ID, coldLive.ID, coldDead.ID, coldMergedToCold.ID, coldMergedToHot.ID, coldCycleA.ID, "synth-se-dangling"},
		},
		{
			ItemID:    "ov:container-expired",
			SourceIDs: []string{hotContainerExpired.ID, coldLive.ID, coldExpired.ID},
		},
		{
			ItemID:    "ov:standalone-cold-live",
			SourceIDs: []string{coldLive.ID},
		},
		{
			ItemID:    "ov:standalone-cold-expired",
			SourceIDs: []string{coldExpired.ID},
		},
		{
			ItemID:    "ov:standalone-cold-dead",
			SourceIDs: []string{coldDead.ID},
		},
		{
			ItemID:    "ov:standalone-cold-merged-cold",
			SourceIDs: []string{coldMergedToCold.ID},
		},
		{
			ItemID:    "ov:standalone-cold-merged-hot",
			SourceIDs: []string{coldMergedToHot.ID},
		},
		{
			ItemID:    "ov:standalone-cold-cycle",
			SourceIDs: []string{coldCycleA.ID},
		},
		{
			ItemID:    "ov:standalone-dangling",
			SourceIDs: []string{"synth-se-dangling"},
		},
		{
			ItemID:    "ov:standalone-hot-target",
			SourceIDs: []string{hotTarget.ID},
		},
		{
			ItemID:    "ov:standalone-hot-dead",
			SourceIDs: []string{hotDeadTarget.ID},
		},
	}

	// Verify white-box cache isolation on the container-backed call alone:
	// projection-only IDs must NEVER be written into SynthesisEvalCache.
	isoCache := NewSynthesisEvalCache()
	var isoAudit SynthesisFilterAudit
	isoSpec := specs[0]
	isoSpec.Cache = isoCache
	ok, reason := CheckSynthesisSources(readySrc, settle.ClaimsContext{}, asOf, isoSpec, &isoAudit)
	if !ok || reason != "" {
		t.Fatalf("container-ok ready check = (%v, %q), want (true, \"\")", ok, reason)
	}
	if _, cached := isoCache.entries[hotContainerOK.ID]; !cached {
		t.Fatalf("expected hot container %q to be cached via HotLookup", hotContainerOK.ID)
	}
	for _, projID := range []string{coldLive.ID, coldDead.ID, coldMergedToCold.ID, coldMergedToHot.ID, coldCycleA.ID, "synth-se-dangling"} {
		if _, cached := isoCache.entries[projID]; cached {
			t.Fatalf("projection-dependent ID %q must NOT be written into cross-call SynthesisEvalCache", projID)
		}
	}

	// Differential parity across BOTH forward (container -> standalone) and
	// reverse (standalone -> container) orders sharing one SynthesisEvalCache.
	for _, reverse := range []bool{false, true} {
		orderName := "forward"
		ordered := append([]SynthesisSourceSpec(nil), specs...)
		if reverse {
			orderName = "reverse"
			for i, j := 0, len(ordered)-1; i < j; i, j = i+1, j-1 {
				ordered[i], ordered[j] = ordered[j], ordered[i]
			}
		}
		sharedCache := NewSynthesisEvalCache()
		var readyAudit, directAudit SynthesisFilterAudit
		for _, sp := range ordered {
			rSpec := sp
			rSpec.Cache = sharedCache
			rOK, rReason := CheckSynthesisSources(readySrc, settle.ClaimsContext{}, asOf, rSpec, &readyAudit)
			dOK, dReason := CheckSynthesisSources(directSrc, settle.ClaimsContext{}, asOf, sp, &directAudit)
			if rOK != dOK || rReason != dReason {
				t.Fatalf("%s spec=%s: ready=(%v,%q) != direct=(%v,%q)", orderName, sp.ItemID, rOK, rReason, dOK, dReason)
			}
		}
		if !reflect.DeepEqual(readyAudit, directAudit) {
			t.Fatalf("%s SynthesisFilterAudit mismatch:\nready:  %+v\ndirect: %+v", orderName, readyAudit, directAudit)
		}
	}
}
