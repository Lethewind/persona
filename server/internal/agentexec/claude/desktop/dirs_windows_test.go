//go:build windows

package desktop

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestClaudeDesktopWindowsRedirectedAppData(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(data, "Local"))
	t.Setenv("APPDATA", filepath.Join(data, "Roaming"))
	dirs := DefaultDirs(home)
	for _, base := range []string{"Local", "Roaming"} {
		if !slices.Contains(dirs, filepath.Join(data, base, "Claude-3p")) {
			t.Fatalf("redirected %s not found in %v", base, dirs)
		}
	}
}
