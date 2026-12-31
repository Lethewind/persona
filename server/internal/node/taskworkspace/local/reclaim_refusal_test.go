//go:build linux || darwin

package local

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// lateBusyHost sees a process in the workspace at one scan only. The scan before each removal comes after every check
// that reads Git, so a process can start in between.
type lateBusyHost struct {
	reclaimHost
	scans, busyAt int
}

func (h *lateBusyHost) ProcessBusy(context.Context, string) (bool, error) {
	h.scans++
	return h.scans == h.busyAt, nil
}

// A reclaim refused before anything was removed leaves the receipt as it was: a cleanup record on an intact workspace
// would refuse every later acquire, launch and resume.
func TestReclaimRefusedBeforeRemovalLeavesTheWorkspaceUsable(t *testing.T) {
	s, _, ready, req := reclaimLocalFixture(t)
	req.UseID = "launch_old"
	if got := reclaimCall(t, s, "acquire", req); got.Error != nil {
		t.Fatal(got.Error)
	}
	s.host = &lateBusyHost{busyAt: 3}
	req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 1, ReconcileLaunches: true}
	got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
	if got.Error == nil || got.Error.Code != "worktree_busy_process" || got.State != "ready" || StoragePathMissing(ready.Plan.RootPath) {
		t.Fatalf("expected a refusal that keeps the checkout: %+v", got)
	}
	if got.Cleanup != nil || got.Repositories[0].Removed {
		t.Errorf("the refusal published a cleanup: %+v", got.Cleanup)
	}

	again := req
	again.Reclaim = nil
	if got := reclaimCall(t, s, "acquire", again); got.Error != nil {
		t.Errorf("the intact workspace can no longer be acquired: %+v", got.Error)
	}

	req.Reclaim.Attempt = 2
	if got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req); got.Error != nil || got.State != "removed" || got.Cleanup == nil || !got.Cleanup.Removed {
		t.Fatalf("retry after the process ended: %+v", got)
	}
}

// Once a checkout is gone the record stays, whatever refuses the next one.
func TestReclaimRefusedAfterARemovalKeepsTheCleanupRecord(t *testing.T) {
	home := workspaceTemp(t)
	s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
	s.host = reclaimHost{}
	req := taskworkspace.Request{WorkspaceID: "ws_two", OperationID: "op_two",
		Plan: workspacePlan(t, home, repository.LayoutContainer, workspaceRemote(t, "main"), workspaceRemote(t, "main"))}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Execute(t.Context(), "prepare", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ready := out.(taskworkspace.Record); ready.Error != nil || ready.State != "ready" || len(ready.Repositories) != 2 {
		t.Fatalf("prepare: %+v", ready)
	}

	s.host = &lateBusyHost{busyAt: 4}
	req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 1, ReconcileLaunches: true}
	got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
	if got.Error == nil || got.Error.Code != "worktree_busy_process" || !got.Repositories[0].Removed || got.Repositories[1].Removed {
		t.Fatalf("expected the second checkout to be refused: error=%+v repositories=%+v", got.Error, got.Repositories)
	}
	if got.Cleanup == nil || got.Cleanup.Removed {
		t.Fatalf("a removed checkout needs its cleanup record: %+v", got.Cleanup)
	}

	req.Reclaim.Attempt = 2
	got = reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
	if got.Error != nil || got.State != "removed" || !got.Cleanup.Removed || len(got.Cleanup.RetainedPaths) != 2 {
		t.Fatalf("retry: error=%+v state=%s cleanup=%+v", got.Error, got.State, got.Cleanup)
	}
}
