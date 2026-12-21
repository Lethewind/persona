//go:build !node_shard || node_session

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type workspaceReplacementHost struct {
	bareHost
	agents []host.Agent
	err    error
}

func (h *workspaceReplacementHost) Snapshot(context.Context) (*host.Layout, error) {
	return &host.Layout{Agents: slices.Clone(h.agents)}, h.err
}

func TestBackendWorkspaceReplacementInspection(t *testing.T) {
	t.Run("Git checkout", func(t *testing.T) {
		home := workspaceTemp(t)
		engine := &workspaceReplacementHost{bareHost: bareHost{kind: host.Herdr}}
		n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), hosts: host.NewRegistry(engine)}
		req := taskworkspace.Request{
			WorkspaceID: "ws_replacement",
			OperationID: "op_original",
			Plan:        workspacePlan(t, home, repository.LayoutContainer, workspaceRemote(t, "main")),
		}
		ready := workspaceCall(t, n, "prepare", req)
		if ready.State != "ready" || ready.Error != nil || len(ready.Repositories) != 1 {
			t.Fatalf("prepare: %+v", ready)
		}
		checkout := ready.Repositories[0].Path
		if got := workspaceCall(t, n, "inspect", req); got.Error != nil || got.IdleChecked {
			t.Fatalf("ordinary inspect returned idle attestation: %+v", got)
		}
		req.CheckIdle = true
		if got := workspaceCall(t, n, "inspect", req); got.Error != nil || !got.IdleChecked || len(got.Repositories) != 1 || got.Repositories[0].Dirty {
			t.Fatalf("clean checkout did not pass inspection: %+v", got)
		}
		// An Agent started outside the backend launch flow can still own a
		// directory inside the workspace without a journaled use or launch.
		engine.agents = []host.Agent{{
			Agent: "claude", Cwd: home, ForegroundCwd: checkout, AgentStatus: proto.StatusWorking,
			AgentSession: &host.AgentSession{Kind: "id", Value: "agent_example"},
		}}
		if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.Error.Code != "worktree_in_use" || got.IdleChecked {
			t.Fatalf("inspection accepted an Agent with a live foreground process in the checkout: %+v", got)
		}
		engine.agents = nil
		if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.Error.Code != "worktree_in_use" || got.IdleChecked {
			t.Fatalf("inspection accepted a checkout with a cached live owner: %+v", got)
		}
		n.mu.Lock()
		n.agents = nil
		n.mu.Unlock()
		engine.err = errors.New("inventory unavailable")
		if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.IdleChecked {
			t.Fatalf("inspection accepted unavailable host inventory: %+v", got)
		}
		engine.err = nil

		outside := filepath.Join(req.Plan.RootPath, "workspace-notes.txt")
		if err := os.WriteFile(outside, []byte("Keep the workspace notes."), 0600); err != nil {
			t.Fatal(err)
		}
		if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.Error.Code != "worktree_dirty" || got.IdleChecked {
			t.Fatalf("inspection accepted user files outside the Git checkout: %+v", got)
		}
		if data, err := os.ReadFile(outside); err != nil || string(data) != "Keep the workspace notes." {
			t.Fatalf("inspection changed workspace notes: %q, %v", data, err)
		}
		if err := os.Remove(outside); err != nil {
			t.Fatal(err)
		}

		path := filepath.Join(checkout, "notes.txt")
		if err := os.WriteFile(path, []byte("Keep this work."), 0600); err != nil {
			t.Fatal(err)
		}
		if got := workspaceCall(t, n, "inspect", req); len(got.Repositories) != 1 || !got.Repositories[0].Dirty {
			t.Fatalf("inspection did not report a dirty checkout: %+v", got)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "Keep this work." {
			t.Fatalf("inspection changed user work: %q, %v", data, err)
		}
	})

	t.Run("folder-only checkout", func(t *testing.T) {
		home := workspaceTemp(t)
		engine := &workspaceReplacementHost{bareHost: bareHost{kind: host.Herdr}}
		n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), hosts: host.NewRegistry(engine)}
		req := taskworkspace.Request{
			WorkspaceID: "ws_replacement",
			OperationID: "op_original",
			Plan:        workspacePlan(t, home, repository.LayoutContainer),
		}
		if got := workspaceCall(t, n, "prepare", req); got.State != "ready" || got.Error != nil {
			t.Fatalf("prepare: %+v", got)
		}
		req.CheckIdle = true
		if got := workspaceCall(t, n, "inspect", req); got.Error != nil || !got.IdleChecked {
			t.Fatalf("empty workspace did not pass inspection: %+v", got)
		}
		path := filepath.Join(req.Plan.RootPath, "notes.txt")
		if err := os.WriteFile(path, []byte("Keep these notes."), 0600); err != nil {
			t.Fatal(err)
		}
		if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.Error.Code != "worktree_dirty" || got.IdleChecked {
			t.Fatalf("inspection accepted a folder with user files: %+v", got)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "Keep these notes." {
			t.Fatalf("inspection changed user work: %q, %v", data, err)
		}

		req.CheckIdle = false
		if got := workspaceCall(t, n, "cancel", req); got.State != "cancelled" || got.Error != nil {
			t.Fatalf("cancel: %+v", got)
		}
		if err := os.Rename(req.Plan.RootPath, req.Plan.RootPath+"-moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(req.Plan.RootPath, 0700); err != nil {
			t.Fatal(err)
		}
		if got := workspaceCall(t, n, "inspect", req); got.State != "cancelled" || got.Error != nil || got.IdleChecked {
			t.Fatalf("ordinary inspect changed behavior for cancelled receipt: %+v", got)
		}
		req.CheckIdle = true
		if got := workspaceCall(t, n, "inspect", req); got.Error == nil || got.Error.Code != "identity_mismatch" || got.IdleChecked {
			t.Fatalf("inspection accepted a replaced root: %+v", got)
		}
	})
}
