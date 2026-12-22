package main

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func aliasTestEvent(group, ref string) settle.ApplicabilityLogEvent {
	return settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     group,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{
			Kind:   settle.BasisUserSaid,
			Source: entry.SrcAssistant,
			Ref:    ref,
			Day:    "2026-12-06",
		},
	})
}

func TestApplicabilityProfileAliasesUseRenderState(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(memsrc.StandingProfileEnv, "")
	const today = "2026-12-07"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	backing := &entry.Entry{
		ID: "synth-guard-backing", Facet: entry.Persona, Kind: entry.KindRule,
		Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Verify the valve rating before opening the greenhouse line", GuardrailExempt: false,
		Last: today,
	}
	stH.S.Entries[backing.ID] = backing
	stH.S.ActiveDays = []string{today}
	projects := []entry.KBProject{{ID: "project-orchard", Name: "Orchard"}}
	stH.S.Exits = &entry.Exits{Projects: projects}
	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:pat1"] = &overview.Pattern{
			ID: "ov:pat1", Facet: string(entry.Persona), Kind: overview.KindPrinciple,
			Lifecycle:   overview.Core,
			Text:        "Verify the valve rating before opening the greenhouse line",
			EvidenceIDs: []string{backing.ID},
			ScenesCount: 3, SourcesCount: 3, UniqueQuotes: 3, LastEvidence: today,
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	p := ovH.Snapshot().Patterns["ov:pat1"]
	if got := overview.ExitID(nil, p); got != "ov:pattern:pat1" {
		t.Fatalf("nil-state exit ID = %q, want ov:pattern:pat1", got)
	}
	if got := overview.ExitID(stH.S, p); got != "ov:pattern:pat1" {
		t.Fatalf("pre-switch render-state exit ID = %q, want ov:pattern:pat1", got)
	}

	ev := aliasTestEvent("ov:pattern:pat1", "chats/synth-alias-guard")
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}

	a := &app{
		c: &curate.Curator{St: stH, Cfg: curate.Config{
			ClaimsRead: curate.ClaimsReadOn, StandingProfile: memsrc.StandingProfileApplicability,
			WireApplicability: true, ResidentBytes: memsrc.ApplicabilityMaxResidentBytes,
		}, Live: &curate.Live{}},
		ov:      ovH,
		dataDir: dir,
	}
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	a.c.Publish()
	before := a.claimsInputForState(stH.S)
	if len(before.Source.CarrierAliases) != 0 {
		t.Fatalf("pre-switch aliases = %+v, want none", before.Source.CarrierAliases)
	}
	beforeCorrs := before.Source.CorrectionIndex.SelectWithAliases("ov:pattern:pat1", settle.DefaultCorrectionGroupID, before.Source.CarrierAliases)
	if len(beforeCorrs) != 1 || beforeCorrs[0].Event.ID != ev.ID {
		t.Fatalf("pre-switch direct corrections = %+v, want event %s", beforeCorrs, ev.ID)
	}

	// The same backing becomes guardrail-exempt, so the rendered exit ID changes.
	backing.GuardrailExempt = true
	a.invalidateMemoryCaches()
	a.c.Publish()
	if got := overview.ExitID(stH.S, p); got != "ov:guardrail:pat1" {
		t.Fatalf("post-switch render-state exit ID = %q, want ov:guardrail:pat1", got)
	}
	in := a.claimsInputForState(stH.S)
	aliases := in.Source.CarrierAliases["ov:guardrail:pat1"]
	if len(aliases) != 1 || aliases[0].From != "ov:pattern:pat1" {
		t.Fatalf("aliases for rendered guardrail ID = %+v, want one from ov:pattern:pat1; all=%+v", aliases, in.Source.CarrierAliases)
	}
	corrs := in.Source.CorrectionIndex.SelectWithAliases("ov:guardrail:pat1", settle.DefaultCorrectionGroupID, in.Source.CarrierAliases)
	if len(corrs) != 1 || corrs[0].Event.ID != ev.ID {
		t.Fatalf("inherited corrections = %+v, want event %s", corrs, ev.ID)
	}

	res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution:   memorySourceID,
		Limit:          200,
		ResidentBytes:  memsrc.ApplicabilityMaxResidentBytes,
		AsOfDay:        today,
		WirePlaceIndex: memsrc.BuildWirePlaceIndex(projects, nil, nil, nil),
	})
	if err != nil {
		t.Fatalf("memoryPageCtx after class switch: %v", err)
	}
	found := false
	for _, ent := range res.Entries {
		if ent.ID != "ov:guardrail:pat1" {
			continue
		}
		found = true
		if ent.Where == nil {
			t.Fatalf("rendered guardrail entry has no where projection")
		}
		excluded := false
		for _, place := range ent.Where.Excluded {
			if place.Kind == settle.WirePlaceProject && place.ID == "project-orchard" {
				excluded = true
			}
		}
		if !excluded {
			t.Fatalf("rendered guardrail exclusions = %+v, want project-orchard inherited from the old ID", ent.Where.Excluded)
		}
	}
	if !found {
		t.Fatalf("rendered memory.entries is missing ov:guardrail:pat1")
	}
}

func TestAliasCacheHitsAcrossEquivalentShallowStateCopies(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(memsrc.StandingProfileEnv, "")
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	oldEntry := &entry.Entry{ID: "synth-merged-old", Status: entry.Retired, MergedInto: "synth-merged-new"}
	newEntry := &entry.Entry{ID: "synth-merged-new", Status: entry.Stable}
	stH.S.Entries[oldEntry.ID] = oldEntry
	stH.S.Entries[newEntry.ID] = newEntry

	ev := aliasTestEvent(oldEntry.ID, "chats/synth-alias-cache")
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}
	a := &app{
		c:       &curate.Curator{St: stH, Cfg: curate.Config{ClaimsRead: curate.ClaimsReadOn}, Live: &curate.Live{}},
		dataDir: dir,
	}
	a.c.Publish()

	first := a.claimsInputForState(stH.S)
	if len(first.Source.CarrierAliases[newEntry.ID]) == 0 {
		t.Fatalf("entry merge produced no alias: %+v", first.Source.CarrierAliases)
	}
	builds := a.memCache.aliasBuilds
	secondSame := a.claimsInputForState(stH.S)
	if len(secondSame.Source.CarrierAliases[newEntry.ID]) == 0 {
		t.Fatalf("same input lost aliases: %+v", secondSame.Source.CarrierAliases)
	}
	if a.memCache.aliasBuilds != builds {
		t.Fatalf("same input rebuilt aliases: builds %d -> %d", builds, a.memCache.aliasBuilds)
	}
	stateCopy := *stH.S
	secondCopy := a.claimsInputForState(&stateCopy)
	if a.memCache.aliasBuilds != builds {
		t.Fatalf("equivalent shallow state copy rebuilt aliases: builds %d -> %d", builds, a.memCache.aliasBuilds)
	}
	if len(secondCopy.Source.CarrierAliases[newEntry.ID]) == 0 {
		t.Fatalf("copied state lost aliases: %+v", secondCopy.Source.CarrierAliases)
	}
}

func TestNonMergedInactiveEntriesRemainMissingGroups(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*entry.Entry)
	}{
		{name: "deleted", mutate: func(e *entry.Entry) { e.Deleted = true }},
		{name: "retired", mutate: func(e *entry.Entry) { e.Status = entry.Retired }},
		{name: "marked wrong", mutate: func(e *entry.Entry) { e.Verdicts = []entry.Verdict{{Mark: "wrong"}} }},
		{name: "expired", mutate: func(e *entry.Entry) { e.ValidTo = "2026-01-01" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := &entry.Entry{ID: "synth-inactive-entry", Status: entry.Stable}
			tc.mutate(e)
			st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
			log := []settle.ApplicabilityLogEvent{{Group: e.ID}}
			transitions, _ := resolveCarrierTransitionsAndAliases(log, st, nil, offlineExitSources{}, settle.DefaultCorrectionGroupID)
			if tr, ok := transitions[e.ID]; ok {
				t.Fatalf("non-merged inactive entry produced transition %+v, want correction_group_missing", tr)
			}
		})
	}
}

func TestCarrierShapedGroupsDoNotScanColdTier(t *testing.T) {
	const day = "2026-12-07"
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	coldIDs := []string{"synth-cold-ledger-old", "synth-cold-ledger-successor", "synth-cold-overview-successor", "synth-cold-unrelated"}
	stH.Lock()
	stH.S.ActiveDays = []string{"2026-09-01", day}
	for _, id := range coldIDs {
		stH.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Class, Kind: entry.KindRule,
			Status: entry.Candidate, Origin: entry.Behavior,
			Text:  "Verify the stored valve rating before the weekly check.",
			First: "2026-09-01", Last: "2026-09-02", Count: 2,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-09-02"}},
		}
	}
	if err := stH.Retier(day); err != nil {
		stH.Unlock()
		t.Fatalf("Retier: %v", err)
	}
	stH.Unlock()

	ls := ledger.NewState()
	ls.Rules["lr-old-alias"] = &ledger.LedgerRule{ID: "lr-old-alias", Status: ledger.StatusRetired, MergedInto: "lr-succ-alias", EvidenceIDs: []string{coldIDs[0]}}
	ls.Rules["lr-succ-alias"] = &ledger.LedgerRule{ID: "lr-succ-alias", Status: ledger.StatusActive, EvidenceIDs: []string{coldIDs[1]}}
	ls.Rules["lr-unrelated-alias"] = &ledger.LedgerRule{ID: "lr-unrelated-alias", Status: ledger.StatusActive, EvidenceIDs: []string{coldIDs[3]}}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}
	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:ov-old"] = &overview.Pattern{ID: "ov:ov-old", Lifecycle: overview.Retired, Reason: "merged into ov:ov-succ", EvidenceIDs: []string{coldIDs[2]}}
		s.Patterns["ov:ov-succ"] = &overview.Pattern{
			ID: "ov:ov-succ", Facet: string(entry.Interaction), Kind: overview.KindPrinciple,
			Lifecycle: overview.Core, Text: "Verify the stored valve rating before the weekly check.",
			EvidenceIDs: []string{coldIDs[2]}, ScenesCount: 3, SourcesCount: 3, UniqueQuotes: 3, LastEvidence: day,
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	stRe, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range coldIDs {
		if stRe.S.Entries[id] != nil {
			t.Fatalf("fixture entry %s did not move to cold tier", id)
		}
		if got := stRe.S.ColdEntryByID(id); got == nil {
			t.Fatalf("cold fixture %s is not readable", id)
		}
	}
	var lookupIDs []string
	var lookupMu sync.Mutex
	scans := 0
	stRe.S.ColdLookupHook = func(id string) {
		lookupMu.Lock()
		lookupIDs = append(lookupIDs, id)
		lookupMu.Unlock()
	}
	stRe.S.ColdScanHook = func() { scans++ }

	log := make([]settle.ApplicabilityLogEvent, 0, 24)
	for i := 0; i < 10; i++ {
		log = append(log, settle.ApplicabilityLogEvent{Group: fmt.Sprintf("lr-missing-alias-%d", i)})
		log = append(log, settle.ApplicabilityLogEvent{Group: fmt.Sprintf("ov:pattern:missing-alias-%d", i)})
	}
	log = append(log,
		settle.ApplicabilityLogEvent{Group: "lr-old-alias"},
		settle.ApplicabilityLogEvent{Group: "ov:pattern:ov-old"},
		settle.ApplicabilityLogEvent{Group: "synth-alias-missing-a"},
		settle.ApplicabilityLogEvent{Group: "synth-alias-missing-b"},
	)
	lsRe, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	ovSt := overview.ExitStateFor(stRe.S, false)
	src := offlineExitSources{Ledger: lsRe, Overview: ovH.Snapshot()}
	transitions, _ := resolveCarrierTransitionsAndAliases(log, stRe.S, ovSt, src, settle.DefaultCorrectionGroupID, true)
	if tr := transitions["lr-old-alias"]; tr.Successor != "lr-succ-alias" {
		t.Fatalf("merged ledger transition = %+v, want live successor lr-succ-alias", tr)
	}
	if tr := transitions["ov:pattern:ov-old"]; tr.Successor != "ov:pattern:ov-succ" {
		t.Fatalf("merged overview transition = %+v, want live successor ov:pattern:ov-succ", tr)
	}
	if scans > 1 {
		t.Fatalf("cold stream scans = %d, want at most 1", scans)
	}
	for _, id := range lookupIDs {
		if isCarrierShapedID(id) {
			t.Fatalf("carrier-shaped ID %q triggered cold lookup", id)
		}
		if id == coldIDs[3] {
			t.Fatalf("unrelated cold entry %q was unnecessarily looked up", id)
		}
	}
	if refs := store.ScopedEntryLookupLeaseRefs(stRe.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after resolveCarrierTransitionsAndAliases = %d, want 0", refs)
	}

	// Probe the point-lookup helper directly: carrier-shaped IDs never touch the
	// cold tier, repeated lookups hit EntryLookupCache without extra ColdLookupHook
	// calls, and release closes the lease cleanly.
	lookupIDs = nil
	scans = 0
	probe, releaseProbe := newCarrierResolutionLookup(stRe.S)
	if got := probe("lr-missing-alias-0"); got != nil {
		releaseProbe()
		t.Fatalf("carrier-shaped ledger ID returned %+v, want nil", got)
	}
	if got := probe("ov:pattern:missing-alias-0"); got != nil {
		releaseProbe()
		t.Fatalf("carrier-shaped overview ID returned %+v, want nil", got)
	}
	if scans != 0 || len(lookupIDs) != 0 {
		releaseProbe()
		t.Fatalf("carrier-shaped probes triggered scans=%d lookups=%v, want 0/empty", scans, lookupIDs)
	}
	for round := 0; round < 2; round++ {
		for _, id := range []string{coldIDs[0], coldIDs[1], coldIDs[2]} {
			if got := probe(id); got == nil || got.ID != id {
				releaseProbe()
				t.Fatalf("round %d lookup(%s) = %+v, want entry", round, id, got)
			}
		}
	}
	if scans != 0 {
		releaseProbe()
		t.Fatalf("point-lookup cold index scans = %d, want 0 (sparse entries_index active)", scans)
	}
	if len(lookupIDs) != 3 {
		releaseProbe()
		t.Fatalf("point-lookup cold calls across 2 rounds = %d (%v), want 3 (cached on repeat)", len(lookupIDs), lookupIDs)
	}
	releaseProbe()
	if refs := store.ScopedEntryLookupLeaseRefs(stRe.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after releaseProbe = %d, want 0", refs)
	}

	// When all log groups are hot or carrier-shaped without cold backing IDs,
	// resolveCarrierTransitionsAndAliases performs zero cold scans and zero cold lookups.
	lookupIDs = nil
	scans = 0
	hotOnlyLog := []settle.ApplicabilityLogEvent{
		{Group: "lr-missing-alias-0"},
		{Group: "ov:pattern:missing-alias-0"},
	}
	_, _ = resolveCarrierTransitionsAndAliases(hotOnlyLog, stRe.S, ovSt, src, settle.DefaultCorrectionGroupID, true)
	if scans != 0 || len(lookupIDs) != 0 {
		t.Fatalf("carrier-only log triggered scans=%d lookups=%v, want 0/empty (no ColdEntriesByIDSet full scan)", scans, lookupIDs)
	}
}

func TestStaticExitAttacherUsesSharedResolver(t *testing.T) {
	if curate.DefaultCarrierAliasAttacher == nil {
		t.Fatalf("daily static-exit alias attacher is not installed")
	}
	dir := t.TempDir()
	oldEntry := &entry.Entry{ID: "synth-static-old", Status: entry.Retired, MergedInto: "synth-static-new"}
	newEntry := &entry.Entry{ID: "synth-static-new", Status: entry.Stable}
	st := &store.State{Entries: map[string]*entry.Entry{oldEntry.ID: oldEntry, newEntry.ID: newEntry}}
	log := []settle.ApplicabilityLogEvent{aliasTestEvent(oldEntry.ID, "chats/synth-static-alias")}
	idx := settle.NewApplicabilityCorrectionIndex(log)
	src := curate.BuildClaimsSource(st, curate.ClaimsReadOn, log, idx, true, nil, nil)
	curate.DefaultCarrierAliasAttacher(src, dir, st, log, false)
	if len(src.CarrierAliases[newEntry.ID]) == 0 {
		t.Fatalf("static exit source has no alias: %+v", src.CarrierAliases)
	}
	corrs := idx.SelectWithAliases(newEntry.ID, settle.DefaultCorrectionGroupID, src.CarrierAliases)
	if len(corrs) != 1 || corrs[0].Event.ID != log[0].ID {
		t.Fatalf("static exit inherited corrections = %+v, want the old-group exclusion", corrs)
	}
}
