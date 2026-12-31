//go:build unix

package sessionops_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/nwverse/persona/server/internal/proto"
)

// An Antigravity that has the conversation open in a terminal holds its presence lock: the plugin's word that it rests
// is not enough then.
func TestSegmentTurnOpenElsewhere(t *testing.T) {
	for _, status := range []string{proto.StatusUnknown, proto.StatusDone} {
		t.Run(status, func(t *testing.T) {
			n := agySegment(t, proto.Session{Status: status, Assistant: true})
			path := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "presence", compactsNative+".lock")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			lock, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			if got := n.turnOf(n.id); got.Status != proto.StatusUnknown || got.Reason != "segment_turn_unverified" {
				t.Fatalf("got %+v, want unknown and unverified while another process has it open", got)
			}
		})
	}
}
