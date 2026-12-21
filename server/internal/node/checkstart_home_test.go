package node

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

// A bare "~" is the machine's home, like "~/x" is x under it; the hub may not know the home yet and leave it to us.
func TestCheckStartExpandsHome(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	abs := t.TempDir()
	n := &Node{home: home}
	for in, want := range map[string]string{
		"~":     home,
		"~/":    home,
		"~/src": filepath.Join(home, "src"),
		abs:     abs,
		"":      home,
	} {
		got, launcher, err := n.checkStart(in, "", "", "", "", "")
		if err != nil {
			t.Fatalf("checkStart(%q): %v", in, err)
		}
		if got != want || launcher != "claude" {
			t.Errorf("checkStart(%q) = %q %q, want %q claude", in, got, launcher, want)
		}
	}
	if _, _, err := n.checkStart("~/missing", "", "", "", "", ""); err == nil {
		t.Error("checkStart accepted a directory that does not exist")
	}
}

// A rejected directory has no pane, persistent owner record or inventory row, including for the Web asynchronous route.
func TestMissingDirectoryStartLeavesNoSession(t *testing.T) {
	for name, async := range map[string]bool{"sync": false, "async": true} {
		t.Run(name, func(t *testing.T) {
			n, host, home := herdrNode(t)
			missing := filepath.Join(home, "missing-project")
			out, err := request(t, n, "session.start", map[string]any{
				"session_id": startID, "cwd": missing, "async": async,
			})
			if err == nil || !strings.Contains(err.Error(), "does not exist") || out["session"] != nil {
				t.Fatalf("start: %v, %v", out, err)
			}
			var re *rpc.Error
			var data map[string]any
			if !errors.As(err, &re) || re.Code != "directory_missing" || json.Unmarshal(re.Data, &data) != nil || data["delivered"] != "none" || data["directory"] != missing {
				t.Fatalf("missing typed directory refusal: %v", err)
			}
			if _, recorded := n.state.get(startID); recorded || n.starts.get(startID) != nil {
				t.Fatal("refused session recorded as started")
			}
			if len(host.trace("tab.create", "workspace.create")) != 0 {
				t.Fatal("refused start created a terminal")
			}
			if rows := listSessions(t, n); len(rows) != 0 {
				t.Fatalf("inventory after refused start: %+v", rows)
			}
		})
	}
}

func TestAgyCompanionDirectoryRefusal(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	hello["launchers"] = []map[string]any{{"name": agyAgent, "agent": agyAgent}}
	companion := dialRuntime(t, n, hello)
	for _, kind := range []string{"missing", "file", "loop"} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(n.home, kind)
			want := "directory_missing"
			if kind == "file" {
				if err := os.WriteFile(dir, []byte("data"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "loop" {
				if err := os.Symlink(dir, dir); err != nil {
					t.Skip(err)
				}
				want = "directory_unavailable"
			}
			var err error
			if kind == "loop" {
				// The outer start guard may already refuse a loop. Exercise the
				// companion's own check, including a link changed after the guard.
				_, _, err = n.runtimeStartOn(t.Context(), n.runtimeOf(agyAgent), runtimeStartParams{Launcher: agyAgent, Cwd: dir})
			} else {
				_, err = nodeCall(t, n, "session.start", map[string]any{"launcher": agyAgent, "cwd": dir, "host": "agy", "prompt": "Check"})
			}
			var re *rpc.Error
			var data map[string]any
			if !errors.As(err, &re) || re.Code != want || json.Unmarshal(re.Data, &data) != nil || data["directory"] != dir || data["delivered"] != "none" || len(companion.got("session.start")) != 0 {
				t.Fatalf("expected %s before companion dispatch, got %v", want, err)
			}
		})
	}
}
