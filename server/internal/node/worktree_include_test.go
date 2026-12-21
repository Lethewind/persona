//go:build !node_shard || node_extgate

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/taskworkspace"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

func includeWrite(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func includeRead(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

// includeWorktree is a new linked worktree of repo on a new branch, nothing copied yet.
func TestNodeWorktreesGetLocalFiles(t *testing.T) {
	w := worktreeNode(t)
	ctx := context.Background()
	includeWrite(t, w.repo, ".gitignore", ".env\n")
	includeWrite(t, w.repo, localws.WorktreeIncludeFile, ".env\n")
	runPullGit(t, w.repo, "add", ".gitignore", localws.WorktreeIncludeFile)
	runPullGit(t, w.repo, "commit", "-m", "local files")
	includeWrite(t, w.repo, ".env", "TOKEN=1\n")

	a, err := w.n.worktreeAdd(ctx, "", w.repo, "", "env check")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(w.home, ".herdr", "worktrees", "proj", "feat-env")
	res, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": "w1", "branch": "feat/env", "path": dest})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := w.n.worktreeSnapshot(ctx, "", w.repo, "env review")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{a.Path, str(res["path"]), snap.Path} {
		if got := includeRead(p, ".env"); got != "TOKEN=1\n" {
			t.Errorf("%s: .env = %q", p, got)
		}
		if st := runPullGit(t, p, "status", "--porcelain"); strings.Contains(st, ".env") {
			t.Errorf("%s: status %q", p, st)
		}
	}
}

// A task workspace made from a computer's own checkout gets the local files too, and still cleans up as before (#20492).
func TestLocalTaskWorkspaceGetsLocalFiles(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	repo := workspaceRemote(t, "trunk")
	includeWrite(t, repo, ".gitignore", ".env\n")
	includeWrite(t, repo, localws.WorktreeIncludeFile, ".env\n")
	workspaceGit(t, repo, "add", ".")
	workspaceGit(t, repo, "commit", "-m", "Local files")
	includeWrite(t, repo, ".env", "TOKEN=1\n")
	src := localWorkspaceSource(t, n, repo, "")
	plan := localWorkspacePlan(t, n, src, "")
	req := taskworkspace.Request{WorkspaceID: "ws_env", OperationID: "op_env", Plan: plan}
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || len(ready.Repositories) != 1 || ready.Repositories[0].Dirty {
		t.Fatal(ready)
	}
	if got := includeRead(plan.RootPath, ".env"); got != "TOKEN=1\n" {
		t.Fatalf(".env in the task workspace = %q", got)
	}
	if got := workspaceCall(t, n, "cleanup", req); got.State != "removed" || got.Error != nil {
		t.Fatal(got)
	}
}
