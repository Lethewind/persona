package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestDesktopIndexFilesMatchGlobs(t *testing.T) {
	root := t.TempDir()
	// The caller's data directory order differs from lexical order.
	dirs := []string{filepath.Join(root, "z-profile"), filepath.Join(root, "a-profile")}
	first := filepath.Join(dirs[0], "claude-code-sessions")
	second := filepath.Join(dirs[1], "claude-code-sessions")
	account := filepath.Join(first, "account")
	leaf := filepath.Join(account, "z-org")
	writeNames := func(dir string, names ...string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeNames(leaf, "local_z.json", "deleted_z", "local_.json", "deleted_", "local_x.json.tmp", "Local_x.json",
		".hidden", ".local_x.json", "local_deleted_x.json", "deleted_local_x.json", "other")
	writeNames(first, "local_depth1.json", "deleted_depth1")
	writeNames(account, "local_depth2.json", "deleted_depth2")
	writeNames(filepath.Join(account, ".org"), "local_hidden_leaf.json", "deleted_hidden_leaf")
	writeNames(filepath.Join(first, ".account", "org"), "local_hidden_parent.json", "deleted_hidden_parent")
	writeNames(filepath.Join(leaf, "local_directory.json"), "local_too_deep.json", "deleted_too_deep")
	writeNames(filepath.Join(second, "account", "org"), "local_second.json", "deleted_second")

	compare := func(t *testing.T, dirs []string) {
		t.Helper()
		var wantEntries, wantMarkers []string
		for _, dir := range dirs {
			found, _ := filepath.Glob(filepath.Join(dir, "claude-code-sessions", "*", "*", "local_*.json"))
			wantEntries = append(wantEntries, found...)
			found, _ = filepath.Glob(filepath.Join(dir, "claude-code-sessions", "*", "*", "deleted_*"))
			wantMarkers = append(wantMarkers, found...)
		}
		entries, markers := IndexFiles(dirs)
		if !slices.Equal(entries, wantEntries) {
			t.Errorf("entries = %q, want %q", entries, wantEntries)
		}
		if !slices.Equal(markers, wantMarkers) {
			t.Errorf("markers = %q, want %q", markers, wantMarkers)
		}
	}
	compare(t, dirs)
	t.Run("globbed-data-dir", func(t *testing.T) {
		compare(t, []string{dirs[0], filepath.Join(root, "a-[p]rofile")})
	})
	t.Run("unreadable-leaf", func(t *testing.T) {
		locked := filepath.Join(account, "a-locked")
		if err := os.Mkdir(locked, 0o700); err != nil {
			t.Fatal(err)
		}
		// Only non-root Unix runs exercise the Open failure. Root and Windows
		// still compare both globs with an empty leaf.
		if runtime.GOOS != "windows" {
			if err := os.Chmod(locked, 0o000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(locked, 0o700); err != nil {
					t.Error(err)
				}
			})
		}
		compare(t, dirs)
	})

	target := filepath.Join(root, "outside")
	writeNames(target, "local_linked.json", "deleted_linked")
	t.Run("symlink-leaves", func(t *testing.T) {
		if err := os.Symlink(target, filepath.Join(account, "dir-link")); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("directory symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(target, "local_linked.json"), filepath.Join(account, "file-link")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(target, "missing"), filepath.Join(account, "a-dangling")); err != nil {
			t.Fatal(err)
		}
		compare(t, dirs)
	})
}
