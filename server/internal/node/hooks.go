package node

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/turnresume"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

type hookInput = hookwire.Input

var errNodeGone = hooks.ErrDisconnected

func questionInteraction(in hookInput, ix *proto.Interaction) bool {
	return hooks.QuestionInteraction(in, ix)
}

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
	sid := string(in.SessionID)
	toolInput := json.RawMessage(in.ToolInput)
	ctx = hooks.WithCall(ctx, req)
	defer n.hookFlights.enter(sid)() // its process waits on this call: not idle (model_restore.go)
	if decision, blocked := n.dispatchReadonlyDecision(ctx, req, in); blocked {
		return decision, nil
	}
	if req.ReadonlyOnly {
		return nil, nil
	}
	if sess := n.paneHerdrSession(req.Pane); n.herdrSessionBlocked(sess) && !n.isAssistantSession(sid) && !n.keptSessions()[sid] {
		n.noteHerdrSessionID(sid, sess)
		return nil, nil // a blocked named herdr session (herdrsessions.go): nothing reported, no card; Claude Code asks itself
	}
	if n.sessionBlocked(sid, in.Cwd) {
		return nil, nil // a blocked Agent folder (agentdirs.go): nothing reported, no card; Claude Code asks itself
	}
	if req.ReportOnly && !n.takesReport(in) {
		return nil, nil // before the counters: a session the plugin reports for would count each prompt twice
	}
	n.ultracodeHook(req, in)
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
			if !req.Resume && in.AgentID == "" && validID(sid) && n.awaitStateLoaded(scan) == nil && n.isAssistantSession(sid) {
				st, ok := n.state.get(sid)
				if guest, _, _, _, _ := n.guestSessionInfo(sid, in.Cwd); ok && !guest && (st.CompactProfile != compaction.Discussion() || owns != nil && owns(sid)) {
					return n.preCompact(scan, sid, st), nil
				}
			}
			return nil, nil
		case "SubagentStop":
			if !req.Resume {
				return n.receipts.Observe(in, nil, nil), nil
			}
			return nil, nil
		case "Stop", "SessionStart", "UserPromptSubmit":
			n.receipts.Boundary(in.HookEventName, sid, string(in.AgentID), in.Source, req.Resume)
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
				n.mu.Lock()
				rows, at := n.sessionProbeList, n.sessionProbeAt
				n.mu.Unlock()
				if time.Since(at) > sessionProbeInventoryMaxAge {
					rows = nil
				}
				out = n.receipts.Observe(in, rows, out)
				if events, noRef := larkgateport.PostToolDocWriteEvents(in.ToolName, toolInput, []byte(in.ToolResponse), sid); n.peer != nil {
					if len(events) > 0 {
						gp := n.gates()
						for _, sent := range events {
							go gp.reportSent(n, sent, nil, false, nil)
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
		n.bindPane(req.Pane, sid)
		if in.HookEventName == "SessionStart" {
			n.noteSessionStart(req.Pane, sid) // rule 2 of a session's owner (ownership.go)
		}
	}
	if in.HookEventName == "SessionStart" {
		n.resumeOnSessionStart(req.Pane, sid) // herdr's restore follows it to the new session (herdrresume.go)
	}
	if !req.ReportOnly && in.PermissionMode != "" {
		n.followClaudeResumeMode(sid, in.PermissionMode, false) // herdr's restore resumes it in this mode (#18250)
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
			n.preserveSessionPlanThen(sid, in.PermissionMode, proto.ModePlan)
		}
		if name, ok := compat.PersonaMCPTool(in.ToolName); ok {
			session := n.canonicalAssistantSession(sid)
			if !n.localToolVisibleThrough(ctx, session, name, toolfold.SOTAAuthority(name)) {
				return preToolDecision("deny", i18n.Err("assistant-tool_visibility.refused").Error()), nil
			}
		}
	}
	// Every Bash call of every agent waits on this hook. Only the assistant's go to larkGate, and another agent's
	// needs only the cua-driver and op checks below: one that names neither goes on here, before the card's title is
	// looked up (a re-read of the transcript's tail) and its claude is watched (#2474). Never take this fast path
	// before hub state finishes loading or for any guest/revoked-guest session.
	isGuestEarly, _, _, _, _ := n.guestSessionInfoFast(sid, in.Cwd)
	if in.HookEventName == "PreToolUse" && in.ToolName == "Bash" && !bashNamesCua(toolInput) && !bashNamesOp(toolInput) && n.recordsLoaded() && !isGuestEarly && !n.isAssistantSession(sid) && !req.WriteBoundary && !n.hasSessionContentTaint(sid) {
		return nil, nil // not a conversation started with the write boundary or content taint either: checked below
	}

	createdAt := time.Now().UTC() // legacy client without occurrence transport
	if req.CreatedAt != nil && !req.CreatedAt.IsZero() {
		createdAt = *req.CreatedAt
	}
	ix := proto.Interaction{
		ID: hooks.InteractionID(in, req.Attempt), SessionID: sid, Cwd: in.Cwd, CreatedAt: createdAt,
		ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC(), ToolName: in.ToolName, ToolUseID: string(in.ToolUseID), ToolInput: toolInput,
		Resumable: req.Attempt != "", CanAttachReceipt: req.ResultContext && in.HookEventName == "PermissionRequest",
		AgentID: string(in.AgentID), AgentType: string(in.AgentType), MCPServerName: in.MCPServerName, MCPConfigSource: in.MCPConfigSource,
		ContextText: approvalContextText(in.LastAssistantMessage),
	}
	if in.MCPServer != nil {
		ix.MCPServerName, ix.MCPConfigSource = in.MCPServer.Name, in.MCPServer.Source
	}
	// A card of a headless conversation is placed in its directory, where it started, not where the model's last
	// `cd` left the hook: a health conversation's card in health/reports or /tmp is still the health space's (#2368).
	n.mu.Lock()
	proc := n.processes.Session(sid)
	n.mu.Unlock()
	if proc != nil {
		ix.Cwd = identity.CardCwd(proc.cwd, in.Cwd)
	}
	if p := n.transcriptPath(sid); p != "" {
		if st, err := os.Stat(p); err == nil {
			ix.SessionTitle = n.meta(p, st).title
		}
	}
	if ix.SessionTitle == "" {
		ix.SessionTitle = filepath.Base(ix.Cwd)
	}
	if hooks.AsksPhone(in) {
		var stopWatch func()
		ctx, stopWatch = n.watchAgent(ctx, req)
		defer stopWatch()
	}

	switch {
	case in.HookEventName == "SessionStart":
		if in.Source == "compact" {
			if st, _ := n.state.get(sid); st.CompactProfile == compaction.Discussion() && (owns == nil || !owns(sid)) {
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

	case in.HookEventName == "PreToolUse" && cuaToolOf(in.ToolName) != "":
		// An Agent's own Cua Driver: never System Settings or a permission prompt (cua_gate.go, #4349).
		if why := cuaVerdict(ctx, cuaToolOf(in.ToolName), toolInput); why != "" {
			n.logf("refused %s for %s: protected app, or the screen not checked", in.ToolName, in.SessionID)
			return preToolDecision("deny", why), nil
		}
		return nil, nil

	case in.HookEventName == "PreToolUse" && (writeboundary.ToolKind(in.ToolName) == "file" || in.ToolName == "PowerShell"):
		// A conversation started with the write boundary is checked as the main conversation even when the session
		// state does not say so (writeBoundaryTarget). It waits for that state as Bash does: the state says where its
		// own directories are; without it they are not writable.
		if req.WriteBoundary {
			_ = n.awaitStateLoaded(ctx)
		}
		decision := n.fileBoundaryDecision(ctx, sid, in.Cwd, in.ToolName, toolInput, nil)
		if res, handled, _ := n.resolveWriteBoundary(ctx, ix, decision); handled {
			if res.Allow != nil && *res.Allow && in.PermissionMode != proto.ModePlan {
				return preToolDecision("allow", ""), nil
			}
			return preToolDecision("deny", res.Message), nil
		}
		if decision.Action() == writeboundary.Allow && in.PermissionMode != proto.ModePlan {
			return preToolDecision("allow", ""), nil
		}
		if in.ToolName == "PowerShell" {
			return map[string]any{"continue": true}, nil
		}
		return nil, nil

	case in.HookEventName == "PreToolUse" && in.ToolName == "Bash":
		var c struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(in.ToolInput, &c) == nil {
			if why := cuaBashVerdict(ctx, c.Command); why != "" { // its cua-driver calls, the same way (cua_gate.go)
				n.logf("refused a cua-driver call in Bash for %s: protected app, or not checked", in.SessionID)
				return preToolDecision("deny", why), nil
			}
			if why := opBashVerdict(c.Command); why != "" { // its own 1Password CLI calls (op_gate.go, #17679)
				n.logf("refused a direct op call in Bash for %s: 1Password authorizes per process chain", in.SessionID)
				return preToolDecision("deny", why), nil
			}
		}
		if err := n.awaitStateLoaded(ctx); err != nil {
			return preToolDecision("deny", "Session state unavailable."), nil
		}
		if isGuest, _, _, _, _ := n.guestSessionInfo(sid, in.Cwd); isGuest {
			return preToolDecision("deny", "Bash is not available in guest sessions."), nil
		}
		if !n.isAssistantSession(sid) {
			if out, handled, err := n.taintPivotOutcome(ctx, sid, in.Cwd, c.Command, in.PermissionMode, ix); handled || err != nil {
				if err != nil {
					return nil, err
				}
				if out.decision == "deny" || (out.decision != "" && !req.WriteBoundary) {
					return preToolDecision(out.decision, out.reason), nil
				}
				if out.decision == "" {
					return nil, nil
				}
			}
			if !req.WriteBoundary {
				return nil, nil
			}
			return n.writeBoundaryBashOnly(ctx, in, ix) // a protected conversation is checked all the same
		}
		return n.larkGateWithEdit(ctx, in, ix)

	case in.HookEventName == "PreToolUse" && in.ToolName == "AskUserQuestion":
		if !questionInteraction(in, &ix) {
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
		if isGuest, _, _, _, _ := n.guestSessionInfo(sid, in.Cwd); isGuest {
			return permissionDecision(map[string]any{"behavior": "deny", "message": "Guest sessions cannot change permission mode."}), nil
		}
		var p struct {
			Plan string `json:"plan"`
		}
		_ = json.Unmarshal(in.ToolInput, &p)
		ix.Kind, ix.Plan, ix.PlanThen = proto.IxPlan, p.Plan, n.exitPlanThen(sid)
		// The terminal's own dialog may decide the plan while the card still waits (the card is not always
		// withdrawn then): the footer is watched from now, until the card is answered.
		ctx, answered, stop := n.decided.Watch(ctx, in)
		defer stop()
		if n.decided.Grace(ctx, answered) {
			return nil, nil
		}
		decided := &terminalDecided{}
		askCtx, endAsk := context.WithCancel(context.WithValue(ctx, terminalDecidedKey{}, decided))
		defer endAsk()
		stopWatch := n.planAfterTerminal(sid, func() {
			decided.Store(true) // the card is withdrawn as decided on the computer, not as a hook that went away
			endAsk()
		})
		res, ok, err := n.ask(askCtx, ix)
		if answered() || err != nil || !ok || res.Approve == nil {
			return nil, err // the watch goes on: the terminal decides, and with it the mode that follows
		}
		stopWatch()
		if !*res.Approve {
			msg := res.ReceiptMessage
			if msg == "" {
				// Older manager: keep the legacy composition; current managers send the unified actor-attributed receipt.
				msg = "用户在手机上打回了这个计划。"
				if strings.TrimSpace(res.Feedback) != "" {
					msg += "修改意见：" + res.Feedback
				}
			}
			return permissionDecision(map[string]any{"behavior": "deny", "message": msg}), nil
		}
		n.receipts.Save(ix, res, hooks.PermissionScope(in), hooks.PermissionKey(in))
		mode := secgate.ResolvedPlanAfterMode(ix.PlanThen, res.Mode, proto.ModeBypass, n.isDispatchReadonly(sid))
		if n.peer != nil && res.ModeActor != nil {
			_ = n.peer.Notify(proto.EventModeSet, proto.ModeSetEvent{SessionID: sid, From: in.PermissionMode, To: mode, Actor: res.ModeActor})
		}
		var input map[string]any
		_ = json.Unmarshal(in.ToolInput, &input)
		// A bare allow does not close the plan dialog; it needs updatedInput plus a setMode update (2.1.310).
		return permissionDecision(map[string]any{
			"behavior": "allow", "updatedInput": input,
			"updatedPermissions": []any{map[string]any{"type": "setMode", "mode": mode, "destination": "session"}},
		}), nil

	case in.HookEventName == "PermissionRequest" && in.ToolName == "AskUserQuestion":
		if !questionInteraction(in, &ix) {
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
		n.receipts.Save(ix, res, hooks.PermissionScope(in), hooks.PermissionKey(in))
		input["answers"] = res.Answers
		return permissionDecision(map[string]any{"behavior": "allow", "updatedInput": input}), nil

	case in.HookEventName == "PermissionRequest":
		// Folded-call display (#23568): a folded meta-call arrives as persona_tool_call (or the
		// historical persona_call alias) with an {name, arguments} envelope. Unpack
		// the real inner tool for the card title, summary and risk classification so
		// the user sees the actual action; the hook's allow decision still returns the
		// outer envelope as updatedInput because personad mcp owns the meta contract.
		foldMeta := compat.IsFoldMetaTool(in.ToolName)
		foldInner, foldArgs, foldOK := compat.FoldInnerCall(in.ToolName, toolInput)
		ix.Kind, ix.Summary = proto.IxPermission, toolSummary(in.ToolName, toolInput)
		ix.LoopPathsVerified, ix.ReadPathsVerified = secgate.ReadPaths(in.ToolName, toolInput, in.Cwd, ix.Cwd)
		ix.WorkspaceWriteVerified = !foldMeta && !n.isDispatchReadonly(sid) && ix.Cwd == in.Cwd && secgate.WorkspaceWrite(in.PermissionMode, in.ToolName, toolInput, in.Cwd)
		if foldOK {
			ix.ToolName = compat.FoldCanonicalName(in.ToolName, toolInput)
			ix.ToolInput = foldArgs
			ix.Summary = toolSummary(foldInner, foldArgs)
		}
		// Assistant grants live at the hub so revocation applies to the next request. File grants cover
		// only the file's directory; terminal Agents retain Claude's own whole-tool session rules.
		if err := n.awaitStateLoaded(ctx); err != nil {
			return permissionDecision(map[string]any{"behavior": "deny", "message": "Session state unavailable."}), nil
		}
		assistant := n.isAssistantSession(sid)
		if assistant && n.assistantOrigin(sid) == originInbox {
			_, originCwd := n.assistantOriginCwd(sid)
			if n.isInboxSharedMemoryWrite(in.ToolName, toolInput, firstNonEmpty(in.Cwd, originCwd), originCwd) {
				n.logf("assistant %s: %s to shared auto-memory denied in Inbox conversation", short(sid), in.ToolName)
				return permissionDecision(map[string]any{"behavior": "deny", "message": inboxMemoryWriteRefusal}), nil
			}
		}
		if assistant && n.ownWorkspaceCall(in) { // its own directory, however the path spells it (assistant_workspace_allow.go)
			n.logf("assistant %s: %s in its own directory allowed without a card", short(sid), in.ToolName)
			var input map[string]any
			_ = json.Unmarshal(in.ToolInput, &input)
			return permissionDecision(map[string]any{"behavior": "allow", "updatedInput": input}), nil
		}
		if assistant && n.readOutsideCall(in) { // a read elsewhere, not of a space or a credential (assistant_read_outside.go)
			n.logf("assistant %s: %s outside its directory allowed without a card", short(sid), in.ToolName)
			var input map[string]any
			_ = json.Unmarshal(in.ToolInput, &input)
			return permissionDecision(map[string]any{"behavior": "allow", "updatedInput": input}), nil
		}
		rule := map[string]any{"toolName": in.ToolName}
		isGuest, _, _, _, _ := n.guestSessionInfo(sid, in.Cwd)
		// Inbox handling conversations process untrusted external input, so never offer a whole-tool
		// Bash session grant that would auto-approve arbitrary later shell mutations (#15267).
		// Guests never receive hub-remembered Always allow grants.
		if assistant && !isGuest && !n.taintEnforcesSession(sid) && !(in.ToolName == "Bash" && n.assistantOrigin(sid) == originInbox) {
			alwaysKey := "tool:" + in.ToolName
			if scope := fileRuleScope(in.ToolName, toolInput); scope != "" {
				// Claude Code matches path rules on Read and Edit only; Edit(path) covers every file-editing tool,
				// a Write(path) rule is never matched.
				tool := "Edit"
				if in.ToolName == "Read" {
					tool = "Read"
				}
				alwaysKey = "tool:" + tool + "(" + scope + ")"
			}
			// Keep the existing keys compatible with grants made by earlier nodes.
			ix.AlwaysKeys = []string{alwaysKey}
		}
		// Another hook may answer it first (hookdecided.go): then nothing is shown, or what was is withdrawn.
		ctx, answered, stop := n.decided.Watch(ctx, in)
		defer stop()
		if n.decided.Grace(ctx, answered) {
			return nil, nil
		}
		// An Agent session that already chose "Always" for this exact inner
		// original tool gets the meta-call allowed without another card. The grant
		// is the node's in-memory session × name table (fold_grants.go); it never
		// becomes a Claude addRules rule for the meta-tool. Assistant sessions keep
		// their hub-remembered AlwaysKeys path above and are not granted here.
		if foldOK && !assistant && n.foldGrants.Allow(sid, foldInner) {
			n.logf("fold grant allows %s through %s in session %s", foldInner, in.ToolName, short(sid))
			var input map[string]any
			_ = json.Unmarshal(in.ToolInput, &input)
			return permissionDecision(map[string]any{"behavior": "allow", "updatedInput": input}), nil
		}
		res, ok, err := n.ask(ctx, ix)
		if answered() {
			return nil, nil
		}
		if err != nil || !ok || res.Allow == nil {
			return nil, err
		}
		if !*res.Allow {
			msg := cmp.Or(res.ReceiptMessage, res.Message, "用户在手机上拒绝了这次调用。")
			return permissionDecision(map[string]any{"behavior": "deny", "message": msg}), nil
		}
		var input map[string]any
		_ = json.Unmarshal(in.ToolInput, &input)
		d := map[string]any{"behavior": "allow", "updatedInput": input}
		switch {
		case foldMeta && !assistant && !isGuest:
			// "Always" on a folded meta-card grants only the unpacked original
			// tool for this session in node memory. Never addRules the meta-tool
			// name: a rule on persona_tool_call would wildcard every folded tool.
			// A malformed envelope (foldOK=false) grants nothing; the MCP server
			// rejects the call anyway, and the one-shot allow still lets the chain
			// return its validation error.
			if res.Always && foldOK && !n.taintEnforcesSession(sid) {
				n.foldGrants.Grant(sid, foldInner)
				n.logf("fold always-grant %s for session %s", foldInner, short(sid))
			}
		case res.Always && !assistant && !isGuest && !n.taintEnforcesSession(sid):
			d["updatedPermissions"] = []any{map[string]any{
				"type": "addRules", "rules": []any{rule},
				"behavior": "allow", "destination": "session",
			}}
		}
		if !assistant { // Claude may not take it: its safety checks keep their dialog (allowwatch.go, #3752)
			n.watchAllow(sid, n.allowPane(req, sid))
		}
		n.receipts.Save(ix, res, hooks.PermissionScope(in), hooks.PermissionKey(in))
		return permissionDecision(d), nil
	}
	return nil, nil
}

// rememberTranscript keeps the transcript path a hook names for its session.
func (n *Node) rememberTranscript(in hookInput) {
	if in.TranscriptPath == "" || !validID(string(in.SessionID)) {
		return
	}
	n.setPath(string(in.SessionID), in.TranscriptPath)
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
	var cfg proto.AssistantLark
	loaded, known := false, false
	return func(cmd string, args []string, cwd string) (bool, bool) {
		if !loaded {
			cfg, known = n.assistantLarkKnown(ctx)
			loaded = true
		}
		valid, literal := known && !n.assistantLarkInvalid(), func(int) bool { return true }
		if i := gateOf(cfg.Gates, cmd); i >= 0 {
			if gateUsageRequested(args) {
				_, launch := n.assistantOriginCwd(sid)
				fb := ""
				if fallbackCwd != nil {
					fb = fallbackCwd()
				}
				return true, secgate.GateUsageAllowed(valid, larkgateport.LocalQuery(cfg.Gates[i].Command, args, nil, literal), launch, fb, func(dir string) bool { return n.hasGateUsageWrapper(dir, cfg.Gates[i]) })
			}
			return true, valid && proveGateReadOnlyArgs(cfg, i, args, cwd, literal)
		}
		if cmd != "lark-cli" {
			return false, false
		}
		return true, valid && proveLarkCLIReadOnlyArgs(cfg, args, n.larkCLIRiskIn(ctx, cfg, true), n.isRemoteRuntimeSession(sid), false) == ""
	}
}

func (n *Node) dispatchReadonlyDecision(ctx context.Context, req sockRequest, in hookInput) (any, bool) {
	sid, stCwd := string(in.SessionID), ""
	classify := n.dispatchReadonlyClassifier(ctx, sid, func() string { return stCwd })
	lookup := func() (string, bool, bool) {
		st, ok := n.state.get(sid)
		stCwd = st.Cwd
		return st.Cwd, st.DispatchReadonly, ok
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

// takesReport says whether an event from a global report-only hook is for the hub and the counters. A session Persona
// started or the assistant reports through its own hooks (hooksplugin.go), so it is not taken twice. A report-only
// event never binds a pane (a claude that a tmux server started inherits the pane's variable without being in it, and
// would take the pane from the claude that is; the node finds the session of a pane by itself, panes_bind.go).
func (n *Node) takesReport(in hookInput) bool {
	sid := string(in.SessionID)
	if !validID(sid) || !hooks.ReportedEvent(in) {
		return false
	}
	_, ours := n.state.get(sid)
	return !ours && !n.isAssistantSession(sid)
}

func permissionDecision(d map[string]any) any {
	return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": d}}
}

// duplicateQuestionReason goes back to the model when two questions share one text, telling it how to ask again.
const duplicateQuestionReason = "这次提问里有两道题的题干完全一样，我没法把两道题的答案分别交给你。" +
	"请把每道题改成不同的问法，或者合并成一道多选题，然后重新调用 AskUserQuestion。"

// agentWatch is how often a hook waiting on the phone looks whether the claude it runs under still lives.
var agentWatch = 2 * time.Second

// agentGone says the claude seen with that start is surely gone (procGone); a variable so tests can say who lives.
var agentGone = procGone

// hooks.AsksPhone: the hook events that may wait on the phone (the cases of handleHook that call ask).
// bashNamesCua is whether a Bash call's input may hold a cua-driver call for cuaBashVerdict to check: its command
// names cua-driver (cuaCalls finds none otherwise). An input not read as a command is not checked there either.
func bashNamesCua(input json.RawMessage) bool {
	var c struct {
		Command string `json:"command"`
	}
	return json.Unmarshal(input, &c) == nil && shellWordsMention(c.Command, "cua-driver")
}

// bashNamesOp is whether a Bash call needs the op gate. It is deliberately textual: a command the parser cannot
// follow still reaches opBashVerdict, which then fails closed.
func bashNamesOp(input json.RawMessage) bool {
	var c struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &c) != nil {
		return false
	}
	calls, ok := opCalls(c.Command)
	return len(calls) > 0 || !ok
}

// watchAgent ends ctx once the claude the hook runs under is gone (killed, crashed, out of memory). Claude Code starts
// its hooks in their own process group on Linux and macOS, so a claude that dies without cleaning up leaves its hook
// waiting, and the card on the phone, until nodeclient.HookTimeout (#4344). Ending ctx withdraws the card the way the hook going
// away does (ask sends interaction.cancel). Gone takes two looks in a row, so one odd read does not withdraw the card
// of a claude still waiting. Not watched: a hook whose claude was not found (AgentPID 0), or one already gone when it
// asks (a pid from another pid namespace reads as gone). stop also waits for the watcher.
func (n *Node) watchAgent(ctx context.Context, req sockRequest) (_ context.Context, stop func()) {
	if req.AgentPID <= 0 || agentGone(req.AgentPID, req.AgentStart) {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		t := time.NewTicker(agentWatch)
		defer t.Stop()
		misses := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if !agentGone(req.AgentPID, req.AgentStart) {
				misses = 0
				continue
			}
			if misses++; misses >= 2 {
				cancel()
				return
			}
		}
	}()
	return ctx, func() { cancel(); <-exited }
}

// ask forwards an interaction to the hub and blocks until the phone answers, it expires, or the hook is cancelled.
// It fails with errNodeGone when the hub connection ends first: a resumable hook then asks the next node.
func (n *Node) ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	hooks.AfterEvent(ctx)
	if c, ok := ctx.Value(codexApprovalOwner{}).(*codexConn); ok {
		return c.askResumable(ctx, ix)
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
		n.outsideListGen.Add(1)
		n.flushOutsideSessions(ctx)
	}
	return func() {
		if leave() && n.isOutsideListed(id) {
			n.outsideListGen.Add(1)
			n.pokeOutsideSessionsAsync()
		}
	}
}

// fileRuleScope delegates the pure path-scope rule to internal/hooks.
func fileRuleScope(name string, input json.RawMessage) string {
	return hooks.FileRuleScope(name, input)
}

func toolSummary(name string, input json.RawMessage) string {
	return hooks.ToolSummary(name, input)
}

// callerTools are the agents' own tools that act for the agent calling them: the manager's
// (assistantwire.AgentToolNames: reporting to its supervisor; the decisions, thread, repositories and links of the
// todo it works on), handing a subtask to another computer and reading it back (assistant/dispatch.go), and a task
// leader's task_plan and task_review (assistant/task_leader.go), task_spawn, and file_transfer (its audit names
// the Agent that moved a file, assistant/file_transfer.go) and the shared knowledge tools. The manager's come from the list it
// reads itself, so a tool it adds there gets its caller here too (#9089: the repository tools were added to one list
// only, and every agent's call of them reached the hub with no session).
// onePasswordReadTools are the read-only 1Password metadata tools available to verified Persona Agent sessions
// (never returning secret values, notes, or OTP codes, and always executed quietly without desktop approval prompts).
var onePasswordReadTools = []string{"onepassword_vaults", "onepassword_search", "onepassword_item"}

func isOnePasswordReadTool(name string) bool {
	return slices.Contains(onePasswordReadTools, name)
}

var callerTools = slices.Concat(assistantwire.AgentToolNames, assistantwire.A2AToolNames, onePasswordReadTools, []string{
	"resource_status", "resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel", assistantwire.ResourceLaneTool, assistantwire.ResourceLaneControlTool,
	"dispatch_start", "dispatch_read", "task_plan", "task_review", "task_spawn", "secret_store", "file_transfer",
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
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.panes[pane]
}
