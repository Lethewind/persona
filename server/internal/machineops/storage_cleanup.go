package machineops

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	machineprobe "github.com/nwverse/persona/server/internal/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sysmon"
)

const (
	StorageCodeBadRequest        = "bad_request"
	StorageCodeConfirmNeeded     = "confirmation_required"
	storageDockerCmdTimeout      = 5 * time.Second
	storageDockerPruneTimeout    = 45 * time.Second
	storageGitCmdTimeout         = 5 * time.Second
	storageCleanupDefaultTimeout = 90 * time.Second // strictly shorter than hub's 120s cleanup RPC timeout
)

// cleanupDeps is the injected operating-system seam for the storage cleanup engine.
// Its exported alias lets the node composition root and white-box tests construct it
// without adding an exported-field record to the package's domain ratchet.
type cleanupDeps struct {
	StorageUsers   func(context.Context) machineprobe.CacheInUse
	GOOS           string
	Home           string
	DataDir        string
	Getenv         func(string) string
	Available      func(string) (int64, bool)
	RunCmd         func(ctx context.Context, name string, args ...string) ([]byte, error)
	LookPath       func(string) (string, error)
	ActiveLogFiles func(ctx context.Context, dirs []string) map[string]bool
	CleanupTimeout time.Duration
}

// CleanupDeps is the construction alias for cleanupDeps.
type CleanupDeps = cleanupDeps

// NewCleanupDeps wires the real operating-system calls for the node.
func NewCleanupDeps(home, dataDir string, logger *log.Logger) CleanupDeps {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if dataDir == "" && home != "" {
		dataDir = filepath.Join(home, ".persona")
	}
	runCmd := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
	return cleanupDeps{
		GOOS:         runtime.GOOS,
		Home:         home,
		DataDir:      dataDir,
		Getenv:       os.Getenv,
		Available:    sysmon.AvailableBytes,
		RunCmd:       runCmd,
		LookPath:     exec.LookPath,
		StorageUsers: machineprobe.StorageUsers,
		ActiveLogFiles: func(ctx context.Context, dirs []string) map[string]bool {
			return machineprobe.ActiveStorageLogs(ctx, logger, dirs)
		},
		CleanupTimeout: storageCleanupDefaultTimeout,
	}
}

// RunStorageCleanup runs machine.storage.cleanup: preview (dry_run) or confirmation-gated selective cleanup.
func RunStorageCleanup(ctx context.Context, deps CleanupDeps, params proto.StorageCleanupParams) (proto.StorageCleanupResult, error) {
	if len(params.Targets) == 0 {
		return proto.StorageCleanupResult{}, &rpc.Error{Code: StorageCodeBadRequest, Message: "no cleanup targets specified"}
	}
	for _, id := range params.Targets {
		if !slices.Contains(proto.StorageCleanupTargetIDs, id) {
			return proto.StorageCleanupResult{}, &rpc.Error{Code: StorageCodeBadRequest, Message: fmt.Sprintf("unknown cleanup target %q", id)}
		}
	}
	if !params.DryRun && !params.Confirm {
		return proto.StorageCleanupResult{}, &rpc.Error{Code: StorageCodeConfirmNeeded, Message: "selective cleanup requires dry_run=true or confirm=true"}
	}

	overallTimeout := deps.CleanupTimeout
	if overallTimeout <= 0 {
		overallTimeout = storageCleanupDefaultTimeout
	}
	cleanupCtx, cancelCleanup := context.WithTimeout(ctx, overallTimeout)
	defer cancelCleanup()

	dirTargets := machineprobe.StorageTargets(deps.GOOS, deps.Home, deps.DataDir, deps.Getenv)
	inUse := deps.StorageUsers(cleanupCtx)

	var before int64
	if !params.DryRun && deps.Home != "" {
		before, _ = deps.Available(deps.Home)
	}

	out := proto.StorageCleanupResult{
		DryRun:          params.DryRun,
		AvailableBefore: before,
		Items:           make([]proto.StorageCleanupItem, 0, len(params.Targets)),
	}

	seen := map[string]bool{}
	var estimated int64
	var reportedCleaned int64

	for _, id := range params.Targets {
		if seen[id] {
			continue
		}
		seen[id] = true
		if cleanupCtx.Err() != nil {
			out.Items = append(out.Items, proto.StorageCleanupItem{
				TargetID: id,
				Status:   proto.StorageCleanupSkipped,
				Error:    "cleanup deadline exceeded",
			})
			continue
		}
		var item proto.StorageCleanupItem
		switch id {
		case proto.StorageTargetDockerBuildCache:
			item = cleanupDockerBuildCache(cleanupCtx, deps, params.DryRun)
		case proto.StorageTargetGitWorktreesPrune:
			item = cleanupGitWorktreesPrune(cleanupCtx, deps, params.DryRun)
		default:
			item = cleanupDirTarget(cleanupCtx, deps, dirTargets, id, inUse, params.DryRun)
		}
		if item.Status == proto.StorageCleanupPreview || item.Status == proto.StorageCleanupCleaned {
			estimated += item.Bytes
		}
		if item.Status == proto.StorageCleanupCleaned {
			reportedCleaned += item.Bytes
		}
		out.Items = append(out.Items, item)
	}

	out.EstimatedBytes = estimated
	if !params.DryRun {
		if deps.Home != "" {
			after, ok := deps.Available(deps.Home)
			if ok {
				out.AvailableAfter = after
				out.FreedBytes = max(after-before, 0)
			}
		}
		if out.FreedBytes == 0 && reportedCleaned > 0 {
			out.FreedBytes = reportedCleaned
		}
	}
	return out, nil
}

func cleanupDirTarget(ctx context.Context, deps CleanupDeps, targets map[string]machineprobe.StorageTarget, id string, inUse machineprobe.CacheInUse, dryRun bool) proto.StorageCleanupItem {
	spec, ok := targets[id]
	if !ok {
		return proto.StorageCleanupItem{TargetID: id, Status: proto.StorageCleanupMissing}
	}
	item, paths := spec.Inspect(ctx, deps.Home, inUse, deps.ActiveLogFiles)
	if dryRun || item.Status != proto.StorageCleanupPreview {
		return item
	}
	if id == proto.StorageTargetPersonaLogs {
		return cleanupRotatedLogs(ctx, deps, paths, item)
	}
	return cleanupDirs(ctx, deps, paths, item)
}

func cleanupDirs(ctx context.Context, deps CleanupDeps, guarded []string, item proto.StorageCleanupItem) proto.StorageCleanupItem {
	for _, d := range guarded {
		if err := emptyStorageDirContents(ctx, d); err != nil {
			item.Status = proto.StorageCleanupFailed
			item.Error = machineprobe.SanitizeStorageError(deps.Home, err)
			return item
		}
	}
	item.Status = proto.StorageCleanupCleaned
	return item
}

func cleanupRotatedLogs(ctx context.Context, deps CleanupDeps, filesToRemove []string, item proto.StorageCleanupItem) proto.StorageCleanupItem {
	var firstErr error
	failed := 0
	for _, p := range filesToRemove {
		if err := ctx.Err(); err != nil {
			item.Status = proto.StorageCleanupFailed
			item.Error = machineprobe.SanitizeStorageError(deps.Home, err)
			return item
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			firstErr = cmp.Or(firstErr, err)
			failed++
		}
	}
	if failed > 0 {
		if failed > 1 {
			firstErr = fmt.Errorf("%w (and %d more)", firstErr, failed-1)
		}
		item.Status = proto.StorageCleanupFailed
		item.Error = machineprobe.SanitizeStorageError(deps.Home, firstErr)
		return item
	}
	item.Status = proto.StorageCleanupCleaned
	return item
}

func cleanupDockerBuildCache(ctx context.Context, deps CleanupDeps, dryRun bool) proto.StorageCleanupItem {
	item := proto.StorageCleanupItem{
		TargetID: proto.StorageTargetDockerBuildCache,
		Action:   "docker builder prune -f",
		Status:   proto.StorageCleanupMissing,
	}
	if _, err := deps.LookPath("docker"); err != nil {
		item.Status = proto.StorageCleanupSkipped
		item.Error = "docker not installed"
		return item
	}
	dfCtx, cancelDF := context.WithTimeout(ctx, storageDockerCmdTimeout)
	raw, err := deps.RunCmd(dfCtx, "docker", "system", "df", "--format", "json")
	cancelDF()
	if err != nil {
		item.Status = proto.StorageCleanupSkipped
		item.Error = "docker daemon unavailable"
		return item
	}

	buildReclaimable := machineprobe.DockerBuildCacheBytes(raw)
	if buildReclaimable == 0 {
		return item
	}
	item.Bytes = buildReclaimable
	if dryRun {
		item.Status = proto.StorageCleanupPreview
		return item
	}
	pruneCtx, cancelPrune := context.WithTimeout(ctx, storageDockerPruneTimeout)
	out, err := deps.RunCmd(pruneCtx, "docker", "builder", "prune", "-f")
	cancelPrune()
	if err != nil {
		item.Status = proto.StorageCleanupFailed
		item.Error = "docker builder prune failed"
		return item
	}
	if reclaimed := parseDockerReclaimedLine(out); reclaimed > 0 {
		item.Bytes = reclaimed
	}
	item.Status = proto.StorageCleanupCleaned
	return item
}

func parseDockerReclaimedLine(out []byte) int64 {
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if rest, ok := strings.CutPrefix(line, "Total reclaimed space:"); ok {
			return machineprobe.ParseHumanBytes(strings.TrimSpace(rest))
		}
	}
	return 0
}

func cleanupGitWorktreesPrune(ctx context.Context, deps CleanupDeps, dryRun bool) proto.StorageCleanupItem {
	item := proto.StorageCleanupItem{
		TargetID: proto.StorageTargetGitWorktreesPrune,
		Action:   "git worktree prune",
		Status:   proto.StorageCleanupMissing,
	}
	if _, err := deps.LookPath("git"); err != nil {
		item.Status = proto.StorageCleanupSkipped
		item.Error = "git not installed"
		return item
	}

	repos, display := machineprobe.WorktreeRepositories(deps.Home, deps.DataDir)
	if len(repos) == 0 {
		return item
	}
	item.Path = display
	if dryRun {
		item.Status = proto.StorageCleanupPreview
		return item
	}
	for _, repo := range repos {
		cmdCtx, cancel := context.WithTimeout(ctx, storageGitCmdTimeout)
		_, err := deps.RunCmd(cmdCtx, "git", "-C", repo, "worktree", "prune")
		cancel()
		if err != nil {
			item.Status = proto.StorageCleanupFailed
			item.Error = machineprobe.SanitizeStorageError(deps.Home, err)
			return item
		}
	}
	item.Status = proto.StorageCleanupCleaned
	return item
}

func emptyStorageDirContents(ctx context.Context, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var firstErr error
	failed := 0
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := filepath.Join(dir, e.Name())
		err := os.RemoveAll(p)
		if err != nil && e.IsDir() {
			makeStorageDirWritable(p)
			err = os.RemoveAll(p)
		}
		if err != nil {
			firstErr = cmp.Or(firstErr, err)
			failed++
		}
	}
	if failed > 1 {
		return fmt.Errorf("%w (and %d more)", firstErr, failed-1)
	}
	return firstErr
}

func makeStorageDirWritable(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if d == nil || !d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			_ = os.Chmod(p, info.Mode().Perm()|0o700)
		}
		return nil
	})
}
