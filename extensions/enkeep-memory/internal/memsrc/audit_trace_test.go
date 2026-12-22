package memsrc

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestHubPageWith_SkipUnifiedMetaPreservesWireAudit(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const asOf = "2026-12-12"
	e1 := &entry.Entry{
		ID:     "synth-sum-1",
		Facet:  entry.Workflow,
		Kind:   entry.KindRule,
		Grain:  entry.Action,
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Text:   "Always run synthetic check alpha before deploying",
		First:  "2026-11-01",
		Last:   asOf,
		Count:  3,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-orchard"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-sum-1", Day: asOf,
			Workspace: "project-orchard", Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}},
	}
	e2 := &entry.Entry{
		ID:     "synth-sum-2",
		Facet:  entry.Workflow,
		Kind:   entry.KindRule,
		Grain:  entry.Action,
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Text:   "Always keep synthetic build logs concise",
		First:  "2026-11-02",
		Last:   asOf,
		Count:  2,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-sum-2", Day: asOf,
			Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}},
	}
	st := &store.State{
		Entries:    map[string]*entry.Entry{e1.ID: e1, e2.ID: e2},
		ActiveDays: []string{"2026-12-11", asOf},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{{ID: "project-orchard", Name: "Orchard"}},
		},
	}
	src := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(st),
		CorrectionsLoaded: true,
		KnownProjects:     []string{"project-orchard"},
		KnownProjectSet:   settle.BindKnownProjectSet([]string{"project-orchard"}),
		MainSpaceNames:    []string{"main"},
		MainSpaceNameSet:  settle.BindMainSpaceNameSet([]string{"main"}),
	}
	baseParams := Params{
		Contribution:      "enkeep-memory",
		Limit:             1,
		ResidentBytes:     ApplicabilityMaxResidentBytes,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      src,
		WireApplicability: true,
		WireHubReincluded: true,
		WireSource:        src,
		WireBase: WireReadingBase{
			KnownProjects:    src.KnownProjects,
			KnownProjectSet:  src.KnownProjectSet,
			MainSpaceNames:   src.MainSpaceNames,
			MainSpaceNameSet: src.MainSpaceNameSet,
		},
	}

	skipParams := baseParams
	skipParams.SkipUnifiedMeta = true
	_, countsSkip, err := HubPageWith(st, nil, nil, skipParams)
	if err != nil {
		t.Fatalf("HubPageWith(SkipUnifiedMeta=true): %v", err)
	}

	// Verify cached poolRoomView kept unifiedMeta == nil when SkipUnifiedMeta=true.
	pagePoolCache.mu.RLock()
	foundNilMeta := false
	for _, be := range pagePoolCache.bases {
		for _, v := range be.views {
			if v.unifiedMeta == nil {
				foundNilMeta = true
			}
		}
	}
	pagePoolCache.mu.RUnlock()
	if !foundNilMeta {
		t.Fatal("expected SkipUnifiedMeta=true to skip building cached unifiedMeta")
	}

	// A subsequent normal call must upgrade the cached view to populate unifiedMeta
	// and produce identical WireAudit and entry counts.
	_, countsFull, err := HubPageWith(st, nil, nil, baseParams)
	if err != nil {
		t.Fatalf("HubPageWith(SkipUnifiedMeta=false): %v", err)
	}
	if !reflect.DeepEqual(countsSkip.WireAudit, countsFull.WireAudit) {
		t.Fatalf("WireAudit diverged with SkipUnifiedMeta:\nskip: %+v\nfull: %+v", countsSkip.WireAudit, countsFull.WireAudit)
	}
	if countsSkip.Entries != countsFull.Entries || countsSkip.Standing != countsFull.Standing {
		t.Fatalf("Counts diverged: skip=%+v full=%+v", countsSkip, countsFull)
	}

	pagePoolCache.mu.RLock()
	foundPopulatedMeta := false
	for _, be := range pagePoolCache.bases {
		for _, v := range be.views {
			if v.unifiedMeta != nil {
				foundPopulatedMeta = true
			}
		}
	}
	pagePoolCache.mu.RUnlock()
	if !foundPopulatedMeta {
		t.Fatal("expected subsequent SkipUnifiedMeta=false call to populate unifiedMeta")
	}
}

func TestMergeUnifiedCandidates_RecordsAbsorbedTrace(t *testing.T) {
	const body = "Verify synthetic release checklist before merging"
	cands := []Candidate{
		{
			ID: "lr-primary-hard", Bucket: BucketContract, TraceKind: TraceKindLedgerRule,
			FromLedger: true, L1: true, Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed",
			Text: HardTag + " " + body,
		},
		{
			ID: "ov:pattern:absorbed", Bucket: BucketContract, TraceKind: TraceKindEntry,
			L1: true, Text: body,
		},
	}
	items := map[string]exitline.Item{
		itemLaneKey("lr-primary-hard", BucketContract): {
			ID:       "lr-primary-hard",
			Lane:     BucketContract,
			Identity: exitline.Identity{Tier: exitline.IdentityHard, Status: exitline.StatusActive, Bucket: 3},
			Prefix:   HardTag,
			Body:     body,
		},
		itemLaneKey("ov:pattern:absorbed", BucketContract): {
			ID:       "ov:pattern:absorbed",
			Lane:     BucketContract,
			Identity: exitline.Identity{Tier: exitline.IdentityNormal, Status: exitline.StatusActive, Bucket: 2},
			Body:     body,
		},
	}

	var pre []entry.ExitTraceItem
	merged := mergeUnifiedCandidates(cands, items, CompileOptions{UnifiedLine: true}, "2026-12-12", func(tr entry.ExitTraceItem) {
		pre = append(pre, tr)
	})
	if len(merged) != 1 || merged[0].ID != "lr-primary-hard" {
		t.Fatalf("merged = %+v, want single primary lr-primary-hard", merged)
	}
	if len(pre) != 1 {
		t.Fatalf("expected 1 absorbed trace, got %+v", pre)
	}
	tr := pre[0]
	if tr.ID != "ov:pattern:absorbed" || tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "lr-primary-hard" {
		t.Fatalf("absorbed trace = %+v, want id=ov:pattern:absorbed disp=covered_by_standing covered_by=lr-primary-hard", tr)
	}
}

func TestStandingYieldStats_SplitsConfirmedAndAutoHardYielded(t *testing.T) {
	const asOf = "2026-12-12"
	// Each hard rule carries a distinct synthetic vocabulary block so textual
	// coverage cannot make one fixture rule absorb another; all blocks have the
	// same byte length to preserve the exact budget-overflow scenario.
	pad := func(word string) string { return strings.Repeat(word+" ", 52) }

	// Scenario 1: Step 0 budget overflow of confirmed-hard increments ConfirmedHardYielded.
	conf1 := Candidate{
		ID: "lr-conf-1", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
		Score: 200, Text: HardTag + " Confirmed rule one " + pad("alpha"),
	}
	conf2 := Candidate{
		ID: "lr-conf-2", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
		Score: 180, Text: HardTag + " Confirmed rule two " + pad("gamma"),
	}
	conf3 := Candidate{
		ID: "lr-conf-3", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
		Score: 150, Text: HardTag + " Confirmed rule three " + pad("delta"),
	}
	var statsConf StandingYieldStats
	_, _ = ResidentWithinWithOptions([]Candidate{conf1, conf2, conf3}, MinResidentBytes, 10, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
		YieldStats:      &statsConf,
	})
	if statsConf.ConfirmedHardYielded != 1 || statsConf.AutoHardYielded != 0 || statsConf.HardYielded != 1 {
		t.Fatalf("confirmed overflow stats = %+v, want hard=1 confirmed=1 auto=0", statsConf)
	}

	// Scenario 2: Budget fits confirmed-hard, forces auto-hard to yield in Step 1.
	auto1 := Candidate{
		ID: "ov:pattern:auto-hard-1", Bucket: BucketContract, Kind: entry.KindRules, L1: true,
		Hard: true, HardReason: "legacy_grandfathered",
		Score: 100, Text: HardTag + " Auto hard overview one " + pad("sigma"),
	}
	auto2 := Candidate{
		ID: "ov:pattern:auto-hard-2", Bucket: BucketContract, Kind: entry.KindRules, L1: true,
		Hard: true, HardReason: "legacy_grandfathered",
		Score: 90, Text: HardTag + " Auto hard overview two " + pad("omega"),
	}
	var statsAuto StandingYieldStats
	chosenAuto, _ := ResidentWithinWithOptions([]Candidate{conf1, auto1, auto2}, MinResidentBytes, 10, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
		YieldStats:      &statsAuto,
	})
	if len(chosenAuto) != 2 || chosenAuto[0].ID != "lr-conf-1" {
		t.Fatalf("auto overflow chosen = %+v, want confirmed + 1 auto hard", chosenAuto)
	}
	if statsAuto.ConfirmedHardYielded != 0 || statsAuto.AutoHardYielded != 1 || statsAuto.HardYielded != 1 {
		t.Fatalf("auto overflow stats = %+v, want hard=1 confirmed=0 auto=1", statsAuto)
	}

	raw, err := json.Marshal(statsAuto)
	if err != nil {
		t.Fatalf("marshal StandingYieldStats: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal StandingYieldStats: %v", err)
	}
	for _, key := range []string{"hard_yielded", "confirmed_hard_yielded", "auto_hard_yielded"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("StandingYieldStats JSON missing key %q: %s", key, raw)
		}
	}
}
