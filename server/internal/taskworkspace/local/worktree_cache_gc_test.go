package local

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWorktreeCacheGCTTLEvictionAndBudgetCap(t *testing.T) {
	n := testService(&Service{dir: t.TempDir()})
	n.state.buildCache.Store(true)

	now := time.Now().UTC()
	root1 := filepath.Join(t.TempDir(), TargetCacheDirName)
	root2 := filepath.Join(t.TempDir(), TargetCacheDirName)
	for _, r := range []string{root1, root2} {
		if err := os.MkdirAll(r, 0o755); err != nil {
			t.Fatal(err)
		}
		n.RecordWorktreeCacheRoot(r)
	}

	makeEntry := func(root, key string, age time.Duration, payloadSize int) string {
		dir := filepath.Join(root, key)
		sub := filepath.Join(dir, "target", "debug", "deps")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(filepath.Join(dir, "target", "debug", ".fingerprint"), 0o755)
		_ = os.WriteFile(filepath.Join(sub, "blob.bin"), bytes.Repeat([]byte("a"), payloadSize), 0o644)
		meta := filepath.Join(dir, targetCacheMetaFile)
		_ = writeTargetCacheMeta(meta, targetCacheMeta{
			Mode:      targetCacheModeExt4,
			UpdatedAt: now.Add(-age),
		})
		// An entry's age is the later of UpdatedAt and meta.json's mtime (cacheEntryUpdatedAtTime), so the file is
		// backdated too. Left at the time of writing, every entry was a few milliseconds old: TTL removed none, and
		// the budget pass ordered them by write time. Linux stamps files from a clock that ticks every few
		// milliseconds, so all three shared one mtime and the tie by name evicted cargo-newest.
		if err := os.Chtimes(meta, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	expiredDir := makeEntry(root1, "cargo-expired", 8*24*time.Hour, 4096)
	olderKept := makeEntry(root1, "cargo-oldkept", 48*time.Hour, 64*1024)
	newestKept := makeEntry(root2, "cargo-newest", 1*time.Hour, 64*1024)

	oneEntryBytes := dirAllocatedBytes(newestKept)
	if oneEntryBytes < 64*1024 {
		t.Fatalf("expected at least 64 KiB allocated bytes for single cache entry, got %d", oneEntryBytes)
	}

	// Hardlinked files (nlink >= 2) must contribute 0 unique reclaimable bytes so GC does not evict free hardlinks.
	linkedOutside := filepath.Join(t.TempDir(), "outside.bin")
	if err := os.Link(filepath.Join(newestKept, "target", "debug", "deps", "blob.bin"), linkedOutside); err != nil {
		t.Fatal(err)
	}
	if afterLink := dirAllocatedBytes(newestKept); oneEntryBytes-afterLink < 64*1024 {
		t.Fatalf("expected hardlinked (nlink>=2) 64 KiB payload to drop unique bytes by >=64 KiB (before=%d, after=%d)", oneEntryBytes, afterLink)
	}
	_ = os.Remove(linkedOutside)

	// Budget 1.5x one entry retains newestKept after expiredDir (TTL) and olderKept (LRU) are evicted.
	n.SweepWorktreeCachesWithBudget(t.Context(), now, oneEntryBytes+oneEntryBytes/2)

	if _, err := os.Stat(expiredDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected 8d expired entry evicted by TTL, err=%v", err)
	}
	if _, err := os.Stat(olderKept); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected older entry evicted under global budget cap, err=%v", err)
	}
	if _, err := os.Stat(newestKept); err != nil {
		t.Fatalf("expected newest entry retained under budget cap: %v", err)
	}
	if budget := effectiveWorktreeCacheBudget(root2); budget < 0 || budget > targetCacheDefaultBudget {
		t.Fatalf("unexpected effective budget %d (want [0, %d])", budget, targetCacheDefaultBudget)
	}

	// Budget 0 (low free disk watermark) must evict all remaining entries.
	n.SweepWorktreeCachesWithBudget(t.Context(), now, 0)
	if _, err := os.Stat(newestKept); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected budget 0 low-disk eviction to clear newestKept, err=%v", err)
	}
}

func TestWorktreeCacheGCOrphanCleanupOnLastWorktreeRemoval(t *testing.T) {
	origClone := cloneEntry
	cloneEntry = func(context.Context, string, string, string) error { return errCloneUnsupported }
	defer func() { cloneEntry = origClone }()

	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("/target/\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "Cargo.toml"), []byte("[package]\nname = \"ws-app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "Cargo.lock"), []byte("version = 3\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "src", "lib.rs"), []byte("pub fn f() -> u8 { 1 }\n"), 0o644)
	runGitTest(t, repo, "init", "-b", "main")
	runGitTest(t, repo, "config", "user.email", "test@example.com")
	runGitTest(t, repo, "config", "user.name", "Test")
	runGitTest(t, repo, "add", ".")
	runGitTest(t, repo, "commit", "-m", "init")

	seedSyntheticTarget(t, repo, repo, false)
	n := testService(&Service{home: base, dir: t.TempDir()})
	n.state.buildCache.Store(true)
	checkouts := n.CheckoutsDir(nil, "repo")
	if err := os.MkdirAll(checkouts, 0o755); err != nil {
		t.Fatal(err)
	}

	wt1 := filepath.Join(checkouts, "wt1")
	wt2 := filepath.Join(checkouts, "wt2")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/1", wt1)
	n.CopyLocalFiles(t.Context(), repo, wt1)
	runGitTest(t, repo, "worktree", "add", "-b", "feat/2", wt2)
	n.CopyLocalFiles(t.Context(), repo, wt2)

	commonDir, _, err := ResolveWorktreeGitInfo(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	cacheRoot := filepath.Join(commonDir, TargetCacheDirName)
	if !isDir(cacheRoot) {
		t.Fatalf("expected warm cache root at %s", cacheRoot)
	}

	// Removing wt1 leaves wt2 active -> cache MUST be preserved for sibling wt2!
	if _, err := removeTestTree(t, n, wt1, false, false); err != nil {
		t.Fatalf("remove wt1: %v", err)
	}
	if !isDir(cacheRoot) {
		t.Fatalf("expected cache preserved while sibling worktree wt2 remains")
	}

	// Removing last worktree wt2 while main still has warm target/ -> redundant cache is pruned cleanly!
	if _, err := removeTestTree(t, n, wt2, false, false); err != nil {
		t.Fatalf("remove wt2: %v", err)
	}
	if _, err := os.Stat(cacheRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected redundant cacheRoot removed after last worktree removed, got err=%v", err)
	}
}

func TestWorktreeCacheGCToggleOffPreservesLockedRootUntilUnlocked(t *testing.T) {
	n := testService(&Service{dir: t.TempDir()})
	n.state.buildCache.Store(false)

	root := filepath.Join(t.TempDir(), TargetCacheDirName)
	entryDir := filepath.Join(root, "cargo-busy")
	if err := os.MkdirAll(filepath.Join(entryDir, "target", "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entryDir, "target", "debug", "blob.bin"), []byte("busy"), 0o644); err != nil {
		t.Fatal(err)
	}
	n.RecordWorktreeCacheRoot(root)

	unlock, locked, err := tryAcquireTargetCacheLock(targetCacheLockPath(root, "cargo-busy"))
	if err != nil || !locked {
		t.Fatalf("failed to lock cache entry: locked=%v err=%v", locked, err)
	}

	now := time.Now().UTC()
	n.SweepWorktreeCachesWithBudget(t.Context(), now, -1)

	if _, err := os.Stat(entryDir); err != nil {
		unlock()
		t.Fatalf("expected locked cache entry to survive toggle-off purge: %v", err)
	}
	worktreeCacheRegistryMu.Lock()
	rootsAfterLockedSweep := readWorktreeCacheRootsLocked(n.worktreeCacheRegistryPath())
	worktreeCacheRegistryMu.Unlock()
	if len(rootsAfterLockedSweep) != 1 || !sameCacheRootPath(rootsAfterLockedSweep[0], root) {
		unlock()
		t.Fatalf("expected locked cache root to remain registered after toggle-off sweep, got %v", rootsAfterLockedSweep)
	}

	unlock()
	n.SweepWorktreeCachesWithBudget(t.Context(), now, -1)

	if _, err := os.Stat(entryDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected unlocked cache entry to be purged on subsequent sweep, err=%v", err)
	}
	worktreeCacheRegistryMu.Lock()
	rootsAfterUnlockSweep := readWorktreeCacheRootsLocked(n.worktreeCacheRegistryPath())
	worktreeCacheRegistryMu.Unlock()
	if len(rootsAfterUnlockSweep) != 0 {
		t.Fatalf("expected registry empty after locked root was purged, got %v", rootsAfterUnlockSweep)
	}
}

func TestWorktreeCacheGCSweepPreservesConcurrentRegistrationAndRemoval(t *testing.T) {
	n := testService(&Service{dir: t.TempDir()})
	n.state.buildCache.Store(true)

	now := time.Now().UTC()
	rootExisting := filepath.Join(t.TempDir(), TargetCacheDirName)
	rootRemoved := filepath.Join(t.TempDir(), TargetCacheDirName)
	rootConcurrent := filepath.Join(t.TempDir(), TargetCacheDirName)
	for _, r := range []string{rootExisting, rootRemoved, rootConcurrent} {
		if err := os.MkdirAll(r, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []string{rootExisting, rootRemoved} {
		dir := filepath.Join(r, "cargo-warm")
		if err := os.MkdirAll(filepath.Join(dir, "target", "debug"), 0o755); err != nil {
			t.Fatal(err)
		}
		meta := filepath.Join(dir, targetCacheMetaFile)
		if err := writeTargetCacheMeta(meta, targetCacheMeta{Mode: targetCacheModeExt4, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		n.RecordWorktreeCacheRoot(r)
	}

	origHook := beforeWorktreeCacheRegistryCommit
	beforeWorktreeCacheRegistryCommit = func() {
		// Simulate a new repository cache registered mid-sweep and an orphan root concurrently removed.
		n.RecordWorktreeCacheRoot(rootConcurrent)
		n.removeWorktreeCacheRoot(rootRemoved)
	}
	defer func() { beforeWorktreeCacheRegistryCommit = origHook }()

	n.SweepWorktreeCachesWithBudget(t.Context(), now, targetCacheDefaultBudget)

	worktreeCacheRegistryMu.Lock()
	got := readWorktreeCacheRootsLocked(n.worktreeCacheRegistryPath())
	worktreeCacheRegistryMu.Unlock()
	if !containsCacheRoot(got, rootConcurrent) {
		t.Fatalf("expected concurrently registered root %s to survive sweep, got %v", rootConcurrent, got)
	}
	if !containsCacheRoot(got, rootExisting) {
		t.Fatalf("expected existing active root %s to survive sweep, got %v", rootExisting, got)
	}
	if containsCacheRoot(got, rootRemoved) {
		t.Fatalf("expected concurrently removed root %s not to be resurrected, got %v", rootRemoved, got)
	}
}
