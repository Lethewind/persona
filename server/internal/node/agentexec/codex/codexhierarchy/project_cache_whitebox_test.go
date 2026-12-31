package codexhierarchy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
)

// These cache and blocked-cwd cases moved from the node root with their
// assertions unchanged; they now drive one ProjectRoots instance directly.

func cacheTestRealPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func cacheTestGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func newCacheTestRoots() *ProjectRoots {
	return newProjectRoots(func(clean string) (string, string) {
		return ResolveRoot(clean, cacheTestRealPath, cacheTestGit)
	})
}

func TestCodexProjectRootDoesNotStartGitOutsideRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fake git")
	}
	roots := newCacheTestRoots()
	root := t.TempDir()
	cwd := filepath.Join(root, "one", "two")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "git-called")
	fake := "#!/bin/sh\nprintf called >> \"$CODEX_TEST_GIT_CALLS\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CODEX_TEST_GIT_CALLS", marker)

	if got := roots.Resolve(cwd, map[string]string{}); got != cacheTestRealPath(cwd) {
		t.Fatalf("root = %q, want the non-repository directory", got)
	}
	roots.mu.Lock()
	entry := roots.entries[cacheTestRealPath(cwd)]
	entry.at = entry.at.Add(-projectCacheTTL)
	roots.entries[cacheTestRealPath(cwd)] = entry
	roots.mu.Unlock()
	if got := roots.Resolve(cwd, map[string]string{}); got != cacheTestRealPath(cwd) {
		t.Fatalf("root after cache expiry = %q, want the non-repository directory", got)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("a directory with no repository marker still started Git")
	}
}

func TestCodexProjectRootBoundsBlockedCwd(t *testing.T) {
	blockedDir := filepath.Join(t.TempDir(), "blocked-mount")
	healthyDir := t.TempDir()

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	baseResolve := newCacheTestRoots().resolve
	roots := newProjectRoots(nil)
	roots.mu.Lock()
	oldWait := roots.probeWait
	roots.probeWait = 30 * time.Millisecond
	roots.mu.Unlock()

	roots.resolve = func(clean string) (string, string) {
		if clean == filepath.Clean(blockedDir) {
			enterOnce.Do(func() { close(entered) })
			<-release
			return clean, clean
		}
		return baseResolve(clean)
	}
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		// Drain pending worker for blockedDir cleanly.
		roots.mu.Lock()
		p := roots.pending[filepath.Clean(blockedDir)]
		roots.probeWait = oldWait
		roots.mu.Unlock()
		if p != nil {
			<-p.done
		}
	})

	start := time.Now()
	if got := roots.Resolve(blockedDir, map[string]string{}); got != filepath.Clean(blockedDir) {
		t.Fatalf("first blocked lookup = %q, want %q", got, filepath.Clean(blockedDir))
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("first blocked lookup stalled for %v", took)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("blocked resolve never started")
	}

	// Second call skips immediately without waiting again, and healthy dirs still resolve.
	secondStart := time.Now()
	if got := roots.Resolve(blockedDir, map[string]string{}); got != filepath.Clean(blockedDir) {
		t.Fatalf("second blocked lookup = %q", got)
	}
	if took := time.Since(secondStart); took > 100*time.Millisecond {
		t.Fatalf("already-stalled cwd waited %v", took)
	}
	if got := roots.Resolve(healthyDir, map[string]string{}); got != cacheTestRealPath(healthyDir) {
		t.Fatalf("healthy dir = %q, want %q", got, cacheTestRealPath(healthyDir))
	}
}

func TestCodexProjectCacheRetriesAfterExpiry(t *testing.T) {
	roots := newCacheTestRoots()
	root := t.TempDir()
	cwd := filepath.Join(root, "nested")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	if got := roots.Resolve(cwd, map[string]string{}); got != cacheTestRealPath(cwd) {
		t.Fatalf("non-repository root=%s", got)
	}
	if out, err := cacheTestGit(context.Background(), root, "init"); err != nil {
		t.Fatalf("init: %s %v", out, err)
	}
	// A separate inventory pass still reuses the cached result within the TTL.
	if got := roots.Resolve(cwd, map[string]string{}); got != cacheTestRealPath(cwd) {
		t.Fatalf("cache was not reused: %s", got)
	}
	roots.mu.Lock()
	entry := roots.entries[cacheTestRealPath(cwd)]
	entry.at = entry.at.Add(-projectCacheTTL)
	roots.entries[cacheTestRealPath(cwd)] = entry
	roots.mu.Unlock()
	if got := roots.Resolve(cwd, map[string]string{}); got != cacheTestRealPath(root) {
		t.Fatalf("expired failure did not retry: %s", got)
	}
}
