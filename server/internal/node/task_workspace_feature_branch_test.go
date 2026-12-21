//go:build !node_shard || node_session

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

// featureWorkspace prepares a single-repository task workspace and switches its
// checkout to a feature branch with one commit, the way an Agent following the
// repository's branch rules does. It returns the request, the checkout and the
// feature commit.
func featureWorkspace(t *testing.T) (*Node, taskworkspace.Request, taskworkspace.Instance, string) {
	t.Helper()
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	req := taskworkspace.Request{WorkspaceID: "ws_feature", OperationID: "op_feature", UseID: "launch_feature",
		Plan: workspacePlan(t, home, repository.LayoutRoot, workspaceRemote(t, "trunk"))}
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || ready.Error != nil || len(ready.Repositories) != 1 {
		t.Fatalf("prepare: %+v", ready)
	}
	repo := ready.Repositories[0]
	if repo.CurrentBranch != repo.TaskBranch {
		t.Fatalf("prepared checkout reports branch %q, want %q", repo.CurrentBranch, repo.TaskBranch)
	}
	workspaceGit(t, repo.Path, "config", "user.name", "Example")
	workspaceGit(t, repo.Path, "config", "user.email", "me@example.com")
	workspaceGit(t, repo.Path, "switch", "-c", "feat/example")
	if err := os.WriteFile(filepath.Join(repo.Path, "feature.txt"), []byte("feature\n"), 0600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, repo.Path, "add", "feature.txt")
	workspaceGit(t, repo.Path, "commit", "-m", "Feature work")
	return n, req, repo, strings.TrimSpace(workspaceGit(t, repo.Path, "rev-parse", "HEAD"))
}

// startedLaunch records the launch receipt and session index a started
// session leaves behind, so that pinBackendSession can resume it.
func startedLaunch(t *testing.T, n *Node, req taskworkspace.Request, session string) {
	t.Helper()
	if got := workspaceCall(t, n, "acquire", req); got.Error != nil {
		t.Fatalf("acquire: %+v", got)
	}
	e, lock, err := n.localWorkspace().LockBackendReceipt(req.WorkspaceID, "launch", "")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := e.Launch(req.UseID, false, false).BeforeDispatch(session); err != nil {
		t.Fatal(err)
	}
	if err := e.RecordLaunchSession(session); err != nil {
		t.Fatal(err)
	}
}

func resumeProblem(t *testing.T, n *Node, session, cwd string) string {
	t.Helper()
	launch, lock, err := n.localWorkspace().PinBackendSession(t.Context(), session, cwd, true)
	if lock != nil {
		lock.Close()
	}
	if err != nil {
		p, ok := err.(*taskworkspace.Problem)
		if !ok {
			t.Fatalf("resume: %v", err)
		}
		return p.Code
	}
	if launch == nil {
		t.Fatal("resume found no launch")
	}
	return ""
}

func TestBackendWorkspaceFeatureBranchInspectsAndResumes(t *testing.T) {
	n, req, repo, feature := featureWorkspace(t)
	got := workspaceCall(t, n, "inspect", req)
	if got.Error != nil || got.State != "ready" {
		t.Fatalf("feature branch reported as drift: %+v", got)
	}
	if r := got.Repositories[0]; r.CurrentBranch != "feat/example" || r.CurrentHead != feature || r.Dirty || r.Error != nil {
		t.Fatalf("feature branch inspection: %+v", r)
	}
	const session = "0e000000-0000-4000-8000-000000000031"
	startedLaunch(t, n, req, session)
	if code := resumeProblem(t, n, session, req.Plan.RootPath); code != "" {
		t.Fatalf("resume on a feature branch failed with %s", code)
	}
	if err := os.WriteFile(filepath.Join(repo.Path, "notes.txt"), []byte("draft\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := workspaceCall(t, n, "inspect", req); got.Error != nil || !got.Repositories[0].Dirty || got.Repositories[0].CurrentBranch != "feat/example" {
		t.Fatalf("dirty feature branch: %+v", got)
	}
	if code := resumeProblem(t, n, session, req.Plan.RootPath); code != "" {
		t.Fatalf("resume on a dirty feature branch failed with %s", code)
	}
}

func TestBackendWorkspaceRealDriftStaysDrift(t *testing.T) {
	const session = "0e000000-0000-4000-8000-000000000032"
	for _, tc := range []struct {
		name  string
		drift func(t *testing.T, repo taskworkspace.Instance)
		// resume is the code resume reports; empty means workspace_drift.
		resume string
	}{
		{name: "default branch main", drift: func(t *testing.T, repo taskworkspace.Instance) {
			workspaceGit(t, repo.Path, "switch", "-c", "main")
		}},
		{name: "default branch master", drift: func(t *testing.T, repo taskworkspace.Instance) {
			workspaceGit(t, repo.Path, "switch", "-c", "master")
		}},
		{name: "resolved base branch", drift: func(t *testing.T, repo taskworkspace.Instance) {
			base, ok := strings.CutPrefix(repo.ResolvedRef, "refs/heads/")
			if !ok {
				t.Fatalf("resolved ref %q is not a branch", repo.ResolvedRef)
			}
			workspaceGit(t, repo.Path, "checkout", "-B", base)
		}},
		{name: "detached HEAD", drift: func(t *testing.T, repo taskworkspace.Instance) {
			workspaceGit(t, repo.Path, "switch", "--detach")
		}},
		{name: "unborn branch", drift: func(t *testing.T, repo taskworkspace.Instance) {
			workspaceGit(t, repo.Path, "switch", "--orphan", "feat/empty")
		}},
		{name: "checkout removed", drift: func(t *testing.T, repo taskworkspace.Instance) {
			if err := os.RemoveAll(repo.Path); err != nil {
				t.Fatal(err)
			}
			// Resume checks the task root before any repository, so a removed
			// root-layout checkout fails there first.
		}, resume: "identity_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, req, repo, _ := featureWorkspace(t)
			startedLaunch(t, n, req, session)
			tc.drift(t, repo)
			if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.Error.Code != "workspace_drift" {
				t.Fatalf("inspect: got %+v, want workspace_drift", got.Error)
			}
			want := tc.resume
			if want == "" {
				want = "workspace_drift"
			}
			if code := resumeProblem(t, n, session, req.Plan.RootPath); code != want {
				t.Fatalf("resume: got %q, want %s", code, want)
			}
		})
	}
	t.Run("unregistered checkout", func(t *testing.T) {
		n, req, repo, _ := featureWorkspace(t)
		gitDir := strings.TrimSpace(workspaceGit(t, repo.Path, "rev-parse", "--absolute-git-dir"))
		if err := os.RemoveAll(gitDir); err != nil {
			t.Fatal(err)
		}
		if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.Error.Code == "" {
			t.Fatalf("an unregistered checkout passed inspection: %+v", got)
		}
	})
}

func TestBackendWorkspaceCleanupKeepsFeatureBranch(t *testing.T) {
	for _, tc := range []struct {
		name                string
		force, deleteBranch bool
	}{
		{name: "default"},
		{name: "delete task branch", deleteBranch: true},
		{name: "force delete task branch", force: true, deleteBranch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, req, repo, feature := featureWorkspace(t)
			req.Force, req.DeleteBranch = tc.force, tc.deleteBranch
			got := workspaceCall(t, n, "cleanup", req)
			if got.Error != nil || got.State != "removed" || got.Cleanup == nil || !got.Cleanup.Removed {
				t.Fatalf("cleanup on a feature branch: %+v", got)
			}
			if _, err := os.Stat(repo.Path); !os.IsNotExist(err) {
				t.Fatalf("checkout still present: %v", err)
			}
			if tip := strings.TrimSpace(workspaceGit(t, repo.CommonDir, "rev-parse", "refs/heads/feat/example")); tip != feature {
				t.Fatalf("feature branch tip = %q, want %q", tip, feature)
			}
			task, err := managedworkspace.RefTip(t.Context(), repo.CommonDir, "refs/heads/"+repo.TaskBranch)
			if err != nil {
				t.Fatal(err)
			}
			if tc.deleteBranch != (task == "") || got.Repositories[0].BranchDeleted != tc.deleteBranch {
				t.Fatalf("task branch tip %q, deleted %v, want deleted %v", task, got.Repositories[0].BranchDeleted, tc.deleteBranch)
			}
		})
	}
	t.Run("dirty feature branch needs force", func(t *testing.T) {
		n, req, repo, _ := featureWorkspace(t)
		if err := os.WriteFile(filepath.Join(repo.Path, "notes.txt"), []byte("draft\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := workspaceCall(t, n, "cleanup", req); got.Error == nil || got.Error.Code != "worktree_dirty" {
			t.Fatalf("dirty cleanup: %+v", got.Error)
		}
		if _, err := os.Stat(filepath.Join(repo.Path, "notes.txt")); err != nil {
			t.Fatal(err)
		}
	})
}
