package codexmodel_test

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
)

func TestCodexModelArgsCommand(t *testing.T) {
	for _, c := range []struct{ model, effort, want string }{
		{"gpt-6.2-astra", "high", "/model gpt-6.2-astra --reasoning=high"},
		{"", "ultra", "/model --reasoning=ultra"},
		{"acme/gpt-5-pro", "", "/model acme/gpt-5-pro"},
		{"gpt-5.1", "none", "/model gpt-5.1 --reasoning=none"}, // a model's own level beyond Codex's settings list
	} {
		if got, err := codexmodel.ModelArgsCommand(c.model, c.effort); err != nil || got != c.want {
			t.Errorf("%q %q: %q %v", c.model, c.effort, got, err)
		}
	}
	for _, c := range [][2]string{{"", ""}, {"gpt x", ""}, {"--reasoning=high", ""}, {"gpt-a", "x-high"}, {"gpt-a", "High"}, {"gpt-a", "high --speed=fast"}} {
		if got, err := codexmodel.ModelArgsCommand(c[0], c[1]); err == nil {
			t.Errorf("%q %q made %q", c[0], c[1], got)
		}
	}
}

func TestCodexHomeOf(t *testing.T) {
	home := filepath.Join("/tmp", "h", ".codex")
	if got := codexmodel.HomeOf(filepath.Join(home, "sessions", "2026", "11", "21", "rollout-x.jsonl")); got != home {
		t.Errorf("home %q", got)
	}
	if got := codexmodel.HomeOf(filepath.Join(home, "archived_sessions", "rollout-x.jsonl")); got != "" {
		t.Errorf("an archived rollout's home %q", got)
	}
}
