//go:build !node_shard || node_extgate

package node

import (
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"

	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// portRepo is a repository with one commit on main, and git configured only for the test.
func portRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	repo := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "add", "app.txt")
	runPullGit(t, repo, "commit", "-m", "first")
	return repo
}

// addPortWorktree adds a worktree of repo on a new branch, in a folder beside the repository.
func addPortWorktree(t *testing.T, repo, branch string) string {
	t.Helper()
	dir := filepath.Join(filepath.Dir(repo), strings.ReplaceAll(branch, "/", "-"))
	runPullGit(t, repo, "worktree", "add", "-b", branch, "--", dir)
	return dir
}

// A key's own block is the same every time, and every block lies in 20000-29999 on a block boundary.
// Real worktrees: each linked worktree (and any folder inside it) gets its own block and the three variables; the
// main checkout and a folder outside any repository get none.
func TestWorktreePortEnvOnRealWorktrees(t *testing.T) {
	ctx := context.Background()
	repo := portRepo(t)
	one := addPortWorktree(t, repo, "task/todo_one")
	two := addPortWorktree(t, repo, "task/todo_two")
	if err := os.MkdirAll(filepath.Join(one, "web"), 0o755); err != nil {
		t.Fatal(err)
	}

	if env := localws.WorktreePortEnv(ctx, repo); env != nil {
		t.Errorf("the main checkout: %v", env)
	}
	if env := localws.WorktreePortEnv(ctx, t.TempDir()); env != nil {
		t.Errorf("outside a repository: %v", env)
	}
	if env := localws.WorktreePortEnv(ctx, "relative/path"); env != nil {
		t.Errorf("a relative path: %v", env)
	}
	e1, e2 := envMap(localws.WorktreePortEnv(ctx, one)), envMap(localws.WorktreePortEnv(ctx, two))
	p1, _ := strconv.Atoi(e1["PERSONA_PORT"])
	p2, _ := strconv.Atoi(e2["PERSONA_PORT"])
	if p1 < localws.WorktreePortFirst || p1 > localws.WorktreePortLast || p2 < localws.WorktreePortFirst || p2 > localws.WorktreePortLast {
		t.Fatalf("ports %v %v", e1, e2)
	}
	if p1/localws.WorktreePortBlockSize == p2/localws.WorktreePortBlockSize {
		t.Fatalf("two worktrees share a block: %v %v", e1, e2)
	}
	if e1["PORT"] != e1["PERSONA_PORT"] || e1["PERSONA_PORT_RANGE"] != localws.WorktreePortRange(p1) {
		t.Fatalf("variables %v", e1)
	}
	if sub := envMap(localws.WorktreePortEnv(ctx, filepath.Join(one, "web"))); sub["PERSONA_PORT"] != e1["PERSONA_PORT"] {
		t.Fatalf("a folder inside the worktree: %v, the worktree: %v", sub, e1)
	}
	// deterministic: asked again, the same; the expected block from the keys alone
	if again := envMap(localws.WorktreePortEnv(ctx, one)); again["PERSONA_PORT"] != e1["PERSONA_PORT"] {
		t.Fatalf("again %v, before %v", again, e1)
	}
	slots := localws.AssignWorktreePortSlots([]string{"task/todo_one", "task/todo_two"})
	if p1 != localws.WorktreePortBase(slots["task/todo_one"]) {
		t.Fatalf("port %d, want %d", p1, localws.WorktreePortBase(slots["task/todo_one"]))
	}

	// a start tab's environment there carries them after the usual start variables; the main checkout's is unchanged
	nodeDir := t.TempDir()
	start := startShellEnvAt(ctx, nodeDir, one)
	base := startShellEnvFor(nodeDir)
	if !slices.Equal(start[:len(base)], base) || !slices.Equal(start[len(base):], localws.WorktreePortEnv(ctx, one)) {
		t.Fatalf("start env %v", start)
	}
	if got := startShellEnvAt(ctx, nodeDir, repo); !slices.Equal(got, base) {
		t.Fatalf("main checkout's start env %v", got)
	}
	// they reach the Agent: the typed start line unsets neither them nor anything of theirs
	for _, name := range append(agentUnsetNames(), startupOnlyEnv...) {
		if name == "PERSONA_PORT" || name == "PERSONA_PORT_RANGE" || name == "PORT" {
			t.Fatalf("%s is unset before the Agent starts", name)
		}
	}
}

// worktree.status reports the block as metadata for a linked worktree on a terminal host, and none for the main
// checkout.
func TestWorktreeStatusReportsPorts(t *testing.T) {
	w := worktreeNode(t)
	ctx := context.Background()
	a, err := w.n.worktreeAdd(ctx, "", w.repo, "", "Port check")
	if err != nil {
		t.Fatal(err)
	}
	st, err := w.n.worktreeStatus(ctx, "", a.Path)
	if err != nil || !st.Worktree {
		t.Fatalf("status %+v %v", st, err)
	}
	want, ok := localws.WorktreePort(ctx, a.Path)
	if !ok || st.Port != want || st.PortRange != localws.WorktreePortRange(want) {
		t.Fatalf("status port %d %q, want %d", st.Port, st.PortRange, want)
	}
	if main, err := w.n.worktreeStatus(ctx, "", w.repo); err != nil || main.Port != 0 || main.PortRange != "" {
		t.Fatalf("main checkout status %+v %v", main, err)
	}
}

// A start in a linked worktree opens its tab with the ports in the shell's environment (herdr's workspace.create env).
// callerGit is the git on PATH when the test binary started, before any fixture narrowed PATH.
var callerGit, callerGitErr = exec.LookPath("git")

// keepCallerGit puts the caller's git (callerGit) first on PATH, alone in a folder of its own, for a test whose fixture
// narrowed PATH to <fake bin>:/usr/bin:/bin (fakeClaudeHomeFiles): the git there can be older than the caller's, as
// a system 2.20 beside a newer one in ~/.local/bin. It skips the test when that git is older than major.minor.
func keepCallerGit(t *testing.T, major, minor int) {
	t.Helper()
	if callerGitErr != nil {
		t.Skipf("no git on PATH: %v", callerGitErr)
	}
	out, err := exec.Command(callerGit, "--version").Output()
	if err != nil {
		t.Fatalf("%s --version: %v", callerGit, err)
	}
	var gotMajor, gotMinor int
	if _, err := fmt.Sscanf(string(out), "git version %d.%d", &gotMajor, &gotMinor); err != nil {
		t.Fatalf("%s --version said %q: %v", callerGit, out, err)
	}
	if gotMajor < major || gotMajor == major && gotMinor < minor {
		t.Skipf("%s is git %d.%d; this test needs git %d.%d or newer", callerGit, gotMajor, gotMinor, major, minor)
	}
	dir := t.TempDir()
	if err := os.Symlink(callerGit, filepath.Join(dir, filepath.Base(callerGit))); err != nil {
		t.Skipf("cannot put %s on the test's PATH: %v", callerGit, err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestStartTabInWorktreeCarriesPorts(t *testing.T) {
	useSignedInClaudeProbe(t)
	keepCallerGit(t, 2, 28) // `git init --initial-branch`
	withPaneShell(t, "/bin/zsh")
	n, f, home := herdrNode(t)
	withStartWaits(n, 200*time.Millisecond, 200*time.Millisecond) // the fake shell never runs claude
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	repo := mkdir(t, filepath.Join(home, "proj"))
	runPullGit(t, repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "add", "app.txt")
	runPullGit(t, repo, "commit", "-m", "first")
	wt := filepath.Join(home, "task-todo_ports")
	runPullGit(t, repo, "worktree", "add", "-b", "task/todo_ports", "--", wt)

	f.reply("workspace.list", map[string]any{"workspaces": []any{}})
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w7"},
		"tab": map[string]any{"tab_id": "w7:t1"}, "root_pane": map[string]any{"pane_id": "w7:p1"}})
	_, _ = request(t, n, "session.start", map[string]any{"cwd": wt, "launcher": "claude"})
	spaces := callsOf(f, "workspace.create")
	if len(spaces) == 0 {
		t.Fatalf("workspace.create %v", f.trace("workspace.create"))
	}
	env := spawnEnvOf(spaces[0])
	want := envMap(localws.WorktreePortEnv(context.Background(), wt))
	if len(want) != 3 {
		t.Fatalf("no ports for the worktree: %v", want)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("workspace.create env %s=%v, want %s (env %v)", k, env[k], v, env)
		}
	}
	if env["PERSONA_AGENT"] != "1" {
		t.Errorf("the Agent mark is missing: %v", env)
	}
}
