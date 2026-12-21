//go:build linux || darwin

package local

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type reclaimHost struct{ testHost }

func (reclaimHost) Refresh(context.Context) error                     { return nil }
func (reclaimHost) RuntimeSessions() []proto.Session                  { return nil }
func (reclaimHost) ProcessBusy(context.Context, string) (bool, error) { return false, nil }

func TestReclaimExternallyRemovedCheckout(t *testing.T) {
	for _, mode := range []string{"unregistered", "prunable", "locked"} {
		t.Run(mode, func(t *testing.T) {
			home := workspaceTemp(t)
			s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
			s.host = reclaimHost{}
			repo := initLocalTestRepo(t, "trunk")
			ready, req := executeLocalPrepare(t, t.Context(), s, repo)
			if ready.State != "ready" {
				t.Fatalf("prepare: %+v", ready.Error)
			}
			r := ready.Repositories[0]
			if mode == "locked" {
				workspaceGit(t, repo, "worktree", "lock", r.Path)
			}
			if mode == "unregistered" {
				workspaceGit(t, repo, "worktree", "remove", r.Path)
			} else if err := os.RemoveAll(r.Path); err != nil {
				t.Fatal(err)
			}
			req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 1}
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			out, err := s.Execute(t.Context(), taskworkspace.ReclaimMethod, raw, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := out.(taskworkspace.Record)
			if mode == "locked" {
				if got.Error == nil || got.Repositories[0].Removed {
					t.Fatalf("accepted locked registration: %+v", got)
				}
				return
			}
			if got.Error != nil || got.State != "removed" || !got.Repositories[0].Removed || got.Cleanup == nil || !got.Cleanup.Removed || got.Cleanup.ReleasedBytes != nil {
				t.Fatalf("reconciliation: state=%s error=%+v cleanup=%+v", got.State, got.Error, got.Cleanup)
			}
			workspaceGit(t, repo, "rev-parse", "--verify", "refs/heads/"+r.TaskBranch)
		})
	}
}

func TestReclaimMissingAndDirtySiblingLeavesReceiptReady(t *testing.T) {
	home := workspaceTemp(t)
	s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
	s.host = reclaimHost{}
	plan := workspacePlan(t, home, repository.LayoutContainer, workspaceRemote(t, "main"), workspaceRemote(t, "main"))
	req := taskworkspace.Request{WorkspaceID: "ws_siblings", OperationID: "op_siblings", Plan: plan}
	call := func(method string) taskworkspace.Record {
		t.Helper()
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		out, err := s.Execute(t.Context(), method, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out.(taskworkspace.Record)
	}
	ready := call("prepare")
	if ready.State != "ready" || len(ready.Repositories) != 2 {
		t.Fatalf("prepare: %+v", ready.Error)
	}
	missing, dirty := ready.Repositories[0], ready.Repositories[1]
	workspaceGit(t, missing.CommonDir, "worktree", "remove", missing.Path)
	if err := os.WriteFile(filepath.Join(dirty.Path, "local-edit"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 1}
	for range 2 {
		// Replaying the same attempt reads the persisted receipt.
		got := call(taskworkspace.ReclaimMethod)
		if got.Error == nil || got.Error.Code != "worktree_dirty" || got.Error.RepoID != dirty.RepoID ||
			got.State != "ready" || got.Cleanup != nil || got.Repositories[0].Removed {
			t.Fatalf("unsafe partial cleanup: state=%s error=%+v cleanup=%+v", got.State, got.Error, got.Cleanup)
		}
	}
}
