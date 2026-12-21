package modelpool

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidModesCodex maps generated approval/sandbox pairs through ModeFromCodex: every recognized pair round-trips
// to its expected mode, random pairs never panic and only ever yield a known mode or the safe empty default.
func TestRapidModesCodex(t *testing.T) {
	known := []struct {
		approval, sandbox, mode string
	}{
		{"untrusted", "danger-full-access", proto.ModeBypass},
		{"untrusted", "read-only", proto.ModePlan},
		{"untrusted", "workspace-write", "default"},
		{"on-request", "workspace-write", "auto"},
		{"never", "read-only", proto.ModePlan},
		{"never", "danger-full-access", proto.ModeBypass},
	}
	approvals := []string{"untrusted", "never", "on-request", ""}
	sandboxes := []string{"danger-full-access", "read-only", "workspace-write", ""}

	rapid.Check(t, func(rt *rapid.T) {
		// Independent oracle: the hard-coded pairs must map exactly.
		for _, c := range known {
			if got := ModeFromCodex(c.approval, c.sandbox); got != c.mode {
				rt.Fatalf("ModeFromCodex(%q,%q) = %q, want %q", c.approval, c.sandbox, got, c.mode)
			}
		}

		approval := rapid.SampledFrom(approvals).Draw(rt, "approval")
		sandbox := rapid.SampledFrom(sandboxes).Draw(rt, "sandbox")
		if rapid.Bool().Draw(rt, "randomPair") {
			approval = rapid.String().Draw(rt, "randomApproval")
			sandbox = rapid.String().Draw(rt, "randomSandbox")
		}
		got := ModeFromCodex(approval, sandbox)
		switch got {
		case "", "default", "auto", proto.ModePlan, proto.ModeBypass:
		default:
			rt.Fatalf("ModeFromCodex(%q,%q) returned unknown mode %q", approval, sandbox, got)
		}
	})
}

// TestRapidModesArgs generates arbitrary and structured argv slices. The bypass decision and the permission-mode read
// must never disagree: a read-back of bypassPermissions implies the bypass flag was seen; flags after "--" are prompt.
func TestRapidModesArgs(t *testing.T) {
	harmless := []string{"claude", "-p", "fix", "file.py", "--", "prompt", "foo/bar", "-x", "123"}
	safeArgs := []string{"claude", "-p", "fix", "file.py", "prompt", "foo/bar", "-x", "123"}
	flags := []struct {
		tokens    []string
		canBypass bool
		permMode  string
	}{
		{[]string{"--dangerously-skip-permissions"}, true, proto.ModeBypass},
		{[]string{"--allow-dangerously-skip-permissions"}, true, ""},
		{[]string{"--permission-mode=" + proto.ModeBypass}, true, proto.ModeBypass},
		{[]string{"--permission-mode", proto.ModeBypass}, true, proto.ModeBypass},
		{[]string{"--permission-mode=plan"}, false, "plan"},
		{[]string{"--permission-mode", "acceptEdits"}, false, "acceptEdits"},
	}

	rapid.Check(t, func(rt *rapid.T) {
		// Fully random argv: totality plus the one-way consistency implication.
		n := rapid.IntRange(0, 14).Draw(rt, "argc")
		args := make([]string, n)
		for i := range n {
			args[i] = rapid.SampledFrom(harmless).Draw(rt, "arg")
			if rapid.Bool().Draw(rt, "freeToken") {
				args[i] = rapid.String().Draw(rt, "freeArg")
			}
		}
		can := ArgsCanBypass(args)
		mode := ArgsPermissionMode(args)
		if mode == proto.ModeBypass && !can {
			rt.Fatalf("ArgsPermissionMode(%v) = bypass but ArgsCanBypass = false", args)
		}

		// Structured single-flag argv, placed at a random spot among harmless tokens, with an optional "--" before it.
		f := rapid.SampledFrom(flags).Draw(rt, "flag")
		headN := rapid.IntRange(0, 4).Draw(rt, "head")
		tailN := rapid.IntRange(0, 4).Draw(rt, "tail")
		structured := make([]string, 0, headN+len(f.tokens)+tailN+1)
		for range headN {
			structured = append(structured, rapid.SampledFrom(safeArgs).Draw(rt, "headArg"))
		}
		dashBefore := rapid.Bool().Draw(rt, "dashBeforeFlag")
		if dashBefore {
			structured = append(structured, "--")
		}
		structured = append(structured, f.tokens...)
		for range tailN {
			structured = append(structured, rapid.SampledFrom(safeArgs).Draw(rt, "tailArg"))
		}

		if dashBefore {
			if ArgsCanBypass(structured) {
				rt.Fatalf("flag after -- counted as bypass: %v", structured)
			}
			if got := ArgsPermissionMode(structured); got != "" {
				rt.Fatalf("flag after -- read as mode %q: %v", got, structured)
			}
			return
		}
		if got := ArgsCanBypass(structured); got != f.canBypass {
			rt.Fatalf("ArgsCanBypass(%v) = %v, want %v", structured, got, f.canBypass)
		}
		if got := ArgsPermissionMode(structured); got != f.permMode {
			rt.Fatalf("ArgsPermissionMode(%v) = %q, want %q", structured, got, f.permMode)
		}
	})
}

// TestRapidModesTui generates screen strings and checks every parser is total (never panics) with a bounded vocabulary,
// while canonical mode footer lines and prompt boxes round-trip to the expected classification.
func TestRapidModesTui(t *testing.T) {
	modeLines := []struct {
		line, mode string
	}{
		{"  ⏵⏵ accept edits on (shift+tab to cycle)", "acceptEdits"},
		{"  ⏸ plan mode on (shift+tab to cycle)\n\n", "plan"},
		{"  ⏵⏵ auto mode on (shift+tab to cycle)", "auto"},
		{"  ⏵⏵ don't ask on (shift+tab to cycle)", "dontAsk"},
		{"  ⏵⏵ bypass permissions on (shift+tab to cycle)", "bypassPermissions"},
		{"  ⏸ manual mode on · ? for shortcuts · ← for agents", "default"},
		{"  ? for shortcuts", "default"},
	}
	box := "────\n❯ \n────\n"

	rapid.Check(t, func(rt *rapid.T) {
		// Totally arbitrary screens: all parsers must be total and their results bounded.
		screen := rapid.String().Draw(rt, "screen")
		if got := TuiMode(screen); !tuiModeKnown(got) {
			rt.Fatalf("TuiMode(%q) = %q outside the known vocabulary", screen, got)
		}
		_ = TuiComposerVisible(screen)
		_ = TuiPromptingScreen(screen)
		_ = TuiPromptEmpty(screen)
		if text, ok := TuiPromptText(screen); ok {
			if text == "" {
				rt.Fatalf("TuiPromptText reported ok with empty text for %q", screen)
			}
		}
		_ = PromptTextEmpty(rapid.String().Draw(rt, "promptText"))

		clipped := ClipDraft(screen)
		if utf8.RuneCountInString(clipped) > 201 {
			rt.Fatalf("ClipDraft(%q) too long: %q", screen, clipped)
		}
		if utf8.RuneCountInString(screen) <= 200 && clipped != screen {
			rt.Fatalf("ClipDraft changed short text: %q -> %q", screen, clipped)
		}

		// Canonical footer lines under a real composer rule round-trip.
		c := rapid.SampledFrom(modeLines).Draw(rt, "modeLine")
		composed := box + c.line
		if got := TuiMode(composed); got != c.mode {
			rt.Fatalf("TuiMode(%q) = %q, want %q", composed, got, c.mode)
		}
		if !TuiComposerVisible(composed) || !TuiPromptingScreen(composed) {
			rt.Fatalf("composer not visible/prompting for %q", composed)
		}

		// Empty / tip prompt boxes read empty; a generated typed draft does not.
		if !TuiPromptEmpty(box + "  ? for shortcuts") {
			rt.Fatal("fresh empty box should read as empty")
		}
		tip := "────\n❯ Try \"create a util logging.py that...\"\n────\n  ? for shortcuts"
		if !TuiPromptEmpty(tip) {
			rt.Fatal("new-session tip should read as empty")
		}
		draft := rapid.SampledFrom([]string{"half-typed draft", "fix this bug", "hello world"}).Draw(rt, "draft")
		if TuiPromptEmpty("────\n❯ " + draft + "\n────\n  ? for shortcuts") {
			rt.Fatalf("typed draft %q read as empty", draft)
		}
	})
}

func tuiModeKnown(m string) bool {
	switch m {
	case "", "default", "acceptEdits", "plan", "auto", "dontAsk", "bypassPermissions":
		return true
	}
	return false
}

// TestRapidModesEffort generates picker/outcome screens: classification is total and bounded, canonical picker
// footers classify exactly, a matching effort status confirms, and effortPickerKeys has the left/right shape.
func TestRapidModesEffort(t *testing.T) {
	levels := append([]string{EffortAuto}, proto.EffortLevels...)
	footers := []struct {
		footer, picker, key string
	}{
		{"  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel", "session-slider", "s"},
		{"  ←/→ to adjust · Enter to use this session only · Esc to cancel", "slider", "enter"},
		// The 2.1.2xx "Enter to confirm" slider exposes no session-only key; the caller defaults to Enter.
		{"  ←/→ to adjust · Enter to confirm · Esc to cancel", "slider", ""},
	}

	rapid.Check(t, func(rt *rapid.T) {
		screen := rapid.String().Draw(rt, "screen")
		switch got := EffortPicker(screen); got {
		case "", "list", "slider", "session-slider":
		default:
			rt.Fatalf("EffortPicker(%q) = %q outside vocabulary", screen, got)
		}
		switch got := EffortSliderConfirmKey(screen); got {
		case "", "s", "enter":
		default:
			rt.Fatalf("EffortSliderConfirmKey(%q) = %q", screen, got)
		}
		effort := rapid.SampledFrom(levels).Draw(rt, "effort")
		_ = EffortOutcome(screen, effort) // total: nil or a plain error

		// Canonical 2.1.330/2.1.2xx footers classify exactly.
		f := rapid.SampledFrom(footers).Draw(rt, "footer")
		pickerScreen := "❯ /effort\n\n  Effort\n  low     medium     high     xhigh      max\n  " +
			"The default effort for this model\n\n" + f.footer + "\n"
		if got := EffortPicker(pickerScreen); got != f.picker {
			rt.Fatalf("EffortPicker(footer %q) = %q, want %q", f.footer, got, f.picker)
		}
		if got := EffortSliderConfirmKey(pickerScreen); got != f.key {
			rt.Fatalf("EffortSliderConfirmKey(footer %q) = %q, want %q", f.footer, got, f.key)
		}

		// A status line for the requested level confirms; auto accepts any concrete level.
		level := rapid.SampledFrom(proto.EffortLevels).Draw(rt, "statusLevel")
		statusScreen := "  ● " + level + " · /effort\n────\n❯ "
		if err := EffortOutcome(statusScreen, level); err != nil {
			rt.Fatalf("matching status %q rejected: %v", level, err)
		}
		if err := EffortOutcome(statusScreen, EffortAuto); err != nil {
			rt.Fatalf("auto should accept any concrete status %q: %v", level, err)
		}
	})

	// Key shape for every picker slot: six lefts then one right per slot index.
	for i, level := range proto.EffortLevels {
		keys := EffortPickerKeys(level)
		if len(keys) != 6+i {
			t.Fatalf("EffortPickerKeys(%q) len = %d, want %d", level, len(keys), 6+i)
		}
		for j := range 6 {
			if keys[j] != "left" {
				t.Fatalf("EffortPickerKeys(%q)[%d] = %q, want left", level, j, keys[j])
			}
		}
		for j := 6; j < len(keys); j++ {
			if keys[j] != "right" {
				t.Fatalf("EffortPickerKeys(%q)[%d] = %q, want right", level, j, keys[j])
			}
		}
	}
	// An unknown level still yields the six-left reset without panicking.
	if keys := EffortPickerKeys("__not_a_level__"); len(keys) != 6 {
		t.Fatalf("unknown level keys = %v, want six lefts", keys)
	}
}

// TestRapidModesDraftKey checks the plain-suffix key decision across generated what-values.
func TestRapidModesDraftKey(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		what := rapid.SampledFrom([]string{"effort", "speed", "model"}).Draw(rt, "what")
		plain := rapid.Bool().Draw(rt, "plain")
		got := InputDraftRefusalKey(what, plain)
		want := "rpc-errors." + what + "_input_draft"
		if plain {
			want += "_plain"
		}
		if got != want {
			rt.Fatalf("InputDraftRefusalKey(%q,%v) = %q, want %q", what, plain, got, want)
		}
		if !strings.HasPrefix(got, "rpc-errors.") {
			rt.Fatalf("key %q missing rpc-errors prefix", got)
		}
	})
}
