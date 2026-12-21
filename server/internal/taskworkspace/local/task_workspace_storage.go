package local

import (
	"context"
	"slices"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

func storageReclaimReason(code string) string {
	switch code {
	case "worktree_dirty":
		return "dirty_files"
	case "worktree_ignored_files":
		return "ignored_files"
	case "worktree_unmerged":
		return "unpushed_commits"
	case "worktree_busy_process":
		return "busy_process"
	default:
		return code
	}
}

func (e *Executor) storageMember(target repository.StorageTarget) *taskworkspace.Instance {
	j := &e.journal
	for i := range j.Repositories {
		r := &j.Repositories[i]
		if r.RepoID != string(target.RepoID) {
			continue
		}
		switch target.Kind {
		case repository.StorageManagedWorktree:
			if target.ResourceID == CheckoutStorageTarget(&j.Record, r).ResourceID {
				return r
			}
		case repository.StoragePrivateStore:
			if j.State == "removed" && r.Removed && target.ResourceID == e.privateStorageItem(r).ResourceID {
				return r
			}
		}
	}
	return nil
}

func (e *Executor) storageReclaimProblem(ctx context.Context, req taskworkspace.ReclaimRequest) string {
	j := &e.journal
	if j.State == "removed" && (len(j.Uses) != 0 || j.Launch != nil) {
		return "worktree_in_use"
	}
	if err := taskworkspace.ValidateCleanup(j.Record); err != nil {
		return "identity_mismatch"
	}
	if problem := e.lockReclaimStores(ctx, req.Targets); problem != nil {
		return problem.Code
	}
	if j.State == "removed" {
		return ""
	}
	root := j.Plan.RootPath
	if code := e.ownershipProblem(root); code != "" {
		return code
	}
	if problem := e.inspectWorkspaceContainer(); problem != nil {
		return problem.Code
	}
	return e.checkReclaimLeases(ctx, req)
}

func (e *Executor) inspectCheckoutStorage(ctx context.Context, r *taskworkspace.Instance, revision int64) (repository.StorageTarget, string) {
	target := CheckoutStorageTarget(&e.journal.Record, r)
	if r.Removed || r.WorkspaceOrigin() == repository.WorkspaceOriginBorrowedLocal || !e.sameGitDir(r) {
		return target, "identity_mismatch"
	}
	if err := ctx.Err(); err != nil {
		return target, "scan_budget"
	}
	if problem := e.checkReclaimCheckout(ctx, r); problem != nil {
		return target, problem.Code
	}
	admin, err := managedworkspace.ReadGit(ctx, r.Path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return target, "inspection_failed"
	}
	target.PhysicalIdentity = storagePhysicalIdentity(r.Path)
	adminID := storagePhysicalIdentity(admin)
	if target.PhysicalIdentity == "" || adminID == "" {
		return target, "identity_mismatch"
	}
	target.ExpectedVersion = taskworkspace.Hash([]any{revision, e.journal.InputDigest, r.CommonDir, adminID, r.CurrentBranch})
	target.ExpectedHead = repository.CommitOID(r.CurrentHead)
	return target, ""
}

func (e *Executor) inspectEmptyWorkspaceStorage(revision int64) (repository.StorageTarget, string) {
	j := &e.journal
	target := emptyWorkspaceStorageTarget(j)
	if !receiptHasEmptyCheckoutLayout(j) || !e.owned(j.Plan.RootPath) {
		return target, "identity_mismatch"
	}
	if p := e.inspectWorkspaceContainer(); p != nil {
		return target, p.Code
	}
	target.PhysicalIdentity = storagePhysicalIdentity(j.Plan.RootPath)
	target.ExpectedVersion = taskworkspace.Hash([]any{revision, j.InputDigest})
	return target, ""
}

func (e *Executor) previewStorageReclaim(ctx context.Context, req taskworkspace.ReclaimRequest) taskworkspace.Record {
	j := &e.journal
	problem := e.storageReclaimProblem(ctx, req)
	var items []repository.StorageResource
	for _, target := range req.Targets {
		item := repository.StorageResource{StorageTarget: target, SkipReason: problem}
		r := e.storageMember(target)
		if problem == "" && target.Kind == repository.StorageEmptyWorkspace && target.ResourceID == emptyWorkspaceStorageTarget(j).ResourceID {
			item.StorageTarget, item.SkipReason = e.inspectEmptyWorkspaceStorage(j.Revision)
		} else if r == nil && item.SkipReason == "" {
			item.SkipReason = "unknown_ownership"
		} else if problem == "" {
			switch target.Kind {
			case repository.StorageManagedWorktree:
				item.StorageTarget, item.SkipReason = e.inspectCheckoutStorage(ctx, r, j.Revision)
				if item.SkipReason == "" {
					item.SkipReason = e.proveReclaimHead(ctx, r, req.Merges, false)
				}
			case repository.StoragePrivateStore:
				if e.ownsPrivateStorage(r) {
					item = e.privateStorageItem(r)
					e.n.inspectStorageStore(ctx, &item)
				} else {
					item.SkipReason = "identity_mismatch"
				}
			}
		}
		if ctx.Err() != nil {
			item.SkipReason = "scan_budget"
		}
		item.SkipReason = storageReclaimReason(item.SkipReason)
		items = append(items, item)
	}
	result := j.Record
	result.StoragePreview = items
	return result
}

func (e *Executor) reclaimStorageSelection(ctx context.Context, req taskworkspace.ReclaimRequest) (taskworkspace.Record, error) {
	j := &e.journal
	if req.Attempt > j.ReclaimAttempt {
		// Persist progress in the existing receipt. If the caller lost the
		// acknowledgement, abort only settles this exact attempt.
		var previous []repository.StorageRemoval
		if j.StorageAttempt == req.Attempt {
			previous = j.StorageRemovals
		}
		j.StorageRemovals = nil
		revision := j.Revision
		j.StorageAttempt = req.Attempt
		if req.Abort && len(req.Targets) == 0 {
			j.StorageRemovals = previous
		}
		var problem string
		if !req.Abort {
			problem = e.storageReclaimProblem(ctx, req)
		}
		lastCheckoutRemoved := -1
		for _, target := range req.Targets {
			result := repository.StorageRemoval{ResourceID: target.ResourceID, Kind: target.Kind, SkipReason: problem}
			r := e.storageMember(target)
			switch {
			case req.Abort:
				result.SkipReason = "reclaim_cancelled"
				if i := slices.IndexFunc(previous, func(item repository.StorageRemoval) bool { return item.ResourceID == target.ResourceID }); i >= 0 && previous[i].Removed {
					result = previous[i]
				} else if r != nil && target.Kind == repository.StorageManagedWorktree && e.settleStorageCheckout(ctx, r) {
					result.Removed, result.SkipReason, result.ObjectStorePresence = true, "", repository.StoragePresent
				}
			case problem != "":
			case ctx.Err() != nil:
				result.SkipReason = "execution_budget"
			case target.Kind == repository.StorageEmptyWorkspace:
				current, code := e.inspectEmptyWorkspaceStorage(revision)
				if code == "" && target != current {
					code = "resource_changed"
				}
				if code == "" {
					e.settleReclaimLeases(req)
					if j.Cleanup == nil {
						j.Cleanup = &taskworkspace.CleanupResult{RetainedPaths: []string{}, ReleasedBytes: new(int64)}
					}
					if p, freed := e.finishReclaimRoot(); p != nil {
						code = p.Code
					} else {
						result.Removed, result.FreedBytes = true, freed
					}
				}
				result.SkipReason = code
			case r == nil:
				result.SkipReason = "unknown_ownership"
			case target.Kind == repository.StoragePrivateStore:
				if !e.ownsPrivateStorage(r) {
					result.SkipReason = "identity_mismatch"
					break
				}
				item := e.privateStorageItem(r)
				e.n.removeEmptyStorage(ctx, target, &item, &result)
				if result.Removed {
					j.Cleanup.RetainedPaths = slices.DeleteFunc(j.Cleanup.RetainedPaths, func(path string) bool { return path == item.Path })
				}
			case target.Kind == repository.StorageManagedWorktree:
				result.SkipReason = e.confirmStorageCheckout(ctx, target, r, revision, req)
				if result.SkipReason == "" {
					e.settleReclaimLeases(req)
					result.FreedBytes, result.Removed = e.removeReclaimCheckout(ctx, r)
					if result.Removed {
						result.ObjectStorePresence = repository.StoragePresent
						lastCheckoutRemoved = len(j.StorageRemovals)
					} else {
						result.SkipReason = "cleanup_failed"
					}
				}
			}
			result.SkipReason = storageReclaimReason(result.SkipReason)
			j.StorageRemovals = append(j.StorageRemovals, result)
			if j.InFlight {
				break // A surviving Git process still holds the inherited locks.
			}
			if result.Removed {
				if err := e.save(); err != nil {
					return taskworkspace.Record{}, err
				}
			}
		}
		j.ReclaimError = nil
		if lastCheckoutRemoved >= 0 && !slices.ContainsFunc(j.Repositories, func(r taskworkspace.Instance) bool { return !r.Removed }) {
			root := j.Plan.RootPath
			containerPresent := !StoragePathMissing(root)
			problem, freed := e.finishReclaimRoot()
			j.ReclaimError = problem
			if result := &j.StorageRemovals[lastCheckoutRemoved]; problem != nil {
				result.SkipReason = problem.Code
			} else if containerPresent {
				result.ContainerRemoved, result.ContainerFreedBytes = true, freed
			}
		}
		if j.ReclaimError == nil {
			for _, result := range j.StorageRemovals {
				if result.SkipReason != "" {
					j.ReclaimError = e.reclaimProblem(result.SkipReason, "", j.Plan.RootPath)
					break
				}
			}
		}
		if !j.InFlight {
			j.ReclaimAttempt = req.Attempt
		}
		if err := e.save(); err != nil {
			return taskworkspace.Record{}, err
		}
	}
	result := j.Record
	if j.StorageAttempt == req.Attempt {
		result.StorageRemovals = j.StorageRemovals
	}
	result.Error = j.ReclaimError
	return result, nil
}

func (e *Executor) confirmStorageCheckout(ctx context.Context, target repository.StorageTarget, r *taskworkspace.Instance, revision int64, req taskworkspace.ReclaimRequest) string {
	current, code := e.inspectCheckoutStorage(ctx, r, revision)
	if code != "" {
		return code
	}
	if current != target {
		return "resource_changed"
	}
	if code = e.proveReclaimHead(ctx, r, req.Merges, true); code != "" {
		return code
	}
	if code = e.checkReclaimLeases(ctx, req); code != "" {
		return code
	}
	current, code = e.inspectCheckoutStorage(ctx, r, revision)
	if code != "" {
		return code
	}
	if current != target {
		return "resource_changed"
	}
	if r.Input.Local != nil {
		return e.proveReclaimHead(ctx, r, req.Merges, false)
	}
	return ""
}

func (e *Executor) settleStorageCheckout(ctx context.Context, r *taskworkspace.Instance) bool {
	if r.Removed {
		return StoragePathMissing(r.Path)
	}
	j := &e.journal
	if j.Cleanup == nil || !e.sameGitDir(r) || !StoragePathMissing(r.Path) {
		return false
	}
	fields, err := managedworkspace.WorktreeList(ctx, r.CommonDir)
	if err != nil || managedworkspace.Listed(fields, r.Path) {
		return false
	}
	r.Removed = true
	j.Cleanup.ReleasedBytes = nil
	return true
}
