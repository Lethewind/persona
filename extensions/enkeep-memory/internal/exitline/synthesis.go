package exitline

import (
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// SynthesisReasonUntraceable is recorded when a synthesized text item under
// claims_read=on has neither recorded source entry IDs nor a verifiable
// generation input set (and is not explicitly user-authored), so it is omitted
// rather than risking an exclusion bypass.
const SynthesisReasonUntraceable = "synthesis_source_untraceable"

// SynthesisFilterAudit collects pure count- and ID-only telemetry (never raw
// entry text) for synthesized outputs omitted under claims_read=on across
// self-card slots, profile/portrait summaries, and person portrait cards.
type SynthesisFilterAudit struct {
	Total       int            `json:"total,omitempty"`
	ByReason    map[string]int `json:"by_reason,omitempty"`
	ExcludedIDs []string       `json:"excluded_ids,omitempty"`
	reasonByID  map[string]string
}

// Record notes one omitted synthesized item by machine-readable reason and ID.
func (a *SynthesisFilterAudit) Record(reason, id string) {
	if a == nil {
		return
	}
	id = strings.TrimSpace(id)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "excluded"
	}
	if id != "" {
		if a.reasonByID == nil {
			a.reasonByID = make(map[string]string)
		}
		if _, dup := a.reasonByID[id]; dup {
			return
		}
		a.reasonByID[id] = reason
		a.ExcludedIDs = append(a.ExcludedIDs, id)
		sort.Strings(a.ExcludedIDs)
	}
	if a.ByReason == nil {
		a.ByReason = make(map[string]int)
	}
	a.Total++
	a.ByReason[reason]++
}

// ReasonFor returns the recorded reason for id, if any.
func (a *SynthesisFilterAudit) ReasonFor(id string) string {
	if a == nil {
		return ""
	}
	return a.reasonByID[strings.TrimSpace(id)]
}

// Merge absorbs counts and deduplicated IDs from other into a without
// double-counting IDs already recorded on a.
func (a *SynthesisFilterAudit) Merge(other *SynthesisFilterAudit) {
	if a == nil || other == nil || other.Total == 0 {
		return
	}
	if len(other.reasonByID) > 0 {
		for _, id := range other.ExcludedIDs {
			if r := other.reasonByID[id]; r != "" {
				a.Record(r, id)
			}
		}
		// Account for any anonymous (empty-ID) entries recorded directly.
		withID := len(other.reasonByID)
		if other.Total > withID {
			if a.ByReason == nil {
				a.ByReason = make(map[string]int, len(other.ByReason))
			}
			idCounts := make(map[string]int)
			for _, r := range other.reasonByID {
				idCounts[r]++
			}
			for reason, n := range other.ByReason {
				if rem := n - idCounts[reason]; rem > 0 {
					a.ByReason[reason] += rem
					a.Total += rem
				}
			}
		}
		return
	}
	if a.reasonByID == nil {
		a.reasonByID = make(map[string]string, len(a.ExcludedIDs)+len(other.ExcludedIDs))
		for _, id := range a.ExcludedIDs {
			a.reasonByID[id] = "excluded"
		}
	}
	if a.ByReason == nil {
		a.ByReason = make(map[string]int, len(other.ByReason))
	}
	for reason, n := range other.ByReason {
		if n > 0 {
			a.ByReason[reason] += n
			a.Total += n
		}
	}
	for _, id := range other.ExcludedIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := a.reasonByID[id]; dup {
			continue
		}
		a.reasonByID[id] = "excluded"
		a.ExcludedIDs = append(a.ExcludedIDs, id)
	}
	sort.Strings(a.ExcludedIDs)
}

type synthEntryEval struct {
	live   bool
	ok     bool
	reason string
}

// SynthesisEvalCache memoizes per-entry synthesis allow/deny decisions within
// a single read pass (for example, profileItems) so repeated references to the
// same backing entry or container member across points avoid redundant claims
// evaluations. Callers must keep a cache pass-local and pair it with a fixed
// (src, base, asOfDay) tuple.
type SynthesisEvalCache struct {
	entries map[string]synthEntryEval
}

// NewSynthesisEvalCache returns an empty pass-local synthesis evaluation cache.
func NewSynthesisEvalCache() *SynthesisEvalCache {
	return &SynthesisEvalCache{entries: make(map[string]synthEntryEval, 64)}
}

// SynthesisSourceSpec describes one synthesized output item for the unified
// claims_read=on synthesis filter:
//   - SourceIDs are the item's explicitly recorded backing entry IDs;
//   - FallbackInputIDs is the full generation input set checked conservatively
//     when SourceIDs is empty;
//   - UserAuthored marks text written or edited directly by the user (not
//     synthesized), which emits normally unless the item itself is excluded;
//   - ExpandCompositeID optionally expands a composite ID (such as an overview
//     pattern ID) into its backing curated entry IDs;
//   - Cache optionally memoizes per-entry synthesis decisions across calls in
//     the same read pass.
type SynthesisSourceSpec struct {
	ItemID            string
	SourceIDs         []string
	FallbackInputIDs  []string
	UserAuthored      bool
	ExpandCompositeID func(string) []string
	Cache             *SynthesisEvalCache
}

func resolvedReadingAllowedInSynthesis(rr ResolvedReading, asOfDay string) (bool, string) {
	if exp, notYet := settle.ClaimsAllExpired(rr.Reading, rr.Corrections, asOfDay); exp || notYet {
		return false, string(settle.HideExpired)
	}
	if noSend, reason := settle.CheckFoldNoSend(rr.Reading, rr.Corrections, true); noSend {
		reason = strings.TrimSpace(reason)
		if reason == "" {
			reason = settle.FoldNoSendExcludedEverywhere
		}
		return false, reason
	}
	if hasPartial, reason := settle.ReadingHasUserPartialExclusion(rr.Reading, rr.Corrections, asOfDay); hasPartial {
		return false, reason
	}
	return true, ""
}

// EntryAllowedInSynthesis is the single shared predicate deciding whether a
// live curated entry may contribute to any synthesized surface (self-card
// slots, profile/portrait summaries, or person cards) under claims_read=on.
// Entries that are expired / not yet started, NoSend, or carry any user-grade
// partial exclusion (where/who/when) or pure-seed limited place scope return
// (false, reason); reading-grade-only restrictions return (true, "").
func EntryAllowedInSynthesis(src *ClaimsSource, e *entry.Entry, base settle.ClaimsContext, asOfDay string) (bool, string) {
	if e == nil || src == nil || !src.Active() {
		return true, ""
	}
	rr := ReadingFromEntriesResolved(src, e.ID, []*entry.Entry{e}, base)
	return resolvedReadingAllowedInSynthesis(rr, asOfDay)
}

// ColdClaimMemberAllowedInSynthesis evaluates the same synthesis predicate as
// EntryAllowedInSynthesis directly against a pre-aggregated
// entry.ColdClaimMember projection (zero cold segment I/O).
func ColdClaimMemberAllowedInSynthesis(src *ClaimsSource, cm *entry.ColdClaimMember, base settle.ClaimsContext, asOfDay string) (bool, string) {
	if cm == nil || src == nil || !src.Active() || cm.Dead || cm.CycleRef {
		return true, ""
	}
	if cm.HotRefID != "" {
		hid := strings.TrimSpace(cm.HotRefID)
		var he *entry.Entry
		if src.HotLookup != nil {
			he = src.HotLookup(hid)
		} else if src.Lookup != nil {
			he = src.Lookup(hid)
		}
		if he != nil && he.Live() {
			return EntryAllowedInSynthesis(src, he, base, asOfDay)
		}
		return true, ""
	}
	cid := strings.TrimSpace(cm.ID)
	if cid != "" && src.HotLookup != nil {
		if he := src.HotLookup(cid); he != nil && he.Live() {
			return EntryAllowedInSynthesis(src, he, base, asOfDay)
		}
	}

	ctx := base
	ctx.Corrections = nil
	ctx.KnownProjects, ctx.KnownProjectSet = mergeKnownProjectsForClaims(base, src)
	ctx.MainSpaceNames, ctx.MainSpaceNameSet = mergeMainSpacesForClaims(base, src)
	if len(src.TodoClosed) > 0 && len(ctx.TodoClosed) == 0 {
		ctx.TodoClosed = src.TodoClosed
	}
	if src.ReadCache != nil && src.ReadCache.members != nil && src.HotLookup != nil {
		hotLookup := src.HotLookup
		ctx.MemberCache = src.ReadCache.members
		ctx.MemberCacheCtxDigest = memberCacheCtxDigest(src.ReadCache, ctx.KnownProjects, ctx.MainSpaceNames, ctx.TodoClosed)
		ctx.MemberCacheResident = func(e *entry.Entry) bool {
			if e == nil {
				return false
			}
			eid := strings.TrimSpace(e.ID)
			return eid != "" && hotLookup(eid) == e
		}
	}
	if ctx.ID == "" {
		ctx.ID = cid
	}
	if ctx.Seed == nil {
		ctx.Seed = cm.Seed
	}
	if !cm.Container {
		ctx.PersonFact = cm.PersonFact
	}

	perEntryCorr := src.CorrectionsLoaded
	hasAnyCorr := perEntryCorr && (len(src.Corrections) > 0 || src.CorrectionIndex != nil)
	groupOf := settle.DefaultCorrectionGroupID
	if src.GroupOf != nil {
		groupOf = src.GroupOf
	}
	var selectCorr func(string) []settle.ClaimsCorrection
	if hasAnyCorr {
		selectCorr = func(entryID string) []settle.ClaimsCorrection {
			return settle.SelectClaimsCorrectionsWithAliases(src.Corrections, src.CorrectionIndex, entryID, groupOf, src.CarrierAliases)
		}
	}
	var ownCorr []settle.ClaimsCorrection
	if selectCorr != nil && cid != "" {
		ownCorr = selectCorr(cid)
		ctx.Corrections = ownCorr
	}
	var childCorr func(string) []settle.ClaimsCorrection
	if selectCorr != nil {
		childCorr = func(entryID string) []settle.ClaimsCorrection {
			if cid != "" && strings.TrimSpace(entryID) == cid {
				return nil
			}
			return selectCorr(entryID)
		}
	}
	var rawLookup func(string) *entry.Entry
	if src.Lookup != nil {
		rawLookup = func(entryID string) *entry.Entry {
			return src.Lookup(strings.TrimSpace(entryID))
		}
	}
	var rawHotLookup func(string) *entry.Entry
	if src.HotLookup != nil {
		rawHotLookup = func(entryID string) *entry.Entry {
			return src.HotLookup(strings.TrimSpace(entryID))
		}
	}
	var msOf func(*entry.Entry) *entry.MemberSummary
	if src != nil {
		msOf = src.MemberSummaryOf
	}
	member, ok := settle.BuildColdClaimMemberWithMemberSummary(cm, rawLookup, rawHotLookup, msOf, childCorr, entry.ClaimBirthChannel)
	if !ok {
		return true, ""
	}
	rr := ResolvedReading{
		Reading:             settle.ReadClaimsMembers([]settle.ClaimsMember{member}, ctx),
		Corrections:         ownCorr,
		PerEntryCorrections: perEntryCorr,
	}
	return resolvedReadingAllowedInSynthesis(rr, asOfDay)
}

// CheckSynthesisSources enforces the unified synthesis traceability rule under
// claims_read=on across self-card slots, profile/portrait summaries, and person
// cards:
//   - under claims_read=off or shadow (src == nil || !src.Active()), always passes;
//   - explicitly user-authored items pass without requiring backing synthesis IDs;
//   - otherwise, expands SourceIDs (or falls back to FallbackInputIDs when
//     SourceIDs is empty); if no verifiable live backing entries exist, omits
//     under SynthesisReasonUntraceable; if any backing entry fails
//     EntryAllowedInSynthesis, omits under that entry's machine-readable reason.
func CheckSynthesisSources(
	src *ClaimsSource,
	base settle.ClaimsContext,
	asOfDay string,
	spec SynthesisSourceSpec,
	audit *SynthesisFilterAudit,
) (bool, string) {
	if src == nil || !src.Active() {
		return true, ""
	}
	if spec.UserAuthored {
		return true, ""
	}
	expand := func(raw []string) []string {
		var out []string
		add := func(id string) {
			id = strings.TrimSpace(id)
			if id != "" && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
		for _, id := range raw {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if spec.ExpandCompositeID != nil {
				if expanded := spec.ExpandCompositeID(id); len(expanded) > 0 {
					for _, eid := range expanded {
						add(eid)
					}
					continue
				}
			}
			add(id)
		}
		return out
	}
	ids := expand(spec.SourceIDs)
	if len(ids) == 0 {
		ids = expand(spec.FallbackInputIDs)
	}
	if len(ids) == 0 {
		audit.Record(SynthesisReasonUntraceable, spec.ItemID)
		return false, SynthesisReasonUntraceable
	}
	if src.Lookup == nil {
		audit.Record(SynthesisReasonUntraceable, spec.ItemID)
		return false, SynthesisReasonUntraceable
	}
	var (
		coldIndexBuilt bool
		coldClaims     map[string]*entry.ColdClaimMember
		coldCovered    map[string]bool
	)
	ensureColdIndex := func() {
		if coldIndexBuilt {
			return
		}
		coldIndexBuilt = true
		if src.HotLookup == nil || len(ids) <= 1 {
			return
		}
		var indexMembers func(ms []entry.ColdClaimMember, top bool)
		indexMembers = func(ms []entry.ColdClaimMember, top bool) {
			for i := range ms {
				cm := &ms[i]
				ref := strings.TrimSpace(cm.MemberRefID())
				if ref != "" {
					if cm.CycleRef {
						if top {
							if coldClaims == nil {
								coldClaims = make(map[string]*entry.ColdClaimMember, len(ms))
							}
							if _, exists := coldClaims[ref]; !exists {
								coldClaims[ref] = cm
							}
						}
					} else {
						if coldClaims == nil {
							coldClaims = make(map[string]*entry.ColdClaimMember, len(ms))
						}
						if prev, exists := coldClaims[ref]; !exists || prev.CycleRef {
							coldClaims[ref] = cm
						}
					}
				}
				if len(cm.Members) > 0 {
					indexMembers(cm.Members, false)
				}
			}
		}
		for _, cid := range ids {
			he := src.HotLookup(cid)
			if he == nil || !he.Live() || !src.coldClaimsReady(he) {
				continue
			}
			for _, rawMid := range he.Members {
				mid := strings.TrimSpace(rawMid)
				if mid == "" || src.HotLookup(mid) != nil {
					continue
				}
				if coldCovered == nil {
					coldCovered = make(map[string]bool, len(he.Members))
				}
				coldCovered[mid] = true
			}
			if hms := src.memberSummaryOf(he); hms != nil && len(hms.ColdClaims) > 0 {
				indexMembers(hms.ColdClaims, true)
			}
		}
	}

	recordEval := func(id string, ev synthEntryEval) {
		if spec.Cache != nil {
			if spec.Cache.entries == nil {
				spec.Cache.entries = make(map[string]synthEntryEval, 64)
			}
			spec.Cache.entries[id] = ev
		}
	}

	resolved := 0
	for _, id := range ids {
		if spec.Cache != nil {
			if ev, cached := spec.Cache.entries[id]; cached {
				if !ev.live {
					continue
				}
				resolved++
				if !ev.ok {
					audit.Record(ev.reason, spec.ItemID)
					return false, ev.reason
				}
				continue
			}
		}

		if src.HotLookup != nil {
			if he := src.HotLookup(id); he != nil {
				if !he.Live() {
					recordEval(id, synthEntryEval{})
					continue
				}
				resolved++
				ok, reason := EntryAllowedInSynthesis(src, he, base, asOfDay)
				recordEval(id, synthEntryEval{live: true, ok: ok, reason: reason})
				if !ok {
					audit.Record(reason, spec.ItemID)
					return false, reason
				}
				continue
			}
			ensureColdIndex()
			if cm := coldClaims[id]; cm != nil {
				// Container-projection decisions depend on the ready hot
				// containers in this call's spec, so keep them scoped to this
				// call rather than writing them into cross-call spec.Cache.
				if cm.Dead || cm.CycleRef || (cm.RefID != "" && cm.RefID != cm.ID) {
					continue
				}
				if cm.HotRefID != "" {
					hRef := src.HotLookup(strings.TrimSpace(cm.HotRefID))
					if hRef == nil || !hRef.Live() {
						continue
					}
					resolved++
					ok, reason := EntryAllowedInSynthesis(src, hRef, base, asOfDay)
					if !ok {
						audit.Record(reason, spec.ItemID)
						return false, reason
					}
					continue
				}
				resolved++
				ok, reason := ColdClaimMemberAllowedInSynthesis(src, cm, base, asOfDay)
				if !ok {
					audit.Record(reason, spec.ItemID)
					return false, reason
				}
				continue
			}
			if coldCovered[id] {
				continue
			}
		}

		e := src.Lookup(id)
		if e == nil || !e.Live() {
			recordEval(id, synthEntryEval{})
			continue
		}
		resolved++
		ok, reason := EntryAllowedInSynthesis(src, e, base, asOfDay)
		recordEval(id, synthEntryEval{live: true, ok: ok, reason: reason})
		if !ok {
			audit.Record(reason, spec.ItemID)
			return false, reason
		}
	}
	if resolved == 0 {
		audit.Record(SynthesisReasonUntraceable, spec.ItemID)
		return false, SynthesisReasonUntraceable
	}
	return true, ""
}

// FormatWireDeadlinesClause renders per-place wire deadlines (produced by
// settle.FoldForWire when occasions carry different windows) as a compact
// parenthetical condition clause reusing exitline's canonical deadline wording.
// Returns "" when dls yields no renderable place deadlines.
func FormatWireDeadlinesClause(dls []settle.WireDeadline, lang string) string {
	l := normalizeLang(lang)
	parts := formatWireDeadlines(dls, l)
	if len(parts) == 0 {
		return ""
	}
	if l == "en" {
		return " (Applies: " + strings.Join(parts, "; ") + ")"
	}
	return "（适用：" + strings.Join(parts, "；") + "）"
}
