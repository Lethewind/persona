package node

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

// Blocked Codex home directories (#24650): parallel to claudedirs.go's blocked Claude Code config directories.
// Matching CODEX_HOME directories are excluded from process discovery, codex_inventory persistence, hooks.json
// installation, SQLite/rollout indexing, remote attachment and session listing. The node's own default home
// (~/.codex / LegacyHome) is never blocked.

func (n *Node) defaultCodexHomesLocked(pass *codexListPass) (def, legacy string) {
	def = canonicalCodexHomeIn(n.codexHome(), n.home, pass)
	if n.codices != nil {
		legacy = n.codices.config.LegacyHome
	}
	return def, legacy
}

func isDefaultCodexHome(canon, def, legacy string) bool {
	return codexhome.IsDefaultHome(canon, def, legacy)
}

func (n *Node) codexDirBlockedBy(raw, canon, def, legacy string, patterns []string, pass *codexListPass) bool {
	if len(patterns) == 0 || (raw == "" && canon == "") {
		return false
	}
	if canon == "" {
		canon = canonicalCodexHomeIn(raw, n.home, pass)
	}
	if isDefaultCodexHome(canon, def, legacy) {
		return false
	}
	if raw != "" && isDefaultCodexHome(canonicalCodexHomeIn(raw, n.home, pass), def, legacy) {
		return false
	}
	homeReal := realHome(n.home)
	if raw != "" && proto.DirPatternMatchedOn(raw, n.home, homeReal, patterns) != "" {
		return true
	}
	return canon != "" && proto.DirPatternMatchedOn(canon, n.home, homeReal, patterns) != ""
}

// codexDirBlockedLocked checks whether home matches the active blocklist. Caller holds n.codices.mu.
func (n *Node) codexDirBlockedLocked(home string) bool {
	if n == nil || n.codices == nil || len(n.codices.blockedDirs) == 0 {
		return false
	}
	def, legacy := n.defaultCodexHomesLocked(nil)
	return n.codexDirBlockedBy(home, canonicalCodexHome(home, n.home), def, legacy, n.codices.blockedDirs, nil)
}

// codexDirBlocked reports whether home matches any blocked Codex directory pattern. The default home is never blocked.
func (n *Node) codexDirBlocked(home string) bool {
	return n.codexDirBlockedIn(home, nil)
}

// The default home's canonical path is shared with the pass's other path lookups. The blocklist and legacy home
// are still read from the registry so a configuration update is visible during a rebuild.
func (n *Node) codexDirBlockedIn(home string, pass *codexListPass) bool {
	if n == nil || n.codices == nil {
		return false
	}
	n.codices.mu.Lock()
	if len(n.codices.blockedDirs) == 0 {
		n.codices.mu.Unlock()
		return false
	}
	patterns := slices.Clone(n.codices.blockedDirs)
	def, legacy := n.defaultCodexHomesLocked(pass)
	n.codices.mu.Unlock()
	return n.codexDirBlockedBy(home, canonicalCodexHomeIn(home, n.home, pass), def, legacy, patterns, pass)
}

// setBlockedCodexDirs applies the hub's blocked Codex directory patterns (node.configure codex_dirs_blocked),
// immediately pruning blocked homes, servers, threads, remotes and cached rows so no further hooks or SQLite scans
// touch them.
func (n *Node) setBlockedCodexDirs(patterns []string) {
	r := n.codices
	if r == nil {
		return
	}
	patterns = proto.CleanCodexDirPatterns(patterns)

	var prunedHomes []string
	var closedRemotes []*codexRemote
	r.mu.Lock()
	before := r.blockedDirs
	changed := !slices.Equal(before, patterns)
	r.blockedDirs = patterns
	def, legacy := n.defaultCodexHomesLocked(nil)
	isBlocked := func(home string) bool {
		return n.codexDirBlockedBy(home, canonicalCodexHome(home, n.home), def, legacy, patterns, nil)
	}
	prunedHomes, closedRemotes = n.removeCodexHomesLocked(isBlocked)
	r.mu.Unlock()
	n.finishCodexHomeRemoval(prunedHomes, closedRemotes, changed || len(prunedHomes) > 0 || len(closedRemotes) > 0, changed || len(prunedHomes) > 0 || len(closedRemotes) > 0)
}

// removeCodexHomesLocked detaches every registry, session and connection state for homes selected by shouldRemove.
// The caller holds r.mu and must call finishCodexHomeRemoval after unlocking to close connections and index scans.
func (n *Node) removeCodexHomesLocked(shouldRemove func(string) bool) ([]string, []*codexRemote) {
	r := n.codices
	var homes []string
	var closed []*codexRemote
	serverIDs := map[string]bool{}
	r.config.Homes = slices.DeleteFunc(r.config.Homes, func(h string) bool {
		if !shouldRemove(h) {
			return false
		}
		homes = append(homes, h)
		return true
	})
	r.config.Servers = slices.DeleteFunc(r.config.Servers, func(s proto.CodexServer) bool {
		if !shouldRemove(s.Home) {
			return false
		}
		serverIDs[s.ID] = true
		delete(r.remoteDiags, s.Endpoint)
		homes = append(homes, s.Home)
		return true
	})
	for id := range serverIDs {
		r.retryBook.Forget(id)
		delete(r.config.Joined, id)
	}
	for sid, inst := range r.config.Joined {
		if serverIDs[inst] {
			delete(r.config.Joined, sid)
		}
	}
	for id, src := range r.threads {
		if !shouldRemove(src.home) {
			continue
		}
		homes = append(homes, src.home)
		delete(r.threads, id)
		delete(r.lastRows, id)
		delete(r.liveRollouts, id)
		delete(r.liveEndpoints, id)
		delete(r.liveCanQuit, id)
		delete(r.desktopAsks, id)
		delete(r.unknownDesktopAsks, id)
		delete(r.config.Joined, id)
	}
	codexhome.DropHomeKeys(r.appThreadsGen, shouldRemove)
	codexhome.DropHomeKeys(r.rolloutSnaps, shouldRemove)
	codexhome.DropHomeKeys(r.stdioHomes, shouldRemove)
	codexhome.DropHomeKeys(r.desktopHomes, shouldRemove)
	codexhome.DropHomeKeys(r.daemonRestarts, shouldRemove)
	for pane, home := range r.byPane {
		if shouldRemove(home) {
			delete(r.byPane, pane)
			delete(r.byPanePID, pane)
			delete(r.byPanePIDStart, pane)
		}
	}
	for id, c := range r.remotes {
		if c == nil || !shouldRemove(c.spec.Home) {
			continue
		}
		homes = append(homes, c.spec.Home)
		closed = append(closed, c)
		delete(r.remotes, id)
		r.retryBook.Forget(id)
		delete(r.remoteDiags, c.spec.Endpoint)
	}
	return homes, closed
}

// finishCodexHomeRemoval closes detached remotes and drops caches whose locks must not be taken under r.mu.
func (n *Node) finishCodexHomeRemoval(homes []string, closed []*codexRemote, notify, remember bool) {
	r := n.codices
	for _, c := range closed {
		c.close()
	}
	if len(homes) > 0 {
		codexNativeQueueCache.Delete(homes...)
		r.index.mu.Lock()
		for _, h := range homes {
			delete(r.index.homes, h)
			delete(r.index.probes, h)
		}
		r.index.mu.Unlock()
	}
	if !notify {
		return
	}
	if remember {
		n.rememberCodex()
	}
	n.notifySessionsSoon()
	select {
	case r.reconnect <- struct{}{}:
	default:
	}
}

// The codex.dirs.list node RPC: every Codex home directory the node knows, blocked ones marked (#24650). Not bound to a
// session, so it is answered from the method table (node_methods.go), not a case in Node.handleMethod.
func init() { nodeRPC("codex.dirs.list", (*Node).codexDirsList) }

// codexDirsList answers the codex.dirs.list node RPC with listCodexDirs. It takes no params.
func (n *Node) codexDirsList(_ context.Context, _ json.RawMessage) (map[string]any, error) {
	return map[string]any{"dirs": n.listCodexDirs()}, nil
}

// listCodexDirs returns every Codex home directory the node knows of (default, active/remembered homes, and
// running processes seen even while blocked), with blocked homes marked and never scanned.
func (n *Node) listCodexDirs() []proto.CodexDir {
	r := n.codices
	if r == nil {
		return []proto.CodexDir{}
	}
	r.mu.Lock()
	def, legacy := n.defaultCodexHomesLocked(nil)
	patterns := slices.Clone(r.blockedDirs)
	homes := slices.Clone(r.config.Homes)
	found := slices.Clone(r.foundHomes)
	running := make(map[string]int, len(r.liveHomeProcs))
	for h, cnt := range r.liveHomeProcs {
		running[h] = cnt
	}
	threadCounts := map[string]int{}
	for _, src := range r.threads {
		if src.home != "" {
			threadCounts[src.home]++
		}
	}
	r.mu.Unlock()

	defaultHome := firstNonEmpty(legacy, def)
	var out []proto.CodexDir
	var seen []string
	add := func(dir, source string, isDef bool) {
		canon := canonicalCodexHome(dir, n.home)
		if canon == "" || slices.Contains(seen, canon) {
			return
		}
		seen = append(seen, canon)
		blocked := !isDef && n.codexDirBlockedBy(dir, canon, def, legacy, patterns, nil)
		sessions := 0
		if !blocked {
			sessions = threadCounts[canon]
			if sessions == 0 {
				sessions = countCodexRolloutFiles(canon)
			}
		}
		out = append(out, proto.CodexDir{
			Path:     canon,
			Default:  isDef,
			Blocked:  blocked,
			Source:   source,
			Running:  running[canon],
			Sessions: sessions,
		})
	}
	if defaultHome != "" {
		add(defaultHome, "default", true)
	}
	for _, h := range homes {
		add(h, "found", isDefaultCodexHome(canonicalCodexHome(h, n.home), def, legacy))
	}
	for _, h := range found {
		add(h, "found", isDefaultCodexHome(canonicalCodexHome(h, n.home), def, legacy))
	}
	if out == nil {
		return []proto.CodexDir{}
	}
	return out
}

func countCodexRolloutFiles(home string) int { return codexhome.CountRolloutFiles(home) }
