//go:build linux && (!node_shard || node_agy)

package node

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// On Linux, agyPresenceHeld reads /proc/locks without calling flock: a real LOCK_EX holder is detected, a released lock
// or shared LOCK_SH is not, and an unreadable /proc/locks falls back cleanly to recent transcript writes (#14561).
func TestAgyPresenceHeldLinuxProcLocks(t *testing.T) {
	if _, err := os.ReadFile(agyProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable in this environment: %v", err)
	}

	dir := t.TempDir()
	if agyPresenceHeld(dir, agyTestID) {
		t.Fatal("no lock file: held")
	}

	release := agyPresenceLockFile(t, dir, agyTestID)
	if !agyPresenceHeld(dir, agyTestID) {
		t.Fatal("a real LOCK_EX presence lock read as free via /proc/locks")
	}

	release()
	// Even with a fresh transcript, Linux /proc/locks definitively knows the lock is free.
	writeAgyTranscriptAt(t, dir, agyTestID, agyTranscriptPath, time.Now())
	if agyPresenceHeld(dir, agyTestID) {
		t.Fatal("released presence lock read as held via /proc/locks")
	}

	// A shared LOCK_SH lock is not an agy CLI exclusive presence lock.
	f, err := os.Open(filepath.Join(dir, "presence", agyTestID+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if agyPresenceHeld(dir, agyTestID) {
		t.Fatal("shared LOCK_SH lock read as held")
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)

	// Unreadable /proc/locks falls back to transcript activity without calling flock.
	oldPath := agyProcLocksPath
	agyProcLocksPath = filepath.Join(dir, "nonexistent-proc-locks")
	t.Cleanup(func() { agyProcLocksPath = oldPath })

	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	withAgyPresenceHooks(t, nil, func() time.Time { return now })
	writeAgyTranscriptAt(t, dir, agyTestID, agyTranscriptPath, now.Add(-5*time.Second))
	if !agyPresenceHeld(dir, agyTestID) {
		t.Fatal("unreadable /proc/locks with recent transcript write read as free")
	}
	writeAgyTranscriptAt(t, dir, agyTestID, agyTranscriptPath, now.Add(-2*time.Minute))
	if agyPresenceHeld(dir, agyTestID) {
		t.Fatal("unreadable /proc/locks with stale transcript read as held")
	}
}

func TestAgyCompanionRowRefusedLinuxRealFlock(t *testing.T) {
	if _, err := os.ReadFile(agyProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable in this environment: %v", err)
	}

	n, _, _ := herdrNode(t)
	dir := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", dir)
	acpRow := "agy-" + agyTestID
	release := agyPresenceLockFile(t, dir, agyTestID)

	for _, method := range []string{"session.send", proto.MethodSessionSendUnseen, "session.interrupt", "session.rewind"} {
		_, err := request(t, n, method, map[string]any{"session_id": acpRow, "text": "x", "client_msg_id": "c1"})
		if refusalCode(err) != codeAgyInTerminal {
			t.Errorf("%s while a terminal holds the real flock: %v", method, err)
		}
	}
	if _, _, held := n.agyOpenCall("session.items", acpRow); held {
		t.Error("a read was refused")
	}
	release()
	if _, _, held := n.agyOpenCall("session.send", acpRow); held {
		t.Error("refused after the terminal's agy released the flock")
	}
}

// The session list's sweep reads /proc/locks once for all the lock files it asks about (#21257): a held lock, one a CLI
// left behind and a missing one read as the single probe reads each, and with /proc/locks unreadable the files that
// exist are unknown and a missing one is still missing.
func TestAgyPresenceLockStatesLinux(t *testing.T) {
	if _, err := os.ReadFile(agyProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable in this environment: %v", err)
	}
	dir := t.TempDir()
	const missing = "33333333-4444-4555-8666-777777777777"
	agyPresenceLockFile(t, dir, agyTestID)
	agyPresenceLockFile(t, dir, agyOtherTestID)()
	var paths []string
	for _, id := range []string{agyTestID, agyOtherTestID, missing} {
		paths = append(paths, filepath.Join(dir, "presence", id+".lock"))
	}
	want := []agyLockState{agyLockHeld, agyLockFree, agyLockMissing}
	if got := agyPresenceLockStates(paths); !slices.Equal(got, want) {
		t.Fatalf("swept %v, want %v", got, want)
	}
	for i, p := range paths {
		if got := agyPresenceLockState(p); got != want[i] {
			t.Fatalf("%s alone: %v, want %v", filepath.Base(p), got, want[i])
		}
	}
	if got := agyPresenceLockStates(nil); len(got) != 0 {
		t.Fatalf("nothing asked: %v", got)
	}

	old := agyProcLocksPath
	agyProcLocksPath = filepath.Join(dir, "nonexistent-proc-locks")
	t.Cleanup(func() { agyProcLocksPath = old })
	if got := agyPresenceLockStates(paths); !slices.Equal(got, []agyLockState{agyLockUnknown, agyLockUnknown, agyLockMissing}) {
		t.Fatalf("with /proc/locks unreadable: %v", got)
	}
}

// The sweep stats every lock file before it reads /proc/locks, as the single probe does for its one: a lock file an
// agy CLI creates while the table is read reads as missing, never as free. Here /proc/locks is a pipe, and the second
// lock file appears once the sweep opens it.
func TestAgyPresenceLockStatesStatsBeforeReading(t *testing.T) {
	dir := t.TempDir()
	agyPresenceLockFile(t, dir, agyTestID)() // a CLI had it and left
	late := filepath.Join(dir, "presence", agyOtherTestID+".lock")
	table := filepath.Join(dir, "locks")
	if err := syscall.Mkfifo(table, 0o600); err != nil {
		t.Skipf("no named pipe here: %v", err)
	}
	old := agyProcLocksPath
	agyProcLocksPath = table
	t.Cleanup(func() { agyProcLocksPath = old })
	wrote := make(chan error, 1)
	go func() {
		w, err := os.OpenFile(table, os.O_WRONLY, 0) // waits for the sweep to open the table
		if err != nil {
			wrote <- err
			return
		}
		err = os.WriteFile(late, nil, 0o600) // a CLI starts on the second conversation meanwhile
		_ = w.Close()                        // an empty table: nobody holds a lock
		wrote <- err
	}()
	t.Cleanup(func() { // release the writer if the sweep never opened the table
		if r, err := os.OpenFile(table, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = r.Close()
		}
	})
	got := agyPresenceLockStates([]string{filepath.Join(dir, "presence", agyTestID+".lock"), late})
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the sweep never read the table: %v", got)
	}
	if want := []agyLockState{agyLockFree, agyLockMissing}; !slices.Equal(got, want) {
		t.Fatalf("swept %v, want %v: the second file was stat-ed after the table was read", got, want)
	}
}
