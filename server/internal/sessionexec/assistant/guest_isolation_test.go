package assistant

import (
	"path/filepath"
	"testing"
)

// TestClaudeMdExcludeFilesConfigDirOrder pins the traversal order carried over
// from node's guestIsolation: CLAUDE_CONFIG_DIR (passed as extraConfigDirs) is
// visited before the profile configDir, so when both are set and distinct the
// env-config entries precede the profile-config entries in the output.
func TestClaudeMdExcludeFilesConfigDirOrder(t *testing.T) {
	envDir := filepath.Join(t.TempDir(), "env-claude-config")
	profileDir := filepath.Join(t.TempDir(), "profile-claude-config")

	got := ClaudeMdExcludeFiles("", "", profileDir, nil, envDir)
	want := []string{
		filepath.Join(envDir, "CLAUDE.md"),
		filepath.Join(envDir, "AGENTS.md"),
		filepath.Join(envDir, "rules", "**"),
		filepath.Join(profileDir, "CLAUDE.md"),
		filepath.Join(profileDir, "AGENTS.md"),
		filepath.Join(profileDir, "rules", "**"),
	}
	if len(got) != len(want) {
		t.Fatalf("ClaudeMdExcludeFiles() len = %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %q, want %q; full list: %v", i, got[i], want[i], got)
		}
	}
}
