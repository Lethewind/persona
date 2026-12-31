package truth

import (
	"html"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// MainState holds at most two previews per section. Its zero value renders
// nothing. Only the caller can establish which records belong to the chat.
type MainState struct {
	decisions, concerns, followups, today []preview
}

type preview struct {
	at       time.Time
	id, text string
}

func (s *MainState) Decision(at time.Time, id, text string) {
	s.decisions = retain(s.decisions, preview{at, id, text}, false)
}

func (s *MainState) Concern(at time.Time, id, title string) {
	s.concerns = retain(s.concerns, preview{at, id, title}, false)
}

func (s *MainState) Followup(at time.Time, id, title string) {
	s.followups = retain(s.followups, preview{at, id, at.Format(time.RFC3339) + " " + title}, true)
}

func (s *MainState) Today(now, at time.Time, id, text string) {
	if !at.IsZero() && !at.After(now) && at.In(now.Location()).Format(time.DateOnly) == now.Format(time.DateOnly) {
		s.today = retain(s.today, preview{at, id, text}, false)
	}
}

func retain(rows []preview, next preview, earliest bool) []preview {
	if strings.TrimSpace(next.text) == "" {
		return rows
	}
	rows = append(rows, next)
	slices.SortFunc(rows, func(a, b preview) int {
		if c := a.at.Compare(b.at); c != 0 {
			if earliest {
				return c
			}
			return -c
		}
		return strings.Compare(a.id, b.id)
	})
	return rows[:min(len(rows), 2)]
}

// Summary leaves room for all four sections even after recovery escapes the
// text. Eight lines of at most 120 bytes fit in the checkpoint's state budget.
func (s MainState) Summary() string {
	var lines []string
	add := func(label string, rows []preview) {
		for _, row := range rows {
			prefix := "[" + label + "] "
			text := textfmt.OneLine(strings.ToValidUTF8(row.text, ""))
			if text == "" {
				continue
			}
			if n := 120 - len(prefix); len(html.EscapeString(text)) > n {
				text = clipRawForHTMLEscape(text, n-len("…")) + "…"
			}
			lines = append(lines, prefix+text)
		}
	}
	add("user decision", s.decisions)
	add("open concern", s.concerns)
	add("follow-up", s.followups)
	add("today", s.today)
	return strings.Join(lines, "\n")
}
