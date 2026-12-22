package managedworkspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func runGitReclaimTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func TestReclaimProblemAllowsSeededCacheDirsAndBlocksEnv(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("/target/\n/native/app-core/target/\n/web/node_modules/\n/.env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitReclaimTest(t, repo, "init", "-b", "main")
	runGitReclaimTest(t, repo, "config", "user.email", "test@example.com")
	runGitReclaimTest(t, repo, "config", "user.name", "Test")
	runGitReclaimTest(t, repo, "add", ".")
	runGitReclaimTest(t, repo, "commit", "-m", "init")

	wt := filepath.Join(base, "wt1")
	runGitReclaimTest(t, repo, "worktree", "add", "-b", "task/1", wt)
	common := filepath.Join(repo, ".git")

	// Marked root target/, nested native/app-core/target/, and web/node_modules/ caches must not block reclaim.
	for _, dir := range []string{
		filepath.Join(wt, "target", "debug"),
		filepath.Join(wt, "native", "app-core", "target", "debug"),
		filepath.Join(wt, "web", "node_modules", "vitest"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "artifact"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(wt, "target", seededCacheMarkerFile), []byte("ext4-3p-ro\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wt, "native", "app-core", "target", seededCacheMarkerFile), []byte("ext4-3p-ro\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wt, "web", "node_modules", seededCacheMarkerFile), []byte("ext4-3p-ro\n"), 0o644)
	if got := ReclaimProblem(t.Context(), wt, common); got != "" {
		t.Fatalf("expected seeded cache dirs to allow reclaim, got %q", got)
	}

	for _, name := range []string{".env.local", "private.KEY", "private.pem"} {
		file := filepath.Join(wt, "web", "node_modules", name)
		if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := ReclaimProblem(t.Context(), wt, common); got != "worktree_ignored_files" {
			t.Fatalf("seeded cache hid %s: %q", name, got)
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}

	// Unmarked nested target/ must still block reclaim.
	_ = os.Remove(filepath.Join(wt, "native", "app-core", "target", seededCacheMarkerFile))
	if got := ReclaimProblem(t.Context(), wt, common); got != "worktree_ignored_files" {
		t.Fatalf("expected unmarked nested target/ to block reclaim, got %q", got)
	}
	_ = os.WriteFile(filepath.Join(wt, "native", "app-core", "target", seededCacheMarkerFile), []byte("ext4-3p-ro\n"), 0o644)

	// Unmarked ignored target (or .env) must still block with worktree_ignored_files.
	if err := os.Remove(filepath.Join(wt, "target", seededCacheMarkerFile)); err != nil {
		t.Fatal(err)
	}
	if got := ReclaimProblem(t.Context(), wt, common); got != "worktree_ignored_files" {
		t.Fatalf("expected unmarked target/ to block reclaim, got %q", got)
	}
	_ = os.WriteFile(filepath.Join(wt, "target", seededCacheMarkerFile), []byte("ext4-3p-ro\n"), 0o644)

	envPath := filepath.Join(wt, ".env")
	if err := os.WriteFile(envPath, []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ReclaimProblem(t.Context(), wt, common); got != "worktree_ignored_files" {
		t.Fatalf("expected .env alongside seeded cache to block reclaim with worktree_ignored_files, got %q", got)
	}
	_ = os.Remove(envPath)

	// Symlink masquerading as target/.persona-worktree-cache must be rejected.
	_ = os.Remove(filepath.Join(wt, "target", seededCacheMarkerFile))
	_ = os.Symlink("/etc/passwd", filepath.Join(wt, "target", seededCacheMarkerFile))
	if got := ReclaimProblem(t.Context(), wt, common); got != "worktree_ignored_files" {
		t.Fatalf("expected symlink marker to block reclaim, got %q", got)
	}
}
