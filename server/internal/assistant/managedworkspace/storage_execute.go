package managedworkspace

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (c Component) executeStorage(ctx context.Context, mirrors storageMirrors, machine string, previews []storagePreview) proto.StorageReclaimReport {
	ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	report := proto.StorageReclaimReport{MachineID: wireids.MachineID(machine), Items: make([]repositorywire.StorageRemoval, len(previews))}
	groups := map[storageOperation][]int{}
	for i, p := range previews {
		if p.OperationID != "" {
			group := storageOperation{p.TaskID, p.OperationID}
			groups[group] = append(groups[group], i)
		}
	}
	for i, p := range previews {
		if report.Items[i].ResourceID != "" {
			continue
		}
		switch {
		case ctx.Err() != nil:
			report.Items[i] = storageSkipped(p, "execution_budget")
		case !c.storageNodeReachable(ctx, machine):
			report.Items[i] = storageSkipped(p, "node_unavailable")
		case p.OperationID != "":
			ids := groups[storageOperation{p.TaskID, p.OperationID}]
			c.executeWorkspaceStorage(ctx, machine, previews, ids, report.Items)
		case p.Target.Kind == repositorywire.StorageSharedStore:
			callCtx, done := context.WithTimeout(ctx, 12*time.Second)
			var result repositorywire.StorageRemoval
			err := c.host.Call(callCtx, machine, repositorywire.MethodReclaimSharedStore, p.Target, &result)
			done()
			report.Items[i] = verifiedStorageResult(p, result, err)
		case p.Target.Kind == repositorywire.StorageRepoMirror:
			result := mirrors.RemoveStorageMirror(ctx, machine, p.Target, p.MirrorAction, p.MirrorUpdatedAt)
			report.Items[i] = verifiedStorageResult(p, result, nil)
		default:
			report.Items[i] = storageSkipped(p, "invalid_input")
		}
	}
	return report
}

func storageSkipped(p storagePreview, reason string) repositorywire.StorageRemoval {
	return repositorywire.StorageRemoval{
		ResourceID: p.Target.ResourceID, Kind: p.Target.Kind, EstimatedBytes: p.EstimatedBytes, SizePartial: p.SizePartial, SkipReason: reason,
	}
}

func verifiedStorageResult(p storagePreview, result repositorywire.StorageRemoval, err error) repositorywire.StorageRemoval {
	if err != nil || result.ResourceID != p.Target.ResourceID || result.Kind != p.Target.Kind {
		reason := storageCallFailure(err)
		if reason == "scan_budget" {
			reason = "operation_unknown"
		}
		return storageSkipped(p, reason)
	}
	result.EstimatedBytes, result.SizePartial = p.EstimatedBytes, p.SizePartial
	return result
}

func (c Component) executeWorkspaceStorage(ctx context.Context, machine string, previews []storagePreview, ids []int, out []repositorywire.StorageRemoval) {
	skip := func(reason string) {
		for _, i := range ids {
			if out[i].ResourceID == "" {
				out[i] = storageSkipped(previews[i], reason)
			}
		}
	}
	st, ok := c.host.Store().(workspaceStorageStore)
	if !ok {
		skip("store_unavailable")
		return
	}
	first := previews[ids[0]]
	task, err := st.WorkspaceStorageTask(ctx, first.TaskID, first.OperationID)
	if err != nil {
		skip("store_unavailable")
		return
	}
	now := time.Now()
	window, err := c.storageReclaimWindow(ctx, now)
	if err != nil {
		skip("store_unavailable")
		return
	}
	record, _, closedAt, reopenEpoch, _ := task.Snapshot()
	var targets []repositorywire.StorageTarget
	for _, i := range ids {
		p := previews[i]
		reason := c.storageEligibility(record, closedAt, machine, p.Target.Kind, window)
		if reason == "" && (p.Revision != record.Revision || p.ReopenEpoch != reopenEpoch || !p.ClosedAt.Equal(closedAt)) {
			reason = "resource_changed"
		}
		if reason != "" {
			out[i] = storageSkipped(p, reason)
		} else {
			targets = append(targets, p.Target)
		}
	}
	if len(targets) == 0 {
		return
	}
	candidate := taskworkspace.NewReclaimCandidate(*record, closedAt)
	claimed, merges, err := st.ClaimSelectedWorkspaceReclaim(ctx, candidate, window, targets, reopenEpoch, now)
	if err != nil {
		var problem *taskworkspace.Problem
		if errors.As(err, &problem) {
			skip(problem.Code)
		} else {
			skip("store_unavailable")
		}
		return
	}
	candidate = taskworkspace.NewReclaimCandidate(*claimed, closedAt)
	reply, err := c.finishSelectedStorage(ctx, st, candidate, merges, false)
	for _, i := range ids {
		if out[i].ResourceID != "" {
			continue
		}
		p := previews[i]
		at := slices.IndexFunc(reply.StorageRemovals, func(result repositorywire.StorageRemoval) bool { return result.ResourceID == p.Target.ResourceID })
		if at < 0 {
			reason := "operation_unknown"
			if reply.Error != nil {
				reason = reply.Error.Code
			}
			out[i] = storageSkipped(p, reason)
			continue
		}
		out[i] = verifiedStorageResult(p, reply.StorageRemovals[at], nil)
		if err != nil && out[i].SkipReason == "" {
			out[i].SkipReason = "persistence_failed"
		}
	}
}

func (c Component) finishSelectedStorage(ctx context.Context, st reclaimStore, candidate taskworkspace.ReclaimCandidate,
	merges []taskworkspace.MergeProof, abort bool) (taskworkspace.Record, error) {
	r, _ := candidate.Snapshot()
	req := r.Request()
	req.Reclaim = &taskworkspace.ReclaimRequest{
		Attempt: taskworkspace.ClaimAttempt(r), Targets: r.ReclaimClaim.Selected, Merges: merges, Abort: abort, ReconcileLaunches: !abort,
	}
	callCtx, cancel := context.WithTimeout(ctx, 33*time.Second)
	reply, err := c.call(callCtx, taskworkspace.ReclaimSelectedMethod, req)
	cancel()
	if !sameStorageWorkspace(r, reply) {
		reply = taskworkspace.Record{}
	}
	if reply.ReclaimAttempt != req.Reclaim.Attempt {
		reply.Error = taskworkspace.Failure("operation_unknown", taskworkspace.ReclaimSelectedMethod, r.OperationID, "", r.Plan.RootPath)
		if err != nil {
			c.host.Logf("workspace storage reclaim %s: %v", r.OperationID, err)
		}
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return reply, st.SaveWorkspaceReclaim(saveCtx, candidate, reply)
}
