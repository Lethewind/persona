package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotFormatAndRejectedEdits(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "steam-store-v1")
	path := filepath.Join(dir, "records.json")
	file := New[int](root, "records")
	if err := file.View(func(entries map[string]int) {
		if entries != nil {
			t.Fatalf("missing file: %v", entries)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read created a directory: %v", err)
	}
	if err := file.Update(func(entries map[string]int) (bool, error) {
		entries["one"] = 1
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{dir: 0o700, path: 0o600, path + ".lock": 0o600} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("permissions for %s: %v, %v", name, info, err)
		}
	}
	refused := errors.New("refused")
	for _, failure := range []error{nil, refused} {
		err := file.Update(func(entries map[string]int) (bool, error) {
			entries["two"] = 2
			return failure != nil, failure
		})
		if err != failure {
			t.Fatalf("update error: %v, want %v", err, failure)
		}
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != `{"version":1,"entries":{"one":1}}` {
			t.Fatalf("unexpected v1 snapshot %s: %v", raw, err)
		}
	}
}

func TestMemoryFileReset(t *testing.T) {
	var file File[int]
	if err := file.Update(func(entries map[string]int) (bool, error) {
		entries["one"] = 1
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{1, 0} {
		if err := file.View(func(entries map[string]int) {
			if entries["one"] != want {
				t.Fatalf("memory entries: %v, want %d", entries, want)
			}
		}); err != nil {
			t.Fatal(err)
		}
		file.ClearMemory()
	}
}
