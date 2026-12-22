package devices

import (
	"strings"
	"unicode"
)

// maxEventSummaryRunes bounds every free-text event/advice summary that leaves
// the usage task projection. It is a display-safe excerpt, never the raw
// prompt or the full review note.
const maxEventSummaryRunes = 160

// safeEventSummary turns a stored free-text reason/note into a one-line,
// bounded excerpt safe to place in an event detail or advice reason: control
// characters are removed (line breaks/tabs become spaces so a multi-line
// payload cannot forge extra fields), runs of whitespace collapse, and the
// result is trimmed and cut on a rune boundary at maxEventSummaryRunes.
// An empty/whitespace-only input returns "".
func safeEventSummary(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) > maxEventSummaryRunes {
		s = strings.TrimRight(string(runes[:maxEventSummaryRunes]), " \t")
	}
	return s
}
