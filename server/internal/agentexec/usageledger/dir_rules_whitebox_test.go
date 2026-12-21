package usageledger

// White-box directory rules tests migrated verbatim from
// internal/node/usage_dirs_test.go (#33387, W10-1b1). The pure remote/config/
// cwd rules, the git-backed ResolveDir and the background DirBook are driven
// through the leaf API with test-local host ports.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ledgerGit runs git the node test's usageGit helper does, with the same
// identity/default-branch flags and isolated global config.
func ledgerGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com",
		"-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Every way of writing one repository's remote is one key; user names, passwords, tokens and ports never reach it,
// nor its name or host (#16530).
func TestUsageRemote(t *testing.T) {
	same := []string{
		"github.com:Acme/App.git",
		"https://github.com/Acme/App",
		"https://github.com/Acme/App.git/",
		"ssh://github.com:22/Acme/App.git",
		"ssh://ssh.github.com:443/acme/app",
		"git://github.com/acme/app.git",
		"https://www.github.com//Acme//App",
		"https://GITHUB.COM/acme/app",
	}
	for _, remote := range same {
		host, path, key, ok := Remote(remote)
		if !ok || key != "git:github.com/acme/app" || host != "github.com" || !strings.EqualFold(path, "acme/app") {
			t.Errorf("%s = %q %q %q %v", remote, host, path, key, ok)
		}
		for _, secret := range []string{"someone", "s3cret", "token", "22", "443"} {
			if strings.Contains(key+path+host, secret) {
				t.Errorf("%s leaked %q into %q %q %q", remote, secret, key, path, host)
			}
		}
	}
	if _, path, _, _ := Remote("github.com:Acme/App.git"); path != "Acme/App" {
		t.Errorf("name %q: the remote's own case", path)
	}
	// Elsewhere a path keeps its case; a self-hosted server over SSH on another port is the same as over HTTPS.
	for _, remote := range []string{"ssh://deploy@git.example.com:2222/Team/Tool.git", "https://git.example.com/Team/Tool",
		"deploy@git.example.com:Team/Tool.git", "https://someone:s3cret-token@git.example.com:8443/Team/Tool.git"} {
		host, path, key, ok := Remote(remote)
		if !ok || key != "git:git.example.com/Team/Tool" {
			t.Errorf("%s = %q %v", remote, key, ok)
		}
		for _, secret := range []string{"deploy", "someone", "s3cret", "token", "2222", "8443"} {
			if strings.Contains(key+path+host, secret) {
				t.Errorf("%s leaked %q into %q %q %q", remote, secret, key, path, host)
			}
		}
	}
	// Azure DevOps over SSH and HTTPS.
	_, _, a, _ := Remote("ssh.dev.azure.com:v3/Org/Project/Repo")
	_, _, b, _ := Remote("https://dev.azure.com/Org/Project/_git/Repo")
	if a != b || a != "git:dev.azure.com/org/project/_git/repo" {
		t.Errorf("azure %q %q", a, b)
	}
	for _, remote := range []string{"", "/srv/git/app.git", "../app.git", "./app", "~/repos/app.git", "file:///srv/git/app.git",
		"https://github.com/acme/app?token=x", "https://github.com/acme/app#frag", "ftp://example.com/app", "github.com/acme/app",
		"https://github.com/acme/../app", "https://github.com/acme/a pp", "host::path", "C:/repos/app", "https://[::1]/app"} {
		if _, _, key, ok := Remote(remote); ok {
			t.Errorf("%q = %q, want refused", remote, key)
		}
	}
}

func TestConfigRemote(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "config")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for body, want := range map[string]string{
		"[core]\n\tbare = false\n[remote \"fork\"]\n\turl = ssh://example.com/me/app.git\n[remote \"origin\"]\n\turl = https://github.com/acme/app\n": "origin https://github.com/acme/app",
		"[remote \"fork\"]\n\turl = a\n[remote \"upstream\"]\n\turl = b\n":                                                                            "upstream b",
		"[remote \"mine\"]\n\tURL = \"git@example.com:x/y.git\" ; a comment\n\turl = second\n":                                                        "mine git@example.com:x/y.git",
		"[core]\n\tbare = false\n": " ",
	} {
		if name, url, read := ConfigRemote(write(body)); !read || name+" "+url != want {
			t.Errorf("%q = %q %q %v, want %q", body, name, url, read, want)
		}
	}
	if _, _, read := ConfigRemote(filepath.Join(dir, "missing")); read {
		t.Error("a missing config was read")
	}
	// A huge config is read only so far: a remote past the limit is not seen, and nothing waits on it.
	if _, url, read := ConfigRemote(write("[core]\n" + strings.Repeat("# filler line\n", DirConfigMost/14+10) + "[remote \"origin\"]\n\turl = x\n")); !read || url != "" {
		t.Errorf("past the limit = %q", url)
	}
}

func TestFirstCwd(t *testing.T) {
	bindLedgerHost(t)
	for in, want := range map[string]string{
		`{"type":"mode"}` + "\n" + `{"parentUuid":null,"cwd":"/Users/me/code/app","message":{"content":"cd /tmp && \"cwd\":\"/x\""}}`: "/Users/me/code/app",
		`{"type":"session_meta","payload":{"id":"t","cwd":"/work/a \"quoted\" dir","originator":"codex"}}`:                            `/work/a "quoted" dir`,
		`{"type":"session","id":"s","cwd":"/srv/pi"}`:                                                                                 "/srv/pi",
		`{"message":{"content":"he said \"cwd\":\"/no\""}}`:                                                                           "",
		`{"cwd":"/cut-of`: "",
	} {
		if got := FirstCwd([]byte(in)); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}

// A start directory resolves to its repository's remote in any working tree and subfolder of it, a submodule to its
// own; without a remote to its root commit, without a commit to its folder; outside a repository to its folder, home
// to home; and what cannot be read is a folder, what is gone is not resolved (#16530).
func TestResolveUsageDir(t *testing.T) {
	bindLedgerHost(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ledgerTempRoots(t) // home is in the system's temporary folder; here it is not one
	ctx := context.Background()
	home := t.TempDir()
	resolve := func(dir string) proto.UsageDir {
		t.Helper()
		r, ok := ResolveDir(ctx, home, dir)
		if !ok {
			t.Fatalf("%s not resolved", dir)
		}
		return r
	}

	app := ledgerMkdir(t, home, "code", "app")
	ledgerGit(t, app, "init", "-q")
	ledgerGit(t, app, "remote", "add", "origin", "https://github.com/Acme/App.git")
	ledgerGit(t, app, "commit", "-q", "--allow-empty", "-m", "first")
	ledgerMkdir(t, app, "web")
	ledgerGit(t, app, "worktree", "add", "-q", filepath.Join(home, "code", "app-wt", "feature"))
	want := proto.UsageDir{Dir: "~/code/app", Project: "git:github.com/acme/app", Name: "Acme/App", Host: "github.com", Place: "~/code/app"}
	if r := resolve("~/code/app"); r != want {
		t.Fatalf("main checkout = %+v", r)
	}
	if r := resolve("~/code/app/web"); r.Project != want.Project || r.Place != "~/code/app" || r.Worktree {
		t.Fatalf("subfolder = %+v", r)
	}
	if r := resolve("~/code/app-wt/feature"); r.Project != want.Project || r.Place != "~/code/app-wt/feature" || !r.Worktree {
		t.Fatalf("linked worktree = %+v", r)
	}
	// Absolute, as a transcript outside home would name it.
	if r := resolve(app); r.Project != want.Project || r.Dir != app {
		t.Fatalf("absolute = %+v", r)
	}

	// A submodule's checkout is its own repository (its git dir in the parent's .git/modules).
	lib := ledgerMkdir(t, app, "lib")
	modules := ledgerMkdir(t, app, ".git", "modules", "lib")
	if err := os.WriteFile(filepath.Join(lib, ".git"), []byte("gitdir: ../.git/modules/lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modules, "config"), []byte("[remote \"origin\"]\n\turl = git@gitlab.example.com:Team/Lib.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := resolve("~/code/app/lib"); r.Project != "git:gitlab.example.com/Team/Lib" || r.Name != "Team/Lib" || r.Place != "~/code/app/lib" {
		t.Fatalf("submodule = %+v", r)
	}

	// No remote: the root commit, the same for a copy on another machine.
	local := ledgerMkdir(t, home, "scratch")
	ledgerGit(t, local, "init", "-q")
	ledgerGit(t, local, "commit", "-q", "--allow-empty", "-m", "first")
	root := ledgerGit(t, local, "rev-list", "--max-parents=0", "HEAD")
	if r := resolve("~/scratch"); r.Project != "local:"+root || r.Name != "scratch" || r.Host != "" {
		t.Fatalf("no remote = %+v", r)
	}
	fresh := ledgerMkdir(t, home, "Fresh")
	ledgerGit(t, fresh, "init", "-q")
	if r := resolve("~/Fresh"); r.Project != "local:dir:fresh" || r.Name != "Fresh" {
		t.Fatalf("no commit = %+v", r)
	}
	// An alias (insteadOf) is what git makes of it.
	tool := ledgerMkdir(t, home, "tool")
	ledgerGit(t, tool, "init", "-q")
	ledgerGit(t, tool, "config", "url.https://github.com/.insteadOf", "gh:")
	ledgerGit(t, tool, "remote", "add", "origin", "gh:acme/tool")
	if r := resolve("~/tool"); r.Project != "git:github.com/acme/tool" || r.Name != "acme/tool" {
		t.Fatalf("alias = %+v", r)
	}

	// Not in a repository: the folder; the home folder: home.
	ledgerMkdir(t, home, "Documents", "Trip")
	if r := resolve("~/Documents/Trip"); r != (proto.UsageDir{Dir: "~/Documents/Trip", Project: "folder:trip", Name: "Trip", Place: "~/Documents/Trip"}) {
		t.Fatalf("folder = %+v", r)
	}
	if r := resolve("~"); r != (proto.UsageDir{Dir: "~", Project: "home", Place: "~"}) {
		t.Fatalf("home = %+v", r)
	}
	// A broken .git file is no repository.
	broken := ledgerMkdir(t, home, "broken")
	if err := os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: /nowhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := resolve("~/broken"); r.Project != "folder:broken" {
		t.Fatalf("broken = %+v", r)
	}
	// A repository whose config cannot be read is a folder.
	if os.Geteuid() != 0 {
		locked := ledgerMkdir(t, home, "locked")
		ledgerGit(t, locked, "init", "-q")
		if err := os.Chmod(filepath.Join(locked, ".git", "config"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(locked, ".git", "config"), 0o644) })
		if r := resolve("~/locked"); r.Project != "folder:locked" {
			t.Fatalf("unreadable = %+v", r)
		}
	}
	// Gone: not resolved, so the manager keeps what it was.
	if _, ok := ResolveDir(ctx, home, "~/gone"); ok {
		t.Fatal("a missing directory resolved")
	}

	// Dotfiles in git at home: home is that repository, a folder in it is its own.
	ledgerGit(t, home, "init", "-q")
	ledgerGit(t, home, "remote", "add", "origin", "https://github.com/me/dotfiles.git")
	if r := resolve("~"); r.Project != "git:github.com/me/dotfiles" {
		t.Fatalf("home with dotfiles = %+v", r)
	}
	if r := resolve("~/Documents/Trip"); r.Project != "folder:trip" {
		t.Fatalf("a folder under dotfiles = %+v", r)
	}
	if r := resolve("~/code/app"); r.Project != want.Project {
		t.Fatalf("a repository under dotfiles = %+v", r)
	}
}

// A temporary folder resolves like any directory when a repository was made in it: a worktree added there, a clone,
// a repository with a first commit and no remote. In no repository, in one at the temporary folder's top, in one with
// no commit or a broken .git, and gone, it is temp: no name and no place, so the apps show one "Temporary folders"
// (#16827).
func TestResolveUsageDirTemp(t *testing.T) {
	bindLedgerHost(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ctx := context.Background()
	base := t.TempDir()
	home, tmp, other := ledgerMkdir(t, base, "home"), ledgerMkdir(t, base, "tmp"), ledgerMkdir(t, base, "var-tmp")
	ledgerTempRoots(t, tmp, other)
	resolve := func(dir string) proto.UsageDir {
		t.Helper()
		r, ok := ResolveDir(ctx, home, dir)
		if !ok {
			t.Fatalf("%s not resolved", dir)
		}
		return r
	}
	isTemp := func(dir string) {
		t.Helper()
		if r := resolve(dir); r != (proto.UsageDir{Dir: dir, Project: "temp"}) {
			t.Errorf("%s = %+v, want temp", dir, r)
		}
	}

	app := ledgerMkdir(t, home, "code", "app")
	ledgerGit(t, app, "init", "-q")
	ledgerGit(t, app, "remote", "add", "origin", "https://github.com/Acme/App.git")
	ledgerGit(t, app, "commit", "-q", "--allow-empty", "-m", "first")
	lane := filepath.Join(tmp, "app-lane-x")
	ledgerGit(t, app, "worktree", "add", "-q", lane)
	if r := resolve(lane); r.Project != "git:github.com/acme/app" || r.Name != "Acme/App" || !r.Worktree || r.Place != ledgerRealPath(lane) {
		t.Fatalf("worktree in a temporary folder = %+v", r)
	}
	ledgerMkdir(t, lane, "web")
	if r := resolve(filepath.Join(lane, "web")); r.Project != "git:github.com/acme/app" || r.Place != ledgerRealPath(lane) {
		t.Fatalf("a folder in it = %+v", r)
	}
	clone := ledgerMkdir(t, tmp, "clone-y")
	ledgerGit(t, clone, "init", "-q")
	ledgerGit(t, clone, "remote", "add", "origin", "git@gitlab.example.com:Team/Tool.git")
	if r := resolve(clone); r.Project != "git:gitlab.example.com/Team/Tool" || r.Worktree || r.Place != ledgerRealPath(clone) {
		t.Fatalf("repository in a temporary folder = %+v", r)
	}
	local := ledgerMkdir(t, tmp, "local-z")
	ledgerGit(t, local, "init", "-q")
	ledgerGit(t, local, "commit", "-q", "--allow-empty", "-m", "first")
	if r := resolve(local); r.Project != "local:"+ledgerGit(t, local, "rev-list", "--max-parents=0", "HEAD") || r.Name != "local-z" {
		t.Fatalf("no remote = %+v", r)
	}

	isTemp(ledgerMkdir(t, tmp, "scratch-1"))
	fresh := ledgerMkdir(t, tmp, "fresh-2")
	ledgerGit(t, fresh, "init", "-q")
	isTemp(fresh) // no commit: only its folder's name to know it by
	broken := ledgerMkdir(t, tmp, "broken-3")
	if err := os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: /nowhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	isTemp(broken)
	isTemp(filepath.Join(tmp, "gone-4"))
	ledgerGit(t, other, "init", "-q") // a repository at a temporary folder's top: every folder in it would be one project
	ledgerGit(t, other, "remote", "add", "origin", "https://github.com/acme/stray.git")
	isTemp(ledgerMkdir(t, other, "inside-5"))
	// Outside the temporary folders, as before: a folder is its own, a gone one is not resolved.
	if r := resolve(ledgerMkdir(t, base, "Trip")); r.Project != "folder:trip" {
		t.Fatalf("folder = %+v", r)
	}
	if _, ok := ResolveDir(ctx, home, "~/gone"); ok {
		t.Fatal("a missing directory outside the temporary folders resolved")
	}
}

// The resolver resolves each directory once, in the background; a report takes what is new, a whole window all.
func TestUsageDirsResolver(t *testing.T) {
	u := NewDirBook("/home/me")
	calls := map[string]int{}
	resolved := make(chan string, 8)
	u.Resolve = func(_ context.Context, _, dir string) (proto.UsageDir, bool) {
		calls[dir]++
		defer func() { resolved <- dir }()
		return proto.UsageDir{Dir: dir, Project: "folder:" + dir[2:]}, dir != "~/gone"
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go u.Run(ctx)
	for _, d := range []string{"~/a", "~/b", "~/a", "~/gone", proto.UsageDirAssistant, ""} {
		u.Want(d)
	}
	for range 3 { // ~/a, ~/b and ~/gone, each once
		select {
		case <-resolved:
		case <-time.After(5 * time.Second):
			t.Fatal("not resolved")
		}
	}
	got := u.Take(false)
	if len(got) != 2 || got[0].Dir != "~/a" || got[1].Dir != "~/b" {
		t.Fatalf("taken %+v", got)
	}
	if again := u.Take(false); len(again) != 0 {
		t.Fatalf("taken again %+v", again)
	}
	if all := u.Take(true); len(all) != 2 {
		t.Fatalf("all %+v", all)
	}
	cancel()
	if calls["~/a"] != 1 || calls[proto.UsageDirAssistant] != 0 {
		t.Fatalf("calls %v", calls)
	}
}

// With directories kept, one minute of one model in two directories is two buckets, and a report carries what the
// directories resolved to.
func TestUsageMeterByDir(t *testing.T) {
	bindLedgerHost(t)
	dir := t.TempDir()
	now := time.Now().UTC()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := write("a.jsonl", ledgerClaudeReply(now, "ra", "claude-opus-5-5", 1, 0, 0, 10))
	b := write("b.jsonl", ledgerClaudeReply(now, "rb", "claude-opus-5-5", 1, 0, 0, 20))
	m := NewMeter()
	m.Dirs = NewDirBook(dir)
	m.Dirs.Done = []proto.UsageDir{{Dir: "~/code/a", Project: "folder:a", Name: "a", Place: "~/code/a"}}
	m.FileDir = func(f Path) string {
		if f.Path == a {
			return "~/code/a"
		}
		return "~/code/b"
	}
	cutoff := now.Add(-Window)
	ledgerScan(t, m, a, cutoff)
	ledgerScan(t, m, b, cutoff)
	minute := now.Unix() / 60 * 60
	ka, kb := Key{Minute: minute, Model: "claude-opus-5-5", Launcher: "", Agent: "claude", Dir: "~/code/a"}, Key{Minute: minute, Model: "claude-opus-5-5", Launcher: "", Agent: "claude", Dir: "~/code/b"}
	if m.Buckets[ka] == nil || m.Buckets[ka].Output != 10 || m.Buckets[ka].Dir != "~/code/a" || m.Buckets[kb] == nil || m.Buckets[kb].Output != 20 {
		t.Fatalf("buckets %+v", m.Buckets)
	}
	params, ok := ledgerReportMap(m, now)
	raw, _ := json.Marshal(params)
	if !ok || !strings.Contains(string(raw), `"dirs":[{"dir":"~/code/a","project":"folder:a"`) {
		t.Fatalf("report %s", raw)
	}
	// A meter that does not keep directories (an older manager) sends none, and its buckets name none.
	plain := NewMeter()
	ledgerScan(t, plain, a, cutoff)
	params, _ = ledgerReportMap(plain, now)
	raw, _ = json.Marshal(params)
	if strings.Contains(string(raw), `"dir`) {
		t.Fatalf("plain report %s", raw)
	}
}
