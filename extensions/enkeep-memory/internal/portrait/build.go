package portrait

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// BuildOptions configures deterministic 10-dimension portrait construction.
type BuildOptions struct {
	Now         time.Time
	Lang        string
	DataThrough string // optional YYYY-MM-DD data window; Day always reflects real generation date Now
	// LedgerItems optionally syncs active/hard guardrails and cognitive patterns from internal/ledger
	// without introducing an import dependency on internal/ledger.
	LedgerItems []entry.ResidentLedgerItem
	// Existing optionally carries user confirmations, rejections, and edits across rebuilds.
	Existing *Portrait
	// RejectedLineages optionally supplies shared lineage rejection tombstones from ledger-state.json.
	RejectedLineages []entry.LineageTombstone
	// ExtraEntries optionally supplies streaming-discovered cold candidate entries without copying st.Entries.
	ExtraEntries []*entry.Entry
	// ApplicabilityMerge selects off (default) | shadow | on: on keeps a
	// guardrail claim's source space; shadow only notes which claims it would
	// keep it on (see RecordShadowSnapshot). Building never writes a file.
	ApplicabilityMerge string
}

// EntryProducesClaim reports whether e yields a portrait claim in any of langs under st's switches/onboarding.
// Used by streaming cold-tier keep selection to inspect cold entries one at a time without loading the cold tier.
func EntryProducesClaim(st *store.State, e *entry.Entry, langs []string) bool {
	if st == nil || e == nil {
		return false
	}
	if len(langs) == 0 {
		langs = []string{"zh-Hans"}
	}
	for _, lang := range langs {
		l := strings.TrimSpace(lang)
		if l == "" {
			l = "zh-Hans"
		}
		if _, _, _, ok := claimFromEntry(st, e, l); ok {
			return true
		}
	}
	return false
}

// Build deterministically compiles the 10-dimension Portrait from st and opts.
// It never calls a model and never mutates st.
func Build(st *store.State, opts BuildOptions) *Portrait {
	p, _ := buildWithKeep(st, opts, false)
	return p
}

// KeepEntryIDs returns the exact set of st.Entries IDs that contribute to Build(st, opts) (surviving claims,
// merged duplicate claims, claims that suppress re-attachment of Existing entries, and the latest-day entry when
// opts.DataThrough is empty). Used by sidecar keep tightening to avoid pinning dropped candidates.
func KeepEntryIDs(st *store.State, opts BuildOptions) map[string]bool {
	_, keep := buildWithKeep(st, opts, true)
	return keep
}

func buildWithKeep(st *store.State, opts BuildOptions, collectKeep bool) (*Portrait, map[string]bool) {
	if st != nil && st.HasLazyEvidence() {
		defer st.AcquireEvidenceTransient()()
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	lang := strings.TrimSpace(opts.Lang)
	if lang == "" {
		lang = "zh-Hans"
	}
	zh := isChinese(lang)

	mode := resolveApplicabilityMerge(opts.ApplicabilityMerge)
	preserveOrigin := mode == ApplicabilityMergeOn

	p := New(lang)
	p.GeneratedAt = now.UTC().Format(time.RFC3339)
	p.Day = now.UTC().Format("2006-01-02")
	p.DataThrough = strings.TrimSpace(opts.DataThrough)
	p.Mode = ModeDeterministic
	p.PreserveGuardrailOrigin = preserveOrigin

	var keep map[string]bool
	if collectKeep {
		keep = map[string]bool{}
	}
	keepID := func(id string) {
		if !collectKeep || id == "" {
			return
		}
		if b := baseEntryID(id); b != "" {
			keep[b] = true
		}
	}

	// Seed shared lineage rejection tombstones from Existing and external ledger tombstones.
	if opts.Existing != nil {
		p.MergeTombstones(opts.Existing.RejectedLineages)
	}
	p.MergeTombstones(opts.RejectedLineages)

	// Index existing user decisions so confirmations, rejections, and edits survive rebuilds by lineage & ID.
	existingByID := map[string]PortraitClaim{}
	var existingAll []PortraitClaim
	if opts.Existing != nil {
		for _, cl := range opts.Existing.AllClaims() {
			if cl.ID != "" {
				existingByID[cl.ID] = cl
			}
			existingAll = append(existingAll, cl)
			if cl.Status == entry.PortraitStatusRejected {
				p.AddLineageTombstone(entry.LineageTombstone{
					LedgerRef:       ClaimLedgerRef(cl),
					EvidenceIDs:     ClaimBaseEvidenceIDs(cl),
					TextFingerprint: norm.Q(cl.Shown()),
					MarkedBy:        "portrait_reject",
					MarkedAt:        cl.UpdatedAt,
					Reason:          "portrait_rejected",
				})
			}
		}
	}

	type rawClaim struct {
		claim      PortraitClaim
		priority   int
		weight     int
		srcEntryID string
	}
	byDim := map[string][]rawClaim{}
	maxDataDay := p.DataThrough
	maxDayEntryID := ""

	recordDay := func(day, entryID string) {
		day = strings.TrimSpace(day)
		if len(day) >= 10 {
			day = day[:10]
		}
		if len(day) == 10 && day > maxDataDay {
			maxDataDay = day
			maxDayEntryID = entryID
		}
	}

	// 1. Collect from store.State entries (plus any streaming-discovered ExtraEntries not already hot).
	if st != nil {
		var extraByID map[string]*entry.Entry
		ids := make([]string, 0, len(st.Entries)+len(opts.ExtraEntries))
		for id := range st.Entries {
			ids = append(ids, id)
		}
		for _, e := range opts.ExtraEntries {
			if e != nil && e.ID != "" && st.Entries[e.ID] == nil {
				if extraByID == nil {
					extraByID = make(map[string]*entry.Entry, len(opts.ExtraEntries))
				}
				if extraByID[e.ID] == nil {
					extraByID[e.ID] = e
					ids = append(ids, e.ID)
				}
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			e := st.Entries[id]
			if e == nil && extraByID != nil {
				e = extraByID[id]
			}
			cl, prio, wt, ok := claimFromEntryWithOrigin(st, e, lang, preserveOrigin)
			if !ok {
				continue
			}
			if mode == ApplicabilityMergeShadow && cl.Dimension == entry.PortraitDimGuardrails && strings.TrimSpace(e.OriginSpace) != "" {
				p.shadowOrigins = append(p.shadowOrigins, cl.ID)
			}
			recordDay(e.Last, id)
			byDim[cl.Dimension] = append(byDim[cl.Dimension], rawClaim{claim: cl, priority: prio, weight: wt, srcEntryID: id})
		}
	}

	// 2. Sync guardrails and cognitive patterns from ledger projections (with quote hydration).
	for _, lr := range opts.LedgerItems {
		cl, prio, wt, ok := claimFromLedgerItemWithOrigin(st, lr, lang, preserveOrigin)
		if !ok {
			continue
		}
		if mode == ApplicabilityMergeShadow && cl.Dimension == entry.PortraitDimGuardrails && strings.TrimSpace(lr.OriginSpace) != "" {
			p.shadowOrigins = append(p.shadowOrigins, cl.ID)
		}
		recordDay(lr.LastEvidenceAt, "")
		byDim[cl.Dimension] = append(byDim[cl.Dimension], rawClaim{claim: cl, priority: prio, weight: wt})
	}

	// 3. Re-attach any user-authored/edited claims from Existing that no longer have a matching state entry.
	seenFromBuild := map[string]string{} // claim ID -> srcEntryID (or "non-entry")
	type builtRef struct {
		claim      PortraitClaim
		srcEntryID string
	}
	var allBuilt []builtRef
	for _, list := range byDim {
		for _, rc := range list {
			if _, exists := seenFromBuild[rc.claim.ID]; !exists {
				seenFromBuild[rc.claim.ID] = rc.srcEntryID
			}
			allBuilt = append(allBuilt, builtRef{claim: rc.claim, srcEntryID: rc.srcEntryID})
		}
	}
	for id, old := range existingByID {
		if srcID, ok := seenFromBuild[id]; ok {
			keepID(srcID)
			continue
		}
		if old.Status == entry.PortraitStatusRejected {
			continue
		}
		if claimMatchesAnyTombstone(old, p.RejectedLineages) {
			continue
		}
		// Skip re-attaching if a rebuilt claim in the same dimension already covers this lineage.
		covered := false
		for _, built := range allBuilt {
			if built.claim.Dimension == old.Dimension && (claimsShareLedgerRef(built.claim, old) || claimsShareEvidenceHalf(built.claim, old)) {
				keepID(built.srcEntryID)
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		if old.SourceKind == SourceUserEdited || old.UserEdit != nil {
			if spec, ok := DimSpecOf(old.Dimension); ok {
				enforceClaimInvariantsWithOrigin(&old, spec, preserveOrigin)
				byDim[old.Dimension] = append(byDim[old.Dimension], rawClaim{claim: old, priority: 0, weight: 1000})
			}
		} else if old.SourceKind == SourceOverviewSynth {
			// v0.7: the overview's profile and boundary claims live in the portrait from their migration on.
			if spec, ok := DimSpecOf(old.Dimension); ok {
				enforceClaimInvariantsWithOrigin(&old, spec, preserveOrigin)
				byDim[old.Dimension] = append(byDim[old.Dimension], rawClaim{claim: old, priority: 2, weight: 500})
			}
		}
	}

	// 4. Preserve user decisions (negation-first), apply 4-level lineage dedup, sort, and cap per dimension.
	var basisClaims []PortraitClaim
	for i := range p.Sections {
		sec := &p.Sections[i]
		spec, _ := DimSpecOf(sec.Dimension)
		raw := byDim[sec.Dimension]
		for k := range raw {
			cl := raw[k].claim
			cl = applyExistingAndTombstones(cl, existingByID, existingAll, p)
			if len(cl.Quotes) == 0 && st != nil {
				cl.Quotes = hydrateQuotesForClaim(st, claimLookupIDs(cl), MaxQuotesPerClaim)
			}
			enforceClaimInvariantsWithOrigin(&cl, spec, preserveOrigin)
			raw[k].claim = cl
		}
		sort.SliceStable(raw, func(a, b int) bool {
			if raw[a].claim.Status != raw[b].claim.Status {
				return statusOrder(raw[a].claim.Status) < statusOrder(raw[b].claim.Status)
			}
			if raw[a].priority != raw[b].priority {
				return raw[a].priority < raw[b].priority
			}
			if raw[a].weight != raw[b].weight {
				return raw[a].weight > raw[b].weight
			}
			if raw[a].claim.UpdatedAt != raw[b].claim.UpdatedAt {
				return raw[a].claim.UpdatedAt > raw[b].claim.UpdatedAt
			}
			return raw[a].claim.ID < raw[b].claim.ID
		})

		var kept []PortraitClaim
		for _, rc := range raw {
			cl := rc.claim
			if norm.Q(cl.Shown()) == "" {
				continue
			}
			// 4-level lineage & semantic deduplication:
			//   Level 1: Exact LedgerRef match
			//   Level 2: Shared base EvidenceIDs >= 50% overlap
			//   Level 3: Exact normalized text match
			//   Level 4: Near-duplicate semantic match (same-source Jaccard >= 0.72; cross-source Jaccard >= 0.48 or Overlap >= 0.65)
			var matchIdxs []int
			for idx, ex := range kept {
				if claimMatchLevel(ex, cl) > 0 {
					matchIdxs = append(matchIdxs, idx)
				}
			}
			if len(matchIdxs) > 0 {
				keepID(rc.srcEntryID)
				first := matchIdxs[0]
				merged := mergeDuplicateClaims(kept[first], cl)
				for _, extraIdx := range matchIdxs[1:] {
					merged = mergeDuplicateClaims(merged, kept[extraIdx])
				}
				if preserveOrigin && spec.Group == GroupGuardrails {
					merged.OriginSpace = foldedGuardrailOrigin(kept, matchIdxs, cl)
				}
				merged = enforceTombstoneOnClaim(merged, p)
				enforceClaimInvariantsWithOrigin(&merged, spec, preserveOrigin)
				kept[first] = merged
				// Remove any transitively folded secondary indices from back to front.
				for m := len(matchIdxs) - 1; m >= 1; m-- {
					idx := matchIdxs[m]
					kept = append(kept[:idx], kept[idx+1:]...)
				}
				continue
			}
			cl = enforceTombstoneOnClaim(cl, p)
			enforceClaimInvariantsWithOrigin(&cl, spec, preserveOrigin)
			liveKept := 0
			for _, ex := range kept {
				if ex.Status != entry.PortraitStatusRejected {
					liveKept++
				}
			}
			if cl.Status != entry.PortraitStatusRejected && liveKept >= MaxClaimsPerDim {
				continue
			}
			if cl.Status == entry.PortraitStatusRejected && len(kept) >= MaxClaimsPerDim*2 {
				continue
			}
			keepID(rc.srcEntryID)
			kept = append(kept, cl)
		}
		// Final belt-and-suspenders tombstone & mandatory quote gate pass across kept claims.
		for k := range kept {
			kept[k] = enforceTombstoneOnClaim(kept[k], p)
			if len(kept[k].Quotes) == 0 && st != nil {
				kept[k].Quotes = hydrateQuotesForClaim(st, claimLookupIDs(kept[k]), MaxQuotesPerClaim)
			}
			enforceClaimInvariantsWithOrigin(&kept[k], spec, preserveOrigin)
			enforceConfirmedQuoteGate(&kept[k], spec)
			if collectKeep {
				for _, eid := range ClaimBaseEvidenceIDs(kept[k]) {
					keepID(eid)
				}
			}
		}
		sort.SliceStable(kept, func(a, b int) bool {
			return statusOrder(kept[a].Status) < statusOrder(kept[b].Status)
		})
		sec.Claims = kept
		sec.Summary = buildSectionSummary(sec, zh)
		basisClaims = append(basisClaims, kept...)
	}

	if p.DataThrough == "" && maxDataDay != "" {
		p.DataThrough = maxDataDay
		keepID(maxDayEntryID)
	}
	// Deterministic BioOverview & BioSentences are composed STRICTLY from confirmed claims in the 5 general dimensions
	// (0 sensitive claims, 0 proposed claims, 0 ops/collab rules).
	p.BioOverview, p.BioSentences = buildDeterministicBio(p, zh)
	p.recount()
	p.BasisHash = computeBasisHash(lang, basisClaims, p.RejectedLineages)
	if mode == ApplicabilityMergeShadow {
		p.shadowBuilt = true
	}
	return p, keep
}

func statusOrder(s string) int {
	switch s {
	case entry.PortraitStatusConfirmed:
		return 0
	case entry.PortraitStatusProposed:
		return 1
	default:
		return 2
	}
}

func claimSourcePrecedence(sourceKind string) int {
	switch sourceKind {
	case SourceUserEdited:
		return 4
	case SourceLedgerSynced:
		return 3
	case SourceSelfStatement, SourceMultiScene:
		return 2
	case SourceSeedConfirmed:
		return 1
	case SourceSeedHypothesis:
		return 0
	default:
		return 0
	}
}

func hasUserEditedText(cl PortraitClaim) bool {
	return cl.SourceKind == SourceUserEdited || (cl.UserEdit != nil && strings.TrimSpace(cl.UserEdit.Text) != "")
}

func claimMatchesAnyTombstone(cl PortraitClaim, tombstones []entry.LineageTombstone) bool {
	for _, ts := range tombstones {
		if claimMatchesTombstone(cl, ts) {
			return true
		}
	}
	return false
}

func enforceTombstoneOnClaim(cl PortraitClaim, p *Portrait) PortraitClaim {
	if p == nil {
		return cl
	}
	if cl.Status == entry.PortraitStatusRejected || claimMatchesAnyTombstone(cl, p.RejectedLineages) {
		cl.Status = entry.PortraitStatusRejected
		// Coalesce full merged lineage back into p.RejectedLineages (preserving distinct existing LedgerRef origins).
		evIDs := ClaimBaseEvidenceIDs(cl)
		ref := ClaimLedgerRef(cl)
		if ref != "" || len(evIDs) > 0 || norm.Q(cl.Shown()) != "" {
			if !claimMatchesAnyTombstone(cl, p.RejectedLineages) {
				p.AddLineageTombstone(entry.LineageTombstone{
					LedgerRef:       ref,
					EvidenceIDs:     evIDs,
					TextFingerprint: norm.Q(cl.Shown()),
					MarkedBy:        "portrait_reject",
					MarkedAt:        cl.UpdatedAt,
					Reason:          "portrait_rejected",
				})
			} else if len(evIDs) > 0 {
				// Enrich matching same-origin tombstone with merged base EvidenceIDs without expanding across
				// distinct LedgerRef origins (preserves invariant collateral boundaries).
				for i := range p.RejectedLineages {
					cur := &p.RejectedLineages[i]
					if cur.LedgerRef != "" && ref != "" && cur.LedgerRef != ref {
						continue
					}
					if claimMatchesTombstone(cl, *cur) {
						cur.EvidenceIDs = entry.NormalizeLineageIDs(
							append(slices.Clone(cur.EvidenceIDs), evIDs...),
						)
						if cur.LedgerRef == "" && ref != "" {
							cur.LedgerRef = ref
						}
					}
				}
			}
		}
	}
	return cl
}

func applyExistingAndTombstones(cur PortraitClaim, existingByID map[string]PortraitClaim, existingAll []PortraitClaim, p *Portrait) PortraitClaim {
	// 1. Shared lineage tombstones take absolute precedence (negation-first).
	if p != nil && claimMatchesAnyTombstone(cur, p.RejectedLineages) {
		cur.Status = entry.PortraitStatusRejected
		return enforceTombstoneOnClaim(cur, p)
	}
	// 2. Match existing claims by lineage (LedgerRef or EvidenceIDs overlap) FIRST, then by exact ID.
	var matches []PortraitClaim
	seenIdx := map[int]bool{}
	for i, prev := range existingAll {
		if prev.ID == cur.ID {
			seenIdx[i] = true
			matches = append(matches, prev)
			continue
		}
		if claimsShareLedgerRef(cur, prev) {
			seenIdx[i] = true
			matches = append(matches, prev)
			continue
		}
		if prev.Status == entry.PortraitStatusRejected && sharesAnyID(ClaimBaseEvidenceIDs(cur), ClaimBaseEvidenceIDs(prev)) {
			seenIdx[i] = true
			matches = append(matches, prev)
			continue
		}
		if prev.Dimension == cur.Dimension && claimsShareEvidenceHalf(cur, prev) {
			seenIdx[i] = true
			matches = append(matches, prev)
		}
	}
	if prev, ok := existingByID[cur.ID]; ok {
		already := false
		for i := range existingAll {
			if seenIdx[i] && existingAll[i].ID == prev.ID {
				already = true
				break
			}
		}
		if !already {
			matches = append(matches, prev)
		}
	}
	// Negation-first across all matching prior decisions.
	for _, prev := range matches {
		if prev.Status == entry.PortraitStatusRejected {
			cur = mergeExistingDecision(cur, prev)
			return enforceTombstoneOnClaim(cur, p)
		}
	}
	for _, prev := range matches {
		cur = mergeExistingDecision(cur, prev)
	}
	return enforceTombstoneOnClaim(cur, p)
}

func claimsShareLedgerRef(a, b PortraitClaim) bool {
	ra, rb := ClaimLedgerRefs(a), ClaimLedgerRefs(b)
	return sharesAnyID(ra, rb)
}

func claimsShareEvidenceHalf(a, b PortraitClaim) bool {
	ea, eb := ClaimBaseEvidenceIDs(a), ClaimBaseEvidenceIDs(b)
	if len(ea) == 0 || len(eb) == 0 {
		return false
	}
	shared := 0
	for _, id := range ea {
		if slices.Contains(eb, id) {
			shared++
		}
	}
	if shared == 0 {
		return false
	}
	return shared*2 >= min(len(ea), len(eb))
}

func crossOverlapEligible(a, b string) bool {
	qa, qb := norm.Q(a), norm.Q(b)
	return utf8.RuneCountInString(qa) >= 6 && utf8.RuneCountInString(qb) >= 6
}

// claimMatchLevel classifies duplicate claims in the same dimension into four levels:
//
//	1: exact LedgerRef match
//	2: shared base EvidenceIDs >= 50% overlap (|A∩B| / min(|A|,|B|) >= 0.50)
//	3: exact normalized text match (norm.Q)
//	4: near-duplicate semantic match (same-source Jaccard >= 0.72; cross-source Jaccard >= 0.48 or Overlap >= 0.65)
func claimMatchLevel(a, b PortraitClaim) int {
	if claimsShareLedgerRef(a, b) {
		return 1
	}
	if claimsShareEvidenceHalf(a, b) {
		return 2
	}
	qa, qb := norm.Q(a.Shown()), norm.Q(b.Shown())
	if qa != "" && qa == qb {
		return 3
	}
	if a.SourceKind == b.SourceKind {
		if norm.Jaccard(a.Shown(), b.Shown()) >= 0.72 {
			return 4
		}
		return 0
	}
	if norm.Jaccard(a.Shown(), b.Shown()) >= 0.48 {
		return 4
	}
	if crossOverlapEligible(a.Shown(), b.Shown()) && norm.Overlap(a.Shown(), b.Shown()) >= 0.65 {
		return 4
	}
	return 0
}

// mergeExistingDecision applies a prior user decision to cur with strict negation-first semantics:
// once either side is rejected, the merged result ALWAYS stays rejected and can never resurrect.
func mergeExistingDecision(cur, prev PortraitClaim) PortraitClaim {
	if cur.Status == entry.PortraitStatusRejected || prev.Status == entry.PortraitStatusRejected {
		cur.Status = entry.PortraitStatusRejected
		cur.LedgerRef = firstNonEmpty(ClaimLedgerRef(cur), ClaimLedgerRef(prev))
		for _, eid := range prev.EvidenceIDs {
			if eid != "" && !slices.Contains(cur.EvidenceIDs, eid) {
				cur.EvidenceIDs = append(cur.EvidenceIDs, eid)
			}
		}
		if prev.UpdatedAt > cur.UpdatedAt {
			cur.UpdatedAt = prev.UpdatedAt
		}
		return cur
	}
	if prev.UserEdit != nil && strings.TrimSpace(prev.UserEdit.Text) != "" {
		cur.UserEdit = prev.UserEdit
		cur.Status = entry.PortraitStatusConfirmed
		cur.SourceKind = SourceUserEdited
		cur.Confidence = ConfidenceHigh
		if prev.UpdatedAt > cur.UpdatedAt {
			cur.UpdatedAt = prev.UpdatedAt
		}
		return cur
	}
	if prev.Status == entry.PortraitStatusConfirmed && cur.Status == entry.PortraitStatusProposed {
		cur.Status = entry.PortraitStatusConfirmed
		cur.Confidence = ConfidenceHigh
		if prev.UpdatedAt > cur.UpdatedAt {
			cur.UpdatedAt = prev.UpdatedAt
		}
	}
	return cur
}

// mergeDuplicateClaims merges two duplicate claims under strict 4-tier negation-first rules:
//  1. Negation-first: if either side is rejected, merged status is unconditionally rejected.
//  2. User-edit wins: SourceUserEdited / UserEdit wording takes precedence over generated wording.
//  3. Confirmed > Proposed: confirmed status and wording beat proposed.
//  4. Same status precedence: ledger_synced > self_statement/multi_scene > seed_confirmed > seed_hypothesis.
//
// All backing lineage (LedgerRef, EvidenceIDs), Subjects, and Quotes are always unioned.
func mergeDuplicateClaims(a, b PortraitClaim) PortraitClaim {
	aRejected := a.Status == entry.PortraitStatusRejected
	bRejected := b.Status == entry.PortraitStatusRejected

	// Decide whose wording/source becomes canonical on the survivor.
	adoptBText := false
	switch {
	case hasUserEditedText(a) && !hasUserEditedText(b):
		adoptBText = false
	case hasUserEditedText(b) && !hasUserEditedText(a):
		adoptBText = true
	case !aRejected && !bRejected && a.Status != entry.PortraitStatusConfirmed && b.Status == entry.PortraitStatusConfirmed:
		adoptBText = true
	case !aRejected && !bRejected && a.Status == entry.PortraitStatusConfirmed && b.Status != entry.PortraitStatusConfirmed:
		adoptBText = false
	default:
		if claimSourcePrecedence(b.SourceKind) > claimSourcePrecedence(a.SourceKind) {
			adoptBText = true
		}
	}

	if adoptBText {
		a.ID = b.ID
		a.Text = b.Text
		a.SourceKind = b.SourceKind
		if b.UserEdit != nil && strings.TrimSpace(b.UserEdit.Text) != "" {
			a.UserEdit = b.UserEdit
		}
	} else if a.UserEdit == nil && b.UserEdit != nil && strings.TrimSpace(b.UserEdit.Text) != "" {
		a.UserEdit = b.UserEdit
	}

	// Status resolution: STRICT NEGATION-FIRST.
	switch {
	case aRejected || bRejected:
		a.Status = entry.PortraitStatusRejected
	case hasUserEditedText(a) || hasUserEditedText(b):
		a.Status = entry.PortraitStatusConfirmed
	case a.Status == entry.PortraitStatusConfirmed || b.Status == entry.PortraitStatusConfirmed:
		a.Status = entry.PortraitStatusConfirmed
	default:
		a.Status = entry.PortraitStatusProposed
	}

	if b.Confidence == ConfidenceHigh {
		a.Confidence = ConfidenceHigh
	}
	a.GuardrailExempt = a.GuardrailExempt || b.GuardrailExempt
	if ref := firstNonEmpty(ClaimLedgerRef(a), ClaimLedgerRef(b)); ref != "" {
		a.LedgerRef = ref
	}
	for _, eid := range b.EvidenceIDs {
		if eid != "" && !slices.Contains(a.EvidenceIDs, eid) {
			a.EvidenceIDs = append(a.EvidenceIDs, eid)
		}
	}
	for _, s := range b.Subjects {
		if s != "" && !slices.Contains(a.Subjects, s) {
			a.Subjects = append(a.Subjects, s)
		}
	}
	for _, q := range b.Quotes {
		if len(a.Quotes) >= MaxQuotesPerClaim {
			break
		}
		if strings.TrimSpace(q.Text) == "" {
			continue
		}
		dup := slices.ContainsFunc(a.Quotes, func(x PortraitQuote) bool { return norm.Q(x.Text) == norm.Q(q.Text) })
		if !dup {
			a.Quotes = append(a.Quotes, q)
		}
	}
	if b.UpdatedAt > a.UpdatedAt {
		a.UpdatedAt = b.UpdatedAt
	}
	return a
}

func firstNonEmpty(xs ...string) string {
	for _, s := range xs {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

// ---- Entry classification & routing ----------------------------------------------------------------------------

var (
	// antiMisreadGuardrailRe matches pure anti-misread boundary expressions ("do not equate X with Y", etc.).
	antiMisreadGuardrailRe = regexp.MustCompile(`(?i)` +
		`防误读|不要把.{1,20}(等同|当成|误判|误解|理解为)|不要.{0,8}误解|未提.{1,16}时不带入|别把.{1,20}(等同|当成|看成)|` +
		`不代表.{1,16}(淡漠|冷漠|不满|生气|拒绝)|do not (equate|assume|misread|conflate)|anti[- ]?misread`)

	// opsOrCollabRuleRe rejects AI operational/agent/CI/formatting/workflow rules from entering BioOverview or general self-portrait.
	opsOrCollabRuleRe = regexp.MustCompile(`(?i)` +
		`跑门禁|CI\s*门禁|门禁脚本|合并\s*PR|草稿\s*PR|推分支|拉取仓库|工作树|合入\s*main|部署到|放\s*VPS|容器镜像|端口转发|跳板机|` +
		`先跑测试|禁止在本机编译|不要在本机跑|先备份配置|定时任务|长耗时.{0,8}报进度|不要擅自.{0,8}(合并|修改|删除|推送|提交)|` +
		`回答时先给结论|回复时用.{1,10}(格式|列表|表格)|不要反问用户|别把手工步骤甩回|不要用自造代号|派活\s*agent|` +
		`\b(go\s+test|go\s+build|go\s+vet|git\s+(push|rebase|merge|checkout)|docker|kubectl|ssh\s+|scp\s+|rsync\s+|` +
		`mcp\s+server|memory\.entries|kb\.update|decisions_query|send_message|run_command|draft\s+pr|squash\s+merge|ci\s+gate)\b`)

	// Fiction & API-quota false-positive guards so non-private entries aren't misrouted to sensitive dims.
	fictionCtxRe = regexp.MustCompile(`(?i)角色|人设|设定|剧本|小说|动画|漫画|剧情|主角|配角|身高\s*\d{3}|世界观|\b(character|fictional|novel|anime|manga|plot|protagonist)\b`)
	apiQuotaRe   = regexp.MustCompile(`(?i)配额|限流|rate\s*limit|回补|拉取|同步脚本|API|接口|字段|webhook|token`)

	// Dimension keyword signals for deterministic 5-general-dimension routing.
	identityStageRe = regexp.MustCompile(`(?i)转型|管理|角色|职位|职责|负责人|处境|背景|常驻|时区|工程师|研发|架构师|创业|目标|在做的事|专注方向|` +
		`\b(role|stage|transition|manager|engineer|architect|background|timezone|responsibility|current_work|current_focus|goal)\b`)
	valuesBeliefsRe = regexp.MustCompile(`(?i)价值观|信念|看重|底线|取舍|长期主义|第一性原理|实用主义|开放|透明|诚实|尊重|原则|优先于|独立思考|` +
		`\b(value|values|belief|principle|tradeoff|integrity|autonomy|long[- ]term|priorit)\b`)
	thinkingDecisionRe = regexp.MustCompile(`(?i)思维|决策|判断|权衡|框架|依据|拆解|复盘|推演|实证|小步|灰度|验证|逻辑|风险评估|` +
		`\b(think(ing)?|decision|decid|judge|mental model|framework|trade[- ]off|evidence|analytical|first[- ]principles)\b`)
	commCognitionRe = regexp.MustCompile(`(?i)沟通|表达|认知|指令极简|直奔主题|先给结论|结论先行|不绕弯|简短|高密度|偏好直接|异步沟通|书面|` +
		`\b(communicat|cognit|concise|direct|brief|terse|high[- ]context|blunt|expression|listening)\b`)
	nonWorkInterestsRe = regexp.MustCompile(`(?i)兴趣|爱好|业余|周末|阅读|读书|看书|书单|电影|音乐|跑步|健身|运动|徒步|爬山|旅行|旅游|摄影|游戏|烹饪|咖啡|茶|历史|哲学|` +
		`\b(hobby|hobbies|interest|reading|music|film|movie|travel|hiking|running|coffee|cooking|gaming|non[- ]work|leisure)\b`)
)

func isAntiMisreadGuardrail(e *entry.Entry, text string) bool {
	if e == nil {
		return false
	}
	if entry.IsGuardrailExempt(e) {
		return true
	}
	t := strings.ToLower(strings.TrimSpace(e.Type))
	if t == entry.LedgerKindGuardrail || t == "boundary" || t == "anti_misread" {
		return true
	}
	if e.Seed != nil && strings.EqualFold(strings.TrimSpace(e.Seed.Kind), entry.LedgerKindGuardrail) {
		return true
	}
	if (e.Facet == entry.Persona || e.Facet == entry.Interaction) && antiMisreadGuardrailRe.MatchString(text) {
		return true
	}
	return false
}

// looksLikeOpsOrCollabRule reports whether text is an operational/CI/tool/AI-collaboration rule
// that must never pollute the user's "who I am" BioOverview or general self-portrait.
func looksLikeOpsOrCollabRule(text string) bool {
	return opsOrCollabRuleRe.MatchString(text)
}

func hasDirectSelfStatement(st *store.State, e *entry.Entry) bool {
	if e == nil {
		return false
	}
	for _, ev := range st.EntryEvidence(e) {
		if entry.IsExcludedOwnerQuoteAllowSeed(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
			continue
		}
		if ev.Authority == entry.AuthDirectSelfStatement || ev.Authority == entry.AuthDirectSelfCorrection || ev.Authority == entry.AuthUserConfirmedSeed {
			return true
		}
	}
	return false
}

func distinctDaysOf(st *store.State, e *entry.Entry) int {
	days := map[string]bool{}
	for _, d := range st.EntryActiveDays(e) {
		if strings.TrimSpace(d) != "" {
			days[d] = true
		}
	}
	for _, ev := range st.EntryEvidence(e) {
		if strings.TrimSpace(ev.Day) != "" {
			days[ev.Day] = true
		}
	}
	return len(days)
}

func effectivePortraitCategories(e *entry.Entry, text string, guardrail bool) []string {
	if e == nil || guardrail {
		return nil
	}
	var cats []string
	add := func(c string) {
		if cn := entry.CategoryOf(c); cn != "" && !slices.Contains(cats, cn) && !slices.Contains(e.CatsRemoved, cn) {
			cats = append(cats, cn)
		}
	}
	workMethod := entry.IsWorkMethodFacet(e.Facet)
	payloadCats := entry.PayloadCategories(e.Facet, e.PayloadTexts()...)
	for _, c := range e.Categories {
		cn := entry.CategoryOf(c.Name)
		if cn == "" {
			continue
		}
		if c.By == entry.ByUser {
			add(cn)
			continue
		}
		if workMethod && !slices.Contains(payloadCats, cn) {
			continue
		}
		if cn == entry.CatRelationships && fictionCtxRe.MatchString(text) {
			continue
		}
		if cn == entry.CatHealth && apiQuotaRe.MatchString(text) && !slices.Contains(payloadCats, entry.CatHealth) {
			continue
		}
		add(cn)
	}
	if !workMethod {
		if cn := entry.CategoryOf(e.Sensitive); cn != "" {
			if !(cn == entry.CatRelationships && fictionCtxRe.MatchString(text)) &&
				!(cn == entry.CatHealth && apiQuotaRe.MatchString(text) && !slices.Contains(payloadCats, entry.CatHealth)) {
				add(cn)
			}
		}
		for _, c := range entry.SpaceDefaults(e.OriginSpace) {
			if c == entry.CatHealth && apiQuotaRe.MatchString(text) && !slices.Contains(payloadCats, entry.CatHealth) {
				continue
			}
			add(c)
		}
	}
	sort.Strings(cats)
	return cats
}

// claimLookupIDs returns all entry and ledger IDs associated with cl for quote hydration.
func claimLookupIDs(cl PortraitClaim) []string {
	out := make([]string, 0, len(cl.EvidenceIDs)+1)
	if ref := strings.TrimSpace(cl.LedgerRef); ref != "" {
		out = append(out, ref)
	}
	out = append(out, cl.EvidenceIDs...)
	return out
}

// isClaimExemptFromMandatoryQuote reports whether cl is exempt from the mandatory quote gate:
// user hand-edited claims, explicitly confirmed seeds, and sensitive dimensions are exempt.
func isClaimExemptFromMandatoryQuote(cl PortraitClaim, spec DimSpec) bool {
	if spec.Group == GroupSensitive || len(cl.Categories) > 0 {
		return true
	}
	if cl.SourceKind == SourceUserEdited || hasUserEditedText(cl) || cl.SourceKind == SourceSeedConfirmed {
		return true
	}
	return false
}

// enforceConfirmedQuoteGate ensures no non-sensitive confirmed claim (except user-edited and confirmed seeds)
// lacks backing quotes. Claims with zero quotes are demoted to proposed until real quotes arrive.
func enforceConfirmedQuoteGate(cl *PortraitClaim, spec DimSpec) {
	if cl == nil || cl.Status != entry.PortraitStatusConfirmed {
		return
	}
	if isClaimExemptFromMandatoryQuote(*cl, spec) {
		return
	}
	if len(cl.Quotes) == 0 {
		cl.Status = entry.PortraitStatusProposed
	}
}

// hydrateQuotesForClaim resolves up to n representative, deduplicated backing quotes from st for evIDs,
// penetrating class/abstract Members (up to 3 hops, cycle-safe) and ledger_synced backing entries.
// Genuine non-S6 direct user quotes (entry.IsOwnerQuote(..., ProfileDefault)) are prioritized before confirmed-seed /
// self-report user quotes; S6 assistant notes, reported third-party quotes, and automated dispatches are excluded.
func hydrateQuotesForClaim(st *store.State, evIDs []string, n int) []PortraitQuote {
	if st == nil || len(evIDs) == 0 {
		return nil
	}
	if n <= 0 {
		n = MaxQuotesPerClaim
	}
	const maxDepth = 3

	type queueNode struct {
		id    string
		depth int
	}
	var queue []queueNode
	enqueued := map[string]bool{}
	enqueue := func(raw string, depth int) {
		id := baseEntryID(raw)
		if id == "" || enqueued[id] {
			return
		}
		if st.Entries[id] != nil {
			enqueued[id] = true
			queue = append(queue, queueNode{id: id, depth: depth})
			return
		}
		// Reverse-lookup ledger rule IDs against live entries linked via e.LedgerRef.
		if isLedgerRuleID(id) {
			var linked []string
			for eid, e := range st.Entries {
				if e != nil && strings.TrimSpace(e.LedgerRef) == id && !enqueued[eid] {
					linked = append(linked, eid)
				}
			}
			sort.Strings(linked)
			for _, eid := range linked {
				enqueued[eid] = true
				queue = append(queue, queueNode{id: eid, depth: depth})
			}
		}
	}
	for _, raw := range evIDs {
		enqueue(raw, 0)
	}

	type candQuote struct {
		tier  int // 0 = IsOwnerQuote(ProfileDefault), 1 = non-S6 confirmed-seed/self-report/WhoSelf fallback
		quote PortraitQuote
		normQ string
	}
	var cands []candQuote
	seenNorm := map[string]int{} // normQ -> index in cands

	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		e := st.Entries[cur.id]
		if e == nil {
			continue
		}
		for _, ev := range st.EntryEvidence(e) {
			q := strings.TrimSpace(st.QuoteOf(ev))
			if q == "" {
				continue
			}
			tier := -1
			hint := st.QuoteHint(ev.Ref)
			switch {
			case entry.IsOwnerQuote(ev, hint, entry.ProfileDefault):
				tier = 0
			case !entry.IsExcludedOwnerQuoteAllowSeed(ev, hint, entry.ProfileDefault) &&
				(ev.Authority == entry.AuthUserConfirmedSeed || ev.Who == entry.WhoSelf || e.Origin == entry.SelfReport):
				tier = 1
			default:
				continue
			}
			cleaned := clipRunes(cleanLine(q), 180)
			nq := norm.Q(cleaned)
			if nq == "" {
				continue
			}
			pq := PortraitQuote{
				Text:   cleaned,
				Ref:    ev.Ref,
				Day:    ev.Day,
				Source: ev.Source,
			}
			if idx, dup := seenNorm[nq]; dup {
				// Keep the higher-priority tier or newer day for the same normalized quote.
				prev := cands[idx]
				if tier < prev.tier || (tier == prev.tier && pq.Day > prev.quote.Day) {
					cands[idx] = candQuote{tier: tier, quote: pq, normQ: nq}
				}
				continue
			}
			seenNorm[nq] = len(cands)
			cands = append(cands, candQuote{tier: tier, quote: pq, normQ: nq})
		}
		if cur.depth < maxDepth && len(e.Members) > 0 {
			missingMember := false
			for _, mid := range e.Members {
				if st.Entries[mid] != nil {
					enqueue(mid, cur.depth+1)
				} else {
					missingMember = true
				}
			}
			if missingMember {
				if ms := st.MemberSummaryOf(e); ms != nil {
					for _, mpq := range ms.PortraitQuotes {
						if cur.depth+mpq.Depth > maxDepth {
							continue
						}
						q := strings.TrimSpace(st.QuoteOf(entry.Evidence{Quote: mpq.Quote, QuoteRef: mpq.QuoteRef}))
						if q == "" {
							continue
						}
						cleaned := clipRunes(cleanLine(q), 180)
						nq := norm.Q(cleaned)
						if nq == "" {
							continue
						}
						pq := PortraitQuote{
							Text:   cleaned,
							Ref:    mpq.Ref,
							Day:    mpq.Day,
							Source: mpq.Source,
						}
						if idx, dup := seenNorm[nq]; dup {
							prev := cands[idx]
							if mpq.Tier < prev.tier || (mpq.Tier == prev.tier && pq.Day > prev.quote.Day) {
								cands[idx] = candQuote{tier: mpq.Tier, quote: pq, normQ: nq}
							}
							continue
						}
						seenNorm[nq] = len(cands)
						cands = append(cands, candQuote{tier: mpq.Tier, quote: pq, normQ: nq})
					}
				}
			}
		}
	}
	if len(cands) == 0 {
		return nil
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].tier != cands[j].tier {
			return cands[i].tier < cands[j].tier
		}
		if cands[i].quote.Day != cands[j].quote.Day {
			return cands[i].quote.Day > cands[j].quote.Day
		}
		if cands[i].quote.Ref != cands[j].quote.Ref {
			return cands[i].quote.Ref < cands[j].quote.Ref
		}
		return cands[i].quote.Text < cands[j].quote.Text
	})

	// Pass 1: prefer diverse (source, ref) provenance; Pass 2: fill up to n in recency order.
	out := make([]PortraitQuote, 0, min(n, len(cands)))
	usedIdx := make([]bool, len(cands))
	seenSrcRef := map[string]bool{}
	for i, c := range cands {
		if len(out) >= n {
			break
		}
		sr := c.quote.Source + "|" + c.quote.Ref
		if sr != "|" && seenSrcRef[sr] {
			continue
		}
		if sr != "|" {
			seenSrcRef[sr] = true
		}
		usedIdx[i] = true
		out = append(out, c.quote)
	}
	for i, c := range cands {
		if len(out) >= n {
			break
		}
		if usedIdx[i] {
			continue
		}
		out = append(out, c.quote)
	}
	return out
}

func claimFromEntry(st *store.State, e *entry.Entry, lang string) (PortraitClaim, int, int, bool) {
	return claimFromEntryWithOrigin(st, e, lang, false)
}

func claimFromEntryWithOrigin(st *store.State, e *entry.Entry, lang string, preserveOrigin bool) (PortraitClaim, int, int, bool) {
	if e == nil || !e.Live() {
		return PortraitClaim{}, 0, 0, false
	}
	if entry.IsAssistantNote(e.Origin) || entry.IsEphemeral(e) {
		return PortraitClaim{}, 0, 0, false
	}
	// Never include other people's cards, world entity facts, or tools/ops runbooks.
	if e.Facet == entry.People || e.Facet == entry.World || e.Facet == entry.Tools || entry.IsOpsRunbookEntry(e) {
		return PortraitClaim{}, 0, 0, false
	}
	if e.Origin == entry.Seed && !entry.On(st.Switches, entry.K21Seeds) {
		return PortraitClaim{}, 0, 0, false
	}
	if e.Domain == entry.Life && st.Onboarding != nil && st.Onboarding.Use == entry.Work {
		return PortraitClaim{}, 0, 0, false
	}

	text := cleanLine(recall.Line(e))
	if text == "" {
		return PortraitClaim{}, 0, 0, false
	}
	// Drop raw contaminated text unless the user explicitly authored/edited it.
	if !entry.IsTrueUserOwned(e) && norm.HasScriptContamination(text, lang) {
		return PortraitClaim{}, 0, 0, false
	}

	guardrail := isAntiMisreadGuardrail(e, text)
	isCogPattern := strings.EqualFold(strings.TrimSpace(e.Type), entry.LedgerKindCognitivePattern)

	// Gate by facet so AI collaboration rules & operational workflows never masquerade as "who I am".
	switch e.Facet {
	case entry.Persona:
		if !guardrail && looksLikeOpsOrCollabRule(text) {
			return PortraitClaim{}, 0, 0, false
		}
	case entry.Interaction:
		if !guardrail && !isCogPattern {
			return PortraitClaim{}, 0, 0, false
		}
	case entry.Workflow:
		if !guardrail && e.MemoryClass != entry.ClassCoreProfile {
			return PortraitClaim{}, 0, 0, false
		}
		if !guardrail && looksLikeOpsOrCollabRule(text) {
			return PortraitClaim{}, 0, 0, false
		}
	case entry.Judgement:
		if looksLikeOpsOrCollabRule(text) {
			return PortraitClaim{}, 0, 0, false
		}
		// Only accept durable/cross-scene or user-authored/direct-statement judgements about thinking/values.
		if !entry.IsTrueUserOwned(e) && !hasDirectSelfStatement(st, e) && e.Status != entry.Stable {
			return PortraitClaim{}, 0, 0, false
		}
	default:
		return PortraitClaim{}, 0, 0, false
	}

	// Block untrusted agent-only hallucinations (coding agent / dispatched task / meta-dev / legacy S3-only).
	if st.EntryIsUntrustedAgentOnly(e) {
		return PortraitClaim{}, 0, 0, false
	}

	// Always filter LOW_CONFIDENCE unless explicitly user-owned.
	owned := entry.IsTrueUserOwned(e)
	if !owned && slices.Contains(e.Flags, entry.FlagLowConfidence) {
		return PortraitClaim{}, 0, 0, false
	}

	// Determine Status, SourceKind, Confidence, and Priority from entry provenance.
	directSelf := hasDirectSelfStatement(st, e)
	isSeedHyp := e.Origin == entry.Seed && strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustHypothesis)
	isSeedConf := e.Origin == entry.Seed && !isSeedHyp

	var status, sourceKind, confidence string
	var priority int

	switch {
	case isSeedHyp:
		// Historical hypothesis seed: ALWAYS proposed until user clicks confirm (0% auto-confirmed).
		status = entry.PortraitStatusProposed
		sourceKind = SourceSeedHypothesis
		confidence = ConfidenceMedium
		priority = 4
	case owned:
		status = entry.PortraitStatusConfirmed
		if e.User != nil && strings.TrimSpace(e.User.Text) != "" {
			sourceKind = SourceUserEdited
		} else {
			sourceKind = SourceSelfStatement
		}
		confidence = ConfidenceHigh
		priority = 0
	case isSeedConf:
		status = entry.PortraitStatusConfirmed
		sourceKind = SourceSeedConfirmed
		confidence = ConfidenceHigh
		priority = 1
	case guardrail && (e.Status == entry.Stable || directSelf):
		// Pure anti-misread guardrails: confirmed if stable or repeated, proposed if single direct statement.
		if e.Status == entry.Stable || e.Count >= 2 || distinctDaysOf(st, e) >= 2 {
			status = entry.PortraitStatusConfirmed
			priority = 1
		} else {
			status = entry.PortraitStatusProposed
			priority = 3
		}
		sourceKind = SourceSelfStatement
		confidence = ConfidenceHigh
	case directSelf && !e.Inferred:
		// Key v0.5 rule: a single high-confidence direct self-statement (AuthDirectSelfStatement)
		// is NOT killed by entry.IsUnreliableOneOff; it enters "proposed" awaiting 1-click confirmation
		// unless corroborated across >=2 sightings/days or explicitly marked durable / SelfFact.
		days := distinctDaysOf(st, e)
		if (e.Status == entry.Stable && (e.Count >= 2 || days >= 2)) || (st.EntrySelfFact(e) && e.Status == entry.Stable) || (slices.Contains(e.Flags, "durable") && e.Status == entry.Stable) {
			status = entry.PortraitStatusConfirmed
			if len(e.Kinds) >= 2 || days >= 2 {
				sourceKind = SourceMultiScene
			} else {
				sourceKind = SourceSelfStatement
			}
			confidence = ConfidenceHigh
			priority = 2
		} else {
			status = entry.PortraitStatusProposed
			sourceKind = SourceSelfStatement
			confidence = ConfidenceHigh
			priority = 3
		}
	default:
		// Non-direct or legacy entries: respect IsUnreliableOneOff and require Stable.
		if entry.IsUnreliableOneOff(e) || e.Status != entry.Stable {
			return PortraitClaim{}, 0, 0, false
		}
		if e.Inferred && e.Count < 2 {
			return PortraitClaim{}, 0, 0, false
		}
		if e.Count >= 2 || st.EntrySelfFact(e) {
			status = entry.PortraitStatusConfirmed
			sourceKind = SourceMultiScene
			confidence = ConfidenceHigh
			priority = 2
		} else {
			status = entry.PortraitStatusProposed
			sourceKind = SourceSelfStatement
			confidence = ConfidenceMedium
			priority = 4
		}
	}

	cats := effectivePortraitCategories(e, text, guardrail)
	dim := classifyDimension(e, text, guardrail, isCogPattern, cats)
	spec, ok := DimSpecOf(dim)
	if !ok {
		return PortraitClaim{}, 0, 0, false
	}

	// Build quotes for provenance expansion, penetrating class/abstract Members.
	quotes := hydrateQuotesForClaim(st, []string{e.ID}, MaxQuotesPerClaim)

	updated := e.Last
	if updated == "" {
		updated = e.Updated
	}

	cl := PortraitClaim{
		ID:              ClaimID(dim, text),
		Dimension:       dim,
		Text:            clipRunesSentence(text, 180),
		Status:          status,
		SourceKind:      sourceKind,
		Confidence:      confidence,
		GuardrailExempt: spec.Group == GroupGuardrails,
		Categories:      cats,
		OriginSpace:     e.OriginSpace,
		EvidenceIDs:     []string{e.ID},
		Subjects:        collectSubjects(e, dim),
		Quotes:          quotes,
		UserEdit:        e.User,
		UpdatedAt:       updated,
		LedgerRef:       strings.TrimSpace(e.LedgerRef),
	}
	enforceClaimInvariantsWithOrigin(&cl, spec, preserveOrigin)
	weight := max(e.Count, 1)*10 + len(e.Kinds)*5
	if e.Pinned {
		weight += 500
	}
	return cl, priority, weight, true
}

func claimFromLedgerItem(st *store.State, lr entry.ResidentLedgerItem, lang string) (PortraitClaim, int, int, bool) {
	return claimFromLedgerItemWithOrigin(st, lr, lang, false)
}

func claimFromLedgerItemWithOrigin(st *store.State, lr entry.ResidentLedgerItem, lang string, preserveOrigin bool) (PortraitClaim, int, int, bool) {
	if lr.Status == entry.LedgerStatusDemoted || lr.Status == entry.LedgerStatusRetired {
		return PortraitClaim{}, 0, 0, false
	}
	// Tier 1 recall-only proposed rules stay in memory.entries on-demand recall
	// and never sync into portrait.json unless they qualify for the Band 0 hot slot.
	if lr.Status == entry.LedgerStatusProposed && lr.VisibilityTier == 1 && !lr.HotSlotEligible {
		return PortraitClaim{}, 0, 0, false
	}
	text := cleanLine(lr.EffectiveText())
	if text == "" {
		return PortraitClaim{}, 0, 0, false
	}
	if !lr.UserEdited && norm.HasScriptContamination(text, lang) {
		return PortraitClaim{}, 0, 0, false
	}

	var dim string
	switch lr.Kind {
	case entry.LedgerKindGuardrail:
		dim = entry.PortraitDimGuardrails
	case entry.LedgerKindCognitivePattern:
		if len(lr.Categories) > 0 || looksLikeOpsOrCollabRule(text) {
			return PortraitClaim{}, 0, 0, false
		}
		dim = entry.PortraitDimCommunicationCognition
	default:
		// Ordinary collaboration rules ("rule") stay in ledger-state.json, never in portrait.json.
		return PortraitClaim{}, 0, 0, false
	}

	status := entry.PortraitStatusConfirmed
	confidence := ConfidenceHigh
	priority := 1
	if lr.Status == entry.LedgerStatusProposed {
		status = entry.PortraitStatusProposed
		confidence = ConfidenceMedium
		priority = 3
	}
	spec, _ := DimSpecOf(dim)
	evIDs := slices.Clone(lr.CoveredIDs)
	if lr.ID != "" && !slices.Contains(evIDs, lr.ID) {
		evIDs = append([]string{lr.ID}, evIDs...)
	}
	quotes := hydrateQuotesForClaim(st, evIDs, MaxQuotesPerClaim)
	cl := PortraitClaim{
		ID:              ClaimID(dim, text),
		Dimension:       dim,
		Text:            clipRunesSentence(text, 180),
		Status:          status,
		SourceKind:      SourceLedgerSynced,
		Confidence:      confidence,
		GuardrailExempt: dim == entry.PortraitDimGuardrails,
		EvidenceIDs:     evIDs,
		Subjects:        slices.Clone(lr.Subjects),
		Quotes:          quotes,
		UpdatedAt:       lr.LastEvidenceAt,
		LedgerRef:       strings.TrimSpace(lr.ID),
	}
	if preserveOrigin && dim == entry.PortraitDimGuardrails {
		cl.OriginSpace = lr.OriginSpace // on only: a guardrail keeps the space it was said in
	}
	if lr.UserEdited {
		cl.SourceKind = SourceUserEdited
		cl.UserEdit = &entry.UserEdit{Text: text, At: lr.LastEvidenceAt}
	}
	enforceClaimInvariantsWithOrigin(&cl, spec, preserveOrigin)
	weight := max(lr.EvidenceCount, 1)*10 + lr.ViolationCount*15
	if lr.Status == entry.LedgerStatusHard {
		weight += 200
	}
	return cl, priority, weight, true
}

func classifyDimension(e *entry.Entry, text string, guardrail, isCogPattern bool, cats []string) string {
	// 1. Pinned anti-misread guardrails always take guardrails.
	if guardrail {
		return entry.PortraitDimGuardrails
	}
	// 2. Sensitive categories strictly route into the 4 controlled private dimensions (never general dims).
	if len(cats) > 0 {
		switch {
		case slices.Contains(cats, entry.CatHealth):
			return entry.PortraitDimHealthLifestyle
		case slices.Contains(cats, entry.CatFinance), slices.Contains(cats, entry.CatLegalID):
			return entry.PortraitDimFinanceLegal
		case slices.Contains(cats, entry.CatRelationships):
			return entry.PortraitDimRelationshipsFamily
		case slices.Contains(cats, entry.CatEmotion):
			return entry.PortraitDimEmotionStress
		}
	}
	// 3. Explicit dimension hint on Seed or Entry.Type.
	if e.Seed != nil && IsGeneralDim(e.Seed.Category) {
		return strings.ToLower(strings.TrimSpace(e.Seed.Category))
	}
	t := strings.ToLower(strings.TrimSpace(e.Type))
	if IsGeneralDim(t) {
		return t
	}
	if isCogPattern {
		return entry.PortraitDimCommunicationCognition
	}

	// 4. Structured type / leverage dimension signals.
	switch t {
	case "role", "responsibility", "situation", "current_work", "current_focus", "goal", "background", "identity", "stage",
		"角色", "职位", "职责", "处境", "在做的事", "目标", "背景", "转型":
		return entry.PortraitDimIdentityStage
	case "value", "values", "belief", "beliefs", "priority", "tradeoff", "价值观", "信念", "取舍":
		return entry.PortraitDimValuesBeliefs
	case "decision", "thinking", "judgement", "mental_model", "思维", "决策", "判断":
		return entry.PortraitDimThinkingDecision
	case "communication", "cognition", "expression", "沟通", "认知", "表达":
		return entry.PortraitDimCommunicationCognition
	case "interest", "interests", "hobby", "hobbies", "lifestyle", "non_work", "兴趣", "爱好", "非工作":
		return entry.PortraitDimNonWorkInterests
	}
	if e.Leverage != nil {
		switch strings.ToLower(strings.TrimSpace(e.Leverage.Dimension)) {
		case "communication", "attention", "reaction":
			return entry.PortraitDimCommunicationCognition
		case "decision", "thinking":
			return entry.PortraitDimThinkingDecision
		}
	}
	if e.Facet == entry.Judgement {
		if valuesBeliefsRe.MatchString(text) {
			return entry.PortraitDimValuesBeliefs
		}
		return entry.PortraitDimThinkingDecision
	}

	// 5. Textual keyword classification across the 5 general dimensions.
	switch {
	case nonWorkInterestsRe.MatchString(text) || e.Domain == entry.Life:
		if valuesBeliefsRe.MatchString(text) && !nonWorkInterestsRe.MatchString(text) {
			return entry.PortraitDimValuesBeliefs
		}
		return entry.PortraitDimNonWorkInterests
	case valuesBeliefsRe.MatchString(text):
		return entry.PortraitDimValuesBeliefs
	case thinkingDecisionRe.MatchString(text):
		return entry.PortraitDimThinkingDecision
	case commCognitionRe.MatchString(text):
		return entry.PortraitDimCommunicationCognition
	case identityStageRe.MatchString(text):
		return entry.PortraitDimIdentityStage
	default:
		return entry.PortraitDimIdentityStage
	}
}

func collectSubjects(e *entry.Entry, dim string) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		for _, p := range []string{"project:", "person:", "system:", "object:"} {
			s = strings.TrimPrefix(s, p)
		}
		s = strings.TrimSpace(s)
		if s == "" || len(out) >= 8 || slices.Contains(out, s) {
			return
		}
		out = append(out, clipRunes(s, 36))
	}
	if e != nil {
		add(e.Object)
		for _, sc := range e.Scopes {
			if sc.Kind != entry.ScopeGlobal {
				add(sc.Name)
			}
		}
	}
	if spec, ok := DimSpecOf(dim); ok {
		add(spec.TitleZH)
	}
	return out
}

func buildSectionSummary(sec *DimensionSection, zh bool) string {
	var parts []string
	for _, cl := range sec.Claims {
		if cl.Status != entry.PortraitStatusConfirmed {
			continue
		}
		t := strings.TrimRight(cl.Shown(), "。.;；")
		if t != "" {
			parts = append(parts, t)
		}
		if len(parts) >= 3 {
			break
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if zh {
		return strings.Join(parts, "；") + "。"
	}
	return strings.Join(parts, "; ") + "."
}

// buildDeterministicBio builds a 3–5 sentence "who I am" overview and sentence-level claim bindings strictly from
// confirmed claims in the 5 general dimensions (never sensitive dims, proposed/rejected claims, or ops/collab rules).
func buildDeterministicBio(p *Portrait, zh bool) (string, []BioSentence) {
	var sentences []string
	var bound []BioSentence
	for _, dim := range GeneralDims {
		sec, ok := p.Section(dim)
		if !ok {
			continue
		}
		var picked []string
		var pickedIDs []string
		for _, cl := range sec.Claims {
			if cl.Status != entry.PortraitStatusConfirmed || len(cl.Categories) > 0 {
				continue
			}
			txt := strings.TrimRight(cl.Shown(), "。.;；")
			if txt == "" || looksLikeOpsOrCollabRule(txt) {
				continue
			}
			picked = append(picked, txt)
			if cl.ID != "" {
				pickedIDs = append(pickedIDs, cl.ID)
			}
			if len(picked) >= 2 {
				break
			}
		}
		if len(picked) == 0 {
			continue
		}
		var sent string
		if zh {
			sent = strings.Join(picked, "，") + "。"
		} else {
			sent = strings.Join(picked, "; ") + "."
		}
		sentences = append(sentences, sent)
		bound = append(bound, BioSentence{Text: sent, ClaimIDs: pickedIDs})
		if len(sentences) >= 5 {
			break
		}
	}
	if len(sentences) == 0 {
		return "", nil
	}
	if zh {
		return strings.Join(sentences, ""), bound
	}
	return strings.Join(sentences, " "), bound
}

// buildDeterministicBioOverview retains the text-only helper for callers needing only the concatenated overview.
func buildDeterministicBioOverview(p *Portrait, zh bool) string {
	ov, _ := buildDeterministicBio(p, zh)
	return ov
}

func computeBasisHash(lang string, claims []PortraitClaim, tombstones []entry.LineageTombstone) string {
	sorted := slices.Clone(claims)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	h := sha1.New()
	fmt.Fprintf(h, "v%d|%s\n", CurrentVersion, lang)
	for _, cl := range sorted {
		fmt.Fprintf(h, "%s|%s|%s|%v|%s|%s\n", cl.ID, cl.Dimension, cl.Status, cl.GuardrailExempt, strings.Join(cl.Categories, ","), cl.Shown())
	}
	if len(tombstones) > 0 {
		tsKeys := make([]string, 0, len(tombstones))
		for _, ts := range tombstones {
			c := canonicalTombstone(ts)
			tsKeys = append(tsKeys, fmt.Sprintf("ts:%s|%s|%s", c.LedgerRef, strings.Join(c.EvidenceIDs, ","), c.TextFingerprint))
		}
		sort.Strings(tsKeys)
		for _, k := range tsKeys {
			fmt.Fprintln(h, k)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func isChinese(lang string) bool {
	l := strings.ToLower(strings.TrimSpace(lang))
	return l == "" || strings.HasPrefix(l, "zh")
}

func cleanLine(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	return s
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

func clipRunesSentence(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	minCut := n / 2
	for i := n - 1; i >= minCut; i-- {
		switch r[i] {
		case '。', '！', '？', '；', '.', '!', '?':
			return strings.TrimSpace(string(r[:i+1]))
		}
	}
	return string(r[:n]) + "…"
}

// EntryMayClaim reports whether a portrait build in lang would take a claim from e: the cold tier keeps such entries
// hot, so a portrait refreshed from the hot tier alone sees every claim the full state would give it.
func EntryMayClaim(st *store.State, e *entry.Entry, lang string) bool {
	_, _, _, ok := claimFromEntry(st, e, lang)
	return ok
}
