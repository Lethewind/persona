package node

import (
	"context"
	"encoding/json"
	"runtime"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type readonlyReportGrant struct {
	pane, session string
	ready         chan struct{}
}

func (n *Node) localReadonlyReports(launcher string, argv []string, mode string) bool {
	managed, _ := n.managedLauncher(launcher)
	return mode == "plan" && runtime.GOOS == "linux" && n.bin != "" &&
		!codexOnRemote(argv) && !codexOnRemote(managed.Args)
}

func readonlyReportArgs(binary string) []string {
	command, _ := json.Marshal(binary)
	enabledTools, _ := json.Marshal(assistantwire.ReadonlyReportToolNames)
	return []string{
		"-c", "mcp_servers.persona_reports.command=" + string(command),
		"-c", `mcp_servers.persona_reports.args=["mcp"]`,
		"-c", `mcp_servers.persona_reports.env={PERSONA_TOOL_SET="readonly_reports",PERSONA_ASSISTANT="0",PERSONA_SESSION_ID="",PERSONA_A2A_TOKEN="",PERSONA_MCP_EXCLUDE_A2A="0"}`,
		"-c", `mcp_servers.persona_reports.env_vars=["PERSONA_HOME","` + nodeclient.ReadonlyReportTokenEnv + `"]`,
		"-c", `mcp_servers.persona_reports.enabled_tools=` + string(enabledTools),
		"-c", `shell_environment_policy.set.` + nodeclient.ReadonlyReportTokenEnv + `=""`,
	}
}

func (n *Node) issueReadonlyReports() (string, error) {
	token, err := randomHex(32)
	if err != nil {
		return "", err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.readonlyReports == nil {
		n.readonlyReports = make(map[string]readonlyReportGrant)
	}
	for key, grant := range n.readonlyReports {
		if grant.pane != "" && n.panes[grant.pane] != grant.session {
			n.revokeReadonlyReportsLocked(key)
		}
	}
	n.readonlyReports[token] = readonlyReportGrant{ready: make(chan struct{})}
	return token, nil
}

func (n *Node) bindReadonlyReports(token, pane, session string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.bindReadonlyReportsLocked(token, pane, session)
}

func (n *Node) bindReadonlyReportsLocked(token, pane, session string) {
	if token == "" || pane == "" || session == "" {
		return
	}
	grant, exists := n.readonlyReports[token]
	if !exists || n.panes[pane] != session {
		return
	}
	for other, grant := range n.readonlyReports {
		if other != token && (grant.pane == pane || grant.session == session) {
			n.revokeReadonlyReportsLocked(other)
		}
	}
	grant.pane, grant.session = pane, session
	if grant.ready != nil && n.codexWaiting[pane] == nil {
		close(grant.ready)
		grant.ready = nil
	}
	n.readonlyReports[token] = grant
}

func (n *Node) revokeReadonlyReports(token string) {
	n.mu.Lock()
	n.revokeReadonlyReportsLocked(token)
	n.mu.Unlock()
}

func (n *Node) revokeReadonlyReportsLocked(token string) {
	if grant := n.readonlyReports[token]; grant.ready != nil {
		close(grant.ready)
	}
	delete(n.readonlyReports, token)
}

func (n *Node) revokePaneReportsLocked(pane string) {
	for token, grant := range n.readonlyReports {
		if grant.pane == pane {
			n.revokeReadonlyReportsLocked(token)
		}
	}
}

func (n *Node) readonlyReportRPC(ctx context.Context, req sockRequest) any {
	n.mu.Lock()
	grant, exists := n.readonlyReports[req.ReadonlyReportToken]
	bound := grant.session != "" && n.panes[grant.pane] == grant.session
	n.mu.Unlock()
	if req.Kind == "mcp.tools" {
		if !exists || grant.session != "" && !bound {
			return assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Error: "invalid read-only report grant"}}
		}
		params := mcpToolsParams(req.Input, grant.session, false, req.Guest || n.guestOf(grant.session) != nil)
		res, err := n.discoverMCP(ctx, params)
		if err != nil {
			res.Error = assistantwire.MCPDiscoveryFailure(err.Error())
		}
		res.Tools = slices.DeleteFunc(res.Tools, func(tool proto.Tool) bool {
			return !assistantwire.IsReadonlyReportTool(compat.MCPToolIdentity(tool.Name))
		})
		res.ToolVisibility = nil
		return assistantwire.MCPLocalToolsReply{MCPToolsReply: res, Session: wireids.SessionID(grant.session), HideWorkSearch: true}
	}
	name := compat.MCPToolIdentity(req.Name)
	if !exists || req.Kind != "mcp.call" || !assistantwire.IsReadonlyReportTool(name) {
		return proto.TextResult("Read-only report grant does not permit this request", true)
	}
	if grant.ready != nil {
		select {
		case <-ctx.Done():
			return proto.TextResult("Read-only report session is not ready", true)
		case <-grant.ready:
		}
		n.mu.Lock()
		grant = n.readonlyReports[req.ReadonlyReportToken]
		bound = grant.session != "" && n.panes[grant.pane] == grant.session
		n.mu.Unlock()
	}
	if !bound {
		return proto.TextResult("Read-only report grant does not permit this request", true)
	}
	if name == "report_to_supervisor" {
		if req.Guest {
			return reportRefused()
		}
		return n.acceptWorkerReport(ctx, grant.session, grant.pane, "", req.OpID, req.Args)
	}
	var res proto.ToolResult
	params := map[string]any{"name": name, "args": req.Args, "session_id": grant.session,
		"assistant": false, "guest": req.Guest || n.guestOf(grant.session) != nil}
	tvOwner := n.captureToolViewOwner(grant.session)
	if err := n.peer.Call(ctx, "mcp.call", params, &res); err != nil {
		return proto.TextResult("Persona hub error: "+err.Error(), true)
	}
	n.stripToolViewsForOwner(tvOwner, name, &res)
	return res
}
