package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func init() {
	nodeRPC(repository.MethodReclaimSharedStore, localRPC((*localws.Service).ReclaimSharedStorage))
	nodeRPC(repository.MethodReclaimOwnedWorktree, localRPC((*localws.Service).ReclaimOwnedWorktree))
	nodeRPC(taskworkspace.LocalSourceMethod, localRPC((*localws.Service).WorkspaceLocalSource))
	nodeRPC(proto.MethodMachineGitStorage, localRPC((*localws.Service).MachineGitStorage))
	nodeRPC("worktree.reclaim", (*Node).WorktreeReclaimRPC)
	nodeRPC("workspace.naming.resolve", localRPC((*localws.Service).ResolveWorkspaceNaming))
	nodeRPC(proto.MethodWorktreeReadTracked, localRPC((*localws.Service).WorktreeReadTracked))
	nodeRPC(repository.MethodRepoMirrorEnsure, localRPC((*localws.Service).RepoMirrorEnsureRPC))
	nodeRPC(repository.MethodRepoMirrorStatus, localRPC((*localws.Service).RepoMirrorStatusRPC))
	nodeRPC(repository.MethodRepoMirrorRemove, localRPC((*localws.Service).RepoMirrorRemoveRPC))
	nodeRPC(repository.MethodRepoMirrorRemoveConfirmed, localRPC((*localws.Service).RepoMirrorRemoveConfirmedRPC))
}

func localRPC[P, R any](call func(*localws.Service, context.Context, P) (R, error)) func(*Node, context.Context, P) (R, error) {
	return func(n *Node, ctx context.Context, p P) (R, error) { return call(n.localWorkspace(), ctx, p) }
}

var processCwdsIn = localws.ProcessCwdInside

// worktreeReclaimParams is worktree.reclaim's request: the worktree's folder and the branch it must be on.
type worktreeReclaimParams struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

func (n *Node) WorktreeReclaimRPC(ctx context.Context, p worktreeReclaimParams) (proto.WorktreeReclaimed, error) {
	return n.localWorkspace().WorktreeReclaim(ctx, p.Path, p.Branch)
}

func (n *Node) localWorkspace() *localws.Service {
	wd, err := n.workRoots.Dir(n.home, n.dir)
	legTW, legRepos := n.workRoots.LegacyControls(n.home, n.dir)
	return localws.New(&n.workspaceState, n.home, n.dir, n.logger, n.sessionScope != nil, localWorkspaceHost{n}).WithWorkDirResolved(wd, err, legTW, legRepos)
}

type localWorkspaceHost struct{ n *Node }

func (h localWorkspaceHost) RealPath(path string) (string, error) { return h.n.realPath(path) }
func (h localWorkspaceHost) VisiblePath(path string) string       { return h.n.visiblePath(path) }
func (h localWorkspaceHost) OffLimits(path string) error          { return h.n.offLimits(path) }
func (h localWorkspaceHost) OffLimitsResolved(path string) error  { return h.n.offLimitsResolved(path) }
func (h localWorkspaceHost) SessionScopeAllows(path string) bool  { return h.n.sessionScopeAllows(path) }
func (h localWorkspaceHost) GuardAgentDirectory(ctx context.Context, path string) error {
	return h.n.guardAgentDirectory(ctx, path)
}
func (h localWorkspaceHost) HomeSpelling(path string) string { return homeSpelling(path, h.n.home) }
func (h localWorkspaceHost) ResolvePath(path string) string  { return h.n.resolvePath(path, "") }
func (h localWorkspaceHost) FolderKey(path string) string {
	return codexdesktop.FolderKey(nodeassistant.ScopePath(path))
}
func (h localWorkspaceHost) GuardRepoPath(root, path string) error {
	return gitopsDeps{n: h.n}.GuardRepoPath(root, path)
}
func (h localWorkspaceHost) GitIdentity(ctx context.Context, path string) (proto.RepositoryIdentity, error) {
	return gitopsService(h.n).GitIdentity(ctx, path)
}
func (h localWorkspaceHost) ProcessBusy(ctx context.Context, path string) (bool, error) {
	return processCwdsIn(ctx, path)
}
func (h localWorkspaceHost) AgentRunningIn(path string) (string, string, bool) {
	return h.n.agentRunningIn(path)
}
func (h localWorkspaceHost) WorkspaceTerminalIn(path string) bool {
	return h.n.workspaceTerminalIn(path)
}
func (h localWorkspaceHost) CheckoutOwner(path string) string { return h.n.checkoutOwner(path) }
func (h localWorkspaceHost) Refresh(ctx context.Context) error {
	return h.n.refreshHostInventory(ctx, true)
}
func (h localWorkspaceHost) RuntimeSessions() []proto.Session {
	return h.n.runtimes.appendSessions(nil)
}
func (h localWorkspaceHost) Sessions(ctx context.Context) []proto.Session {
	return h.n.sessionList(ctx, true)
}

func (h localWorkspaceHost) AgentCwd(ctx context.Context, id, pane string) (string, bool) {
	a, live := h.n.agent(id)
	if !live || a.PaneID != pane {
		return "", false
	}
	return h.n.backendAgentCwd(ctx, a, true), true
}

func (localWorkspaceHost) DesktopLauncher(launcher string) bool {
	return isDesktopLauncher(launcher) || isCodexAppLauncher(launcher)
}

func (localWorkspaceHost) StartFailed(err error) bool { return sessionexec.StartFailedForSure(err) }
func (h localWorkspaceHost) LaunchStopped(ctx context.Context, root, id string, confirmed, releasingTask bool) bool {
	return h.n.workspaceLaunchStopped(ctx, root, id, confirmed, releasingTask)
}

func (h localWorkspaceHost) GitCall(ctx context.Context, verb string, params json.RawMessage) (any, error) {
	method := "git." + verb
	// The git.backend.<verb> call has already passed handleMethod's shared admission, and BackendGit holds the
	// workspace lock. Look the registered git.<verb> handler up directly instead of re-entering dispatch.
	fn, ok := h.n.methods().request(method)
	if !ok {
		return nil, fmt.Errorf("unknown method %s", method)
	}
	return fn(ctx, params)
}

// Keep the complete session.start reply for the caller. Receipt checks need only the session.
func (h localWorkspaceHost) StartSession(ctx context.Context, params json.RawMessage) (*proto.Session, any, error) {
	var p sessionStartParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, fmt.Errorf("bad params: %w", err)
	}
	ctx, release, err := h.n.prepareSessionStart(ctx, "session.start", &p, params)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	out, err := h.n.startSession(ctx, "session.start", p)
	reply, _ := out.(map[string]any)
	session, _ := reply["session"].(*proto.Session)
	return session, out, err
}

func (h localWorkspaceHost) LocalStatus(ctx context.Context, path string) (proto.WorktreeStatus, error) {
	return h.n.worktreeStatusOn(ctx, "", path, nil, false)
}

func (h localWorkspaceHost) RemoveWorktree(ctx context.Context, path string) (proto.WorktreeRemoved, error) {
	return h.n.worktreeRemove(ctx, "", path, false, false)
}

func (h localWorkspaceHost) WorktreeOpened(ctx context.Context, engine host.Host, c *host.Created) {
	h.n.markWorktreeShell(ctx, engine, c)
	_ = h.n.refreshHosts(ctx, engine)
}

func (localWorkspaceHost) Unsupported(h host.Host) error { return unsupported(h) }
func (localWorkspaceHost) PaneID(pane string) string     { return panePrefix + pane }

// Restore directory reporting from the node's existing index, independently
// of the hub version. The index is only needed here, away from inventory polling.
func (n *Node) backendOrcaStart(id, pane string) bool {
	if host.ParsePane(pane).Kind != host.Orca {
		return false
	}
	index, err := n.localWorkspace().BackendSessionIndex(id)
	if err != nil {
		return false
	}
	info, err := os.Lstat(index)
	return err == nil && info.Mode().IsRegular()
}

type launchInventory struct {
	n    *Node
	root string
}

func (n *Node) workspaceLaunchStopped(ctx context.Context, root, id string, confirmedStarted, releasingTask bool) bool {
	e := launchInventory{n, root}
	h, _, known := n.runtimes.belongs(id)
	if !known && !runtimeSessionID(id) {
		return e.terminalLaunchStopped(ctx, id, confirmedStarted, releasingTask)
	}
	if err := n.refreshHostInventory(ctx, true); err != nil && !errors.Is(err, errNoHost) {
		return false
	}
	if _, live := n.agent(id); live || n.runtimeSessionLocallyHeld(id) {
		return false
	}
	if known {
		return e.runtimeLaunchStopped(ctx, h, id, confirmedStarted)
	}
	return e.unregisteredRuntimeLaunchStopped(ctx, id, confirmedStarted)
}

func (e launchInventory) runtimeConfirmsStopped(ctx context.Context, h *runtimeConn, id string, stale *proto.Session) bool {
	if h == nil || h.peer == nil {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
	defer cancel()
	var page struct {
		Closed bool `json:"closed"`
	}
	err := h.peer.Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, &page)
	row, listed := h.row(id)
	if stale != nil {
		// A cached list can outlive session.close across a reconnect. Only an
		// explicit close from the same owner can override an unchanged idle row.
		owner, _, _ := e.n.runtimes.belongs(id)
		return localws.RuntimeConfirmMatchesStale(err, page.Closed, owner == h, listed, row, *stale, e.n.runtimeSessionLocallyHeld(id))
	}
	return !listed && (rpcCode(err) == codeNotFound || err == nil && page.Closed)
}

func (e launchInventory) runtimeLaunchStopped(ctx context.Context, h *runtimeConn, id string, confirmedStarted bool) bool {
	return h != nil && localws.EvaluateRuntimeLaunchStopped(ctx, e.root, confirmedStarted, stoppedReason,
		func() (proto.Session, bool) { return h.row(id) }, h.listedSessions,
		func() bool { return h.isClosed(id) }, func() (proto.StopCause, bool) { return h.stopCause(id) },
		func() proto.StopCause { return e.n.stopCause(id) },
		func(ctx context.Context, stale *proto.Session) bool {
			return e.runtimeConfirmsStopped(ctx, h, id, stale)
		},
		func() bool { return e.n.runtimeSessionLocallyHeld(id) })
}

func (e launchInventory) unregisteredRuntimeLaunchStopped(ctx context.Context, id string, confirmedStarted bool) bool {
	n := e.n
	_, starting := n.companionStarting(id)
	_, pending := n.runtimes.unlistedRuntimeByPrefix(id)
	conns := n.runtimes.listedByPrefix(id)
	return localws.EvaluateUnregisteredRuntimeLaunchStopped(ctx, confirmedStarted, starting, pending, n.stopCause(id), len(conns),
		func(i int) bool { _, ok := conns[i].row(id); return ok },
		func(ctx context.Context, i int) bool {
			return e.runtimeLaunchStopped(ctx, conns[i], id, confirmedStarted)
		},
		func(ctx context.Context, i int) bool { return e.runtimeConfirmsStopped(ctx, conns[i], id, nil) },
		func() bool { return n.runtimeSessionLocallyHeld(id) })
}

func (n *Node) refreshStrictOrNoHost(ctx context.Context) error {
	if err := n.refreshHostInventory(ctx, true); err != nil && !errors.Is(err, errNoHost) {
		return err
	}
	return nil
}

func (n *Node) launchStateStamp(id string) localws.LaunchStateStamp {
	if n.state == nil {
		return localws.LaunchStateStamp{}
	}
	st, ok := n.state.Get(id)
	return localws.NewLaunchStateStamp(ok, st.Cwd(), st.StartedAt(), st.StopCause(), st.StopCauseAt())
}

func (n *Node) codexRolloutFresh(path string) bool {
	if info, err := os.Stat(path); path != "" && err == nil {
		m := n.meta(path, info)
		return localws.FreshOpenTurn(m.turnOpen, m.turnClosed, m.turnActivityAt, time.Now(), codexFreshWorking)
	}
	return false
}

func (e launchInventory) terminalLaunchStopped(ctx context.Context, id string, confirmedStarted, releasingTask bool) bool {
	n := e.n
	return localws.EvaluateTerminalLaunchStopped(ctx, localws.NewTerminalStopProbe(
		e.root, id, confirmedStarted, releasingTask, stoppedReason, n.refreshStrictOrNoHost,
		func() bool { return n.switching().UnderWay(id) }, func() localws.LaunchStateStamp { return n.launchStateStamp(id) },
		func(at int64) bool { return n.startingSessionHoldAfter(id, at) }, func(at int64) bool { return n.withinStartWindowAfter(id, at) },
		func() bool { return n.codexLoaded(id) }, func() bool { return n.codexAppServerActive(id) },
		func(ctx context.Context, at int64) bool { return n.codexStopProof(ctx, id, true, at, false) },
		func(ctx context.Context) []proto.Session { return n.sessionList(ctx, false) },
		func(ctx context.Context, inWin bool) bool { return n.codexStopProof(ctx, id, false, 0, inWin) },
		func() bool {
			return confirmedStarted && n.recordsLoaded() && !n.startingSession(id) && n.runtimes.TranscriptOf(id) == "" && !n.desktopSession(id)
		},
		func() (string, error) {
			f, err := n.file(id)
			if err != nil {
				return "", err
			}
			n.refresh(id, f)
			return f.Meta().Cwd, nil
		},
		func() (bool, string, bool) {
			src, ok := n.codexSource(id)
			if !ok || src.path == "" {
				return ok, "", false
			}
			return true, metaOf(src.home, src.path).cwd, n.codexRolloutFresh(src.path)
		},
		func(err error) string {
			if missing := (noTranscript{}); errors.As(err, &missing) {
				return n.readReason(id, missing.id)
			}
			return ""
		},
	))
}

func (n *Node) codexAppServerActive(id string) bool {
	if n.codices == nil {
		return false
	}
	src, known := n.codexSource(id)
	if n.codexBlocked(id) || !known {
		return n.codexBlocked(id)
	}
	var remotes []*codexRemote
	n.codices.mu.Lock()
	for _, spec := range n.codices.config.Servers {
		if spec.Home == src.home && (n.codices.remotes[spec.ID] == nil || n.codices.remotes[spec.ID].spec != spec) {
			n.codices.mu.Unlock()
			return true
		}
	}
	for _, c := range n.codices.remotes {
		if c.spec.Home == src.home {
			remotes = append(remotes, c)
		}
	}
	n.codices.mu.Unlock()
	seen := false
	for _, c := range remotes {
		c.mu.Lock()
		t, tracked := c.threads[src.thread]
		ready := c.ready
		c.mu.Unlock()
		if !ready || tracked && (seen || localws.CodexThreadBusy(t.provisional, t.turn, t.startingPersonaTurn, t.plan != nil, t.status, c.hasThreadAsk(src.thread))) {
			return true
		}
		seen = seen || tracked
	}
	return false
}

func (n *Node) codexStopProof(ctx context.Context, id string, idleDaemon bool, stopAt int64, inWindow bool) bool {
	if n.state == nil || n.codices == nil || !n.recordsLoaded() {
		return false
	}
	clear := func(ctx context.Context) bool {
		if !idleDaemon {
			return n.stopBaseClear(ctx, id, inWindow)
		}
		return !n.switching().UnderWay(id) && !n.startingSessionHoldAfter(id, stopAt) && !n.withinStartWindowAfter(id, stopAt) &&
			!n.resumePending(id) && !n.uncertainResumes.Settling(id, time.Now()) && !n.codexAppServerActive(id)
	}
	observe := func(ctx context.Context, fn func(context.Context) bool) bool {
		return n.execution().ObserveIdle(ctx, id, fn)
	}
	return localws.RunStableStopProof(ctx, observe, func() localws.LaunchStateStamp { return n.launchStateStamp(id) }, clear, n.refreshStrictOrNoHost, func(ctx context.Context) bool {
		src, ok := n.codexSource(id)
		if !ok || !rolloutUUID(src.thread) || src.home == "" || !n.codices.matchesSourceID(id, src) ||
			n.codexRolloutFresh(src.path) || codexAppOriginIn(src, nil) && n.codexDesktopConflict(src, true, nil) {
			return false
		}
		if !idleDaemon {
			return n.codexThreadUnheld(ctx, id, src)
		}
		if src.path == "" || n.runtimes.holdsNativeThread(id, src.thread) || n.codexWriterLockHeldIn(src, nil) {
			return false
		}
		n.codices.mu.Lock()
		ready := n.codices.handed && !n.codexDirBlockedLocked(src.home) && slices.Contains(n.codices.config.Homes, src.home)
		n.codices.mu.Unlock()
		if !ready {
			return false
		}
		if n.takeovers.writers != nil {
			writers, err := n.takeovers.writers(src)
			return err == nil && len(writers) == 0
		}
		hostproc.InvalidateProcSnapshot()
		open, complete := n.codexOpenNow(src.path, true)
		return !open && complete
	})
}

func (n *Node) workspaceTerminalIn(root string) bool {
	var paths []string
	for _, layout := range n.panes.View().Layouts() {
		for pane := range layout.Panes() {
			if pane.PaneID != "" {
				paths = append(paths, pane.Cwd, pane.ForegroundCwd)
			}
		}
	}
	return localws.AnyPathInside(paths, root)
}

func (n *Node) checkoutOwner(at string) string {
	id, _, name := n.workspaceAgent(at)
	if name != "" {
		return name + " (" + id + ")"
	}
	return id
}
