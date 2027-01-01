package memsrc

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"math/bits"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// RecallCorpusStats carries unfiltered document-frequency counts for a single
// request's query terms (and optional structured entities/projects) so both
// live candidate lookup and hot-index ranking apply identical IDF weights.
type RecallCorpusStats struct {
	TotalDocs int
	TermDF    []int
	EntityDF  map[string]int
	ProjectDF map[string]int
}

// RecallQueryTerm is one deduplicated query term produced by
// TokenizeRecallQueryTerms. CJK bigrams from the same contiguous CJK run
// carry RunID > 0 and Pos >= 0 so scoring computes non-overlapping span matches
// instead of double-counting adjacent overlapping bigrams from a single 3-char
// overlap.
type RecallQueryTerm struct {
	Token string
	RunID int
	Pos   int
}

const (
	// RecallTermDFCutoffMinDocs is the minimum corpus size before high-frequency
	// ratio cutoffs apply so tiny synthetic fixtures keep smooth IDF ordering.
	RecallTermDFCutoffMinDocs = 16
	// RecallTermDFCutoffRatio zeroes query terms appearing in >= 4.0% of a large
	// unfiltered corpus (data-driven noise suppression without stopword tables).
	RecallTermDFCutoffRatio = 0.04
	// RecallMinContentRelevanceScore is the minimum absolute IDF-weighted content
	// relevance required on large corpora (>= 500 docs) whenever a request
	// carries query text, entities, projects, or tool scopes.
	RecallMinContentRelevanceScore = 820
	// recallMinContentRelevanceSmallCorpus is the absolute floor on bounded
	// small corpora (< 500 docs, e.g. hot-index-only tests/benchmarks).
	recallMinContentRelevanceSmallCorpus = 350
	// recallCosineNormBudget is the query IDF mass threshold above which large-
	// corpus (>= 500 docs) free-text scores are scaled by sqrt(4000/queryBudget)
	// so long multi-clause queries cannot clear the relevance floor via scattered
	// weak overlaps.
	recallCosineNormBudget = 4000
	// recallUnseenTermBudgetWeight is the query-mass weight assigned to terms
	// absent from the corpus (df == 0), ensuring unrecorded-topic queries keep a
	// realistic denominator instead of shrinking to leftover filler words.
	recallUnseenTermBudgetWeight = 600
	// recallStructuredSpecificMaxRatio caps how broad a structured entity/project
	// may be while still clearing the multi-slot query guard on its own (1.5%).
	recallStructuredSpecificMaxRatio = 0.015
	// RecallDefaultMaxItems caps the total number of dynamic items returned per
	// non-tool-error recall response to curb low-ranked tail noise across all
	// domains and topics uniformly.
	RecallDefaultMaxItems = 3
)

// ScoreRecallTermMasks computes the exact IDF-weighted content score and count
// of independent (non-overlapping) matched terms from a 64-bit term match mask.
// For CJK bigrams within the same contiguous run (RunID > 0), adjacent bigrams
// (Pos and Pos+1) share a character and are resolved via optimal non-overlapping
// interval selection (O(n), zero allocations) so a single 3-character overlap
// cannot masquerade as two independent matches.
func ScoreRecallTermMasks(terms []RecallQueryTerm, weights []int, termMask uint64) (contentScore int, distinctHits int) {
	if termMask == 0 || len(terms) == 0 {
		return 0, 0
	}
	n := len(terms)
	if n > 64 {
		n = 64
	}
	// First accumulate non-CJK (RunID == 0) terms directly.
	// CJK runs are emitted consecutively by TokenizeRecallQueryTerms with
	// strictly increasing Pos, so a single linear pass solves each run's
	// weighted independent set without allocations.
	curRun := 0
	prevPos := -2
	// DP state for current contiguous matched chain inside a CJK run:
	// incl = best (score, hits) including previous matched bigram,
	// excl = best (score, hits) excluding previous matched bigram.
	inclScore, inclHits := 0, 0
	exclScore, exclHits := 0, 0
	flushRun := func() {
		if curRun == 0 {
			return
		}
		if inclScore > exclScore || (inclScore == exclScore && inclHits > exclHits) {
			contentScore += inclScore
			distinctHits += inclHits
		} else {
			contentScore += exclScore
			distinctHits += exclHits
		}
		curRun = 0
		prevPos = -2
		inclScore, inclHits = 0, 0
		exclScore, exclHits = 0, 0
	}

	for i := 0; i < n; i++ {
		bit := uint64(1) << uint(i)
		if termMask&bit == 0 || i >= len(weights) || weights[i] <= 0 {
			continue
		}
		w := weights[i]
		t := terms[i]
		if t.RunID == 0 {
			flushRun()
			contentScore += w
			distinctHits++
			continue
		}
		if t.RunID != curRun || t.Pos > prevPos+1 {
			flushRun()
			curRun = t.RunID
			prevPos = t.Pos
			inclScore, inclHits = w, 1
			exclScore, exclHits = 0, 0
			continue
		}
		// Adjacent overlapping bigram (t.Pos == prevPos + 1): cannot pick both
		// previous and current simultaneously.
		newInclScore := exclScore + w
		newInclHits := exclHits + 1
		newExclScore, newExclHits := exclScore, exclHits
		if inclScore > newExclScore || (inclScore == newExclScore && inclHits > newExclHits) {
			newExclScore, newExclHits = inclScore, inclHits
		}
		inclScore, inclHits = newInclScore, newInclHits
		exclScore, exclHits = newExclScore, newExclHits
		prevPos = t.Pos
	}
	flushRun()
	return contentScore, distinctHits
}

// RecallQueryIDFBudget computes the non-overlapping IDF query mass used for
// cosine query-length normalization. Terms cut off as too common contribute 0;
// unseen terms (df == 0) contribute recallUnseenTermBudgetWeight so queries on
// unrecorded topics keep a realistic denominator.
func RecallQueryIDFBudget(terms []RecallQueryTerm, weights, df []int) int {
	n := len(terms)
	if n > 64 {
		n = 64
	}
	var effWeights [64]int
	var mask uint64
	for i := 0; i < n; i++ {
		if i < len(weights) && weights[i] > 0 {
			effWeights[i] = weights[i]
			mask |= uint64(1) << uint(i)
		} else if i < len(df) && df[i] == 0 {
			effWeights[i] = recallUnseenTermBudgetWeight
			mask |= uint64(1) << uint(i)
		}
	}
	budget, _ := ScoreRecallTermMasks(terms[:n], effWeights[:n], mask)
	return budget
}

// RecallQueryEffectiveTermCount returns the number of non-overlapping term
// slots in the query (used to decide whether the >=2 distinct-term guard
// applies without over-counting sliding CJK overlaps).
func RecallQueryEffectiveTermCount(terms []RecallQueryTerm) int {
	n := len(terms)
	if n > 64 {
		n = 64
	}
	var ones [64]int
	var mask uint64
	for i := 0; i < n; i++ {
		ones[i] = 1
		mask |= uint64(1) << uint(i)
	}
	_, hits := ScoreRecallTermMasks(terms[:n], ones[:n], mask)
	return hits
}

// SuppressRecallBigramValleys zeroes out statistically obvious cross-word
// boundary seams inside contiguous CJK runs using pre-dedup occurrence runs
// (occRuns) and corpus DF counts (no dictionary or stopword list). When two
// real words sit adjacent (AB + CD), the boundary bigram BC has far lower DF
// than both neighbors (a >=3x local valley) or has tiny DF (<=20) right next
// to a >=20x more frequent neighbor. Inspecting pre-dedup occurrence runs
// preserves true adjacency even when a bigram repeats earlier in the query.
func SuppressRecallBigramValleys(occRuns [][]int, df, weights []int) {
	for _, run := range occRuns {
		for p, idx := range run {
			if idx < 0 || idx >= len(df) || idx >= len(weights) || weights[idx] <= 0 {
				continue
			}
			d := df[idx]
			if d <= 0 {
				continue
			}
			leftDF, rightDF := 0, 0
			if p > 0 && run[p-1] >= 0 && run[p-1] < len(df) {
				leftDF = df[run[p-1]]
			}
			if p+1 < len(run) && run[p+1] >= 0 && run[p+1] < len(df) {
				rightDF = df[run[p+1]]
			}
			if leftDF >= 3*d && rightDF >= 3*d {
				weights[idx] = 0
				continue
			}
			if d <= 20 && (leftDF >= 20*d || rightDF >= 20*d) {
				weights[idx] = 0
			}
		}
	}
}

// RecallStructuredTermWeight returns the IDF-scaled content score and whether
// a structured entity/project match is specific enough to clear the multi-slot
// guard on its own. Ubiquitous workspace/project names (e.g. >1.5% of a large
// corpus) still add a modest tie-boost without letting unrelated entries flood
// results on their own.
func RecallStructuredTermWeight(df, totalDocs int, isEntity bool) (weight int, specific bool) {
	if totalDocs < 500 || df <= 0 {
		if isEntity {
			return 650, true
		}
		return 450, true
	}
	ratio := float64(df) / float64(totalDocs)
	specific = ratio < recallStructuredSpecificMaxRatio
	idf := RecallTermIDFWeight(df, totalDocs)
	if isEntity {
		if idf == 0 {
			return 150, false
		}
		return idf + 150, specific
	}
	if idf == 0 {
		return 100, false
	}
	return idf, specific
}

// RecallTermIDFWeight returns a deterministic integer weight in [0, 1000]
// inversely related to term document frequency across the unfiltered corpus.
// Overly common terms return 0; rarer terms strictly outrank commoner terms.
// Large corpora (>= 500 docs) apply light additive DF smoothing (k=15) so
// hapax/typo bigrams (df=1..5) do not drown out genuine domain terms (df=50..400).
func RecallTermIDFWeight(df, totalDocs int) int {
	if df <= 0 || totalDocs <= 0 {
		return 0
	}
	if df > totalDocs {
		df = totalDocs
	}
	ratio := float64(df) / float64(totalDocs)
	switch {
	case totalDocs >= 500 && ratio >= RecallTermDFCutoffRatio:
		return 0
	case totalDocs >= RecallTermDFCutoffMinDocs && totalDocs < 500 && ratio >= 0.30:
		return 0
	}
	effN := float64(totalDocs)
	if effN < 32 {
		effN = 32
	}
	k := 0.0
	if totalDocs >= 500 {
		k = 15.0
	}
	denom := math.Log(1.0 + effN/(1.0+k))
	if denom <= 0 {
		return 0
	}
	normIDF := math.Log(1.0+effN/(float64(df)+k)) / denom
	w := int(math.Round(math.Pow(normIDF, 1.35) * 1000.0))
	if w < 1 {
		w = 1
	}
	if w > 1000 {
		w = 1000
	}
	return w
}

// RecallMinRelevanceFloor returns the shared minimum content relevance score
// required by both live lookup and hot-index selection.
func RecallMinRelevanceFloor(totalDocs int) int {
	if totalDocs < 500 {
		return recallMinContentRelevanceSmallCorpus
	}
	return RecallMinContentRelevanceScore
}

// RecallContentScorer is the shared zero-allocation content scorer and
// relevance gate used identically by hot-index ranking and live overflow lookup.
type RecallContentScorer struct {
	terms        []RecallQueryTerm
	termWeights  [64]int
	activeMask   uint64
	termCount    int
	effSlots     int
	queryBudget  int
	normScale    float64
	minFloor     int
	entWeights   [16]int
	entSpecific  [16]bool
	entCount     int
	projWeights  [16]int
	projSpecific [16]bool
	projCount    int
}

// NewRecallContentScorer constructs a stack-allocated scorer from query terms,
// post-suppression term weights, term/entity/project DFs, and total corpus size.
func NewRecallContentScorer(terms []RecallQueryTerm, termWeights, termDF, entDF, projDF []int, totalDocs int) RecallContentScorer {
	var s RecallContentScorer
	n := len(terms)
	if n > 64 {
		n = 64
	}
	s.terms = terms[:n]
	s.termCount = n
	for i := 0; i < n && i < len(termWeights); i++ {
		if termWeights[i] > 0 {
			s.termWeights[i] = termWeights[i]
			s.activeMask |= uint64(1) << uint(i)
		}
	}
	s.effSlots = RecallQueryEffectiveTermCount(s.terms)
	s.queryBudget = RecallQueryIDFBudget(s.terms, s.termWeights[:n], termDF)
	s.minFloor = RecallMinRelevanceFloor(totalDocs)
	s.normScale = 1.0
	if totalDocs >= 500 && s.queryBudget > recallCosineNormBudget {
		s.normScale = math.Sqrt(float64(recallCosineNormBudget) / float64(s.queryBudget))
	}
	en := len(entDF)
	if en > 16 {
		en = 16
	}
	s.entCount = en
	for i := 0; i < en; i++ {
		s.entWeights[i], s.entSpecific[i] = RecallStructuredTermWeight(entDF[i], totalDocs, true)
	}
	pn := len(projDF)
	if pn > 16 {
		pn = 16
	}
	s.projCount = pn
	for i := 0; i < pn; i++ {
		s.projWeights[i], s.projSpecific[i] = RecallStructuredTermWeight(projDF[i], totalDocs, false)
	}
	return s
}

// ActiveMask returns the bitmask of query terms with positive IDF weight.
func (s *RecallContentScorer) ActiveMask() uint64 { return s.activeMask }

// MinFloor returns the minimum content relevance score required to pass gating.
func (s *RecallContentScorer) MinFloor() int { return s.minFloor }

// QueryBudget returns the non-overlapping IDF query mass.
func (s *RecallContentScorer) QueryBudget() int { return s.queryBudget }

// NormScale returns the cosine query-length normalization factor (<= 1.0).
func (s *RecallContentScorer) NormScale() float64 { return s.normScale }

// EntityWeight returns the precomputed weight and specificity of entity index i.
func (s *RecallContentScorer) EntityWeight(i int) (int, bool) {
	if i < 0 || i >= s.entCount {
		return 0, false
	}
	return s.entWeights[i], s.entSpecific[i]
}

// ProjectWeight returns the precomputed weight and specificity of project index i.
func (s *RecallContentScorer) ProjectWeight(i int) (int, bool) {
	if i < 0 || i >= s.projCount {
		return 0, false
	}
	return s.projWeights[i], s.projSpecific[i]
}

// Score evaluates a candidate's matched query terms, entities, projects, and
// tool scopes using cosine query-length normalization and all shared relevance
// gates without heap allocations.
func (s *RecallContentScorer) Score(termMask uint64, entMask, projMask uint16, scopeHits int) (int, bool) {
	activeHits := termMask & s.activeMask
	if activeHits == 0 && entMask == 0 && projMask == 0 && scopeHits == 0 {
		return 0, false
	}
	termScore, distinctTermHits := ScoreRecallTermMasks(s.terms, s.termWeights[:s.termCount], activeHits)
	if s.normScale < 1.0 && termScore > 0 {
		termScore = int(math.Round(float64(termScore) * s.normScale))
	}
	structScore := scopeHits * 500
	specHits := scopeHits
	entOrScopeHits := scopeHits
	for m := entMask; m != 0; m &= m - 1 {
		i := bits.TrailingZeros16(m)
		if i < s.entCount {
			structScore += s.entWeights[i]
			if s.entSpecific[i] {
				specHits++
			}
			entOrScopeHits++
		}
	}
	for m := projMask; m != 0; m &= m - 1 {
		i := bits.TrailingZeros16(m)
		if i < s.projCount {
			structScore += s.projWeights[i]
			if s.projSpecific[i] {
				specHits++
			}
		}
	}
	// Reject pure-project single hits whenever free-text query terms are present
	// and no entity/scope or active query term matches.
	if s.termCount > 0 && entOrScopeHits == 0 && distinctTermHits == 0 {
		return 0, false
	}
	if specHits == 0 && s.effSlots >= 4 && distinctTermHits < 2 {
		return 0, false
	}
	contentScore := structScore + termScore
	if contentScore < s.minFloor {
		return 0, false
	}
	return contentScore, true
}

// RecallTrace is the deterministic selection trace surfaced in warnings/tests.
type RecallTrace struct {
	Trigger       string
	Candidates    int
	AfterDedup    int
	Selected      int
	RuleOnly      bool
	ElapsedUS     int64
	RejectReasons map[string]int
}

// SelectRecall runs the pure-rule unified pipeline. It never performs model
// calls and is deterministic for a given index/session state. injected holds
// item ids (and "lineage:<key>" markers) already delivered to this session
// (gate 1).
func SelectRecall(req RecallRequest, idx *RecallIndex, injected map[string]struct{}, now time.Time) RecallResponse {
	return SelectRecallWithStats(req, idx, nil, nil, injected, now)
}

// SelectRecallWithStats runs the unified recall pipeline using precomputed
// unfiltered corpus DF statistics (when available from live lookup) so hot
// index and live candidates share the exact same IDF weights.
func SelectRecallWithStats(req RecallRequest, idx *RecallIndex, extras []RecallItem, stats *RecallCorpusStats, injected map[string]struct{}, now time.Time) RecallResponse {
	return SelectRecallWithFilter(req, idx, nil, extras, stats, injected, now)
}

// SelectRecallWithFilter runs SelectRecallWithStats after passing hot-index
// candidates through filterHot (when non-nil) before domain gating, ranking,
// explicit expansion, and O(1) tool_error selection.
func SelectRecallWithFilter(req RecallRequest, idx *RecallIndex, filterHot func(RecallItem) (RecallItem, bool), extras []RecallItem, stats *RecallCorpusStats, injected map[string]struct{}, now time.Time) RecallResponse {
	start := time.Now()
	resp := RecallResponse{Items: []RecallItem{}, Warnings: []string{}}
	tr := &RecallTrace{Trigger: req.Trigger, RuleOnly: true, RejectReasons: map[string]int{}}
	if idx == nil && len(extras) == 0 {
		resp.Warnings = append(resp.Warnings, "recall_index_unavailable")
		tr.ElapsedUS = time.Since(start).Microseconds()
		resp.TraceID = recallTraceID(req, tr)
		return resp
	}

	trigger := req.Trigger
	if !ValidRecallTrigger(trigger) {
		trigger = RecallTriggerTurnOpen
	}
	req.Trigger = trigger

	var baseItems []RecallItem
	if idx != nil {
		baseItems = idx.ItemsView()
		if filterHot != nil && len(baseItems) > 0 {
			baseItems = filterHotRecallItems(baseItems, filterHot)
		}
	}
	pool := baseItems
	if len(extras) > 0 {
		merged := make([]RecallItem, 0, len(pool)+len(extras))
		seenID := make(map[string]bool, len(pool))
		for _, it := range pool {
			seenID[it.ID] = true
			merged = append(merged, it)
		}
		for _, it := range extras {
			if !seenID[it.ID] {
				seenID[it.ID] = true
				merged = append(merged, it)
			}
		}
		pool = merged
	}

	// Gate 0: domain hard wall. Health never enters automatic recall; life
	// facts require the private owner space; work requests never pull life.
	eligible := filterRecallDomain(pool, req)

	// Explicit expansion path (miss_retry by ids / catalog handle). Still passes
	// privacy wall, anti-repeat, dedup, per-kind quotas, and the miss-retry byte
	// cap, while bypassing the global RecallDefaultMaxItems=3 cap so explicitly
	// named IDs are not silently truncated.
	if trigger == RecallTriggerMissRetry && (len(req.ItemIDs) > 0 || strings.TrimSpace(req.CatalogHandle) != "") {
		candidates := expandRecallExplicit(req, eligible)
		candidates = filterInjected(candidates, req, injected, tr)
		candidates = dedupRecallItems(candidates, tr)
		items := arbitrateRecallBudget(candidates, recallTotalCap(RecallTriggerMissRetry, req.MaxBytes), 0, req.TensionActive, false, tr)
		resp.Items = items
		resp.TotalBytes = sumRenderBytes(items)
		tr.Selected = len(items)
		tr.ElapsedUS = time.Since(start).Microseconds()
		resp.TraceID = recallTraceID(req, tr)
		return resp
	}

	dfCorpus := baseItems
	if len(dfCorpus) == 0 {
		dfCorpus = eligible
	}

	var candidates []RecallItem
	switch trigger {
	case RecallTriggerToolError:
		candidates = selectToolErrorO1(req, idx, eligible, extras, tr)
	case RecallTriggerPhaseShift:
		candidates = rankRecallCandidates(req, eligible, dfCorpus, stats, injected, 12, tr)
	case RecallTriggerMissRetry:
		candidates = rankRecallCandidates(req, eligible, dfCorpus, stats, injected, 24, tr)
	default: // turn_open
		candidates = rankRecallCandidates(req, eligible, dfCorpus, stats, injected, 24, tr)
	}

	tr.Candidates = len(candidates)

	// Gate 2: lineage + bigram cross-kind dedup.
	candidates = dedupRecallItems(candidates, tr)
	tr.AfterDedup = len(candidates)

	// Gate 1: session anti-repeat (exclude_ids plus the book).
	candidates = filterInjected(candidates, req, injected, tr)

	// Budget arbitration with per-kind quotas, global dynamic item cap, and
	// tension downgrade.
	totalCap := recallTotalCap(trigger, req.MaxBytes)
	items := arbitrateRecallBudget(candidates, totalCap, RecallDefaultMaxItems, req.TensionActive, trigger == RecallTriggerToolError, tr)

	// tool_error enforces the hard per-antidote 256 B ceiling unconditionally.
	if trigger == RecallTriggerToolError {
		items = capToolErrorItems(items)
	}

	resp.Items = items
	resp.TotalBytes = sumRenderBytes(items)
	tr.Selected = len(items)
	tr.ElapsedUS = time.Since(start).Microseconds()
	if tr.ElapsedUS > 5000 {
		resp.Warnings = append(resp.Warnings, "recall_rule_slow")
	}
	resp.TraceID = recallTraceID(req, tr)
	return resp
}

// recallTotalCap resolves the per-trigger dynamic total ceiling.
func recallTotalCap(trigger string, override int) int {
	capBytes := RecallDefaultTotalBytes
	switch trigger {
	case RecallTriggerPhaseShift:
		capBytes = RecallPhaseShiftTotalBytes
	case RecallTriggerMissRetry:
		capBytes = RecallMissRetryTotalBytes
	case RecallTriggerToolError:
		capBytes = RecallToolErrorItemMaxBytes
	}
	if override > 0 {
		if override > RecallDefaultTotalBytes {
			override = RecallDefaultTotalBytes
		}
		if override < 128 {
			override = 128
		}
		capBytes = override
	}
	return capBytes
}

func filterRecallDomain(items []RecallItem, req RecallRequest) []RecallItem {
	allowLife := RecallRequestAllowsLife(req)
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		if req.ExitQuarantine.Has(it.ID) {
			continue
		}
		spBuf := [1]string{it.OriginSpace}
		var spaces []string
		if it.OriginSpace != "" {
			spaces = spBuf[:]
		}
		var entBuf [16]string
		ents := append(entBuf[:0], it.SourceRef, it.ID, it.LineageKey, it.SubKind)
		var buf [12]string
		texts := append(append(append(buf[:0], it.Text, it.DoInstead), it.Steps...), it.AntiPatterns...)
		if it.Triggers != nil {
			ents = append(ents, it.Triggers.Entities...)
			ents = append(ents, it.Triggers.ToolScopes...)
			ents = append(ents, it.Triggers.ErrorSigs...)
			if it.Triggers.TaskHint != "" {
				texts = append(texts, it.Triggers.TaskHint)
			}
		}
		cls := ClassifyRecallPrivacy(RecallPrivacyInput{Domain: it.Domain, OriginSpaces: spaces, Entities: ents, Texts: texts, SpaceDomains: req.SpaceDomains})
		if cls == RecallPrivacyBlock || (cls == RecallPrivacyOwnerPrivate && !allowLife) {
			continue
		}
		out = append(out, it)
	}
	return out
}

func filterHotRecallItems(items []RecallItem, filterHot func(RecallItem) (RecallItem, bool)) []RecallItem {
	var out []RecallItem
	for i, it := range items {
		next, ok := filterHot(it)
		if ok && next.Domain == it.Domain && next.OriginSpace == it.OriginSpace {
			if out != nil {
				out = append(out, next)
			}
			continue
		}
		if out == nil {
			out = make([]RecallItem, i, len(items))
			copy(out, items[:i])
		}
		if ok {
			out = append(out, next)
		}
	}
	if out != nil {
		return out
	}
	return items
}

// selectToolErrorO1 performs bounded O(1) inverted-index lookups and then
// applies the domain wall to every candidate before choosing the best one. It
// never falls back to fuzzy scanning.
func selectToolErrorO1(req RecallRequest, idx *RecallIndex, eligible, extras []RecallItem, tr *RecallTrace) []RecallItem {
	scope := normalizeToolScope(req.ToolScopes)
	sig := NormalizeErrorSignature(req.ErrorSig)
	if scope == "" || sig == "" {
		return nil
	}
	if isBlacklistedToolScope(scope) {
		tr.RejectReasons["blacklisted_tool_scope"]++
		return nil
	}
	eligibleByID := make(map[string]RecallItem, len(eligible))
	for _, it := range eligible {
		eligibleByID[it.ID] = it
	}
	cands := idx.LookupToolErrorCandidates(scope, sig)
	if len(extras) > 0 {
		cands = appendMatchingToolErrorExtras(cands, extras, scope, sig)
	}
	var best RecallItem
	bestScore := -1
	found := false
	for _, hit := range cands {
		it, ok := eligibleByID[hit.ID]
		if !ok {
			continue // domain wall or live validation excluded this candidate
		}
		score := 0
		if it.Verified {
			score += 10
		}
		if it.Rank > best.Rank {
			score += it.Rank
		}
		if !found || score > bestScore {
			best, bestScore, found = it, score, true
		}
	}
	if !found {
		return nil
	}
	return []RecallItem{best}
}

func appendMatchingToolErrorExtras(cands, extras []RecallItem, scope, sig string) []RecallItem {
	reqPrefs := signaturePrefixes(sig)
	matchesSig := func(itemSig string) bool {
		esg := NormalizeErrorSignature(itemSig)
		if esg == "" {
			return false
		}
		if esg == sig {
			return true
		}
		for _, p := range reqPrefs {
			if p == esg {
				return true
			}
		}
		for _, p := range signaturePrefixes(esg) {
			if p == sig {
				return true
			}
		}
		return false
	}
	hasID := func(id string) bool {
		for _, c := range cands {
			if c.ID == id {
				return true
			}
		}
		return false
	}
	for _, it := range extras {
		if NormalizeRecallKind(it.Kind) != RecallKindToolPitfall || it.Triggers == nil || hasID(it.ID) {
			continue
		}
		scopeOK := false
		for _, sc := range it.Triggers.ToolScopes {
			if normalizeToolScope([]string{sc}) == scope {
				scopeOK = true
				break
			}
		}
		if !scopeOK {
			continue
		}
		sigOK := false
		for _, es := range it.Triggers.ErrorSigs {
			if matchesSig(es) {
				sigOK = true
				break
			}
		}
		if sigOK {
			cands = append(cands, it)
		}
	}
	return cands
}

// rankRecallCandidates applies deterministic IDF relevance scoring and returns
// at most limit candidates, sorted by relevance score desc (base Rank only
// breaks near-ties).
func rankRecallCandidates(req RecallRequest, items, dfCorpus []RecallItem, stats *RecallCorpusStats, injected map[string]struct{}, limit int, tr *RecallTrace) []RecallItem {
	wantKinds := normalizeKindFilter(req.Kinds)
	queryTerms, occRuns := TokenizeRecallQueryTerms(req.Query)
	taskType := strings.ToLower(strings.TrimSpace(req.TaskType))
	scopes := normalizeToolScopes(req.ToolScopes)
	entities, projects := NormalizeRecallRequestAnchors(req.Entities, req.Projects)
	// Non-empty query text or anchor-only request (without task_type) that yields
	// zero valid terms/anchors (e.g. stopwords, punctuation, single CJK rune, or
	// opaque machine refs) must return empty rather than falling back to unranked
	// base scores.
	hasRawAnchor := hasNonEmptyRecallInput(req.Entities) || hasNonEmptyRecallInput(req.Projects) || hasNonEmptyRecallInput(req.ToolScopes)
	if (strings.TrimSpace(req.Query) != "" || (hasRawAnchor && taskType == "")) &&
		len(queryTerms) == 0 && len(scopes) == 0 && len(entities) == 0 && len(projects) == 0 {
		tr.RejectReasons["empty_query_terms"]++
		return nil
	}
	var qm RecallTokenMatcher
	if len(queryTerms) > 0 || len(entities) > 0 || len(projects) > 0 {
		qm = NewRecallTokenMatcher(queryTerms, entities, projects)
	}
	termWeights, effDFs, effTotalDocs := computeRecallTermWeights(queryTerms, occRuns, &qm, dfCorpus, stats)
	var entDFBuf, projDFBuf [16]int
	for i, ent := range entities {
		if stats != nil && stats.EntityDF != nil {
			entDFBuf[i] = stats.EntityDF[ent]
		}
	}
	for i, p := range projects {
		if stats != nil && stats.ProjectDF != nil {
			projDFBuf[i] = stats.ProjectDF[p]
		}
	}
	scorer := NewRecallContentScorer(queryTerms, termWeights, effDFs, entDFBuf[:len(entities)], projDFBuf[:len(projects)], effTotalDocs)
	hasContentQuery := len(queryTerms) > 0 || len(scopes) > 0 || len(entities) > 0 || len(projects) > 0

	type scored struct {
		it    RecallItem
		score int
	}
	rows := make([]scored, 0, len(items))
	var tBuf [32]string
	for i := range items {
		it := items[i]
		if len(wantKinds) > 0 && !containsString(wantKinds, NormalizeRecallKind(it.Kind)) {
			continue
		}
		if isBlacklistedItem(it) {
			tr.RejectReasons["blacklisted_item"]++
			continue
		}
		s := ruleScoreWithScorer(&it, taskType, hasContentQuery, &qm, &scorer, tBuf[:0], scopes)
		if s <= 0 {
			tr.RejectReasons["no_signal_match"]++
			continue
		}
		rows = append(rows, scored{it: it, score: s})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].score != rows[j].score {
			return rows[i].score > rows[j].score
		}
		if rows[i].it.Rank != rows[j].it.Rank {
			return rows[i].it.Rank > rows[j].it.Rank
		}
		return rows[i].it.ID < rows[j].it.ID
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]RecallItem, 0, len(rows))
	for _, r := range rows {
		r.it.Score = r.score
		out = append(out, r.it)
	}
	return out
}

func computeRecallTermWeights(queryTerms []RecallQueryTerm, occRuns [][]int, qm *RecallTokenMatcher, dfCorpus []RecallItem, stats *RecallCorpusStats) ([]int, []int, int) {
	if len(queryTerms) == 0 {
		total := len(dfCorpus)
		if stats != nil && stats.TotalDocs > total {
			total = stats.TotalDocs
		}
		return nil, nil, total
	}
	weights := make([]int, len(queryTerms))
	effDFs := make([]int, len(queryTerms))
	hotDF := make([]int, len(queryTerms))
	var tBuf [32]string
	for i := range dfCorpus {
		texts := ExtractRecallMatchText(tBuf[:0], nil, nil, &dfCorpus[i], nil)
		tMask, _, _ := qm.Match(texts)
		for m := tMask; m != 0; m &= m - 1 {
			hotDF[bits.TrailingZeros64(m)]++
		}
	}
	if stats != nil && stats.TotalDocs > 0 && len(stats.TermDF) == len(queryTerms) {
		total := stats.TotalDocs
		if len(dfCorpus) > total {
			total = len(dfCorpus)
		}
		for i := range queryTerms {
			effDF := stats.TermDF[i]
			if hotDF[i] > effDF {
				effDF = hotDF[i]
			}
			effDFs[i] = effDF
			weights[i] = RecallTermIDFWeight(effDF, total)
		}
		if total >= 500 {
			SuppressRecallBigramValleys(occRuns, effDFs, weights)
		}
		return weights, effDFs, total
	}
	totalDocs := len(dfCorpus)
	if totalDocs == 0 {
		for i := range weights {
			effDFs[i] = 1
			weights[i] = RecallTermIDFWeight(1, 1)
		}
		return weights, effDFs, 1
	}
	for i := range queryTerms {
		effDFs[i] = hotDF[i]
		weights[i] = RecallTermIDFWeight(hotDF[i], totalDocs)
	}
	if totalDocs >= 500 {
		SuppressRecallBigramValleys(occRuns, effDFs, weights)
	}
	return weights, effDFs, totalDocs
}

// IsOpaqueRecallRef reports whether s is a machine-generated reference token
// (e.g. "people/lark-..." or an 8+-digit numeric ID) that should not match
// free-text query tokens directly.
func IsOpaqueRecallRef(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasPrefix(s, "people/lark-") || strings.HasPrefix(s, "person:lark-") || strings.HasPrefix(s, "n-") {
		return true
	}
	digits := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			if digits++; digits >= 8 {
				return true
			}
		} else {
			digits = 0
		}
	}
	return false
}

func appendNonEmpty(dst []string, vals ...string) []string {
	for _, v := range vals {
		if v != "" {
			dst = append(dst, v)
		}
	}
	return dst
}

// AppendEntryEntityAnchors appends non-opaque entity identifiers and resolved
// display/alias names from e into dst. Shared by ExtractRecallMatchText and
// entry-to-RecallSource entity derivation.
func AppendEntryEntityAnchors(dst []string, e *entry.Entry, entityNames map[string][]string) []string {
	add := func(s string) {
		if s == "" {
			return
		}
		if !IsOpaqueRecallRef(s) {
			dst = append(dst, s)
		}
		if len(entityNames) == 0 {
			return
		}
		names, ok := entityNames[s]
		if !ok {
			if k := strings.ToLower(strings.TrimSpace(s)); k != s {
				names = entityNames[k]
			}
		}
		for _, alias := range names {
			if alias != "" && !IsOpaqueRecallRef(alias) {
				dst = append(dst, alias)
			}
		}
	}
	for _, s := range [...]string{e.Object, e.Subject, e.Target, e.Person, e.Impact.Object} {
		add(s)
	}
	for i := range e.Scopes {
		name := e.Scopes[i].Name
		if name == "" {
			continue
		}
		if k := strings.ToLower(strings.TrimSpace(string(e.Scopes[i].Kind))); k != "" && k != "global" {
			add(k + ":" + name)
		}
		add(name)
	}
	return appendNonEmpty(dst, e.ObservedSceneTypes...)
}

// ExtractRecallMatchText is the single shared extractor for uniform matchable
// text across live *entry.Entry records, sidecar RecallSource records, and
// hot-index RecallItem records. Pass a stack-backed slice for zero-alloc scans.
func ExtractRecallMatchText(buf []string, e *entry.Entry, src *RecallSource, it *RecallItem, entityNames map[string][]string) []string {
	texts := buf[:0]
	switch {
	case e != nil:
		texts = appendNonEmpty(texts, e.OriginVersion, e.TaskHint)
		texts = AppendEntryEntityAnchors(texts, e, entityNames)
		text := e.Text
		if e.User != nil && e.User.Text != "" {
			text = e.User.Text
		}
		texts = appendNonEmpty(texts, text, e.Situation, e.Choice, e.Fix, e.Pitfall)
		texts = appendNonEmpty(texts, e.Steps...)
		texts = appendNonEmpty(texts, e.AntiPatterns...)
	case src != nil:
		texts = appendNonEmpty(texts, src.SourceRef, src.TaskHint, src.Object)
		texts = appendNonEmpty(texts, src.Entities...)
		texts = appendNonEmpty(texts, src.Text, src.Situation, src.Choice, src.Fix, src.Pitfall)
		texts = appendNonEmpty(texts, src.Steps...)
		texts = appendNonEmpty(texts, src.AntiPatterns...)
	case it != nil:
		texts = appendNonEmpty(texts, it.SourceRef)
		if it.Triggers != nil {
			texts = appendNonEmpty(texts, it.Triggers.TaskHint)
			texts = appendNonEmpty(texts, it.Triggers.Entities...)
		}
		texts = appendNonEmpty(texts, it.Text, it.DoInstead)
		texts = appendNonEmpty(texts, it.Steps...)
		texts = appendNonEmpty(texts, it.AntiPatterns...)
	}
	return texts
}

type recallTokenSet struct {
	tokens       [64]string
	needBoundary [64]bool
	first        [256]uint64
	second       [256]uint64
	hasASCII     bool
	nonASCII     uint64  // terms compared byte for byte, without ASCII case folding
	keyEnd       [64]int // where the two table bytes of a non-ASCII term end
}

func (s *recallTokenSet) add(idx int, tokLower string) {
	tokLower = strings.ToLower(tokLower)
	if idx < 0 || idx >= 64 || len(tokLower) < 2 {
		return
	}
	s.tokens[idx] = tokLower
	bit := uint64(1) << uint(idx)
	if !isAllASCII(tokLower) {
		s.nonASCII |= bit
		// Key the term on the end of its last non-ASCII rune. Up to 64 CJK runes share their first two bytes, and an
		// ASCII tail would match all over English text.
		end := len(tokLower)
		for tokLower[end-1] < 0x80 {
			end--
		}
		if tokLower[end-2] >= 0xC0 { // a two-byte rune such as an accented letter is frequent in its own language: pair it with a neighbor
			if end > 2 {
				end--
			} else if end < len(tokLower) {
				end++
			}
		}
		s.keyEnd[idx] = end
		s.first[tokLower[end-2]] |= bit
		s.second[tokLower[end-1]] |= bit
		return
	}
	s.hasASCII = true
	s.needBoundary[idx] = len(tokLower) <= 3 && isPureASCIIWord(tokLower)
	for pos, tbl := range [2]*[256]uint64{&s.first, &s.second} {
		b := tokLower[pos]
		tbl[b] |= bit
		if b >= 'a' && b <= 'z' {
			tbl[b-('a'-'A')] |= bit
		}
	}
}

func (s *recallTokenSet) matchSlice(texts []string, matched uint64) uint64 {
	for _, hay := range texts {
		if !s.hasASCII { // strings.Contains skips through long ASCII texts far faster than a table scan
			for m := s.nonASCII &^ matched; m != 0; m &= m - 1 {
				if strings.Contains(hay, s.tokens[bits.TrailingZeros64(m)]) {
					matched |= m & -m
				}
			}
			continue
		}
		for i, limit := 0, len(hay)-2; i <= limit; i++ {
			hits := s.first[hay[i]] & s.second[hay[i+1]] &^ matched
			if hits == 0 {
				continue
			}
			for m := hits & s.nonASCII; m != 0; m &= m - 1 {
				idx := bits.TrailingZeros64(m)
				if start := i + 2 - s.keyEnd[idx]; start >= 0 && strings.HasPrefix(hay[start:], s.tokens[idx]) {
					matched |= m & -m
				}
			}
			for m := hits &^ s.nonASCII; m != 0; m &= m - 1 {
				idx := bits.TrailingZeros64(m)
				tok := s.tokens[idx]
				end := i + len(tok)
				if end > len(hay) {
					continue
				}
				if s.needBoundary[idx] && ((i > 0 && isRecallASCIIAlphaNum(hay[i-1])) || (end < len(hay) && isRecallASCIIAlphaNum(hay[end]))) {
					continue
				}
				if hasPrefixASCIIFold(hay[i+2:], tok[2:]) {
					matched |= m & -m
				}
			}
		}
	}
	return matched
}

// RecallTokenMatcher matches up to 64 query terms, 16 entities, and 16 projects
// against a uniform text slice in a single zero-allocation pass.
type RecallTokenMatcher struct {
	querySet, structSet recallTokenSet
	hasQuery, hasStruct bool
}

// NewRecallTokenMatcher compiles query terms, entities, and projects into a
// stack-friendly single-pass matcher.
func NewRecallTokenMatcher(qTerms []RecallQueryTerm, ents, projs []string) RecallTokenMatcher {
	var m RecallTokenMatcher
	for i := 0; i < len(qTerms) && i < 64; i++ {
		if len(qTerms[i].Token) >= 2 {
			m.querySet.add(i, qTerms[i].Token)
			m.hasQuery = true
		}
	}
	for i := 0; i < len(ents) && i < 16; i++ {
		if len(ents[i]) >= 2 {
			m.structSet.add(i, ents[i])
			m.hasStruct = true
		}
	}
	for i := 0; i < len(projs) && i < 16; i++ {
		if len(projs[i]) >= 2 {
			m.structSet.add(16+i, projs[i])
			m.hasStruct = true
		}
	}
	return m
}

// Match returns the query-term match mask plus entity and project match masks
// across texts.
func (m *RecallTokenMatcher) Match(texts []string) (termMask uint64, entMask, projMask uint16) {
	if m.hasQuery {
		termMask = m.querySet.matchSlice(texts, 0)
	}
	if m.hasStruct {
		sm := m.structSet.matchSlice(texts, 0)
		entMask, projMask = uint16(sm), uint16(sm>>16)
	}
	return termMask, entMask, projMask
}

func ruleScore(it RecallItem, taskType string, queryTerms, scopes, entities, projects []string) int {
	scopes = normalizeToolScopes(scopes)
	entities, projects = NormalizeRecallRequestAnchors(entities, projects)
	var qts []RecallQueryTerm
	var weights, termDF []int
	if len(queryTerms) > 0 {
		qts = make([]RecallQueryTerm, len(queryTerms))
		weights = make([]int, len(queryTerms))
		termDF = make([]int, len(queryTerms))
		for i, t := range queryTerms {
			qts[i] = RecallQueryTerm{Token: t}
			weights[i] = RecallTermIDFWeight(1, 1)
			termDF[i] = 1
		}
	}
	qm := NewRecallTokenMatcher(qts, entities, projects)
	var entDFBuf, projDFBuf [16]int
	scorer := NewRecallContentScorer(qts, weights, termDF, entDFBuf[:len(entities)], projDFBuf[:len(projects)], 0)
	hasContentQuery := len(qts) > 0 || len(scopes) > 0 || len(entities) > 0 || len(projects) > 0
	var tBuf [32]string
	return ruleScoreWithScorer(&it, taskType, hasContentQuery, &qm, &scorer, tBuf[:0], scopes)
}

func ruleScoreWithScorer(it *RecallItem, taskType string, hasContentQuery bool, qm *RecallTokenMatcher, scorer *RecallContentScorer, tBuf, scopes []string) int {
	hasExplicitSignal := hasContentQuery || taskType != ""

	taskSignal := 0
	exactTaskMatch := false
	if taskType != "" {
		if strings.EqualFold(it.TaskType, taskType) ||
			(it.Triggers != nil && containsString(normalizeList(it.Triggers.TaskTypes), taskType)) {
			exactTaskMatch = true
			taskSignal = 60
		} else if aff := taskTypeAffinityScore(*it, taskType); aff > 0 {
			taskSignal = aff
		}
	}

	contentScore := 0
	if hasContentQuery {
		scopeHits := 0
		if it.Triggers != nil {
			for _, sc := range scopes {
				if scopeMatches(*it, sc) {
					scopeHits++
				}
			}
		}
		texts := ExtractRecallMatchText(tBuf, nil, nil, it, nil)
		termMask, entMask, projMask := qm.Match(texts)
		var ok bool
		contentScore, ok = scorer.Score(termMask, entMask, projMask, scopeHits)
		if !ok {
			return 0
		}
	} else if hasExplicitSignal && taskSignal == 0 {
		return 0
	}

	k := NormalizeRecallKind(it.Kind)
	// Base Rank (700..760) is compressed into a small tiebreaker (0..30) so
	// relevance strictly governs ordering and base rank only breaks near-ties.
	rankTie := (it.Rank - 700) / 2
	if rankTie < 0 {
		rankTie = 0
	}
	if rankTie > 30 {
		rankTie = 30
	}
	verifiedBonus := 0
	if it.Verified {
		verifiedBonus = 15
	}
	kindBonus := recallKindTaskBonus(k, taskType)
	if !hasContentQuery {
		// Pure task_type or bare domain-only request (no query text).
		base := 100
		if exactTaskMatch {
			base += 10
		}
		return base + taskSignal + kindBonus + rankTie + verifiedBonus
	}
	score := contentScore + taskSignal + kindBonus + rankTie + verifiedBonus
	if exactTaskMatch {
		score += 10
	}
	return score
}

func taskTypeAffinityScore(it RecallItem, taskType string) int {
	if NormalizeRecallKind(it.Kind) != RecallKindStanceTension {
		return 0
	}
	itTT := strings.ToLower(strings.TrimSpace(it.TaskType))
	if (taskType == "open_deliberation" && (itTT == "solution_design" || itTT == "problem_discovery")) ||
		(taskType == "solution_design" && itTT == "open_deliberation") ||
		(taskType == "incident_debug" && itTT == "problem_discovery") {
		return 25
	}
	return 0
}

var kindTaskBonuses = map[string]map[string]int{
	"open_deliberation": {RecallKindStanceTension: 16, RecallKindPersonProfile: 12, RecallKindRuleScoped: 10, RecallKindWorkflowCard: 10},
	"personal_affair":   {RecallKindEntityFact: 14, RecallKindPersonProfile: 14, RecallKindWorkflowCard: 12, RecallKindStanceTension: 10},
	"cross_party_coord": {RecallKindPersonProfile: 14, RecallKindWorkflowCard: 12, RecallKindRuleScoped: 12, RecallKindEntityFact: 10},
	"":                  {RecallKindWorkflowCard: 12, RecallKindToolPitfall: 10, RecallKindStanceTension: 8, RecallKindRuleScoped: 6},
}

func recallKindTaskBonus(kind, taskType string) int {
	if m, ok := kindTaskBonuses[taskType]; ok {
		return m[kind]
	}
	return kindTaskBonuses[""][kind]
}

// ContainsQueryToken matches a lower-cased query token against lower-cased
// haystack text. Short pure-ASCII tokens (<=3 bytes, e.g. "id", "ci") require
// ASCII word boundaries so they do not false-match inside longer words like
// "uuid" or "decision".
func ContainsQueryToken(hay, tok string) bool {
	return ContainsQueryTokenFold(hay, tok)
}

// ContainsQueryTokenFold matches a pre-lowercased query token against raw
// haystack text without allocating a lower-cased copy of haystack.
func ContainsQueryTokenFold(hay, tokLower string) bool {
	if hay == "" || tokLower == "" || len(tokLower) > len(hay) {
		return false
	}
	if !isAllASCII(tokLower) {
		return strings.Contains(hay, tokLower)
	}
	needBoundary := len(tokLower) <= 3 && isPureASCIIWord(tokLower)
	first := tokLower[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	for i, limit := 0, len(hay)-len(tokLower); i <= limit; i++ {
		if hay[i] != first && hay[i] != firstUpper {
			continue
		}
		if needBoundary && ((i > 0 && isRecallASCIIAlphaNum(hay[i-1])) || (i+len(tokLower) < len(hay) && isRecallASCIIAlphaNum(hay[i+len(tokLower)]))) {
			continue
		}
		if hasPrefixASCIIFold(hay[i+1:], tokLower[1:]) {
			return true
		}
	}
	return false
}

func isAllASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return len(s) > 0
}

func isPureASCIIWord(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isRecallASCIIAlphaNum(s[i]) {
			return false
		}
	}
	return len(s) > 0
}

func isRecallASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// dedupRecallItems applies lineage equality first, then bigram Jaccard. When a
// duplicate is found the higher-priority kind survives as the base; the kept
// bigram set and lineage index are refreshed so later comparisons use it.
func dedupRecallItems(items []RecallItem, tr *RecallTrace) []RecallItem {
	out := make([]RecallItem, 0, len(items))
	sets := make([]norm.BigramSet, 0, len(items))
	lineageSeen := map[string]int{}

	for _, it := range items {
		cur := norm.NewBigramSet(it.Text)
		lk := strings.TrimSpace(it.LineageKey)

		// Gate 2a: lineage key. The mapping is only ever written to an index
		// that exists in out (after append or after a bigram merge), never to a
		// pre-append len(out) that a later Gate 2b merge would leave stale.
		if lk != "" {
			if prior, ok := lineageSeen[lk]; ok {
				if recallKindPriority(it.Kind) > recallKindPriority(out[prior].Kind) {
					out[prior] = mergeRecallWinner(it, out[prior])
					sets[prior] = cur
				}
				tr.RejectReasons["dup_lineage"]++
				continue
			}
		}

		// Gate 2b: bigram Jaccard against kept items.
		dup := -1
		for j := range out {
			if norm.JaccardSetsAtLeast(cur, sets[j], RecallDedupJaccard) {
				dup = j
				break
			}
		}
		if dup >= 0 {
			if recallKindPriority(it.Kind) > recallKindPriority(out[dup].Kind) {
				out[dup] = mergeRecallWinner(it, out[dup])
				sets[dup] = cur
			}
			// Bind this lineage to the surviving index so a later item sharing
			// the key merges at the right place rather than a stale index.
			if lk != "" {
				if _, recorded := lineageSeen[lk]; !recorded {
					lineageSeen[lk] = dup
				}
			}
			tr.RejectReasons["dup_bigram"]++
			continue
		}
		out = append(out, it)
		sets = append(sets, cur)
		if lk != "" {
			lineageSeen[lk] = len(out) - 1
		}
	}
	return out
}

// mergeRecallWinner returns keep as the base and fills any missing richer
// fields from drop. The caller guarantees keep is the higher-priority item.
func mergeRecallWinner(keep, drop RecallItem) RecallItem {
	if len(drop.Steps) > len(keep.Steps) {
		keep.Steps = drop.Steps
	}
	if keep.ExpandBody == "" {
		keep.ExpandBody = drop.ExpandBody
	}
	if keep.LineageKey == "" {
		keep.LineageKey = drop.LineageKey
	}
	if keep.Triggers == nil {
		keep.Triggers = drop.Triggers
	}
	if keep.DoInstead == "" {
		keep.DoInstead = drop.DoInstead
	}
	return keep
}

// recallKindPriority decides which duplicate survives. Execution steps win
// for workflow questions; value forks keep stance; hard redlines live in the
// resident nucleus and are never in this dynamic pool.
var kindPriorityMap = map[string]int{
	RecallKindWorkflowCard: 5, RecallKindToolPitfall: 4, RecallKindStanceTension: 4,
	RecallKindRuleScoped: 3, RecallKindEntityFact: 2, RecallKindPersonProfile: 2,
}

func recallKindPriority(k string) int {
	if p := kindPriorityMap[NormalizeRecallKind(k)]; p > 0 {
		return p
	}
	return 1
}

func filterInjected(items []RecallItem, req RecallRequest, injected map[string]struct{}, tr *RecallTrace) []RecallItem {
	exclude := map[string]struct{}{}
	for _, id := range req.ExcludeIDs {
		exclude[strings.TrimSpace(id)] = struct{}{}
	}
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		if _, ok := exclude[it.ID]; ok {
			tr.RejectReasons["excluded_request"]++
			continue
		}
		if _, ok := injected[it.ID]; ok {
			tr.RejectReasons["repeat_session"]++
			continue
		}
		if it.LineageKey != "" {
			if _, ok := injected["lineage:"+it.LineageKey]; ok {
				tr.RejectReasons["repeat_lineage"]++
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

// arbitrateRecallBudget enforces per-kind quotas, optional global item cap,
// and the total byte ceiling.
func arbitrateRecallBudget(items []RecallItem, totalCap, maxItems int, tensionActive, toolError bool, tr *RecallTrace) []RecallItem {
	if toolError {
		return items // single precise item; hard cap applied separately
	}
	quotas := map[string]struct {
		maxItems int
		maxBytes int
	}{
		RecallKindWorkflowCard:  {RecallWorkflowMaxItems, RecallWorkflowMaxBytes},
		RecallKindToolPitfall:   {2, RecallToolOpenMaxBytes},
		RecallKindStanceTension: {2, 600},
		RecallKindRuleScoped:    {2, RecallRuleScopedMaxBytes},
		RecallKindEntityFact:    {4, RecallEntityFactMaxBytes},
		RecallKindPersonProfile: {2, RecallPersonMaxBytes},
	}
	if tensionActive {
		quotas[RecallKindWorkflowCard] = struct {
			maxItems int
			maxBytes int
		}{RecallWorkflowTensionMaxItems, RecallWorkflowTensionMaxBytes}
	}

	usedKindBytes := map[string]int{}
	usedKindItems := map[string]int{}
	totalUsed := 0
	initCap := len(items)
	if maxItems > 0 && initCap > maxItems {
		initCap = maxItems
	}
	out := make([]RecallItem, 0, initCap)
	for _, it := range items {
		if maxItems > 0 && len(out) >= maxItems {
			tr.RejectReasons["total_item_cap"]++
			break
		}
		k := NormalizeRecallKind(it.Kind)
		q := quotas[k]
		b := renderBytes(it)
		if q.maxItems > 0 && usedKindItems[k] >= q.maxItems {
			tr.RejectReasons["kind_item_quota"]++
			continue
		}
		if q.maxBytes > 0 && usedKindBytes[k]+b > q.maxBytes {
			tr.RejectReasons["kind_byte_quota"]++
			continue
		}
		if totalUsed+b > totalCap {
			tr.RejectReasons["total_byte_cap"]++
			continue
		}
		out = append(out, it)
		usedKindBytes[k] += b
		usedKindItems[k]++
		totalUsed += b
	}
	return out
}

// capToolErrorItems unconditionally guarantees every returned tool-error card
// renders within RecallToolErrorItemMaxBytes.
func capToolErrorItems(items []RecallItem) []RecallItem {
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		out = append(out, capToolErrorItem(it))
	}
	return out
}

func capToolErrorItem(it RecallItem) RecallItem {
	const limit = RecallToolErrorItemMaxBytes
	it.Text = truncateBytes(it.Text, 120)
	if it.DoInstead != "" {
		doMax := limit - len(it.Text) - 4 // "Do: " allowance
		if doMax < 0 {
			doMax = 0
		}
		it.DoInstead = truncateBytes(it.DoInstead, doMax)
	}
	// Final hard safety net for any accounting edge.
	for renderBytes(it) > limit {
		if len(it.DoInstead) > 0 {
			it.DoInstead = truncateBytes(it.DoInstead, len(it.DoInstead)-1)
		} else {
			it.Text = truncateBytes(it.Text, len(it.Text)-1)
		}
	}
	return it
}

// expandRecallExplicit resolves explicit item ids and catalog handles. Handles
// may be an exact id/lineage key or a value-free bucket label
// (workflow task label, tool scope family, project slug, people/stance).
func expandRecallExplicit(req RecallRequest, items []RecallItem) []RecallItem {
	byID := map[string]RecallItem{}
	for _, it := range items {
		byID[it.ID] = it
	}
	var out []RecallItem
	seen := map[string]bool{}
	add := func(it RecallItem) {
		if seen[it.ID] {
			return
		}
		seen[it.ID] = true
		if it.ExpandBody != "" {
			it.Text = it.ExpandBody
		}
		out = append(out, it)
	}
	for _, id := range req.ItemIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if it, ok := byID[id]; ok {
			add(it)
			continue
		}
		for _, it := range items {
			if strings.EqualFold(it.LineageKey, id) {
				add(it)
				break
			}
		}
	}
	if h := strings.TrimSpace(req.CatalogHandle); h != "" {
		hn := strings.ToLower(h)
		for _, it := range items {
			if strings.EqualFold(it.ID, h) || strings.EqualFold(it.LineageKey, h) {
				add(it)
				continue
			}
			if catalogHandleMatches(it, hn) {
				add(it)
			}
		}
	}
	return out
}

// catalogHandleMatches reports whether a catalog handle names this item's
// bucket without exposing any slot value.
func catalogHandleMatches(it RecallItem, handleLower string) bool {
	switch NormalizeRecallKind(it.Kind) {
	case RecallKindWorkflowCard:
		tt := strings.ToLower(strings.TrimSpace(it.TaskType))
		if tt == "" && it.Triggers != nil && len(it.Triggers.TaskTypes) > 0 {
			tt = strings.ToLower(it.Triggers.TaskTypes[0])
		}
		if tt == handleLower || catalogTaskLabel(tt) == handleLower {
			return true
		}
	case RecallKindToolPitfall:
		if it.Triggers != nil {
			for _, sc := range it.Triggers.ToolScopes {
				ns := strings.ToLower(strings.TrimSpace(sc))
				if ns == handleLower || scopeFamily(ns) == handleLower {
					return true
				}
			}
		}
	case RecallKindStanceTension:
		switch handleLower {
		case "stance", "verified-stance", "stance_tension", "tension", "deliberation":
			return true
		}
	case RecallKindEntityFact:
		if it.Triggers != nil {
			for _, e := range it.Triggers.Entities {
				e = strings.ToLower(strings.TrimSpace(e))
				if e == handleLower || strings.HasSuffix(e, ":"+handleLower) {
					return true
				}
			}
		}
	case RecallKindRuleScoped:
		switch handleLower {
		case "rule", "rules", "rule_scoped", "guardrail", "guardrails":
			return true
		}
	case RecallKindPersonProfile:
		switch handleLower {
		case "people", "person", "key-people", "self-profile", "profile", "person_profile":
			return true
		}
	}
	return false
}

// ---- byte / identity helpers ----

func renderBytes(it RecallItem) int {
	// The compact one-line Text already carries the rendered steps/warning
	// chain for workflow cards; count Text plus the separate antidote field.
	n := len(it.Text)
	if it.Kind == RecallKindToolPitfall && it.DoInstead != "" {
		n += len(it.DoInstead) + 4 // "Do: " prefix allowance
	}
	return n
}

func sumRenderBytes(items []RecallItem) int {
	n := 0
	for _, it := range items {
		n += renderBytes(it)
	}
	return n
}

// RenderRecallItemBytes exports the arbitration byte accounting for session
// budget bookkeeping in the RPC layer.
func RenderRecallItemBytes(it RecallItem) int { return renderBytes(it) }

func recallTraceID(req RecallRequest, tr *RecallTrace) string {
	h := sha256.New()
	h.Write([]byte(req.SessionID))
	h.Write([]byte{0})
	h.Write([]byte(req.Trigger))
	h.Write([]byte{0})
	h.Write([]byte(req.Query))
	h.Write([]byte{0})
	h.Write([]byte(req.ErrorSig))
	h.Write([]byte{0})
	h.Write([]byte(tr.Trigger))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(tr.Candidates)))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(tr.Selected)))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

var recallQueryStopwords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "without": true,
	"that": true, "this": true, "these": true, "those": true, "from": true,
	"are": true, "was": true, "were": true, "not": true, "but": true,
	"have": true, "has": true, "had": true, "can": true, "will": true,
	"would": true, "should": true, "could": true, "into": true, "about": true,
	"your": true, "our": true, "they": true, "them": true, "their": true,
	"there": true, "what": true, "when": true, "where": true, "which": true,
	"who": true, "how": true, "why": true, "before": true, "after": true,
	"between": true, "through": true, "during": true, "instead": true,
	"rather": true, "using": true, "being": true, "other": true, "every": true,
	"still": true, "just": true, "only": true, "also": true, "more": true,
	"most": true, "some": true, "very": true, "much": true, "many": true,
	"such": true, "even": true, "both": true, "each": true, "than": true,
	"then": true,
}

// TokenizeRecallQuery splits a recall query into deduplicated lower-case ASCII
// words, hyphenated identifiers, and CJK bigrams, dropping common English
// stopwords and bare numeric literals so numbers do not false-match opaque IDs.
func TokenizeRecallQuery(q string) []string {
	return tokenizeRecallQuery(q)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func tokenizeRecallQuery(q string) []string {
	terms, _ := TokenizeRecallQueryTerms(q)
	if len(terms) == 0 {
		return nil
	}
	out := make([]string, len(terms))
	for i, t := range terms {
		out[i] = t.Token
	}
	return out
}

// TokenizeRecallQueryTerms returns deduplicated query terms with CJK run
// positions for non-overlapping span scoring, plus pre-dedup CJK occurrence
// run index sequences (occRuns) so valley suppression preserves true adjacency
// even when a bigram repeats across or within runs.
func TokenizeRecallQueryTerms(q string) ([]RecallQueryTerm, [][]int) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil, nil
	}
	var terms []RecallQueryTerm
	var occRuns [][]int
	seenIdx := map[string]int{}
	add := func(tok string, runID, pos int) int {
		if len(tok) < 2 || recallQueryStopwords[tok] || isAllDigits(tok) {
			return -1
		}
		if idx, ok := seenIdx[tok]; ok {
			return idx
		}
		if len(terms) >= 64 {
			return -1
		}
		idx := len(terms)
		seenIdx[tok] = idx
		terms = append(terms, RecallQueryTerm{Token: tok, RunID: runID, Pos: pos})
		return idx
	}
	var ascii strings.Builder
	var compact strings.Builder
	flushASCII := func() {
		if ascii.Len() >= 2 {
			add(ascii.String(), 0, 0)
		}
		ascii.Reset()
	}
	flushCompact := func() {
		if compact.Len() >= 2 {
			raw := strings.Trim(compact.String(), "-_:")
			if len(raw) >= 2 {
				add(raw, 0, 0)
				stripped := strings.NewReplacer("-", "", "_", "", ":", "").Replace(raw)
				if len(stripped) >= 2 && stripped != raw {
					add(stripped, 0, 0)
				}
			}
		}
		compact.Reset()
	}
	var cjk []rune
	nextRunID := 1
	flushCJK := func() {
		if len(cjk) >= 2 {
			runID := nextRunID
			nextRunID++
			run := make([]int, 0, len(cjk)-1)
			for i := 0; i+1 < len(cjk) && i < 48; i++ {
				run = append(run, add(string(cjk[i:i+2]), runID, i))
			}
			if len(run) > 0 {
				occRuns = append(occRuns, run)
			}
		}
		cjk = nil
	}
	for _, r := range q {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			if len(cjk) > 0 {
				flushCJK()
			}
			ascii.WriteRune(r)
			compact.WriteRune(r)
		case (r == '-' || r == '_' || r == ':') && compact.Len() > 0:
			flushASCII()
			compact.WriteRune(r)
		case r >= 0x4e00 && r <= 0x9fff:
			flushASCII()
			flushCompact()
			cjk = append(cjk, r)
		default:
			flushASCII()
			flushCompact()
			flushCJK()
		}
	}
	flushASCII()
	flushCompact()
	flushCJK()
	return terms, occRuns
}

func normalizeKindFilter(kinds []string) []string {
	var out []string
	for _, k := range kinds {
		nk := NormalizeRecallKind(k)
		if ValidRecallKind(nk) {
			out = append(out, nk)
		}
	}
	return out
}

const maxRecallRequestAnchors = 16

func hasNonEmptyRecallInput(in []string) bool {
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// NormalizeRecallRequestAnchors normalizes, deduplicates, filters opaque
// machine refs and sub-2-byte tokens, and caps request entities and projects
// (excluding any project already present in entities) so hot-index and live
// recall evaluate identical structured anchors.
func NormalizeRecallRequestAnchors(rawEntities, rawProjects []string) (entities, projects []string) {
	seen := make(map[string]struct{}, len(rawEntities)+len(rawProjects))
	for _, raw := range rawEntities {
		e := strings.ToLower(strings.TrimSpace(raw))
		if len(e) < 2 || IsOpaqueRecallRef(e) {
			continue
		}
		if _, dup := seen[e]; dup {
			continue
		}
		seen[e] = struct{}{}
		entities = append(entities, e)
		if len(entities) == maxRecallRequestAnchors {
			break
		}
	}
	for _, raw := range rawProjects {
		p := strings.ToLower(strings.TrimSpace(raw))
		if len(p) < 2 || IsOpaqueRecallRef(p) {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		projects = append(projects, p)
		if len(projects) == maxRecallRequestAnchors {
			break
		}
	}
	return entities, projects
}

func normalizeToolScopes(in []string) []string {
	var out []string
	for _, s := range in {
		if n := normalizeToolScope([]string{s}); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func normalizeToolScope(in []string) string {
	if len(in) == 0 {
		return ""
	}
	s := strings.ToLower(strings.TrimSpace(in[0]))
	s = strings.TrimPrefix(s, "tool:")
	return s
}

func normalizeEntities(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, e := range in {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return out
}

func normalizeList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func scopeMatches(it RecallItem, scope string) bool {
	if scope == "" || it.Triggers == nil {
		return false
	}
	for _, s := range it.Triggers.ToolScopes {
		ns := strings.ToLower(strings.TrimSpace(s))
		if ns == "" {
			continue
		}
		if ns == scope {
			return true
		}
		if strings.HasPrefix(scope, ns) || strings.HasPrefix(ns, scope) {
			return true
		}
	}
	return false
}

func triggerContains(list []string, want string) bool {
	if want == "" {
		return false
	}
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), want) {
			return true
		}
	}
	return false
}

func containsString(list []string, want string) bool { return slices.Contains(list, want) }

// IsBlacklistedToolScope is the exported scope gate for adapters outside the
// memsrc package (e.g. the root state->source adapter).
func IsBlacklistedToolScope(scope string) bool { return isBlacklistedToolScope(scope) }

// isBlacklistedToolScope rejects Persona's own MCP tool protocol/parameter
// errors and bare scopes without a tool name.
func isBlacklistedToolScope(scope string) bool {
	s := strings.ToLower(strings.TrimSpace(scope))
	if s == "" {
		return true
	}
	if strings.HasPrefix(s, "mcp:persona") || strings.Contains(s, "mcp:persona") {
		return true
	}
	for _, fam := range []string{"cli:", "host:", "shell:", "runtime:"} {
		if strings.HasPrefix(s, fam) && len(s) > len(fam) {
			return false
		}
	}
	return true
}

func isBlacklistedItem(it RecallItem) bool {
	if NormalizeRecallKind(it.Kind) != RecallKindToolPitfall {
		return false
	}
	if it.Triggers == nil || len(it.Triggers.ToolScopes) == 0 {
		return true
	}
	for _, s := range it.Triggers.ToolScopes {
		if !isBlacklistedToolScope(s) {
			return false
		}
	}
	return true
}

// truncateBytes truncates on a UTF-8 boundary. For max <= 3 it returns a
// hard cut without an ellipsis so the result never exceeds max.
func truncateBytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	if max <= 3 {
		// Return the longest valid UTF-8 prefix so a multi-byte rune is never
		// split into an invalid sequence.
		n := 0
		for _, r := range s {
			rb := len(string(r))
			if n+rb > max {
				break
			}
			n += rb
		}
		return s[:n]
	}
	max -= 3
	for max > 0 && s[max]&0xC0 == 0x80 {
		max--
	}
	return s[:max] + "..."
}
