package main

import (
	"os"
	"strings"
	"unicode"
)

// Offline mirrors of the Hub recall selector's scoring, layer classification and
// opt-in switch. Names carry a hub prefix because this package also contains the
// older offline recall helpers. Every constant and rule here follows the Hub
// implementation at the reference behavior level; keep the two in lockstep.

const (
	hubRecallLayerSummary = "summary"
	hubRecallLayerRule    = "rule"
	hubRecallLayerFact    = "fact"
)

const (
	hubMatchTierNone   = 0
	hubMatchTierBody   = 1
	hubMatchTierMedium = 2
	hubMatchTierStrong = 3
)

const hubEnvRecallSNR = "PERSONA_MEMRECALL_SNR"

// hubRecallSNREnabled parses the same opt-in values as the Hub selector. An unset,
// empty or unrecognized value keeps legacy recall.
func hubRecallSNREnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(getenv(hubEnvRecallSNR))) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

func hubRecallSNRFromEnvironment() bool {
	return hubRecallSNREnabled(os.Getenv)
}

// hubShortFunctionWords excludes high-frequency function words from standalone
// entity and technical-identifier detection.
var hubShortFunctionWords = map[string]bool{
	"am": true, "an": true, "as": true, "at": true, "be": true, "by": true,
	"do": true, "go": true, "he": true, "if": true, "in": true, "is": true,
	"it": true, "me": true, "my": true, "no": true, "of": true, "on": true,
	"or": true, "so": true, "to": true, "up": true, "us": true, "we": true,
	"all": true, "and": true, "any": true, "are": true, "but": true, "can": true,
	"did": true, "for": true, "get": true, "had": true, "has": true, "her": true,
	"him": true, "his": true, "how": true, "its": true, "let": true, "may": true,
	"new": true, "not": true, "now": true, "off": true, "old": true, "one": true,
	"our": true, "out": true, "own": true, "per": true, "put": true, "saw": true,
	"say": true, "see": true, "set": true, "she": true, "the": true, "too": true,
	"try": true, "two": true, "use": true, "via": true, "was": true, "way": true,
	"who": true, "why": true, "yes": true, "yet": true, "you": true,
	"this": true, "that": true, "with": true, "from": true, "have": true, "will": true,
	"what": true, "when": true, "where": true, "which": true, "while": true, "about": true,
	"after": true, "before": true, "could": true, "would": true, "should": true, "their": true,
	"there": true, "these": true, "those": true, "other": true, "some": true, "such": true,
	"than": true, "then": true, "them": true, "they": true, "into": true, "onto": true,
	"over": true, "under": true, "only": true, "just": true, "also": true, "very": true,
	"more": true, "most": true, "much": true, "many": true, "each": true, "both": true,
	"been": true, "being": true, "were": true, "does": true, "done": true, "make": true,
	"made": true, "like": true, "here": true, "your": true,
	"可以": true, "这个": true, "那个": true, "什么": true, "怎么": true, "如果": true, // i18n-ignore: query-term stopword data
	"因为": true, "所以": true, "但是": true, "还是": true, "或者": true, "已经": true, // i18n-ignore: query-term stopword data
	"需要": true, "应该": true, "没有": true, "不是": true, "这样": true, "那样": true, // i18n-ignore: query-term stopword data
}

const hubMemoryExtensionIDPrefix = "memory-extension:"

const (
	hubRecallProjectScopePrefix = "scope:project:"
	hubRecallBareProjectPrefix  = "project:"
)

// hubRecallNormalizeProject is the selector-local copy of the Hub project
// normalizer. The older offline helper is left untouched so the opt-out path does
// not drift on unusual whitespace.
func hubRecallNormalizeProject(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		low := strings.ToLower(s)
		switch {
		case strings.HasPrefix(low, hubRecallProjectScopePrefix):
			s = strings.TrimSpace(s[len(hubRecallProjectScopePrefix):])
		case strings.HasPrefix(low, hubRecallBareProjectPrefix):
			s = strings.TrimSpace(s[len(hubRecallBareProjectPrefix):])
		default:
			s = strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
			if s == "" || s == "global" {
				return ""
			}
			return s
		}
	}
}

func hubRecallNormalizeBareProjectName(raw string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
}

// hubRecallEntryProjectMatch mirrors the Hub unified scope matcher for the SNR
// selector and its legacy parity twin.
func hubRecallEntryProjectMatch(subjects []string, projectSlug, projectName string) (hasProjectScope, matchesProject bool) {
	normSlug := hubRecallNormalizeProject(projectSlug)
	normName := hubRecallNormalizeBareProjectName(projectName)
	if normName == normSlug {
		normName = ""
	}

	prefixMatched := false
	bareMatched := false
	for _, raw := range subjects {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if len(trimmed) >= len(hubRecallProjectScopePrefix) && strings.EqualFold(trimmed[:len(hubRecallProjectScopePrefix)], hubRecallProjectScopePrefix) {
			scoped := hubRecallNormalizeProject(trimmed[len(hubRecallProjectScopePrefix):])
			if scoped == "" {
				continue
			}
			hasProjectScope = true
			if (normSlug != "" && scoped == normSlug) || (normName != "" && scoped == normName) {
				prefixMatched = true
			}
			continue
		}
		bare := hubRecallNormalizeBareProjectName(trimmed)
		if bare == "" {
			continue
		}
		if (normSlug != "" && bare == normSlug) || (normName != "" && bare == normName) {
			bareMatched = true
		}
	}
	if hasProjectScope {
		return true, prefixMatched
	}
	return false, bareMatched
}

// hubClassifyRecallLayer maps a raw extension entry ID and facet to summary, rule
// or fact. The defensive prefix strip mirrors the Hub classifier.
func hubClassifyRecallLayer(rawID, facet string) string {
	id := strings.ToLower(strings.TrimSpace(rawID))
	id = strings.TrimPrefix(id, hubMemoryExtensionIDPrefix)
	if strings.HasPrefix(id, "portrait:") || strings.HasPrefix(id, "profile:") {
		return hubRecallLayerSummary
	}
	if strings.HasPrefix(id, "ledger:") || strings.HasPrefix(id, "ov:") ||
		strings.HasPrefix(id, "lr-") || strings.HasPrefix(id, "lg-") || strings.HasPrefix(id, "lp-") {
		return hubRecallLayerRule
	}
	if strings.HasPrefix(id, "person:") {
		return hubRecallLayerFact
	}
	switch strings.ToLower(strings.TrimSpace(facet)) {
	case "interaction", "workflow", "judgement", "tools":
		return hubRecallLayerRule
	case "world", "people":
		return hubRecallLayerFact
	default:
		return hubRecallLayerFact
	}
}

func hubIsToolsFacet(facet string) bool {
	return strings.ToLower(strings.TrimSpace(facet)) == "tools"
}

// hubScoreRecallEntryDetail counts query-term hits and reports whether a hit is a
// discriminative entity or technical identifier.
func hubScoreRecallEntryDetail(text, facet string, tags, categories, terms []string) (matched, subjectHits, exactSubjectHits int, discriminativeHit bool) {
	textLower := strings.ToLower(text)
	facetLower := strings.ToLower(facet)
	tagsLower := make([]string, len(tags))
	for i, v := range tags {
		tagsLower[i] = strings.ToLower(v)
	}
	catsLower := make([]string, len(categories))
	for i, v := range categories {
		catsLower[i] = strings.ToLower(v)
	}
	for _, term := range terms {
		inTag := false
		exactTag := false
		for _, v := range tagsLower {
			if strings.Contains(v, term) {
				inTag = true
				if v == term {
					exactTag = true
				}
			}
		}
		inFacet := facetLower != "" && strings.Contains(facetLower, term)
		inText := strings.Contains(textLower, term)
		inCat := false
		for _, v := range catsLower {
			if strings.Contains(v, term) {
				inCat = true
				break
			}
		}
		if inTag || inFacet || inText || inCat {
			matched++
			if inTag || inFacet {
				subjectHits++
			}
			if exactTag || facetLower == term {
				exactSubjectHits++
			}
			if !discriminativeHit && hubMatchedDiscriminativeTerm(term, inText, inTag || inFacet || inCat, textLower) {
				discriminativeHit = true
			}
		}
	}
	return matched, subjectHits, exactSubjectHits, discriminativeHit
}

func hubComputeMatchTier(matched, subjectHits, exactSubjectHits, termCount int, matchesProject bool) int {
	if termCount > 0 && matched == 0 {
		return hubMatchTierNone
	}
	if exactSubjectHits > 0 || matchesProject {
		return hubMatchTierStrong
	}
	if subjectHits > 0 || (termCount >= 2 && matched == termCount) {
		return hubMatchTierMedium
	}
	if matched > 0 {
		return hubMatchTierBody
	}
	return hubMatchTierNone
}

// hubIsDiscriminativeTerm reports whether a query term is a standalone entity or
// technical identifier rather than a function word or punctuation-only fragment.
func hubIsDiscriminativeTerm(term string) bool {
	term = strings.ToLower(strings.TrimSpace(term))
	if term == "" || hubGenericEntityStopwords[term] || hubShortFunctionWords[term] {
		return false
	}
	if hubIsASCIIString(term) {
		if len(term) < 2 || !hubHasASCIILetter(term) {
			return false
		}
		alnum, digits := 0, 0
		for i := 0; i < len(term); i++ {
			b := term[i]
			if hubIsASCIIAlnum(b) {
				alnum++
			}
			if b >= '0' && b <= '9' {
				digits++
			}
		}
		if len(term) == 2 {
			return alnum == 2 && digits > 0
		}
		return alnum >= 2
	}
	alnumRunes := 0
	hasLetter := false
	for _, r := range term {
		if unicode.IsLetter(r) {
			hasLetter = true
			alnumRunes++
		} else if unicode.IsDigit(r) {
			alnumRunes++
		}
	}
	return hasLetter && alnumRunes >= 2
}

func hubMatchedDiscriminativeTerm(term string, inText, inStructured bool, textLower string) bool {
	if !hubIsDiscriminativeTerm(term) {
		return false
	}
	if hubIsASCIIString(term) {
		if inText && hubMatchASCIIWholeWord(textLower, term) {
			return true
		}
		return inStructured
	}
	return inText || inStructured
}
