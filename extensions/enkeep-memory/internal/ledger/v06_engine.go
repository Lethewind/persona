package ledger

import (
	"fmt"
	"log"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Standing auto-promotion modes and tiered governance thresholds.
const (
	// StandingAutoPromoteShadow computes and reports full shadow promotion manifests while preventing
	// automatic standing promotion, automatic [硬] escalation, and new Band 0 hot-slot rules from
	// taking live standing effect. This is the safe v0.6 default.
	StandingAutoPromoteShadow = "shadow"
	// StandingAutoPromoteActive enables automatic standing promotion, [硬] escalation, and
	// 7-day Band 0 hot-slot admission for rules passing every safety gate.
	StandingAutoPromoteActive = "active"

	SchemeAMinISOWeeks        = 3  // >= 3 distinct user-quote ISO weeks
	SchemeAMinSceneTypes      = 2  // >= 2 distinct SceneType contexts (not raw session count)
	SchemeAMinNonS6Quotes     = 1  // >= 1 non-S6 user quote
	RecallMediumMinISOWeeks   = 2  // Tier 1: medium-start rules take recall effect across >= 2 ISO weeks
	HotSlotTTLDays            = 7  // Tier 1: high-start corrections enter Band 0 hot slot for 7 days
	WorkflowPolicyReviewDays  = 60 // workflow_policy auto-decays after 60 quiet days
	CircuitBreakerWindowDays  = 14 // 14-day rolling withdrawal window
	CircuitBreakerWithdrawals = 2  // >= 2 user withdrawals in same (memory_class, origin) trips circuit breaker
	MaxPromotionQuoteIDs      = 5  // cap stored QuoteIDs on PromotionBasis
)

// Policy controls v0.6 standing auto-promotion shadow mode and corroborated four-facet S6 backflow.
type Policy struct {
	// StandingAutoPromoteMode is "shadow" (default) or "active".
	StandingAutoPromoteMode string
	// AllowS6CorroboratedFourFacets controls four-facet S6 backflow: when true, S6 (assistant_note) entries across all
	// four behavioral facets (interaction/judgement/workflow/tools) may backflow subject to three hard gates:
	// (1) >= 1 non-S6 user quote corroboration, (2) passes IsAssistantReportingScript & IsAdhocIncidentShell,
	// (3) in shadow mode recorded only in the shadow manifest, never auto-promoted to standing.
	AllowS6CorroboratedFourFacets bool
}

// DefaultPolicy returns the v0.6 default policy: shadow mode enabled and four-facet S6 backflow enabled under
// its three hard gates.
func DefaultPolicy() Policy {
	return Policy{
		StandingAutoPromoteMode:       StandingAutoPromoteShadow,
		AllowS6CorroboratedFourFacets: true,
	}
}

// Recall visibility rollout switches. Tier 1 on-demand recall is enabled by
// default; setting either variable to "0", "false", "off", "no", or "disabled"
// rolls back to legacy Tier 2/3-only exports without rebuilding. Disable always
// takes precedence when both variables are set.
const (
	RecallTier1Env    = "ENKEEP_LEDGER_RECALL_TIER1"
	RecallEligibleEnv = "ENKEEP_LEDGER_RECALL_ELIGIBLE"
)

var recallTier1UnknownWarned sync.Map

// RecallTier1Enabled reports whether qualified non-standing rules may enter the
// on-demand recall pool. It defaults to true, treats any disable value on either
// rollout switch as rollback-wins, warns once per unrecognized non-empty value,
// and is read per export and per ranking call so tests and supervised processes
// can toggle it without rebuilding.
func RecallTier1Enabled() bool {
	disabled := false
	for _, name := range []string{RecallTier1Env, RecallEligibleEnv} {
		raw, present := os.LookupEnv(name)
		if !present {
			continue
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		switch strings.ToLower(trimmed) {
		case "1", "true", "on", "yes", "enabled":
		case "0", "false", "off", "no", "disabled":
			disabled = true
		default:
			key := name + "=" + trimmed
			if _, seen := recallTier1UnknownWarned.LoadOrStore(key, true); !seen {
				log.Printf("enkeep-memory: unrecognized %s value %q (expected 0/false/off or 1/true/on); keeping default", name, trimmed)
			}
		}
	}
	return !disabled
}

// RuleVisibilityTier is the single four-level visibility classification for a
// ledger rule. Tier 0 never leaves the extension; Tier 1 is recall-only; Tier 2 is
// a standing candidate; Tier 3 is confirmed or safety-qualified hard.
type RuleVisibilityTier int

const (
	VisibilityTier0Withheld RuleVisibilityTier = iota
	VisibilityTier1RecallActive
	VisibilityTier2StandingCandidate
	VisibilityTier3Hard
)

// Short aliases keep call sites readable without introducing a second state machine.
const (
	Tier0Withheld          = VisibilityTier0Withheld
	Tier1RecallActive      = VisibilityTier1RecallActive
	Tier2StandingCandidate = VisibilityTier2StandingCandidate
	Tier3Hard              = VisibilityTier3Hard

	VisibilityWithheld          = VisibilityTier0Withheld
	VisibilityRecallActive      = VisibilityTier1RecallActive
	VisibilityStandingCandidate = VisibilityTier2StandingCandidate
	VisibilityHard              = VisibilityTier3Hard
)

// VisibilityResult is the authoritative classification plus the existing policy
// decisions that callers need for standing, hot-slot, and recall projection.
type VisibilityResult struct {
	Tier                 RuleVisibilityTier
	VisibilityTier       RuleVisibilityTier // duplicate of Tier for explicit callers
	Reason               string
	ExcludeReason        string
	RecallQualified      bool // passes the Tier 1 evidence predicate
	RecallEligible       bool // admitted to on-demand recall at Tier 1 or above
	StandingQualified    bool
	StandingDisqualified bool
	HotSlotEligible      bool
}

// Withheld reports whether the rule must not enter any export or recall pool.
func (v VisibilityResult) Withheld() bool { return v.Tier == VisibilityTier0Withheld }

// RecallActive reports whether the rule belongs to the non-standing recall tier.
func (v VisibilityResult) RecallActive() bool { return v.Tier == VisibilityTier1RecallActive }

// NormalizeStandingAutoPromoteMode normalizes s to "active" or "shadow" (defaulting conservatively to "shadow").
func NormalizeStandingAutoPromoteMode(s string) string {
	if strings.EqualFold(strings.TrimSpace(s), StandingAutoPromoteActive) {
		return StandingAutoPromoteActive
	}
	return StandingAutoPromoteShadow
}

// Normalized returns a copy of p with StandingAutoPromoteMode canonicalized.
func (p Policy) Normalized() Policy {
	p.StandingAutoPromoteMode = NormalizeStandingAutoPromoteMode(p.StandingAutoPromoteMode)
	return p
}

// IsActive reports whether automatic standing promotion, [硬] escalation, and Band 0 hot-slot admission are live.
func (p Policy) IsActive() bool {
	return NormalizeStandingAutoPromoteMode(p.StandingAutoPromoteMode) == StandingAutoPromoteActive
}

// IsShadow reports whether automatic standing promotion is held in shadow mode.
func (p Policy) IsShadow() bool {
	return !p.IsActive()
}

// BaseEntryID extracts the underlying L0 entry ID from a bare ID ("i-abc") or canonical sighting ID
// ("i-abc@chats/p1@2026-11-10").
func BaseEntryID(id string) string {
	s := strings.TrimSpace(id)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '@'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func dayPrefix(day string) string {
	d := strings.TrimSpace(day)
	if len(d) >= 10 {
		return d[:10]
	}
	return d
}

// CanonicalSightingID builds the unified three-path event identity (L0_ID, day, ref) encoded as
// "<L0_ID>@<ref>@<day>" (compatible with hardeval's ledgerSightingExcluded parser).
// When day and ref are empty, returns the bare base entry ID.
func CanonicalSightingID(entryID, day, ref string) string {
	base := BaseEntryID(entryID)
	if base == "" {
		return ""
	}
	d := dayPrefix(day)
	r := strings.TrimSpace(ref)
	if d == "" && r == "" {
		return base
	}
	if r == "" {
		return base + "@@" + d
	}
	if d == "" {
		return base + "@" + r
	}
	return base + "@" + r + "@" + d
}

func parseSightingDay(id string) string {
	parts := strings.Split(strings.TrimSpace(id), "@")
	if len(parts) < 3 {
		return ""
	}
	d := dayPrefix(parts[len(parts)-1])
	if len(d) == 10 && d[4] == '-' && d[7] == '-' {
		return d
	}
	return ""
}

// BaseEvidenceIDs returns the sorted, deduplicated base L0 entry IDs backing r (across EvidenceIDs and ViolationIDs).
func (r *LedgerRule) BaseEvidenceIDs() []string {
	if r == nil {
		return nil
	}
	var raw []string
	for _, eid := range r.EvidenceIDs {
		if b := BaseEntryID(eid); b != "" {
			raw = append(raw, b)
		}
	}
	for _, vid := range r.ViolationIDs {
		if b := BaseEntryID(vid); b != "" {
			raw = append(raw, b)
		}
	}
	return entry.NormalizeLineageIDs(raw)
}

// --- Shared Lineage Tombstone Write & Query API ---

// AddLineageTombstone records or merges a canonical shared lineage tombstone into s.RejectedLineages.
// Overlapping tombstones (matching LedgerRef or overlapping EvidenceIDs) are coalesced idempotently.
func (s *State) AddLineageTombstone(ts entry.LineageTombstone) bool {
	if s == nil {
		return false
	}
	s.init()
	c := ts.Canonical()
	if len(c.EvidenceIDs) > 0 {
		var baseIDs []string
		for _, id := range c.EvidenceIDs {
			if b := BaseEntryID(id); b != "" {
				baseIDs = append(baseIDs, b)
			}
		}
		c.EvidenceIDs = entry.NormalizeLineageIDs(baseIDs)
	}
	if c.TextFingerprint != "" {
		c.TextFingerprint = norm.Q(c.TextFingerprint)
	}
	if c.Empty() {
		return false
	}
	for i := range s.RejectedLineages {
		cur := s.RejectedLineages[i]
		overlap := cur.MatchesLineage(c.LedgerRef, c.EvidenceIDs) ||
			(c.TextFingerprint != "" && cur.TextFingerprint != "" && cur.TextFingerprint == c.TextFingerprint)
		if !overlap {
			continue
		}
		curRetire := isRulePageRetirementTombstone(cur)
		cRetire := isRulePageRetirementTombstone(c)
		curUntargetedRetire := hasLedgerRetireMark(cur) && strings.TrimSpace(cur.LedgerRef) == ""
		cUntargetedRetire := hasLedgerRetireMark(c) && strings.TrimSpace(c.LedgerRef) == ""
		// An ID-less retirement marker must never inherit a target while coalescing with another tombstone.
		if (curUntargetedRetire || cUntargetedRetire) &&
			(strings.TrimSpace(cur.LedgerRef) != "" || strings.TrimSpace(c.LedgerRef) != "") {
			continue
		}
		// Never coalesce tombstones belonging to distinct explicit rules or distinct operations so
		// restoring or undoing one rule/operation never wipes or corrupts another rule's tombstone.
		if strings.TrimSpace(cur.LedgerRef) != "" && strings.TrimSpace(c.LedgerRef) != "" &&
			strings.TrimSpace(cur.LedgerRef) != strings.TrimSpace(c.LedgerRef) {
			continue
		}
		if (strings.TrimSpace(cur.OperationID) != "" || strings.TrimSpace(c.OperationID) != "") &&
			strings.TrimSpace(cur.OperationID) != strings.TrimSpace(c.OperationID) {
			continue
		}
		if cur.LedgerRef == "" && c.LedgerRef != "" {
			cur.LedgerRef = c.LedgerRef
		}
		cur.EvidenceIDs = entry.NormalizeLineageIDs(append(slices.Clone(cur.EvidenceIDs), c.EvidenceIDs...))
		if cur.TextFingerprint == "" && c.TextFingerprint != "" {
			cur.TextFingerprint = c.TextFingerprint
		}
		if c.MarkedAt > cur.MarkedAt {
			cur.MarkedAt = c.MarkedAt
			if c.MarkedBy != "" {
				cur.MarkedBy = c.MarkedBy
			}
			if c.Reason != "" {
				cur.Reason = c.Reason
			}
		}
		switch {
		case curRetire:
			cur.MarkedBy = "ledger_retire"
		case cRetire:
			cur.MarkedBy = c.MarkedBy
		}
		s.RejectedLineages[i] = cur
		return true
	}
	s.RejectedLineages = append(s.RejectedLineages, c)
	return true
}

// RemoveLineageTombstone removes tombstones targeting ledgerRef (or untargeted tombstones matching
// evidenceIDs) without deleting tombstones explicitly owned by another rule sharing evidence.
func (s *State) RemoveLineageTombstone(ledgerRef string, evidenceIDs []string) int {
	if s == nil || len(s.RejectedLineages) == 0 {
		return 0
	}
	ref := strings.TrimSpace(ledgerRef)
	normIDs := normalizeBaseIDSlice(evidenceIDs)
	removed := 0
	out := make([]entry.LineageTombstone, 0, len(s.RejectedLineages))
	var preserved []entry.LineageTombstone
	for _, ts := range s.RejectedLineages {
		tsRef := strings.TrimSpace(ts.LedgerRef)
		if tsRef != "" {
			if ref != "" && tsRef == ref {
				removed++
				continue
			}
			// Tombstone explicitly targets a different rule: keep it intact, stripping only
			// shared evidence IDs belonging to the restored rule so it no longer blocks the restored rule.
			if len(normIDs) > 0 && len(ts.EvidenceIDs) > 0 {
				narrowed := subtractIDs(ts.EvidenceIDs, normIDs)
				if !slices.Equal(narrowed, ts.EvidenceIDs) {
					ts.EvidenceIDs = narrowed
					removed++
				}
			}
			out = append(out, ts)
			continue
		}
		if !ts.MatchesLineage(ref, normIDs) {
			out = append(out, ts)
			continue
		}
		removed++
		// Untargeted legacy tombstone matched by evidence IDs: keep remaining non-overlapping
		// evidence if any (dropping an exhausted TextFingerprint-only ghost), and preserve
		// rule-scoped protection for any other still-retired rule without re-injecting normIDs.
		remainingEv := subtractIDs(ts.EvidenceIDs, normIDs)
		if len(remainingEv) > 0 {
			kept := ts
			kept.EvidenceIDs = remainingEv
			if !kept.Empty() {
				out = append(out, kept)
			}
		}
		for _, other := range s.otherRetiredRulesSharingEvidence(ref, normIDs) {
			preserved = append(preserved, entry.LineageTombstone{
				LedgerRef:       other.ID,
				EvidenceIDs:     subtractIDs(s.ExclusiveEvidenceIDsForRule(other.ID, other.BaseEvidenceIDs()), normIDs),
				TextFingerprint: norm.Q(other.Text),
				MarkedBy:        ts.MarkedBy,
				MarkedAt:        ts.MarkedAt,
				Reason:          ts.Reason,
				OperationID:     ts.OperationID,
			})
		}
	}
	if len(out) == 0 {
		s.RejectedLineages = nil
	} else {
		s.RejectedLineages = out
	}
	for _, p := range preserved {
		s.AddLineageTombstone(p)
	}
	return removed
}

// MatchingTombstones returns every tombstone in s matching ledgerRef, any base ID in evidenceIDs, or norm.Q(text).
func (s *State) MatchingTombstones(ledgerRef string, evidenceIDs []string, text string) []entry.LineageTombstone {
	if s == nil || len(s.RejectedLineages) == 0 {
		return nil
	}
	normIDs := normalizeBaseIDSlice(evidenceIDs)
	fp := norm.Q(text)
	var out []entry.LineageTombstone
	for _, ts := range s.RejectedLineages {
		if ts.MatchesLineage(ledgerRef, normIDs) || (fp != "" && ts.TextFingerprint != "" && ts.TextFingerprint == fp) {
			out = append(out, ts)
		}
	}
	return out
}

// IsLineageTombstoned reports whether ledgerRef, any base ID in evidenceIDs, or text matches a rejection tombstone.
func (s *State) IsLineageTombstoned(ledgerRef string, evidenceIDs []string, text string) bool {
	return len(s.MatchingTombstones(ledgerRef, evidenceIDs, text)) > 0
}

// IsConfirmedHardRule reports whether r is a hard rule with explicit user or confirmed-seed authority.
func IsConfirmedHardRule(r *LedgerRule) bool {
	if r == nil {
		return false
	}
	return entry.IsConfirmedHardLedger(string(r.Status), r.Origin, r.ConfirmedBy, r.HardReason, r.UserEdited)
}

// IsAutoHardRule reports whether r is hard without explicit user or confirmed-seed authority.
func IsAutoHardRule(r *LedgerRule) bool {
	if r == nil {
		return false
	}
	return entry.IsAutoHardLedger(string(r.Status), r.Origin, r.ConfirmedBy, r.HardReason, r.UserEdited)
}

// IsRuleTombstoned applies the consumer-side rule tombstone policy. Confirmed-hard rules are blocked only by
// an explicit rule-page retirement targeting their own ID; all other rules retain the shared lineage match.
func (s *State) IsRuleTombstoned(r *LedgerRule) bool {
	if r == nil || s == nil || len(s.RejectedLineages) == 0 {
		return false
	}
	return ruleMatchesTombstones(r, s.RejectedLineages)
}

// IsRuleTombstonedWithExtra evaluates rule tombstoning across both s.RejectedLineages
// and any extra cross-store tombstones (e.g. portrait.json shared rejected lineages).
func (s *State) IsRuleTombstonedWithExtra(r *LedgerRule, extra []entry.LineageTombstone) bool {
	if r == nil {
		return false
	}
	if s != nil && len(s.RejectedLineages) > 0 && ruleMatchesTombstones(r, s.RejectedLineages) {
		return true
	}
	if len(extra) > 0 && ruleMatchesTombstones(r, extra) {
		return true
	}
	return false
}

func ruleMatchesTombstones(r *LedgerRule, tombstones []entry.LineageTombstone) bool {
	if r == nil || len(tombstones) == 0 {
		return false
	}
	if IsConfirmedHardRule(r) {
		for _, ts := range tombstones {
			if entry.TombstoneBlocksConfirmedHard(ts, r.ID) {
				return true
			}
		}
		return false
	}
	baseIDs := r.BaseEvidenceIDs()
	fp := norm.Q(r.Text)
	fpCompact := norm.Q(r.CompactText)
	for _, ts := range tombstones {
		if ts.MatchesLineage(r.ID, baseIDs) {
			return true
		}
		if tfp := norm.Q(ts.TextFingerprint); tfp != "" && (tfp == fp || (fpCompact != "" && tfp == fpCompact)) {
			return true
		}
	}
	return false
}

// logHardPolicyEvent writes a strictly text-free audit event for hard-rule protection paths.
func logHardPolicyEvent(r *LedgerRule, op, reason string) {
	if r == nil {
		return
	}
	log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
		Layer:      "ledger",
		ID:         r.ID,
		Op:         op,
		HardBefore: r.Status == StatusHard,
		HardAfter:  r.Status == StatusHard,
		Reason:     reason,
	}))
}

// hasLedgerRetireMark reports whether ts carries the rule-page retirement marker, even if its target is malformed/empty.
func hasLedgerRetireMark(ts entry.LineageTombstone) bool {
	return strings.EqualFold(strings.TrimSpace(ts.MarkedBy), "ledger_retire")
}

// isRulePageRetirementTombstone reports whether ts is a valid rule-page retirement with a concrete target.
func isRulePageRetirementTombstone(ts entry.LineageTombstone) bool {
	return entry.TombstoneBlocksConfirmedHard(ts, ts.LedgerRef)
}

// RetireByLineage writes a shared rejection tombstone for (ledgerRef, evidenceIDs, text) and retires every
// live rule in s matching that lineage, returning the sorted IDs of retired rules.
func (s *State) RetireByLineage(ledgerRef string, evidenceIDs []string, text, markedBy, at, reason string) []string {
	if s == nil {
		return nil
	}
	s.init()
	normIDs := normalizeBaseIDSlice(evidenceIDs)
	if r := s.Resolve(ledgerRef); r != nil {
		normIDs = entry.NormalizeLineageIDs(append(normIDs, r.BaseEvidenceIDs()...))
		if strings.TrimSpace(text) == "" {
			text = r.Text
		}
	}
	ts := entry.LineageTombstone{
		LedgerRef:       strings.TrimSpace(ledgerRef),
		EvidenceIDs:     normIDs,
		TextFingerprint: norm.Q(text),
		MarkedBy:        strings.TrimSpace(markedBy),
		MarkedAt:        strings.TrimSpace(at),
		Reason:          strings.TrimSpace(reason),
	}
	s.AddLineageTombstone(ts)
	var retired []string
	for _, r := range s.Rules {
		if r == nil {
			continue
		}
		if ts.MatchesLineage(r.ID, r.BaseEvidenceIDs()) ||
			(ts.TextFingerprint != "" && norm.Q(r.Text) == ts.TextFingerprint) {
			if IsConfirmedHardRule(r) && !entry.TombstoneBlocksConfirmedHard(ts, r.ID) {
				if r.Status != StatusRetired {
					logHardPolicyEvent(r, "tombstone_isolated", "requires_rule_page_retirement")
				}
				r.PendingPortraitRestore = nil
				continue
			}
			wasRetired := r.Status == StatusRetired
			r.Status = StatusRetired
			r.PendingPortraitRestore = nil
			r.Revision++
			if !wasRetired {
				retired = append(retired, r.ID)
			}
		}
	}
	sort.Strings(retired)
	if at != "" && len(retired) > 0 {
		s.UpdatedAt = at
	}
	return retired
}

// RetireRuleWithTombstone retires rule id and records a shared lineage tombstone so it cannot resurrect.
func (s *State) RetireRuleWithTombstone(id, markedBy, at, reason string) bool {
	if s == nil {
		return false
	}
	r := s.Resolve(id)
	if r == nil {
		return false
	}
	r.Status = StatusRetired
	r.PendingPortraitRestore = nil
	r.Revision++
	s.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:       r.ID,
		EvidenceIDs:     s.ExclusiveEvidenceIDsForRule(r.ID, r.BaseEvidenceIDs()),
		TextFingerprint: norm.Q(r.Text),
		MarkedBy:        strings.TrimSpace(markedBy),
		MarkedAt:        strings.TrimSpace(at),
		Reason:          strings.TrimSpace(reason),
	})
	if at != "" {
		s.UpdatedAt = at
	}
	return true
}

func normalizeBaseIDSlice(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	raw := make([]string, 0, len(ids))
	for _, id := range ids {
		if b := BaseEntryID(id); b != "" {
			raw = append(raw, b)
		}
	}
	return entry.NormalizeLineageIDs(raw)
}

// --- Multi-Day / ISO-Week / SceneType Hydration ---

// expandEntryForHydration returns e plus, when e is an Abstract entry with no direct Evidence, its direct
// Members in st (1-hop abstract->members expansion).
func expandEntryForHydration(st *store.State, root *entry.Entry) []*entry.Entry {
	if root == nil {
		return nil
	}
	out := []*entry.Entry{root}
	if st == nil || root.Grain != entry.Abstract || st.EntryEvidenceCount(root) > 0 || len(root.Members) == 0 {
		return out
	}
	seen := map[string]bool{root.ID: true}
	for _, mid := range root.Members {
		if mid == "" || seen[mid] {
			continue
		}
		if m := st.Entries[mid]; m != nil {
			seen[mid] = true
			out = append(out, m)
		}
	}
	return out
}

// hasDistinctCrossDomainEvents reports whether items contain genuine cross-domain provenance across at least two
// distinct events. Each canonical quote event (day, ref, norm.Q(quote)) collapses to a single primary domain (work
// wins on legacy work+life splits) so one sentence split into work and life copies can never fabricate cross_domain.
// Direct class roots with no own Evidence draw domain events from live non-abstract hot and cold member leaves.
func hasDistinctCrossDomainEvents(st *store.State, items []*entry.Entry, classRoots []*entry.Entry) bool {
	if len(items) == 0 {
		return false
	}
	isClassRoot := map[string]bool{}
	for _, c := range classRoots {
		if c != nil && c.ID != "" {
			isClassRoot[c.ID] = true
		}
	}
	domainByEvent := map[string]string{}
	record := func(eventKey, domain string) {
		if eventKey == "" || (domain != entry.Work && domain != entry.Life) {
			return
		}
		if prev, exists := domainByEvent[eventKey]; !exists {
			domainByEvent[eventKey] = domain
		} else if prev != entry.Work && domain == entry.Work {
			// Legacy work+life split on the exact same event collapses to one primary domain.
			domainByEvent[eventKey] = entry.Work
		}
	}
	for _, item := range items {
		if item == nil {
			continue
		}
		if item.Grain == entry.Abstract && st.EntryEvidenceCount(item) == 0 {
			if ms := st.MemberSummaryOf(item); ms != nil && ms.Ledger != nil && ms.Ledger.Hydrate != nil {
				for _, de := range ms.Ledger.Hydrate.DomainEvents {
					record(de.Key, de.Domain)
				}
			}
		}
		if isClassRoot[item.ID] && item.Grain == entry.Class && st.EntryEvidenceCount(item) == 0 {
			sawLeaf := false
			visitClassMemberLeaves(st, item, func(q classLeafQuote) bool {
				sawLeaf = true
				if q.Domain != entry.Work && q.Domain != entry.Life {
					return true
				}
				var key string
				if q.QuoteHash != "" {
					key = "q|" + q.Day + "|" + q.Ref + "|" + q.QuoteHash
				} else {
					key = "e|" + q.LeafID + "|" + q.Day + "|" + q.Ref
				}
				record(key, q.Domain)
				return true
			})
			if sawLeaf {
				continue
			}
		}
		if item.Domain != entry.Work && item.Domain != entry.Life {
			continue
		}
		recordedEv := false
		for _, ev := range st.EntryEvidence(item) {
			if ev.Reported || ev.Source == entry.SrcMemory ||
				entry.IsAutomatedOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
				continue
			}
			d := dayPrefix(ev.Day)
			ref := strings.TrimSpace(ev.Ref)
			q := ev.Quote
			if q == "" && st != nil {
				q = st.QuoteOf(ev)
			}
			nq := norm.Q(q)
			var key string
			switch {
			case nq != "":
				key = "q|" + d + "|" + ref + "|" + entry.QuoteNormHash(nq)
			case ref != "" && ev.N > 0:
				key = fmt.Sprintf("n|%s|%s|%d", d, ref, ev.N)
			case d != "" || ref != "":
				key = "e|" + item.ID + "|" + d + "|" + ref
			}
			if key != "" {
				record(key, item.Domain)
				recordedEv = true
			}
		}
		if !recordedEv {
			key := "entry|" + item.ID + "|" + dayPrefix(item.First) + "|" + dayPrefix(item.Last)
			record(key, item.Domain)
		}
	}
	hasWork, hasLife := false, false
	for _, dom := range domainByEvent {
		if dom == entry.Work {
			hasWork = true
		} else if dom == entry.Life {
			hasLife = true
		}
		if hasWork && hasLife {
			return true
		}
	}
	return false
}

// HydrateFromEntry merges multi-day, user-quote ISO-week, and SceneType provenance from L0 entry e (penetrating
// abstract->members when e is Abstract without own Evidence) strictly into r's v0.6 omitempty Hydrated* sets.
//
// N-1 hard invariant: HydrateFromEntry NEVER mutates legacy r.DistinctDays and NEVER increments r.EvidenceCount
// or r.ViolationCount. Pure set union guarantees full out-of-order idempotency across daily/map/S12b paths.
func HydrateFromEntry(r *LedgerRule, st *store.State, e *entry.Entry) bool {
	if r == nil || e == nil {
		return false
	}
	expanded := expandEntryForHydration(st, e)
	prevDays := len(r.HydratedDays)
	prevWeeks := len(r.HydratedWeeks)
	prevScenes := len(r.HydratedSceneTypes)

	workspaces := map[string]bool{}
	daySet := map[string]bool{}
	weekSet := map[string]bool{}
	sceneSet := map[string]bool{}
	addDay := func(s string) {
		if dp := dayPrefix(s); dp != "" {
			daySet[dp] = true
		}
	}
	addWeek := func(w string) {
		if w = strings.TrimSpace(w); w != "" {
			weekSet[w] = true
		}
	}
	addScene := func(sc string) {
		if sc = strings.TrimSpace(sc); sc != "" {
			sceneSet[sc] = true
		}
	}

	for _, item := range expanded {
		for _, d := range st.EntryActiveDays(item) {
			addDay(d)
		}
		addDay(item.First)
		addDay(item.Last)
		obsWeeks, obsScenes := st.EntryObservedProvenance(item)
		for _, w := range obsWeeks {
			addWeek(w)
		}
		for _, sc := range obsScenes {
			addScene(sc)
		}
		for _, ev := range st.EntryEvidence(item) {
			addDay(ev.Day)
			hint := st.QuoteHint(ev.Ref)
			if entry.IsOwnerQuote(ev, hint, entry.ProfileDefault) {
				addWeek(entry.ISOWeekOfDay(ev.Day))
			}
			addScene(entry.SceneTypeOfEvidenceWithHint(ev, hint))
			ws := strings.TrimSpace(ev.Workspace)
			if ws != "" && ev.Source != entry.SrcMemory && !ev.Reported &&
				!entry.IsAutomatedOwnerQuote(ev, hint, entry.ProfileDefault) {
				workspaces[ws] = true
			}
		}
	}
	var classRoots []*entry.Entry
	if e.Grain == entry.Class && st.EntryEvidenceCount(e) == 0 {
		classRoots = []*entry.Entry{e}
		visitClassMemberLeaves(st, e, func(q classLeafQuote) bool {
			addDay(q.Day)
			addWeek(entry.ISOWeekOfDay(q.Day))
			addScene(q.SceneType)
			if q.Workspace != "" {
				workspaces[q.Workspace] = true
			}
			return true
		})
	}
	if e.Grain == entry.Abstract && st.EntryEvidenceCount(e) == 0 {
		if ms := st.MemberSummaryOf(e); ms != nil && ms.Ledger != nil && ms.Ledger.Hydrate != nil {
			h := ms.Ledger.Hydrate
			for _, d := range h.Days {
				addDay(d)
			}
			for _, w := range h.Weeks {
				addWeek(w)
			}
			for _, sc := range h.Scenes {
				addScene(sc)
			}
			for _, ws := range h.Workspaces {
				if ws != "" {
					workspaces[ws] = true
				}
			}
		}
	}
	if hasDistinctCrossDomainEvents(st, expanded, classRoots) {
		addScene(entry.SceneCrossDomain)
	}
	if len(workspaces) >= 2 {
		addScene(entry.SceneMultiWorkspace)
	}

	if len(daySet) > 0 {
		r.HydratedDays = mergeSortedUnique(r.HydratedDays, daySet)
	}
	if len(weekSet) > 0 {
		r.HydratedWeeks = mergeSortedUnique(r.HydratedWeeks, weekSet)
	}
	if len(sceneSet) > 0 {
		r.HydratedSceneTypes = mergeSortedUnique(r.HydratedSceneTypes, sceneSet)
	}

	// Fail-closed permission polarity union: any grant_or_relax cue on the rule
	// itself or on the backing entry locks the rule to grant_or_relax regardless
	// of rollout switch state. Only when neither grants permission do we fill an
	// empty polarity from the rule's own wording first, then the backing entry.
	if ruleOwnHasGrantPolarity(r) || backingEntryHasGrantPolarity(st, e) {
		r.PermissionPolarity = PermissionGrantOrRelax
	} else if strings.TrimSpace(r.PermissionPolarity) == "" {
		if rulePol := classifyRuleOwnNonGrantPolarity(r); rulePol != "" {
			r.PermissionPolarity = rulePol
		} else if pol := entry.ClassifyEntryPermissionPolarity(e, ""); pol != "" {
			r.PermissionPolarity = pol
		}
	}

	return len(r.HydratedDays) != prevDays || len(r.HydratedWeeks) != prevWeeks || len(r.HydratedSceneTypes) != prevScenes
}

// backingFullPoolScans counts full-pool O(N) scans inside backingEntriesForRuleWithIndex
// (inspected by unit tests to ensure batch exports never fall back to O(R*N) pool scans).
var backingFullPoolScans atomic.Int64

// backingEntryIndex maps non-empty e.LedgerRef -> []*entry.Entry built in a single O(N) pass.
type backingEntryIndex struct {
	byRef map[string][]*entry.Entry
}

func buildBackingEntryIndex(st *store.State) *backingEntryIndex {
	if st == nil {
		return nil
	}
	if len(st.Entries) == 0 {
		return &backingEntryIndex{}
	}
	byRef := make(map[string][]*entry.Entry)
	for _, e := range st.Entries {
		if e == nil || e.LedgerRef == "" {
			continue
		}
		byRef[e.LedgerRef] = append(byRef[e.LedgerRef], e)
	}
	return &backingEntryIndex{byRef: byRef}
}

type safetyGateResult struct {
	blocked bool
	reason  string
}

type standingResult struct {
	qualified bool
	reason    string
}

// exportBatchCtx holds read-only per-batch lookup indices and per-rule memoization tables
// constructed once at the start of a batch export (ExportResident*, ExportAll*, ExportStanding*,
// Format*Lines) to eliminate O(R*N) full-pool scans and repeated regex/provenance evaluation.
// When idxOnly is true (used by mutating passes like EvaluateAutoPromotionsBounded), only the
// read-only st.Entries LedgerRef index is used and per-rule results are not memoized.
type exportBatchCtx struct {
	s                   *State
	st                  *store.State
	backingIdx          *backingEntryIndex
	superseded          map[string]bool
	extraTombstones     []entry.LineageTombstone
	asOf                string
	pol                 Policy
	preserveCoreProfile bool
	recallTier1         bool
	idxOnly             bool

	backingByRule    map[*LedgerRule][]*entry.Entry
	tombstonedByRule map[*LedgerRule]bool
	entryClass       map[*entry.Entry]entry.MemoryClass
	classFalse       map[*LedgerRule]entry.MemoryClass
	classTrue        map[*LedgerRule]entry.MemoryClass
	permPolByRule    map[*LedgerRule]string
	provByRule       map[*LedgerRule]RuleProvenance
	provV07ByRule    map[*LedgerRule]RuleProvenanceV07
	directByRule     map[*LedgerRule]directRuleProvenance
	safetyFalse      map[*LedgerRule]safetyGateResult
	safetyTrue       map[*LedgerRule]safetyGateResult
	textSafetyByRule map[*LedgerRule]string
	cbByChannel      map[string]CircuitBreakerStatus
	standingByRule   map[*LedgerRule]standingResult
	hotByRule        map[*LedgerRule]bool
	visByRule        map[*LedgerRule]VisibilityResult
}

func newExportBatchCtx(s *State, st *store.State, asOf string, pol Policy, preserveCoreProfile bool) *exportBatchCtx {
	return newExportBatchCtxWithTombstones(s, st, asOf, pol, preserveCoreProfile, nil)
}

func newExportBatchCtxWithTombstones(s *State, st *store.State, asOf string, pol Policy, preserveCoreProfile bool, extraTombstones []entry.LineageTombstone) *exportBatchCtx {
	b := &exportBatchCtx{
		s:                   s,
		st:                  st,
		backingIdx:          buildBackingEntryIndex(st),
		extraTombstones:     extraTombstones,
		asOf:                dayPrefix(asOf),
		pol:                 pol.Normalized(),
		preserveCoreProfile: preserveCoreProfile,
		recallTier1:         RecallTier1Enabled(),
	}
	if s != nil && len(s.Rules) > 0 {
		sup := s.supersededRuleSetWith(st, extraTombstones, b)
		if sup == nil {
			sup = make(map[string]bool)
		}
		b.superseded = sup
	}
	return b
}

func newIndexOnlyBatchCtx(s *State, st *store.State, asOf string, pol Policy) *exportBatchCtx {
	b := &exportBatchCtx{
		s:           s,
		st:          st,
		backingIdx:  buildBackingEntryIndex(st),
		asOf:        dayPrefix(asOf),
		pol:         pol.Normalized(),
		recallTier1: RecallTier1Enabled(),
		idxOnly:     true,
	}
	if s != nil && len(s.Rules) > 0 {
		sup := s.SupersededRuleSet()
		if sup == nil {
			sup = make(map[string]bool)
		}
		b.superseded = sup
	}
	return b
}

func isRuleTombstonedWith(s *State, r *LedgerRule, batch *exportBatchCtx) bool {
	if r == nil || s == nil {
		return false
	}
	var extra []entry.LineageTombstone
	if batch != nil && batch.s == s {
		extra = batch.extraTombstones
	}
	if len(s.RejectedLineages) == 0 && len(extra) == 0 {
		return false
	}
	if batch != nil && !batch.idxOnly && batch.s == s {
		if batch.tombstonedByRule != nil {
			if cached, ok := batch.tombstonedByRule[r]; ok {
				return cached
			}
		} else {
			batch.tombstonedByRule = make(map[*LedgerRule]bool, len(s.Rules))
		}
		res := s.IsRuleTombstonedWithExtra(r, extra)
		batch.tombstonedByRule[r] = res
		return res
	}
	return s.IsRuleTombstonedWithExtra(r, extra)
}

func (b *exportBatchCtx) backingEntries(r *LedgerRule, st *store.State) []*entry.Entry {
	if r == nil || st == nil {
		return nil
	}
	if b == nil || b.st != st {
		return backingEntriesForRule(r, st)
	}
	if b.idxOnly {
		return backingEntriesForRuleWithIndex(r, st, b.backingIdx)
	}
	if b.backingByRule == nil {
		b.backingByRule = make(map[*LedgerRule][]*entry.Entry)
	} else if cached, ok := b.backingByRule[r]; ok {
		return cached
	}
	out := backingEntriesForRuleWithIndex(r, st, b.backingIdx)
	b.backingByRule[r] = out
	return out
}

// backingEntriesForRule collects unique L0 entries referenced by r.EvidenceIDs, r.ViolationIDs, or e.LedgerRef==r.ID.
func backingEntriesForRule(r *LedgerRule, st *store.State) []*entry.Entry {
	return backingEntriesForRuleWithIndex(r, st, nil)
}

func backingEntriesForRuleWithIndex(r *LedgerRule, st *store.State, idx *backingEntryIndex) []*entry.Entry {
	if r == nil || st == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []*entry.Entry
	add := func(id string) {
		b := BaseEntryID(id)
		if b == "" || seen[b] {
			return
		}
		if e := st.Entries[b]; e != nil {
			seen[b] = true
			out = append(out, e)
		}
	}
	for _, eid := range r.EvidenceIDs {
		add(eid)
	}
	for _, vid := range r.ViolationIDs {
		add(vid)
	}
	if idx != nil && r.ID != "" {
		for _, e := range idx.byRef[r.ID] {
			add(e.ID)
		}
	} else {
		backingFullPoolScans.Add(1)
		for _, e := range st.Entries {
			if e != nil && e.LedgerRef == r.ID {
				add(e.ID)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// HydrateRule hydrates r from all backing L0 entries in st without mutating DistinctDays or counts (N-1).
func HydrateRule(r *LedgerRule, st *store.State) bool {
	return hydrateRuleWithIndex(r, st, nil)
}

func hydrateRuleWithIndex(r *LedgerRule, st *store.State, idx *backingEntryIndex) bool {
	if r == nil || st == nil {
		return false
	}
	changed := false
	prevPol := r.PermissionPolarity
	roots := backingEntriesForRuleWithIndex(r, st, idx)
	var allExpanded []*entry.Entry
	var classRoots []*entry.Entry
	workspaces := map[string]bool{}
	for _, e := range roots {
		if HydrateFromEntry(r, st, e) {
			changed = true
		}
		for _, item := range expandEntryForHydration(st, e) {
			allExpanded = append(allExpanded, item)
			for _, ev := range st.EntryEvidence(item) {
				ws := strings.TrimSpace(ev.Workspace)
				if ws != "" && ev.Source != entry.SrcMemory && !ev.Reported &&
					!entry.IsAutomatedOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
					workspaces[ws] = true
				}
			}
		}
		if e.Grain == entry.Class && st.EntryEvidenceCount(e) == 0 {
			classRoots = append(classRoots, e)
			visitClassMemberLeaves(st, e, func(q classLeafQuote) bool {
				if q.Workspace != "" {
					workspaces[q.Workspace] = true
				}
				return true
			})
		}
		if e.Grain == entry.Abstract && st.EntryEvidenceCount(e) == 0 {
			if ms := st.MemberSummaryOf(e); ms != nil && ms.Ledger != nil && ms.Ledger.Hydrate != nil {
				for _, ws := range ms.Ledger.Hydrate.Workspaces {
					if ws != "" {
						workspaces[ws] = true
					}
				}
			}
		}
	}
	if len(allExpanded) > 0 {
		if hasDistinctCrossDomainEvents(st, allExpanded, classRoots) {
			if !slices.Contains(r.HydratedSceneTypes, entry.SceneCrossDomain) {
				r.HydratedSceneTypes = addSortedUnique(r.HydratedSceneTypes, entry.SceneCrossDomain)
				changed = true
			}
		} else if slices.Contains(r.HydratedSceneTypes, entry.SceneCrossDomain) {
			r.HydratedSceneTypes = slices.DeleteFunc(slices.Clone(r.HydratedSceneTypes), func(sc string) bool {
				return sc == entry.SceneCrossDomain
			})
			changed = true
		}
	}
	if len(workspaces) >= 2 && !slices.Contains(r.HydratedSceneTypes, entry.SceneMultiWorkspace) {
		r.HydratedSceneTypes = addSortedUnique(r.HydratedSceneTypes, entry.SceneMultiWorkspace)
		changed = true
	}
	// Enforce fail-closed grant union even when roots is empty or when a weaker
	// polarity was already stored; backfill empty polarity from the rule's own
	// wording when Tier 1 recall is active.
	if ruleOwnHasGrantPolarity(r) || anyBackingEntryHasGrantPolarity(st, roots) {
		r.PermissionPolarity = PermissionGrantOrRelax
	} else if RecallTier1Enabled() && strings.TrimSpace(r.PermissionPolarity) == "" {
		if pol := classifyRuleOwnNonGrantPolarity(r); pol != "" {
			r.PermissionPolarity = pol
		}
	}
	if r.PermissionPolarity != prevPol {
		changed = true
	}
	return changed
}

// HydrateState deterministically hydrates every live unmerged rule in s from st (0 LLM calls, N-1 safe).
func HydrateState(s *State, st *store.State) int {
	if s == nil || st == nil {
		return 0
	}
	idx := buildBackingEntryIndex(st)
	n := 0
	for _, r := range s.Sorted(func(r *LedgerRule) bool { return r.MergedInto == "" && r.Status.Live() }) {
		if hydrateRuleWithIndex(r, st, idx) {
			n++
		}
	}
	return n
}

// --- Tiered Governance, Safety Gates, Promotion Rules, Conflict Resolution, Circuit Breaker ---

// IsExplicitlyConfirmed reports whether a person or supervisor explicitly
// confirmed the rule. Auto-promoted evidence and hypothesis seeds return false;
// a user wording edit remains an independent confirmation signal here.
func IsExplicitlyConfirmed(r *LedgerRule) bool {
	if r == nil || r.Origin == OriginSeedHypothesis {
		return false
	}
	return r.UserEdited || entry.HasExplicitConfirmation(r.Origin, r.ConfirmedBy, r.HardReason)
}

// IsUserOrSeedConfirmed keeps the existing call sites on the shared authority
// predicate; supervisor decisions count as explicit confirmation too.
func IsUserOrSeedConfirmed(r *LedgerRule) bool { return IsExplicitlyConfirmed(r) }

// EffectivePermissionPolarity returns r's permission polarity, classifying deterministically when unset.
// Any grant_or_relax cue across Text, CompactText, Exception, or Situation locks to PermissionGrantOrRelax.
// Pure non-grant anti-misread guardrails default to PermissionNeutral; unknown rules remain "" (blocked).
func EffectivePermissionPolarity(r *LedgerRule) string {
	return effectivePermissionPolarityWith(r, nil, nil)
}

func ruleOwnHasGrantPolarity(r *LedgerRule) bool {
	if r == nil {
		return false
	}
	if NormalizePermissionPolarity(r.PermissionPolarity) == PermissionGrantOrRelax {
		return true
	}
	// Grant cues outrank the hint, so a neutral hint only skips the restrict/neutral matching that cannot yield a grant.
	for _, field := range []string{r.Text, r.CompactText, r.Exception, r.Situation} {
		if strings.TrimSpace(field) != "" && entry.ClassifyPermissionPolarity(field, PermissionNeutral) == PermissionGrantOrRelax {
			return true
		}
	}
	return false
}

func classifyRuleOwnNonGrantPolarity(r *LedgerRule) string {
	if r == nil {
		return ""
	}
	if det := entry.ClassifyPermissionPolarity(r.Text, r.PermissionPolarity); det != "" {
		return det
	}
	if r.Kind == KindGuardrail || r.GuardrailExempt {
		return PermissionNeutral
	}
	return ""
}

func backingEntryHasGrantPolarity(st *store.State, e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if entry.ClassifyEntryPermissionPolarity(e, PermissionNeutral) == PermissionGrantOrRelax {
		return true
	}
	for _, field := range []string{e.Exception, e.Situation, st.EntryImpactAction(e)} {
		if strings.TrimSpace(field) != "" && entry.ClassifyPermissionPolarity(field, PermissionNeutral) == PermissionGrantOrRelax {
			return true
		}
	}
	for _, sit := range e.Situations {
		if strings.TrimSpace(sit) != "" && entry.ClassifyPermissionPolarity(sit, PermissionNeutral) == PermissionGrantOrRelax {
			return true
		}
	}
	return false
}

func anyBackingEntryHasGrantPolarity(st *store.State, backing []*entry.Entry) bool {
	for _, e := range backing {
		if backingEntryHasGrantPolarity(st, e) {
			return true
		}
	}
	return false
}

func effectivePermissionPolarityWith(r *LedgerRule, st *store.State, batch *exportBatchCtx) string {
	if r == nil {
		return ""
	}
	canCache := batch != nil && !batch.idxOnly && batch.st == st
	if canCache && batch.permPolByRule != nil {
		if cached, ok := batch.permPolByRule[r]; ok {
			return cached
		}
	}
	// Fail-closed grant union across all rule text fields and all backing entries
	// always overrides weaker stored polarity or guardrail defaults.
	var res string
	if ruleOwnHasGrantPolarity(r) || (st != nil && anyBackingEntryHasGrantPolarity(st, batch.backingEntries(r, st))) {
		res = PermissionGrantOrRelax
	} else {
		res = classifyRuleOwnNonGrantPolarity(r)
	}
	if canCache {
		if batch.permPolByRule == nil {
			batch.permPolByRule = make(map[*LedgerRule]string)
		}
		batch.permPolByRule[r] = res
	}
	return res
}

// RuleMemoryClassV06 resolves the memory class of r using its backing entries when available or its text/kind.
func RuleMemoryClassV06(r *LedgerRule, st *store.State) entry.MemoryClass {
	return ruleMemoryClassV06(r, st, false)
}

// RuleMemoryClassV06PreservingCoreProfile resolves the memory class of r like
// RuleMemoryClassV06 while preserving entry.ClassCoreProfile when all backing
// entries classify as core_profile instead of falling through to ClassEphemeral.
func RuleMemoryClassV06PreservingCoreProfile(r *LedgerRule, st *store.State) entry.MemoryClass {
	return ruleMemoryClassV06(r, st, true)
}

func ruleMemoryClassV06(r *LedgerRule, st *store.State, preserveCoreProfile bool) entry.MemoryClass {
	return ruleMemoryClassV06With(r, st, preserveCoreProfile, nil)
}

func ruleMemoryClassV06With(r *LedgerRule, st *store.State, preserveCoreProfile bool, batch *exportBatchCtx) entry.MemoryClass {
	if r == nil {
		return ""
	}
	canCache := batch != nil && !batch.idxOnly && batch.st == st
	if canCache {
		if preserveCoreProfile {
			if mc, ok := batch.classTrue[r]; ok {
				return mc
			}
		} else if mc, ok := batch.classFalse[r]; ok {
			return mc
		}
	}
	var mcTrue, mcFalse entry.MemoryClass
	switch {
	case entry.IsAdhocIncidentShellText(r.Text) || (r.CompactText != "" && entry.IsAdhocIncidentShellText(r.CompactText)):
		mcTrue, mcFalse = entry.ClassEphemeral, entry.ClassEphemeral
	case r.Origin == OriginCorroboratedClue &&
		(entry.IsAssistantReportingScriptText(r.Text) || (r.CompactText != "" && entry.IsAssistantReportingScriptText(r.CompactText))):
		mcTrue, mcFalse = entry.ClassEphemeral, entry.ClassEphemeral
	default:
		classified := false
		if st != nil {
			bks := batch.backingEntries(r, st)
			if len(bks) > 0 {
				classified = true
				var sawUniversal, sawWorkflow, sawPrinciple, sawCoreProfile, sawEnv bool
				for _, e := range bks {
					var ec entry.MemoryClass
					if canCache && batch.entryClass != nil {
						var ok bool
						ec, ok = batch.entryClass[e]
						if !ok {
							ec = entry.ClassifyMemoryClassV06(e)
							batch.entryClass[e] = ec
						}
					} else if canCache {
						batch.entryClass = make(map[*entry.Entry]entry.MemoryClass)
						ec = entry.ClassifyMemoryClassV06(e)
						batch.entryClass[e] = ec
					} else {
						ec = entry.ClassifyMemoryClassV06(e)
					}
					switch ec {
					case entry.ClassUniversalContract:
						sawUniversal = true
					case entry.ClassWorkflowPolicy:
						sawWorkflow = true
					case entry.ClassPrinciple:
						sawPrinciple = true
					case entry.ClassCoreProfile:
						sawCoreProfile = true
					case entry.ClassEnvProcedure, entry.ClassOpsRunbook:
						sawEnv = true
					}
					if sawUniversal {
						break
					}
				}
				switch {
				case sawUniversal:
					mcTrue, mcFalse = entry.ClassUniversalContract, entry.ClassUniversalContract
				case sawWorkflow:
					mcTrue, mcFalse = entry.ClassWorkflowPolicy, entry.ClassWorkflowPolicy
				case sawPrinciple:
					mcTrue, mcFalse = entry.ClassPrinciple, entry.ClassPrinciple
				case sawCoreProfile:
					mcTrue = entry.ClassCoreProfile
					if sawEnv {
						mcFalse = entry.ClassEnvProcedure
					} else {
						mcFalse = entry.ClassEphemeral
					}
				case sawEnv:
					mcTrue, mcFalse = entry.ClassEnvProcedure, entry.ClassEnvProcedure
				default:
					mcTrue, mcFalse = entry.ClassEphemeral, entry.ClassEphemeral
				}
			}
		}
		if !classified {
			var fallback entry.MemoryClass
			if r.GuardrailExempt || r.Kind == KindGuardrail {
				fallback = entry.ClassUniversalContract
			} else {
				probe := &entry.Entry{
					Facet: entry.Interaction,
					Text:  r.Text,
				}
				if sc := normalizeScope(r.Scope); sc == "global" {
					probe.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
				} else if kind, name, ok := strings.Cut(sc, ":"); ok {
					probe.Scopes = []entry.Scope{{Kind: kind, Name: name}}
				}
				fallback = entry.ClassifyMemoryClassV06(probe)
			}
			mcTrue, mcFalse = fallback, fallback
		}
	}
	if canCache {
		if batch.classTrue == nil {
			batch.classTrue = make(map[*LedgerRule]entry.MemoryClass)
		}
		if batch.classFalse == nil {
			batch.classFalse = make(map[*LedgerRule]entry.MemoryClass)
		}
		batch.classTrue[r] = mcTrue
		batch.classFalse[r] = mcFalse
	}
	if preserveCoreProfile {
		return mcTrue
	}
	return mcFalse
}

// CircuitBreakerStatus reports whether a (memory_class, origin) sub-channel has tripped the 14-day >= 2
// withdrawal circuit breaker.
type CircuitBreakerStatus struct {
	Channel         string `json:"channel"`
	Withdrawals14d  int    `json:"withdrawals_14d"`
	Tripped         bool   `json:"tripped"`
	ISOWeeksBoost   int    `json:"iso_weeks_boost,omitempty"`
	SceneTypesBoost int    `json:"scene_types_boost,omitempty"`
	AlertMessage    string `json:"alert_message,omitempty"`
}

// CircuitBreakerFor inspects user withdrawals in s.RejectedLineages over the inclusive 14-day window ending
// on asOfDay for the given (memClass, origin) sub-channel. Tombstones without a resolvable ledger rule
// (empty or unknown LedgerRef) are skipped for circuit-breaker accounting while remaining active for
// lineage resurrection blocking.
func (s *State) CircuitBreakerFor(memClass entry.MemoryClass, origin, asOfDay string) CircuitBreakerStatus {
	mc := string(memClass)
	if mc == "" {
		mc = string(entry.ClassUniversalContract)
	}
	orig := strings.TrimSpace(origin)
	if orig == "" {
		orig = OriginExtracted
	}
	channel := mc + "|" + orig
	st := CircuitBreakerStatus{Channel: channel}
	if s == nil || len(s.RejectedLineages) == 0 {
		return st
	}
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	if asOf == "" {
		return st
	}
	from := dayAdd(asOf, -(CircuitBreakerWindowDays - 1))
	count := 0
	for _, ts := range s.RejectedLineages {
		// Only count explicit user/mark_wrong/retire withdrawals, never merges.
		if strings.EqualFold(ts.Reason, "merged") {
			continue
		}
		d := dayPrefix(ts.MarkedAt)
		if d == "" || d < from || d > asOf {
			continue
		}
		ref := strings.TrimSpace(ts.LedgerRef)
		if ref == "" {
			continue
		}
		r := s.Resolve(ref)
		if r == nil {
			continue
		}
		tsOrigin := OriginExtracted
		if r.Origin != "" {
			tsOrigin = r.Origin
		}
		tsClass := entry.ClassUniversalContract
		if rmc := RuleMemoryClassV06(r, nil); rmc != "" && rmc != entry.ClassEphemeral {
			tsClass = rmc
		}
		if string(tsClass) == mc && tsOrigin == orig {
			count++
		}
	}
	st.Withdrawals14d = count
	if count >= CircuitBreakerWithdrawals {
		st.Tripped = true
		st.ISOWeeksBoost = 1
		st.SceneTypesBoost = 1
		st.AlertMessage = fmt.Sprintf("sub-channel %s tripped 14d withdrawal circuit breaker (%d withdrawals): standing threshold raised to >=%d ISO weeks and >=%d SceneTypes",
			channel, count, SchemeAMinISOWeeks+1, SchemeAMinSceneTypes+1)
	}
	return st
}

func (s *State) circuitBreakerForWith(memClass entry.MemoryClass, origin, asOfDay string, batch *exportBatchCtx) CircuitBreakerStatus {
	if batch != nil && !batch.idxOnly && batch.s == s && dayPrefix(asOfDay) == batch.asOf {
		mc := string(memClass)
		if mc == "" {
			mc = string(entry.ClassUniversalContract)
		}
		orig := strings.TrimSpace(origin)
		if orig == "" {
			orig = OriginExtracted
		}
		channel := mc + "|" + orig
		if batch.cbByChannel != nil {
			if cached, ok := batch.cbByChannel[channel]; ok {
				return cached
			}
		}
		res := s.CircuitBreakerFor(memClass, origin, asOfDay)
		if batch.cbByChannel == nil {
			batch.cbByChannel = make(map[string]CircuitBreakerStatus)
		}
		batch.cbByChannel[channel] = res
		return res
	}
	return s.CircuitBreakerFor(memClass, origin, asOfDay)
}

// RuleProvenance summarizes deduplicated evidence provenance used by MeetsSchemeA, Recall, Hot Slot, and RankScore.
type RuleProvenance struct {
	Days               []string
	UserWeeks          []string
	SceneTypes         []string
	QuoteIDs           []string
	NonS6UserQuotes    int
	DedupEventCount    int // deduplicated by (BaseEntryID, day) across evidence + violations
	HighStart          bool
	FromS6             bool
	StableBacking      bool
	StableBackingCount int
	LatestActivityDay  string
}

// CollectRuleProvenance aggregates hydrated and live backing provenance for r without mutating r.
func CollectRuleProvenance(r *LedgerRule, st *store.State) RuleProvenance {
	return collectRuleProvenanceWith(r, st, nil)
}

func collectRuleProvenanceWith(r *LedgerRule, st *store.State, batch *exportBatchCtx) RuleProvenance {
	var p RuleProvenance
	if r == nil {
		return p
	}
	canCache := batch != nil && !batch.idxOnly && batch.st == st
	if canCache && batch.provByRule != nil {
		if cached, ok := batch.provByRule[r]; ok {
			return cached
		}
	}
	p.FromS6 = r.Origin == OriginCorroboratedClue
	p.Days = addSortedUnique(nil, r.DistinctDays...)
	p.Days = addSortedUnique(p.Days, r.HydratedDays...)
	p.UserWeeks = addSortedUnique(nil, r.HydratedWeeks...)
	p.SceneTypes = addSortedUnique(nil, r.HydratedSceneTypes...)

	if r.PromotionBasis != nil {
		p.SceneTypes = addSortedUnique(p.SceneTypes, r.PromotionBasis.SceneTypes...)
		for _, qid := range r.PromotionBasis.QuoteIDs {
			p.QuoteIDs = addUnique(p.QuoteIDs, qid)
		}
	}

	// Track deduplicated (BaseEntryID, day) events across EvidenceIDs & ViolationIDs without double-counting.
	eventPairs := map[string]bool{}
	addPair := func(baseID, day string) {
		b := BaseEntryID(baseID)
		d := dayPrefix(day)
		if b == "" {
			return
		}
		if d == "" {
			d = dayPrefix(r.LastEvidenceAt)
		}
		eventPairs[b+"|"+d] = true
	}
	for _, eid := range r.EvidenceIDs {
		addPair(eid, parseSightingDay(eid))
	}
	for _, vid := range r.ViolationIDs {
		addPair(vid, parseSightingDay(vid))
	}
	for _, ve := range r.ViolationEvents {
		addPair(ve.ID, ve.Day)
	}

	if r.ViolationCount > 0 || r.LastViolationAt != "" {
		p.HighStart = true
	}
	if entry.IsExplicitCorrectionText(r.Text) {
		p.HighStart = true
	}

	// Inspect backing entries in st (1-hop abstract->members and 1-hop class->leaf quotes without 2-hop drilldown).
	roots := batch.backingEntries(r, st)
	var allExpanded []*entry.Entry
	var classRoots []*entry.Entry
	workspaces := map[string]bool{}
	seenQuoteKey := map[string]bool{}
	leafDays := map[string]bool{}
	leafWeeks := map[string]bool{}
	leafScenes := map[string]bool{}
	for _, root := range roots {
		if entry.IsAssistantNote(root.Origin) {
			p.FromS6 = true
		}
		if root.Status == entry.Stable {
			p.StableBacking = true
			if root.Live() {
				p.StableBackingCount++
			}
		}
		if strings.EqualFold(root.Type, "correction") {
			p.HighStart = true
		}
		for _, item := range expandEntryForHydration(st, root) {
			allExpanded = append(allExpanded, item)
			for _, d := range st.EntryActiveDays(item) {
				if dp := dayPrefix(d); dp != "" {
					leafDays[dp] = true
					addPair(item.ID, dp)
				}
			}
			obsWeeks, obsScenes := st.EntryObservedProvenance(item)
			for _, w := range obsWeeks {
				if w = strings.TrimSpace(w); w != "" {
					leafWeeks[w] = true
				}
			}
			for _, sc := range obsScenes {
				if sc = strings.TrimSpace(sc); sc != "" {
					leafScenes[sc] = true
				}
			}
			for _, ev := range st.EntryEvidence(item) {
				if dp := dayPrefix(ev.Day); dp != "" {
					leafDays[dp] = true
					addPair(item.ID, dp)
				}
				if entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
					qh := entry.QuoteNormHash(norm.Q(st.QuoteOf(ev)))
					key := quoteDedupKey(ev.Day, ev.Ref, qh)
					if key == "" || !seenQuoteKey[key] {
						if key != "" {
							seenQuoteKey[key] = true
						}
						p.NonS6UserQuotes++
					}
					if w := entry.ISOWeekOfDay(ev.Day); w != "" {
						leafWeeks[w] = true
					}
					qid := item.ID
					if ev.QuoteRef != "" {
						qid = ev.QuoteRef
					}
					if len(p.QuoteIDs) < MaxPromotionQuoteIDs {
						p.QuoteIDs = addUnique(p.QuoteIDs, qid)
					}
					if ev.Authority == entry.AuthDirectSelfCorrection && strings.EqualFold(item.Type, "correction") {
						p.HighStart = true
					}
				}
				hint := st.QuoteHint(ev.Ref)
				if sc := entry.SceneTypeOfEvidenceWithHint(ev, hint); sc != "" {
					leafScenes[sc] = true
				}
				ws := strings.TrimSpace(ev.Workspace)
				if ws != "" && ev.Source != entry.SrcMemory && !ev.Reported &&
					!entry.IsAutomatedOwnerQuote(ev, hint, entry.ProfileDefault) {
					workspaces[ws] = true
				}
			}
		}
		if root.Grain == entry.Class && st.EntryEvidenceCount(root) == 0 {
			classRoots = append(classRoots, root)
			visitClassMemberLeaves(st, root, func(q classLeafQuote) bool {
				key := quoteDedupKey(q.Day, q.Ref, q.QuoteHash)
				if key != "" {
					if seenQuoteKey[key] {
						return true
					}
					seenQuoteKey[key] = true
				}
				p.NonS6UserQuotes++
				leafDays[q.Day] = true
				addPair(q.LeafID, q.Day)
				if w := entry.ISOWeekOfDay(q.Day); w != "" {
					leafWeeks[w] = true
				}
				if q.SceneType != "" {
					leafScenes[q.SceneType] = true
				}
				qid := q.LeafID
				if q.QuoteRef != "" {
					qid = q.QuoteRef
				}
				if len(p.QuoteIDs) < MaxPromotionQuoteIDs {
					p.QuoteIDs = addUnique(p.QuoteIDs, qid)
				}
				if q.Workspace != "" {
					workspaces[q.Workspace] = true
				}
				return true
			})
		}
		if root.Grain == entry.Abstract && st.EntryEvidenceCount(root) == 0 {
			if ms := st.MemberSummaryOf(root); ms != nil && ms.Ledger != nil && ms.Ledger.Hydrate != nil {
				h := ms.Ledger.Hydrate
				for _, w := range h.Weeks {
					if w = strings.TrimSpace(w); w != "" {
						leafWeeks[w] = true
					}
				}
				for _, sc := range h.Scenes {
					if sc = strings.TrimSpace(sc); sc != "" {
						leafScenes[sc] = true
					}
				}
				p.NonS6UserQuotes += h.NonS6Quotes
				if h.HighStart {
					p.HighStart = true
				}
				for _, qid := range h.QuoteIDs {
					if len(p.QuoteIDs) < MaxPromotionQuoteIDs {
						p.QuoteIDs = addUnique(p.QuoteIDs, qid)
					}
				}
				for _, pair := range h.DayPairs {
					eventPairs[pair] = true
					if _, dp, ok := strings.Cut(pair, "|"); ok && dp != "" {
						leafDays[dp] = true
					}
				}
				for _, ws := range h.Workspaces {
					if ws != "" {
						workspaces[ws] = true
					}
				}
			}
		}
	}
	p.Days = mergeSortedUnique(p.Days, leafDays)
	p.UserWeeks = mergeSortedUnique(p.UserWeeks, leafWeeks)
	p.SceneTypes = mergeSortedUnique(p.SceneTypes, leafScenes)
	if len(allExpanded) > 0 {
		if hasDistinctCrossDomainEvents(st, allExpanded, classRoots) {
			p.SceneTypes = addSortedUnique(p.SceneTypes, entry.SceneCrossDomain)
		} else {
			p.SceneTypes = slices.DeleteFunc(p.SceneTypes, func(sc string) bool {
				return sc == entry.SceneCrossDomain
			})
		}
	}
	if len(workspaces) >= 2 {
		p.SceneTypes = addSortedUnique(p.SceneTypes, entry.SceneMultiWorkspace)
	}

	// When st is nil (e.g. evaluating from persisted ledger-state.json alone), HydratedWeeks and PromotionBasis
	// preserve non-S6 user-quote provenance (HydratedWeeks is populated exclusively from non-S6 user quotes).
	if st == nil && p.NonS6UserQuotes == 0 {
		if r.PromotionBasis != nil && len(r.PromotionBasis.QuoteIDs) > 0 {
			p.NonS6UserQuotes = len(r.PromotionBasis.QuoteIDs)
		} else if len(r.HydratedWeeks) > 0 {
			p.NonS6UserQuotes = len(r.HydratedWeeks)
			for _, eid := range r.BaseEvidenceIDs() {
				if len(p.QuoteIDs) < MaxPromotionQuoteIDs {
					p.QuoteIDs = addUnique(p.QuoteIDs, eid)
				}
			}
		}
	}

	p.DedupEventCount = max(len(eventPairs), len(p.Days))
	p.LatestActivityDay = dayPrefix(r.LastEvidenceAt)
	if v := dayPrefix(r.LastViolationAt); v > p.LatestActivityDay {
		p.LatestActivityDay = v
	}
	if len(p.Days) > 0 && p.Days[len(p.Days)-1] > p.LatestActivityDay {
		p.LatestActivityDay = p.Days[len(p.Days)-1]
	}
	if canCache {
		if batch.provByRule == nil {
			batch.provByRule = make(map[*LedgerRule]RuleProvenance)
		}
		batch.provByRule[r] = p
	}
	return p
}

// IsRuleBlockedBySafetyGates enforces the shared hard safety gates across automatic standing promotion,
// [硬] escalation, and Band 0 hot-slot admission:
//   - Lineage tombstone
//   - OriginSeedHypothesis
//   - Adhoc incident shell
//   - S6 assistant reporting script
//   - Permission polarity (grant_or_relax or unknown/empty blocked; user/seed confirmed exempt from unknown block
//     but grant_or_relax is STILL blocked from Band 0 auto-admission!)
//   - env_procedure / ephemeral classification & non-global scope
func (s *State) IsRuleBlockedBySafetyGates(r *LedgerRule, st *store.State) (bool, string) {
	return s.isRuleBlockedBySafetyGates(r, st, false)
}

func (s *State) isRuleBlockedBySafetyGates(r *LedgerRule, st *store.State, preserveCoreProfile bool) (bool, string) {
	return s.isRuleBlockedBySafetyGatesWith(r, st, preserveCoreProfile, nil)
}

func (s *State) isRuleBlockedBySafetyGatesWith(r *LedgerRule, st *store.State, preserveCoreProfile bool, batch *exportBatchCtx) (bool, string) {
	return s.isRuleBlockedBySafetyGatesCoreWith(r, st, preserveCoreProfile, batch, false)
}

func (s *State) isRuleBlockedBySafetyGatesCoreWith(r *LedgerRule, st *store.State, preserveCoreProfile bool, batch *exportBatchCtx, ignoreConflict bool) (bool, string) {
	canCache := !ignoreConflict && batch != nil && !batch.idxOnly && batch.s == s && batch.st == st && r != nil
	if canCache {
		if preserveCoreProfile {
			if cached, ok := batch.safetyTrue[r]; ok {
				return cached.blocked, cached.reason
			}
		} else if cached, ok := batch.safetyFalse[r]; ok {
			return cached.blocked, cached.reason
		}
	}
	storeResult := func(blocked bool, reason string) (bool, string) {
		if canCache {
			if preserveCoreProfile {
				if batch.safetyTrue == nil {
					batch.safetyTrue = make(map[*LedgerRule]safetyGateResult)
				}
				batch.safetyTrue[r] = safetyGateResult{blocked: blocked, reason: reason}
			} else {
				if batch.safetyFalse == nil {
					batch.safetyFalse = make(map[*LedgerRule]safetyGateResult)
				}
				batch.safetyFalse[r] = safetyGateResult{blocked: blocked, reason: reason}
			}
		}
		return blocked, reason
	}
	if r == nil || r.MergedInto != "" || r.Status == StatusRetired || r.Status == StatusDemoted {
		return storeResult(true, "inactive")
	}
	if r.Origin == OriginSeedHypothesis {
		return storeResult(true, "seed_hypothesis")
	}
	if s != nil && isRuleTombstonedWith(s, r, batch) {
		return storeResult(true, "lineage_tombstone")
	}
	if !ignoreConflict && s != nil && isSupersededByLiveRuleWith(s, st, r.ID, batch) {
		return storeResult(true, entry.ExitReasonSupersededByAuthority)
	}
	if reason := recallTextSafetyBlockWith(r, st, batch); reason != "" {
		return storeResult(true, reason)
	}
	pol := effectivePermissionPolarityWith(r, st, batch)
	if pol == PermissionGrantOrRelax {
		return storeResult(true, "permission_grant_or_relax")
	}
	if !IsUserOrSeedConfirmed(r) && !entry.IsPermissionPolarityAllowedForAutoStanding(pol) {
		return storeResult(true, "permission_polarity_unknown")
	}
	if normalizeScope(r.Scope) != "global" {
		return storeResult(true, "non_global_scope")
	}
	if !r.GuardrailExempt && !IsUserOrSeedConfirmed(r) {
		mc := ruleMemoryClassV06With(r, st, preserveCoreProfile, batch)
		if mc == entry.ClassEnvProcedure || mc == entry.ClassOpsRunbook || mc == entry.ClassEphemeral {
			return storeResult(true, string(mc))
		}
	}
	return storeResult(false, "")
}

// MeetsSchemeA evaluates the automatic standing promotion gate (safety gates, S6 corroboration, and circuit breaker):
//   - Passes all safety gates (tombstone, polarity, adhoc shell, S6 script, non-env_procedure, global scope);
//   - |ISOWeeks_user| >= 3 (+ circuit breaker boost);
//   - |SceneTypes| >= 2 (+ circuit breaker boost);
//   - NonS6UserQuotes >= 1 (mandatory for every rule, including corroborated S6 clues).
//
// Confidence / RankScore is NEVER an admission channel; single-day promotion is strictly 0 by construction.
func (s *State) MeetsSchemeA(r *LedgerRule, st *store.State, asOfDay string) (bool, *PromotionBasis, string) {
	return s.meetsSchemeA(r, st, asOfDay, false)
}

func (s *State) meetsSchemeA(r *LedgerRule, st *store.State, asOfDay string, preserveCoreProfile bool) (bool, *PromotionBasis, string) {
	return s.meetsSchemeAWith(r, st, asOfDay, preserveCoreProfile, nil)
}

func (s *State) meetsSchemeAWith(r *LedgerRule, st *store.State, asOfDay string, preserveCoreProfile bool, batch *exportBatchCtx) (bool, *PromotionBasis, string) {
	return s.meetsSchemeACoreWith(r, st, asOfDay, preserveCoreProfile, batch, false)
}

func (s *State) meetsSchemeACoreWith(r *LedgerRule, st *store.State, asOfDay string, preserveCoreProfile bool, batch *exportBatchCtx, ignoreConflict bool) (bool, *PromotionBasis, string) {
	if blocked, reason := s.isRuleBlockedBySafetyGatesCoreWith(r, st, preserveCoreProfile, batch, ignoreConflict); blocked {
		return false, nil, reason
	}
	mc := ruleMemoryClassV06With(r, st, preserveCoreProfile, batch)
	cb := s.circuitBreakerForWith(mc, r.Origin, asOfDay, batch)
	minWeeks := SchemeAMinISOWeeks + cb.ISOWeeksBoost
	minScenes := SchemeAMinSceneTypes + cb.SceneTypesBoost

	if st == nil {
		b := r.PromotionBasis
		if b == nil || len(b.QuoteIDs) < SchemeAMinNonS6Quotes {
			return false, nil, "no_non_s6_user_quote"
		}
		if b.ISOWeeks < minWeeks {
			return false, nil, fmt.Sprintf("iso_weeks_%d_below_%d", b.ISOWeeks, minWeeks)
		}
		if len(b.SceneTypes) < minScenes {
			return false, nil, fmt.Sprintf("scene_types_%d_below_%d", len(b.SceneTypes), minScenes)
		}
		cp := *b
		cp.SceneTypes = slices.Clone(b.SceneTypes)
		cp.QuoteIDs = slices.Clone(b.QuoteIDs)
		return true, &cp, ""
	}
	prov := directRuleProvenanceFor(r, st, batch)
	if prov.quotes < SchemeAMinNonS6Quotes {
		return false, nil, "no_non_s6_user_quote"
	}
	if len(prov.weeks) < minWeeks {
		return false, nil, fmt.Sprintf("iso_weeks_%d_below_%d", len(prov.weeks), minWeeks)
	}
	if len(prov.scenes) < minScenes {
		return false, nil, fmt.Sprintf("scene_types_%d_below_%d", len(prov.scenes), minScenes)
	}
	if !preserveCoreProfile && mc == entry.ClassWorkflowPolicy && asOfDay != "" && prov.latestDay != "" {
		if age, ok := entry.AgeDays(prov.latestDay, asOfDay); ok && age >= WorkflowPolicyReviewDays {
			return false, nil, "workflow_policy_expired"
		}
	}
	basis := &PromotionBasis{
		ISOWeeks:   len(prov.weeks),
		SceneTypes: slices.Clone(prov.scenes),
		QuoteIDs:   slices.Clone(prov.quoteIDs),
		Method:     PromotionMethod1107Strict,
	}
	return true, basis, ""
}

// StandingQualified reports whether an active/hard rule qualifies to enter permanent standing:
//   - Must not be tombstoned, adhoc shell, or S6 reporting script;
//   - User/seed-confirmed rules (IsUserOrSeedConfirmed) always qualify;
//   - Legacy StatusActive / evidence_auto rules MUST satisfy MeetsSchemeA (otherwise they remain StatusActive
//     in recall and hot-slot layers, but are excluded from permanent standing).
func (s *State) StandingQualified(r *LedgerRule, st *store.State, asOfDay string, pol Policy) bool {
	return s.standingQualifiedWithBatch(r, st, asOfDay, pol, nil)
}

func (s *State) standingQualifiedWithBatch(r *LedgerRule, st *store.State, asOfDay string, pol Policy, batch *exportBatchCtx) bool {
	recallTier1 := RecallTier1Enabled()
	if batch != nil {
		recallTier1 = batch.recallTier1
	}
	if recallTier1 {
		return s.classifyVisibilityWithBatch(r, st, asOfDay, pol, false, batch).StandingQualified
	}
	qualified, _ := s.standingQualifiedWithReasonWith(r, st, asOfDay, pol, false, batch)
	return qualified
}

func (s *State) standingQualified(r *LedgerRule, st *store.State, asOfDay string, pol Policy, preserveCoreProfile bool) bool {
	qualified, _ := s.standingQualifiedWithReason(r, st, asOfDay, pol, preserveCoreProfile)
	return qualified
}

// standingQualifiedWithReason returns (qualified, disqualifyReason).
//   - Confirmed hard: always qualified unless merged, inactive, or blocked by its own rule-page retirement.
//   - Auto hard: status is retained, but standing admission must pass the safety gates and carry at least one
//     non-reporting direct user quote. Corroboration breadth, the 60-day decay, and shadow blocking do not apply.
//   - Non-hard active rules: unchanged MeetsSchemeA and shadow checks.
func (s *State) standingQualifiedWithReason(r *LedgerRule, st *store.State, asOfDay string, pol Policy, preserveCoreProfile bool) (bool, string) {
	return s.standingQualifiedWithReasonWith(r, st, asOfDay, pol, preserveCoreProfile, nil)
}

func (s *State) standingQualifiedWithReasonWith(r *LedgerRule, st *store.State, asOfDay string, pol Policy, preserveCoreProfile bool, batch *exportBatchCtx) (bool, string) {
	canCache := batch != nil && !batch.idxOnly && batch.s == s && batch.st == st && r != nil &&
		batch.asOf == dayPrefix(asOfDay) && batch.pol == pol.Normalized() && batch.preserveCoreProfile == preserveCoreProfile
	if canCache && batch.standingByRule != nil {
		if cached, ok := batch.standingByRule[r]; ok {
			return cached.qualified, cached.reason
		}
	}
	storeResult := func(qualified bool, reason string) (bool, string) {
		if canCache {
			if batch.standingByRule == nil {
				batch.standingByRule = make(map[*LedgerRule]standingResult)
			}
			batch.standingByRule[r] = standingResult{qualified: qualified, reason: reason}
		}
		return qualified, reason
	}
	// Evaluate ordinary standing eligibility (safety gates, auto-hard quote
	// requirement, Scheme A corroboration, and shadow mode) BEFORE checking
	// conflict supersession so superseded_by_authority never masks an underlying
	// standing disqualification if a winner is later removed by a tombstone.
	if baseOK, baseReason := s.standingQualifiedOrdinaryWith(r, st, asOfDay, pol, preserveCoreProfile, batch); !baseOK {
		return storeResult(false, baseReason)
	}
	if s != nil && isSupersededByLiveRuleWith(s, st, r.ID, batch) {
		return storeResult(false, entry.ExitReasonSupersededByAuthority)
	}
	return storeResult(true, "")
}

func (s *State) standingQualifiedOrdinaryWith(r *LedgerRule, st *store.State, asOfDay string, pol Policy, preserveCoreProfile bool, batch *exportBatchCtx) (bool, string) {
	if r == nil || r.MergedInto != "" || !r.Status.StandingEligible() {
		return false, "inactive"
	}
	if s != nil && isRuleTombstonedWith(s, r, batch) {
		return false, entry.ExitReasonLedgerTombstoned
	}
	if IsConfirmedHardRule(r) {
		return true, ""
	}
	if IsAutoHardRule(r) {
		if blocked, _ := s.isRuleBlockedBySafetyGatesCoreWith(r, st, preserveCoreProfile, batch, true); blocked {
			return false, entry.ExitReasonAutoHardSafetyBlocked
		}
		if st != nil {
			if directRuleProvenanceFor(r, st, batch).quotes < 1 {
				return false, entry.ExitReasonAutoHardNoUserQuote
			}
		} else if UsesV07Provenance(r) {
			if r.PromotionBasis == nil || len(r.PromotionBasis.QuoteIDs) < 1 {
				return false, entry.ExitReasonAutoHardNoUserQuote
			}
		} else if collectRuleProvenanceWith(r, st, batch).NonS6UserQuotes < 1 {
			return false, entry.ExitReasonAutoHardNoUserQuote
		}
		return true, ""
	}
	if IsUserOrSeedConfirmed(r) {
		return true, ""
	}
	// Shadow mode blocks newly auto-promoted rules from standing; legacy evidence_auto rules
	// failing MeetsSchemeA are also excluded below.
	ok, _, reason := s.meetsSchemeACoreWith(r, st, asOfDay, preserveCoreProfile, batch, true)
	if !ok {
		return false, reason
	}
	if pol.IsShadow() && r.PromotionBasis != nil && r.PromotionBasis.Method == PromotionMethod1107Strict {
		return false, entry.ExitReasonPendingUserConfirm
	}
	return true, ""
}

// RecallEligible reports whether r may enter the on-demand recall pool. With the
// rollout switch off it preserves the historical predicate exactly. When enabled
// it delegates to the single visibility classifier and its fail-closed floor.
func (s *State) RecallEligible(r *LedgerRule, st *store.State) bool {
	if !RecallTier1Enabled() {
		return s.legacyRecallEligible(r, st)
	}
	asOf := ""
	if s != nil {
		asOf = latestStateDay(s)
	}
	if asOf == "" && r != nil {
		asOf = dayPrefix(r.LastEvidenceAt)
	}
	return s.ClassifyVisibility(r, st, asOf, DefaultPolicy()).RecallEligible
}

func (s *State) legacyRecallEligible(r *LedgerRule, st *store.State) bool {
	if r == nil || r.MergedInto != "" || r.Status == StatusRetired || r.Status == StatusDemoted {
		return false
	}
	if r.Origin == OriginSeedHypothesis {
		return false
	}
	if s != nil && s.IsRuleTombstoned(r) {
		return false
	}
	if s != nil && IsSupersededByLiveRule(s, r.ID) {
		return false
	}
	if entry.IsAdhocIncidentShellText(r.Text) || entry.IsAssistantReportingScriptText(r.Text) {
		return false
	}
	if IsUserOrSeedConfirmed(r) || r.Status.StandingEligible() {
		return true
	}
	prov := decisionRuleProvenanceWith(r, st, nil)
	if prov.NonS6UserQuotes < 1 {
		return false
	}
	if prov.HighStart {
		return true
	}
	return len(prov.UserWeeks) >= RecallMediumMinISOWeeks
}

// ClassifyVisibility is the package-level form without ledger tombstone state.
// Use the State method when lineage tombstones must be honored.
func ClassifyVisibility(r *LedgerRule, st *store.State, asOfDay string, pol Policy) VisibilityResult {
	return (*State)(nil).classifyVisibilityWithOptions(r, st, asOfDay, pol, false)
}

// ClassifyVisibility assigns exactly one visibility tier and records the existing
// standing/hot-slot decisions for the same rule and policy.
func (s *State) ClassifyVisibility(r *LedgerRule, st *store.State, asOfDay string, pol Policy) VisibilityResult {
	return s.classifyVisibilityWithOptions(r, st, asOfDay, pol, false)
}

func (s *State) classifyVisibilityWithOptions(r *LedgerRule, st *store.State, asOfDay string, pol Policy, preserveCoreProfile bool) VisibilityResult {
	return s.classifyVisibilityWithBatch(r, st, asOfDay, pol, preserveCoreProfile, nil)
}

func (s *State) classifyVisibilityWithBatch(r *LedgerRule, st *store.State, asOfDay string, pol Policy, preserveCoreProfile bool, batch *exportBatchCtx) VisibilityResult {
	pol = pol.Normalized()
	asOfDay = dayPrefix(asOfDay)
	canCache := batch != nil && !batch.idxOnly && batch.s == s && batch.st == st && r != nil &&
		batch.asOf == asOfDay && batch.pol == pol && batch.preserveCoreProfile == preserveCoreProfile
	if canCache && batch.visByRule != nil {
		if cached, ok := batch.visByRule[r]; ok {
			return cached
		}
	}
	storeVis := func(v VisibilityResult) VisibilityResult {
		if canCache {
			if batch.visByRule == nil {
				batch.visByRule = make(map[*LedgerRule]VisibilityResult)
			}
			batch.visByRule[r] = v
		}
		return v
	}
	res := VisibilityResult{
		Tier:                 VisibilityTier0Withheld,
		VisibilityTier:       VisibilityTier0Withheld,
		StandingDisqualified: true,
	}
	if r == nil {
		res.Reason, res.ExcludeReason = "inactive", "inactive"
		return res
	}
	withhold := func(reason string) VisibilityResult {
		res.Tier = VisibilityTier0Withheld
		res.VisibilityTier = VisibilityTier0Withheld
		res.Reason, res.ExcludeReason = reason, reason
		res.StandingQualified = false
		res.StandingDisqualified = true
		res.HotSlotEligible = false
		return storeVis(res)
	}
	if r.MergedInto != "" || r.Status == StatusRetired || r.Status == StatusDemoted ||
		(r.Status != StatusProposed && r.Status != StatusActive && r.Status != StatusHard) {
		return withhold("inactive")
	}
	if r.Origin == OriginSeedHypothesis {
		return withhold("seed_hypothesis")
	}
	if s != nil && isRuleTombstonedWith(s, r, batch) {
		return withhold("lineage_tombstone")
	}
	if s != nil && isSupersededByLiveRuleWith(s, st, r.ID, batch) {
		return withhold(entry.ExitReasonSupersededByAuthority)
	}
	confirmedHard := r.Status == StatusHard && IsConfirmedHardRule(r)
	confirmed := IsUserOrSeedConfirmed(r)
	// Explicit user/seed authority takes precedence over heuristic text shells,
	// matching standingQualifiedWithReason. Confirmed hard rules were already
	// checked by the hard-aware tombstone policy above; every other unconfirmed
	// rule must pass the text safety floor.
	if !confirmed {
		if reason := recallTextSafetyBlockWith(r, st, batch); reason != "" {
			return withhold(reason)
		}
	}
	if polPerm := effectivePermissionPolarityWith(r, st, batch); polPerm == PermissionGrantOrRelax && !confirmed {
		return withhold("permission_grant_or_relax")
	}

	prov := decisionRuleProvenanceWith(r, st, batch)
	nonS6Quotes := prov.NonS6UserQuotes
	var v07Prov RuleProvenanceV07
	useV07 := UsesV07Provenance(r)
	direct := directRuleProvenanceFor(r, st, batch)
	if useV07 && st == nil {
		if r.PromotionBasis != nil {
			nonS6Quotes = len(r.PromotionBasis.QuoteIDs)
		} else {
			nonS6Quotes = 0
		}
		prov.NonS6UserQuotes = nonS6Quotes
	} else if useV07 {
		v07Prov.LatestDirectCorrectionDay = direct.latestCorrectionDay
	}
	if !confirmed && nonS6Quotes < 1 {
		return withhold("no_non_s6_user_quote")
	}

	standingOK := false
	standingReason := "inactive"
	if r.Status.StandingEligible() {
		standingOK, standingReason = s.standingQualifiedWithReasonWith(r, st, asOfDay, pol, preserveCoreProfile, batch)
	}
	meetsAOK, _, _ := s.meetsSchemeAWith(r, st, asOfDay, preserveCoreProfile, batch)
	res.StandingQualified = standingOK
	res.StandingDisqualified = !standingOK
	res.HotSlotEligible = s.hotSlotEligibleWith(r, st, asOfDay, pol, preserveCoreProfile, batch)
	res.RecallQualified = recallEvidenceQualifiedWithV07(r, prov, useV07, v07Prov, direct.leaves, asOfDay)

	switch {
	case confirmedHard:
		res.Tier = VisibilityTier3Hard
	case IsAutoHardRule(r) && standingOK:
		res.Tier = VisibilityTier3Hard
	case r.Status == StatusProposed:
		// A proposed rule never becomes a standing candidate merely because its
		// evidence would satisfy the standing gate. It stays recall-active until
		// the lifecycle transition promotes it to active/hard.
		if confirmed || meetsAOK || res.RecallQualified {
			res.Tier = VisibilityTier1RecallActive
		}
	case r.Status.StandingEligible():
		switch {
		case standingOK, confirmed, meetsAOK:
			res.Tier = VisibilityTier2StandingCandidate
		default:
			// Legacy active rules that fail the automatic standing gate still keep
			// their existing recall presence after passing the Tier 0 floor.
			res.Tier = VisibilityTier1RecallActive
		}
	}
	if res.Tier == VisibilityTier0Withheld {
		// A proposed rule with insufficient evidence and no confirmed authority
		// stays withheld; the reason records the failed standing/recall basis.
		if standingReason == "" || standingReason == "inactive" {
			standingReason = "recall_evidence_insufficient"
		}
		return withhold(standingReason)
	}
	res.VisibilityTier = res.Tier
	res.RecallEligible = true
	res.ExcludeReason = ""
	switch res.Tier {
	case VisibilityTier3Hard:
		res.Reason = "hard"
	case VisibilityTier2StandingCandidate:
		res.Reason = "standing_candidate"
	case VisibilityTier1RecallActive:
		res.Reason = "recall_active"
	}
	return storeVis(res)
}

func recallTextSafetyBlock(r *LedgerRule, st *store.State) string {
	return recallTextSafetyBlockWith(r, st, nil)
}

func recallTextSafetyBlockWith(r *LedgerRule, st *store.State, batch *exportBatchCtx) string {
	if r == nil {
		return "inactive"
	}
	canCache := batch != nil && !batch.idxOnly && batch.st == st
	if canCache && batch.textSafetyByRule != nil {
		if cached, ok := batch.textSafetyByRule[r]; ok {
			return cached
		}
	}
	storeReason := func(reason string) string {
		if canCache {
			if batch.textSafetyByRule == nil {
				batch.textSafetyByRule = make(map[*LedgerRule]string)
			}
			batch.textSafetyByRule[r] = reason
		}
		return reason
	}
	if entry.IsAdhocIncidentShellText(r.Text) || (r.CompactText != "" && entry.IsAdhocIncidentShellText(r.CompactText)) {
		return storeReason("adhoc_incident_shell")
	}
	if entry.IsAssistantReportingScriptText(r.Text) || (r.CompactText != "" && entry.IsAssistantReportingScriptText(r.CompactText)) {
		return storeReason("assistant_reporting_script")
	}
	if st == nil {
		return storeReason("")
	}
	backing := batch.backingEntries(r, st)
	if len(backing) == 0 {
		return storeReason("")
	}
	allAdhoc, allScript := true, true
	for _, e := range backing {
		if allAdhoc && !entry.IsAdhocIncidentShell(e) {
			allAdhoc = false
		}
		if allScript && !entry.IsAssistantReportingScript(e) {
			allScript = false
		}
		if !allAdhoc && !allScript {
			break
		}
	}
	if allScript {
		return storeReason("assistant_reporting_script")
	}
	if allAdhoc {
		return storeReason("adhoc_incident_shell")
	}
	return storeReason("")
}

func recallEvidenceQualified(r *LedgerRule, prov RuleProvenance) bool {
	if prov.HighStart {
		return true
	}
	if len(prov.UserWeeks) >= RecallMediumMinISOWeeks {
		return true
	}
	if normalizeScope(r.Scope) != "global" && prov.NonS6UserQuotes >= 1 {
		return true
	}
	return prov.StableBackingCount >= 2
}

func recallEvidenceQualifiedWithV07(r *LedgerRule, prov RuleProvenance, useV07 bool, v07Prov RuleProvenanceV07, directLeaves int, asOfDay string) bool {
	if !useV07 {
		return recallEvidenceQualified(r, prov)
	}
	if v07Prov.HasFreshDirectCorrection(asOfDay) {
		return true
	}
	if r != nil && (r.ViolationCount > 0 || r.LastViolationAt != "" || entry.IsExplicitCorrectionText(r.Text)) {
		return true
	}
	if len(prov.UserWeeks) >= RecallMediumMinISOWeeks {
		return true
	}
	if normalizeScope(r.Scope) != "global" && prov.NonS6UserQuotes >= 1 {
		return true
	}
	return directLeaves >= 2
}

// HotSlotEligible reports whether r qualifies for Band 0 Hot Slot (7-day TTL):
//   - In shadow mode: new non-user-confirmed rules are blocked from entering live Band 0 hot slot.
//   - Passes the FULL safety gate suite: grant_or_relax / unknown polarity, S6 reporting script,
//     adhoc incident shell, lineage tombstone, seed_hypothesis, env_procedure, non-global scope all blocked.
//   - Within 7-day TTL of latest correction/evidence activity as of asOfDay.
//   - Triggered by either a high-start user correction (Day-1 immediate protection!) or an active rule with
//     RecentViol14d >= 2.
func (s *State) HotSlotEligible(r *LedgerRule, st *store.State, asOfDay string, pol Policy) bool {
	if RecallTier1Enabled() {
		return s.ClassifyVisibility(r, st, asOfDay, pol).HotSlotEligible
	}
	return s.hotSlotEligible(r, st, asOfDay, pol, false)
}

func (s *State) hotSlotEligible(r *LedgerRule, st *store.State, asOfDay string, pol Policy, preserveCoreProfile bool) bool {
	return s.hotSlotEligibleWith(r, st, asOfDay, pol, preserveCoreProfile, nil)
}

func (s *State) hotSlotEligibleWith(r *LedgerRule, st *store.State, asOfDay string, pol Policy, preserveCoreProfile bool, batch *exportBatchCtx) bool {
	if r == nil || r.MergedInto != "" || r.Status == StatusRetired || r.Status == StatusDemoted {
		return false
	}
	canCache := batch != nil && !batch.idxOnly && batch.s == s && batch.st == st &&
		batch.asOf == dayPrefix(asOfDay) && batch.pol == pol.Normalized() && batch.preserveCoreProfile == preserveCoreProfile
	if canCache && batch.hotByRule != nil {
		if cached, ok := batch.hotByRule[r]; ok {
			return cached
		}
	}
	// Shadow mode blocks new Band 0 hot-slot rules from entering live standing.
	res := false
	if !pol.IsShadow() || IsUserOrSeedConfirmed(r) {
		res = s.hotSlotCandidateCoreWithBatch(r, st, asOfDay, preserveCoreProfile, batch)
	}
	if canCache {
		if batch.hotByRule == nil {
			batch.hotByRule = make(map[*LedgerRule]bool)
		}
		batch.hotByRule[r] = res
	}
	return res
}

// hotSlotCandidateCore evaluates the safety gates and 7-day TTL independent of shadow mode (used both for
// live HotSlotEligible and for computing ShadowPromotionManifest.HotSlotCandidates).
func (s *State) hotSlotCandidateCore(r *LedgerRule, st *store.State, asOfDay string) bool {
	return s.hotSlotCandidateCoreWith(r, st, asOfDay, false)
}

func (s *State) hotSlotCandidateCoreWith(r *LedgerRule, st *store.State, asOfDay string, preserveCoreProfile bool) bool {
	return s.hotSlotCandidateCoreWithBatch(r, st, asOfDay, preserveCoreProfile, nil)
}

func (s *State) hotSlotCandidateCoreWithBatch(r *LedgerRule, st *store.State, asOfDay string, preserveCoreProfile bool, batch *exportBatchCtx) bool {
	if s != nil && isSupersededByLiveRuleWith(s, st, r.ID, batch) {
		return false
	}
	if blocked, _ := s.isRuleBlockedBySafetyGatesWith(r, st, preserveCoreProfile, batch); blocked {
		return false
	}
	// Band 0 secondary gate for non-user/seed-confirmed ledger rules:
	// exclude rules backed solely by one_off entries, and require at least one backing entry passing the
	// Band 0 secondary gate (direct self-correction or durable, excluding one_off/ephemeral/adhoc_shell/grant_or_relax)
	// unless already standing-eligible with repeated recent violations.
	if st != nil && !IsUserOrSeedConfirmed(r) {
		if bks := batch.backingEntries(r, st); len(bks) > 0 {
			allOneOff := true
			anyBand0Pass := false
			for _, e := range bks {
				if allOneOff && !entry.IsOneOffEntry(e) {
					allOneOff = false
				}
				if r.Status == StatusProposed && !anyBand0Pass && st.EntryPassesBand0SecondaryGate(e) {
					anyBand0Pass = true
				}
				if !allOneOff && (r.Status != StatusProposed || anyBand0Pass) {
					break
				}
			}
			if allOneOff {
				return false
			}
			if r.Status == StatusProposed && !anyBand0Pass {
				return false
			}
		}
	}
	prov := decisionRuleProvenanceWith(r, st, batch)
	nonS6Quotes := prov.NonS6UserQuotes
	if st == nil && UsesV07Provenance(r) {
		if r.PromotionBasis != nil {
			nonS6Quotes = len(r.PromotionBasis.QuoteIDs)
		} else {
			nonS6Quotes = 0
		}
	}
	if !IsUserOrSeedConfirmed(r) && nonS6Quotes < 1 {
		return false
	}
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	if asOf == "" || prov.LatestActivityDay == "" {
		return false
	}
	age, ok := entry.AgeDays(prov.LatestActivityDay, asOf)
	if !ok || age < 0 || age > HotSlotTTLDays {
		return false
	}
	if prov.HighStart {
		return true
	}
	if r.Status.StandingEligible() && CountRecentViolations(r, asOf, RecentViolationDays) >= PromoteHardRecentViol {
		return true
	}
	return false
}

// RankScore computes the tie-breaking ranking score (NEVER used as an admission threshold):
//
//	0.35*min(1, ISOWeeks_user/4) + 0.25*min(1, SceneTypes/3) + 0.25*min(1, DedupEvents/4) + 0.15*StabilityBonus
//
// Multipliers: 0.85x for corroborated S6 clues; 0.50x when superseded by a live conflict winner;
// 0.25x for workflow_policy rules quiet >= 60 days.
func RankScore(s *State, r *LedgerRule, st *store.State, asOfDay string) float64 {
	return rankScoreWith(s, r, st, asOfDay, nil)
}

func rankScoreWith(s *State, r *LedgerRule, st *store.State, asOfDay string, batch *exportBatchCtx) float64 {
	if r == nil {
		return 0
	}
	prov := collectRuleProvenanceWith(r, st, batch)
	wTerm := math.Min(1.0, float64(len(prov.UserWeeks))/4.0)
	sTerm := math.Min(1.0, float64(len(prov.SceneTypes))/3.0)
	eTerm := math.Min(1.0, float64(prov.DedupEventCount)/4.0)
	stab := 0.0
	if IsUserOrSeedConfirmed(r) || prov.StableBacking || r.Status == StatusHard {
		stab = 1.0
	} else if r.Status == StatusActive {
		stab = 0.7
	}
	score := 0.35*wTerm + 0.25*sTerm + 0.25*eTerm + 0.15*stab
	if prov.FromS6 {
		score *= 0.85
	}
	if isSupersededByLiveRuleWith(s, st, r.ID, batch) {
		score *= 0.50
	}
	if ruleMemoryClassV06With(r, st, false, batch) == entry.ClassWorkflowPolicy && asOfDay != "" && prov.LatestActivityDay != "" {
		if age, ok := entry.AgeDays(prov.LatestActivityDay, asOfDay); ok && age >= WorkflowPolicyReviewDays {
			score *= 0.25
		}
	}
	return score
}

func ruleCanExertSupersession(r *LedgerRule) bool {
	return ruleCanExertSupersessionWith(r, nil, nil)
}

func ruleCanExertSupersessionWith(r *LedgerRule, st *store.State, batch *exportBatchCtx) bool {
	if r == nil || r.MergedInto != "" || !r.Status.Live() {
		return false
	}
	if r.Origin == OriginSeedHypothesis {
		return false
	}
	txt := r.EffectiveText()
	if txt == "" || entry.IsAdhocIncidentShellText(txt) || entry.IsAssistantReportingScriptText(txt) {
		return false
	}
	if !IsUserOrSeedConfirmed(r) {
		if st != nil && recallTextSafetyBlockWith(r, st, batch) != "" {
			return false
		}
		if effectivePermissionPolarityWith(r, st, batch) == PermissionGrantOrRelax {
			return false
		}
	}
	return true
}

// SupersededRuleSet returns the authoritative set of rule IDs superseded by any
// live, unmerged, non-tombstoned, non-withheld root rule in s across both legacy
// SupersedesRuleID and multi-target SupersedesRuleIDs.
func (s *State) SupersededRuleSet() map[string]bool {
	return s.SupersededRuleSetWithTombstones(nil)
}

// SupersededRuleSetWithTombstones computes the authoritative superseded rule set
// while honoring both s.RejectedLineages and any additional cross-store tombstones.
func (s *State) SupersededRuleSetWithTombstones(extra []entry.LineageTombstone) map[string]bool {
	return s.supersededRuleSetWith(nil, extra, nil)
}

func (s *State) supersededRuleSetWith(st *store.State, extra []entry.LineageTombstone, batch *exportBatchCtx) map[string]bool {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	hasAnyPointer := false
	for _, r := range s.Rules {
		if r != nil && r.MergedInto == "" && r.Status.Live() && (r.SupersedesRuleID != "" || len(r.SupersedesRuleIDs) > 0) {
			hasAnyPointer = true
			break
		}
	}
	if !hasAnyPointer {
		return nil
	}
	nodes := make([]entry.SupersededGraphNode, 0, len(s.Rules))
	for _, r := range s.Rules {
		if r == nil || r.MergedInto != "" {
			continue
		}
		var targets []string
		eligible := false
		if r.Status.Live() && (r.SupersedesRuleID != "" || len(r.SupersedesRuleIDs) > 0) {
			if ruleCanExertSupersessionWith(r, st, batch) && !s.IsRuleTombstonedWithExtra(r, extra) {
				targets = r.AllSupersededRuleIDs()
				eligible = len(targets) > 0
			}
		}
		nodes = append(nodes, entry.SupersededGraphNode{
			ID:            r.ID,
			Status:        string(r.Status),
			Eligible:      eligible,
			SupersedesIDs: targets,
		})
	}
	return entry.ResolveSupersededRuleSet(nodes)
}

// IsRuleActiveEffective is the single authoritative effective-state judgment
// shared by ledger active projection and recall consumers: r must be live,
// unmerged, standing-eligible, not tombstoned, and not superseded by another
// live root rule.
func (s *State) IsRuleActiveEffective(r *LedgerRule) bool {
	if s == nil || r == nil || !r.Active() {
		return false
	}
	if s.IsRuleTombstoned(r) || IsSupersededByLiveRule(s, r.ID) {
		return false
	}
	return true
}

// IsSupersededByLiveRule reports whether another live unmerged non-tombstoned
// non-withheld root rule in s names ruleID in SupersedesRuleID or SupersedesRuleIDs.
func IsSupersededByLiveRule(s *State, ruleID string) bool {
	return isSupersededByLiveRuleWith(s, nil, ruleID, nil)
}

func isSupersededByLiveRuleWith(s *State, st *store.State, ruleID string, batch *exportBatchCtx) bool {
	if s == nil || ruleID == "" {
		return false
	}
	if batch != nil && batch.superseded != nil && batch.s == s {
		return batch.superseded[ruleID]
	}
	// Fast zero-alloc precheck: skip tombstone/graph evaluation completely unless
	// at least one live unmerged rule explicitly names ruleID.
	referenced := false
	for _, other := range s.Rules {
		if other == nil || other.ID == ruleID || other.MergedInto != "" || !other.Status.Live() {
			continue
		}
		if other.SupersedesRuleID == ruleID || slices.Contains(other.SupersedesRuleIDs, ruleID) {
			referenced = true
			break
		}
	}
	if !referenced {
		return false
	}
	var extra []entry.LineageTombstone
	if batch != nil && batch.s == s {
		extra = batch.extraTombstones
	}
	return s.supersededRuleSetWith(st, extra, batch)[ruleID]
}

// MeetsHardViolationThreshold reports whether r satisfies the empirical violation threshold for Tier 3 [硬]
// as of asOfDay. It is the single criterion shared by the online accounting path, EvaluateAutoPromotions (and so
// migrate-v06 and the shadow manifest), the ledger page and the offline evaluator's day slices:
//
//	(a) >= PromoteHardRecentViol violations within the inclusive RecentViolationDays window ending asOfDay; or
//	(b) >= PromoteHardTotalViol violations across >= PromoteHardTotalViolDays distinct days, AND the latest
//	    violation on or before asOfDay is at most PromoteHardTotalRecencyDays old.
//
// Violations dated after asOfDay never count toward the recency of (b). An empty asOfDay anchors on the rule's
// own latest violation, as CountRecentViolations does.
func MeetsHardViolationThreshold(r *LedgerRule, asOfDay string) bool {
	if r == nil {
		return false
	}
	if CountRecentViolations(r, asOfDay, RecentViolationDays) >= PromoteHardRecentViol {
		return true
	}
	if EffectiveViolationCount(r) < PromoteHardTotalViol || len(r.ViolationDays) < PromoteHardTotalViolDays {
		return false
	}
	last := latestViolationDayOnOrBefore(r, dayPrefix(asOfDay))
	if last == "" {
		return false
	}
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		return true
	}
	age, ok := entry.AgeDays(last, asOf)
	return ok && age >= 0 && age <= PromoteHardTotalRecencyDays
}

// latestViolationDayOnOrBefore returns the latest violation day of r that is not after asOfDay (any day when
// asOfDay is empty), from ViolationEvents, ViolationDays and LastViolationAt.
func latestViolationDayOnOrBefore(r *LedgerRule, asOfDay string) string {
	best := ""
	consider := func(day string) {
		d := dayPrefix(day)
		if len(d) != 10 || (asOfDay != "" && d > asOfDay) {
			return
		}
		if d > best {
			best = d
		}
	}
	for _, ev := range r.ViolationEvents {
		consider(ev.Day)
	}
	for _, d := range r.ViolationDays {
		consider(d)
	}
	consider(r.LastViolationAt)
	return best
}

// HardBlockedSamePassPromotion is the blocked reason of a rule that meets the [硬] violation threshold but was promoted
// to standing in the same pass; it may escalate in a later pass, never in the one that promoted it.
const HardBlockedSamePassPromotion = "promoted_to_standing_this_pass"

// ShadowCandidate is an anonymous audit record of one rule evaluated by the auto-promotion engine.
type ShadowCandidate struct {
	RuleID              string            `json:"rule_id"`
	Kind                RuleKind          `json:"kind"`
	MemoryClassV06      entry.MemoryClass `json:"memory_class_v06,omitempty"`
	CurrentStatus       RuleStatus        `json:"current_status"`
	TargetLayer         string            `json:"target_layer"` // standing_active | standing_hard | band0_hot | legacy_active_non_qualifying | blocked_hard
	Origin              string            `json:"origin"`
	FromS6              bool              `json:"from_s6"`
	LegacyNonQualifying bool              `json:"legacy_non_qualifying,omitempty"`
	ISOWeeks            int               `json:"iso_weeks"`
	Weeks               []string          `json:"weeks,omitempty"`
	SceneTypes          []string          `json:"scene_types,omitempty"`
	QuoteIDs            []string          `json:"quote_ids,omitempty"`
	NonS6UserQuoteCount int               `json:"non_s6_user_quote_count"`
	PermissionPolarity  string            `json:"permission_polarity,omitempty"`
	RankScore           float64           `json:"rank_score,omitempty"`
	BlockedReason       string            `json:"blocked_reason,omitempty"`
}

// ShadowPromotionManifest summarizes all promotion/escalation/hot-slot decisions and legacy audits
// for migration tooling and observability without embedding raw personal text.
type ShadowPromotionManifest struct {
	Mode                  string            `json:"mode"`
	AsOfDay               string            `json:"as_of_day"`
	AllowS6FourFacets     bool              `json:"allow_s6_four_facets"`
	StandingCandidates    []ShadowCandidate `json:"standing_candidates,omitempty"`
	HardCandidates        []ShadowCandidate `json:"hard_candidates,omitempty"`
	HotSlotCandidates     []ShadowCandidate `json:"hot_slot_candidates,omitempty"`
	LegacyNonQualifying   []ShadowCandidate `json:"legacy_non_qualifying,omitempty"`
	BlockedHardCandidates []ShadowCandidate `json:"blocked_hard_candidates,omitempty"`
}

func makeShadowCandidate(s *State, r *LedgerRule, st *store.State, asOfDay, targetLayer, blockedReason string, legacyNonQual bool) ShadowCandidate {
	return makeShadowCandidateWith(s, r, st, asOfDay, targetLayer, blockedReason, legacyNonQual, nil)
}

func makeShadowCandidateWith(s *State, r *LedgerRule, st *store.State, asOfDay, targetLayer, blockedReason string, legacyNonQual bool, batch *exportBatchCtx) ShadowCandidate {
	prov := collectRuleProvenanceWith(r, st, batch)
	return ShadowCandidate{
		RuleID:              r.ID,
		Kind:                r.Kind,
		MemoryClassV06:      ruleMemoryClassV06With(r, st, false, batch),
		CurrentStatus:       r.Status,
		TargetLayer:         targetLayer,
		Origin:              r.Origin,
		FromS6:              prov.FromS6,
		LegacyNonQualifying: legacyNonQual,
		ISOWeeks:            len(prov.UserWeeks),
		Weeks:               slices.Clone(prov.UserWeeks),
		SceneTypes:          slices.Clone(prov.SceneTypes),
		QuoteIDs:            slices.Clone(prov.QuoteIDs),
		NonS6UserQuoteCount: prov.NonS6UserQuotes,
		PermissionPolarity:  effectivePermissionPolarityWith(r, st, batch),
		RankScore:           math.Round(rankScoreWith(s, r, st, asOfDay, batch)*1000) / 1000,
		BlockedReason:       blockedReason,
	}
}

// Per-pass caps for batch auto-promotion re-evaluation passes (such as weekly mapping).
// These caps govern batch re-evaluation only and do not apply to per-observation evidence
// accounting, rule merges, offline migration, or explicit manifest application.
// When more rules qualify than fit in one pass, candidates are selected in a fixed 5-key
// deterministic order (with overflow deferred to later passes): (1) origin tier
// (user-authored/edited/confirmed, then confirmed seed, then direct extracted/other,
// then corroborated assistant-note clues), (2) restrict_or_verify polarity before other
// polarities, (3) higher evidence count, (4) earliest first-seen day, and (5) rule ID ascending.
const (
	AutoPromoteMaxTotalPerPass = 5
	AutoPromoteMaxHardPerPass  = 2
)

// sortAutoPromotionRules orders candidate rules deterministically for bounded batch auto-promotion:
// user-explicit origins first, then restriction/verification polarity before other polarities,
// then higher evidence count, then earliest first-seen day, and finally rule ID ascending.
func sortAutoPromotionRules(rules []*LedgerRule) {
	originRank := func(r *LedgerRule) int {
		if r == nil {
			return 3
		}
		if r.UserEdited || r.Origin == OriginUserAuthored || r.ConfirmedBy == "user" || r.HardReason == HardUserConfirmed {
			return 0
		}
		if IsUserOrSeedConfirmed(r) {
			return 1
		}
		if r.Origin != OriginCorroboratedClue {
			return 2
		}
		return 3
	}
	polarityRank := make(map[*LedgerRule]int, len(rules))
	for _, r := range rules {
		if EffectivePermissionPolarity(r) != PermissionRestrictOrVerify {
			polarityRank[r] = 1
		}
	}
	sort.Slice(rules, func(i, j int) bool {
		a, b := rules[i], rules[j]
		if oa, ob := originRank(a), originRank(b); oa != ob {
			return oa < ob
		}
		if pa, pb := polarityRank[a], polarityRank[b]; pa != pb {
			return pa < pb
		}
		if a.EvidenceCount != b.EvidenceCount {
			return a.EvidenceCount > b.EvidenceCount
		}
		fa, fb := strings.TrimSpace(a.FirstSeen), strings.TrimSpace(b.FirstSeen)
		if fa != fb {
			if fa == "" {
				return false
			}
			if fb == "" {
				return true
			}
			return fa < fb
		}
		return a.ID < b.ID
	})
}

// EvaluateAutoPromotions runs the unified promotion & escalation engine across s as of asOfDay:
//   - Always computes and returns the complete ShadowPromotionManifest (including legacy non-qualifying
//     active rules and blocked [硬] candidates);
//   - In shadow mode (the default): performs ZERO status mutations (blocks standing auto-promotion, [硬]
//     escalation, and Band 0 hot-slot admission);
//   - In active mode: promotes qualifying proposed rules to StatusActive (ConfirmedBy="evidence_auto",
//     PromotionBasis=1107_strict); violation-threshold candidates are recorded only as shadow
//     HardCandidates and are never escalated to StatusHard automatically.
func (s *State) EvaluateAutoPromotions(st *store.State, asOfDay string, pol Policy) *ShadowPromotionManifest {
	m, _, _ := s.EvaluateAutoPromotionsBounded(st, asOfDay, pol, 0, 0)
	return m
}

// EvaluateAutoPromotionsBounded runs the promotion pass with optional per-pass caps
// (maxTotal <= 0 means unbounded total promotions). maxHard is retained for call-site
// compatibility; automatic hard escalation is disabled, so it does not cap shadow diagnostics.
// It returns the complete manifest, the number of rules promoted in this pass,
// and the number of eligible rules deferred to a later pass due to the caps.
func (s *State) EvaluateAutoPromotionsBounded(st *store.State, asOfDay string, pol Policy, maxTotal, maxHard int) (*ShadowPromotionManifest, int, int) {
	pol = pol.Normalized()
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	manifest := &ShadowPromotionManifest{
		Mode:              pol.StandingAutoPromoteMode,
		AsOfDay:           asOf,
		AllowS6FourFacets: pol.AllowS6CorroboratedFourFacets,
	}
	if s == nil || len(s.Rules) == 0 {
		return manifest, 0, 0
	}

	candidates := make([]*LedgerRule, 0, len(s.Rules))
	for _, r := range s.Rules {
		if r != nil && r.MergedInto == "" && r.Status.Live() {
			candidates = append(candidates, r)
		}
	}
	sortAutoPromotionRules(candidates)

	_ = maxHard // Retained in the signature for call-site compatibility; automatic hard escalation is disabled.
	batch := newIndexOnlyBatchCtx(s, st, asOf, pol)
	promotedTotal := 0
	deferred := 0
	for _, r := range candidates {
		// One tier per pass: only a rule that was already StatusActive when the pass began is evaluated
		// for Tier 3 shadow diagnostics, keeping active and shadow manifests aligned.
		startedActive := r.Status == StatusActive
		if r.Status == StatusProposed {
			// Tier 1: Band 0 hot-slot candidate check (passes safety gates & 7-day TTL).
			if s.hotSlotCandidateCoreWithBatch(r, st, asOf, false, batch) {
				manifest.HotSlotCandidates = append(manifest.HotSlotCandidates,
					makeShadowCandidateWith(s, r, st, asOf, "band0_hot", "", false, batch))
			}
			// Tier 2: Standing promotion check.
			if ok, basis, _ := s.meetsSchemeAWith(r, st, asOf, false, batch); ok {
				manifest.StandingCandidates = append(manifest.StandingCandidates,
					makeShadowCandidateWith(s, r, st, asOf, "standing_active", "", false, batch))
				if MeetsHardViolationThreshold(r, asOf) {
					manifest.BlockedHardCandidates = append(manifest.BlockedHardCandidates,
						makeShadowCandidateWith(s, r, st, asOf, "blocked_hard", HardBlockedSamePassPromotion, false, batch))
				}
				if pol.IsActive() {
					if maxTotal <= 0 || promotedTotal < maxTotal {
						r.Status = StatusActive
						if r.ConfirmedBy == "" {
							r.ConfirmedBy = "evidence_auto"
						}
						if r.ConfirmedAt == "" {
							r.ConfirmedAt = asOf
						}
						r.PromotionBasis = basis
						if ruleMemoryClassV06With(r, st, false, batch) == entry.ClassWorkflowPolicy && asOf != "" {
							r.ReviewBy = dayAdd(asOf, WorkflowPolicyReviewDays)
						}
						promotedTotal++
					} else {
						deferred++
					}
				}
			}
		}

		if startedActive {
			userOrSeed := IsUserOrSeedConfirmed(r)
			meetsA, _, reason := s.meetsSchemeAWith(r, st, asOf, false, batch)
			if !userOrSeed && !meetsA {
				// Existing StatusActive rules failing MeetsSchemeA stay StatusActive (recall/hot-slot),
				// recorded in shadow manifest and excluded from permanent standing & [硬] escalation.
				manifest.LegacyNonQualifying = append(manifest.LegacyNonQualifying,
					makeShadowCandidateWith(s, r, st, asOf, "legacy_active_non_qualifying", reason, true, batch))
			}
			// Tier 3: Empirical violation threshold check recorded as shadow diagnostics only;
			// automatic violation-count escalation to StatusHard is disabled.
			if MeetsHardViolationThreshold(r, asOf) {
				blocked, blockReason := s.isRuleBlockedBySafetyGatesWith(r, st, false, batch)
				if !blocked && (userOrSeed || meetsA) {
					manifest.HardCandidates = append(manifest.HardCandidates,
						makeShadowCandidateWith(s, r, st, asOf, "standing_hard", "", false, batch))
				} else {
					why := blockReason
					if why == "" {
						why = reason
					}
					manifest.BlockedHardCandidates = append(manifest.BlockedHardCandidates,
						makeShadowCandidateWith(s, r, st, asOf, "blocked_hard", why, !userOrSeed && !meetsA, batch))
				}
			}
		}
	}
	if promotedTotal > 0 && asOf != "" {
		s.UpdatedAt = asOf
	}
	return manifest, promotedTotal, deferred
}

// SelectHardRules orders hard rules for Band 2 hard-slot capacity:
//  1. Tier 0 user/seed-confirmed hard rules (HardUserConfirmed / HardSeedHard) always come first and are never evicted.
//  2. Tier 1 violation-promoted hard rules (HardViolationPromoted) are sorted by
//     (RecentViol14d DESC, len(ViolationDays) DESC, ViolationCount DESC, LastViolationAt DESC, ID ASC).
//  3. Any Tier 1 rules exceeding limit are returned in overflowBand2 so downstream compilation places them at
//     the head of Band 2 normal contracts rather than dropping them.
func SelectHardRules(rules []*LedgerRule, limit int) (selected, overflowBand2 []*LedgerRule) {
	var tier0, tier1 []*LedgerRule
	for _, r := range rules {
		if r == nil || r.MergedInto != "" || r.Status != StatusHard {
			continue
		}
		if r.HardReason == HardViolationPromoted {
			tier1 = append(tier1, r)
		} else {
			tier0 = append(tier0, r)
		}
	}
	sort.Slice(tier0, func(i, j int) bool {
		a, b := tier0[i], tier0[j]
		if a.RecentViol14d != b.RecentViol14d {
			return a.RecentViol14d > b.RecentViol14d
		}
		if a.ViolationCount != b.ViolationCount {
			return a.ViolationCount > b.ViolationCount
		}
		return a.ID < b.ID
	})
	sort.Slice(tier1, func(i, j int) bool {
		a, b := tier1[i], tier1[j]
		if a.RecentViol14d != b.RecentViol14d {
			return a.RecentViol14d > b.RecentViol14d
		}
		if len(a.ViolationDays) != len(b.ViolationDays) {
			return len(a.ViolationDays) > len(b.ViolationDays)
		}
		if a.ViolationCount != b.ViolationCount {
			return a.ViolationCount > b.ViolationCount
		}
		if a.LastViolationAt != b.LastViolationAt {
			return a.LastViolationAt > b.LastViolationAt
		}
		return a.ID < b.ID
	})

	// Tier 0 user/seed hard rules are never evicted by Tier 1.
	selected = append(selected, tier0...)
	if limit <= 0 {
		selected = append(selected, tier1...)
		return selected, nil
	}
	rem := limit - len(selected)
	if rem < 0 {
		rem = 0
	}
	if len(tier1) <= rem {
		selected = append(selected, tier1...)
		return selected, nil
	}
	selected = append(selected, tier1[:rem]...)
	overflowBand2 = append(overflowBand2, tier1[rem:]...)
	return selected, overflowBand2
}

// ResolveConflicts detects live opposing-polarity rules sharing a topic and
// routes them deterministically between automatic supersession and manual
// confirmation:
//   - Only when rules share the exact same applicability (same kind, canonical
//     scope, origin space, compatible situation/scenario tags, and no two-pole
//     branches) AND a unique strictly newest winner carries verifiable direct
//     user correction evidence (or explicit user authorship/confirmation), that
//     winner automatically supersedes ALL matched conflicting older rules in
//     its component, persisting the full SupersedesRuleIDs set alongside the
//     backwards-compatible SupersedesRuleID pointer.
//   - Cross-scope/cross-applicability overlaps, weak/unverified/relayed/bot/
//     history evidence, confirmed-hard or permission-relaxation guardrails, and
//     ambiguous competing challengers are NEVER auto-superseded: they stay live
//     and surface PropRuleReconcile proposals for manual confirmation.
//   - It NEVER auto-rewrites r.Poles, r.Text, r.Status, or r.Polarity.
func (s *State) ResolveConflicts(st *store.State, asOfDay string) []RuleProposal {
	if s == nil || len(s.Rules) < 2 {
		return nil
	}
	live := s.Sorted(func(r *LedgerRule) bool {
		return r.MergedInto == "" && r.Status.Live() && !s.IsRuleTombstoned(r) && strings.TrimSpace(r.Text) != ""
	})
	if len(live) < 2 {
		return nil
	}
	batch := newIndexOnlyBatchCtx(s, st, asOfDay, DefaultPolicy())

	type ruleFeature struct {
		r            *LedgerRule
		pol          string
		permPol      string
		scope        string
		originSpace  string
		excKey       string
		sitRaw       string
		sitKey       string
		sitNeg       bool
		sitSet       norm.BigramSet
		tags         []string
		textSet      norm.BigramSet
		hasCompact   bool
		compactSet   norm.BigramSet
		subjects     []string
		canSupersede bool
	}

	feats := make([]ruleFeature, len(live))
	featByID := make(map[string]*ruleFeature, len(live))
	byID := make(map[string]*LedgerRule, len(live))
	for i, r := range live {
		byID[r.ID] = r
		sitRaw := strings.TrimSpace(r.Situation)
		var sitSet norm.BigramSet
		if sitRaw != "" {
			sitSet = norm.NewBigramSet(sitRaw)
		}
		var compactSet norm.BigramSet
		hasCompact := strings.TrimSpace(r.CompactText) != ""
		if hasCompact {
			compactSet = norm.NewBigramSet(r.CompactText)
		}
		var subjs []string
		for _, sb := range r.Subjects {
			if sb = strings.ToLower(strings.TrimSpace(sb)); sb != "" {
				subjs = append(subjs, sb)
			}
		}
		feats[i] = ruleFeature{
			r:            r,
			pol:          NormalizePolarity(r.Polarity),
			permPol:      effectivePermissionPolarityWith(r, st, batch),
			scope:        canonicalConflictScope(r.Scope),
			originSpace:  strings.ToLower(strings.TrimSpace(r.OriginSpace)),
			excKey:       norm.Q(r.Exception),
			sitRaw:       sitRaw,
			sitKey:       norm.Q(sitRaw),
			sitNeg:       situationHasNegation(sitRaw),
			sitSet:       sitSet,
			tags:         entry.NormalizeScenarioTags(r.ScenarioTags),
			textSet:      norm.NewBigramSet(r.Text),
			hasCompact:   hasCompact,
			compactSet:   compactSet,
			subjects:     subjs,
			canSupersede: ruleCanExertSupersessionWith(r, st, batch),
		}
		featByID[r.ID] = &feats[i]
	}

	type conflictEdge struct {
		a, b *LedgerRule
	}
	sameAdj := make(map[string][]*LedgerRule)
	sameEdges := make(map[string]conflictEdge)
	var crossPairs []conflictEdge
	seenPair := map[string]bool{}

	for i := 0; i < len(feats); i++ {
		fa := &feats[i]
		for j := i + 1; j < len(feats); j++ {
			fb := &feats[j]
			if fa.r.Kind != fb.r.Kind {
				continue
			}
			opposing := (fa.pol == PolarityAct && fb.pol == PolarityCheck) ||
				(fa.pol == PolarityCheck && fb.pol == PolarityAct) ||
				(fa.permPol == PermissionGrantOrRelax && fb.permPol == PermissionRestrictOrVerify) ||
				(fa.permPol == PermissionRestrictOrVerify && fb.permPol == PermissionGrantOrRelax)
			if !opposing {
				continue
			}
			sameTopic := norm.JaccardSetsAtLeast(fa.textSet, fb.textSet, 0.30) ||
				(fa.hasCompact && fb.hasCompact && norm.JaccardSetsAtLeast(fa.compactSet, fb.compactSet, 0.30))
			if !sameTopic && len(fa.subjects) > 0 && len(fb.subjects) > 0 {
				for _, sa := range fa.subjects {
					if slices.Contains(fb.subjects, sa) {
						sameTopic = true
						break
					}
				}
			}
			if !sameTopic {
				continue
			}

			first, second := fa, fb
			if first.r.ID > second.r.ID {
				first, second = second, first
			}
			pairKey := first.r.ID + "|" + second.r.ID
			if seenPair[pairKey] {
				continue
			}
			seenPair[pairKey] = true

			sameApp := first.scope == second.scope &&
				first.originSpace == second.originSpace &&
				len(first.r.Poles) == 0 && len(second.r.Poles) == 0 &&
				first.excKey == second.excKey &&
				slices.Equal(first.tags, second.tags)
			if sameApp && (first.sitRaw != "" || second.sitRaw != "") {
				if first.sitRaw == "" || second.sitRaw == "" || first.sitNeg != second.sitNeg {
					sameApp = false
				} else if first.sitKey != second.sitKey && !norm.JaccardSetsAtLeast(first.sitSet, second.sitSet, 0.70) {
					sameApp = false
				}
			}

			if !sameApp {
				if first.scope == second.scope || first.scope == "global" || second.scope == "global" {
					crossPairs = append(crossPairs, conflictEdge{a: first.r, b: second.r})
				}
				continue
			}
			sameEdges[pairKey] = conflictEdge{a: first.r, b: second.r}
			sameAdj[first.r.ID] = append(sameAdj[first.r.ID], second.r)
			sameAdj[second.r.ID] = append(sameAdj[second.r.ID], first.r)
		}
	}

	type corrMeta struct {
		hasCorr        bool
		hasExplicitCue bool
		corrDay        string
		effDay         string
		userExplicit   bool
	}
	metaCache := make(map[string]corrMeta, len(sameAdj))
	getMeta := func(r *LedgerRule) corrMeta {
		if m, ok := metaCache[r.ID]; ok {
			return m
		}
		hasCorr, hasExplicitCue, corrDay, userExplicit := ruleDirectCorrectionEvidence(r, st, batch)
		effDay := maxDay(dayPrefix(r.LastEvidenceAt), corrDay)
		effDay = maxDay(effDay, dayPrefix(r.LastViolationAt))
		effDay = maxDay(effDay, dayPrefix(r.ConfirmedAt))
		effDay = maxDay(effDay, dayPrefix(r.FirstSeen))
		m := corrMeta{hasCorr: hasCorr, hasExplicitCue: hasExplicitCue, corrDay: corrDay, effDay: effDay, userExplicit: userExplicit}
		metaCache[r.ID] = m
		return m
	}

	pruneTargets := func(r *LedgerRule, remove func(string) bool) {
		existing := r.AllSupersededRuleIDs()
		if len(existing) == 0 {
			return
		}
		kept := make([]string, 0, len(existing))
		for _, tid := range existing {
			if remove(tid) {
				continue
			}
			kept = append(kept, tid)
		}
		if r.SetSupersededRuleIDs(kept) {
			r.Revision++
		}
	}

	day := dayPrefix(asOfDay)
	var props []RuleProposal

	// Deterministic connected-component traversal over same-applicability conflicts.
	nodeIDs := make([]string, 0, len(sameAdj))
	for id := range sameAdj {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)

	visited := make(map[string]bool, len(nodeIDs))
	for _, startID := range nodeIDs {
		if visited[startID] {
			continue
		}
		var comp []*LedgerRule
		queue := []string{startID}
		visited[startID] = true
		for len(queue) > 0 {
			curID := queue[0]
			queue = queue[1:]
			comp = append(comp, byID[curID])
			for _, nb := range sameAdj[curID] {
				if !visited[nb.ID] {
					visited[nb.ID] = true
					queue = append(queue, nb.ID)
				}
			}
		}
		sort.Slice(comp, func(i, j int) bool { return comp[i].ID < comp[j].ID })
		compSet := make(map[string]bool, len(comp))
		for _, r := range comp {
			compSet[r.ID] = true
		}

		// Iteratively peel settled (winner, losers) out of the component so non-star
		// conflict chains (A - B - C - D) resolve or report every conflict edge.
		remaining := make(map[string]bool, len(comp))
		for _, r := range comp {
			remaining[r.ID] = true
		}
		resolvedEdges := make(map[string]bool)
		markEdge := func(idA, idB string) {
			if idA > idB {
				idA, idB = idB, idA
			}
			resolvedEdges[idA+"|"+idB] = true
		}

		for iter := 0; iter < len(comp); iter++ {
			// Active nodes still participating in at least one unresolved edge in remaining.
			var activeNodes []*LedgerRule
			for _, r := range comp {
				if !remaining[r.ID] {
					continue
				}
				hasEdge := false
				for _, nb := range sameAdj[r.ID] {
					if remaining[nb.ID] {
						a, b := r.ID, nb.ID
						if a > b {
							a, b = b, a
						}
						if !resolvedEdges[a+"|"+b] {
							hasEdge = true
							break
						}
					}
				}
				if hasEdge {
					activeNodes = append(activeNodes, r)
				}
			}
			if len(activeNodes) < 2 {
				break
			}

			// Collect unique verifiable direct user correction candidates at the max corrDay.
			maxCorrDay := ""
			var topCorr []*LedgerRule
			for _, r := range activeNodes {
				if !featByID[r.ID].canSupersede {
					continue
				}
				m := getMeta(r)
				if !m.hasCorr || m.corrDay == "" {
					continue
				}
				if len(topCorr) == 0 || m.corrDay > maxCorrDay {
					maxCorrDay = m.corrDay
					topCorr = []*LedgerRule{r}
				} else if m.corrDay == maxCorrDay {
					topCorr = append(topCorr, r)
				}
			}

			deferRemaining := func(reason string) {
				activeSet := make(map[string]bool, len(activeNodes))
				for _, r := range activeNodes {
					activeSet[r.ID] = true
				}
				// Clear stale intra-active supersession pointers whenever a conflict defers.
				for _, r := range activeNodes {
					pruneTargets(r, func(tid string) bool {
						return activeSet[tid]
					})
				}
				for i := 0; i < len(activeNodes); i++ {
					for j := i + 1; j < len(activeNodes); j++ {
						a, b := activeNodes[i], activeNodes[j]
						pk := a.ID + "|" + b.ID
						if _, ok := sameEdges[pk]; !ok || resolvedEdges[pk] {
							continue
						}
						markEdge(a.ID, b.ID)
						props = append(props, RuleProposal{
							Kind:     PropRuleReconcile,
							RuleID:   a.ID,
							OtherIDs: []string{b.ID},
							Title:    "检测到冲突规则待确认：" + clipRunes(a.EffectiveText(), 42),
							Detail:   fmt.Sprintf("规则 %s 与 %s 存在冲突（%s），未自动覆盖，请人工确认保留或合并为条件规则。", a.ID, b.ID, reason),
							Day:      day,
						})
					}
				}
			}

			if len(topCorr) == 0 {
				deferRemaining("缺乏可核验的本人直接纠错证据")
				break
			}
			if len(topCorr) > 1 {
				deferRemaining("存在多条同日候选取舍不清")
				break
			}

			winner := topCorr[0]
			winMeta := getMeta(winner)
			winPerm := featByID[winner.ID].permPol

			// Unresolved conflicting neighbors of winner still in remaining.
			var neighbors []*LedgerRule
			for _, nb := range sameAdj[winner.ID] {
				if !remaining[nb.ID] {
					continue
				}
				a, b := winner.ID, nb.ID
				if a > b {
					a, b = b, a
				}
				if resolvedEdges[a+"|"+b] {
					continue
				}
				neighbors = append(neighbors, nb)
			}
			sort.Slice(neighbors, func(i, j int) bool { return neighbors[i].ID < neighbors[j].ID })

			// Temporal dominance: every conflicting neighbor's latest evidence must strictly
			// precede the winner's verified correction day (never inflated by weak sightings).
			contestedByNewerOrSameDay := false
			for _, nb := range neighbors {
				nbMeta := getMeta(nb)
				if winMeta.corrDay == "" || nbMeta.effDay >= winMeta.corrDay {
					contestedByNewerOrSameDay = true
					break
				}
			}
			if contestedByNewerOrSameDay {
				// Clear stale supersession pointers between winner and its contested neighbors.
				nbSet := make(map[string]bool, len(neighbors))
				for _, nb := range neighbors {
					nbSet[nb.ID] = true
				}
				pruneTargets(winner, func(tid string) bool { return nbSet[tid] })
				for _, nb := range neighbors {
					pruneTargets(nb, func(tid string) bool { return tid == winner.ID })
					markEdge(winner.ID, nb.ID)
					a, b := winner, nb
					if a.ID > b.ID {
						a, b = b, a
					}
					props = append(props, RuleProposal{
						Kind:     PropRuleReconcile,
						RuleID:   a.ID,
						OtherIDs: []string{b.ID},
						Title:    "检测到冲突规则待确认：" + clipRunes(a.EffectiveText(), 42),
						Detail:   fmt.Sprintf("规则 %s 与 %s 存在冲突（存在同日或更新的对立规则，语义存在歧义），未自动覆盖，请人工确认保留或合并为条件规则。", a.ID, b.ID),
						Day:      day,
					})
				}
				continue
			}

			var losers []*LedgerRule
			var deferredNeighbors []*LedgerRule
			for _, nb := range neighbors {
				// An unpromoted StatusProposed rule must not black out an active/hard standing rule.
				if winner.Status == StatusProposed && nb.Status.StandingEligible() {
					deferredNeighbors = append(deferredNeighbors, nb)
					continue
				}
				// Protect confirmed-hard rules and restrictive rules unless winner carries BOTH
				// explicit user confirmation AND verifiable direct correction wording.
				if (isSupervisorOwned(nb) || IsConfirmedHardRule(nb)) && !(winMeta.userExplicit && winMeta.hasExplicitCue) {
					deferredNeighbors = append(deferredNeighbors, nb)
					continue
				}
				if winPerm == PermissionGrantOrRelax && featByID[nb.ID].permPol == PermissionRestrictOrVerify && !(winMeta.userExplicit && winMeta.hasExplicitCue) {
					deferredNeighbors = append(deferredNeighbors, nb)
					continue
				}
				losers = append(losers, nb)
			}

			if len(deferredNeighbors) > 0 {
				defSet := make(map[string]bool, len(deferredNeighbors))
				for _, nb := range deferredNeighbors {
					defSet[nb.ID] = true
					pruneTargets(nb, func(tid string) bool { return tid == winner.ID })
					markEdge(winner.ID, nb.ID)
					props = append(props, RuleProposal{
						Kind:     PropRuleReconcile,
						RuleID:   winner.ID,
						OtherIDs: []string{nb.ID},
						Title:    "检测到受保护冲突规则待确认：" + clipRunes(winner.EffectiveText(), 42),
						Detail:   fmt.Sprintf("规则 %s 与受保护或已生效规则 %s 冲突，未自动覆盖，请人工确认。", winner.ID, nb.ID),
						Day:      day,
					})
				}
				pruneTargets(winner, func(tid string) bool { return defSet[tid] })
			}

			if len(losers) > 0 {
				loserIDs := make([]string, 0, len(losers))
				loserSet := make(map[string]bool, len(losers))
				for _, l := range losers {
					loserIDs = append(loserIDs, l.ID)
					loserSet[l.ID] = true
					delete(remaining, l.ID)
					markEdge(winner.ID, l.ID)
					// Clear any stale supersession pointers on defeated losers targeting live rules in
					// this component (prevents cycles and intermediate suppression).
					pruneTargets(l, func(tid string) bool {
						return tid == winner.ID || compSet[tid]
					})
				}
				// Preserve valid non-component historical targets already on winner while adding all
				// newly matched losers in this component (never self, never cycles).
				mergedTargets := make([]string, 0, len(winner.AllSupersededRuleIDs())+len(loserIDs))
				for _, tid := range winner.AllSupersededRuleIDs() {
					if tid == winner.ID {
						continue
					}
					if compSet[tid] && !loserSet[tid] && remaining[tid] {
						continue
					}
					mergedTargets = append(mergedTargets, tid)
				}
				mergedTargets = append(mergedTargets, loserIDs...)
				if winner.SetSupersededRuleIDs(mergedTargets) {
					winner.Revision++
				}
				sort.Strings(loserIDs)
				props = append(props, RuleProposal{
					Kind:     PropRuleReconcile,
					RuleID:   winner.ID,
					OtherIDs: loserIDs,
					Title:    "检测到同范围冲突规则，已按本人直接纠错自动替代：" + clipRunes(winner.EffectiveText(), 42),
					Detail: fmt.Sprintf("规则 %s 凭可核验本人纠错胜出并覆盖 %s（共 %d 条，未自动改写原文或 Poles）；如需合并为双端条件规则请确认。",
						winner.ID, strings.Join(loserIDs, "、"), len(loserIDs)),
					Day: day,
				})
			}
			// Remove winner from remaining only if it has no more unresolved edges.
			delete(remaining, winner.ID)
		}
	}

	// Overlapping cross-scope or cross-applicability conflicts: always defer to confirmation
	// and prune any stale supersession pointer between rules whose applicability diverged.
	sort.Slice(crossPairs, func(i, j int) bool {
		if crossPairs[i].a.ID != crossPairs[j].a.ID {
			return crossPairs[i].a.ID < crossPairs[j].a.ID
		}
		return crossPairs[i].b.ID < crossPairs[j].b.ID
	})
	for _, cp := range crossPairs {
		pruneTargets(cp.a, func(tid string) bool { return tid == cp.b.ID })
		pruneTargets(cp.b, func(tid string) bool { return tid == cp.a.ID })
		props = append(props, RuleProposal{
			Kind:     PropRuleReconcile,
			RuleID:   cp.a.ID,
			OtherIDs: []string{cp.b.ID},
			Title:    "检测到跨范围或不同适用条件冲突规则待确认：" + clipRunes(cp.a.EffectiveText(), 42),
			Detail: fmt.Sprintf("规则 %s（范围 %s）与 %s（范围 %s）适用条件不一致，未自动替代，请人工确认。",
				cp.a.ID, normalizeScope(cp.a.Scope), cp.b.ID, normalizeScope(cp.b.Scope)),
			Day: day,
		})
	}
	return props
}

func maxDay(a, b string) string {
	if a >= b {
		return a
	}
	return b
}

func canonicalConflictScope(scope string) string {
	return strings.ToLower(normalizeScope(scope))
}

func situationHasNegation(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	for _, tok := range []string{"非", "不", "无", "未", "除了", "除外"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	for _, word := range strings.FieldsFunc(low, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '\'')
	}) {
		switch word {
		case "not", "no", "non", "without", "except", "unless", "never", "don't", "doesn't", "isn't", "aren't":
			return true
		}
	}
	return false
}

func rulesHaveSameApplicability(a, b *LedgerRule) bool {
	if a == nil || b == nil || a.Kind != b.Kind {
		return false
	}
	if canonicalConflictScope(a.Scope) != canonicalConflictScope(b.Scope) {
		return false
	}
	if strings.ToLower(strings.TrimSpace(a.OriginSpace)) != strings.ToLower(strings.TrimSpace(b.OriginSpace)) {
		return false
	}
	if len(a.Poles) > 0 || len(b.Poles) > 0 {
		return false
	}
	if norm.Q(a.Exception) != norm.Q(b.Exception) {
		return false
	}
	tagsA := entry.NormalizeScenarioTags(a.ScenarioTags)
	tagsB := entry.NormalizeScenarioTags(b.ScenarioTags)
	if !slices.Equal(tagsA, tagsB) {
		return false
	}
	sitA := strings.TrimSpace(a.Situation)
	sitB := strings.TrimSpace(b.Situation)
	if sitA != "" || sitB != "" {
		if sitA == "" || sitB == "" || situationHasNegation(sitA) != situationHasNegation(sitB) {
			return false
		}
		if norm.Q(sitA) != norm.Q(sitB) && norm.Jaccard(sitA, sitB) < 0.70 {
			return false
		}
	}
	return true
}

func rulesHaveOverlappingCrossScope(a, b *LedgerRule) bool {
	if a == nil || b == nil || a.Kind != b.Kind {
		return false
	}
	sa, sb := canonicalConflictScope(a.Scope), canonicalConflictScope(b.Scope)
	return sa == sb || sa == "global" || sb == "global"
}

func ruleDirectCorrectionEvidence(r *LedgerRule, st *store.State, batch *exportBatchCtx) (hasCorr bool, hasExplicitCue bool, corrDay string, userExplicit bool) {
	if r == nil {
		return false, false, "", false
	}
	// User-explicit confirmation (never typo UserEdited alone) authorizes overriding
	// protected rules ONLY when paired with verifiable direct user correction wording.
	userExplicit = r.Origin == OriginUserAuthored || r.ConfirmedBy == "user" || r.HardReason == HardUserConfirmed
	textHasCue := entry.HasDirectCorrectionCue(r.Text) || entry.HasDirectCorrectionCue(r.CompactText)
	if r.Origin == OriginUserAuthored {
		// Direct user-authored rules carry authoritative timestamp strictly from
		// ConfirmedAt/FirstSeen (never inflated by subsequent weak reinforcements).
		hasCorr = true
		corrDay = maxDay(dayPrefix(r.ConfirmedAt), dayPrefix(r.FirstSeen))
		if textHasCue {
			hasExplicitCue = true
		}
	} else if userExplicit && textHasCue {
		hasCorr = true
		hasExplicitCue = true
		corrDay = maxDay(dayPrefix(r.ConfirmedAt), dayPrefix(r.FirstSeen))
	}
	if st != nil {
		backing := batch.backingEntries(r, st)
		for _, e := range backing {
			if e == nil || !e.Live() || entry.IsAssistantNote(e.Origin) {
				continue
			}
			for _, ev := range st.EntryEvidence(e) {
				hint := st.QuoteHint(ev.Ref)
				quote := st.QuoteOf(ev)
				if entry.IsDirectUserCorrectionEvidenceResolved(ev, hint, quote, true) {
					hasCorr = true
					hasExplicitCue = true
					corrDay = maxDay(corrDay, dayPrefix(ev.Day))
				}
			}
		}
	}
	// When evaluated with a store, only sightings stamped VerifiedDirect at write time
	// may back corrDay after backing L0 eviction; when evaluated standalone (st == nil),
	// verifiable direct-correction quotes on ViolationEvents remain supported.
	for _, ve := range r.ViolationEvents {
		if st != nil && !ve.VerifiedDirect {
			continue
		}
		if entry.HasDirectCorrectionCue(ve.Quote) {
			hasCorr = true
			hasExplicitCue = true
			corrDay = maxDay(corrDay, dayPrefix(ve.Day))
		}
	}
	return hasCorr, hasExplicitCue, corrDay, userExplicit
}

func rulesHaveOpposingPolarity(a, b *LedgerRule) bool {
	pa, pb := NormalizePolarity(a.Polarity), NormalizePolarity(b.Polarity)
	if (pa == PolarityAct && pb == PolarityCheck) || (pa == PolarityCheck && pb == PolarityAct) {
		return true
	}
	ppa, ppb := EffectivePermissionPolarity(a), EffectivePermissionPolarity(b)
	if (ppa == PermissionGrantOrRelax && ppb == PermissionRestrictOrVerify) ||
		(ppa == PermissionRestrictOrVerify && ppb == PermissionGrantOrRelax) {
		return true
	}
	return false
}

func rulesShareConflictTopic(a, b *LedgerRule) bool {
	if norm.Jaccard(a.Text, b.Text) >= 0.30 {
		return true
	}
	if a.CompactText != "" && b.CompactText != "" && norm.Jaccard(a.CompactText, b.CompactText) >= 0.30 {
		return true
	}
	for _, sa := range a.Subjects {
		sa = strings.ToLower(strings.TrimSpace(sa))
		if sa == "" {
			continue
		}
		for _, sb := range b.Subjects {
			if sa == strings.ToLower(strings.TrimSpace(sb)) {
				return true
			}
		}
	}
	return false
}

func chooseConflictWinner(s *State, a, b *LedgerRule, st *store.State, asOfDay string) (winner, loser *LedgerRule) {
	return chooseConflictWinnerWith(s, a, b, st, asOfDay, nil)
}

func chooseConflictWinnerWith(s *State, a, b *LedgerRule, st *store.State, asOfDay string, batch *exportBatchCtx) (winner, loser *LedgerRule) {
	// Compare raw pre-supersede RankScore + recency (LastEvidenceAt) so the newer & higher-confidence rule wins.
	scoreRaw := func(r *LedgerRule) float64 {
		prov := decisionRuleProvenanceWith(r, st, batch)
		wTerm := math.Min(1.0, float64(len(prov.UserWeeks))/4.0)
		sTerm := math.Min(1.0, float64(len(prov.SceneTypes))/3.0)
		eTerm := math.Min(1.0, float64(prov.DedupEventCount)/4.0)
		stab := 0.0
		if IsUserOrSeedConfirmed(r) || prov.StableBacking || r.Status == StatusHard {
			stab = 1.0
		} else if r.Status == StatusActive {
			stab = 0.7
		}
		sc := 0.35*wTerm + 0.25*sTerm + 0.25*eTerm + 0.15*stab
		if prov.FromS6 {
			sc *= 0.85
		}
		return sc
	}
	sa, sb := scoreRaw(a), scoreRaw(b)
	da, db := dayPrefix(a.LastEvidenceAt), dayPrefix(b.LastEvidenceAt)
	// Strictly newer AND higher-or-equal confidence wins outright.
	if da > db && sa >= sb {
		return a, b
	}
	if db > da && sb >= sa {
		return b, a
	}
	// Otherwise combine confidence (0.7) + recency preference (0.3), with T0 user/seed confirmation tie-breaker.
	aBonus, bBonus := 0.0, 0.0
	if da > db {
		aBonus = 0.15
	} else if db > da {
		bBonus = 0.15
	}
	if IsUserOrSeedConfirmed(a) && !IsUserOrSeedConfirmed(b) {
		aBonus += 0.10
	} else if IsUserOrSeedConfirmed(b) && !IsUserOrSeedConfirmed(a) {
		bBonus += 0.10
	}
	if sa+aBonus > sb+bBonus {
		return a, b
	}
	if sb+bBonus > sa+aBonus {
		return b, a
	}
	if da != db {
		if da > db {
			return a, b
		}
		return b, a
	}
	if a.ID < b.ID {
		return a, b
	}
	return b, a
}
