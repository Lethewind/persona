//go:build !node_shard || node_extgate

package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

// reclaimFixture is a worktree node whose repository has a pushed main branch (origin, a bare repository), with no
// process found in any folder unless a test says otherwise.
func reclaimFixture(t *testing.T) worktreeFixture {
	t.Helper()
	w := worktreeNode(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	runPullGit(t, w.repo, "init", "--bare", origin)
	runPullGit(t, w.repo, "remote", "add", "origin", origin)
	runPullGit(t, w.repo, "push", "-q", "origin", "main")
	stubProcesses(t, func(context.Context, string) (bool, error) { return false, nil })
	return w
}

// taskWorktree makes the closed task todo's own worktree (task/<todo>) the way a task's new workspace has it.
func taskWorktree(t *testing.T, w worktreeFixture, todo string) proto.WorktreeAdded {
	t.Helper()
	a, err := w.n.worktreeAdd(context.Background(), "", w.repo, "task/"+todo, "")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func gitListsWorktree(t *testing.T, repo, path string) bool {
	t.Helper()
	out := runPullGit(t, repo, "worktree", "list", "--porcelain")
	return strings.Contains(out, "worktree "+resolved(t, filepath.Dir(path))+string(filepath.Separator)+filepath.Base(path)) ||
		strings.Contains(out, "worktree "+path)
}

// Nothing to lose: the worktree goes, its branch stays, and git forgets worktrees whose folders are gone (prune).
func TestWorktreeReclaimRemovesCleanPushedWorktree(t *testing.T) {
	w := reclaimFixture(t)
	ctx := context.Background()
	a := taskWorktree(t, w, "todo_a")
	stale := taskWorktree(t, w, "todo_stale")
	if err := os.RemoveAll(stale.Path); err != nil {
		t.Fatal(err)
	}
	res, err := w.n.localWorkspace().WorktreeReclaim(ctx, a.Path, "task/todo_a")
	if err != nil || !res.Removed || res.Branch != "task/todo_a" {
		t.Fatalf("reclaim: %+v %v", res, err)
	}
	if _, err := os.Stat(a.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder is still there: %v", err)
	}
	if !localws.BranchExists(ctx, w.repo, "task/todo_a") {
		t.Fatal("the branch went with the worktree")
	}
	if gitListsWorktree(t, w.repo, a.Path) || gitListsWorktree(t, w.repo, stale.Path) {
		t.Fatalf("git still lists them:\n%s", runPullGit(t, w.repo, "worktree", "list", "--porcelain"))
	}
}

// Every guard keeps the worktree, with its own code.
func TestWorktreeReclaimGuards(t *testing.T) {
	type guard struct {
		name   string
		branch string // "" is the worktree's own
		path   func(a proto.WorktreeAdded) string
		setup  func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded)
		code   string
	}
	write := func(rel, body string) func(*testing.T, worktreeFixture, proto.WorktreeAdded) {
		return func(t *testing.T, _ worktreeFixture, a proto.WorktreeAdded) {
			if err := os.WriteFile(filepath.Join(a.Path, rel), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	gitDirFile := func(name string) func(*testing.T, worktreeFixture, proto.WorktreeAdded) {
		return func(t *testing.T, _ worktreeFixture, a proto.WorktreeAdded) {
			dir := strings.TrimSpace(runPullGit(t, a.Path, "rev-parse", "--absolute-git-dir"))
			if err := os.WriteFile(filepath.Join(dir, name), []byte("0000000000000000000000000000000000000000\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, g := range []guard{
		{name: "modified", setup: write("app.txt", "changed\n"), code: localws.ReclaimDirty},
		{name: "untracked", setup: write("notes.txt", "mine\n"), code: localws.ReclaimDirty},
		{name: "ignored", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			if err := os.WriteFile(filepath.Join(w.repo, ".git", "info", "exclude"), []byte(".env\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			write(".env", "local configuration\n")(t, w, a)
		}, code: localws.ReclaimDirty},
		{name: "staged", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			write("new.txt", "x\n")(t, w, a)
			runPullGit(t, a.Path, "add", "new.txt")
		}, code: localws.ReclaimDirty},
		{name: "merge under way", setup: gitDirFile("MERGE_HEAD"), code: localws.ReclaimOperation},
		{name: "cherry-pick under way", setup: gitDirFile("CHERRY_PICK_HEAD"), code: localws.ReclaimOperation},
		{name: "bisect under way", setup: gitDirFile("BISECT_LOG"), code: localws.ReclaimOperation},
		{name: "locked", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			runPullGit(t, w.repo, "worktree", "lock", "--reason", "keep", a.Path)
		}, code: localws.ReclaimLocked},
		{name: "unpushed commit", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			write("app.txt", "two\n")(t, w, a)
			runPullGit(t, a.Path, "commit", "-qam", "local only")
		}, code: localws.ReclaimUnpushed},
		{name: "no remote", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			runPullGit(t, w.repo, "remote", "remove", "origin")
		}, code: localws.ReclaimUnpushed},
		{name: "agent running", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			w.n.mu.Lock()
			w.n.agents["live"] = host.Agent{Agent: "claude", Cwd: filepath.Join(a.Path, "sub"), AgentStatus: proto.StatusIdle}
			w.n.mu.Unlock()
		}, code: localws.ReclaimInUse},
		{name: "process inside", setup: func(t *testing.T, _ worktreeFixture, a proto.WorktreeAdded) {
			stubProcesses(t, func(_ context.Context, dir string) (bool, error) { return realPath(dir) == realPath(a.Path), nil })
		}, code: localws.ReclaimBusyProcess},
		{name: "process listing fails", setup: func(t *testing.T, _ worktreeFixture, _ proto.WorktreeAdded) {
			stubProcesses(t, func(context.Context, string) (bool, error) { return false, errors.New("no lsof") })
		}, code: localws.ReclaimBusyProcess},
		{name: "another task's branch", branch: "task/todo_other", code: localws.ReclaimBranch},
		{name: "not a task branch", branch: "persona/agent", code: localws.ReclaimBranch},
		{name: "no branch", branch: "task/", code: localws.ReclaimBranch},
		{name: "a folder inside it", path: func(a proto.WorktreeAdded) string { return filepath.Join(a.Path, "sub") },
			setup: func(t *testing.T, _ worktreeFixture, a proto.WorktreeAdded) {
				if err := os.MkdirAll(filepath.Join(a.Path, "sub"), 0o755); err != nil {
					t.Fatal(err)
				}
			}, code: localws.ReclaimNotOurs},
		{name: "relative path", path: func(proto.WorktreeAdded) string { return "proj" }, code: localws.ReclaimNotOurs},
	} {
		t.Run(g.name, func(t *testing.T) {
			w := reclaimFixture(t)
			a := taskWorktree(t, w, "todo_a")
			if g.setup != nil {
				g.setup(t, w, a)
			}
			branch, path := "task/todo_a", a.Path
			if g.branch != "" {
				branch = g.branch
			}
			if g.path != nil {
				path = g.path(a)
			}
			res, err := w.n.localWorkspace().WorktreeReclaim(context.Background(), path, branch)
			if codeOf(err) != g.code || res.Removed {
				t.Fatalf("reclaim: %+v %v, want %s", res, err, g.code)
			}
			if _, err := os.Stat(a.Path); err != nil {
				t.Fatalf("the worktree went: %v", err)
			}
		})
	}
}

// Folders that are not one of the task's worktrees: the main checkout, a worktree made outside the node's checkouts
// folder, and a plain folder.
func TestWorktreeReclaimOnlyPersonasWorktrees(t *testing.T) {
	w := reclaimFixture(t)
	ctx := context.Background()
	runPullGit(t, w.repo, "branch", "task/todo_main")
	elsewhere := filepath.Join(t.TempDir(), "mine")
	runPullGit(t, w.repo, "worktree", "add", "-q", "-b", "task/todo_mine", elsewhere)
	for name, c := range map[string][2]string{
		"main checkout":   {w.repo, "task/todo_main"},
		"user's worktree": {elsewhere, "task/todo_mine"},
		"plain folder":    {t.TempDir(), "task/todo_x"},
	} {
		if res, err := w.n.localWorkspace().WorktreeReclaim(ctx, c[0], c[1]); codeOf(err) != localws.ReclaimNotOurs || res.Removed {
			t.Errorf("%s: %+v %v", name, res, err)
		}
	}
	if _, err := os.Stat(elsewhere); err != nil {
		t.Fatalf("the user's worktree went: %v", err)
	}
}

func TestParseLsofCwds(t *testing.T) {
	out := []byte("p1\nfcwd\nn/\np42\nfcwd\nn/Users/me/wt\np7\nfcwd\nn/tmp/x y\n")
	got := localws.ParseLsofCwds(out, 42)
	if strings.Join(got, "|") != "/|/tmp/x y" {
		t.Fatalf("parsed %q", got)
	}
}

// The real process lookup sees a process whose working directory is inside the folder, and none in another one.
func TestProcessCwdInsideFindsAProcess(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		if _, err := localws.ProcessCwdInside(context.Background(), t.TempDir()); err == nil {
			t.Fatal("no process listing here, yet no error")
		}
		return
	}
	if runtime.GOOS == "darwin" {
		if _, err := exec.LookPath("lsof"); err != nil {
			t.Skip("no lsof")
		}
	}
	busy := t.TempDir()
	sub := filepath.Join(busy, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "30")
	cmd.Dir = sub
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if in, err := localws.ProcessCwdInside(ctx, busy); err != nil || !in {
		t.Fatalf("a process in %s: %v %v", sub, in, err)
	}
	// Other same-user processes can be opaque on a locked-down host.
	if in, err := localws.ProcessCwdInside(ctx, t.TempDir()); in {
		t.Fatalf("an empty folder: %v %v", in, err)
	}
}
