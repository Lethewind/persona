//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

func TestWorkspaceLocalSourceAcceptsPlainFolderWithoutGit(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	t.Setenv("PATH", workspaceTemp(t))
	if got := localWorkspaceSource(t, n, home, ""); got != (taskworkspace.LocalSource{}) {
		t.Fatalf("expected a repository-free source, got %+v", got)
	}
}

func TestWorkspaceLocalSourceRefusesBrokenCheckout(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	checkout := filepath.Join(home, "checkout")
	child := filepath.Join(checkout, "child")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".git"), []byte("gitdir: missing-git-directory\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := localWorkspaceSource(t, n, child, ""); got.Error != repository.LocalSourceUnavailable || got.Repository != nil {
		t.Fatalf("expected an unavailable checkout, got %+v", got)
	}
}

func TestLocalTaskWorkspaceFromUnpushedCommit(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	repo := workspaceRemote(t, "trunk")
	checkout := filepath.Join(workspaceTemp(t), "older-checkout")
	workspaceGit(t, repo, "worktree", "add", "-b", "feature/base", "--", checkout)
	workspaceGit(t, checkout, "remote", "add", "origin", filepath.Join(workspaceTemp(t), "absent-remote"))
	if err := os.Mkdir(filepath.Join(checkout, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "child", "local.txt"), []byte("Local commit."), 0600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, checkout, "add", ".")
	workspaceGit(t, checkout, "commit", "-m", "Unpushed work")
	head := strings.TrimSpace(workspaceGit(t, checkout, "rev-parse", "HEAD"))
	src := localWorkspaceSource(t, n, filepath.Join(checkout, "child"), "")
	plan := localWorkspacePlan(t, n, src, "")
	root := filepath.Join(home, "workspace", "isolated", "todo_example")
	branch := "review/feature-base/todo_example"
	if plan.RootPath != root || plan.Repositories[0].TaskBranch != branch || src.Repository.Local.Commit != head {
		t.Fatal(plan, src)
	}
	// Advance HEAD after planning. Preparation must use the frozen commit.
	workspaceGit(t, checkout, "commit", "--allow-empty", "-m", "Advance local branch")
	req := taskworkspace.Request{WorkspaceID: "ws_local", OperationID: "op_local", Plan: plan}
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || len(ready.Repositories) != 1 || ready.Repositories[0].ResolvedCommit != head ||
		ready.Repositories[0].CommonDir != filepath.Join(repo, ".git") || strings.TrimSpace(workspaceGit(t, root, "rev-parse", "HEAD")) != head {
		t.Fatal(ready)
	}
	if _, err := os.Stat(filepath.Join(home, ".herdr")); !os.IsNotExist(err) {
		t.Fatal("engine checkout path was used", err)
	}
	if _, err := os.Stat(filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "git")); !os.IsNotExist(err) {
		t.Fatal("local checkout allocated a private clone", err)
	}
	if err := n.localWorkspace().GuardBackendDeletion(root); err == nil {
		t.Fatal("prepared checkout lacked deletion guard")
	}
	if err := n.localWorkspace().GuardBackendDeletion(repo); err != nil {
		t.Fatal("source checkout was treated as owned by the task", err)
	}
	if _, err := n.worktreeRemove(t.Context(), "", root, true, true); err == nil || !strings.Contains(err.Error(), "task_workspace_resource_conflict") {
		t.Fatal("ordinary worktree deletion bypassed the ownership receipt", err)
	}
	// The new checkout remains owned when the previous checkout is removed and the node restarts.
	workspaceGit(t, repo, "worktree", "remove", "--", checkout)
	n = &Node{home: home, dir: n.dir}
	if got := workspaceCall(t, n, "prepare", req); got.State != "ready" || got.Error != nil {
		t.Fatal(got)
	}
	workspaceGit(t, root, "commit", "--allow-empty", "-m", "Task work")
	req.DeleteBranch = true
	if got := workspaceCall(t, n, "cleanup", req); got.Error == nil || got.Error.Code != "worktree_unmerged" {
		t.Fatal(got)
	}
	req.DeleteBranch = false
	if got := workspaceCall(t, n, "cleanup", req); got.State != "removed" || got.Error != nil {
		t.Fatal(got)
	}
	if got := strings.TrimSpace(workspaceGit(t, repo, "log", "-1", "--format=%s", "refs/heads/"+branch)); got != "Task work" {
		t.Fatal(got)
	}
}

func TestLocalTaskWorkspacePreservesAnExplicitExistingBranch(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	repo := workspaceRemote(t, "trunk")
	workspaceGit(t, repo, "branch", "topic/keep")
	src := localWorkspaceSource(t, n, repo, "topic/keep")
	if src.Repository == nil || !src.Repository.Local.ExistingBranch {
		t.Fatal(src)
	}
	plan := localWorkspacePlan(t, n, src, "topic/keep")
	req := taskworkspace.Request{WorkspaceID: "ws_local", OperationID: "op_local", Plan: plan}
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || ready.Repositories[0].TaskBranch != "topic/keep" {
		t.Fatal(ready)
	}
	if got := localWorkspaceSource(t, n, repo, "topic/keep"); got.ExistingPath != plan.RootPath {
		t.Fatal(got)
	}
	req.DeleteBranch, req.Force = true, true
	if got := workspaceCall(t, n, "cleanup", req); got.State != "removed" || got.Repositories[0].BranchDeleted {
		t.Fatal(got)
	}
	workspaceGit(t, repo, "show-ref", "--verify", "refs/heads/topic/keep")
}

func TestLocalTaskWorkspaceRecoversOrphanBranchAfterFailedWorktreeAdd(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	repo := workspaceRemote(t, "trunk")
	src := localWorkspaceSource(t, n, repo, "")
	plan := localWorkspacePlan(t, n, src, "")
	req := taskworkspace.Request{WorkspaceID: "ws_local_orphan", OperationID: "op_local_orphan", Plan: plan}
	branch := plan.Repositories[0].TaskBranch
	resolved := src.Repository.Local.Commit
	commonDir := src.Repository.Local.CommonDir
	root := plan.RootPath

	// First prepare succeeds and checks out the task branch.
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || ready.Error != nil {
		t.Fatalf("initial prepare failed: %+v", ready)
	}
	if got := strings.TrimSpace(workspaceGit(t, root, "rev-parse", "HEAD")); got != resolved {
		t.Fatalf("initial worktree HEAD = %q, want %q", got, resolved)
	}

	// Simulate the #26906 failure residue: the checkout is gone but the task branch ref created by
	// `worktree add -b` survives as an unregistered orphan at the frozen commit, and the persisted
	// receipt still records the repository as materializing.
	workspaceGit(t, commonDir, "worktree", "remove", "--force", "--", root)
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("worktree root still exists after remove: %v", err)
	}
	if tip := strings.TrimSpace(workspaceGit(t, commonDir, "rev-parse", "refs/heads/"+branch)); tip != resolved {
		t.Fatalf("orphan branch tip = %q, want frozen %q", tip, resolved)
	}
	receiptPath := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var j workspaceJournal
	if err := json.Unmarshal(raw, &j); err != nil {
		t.Fatal(err)
	}
	j.State = "failed"
	j.Repositories[0].State = "materializing"
	if err := localws.WriteReceipt(receiptPath, &j); err != nil {
		t.Fatal(err)
	}

	// Retry must resume the exact orphan branch instead of returning branch_conflict.
	n = &Node{home: home, dir: n.dir}
	recovered := workspaceCall(t, n, "prepare", req)
	if recovered.State != "ready" || recovered.Error != nil {
		t.Fatalf("retry after orphan branch failed: %+v", recovered)
	}
	if got := strings.TrimSpace(workspaceGit(t, root, "rev-parse", "HEAD")); got != resolved {
		t.Fatalf("recovered worktree HEAD = %q, want %q", got, resolved)
	}
	if got := strings.TrimSpace(workspaceGit(t, root, "symbolic-ref", "--quiet", "--short", "HEAD")); got != branch {
		t.Fatalf("recovered worktree branch = %q, want %q", got, branch)
	}
}

func TestLocalTaskWorkspaceRejectsOrphanBranchAtDifferentTip(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	repo := workspaceRemote(t, "trunk")
	src := localWorkspaceSource(t, n, repo, "")
	plan := localWorkspacePlan(t, n, src, "")
	req := taskworkspace.Request{WorkspaceID: "ws_local_orphan_bad", OperationID: "op_local_orphan_bad", Plan: plan}
	branch := plan.Repositories[0].TaskBranch
	resolved := src.Repository.Local.Commit
	commonDir := src.Repository.Local.CommonDir
	root := plan.RootPath
	receiptPath := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")

	// First prepare creates the task branch at the frozen commit and checks out the worktree.
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || ready.Error != nil {
		t.Fatalf("setup prepare failed: %+v", ready)
	}

	// Advance the SOURCE checkout with a new commit (commonDir is repo/.git for a non-bare local
	// repo, so commits must run in the working tree `repo`).
	advanceFile := filepath.Join(repo, "advance.txt")
	if err := os.WriteFile(advanceFile, []byte("advance\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, repo, "add", "advance.txt")
	workspaceGit(t, repo, "commit", "-m", "Advance source")
	advanced := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", "HEAD"))
	if advanced == resolved {
		t.Fatal("test setup: advancing commit did not move HEAD")
	}
	// Remove the task worktree first so its branch is no longer checked out, then move the orphan
	// task branch to the advanced tip: the residue is a branch that no longer points at the frozen
	// resolved commit.
	workspaceGit(t, commonDir, "worktree", "remove", "--force", "--", root)
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("setup: task worktree root still exists after remove: %v", err)
	}
	workspaceGit(t, commonDir, "update-ref", "refs/heads/"+branch, advanced)

	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var j workspaceJournal
	if err := json.Unmarshal(raw, &j); err != nil {
		t.Fatal(err)
	}
	j.State = "failed"
	j.Repositories[0].State = "materializing"
	if err := localws.WriteReceipt(receiptPath, &j); err != nil {
		t.Fatal(err)
	}

	n = &Node{home: home, dir: n.dir}
	retry := workspaceCall(t, n, "prepare", req)
	if retry.Error == nil || retry.Error.Code != "branch_conflict" {
		t.Fatalf("advanced orphan branch retry = %+v, want branch_conflict", retry.Error)
	}
	// branch_conflict must not register a worktree at the task path (the reserve step may create the
	// empty container directory, but there must be no checkout/.git and no worktree registration).
	if _, err := os.Stat(filepath.Join(root, ".git")); !os.IsNotExist(err) {
		t.Fatalf("branch_conflict must not create the worktree checkout, .git exists: %v", err)
	}
	fields, err := managedworkspace.WorktreeList(t.Context(), commonDir)
	if err != nil {
		t.Fatal(err)
	}
	if managedworkspace.Listed(fields, root) {
		t.Fatalf("branch_conflict must not register the task worktree: %v", fields)
	}
}

func bareWorktreeConfigFixture(t *testing.T, formatVersion string) (bare, checkout, head string) {
	t.Helper()
	seed := workspaceRemote(t, "trunk")
	bare = filepath.Join(workspaceTemp(t), "cache.git")
	workspaceGit(t, filepath.Dir(bare), "clone", "--bare", seed, bare)
	workspaceGit(t, bare, "config", "core.repositoryformatversion", formatVersion)
	workspaceGit(t, bare, "config", "extensions.worktreeConfig", "true")
	checkout = filepath.Join(workspaceTemp(t), "source-wt")
	workspaceGit(t, bare, "worktree", "add", "-b", "feature/base", "--", checkout, "HEAD")
	workspaceGit(t, checkout, "config", "--worktree", "core.bare", "false")
	workspaceGit(t, checkout, "config", "user.name", "Example")
	workspaceGit(t, checkout, "config", "user.email", "me@example.com")
	if err := os.WriteFile(filepath.Join(checkout, "local.txt"), []byte("Unpushed bare-cache work.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, checkout, "add", ".")
	workspaceGit(t, checkout, "commit", "-m", "Unpushed bare-cache work")
	head = strings.TrimSpace(workspaceGit(t, checkout, "rev-parse", "HEAD"))
	return bare, checkout, head
}

func TestLocalTaskWorkspaceFromLinkedWorktreeOfBareRepoWithWorktreeConfig(t *testing.T) {
	for _, formatVersion := range []string{"0", "1"} {
		t.Run("format-"+formatVersion, func(t *testing.T) {
			home := workspaceTemp(t)
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			bare, checkout, head := bareWorktreeConfigFixture(t, formatVersion)

			src := localWorkspaceSource(t, n, checkout, "")
			if src.Error != "" || src.Repository == nil || src.Repository.Local == nil || src.Repository.Local.CommonDir != bare || src.Repository.Local.Commit != head {
				t.Fatalf("unexpected local source: %+v", src)
			}
			plan := localWorkspacePlan(t, n, src, "")
			req := taskworkspace.Request{WorkspaceID: "ws_bare_wtcfg", OperationID: "op_bare_wtcfg", Plan: plan}

			ready := workspaceCall(t, n, "prepare", req)
			if ready.State != "ready" || ready.Error != nil || len(ready.Repositories) != 1 || ready.Repositories[0].ResolvedCommit != head {
				t.Fatalf("prepare from bare repo with worktreeConfig failed: %+v", ready)
			}
			root := ready.Plan.RootPath
			if got := managedworkspace.GitPath(workspaceGit(t, root, "rev-parse", "--show-toplevel")); got != root {
				t.Fatalf("show-toplevel = %q, want %q", got, root)
			}
			if got := strings.TrimSpace(workspaceGit(t, root, "status", "--porcelain")); got != "" {
				t.Fatalf("status = %q, want clean", got)
			}
			if got := strings.TrimSpace(workspaceGit(t, bare, "rev-parse", "--is-bare-repository")); got != "true" {
				t.Fatalf("shared bare repo was mutated: is-bare=%q", got)
			}
			if got := workspaceCall(t, n, "inspect", req); got.State != "ready" || got.Error != nil {
				t.Fatalf("inspect failed: %+v", got)
			}

			// New commits in the prepared worktree work and cleanup removes the worktree cleanly.
			workspaceGit(t, root, "commit", "--allow-empty", "-m", "Task work")
			req.DeleteBranch = true
			if got := workspaceCall(t, n, "cleanup", req); got.Error == nil || got.Error.Code != "worktree_unmerged" {
				t.Fatalf("unmerged branch not protected: %+v", got)
			}
			req.DeleteBranch = false
			if got := workspaceCall(t, n, "cleanup", req); got.State != "removed" || got.Error != nil {
				t.Fatalf("cleanup failed: %+v", got)
			}
			if got := strings.TrimSpace(workspaceGit(t, bare, "rev-parse", "--is-bare-repository")); got != "true" {
				t.Fatalf("shared bare repo after cleanup: is-bare=%q", got)
			}
		})
	}
}

func TestLocalTaskWorkspaceRecoversMaterializingBareWorktreeAndRejectsSymlinkedConfig(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	_, checkout, head := bareWorktreeConfigFixture(t, "0")

	src := localWorkspaceSource(t, n, checkout, "")
	plan := localWorkspacePlan(t, n, src, "")
	req := taskworkspace.Request{WorkspaceID: "ws_bare_recover", OperationID: "op_bare_recover", Plan: plan}

	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || ready.Error != nil {
		t.Fatalf("initial prepare failed: %+v", ready)
	}
	gitDir := strings.TrimSpace(workspaceGit(t, plan.RootPath, "rev-parse", "--git-dir"))
	wtCfg := filepath.Join(gitDir, "config.worktree")

	// Simulate an earlier attempt that stopped after `git worktree add` before writing config.worktree.
	if err := os.Remove(wtCfg); err != nil {
		t.Fatal(err)
	}
	receiptPath := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var j workspaceJournal
	if err := json.Unmarshal(raw, &j); err != nil {
		t.Fatal(err)
	}
	j.State = "failed"
	j.Repositories[0].State = "materializing"
	if err := localws.WriteReceipt(receiptPath, &j); err != nil {
		t.Fatal(err)
	}

	n = &Node{home: home, dir: n.dir}
	recovered := workspaceCall(t, n, "prepare", req)
	if recovered.State != "ready" || recovered.Error != nil || recovered.Repositories[0].ResolvedCommit != head {
		t.Fatalf("recovery of materializing bare worktree failed: %+v", recovered)
	}

	// Replacing config.worktree with a symlink must still be rejected.
	outside := filepath.Join(workspaceTemp(t), "outside.cfg")
	if err := os.WriteFile(outside, []byte("[core]\n\tbare = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(wtCfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, wtCfg); err != nil {
		t.Skip("symlinks:", err)
	}
	if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.Error.Code != "git_layout_mismatch" {
		t.Fatalf("symlinked config.worktree was accepted: %+v", got)
	}
}

func TestLocalTaskWorkspaceMissingObjects(t *testing.T) {
	for _, partial := range []bool{true, false} {
		name := "missing loose blob"
		if partial {
			name = "partial clone"
		}
		t.Run(name, func(t *testing.T) {
			home := workspaceTemp(t)
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			repo := workspaceRemote(t, "trunk")
			// A partial clone can still lack historical blobs after the target is hydrated.
			if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("new version\n"), 0600); err != nil {
				t.Fatal(err)
			}
			workspaceGit(t, repo, "commit", "-am", "Update file")
			oid := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", "HEAD:file.txt"))
			blob := filepath.Join(repo, ".git", "objects", oid[:2], oid[2:])
			if partial {
				workspaceGit(t, repo, "config", "uploadpack.allowFilter", "true")
				clone := filepath.Join(workspaceTemp(t), "partial")
				workspaceGit(t, home, "clone", "--no-local", "--no-checkout", "--filter=blob:none", repo, clone)
				repo = clone
			} else if err := os.Rename(blob, blob+".saved"); err != nil {
				t.Fatal(err)
			}
			missing := func() bool {
				return strings.Contains(workspaceGit(t, repo, "rev-list", "--objects", "--no-walk", "--missing=print", "HEAD"), "?"+oid)
			}
			if !missing() {
				t.Fatal("fixture must lack the checkout blob")
			}
			src := localWorkspaceSource(t, n, repo, "")
			plan := localWorkspacePlan(t, n, src, "")
			req := taskworkspace.Request{WorkspaceID: "ws_missing", OperationID: "op_missing", Plan: plan}
			got := workspaceCall(t, n, "prepare", req)
			if got.Error == nil || got.Error.Code != "local_objects_missing" || got.Error.Stage != "worktree" ||
				got.Error.Reason == "" || strings.Contains(got.Error.Reason, oid) || got.Repositories[0].State != "source_ready" {
				t.Fatalf("missing recovery information: %+v", got)
			}
			if !missing() {
				t.Fatal("prepare fetched from the local repository's remote")
			}
			if tip, err := managedworkspace.RefTip(t.Context(), repo, "refs/heads/"+plan.Repositories[0].TaskBranch); err != nil || tip != "" {
				t.Fatalf("preflight left a branch: %q, %v", tip, err)
			}
			path := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var journal workspaceJournal
			if err := json.Unmarshal(raw, &journal); err != nil {
				t.Fatal(err)
			}
			if summary := journal.LastGitStderrSummary; summary == "" || summary == "unrecognized git diagnostic" ||
				strings.Contains(summary, oid) || strings.Contains(summary, repo) {
				t.Fatalf("unexpected diagnostic %q", summary)
			}
			if partial {
				workspaceGit(t, repo, "fetch", "--no-tags", "origin", oid)
			} else if err := os.Rename(blob+".saved", blob); err != nil {
				t.Fatal(err)
			}
			if retry := workspaceCall(t, n, "prepare", req); retry.Error != nil || retry.State != "ready" {
				t.Fatalf("retry after restoring blob: %+v", retry)
			}
		})
	}
}
