package ledger

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Single-source governance for v0.7 standing promotion:
//
//   - A rule never rests on an abstract umbrella entry. It may rest on up to MaxBoundClasses depth-1 classes, each of
//     which passes the class/rule similarity threshold on its own (BindClasses); a class serves at most
//     MaxRulesPerClass rules, and everything at the edge goes to a review list instead of being decided silently.
//   - Days, ISO weeks, scene types and the quote count of such a rule all come from ONE set of leaf evidence: lines
//     passing entry.IsOwnerQuote(..., ProfileDefault) (no S6 notes, seeds, reported speech, automated dispatch or
//     scheduled sessions), deduplicated by (day, ref) (CollectRuleProvenanceV07). Pre-aggregated ActiveDays of umbrella
//     entries are never inherited.
//   - Everything here is deterministic: 0 model calls.
const (
	// MaxBoundClasses caps the depth-1 classes one rule may rest on.
	MaxBoundClasses = 4
	// MaxRulesPerClass caps how many rules may bind the same class: a broader class goes to manual review so it is
	// not used as an umbrella under another name.
	MaxRulesPerClass = 2
	// DefaultClassJaccard and DefaultClassOverlap are the generic class/rule similarity thresholds (bigram Jaccard or
	// overlap coefficient). A deployment calibrates them offline on its own rules (migrate-v07 -calibrate) and passes
	// the result as flags; these defaults stay generic.
	DefaultClassJaccard = 0.25
	DefaultClassOverlap = 0.45
	// ClassBoundaryMargin is how close to a threshold a score must be to count as a borderline case for review.
	ClassBoundaryMargin = 0.05

	// ViolationRouteMinDays and ViolationRouteWindowDays define the violation route to [硬] for a migrated contract:
	// at least 3 distinct correction days, deduplicated by (day, normalized quote), within the last 60 days.
	ViolationRouteMinDays    = 3
	ViolationRouteWindowDays = 60

	// DirectCorrectionRecallWindowDays bounds how long a single non-history
	// correction leaf may keep an unpromoted proposed rule recall-qualified.
	DirectCorrectionRecallWindowDays = 90
)

// ClassThresholds are the class/rule similarity thresholds: a class passes when either score reaches its threshold.
type ClassThresholds struct {
	Jaccard float64 `json:"jaccard"`
	Overlap float64 `json:"overlap"`
}

// DefaultClassThresholds returns the generic thresholds.
func DefaultClassThresholds() ClassThresholds {
	return ClassThresholds{Jaccard: DefaultClassJaccard, Overlap: DefaultClassOverlap}
}

// Normalized fills unset (non-positive) thresholds with the defaults.
func (t ClassThresholds) Normalized() ClassThresholds {
	if t.Jaccard <= 0 {
		t.Jaccard = DefaultClassJaccard
	}
	if t.Overlap <= 0 {
		t.Overlap = DefaultClassOverlap
	}
	return t
}

// Pass reports whether a class with scores (j, o) passes.
func (t ClassThresholds) Pass(j, o float64) bool {
	t = t.Normalized()
	return j >= t.Jaccard || o >= t.Overlap
}

// Boundary reports whether (j, o) lies within ClassBoundaryMargin of either threshold.
func (t ClassThresholds) Boundary(j, o float64) bool {
	t = t.Normalized()
	return math.Abs(j-t.Jaccard) < ClassBoundaryMargin || math.Abs(o-t.Overlap) < ClassBoundaryMargin
}

// UsesV07Provenance reports whether r is judged on same-source leaf evidence: rules the overview handed over and
// rules re-bound from an abstract entry to classes. Every other rule keeps its 0.6 provenance unchanged.
func UsesV07Provenance(r *LedgerRule) bool {
	return r != nil && (r.Origin == OriginOverviewSynth || len(r.BoundClasses) > 0)
}

// RuleRootIDs returns the sorted base entry IDs r rests on: its bound classes, evidence and violations.
func RuleRootIDs(r *LedgerRule) []string {
	if r == nil {
		return nil
	}
	out := normalizeBaseIDSlice(r.BoundClasses)
	return addSortedUnique(out, r.BaseEvidenceIDs()...)
}

// LeafEvent is one deduplicated (day, ref) direct user line among a rule's leaf evidence.
type LeafEvent struct {
	Day       string `json:"day"`
	Ref       string `json:"ref"`
	LeafID    string `json:"leaf_id"`
	SceneType string `json:"scene_type,omitempty"`
}

// RuleProvenanceV07 is the same-source provenance of a rule: every count below comes from Events.
type RuleProvenanceV07 struct {
	Days                      []string    `json:"days,omitempty"`
	UserWeeks                 []string    `json:"user_weeks,omitempty"`
	SceneTypes                []string    `json:"scene_types,omitempty"`
	QuoteIDs                  []string    `json:"quote_ids,omitempty"` // capped at MaxPromotionQuoteIDs
	Quotes                    int         `json:"quotes"`              // = len(Events): one per (day, ref) user line
	Events                    []LeafEvent `json:"events,omitempty"`
	Leaves                    []string    `json:"leaves,omitempty"`        // leaf entries that contributed at least one event
	AbstractRefs              []string    `json:"abstract_refs,omitempty"` // abstract roots met and NOT inherited
	LatestActivityDay         string      `json:"latest_activity_day,omitempty"`
	HasDirectCorrection       bool        `json:"-"`
	LatestDirectCorrectionDay string      `json:"-"`
}

// HasFreshDirectCorrection reports whether p carries a non-history direct
// correction leaf whose latest qualifying owner-quote day is within
// DirectCorrectionRecallWindowDays of asOfDay (or any non-history day when
// asOfDay is empty).
func (p RuleProvenanceV07) HasFreshDirectCorrection(asOfDay string) bool {
	if p.LatestDirectCorrectionDay == "" {
		return false
	}
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		return p.HasDirectCorrection
	}
	age, ok := entry.AgeDays(p.LatestDirectCorrectionDay, asOf)
	return ok && age >= 0 && age <= DirectCorrectionRecallWindowDays
}

// classLeafQuote is one non-S6 direct user-quote event drawn from a live non-abstract
// member of a Class entry (either hot in st.Entries or projected in MemberSummary.Ledger.Leaves).
type classLeafQuote struct {
	Day       string
	Ref       string
	LeafID    string
	SceneType string
	Domain    string
	Workspace string
	QuoteRef  string
	QuoteHash string
	IsCorr    bool
}

// isLiveClassLeafMember reports whether e is a live non-abstract entry eligible to contribute leaf quotes.
func isLiveClassLeafMember(e *entry.Entry) bool {
	return e != nil && e.Live() && e.Grain != entry.Abstract
}

// quoteDedupKey returns the canonical quote deduplication key matching MemberSummary.Ledger.Leaves
// ("day|ref|qh", falling back to "day|ref" when the quote hash is absent, or "" when all parts are empty).
func quoteDedupKey(day, ref, quoteHash string) string {
	d := dayPrefix(day)
	r := strings.TrimSpace(ref)
	qh := strings.TrimSpace(quoteHash)
	if d == "" && r == "" && qh == "" {
		return ""
	}
	if qh != "" {
		return d + "|" + r + "|" + qh
	}
	return d + "|" + r
}

// visitHotClassMemberLeaves invokes fn for each genuine non-S6 user-quote event on live non-abstract
// hot members of cls in deterministic member ID order. Returning false from fn stops iteration early.
func visitHotClassMemberLeaves(st *store.State, cls *entry.Entry, fn func(classLeafQuote) bool) bool {
	if st == nil || cls == nil || cls.Grain != entry.Class || len(cls.Members) == 0 {
		return true
	}
	seenID := map[string]bool{}
	mids := make([]string, 0, len(cls.Members))
	for _, mid := range cls.Members {
		if mid == "" || seenID[mid] || st.Entries[mid] == nil {
			continue
		}
		seenID[mid] = true
		mids = append(mids, mid)
	}
	sort.Strings(mids)
	for _, mid := range mids {
		m := st.Entries[mid]
		if !isLiveClassLeafMember(m) {
			continue
		}
		isCorr := (m.Facet == entry.Interaction || m.Facet == entry.Tools) &&
			(strings.EqualFold(m.Type, "correction") || entry.FastHotDay(m) != "")
		for _, ev := range st.EntryEvidence(m) {
			if !entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
				continue
			}
			d := dayPrefix(ev.Day)
			if len(d) != 10 {
				continue
			}
			q := classLeafQuote{
				Day:       d,
				Ref:       strings.TrimSpace(ev.Ref),
				LeafID:    m.ID,
				SceneType: entry.SceneTypeOfEvidenceWithHint(ev, st.QuoteHint(ev.Ref)),
				Domain:    m.Domain,
				Workspace: strings.TrimSpace(ev.Workspace),
				QuoteRef:  ev.QuoteRef,
				QuoteHash: entry.QuoteNormHash(norm.Q(st.QuoteOf(ev))),
				IsCorr:    isCorr,
			}
			if !fn(q) {
				return false
			}
		}
	}
	return true
}

// visitColdClassMemberLeaves invokes fn for each cold projected leaf in cls.MemberSummary.Ledger.Leaves
// whose LeafID is not present in st.Entries (skipping members already scanned or invalidated in memory).
// Returning false from fn stops iteration early.
func visitColdClassMemberLeaves(st *store.State, cls *entry.Entry, fn func(classLeafQuote) bool) bool {
	if st == nil || cls == nil || cls.Grain != entry.Class {
		return true
	}
	ms := st.MemberSummaryOf(cls)
	if ms == nil || ms.Ledger == nil {
		return true
	}
	for _, ml := range ms.Ledger.Leaves {
		if st.Entries[ml.LeafID] != nil {
			continue // hot leaf already scanned or invalidated in memory
		}
		d := dayPrefix(ml.Day)
		if len(d) != 10 {
			continue
		}
		q := classLeafQuote{
			Day:       d,
			Ref:       strings.TrimSpace(ml.Ref),
			LeafID:    ml.LeafID,
			SceneType: ml.SceneType,
			Domain:    ml.Domain,
			Workspace: strings.TrimSpace(ml.Workspace),
			QuoteRef:  ml.QuoteRef,
			QuoteHash: ml.QuoteHash,
			IsCorr:    ml.IsCorr,
		}
		if !fn(q) {
			return false
		}
	}
	return true
}

// visitClassMemberLeaves visits genuine non-S6 user-quote events across live non-abstract hot members
// of a live Class entry cls followed by cold projected leaves in cls.MemberSummary.Ledger.Leaves (skipping hot IDs).
// Inactive class roots (retired, merged, expired, deleted, or marked wrong) contribute nothing.
// It never reads cold-tier segment files (hot member evidence may resolve externalized quotes via st.QuoteOf)
// and returns early when fn returns false.
func visitClassMemberLeaves(st *store.State, cls *entry.Entry, fn func(classLeafQuote) bool) bool {
	if st == nil || cls == nil || cls.Grain != entry.Class || !cls.Live() {
		return true
	}
	if !visitHotClassMemberLeaves(st, cls, fn) {
		return false
	}
	return visitColdClassMemberLeaves(st, cls, fn)
}

// LeafEntriesV07 expands roots into leaf entries: an action is its own leaf; a class contributes itself (its own
// evidence, if any) and its member actions; an abstract entry contributes nothing and is reported in abstractRefs.
// Entries that are not live (withdrawn, merged, retired) never count.
func LeafEntriesV07(st *store.State, roots []string) (leaves []*entry.Entry, abstractRefs []string) {
	if st == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	add := func(e *entry.Entry) {
		if !isLiveClassLeafMember(e) || seen[e.ID] {
			return
		}
		seen[e.ID] = true
		leaves = append(leaves, e)
	}
	for _, id := range roots {
		b := BaseEntryID(id)
		e := st.Entries[b]
		if e == nil {
			continue
		}
		switch e.Grain {
		case entry.Abstract:
			abstractRefs = addSortedUnique(abstractRefs, b)
		case entry.Class:
			add(e)
			for _, mid := range e.Members {
				add(st.Entries[mid])
			}
		default:
			add(e)
		}
	}
	sort.Slice(leaves, func(i, j int) bool { return leaves[i].ID < leaves[j].ID })
	return leaves, abstractRefs
}

// CollectRuleProvenanceV07 computes r's same-source provenance (see the package notes above). It never mutates r.
func CollectRuleProvenanceV07(r *LedgerRule, st *store.State) RuleProvenanceV07 {
	return CollectRuleProvenanceV07AsOf(r, st, "")
}

// CollectRuleProvenanceV07AsOf computes r's same-source provenance evaluated as
// of asOfDay so HasDirectCorrection enforces DirectCorrectionRecallWindowDays.
func CollectRuleProvenanceV07AsOf(r *LedgerRule, st *store.State, asOfDay string) RuleProvenanceV07 {
	if r == nil {
		return RuleProvenanceV07{}
	}
	return CollectLeafProvenanceV07AsOf(st, RuleRootIDs(r), asOfDay)
}

func collectRuleProvenanceV07With(r *LedgerRule, st *store.State, batch *exportBatchCtx) RuleProvenanceV07 {
	if r == nil {
		return RuleProvenanceV07{}
	}
	canCache := batch != nil && !batch.idxOnly && batch.st == st
	if canCache && batch.provV07ByRule != nil {
		if cached, ok := batch.provV07ByRule[r]; ok {
			return cached
		}
	}
	p := CollectRuleProvenanceV07(r, st)
	if canCache {
		if batch.provV07ByRule == nil {
			batch.provV07ByRule = make(map[*LedgerRule]RuleProvenanceV07)
		}
		batch.provV07ByRule[r] = p
	}
	return p
}

// CollectLeafProvenanceV07 computes the same-source provenance of the leaves under roots.
func CollectLeafProvenanceV07(st *store.State, roots []string) RuleProvenanceV07 {
	return CollectLeafProvenanceV07AsOf(st, roots, "")
}

// CollectLeafProvenanceV07AsOf computes the same-source provenance of the leaves
// under roots, gating HasDirectCorrection to non-history correction leaves within
// DirectCorrectionRecallWindowDays of asOfDay when asOfDay is non-empty.
func CollectLeafProvenanceV07AsOf(st *store.State, roots []string, asOfDay string) RuleProvenanceV07 {
	var p RuleProvenanceV07
	leaves, abs := LeafEntriesV07(st, roots)
	p.AbstractRefs = abs
	seen := map[string]bool{}
	domains := map[string]bool{}
	workspaces := map[string]bool{}
	for _, leaf := range leaves {
		contributed := false
		latestNonHistoryCorrDay := ""
		isCorrLeaf := strings.EqualFold(strings.TrimSpace(leaf.Type), "correction")
		for _, ev := range st.EntryEvidence(leaf) {
			if !entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
				continue
			}
			d := dayPrefix(ev.Day)
			if len(d) != 10 {
				continue
			}
			if isCorrLeaf && !strings.EqualFold(strings.TrimSpace(ev.Era), entry.EraHistory) && d > latestNonHistoryCorrDay {
				latestNonHistoryCorrDay = d
			}
			ref := strings.TrimSpace(ev.Ref)
			key := d + "|" + ref
			if seen[key] {
				continue
			}
			seen[key] = true
			contributed = true
			sc := entry.SceneTypeOfEvidenceWithHint(ev, st.QuoteHint(ev.Ref))
			p.Events = append(p.Events, LeafEvent{Day: d, Ref: ref, LeafID: leaf.ID, SceneType: sc})
			p.Days = addSortedUnique(p.Days, d)
			if w := entry.ISOWeekOfDay(d); w != "" {
				p.UserWeeks = addSortedUnique(p.UserWeeks, w)
			}
			if sc != "" {
				p.SceneTypes = addSortedUnique(p.SceneTypes, sc)
			}
			qid := leaf.ID
			if ev.QuoteRef != "" {
				qid = ev.QuoteRef
			}
			if len(p.QuoteIDs) < MaxPromotionQuoteIDs {
				p.QuoteIDs = addUnique(p.QuoteIDs, qid)
			}
			if ws := strings.TrimSpace(ev.Workspace); ws != "" {
				workspaces[ws] = true
			}
		}
		if contributed {
			p.Leaves = append(p.Leaves, leaf.ID)
			if leaf.Domain != "" {
				domains[leaf.Domain] = true
			}
		}
		if latestNonHistoryCorrDay != "" && latestNonHistoryCorrDay > p.LatestDirectCorrectionDay {
			p.LatestDirectCorrectionDay = latestNonHistoryCorrDay
		}
	}
	if p.LatestDirectCorrectionDay != "" {
		if asOf := dayPrefix(asOfDay); asOf != "" {
			age, ok := entry.AgeDays(p.LatestDirectCorrectionDay, asOf)
			p.HasDirectCorrection = ok && age >= 0 && age <= DirectCorrectionRecallWindowDays
		} else {
			p.HasDirectCorrection = true
		}
	}
	// Supplement with cold direct leaf events projected on hot Class roots (MemberSummary).
	if st != nil {
		seenRoot := map[string]bool{}
		for _, id := range roots {
			b := BaseEntryID(id)
			if b == "" || seenRoot[b] {
				continue
			}
			seenRoot[b] = true
			root := st.Entries[b]
			visitColdClassMemberLeaves(st, root, func(q classLeafQuote) bool {
				key := q.Day + "|" + q.Ref
				if seen[key] {
					return true
				}
				seen[key] = true
				p.Events = append(p.Events, LeafEvent{Day: q.Day, Ref: q.Ref, LeafID: q.LeafID, SceneType: q.SceneType})
				p.Days = addSortedUnique(p.Days, q.Day)
				if w := entry.ISOWeekOfDay(q.Day); w != "" {
					p.UserWeeks = addSortedUnique(p.UserWeeks, w)
				}
				if q.SceneType != "" {
					p.SceneTypes = addSortedUnique(p.SceneTypes, q.SceneType)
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
				if !slices.Contains(p.Leaves, q.LeafID) {
					p.Leaves = append(p.Leaves, q.LeafID)
				}
				if q.Domain != "" {
					domains[q.Domain] = true
				}
				return true
			})
		}
		sort.Strings(p.Leaves)
	}
	if len(domains) >= 2 {
		p.SceneTypes = addSortedUnique(p.SceneTypes, entry.SceneCrossDomain)
	}
	if len(workspaces) >= 2 {
		p.SceneTypes = addSortedUnique(p.SceneTypes, entry.SceneMultiWorkspace)
	}
	sort.Slice(p.Events, func(i, j int) bool {
		if p.Events[i].Day != p.Events[j].Day {
			return p.Events[i].Day < p.Events[j].Day
		}
		if p.Events[i].Ref != p.Events[j].Ref {
			return p.Events[i].Ref < p.Events[j].Ref
		}
		return p.Events[i].LeafID < p.Events[j].LeafID
	})
	p.Quotes = len(p.Events)
	if n := len(p.Days); n > 0 {
		p.LatestActivityDay = p.Days[n-1]
	}
	return p
}

// AuditProvenanceV07 counts day/week accounting violations in p: a day without a backing event, a week not derived
// from a counted day, a quote count that is not the event count, or an event that does not belong to the counted
// leaves. CollectLeafProvenanceV07 yields 0 by construction; the audit guards later edits and stored provenance.
func AuditProvenanceV07(p RuleProvenanceV07) int {
	bad := 0
	evDays := map[string]bool{}
	leafSet := map[string]bool{}
	for _, id := range p.Leaves {
		leafSet[id] = true
	}
	for _, ev := range p.Events {
		evDays[ev.Day] = true
		if !leafSet[ev.LeafID] {
			bad++
		}
	}
	weeks := map[string]bool{}
	for _, d := range p.Days {
		if !evDays[d] {
			bad++
		}
		weeks[entry.ISOWeekOfDay(d)] = true
	}
	for _, w := range p.UserWeeks {
		if !weeks[w] {
			bad++
		}
	}
	if len(weeks) != len(p.UserWeeks) && len(p.Days) > 0 {
		bad++
	}
	if p.Quotes != len(p.Events) {
		bad++
	}
	return bad
}

// MeetsSchemeAV07 is MeetsSchemeA on same-source leaf provenance: the same safety gates and circuit breaker, then
// >= 3 user ISO weeks, >= 2 scene types and >= 1 direct user line, all from the one deduplicated leaf event set.
// With no state at hand it falls back to the basis recorded when the rule was handed over.
func (s *State) MeetsSchemeAV07(r *LedgerRule, st *store.State, asOfDay string) (bool, *PromotionBasis, string) {
	return s.meetsSchemeAV07(r, st, asOfDay, false)
}

func (s *State) meetsSchemeAV07(r *LedgerRule, st *store.State, asOfDay string, preserveCoreProfile bool) (bool, *PromotionBasis, string) {
	return s.meetsSchemeAV07With(r, st, asOfDay, preserveCoreProfile, nil)
}

func (s *State) meetsSchemeAV07With(r *LedgerRule, st *store.State, asOfDay string, preserveCoreProfile bool, batch *exportBatchCtx) (bool, *PromotionBasis, string) {
	if blocked, reason := s.isRuleBlockedBySafetyGatesWith(r, st, preserveCoreProfile, batch); blocked {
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
	prov := collectRuleProvenanceV07With(r, st, batch)
	if prov.Quotes < SchemeAMinNonS6Quotes {
		return false, nil, "no_non_s6_user_quote"
	}
	if len(prov.UserWeeks) < minWeeks {
		return false, nil, fmt.Sprintf("iso_weeks_%d_below_%d", len(prov.UserWeeks), minWeeks)
	}
	if len(prov.SceneTypes) < minScenes {
		return false, nil, fmt.Sprintf("scene_types_%d_below_%d", len(prov.SceneTypes), minScenes)
	}
	if !preserveCoreProfile && mc == entry.ClassWorkflowPolicy && asOfDay != "" && prov.LatestActivityDay != "" {
		if age, ok := entry.AgeDays(prov.LatestActivityDay, asOfDay); ok && age >= WorkflowPolicyReviewDays {
			return false, nil, "workflow_policy_expired"
		}
	}
	return true, &PromotionBasis{
		ISOWeeks:   len(prov.UserWeeks),
		SceneTypes: slices.Clone(prov.SceneTypes),
		QuoteIDs:   slices.Clone(prov.QuoteIDs),
		Method:     PromotionMethod1107Strict, // the migrator records PromotionMethodOverviewSynth for carried-over rules
	}, ""
}

// ViolationRouteV07 evaluates the violation route to [硬] on the correction leaves under roots: direct user lines
// (entry.IsOwnerQuote(..., ProfileDefault)) on correction entries, deduplicated by (day, norm.Q(quote)) (by (day, ref)
// when the quote cannot be read), counted as distinct days within ViolationRouteWindowDays ending on asOfDay. It returns
// the deduplicated events (all of them, for the rule's violation history), the distinct days in the window, and whether
// the route passes. The route alone never makes a rule [硬]: MeetsSchemeA still has to hold.
func ViolationRouteV07(st *store.State, roots []string, asOfDay string) (events []SightingEvent, windowDays int, pass bool) {
	leaves, _ := LeafEntriesV07(st, roots)
	asOf := dayPrefix(asOfDay)
	from := ""
	if len(asOf) == 10 {
		from = dayAdd(asOf, -(ViolationRouteWindowDays - 1))
	}
	seen := map[string]bool{}
	inWindow := map[string]bool{}
	for _, leaf := range leaves {
		isCorr := (leaf.Facet == entry.Interaction || leaf.Facet == entry.Tools) &&
			(strings.EqualFold(leaf.Type, "correction") || entry.FastHotDay(leaf) != "")
		if !isCorr {
			continue
		}
		for _, ev := range st.EntryEvidence(leaf) {
			if !entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
				continue
			}
			d := dayPrefix(ev.Day)
			if len(d) != 10 || (asOf != "" && d > asOf) {
				continue
			}
			ident := ""
			if st != nil {
				ident = norm.Q(st.QuoteOf(ev))
			}
			if ident != "" {
				ident = "qh:" + entry.QuoteNormHash(ident)
			} else {
				ident = "ref:" + strings.TrimSpace(ev.Ref)
			}
			key := d + "|" + ident
			if seen[key] {
				continue
			}
			seen[key] = true
			events = append(events, SightingEvent{ID: CanonicalSightingID(leaf.ID, d, ev.Ref), Day: d})
			if from == "" || d >= from {
				inWindow[d] = true
			}
		}
	}
	if st != nil {
		seenRoot := map[string]bool{}
		for _, id := range roots {
			b := BaseEntryID(id)
			if b == "" || seenRoot[b] {
				continue
			}
			seenRoot[b] = true
			root := st.Entries[b]
			visitColdClassMemberLeaves(st, root, func(q classLeafQuote) bool {
				if !q.IsCorr {
					return true
				}
				d := q.Day
				if asOf != "" && d > asOf {
					return true
				}
				ident := ""
				if q.QuoteHash != "" {
					ident = "qh:" + q.QuoteHash
				} else {
					ident = "ref:" + q.Ref
				}
				key := d + "|" + ident
				if seen[key] {
					return true
				}
				seen[key] = true
				events = append(events, SightingEvent{ID: CanonicalSightingID(q.LeafID, d, q.Ref), Day: d})
				if from == "" || d >= from {
					inWindow[d] = true
				}
				return true
			})
		}
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].Day != events[j].Day {
			return events[i].Day < events[j].Day
		}
		return events[i].ID < events[j].ID
	})
	return events, len(inWindow), len(inWindow) >= ViolationRouteMinDays
}

// ClassText is the wording of a class used for the class/rule similarity: its text, situation and choice.
func ClassText(e *entry.Entry) string {
	if e == nil {
		return ""
	}
	var parts []string
	for _, s := range []string{e.Text, e.Situation, e.Choice} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// ClassCandidate is one depth-1 class under an abstract root, scored against the rule's wording on its own.
type ClassCandidate struct {
	ClassID    string  `json:"class_id"`
	AbstractID string  `json:"abstract_id"`
	Jaccard    float64 `json:"jaccard"`
	Overlap    float64 `json:"overlap"`
	Pass       bool    `json:"pass"`
	Boundary   bool    `json:"boundary,omitempty"`
}

// Score is the larger of the two similarity scores.
func (c ClassCandidate) Score() float64 { return max(c.Jaccard, c.Overlap) }

// ClassBinding is the deterministic outcome of re-binding one rule from abstract roots to classes.
type ClassBinding struct {
	AbstractIDs []string         `json:"abstract_ids,omitempty"`
	Candidates  []ClassCandidate `json:"candidates,omitempty"`
	Bound       []string         `json:"bound,omitempty"`
	Overflow    []string         `json:"overflow,omitempty"` // passing classes beyond MaxBoundClasses
	Review      []string         `json:"review,omitempty"`   // reasons for manual review
}

// ScoreClasses scores every live depth-1 class member of the abstract entries among roots against text.
func ScoreClasses(st *store.State, text string, roots []string, th ClassThresholds) (abstractIDs []string, cands []ClassCandidate) {
	if st == nil {
		return nil, nil
	}
	th = th.Normalized()
	seen := map[string]bool{}
	for _, id := range roots {
		b := BaseEntryID(id)
		a := st.Entries[b]
		if a == nil || a.Grain != entry.Abstract {
			continue
		}
		abstractIDs = addSortedUnique(abstractIDs, b)
		for _, mid := range a.Members {
			m := st.Entries[mid]
			if m == nil || seen[mid] || m.Grain != entry.Class || !m.Live() {
				continue
			}
			seen[mid] = true
			ct := ClassText(m)
			j, o := norm.Jaccard(text, ct), norm.Overlap(text, ct)
			cands = append(cands, ClassCandidate{ClassID: mid, AbstractID: b, Jaccard: round3(j), Overlap: round3(o),
				Pass: th.Pass(j, o), Boundary: th.Boundary(j, o)})
		}
		if ms := st.MemberSummaryOf(a); ms != nil && ms.Ledger != nil {
			for _, cc := range ms.Ledger.ClassCands {
				if seen[cc.ID] {
					continue
				}
				seen[cc.ID] = true
				j, o := norm.Jaccard(text, cc.Text), norm.Overlap(text, cc.Text)
				cands = append(cands, ClassCandidate{ClassID: cc.ID, AbstractID: b, Jaccard: round3(j), Overlap: round3(o),
					Pass: th.Pass(j, o), Boundary: th.Boundary(j, o)})
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].Score() != cands[j].Score() {
			return cands[i].Score() > cands[j].Score()
		}
		return cands[i].ClassID < cands[j].ClassID
	})
	return abstractIDs, cands
}

// BindClasses decides which classes replace the abstract roots of a rule worded text: the passing classes, best
// first, at most MaxBoundClasses, skipping classes already serving MaxRulesPerClass other rules (classUse counts
// them; nil means none). Borderline scores, overflow, over-used classes and rules left with no class are listed for
// manual review. It never calls a model.
func BindClasses(st *store.State, text string, roots []string, th ClassThresholds, classUse map[string]int) ClassBinding {
	var b ClassBinding
	b.AbstractIDs, b.Candidates = ScoreClasses(st, text, roots, th)
	if len(b.AbstractIDs) == 0 {
		return b
	}
	review := map[string]bool{}
	for _, c := range b.Candidates {
		if c.Boundary {
			review["boundary:"+c.ClassID] = true
		}
		if !c.Pass {
			continue
		}
		if classUse != nil && classUse[c.ClassID] >= MaxRulesPerClass {
			review["class_over_referenced:"+c.ClassID] = true
			continue
		}
		if len(b.Bound) >= MaxBoundClasses {
			b.Overflow = append(b.Overflow, c.ClassID)
			review["class_overflow:"+c.ClassID] = true
			continue
		}
		b.Bound = append(b.Bound, c.ClassID)
	}
	if len(b.Bound) == 0 {
		review["no_class_passed"] = true
	}
	for k := range review {
		b.Review = append(b.Review, k)
	}
	sort.Strings(b.Review)
	return b
}

// ClassUse counts, per class, the live rules in s that bind it.
func (s *State) ClassUse() map[string]int {
	out := map[string]int{}
	if s == nil {
		return out
	}
	for _, r := range s.Rules {
		if r == nil || r.MergedInto != "" || r.Status == StatusRetired {
			continue
		}
		for _, c := range normalizeBaseIDSlice(r.BoundClasses) {
			out[c]++
		}
	}
	return out
}

// AbstractBoundIDs returns the abstract entries among r's evidence and bound classes.
func AbstractBoundIDs(r *LedgerRule, st *store.State) []string {
	if r == nil || st == nil {
		return nil
	}
	var out []string
	for _, id := range RuleRootIDs(r) {
		if e := st.Entries[id]; e != nil && e.Grain == entry.Abstract {
			out = addSortedUnique(out, id)
		}
	}
	return out
}

// RebindResult is one rule re-bound from abstract roots to classes.
type RebindResult struct {
	RuleID  string       `json:"rule_id"`
	Binding ClassBinding `json:"binding"`
}

// RebindAbstractRules re-binds every live rule of s that rests on an abstract entry: the abstract IDs leave its
// evidence and the passing classes (BindClasses) become its BoundClasses, so its provenance turns same-source
// (UsesV07Provenance). Rules are taken in ID order so the per-class cap is deterministic. A rule whose wording the
// user edited is still re-bound (its evidence changes, never its text).
func (s *State) RebindAbstractRules(st *store.State, th ClassThresholds) []RebindResult {
	if s == nil || st == nil {
		return nil
	}
	use := s.ClassUse()
	var out []RebindResult
	for _, r := range s.Sorted(func(r *LedgerRule) bool { return r.MergedInto == "" && r.Status != StatusRetired }) {
		abs := AbstractBoundIDs(r, st)
		if len(abs) == 0 {
			continue
		}
		text := strings.TrimSpace(r.Text + " " + r.Exception)
		b := BindClasses(st, text, abs, th, use)
		for _, c := range b.Bound {
			use[c]++
		}
		drop := map[string]bool{}
		for _, a := range abs {
			drop[a] = true
		}
		r.EvidenceIDs = slices.DeleteFunc(r.EvidenceIDs, func(id string) bool { return drop[BaseEntryID(id)] })
		merged := slices.DeleteFunc(normalizeBaseIDSlice(r.BoundClasses), func(id string) bool { return drop[id] })
		for _, c := range b.Bound {
			if len(merged) < MaxBoundClasses && !slices.Contains(merged, c) {
				merged = append(merged, c)
			}
		}
		sort.Strings(merged)
		r.BoundClasses = merged
		out = append(out, RebindResult{RuleID: r.ID, Binding: b})
	}
	return out
}

func round3(f float64) float64 { return math.Round(f*1000) / 1000 }
