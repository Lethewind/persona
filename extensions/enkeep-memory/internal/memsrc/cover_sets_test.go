package memsrc

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// coveredByStandingTexts is coveredByStanding as it compared the texts before the bigram sets were precomputed: every
// pair normalized again through norm's string functions.
func coveredByStandingTexts(c Candidate, chosen []Candidate) (bool, string) {
	tc := coldCore(c.Text)
	tcStripped := StripStandingTag(strings.TrimSpace(c.Text))
	for _, x := range chosen {
		if sharesCoverageLineage(c, x) {
			return true, x.ID
		}
		if tcStripped == "" {
			continue
		}
		txStripped := StripStandingTag(strings.TrimSpace(x.Text))
		if norm.Jaccard(txStripped, tcStripped) >= sameRule {
			return true, x.ID
		}
		tx := coldCore(x.Text)
		if norm.Jaccard(tx, tc) >= sameRule {
			return true, x.ID
		}
		if norm.Shared(tx, tc) >= sameCoverageShared && norm.Overlap(tx, tc) >= sameCoverageOverlap {
			return true, x.ID
		}
		if utf8.RuneCountInString(norm.Q(tc)) >= 4 && norm.Contains(tx, tc) {
			return true, x.ID
		}
	}
	return false, ""
}

func TestCoveredByStandingSetsMatchTexts(t *testing.T) {
	words := []string{"review", "the", "diff", "before", "merge", "run", "tests", "locally", "keep", "answers", "short",
		"ask", "when", "unsure", "deploy", "on", "friday", "never", "write", "docs", "first", "!", "...", "  "}
	tags := []string{"", HardTag, GuardrailTag, PrincipleTag, "[契]"}
	var texts []string
	seed := uint32(7)
	next := func(n int) int {
		seed = seed*1664525 + 1013904223
		return int(seed>>8) % n
	}
	for i := 0; i < 160; i++ {
		var b strings.Builder
		b.WriteString(tags[next(len(tags))])
		for j, n := 0, 1+next(9); j < n; j++ {
			if j > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(words[next(len(words))])
		}
		texts = append(texts, b.String())
	}
	texts = append(texts, "", "   ", HardTag, "a", "ab", "review the diff", "Review the diff before merge.")
	var chosen []Candidate
	for i, s := range texts[:40] {
		chosen = append(chosen, Candidate{ID: fmt.Sprintf("x-%03d", i), Text: s})
	}
	for i, s := range texts {
		c := Candidate{ID: fmt.Sprintf("c-%03d", i), Text: s}
		for _, cut := range []int{0, 1, 7, len(chosen)} {
			gotOK, gotID := coveredByStanding(c, chosen[:cut])
			wantOK, wantID := coveredByStandingTexts(c, chosen[:cut])
			if gotOK != wantOK || gotID != wantID {
				t.Fatalf("text %q with %d chosen: got (%v, %q), want (%v, %q)", s, cut, gotOK, gotID, wantOK, wantID)
			}
		}
	}
	// Lineage is checked before any text, whatever the texts are.
	shared := Candidate{ID: "c-lineage", Text: "", EvidenceIDs: []string{"e-1"}}
	against := []Candidate{{ID: "x-other", Text: "review the diff"}, {ID: "x-rule", Text: "", EvidenceIDs: []string{"e-1"}}}
	gotOK, gotID := coveredByStanding(shared, against)
	wantOK, wantID := coveredByStandingTexts(shared, against)
	if gotOK != wantOK || gotID != wantID {
		t.Fatalf("lineage: got (%v, %q), want (%v, %q)", gotOK, gotID, wantOK, wantID)
	}
}
