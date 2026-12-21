//go:build linux || darwin

package managedworkspace

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func reclaimRepo(t *testing.T) (string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGitReclaimTest(t, base, "init", "-b", "main")
	runGitReclaimTest(t, base, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "init")
	wt := filepath.Join(base, "checkout")
	runGitReclaimTest(t, base, "worktree", "add", "-b", "task", wt)
	return wt, filepath.Join(base, ".git")
}

func TestReclaimAdvisoryAndGitLocks(t *testing.T) {
	wt, common := reclaimRepo(t)
	admin := filepath.Join(common, "worktrees", "checkout")
	f, err := os.Create(filepath.Join(common, "example.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	check := func(code, reason string) {
		t.Helper()
		if c, r := CheckReclaim(t.Context(), wt, common); c != code || r != reason {
			t.Fatalf("got %q %q, want %q %q", c, r, code, reason)
		}
	}
	check("", "")
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	check("worktree_locked", "example.lock")
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	check("", "")
	for _, name := range []string{"locked", "index.lock", "HEAD.lock", "packed-refs.lock", "refs/heads/task.lock",
		"CHERRY_PICK_HEAD.lock", "REVERT_HEAD.lock", "REBASE_HEAD.lock", "AUTO_MERGE.lock",
		"BISECT_HEAD.lock", "MERGE_AUTOSTASH.lock", "MERGE_RR.lock", "MERGE_RR.backup.lock",
		"gc.pid.lock", "gc.log.lock", "next-index-123.lock", "maintenance.pid", "maintenance.pid.lock",
		"MERGE_HEAD", "rebase-merge", "CHERRY_PICK_HEAD"} {
		dir, code := admin, "worktree_locked"
		if name == "packed-refs.lock" || strings.HasPrefix(name, "refs/") {
			dir = common
		}
		if strings.HasSuffix(name, "_HEAD") || name == "rebase-merge" {
			code = "git_operation_in_progress"
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		check(code, name)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReclaimLargeStatusAndIndex(t *testing.T) {
	wt, common := reclaimRepo(t)
	write := func(name string, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(wt, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "/target/*\n!/target/keep\n/zz-ignored\n")
	if err := os.Mkdir(filepath.Join(wt, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join("target", seededCacheMarkerFile), "")
	// Keep a tracked child so Git cannot collapse the ignored files into one directory.
	write("target/keep", "")
	for i := 0; i < 5000; i++ {
		name := fmt.Sprintf("%s%04d", strings.Repeat("a", 210), i)
		write(name, "")
		write(filepath.Join("target", name), "")
	}
	write("z", "")
	statusBytes := func(prefix string) {
		t.Helper()
		out, err := exec.Command("git", "-C", wt, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored", "--ignore-submodules=none").Output()
		if err != nil {
			t.Fatal(err)
		}
		size := 0
		for record := range bytes.SplitSeq(out, []byte{0}) {
			if bytes.HasPrefix(record, []byte(prefix)) {
				size += len(record) + 1
			}
		}
		if size <= 1<<20 {
			t.Fatalf("%q status only produced %d bytes", prefix, size)
		}
		t.Logf("%q status records: %d bytes", prefix, size)
	}
	statusBytes("?? ")
	if got := ReclaimProblem(t.Context(), wt, common); got != "worktree_dirty" {
		t.Fatal(got)
	}
	runGitReclaimTest(t, wt, "add", ".")
	runGitReclaimTest(t, wt, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "files")
	statusBytes("!! ")
	if got := ReclaimProblem(t.Context(), wt, common); got != "" {
		t.Fatal(got)
	}
	runGitReclaimTest(t, wt, "update-index", "--assume-unchanged", "z")
	if got := ReclaimProblem(t.Context(), wt, common); got != "worktree_index_unverified" {
		t.Fatal(got)
	}
	// An unmarked ignored file sorts after the entire allowed cache listing.
	write("zz-ignored", "")
	if got := ReclaimProblem(t.Context(), wt, common); got != "worktree_ignored_files" {
		t.Fatal(got)
	}
}

func TestInspectionFailureReasons(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	dir := t.TempDir()
	for _, tc := range []struct {
		ctx  context.Context
		want string
	}{{ctx, "timeout"}, {t.Context(), "git_error"}} {
		if code, reason := CheckReclaim(tc.ctx, dir, dir); code != "inspection_failed" || reason != tc.want {
			t.Fatalf("%s %s", code, reason)
		}
	}
	out := gitRecords{check: func(string) string { return "" }}
	for range 17 {
		_, _ = out.Write([]byte(strings.Repeat("x", 64<<10)))
	}
	if _, reason := inspectionFailure(errOutputLimit); !out.overflow || reason != "output_limit" {
		t.Fatal(reason)
	}
}
