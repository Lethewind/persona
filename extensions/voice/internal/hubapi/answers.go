package hubapi

import (
	"strings"
)

// HasDuplicateQuestionText reports whether two questions have the same text after trimming surrounding whitespace.
// Answers are keyed by the question text (Resolution.Answers), so alike-worded questions could not each carry one.
func HasDuplicateQuestionText(qs []Question) bool {
	seen := make(map[string]bool, len(qs))
	for _, q := range qs {
		t := strings.TrimSpace(q.Question)
		if seen[t] {
			return true
		}
		seen[t] = true
	}
	return false
}
