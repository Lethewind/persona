package checkpointrewind

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// repoPort runs real Git in one test repository; Backup writes the pre-restore safety ref the way the node does.
type repoPort struct {
	t        *testing.T
	root     string
	base     string
	rootBase bool
}

func (p repoPort) Git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (p repoPort) GitDir(cwd string) (string, error) { return cwd, nil }

func (p repoPort) SessionCwd(string) string { return "" }

func (p repoPort) Lock(string) func() { return func() {} }

func (p repoPort) WorktreeBase(root string) string {
	if p.rootBase {
		return filepath.Join(filepath.Dir(p.base), filepath.Base(filepath.Clean(root)), "forks")
	}
	return p.base
}

func (p repoPort) Backup(ctx context.Context, cwd, _, ref string) (string, string, error) {
	idx := filepath.Join(p.t.TempDir(), "backup-index")
	env := []string{"GIT_INDEX_FILE=" + idx}
	if _, err := p.Git(ctx, cwd, env, "add", "-A"); err != nil {
		return "", "", err
	}
	tree, err := p.Git(ctx, cwd, env, "write-tree")
	if err != nil {
		return "", "", err
	}
	hash, err := p.Git(ctx, cwd, nil, "commit-tree", strings.TrimSpace(tree), "-m", "backup")
	if err != nil {
		return "", "", err
	}
	hash = strings.TrimSpace(hash)
	if _, err := p.Git(ctx, cwd, nil, "update-ref", ref, hash); err != nil {
		return "", "", err
	}
	return ref, hash, nil
}

func newRepo(t *testing.T) (string, repoPort) {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "test"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir, repoPort{t: t, root: dir, base: filepath.Join(t.TempDir(), "forks")}
}

func (p repoPort) write(name, text string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.root, name), []byte(text), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

// snapshot writes the working tree as a commit and points the turn ref at it, as a turn's capture does.
func (p repoPort) snapshot(turn int64) string {
	p.t.Helper()
	ctx := context.Background()
	idx := filepath.Join(p.t.TempDir(), "turn-index")
	env := []string{"GIT_INDEX_FILE=" + idx}
	if _, err := p.Git(ctx, p.root, env, "add", "-A"); err != nil {
		p.t.Fatal(err)
	}
	tree, err := p.Git(ctx, p.root, env, "write-tree")
	if err != nil {
		p.t.Fatal(err)
	}
	args := []string{"commit-tree", strings.TrimSpace(tree), "-m", "turn"}
	if turn > 1 {
		if parent, err := p.Git(ctx, p.root, nil, "rev-parse", "refs/persona/checkpoints/session-1/"+itoa(turn-1)); err == nil {
			args = append(args, "-p", strings.TrimSpace(parent))
		}
	}
	hash, err := p.Git(ctx, p.root, nil, args...)
	if err != nil {
		p.t.Fatal(err)
	}
	hash = strings.TrimSpace(hash)
	if _, err := p.Git(ctx, p.root, nil, "update-ref", RefName("session-1", turn), hash); err != nil {
		p.t.Fatal(err)
	}
	return hash
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A folder outside Git is refused with the typed not_git code, so the caller can answer "no checkpoints" (#35821).
func TestListOutsideGitIsTypedNotGit(t *testing.T) {
	_, err := List(context.Background(), repoPort{t: t}, "session-1", t.TempDir())
	if re, ok := errors.AsType[*rpc.Error](err); !ok || re.Code != proto.CodeNotGit {
		t.Fatalf("List outside Git = %v, want rpc code %q", err, proto.CodeNotGit)
	}
}

// failingGit is repoPort whose Git refuses one subcommand, as a damaged repository or a held lock would.
type failingGit struct {
	repoPort
	fail string
}

func (p failingGit) Git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == p.fail {
		return "", errors.New(p.fail + " failed")
	}
	return p.repoPort.Git(ctx, dir, env, args...)
}

// A folder that is gone or that the node does not know is no_folder, which the caller also answers as "no
// checkpoints"; a Git command that cannot read them is checkpoints_unreadable with its reason (#36558).
func TestListAndRestoreRefusalsAreTyped(t *testing.T) {
	ctx := context.Background()
	coded := func(err error, code string) *rpc.Error {
		t.Helper()
		re, ok := errors.AsType[*rpc.Error](err)
		if !ok || re.Code != code {
			t.Fatalf("refusal = %v, want rpc code %q", err, code)
		}
		return re
	}
	_, err := List(ctx, repoPort{t: t}, "session-1", "")
	coded(err, proto.CodeNoFolder)
	gone := filepath.Join(t.TempDir(), "removed-worktree")
	_, err = List(ctx, repoPort{t: t}, "session-1", gone)
	coded(err, proto.CodeNoFolder)
	_, err = RestoreTurn(ctx, repoPort{t: t}, "session-1", 1, gone)
	coded(err, proto.CodeNoFolder)

	dir, p := newRepo(t)
	p.write("a.txt", "one")
	p.snapshot(1)
	_, err = List(ctx, failingGit{repoPort: p, fail: "for-each-ref"}, "session-1", dir)
	if re := coded(err, proto.CodeCheckpointsUnreadable); !strings.Contains(re.Message, "for-each-ref failed") {
		t.Fatalf("message = %q, want the Git failure named", re.Message)
	}
	_, err = RestoreTurn(ctx, failingGit{repoPort: p, fail: "for-each-ref"}, "session-1", 1, dir)
	coded(err, proto.CodeCheckpointsUnreadable)
	_, err = List(ctx, failingGit{repoPort: p, fail: "rev-parse"}, "session-1", dir)
	coded(err, proto.CodeNotGit)
	points, err := List(ctx, p, "session-1", dir)
	if err != nil || len(points) != 1 {
		t.Fatalf("List = %v, %v; want the one checkpoint", points, err)
	}
}

func TestListAndRestore(t *testing.T) {
	dir, port := newRepo(t)
	port.write("a.txt", "base\n")
	port.write(".gitignore", "ignored.txt\n")
	mustGit(t, port, "add", "-A")
	mustGit(t, port, "commit", "-q", "-m", "base")
	port.write("a.txt", "one\ntwo\n")
	port.write("new.txt", "new at turn one\n")
	port.write("ignored.txt", "ignored\n")
	first := port.snapshot(1)
	port.write("a.txt", "one\ntwo\nthree\n")
	port.write("new.txt", "new at turn two\n")
	second := port.snapshot(2)

	points, err := List(context.Background(), port, "session-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 2 || points[0]["turn"] != int64(1) || points[1]["turn"] != int64(2) ||
		points[0]["hash"] != first || points[1]["hash"] != second {
		t.Fatalf("checkpoints = %+v, want turns 1 and 2 with their hashes", points)
	}
	if points[0]["changed"] == 0 || points[0]["created_at"].(time.Time).IsZero() {
		t.Fatalf("checkpoint one = %+v, want its changed count and time", points[0])
	}

	// What the user has now: one turn past the second, with edits, a new file and a deletion.
	gitDir := filepath.Join(dir, ".git")
	indexBefore, err := os.ReadFile(filepath.Join(gitDir, "index"))
	if err != nil {
		t.Fatal(err)
	}
	headBefore := strings.TrimSpace(mustGit(t, port, "rev-parse", "HEAD"))
	port.write("a.txt", "local edit\n")
	port.write("new.txt", "local untracked edit\n")
	port.write("later.txt", "created after the checkpoint\n")

	res, err := RestoreTurn(context.Background(), port, "session-1", 1, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res["restored"].(int) == 0 || res["backup_ref"] == "" || res["backup_hash"] == "" {
		t.Fatalf("restore = %+v, want restored files and a backup", res)
	}
	if got := read(t, dir, "a.txt"); got != "one\ntwo\n" {
		t.Fatalf("a.txt after restore = %q, want turn one's", got)
	}
	if got := read(t, dir, "new.txt"); got != "new at turn one\n" {
		t.Fatalf("new.txt after restore = %q, want turn one's untracked content", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "later.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("later.txt still exists: %v", err)
	}
	if got := read(t, dir, "ignored.txt"); got != "ignored\n" {
		t.Fatalf("ignored.txt = %q, want the ignored file untouched", got)
	}
	if got := strings.TrimSpace(mustGit(t, port, "rev-parse", "HEAD")); got != headBefore {
		t.Fatalf("HEAD moved to %s, want %s", got, headBefore)
	}
	indexAfter, err := os.ReadFile(filepath.Join(gitDir, "index"))
	if err != nil {
		t.Fatal(err)
	}
	if string(indexAfter) != string(indexBefore) {
		t.Fatal("the real index changed during restore")
	}

	// The safety snapshot is the before-state, so the restore can itself be undone.
	backupRef := res["backup_ref"].(string)
	if got := strings.TrimSpace(mustGit(t, port, "show", backupRef+":a.txt")); got != "local edit" {
		t.Fatalf("backup a.txt = %q, want the pre-restore edit", got)
	}
	points, err = List(context.Background(), port, "session-1", dir)
	if err != nil || len(points) != 2 {
		t.Fatalf("checkpoints after restore = %+v, %v, want the two turns only", points, err)
	}
}

func TestRestoreMissingTouchesNothing(t *testing.T) {
	dir, port := newRepo(t)
	port.write("a.txt", "one\n")
	mustGit(t, port, "add", "-A")
	mustGit(t, port, "commit", "-q", "-m", "base")
	port.write("a.txt", "local\n")
	before := read(t, dir, "a.txt")
	if _, err := RestoreTurn(context.Background(), port, "session-1", 7, dir); err == nil {
		t.Fatal("restoring a turn that was never captured succeeded")
	}
	if got := read(t, dir, "a.txt"); got != before {
		t.Fatal("a refused restore changed the working tree")
	}
	refs, err := port.Git(context.Background(), dir, nil, "for-each-ref", "--format=%(refname)", "refs/persona/checkpoints/")
	if err != nil || strings.TrimSpace(refs) != "" {
		t.Fatalf("a refused restore wrote refs: %q %v", refs, err)
	}
}

func TestRestoreTurnHandlesRenamesUnchangedUntrackedAndStagedState(t *testing.T) {
	t.Run("restores original file after git mv rename", func(t *testing.T) {
		dir, port := newRepo(t)
		const orig = "line1\nline2\nline3\nline4\n"
		port.write("a.txt", orig)
		mustGit(t, port, "add", "-A")
		mustGit(t, port, "commit", "-q", "-m", "base")
		port.snapshot(1)

		mustGit(t, port, "mv", "a.txt", "b.txt")
		indexBefore, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}

		res, err := RestoreTurn(context.Background(), port, "session-1", 1, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := read(t, dir, "a.txt"); got != orig {
			t.Fatalf("a.txt after restore = %q, want %q", got, orig)
		}
		if _, err := os.Stat(filepath.Join(dir, "b.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("b.txt still exists after restore: %v", err)
		}
		if res["restored"].(int) != 1 || res["removed"].(int) != 1 {
			t.Fatalf("counts = restored:%v removed:%v files:%v, want 1/1", res["restored"], res["removed"], res["files"])
		}
		indexAfter, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		if string(indexAfter) != string(indexBefore) {
			t.Fatal("real index changed during rename restore")
		}
	})

	t.Run("skips unchanged untracked files and absent staged files while removing recreated tracked-ignored files", func(t *testing.T) {
		dir, port := newRepo(t)
		port.write(".gitignore", "ignored.txt\nignored_tracked.txt\n")
		port.write("a.txt", "base\n")
		port.write("ignored_tracked.txt", "tracked-ignored\n")
		mustGit(t, port, "add", "-A")
		mustGit(t, port, "add", "-f", "ignored_tracked.txt")
		mustGit(t, port, "commit", "-q", "-m", "base")

		// Turn 1: delete ignored_tracked.txt, create untracked notes.txt, keep ignored.txt.
		if err := os.Remove(filepath.Join(dir, "ignored_tracked.txt")); err != nil {
			t.Fatal(err)
		}
		port.write("notes.txt", "keep untouched\n")
		oldTime := time.Unix(1700000000, 0).UTC()
		if err := os.Chtimes(filepath.Join(dir, "notes.txt"), oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
		port.write("ignored.txt", "untracked ignored\n")
		port.snapshot(1)

		// After Turn 1: edit a.txt, recreate ignored_tracked.txt, stage then delete ghost.txt, leave notes.txt untouched.
		port.write("a.txt", "edited\n")
		mustGit(t, port, "checkout", "--", "ignored_tracked.txt")
		port.write("ghost.txt", "staged then deleted\n")
		mustGit(t, port, "add", "ghost.txt")
		if err := os.Remove(filepath.Join(dir, "ghost.txt")); err != nil {
			t.Fatal(err)
		}

		res, err := RestoreTurn(context.Background(), port, "session-1", 1, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := read(t, dir, "a.txt"); got != "base\n" {
			t.Fatalf("a.txt = %q, want base", got)
		}
		if got := read(t, dir, "notes.txt"); got != "keep untouched\n" {
			t.Fatalf("notes.txt = %q, want keep untouched", got)
		}
		st, err := os.Stat(filepath.Join(dir, "notes.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if !st.ModTime().UTC().Equal(oldTime) {
			t.Fatalf("unchanged untracked notes.txt was rewritten: mtime=%v, want %v", st.ModTime().UTC(), oldTime)
		}
		if _, err := os.Stat(filepath.Join(dir, "ignored_tracked.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("recreated tracked-ignored file still exists: %v", err)
		}
		if got := read(t, dir, "ignored.txt"); got != "untracked ignored\n" {
			t.Fatalf("ignored.txt = %q, want untouched", got)
		}
		files := res["files"].([]string)
		if res["restored"].(int) != 1 || res["removed"].(int) != 1 || strings.Join(files, ",") != "+a.txt,-ignored_tracked.txt" {
			t.Fatalf("restore summary = restored:%v removed:%v files:%v, want 1/1 [+a.txt -ignored_tracked.txt]", res["restored"], res["removed"], files)
		}
	})

	t.Run("restores cleanly when a tracked file was replaced unstaged by a directory before checkpoint", func(t *testing.T) {
		dir, port := newRepo(t)
		port.write("p", "original file\n")
		mustGit(t, port, "add", "-A")
		mustGit(t, port, "commit", "-q", "-m", "base")

		// Replace tracked file p with directory p/x without staging, then capture Turn 1.
		if err := os.Remove(filepath.Join(dir, "p")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "p"), 0o755); err != nil {
			t.Fatal(err)
		}
		port.write("p/x", "turn one\n")
		port.snapshot(1)

		// Edit p/x and add p/extra after Turn 1, then rewind to Turn 1.
		port.write("p/x", "turn two\n")
		port.write("p/extra", "later\n")

		res, err := RestoreTurn(context.Background(), port, "session-1", 1, dir)
		if err != nil {
			t.Fatalf("RestoreTurn failed when tracked path is a directory: %v", err)
		}
		if got := read(t, dir, "p/x"); got != "turn one\n" {
			t.Fatalf("p/x = %q, want turn one", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "p", "extra")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("p/extra still exists: %v", err)
		}
		files := res["files"].([]string)
		if res["restored"].(int) != 1 || res["removed"].(int) != 1 || strings.Join(files, ",") != "+p/x,-p/extra" {
			t.Fatalf("restore summary = restored:%v removed:%v files:%v, want 1/1 [+p/x -p/extra]", res["restored"], res["removed"], files)
		}
	})
}

func mustGit(t *testing.T, port repoPort, args ...string) string {
	t.Helper()
	out, err := port.Git(context.Background(), port.root, nil, args...)
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return out
}
