package claude

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/claude/desktop"
)

// The plugin goes into the user's ~/.claude and the directory the node's environment names, never a profile of
// Persona's own under its data directory.
func TestClaudePluginDirs(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "me")
	data := filepath.Join(home, ".persona")
	def := filepath.Join(home, ".claude")
	notTemp := func(string) bool { return false }
	for _, c := range []struct {
		env  string
		want []string
	}{
		{"", []string{def}},
		{filepath.Join(home, "work-claude"), []string{def, filepath.Join(home, "work-claude")}},
		{"~/other", []string{def, filepath.Join(home, "other")}},
		{filepath.Join(data, "profiles", "x"), []string{def}},
		{data, []string{def}},
	} {
		if got := PluginDirs(home, data, c.env, notTemp); !slices.Equal(got, c.want) {
			t.Errorf("env %q: %v, want %v", c.env, got, c.want)
		}
	}
}

// The desktop app's own CLIs, newest version first, in both layouts.
func TestClaudeDesktopCLIs(t *testing.T) {
	home := t.TempDir()
	dirs := desktop.DataDirs("windows", home)
	for _, p := range []string{
		filepath.Join(dirs[1], "claude-code", "2.1.299", "f0584be0fbaf", "claude.exe"),
		filepath.Join(dirs[1], "claude-code", "2.1.308", "c17a819afb40", "claude.exe"),
		filepath.Join(dirs[0], "claude-code", "2.1.300", "claude.exe"),
		filepath.Join(dirs[1], "claude-code", "2.1.310", "notes.txt"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := DesktopCLIsIn("windows", desktop.DataDirs("windows", home))
	var versions []string
	for _, p := range got {
		versions = append(versions, DesktopCLIVersion(p))
	}
	if want := []string{"2.1.308", "2.1.300", "2.1.299"}; !slices.Equal(versions, want) {
		t.Fatalf("versions %v (%v), want %v", versions, got, want)
	}
	if got := DesktopCLIsIn("linux", desktop.DataDirs("linux", home)); len(got) != 0 {
		t.Fatalf("linux: %v", got)
	}
}

// A config directory is in use when a Claude Code process runs with it: by CLAUDE_CONFIG_DIR, or ~/.claude for one
// that sets none.
func TestClaudeConfigDirInUse(t *testing.T) {
	home := t.TempDir()
	def, profile, idle := filepath.Join(home, ".claude"), filepath.Join(home, "profiles", "work"), filepath.Join(home, "profiles", "idle")
	for _, d := range []string{def, profile, idle} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	procs := map[int]string{}
	answered := map[int]bool{}
	inUse := ConfigDirInUse(home, func() map[int]string { return procs }, func(pid int) bool { return answered[pid] })
	if inUse(def) || inUse(profile) {
		t.Fatal("in use with no Claude Code running")
	}
	procs[10] = ""                       // the default directory
	procs[11] = "~/profiles/work"        // a profile named from home
	procs[12] = filepath.Join(home, "x") // a directory not managed here
	if !inUse(def) || !inUse(profile) || inUse(idle) {
		t.Fatalf("in use: default %v, profile %v, idle %v", inUse(def), inUse(profile), inUse(idle))
	}

	// #24553: a session whose question the node answers holds nothing back; one it cannot answer still does.
	answered[11] = true
	if inUse(profile) {
		t.Fatal("the profile's only session is answered by the node, yet the install waits")
	}
	procs[13] = profile // another session there, in a terminal the node does not drive
	if !inUse(profile) {
		t.Fatal("a session the node cannot answer no longer holds the install back")
	}
	answered[13] = true
	if inUse(profile) || !inUse(def) {
		t.Fatalf("all answered: profile %v; default (not answered) %v", inUse(profile), inUse(def))
	}
	if !ConfigDirInUse(home, func() map[int]string { return procs }, nil)(profile) {
		t.Fatal("without the node every session holds the install back")
	}
}
