package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/externalsources"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistant/hometerm"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/mcpwaitreport"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/notifygate"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/phonetools"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistant/spacereview"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetings"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// The nodes' MCP tools (mcp.tools / mcp.call): phone, extension, and assistant tools; gated-command settings go via assistant.lark.

// runtimeCLITool is the DEBUG app's own channel, for the user's scripts only: never a node's.
const runtimeCLITool = "phone_runtime_cli"

// mcpTools lists phone, extension, and assistant/agent MCP tools for a session.
func (s *Service) mcpTools(ctx context.Context, assistant bool) []proto.Tool {
	tools, _, _ := s.mcpCatalog(ctx, assistant)
	return tools
}

func (s *Service) mcpCatalog(ctx context.Context, assistant bool) ([]proto.Tool, []proto.Tool, []proto.Tool) {
	ctx = i18n.With(ctx, s.lang(ctx))
	var agents, assistantOnly []proto.Tool
	if s.ext != nil {
		agents, assistantOnly = s.ext.AgentTools(ctx, assistant)
		agents = webpublishadapt.HideNative(secondopinionadapt.HideNative(agents))
		assistantOnly = webpublishadapt.HideNative(secondopinionadapt.HideNative(assistantOnly))
	}
	tools := append(s.phoneTools(ctx), agents...)
	if !assistant {
		tools = append(tools, toolsNamed(resourceToolNames)...)
		tools = append(tools, s.knowledge.FolderTools(ctx)...)
		tools = append(tools, s.AgentTools()...)       // report_to_supervisor, todo_decisions, todo_decision_add, todo_bind_thread (agentToolNames)
		tools = append(tools, s.dispatchTools(ctx)...) // dispatch_start, dispatch_read, when agents.dispatch is on (dispatch.go)
	} else {
		tools = append(tools, s.Tools(ctx)...)
		tools = append(tools, assistantOnly...)
		tools = s.borrow().Args(ctx, tools) // conversation_read's borrow_space, while it is on (spaceborrow; the switch is borrowHost.Enabled)
		if s.externalRunSupervisionEnabled(ctx) {
			tools = withClubAgentTodoArgs(tools) // todo_id / todo_title on club_agent_start and club_agent_send (club_agent_runs.go)
		}
	}
	tools = append(tools, slices.Concat(s.fileTransferTools(ctx), s.outboundComposers().DocPrepareTools(ctx))...)
	return localizedMCPTools(tools, s.toolLanguage(ctx)), agents, assistantOnly
}

func (s *Service) capabilityCatalog(ctx context.Context) tooltelemetry.Catalog {
	tools, agents, assistantOnly := s.mcpCatalog(ctx, true)
	space := exttools.FilterMainSpace(slices.Clone(tools), s.ext, "space")
	visibility, _ := s.toolVisibilityPolicies(ctx)
	cfg := s.settings(ctx)
	return tooltelemetry.NewCatalog(tools, space, visibility, cfg.Tools.Folds(), cfg.Tools.LoadsAll(), cfg.Tools.SensitiveMode(), agents, assistantOnly).
		WithSOTASurface(s.fleet.telemetry, s.sotaToolSurfaceOn(ctx), cfg.Main, s.toolLanguage(ctx), s.mcpChanges.MatchesRevision).WithBudgets(cfg.ToolBudgets)
}

// phoneToolTries is how many times a tool list asks the hub for the phone's tools, phoneToolRetry apart, before it takes the ones the hub last listed (#6422); tests shorten the wait.
var (
	phoneToolTries = 3
	phoneToolRetry = 500 * time.Millisecond
)

func (s *Service) phoneTools(ctx context.Context) []proto.Tool {
	return s.phoneKept.List(ctx, phoneToolTries, phoneToolRetry, func(ctx context.Context, out any) error {
		return s.appCall(ctx, assistantwire.AppPhone, assistantwire.PhoneTools, map[string]any{}, out)
	}, notifygate.AugmentPhoneNotifyTools, s.logf)
}

func readAccess(s *Service) toolscope.Access {
	return toolscope.New(s.ext, s.custodyStore(), s.sessionMCPToolsChecked, func(ctx context.Context, machine, session string) func(string) bool {
		space := s.agentCallerSpace(ctx, machine, session)
		policy := s.trackPolicy(ctx, space)
		_, guest, err := s.guestOf(ctx, machine, session)
		return func(source string) bool {
			return err == nil && !guest && toolscope.InSpace(source, space, policy.HidesFromExtensions(), policy.DeniesMainRead())
		}
	}, func(ctx context.Context, machine, session, id string) bool {
		task, ok := s.taskOf(ctx, machine, session)
		policy := s.todoPolicy(ctx, task)
		return ok && task.ID == id && !policy.DeniesMainRead() && !policy.HidesFromExtensions()
	})
}

// sessionMCPTools are machine's conversation session's tools: a guest conversation's only its own (guest.go; the
// node saying it is one, the hub not knowing it or not able to tell: none), any other's mcpTools. The set the process
// asked for (mcp.tools tool_set, on ctx: toolSetOf): "supervise", a background supervisor's round, narrows an
// assistant conversation's list to the round's (roundTools, supervise_round.go); none, or one this manager does not
// know, is the whole list.
func (s *Service) sessionMCPTools(ctx context.Context, machine, session string, assistant, guestHint bool) []proto.Tool {
	tools, err := s.sessionMCPToolsChecked(ctx, machine, session, assistant, guestHint)
	if err != nil { // only a page-routine identity failure comes with tools: the ones not depending on it (guardTools)
		s.logf("mcp tools: %v", err)
	}
	return append([]proto.Tool{}, tools...)
}

func (s *Service) ownerConversationTools(ctx context.Context, machine, session string) []proto.Tool {
	var names []string
	if s.homeTerminalListed(ctx, machine, session) {
		names = append(names, hometerm.ToolName)
	}
	start, starting, _ := s.startingToolCatalog(ctx, machine, session)
	if _, ok := s.ext.(exttools.TaskOfferReader); ok && (!starting || start.Space() == "") &&
		(s.extensionDiscoveryCaller(ctx, machine, session) || starting && start.Owner() && s.extensionDiscoveryScope(ctx, machine, session)) {
		names = append(names, exttools.DiscoverTool)
	}
	return localizedMCPTools(toolsNamed(names), s.toolLanguage(ctx))
}

func (s *Service) extensionDiscoveryScope(ctx context.Context, machine, session string) bool {
	_, guest, err := s.guestOf(ctx, machine, session)
	return err == nil && !guest && ctx.Value(asideCallerKey{}) == nil && !extwire.IsWebBundleReviewSession(session) &&
		s.agentCallerSpace(ctx, machine, session) == ""
}

func (s *Service) extensionDiscoveryCaller(ctx context.Context, machine, session string) bool {
	return s.extensionDiscoveryScope(ctx, machine, session) && (s.externalSourceToolCaller(ctx, machine, session) ||
		s.userOpened(ctx, session) && s.startedAssistantOn(ctx, machine, session))
}

// homeTerminalListed excludes guests and side chats listing their source's tools (#24424).
// The first discovery comes while startConversationOn waits on assistant.send, so an identified owner's start
// includes it in the first message's list. The discovery cursor follows this decision.
func (s *Service) homeTerminalListed(ctx context.Context, machine, session string) bool {
	_, guest, err := s.guestOf(ctx, machine, session)
	start, starting, _ := s.startingToolCatalog(ctx, machine, session)
	return session != "" && err == nil && !guest && ctx.Value(asideCallerKey{}) == nil && (starting && start.Owner() || s.userOpened(ctx, session))
}

// Discovery with a cursor must distinguish a denied/empty list from a failed state read. Otherwise the failed list is cached until an unrelated link changes.
func (s *Service) sessionMCPToolsChecked(ctx context.Context, machine, session string, assistant, guestHint bool) ([]proto.Tool, error) {
	ctx = s.moduleRuntime.Capture(ctx)
	return s.sessionMCPToolsVisible(ctx, machine, session, assistant, guestHint, s.toolVisibilityDecision(ctx, machine, session, true), s.toolLanguage(ctx))
}

func (s *Service) sessionMCPToolsVisible(ctx context.Context, machine, session string, assistant, guestHint bool, visibility assistantwire.ToolVisibilityDecision, language string) (result []proto.Tool, resultErr error) {
	if extwire.IsWebBundleReviewSession(session) || visibility.Mode == assistantwire.ToolVisibilityFailClosed {
		return []proto.Tool{}, nil
	}
	if assistant {
		parent, aside, err := s.asideAuthority(ctx, machine, session, "")
		if err != nil {
			return nil, err
		}
		if aside { // listed as its source, but as a side chat for home_terminal_read (homeTerminalListed)
			ctx = context.WithValue(context.WithValue(ctx, toolSetKey{}, ""), asideCallerKey{}, asideCallerRef{session: session, source: parent})
			session = parent
		}
	}
	defer func(audit bool) {
		result = exttools.AuditSpaceCatalog(s.logf, audit && resultErr == nil, func() string { return s.agentCallerSpace(ctx, machine, session) }, localizedMCPTools(foldadapt.FilterVisible(result, toolSetOf(ctx), visibility), language))
	}(assistant && toolSetOf(ctx) == "")
	if assistant && !s.assistantDiscovery(ctx, machine, session) {
		s.logf("mcp tools: assistant discovery denied for machine %s session %s (tool_set=%q); falling back to agent tools", machine, short(session), toolSetOf(ctx))
		s.noteAssistantDenied(ctx, machine, session, "mcp.tools")
		assistant = false
	}
	allowed, guest, err := s.guestOf(ctx, machine, session)
	if err != nil {
		return nil, err
	}
	// A proxy reply's guest lists only its one tool, before any other guest's list (bot_handoff.go).
	if _, handoff, err := s.handoffOf(ctx, machine, session); guest && err == nil && handoff {
		return exttools.GuestTools(s.larkModule().HandoffTools(), allowed), nil
	}
	if key, dm, err := larkxdm.GuestKey(ctx, s.meetingSession(), machine, session); guest && err == nil && dm {
		return exttools.GuestTools(larkxComponent(s).WorkspaceTools(ctx, key, session), allowed), nil
	}
	// A group guest lists the reply tool, owner-listed connector tools, and (when scoped) read-only KB tools.
	if key, group, err := s.groupGuestOf(ctx, machine, session); guest && err == nil && group {
		return s.groupGuestListed(ctx, key, allowed), nil
	}
	if _, room, err := s.roomOf(ctx, machine, session); guest && err == nil && room {
		return meetingtools.FilterListed(s.meetingRoomTools(), s.mcpTools(ctx, true), allowed), nil
	}
	if !guest {
		if guestHint {
			return []proto.Tool{}, nil
		}
		if !assistant && toolSetOf(ctx) == assistantwire.ToolSetDesktop {
			return s.webPublish.port.AgentDiscoveryTools(ctx, s.id, firstNonEmpty(s.canonical(machine), machine), s.machineTrust, session), nil
		}
		if !assistant && session != "" {
			if err := s.ensureTodosLoaded(ctx); err != nil {
				return nil, err
			}
		}
		if assistant && ctx.Value(asideCallerKey{}) == nil && s.agentCallerSpace(ctx, machine, session) == "" && !s.isBackgroundSession(ctx, session) {
			ctx = connector.WithWorkspaceDiscovery(ctx, machine, session)
		}
		callerSpace, spaceKnown, binding := s.extensionSpaceCall(ctx, machine, session)
		visitorID := s.visitor(ctx, machine, session)
		tools := s.mcpTools(connector.WithSpaceToolCallScope(ctx, assistant, callerSpace, spaceKnown, visitorID != "", session, binding), assistant)
		if !assistant {
			tools = readAccess(s).Append(ctx, s.canonical(machine), session, tools)
			if s.waitUntilAvailable(ctx, machine, session) {
				tools = append(tools, prompts.WaitUntilTool(language, s.settings(ctx).DeployVerify.On()))
			}
			if enabled, err := standing.Enabled(ctx, s); err == nil && enabled {
				tools = append(tools, toolsNamed([]string{"agent_communication"})...)
			}
		}
		if _, ok := s.store().(systemEventStore); ok && machine != "" && session != "" {
			tools = append(tools, toolsNamed([]string{expandEventTool})...)
		}
		if assistant {
			replies, err := s.channelReplyTools(ctx, machine, session)
			if err != nil {
				return nil, err
			}
			tools = append(tools, replies...)
			if ctx.Value(asideCallerKey{}) == nil && larkxComponent(s).HasFullSession(ctx, session) {
				tools = append(tools, larkxdm.Tools()...)
			}
			tools = append(tools, s.healthTools(ctx, machine, session)...)
			tools = append(tools, s.externalSources().SourceTools(ctx, machine, session)...)
			tools = append(tools, s.externalSources().WatchTools(ctx, machine, session)...)
			if ctx.Value(asideCallerKey{}) == nil && s.isMainOn(ctx, machine, session) {
				tools = append(tools, toolsNamed([]string{assistantwire.ResourceLaneControlTool})...)
			}
			tools = append(tools, s.ownerConversationTools(ctx, machine, session)...)
			tools = append(tools, s.inboxReconcileTools(ctx, machine, session)...)
			tools = append(tools, s.inboxReadTools(ctx, machine, session, true)...)
			tools, resultErr = s.guardTools(ctx, machine, session, tools) // a page-routine identity failure keeps the rest
			if tools == nil && resultErr != nil {
				return nil, resultErr
			}
			if tool, ok := s.sessionReviews.scoped.AssistantTool(ctx); ok && s.agentCallerSpace(ctx, machine, session) == "" {
				tools = append(tools, tool)
			}
			tools = append(tools, s.spaceTools(ctx, machine, session)...) // space_state_update (track_space_md.go)
		}
		if !assistant {
			if s.agentKnowledgeAllowed(ctx, machine, session) {
				notes := toolsNamed(agentKnowledgeToolNames)
				if s.workerMemoryEnabled(ctx) {
					for i := range notes {
						if notes[i].Name == assistantwire.KBAgentSearch {
							notes[i] = prompts.AgentSearchTool(s.toolLanguage(ctx))
						}
					}
				}
				tools = append(tools, notes...)
			}
			if lt := s.leaderTools(ctx, machine, session); len(lt) > 0 {
				tools = append(tools, lt...)
				if t, ok := s.sessionReviews.scoped.Tool(ctx); ok && s.agentCallerSpace(ctx, machine, session) == "" {
					tools = append(tools, t)
				}
			}
			tools = append(tools, s.spawnTools(ctx, machine, session)...)
			tools = append(tools, s.inboxReadTools(ctx, machine, session, false)...)
			tools = append(tools, s.webPublish.port.AgentDiscoveryTools(ctx, s.id, firstNonEmpty(s.canonical(machine), machine), s.machineTrust, session)...)
		}
		cfg := s.a2aConfig(ctx)
		_, hasA2A := s.a2aStore()
		if hasA2A == nil && (session == "" && s.a2aMachineAllowed(ctx, cfg, s.canonical(machine)) ||
			s.a2aToolAllowed(ctx, cfg, a2aRef{s.canonical(machine), session})) {
			tools = append(tools, toolsNamed(assistantwire.A2AToolNames)...)
			if !assistant && s.laneAgent(ctx, machine, session) {
				tools = append(tools, toolsNamed([]string{assistantwire.ResourceLaneTool})...)
			}
		}
		if assistant && toolSetOf(ctx) == toolSetSupervise {
			tools = roundTools(tools, s.independentSupervision(s.settings(ctx)) && s.isBackgroundCallerOn(ctx, machine, session))
		}
		tools = exttools.FilterSpaceTools(ctx, tools, s.ext, exttools.NewSpaceCall(assistant, callerSpace, spaceKnown, session, false, visitorID != ""), binding)
		prefs := s.ToolSettings(ctx)
		tools = foldadapt.FilterBaselineForToolSet(toolSetOf(ctx), prefs.Folds(), tools, s.toolFoldingScene(ctx, machine, session, assistant, false, tools), prefs.SensitiveMode(), s.ext, visibility.Allowlist)
		return larkxdm.VisitorTools(s.webPublish.port.WithNative(ctx, tools, visibility), assistant, visitorID != ""), resultErr // a visitor's has only its own (guest.go)
	}
	// A plain guest's persisted allowlist names connector tools as they were when the guest was created. Intersect
	// the listed tools with the connectors that currently offer each name, so a connector removed or a name rebound
	// to an extension mcp_tools tool after the grant is never listed to the guest (the call path and the manager's
	// dispatch scope enforce the same boundary).
	tools := exttools.GuestTools(s.mcpTools(ctx, assistant), allowed)
	if s.ext != nil {
		tools = slices.DeleteFunc(tools, func(t proto.Tool) bool { return !s.ext.ConnectorTool(t.Name) })
	}
	return slices.DeleteFunc(tools, func(t proto.Tool) bool { return isPrivateKnowledgeTool(t.Name) }), nil
}

// guestRefuses refuses a guest conversation's call of a tool it was not given (and any call of one the hub cannot
// tell about, or that the node says is a guest the hub does not know). A plain guest's persisted allowlist is also
// checked against the connector registry's CURRENT ownership: a granted name whose connector was removed and that
// now resolves to an extension mcp_tools tool must be refused here; the manager's dispatch scope is the race-safe
// backstop for a rebind between this check and dispatch.
func (s *Service) guestRefuses(ctx context.Context, machine, session, name string, guestHint bool) (proto.ToolResult, bool) {
	allowed, guest, err := s.guestOf(ctx, machine, session)
	switch {
	case err != nil:
		s.logf("mcp call %s: %v", name, err)
		return proto.TextResult("tool unavailable for the moment: "+name, true), true
	case !guest && guestHint:
		return proto.TextResult("unknown tool "+name, true), true
	case guest && (isPrivateKnowledgeTool(name) || !slices.Contains(allowed, name)):
		return proto.TextResult("unknown tool "+name, true), true
	}
	if guest {
		kind, _ := s.guestKindOf(ctx, machine, session)
		if !exttools.PlainGuestConnectorOnly(s.ext, kind, name) {
			return proto.TextResult("unknown tool "+name, true), true
		}
	}
	return proto.ToolResult{}, false
}

// mcpCall runs one: a connector's, Cua's or ego's at the hub (it says whether it is one of them), else the assistant's own (for its conversations), else the phone's.
func (s *Service) mcpCall(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) proto.ToolResult {
	name = compat.MCPToolIdentity(name)
	if _, err := s.toolVisibilityRefusal(ctx, machine, session, name, assistant); err != nil {
		return proto.TextResult(i18n.Localize(err, s.lang(ctx)), true)
	}
	return s.mcpCallWithOrigin(ctx, machine, session, name, args, assistant, "")
}

// mcpCallWithOrigin also takes the node's attested conversation origin. It is needed before assistant.send returns: the manager's origin book is written from the returned session afterwards.
func (s *Service) mcpCallWithOrigin(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool, origin string) proto.ToolResult {
	if alias := webpublishadapt.Alias(name); alias != "" {
		if _, err := s.toolVisibilityRefusal(ctx, machine, session, alias, assistant); err != nil || !s.webPublish.port.OffersNative(ctx, name) {
			return proto.TextResult("unknown tool "+name, true)
		}
		name = alias
	}
	ctx = s.moduleRuntime.Capture(ctx)
	if extwire.IsWebBundleReviewSession(session) {
		return proto.TextResult(i18n.T(s.lang(ctx), "web-bundle.restricted_session"), true)
	}
	if res, refused := s.meetingRefuses(ctx, machine, session, name, assistant); refused {
		return res // a meeting's batch started this turn: only reading tools (meeting_turns.go)
	}
	if assistant && !s.assistantCaller(ctx, machine, session) {
		s.noteAssistantDenied(ctx, machine, session, name)
		return proto.TextResult(i18n.T(s.lang(ctx), "assistant-privacy.assistant_denied"), true)
	}

	if name == modapi.MessageReactTool {
		var ok bool
		if ctx, ok = s.reactionGate().BindTool(ctx, machine, session, origin, assistant, ctx.Value(asideCallerKey{}) != nil); !ok {
			return proto.TextResult("unknown tool "+name, true)
		}
	}
	if assistant || origin == conversationhistory.OriginAside {
		if parent, aside, err := s.asideAuthority(ctx, machine, session, origin); err != nil {
			return proto.TextResult(i18n.Localize(err, s.lang(ctx)), true)
		} else if aside {
			return s.mcpCall(asideSourceContext(ctx, session, parent, name, args), machine, parent, name, args, true)
		}
	}
	if res, refused := s.inboxModelRefusal(ctx, machine, session, origin, name); refused {
		return res
	}
	ctx, visitor, refusal, refused := larkxdm.VisitorCall(ctx, name, args, assistant, s.visitor(ctx, machine, session)) // its own alone
	if refused {
		return refusal
	}
	if meetings.OwnerOnly(name) && (origin != "" && origin != conversationhistory.OriginUser || s.isBackgroundSession(ctx, session) || !s.ownerTurnCaller(ctx, machine, session) ||
		(shareTurnHost{s}).Unattended(ctx, machine, session) || !s.verifiedOwnerRequestTurn(ctx, machine, session)) {
		return proto.TextResult(string(meetings.OwnerOnlyRefusal(s.lang(ctx))), true) // it acts for the owner, unconfirmed: on their own turn only
	}
	ctx, delegated := readAccess(s).ForCall(ctx, s.canonical(machine), session, name, assistant)
	if delegated {
		mcpdedup.PrivateReceipt(ctx)
	}
	if res, refused := s.inboxVisibility().ToolRefusal(ctx, machine, session, origin, name, args); refused {
		return res
	}
	if !assistant {
		if res, refused := s.boundaryConstraintRefusal(ctx, machine, session, name, args); refused {
			return res
		}
	}
	if name == "agent_communication" {
		if assistant {
			return proto.TextResult("agent_communication is available only to coding Agent sessions", true)
		}
		text, err := s.toolAgentCommunication(ctx, machine, session, args)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(text, false)
	}
	if name == exttools.DiscoverTool || externalsources.IsSourceTool(name) || externalsources.IsWatchTool(name) {
		if !assistant || name == exttools.DiscoverTool && origin != "" && origin != conversationhistory.OriginUser {
			return proto.TextResult("unknown tool "+name, true)
		}
		return s.logicalHistory().Tool(ctx, ToolCall{Name: name, Arguments: args, MachineID: machine, SessionID: session})
	}
	if assistantwire.IsResourceLaneTool(name) {
		if ctx.Value(verifiedLaneCallerKey{}) != session || ctx.Value(asideCallerKey{}) != nil {
			return proto.TextResult("lane tool requires a verified conversation", true)
		}
		return s.resourceTool(ctx, machine, session, name, args)
	}
	if slices.Contains(resourceToolNames, name) {
		return s.resourceTool(ctx, machine, session, name, args)
	}
	if name == "secret_store" {
		return s.toolSecretStoreFor(ctx, machine, session, args, assistant)
	}
	if assistantwire.IsA2ATool(name) {
		return s.a2aTool(toolscope.Caller(ctx, assistant), a2aRef{s.canonical(machine), session}, name, args)
	}
	if name == fileTransferTool { // Agents' and assistant conversations' alike (file_transfer.go)
		return s.fileTransferToolCall(ctx, machine, session, args, assistant)
	}
	if name == outboundcomposeadapt.DocPrepareToolName {
		tooltelemetry.RecognizeTool(ctx, name)
		return s.outboundComposers().CallDocPrepareTool(ctx, machine, session, args)
	}
	if name == expandEventTool || knowledge.IsFolderTool(name) && !assistant {
		return s.logicalHistory().Tool(ctx, ToolCall{Name: name, Arguments: args, MachineID: machine, SessionID: session})
	}
	if slices.Contains(agentKnowledgeToolNames, name) {
		if assistant || !s.agentKnowledgeAllowed(ctx, machine, session) {
			return proto.TextResult("unknown tool "+name, true)
		}
		cfg := s.settings(ctx)
		background := cfg.Knowledge.BackgroundSearch()
		typed := (background || cfg.NotesEnabled()) && s.agentKnowledgeDestination(ctx, machine)
		var search knowledge.MemorySearch
		if s.workerMemoryEnabled(ctx) {
			search = s.agentMemorySearch(machine, session)
		}
		return s.knowledge.AgentKnowledgeCall(ctx, name, args, typed, background, search)
	}
	callerSpace, spaceKnown, binding := s.extensionSpaceCall(ctx, machine, session)
	// Attach the conversation's caller-space/guest policy to the dispatch context. The manager enforces it against
	// its own atomic offer resolution (extmgr/serve.go), so discovery and execution cannot diverge in a registry race.
	_, callerGuest, guestErr := s.guestOf(ctx, machine, session)
	if guestErr != nil || callerGuest || visitor != "" {
		spaceKnown = false // guests and visitors never take the owner's main-space or binding path
	}
	ctx = connector.WithSpaceToolCallScope(ctx, assistant, callerSpace, spaceKnown, callerGuest, session, connector.SpaceBinding(binding))
	extTool, extResult, extRefused := exttools.BeforeSpaceCall(ctx, s.ext, exttools.NewSpaceCall(assistant, callerSpace, spaceKnown, session, callerGuest, visitor != ""), name, binding)
	if extRefused {
		tooltelemetry.RecognizeTool(ctx, name)
		return extResult // NotOfferedResult is already an error result with the exact sentence
	}
	if s.ext != nil { // the connectors', Cua's, ego's: ctx is the node's call (its caller going away withdraws a card)
		if s.ext.ConnectorTool(name) || extTool || name == secondopinionadapt.Alias { // a connector or an extension mcp_tools call is told where it comes from (connector_context.go)
			cc := s.connectorCallContext(ctx, session)
			if assistant && machine != "" && session != "" && !s.isRoom(session) && guestErr == nil && !callerGuest && visitor == "" {
				if !s.isBackgroundSession(ctx, session) && (ctx.Value(asideCallerKey{}) == nil || connector.WorkspaceOperation(name) == "") {
					cc.ConversationID = session
					if gate, ok := s.ext.(interface{ NeedsCallerRoles() bool }); ok && gate.NeedsCallerRoles() {
						cc.CallerRoles = s.connectorCallerRoles(ctx, machine, session, origin, spaceKnown && callerSpace == "" && cc.Track == connectorMainTrack)
					}
				}
				ctx = connector.WithOwnerCaller(ctx)
			} else {
				ctx = connector.WithoutOwnerCaller(ctx)
			}
			ctx = connector.WithCallContext(ctx, cc)
		}
		if name == secondopinionadapt.Alias || name == secondopinionadapt.Tool {
			if !assistant {
				if _, _, ok := s.leaderTask(ctx, machine, session); !ok {
					return proto.TextResult("unknown tool "+name, true)
				}
			}
			return s.sessionReviews.scoped.Call(ctx, machine, session, args, assistant)
		}
		callerMachine := machine
		if delegated {
			callerMachine = s.canonical(machine)
		} else if name == "browser_fetch_download" {
			// The file belongs on the machine running this turn. Approval still belongs to the logical conversation.
			if caller, ok := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated); ok &&
				caller.Machine == machine && caller.Session == session && caller.Current() {
				callerMachine = caller.PhysicalMachine
			}
		}
		binding, extArgs := takeClubAgentBinding(name, args) // Persona's to-do arguments never reach the connector
		taint := exttools.TurnTaint(ctx, s.ext, name, s.autonomyEngine(), s.canonical(machine), session)
		if res, ok := s.ext.CallTool(ctx, callerMachine, session, name, extArgs, assistant); ok {
			tooltelemetry.RecognizeTool(ctx, name)
			taint()
			res = s.inboxVisibility().ToolResult(ctx, machine, session, origin, name, extArgs, res)
			if assistant && isClubAgentWrite(name) && s.ext.ConnectorTool(name) {
				return s.clubAgentTracked(context.WithoutCancel(ctx), session, name, extArgs, binding, res)
			}
			return res
		}
	}
	if !assistant && isAgentTool(name) {
		return s.agentTool(ctx, machine, session, name, args)
	}
	if !assistant && name == "task_spawn" {
		text, err := s.taskSpawn(ctx, machine, session, args)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(text, false)
	}
	if !assistant && name == "task_plan" { // only a task leader's agent has it (task_leader.go)
		return s.leaderTaskPlan(ctx, machine, session, args)
	}
	if !assistant && name == "task_review" {
		return s.leaderTaskReview(ctx, machine, session, args)
	}
	if name == assistantwire.ArtifactToolName {
		ctx = webpublishadapt.WithNodeOrigin(ctx, origin)
		if !assistant {
			if out, err, ran := s.runModuleTool(ctx, machine, session, name, args); ran {
				if err != nil {
					return proto.TextResult(err.Error(), true)
				}
				return proto.TextResult(out, false)
			}
			return proto.TextResult("unknown tool "+name, true)
		}
	}
	if inboxreconcile.IsReadTool(name) {
		if !s.inboxReadAllowed(ctx, machine, session, assistant) {
			return proto.TextResult("unknown tool "+name, true)
		}
		if assistant {
			return s.logicalHistory().Tool(ctx, ToolCall{Name: name, Arguments: args, MachineID: machine, SessionID: session})
		}
		if s.kernel != nil {
			if out, ok, err := s.kernel.RunTool(ctx, name, args); ok {
				tooltelemetry.RecognizeTool(ctx, name)
				if err != nil {
					return proto.TextResult(err.Error(), true)
				}
				return proto.TextResult(out, false)
			}
		}
		return proto.TextResult("unknown tool "+name, true)
	}
	if !assistant && isDispatchTool(name) {
		return s.dispatchTool(ctx, machine, session, name, args)
	}
	// Per-conversation tools (not in Tools; handlers enforce eligibility) and the assistant's own tools.
	if assistant && name == larkxdm.ReplyTool && ctx.Value(asideCallerKey{}) == nil {
		return larkxComponent(s).ReplyCallBySession(ctx, session, name, args)
	}
	if assistant && (name == channelroute.ReplyTool || name == spaceStateTool || name == spacereview.ToolName || name == inboxreconcile.ToolName || name == hometerm.ToolName || slices.Contains(healthToolNames, name) || name == ownerActionPrepareTool && mcpdedup.CodeWriteHash(ctx) != "" || s.isOwnTool(ctx, toolfold.SOTAAuthority(name))) {
		return s.logicalHistory().Tool(ctx, ToolCall{Name: name, Arguments: args, MachineID: machine, SessionID: session})
	}
	switch {
	case name == runtimeCLITool:
		return proto.TextResult("unknown tool "+name, true)
	case strings.HasPrefix(name, "phone_"):
		if s.phoneKept.Recognizes(name) {
			s.live.phone.Note(machine, session, time.Now())
			tooltelemetry.RecognizeTool(ctx, name)
		}
		var phoneNotifyTitle, phoneNotifyBody, phoneNotifySpace string
		var phoneNotifyDecision notifyGateDecision
		if name == "phone_notify" {
			if s.isPageRoutineConversation(ctx, machine, session) {
				return proto.TextResult("phone_notify is not available to a dashboard routine; update the dashboard with page patch and Persona handles alerts", true)
			}
			if s.meetingHooks().JustMeNow(machine, session) {
				// A Just me turn (meeting_justme.go): a phone on the table shows its notifications to the room. As notify_user's: nothing goes out, the text stays in the conversation, which the meeting page shows.
				return proto.TextResult(justMeNotice(s.lang(ctx)), false)
			}
			// Local phone notifications follow the same privacy, push_cap, and decision-rights rules as notify_user.
			title, body, pushLevel, ownerQuote, a, errMsg := phonetools.ParsePhoneNotifyArgs(args)
			if errMsg != "" {
				return proto.TextResult(errMsg, true)
			}
			space, _ := s.selfSpace(ctx, session)
			redacted := false
			if s.exitPolicy(ctx, title+"\n"+body, session, space).Redacts() && a != nil {
				title, body = s.redactedNotice(ctx, s.lang(ctx), space)
				a["title"], a["body"], redacted = title, body, true
			}
			phoneNotifyTitle, phoneNotifyBody, phoneNotifySpace = title, body, space
			allow, heldReason, decision := s.evaluatePhoneNotifyGate(ctx, machine, session, space, pushLevel, ownerQuote, time.Now())
			defer decision.Quote.Release() // the owner's request is given back unless the phone showed it
			if !allow {
				s.northStar().RecordNotify(ctx, machine, session, pushgrade.MissedHeld)
				s.recordNotification(ctx, notificationEntry{
					kind:       assistantwire.NotificationKindNotifyUser,
					source:     "phone_notify",
					title:      phoneNotifyTitle,
					body:       phoneNotifyBody,
					machineID:  machine,
					sessionID:  session,
					space:      phoneNotifySpace,
					held:       true,
					heldReason: heldReason,
				})
				return proto.TextResult(notifygate.HeldText(s.lang(ctx), heldReason), false)
			}
			phoneNotifyDecision = decision
			args = phonetools.StripPhoneNotifyGateFields(a, phoneNotifyDecision.Hush, redacted, args)
		}
		params := map[string]any{"name": name, "args": args}
		autoPhone, autoPhoneOK := s.tryAutonomousPhoneWrite(ctx, machine, session, name, args)
		if autoPhoneOK {
			params["autonomous"] = true
		}
		mcpwaitreport.Params(ctx, params)
		res, _, err := phonetools.CallPhone(ctx, s.appCall, name, params)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		if autoPhoneOK {
			s.autonomyEngine().RecordPhone(ctx, s.store(), autoPhone, res.IsError)
		}
		if name == "phone_notify" && !res.IsError {
			phoneNotifyDecision.Quote.Use(ctx)
			s.northStar().RecordNotify(ctx, machine, session, "")
			s.recordNotification(ctx, notificationEntry{
				kind:      assistantwire.NotificationKindNotifyUser,
				source:    "phone_notify",
				title:     phoneNotifyTitle,
				body:      phoneNotifyBody,
				machineID: machine,
				sessionID: session,
				space:     phoneNotifySpace,
			})
		}
		return phonetools.CreateResultWithSource(name, res)
	}
	return proto.TextResult("unknown tool "+name, true)
}

// mailAttachment answers a node's mail.attachment: the bytes of the attachment mail_save_attachment saves on that
// machine (node/mailattachment.go), for a caller that could call the tool through mcp.call: not a work machine, an
// assistant conversation only when it is one, a guest only when it was given the tool; then the extensions decide
// whether the mail connector offers it to that caller (extmgr MailAttachment).
func (s *Service) mailAttachment(ctx context.Context, machine string, req proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	// Not named "name": the i18n key check resolves constants by name across the package, and a constant called name would turn every "prefix."+name text wrapper into one whole key.
	const saveAttachmentTool = "mail_save_attachment"
	if _, err := s.toolVisibilityRefusal(ctx, machine, req.SessionID, saveAttachmentTool, req.Assistant); err != nil {
		return proto.MailAttachment{}, err
	}
	if req.Assistant && !s.assistantCaller(ctx, machine, req.SessionID) || s.visitor(ctx, machine, req.SessionID) != "" { // a visitor's: never the owner's mail
		return proto.MailAttachment{}, errors.New(i18n.T(s.lang(ctx), "assistant-privacy.assistant_denied"))
	}
	res, refused := s.guestRefuses(ctx, machine, req.SessionID, saveAttachmentTool, req.Guest)
	if !refused {
		res, refused = s.meetingRefuses(ctx, machine, req.SessionID, saveAttachmentTool, req.Assistant)
	}
	if refused {
		var why strings.Builder
		for _, c := range res.Content {
			why.WriteString(c.Text)
		}
		return proto.MailAttachment{}, errors.New(why.String())
	}
	if s.ext == nil {
		return proto.MailAttachment{}, errors.New("mail is not available")
	}
	return s.ext.MailAttachment(ctx, req)
}

// isOwnTool: name is one of the assistant's own tools.
func (s *Service) isOwnTool(ctx context.Context, name string) bool {
	return slices.ContainsFunc(s.Tools(ctx), func(tool proto.Tool) bool { return tool.Name == name })
}

// assistantLark returns proto.AssistantLark for machine (full config on default assistant machine; relay metadata elsewhere).
func (s *Service) assistantLark(ctx context.Context, machine string) (proto.AssistantLark, error) {
	var cfg proto.AssistantLark
	if s.ext != nil {
		var err error
		if cfg, err = s.ext.AssistantLark(ctx); err != nil {
			return cfg, err
		}
	}
	st := s.settings(ctx)
	hello := s.hello(ctx)
	cfg = cfg.WithApprovalSettings(s.commandGate.Policy(), outboundvoice.WireGateMode(outboundVoiceGateMode(s, ctx)), st.ApprovalInlinePreview, st.ApprovalInlinePreviewMaxChars).WithOutboundDocBriefMode(outboundcomposeadapt.WireComposeMode(outboundDocBriefMode(s, ctx))).WithAutoMemoryOff(hello.Assistant.AutoMemoryOff).WithPrimaryMemoryWriter(s.knowledge.MemoryRetainConfigured())
	var extraDirs func(context.Context) []string
	if s.knowledge != nil {
		extraDirs = s.knowledge.ExtraDirs
	}
	return s.commandGate.MachineProfile(ctx, cfg, s.sameMachine(machine, st.MachineID), extraDirs), nil
}

// assistantSummary is the text a gated command's card shows, as its plugin names what the ids are; false: none.
func (s *Service) assistantSummary(ctx context.Context, tool, summary string) (string, bool) {
	if tool == "" || s.ext == nil {
		return summary, false
	}
	return s.ext.AssistantSummary(ctx, tool, summary)
}

func localizedMCPTools(tools []proto.Tool, lang string) []proto.Tool {
	return prompts.LocalizeWireTools(tools, lang)
}

// A zero Service can enumerate its static tools without a configured hub.
func (s *Service) toolLanguage(ctx context.Context) string {
	if s.hub == nil {
		return ""
	}
	return string(s.lang(ctx))
}

// externalSources constructs the stateless externalsources component (#7891).
func (s *Service) externalSources() *externalsources.Component {
	return assembly.NewExternalSources(s, s, assembly.ExternalSourcesPorts{
		AuditFleetAutonomy: s.auditFleetAutonomy,
		CardWait:           func() time.Duration { return settingCardWait },
		Direction: func(ctx context.Context, id string) (name string, exists, loaded bool) {
			d, exists, loaded := s.directions().Snapshot(ctx, id)
			return d.Name, exists, loaded
		},
		DispatchScheduleGuard:         s.dispatchScheduleGuard,
		EnsureTodosLoaded:             s.ensureTodosLoaded,
		InternalFleetAutonomyCallerOK: s.internalFleetAutonomyCallerOK,
		IsGuest:                       s.isGuest,
		IsPageRoutineConversation:     s.isPageRoutineConversation,
		KnownSpace:                    s.knownSpace,
		SourceRequiresChosenSender:    s.requiresChosenSender,
		SavedLeaders:                  s.externalSourceLeaders,
		MainOn:                        s.externalSourceMainOn,
		OwnerTurnTexts: func(ctx context.Context, machine, session string) ([]string, bool) {
			return s.schedule().VerifiedOwnerTurnTexts(ctx, machine, session)
		},
		TodoTitle:        s.externalSourceTodoTitle,
		TodosChanged:     s.todosChanged,
		ToolsNamed:       s.externalSourceToolsNamed,
		TrackTitle:       s.externalSourceTrackTitle,
		WaitPreparedCard: s.waitPreparedCard,
		WatchesChanged:   s.broadcastWatchesChanged,
	}).WithSendFactNotifier(s.approvalDurable().NotifySentRow).
		WithLeaderCaller(s.externalSourceLeaderCaller)
}

func (s *Service) externalSourceLeaderCaller(ctx context.Context, machine, session string) bool {
	role, ok := s.toolVisibilityRole(ctx, machine, session)
	if !ok || role != assistantwire.ToolRoleLeader {
		return false
	}
	seat, _ := s.activeSupervisor(ctx, session)
	return !seat.IsSpace()
}

const (
	externalSourcesReadTool  = externalsources.ReadTool
	externalSourcesWriteTool = externalsources.WriteTool
	watchSourceTool          = externalsources.WatchTool
)

type (
	externalSourceStore = externalsources.SourceStore
	externalWatchStore  = externalsources.WatchStore
)

// externalSourceToolCaller says whether the external source tools serve this conversation
// (externalsources.Component.ToolCaller).
func (s *Service) externalSourceToolCaller(ctx context.Context, machine, session string) bool {
	return s.externalSources().ToolCaller(ctx, machine, session)
}

// externalSourceTools are the external source tools this conversation gets (externalsources.Component.SourceTools).
func (s *Service) externalSourceTools(ctx context.Context, machine, session string) []proto.Tool {
	return s.externalSources().SourceTools(ctx, machine, session)
}

// externalWatchTools are the watch_source tool, when this conversation gets it (externalsources.Component.WatchTools).
func (s *Service) externalWatchTools(ctx context.Context, machine, session string) []proto.Tool {
	return s.externalSources().WatchTools(ctx, machine, session)
}

// externalDirectionExists says whether direction id exists (externalsources.Component.DirectionExists).
func (s *Service) externalDirectionExists(ctx context.Context, id assistantwire.ExternalTargetID) (bool, error) {
	return s.externalSources().DirectionExists(ctx, id)
}

// broadcastWatchesChanged tells the apps that the watch rules changed.
func (s *Service) broadcastWatchesChanged(ctx context.Context) {
	s.broadcastEvent(ctx, assistantwire.ExternalWatchesChangedEvent{Type: assistantwire.EventExternalWatchesChanged})
}

// externalSourceLeaders are the saved settings' Leaders, read through the task-workspace projection that already
// counts them.
func (s *Service) externalSourceLeaders(ctx context.Context) ([]string, bool) {
	saved, ok := s.savedSettings(ctx)
	if !ok {
		return nil, false
	}
	_, leaders := saved.hasTaskWorkspaceSettings()
	return leaders, true
}

// externalSourceMainOn compares with the saved settings' Main and the machine their route runs it on.
func (s *Service) externalSourceMainOn(ctx context.Context, machine string, session string) bool {
	saved, ok := s.savedSettings(ctx)
	return ok && saved.Main == session && s.sameMachine(machine, s.effective(ctx, saved).mainRouteMachine())
}

// externalSourceTodoTitle is the title of the to-do as it is now (Service.todoNow).
func (s *Service) externalSourceTodoTitle(id string) (string, bool) {
	t, ok := s.todoNow(id)
	return t.Title, ok
}

// externalSourceToolsNamed are the tools as prompts/mcp has them (toolsNamed), localized in the tool language.
func (s *Service) externalSourceToolsNamed(ctx context.Context, names ...string) []proto.Tool {
	return localizedMCPTools(toolsNamed(names), s.toolLanguage(ctx))
}

// externalSourceTrackTitle is the registered track's title (Service.trackEntryOf).
func (s *Service) externalSourceTrackTitle(ctx context.Context, slug string) (string, bool) {
	entry, ok := s.trackEntryOf(ctx, slug)
	return entry.Title, ok
}

func (s *Service) todoBoundaryConstraints(todoID string, confirmed *PlanTask) *proto.BoundaryConstraints {
	var cBC, bBC *proto.BoundaryConstraints
	if confirmed != nil {
		cBC = confirmed.BoundaryConstraints
	}
	if brief, ok := s.tbriefs.OfTodo(s, todoID); todoID != "" && ok {
		bBC = brief.BoundaryConstraints
	}
	return gates.ResolveSessionBoundary(cBC, bBC)
}

func (s *Service) requireNodeBoundary(m Device, bc *proto.BoundaryConstraints) error {
	if !bc.Active() {
		return nil
	}
	return gates.CheckNodeBoundarySupport(m.ID, m.Name, s.supportsBoundaryConstraints(m))
}

func (s *Service) enforceStartBoundarySupport(ctx context.Context, mid string, r *assistantwire.ResolvedLaunchWire, params map[string]any) error {
	bc := proto.MergeBoundaryConstraints(r.BoundaryConstraints, gates.BoundaryConstraintsFromParams(params))
	if !bc.Active() {
		return nil
	}
	m, ok := s.machineByName(ctx, mid)
	if !ok {
		m = Device{ID: mid}
	}
	if err := s.requireNodeBoundary(m, bc); err != nil {
		return err
	}
	r.BoundaryConstraints, params[proto.ParamBoundaryConstraints] = bc, bc
	return nil
}

func (s *Service) sessionBoundaryConstraints(ctx context.Context, machine, session string) *proto.BoundaryConstraints {
	bc, _ := s.sessionBoundaryContext(ctx, machine, session)
	return bc
}

func (s *Service) sessionBoundaryContext(ctx context.Context, machine, session string) (*proto.BoundaryConstraints, string) {
	var launchBC *proto.BoundaryConstraints
	todoID, cwd := "", ""
	if r, ok := s.resolvedLaunchFor(ctx, machine, session); ok {
		launchBC, todoID, cwd = r.BoundaryConstraints, r.Todo, r.Workdir
	}
	if sess, ok := s.nodeSession(machine, session); cwd == "" && ok {
		cwd = sess.Cwd
	}
	if t, ok := s.taskOfAny(ctx, machine, session); todoID == "" && ok {
		todoID = t.ID
	}
	if cwd == "" {
		cwd = s.callerCwd(ctx, machine, session)
	}
	return proto.MergeBoundaryConstraints(launchBC, s.todoBoundaryConstraints(todoID, nil)), cwd
}

func (s *Service) boundaryConstraintRefusal(ctx context.Context, machine, session, name string, args json.RawMessage) (proto.ToolResult, bool) {
	var isConn, known, readOnly bool
	if s.ext != nil {
		isConn = s.ext.ConnectorTool(name)
		known, readOnly = s.ext.ToolAccess(name)
	}
	m, _ := s.fleetMachineByID(machine, false)
	bc, cwd := s.sessionBoundaryContext(ctx, machine, session)
	if reason, refused := gates.RefuseHubTool(bc, m.Home, cwd, name, args, isConn, known, readOnly); refused {
		return proto.TextResult(reason, true), true
	}
	return proto.ToolResult{}, false
}
