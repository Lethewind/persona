package local

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	targetCacheRegistryFile            = "worktree-cache-roots.json"
	targetCacheMaxRoots                = 256
	targetCacheMaxAge                  = 7 * 24 * time.Hour
	targetCacheDefaultBudget    int64  = 4 << 30  // 4 GiB
	targetCacheLowDiskWatermark uint64 = 10 << 30 // 10 GiB: drop cache budget to 0 below this
	targetCacheDiskShareDivisor uint64 = 20       // 5% of available disk space
	targetCacheSweepDelay              = 30 * time.Second
	targetCacheSweepInterval           = 6 * time.Hour
)

var (
	worktreeCacheRegistryMu           sync.Mutex
	beforeWorktreeCacheRegistryCommit func()
)

type cacheEntryRecord struct {
	root      string
	key       string
	dir       string
	updatedAt time.Time
	sizeBytes int64
}

func (n *Service) worktreeCacheRegistryPath() string {
	if n == nil || n.dir == "" {
		return ""
	}
	return filepath.Join(n.dir, targetCacheRegistryFile)
}

func sameCacheRootPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func (n *Service) RecordWorktreeCacheRoot(cacheRoot string) {
	regPath := n.worktreeCacheRegistryPath()
	cleanRoot := filepath.Clean(cacheRoot)
	if regPath == "" || cleanRoot == "" || filepath.Base(cleanRoot) != TargetCacheDirName {
		return
	}
	worktreeCacheRegistryMu.Lock()
	defer worktreeCacheRegistryMu.Unlock()

	roots := readWorktreeCacheRootsLocked(regPath)
	filtered := make([]string, 0, min(len(roots)+1, targetCacheMaxRoots))
	filtered = append(filtered, cleanRoot)
	for _, r := range roots {
		rc := filepath.Clean(r)
		if rc == "" || sameCacheRootPath(rc, cleanRoot) || filepath.Base(rc) != TargetCacheDirName {
			continue
		}
		filtered = append(filtered, rc)
		if len(filtered) >= targetCacheMaxRoots {
			break
		}
	}
	writeWorktreeCacheRootsLocked(regPath, filtered)
}

func (n *Service) removeWorktreeCacheRoot(cacheRoot string) {
	regPath := n.worktreeCacheRegistryPath()
	cleanRoot := filepath.Clean(cacheRoot)
	if regPath == "" || cleanRoot == "" {
		return
	}
	worktreeCacheRegistryMu.Lock()
	defer worktreeCacheRegistryMu.Unlock()

	roots := readWorktreeCacheRootsLocked(regPath)
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		if !sameCacheRootPath(r, cleanRoot) {
			out = append(out, filepath.Clean(r))
		}
	}
	writeWorktreeCacheRootsLocked(regPath, out)
}

func containsCacheRoot(roots []string, target string) bool {
	for _, r := range roots {
		if sameCacheRootPath(r, target) {
			return true
		}
	}
	return false
}

// reconcileWorktreeCacheRootsLocked merges sweep results against the current on-disk registry so roots
// concurrently added via RecordWorktreeCacheRoot or still populated on disk (for example, entries locked
// during a toggle-off purge) are not lost, while roots concurrently removed are not resurrected.
func reconcileWorktreeCacheRootsLocked(regPath string, swept []string, surviving []string) {
	current := readWorktreeCacheRootsLocked(regPath)
	merged := make([]string, 0, min(len(current), targetCacheMaxRoots))
	appendUnique := func(r string) {
		rc := filepath.Clean(r)
		if rc == "" || filepath.Base(rc) != TargetCacheDirName || containsCacheRoot(merged, rc) {
			return
		}
		if len(merged) < targetCacheMaxRoots {
			merged = append(merged, rc)
		}
	}
	for _, r := range current {
		rc := filepath.Clean(r)
		if rc == "" || filepath.Base(rc) != TargetCacheDirName {
			continue
		}
		if !containsCacheRoot(swept, rc) {
			appendUnique(rc)
			continue
		}
		if containsCacheRoot(surviving, rc) || hasAnyCacheEntries(rc) {
			appendUnique(rc)
		}
	}
	writeWorktreeCacheRootsLocked(regPath, merged)
}

func readWorktreeCacheRootsLocked(regPath string) []string {
	data, err := readFileBounded(regPath, maxCacheMetaBytes)
	if err != nil {
		return nil
	}
	var roots []string
	if json.Unmarshal(data, &roots) != nil {
		return nil
	}
	return roots
}

func writeWorktreeCacheRootsLocked(regPath string, roots []string) {
	if roots == nil {
		roots = []string{}
	}
	_ = os.MkdirAll(filepath.Dir(regPath), 0o700)
	data, err := json.Marshal(roots)
	if err != nil {
		return
	}
	_ = writeFileAtomic(regPath, data)
}

func (n *Service) RunWorktreeCacheSweepLoop(ctx context.Context) {
	timer := time.NewTimer(targetCacheSweepDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	n.SweepWorktreeCaches(ctx, time.Now())

	ticker := time.NewTicker(targetCacheSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			n.SweepWorktreeCaches(ctx, now)
		}
	}
}

// SweepWorktreeCaches enforces toggle-off purge, 7-day TTL, 1 entry per kind per repo, and disk-aware byte budget.
func (n *Service) SweepWorktreeCaches(ctx context.Context, now time.Time) {
	n.SweepWorktreeCachesWithBudget(ctx, now, -1)
}

func (n *Service) triggerWorktreeCacheSweepAsync(ctx context.Context) {
	if n == nil || n.worktreeCacheRegistryPath() == "" {
		return
	}
	if !n.state.worktreeCacheSweepRunning.CompareAndSwap(false, true) {
		return
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), targetCacheTimeout)
	go func() {
		defer cancel()
		defer n.state.worktreeCacheSweepRunning.Store(false)
		n.SweepWorktreeCaches(sctx, time.Now())
	}()
}

func (n *Service) SweepWorktreeCachesWithBudget(ctx context.Context, now time.Time, budgetOverride int64) {
	if n == nil {
		return
	}
	regPath := n.worktreeCacheRegistryPath()
	if regPath == "" {
		return
	}
	worktreeCacheRegistryMu.Lock()
	roots := readWorktreeCacheRootsLocked(regPath)
	worktreeCacheRegistryMu.Unlock()
	if len(roots) == 0 {
		return
	}

	if !n.state.buildCache.Load() {
		var surviving []string
		for _, cacheRoot := range roots {
			if ctx.Err() != nil {
				return
			}
			cleanRoot := filepath.Clean(cacheRoot)
			if filepath.Base(cleanRoot) != TargetCacheDirName || !isDir(cleanRoot) {
				continue
			}
			purgeEntireCacheRoot(cleanRoot)
			if hasAnyCacheEntries(cleanRoot) {
				surviving = append(surviving, cleanRoot)
			}
		}
		if beforeWorktreeCacheRegistryCommit != nil {
			beforeWorktreeCacheRegistryCommit()
		}
		worktreeCacheRegistryMu.Lock()
		reconcileWorktreeCacheRootsLocked(regPath, roots, surviving)
		worktreeCacheRegistryMu.Unlock()
		return
	}

	cutoff := now.Add(-targetCacheMaxAge)
	var allEntries []cacheEntryRecord
	var candidateRoots []string

	for _, rawRoot := range roots {
		if ctx.Err() != nil {
			return
		}
		cacheRoot := filepath.Clean(rawRoot)
		if filepath.Base(cacheRoot) != TargetCacheDirName || !isDir(cacheRoot) {
			continue
		}
		cleanStaleTargetStages(cacheRoot)

		entries, err := os.ReadDir(cacheRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || !isCacheEntryKey(e.Name()) {
				continue
			}
			dir := filepath.Join(cacheRoot, e.Name())
			updatedAt := cacheEntryUpdatedAt(dir, e)
			if updatedAt.Before(cutoff) {
				removeCacheEntryLocked(cacheRoot, e.Name(), dir)
			}
		}

		pruneWarmTargetCaches(cacheRoot, maxWarmTargetCaches)
		pruneWarmCachesByBucket(cacheRoot, cacheEntryBucket(nodeCachePrefix+"default"), maxWarmTargetCaches)

		entries, err = os.ReadDir(cacheRoot)
		if err != nil {
			continue
		}
		keptForRoot := 0
		for _, e := range entries {
			if !e.IsDir() || !isCacheEntryKey(e.Name()) {
				continue
			}
			dir := filepath.Join(cacheRoot, e.Name())
			allEntries = append(allEntries, cacheEntryRecord{
				root:      cacheRoot,
				key:       e.Name(),
				dir:       dir,
				updatedAt: cacheEntryUpdatedAt(dir, e),
				sizeBytes: dirAllocatedBytes(dir),
			})
			keptForRoot++
		}
		if keptForRoot == 0 {
			removeEmptyCacheRootIfIdle(cacheRoot)
		} else {
			candidateRoots = append(candidateRoots, cacheRoot)
		}
	}

	budget := budgetOverride
	if budget < 0 && len(candidateRoots) > 0 {
		budget = effectiveWorktreeCacheBudget(candidateRoots[0])
	}
	if budget >= 0 && len(allEntries) > 0 {
		var total int64
		for _, rec := range allEntries {
			total += rec.sizeBytes
		}
		if budget == 0 || total > budget {
			slices.SortFunc(allEntries, func(a, b cacheEntryRecord) int {
				if a.updatedAt.Before(b.updatedAt) {
					return -1
				}
				if b.updatedAt.Before(a.updatedAt) {
					return 1
				}
				return strings.Compare(a.key, b.key)
			})
			for _, rec := range allEntries {
				if (budget > 0 && total <= budget) || ctx.Err() != nil {
					break
				}
				if removeCacheEntryLocked(rec.root, rec.key, rec.dir) {
					total -= rec.sizeBytes
				}
			}
		}
	}

	var survivingRoots []string
	for _, root := range candidateRoots {
		if hasAnyCacheEntries(root) {
			survivingRoots = append(survivingRoots, root)
		} else {
			removeEmptyCacheRootIfIdle(root)
		}
	}
	if beforeWorktreeCacheRegistryCommit != nil {
		beforeWorktreeCacheRegistryCommit()
	}
	worktreeCacheRegistryMu.Lock()
	reconcileWorktreeCacheRootsLocked(regPath, roots, survivingRoots)
	worktreeCacheRegistryMu.Unlock()
}

// PruneOrphanWorktreeCacheByCommon cleans redundant repo caches once all linked worktrees are removed
// and the main checkout already retains its own warm build dependencies.
func (n *Service) PruneOrphanWorktreeCacheByCommon(ctx context.Context, commonDir string) {
	if n == nil || commonDir == "" {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cacheRoot := filepath.Join(filepath.Clean(commonDir), TargetCacheDirName)
	if !isDir(cacheRoot) {
		return
	}
	listOut, err := GitTimed(cctx, commonDir, 10*time.Second, "worktree", "list", "--porcelain")
	if err != nil {
		return
	}
	wtCount := 0
	for _, line := range strings.Split(listOut, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "worktree ") {
			wtCount++
		}
	}
	if wtCount > 1 {
		return
	}

	mainCheckout := WorktreeMainCheckout(cctx, filepath.Clean(commonDir))
	enabled := n.state.buildCache.Load()
	warmCargo := warmCargoBuckets(mainCheckout)
	mainWarmNode := mainCheckout != "" && hasAnyWarmNodeModules(mainCheckout)

	entries, err := os.ReadDir(cacheRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !isCacheEntryKey(e.Name()) {
			continue
		}
		removeCargo := strings.HasPrefix(e.Name(), "cargo-") && (!enabled || warmCargo[cargoCacheBucket(e.Name())])
		removeNode := strings.HasPrefix(e.Name(), nodeCachePrefix) && (!enabled || mainWarmNode)
		if removeCargo || removeNode {
			removeCacheEntryLocked(cacheRoot, e.Name(), filepath.Join(cacheRoot, e.Name()))
		}
	}
	if !hasAnyCacheEntries(cacheRoot) {
		removeEmptyCacheRootIfIdle(cacheRoot)
		n.removeWorktreeCacheRoot(cacheRoot)
	}
}

func warmCargoBuckets(checkout string) map[string]bool {
	out := make(map[string]bool)
	if checkout == "" {
		return out
	}
	for _, rel := range discoverCargoWorkspaceDirs(checkout) {
		wsDir := pkgSubdirPath(checkout, rel)
		if hasWarmCargoTarget(filepath.Join(wsDir, "target")) {
			out[cargoCacheBucket(cargoWorkspaceCacheKey(checkout, rel))] = true
		}
	}
	return out
}

func hasAnyWarmNodeModules(checkout string) bool {
	for _, rel := range discoverNodePackageDirs(checkout) {
		if isDir(filepath.Join(pkgSubdirPath(checkout, rel), nodeModulesDirName)) {
			return true
		}
	}
	return false
}

func isCacheEntryKey(name string) bool {
	return strings.HasPrefix(name, "cargo-") || strings.HasPrefix(name, nodeCachePrefix)
}

func cacheEntryUpdatedAt(dir string, de os.DirEntry) time.Time {
	return cacheEntryUpdatedAtTime(dir, de)
}

func isLowDiskSpace(samplePath string) bool {
	avail, err := availableDiskBytes(samplePath)
	return err == nil && avail < targetCacheLowDiskWatermark
}

func effectiveWorktreeCacheBudget(samplePath string) int64 {
	avail, err := availableDiskBytes(samplePath)
	if err != nil {
		return targetCacheDefaultBudget
	}
	if avail < targetCacheLowDiskWatermark {
		return 0
	}
	capByDisk := avail / targetCacheDiskShareDivisor
	if capByDisk > uint64(targetCacheDefaultBudget) {
		return targetCacheDefaultBudget
	}
	return int64(capByDisk)
}

func dirAllocatedBytes(root string) int64 {
	type inodeID struct {
		dev, ino uint64
	}
	seen := make(map[inodeID]bool)
	var total int64
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			return nil
		}
		if dev, ino, nlink, allocBytes, ok := pathDiskStat(p, info); ok {
			id := inodeID{dev: dev, ino: ino}
			if seen[id] {
				return nil
			}
			seen[id] = true
			if nlink > 1 {
				return nil
			}
			total += allocBytes
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}

func removeCacheEntryLocked(cacheRoot, key, entryDir string) bool {
	lockPath := targetCacheLockPath(cacheRoot, key)
	unlock, locked, err := tryAcquireTargetCacheLock(lockPath)
	if err != nil || !locked {
		return false
	}
	err = removeTreeForced(entryDir)
	if runtime.GOOS == "windows" {
		unlock()
		if err != nil {
			return false
		}
		_ = os.Remove(lockPath)
		return true
	}
	defer unlock()
	if err != nil {
		return false
	}
	_ = os.Remove(lockPath)
	return true
}

func hasAnyCacheEntries(cacheRoot string) bool {
	entries, err := os.ReadDir(cacheRoot)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() && isCacheEntryKey(e.Name()) {
			return true
		}
	}
	return false
}

func removeEmptyCacheRootIfIdle(cacheRoot string) {
	entries, err := os.ReadDir(cacheRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && isCacheEntryKey(e.Name()) {
			return
		}
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			_ = removeTreeForced(filepath.Join(cacheRoot, e.Name()))
		}
	}
	_ = os.Remove(cacheRoot)
}

func purgeEntireCacheRoot(cacheRoot string) {
	cleanStaleTargetStages(cacheRoot)
	entries, err := os.ReadDir(cacheRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && isCacheEntryKey(e.Name()) {
			removeCacheEntryLocked(cacheRoot, e.Name(), filepath.Join(cacheRoot, e.Name()))
		}
	}
	removeEmptyCacheRootIfIdle(cacheRoot)
}
