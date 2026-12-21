package managedworkspace

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestStorageReclaimRecoveryKeepsTheConfirmedSelection(t *testing.T) {
	ctx := t.Context()
	var receipt taskworkspace.Record
	var selected []repositorywire.StorageTarget
	var confirmed, recovered int
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, payload any) (any, error) {
		req := payload.(taskworkspace.Request)
		switch method {
		case taskworkspace.MethodPrefix + "prepare":
			receipt = readyReceipt(req)
		case taskworkspace.MethodPrefix + taskworkspace.ReclaimSelectedMethod:
			if !slices.Equal(req.Reclaim.Targets, selected) || len(req.Reclaim.Targets) != 1 ||
				req.Reclaim.ReconcileLaunches == req.Reclaim.Abort {
				t.Fatalf("reclaim widened the selection: %+v", req.Reclaim)
			}
			if !req.Reclaim.Abort {
				confirmed++
				return nil, context.DeadlineExceeded
			}
			recovered++
			receipt.ReclaimAttempt = req.Reclaim.Attempt
			receipt.Error = taskworkspace.Failure("reclaim_cancelled", taskworkspace.ReclaimSelectedMethod, req.OperationID, "", "")
		default:
			t.Fatalf("a selected claim called %s", method)
		}
		return receipt, nil
	})
	ready := prepareReclaimFixture(t, c)
	now := time.Now().UTC().Truncate(time.Microsecond)
	setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, now.Add(time.Minute))
	if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
		t.Fatal(err)
	}
	setReclaimClosed(t, st, true, now)
	task, err := st.WorkspaceStorageTask(ctx, testTodoID, ready.OperationID)
	record, _, closedAt, reopenEpoch, _ := task.Snapshot()
	if err != nil || record == nil {
		t.Fatalf("receipt task: %+v %v", task, err)
	}
	selected = []repositorywire.StorageTarget{{ResourceID: repositorywire.StorageResourceID(taskworkspace.Hash("one")),
		Kind: repositorywire.StorageManagedWorktree, RepoID: "api", PhysicalIdentity: "dir-id", ExpectedVersion: "v1"}}
	window, err := c.storageReclaimWindow(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	claimed, _, err := st.ClaimSelectedWorkspaceReclaim(ctx, taskworkspace.NewReclaimCandidate(*record, closedAt), window, selected, reopenEpoch, now)
	if err != nil || claimed.ReclaimClaim == nil || claimed.ReclaimClaim.Attempt >= 0 {
		t.Fatalf("selected claim had an automatic attempt: %+v %v", claimed, err)
	}
	if reply, err := c.finishSelectedStorage(ctx, st, taskworkspace.NewReclaimCandidate(*claimed, now), nil, false); err != nil ||
		reply.Error == nil || reply.Error.Code != "operation_unknown" {
		t.Fatalf("lost acknowledgement: %+v %v", reply, err)
	}
	c.ReclaimClosed(ctx, now.Add(time.Minute))
	if confirmed != 1 || recovered != 0 {
		t.Fatalf("the still-active claim was reconciled early: %d %d", confirmed, recovered)
	}
	c.ReclaimClosed(ctx, now.Add(3*time.Minute))
	final, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || final.ReclaimClaim != nil || final.State != "ready" || recovered != 1 ||
		final.LastSelection == nil || !final.LastSelection.ClosedAt.Equal(now) || !slices.Equal(final.Uses, []string{"launch_old"}) {
		t.Fatalf("selected claim was not settled: %+v %v", final, err)
	}
}
