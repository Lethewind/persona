package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The index is read from macOS's Application Support and Windows' local app data, both builds' directories; another
// system has none.
func TestDesktopDataDirs(t *testing.T) {
	home := filepath.Join("h", "me")
	for goos, base := range map[string]string{
		"darwin":  filepath.Join(home, "Library", "Application Support"),
		"windows": filepath.Join(home, "AppData", "Local"),
	} {
		got := DataDirs(goos, home)
		want := []string{filepath.Join(base, "Claude"), filepath.Join(base, "Claude-3p")}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", goos, got, want)
		}
	}
	if got := DataDirs("linux", home); got != nil {
		t.Errorf("linux: %v", got)
	}
}

func TestClaudeDesktopDataDirectories(t *testing.T) {
	home := t.TempDir()
	mac := ClaudeDataDirs(home, "darwin", "", "")
	if len(mac) != 2 || mac[0] != filepath.Join(home, "Library", "Application Support", "Claude") ||
		mac[1] != filepath.Join(home, "Library", "Application Support", "Claude-3p") {
		t.Fatalf("macOS directories = %v", mac)
	}
	if got := ClaudeDataDirs(home, "linux", "", ""); len(got) != 0 {
		t.Fatalf("unknown desktop layout = %v", got)
	}
	local, roaming := filepath.Join(t.TempDir(), "Local Data"), filepath.Join(t.TempDir(), "Roaming Data")
	store := filepath.Join(home, "AppData", "Local", "Packages", "Claude_example", "LocalCache")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	dirs := ClaudeDataDirs(home, "windows", local, roaming)
	for _, base := range []string{filepath.Join(home, "AppData", "Local"), filepath.Join(home, "AppData", "Roaming"),
		local, roaming, filepath.Join(store, "Local"), filepath.Join(store, "Roaming")} {
		for _, name := range []string{"Claude", "Claude-3p", "Claude-Data"} {
			if !slices.Contains(dirs, filepath.Join(base, name)) {
				t.Errorf("missing %s under %s", name, base)
			}
		}
	}
	seen := map[string]bool{}
	for _, p := range ClaudeDataDirs(home, "windows", filepath.Join(home, "AppData", "Local"), "relative") {
		key := strings.ToLower(p)
		if seen[key] || !filepath.IsAbs(p) {
			t.Fatalf("duplicate or relative directory %q", p)
		}
		seen[key] = true
	}
}

func TestClaudeDesktopDirectoriesDoNotUseAnotherHomesEnvironment(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	t.Setenv("LOCALAPPDATA", filepath.Join(other, "Local"))
	t.Setenv("APPDATA", filepath.Join(other, "Roaming"))
	for _, p := range DefaultDirs(home) {
		if !strings.HasPrefix(p, home+string(filepath.Separator)) {
			t.Fatalf("another home's desktop directory was included: %q", p)
		}
	}
	if runtime.GOOS == "windows" && len(DefaultDirs(home)) == 0 {
		t.Fatal("Windows desktop directories are missing")
	}
}
