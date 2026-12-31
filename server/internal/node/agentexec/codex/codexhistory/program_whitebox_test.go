package codexhistory

import (
	"errors"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/sqlitecli"
)

// Repeated SQLiteProgram calls reuse one LookPath result, including the ErrNotFound verdict, until the TTL passes;
// once sqlite3 "is installed" and the negative TTL elapses, lookup recovers the new path.
func TestCodexSQLiteProgramNegativeCacheAndRecovery(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	oldDirs := sqliteFallbackDirs
	sqliteFallbackDirs = func() []string { return nil }
	t.Cleanup(func() { sqliteFallbackDirs = oldDirs })
	sqlitePrograms.Reset()
	t.Cleanup(sqlitePrograms.Reset)

	now := time.Unix(1_700_000_000, 0)
	oldNow := sqliteNow
	sqliteNow = func() time.Time { return now }
	t.Cleanup(func() { sqliteNow = oldNow })

	var lookups int
	var installed atomic.Bool
	oldLook := sqliteLookPath
	sqliteLookPath = func(file string) (string, error) {
		lookups++
		if installed.Load() && file == "sqlite3" {
			return "/usr/local/bin/sqlite3", nil
		}
		return "", &exec.Error{Name: "sqlite3", Err: exec.ErrNotFound}
	}
	t.Cleanup(func() { sqliteLookPath = oldLook })

	for range 10 {
		if _, err := SQLiteProgram(); !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("err = %v, want exec.ErrNotFound while sqlite3 is absent", err)
		}
	}
	if lookups != 1 {
		t.Fatalf("LookPath ran %d times for 10 calls inside the TTL, want 1", lookups)
	}

	now = now.Add(sqlitecli.ProgramTTL / 2) // still inside the TTL
	if _, err := SQLiteProgram(); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("err = %v, want the cached not-found verdict", err)
	}
	if lookups != 1 {
		t.Fatalf("LookPath ran %d times before the TTL elapsed, want still 1", lookups)
	}

	installed.Store(true) // sqlite3 is installed partway; the bounded negative TTL is what re-checks PATH.
	now = now.Add(sqlitecli.ProgramTTL)
	path, err := SQLiteProgram()
	if err != nil || path != "/usr/local/bin/sqlite3" {
		t.Fatalf("after the TTL: path = %q, err = %v; want the newly installed program", path, err)
	}
	if lookups != 2 {
		t.Fatalf("LookPath ran %d times after TTL recovery, want a second lookup", lookups)
	}

	for range 5 {
		if p, err := SQLiteProgram(); err != nil || p != "/usr/local/bin/sqlite3" {
			t.Fatalf("positive cache: path = %q err = %v", p, err)
		}
	}
	if lookups != 2 {
		t.Fatalf("the found path was looked up again: %d lookups, want 2", lookups)
	}
}
