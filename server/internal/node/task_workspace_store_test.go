//go:build !node_shard || node_session

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

func TestBackendWorkspaceSharesStoreAcrossConcurrentTasks(t *testing.T) {
	for _, separateNodes := range []bool{false, true} {
		name := "one Node"
		if separateNodes {
			name = "two Nodes on one machine"
		}
		t.Run(name, func(t *testing.T) {
			home, upstream := workspaceTemp(t), workspaceRemote(t, "trunk")
			dir := filepath.Join(home, ".persona")
			var fetches atomic.Int32
			countFetch := func(context.Context, string) error {
				fetches.Add(1)
				return nil
			}
			n := &Node{home: home, dir: dir, workspaceState: localws.MirrorState(nil, countFetch)}
			other := n
			if separateNodes {
				other = &Node{home: home, dir: dir, workspaceState: localws.MirrorState(nil, countFetch)}
			}
			nodes := []*Node{n, other}
			reqs := []taskworkspace.Request{
				sharedStoreRequest(t, home, upstream, "one", ""),
				sharedStoreRequest(t, home, upstream, "two", ""),
			}
			wantStore := filepath.Join(dir, "task-workspaces", "stores", "web.git")
			results := make([]taskworkspace.Record, len(reqs))
			start := make(chan struct{})
			var group sync.WaitGroup
			for i := range reqs {
				reqs[i].MirrorRepos = []string{"web"}
				group.Go(func() {
					<-start
					results[i] = workspaceCall(t, nodes[i], "prepare", reqs[i])
				})
			}
			close(start)
			group.Wait()
			if got := fetches.Load(); got != 1 {
				t.Fatalf("concurrent prepares refreshed the upstream %d times, want 1", got)
			}
			for i, result := range results {
				if result.State != "ready" || result.Error != nil || len(result.Repositories) != 1 {
					t.Fatalf("prepare %d failed: %+v", i, result)
				}
				r := result.Repositories[0]
				if r.CommonDir != wantStore || r.WorkspaceOrigin() != repository.WorkspaceOriginSharedStore {
					t.Fatalf("prepare %d did not use the shared store: %+v", i, r)
				}
				if got := strings.TrimSpace(workspaceGit(t, r.Path, "rev-parse", "--git-common-dir")); filepath.Clean(filepath.FromSlash(got)) != wantStore {
					t.Fatalf("Git common dir = %q, want %q", got, wantStore)
				}
				if got := strings.TrimSpace(workspaceGit(t, wantStore, "rev-parse", "refs/persona/base/"+reqs[i].OperationID)); got != r.ResolvedCommit {
					t.Fatalf("operation %d pinned %s, want %s", i, got, r.ResolvedCommit)
				}
			}
			if got := strings.TrimSpace(workspaceGit(t, wantStore, "config", "remote.origin.fetch")); got != "+refs/heads/*:refs/remotes/origin/*" {
				t.Fatalf("tracking refspec = %q", got)
			}
			if err := n.localWorkspace().GuardBackendDeletion(wantStore); err == nil {
				t.Fatal("generic workspace deletion could target the shared store")
			}
		})
	}
}

func TestBackendWorkspaceSharedStoreRejectsBranchConflictAndRetriesFrozenBase(t *testing.T) {
	home, upstream := workspaceTemp(t), workspaceRemote(t, "trunk")
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	const branch = "feat/shared-name"
	owner := sharedStoreRequest(t, home, upstream, "owner", branch)
	retry := sharedStoreRequest(t, home, upstream, "retry", branch)
	ready := workspaceCall(t, n, "prepare", owner)
	if ready.State != "ready" {
		t.Fatal(ready.Error)
	}
	first := ready.Repositories[0]
	conflict := workspaceCall(t, n, "prepare", retry)
	if conflict.Error == nil || conflict.Error.Code != "branch_conflict" || conflict.Repositories[0].ResolvedCommit != first.ResolvedCommit {
		t.Fatalf("occupied branch did not fail after pinning the base: %+v", conflict)
	}
	if head := strings.TrimSpace(workspaceGit(t, first.Path, "rev-parse", "HEAD")); head != first.ResolvedCommit {
		t.Fatalf("branch conflict changed the owner's HEAD to %s", head)
	}
	owner.DeleteBranch = true
	if removed := workspaceCall(t, n, "cleanup", owner); removed.State != "removed" || !removed.Repositories[0].BranchDeleted {
		t.Fatalf("cleanup did not release the branch: %+v", removed)
	}

	workspaceGit(t, upstream, "commit", "--allow-empty", "-m", "Advance upstream")
	next := sharedStoreRequest(t, home, upstream, "next", "")
	newer := workspaceCall(t, n, "prepare", next)
	if newer.State != "ready" || newer.Repositories[0].ResolvedCommit == first.ResolvedCommit {
		t.Fatalf("another task did not observe the new tip: %+v", newer)
	}
	n = &Node{home: home, dir: n.dir}
	if got := workspaceCall(t, n, "prepare", retry); got.State != "ready" || got.Repositories[0].ResolvedCommit != first.ResolvedCommit {
		t.Fatalf("retry selected a different baseline: %+v", got)
	}
	for req, want := range map[string]string{
		retry.OperationID: first.ResolvedCommit,
		next.OperationID:  newer.Repositories[0].ResolvedCommit,
	} {
		if got := strings.TrimSpace(workspaceGit(t, first.CommonDir, "rev-parse", "refs/persona/base/"+req)); got != want {
			t.Fatalf("operation %s pinned %s, want %s", req, got, want)
		}
	}
}

func TestBackendWorkspaceAdoptionPinsExistingCheckoutUnderNewOperation(t *testing.T) {
	home, upstream := workspaceTemp(t), workspaceRemote(t, "trunk")
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	req := sharedStoreRequest(t, home, upstream, "original", "")
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || ready.Error != nil {
		t.Fatal(ready.Error)
	}
	r := ready.Repositories[0]
	if cancelled := workspaceCall(t, n, "cancel", req); cancelled.State != "cancelled" {
		t.Fatal(cancelled)
	}
	workspaceGit(t, upstream, "commit", "--allow-empty", "-m", "Advance upstream")
	req.PreviousOperationID, req.OperationID = req.OperationID, "op_adopted"
	adopted := workspaceCall(t, n, "prepare", req)
	if adopted.State != "ready" || adopted.Error != nil || adopted.Repositories[0].Path != r.Path ||
		adopted.Repositories[0].ResolvedCommit != r.ResolvedCommit {
		t.Fatalf("adoption did not preserve the existing checkout: %+v", adopted)
	}
	for _, op := range []string{req.PreviousOperationID, req.OperationID} {
		if got := strings.TrimSpace(workspaceGit(t, r.CommonDir, "rev-parse", "refs/persona/base/"+op)); got != r.ResolvedCommit {
			t.Fatalf("operation %s pinned %s, want %s", op, got, r.ResolvedCommit)
		}
	}
}

func TestBackendWorkspaceMirrorFailureRecordsUpstreamSeed(t *testing.T) {
	home, upstream := workspaceTemp(t), workspaceRemote(t, "trunk")
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), workspaceState: localws.MirrorState(nil, func(context.Context, string) error { return errors.New("mirror unavailable") })}
	req := sharedStoreRequest(t, home, upstream, "fallback", "")
	req.MirrorRepos = []string{"web"}
	result := workspaceCall(t, n, "prepare", req)
	if result.State != "ready" || result.Error != nil || len(result.Repositories) != 1 {
		t.Fatalf("fallback failed: %+v", result)
	}
	r := result.Repositories[0]
	if r.SeedKind != repository.WorkspaceSeedUpstream || r.SeedSource != upstream ||
		r.WorkspaceOrigin() != repository.WorkspaceOriginSharedStore || r.ResolvedRef != "refs/heads/trunk" {
		t.Fatalf("unexpected fallback receipt: %+v", r)
	}
}

func TestBackendWorkspaceKeepsLegacyPrivateCommonDir(t *testing.T) {
	home, upstream := workspaceTemp(t), workspaceRemote(t, "trunk")
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	req := sharedStoreRequest(t, home, upstream, "legacy", "")
	receipt := seedLegacyWorkspace(t, n, req, nil)
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || ready.Error != nil {
		t.Fatalf("legacy preparation failed: %+v", ready)
	}
	_, journal := workspaceJournalAt(t, n, req.WorkspaceID)
	r := &journal.Repositories[0]
	// Older Nodes wrote neither seed provenance nor an explicit origin.
	r.SeedKind, r.SeedSource = "", ""
	if err := localws.WriteReceipt(receipt, &journal); err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(filepath.Dir(receipt), "git", taskworkspace.Hash("web")+".git")
	if r.CommonDir != common || r.Origin != "" || r.WorkspaceOrigin() != repository.WorkspaceOriginLegacyPrivate {
		t.Fatalf("unexpected legacy instance: %+v", r)
	}
	if base := strings.TrimSpace(workspaceGit(t, common, "rev-parse", "refs/persona/base")); base != r.ResolvedCommit {
		t.Fatalf("legacy base = %s, want %s", base, r.ResolvedCommit)
	}
	restarted := &Node{home: home, dir: n.dir}
	if inspected := workspaceCall(t, restarted, "inspect", req); inspected.Error != nil ||
		inspected.Repositories[0].CommonDir != common || inspected.Repositories[0].CurrentHead != r.ResolvedCommit {
		t.Fatalf("legacy inspect failed: %+v", inspected)
	}
	if removed := workspaceCall(t, restarted, "cleanup", req); removed.State != "removed" ||
		removed.Error != nil || !removed.Repositories[0].Removed || removed.Repositories[0].CommonDir != common {
		t.Fatalf("legacy cleanup failed: %+v", removed)
	}
	if _, err := os.Stat(common); err != nil {
		t.Fatal("legacy object store is missing after checkout removal", err)
	}
	if _, err := os.Stat(filepath.Join(n.dir, "task-workspaces", "stores")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("legacy receipt unexpectedly created a shared store", err)
	}
}

func TestBackendWorkspaceLeavesSharedTemporaryPacksAlone(t *testing.T) {
	home, upstream := workspaceTemp(t), workspaceRemote(t, "trunk")
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	active := sharedStoreRequest(t, home, upstream, "active", "")
	ready := workspaceCall(t, n, "prepare", active)
	if ready.State != "ready" {
		t.Fatal(ready.Error)
	}
	active.UseID = "use_active"
	if got := workspaceCall(t, n, "acquire", active); got.Error != nil {
		t.Fatal(got.Error)
	}
	pack := filepath.Join(ready.Repositories[0].CommonDir, "objects", "pack", "tmp_pack_active")
	if err := os.WriteFile(pack, []byte("receiving"), 0600); err != nil {
		t.Fatal(err)
	}
	next := sharedStoreRequest(t, home, upstream, "next", "")
	if got := workspaceCall(t, n, "prepare", next); got.State != "ready" {
		t.Fatal(got.Error)
	}
	if got := workspaceCall(t, n, "prepare", next); got.State != "ready" {
		t.Fatal(got.Error)
	}
	if got, err := os.ReadFile(pack); err != nil || string(got) != "receiving" {
		t.Fatalf("another task's pack changed: %q, %v", got, err)
	}
}
