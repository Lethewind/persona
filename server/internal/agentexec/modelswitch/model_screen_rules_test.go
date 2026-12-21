package modelswitch_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
)

// Screen parsing rules for the /model switch moved verbatim from the node
// root (W10-1b3). The Chinese substrings match the core's own user-facing
// outcome messages.

func TestModelOutcome(t *testing.T) {
	if err := modelswitch.ModelOutcome("❯ /model opus\n  ⎿  Set model to Opus 4.1 (claude-opus-4-1)\n", "opus"); err != nil {
		t.Errorf("set: %v", err)
	}
	// An earlier switch's line above the command we typed does not count.
	old := "  ⎿  Set model to Sonnet 4\n❯ /model opus\n"
	if err := modelswitch.ModelOutcome(old, "opus"); err == nil || !strings.Contains(err.Error(), "可能没切到") {
		t.Errorf("stale line: %v", err)
	}
	if err := modelswitch.ModelOutcome("❯ /model nope\n  ⎿  Model 'nope' not found\n", "nope"); err == nil || !strings.Contains(err.Error(), "没接受") {
		t.Errorf("not found: %v", err)
	}
	if err := modelswitch.ModelOutcome("", "opus"); err == nil {
		t.Error("empty screen claimed as done")
	}
}

func TestModelPicker(t *testing.T) {
	if !modelswitch.ModelPicker("Select model\n ❯ 1. Default\n") {
		t.Error("picker not recognised")
	}
	if modelswitch.ModelPicker("❯ /model opus\n  ⎿  Set model to Opus\n") {
		t.Error("a finished switch is not a picker")
	}
}
