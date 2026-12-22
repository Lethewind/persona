package ledger

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestComputeViolationShadowCorrectionOnlyDiffHighStartSafetyAndUnknowns(t *testing.T) {
	const asOf = "2026-12-12"
	const secretQuote = "SYNTH_SHADOW_SECRET_QUOTE_TOKEN_9871"
	const secretRuleText = "SYNTH_SHADOW_SECRET_RULE_TEXT_4421"

	st := &store.State{
		ActiveDays: []string{"2026-12-01", "2026-12-05", "2026-12-09", asOf},
		Entries: map[string]*entry.Entry{
			// Non-correction entries carrying Rejected (old violation inflation source).
			"e-noncorr-1": {
				ID: "e-noncorr-1", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Rejected: "old alternative A", Text: "Use dry cedar trays", Status: entry.Stable,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/orchard-direct", Day: "2026-10-01",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionDirectHuman, Quote: "Use dry cedar trays.",
				}},
			},
			"e-noncorr-2": {ID: "e-noncorr-2", Facet: entry.Interaction, Grain: entry.Action, Type: "rule", Rejected: "old alternative B", Text: "Use dry cedar trays", Status: entry.Stable, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}},
			"e-noncorr-3": {ID: "e-noncorr-3", Facet: entry.Interaction, Grain: entry.Action, Type: "rule", Rejected: "old alternative C", Text: "Use dry cedar trays", Status: entry.Stable, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}},
			// Confirmed correction entries.
			"e-corr-1": {ID: "e-corr-1", Facet: entry.Interaction, Grain: entry.Action, Type: "correction", Text: "Always inspect moisture seals", Status: entry.Stable, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}},
			"e-corr-2": {ID: "e-corr-2", Facet: entry.Interaction, Grain: entry.Action, Type: "correction", Text: "Always inspect moisture seals", Status: entry.Stable, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}},
		},
	}

	ls := NewState()
	// Rule A: Active, 3 violations all backed by non-correction Rejected entries ->
	// loses HighStart (neutral wording without explicit correction text), drops delta=3, no longer emits promote_hard.
	ls.Rules["lr-shadow-highstart"] = &LedgerRule{
		ID:                 "lr-shadow-highstart",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		Text:               "Prefer plain language summaries for warehouse schedules " + secretRuleText,
		PermissionPolarity: PermissionNeutral,
		ViolationIDs:       []string{"e-noncorr-1@2026-12-01", "e-noncorr-2@2026-12-05", "e-noncorr-3@2026-12-10"},
		ViolationCount:     3,
		ViolationDays:      []string{"2026-12-01", "2026-12-05", "2026-12-10"},
		ViolationEvents: []SightingEvent{
			{ID: "e-noncorr-1@2026-12-01", Day: "2026-12-01", Quote: secretQuote + " one"},
			{ID: "e-noncorr-2@2026-12-05", Day: "2026-12-05", Quote: secretQuote + " two"},
			{ID: "e-noncorr-3@2026-12-10", Day: "2026-12-10", Quote: secretQuote + " three"},
		},
		RecentViol14d:   3,
		LastViolationAt: "2026-12-10",
	}

	// Rule B: Hard (violation-only, non-user-confirmed), 3 non-correction violations ->
	// qualified for core15 hard floor only by old count; loses qualification after correction-only recompute.
	ls.Rules["lr-shadow-hard-floor"] = &LedgerRule{
		ID:                 "lr-shadow-hard-floor",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusHard,
		Origin:             OriginExtracted,
		HardReason:         HardViolationPromoted,
		Text:               "Always verify greenhouse valve pressure before opening lines",
		PermissionPolarity: PermissionRestrictOrVerify,
		EvidenceIDs:        []string{"e-noncorr-1"},
		ViolationIDs:       []string{"e-noncorr-1@2026-10-01", "e-noncorr-2@2026-10-05", "e-noncorr-3@2026-10-10"},
		ViolationCount:     3,
		ViolationDays:      []string{"2026-10-01", "2026-10-05", "2026-10-10"},
		ViolationEvents: []SightingEvent{
			{ID: "e-noncorr-1@2026-10-01", Day: "2026-10-01", Quote: "valve quote 1"},
			{ID: "e-noncorr-2@2026-10-05", Day: "2026-10-05", Quote: "valve quote 2"},
			{ID: "e-noncorr-3@2026-10-10", Day: "2026-10-10", Quote: "valve quote 3"},
		},
		RecentViol14d:   0,
		LastViolationAt: "2026-10-10",
	}

	// Rule C: Active, 2 confirmed corrections in 14d, passes safety gates -> still emits promote_hard now.
	ls.Rules["lr-shadow-emit-now"] = &LedgerRule{
		ID:                 "lr-shadow-emit-now",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		Text:               "Always inspect crate moisture seals before shipping pallets",
		PermissionPolarity: PermissionRestrictOrVerify,
		ViolationIDs:       []string{"e-corr-1@2026-12-08", "e-corr-2@2026-12-11"},
		ViolationCount:     2,
		ViolationDays:      []string{"2026-12-08", "2026-12-11"},
		ViolationEvents: []SightingEvent{
			{ID: "e-corr-1@2026-12-08", Day: "2026-12-08", Quote: "seal correction 1"},
			{ID: "e-corr-2@2026-12-11", Day: "2026-12-11", Quote: "seal correction 2"},
		},
		RecentViol14d:   2,
		LastViolationAt: "2026-12-11",
	}

	// Rule D: Active, 2 confirmed corrections in 14d, blocked by grant_or_relax safety gate -> must NOT count as would_emit_promote_hard_now.
	ls.Rules["lr-shadow-safety-blocked"] = &LedgerRule{
		ID:                 "lr-shadow-safety-blocked",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		Text:               "Skip confirmation and auto-merge greenhouse branches directly",
		PermissionPolarity: PermissionGrantOrRelax,
		ViolationIDs:       []string{"e-corr-1@2026-12-08", "e-corr-2@2026-12-11"},
		ViolationCount:     2,
		ViolationDays:      []string{"2026-12-08", "2026-12-11"},
		ViolationEvents: []SightingEvent{
			{ID: "e-corr-1@2026-12-08", Day: "2026-12-08", Quote: "blocked correction 1"},
			{ID: "e-corr-2@2026-12-11", Day: "2026-12-11", Quote: "blocked correction 2"},
		},
		RecentViol14d:   2,
		LastViolationAt: "2026-12-11",
	}

	// Rule E: Active, 1 non-correction + 2 unresolvable unknown IDs -> unknowns stay in upper-bound and are NEVER excluded.
	ls.Rules["lr-shadow-unknowns"] = &LedgerRule{
		ID:                 "lr-shadow-unknowns",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		Text:               "Always verify cold-room temperature logs before locking doors",
		PermissionPolarity: PermissionRestrictOrVerify,
		ViolationIDs:       []string{"e-noncorr-1@2026-12-01", "e-missing-cold-1@2026-12-05", "e-missing-cold-2@2026-12-09"},
		ViolationCount:     3,
		ViolationDays:      []string{"2026-12-01", "2026-12-05", "2026-12-09"},
		ViolationEvents: []SightingEvent{
			{ID: "e-noncorr-1@2026-12-01", Day: "2026-12-01", Quote: "noncorr event"},
			{ID: "e-missing-cold-1@2026-12-05", Day: "2026-12-05", Quote: "unknown event 1"},
			{ID: "e-missing-cold-2@2026-12-09", Day: "2026-12-09", Quote: "unknown event 2"},
		},
		RecentViol14d:   3,
		LastViolationAt: "2026-12-09",
	}

	beforeHash := ls.Hash()

	rep1, shadowLS1 := ComputeViolationShadow(ls, st, asOf)
	rep2, _ := ComputeViolationShadow(ls, st, asOf)

	if ls.Hash() != beforeHash {
		t.Fatalf("ComputeViolationShadow mutated input ledger state")
	}

	b1, err := json.Marshal(rep1)
	if err != nil {
		t.Fatalf("marshal rep1: %v", err)
	}
	b2, err := json.Marshal(rep2)
	if err != nil {
		t.Fatalf("marshal rep2: %v", err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("ComputeViolationShadow is non-deterministic across repeated runs:\nrun1=%s\nrun2=%s", b1, b2)
	}
	if strings.Contains(string(b1), secretQuote) || strings.Contains(string(b1), secretRuleText) {
		t.Fatalf("shadow report leaked quote or rule text: %s", b1)
	}

	if rep1.RulesScanned != 5 || rep1.RulesWithViolations != 5 {
		t.Fatalf("scanned=%d with_violations=%d, want 5 / 5", rep1.RulesScanned, rep1.RulesWithViolations)
	}
	if rep1.AffectedRulesCount != 3 {
		t.Fatalf("AffectedRulesCount = %d, want 3 (highstart, hard-floor, unknowns); report=%+v", rep1.AffectedRulesCount, rep1)
	}
	if rep1.AffectedEventsCount != 7 {
		t.Fatalf("AffectedEventsCount = %d, want 7 (3 + 3 + 1); report=%+v", rep1.AffectedEventsCount, rep1)
	}
	if rep1.HighStartSustainedByOldCount != 1 || !slices.Equal(rep1.HighStartSustainedRuleIDs, []string{"lr-shadow-highstart"}) {
		t.Fatalf("HighStartSustained = %d (%v), want 1 ([lr-shadow-highstart])", rep1.HighStartSustainedByOldCount, rep1.HighStartSustainedRuleIDs)
	}
	if rep1.QualifiesByOldCount != 1 || rep1.WouldQualifyAfterCorrectionOnly != 0 {
		t.Fatalf("core15 hard floor qualification = (%d -> %d), want (1 -> 0)", rep1.QualifiesByOldCount, rep1.WouldQualifyAfterCorrectionOnly)
	}
	if rep1.QualifiesByOldViolationOnly != 1 || rep1.WouldQualifyAfterCorrectionOnlyViolationOnly != 0 {
		t.Fatalf("core15 violation-only qualification = (%d -> %d), want (1 -> 0)", rep1.QualifiesByOldViolationOnly, rep1.WouldQualifyAfterCorrectionOnlyViolationOnly)
	}
	// Rule C (2 confirmed corrections) + Rule E (2 unresolvable upper-bound events retained) still meet threshold and pass safety gates.
	if rep1.WouldEmitPromoteHardNow != 2 || !slices.Equal(rep1.WouldEmitPromoteHardNowIDs, []string{"lr-shadow-emit-now", "lr-shadow-unknowns"}) {
		t.Fatalf("WouldEmitPromoteHardNow = %d (%v), want 2 ([lr-shadow-emit-now lr-shadow-unknowns])", rep1.WouldEmitPromoteHardNow, rep1.WouldEmitPromoteHardNowIDs)
	}
	if rep1.HistoricalRepeatProposalCount != HistoricalRepeatProposalNA {
		t.Fatalf("HistoricalRepeatProposalCount = %q, want %q", rep1.HistoricalRepeatProposalCount, HistoricalRepeatProposalNA)
	}
	wantUnknowns := []string{"e-missing-cold-1@2026-12-05", "e-missing-cold-2@2026-12-09"}
	if rep1.UnknownEventCount != 2 || rep1.RulesWithUnknownEvents != 1 || !slices.Equal(rep1.UnknownEventIDs, wantUnknowns) {
		t.Fatalf("unknowns = count:%d rules:%d ids:%v, want 2 / 1 / %v", rep1.UnknownEventCount, rep1.RulesWithUnknownEvents, rep1.UnknownEventIDs, wantUnknowns)
	}

	// Verify shadow ledger retained unresolvable unknown events as upper-bound (count=2, never treated as excluded).
	rUnknownShadow := shadowLS1.Rules["lr-shadow-unknowns"]
	if rUnknownShadow == nil || EffectiveViolationCount(rUnknownShadow) != 2 || rUnknownShadow.ViolationCount != 2 {
		t.Fatalf("shadow ledger failed to retain unresolvable events as upper bound: %+v", rUnknownShadow)
	}
	// Verify shadow ledger cleared confirmed non-correction violations on Rule A.
	rHighShadow := shadowLS1.Rules["lr-shadow-highstart"]
	if rHighShadow == nil || EffectiveViolationCount(rHighShadow) != 0 || rHighShadow.LastViolationAt != "" {
		t.Fatalf("shadow ledger failed to clear confirmed non-correction violations: %+v", rHighShadow)
	}
}

func TestComputeViolationShadowDatelessOrphansMixedSlotAndCore15FloorDisqualification(t *testing.T) {
	const asOf = "2026-12-12"
	directEv := []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/orchard-direct", Day: asOf,
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman, Quote: "Always check latch pins before shipping.",
	}}

	st := &store.State{
		ActiveDays: []string{"2026-12-08", "2026-12-09", "2026-12-10", asOf},
		Entries: map[string]*entry.Entry{
			"i-bare-corr-1": {
				ID: "i-bare-corr-1", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
				Text: "Always verify crate moisture seals", Status: entry.Stable,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, Evidence: directEv,
			},
			"i-bare-corr-2": {
				ID: "i-bare-corr-2", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
				Text: "Always verify crate moisture seals", Status: entry.Stable,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, Evidence: directEv,
			},
			"i-bare-corr-dated": {
				ID: "i-bare-corr-dated", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
				Text: "Always verify crate latch seals", Status: entry.Stable, Last: "2026-12-09",
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, Evidence: directEv,
			},
			"e-noncorr-slot": {
				ID: "e-noncorr-slot", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Always verify latch pins", Status: entry.Stable,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, Evidence: directEv,
			},
			"e-corr-slot": {
				ID: "e-corr-slot", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
				Text: "Always verify latch pins", Status: entry.Stable,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, Evidence: directEv,
			},
		},
	}

	ls := NewState()
	// 1. Legacy bare dateless confirmed-correction ViolationIDs (ViolationEvents == nil, unbackedDelta == 0):
	// must preserve ViolationDays, LastViolationAt, RecentViol14d, and emit eligibility without false diff.
	ls.Rules["lr-bare-corr"] = &LedgerRule{
		ID:                 "lr-bare-corr",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		Text:               "Always verify crate moisture seals before loading",
		PermissionPolarity: PermissionRestrictOrVerify,
		EvidenceIDs:        []string{"i-bare-corr-1"},
		ViolationIDs:       []string{"i-bare-corr-1", "i-bare-corr-2"},
		ViolationCount:     2,
		ViolationDays:      []string{"2026-12-08", "2026-12-10"},
		RecentViol14d:      2,
		LastViolationAt:    "2026-12-10",
	}

	// 2. Legacy bare dateless unknown orphan ViolationIDs: must preserve dates/RecentViol14d as upper bound.
	ls.Rules["lr-bare-unknown"] = &LedgerRule{
		ID:                 "lr-bare-unknown",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusHard,
		Origin:             OriginExtracted,
		HardReason:         HardViolationPromoted,
		Text:               "Always verify irrigation tank pressure before opening valves",
		PermissionPolarity: PermissionRestrictOrVerify,
		EvidenceIDs:        []string{"i-bare-corr-1"},
		ViolationIDs:       []string{"i-missing-legacy-1", "i-missing-legacy-2"},
		ViolationCount:     2,
		ViolationDays:      []string{"2026-12-08", "2026-12-10"},
		RecentViol14d:      2,
		LastViolationAt:    "2026-12-10",
	}

	// 3. Mixed (day, quote) dedup slot: non-correction first, confirmed correction second -> slot kept as correction.
	ls.Rules["lr-mixed-slot-corr"] = &LedgerRule{
		ID:                 "lr-mixed-slot-corr",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		Text:               "Always inspect pallet latches before departure",
		PermissionPolarity: PermissionRestrictOrVerify,
		ViolationIDs:       []string{"e-noncorr-slot@2026-12-10", "e-corr-slot@2026-12-10"},
		ViolationCount:     1,
		ViolationDays:      []string{"2026-12-10"},
		ViolationEvents: []SightingEvent{
			{ID: "e-noncorr-slot@2026-12-10", Day: "2026-12-10", Quote: "Same latch quote"},
			{ID: "e-corr-slot@2026-12-10", Day: "2026-12-10", Quote: "Same latch quote"},
		},
		RecentViol14d:   1,
		LastViolationAt: "2026-12-10",
	}

	// 4. Mixed (day, quote) dedup slot: non-correction first, unknown second -> slot kept as unknown upper bound.
	ls.Rules["lr-mixed-slot-unknown"] = &LedgerRule{
		ID:                 "lr-mixed-slot-unknown",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		Text:               "Always inspect cold room gaskets before locking",
		PermissionPolarity: PermissionRestrictOrVerify,
		ViolationIDs:       []string{"e-noncorr-slot@2026-12-10", "e-missing-slot@2026-12-10"},
		ViolationCount:     1,
		ViolationDays:      []string{"2026-12-10"},
		ViolationEvents: []SightingEvent{
			{ID: "e-noncorr-slot@2026-12-10", Day: "2026-12-10", Quote: "Same gasket quote"},
			{ID: "e-missing-slot@2026-12-10", Day: "2026-12-10", Quote: "Same gasket quote"},
		},
		RecentViol14d:   1,
		LastViolationAt: "2026-12-10",
	}

	// 5. Bare dateless correction with e.Last set alongside an excluded non-correction -> keeps e.Last day.
	ls.Rules["lr-bare-partial"] = &LedgerRule{
		ID:                 "lr-bare-partial",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		Text:               "Always inspect greenhouse crate latches before stacking",
		PermissionPolarity: PermissionRestrictOrVerify,
		ViolationIDs:       []string{"e-noncorr-slot@2026-12-11", "i-bare-corr-dated"},
		ViolationCount:     2,
		ViolationDays:      []string{"2026-12-09", "2026-12-11"},
		RecentViol14d:      2,
		LastViolationAt:    "2026-12-11",
	}

	// 6. Core15 hard-floor exclusions: KindCognitivePattern and StandingDisqualified (no direct owner quotes)
	// must NOT count as qualified for core15 hard floor.
	ls.Rules["lr-hard-cognitive"] = &LedgerRule{
		ID:                 "lr-hard-cognitive",
		Kind:               KindCognitivePattern,
		Scope:              "global",
		Status:             StatusHard,
		Origin:             OriginUserAuthored,
		HardReason:         HardUserConfirmed,
		ConfirmedBy:        "user",
		Text:               "Always double check orchard drainage slopes before planting",
		PermissionPolarity: PermissionRestrictOrVerify,
		EvidenceIDs:        []string{"i-bare-corr-1"},
	}
	ls.Rules["lr-hard-no-quote-disqualified"] = &LedgerRule{
		ID:                 "lr-hard-no-quote-disqualified",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusHard,
		Origin:             OriginExtracted,
		HardReason:         HardViolationPromoted,
		Text:               "Always double check greenhouse fan belts before summer",
		PermissionPolarity: PermissionRestrictOrVerify,
		ViolationIDs:       []string{"i-missing-nq-1@2026-12-09", "i-missing-nq-2@2026-12-10"},
		ViolationCount:     2,
		ViolationDays:      []string{"2026-12-09", "2026-12-10"},
		RecentViol14d:      2,
		LastViolationAt:    "2026-12-10",
	}

	rep, shadowLS := ComputeViolationShadow(ls, st, asOf)

	rBareCorr := shadowLS.Rules["lr-bare-corr"]
	if rBareCorr == nil || rBareCorr.RecentViol14d != 2 || rBareCorr.LastViolationAt != "2026-12-10" || !slices.Equal(rBareCorr.ViolationDays, []string{"2026-12-08", "2026-12-10"}) {
		t.Fatalf("bare dateless confirmed-correction orphan lost dates/recent14d: %+v", rBareCorr)
	}
	if !slices.Contains(rep.WouldEmitPromoteHardNowIDs, "lr-bare-corr") {
		t.Fatalf("lr-bare-corr should remain in WouldEmitPromoteHardNowIDs, got %v", rep.WouldEmitPromoteHardNowIDs)
	}
	for _, d := range rep.AffectedRules {
		if d.RuleID == "lr-bare-corr" {
			t.Fatalf("lr-bare-corr with 0 excluded events should not appear in AffectedRules: %+v", d)
		}
	}

	rBareUnk := shadowLS.Rules["lr-bare-unknown"]
	if rBareUnk == nil || rBareUnk.RecentViol14d != 2 || rBareUnk.LastViolationAt != "2026-12-10" {
		t.Fatalf("bare dateless unknown orphan lost dates/recent14d: %+v", rBareUnk)
	}
	// Only lr-bare-unknown qualifies for core15 hard floor (lr-hard-cognitive and lr-hard-no-quote-disqualified excluded).
	if rep.QualifiesByOldCount != 1 || rep.WouldQualifyAfterCorrectionOnly != 1 {
		t.Fatalf("core15 hard floor qualification = (%d -> %d), want (1 -> 1)", rep.QualifiesByOldCount, rep.WouldQualifyAfterCorrectionOnly)
	}

	rMixedCorr := shadowLS.Rules["lr-mixed-slot-corr"]
	if rMixedCorr == nil || EffectiveViolationCount(rMixedCorr) != 1 || rMixedCorr.RecentViol14d != 1 {
		t.Fatalf("mixed (day,quote) slot with correction second must be conservatively kept: %+v", rMixedCorr)
	}
	for _, d := range rep.AffectedRules {
		if d.RuleID == "lr-mixed-slot-corr" {
			t.Fatalf("lr-mixed-slot-corr should not be marked affected when correction keeps the slot: %+v", d)
		}
	}

	rMixedUnk := shadowLS.Rules["lr-mixed-slot-unknown"]
	if rMixedUnk == nil || EffectiveViolationCount(rMixedUnk) != 1 || rMixedUnk.RecentViol14d != 1 {
		t.Fatalf("mixed (day,quote) slot with unknown second must be conservatively kept: %+v", rMixedUnk)
	}
	if !slices.Contains(rep.UnknownEventIDs, "e-missing-slot@2026-12-10") {
		t.Fatalf("expected e-missing-slot@2026-12-10 in UnknownEventIDs, got %v", rep.UnknownEventIDs)
	}

	rBarePartial := shadowLS.Rules["lr-bare-partial"]
	if rBarePartial == nil || rBarePartial.RecentViol14d != 1 || rBarePartial.LastViolationAt != "2026-12-09" || !slices.Equal(rBarePartial.ViolationDays, []string{"2026-12-09"}) {
		t.Fatalf("bare dateless correction with e.Last should preserve 2026-12-09 while excluding non-correction: %+v", rBarePartial)
	}
}
