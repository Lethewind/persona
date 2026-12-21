package codexhierarchy_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/localpath"
)

// Project-root resolution suite moved from the node root codex_hierarchy_test.go
// and codex_project_root_test.go (#33387, W10-1a2). The cached node wrapper and
// its TTL stay in the root; these cases exercise the node-free ResolveRoot
// rule directly with the real git runner and the same symlink resolver the node
// injects. Assertions are unchanged.

func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestCodexProjectRootRealWorktrees(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "one", "project")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) {
		t.Helper()
		if out, err := git(context.Background(), dir, args...); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	run(repo, "init")
	run(repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "Initial")
	for _, name := range []string{"tree-one", "tree-two"} {
		tree := filepath.Join(base, name)
		run(repo, "worktree", "add", "--detach", tree)
		nested := filepath.Join(tree, "src")
		if err := os.Mkdir(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, root := codexhierarchy.ResolveRoot(nested, realPath, git); root != realPath(repo) {
			t.Fatalf("%s root=%s", tree, root)
		}
	}
	other := filepath.Join(base, "two", "project")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	run(other, "init")
	if _, root := codexhierarchy.ResolveRoot(other, realPath, git); root == realPath(repo) {
		t.Fatal("same basename merged independent repositories")
	}
	t.Run("symlink", func(t *testing.T) {
		alias := filepath.Join(base, "alias")
		if err := os.Symlink(repo, alias); err != nil {
			if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
				t.Skip("Windows symlink creation requires Developer Mode or the symlink privilege")
			}
			t.Fatal(err)
		}
		if _, root := codexhierarchy.ResolveRoot(alias, realPath, git); root != realPath(repo) {
			t.Fatal("symlink did not resolve")
		}
	})
}

func TestRepositoryMarkerWalksAncestors(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if codexhierarchy.RepositoryMarker(deep) {
		t.Fatal("marker present without .git")
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !codexhierarchy.RepositoryMarker(deep) {
		t.Fatal("ancestor .git not found")
	}
	// A trailing clean path and a missing path both stay fail-closed.
	if !codexhierarchy.RepositoryMarker(filepath.Join(deep, "..", "..")) {
		t.Fatal("relative ancestor walk failed")
	}
}

var _ = strings.TrimSpace
