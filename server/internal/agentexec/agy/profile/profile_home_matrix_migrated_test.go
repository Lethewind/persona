package profile_test

// Migrated from server/internal/node/agy_profiles_test.go (#33387, W10-1c2).
// The profile virtual-home/data layout, symlink sharing and environment matrix
// are owned by agentexec/agy/profile; assertions are preserved verbatim and
// only root aliases resolve to the exported domain API. The local file
// fixtures are copied here under the migIn prefix because the node root suite
// still shares them with its Node-wired profile tests.

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
)

func migInWriteAgyProfileFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func migInAddAgyProfileFixture(t *testing.T, home, id string) {
	t.Helper()
	if err := profile.AddAgyProfile(home, id, "Profile "+id, 10); err != nil {
		t.Fatal(err)
	}
}

func migInAssertAgyProfileSymlink(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.Readlink(path); err != nil || got != want {
		t.Errorf("link %s = %q, %v, want %q", path, got, err, want)
	}
}

func TestAgyProfileHomeMatrix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink and mode semantics")
	}
	home := t.TempDir()
	sharedData := []string{"mcp", "persona-supervision", "builtin", "bin", "plugin_data", "plugin_cli_shims", "settings.json", "brain"}
	sharedHome := []string{".ssh", ".gitconfig", ".config", ".local", ".agents", ".claude"}
	private := []string{"antigravity-oauth-token", "cache", "jetski_state.pbtxt", "installation_id",
		"conversations", "conversation_summaries.db", "conversation_summaries.db-wal", "conversation_summaries.db-shm",
		"annotations", "daemon", "presence", "log", "crashes", "updater"}
	for _, name := range append(append([]string{}, sharedData...), private...) {
		migInWriteAgyProfileFixture(t, filepath.Join(profile.DataDir(home), name), "host")
	}
	for _, name := range sharedHome {
		migInWriteAgyProfileFixture(t, filepath.Join(home, name), "host")
	}
	migInWriteAgyProfileFixture(t, filepath.Join(home, "Library", "Keychains", "login.keychain-db"), "host")

	for _, id := range []string{"alpha", "beta"} {
		migInAddAgyProfileFixture(t, home, id)
		virtual := profile.HomeDir(home, id)
		env, err := profile.EnabledEnv(home, id)
		if err != nil || env["HOME"] != virtual || env["ANTIGRAVITY_CLI_CONFIG_DIR"] != profile.DataDir(virtual) ||
			env["PERSONA_AGY_PROFILE"] != id || env[agy.FileSignInEnv] != "1" {
			t.Fatalf("profile %s env = %v, %v", id, env, err)
		}
		if st, err := os.Lstat(virtual); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Fatalf("profile home mode = %v, err = %v", st, err)
		}
		for _, name := range []string{"Library", filepath.Join("Library", "Keychains")} {
			if _, err := os.Lstat(filepath.Join(virtual, name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected virtual home entry %s: %v", name, err)
			}
		}
		for _, name := range sharedHome {
			migInAssertAgyProfileSymlink(t, filepath.Join(virtual, name), filepath.Join(home, name))
		}
		for _, name := range sharedData {
			migInAssertAgyProfileSymlink(t, filepath.Join(profile.DataDir(virtual), name), filepath.Join(profile.DataDir(home), name))
		}
		for _, name := range private {
			path := filepath.Join(profile.DataDir(virtual), name)
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("profile %s inherited private entry %s: %v", id, name, err)
			}
			migInWriteAgyProfileFixture(t, path, id)
		}
	}
	for _, id := range []string{"alpha", "beta"} {
		for _, name := range private {
			if content, err := os.ReadFile(filepath.Join(profile.DataDir(profile.HomeDir(home, id)), name)); err != nil || string(content) != id {
				t.Fatalf("profile %s private entry %s contents = %q, %v", id, name, content, err)
			}
		}
	}
	if st, err := os.Lstat(filepath.Join(home, ".persona", profile.Dir, profile.Registry)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("registry mode = %v, err = %v", st, err)
	}
}
