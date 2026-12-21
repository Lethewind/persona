package agy_test

// Migrated from server/internal/node/agy_model_switch_test.go (#33387, W10-1c2).
// These are the pure AGY model/effort command, draft and outcome rules, all
// owned by agentexec/agy. Assertions are preserved verbatim; only root aliases
// resolve to the domain API and the idle-screen fixture is re-homed here.

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
)

// agySwitchRulesIdleScreen is the empty agy input box frame the node-root suite used.
const agySwitchRulesIdleScreen = "" +
	" Antigravity CLI\n\n" +
	"────────────────────────────────────────────────────────────\n" +
	">\n" +
	"────────────────────────────────────────────────────────────\n" +
	"Gemini 4 Neon high │ Ctx 0.0% 0/1.05M\n"

func TestAgySwitchCommands(t *testing.T) {
	for in, want := range map[string]string{
		"gemini-4-neon-medium":   "/model gemini-4-neon-medium",
		" claude-opus-5-5-high ": "/model claude-opus-5-5-high",
		"gateway/model-x:free":   "/model gateway/model-x:free",
	} {
		got, err := agy.ModelCommand(in)
		if err != nil || got != want {
			t.Errorf("agy.ModelCommand(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", " ", "--model", "a b", "foo\n/clear", "foo;bar"} {
		if got, err := agy.ModelCommand(bad); err == nil {
			t.Errorf("agy.ModelCommand(%q) = %q, want error", bad, got)
		}
	}
	for _, level := range proto.EffortLevels {
		got, err := agy.EffortCommand(level)
		if err != nil || got != "/effort "+level {
			t.Errorf("agy.EffortCommand(%q) = %q, %v; want /effort %s", level, got, err, level)
		}
	}
	for _, bad := range []string{"", "auto", "ultra", "minimal", "high;rm"} {
		if got, err := agy.EffortCommand(bad); err == nil {
			t.Errorf("agy.EffortCommand(%q) = %q, want error", bad, got)
		}
	}
}

func TestAgyScreenDeltaAndDraft(t *testing.T) {
	if agy.HasDraft(agySwitchRulesIdleScreen) {
		t.Fatal("empty agy input box reported as draft")
	}
	draftScreen := strings.Replace(agySwitchRulesIdleScreen, "\n>\n", "\n> finish this edit\n", 1)
	if !agy.HasDraft(draftScreen) {
		t.Fatal("draft in agy input box not detected")
	}

	// Background task / cron status bar rendered below the input box with an extra horizontal rule must not be treated as a draft.
	cronFooterScreen := "" +
		"Antigravity CLI\n\n" +
		"────────────────────────────────────────────────────────────\n" +
		">\n" +
		"────────────────────────────────────────────────────────────\n" +
		"  ● [01:15:13] cron (every hour) running\n" +
		"────────────────────────────────────────────────────────────\n" +
		"Gemini 4 Neon xhigh │ Ctx 20.8% 218.5k/1.05M\n"
	if agy.HasDraft(cronFooterScreen) {
		t.Fatal("empty agy input box with background task footer reported as draft")
	}
	cronFooterDraft := strings.Replace(cronFooterScreen, "\n>\n", "\n> unsent text\n", 1)
	if !agy.HasDraft(cronFooterDraft) {
		t.Fatal("draft in agy input box with background task footer not detected")
	}
	cronAfter := strings.Replace(cronFooterScreen, "Antigravity CLI\n\n", "Antigravity CLI\n> /model\n  ⎿  Model set to Gemini 4 Neon (XHigh)\n\n", 1)
	if delta := agy.ScreenDelta(cronFooterScreen, cronAfter); !strings.Contains(delta, "Model set to Gemini 4 Neon (XHigh)") || strings.Contains(delta, "cron (every hour)") {
		t.Fatalf("cron footer delta = %q", delta)
	}

	box := "" +
		"────────────────────────────────────────────────────────────\n" +
		">\n" +
		"────────────────────────────────────────────────────────────\n" +
		"Gemini 4 Neon high │ Ctx 0.0% 0/1.05M\n"
	before := "Antigravity CLI\n> /model\n  ⎿  Model set to Gemini 4 Neon (High)\n" + box
	if delta := agy.ScreenDelta(before, before); delta != "" {
		t.Fatalf("unchanged screen delta = %q, want empty", delta)
	}
	afterAppend := "Antigravity CLI\n> /model\n  ⎿  Model set to Gemini 4 Neon (High)\n> /model\n  ⎿  Model set to Claude Opus 5.5 (High)\n" + box
	if delta := agy.ScreenDelta(before, afterAppend); !strings.Contains(delta, "Model set to Claude Opus 5.5 (High)") || strings.Contains(delta, "Gemini 4 Neon (High)") {
		t.Fatalf("appended delta = %q", delta)
	}
	// Terminal scrolled: top line dropped, new confirmation appended.
	afterScroll := "> /model\n  ⎿  Model set to Gemini 4 Neon (High)\n> /model\n  ⎿  Model set to Claude Opus 5.5 (Low)\n" + box
	if delta := agy.ScreenDelta(before, afterScroll); !strings.Contains(delta, "Model set to Claude Opus 5.5 (Low)") || strings.Contains(delta, "Gemini 4 Neon (High)") {
		t.Fatalf("scrolled delta = %q", delta)
	}
}

func TestAgySwitchOutcomes(t *testing.T) {
	if err := agy.ModelOutcome("> /model\n  ⎿  Model set to Gemini 4 Neon (Medium)\n", "gemini-4-neon-medium"); err != nil {
		t.Fatalf("valid model switch: %v", err)
	}
	if err := agy.ModelOutcome("> /model\n  ⎿  Model already set to Gemini 4 Neon (Medium)\n", "gemini-4-neon-medium"); err != nil {
		t.Fatalf("already-set model switch: %v", err)
	}
	if err := agy.ModelOutcome("> /model\n  ⎿  Invalid model \"bogus\" (available: gemini-4-neon-high)\n", "bogus"); err == nil || errors.As(err, &agy.SwitchUnconfirmed{}) {
		t.Fatalf("invalid model err = %v, want explicit refusal", err)
	}
	if err := agy.ModelOutcome("", "gemini-4-neon-medium"); !errors.As(err, &agy.SwitchUnconfirmed{}) {
		t.Fatalf("empty model delta err = %v, want unconfirmed", err)
	}

	if err := agy.EffortOutcome("> /effort\n  ⎿  Effort set to low\n", "low"); err != nil {
		t.Fatalf("valid effort switch: %v", err)
	}
	if err := agy.EffortOutcome("> /effort\n  ⎿  Effort already set to xhigh\n", "xhigh"); err != nil {
		t.Fatalf("already-set effort switch: %v", err)
	}
	if err := agy.EffortOutcome("> /effort\n  ⎿  claude-opus-5-5 has no \"xhigh\" effort (available: low, medium, high)\n", "xhigh"); err == nil || errors.As(err, &agy.SwitchUnconfirmed{}) {
		t.Fatalf("unsupported effort err = %v, want explicit refusal", err)
	}
	if err := agy.EffortOutcome("> /effort\n  ⎿  Invalid effort \"bogus\"\n", "bogus"); err == nil || errors.As(err, &agy.SwitchUnconfirmed{}) {
		t.Fatalf("invalid effort err = %v, want explicit refusal", err)
	}
	if err := agy.EffortOutcome("", "low"); !errors.As(err, &agy.SwitchUnconfirmed{}) {
		t.Fatalf("empty effort delta err = %v, want unconfirmed", err)
	}
}
