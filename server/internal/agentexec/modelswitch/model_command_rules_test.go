package modelswitch_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestModelCommand is the pure /model line builder moved verbatim from the
// node root (W10-1b3).
func TestModelCommand(t *testing.T) {
	for in, want := range map[string]string{
		"opus":                 "/model opus",
		" sonnet ":             "/model sonnet",
		"default":              "/model default",
		"opus[1m]":             "/model opus[1m]",
		"claude-opus-4-1":      "/model claude-opus-4-1",
		"gateway/model-x:free": "/model gateway/model-x:free",
		"gpt-5.1-codex":        "/model gpt-5.1-codex",
		"claude-x@20250101":    "/model claude-x@20250101", // a typed id (#1644): the same rule as a start's
		"qwen3:32b":            "/model qwen3:32b",
		"~vendor/model-latest": "/model ~vendor/model-latest", // a gateway's latest alias
	} {
		got, err := modelswitch.ModelCommand(in)
		if err != nil || got != want {
			t.Errorf("modelCommand(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	// Nothing that is more than one word, a flag, another command, or a bare /model (which opens the picker).
	for _, bad := range []string{"", "  ", "-p", "--model", "/clear", "opus; rm -rf ~", "opus\n/clear", "a b", "opus\x1b[A", strings.Repeat("a", proto.MaxModelIDLen+1), "$(id)", "`id`", "~", "~/x"} {
		if got, err := modelswitch.ModelCommand(bad); err == nil {
			t.Errorf("modelCommand(%q) = %q, want an error", bad, got)
		}
	}
}
