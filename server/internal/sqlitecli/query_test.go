package sqlitecli

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A database the App has open (its -shm is there), or one not in WAL mode, is opened by its path.
func TestTargetIsThePathUnlessClosedInWALMode(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is unavailable")
	}
	dir := t.TempDir()
	db := filepath.Join(dir, "a b.sqlite")
	if out, err := exec.Command(sqlite, db, "CREATE TABLE x(a);").CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
	if got := Target(db); got != db {
		t.Fatalf("rollback journal: %q", got)
	}
	if out, err := exec.Command(sqlite, db, "PRAGMA journal_mode=WAL; PRAGMA wal_checkpoint(TRUNCATE);").CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
	os.Remove(db + "-wal")
	os.Remove(db + "-shm")
	target := Target(db)
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "file" || u.Host != "" || u.Query().Get("immutable") != "1" ||
		strings.TrimPrefix(u.Path, "/") != strings.TrimPrefix(filepath.ToSlash(db), "/") {
		t.Fatalf("closed: %q is not the immutable URI for %q: %v", target, db, err)
	}
	if out, err := exec.Command(sqlite, "-readonly", target, "SELECT count(*) FROM x;").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "0" {
		t.Fatalf("closed database is not readable: %v: %s", err, out)
	}
	os.WriteFile(db+"-shm", nil, 0o600)
	if got := Target(db); got != db {
		t.Fatalf("open: %q", got)
	}
	if got := Target(filepath.Join(dir, "missing.sqlite")); got != filepath.Join(dir, "missing.sqlite") {
		t.Fatalf("missing: %q", got)
	}
}

func TestTargetKeepsPlainPathWhenUncheckpointedWALExists(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is unavailable")
	}
	dir := t.TempDir()
	db2 := filepath.Join(dir, "uncheckpointed.sqlite")
	if out, err := exec.Command(sqlite, db2, "PRAGMA journal_mode=WAL; CREATE TABLE x(a); INSERT INTO x VALUES (1); PRAGMA wal_checkpoint(TRUNCATE);").CombinedOutput(); err != nil {
		t.Fatalf("init db: %v: %s", err, out)
	}
	writer := exec.Command(sqlite, db2)
	stdin, err := writer.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := writer.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Write([]byte("PRAGMA wal_autocheckpoint=0;\nINSERT INTO x VALUES (2);\n.sync-marker\n")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	n, err := stderr.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "sync-marker") {
		_ = writer.Process.Kill()
		_ = writer.Wait()
		t.Fatalf("writer did not commit: n=%d err=%v out=%q", n, err, string(buf[:n]))
	}
	// Copy db2 and db2-wal (without db2-shm) to simulate a crash or locking_mode=EXCLUSIVE leaving an uncheckpointed WAL.
	snapDB := filepath.Join(dir, "snap.sqlite")
	rawMain, err := os.ReadFile(db2)
	if err != nil {
		_ = writer.Process.Kill()
		_ = writer.Wait()
		t.Fatal(err)
	}
	rawWAL, err := os.ReadFile(db2 + "-wal")
	if err != nil || len(rawWAL) == 0 {
		_ = writer.Process.Kill()
		_ = writer.Wait()
		t.Fatalf("expected non-empty wal, len=%d err=%v", len(rawWAL), err)
	}
	_ = stdin.Close()
	_ = writer.Wait()

	if err := os.WriteFile(snapDB, rawMain, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapDB+"-wal", rawWAL, 0o600); err != nil {
		t.Fatal(err)
	}

	got := Target(snapDB)
	if got != snapDB {
		t.Fatalf("Target with non-empty -wal and no -shm = %q, want plain path %q", got, snapDB)
	}
	out, err := exec.Command(sqlite, "-readonly", got, "SELECT count(*) FROM x;").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "2" {
		t.Fatalf("reading uncheckpointed WAL via Target(%q): count=%q err=%v (want 2)", got, strings.TrimSpace(string(out)), err)
	}

	// Empty 0-byte -wal with no -shm has no uncheckpointed frames, so immutable=1 remains safe.
	emptyDB := filepath.Join(dir, "emptywal.sqlite")
	if err := os.WriteFile(emptyDB, rawMain, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(emptyDB+"-wal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if target := Target(emptyDB); !strings.Contains(target, "immutable=1") {
		t.Fatalf("Target with 0-byte -wal = %q, want immutable=1 URI", target)
	}
}

func TestTargetResolvesRelativeWALPath(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is unavailable")
	}
	dir := t.TempDir()
	db := filepath.Join(dir, "rel.sqlite")
	if out, err := exec.Command(sqlite, db, "PRAGMA journal_mode=WAL; CREATE TABLE x(a); INSERT INTO x VALUES (1); PRAGMA wal_checkpoint(TRUNCATE);").CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
	_ = os.Remove(db + "-wal")
	_ = os.Remove(db + "-shm")

	t.Chdir(dir)
	target := Target("rel.sqlite")
	out, err := exec.Command(sqlite, "-readonly", target, "SELECT count(*) FROM x;").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("relative Target(%q) -> %q not readable: err=%v out=%q", "rel.sqlite", target, err, strings.TrimSpace(string(out)))
	}
}
