package profile_test

// Migrated from server/internal/node/agy_profiles_test.go (#33387, W10-1c2).
// Purge must never follow a symlink out of the profile tree; that safety rule
// is owned by agentexec/agy/profile. Assertions are preserved verbatim and only
// root aliases resolve to the exported domain API; fixtures are the migIn
// copies shared with the home-matrix migration in this package.

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
)

func TestAgyProfilePurgeDoesNotFollowSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink semantics")
	}
	for _, relative := range []string{".", "home", "home/.gemini", "home/.gemini/antigravity-cli", "home/.gemini/antigravity-cli/cache/nested"} {
		t.Run(relative, func(t *testing.T) {
			home, outside := t.TempDir(), t.TempDir()
			protected := filepath.Join(outside, "must-survive")
			migInWriteAgyProfileFixture(t, protected, "original")
			migInAddAgyProfileFixture(t, home, "work")
			profileDir := filepath.Dir(profile.HomeDir(home, "work"))
			path := filepath.Join(profileDir, relative)
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
			if err := profile.Remove(home, "work", true); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(profileDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("purged profile exists: %v", err)
			}
			if got, err := os.ReadFile(protected); err != nil || string(got) != "original" {
				t.Fatalf("outside sentinel changed: %q, %v", got, err)
			}
		})
	}
	home, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, ".persona")); err != nil {
		t.Fatal(err)
	}
	if err := profile.Remove(home, "work", true); err == nil {
		t.Fatal("purge accepted a symlink at the registry root")
	}
}
