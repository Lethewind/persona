//go:build !windows

package update

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReplaceFileResetsPermissionsUnderUmask(t *testing.T) {
	oldUmask := syscall.Umask(0o077)
	defer syscall.Umask(oldUmask)

	dir := t.TempDir()
	bin := filepath.Join(dir, "personad")
	if err := os.WriteFile(bin+".new", []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bin+".new", 0o644); err != nil {
		t.Fatal(err)
	}

	if err := replaceFile(bin, 0o755, func(out *os.File) error {
		_, err := out.Write([]byte("binary"))
		return err
	}); err != nil {
		t.Fatalf("replaceFile: %v", err)
	}
	st, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o755 {
		t.Fatalf("bin mode under umask 0077 = %#o, want 0755", perm)
	}
	if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(bin)+".*.new")); err != nil || len(left) != 0 {
		t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
	}

	syscall.Umask(0o000)
	marker := PendingPath(dir)
	if err := Save(marker, Pending{ToVersion: "v4"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	st, err = os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("marker mode under umask 0000 = %#o, want 0600", perm)
	}
	if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(marker)+".*.new")); err != nil || len(left) != 0 {
		t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
	}
}
