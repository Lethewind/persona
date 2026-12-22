package classic

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
)

// Use the CLI fallback so the two roster reads and the actual per-server
// snapshots exercise the same command paths as a running node.
func TestSwitchChecksBothRostersAndEveryServer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("named Unix sessions")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "herdr")
	script := `#!/bin/sh
case "$*" in
 "session list --json")
  [ "$CASE" = failure ] && exit 1
  if [ "$CASE" = empty ] || { [ "$CASE" = changed ] && [ -f "$SEEN" ] ; }; then
   echo '{"sessions":[]}'
  else
   echo '{"sessions":[{"default":false,"name":"dev","running":true,"socket_path":"/test/dev.sock"}]}'
  fi ;;
 "api snapshot")
  if [ "$HERDR_SESSION" = dev ]; then
   : > "$SEEN"
   if [ "$CASE" = partial ]; then
    echo '{"result":{"snapshot":{"panes":[]}}}'
    exit 0
   fi
  fi
  echo '{"result":{"snapshot":{"panes":[],"agents":[]}}}' ;;
 *) exit 1 ;;
esac
`
	script = strings.ReplaceAll(script, "/test/dev.sock", filepath.Join(dir, "dev.sock"))
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	own := &herdr.Client{Bin: bin}
	ctx := context.Background()
	t.Setenv("HERDR_SESSION", "")
	for _, tc := range []struct {
		name      string
		cache, ok bool
	}{
		{"empty", false, true}, {"failure", false, false}, {"uncached", false, false},
		{"known", true, true}, {"busy", true, false}, {"partial", true, false}, {"changed", true, false},
		{"different", true, false}, {"removed", true, false}, {"blocked", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CASE", tc.name)
			seen := filepath.Join(dir, tc.name)
			t.Setenv("SEEN", seen)
			s := &Sessions{Own: own, List: own.ListSessions, At: time.Now()}
			if tc.cache {
				socket := filepath.Join(dir, "dev.sock")
				if tc.name == "different" {
					socket = filepath.Join(dir, "other.sock")
				}
				ns := &Session{name: "dev", c: own.ForSession("dev", socket)}
				ns.Busy.Store(tc.name == "busy")
				s.Sessions = map[string]*Session{"dev": ns}
			}
			if tc.name == "removed" {
				t.Setenv("CASE", "empty")
			}
			if tc.name == "blocked" {
				s.SetBlocked([]string{"dev"})
			}
			if _, err := NewHost(own, s).SnapshotStrictAll(ctx); (err == nil) != tc.ok {
				t.Fatalf("switch snapshot returned %v, want success=%t", err, tc.ok)
			}
			if tc.name == "known" || tc.name == "partial" || tc.name == "changed" {
				if _, err := os.Stat(seen); err != nil {
					t.Fatal("named server was never checked")
				}
			}
		})
	}
}
