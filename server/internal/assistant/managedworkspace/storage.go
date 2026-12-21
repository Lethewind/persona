package managedworkspace

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/wireids"
)

type workspaceStorageStore interface {
	reclaimStore
	WorkspaceStorageTask(context.Context, string, string) (taskworkspace.StorageTask, error)
	ClaimSelectedWorkspaceReclaim(context.Context, taskworkspace.ReclaimCandidate, taskworkspace.ReclaimWindow,
		[]repositorywire.StorageTarget, int64, time.Time) (*taskworkspace.Record, []taskworkspace.MergeProof, error)
}

func (c Component) storageNodeReachable(ctx context.Context, machine string) bool {
	d, ok := c.host.Device(ctx, machine)
	return ok && (d.Reachable || d.Online)
}

func (c Component) storageReclaimWindow(ctx context.Context, now time.Time) (taskworkspace.ReclaimWindow, error) {
	saved, err := c.retentionSetting(ctx, time.Time{})
	if err != nil {
		return taskworkspace.ReclaimWindow{}, err
	}
	grace, _ := c.effectiveRetention(ctx, saved).Grace()
	return taskworkspace.ReclaimWindow{Setting: saved, Cutoff: now.Add(-grace)}, nil
}

func (c Component) storageEligibility(r *taskworkspace.Record, closedAt time.Time, machine string, kind repositorywire.StorageResourceKind, window taskworkspace.ReclaimWindow) string {
	if r == nil || r.Plan.Source.MachineID != machine || r.Plan.Source.Manager != c.host.ManagerIdentity() ||
		r.NodeOperationID != "" && r.NodeOperationID != r.OperationID {
		return "unknown_ownership"
	}
	if closedAt.IsZero() {
		return "task_open"
	}
	if closedAt.After(window.Cutoff) {
		return "retention_pending"
	}
	if !r.OnlyLaunchUses() || c.host.TaskStartOnWay(r.Plan.Source.TodoID) {
		return "worktree_in_use"
	}
	if r.ReclaimClaim != nil || r.State == "cleaning" {
		return "operation_busy"
	}
	if kind == repositorywire.StoragePrivateStore {
		if r.State != "removed" {
			return "workspace_retained"
		}
		return ""
	}
	switch r.State {
	case "ready", "cancelled", "failed":
		return ""
	default:
		return "not_ready"
	}
}

type storageOperation struct{ task, operation string }

func (c Component) storageInventory(ctx context.Context, mirrors storageMirrors, machine string,
	mirrorAction repositorywire.RepoMirrorRemovalOutcome, key *storagePreviewKey) proto.MachineGitStorageReport {
	ctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	report := proto.MachineGitStorageReport{
		ManagedWorktrees: []repositorywire.StorageResource{}, ObjectStores: []repositorywire.StorageResource{},
		RepoMirrors: []repositorywire.StorageResource{},
	}
	if c.storageNodeReachable(ctx, machine) {
		nodeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := c.host.Call(nodeCtx, machine, proto.MethodMachineGitStorage, struct{}{}, &report); err != nil {
			report.Unavailable = storageCallFailure(err)
		}
		cancel()
	} else {
		report.Unavailable = "node_unavailable"
	}
	report.MachineID = wireids.MachineID(machine)
	report.Partial = report.Partial || report.Unavailable != ""
	mirrors.StorageInventory(ctx, &report)
	now := time.Now()
	expires := now.Add(10 * time.Minute)
	for i := range report.RepoMirrors {
		item := &report.RepoMirrors[i]
		item.CanReclaim = item.SkipReason == "" && item.ExpectedVersion != "" && report.Unavailable == ""
		if item.CanReclaim && key != nil {
			p := storagePreview{
				Target: item.StorageTarget, Machine: machine, Expires: expires,
				EstimatedBytes: item.EstimatedBytes, SizePartial: item.SizePartial, MirrorAction: mirrorAction,
			}
			if item.MirrorConfig != nil {
				p.MirrorUpdatedAt = item.MirrorConfig.UpdatedAt
			}
			item.MirrorAction = mirrorAction
			item.PreviewToken = key.sign(p)
		}
	}

	groups := map[storageOperation][]*repositorywire.StorageResource{}
	var order []storageOperation
	for _, items := range [][]repositorywire.StorageResource{report.ManagedWorktrees, report.ObjectStores} {
		for i := range items {
			item := &items[i]
			if item.Kind == repositorywire.StorageSharedStore {
				item.CanReclaim = item.SkipReason == "" && item.ExpectedVersion != "" && report.Unavailable == ""
				if item.CanReclaim && key != nil {
					item.PreviewToken = key.sign(storagePreview{
						Target: item.StorageTarget, Machine: machine, Expires: expires,
						EstimatedBytes: item.EstimatedBytes, SizePartial: item.SizePartial,
					})
				}
			}
			if item.OperationID != "" {
				group := storageOperation{item.TaskID.String(), string(item.OperationID)}
				if len(groups[group]) == 0 {
					order = append(order, group)
				}
				groups[group] = append(groups[group], item)
			}
		}
	}
	if len(order) == 0 {
		return report
	}
	st, ok := c.host.Store().(workspaceStorageStore)
	window, err := c.storageReclaimWindow(ctx, now)
	for _, group := range order {
		items := groups[group]
		switch {
		case ctx.Err() != nil:
			report.Partial = true
			setStorageSkips(items, "scan_budget")
		case !ok || err != nil:
			report.Partial = true
			setStorageSkips(items, "store_unavailable")
		default:
			if c.previewWorkspaceStorage(ctx, st, machine, group, items, window, expires, key) {
				report.Partial = true
			}
		}
	}
	return report
}

func setStorageSkips(items []*repositorywire.StorageResource, reason string) {
	for _, item := range items {
		if item.SkipReason == "" {
			item.SkipReason = reason
		}
	}
}

func (c Component) previewWorkspaceStorage(ctx context.Context, st workspaceStorageStore, machine string, group storageOperation,
	items []*repositorywire.StorageResource, window taskworkspace.ReclaimWindow, expires time.Time, key *storagePreviewKey) (partial bool) {
	task, err := st.WorkspaceStorageTask(ctx, group.task, group.operation)
	if err != nil {
		setStorageSkips(items, "store_unavailable")
		return true
	}
	record, title, closedAt, reopenEpoch, merges := task.Snapshot()
	var targets []repositorywire.StorageTarget
	for _, item := range items {
		reason := c.storageEligibility(record, closedAt, machine, item.Kind, window)
		if record != nil && reason != "unknown_ownership" {
			item.TaskTitle, item.TaskClosedAt, item.TaskStatus = title, closedAt, repositorywire.StorageTaskClosed
			if closedAt.IsZero() {
				item.TaskStatus = repositorywire.StorageTaskOpen
			}
		}
		if item.SkipReason == "" {
			item.SkipReason = reason
		}
		if item.SkipReason == "" {
			targets = append(targets, item.StorageTarget)
		}
	}
	if len(targets) == 0 {
		return false
	}
	req := record.Request()
	req.Reclaim = &taskworkspace.ReclaimRequest{Targets: targets, Merges: merges, ReconcileLaunches: true}
	callCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	reply, err := c.call(callCtx, taskworkspace.ReclaimPreviewMethod, req)
	if err != nil || !sameStorageWorkspace(*record, reply) {
		reason := storageCallFailure(err)
		if reply.Error != nil {
			reason = reply.Error.Code
		}
		setStorageSkips(items, reason)
		return true
	}
	for _, item := range items {
		if item.SkipReason != "" {
			continue
		}
		i := slices.IndexFunc(reply.StoragePreview, func(seen repositorywire.StorageResource) bool { return seen.ResourceID == item.ResourceID })
		if i < 0 {
			item.SkipReason = "inspection_failed"
			partial = true
			continue
		}
		seen := reply.StoragePreview[i]
		if seen.SkipReason != "" {
			item.SkipReason = seen.SkipReason
			partial = partial || seen.SkipReason == "scan_budget"
			continue
		}
		if seen.ExpectedVersion == "" || seen.PhysicalIdentity == "" {
			item.SkipReason = "inspection_failed"
			partial = true
			continue
		}
		// The estimate and the eligibility check must describe the same resource.
		if item.PhysicalIdentity != seen.PhysicalIdentity || item.ExpectedHead != seen.ExpectedHead ||
			item.ExpectedVersion != "" && item.ExpectedVersion != seen.ExpectedVersion {
			item.SkipReason = "resource_changed"
			partial = true
			continue
		}
		item.StorageTarget, item.CanReclaim = seen.StorageTarget, true
		if key != nil {
			item.PreviewToken = key.sign(storagePreview{
				Target: item.StorageTarget, Machine: machine, Expires: expires,
				EstimatedBytes: item.EstimatedBytes, SizePartial: item.SizePartial,
				TaskID: group.task, OperationID: group.operation, Revision: record.Revision,
				ClosedAt: closedAt, ReopenEpoch: reopenEpoch,
			})
		}
	}
	return partial
}

func sameStorageWorkspace(r, reply taskworkspace.Record) bool {
	return reply.OperationID == r.OperationID && reply.NodeOperationID == r.OperationID &&
		reply.WorkspaceID == r.WorkspaceID && reply.InputDigest == r.InputDigest && reply.Plan.Digest == r.Plan.Digest
}

func storageCallFailure(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "scan_budget"
	}
	if err != nil && strings.Contains(err.Error(), "unknown method") {
		return "unsupported"
	}
	return "operation_unknown"
}
