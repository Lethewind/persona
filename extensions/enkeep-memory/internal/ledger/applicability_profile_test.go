package ledger

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRuleMemoryClassV06PreservingCoreProfile(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"synth-core-1": {
			ID:     "synth-core-1",
			Facet:  entry.Persona,
			Type:   "role",
			Status: entry.Stable,
			Origin: entry.SelfReport,
			Text:   "Maintains an experimental terrace herbarium on weekends",
			Count:  3,
			First:  "2026-10-01",
			Last:   "2026-12-01",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chats/herb-1", Day: "2026-10-15", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Always check terrace herbarium moisture labels"},
				{Source: entry.SrcAgent, Ref: "agents/herb-2", Day: "2026-11-05", SessionClass: entry.SessionCodingAgent, Role: "user", Who: entry.WhoSelf, Quote: "Always check terrace herbarium moisture labels"},
				{Source: entry.SrcAssistant, Ref: "chats/herb-3", Day: "2026-12-01", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Always check terrace herbarium moisture labels"},
			},
		},
	}}

	coreUserRule := &LedgerRule{
		ID:             "lr-synth-core-user",
		Kind:           KindRule,
		Scope:          "global",
		Polarity:       PolarityCommunicate,
		Text:           "Always list synthetic herb cultivar notes before watering intervals",
		Status:         StatusActive,
		Origin:         OriginUserAuthored,
		EvidenceCount:  3,
		EvidenceIDs:    []string{"synth-core-1"},
		LastEvidenceAt: "2026-12-01",
		UserEdited:     true,
	}
	coreExtractedRule := &LedgerRule{
		ID:             "lr-synth-core-ext",
		Kind:           KindRule,
		Scope:          "global",
		Polarity:       PolarityCheck,
		Text:           "Never skip terrace herbarium moisture label verification",
		Status:         StatusActive,
		Origin:         OriginExtracted,
		EvidenceCount:  3,
		EvidenceIDs:    []string{"synth-core-1"},
		LastEvidenceAt: "2026-12-01",
	}
	adhocRule := &LedgerRule{
		ID:             "lr-synth-adhoc-1",
		Kind:           KindRule,
		Scope:          "global",
		Polarity:       PolarityCheck,
		Text:           "One-off fix for synthetic demo build #0000 after expired test cert",
		Status:         StatusActive,
		Origin:         OriginExtracted,
		EvidenceCount:  3,
		EvidenceIDs:    []string{"synth-core-1"},
		LastEvidenceAt: "2026-12-01",
	}

	s := &State{
		Rules: map[string]*LedgerRule{
			coreUserRule.ID:      coreUserRule,
			coreExtractedRule.ID: coreExtractedRule,
			adhocRule.ID:         adhocRule,
		},
	}

	// Legacy behavior must stay byte-identical (core_profile-only falls through to ephemeral).
	if got := RuleMemoryClassV06(coreUserRule, st); got != entry.ClassEphemeral {
		t.Fatalf("legacy RuleMemoryClassV06(user) = %q, want %q", got, entry.ClassEphemeral)
	}
	if got := RuleMemoryClassV06(coreExtractedRule, st); got != entry.ClassEphemeral {
		t.Fatalf("legacy RuleMemoryClassV06(ext) = %q, want %q", got, entry.ClassEphemeral)
	}
	// Applicability profile preserves core_profile classification.
	if got := RuleMemoryClassV06PreservingCoreProfile(coreUserRule, st); got != entry.ClassCoreProfile {
		t.Fatalf("RuleMemoryClassV06PreservingCoreProfile(user) = %q, want %q", got, entry.ClassCoreProfile)
	}
	if got := RuleMemoryClassV06PreservingCoreProfile(coreExtractedRule, st); got != entry.ClassCoreProfile {
		t.Fatalf("RuleMemoryClassV06PreservingCoreProfile(ext) = %q, want %q", got, entry.ClassCoreProfile)
	}
	// Hard safety gate: adhoc incident shell still classifies as ephemeral even when preserving core_profile.
	if got := RuleMemoryClassV06PreservingCoreProfile(adhocRule, st); got != entry.ClassEphemeral {
		t.Fatalf("adhoc incident shell class = %q, want %q", got, entry.ClassEphemeral)
	}

	pol := Policy{StandingAutoPromoteMode: StandingAutoPromoteActive}
	legacyItems := s.ExportResidentWithOptions(st, "2026-12-09", pol, ExportOptions{
		UnifiedLine:              false,
		PreserveCoreProfileClass: false,
	})
	legacyByID := map[string]entry.ResidentLedgerItem{}
	for _, it := range legacyItems {
		legacyByID[it.ID] = it
	}
	if it, ok := legacyByID[coreUserRule.ID]; !ok || it.MemoryClassV06 != string(entry.ClassEphemeral) {
		t.Fatalf("legacy user core rule = (%+v, ok=%v), want MemoryClassV06=ephemeral", it, ok)
	}
	if it, ok := legacyByID[coreExtractedRule.ID]; !ok || it.MemoryClassV06 != string(entry.ClassEphemeral) || !it.StandingDisqualified {
		t.Fatalf("legacy extracted core rule = (class=%q disq=%v ok=%v), want (ephemeral, true, true)",
			it.MemoryClassV06, it.StandingDisqualified, ok)
	}

	appItems := s.ExportResidentWithOptions(st, "2026-12-09", pol, ExportOptions{
		UnifiedLine:              true,
		PreserveCoreProfileClass: true,
	})
	appByID := map[string]entry.ResidentLedgerItem{}
	for _, it := range appItems {
		appByID[it.ID] = it
	}
	if it, ok := appByID[coreUserRule.ID]; !ok || it.MemoryClassV06 != string(entry.ClassCoreProfile) || it.StandingDisqualified {
		t.Fatalf("applicability user core rule = (class=%q disq=%v ok=%v), want (core_profile, false, true)",
			it.MemoryClassV06, it.StandingDisqualified, ok)
	}
	if it, ok := appByID[coreExtractedRule.ID]; !ok || it.MemoryClassV06 != string(entry.ClassCoreProfile) || it.StandingDisqualified {
		t.Fatalf("applicability extracted core rule = (class=%q disq=%v ok=%v), want (core_profile, false, true)",
			it.MemoryClassV06, it.StandingDisqualified, ok)
	}
	if _, ok := appByID[adhocRule.ID]; ok {
		t.Fatalf("applicability adhoc rule must be withheld from resident/recall export under Tier 0 safety floor")
	}
	allByID := map[string]entry.ResidentLedgerItem{}
	for _, it := range s.ExportAllWithOptions(st, "2026-12-09", pol, ExportOptions{
		UnifiedLine:              true,
		PreserveCoreProfileClass: true,
	}) {
		allByID[it.ID] = it
	}
	if it, ok := allByID[adhocRule.ID]; !ok || it.MemoryClassV06 != string(entry.ClassEphemeral) || !it.StandingDisqualified {
		t.Fatalf("applicability adhoc rule in ExportAll = (class=%q disq=%v ok=%v), want (ephemeral, true, true)",
			it.MemoryClassV06, it.StandingDisqualified, ok)
	}
}

func TestApplicabilityPreservesOldWorkflowPolicyFromQuietDecay(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"synth-wf-old": {
			ID:             "synth-wf-old",
			Facet:          entry.Workflow,
			Status:         entry.Stable,
			Origin:         entry.Behavior,
			MemoryClassV06: entry.ClassWorkflowPolicy,
			Choice:         "Never skip rinsing glass beakers with distilled water before weighing",
			Count:          3,
			First:          "2026-07-01",
			Last:           "2026-08-20",
			Scopes:         []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chats/wf-1", Day: "2026-07-10", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Never skip rinsing glass beakers"},
				{Source: entry.SrcAgent, Ref: "agents/wf-2", Day: "2026-08-01", SessionClass: entry.SessionCodingAgent, Role: "user", Who: entry.WhoSelf, Quote: "Never skip rinsing glass beakers"},
				{Source: entry.SrcAssistant, Ref: "chats/wf-3", Day: "2026-08-20", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Never skip rinsing glass beakers"},
			},
		},
	}}
	wfRule := &LedgerRule{
		ID:             "lr-synth-wf-old",
		Kind:           KindRule,
		Scope:          "global",
		Polarity:       PolarityCheck,
		Text:           "Never skip rinsing glass beakers with distilled water before weighing",
		Status:         StatusActive,
		Origin:         OriginExtracted,
		EvidenceCount:  3,
		EvidenceIDs:    []string{"synth-wf-old"},
		LastEvidenceAt: "2026-08-20",
	}
	s := &State{Rules: map[string]*LedgerRule{wfRule.ID: wfRule}}
	pol := Policy{StandingAutoPromoteMode: StandingAutoPromoteActive}

	// Legacy enforces 60-day quiet decay (2026-08-20 -> 2026-12-09 = 111d >= 60d -> disqualified).
	legItems := s.ExportResidentWithOptions(st, "2026-12-09", pol, ExportOptions{UnifiedLine: false, PreserveCoreProfileClass: false})
	if len(legItems) != 1 || !legItems[0].StandingDisqualified {
		t.Fatalf("legacy old workflow_policy = %+v, want StandingDisqualified=true", legItems)
	}
	// Applicability removes category-based 60-day quiet decay -> remains qualified.
	appItems := s.ExportResidentWithOptions(st, "2026-12-09", pol, ExportOptions{UnifiedLine: true, PreserveCoreProfileClass: true})
	if len(appItems) != 1 || appItems[0].StandingDisqualified {
		t.Fatalf("applicability old workflow_policy = %+v, want StandingDisqualified=false", appItems)
	}
}
