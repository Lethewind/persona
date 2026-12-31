package assistant

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/osproc"
)

// "default" must leave CLAUDE_CONFIG_DIR unset: Claude reads an empty value as a directory and a resume finds nothing.
func TestClaudeProcessEnvDefaultUnsetsConfigDir(t *testing.T) {
	n := Profiles{managed: machineops.NewManagedLaunchers()}
	got := n.ProcessEnv([]string{"HOME=/h", "CLAUDE_CONFIG_DIR=/old"}, n.ConfigDir("claude", "default"))
	if slices.ContainsFunc(got, func(e string) bool { return strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") }) {
		t.Fatalf("default kept CLAUDE_CONFIG_DIR: %q", got)
	}
	if !slices.Contains(got, "HOME=/h") {
		t.Fatalf("default dropped other variables: %q", got)
	}
	got = n.ProcessEnv([]string{"HOME=/h"}, "/p")
	if !slices.Contains(got, "CLAUDE_CONFIG_DIR=/p") {
		t.Fatalf("a chosen directory is not set: %q", got)
	}
	if cmd := n.LauncherCommand("claude", "", osproc.ShellQuote); strings.Contains(cmd, "CLAUDE_CONFIG_DIR=") {
		t.Fatalf("default sets CLAUDE_CONFIG_DIR in the shell command: %q", cmd)
	}
	if cmd := n.LauncherCommand("claude", "/p", osproc.ShellQuote); !strings.HasPrefix(cmd, "CLAUDE_CONFIG_DIR=") {
		t.Fatalf("a chosen directory is not set in the shell command: %q", cmd)
	}
}
