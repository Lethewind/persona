package guest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// Its directory holds only its instructions; a path out of the home is refused.
func TestGuestPrepareWritesOnlyInstructions(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	paths := NewPaths(home, dir, func() ([]string, sessionassistant.ProjectMarkers) {
		return []string{dir}, sessionassistant.ProjectMarkers{}
	}, sessionassistant.DefaultPathResolver(), nil)
	out, err := paths.Prepare(json.RawMessage(`{"dir":".persona/guest","claude_md":"# guest"}`))
	if err != nil {
		t.Fatal(err)
	}
	cwd := out.(map[string]any)["cwd"].(string)
	if cwd != filepath.Join(home, ".persona", "guest") {
		t.Fatalf("cwd = %q", cwd)
	}
	entries, _ := os.ReadDir(cwd)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"AGENTS.md", "CLAUDE.md"}) {
		t.Fatalf("the directory holds %v", names)
	}
	for _, bad := range []string{`{"dir":"../x"}`, `{"dir":"/tmp/x"}`, `{"dir":""}`} {
		if _, err := paths.Prepare(json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

// A new room that names no profile signs in as the assistant's conversations did ("legacy"), never in a new private
// profile, a config directory with no login; a profile it names, a resumed room, another guest and a scoped node keep
// the usual choice.
func TestMeetingRoomStartProfile(t *testing.T) {
	for _, c := range []struct {
		asked, kind string
		resume      bool
		want        string
	}{
		{"", sessionassistant.GuestMeeting, false, "legacy"},
		{"~/.claude-work", sessionassistant.GuestMeeting, false, "~/.claude-work"},
		{"", sessionassistant.GuestMeeting, true, ""},
		{"", "", false, ""},
	} {
		if got := StartProfile(c.asked, c.kind, c.resume, false); got != c.want {
			t.Errorf("startProfile(%q, %q, %v) = %q, want %q", c.asked, c.kind, c.resume, got, c.want)
		}
	}

	if got := StartProfile("", sessionassistant.GuestMeeting, false, true); got != "" {
		t.Errorf("a scoped node's room asks for %q: the scope is its only profile", got)
	}
}

func TestGuestPrepareRejectsOwnerLink(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".persona")
	owner := filepath.Join(root, "assistant")
	if err := os.MkdirAll(owner, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(owner, filepath.Join(root, "guest")); err != nil {
		t.Fatal(err)
	}
	paths := NewPaths(home, root, func() ([]string, sessionassistant.ProjectMarkers) {
		return []string{root}, sessionassistant.ProjectMarkers{}
	}, sessionassistant.DefaultPathResolver(), nil)
	if _, err := paths.Prepare(json.RawMessage(`{"dir":".persona/guest","claude_md":"guest instructions"}`)); err == nil {
		t.Error("guest preparation accepted a link to the owner's assistant directory")
	}
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		if _, err := os.Stat(filepath.Join(owner, name)); !os.IsNotExist(err) {
			t.Errorf("guest preparation reached the owner's %s: %v", name, err)
		}
	}
}
