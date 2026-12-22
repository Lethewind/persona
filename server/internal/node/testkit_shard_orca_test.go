package node

import (
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal orca helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// orcaListed makes the fake list the source as the project's main checkout and the others as its children, as
// Orca 1.4.277's worktree.ps does.
func (w *orcaWorktreeFixture) orcaListed(children ...string) {
	main := orcarttest.Worktree(w.src, w.repo, "refs/heads/dev")
	main["isMainWorktree"], main["hostId"] = true, "local"
	trees := []map[string]any{main}
	for _, path := range children {
		c := orcarttest.Worktree("repo1::"+path, path, "refs/heads/"+branchOfPath(path))
		c["isMainWorktree"], c["hostId"], c["parentWorktreeId"] = false, "local", w.src
		trees = append(trees, c)
	}
	w.o.SetWorktrees(trees...)
}

// orcaBoxShown is what Claude's box shows after the writes, as Claude Code 2.1.331 takes them (checked live on Orca
// 1.4.284, #17042): suggestion shows (grey) while nothing is typed; a key or a paste goes in after the typed text;
// a backspace (DEL) deletes its last character; ctrl+k at the end changes nothing and ctrl+u deletes the last row
// (#19340); a carriage return submits the box and empties it, the suggestion gone.
func orcaBoxShown(writes []string, suggestion, typed string) string {
	for _, w := range writes {
		switch {
		case w == "\x7f":
			if r := []rune(typed); len(r) > 0 {
				typed = string(r[:len(r)-1])
			}
		case w == "\x0b":
		case w == "\x15":
			typed = typed[:strings.LastIndex(typed, "\n")+1]
		case w == "\r":
			typed, suggestion = "", ""
		case strings.HasPrefix(w, pasteStart):
			typed += strings.TrimSuffix(strings.TrimPrefix(w, pasteStart), pasteEnd)
		case strings.HasPrefix(w, "\x1b") || w == "\t":
		default:
			typed += w
		}
	}
	if typed == "" {
		return suggestion
	}
	return strings.TrimSpace(typed)
}

// orcaRead answers terminal.read with text and Orca's draft.
func orcaRead(text, draft string) map[string]any {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	t := map[string]any{"handle": "term_1", "status": "running", "source": "screen", "tail": lines}
	if draft != "" {
		t["draft"] = draft
	}
	return map[string]any{"terminal": t}
}

// orcaWritten is what went into term_1 so far, one string per write.
func orcaWritten(o *orcarttest.Fake) []string {
	var out []string
	for _, w := range o.Writes() {
		if w.Handle == "term_1" && !w.Close {
			out = append(out, w.Text)
		}
	}
	return out
}

const (
	orcaManualFooter = "  ⏸ manual mode on · ? for shortcuts"
	orcaEffortPicker = "❯ /effort\n" + "────────────────────────────────────────\n" + "  Effort\n" +
		"                             Faster                             Smarter\n" +
		"                             ──────────▲───────────────────────────────      Ultracode  off\n" +
		"                             low     medium     high     xhigh      max      Tab to toggle\n" +
		"  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel\n"
	orcaEffortDone = "❯ /effort\n  ⎿  Set effort level to medium (this session only): Balanced approach with standard implementation and testing\n"
)

// orcaClaudeScreen is a resting Claude Code 2.1.331 on Orca 1.4.277: its last turn, the box (its prompt row as Orca
// leaves it, the bare ❯) and the footer.
func orcaClaudeScreen(footer string) string {
	return " ▐▛███▛█   Claude Code v2.1.331\n▝▜██████▀  Opus 5.5 · API Usage Billing\n ▝▝   ▝▝   /work/repo\n" +
		"❯ again\n● Hello there, all done.\n✻ Churned for 0s · done 9:16 AM\n" + orcaRule + "\n❯\n" + orcaRule + "\n" + footer + "\n"
}

// wantGitWorktree: res is a Git worktree of the repository on branch at path, from base, which Orca holds as a project
// of its own (added<n>::<path>) listed under parent with a comment saying why; the source checkout is untouched.
func (w *orcaWorktreeFixture) wantGitWorktree(t *testing.T, res map[string]any, branch, path, base, parent string) {
	t.Helper()
	if str(res["path"]) != path || res["branch"] != branch || !strings.HasSuffix(str(res["workspace_id"]), "::"+path) ||
		!strings.HasPrefix(str(res["workspace_id"]), "added") || res["parent_workspace_id"] != parent {
		t.Fatalf("create = %v", res)
	}
	if branchOf(t, path) != branch || runPullGit(t, path, "rev-parse", "HEAD") != runPullGit(t, w.repo, "rev-parse", base) {
		t.Fatalf("the checkout at %s is not on %s from %s", path, branch, base)
	}
	if branchOf(t, w.repo) != "dev" {
		t.Fatal("the source checkout changed branch")
	}
	if got := w.o.Params("repo.add"); len(got) == 0 || got[len(got)-1]["path"] != path || got[len(got)-1]["kind"] != "git" {
		t.Fatalf("repo.add %v", got)
	}
	set := w.o.Params("worktree.set")
	if len(set) == 0 || set[len(set)-1]["worktree"] != "id:"+str(res["workspace_id"]) || set[len(set)-1]["parentWorktree"] != "id:"+parent ||
		!strings.Contains(str(set[len(set)-1]["comment"]), "文件夹项目") {
		t.Fatalf("worktree.set %v", set)
	}
	if inv := w.o.Invalid(); len(inv) != 0 {
		t.Fatalf("params Orca would refuse: %v", inv)
	}
}

// orcaProjects has the fake keep Orca's projects as Orca 1.4.284 does: repo.show tells each one's folder and kind,
// repo.add of a folder Orca does not hold makes a Git project whose one worktree is that checkout (id
// "<project id>::<path>", not the main checkout, on the branch git has there), and repo.rm forgets a project and its
// worktrees. kind is repo1's (the source's project): "folder", "git", or "" for an Orca whose repo.show says nothing;
// extra are more of its worktrees.
func (w *orcaWorktreeFixture) orcaProjects(kind string, extra ...map[string]any) {
	type project struct{ path, kind string }
	projects := map[string]project{"repo1": {w.repo, kind}}
	main := orcarttest.Worktree(w.src, w.repo, "refs/heads/dev")
	main["isMainWorktree"], main["hostId"] = true, "local"
	if kind == "folder" {
		main["branch"] = "" // Orca reads no Git state in a folder project
	}
	rows := append([]map[string]any{main}, extra...)
	w.o.SetWorktrees(rows...)
	w.o.Handle("repo.show", func(p map[string]any) any {
		id := strings.TrimPrefix(str(p["repo"]), "id:")
		pr, ok := projects[id]
		if !ok {
			return orcarttest.Refuse("selector_not_found", "Project not found")
		}
		repo := map[string]any{"id": id, "path": pr.path}
		if pr.kind != "" {
			repo["kind"] = pr.kind
		}
		return map[string]any{"repo": repo}
	})
	w.o.Handle("repo.add", func(p map[string]any) any {
		path := str(p["path"])
		for id, pr := range projects {
			if pr.path == path {
				return map[string]any{"repo": map[string]any{"id": id, "path": path, "kind": pr.kind}}
			}
		}
		id := fmt.Sprintf("added%d", len(projects))
		projects[id] = project{path, "git"}
		row := orcarttest.Worktree(id+"::"+path, path, "refs/heads/"+branchOfPath(path))
		row["isMainWorktree"], row["hostId"], row["repoId"], row["worktreeInstanceId"] = false, "local", id, id+"-instance"
		rows = append(rows, row)
		w.o.SetWorktrees(rows...)
		return map[string]any{"repo": map[string]any{"id": id, "path": path, "kind": "git"}}
	})
	w.o.Handle("repo.rm", func(p map[string]any) any {
		id := strings.TrimPrefix(str(p["repo"]), "id:")
		delete(projects, id)
		rows = slices.DeleteFunc(rows, func(r map[string]any) bool { return strings.HasPrefix(str(r["worktreeId"]), id+"::") })
		w.o.SetWorktrees(rows...)
		return map[string]any{"removed": true}
	})
}

// directoryWorkspace has the fake answer worktree.create as Orca does for a folder project, even one whose folder is a
// Git checkout (#13363): ok, with a directory-level workspace in that checkout at path (id
// "<repo id>::<path>::workspace:<uuid>", no branch, no head) and no git worktree add.
func (w *orcaWorktreeFixture) directoryWorkspace(path string) {
	w.o.Handle("worktree.create", func(map[string]any) any {
		return map[string]any{"worktree": map[string]any{"id": "repo1::" + path + "::workspace:eec1dd91-0000-4000-8000-000000000001",
			"path": path, "branch": "", "head": "", "isMainWorktree": false}}
	})
}

func (w *orcaWorktreeFixture) create(t *testing.T, branch string) (map[string]any, error) {
	t.Helper()
	return request(t, w.n, "worktree.create", map[string]any{"workspace_id": w.src, "branch": branch,
		"path": filepath.Join(w.dir, strings.ReplaceAll(branch, "/", "-"))})
}

func orcaWorktreeNode(t *testing.T) *orcaWorktreeFixture {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	n, _, o, _, home := orcaNode(t)
	repo := mkdir(t, filepath.Join(home, "proj"))
	runPullGit(t, repo, "init", "--initial-branch=main")
	runPullGit(t, repo, "commit", "--allow-empty", "-m", "first")
	runPullGit(t, repo, "branch", "spare")
	runPullGit(t, repo, "checkout", "-b", "dev")
	runPullGit(t, repo, "commit", "--allow-empty", "-m", "on dev only")
	w := &orcaWorktreeFixture{n: n, o: o, home: home, repo: repo, src: "repo1::" + repo, terminal: true,
		devHead: runPullGit(t, repo, "rev-parse", "HEAD"), dir: filepath.Join(home, "orca", "workspaces", "proj")}
	src := orcarttest.Worktree(w.src, repo, "refs/heads/dev")
	o.SetWorktrees(src)
	o.Handle("worktree.create", func(p map[string]any) any {
		name, branch, base := str(p["name"]), str(p["branchNameOverride"]), str(p["baseBranch"])
		if branch == "" {
			branch = "devuser/" + name
		}
		path := filepath.Join(w.dir, name)
		at, _ := branchCheckedOutAt(t.Context(), repo, branch)
		if _, err := os.Lstat(path); err == nil || at != "" {
			path = path + "-2"
			if p["branchIntent"] != "open-existing-v2" && p["branchIntent"] != "open-existing" {
				branch += "-2"
			} // Legacy naming may suffix the branch too.
		}
		args := []string{"worktree", "add", "-b", branch, "--", path}
		if base != "" {
			args = append(args, base)
		}
		if _, err := git(t.Context(), repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
			args = []string{"worktree", "add", "--", path, branch}
		}
		if out, err := gitRun(t.Context(), repo, gitOpTimeout, args...); err != nil {
			return orcarttest.Fail{Code: "git: " + out}
		}
		id := "repo1::" + path
		o.SetWorktrees(src, orcarttest.Worktree(id, path, "refs/heads/"+branch))
		if w.terminal {
			o.SetTerminals(orcarttest.Terminal("term_new", "tab-new", "leaf-new", id, path, "refs/heads/"+branch, "zsh", ""))
		}
		return map[string]any{"worktree": map[string]any{"id": id, "path": path, "branch": "refs/heads/" + branch}}
	})
	return w
}

type orcaWorktreeFixture struct {
	n        *Node
	o        *orcarttest.Fake
	home     string
	repo     string // the source workspace: the repository itself, on branch dev
	src      string // its Orca worktree id
	devHead  string
	terminal bool // the fake opens a terminal in each new worktree
	dir      string
}

func startLineIn(o *orcarttest.Fake) string {
	for _, w := range o.Writes() {
		if !w.Close && strings.Contains(w.Text, " && true "+shellQuote(startID)) {
			return w.Handle
		}
	}
	return ""
}

func isKept(n *Node, pane string) (until time.Time, kept bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	k, ok := n.keptStarts[pane]
	return k.until, ok && !k.taken
}

func keptOrcaStart(t *testing.T, used bool) (*Node, *orcaHost, *orcarttest.Fake, *host.Created, string) {
	t.Helper()
	withPaneShell(t, "/bin/bash")
	n, _, o, _, home := orcaNode(t)
	root := mkdir(t, filepath.Join(home, "proj"))
	o.SetWorktrees(orcarttest.Worktree("wt-proj", root, "refs/heads/main"))
	h := n.hosts.Get(host.Orca).(*orcaHost)
	c, err := h.CreateSpace(context.Background(), root, "kept")
	if err != nil {
		t.Fatal(err)
	}
	if used {
		if err := h.Run(context.Background(), c.Pane, "claude"); err != nil {
			t.Fatal(err)
		}
	}
	n.keepStartTab(h, c, "", "")
	withStartWaits(n, 100*time.Millisecond, 100*time.Millisecond)
	return n, h, o, c, root
}

func orcaTypedStarts(o *orcarttest.Fake) func() []string {
	var mu sync.Mutex
	var cmds []string
	o.Handle("terminal.send", func(p map[string]any) any {
		text, _ := p["text"].(string)
		_, line, _ := strings.Cut(strings.TrimSuffix(text, "\r"), " && ")
		if cmd, ok := startFileCommand(line); ok {
			mu.Lock()
			cmds = append(cmds, cmd)
			mu.Unlock()
		}
		return map[string]any{"send": map[string]any{"handle": p["terminal"], "accepted": true, "bytesWritten": len(text)}}
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(cmds)
	}
}

// orcaPlainNode is an Orca node with one plain terminal, term_1 (pane tab1:leaf1), listed once.
func orcaPlainNode(t *testing.T) (*Node, *orcarttest.Fake, *fakeProcs, *orcaHost) {
	t.Helper()
	n, _, o, procs, _ := orcaNode(t)
	o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", ""))
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x"))
	if err := n.refreshHosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	o.Reset()
	return n, o, procs, n.hosts.Get(host.Orca).(*orcaHost)
}

func withOrcaShell(t *testing.T, argv0 string) {
	t.Helper()
	old := processArgv
	processArgv = func(pid int) ([]string, error) {
		if pid == orcaShellPID {
			return []string{argv0}, nil
		}
		return nil, errors.New("no such process")
	}
	t.Cleanup(func() { processArgv = old })
}

// orcaShellPID is the shell process the fake Orca names in its evidence; withOrcaShell has processArgv name it.
const orcaShellPID = 7001

// staleScan makes Orca's last process scan older than orcaProcsMaxAge: the next lookup scans.
func staleScan(oh *orcaHost) {
	oh.mu.Lock()
	oh.procsAt = time.Now().Add(-time.Minute)
	oh.mu.Unlock()
}

// --- W10-1e5 codex cluster shared helpers (Refs #33387) ---
// Moved, not copied, from codex* shard-tagged test files so every shard compiles them.

func orcaCodexPreferenceSettings(args string) map[string]any {
	return map[string]any{
		"agentDefaultArgs":  map[string]string{"codex": args},
		"agentCmdOverrides": map[string]string{},
		"environmentNames":  map[string]any{},
	}
}

func orcaCodexPreferenceAnswer(settings map[string]any) map[string]any {
	return map[string]any{"settings": settings}
}

func assertNoOrcaSettingsMutations(t *testing.T, o *orcarttest.Fake) {
	t.Helper()
	for _, method := range []string{"settings.mutate", "settings.mutateAgentLaunch", "settings.update"} {
		if got := o.Count(method); got != 0 {
			t.Errorf("%s calls = %d, want zero", method, got)
		}
	}
}
