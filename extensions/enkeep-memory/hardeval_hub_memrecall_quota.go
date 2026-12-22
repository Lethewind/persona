package main

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

// Selection budgets and quota constants. These are untyped for the same reason as
// the Hub originals: callers use them directly in integer arithmetic.
const (
	hubLegacyProjectRecallBoost = 200

	hubSummaryMaxCount      = 1
	hubSummaryBudgetPercent = 25

	hubDualLayerMinCount         = 2
	hubDualLayerMinBudgetPercent = 30

	hubTier1StrongEnoughCount   = 4
	hubTier1StrongEnoughBytes   = 900
	hubTier1AfterStrongMaxCount = 2
	hubTier1AfterStrongMaxBytes = 400

	hubTier1ZeroStrongMaxCount = 6
	hubTier1ZeroStrongMaxBytes = 1200
	hubTier1MinRank            = 450

	hubTurnTier1MaxBytes = 1500
)

// hubRecallCandidate is one visible recall candidate. text is the displayed and
// budgeted text; matchText, when non-empty, is the raw text used for query scoring.
type hubRecallCandidate struct {
	id         string
	rawID      string
	text       string
	matchText  string
	facet      string
	tags       []string
	categories []string
	extension  string
	rank       int
	order      int
	source     memsrc.Entry
}

func (e hubRecallCandidate) withMatchText(matchText string) hubRecallCandidate {
	e.matchText = matchText
	return e
}

func (e hubRecallCandidate) matchTextValue() string {
	if e.matchText != "" {
		return e.matchText
	}
	return e.text
}

// hubSelectedRecallEntry carries the resolved layer and tier for one selection.
type hubSelectedRecallEntry struct {
	entry     hubRecallCandidate
	layer     string
	matchTier int
	norm      string
	index     int
}

type hubScoredCandidate struct {
	entry             hubRecallCandidate
	norm              string
	layer             string
	isTools           bool
	fullMatch         bool
	matchedTerms      int
	subjectHits       int
	exactSubjectHits  int
	matchTier         int
	sameProject       bool
	discriminativeHit bool
	legacyScore       int
	index             int
}

func hubCompareSNR(x, y hubScoredCandidate) int {
	if x.fullMatch != y.fullMatch {
		if x.fullMatch {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(y.matchedTerms, x.matchedTerms); c != 0 {
		return c
	}
	if c := cmp.Compare(y.matchTier, x.matchTier); c != 0 {
		return c
	}
	if x.sameProject != y.sameProject {
		if x.sameProject {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(y.entry.rank, x.entry.rank); c != 0 {
		return c
	}
	return cmp.Compare(y.entry.order, x.entry.order)
}

func hubCompareLegacy(x, y hubScoredCandidate) int {
	if x.fullMatch != y.fullMatch {
		if x.fullMatch {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(y.matchedTerms, x.matchedTerms); c != 0 {
		return c
	}
	if c := cmp.Compare(y.legacyScore, x.legacyScore); c != 0 {
		return c
	}
	if c := cmp.Compare(y.entry.rank, x.entry.rank); c != 0 {
		return c
	}
	return cmp.Compare(y.entry.order, x.entry.order)
}

func hubDefaultNormText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func hubNeverDelivered(_, _ string) bool { return false }
func hubNoopCommit(_, _ string)          {}
func hubNoopAddTier1(int)                {}

func hubNormalizeRecallNorm(normText func(string) string) func(string) string {
	if normText == nil {
		return hubDefaultNormText
	}
	return normText
}

// hubSelectRecallWithMode mirrors SelectRecallWithMode without a turn ledger.
func hubSelectRecallWithMode(
	snrEnabled bool,
	entries []hubRecallCandidate,
	query string,
	projectSlug, projectName string,
	maxBytes int,
	normText func(string) string,
) []hubSelectedRecallEntry {
	if snrEnabled {
		out, _ := hubSelectRecallSNR(entries, query, projectSlug, projectName, hubNeverDelivered, 0, maxBytes, normText)
		return out
	}
	return hubSelectRecallLegacy(entries, query, projectSlug, projectName, hubNeverDelivered, hubNoopCommit, maxBytes, normText)
}

// hubSelectRecallLegacy mirrors the Hub linear-score selector, including its
// sort keys, project boost and greedy byte packing.
func hubSelectRecallLegacy(
	entries []hubRecallCandidate,
	query string,
	projectSlug, projectName string,
	delivered func(id, norm string) bool,
	commit func(id, norm string),
	maxBytes int,
	normText func(string) string,
) []hubSelectedRecallEntry {
	if len(entries) == 0 || maxBytes <= 0 {
		return nil
	}
	if delivered == nil {
		delivered = hubNeverDelivered
	}
	if commit == nil {
		commit = hubNoopCommit
	}
	normText = hubNormalizeRecallNorm(normText)
	terms := hubRecallTerms(query)
	normSlug := hubRecallNormalizeProject(projectSlug)
	hasActiveProject := normSlug != "" || strings.TrimSpace(projectName) != ""
	if len(terms) == 0 && !hasActiveProject {
		return nil
	}
	var candidates []hubScoredCandidate
	for _, e := range entries {
		matchesProject := false
		if hasActiveProject {
			hasProjectScope, matchedProj := hubRecallEntryProjectMatch(e.tags, normSlug, projectName)
			if hasProjectScope && !matchedProj {
				continue
			}
			matchesProject = matchedProj
		}
		projectBoost := 0
		if matchesProject {
			projectBoost = hubLegacyProjectRecallBoost
		}
		rawID := e.rawID
		if rawID == "" {
			rawID = e.id
		}
		layer := hubClassifyRecallLayer(rawID, e.facet)
		if len(terms) == 0 {
			tier := hubMatchTierBody
			if matchesProject {
				tier = hubMatchTierStrong
			}
			candidates = append(candidates, hubScoredCandidate{
				entry:       e,
				norm:        normText(e.text),
				layer:       layer,
				fullMatch:   true,
				matchTier:   tier,
				sameProject: matchesProject,
				legacyScore: e.rank + projectBoost,
			})
			continue
		}
		matched, subjectHits, exactSubjectHits, _ := hubScoreRecallEntryDetail(e.matchTextValue(), e.facet, e.tags, e.categories, terms)
		if matched == 0 {
			continue
		}
		candidates = append(candidates, hubScoredCandidate{
			entry:        e,
			norm:         normText(e.text),
			layer:        layer,
			fullMatch:    matched == len(terms),
			matchedTerms: matched,
			matchTier:    hubComputeMatchTier(matched, subjectHits, exactSubjectHits, len(terms), matchesProject),
			sameProject:  matchesProject,
			legacyScore:  exactSubjectHits*40 + subjectHits*15 + matched*10 + e.rank + projectBoost,
		})
	}
	if len(candidates) == 0 {
		return nil
	}
	slices.SortStableFunc(candidates, hubCompareLegacy)
	var out []hubSelectedRecallEntry
	left := maxBytes
	for _, c := range candidates {
		if delivered(c.entry.id, c.norm) || len(c.entry.text) > left {
			continue
		}
		left -= len(c.entry.text)
		commit(c.entry.id, c.norm)
		out = append(out, hubSelectedRecallEntry{entry: c.entry, layer: c.layer, matchTier: c.matchTier, norm: c.norm})
		if left == 0 {
			break
		}
	}
	return out
}

// hubSelectRecallSNR mirrors the tiered selector: Summary Gate, MatchTier ordering,
// dual-layer quotas, tools soft cap, intra-call dedup and Tier 1 stop-loss. The
// caller owns turn-ledger commits and adds the returned Tier 1 bytes.
func hubSelectRecallSNR(
	entries []hubRecallCandidate,
	query string,
	projectSlug, projectName string,
	delivered func(id, norm string) bool,
	tier1Used int,
	maxBytes int,
	normText func(string) string,
) (out []hubSelectedRecallEntry, tier1Added int) {
	out, _, tier1Added = hubSelectRecallSNRWithDetails(entries, query, projectSlug, projectName, delivered, tier1Used, maxBytes, normText)
	return out, tier1Added
}

// hubSelectRecallSNRWithDetails additionally returns every query-matched candidate
// in SNR order before packing, so replay diagnostics can account for entries that
// were not selected. Selection behavior is identical to hubSelectRecallSNR.
func hubSelectRecallSNRWithDetails(
	entries []hubRecallCandidate,
	query string,
	projectSlug, projectName string,
	delivered func(id, norm string) bool,
	tier1Used int,
	maxBytes int,
	normText func(string) string,
) (out []hubSelectedRecallEntry, sorted []hubScoredCandidate, tier1Added int) {
	if len(entries) == 0 || maxBytes <= 0 {
		return nil, nil, 0
	}
	if delivered == nil {
		delivered = hubNeverDelivered
	}
	normText = hubNormalizeRecallNorm(normText)
	terms := hubRecallTerms(query)
	normSlug := hubRecallNormalizeProject(projectSlug)
	hasActiveProject := normSlug != "" || strings.TrimSpace(projectName) != ""
	if len(terms) == 0 && !hasActiveProject {
		return nil, nil, 0
	}

	var candidates []hubScoredCandidate
	for _, e := range entries {
		if len(e.text) > maxBytes {
			continue
		}
		matchesProject := false
		if hasActiveProject {
			hasProjectScope, matchedProj := hubRecallEntryProjectMatch(e.tags, normSlug, projectName)
			if hasProjectScope && !matchedProj {
				continue
			}
			matchesProject = matchedProj
		}
		projectBoost := 0
		if matchesProject {
			projectBoost = hubLegacyProjectRecallBoost
		}
		rawID := e.rawID
		if rawID == "" {
			rawID = e.id
		}
		layer := hubClassifyRecallLayer(rawID, e.facet)
		if len(terms) == 0 {
			if layer == hubRecallLayerSummary {
				continue
			}
			tier := hubMatchTierBody
			if matchesProject {
				tier = hubMatchTierStrong
			}
			candidates = append(candidates, hubScoredCandidate{
				entry:       e,
				norm:        normText(e.text),
				layer:       layer,
				isTools:     layer == hubRecallLayerRule && hubIsToolsFacet(e.facet),
				fullMatch:   true,
				matchTier:   tier,
				sameProject: matchesProject,
				legacyScore: e.rank + projectBoost,
			})
			continue
		}
		matched, subjectHits, exactSubjectHits, discriminativeHit := hubScoreRecallEntryDetail(e.matchTextValue(), e.facet, e.tags, e.categories, terms)
		if matched == 0 {
			continue
		}
		if layer == hubRecallLayerSummary && subjectHits == 0 {
			continue
		}
		tier := hubComputeMatchTier(matched, subjectHits, exactSubjectHits, len(terms), matchesProject)
		candidates = append(candidates, hubScoredCandidate{
			entry:             e,
			norm:              normText(e.text),
			layer:             layer,
			isTools:           layer == hubRecallLayerRule && hubIsToolsFacet(e.facet),
			fullMatch:         matched == len(terms),
			matchedTerms:      matched,
			subjectHits:       subjectHits,
			exactSubjectHits:  exactSubjectHits,
			matchTier:         tier,
			sameProject:       matchesProject,
			discriminativeHit: discriminativeHit,
			legacyScore:       exactSubjectHits*40 + subjectHits*15 + matched*10 + e.rank + projectBoost,
		})
	}
	if len(candidates) == 0 {
		return nil, nil, 0
	}
	slices.SortStableFunc(candidates, hubCompareSNR)
	for i := range candidates {
		candidates[i].index = i
	}

	chosen, added := hubSelectWithinBudget(candidates, delivered, tier1Used, maxBytes)
	if len(chosen) == 0 {
		return nil, candidates, 0
	}
	slices.SortStableFunc(chosen, hubCompareSNR)
	out = make([]hubSelectedRecallEntry, 0, len(chosen))
	for _, c := range chosen {
		out = append(out, hubSelectedRecallEntry{
			entry:     c.entry,
			layer:     c.layer,
			matchTier: c.matchTier,
			norm:      c.norm,
			index:     c.index,
		})
	}
	return out, candidates, added
}

func hubSelectWithinBudget(
	sorted []hubScoredCandidate,
	delivered func(id, norm string) bool,
	tier1Used int,
	maxBytes int,
) (selected []hubScoredCandidate, tier1Added int) {
	var (
		summaryStrong      []hubScoredCandidate
		ruleStrong         []hubScoredCandidate
		ruleBehaviorStrong []hubScoredCandidate
		factStrong         []hubScoredCandidate
		tier1All           []hubScoredCandidate
	)
	hasToolsStrong := false
	hasBehaviorStrong := false
	for _, c := range sorted {
		if delivered(c.entry.id, c.norm) || len(c.entry.text) > maxBytes {
			continue
		}
		if c.layer == hubRecallLayerSummary {
			summaryStrong = append(summaryStrong, c)
			continue
		}
		if c.matchTier >= hubMatchTierMedium {
			if c.layer == hubRecallLayerRule {
				ruleStrong = append(ruleStrong, c)
				if c.isTools {
					hasToolsStrong = true
				} else {
					hasBehaviorStrong = true
					ruleBehaviorStrong = append(ruleBehaviorStrong, c)
				}
			} else {
				factStrong = append(factStrong, c)
			}
			continue
		}
		tier1All = append(tier1All, c)
	}

	turnTier1Left := max(0, hubTurnTier1MaxBytes-tier1Used)
	hasOtherStrong := len(ruleStrong) > 0 || len(factStrong) > 0
	hasOtherTier1 := false
	if !hasOtherStrong && turnTier1Left > 0 {
		tier1Cap := min(maxBytes, hubTier1ZeroStrongMaxBytes, turnTier1Left)
		for _, c := range tier1All {
			if (c.entry.rank >= hubTier1MinRank || c.discriminativeHit) && len(c.entry.text) <= tier1Cap {
				hasOtherTier1 = true
				break
			}
		}
	}

	if !hasOtherStrong && !hasOtherTier1 {
		for _, c := range summaryStrong {
			if len(c.entry.text) <= maxBytes {
				return []hubScoredCandidate{c}, 0
			}
		}
		return nil, 0
	}

	remaining := maxBytes
	pickedIdx := make(map[int]bool, len(sorted))
	pickedIDs := make(map[string]bool, len(sorted))
	pickedNorms := make(map[string]bool, len(sorted))
	skippedBehavior := make(map[int]bool, len(ruleBehaviorStrong))
	summaryMaxBytes := maxBytes * hubSummaryBudgetPercent / 100
	summaryCount := 0
	toolsBytes := 0
	behaviorBytes := 0

	isPicked := func(c hubScoredCandidate) bool {
		if pickedIdx[c.index] {
			return true
		}
		if id := strings.TrimSpace(c.entry.id); id != "" && pickedIDs[id] {
			return true
		}
		if norm := strings.TrimSpace(c.norm); norm != "" && pickedNorms[norm] {
			return true
		}
		return false
	}

	hasRemainingBehavior := func() bool {
		for _, rb := range ruleBehaviorStrong {
			if !isPicked(rb) && !skippedBehavior[rb.index] && len(rb.entry.text) <= remaining {
				return true
			}
		}
		return false
	}

	minFittingBytes := func(pool []hubScoredCandidate) int {
		best := 0
		for _, c := range pool {
			if isPicked(c) || len(c.entry.text) > remaining {
				continue
			}
			if best == 0 || len(c.entry.text) < best {
				best = len(c.entry.text)
			}
		}
		return best
	}

	admit := func(c hubScoredCandidate) {
		pickedIdx[c.index] = true
		if id := strings.TrimSpace(c.entry.id); id != "" {
			pickedIDs[id] = true
		}
		if norm := strings.TrimSpace(c.norm); norm != "" {
			pickedNorms[norm] = true
		}
		selected = append(selected, c)
		remaining -= len(c.entry.text)
		switch c.layer {
		case hubRecallLayerSummary:
			summaryCount++
		case hubRecallLayerRule:
			if c.isTools {
				toolsBytes += len(c.entry.text)
			} else {
				behaviorBytes += len(c.entry.text)
			}
		}
	}

	dualLayerActive := len(ruleStrong) > 0 && len(factStrong) > 0
	toolsCapActive := hasToolsStrong && hasBehaviorStrong

	if dualLayerActive {
		minLayerBytes := maxBytes * hubDualLayerMinBudgetPercent / 100
		ruleCount, ruleBytes := 0, 0
		factCount, factBytes := 0, 0

		pickRuleReserve := func() bool {
			limits := []int{remaining}
			if factCount == 0 {
				if otherMin := minFittingBytes(factStrong); otherMin > 0 && otherMin < remaining {
					limits = []int{remaining - otherMin, remaining}
				}
			}
			for _, limit := range limits {
				if toolsCapActive && hasRemainingBehavior() {
					for _, c := range ruleStrong {
						if isPicked(c) || len(c.entry.text) > limit {
							continue
						}
						if c.isTools && toolsBytes+len(c.entry.text) > behaviorBytes {
							continue
						}
						admit(c)
						ruleCount++
						ruleBytes += len(c.entry.text)
						return true
					}
				}
				for _, c := range ruleStrong {
					if isPicked(c) || len(c.entry.text) > limit {
						continue
					}
					admit(c)
					ruleCount++
					ruleBytes += len(c.entry.text)
					return true
				}
			}
			return false
		}

		pickFactReserve := func() bool {
			limits := []int{remaining}
			if ruleCount == 0 {
				if otherMin := minFittingBytes(ruleStrong); otherMin > 0 && otherMin < remaining {
					limits = []int{remaining - otherMin, remaining}
				}
			}
			for _, limit := range limits {
				for _, c := range factStrong {
					if isPicked(c) || len(c.entry.text) > limit {
						continue
					}
					admit(c)
					factCount++
					factBytes += len(c.entry.text)
					return true
				}
			}
			return false
		}

		ruleFirst := hubCompareSNR(ruleStrong[0], factStrong[0]) <= 0
		for {
			needRule := ruleCount < hubDualLayerMinCount && ruleBytes < minLayerBytes
			needFact := factCount < hubDualLayerMinCount && factBytes < minLayerBytes
			if !needRule && !needFact {
				break
			}
			progressed := false
			if ruleFirst {
				if needRule && pickRuleReserve() {
					progressed = true
				}
				if needFact && pickFactReserve() {
					progressed = true
				}
			} else {
				if needFact && pickFactReserve() {
					progressed = true
				}
				if needRule && pickRuleReserve() {
					progressed = true
				}
			}
			if !progressed {
				break
			}
		}
	}

	var deferredTools []hubScoredCandidate
	drainDeferredTools := func() {
		for len(deferredTools) > 0 {
			progressed := false
			kept := deferredTools[:0]
			for _, dt := range deferredTools {
				if isPicked(dt) {
					continue
				}
				if len(dt.entry.text) <= remaining && (!hasRemainingBehavior() || toolsBytes+len(dt.entry.text) <= behaviorBytes) {
					admit(dt)
					progressed = true
					continue
				}
				kept = append(kept, dt)
			}
			deferredTools = kept
			if !progressed {
				break
			}
		}
	}

	for _, c := range sorted {
		if isPicked(c) || delivered(c.entry.id, c.norm) || len(c.entry.text) > maxBytes {
			continue
		}
		if c.layer != hubRecallLayerSummary && c.matchTier < hubMatchTierMedium {
			continue
		}
		if c.layer == hubRecallLayerSummary {
			if summaryCount >= hubSummaryMaxCount || len(c.entry.text) > summaryMaxBytes || len(c.entry.text) > remaining {
				continue
			}
			admit(c)
			drainDeferredTools()
			continue
		}
		if c.layer == hubRecallLayerRule && c.isTools && toolsCapActive && hasRemainingBehavior() {
			if toolsBytes+len(c.entry.text) > behaviorBytes {
				deferredTools = append(deferredTools, c)
				continue
			}
		}
		if len(c.entry.text) > remaining {
			if c.layer == hubRecallLayerRule && !c.isTools {
				skippedBehavior[c.index] = true
				if !hasRemainingBehavior() {
					drainDeferredTools()
				}
			}
			continue
		}
		admit(c)
		drainDeferredTools()
	}

	for _, dt := range deferredTools {
		if isPicked(dt) || len(dt.entry.text) > remaining {
			continue
		}
		admit(dt)
	}

	strongCount := len(selected)
	strongBytes := maxBytes - remaining
	if remaining > 0 && turnTier1Left > 0 && len(tier1All) > 0 {
		needSNR := true
		callMaxCount := hubTier1ZeroStrongMaxCount
		callMaxBytes := min(remaining, hubTier1ZeroStrongMaxBytes, turnTier1Left)
		if strongCount >= hubTier1StrongEnoughCount || strongBytes >= hubTier1StrongEnoughBytes {
			needSNR = false
			callMaxCount = hubTier1AfterStrongMaxCount
			callMaxBytes = min(remaining, hubTier1AfterStrongMaxBytes, turnTier1Left)
		}
		tier1Count := 0
		for _, c := range tier1All {
			if tier1Count >= callMaxCount || tier1Added >= callMaxBytes {
				break
			}
			if isPicked(c) {
				continue
			}
			if needSNR && c.entry.rank < hubTier1MinRank && !c.discriminativeHit {
				continue
			}
			if len(c.entry.text) > callMaxBytes-tier1Added {
				continue
			}
			admit(c)
			tier1Count++
			tier1Added += len(c.entry.text)
		}
	}

	return selected, tier1Added
}
