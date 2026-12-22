package ledger

import (
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	// HistoricalRepeatProposalNA is reported when no proposal WAL/audit history
	// exists to compute historical repeat emission counts.
	HistoricalRepeatProposalNA = "N/A"
	// HistoricalRepeatProposalNoWALReason identifies why historical repeat counts
	// are unavailable.
	HistoricalRepeatProposalNoWALReason = "no_proposal_wal"
	// ColdTierUpperBoundNote explains that unresolvable and cold-tier violation
	// events are conservatively retained as upper-bound counts rather than treated
	// as confirmed exclusions.
	ColdTierUpperBoundNote = "unresolvable_and_cold_events_retained_as_upper_bound"
)

// ViolationShadowRuleDiff is a strictly content-free per-rule comparison between
// persisted violation counts and correction-only in-memory recomputation.
// It never includes quotes, rule text, titles, or entry bodies.
type ViolationShadowRuleDiff struct {
	RuleID                          string     `json:"rule_id"`
	Status                          RuleStatus `json:"status"`
	OldViolationCount               int        `json:"old_violation_count"`
	NewViolationCountUpperBound     int        `json:"new_violation_count_upper_bound"`
	DeltaViolationCount             int        `json:"delta_violation_count"`
	ConfirmedCorrectionEvents       int        `json:"confirmed_correction_events"`
	ExcludedNonCorrectionEvents     int        `json:"excluded_non_correction_events"`
	UnknownEventCount               int        `json:"unknown_event_count"`
	UnknownEventIDs                 []string   `json:"unknown_event_ids,omitempty"`
	OldRecentViol14d                int        `json:"old_recent_viol_14d"`
	NewRecentViol14dUpperBound      int        `json:"new_recent_viol_14d_upper_bound"`
	OldHighStart                    bool       `json:"old_high_start"`
	NewHighStart                    bool       `json:"new_high_start"`
	HighStartSustainedByOldCount    bool       `json:"high_start_sustained_by_old_count"`
	QualifiesByOldCount             bool       `json:"qualifies_by_old_count"`
	WouldQualifyAfterCorrectionOnly bool       `json:"would_qualify_after_correction_only"`
	WouldEmitPromoteHardOld         bool       `json:"would_emit_promote_hard_old"`
	WouldEmitPromoteHardNow         bool       `json:"would_emit_promote_hard_now"`
	SafetyBlockedReason             string     `json:"safety_blocked_reason,omitempty"`
}

// ViolationShadowReport summarizes a read-only, content-free in-memory shadow
// audit comparing persisted hot-tier ledger violation counts against a strict
// correction-only recomputation.
type ViolationShadowReport struct {
	AsOfDay                                      string                    `json:"as_of_day,omitempty"`
	RulesScanned                                 int                       `json:"rules_scanned"`
	RulesWithViolations                          int                       `json:"rules_with_violations"`
	AffectedRulesCount                           int                       `json:"affected_rules_count"`
	AffectedEventsCount                          int                       `json:"affected_events_count"`
	HighStartSustainedByOldCount                 int                       `json:"high_start_sustained_by_old_count"`
	HighStartSustainedRuleIDs                    []string                  `json:"high_start_sustained_rule_ids,omitempty"`
	QualifiesByOldCount                          int                       `json:"qualifies_by_old_count"`
	WouldQualifyAfterCorrectionOnly              int                       `json:"would_qualify_after_correction_only"`
	QualifiesByOldViolationOnly                  int                       `json:"qualifies_by_old_violation_only"`
	WouldQualifyAfterCorrectionOnlyViolationOnly int                       `json:"would_qualify_after_correction_only_violation_only"`
	WouldEmitPromoteHardOld                      int                       `json:"would_emit_promote_hard_old"`
	WouldEmitPromoteHardNow                      int                       `json:"would_emit_promote_hard_now"`
	WouldEmitPromoteHardNowIDs                   []string                  `json:"would_emit_promote_hard_now_ids,omitempty"`
	HistoricalRepeatProposalCount                string                    `json:"historical_repeat_proposal_count"`
	HistoricalRepeatProposalSource               string                    `json:"historical_repeat_proposal_source"`
	UnknownEventCount                            int                       `json:"unknown_event_count"`
	UnknownEventIDs                              []string                  `json:"unknown_event_ids,omitempty"`
	RulesWithUnknownEvents                       int                       `json:"rules_with_unknown_events"`
	ColdTierUpperBoundNote                       string                    `json:"cold_tier_upper_bound_note"`
	AffectedRules                                []ViolationShadowRuleDiff `json:"affected_rules,omitempty"`
}

type shadowEventGroup struct {
	key    string
	events []SightingEvent
}

// ComputeViolationShadow computes a strictly read-only, content-free in-memory
// shadow comparison between persisted ledger violation counts and a
// correction-only recomputation. It NEVER mutates ls or st and NEVER writes to
// disk. It returns both the structured report and a shadow-cloned ledger State
// carrying the in-memory correction-only violation counts for optional
// downstream resident selection diffs.
func ComputeViolationShadow(ls *State, st *store.State, asOfDay string) (ViolationShadowReport, *State) {
	asOf := dayPrefix(asOfDay)
	if asOf == "" && ls != nil {
		asOf = latestStateDay(ls)
	}
	if asOf == "" && st != nil && len(st.ActiveDays) > 0 {
		asOf = dayPrefix(st.ActiveDays[len(st.ActiveDays)-1])
	}
	rep := ViolationShadowReport{
		AsOfDay:                        asOf,
		HistoricalRepeatProposalCount:  HistoricalRepeatProposalNA,
		HistoricalRepeatProposalSource: HistoricalRepeatProposalNoWALReason,
		ColdTierUpperBoundNote:         ColdTierUpperBoundNote,
	}
	if ls == nil {
		return rep, NewState()
	}

	shadowLS := ls.Clone()
	entryLookup := store.EntryLookup(st)

	ruleIDs := make([]string, 0, len(ls.Rules))
	for id, r := range ls.Rules {
		if r == nil || r.MergedInto != "" || r.Status == StatusRetired {
			continue
		}
		ruleIDs = append(ruleIDs, id)
	}
	sort.Strings(ruleIDs)

	unknownSet := map[string]bool{}

	for _, id := range ruleIDs {
		rOld := ls.Rules[id]
		rNew := shadowLS.Rules[id]
		if rOld == nil || rNew == nil {
			continue
		}
		rep.RulesScanned++

		oldEff := EffectiveViolationCount(rOld)
		oldRecent := CountRecentViolations(rOld, asOf, RecentViolationDays)
		hasViolHistory := oldEff > 0 || len(rOld.ViolationIDs) > 0 || len(rOld.ViolationEvents) > 0 || strings.TrimSpace(rOld.LastViolationAt) != ""
		if hasViolHistory {
			rep.RulesWithViolations++
		}

		// Recompute rNew in memory only when rOld has violation history.
		var (
			confirmedCorr int
			excludedNon   int
			ruleUnknowns  []string
			unbackedDelta int
		)
		if hasViolHistory {
			confirmedCorr, excludedNon, ruleUnknowns, unbackedDelta = applyCorrectionOnlyShadow(rOld, rNew, entryLookup, asOf)
		}

		newEff := EffectiveViolationCount(rNew)
		newRecent := CountRecentViolations(rNew, asOf, RecentViolationDays)

		oldHighStart := CollectRuleProvenance(rOld, st).HighStart
		newHighStart := CollectRuleProvenance(rNew, st).HighStart
		highStartByOld := oldHighStart && !newHighStart

		qualOld, violOnlyOld := ruleQualifiesCore15HardFloor(ls, rOld, st, asOf)
		qualNew, violOnlyNew := ruleQualifiesCore15HardFloor(shadowLS, rNew, st, asOf)
		if qualOld {
			rep.QualifiesByOldCount++
		}
		if qualNew {
			rep.WouldQualifyAfterCorrectionOnly++
		}
		if violOnlyOld {
			rep.QualifiesByOldViolationOnly++
		}
		if violOnlyNew {
			rep.WouldQualifyAfterCorrectionOnlyViolationOnly++
		}

		blockedOld, _ := ls.IsRuleBlockedBySafetyGates(rOld, st)
		blockedNew, blockedReasonNew := shadowLS.IsRuleBlockedBySafetyGates(rNew, st)
		emitOld := rOld.Status != StatusHard && rOld.Status != StatusRetired &&
			MeetsHardViolationThreshold(rOld, asOf) && !blockedOld
		emitNew := rNew.Status != StatusHard && rNew.Status != StatusRetired &&
			MeetsHardViolationThreshold(rNew, asOf) && !blockedNew
		if emitOld {
			rep.WouldEmitPromoteHardOld++
		}
		if emitNew {
			rep.WouldEmitPromoteHardNow++
			rep.WouldEmitPromoteHardNowIDs = append(rep.WouldEmitPromoteHardNowIDs, id)
		}

		if highStartByOld {
			rep.HighStartSustainedByOldCount++
			rep.HighStartSustainedRuleIDs = append(rep.HighStartSustainedRuleIDs, id)
		}

		deltaCount := max(0, oldEff-newEff)
		if excludedNon > 0 || deltaCount > 0 || oldRecent > newRecent || highStartByOld || (qualOld != qualNew) || (emitOld != emitNew) {
			rep.AffectedRulesCount++
		}
		rep.AffectedEventsCount += excludedNon

		if len(ruleUnknowns) > 0 || unbackedDelta > 0 {
			rep.RulesWithUnknownEvents++
			for _, uid := range ruleUnknowns {
				if !unknownSet[uid] {
					unknownSet[uid] = true
					rep.UnknownEventIDs = append(rep.UnknownEventIDs, uid)
				}
			}
			rep.UnknownEventCount += len(ruleUnknowns) + unbackedDelta
		}

		if excludedNon > 0 || deltaCount > 0 || oldRecent != newRecent || highStartByOld ||
			(qualOld != qualNew) || (emitOld != emitNew) || len(ruleUnknowns) > 0 || unbackedDelta > 0 {
			rep.AffectedRules = append(rep.AffectedRules, ViolationShadowRuleDiff{
				RuleID:                          id,
				Status:                          rOld.Status,
				OldViolationCount:               oldEff,
				NewViolationCountUpperBound:     newEff,
				DeltaViolationCount:             deltaCount,
				ConfirmedCorrectionEvents:       confirmedCorr,
				ExcludedNonCorrectionEvents:     excludedNon,
				UnknownEventCount:               len(ruleUnknowns) + unbackedDelta,
				UnknownEventIDs:                 ruleUnknowns,
				OldRecentViol14d:                oldRecent,
				NewRecentViol14dUpperBound:      newRecent,
				OldHighStart:                    oldHighStart,
				NewHighStart:                    newHighStart,
				HighStartSustainedByOldCount:    highStartByOld,
				QualifiesByOldCount:             qualOld,
				WouldQualifyAfterCorrectionOnly: qualNew,
				WouldEmitPromoteHardOld:         emitOld,
				WouldEmitPromoteHardNow:         emitNew,
				SafetyBlockedReason:             blockedReasonNew,
			})
		}
	}

	sort.Strings(rep.UnknownEventIDs)
	sort.Strings(rep.HighStartSustainedRuleIDs)
	sort.Strings(rep.WouldEmitPromoteHardNowIDs)
	return rep, shadowLS
}

// applyCorrectionOnlyShadow recomputes rNew's violation fields in memory from rOld
// using correction-only classification. Unresolvable events and dateless orphan
// IDs are conservatively retained as upper-bound counts and returned in unknownIDs
// (never treated as confirmed exclusions).
func applyCorrectionOnlyShadow(rOld, rNew *LedgerRule, lookup func(string) *entry.Entry, asOf string) (confirmedCorr, excludedNon int, unknownIDs []string, unbackedDelta int) {
	oldEff := EffectiveViolationCount(rOld)

	// Group violation events on the same (day, quote) key as EffectiveViolationCount
	// so mixed-type entries sharing one deduplication slot are merged conservatively:
	// any confirmed correction keeps the slot; otherwise any unknown keeps it as
	// upper-bound; only when every entry in the slot is a confirmed non-correction
	// is the slot excluded.
	groupIdx := map[string]int{}
	eventGroups := make([]shadowEventGroup, 0, len(rOld.ViolationEvents))
	eventIDsSeen := map[string]bool{}
	for _, ev := range rOld.ViolationEvents {
		eventIDsSeen[ev.ID] = true
		k := violationEventKey(ev)
		if idx, ok := groupIdx[k]; ok {
			eventGroups[idx].events = append(eventGroups[idx].events, ev)
		} else {
			groupIdx[k] = len(eventGroups)
			eventGroups = append(eventGroups, shadowEventGroup{
				key:    k,
				events: []SightingEvent{ev},
			})
		}
	}

	unknownSeen := map[string]bool{}
	recordUnknown := func(id string) {
		if !unknownSeen[id] {
			unknownSeen[id] = true
			unknownIDs = append(unknownIDs, id)
		}
	}

	var keptDays []string
	lastViol := ""
	considerDay := func(d string) {
		d = dayPrefix(d)
		if d == "" {
			return
		}
		keptDays = addSortedUnique(keptDays, d)
		if d > lastViol {
			lastViol = d
		}
	}

	keptEvents := make([]SightingEvent, 0, len(eventGroups))
	keptIDs := make([]string, 0, len(eventGroups)+len(rOld.ViolationIDs))
	keptIDSet := map[string]bool{}
	keepID := func(id string) {
		if id == "" || keptIDSet[id] {
			return
		}
		keptIDSet[id] = true
		keptIDs = append(keptIDs, id)
	}

	for _, grp := range eventGroups {
		var firstCorr *SightingEvent
		var firstUnknown *SightingEvent
		for i := range grp.events {
			ev := &grp.events[i]
			baseID := BaseEntryID(ev.ID)
			var e *entry.Entry
			if lookup != nil && baseID != "" {
				e = lookup(baseID)
			}
			switch {
			case e == nil:
				if firstUnknown == nil {
					firstUnknown = ev
				}
			case strings.EqualFold(strings.TrimSpace(e.Type), "correction"):
				if firstCorr == nil {
					firstCorr = ev
				}
			}
		}
		switch {
		case firstCorr != nil:
			confirmedCorr++
			keptEvents = append(keptEvents, *firstCorr)
			keepID(firstCorr.ID)
			considerDay(firstCorr.Day)
		case firstUnknown != nil:
			recordUnknown(firstUnknown.ID)
			keptEvents = append(keptEvents, *firstUnknown)
			keepID(firstUnknown.ID)
			considerDay(firstUnknown.Day)
		default:
			excludedNon++
		}
	}

	orphanCount := 0
	hasDatelessKeptOrphan := false
	for _, id := range rOld.ViolationIDs {
		if eventIDsSeen[id] {
			continue
		}
		eventIDsSeen[id] = true
		orphanCount++
		baseID := BaseEntryID(id)
		var e *entry.Entry
		if lookup != nil && baseID != "" {
			e = lookup(baseID)
		}
		switch {
		case e == nil:
			recordUnknown(id)
			keepID(id)
			if d := parseSightingDay(id); d != "" {
				considerDay(d)
			} else {
				hasDatelessKeptOrphan = true
			}
		case strings.EqualFold(strings.TrimSpace(e.Type), "correction"):
			confirmedCorr++
			keepID(id)
			d := parseSightingDay(id)
			if d == "" {
				d = dayPrefix(e.Last)
			}
			if d != "" {
				considerDay(d)
			} else {
				hasDatelessKeptOrphan = true
			}
		default:
			excludedNon++
		}
	}
	sort.Strings(unknownIDs)

	uniqueSlots := len(eventGroups) + orphanCount
	if oldEff > uniqueSlots {
		unbackedDelta = oldEff - uniqueSlots
	}

	if excludedNon == 0 || unbackedDelta > 0 || hasDatelessKeptOrphan {
		for _, d := range rOld.ViolationDays {
			considerDay(d)
		}
		considerDay(rOld.LastViolationAt)
	}

	rNew.ViolationEvents = keptEvents
	rNew.ViolationIDs = keptIDs
	rNew.ViolationDays = keptDays
	rNew.LastViolationAt = lastViol
	rNew.ViolationCount = max(0, oldEff-excludedNon)
	rNew.RecentViol14d = CountRecentViolations(rNew, asOf, RecentViolationDays)
	return confirmedCorr, excludedNon, unknownIDs, unbackedDelta
}

// ruleQualifiesCore15HardFloor mirrors memsrc.core15ProtectedHard over ledger
// rule fields: a standing-qualified active hard non-guardrail, non-cognitive-pattern
// rule qualifies when user/seed confirmed, or with RecentViol14d > 0, or with
// EffectiveViolationCount >= 3. The second return value is true when qualification
// depends solely on violation counts (not user/seed confirmation).
func ruleQualifiesCore15HardFloor(ls *State, r *LedgerRule, st *store.State, asOf string) (qualifies, violationOnly bool) {
	if r == nil || r.MergedInto != "" || r.Status != StatusHard {
		return false, false
	}
	if r.Kind == KindGuardrail || r.GuardrailExempt || r.Kind == KindCognitivePattern {
		return false, false
	}
	if !ls.StandingQualified(r, st, asOf, DefaultPolicy()) {
		return false, false
	}
	userConfirmed := IsUserOrSeedConfirmed(r) || r.UserEdited ||
		r.HardReason == HardUserConfirmed || r.HardReason == HardSeedHard
	byViol := CountRecentViolations(r, asOf, RecentViolationDays) > 0 ||
		EffectiveViolationCount(r) >= PromoteHardTotalViol
	if userConfirmed {
		return true, false
	}
	if byViol {
		return true, true
	}
	return false, false
}
