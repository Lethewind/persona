package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/agentswitch"
	"github.com/nwverse/persona/server/internal/assistant/limitwait"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/actionbatchhost"
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/askvalidation"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/checkpointfork"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/duphints"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/mcpwaitreport"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/outboundscan"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistant/spacereview"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/recovery"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistant/toolnodewait"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

// Tools only the assistant (the "Chat" tab's headless Claude) gets: asking on the phone (headless claude has no
// AskUserQuestion), pushing, waking itself up later, its conversations, the tasks it hands out, the coding agents the
// hub already tracks, the knowledge base, the inbox's drafts, Feishu's /agent replies and Persona's own settings.
// The hub lists them with its own and sends their calls here (Handler.Tool). Those on the hub's knowledge base,
// interaction queue and inbox call those apps' data methods (tools_apps.go); one that is still an app's to run goes to
// that app (AppTool).

// archguard freezes toolNames. New tools belong in a module's mcp_tools
// or an extension's contributes.mcp_tools (docs/architecture/core-and-modules.md "Slots"). The packages that answer
// their own tools name them too: assembly.ToolNames is the whole list.
var toolNames = []string{"resource_status", "ask_user", "ask_user_withdraw", "notify_user", "supervision_finish",
	"list_places", "save_place", "agents_list", "agent_read", "agent_send", "agent_modes", "agent_switch", "agents_switch", "agent_interrupt", "agent_start", "agent_supervise", "agent_transfer", "agent_archive", "agent_unarchive", "agent_autoname", "agent_autoname_receipt", "interaction_answer", "ask_escalate", "inbox_suggest", "inbox_draft",
	"inbox_folders", "inbox_move", "inbox_post", "inbox_replay", "message_send", "kb_search", "kb_list", "kb_get", "kb_update", "persona_settings", "secret_run", "skill_import",
	"conversations_list", "conversations_switch", "conversation_read", "conversation_rename", "conversation_archive", "conversation_unarchive",
	"conversation_tags_set", source.ToolName,
	"conversation_new", "conversation_send", "task_plan", "task_plan_withdraw", "task_review", "task_scope", "task_decided", "task_start_screen", "task_start_keys", "task_retry",
	"todo_workspace", "todo_repositories_get", "todo_repositories_set", "todo_repository_links_set", "todo_repository_links_add", "todo_list", "todo_get", "todo_create", "todo_update", "todo_complete", "todo_reopen", "todo_delete", "concern_report",
	"direction_name", "leader_progress", "decision_record", "decisions_query", "rulebook_read"}

// Tools are the assistant's tools (assistant.tools).
func (s *Service) Tools(ctx context.Context) []proto.Tool {
	var cfg Settings
	if s.storeFn.Load() != nil {
		cfg = s.settings(ctx)
	}
	tools := prompts.WireAssistantTools(assembly.ToolNames(toolNames), prompts.AssistantWireToolOptions{
		Lang: s.toolLanguage(ctx), CollaborationRoles: cfg.Features.On(featurechannel.FeatureCollaborationRoles()),
		WorkspaceFork: cfg.Features.On(featurechannel.FeatureWorkspaceCheckpointRewind()), ExecutionPools: s.poolsOn(),
		CoveredByTask: cfg.Features.On(featurechannel.FeatureCoveredByTask()), ActiveMemoryRecall: memrecall.ActiveRecallEnabled(os.Getenv),
	})
	if s.knowledge.MemoryRetainConfigured() {
		tools = append(tools, toolsNamed([]string{"memory_remember"})...)
	}
	tools = append(tools, toolsNamed(actionbatchhost.Tools())...)
	// The owner controls reserve their names independently of the running importer.
	tools = append(tools, toolsNamed(knowledgeuihost.Tools(s.moduleSwitch))...)
	// A bare Service has no settings store and is used by registry tests. With no
	// store the opt-in is false; do not call the nil store function just to hide it.
	if ownerReplyApprovalOn(cfg) {
		tools = append(tools, toolsNamed([]string{ownerActionPrepareTool})...)
	}
	tools = append(tools, toolsNamed([]string{"todo_split", "todo_merge", "todo_external_run", "todo_evidence_add", "bgjob_register", "bgjob_update", "bgjob_status", "bgjob_ack", "kb_graph", "kb_relations", "direction_get"})...)
	tools = append(tools, toolsNamed(toolfold.TaskKernelToolNames)...)
	if s.urgentcall().On(ctx) {
		tools = append(tools, toolsNamed([]string{"urgent_call"})...)
	}
	tools = append(tools, s.moduleTools(ctx)...)
	return localizedMCPTools(append(tools, s.knowledge.FolderTools(ctx)...), s.toolLanguage(ctx))
}

// toolsNamed are the MCP tools of these names, as prompts/mcp has them.
func toolsNamed(names []string) []proto.Tool {
	return prompts.WireTools(names, false)
}

// Tool runs one of the assistant's MCP tools for the conversation call.SessionID on machine call.MachineID.
func (s *Service) tool(ctx context.Context, call ToolCall) (ret proto.ToolResult) {
	if err := s.conversationAvailable(ctx, call.MachineID, call.SessionID); err != nil {
		return proto.TextResult(err.Error(), true)
	}

	if parent, aside, err := s.asideAuthority(ctx, call.MachineID, call.SessionID, ""); err != nil {
		return proto.TextResult(i18n.Localize(err, s.lang(ctx)), true)
	} else if aside {
		ctx = asideSourceContext(ctx, call.SessionID, parent, call.Name, call.Arguments)
		call.SessionID = parent
		return s.logicalHistory().Tool(ctx, call)
	}
	call.Name = compat.MCPToolIdentity(call.Name)
	scene, err := s.toolVisibilityRefusal(ctx, call.MachineID, call.SessionID, call.Name, true)
	if err != nil {
		return proto.TextResult(i18n.Localize(err, s.lang(ctx)), true)
	}
	ctx, record := s.fleet.telemetry.BeginTool(ctx, scene, call.Name)
	defer func() { record(ret) }()
	call.Name, call.Arguments, err = toolfold.AdaptSOTACallWithRoles(call.Name, call.Arguments, s.collaborationRolesEnabled(ctx))
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	if err := s.guardRefusal(ctx, call.MachineID, call.SessionID, call.Name); err != nil {
		return proto.TextResult(err.Error(), true)
	}
	if res, refused := s.inboxModelRefusal(ctx, call.MachineID, call.SessionID, "", call.Name); refused {
		return res
	}
	args := call.Arguments
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if res, refused := s.inboxVisibility().ToolRefusal(ctx, call.MachineID, call.SessionID, "", call.Name, args); refused {
		return res
	}
	if res, refused := s.meetingRefuses(ctx, call.MachineID, call.SessionID, call.Name, true); refused {
		return res // a meeting's batch started this turn: only reading tools (meeting_turns.go)
	}
	switch call.Name {
	case "resource_status", "resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel":
		return s.resourceTool(ctx, call.MachineID, call.SessionID, call.Name, args)
	case "persona_settings":
		return s.toolPersonaSettings(ctx, call, args) // settings_tool.go
	case exttools.DiscoverTool:
		if !s.ownerTurnCaller(ctx, call.MachineID, call.SessionID) {
			return exttools.NotOfferedResult(call.Name)
		}
		reader, _ := s.ext.(exttools.TaskOfferReader)
		return exttools.Discover(i18n.With(ctx, s.lang(ctx)), reader, args)
	case externalSourcesReadTool, externalSourcesWriteTool:
		return s.externalSources().RunSourceTool(ctx, call, args)
	case watchSourceTool:
		no, known := s.notOwnerSession(ctx, call.MachineID, call.SessionID)
		if !known {
			return proto.TextResult(i18n.Localize(i18n.Err("assistant-aside.source_unverified"), s.lang(ctx)), true)
		}
		return s.externalSources().RunWatchTool(requestrole.WithNotOwner(ctx, no), call, args)
	case "task_plan", "agent_start", "conversation_new":
		// The optional dispatch policy is checked first: it can refuse a model's call where the task-agent refusal
		// below still lets a scheduled conversation through. The hub's own starts (an inbox hand-off) come through
		// runTool and never reach Tool, so they are not limited here.
		if err := s.dispatchToolGuard(ctx, call.MachineID, call.SessionID, call.Name); err != nil {
			return proto.TextResult(err.Error(), true)
		}
	}
	switch call.Name {
	case "task_plan", "agent_start":
		// A task's agent does the work itself (supervise_leader.go); the hub's own starts (an inbox hand-off) are not
		// a model's call and come through runTool.
		if err := s.workerRefusal(ctx, call.MachineID, call.SessionID); err != nil {
			return proto.TextResult(err.Error(), true)
		}
	}
	// A model's call says which conversation asked (task_brief.go callerOrigin), and its cards follow the message its turn
	// answers; the hub's own runTool calls do neither.
	ctx = kbtools.WithMemoryPersonal(s.schedule().WithTurnAnchor(withToolCaller(ctx, call.MachineID, call.SessionID), call.MachineID, call.SessionID), s.canReadPersonalMemory(ctx, call.MachineID, call.SessionID))
	outward := s.outwardReader(ctx, call.MachineID, call.SessionID)
	if outward {
		ctx = requestrole.WithVisitor(withOutwardReader(ctx), s.visitor(ctx, call.MachineID, call.SessionID)) // and a visitor's, whose tree
	}
	res, err := s.runWithBackgroundProgress(ctx, call, func() (string, error) {
		return s.runTool(ctx, call.MachineID, call.SessionID, call.Name, args)
	})
	if err != nil {
		return toolschema.Failure(err, outwardText(outward, err.Error()))
	}
	// A conversation that writes to other people never reads the private parts of a profile, whichever tool would
	// give them (guest.go).
	result := proto.TextResult(outwardText(outward, res), false)
	// #18709: while a verified owner correction sits in this conversation's relay queue, tell the model in a
	// separate second text block to close out/yield the turn before more irreversible external writes. The first
	// block's JSON is untouched; with nothing new to announce the result is returned unchanged.
	return appendOwnerWaitingNotice(result, call.SessionID, s)
}

// Capture the round before dispatch. The tool runs unlocked and can outlive its turn.
func (s *Service) runWithBackgroundProgress(ctx context.Context, call ToolCall, run func() (string, error)) (string, error) {
	if !supervisepure.IsBackgroundProgressTool(call.Name) || !s.isBackgroundCallerOn(ctx, call.MachineID, call.SessionID) {
		return run()
	}
	ref := s.background.RoundRef()
	res, err := run()
	if err == nil && supervisepure.BackgroundToolProgress(call.Name, res) {
		s.noteBackgroundToolProgress(ctx, ref, call)
		if call.Name == "interaction_answer" && supervisepure.IsSilentFinishReceipt(res) {
			s.background.Progress(ref, "supervision_finish", "")
		}
	}
	return res, err
}

// appTool runs a tool that is app's (app.call app.tool).
func (s *Service) appTool(ctx context.Context, app string, call ToolCall, args json.RawMessage) proto.ToolResult {
	var res proto.ToolResult
	params := map[string]any{"name": call.Name, "arguments": args, "machine_id": call.MachineID,
		"session_id": call.SessionID}
	mcpwaitreport.Params(ctx, params)
	if err := s.appCall(ctx, app, AppTool, params, &res); err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return res
}

func (s *Service) runTool(ctx context.Context, machine, self, name string, args json.RawMessage) (res string, err error) {
	defer func() { s.tasks.sendFailures.ObserveToolCall(self, name, args, res, err, time.Now()) }()
	defer func() { res = s.directionIdleReceiptHint(ctx, self, name, args, res, err) }() // #33595 A
	if slices.Contains(healthToolNames, name) && s.agentCallerSpace(ctx, machine, self) != SpaceHealth {
		return "", errors.New(name + " is only available in a known Health conversation")
	}
	// What is said in a space stays there (docs/assistant/health.md "How directories and memory are isolated"): a space
	// whose policy says so writes nothing to the knowledge base, nor changes or starts what is imported into it
	// (kb_history_status only reads).
	if name == "memory_remember" && !s.knowledge.MemoryRetainConfigured() {
		return "", errors.New("memory writer unavailable")
	}
	historyControl := slices.Contains(knowledgeuihost.Tools(s.moduleSwitch), name)
	if name == "kb_update" || name == "memory_remember" || name == "kb_relations" || historyControl && name != "kb_history_status" {
		if err := s.borrow().KBWrite(ctx, self); err != nil { // a turn that holds a private space's borrow (#29609)
			return "", err
		}
		if space, _ := s.selfSpace(ctx, self); s.trackPolicy(ctx, space).DeniesKBWrite() {
			return "", sceneuse.FormatKBWriteDeny(space, s.trackUse(ctx, space))
		}
	}
	// The NoKBWrite guard above still refuses the three writes first.
	if historyControl {
		var opening proto.Item
		if (name == "kb_history_plan" || name == "kb_history_resume") && s.verifiedOwnerRequestTurn(ctx, machine, self, &opening) {
			ctx = context.WithValue(ctx, knowledgeuihost.ReviewTurn{}, knowledgeuihost.NewReviewTurn(machine, self, cmp.Or(opening.ClientMsgID, opening.ID), opening.Seq))
		}
		return s.knowledge.HistoryTool(ctx, name, args)
	}
	if requestrole.MarksNotOwner(name) { // what a conversation not the owner's asks of these is not the owner's either
		notOwner, known := s.notOwnerSession(ctx, machine, self)
		if !known && name != "kb_update" && name != "kb_get" && name != "direction_get" { // These tools enforce non-owner limits themselves.
			return "", i18n.Err("assistant-aside.source_unverified")
		}
		ctx = requestrole.WithNotOwner(ctx, notOwner || !known)
	}
	switch name {
	case checkpointfork.ToolName:
		return s.backgroundComponents.checkpointFork.Tool(ctx, machine, self, args)
	case "decision_record", "decisions_query":
		return s.toolEntries(ctx, machine, self, name, args)
	case spacereview.ToolName: // an isolated space's conversations only, opt-in (spacereview)
		return spacereview.New(secondOpinionHost{s: s}).Call(ctx, machine, self, args)
	case spaceStateTool: // a space track's conversations only (track_space_md.go)
		return s.toolSpaceStateUpdate(ctx, machine, self, args)
	case "health_intake", "health_strength":
		return s.healthTell().Tool(ctx, healthhost.ToolCall{Name: name, Machine: machine, Session: self, Args: args})
	case "supervision_finish":
		return s.toolSupervisionFinish(ctx, self, args)
	case "ask_user":
		return s.toolAskUser(ctx, machine, self, args)
	case "ask_user_withdraw":
		return s.toolAskUserWithdraw(ctx, machine, self, args)
	case actionbatch.Tool:
		if s.isInboxOrigin(ctx, machine, self, false) {
			return "", errors.New("Inbox cannot propose external sends")
		}
		return s.fleet.batchDelivery.Propose(ctx, s.lang(ctx), machine, self, args, s.devs, s.nodeCall, s.waitInteraction)
	case ownerActionPrepareTool:
		return s.toolOwnerActionPrepare(ctx, machine, self, args)
	case "task_plan":
		return s.toolTaskPlanFrom(ctx, machine, self, args)
	case "task_plan_withdraw":
		return s.toolTaskPlanWithdraw(ctx, self, args) // tasks_start.go
	case "task_start_screen": // a failed start's kept tab (start_remedy.go)
		return s.toolTaskStartScreen(ctx, self, args)
	case "task_start_keys":
		return s.toolTaskStartKeys(ctx, self, args)
	case "task_retry":
		if s.isBackgroundSession(ctx, self) && !s.isBackgroundCallerOn(ctx, machine, self) {
			return "", errors.New("unverified background reviewer")
		}
		return s.toolTaskRetry(ctx, self, args)
	case "task_scope":
		return s.toolTaskScope(ctx, machine, self, args) // task_brief_scope.go
	case "task_decided":
		return s.toolTaskDecided(ctx, machine, self, args) // task_decided.go
	case "task_review":
		var outcome todobook.ReviewOutcome
		res, err := s.toolTaskReview(ctx, self, args, &outcome)
		if err != nil {
			return res, err
		}
		quiet, promote := outcome.Visibility(ctx, s.quietInternalAcceptedReview)
		if quiet {
			message := res + ` This internal accepted conclusion stays in Background activity. Finish this supervision wake-up with supervision_finish visibility="silent".`
			body, marshalErr := json.Marshal(map[string]any{"background": true, "message": message})
			return string(body), marshalErr
		}
		if promote {
			err = s.promoteSupervision(self)
		}
		return res, err
	case "todo_workspace":
		return s.toolTodoWorkspace(ctx, machine, self, args)
	case "todo_evidence_add":
		return s.toolTodoEvidenceAdd(ctx, self, args)
	case "todo_repository_links_add":
		return s.toolTodoRepositoryLinksAdd(ctx, machine, self, name, args)
	case "todo_repositories_get", "todo_repositories_set", "todo_repository_links_set":
		return s.toolTodoRepositories(ctx, machine, self, name, args)
	case "todo_list", "todo_get", "todo_create", "todo_update", "todo_complete", "todo_reopen", "todo_delete", "todo_split", "todo_merge", "todo_external_run":
		return s.toolTodo(ctx, machine, self, name, args) // todo_tools.go
	case "direction_name":
		return s.toolDirectionName(ctx, self, args) // direction_progress.go
	case "leader_progress":
		return s.toolLeaderProgress(ctx, self, args)
	case "concern_report":
		return s.toolConcernReport(ctx, machine, self, args) // concerns.go
	case knowledge.FolderSearchTool, knowledge.FolderReadTool:
		_, guest, err := s.guestOf(ctx, machine, self)
		if err != nil || guest || isOutwardReader(ctx) {
			return "", errors.New("remote knowledge folders are only available in private sessions")
		}
		return s.knowledge.FolderTool(ctx, name, args)
	case "direction_get", "kb_search", "kb_list", "kb_get", "kb_update", "memory_remember", "kb_graph", "kb_relations":
		space, spaceKnown := s.selfSpace(ctx, self)
		_, guest, guestErr := s.guestOf(ctx, machine, self)
		policy := s.trackPolicy(ctx, space)
		if guest && guestErr == nil && name == "kb_search" {
			ctx = kbtools.WithGuestMemory(ctx, self)
		} else if name == "memory_remember" && spaceKnown && space == "" && guestErr == nil && !guest && s.isMain(ctx, self) && s.canReadPersonalMemory(ctx, machine, self) {
			ctx = kbtools.WithGlobalRuleCheck(ctx, s.rulebooks().ApprovedGlobalRule)
		} else if (name == "kb_search" || name == "memory_remember") && !guest && guestErr == nil && !s.isMain(ctx, self) && memoryapp.SceneConfigured(s.memoryExtension) && s.isLeader(ctx, self) {
			project, _ := s.leaderBoundProject(ctx, self)
			ctx = kbtools.WithMemoryProject(ctx, project)
		}
		ctx = kbrel.WithCaller(ctx, kbrel.Caller{Space: space, Known: spaceKnown && guestErr == nil, Guest: guest || guestErr != nil, NoKBWrite: policy.DeniesKBWrite(),
			SpaceDenyMainRead: func(target string) bool { return s.trackPolicy(ctx, target).DeniesMainRead() }})
		if name == "direction_get" {
			return s.toolDirectionGet(ctx, self, args, kbtools.CanReadProjectWorkspaces(ctx))
		}
		// What kb_update writes is checked for plaintext credentials and track kb_write rules; known sensitive topic
		// categories are allowed and returned so kb_update marks the stored entry for use-side gating. On tagging
		// timeout or failure, mark info unknown so EvaluateKBWrite fails closed rather than storing untagged text.
		ctx = kbtools.WithWriteInspect(ctx, func(text string) ([]string, error) {
			cats, known, tagErr := infoTagOf(s).KBWriteTag(ctx, text, self, space, s.infoTagExitBudget(ctx), !s.noInfoTag)
			info := infoUse{Categories: cats, Known: known, SourceTrack: space, Rules: s.trackRules(ctx, space)}
			return sceneuse.EvaluateKBWrite(usageTables, info, outboundscan.CredentialKinds(text), tagErr)
		})
		return s.toolKB(ctx, name, args)
	case "interaction_answer":
		return supervisepure.RunWithSilentFinish(args, func() (string, error) { return s.toolInteractionAnswer(ctx, self, args) }, func(f json.RawMessage) (string, error) { return s.toolSupervisionFinish(ctx, self, f) })
	case "ask_escalate":
		return s.toolAskEscalate(ctx, self, args) // ask_route.go
	case "secret_run":
		return s.toolSecretRun(ctx, machine, self, args) // secret_run.go
	case "inbox_draft":
		return s.toolInboxDraft(ctx, self, args)
	case "inbox_suggest":
		return s.toolInboxSuggest(ctx, self, args)
	case "inbox_folders":
		return s.toolInboxFolders(ctx, args) // inbox_folders.go
	case "inbox_move":
		return s.toolInboxMove(ctx, args)
	case "inbox_post":
		if s.isPageRoutineConversation(ctx, machine, self) {
			return "", errors.New("inbox_post is not available to a dashboard routine; update the dashboard with page patch instead")
		}
		return s.toolInboxPost(ctx, machine, self, args) // inbox_post.go
	case "inbox_replay":
		return s.toolInboxReplay(ctx, args)
	case "message_send":
		return s.toolMessageSend(ctx, machine, self, args)
	case "notify_user":
		if s.isPageRoutineConversation(ctx, machine, self) {
			return "", errors.New("notify_user is not available to a dashboard routine; update the dashboard with page patch and Persona handles alerts")
		}
		a, err := pushgrade.ParseArgs(args)
		if err != nil {
			return "", err
		}
		if s.meetingHooks().JustMeNow(machine, self) {
			// A Just me turn (meeting_justme.go): no push and no copy anywhere; the text stays in the conversation,
			// which the meeting page shows.
			return justMeNotice(s.lang(ctx)), nil
		}
		// The lock screen and the channels hear there is news, not what it is (info_use.go): decided once, for the push and
		// its copies alike.
		space, spaceKnown := s.selfSpace(ctx, self)
		if !spaceKnown && self != "" {
			seat, _ := s.activeSupervisor(ctx, self)
			spaceKnown = s.isMain(ctx, self) || seat.IsDirection()
		}
		if s.exitPolicy(ctx, a.Title+"\n"+a.Body, self, space).Redacts() {
			a.Title, a.Body = s.redactedNotice(ctx, s.lang(ctx), space)
		}
		if s.autopullQuietTurnActive(machine, self) {
			// Code-level quiet-hours suppression for internal autopull wakes: notify_user is never a
			// native P0 owner-approval card, so suppress both phone pushes and chat channel copies
			// without promoting the supervision turn.
			notifID := "ntf_" + randomHex(8)
			s.logf("assistant: notify_user suppressed during quiet-hours autopull turn (%s/%s)", machine, short(self))
			s.recordNotification(ctx, notificationEntry{
				id:                   notifID,
				pushLevel:            a.PushLevel,
				kind:                 assistantwire.NotificationKindNotifyUser,
				source:               cardNotifyUser,
				title:                a.Title,
				body:                 a.Body,
				machineID:            machine,
				sessionID:            self,
				space:                space,
				spaceKnown:           spaceKnown,
				held:                 true,
				heldReason:           autopullQuietHeldReason,
				deliverySuppressWake: true,
			})
			return "Quiet hours are active for this internal autopull turn: non-P0 notifications are suppressed and nothing was sent to the user or chat channels. Finish silently with supervision_finish(visibility=\"silent\", ...) or use a native approval card only if an owner decision is required.", nil
		}
		// An explicit call replaces the turn-end push; its track still caps the urgency, and the gate's level
		// (including a downgraded unverified P0) is what reaches the hub.
		decision := s.classifyNotifyAlert(ctx, machine, self, a.PushLevel, a.OwnerQuote, cardNotifyUser, time.Now())
		defer decision.Quote.Release() // the owner's request is given back unless the push went out
		notifID := "ntf_" + randomHex(8)
		suppressWake := s.inDeliveryFollowupTurn(self)
		res, err := s.pushResult(withCard(ctx, decision.CardSource), Notification{ID: notifID, Subtitle: "Persona", DeviceID: machine, SessionID: self, Title: a.Title, Body: a.Body,
			Asked: true, Level: decision.CappedLevel, RelatedKey: clip(strings.TrimSpace(a.RelatedKey), 200), Track: space, GateClass: decision.GateClass,
			ScheduledBriefing: decision.ScheduledBriefing, UnverifiedP0: decision.UnverifiedP0})
		if res.Held && decision.HeldReason != "" &&
			(res.Reason == assistantwire.PushHeldDecisionGate ||
				decision.HeldReason == assistantwire.PushHeldDecisionGateQuoteUnverified ||
				decision.HeldReason == assistantwire.PushHeldDecisionGateQuoteUsed) {
			res.Reason = decision.HeldReason
		}
		// Account even when the request or the later promotion fails; on success let channel copies finish first.
		entry := notificationEntry{id: notifID, pushLevel: decision.CappedLevel, kind: assistantwire.NotificationKindNotifyUser, source: decision.CardSource,
			title: a.Title, body: a.Body, machineID: machine, sessionID: self, space: space, spaceKnown: spaceKnown,
			held: res.Held, heldReason: res.Reason, deliverySuppressWake: suppressWake}
		missed := pushgrade.Missed(res)
		if err != nil {
			entry.deliveryFailed, entry.deliveryReason, entry.deliverySuppressWake = true, err.Error(), true
			missed = pushgrade.MissedRequestFailed
		}
		defer func() {
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			s.northStar().RecordNotify(recordCtx, machine, self, missed)
			s.recordNotification(recordCtx, entry)
		}()
		if err != nil {
			return "", err
		}
		// Held or dropped notices neither promote the supervision turn nor send a channel copy.
		var copies *pushgrade.CopyReport
		if pushgrade.SuppressesCopies(res) {
			s.logf("assistant: notify_user suppressed (%s): no copy to the chat channels", res.Reason)
		} else {
			decision.Quote.Use(ctx) // it went out; a held, muted or dropped one did not
			if err := s.promoteSupervision(self); err != nil {
				return "", err
			}
			copies = s.channelsCopiedFor(notifID, machine, self, a.Title, a.Body)
		}
		return pushgrade.AnswerText(s.lang(ctx), res, copies.Answer()), nil
	case channelroute.ReplyTool:
		return s.toolChannelReply(ctx, machine, self, args)
	case "conversations_list":
		return s.toolConversationsList(ctx, self, args)
	case "conversation_read":
		return s.toolConversationRead(ctx, self, args)
	case expandEventTool:
		if verified, _ := ctx.Value(verifiedEventCallerKey{}).(bool); !verified {
			return "", errors.New("expand_event requires a verified conversation")
		}
		return s.toolExpandEvent(ctx, machine, self, args)
	case "conversation_rename":
		return s.toolConversationRename(ctx, self, args)
	case "conversation_archive", "conversation_unarchive":
		return s.toolConversationArchive(ctx, self, args, name == "conversation_archive")
	case "conversation_tags_set":
		return s.toolConversationTagsSet(ctx, self, args)
	case "conversation_new":
		return s.toolConversationNew(ctx, self, args)
	case "conversation_send":
		return s.toolConversationSend(ctx, self, args)
	case "agents_list":
		var a struct {
			State    string `json:"state"`
			Machine  string `json:"machine"`
			Query    string `json:"query"`
			Scope    string `json:"scope"`
			Limit    int    `json:"limit"`
			Offset   int    `json:"offset"`
			MaxBytes int    `json:"max_bytes"`
		}
		_ = json.Unmarshal(args, &a)
		return s.describeAgentsPage(ctx, machine, self, a.State, a.Machine, a.Query, a.Scope, a.Limit, a.Offset, a.MaxBytes), nil
	case "agent_read":
		var a struct {
			Machine   string `json:"machine"`
			SessionID string `json:"session_id"`
			Turns     int    `json:"turns"`
			transcriptReadOptions
		}
		if err := reqbody.DecodeAgentReadArgs(args, &a); err != nil {
			return "", err
		}
		return s.toolAgentReadFor(ctx, machine, self, a.Machine, a.SessionID, a.Turns, a.transcriptReadOptions)
	case "agent_send":
		wait, waitErr := agentwait.WaitDuration(args)
		if waitErr != nil {
			return "", waitErr
		}
		var a struct {
			CommunicationScope *standing.MessageAuthorization `json:"communication_scope"`
			assistantwire.AgentSendInput
			ReplyWake json.RawMessage     `json:"reply_wake"`
			Message   json.RawMessage     `json:"message"`
			RawTask   json.RawMessage     `json:"task"`
			Task      *sendTask           `json:"-"`
			Handoff   *taskHandoffRequest `json:"handoff"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", fmt.Errorf("arguments: %w", err)
		}
		replyWakeOmitted := agentwait.ReplyWakeOmitted(a.ReplyWake)
		replyWake, err := agentwait.ParseReplyWake(a.ReplyWake)
		if err != nil {
			return "", err
		}
		if err := agentwait.NormalizeSend(&a.AgentSendInput, a.Message, a.CommunicationScope != nil); err != nil {
			return "", err
		}
		a.Task = givenTask(a.RawTask)
		markUnchanged := s.todos.marks.Unchanged(strings.TrimSpace(string(a.ResumeTodoID)))
		var review resumeReview
		if a.Resume && self != "" && s.ensureTodosLoaded(ctx) == nil {
			review = beginResumeReview(self)
		}
		am, c, err := s.findAgentFor(ctx, machine, self, a.Machine, string(a.SessionID), custody.ActionSend())
		if err != nil {
			return "", err
		}
		if c.Assistant && a.CommunicationScope != nil {
			return "", errors.New("communication grants bind coding Agents only")
		}
		if a.CommunicationScope != nil {
			if machine != s.settings(ctx).MachineID || self != s.settings(ctx).Main || self == "" {
				return "", errors.New("only the main conversation may request communication authorization")
			}
			d := a.CommunicationScope.Delegation
			if d == nil || d.MachineID != am.ID || d.SessionID != c.SessionID {
				return "", errors.New("communication scope must bind this exact Agent")
			}
			before, err := standing.Read(ctx, s)
			if err != nil {
				return "", err
			}
			ix, err := s.standing.CreateCard(ctx, s, s, outboundPrivacyKey, nil, "", "", before.Revision, a.CommunicationScope)
			if err != nil {
				return "", err
			}
			s.tellApps(ix)
			b, err := json.Marshal(map[string]string{"status": "pending_owner_approval", "approval_id": ix.ID, "next": "After owner approval, retry agent_send without communication_scope; the Agent can list its confirmed grants with agent_communication."})
			return string(b), err
		}
		if a.CommunicationAuthorizationID != "" {
			_, err := messageSendPortFor(s).Sender.LookupDelegated(ctx, am.ID, c.SessionID, string(a.CommunicationAuthorizationID), "")
			if err != nil {
				return "", err
			}
		}

		if c.Assistant {
			return "", fmt.Errorf("that is an assistant conversation, not a coding agent")
		}
		if c.SourceKind != "" && (c.Capabilities == nil || !c.Capabilities.Send) && !stoppedAgent(c) {
			// i18n-ignore: original MCP refusal for the model, not API error, push or approval-card copy; keep the source reason verbatim.
			return "", fmt.Errorf("这个 Agent 仅支持查看：%s", c.ReadOnlyReason)
		}
		if err := s.externalSessionRefusal(ctx, self, am, c); err != nil {
			return "", err
		}
		if strings.TrimSpace(a.Text) == "" {
			return "", fmt.Errorf("text is empty")
		}
		if a.Effort != "" {
			if self != "" && !s.custodyAuthorize(ctx, machine, self, am.ID, c.SessionID, runSpace(c), custody.ActionModes()).Allows() {
				return "", errors.New("effort on agent_send requires main, space lead, or supervisor custody; use agent_modes instead")
			}
			if err := agentwait.ValidateSendEffort(c, agentLabel(c), am.Name, a.Effort, a.Resume, stoppedAgent(c), exitText(a.Text)); err != nil {
				return "", err
			}
		}
		var handoff *preparedHandoff
		if replyWakeOmitted && a.Handoff == nil && self != "" {
			if resolved, applied := s.resolveSendReplyWake(ctx, self, am.ID, c.SessionID, true, false, c); applied {
				replyWake = resolved
			}
		}
		if a.Handoff != nil {
			if replyWake.Mode() != agentwait.ReplyWakeImmediate {
				return "", errors.New("reply_wake deferred or none is not supported with handoff")
			}
			if a.Task != nil || a.Resume || c.Status == proto.StatusOffline || stoppedAgent(c) || exitText(a.Text) {
				return "", fmt.Errorf("a handoff needs an existing running Agent and a work message")
			}
			handoff, err = s.prepareTaskHandoff(ctx, self, am.ID, c.SessionID, *a.Handoff)
			if err != nil {
				return "", err
			}
		}
		var resume, resumeNote string
		var resumeUndo, pendingReopenTodo, needsReopen = resumeTodoUndo{}, Todo{}, false
		rollbackResume := func() {
			if resumeUndo.todoID != "" {
				s.rollbackResumeState(context.WithoutCancel(ctx), resumeUndo)
				resumeUndo = resumeTodoUndo{}
			}
		}
		if stoppedAgent(c) { // read-only (#4754): a message does not start it; only a resume asked for does (#8099)
			if exitText(a.Text) {
				if self != "" {
					s.dismissAgentSendReplyTarget(self, SessionRef{MachineID: am.ID, SessionID: c.SessionID}, time.Now())
				}
				return fmt.Sprintf("%s has already stopped: nothing was sent.", agentLabel(c)), nil
			}
			if !a.Resume {
				if strings.TrimSpace(string(a.ResumeTodoID)) != "" {
					return "", errors.New("todo_id on agent_send only works with resume: send again with resume true and resume_why")
				}
				return "", taskapp.StoppedRefusal(agentLabel(c))
			}
			resume = cleanWhy(a.ResumeWhy)
			if resume == "" && s.autonomousOrchestration(ctx) {
				resume = "continued by supervisor"
			}
			if a.Task != nil && strings.TrimSpace(string(a.ResumeTodoID)) != "" {
				return "", errors.New("task and todo_id are alternatives: task adopts the agent as a new task, todo_id resumes it onto its existing to-do")
			}
			if _, err := s.placeStart(ctx, &PlanTask{Machine: am.ID, Cwd: c.Cwd, Launcher: c.Launcher, noRecommendation: true}, placementPreflight); err != nil {
				return "", err
			}
			if strings.TrimSpace(string(a.ResumeTodoID)) != "" {
				todo, _, reopen, err := s.checkResumeTodo(ctx, self, am, c, string(a.ResumeTodoID))
				if err != nil {
					return "", fmt.Errorf("%w. Nothing was started or sent", err)
				}
				if reopen {
					if err := s.resumePrecheck(ctx, self, am, c, resume, review); err != nil {
						return "", err
					}
					pendingReopenTodo, needsReopen = todo, true
				} else {
					_, undo, err := s.activateResumeTodo(ctx, self, am, c, string(a.ResumeTodoID))
					if err != nil {
						return "", fmt.Errorf("%w. Nothing was started or sent", err)
					}
					resumeUndo = undo
					if err := s.resumeAllowed(ctx, self, am, c, resume, a.Task, review); err != nil {
						rollbackResume()
						return "", err
					}
				}
			} else if err := s.resumeAllowed(ctx, self, am, c, resume, a.Task, review); err != nil {
				return "", err
			}
		} else if cur, _ := s.todoOfSession(ctx, am.ID, c.SessionID); strings.TrimSpace(string(a.ResumeTodoID)) != "" && cur.ID != strings.TrimSpace(string(a.ResumeTodoID)) { // its own to-do: send (#36517)
			return "", errors.New("todo_id on agent_send is for a stopped agent: this one is running, not on that to-do; send it without todo_id")
		}
		atts, err := cleanAttachments(a.Attachments)
		if err == nil {
			atts, err = s.checkAttachments(ctx, machine, self, atts)
		}
		if err != nil {
			rollbackResume()
			return "", fmt.Errorf("%w; nothing was sent", err)
		}
		if a.Task != nil { // refused before the user is asked to confirm a send that would not go
			if err := s.sendTaskAllowed(ctx, self, am, c, *a.Task, a.Text); err != nil {
				rollbackResume()
				return "", err
			}
		} else if err := s.exitAllowed(ctx, self, am, c, a.Text, len(atts)); err != nil {
			rollbackResume()
			return "", err
		}
		source := PlanTask{InboxItem: strings.TrimSpace(a.InboxItem)}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			rollbackResume()
			return "", err
		}
		var inboxTodo Todo
		if source.InboxItem != "" {
			var onTask bool
			inboxTodo, onTask = s.todos.activeTodo([2]string{am.ID, c.SessionID})
			mayLink := a.Task != nil || onTask && othersTask(c, inboxTodo, self) == nil
			if needsReopen {
				inboxTodo, mayLink = pendingReopenTodo, true
			}
			if handoff != nil {
				inboxTodo, mayLink = s.todoNow(handoff.origin)
			}
			if exitText(a.Text) || !mayLink {
				rollbackResume()
				return "", fmt.Errorf("inbox_item requires work on your own open task; nothing was sent")
			}
			if err := s.planExistingTaskInbox(ctx, machine, self, &source, inboxTodo); err != nil {
				rollbackResume()
				return "", err
			}
		}
		if resume != "" {
			resumeNote = s.resumeNote(ctx, c, am, resume)
		}
		summary := agentwait.SendSummary(a.AgentSendInput, c, am.Name, resumeNote)
		words := a.Text // the words the agent gets: the text, and a task's title and done_when
		if a.Task != nil {
			words = strings.Join(append([]string{a.Task.Title, a.Text}, a.Task.DoneWhen...), "\n\n")
		}
		approvalInput, err := agentwait.ApprovalInput(args, am.ID, c.SessionID)
		if err != nil {
			rollbackResume()
			return "", err
		}
		if needsReopen {
			if said, err := s.confirmReopenForResume(ctx, machine, self, pendingReopenTodo, am, c, resume, a.Text, approvalInput); err != nil || said != "" {
				return said, err
			}
			ctx = outboundonce.WithOwnerConfirmed(ctx)
			am, c, err = s.findAgentFor(ctx, machine, self, am.ID, c.SessionID, custody.ActionSend())
			if err != nil {
				return "", err
			}
			if !stoppedAgent(c) {
				return "", errors.New("the Agent is no longer stopped; nothing was reopened or sent")
			}
			_, undo, err := s.activateResumeTodo(ctx, self, am, c, string(a.ResumeTodoID))
			if err != nil {
				return "", fmt.Errorf("%w. Nothing was started or sent", err)
			}
			resumeUndo = undo
			if err := s.resumeAllowed(ctx, self, am, c, resume, a.Task, review); err != nil {
				rollbackResume()
				return "", err
			}
		}
		var desktop *proto.Session
		var recipient *outboundonce.Recipient
		if a.Task != nil {
			current, _ := s.todos.activeTodo([2]string{am.ID, c.SessionID})
			recipient, err = outboundonce.Bind(ctx, am, c, current.ID, resume != "", outboundonce.NewSessionLookup(s.session, s.fleetOn(), s.decoratedSession, s.sessions))
			if err != nil {
				return "", err
			}
			desktop, summary = recipient.Desktop(am.Name, a.Effort, resumeNote, words, summary)
		}
		ownedFollowUp := a.Task == nil && resume == "" && s.outboundGate().OwnFollowUp(ctx, machine, self, am.ID, c.SessionID)
		internalDelegation := ownedFollowUp || desktop == nil && s.outboundGate().WorkspaceSend(ctx, machine, self, am.ID, c.SessionID)
		if !internalDelegation {
			if ok, outcome, err := s.outboundGate().ConfirmDesktop(ctx, machine, self, am.ID, c.SessionID, false, desktop, "agent_send", words, summary, approvalInput); err != nil {
				rollbackResume()
				return "", err
			} else if !ok {
				rollbackResume()
				return outboundonce.NotDone(outcome, "The user declined on the phone: nothing was sent to that agent.", "nothing was sent to that agent"), nil
			}
		}
		// Approval may have waited while the target moved to another privacy space or runtime.
		am, c, err = s.findAgentFor(ctx, machine, self, am.ID, c.SessionID, custody.ActionSend())
		if err != nil {
			rollbackResume()
			return "", err
		}
		if c.Assistant || c.SourceKind != "" && (c.Capabilities == nil || !c.Capabilities.Send) && !stoppedAgent(c) {
			rollbackResume()
			return "", errors.New("the Agent changed while permission was pending; nothing was sent")
		}
		if err := s.externalSessionRefusal(ctx, self, am, c); err != nil {
			rollbackResume()
			return "", err
		}
		if ownedFollowUp && !s.outboundGate().OwnFollowUp(ctx, machine, self, am.ID, c.SessionID) {
			rollbackResume()
			return "", errors.New("the Agent's supervision or privacy space changed; nothing was sent")
		}
		if internalDelegation && !ownedFollowUp && !s.outboundGate().WorkspaceSend(ctx, machine, self, am.ID, c.SessionID) {
			rollbackResume()
			return "", errors.New("the Agent's workspace or privacy space changed; nothing was sent")
		}
		if a.Effort != "" {
			if self != "" && !s.custodyAuthorize(ctx, machine, self, am.ID, c.SessionID, runSpace(c), custody.ActionModes()).Allows() {
				rollbackResume()
				return "", errors.New("the Agent's custody changed while permission was pending; nothing was sent")
			}
			if err := agentwait.ValidateSendEffort(c, agentLabel(c), am.Name, a.Effort, a.Resume, stoppedAgent(c), exitText(a.Text)); err != nil {
				rollbackResume()
				return "", err
			}
		}
		if source.InboxItem != "" {
			if err := s.checkExistingTaskInbox(self, source, inboxTodo); err != nil {
				rollbackResume()
				return "", fmt.Errorf("%w; nothing was sent", err)
			}
		}
		// Every check and the final address lookup passed; hold the fixed machine's memory only from here, so a
		// rejected resume and its approval wait leave no startup reservation.
		if resume != "" {
			release, err := s.placeStart(ctx, &PlanTask{Machine: am.ID, Cwd: c.Cwd, Launcher: c.Launcher, noRecommendation: true}, placementReserve)
			if err != nil {
				rollbackResume()
				return "", err
			}
			defer release()
		}
		var task *handedTask
		if a.Task != nil {
			if task, err = s.handTask(ctx, self, am, c, *a.Task, a.Text, recipient); err != nil {
				return "", err
			}
			if source.InboxItem != "" {
				if err := s.checkExistingTaskInbox(self, source, task.todo); err != nil {
					return "", task.sendFailed(ctx, s, fmt.Errorf("%w; nothing was sent", err))
				}
			}
		}
		persistInbox := func(ctx context.Context, result string) (string, error) {
			if source.InboxItem == "" {
				return result, nil
			}
			// Delivery succeeded; ending the send's wait must not discard its durable Inbox link.
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			id := inboxTodo.ID
			if task != nil {
				id = task.todo.ID
			}
			agentTodo := id
			if handoff != nil {
				agentTodo = handoff.Target.TodoID
			}
			if err := s.linkExistingTaskInbox(sctx, self, source, id, agentTodo, []SessionRef{{MachineID: am.ID, SessionID: c.SessionID}}); err != nil {
				if task != nil && task.made && errors.Is(err, inboxlink.ErrClaimed) {
					// Delivery cannot be undone, but a refused claim must not leave a duplicate task.
					if undoErr := s.removeTodo(sctx, task.todo.ID); undoErr != nil {
						return "", fmt.Errorf("message delivered to the Agent, but its Inbox link was not saved: %w; newly created task %s remains because rollback failed: %v; do not resend the message", err, task.todo.ID, undoErr)
					}
					return "", fmt.Errorf("message delivered to the Agent, but its Inbox link was not saved: %w; newly created task %s was removed without stopping the Agent; do not resend the message", err, task.todo.ID)
				}
				return "", fmt.Errorf("message delivered to the Agent, but its Inbox link was not saved: %w; do not resend the message", err)
			}
			return result + fmt.Sprintf(" Inbox item %s now links to task %s and this Agent.", source.InboxItem, id), nil
		}
		text := a.Text
		if a.Task == nil {
			if t, theirs, err := s.supervisedElsewhere(ctx, self, am, c); err != nil {
				return "", err // Unknown task ownership must not strip message provenance.
			} else if theirs {
				// Read after the phone: the agent may have become another conversation's task while the user was asked.
				if err := exitRefused(c, t, a.Text, len(atts)); err != nil {
					return "", err
				}
				text = prompts.RenderSideConversation(a.Text)
			}
		}
		if a.Task != nil {
			text, err = s.withStandingAuthorizations(ctx, am.ID, c.Cwd, text)
			if err != nil {
				return "", task.sendFailed(ctx, s, rpc.NotSent(err))
			}
		}
		if handoff != nil {
			wire, _ := json.Marshal(taskHandoffReceipt{
				TodoID: assistantwire.TaskID(handoff.origin), ID: assistantwire.TaskHandoffReceiptID(handoff.ID), Head: handoff.Head, ArtifactRef: handoff.ArtifactRef, Check: handoff.Target.Check,
			})
			text = prompts.RenderTodoHandoff(prompts.TodoHandoff{
				Text: text, ReceiptJSON: string(wire), Until: handoff.until.Format(time.RFC3339),
				Stage: handoff.Stage, ArtifactRef: handoff.ArtifactRef, Summary: handoff.Summary,
				Deliverables: handoff.Deliverables, OpenRisks: handoff.OpenRisks,
			})
		}
		// Adoption, effort changes and attachment preparation can all outlive the approved thread.
		checkRecipient := func(ctx context.Context) error {
			if err := recipient.Check(ctx, am, c); err != nil || recipient == nil {
				return rpc.NotSent(err)
			}
			now, _ := s.todos.activeTodo([2]string{am.ID, c.SessionID})
			return rpc.NotSent(recipient.CheckAssignment(now.ID, task.todo.ID))
		}
		priorEffort, priorPending := agentwait.PriorEffortSnapshot(c)
		effortNote, effortMutated, effortQueued := "", false, false
		pollEffortTarget := func(pctx context.Context) (proto.Session, error) {
			_, cur, perr := s.findAgentFor(pctx, machine, self, am.ID, c.SessionID, custody.ActionSend())
			return cur, perr
		}
		revalidateEffortTarget := func(rctx context.Context) error {
			am, c, err = s.findAgentFor(rctx, machine, self, am.ID, c.SessionID, custody.ActionSend())
			if err != nil {
				return err
			}
			if c.Assistant || c.SourceKind != "" && (c.Capabilities == nil || !c.Capabilities.Send) || stoppedAgent(c) || c.Status == proto.StatusOffline {
				return errors.New("the Agent changed while updating effort; nothing was sent")
			}
			if err = s.externalSessionRefusal(rctx, self, am, c); err != nil {
				return err
			}
			if self != "" && !s.custodyAuthorize(rctx, machine, self, am.ID, c.SessionID, runSpace(c), custody.ActionModes()).Allows() {
				return errors.New("the Agent's custody changed while updating effort; nothing was sent")
			}
			if (ownedFollowUp && !s.outboundGate().OwnFollowUp(rctx, machine, self, am.ID, c.SessionID)) || (internalDelegation && !ownedFollowUp && !s.outboundGate().WorkspaceSend(rctx, machine, self, am.ID, c.SessionID)) {
				return errors.New("the Agent's supervision, workspace, or privacy space changed while updating effort; nothing was sent")
			}
			return checkRecipient(rctx)
		}
		compensateEffort := func(sendErr error, unknown bool) error {
			if !effortMutated || sendErr == nil {
				return sendErr
			}
			latest := c
			if cur, curErr := pollEffortTarget(context.WithoutCancel(ctx)); curErr == nil {
				latest = cur
			}
			return agentwait.CompensateSendEffort(ctx, func(callCtx context.Context, p map[string]any, out any) error {
				return s.call(callCtx, am.ID, DeviceSessionModes, p, out)
			}, latest, priorEffort, priorPending, a.Effort, effortQueued, stoppedAgent(latest), sendErr, unknown)
		}
		if agentwait.NeedsEffortApply(c, a.Effort) {
			mctx, mcancel := context.WithTimeout(ctx, agentModesWait)
			effortNote, effortMutated, effortQueued, err = agentwait.ApplySendEffort(mctx, func(callCtx context.Context, p map[string]any, out any) error {
				return s.call(callCtx, am.ID, DeviceSessionModes, p, out)
			}, c, agentLabel(c), am.Name, a.Effort)
			mcancel()
			if err != nil {
				rollbackResume()
				return "", task.sendFailed(ctx, s, err)
			}
			if effortMutated {
				s.logf("agent_send %s on %s: effort %s (from %s)", short(c.SessionID), am.ID, a.Effort, short(self))
				if effortQueued {
					settled, werr := agentwait.WaitPendingEffort(ctx, pollEffortTarget, stoppedAgent, a.Effort, agentwait.EffortPendingWait, agentwait.EffortPendingPoll)
					if werr == nil {
						effortQueued = false
						werr = agentwait.CheckSettledEffort(settled, a.Effort)
					}
					if werr != nil {
						rollbackResume()
						return "", task.sendFailed(ctx, s, compensateEffort(werr, false))
					}
					effortNote = fmt.Sprintf(" Effort set to %s.", a.Effort)
				}
				if err = revalidateEffortTarget(ctx); err != nil {
					rollbackResume()
					return "", task.sendFailed(ctx, s, compensateEffort(err, false))
				}
			}
		}
		// Copy attachments to the target computer when remote; images end in <attached_images> (#2437).
		params := sendParams(c.SessionID, text, a.DismissNotice)
		if a.Effort == "" {
			params["steer"] = true
		} else {
			params["wait_for_effort"] = true // hold send until any pending effort switch lands
		}
		params["message_source"] = prompts.SentSource(self, text)
		if me, ok := s.session(ctx, machine, self); ok {
			// who wrote it: an outside Claude's inbox and the card of a message it holds name them (#25790, #25941, #16407)
			params["relay_from"], params["relay_from_machine"], params["relay_from_session"], params["relay_from_runtime"] = agentLabel(me), cmp.Or(machine, me.MachineID), self, models.KindName(me.Agent)
		}
		// Every agent_send carries a route id: without one its transcript line looks like unmarked local typing.
		inputID := ""
		nextSendID := func() string { inputID = agentwait.FormatSendMsgID(wait > 0, randomHex(16)); return inputID }
		if handoff != nil {
			inputID = handoff.ID
		} else {
			nextSendID()
		}
		params["client_msg_id"] = inputID
		var handed handedAttachments
		if mentioned := s.mentionedAttachments(ctx, machine, self, a.Text, atts); len(atts)+len(mentioned) > 0 {
			handed = s.handAttachments(ctx, machine, am.ID, atts, mentioned)
			params["text"] = withAttachments(text, handed)
		}
		sending, _ := params["text"].(string)
		sentAt := time.Now()
		sendOrigin := ""
		if s.isInboxOrigin(ctx, machine, self, false) {
			sendOrigin = conversationhistory.OriginInbox
		}
		sendTaint := s.autonomyEngine().PropagateAndAttachTaskTaint(ctx, s.canonical(machine), []string{self}, source.InboxItem, sendOrigin, sending, params, sentAt)
		finish := func(sendCtx context.Context, receipt string) (string, error) {
			s.autonomyEngine().SetSessionContentTaint(s.canonical(am.ID), c.SessionID, sendTaint, time.Now())
			receipt += effortNote
			s.clearSpawnedDone(am.ID, c.SessionID)
			receipt, err := persistInbox(sendCtx, receipt)
			if err != nil {
				return receipt, err
			}
			out, observed := agentwait.Wait(ctx, s, receipt, inputID, wait, agentwait.PollInterval, agentwait.FixedTarget(am.ID, c.SessionID), questionSummary)
			if handoff == nil && self != "" && agentwait.ShouldTrackReplyWake(exitText(a.Text), len(atts), observed) {
				s.trackAgentSendReplyWait(sendCtx, self, am.ID, c, sentAt, replyWake, inputID)
				if note := agentwait.ReceiptNote(replyWake, replyWakeOmitted); note != "" {
					out += "\n" + note
				}
			} else if self != "" {
				s.dismissAgentSendReplyTarget(self, SessionRef{MachineID: am.ID, SessionID: c.SessionID}, time.Now())
			}
			return out, nil
		}
		// A resume goes through the user's Resume's node call, the text as its first message (agent_resume.go).
		if resume != "" {
			if err := checkRecipient(ctx); err != nil {
				return "", task.sendFailed(ctx, s, err)
			}
			result, err := s.resumeAndSend(ctx, self, am, c, params, resume, a.Text, handed.said(), task)
			if err != nil {
				if resumeUndo.todoID != "" && startResultUnknown(err) {
					// The node may still start the session: keep the reopen and link so its next turn stays supervised.
					return result, err
				}
				rollbackResume()
				return result, err
			}
			if resumeUndo.todoID != "" {
				s.takeUpResumed(ctx, resumeUndo, markUnchanged)
			}
			if resumeUndo.reopened != nil {
				result = "Reopened " + resumeUndo.todoID + ". " + result
			}
			return finish(ctx, result)
		}
		if c.Status != proto.StatusOffline {
			// A running agent takes it at once. A send of more for an accepted task holds a turn of the agent that
			// starts meanwhile for its answer, so it is bounded however long the caller waits (a runtime's tool call
			// has no deadline) and the turn is not held for good; any other send waits as long as its caller (#7539).
			lctx, cancel := context.WithTimeout(ctx, liveSendWait)
			defer cancel()
			note, err := s.noteAgentSend(lctx, self, am.ID, c.SessionID, "", sending) // more from its task's conversation reopens an accepted task (#6726, #7539)
			if err != nil {
				return "", task.sendFailed(ctx, s, compensateEffort(err, false))
			}
			if !note.reopens() && handoff == nil {
				lctx = ctx
			}
			// Live-only support must not authorize stopped resumes or busy-turn holds.
			if idle := taskapp.IdleAgyCompact(c); contextFull(c) && (compactable(c) || idle) {
				assistantwire.RequestCompactIfFull(params, idle)
				var ccancel context.CancelFunc
				lctx, ccancel = context.WithTimeout(context.WithoutCancel(ctx), compactSendWait)
				defer ccancel()
			}
			if err := checkRecipient(lctx); err != nil {
				note.sent(lctx, err)
				return "", task.sendFailed(ctx, s, err)
			}
			var sent agentSendReply
			if handoff != nil {
				err = s.sendTaskHandoff(lctx, handoff, params, &sent)
			} else if a.Effort != "" {
				err = agentwait.SendWithEffortWait(lctx, pollEffortTarget, revalidateEffortTarget, func(sctx context.Context, p map[string]any) error {
					sent = agentSendReply{}
					return s.call(sctx, am.ID, DeviceSessionSend, p, &sent)
				}, nextSendID, func(e error) bool { return !sendUnknown(e) && northstar.ErrCode(e) == proto.CodeEffortChangePending }, stoppedAgent, a.Effort, params, agentwait.EffortPendingWait, agentwait.EffortPendingPoll)
			} else {
				err = s.call(lctx, am.ID, DeviceSessionSend, params, &sent)
			}
			note.sent(lctx, err) // an unknown answer counts for the agent's next turn: it may still arrive
			if err == nil && !sent.deferred() {
				s.progressMade(am.ID, c.SessionID, time.Now()) // the supervisor told it something: a new stretch (supervise_progress.go)
			}
			if err != nil {
				if northstar.ErrCode(err) == proto.CodeCompactFailed && !sendUnknown(err) {
					return "", task.sendFailed(ctx, s, compensateEffort(compactFailed(c, am, err, false), false))
				}
				return "", task.sendFailed(ctx, s, compensateEffort(err, sendUnknown(err)))
			}
			if handoff != nil {
				return finish(lctx, agentdelivery.HandoffSendReceipt(handoff.ID, handoff.origin, handoff.Target.Title, agentLabel(c), sent.Queued, sent.CompactAfterTurn)+
					handed.said()+s.supervisorBacklogHintOnWait(lctx, self, handoff.origin, todobook.ReviewParked))
			}
			if sent.CompactAfterTurn {
				return finish(lctx, fmt.Sprintf("Queued for %s on %s: it is in the middle of a turn and its context is nearly full, so once "+
					"the turn ends it is compacted with its own /compact and then reads the message.", agentLabel(c), am.Name)+
					handed.said()+task.sent(ctx, s, a.Text))
			}
			if sent.Compacted {
				s.compactionCycles.RecordCompaction(am.ID, c.SessionID, time.Now())
				reply := fmt.Sprintf("Sent to %s on %s after compacting its nearly full context with its own /compact.",
					agentLabel(c), am.Name) + handed.said() + task.sent(ctx, s, a.Text)
				return finish(lctx, agentdelivery.AppendCheckpointHandoffAdvice(reply, &s.compactionCycles, am.ID, c.SessionID))
			}
			if sent.Queued {
				return finish(lctx, fmt.Sprintf("Queued for %s on %s: it is in the middle of a turn and reads the message once what it is doing now ends.",
					agentLabel(c), am.Name)+handed.said()+task.sent(ctx, s, a.Text))
			}
			return finish(lctx, fmt.Sprintf("Sent to %s on %s.", agentLabel(c), am.Name)+handed.said()+task.sent(ctx, s, a.Text))
		}
		// Not running and not read-only: a branch nothing has started yet (node fork.go), or a node from before #4754
		// that still resumes a stopped agent. Its node starts it first, which can take minutes and goes on if this call
		// stops waiting.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		note, err := s.noteAgentSend(sctx, self, am.ID, c.SessionID, "", sending)
		if err != nil {
			return "", task.sendFailed(sctx, s, err)
		}
		if err = checkRecipient(sctx); err == nil {
			err = s.call(sctx, am.ID, DeviceSessionSend, params, nil)
		}
		note.sent(sctx, err)
		if err != nil {
			return "", task.sendFailed(sctx, s, err)
		}
		return finish(sctx, fmt.Sprintf("Resumed %s on %s (same session, directory and launcher) and sent.", agentLabel(c), am.Name)+handed.said()+task.sent(sctx, s, a.Text))
	case "agent_modes": // adjusts a running agent's model, effort, or permission mode (agent_modes.go, #17863)
		return s.toolAgentModes(ctx, machine, self, args)
	case "agent_switch": // moves a running agent to another launcher and goes on with it (agent_switch.go, #5973)
		sw := agentswitch.New(agentSwitchHost{s}, &s.switchQ)
		return sw.AgentSwitch(ctx, machine, self, args)
	case "agents_switch": // moves many running agents to another launcher at once (agents_switch.go, #6008)
		sw := agentswitch.New(agentSwitchHost{s}, &s.switchQ)
		return sw.AgentsSwitch(ctx, machine, self, args)
	case "agent_interrupt":
		return s.toolAgentInterrupt(ctx, machine, self, args) // agent_control.go
	case "agent_supervise":
		return s.toolAgentSupervise(ctx, self, args)
	case "agent_transfer":
		return s.toolAgentTransfer(ctx, self, args) // agent_route.go: the App's Move to path
	case "agent_archive", "agent_unarchive":
		return reqbody.EachOf(args, "session_id", "session_ids", 50, func(one json.RawMessage) (string, error) {
			return s.toolAgentArchive(ctx, machine, self, one, name == "agent_archive")
		}) // agent_archive_tools.go; session_ids (#36519)
	case "agent_autoname":
		return s.agentNaming().ToolAutoname(ctx, machine, self, args) // agentnaming/agent_naming_tool.go
	case "agent_autoname_receipt":
		return s.agentNaming().ToolAutonameReceipt(ctx, machine, self, args) // agentnaming/agent_naming_receipt.go
	case "agent_start":
		wait, waitErr := agentwait.WaitDuration(args)
		if waitErr != nil {
			return "", waitErr
		}
		var a struct {
			assistantwire.AgentStartInput
			DistinctFrom []briefs.TaskDistinctFrom `json:"distinct_from"`
		}
		if err := checkSecretEnvArg(args); err != nil {
			return "", fmt.Errorf("%w; no agent was started", err)
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", errors.New("invalid agent_start arguments; no agent was started")
		}
		grant, err := readAccess(s).Grant(ctx, s.canonical(machine), self, true, a.ReadScopes)
		if err != nil {
			return "", err
		}
		if err := a.ModelAliases.Validate(); err != nil {
			return "", err
		}
		if a.PermissionMode = strings.TrimSpace(a.PermissionMode); a.PermissionMode != "" && !slices.Contains(proto.PermissionModes, a.PermissionMode) {
			return "", fmt.Errorf("invalid permission_mode %q; no agent was started", a.PermissionMode)
		}
		if a.AgyMode = strings.TrimSpace(a.AgyMode); !agentprompt.ValidAgyMode(a.AgyMode) {
			return "", fmt.Errorf("invalid agy_mode %q; must be empty, %q, %q or %q; no agent was started", a.AgyMode, agentprompt.AgyModeBoost, agentprompt.AgyModeGoal, agentprompt.AgyModeTeamwork)
		}
		if a.AgyMode != "" {
			if orig, guest := s.conversationAgyRestriction(ctx, self); guest || orig == conversationhistory.OriginInbox {
				return "", fmt.Errorf("agy_mode is not allowed in %s conversations; no agent was started", agyRestrictionLabel(orig, guest))
			}
		}
		if a.Host = strings.TrimSpace(a.Host); models.CheckStartHostName(a.Host) != nil {
			return "", fmt.Errorf("%w; no agent was started", models.CheckStartHostName(a.Host))
		}
		a.Pool = strings.TrimSpace(a.Pool)
		var rolePipeline *assistantwire.RolePipelineStartRequest
		var preview *assistantwire.RolePipeline
		if a.RolePipeline != nil && a.RolePipeline.Enabled && s.rolePipelineOn(ctx) {
			rolePipeline, preview, err = rolepipeline.PreviewDirect(&a.AgentStartInput, s.collaborationRoles(ctx), maxReworkRoundsOf(s.settings(ctx)), time.Now())
			if err != nil {
				return "", err
			}
		}
		origin := s.callerOrigin(ctx, self)
		intent := PlanTask{Prompt: a.Prompt, DistinctFrom: a.DistinctFrom}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return "", err
		}
		targetTodo, err := s.resolveAgentStartTodo(ctx, self, string(a.TodoID), a.Prompt)
		if err != nil {
			return "", err
		}
		intent.TodoID = targetTodo.ID
		if _, err := s.checkPlanRepositoryDuplicatesForPolicy(ctx, []PlanTask{intent}, s.autonomousOrchestration(ctx)); err != nil {
			return "", err
		}
		if err := s.checkDispatchReuseForStart(ctx, self, intent, origin.Request); err != nil {
			return "", err
		}
		if a.Pool != "" {
			tmp := PlanTask{
				Pool: a.Pool, Machine: strings.TrimSpace(a.Machine), Cwd: strings.TrimSpace(a.Cwd), // a project route matches the directory (applyTaskPool)
				Launcher: strings.TrimSpace(a.Launcher), Model: strings.TrimSpace(a.Model), Effort: strings.TrimSpace(a.Effort), Speed: strings.TrimSpace(a.Speed), Permission: a.PermissionMode,
			}
			if err := s.applyTaskPool(ctx, &tmp); err != nil {
				return "", fmt.Errorf("%w; no agent was started", err)
			}
			a.Machine, a.Launcher, a.Model, a.Effort, a.Speed, a.PermissionMode = tmp.Machine, tmp.Launcher, tmp.Model, tmp.Effort, tmp.Speed, tmp.Permission
		}
		dispatch := PlanTask{Cwd: a.Cwd, Machine: a.Machine, Workspace: a.Workspace}
		if err := s.normalizeDispatchWorkspace(ctx, machine, self, &dispatch); err != nil {
			return "", fmt.Errorf("%w; no agent was started", err)
		}
		if a.Machine == "" || dispatch.spaceWorkspace() {
			a.Machine = dispatch.Machine
		}
		if a.Pool == "" && strings.TrimSpace(a.Machine) == "" {
			return "", i18n.Err("assistant-execution.err_start_destination")
		}
		inventory, readErr := s.deviceInventoryWithErr(ctx)
		if readErr != nil {
			return "", startfailure.BeforeDispatch(readErr)
		}
		am, ok := machineNamed(inventory.Devices, a.Machine)
		if !ok {
			return "", fmt.Errorf("unknown machine %q (machines: %s)", a.Machine, assistantwire.MachineIDs(inventory.Devices))
		}
		if preview != nil {
			req := models.LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Machine: am.ID, Workdir: a.Cwd, Host: a.Host}, EntryPoint: "agent_start", Lang: s.lang(ctx)}
			if err := s.models().PipelineStageCompatibility(ctx, req, preview.Stages, am.ID, false, false); err != nil {
				return "", fmt.Errorf("%w; no agent was started", err)
			}
		}
		atts, err := cleanAttachments(a.Attachments)
		if err == nil {
			atts, err = s.checkAttachments(ctx, machine, self, atts)
		}
		if err != nil {
			return "", fmt.Errorf("%w; no agent was started", err)
		}
		a.Cwd = proto.ExpandHome(a.Cwd, am.Home)
		if !dispatch.spaceWorkspace() && !dispatch.scratchWorkspace() && s.agentWorkdirBlocked(ctx, am, a.Cwd) {
			return "", i18n.Err("rpc-errors.agent_assistant_workspace")
		}
		if dispatch.spaceWorkspace() || dispatch.scratchWorkspace() {
			dispatch.Machine = am.ID
			dispatch.ReservedTodoID = "todo_" + randomHex(8)
			if dispatch.spaceWorkspace() {
				res, err := s.prepareSpaceWorkspace(ctx, &dispatch, false)
				if err != nil {
					return "", fmt.Errorf("%w; no agent was started", err)
				}
				a.Cwd = res.Path
				a.Prompt = s.withSpaceTaskPrompt(ctx, a.Prompt, dispatch.Workspace, res, false)
			} else {
				res, err := s.prepareScratchWorkspace(ctx, &dispatch, false)
				if err != nil {
					return "", fmt.Errorf("%w; no agent was started", err)
				}
				a.Cwd = res.Path
			}
		}
		callerSpace := ""
		if self != "" && s.settings(ctx).Main != self {
			callerSpace, _ = s.selfSpace(ctx, self)
		}
		draftIn := assistantwire.LaunchDraftInput{
			Machine: am.ID, Pool: a.Pool, Workdir: a.Cwd, Branch: strings.TrimSpace(a.Worktree.Branch), Host: a.Host,
			Preset: strings.TrimSpace(a.Tier), Runtime: strings.TrimSpace(a.Runtime), Channel: strings.TrimSpace(a.Channel),
			Launcher: strings.TrimSpace(a.Launcher), Model: strings.TrimSpace(a.Model), Effort: strings.TrimSpace(a.Effort),
			Speed: strings.TrimSpace(a.Speed), Capability: strings.TrimSpace(a.Capability), LegacyPermissionMode: a.PermissionMode,
		}
		targetReadonly := false
		var confirmed *PlanTask
		if targetTodo.ID != "" && !dispatchcap.ReadonlyIntent(false, draftIn.LegacyPermissionMode, draftIn.Capability) {
			ro, roErr := todoHasReadonlyHistory(ctx, s, targetTodo)
			targetReadonly = ro || roErr != nil
			if confirmed, err = s.confirmedExecution(ctx, targetTodo); err != nil {
				return "", err
			}
			if confirmed != nil && string(a.TodoID) == targetTodo.ID && draftIn.Capability == "" && draftIn.LegacyPermissionMode == "" {
				draftIn.LegacyPermissionMode, draftIn.Capability = confirmed.replacementPermission()
			}
		}
		callerCeiling, callerCeilingSource := s.callerCapabilityCeiling(ctx, machine, self, true)
		decision := newPlacement(am.ID, "enforce")
		ctx = context.WithValue(ctx, placementKey{}, decision)
		var fit models.StartAgent
		req := models.LaunchResolveReq{
			Draft: draftIn, DraftFn: launchadapt.DraftFromAgentStart, EntryPoint: "agent_start", DescribePreset: true, TaskDispatch: s.collaborationRolesEnabled(ctx), Space: callerSpace, DirectionID: s.callerDirection(ctx, self), Target: &am, OutAgent: &fit, RequireLauncher: a.Pool != "", FailClosedReadonly: true, InheritFullAccessOverBareWorkspace: confirmed == nil && !targetReadonly && targetTodo.InboxItem == "" && s.callerRestrictions(ctx, s.canonical(machine), self) == (callerRestrictions{}), Caller: assistantwire.LaunchCallerInput{Ceiling: callerCeiling, CeilingSource: callerCeilingSource, Outbound: "allowed"},
		}
		resolved, tierChoice, err := s.models().ResolveLaunch(ctx, req)
		// Resolve a failed default on the actual destination before confirmation.
		// Never use the failed pair itself when no suitable machine was found.
		note := ""
		if failed := models.HealthBlockedLauncher(err); failed != "" && draftIn.Launcher == "" && a.Pool == "" && !dispatch.spaceWorkspace() {
			admCfg := s.admissionSettings(ctx)
			if alt, why, moved := s.models().HealthDetour(ctx, am, failed, func(cand Device) bool {
				if key, args, err := admissionline.CheckTaskDedicatedMachine(firstNonEmpty(cand.Name, cand.ID), admCfg, cand.ID, s.canonical, nil); err != nil {
					s.placementHit(ctx, cand.ID, key, args)
					return false
				}
				return true
			}); moved {
				decision.markPending(alt.ID)
				a.Cwd, am, note = models.Rehome(a.Cwd, am, alt), alt, why
				req.Draft.Machine, req.Draft.Workdir = am.ID, a.Cwd
				resolved, tierChoice, err = s.models().ResolveLaunch(ctx, req)
			}
		}
		decision.Reason = note
		if err != nil {
			if len(decision.candidate(am.ID).Hits) > 0 {
				decision.ReasonKey = "launcher_missing"
				decision.markFailed(am.ID, err.Error())
				s.savePlacement(ctx, decision)
			}
			return "", fmt.Errorf("%w; no agent was started", err)
		}
		resolved.DelegatedReadScopes = grant
		tier := resolved.Preset
		if err := checkAliasAgent(a.ModelAliases, fit); err != nil {
			return "", err
		}
		if resolved.Host == "companion" && resolved.Runtime != "agy" {
			return "", fmt.Errorf("host agy (the Antigravity companion) runs only the Antigravity CLI, and runtime %s runs %s; no agent was started", resolved.Runtime, models.KindName(resolved.Runtime))
		}
		gated := cmp.Or(resolved.LegacyLauncher, resolved.Runtime)
		if _, err := s.placeStart(ctx, &PlanTask{Machine: am.ID, Cwd: a.Cwd, Launcher: s.models().StartLauncher(ctx, gated), Pool: a.Pool}, placementPreflight); err != nil {
			decision.markFailed(am.ID, err.Error())
			s.savePlacement(ctx, decision)
			return "", fmt.Errorf("%w; no agent was started", err)
		}
		branch := strings.TrimSpace(a.Worktree.Branch)
		if confirmed != nil && branch != "" {
			return "", permconfirm.ErrExecutionPermissionChanged
		}
		if err := s.checkReplacement(ctx, confirmed, am, resolved, fit, a.Cwd); err != nil {
			return "", err
		}
		where := am.Name + " · " + a.Cwd
		var runs string
		swapped := models.FormatLaunchNotices(resolved, s.lang(ctx))
		if branch != "" {
			where += i18n.T(s.lang(ctx), "assistant-tools.new_worktree", i18n.Args{"branch": branch})
		}
		effModel, effMode := resolved.EffectiveModel(), resolved.EffectiveLegacyMode()
		switch { // the user sees what it will run on before saying yes
		case tier != "":
			runs = models.ModelTier{Launcher: gated, Model: effModel, Effort: resolved.Effort, Speed: resolved.Speed, PermissionMode: effMode, Host: &a.Host}.Runs()
			where += i18n.T(s.lang(ctx), "assistant-tools.with_tier", i18n.Args{"tier": tier, "runs": runs})
		case effModel != "":
			where += i18n.T(s.lang(ctx), "assistant-tools.with_model", i18n.Args{"model": effModel})
		case proto.FasterSpeed(resolved.Speed):
			where += " · " + resolved.Speed
		}
		if swapped != "" {
			where += " · " + swapped
		}
		if tier == "" && effMode != "" {
			where += " · " + effMode
		}
		if a.Ultracode {
			where += " · ultracode"
		}
		if a.AgyMode != "" && fit.Agent == agentprompt.Antigravity {
			where += " · agy_mode=" + a.AgyMode
		}
		// A Space worker on the Space host stays inside that Space and inherits its categories: the owner's
		// current request is the confirmation, so do not ask again. Another computer, another Space and every outward
		// send keep the existing boundary check.
		ownManaged := dispatch.spaceWorkspace() && dispatch.Workspace.Space == callerSpace
		ownWorkdir := (dispatch.Workspace == nil || dispatch.Workspace.Mode == workspaceNone) && s.spaceSlugAt(ctx, am, a.Cwd) == callerSpace
		internalSpaceStart := callerSpace != "" && (ownManaged || ownWorkdir) && s.canonical(am.ID) == s.canonical(dispatch.Machine) &&
			s.canonical(am.ID) == s.canonical(machine) && s.verifiedOwnerRequestTurn(ctx, machine, self)
		if !internalSpaceStart {
			target := ""
			targetSpace := s.spaceSlugAt(ctx, am, a.Cwd)
			if dispatch.spaceWorkspace() {
				targetSpace = dispatch.Workspace.Space
			}
			if am.Kind != "hub" && s.outboundGate().SpaceAllowed(ctx, callerSpace, targetSpace) {
				target = am.ID
			}
			if ok, outcome, err := s.outboundGate().ConfirmTo(ctx, machine, self, target, "", false, name, a.Prompt, where+"\n\n"+a.Prompt, sharedelegation.WithoutSecretEnv(args)); err != nil {
				return "", err
			} else if !ok {
				return outboundonce.NotDone(outcome, "The user declined on the phone: no agent was started.", "no agent was started"), nil
			}
		}
		var res struct {
			Session proto.Session `json:"session"`
			// What an engine that runs only its own launchers ran in place of what was asked (#8140).
			Instead *proto.StartInstead `json:"instead"`
		}
		// Cold starts can outlive the calling turn. Bound each phase independently of the approval card.
		startContext := func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
		}
		sctx, cancel := startContext()
		defer cancel()
		// Start with a local placeholder; when targeting an existing to-do, pass its explicit title instead.
		title := localTabName(a.Prompt)
		params := map[string]any{"cwd": a.Cwd, "tab_name": title, "title": title}
		agentnaming.SetStartTitleOrPlaceholder(params, map[bool]string{true: targetTodo.Title}[targetTodo.ID != ""])
		if len(a.ModelAliases) != 0 {
			params["model_aliases"] = a.ModelAliases
		}
		if a.Pool != "" {
			params["require_launcher"] = true // as fitted above: the node does not swap the pool's launcher either
		}
		prompt := a.Prompt
		if preview != nil {
			prompt = rolepipeline.StageMessage(preview, 0, string(s.lang(ctx)), "", prompt)
		}
		prompt = s.withRoleInstruction(ctx, fit.Agent, prompt, tierChoice)
		if a.Ultracode {
			params["ultracode"] = true
		}
		picked := gated
		launcher := s.models().StartLauncher(ctx, picked)
		s.models().ApplyResolvedToParams(sctx, resolved, params, fit)
		companion := confirmed == nil && resolved.Host == "companion" && strings.TrimSpace(a.Host) == ""
		prompt = agentprompt.ApplyAgyMode(fit.Agent, a.AgyMode, prompt)
		if !a.SkipProjectMemory {
			prompt = s.withProjectContextForAgent(sctx, am.ID, a.Cwd, self, fit.Agent, prompt)
		}
		params["prompt"] = s.withCloseoutBrief(sctx, am.ID, prompt, false)
		if resolved.Sources.Capability == "launcher_default" && resolved.Capability != "readonly" && fit.AllowAll() && fit.StartMode(proto.ModeBypass) != "" {
			params["permission_mode"] = "bypassPermissions"
		}
		if !models.StartTakesEffort(fit.Agent) {
			delete(params, "effort")
		} else if _, set := params["effort"]; !set {
			params["effort"] = ""
		}
		intent.Readonly = resolved.Capability == "readonly"
		intent.Host = models.TaskEntryHost(am, params, false)
		params["prompt"] = params["prompt"].(string) + "\n\n" + s.taskHandoff(sctx, am.ID, fit, &intent)
		if note != "" {
			note = " Note: " + note + "."
		}
		// This start counts in other conversations' duplicate hints from here, its hand-off card included, until it
		// returns (#30249); its own hint is read right before the start.
		todoTitle, _ := s.taskTitle(ctx, "", a.Prompt)
		defer s.tasks.starting.Add(self, duphints.NewTask(am.ID, a.Cwd, todoTitle, a.Prompt, nil), time.Now(), len(a.SecretEnv) > 0)()
		var hand *secretHandoff
		var approvedBy, answer string
		if len(a.SecretEnv) > 0 {
			cancel() // Preparation is complete. The card has its own deadline on the caller's context.
			if hand, err = s.handoffPrepare(ctx, am.ID, am.Name, params, a.SecretEnv); err != nil {
				return "", fmt.Errorf("%w; no agent was started", err)
			}
			tab, _ := params["tab_name"].(string)
			approvedBy, answer, err = s.handoffApprove(ctx, machine, self, hand, tab, a.Cwd, a.Prompt)
			if err != nil || approvedBy == "" {
				return answer, err
			}
			sctx, cancel = startContext()
			defer cancel()
		}
		if runs != "" {
			note = " Preset " + tier + ": runs on " + runs + "." + note
		}
		if swapped != "" {
			note = " Note: " + swapped + "." + note
		}
		if repoDupWarnings, err := s.checkPlanRepositoryDuplicatesForPolicy(sctx, []PlanTask{intent}, s.autonomousOrchestration(sctx)); err != nil {
			return "", err
		} else if len(repoDupWarnings) > 0 {
			note = " " + strings.Join(repoDupWarnings, " ") + note
		}
		if err := s.checkDispatchReuseForStart(sctx, self, intent, origin.Request); err != nil {
			return "", err
		}
		if branch != "" { // the machine's engine makes the worktree (herdr's or Orca's own), the agent starts in it
			wt, err := s.newWorktree(sctx, am.ID, a.Cwd, branch)
			if err != nil {
				return "", fmt.Errorf("the worktree on branch %s was not made, no agent was started: %w", branch, err)
			}
			a.Cwd = wt.Path
			params["cwd"], params["workspace_id"] = wt.Path, wt.WorkspaceID
			note = fmt.Sprintf(" It runs in a new worktree on branch %s.", wt.Branch) + note
		}
		if s.settings(sctx).NotesEnabled() && self != "" {
			if _, guest, err := s.guestOf(sctx, machine, self); err == nil && !guest {
				params["prompt"] = s.withAgentNotes(sctx, am, a.Cwd, targetTodo.ID, a.AgentNotes, params["prompt"].(string))
			}
		}
		// The user's attachments, after any detour: to the machine the agent starts on (#2437).
		if mentioned := s.mentionedAttachments(ctx, machine, self, a.Prompt, atts); len(atts)+len(mentioned) > 0 {
			handed := s.handAttachments(sctx, machine, am.ID, atts, mentioned)
			params["prompt"] = withAttachments(params["prompt"].(string), handed)
			note += handed.said()
		}
		// Last look on the machine it will really start on (a health detour may have changed am): re-check and hold
		// its admission slot across the session.start call before creating a to-do or feed card, so a pre-admission
		// refusal never leaves a failed-start card behind (#21809).
		final, _ := params["launcher"].(string)
		finalCwd, _ := params["cwd"].(string)
		if err := confirmed.checkReplacementParams(params); err != nil {
			return "", err
		}
		release, err := s.placeStart(sctx, &PlanTask{Machine: am.ID, Cwd: cmp.Or(finalCwd, a.Cwd), Launcher: s.models().StartLauncher(ctx, final), Pool: a.Pool}, placementReserve)
		if err != nil {
			decision.markFailed(am.ID, err.Error())
			s.savePlacement(ctx, decision)
			return "", fmt.Errorf("%w; no agent was started", err)
		}
		defer release()
		// Remember the sessions already there, so an unanswered start can adopt only the session it created:
		// UpdatedAt is last sign of life, so a cwd match alone could be another agent already busy there. The
		// list failing is non-fatal: it just means an unknown result cannot be turned into an adoption. It gets
		// its own short bound, so a slow list cannot spend the start's wait before the start is even sent.
		lctx, lcancel := context.WithTimeout(sctx, agentStartListTimeout)
		knownIDs, before := s.knownSessionIDs(lctx, am.ID)
		lcancel()
		// Work like this on the computer in any conversation, from the same list: said with the answer, never refusing
		// the start (#30249).
		dups := s.startDuplicates(ctx, self, PlanTask{Machine: am.ID, Cwd: a.Cwd, Title: todoTitle, Prompt: a.Prompt, DistinctFrom: a.DistinctFrom}, before)
		// The secrets' values are read and checked before the to-do is made: one its provider cannot give, or one
		// secret_env cannot carry (too short to hide in the Agent's output), stops the start with no to-do left behind
		// (#30248). They are staged right before the start, below, and zeroed on every way out.
		var values *handoffValues
		if hand != nil {
			if values, answer = s.handoffResolve(sctx, hand, approvedBy); values == nil {
				return answer, nil
			}
			defer values.wipe()
		}
		// The to-do predates the start. If the answer is lost, the node's creation_id still links the session back to
		// this card instead of leaving untracked work or adopting an unrelated session (#5732).
		task, told, tracked := s.prepareAgentTaskForStart(sctx, self, am, a.Cwd, a.Prompt, params["tab_name"], origin, intent.DistinctFrom, resolved.TaskCardBody(), targetTodo)
		if !tracked {
			return "", fmt.Errorf("the task could not be recorded; no agent was started")
		}
		if a.Pool != "" {
			s.notePoolTodo(ctx, task.ID, a.Pool) // the pool's cap counts this task, and no other pool's does
		}
		reusingTodo := targetTodo.ID != "" && task.ID == targetTodo.ID
		var startRun *db.TodoRun
		failBeforeStart := func(reason string) {
			if reusingTodo {
				s.logf("agent_start on existing task %s: %v", task.ID, reason)
				return // never mark somebody else's open task failed
			}
			// The card already exists: every definite no-start exit must close it as a failed start, not leave an
			// open task with no Agent and no explanation (#5732). Unknown start results are handled below instead.
			if ferr := s.failAgentStartTodo(ctx, task.ID, clip(oneLine(reason), 200), startRun); ferr != nil {
				s.logf("task %s: pre-start failure: %v", task.ID, ferr)
			}
		}
		paramsModel, _ := params["model"].(string)
		if err := checkStopLossStart(s, sctx, task.ID, am.ID, final, cmp.Or(paramsModel, resolved.EffectiveModel(), a.Model)); err != nil {
			failBeforeStart(err.Error())
			return "", err
		}
		if sctx, err = budgetRuntime(s).ReserveAgentStart(sctx, machine, self, task.ID); err != nil {
			failBeforeStart(err.Error())
			return "", err
		}
		if !reusingTodo {
			startRun, err = s.queueTodoRun(sctx, task.ID, false, nil)
			if err != nil {
				failBeforeStart(err.Error())
				return "", fmt.Errorf("the task could not be queued; no agent was started: %w", err)
			}
		}
		decision.TaskID = task.ID
		if s.supportsTodoCreationID(am) {
			params["todo_creation_id"] = task.ID
			if resume, _ := params["resume_session_id"].(string); resume == "" {
				if turn, ok := s.verifiedShareTurn(sctx, machine, self); ok {
					sctx = devicewire.WithShareDelegation(sctx, turn.Request())
				}
			}
		} else {
			params["creation_id"], params["incarnation"] = task.ID, "start_"+randomHex(8)
		}
		params["op_id"] = "op_" + randomHex(12)
		if hand == nil && s.supportsStartIdempotency(am) {
			params["idempotency_key"] = proto.NewStartIdempotencyKey(time.Now())
		}
		// The to-do is there before the start, so the Agent's model requests name it from their first one: the headers are
		// fixed when the Agent starts, and linking it to the to-do afterwards does not reach them.
		params["model_source"] = models.PlanModelSource(task.ID, "")
		if startRun != nil {
			if _, err := s.changeTaskRuntime(sctx, task.ID, func(_ *Todo, f stages.Follower) (bool, error) {
				return s.stages().StartSent(sctx, task.ID, startRun, f)
			}); err != nil {
				failBeforeStart(err.Error())
				return "", fmt.Errorf("the task start could not be recorded: %w", err)
			}
		}
		// A Claude start also takes the session id the hub picks (node session.start's session_id, used by
		// --session-id). Together with creation_id, this lets an unanswered start reconcile its own session exactly
		// instead of guessing from launcher and directory (session_adopt.go). The id is generated once, so an
		// ultracode refusal's retry still names the same session.
		expectID := ""
		if fit.Agent == "claude" {
			expectID = newStartSessionID()
			params["session_id"] = expectID
		}
		s.setPlanThen(ctx, am.ID, params, resolved.Capability)
		if values != nil {
			if params["secret_ticket"], err = values.stage(sctx); err != nil {
				err = fmt.Errorf("the secrets could not be staged on %s: %v; no agent was started", am.Name, err)
				failBeforeStart(err.Error())
				return "", err
			}
			if params["ultracode"] != true {
				values.wipe() // no retry can need them again
			}
			note += hand.granted(approvedBy)
		}
		inputID := ""
		if wait > 0 {
			inputID = "wait_" + randomHex(16)
			params["client_msg_id"] = inputID
		}
		startOrigin := ""
		if s.isInboxOrigin(ctx, machine, self, false) {
			startOrigin = conversationhistory.OriginInbox
		}
		startTaint := s.autonomyEngine().PropagateAndAttachTaskTaint(ctx, s.canonical(machine), []string{self}, task.InboxItem, startOrigin, a.Prompt, params, time.Now())
		sctx = context.WithValue(sctx, placementBindKey{}, decision)
		start := func() error {
			ctx = managerhost.WithAgentStartTime(ctx, time.Now().UTC())
			return s.startWithCodexRoute(task.ID, fit.Agent, params, func() error { return s.call(sctx, am.ID, DeviceSessionStart, params, &res) },
				func() { note += " Note: Codex runs in a terminal; its approvals and questions wait there." })
		}
		err = start()
		if reason, refused := s.ultracodeRefusal(ctx, err, params); refused {
			delete(params, "ultracode")                                  // an extra the agent it landed on cannot have: it starts without it (#3596)
			note += " Note: started without ultracode (" + reason + ")." // an answer lost on the way still says so
			err = start()
			// Refused before the node took the ticket, the same ticket starts it; one the refused start took and
			// dropped is gone, and the values are staged once more for this start.
			if values != nil && refusedWith(err, proto.CodeSecretEnvGone) {
				if params["secret_ticket"], err = values.stage(sctx); err != nil {
					err = fmt.Errorf("the secrets could not be staged on %s again: %v; no agent was started", am.Name, err)
					failBeforeStart(err.Error())
					return "", err
				}
				err = start()
			}
		}
		if companionAway(err, companion) && params["permission_mode"] != "plan" && params["enforce_readonly"] != true {
			// The companion went away before the start reached it: nothing ran, and it starts in the default host instead.
			delete(params, "host")
			s.logf("agent_start: the Antigravity companion is not connected on %s; starting in its default host", am.ID)
			err = start()
		}
		values.wipe()
		if params["visitor_bind"] != nil {
			knownIDs = nil
		}
		recovered := err != nil && confirmed != nil && startResultUnknown(err)
		if recovered {
			// A retry shares its task ID with older workers. Only the exact
			// operation or allocated session can receive the approved launch.
			if st, ok := s.queryStartOpStatus(ctx, am.ID, params["op_id"].(string)); ok && st.State == proto.StartStatusStarted {
				expectID, _, _ = s.checkStartStatus(ctx, am.ID, task.ID, st)
			}
			sess, ok := s.adoptStartedSession(ctx, am, launcher, finalCwd, expectID, nil)
			if !ok || !taskapp.SessionInDir(s.taskDirKey(ctx, am.ID), sess, finalCwd) {
				return s.pendingAgentStart(ctx, task, am, finalCwd, note) + dups, nil
			}
			res.Session, err = sess, nil
		}
		if err != nil {
			s.models().RecordStartFailure(ctx, am.ID, launcher, err)
			if startResultUnknown(err) {
				// The node may already have the session and a running agent although the answer never came back:
				// do not report failure (the model would start it again, duplicating the run).
				return s.startedWithoutAnswer(autonomy.WithContentTaintContext(ctx, startTaint), decision, am, picked, fit.Snapshot, a.Cwd, note, expectID, knownIDs, task, told, params["tab_name"].(string), a.Prompt, startRun) + dups, nil
			}
			if !reusingTodo {
				if ferr := s.failAgentStartTodo(ctx, task.ID, clip(oneLine(err.Error()), 200), startRun); ferr != nil {
					s.logf("task %s: fail: %v", task.ID, ferr)
				}
			}
			return "", err
		}
		s.autonomyEngine().SetSessionContentTaint(s.canonical(am.ID), res.Session.SessionID, startTaint, time.Now())
		s.nameStartedAgent(sctx, am.ID, res.Session, title)
		s.agentNaming().NameAgentTabLater(agentnaming.TabNameStart(am.ID, res.Session, title, a.Prompt))
		s.models().RecordStartSuccess(ctx, am.ID, models.RanLauncher(launcher, res.Instead, res.Session))
		resolved.Todo, resolved.Workdir = task.ID, finalCwd
		resolved.Agent, resolved.ActualModel = cmp.Or(res.Session.Agent, resolved.Agent), res.Session.Model
		s.recordCustodyResolvedLaunch(sctx, am.ID, res.Session.SessionID, resolved, launchCustodyMeta{
			ParentKind: db.CustodyParentConversation, ParentSession: self, Origin: "assistant_start", TodoID: task.ID,
		})
		if err := s.checkStartedPermission(sctx, confirmed, am.ID, res.Session, recovered); err != nil {
			return "", err
		}
		if tierChoice != nil {
			row := models.ModelRoutingOf(*tierChoice, am.ID)
			row.TodoID, row.SessionID = task.ID, res.Session.SessionID
			s.models().RecordModelRouting(ctx, row)
		}
		if said := s.models().StartInsteadNote(ctx, am, res.Instead, res.Session); said != "" {
			note += " Note: " + said + "." // the engine ran another of the same kind, its default model, a lower effort (#8140)
		}
		finish := func(receipt string) string {
			text, _ := agentwait.Wait(ctx, s, receipt, inputID, wait, agentwait.PollInterval, agentwait.FixedTarget(am.ID, res.Session.SessionID), questionSummary)
			return text
		}
		s.inboxAgentStarted(ctx, self, am.ID, res.Session.SessionID, a.Prompt, task.ID) // an inbox event's conversation: its chain
		closedDuringStart, linkErr := s.linkStartedAgentTask(ctx, task, am, a.Cwd, res.Session.SessionID, cmp.Or(res.Session.Agent, fit.Snapshot), startRun)
		warning := startfailure.AgentStartTaskWarning(closedDuringStart, linkErr)
		note += dispatchcap.EchoLaunchPermission(params, resolved.Capability, fit.StartMode(resolved.LegacyMode))
		if rolePipeline != nil && linkErr == nil {
			// The Agent already runs on the first stage's prompt (a.Prompt above), so write the document without
			// sending it again and bind this session to Stage 0. Every later receipt advances the same production
			// dispatch path.
			if saved, perr := s.createRolePipelineDocument(ctx, task, *rolePipeline, time.Now()); perr != nil {
				warning += " The role pipeline was not recorded: " + clip(oneLine(perr.Error()), 160) + "."
			} else if saved != nil && len(saved.Stages) > 0 {
				st := saved.Stages[0]
				launcher, model, effort := "", st.Model, ""
				if tierChoice != nil {
					launcher, model, effort = tierChoice.Tier.Launcher, cmp.Or(tierChoice.Tier.Model, model), tierChoice.Tier.Effort
				}
				s.bindRoleStageSession(ctx, task.ID, assistantwire.RolePipelineStageSession{StageIndex: 0,
					MachineID: assistantwire.RolePipelineMachineID(am.ID), SessionID: assistantwire.RolePipelineSessionID(res.Session.SessionID),
					Agent: cmp.Or(res.Session.Agent, fit.Snapshot), Launcher: launcher, Model: model, Effort: effort,
					Cwd: a.Cwd, ReadOnly: st.ReadOnly, Worktree: st.Worktree}, time.Now())
			}
		}
		return finish(fmt.Sprintf("Started on %s in %s: session %s, a task of this conversation (its card is in the conversation; "+
			"%s).%s", am.Name, a.Cwd, res.Session.SessionID, told, note) + warning + dups), nil
	}
	if slices.Contains(toolfold.TaskKernelToolNames, name) {
		return s.toolKernelTask(ctx, machine, self, name, args)
	}
	if s.kernel != nil { // the components' tools (kernel/seam): owner_messages, home_terminal_read, rulebook_read, saved places; tag the runTool caller tuple
		if out, ok, err := s.kernel.RunTool(platform.WithToolCaller(ctx, machine, self), name, args); ok {
			return out, err
		}
	}
	if out, err, ok := s.runModuleTool(ctx, machine, self, name, args); ok {
		return out, err
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

// agentStartTimeout bounds the wait for an agent_start answer: the node creates the session and launches the agent
// first, and a machine waking from sleep or a launcher cold start can take minutes. Same bound as a quiet task's
// own start (tasks_start.go's taskStartTimeout). A var so tests shorten it instead of sleeping past it.
var agentStartTimeout = taskStartTimeout

// agentStartAdoptWindow bounds how fresh a listed session's last sign of life must be to count as the one an
// unanswered start created.
var agentStartAdoptWindow = 10 * time.Minute

// agentStartListTimeout bounds the sessions.list calls around a start (the before snapshot and each adoption
// attempt), so they never spend the start's own wait.
var agentStartListTimeout = 15 * time.Second

// agentStartAdoptRetry is the one wait before a second adoption list: the hub's held list can lag the node.
var agentStartAdoptRetry = 200 * time.Millisecond

// resolveAgentStartTodo resolves explicit association or the unambiguous prompt fallback. Inferred IDs that are
// unknown or outside this conversation's task scope are ignored; an explicit one is an authorization/state error.
func (s *Service) resolveAgentStartTodo(ctx context.Context, self, explicit, prompt string) (Todo, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		t, err := s.taskTodoForConversation(ctx, self, explicit)
		if err != nil {
			return Todo{}, fmt.Errorf("todo_id: %w; no agent was started", err)
		}
		if t.ClosedForGood() {
			return Todo{}, fmt.Errorf("todo_id: %s is already done or cancelled; no agent was started", explicit)
		}
		return t, nil
	}
	var candidates []Todo
	for _, id := range dispatchguard.PromptTodoIDs(prompt) {
		if t, err := s.taskTodoForConversation(ctx, self, id); err == nil && !t.ClosedForGood() {
			candidates = append(candidates, t)
		}
	}
	if len(candidates) > 1 {
		ids := make([]string, 0, len(candidates))
		for _, t := range candidates {
			ids = append(ids, t.ID)
		}
		return Todo{}, fmt.Errorf("the prompt names several accessible todos (%s); pass todo_id explicitly; no agent was started", strings.Join(ids, ", "))
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	return Todo{}, nil
}

// failAgentStartTodo records a definite no-start even if the caller's context was cancelled.
func (s *Service) failAgentStartTodo(ctx context.Context, id, reason string, run *db.TodoRun) error {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	return s.failTodo(fctx, id, reason, run)
}

// startResultUnknown: the answer to session.start never came back (the wait ran out or the link dropped while it
// was out), though the node may already have built the session and launched the agent. An offline machine, a
// missing one or a request the node refused is definite and stays an error; rpc.ErrDropped answers the same words
// as rpc.ErrClosed (a relay passes them through), so the rpc.Error message form counts too.
func startResultUnknown(err error) bool {
	if p, ok := errors.AsType[*taskworkspace.Problem](err); ok {
		return p.Code == "operation_unknown"
	}
	var re *rpc.Error
	return nodeDelivered(err) != "none" && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, rpc.ErrClosed) || errors.As(err, &re) &&
		(re.Message == rpc.ErrClosed.Error() || re.Code == proto.CodeStartOutcomeUnknown))
}

// linkStartedAgentTask attaches a confirmed session to its prepared task. If the user closed that card while the start
// was in flight, retain the Agent on the done card for the close loop to retire, for answered and unknown starts alike.
func (s *Service) linkStartedAgentTask(ctx context.Context, task Todo, m Device, cwd, sid, agent string, runs ...*db.TodoRun) (bool, error) {
	err := s.linkPreparedAgentTask(ctx, task, m, cwd, sid, agent, runs...)
	if err == nil {
		s.retractStartUnknown(ctx, task.ID)
		return false, nil
	}
	if !errors.Is(err, db.ErrTodoCompleted) {
		return false, err
	}
	if err := s.linkTodoAgentOfDoneTask(ctx, task.ID, m.ID, sid, task.Title, cwd, agent, runs...); err != nil {
		return true, err
	}
	s.retractStartUnknown(ctx, task.ID)
	return true, nil
}

// sendUnknown reports whether a failed node write may have taken effect. An explicit delivery result takes
// precedence over the transport's words. An uncoded error relayed across the bus keeps only its message.
func sendUnknown(err error) bool {
	if _, ok := errors.AsType[*completedNodeWriteError](err); ok {
		return true // a later validation error describes a different operation
	}
	if err == nil || errors.Is(err, rpc.ErrNotSent) {
		return false
	}
	if _, ok := errors.AsType[*toolnodewait.SilentError](err); ok {
		return true // the request went out and no answer came back in time (tool_node_wait.go)
	}
	switch nodeDelivered(err) {
	case "none":
		return false
	case "unknown", "yes":
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		if re.Code != "" {
			return re.Code == devicewire.CodeDeadline || re.Code == devicewire.CodeNodeClosed
		}
		return noSendAnswer(re.Message)
	}
	return startResultUnknown(err) || noSendAnswer(err.Error())
}

// Only the transport's complete, canonical message substitutes for a lost Go error type.
func noSendAnswer(message string) bool {
	return message == context.DeadlineExceeded.Error() || message == context.Canceled.Error() || message == rpc.ErrClosed.Error()
}

// A node already answered a write successfully, but the manager could not validate or decode the answer.
// Keep the original error for diagnostics without turning it into permission to send again.
type completedNodeWriteError struct{ error }

func (e *completedNodeWriteError) Unwrap() error             { return e.error }
func (*completedNodeWriteError) SessionWriteCompleted() bool { return true }

func tracksNodeWrite(method string) bool {
	return assistantwire.TracksSessionWrite(method) || a2aDeliveryMethod(method)
}

func beforeNodeWrite(method string, err error) error {
	if tracksNodeWrite(method) {
		return rpc.NotSent(err)
	}
	return err
}

func afterNodeWrite(method string, err error) error {
	if err != nil && tracksNodeWrite(method) {
		return &completedNodeWriteError{err}
	}
	return err
}

// nodeMayHaveTaken counts only a delivery the node itself marked as possible or confirmed.
func nodeMayHaveTaken(err error) bool {
	d := nodeDelivered(err)
	return d == "unknown" || d == "yes"
}

func nodeDelivered(err error) string { return callerror.Delivered(err) }

// liveSendWait bounds a send to an agent that runs when the send may reopen its accepted task (agent_send), and the
// owner's message on a task's card: its node types it in at once. A var so tests shorten it.
var liveSendWait = 90 * time.Second

// Unconfirmed starts can use the legacy adoption heuristic. Confirmed
// replacements require an exact session match before reaching this fallback.
func (s *Service) startedWithoutAnswer(ctx context.Context, decision *placement, m Device, launcher, launcherKind, cwd, note, expectID string, knownIDs map[string]bool, task Todo, told, requestedName, nameFrom string, run *db.TodoRun) string {
	confirmed := func(sess proto.Session, source string) string {
		// The machine confirmed this identity even if linking its task fails.
		s.autonomyEngine().SetSessionContentTaint(s.canonical(m.ID), sess.SessionID, autonomy.ContentTaintFromContext(ctx), time.Now())
		decision.markChosen(m.ID, sess.SessionID)
		s.savePlacement(ctx, decision)
		s.agentNaming().NameAgentTabLater(agentnaming.TabNameStart(m.ID, sess, requestedName, nameFrom))
		closed, linkErr := s.linkStartedAgentTask(ctx, task, m, cwd, sess.SessionID, cmp.Or(sess.Agent, launcherKind), run)
		return fmt.Sprintf("Started on %s in %s: session %s (the start took longer than the wait; the session was "+
			"confirmed %s), a task of this conversation (its card is in the conversation; %s).%s",
			m.Name, cwd, sess.SessionID, source, told, note) + startfailure.AgentStartTaskWarning(closed, linkErr)
	}
	if list, err := s.sessions(ctx, m.ID); err == nil {
		for _, sess := range list {
			if sess.CreationID() == task.ID {
				return confirmed(sess, "by its creation id")
			}
		}
	}
	if sess, ok := s.adoptStartedSession(ctx, m, launcher, cwd, expectID, knownIDs, task.ID); ok {
		return confirmed(sess, "from the machine's own list")
	}
	return s.pendingAgentStart(ctx, task, m, cwd, note)
}

func (s *Service) pendingAgentStart(ctx context.Context, task Todo, m Device, cwd, note string) string {
	current, ok := s.todoNow(task.ID)
	closed := ok && current.DoneAt != nil
	if !closed {
		s.signal(superviseSignal{Todo: task.ID, Kind: supervisequeue.SigUnjudged, Key: "start-unknown@" + task.ID, Detail: startUnknownDetail})
	}
	return startfailure.PendingAgentStart(m.Name, cwd, task.ID, note, closed)
}

// knownSessionIDs is the machine's session ids before a start, with the list read; nil ids when the list could not be
// read (no heuristic adoption, though an exact expectID can still be reconciled).
func (s *Service) knownSessionIDs(ctx context.Context, machine string) (map[string]bool, []proto.Session) {
	list, err := s.sessions(ctx, machine)
	if err != nil {
		return nil, list
	}
	ids := make(map[string]bool, len(list))
	for _, sess := range list {
		ids[sess.SessionID] = true
	}
	return ids, list
}

// adoptStartedSession lives in session_adopt.go: exact match on the start's own session id, then a heuristic that
// never takes a session already linked to an open todo.

// ---- ask_user ----

// askUserWait is how long an ask_user card waits for the user. It is longer than the Lark nudge's default wait
// (assistantwire.NudgeAfterDefault), so an owner who is away is nudged while the question still waits (#9); the
// turn that asked is held for as long, which is why the user speaking in the conversation withdraws the question
// (withdrawAskUser), and a message from elsewhere waiting for the conversation makes it let go of the turn
// (ask_release.go). A question nobody answers in it becomes a to-do (ask_todo.go). A variable for the tests.
var askUserWait = 2 * time.Hour

// question is an ask_user waiting for the user: the card the hub shows, and where the answer goes.
type question struct {
	ix          proto.Interaction
	answer      chan proto.Resolution
	answered    bool // under questions.mu: its end was handed to answer, whether or not the call has taken it yet
	sourceFacts string
	// userSpoke is set (under questions.mu) when the question was withdrawn because the user wrote in the conversation.
	userSpoke bool
	// withdrawn and withdrawnReason are set (under questions.mu) when the originating conversation explicitly withdrew
	// its own pending ask_user card through ask_user_withdraw.
	withdrawn       bool
	withdrawnReason string
	// later: asked with wait false (ask_later.go): no call waits on answer, its end is told to the conversation as a
	// message; telling (under questions.mu) while that is being done. A waiting one becomes later when it lets go of
	// its turn (ask_release.go): release is then closed, and the call returns.
	later, telling bool
	// release is closed when a waiting ask_user lets go of its turn because a message waits for the conversation
	// (ask_release.go); nil for any other card. releasing is set (under questions.mu) while that is being done, and
	// releaseCheck is the timer that looks again once the question is old enough to let go.
	release      chan struct{}
	releasing    bool
	releaseCheck *time.Timer
}

// errUserSpoke is what ask returns for a question withdrawn because the user wrote in the conversation.
var errUserSpoke = errors.New("the user wrote in the conversation")

// questions are the questions out to the user, by interaction id: they go to the hub in the snapshot.
type questions struct {
	mu       sync.Mutex
	m        map[string]*question
	terminal decisionbrief.Terminal
	cards    decisionbrief.Book
}

// OwnQuestionOut includes blocking questions even before they reach the fleet.
func (b *questions) OwnQuestionOut(machine, id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, q := range b.m {
		if q != nil && q.ix.SessionID == id && (q.ix.MachineID == "" || q.ix.MachineID == machine) &&
			(!q.later || !q.ix.AskedWithoutWaiting() || q.telling || q.releasing || q.withdrawn || q.answered) {
			return true
		}
	}
	return false
}

func (s *Service) reserveDecision(ctx context.Context, id, todo string, i *decisionbrief.Intent) (func(), error) {
	s.loadAskLater(ctx)
	t, _ := s.todoNow(todo)
	v := cmp.Or(t.Supervision, &Supervision{})
	*i = i.In(ctx, v.Round)
	s.questions.mu.Lock()
	err := s.questions.cards.Reserve(id, *i, time.Now())
	s.questions.mu.Unlock()
	if err != nil {
		return nil, err
	}
	release := func() {
		s.questions.mu.Lock()
		if s.questions.m[id] == nil {
			s.questions.cards.End(id, true, time.Now())
		}
		s.questions.mu.Unlock()
	}
	err = i.History(len(v.Reviews), v.State == todobook.ReviewNeedsUser, time.Now(), func(j int) decisionbrief.Round {
		r := v.Reviews[j]
		recheck := r.RecheckAt
		if a, ok := s.accept.Ask(todo); ok && j == len(v.Reviews)-1 && a.Open(taskFacts(t)) {
			recheck = maxTime(recheck, a.RaisedAt) // back from its supervisor: asking the same again confirms it
		}
		return decisionbrief.ReviewRound(r.DecisionKey, r.At, r.OwnerResponseAt, recheck, r.RestateAt,
			r.OwnerResponse, r.Verdict == todobook.ReviewNeedsUser, r.WithdrewNeedsUser)
	})
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (s *Service) toolAskUser(ctx context.Context, machine, sessionID string, args json.RawMessage) (string, error) {
	now := time.Now()
	a, da, deadline, report := askvalidation.Parse(args, now)
	if err := askvalidation.Check(ctx, args, a, report, func() error {
		return s.maybeRedirectTaskAcceptanceAsk(ctx, sessionID, args)
	}); err != nil {
		return "", err
	}
	private := s.meetingHooks().JustMeNow(machine, sessionID)
	if a.DecisionScope == "internal" && private {
		return "", errors.New("cannot route an internal ask_user during a private (Just me) turn: decide execution details yourself or supply why_owner/owner_action for an owner decision")
	}
	ownerTurn := a.ScopeOmitted && s.asksInOwnerTurn(ctx, machine, sessionID)
	if ownerTurn {
		a = askvalidation.ForOwner(a)
	}
	args, expires, err := askvalidation.StoredInput(args, a, deadline, now, askUserWait)
	if err != nil {
		return "", err
	}
	ix := proto.Interaction{
		ID: "ix_" + randomHex(6), MachineID: machine, SessionID: sessionID, SessionTitle: "Persona", Kind: proto.IxQuestion, CanCancel: true,
		ToolName: "ask_user", ToolInput: args, ContextView: a.ContextView, DecisionClass: cardpolicy.AskUserDecisionClass(a.WhyOwner, a.OwnerAction),
		CreatedAt: now.UTC(), ExpiresAt: expires.UTC(),
	}
	if err := askvalidation.Populate(ctx, &ix, a, da, deadline, s.lang(ctx), s.location(ctx), s.bindExplicitAskTodo); err != nil {
		return "", err
	}
	sessionRow, hasSessionRow := s.session(ctx, machine, sessionID)
	if hasSessionRow {
		ix.Cwd = sessionRow.Cwd
		if sessionRow.Assistant && !private && !ownerTurn && sessionID != s.settings(ctx).Main && cardpolicy.OwnersOwnCard(ix, "") {
			if turn := s.permissionTurnInput(ctx, ix); turn.err == nil && !turn.owner {
				ix.Delegate = cardpolicy.WithOwnerReason(ix.Delegate, i18n.T(s.lang(ctx), "assistant-supervisors.owner_decision"))
			}
		}
	}
	ix = s.resolveAskUserSessionTitle(ctx, ix, sessionRow, hasSessionRow)
	if decisionbrief.AskUserRequired(a.DecisionScope, a.OwnerAction) {
		if ix.TodoID == "" {
			ix = s.bindInteractionTodo(ctx, ix)
		}
		intent := decisionbrief.AskIntent(ix)
		release, err := s.reserveDecision(ctx, ix.ID, string(ix.TodoID), &intent)
		if err != nil {
			return "", err
		}
		defer release()
	}
	// An owner-facing linked card is the task's owner wait; internal execution questions are the supervisor's own.
	if a.TodoID != "" && ix.TodoID != "" && a.DecisionScope != "internal" && len(a.Questions) > 0 {
		s.registerAskUserOwnerWait(ctx, string(ix.TodoID), ix.ID, a.Questions[0].Question)
	}
	if questionOwnerSource(ix) != "" {
		if err := s.promoteSupervision(sessionID); err != nil {
			return "", err
		}
	}
	asked := prompts.QuestionAskedLater{ID: ix.ID, Internal: cardpolicy.InternalQuestion(ix), Until: ix.ExpiresAt.In(s.location(ctx)).Format("01-02 15:04")}
	asked.ScopeOmitted = asked.Internal && a.ScopeOmitted // the caller is told how it was read, and can say otherwise
	if a.Wait != nil && !*a.Wait {
		text, err := s.askLaterStart(ctx, ix)
		if err == nil && asked.ScopeOmitted {
			text = prompts.RenderQuestionAskedLater(asked)
		}
		return text, err
	}
	r, err := s.ask(ctx, ix)
	if errors.Is(err, errUserSpoke) {
		return prompts.RenderQuestionUserSpoke(), nil
	}
	if errors.Is(err, errWithdrawnByOrigin) {
		return askUserWithdrawnResult(ix.ID, r.Reason), nil
	}
	if errors.Is(err, errReleased) { // a message waits for the conversation, or nobody reviewed it: the card stays up, unwaited (ask_release.go)
		return prompts.RenderQuestionReleased(asked), nil
	}
	if err != nil {
		return "", err
	}
	if r.Cancel {
		if questionOwnerSource(ix) == "" {
			return "The internal question was cancelled. Nothing was authorized.", nil
		}
		return prompts.RenderQuestionCancelled(), nil
	}
	if s.askExpiredResolution(ix, r) && questionOwnerSource(ix) == "" {
		return prompts.RenderInternalQuestionEnded(true, asked.ScopeOmitted), nil
	}
	if s.askExpiredResolution(ix, r) { // nobody answered in time: it waits as a to-do (ask_todo.go)
		t, err := s.askExpired(context.WithoutCancel(ctx), ix)
		if err == nil {
			return s.askExpiredResult(context.WithoutCancel(ctx), ix, t, deadline), nil
		}
		s.logf("ask_user %s: expired, and no to-do could be made: %v", ix.ID, err)
	}
	if r.Dismiss || len(r.Answers) == 0 {
		if questionOwnerSource(ix) == "" {
			return prompts.RenderInternalQuestionEnded(false, asked.ScopeOmitted), nil
		}
		return "The user did not answer (dismissed or timed out). Don't go ahead with what you asked about; say what is waiting for them.", nil
	}
	return askround.AnsweredText(ix, r), nil
}

// ask puts ix on the phone (the snapshot's interactions: the hub shows it like any agent's card, pushes it and
// expires it) and waits for the answer (Action); when ctx ends first the question is withdrawn. An ask_user question
// may instead let go of the turn while a message waits for its conversation (errReleased, ask_release.go): its card
// then stays up, and its end is told to the conversation as a message.
func (s *Service) ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	if err := mcpdedup.StartCodeApproval(ctx); err != nil {
		return proto.Resolution{}, err
	}
	if mcpdedup.CodeWriteHash(ctx) != "" {
		deadline := ix.ExpiresAt
		if deadline.IsZero() {
			deadline = time.Now().Add(s.notifyTimings().hookTimeout())
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	resume := mcpwaitreport.PushInteraction(ctx, ix)
	defer resume()
	ix = s.OwnCard(ctx, ix)
	s.cardAsks.Store(ix.ID, cmp.Or(cardSourceOf(ctx), ownCardSource(ix))) // what its push is counted as (card_layers.go)
	defer s.cardAsks.Delete(ix.ID)
	q := &question{ix: ix, answer: make(chan proto.Resolution, 1), sourceFacts: outboundvoice.SourceFactsFromContext(ctx)}
	if ix.ToolName == "ask_user" && ix.Kind == proto.IxQuestion {
		q.release = make(chan struct{})
	}
	s.questions.mu.Lock()
	if s.questions.m == nil {
		s.questions.m = map[string]*question{}
	}
	s.questions.m[ix.ID] = q
	s.questions.mu.Unlock()
	s.publish(context.WithoutCancel(ctx))
	mcpdedup.ReportCodeApproval(ctx, ix)
	defer func() {
		s.questions.mu.Lock()
		if q.releaseCheck != nil {
			q.releaseCheck.Stop()
		}
		if !q.later { // one that let go of its turn stays out until its end is told (ask_later.go)
			delete(s.questions.m, ix.ID)
		}
		s.questions.mu.Unlock()
		s.publish(context.WithoutCancel(ctx))
	}()
	if q.release != nil {
		go s.releaseHeldAsks(ix.SessionID) // a message may be waiting behind this turn already
	}
	select {
	case r := <-q.answer:
		s.questions.mu.Lock()
		spoke := q.userSpoke
		withdrawn := q.withdrawn
		reason := q.withdrawnReason
		s.questions.mu.Unlock()
		if spoke && r.Dismiss && r.Reason == proto.DismissedInChat { // not an answer that got in first
			return r, errUserSpoke
		}
		if withdrawn && r.Cancel {
			r.Reason = reason
			return r, errWithdrawnByOrigin
		}
		return r, nil
	case <-q.release:
		return proto.Resolution{}, errReleased
	case <-ctx.Done():
		return proto.Resolution{}, ctx.Err()
	}
}

// withdrawWaitingCards dismisses blocking ask_user and todo_delete cards so the conversation can handle new input.
// A question that let go of its turn is still available to answer.
func (s *Service) withdrawWaitingCards(session string) {
	if session == "" {
		return
	}
	s.questions.mu.Lock()
	var mine []*question
	for _, q := range s.questions.m {
		tool := q.ix.ToolName
		if q.ix.SessionID == session && (tool == "ask_user" || tool == "todo_delete") && !q.userSpoke && !q.withdrawn && !q.later {
			q.userSpoke = true
			mine = append(mine, q)
		}
	}
	s.questions.mu.Unlock()
	r := proto.Resolution{Dismiss: true, Reason: proto.DismissedInChat}
	for _, q := range mine {
		// The card is on the phone through the interaction queue, which hands the dismissal back to the question; before
		// it got there (or with no queue) the question is handed the dismissal directly.
		if err := s.resolve(q.ix.ID, r); err != nil {
			s.questions.mu.Lock()
			q.handLocked(r)
			s.questions.mu.Unlock()
		}
	}
}

// handLocked hands the waiting call its end r; false when it has one already. Under questions.mu.
func (q *question) handLocked(r proto.Resolution) bool {
	if q.answered || q.answer == nil {
		return false
	}
	q.answered = true
	q.answer <- r // one slot, and this is the only send
	return true
}

// pendingQuestions are the questions out to the user, oldest first: the ones a call waits on, and the ones asked
// without waiting (those a manager before this one left are read back first, ask_later.go).
func (s *Service) pendingQuestions() []proto.Interaction {
	s.loadAskLater(context.Background())
	s.questions.mu.Lock()
	out := []proto.Interaction{}
	for _, q := range s.questions.m {
		out = append(out, q.ix)
	}
	s.questions.mu.Unlock()
	// Prepared assistant approvals use the interaction queue so clarification
	// can release the original tool without resolving the card.
	for _, v := range s.fleet.cards.Views() {
		if v.HasPrepared() {
			out = append(out, v.Ix())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// Action takes the user's answer to one of the questions out, or to a card about an agent's turn (agents_work_act.go)
// (op answer, the answer a proto.Resolution).
func (s *Service) Action(ctx context.Context, a Action) (ActionResult, error) {
	if a.Op != "answer" {
		return ActionResult{}, fmt.Errorf("unknown op %q", a.Op)
	}
	var r proto.Resolution
	if len(a.Answer) > 0 {
		if err := json.Unmarshal(a.Answer, &r); err != nil {
			return ActionResult{}, err
		}
	}
	r.Pending, r.ApprovalID, r.EditedFrom = false, "", "" // only internal detachable-hook release/grant sets pending/approval_id/edited_from
	if mine, err := s.sessionReviewAction(ctx, a.InteractionID, r); mine {
		return ActionResult{OK: err == nil}, err
	}
	if mine, err := s.toolLoopAnswer(ctx, a.InteractionID, r); mine {
		return ActionResult{OK: err == nil}, err
	}
	if mine, err := s.workAnswer(ctx, a.InteractionID, r); mine {
		return ActionResult{OK: err == nil}, err
	}
	if card, ok := s.fleet.cards.View(a.InteractionID); ok && card.HasPrepared() {
		if !r.Cancel {
			s.ownerHeard(card.SessionID())
		}
		err := s.resolveAnswerAt(ctx, a.InteractionID, r, true, nil, nil, nil)
		return ActionResult{OK: err == nil}, err
	}
	s.questions.mu.Lock()
	q := s.questions.m[a.InteractionID]
	if q == nil {
		s.questions.mu.Unlock()
		return ActionResult{}, errGone(a.InteractionID)
	}
	ix, sourceFacts := q.ix, q.sourceFacts // letting go of the turn changes q.ix (releaseAsk)
	s.questions.mu.Unlock()
	if r.Cancel && (ix.Kind != proto.IxQuestion || !ix.CanCancel || !r.IsQuestionCancel()) {
		return ActionResult{}, cardanswer.ErrInvalidQuestionCancel
	}
	if !cardanswer.EditedAnswerAllowed(ix, r, outboundtext.MaxMessageBytes) {
		return ActionResult{}, cardanswer.ErrInvalidEditedAnswer
	}
	if err := cardanswer.ValidateSenderSelection(ix, r); err != nil {
		return ActionResult{}, err
	}
	if err := outboundvoice.ValidateVoiceGateResolution(ix, r, sourceFacts); err != nil {
		return ActionResult{}, err
	}
	r = honest(ix, r)
	if err := s.ledgerCardDecisions(ctx, ix, r, "resolved"); err != nil {
		return ActionResult{}, err
	}
	// Manager-owned ask_user cards answered through Action (the phone bridge and direct action calls) also record the
	// task decision and clear/wake the task's owner wait; the entries ledger above is recorded strictly here, so only
	// the todo-decision half runs. The fleet resolve path calls cardDecisions from InteractionResolved.
	s.recordCardTodoDecisions(ctx, ix, r, "resolved")
	if !r.Cancel {
		s.ownerHeard(ix.SessionID) // the owner's answer is their word in that conversation (ownerHeard)
	}
	// Whether a call waits on it is read, and the answer handed to that call, under the lock a question that lets go of
	// its turn takes to do so (ask_release.go): the answer goes to the call or is told as a message, never lost between.
	s.questions.mu.Lock()
	if !q.later {
		if q.handLocked(r) && q.ix.ToolName == "ask_user" && !q.withdrawn {
			status := endStatus(r)
			if s.askExpiredResolution(q.ix, r) {
				status = "expired"
			}
			s.questions.recordTerminalLocked(q.ix, status, "")
		}
		s.questions.mu.Unlock()
		return ActionResult{OK: true}, nil
	}
	if q.withdrawn && r.Cancel {
		delete(s.questions.m, a.InteractionID)
		s.questions.mu.Unlock()
		s.publish(context.WithoutCancel(ctx))
		return ActionResult{OK: true}, nil
	}
	s.questions.mu.Unlock()
	// Asked without waiting, or no longer holding its turn: its end goes to the conversation as a message (ask_later.go).
	err := s.askLaterEnded(ctx, q, r)
	return ActionResult{OK: err == nil}, err
}

// ---- agents ----

// machineByName is the machine by its id, else by its name or ssh alias (any case).
func (s *Service) machineByName(ctx context.Context, id string) (Device, bool) {
	return machineNamed(s.devices(ctx), id)
}

// machineNamed is machineByName in a machine list already read. Empty and ambiguous queries match nothing.
func machineNamed(devices []Device, id string) (Device, bool) {
	return assistantwire.FindMachine(devices, id)
}

func (s *Service) machineIDs(ctx context.Context) string {
	return assistantwire.MachineIDs(s.devices(ctx))
}

// agentCallerSpace uses the calling conversation on its own machine. Calls without
// a snapshot use only the node-attested launch directory, if available.
func (s *Service) agentCallerSpace(ctx context.Context, machine, self string) string {
	space, _ := s.callerSpaceKnown(ctx, machine, self, false)
	return space
}

// callerSpaceKnown is agentCallerSpace and whether it could be told: a space seat's, its session's or an attested cwd's;
// with notice, an offline logical placeholder with no space is told by its noted space alone (#35196).
func (s *Service) callerSpaceKnown(ctx context.Context, machine, self string, notice bool) (string, bool) {
	if seat, _ := s.activeSupervisor(ctx, self); seat.IsSpace() {
		return seat.Space, true
	}
	if self != "" && machine != "" {
		if c, ok := s.callerSpaceSession(ctx, machine, self); ok {
			if notice && runSpace(c) == "" && s.logicalHistory().IsLogicalOfflineRow(c) {
				return s.logicalHistory().LogicalRowSpace(ctx, c) // unknown without one
			}
			return runSpace(c), true // a space's subdirectories count for the tools' access boundary
		}
		cwd := s.callerCwd(ctx, machine, self)
		return runSpace(proto.Session{Cwd: cwd}), cwd != ""
	}
	return "", false
}

// noticePrivate: lead's notice in space slug is masked; with none (a direction seat), its conversation's, unknown private.
func (s *Service) noticePrivate(ctx context.Context, slug, lead string) bool {
	if slug != "" {
		return s.privateSupervisor(ctx, slug)
	}
	machine, id := s.directionMachineNow(ctx, lead), lead
	if d := s.directions().Of(lead); d != nil && d.Outside != nil { // no conversation: its outside session's, main with none
		if machine, id = d.Outside.MachineID, d.Outside.SessionID; id == "" {
			return false
		}
	}
	space, known := s.callerSpaceKnown(ctx, machine, id, true)
	return !known || s.privateSupervisor(ctx, space)
}

// findAgent resolves a full id, prefix, or exact session alias without a specific caller scope (for internal manager
// lookups). Tool entry points use findAgentFor, which authorizes access through custody.Authorize (design 3.3.3 / G7).
func (s *Service) findAgent(ctx context.Context, machine, id string) (Device, proto.Session, error) {
	return s.findAgentFor(ctx, "", "", machine, id, custody.ActionRead())
}

// findAgentFor is the single agent lookup used by read, send, modes, interrupt, archive, switch, and supervise tools
// (design section 3.3.3 / G7). Custody ancestors, the space lead, and main resolve their covered agents regardless of
// working directory; other callers fall back to their own space default. Isolated tracks (DenyMainRead) never cross
// space boundaries for read/list/send/modes. When no eligible cached row matches, it propagates list errors and probes
// the live node so a lagging hub cache returns an unknown-state error rather than claiming "no agent".
func (s *Service) findAgentFor(ctx context.Context, callerMachine, callerSession, machine, id string, action custody.Action) (Device, proto.Session, error) {
	id = strings.TrimSpace(id)
	if len(id) < 6 {
		return Device{}, proto.Session{}, fmt.Errorf("session_id is required (at least its first 8 characters)")
	}
	callerSpace := ""
	if callerSession != "" {
		callerSpace = s.agentCallerSpace(ctx, callerMachine, callerSession)
	}
	var found *Device
	var session proto.Session
	var aliasDev *Device
	var aliasSess proto.Session
	aliasMatches := 0
	filteredOut := false
	var listErrDev Device
	var listErr error
	var searched []Device
	var wantMachine Device
	var hasWantMachine bool
	if machine != "" {
		wantMachine, hasWantMachine = s.machineByName(ctx, machine)
	}
	for _, m := range s.devices(ctx) {
		if ctx.Err() != nil {
			return Device{}, proto.Session{}, ctx.Err()
		}
		if machine != "" {
			if !hasWantMachine || wantMachine.ID != m.ID {
				continue
			}
		}
		searched = append(searched, m)
		list, err := s.sessions(ctx, m.ID)
		if err != nil {
			if !errors.Is(err, ErrNoDevice) && listErr == nil {
				listErrDev, listErr = m, err
			}
			continue
		}
		for _, c := range list {
			if ctx.Err() != nil {
				return Device{}, proto.Session{}, ctx.Err()
			}
			matchesID := c.SessionID == id || strings.HasPrefix(c.SessionID, id)
			matchesAlias := !matchesID && slices.Contains(c.Aliases(), id)
			if !matchesID && !matchesAlias {
				continue
			}
			if c.HiddenByDirectory() {
				filteredOut = true
				continue
			}
			if callerSession != "" {
				if c.IsDeleted() {
					filteredOut = true
					continue
				}
				targetSpace := runSpace(c)
				if targetSpace != "" && targetSpace != callerSpace && s.trackPolicy(ctx, targetSpace).DeniesMainRead() &&
					(action == custody.ActionList() || action == custody.ActionRead() || action == custody.ActionSend() || action == custody.ActionModes()) {
					filteredOut = true
					continue
				}
				access := s.custodyAuthorize(ctx, callerMachine, callerSession, m.ID, c.SessionID, targetSpace, action)
				if !access.Allows() && targetSpace != callerSpace {
					filteredOut = true
					continue
				}
			}
			if matchesID {
				if found != nil {
					return Device{}, proto.Session{}, fmt.Errorf("session_id %s is ambiguous; use the full id and machine", id)
				}
				found, session = &m, c
			} else {
				aliasMatches++
				aliasDev, aliasSess = &m, c
			}
		}
	}
	if found != nil {
		return *found, session, nil
	}
	if aliasMatches == 1 {
		return *aliasDev, aliasSess, nil
	}
	if aliasMatches > 1 {
		return Device{}, proto.Session{}, fmt.Errorf("session_id %s is ambiguous; use the full id and machine", id)
	}
	// Keep privacy-space and hidden-directory filtering opaque: never probe the node
	// when the session matched in the cache only inside an ineligible space or directory.
	if filteredOut {
		return Device{}, proto.Session{}, fmt.Errorf("no agent %s (use agents_list)", id)
	}
	if listErr != nil {
		return Device{}, proto.Session{}, agentListUnavailableErr(cmp.Or(listErrDev.Name, listErrDev.ID), id, listErr)
	}
	for _, m := range searched {
		if ctx.Err() != nil {
			return Device{}, proto.Session{}, ctx.Err()
		}
		if s.probeUnlistedSession(ctx, m.ID, id, true) != sessionPresenceMissing {
			return Device{}, proto.Session{}, agentStateUnknownErr(cmp.Or(m.Name, m.ID), id)
		}
	}
	return Device{}, proto.Session{}, fmt.Errorf("no agent %s (use agents_list)", id)
}

func (s *Service) describeAgents(ctx context.Context, state, machine, query string, spaces ...string) string {
	return s.describeAgentsFor(ctx, "", "", state, machine, query, "", spaces...)
}

func (s *Service) describeAgentsFor(ctx context.Context, callerMachine, self, state, machine, query, scopeArg string, spaces ...string) string {
	return s.describeAgentsPage(ctx, callerMachine, self, state, machine, query, scopeArg, 0, 0, 0, spaces...)
}

const userNeedsYou = "user_needs_you"

func countedAgentRows(sessions []proto.Session, cards []proto.Interaction) map[[2]string]bool {
	fleetcountadapt.AttachViews(sessions, func(*proto.Session) bool { return false }, cards)
	counted := make(map[[2]string]bool)
	for _, session := range sessions {
		if view := session.View(); view != nil && view.Counted {
			counted[[2]string{session.MachineID, session.SessionID}] = true
		}
	}
	return counted
}

func (s *Service) describeAgentsPage(ctx context.Context, callerMachine, self, state, machine, query, scopeArg string, limit, offset, maxBytes int, spaces ...string) string {
	explicitSpace := len(spaces) > 0
	callerSpace := ""
	if explicitSpace {
		callerSpace = spaces[0]
	} else if self != "" {
		callerSpace = s.agentCallerSpace(ctx, callerMachine, self)
	}
	scope := strings.ToLower(strings.TrimSpace(scopeArg))
	if scope == "" {
		seat, _ := s.spaceSupervisorOf(ctx, callerSpace)
		switch {
		case self == "" || s.isMain(ctx, self):
			scope = "all"
		case callerSpace != "" && seat.ID == self:
			scope = "space"
		case callerSpace != "":
			scope = "default_space"
		default:
			scope = "all"
		}
	}
	if state == "" {
		state = "active"
	}
	now := time.Now()
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	_ = s.call(ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &res)
	type pendingCard struct {
		id         string
		text       string
		folded     bool
		delegating bool
		source     [2]string
	}
	pendingOwn := map[[2]string][]pendingCard{}
	pendingFolded := map[[2]string][]pendingCard{}
	folded := map[[2]string]bool{}
	var badgeCards []proto.Interaction
	for _, ix := range res.Interactions {
		if orcaOwnerItemCard(ix) {
			continue // the owner answers this themselves; listing its id invites an answer that is refused
		}
		if sp := identity.SpaceAt(ix.Cwd); sp != "" && sp != callerSpace && s.trackPolicy(ctx, sp).DeniesMainRead() {
			continue
		}
		if state == userNeedsYou {
			badgeCards = append(badgeCards, ix)
			if ix.Delegating || ix.MirrorOf != "" || !ix.NeedsAnswer() {
				continue
			}
		}
		what := ix.Summary
		if ix.Kind == proto.IxQuestion && len(ix.Questions) > 0 {
			what = "提问：" + questionSummary(ix)
		} else if ix.Kind == proto.IxPlan {
			what = "计划待审批：" + planTitle(ix.Plan)
		} else if ix.Kind == proto.IxPermission {
			what = "要授权 " + ix.ToolName + "：" + ix.Summary
		} else if ix.Kind == proto.IxScreen {
			what = "终端对话框等你处理"
			if safeScreenDialog(ix) {
				what = "终端对话框：" + ownercard.TerminalQuestionText(ix) // i18n-ignore: agents_list output for the model
			}
		}
		source := [2]string{ix.MachineID, ix.SessionID}
		// The id goes after the clip: a long request must not cut it off, or interaction_answer has nothing to answer.
		id := " (interaction_id=" + ix.ID + ")"
		cardText := clip(what, max(400-utf8.RuneCountInString(id), 1)) + id
		pendingOwn[source] = append(pendingOwn[source], pendingCard{id: ix.ID, text: cardText, delegating: ix.Delegating, source: source})
		isFolded := ix.FoldedUnder != "" && (ix.FoldedUnder != ix.SessionID || (ix.FoldedUnderMachineID != "" && ix.FoldedUnderMachineID != ix.MachineID))
		if isFolded {
			folded[source] = false // include a folded card on its parent only after checking its own session
			k := [2]string{cmp.Or(ix.FoldedUnderMachineID, ix.MachineID), ix.FoldedUnder}
			pendingFolded[k] = append(pendingFolded[k], pendingCard{id: ix.ID, text: cardText, folded: true, delegating: ix.Delegating, source: source})
		}
	}
	type row struct {
		m Device
		c proto.Session
	}
	var rows []row
	var legacySessions []proto.Session
	listedSet := map[[2]string]bool{}
	var offline, unresponsive []string
	inventory, inventoryErr := s.deviceInventoryWithErr(ctx)
	if inventoryErr != nil {
		return "Computer status unavailable. Retry the check later."
	}
	want, wanted := machineNamed(inventory.Devices, machine)
	callerIsLead := callerSpace != "" && self != "" && !s.isMain(ctx, self) && s.canGovern(ctx, self, supervisionstore.NewTarget(callerSpace, "", ""))
	var callerRecord custodyadapt.Record
	if self != "" {
		callerRecord = s.custodyCallerRecord(ctx, callerMachine, self)
	}
	for _, m := range inventory.Devices {
		if ctx.Err() != nil {
			return ""
		}
		if machine != "" && (!wanted || want.ID != m.ID) {
			continue
		}
		var card *proto.Machine
		var sample *proto.MetricSample
		if s.devs != nil {
			card, sample, _ = s.devs.MachineResources(m.ID)
		}
		list, muted, listErr := s.sessionsMuted(ctx, m.ID)
		if stale, silent := s.silentNode(m, sample, now); stale {
			unresponsive = append(unresponsive, fmt.Sprintf("%s (nothing reported for %s)", m.Name, silent.Round(time.Second)))
		} else if placementrank.StatusTimedOut(m, card) {
			unresponsive = append(unresponsive, m.Name+" (status timed out)")
		} else if !m.Online && !m.Reachable {
			offline = append(offline, m.Name)
		} else if apierr.NodeCode(listErr) == "timeout" {
			unresponsive = append(unresponsive, m.Name+" (session list timed out)")
		}
		for _, c := range list {
			if ctx.Err() != nil {
				return ""
			}
			if c.HiddenByDirectory() || c.IsDeleted() {
				continue
			}
			targetSpace := runSpace(c)
			if targetSpace != "" && targetSpace != callerSpace && s.trackPolicy(ctx, targetSpace).DeniesMainRead() {
				continue
			}
			source := [2]string{m.ID, c.SessionID}
			if state == userNeedsYou && (c.View() == nil || c.FoldedUnder() != "") {
				c.MachineID = m.ID
				legacySessions = append(legacySessions, c)
			}
			if c.FoldedUnder() != "" && (!explicitSpace || targetSpace == callerSpace) {
				if _, tracked := folded[source]; tracked {
					folded[source] = true
				}
			}
			if c.Assistant || s.isBackgroundSession(ctx, c.SessionID) {
				continue
			}
			var main string
			var facts custodyadapt.Facts
			isFolded := c.FoldedUnder() != ""
			needCustody := self != "" || c.IsSubagent || isFolded || c.IsCodexSubagent() || (scope == "space" && callerSpace != "" && targetSpace != callerSpace)
			if needCustody {
				main, facts = s.custodyFacts(ctx, m.ID, c.SessionID)
				if ctx.Err() != nil {
					return ""
				}
			}
			target := custodyadapt.Record{Kind: db.CustodyParentAgent, Machine: m.ID, Session: c.SessionID}
			if !supervisionstore.IncludeAgentByCustody(&facts, main, callerRecord, target, self != "", callerIsLead, explicitSpace, c.IsSubagent, isFolded, c.IsCodexSubagent(), scope, callerSpace, targetSpace, func(id string) (string, bool) { return s.selfSpace(ctx, id) }) {
				continue
			}
			c.State = c.FoldedState()
			// Archived ones are out of the apps' lists: only "archived" lists them, and "all" with them marked.
			switch state {
			case "all":
			case userNeedsYou:
				if c.Quiet || muted[c.SessionID] || c.FoldedUnder() != "" || c.IsSubagent {
					continue
				}
				if view := c.View(); view != nil && !view.Counted {
					continue
				}
			case "archived":
				if !c.Archived {
					continue
				}
			case "active":
				if st := agentsListState(c); st != proto.StateNeedsYou && st != proto.StateWorking && st != proto.StateUnread &&
					!unverifiedAgyTurn(c) && !c.AwaitsReply {
					continue // a seen one still asking the user is active too (#5096)
				}
			case "done":
				if snapshotAgentGroup(c, now) != snapshotAgentDone || muted[c.SessionID] {
					continue
				}
			case "muted":
				if snapshotAgentGroup(c, now) == snapshotAgentOutside || !muted[c.SessionID] {
					continue
				}
			default:
				if agentsListState(c) != state {
					continue
				}
			}
			if c.Archived && state != "all" && state != "archived" {
				continue
			}
			if query != "" {
				hay := strings.ToLower(c.Title + " " + c.Cwd + " " + c.SpaceName + " " + c.SlotName)
				if !strings.Contains(hay, strings.ToLower(query)) {
					continue
				}
			}
			rows = append(rows, row{m, c})
			listedSet[source] = true
		}
	}
	// When machine filtering skipped a cross-machine child's machine, verify folded approvals
	// belonging to included parent rows so agents_list(machine=<parent>) keeps their interaction_ids.
	if machine != "" && wanted && len(folded) > 0 {
		needMachines := map[string]bool{}
		for _, r := range rows {
			for _, p := range pendingFolded[[2]string{r.m.ID, r.c.SessionID}] {
				if p.folded && !folded[p.source] && p.source[0] != want.ID {
					needMachines[p.source[0]] = true
				}
			}
		}
		for childMid := range needMachines {
			list, _, _ := s.sessionsMuted(ctx, childMid)
			for _, c := range list {
				if c.HiddenByDirectory() || c.IsDeleted() {
					continue
				}
				targetSpace := runSpace(c)
				if targetSpace != "" && targetSpace != callerSpace && s.trackPolicy(ctx, targetSpace).DeniesMainRead() {
					continue
				}
				if source := [2]string{childMid, c.SessionID}; c.FoldedUnder() != "" {
					if _, tracked := folded[source]; tracked {
						folded[source] = true
						if state == userNeedsYou {
							c.MachineID = childMid
							legacySessions = append(legacySessions, c)
						}
					}
				}
			}
		}
	}
	if state == userNeedsYou {
		counted := countedAgentRows(legacySessions, badgeCards)
		rows = slices.DeleteFunc(rows, func(candidate row) bool {
			return candidate.c.View() == nil && !counted[[2]string{candidate.m.ID, candidate.c.SessionID}]
		})
	}
	order := map[string]int{proto.StateNeedsYou: 0, proto.StateWorking: 1, proto.StateUnread: 2, proto.StateIdle: 3}
	sort.SliceStable(rows, func(i, j int) bool {
		oi, oj := order[agentsListState(rows[i].c)], order[agentsListState(rows[j].c)]
		if oi != oj {
			return oi < oj
		}
		return rows[i].c.UpdatedAt.After(rows[j].c.UpdatedAt)
	})
	rowTexts := make([]string, 0, len(rows))
	for _, r := range rows {
		var b strings.Builder
		c := r.c
		rowKey, hasUserCard := [2]string{r.m.ID, c.SessionID}, false
		cards := append([]pendingCard(nil), pendingOwn[rowKey]...)
		for _, p := range pendingFolded[rowKey] {
			if (!p.folded || folded[p.source]) && !listedSet[p.source] {
				cards = append(cards, p)
			}
		}
		for _, p := range cards {
			if !p.delegating {
				hasUserCard = true
				break
			}
		}
		held := todoruntime.AgentsListRowHeld(c, len(cards), hasUserCard)
		fmt.Fprintf(&b, "- [%s] %s · machine=%s session_id=%s · %s", todoruntime.AgentsListLabel(c, held, stateNames), agentLabel(c), r.m.ID, c.SessionID, c.Cwd)
		if c.SourceKind != "" {
			fmt.Fprintf(&b, " · source=%s instance=%s", c.SourceKind, c.SourceInstanceID)
			if c.Capabilities == nil || !c.Capabilities.Send {
				fmt.Fprintf(&b, " · 仅查看：%s", c.ReadOnlyReason)
			}
		}
		if c.Archived {
			b.WriteString(" · archived")
			if by := formatArchiveSourceText(c.ArchiveSource()); by != "" {
				fmt.Fprintf(&b, " (%s)", by)
			}
			if c.ArchiveChangedAt != nil && !c.ArchiveChangedAt.IsZero() {
				fmt.Fprintf(&b, " · archived_at=%s", c.ArchiveChangedAt.UTC().Format(time.RFC3339))
			}
		}
		if c.Launcher != "" && c.SourceKind == "" && !c.Assistant { // what agent_switch moves it from (agent_switch.go)
			fmt.Fprintf(&b, " · launcher=%s", c.Launcher)
			if c.OffLauncher { // its claude was resumed without Persona's command (#11792)
				fmt.Fprintf(&b, " (off_launcher: started on it, but its claude now runs without Persona's start command, "+
					"e.g. herdr's bare resume after a restart, so not on %s; agent_switch to %s brings it back)", c.Launcher, c.Launcher)
			}
		}
		if to := agentswitch.New(agentSwitchHost{s}, &s.switchQ).QueuedLauncher(r.m.ID, c.SessionID); to != "" { // agents_switch queued it for the end of its turn
			fmt.Fprintf(&b, " · switch_queued=%s", to)
		}
		if reset, ok := limitwait.UsageLimitReset(c); ok { // stopped on its subscription's usage limit (limitwait)
			fmt.Fprintf(&b, " · usage_limit resets_at=%s", reset.Format(time.RFC3339))
		} else if c.TurnErrorKind == proto.TurnErrorUsageLimit && c.TurnError != "" {
			b.WriteString(" · usage_limit")
		}
		if upstreamRow(c) { // stalled on an exhausted upstream pool or consecutive 5xx turns (fleet_upstream.go, #13372)
			b.WriteString(" · upstream_unavailable")
			if n := s.fleet.list.UpstreamAttempts(r.m.ID, c); n > 1 {
				fmt.Fprintf(&b, " attempts=%d", n)
			}
		} else if c.TurnError != "" && c.TurnErrorCode == proto.TurnErrorCapacityUnavailable {
			b.WriteString(" · capacity_unavailable")
			if c.Work != nil && !c.Work.WakeAt.IsZero() {
				fmt.Fprintf(&b, " retry_at=%s", c.Work.WakeAt.UTC().Format(time.RFC3339))
			}
		}
		if !c.UpdatedAt.IsZero() {
			fmt.Fprintf(&b, " · %s", ago(c.UpdatedAt))
		}
		if mode := ultracodeState(c.Ultracode); mode != "" {
			fmt.Fprintf(&b, " · ultracode=%s", mode)
		}
		if c.Loop != nil {
			b.WriteString(" · /loop")
		}
		if n := c.BlockingBackgroundCount(); n > 0 {
			fmt.Fprintf(&b, " · 后台任务 %d", n)
		}
		if state == "done" {
			b.WriteString(" · work=done")
		}
		if state == "muted" {
			b.WriteString(" · muted")
		}
		b.WriteString("\n")
		// The work conclusion, where the snapshot gives a count and this filter for the rows (done, muted, and unread
		// since #16606): what the row said there is read here.
		if (state == "done" || state == "muted" || state == proto.StateUnread) && c.Work != nil && c.Work.Phase != proto.WorkWorking && c.Work.Line != "" {
			fmt.Fprintf(&b, "    结论：%s\n", clip(oneLine(c.Work.Line), 200)) // i18n-ignore: agents_list output for the model, as the lines around it
		}
		for _, w := range taskapp.SnapshotRunningWorkflows(c, now) { // its turn ended to wait for them: not done (#2935)
			fmt.Fprintf(&b, "    后台 workflow 在跑（在等它的结果，没做完）：%s\n", prompts.RenderSnapshotWorkflow(w))
		}
		seenCards := map[string]bool{}
		for _, p := range cards {
			if !seenCards[p.id] {
				seenCards[p.id] = true
				b.WriteString(todoruntime.AgentsListCardLine(p.delegating, p.text))
			}
		}
		if c.AwaitsReply && c.Asks != "" {
			fmt.Fprintf(&b, "    在问你、还没回：%s\n", c.Asks) // i18n-ignore: agents_list output for the model, as the lines around it
		}
		if upstreamRow(c) {
			fmt.Fprintf(&b, "    上游异常：%s\n", clip(oneLine(c.TurnError), 300)) // i18n-ignore: agents_list output for the model, as the lines around it
		}
		// Why it waits, while it does (a dialog's first line, a host's reason), as the apps' rows show it; else its last words.
		if last := c.LastText; !held && c.State == proto.StateNeedsYou && strings.TrimSpace(c.AttentionReason) != "" {
			fmt.Fprintf(&b, "    最后说：%s\n", clip(oneLine(c.AttentionReason), 200))
		} else if last != "" {
			fmt.Fprintf(&b, "    最后说：%s\n", clip(oneLine(last), 200))
		}
		rowTexts = append(rowTexts, b.String())
	}
	var footer strings.Builder
	if len(rowTexts) == 0 {
		footer.WriteString("No agents match.\n")
	}
	if len(offline) > 0 {
		fmt.Fprintf(&footer, "(offline machines: %s)\n", strings.Join(offline, ", "))
	}
	if len(unresponsive) > 0 { // the link is up but the node is not answering: its agents' states below may be old
		fmt.Fprintf(&footer, "(unresponsive machines, calls to them may hang: %s)\n", strings.Join(unresponsive, ", "))
	}
	if machine == "" || wanted {
		footer.WriteString(s.models().HealthLines(ctx, want.ID))
	}
	return textfmt.FormatAgentsListPage(rowTexts, footer.String(), limit, offset, maxBytes)
}

func (s *Service) toolAgentRead(ctx context.Context, machine, id string, turns int, _ string) (string, error) {
	return s.toolAgentReadFor(ctx, "", "", machine, id, turns, transcriptReadOptions{})
}

func (s *Service) toolAgentReadFor(ctx context.Context, callerMachine, self, machine, id string, turns int, opts transcriptReadOptions) (string, error) {
	if _, err := textfmt.NormalizeTranscriptMode(opts.Mode); err != nil {
		return "", err
	}
	m, c, err := s.findAgentFor(ctx, callerMachine, self, machine, id, custody.ActionRead())
	if err != nil {
		return "", err
	}
	if turns <= 0 {
		turns = 2
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := s.call(ctx, m.ID, DeviceSessionItems, map[string]any{"session_id": c.SessionID, "turns": min(turns, 10)}, &res); err != nil {
		return "", err
	}
	if self != "" {
		s.noteAgentSendReplyRead(self, m.ID, c, res.Items, time.Now())
	}
	state := stateNames[c.State]
	if agyTerminalSession(c) {
		c.State = c.FoldedState()
		state = todoruntime.AgentsListLabel(c, todoruntime.AgentsListRowHeld(c, 0, false), stateNames)
	} else if todoruntime.AgentsListRowHeld(c, 0, false) {
		state = todoruntime.AgentsListLabel(c, true, stateNames)
	}
	head := fmt.Sprintf("%s on %s (%s, %s)", agentLabel(c), m.Name, state, c.Cwd)
	if c.Archived {
		head += " · archived"
		if by := formatArchiveSourceText(c.ArchiveSource()); by != "" {
			head += " (" + by + ")"
		}
		if c.ArchiveChangedAt != nil && !c.ArchiveChangedAt.IsZero() {
			head += " · archived_at=" + c.ArchiveChangedAt.UTC().Format(time.RFC3339)
		}
	}
	return readTranscriptText(ctx, head, sessionLink(s.webBase(ctx), m.ID, c.SessionID, false), res.Items, opts), nil
}

// formatArchiveSourceText renders a concise, machine- and model-readable provenance summary for archived sessions.
func formatArchiveSourceText(src *proto.ArchiveSource) string {
	if src.Empty() {
		return ""
	}
	var parts []string
	if src.Kind != "" {
		parts = append(parts, "by="+string(src.Kind))
	}
	if src.Action != "" && string(src.Action) != string(src.Kind) {
		parts = append(parts, "action="+string(src.Action))
	}
	if src.Client != "" {
		parts = append(parts, "client="+src.Client)
	}
	if src.Device != "" {
		parts = append(parts, "device="+oneLine(src.Device))
	}
	if src.Tool != "" {
		parts = append(parts, "tool="+src.Tool)
	}
	if src.Extension != "" {
		parts = append(parts, "extension="+src.Extension)
	}
	if src.SessionID != "" {
		parts = append(parts, "from="+string(src.SessionID))
	}
	if src.TodoID != "" {
		parts = append(parts, "todo="+string(src.TodoID))
	}
	if src.Reason != "" {
		parts = append(parts, "reason="+clip(oneLine(src.Reason), 120))
	}
	return strings.Join(parts, " ")
}

// questionSummary is every question of an interaction with its options, so agents_list carries what answering one
// (interaction_answer) needs without a second call: "Send? (Send / Don't send)".
func questionSummary(ix proto.Interaction) string {
	parts := make([]string, 0, len(ix.Questions))
	for _, q := range ix.Questions {
		part := q.Question
		if len(q.Options) > 0 {
			part += "（" + optionLabels(q) + "）"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " / ")
}

// sendParams are an agent_send's session.send parameters.
func sendParams(session, text string, dismissNotice bool) map[string]any {
	return recovery.AgentSendParams(session, text, dismissNotice)
}

func silentRow(c proto.Session) bool          { return todoruntime.SilentRow(c) }
func upstreamRow(c proto.Session) bool        { return todoruntime.UpstreamRow(c) }
func agentsListState(c proto.Session) string  { return todoruntime.AgentsListState(c) }
func agyTerminalSession(c proto.Session) bool { return todoruntime.AgyTerminalSession(c) }
func unverifiedAgyTurn(c proto.Session) bool  { return todoruntime.UnverifiedAgyTurn(c) }
func agentsListLabel(c proto.Session) string {
	return todoruntime.AgentsListLabel(c, false, stateNames)
}

var healthToolNames = []string{healthhost.Tool, healthhost.StrengthTool}

// healthTools are advertised only to callers the shared Health authorization admits: in CLAIMED the exact claimed
// installation and a verified owner assistant Health conversation.
func (s *Service) healthTools(ctx context.Context, machine, session string) []proto.Tool {
	if !s.healthClaimed(ctx) || !s.healthTell().AuthorizeTool(ctx, machine, session) {
		return nil
	}
	return localizedMCPTools(toolsNamed(healthhost.EffectiveAdvertisedToolNames(false, s.ext)), s.toolLanguage(ctx))
}
