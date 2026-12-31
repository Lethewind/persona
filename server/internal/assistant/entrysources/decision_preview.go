package entrysources

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// DecisionText keeps the same quote and context filtering in snapshots and handoffs.
func DecisionText(e proto.AssistantEntry) string {
	text := textfmt.OneLine(prompts.ContextBody(e.Text))
	quote := textfmt.OneLine(prompts.ContextBody(e.Quote))
	switch {
	case text == "" && quote == "":
		return ""
	case quote == "":
		return text
	case text == "" || text == quote || strings.Contains(text, quote):
		if text != "" {
			return text
		}
		return quote
	default:
		return fmt.Sprintf("%s (quote: %q)", text, quote)
	}
}

func entryTagValue(tags []string, prefix string) string {
	for _, tag := range tags {
		if v, ok := strings.CutPrefix(strings.TrimSpace(tag), prefix); ok {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return ""
}

func DecisionTodo(e proto.AssistantEntry) string {
	return entryTagValue(e.Tag, TodoTagPrefix)
}

func DecisionDirection(e proto.AssistantEntry) string {
	return entryTagValue(e.Tag, DirectionTagPrefix)
}

// DecisionEntries renders already visible decisions newest first, with their provenance.
func DecisionEntries(visible []proto.AssistantEntry, maxBytes, maxCount int, normalize func(string) string) []prompts.RecoveryEntry {
	if len(visible) == 0 {
		return nil
	}
	left := maxBytes
	seen := map[string]bool{}
	var out []prompts.RecoveryEntry
	for i := len(visible) - 1; i >= 0; i-- {
		e := visible[i]
		line := DecisionText(e)
		if line == "" {
			continue
		}
		norm := normalize(line)
		if seen[norm] {
			continue
		}
		if len(line) > left {
			continue
		}
		seen[norm] = true
		left -= len(line)
		src := fmt.Sprintf("entry/%s trust=%s", e.ID, e.Trust)
		if e.Source.Session != "" {
			src += " " + e.Source.Machine + "/" + e.Source.Session
		}
		if !e.At.IsZero() {
			src += " at=" + e.At.UTC().Format(time.RFC3339)
		}
		out = append(out, prompts.RecoveryEntry{Source: src, Text: line})
		if left == 0 || len(out) >= maxCount {
			break
		}
	}
	return out
}
