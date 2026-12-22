package memsrc

import (
	"log"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Evidence-based budget-yield tiers for StandingProfileApplicability:
//   - YieldTierPrimarilyElsewhere (evicted first within an importance class):
//     entries whose reading is positively limited to subordinate places
//     (projects, non-main spaces, or tasks) or another system; those places'
//     own sessions carry them every turn, and yielding from the main standing
//     list keeps them in entity recall.
//   - YieldTierNoEvidenceHere (evicted second within an importance class):
//     entries with unstated place reach and no provenance at the current
//     system root (within this tier, external-system origins yield before
//     same-system / unlocated origins).
//   - YieldTierEvidenceHere (evicted last within an importance class): entries
//     with evidence that they hold here (unlimited reach, limited reach
//     covering the current system root, or unstated reach with main-conversation
//     provenance).
const (
	YieldTierPrimarilyElsewhere = "primarily_elsewhere"
	YieldTierNoEvidenceHere     = "no_evidence_here"
	YieldTierEvidenceHere       = "evidence_here"

	// ApplicabilityGuardrailPrimaryShare / ApplicabilityBasicProfilePrimaryShare
	// cap non-pinned guardrails and BasicIdentity profile entries during the
	// primary allocation pass so neither lane can crowd out Band 0 hot slots,
	// regular contracts, principles, or core profile. Unused budget after all
	// other lanes still spills back to deferred primary items in priority order.
	ApplicabilityGuardrailPrimaryShare    = 0.18
	ApplicabilityGuardrailMaxBytes        = 5400
	ApplicabilityGuardrailMaxCount16K     = 16
	ApplicabilityGuardrailMaxCountMid     = 12
	ApplicabilityGuardrailMaxCount4K      = 8
	ApplicabilityBasicProfilePrimaryShare = 0.22
	ApplicabilityBasicProfileMaxBytes     = 6600
	ApplicabilityBasicProfileMaxCount16K  = 28
	ApplicabilityBasicProfileMaxCountMid  = 16
	ApplicabilityBasicProfileMaxCount4K   = 8

	// Protected floors for evidence_here (tier 3) principles and core portrait
	// profile entries at >= 12 KB budgets so no single high-volume lane
	// starves them out while non-core profile and lower-tier items preserve
	// standard importance/tier yield order.
	ApplicabilityPrincipleFloorShare = 0.12
	ApplicabilityPrincipleFloorMax   = 3600
	ApplicabilityProfileFloorShare   = 0.14
	ApplicabilityProfileFloorMax     = 4200

	// hotSlotSemanticDedupThreshold requires high bigram overlap alongside
	// identical numeric signatures and compatible rule polarity before folding
	// a Band 0 candidate as a semantic duplicate.
	hotSlotSemanticDedupThreshold = 0.65

	// Bounded tail-packing parameters for Step 2/Step 3: when an oversized
	// candidate does not fit mainRem, skip it and keep probing subsequent
	// smaller candidates within the same importance class in retention order
	// instead of stopping the band early, while capping consecutive skips so
	// deep lower-tier entries are not pulled across a wide overflow tail.
	applicabilityMinTailBytes = 32
	applicabilityMaxTailSkips = 32
)

func applicabilityGuardrailPrimaryLimits(budget int) (maxBytes, maxCount int) {
	maxBytes = min(int(float64(budget)*ApplicabilityGuardrailPrimaryShare), ApplicabilityGuardrailMaxBytes)
	switch {
	case budget >= BudgetTier12K:
		return maxBytes, ApplicabilityGuardrailMaxCount16K
	case budget > BudgetTier4K:
		return maxBytes, ApplicabilityGuardrailMaxCountMid
	default:
		return maxBytes, ApplicabilityGuardrailMaxCount4K
	}
}

func applicabilityBasicProfilePrimaryLimits(budget int) (maxBytes, maxCount int) {
	maxBytes = min(int(float64(budget)*ApplicabilityBasicProfilePrimaryShare), ApplicabilityBasicProfileMaxBytes)
	switch {
	case budget >= BudgetTier12K:
		return maxBytes, ApplicabilityBasicProfileMaxCount16K
	case budget > BudgetTier4K:
		return maxBytes, ApplicabilityBasicProfileMaxCountMid
	default:
		return maxBytes, ApplicabilityBasicProfileMaxCount4K
	}
}

var englishNumberWords = map[string]string{
	"zero": "0", "one": "1", "once": "1", "two": "2", "twice": "2",
	"three": "3", "four": "4", "five": "5", "six": "6", "seven": "7",
	"eight": "8", "nine": "9", "ten": "10", "eleven": "11", "twelve": "12",
	"thirteen": "13", "fourteen": "14", "fifteen": "15", "sixteen": "16",
	"seventeen": "17", "eighteen": "18", "nineteen": "19", "twenty": "20",
	"thirty": "30", "forty": "40", "fifty": "50", "sixty": "60",
	"seventy": "70", "eighty": "80", "ninety": "90", "hundred": "100",
	"thousand": "1000",
}

func isChineseNumeralRune(r rune) bool {
	switch r {
	case '零', '〇', '一', '二', '两', '三', '四', '五', '六', '七', '八', '九', '十', '百', '千', '万', '亿':
		return true
	}
	return false
}

// numericSignature extracts ordered numeric tokens (ASCII digits, Chinese
// numerals, and English number words) so Band 0 semantic deduplication never
// merges rules that differ in explicit counts, limits, or thresholds.
func numericSignature(s string) string {
	var parts []string
	var cur strings.Builder
	flushCur := func() {
		if cur.Len() > 0 {
			parts = append(parts, cur.String())
			cur.Reset()
		}
	}
	var word strings.Builder
	flushWord := func() {
		if word.Len() > 0 {
			if n, ok := englishNumberWords[strings.ToLower(word.String())]; ok {
				parts = append(parts, n)
			}
			word.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			flushWord()
			cur.WriteRune(r)
		case isChineseNumeralRune(r):
			flushWord()
			cur.WriteRune(r)
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			flushCur()
			word.WriteRune(r)
		default:
			flushCur()
			flushWord()
		}
	}
	flushCur()
	flushWord()
	return strings.Join(parts, ",")
}

var hotSlotProhibitiveTokens = map[string]bool{
	"never": true, "forbid": true, "forbids": true, "forbidden": true,
	"forbidding": true, "prohibit": true, "prohibits": true,
	"prohibited": true, "prohibiting": true, "cannot": true,
	"avoid": true, "ban": true, "banned": true, "refuse": true,
}

func hotSlotHasProhibitiveCue(text string) bool {
	t := StripStandingTag(text)
	if strings.ContainsAny(t, "\u2018\u2019") {
		t = strings.ReplaceAll(t, "\u2019", "'")
		t = strings.ReplaceAll(t, "\u2018", "'")
	}
	start := -1
	for i := 0; i <= len(t); i++ {
		var b byte
		if i < len(t) {
			b = t[i]
		}
		isWord := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '\''
		if isWord {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			tok := strings.Trim(strings.ToLower(t[start:i]), "'")
			if hotSlotProhibitiveTokens[tok] || (len(tok) >= 4 && strings.HasSuffix(tok, "n't")) {
				return true
			}
			start = -1
		}
	}
	lower := strings.ToLower(t)
	for _, kw := range []string{"do not ", "must not ", "should not "} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	for _, kw := range []string{"禁止", "严禁", "不得", "不要", "不许", "不可", "不能", "切勿", "请勿", "勿在", "勿用", "勿将", "勿把", "别再", "千万别", "杜绝", "避免", "严防"} {
		if strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

// hotSlotPolarityCompatible reports whether two Band 0 candidates have
// compatible rule polarity so opposite-polarity long sentences are never merged.
func hotSlotPolarityCompatible(a, b Candidate) bool {
	pa := strings.ToLower(strings.TrimSpace(a.Polarity))
	pb := strings.ToLower(strings.TrimSpace(b.Polarity))
	if pa != "" && pb != "" && pa != pb {
		return false
	}
	return hotSlotHasProhibitiveCue(a.Text) == hotSlotHasProhibitiveCue(b.Text)
}

// applicabilityHotSlotDuplicate deduplicates Band 0 candidates by canonical
// wording and direct rule identity / CoveredIDs absorption (sharesStandingIdentity),
// without conflating distinct rules that merely cite a shared EvidenceID.
func applicabilityHotSlotDuplicate(c Candidate, chosen []Candidate) (priorID string, duplicate bool) {
	if len(chosen) == 0 {
		return "", false
	}
	canonical := norm.Q(StripStandingTag(c.Text))
	for _, prior := range chosen {
		if canonical != "" && canonical == norm.Q(StripStandingTag(prior.Text)) {
			return prior.ID, true
		}
		if !c.Pinned && sharesStandingIdentity(c, prior) {
			return prior.ID, true
		}
	}
	return "", false
}

// hotSlotRetentionLess orders Band 0 hot-slot candidates recency-first within
// an importance class so a newer correction supersedes an older duplicate.
func hotSlotRetentionLess(a, b applicabilityRanked) bool {
	ca, cb := standingImportanceClass(a.cand), standingImportanceClass(b.cand)
	if ca != cb {
		return ca > cb
	}
	if a.cand.Last != b.cand.Last {
		return a.cand.Last > b.cand.Last
	}
	if a.tier != b.tier {
		return a.tier > b.tier
	}
	if a.subtier != b.subtier {
		return a.subtier > b.subtier
	}
	if isCorePortraitProfile(a.cand) && isCorePortraitProfile(b.cand) {
		if a.dimOrd != b.dimOrd {
			return a.dimOrd < b.dimOrd
		}
		da, db := generalStandingPortraitDimOrder(a.cand.Dimension), generalStandingPortraitDimOrder(b.cand.Dimension)
		if da != db {
			return da < db
		}
	}
	if a.cand.Score != b.cand.Score {
		return a.cand.Score > b.cand.Score
	}
	if a.cand.Days != b.cand.Days {
		return a.cand.Days > b.cand.Days
	}
	return a.cand.ID < b.cand.ID
}

// StandingYieldStats counts how many eligible candidates were yielded from the
// per-turn standing list to stay within the byte ceiling, broken down by
// evidence tier. Yielded entries remain in non-standing recall with their
// subjects intact. All fields are text-free (counts and sorted unique IDs only).
type StandingYieldStats struct {
	PrimarilyElsewhere   int                 `json:"primarily_elsewhere"`
	NoEvidenceHere       int                 `json:"no_evidence_here"`
	EvidenceHere         int                 `json:"evidence_here"`
	YieldedIDsByTier     map[string][]string `json:"yielded_ids_by_tier,omitempty"`
	HardYielded          int                 `json:"hard_yielded"`
	ConfirmedHardYielded int                 `json:"confirmed_hard_yielded"`
	AutoHardYielded      int                 `json:"auto_hard_yielded"`
	WireNoSend           int                 `json:"wire_no_send,omitempty"`
	UsedBytes            int                 `json:"used_bytes"`
}

// Total returns the total number of candidates yielded due to the byte budget.
func (s StandingYieldStats) Total() int {
	return s.PrimarilyElsewhere + s.NoEvidenceHere + s.EvidenceHere
}

// Clone returns a deep copy of s (nil when s is nil).
func (s *StandingYieldStats) Clone() *StandingYieldStats {
	if s == nil {
		return nil
	}
	cp := *s
	if s.YieldedIDsByTier != nil {
		cp.YieldedIDsByTier = make(map[string][]string, len(s.YieldedIDsByTier))
		for k, ids := range s.YieldedIDsByTier {
			if ids != nil {
				cp.YieldedIDsByTier[k] = append([]string(nil), ids...)
			} else {
				cp.YieldedIDsByTier[k] = nil
			}
		}
	}
	return &cp
}

func (s *StandingYieldStats) record(tierKey, id string, confirmedHard, autoHard bool) {
	if s == nil {
		return
	}
	switch tierKey {
	case YieldTierPrimarilyElsewhere:
		s.PrimarilyElsewhere++
	case YieldTierNoEvidenceHere:
		s.NoEvidenceHere++
	case YieldTierEvidenceHere:
		s.EvidenceHere++
	}
	if confirmedHard {
		s.HardYielded++
		s.ConfirmedHardYielded++
	} else if autoHard {
		s.HardYielded++
		s.AutoHardYielded++
	}
	if id != "" {
		if s.YieldedIDsByTier == nil {
			s.YieldedIDsByTier = make(map[string][]string)
		}
		s.YieldedIDsByTier[tierKey] = append(s.YieldedIDsByTier[tierKey], id)
	}
}

func (s *StandingYieldStats) finalize() {
	if s == nil || len(s.YieldedIDsByTier) == 0 {
		return
	}
	for k, ids := range s.YieldedIDsByTier {
		sort.Strings(ids)
		s.YieldedIDsByTier[k] = slices.Compact(ids)
	}
}

// StandingWireBytes measures the exact byte budget consumed by cands when the
// hub renders each standing line with its bullet prefix and newline overhead.
func StandingWireBytes(cands []Candidate) int {
	total := 0
	for _, c := range cands {
		total += len(c.Text) + residentOverhead
	}
	return total
}

// effectiveStandingProfile extracts the canonical standing profile requested by
// opts, accepting either StandingProfile or the legacy AllocMode carrier field.
func effectiveStandingProfile(opts ResidentOptions) string {
	if p := NormalizeStandingProfile(opts.StandingProfile); p != StandingProfileLegacy {
		return p
	}
	return NormalizeStandingProfile(opts.AllocMode)
}

type applicabilityRanked struct {
	cand    Candidate
	ck      candidateCoverageKey
	tier    int    // 3=evidence_here (keep longest), 2=no_evidence_here, 1=primarily_elsewhere (evict first)
	subtier int    // within tier 2: 1=same-system/unlocated (keep longer), 0=other-system (evict earlier)
	dimOrd  int    // round-robin ordinal across the 5 general non-sensitive portrait dimensions
	tierKey string // YieldTier*
	size    int
}

func isGeneralStandingPortraitDim(dim string) bool {
	switch strings.ToLower(strings.TrimSpace(dim)) {
	case entry.PortraitDimIdentityStage,
		entry.PortraitDimValuesBeliefs,
		entry.PortraitDimThinkingDecision,
		entry.PortraitDimCommunicationCognition,
		entry.PortraitDimNonWorkInterests:
		return true
	}
	return false
}

func generalStandingPortraitDimOrder(dim string) int {
	switch strings.ToLower(strings.TrimSpace(dim)) {
	case entry.PortraitDimIdentityStage:
		return 0
	case entry.PortraitDimValuesBeliefs:
		return 1
	case entry.PortraitDimThinkingDecision:
		return 2
	case entry.PortraitDimCommunicationCognition:
		return 3
	case entry.PortraitDimNonWorkInterests:
		return 4
	default:
		return 5
	}
}

// isCorePortraitProfile reports whether c belongs to the non-sensitive core
// portrait primary band (basic identity or any of the 5 general portrait
// dimensions). Sensitive 4 dimensions are strictly excluded.
func isCorePortraitProfile(c Candidate) bool {
	if c.Bucket != BucketProfile || c.Pinned {
		return false
	}
	if entry.IsSensitivePortraitDim(c.Dimension) {
		return false
	}
	return c.BasicIdentity || isGeneralStandingPortraitDim(c.Dimension)
}

func isConfirmedGuardrail(c Candidate) bool {
	b := c.bucket()
	if b == BucketGuardrail {
		return c.UserOwned || c.SeedConfirmed || c.GuardrailExempt
	}
	// A pinned exempt guardrail can be transported in the hot bucket. Do not
	// promote proposed hot guardrails or unrelated exempt profile boundaries.
	return b == BucketHot && c.Pinned && c.GuardrailExempt
}

// standingImportanceClass ranks long-term authority above transient heat. Confirmed
// guardrails outrank unconfirmed hot observations so a burst of recent entries cannot
// crowd the user's anti-misread boundaries out of the standing budget.
func standingImportanceClass(c Candidate) int {
	b := c.bucket()
	switch {
	case c.Pinned:
		return 6
	case isConfirmedGuardrail(c):
		return 5
	case c.IsAutoHard() && (b != BucketHot || c.FromLedger):
		return 4
	case ((b == BucketContract || b == BucketHot) && (c.UserOwned || c.SeedConfirmed)) || c.BasicIdentity || isCorePortraitProfile(c):
		return 3
	case b == BucketHot:
		return 2
	case b == BucketContract:
		return 2
	case b == BucketPrinciple || b == BucketProfile || b == BucketGuardrail:
		return 1
	default:
		return 0
	}
}

// applicabilityRetentionLess orders non-confirmed-hard candidates in descending
// retention priority:
//  1. standingImportanceClass(c) DESC
//  2. tier DESC (3 > 2 > 1), then subtier DESC (1 > 0)
//  3. Score DESC -> Days DESC -> Last DESC -> ID ASC
func applicabilityRetentionLess(a, b applicabilityRanked) bool {
	ca, cb := standingImportanceClass(a.cand), standingImportanceClass(b.cand)
	if ca != cb {
		return ca > cb
	}
	if a.tier != b.tier {
		return a.tier > b.tier
	}
	if a.subtier != b.subtier {
		return a.subtier > b.subtier
	}
	if isCorePortraitProfile(a.cand) && isCorePortraitProfile(b.cand) {
		if a.dimOrd != b.dimOrd {
			return a.dimOrd < b.dimOrd
		}
		da, db := generalStandingPortraitDimOrder(a.cand.Dimension), generalStandingPortraitDimOrder(b.cand.Dimension)
		if da != db {
			return da < db
		}
	}
	if a.cand.Score != b.cand.Score {
		return a.cand.Score > b.cand.Score
	}
	if a.cand.Days != b.cand.Days {
		return a.cand.Days > b.cand.Days
	}
	if a.cand.Last != b.cand.Last {
		return a.cand.Last > b.cand.Last
	}
	return a.cand.ID < b.cand.ID
}

// applicabilityGlobalDedup enforces the cross-band, cross-source standing
// deduplication invariant across Step 0 / Step 1 / Step 2 / Step 3:
//   - exact canonical text match;
//   - strict standing identity / explicit LedgerRef / CoveredIDs lineage match
//     (never collapsing unrelated guardrails or rules solely on a shared EvidenceID);
//   - numeric-signature, polarity-compatible, and entity/scope-guarded semantic
//     similarity for non-user-sovereign candidates only.
//
// Confirmed-hard ledger rules and pinned candidates are always registered into
// the index and never dropped; UserOwned, SeedConfirmed, and UserEdited
// candidates only fold on exact canonical text or strict lineage identity and
// are never semantically (Jaccard/Overlap/substring) merged.
type applicabilityGlobalDedup struct {
	idx     *standingCoverageIndex
	byCanon map[string]string
	ids     []string
	buckets []string
	numSigs []string
	cands   []Candidate
}

func newApplicabilityGlobalDedup(capHint int) *applicabilityGlobalDedup {
	return &applicabilityGlobalDedup{
		idx:     newStandingCoverageIndex(capHint),
		byCanon: make(map[string]string, max(16, capHint)),
		ids:     make([]string, 0, capHint),
		buckets: make([]string, 0, capHint),
		numSigs: make([]string, 0, capHint),
		cands:   make([]Candidate, 0, capHint),
	}
}

func (d *applicabilityGlobalDedup) add(c Candidate, ck *candidateCoverageKey) {
	if d == nil {
		return
	}
	if ck == nil {
		k := newCandidateCoverageKey(c)
		ck = &k
	}
	d.idx.addWithKey(c, ck)
	if canon := norm.Q(StripStandingTag(c.Text)); canon != "" {
		if _, exists := d.byCanon[canon]; !exists {
			d.byCanon[canon] = c.ID
		}
	}
	d.ids = append(d.ids, c.ID)
	d.buckets = append(d.buckets, c.bucket())
	d.numSigs = append(d.numSigs, numericSignature(c.Text))
	d.cands = append(d.cands, c)
}

func isUserSovereignStanding(c Candidate) bool {
	if c.UserOwned || c.SeedConfirmed || c.UserEdited || c.Pinned {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(c.Origin), "seed_hypothesis") {
		return false
	}
	return c.IsConfirmedHard() || c.ConfirmedBy == "user" || c.ConfirmedBy == "seed"
}

// strictIdentityCoverID checks direct standing identity (exact ID, exact
// LedgerRef) or guarded CoveredIDs <-> baseID/baseLedgerRef linkage without
// matching unrelated guardrails or rules solely because they cite one common
// EvidenceID. Matches coming solely from indirect expanded covIDs never fold
// strictly when the candidate belongs to a different standing bucket or carries
// a distinct non-empty LedgerRef; they fall back to text/entity/polarity dedup.
func (d *applicabilityGlobalDedup) strictIdentityCoverID(c Candidate, ck *candidateCoverageKey) (string, bool) {
	if d == nil || d.idx == nil || d.idx.len() == 0 {
		return "", false
	}
	if ck == nil {
		k := newCandidateCoverageKey(c)
		ck = &k
	}
	s := d.idx
	n := len(s.items)
	best := n
	candBucket := c.bucket()
	allowIndirect := func(idx int) bool {
		if d.buckets[idx] != candBucket {
			return false
		}
		if ck.baseLedgerRef != "" {
			prior := d.cands[idx]
			return ck.baseLedgerRef == baseLineageID(prior.LedgerRef) || ck.baseLedgerRef == baseLineageID(prior.ID)
		}
		return true
	}
	checkMap := func(m map[string]int, key string, direct bool) {
		if key == "" || len(m) == 0 {
			return
		}
		if idx, ok := m[key]; ok && idx < best && (direct || allowIndirect(idx)) {
			best = idx
		}
	}
	checkMap(s.byRawIDOrLedgerRef, ck.id, true)
	checkMap(s.byRawIDOrLedgerRef, ck.ledgerRef, true)
	if len(ck.covIDs) > 0 && len(s.byBaseIDOrLedgerRef) > 0 {
		for _, cid := range ck.covIDs {
			checkMap(s.byBaseIDOrLedgerRef, cid, false)
		}
	}
	checkMap(s.byCoveredBaseID, ck.baseID, !c.L1 && !c.FromLedger)
	checkMap(s.byCoveredBaseID, ck.baseLedgerRef, false)
	if best < n && s.items[best].id != "" {
		return s.items[best].id, true
	}
	return "", false
}

func normalizeStandingScope(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "global" {
		return ""
	}
	return s
}

func candidateProjectScopes(c Candidate) []string {
	var out []string
	add := func(raw string) {
		if ps := ProjectScopeSubject(raw); ps != "" && !slices.Contains(out, ps) {
			out = append(out, ps)
		}
	}
	if sc := normalizeStandingScope(c.Scope); strings.HasPrefix(sc, "project:") {
		add(strings.TrimPrefix(sc, "project:"))
	}
	for _, s := range c.Subjects {
		if isProjectScopeSubject(s) {
			add(s)
		}
	}
	for _, s := range c.AnchorTerms {
		if isProjectScopeSubject(s) {
			add(s)
		}
	}
	sort.Strings(out)
	return out
}

func candidateExplicitEntityAnchors(c Candidate) []string {
	var out []string
	add := func(raw string) {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" || len(s) < 2 {
			return
		}
		if strings.HasPrefix(s, "track:") || strings.HasPrefix(s, "scope:") {
			return
		}
		switch s {
		case "我的画像", "画像", "我是谁", "关于我", "个人", "生活", "life", "portrait",
			"identity", "identity_stage", "values_beliefs", "thinking_decision",
			"communication_cognition", "non_work_interests", "guardrails",
			"防误读", "护栏", "反例", "边界", "身份", "处境", "价值观", "信念",
			"思维风格", "沟通模式", "认知模式", "表达风格", "兴趣", "爱好", "非工作",
			"身份与转型处境", "价值观与信念", "思维与决策风格", "沟通与认知模式", "非工作兴趣与生活侧面", "防误读与沟通边界":
			return
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, s := range c.AnchorTerms {
		add(s)
	}
	if len(out) == 0 && !strings.HasPrefix(c.ID, "pt-") && c.TraceKind != TraceKindPortraitClaim {
		for _, s := range c.Subjects {
			add(s)
		}
	}
	sort.Strings(out)
	return out
}

var semanticEntityStopWords = map[string]bool{
	"the": true, "a": true, "an": true, "to": true, "of": true, "in": true, "on": true, "at": true,
	"for": true, "by": true, "with": true, "from": true, "into": true, "before": true, "after": true,
	"when": true, "during": true, "and": true, "or": true, "as": true, "is": true, "are": true,
	"be": true, "not": true, "never": true, "always": true, "do": true, "does": true, "must": true,
	"should": true, "can": true, "will": true, "all": true, "any": true, "every": true, "each": true,
	"first": true, "only": true, "that": true, "this": true, "it": true, "its": true, "one": true,
	"single": true, "brief": true, "more": true, "most": true, "very": true, "about": true, "over": true,
	"than": true, "avoid": true, "keep": true, "check": true, "run": true, "use": true, "make": true,
}

type textEntitySignature struct {
	brackets    []string
	compounds   []string
	cjkCount    int
	asciiWords  []string
	contentWord []string
}

func extractTextEntitySignature(raw string) textEntitySignature {
	s := StripStandingTag(raw)
	var sig textEntitySignature
	for i := 0; i < len(s); i++ {
		if s[i] == '[' {
			if end := strings.IndexByte(s[i+1:], ']'); end > 0 && end <= 32 {
				tok := strings.ToLower(strings.TrimSpace(s[i : i+1+end+1]))
				if tok != "" && !slices.Contains(sig.brackets, tok) {
					sig.brackets = append(sig.brackets, tok)
				}
				i += end + 1
			}
		}
	}
	sort.Strings(sig.brackets)

	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			sig.cjkCount++
		}
	}

	isWordChar := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_' || b == '/' || b == '.'
	}
	for i := 0; i < len(s); {
		if !isWordChar(s[i]) {
			i++
			continue
		}
		j := i
		hasSep := false
		hasAlpha := false
		for j < len(s) && isWordChar(s[j]) {
			ch := s[j]
			if ch == '-' || ch == '_' || ch == '/' || ch == '.' {
				hasSep = true
			}
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') {
				hasAlpha = true
			}
			j++
		}
		tok := strings.ToLower(strings.Trim(s[i:j], "-_/."))
		i = j
		if !hasAlpha || len(tok) < 2 {
			continue
		}
		if hasSep && strings.ContainsAny(tok, "-_/.") {
			if !slices.Contains(sig.compounds, tok) {
				sig.compounds = append(sig.compounds, tok)
			}
		}
		if !slices.Contains(sig.asciiWords, tok) {
			sig.asciiWords = append(sig.asciiWords, tok)
		}
		if !semanticEntityStopWords[tok] && !slices.Contains(sig.contentWord, tok) {
			sig.contentWord = append(sig.contentWord, tok)
		}
	}
	sort.Strings(sig.compounds)
	sort.Strings(sig.asciiWords)
	sort.Strings(sig.contentWord)
	return sig
}

func stripCommonPrefixSuffixRunes(a, b []rune) (diffA, diffB []rune) {
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	a, b = a[p:], b[p:]
	ia, ib := len(a)-1, len(b)-1
	for ia >= 0 && ib >= 0 && a[ia] == b[ib] {
		ia--
		ib--
	}
	return a[:ia+1], b[:ib+1]
}

func hasCJKRune(rs []rune) bool {
	for _, r := range rs {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	return false
}

// standingSemanticEntityCompatible guards non-lineage semantic deduplication so
// rules targeting different scopes, projects, objects, environments, hosts, or
// concrete entities (in English, mixed CJK+ASCII, or pure Chinese) are never
// silently merged.
func standingSemanticEntityCompatible(a, b Candidate) bool {
	if normalizeStandingScope(a.Scope) != normalizeStandingScope(b.Scope) {
		return false
	}
	pa, pb := candidateProjectScopes(a), candidateProjectScopes(b)
	if (len(pa) > 0 || len(pb) > 0) && !slices.Equal(pa, pb) {
		return false
	}
	// When both sides carry explicit structured entity anchors, differing anchor
	// sets immediately block merging; when only one side carries anchors (or
	// anchors match), fall through to text-level entity guards rather than
	// short-circuiting.
	ea, eb := candidateExplicitEntityAnchors(a), candidateExplicitEntityAnchors(b)
	if len(ea) > 0 && len(eb) > 0 && !slices.Equal(ea, eb) {
		return false
	}
	sa, sb := extractTextEntitySignature(a.Text), extractTextEntitySignature(b.Text)
	if !slices.Equal(sa.brackets, sb.brackets) {
		return false
	}
	if !slices.Equal(sa.compounds, sb.compounds) {
		return false
	}
	// Chinese and mixed CJK+ASCII text guards:
	//   1) embedded ASCII identifiers (staging vs production, repo/host/tool names) must match;
	//   2) after stripping common rune prefix and suffix, mutual non-empty CJK
	//      substitutions (e.g. 果园 vs 葡萄园, 预发 vs 生产, 烤箱 vs 发酵箱, 家里 vs 公司)
	//      denote distinct objects/targets and must not merge.
	if sa.cjkCount >= 2 && sb.cjkCount >= 2 {
		if (len(sa.asciiWords) > 0 || len(sb.asciiWords) > 0) && !slices.Equal(sa.asciiWords, sb.asciiWords) {
			return false
		}
		qa := []rune(norm.Q(StripStandingTag(a.Text)))
		qb := []rune(norm.Q(StripStandingTag(b.Text)))
		diffA, diffB := stripCommonPrefixSuffixRunes(qa, qb)
		if len(diffA) > 0 && len(diffB) > 0 && hasCJKRune(diffA) && hasCJKRune(diffB) {
			return false
		}
	}
	// Pure ASCII/English text: reject mutual concrete-word substitution (e.g.
	// "orchard" vs "vineyard", "staging" vs "production") where both sides
	// carry exclusive non-stopword tokens.
	if sa.cjkCount < 2 && sb.cjkCount < 2 && len(sa.contentWord) > 0 && len(sb.contentWord) > 0 {
		onlyA, onlyB := 0, 0
		for _, w := range sa.contentWord {
			if !slices.Contains(sb.contentWord, w) {
				onlyA++
			}
		}
		for _, w := range sb.contentWord {
			if !slices.Contains(sa.contentWord, w) {
				onlyB++
			}
		}
		if onlyA > 0 && onlyB > 0 {
			return false
		}
	}
	return true
}

func (d *applicabilityGlobalDedup) checkDuplicate(c Candidate, ck *candidateCoverageKey, hotOnly bool) (string, bool) {
	if d == nil || d.idx.len() == 0 || c.IsConfirmedHard() || c.Pinned {
		return "", false
	}
	if c.IsAutoHard() && (c.FromLedger || !c.L1) {
		return d.strictIdentityCoverID(c, ck)
	}
	if canon := norm.Q(StripStandingTag(c.Text)); canon != "" {
		if pid, ok := d.byCanon[canon]; ok {
			return pid, true
		}
	}
	if pid, ok := d.strictIdentityCoverID(c, ck); ok {
		return pid, true
	}
	if hotOnly {
		return "", false
	}
	// User-sovereign candidates (isUserSovereignStanding: UserOwned / SeedConfirmed /
	// UserEdited / Pinned / IsConfirmedHard / confirmed_by user|seed) only
	// fold on exact canonical text or strict lineage identity — never via
	// bigram Jaccard/Overlap/substring semantic similarity.
	if isUserSovereignStanding(c) {
		return "", false
	}
	if ck.ct == nil {
		ck.ct = newCoverText(ck.text)
	}
	tc := ck.ct
	if tc.stripped == "" {
		return "", false
	}
	candNums := numericSignature(c.Text)
	candBucket := c.bucket()
	candCoreCanon := tc.coreSet.Canon()
	candCoreRunes := utf8.RuneCountInString(candCoreCanon)
	for j := 0; j < d.idx.len(); j++ {
		prior := d.cands[j]
		if candNums != d.numSigs[j] {
			continue
		}
		if !hotSlotPolarityCompatible(c, prior) {
			continue
		}
		if !standingSemanticEntityCompatible(c, prior) {
			continue
		}
		tx := d.idx.items[j].text
		if norm.JaccardSetsAtLeast(tx.strippedSet, tc.strippedSet, sameRule) {
			return d.ids[j], true
		}
		if norm.JaccardSetsAtLeast(tx.coreSet, tc.coreSet, sameRule) {
			return d.ids[j], true
		}
		if norm.SharedSets(tx.coreSet, tc.coreSet) >= sameCoverageShared &&
			norm.OverlapSets(tx.coreSet, tc.coreSet) >= sameCoverageOverlap {
			return d.ids[j], true
		}
		if candCoreRunes >= 8 || (candBucket == d.buckets[j] && candCoreRunes >= 4) {
			if strings.Contains(tx.coreSet.Canon(), candCoreCanon) {
				return d.ids[j], true
			}
		}
	}
	return "", false
}

// assignCorePortraitDimOrdinals computes round-robin per-dimension ordinals
// within each (tier, subtier) group across the 5 general non-sensitive portrait
// dimensions so all 5 dimensions receive equitable coverage in the [画] band.
func assignCorePortraitDimOrdinals(ranked []applicabilityRanked) {
	type dimGroupKey struct {
		tier    int
		subtier int
		dim     string
	}
	counts := make(map[dimGroupKey]int, 8)
	for i := range ranked {
		if !isCorePortraitProfile(ranked[i].cand) {
			continue
		}
		dim := strings.ToLower(strings.TrimSpace(ranked[i].cand.Dimension))
		if dim == "" && ranked[i].cand.BasicIdentity {
			dim = entry.PortraitDimIdentityStage
		}
		k := dimGroupKey{tier: ranked[i].tier, subtier: ranked[i].subtier, dim: dim}
		ranked[i].dimOrd = counts[k]
		counts[k]++
	}
}

func isMainRootSpace(space string, mainNames []string) bool {
	sp := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(space))), " ")
	if sp == "" || sp == "main" {
		return true
	}
	for _, m := range mainNames {
		if strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(m))), " ") == sp {
			return true
		}
	}
	return false
}

func placeCoversCurrentRoot(p settle.Place, mainNames []string) bool {
	sys := strings.ToLower(strings.TrimSpace(p.System))
	if sys != "" && sys != settle.SystemPersona {
		return false
	}
	if strings.TrimSpace(p.Project) != "" || strings.TrimSpace(p.Task) != "" {
		return false
	}
	return isMainRootSpace(p.Space, mainNames)
}

func wirePlaceCoversCurrentRoot(p settle.WirePlace, mainNames []string) bool {
	switch strings.ToLower(strings.TrimSpace(p.Kind)) {
	case settle.WirePlaceSystem:
		return strings.EqualFold(strings.TrimSpace(p.ID), settle.HubSystemPersona)
	case settle.WirePlaceSpace:
		return isMainRootSpace(p.ID, mainNames)
	default:
		return false
	}
}

func claimGroupIsLive(g settle.ClaimGroupReading) bool {
	if g.App.Place.ExcludeAll && len(g.App.Place.WidenedTo) == 0 {
		return false
	}
	if g.App.Actor.ExcludeAll && len(g.App.Actor.WidenedTo) == 0 {
		return false
	}
	return true
}

func readingGroupSystemUnknown(a settle.Applicability) bool {
	if a.Place.SystemUnknown {
		return true
	}
	for _, lp := range a.Place.LimitedTo {
		if strings.TrimSpace(lp.System) == "" {
			return true
		}
	}
	return false
}

func applicabilityEvictionTierUnstated(r settle.ClaimsReading, mainNames []string) (tier int, subtier int, tierKey string) {
	sawRootHere := false
	sawPersonaNonRoot := false
	sawOtherSystem := false
	for _, gr := range r.Groups {
		if gr.App.Place.Value == settle.TriUnlimited {
			return 3, 1, YieldTierEvidenceHere
		}
		for _, ms := range gr.App.Place.MainRootSystems {
			if strings.EqualFold(strings.TrimSpace(ms), settle.SystemPersona) {
				sawRootHere = true
			}
		}
		for _, up := range gr.App.Place.UsedAt {
			sys := strings.ToLower(strings.TrimSpace(up.System))
			if sys == "" {
				continue
			}
			if sys != settle.SystemPersona {
				sawOtherSystem = true
				continue
			}
			if strings.TrimSpace(up.Project) != "" || strings.TrimSpace(up.Task) != "" || !isMainRootSpace(up.Space, mainNames) {
				sawPersonaNonRoot = true
			}
		}
		for _, ct := range gr.App.Citations {
			sys := strings.ToLower(strings.TrimSpace(ct.System))
			if sys == "" {
				sys = strings.ToLower(strings.TrimSpace(ct.Place.System))
			}
			if sys == "" {
				continue
			}
			if sys != settle.SystemPersona {
				sawOtherSystem = true
				continue
			}
			if strings.TrimSpace(ct.Place.Project) != "" || strings.TrimSpace(ct.Place.Task) != "" || !isMainRootSpace(ct.Place.Space, mainNames) {
				sawPersonaNonRoot = true
			}
		}
	}
	if sawRootHere {
		return 3, 1, YieldTierEvidenceHere
	}
	// External-system-only unstated origins yield before same-system or unlocated unstated origins.
	if sawOtherSystem && !sawPersonaNonRoot {
		return 2, 0, YieldTierNoEvidenceHere
	}
	return 2, 1, YieldTierNoEvidenceHere
}

// applicabilityEvictionTier documents the evidence tiers used to order candidates
// (higher tier/subtier is retained longer within an importance class):
//   - tier 3 (evidence_here): unlimited place reach, limited reach covering the
//     current system root, or unstated reach with current-system root provenance.
//   - tier 2 (no_evidence_here): unstated place reach with no root provenance
//     here (subtier 0 = external-system origin yields before subtier 1 =
//     same-system subordinate/unlocated origin).
//   - tier 1 (primarily_elsewhere): positively limited solely to subordinate
//     projects, non-main spaces, tasks, or another system.
//
// applicabilityEvictionTierWithFold additionally gives confirmed guardrails the
// Tier 3 floor unless they are primarily elsewhere or explicitly excluded everywhere.
func applicabilityEvictionTier(c Candidate, asOfDay string, mainNames []string) (tier int, subtier int, tierKey string) {
	return applicabilityEvictionTierWithFold(c, asOfDay, mainNames, nil, nil)
}

// applicabilityEvictionTierWithFold applies the evidence-tier contract and the
// confirmed-guardrail floor. A confirmed guardrail whose reach is not positively
// limited to subordinate places is retained as evidence_here: its authority is
// explicit even when the reading lacks main-conversation provenance. Guardrails
// explicitly limited to other projects/systems remain primarily_elsewhere, and
// excluded-everywhere readings keep the ordinary classification path because the
// admission gates exclude them before budget selection.
func applicabilityEvictionTierWithFold(
	c Candidate,
	asOfDay string,
	mainNames []string,
	cachedFold *settle.WireApplicability,
	foldFn func() settle.WireApplicability,
) (tier int, subtier int, tierKey string) {
	tier, subtier, tierKey = applicabilityEvictionTierRaw(c, asOfDay, mainNames, cachedFold, foldFn)
	if tier != 1 && isConfirmedGuardrail(c) &&
		!isExcludedEverywhereReading(c.ApplicabilityReading, c.ApplicabilityCorrections, asOfDay) {
		return 3, 1, YieldTierEvidenceHere
	}
	return tier, subtier, tierKey
}

// applicabilityEvictionTierRaw classifies c strictly by its reading evidence.
// Confirmed-hard ledger rules pack independently in Step 0 before tail yielding
// so an inferred subordinate WireModeLimited annotation never demotes them out
// of the main conversation.
func applicabilityEvictionTierRaw(
	c Candidate,
	asOfDay string,
	mainNames []string,
	cachedFold *settle.WireApplicability,
	foldFn func() settle.WireApplicability,
) (tier int, subtier int, tierKey string) {
	if c.ApplicabilityReading == nil || len(c.ApplicabilityReading.Groups) == 0 {
		if sc := strings.TrimSpace(c.Scope); sc != "" && !strings.EqualFold(sc, "global") {
			return 1, 0, YieldTierPrimarilyElsewhere
		}
		return 3, 1, YieldTierEvidenceHere
	}
	r := *c.ApplicabilityReading

	// Exact O(G) fast paths when no cached fold is already present.
	if cachedFold == nil {
		if r.NoGroupReason == settle.NoGroupUserRejected || r.NoGroupReason == settle.NoGroupExpired {
			return applicabilityEvictionTierUnstated(r, mainNames)
		}
		hasLive := false
		anyUnlimited := false
		anyUnstated := false
		totalLimited := 0
		totalExcl := len(c.ApplicabilityCorrections)
		for _, gr := range r.Groups {
			if !claimGroupIsLive(gr) {
				continue
			}
			hasLive = true
			totalExcl += len(gr.App.Place.NotApplicableAt)
			switch {
			case gr.App.Place.Value == settle.TriUnlimited:
				anyUnlimited = true
			case gr.App.Place.Value == settle.TriLimited && readingGroupSystemUnknown(gr.App):
				anyUnstated = true
			case gr.App.Place.Value == settle.TriLimited:
				totalLimited += len(gr.App.Place.LimitedTo)
			default:
				anyUnstated = true
			}
		}
		if !hasLive {
			// FoldForWire sets NoSend with empty Where.Mode -> default (unstated) branch.
			return applicabilityEvictionTierUnstated(r, mainNames)
		}
		const wireLimitCap = 32
		if anyUnlimited && totalExcl <= wireLimitCap {
			// foldWhere produces WireModeAny and foldExcluded cannot overflow 32 exclusions.
			return 3, 1, YieldTierEvidenceHere
		}
		if !anyUnlimited && anyUnstated {
			// Whether foldExcluded overflows or not, Where.Mode is WireModeUnstated or "",
			// both of which enter the default (unstated) branch.
			return applicabilityEvictionTierUnstated(r, mainNames)
		}
		if !anyUnlimited && !anyUnstated && totalLimited <= wireLimitCap && totalExcl <= wireLimitCap {
			// Every live group is TriLimited with known systems and bounded places/exclusions,
			// so foldWhere strictly produces WireModeLimited whose WirePlace root-coverage
			// matches placeCoversCurrentRoot on LimitedTo.
			for _, gr := range r.Groups {
				if gr.App.Place.Value == settle.TriUnlimited {
					return 3, 1, YieldTierEvidenceHere
				}
				for _, lp := range gr.App.Place.LimitedTo {
					if placeCoversCurrentRoot(lp, mainNames) {
						return 3, 1, YieldTierEvidenceHere
					}
				}
			}
			return 1, 0, YieldTierPrimarilyElsewhere
		}
	}

	var w settle.WireApplicability
	if cachedFold != nil {
		w = *cachedFold
	} else if foldFn != nil {
		w = foldFn()
	} else {
		w = memsrcFoldForWire(nil, c.ID, r, c.ApplicabilityCorrections, asOfDay, false)
	}

	switch w.Where.Mode {
	case settle.WireModeAny:
		return 3, 1, YieldTierEvidenceHere

	case settle.WireModeLimited:
		for _, wp := range w.Where.Places {
			if wirePlaceCoversCurrentRoot(wp, mainNames) {
				return 3, 1, YieldTierEvidenceHere
			}
		}
		for _, gr := range r.Groups {
			if gr.App.Place.Value == settle.TriUnlimited {
				return 3, 1, YieldTierEvidenceHere
			}
			for _, lp := range gr.App.Place.LimitedTo {
				if placeCoversCurrentRoot(lp, mainNames) {
					return 3, 1, YieldTierEvidenceHere
				}
			}
		}
		return 1, 0, YieldTierPrimarilyElsewhere

	default: // WireModeUnstated
		return applicabilityEvictionTierUnstated(r, mainNames)
	}
}

// applicabilityResident selects the per-turn standing set under
// StandingProfileApplicability within budget bytes (up to 32768).
//
// Invariants:
//   - Hard safety gates share admitStandingCandidate(..., GateSetApplicability)
//     across standing profiles (no category-based quiet decay).
//   - Non-ledger guardrails sharing standing identity with a confirmed-hard
//     ledger rule are suppressed via suppressGuardrailsByConfirmedHard.
//   - Remaining candidates covered by an admitted hard rule fold before budget
//     accounting with ExitDispCoveredByStanding and the covering rule ID.
//   - Confirmed-hard ledger rules pack independently in Step 0 in sortContracts
//     order without entering the tail-yielding loop; any unexpected absence
//     (including total budget overflow) emits a text-free hard_absent_alert log.
//   - Step 1 reserves protected Band 0 hot-slot capacity (hotSlotLimits(budget),
//     ordered recency-first and deduplicated by canonical text, direct standing
//     identity / CoveredIDs absorption, and polarity-compatible high-overlap
//     semantic similarity) so high-volume lanes cannot crowd out recent
//     corrections.
//   - Step 2 packs remaining candidates importance-first (standingImportanceClass
//     DESC), then evidence tier DESC (3 > 2 > 1, subtier 1 > 0), then score/days/
//     last/ID. Non-pinned guardrails and BasicIdentity profile entries observe
//     primary byte/count caps during the initial pass while evidence_here
//     principles and BasicIdentity core profile hold modest protected floors at
//     >= 12 KB budgets. Deferred confirmed guardrails spill back before non-floor
//     class 0-1 entries whenever spare budget remains after class >= 2 lanes, and
//     Step 3 spills any remaining deferred primary entries into unused budget.
//   - Whole lines yield from the weakest tail until wire bytes fit within the
//     remaining budget, and yielded IDs/counts are recorded on opts.YieldStats.
//   - No 15-item cap and no legacy four-band percentage slicing.
//   - Protected lines keep core body text, exceptions, and scope boundaries
//     whole while enumerated free-text situations are summarized with bounded
//     count/byte caps; candidates that resolve to wire NoSend are pre-excluded
//     before deducting standing budget.
//   - Non-sensitive personal details remain standing while
//     !opts.NonMainEntityRecallVerified, and move to recall_only once verified.
func applicabilityResident(cands []Candidate, total int, asOfDay string, wantTrace bool, opts ResidentOptions) ([]Candidate, []entry.ExitTraceItem) {
	budget := ClampResidentBytesForProfile(total, StandingProfileApplicability)
	mainNames := settle.NormalizeMainSpaceNames(opts.UnifiedLineContext.MainSpaceNames)
	if opts.ClaimsSource != nil && len(opts.ClaimsSource.MainSpaceNames) > 0 {
		mainNames = settle.NormalizeMainSpaceNames(append(mainNames, opts.ClaimsSource.MainSpaceNames...))
	}

	blockedAdmitDisp := map[string]string{}
	blockedAdmitReason := map[string]string{}
	blockedAdmitCoveredBy := map[string]string{}
	blockedExcludedEverywhere := map[string]bool{}
	blockedForeignSystem := map[string]bool{}
	blockedWireNoSend := map[string]bool{}
	movedPersonalDetail := map[string]bool{}
	yieldedTierByID := map[string]string{}
	coveredByHardID := map[string]string{}
	hotDupCoveredBy := map[string]string{}

	seenID := map[string]bool{}
	allInput := make([]Candidate, 0, len(cands))
	var confirmedHardInputs []Candidate
	var confirmedHardPool []Candidate
	var hotPool []Candidate
	var guardPool []Candidate
	var otherPool []Candidate
	cachedFolds := map[string]settle.WireApplicability{}

	checkWireNoSend := false
	var wireOpts WireFoldOptions
	if opts.WireApplicabilityActive && opts.WireFoldOptions != nil {
		wireOpts = *opts.WireFoldOptions
		if wireOpts.Now == "" {
			wireOpts.Now = asOfDay
		}
		src := wireOpts.Source
		if src == nil {
			src = opts.ClaimsSource
		}
		sameSrc := wireOpts.Source == nil || (opts.ClaimsSource != nil && wireOpts.Source == opts.ClaimsSource)
		if wireOpts.Reader == nil && sameSrc && src != nil && src.Active() && src.CorrectionsLoaded {
			wireOpts.Source = src
			checkWireNoSend = true
		}
	}

	for _, c := range cands {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		c.Bucket = c.bucket()
		if wantTrace {
			allInput = append(allInput, c)
		}
		if c.ID != "" {
			if seenID[c.ID] {
				continue
			}
			seenID[c.ID] = true
		}
		if c.IsConfirmedHard() {
			confirmedHardInputs = append(confirmedHardInputs, c)
		}

		// Shared admission gates across standing profiles.
		// When standing_profile=legacy retires, delete StandingGateSet and GateSetLegacyCandidate together.
		if ok, disp, reason, covBy := admitStandingCandidate(c, opts, asOfDay, GateSetApplicability); !ok {
			if c.ID != "" {
				blockedAdmitDisp[c.ID] = disp
				blockedAdmitReason[c.ID] = reason
				blockedAdmitCoveredBy[c.ID] = covBy
			}
			continue
		}

		// User-explicit excluded_everywhere always excludes the candidate (even confirmed-hard).
		if isExcludedEverywhereReading(c.ApplicabilityReading, c.ApplicabilityCorrections, asOfDay) {
			if c.ID != "" {
				blockedExcludedEverywhere[c.ID] = true
			}
			continue
		}

		// Entries positively limited solely to a foreign system never belong
		// in this system's per-turn standing set.
		foreign, folded, hasFold := isForeignSystemOnlyReadingWithFold(c.ApplicabilityReading, c.ApplicabilityCorrections, asOfDay, opts.ClaimsSource, c.ID)
		if foreign {
			if c.ID != "" {
				blockedForeignSystem[c.ID] = true
			}
			continue
		}
		if hasFold && c.ID != "" {
			cachedFolds[itemLaneKey(c.ID, c.Bucket)] = folded
		}

		// Pre-exclude entries that wire applicability will omit (NoSend) so they
		// never consume standing budget before export drops them. Reuse the same
		// live-backing resolution and folding entrypoints as evalWirePoolItemCore.
		if checkWireNoSend && readingMayBeWireNoSend(c.ApplicabilityReading, c.ApplicabilityCorrections) {
			wireID := strings.TrimSpace(c.ID)
			if wireID == "" {
				wireID = strings.TrimSpace(c.ApplicabilityReading.ID)
			}
			var itemAudit WireApplicabilityAudit
			var auditPtr *WireApplicabilityAudit
			if opts.wirePreExcludeAudit != nil {
				auditPtr = &itemAudit
			}
			var wRes WireFoldResult
			evaluatedWire := false
			if opts.wireBackingFn != nil {
				liveBacking := opts.wireBackingFn(c)
				if len(liveBacking) > 0 {
					wRes = FoldEntriesForWire(wireID, liveBacking, wireOpts, auditPtr)
					evaluatedWire = true
				}
			} else if hasFold && !wireOpts.HubReincluded {
				exclDropUserGrade := false
				if !folded.NoSend && len(folded.Violations) == 0 && slices.Contains(folded.Inexact, settle.FoldInexactExclusionDrop) {
					exclDropUserGrade = droppedPlaceExclusionIsUserGrade(*c.ApplicabilityReading, c.ApplicabilityCorrections, wireOpts, folded)
				}
				if auditPtr != nil {
					auditPtr.Evaluated++
				}
				wRes = finalizeFoldedWireWithContext(wireID, *c.ApplicabilityReading, c.ApplicabilityCorrections, folded, nil, exclDropUserGrade, wireOpts, auditPtr)
				evaluatedWire = true
			} else {
				wRes = foldReadingForWire(wireID, *c.ApplicabilityReading, c.ApplicabilityCorrections, nil, wireOpts, auditPtr, false)
				evaluatedWire = true
			}
			if evaluatedWire && wRes.NoSend {
				alreadyBlocked := c.ID != "" && blockedWireNoSend[c.ID]
				if c.ID != "" {
					blockedWireNoSend[c.ID] = true
				}
				if !alreadyBlocked {
					if opts.YieldStats != nil {
						opts.YieldStats.WireNoSend++
					}
					if auditPtr != nil {
						opts.wirePreExcludeAudit.Merge(auditPtr)
					}
				}
				continue
			}
			if evaluatedWire && c.ID != "" && !wireOpts.HubReincluded {
				cachedFolds[itemLaneKey(c.ID, c.Bucket)] = wRes.Raw
			}
		}

		// Personal detail retention gate: keep confirmed non-sensitive personal
		// details in standing until non-main entity recall is verified; basic
		// identity always stays standing.
		if opts.NonMainEntityRecallVerified && c.PersonalDetail && !c.BasicIdentity {
			if c.ID != "" {
				movedPersonalDetail[c.ID] = true
			}
			continue
		}

		if c.IsConfirmedHard() {
			confirmedHardPool = append(confirmedHardPool, c)
		} else if c.Bucket == BucketHot && !c.Pinned {
			hotPool = append(hotPool, c)
		} else if c.Bucket == BucketGuardrail {
			guardPool = append(guardPool, c)
		} else {
			otherPool = append(otherPool, c)
		}
	}

	sortContracts(confirmedHardPool)
	var guardrailSuppressedByHard map[string]string
	guardPool, guardrailSuppressedByHard = suppressGuardrailsByConfirmedHard(confirmedHardPool, guardPool)
	if guardrailSuppressedByHard == nil {
		guardrailSuppressedByHard = map[string]string{}
	}

	chosen := make([]Candidate, 0, len(confirmedHardPool)+len(hotPool)+len(guardPool)+len(otherPool))
	chosenIDs := make(map[string]bool, len(confirmedHardPool)+len(hotPool)+len(guardPool)+len(otherPool))
	usedBytes := 0

	// Step 0: Confirmed-hard ledger rules pack independently in sortContracts order
	// and never enter the tail-yielding loop. Any rule that exceeds total budget is
	// left out and triggers the text-free hard_absent_alert log below.
	for _, c := range confirmedHardPool {
		if c.ID != "" && chosenIDs[c.ID] {
			continue
		}
		size := len(c.Text) + residentOverhead
		if usedBytes+size > budget {
			if opts.YieldStats != nil {
				opts.YieldStats.HardYielded++
				opts.YieldStats.ConfirmedHardYielded++
			}
			continue
		}
		usedBytes += size
		chosen = append(chosen, c)
		if c.ID != "" {
			chosenIDs[c.ID] = true
		}
	}

	// hardCoverIdx holds the confirmed-hard Step 0 rules and any auto-hard rule admitted
	// in Step 1. ledgerHardCoverIdx contains only ledger-backed hard rules and is the
	// semantic cover set for non-ledger legacy overview hard contracts.
	// allChosenDedup enforces global cross-band, cross-source deduplication across
	// Step 0, Step 1, Step 2, and Step 3 while never dropping confirmed-hard rules.
	hardCoverIdx := newStandingCoverageIndex(len(chosen))
	ledgerHardCoverIdx := newStandingCoverageIndex(len(chosen))
	allChosenDedup := newApplicabilityGlobalDedup(len(chosen) + len(hotPool) + len(guardPool) + len(otherPool))
	for _, h := range chosen {
		hk := newCandidateCoverageKey(h)
		hardCoverIdx.addWithKey(h, &hk)
		if h.FromLedger {
			ledgerHardCoverIdx.addWithKey(h, &hk)
		}
		allChosenDedup.add(h, &hk)
	}
	markGlobalDup := func(c Candidate, priorID string) {
		if c.ID != "" {
			hotDupCoveredBy[c.ID] = priorID
		}
	}
	coveredByHardWithKey := func(c Candidate, ck *candidateCoverageKey) (string, bool) {
		if hardCoverIdx.len() == 0 || c.IsConfirmedHard() {
			return "", false
		}
		// Pinned lines and every guardrail lane stay outside semantic hard-rule
		// folding. Non-ledger guardrail identity suppression is handled separately
		// by suppressGuardrailsByConfirmedHard, and ledger guardrails must never be
		// silently absorbed through a shared backing evidence ID.
		if c.Pinned || isConfirmedGuardrail(c) || c.Bucket == BucketGuardrail {
			return "", false
		}
		if c.IsAutoHard() {
			if c.FromLedger || !c.L1 {
				// Ledger violation-promoted rules and fast L0 hard entries retain
				// independent hard-budget accounting unless identity/lineage is explicit.
				return hardCoverIdx.identityCoverIDWithKey(c, ck)
			}
			// Non-ledger L1 overview hard contracts (including legacy grandfathered
			// ov:pattern entries) may duplicate a newer ledger hard rule in wording
			// even when the ledger's CoveredIDs do not name the overview ID.
			cov, covID := ledgerHardCoverIdx.coveredByWithKey(ck)
			if !cov || covID == "" {
				return "", false
			}
			return covID, true
		}
		cov, covID := hardCoverIdx.coveredByWithKey(ck)
		if !cov || covID == "" {
			return "", false
		}
		return covID, true
	}
	markCovered := func(c Candidate, covID string) {
		if c.ID != "" {
			coveredByHardID[c.ID] = covID
		}
	}

	recordYield := func(r applicabilityRanked) {
		if opts.YieldStats != nil {
			opts.YieldStats.record(r.tierKey, r.cand.ID, r.cand.IsConfirmedHard(), r.cand.IsAutoHard())
		}
		if r.cand.ID != "" {
			yieldedTierByID[r.cand.ID] = r.tierKey
		}
	}
	rankCandidate := func(c Candidate, ck candidateCoverageKey) applicabilityRanked {
		var cf *settle.WireApplicability
		if w, ok := cachedFolds[itemLaneKey(c.ID, c.Bucket)]; ok {
			cf = &w
		}
		foldFn := func() settle.WireApplicability {
			return memsrcFoldForWire(opts.ClaimsSource, c.ID, *c.ApplicabilityReading, c.ApplicabilityCorrections, asOfDay, false)
		}
		tier, subtier, tierKey := applicabilityEvictionTierWithFold(c, asOfDay, mainNames, cf, foldFn)
		return applicabilityRanked{
			cand:    c,
			ck:      ck,
			tier:    tier,
			subtier: subtier,
			tierKey: tierKey,
			size:    len(c.Text) + residentOverhead,
		}
	}

	// Step 1: Protected Band 0 Hot Slot reservation for non-pinned hot-lane
	// entries (up to hotSlotLimits(budget): 8 seats / 1,600 B at >= 12 KB),
	// deduplicated by canonical text, direct standing identity / CoveredIDs
	// absorption, and polarity-compatible semantic bigram similarity so
	// guardrails or high-volume main lanes can never crowd out recent corrections.
	hotCapBytes, hotCapCount := hotSlotLimits(budget)
	hotRanked := make([]applicabilityRanked, 0, len(hotPool))
	for _, c := range hotPool {
		ck := newCandidateCoverageKey(c)
		if covID, ok := coveredByHardWithKey(c, &ck); ok {
			markCovered(c, covID)
			continue
		}
		hotRanked = append(hotRanked, rankCandidate(c, ck))
	}
	sort.SliceStable(hotRanked, func(i, j int) bool {
		return hotSlotRetentionLess(hotRanked[i], hotRanked[j])
	})
	hotChosen := make([]applicabilityRanked, 0, min(len(hotRanked), hotCapCount))
	hotChosenCands := make([]Candidate, 0, min(len(hotRanked), hotCapCount))
	hotChosenSets := make([]norm.BigramSet, 0, min(len(hotRanked), hotCapCount))
	hotChosenNums := make([]string, 0, min(len(hotRanked), hotCapCount))
	hotUsedBytes := 0
	var hotSovereignOverflow []applicabilityRanked
	var hotBigrams residentBigramCache
	for i := range hotRanked {
		r := hotRanked[i]
		if covID, ok := coveredByHardWithKey(r.cand, &r.ck); ok {
			markCovered(r.cand, covID)
			continue
		}
		if priorID, dup := allChosenDedup.checkDuplicate(r.cand, &r.ck, true); dup {
			markGlobalDup(r.cand, priorID)
			continue
		}
		if priorID, dup := applicabilityHotSlotDuplicate(r.cand, hotChosenCands); dup {
			if r.cand.ID != "" {
				hotDupCoveredBy[r.cand.ID] = priorID
			}
			continue
		}
		candSet := hotBigrams.strippedSet(r.cand.Text)
		candNums := numericSignature(r.cand.Text)
		semDupID := ""
		for j, priorSet := range hotChosenSets {
			if candNums == hotChosenNums[j] &&
				hotSlotPolarityCompatible(r.cand, hotChosenCands[j]) &&
				norm.JaccardSetsAtLeast(candSet, priorSet, hotSlotSemanticDedupThreshold) {
				semDupID = hotChosenCands[j].ID
				break
			}
		}
		if semDupID != "" {
			if r.cand.ID != "" {
				hotDupCoveredBy[r.cand.ID] = semDupID
			}
			continue
		}
		if len(hotChosen) >= hotCapCount || hotUsedBytes+r.size > hotCapBytes || usedBytes+hotUsedBytes+r.size > budget {
			// Only genuine user-sovereign hot-slot overflows flow back into the Step 2
			// main pool so confirmed user/seed rules are never starved by hotCap while
			// main budget remains available. Non-sovereign auto-hard entries remain
			// bounded by hotCap and yield directly to dynamic recall.
			if isUserSovereignStanding(r.cand) && usedBytes+hotUsedBytes < budget {
				hotSovereignOverflow = append(hotSovereignOverflow, r)
				continue
			}
			recordYield(r)
			continue
		}
		hotChosen = append(hotChosen, r)
		hotChosenCands = append(hotChosenCands, r.cand)
		hotChosenSets = append(hotChosenSets, candSet)
		hotChosenNums = append(hotChosenNums, candNums)
		hotUsedBytes += r.size
		allChosenDedup.add(r.cand, &r.ck)
		if r.cand.IsAutoHard() {
			hardCoverIdx.addWithKey(r.cand, &r.ck)
			if r.cand.FromLedger {
				ledgerHardCoverIdx.addWithKey(r.cand, &r.ck)
			}
		}
	}

	// Step 2: Rank remaining non-confirmed-hard candidates by importance class first,
	// then evidence tier/subtier, then score/days/last/ID. Coverage by an already
	// standing hard rule is folded before tier evaluation and budget accounting.
	// Confirmed guardrails pack up to a primary budget/count quota during this pass
	// so principles, contracts, and core profile retain stable room; deferred
	// confirmed guardrails flush before non-floor class 0-1 entries, and any
	// remaining primary overflow spills back in Step 3 if unused budget remains.
	ranked := make([]applicabilityRanked, 0, len(hotSovereignOverflow)+len(guardPool)+len(otherPool))
	for _, hr := range hotSovereignOverflow {
		if covID, ok := coveredByHardWithKey(hr.cand, &hr.ck); ok {
			markCovered(hr.cand, covID)
			continue
		}
		ranked = append(ranked, hr)
	}
	for _, pool := range [][]Candidate{guardPool, otherPool} {
		for _, c := range pool {
			ck := newCandidateCoverageKey(c)
			if covID, ok := coveredByHardWithKey(c, &ck); ok {
				markCovered(c, covID)
				continue
			}
			ranked = append(ranked, rankCandidate(c, ck))
		}
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		return applicabilityRetentionLess(ranked[i], ranked[j])
	})
	assignCorePortraitDimOrdinals(ranked)
	sort.SliceStable(ranked, func(i, j int) bool {
		return applicabilityRetentionLess(ranked[i], ranked[j])
	})

	remBudget := max(0, budget-usedBytes-hotUsedBytes)
	guardCapBytes, guardCapCount := applicabilityGuardrailPrimaryLimits(budget)
	basicProfCapBytes, basicProfCapCount := applicabilityBasicProfilePrimaryLimits(budget)
	// Ensure genuine user-sovereign candidates are never preempted by
	// non-sovereign principle/profile floor reservations under tight budgets,
	// respecting primary band caps for guardrails and core profile lines.
	sovereignDemand := 0
	sovGuardBytes, sovGuardCount := 0, 0
	sovProfBytes, sovProfCount := 0, 0
	sovDedup := newApplicabilityGlobalDedup(16)
	for i := range ranked {
		r := ranked[i]
		if !isUserSovereignStanding(r.cand) {
			continue
		}
		if _, dup := allChosenDedup.checkDuplicate(r.cand, &r.ck, false); dup {
			continue
		}
		if _, dup := sovDedup.checkDuplicate(r.cand, &r.ck, false); dup {
			continue
		}
		if r.cand.Bucket == BucketGuardrail && !r.cand.Pinned {
			if sovGuardCount >= guardCapCount || sovGuardBytes+r.size > guardCapBytes {
				continue
			}
			sovGuardBytes += r.size
			sovGuardCount++
		} else if isCorePortraitProfile(r.cand) {
			if sovProfCount >= basicProfCapCount || sovProfBytes+r.size > basicProfCapBytes {
				continue
			}
			sovProfBytes += r.size
			sovProfCount++
		}
		sovDedup.add(r.cand, &r.ck)
		sovereignDemand += r.size
	}
	nonSovereignFloorAvail := max(0, remBudget-sovereignDemand)

	prinFloorIDs := map[string]bool{}
	profFloorIDs := map[string]bool{}
	floorReserved := 0
	if budget >= BudgetTier12K && remBudget > 0 {
		prinFloorCap := min(min(int(float64(budget)*ApplicabilityPrincipleFloorShare), ApplicabilityPrincipleFloorMax), remBudget/4)
		profFloorCap := min(min(int(float64(budget)*ApplicabilityProfileFloorShare), ApplicabilityProfileFloorMax), remBudget/3)
		prinUsed, profUsed := 0, 0
		nonSovFloorUsed := 0
		prinStopped, profStopped := false, false
		nonSovPrinStopped, nonSovProfStopped := false, false
		floorDedup := newApplicabilityGlobalDedup(16)
		for i := range ranked {
			r := ranked[i]
			if r.tier < 3 || r.cand.ID == "" {
				continue
			}
			if _, dup := allChosenDedup.checkDuplicate(r.cand, &r.ck, false); dup {
				continue
			}
			if _, dup := floorDedup.checkDuplicate(r.cand, &r.ck, false); dup {
				continue
			}
			isSov := isUserSovereignStanding(r.cand)
			switch r.cand.Bucket {
			case BucketPrinciple:
				if prinStopped || (!isSov && nonSovPrinStopped) {
					continue
				}
				if prinUsed+r.size > prinFloorCap {
					prinStopped = true
					continue
				}
				if !isSov && nonSovFloorUsed+r.size > nonSovereignFloorAvail {
					nonSovPrinStopped = true
					continue
				}
				prinFloorIDs[r.cand.ID] = true
				prinUsed += r.size
				if !isSov {
					nonSovFloorUsed += r.size
				}
				floorDedup.add(r.cand, &r.ck)
			case BucketProfile:
				if !isCorePortraitProfile(r.cand) || profStopped || (!isSov && nonSovProfStopped) {
					continue
				}
				if profUsed+r.size > profFloorCap {
					profStopped = true
					continue
				}
				if !isSov && nonSovFloorUsed+r.size > nonSovereignFloorAvail {
					nonSovProfStopped = true
					continue
				}
				profFloorIDs[r.cand.ID] = true
				profUsed += r.size
				if !isSov {
					nonSovFloorUsed += r.size
				}
				floorDedup.add(r.cand, &r.ck)
			}
		}
		floorReserved = prinUsed + profUsed
	}

	mainRem := remBudget - floorReserved
	guardUsedBytes, guardUsedCount := 0, 0
	basicProfUsedBytes, basicProfUsedCount := 0, 0
	mainChosen := make([]applicabilityRanked, 0, len(ranked))
	var overflowConfirmedGuardrails []applicabilityRanked
	var overflowPrimary []applicabilityRanked
	trackBand := func(r applicabilityRanked) {
		if r.cand.Bucket == BucketGuardrail && !r.cand.Pinned {
			guardUsedBytes += r.size
			guardUsedCount++
		} else if isCorePortraitProfile(r.cand) {
			basicProfUsedBytes += r.size
			basicProfUsedCount++
		}
	}
	var deferredSovereign []applicabilityRanked
	deferYield := func(r applicabilityRanked) {
		if isUserSovereignStanding(r.cand) {
			deferredSovereign = append(deferredSovereign, r)
			return
		}
		recordYield(r)
	}
	mainSkips := 0
	overflowClass := -1
	mainExhausted := func() bool {
		return mainSkips >= applicabilityMaxTailSkips || (mainSkips > 0 && mainRem < applicabilityMinTailBytes)
	}
	mainExhaustedFor := func(class int) bool {
		return mainExhausted() || (overflowClass >= 0 && class < overflowClass)
	}
	flushedConfirmedGuardrails := false

	flushConfirmedGuardrails := func() {
		if flushedConfirmedGuardrails {
			return
		}
		flushedConfirmedGuardrails = true
		if len(overflowConfirmedGuardrails) == 0 {
			return
		}
		sort.SliceStable(overflowConfirmedGuardrails, func(i, j int) bool {
			return applicabilityRetentionLess(overflowConfirmedGuardrails[i], overflowConfirmedGuardrails[j])
		})
		priorOverflow := overflowClass >= 0
		for idx := range overflowConfirmedGuardrails {
			gr := overflowConfirmedGuardrails[idx]
			if covID, ok := coveredByHardWithKey(gr.cand, &gr.ck); ok {
				markCovered(gr.cand, covID)
				continue
			}
			if priorID, dup := allChosenDedup.checkDuplicate(gr.cand, &gr.ck, false); dup {
				markGlobalDup(gr.cand, priorID)
				continue
			}
			if priorOverflow || mainExhausted() {
				recordYield(gr)
				continue
			}
			if gr.size > mainRem {
				mainSkips++
				if overflowClass < 0 {
					overflowClass = standingImportanceClass(gr.cand)
				}
				recordYield(gr)
				continue
			}
			mainChosen = append(mainChosen, gr)
			allChosenDedup.add(gr.cand, &gr.ck)
			mainRem -= gr.size
			mainSkips = 0
			trackBand(gr)
		}
		overflowConfirmedGuardrails = nil
	}

	for i := range ranked {
		r := ranked[i]
		curClass := standingImportanceClass(r.cand)
		isFloor := r.cand.ID != "" && (prinFloorIDs[r.cand.ID] || profFloorIDs[r.cand.ID])
		isBasicProf := isCorePortraitProfile(r.cand)
		// Once all class >= 2 candidates have packed, spill deferred user-confirmed
		// guardrails (class 5) into remaining spare budget before admitting
		// non-floor class 0-1 entries.
		if !isFloor && !flushedConfirmedGuardrails && curClass <= 1 {
			flushConfirmedGuardrails()
		}
		if covID, ok := coveredByHardWithKey(r.cand, &r.ck); ok {
			markCovered(r.cand, covID)
			if isFloor {
				floorReserved -= r.size
				mainRem += r.size
				mainSkips = 0
			}
			continue
		}
		if priorID, dup := allChosenDedup.checkDuplicate(r.cand, &r.ck, false); dup {
			markGlobalDup(r.cand, priorID)
			if isFloor {
				floorReserved -= r.size
				mainRem += r.size
				mainSkips = 0
			}
			continue
		}
		if isFloor {
			floorReserved -= r.size
			mainChosen = append(mainChosen, r)
			allChosenDedup.add(r.cand, &r.ck)
			if isBasicProf {
				basicProfUsedBytes += r.size
				basicProfUsedCount++
			}
			if r.cand.IsAutoHard() {
				hardCoverIdx.addWithKey(r.cand, &r.ck)
				if r.cand.FromLedger {
					ledgerHardCoverIdx.addWithKey(r.cand, &r.ck)
				}
			}
			continue
		}
		if r.cand.Bucket == BucketGuardrail && !r.cand.Pinned {
			if mainExhaustedFor(curClass) {
				deferYield(r)
				continue
			}
			if guardUsedCount >= guardCapCount || guardUsedBytes+r.size > guardCapBytes {
				if isConfirmedGuardrail(r.cand) {
					overflowConfirmedGuardrails = append(overflowConfirmedGuardrails, r)
				} else {
					overflowPrimary = append(overflowPrimary, r)
				}
				continue
			}
			if r.size > mainRem {
				mainSkips++
				if overflowClass < 0 {
					overflowClass = curClass
				}
				deferYield(r)
				continue
			}
			mainChosen = append(mainChosen, r)
			allChosenDedup.add(r.cand, &r.ck)
			mainRem -= r.size
			mainSkips = 0
			guardUsedBytes += r.size
			guardUsedCount++
			continue
		}
		if isBasicProf {
			if mainExhaustedFor(curClass) {
				deferYield(r)
				continue
			}
			if basicProfUsedCount >= basicProfCapCount || basicProfUsedBytes+r.size > basicProfCapBytes {
				overflowPrimary = append(overflowPrimary, r)
				continue
			}
			if r.size > mainRem {
				mainSkips++
				if overflowClass < 0 {
					overflowClass = curClass
				}
				deferYield(r)
				continue
			}
			mainChosen = append(mainChosen, r)
			allChosenDedup.add(r.cand, &r.ck)
			mainRem -= r.size
			mainSkips = 0
			basicProfUsedBytes += r.size
			basicProfUsedCount++
			continue
		}
		if mainExhaustedFor(curClass) {
			deferYield(r)
			continue
		}
		if r.size > mainRem {
			mainSkips++
			if overflowClass < 0 {
				overflowClass = curClass
			}
			deferYield(r)
			continue
		}
		mainChosen = append(mainChosen, r)
		allChosenDedup.add(r.cand, &r.ck)
		mainRem -= r.size
		mainSkips = 0
		if r.cand.IsAutoHard() {
			hardCoverIdx.addWithKey(r.cand, &r.ck)
			if r.cand.FromLedger {
				ledgerHardCoverIdx.addWithKey(r.cand, &r.ck)
			}
		}
	}

	// Step 3: Flush any remaining deferred confirmed guardrails (when no class
	// <= 1 entries existed), then spill remaining unused budget back to deferred
	// basic identity and unconfirmed guardrail entries in priority order.
	flushConfirmedGuardrails()
	sort.SliceStable(overflowPrimary, func(i, j int) bool {
		return applicabilityRetentionLess(overflowPrimary[i], overflowPrimary[j])
	})
	priorSpillOverflow := overflowClass >= 0
	for i := range overflowPrimary {
		r := overflowPrimary[i]
		if covID, ok := coveredByHardWithKey(r.cand, &r.ck); ok {
			markCovered(r.cand, covID)
			continue
		}
		if priorID, dup := allChosenDedup.checkDuplicate(r.cand, &r.ck, false); dup {
			markGlobalDup(r.cand, priorID)
			continue
		}
		if priorSpillOverflow || mainExhaustedFor(standingImportanceClass(r.cand)) {
			recordYield(r)
			continue
		}
		if r.size > mainRem {
			mainSkips++
			if overflowClass < 0 {
				overflowClass = standingImportanceClass(r.cand)
			}
			recordYield(r)
			continue
		}
		mainChosen = append(mainChosen, r)
		allChosenDedup.add(r.cand, &r.ck)
		mainRem -= r.size
		mainSkips = 0
		trackBand(r)
	}

	// Step 3b: Backfill leftover mainRem with deferred user-sovereign candidates
	// skipped under overflowClass locking (or before a deduplicated floor slot
	// freed budget), strictly obeying band caps and dedup invariants while
	// keeping non-sovereign lower classes isolated and YieldStats/traces exact.
	for i := range deferredSovereign {
		r := deferredSovereign[i]
		if covID, ok := coveredByHardWithKey(r.cand, &r.ck); ok {
			markCovered(r.cand, covID)
			continue
		}
		if priorID, dup := allChosenDedup.checkDuplicate(r.cand, &r.ck, false); dup {
			markGlobalDup(r.cand, priorID)
			continue
		}
		overGuard := r.cand.Bucket == BucketGuardrail && !r.cand.Pinned && (guardUsedCount >= guardCapCount || guardUsedBytes+r.size > guardCapBytes)
		overProf := isCorePortraitProfile(r.cand) && (basicProfUsedCount >= basicProfCapCount || basicProfUsedBytes+r.size > basicProfCapBytes)
		if r.size > mainRem || overGuard || overProf {
			// Short-carrier fallback: if the long canonical sovereign carrier exceeds
			// remaining budget, admit its shortest confirmed lineage carrier to hold
			// the standing seat while the full long carrier remains in dynamic recall.
			if r.cand.FallbackShort != nil && strings.TrimSpace(r.cand.FallbackShort.Text) != "" {
				fb := *r.cand.FallbackShort
				fb.FallbackShort = nil
				if fb.Bucket == "" {
					fb.Bucket = r.cand.Bucket
				}
				if r.cand.ID != "" {
					fb.CoveredIDs = mergeUniqueStrings(fb.CoveredIDs, append([]string{r.cand.ID}, r.cand.CoveredIDs...))
				}
				fb.EvidenceIDs = mergeUniqueStrings(fb.EvidenceIDs, r.cand.EvidenceIDs)
				fbCk := newCandidateCoverageKey(fb)
				fbRanked := rankCandidate(fb, fbCk)
				fbOverGuard := fb.Bucket == BucketGuardrail && !fb.Pinned && (guardUsedCount >= guardCapCount || guardUsedBytes+fbRanked.size > guardCapBytes)
				fbOverProf := isCorePortraitProfile(fb) && (basicProfUsedCount >= basicProfCapCount || basicProfUsedBytes+fbRanked.size > basicProfCapBytes)
				if _, cov := coveredByHardWithKey(fb, &fbCk); !cov {
					if _, dup := allChosenDedup.checkDuplicate(fb, &fbCk, false); !dup && fbRanked.size <= mainRem && !fbOverGuard && !fbOverProf {
						mainChosen = append(mainChosen, fbRanked)
						allChosenDedup.add(fb, &fbCk)
						mainRem -= fbRanked.size
						trackBand(fbRanked)
						if fb.IsAutoHard() {
							hardCoverIdx.addWithKey(fb, &fbCk)
							if fb.FromLedger {
								ledgerHardCoverIdx.addWithKey(fb, &fbCk)
							}
						}
						recordYield(r)
						continue
					}
				}
			}
			recordYield(r)
			continue
		}
		mainChosen = append(mainChosen, r)
		allChosenDedup.add(r.cand, &r.ck)
		mainRem -= r.size
		trackBand(r)
		if r.cand.IsAutoHard() {
			hardCoverIdx.addWithKey(r.cand, &r.ck)
			if r.cand.FromLedger {
				ledgerHardCoverIdx.addWithKey(r.cand, &r.ck)
			}
		}
	}

	nonStep0 := make([]applicabilityRanked, 0, len(mainChosen)+len(hotChosen))
	nonStep0 = append(nonStep0, mainChosen...)
	nonStep0 = append(nonStep0, hotChosen...)
	sort.SliceStable(nonStep0, func(i, j int) bool {
		return applicabilityRetentionLess(nonStep0[i], nonStep0[j])
	})
	for i := range nonStep0 {
		r := nonStep0[i]
		chosen = append(chosen, r.cand)
		usedBytes += r.size
		if r.cand.ID != "" {
			chosenIDs[r.cand.ID] = true
		}
	}
	if opts.YieldStats != nil {
		opts.YieldStats.UsedBytes = usedBytes
		opts.YieldStats.finalize()
	}

	resolveExclusion := func(c Candidate) (disp, reason, covBy string) {
		if d := blockedAdmitDisp[c.ID]; d != "" {
			return d, blockedAdmitReason[c.ID], blockedAdmitCoveredBy[c.ID]
		}
		if blockedExcludedEverywhere[c.ID] || blockedWireNoSend[c.ID] {
			return entry.ExitDispExcluded, entry.ExitReasonApplicabilityNoSend, ""
		}
		if blockedForeignSystem[c.ID] {
			return entry.ExitDispRecallOnly, entry.ExitReasonSensitiveSceneGated, ""
		}
		if movedPersonalDetail[c.ID] {
			return entry.ExitDispRecallOnly, "", ""
		}
		if hardID := guardrailSuppressedByHard[c.ID]; hardID != "" {
			return entry.ExitDispCoveredByStanding, entry.ExitReasonSupersededByHard, hardID
		}
		if priorID := hotDupCoveredBy[c.ID]; priorID != "" {
			return entry.ExitDispCoveredByStanding, "", priorID
		}
		if covID := coveredByHardID[c.ID]; covID != "" {
			return entry.ExitDispCoveredByStanding, entry.ExitReasonSupersededByHard, covID
		}
		if yieldedTierByID[c.ID] != "" {
			return entry.ExitDispRecallOnly, entry.ExitReasonBudgetFull, ""
		}
		return entry.ExitDispRecallOnly, entry.ExitReasonBudgetFull, ""
	}

	// Runtime absence alert for confirmed-hard ledger rules (text-free audit log).
	if len(confirmedHardInputs) > 0 {
		checkedAbsent := map[string]bool{}
		for _, c := range confirmedHardInputs {
			if c.ID == "" || chosenIDs[c.ID] || checkedAbsent[c.ID] {
				continue
			}
			checkedAbsent[c.ID] = true
			if blockedExcludedEverywhere[c.ID] || blockedWireNoSend[c.ID] {
				continue
			}
			disp, reason, covBy := resolveExclusion(c)
			if blockedForeignSystem[c.ID] || !isAllowedConfirmedHardAbsence(disp, reason, covBy) {
				alertReason := reason
				if blockedForeignSystem[c.ID] {
					alertReason = "foreign_system_only"
				}
				log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
					Layer:      "memsrc",
					ID:         c.ID,
					Op:         "hard_absent_alert",
					HardBefore: true,
					HardAfter:  true,
					Reason:     alertReason,
					CoveredBy:  covBy,
				}))
			}
		}
	}

	if !wantTrace {
		return chosen, nil
	}

	traces := make([]entry.ExitTraceItem, 0, len(allInput))
	tracedID := map[string]bool{}
	for _, c := range allInput {
		if c.ID == "" || tracedID[c.ID] {
			continue
		}
		tracedID[c.ID] = true
		kind := c.TraceKind
		if kind == "" {
			switch {
			case c.Bucket == BucketGuardrail || c.GuardrailExempt:
				kind = TraceKindGuardrail
			case c.FromLedger:
				kind = TraceKindLedgerRule
			default:
				kind = TraceKindEntry
			}
		}
		tr := entry.ExitTraceItem{ID: c.ID, Kind: kind, Text: tracePreview(c.Text)}
		if chosenIDs[c.ID] {
			tr.Disposition = entry.ExitDispStanding
			tr.Slot = ApplicabilitySlot
		} else {
			disp, reason, covBy := resolveExclusion(c)
			tr.Disposition = disp
			tr.ExcludeReason = reason
			tr.CoveredBy = covBy
		}
		traces = append(traces, tr)
	}
	return chosen, traces
}

// isExcludedEverywhereReading reports whether r folds to NoSend with
// FoldNoSendExcludedEverywhere (all groups explicitly excluded everywhere).
func isExcludedEverywhereReading(r *settle.ClaimsReading, _ []settle.ClaimsCorrection, _ string) bool {
	if r == nil || len(r.Groups) == 0 {
		return false
	}
	if r.NoGroupReason == settle.NoGroupUserRejected || r.NoGroupReason == settle.NoGroupExpired {
		return false
	}
	for _, gr := range r.Groups {
		if claimGroupIsLive(gr) {
			return false
		}
	}
	return true
}

// isForeignSystemOnlyReading reports whether r is positively limited solely to
// external system(s) with no current-system (persona), unlimited, or unstated
// group, so it cannot apply in any session of the current system.
func isForeignSystemOnlyReading(r *settle.ClaimsReading, corrs []settle.ClaimsCorrection, asOfDay string) bool {
	foreign, _, _ := isForeignSystemOnlyReadingWithFold(r, corrs, asOfDay, nil, "")
	return foreign
}

func isForeignSystemOnlyReadingWithFold(
	r *settle.ClaimsReading,
	corrs []settle.ClaimsCorrection,
	asOfDay string,
	src *exitline.ClaimsSource,
	cacheID string,
) (bool, settle.WireApplicability, bool) {
	if r == nil || len(r.Groups) == 0 {
		return false, settle.WireApplicability{}, false
	}
	// Exact O(G) pre-filter: unless every live group is TriLimited solely to
	// external systems, FoldForWire is never needed.
	sawLiveGroup := false
	for _, gr := range r.Groups {
		if !claimGroupIsLive(gr) {
			continue
		}
		sawLiveGroup = true
		if gr.App.Place.Value != settle.TriLimited {
			return false, settle.WireApplicability{}, false
		}
		for _, lp := range gr.App.Place.LimitedTo {
			sys := strings.ToLower(strings.TrimSpace(lp.System))
			if sys == "" || sys == settle.SystemPersona {
				return false, settle.WireApplicability{}, false
			}
		}
		for _, wp := range gr.App.Place.WidenedTo {
			sys := strings.ToLower(strings.TrimSpace(wp.System))
			if sys == "" || sys == settle.SystemPersona {
				return false, settle.WireApplicability{}, false
			}
		}
	}
	if !sawLiveGroup {
		return false, settle.WireApplicability{}, false
	}
	w := memsrcFoldForWire(src, cacheID, *r, corrs, asOfDay, false)
	return w.Where.Mode == settle.WireModeLimited, w, true
}

func claimGroupIsSeedOnly(g entry.ClaimGroup) bool {
	if g.K.B == entry.ClaimBornSeedConfirmed || g.K.B == entry.ClaimBornSeedOther {
		return true
	}
	if len(g.P) == 0 {
		return false
	}
	for _, p := range g.P {
		if !strings.HasPrefix(p.RK, "seed/") {
			return false
		}
	}
	return true
}

// readingMayBeWireNoSend is an exact O(G) pre-filter for foldReadingForWire:
// readings without corrections, exclusions, time bounds, actor limits, or
// pure-seed place limits (and with at least one live group or unstated
// no-group reason) never resolve to NoSend at wire export.
func readingMayBeWireNoSend(r *settle.ClaimsReading, corrs []settle.ClaimsCorrection) bool {
	if r == nil {
		return false
	}
	if len(corrs) > 0 || r.NoGroupReason == settle.NoGroupUserRejected || r.NoGroupReason == settle.NoGroupExpired {
		return true
	}
	if len(r.Groups) == 0 {
		return r.NoGroupReason != settle.NoGroupUnstated
	}
	for _, gr := range r.Groups {
		if !claimGroupIsLive(gr) {
			return true
		}
		if gr.App.Place.ExcludeAll || len(gr.App.Place.NotApplicableAt) > 0 || len(gr.App.Place.WidenedTo) > 0 {
			return true
		}
		if gr.App.Place.Value == settle.TriLimited && claimGroupIsSeedOnly(gr.Group) {
			return true
		}
		if gr.App.Actor.ExcludeAll || len(gr.App.Actor.Excluded) > 0 || gr.App.Actor.Value == settle.TriLimited {
			return true
		}
		if gr.App.Time.Value == settle.TriLimited {
			return true
		}
	}
	return false
}

// ledgerBackedOnlyByCoreProfile reports whether coveredIDs resolve to at least
// one live backing entry and every resolved backing entry classifies as
// ClassCoreProfile (so StandingProfileApplicability keeps core-profile-backed
// ledger rules eligible instead of treating them as ClassEphemeral).
func ledgerBackedOnlyByCoreProfile(st *store.State, coveredIDs []string) bool {
	return ledgerBackedOnlyByCoreProfileWithLookup(st, coveredIDs, nil)
}

func ledgerBackedOnlyByCoreProfileWithLookup(st *store.State, coveredIDs []string, lookup func(string) *entry.Entry) bool {
	if st == nil || len(coveredIDs) == 0 {
		return false
	}
	if lookup == nil {
		lookup = store.EntryLookup(st)
	}
	seen := make(map[string]bool, len(coveredIDs))
	found := false
	for _, raw := range coveredIDs {
		id := baseLineageID(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		e := lookup(id)
		if e == nil || !e.Live() {
			continue
		}
		found = true
		if entry.ClassifyMemoryClassV06(e) != entry.ClassCoreProfile {
			return false
		}
	}
	return found
}

// basicIdentityEntryTypes identifies persona types representing basic user
// identity that always remain in the per-turn standing list even after
// non-main entity recall is verified.
var basicIdentityEntryTypes = map[string]bool{
	"role":           true,
	"responsibility": true,
	"situation":      true,
	"current_work":   true,
	"background":     true,
	"identity":       true,
	"角色":             true,
	"职位":             true,
	"职责":             true,
	"处境":             true,
	"在做的事":           true,
	"背景":             true,
	"身份":             true,
}

func isBasicIdentityEntry(st *store.State, e *entry.Entry) bool {
	if e == nil || e.Facet != entry.Persona || st.EntryIsUntrustedAgentOnly(e) {
		return false
	}
	if e.Leverage != nil && strings.EqualFold(strings.TrimSpace(e.Leverage.Dimension), entry.PortraitDimIdentityStage) {
		return true
	}
	return basicIdentityEntryTypes[strings.ToLower(strings.TrimSpace(e.Type))]
}

func isPersonalDetailEntry(st *store.State, e *entry.Entry) bool {
	if e == nil || e.Facet != entry.Persona || e.Inferred || st.EntryIsUntrustedAgentOnly(e) {
		return false
	}
	if entry.IsGuardrailExempt(e) || entry.IsOpsRunbookEntry(e) || entry.IsEphemeral(e) {
		return false
	}
	if isBasicIdentityEntry(st, e) || st.EntrySelfFact(e) {
		return true
	}
	return e.Status == entry.Stable || entry.IsTrueUserOwned(e) || isSeedConfirmedEntry(e)
}

func readingHasLimitedProject(reading *settle.ClaimsReading) bool {
	if reading == nil || len(reading.Groups) == 0 {
		return false
	}
	for _, gr := range reading.Groups {
		for _, lp := range gr.App.Place.LimitedTo {
			if strings.TrimSpace(lp.Project) != "" {
				return true
			}
		}
	}
	return false
}

// readingIsUniversalPlace reports whether a claims reading carries at least one
// live unlimited-place group (where.mode="any") and no concrete LimitedTo project
// constraint. Such general entries must not be locked to a single project from
// example object or runtime fields alone.
func readingIsUniversalPlace(reading *settle.ClaimsReading) bool {
	if reading == nil || len(reading.Groups) == 0 {
		return false
	}
	hasUnlimited := false
	for _, gr := range reading.Groups {
		if !claimGroupIsLive(gr) {
			continue
		}
		if gr.App.Place.Value == settle.TriUnlimited {
			hasUnlimited = true
		}
		for _, lp := range gr.App.Place.LimitedTo {
			if NormalizeProjectSlug(lp.Project) != "" {
				return false
			}
		}
	}
	return hasUnlimited
}

func recallProjectSubjectsFromNames(names []string, idx *projectSlugIndex) (bare []string, scoped []string) {
	if len(names) == 0 {
		return nil, nil
	}
	for _, raw := range names {
		proj := strings.TrimSpace(raw)
		if proj == "" {
			continue
		}
		canonical := canonicalRegisteredProjectSlug(proj, idx)
		if canonical == "" {
			continue
		}
		if !slices.Contains(bare, proj) {
			bare = append(bare, proj)
		}
		if ps := ProjectScopeSubject(canonical); ps != "" && !slices.Contains(scoped, ps) {
			scoped = append(scoped, ps)
		}
	}
	return bare, scoped
}

func extractRecallProjectSubjects(reading *settle.ClaimsReading) (bare []string, scoped []string) {
	return extractRecallProjectSubjectsWithIndex(reading, nil)
}

func extractRecallProjectSubjectsWithIndex(reading *settle.ClaimsReading, idx *projectSlugIndex) (bare []string, scoped []string) {
	if reading == nil || len(reading.Groups) == 0 {
		return nil, nil
	}
	for _, gr := range reading.Groups {
		for _, lp := range gr.App.Place.LimitedTo {
			proj := strings.TrimSpace(lp.Project)
			if proj == "" {
				continue
			}
			canonical := canonicalRegisteredProjectSlug(proj, idx)
			if canonical == "" {
				continue
			}
			if !slices.Contains(bare, proj) {
				bare = append(bare, proj)
			}
			if ps := ProjectScopeSubject(canonical); ps != "" && !slices.Contains(scoped, ps) {
				scoped = append(scoped, ps)
			}
		}
	}
	return bare, scoped
}

// enrichRecallProjectSubjects ensures any non-generic project names present in
// reading's LimitedTo places are attached to ent.Subjects (preserving bare names
// while emitting canonical deduplicated scope:project:<slug> markers) so entries
// yielded from the main standing list remain reachable via entity-triggered recall.
func enrichRecallProjectSubjects(ent Entry, reading *settle.ClaimsReading) Entry {
	return enrichRecallProjectSubjectsWithIndex(ent, reading, nil)
}

func enrichRecallProjectSubjectsWithIndex(ent Entry, reading *settle.ClaimsReading, idx *projectSlugIndex) Entry {
	bare, scoped := extractRecallProjectSubjectsWithIndex(reading, idx)
	if len(bare) == 0 && len(scoped) == 0 {
		return ent
	}
	ent.Subjects = collectBoundedSubjects(ent.Subjects, bare, scoped)
	return ent
}
