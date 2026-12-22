package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// Universal workspace helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// pollRepo keeps optional Git decoration stable before a poll test changes its transcript or workflow. Otherwise
// a cold Git lookup can produce an unrelated sessions.changed on the next tick.
func pollRepo(t *testing.T) string {
	t.Helper()
	cwd := physicalTempDir(t)
	writeGitFile(t, filepath.Join(cwd, ".git", "HEAD"), "ref: refs/heads/main\n")
	if got := awaitGitPlace(t, gitops.GitPlaces, cwd); !got.EqualPlace(gitops.NewPlace(cwd, cwd, "main")) {
		t.Fatalf("poll repository: %+v", got)
	}
	return cwd
}

func mustRel(t *testing.T, base, p string) string {
	t.Helper()
	r, err := filepath.Rel(base, p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// branchOfPath is the branch the fake checked out at path (orcaWorktreeNode's worktree.create).
func branchOfPath(path string) string {
	out, err := git(context.Background(), path, "branch", "--show-current")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// W10-1e2 shared runtime/extgate test harness moved from cluster files so every shard compiles (Refs #33387).

// catalog is the node's workspaces.list, by source id.
func catalog(t *testing.T, n *Node) map[string]proto.Workspace {
	t.Helper()
	raw, err := nodeCall(t, n, "workspaces.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var res proto.WorkspacesResponse
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	out := map[string]proto.Workspace{}
	for _, w := range res.Workspaces {
		out[w.SourceID] = w
	}
	return out
}

func branchOf(t *testing.T, dir string) string { return runPullGit(t, dir, "branch", "--show-current") }

// createdFromCwd: worktree.create went to herdr once, from the repository's own folder (--cwd) rather than a workspace,
// and no plain workspace was opened: herdr's worktree workspace carries its repository (repo_key), so the sidebar files
// it under that repository; a plain one carried only the repository's name as its label.
func createdFromCwd(t *testing.T, w worktreeFixture, repo string) {
	t.Helper()
	calls := w.f.trace("worktree.create")
	if len(calls) != 1 || len(w.f.trace("workspace.create")) != 0 {
		t.Fatalf("must use herdr's worktree create and no plain workspace: worktree.create %v, workspace.create %d",
			calls, len(w.f.trace("workspace.create")))
	}
	if !strings.Contains(calls[0], `"cwd":`) || !strings.Contains(calls[0], filepath.Base(repo)) || strings.Contains(calls[0], `"workspace_id"`) {
		t.Fatalf("must name the requested repository's folder, not a workspace: %s", calls[0])
	}
}

func resolved(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// resolved is dir as git names it: its symlinks resolved (on macOS the temporary directories are under /var, a link
// to /private/var, #2650).
// sameOnDisk reports whether a and b name the same place, links resolved, as far as each exists: paths the node reports
// as found on disk (/private/tmp on macOS) and those a test spelled (/tmp) compare equal, a missing tail lexically.
func sameOnDisk(a, b string) bool {
	canon := func(p string) string {
		p = filepath.Clean(p)
		rest := ""
		for dir := p; ; dir = filepath.Dir(dir) {
			if r, err := filepath.EvalSymlinks(dir); err == nil {
				return filepath.Join(r, rest)
			}
			if parent := filepath.Dir(dir); parent == dir {
				return p
			}
			rest = filepath.Join(filepath.Base(dir), rest)
		}
	}
	return a != "" && b != "" && canon(a) == canon(b)
}

type worktreeFixture struct {
	n    *Node
	f    *fakeHerdr
	home string
	repo string // the repository of workspace w1
}

// worktreeNode is a node on a fake herdr whose workspace w1 is a real repository (branch main, one commit, a second
// local branch "spare"). The fake's worktree.create does what herdr does: a real `git worktree add`.
func worktreeNode(t *testing.T) worktreeFixture {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	setWorktreeSupport(t, true)
	streamingHerdr()
	n, f, home := herdrNode(t)
	repo := mkdir(t, filepath.Join(home, "proj"))
	runPullGit(t, repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "add", "app.txt")
	runPullGit(t, repo, "commit", "-m", "first")
	runPullGit(t, repo, "branch", "spare")
	f.reply("session.snapshot", snapshot(
		[]any{map[string]any{"workspace_id": "w1", "label": "proj", "number": 1, "branch": "main"}},
		[]any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "1", "number": 1}},
		nil, []any{map[string]any{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": repo}},
	))
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj", "number": 1}}})
	f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"workspace_id": "w1", "pane_id": "w1:p1", "cwd": repo}}})
	f.handle("worktree.create", func(p map[string]any) any {
		path, branch := str(p["path"]), str(p["branch"])
		args := []string{"worktree", "add", "-b", branch, "--", path}
		if _, err := git(t.Context(), repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
			args = []string{"worktree", "add", "--", path, branch}
		} else if base := str(p["base"]); base != "" {
			args = append(args, base)
		}
		if out, err := gitRun(t.Context(), repo, gitOpTimeout, args...); err != nil {
			return herdrFail{Code: "worktree_create_failed", Message: "Preparing worktree\n" + out}
		}
		return map[string]any{
			"workspace": map[string]any{"workspace_id": "w2", "label": "proj", "number": 2},
			"tab":       map[string]any{"tab_id": "w2:t1"}, "root_pane": map[string]any{"pane_id": "w2:p1"},
			"worktree": map[string]any{"path": path, "branch": branch},
		}
	})
	f.handle("workspace.create", func(p map[string]any) any {
		return map[string]any{
			"workspace": map[string]any{"workspace_id": "w3", "label": str(p["label"]), "number": 3},
			"tab":       map[string]any{"tab_id": "w3:t1"}, "root_pane": map[string]any{"pane_id": "w3:p1"},
		}
	})
	listSessions(t, n)
	f.reset()
	return worktreeFixture{n: n, f: f, home: home, repo: repo}
}

// setWorktreeSupport decides whether the fake herdr "has" the worktree command, for this test only.
func setWorktreeSupport(t *testing.T, ok bool) {
	t.Helper()
	worktreeSupport.Set("", ok)
	t.Cleanup(func() { worktreeSupport.Clear("") })
}

func sharedStoreRequest(t *testing.T, home, upstream, name, branch string) taskworkspace.Request {
	t.Helper()
	plan := workspacePlan(t, home, repository.LayoutRoot, upstream)
	plan.Source.TodoID = "todo_" + name
	plan.Source.Repositories.TodoID = plan.Source.TodoID
	plan.Source.TaskBranch = branch
	resolved := workspacenaming.Resolve(plan.Source, plan.Node)
	if resolved.Plan == nil {
		t.Fatal(resolved)
	}
	return taskworkspace.Request{WorkspaceID: "ws_" + name, OperationID: "op_" + name, Plan: *resolved.Plan}
}

// seedLegacyWorkspace writes the pre-shared-store layout before preparation.
func seedLegacyWorkspace(t *testing.T, n *Node, req taskworkspace.Request, identities map[string]string) string {
	t.Helper()
	storage := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID))
	if err := os.MkdirAll(storage, 0700); err != nil {
		t.Fatal(err)
	}
	if identities == nil {
		identities = make(map[string]string)
	}
	j := workspaceJournal{
		Record: taskworkspace.Record{
			SchemaVersion: 1, Plan: req.Plan, State: "preparing", WorkspaceID: req.WorkspaceID,
			OperationID: req.OperationID, InputDigest: taskworkspace.InputKey(req.Plan),
		},
		Identities: identities,
	}
	for i, repo := range req.Plan.Repositories {
		j.Repositories = append(j.Repositories, taskworkspace.Instance{
			RepoID: repo.RepoID, Input: req.Plan.Source.Repositories.Repositories[i],
			RelativePath: repo.RelativePath, Path: repo.AbsolutePath, TaskBranch: repo.TaskBranch, State: "pending",
			CommonDir: filepath.Join(storage, "git", taskworkspace.Hash(repo.RepoID)+".git"),
		})
	}
	receipt := filepath.Join(storage, "receipt.json")
	if err := localws.WriteReceipt(receipt, &j); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func reclaimWorkspace(t *testing.T, layout repository.Layout, upstreams ...string) (*Node, *fakeHerdr, taskworkspace.Request, taskworkspace.Record) {
	t.Helper()
	streamingHerdr()
	stubProcesses(t, func(context.Context, string) (bool, error) { return false, nil })
	n, host, home := herdrNode(t)
	host.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	plan := workspacePlan(t, resolved(t, home), layout, upstreams...)
	// The Manager sends back the plan the node resolved: it names the node's home as the node spells it and only the
	// workspace paths as they are on disk, which differ where home is under a link (/tmp on macOS).
	if own := n.localWorkspace().ResolveWorkspacePlan(plan.Source).Plan; own != nil {
		plan = *own
	}
	req := taskworkspace.Request{WorkspaceID: "ws_reclaim", OperationID: "op_reclaim", Plan: plan}
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || ready.Error != nil {
		t.Fatalf("prepare: %+v", ready)
	}
	req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 10}
	return n, host, req, ready
}

func pluginWorktreeHomeExcludes(t *testing.T, home string) []string {
	t.Helper()
	var paths []string
	for _, h := range homeSpellings(t, home) {
		paths = append(paths, filepath.Join(h, ".claude", "CLAUDE.md"),
			filepath.Join(h, ".claude", "AGENTS.md"), filepath.Join(h, ".claude", "rules", "**"))
	}
	return paths
}

func workspaceJournalAt(t *testing.T, n *Node, workspaceID string) (string, workspaceJournal) {
	t.Helper()
	path := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(workspaceID), "receipt.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var journal workspaceJournal
	if err := json.Unmarshal(raw, &journal); err != nil {
		t.Fatal(err)
	}
	return path, journal
}

func workspaceRemote(t *testing.T, branch string) string {
	t.Helper()
	dir := workspaceTemp(t)
	workspaceGit(t, dir, "init", "-b", branch)
	workspaceGit(t, dir, "config", "user.name", "Example")
	workspaceGit(t, dir, "config", "user.email", "me@example.com")
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, dir, "add", ".")
	workspaceGit(t, dir, "commit", "-m", "Initial")
	return dir
}

func workspaceCall(t *testing.T, n *Node, method string, req taskworkspace.Request) taskworkspace.Record {
	t.Helper()
	raw, _ := json.Marshal(req)
	out, err := n.handle(t.Context(), "task.workspace."+method, raw)
	if err != nil {
		t.Fatal(err)
	}
	return out.(taskworkspace.Record)
}

// Decode the durable receipt independently of the local executor. This is
// also the shape older nodes can leave behind on a rolling upgrade.
type workspaceJournal struct {
	taskworkspace.Record
	Identities           map[string]string `json:"identities"`
	Tombstones           []string          `json:"tombstones"`
	InFlight             bool              `json:"in_flight"`
	LocalGitIdentity     string            `json:"local_git_identity,omitempty"`
	SharedGitIdentities  map[string]string `json:"shared_git_identities,omitempty"`
	LastGitStderrSummary string            `json:"last_git_stderr_summary,omitempty"`
}

func workspacePlan(t *testing.T, home string, layout repository.Layout, urls ...string) workspacenaming.Plan {
	t.Helper()
	rows := []repository.PreparationRepository{}
	for i, url := range urls {
		id := []string{"web", "api"}[i]
		identity, _ := repository.Parse("https://github.com/example/"+id, "")
		rows = append(rows, repository.PreparationRepository{RepoID: id, RequestedRef: repository.RequestedRef{Kind: "default"}, SourceSnapshot: repository.SourceSnapshot{Identity: identity, CloneURL: url}})
	}
	source := workspacenaming.Source{Manager: "example", TodoID: "todo_example", MachineID: "node_example", Title: "Example", PlannedAt: time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC), Timezone: "UTC", Rules: workspacenaming.Defaults(), Layout: layout, Repositories: repository.PreparationSnapshot{SchemaVersion: 1, Manager: "example", TodoID: "todo_example", Repositories: rows}}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: home, PersonaHome: filepath.Join(home, ".persona")})
	if preview.Plan == nil {
		t.Fatal(preview)
	}
	return *preview.Plan
}

func workspaceGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = taskworkspace.GitEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func workspaceTemp(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// inLoginShell runs script the way loginShell does (`<shell> -ic`), with defs as the shell's rc file and nothing else
// from this machine: zsh reads $ZDOTDIR/.zshrc, bash ~/.bashrc.
func inLoginShell(t *testing.T, shell, defs, script string) string {
	t.Helper()
	path, err := exec.LookPath(shell)
	if err != nil {
		t.Skip("no " + shell)
	}
	dir := t.TempDir()
	rc := map[string]string{"zsh": ".zshrc", "bash": ".bashrc"}[shell]
	if err := os.WriteFile(filepath.Join(dir, rc), []byte(defs), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), path, "-ic", script)
	cmd.Env = []string{"HOME=" + dir, "ZDOTDIR=" + dir, "PATH=/usr/bin:/bin", "USER=tester", "TERM=dumb"}
	out, _ := cmd.Output()
	return string(out)
}

func localWorkspaceSource(t *testing.T, n *Node, cwd, branch string) taskworkspace.LocalSource {
	t.Helper()
	raw, err := json.Marshal(taskworkspace.LocalSourceRequest{Cwd: cwd, TaskBranch: branch})
	if err != nil {
		t.Fatal(err)
	}
	out, err := n.handle(t.Context(), taskworkspace.LocalSourceMethod, raw)
	if err != nil {
		t.Fatal(err)
	}
	return out.(taskworkspace.LocalSource)
}

func localWorkspacePlan(t *testing.T, n *Node, source taskworkspace.LocalSource, branch string) workspacenaming.Plan {
	t.Helper()
	if source.Error != "" || source.Repository == nil {
		t.Fatalf("source lookup: %+v", source)
	}
	s := workspacePlan(t, n.home, repository.LayoutContainer).Source
	s.Layout, s.TaskBranch = repository.LayoutRoot, branch
	s.Rules = workspacenaming.Rules{BaseDirectory: "{home}/workspace", TaskDirectoryTemplate: "isolated/{task-id}", BranchTemplate: "review/{base-branch}/{task-id}"}
	var err error
	s.Repositories, err = repository.LocalSnapshot(s.Manager, s.TodoID, *source.Repository)
	if err != nil {
		t.Fatal(err)
	}
	got := namingGuardPreview(t, n, s)
	if got.Plan == nil {
		t.Fatal(got)
	}
	return *got.Plan
}
