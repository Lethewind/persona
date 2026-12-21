package machineops

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	machineprobe "github.com/nwverse/persona/server/internal/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func testStorageDeps(t *testing.T) (CleanupDeps, string, string) {
	t.Helper()
	home := t.TempDir()
	dataDir := filepath.Join(home, ".persona")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	deps := CleanupDeps{
		GOOS:      "linux",
		Home:      home,
		DataDir:   dataDir,
		Getenv:    func(string) string { return "" },
		Available: func(string) (int64, bool) { return 50 << 30, true },
		LookPath:  func(string) (string, error) { return "", errors.New("not found") },
		RunCmd:    func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("not called") },
		StorageUsers: func(context.Context) machineprobe.CacheInUse {
			return func([]string) (bool, bool) { return false, false }
		},
		ActiveLogFiles: func(context.Context, []string) map[string]bool {
			return map[string]bool{}
		},
	}
	return deps, home, dataDir
}

func writeStorageFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMachineStorageCleanupValidationAndPreviewAndExecute(t *testing.T) {
	deps, home, dataDir := testStorageDeps(t)
	writeStorageFile(t, filepath.Join(home, ".cache", "pip", "a.whl"), 2048)
	activeLogPath := filepath.Join(dataDir, "logs", "node.log")
	rotatedLogPath := filepath.Join(dataDir, "logs", "node.log.1")
	writeStorageFile(t, activeLogPath, 512)
	writeStorageFile(t, rotatedLogPath, 1024)

	// Reject empty targets
	if _, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{DryRun: true}); err == nil {
		t.Fatal("expected error for empty targets")
	}
	// Reject arbitrary path / non-allowlisted target
	if _, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{Targets: []string{"/etc"}, Confirm: true}); err == nil {
		t.Fatal("expected error for unknown target")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != StorageCodeBadRequest {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	// Reject unconfirmed live cleanup
	if _, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{Targets: []string{proto.StorageTargetPipCache}}); err == nil {
		t.Fatal("expected confirmation_required error")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != StorageCodeConfirmNeeded {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	// Dry-run preview must NOT delete files and must only count rotated logs (not active node.log)
	prev, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetPipCache, proto.StorageTargetPersonaLogs},
		DryRun:  true,
	})
	if err != nil {
		t.Fatalf("preview failed: %v", err)
	}
	if !prev.DryRun || prev.EstimatedBytes != 3072 || prev.FreedBytes != 0 || len(prev.Items) != 2 {
		t.Fatalf("unexpected preview result: %+v", prev)
	}
	if _, err := os.Stat(filepath.Join(home, ".cache", "pip", "a.whl")); err != nil {
		t.Fatalf("dry run deleted pip cache file: %v", err)
	}
	if _, err := os.Stat(rotatedLogPath); err != nil {
		t.Fatalf("dry run deleted rotated log file: %v", err)
	}

	// Confirmed execution deletes pip cache & rotated log while keeping active node.log intact
	res, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetPipCache, proto.StorageTargetPersonaLogs},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if res.DryRun || res.FreedBytes != 3072 {
		t.Fatalf("unexpected cleanup result: %+v", res)
	}
	for _, it := range res.Items {
		if it.Status != proto.StorageCleanupCleaned {
			t.Errorf("item %+v not cleaned", it)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".cache", "pip", "a.whl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pip file still exists after cleanup")
	}
	if st, err := os.Stat(filepath.Join(home, ".cache", "pip")); err != nil || !st.IsDir() {
		t.Fatalf("pip dir itself should be preserved: %v", err)
	}
	if _, err := os.Stat(rotatedLogPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rotated log file still exists after cleanup")
	}
	if st, err := os.Stat(activeLogPath); err != nil || st.Size() != 512 {
		t.Fatalf("active node.log must remain intact after cleanup: %v", err)
	}
}

func TestMachineStorageCleanupRefusesSymlinkEscapeAndRespectsInUse(t *testing.T) {
	deps, home, _ := testStorageDeps(t)
	outside := t.TempDir()
	writeStorageFile(t, filepath.Join(outside, "secret.txt"), 1024)
	if err := os.MkdirAll(filepath.Join(home, ".cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, ".cache", "pip")); err != nil {
		t.Fatal(err)
	}
	writeStorageFile(t, filepath.Join(home, ".cache", "go-build", "build.o"), 1024)

	deps.StorageUsers = func(context.Context) machineprobe.CacheInUse {
		return func(users []string) (bool, bool) { return slices.Contains(users, "go"), false }
	}

	res, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetPipCache, proto.StorageTargetGoBuild},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("cleanup returned err: %v", err)
	}
	if res.Items[0].Status != proto.StorageCleanupFailed {
		t.Errorf("symlink target status = %q, want failed", res.Items[0].Status)
	}
	if _, err := os.Stat(filepath.Join(outside, "secret.txt")); err != nil {
		t.Fatalf("symlink escape removed outside file!")
	}
	if res.Items[1].Status != proto.StorageCleanupInUse {
		t.Errorf("in-use target status = %q, want in_use", res.Items[1].Status)
	}
}

func TestMachineStorageCleanupFailsClosedWhenProcessListUnavailable(t *testing.T) {
	deps, home, dataDir := testStorageDeps(t)
	goFile := filepath.Join(home, ".cache", "go-build", "build.o")
	npmFile := filepath.Join(home, ".npm", "_cacache", "tar.tgz")
	pipFile := filepath.Join(home, ".cache", "pip", "wheel.whl")
	backupFile := filepath.Join(dataDir, "backups", "old.tar")
	writeStorageFile(t, goFile, 2048)
	writeStorageFile(t, npmFile, 1024)
	writeStorageFile(t, pipFile, 512)
	writeStorageFile(t, backupFile, 4096)

	deps.StorageUsers = func(context.Context) machineprobe.CacheInUse {
		return func(users []string) (bool, bool) { return len(users) > 0, len(users) > 0 }
	}
	// Confirmed cleanup must refuse toolchain caches (in_use) and leave their files intact,
	// while non-toolchain persona-backups can still be cleaned.
	res, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{
			proto.StorageTargetGoBuild,
			proto.StorageTargetNpmCache,
			proto.StorageTargetPipCache,
			proto.StorageTargetPersonaBackups,
		},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("cleanup returned err: %v", err)
	}
	for i, wantID := range []string{proto.StorageTargetGoBuild, proto.StorageTargetNpmCache, proto.StorageTargetPipCache} {
		if res.Items[i].TargetID != wantID || res.Items[i].Status != proto.StorageCleanupInUse {
			t.Errorf("item[%d] = %+v, want %s with status in_use", i, res.Items[i], wantID)
		}
	}
	if res.Items[3].Status != proto.StorageCleanupCleaned {
		t.Errorf("persona-backups status = %q, want cleaned", res.Items[3].Status)
	}
	for _, keep := range []string{goFile, npmFile, pipFile} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("cache file %s was deleted despite unavailable process list: %v", keep, err)
		}
	}
	if _, err := os.Stat(backupFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup file should have been cleaned")
	}
}

func TestMachineStorageCleanupOutsideHome(t *testing.T) {
	home, outsideDataDir := t.TempDir(), t.TempDir()
	// End-to-end persona-backups cleanup with dataDir outside home and missing update/development-backups:
	// existing backups dir must be cleaned without failing on missing sibling path.
	deps, _, _ := testStorageDeps(t)
	deps.Home = home
	deps.DataDir = outsideDataDir
	backupFile := filepath.Join(outsideDataDir, "backups", "snap-2.tar")
	writeStorageFile(t, backupFile, 2048)
	res, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetPersonaBackups},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("persona-backups cleanup returned err: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].Status != proto.StorageCleanupCleaned || res.Items[0].Bytes != 2048 {
		t.Fatalf("expected persona-backups cleaned with 2048 bytes, got %+v", res.Items)
	}
	if _, err := os.Stat(backupFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected backupFile to be removed")
	}
}

func TestMachineStorageCleanupNpmCache(t *testing.T) {
	// 1. npm_config_cache pointing directly to a flat cache root (no _cacache child) is honored directly.
	deps, home, _ := testStorageDeps(t)
	flatNpmCache := filepath.Join(home, "custom-npm-cache")
	flatFile := filepath.Join(flatNpmCache, "content-v2.bin")
	writeStorageFile(t, flatFile, 4096)
	deps.Getenv = func(k string) string {
		if k == "npm_config_cache" {
			return flatNpmCache
		}
		return ""
	}
	res, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetNpmCache},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("npm cleanup failed: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].Status != proto.StorageCleanupCleaned || res.Items[0].Bytes != 4096 {
		t.Fatalf("expected flat npm cache cleaned, got %+v", res.Items)
	}
	if _, err := os.Stat(flatFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected flat npm cache file to be deleted")
	}

	// 2. When npm_config_cache has a _cacache subdirectory, target _cacache without wiping sibling files.
	nestedRoot := filepath.Join(home, "nested-npm")
	siblingConfig := filepath.Join(nestedRoot, "keep-me.txt")
	nestedCacheFile := filepath.Join(nestedRoot, "_cacache", "index-v5.json")
	writeStorageFile(t, siblingConfig, 128)
	writeStorageFile(t, nestedCacheFile, 2048)
	deps.Getenv = func(k string) string {
		if k == "npm_config_cache" {
			return nestedRoot
		}
		return ""
	}
	res2, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetNpmCache},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("nested npm cleanup failed: %v", err)
	}
	if len(res2.Items) != 1 || res2.Items[0].Status != proto.StorageCleanupCleaned || res2.Items[0].Bytes != 2048 {
		t.Fatalf("expected nested _cacache cleaned, got %+v", res2.Items)
	}
	if _, err := os.Stat(siblingConfig); err != nil {
		t.Fatalf("sibling file outside _cacache should be preserved: %v", err)
	}
	if _, err := os.Stat(nestedCacheFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nested _cacache file should be deleted")
	}

	// 3b. If `_cacache` is a symlink, resolveNpmCacheDir must return `_cacache` so guardStorageDir
	// rejects it instead of falling back to and wiping the parent cache root and sibling files.
	symRoot := filepath.Join(home, "symlinked-npm")
	symSibling := filepath.Join(symRoot, "npmrc-sibling.txt")
	writeStorageFile(t, symSibling, 256)
	realTarget := filepath.Join(home, "real-npm-store")
	realTargetFile := filepath.Join(realTarget, "blob.bin")
	writeStorageFile(t, realTargetFile, 1024)
	if err := os.Symlink(realTarget, filepath.Join(symRoot, "_cacache")); err != nil {
		t.Fatal(err)
	}
	deps.Getenv = func(k string) string {
		if k == "npm_config_cache" {
			return symRoot
		}
		return ""
	}
	symRes, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetNpmCache},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("symlinked npm cleanup returned rpc err: %v", err)
	}
	if len(symRes.Items) != 1 || symRes.Items[0].Status != proto.StorageCleanupFailed {
		t.Fatalf("expected symlinked _cacache cleanup to fail closed, got %+v", symRes.Items)
	}
	if _, err := os.Stat(symSibling); err != nil {
		t.Fatalf("sibling file in parent npm cache root must NOT be deleted: %v", err)
	}
	if _, err := os.Stat(realTargetFile); err != nil {
		t.Fatalf("symlink target file must NOT be deleted: %v", err)
	}

	// 3c. If `_cacache` is a regular file (non-directory), resolveNpmCacheDir must also return
	// `_cacache` so guardStorageDir rejects it without touching parent sibling files.
	fileRoot := filepath.Join(home, "file-cacache-npm")
	fileSibling := filepath.Join(fileRoot, "sibling.txt")
	cacacheFile := filepath.Join(fileRoot, "_cacache")
	writeStorageFile(t, fileSibling, 256)
	writeStorageFile(t, cacacheFile, 64)
	deps.Getenv = func(k string) string {
		if k == "npm_config_cache" {
			return fileRoot
		}
		return ""
	}
	fileRes, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetNpmCache},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("regular-file _cacache cleanup returned rpc err: %v", err)
	}
	if len(fileRes.Items) != 1 || fileRes.Items[0].Status != proto.StorageCleanupFailed {
		t.Fatalf("expected regular-file _cacache cleanup to fail closed, got %+v", fileRes.Items)
	}
	if _, err := os.Stat(fileSibling); err != nil {
		t.Fatalf("sibling file in parent npm cache root must NOT be deleted when _cacache is a file: %v", err)
	}
	if _, err := os.Stat(cacacheFile); err != nil {
		t.Fatalf("regular file _cacache must NOT be deleted: %v", err)
	}
}

func TestMachineStorageCleanupPreservesActiveAndOpenPersonaLogs(t *testing.T) {
	deps, _, dataDir := testStorageDeps(t)
	logsDir := filepath.Join(dataDir, "logs")
	activeNodeLog := filepath.Join(logsDir, "node.log")
	activeHubLog := filepath.Join(logsDir, "hub.log")
	rotatedLog1 := filepath.Join(logsDir, "node.log.1")
	rotatedLogGz := filepath.Join(logsDir, "node.log.2.gz")
	openRotatedLog := filepath.Join(logsDir, "link.log.1")

	writeStorageFile(t, activeNodeLog, 512)
	writeStorageFile(t, activeHubLog, 256)
	writeStorageFile(t, rotatedLog1, 1024)
	writeStorageFile(t, rotatedLogGz, 2048)
	writeStorageFile(t, openRotatedLog, 4096)

	realOpenRotated, err := filepath.EvalSymlinks(openRotatedLog)
	if err != nil {
		t.Fatal(err)
	}
	deps.ActiveLogFiles = func(context.Context, []string) map[string]bool {
		return map[string]bool{realOpenRotated: true}
	}

	// Confirmed cleanup deletes ONLY closed rotated logs; active *.log and open rotated log stay intact.
	res, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetPersonaLogs},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].Status != proto.StorageCleanupCleaned || res.Items[0].Bytes != 3072 {
		t.Fatalf("unexpected persona-logs cleanup result: %+v", res.Items)
	}
	for _, removed := range []string{rotatedLog1, rotatedLogGz} {
		if _, err := os.Stat(removed); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected rotated log %s to be removed", removed)
		}
	}
	for _, kept := range []string{activeNodeLog, activeHubLog, openRotatedLog} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected active/open log %s to remain intact: %v", kept, err)
		}
	}

	// Second confirmed run with only active/open logs remaining must report in_use and delete nothing.
	res2, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
		Targets: []string{proto.StorageTargetPersonaLogs},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("second cleanup failed: %v", err)
	}
	if len(res2.Items) != 1 || res2.Items[0].Status != proto.StorageCleanupInUse || res2.Items[0].Bytes != 0 {
		t.Fatalf("expected in_use when only active/open logs remain, got: %+v", res2.Items)
	}
	for _, kept := range []string{activeNodeLog, activeHubLog, openRotatedLog} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("second cleanup removed protected log %s: %v", kept, err)
		}
	}

	// Real open file handle via node.logger + /proc/self/fd must also protect an open rotated log file.
	liveLogFile, err := os.OpenFile(filepath.Join(logsDir, "live.log.1"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer liveLogFile.Close()
	if _, err := liveLogFile.WriteString("live log line\n"); err != nil {
		t.Fatal(err)
	}
	activeDeps := NewCleanupDeps(filepath.Dir(dataDir), dataDir, log.New(liveLogFile, "", 0))
	realLogsDir, err := filepath.EvalSymlinks(logsDir)
	if err != nil {
		t.Fatal(err)
	}
	active := activeDeps.ActiveLogFiles(t.Context(), []string{realLogsDir})
	realLivePath, err := filepath.EvalSymlinks(liveLogFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !active[realLivePath] {
		t.Fatalf("expected open logger file %s in active set %v", realLivePath, active)
	}
}

func TestMachineStorageCleanupOverallDeadlineTruncatesRemainingTargets(t *testing.T) {
	deps, home, dataDir := testStorageDeps(t)
	pipFile := filepath.Join(home, ".cache", "pip", "wheel.whl")
	backupFile := filepath.Join(dataDir, "backups", "snap.tar")
	writeStorageFile(t, pipFile, 2048)
	writeStorageFile(t, backupFile, 4096)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	deps.LookPath = func(bin string) (string, error) {
		if bin == "docker" {
			return "/usr/bin/docker", nil
		}
		return "", errors.New("missing")
	}
	deps.RunCmd = func(cmdCtx context.Context, name string, args ...string) ([]byte, error) {
		if name != "docker" {
			return nil, errors.New("unexpected command")
		}
		if _, hasDeadline := cmdCtx.Deadline(); !hasDeadline {
			t.Errorf("expected cleanup command context to carry bounded deadline")
		}
		if len(args) >= 2 && args[0] == "system" && args[1] == "df" {
			return []byte(`{"Type":"Build Cache","TotalCount":"2","Active":"0","Size":"100MB","Reclaimable":"100MB"}` + "\n"), nil
		}
		if len(args) >= 2 && args[0] == "builder" && args[1] == "prune" {
			// Simulate the overall cleanup deadline expiring just as target 1 completes.
			cancel()
			return []byte("Total reclaimed space: 100MB\n"), nil
		}
		return nil, errors.New("unexpected docker args")
	}

	res, err := RunStorageCleanup(ctx, deps, proto.StorageCleanupParams{
		Targets: []string{
			proto.StorageTargetDockerBuildCache,
			proto.StorageTargetPipCache,
			proto.StorageTargetPersonaBackups,
		},
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("cleanup returned unexpected rpc err: %v", err)
	}
	if len(res.Items) != 3 {
		t.Fatalf("expected 3 items, got %+v", res.Items)
	}
	if res.Items[0].TargetID != proto.StorageTargetDockerBuildCache || res.Items[0].Status != proto.StorageCleanupCleaned {
		t.Errorf("item[0] = %+v, want docker-build-cache cleaned", res.Items[0])
	}
	for i, wantID := range []string{proto.StorageTargetPipCache, proto.StorageTargetPersonaBackups} {
		it := res.Items[i+1]
		if it.TargetID != wantID || it.Status != proto.StorageCleanupSkipped || !strings.Contains(it.Error, "deadline") {
			t.Errorf("item[%d] = %+v, want %s skipped with deadline reason", i+1, it, wantID)
		}
	}
	for _, keep := range []string{pipFile, backupFile} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("skipped target file %s should remain intact: %v", keep, err)
		}
	}
	if res.FreedBytes != 100_000_000 {
		t.Errorf("FreedBytes = %d, want 100000000 from completed target", res.FreedBytes)
	}
}
