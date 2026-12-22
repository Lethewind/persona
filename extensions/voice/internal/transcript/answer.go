package transcript

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// AnswerPart is one block of an agent's words in a turn, and whether a tool call came after it before its next words.
type AnswerPart struct {
	Text       string
	BeforeTool bool
}

const (
	narrationMost          = 120
	narrationWithFinalMost = 240
	closingLineMost        = 48
	narrationSentences     = 2
)

// AnswerParts returns the indices of a turn's answer for both channel replies and completion pushes.
// Keep the last nonempty block and earlier blocks except for passing lines before tool calls.
func AnswerParts(parts []AnswerPart) []int {
	last := len(parts) - 1
	for last >= 0 && strings.TrimSpace(parts[last].Text) == "" {
		last--
	}
	if last < 0 {
		return nil
	}
	// A short, plain closing line may confirm a report written before a tool call. Keep the original limit
	// for that case and while a tool call still follows the latest text. A substantive final block permits
	// more room for inline identifiers and paths in passing lines. The cap protects long single-paragraph reports.
	limit := narrationMost
	final := parts[last]
	if !final.BeforeTool && !passingLine(strings.TrimSpace(final.Text), closingLineMost) {
		limit = narrationWithFinalMost
	}

	var keep []int
	for i, p := range parts[:last] {
		text := strings.TrimSpace(p.Text)
		if text != "" && (!p.BeforeTool || !passingLine(text, limit)) {
			keep = append(keep, i)
		}
	}
	return append(keep, last)
}

// passingLine checks trimmed text for one paragraph of at most two sentences and limit runes.
// Markdown block structure protects a report. Inline code can appear in an ordinary progress line.
func passingLine(text string, limit int) bool {
	if text == "" || utf8.RuneCountInString(text) > limit {
		return false
	}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || structured(line) {
			return false
		}
	}
	return sentences(text) <= narrationSentences
}

// structured: a Markdown line that is more than a sentence (heading, list item, table row, quote, code fence, a bold
// lead-in, a "(1)" item).
func structured(line string) bool {
	for _, p := range []string{"#", "- ", "* ", "+ ", "> ", "|", "```", "~~~", "**", "__", "（", "("} {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	digits := strings.TrimLeftFunc(line, unicode.IsDigit)
	return len(digits) < len(line) && (strings.HasPrefix(digits, ". ") || strings.HasPrefix(digits, ") "))
}

// sentences counts the sentences in t: runs of sentence-ending marks (a "." only before a space or the end, so
// "v1.2" and "example.com" are one word), plus the words after the last one.
func sentences(t string) int {
	n, open := 0, false
	rs := []rune(t)
	for i, r := range rs {
		end := strings.ContainsRune("。！？!?；;…", r) || r == '.' && (i == len(rs)-1 || unicode.IsSpace(rs[i+1]))
		switch {
		case end && open:
			n++
			open = false
		case !end && !unicode.IsSpace(r):
			open = true
		}
	}
	if open {
		n++
	}
	return n
}
