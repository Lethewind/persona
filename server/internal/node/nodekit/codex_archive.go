package nodekit

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ResolveCodexRolloutPath checks path and, when a .jsonl path is missing on disk, its compressed .jsonl.zst
// counterpart before falling back to a rollout directory lookup.
func ResolveCodexRolloutPath(path string, presence func(string) (bool, error)) (string, error) {
	if path == "" {
		return "", os.ErrNotExist
	}
	if _, err := presence(path); err == nil {
		return path, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if strings.HasSuffix(path, ".jsonl") {
		zst := path + ".zst"
		if _, err := presence(zst); err == nil {
			return zst, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", os.ErrNotExist
}

// CodexPathArchived reports whether path lies directly inside home's archived_sessions directory.
// It compares directory identity via os.SameFile (reusing parent stats already recorded in pass)
// before falling back to realPath, avoiding per-directory EvalSymlinks walks across
// sessions/YYYY/MM/DD on every 1s list pass while still resolving symlinked home aliases.
func CodexPathArchived(home, path string, stat func(string) (os.FileInfo, error), realPath func(string) string) bool {
	if path == "" || home == "" {
		return false
	}
	archivedDir := filepath.Join(home, "archived_sessions")
	var dir string
	if CleanAbsolutePollPath(path) {
		dir = PollParentDir(path)
	} else {
		dir = filepath.Dir(path)
	}
	if dir == archivedDir {
		return true
	}
	archivedInfo, archivedErr := stat(archivedDir)
	if archivedErr == nil {
		if dirInfo, err := stat(dir); err == nil {
			return os.SameFile(dirInfo, archivedInfo)
		}
	} else if errors.Is(archivedErr, os.ErrNotExist) {
		if _, err := stat(dir); err == nil {
			return false
		}
	}
	return realPath(dir) == archivedDir
}

// StoppedHistory supplies a read-only candidate for the existing transcript
// verification path. A retained launch with no readable file supplies none.
func StoppedHistory(id, path string, cause proto.StopCause, sub bool) *proto.Session {
	if path == "" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return nil
	}
	return &proto.Session{SessionID: id, Agent: "codex", SourceKind: "codex_history", IsSubagent: sub,
		Status: proto.StatusOffline, State: proto.StateOffline, Rev: fi.Size(), UpdatedAt: fi.ModTime(),
		Capabilities: &proto.SessionCapabilities{Read: true, StopCause: cause}}
}

// NewestTranscriptFirst orders history copies in place by descending mtime,
// retaining discovery order on a tie. A list pass shares its stat cache here.
func NewestTranscriptFirst(paths []string, stat func(string) (os.FileInfo, error)) []string {
	if len(paths) < 2 {
		return paths
	}
	mod := map[string]time.Time{}
	for _, p := range paths {
		if st, err := stat(p); err == nil {
			mod[p] = st.ModTime()
		}
	}
	sort.SliceStable(paths, func(i, j int) bool { return mod[paths[i]].After(mod[paths[j]]) })
	return paths
}

// UnloadedOnAll checks every app-server for the home, including threads the
// display filters out. A missing or changed connection invalidates the read.
// The process scan between snapshots can also observe an independent writer.
func UnloadedOnAll[T comparable](ctx context.Context, thread string, snapshot func() (map[string]T, bool),
	reader func(T) func(context.Context, string, any, any) error, validID func(string) bool, noWriters func() bool) bool {
	peers, ok := snapshot()
	if !ok || !noWriters() {
		return false
	}
	for _, peer := range peers {
		call := reader(peer)
		if call == nil {
			return false
		}
		ids, err := LoadedForUpdate(ctx, call)
		if err != nil {
			return false
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if id == thread || !validID(id) || seen[id] {
				return false
			}
			seen[id] = true
		}
	}
	after, ok := snapshot()
	if !ok || !maps.Equal(peers, after) {
		return false
	}
	for _, peer := range after {
		if reader(peer) == nil {
			return false
		}
	}
	return ctx.Err() == nil
}
