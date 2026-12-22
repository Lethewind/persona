package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

type launchInventory struct {
	n    *Node
	root string
}

func (n *Node) workspaceLaunchStopped(ctx context.Context, root, id string, confirmedStarted bool) bool {
	e := launchInventory{n, root}
	h, _, known := n.runtimes.belongs(id)
	if !known && !runtimeSessionID(id) {
		return e.terminalLaunchStopped(ctx, id, confirmedStarted)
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

func (e launchInventory) launchMatchesWorkspace(cwd string) bool {
	if cwd == "" {
		return false
	}
	root := e.root
	if managedworkspace.SamePath(cwd, root) {
		return true
	}
	return within(realPath(filepath.Clean(cwd)), realPath(root))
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
		return err == nil && page.Closed && owner == h && listed && !row.Starting &&
			row.Status == stale.Status && row.Cwd == stale.Cwd && row.Rev == stale.Rev &&
			row.UpdatedAt.Equal(stale.UpdatedAt) && !e.n.runtimeSessionLocallyHeld(id)
	}
	return !listed && (rpcCode(err) == codeNotFound || err == nil && page.Closed)
}

func (e launchInventory) runtimeLaunchStopped(ctx context.Context, h *runtimeConn, id string, confirmedStarted bool) bool {
	if h == nil {
		return false
	}
	n := e.n
	if row, ok := h.row(id); ok {
		if row.Starting || !e.launchMatchesWorkspace(row.Cwd) {
			return false
		}
		if row.Status == proto.StatusInterrupted {
			return true
		}
		if row.Archived && row.Status != proto.StatusWorking && row.Status != proto.StatusBlocked {
			return true
		}
		if row.Status == proto.StatusIdle || row.Status == proto.StatusDone {
			return h.isClosed(id) || e.runtimeConfirmsStopped(ctx, h, id, &row)
		}
		if row.Status != proto.StatusOffline {
			return false
		}
		if row.Archived || row.StartError != "" || row.ReadOnlyReason == stoppedReason || n.stopCause(id) != proto.StopUnknown {
			return true
		}
		cause, hasCause := h.stopCause(id)
		return hasCause && cause != proto.StopUnknown || e.runtimeConfirmsStopped(ctx, h, id, &row)
	}
	if !h.listedSessions() && !h.isClosed(id) {
		return false
	}
	if cause, hasCause := h.stopCause(id); hasCause && cause != proto.StopUnknown {
		return true
	}
	if n.stopCause(id) != proto.StopUnknown {
		return true
	}
	if !confirmedStarted || !e.runtimeConfirmsStopped(ctx, h, id, nil) {
		return false
	}
	return !n.runtimeSessionLocallyHeld(id)
}

func (e launchInventory) unregisteredRuntimeLaunchStopped(ctx context.Context, id string, confirmedStarted bool) bool {
	n := e.n
	if _, starting := n.companionStarting(id); starting {
		return false
	}
	if _, pending := n.runtimes.unlistedRuntimeByPrefix(id); pending {
		return false
	}
	if n.stopCause(id) != proto.StopUnknown {
		return true
	}
	if !confirmedStarted {
		return false
	}
	conns := n.runtimes.listedByPrefix(id)
	if len(conns) == 0 {
		return false
	}
	for _, h := range conns {
		if _, ok := h.row(id); ok {
			return e.runtimeLaunchStopped(ctx, h, id, confirmedStarted)
		}
		if !e.runtimeConfirmsStopped(ctx, h, id, nil) {
			return false
		}
	}
	return !n.runtimeSessionLocallyHeld(id)
}

func (e launchInventory) terminalLaunchStopped(ctx context.Context, id string, confirmedStarted bool) bool {
	n := e.n
	if err := n.refreshHostInventory(ctx, true); err != nil {
		return false
	}
	var stoppedAt int64
	if st, ok := n.state.get(id); ok && st.StopCause != proto.StopUnknown {
		stoppedAt = st.StopCauseAt
	}
	if n.restarting(id) || n.startingSessionAfter(id, stoppedAt) {
		return false
	}
	if n.stopCause(id) != proto.StopUnknown {
		return true
	}
	for _, s := range n.sessionList(ctx, false) {
		if s.SessionID != id {
			continue
		}
		if s.Starting || !e.launchMatchesWorkspace(s.Cwd) {
			return false
		}
		if s.Status == proto.StatusInterrupted {
			return true
		}
		if s.Status == proto.StatusOffline {
			if s.ReadOnlyReason == stoppedReason || s.Archived || s.StartError != "" {
				return true
			}
			if s.SourceKind == "codex_app_server" && !n.codexLoaded(id) && !n.startingSession(id) && !n.restarting(id) {
				return true
			}
		}
		return false
	}
	if !confirmedStarted || !n.recordsLoaded() || n.startingSession(id) ||
		n.runtimes.transcriptOf(id) != "" || n.desktopSession(id) {
		return false
	}
	f, err := n.file(id)
	if err == nil {
		n.refresh(id, f)
		cwd := f.Meta().Cwd
		if cwd == "" && n.state != nil {
			if st, ok := n.state.get(id); ok {
				cwd = st.Cwd
			}
		}
		return e.launchMatchesWorkspace(cwd)
	}
	if _, ok := n.codexSource(id); ok {
		return false
	}
	switch rpcNotFoundReason(n.readErr(id, err)) {
	case proto.NotFoundUnknownSession:
		return true
	case proto.NotFoundNoTranscript:
		if n.state != nil {
			if st, ok := n.state.get(id); ok && !st.StartedAt.IsZero() && (st.Cwd == "" || e.launchMatchesWorkspace(st.Cwd)) {
				return true
			}
		}
	}
	return false
}

func rpcNotFoundReason(err error) string {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeNotFound || len(re.Data) == 0 {
		return ""
	}
	var data struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(re.Data, &data) != nil {
		return ""
	}
	return data.Reason
}

func (n *Node) workspaceTerminalIn(root string) bool {
	root = realPath(root)
	var paths []string
	n.mu.Lock()
	for _, layout := range n.layouts {
		for _, pane := range layout.panes {
			if pane.PaneID != "" {
				paths = append(paths, pane.Cwd, pane.ForegroundCwd)
			}
		}
	}
	n.mu.Unlock()
	for _, path := range paths {
		if path != "" && within(realPath(path), root) {
			return true
		}
	}
	return false
}

func (n *Node) checkoutOwner(at string) string {
	id, _, name := n.workspaceAgent(at)
	if name != "" {
		return name + " (" + id + ")"
	}
	return id
}
