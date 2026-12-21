//go:build !node_shard || node_session

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestBackendWorkspaceInspectsRegistrationThroughParentAlias(t *testing.T) {
	for _, tc := range []struct {
		name  string
		move  []string
		drift bool
	}{
		{name: "ready"},
		// An Agent's own feature branch in the same checkout is still task work.
		{name: "feature_branch", move: []string{"checkout", "-b", "changed-branch"}},
		{name: "detached_drift", move: []string{"checkout", "--detach"}, drift: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := workspaceTemp(t)
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			repo := workspaceRemote(t, "trunk")
			plan := localWorkspacePlan(t, n, localWorkspaceSource(t, n, repo, ""), "")
			req := taskworkspace.Request{WorkspaceID: "ws_alias", OperationID: "op_alias", Plan: plan}
			if got := workspaceCall(t, n, "prepare", req); got.Error != nil || got.State != "ready" {
				t.Fatal(got)
			}
			// Git can retain an alias while Persona receives the canonical checkout.
			alias := filepath.Join(workspaceTemp(t), "home")
			if err := os.Symlink(home, alias); err != nil {
				t.Skip(err)
			}
			rel, err := filepath.Rel(home, plan.RootPath)
			if err != nil {
				t.Fatal(err)
			}
			registered := filepath.Join(alias, rel)
			gitDir := strings.TrimSpace(workspaceGit(t, plan.RootPath, "rev-parse", "--absolute-git-dir"))
			backlink := filepath.Join(gitDir, "gitdir")
			if err := os.WriteFile(backlink, []byte(filepath.ToSlash(filepath.Join(registered, ".git"))+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if listed := workspaceGit(t, repo, "worktree", "list", "--porcelain"); !strings.Contains(listed, "worktree "+filepath.ToSlash(registered)+"\n") {
				t.Fatalf("fixture did not register the alias: %s", listed)
			}
			if tc.move != nil {
				workspaceGit(t, plan.RootPath, tc.move...)
			}
			got := workspaceCall(t, n, "inspect", req)
			if tc.drift {
				if got.Error == nil || got.Error.Code != "workspace_drift" {
					t.Fatalf("registration alias hid recoverable branch drift: %+v", got)
				}
			} else if got.Error != nil || got.State != "ready" {
				t.Fatalf("registration alias rejected the same clean checkout: %+v", got)
			}
			// An alias to a different checkout must never attest this receipt.
			if err := os.Remove(alias); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(workspaceTemp(t), alias); err != nil {
				t.Fatal(err)
			}
			if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.Error.Code != "git_layout_mismatch" {
				t.Fatalf("unrelated registration was accepted: %+v", got)
			}
		})
	}
}
