package memsrc

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// candidateCoverageKey holds the pre-normalized lineage keys and lazily built
// coverText for one Candidate so repeated coverage queries avoid recomputing
// candidateLineageIDs, normalizeBaseLineageIDs, or bigram sets.
type candidateCoverageKey struct {
	id              string
	ledgerRef       string
	baseID          string
	baseLedgerRef   string
	covIDs          []string
	lineageIDs      []string
	isGuardrail     bool
	usesFullLineage bool
	text            string
	ct              *coverText
}

func buildCandidateLineageIDs(baseID, baseLedgerRef string, covIDs, evidenceIDs []string) []string {
	total := 2 + len(covIDs) + len(evidenceIDs)
	out := make([]string, 0, total)
	if total <= 8 {
		add := func(b string) {
			if b != "" && !slices.Contains(out, b) {
				out = append(out, b)
			}
		}
		add(baseID)
		add(baseLedgerRef)
		for _, id := range covIDs {
			add(id)
		}
		for _, raw := range evidenceIDs {
			add(baseLineageID(raw))
		}
		return out
	}
	seen := make(map[string]struct{}, total)
	add := func(b string) {
		if b == "" {
			return
		}
		if _, dup := seen[b]; dup {
			return
		}
		seen[b] = struct{}{}
		out = append(out, b)
	}
	add(baseID)
	add(baseLedgerRef)
	for _, id := range covIDs {
		add(id)
	}
	for _, raw := range evidenceIDs {
		add(baseLineageID(raw))
	}
	return out
}

func newCandidateCoverageKey(c Candidate) candidateCoverageKey {
	isGuardrail := c.Bucket == BucketGuardrail || c.GuardrailExempt
	isPortrait := strings.HasPrefix(c.ID, "pt-") || c.TraceKind == TraceKindPortraitClaim
	isL0 := !c.L1 && !c.FromLedger
	var baseID, baseLedgerRef string
	if c.ID != "" {
		baseID = baseLineageID(c.ID)
	}
	if c.LedgerRef != "" {
		baseLedgerRef = baseLineageID(c.LedgerRef)
	}
	var covIDs []string
	if len(c.CoveredIDs) > 0 {
		covIDs = normalizeBaseLineageIDs(c.CoveredIDs)
	}
	lineageIDs := buildCandidateLineageIDs(baseID, baseLedgerRef, covIDs, c.EvidenceIDs)
	return candidateCoverageKey{
		id:              c.ID,
		ledgerRef:       c.LedgerRef,
		baseID:          baseID,
		baseLedgerRef:   baseLedgerRef,
		covIDs:          covIDs,
		lineageIDs:      lineageIDs,
		isGuardrail:     isGuardrail,
		usesFullLineage: isGuardrail || isPortrait || isL0,
		text:            c.Text,
	}
}

type standingCoverageItem struct {
	id   string
	text *coverText
}

// standingCoverageIndex incrementally indexes chosen standing candidates across
// every identity and lineage dimension checked by sharesStandingIdentity,
// sharesCoverageLineage, and coveredByStanding, reducing O(C * S * L^2) linear
// scans to O((C + S) * L) while preserving exact first-match index ordering.
type standingCoverageIndex struct {
	items               []standingCoverageItem
	byRawIDOrLedgerRef  map[string]int
	byBaseIDOrLedgerRef map[string]int
	byCoveredBaseID     map[string]int
	guardrailByLineage  map[string]int
	allByLineage        map[string]int
	hasEmptyID          bool
	rawItems            []Candidate
}

func newStandingCoverageIndex(capHint int) *standingCoverageIndex {
	if capHint < 0 {
		capHint = 0
	}
	return &standingCoverageIndex{
		items: make([]standingCoverageItem, 0, capHint),
	}
}

func newStandingCoverageIndexFromSlice(chosen []Candidate) *standingCoverageIndex {
	idx := newStandingCoverageIndex(len(chosen))
	for _, c := range chosen {
		idx.add(c)
	}
	return idx
}

func recordFirstIndex(m *map[string]int, key string, idx int) {
	if key == "" {
		return
	}
	if *m == nil {
		*m = make(map[string]int, 16)
	}
	if _, exists := (*m)[key]; !exists {
		(*m)[key] = idx
	}
}

func (s *standingCoverageIndex) add(c Candidate) {
	ck := newCandidateCoverageKey(c)
	s.addWithKey(c, &ck)
}

func (s *standingCoverageIndex) addWithKey(c Candidate, ck *candidateCoverageKey) {
	idx := len(s.items)
	s.items = append(s.items, standingCoverageItem{
		id:   c.ID,
		text: chosenCoverText(c.Text),
	})
	s.rawItems = append(s.rawItems, c)
	if c.ID == "" {
		s.hasEmptyID = true
	}
	recordFirstIndex(&s.byRawIDOrLedgerRef, ck.id, idx)
	recordFirstIndex(&s.byRawIDOrLedgerRef, ck.ledgerRef, idx)
	recordFirstIndex(&s.byBaseIDOrLedgerRef, ck.baseID, idx)
	recordFirstIndex(&s.byBaseIDOrLedgerRef, ck.baseLedgerRef, idx)
	for _, cid := range ck.covIDs {
		recordFirstIndex(&s.byCoveredBaseID, cid, idx)
	}
	for _, lid := range ck.lineageIDs {
		recordFirstIndex(&s.allByLineage, lid, idx)
	}
	if ck.isGuardrail {
		for _, lid := range ck.lineageIDs {
			recordFirstIndex(&s.guardrailByLineage, lid, idx)
		}
	}
}

func (s *standingCoverageIndex) len() int {
	if s == nil {
		return 0
	}
	return len(s.items)
}

func (s *standingCoverageIndex) firstIdentityIndex(ck *candidateCoverageKey) int {
	n := len(s.items)
	if n == 0 {
		return 0
	}
	best := n
	if ck.id != "" {
		if idx, ok := s.byRawIDOrLedgerRef[ck.id]; ok && idx < best {
			best = idx
			if best == 0 {
				return 0
			}
		}
	}
	if ck.ledgerRef != "" {
		if idx, ok := s.byRawIDOrLedgerRef[ck.ledgerRef]; ok && idx < best {
			best = idx
			if best == 0 {
				return 0
			}
		}
	}
	if len(ck.covIDs) > 0 && len(s.byBaseIDOrLedgerRef) > 0 {
		for _, cid := range ck.covIDs {
			if idx, ok := s.byBaseIDOrLedgerRef[cid]; ok && idx < best {
				best = idx
				if best == 0 {
					return 0
				}
			}
		}
	}
	if len(s.byCoveredBaseID) > 0 {
		if ck.baseID != "" {
			if idx, ok := s.byCoveredBaseID[ck.baseID]; ok && idx < best {
				best = idx
				if best == 0 {
					return 0
				}
			}
		}
		if ck.baseLedgerRef != "" {
			if idx, ok := s.byCoveredBaseID[ck.baseLedgerRef]; ok && idx < best {
				best = idx
				if best == 0 {
					return 0
				}
			}
		}
	}
	if ck.isGuardrail && len(s.guardrailByLineage) > 0 {
		for _, lid := range ck.lineageIDs {
			if idx, ok := s.guardrailByLineage[lid]; ok && idx < best {
				best = idx
				if best == 0 {
					return 0
				}
			}
		}
	}
	return best
}

func (s *standingCoverageIndex) firstCoverageLineageIndex(ck *candidateCoverageKey) int {
	best := s.firstIdentityIndex(ck)
	if best == 0 || !ck.usesFullLineage || len(s.allByLineage) == 0 {
		return best
	}
	for _, lid := range ck.lineageIDs {
		if idx, ok := s.allByLineage[lid]; ok && idx < best {
			best = idx
			if best == 0 {
				return 0
			}
		}
	}
	return best
}

func (s *standingCoverageIndex) sharesIdentity(c Candidate) bool {
	if s == nil || len(s.items) == 0 {
		return false
	}
	ck := newCandidateCoverageKey(c)
	return s.firstIdentityIndex(&ck) < len(s.items)
}

func (s *standingCoverageIndex) firstIdentityMatch(c Candidate) (string, bool) {
	if s == nil || len(s.items) == 0 {
		return "", false
	}
	ck := newCandidateCoverageKey(c)
	idx := s.firstIdentityIndex(&ck)
	if idx >= len(s.items) {
		return "", false
	}
	return s.items[idx].id, true
}

func (s *standingCoverageIndex) identityCoverIDWithKey(c Candidate, ck *candidateCoverageKey) (string, bool) {
	if s == nil || len(s.items) == 0 {
		return "", false
	}
	if !s.hasEmptyID {
		idx := s.firstIdentityIndex(ck)
		if idx < len(s.items) {
			return s.items[idx].id, true
		}
		return "", false
	}
	for _, h := range s.rawItems {
		if h.ID != "" && sharesStandingIdentity(c, h) {
			return h.ID, true
		}
	}
	return "", false
}

func (s *standingCoverageIndex) coveredBy(c Candidate) (bool, string) {
	if s == nil || len(s.items) == 0 {
		return false, ""
	}
	ck := newCandidateCoverageKey(c)
	return s.coveredByWithKey(&ck)
}

func (s *standingCoverageIndex) coveredByWithKey(ck *candidateCoverageKey) (bool, string) {
	if s == nil || len(s.items) == 0 {
		return false, ""
	}
	lineageIdx := s.firstCoverageLineageIndex(ck)
	if lineageIdx == 0 {
		return true, s.items[0].id
	}
	if ck.ct == nil {
		ck.ct = newCoverText(ck.text)
	}
	tc := ck.ct
	if tc.stripped != "" {
		tcCanon := tc.coreSet.Canon()
		tcCanonLong := utf8.RuneCountInString(tcCanon) >= 4
		for i := 0; i < lineageIdx; i++ {
			tx := s.items[i].text
			if norm.JaccardSets(tx.strippedSet, tc.strippedSet) >= sameRule {
				return true, s.items[i].id
			}
			if norm.JaccardSets(tx.coreSet, tc.coreSet) >= sameRule {
				return true, s.items[i].id
			}
			if norm.SharedSets(tx.coreSet, tc.coreSet) >= sameCoverageShared &&
				norm.OverlapSets(tx.coreSet, tc.coreSet) >= sameCoverageOverlap {
				return true, s.items[i].id
			}
			if tcCanonLong && strings.Contains(tx.coreSet.Canon(), tcCanon) {
				return true, s.items[i].id
			}
		}
	}
	if lineageIdx < len(s.items) {
		return true, s.items[lineageIdx].id
	}
	return false, ""
}
