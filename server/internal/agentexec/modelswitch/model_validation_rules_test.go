package modelswitch_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
)

// hostileModelIDs are what a typed model id must never turn into: more than
// one argument, a flag, a command run by the shell on the way. Mirrors the
// node root's hostileModels fixture; the Node.launcherModelCheck integration
// half stays in internal/node (model_inject_test.go).
var hostileModelIDs = []string{
	"x --dangerously-skip-permissions", "-p", "--model", "$(touch pwned)", "${HOME}", "`touch pwned`", "x; touch pwned",
	"x' ; touch pwned; '", `x" ; touch pwned; "`, "x\ntouch pwned", "x && touch pwned", "x | touch pwned", "x > pwned", "*",
	"~", `x\`, "x\x00y", "opus ",
}

// A model id the user typed (#1644) is refused before it reaches anything when
// it is not an id. This is the pure Check/ModelCommand half of the root's
// TestHostileModelIsRefusedEverywhere; the launcher check through *Node stays
// in the root package.
func TestHostileModelIDsAreRefusedByCheckAndModelCommand(t *testing.T) {
	for _, m := range hostileModelIDs {
		if err := (modelswitch.Execution{Model: m}).Check("claude"); err == nil || err.Error() != "invalid model" {
			t.Errorf("check(%q) = %v, want invalid model", m, err)
		}
		if _, err := modelswitch.ModelCommand(m); err == nil && strings.TrimSpace(m) != "opus" {
			t.Errorf("modelCommand(%q) built a line", m)
		}
	}
	for _, m := range []string{"", "opus", "opus[1m]", "vendor/model-x", "qwen3:32b", "claude-x@20250101",
		"~anthropic/claude-opus-latest", "~anthropic/claude-sonnet-latest[1m]"} {
		if err := (modelswitch.Execution{Model: m}).Check("claude"); err != nil {
			t.Errorf("check(%q) = %v", m, err)
		}
	}
}
