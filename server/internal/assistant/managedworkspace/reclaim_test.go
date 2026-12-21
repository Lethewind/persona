package managedworkspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestReclaimRetentionStartsAtActivation(t *testing.T) {
	ctx := t.Context()
	var receipt taskworkspace.Record
	var removed int
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		req := params.(taskworkspace.Request)
		switch method {
		case "task.workspace.prepare":
			receipt = readyReceipt(req)
		case "task.workspace.inspect":
		case "task.workspace.reclaim":
			removed++
			receipt.ReclaimAttempt = req.Reclaim.Attempt
			receipt.State = "removed"
			receipt.Cleanup = &taskworkspace.CleanupResult{Removed: true}
		default:
			t.Fatalf("unexpected Node call %s", method)
		}
		return receipt, nil
	})
	prepareReclaimFixture(t, c)
	now := time.Now().UTC().Truncate(time.Microsecond)
	setReclaimClosed(t, st, true, now.Add(-8*24*time.Hour))
	if got := c.Retention(ctx); got != "24h" {
		t.Fatalf("unset retention = %s", got)
	}
	c.ReclaimClosed(ctx, now)
	c.ReclaimClosed(ctx, now.Add(48*time.Hour))
	if removed != 0 {
		t.Fatal("the default backfilled a pre-upgrade closure")
	}
	setReclaimClosed(t, st, false, now.Add(time.Minute))
	closed := now.Add(2 * time.Minute)
	setReclaimClosed(t, st, true, closed)
	host := c.host.(workspaceTestHost)
	host.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{ClosedWorktreeTTLHours: new(0)}})
	c.ReclaimClosed(ctx, closed.Add(8*24*time.Hour))
	if got := c.Retention(ctx); got != "off" || removed != 0 {
		t.Fatalf("legacy zero: retention %s, removals %d", got, removed)
	}
	host.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{ClosedWorktreeTTLHours: new(37)}})
	c.ReclaimClosed(ctx, closed.Add(36*time.Hour))
	if got := c.Retention(ctx); got != "37h" || removed != 0 {
		t.Fatalf("legacy hours: retention %s, removals %d", got, removed)
	}
	host.SetHello(assistantwire.Hello{})
	c.ReclaimClosed(ctx, closed.Add(24*time.Hour-time.Microsecond))
	if removed != 0 {
		t.Fatal("the grace period ended early")
	}
	c.ReclaimClosed(ctx, closed.Add(24*time.Hour))
	if removed != 1 {
		t.Fatalf("removals after 24 hours = %d", removed)
	}
}

func TestReclaimClosureIsFencedAcrossNodeCall(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	var receipt taskworkspace.Record
	var st *repositorystore.Store
	var calls int
	var reopenDuringInspection bool
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		req := params.(taskworkspace.Request)
		switch method {
		case "task.workspace.prepare":
			receipt = readyReceipt(req)
		case "task.workspace.inspect":
			if reopenDuringInspection {
				setReclaimClosed(t, st, false, now.Add(time.Microsecond))
				setReclaimClosed(t, st, true, now.Add(2*time.Microsecond))
				reopenDuringInspection = false
			}
		case "task.workspace.reclaim":
			calls++
			if _, err := st.UpdateTodo(ctx, testTodoID, nil, nil, new(false), now.Add(time.Minute)); !errors.Is(err, db.ErrTodoStateConflict) {
				t.Fatalf("reopen during claim: %v", err)
			}
			if calls == 1 {
				return nil, context.DeadlineExceeded
			}
			if !req.Reclaim.Abort || req.Reclaim.Attempt != receipt.ReclaimAttempt {
				t.Fatalf("unexpected retry after switching off: %+v", req.Reclaim)
			}
			receipt.Error = taskworkspace.Failure("reclaim_cancelled", "reclaim", req.OperationID, "", "")
		default:
			t.Fatalf("unexpected Node call %s", method)
		}
		return receipt, nil
	})
	ready := prepareReclaimFixture(t, c)
	setReclaimRetention(t, c, st, "immediate", now.Add(-time.Minute))
	setReclaimClosed(t, st, true, now)
	reopenDuringInspection = true
	c.ReclaimClosed(ctx, now.Add(time.Second))
	if calls != 0 {
		t.Fatal("a new completion during inspection let the stale pass claim the workspace")
	}
	c.ReclaimClosed(ctx, now.Add(time.Second))
	pending, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || pending.State != "cleaning" || pending.ReclaimClaim == nil || pending.ReclaimError == nil || pending.ReclaimError.Code != "operation_unknown" {
		t.Fatalf("timed out reclaim: %+v %v", pending, err)
	}
	receipt.ReclaimAttempt = pending.ReclaimClaim.Attempt
	setReclaimRetention(t, c, st, "off", now.Add(time.Second))
	c.ReclaimClosed(ctx, now.Add(time.Second))
	kept, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || kept.State != "ready" || kept.ReclaimClaim != nil || kept.ReclaimError == nil || kept.ReclaimError.Code != "reclaim_cancelled" {
		t.Fatalf("aborted reclaim: %+v %v", kept, err)
	}
	setReclaimClosed(t, st, false, now.Add(time.Minute))
}

func TestReclaimRequiresNodeCapability(t *testing.T) {
	ctx := t.Context()
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		if method != "task.workspace.prepare" {
			t.Fatalf("unexpected preparation call %s", method)
		}
		return readyReceipt(params.(taskworkspace.Request)), nil
	})
	ready := prepareReclaimFixture(t, c)
	host := c.host.(workspaceTestHost)
	host.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != "task.workspace.capabilities" {
			t.Fatalf("old Node was asked to handle %s", method)
		}
		return taskworkspace.Capabilities{Capability: taskworkspace.Capability}, nil
	})
	now := time.Now().UTC()
	setReclaimRetention(t, c, st, "immediate", now.Add(-time.Minute))
	setReclaimClosed(t, st, true, now)
	c.ReclaimClosed(ctx, now.Add(time.Second))
	kept, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || kept.State != "ready" || kept.ReclaimClaim != nil || kept.ReclaimError == nil || kept.ReclaimError.Code != "unsupported" {
		t.Fatalf("old Node retention: %+v %v", kept, err)
	}
}

func prepareReclaimFixture(t *testing.T, c Component) *taskworkspace.Record {
	t.Helper()
	ready, err := c.PrepareIntent(t.Context(), testTodoID, NewNamingRequest("op_reclaim", "box", repositorywire.LayoutContainer, []string{}, nil))
	if err != nil || ready.State != "ready" {
		t.Fatalf("prepare: %+v %v", ready, err)
	}
	return ready
}

func setReclaimRetention(t *testing.T, c Component, st *repositorystore.Store, value taskworkspace.Retention, now time.Time) {
	t.Helper()
	saved, err := c.RetentionEdit(t.Context(), st, value, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), taskworkspace.RetentionSettingKey, saved); err != nil {
		t.Fatal(err)
	}
}

func setReclaimClosed(t *testing.T, st *repositorystore.Store, done bool, at time.Time) {
	t.Helper()
	if _, err := st.UpdateTodo(t.Context(), testTodoID, nil, nil, &done, at); err != nil {
		t.Fatal(err)
	}
}

type startingWorkspaceHost struct{ workspaceTestHost }

func (startingWorkspaceHost) TaskStartOnWay(id string) bool { return id == testTodoID }

func TestReclaimClosedPreservesLaunchDuringSkip(t *testing.T) {
	ctx := t.Context()
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		if method != "task.workspace.prepare" {
			t.Fatalf("unexpected call during skip: %s", method)
		}
		return readyReceipt(params.(taskworkspace.Request)), nil
	})
	ready := prepareReclaimFixture(t, c)
	if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, now.Add(-time.Hour))
	setReclaimClosed(t, st, true, now)
	check := func(reason string) {
		t.Helper()
		c.ReclaimClosed(ctx, now.Add(time.Minute))
		r, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || r == nil || r.ReclaimError == nil || r.ReclaimError.Code != reason ||
			r.ReclaimClaim != nil || r.ReclaimFailures != nil || len(r.Uses) != 1 || r.Uses[0] != "launch_old" {
			t.Fatalf("expected %s with the lease and retry budget intact: %+v %v", reason, r, err)
		}
	}
	host := c.host.(workspaceTestHost)
	host.SetDevices(assistantwire.Device{ID: "box"})
	check("node_unavailable")
	host.SetDevices(assistantwire.Device{ID: "box", Reachable: true})
	c = New(startingWorkspaceHost{host})
	check("worktree_in_use")
}
