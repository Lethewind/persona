package gitops

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// writeHookLeavingChild installs a hook that ends with status and leaves a child holding git's output open for longer
// than the node waits for it, as a hook that starts a background job without redirecting its output does.
func writeHookLeavingChild(t *testing.T, dir, name, status string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hook is a POSIX shell script")
	}
	hooks := filepath.Join(dir, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\nsleep 4 &\nexit "+status+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// What git did is what the answer says: a write that git finished is no failure because a hook's child still holds the
// output pipe.
func TestGitWriteSucceedsWhenAHookLeavesAChild(t *testing.T) {
	t.Run("commit", func(t *testing.T) {
		r := newTestReviewRepo(t, map[string]string{"a.txt": "a\n"})
		writeHookLeavingChild(t, r.dir, "post-commit", "0")
		r.write("a.txt", "b\n")
		r.git("add", "a.txt")
		res, err := r.svc.GitCommit(t.Context(), r.dir, "Change a")
		if err != nil {
			t.Fatalf("the commit was made (%s) but reported as failed: %v", r.git("log", "-1", "--format=%s"), err)
		}
		if res.Commit == nil || res.Commit.Subject != "Change a" {
			t.Fatalf("commit = %+v", res.Commit)
		}
	})
	t.Run("switch", func(t *testing.T) {
		r := newTestReviewRepo(t, map[string]string{"a.txt": "a\n"})
		r.git("branch", "topic")
		writeHookLeavingChild(t, r.dir, "post-checkout", "0")
		if _, err := r.svc.GitSwitch(t.Context(), r.dir, "topic", false, ""); err != nil {
			t.Fatalf("now on %s but reported as failed: %v", r.git("branch", "--show-current"), err)
		}
	})
	t.Run("pull", func(t *testing.T) {
		f := newTestPullFixture(t)
		f.upstreamCommit(t)
		before := runTestGit(t, f.local, "rev-parse", "HEAD")
		writeHookLeavingChild(t, f.local, "post-merge", "0")
		if _, err := f.svc.GitPull(t.Context(), f.local); err != nil {
			t.Fatalf("HEAD moved from %s to %s but reported as failed: %v", before, runTestGit(t, f.local, "rev-parse", "HEAD"), err)
		}
	})
}

// A hook that refuses is still a refusal, whatever it leaves behind.
func TestGitCommitStaysRefusedWhenTheHookLeavesAChild(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"a.txt": "a\n"})
	writeHookLeavingChild(t, r.dir, "pre-commit", "1")
	before := r.git("rev-parse", "HEAD")
	r.write("a.txt", "b\n")
	r.git("add", "a.txt")
	_, err := r.svc.GitCommit(t.Context(), r.dir, "Change a")
	if code := refusalCode(err); code != GitCodeHook {
		t.Fatalf("code = %q (%v), want %q", code, err, GitCodeHook)
	}
	if now := r.git("rev-parse", "HEAD"); now != before {
		t.Fatalf("HEAD moved to %s", now)
	}
}
