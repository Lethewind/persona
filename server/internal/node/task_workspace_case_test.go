//go:build !node_shard || node_session

package node

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// workspaceCaseInsensitive reports whether dir's volume opens a name under any
// letter case, as APFS and NTFS do by default.
func workspaceCaseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "CaseProbe")
	if err := os.Mkdir(probe, 0700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(probe)
	_, err := os.Lstat(filepath.Join(dir, "caseprobe"))
	return err == nil
}

func requireCaseInsensitive(t *testing.T, dir string) {
	t.Helper()
	if !workspaceCaseInsensitive(t, dir) {
		t.Skip("the temporary directory is on a case-sensitive volume")
	}
}

func workspaceBranchExists(t *testing.T, common, branch string) bool {
	t.Helper()
	tip, err := managedworkspace.RefTip(t.Context(), common, "refs/heads/"+branch)
	if err != nil {
		t.Fatal(err)
	}
	return tip != ""
}

func TestWorkspaceDiskCaseSpellsStoredComponents(t *testing.T) {
	dir := workspaceTemp(t)
	exact := mkdir(t, filepath.Join(dir, "Workspace", "Project"))
	pass := newListRound()
	nilPassResults := make(map[string]string)
	check := func(path, want string) {
		t.Helper()
		withoutPass := localpath.DiskCase(path)
		nilPassResults[path] = withoutPass
		if withoutPass != want {
			t.Errorf("localpath.DiskCase(%q) = %q, want %q", path, withoutPass, want)
		}
		if withPass := localpath.DiskCaseIn(path, &pass.files().diskNames); withPass != withoutPass {
			t.Errorf("workspaceDiskCaseIn(%q) = %q, without pass = %q", path, withPass, withoutPass)
		}
	}
	typed := filepath.Join(dir, "workspace", "project", "task-1")
	want := typed
	if workspaceCaseInsensitive(t, dir) {
		// Existing components take the stored spelling; the missing task directory stays as planned.
		want = filepath.Join(exact, "task-1")
	}
	check(typed, want)
	check(exact, exact)
	missing := filepath.Join(exact, "missing", "Tail")
	check(missing, missing)
	check("relative/path", "relative/path")
	// Nothing behind a symbolic link is respelled: the path checks must see the link.
	if err := os.Symlink(filepath.Join(dir, "Workspace"), filepath.Join(dir, "Alias")); err != nil {
		t.Skip(err)
	}
	linked := filepath.Join(dir, "Alias", "project")
	check(linked, linked)

	// Every component lookup now hits the memo, including cached misses.
	for path, withoutPass := range nilPassResults {
		if withPass := localpath.DiskCaseIn(path, &pass.files().diskNames); withPass != withoutPass {
			t.Errorf("workspaceDiskCaseIn(%q) on replay = %q, without pass = %q", path, withPass, withoutPass)
		}
	}
}

func TestWorkspaceSamePathOnlyRelaxesLetterCase(t *testing.T) {
	dir := workspaceTemp(t)
	upper := filepath.Join(dir, "Workspace")
	other := filepath.Join(dir, "Other")
	for _, path := range []string{upper, other} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if !managedworkspace.SamePath(upper, upper) {
		t.Fatal("a path is not the same as itself")
	}
	if managedworkspace.SamePath(upper, other) {
		t.Fatal("different directories compared the same")
	}
	// A link to the same directory is a different path to the layout checks.
	if err := os.Symlink(upper, filepath.Join(dir, "WorkspaceLink")); err == nil && managedworkspace.SamePath(upper, filepath.Join(dir, "WorkspaceLink")) {
		t.Fatal("a symbolic link compared the same as its target")
	}
	lower := filepath.Join(dir, "workspace")
	if workspaceCaseInsensitive(t, dir) {
		if !managedworkspace.SamePath(upper, lower) || !managedworkspace.SamePath(lower, upper) {
			t.Fatal("two spellings of one directory compared different")
		}
		return
	}
	if err := os.Mkdir(lower, 0700); err != nil {
		t.Fatal(err)
	}
	if managedworkspace.SamePath(upper, lower) {
		t.Fatal("two directories on a case-sensitive volume compared the same")
	}
}

// The default base "{home}/workspace" on a Mac whose home holds "Workspace":
// Git creates the worktree, then reports its top level as ".../Workspace/...".
// Comparing that with the planned spelling failed every preparation with
// git_layout_mismatch and left the worktree and branch behind.
func TestBackendWorkspacePreparesUnderCaseVariantBase(t *testing.T) {
	newHome := func(t *testing.T) (*Node, string) {
		home := workspaceTemp(t)
		requireCaseInsensitive(t, home)
		if err := os.Mkdir(filepath.Join(home, "Workspace"), 0700); err != nil {
			t.Fatal(err)
		}
		return &Node{home: home, dir: filepath.Join(home, ".persona")}, home
	}

	t.Run("node plans with the stored spelling", func(t *testing.T) {
		n, home := newHome(t)
		source := workspacePlan(t, home, repository.LayoutRoot, workspaceRemote(t, "trunk")).Source
		preview := n.localWorkspace().ResolveWorkspacePlan(source)
		if preview.Plan == nil {
			t.Fatal(preview)
		}
		if want := filepath.Join(home, "Workspace", "task-todo_example"); preview.Plan.RootPath != want {
			t.Fatalf("root = %q, want %q", preview.Plan.RootPath, want)
		}
		rpc, err := n.localWorkspace().ResolveWorkspaceNaming(t.Context(), mustJSON(source))
		if err != nil || rpc.(workspacenaming.Preview).Plan == nil || rpc.(workspacenaming.Preview).Plan.Digest != preview.Plan.Digest {
			t.Fatal("the naming RPC and preparation resolve different plans", rpc, err)
		}
		req := taskworkspace.Request{WorkspaceID: "ws_case", OperationID: "op_case", Plan: *preview.Plan}
		r := workspaceCall(t, n, "prepare", req)
		if r.State != "ready" || r.Error != nil {
			t.Fatal(r)
		}
		top := managedworkspace.GitPath(workspaceGit(t, r.Repositories[0].Path, "rev-parse", "--show-toplevel"))
		if top != r.Repositories[0].Path {
			t.Fatalf("Git top level %q differs from the planned path %q", top, r.Repositories[0].Path)
		}
	})

	t.Run("plan frozen with the typed spelling", func(t *testing.T) {
		n, home := newHome(t)
		// workspacePlan resolves without the node, as a Manager holding an older plan would.
		req := taskworkspace.Request{WorkspaceID: "ws_legacy", OperationID: "op_legacy", Plan: workspacePlan(t, home, repository.LayoutRoot, workspaceRemote(t, "trunk"))}
		if !strings.Contains(req.Plan.RootPath, string(filepath.Separator)+"workspace"+string(filepath.Separator)) {
			t.Fatalf("fixture root %q does not use the typed spelling", req.Plan.RootPath)
		}
		r := workspaceCall(t, n, "prepare", req)
		if r.State != "ready" || r.Error != nil {
			t.Fatalf("prepare = %+v, want ready", r)
		}
		if got := workspaceCall(t, n, "inspect", req); got.Error != nil {
			t.Fatal(got)
		}
		req.DeleteBranch = true
		if got := workspaceCall(t, n, "cleanup", req); got.State != "removed" || got.Error != nil {
			t.Fatal(got)
		}
	})

	t.Run("receipt an older node failed takes a corrected plan", func(t *testing.T) {
		n, home := newHome(t)
		remote := workspaceRemote(t, "trunk")
		legacy := workspacePlan(t, home, repository.LayoutRoot, remote)
		req := taskworkspace.Request{WorkspaceID: "ws_redo", OperationID: "op_first", Plan: legacy}
		first := workspaceCall(t, n, "prepare", req)
		if first.State != "ready" {
			t.Fatal(first)
		}
		instance := first.Repositories[0]
		// Rewrite the receipt to what an older node left: the worktree and its
		// branch exist and their identity is recorded (it is saved right after
		// `git worktree add`), the instance is still materializing, the operation failed.
		path, journal := workspaceJournalAt(t, n, req.WorkspaceID)
		journal.State = "failed"
		journal.Repositories[0].State = "materializing"
		journal.Error = taskworkspace.Failure("git_layout_mismatch", "worktree", req.OperationID, instance.RepoID, instance.Path)
		if err := localws.WriteReceipt(path, &journal); err != nil {
			t.Fatal(err)
		}
		if got := workspaceCall(t, n, "cancel", req); got.State != "cancelled" {
			t.Fatal(got)
		}
		// The new dispatch names another branch and is resolved by the node, so
		// its root is the stored spelling of the same directory.
		source := legacy.Source
		source.TaskBranch = "chore/renamed"
		corrected := n.localWorkspace().ResolveWorkspacePlan(source)
		if corrected.Plan == nil || corrected.Plan.RootPath == legacy.RootPath {
			t.Fatal(corrected)
		}
		next := taskworkspace.Request{WorkspaceID: req.WorkspaceID, OperationID: "op_second", PreviousOperationID: req.OperationID, Plan: *corrected.Plan}
		r := workspaceCall(t, n, "prepare", next)
		if r.State != "ready" || r.Error != nil || r.Repositories[0].TaskBranch != "chore/renamed" || r.Repositories[0].Path != corrected.Plan.RootPath {
			t.Fatalf("corrected prepare = %+v, want ready on the new branch", r)
		}
		if workspaceBranchExists(t, instance.CommonDir, instance.TaskBranch) {
			t.Fatal("the untouched leftover branch was kept")
		}
	})

	t.Run("same branch reuses the checkout under the new spelling", func(t *testing.T) {
		n, home := newHome(t)
		legacy := workspacePlan(t, home, repository.LayoutRoot, workspaceRemote(t, "trunk"))
		req := taskworkspace.Request{WorkspaceID: "ws_reuse", OperationID: "op_first", Plan: legacy}
		first := workspaceCall(t, n, "prepare", req)
		if first.State != "ready" {
			t.Fatal(first)
		}
		marker := filepath.Join(first.Repositories[0].Path, "notes.txt")
		if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		workspaceCall(t, n, "cancel", req)
		corrected := n.localWorkspace().ResolveWorkspacePlan(legacy.Source)
		next := taskworkspace.Request{WorkspaceID: req.WorkspaceID, OperationID: "op_second", PreviousOperationID: req.OperationID, Plan: *corrected.Plan}
		r := workspaceCall(t, n, "prepare", next)
		if r.State != "ready" || r.Error != nil || r.Repositories[0].Path != corrected.Plan.RootPath || !r.Repositories[0].Dirty {
			t.Fatalf("prepare = %+v, want the same checkout reused", r)
		}
		if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
			t.Fatal("the reused checkout lost its contents", err)
		}
	})
}

// A worktree Git created but the verification refused is removed with the
// branch Persona created for it, so a retry does not hit its leftovers.
func TestBackendWorkspaceRollsBackWorktreeThatFailsVerification(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	req := taskworkspace.Request{WorkspaceID: "ws_verify", OperationID: "op_verify", Plan: workspacePlan(t, home, repository.LayoutContainer, workspaceRemote(t, "trunk"))}
	objects := workspaceTemp(t)
	var alternates string
	localws.WorkspaceWorktreeAdded = func(r *taskworkspace.Instance) {
		// A borrowed object store fails the private-store check after checkout.
		alternates = filepath.Join(r.CommonDir, "objects", "info", "alternates")
		if err := os.MkdirAll(filepath.Dir(alternates), 0700); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(alternates, []byte(objects+"\n"), 0600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { localws.WorkspaceWorktreeAdded = func(*taskworkspace.Instance) {} })
	r := workspaceCall(t, n, "prepare", req)
	if r.State != "failed" || r.Error == nil || r.Error.Code != "git_layout_mismatch" {
		t.Fatalf("prepare = %+v, want git_layout_mismatch", r)
	}
	instance := r.Repositories[0]
	if instance.State != "source_ready" {
		t.Fatalf("instance state = %q, want source_ready", instance.State)
	}
	if _, err := os.Lstat(instance.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused worktree was kept: %v", err)
	}
	if workspaceBranchExists(t, instance.CommonDir, instance.TaskBranch) {
		t.Fatal("the branch created for the refused worktree was kept")
	}
	localws.WorkspaceWorktreeAdded = func(*taskworkspace.Instance) {}
	if err := os.Remove(alternates); err != nil {
		t.Fatal(err)
	}
	if r = workspaceCall(t, n, "prepare", req); r.State != "ready" || r.Error != nil {
		t.Fatalf("retry = %+v, want ready", r)
	}
}

// A corrected plan replaces a checkout nobody has used, but never one with work in it.
func TestBackendWorkspaceCorrectedBranchReplacesOnlyUntouchedCheckout(t *testing.T) {
	for _, touched := range []bool{false, true} {
		name := "untouched"
		if touched {
			name = "touched"
		}
		t.Run(name, func(t *testing.T) {
			home := workspaceTemp(t)
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			plan := workspacePlan(t, home, repository.LayoutRoot, workspaceRemote(t, "trunk"))
			req := taskworkspace.Request{WorkspaceID: "ws_branch", OperationID: "op_first", Plan: plan}
			first := workspaceCall(t, n, "prepare", req)
			if first.State != "ready" {
				t.Fatal(first)
			}
			instance := first.Repositories[0]
			marker := filepath.Join(instance.Path, "notes.txt")
			if touched {
				if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			workspaceCall(t, n, "cancel", req)
			source := plan.Source
			source.TaskBranch = "chore/renamed"
			corrected := workspacenaming.Resolve(source, plan.Node)
			next := taskworkspace.Request{WorkspaceID: req.WorkspaceID, OperationID: "op_second", PreviousOperationID: req.OperationID, Plan: *corrected.Plan}
			r := workspaceCall(t, n, "prepare", next)
			if touched {
				if r.Error == nil || r.Error.Code != "resource_conflict" {
					t.Fatalf("prepare = %+v, want resource_conflict", r)
				}
				if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
					t.Fatal("a checkout with work in it was removed", err)
				}
				if !workspaceBranchExists(t, instance.CommonDir, instance.TaskBranch) {
					t.Fatal("the branch of a checkout with work in it was removed")
				}
				return
			}
			if r.State != "ready" || r.Error != nil || r.Repositories[0].TaskBranch != "chore/renamed" {
				t.Fatalf("prepare = %+v, want ready on the new branch", r)
			}
			if workspaceBranchExists(t, instance.CommonDir, instance.TaskBranch) {
				t.Fatal("the untouched checkout's branch was kept")
			}
		})
	}
}
