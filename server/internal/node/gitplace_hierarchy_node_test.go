package node

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestCodexRepositoryMarkerSkipsUnreadableAndNonDirPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod permissions")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses chmod 0000")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	if codexRepositoryMarker(locked) {
		t.Fatal("unreadable directory must not trigger Git repository probe")
	}

	filePath := filepath.Join(root, "plain-file")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if codexRepositoryMarker(filePath) {
		t.Fatal("non-directory path must not trigger Git repository probe")
	}
}

func TestCodexProjectRootBoundsBlockedCwd(t *testing.T) {
	blockedDir := filepath.Join(t.TempDir(), "blocked-mount")
	healthyDir := t.TempDir()

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	oldResolve := codexProjectResolve
	codexProjectRoots.Lock()
	oldWait := codexProjectRoots.probeWait
	codexProjectRoots.probeWait = 30 * time.Millisecond
	codexProjectRoots.Unlock()

	codexProjectResolve = func(clean string) (string, string) {
		if clean == filepath.Clean(blockedDir) {
			enterOnce.Do(func() { close(entered) })
			<-release
			return clean, clean
		}
		return oldResolve(clean)
	}
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		// Drain pending worker for blockedDir cleanly.
		codexProjectRoots.Lock()
		p := codexProjectRoots.pending[filepath.Clean(blockedDir)]
		codexProjectRoots.probeWait = oldWait
		codexProjectRoots.Unlock()
		if p != nil {
			<-p.done
		}
		codexProjectResolve = oldResolve
	})

	start := time.Now()
	if got := codexProjectRoot(blockedDir, map[string]string{}); got != filepath.Clean(blockedDir) {
		t.Fatalf("first blocked lookup = %q, want %q", got, filepath.Clean(blockedDir))
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("first blocked lookup stalled for %v", took)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("blocked resolve never started")
	}

	// Second call skips immediately without waiting again, and healthy dirs still resolve.
	secondStart := time.Now()
	if got := codexProjectRoot(blockedDir, map[string]string{}); got != filepath.Clean(blockedDir) {
		t.Fatalf("second blocked lookup = %q", got)
	}
	if took := time.Since(secondStart); took > 100*time.Millisecond {
		t.Fatalf("already-stalled cwd waited %v", took)
	}
	if got := codexProjectRoot(healthyDir, map[string]string{}); got != realPath(healthyDir) {
		t.Fatalf("healthy dir = %q, want %q", got, realPath(healthyDir))
	}
}

func TestPendingWatchDelayBacksOffForLongLivedDBHistory(t *testing.T) {
	if got := pendingWatchDelay(0); got != 500*time.Millisecond {
		t.Fatalf("attempt 0 = %v, want 500ms", got)
	}
	if got := pendingWatchDelay(119); got != 500*time.Millisecond {
		t.Fatalf("attempt 119 = %v, want 500ms", got)
	}
	if got := pendingWatchDelay(120); got != 2*time.Second {
		t.Fatalf("attempt 120 = %v, want 2s", got)
	}
	if got := pendingWatchDelay(150); got != 5*time.Second {
		t.Fatalf("attempt 150 = %v, want 5s", got)
	}
	if got := pendingWatchDelay(200); got != 15*time.Second {
		t.Fatalf("attempt 200 = %v, want 15s", got)
	}
}
