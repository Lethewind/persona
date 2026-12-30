package local

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A checkout git finished is no failure because the repository's post-checkout hook left a child holding git's output:
// the caller would report the error and leave the folder, the branch and the registration behind with no owner.
func TestAddWorktreeSucceedsWhenAHookLeavesAChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook is a POSIX shell script")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull) // no core.hooksPath of the user's
	n := testService(&Service{home: workspaceTemp(t)})
	repo := workspaceRemote(t, "main")
	hook := filepath.Join(mkdir(t, filepath.Join(repo, ".git", "hooks")), "post-checkout")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nsleep 4 &\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(workspaceTemp(t), "checkout")

	err := n.AddWorktree(t.Context(), repo, dest, "worktree", "add", "-b", "feat/hook", "--", dest)
	if !strings.Contains(workspaceGit(t, repo, "worktree", "list", "--porcelain"), "branch refs/heads/feat/hook") {
		t.Fatalf("git made no checkout: %v", err)
	}
	if err != nil {
		t.Fatalf("the checkout was made but reported as failed: %v", err)
	}
}
