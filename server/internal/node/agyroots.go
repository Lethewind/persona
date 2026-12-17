package node

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agyswarm"
)

// Antigravity data directories besides the default (#17097).
const (
	agyRootsRescan      = 30 * time.Second
	agyRootsMaxProcs    = 64
	agyRootsScanTimeout = 5 * time.Second
)

type agyRootsState struct {
	mu    sync.Mutex
	extra []string
	scan  agyswarm.ScanGate
}

var (
	agyRootOfPID = readAgyRootOfPID
	agyRootsNow  = time.Now
	agyPaneRoots = (*Node).readAgyPaneRoots
)

func readAgyRootOfPID(pid int) string { return agyRootOfEnv(procEnvBytes(pid)) }

func agyRootOfEnv(env []byte) string { return agyswarm.RootFromEnvBytes(env) }

func agyHasConversation(root, conversation string) bool {
	return agyswarm.HasConversation(root, conversation)
}

func (n *Node) agyRootFor(conversation string) string {
	def := n.agyDataRoot()
	if !validID(conversation) || agyHasConversation(def, conversation) {
		return def
	}
	root, knownLen := agyswarm.KnownConversationRoot(&n.agyRoots.mu, &n.agyRoots.extra, conversation, 0)
	if root != "" {
		return root
	}
	for _, dir := range n.agyCandidateDataRoots() {
		if agyHasConversation(dir, conversation) {
			n.rememberAgyRoot(dir)
			return dir
		}
	}
	n.agyScanRuntimeRoots()
	n.agyScanRoots()
	if root, _ := agyswarm.KnownConversationRoot(&n.agyRoots.mu, &n.agyRoots.extra, conversation, knownLen); root != "" {
		return root
	}
	return def
}

func (n *Node) agyRootForRuntime(h *runtimeConn, conversation string) string {
	if !validID(conversation) {
		return n.agyDataRoot()
	}
	if dir := h.agyDataDir(); dir != "" && agyHasConversation(dir, conversation) {
		n.rememberAgyRoot(dir)
		return dir
	}
	return n.agyRootFor(conversation)
}

func (n *Node) rememberAgyRoot(dir string) {
	agyswarm.RememberRoot(&n.agyRoots.mu, &n.agyRoots.extra, n.agyDataRoot(), dir)
}

func (n *Node) localAgyRuntimes() []*runtimeConn {
	if n.runtimes == nil {
		return nil
	}
	n.runtimes.mu.Lock()
	conns := slices.Collect(maps.Values(n.runtimes.conns))
	n.runtimes.mu.Unlock()
	var out []*runtimeConn
	for _, h := range conns {
		h.mu.Lock()
		ok := h.ready && h.daemon == "" && !h.hello.Caps.RemoteAgent && (h.hello.Agent == agyAgent || (h.hello.Agent == "" && h.hello.Runtime == agyAgent))
		h.mu.Unlock()
		if ok {
			out = append(out, h)
		}
	}
	return out
}

func (n *Node) agyCandidateDataRoots() []string {
	var raw []string
	for _, h := range n.localAgyRuntimes() {
		raw = append(raw, h.agyDataDir())
	}
	launcherCache.Lock()
	for _, env := range launcherCache.agyEnvs {
		raw = append(raw, agyswarm.DataDirFromEnvMap(env))
	}
	launcherCache.Unlock()
	n.managed.mu.Lock()
	for _, l := range n.managed.byID {
		if l.AgentType() == agyAgent {
			raw = append(raw, agyswarm.DataDirFromEnvSlice(managedEnv(l)))
		}
	}
	n.managed.mu.Unlock()
	if profiles, err := loadAgyProfiles(n.home); err == nil {
		for _, p := range profiles {
			if p.Enabled {
				raw = append(raw, agyProfileData(agyProfileHome(n.home, p.ID)))
			}
		}
	}
	return agyswarm.CandidateDataRoots(n.agyDataRoot(), raw)
}

func (n *Node) agyPrefixForRoot(rootDir string) string {
	return agyswarm.PrefixForRoot(n.agyDataRoot(), rootDir, agyRuntimeID, func(yield func(string, string, string) bool) {
		for _, h := range n.localAgyRuntimes() {
			h.mu.Lock()
			rtID, dir, firstSID := h.hello.Runtime, h.hello.DataDir, ""
			if len(h.sessions) > 0 {
				firstSID = h.sessions[0].SessionID
			}
			h.mu.Unlock()
			if !yield(rtID, dir, firstSID) {
				return
			}
		}
	}, sameDir)
}

func (n *Node) agyScanRuntimeRoots() {
	def := n.agyDataRoot()
	for _, h := range n.localAgyRuntimes() {
		h.mu.Lock()
		ok, pid := h.sameUser && h.pid > 0 && h.hello.DataDir == "", h.pid
		h.mu.Unlock()
		if ok {
			n.agyRoots.scan.ScanPID(&n.agyRoots.mu, &n.agyRoots.extra, def, pid, agyRootsNow, agyRootsRescan, agyRootOfPID)
		}
	}
}

func (n *Node) agyRootKnownFor(conversation string) string {
	def := n.agyDataRoot()
	if !validID(conversation) || agyHasConversation(def, conversation) {
		return def
	}
	root, _ := agyswarm.KnownConversationRoot(&n.agyRoots.mu, &n.agyRoots.extra, conversation, 0)
	return cmp.Or(root, def)
}

func (n *Node) agyScanRoots() bool {
	def := n.agyDataRoot()
	type paneConversation struct{ pane, conversation string }
	var reported []paneConversation
	n.mu.Lock()
	for _, agents := range n.hostAgents {
		for _, a := range agents {
			if a.Agent != agyAgent || a.PaneID == "" {
				continue
			}
			herdr, hook := n.agyHerdrReportedLocked(a), n.agyHookReportedLocked(a.PaneID)
			if validID(herdr) {
				reported = append(reported, paneConversation{a.PaneID, herdr})
			}
			if validID(hook) && hook != herdr {
				reported = append(reported, paneConversation{a.PaneID, hook})
			}
		}
	}
	n.mu.Unlock()
	if len(reported) == 0 {
		return false
	}
	n.agyRoots.mu.Lock()
	known := slices.Clone(n.agyRoots.extra)
	n.agyRoots.mu.Unlock()
	var panes []paneConversation
	seenPane := make(map[string]bool, len(reported))
	for _, r := range reported {
		if seenPane[r.pane] || agyHasConversation(def, r.conversation) ||
			slices.ContainsFunc(known, func(root string) bool { return agyHasConversation(root, r.conversation) }) {
			continue
		}
		seenPane[r.pane] = true
		panes = append(panes, r)
	}
	if len(panes) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), agyRootsScanTimeout)
	defer cancel()
	scanned := false
	for _, p := range panes {
		if ctx.Err() != nil {
			break
		}
		if r, _ := agyswarm.KnownConversationRoot(&n.agyRoots.mu, &n.agyRoots.extra, p.conversation, len(known)); r != "" {
			continue
		}
		if n.agyScanPaneRootsCtx(ctx, p.pane) {
			scanned = true
		}
	}
	return scanned
}

func (n *Node) agyScanPaneRoots(pane string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), agyRootsScanTimeout)
	defer cancel()
	return n.agyScanPaneRootsCtx(ctx, pane)
}

func (n *Node) agyScanPaneRootsCtx(ctx context.Context, pane string) bool {
	return n.agyRoots.scan.ScanPane(ctx, &n.agyRoots.mu, &n.agyRoots.extra, n.agyDataRoot(), pane, agyRootsNow, agyRootsRescan, func(c context.Context, p string) []string {
		return agyPaneRoots(n, c, p)
	})
}

func (n *Node) agyValidTranscriptPath(pane, path string) bool {
	return agyswarm.ValidTranscriptPath(n.agyDataRoot(), path, &n.agyRoots.mu, &n.agyRoots.extra, func() { n.agyScanPaneRoots(pane) }, pathUnder)
}

func (n *Node) readAgyPaneRoots(ctx context.Context, pane string) []string {
	roots, err := n.paneProcesses(ctx, pane)
	if err != nil || len(roots) == 0 {
		return nil
	}
	procs, err := listProcs(ctx)
	if err != nil {
		return nil
	}
	return agyswarm.WalkProcRoots(ctx, roots, procChildren(procs), agyRootsMaxProcs, agyRootOfPID)
}
