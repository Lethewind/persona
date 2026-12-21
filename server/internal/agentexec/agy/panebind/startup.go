package panebind

import (
	"strings"

	"github.com/nwverse/persona/server/internal/screen"
)

// TrustKeys are the keys that answer agy's trust dialog by trusting the folder, nil when the screen does not show it.
// The dialog is known by its question ("Do you trust the contents of this project?") and the option by what it says
// ("Yes, I trust this folder"), not by its place.
func TrustKeys(text string) []string {
	if !strings.Contains(strings.ToLower(text), "do you trust") {
		return nil
	}
	d := screen.ParseDialog(text)
	if d == nil {
		return nil
	}
	for _, o := range d.Options {
		if l := strings.ToLower(o.Label); (strings.HasPrefix(l, "yes") || strings.HasPrefix(l, "trust")) && len(o.Keys) > 0 {
			return o.Keys
		}
	}
	return nil
}

// ColorPicker recognizes the only setup screen where the node may press Enter.
func ColorPicker(text string) bool {
	inPicker, selected, choices := false, false, 0
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for index, line := range lines {
		line = strings.TrimSpace(line)
		if !inPicker {
			inPicker = strings.TrimSuffix(line, ":") == "Choose your color scheme"
			continue
		}
		footer := strings.ToLower(line)
		if strings.Contains(footer, "↑/↓ navigate") && (strings.Contains(footer, "enter confirm") ||
			strings.Contains(footer, "enter select") || strings.Contains(footer, "enter save")) {
			return index == len(lines)-1 && selected && choices >= 2
		}
		// Wide terminals show a code sample next to the list. Only the left column is selectable.
		if edge := strings.IndexAny(line, "╭│╰"); edge >= 0 {
			line = strings.TrimSpace(line[:edge])
		}
		if line == "" || (line == "Color Scheme" && choices == 0) {
			continue
		}
		cursor := strings.HasPrefix(line, "> ") || strings.HasPrefix(line, "❯ ")
		label := strings.TrimSpace(strings.TrimLeft(line, ">❯"))
		label = strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(label), " (current)"), " (default)")
		switch label {
		case "terminal", "system", "light", "dark", "solarized light", "solarized dark",
			"colorblind-friendly light", "colorblind-friendly dark", "tokyo night":
			choices++
		default:
			return false
		}
		if cursor && selected {
			return false
		}
		selected = selected || cursor
	}
	return false
}

// EligibilityFailed matches the CLI's two-line warning, not a mention of the error
// in the user's prompt. A previous launch can still be visible in a reused pane.
// Never forward the diagnostic itself: its detail can include account information.
func EligibilityFailed(text string) bool {
	if !strings.Contains(text, "Eligibility check failed:") {
		return false
	}
	header, failed, rule := false, false, false
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if header && strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(line, "⎿")), "Eligibility check failed:") {
			failed = true
		} else if strings.Contains(line, "agent-start-") || strings.Contains(line, "Antigravity CLI") || (!rule && strings.HasPrefix(line, "> ")) {
			failed = false
		}
		// Wrapped user text is indented. The CLI paints the warning at
		// the left edge and may include placeholder text in the input box.
		header = strings.HasPrefix(raw, "⚠") && (line == "⚠ Eligibility Check" || line == "⚠️ Eligibility Check")
		rule = strings.HasPrefix(line, "────────") && strings.Trim(line, "─") == ""
	}
	return failed
}

// readyHint is the default footer under agy's input box.
const readyHint = "? for shortcuts"

// InputReady recognizes the default footer or the input box agy draws above a custom status line.
func InputReady(text string) bool {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	last := len(lines) - 1
	if strings.HasPrefix(strings.TrimSpace(lines[last]), readyHint) {
		return true
	}
	// Look for the closing rule at the bottom of the frame or just above the status line. The two rules
	// span the same width, with a single prompt row between them.
	for bottom := last; bottom >= 2 && bottom >= last-1; bottom-- {
		rule := strings.TrimSpace(lines[bottom])
		if len(rule) < len("────────") || strings.Trim(rule, "─") != "" || strings.TrimSpace(lines[bottom-2]) != rule {
			continue
		}
		prompt := strings.TrimSpace(lines[bottom-1])
		if prompt == ">" || strings.HasPrefix(prompt, "> ") {
			return true
		}
	}
	return false
}
