package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveAndLoad(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	var missing struct{ A int }
	missing.A = 7
	if err := s.Load(Card("to_owner"), &missing); err != nil || missing.A != 7 {
		t.Fatalf("a missing file is no error and leaves v: %v %+v", err, missing)
	}
	if err := s.Save(Card("to_owner"), map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	var got map[string]int
	if err := s.Load(Card("to_owner"), &got); err != nil || got["a"] != 1 {
		t.Fatalf("got %v %v", got, err)
	}
	info, err := os.Stat(filepath.Join(s.Dir(), "cards", "to_owner.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", info, err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Dir(), "cards"))
	if len(entries) != 1 {
		t.Fatalf("no temporary file left behind: %v", entries)
	}
	if err := s.Remove(Card("to_owner")); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(Card("to_owner")); err != nil {
		t.Fatal("removing twice is no error")
	}
}

func TestRefusesPathsOutside(t *testing.T) {
	s, _ := Open(t.TempDir())
	for _, bad := range []string{"../x.json", "/etc/passwd", "a/../../b"} {
		if err := s.Save(bad, 1); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if _, err := Open(" "); err == nil {
		t.Error("no data directory")
	}
}
