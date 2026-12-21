//go:build unix && (!node_shard || node_session)

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

func TestBackendWorkspaceRemovesIncompleteBareAfterFailedFetch(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	req := taskworkspace.Request{WorkspaceID: "ws_partial", OperationID: "op_partial", Plan: workspacePlan(t, home,
		repository.LayoutContainer, workspaceRemote(t, "main"), workspaceRemote(t, "develop"))}
	seedLegacyWorkspace(t, n, req, nil)
	storage := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID))
	partial := filepath.Join(storage, "git", taskworkspace.Hash(req.Plan.Repositories[1].RepoID)+".git")
	outside := workspaceTemp(t)
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKSPACE_FETCH_PARTIAL", partial)
	t.Setenv("WORKSPACE_FETCH_OUTSIDE", outside)
	workspaceFetchShim(t, `
		if [ "$2" = "$WORKSPACE_FETCH_PARTIAL" ]; then
			printf 'partial pack' > "$2/objects/pack/incomplete"
			ln -s "$WORKSPACE_FETCH_OUTSIDE" "$2/objects/external"
			exit 128
		fi`)
	got := workspaceCall(t, n, "prepare", req)
	if got.Error == nil || got.Error.Code != "source_fetch_failed" || len(got.Repositories) != 2 ||
		got.Repositories[0].State != "ready" || got.Repositories[1].CommonDir != partial {
		t.Fatalf("prepare left an unexpected failure: %v", got.Error)
	}
	if _, err := os.Lstat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("incomplete private bare repository remains: %v", err)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "outside" {
		t.Fatal("cleanup changed the symlink target", err)
	}
	receipt, err := os.ReadFile(filepath.Join(storage, "receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	var journal workspaceJournal
	if err := json.Unmarshal(receipt, &journal); err != nil {
		t.Fatal(err)
	}
	if journal.State != "failed" || journal.Error == nil || journal.Error.Code != "source_fetch_failed" ||
		journal.Identities[partial] != "" || journal.Identities[got.Repositories[0].CommonDir] == "" {
		t.Fatal("receipt lost the failure or the ownership of the ready source")
	}
	first := got.Repositories[0]
	marker := filepath.Join(first.Path, "keep.txt")
	if err := os.WriteFile(marker, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKSPACE_FETCH_PARTIAL", "")
	retried := workspaceCall(t, n, "prepare", req)
	if retried.State != "ready" || retried.Repositories[0].ResolvedCommit != first.ResolvedCommit {
		t.Fatalf("retry failed: %v", retried.Error)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "ready" {
		t.Fatal("retry changed the ready worktree", err)
	}
}

func TestBackendWorkspaceFetchFailurePreservesPreexistingBare(t *testing.T) {
	for _, owned := range []bool{false, true} {
		name, code := "unowned", "path_conflict"
		if owned {
			name, code = "owned by a prior attempt", "source_fetch_failed"
		}
		t.Run(name, func(t *testing.T) {
			home := workspaceTemp(t)
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			req := taskworkspace.Request{WorkspaceID: "ws_existing", OperationID: "op_existing",
				Plan: workspacePlan(t, home, repository.LayoutRoot, workspaceRemote(t, "main"))}
			storage := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID))
			common := filepath.Join(storage, "git", taskworkspace.Hash("web")+".git")
			if err := os.MkdirAll(common, 0700); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(common, "keep.txt")
			if err := os.WriteFile(marker, []byte("existing"), 0600); err != nil {
				t.Fatal(err)
			}
			identities := make(map[string]string)
			if owned {
				id, err := localws.FileID(common)
				if err != nil {
					t.Fatal(err)
				}
				identities[common] = id
			}
			seedLegacyWorkspace(t, n, req, identities)
			unownedPack := filepath.Join(common, "objects", "pack", "tmp_pack_unowned")
			if !owned {
				writeFile(t, unownedPack, "unowned")
			}
			workspaceFetchShim(t, "exit 128")
			if got := workspaceCall(t, n, "prepare", req); got.Error == nil || got.Error.Code != code {
				t.Fatalf("prepare error = %v; want %s", got.Error, code)
			}
			if data, err := os.ReadFile(marker); err != nil || string(data) != "existing" {
				t.Fatal("cleanup changed the preexisting repository", err)
			}
			if !owned {
				assertWorkspaceFile(t, unownedPack, "unowned")
			}
		})
	}
}

func TestBackendWorkspaceReapsTemporaryPacksAfterFailedFetch(t *testing.T) {
	for _, tc := range []struct {
		name, exit, code string
		mirror           bool
	}{
		{name: "failure", exit: "exit 128", code: "source_fetch_failed"},
		{name: "mirror failure", exit: "exit 128", code: "source_fetch_failed", mirror: true},
		{name: "deadline", exit: "exec sleep 30", code: "source_fetch_timeout"},
		{name: "cancellation", exit: "exec sleep 30", code: "source_fetch_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, req, journal, receipt := workspaceWithPackedWorktree(t)
			r := journal.Repositories[0]
			// Retry a pending source with the existing object store still owned.
			journal.State = "preparing"
			journal.Repositories[0].State = "pending"
			journal.Repositories[0].ResolvedCommit = ""
			if err := localws.WriteReceipt(receipt, &journal); err != nil {
				t.Fatal(err)
			}
			if tc.mirror {
				req.MirrorRepos = []string{r.RepoID}
			}
			pack := filepath.Join(r.CommonDir, "objects", "pack")
			outside := filepath.Join(workspaceTemp(t), "keep.txt")
			writeFile(t, outside, "outside the repository")
			if err := os.Symlink(outside, filepath.Join(pack, "tmp_pack_evil")); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(workspaceTemp(t), "fetch-started")
			t.Setenv("WORKSPACE_FETCH_DESTINATION", r.CommonDir)
			t.Setenv("WORKSPACE_FETCH_MARKER", marker)
			workspaceFetchShim(t, `
				if [ "$2" = "$WORKSPACE_FETCH_DESTINATION" ]; then
					printf 'partial pack' > "$2/objects/pack/tmp_pack_receive"
					printf 'partial index' > "$2/objects/pack/tmp_idx_receive"
					: > "$WORKSPACE_FETCH_MARKER"
					`+tc.exit+`
				fi`)
			ctx, cancel := context.WithCancel(t.Context())
			if tc.name == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), 3*time.Second)
			}
			defer cancel()
			testCtx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			done := make(chan error, 1)
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				out, err := n.handle(ctx, "task.workspace.prepare", raw)
				if err == nil {
					err = out.(taskworkspace.Record).Error
				}
				done <- err
			}()
			waitFor(t, "fetch to create temporary packs", func() bool {
				_, err := os.Stat(marker)
				return err == nil
			})
			if tc.name == "cancellation" {
				cancel()
			}
			var problem *taskworkspace.Problem
			select {
			case <-testCtx.Done():
				t.Fatal(testCtx.Err())
			case err := <-done:
				if !errors.As(err, &problem) || problem == nil || problem.Code != tc.code {
					t.Fatalf("prepare returned %v, want %s", err, tc.code)
				}
			}
			for _, name := range []string{"tmp_pack_receive", "tmp_idx_receive"} {
				assertWorkspacePackMissing(t, filepath.Join(pack, name))
			}
			if target, err := os.Readlink(filepath.Join(pack, "tmp_pack_evil")); err != nil || target != outside {
				t.Fatalf("temporary pack symlink changed: %q, %v", target, err)
			}
			assertWorkspaceFile(t, outside, "outside the repository")
			assertPackedWorkspaceWork(t, r)
		})
	}
}

func TestBackendWorkspaceReapsTemporaryPacksOnRetry(t *testing.T) {
	n, req, journal, receipt := workspaceWithPackedWorktree(t)
	r := journal.Repositories[0]
	objects := filepath.Join(r.CommonDir, "objects")
	pack := filepath.Join(objects, "pack")
	var stale []string
	for _, name := range []string{"tmp_pack_crash", "tmp_idx_crash", "tmp_bitmap_crash", "tmp_mtimes_crash", "tmp_rev_crash", "tmp_obj_crash"} {
		path := filepath.Join(pack, name)
		writeFile(t, path, "incomplete")
		stale = append(stale, path)
	}
	outside := filepath.Join(workspaceTemp(t), "keep.txt")
	writeFile(t, outside, "outside the repository")
	for _, name := range []string{"incoming-crash", "tmp_objdir-incoming-crash"} {
		incoming := filepath.Join(objects, name)
		if err := os.MkdirAll(filepath.Join(incoming, "pack"), 0700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(incoming, "pack", "tmp_pack_crash"), "incomplete")
		if err := os.Symlink(outside, filepath.Join(incoming, "link")); err != nil {
			t.Fatal(err)
		}
		stale = append(stale, incoming)
	}
	writeFile(t, filepath.Join(pack, "tmp_other_file"), "unrelated")
	writeFile(t, filepath.Join(objects, "incoming-file"), "unrelated")
	journal.InFlight = true
	if err := localws.WriteReceipt(receipt, &journal); err != nil {
		t.Fatal(err)
	}
	control := filepath.Dir(filepath.Dir(receipt))
	lock, err := link.LockFileHandle(filepath.Join(control, "workspace-"+taskworkspace.Hash(req.WorkspaceID)+".lock"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	restarted := &Node{home: n.home, dir: n.dir}
	if got := workspaceCall(t, restarted, "prepare", req); got.Error == nil || got.Error.Code != "operation_busy" {
		t.Fatalf("prepare while Git holds the lock returned %v", got.Error)
	}
	assertWorkspaceFile(t, stale[0], "incomplete")
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if got := workspaceCall(t, restarted, "prepare", req); got.Error != nil || got.State != "ready" {
		t.Fatalf("retry returned state %s, error %v", got.State, got.Error)
	}
	for _, path := range stale {
		assertWorkspacePackMissing(t, path)
	}
	assertWorkspaceFile(t, outside, "outside the repository")
	assertWorkspaceFile(t, filepath.Join(pack, "tmp_other_file"), "unrelated")
	assertWorkspaceFile(t, filepath.Join(objects, "incoming-file"), "unrelated")
	assertPackedWorkspaceWork(t, r)
}

func TestBackendWorkspaceDefersTemporaryPackCleanupDuringUse(t *testing.T) {
	n, req, journal, _ := workspaceWithPackedWorktree(t)
	r := journal.Repositories[0]
	req.UseID = "use_pack"
	if got := workspaceCall(t, n, "acquire", req); got.Error != nil || len(got.Uses) != 1 {
		t.Fatalf("acquire returned uses %v, error %v", got.Uses, got.Error)
	}
	stale := filepath.Join(r.CommonDir, "objects", "pack", "tmp_pack_running")
	writeFile(t, stale, "active worktree user")
	if got := workspaceCall(t, n, "prepare", req); got.Error != nil || got.State != "ready" {
		t.Fatalf("retry returned state %s, error %v", got.State, got.Error)
	}
	assertWorkspaceFile(t, stale, "active worktree user")
	if got := workspaceCall(t, n, "release", req); got.Error != nil || len(got.Uses) != 0 {
		t.Fatalf("release returned uses %v, error %v", got.Uses, got.Error)
	}
	if got := workspaceCall(t, n, "prepare", req); got.Error != nil || got.State != "ready" {
		t.Fatalf("retry after release returned state %s, error %v", got.State, got.Error)
	}
	assertWorkspacePackMissing(t, stale)
}

func TestBackendWorkspaceLeavesLinkedPackDirectoryAlone(t *testing.T) {
	n, req, journal, _ := workspaceWithPackedWorktree(t)
	r := journal.Repositories[0]
	pack := filepath.Join(r.CommonDir, "objects", "pack")
	outside := filepath.Join(workspaceTemp(t), "pack")
	if err := os.Rename(pack, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, pack); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(outside, "tmp_pack_external")
	writeFile(t, stale, "outside the repository")
	if got := workspaceCall(t, n, "prepare", req); got.Error != nil || got.State != "ready" {
		t.Fatalf("retry returned state %s, error %v", got.State, got.Error)
	}
	assertWorkspaceFile(t, stale, "outside the repository")
}

func TestLocalTaskWorkspaceLeavesSourceTemporaryPacksAlone(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	checkout := workspaceRemote(t, "main")
	source := localWorkspaceSource(t, n, checkout, "")
	plan := localWorkspacePlan(t, n, source, "")
	req := taskworkspace.Request{WorkspaceID: "ws_local_pack", OperationID: "op_local_pack", Plan: plan}
	path := filepath.Join(source.Repository.Local.CommonDir, "objects", "pack", "tmp_pack_local")
	writeFile(t, path, "owned by the source repository")
	for range 2 {
		if got := workspaceCall(t, n, "prepare", req); got.Error != nil || got.State != "ready" {
			t.Fatalf("prepare returned state %s, error %v", got.State, got.Error)
		}
		assertWorkspaceFile(t, path, "owned by the source repository")
	}
}

func workspaceWithPackedWorktree(t *testing.T) (*Node, taskworkspace.Request, workspaceJournal, string) {
	t.Helper()
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	req := taskworkspace.Request{WorkspaceID: "ws_pack", OperationID: "op_pack",
		Plan: workspacePlan(t, home, repository.LayoutRoot, workspaceRemote(t, "main"))}
	seedLegacyWorkspace(t, n, req, nil)
	ready := workspaceCall(t, n, "prepare", req)
	if ready.Error != nil || ready.State != "ready" || len(ready.Repositories) != 1 {
		t.Fatalf("setup returned state %s, error %v", ready.State, ready.Error)
	}
	r := ready.Repositories[0]
	writeFile(t, filepath.Join(r.Path, "local.txt"), "unpushed work")
	workspaceGit(t, r.Path, "add", "local.txt")
	workspaceGit(t, r.Path, "-c", "user.name=Example", "-c", "user.email=me@example.com", "commit", "-m", "Local work")
	writeFile(t, filepath.Join(r.Path, "dirty.txt"), "uncommitted work")
	workspaceGit(t, r.CommonDir, "repack", "-a", "-d")
	path := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var journal workspaceJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatal(err)
	}
	journal.Repositories[0].CurrentHead = strings.TrimSpace(workspaceGit(t, r.Path, "rev-parse", "HEAD"))
	return n, req, journal, path
}

func assertPackedWorkspaceWork(t *testing.T, r taskworkspace.Instance) {
	t.Helper()
	if got := strings.TrimSpace(workspaceGit(t, r.CommonDir, "rev-parse", "refs/heads/"+r.TaskBranch)); got != r.CurrentHead {
		t.Fatalf("task branch points to %s, want %s", got, r.CurrentHead)
	}
	indexes, err := filepath.Glob(filepath.Join(r.CommonDir, "objects", "pack", "pack-*.idx"))
	if err != nil || len(indexes) != 1 {
		t.Fatalf("valid pack index missing: %v, %v", indexes, err)
	}
	if verified := workspaceGit(t, r.CommonDir, "verify-pack", "-v", indexes[0]); !strings.Contains(verified, r.CurrentHead+" commit ") {
		t.Fatal("the valid pack no longer contains the unpushed commit")
	}
	if got := workspaceGit(t, r.Path, "show", "HEAD:local.txt"); got != "unpushed work" {
		t.Fatalf("worktree commit changed: %q", got)
	}
	assertWorkspaceFile(t, filepath.Join(r.Path, "local.txt"), "unpushed work")
	assertWorkspaceFile(t, filepath.Join(r.Path, "dirty.txt"), "uncommitted work")
}

func assertWorkspacePackMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary Git artifact %s remains: %v", filepath.Base(path), err)
	}
}

func assertWorkspaceFile(t *testing.T, path, want string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Fatalf("file %s changed: %q, %v", filepath.Base(path), data, err)
	}
}
