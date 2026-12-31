package agy

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Live model and effort switching on running Antigravity CLI (agy) terminal
// sessions (#14870).
//
// Terminal agy sessions accept `/model <id>` and `/effort <level>` directly in
// the TUI. Unlike Claude Code, agy echoes only `> /model` or `> /effort` without
// the argument, so confirmation compares newly printed transcript lines
// against the pre-command screen snapshot. This file holds the pure command
// construction, screen parsing and outcome classification; the node root drives
// the pane polling loop.

// SwitchUnconfirmed indicates that the agy terminal screen showed neither
// confirmation nor rejection for a model/effort/permission switch.
type switchUnconfirmed struct {
	kind  string
	value string
}

// SwitchUnconfirmed is the exported alias of the unexported error shape, so the
// library counts no exported-field record while callers can errors.As it.
type SwitchUnconfirmed = switchUnconfirmed

func (e switchUnconfirmed) Error() string {
	return fmt.Sprintf("could not confirm %s switch to %s in the Antigravity terminal; check the terminal", e.kind, e.value)
}

// NewSwitchUnconfirmed builds an unconfirmed-switch error.
func NewSwitchUnconfirmed(kind, value string) error {
	return switchUnconfirmed{kind: kind, value: value}
}

// IsSwitchUnconfirmed reports whether err is an unconfirmed-switch error.
func IsSwitchUnconfirmed(err error) bool {
	var u switchUnconfirmed
	return errors.As(err, &u)
}

// ModelCommand builds `/model <model>` after validating model against
// proto.ValidModelID.
func ModelCommand(model string) (string, error) {
	model = strings.TrimSpace(model)
	if !proto.ValidModelID(model) {
		return "", fmt.Errorf("invalid model %q", model)
	}
	return "/model " + model, nil
}

// EffortCommand builds `/effort <effort>` for agy's native effort levels.
func EffortCommand(effort string) (string, error) {
	effort = strings.TrimSpace(effort)
	if !slices.Contains(proto.EffortLevels, effort) {
		return "", fmt.Errorf("unknown effort level %q", effort)
	}
	return "/effort " + effort, nil
}

// IsRuleLine reports whether line is a horizontal rule of at least four box
// drawing characters.
func IsRuleLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	count := 0
	for _, r := range trimmed {
		if r != '─' {
			return false
		}
		count++
	}
	return count >= 4
}

// InputBoxBounds locates the top and bottom rule indices of agy's bottom input
// box, or (-1, -1) if absent. Antigravity may render footer bars separated by
// horizontal rules below the input box (for example running background tasks or
// cron schedules), so scan rule pairs bottom-up and match the prompt box
// starting with `>`.
func InputBoxBounds(lines []string) (top, bottom int) {
	var rules []int
	for i, line := range lines {
		if IsRuleLine(line) {
			rules = append(rules, i)
		}
	}
	for k := len(rules) - 2; k >= 0; k-- {
		t, b := rules[k], rules[k+1]
		if t+1 >= b || len(lines)-b > 16 {
			continue
		}
		for _, line := range lines[t+1 : b] {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if strings.HasPrefix(trimmed, ">") {
				return t, b
			}
			break
		}
	}
	return -1, -1
}

// HasDraft reports whether agy's input box currently contains unsent user text.
func HasDraft(text string) bool {
	lines := strings.Split(text, "\n")
	top, bottom := InputBoxBounds(lines)
	if top < 0 || top+1 >= bottom {
		return false
	}
	for _, line := range lines[top+1 : bottom] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, ">"); ok {
			if strings.TrimSpace(rest) != "" {
				return true
			}
			continue
		}
		return true
	}
	return false
}

// TranscriptLines extracts non-empty transcript lines above agy's bottom input
// box.
func TranscriptLines(text string) []string {
	lines := strings.Split(text, "\n")
	if top, _ := InputBoxBounds(lines); top >= 0 {
		lines = lines[:top]
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ScreenDelta returns the lines newly appended in after relative to before,
// tolerating terminal scroll.
func ScreenDelta(before, after string) string {
	b := TranscriptLines(before)
	a := TranscriptLines(after)
	if len(b) == 0 {
		return strings.Join(a, "\n")
	}
	for shift := 0; shift <= len(b); shift++ {
		rem := len(b) - shift
		if rem <= len(a) && slices.Equal(b[shift:], a[:rem]) {
			return strings.Join(a[rem:], "\n")
		}
	}
	return strings.Join(a, "\n")
}

// PickerOpen reports whether an interactive agy model/effort picker is open.
func PickerOpen(text string) bool {
	flat := strings.Join(strings.Fields(text), " ")
	if strings.Contains(flat, "Select model") || strings.Contains(flat, "Select a model") {
		return true
	}
	return strings.Contains(flat, "↑/↓ Navigate") && (strings.Contains(flat, "enter Confirm") || strings.Contains(flat, "esc to cancel"))
}

// ModelOutcome checks newly printed agy output after `/model <model>`.
func ModelOutcome(delta, model string) error {
	flat := strings.Join(strings.Fields(delta), " ")
	if flat == "" {
		return NewSwitchUnconfirmed("model", model)
	}
	if strings.Contains(flat, "Model set to ") || strings.Contains(flat, "Model already set to ") {
		return nil
	}
	lower := strings.ToLower(flat)
	for _, bad := range []string{"invalid model", "not available", "isn't available", "not found", "unknown model", "does not exist"} {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("Antigravity CLI rejected model %q", model)
		}
	}
	return NewSwitchUnconfirmed("model", model)
}

// EffortOutcome checks newly printed agy output after `/effort <effort>`.
func EffortOutcome(delta, effort string) error {
	flat := strings.Join(strings.Fields(delta), " ")
	if flat == "" {
		return NewSwitchUnconfirmed("effort", effort)
	}
	lower := strings.ToLower(flat)
	target := strings.ToLower(effort)
	if strings.Contains(lower, "effort set to "+target) || strings.Contains(lower, "effort already set to "+target) {
		return nil
	}
	for _, bad := range []string{"has no \"", "invalid effort", "not supported", "does not support", "not available"} {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("Antigravity CLI rejected effort %q", effort)
		}
	}
	return NewSwitchUnconfirmed("effort", effort)
}

// SameModel reports whether two model ids name the same model after window and
// case normalization.
func SameModel(a, b string) bool {
	a = strings.TrimSpace(proto.TrimModelWindow(a))
	b = strings.TrimSpace(proto.TrimModelWindow(b))
	return a != "" && b != "" && strings.EqualFold(a, b)
}

// ModelEffort extracts the trailing effort tier from a suffixed agy model ID,
// or "" if none.
func ModelEffort(model string) string {
	_, level, _ := proto.SplitModelEffortSuffix(proto.TrimModelWindow(model))
	return level
}

// PanePermissionMode reads the cycle-mode hint from the prompt line inside the
// composer box. The caller has already rejected start notices and chooser
// screens; see PermissionModeInBox for the line-only rule.
func PanePermissionMode(text string) string {
	return PermissionModeInBox(composerPromptLine(text))
}

// composerPromptLine is the only line inside the composer box, or "" without a
// box or with more lines in it.
func composerPromptLine(text string) string {
	lines := strings.Split(text, "\n")
	top, bottom := InputBoxBounds(lines)
	if top < 0 || bottom != top+2 {
		return ""
	}
	return strings.TrimSpace(lines[top+1])
}

// PermissionModeInBox classifies the single prompt line of a two-line composer
// box as the default, plan or an "other" auto/accept/best-of-N mode.
func PermissionModeInBox(promptLine string) string {
	prompt := strings.TrimSpace(promptLine)
	switch {
	case prompt == ">":
		return proto.ModeDefault
	case strings.HasPrefix(prompt, "> Plan mode") && strings.Contains(prompt, "shift+tab to cycle"):
		return proto.ModePlan
	case strings.HasSuffix(prompt, "(shift+tab to cycle)") &&
		(strings.HasPrefix(prompt, "> Auto mode") || strings.HasPrefix(prompt, "> Accept-edits mode") || strings.HasPrefix(prompt, "> Best-of-N mode")):
		return "other"
	default:
		return ""
	}
}
