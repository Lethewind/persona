package store

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The library never deletes through a
// link, and a symlinked pack directory is not part of the library.

func newLinksFixture(t *testing.T) (*Store, string, string) {
	t.Helper()
	tmp := t.TempDir()
	outside := filepath.Join(tmp, "outside")
	for n := 1; n <= 4; n++ {
		d := filepath.Join(outside, strconv.Itoa(n))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "pack.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(filepath.Join(tmp, "data"), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.packsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.packsDir, "foo")); err != nil {
		t.Fatal(err)
	}
	return s, tmp, outside
}

func TestLinkedPackDirectoryIsNotInTheLibrary(t *testing.T) {
	s, _, _ := newLinksFixture(t)
	if vs := s.versions("foo"); len(vs) != 0 {
		t.Fatalf("versions(foo) = %v, want empty", vs)
	}
	for _, p := range s.Packs(false) {
		if p["id"] == "foo" {
			t.Fatalf("symlinked pack foo listed: %v", p)
		}
	}
}

func TestRemoverDoesNotFollowTheLink(t *testing.T) {
	s, _, outside := newLinksFixture(t)
	err := s.removeTree(filepath.Join(s.packsDir, "foo", "1"))
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("removeTree error = %v, want a symlink refusal", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 4 {
		t.Fatalf("outside entries = %v, want 1..4 intact", names)
	}
}

func TestRemoverStillRemovesRealDirectories(t *testing.T) {
	s, _, outside := newLinksFixture(t)
	real := filepath.Join(s.packsDir, "bar", "1")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.removeTree(real); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(real); !os.IsNotExist(err) {
		t.Fatalf("real dir still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "1")); err != nil {
		t.Fatalf("outside/1 was touched: %v", err)
	}
}
