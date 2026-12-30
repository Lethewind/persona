//go:build !windows

package update

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestUnpackEnforces0755PermissionsUnderUmask(t *testing.T) {
	oldUmask := syscall.Umask(0o077)
	defer syscall.Umask(oldUmask)

	payload := []byte("umask-hardened binary")
	f, gz := fileFor("personad-linux-amd64.gz", payload)

	dir := t.TempDir()
	gzPath := filepath.Join(dir, f.Name)
	if err := os.WriteFile(gzPath, gz, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "personad")
	if err := os.WriteFile(dest+".part", []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dest+".part", 0o644); err != nil {
		t.Fatal(err)
	}

	if err := unpack(gzPath, dest, f.BinarySHA256); err != nil {
		t.Fatalf("unpack: %v", err)
	}

	st, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o755 {
		t.Fatalf("dest mode under umask 0077 = %#o, want 0755", perm)
	}
	if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(dest)+".*.part")); err != nil || len(left) != 0 {
		t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
	}
}
