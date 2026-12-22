package ledger

// v0.6 -> 0.5.4 lossless rollback of ledger-state.json.
//
// The rollback runs while the 0.6 binary is still installed. It removes every v0.6-only omitempty field so a
// 0.5.4 reader sees exactly the legacy fields it wrote itself, and it reverts every automatic v0.6 promotion
// by its recorded PromotionBasis.Method (not by migration batch), so promotions made by daily runs after the
// migration are reverted too. Rules, evidence, violations, counters, user edits and the shared lineage
// tombstones (rejected_lineages) are kept untouched.

// IsAutoPromotionMethod reports whether a PromotionBasis method records an automatic v0.6 promotion
// (as opposed to a user or seed confirmation).
func IsAutoPromotionMethod(method string) bool {
	return method == PromotionMethod1107Strict || method == PromotionMethod2w2sRelaxed
}

// explicitlyConfirmed reports whether r holds an explicit user or confirmed-seed decision that a rollback must
// keep. Unlike IsUserOrSeedConfirmed it does not treat a wording edit (UserEdited) as a status confirmation.
func explicitlyConfirmed(r *LedgerRule) bool {
	if r == nil {
		return false
	}
	if r.Origin == OriginUserAuthored || r.Origin == OriginSeedConfirmed {
		return true
	}
	if r.ConfirmedBy == "user" || r.ConfirmedBy == "seed" {
		return true
	}
	return r.HardReason == HardUserConfirmed || r.HardReason == HardSeedHard
}

// RollbackV06Stats counts what RollbackV06 changed.
type RollbackV06Stats struct {
	RulesScanned            int      `json:"rules_scanned"`
	RulesStripped           int      `json:"rules_stripped"`              // rules that carried any v0.6-only field
	AutoPromotionsReverted  int      `json:"auto_promotions_reverted"`    // active/hard -> proposed by PromotionBasis.Method
	HardEscalationsReverted int      `json:"hard_escalations_reverted"`   // violation_promoted hard -> active
	TombstonesPreserved     int      `json:"tombstones_preserved"`        // rejected_lineages kept as-is
	RevertedRuleIDs         []string `json:"reverted_rule_ids,omitempty"` // anonymous rule IDs only
}

// Changed reports whether the rollback modified anything.
func (st RollbackV06Stats) Changed() bool {
	return st.RulesStripped > 0 || st.AutoPromotionsReverted > 0 || st.HardEscalationsReverted > 0
}

// RollbackV06 reverts s in place to 0.5.4 semantics (N-1). It is idempotent: a second call changes nothing.
//
//   - A rule whose PromotionBasis.Method is an automatic method and that holds no explicit user/seed
//     confirmation goes back to StatusProposed (ConfirmedBy/ConfirmedAt written by the promotion are cleared,
//     and a violation_promoted [硬] reason with it).
//   - Any remaining violation_promoted [硬] without explicit confirmation goes back to StatusActive: 0.5.4 never
//     escalates by itself, it only proposes rule_promote_hard.
//   - hydrated_days/hydrated_weeks/hydrated_scene_types/promotion_basis/permission_polarity/supersedes_rule_id/
//     review_by are cleared on every rule. Legacy distinct_days and all counters are never touched.
//   - rejected_lineages (mark_wrong / retire / reject tombstones) are preserved.
func (s *State) RollbackV06() RollbackV06Stats {
	var stats RollbackV06Stats
	if s == nil {
		return stats
	}
	s.init()
	stats.TombstonesPreserved = len(s.RejectedLineages)
	for _, r := range s.Sorted(nil) {
		stats.RulesScanned++
		reverted := false
		if r.PromotionBasis != nil && IsAutoPromotionMethod(r.PromotionBasis.Method) && !explicitlyConfirmed(r) &&
			(r.Status == StatusActive || r.Status == StatusHard) {
			r.Status = StatusProposed
			if r.ConfirmedBy == "evidence_auto" || r.ConfirmedBy == "" {
				r.ConfirmedBy = ""
				r.ConfirmedAt = ""
			}
			if r.HardReason == HardViolationPromoted {
				r.HardReason = ""
			}
			stats.AutoPromotionsReverted++
			reverted = true
		}
		if r.Status == StatusHard && r.HardReason == HardViolationPromoted && !explicitlyConfirmed(r) {
			r.Status = StatusActive
			r.HardReason = ""
			stats.HardEscalationsReverted++
			reverted = true
		}
		if reverted {
			stats.RevertedRuleIDs = append(stats.RevertedRuleIDs, r.ID)
		}
		if stripV06RuleFields(r) {
			stats.RulesStripped++
		}
	}
	return stats
}

// stripV06RuleFields clears every v0.6-only omitempty field of r and reports whether any was set.
func stripV06RuleFields(r *LedgerRule) bool {
	changed := len(r.HydratedDays) > 0 || len(r.HydratedWeeks) > 0 || len(r.HydratedSceneTypes) > 0 ||
		r.PromotionBasis != nil || r.PermissionPolarity != "" || r.SupersedesRuleID != "" || r.ReviewBy != ""
	r.HydratedDays = nil
	r.HydratedWeeks = nil
	r.HydratedSceneTypes = nil
	r.PromotionBasis = nil
	r.PermissionPolarity = ""
	r.SupersedesRuleID = ""
	r.ReviewBy = ""
	return changed
}

// HasV06Fields reports whether any rule in s still carries a v0.6-only field (used by rollback verification).
func (s *State) HasV06Fields() bool {
	if s == nil {
		return false
	}
	for _, r := range s.Rules {
		if r == nil {
			continue
		}
		if len(r.HydratedDays) > 0 || len(r.HydratedWeeks) > 0 || len(r.HydratedSceneTypes) > 0 ||
			r.PromotionBasis != nil || r.PermissionPolarity != "" || r.SupersedesRuleID != "" || r.ReviewBy != "" {
			return true
		}
	}
	return false
}
