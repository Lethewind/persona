//go:build (linux || darwin) && (!node_shard || node_codex)

package node

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestCodexWriterLockHeldInRealFlockOnExistingFile(t *testing.T) {
	if !pollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	n := remoteTestNode(t)
	home := canonicalCodexHome(t.TempDir(), n.home)
	lockDir := filepath.Join(home, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const threadID = "55555555-5555-4555-8555-000000000001"
	lockPath := filepath.Join(lockDir, threadID+".lock")
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		t.Fatal(err)
	}
	src := codexSource{home: home, thread: threadID}
	at := time.Now().Add(time.Hour)

	// Cold pass caches lockDir names and sees the existing file unlocked.
	pass, _, reads := countedPollDirNamesPass(t, n, at)
	if n.codexWriterLockHeldIn(src, pass) || reads[lockDir] != 1 {
		t.Fatalf("cold pass reported unlocked file held or wrong read count: reads=%d", reads[lockDir])
	}

	// Acquire a real exclusive flock on the existing file (does NOT change lockDir mtime/ctime).
	lf, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	// Warm pass uses cached lockDir names (0 dir reads) yet STILL flock-probes the existing file and sees it held.
	pass, _, reads = countedPollDirNamesPass(t, n, at.Add(time.Second))
	if !n.codexWriterLockHeldIn(src, pass) || reads[lockDir] != 0 {
		t.Fatalf("warm pass missed real flock on existing lock file (reads=%d)", reads[lockDir])
	}

	// Releasing the flock is immediately seen on the next warm pass.
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	pass, _, reads = countedPollDirNamesPass(t, n, at.Add(2*time.Second))
	if n.codexWriterLockHeldIn(src, pass) || reads[lockDir] != 0 {
		t.Fatalf("warm pass missed flock release on existing lock file (reads=%d)", reads[lockDir])
	}
}
