package memoryapp

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/proto"
)

// relevantTerms is how many terms an entry shares with a hand-off or Inbox
// query to bear on it.
const relevantTerms = 2

// EntryRelevant reports whether e's text and tags share at least two
// significant terms with query. It is the deterministic keyword placeholder
// used by hand-off and Inbox selection, moved here from the assistant root so
// the root package only wires it.
func EntryRelevant(e proto.AssistantEntry, query string) bool {
	terms := splitTerms(query, false)
	if len(terms) < relevantTerms {
		return false
	}
	match := termMatch{terms: terms}
	if scanTerms(e.Text, false, match.hit) {
		return true
	}
	for _, tag := range e.Tag {
		if scanTerms(tag, false, match.hit) {
			return true
		}
	}
	return false
}

// MostImportantWithin keeps the legacy contiguous suffix by default. With both
// memory budget v2 switches on, it instead measures the exact rendered bytes and
// skips oversized entries without starving older, smaller ones.
func MostImportantWithin(entries []proto.AssistantEntry, most int) []proto.AssistantEntry {
	if memoryBudgetV2On() {
		return mostImportantWithinV2(entries, most)
	}
	return mostImportantWithinContiguous(entries, most)
}

// mostImportantWithinContiguous returns the last entries (the assembler's order
// puts the most important last) whose texts fit in most bytes together.
func mostImportantWithinContiguous(entries []proto.AssistantEntry, most int) []proto.AssistantEntry {
	start := len(entries)
	for i := len(entries) - 1; i >= 0; i-- {
		if most -= len(entries[i].Text); most < 0 {
			break
		}
		start = i
	}
	return entries[start:]
}

// memoryStopwords are English words of three letters or more too common to
// tell what a text is about: two texts sharing them share nothing (scanTerms
// leaves them out).
var memoryStopwords = map[string]bool{
	"the": true, "and": true, "for": true, "are": true, "but": true, "not": true, "you": true, "all": true, "any": true,
	"can": true, "has": true, "had": true, "was": true, "our": true, "out": true, "its": true, "may": true, "who": true,
	"how": true, "did": true, "yes": true, "with": true, "this": true, "that": true, "from": true, "have": true,
	"will": true, "your": true, "they": true, "them": true, "then": true, "than": true, "into": true, "what": true,
	"when": true, "where": true, "which": true, "there": true, "their": true, "about": true, "been": true, "were": true, "also": true,
	"only": true, "just": true, "some": true, "such": true, "each": true, "more": true, "most": true, "very": true,
	"should": true, "would": true, "could": true, "please": true,
}

// An exact, case-sensitive initialism is useful even when it is short.
// Keep ordinary two-letter prose out of the index.
func acronym(w []rune) bool {
	return len(w) == 2 && w[0] >= 'A' && w[0] <= 'Z' && (w[1] >= 'A' && w[1] <= 'Z' || w[1] >= '0' && w[1] <= '9')
}

// Body matches need two distinct CJK bigrams. Named subjects and canonical
// topics have stronger evidence and go through the entity matcher first.
func bodyMatch(terms []string, e Entry) bool {
	if len(terms) == 0 {
		return false
	}
	match := termMatch{terms: terms, scene: true}
	if scanTerms(sceneFiller.Replace(e.record.Text), true, match.hit) {
		return true
	}
	for _, subject := range e.subjects() {
		if acronym([]rune(subject)) {
			if _, ok := slices.BinarySearch(terms, subject); ok {
				return true
			}
		}
	}
	return false
}

// Two distinct hits suffice. Remembering the first avoids building a set for
// every candidate, including repeated bigrams and terms shared with tags.
type termMatch struct {
	terms []string
	first string
	scene bool
}

func (m *termMatch) hit(t string) bool {
	if t == m.first || m.scene && memrecall.EntityStopwords[t] {
		return false
	}
	if _, ok := slices.BinarySearch(m.terms, t); !ok {
		return false
	}
	if m.first != "" || m.scene && (utf8.RuneCountInString(t) != 2 || acronym([]rune(t))) {
		return true
	}
	m.first = t
	return false
}

// Remove common phrases before slicing bigrams. This also suppresses
// spurious matches spanning two adjacent stopwords.
var sceneFiller = func() *strings.Replacer {
	var pairs []string
	for term := range memrecall.EntityStopwords {
		if utf8.RuneCountInString(term) == 2 && len(term) > 2 {
			pairs = append(pairs, term, " ")
		}
	}
	return strings.NewReplacer(pairs...)
}()

func sceneTerms(text string) []string {
	return splitTerms(sceneFiller.Replace(text), true)
}

// Only the query needs a searchable set. Candidate terms are visited in place.
func splitTerms(text string, allowAcronyms bool) []string {
	var terms []string
	scanTerms(text, allowAcronyms, func(term string) bool {
		terms = append(terms, term)
		return false
	})
	slices.Sort(terms)
	return slices.Compact(terms)
}

func scanTerms(text string, allowAcronyms bool, visit func(string) bool) bool {
	start, count, previous := 0, 0, -1
	flush := func(end int) bool {
		word := text[start:end]
		switch {
		case count >= 3:
			word = strings.ToLower(word)
			return !memoryStopwords[word] && visit(word)
		case count == 2 && allowAcronyms && acronym([]rune(word)):
			return visit(word)
		}
		return false
	}
	for i, r := range text {
		cjk := unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana)
		if !cjk && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			if count == 0 {
				start = i
			}
			count++
			previous = -1
			continue
		}
		if count > 0 && flush(i) {
			return true
		}
		count = 0
		if cjk {
			if previous >= 0 && visit(text[previous:i+utf8.RuneLen(r)]) {
				return true
			}
			previous = i
		} else {
			previous = -1
		}
	}
	return count > 0 && flush(len(text))
}
