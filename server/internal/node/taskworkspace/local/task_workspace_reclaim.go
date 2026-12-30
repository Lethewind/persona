package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func (n *Service) SafeWorkspaceReclaim() bool {
	return !n.sessionScoped && (runtime.GOOS == "linux" || runtime.GOOS == "darwin")
}

func (e *Executor) reclaim(ctx context.Context, req taskworkspace.ReclaimRequest) (taskworkspace.Record, error) {
	j := &e.journal
	if req.Attempt > j.ReclaimAttempt {
		j.StorageRemovals = nil
		switch {
		case j.State == "removed":
			j.ReclaimError = nil
		case req.Abort:
			j.ReclaimError = e.reclaimProblem("reclaim_cancelled", "", j.Plan.RootPath)
		default:
			j.ReclaimError = e.reclaimCheckouts(ctx, req)
		}
		if !j.InFlight {
			j.ReclaimAttempt = req.Attempt
		}
		if err := e.save(); err != nil {
			return taskworkspace.Record{}, err
		}
	}
	result := j.Record
	result.Error = j.ReclaimError
	return result, nil
}

func (e *Executor) reclaimProblem(code, repo, path string) *taskworkspace.Problem {
	return taskworkspace.Failure(code, taskworkspace.ReclaimMethod, e.journal.OperationID, repo, path)
}

// The workspace and root locks are already held. Keep every shared-store
// lock through preflight and removal, in a stable order across containers.
func (e *Executor) reclaimCheckouts(ctx context.Context, req taskworkspace.ReclaimRequest) *taskworkspace.Problem {
	j := &e.journal
	root := j.Plan.RootPath
	merges := req.Merges
	if problem := e.lockReclaimStores(ctx, nil); problem != nil {
		return problem
	}
	if err := taskworkspace.ValidateCleanup(j.Record); err != nil {
		return e.reclaimProblem("identity_mismatch", "", root)
	}
	_, rootErr := os.Lstat(root)
	missingRoot := errors.Is(rootErr, os.ErrNotExist) && (j.Cleanup != nil || e.ownershipProblem(root) == "workspace_drift")
	if !missingRoot {
		if code := e.ownershipProblem(root); code != "" {
			return e.reclaimProblem(code, "", root)
		}
	}
	if code := e.checkReclaimLeases(ctx, req); code != "" {
		return e.reclaimProblem(code, "", root)
	}
	var missing []*taskworkspace.Instance
	for i := range j.Repositories {
		r := &j.Repositories[i]
		if !e.sameGitDir(r) || r.WorkspaceOrigin() == repository.WorkspaceOriginBorrowedLocal {
			return e.reclaimProblem("identity_mismatch", r.RepoID, r.Path)
		}
		if _, err := os.Lstat(r.Path); !r.Removed && errors.Is(err, os.ErrNotExist) && e.ownershipProblem(r.Path) == "workspace_drift" {
			fields, err := managedworkspace.WorktreeList(ctx, r.CommonDir)
			if err != nil || !missingCheckoutConfirmed(fields, r.Path) || e.ownershipProblem(r.Path) != "workspace_drift" {
				return e.reclaimProblem("workspace_drift", r.RepoID, r.Path)
			}
			missing = append(missing, r)
			continue
		}
		if r.Removed {
			if _, err := os.Lstat(r.Path); !errors.Is(err, os.ErrNotExist) {
				return e.reclaimProblem("identity_mismatch", r.RepoID, r.Path)
			}
			continue
		}
		problem := e.checkReclaimCheckout(ctx, r)
		if problem == nil {
			if code := e.proveReclaimHead(ctx, r, merges, true); code != "" {
				problem = e.reclaimProblem(code, r.RepoID, r.Path)
			}
		}
		if problem != nil {
			// A stopped session need not pin a dirty or unmerged checkout.
			// Recheck occupancy after Git inspection before retiring its lease.
			switch problem.Code {
			case "worktree_dirty", "worktree_ignored_files", "worktree_unmerged", "upstream_unverified":
				if req.ReconcileLaunches && e.checkReclaimLeases(ctx, req) == "" {
					e.settleReclaimLeases(req)
				}
			}
			return problem
		}
	}
	if !missingRoot {
		if problem := e.inspectWorkspaceContainer(); problem != nil {
			return e.reclaimProblem(problem.Code, "", root)
		}
	}
	if code := e.checkReclaimLeases(ctx, req); code != "" {
		return e.reclaimProblem(code, "", root)
	}
	// A sibling check may take time. Never publish partial cleanup on a refusal.
	for _, r := range missing {
		if e.ownershipProblem(r.Path) != "workspace_drift" {
			return e.reclaimProblem("identity_mismatch", r.RepoID, r.Path)
		}
	}
	for i := range j.Repositories {
		r := &j.Repositories[i]
		if r.Removed || slices.Contains(missing, r) {
			continue
		}
		// A network check or removal of a sibling may have taken time. Git's
		// own final check will also refuse a dirty or locked worktree.
		head, branch := r.CurrentHead, r.CurrentBranch
		if problem := e.checkReclaimCheckout(ctx, r); problem != nil {
			return problem
		}
		if r.CurrentHead != head || r.CurrentBranch != branch {
			return e.reclaimProblem("workspace_drift", r.RepoID, r.Path)
		}
		if r.Input.Local != nil {
			if code := e.proveReclaimHead(ctx, r, merges, false); code != "" {
				return e.reclaimProblem(code, r.RepoID, r.Path)
			}
		}
		if _, code := e.removeReclaimCheckout(ctx, r, req); code != "" {
			return e.reclaimProblem(code, r.RepoID, r.Path)
		}
		if err := e.save(); err != nil {
			return e.reclaimProblem("persistence_failed", r.RepoID, r.Path)
		}
	}
	if j.Cleanup == nil {
		j.Cleanup = &taskworkspace.CleanupResult{RetainedPaths: []string{}, ReleasedBytes: new(int64)}
	}
	for _, r := range missing {
		j.Cleanup.ReleasedBytes = nil
		r.Removed = true
	}
	for _, r := range j.Repositories {
		if !slices.Contains(j.Cleanup.RetainedPaths, r.CommonDir) {
			j.Cleanup.RetainedPaths = append(j.Cleanup.RetainedPaths, r.CommonDir)
		}
	}
	e.settleReclaimLeases(req) // Also settle an already missing checkout.
	problem, _ := e.finishReclaimRoot()
	return problem
}

func (e *Executor) lockReclaimStores(ctx context.Context, selected []repository.StorageTarget) *taskworkspace.Problem {
	var stores []string
	for _, r := range e.journal.Repositories {
		if r.WorkspaceOrigin() == repository.WorkspaceOriginSharedStore &&
			(selected == nil || slices.ContainsFunc(selected, func(t repository.StorageTarget) bool { return string(t.RepoID) == r.RepoID })) {
			stores = append(stores, r.RepoID)
		}
	}
	slices.Sort(stores)
	for _, repo := range slices.Compact(stores) {
		lock, err := e.n.lockRepository(ctx, repo)
		if err != nil {
			return e.reclaimProblem("operation_busy", repo, e.journal.Plan.RootPath)
		}
		e.locks = append(e.locks, lock)
	}
	return nil
}

// The Manager fences reopening and acquisition before dispatch. The Node
// holds the same receipt lock as start and resume through the final save.
// A preview can observe a stopped lease but must never change the receipt.
func (e *Executor) checkReclaimLeases(ctx context.Context, req taskworkspace.ReclaimRequest) string {
	j := &e.journal
	if !j.OnlyLaunchUses() || len(j.Uses) != 0 && !req.ReconcileLaunches {
		return "worktree_in_use"
	}
	if problem := e.inspectOccupancy(ctx, req.ReconcileLaunches); problem != nil {
		return problem.Code
	}
	if code := e.reclaimOccupant(ctx, j.Plan.RootPath); code != "" {
		return code
	}
	if ctx.Err() != nil || !e.launchStopped(ctx, false) {
		return "worktree_in_use"
	}
	return ""
}

func (e *Executor) settleReclaimLeases(req taskworkspace.ReclaimRequest) {
	if req.ReconcileLaunches && req.Attempt > 0 && !req.Abort {
		j := &e.journal
		j.Launch, j.Uses = nil, []string{}
		j.ReconciledAttempt = req.Attempt
	}
}

func (e *Executor) reclaimOccupant(ctx context.Context, root string) string {
	if e.n.agentRunsIn(root) {
		return "worktree_in_use"
	}
	if e.n.host.WorkspaceTerminalIn(root) {
		return "worktree_terminal_open"
	}
	if busy, err := e.n.host.ProcessBusy(ctx, root); err != nil {
		return "worktree_process_unobservable"
	} else if busy {
		return "worktree_busy_process"
	}
	return ""
}

func (e *Executor) removeReclaimCheckout(ctx context.Context, r *taskworkspace.Instance, req taskworkspace.ReclaimRequest) (*int64, string) {
	j := &e.journal
	if e.n != nil {
		e.n.HarvestWorktreeTargetCache(ctx, r.Path)
	}
	// The final Git scan and cache harvest can take seconds. Recheck
	// before retiring any launch and handing the checkout to Git.
	if code := e.checkReclaimLeases(ctx, req); code != "" {
		return nil, code
	}
	// Nothing else can refuse before Git takes the checkout. A cleanup record on an intact
	// workspace would refuse every later acquire, launch and resume.
	if j.Cleanup == nil {
		j.Cleanup = &taskworkspace.CleanupResult{RetainedPaths: []string{}, ReleasedBytes: new(int64)}
	}
	if !slices.Contains(j.Cleanup.RetainedPaths, r.CommonDir) {
		j.Cleanup.RetainedPaths = append(j.Cleanup.RetainedPaths, r.CommonDir)
	}
	e.settleReclaimLeases(req)
	PrepareSeededWorktreeRemoval(r.Path)
	measure := measureWorkspaceRemoval(r.Path, j.Cleanup)
	// A late edit can cause Git to refuse. Never erase a cache tree and
	// retry after losing the clean status observation.
	if !managedworkspace.RemoveCheckout(ctx, r.CommonDir, r.Path, false, e.git) {
		return nil, "cleanup_failed"
	}
	r.Removed = true
	if e.n != nil {
		e.n.PruneOrphanWorktreeCacheByCommon(ctx, r.CommonDir)
	}
	return measure(), ""
}

func (e *Executor) finishReclaimRoot() (*taskworkspace.Problem, *int64) {
	j := &e.journal
	root := j.Plan.RootPath
	var released *int64
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		if !e.owned(root) {
			return e.reclaimProblem("identity_mismatch", "", root), nil
		}
		measure := measureWorkspaceRemoval(root, j.Cleanup)
		if err := syscall.Rmdir(root); err != nil {
			return e.reclaimProblem("cleanup_retained", "", root), nil
		}
		released = measure()
	}
	j.State, j.Cleanup.Removed = "removed", true
	return nil, released
}

// An external deletion may leave a prunable Git registration. Retain the
// common store and branch, and never prune other worktrees or a locked entry.
func missingCheckoutConfirmed(fields []string, checkout string) bool {
	if !managedworkspace.Listed(fields, checkout) {
		return true
	}
	match, prunable := false, false
	for _, field := range fields {
		if path, ok := strings.CutPrefix(field, "worktree "); ok {
			match = managedworkspace.GitPath(path) == checkout
		} else if match {
			if field == "locked" || strings.HasPrefix(field, "locked ") {
				return false
			}
			prunable = prunable || field == "prunable" || strings.HasPrefix(field, "prunable ")
		}
	}
	return prunable
}

func (e *Executor) checkReclaimCheckout(ctx context.Context, r *taskworkspace.Instance) *taskworkspace.Problem {
	if code := e.inspectCheckout(ctx, r); code != "" {
		return e.reclaimProblem(code, r.RepoID, r.Path)
	}
	if code, reason := managedworkspace.CheckReclaim(ctx, r.Path, r.CommonDir); code != "" {
		problem := e.reclaimProblem(code, r.RepoID, r.Path)
		problem.Reason = reason
		return problem
	}
	r.Dirty, r.Error = false, nil
	return nil
}

func (e *Executor) proveReclaimHead(ctx context.Context, r *taskworkspace.Instance, merges []taskworkspace.MergeProof, allowFetch bool) string {
	if r.Input.Local != nil {
		if r.WorkspaceOrigin() != repository.WorkspaceOriginManaged || !e.sameGitDir(r) {
			return "identity_mismatch"
		}
		return managedworkspace.VerifyLocalHead(ctx, r)
	}
	identity := r.Input.SourceSnapshot.Identity
	for _, proof := range merges {
		if proof.Valid() && proof.Repository == identity && string(proof.HeadOID) == r.CurrentHead {
			return ""
		}
	}
	// A local checkout without a frozen remote identity cannot use an
	// arbitrary origin configured after the workspace was prepared.
	upstream := r.Input.SourceSnapshot.CloneURL
	if upstream == "" {
		return "upstream_unverified"
	}
	actual, err := managedworkspace.ReadGit(ctx, r.CommonDir, "remote", "get-url", "--all", "origin")
	if err != nil || actual != upstream {
		return "upstream_unverified"
	}
	listing, err := e.n.state.remoteFetches.run(ctx, upstream, func(ctx context.Context) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, taskworkspace.GitTimeout)
		defer cancel()
		cmd := e.workspaceGitCommand(ctx, r.CommonDir, "ls-remote", "--symref", "--", "origin", "HEAD", "refs/heads/*")
		var out managedworkspace.GitOutput
		cmd.Stdout = &out
		err := cmd.Run()
		if out.Overflowed() {
			return "", errors.New("upstream advertisement exceeds output limit")
		}
		return strings.TrimSpace(out.String()), err
	})
	if err != nil {
		return "upstream_unavailable"
	}
	branches := []string{r.ResolvedRef, "refs/heads/" + r.CurrentBranch}
	if upstreamRef, err := managedworkspace.ReadGit(ctx, r.Path, "rev-parse", "--symbolic-full-name", "@{upstream}"); err == nil {
		if branch, ok := strings.CutPrefix(upstreamRef, "refs/remotes/origin/"); ok {
			branches = append(branches, "refs/heads/"+branch)
		}
	}
	var fetch func(...string) (string, error)
	if allowFetch {
		fetch = func(args ...string) (string, error) {
			return e.sourceGit(ctx, upstream, taskworkspace.GitTimeout, r.CommonDir, args...)
		}
	}
	return managedworkspace.VerifyUpstreamHead(ctx, r.CommonDir, r.CurrentHead, listing, fetch, branches...)
}

// Account for filesystem blocks observed to become free across a successful
// removal. This is a net measurement, including concurrent filesystem activity.
func measureWorkspaceRemoval(path string, cleanup *taskworkspace.CleanupResult) func() *int64 {
	parent := filepath.Dir(path)
	before, ok := workspaceFreeBytes(parent)
	return func() *int64 {
		released := storageFreedBytes(parent, before, ok)
		if released == nil {
			cleanup.ReleasedBytes = nil
		} else if cleanup.ReleasedBytes != nil {
			*cleanup.ReleasedBytes += *released
		}
		return released
	}
}
