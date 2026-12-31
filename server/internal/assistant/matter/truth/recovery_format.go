package truth

import (
	"fmt"
	"html"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func Assemble(language, id string, data prompts.CompactRecovery, budget int, dedup bool) string {
	d := prompts.CompactRecovery{Language: language, ID: id, Unknown: data.Unknown, WaitCount: len(data.Waits)}
	budget = min(budget, 6144)
	if len(data.Promises) <= 768 {
		d.Promises = data.Promises
	}
	render := func() string { return prompts.RenderCompactRecovery(d) }
	if len(render()) > budget {
		d.Promises = ""
	}
	if len(render()) > budget {
		return ""
	}
	// Reserve space for each category; the complete rendered block, including escaped text and wrappers, is bounded.
	add := func(entries []prompts.RecoveryEntry, target *[]prompts.RecoveryEntry, capBytes int, state bool, section int) {
		if len(entries) == 0 {
			return
		}
		base := len(render())
		d.More[section] = len(entries)
		reserve := len(render()) - base
		d.More[section] = 0
		omitted := 0
		used := 0
		var seen map[string]bool
		if !state && section != 0 {
			seen = make(map[string]bool, len(entries))
		}
		for _, e := range entries {
			key := ""
			if seen != nil {
				key = strings.Join(strings.Fields(e.Text), " ")
				if key == "" || seen[key] {
					continue
				}
			} else if strings.TrimSpace(e.Text) == "" {
				continue
			}
			rawText := e.Text
			e.Source = html.EscapeString(e.Source)
			e.Text = html.EscapeString(rawText)
			before := len(render())
			*target = append(*target, e)
			cost := len(render()) - before
			entryLimit := capBytes - used
			if len(entries) > 1 {
				entryLimit -= reserve
			}
			if state && len(entries) > 1 {
				entryLimit = min(entryLimit, capBytes/2)
			}
			if state && cost > entryLimit {
				excess := cost - entryLimit
				maxEscaped := len(e.Text) - excess - len(" …")
				if prefix := clipRawForHTMLEscape(rawText, maxEscaped); prefix != "" {
					e.Text = html.EscapeString(prefix) + " …"
					(*target)[len(*target)-1] = e
				}
			}
			cost = len(render()) - before
			if cost > entryLimit || len(render()) > budget {
				omitted++
				*target = (*target)[:len(*target)-1]
				continue
			}
			used += cost
			// An entry whose provenance did not fit must not hide a later copy that can fit.
			if seen != nil {
				seen[key] = true
			}
		}
		d.More[section] = omitted
		if len(render())-base > capBytes || len(render()) > budget {
			d.More[section] = 0
		}
	}
	available := budget - len(render())
	rules := data.Rules
	if !dedup && data.About != "" {
		rules = slices.Clip(rules)
		for _, line := range strings.Split(data.About, "\n") {
			rules = append(rules, prompts.RecoveryEntry{Source: "assistant/about", Text: line})
		}
	}
	// The cost includes escaped references, section headings and overflow notices.
	capLive := min(1536, available*24/100)
	add(data.Waits, &d.Waits, capLive, false, 0)
	add(data.Active, &d.Active, capLive, true, 1)
	add(rules, &d.Rules, available*12/100, false, 2)
	decisionCap := available * 19 / 100
	// A deduplicated checkpoint can reuse unused live and rule space for
	// verbatim decisions, preserving the existing long-quote allowance.
	if dedup {
		decisionCap = min(available*53/100, budget-len(render())-available*21/100)
	}
	add(data.Decisions, &d.Decisions, decisionCap, false, 3)
	add(data.Pins, &d.Pins, available*9/100, false, 4)
	stateBudget := min(available*25/100, budget-len(render())-128)
	if data.MainState != "" {
		// Fit the whole snapshot before dividing the remainder among project notes.
		before := len(render())
		d.State = []prompts.RecoveryEntry{{Source: "main", Text: html.EscapeString(data.MainState)}}
		if cost := len(render()) - before; cost <= stateBudget {
			stateBudget -= cost
		} else {
			d.State = nil
		}
	}
	add(data.State, &d.State, stateBudget, true, 5)
	add(data.Legacy, &d.Legacy, min(768, budget-len(render())), true, 6)
	// The checkpoint has its own byte budget so live waits cannot be displaced.
	d.Evidence = data.Evidence
	return render()
}

// clipRawForHTMLEscape returns the largest valid UTF-8 prefix of raw whose html.EscapeString
// representation fits within maxEscaped bytes without splitting a rune or an HTML entity.
func clipRawForHTMLEscape(raw string, maxEscaped int) string {
	if maxEscaped <= 0 {
		return ""
	}
	escaped, end := 0, 0
	for end < len(raw) {
		r, w := utf8.DecodeRuneInString(raw[end:])
		if r == utf8.RuneError && w == 1 {
			break
		}
		eLen := w
		switch r {
		case '&', '"', '\'':
			eLen = 5
		case '<', '>':
			eLen = 4
		}
		if escaped+eLen > maxEscaped {
			break
		}
		escaped += eLen
		end += w
	}
	return raw[:end]
}

func Notes(notes string) string {
	const maxBytes = 200
	if strings.TrimSpace(notes) == "" {
		return ""
	}
	preview := textfmt.ClipBytes(notes, maxBytes)
	if len(html.EscapeString(preview)) <= maxBytes {
		return preview
	}

	// Find the largest raw budget that still fits after the assembler escapes the preview.
	firstTooLong := sort.Search(min(len(notes), maxBytes)+1, func(budget int) bool {
		return len(html.EscapeString(textfmt.ClipBytes(notes, budget))) > maxBytes
	})
	return textfmt.ClipBytes(notes, firstTooLong-1)
}

// Decisions retains the original words and provenance of each user choice.
func Decisions(out *prompts.CompactRecovery, decisions []db.TodoDecisionRow, normalizeMemoryLine func(string) string) map[string]bool {
	slices.SortFunc(decisions, func(a, b db.TodoDecisionRow) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	seenDecisions := map[string]bool{}
	for _, r := range decisions {
		if r.SupersededBy != "" || r.Source != db.DecisionManual && r.Source != db.DecisionThread && r.Source != db.DecisionCard {
			continue
		}
		seenDecisions[normalizeMemoryLine(r.Choice)] = true
		out.Decisions = append(out.Decisions, prompts.RecoveryEntry{
			Source: fmt.Sprintf("todo/%s/decision/%s source=%s %s/%s/%s at=%s", r.TodoID, r.ID, r.Source, r.SourceMachine, r.SourceSession, r.SourceMessage, r.CreatedAt.Format(time.RFC3339)),
			Text:   r.Choice,
		})
	}
	return seenDecisions
}
