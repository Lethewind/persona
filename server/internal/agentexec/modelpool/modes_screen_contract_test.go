package modelpool

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// White-box tests migrated from the node root's modes_*_test.go (#33387,
// W10-1b1). They exercise the pure mode/effort screen rules directly; the
// Node-coupled delivery contracts stay in the node package.

func TestTuiMode(t *testing.T) {
	const box = "────\n❯ \n────\n"
	cases := map[string]string{
		box + "  ⏸ manual mode on · ? for shortcuts · ← for agents": "default",
		box + "  ? for shortcuts":                               "default",
		box + "  ⏵⏵ accept edits on (shift+tab to cycle)":       "acceptEdits",
		box + "  ⏸ plan mode on (shift+tab to cycle)\n\n":       "plan",
		box + "  ⏵⏵ auto mode on (shift+tab to cycle)":          "auto",
		box + "  ⏵⏵ don't ask on (shift+tab to cycle)":          "dontAsk",
		box + "  ⏵⏵ bypass permissions on (shift+tab to cycle)": "bypassPermissions",
		// Chat text mentioning a mode, far above the footer, does not count.
		"I turned plan mode on for you\n" + box + "\n\n\n\n\n": "",
	}
	for screen, want := range cases {
		if got := TuiMode(screen); got != want {
			t.Errorf("TuiMode(%q) = %q, want %q", screen, got, want)
		}
	}
}

func TestTuiPromptEmpty(t *testing.T) {
	for screen, want := range map[string]bool{
		"────\n❯ \n────\n  ? for shortcuts":                                         true,
		"────\n❯ Try \"create a util logging.py that...\"\n────\n  ? for shortcuts": true,
		"────\n❯ half-typed draft\n────\n  ? for shortcuts":                         false,
		"no prompt here": false,
	} {
		if got := TuiPromptEmpty(screen); got != want {
			t.Errorf("TuiPromptEmpty(%q) = %v", screen, got)
		}
	}
}

func TestValidModesAndFlags(t *testing.T) {
	effortLevels := append([]string{EffortAuto}, proto.EffortLevels...)
	permissionModes := proto.PermissionModes
	if err := ValidateModeEffort("plan", "xhigh", permissionModes, effortLevels); err != nil {
		t.Fatal(err)
	}
	if err := ValidateModeEffort("", "auto", permissionModes, effortLevels); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]string{{"yolo", ""}, {"", "ultra"}, {"plan; rm -rf ~", ""}} {
		if ValidateModeEffort(bad[0], bad[1], permissionModes, effortLevels) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if got := ModeFlags("acceptEdits", "low"); got != " --permission-mode acceptEdits --effort low" {
		t.Errorf("flags %q", got)
	}
	// --effort rejects auto (Claude Code 2.1.316 warns and uses the default): auto is starting without the flag.
	if got := ModeFlags("plan", "auto"); got != " --permission-mode plan" {
		t.Errorf("auto flags %q", got)
	}
	if ModeFlags("", "") != "" {
		t.Error("empty flags")
	}
}

func TestEffortPickerAndOutcome(t *testing.T) {
	b, err := os.ReadFile("testdata/claude-2.1.206-effort-slider-46.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := EffortPicker(string(b)); got != "slider" {
		t.Fatalf("slider: %q", got)
	}
	if got := EffortPicker("Choose effort\n  ● high  for this session only (s)"); got != "list" {
		t.Fatalf("list: %q", got)
	}
	if got := EffortPicker("❯ \n  ⏸ manual mode on"); got != "" {
		t.Fatalf("none: %q", got)
	}
	// Claude Code 2.1.330 (#13534): Enter saves the level as the default for new sessions, "s" keeps it to this session.
	for name, footer := range map[string]string{
		"one line":   "  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel",
		"wrapped":    "  ←/→ to adjust · s to use this session\n  only · Enter to save · Esc to\n  cancel",
		"bare hints": "  ←/→ adjust · s use this session only · enter save · esc cancel",
	} {
		if got := EffortPicker(effortSlider330Migrated(footer)); got != "session-slider" {
			t.Errorf("2.1.330 %s: %q", name, got)
		}
	}
	// Already on the session's own level: Enter says it only uses it for this session, and there is no "s".
	if got := EffortPicker(effortSlider330Migrated("  ←/→ to adjust · Enter to use this session only · Esc to cancel")); got != "slider" {
		t.Fatalf("2.1.330 Enter for this session: %q", got)
	}
	// After it closes, the confirmation is not the picker.
	if got := EffortPicker("❯ /effort\n  ⎿  Set effort level to medium (this session only)\n\n❯ "); got != "" {
		t.Fatalf("closed: %q", got)
	}
	// A launcher's CLAUDE_CODE_EFFORT_LEVEL wins over the session's: told, not claimed as done.
	env := "❯ /effort\n  ⎿  CLAUDE_CODE_EFFORT_LEVEL=max overrides\n     this session — clear it and xhigh takes\n     over"
	if err := EffortOutcome(env, "xhigh"); err == nil || !strings.Contains(err.Error(), "CLAUDE_CODE_EFFORT_LEVEL=max") {
		t.Fatalf("env override: %v", err)
	}
	if err := EffortOutcome("  ⎿  Set effort level to high (this session)", "high"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := EffortOutcome("  ⎿  Set effort level to medium (this session only): Balanced", "auto"); err != nil {
		t.Fatalf("auto takes whichever level is the default: %v", err)
	}
	if err := EffortOutcome("❯ /effort\n  ⎿  Cancelled\n", "auto"); err == nil {
		t.Fatal("cancelled should not count as auto confirmed")
	}
	if err := EffortOutcome("❯ \n", "low"); err == nil {
		t.Fatal("nothing said: should not count as changed")
	}
}

func TestEffortPicker330(t *testing.T) {
	slider330Body := "\n  Effort\n\n  Faster                             Smarter\n" +
		"  ────────────────────▲─────────────────────\n  low     medium     high     xhigh      max\n\n"
	slider330Save := slider330Body + "  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel\n"
	slider330Enter := slider330Body + "  ←/→ to adjust · Enter to use this session only · Esc to cancel\n"
	for _, tt := range []struct {
		name, screen, key string
	}{
		{"offers a session-only key", slider330Save, "s"},
		{"enter is session-only", slider330Enter, "enter"},
		{"wrapped footer", strings.Replace(slider330Save, "only · Enter", "\n  only · Enter", 1), "s"},
		{"ordinary output", "Effort\n  Use the arrows to adjust or save for later.\n❯ ", ""},
		{"footer in scrollback", slider330Save + "\n❯ ", ""},
		{"another dialog", strings.Replace(slider330Save, "Effort", "Volume", 1), ""},
		{"no session binding", slider330Body + "  ←/→ to adjust · Enter to save · Esc to cancel\n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := EffortSliderConfirmKey(tt.screen); got != tt.key {
				t.Errorf("confirmation key = %q, want %q", got, tt.key)
			}
			want := ""
			switch tt.key {
			case "s":
				want = "session-slider"
			case "enter":
				want = "slider"
			}
			if got := EffortPicker(tt.screen); got != want {
				t.Errorf("picker = %q, want %q", got, want)
			}
		})
	}
}

func TestEffortOutcome330(t *testing.T) {
	for _, tt := range []struct {
		screen, effort string
	}{
		{"⎿  Set effort level to medium (this session\n  only): Balanced approach", "medium"},
		{"  ○ low · /effort\n────\n❯ ", "low"},
		{"  ◐ medium · /effort\n────\n❯ ", "medium"},
		{"  ● high · /effort\n────\n❯ ", "high"},
		{"  ◉ xhigh · /effort\n────\n❯ ", "xhigh"},
		{"  ◈ max · /effort\n────\n❯ ", "max"},
		{"  ◐ medium · /effort\n────\n❯ ", "auto"},
	} {
		if err := EffortOutcome(tt.screen, tt.effort); err != nil {
			t.Errorf("EffortOutcome(%q, %q) = %v", tt.screen, tt.effort, err)
		}
	}
	for _, screen := range []string{"  ◐ medium · /effort\n────\n❯ ", "  ◉ xhigh · working"} {
		if err := EffortOutcome(screen, "xhigh"); err == nil {
			t.Errorf("EffortOutcome(%q, xhigh) accepted an unconfirmed change", screen)
		}
	}
}

func TestEffortPickerKeys(t *testing.T) {
	// The picker opens on the session's level; 6 lefts reach low (past ultracode on the slider), then one right per slot.
	for level, rights := range map[string]int{"low": 0, "medium": 1, "high": 2, "xhigh": 3, "max": 4} {
		keys := EffortPickerKeys(level)
		if len(keys) != 6+rights || slices.ContainsFunc(keys[:6], func(k string) bool { return k != "left" }) ||
			slices.ContainsFunc(keys[6:], func(k string) bool { return k != "right" }) {
			t.Errorf("%s: %v", level, keys)
		}
	}
	allLevels := append([]string{EffortAuto}, proto.EffortLevels...)
	if !slices.Contains(allLevels, EffortAuto) || slices.Contains(EffortPickerLevels, EffortAuto) {
		t.Fatal("auto is a level the app offers, not a picker slot")
	}
}

func TestArgsCanBypass(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"claude", "--dangerously-skip-permissions"}, true},
		{[]string{"node", "/opt/claude/cli.js", "--verbose", "--allow-dangerously-skip-permissions"}, true},
		{[]string{"claude", "--permission-mode", "bypassPermissions", "--resume", "s"}, true},
		{[]string{"claude", "--permission-mode=bypassPermissions"}, true},
		{[]string{"claude", "--permission-mode", "plan"}, false},
		{[]string{"claude", "--permission-mode"}, false},
		{[]string{"claude", "--resume", "s"}, false},
		{[]string{"claude", "--", "--dangerously-skip-permissions"}, false}, // after "--": the prompt
		{[]string{"claude", "explain --dangerously-skip-permissions"}, false},
		{nil, false},
	} {
		if got := ArgsCanBypass(c.args); got != c.want {
			t.Errorf("ArgsCanBypass(%q) = %v, want %v", c.args, got, c.want)
		}
	}
}

func TestTuiModeFooterVariants(t *testing.T) {
	withTrailingRule := strings.Join([]string{
		"────────────────────────",
		"❯ ",
		"────────────────────────",
		"  ? for shortcuts · ← for agents",
		"────────────────────────",
		"  status line",
	}, "\n")
	if got := TuiMode(withTrailingRule); got != "default" {
		t.Errorf("trailing rule footer = %q, want default", got)
	}

	explicitSecondLine := strings.Join([]string{
		"────────────────────────",
		"❯ ",
		"────────────────────────",
		"  ? for shortcuts",
		"  ⏵⏵ accept edits on (shift+tab to cycle)",
	}, "\n")
	if got := TuiMode(explicitSecondLine); got != "acceptEdits" {
		t.Errorf("explicit second line = %q, want acceptEdits", got)
	}

	agentsHint := strings.Join([]string{
		"────────────────────────",
		"❯ ",
		"────────────────────────",
		"  ← for agents",
	}, "\n")
	if got := TuiMode(agentsHint); got != "default" {
		t.Errorf("agents hint footer = %q, want default", got)
	}
}

// effortSlider330Migrated is Claude Code 2.1.330's /effort slider with footer as its key hints.
func effortSlider330Migrated(footer string) string {
	return "❯ /effort\n\n  Effort\n  ──────────▲\n  low     medium     high     xhigh      max     ultracode\n  " + EffortPickerDefaultHint +
		"\n\n" + footer + "\n"
}
