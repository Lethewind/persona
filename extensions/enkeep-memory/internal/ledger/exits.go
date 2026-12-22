package ledger

import (
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// ExportResident projects all active and hard ledger rules into the Stage 0 frozen
// []entry.ResidentLedgerItem view for downstream memsrc compilation with zero circular imports.
// Proposed (including TrustLevel="hypothesis" seeds), demoted, retired, tombstoned, and merged rules are excluded.
// Legacy StatusActive rules failing strict standing eligibility remain StatusActive for recall/hot-slot with StandingDisqualified=true.
func ExportResident(s *State) []entry.ResidentLedgerItem {
	return s.ExportResident()
}

// ExportResident returns resident-eligible (active/hard, unmerged) rules as []entry.ResidentLedgerItem.
func (s *State) ExportResident() []entry.ResidentLedgerItem {
	return s.ExportResidentAsOf("")
}

// ExportResidentAsOf returns resident/recall-active (active/hard, unmerged, non-tombstoned) rules with
// RecentViol14d and v0.6 standing/hot-slot metadata computed as of asOfDay under DefaultPolicy().
func (s *State) ExportResidentAsOf(asOfDay string) []entry.ResidentLedgerItem {
	return s.ExportResidentWithPolicy(nil, asOfDay, DefaultPolicy())
}

// ExportResidentWithPolicy returns active/hard (and in active mode, 7-day Band 0 hot-slot) rules projected as
// []entry.ResidentLedgerItem under pol. Legacy StatusActive rules failing strict standing eligibility are exported with
// StandingDisqualified=true so they stay in recall while being excluded from permanent standing.
func (s *State) ExportResidentWithPolicy(st *store.State, asOfDay string, pol Policy) []entry.ResidentLedgerItem {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	pol = pol.Normalized()
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	batch := newExportBatchCtx(s, st, asOf, pol, false)
	return exportFilteredWithBatch(s, st, asOf, pol, false, batch, func(r *LedgerRule) bool {
		return s.keepResidentExportRuleWith(r, st, asOf, pol, false, batch)
	})
}

// keepResidentExportRule is the single inclusion predicate for resident/recall
// exports. With the rollout switch off it is exactly the legacy active/hard plus
// Band 0 hot-slot rule. When enabled it admits every tier accepted by the unified
// visibility classifier, including qualified non-global proposed rules.
func (s *State) keepResidentExportRule(r *LedgerRule, st *store.State, asOf string, pol Policy, preserveCoreProfile bool) bool {
	return s.keepResidentExportRuleWith(r, st, asOf, pol, preserveCoreProfile, nil)
}

func (s *State) keepResidentExportRuleWith(r *LedgerRule, st *store.State, asOf string, pol Policy, preserveCoreProfile bool, batch *exportBatchCtx) bool {
	if r == nil || r.MergedInto != "" || strings.TrimSpace(r.EffectiveText()) == "" {
		return false
	}
	if s.IsRuleTombstoned(r) {
		return false
	}
	recallTier1 := RecallTier1Enabled()
	if batch != nil {
		recallTier1 = batch.recallTier1
	}
	if !recallTier1 {
		if r.Status.StandingEligible() {
			return true
		}
		// High-start corrections in active mode enter Band 0 hot slot (7d TTL)
		// with StandingDisqualified=true and HotSlotEligible=true (never permanent standing).
		return r.Status == StatusProposed && s.hotSlotEligibleWith(r, st, asOf, pol, preserveCoreProfile, batch)
	}
	vis := s.classifyVisibilityWithBatch(r, st, asOf, pol, preserveCoreProfile, batch)
	return vis.RecallEligible
}

// ExportStandingAsOf returns ONLY rules qualified for permanent standing
// (user/seed-confirmed or passing multi-week/multi-scene eligibility; excluding legacy non-qualifying StatusActive rules,
// tombstoned rules, grant_or_relax rules, and shadow-held auto-promotions).
func (s *State) ExportStandingAsOf(st *store.State, asOfDay string, pol Policy) []entry.ResidentLedgerItem {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	pol = pol.Normalized()
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	batch := newExportBatchCtx(s, st, asOf, pol, false)
	return exportFilteredWithBatch(s, st, asOf, pol, false, batch, func(r *LedgerRule) bool {
		if r.MergedInto != "" || strings.TrimSpace(r.EffectiveText()) == "" {
			return false
		}
		return s.standingQualifiedWithBatch(r, st, asOf, pol, batch)
	})
}

// ExportResident returns resident-eligible items from the holder's current read-only snapshot.
func (h *Holder) ExportResident() []entry.ResidentLedgerItem {
	return h.Snapshot().ExportResident()
}

// ExportResidentWithPolicy returns items from the holder's current read-only snapshot under pol.
func (h *Holder) ExportResidentWithPolicy(st *store.State, asOfDay string, pol Policy) []entry.ResidentLedgerItem {
	return h.Snapshot().ExportResidentWithPolicy(st, asOfDay, pol)
}

// ExportAll projects all unmerged live and demoted rules (including proposed and demoted) into
// []entry.ResidentLedgerItem so downstream ExitTrace accounting can report exact exclusion reasons.
func (s *State) ExportAll() []entry.ResidentLedgerItem {
	return s.ExportAllAsOf("")
}

// ExportAllAsOf projects all unmerged non-retired rules as of asOfDay.
func (s *State) ExportAllAsOf(asOfDay string) []entry.ResidentLedgerItem {
	return s.ExportAllWithPolicy(nil, asOfDay, DefaultPolicy())
}

// ExportAllWithPolicy projects all unmerged non-retired rules as of asOfDay under pol.
func (s *State) ExportAllWithPolicy(st *store.State, asOfDay string, pol Policy) []entry.ResidentLedgerItem {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	pol = pol.Normalized()
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	batch := newExportBatchCtx(s, st, asOf, pol, false)
	return exportFilteredWithBatch(s, st, asOf, pol, false, batch, func(r *LedgerRule) bool {
		return r.MergedInto == "" && r.Status != StatusRetired && strings.TrimSpace(r.EffectiveText()) != ""
	})
}

func exportFilteredWith(s *State, st *store.State, asOf string, pol Policy, keep func(*LedgerRule) bool) []entry.ResidentLedgerItem {
	return exportFilteredWithOptions(s, st, asOf, pol, false, keep)
}

func exportFilteredWithOptions(s *State, st *store.State, asOf string, pol Policy, preserveCoreProfile bool, keep func(*LedgerRule) bool) []entry.ResidentLedgerItem {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	batch := newExportBatchCtx(s, st, asOf, pol, preserveCoreProfile)
	return exportFilteredWithBatch(s, st, asOf, pol, preserveCoreProfile, batch, keep)
}

func exportFilteredWithBatch(s *State, st *store.State, asOf string, pol Policy, preserveCoreProfile bool, batch *exportBatchCtx, keep func(*LedgerRule) bool) []entry.ResidentLedgerItem {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	rules := s.Sorted(keep)
	if len(rules) == 0 {
		return nil
	}
	if batch == nil {
		batch = newExportBatchCtx(s, st, asOf, pol, preserveCoreProfile)
	}
	out := make([]entry.ResidentLedgerItem, 0, len(rules))
	for _, r := range rules {
		out = append(out, toResidentItemWithBatch(s, st, r, asOf, pol, preserveCoreProfile, batch))
	}
	return out
}

func toResidentItemWith(s *State, st *store.State, r *LedgerRule, asOfDay string, pol Policy) entry.ResidentLedgerItem {
	return toResidentItemWithOptions(s, st, r, asOfDay, pol, false)
}

func toResidentItemWithOptions(s *State, st *store.State, r *LedgerRule, asOfDay string, pol Policy, preserveCoreProfile bool) entry.ResidentLedgerItem {
	return toResidentItemWithBatch(s, st, r, asOfDay, pol, preserveCoreProfile, nil)
}

func toResidentItemWithBatch(s *State, st *store.State, r *LedgerRule, asOfDay string, pol Policy, preserveCoreProfile bool, batch *exportBatchCtx) entry.ResidentLedgerItem {
	compact := strings.TrimSpace(r.CompactText)
	if compact == "" {
		if poles := compactPolesText(r.Poles); poles != "" {
			compact = poles
		}
	}
	covered := r.BaseEvidenceIDs()

	var cats []string
	originSpace := strings.TrimSpace(r.OriginSpace)
	if r.GuardrailExempt && r.Kind == KindGuardrail {
		cats = nil
		originSpace = ""
	} else if len(r.Categories) > 0 {
		cats = slices.Clone(r.Categories)
		sort.Strings(cats)
	}

	recent14d := r.RecentViol14d
	if asOfDay != "" {
		recent14d = CountRecentViolations(r, asOfDay, RecentViolationDays)
	}

	standingDisqualified := false
	standingDisqualifiedReason := ""
	if r.Status.StandingEligible() {
		var qualified bool
		qualified, standingDisqualifiedReason = s.standingQualifiedWithReasonWith(r, st, asOfDay, pol, preserveCoreProfile, batch)
		standingDisqualified = !qualified
		if qualified {
			standingDisqualifiedReason = ""
		}
	} else {
		standingDisqualified = true
	}
	// Preserve the legacy projection byte-for-byte for ordinary active rules: detailed Scheme A
	// diagnostics stay internal. Automatic-hard failures carry their exact shared reason; tombstone
	// removals are reported separately by the carrier pre-filter as excluded/ledger_tombstoned.
	switch standingDisqualifiedReason {
	case entry.ExitReasonAutoHardSafetyBlocked, entry.ExitReasonAutoHardNoUserQuote:
	default:
		standingDisqualifiedReason = ""
	}
	hotEligible := s.hotSlotEligibleWith(r, st, asOfDay, pol, preserveCoreProfile, batch)

	item := entry.ResidentLedgerItem{
		ID:                         r.ID,
		Kind:                       string(r.Kind),
		Scope:                      normalizeScope(r.Scope),
		Polarity:                   r.Polarity,
		Text:                       strings.TrimSpace(r.Text),
		CompactText:                compact,
		Exception:                  strings.TrimSpace(r.Exception),
		Status:                     string(r.Status),
		Origin:                     r.Origin,
		ConfirmedBy:                r.ConfirmedBy,
		HardReason:                 r.HardReason,
		GuardrailExempt:            r.GuardrailExempt,
		EvidenceCount:              r.EvidenceCount,
		ViolationCount:             EffectiveViolationCount(r),
		RecentViol14d:              recent14d,
		CounterCount:               r.CounterCount,
		CoveredIDs:                 covered,
		Categories:                 cats,
		OriginSpace:                originSpace,
		Subjects:                   slices.Clone(r.Subjects),
		LastEvidenceAt:             r.LastEvidenceAt,
		LastViolationAt:            r.LastViolationAt,
		UserEdited:                 r.UserEdited,
		StandingDisqualified:       standingDisqualified,
		StandingDisqualifiedReason: standingDisqualifiedReason,
		HotSlotEligible:            hotEligible,
		RankScore:                  rankScoreWith(s, r, st, asOfDay, batch),
		PermissionPolarity:         effectivePermissionPolarityWith(r, st, batch),
		SupersedesRuleID:           r.SupersedesRuleID,
		DemotedByConflict:          isSupersededByLiveRuleWith(s, r.ID, batch),
		MemoryClassV06:             string(ruleMemoryClassV06With(r, st, preserveCoreProfile, batch)),
	}
	recallTier1 := RecallTier1Enabled()
	if batch != nil {
		recallTier1 = batch.recallTier1
	}
	if recallTier1 {
		vis := s.classifyVisibilityWithBatch(r, st, asOfDay, pol, preserveCoreProfile, batch)
		// Keep the permanent-standing projection byte-identical: tier 2/3 active
		// and hard rules gain no additive carrier fields. Proposed rules and
		// recall-active legacy rules are never standing winners and may carry
		// the full projection.
		if vis.Tier == VisibilityTier1RecallActive || r.Status == StatusProposed {
			item.VisibilityTier = int(vis.Tier)
			item.RecallQualified = vis.RecallQualified
			if !item.HotSlotEligible {
				// Band 0 winners keep their legacy carrier text metadata so the
				// standing compiler and byte budget see exactly the old input.
				item.ScenarioTags = entry.NormalizeScenarioTags(r.ScenarioTags)
				item.Situation = strings.TrimSpace(r.Situation)
			}
		}
		if vis.Tier == VisibilityTier1RecallActive && !item.HotSlotEligible {
			proj := projectLedgerBackingWith(r, st, batch)
			item.BackingFacet = proj.Facet
			item.Subjects = proj.MergeSubjects(item.Subjects)
			if item.Situation == "" && !r.UserEdited {
				item.Situation = proj.Situation
			}
			item.Action = proj.Action
			if item.Exception == "" && !r.UserEdited {
				item.Exception = proj.Exception
			}
		}
	}
	return item
}

// TombstonedItemExitTrace is the text-free exit trace for a ledger carrier item removed by the
// consumer-side tombstone filter.
func TombstonedItemExitTrace(it entry.ResidentLedgerItem) entry.ExitTraceItem {
	kind := "ledger_rule"
	normalizedKind := strings.ToLower(strings.TrimSpace(it.Kind))
	if normalizedKind == entry.LedgerKindGuardrail || it.GuardrailExempt {
		kind = "guardrail"
	}
	return entry.ExitTraceItem{
		ID:            it.ID,
		Kind:          kind,
		Disposition:   entry.ExitDispExcluded,
		ExcludeReason: entry.ExitReasonLedgerTombstoned,
	}
}

func latestStateDay(s *State) string {
	best := ""
	for _, r := range s.Rules {
		if r == nil {
			continue
		}
		if r.LastEvidenceAt > best {
			best = r.LastEvidenceAt
		}
		if r.LastViolationAt > best {
			best = r.LastViolationAt
		}
	}
	return best
}
