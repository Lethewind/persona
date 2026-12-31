package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolschema"
	"github.com/nwverse/persona/server/internal/wireids"
)

// hookPeerPID lets tests model SO_PEERCRED returning zero across sibling PID namespaces.
var hookPeerPID = ccPluginPeerPID

func (n *Node) serveHookConn(ctx context.Context, c net.Conn, binding *socketBinding) {
	if n.restrictReadonlySocket(ctx, c) {
		c.Close()
		return
	}
	defer c.Close()
	r, line, req, ok := localrpc.Read(ctx, c, isHTTPRequestLine, n.serveCCPluginHTTP)
	if !ok {
		return
	}
	if req.ReadonlyReportToken != "" || req.ToolSet == assistantwire.ReadonlyReportsToolSet {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			_, _ = r.ReadByte()
			cancel()
		}()
		pid, pidErr := peerPID(c)
		if pidErr != nil || !peerSameUser(c) {
			_ = json.NewEncoder(c).Encode(readonlyreport.FailureResult(req.Kind, readonlyreport.PeerRefusalMessage))
			return
		}
		_ = json.NewEncoder(c).Encode(n.readonlyReportSocketRPC(ctx, req, pid))
		return
	}
	if req.Kind == agyProfileDrainKind {
		drained := terminalOutputSocketPrivate(c, binding) && n.drainDisabledAgyProfile(req.Name)
		_ = json.NewEncoder(c).Encode(map[string]bool{"drained": drained})
		return
	}
	hookPID := localrpc.Identify(c, &req, hookPeerPID, translatePeerPID)
	if strings.HasPrefix(req.Kind, "net.") {
		n.serveNetSock(ctx, c, r, line)
		return
	}
	if req.Kind == "hook.display" {
		// A reply's lines as Claude shows them (livereply.go): Claude shows them only once the hook is done, so it is
		// answered before anything else is done with them.
		_, _ = c.Write([]byte(`{"ok":true}` + "\n"))
		n.displayHook(req.Input)
		return
	}
	sent := req // as it came: what the spool keeps of a hook event the connection could not send (hook_outbox.go)
	req.SessionID = n.resolveAssistantKey(req.SessionID)
	req.Pane = n.ownPane(req.Pane)
	// The caller going away (hook killed because the user answered in the terminal) cancels the request.
	ctx, cancel := context.WithCancel(hooks.WithCall(ctx, sent))
	defer cancel()
	go func() {
		_, _ = r.ReadByte()
		cancel()
	}()

	if req.Kind == termhost.OutputOpenKind {
		if !terminalOutputSocketPrivate(c, binding) {
			termhost.RefuseOutput(c)
			return
		}
		n.serveTerminalOutput(ctx, c, req.Input)
		return
	}

	if req.Kind == "hook" && n.replayed != nil {
		n.ahead.Note(req) // a deferred replay leaves newer live hooks alone
	}

	var resp any
	var postWrite func()
	var recoveryDelivered *compactRecoveryHookOutput
	var waitID string
	var wait *resident.MCPWait
	// Only a live socket can prove the caller and acknowledge a complete write.
	live := func(ctx context.Context, req sockRequest) (any, error) {
		owns := func(session string) bool {
			if hookPID <= 0 {
				return false
			}
			parent := hookParentPID()
			if parent == nil {
				return false
			}
			id, ok := n.assistantOf(hookPID, parent)
			if !ok || id != session {
				return false
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			p := n.processes.Session(id)
			return p.ProvesHooks()
		}
		return n.handleHookWithResult(ctx, req, owns, func(id, tool string, out any) any {
			out, postWrite = n.receipts.Attach(ctx, id, tool, out, owns, n.peer.Call)
			return out
		})
	}
	if result, handled := localrpc.RouteHook(ctx, req, live, &n.decided); handled {
		if result.Output != nil {
			recoveryDelivered, _ = (*result.Output).(*compactRecoveryHookOutput)
		}
		resp = result
	} else if !n.bindRequest(ctx, c, &req) {
		resp = map[bool]any{true: map[string]any{"tools": []proto.Tool{}}, false: toolVisibilityDenied()}[req.Kind == "mcp.tools"]
	} else {
		switch req.Kind {
		case nodeclient.AgyHookKind: // an Antigravity CLI hook's report of the pane's conversation (agyhooks.go)
			resp = n.agyHookKind(req)
		case nodeclient.CodexBoundaryKind:
			resp = n.handleCodexBoundaryHook(ctx, sent)
		case nodeclient.CursorHookKind: // a Cursor CLI hook's report of the pane's conversation and turn (cursor_pane.go)
			resp = n.cursorHookKind(req)
		case nodeclient.CodexHookKind:
			resp = map[string]any{"ok": n.handleCodexHook(req)}
		case "claude-plugin.status": // which sessions' Persona plugin polls this node (ccplugin.go): installers, doctor
			resp = n.ccPluginStatusNow()
		case "ping": // personad node doctor, persona-link node switch: a round trip that changes nothing
			n.mu.Lock()
			machine := n.machineID
			n.mu.Unlock()
			pong := map[string]any{"ok": true, "program": n.Program, "version": n.Version, "pid": os.Getpid()}
			if n.bin != "" {
				pong["bin"] = n.bin
			}
			if machine != "" {
				pong["machine_id"] = machine
			}
			resp = pong
		case "update.inventory":
			var target nodeclient.UpdateInventoryTarget
			if err := json.Unmarshal(req.Input, &target); err != nil {
				resp = map[string]any{"error": "invalid explicit update inventory target"}
			} else if inventory, err := doctor.CollectUpdateInventory(ctx, inventoryOwners{n}, target, doctor.UpdateProcessCensus); err != nil {
				resp = map[string]any{"error": err.Error()}
			} else {
				resp = inventory
			}
		case "preflight": // personad node doctor's path-access check, read with this node's permissions (preflight.go)
			resp = n.preflightIn(ctx, i18n.Resolve(req.Locale).Or(i18n.Default))
		case "session_routes": // personad node doctor's multi-route session check (session_routes.go, #12604)
			resp = map[string]any{"sessions": n.doctorSessionRoutesList()}
		case "codex_hooks": // Read-only Codex observation hook health for the command-line doctor.
			if check, ok := doctor.CodexHooksCheck(ctx, i18n.Resolve(req.Locale).Or(i18n.Default), codexHookSource{n: n}); ok {
				resp = check
			} else {
				resp = map[string]any{}
			}
		case nodeclient.LarkCLIReadonlyKind:
			if terminalOutputSocketPrivate(c, binding) {
				resp = n.handleLarkCLIReadonlyCheck(ctx, c, req)
			} else {
				resp = nodeproto.CLIApproval{Reason: i18n.T(i18n.Resolve(req.Locale).Or(i18n.Default), "node-larkgate.runtime_denied")}
			}
		case "ask": // personad ask (scriptcli.go)
			if !n.localOwner(ctx, c) { // a guest or closed worker asks nobody (assistant_aside.go, assistant/guest)
				resp = nodeclient.AskReply{Status: nodeclient.AskUnavailable, Error: asideScriptRefusal}
				break
			}
			resp = n.handleAsk(ctx, req)
		case "notify": // personad notify (scriptcli.go)
			if !n.localOwner(ctx, c) {
				resp = nodeclient.NotifyReply{Error: asideScriptRefusal}
				break
			}
			resp = n.handleNotify(ctx, req)
		case "direction.create", "direction.progress", "conversation.quiet_send", "conversation.daemon_alert": // personad create-direction / write-progress / quiet-send / daemon-alert
			if !n.localOwner(ctx, c) {
				resp = map[string]any{"status": "unavailable", "error": asideScriptRefusal}
				break
			}
			var out map[string]any
			if err := n.peer.Call(ctx, req.Kind, req.Input, &out); err != nil {
				resp = map[string]any{"status": "unavailable", "error": err.Error()}
			} else if out == nil {
				resp = map[string]any{"status": "unavailable", "error": "unknown kind"}
			} else {
				resp = out
			}
		case nodeclient.DirectionFileKind, nodeclient.DirectionFilingKind: // personad file-session (and its --get read)
			if !n.localOwner(ctx, c) {
				resp = map[string]any{"status": "unavailable", "error": asideScriptRefusal}
				break
			}
			resp = n.handleDirectionFile(ctx, req)
		case assistantwire.MethodDecisionRaise, assistantwire.MethodDecisionGet, assistantwire.MethodDecisionWithdraw:
			if !n.localOwner(ctx, c) {
				resp = assistantwire.OutsideDecisionReply{Code: "unavailable", Error: asideScriptRefusal}
				break
			}
			resp = n.handleDecision(ctx, req) // personad decision: non-blocking, never spooled
		case assistantwire.MethodKBSearch, assistantwire.MethodKBList, assistantwire.MethodKBGet, nodeclient.KBPutDocKind: // personad kb read commands and put-doc
			if !n.localOwner(ctx, c) {
				resp = kbCLISockReply{OK: false, Code: "unavailable", Error: asideScriptRefusal}
				break
			}
			resp = n.handleKBCLI(ctx, req)
		case "launcher.env": // personad launch <name>
			if n.guestOrUnloadedAssistantSockCaller(ctx, c) {
				p, ok := n.localGuestLauncherBootstrap(ctx, c, req.Name)
				if !ok {
					resp = map[string]any{"error": asideScriptRefusal}
					break
				}
				if refused := n.launchKeyRefusal(req); refused != nil {
					resp = refused
					break
				}
				if !p.TakeGuestLaunch() {
					resp = map[string]any{"error": asideScriptRefusal}
					break
				}
				resp = n.launcherEnv(req.Name)
				break
			}
			resp = n.launcherEnvFor(req)
		case readonlyreport.ReissueKind:
			resp = n.reissueReadonlyReportsFor(ctx, c, req)
		case "launcher.pi": // pi's Persona extension: the providers pi can use here (pi_providers.go)
			if n.guestOrUnloadedAssistantSockCaller(ctx, c) {
				resp = map[string]any{"error": asideScriptRefusal}
				break
			}
			resp = n.piProvidersFor(ctx, req)
		case "secret.env": // personad launch --ticket (secretenv.go)
			if n.guestOrUnloadedAssistantSockCaller(ctx, c) {
				resp = map[string]any{"error": asideScriptRefusal}
				break
			}
			resp = n.secretEnvFor(req)
		case "mcp.tools":
			if webBundleSessionReserved(req.SessionID) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			if req.A2AToken != "" {
				if !n.localOwner(ctx, c) {
					resp = map[string]any{"tools": []proto.Tool{}}
					break
				}
				resp = n.scopedA2AMCP(ctx, req)
				break
			}
			if err := n.awaitStateLoaded(ctx); err != nil {
				resp = map[string]any{"tools": []proto.Tool{}, "error": "session state loading"}
				break
			}
			if n.closedRuntimeWorkerCaller(c) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			var peerLine []int
			if pid, err := peerPID(c); err == nil {
				peerLine = lineage(pid, parentPID)
			}
			deskConn, _, isDesktop := n.detectAgyDesktopLineage(peerLine)
			if req.MCPScope == nodeclient.MCPScopeDesktop && !isDesktop {
				resp = assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Tools: []proto.Tool{}}, HideWorkSearch: true}
				break
			}
			if req.MCPScope == nodeclient.MCPScopeAgyAgent && !n.authorizeAgyAgentMCP(ctx, c, peerLine, req, isDesktop) {
				resp = assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Tools: []proto.Tool{}}, HideWorkSearch: true}
				break
			}
			if isDesktop {
				if deskConn == nil {
					resp = assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Tools: []proto.Tool{}}, HideWorkSearch: true}
					break
				}
				session := ""
				if len(peerLine) > 0 {
					session = n.a2aAgentCallerCtx(ctx, peerLine[0], parentPID, req, "")
				}
				callerCwd := n.mcpCallerCwd(c, session)
				params := localext.Query(req.Input, session, false, false)
				params.CallerCwd = callerCwd
				params.ToolSet = assistantwire.ToolSetDesktop
				res, err := n.discoverMCP(ctx, params)
				if err != nil {
					resp = map[string]any{"tools": []proto.Tool{}, "error": err.Error()}
				} else {
					filterDesktopMCPTools(&res)
					res.ToolVisibility = nil
					resp = assistantwire.MCPLocalToolsReply{
						MCPToolsReply: res, Session: wireids.SessionID(session), HideWorkSearch: true,
					}
				}
				break
			}
			// The assistant's only when the node says so too (clicall.go mcpSession).
			session, assistant, rt := n.mcpSession(c, req)
			if assistant {
				session = n.canonicalAssistantSession(session)
			}
			if rt != nil && assistant && (n.runtimeCallerImpersonates(c, rt, session) || (req.SessionID != "" && n.runtimeCallerImpersonates(c, rt, req.SessionID))) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			if session == "" && !assistant {
				line := n.peerLineage(c)
				var inT3 bool
				if len(line) > 0 {
					session, inT3 = n.t3codeCodexCaller(line, parentPID, req)
				}
				if !inT3 {
					if req.CodexThreadID != "" {
						session = n.taskCodexCaller(req.CodexThreadID)
					} else {
						session = n.paneCaller(req.Pane) // an agent's: the hub tells a task leader's tools from any other's by it
					}
					if session == "" && len(line) > 0 {
						session = n.a2aAgentCallerCtx(ctx, line[0], parentPID, req, "")
					}
				}
			}
			// A guest's (its MCP server says so, or this node knows it is one): the hub gives it only its own tools.
			callerCwd := n.mcpCallerCwd(c, session)
			detectedGuest, _, guestKind, guestTools, _ := n.guests(nil).Resolve(session, callerCwd)
			guest := req.Guest || detectedGuest
			if detectedGuest && (!assistant || sessionassistant.CheckGuestToolsForKind(guestKind, guestTools) != nil || (rt != nil && (!runtimeSessionID(session) || !n.runtimeSupportsGuest(rt) || n.runtimes == nil || !n.runtimes.owns(rt, session)))) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			if !detectedGuest && n.guestCaller(c) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			mcpSID := session
			if detectedGuest {
				mcpSID = n.guests(nil).MCPSessionID(session)
			}
			params := localext.Query(req.Input, mcpSID, assistant, guest)
			params.WithSOTASurface = req.WithSOTASurface
			params.WithSOTASurfaceScene = req.WithSOTASurfaceScene
			params.SOTAClient = req.SOTAClient
			params.CallerCwd = callerCwd
			// A supervision round's process asks for its narrower set (assistant_round.go); a manager that does not know
			// it gives the whole list.
			params.ToolSet = req.ToolSet
			res, err := n.discoverMCP(ctx, params)
			if err != nil {
				resp = map[string]any{"tools": []proto.Tool{}, "error": err.Error()}
			} else {
				// A runtime's assistant conversation (Antigravity) lists its tools here, through `personad mcp`, not on the
				// runtime socket: the command gates' tools are its own, as there (runtimehost.go). Claude Code's assistant
				// runs those commands with Bash, through its hook. Only a full list: an unchanged one keeps what was sent.
				// shortcut: a gate that comes or goes while the hub's tools stay the same shows at their next change.
				visibility := localext.DiscoveryVisibility(res)
				visitor := n.sessionFlags().Visitor(session)
				if res.Tools != nil && rt != nil && !guest && !visitor && req.ToolSet == "" && res.Error == "" {
					res.Tools = append(res.Tools, visibility.Filter(n.gateTools(), compat.MCPToolIdentity)...)
				}
				if res.Tools != nil && detectedGuest {
					if sessionassistant.CheckGuestToolsForKind(guestKind, guestTools) != nil {
						res.Tools = []proto.Tool{}
					} else {
						res.Tools = slices.DeleteFunc(res.Tools, func(tool proto.Tool) bool {
							return !slices.Contains(guestTools, compat.MCPToolIdentity(tool.Name))
						})
					}
				}
				res.ToolVisibility = nil // decision metadata stays between the manager and node
				reply := assistantwire.MCPLocalToolsReply{
					MCPToolsReply: res, Session: wireids.SessionID(session), HideWorkSearch: !visibility.Allows(assistantwire.MCPWorkSearchTool), Space: assistant && !guest && !visitor && assistantSpace(callerCwd) != spaceMain,
				}
				if assistant && !guest && !visitor && req.ToolSet == "" {
					reply.OpeningList, _ = n.openingTools(session, rt, "")
				}
				resp = reply
			}
		case "mcp.opening_list":
			resp = n.offerOpeningTools(ctx, c, req)
		case nodeclient.ReportSubmit:
			resp = n.submitWorkerReport(ctx, c, req)
		case "cli.call": // personad tg: the node, not the caller, says whether it is the assistant (clicall.go)
			resp = n.cliCall(ctx, c, req)
		case "mcp.call":
			if webBundleSessionReserved(req.SessionID) {
				resp = proto.TextResult(errWebBundleReviewSession.Error(), true)
				break
			}
			req.Name = compat.MCPToolIdentity(req.Name)
			if req.A2AToken != "" {
				if req.CodeWriteHash != "" || !n.localOwner(ctx, c) {
					resp = proto.TextResult("A2A requires the runtime to own this session", true)
					break
				}
				resp = n.scopedA2AMCP(ctx, req)
				break
			}
			if err := n.awaitStateLoaded(ctx); err != nil {
				resp = toolVisibilityDenied()
				break
			}
			if n.closedRuntimeWorkerCaller(c) {
				resp = toolVisibilityDenied()
				break
			}
			var res proto.ToolResult
			var desktopAuth desktopCallAuth
			var peerLine []int
			if pid, err := peerPID(c); err == nil {
				peerLine = lineage(pid, parentPID)
				desktopAuth = n.authorizeDesktopCaller(ctx, peerLine, req, req.SessionID, "mcp")
			}
			if req.MCPScope == nodeclient.MCPScopeAgyAgent {
				if !n.authorizeAgyAgentMCP(ctx, c, peerLine, req, desktopAuth.isDesktop) {
					resp = proto.TextResult("Persona Agent tools are only available in Persona-started Antigravity CLI sessions.", true)
					break
				}
			} else if desktopAuth.isDesktop {
				if desktopAuth.sessionID == "" {
					resp = proto.TextResult(desktopAuth.refusalMsg, true)
					break
				}
			} else if req.MCPScope == nodeclient.MCPScopeDesktop {
				if req.Name == assistantwire.ArtifactToolName {
					resp = proto.TextResult(webPublishVerifiedSessionRequiredMsg(), true)
				} else {
					resp = proto.TextResult(desktopDisallowedToolMsg(req.Name), true)
				}
				break
			}
			var (
				session   string
				assistant bool
				rt        *runtimeConn
				sid       string
			)
			var readScopeSession string
			if desktopAuth.isDesktop {
				session = desktopAuth.sessionID
				sid = desktopAuth.sessionID
			} else {
				session, assistant, rt = n.mcpSession(c, req)
				if assistant {
					session = n.canonicalAssistantSession(session)
				}
				sid = n.mcpCaller(req.Name, session, req.Pane, assistant)
				if session == "" && !assistant && req.CodexThreadID != "" && slices.Contains(callerTools, req.Name) {
					sid = n.taskCodexCaller(req.CodexThreadID)
				}
				if !assistant && slices.Contains(callerTools, req.Name) {
					if line := n.peerLineage(c); len(line) > 0 {
						if t3, inT3 := n.t3codeCodexCaller(line, parentPID, req); inT3 {
							sid = t3
						} else if sid == "" {
							if rtSID, inRuntime := n.runtimeAgentCaller(line, req, session); inRuntime {
								sid = rtSID
							}
						}
					}
				}
				verifiedScope := assistantwire.IsResourceLaneTool(req.Name) || assistantwire.IsA2ATool(req.Name) || req.Name == assistantwire.ExpandEventTool || req.Name == assistantwire.AgentCommunicationTool || req.Name == assistantwire.WaitUntilTool || req.Name == "secret_store" || isOnePasswordReadTool(req.Name) || (!assistant && req.Name == assistantwire.ArtifactToolName)
				// A runtime's assistant conversation names its own session: a process of another conversation's worker does
				// not get to act as this one (todo_create filed under the wrong chat). Check req.SessionID as well because
				// mcpAssistantOf locks known runtime workers to their own attested session_id.
				if rt != nil && assistant && !verifiedScope && (n.runtimeCallerImpersonates(c, rt, sid) || (req.SessionID != "" && n.runtimeCallerImpersonates(c, rt, req.SessionID))) {
					impersonated := sid
					if req.SessionID != "" && n.runtimeCallerImpersonates(c, rt, req.SessionID) {
						impersonated = req.SessionID
					}
					n.logf("mcp.call %s: the caller is another assistant conversation's process than %s: refused", req.Name, short(impersonated))
					resp = proto.TextResult("this process belongs to another assistant conversation", true)
					break
				}
				if verifiedScope {
					// Pass the caller's explicit session claim (not the pane guess from mcpCaller)
					// so a live Claude process's sessions/<pid>.json wins over a stale pane binding.
					claimed := session
					if claimed == "" && !assistant && req.CodexThreadID != "" {
						claimed = sid
					}
					verifiedSID, verifiedAsst := n.a2aCaller(ctx, c, req, claimed)
					if req.Name == assistantwire.ArtifactToolName {
						// Never escalate an assistant=false call (such as an origin:inbox worker) to assistant=true;
						// keep assistant=false and lock sid to the verified canonical session.
						if verifiedAsst {
							sid = n.canonicalAssistantSession(verifiedSID)
						} else {
							sid = verifiedSID
						}
					} else {
						sid, assistant = verifiedSID, verifiedAsst
					}
					if sid == "" {
						resp = proto.TextResult(verifiedSessionRequiredMsg(req.Name), true)
						break
					}
				}
				if sid == "" && !assistant && !req.Guest && len(peerLine) > 0 {
					// Dynamic tool names are outside callerTools. Attest the worker for read scopes
					// without changing the session used by ordinary connector calls.
					readScopeSession = n.a2aAgentCallerCtx(ctx, peerLine[0], parentPID, req, "")
				}
			}
			viewSession := sid
			if viewSession == "" && !assistant && req.Pane != "" {
				viewSession = n.paneCaller(req.Pane)
			}
			detectedGuest, _, guestKind, guestTools, _ := n.guests(nil).Resolve(sid, n.mcpCallerCwd(c, sid))
			guest := req.Guest || detectedGuest
			paneGuestAgent := !assistant && req.SessionID == "" && req.Pane != "" && sid != "" &&
				sid == n.paneCaller(req.Pane) && slices.Contains(callerTools, req.Name)
			if detectedGuest && ((!assistant && !paneGuestAgent) || !assistantguest.ToolAllowed(guestKind, guestTools, req.Name) || (rt != nil && (!runtimeSessionID(sid) || !n.runtimeSupportsGuest(rt) || n.runtimes == nil || !n.runtimes.owns(rt, sid)))) {
				resp = toolVisibilityDenied()
				break
			}
			if !detectedGuest && n.guestCaller(c) || req.CodeWriteHash != "" && (!req.CodeWriteSessionAllowed(sid, assistant, guest) || req.Name == toolMailSaveAttachment || n.gateTool(req.Name) != nil) {
				resp = toolVisibilityDenied()
				break
			}
			if req.Name == toolMailSaveAttachment { // writes on this machine (mailattachment.go)
				resp = n.saveMailAttachment(ctx, req.Args, sid, assistant, guest)
				break
			}
			// A command gate's tool runs here for one of the runtime's assistant conversations only, as on the runtime
			// socket (runtimehost.go): through the gate (larkCheck), then the skill's script.
			if rt != nil && !guest && req.ToolSet == "" && n.runtimeAssistantChat(rt, sid) && n.runtimeWorkerCaller(c, rt, sid) {
				if g := n.gateTool(req.Name); g != nil {
					if !n.localToolVisible(ctx, sid, req.Name) {
						resp = toolVisibilityDenied()
						break
					}
					resp = n.assistantGateTool(ctx, g, sid, req.Args)
					break
				}
			}
			mcpSID := sid
			if detectedGuest {
				mcpSID = n.guests(nil).MCPSessionID(sid)
			}
			params := req.MCPCallParams(mcpSID, assistant, guest, runtimereg.MCPOpID(req.OpID))
			assistantwire.MarkVerifiedSecretStoreCaller(params, req.Name, assistant, guest, desktopAuth.isDesktop)
			if !desktopAuth.isDesktop && assistantwire.IsResourceLaneTool(req.Name) {
				params["verified_lane_caller"] = true
			}
			if req.Name == assistantwire.ExpandEventTool {
				params["verified_event_caller"] = true
			}
			if sid == "" && viewSession != "" {
				params["visibility_session_id"] = viewSession
			}
			n.putMCPCallerCwd(c, params, sid)
			if readScopeSession != "" && !guest {
				params["read_scope_session_id"] = readScopeSession
				n.putMCPCallerCwd(c, params, readScopeSession)
			}
			// Only attach live source_permission when the caller is not making a mismatched session claim.
			if assistant || req.SessionID == "" || n.canonicalAssistantSession(req.SessionID) == sid {
				n.putSourcePermission(c, params, sid, req.Name, req.Args)
			}
			if origin := n.assistantOrigin(sid); origin != "" {
				params["origin"] = origin
			}
			n.sessionFlags().RouterMCPAttestation(sid).ApplyCallParams(params, !guest && sid != "")
			if req.WaitUpdates {
				waitID, wait = n.mcpWaits.Begin(c)
				if wait != nil {
					params["wait_updates"], params["call_id"] = true, waitID
				}
			}
			tvOwner := n.captureToolViewOwner(viewSession)
			if err := n.resident.HandoverHold().CallAfterConnHold(ctx, &n.mgrEpoch, func() error { return n.peer.Call(ctx, "mcp.call", params, &res) }); err != nil {
				res = proto.TextResult("Persona hub error: "+err.Error(), true)
			}
			if res.IsError && res.ErrorKind == toolschema.Outdated {
				localext.EvictSession(&n.toolVisibility, mcpSID)
			}
			n.stripToolViewsForOwner(tvOwner, req.Name, &res)
			resp = res
		default:
			if strings.HasPrefix(req.Kind, "bundle_update.") && (n.guestOrUnloadedAssistantSockCaller(ctx, c)) {
				resp = map[string]any{"ok": false, "error": asideScriptRefusal}
				break
			}
			if bundleResp, bundlePostWrite, handled := n.reload.bundleUpdate().HandleSock(ctx, req.Kind, req.Input); handled {
				resp = bundleResp
				postWrite = bundlePostWrite
			} else {
				resp = map[string]any{"error": "unknown kind"}
			}
		}
	}
	if wait != nil {
		n.mcpWaits.Finish(waitID, wait, resp)
		return
	}
	b, _ := json.Marshal(resp)
	if written, err := c.Write(append(b, '\n')); err == nil && written == len(b)+1 {
		if recoveryDelivered != nil {
			n.state.HookRecoveryDelivered(recoveryDelivered.session, recoveryDelivered.checkpoint)
		}
		if postWrite != nil {
			postWrite()
		}
	}
}

func (n *Node) localOwner(ctx context.Context, c net.Conn) bool {
	if n.awaitStateLoaded(ctx) != nil || n.guestCaller(c) || n.closedRuntimeWorkerCaller(c) {
		return false
	}
	visitor, unsure := n.requestOf(c, 0)
	return visitor == "" && len(unsure) == 0
}
