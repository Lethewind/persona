//go:build !node_shard || node_agy

package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// #18988: on macOS the probe reads a terminal agy's flock through F_GETLK instead of answering unknown, so an idle
// terminal still keeps the companion off its conversation.
func TestAgyPresenceLockStateDarwin(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "presence", agyTestID+".lock")
	if got := agyPresenceLockState(path); got != agyLockMissing {
		t.Fatalf("no file: got %d, want missing", got)
	}
	release := agyPresenceLockFile(t, dir, agyTestID)
	if got := agyPresenceLockState(path); got != agyLockHeld {
		t.Fatalf("flock held: got %d, want held", got)
	}
	if !agyPresenceHeld(dir, agyTestID) {
		t.Fatal("agyPresenceHeld: an idle terminal's lock must count as held")
	}
	release()
	if got := agyPresenceLockState(path); got != agyLockFree {
		t.Fatalf("flock released: got %d, want free", got)
	}
	if err := os.Mkdir(filepath.Join(dir, "presence", "d.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := agyPresenceLockState(filepath.Join(dir, "presence", "d.lock")); got != agyLockMissing {
		t.Fatalf("directory: got %d, want missing", got)
	}
}

func TestAgyPresenceForPaneSharesProbeDeadlineDarwin(t *testing.T) {
	oldRun := agyRunLsof
	t.Cleanup(func() { agyRunLsof = oldRun })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	wantDeadline, _ := ctx.Deadline()
	probes := 0
	agyRunLsof = func(probeCtx context.Context, args ...string) ([]byte, int, error) {
		probes++
		if deadline, ok := probeCtx.Deadline(); !ok || !deadline.Equal(wantDeadline) || probeCtx.Err() != nil {
			t.Fatalf("lsof deadline = %v, want the active pane deadline %v", deadline, wantDeadline)
		}
		if slices.Equal(args, []string{"-n", "-P", "-p", "1233", "-Fn"}) {
			return nil, 1, nil
		}
		if !slices.Equal(args, []string{"-n", "-P", "-p", "1234", "-Fn"}) {
			t.Fatalf("unexpected lsof arguments: %q", args)
		}
		return []byte("p1234\nf3\nn/dev/null\nf4\nn/tmp/agy data/presence/" + agyTestID + ".lock\n"), 0, nil
	}
	h := &procHost{pids: []int{1233, 1234}}
	if got := agyPresenceForPane(ctx, h, agyTestPane); got == nil || got.Value != agyTestID || probes != 2 {
		t.Errorf("got session %+v after %d probes, want %s after two", got, probes, agyTestID)
	}
}

func TestAgyPresenceScanSupportedDarwin(t *testing.T) {
	if !agyPresenceScanSupported() {
		t.Fatal("presence scans should be supported on macOS")
	}
}
