//go:build (linux || darwin) && (!node_shard || node_session)

package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

func TestSafeReclaimSquashMergeWithDeletedSource(t *testing.T) {
	for _, extra := range []bool{false, true} {
		name := "merged_head"
		if extra {
			name = "extra_local_commit"
		}
		t.Run(name, func(t *testing.T) {
			upstream := workspaceRemote(t, "trunk")
			n, _, req, ready := reclaimWorkspace(t, repository.LayoutRoot, upstream)
			r := ready.Repositories[0]
			workspaceGit(t, r.Path, "config", "user.name", "Example")
			workspaceGit(t, r.Path, "config", "user.email", "me@example.com")
			workspaceGit(t, r.Path, "switch", "-c", "feat/delivery")
			if err := os.WriteFile(filepath.Join(r.Path, "change.txt"), []byte("feature\n"), 0600); err != nil {
				t.Fatal(err)
			}
			workspaceGit(t, r.Path, "add", "change.txt")
			workspaceGit(t, r.Path, "commit", "-m", "Feature work")
			head := strings.TrimSpace(workspaceGit(t, r.Path, "rev-parse", "HEAD"))
			workspaceGit(t, r.Path, "push", "origin", "feat/delivery")
			workspaceGit(t, upstream, "merge", "--squash", "feat/delivery")
			workspaceGit(t, upstream, "commit", "-m", "Land feature")
			workspaceGit(t, upstream, "branch", "-D", "feat/delivery")
			result := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD"))
			if head == result {
				t.Fatal("the fixture must have a different squash result SHA")
			}
			if extra {
				workspaceGit(t, r.Path, "commit", "--allow-empty", "-m", "Local only")
			}
			if withoutProof := workspaceCall(t, n, taskworkspace.ReclaimMethod, req); withoutProof.Error == nil || withoutProof.Error.Code != "worktree_unmerged" {
				t.Fatalf("a stale tracking ref was accepted: %+v", withoutProof)
			}
			id := r.Input.SourceSnapshot.Identity
			req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 11, Merges: []taskworkspace.MergeProof{{
				Repository: id, PRURL: id.CanonicalURL + "/pull/42", HeadOID: repository.CommitOID(head), ResultOID: repository.CommitOID(result), MergedAt: time.Now().UTC(),
			}}}
			got := workspaceCall(t, n, taskworkspace.ReclaimMethod, req)
			if extra {
				if got.Error == nil || got.Error.Code != "worktree_unmerged" || got.Repositories[0].Removed {
					t.Fatalf("cleanup accepted a post-merge commit: %+v", got)
				}
				if _, err := os.Stat(r.Path); err != nil {
					t.Fatal(err)
				}
				return
			}
			if got.Error != nil || got.State != "removed" || got.Cleanup == nil || !got.Repositories[0].Removed ||
				!slices.Contains(got.Cleanup.RetainedPaths, r.CommonDir) || got.Cleanup.ReleasedBytes == nil || *got.Cleanup.ReleasedBytes < 0 {
				t.Fatalf("reclaim result: %+v", got)
			}
			if _, err := os.Stat(r.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("checkout survived: %v", err)
			}
			branch := strings.TrimSpace(workspaceGit(t, r.CommonDir, "rev-parse", "refs/heads/feat/delivery"))
			if branch != head {
				t.Fatalf("feature branch changed: %s, want %s", branch, head)
			}
		})
	}
}

func TestSafeReclaimFromFreshUpstreamTip(t *testing.T) {
	upstream := workspaceRemote(t, "trunk")
	n, _, req, ready := reclaimWorkspace(t, repository.LayoutRoot, upstream)
	r := ready.Repositories[0]
	workspaceGit(t, r.Path, "config", "user.name", "Example")
	workspaceGit(t, r.Path, "config", "user.email", "me@example.com")
	workspaceGit(t, r.Path, "switch", "-c", "fix/release")
	workspaceGit(t, r.Path, "commit", "--allow-empty", "-m", "Delivered work")
	workspaceGit(t, r.Path, "push", "origin", "fix/release")
	workspaceGit(t, upstream, "merge", "--ff-only", "fix/release")
	workspaceGit(t, upstream, "branch", "-d", "fix/release")
	workspaceGit(t, upstream, "commit", "--allow-empty", "-m", "Later upstream work")
	localTrackingTip := workspaceGit(t, r.CommonDir, "rev-parse", "refs/remotes/origin/trunk")
	if got := workspaceCall(t, n, taskworkspace.ReclaimMethod, req); got.Error != nil || got.State != "removed" {
		t.Fatalf("fresh upstream did not prove ancestry: %+v", got)
	}
	if got := workspaceGit(t, r.CommonDir, "rev-parse", "refs/remotes/origin/trunk"); got != localTrackingTip {
		t.Fatalf("verification changed origin/trunk: %q, want %q", got, localTrackingTip)
	}
}

func TestSafeReclaimRetainsContainerOnUnsafeRepository(t *testing.T) {
	n, engine, req, ready := reclaimWorkspace(t, repository.LayoutContainer, workspaceRemote(t, "trunk"), workspaceRemote(t, "main"))
	first, second := ready.Repositories[0], ready.Repositories[1]
	put := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("local data\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	skip := func(code string) {
		t.Helper()
		got := workspaceCall(t, n, taskworkspace.ReclaimMethod, req)
		if got.Error == nil || got.Error.Code != code || got.Cleanup != nil || got.ReclaimAttempt != req.Reclaim.Attempt {
			t.Fatalf("reclaim = %+v, want %s", got, code)
		}
		for _, r := range ready.Repositories {
			if _, err := os.Stat(r.Path); err != nil {
				t.Fatalf("checkout %s did not survive: %v", r.RepoID, err)
			}
		}
		req.Reclaim.Attempt++
	}
	workspaceGit(t, second.Path, "config", "user.name", "Example")
	workspaceGit(t, second.Path, "config", "user.email", "me@example.com")
	workspaceGit(t, second.Path, "commit", "--allow-empty", "-m", "Local only in the second repository")
	local := strings.TrimSpace(workspaceGit(t, second.Path, "rev-parse", "HEAD"))
	id := first.Input.SourceSnapshot.Identity
	req.Reclaim.Merges = []taskworkspace.MergeProof{{Repository: id, PRURL: id.CanonicalURL + "/pull/7",
		HeadOID: repository.CommitOID(local), ResultOID: repository.CommitOID(first.ResolvedCommit), MergedAt: time.Now().UTC()}}
	skip("worktree_unmerged")
	req.Reclaim.Merges = nil
	workspaceGit(t, second.Path, "reset", "--hard", second.ResolvedCommit)
	file := filepath.Join(second.Path, "file.txt")
	put(file)
	skip("worktree_dirty")
	workspaceGit(t, second.Path, "restore", "file.txt")
	file = filepath.Join(second.Path, "local.txt")
	put(file)
	skip("worktree_dirty")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(second.CommonDir, "info"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second.CommonDir, "info", "exclude"), []byte(".env\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(second.Path, ".env")
	put(file)
	skip("worktree_ignored_files")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	admin := strings.TrimSpace(workspaceGit(t, second.Path, "rev-parse", "--absolute-git-dir"))
	for _, tc := range []struct{ file, code string }{{"index.lock", "worktree_locked"}, {"MERGE_HEAD", "git_operation_in_progress"}} {
		file = filepath.Join(admin, tc.file)
		put(file)
		skip(tc.code)
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	file = filepath.Join(req.Plan.RootPath, "outside.txt")
	put(file)
	skip("worktree_dirty")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	engine.reply("session.snapshot", snapshot(nil, nil, nil, []any{map[string]any{"pane_id": "w1:p1", "cwd": first.Path}}))
	skip("worktree_terminal_open")
	engine.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	shell := exec.CommandContext(t.Context(), "sh", "-c", "exec sleep 30")
	shell.Dir = first.Path
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = shell.Process.Kill()
		_ = shell.Wait()
	})
	stubProcesses(t, localws.ProcessCwdInside)
	skip("worktree_busy_process")
	if err := shell.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = shell.Wait()
	// A lost response replay must never rerun a refused attempt after conditions change.
	req.Reclaim.Attempt--
	if replay := workspaceCall(t, n, taskworkspace.ReclaimMethod, req); replay.Error == nil || replay.Error.Code != "worktree_busy_process" {
		t.Fatalf("replay ran again: %+v", replay)
	}
	req.Reclaim.Attempt++
	stubProcesses(t, func(context.Context, string) (bool, error) { return false, errors.New("unavailable process inventory") })
	skip("worktree_process_unobservable")
	stubProcesses(t, func(context.Context, string) (bool, error) { return false, nil })
	if got := workspaceCall(t, n, taskworkspace.ReclaimMethod, req); got.Error != nil || got.State != "removed" || len(got.Cleanup.RetainedPaths) != 2 {
		t.Fatalf("clean retry: %+v", got)
	}
}
