package entry

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// explicitHardCue matches owner quotes that explicitly declare a rule as a
// hard rule / red line / non-negotiable boundary.
//
// It is intentionally separate from overview.contractHardCue and
// store.summaryContractHardCue so explicit red-line declarations never widen
// ordinary frustration-cue contract hardness checks (cueHits > 0 && userConfirmed).
var explicitHardCue = regexp.MustCompile(`(?i)` +
	`\b(?:red\s*line|hard\s+(?:rule|boundary|constraint|requirement)|non[- ]?negotiable|zero\s+tolerance|strict(?:ly)?\s+(?:forbidden|prohibited)|absolute(?:ly)?\s+(?:forbidden|prohibited|not\s+allowed)|mark\s+(?:this|it)\s+(?:as\s+)?(?:a\s+)?hard(?:\s+rule)?|treat\s+(?:this|it)\s+as\s+(?:a\s+)?(?:hard\s+rule|red\s*line))\b|` +
	`红线|底线|铁律|硬规则|硬规矩|硬边界|硬性(?:要求|规定|规则|底线)|绝对不(?:许|能|允许|可以|行)|严禁|绝不允许|绝不可(?:以|能)?|不容(?:商量|妥协|打破|违背)|不可(?:逾越|突破|触碰)|标(?:记)?为硬(?:规则|规矩|要求|边界)?|标硬(?:规则|规矩|要求|边界)|(?:把|将)[^，。；！？、,.;!?\n]{0,8}标硬(?:规则|规矩|要求|边界|[，。；！？、,.;!?\s]|$)`)

// explicitHardCueNegOrCond guards against negated or hypothetical clauses
// preceding an explicit hard-rule cue within the same clause window.
var explicitHardCueNegOrCond = regexp.MustCompile(`(?i)` +
	`\b(?:not|never|no|don'?t|do\s+not|isn'?t|aren'?t|won'?t|if|whether|suppose|assuming)\b|` +
	`不是|不算|别|不要|不用|不必|并非|绝非|无须|无需|不能算|谈不上|没必要|如果|假如|要是|若是|倘若|若非|是否|万一|(?:^|\s)若`)

func explicitHardCueClausePrefix(s string, matchStart int) string {
	prefix := s[:matchStart]
	if idx := strings.LastIndexAny(prefix, "\r\n.!?;,:。！？；，："); idx >= 0 {
		_, size := utf8.DecodeRuneInString(prefix[idx:])
		prefix = prefix[idx+size:]
	}
	prefix = strings.TrimSpace(prefix)
	const maxPrefixRunes = 64
	runes := []rune(prefix)
	if len(runes) > maxPrefixRunes {
		prefix = string(runes[len(runes)-maxPrefixRunes:])
	}
	return prefix
}

// MatchesExplicitHardCue reports whether quote contains an affirmative,
// non-hypothetical explicit hard-rule declaration matching the independent
// explicitHardCue vocabulary.
func MatchesExplicitHardCue(quote string) bool {
	q := strings.TrimSpace(quote)
	if q == "" {
		return false
	}
	matches := explicitHardCue.FindAllStringIndex(q, -1)
	if len(matches) == 0 {
		return false
	}
	for _, m := range matches {
		prefix := explicitHardCueClausePrefix(q, m[0])
		if prefix != "" && explicitHardCueNegOrCond.MatchString(prefix) {
			continue
		}
		return true
	}
	return false
}

// ExplicitHardCueEvidenceHit reports whether ev satisfies the strict owner-quote
// gate (ClassifyOwnerQuote under ProfileStrict == OwnerQuoteDirect) and quote
// matches the independent explicitHardCue vocabulary.
func ExplicitHardCueEvidenceHit(ev Evidence, hint SessionQuoteHint, quote string) bool {
	if ClassifyOwnerQuote(ev, hint, ProfileStrict) != OwnerQuoteDirect {
		return false
	}
	return MatchesExplicitHardCue(quote)
}

// IsRootEntryForExplicitHardCue reports whether e is a live root entry eligible
// to emit an explicit hard-rule promotion proposal. Child members (Parent != "")
// and merged entries (MergedInto != "") are never eligible so child/cold
// confirmations cannot propagate upward.
func IsRootEntryForExplicitHardCue(e *Entry) bool {
	if e == nil || !e.Live() {
		return false
	}
	if strings.TrimSpace(e.Parent) != "" || strings.TrimSpace(e.MergedInto) != "" {
		return false
	}
	return true
}

// FindRootEntryExplicitHardCue checks ONLY e's direct inline Evidence (never
// e.Members, never e.MemberSummary / cold descendants, and never Pinned,
// Verdicts, or HasUserConfirmed) and returns the latest matching strict direct
// owner quote when all three conditions hold:
//  1. ClassifyOwnerQuote(ev, lookup(ev.Ref), ProfileStrict) == OwnerQuoteDirect;
//  2. e is a live root entry (Parent == "" and MergedInto == "");
//  3. the resolved quote matches the independent explicitHardCue vocabulary.
func FindRootEntryExplicitHardCue(e *Entry, lookup SessionHintLookup, quoteOf func(Evidence) string) (string, bool) {
	if e == nil {
		return "", false
	}
	return FindRootEntryExplicitHardCueWithEvidence(e, e.Evidence, lookup, quoteOf)
}

// FindRootEntryExplicitHardCueWithEvidence is FindRootEntryExplicitHardCue evaluated over an
// explicit evidence slice (e.g. resolved via State.EntryEvidence under lazy serve mode).
func FindRootEntryExplicitHardCueWithEvidence(e *Entry, evs []Evidence, lookup SessionHintLookup, quoteOf func(Evidence) string) (string, bool) {
	if !IsRootEntryForExplicitHardCue(e) {
		return "", false
	}
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		q := ev.Quote
		if quoteOf != nil {
			q = quoteOf(ev)
		}
		if ExplicitHardCueEvidenceHit(ev, LookupSessionHint(lookup, ev.Ref), q) {
			return strings.TrimSpace(q), true
		}
	}
	return "", false
}
