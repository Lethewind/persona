package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

func readonlyReportArgs(binary string) []string { return readonlyreport.Args(binary) }

func (n *Node) readonlyReportsReasonOn(goos, launcher string, argv []string, mode string, enforced bool) string {
	managed, _ := n.managed.Launcher(launcher)
	return readonlyreport.UnavailableReason(goos, codexModeIsReadOnly(mode) || enforced, n.bin,
		codexOnRemote(argv) || n.codexScriptRemote(launcher, argv), codexOnRemote(managed.Args), launchhook.Configured(os.Environ()))
}

func (n *Node) paneGrants() panes.GrantStore {
	return readonlyreport.NewPaneGrants(&n.readonlyReports)
}

// sweeping is what a sweep or a check of the grants knows besides the panes; resolved is resolveCodexRows' answer. A
// connection that has ended sweeps nothing: its view is old, and its successor shares the grants (carry.go).
func (n *Node) sweeping(resolved readonlyreport.CodexSessions) readonlyreport.Sweeping {
	return readonlyreport.NewSweeping(n.serveCtx, resolved, n.state != nil && n.state.IsLoading(), n.stateReady, n.hosts)
}

// sweepingGrants is paneGrants for an operation that sweeps.
func (n *Node) sweepingGrants(resolved readonlyreport.CodexSessions) panes.GrantSweep {
	return readonlyreport.NewSweepingGrants(&n.readonlyReports, n.sweeping(resolved))
}

func (n *Node) codexPublicForPane(pane, raw string) string {
	return readonlyreport.CodexPanePublicID(pane, raw, n.codices == nil, n.legacyCodexHome(), n.home, n.codexPaneHome, func(id string) (string, string, bool) { src, ok := n.codexSource(id); return src.home, src.thread, ok }, n.codexPublicID, n.codexRolloutHomes, func(home, raw string) bool { return rolloutPath(home, raw) != "" })
}

// codexSessionOf is the public ID of the session a Codex row runs. It locks the Codex registry and may look for files.
func (n *Node) codexSessionOf(id string, a host.Agent) string {
	return readonlyreport.ResolveCodexSession(id, a, func(pub, raw string) bool { src, ok := n.codexSource(pub); return ok && src.thread == raw }, n.codexPublicForPane)
}

// resolveCodexRows resolves the rows a sweep or a check is about to judge grants by, before the panes' lock is taken. rows
// nil is the live ones.
func (n *Node) resolveCodexRows(rows map[string]host.Agent) readonlyreport.CodexSessions {
	if rows == nil {
		rows = n.panes.View().AgentsSnapshot()
	}
	return n.readonlyReports.Get().ResolveCodex(rows, n.codexSessionOf)
}

// issueReadonlyReports sweeps, then issues a grant with no lock held: that identifies and opens the node's binary.
func (n *Node) issueReadonlyReports() (string, error) {
	n.panes.SweepGrants(n.sweepingGrants(n.resolveCodexRows(nil)))
	n.mu.Lock()
	bin := n.bin
	n.mu.Unlock()
	return n.readonlyReports.Make().Issue(bin)
}

func (n *Node) reissueReadonlyReportsFor(ctx context.Context, c net.Conn, req sockRequest) map[string]any {
	if n.guestOrUnloadedAssistantSockCaller(ctx, c) {
		return map[string]any{"error": asideScriptRefusal}
	}
	if refused := n.launchKeyRefusal(req); refused != nil {
		return refused
	}
	var st record.View
	var ok bool
	if n.state != nil {
		st, ok = n.state.Get(req.SessionID)
	}
	argv, _ := n.codexArgv(st.Launcher())
	target := readonlyreport.NewReissueTarget(st.Pane(), st.Visitor(),
		n.readonlyReportsReasonOn(runtime.GOOS, st.Launcher(), argv, st.AppMode(), st.DispatchReadonly()), n.bin)
	return readonlyreport.HandleHerdrReissue(req.SessionID, n.ownPane(req.Pane), ok, target, n.issueReadonlyReports,
		func(token, pane, session string, grace time.Duration) bool {
			return n.reissueReadonlyGrant(token, pane, session, grace, time.Now)
		},
		func(token string) { n.readonlyReports.Make().Revoke(token) })
}

// checkReadonlyGrant looks token up for an RPC of kind. A Codex row that changed after it was resolved says nothing of the
// grant, so the rows are resolved again, until the check meets the rows it was given.
func (n *Node) checkReadonlyGrant(token, kind string) (view readonlyreport.GrantView, status, refusal string) {
	reg := n.readonlyReports.Get()
	if reg == nil {
		return readonlyreport.GrantView{}, readonlyreport.StatusMissing, "invalid read-only report grant"
	}
	for {
		check := readonlyreport.NewPaneCheck(reg, token, kind, n.sweeping(n.resolveCodexRows(nil)))
		n.panes.CheckGrant(check)
		if view, status, refusal = check.Answer(); status != readonlyreport.StatusUnresolved {
			return view, status, refusal
		}
	}
}

func (n *Node) readonlyReportSocketRPC(ctx context.Context, req sockRequest, peerPID int) any {
	n.mu.Lock()
	bin := n.bin
	n.mu.Unlock()
	reg := n.readonlyReports.Get()
	if reg == nil || !reg.PeerTrusted(req.ReadonlyReportToken, peerPID, bin, readonlyreport.NodePeer(processExecPath, updateProcessArgv)) {
		return readonlyreport.FailureResult(req.Kind, readonlyreport.PeerRefusalMessage)
	}
	return n.readonlyReportRPC(ctx, req)
}

func (n *Node) readonlyReportRPC(ctx context.Context, req sockRequest) any {
	return readonlyreport.HandleRPC(ctx,
		readonlyreport.NewRPCRequest(req.Kind, req.Name, req.ReadonlyReportToken, req.Args, req.Input, req.Guest, req.OpID),
		readonlyreport.NewHost(
			n.checkReadonlyGrant,
			func(token string) { n.readonlyReports.Make().MarkVerified(token) },
			func(ctx context.Context, input json.RawMessage, session string, guest bool) (assistantwire.MCPToolsReply, error) {
				params := localext.Query(input, session, false, guest)
				params.ToolSet = assistantwire.ReadonlyReportsToolSet
				return n.discoverMCP(ctx, params)
			},
			func(session string) bool { return n.guests(nil).Tools(session) != nil },
			func(ctx context.Context, session, pane, opID string, args json.RawMessage, guest bool) any {
				if guest {
					return reportRefused()
				}
				return n.acceptWorkerReport(ctx, session, pane, "", opID, args)
			},
			func(ctx context.Context, name, session string, guest bool, args json.RawMessage) proto.ToolResult {
				var res proto.ToolResult
				tvOwner := n.captureToolViewOwner(session)
				if err := n.peer.Call(ctx, "mcp.call", map[string]any{"name": name, "args": args, "session_id": session, "assistant": false, "guest": guest}, &res); err != nil {
					return proto.TextResult("Persona hub error: "+err.Error(), true)
				}
				n.stripToolViewsForOwner(tvOwner, name, &res)
				return res
			},
		))
}
