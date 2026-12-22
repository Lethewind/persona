package ledger

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// All fixtures are synthetic, neutral English examples with zero personal data.

// legacy054WouldPromote replicates the 0.5.4 Record() auto-promotion predicate verbatim
// (account.go at 0.5.4: proposed, not a seed hypothesis, >= 2 legacy distinct days, not a guardrail).
func legacy054WouldPromote(r *LedgerRule) bool {
	return r != nil && r.MergedInto == "" && r.Status == StatusProposed && r.Origin != OriginSeedHypothesis &&
		len(r.DistinctDays) >= 2 && r.Kind != KindGuardrail
}

func buildRollbackFixture() *State {
	s := NewState()
	// Automatic standing promotion candidate: one legacy distinct day, three hydrated ISO weeks and two scene types.
	s.Rules["lr-prop-a"] = &LedgerRule{
		ID: "lr-prop-a", Kind: KindRule, Scope: "global",
		Text: "Verify harvest weights before pricing baskets", Status: StatusProposed, Origin: OriginExtracted,
		EvidenceIDs: []string{"i-a"}, EvidenceCount: 3, DistinctDays: []string{"2026-10-05"},
		HydratedDays:       []string{"2026-10-05", "2026-10-14", "2026-10-22"},
		HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
		FirstSeen:          "2026-10-05", LastEvidenceAt: "2026-10-22",
	}
	// A 0.5.4 evidence_auto active rule that v0.6 escalates to [硬] by repeated violations.
	s.Rules["lr-hard-a"] = &LedgerRule{
		ID: "lr-hard-a", Kind: KindRule, Scope: "global",
		Text: "Never water seedlings when frost is heavy", Status: StatusActive, Origin: OriginExtracted,
		ConfirmedBy: "evidence_auto", ConfirmedAt: "2026-10-06", EvidenceIDs: []string{"i-h"}, EvidenceCount: 4,
		DistinctDays: []string{"2026-10-05", "2026-10-06"}, HydratedDays: []string{"2026-10-05", "2026-10-14", "2026-10-22"},
		HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneHumanSession},
		ViolationCount:     2, ViolationDays: []string{"2026-10-20", "2026-10-22"},
		ViolationEvents: []SightingEvent{{ID: "vh1", Day: "2026-10-20"}, {ID: "vh2", Day: "2026-10-22"}},
		RecentViol14d:   2, FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-22", LastViolationAt: "2026-10-22",
	}
	// A user-confirmed red line: never touched by the rollback.
	s.Rules["lr-user-hard"] = &LedgerRule{
		ID: "lr-user-hard", Kind: KindRule, Scope: "global",
		Text: "Check gloves before pruning roses", Status: StatusHard, Origin: OriginUserAuthored,
		ConfirmedBy: "user", ConfirmedAt: "2026-09-01", HardReason: HardUserConfirmed,
		DistinctDays: []string{"2026-09-01"}, FirstSeen: "2026-09-01", LastEvidenceAt: "2026-09-01",
	}
	s.RejectedLineages = []entry.LineageTombstone{{
		LedgerRef: "lr-old", EvidenceIDs: []string{"i-old"}, MarkedBy: "hub_mark_wrong", MarkedAt: "2026-10-01",
	}}
	return s
}

// Rollback reverts every automatic v0.6 promotion by PromotionBasis.Method, steps engine [硬] down, strips
// every v0.6-only field, keeps post-migration rules, user edits and tombstones, and a 0.5.4 replay promotes nothing.
func TestRollbackV06_LosslessAndLegacyReplay(t *testing.T) {
	s := buildRollbackFixture()
	m := s.EvaluateAutoPromotions(nil, "2026-10-23", activePolicy())
	if r := s.Rules["lr-prop-a"]; r.Status != StatusActive || r.PromotionBasis == nil || !IsAutoPromotionMethod(r.PromotionBasis.Method) {
		t.Fatalf("fixture: expected automatic standing promotion, got %+v", r)
	}
	if len(m.HardCandidates) != 1 || m.HardCandidates[0].RuleID != "lr-hard-a" {
		t.Fatalf("fixture: expected lr-hard-a in HardCandidates, got %+v", m.HardCandidates)
	}
	if r := s.Rules["lr-hard-a"]; r.Status != StatusActive || r.HardReason != "" {
		t.Fatalf("fixture: active eval must not auto-escalate lr-hard-a, got %+v", r)
	}
	// Seed a legacy violation_promoted hard rule while preserving its 0.5.4 ConfirmedAt to test rollback.
	s.Rules["lr-hard-a"].Status = StatusHard
	s.Rules["lr-hard-a"].HardReason = HardViolationPromoted

	// Post-migration activity: a new rule from a daily sighting, a user wording edit and a mark_wrong tombstone.
	ar := RecordWithPolicy(s, ObservationEvent{
		EntryID: "i-new", Text: "Summarize pricing trade-offs before recommending a market stall",
		Day: "2026-10-24", Scene: "chats/persona-9", Source: entry.SrcAssistant, Role: "user",
		Authority: entry.AuthDirectSelfStatement,
	}, "2026-10-24", activePolicy())
	if ar.RuleID == "" {
		t.Fatal("fixture: post-migration sighting created no rule")
	}
	s.Rules["lr-prop-a"].Text = "Verify harvest weights before pricing any basket"
	s.Rules["lr-prop-a"].UserEdited = true
	s.RejectedLineages = append(s.RejectedLineages, entry.LineageTombstone{
		LedgerRef: "lr-wrong", EvidenceIDs: []string{"i-wrong"}, MarkedBy: "hub_mark_wrong", MarkedAt: "2026-10-24",
	})
	newRuleBefore := *s.Rules[ar.RuleID]

	stats := s.RollbackV06()
	if stats.AutoPromotionsReverted != 1 || stats.HardEscalationsReverted != 1 {
		t.Fatalf("rollback stats = %+v, want 1 auto promotion and 1 hard escalation reverted", stats)
	}
	if r := s.Rules["lr-prop-a"]; r.Status != StatusProposed || r.ConfirmedBy != "" || r.ConfirmedAt != "" {
		t.Fatalf("auto promotion not reverted to proposed: %+v", r)
	}
	if r := s.Rules["lr-hard-a"]; r.Status != StatusActive || r.HardReason != "" || r.ConfirmedBy != "evidence_auto" || r.ConfirmedAt != "2026-10-06" {
		t.Fatalf("engine [硬] not stepped back to its 0.5.4 active state: %+v", r)
	}
	if r := s.Rules["lr-user-hard"]; r.Status != StatusHard || r.HardReason != HardUserConfirmed || r.ConfirmedBy != "user" {
		t.Fatalf("user-confirmed [硬] must be kept: %+v", r)
	}
	if s.HasV06Fields() {
		t.Fatal("v0.6-only fields remain after rollback")
	}

	// 100% preservation: post-migration rule, user edit, tombstones and legacy counters.
	nr := s.Rules[ar.RuleID]
	if nr == nil || nr.Text != newRuleBefore.Text || nr.EvidenceCount != newRuleBefore.EvidenceCount ||
		len(nr.DistinctDays) != len(newRuleBefore.DistinctDays) {
		t.Fatalf("post-migration rule lost or changed: before=%+v after=%+v", newRuleBefore, nr)
	}
	if r := s.Rules["lr-prop-a"]; !r.UserEdited || r.Text != "Verify harvest weights before pricing any basket" {
		t.Fatalf("user edit lost: %+v", r)
	}
	if len(s.RejectedLineages) != 2 || stats.TombstonesPreserved != 2 {
		t.Fatalf("tombstones lost: %+v", s.RejectedLineages)
	}
	if got := s.Rules["lr-prop-a"].DistinctDays; len(got) != 1 || got[0] != "2026-10-05" {
		t.Fatalf("legacy distinct_days polluted: %v", got)
	}

	// 0.5.4 replay: the legacy Record() predicate promotes nothing extra.
	for id, r := range s.Rules {
		if legacy054WouldPromote(r) {
			t.Errorf("0.5.4 Record() replay would promote %s (distinct_days=%v)", id, r.DistinctDays)
		}
	}

	// The persisted document carries no v0.6-only keys.
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Rules map[string]map[string]any `json:"rules"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for id, fields := range doc.Rules {
		for _, k := range []string{"hydrated_days", "hydrated_weeks", "hydrated_scene_types", "promotion_basis",
			"permission_polarity", "supersedes_rule_id", "review_by"} {
			if _, ok := fields[k]; ok {
				t.Errorf("rule %s still serializes v0.6 key %q", id, k)
			}
		}
	}

	// Idempotent: a second rollback changes nothing.
	again := s.RollbackV06()
	if again.Changed() {
		t.Fatalf("second rollback changed state: %+v", again)
	}
	raw2, _ := json.Marshal(s)
	if string(raw) != string(raw2) {
		t.Fatal("second rollback changed the serialized ledger")
	}
}

// Shadow mode leaves nothing to revert: no PromotionBasis is ever written and statuses stay as they were.
func TestRollbackV06_ShadowModeHasNothingToRevert(t *testing.T) {
	s := buildRollbackFixture()
	m := s.EvaluateAutoPromotions(nil, "2026-10-23", shadowPolicy())
	if len(m.StandingCandidates) == 0 || len(m.HardCandidates) == 0 {
		t.Fatalf("fixture: shadow manifest should list candidates, got %+v", m)
	}
	stats := s.RollbackV06()
	if stats.AutoPromotionsReverted != 0 || stats.HardEscalationsReverted != 0 {
		t.Fatalf("shadow mode produced promotions to revert: %+v", stats)
	}
	if s.Rules["lr-prop-a"].Status != StatusProposed || s.Rules["lr-hard-a"].Status != StatusActive {
		t.Fatal("shadow mode changed statuses")
	}
}

func TestStepDownHard_AllHardOrigins(t *testing.T) {
	s := buildRollbackFixture()
	if !s.PromoteHard("lr-hard-a", HardViolationPromoted, "2026-10-23") {
		t.Fatal("fixture: failed to seed legacy violation_promoted rule")
	}
	s.Rules["lr-seed-hard"] = &LedgerRule{
		ID: "lr-seed-hard", Kind: KindRule, Scope: "global",
		Text: "Run schema verification before applying migrations", Status: StatusHard, Origin: OriginSeedConfirmed,
		ConfirmedBy: "seed", ConfirmedAt: "2026-09-01", HardReason: HardSeedHard,
		DistinctDays: []string{"2026-09-01"}, FirstSeen: "2026-09-01", LastEvidenceAt: "2026-09-01",
	}
	s.Rules["lr-legacy-hard"] = &LedgerRule{
		ID: "lr-legacy-hard", Kind: KindRule, Scope: "global",
		Text: "Verify container image digests before release promotion", Status: StatusHard, Origin: OriginExtracted,
		ConfirmedBy: "user", ConfirmedAt: "2026-09-01", HardReason: "",
		DistinctDays: []string{"2026-09-01"}, FirstSeen: "2026-09-01", LastEvidenceAt: "2026-09-01",
	}

	for _, id := range []string{"lr-hard-a", "lr-user-hard", "lr-seed-hard", "lr-legacy-hard"} {
		if !s.StepDownHard(id, "2026-10-24") {
			t.Fatalf("%s: explicit manual StepDownHard must succeed", id)
		}
		r := s.Rules[id]
		if r.Status != StatusActive || r.HardReason != "" || r.ConfirmedAt != "2026-10-24" {
			t.Fatalf("%s: unexpected step-down result: %+v", id, r)
		}
	}
	if s.UpdatedAt != "2026-10-24" {
		t.Fatalf("UpdatedAt = %q, want 2026-10-24", s.UpdatedAt)
	}
	if s.StepDownHard("lr-hard-a", "2026-10-25") {
		t.Fatal("step-down must be a no-op on an active rule")
	}
	if s.StepDownHard("lr-prop-a", "2026-10-25") {
		t.Fatal("step-down must be a no-op on a proposed rule")
	}
}

func TestShadowPending_DoesNotMutate(t *testing.T) {
	s := buildRollbackFixture()
	before, _ := json.Marshal(s)
	standing, hard, _ := s.ShadowPending(nil, "2026-10-23")
	if standing != 1 || hard != 1 {
		t.Fatalf("ShadowPending standing=%d hard=%d, want 1/1", standing, hard)
	}
	after, _ := json.Marshal(s)
	if string(before) != string(after) {
		t.Fatal("ShadowPending mutated the ledger")
	}
}
