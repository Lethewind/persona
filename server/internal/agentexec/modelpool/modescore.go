package modelpool

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/builtin"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// This file owns the pure decision / parsing cores extracted from the node's modes.go: argv flag reads, mode and
// effort validation, Codex policy reverse-mapping, TUI footer/prompt parsing, draft clipping, and the /effort picker
// and outcome parsers. The node keeps the Node-coupled orchestration, the mutable processArgv lookup, the rpc/i18n
// refusal construction and the package vars shared with other node files; its modes.go functions are thin delegators.

// EffortAuto is the model's own default effort level (Claude Code 2.1.316). It is not a level --effort takes and
// has no picker slot; only `/effort auto` knows it.
const EffortAuto = "auto"

// ArgsCanBypass reports whether the arguments name a flag that puts bypassPermissions in the shift+tab cycle:
// --dangerously-skip-permissions, --allow-dangerously-skip-permissions or --permission-mode bypassPermissions,
// before a "--" (what follows it is the prompt).
func ArgsCanBypass(args []string) bool {
	for i, a := range args {
		switch {
		case a == "--":
			return false
		case a == "--dangerously-skip-permissions", a == "--allow-dangerously-skip-permissions", a == "--permission-mode="+proto.ModeBypass:
			return true
		case a == "--permission-mode" && i+1 < len(args) && args[i+1] == proto.ModeBypass:
			return true
		}
	}
	return false
}

// ArgsPermissionMode returns the starting permission mode passed before "--" in a process's arguments, or "".
// Explicit --permission-mode takes precedence over --dangerously-skip-permissions; --allow-dangerously-skip-permissions
// only enables bypass in the shift+tab cycle and does not imply starting in bypassPermissions.
func ArgsPermissionMode(args []string) string {
	mode := ""
	skip := false
	for i, a := range args {
		switch {
		case a == "--":
			if mode != "" {
				return mode
			}
			if skip {
				return proto.ModeBypass
			}
			return ""
		case a == "--dangerously-skip-permissions":
			skip = true
		case strings.HasPrefix(a, "--permission-mode="):
			mode = strings.TrimPrefix(a, "--permission-mode=")
		case a == "--permission-mode" && i+1 < len(args):
			mode = args[i+1]
		}
	}
	if mode != "" {
		return mode
	}
	if skip {
		return proto.ModeBypass
	}
	return ""
}

// ValidateModeEffort validates a mode / effort against the closed vocabularies the node passes (the node's
// permissionModes and effortLevels vars, which include EffortAuto). It returns the same plain errors the node's
// validModes produced before wrapping them in a coded refusal.
func ValidateModeEffort(mode, effort string, permissionModes, effortLevels []string) error {
	if mode != "" && !slices.Contains(permissionModes, mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	if effort != "" && !slices.Contains(effortLevels, effort) {
		return fmt.Errorf("unknown effort level %q", effort)
	}
	return nil
}

// ValidateModesForAgent validates a start's mode / effort against the launcher's agent family: a Codex start takes
// Codex's own effort list (ultra included, proto.CodexEffortLevels); TRAE CLI uses the same vocabulary without auto.
// The node resolves its launcher name to an agent family before calling, because the name-to-family rule lives in
// agentexec.
func ValidateModesForAgent(agentType, mode, effort string) error {
	if mode != "" && !slices.Contains(proto.PermissionModes, mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	if !builtin.EffortSupported(agentType, effort) {
		return fmt.Errorf("unknown effort level %q", effort)
	}
	return nil
}

// ModeFlags builds the claude flags starting a session with a mode / effort (values already validated).
func ModeFlags(mode, effort string) string {
	var b strings.Builder
	if mode != "" {
		b.WriteString(" --permission-mode " + mode)
	}
	if effort != "" && effort != EffortAuto { // no flag is the model's default
		b.WriteString(" --effort " + effort)
	}
	return b.String()
}

// ModeFromCodex reads the app's mode back from what an assistant's Codex turn ran with (codexPolicy in reverse), so
// it survives a node restart. acceptEdits runs like default and reads back as default. The approval/sandbox pairs
// are the same table the node's codexCapabilitySpec resolves; this core owns the reverse read so it is testable
// without the node subtree.
func ModeFromCodex(approval, sandbox string) string {
	// Older assistant turns used node-approved untrusted requests for full access and read-only plan mode.
	if approval == "untrusted" && sandbox == "danger-full-access" {
		return proto.ModeBypass
	}
	if approval == "untrusted" && sandbox == "read-only" {
		return proto.ModePlan
	}
	for _, mode := range []string{"default", "auto", proto.ModePlan, proto.ModeBypass} {
		if a, s := codexPolicyPair(mode); a == approval && s == sandbox {
			return mode
		}
	}
	return ""
}

// codexPolicyPair is the thread approval / sandbox pair codexPolicy yields for a Persona mode.
func codexPolicyPair(mode string) (approval, sandbox string) {
	switch mode {
	case proto.ModePlan:
		return "never", "read-only"
	case "auto":
		return "on-request", "workspace-write"
	case proto.ModeBypass:
		return "never", "danger-full-access"
	default: // "default" and the legacy acceptEdits vocabulary
		return "untrusted", "workspace-write"
	}
}

// TuiFooterLines returns the lines under a real input box's bottom rule, or nil when no composer is visible. Two
// rules alone are not enough: question and permission dialogs draw them too, and their hints are not permission modes.
func TuiFooterLines(text string) []string {
	if screen.ParseDialog(text) != nil {
		return nil
	}
	lines := strings.Split(text, "\n")
	var rules []int
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "──") {
			rules = append(rules, i)
		}
	}
	for r := len(rules) - 1; r >= 1; r-- {
		end := rules[r]
		start := rules[r-1]
		if start+1 >= end {
			continue
		}
		prompt := strings.TrimSpace(lines[start+1])
		if strings.HasPrefix(prompt, "❯") || strings.HasPrefix(prompt, "!") {
			return lines[end+1:]
		}
	}
	return nil
}

// TuiComposerVisible reports whether the input box's bottom rule is visible, even when a draft or dialog hides the
// idle hint that would identify a specific mode.
func TuiComposerVisible(screenText string) bool {
	return TuiFooterLines(screenText) != nil
}

// TuiPromptingScreen reports a visible composer without a recognized bypass or plan mode. Other screens, including a
// status panel that exposes no current mode, do not override transcript evidence.
func TuiPromptingScreen(text string) bool {
	return TuiComposerVisible(text)
}

// TuiMode reads the permission mode off the TUI's footer: the lines under the input box's bottom rule.
func TuiMode(screenText string) string {
	footer := TuiFooterLines(screenText)
	if len(footer) == 0 {
		return ""
	}
	for _, l := range footer {
		switch {
		case strings.Contains(l, "accept edits on"):
			return "acceptEdits"
		case strings.Contains(l, "plan mode on"):
			return "plan"
		case strings.Contains(l, "auto mode on"):
			return "auto"
		case strings.Contains(l, "don't ask"):
			return "dontAsk"
		case strings.Contains(l, "bypass permissions on"):
			return "bypassPermissions"
		}
	}
	for _, l := range footer {
		if strings.Contains(l, "manual mode on") || strings.Contains(l, "? for shortcuts") || strings.Contains(l, "← for agents") {
			return "default"
		}
	}
	return ""
}

// TuiPromptEmpty reports whether nothing is typed in the TUI's input box (the hint text on a fresh session counts as
// empty), so the /effort command is not appended to someone's draft.
func TuiPromptEmpty(screenText string) bool {
	text, ok := TuiPromptText(screenText)
	return ok && PromptTextEmpty(text)
}

// PromptTextEmpty reports whether the box's text (TuiPromptText) is nothing typed: no text, or the new-session tip.
func PromptTextEmpty(text string) bool { return text == "" || strings.HasPrefix(text, `Try "`) }

// TuiPromptText is the text of the last `❯` row of a plain screen, with the rows under it when a rule closes them (the
// box's bottom rule: a draft that wraps or has several lines), trimmed; ok is false when no row starts with `❯`.
func TuiPromptText(screenText string) (string, bool) {
	lines := strings.Split(screenText, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		rest, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "❯")
		if !ok {
			continue
		}
		rows := []string{strings.TrimSpace(rest)}
		for j, l := range lines[i+1:] {
			if strings.HasPrefix(strings.TrimSpace(l), "──") {
				for _, r := range lines[i+1 : i+1+j] {
					rows = append(rows, strings.TrimSpace(r))
				}
				break
			}
		}
		return strings.TrimSpace(strings.Join(rows, "\n")), true
	}
	return "", false
}

// ClipDraft is a box's text as a refusal names it: its first 200 characters.
func ClipDraft(text string) string {
	if r := []rune(text); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return text
}

// InputDraftRefusalKey returns the i18n key for a draft refusal: rpc-errors.<what>_input_draft, with the _plain
// suffix when the box was read without colors and not probed (Claude's grey suggestion counts too). The unclear
// variant uses rpc-errors.input_box_unclear and is composed by the node caller.
func InputDraftRefusalKey(what string, plain bool) string {
	key := "rpc-errors." + what + "_input_draft"
	if plain {
		key += "_plain"
	}
	return key
}

// EffortPickerLevels are the slots of the /effort picker, left to right.
var EffortPickerLevels = proto.EffortLevels

// EffortPickerKeys moves the /effort picker from wherever it opened to a level: all the way left, then right.
// From the left end (low) one stop right per level; the slider has stops past max (ultracode), so 6 lefts reach low.
func EffortPickerKeys(effort string) []string {
	keys := []string{"left", "left", "left", "left", "left", "left"}
	for range slices.Index(EffortPickerLevels, effort) {
		keys = append(keys, "right")
	}
	return keys
}

// EffortSliderTitleRe and EffortSliderFooterRe are the 2.1.330 slider heading/footer rules. The node keeps its own
// copies of the same literals for effort_picker.go's close-watcher (this package may not import node), matching the
// split already used for the classification regexes in classify.go.
var (
	effortSliderTitleRe  = lazyre.New(`(?m)^[\t ]*Effort[\t ]*\r?$`)
	effortSliderFooterRe = lazyre.New(`(?i)^←/→ (?:to )?adjust · (?:(s) (?:to )?use this session only · enter (?:to )?save|enter (?:to )?use this session only) · esc(?:ape)? (?:to )?cancel$`)
)

// EffortSliderConfirmKey returns the session-only key from the active slider footer introduced in 2.1.330.
// It returns an empty string when the heading or footer is missing. Joining fields handles narrow panes.
func EffortSliderConfirmKey(screenText string) string {
	start := strings.LastIndex(screenText, "←/→")
	if start < 0 || !effortSliderTitleRe.MatchString(screenText[:start]) {
		return ""
	}
	match := effortSliderFooterRe.FindStringSubmatch(strings.Join(strings.Fields(screenText[start:]), " "))
	if match == nil {
		return ""
	}
	if match[1] != "" {
		return "s"
	}
	return "enter"
}

// EffortPicker says which /effort picker is on screen: "list" and "session-slider" confirm for this session with "s",
// "slider" with Enter; "" is none. Claude Code 2.1.330's slider footer says "s to use this session only" where Enter
// would save the level as the default, and Enter itself says "use this session only" when that is all it does (no
// "s" then). A narrow pane wraps the footer, so it is read with the lines joined.
func EffortPicker(screenText string) string {
	switch EffortSliderConfirmKey(screenText) {
	case "s":
		return "session-slider"
	case "enter":
		return "slider"
	}

	flat := strings.Join(strings.Fields(screenText), " ")
	switch {
	case strings.Contains(flat, "for this session only"):
		return "list"
	case strings.Contains(flat, "Effort") && strings.Contains(flat, "adjust") && strings.Contains(flat, "Enter to confirm"):
		return "slider"
	}
	return ""
}

// effortStatusRe matches Claude's effort indicator above the input box, even if the result text scrolled off.
var effortStatusRe = lazyre.New(`(?m)^[\t ]*[○◐●◉◈][\t ]+(low|medium|high|xhigh|max)[\t ]+·[\t ]+/effort[\t ]*\r?$`)

// EffortOutcome reads what Claude Code printed once the picker closed. An effort set in the environment
// (CLAUDE_CODE_EFFORT_LEVEL: the env block of Claude's settings.json, or a launcher) wins over the session's: say so
// instead of claiming it changed. Auto lands on whichever level is the model's default, so any level counts.
func EffortOutcome(screenText, effort string) error {
	flat := strings.Join(strings.Fields(screenText), " ")
	if i := strings.LastIndex(flat, "CLAUDE_CODE_EFFORT_LEVEL="); i >= 0 {
		v := strings.TrimRight(strings.Fields(flat[i+len("CLAUDE_CODE_EFFORT_LEVEL="):] + " ")[0], ".,;:")
		if v != effort && strings.Contains(flat[i:], "overrides") {
			return fmt.Errorf("这台电脑设了 CLAUDE_CODE_EFFORT_LEVEL=%s（Claude 的 settings.json 的 env 或启动器里），它优先于会话里改的值，要改得先去掉它", v)
		}
	}
	if status := effortStatusRe.FindStringSubmatch(screenText); status != nil && (effort == EffortAuto || status[1] == effort) {
		return nil
	}
	if effort == EffortAuto {
		if strings.Contains(flat, "effort level to ") {
			return nil
		}
	} else if strings.Contains(flat, "effort level to "+effort) || strings.Contains(flat, "● "+effort+" ") || strings.Contains(flat, "◈ "+effort+" ") {
		return nil
	}
	return fmt.Errorf("思考强度可能没改成 %s，请在终端里确认", effort)
}
