package node

// Test-only bridge between the node root's white-box Git tests and the gitops package the implementations moved
// into. It keeps the historical bare symbol names so the moved-behavior tests stay readable; the implementations
// remain single-source in gitops. This file is compiled only for tests.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
)

// Wire code constants the node Git tests assert on.
const (
	gitCodeAuth             = gitops.GitCodeAuth
	gitCodeBusy             = gitops.GitCodeBusy
	gitCodeConflict         = gitops.GitCodeConflict
	gitCodeDetached         = gitops.GitCodeDetached
	gitCodeFailed           = gitops.GitCodeFailed
	gitCodeHook             = gitops.GitCodeHook
	gitCodeIdentity         = gitops.GitCodeIdentity
	gitCodeNoBranch         = gitops.GitCodeNoBranch
	gitCodeNoPR             = gitops.GitCodeNoPR
	gitCodeNoRemote         = gitops.GitCodeNoRemote
	gitCodeNoStash          = gitops.GitCodeNoStash
	gitCodeNotGitHub        = gitops.GitCodeNotGitHub
	gitCodeNothingStaged    = gitops.GitCodeNothingStaged
	gitCodeNotPushed        = gitops.GitCodeNotPushed
	gitCodeNotRepo          = gitops.GitCodeNotRepo
	gitCodeNoUpstream       = gitops.GitCodeNoUpstream
	gitCodeRejected         = gitops.GitCodeRejected
	gitCodeStashConflicted  = gitops.GitCodeStashConflicted
	gitCodeStashStale       = gitops.GitCodeStashStale
	gitCodeStashUnsupported = gitops.GitCodeStashUnsupported
)

const maxDiffBytes = gitops.MaxDiffBytes

func cutAtLine(s string, limit int) string { return gitops.CutAtLine(s, limit) }

func gitCapped(ctx context.Context, dir string, limit int, args ...string) (string, bool, error) {
	return gitops.GitCapped(ctx, dir, limit, args...)
}

func clipGitOutput(s string) string { return gitops.ClipGitOutput(s) }

func gitQuote(p string) string { return gitops.GitQuote(p) }

func headerNames(line, path string) bool { return gitops.HeaderNames(line, path) }

func hunkStart(start, count string) int { return gitops.HunkStart(start, count) }

func stashRefBackend(out string) string { return gitops.StashRefBackend(out) }

func checkpointBlob(ctx context.Context, root, base, path string) (string, bool) {
	return gitops.CheckpointBlob(ctx, root, base, path)
}

func workingBlob(ctx context.Context, root, path string, st os.FileInfo) (string, error) {
	return gitops.WorkingBlob(ctx, root, path, st)
}

// ghBranchPR is the package-level selector lookup the PR ownership tests drive through the swappable gh lookup.
func ghBranchPR(ctx context.Context, dir, branch, fields string) ([]byte, error) {
	return gitops.New(gitopsDeps{}).GhBranchPR(ctx, dir, branch, fields)
}

// ghRun is the package-level GitHub CLI entry ghpath tests drive through the swappable lookup.
func ghRun(ctx context.Context, dir string, timeout time.Duration, args ...string) ([]byte, error) {
	return gitops.New(gitopsDeps{}).GhRun(ctx, dir, timeout, args...)
}

// readGitPlace keeps the bare name the blocked-head integration test passes as a cache reader.
func readGitPlace(cwd string) gitops.Place { return gitops.ReadGitPlace(cwd) }

// writeGitFile creates a parent directory and writes body, as the Git fixture layouts expect.
func writeGitFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// physicalTempDir is t.TempDir() by its physical path (macOS /tmp is a symlink), which is how a Git place names it.
func physicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// awaitGitPlace forces a lookup, waits for any in-flight read, and returns the completed place.
func awaitGitPlace(t *testing.T, cache *gitops.PlaceCache, cwd string) gitops.Place {
	t.Helper()
	cache.Lookup(cwd)
	if pending := cache.Pending(cwd); pending != nil {
		select {
		case <-pending:
		case <-time.After(2 * time.Second):
			t.Fatal("Git decoration did not complete")
		}
	}
	return cache.Lookup(cwd)
}
