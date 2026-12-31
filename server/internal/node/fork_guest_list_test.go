package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// The list's CanFork (forkableIn with its guest-directory memo, and the pre-check that skips the directory reads for a
// directory nowhere near a guest's) still refuses a session working in a guest's directory, whether it is spelled as
// it is, reached through a link or, on a case-folding volume, written in other letters; the same session elsewhere is
// offered (#24466 checked every row's directory against the disk, which the list could not afford).
func TestListedGuestDirectorySessionsCannotFork(t *testing.T) {
	n, _ := runtimeNode(t)
	sdkTranscript(t, n, sdkSession, "the build is fixed")
	host := dialRuntime(t, n, paseoHello())
	guest := filepath.Join(n.home, ".persona", "guest", "ext")
	if err := os.MkdirAll(guest, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "into-guest")
	if err := os.Symlink(guest, link); err != nil {
		t.Fatal(err)
	}
	cwds := map[string]string{"plain": "/w/app", "guest": guest, "nested": filepath.Join(guest, "sub"), "link": link}
	if sessionassistant.GuestPathFold() {
		cwds["case"] = strings.ToUpper(guest)
	}
	var rows []map[string]any
	for name, cwd := range cwds {
		rows = append(rows, map[string]any{"session_id": "r-" + name, "transcript": sdkSession, "agent": "claude",
			"title": "Fix the build", "cwd": cwd, "status": "idle", "model": "claude-opus-5-5"})
	}
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": rows})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["r-plain"]; return ok })
	got := listed(t, n)
	for name := range cwds {
		row, ok := got["r-"+name]
		if !ok {
			t.Fatalf("r-%s is not listed", name)
		}
		if want := name == "plain"; row.CanFork != want {
			t.Errorf("r-%s (cwd %q): can_fork %v, want %v", name, row.Cwd, row.CanFork, want)
		}
	}
}
