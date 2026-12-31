package node

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/ultracode"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/secrets"
	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/node/turnresume"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

type hookInput = hookwire.Input

var errNodeGone = hooks.ErrDisconnected

// handleHook returns the JSON Claude Code should read from the hook's stdout, or nil to let the TUI decide;
// errNodeGone when this node lost the hub before the phone answered.
func (n *Node) handleHook(ctx context.Context, req sockRequest) (any, error) {
	return n.handleHookWithResult(ctx, req, nil, nil)
}

func (n *Node) handleHookWithResult(ctx context.Context, req sockRequest, owns func(string) bool, attach func(string, string, any) any) (any, error) {
	var in hookInput
	if json.Unmarshal(req.Input, &in) != nil {
		if req.DispatchReadonly {
			return preToolDecision("deny", i18n.T(i18n.From(ctx), "node-dispatch-readonly.unavailable", i18n.Args{"subject": "PreToolUse"})), nil
		}
		return nil, nil
	}
	sid, toolInput := string(in.SessionID), json.RawMessage(in.ToolInput)
	ctx = hooks.WithCall(ctx, req)
	defer n.hookFlights.enter(sid)() // its process waits on this call: not idle (model_restore.go)
	if decision, blocked := n.dispatchReadonlyDecision(ctx, req, in); blocked {
		return decision, nil
	}
	if decision, blocked := n.dispatchBoundaryDecision(ctx, req, in); blocked {
		return decision, nil
	}
	if req.ReadonlyOnly {
		return nil, nil
	}
	if sess := n.paneHerdrSession(req.Pane); n.herdrSessionBlocked(sess) && !n.isAssistantSession(sid) && !n.listPolicy.KeepHas(sid) {
		n.noteHerdrSessionID(sid, sess)
		return nil, nil // a blocked named herdr session (herdrsessions.go): nothing reported, no card; Claude Code asks itself
	}
	if n.sessionBlocked(sid, in.Cwd) {
		return nil, nil // a blocked Agent folder (agentdirs.go): nothing reported, no card; Claude Code asks itself
	}
	if req.ReportOnly && !n.takesReport(in) {
		return nil, nil // before the counters: a session the plugin reports for would count each prompt twice
	}
	if ultracode.StartsProcess(in, req.Resume) {
		n.rememberTranscript(in)
		n.ultraSwitches().Hooked(in)
	}
	if repair := n.assistantViewStop(ctx, req, in); repair != nil {
		return repair, nil
	}
	if hold := n.closeoutStop(ctx, req, in); hold != nil {
		return hold, nil
	}
	stopSig := n.hooks.Record(req, in, time.Now())
	if !req.ReportOnly && !req.Resume {
		n.liveTurnHook(in) // a prompt or a Stop ends the live text of the turn before (livereply.go)
	}
	if !req.ReportOnly {
		switch in.HookEventName {
		case "PreCompact":
			scan, cancel := context.WithTimeout(ctx, 1300*time.Millisecond)
			defer cancel()
			if !req.Resume && in.AgentID == "" && validID(sid) && n.awaitStateLoaded(scan) == nil {
				if st, ok := n.state.Get(sid); n.isAssistantSession(sid) {
					if guest, _, _, _, _ := n.guests(nil).Resolve(sid, in.Cwd); ok && !guest && (st.CompactProfile() != compaction.Discussion() || owns != nil && owns(sid)) {
						return n.preCompact(scan, sid, st), nil
					}
				} else if !n.claudeTranscriptOpen(sid, in.TranscriptPath, nil) && n.hooks.BeginIdleCompact(sid, time.Now()) {
					n.notifySessions()
				}
			}
			return nil, nil
		case "SubagentStop":
			if !req.Resume {
				return n.receipts.Observe(in, nil, nil), nil
			}
			return nil, nil
		case "Stop", "SessionStart", "UserPromptSubmit":
			noteLiveCategories(req.CategoriesFile)
			n.receipts.Boundary(in.HookEventName, sid, string(in.AgentID), in.Source, req.Resume)
			if in.HookEventName == "SessionStart" && in.Source == "compact" && n.hooks.HasIdleCompact(sid) {
				n.notifySessions()
			}
		case "PostToolUse", "PostToolUseFailure":
			if in.ToolName == askTool && in.HookEventName == "PostToolUse" {
				n.questions.Complete(in, time.Now())
			}
			if n.peer != nil && !req.Resume && hooks.ReportedEvent(in) {
				n.rememberTranscript(in)
				n.notifyHookEvent(ctx, req, in, stopSig)
			}
			out := n.receipts.Result(in.HookEventName, hooks.PermissionScope(in), string(in.ToolUseID), hooks.PermissionKey(in))
			if !req.Resume && in.HookEventName == "PostToolUse" {
				rows, at := n.inventory.Probe()
				if time.Since(at) > sessionProbeInventoryMaxAge {
					rows = nil
				}
				out = n.receipts.Observe(in, rows, out)
				if events, noRef := larkgateport.PostToolLarkWriteEvents(in.ToolName, toolInput, []byte(in.ToolResponse), sid); n.peer != nil {
					if len(events) > 0 {
						gp := n.gates()
						for _, sent := range events {
							go gp.ReportSent(gateHost{n}, sent)
						}
					}
					if noRef {
						n.logf("assistant: doc_cli_write_no_ref")
					}
				}
			}
			if attach != nil && in.HookEventName == "PostToolUse" && in.AgentID == "" && !req.Resume && n.peer != nil {
				out = attach(sid, in.ToolName, out)
			}
			if !req.Resume && in.HookEventName == "PostToolUseFailure" && in.AgentID == "" && n.peer != nil {
				out = n.receipts.ToolError(ctx, in, out, n.peer.Call)
			}
			return out, nil
		}
	}
	if n.peer == nil {
		return nil, nil
	}
	if req.ReportOnly {
		n.rememberTranscript(in)
		n.notifyHookEvent(ctx, req, in, stopSig)
		return nil, nil
	}
	if validID(sid) {
		n.ccPlugins.notePersonaHook(sid, req.AgentPID)
	}
	// An Orca pane is bound only on a machine that enables Orca: elsewhere nothing could drive it, and the hook
	// reported no pane for it before Orca was a host (a herdr machine behaves as it did).
	if paneKindOK(n, req.Pane) {
		n.bindPaneSeen(req.Pane, sid, time.Now)
		if in.HookEventName == "SessionStart" {
			n.noteSessionStart(req.Pane, sid) // rule 2 of a session's owner (ownership.go)
		}
	}
	if in.HookEventName == "SessionStart" {
		n.resumeOnSessionStart(req.Pane, sid) // herdr's restore follows it to the new session (herdrresume.go)
	}
	if !req.ReportOnly && in.PermissionMode != "" {
		n.followClaudeResumeMode(sid, in.PermissionMode, false) // herdr's restore resumes it in this mode (#18250)
		if in.PermissionMode != proto.ModePlan {
			n.state.ClearPlanSelfEntered(sid)
		}
	}
	n.rememberTranscript(in)
	if !req.Resume { // the event was reported on the first attempt
		n.notifyHookEvent(ctx, req, in, stopSig)
	}
	if in.HookEventName == "PreToolUse" {
		if reason, deny := turnresume.PreToolDeny(n, sid); deny {
			return preToolDecision("deny", reason), nil
		}
		if reason, deny := n.answerOnly.Deny(sid, in.ToolName, time.Now()); deny { // answer-again is reply-only (#33624 R2-Q5)
			return preToolDecision("deny", reason), nil
		}
		if in.ToolName == "EnterPlanMode" {
			n.state.EnterPlanMode(sid, in.PermissionMode)
		}
		if name, ok := compat.PersonaMCPTool(in.ToolName); ok && !n.localToolVisibleThrough(ctx, n.canonicalAssistantSession(sid), name, toolfold.SOTAAuthority(name)) {
			return preToolDecision("deny", i18n.Err("assistant-tool_visibility.refused").Error()), nil
		}
	}
	// Every Bash call of every agent waits on this hook. Only the assistant's go to larkGate, and another agent's
	// needs only the cua-driver and op checks below: one that names neither goes on here, before the card's title is
	// looked up (a re-read of the transcript's tail) and its claude is watched (#2474). Never take this fast path
	// before hub state finishes loading or for any guest/revoked-guest or router session.
	isGuestEarly, _, _, _, _ := n.guests(nil).Lookup(sid, in.Cwd, false)
	if in.HookEventName == "PreToolUse" && in.ToolName == "Bash" && !bashNamesCua(toolInput) && !bashNamesOp(toolInput) && !larkgateport.MaybeContainsCLIDocWrite(toolInput) && n.recordsLoaded() && !isGuestEarly && !n.sessionFlags().Visitor(sid) && !n.sessionFlags().Router(sid) && !n.isAssistantSession(sid) && !req.WriteBoundary && !n.hasSessionContentTaint(sid) && !n.hasSessionBoundaryConstraints(sid) {
		return nil, nil // not a conversation started with the write boundary or content taint either: checked below
	}
	createdAt := time.Now().UTC() // legacy client without occurrence transport
	if req.CreatedAt != nil && !req.CreatedAt.IsZero() {
		createdAt = *req.CreatedAt
	}
	ix := proto.Interaction{
		ID: hooks.InteractionID(in, req.Attempt), SessionID: sid, Cwd: in.Cwd, CreatedAt: createdAt, ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC(), ToolName: in.ToolName, ToolUseID: string(in.ToolUseID),
		ToolInput: toolInput, Resumable: req.Attempt != "", CanAttachReceipt: req.ResultContext && in.HookEventName == "PermissionRequest", AgentID: string(in.AgentID), AgentType: string(in.AgentType), MCPServerName: in.MCPServerName, MCPConfigSource: in.MCPConfigSource, ContextText: hooks.ApprovalContextText(in.LastAssistantMessage),
	}
	if in.MCPServer != nil {
		ix.MCPServerName, ix.MCPConfigSource = in.MCPServer.Name, in.MCPServer.Source
	}
	// A card of a headless conversation is placed in its directory, where it started, not where the model's last
	// `cd` left the hook: a health conversation's card in health/reports or /tmp is still the health space's (#2368).
	if ref, ok := n.Assistants().Current(sid); ok {
		idn, _ := n.Assistants().Read(ref)
		ix.Cwd, ix.ExecutionCwd = identity.CardCwd(idn.Cwd, in.Cwd), secgate.ExecutionCwdFor(in.HookEventName, in.ToolName, in.Cwd)
	}
	if p := n.transcriptPath(sid); p != "" {
		if st, err := os.Stat(p); err == nil {
			ix.SessionTitle = n.meta(p, st).title
		}
	}
	ix.SessionTitle = cmp.Or(ix.SessionTitle, filepath.Base(ix.Cwd))
	if hooks.AsksPhone(in) {
		var stopWatch func()
		ctx, stopWatch = n.watchAgent(ctx, req)
		defer stopWatch()
	}

	switch {
	case in.HookEventName == "SessionStart":
		if in.Source == "compact" {
			if st, _ := n.state.Get(sid); st.CompactProfile() == compaction.Discussion() && (owns == nil || !owns(sid)) {
				return nil, nil
			}
		}
		if recovery := n.compactRecoveryStart(ctx, req, in); recovery != nil {
			return recovery, nil
		}
		// Reported and bound above; what is left is the closeout's form as its starting context (closeout_start.go).
		if brief := n.closeoutStart(ctx, req, in); brief != nil {
			return brief, nil
		}
		return nil, nil

	case in.HookEventName == "Elicitation":
		if !elicitationInteraction(in, &ix) {
			return nil, nil
		}
		res, ok, err := n.ask(ctx, ix)
		if err != nil || !ok {
			return nil, err
		}
		return elicitationOutput(ix, res), nil

	case (in.HookEventName == "PreToolUse" || in.HookEventName == "PermissionRequest") && !nodekit.VisitorHookAllowsTool(in.ToolName) && (n.sessionFlags().Visitor(sid) || n.sessionFlags().Router(sid)):
		msg := nodekit.VisitorToolDeniedMessage
		if !n.sessionFlags().Visitor(sid) {
			msg = nodekit.RouterToolDeniedMessage
		}
		if in.HookEventName == "PreToolUse" {
			return preToolDecision("deny", msg), nil
		}
		return permissionDecision(map[string]any{"behavior": "deny", "message": msg}), nil

	case in.HookEventName == "PreToolUse" && cuaToolOf(in.ToolName) != "":
		// An Agent's own Cua Driver: never System Settings or a permission prompt (cua_gate.go, #4349).
		if why := cuaVerdict(ctx, cuaToolOf(in.ToolName), toolInput); why != "" {
			n.logf("refused %s for %s: protected app, or the screen not checked", in.ToolName, in.SessionID)
			return preToolDecision("deny", why), nil
		}
		return nil, nil

	case in.HookEventName == "PreToolUse" && (writeboundary.ToolKind(in.ToolName) == "file" || in.ToolName == "PowerShell"):
		if req.WriteBoundary {
			_ = n.awaitStateLoaded(ctx)
		}
		if out, _ := preToolOutput(n.hookWriteBoundary(ctx, in, ix, toolInput)); out != nil {
			return out, nil
		}
		if in.ToolName == "PowerShell" {
			return map[string]any{"continue": true}, nil
		}
		return nil, nil

	case in.HookEventName == "PreToolUse" && in.ToolName == "Bash":
		return preToolOutput(hooks.DecideBash(ctx, bashGate{n}, bashGate{n}, in, ix, req.WriteBoundary))

	case in.HookEventName == "PreToolUse" && in.ToolName == "AskUserQuestion":
		if !hooks.QuestionInteraction(in, &ix) {
			return nil, nil
		}
		// Answers are keyed by question text: refuse alike-worded questions instead of silently dropping one answer.
		if proto.HasDuplicateQuestionText(ix.Questions) {
			return preToolDecision("deny", duplicateQuestionReason), nil
		}
		// Let Claude draw its own dialog. PermissionRequest below carries the phone card and its answer (#2382).
		n.questions.Before(in, time.Now())
		return nil, nil

	case in.HookEventName == "PermissionRequest" && in.ToolName == "ExitPlanMode":
		if err := n.awaitStateLoaded(ctx); err != nil {
			return permissionDecision(map[string]any{"behavior": "deny", "message": "Session state unavailable."}), nil
		}
		if isGuest, _, _, _, _ := n.guests(nil).Resolve(sid, in.Cwd); isGuest {
			return permissionDecision(map[string]any{"behavior": "deny", "message": "Guest sessions cannot change permission mode."}), nil
		}
		n.prepareExitPlan(sid, in.ToolInput, &ix)
		// The terminal's own dialog may decide the plan while the card still waits (the card is not always
		// withdrawn then): the footer is watched from now, until the card is answered.
		ctx, answered, stop := n.decided.Watch(ctx, in)
		defer stop()
		if n.decided.Grace(ctx, answered) {
			return nil, nil
		}
		decided := &hooks.TerminalDecision{}
		askCtx, endAsk := context.WithCancel(context.WithValue(ctx, hooks.TerminalKey{}, decided))
		defer endAsk()
		stopWatch := n.watchPlan(sid, planThenWatch, planThenEvery, func() {
			decided.Store(true) // the card is withdrawn as decided on the computer, not as a hook that went away
			endAsk()
		})
		res, ok, err := n.ask(askCtx, ix)
		if answered() || err != nil || !ok || res.Approve == nil {
			return nil, err // the watch goes on: the terminal decides, and with it the mode that follows
		}
		stopWatch()
		if !*res.Approve {
			return permissionDecision(map[string]any{"behavior": "deny", "message": secgate.PlanDenyMessage(res)}), nil
		}
		n.receipts.Save(ix, res, hooks.PermissionScope(in), hooks.PermissionKey(in))
		mode := n.resolvePlanApproval(sid, in.PermissionMode, ix, res, false)
		// A bare allow does not close the plan dialog; it needs updatedInput plus a setMode update (2.1.310).
		return permissionDecision(secgate.PlanAllowDecision(in.ToolInput, mode)), nil

	case in.HookEventName == "PermissionRequest" && in.ToolName == "AskUserQuestion":
		if !hooks.QuestionInteraction(in, &ix) {
			return nil, nil
		}
		if proto.HasDuplicateQuestionText(ix.Questions) {
			return permissionDecision(map[string]any{"behavior": "deny", "message": duplicateQuestionReason}), nil
		}
		if req.Resume && n.restoreQuestionFromTranscript(in, req.Attempt, time.Now()) {
			// Several identical calls fit no exact PostToolUse. Hand this attempt back to the terminal and withdraw
			// its restored card instead of waiting for a completion that may never come (#2382).
			hooks.Withdraw(n.peer, ix)
			return nil, nil
		}
		ctx, otherAnswered, stopOther := n.decided.Watch(ctx, in)
		defer stopOther()
		ctx, questionAnswered, stopQuestion, toolUseID := n.questions.Watch(ctx, in, req.Attempt, req.Resume)
		defer stopQuestion()
		answered := func() bool { return otherAnswered() || questionAnswered() }
		ix.ToolUseID = toolUseID
		if n.decided.Grace(ctx, answered) {
			if questionAnswered() {
				// No new ask means askOnce cannot withdraw the resumable card retained by the hub (#2382).
				hooks.Withdraw(n.peer, ix)
			}
			return nil, nil
		}
		res, ok, err := n.ask(ctx, ix)
		if answered() {
			return nil, nil
		}
		if err == nil && ok && res.Cancel {
			return permissionDecision(map[string]any{"behavior": "deny", "message": prompts.RenderQuestionCancelled()}), nil
		}
		if err != nil || !ok || len(res.Answers) == 0 {
			return nil, err
		}
		var input map[string]any
		_ = json.Unmarshal(in.ToolInput, &input)
		n.state.ClearPlanSelfEntered(sid)
		n.receipts.Save(ix, res, hooks.PermissionScope(in), hooks.PermissionKey(in))
		input["answers"] = res.Answers
		return permissionDecision(map[string]any{"behavior": "allow", "updatedInput": input}), nil

	case in.HookEventName == "PermissionRequest":
		g := permissionGate{bashGate{n}, req}
		return hooks.PermissionOutput(hooks.DecidePermission(ctx, &n.decided, g, g, g, in, ix))
	}
	return nil, nil
}

func permissionDecision(d map[string]any) any {
	return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": d}}
}

// rememberTranscript keeps the transcript path a hook names for its session.
func (n *Node) rememberTranscript(in hookInput) {
	if in.TranscriptPath == "" || !validID(string(in.SessionID)) {
		return
	}
	n.localTranscripts.Paths().SetNow(string(in.SessionID), in.TranscriptPath)
}

func (n *Node) notifyHookEvent(ctx context.Context, req sockRequest, in hookInput, stopSig string) {
	n.hookOut.Observe(ctx, n.peer, n.spool, n.resumeWindow > 0, req, in, stopSig)
}

// paneKindOK: a hook's pane is one this machine's hosts can drive (an Orca or Tern pane only where the set enables
// that host: both name the pane in every terminal of theirs, driven or not).
func paneKindOK(n *Node, pane string) bool {
	switch host.ParsePane(pane).Kind {
	case host.Orca:
		return n.hostEnabled(proto.EngineOrca)
	case host.Tern:
		return n.hostEnabled(proto.EngineTern)
	case host.Rex:
		return n.hostEnabled(proto.EngineRex)
	}
	return true
}

func (n *Node) dispatchReadonlyClassifier(ctx context.Context, sid string, fallbackCwd func() string) func(string, []string, string) (bool, bool) {
	load := sync.OnceValues(func() (proto.AssistantLark, execpolicy.Snapshot) {
		snap := n.policySnapshot(ctx)
		return snap.Config(), snap
	})
	return func(cmd string, args []string, cwd string) (bool, bool) {
		cfg, snap := load()
		valid := snap.Verified() && snap.Generation() == n.policy.Snapshot().Generation()
		literal := func(int) bool { return true }
		if i := larkgate.GateOf(cfg.Gates, cmd); i >= 0 {
			if larkgate.GateUsageRequested(args) {
				_, launch := n.assistantOriginCwd(sid)
				return true, secgate.GateUsageAllowed(valid, larkgateport.LocalQuery(cfg.Gates[i].Command, args, nil, literal), launch, fallbackCwd, func(dir string) bool { return n.hasGateUsageWrapper(dir, cfg.Gates[i]) })
			}
			return true, valid && larkgate.ProveGateReadOnlyArgs(cfg, i, args, cwd, literal)
		}
		if cmd == "lark-cli" {
			return true, valid && larkgate.ProveLarkCLIReadOnlyArgs(cfg, args, n.larkCLI().RiskIn(ctx, cfg, true), n.isRemoteRuntimeSession(sid), false) == ""
		}
		if !valid {
			return false, false
		}
		return secgate.MatchDispatchReadonlyPolicy(cfg.Policy, cmd, args, localProgram)
	}
}

func (n *Node) dispatchReadonlyDecision(ctx context.Context, req sockRequest, in hookInput) (any, bool) {
	sid, stCwd := string(in.SessionID), ""
	classify := n.dispatchReadonlyClassifier(ctx, sid, func() string { return stCwd })
	lookup := func() (string, bool, bool) {
		st, ok := n.state.Get(sid)
		stCwd = st.Cwd()
		return st.Cwd(), st.DispatchReadonly(), ok
	}
	mcpServer := in.MCPServerName
	if in.MCPServer != nil && in.MCPServer.Name != "" {
		mcpServer = in.MCPServer.Name
	}
	if verdict, enforced := secgate.EvaluateDispatchReadonly(in.HookEventName, sid, in.ToolName, mcpServer, json.RawMessage(in.ToolInput), in.Cwd, req.ReportOnly, req.DispatchReadonly, lookup, func() error { return n.awaitStateLoaded(ctx) }, classify, n.dir, identity.DataDir(n.home)); enforced {
		return n.hooks.ReadonlyDecision(ctx, in, verdict, n.reportReadonlyStop)
	}
	return nil, false
}

func (n *Node) dispatchBoundaryDecision(ctx context.Context, req sockRequest, in hookInput) (any, bool) {
	if req.ReportOnly || (in.HookEventName != "PreToolUse" && in.HookEventName != "PermissionRequest") {
		return nil, false
	}
	if !n.recordsLoaded() {
		_ = n.awaitStateLoaded(ctx)
	}
	sid := string(in.SessionID)
	bc := n.sessionBoundaryConstraints(sid)
	if !bc.Active() {
		return nil, false
	}
	st, _ := n.state.Get(sid)
	mcpServer := in.MCPServerName
	if in.MCPServer != nil && in.MCPServer.Name != "" {
		mcpServer = in.MCPServer.Name
	}
	dec := taskboundary.Evaluate(bc, n.home, st.Cwd(), in.Cwd, in.ToolName, mcpServer, json.RawMessage(in.ToolInput), nil, n.dispatchReadonlyClassifier(ctx, sid, func() string { return st.Cwd() }), n.dir, identity.DataDir(n.home))
	if !dec.Denied() {
		return nil, false
	}
	return nodekit.BoundaryDenyPayload(in.HookEventName, dec.Reason()), true
}

// takesReport says whether an event from a global report-only hook is for the hub and the counters. A session Persona
// started or the assistant reports through its own hooks (hooksplugin.go), so it is not taken twice. A report-only
// event never binds a pane (a claude that a tmux server started inherits the pane's variable without being in it, and
// would take the pane from the claude that is; the node finds the session of a pane by itself, panes_bind.go).
func (n *Node) takesReport(in hookInput) bool {
	sid := string(in.SessionID)
	if !validID(sid) || !hooks.ReportedEvent(in) {
		return false
	}
	_, ours := n.state.Get(sid)
	return !ours && !n.isAssistantSession(sid)
}

// duplicateQuestionReason goes back to the model when two questions share one text, telling it how to ask again.
const duplicateQuestionReason = "这次提问里有两道题的题干完全一样，我没法把两道题的答案分别交给你。" +
	"请把每道题改成不同的问法，或者合并成一道多选题，然后重新调用 AskUserQuestion。"

// agentWatch is how often a hook waiting on the phone looks whether the claude it runs under still lives.
var agentWatch = 2 * time.Second

// agentGone says the claude seen with that start is surely gone (procGone); a variable so tests can say who lives.
var agentGone = procGone

func bashNamesCua(input json.RawMessage) bool {
	cmd, ok := nodekit.BashCommandFromInput(input)
	return ok && shellcmd.MentionsWord(cmd, "cua-driver")
}

func bashNamesOp(input json.RawMessage) bool {
	cmd, ok := nodekit.BashCommandFromInput(input)
	if !ok {
		return false
	}
	return secrets.RunsOp(cmd)
}

func (n *Node) watchAgent(ctx context.Context, req sockRequest) (context.Context, func()) {
	return nodekit.WatchAgent(ctx, req.AgentPID, req.AgentStart, agentWatch, agentGone)
}

// ask forwards an interaction to the hub and blocks until the phone answers, it expires, or the hook is cancelled.
// It fails with errNodeGone when the hub connection ends first: a resumable hook then asks the next node.
func (n *Node) ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	hooks.AfterEvent(ctx)
	if c, ok := ctx.Value(codexApprovalOwner{}).(*nodeassistant.CodexConn); ok {
		return n.askCodexOwner(ctx, c, ix)
	}
	return n.askOnce(ctx, ix)
}

func (n *Node) askOnce(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	var origin string
	if ix.SessionID != "" && n.peer != nil {
		defer n.enterActiveAsk(ctx, ix)()
		origin = n.assistantOrigin(ix.SessionID)
		if origin == "" {
			if parent, _, ok := splitRuntimeChild(ix.SessionID); ok {
				origin = n.assistantOrigin(parent)
			}
		}
	}
	return n.decided.Authorize(ctx, n.peer, ix, origin)
}

// enterActiveAsk marks ix's session as holding an in-flight interaction.create RPC. When the session is currently
// listed via claudeSessions (outside Persona's managed panes), entering flushes sessions.changed (Capabilities.Approve
// = true) to the wire before interaction.create reaches the hub so clients do not lock the card, and leaving pokes a
// refresh once the last active interaction for that session finishes.
func (n *Node) enterActiveAsk(ctx context.Context, ix proto.Interaction) func() {
	id := ix.SessionID
	first, leave := n.activeAskTable().Enter(ctx, ix)
	if first && n.isOutsideListed(id) {
		n.inventory.BumpGeneration(&n.outsideListGen)
		n.flushOutsideSessions(ctx)
	}
	return func() {
		if leave() && n.isOutsideListed(id) {
			n.inventory.BumpGeneration(&n.outsideListGen)
			n.pokeOutsideSessionsAsync()
		}
	}
}

func toolSummary(name string, input json.RawMessage) string { return hooks.ToolSummary(name, input) }

var onePasswordReadTools = nodekit.OnePasswordReadTools

func isOnePasswordReadTool(name string) bool { return slices.Contains(onePasswordReadTools, name) }

var callerTools = slices.Concat(assistantwire.AgentToolNames, assistantwire.A2AToolNames, onePasswordReadTools, []string{
	"resource_status", "resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel", assistantwire.ResourceLaneTool, assistantwire.ResourceLaneControlTool,
	"dispatch_start", "dispatch_read", "task_plan", "task_review", "task_spawn", "secret_store", "file_transfer", larkgateport.OutboundDocPrepareToolName,
	assistantwire.KBAgentSearch, assistantwire.KBAgentRead, assistantwire.ExpandEventTool, assistantwire.AgentCommunicationTool, assistantwire.ArtifactToolName,
})

// mcpCaller is the session an MCP call of tool name goes to the hub with: the one it names, else, for an agent's
// tools that need to know whose call it is (callerTools), the session its pane runs. The rest go on as before, with
// none (a connector's card is not hung on the agent).
func (n *Node) mcpCaller(name, session, pane string, assistant bool) string {
	if session == "" && !assistant && slices.Contains(callerTools, name) {
		return n.paneCaller(pane)
	}
	return session
}

// paneCaller is the agent session running in pane (a hook's PaneRef): the one the host shows there now, else the one
// its hooks bound it to (an agent the host does not recognise); "" when none is known.
func (n *Node) paneCaller(pane string) string {
	if pane == "" {
		return ""
	}
	if id := n.sessionOfPane(pane); id != "" {
		return id
	}
	return n.panes.View().Session(pane)
}

func (n *Node) replay() *hooks.Replay {
	return hooks.NewReplay(n.peer, &n.ahead, &n.questions, n.ownPane, n.observeReplay, n.notifyCall, n.logf).
		WithStopLoss(&n.stopLoss, n.lookupStopLossSession, func(pane string) string { id, _ := n.scriptSession(pane, ""); return id }, n.reportTodo)
}

func (n *Node) replaySpool(ctx context.Context, sp *hooks.Spool) bool {
	return n.replay().Run(ctx, sp, n.replayed, n.stateReady, n.stateMissed)
}

func (n *Node) observeReplay(req sockRequest, in hookInput, at time.Time) (string, bool) {
	sid := string(in.SessionID)
	if sess := n.paneHerdrSession(req.Pane); n.herdrSessionBlocked(sess) && !n.isAssistantSession(sid) && !n.listPolicy.KeepHas(sid) {
		n.noteHerdrSessionID(sid, sess)
		return "", false // a blocked named herdr session (herdrsessions.go): kept while the hub was away, never sent
	}
	if n.sessionBlocked(sid, in.Cwd) {
		return "", false // a blocked Agent folder (agentdirs.go): kept while the hub was away, never sent
	}
	if req.ReportOnly && !n.takesReport(in) {
		return "", false
	}
	stopSig := n.hooks.Record(req, in, at)
	if !req.ReportOnly {
		if paneKindOK(n, req.Pane) && !n.ahead.PaneTaken(req.Pane) {
			n.bindPaneSeen(req.Pane, sid, func() time.Time { return at })
		}
	}
	n.rememberTranscript(in)
	return stopSig, true
}

func newHookTurns() *hooks.Turns {
	return hooks.NewTurns(func(pid int, start string) bool { return processAlive(pid, start) && claudeCanBypass(pid) })
}

// sameProcess says whether pid is still the process that was seen with that start. Where the start is known it is the
// check against a reused pid (a different program with the old number); otherwise only whether the pid is alive.
func sameProcess(pid int, start string) bool {
	return hooks.ProcessAlive(pid, start, procStartMark, alive)
}

// processAliveFn is sameProcess; guarded by processAliveMu so tests swapping it in cleanup never race with
// background notifySessions goroutines reading it.
var (
	processAliveMu sync.RWMutex
	processAliveFn = sameProcess
)

func processAlive(pid int, start string) bool {
	processAliveMu.RLock()
	fn := processAliveFn
	processAliveMu.RUnlock()
	return fn(pid, start)
}

func swapProcessAlive(fn func(int, string) bool) func() {
	processAliveMu.Lock()
	was := processAliveFn
	processAliveFn = fn
	processAliveMu.Unlock()
	return func() {
		processAliveMu.Lock()
		processAliveFn = was
		processAliveMu.Unlock()
	}
}
