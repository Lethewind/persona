package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestCarrierTargetsSharedPredicatesParity(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"synth-ev": synthImportMainEntry("synth-ev"),
		},
	}

	ls := ledger.NewState()
	ls.Rules["lr-live"] = &ledger.LedgerRule{
		ID: "lr-live", Kind: ledger.KindRule, Scope: "global",
		Text: "Verify greenhouse valve pressure before opening.", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, EvidenceIDs: []string{"synth-ev"}, EvidenceCount: 2,
	}
	// 3-hop chain: lr-h1 -> lr-h2 -> lr-h3 -> lr-live (within 5-hop limit).
	ls.Rules["lr-h1"] = &ledger.LedgerRule{ID: "lr-h1", Status: ledger.StatusRetired, MergedInto: "lr-h2", EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-h2"] = &ledger.LedgerRule{ID: "lr-h2", Status: ledger.StatusRetired, MergedInto: "lr-h3", EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-h3"] = &ledger.LedgerRule{ID: "lr-h3", Status: ledger.StatusRetired, MergedInto: "lr-live", EvidenceIDs: []string{"synth-ev"}}
	// 6-hop chain: lr-o1 -> lr-o2 -> lr-o3 -> lr-o4 -> lr-o5 -> lr-o6 -> lr-live (exceeds 5-hop limit).
	ls.Rules["lr-o1"] = &ledger.LedgerRule{ID: "lr-o1", Status: ledger.StatusRetired, MergedInto: "lr-o2", EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-o2"] = &ledger.LedgerRule{ID: "lr-o2", Status: ledger.StatusRetired, MergedInto: "lr-o3", EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-o3"] = &ledger.LedgerRule{ID: "lr-o3", Status: ledger.StatusRetired, MergedInto: "lr-o4", EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-o4"] = &ledger.LedgerRule{ID: "lr-o4", Status: ledger.StatusRetired, MergedInto: "lr-o5", EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-o5"] = &ledger.LedgerRule{ID: "lr-o5", Status: ledger.StatusRetired, MergedInto: "lr-o6", EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-o6"] = &ledger.LedgerRule{ID: "lr-o6", Status: ledger.StatusRetired, MergedInto: "lr-live", EvidenceIDs: []string{"synth-ev"}}
	// 2-node cycle and self-loop.
	ls.Rules["lr-cyc-a"] = &ledger.LedgerRule{ID: "lr-cyc-a", Status: ledger.StatusRetired, MergedInto: "lr-cyc-b", EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-cyc-b"] = &ledger.LedgerRule{ID: "lr-cyc-b", Status: ledger.StatusRetired, MergedInto: "lr-cyc-a", EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-self"] = &ledger.LedgerRule{ID: "lr-self", Status: ledger.StatusRetired, MergedInto: "lr-self", EvidenceIDs: []string{"synth-ev"}}
	// Tombstoned, demoted, retired, no-live-backing.
	ls.Rules["lr-tomb"] = &ledger.LedgerRule{ID: "lr-tomb", Status: ledger.StatusActive, Text: "Tombstoned rule.", EvidenceIDs: []string{"synth-ev"}}
	ls.RejectedLineages = append(ls.RejectedLineages, entry.LineageTombstone{LedgerRef: "lr-tomb", Reason: "rejected"})
	ls.Rules["lr-demoted"] = &ledger.LedgerRule{ID: "lr-demoted", Status: ledger.StatusDemoted, EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-retired"] = &ledger.LedgerRule{ID: "lr-retired", Status: ledger.StatusRetired, EvidenceIDs: []string{"synth-ev"}}
	ls.Rules["lr-noback"] = &ledger.LedgerRule{ID: "lr-noback", Status: ledger.StatusActive, EvidenceIDs: []string{"synth-gone"}}

	ov := &overview.State{Patterns: map[string]*overview.Pattern{
		"ov:pat1": {
			ID: "ov:pat1", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Core, Text: "Prefer ceramic pots for winter ferns.",
			EvidenceIDs: []string{"synth-ev"}, ScenesCount: 3, SourcesCount: 3, UniqueQuotes: 3, LastEvidence: "2026-12-06",
		},
		"ov:cat1": {
			ID:           "ov:cat1",
			Facet:        string(entry.Workflow),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Archive greenhouse pump logs weekly.",
			Categories:   []string{"greenhouse"},
			EvidenceIDs:  []string{"synth-ev"},
			ScenesCount:  3,
			SourcesCount: 3,
			UniqueQuotes: 3,
			LastEvidence: "2026-12-06",
		},
		"ov:reconciled": {
			ID: "ov:reconciled", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Retired, Reason: "reconciled: merged into ov:pat1",
			EvidenceIDs: []string{"synth-ev"},
		},
		"ov:monthly": {
			ID: "ov:monthly", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Retired, Reason: "merged into ov:reconciled",
			EvidenceIDs: []string{"synth-ev"},
		},
		"ov:cyca": {ID: "ov:cyca", Lifecycle: overview.Retired, Reason: "merged into ov:cycb", EvidenceIDs: []string{"synth-ev"}},
		"ov:cycb": {ID: "ov:cycb", Lifecycle: overview.Retired, Reason: "reconciled: merged into ov:cyca", EvidenceIDs: []string{"synth-ev"}},
	}}

	src := offlineExitSources{Ledger: ls, Overview: ov}
	ovSt := overview.ExitStateFor(st, false)

	// Shared active carrier map matches resolveCarrierTarget.isActive() exactly.
	active := collectActiveCarrierGroups(st, ovSt, src)
	wantActive := []string{"lr-live", "ov:cat:greenhouse:cat1", "ov:pattern:pat1"}
	gotActive := make([]string, 0, len(active))
	for id := range active {
		gotActive = append(gotActive, id)
	}
	slices.Sort(gotActive)
	if !slices.Equal(gotActive, wantActive) {
		t.Fatalf("collectActiveCarrierGroups = %v, want %v", gotActive, wantActive)
	}
	for _, id := range wantActive {
		if tgt := resolveCarrierTarget(id, st, ovSt, src); !tgt.isActive() {
			t.Fatalf("resolveCarrierTarget(%s) not active: %+v", id, tgt)
		}
	}

	// Chained merges (ledger 3-hop, overview monthly -> reconciled -> live).
	if tgt := resolveCarrierTarget("lr-h1", st, ovSt, src); tgt.skipReason != "merged" || tgt.mergedInto != "lr-live" || !tgt.successorLive {
		t.Fatalf("lr-h1 = %+v, want merged -> lr-live (live)", tgt)
	}
	if tgt := resolveCarrierTarget("ov:pattern:monthly", st, ovSt, src); tgt.skipReason != "merged" || tgt.mergedInto != "ov:pattern:pat1" || !tgt.successorLive {
		t.Fatalf("ov:pattern:monthly (2-hop through reconciled) = %+v, want merged -> ov:pattern:pat1 (live)", tgt)
	}

	// Cycles and >5-hop overflow must fail closed with mergeChainBroken=true.
	for _, id := range []string{"lr-cyc-a", "lr-self", "ov:pattern:cyca"} {
		tgt := resolveCarrierTarget(id, st, ovSt, src)
		if !tgt.mergeChainBroken || tgt.skipReason != "merge_cycle" || tgt.mergedInto != "" || tgt.successorLive {
			t.Fatalf("cycle %s = %+v, want merge_cycle broken with empty successor", id, tgt)
		}
	}
	if tgt := resolveCarrierTarget("lr-o1", st, ovSt, src); !tgt.mergeChainBroken || tgt.skipReason != "merge_hop_limit" || tgt.mergedInto != "" || tgt.successorLive {
		t.Fatalf("6-hop overflow lr-o1 = %+v, want merge_hop_limit broken", tgt)
	}

	// Category primary change (ov:cat:garden:cat1 -> ov:cat:greenhouse:cat1) vs exit-class change.
	if tgt := resolveCarrierTarget("ov:cat:garden:cat1", st, ovSt, src); tgt.transitionReason != "category_changed" || tgt.mergedInto != "ov:cat:greenhouse:cat1" || !tgt.successorLive || !strings.Contains(tgt.refuse, "ov:cat:greenhouse:cat1") {
		t.Fatalf("category_changed = %+v", tgt)
	}
	if tgt := resolveCarrierTarget("ov:guardrail:pat1", st, ovSt, src); tgt.transitionReason != "class_changed" || tgt.mergedInto != "ov:pattern:pat1" || !tgt.successorLive || !strings.Contains(tgt.refuse, "ov:pattern:pat1") {
		t.Fatalf("class_changed = %+v", tgt)
	}

	// All five overview ExitID shapes parse cleanly.
	for _, tc := range []struct {
		in      string
		want    string
		wantCls bool
	}{
		{"ov:pattern:a1", "ov:a1", true},
		{"ov:guardrail:a1", "ov:a1", true},
		{"ov:profile:a1", "ov:a1", true},
		{"ov:runbook:a1", "ov:a1", true},
		{"ov:cat:work:a1", "ov:a1", true},
		{"ov:a1", "ov:a1", false},
	} {
		base, hasCls, ok := parseOverviewCarrierID(tc.in)
		if !ok || base != tc.want || hasCls != tc.wantCls {
			t.Fatalf("parseOverviewCarrierID(%q) = (%q,%v,%v), want (%q,%v,true)", tc.in, base, hasCls, ok, tc.want, tc.wantCls)
		}
	}
}

func TestResolveCarrierTransitionsAndAliases(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"synth-ev1": {ID: "synth-ev1", Status: entry.Stable, Text: "Backing one."},
		"synth-ev2": {ID: "synth-ev2", Status: entry.Stable, Text: "Backing two."},
	}}
	ovSt := overview.ExitStateFor(st, false)

	ls := ledger.NewState()
	ls.Rules["lr-live"] = &ledger.LedgerRule{ID: "lr-live", Status: ledger.StatusActive, EvidenceIDs: []string{"synth-ev1", "synth-ev2"}}
	ls.Rules["lr-pred-a"] = &ledger.LedgerRule{ID: "lr-pred-a", Status: ledger.StatusRetired, MergedInto: "lr-live", EvidenceIDs: []string{"synth-ev1"}}
	ls.Rules["lr-pred-b"] = &ledger.LedgerRule{ID: "lr-pred-b", Status: ledger.StatusRetired, MergedInto: "lr-live", EvidenceIDs: []string{"synth-ev2"}}
	ls.Rules["lr-solo-live"] = &ledger.LedgerRule{ID: "lr-solo-live", Status: ledger.StatusActive, EvidenceIDs: []string{"synth-ev1"}}
	ls.Rules["lr-c1"] = &ledger.LedgerRule{ID: "lr-c1", Status: ledger.StatusRetired, MergedInto: "lr-c2", EvidenceIDs: []string{"synth-ev1"}}
	ls.Rules["lr-c2"] = &ledger.LedgerRule{ID: "lr-c2", Status: ledger.StatusRetired, MergedInto: "lr-c3", EvidenceIDs: []string{"synth-ev1"}}
	ls.Rules["lr-c3"] = &ledger.LedgerRule{ID: "lr-c3", Status: ledger.StatusRetired, MergedInto: "lr-solo-live", EvidenceIDs: []string{"synth-ev1"}}
	ls.Rules["lr-cyc-a"] = &ledger.LedgerRule{ID: "lr-cyc-a", Status: ledger.StatusRetired, MergedInto: "lr-cyc-b", EvidenceIDs: []string{"synth-ev1"}}
	ls.Rules["lr-cyc-b"] = &ledger.LedgerRule{ID: "lr-cyc-b", Status: ledger.StatusRetired, MergedInto: "lr-cyc-a", EvidenceIDs: []string{"synth-ev1"}}

	ov := &overview.State{Patterns: map[string]*overview.Pattern{
		"ov:pat1": {
			ID:           "ov:pat1",
			Facet:        string(entry.Interaction),
			Kind:         overview.KindPrinciple,
			RuleType:     entry.LedgerKindGuardrail,
			Lifecycle:    overview.Core,
			Text:         "Never assume silence means approval.",
			EvidenceIDs:  []string{"synth-ev1"},
			ScenesCount:  3,
			SourcesCount: 3,
			UniqueQuotes: 3,
			LastEvidence: "2026-12-06",
		},
		"ov:mixed": {
			ID:          "ov:mixed",
			Facet:       string(entry.Interaction),
			Kind:        overview.KindPrinciple,
			Lifecycle:   overview.Retired,
			Reason:      "reconciled: merged into ov:pat1",
			EvidenceIDs: []string{"synth-ev1"},
		},
		"ov:cat1": {
			ID:           "ov:cat1",
			Facet:        string(entry.Workflow),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Archive greenhouse pump logs weekly.",
			Categories:   []string{"greenhouse"},
			EvidenceIDs:  []string{"synth-ev1"},
			ScenesCount:  3,
			SourcesCount: 3,
			UniqueQuotes: 3,
			LastEvidence: "2026-12-06",
		},
	}}
	src := offlineExitSources{Ledger: ls, Overview: ov}

	log := []settle.ApplicabilityLogEvent{
		{Group: "lr-pred-a"},
		{Group: "lr-c1"},
		{Group: "lr-cyc-a"},
		{Group: "ov:pattern:mixed"},
		{Group: "ov:pattern:pat1"},
		{Group: "ov:cat:garden:cat1"},
		{Group: "does-not-exist"},
	}
	trs, aliases := resolveCarrierTransitionsAndAliases(log, st, ovSt, src, settle.DefaultCorrectionGroupID)
	if _, hasMissing := trs["does-not-exist"]; hasMissing {
		t.Fatalf("missing group must not enter CarrierTransitions: %+v", trs["does-not-exist"])
	}
	if tr := trs["lr-pred-a"]; tr.Reason != "merged" || tr.Successor != "lr-live" || !tr.HasMergeHop || tr.OtherMergedSources != 2 {
		// 1 sibling predecessor (lr-pred-b) + 1 extra backing entry (synth-ev2) = 2.
		t.Fatalf("lr-pred-a transition = %+v, want merged -> lr-live with OtherMergedSources=2", tr)
	}
	if tr := trs["lr-c1"]; tr.Reason != "merged" || tr.Successor != "lr-solo-live" || !tr.HasMergeHop || tr.OtherMergedSources != 0 {
		t.Fatalf("lr-c1 3-hop solo chain = %+v, want OtherMergedSources=0", tr)
	}
	if tr := trs["lr-cyc-a"]; !tr.ChainBroken || tr.Reason != "merge_cycle" || tr.Successor != "" {
		t.Fatalf("lr-cyc-a = %+v, want broken merge_cycle with empty successor", tr)
	}
	// Mixed merge + class change (ov:pattern:mixed -> ov:guardrail:pat1) must use CorrectionAliasMerged.
	if tr := trs["ov:pattern:mixed"]; tr.Reason != "merged" || tr.Successor != "ov:guardrail:pat1" || !tr.HasMergeHop {
		t.Fatalf("ov:pattern:mixed = %+v, want merged -> ov:guardrail:pat1 with HasMergeHop=true", tr)
	}
	wantPat1Aliases := []settle.CorrectionAlias{
		{From: "ov:pattern:mixed", Kind: settle.CorrectionAliasMerged},
		{From: "ov:pattern:pat1", Kind: settle.CorrectionAliasOneToOne},
	}
	if !slices.Equal(aliases["ov:guardrail:pat1"], wantPat1Aliases) {
		t.Fatalf("aliases[ov:guardrail:pat1] = %+v, want %+v", aliases["ov:guardrail:pat1"], wantPat1Aliases)
	}
	wantCatAliases := []settle.CorrectionAlias{
		{From: "ov:cat:garden:cat1", Kind: settle.CorrectionAliasOneToOne},
	}
	if !slices.Equal(aliases["ov:cat:greenhouse:cat1"], wantCatAliases) {
		t.Fatalf("aliases[ov:cat:greenhouse:cat1] = %+v, want %+v", aliases["ov:cat:greenhouse:cat1"], wantCatAliases)
	}
}
