//go:build !node_shard || node_host

package node

import (
	"cmp"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// "New worktree…" on Orca against a real temp Git repository and a fake Orca whose worktree.create does what Orca
// 1.4.250 does: a real `git worktree add` under <home>/orca/workspaces/<repo>/<name>, a terminal opened in it, and no
// failure when the folder (even an empty one) or the branch is taken: "-2" for both instead.

func TestOrcaAutomaticWorktreeUsesHostNamingAndKeepsItsSourceAndParent(t *testing.T) {
	w := orcaWorktreeNode(t)
	parent := "folder-project::" + mkdir(t, filepath.Join(w.home, "collection"))
	w.o.SetWorktrees(orcarttest.Worktree(w.src, w.repo, "refs/heads/dev"),
		orcarttest.Worktree(parent, filepath.Join(w.home, "collection"), ""))
	prep, err := request(t, w.n, "worktree.prepare", map[string]any{"workspace_id": w.src})
	if err != nil || prep["automatic_name"] != true {
		t.Fatalf("automatic naming capability: %v, %v", prep, err)
	}
	res, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "parent_workspace_id": parent, "auto_name": true})
	if err != nil {
		t.Fatal(err)
	}
	got := w.o.Params("worktree.create")
	if len(got) != 1 || got[0]["nameWasGenerated"] != true || got[0]["branchNameOverride"] != nil || got[0]["baseBranch"] != "dev" ||
		got[0]["parentWorktree"] != "id:"+parent || got[0]["activate"] != false {
		t.Fatalf("automatic create params: %v", got)
	}
	if res["parent_workspace_id"] != parent || res["branch"] != "devuser/"+str(got[0]["name"]) ||
		res["path"] != filepath.Join(w.dir, str(got[0]["name"])) {
		t.Fatalf("must return Orca's actual identities: %v", res)
	}
	if head := runPullGit(t, str(res["path"]), "rev-parse", "HEAD"); head != w.devHead {
		t.Fatal("automatic checkout did not start at the source HEAD")
	}
}

func TestOrcaAutomaticWorktreeRefusesMissingParentsAndExplicitOverrides(t *testing.T) {
	w := orcaWorktreeNode(t)
	for _, fields := range []map[string]any{
		{"parent_workspace_id": "gone"}, {"branch": "feature/x"}, {"path": filepath.Join(w.home, "custom")},
	} {
		fields["workspace_id"], fields["auto_name"] = w.src, true
		if _, err := request(t, w.n, "worktree.create", fields); err == nil {
			t.Fatalf("automatic create accepted invalid fields: %v", fields)
		}
	}
	if w.o.Count("worktree.create") != 0 {
		t.Fatal("refused requests reached Orca")
	}
}

// The dialog offers Orca's folder; the new worktree is Orca's, on a new branch from the workspace's branch, under the
// workspace in Orca's sidebar, not activated, and the terminal Orca opened in it is the one to go to.
func TestOrcaWorktreeCreate(t *testing.T) {
	w := orcaWorktreeNode(t)
	prep, err := request(t, w.n, "worktree.prepare", map[string]any{"workspace_id": w.src})
	if err != nil {
		t.Fatal(err)
	}
	if prep["path"] != w.dir || prep["repoName"] != "proj" || prep["branch"] != "dev" || prep["choose_parent"] != true {
		t.Errorf("prepare = %v", prep)
	}
	res, err := w.create(t, "feat/x")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(w.dir, "feat-x")
	if res["workspace_id"] != "repo1::"+dest || res["path"] != dest || res["branch"] != "feat/x" ||
		!strings.Contains(str(res["terminal"]), "tab-new") {
		t.Errorf("create = %v", res)
	}
	got := w.o.Params("worktree.create")
	if len(got) != 1 || got[0]["repo"] != "id:repo1" || got[0]["name"] != "feat-x" ||
		got[0]["branchNameOverride"] != "feat/x" || got[0]["baseBranch"] != "dev" ||
		got[0]["parentWorktree"] != "id:"+w.src || got[0]["activate"] != false {
		t.Errorf("worktree.create params %v", got)
	}
	if head := runPullGit(t, dest, "rev-parse", "HEAD"); head != w.devHead {
		t.Errorf("the new branch starts at %s, not the workspace's HEAD %s", head, w.devHead)
	}
	if bad := w.o.Invalid(); len(bad) != 0 {
		t.Errorf("Orca's schema refused %v", bad)
	}
}

// The terminal Orca opens in a new worktree is one the host knows by its handle: Orca re-keying it orphaned does not
// lose it (#5547).
func TestOrcaWorktreeTerminalSurvivesARekey(t *testing.T) {
	w := orcaWorktreeNode(t)
	if _, err := w.create(t, "feat/y"); err != nil {
		t.Fatal(err)
	}
	launch, err := hostCap[host.Launcher](w.n)
	if err != nil {
		t.Fatal(err)
	}
	h := launch.(*orcaHost)
	if w.o.Orphan("term_new") == "" {
		t.Fatal("no terminal to orphan")
	}
	if got, err := h.Terminal(t.Context(), "tab-new:leaf-new", true); err != nil || got.Handle != "term_new" {
		t.Errorf("terminal(tab-new:leaf-new) = %+v, %v", got, err)
	}
}

func TestOrcaWorktreeParentCanBeAnEmptyFolderInAnotherProject(t *testing.T) {
	w := orcaWorktreeNode(t)
	parent := "folder-project::" + mkdir(t, filepath.Join(w.home, "collection"))
	w.o.SetWorktrees(orcarttest.Worktree(w.src, w.repo, "refs/heads/dev"),
		orcarttest.Worktree(parent, filepath.Join(w.home, "collection"), ""))
	_, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "parent_workspace_id": parent,
		"branch": "nested", "path": filepath.Join(w.dir, "nested")})
	if err != nil {
		t.Fatal(err)
	}
	got := w.o.Params("worktree.create")
	if len(got) != 1 || got[0]["repo"] != "id:repo1" || got[0]["parentWorktree"] != "id:"+parent || got[0]["baseBranch"] != "dev" {
		t.Fatalf("source and parent were conflated: %v", got)
	}
}

func TestOrcaWorktreeMissingParentIsRefusedBeforeCreation(t *testing.T) {
	w := orcaWorktreeNode(t)
	_, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "parent_workspace_id": "gone",
		"branch": "nested", "path": filepath.Join(w.dir, "nested")})
	if err == nil || w.o.Count("worktree.create") != 0 {
		t.Fatalf("missing parent created a checkout: %v", err)
	}
}

// An existing local branch is checked out as it is: no base is sent, Orca does not make a new branch.
func TestOrcaWorktreeChecksOutAnExistingBranch(t *testing.T) {
	w := orcaWorktreeNode(t)
	if _, err := w.create(t, "spare"); err != nil {
		t.Fatal(err)
	}
	got := w.o.Params("worktree.create")
	if len(got) != 1 || got[0]["baseBranch"] != nil {
		t.Errorf("worktree.create params %v", got)
	}
	if b := branchOf(t, filepath.Join(w.dir, "spare")); b != "spare" {
		t.Errorf("checked out %q", b)
	}
}

// Orca would quietly make "<branch>-2" for a branch checked out elsewhere; the node refuses before asking it.
func TestOrcaWorktreeRefusesABranchInUse(t *testing.T) {
	w := orcaWorktreeNode(t)
	runPullGit(t, w.repo, "worktree", "add", "--", filepath.Join(w.home, "busy"), "spare")
	for _, b := range []string{"dev", "spare"} {
		if _, err := w.create(t, b); err == nil || !strings.Contains(err.Error(), "已在") {
			t.Errorf("branch %s in use: err = %v", b, err)
		}
	}
	// in the request's language (the hub sends it, #17057)
	_, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "branch": "spare",
		"path": filepath.Join(w.dir, "spare"), "locale": "en"})
	if err == nil || !strings.Contains(err.Error(), "Branch spare is already checked out at") {
		t.Errorf("branch in use, in English: err = %v", err)
	}
	if n := w.o.Count("worktree.create"); n != 0 {
		t.Errorf("Orca was asked %d times", n)
	}
}

// Orca's folder setting is its own: when Orca puts the worktree elsewhere the answer says where it is; with no
// terminal in it (yet) the worktree is still made.
func TestOrcaWorktreeWhereOrcaPutIt(t *testing.T) {
	w := orcaWorktreeNode(t)
	w.dir, w.terminal = filepath.Join(w.home, "elsewhere", "proj"), false
	saved := orcahost.WorktreeTerminalWait
	orcahost.WorktreeTerminalWait = 100 * time.Millisecond
	t.Cleanup(func() { orcahost.WorktreeTerminalWait = saved })
	res, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "branch": "feat-y",
		"path": filepath.Join(w.home, "orca", "workspaces", "proj", "feat-y")})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(w.dir, "feat-y"); res["path"] != want || res["terminal"] != nil {
		t.Errorf("create = %v, want path %s and no terminal", res, want)
	}
}

// Orca would put an empty folder's worktree at "<name>-2" on "<branch>-2"; the node refuses before asking it.
func TestOrcaWorktreeRefusesATakenFolder(t *testing.T) {
	w := orcaWorktreeNode(t)
	mkdir(t, filepath.Join(w.dir, "feat-z"))
	if _, err := w.create(t, "feat-z"); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Errorf("err = %v", err)
	}
	if n := w.o.Count("worktree.create"); n != 0 {
		t.Errorf("Orca was asked %d times", n)
	}
}

// When Orca's own folder is taken (a folder setting of its own, a branch checked out meanwhile), it makes another
// branch: that is an error naming what Orca made, not a quiet success on a branch the user did not ask for.
func TestOrcaWorktreeReportsARenamedBranch(t *testing.T) {
	w := orcaWorktreeNode(t)
	w.dir = filepath.Join(w.home, "elsewhere", "proj")
	mkdir(t, filepath.Join(w.dir, "feat-z"))
	_, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "branch": "feat-z",
		"path": filepath.Join(w.home, "orca", "workspaces", "proj", "feat-z")})
	if err == nil || !strings.Contains(err.Error(), "feat-z-2") || !strings.Contains(err.Error(), "可能刚被别处检出") ||
		strings.Contains(err.Error(), "目录级工作区") {
		t.Errorf("err = %v, want it to name the branch Orca made and why it may have", err)
	}
}

// wantDirectoryWorkspace: err says Orca made a directory-level workspace in the checkout at path, with no worktree
// and no branch, for a folder project; not a branch or a folder taken.
func wantDirectoryWorkspace(t *testing.T, err error, path string) {
	t.Helper()
	if err == nil {
		t.Fatal("a directory-level workspace was taken for a new worktree")
	}
	msg := err.Error()
	for _, want := range []string{"目录级工作区", "没有新建 Git 工作树", path, "文件夹项目"} {
		if !strings.Contains(msg, want) {
			t.Errorf("err = %q, want %q in it", msg, want)
		}
	}
	for _, wrong := range []string{"可能刚被别处检出", "目录被占", "did not report"} {
		if strings.Contains(msg, wrong) {
			t.Errorf("err = %q blames %q", msg, wrong)
		}
	}
}

// A repository Orca holds as a folder project (#13363): Orca's worktree.create would only make a directory-level
// workspace in the checkout, so it is not asked. The task's worktree is made with Git on its own branch from the source
// branch, Orca takes it in as a project of its own under the source workspace, and the Agent never starts in the source
// checkout. An existing branch is checked out as it is.
func TestOrcaWorktreeInAFolderProjectIsMadeWithGit(t *testing.T) {
	w := orcaWorktreeNode(t)
	w.orcaProjects("folder")
	path := filepath.Join(w.dir, "task-todo_1")
	res, err := w.create(t, "task/todo_1")
	if err != nil {
		t.Fatal(err)
	}
	w.wantGitWorktree(t, res, "task/todo_1", path, "dev", w.src)
	if n := w.o.Count("worktree.create"); n != 0 {
		t.Fatalf("Orca was asked for a worktree %d times", n)
	}
	// an existing branch, and the task names the source by a folder in it
	sub := mkdir(t, filepath.Join(w.repo, "pkg"))
	res, err = request(t, w.n, "worktree.create", map[string]any{"cwd": sub, "branch": "spare", "path": filepath.Join(w.dir, "spare")})
	if err != nil {
		t.Fatal(err)
	}
	w.wantGitWorktree(t, res, "spare", filepath.Join(w.dir, "spare"), "spare", w.src)
	// in English
	_, err = request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "branch": "task/todo_2",
		"path": filepath.Join(w.dir, "task-todo_2"), "locale": "en"})
	set := w.o.Params("worktree.set")
	if err != nil || !strings.Contains(str(set[len(set)-1]["comment"]), "Orca holds proj as a folder project") {
		t.Fatalf("in English: %v, %v", err, set[len(set)-1])
	}
}

// An Orca whose repo.show does not tell the kind answers worktree.create with a directory-level workspace: a named
// branch is made with Git all the same; nothing runs in the source checkout and its branch is not made there.
func TestOrcaWorktreeAfterADirectoryWorkspaceIsMadeWithGit(t *testing.T) {
	for _, kind := range []string{"", "unanswered"} {
		t.Run(cmp.Or(kind, "no-kind"), func(t *testing.T) {
			w := orcaWorktreeNode(t)
			w.orcaProjects("")
			if kind == "unanswered" {
				w.o.Lack("repo.show") // an Orca without it
			}
			w.directoryWorkspace(w.repo)
			path := filepath.Join(w.dir, "task-todo_1")
			res, err := w.create(t, "task/todo_1")
			if err != nil {
				t.Fatal(err)
			}
			w.wantGitWorktree(t, res, "task/todo_1", path, "dev", w.src)
			if n := w.o.Count("worktree.create"); n != 1 {
				t.Fatalf("Orca was asked %d times", n)
			}
		})
	}
}

// Orca does not take the checkout in: the error says where Persona made it (it is kept, for a retry to reuse) and why.
func TestOrcaWorktreeInAFolderProjectNotTakenIn(t *testing.T) {
	w := orcaWorktreeNode(t)
	w.orcaProjects("folder")
	w.o.Handle("repo.add", func(map[string]any) any { return orcarttest.Refuse("runtime_error", "no room") })
	path := filepath.Join(w.dir, "task-todo_1")
	_, err := w.create(t, "task/todo_1")
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "文件夹项目") || !strings.Contains(err.Error(), "no room") {
		t.Fatalf("err = %v", err)
	}
	if branchOf(t, path) != "task/todo_1" {
		t.Fatal("the checkout was not kept")
	}
}

// An automatic create gets the directory-level workspace's error: Orca's generated name and branch prefix are its own.
func TestOrcaAutomaticWorktreeReportsADirectoryWorkspace(t *testing.T) {
	w := orcaWorktreeNode(t)
	w.directoryWorkspace(w.repo)
	_, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "auto_name": true})
	wantDirectoryWorkspace(t, err, w.repo)
}

// The id alone tells: from a linked worktree of the repository, Orca's directory-level workspace is in the main
// checkout, which is not the source's path. The worktree is then made with Git from the linked worktree's branch.
func TestOrcaWorktreeDirectoryWorkspaceByItsID(t *testing.T) {
	w := orcaWorktreeNode(t)
	child := filepath.Join(w.dir, "other")
	runPullGit(t, w.repo, "worktree", "add", "-b", "other", "--", child)
	w.orcaProjects("", orcarttest.Worktree("repo1::"+child, child, "refs/heads/other"))
	w.directoryWorkspace(w.repo)
	res, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": "repo1::" + child, "branch": "feat-e",
		"path": filepath.Join(w.dir, "feat-e")})
	if err != nil {
		t.Fatal(err)
	}
	w.wantGitWorktree(t, res, "feat-e", filepath.Join(w.dir, "feat-e"), "other", "repo1::"+child)
}

// A real worktree whose path holds "::workspace:" in an earlier folder is still a real worktree: its id is
// "<repo id>::<path>", with no "::workspace:<uuid>" after the path Orca returned, and it is the task's (#13391 review).
func TestOrcaWorktreeWithWorkspaceInItsPathIsARealWorktree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses a colon in a folder name, so no path there holds \"::workspace:\" (#33029)")
	}
	w := orcaWorktreeNode(t)
	w.dir = mkdir(t, filepath.Join(w.home, "a::workspace:b", "proj"))
	if res, err := w.create(t, "feat-q"); err != nil {
		t.Fatalf("a real worktree was refused: %v", err)
	} else if dest := filepath.Join(w.dir, "feat-q"); res["workspace_id"] != "repo1::"+dest || res["path"] != dest || res["branch"] != "feat-q" {
		t.Errorf("create = %v", res)
	}
}

// The path alone tells too: the source's own checkout back, spelled through a link (a home that is a link has two
// spellings, #13363), is no new worktree whatever the id and branch say; an automatic create would otherwise hand
// the source checkout out as the task's own.
func TestOrcaWorktreeDirectoryWorkspaceByItsPath(t *testing.T) {
	w := orcaWorktreeNode(t)
	link := filepath.Join(w.home, "linked-proj")
	if err := os.Symlink(w.repo, link); err != nil {
		t.Fatal(err)
	}
	w.o.Handle("worktree.create", func(map[string]any) any {
		return map[string]any{"worktree": map[string]any{"id": "repo1::" + link, "path": link, "branch": "refs/heads/dev"}}
	})
	_, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "auto_name": true})
	wantDirectoryWorkspace(t, err, link)
}

// A detached workspace's new branch starts at its commit, as with herdr, not at Orca's base ref.
func TestOrcaWorktreeFromADetachedHead(t *testing.T) {
	w := orcaWorktreeNode(t)
	runPullGit(t, w.repo, "checkout", "--detach", "spare")
	spareHead := runPullGit(t, w.repo, "rev-parse", "HEAD")
	if _, err := w.create(t, "from-detached"); err != nil {
		t.Fatal(err)
	}
	if got := w.o.Params("worktree.create"); len(got) != 1 || got[0]["baseBranch"] != spareHead {
		t.Errorf("worktree.create params %v, want baseBranch %s", got, spareHead)
	}
	if head := runPullGit(t, filepath.Join(w.dir, "from-detached"), "rev-parse", "HEAD"); head != spareHead {
		t.Errorf("starts at %s, want %s", head, spareHead)
	}
}

// The assistant names the workspace by a directory in it (no space id): the deepest Orca worktree holding it is the
// source, and a directory outside every worktree is refused before Orca is asked.
func TestOrcaWorktreeByDirectory(t *testing.T) {
	w := orcaWorktreeNode(t)
	child := filepath.Join(w.dir, "other")
	runPullGit(t, w.repo, "worktree", "add", "-b", "other", "--", child)
	childID := "repo1::" + child
	w.o.SetWorktrees(orcarttest.Worktree(w.src, w.repo, "refs/heads/dev"), orcarttest.Worktree(childID, child, "refs/heads/other"))
	sub := mkdir(t, filepath.Join(child, "pkg"))
	prep, err := request(t, w.n, "worktree.prepare", map[string]any{"cwd": sub})
	if err != nil || prep["branch"] != "other" {
		t.Fatalf("prepare = %v, %v", prep, err)
	}
	if _, err := request(t, w.n, "worktree.create", map[string]any{"cwd": sub, "branch": "feat-c",
		"path": filepath.Join(w.dir, "feat-c")}); err != nil {
		t.Fatal(err)
	}
	if got := w.o.Params("worktree.create"); len(got) != 1 || got[0]["parentWorktree"] != "id:"+childID ||
		got[0]["baseBranch"] != "other" {
		t.Errorf("worktree.create params %v", got)
	}
	outside := mkdir(t, filepath.Join(w.home, "notes"))
	if _, err := request(t, w.n, "worktree.create", map[string]any{"cwd": outside, "branch": "feat-d",
		"path": filepath.Join(w.dir, "feat-d")}); err == nil || !strings.Contains(err.Error(), "不在") {
		t.Errorf("a directory outside every workspace: err = %v", err)
	}
	if n := w.o.Count("worktree.create"); n != 1 {
		t.Errorf("Orca was asked %d times", n)
	}
}

// A workspace Orca does not list (or another machine's) is not Orca's to branch from.
func TestOrcaWorktreeUnknownWorkspace(t *testing.T) {
	w := orcaWorktreeNode(t)
	w.o.SetWorktrees(orcarttest.Worktree(w.src, w.repo, "refs/heads/dev"))
	if _, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": "repo1::/nowhere", "branch": "b",
		"path": filepath.Join(w.dir, "b")}); err == nil {
		t.Error("created from a workspace Orca does not list")
	}
	if n := w.o.Count("worktree.create"); n != 0 {
		t.Errorf("Orca was asked %d times", n)
	}
}
