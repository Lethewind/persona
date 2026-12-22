package node

import (
	"context"
	"errors"
	"os"
	"slices"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

func resolveCodexRolloutPath(path string, pass *codexListPass) (string, error) {
	return nodekit.ResolveCodexRolloutPath(localpath.StripWinExtendedPath(path), pass.pathPresence)
}

// The registry remembers routing identities, not whether a conversation is still
// listed. Reconcile moved rollouts before consulting stale Desktop/remote caches.
// Keep archived transcripts addressable by ID without advertising them as agents.
// pass (codexListPass) shares the rollout lookup and each directory's resolved path for the threads beside it.
func (n *Node) listedCodexSource(id string, src codexSource, pass *codexListPass) (codexSource, bool) {
	origPath := src.path
	if src.path != "" {
		if !pass.rolloutReadReady(src.home) {
			return src, false
		}
		resolved, err := resolveCodexRolloutPath(src.path, pass)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				n.logf("codex inventory: stat %s: %v", src.thread, err)
				return src, true
			}
			src.path = rolloutPathIn(src.home, src.thread, pass)
		} else {
			src.path = resolved
		}
	} else {
		src.path = rolloutPathIn(src.home, src.thread, pass)
	}
	if pass.homeUnavailable(src.home) {
		return src, false
	}
	// A missed path during refresh is inconclusive. Keep the registry path for revalidation on the next pass.
	if src.path != origPath && (src.path != "" || !pass.refreshingRollouts(src.home)) {
		n.cacheCodexSourcePath(id, origPath, src.path)
	}
	if n.codexSourceArchived(id, src, pass) {
		return src, false
	}
	if src.path != "" {
		return src, true
	}
	// A live app-server thread may not have written a rollout yet. A remembered
	// identity alone (after deletion or disconnection) is not an offline session.
	if _, _, err := n.codexOwner(id); err != errCodexNoOwner {
		return src, true
	}
	// Nor is one without a rollout, unless the Codex App's sidebar lists it and its database has it (codex_appdb.go).
	_, app := codexAppThreadOfIn(src, pass)
	return src, app
}

func codexPathArchived(home, path string, pass *codexListPass) bool {
	return nodekit.CodexPathArchived(home, path, pass.stat, pass.realPath)
}

// codexSourceArchived reports whether Codex has archived src (rollout moved to archived_sessions,
// state_*.sqlite archived != 0, or app-server thread/archived notification).
func (n *Node) codexSourceArchived(id string, src codexSource, pass *codexListPass) bool {
	if codexPathArchived(src.home, src.path, pass) {
		return true
	}
	if pass.archivedInDB(src.home, src.thread) {
		return true
	}
	if _, t, err := n.codexOwner(id); err == nil && t.archived {
		return true
	}
	return false
}

// codexSessionArchived reports whether Codex has archived session id without blocking on unavailable homes.
func (n *Node) codexSessionArchived(id string, pass *codexListPass) bool {
	if _, t, err := n.codexOwner(id); err == nil && t.archived {
		return true
	}
	var home, thread, path string
	if n.codices != nil {
		if src, known := n.codexSource(id); known {
			home, thread, path = src.home, src.thread, src.path
		}
	}
	if home == "" {
		home = canonicalCodexHomeIn(n.codexHome(), n.home, pass)
		thread = id
	}
	if home == "" || pass.homeUnavailable(home) {
		return false
	}
	if pass.archivedInDB(home, thread) {
		return true
	}
	if path != "" {
		if resolved, err := resolveCodexRolloutPath(path, pass); err == nil {
			path = resolved
		} else {
			path = rolloutPathIn(home, thread, pass)
		}
	} else {
		path = rolloutPathIn(home, thread, pass)
	}
	return codexPathArchived(home, path, pass)
}

// An archive can still be loaded. Check the actual app-server lists, including
// threads filtered from the display, and fence reconnects across the probe.
func (n *Node) codexThreadUnheld(ctx context.Context, id string, src codexSource) bool {
	r := n.codices
	servers := func() (map[string]*codexRemote, bool) {
		if n.runtimes.holdsNativeThread(id, src.thread) {
			return nil, false
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if !r.handed || r.liveRollouts[id] != "" || r.liveRollouts[src.thread] != "" ||
			n.codexDirBlockedLocked(src.home) || !slices.Contains(r.config.Homes, src.home) {
			return nil, false
		}
		peers := map[string]*codexRemote{}
		for _, spec := range r.config.Servers {
			if spec.Home == src.home && (r.remotes[spec.ID] == nil || r.remotes[spec.ID].spec != spec) {
				return nil, false
			}
		}
		for key, c := range r.remotes {
			if c.spec.Home == src.home {
				peers[key] = c
			}
		}
		return peers, true
	}
	if !nodekit.UnloadedOnAll(ctx, src.thread, servers, func(c *codexRemote) func(context.Context, string, any, any) error {
		c.mu.Lock()
		wire, ready := c.wire, c.ready
		_, tracked := c.threads[src.thread]
		c.mu.Unlock()
		if !ready || wire == nil || tracked || c.hasThreadAsk(src.thread) {
			return nil
		}
		return wire.call
	}, validID, func() bool {
		if n.codexWriterLockHeld(src) {
			return false
		}
		writers, err := n.takeoverWriters(src)
		return err == nil && len(writers) == 0
	}) {
		return false
	}
	return !n.codexWriterLockHeld(src) && ctx.Err() == nil
}
