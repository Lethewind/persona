package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/turnend"
	"github.com/nwverse/persona/server/internal/node/codexspare"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/inboxpolicy"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/node/turnresume"
	"github.com/nwverse/persona/server/internal/promptcontent"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The assistant (the app's "Chat" tab) runs Claude Code headless — `<launcher> -p --input-format stream-json
// --output-format stream-json --include-partial-messages` — instead of in a herdr tab: nothing appears in herdr,
// tokens stream as they are generated, and switching the launcher (model) just restarts the process with --resume.
// A launcher that runs Codex gets `codex app-server` instead (assistant_codex.go).

// A long conversation is compacted (docs/assistant/assistant.md "Compaction"): every restart after the prompt cache expired (an hour)
// writes the whole context again, half a million tokens for an assistant conversation that had never been compacted.
// Claude Code compacts on its own once the context nears the auto-compact window, also under -p (tested on 2.1.314), by
// default the model's own window. Every conversation follows what the launcher declares (#3066:
// CLAUDE_CODE_AUTO_COMPACT_WINDOW, CLAUDE_CODE_MAX_CONTEXT_TOKENS, a managed launcher's CompactWindow / MaxContext /
// model window), else the model; only the main conversation and the leader conversations on a managed launcher or a
// native Claude Code launcher are held to the manager's assistant.main_compact_window when the launcher declares no
// smaller one (#7314, #15318).
// Codex alike with model_auto_compact_token_limit. Claude Code's own idle compaction only runs in interactive sessions,
// so a process about to be let go with more than 75% of its window in context (the declared one, else the one Claude
// Code reports; nodeassistant.IdleCompactDefault until either is known) is sent /compact first, while its cache is still warm: the
// next start reads a summary instead, and nobody waits for it.

// assistantAllowedTools run without asking outside Plan mode: Persona's own tools (the hub asks the phone itself before the ones that
// send something on the user's behalf — mail_send, phone writes; Feishu writes through an extension's gated command pass larkgate.go).
// Plan rejects MCP before consulting this list. Without the list every notify_user or schedule_followup waited for a tap on the phone,
// so a follow-up firing at night just stalled.
const assistantAllowedTools = "mcp__persona"

// assistantBuiltinTools keeps the headless assistant's file, shell, web, skill and sub-agent capabilities without
// the software-development, notebook, worktree, LSP, workflow and Claude-specific scheduling surfaces. Persona MCP
// tools are not affected by this built-in allow-list; scheduling and user questions use their Persona tools instead.
// ToolSearch is in the list because --tools filters it too: without it, the tools of every MCP server other than
// Persona's (deferred since #5838: the user's own servers, claude.ai connectors) are listed but can never be loaded
// (#5839).
const assistantBuiltinTools = "Bash,Read,Write,Edit,Monitor,Skill,Agent,ListAgents,SendMessage,TaskStop,WebFetch,WebSearch,ToolSearch"

// SendMessage is a Claude built-in, not a Persona MCP call, so the manager/node origin guard cannot classify its
// cross-Agent resume or message. Inbox handling keeps the investigation tools but must finish through inbox_suggest.
const assistantInboxBuiltinTools = "Bash,Read,Write,Edit,Monitor,Skill,Agent,ListAgents,TaskStop,WebFetch,WebSearch,ToolSearch"

var errAssistantOriginUnknown = errors.New(assistantwire.OriginUnavailableMessage)
var errAssistantOriginBusy = errors.New("conversation origin changed while the previous assistant process is busy")

// detachReaped takes a process whose Wait has returned out of its owner's tables (procs, akeys, spare) at once,
// before its group is swept: from here on its pid can be another process's, and a table still holding it would let
// that process speak as the conversation (localAssistantRoots). It returns the owner it was taken from, whether it was
// that owner's spare, and the turn recovery its exit finishes (nil: none).
func (n *Node) detachReaped(p *nodeassistant.Process) (owner *Node, wasSpare bool, recovery *nodeassistant.Recovery) {
	n.seat().Forget(p, false) // exited between two connections
	id, _ := nodeassistant.ExitSnapshot(p)
	var key string
	if c := p.Codex(); c != nil {
		key = c.StartedWith().Key
	}
	owner = ownerOf(p, n)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	current := owner.processes.Forget(id, key, p)
	if wasSpare = owner.processes.Spare() == p; wasSpare {
		owner.processes.TakeSpare()
	}
	if current {
		p.KeepLaunch(&owner.policy)                // a crash keeps it too (launchWritePolicy)
		if !p.Stopped() || !p.CacheWarmTripped() { // a retry that recycles its tripped proxy is already taking over this turn
			recovery = owner.recoveries().Of(id)
		}
	}
	return owner, wasSpare, recovery
}

// isAssistantSession tells assistant conversations (headless) apart from herdr sessions.
func (n *Node) isAssistantSession(id string) bool { return n.isAssistantSessionIn(id, nil) }

// isAssistantSessionIn is isAssistantSession with the assistant's project name and a Codex rollout's stat taken once
// per list pass (listRound).
func (n *Node) isAssistantSessionIn(id string, pass *listRound) bool {
	assistant, _ := n.assistantSessionRoute(id, pass)
	return assistant
}

func (n *Node) assistantSessionRoute(id string, pass *listRound) (assistant bool, cwd string) {
	if pass != nil {
		if r, ok := pass.assistantRoutes[id]; ok {
			return r.assistant, r.cwd
		}
		defer func() {
			if pass.assistantRoutes == nil {
				pass.assistantRoutes = make(map[string]assistantRouteMemo, 64)
			}
			pass.assistantRoutes[id] = assistantRouteMemo{assistant: assistant, cwd: cwd}
		}()
	}
	n.mu.Lock()
	ok := n.processes.Has(id)
	a := n.panes.View().Agent(id)
	knownPath := n.paths[id]
	n.mu.Unlock()
	if ok || n.externalStarts.has(id) || n.isRoundFork(id) {
		return true, ""
	}
	// A real host pane is stronger evidence than a working directory: users may resume a terminal session there.
	// Keep owned headless processes above this check, even if a stale host snapshot still mentions the session.
	if a.PaneID != "" {
		return false, ""
	}
	var st sessionState
	var hasState bool
	if n.state != nil {
		if st, hasState = n.state.get(id); hasState {
			if ((st.RuntimeAssistant || len(st.Guest) > 0 && pass.guestDirs().ext(n, st.Cwd)) && st.Pane == "") || n.roomFor(st.GuestKind, st.Cwd, pass) {
				return true, "" // a guest by its directory and the tools its record names: a revoked one has none (assistant_guest.go)
			}
			if cwd := n.resolvedCodexAssistantDir(id, st.Cwd, pass.codexFacts()); cwd != "" {
				if st.Cwd == "" {
					return true, cwd
				}
				return true, ""
			}
			if st.canRestoreCodexAssistant() && (st.OriginKnown || identity.IsAssistantDir(st.Cwd)) {
				if _, known := n.codexSource(id); known || st.Launcher == "codex" || strings.HasPrefix(id, "c0de-") {
					return true, ""
				}
			}
		}
	}
	// Only this node's own assistant directories, under any spelling of its data directory: another Persona's on this
	// computer have the same shape (#22961).
	// For a registered non-assistant Codex source without a runtime Claude transcript alias, findOwnTranscriptPath
	// takes its codexSource branch and can only return a Codex rollout or codex-app-history path; skip that full
	// lookup unless src.path itself lies in an assistant project directory.
	checkTranscript := true
	if !compat.IsAssistantTranscript(knownPath) && !(hasState && identity.IsAssistantDir(st.Cwd)) && n.runtimes.transcriptOf(id) == "" {
		if src, isCodex := n.codexSource(id); isCodex {
			checkTranscript = src.path != "" && pass.ownPersona(n).assistantProject(filepath.Base(filepath.Dir(src.path)))
		}
	}
	if checkTranscript {
		if p := n.transcriptPathIn(id, pass); p != "" && pass.ownPersona(n).assistantProject(filepath.Base(filepath.Dir(p))) {
			return true, ""
		}
	}
	// A conversation an agent runtime runs (assistant_runtime.go), listed before this node kept its state.
	if s, _, ok := n.runtimes.rowOf(id); ok && identity.IsAssistantDir(s.Cwd) && !s.IsAssistantSubagent() {
		return true, ""
	}
	return false, ""
}

// assistantResumable: conversation id can be continued, its process is running or its transcript is still on disk.
// A scheduled task's own conversation is sent with resume_only, so one that is gone (cleaned up after 30 days, or
// never written) starts a new conversation at the hub instead of a blank one under the old id (docs/assistant/assistant.md
// "Scheduled tasks").
func (n *Node) assistantResumable(id string) bool {
	if _, _, known := n.runtimes.belongs(id); known { // runtime ownership is independent of local state or id shape
		return true
	}
	if id == "" || !validID(id) {
		return false
	}
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	return (p != nil && p.Alive()) || n.transcriptPath(id) != ""
}

func (n *Node) isManagedRuntimeLauncher(name string) bool {
	if name == "" {
		return false
	}
	if m, ok := n.managed.Launcher(name); ok && m.AgentType() == "agy" {
		return true
	}
	if n.autoCompanions && !shellLauncherNames()[name] &&
		(name == agyRuntimeID || name == opencodeRuntimeID || name == kiroRuntimeID) {
		return true
	}
	if n.autoCompanionsOn() && hasDiscoveredAgyWrapperEnv(name) {
		return true
	}
	return false
}

// pendingAutoCompanionRuntime is the built-in companion (agy, opencode, kiro) whose own id prefixes id ("agy-…") when
// this node supervises the built-in companions; it does not say whether that companion is connected now.
func (n *Node) pendingAutoCompanionRuntime(id string) (string, bool) {
	if isAgyDesktopSessionID(id) {
		if n.runtimeHost != nil && n.runtimeHost.agyDesktopStarting() {
			return agyDesktopRuntimeID, true
		}
		return "", false
	}
	if !n.autoCompanionsOn() || !runtimeSessionID(id) {
		return "", false
	}
	for _, rtID := range []string{agyRuntimeID, opencodeRuntimeID, kiroRuntimeID} {
		if strings.HasPrefix(id, rtID+"-") {
			return rtID, true
		}
	}
	return "", false
}

// autoCompanionsOn: this node supervises the built-in companions: a stdio node sets it on itself, a resident node
// (`personad node --attach`) on the runtime host its connections share.
func (n *Node) autoCompanionsOn() bool {
	return n.autoCompanions || (n.runtimeHost != nil && n.runtimeHost.autoCompanions)
}

// runtimeResumablePending reports whether id looks like an existing runtime conversation whose runtime has not yet
// connected or finished pushing its first session list after a node restart.
func (n *Node) runtimeResumablePending(id, launcher string) bool {
	if id == "" || n.runtimes == nil {
		return false
	}
	var st sessionState
	var hasState bool
	if n.state != nil {
		st, hasState = n.state.get(id)
	}
	rl := launcherOr(st.Launcher, launcher)
	rt := n.assistantRuntime(rl)
	if rt == nil && launcher != "" && launcher != rl {
		rt = n.assistantRuntime(launcher)
	}
	if rt == nil && runtimeSessionID(id) {
		rt, _ = n.runtimes.assistantRuntimeByPrefix(id)
	}
	if rt != nil {
		return !rt.listedSessions()
	}
	if hasState && (runtimeSessionID(id) || st.EngineRuntime != "" || st.RemoteAgent || n.isManagedRuntimeLauncher(rl)) {
		return true
	}
	if n.isManagedRuntimeLauncher(launcher) {
		return true
	}
	if runtimeSessionID(id) {
		if _, pending := n.runtimes.unlistedAssistantRuntime(); pending {
			return true
		}
		if _, pending := n.pendingAutoCompanionRuntime(id); pending {
			return true
		}
	}
	return false
}

// checkAssistantResumable verifies that a resume_only send may continue conversation id.
// Unlike assistantResumable, it distinguishes a truly missing conversation ("is gone") from a runtime conversation
// whose owning runtime has not connected or pushed its initial session list yet after a restart (runtimeAway),
// and probes a ready runtime for older sessions outside its recent session window before concluding gone.
func (n *Node) checkAssistantResumable(ctx context.Context, id, launcher string) error {
	if n.assistantResumable(id) {
		return nil
	}
	if id == "" {
		return fmt.Errorf("conversation %s is gone", id)
	}
	if n.state != nil && n.state.isLoading() {
		if err := n.state.loaded(ctx); err != nil {
			return err
		}
		if n.assistantResumable(id) {
			return nil
		}
	}
	var st sessionState
	var hasState bool
	if n.state != nil {
		st, hasState = n.state.get(id)
	}
	if st.SegmentOperation != "" && st.AwaitingFirstMessage && validID(id) && !st.RuntimeAssistant && n.assistantRuntime(st.Launcher) == nil {
		// An empty Claude start has no transcript. Its reserved ID can be opened with --session-id again.
		agent, _ := n.assistantAgent(ctx, st.Launcher)
		switch agent {
		case "claude":
			return nil
		case "codex":
			return nodeassistant.W122SegmentMissingGeneration(w122SegmentDeps{}, ctx)
		}
	}
	if n.runtimes == nil {
		return fmt.Errorf("conversation %s is gone", id)
	}
	rl := launcherOr(st.Launcher, launcher)
	rt := n.assistantRuntime(rl)
	if rt == nil && launcher != "" && launcher != rl {
		rt = n.assistantRuntime(launcher)
	}
	if rt == nil && runtimeSessionID(id) {
		rt, _ = n.runtimes.assistantRuntimeByPrefix(id)
	}
	if rt != nil {
		if !rt.listedSessions() {
			return n.runtimeAway(ctx, cmp.Or(rt.label(), rl))
		}
		if !hasState {
			return fmt.Errorf("conversation %s is gone", id)
		}
		if gone := n.runtimes.goneOf(id); gone != nil {
			return fmt.Errorf("conversation %s is gone", id)
		}
		if rt.peer == nil {
			return n.runtimeAway(ctx, cmp.Or(rt.label(), rl))
		}
		cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		err := rt.peer.Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, &page)
		cancel()
		if hasSession(err) {
			n.runtimes.claim(rt, id)
			return nil
		}
		if rpcCode(err) == codeNotFound {
			n.runtimes.unclaim(id, err)
			return fmt.Errorf("conversation %s is gone", id)
		}
		return n.runtimeAway(ctx, cmp.Or(rt.label(), rl))
	}
	if hasState && (runtimeSessionID(id) || st.EngineRuntime != "" || st.RemoteAgent || n.isManagedRuntimeLauncher(rl)) {
		return n.runtimeAway(ctx, cmp.Or(rl, st.EngineRuntime))
	}
	if n.isManagedRuntimeLauncher(launcher) {
		return n.runtimeAway(ctx, launcher)
	}
	if runtimeSessionID(id) {
		if label, pending := n.runtimes.unlistedAssistantRuntime(); pending {
			return n.runtimeAway(ctx, cmp.Or(rl, label))
		}
		if rtID, pending := n.pendingAutoCompanionRuntime(id); pending {
			return n.runtimeAway(ctx, cmp.Or(rl, rtID))
		}
	}
	return fmt.Errorf("conversation %s is gone", id)
}

// assistantInputOrigin resolves an existing conversation's origin for both content checks and sends.
func assistantInputOrigin(st sessionState, requested modelExecution, resume bool) (origin string, known bool) {
	return nodeassistant.InputOrigin(requested.Origin, requested.OriginKnown, st.OriginKnown, resume, st.Origin)
}

// assistantSend delivers a user message, starting or restarting the headless claude when needed.
// id == "" starts a new conversation and returns its id.
func (n *Node) assistantSend(ctx context.Context, id, cwd, launcher, text string, images []proto.Image, mode, effort string, options ...modelExecution) (_ string, sendErr error) {
	if webBundleSessionReserved(id, assistant.NewIDFrom(ctx)) {
		return "", errWebBundleReviewSession
	}
	if text != "" || len(images) != 0 {
		n.inputCacheWarm(id)
	}
	clientID := sessionexec.SendTrace(ctx)
	timing := telemetry.NodeSendIn(ctx, n.logf, proto.SendTraceID(clientID), rpc.CallerTrace(ctx)).Via("assistant")
	defer func() { timing.End(sendErr) }() // the node's span of the send, unless input_written ended it
	timing.Mark("assistant_received", true)
	if launcher != "" && !validNodeLauncherName(launcher) {
		return "", fmt.Errorf("invalid launcher %q", launcher)
	}
	if id != "" || assistant.NewIDFrom(ctx) != "" {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return "", err
		}
	}
	strictRuntime := n.strictRuntimeSession(id, executionOption(options).Strict)
	if id != "" && !validID(id) && !n.runtimeAssistant(id) && !strictRuntime {
		return "", fmt.Errorf("invalid session id %q", id)
	}
	externalLauncher := launcher
	if externalLauncher == "" && id != "" {
		if saved, ok := n.state.get(id); ok {
			externalLauncher = saved.Launcher
		}
	}
	if proto.IsExternalLauncher(externalLauncher) {
		key := cmp.Or(id, assistant.NewIDFrom(ctx))
		if key != "" {
			var finish func()
			ctx, finish = n.beginExternalStartup(ctx, key)
			defer finish()
		}
	}
	var previousStopAt int64
	if id != "" {
		release, err := n.beginInput(ctx, id)
		if err != nil {
			return "", err
		}
		defer release()
		state, _ := n.state.get(id)
		previousStopAt = state.StopCauseAt
		if err := n.a2aSendReady(ctx, id); err != nil {
			return "", err
		}
	}
	if state, ok := n.state.get(id); ok && state.SegmentRetired {
		return "", refusal("conversation_retired", i18n.T(i18n.From(ctx), "rpc-errors.conversation_retired"), nil)
	}
	if externalStartupOf(ctx) != nil && ctx.Err() != nil {
		return "", externalAdapterError(ctx, ctx.Err())
	}
	timing.Mark("typing_locked", true)
	n.mu.Lock()
	runningProc := n.processes.Session(id)
	n.mu.Unlock()
	if err := n.checkLiveAssistantDir(nodeassistant.RefTo(runningProc)); err != nil {
		return "", err
	}
	if err := turnresume.SendGate(ctx, n, id); err != nil {
		return "", err
	}
	if strings.HasPrefix(runtimeextras.ClientMsgIDFrom(ctx), "model-retry:") {
		st, _ := n.state.get(id)
		if st.StopCause != "" && !st.StopCause.AllowsSupervisorResume() {
			return "", n.stoppedRefusal(id)
		}
		if st.TaskExecution {
			return "", errAssistantRecoveryCancelled // a stale manager wake cannot take over the task's strict retry
		}
	}
	recovery, restart := assistantRecoveryOf(ctx)
	recoverySwitched := false
	var recoveryProc *nodeassistant.Process
	var recoveryTasksRevision uint64
	if recovery != nil {
		n.mu.Lock()
		valid := n.recoveries().Of(id) == recovery
		recoverySwitched = n.recoveries().Switched(id, recovery)
		p := n.processes.Session(id)
		n.mu.Unlock()
		if !valid {
			return "", errAssistantRecoveryCancelled
		}
		restart = restart || p.CacheWarmTripped()
		if restart {
			if p == nil {
				return "", errAssistantRecoveryTasks
			}
			// A successful explicit empty list is the only proof that a restart kills no background work.
			if p.Codex() != nil {
				if !syncTasks(ctx, p) {
					return "", errAssistantRecoveryTasks
				}
			} else if p.StartedWith().Agent == "claude" {
				p.SyncClaudeTasks(ctx)
			}
			revision, safe := p.TasksNone()
			recoveryProc, recoveryTasksRevision = p, revision
			if !safe {
				return "", errAssistantRecoveryTasks
			}
			// The old process stops below, once the new start is checked: one refused here keeps the conversation (#3495).
		}
	} else {
		n.cancelAssistantRecovery(id)
	}
	restartForRecovery := recovery != nil && restart
	resume := id != ""
	if resume && recovery == nil {
		// Never replay a refused target from a logical segment or a stale pick.
		if pendingMode, pendingEffort, failed := n.assistantExec().PendingModes(id); failed && (pendingMode != "" && mode == pendingMode || pendingEffort != "" && effort == pendingEffort) {
			return "", refusal(proto.CodeModesUnsupported, i18n.T(i18n.From(ctx), "rpc-errors.session_modes_unavailable"), map[string]any{"delivered": "none"})
		}
		if err := n.flushConversationEdit(ctx, id); err != nil {
			return "", err
		}
	}
	st, _ := n.state.get(id)
	if resume && cwd == "" && st.Cwd == "" {
		cwd = n.resolvedCodexAssistantDir(id, st.Cwd, nil)
	}
	if executionOption(options).Strict {
		if err := n.checkTaskDirectory(id, cwd, launcher); err != nil {
			return "", err
		}
		_, _, strictRuntime = n.runtimes.belongs(id)
	}
	// External authority and the raw runtime must be checked before guest/resume normalization can replace options.
	requested := executionOption(options)
	callerModeExplicit := requested.PermissionModeExplicit && mode != ""
	public := requested.Public // audience belongs to this input, even when launcher normalization replaces execution
	requestedLauncher := launcherOr(launcher, st.Launcher)
	if proto.IsExternalLauncher(requestedLauncher) || requested.External != nil {
		bindingID := id
		if bindingID == "" {
			bindingID = assistant.NewIDFrom(ctx)
		}
		if err := n.checkExternalAssistant(ctx, bindingID, requestedLauncher, requested, false); err != nil {
			return "", err
		}
	}
	// Read and consume the one-shot choice before guest or launcher normalization can replace options. A resumed send
	// must never lose an explicit tier and quietly continue on the thread's current speed.
	startTier := executionOption(options).ServiceTier
	if startTier != "" {
		options = slices.Clone(options)
		for i := range options {
			options[i].ServiceTier = ""
		}
		if resume {
			return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_start_only")
		}
	}
	if err := n.validAssistantModes(ctx, launcherOr(launcher, st.Launcher), mode, effort); err != nil {
		return "", err
	}
	isMain, mainWindow := executionOption(options).IsMain, executionOption(options).MainCompactWindow
	isLeader := executionOption(options).IsLeader
	policy := executionOption(options).SupervisionInstructions
	policyResolved := executionOption(options).SupervisionResolved || policy != ""
	policyRole := executionOption(options).SupervisionRole
	policyRoleResolved := executionOption(options).SupervisionRoleResolved || policyRole != assistantwire.SupervisionRoleNone
	stoppedBackgroundTasks := stoppedBackgroundTasksFrom(ctx)
	if !policyResolved {
		policy = st.SupervisionInstructions
	}
	// The tone card follows its own key: absent keeps the stored card (an A2A delivery, a node-local send), "" clears it.
	style := executionOption(options).StyleInstructions
	if !executionOption(options).StyleResolved && style == "" {
		style = st.StyleInstructions
	}
	systemPrompt := executionOption(options).SystemPrompt
	if !executionOption(options).SystemPromptResolved && systemPrompt == "" {
		systemPrompt = st.SystemPrompt
	}
	if !policyRoleResolved {
		if !policyResolved {
			policyRole = st.SupervisionRole
		} else {
			policyRole = assistantwire.SupervisionRoleNone
		}
	}
	interject := executionOption(options).Interject // this message, not the conversation (assistant_interject.go)
	if len(options) == 0 {
		isMain, mainWindow = st.IsMain, st.MainCompactWindow
		isLeader = st.IsLeader
	}
	// A guest conversation (assistant_guest.go): a new one asked for, or one that is.
	guest, guestKind, guestWebRead := st.Guest, st.GuestKind, st.GuestWebRead
	guestIsRoom := false
	if !resume {
		guest, guestKind, guestWebRead = nodekit.GuestToolsFrom(ctx), nodekit.GuestKindFrom(ctx), nodekit.GuestWebReadFrom(ctx)
		if guest == nil && guestKind == "" {
			// Refuse starting an unisolated (non-guest) assistant (Claude, Codex, etc.) inside a guest/room directory
			// or colliding with an existing guest/meeting-room session ID via new_session_id.
			if newID := assistant.NewIDFrom(ctx); newID != "" {
				if isGuest, isRoom, _, _, _ := n.guestSessionInfo(newID, cwd); isGuest {
					if isRoom {
						return "", errRoomRecord
					}
					return "", errGuestAgent
				}
			}
			if n.roomCwd(cwd) {
				return "", errRoomRecord
			}
			if n.guestExtensionCwd(cwd) {
				return "", errGuestAgent
			}
		} else {
			guestIsRoom = guestKind == guestMeeting || n.roomCwd(cwd)
			effectiveKind := guestKind
			if guestIsRoom {
				effectiveKind = guestMeeting
			}
			if assistant.CheckGuestToolsForKind(effectiveKind, guest) != nil {
				if guestIsRoom {
					return "", errRoomRecord
				}
				return "", errGuestAgent
			}
		}
	} else {
		isGuest, isRoom, infoKind, infoTools, _ := n.guestSessionInfo(id, cwd)
		if isGuest {
			guestIsRoom = isRoom
			// A guest (including a meeting's room or corrupted .persona/guest record) is never resumed without its
			// validated tool list: without it its process would run with the owner assistant's built-in tools and setup.
			effectiveKind := infoKind
			if isRoom {
				effectiveKind = guestMeeting
			}
			if assistant.CheckGuestToolsForKind(effectiveKind, infoTools) != nil {
				if isRoom {
					return "", errRoomRecord
				}
				return "", errGuestAgent
			}
			guest = infoTools
			if guestKind == "" {
				guestKind = infoKind
			}
			if isRoom && st.GuestKind != guestMeeting {
				guestKind = guestMeeting
				n.state.confirmMeetingKind(id)
			}
		}
	}
	if guest == nil && requested.Visitor {
		if resume && !st.Visitor && !n.isVisitorSession(id) {
			return "", nodekit.ErrVisitorMismatch
		}
		if !resume && assistant.NewIDFrom(ctx) != "" {
			if existing, ok := n.state.get(assistant.NewIDFrom(ctx)); ok && !existing.Visitor {
				return "", nodekit.ErrVisitorMismatch
			}
		}
	}
	visitor := guest == nil && ((!resume && requested.Visitor) || st.Visitor || n.isVisitorSession(id))
	router, routerErr := modelswitch.ResolveRouterSessionState(requested.SessionProfile, st.SessionProfile, resume)
	if guest == nil && !visitor {
		if routerErr != nil {
			return "", routerErr
		}
		if router {
			if mode, routerErr = modelswitch.ResolveRouterMode(true, mode, callerModeExplicit); routerErr != nil {
				return "", refusal(assistantwire.CodeRouterPermissionUnsupported, routerErr.Error(), nil)
			}
		}
	} else {
		router = false
	}
	if guest != nil && mode != "" && mode != proto.ModeDefault {
		// Guests (both Claude and runtime) never escalate permission mode or inherit persisted/cached non-default modes.
		mode = ""
	}
	if visitor {
		mode = proto.ModeDefault
	}
	origin, originKnown := assistantInputOrigin(st, requested, resume)
	if resume && requested.OriginDecisionRequired && !originKnown && guest == nil && !visitor {
		// A pre-upgrade record has no ordinary-origin decision. Neither an older manager's send nor a non-empty caller
		// origin proves one; wait for the new manager's explicit origin_known instead of starting ordinary built-ins.
		return "", assistantStartupRefusal(errAssistantOriginUnknown)
	}
	if mode == "" && guest == nil && !visitor {
		var running, onRuntime bool
		var runtimeAgent string
		if resume {
			n.mu.Lock()
			p := n.processes.Session(id)
			running = p != nil && p.Alive()
			n.mu.Unlock()
			if row, h, ok := n.runtimes.rowOf(id); ok {
				onRuntime = true
				running = row.Status != proto.StatusOffline
				runtimeAgent = cmp.Or(row.Agent, h.agent())
			} else {
				_, _, runtimeOwned := n.runtimes.belongs(id)
				onRuntime = runtimeOwned || n.runtimeAssistant(id)
			}
		}
		// A deliberate conversation choice wins. For Claude Code and TRAE, a stopped/new process follows the manager's current
		// default; legacy AppMode/transcript evidence is used only when an older manager supplied no default. Other
		// agents always keep that legacy precedence, and a live process keeps its mode until a later stopped resume.
		if st.AppModeExplicit {
			mode = st.AppMode
		}
		if mode == "" && !running && requested.DefaultPermissionMode != "" {
			defaultAgent := ""
			if resume {
				if onRuntime {
					defaultAgent = cmp.Or(runtimeAgent, assistantOnRuntime)
				} else {
					defaultAgent = n.conversationAgent(id)
				}
			}
			if defaultAgent == "" {
				defaultAgent, _ = n.assistantAgent(ctx, launcherOr(requestedLauncher, "claude"))
			}
			if defaultAgent == "claude" || defaultAgent == traexAgent ||
				(!resume && defaultAgent == cursorAgent && cursor.ECursorACPPermissionModes.Has(requested.DefaultPermissionMode)) {
				mode = requested.DefaultPermissionMode
			}
		}
		if mode == "" {
			mode = st.AppMode
		}
		if mode == "" {
			mode = cmp.Or(n.assistantModeOf(id), proto.ModeBypass)
		}
	}
	if origin == originInbox && guest == nil {
		// Only the manager's dedicated field may carry the AI twin's own saved mode. The generic caller mode and an older
		// manager's missing field stay in default. A live process keeps its mode; a new or stopped process uses the setting.
		alreadyInbox := st.Origin == originInbox
		keepCurrent := false
		if resume && alreadyInbox {
			n.mu.Lock()
			p := n.processes.Session(id)
			keepCurrent = p != nil && p.Alive()
			n.mu.Unlock()
			if !keepCurrent {
				if row, _, ok := n.runtimes.rowOf(id); ok && row.Status != proto.StatusOffline {
					keepCurrent = true
				}
			}
		}
		current := ""
		if keepCurrent {
			// The incoming generic mode is caller-controlled, not evidence of what this process runs. Read the live
			// conversation's actual mode so neither an old nor a current manager can elevate it through that field.
			current, _ = n.modesOf(id)
			current = cmp.Or(current, st.AppMode, proto.ModeDefault)
		}
		mode = inboxpolicy.PermissionMode(requested.InboxPermissionMode, current, keepCurrent)
	}
	if err := checkFileReferenceAudience(ctx, text, origin, guest != nil || visitor, public); err != nil {
		return "", err
	}
	if guest != nil || visitor {
		if refs, err := assistantskills.References(text); err != nil || len(refs) != 0 {
			return "", skillSelectionError(assistantskills.ErrReference)
		}
		if guest != nil && resume {
			launcher, options = "", nil // it keeps what it started on (the hub sends none either)
		}
	}
	crossEngineResume := false
	own, switched, err := n.assistantResumeLauncher(ctx, id, launcher, st)
	if err != nil {
		return "", err
	}
	if switched && !strictRuntime {
		if executionOption(options).Strict {
			return "", errors.New("task execution context differs from this conversation; start a new conversation")
		}
		n.logger.Printf("assistant %s: resumes on %s, the kind of agent it was started on, not on %s", short(id), launcherOr(own, st.Launcher), launcher)
		launcher, options = own, nil // the model picked for the other launcher is not this one's
		crossEngineResume = true
	}
	execution := executionOption(options)
	turnresume.ArmFlags(ctx, &execution.TurnResumeToolsDisabled, &execution.OriginDecisionRequired)
	execution.Public = public
	execution.Origin = origin
	// A new conversation has no legacy origin to recover. A resumed one gets here only with the manager's explicit
	// decision or a previously persisted one; internal sends retain the decision already in session state.
	execution.OriginKnown = originKnown
	execution.Visitor = visitor
	if router {
		execution.SessionProfile = assistantwire.SessionProfileRouter
	}
	if execution.Source.Role == "" {
		execution.Source = st.ModelSource
	}
	// An agent runtime's launcher, or a conversation one runs (assistant_runtime.go): it keeps its model; the node
	// keeps the conversation's state, snapshot, mode and memory.
	rl := launcherOr(launcher, st.Launcher)
	if proto.IsExternalLauncher(rl) {
		if router {
			return "", refusal(assistantwire.CodeRouterRuntimeUnsupported, "external launchers do not support isolated router sessions", nil)
		}
		if visitor {
			n.logVisitorWithoutIsolation(cmp.Or(id, assistant.NewIDFrom(ctx)), rl)
		}
		execution.IsMain = isMain && guest == nil && !visitor
		bindingID := id
		if bindingID == "" {
			bindingID = assistant.NewIDFrom(ctx)
		}
		if err := n.checkExternalAssistant(ctx, bindingID, rl, execution, false); err != nil {
			return "", err
		}
	}
	// Cursor ACP main-assistant route (cursoracp_assistant.go): keeps Caps.Assistant=false and authorizes
	// MCP strictly via Node.cursorAssistantRoots root-PID lineage binding.
	if cursorH, cursorRuns := n.cursorAssistantRoute(id, rl); cursorH != nil || cursorRuns || n.cursorAssistantLauncher(rl) {
		infoGuest := false
		if id != "" {
			infoGuest, _, _, _, _ = n.guestSessionInfo(id, cwd)
		}
		if err := nodekit.OwnersOnly(ctx, guest != nil || infoGuest, visitor, errGuestAgent); err != nil {
			return "", err
		}
		if router {
			return "", refusal(assistantwire.CodeRouterRuntimeUnsupported, "cursor ACP does not support isolated router sessions", nil)
		}
		if startTier != "" {
			return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_unsupported")
		}
		if id != "" && !cursorRuns {
			return "", nodeassistant.AgentSwitchNewConversationRefusal(ctx)
		}
		if err := n.checkSessionFileCwd(ctx, id, cwd, text, st); err != nil {
			return "", err
		}
		skillCwd := n.runtimeAssistantCwd(id, cwd, st)
		selected, err := n.selectedSkills(ctx, id, skillCwd, rl, text, execution)
		if err != nil {
			return "", err
		}
		superviseRoundFrom(ctx).set(roundKept, roundWhyUnsupported)
		return n.assistantSendCursorACP(ctx, cursorH, id, cwd, rl, text, images, mode, effort, execution, isMain, callerModeExplicit, origin, originKnown, selected)
	}
	onRuntime, runs := n.assistantRuntimeRoute(id, rl, strictRuntime)
	if nodekit.VisitorBinding(ctx) != "" && !n.runtimeSupportsGuest(onRuntime) || nodekit.VisitorRuntime(ctx) != "" && (onRuntime == nil || id != "") {
		return "", nodekit.ErrVisitorMismatch
	}
	if strings.HasPrefix(rl, agyProfilePrefix) && onRuntime == nil && !runs {
		return "", errors.New("agy-profile: a local Antigravity companion is required")
	}
	if onRuntime != nil || runs {
		infoGuest := false
		if id != "" {
			infoGuest, _, _, _, _ = n.guestSessionInfo(id, cwd)
		}
		isGuest := guest != nil || infoGuest
		if isGuest {
			targetRuntime := onRuntime
			if targetRuntime == nil && id != "" {
				var label string
				var known bool
				targetRuntime, label, known = n.runtimes.belongs(id)
				if targetRuntime == nil && known {
					return "", n.runtimeAway(ctx, cmp.Or(label, rl))
				}
			}
			if !n.runtimeSupportsGuest(targetRuntime) {
				return "", errGuestAgent
			}
			mode = proto.ModeDefault
		}
		if visitor && !isGuest {
			ctx = nodekit.WithVisitor(ctx)
			mode = proto.ModeDefault
		}
		var fileRuntime *runtimeConn
		if refs, err := promptcontent.Files(text); err != nil || len(refs) > 0 {
			var ok bool
			fileRuntime, ok = n.promptFileRuntimeFor(id, launcher, onRuntime, runs)
			if !ok {
				return "", fileRuntimeUnsupported(ctx)
			}
		}
		if origin == originInbox && !isGuest {
			targetRuntime := onRuntime
			if targetRuntime == nil && id != "" {
				var label string
				var known bool
				targetRuntime, label, known = n.runtimes.belongs(id)
				if targetRuntime == nil && known && st.Origin == originInbox {
					return "", n.runtimeAway(ctx, cmp.Or(label, rl))
				}
			}
			if !n.runtimeSupportsInbox(targetRuntime) {
				// External runtimes and older companions do not attest origin before tool/MCP loading. Refuse rather
				// than leave an unguarded startup window; verified built-in Antigravity, Claude, and Codex enforce I1-I11.
				return "", refusal(
					proto.CodeLauncherIncompatible,
					i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
					map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"},
				)
			}
			if resume && !originKnown {
				return "", assistantStartupRefusal(errAssistantOriginUnknown)
			}
			if mode == "auto" || mode == proto.ModePlan {
				mode = proto.ModeDefault
			}
		}
		if startTier != "" {
			return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_unsupported")
		}
		if execution.ConfigDir != "" && !isGuest {
			return "", errors.New(assistantwire.ConfigDirClaudeOnly)
		}
		if !execution.Orchestrator.Empty() {
			if onRuntime == nil {
				_, label, _ := n.runtimes.belongs(id)
				return "", n.runtimeAway(ctx, cmp.Or(rl, label))
			}
			if onRuntime.agent() != agyAgent {
				return "", refusal("unsupported", "orchestrator settings require an Antigravity runtime", nil)
			}
		}
		if id != "" && (onRuntime == nil || !runs) && !(runs && launcher == "") { // another kind of agent than its own
			return "", nodeassistant.AgentSwitchNewConversationRefusal(ctx)
		}
		if err := n.checkSessionFileCwd(ctx, id, cwd, text, st); err != nil {
			return "", err
		}
		skillCwd := n.runtimeAssistantCwd(id, cwd, st)
		fileLauncher := rl
		if fileLauncher == "" && fileRuntime != nil {
			fileLauncher = fileRuntime.id()
		}
		files, err := n.selectedFiles(ctx, text, skillCwd, fileLauncher, execution.Runtime)
		if err != nil {
			return "", err
		}
		if len(files) > 0 {
			cwd = skillCwd
		}
		selected, err := n.selectedSkills(ctx, id, skillCwd, rl, text, execution)
		if err != nil {
			return "", err
		}
		if len(files) > 0 {
			text += "\n\n" + prompts.RenderAssistantSelectedFiles(files, agentPromptLanguage(ctx))
		}
		eff := effort
		if eff == "" {
			eff = execution.Effort
		}
		execution.SystemPrompt = systemPrompt
		ctx = context.WithValue(ctx, runtimeCacheExecutionKey{}, execution)
		ctx = assistant.WithOrchestrator(ctx, execution.Orchestrator)
		ctx = assistant.WithInterject(ctx, interject)
		ctx = context.WithValue(ctx, runtimeMainConversationKey{}, isMain && guest == nil)
		superviseRoundFrom(ctx).set(roundKept, roundWhyUnsupported) // a runtime keeps its own context (assistant_round.go)
		return n.assistantSendRuntime(telemetry.WithNodeSend(ctx, timing), onRuntime, id, cwd, rl, text, images, mode, execution.Public, execution.Strict, callerModeExplicit, origin, originKnown, selected, previousStopAt, execution.Model, eff, policy, style)
	}
	if !execution.Orchestrator.Empty() {
		return "", refusal("unsupported", "orchestrator settings require an Antigravity runtime", nil)
	}
	if len(options) == 0 || (execution.Fingerprint == "" && execution.Model == "") {
		if launcher == "" || launcher == st.Launcher {
			// What it ran, with this message's claude_interactive: the manager's switch, sent with every message, not a
			// model pick (assistant_tui.go). Without it a message that picks no model (a supervision message, a relay)
			// started claude -p, and restarted a conversation that runs interactive Claude Code.
			execution = modelExecution{Source: execution.Source, CacheKeepalive: execution.CacheKeepalive, Strict: execution.Strict, Model: st.Model, Effort: st.ModelEffort, UseEffort: st.ModelFingerprint != "", Fingerprint: st.ModelFingerprint, SupervisionInstructions: st.SupervisionInstructions, SupervisionRole: st.SupervisionRole, StyleInstructions: st.StyleInstructions, SessionProfile: assistantwire.SessionProfile(st.SessionProfile), SystemPrompt: st.SystemPrompt, Origin: origin, OriginKnown: originKnown, Visitor: visitor, Interactive: execution.Interactive, FollowsSetting: execution.FollowsSetting || st.FollowsSetting || (crossEngineResume && requested.FollowsSetting), PersistedModel: st.Model != "" && guest == nil && !visitor}
		}
	}
	if launcher != "" && st.Launcher != "" && launcher != st.Launcher && execution.Fingerprint == "" {
		execution.UseEffort = true
		execution.Fingerprint = "launcher-default"
	}
	execution.Public = public
	if effort != "" {
		execution.Effort = effort
	}
	if execution.PersistedModel && execution.Model != "" && !proto.ValidModelID(execution.Model) {
		execution.Model, execution.Effort, execution.UseEffort, execution.Fingerprint, execution.PersistedModel = "", effort, true, "launcher-default", false
	}
	if err := execution.checkModel(); err != nil {
		return "", err
	}
	if err := n.validAssistantModes(ctx, rl, "", execution.Effort); err != nil {
		return "", err
	}
	if launcher == "" && id != "" {
		launcher = st.Launcher
	}
	if launcher == "" && resume && n.conversationAgent(id) == "codex" {
		launcher = "codex"
	}
	if launcher == "" {
		launcher = "claude"
	}
	if err := n.ensureManaged(ctx, launcher); err != nil { // the conversation's own provider (managed.go)
		return "", err
	}
	if execution.PersistedModel && execution.Model != "" {
		n.sanitizePersistedModel(ctx, id, launcher, st, &execution, crossEngineResume, isMain || st.IsMain || execution.FollowsSetting, effort)
	}
	if crossEngineResume && execution.Model == "" && execution.Fingerprint == "" && guest == nil {
		execution.UseEffort = true
		execution.Fingerprint = "launcher-default"
	}
	execution.IsMain = isMain && guest == nil
	isSupervision := resume && assistant.IsSupervision(ctx)
	execution.Supervision = isSupervision
	protected := strictProtectedExecution(execution) || n.recoveryProtected(id)
	if recovery == nil && id != "" && protected {
		// Discard a pre-upgrade fallback hold/marker. The manager's current model choice is authoritative,
		// even while that model is still quota-limited; do not probe or substitute another execution.
		if n.processes.Holding(id) || n.modelRecovery(id) != nil {
			n.releaseModelRecovery(id, execution.Model)
		}
	}
	if recovery == nil && id != "" && !protected && !execution.Strict && !proto.IsExternalLauncher(launcher) {
		askedModel := execution.Model
		// The fallback that answered (#3788). holdExpired is declared apart: ":=" would shadow execution in this block.
		var holdExpired bool
		execution, holdExpired = n.heldFallbackWithExpiry(id, launcher, execution)
		execution = n.applyModelRecoveryReturn(ctx, id, askedModel, execution, holdExpired)
	}
	execution.IsMain = isMain && guest == nil && !visitor
	execution.IsLeader = isLeader && guest == nil && !visitor && !execution.IsMain
	// The window the manager holds the main conversation and each leader conversation to (#7314, #15318), never a
	// guest's. Managed launchers and unmanaged native Claude launchers apply it (capWindow); anywhere else it would
	// only change the fingerprint and restart the conversation for nothing.
	execution.MainCompactWindow = 0
	if guest == nil && !visitor {
		execution.MainCompactWindow = n.mainWindowOn(launcher, mainWindow)
	}
	execution.SupervisionInstructions = st.SupervisionInstructions
	execution.SupervisionRole = st.SupervisionRole
	if policyResolved {
		execution.SupervisionInstructions = policy
		execution.SupervisionRole = policyRole
	} else if policyRoleResolved {
		execution.SupervisionRole = policyRole
	}
	execution.StyleInstructions, execution.SystemPrompt = style, systemPrompt
	if router {
		execution.SessionProfile = assistantwire.SessionProfileRouter
	}
	if guest != nil || visitor {
		execution.FixedInstructions, execution.SupervisionInstructions = "", ""
		execution.SupervisionRole = assistantwire.SupervisionRoleNone
		execution.StyleInstructions, execution.SystemPrompt, execution.SessionProfile = "", "", assistantwire.SessionProfileDefault
		if visitor {
			execution.CacheKeepalive, execution.Interactive = nil, false
		}
	}
	var existing *nodeassistant.Process
	if proto.IsExternalLauncher(launcher) {
		n.mu.Lock()
		existing = n.processes.Session(id)
		n.mu.Unlock()
	}
	if execution.Model != "" && !existing.RunsExternalModel(launcher, execution.Model) {
		if _, err := n.launcherModelCheck(ctx, launcher, execution.Model); err != nil {
			return "", nodekit.PreparationFailed(err) // a probe that ran out of time sent nothing
		}
		timing.Mark("model_checked", true) // a launcher probe when its kept one is stale (assistant_profile_probe.go)
	}
	execution.IsMain = isMain && guest == nil && !visitor
	agent, err := n.assistantAgent(ctx, launcher)
	if err != nil {
		return "", err
	}
	timing.Mark("agent_resolved", true)
	if agent == "codex" {
		// Neither the Claude terminal mode nor the cache refresh proxy is used by
		// the Codex app-server. Keep them out of both startup and reuse decisions.
		execution.Interactive, execution.CacheKeepalive = false, nil
	}
	if startTier != "" && agent != "codex" {
		return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_unsupported")
	}
	if guest != nil && agent != "claude" {
		return "", errGuestAgent
	}
	if visitor && agent != "claude" && agent != "codex" {
		n.logVisitorWithoutIsolation(cmp.Or(id, assistant.NewIDFrom(ctx)), cmp.Or(agent, launcher))
	}
	if resume && agent == "codex" {
		if runningProc != nil && runningProc.Alive() {
			cwd = runningProc.StartedWith().Cwd
		} else if cwd, err = n.codexAssistantResumeDir(id, st); err != nil {
			return "", err
		}
	}
	asked := ""
	if agent == "claude" {
		if _, err := n.resolveClaudeModelArg(ctx, launcher, execution.Model); err != nil {
			return "", err
		}
		asked = n.startProfile(executionOption(options).ConfigDir, guestKind, resume)
		execution.ConfigDir, err = n.assistantProfileSelection(ctx, id, launcher, asked, resume)
		if err != nil {
			return "", err
		}
		timing.Mark("profile_selected", true)
	} else if executionOption(options).ConfigDir != "" {
		return "", errors.New(assistantwire.ConfigDirClaudeOnly)
	}
	execution.StartupContext = telemetry.WithNodeSend(ctx, timing)
	// Validate the file scope before taking a spare or persisting a conversation.
	fileCwd := cwd
	if guest != nil {
		if fileCwd == "" {
			fileCwd = strings.TrimSpace(st.Cwd)
		}
		if err := n.checkGuestCwd(guestIsRoom, fileCwd); err != nil {
			return "", err
		}
	} else if fileCwd == "" {
		fileCwd = n.storedCwd(st.Cwd)
	}
	files, err := n.selectedFiles(ctx, text, fileCwd, launcher, execution.Runtime)
	if err != nil {
		return "", err
	}
	timing.Mark("files_selected", true)
	if len(files) > 0 {
		// An empty cwd would let a new send adopt a spare in any directory. Require the directory that was checked.
		cwd = fileCwd
	}
	{
		isolated := guest != nil || visitor
		prepCwd := cmp.Or(cwd, fileCwd)
		fixed, _ := nodeassistant.ReadPreparedInstructions(prepCwd, agent != "claude")
		sup := execution.SupervisionInstructions
		if !isolated && execution.IsMain && execution.Origin != originInbox && execution.External == nil && !n.preparedPrompt(prepCwd).direct {
			sup = nodekit.GuidedMainPolicy(prepCwd, n.preparedPrompt(prepCwd).guidedReference, execution.SupervisionRole, sup)
		}
		eff, next, frozen := nodeassistant.ResolveExecutionOpening(resume, st.Opening, isolated, record.NewOpeningInputs(
			fixed, sup, execution.SupervisionRole, execution.StyleInstructions, execution.SystemPrompt,
		))
		execution.FixedInstructions, execution.SupervisionInstructions, execution.SupervisionRole, execution.StyleInstructions, execution.SystemPrompt = eff.Parts()
		execution.OpeningFrozen, execution.opening = frozen, next
	}
	var p *nodeassistant.Process
	var preStateWritten, spawnedHere bool
	var rewindBackupPath, rewindOrigPath string
	preDeliveryErr := func() error {
		if ctx.Err() == nil {
			return nil
		}
		err := nodekit.PreStartContextError(ctx, timing.Start())
		if proto.IsExternalLauncher(launcher) {
			err = externalAdapterError(ctx, ctx.Err())
		}
		if spawnedHere {
			n.stopAssistantProcess(id)
			n.notifySessionsSoon()
		} else if preStateWritten && id != "" {
			n.state.abandonStart(id)
		}
		if rewindBackupPath != "" {
			n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
		}
		return err
	}
	if id == "" && guest != nil {
		// Never the warm spare: it was started with the assistant's tools. Its process reads Guest from the state.
		// Under the id the hub asked for when it gave one (a meeting's room: made once, also across a restart).
		id = cmp.Or(assistant.NewIDFrom(ctx), newUUID())
		n.state.startLocalGuest(id, launcher, fileCwd, execution, guestKind, guest, guestWebRead)
		preStateWritten = true
	} else if id == "" && (visitor || router) {
		// Visitor and router sessions never adopt a warm spare.
		if !visitor || agent != "codex" { // a visitor Codex thread has no native id yet
			id = cmp.Or(assistant.NewIDFrom(ctx), newUUID())
		}
	} else if id == "" && assistant.NewIDFrom(ctx) != "" && agent == "claude" {
		id = assistant.NewIDFrom(ctx) // never the spare either: it has an id of its own
	} else if id == "" {
		// The spare was started without --permission-mode, and bypassPermissions can't be switched to later.
		if p = n.adoptSpareFor(cwd, launcher, mode, execution); p != nil {
			id, launcher, cwd = p.ID(), p.StartedWith().Launcher, p.StartedWith().Cwd
			p.TakenFor(origin)
		} else if agent == "claude" {
			id = newUUID()
		}
	}
	if id != "" && (origin != "" || visitor || router || resume && originKnown) {
		// A Claude process can discover MCP as soon as it starts. Persist the origin/visitor/router mark before spawning it so even
		// that first request is classified as this conversation, not as an ordinary Agent with the same session id. An
		// explicitly ordinary resumed decision must also clear a persisted Inbox origin before tool selection and spawn.
		// On a new conversation, also record the requested model so session snapshots before rememberSend
		// do not publish requested_model="" (launcher default) for an explicit model start.
		ran := n.state.prepareSend(id, launcher, cwd, fileCwd, execution, sendOrigin{origin, originKnown, visitor, router}, resume)
		preStateWritten = preStateWritten || ran && !resume && p == nil
	}
	// A reused warm process is already running: its profile needs no sign-in check (a spare is only adopted in the
	// start's own profile). A cold start asks before anything is spawned.
	if p == nil && agent == "claude" && !resume {
		if err := n.assistantNewProfileAuth(ctx, launcher, asked, execution.ConfigDir); err != nil {
			return "", err
		}
		timing.Mark("auth_checked", true)
	}
	timing.Mark("preflight_done", true)
	if cwd == "" {
		cwd = fileCwd
	}
	selectionSession := id
	if !resume {
		selectionSession = "" // a newly allocated Claude id has no resumable profile yet
	}
	selected, err := n.selectedSkills(ctx, selectionSession, cwd, launcher, text, execution)
	if err != nil {
		return "", err
	}
	selectedLauncher, selectedExecution := launcher, execution
	// The live snapshot the message starts with, asked for while the process starts (assistant_context.go). A new
	// Codex conversation has no id yet: it can't be the main one.
	hasInput := strings.TrimSpace(text) != "" || len(images) > 0
	snapc := make(chan contextAnswer, 1)
	if guest != nil || visitor || !hasInput || execution.Public {
		snapc <- contextAnswer{} // guests, visitors and public mentions get no owner state; empty starts leave it for the first real message
	} else {
		go func(turn context.Context, id, cwd, query, clientMsgID string) {
			snapc <- n.assistantContextForCwd(turn, id, cwd, query, clientMsgID)
		}(ctx, id, cwd, text, clientID)
	}
	if id == "" { // a new app-server conversation: the server picks the thread ID
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
		if p, err = n.spawnAssistantAppServer(agent, "", cwd, launcher, false, false, mode, execution); err != nil {
			return "", assistantStartupRefusal(err)
		}
		id, spawnedHere = p.ID(), true
	}

	// One at a time with restoreModel and compactions on this conversation's process (model_restore.go): a restore
	// either sees the process this send made busy, or this send starts a new one after the restore closed it.
	lockedID := id
	defer n.assistantExec().Life().Take(lockedID)()
	timing.Mark("lifecycle_locked", true)
	n.mu.Lock()
	p = n.processes.Session(id)
	n.mu.Unlock()
	var why nodekit.RestartWhy // why this send starts the conversation's process instead of writing into the live one
	if resume {
		if err := n.checkLiveAssistantDir(nodeassistant.RefTo(p)); err != nil {
			return "", err
		}
	}
	if restartForRecovery && p != recoveryProc {
		return "", errAssistantRecoveryTasks
	}
	// A trailing refused turn stays in the transcript and, since Claude Code rebuilds the messages of a resume from the
	// newest chain, would be merged into the next ordinary prompt. Stop the idle process that holds the refused turn in
	// memory (and its sessions/<pid>.json lock file) first, then prune the refused tail so the next spawn resumes cold
	// on clean history. Skip during immediate model-switch recovery (recovery != nil): sendAssistantRecovery sends only
	// prompts.RenderModelRetry(), which relies on the interrupted request still being in the transcript for the
	// fallback model to answer.
	// A pending rewind already leaves the refused turn out, and may go on from a line inside it: cutting the file would take
	// that line away and leave the conversation nothing to resume at.
	if agent == "claude" && id != "" && recovery == nil && (hasInput || resume) && !n.rewindPending(id) {
		canHeal := p == nil || !p.Alive()
		if !canHeal {
			subagentBusy := n.hasRunningSubagent(id)
			canHeal = !p.Working() && !subagentBusy
		}
		if canHeal && n.transcriptHasTrailingClaudeRefusal(id) {
			if p != nil {
				if held := n.takeAssistant(id); held != nil {
					stopAndWait([]*nodeassistant.Process{held})
				}
				n.clearTasks(id)
				p = nil
				why.Add("refusal_heal")
			}
			if pruned, clean := n.healClaudeRefusalTranscript(id); pruned {
				n.mu.Lock()
				delete(n.ctxSent, id) // a fresh process takes the whole snapshot
				n.mu.Unlock()
				if !clean { // its file went with its only turn: started again below, an empty chat meanwhile
					drop := n.startsBegun.begin(id, n.startWait())
					defer func() {
						if sendErr != nil {
							drop()
						}
					}()
				}
			}
		}
	}
	// Claude takes bypassPermissions only at start; Codex gets the policy with every turn (codexPolicy).
	if p != nil && p.Alive() && p.StartedWith().Agent != agent {
		return "", nodeassistant.AgentSwitchNewConversationRefusal(ctx)
	}
	if p.CacheWarmTripped() {
		if err := n.recycleSendCacheWarm(ctx, p, recoveryProc, recoveryTasksRevision); err != nil {
			return "", err
		}
		p = nil
		why.Add("cache_warm")
	}
	// Pending assistant rewind (#18238): consume persisted --resume-session-at anchor or first-message reset
	// before supervision-round handling. Only consumed for turns carrying real user input.
	var round spawnRound
	var forceFreshRewind bool
	if agent == "claude" && id != "" && recovery == nil && hasInput {
		var prepErr error
		round, forceFreshRewind, rewindBackupPath, rewindOrigPath, prepErr = n.prepareClaudePendingRewind(ctx, id, p)
		if prepErr != nil {
			return "", prepErr
		}
		if (round.rewind || forceFreshRewind) && p != nil {
			p = nil
			why.Add("rewind")
		}
	}
	// A round of the background supervisor resumes at the end of its first turn, in a new process (assistant_round.go):
	// the idle one stops once it settled, and the round gets the whole snapshot, the earlier ones being out of its
	// context. One that began to work meanwhile (a turn Claude Code started on its own) takes the round as before.
	joins := false // the round goes in as before because the process works: it joins that process (below)
	if r := superviseRoundFrom(ctx); r != nil && !round.rewind && !forceFreshRewind {
		round = n.superviseRound(ctx, r, id, p, agent, guest != nil)
		if round.anchor != "" && p != nil && !n.stopSettled(ctx, p) {
			r.set(roundKept, roundWhyBusy)
			n.logf("assistant %s: supervision round goes in as before (%s)", short(id), roundWhyBusy)
			round = spawnRound{}
		}
		joins = r.keptBusy()
		if round.anchor != "" {
			if p != nil {
				n.clearTasks(id) // idle, with no background task (superviseRound)
				p = nil
				why.Add("supervision_round")
			}
			n.mu.Lock()
			delete(n.ctxSent, id)
			n.mu.Unlock()
		}
	}
	// A follow-up may carry the next segment's settings while the current
	// process is still answering or waiting for approval. Keep its controls
	// and authorization unchanged; the manager keeps the next model pick.
	keepSettings := p != nil && p.Alive() && (p.StartedWith().Agent == "claude" || p.StartedWith().Agent == "codex") && !restartForRecovery && n.conversationEditBlocked(id, p)
	askedMode, askedEffort := mode, effort // what this send asked for, if a role change restarts the process after all
	if keepSettings {
		mode, effort = "", ""
	} else if p != nil && p.StartedWith().Launcher == launcher && p.Alive() && p.StartedWith().FixedEffort != "" {
		if err := nodeassistant.CheckFixedAssistantEffort(p.StartedWith().FixedEffort, cmp.Or(effort, execution.Effort)); err != nil {
			return "", err
		}
	}
	want := mode
	if want == "" && p != nil {
		want, _ = n.modesOf(id)
	}
	// The tool set this message needs is round.toolSet: the round's when the round starts from the first turn (p is
	// gone by then), else every tool: the owner's message, a supervision message once
	// assistant.background_supervisor_keeps_context is on, any message of a manager that asks for no round, and a round
	// that goes in as before. A process a round started has fewer tools and is never idle-compacted, so once it settled
	// it is replaced by a plain --resume with every tool, compacted when idle as any other process (assistant_round.go).
	resumeToolsDisabled := turnresume.From(ctx) != nil
	routineChanged := p != nil && p.StartedWith().Agent == "codex" && p.StartedWith().CodexRoutine != nodeassistant.CodexRoutineScope(execution.Execution, want)
	otherTools := p != nil && (routineChanged || p.StartedWith().ToolSet != round.toolSet || p.WithoutResumeTools() != resumeToolsDisabled)
	if otherTools && p.StartedWith().Round && superviseRoundFrom(ctx) == nil && recovery == nil && !resumeToolsDisabled {
		// A message that needs every tool, for a round's process at work: it waits for the turn to end (bounded), so it
		// goes into a plain resume with every tool below rather than into the round's process (assistant_round.go).
		n.awaitRoundTurn(ctx, p)
	}
	currentExecution := execution
	// A process keeps its first tool list. It is replaced only when it listed none (#35070), before the first message (an
	// owner registered after an empty start can change the tools), and on the first idle send after a compaction.
	mcpSchemaStale, catalogChecked := false, true
	refreshed := execution.opening.Refreshes(st.Opening)
	if p != nil && resume {
		idle := p.Replaceable()
		if idle {
			mcpSchemaStale = n.missingPersonaMCP.RebuildPending(p.ID())
			if refreshed || st.AwaitingFirstMessage {
				changed, checked := n.staleCatalog(ctx, p, st.Opening)
				mcpSchemaStale, catalogChecked = changed || mcpSchemaStale, checked
				timing.Mark("catalog_checked", true) // the hub's tool catalog (mcp.tools)
			}
			// Until Codex writes a rollout, this process is the only copy of the thread: the rebuild waits.
			if mcpSchemaStale && st.AwaitingFirstMessage && p.StartedWith().Agent == "codex" && p.Codex() != nil && p.Alive() {
				_, mcpSchemaStale = n.codexAssistantResumeSource(id, nil)
			}
		} else if refreshed {
			execution.opening = nil // the whole record waits for an idle process
		}
	}
	// Pin only a process this send can actually retain. A restart for tools, permissions, categories or recovery must
	// use the manager's current revision, never the old process's binding in a new process.
	categoriesStale := guest == nil && n.categoriesStale(p, cwd)
	if guest == nil && p != nil && !categoriesStale {
		n.updateLiveCategories(p, cwd) // a relaxing change, such as a tag that came after an unknown one
	}
	noAskStale := p != nil && (p.NoAskStale() || p.StartedWith().Agent == "claude" && p.StartedWith().MCPRevision != n.preparedMCPMounts(cwd).Revision)
	if proto.IsExternalLauncher(launcher) && p != nil && p.Alive() && !otherTools && !mcpSchemaStale && !restartForRecovery && !p.NeedsRestartFor(want) && !noAskStale && !categoriesStale {
		execution.Execution = p.PinnedExternal(launcher, execution.Execution)
	}
	writePolicyStale := false
	if p != nil && (p.StartedWith().Agent == "claude" || p.StartedWith().Agent == "codex") {
		launchPolicy, policyKnown, policyCurrent := n.assistantWriteLaunchPolicyCurrent(ctx, execution)
		timing.Mark("policy_checked", true) // the write policy, asked of the hub when the kept one is a minute old
		if !policyKnown && launchPolicy.IsZero() || !policyCurrent && execpolicy.KeepSandbox(p.StartedWith().WritePolicy, launchPolicy) {
			// No policy to go by (none fetched, or invalidated), or one that cannot be verified and would drop its OS
			// sandbox: the process keeps the boundary it was started with, never restarted without it (a replacement
			// started for another reason gets it through launchWritePolicy).
			launchPolicy = p.StartedWith().WritePolicy
		}
		writePolicyStale = !p.StartedWith().WritePolicy.Equal(launchPolicy)
	}
	if !keepSettings && p != nil && !otherTools && !mcpSchemaStale && !restartForRecovery && !p.NeedsRestartFor(want) && !noAskStale && !categoriesStale && !writePolicyStale && !n.toolSearchStale(p) {
		n.liveSwitch(ctx, p, launcher, execution) // L0: only the model or effort changed, into the running process
	}
	executionChanged := p != nil && (p.StartedWith().Launcher != launcher || !p.MadeFor(n.executionFingerprint(launcher, execution)) || n.tuiEffortStale(p, execution))
	if p != nil && (!p.Alive() || executionChanged || p.NeedsRestartFor(want) || noAskStale || mcpSchemaStale || otherTools || n.toolSearchStale(p) || categoriesStale || writePolicyStale) {
		// What makes it stale, read before anything below stops it: logged only if it is replaced.
		var stale nodekit.RestartWhy
		stale.When(!p.Alive(), "dead")
		stale.When(executionChanged, "execution")
		stale.When(p.NeedsRestartFor(want), "mode")
		stale.When(mcpSchemaStale, "mcp_schema")
		stale.When(noAskStale, "no_ask")
		stale.When(otherTools, "tools")
		stale.When(n.toolSearchStale(p), "tool_search")
		stale.When(categoriesStale, "categories")
		stale.When(writePolicyStale, "write_boundary")
		stale.When(restartForRecovery, "recovery")
		if !restartForRecovery {
			refreshCodexTasks(ctx, p, false, p.StartedWith().Agent == "codex")
		}
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
		runningSubagent := p.StartedWith().Agent == "claude" && p.Alive() && n.hasRunningSubagent(id)
		// A settings edit still queued (not refused) also holds them: a restart would run without it (#39586).
		queuedMode, queuedEffort, queuedFailed := n.assistantExec().PendingModes(id)
		editHeldElsewhere := keepSettings && (n.conversationEditBlocked(id, nil) || !queuedFailed && queuedMode+queuedEffort != "")
		need := p.ReplacementNeed(execution.Execution, agentexec.ReplacementAsk{Launcher: launcher, Origin: origin, Want: want, Visitor: visitor, Router: router,
			RoutineChanged: routineChanged, CategoriesStale: categoriesStale, WritePolicyStale: writePolicyStale, OtherTools: otherTools, Joins: joins,
			ExecutionChanged: executionChanged, McpSchemaStale: mcpSchemaStale, RunningSubagent: runningSubagent, KeepSettings: keepSettings, EditHeldElsewhere: editHeldElsewhere})
		keepSettings = need.KeepSettings
		if need.SettingsAsked {
			mode, effort = askedMode, askedEffort
		}
		active, roleChanged, supervisionSwitch, pendingAsks := need.Active, need.RoleChanged, need.SupervisionSwitch, need.PendingAsks
		styleWas, tasksRevision := need.StyleWas, need.TasksRevision
		alive := p.Alive()
		// Only the tone card changed (style_instructions): wording, never a role, a model or a task's context, so it
		// never refuses a send. The same execution with the process's card is the process's own fingerprint.
		restyled := false
		if executionChanged && styleWas != execution.StyleInstructions && p.StartedWith().Launcher == launcher && !n.tuiEffortStale(p, execution) {
			same := execution
			same.StyleInstructions = styleWas
			restyled = p.MadeFor(n.executionFingerprint(launcher, same))
		}
		if (otherTools || mcpSchemaStale) && !active && alive && !restartForRecovery && p.StartedWith().Agent != "codex" {
			active = !n.stopSettled(ctx, p) // once it settled: one that began to work meanwhile is not cut
		}
		// #20009: a done resident Claude can retain a stale non-empty task inventory when the
		// empty background_tasks_changed that cleared its finished tasks was missed in a long-lived
		// conversation. The categories branch above then keeps the process "active" via workingLocked
		// and every later message is refused with assistant_categories_busy until the process is killed.
		// Re-sync the authoritative inventory; an empty result makes the idle process replaceable so
		// the restart below starts it with the new PERSONA_CATEGORIES. A still-listed task keeps the
		// busy refusal (the #13246 work-protection guard).
		if categoriesStale && active && !restartForRecovery && p.StartedWith().Agent == "claude" && n.categoriesIdleRecycleAllowed(ctx, p) {
			active = false
			n.logf("assistant %s: idle resident with stale categories task inventory re-synced empty; recycling with updated categories (#20009)", short(id))
		}
		// Recovery owns the hold on its failed turn. A role change still waits for pending asks on that process.
		if active && p.Alive() && (!restartForRecovery || roleChanged && pendingAsks) {
			if writePolicyStale {
				return "", errors.New(i18n.T(i18n.From(ctx), "node-write-boundary.profile_busy"))
			}
			if need.VisitorChanged {
				return "", nodekit.ErrVisitorBusy
			}
			if need.OriginChanged {
				// Unlike a model switch, an origin change cannot queue onto the old process: its built-in tools are the
				// security boundary. Keep the old work intact and let the manager retry once the process is idle.
				return "", errAssistantOriginBusy
			}
			if proto.IsExternalLauncher(p.StartedWith().Launcher) || proto.IsExternalLauncher(launcher) {
				return "", nodeassistant.ExternalRefusal(ctx, "adapter_busy")
			}
			// An ordinary message, not one of the follow-up role's own deliveries, a supervision round or a recovery.
			ordinary := p.StartedWith().Agent == "claude" && !isSupervision && recovery == nil && superviseRoundFrom(ctx) == nil && !execution.Strict
			if (roleChanged || supervisionSwitch) && (!ordinary || supervisionSwitch && (need.Foreground || need.Compacting)) {
				// Do not kill active work, or deliver a new role's message on the old system
				// policy. Manager-generated messages remain queued for an idle retry.
				return "", busyRefusal(ctx, p, "rpc-errors.assistant_supervision_busy", "rpc-errors.assistant_supervision_background_tasks")
			}
			if categoriesStale && !n.updateLiveCategories(p, cwd) {
				// Do not kill active work, or deliver a turn onto a process whose PERSONA_CATEGORIES
				// lacks newly accumulated categories or stays known while categories are unknown.
				// The send_timing trace stops at lifecycle_locked: this line says why (#13246).
				n.logf("assistant %s: refused a message: its information categories %s while the process works (%s)",
					short(id), n.categoriesChangeWord(p, cwd), p.WorkWord())
				return "", busyRefusal(ctx, p, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks")
			}
			if execution.Strict && executionChanged && !restyled {
				return "", errors.New("task execution context differs from this conversation; start a new conversation")
			}
			var keptOn string // what the process still runs on: it is let go once settled, so the next message starts on the current one
			switch {
			case recovery != nil:
			case otherTools && superviseRoundFrom(ctx) == nil:
				keptOn = "a supervision round's tools" // still at work after awaitRoundTurn; a round kept as busy is the round's own
			case roleChanged || supervisionSwitch:
				keptOn = "its earlier task follow-up role or model"
			case need.SameRoleRevision:
				keptOn = "its earlier supervision policy text" // for example after a hub upgrade
			case categoriesStale:
				keptOn = "its earlier start environment" // its commands already read the new categories
			case restyled:
				keptOn = "its earlier tone card"
			}
			if keptOn != "" {
				p.RetireOnceSettled()
				n.settleSoon(p)
				n.logf("assistant %s: still working: the message goes in on %s, and the process is let go once it settled", short(id), keptOn)
			}
			// Answering, or running background tasks a new process would kill: the message goes to this process on
			// what it runs, and the switch waits for the first message after it is idle. Refusing it left the user
			// unable to send while the conversation kept starting tasks (#1554).
			execution = modelExecution{}
			launcher, execution.Execution, mode = p.RunsOn(mode)
		} else {
			if err := preDeliveryErr(); err != nil {
				return "", err
			}
			if otherTools && alive {
				n.logf("assistant %s: started with a supervision round's tools: restarted with every tool for this message", short(id)) // settled, or a recovery's restart
			}
			roleChangeCodex := roleChanged && p.Codex() != nil && alive
			ordinaryCodex := p.StartedWith().Agent == "codex" && p.Codex() != nil && alive && !restartForRecovery && !roleChangeCodex
			cleanCodex := !restartForRecovery && need.CleanCodexTasks && alive
			if cleanCodex {
				n.logf("assistant %s: cleaning lingering Codex background terminals before restarting", short(id))
			}
			if restartForRecovery {
				if p != recoveryProc || !n.detachAssistantForRestart(recoveryProc, &recoveryTasksRevision, true) {
					return "", errAssistantRecoveryTasks
				}
			} else if roleChangeCodex && !n.detachAssistantForRestart(p, nil, false) {
				return "", busyRefusal(ctx, p, "rpc-errors.assistant_supervision_busy", "rpc-errors.assistant_supervision_background_tasks")
			} else if ordinaryCodex && (!need.TasksEmpty || !n.detachAssistantForRestart(p, &tasksRevision, false)) {
				if categoriesStale {
					return "", busyRefusal(ctx, p, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks")
				}
				return "", cacheWarmBusy(ctx)
			}
			if cleanCodex {
				p.Codex().CleanBackgroundTerminals(context.WithoutCancel(ctx))
			}
			n.missingPersonaMCP.MarkRebuildAttempted(id)
			if roleChangeCodex || restartForRecovery || ordinaryCodex {
				p.ForgetTaskInventory()
				p.Stop()
				n.clearTasks(id)
			} else {
				n.stopAssistantProcessAndForgetTasks(id)
			}
			p = nil
			for _, r := range stale {
				why.Add(r)
			}
			if proto.IsExternalLauncher(launcher) {
				execution = currentExecution
			}
		}
	}
	// Carry origin and supervision identity past model recovery or busy process adoption.
	execution.Origin, execution.OriginKnown, execution.Supervision = origin, originKnown || execution.OriginKnown, isSupervision
	// Display the explicit effort or the one folded into the model ID without sending it twice.
	noteEffort := cmp.Or(effort, modelswitch.FoldedSpecEffort(execution.Execution))
	fresh := p == nil
	if !fresh && refreshed {
		execution.opening = execution.opening.KeepTools(st.Opening, catalogChecked)
	}
	if fresh {
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
	}
	if startTier == "" {
		n.noteModes(id, mode, noteEffort) // the ordinary start keeps its original ordering
	}
	turnresume.ArmFlags(ctx, &execution.TurnResumeToolsDisabled, nil)
	hasResumeTranscript := func(agent string) bool {
		return n.assistantHasResumeTranscript(id, execution.ConfigDir, agent == "claude" && !forceFreshRewind && !round.rewind)
	}
	if p != nil {
		p.DeliversSupervision(execution.Supervision)
	}
	var wantResume bool
	if p == nil {
		if resume {
			n.logf("assistant %s: starts its process (%s)", short(id), why)
		}
		id = codexspare.BeforeColdStart(codexSparePort{n}, resume, agent, id)
		wantResume = resume && !forceFreshRewind && (agent == "codex" || agent == traexAgent || hasResumeTranscript(agent))
		if p, err = n.spawnAssistantWith(id, cwd, launcher, wantResume, false, round, execution); err != nil {
			if perr := preDeliveryErr(); perr != nil {
				return "", perr
			}
			if errors.Is(err, errCodexAssistantThreadUnresolved) && st.SegmentOperation != "" && st.AwaitingFirstMessage {
				return "", nodeassistant.W122SegmentMissingGeneration(w122SegmentDeps{}, ctx)
			}
			if rewindBackupPath != "" {
				n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
			}
			if execution.PersistedModel && execution.Model != "" && assistantModelRouteUnavailable(err.Error()) {
				nodeassistant.W122NoteRouteUnavailable(w122RecoveryDeps{n}, id, launcher, execution.Model)
				n.state.ClearStaleModel(id, launcher, execution.Model)
			}
			return "", assistantStartupRefusal(err)
		}
		spawnedHere = true
		if id == "" {
			id = p.ID()
		}
		defer codexspare.LockFor(codexSparePort{n}, lockedID, id)()
	}
	if !resume && !hasInput && execution.Strict && origin == "task" && p.StartedWith().Agent == "codex" && p.Codex() != nil {
		raw, model := p.Codex().Thread()
		if err := nodekit.PrepareScheduledCodex(ctx, raw, model, p.Codex().Call, codexMethodMissing, func() bool {
			_, ok := n.codexAssistantResumeSource(id, nil)
			return ok
		}); err != nil {
			n.stopAssistantProcess(id)
			return "", assistantStartupRefusal(err)
		}
	}
	if title, preparing := ctx.Value(segmentTitleKey{}).(string); preparing && p.Codex() != nil {
		// Codex writes the empty rollout when named. The receipt must remain resumable after idle release.
		rawID, _ := p.Codex().Thread()
		if err := p.Codex().Call(ctx, "thread/name/set", map[string]any{"threadId": rawID, "name": title}, nil); err != nil {
			n.logf("assistant %s: could not persist prepared Codex thread: %v", short(id), err)
			n.stopAssistantProcess(id)
			return "", refusal("missing_generation", i18n.T(i18n.From(ctx), "assistant-conversation_segments.missing_generation"), nil)
		}
	}
	if startTier != "" {
		// Acknowledge the native setting before persisting or exposing the new conversation. This process is either a
		// cold start or an adopted spare, so a refusal must stop it rather than leave an unused conversation behind.
		if err := n.setCodexSpeed(ctx, p.Codex(), startTier); err != nil {
			n.logf("assistant %s: Codex refused service tier %q before its first turn: %v", short(id), startTier, err)
			n.stopAssistantProcess(id)
			n.notifySessions()
			return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_refused")
		}
		n.noteModes(id, mode, noteEffort)
	}
	fromRecovery := execution.FromRecovery || recoverySwitched
	runsOn := execution
	if hasInput {
		runsOn.opening = n.withListedTools(id, runsOn.opening)
	}
	n.state.rememberSend(id, launcher, cwd, runsOn, fromRecovery, resume, hasInput)

	n.writeModes(id, "", mode, noteEffort, callerModeExplicit && origin != originInbox && guest == nil && !visitor, false) // after saving state, including defaults filled on resume
	if resume {
		if err := n.checkLiveAssistantDir(nodeassistant.RefTo(p)); err != nil {
			return "", err
		}
	}
	// A compaction this request just ran already settled the context; do not start a second one in the idle pass.
	if compacted, err := n.explicitCompactBeforeInput(ctx, p, text, images); err != nil {
		return "", err
	} else if !compacted {
		if err := n.idleCompactBeforeInput(ctx, p); err != nil {
			return "", err
		}
	}
	// Idle compaction can trip the proxy while this send is waiting for its result. Only /compact reached the old CLI.
	if p.CacheWarmTripped() {
		if err := n.recycleSendCacheWarm(ctx, p, recoveryProc, recoveryTasksRevision); err != nil {
			return "", err
		}
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
		n.logf("assistant %s: starts its process (%s)", short(id), nodekit.RestartWhy{"cache_warm_after_compaction"})
		wantResume = p.StartedWith().Agent == "codex" || hasResumeTranscript(p.StartedWith().Agent)
		p, err = n.spawnAssistantWith(id, cwd, launcher, wantResume, false, round, execution)
		if err != nil {
			return "", assistantStartupRefusal(err)
		}
		fresh, spawnedHere = true, true
	}
	n.noteAssistantRecoveryProcess(ctx, p)
	if !hasInput && p.Codex() != nil {
		// Codex has no startup settings controls; do not allocate a turn for an empty start.
		err := p.SyncSettings(ctx, updateDeps{n: n, planHistory: n.state})
		nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait)
		if err != nil {
			return "", err
		}
		if err := finishExternalStartup(ctx); err != nil {
			return "", err
		}
		return id, nil
	}
	if hasInput && (launcher != selectedLauncher || execution != selectedExecution || len(selected) > 0 && p.StartedWith().Agent == "claude") {
		// A new native conversation uses the file scope checked before startup. A resumed one can retain an
		// existing process's launcher and runtime while a switch waits.
		if resume && len(files) > 0 {
			files, err = n.selectedFiles(ctx, text, cwd, launcher, execution.Runtime)
			if err != nil {
				return "", err
			}
		}
		// An active process may retain its old environment while a switch waits. Never send selections to that
		// different environment simply because the display names match. Claude startup can also
		// reveal a managed-policy cache; recheck before handing exact-file instructions to it.
		selected, err = n.selectedSkills(ctx, id, cwd, launcher, text, execution)
		if err != nil {
			return "", err
		}
	}
	if len(files) > 0 && assistant.HeldID(ctx) == "" { // a held message names them already
		text += "\n\n" + prompts.RenderAssistantSelectedFiles(files, agentPromptLanguage(ctx))
	}
	retryMode, retryEffort := n.modesOf(id) // retain the request before an unconfirmed control can roll it back
	// Controls do not depend on the live context. Start their acknowledged sync
	// while the snapshot RPC is pending, but join both before writing any input.
	// Busy state and context receipts still change only at the delivery boundary.
	var modec chan error
	if p.StartedWith().Agent == "claude" {
		modec = make(chan error, 1)
		modesCtx := nodekit.PreparationSpent(ctx, timing.Start())
		if keepSettings && !fresh {
			modec <- nil
		} else {
			go func() { modec <- p.SyncSettings(modesCtx, updateDeps{n: n, planHistory: n.state}) }()
		}
	}
	var live string
	var stoppedNote string
	commit := func() {}
	if hasInput {
		n.passTUIInputs(ctx, p)
		answer := <-snapc
		timing.Mark("context_received", true)
		if n.contextOlder(id, answer) { // an overlapping send went first with a newer read (assistant_context.go)
			answer = n.assistantContextForCwd(ctx, id, cwd, text, clientID)
		}
		live, commit = n.turnContext(id, answer)
		text, commit = p.SupervisionInput(text, assistant.IsSupervision(ctx) && recovery == nil, commit)
		if len(stoppedBackgroundTasks) > 0 {
			stoppedNote = prompts.RenderAssistantStoppedTasks(prompts.AssistantStoppedTasks{
				Tasks:    stoppedBackgroundTasks,
				Language: agentPromptLanguage(ctx),
			})
		}
	}
	if p.Codex() != nil {
		if resume {
			if err := n.checkLiveAssistantDir(nodeassistant.RefTo(p)); err != nil {
				return "", err
			}
		}
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
		n.listPolicy.Suggestions().DropNative(id)
		background := assistant.IsSupervision(ctx) || nodeassistant.IsBackgroundInputText(text)
		p.BeginTurn(clientID, execution.Execution, recovery, fromRecovery, background)
		n.clearAssistantExitError(id)
		codexLive := live
		if stoppedNote != "" {
			if codexLive != "" {
				codexLive += "\n\n" + stoppedNote
			} else {
				codexLive = stoppedNote
			}
		}
		if err := n.deliverCodex(telemetry.WithNodeSend(ctx, timing), p.Codex(), codexLive, text, images, selected...); err != nil {
			p.TurnNotDelivered()
			if execution.PersistedModel && execution.Model != "" && assistantModelRouteUnavailable(err.Error()) {
				nodeassistant.W122NoteRouteUnavailable(w122RecoveryDeps{n}, id, launcher, execution.Model)
				n.state.ClearStaleModel(id, launcher, execution.Model)
			}
			if maybeDelivered(err) {
				return "", err // keep the uncertain receipt so a retry cannot send twice
			}
			return "", fmt.Errorf("send to %s: %w", p.StartedWith().Agent, err)
		}
		timing.Mark("codex_input_accepted", true)
		n.state.acceptInput(id, previousStopAt, false, assistant.HeldID(ctx))
		n.commitModelChoice(id, execution)
		commit()
		timing.Mark("codex_list_wait", true)
		released := nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait)
		timing.Mark("codex_list_wait_done", released) // ok=false when the timer won
		return id, nil
	}

	// A model recovery's resend continues the failed turn its busy flag holds: no message of the owner's, so no
	// interjection (#10178).
	midTurn := recovery == nil && !fresh && p.MidTurn()
	interject = interject && midTurn && !p.CompactionInProgress() && !n.steerBlocked(id)
	background := interject && p.Interjects()
	content := []map[string]any{}
	if live != "" {
		content = append(content, map[string]any{"type": "text", "text": live})
	}
	if stoppedNote != "" {
		content = append(content, map[string]any{"type": "text", "text": stoppedNote})
	}
	if len(selected) > 0 {
		skills := make([]prompts.AssistantSelectedSkill, len(selected))
		for i, e := range selected {
			skills[i] = prompts.AssistantSelectedSkill{Name: e.Name, Path: e.Path, Ref: e.ID}
		}
		content = append(content, map[string]any{"type": "text", "text": prompts.RenderAssistantSelectedSkills(skills)})
	}
	if midTurn {
		content = append(content, nodeassistant.InterjectNote(background))
	}
	for _, img := range images {
		content = append(content, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": img.Mime, "data": img.Data}})
	}
	wireText, processImages := n.ensureOriginalImageNotes(text, guest == nil && !visitor, images)
	if strings.TrimSpace(wireText) != "" || len(images) == 0 {
		content = append(content, map[string]any{"type": "text", "text": wireText})
	}
	skillOwner, _ := ctx.Value(skillOwnerKey{}).(string)
	encoded, _ := json.Marshal(content)
	in := agentexec.ProcessInput{DeliveryID: wireids.ClientMsgID(runtimeextras.ClientMsgIDFrom(ctx)), Text: text, Images: processImages, Content: encoded, Supervision: assistant.IsSupervision(ctx), SkillOwner: skillOwner, BeforeWrite: turnresume.BeforeWriteHook(ctx, n, id), Turn: runtimeextras.InputOf(ctx, runtimeextras.ClientMsgIDFrom(ctx))}
	n.listPolicy.Suggestions().DropNative(id)
	p.SetTurnBackgroundFromInput(text, in.Supervision)
	in.RecoverID = wireids.ClientMsgID(n.tuiOwnerInput(ctx, p, text))
	in.HubAt, _ = ctx.Value(tuiHubTimeKey{}).(time.Time)
	startAttemptsAt := time.Now()
	if fresh && !p.StartedWith().Born.IsZero() {
		startAttemptsAt = p.StartedWith().Born
	}
	retryLimit := assistantStartRetries
	for attempt := 1; ; attempt++ {
		if proto.IsExternalLauncher(launcher) && ctx.Err() != nil {
			return "", externalAdapterError(ctx, ctx.Err())
		}
		var controlErr error
		if attempt == 1 {
			controlErr = <-modec
		} else {
			controlErr = p.SyncSettings(ctx, updateDeps{n: n, planHistory: n.state}) // a retry has its own new process
		}
		if controlErr != nil {
			n.notifySessionsSoon() // the modes it kept, or went back to
		}
		timing.Mark("preparation_joined", controlErr == nil) // context may have fallen back; this marks the join, not snapshot success
		if controlErr != nil && (!fresh || ctx.Err() != nil || !nodeassistant.ControlUnconfirmed(controlErr)) {
			return "", controlErr
		}
		if controlErr == nil && !hasInput {
			// Allocation and its retries confirm settings without consuming a
			// snapshot, acknowledging context, or starting a context-only turn.
			if err := finishExternalStartup(ctx); err != nil {
				return "", err
			}
			nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait)
			return id, nil
		}
		if controlErr == nil {
			if err := preDeliveryErr(); err != nil {
				return "", err
			}
			space := mcpcatalog.RequiresSpaceTools(identity.InSpace(p.StartedWith().Cwd), p.Origin() == originInbox, p.StartedWith().Guest || p.StartedWith().Visitor, execution.Source.Routine, p.StartedWith().ToolSet)
			if err := p.ToolsReady(ctx, space); err != nil {
				if fresh && errors.Is(err, io.EOF) && ctx.Err() == nil {
					controlErr = err
				} else {
					if ctx.Err() != nil {
						err = nodekit.PreStartContextError(ctx, timing.Start())
					} else if errors.Is(err, io.EOF) {
						err = host.Mark(errors.New(i18n.T(i18n.From(ctx), "node-assistant-start.not_delivered")), err)
					}
					n.stopAssistantProcess(id)
					n.notifySessionsSoon()
					tuisubmit.ReleaseOwner(p.StartedWith().InputJournal, string(in.RecoverID))
					n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
					return "", assistantStartupRefusal(err)
				}
			}
		} else if proto.IsExternalLauncher(launcher) && ctx.Err() != nil {
			return "", externalAdapterError(ctx, ctx.Err())
		}
		// Stop came first. A process started for this message, or one with no bridge to check it, does not get it.
		if tracked := p.StartedWith().InputJournal != ""; in.RecoverID != "" && (tracked || p.PrintsInstead()) && tuisubmit.InputStopped(n.tuiInputPath(id), in.HubAt) {
			previousStopAt = -1 // the conversation stays stopped
			if fresh || !tracked {
				err := tuisubmit.CancelInput(ctx, n.tuiInputPath(id), string(in.RecoverID), in.HubAt, tracked)
				if fresh {
					n.stopAssistantProcess(id)
				}
				if rewindBackupPath != "" { // the rewind waits for the next message
					n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
				}
				if err != nil {
					return "", refusal(notDelivered, i18n.T(i18n.From(ctx), "node-assistant-start.not_delivered"), nil)
				}
				n.scheduleTUIInputReports(id)
				n.notifySessionsSoon()
				return id, nil
			}
		}
		if attempt == 1 && interject && !background && p.MidTurn() {
			issuedAt := time.Now()
			if err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
				return false, p.Control(ctx, map[string]any{"subtype": "interrupt"})
			}, func(context.Context) bool {
				busy, interruptedAt := p.InterruptSeen()
				a, live := n.agent(id)
				return steerrest.Settled(busy, interruptedAt, issuedAt, live, n.liveStatusIn(id, a, time.Now(), nil))
			}); err != nil {
				return "", err
			}
		}
		wasBusy := p.BeginClaudeTurn(clientID, execution.Execution, recovery, fromRecovery)
		in.MidTurn = wasBusy
		n.clearAssistantExitError(id)
		var timeout *nodeassistant.ControlTimeoutError
		retryControl := errors.As(controlErr, &timeout)
		werr := controlErr
		a2aOpt := a2aPriorityFrom(ctx)
		if werr == nil {
			sentAt := time.Now()
			if a2aOpt.urgent() && wasBusy {
				if werr = n.writeUrgentInput(ctx, p, in); werr != nil {
					return "", werr // the process works on, without it or with its receipt lost
				}
			} else {
				werr = p.WriteInput(in) // a new id each attempt: a process that died may have written the last one down
			}
			_, in.Turn = in.Turn.MessageID("") // a held message's own id is for the first attempt only
			if werr == nil {
				if n.commitModelChoice(id, execution); !wasBusy {
					n.ttft.arm(id, sentAt, "")
				} else {
					markSendQueued(ctx) // written into a running turn: it joins that turn or waits for its end (assistant_queue.go)
				}
			}
			timing.Mark("input_written", werr == nil)
		}
		switch {
		case werr != nil && !fresh:
			n.stopAssistantProcess(id)
			n.notifySessionsSoon() // the modes it took, and the process gone
			return "", fmt.Errorf("send to claude: %w", werr)
		case werr != nil && !retryControl:
			werr = p.StartFailure() // it is gone already: say why, not that the pipe is closed (#2581)
		case werr != nil:
			werr = fmt.Errorf("%s: %w", i18n.T(i18n.Default, "node-assistant-start.not_delivered"), werr)
		case fresh:
			werr = p.AwaitStart(assistantStartWait)
			if werr != nil {
				timing.Mark("start_failed", false)
			} else {
				select {
				case <-p.FirstLine():
					timing.Mark("process_ready", true)
				default:
					timing.Mark("start_wait_elapsed", true) // awaitStart's timeout is not observed readiness
				}
			}
		}
		if werr == nil {
			if background {
				n.backgroundForeground(p)
			} else if a2aOpt.Interrupt && wasBusy && !interject && !n.steerBlocked(id) {
				p.SendNowSoon()
			}
			break
		}
		timing.Mark("start_attempt_failed", false)
		n.stopAssistantProcess(id)
		tuisubmit.ReleaseOwner(p.StartedWith().InputJournal, string(in.RecoverID)) // written again below, or refused
		if round.rewind {
			// Fail closed: never silently fall back to plain --resume <id>, which would expose truncated history (#18238).
			n.logf("assistant %s: rewind resume at anchor %s failed (%v); refusing without fallback", short(id), round.anchor, werr)
			return "", rewindError(rewindFailed, "Could not resume from the rewind point; your message was not sent.")
		}
		if round.anchor != "" {
			// The round's start was refused (Claude Code changed its undocumented --resume-session-at, or the anchor
			// went meanwhile): the message goes in as before, once, and the next round tries again.
			n.logf("assistant %s: the supervision round did not start from its first turn (%v); resuming it as before", short(id), werr)
			round = spawnRound{}
			superviseRoundFrom(ctx).set(roundKept, roundWhyStartFailed)
			// An unconfirmed control rolled these back; the plain fallback
			// must confirm the same request, just like an ordinary retry.
			n.noteModes(id, retryMode, retryEffort)
			n.writeModes(id, cwd, retryMode, retryEffort, false, false)
			if err := preDeliveryErr(); err != nil {
				return "", err
			}
			wantResume = resume && hasResumeTranscript(p.StartedWith().Agent)
			if p, err = n.spawnAssistant(id, cwd, launcher, wantResume, false, execution); err != nil {
				return "", err
			}
			spawnedHere = true
			n.noteAssistantRecoveryProcess(ctx, p)
			continue
		}
		retryResume := resume && !wantResume && !forceFreshRewind && ctx.Err() == nil &&
			p.StartedWith().Agent == "claude" && p.RefusedSessionID() && n.claudeResumeFallback(id, execution.ConfigDir, false)
		if !retryResume && ((!p.MissingCommand() && !retryControl) || attempt > retryLimit) {
			timing.Mark("start_failed", false)
			if rewindBackupPath != "" {
				n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
			}
			if retryControl {
				return "", refusal("assistant_control_failed", i18n.T(i18n.Default, "node-assistant-start.attempts_exhausted", i18n.Args{
					"attempts": attempt, "wait": time.Since(startAttemptsAt).Round(100 * time.Millisecond).String(), "reason": werr.Error(),
				}), nil)
			}
			return "", p.StartRefusal(werr)
		}
		// Retry only before user input was written: a missing executable, an unconfirmed startup deadline or a refused
		// --session-id.
		delay := assistantStartRetryDelay
		if retryResume {
			n.logf("assistant %s: Claude refused --session-id as already in use, retrying with --resume", short(id))
			retryLimit, delay = attempt, 0 // the resume is the final start
		} else {
			n.logf("assistant %s: %s (attempt %d), starting it again in %s", id[:8], werr, attempt, delay)
		}
		select {
		case <-ctx.Done():
			if rewindBackupPath != "" {
				n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
			}
			return "", p.StartRefusal(werr)
		case <-time.After(delay):
		}
		// No user input was delivered on this attempt. Restore the requested settings for the new process.
		// Keep the original choices when retrying that transient startup failure.
		n.noteModes(id, retryMode, retryEffort)
		n.writeModes(id, cwd, retryMode, retryEffort, false, false)
		wantResume = retryResume || resume && !forceFreshRewind && hasResumeTranscript(p.StartedWith().Agent)
		if p, err = n.spawnAssistantWith(id, cwd, launcher, wantResume, false, round, execution); err != nil {
			if rewindBackupPath != "" {
				n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
			}
			return "", err
		}
		n.noteAssistantRecoveryProcess(ctx, p) // the replacement is the process the recovery follows now (#3495)
	}
	if err := finishExternalStartup(ctx); err != nil {
		return "", err
	}
	n.state.acceptInput(id, previousStopAt, round.rewind || forceFreshRewind, assistant.HeldID(ctx))
	commit()
	nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait)
	return id, nil
}

// storedCwd is where a conversation resumed without a folder runs: the folder it ran in before (the node's state, kept
// in the hub's database), else the assistant directory. A stored folder that is gone (the data directory moved,
// docs/operations/persona-cutover.md) is the folder of the same name in the data directory when there is one (the assistant
// directory, the health space, another manager's), else the assistant directory: it is never made again where it was,
// which would start the conversation in an empty folder without its instructions and memory (#6299). On a scoped
// node the assistant directory is its own (assistantFallbackDir), and a stored built-in one goes back to it
// (unlistedAssistantDir): resumed outside the scope, the conversation was never listed.
func (n *Node) storedCwd(stored string) string {
	return nodeassistant.StoredCwd(stored, n.home, dirExists, n.unlistedAssistantDir, n.assistantFallbackDir)
}

// AssistantLine turns one line p printed into live deltas and turn-finished signals: of Claude Code's stream-json, or of
// an app-server's requests and notifications. The structured messages themselves come from the transcript, like every
// other session.
func (n *Node) AssistantLine(p *nodeassistant.Process, line []byte) {
	if c := p.Codex(); c != nil {
		var m agentexec.CodexMessage
		if json.Unmarshal(line, &m) == nil {
			n.handleCodex(c, m)
		}
		return
	}
	var ev struct {
		Type      string                    `json:"type"`
		Subtype   string                    `json:"subtype"`
		SessionID string                    `json:"session_id"`
		Tasks     json.RawMessage           `json:"tasks"`
		Tools     []string                  `json:"tools"`
		Version   string                    `json:"claude_code_version"`
		Response  agentexec.ControlResponse `json:"response"`
		Command   string                    `json:"command_uuid"` // command_lifecycle: the user message it is about
		State     string                    `json:"state"`        // and what became of it (assistant_queue.go)
		Event     struct {
			Type  string `json:"type"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Message struct {
				ID    string `json:"id"`
				Model string `json:"model"`
				Usage struct {
					Input       int  `json:"input_tokens"`
					CacheRead   *int `json:"cache_read_input_tokens"`
					CacheCreate *int `json:"cache_creation_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
		} `json:"event"`
		Compact struct {
			Post int `json:"post_tokens"`
		} `json:"compact_metadata"`
		ParentToolUseID *string                         `json:"parent_tool_use_id"`
		IsError         bool                            `json:"is_error"`
		Result          string                          `json:"result"`
		Suggestion      string                          `json:"suggestion"` // prompt_suggestion event
		InterruptAt     string                          `json:"interrupt_at"`
		Errors          json.RawMessage                 `json:"errors"`
		LocalCommand    string                          `json:"local_command_source"`
		Waiting         []string                        `json:"waiting"` // tuiWaitingType
		Withdrawn       string                          `json:"withdrawn"`
		Reason          string                          `json:"reason"` // tuiFallbackSubtype: why interactive did not start
		ModelUsage      map[string]assistant.ModelUsage `json:"modelUsage"`
	}
	if err := json.Unmarshal(line, &ev); err != nil {
		p.InvalidateUpdateTasks()
		// A field of another type than the node reads (a gateway's token count as a string, say) fails the line
		// but not the fields around it, which are decoded all the same. A turn's end is still its end: dropped,
		// the conversation stayed working until its next turn ended (#14351).
		var mismatch *json.UnmarshalTypeError
		if (ev.Type != "result" && ev.Type != "system") || !errors.As(err, &mismatch) {
			return
		}
	}
	if p.StartedWith().Round && ev.SessionID != "" && ev.SessionID != p.ID() && validID(ev.SessionID) {
		n.noteRoundFork(ev.SessionID, p.ID())
	}
	if p.StartedWith().Round {
		n.settleSoon(p) // its row says working until it settled (assistant_round.go); it starts with its init (below)
	}
	p.LineStarts(ev.Type, tuiFallbackLine(line))
	if p.Retiring() && !p.StartedWith().Round {
		n.settleSoon(p)
	}
	if p.StartedWith().RequireInit && ev.Type == "result" && !p.HasStarted() {
		// A process that refuses its --resume-session-at (assistant_round.go, assistant_rewind.go) prints only a result
		// (error_during_execution, no turn) and exits 1, saying why on stderr too (measured on Claude Code 2.1.322).
		// That is no start, so awaitStart reports the failure cleanly without treating it as a completed turn.
		return
	}
	switch ev.Type {
	case "system":
		if ev.Subtype == "init" {
			// Claude Code prints its init as each turn starts (measured on 2.1.322), before the model is asked: the
			// first one in the turn of the message that started the process, which made it busy already. A later one
			// starts a turn the node may not have asked for: the one it takes a finished background task's
			// notification up in, right after it emptied its task list. Busy from here, not from the model's first
			// token seconds later: in between nothing would show it working, and a restart then (a round, a new tool
			// set, assistant_round.go) would kill the turn. Not for a compaction's init, which comes right before its
			// end (the compaction is work of its own: workingLocked).
			toolsDisabled, resumed := p.InitRead(ev.Version)
			p.Started()          // a round's process's start; any other's started with its first line
			if ev.Tools != nil { // an interactive Claude Code's bridge names none (assistant_tui.go)
				p.ToolsNoted(n.toolsAtStart(p.ID(), ev.Tools, !p.StartedWith().Guest && !toolsDisabled, mcpcatalog.RequiresSpaceTools(identity.InSpace(p.StartedWith().Cwd), p.Origin() == originInbox, p.StartedWith().Guest || p.StartedWith().Visitor, p.Runs().Source.Routine, p.StartedWith().ToolSet)))
			}
			if resumed {
				n.listPolicy.Suggestions().DropNative(p.ID())
				n.ttft.arm(p.ID(), time.Now(), "")
				n.notifySessionsSoon()
			}
			return
		}
		if ev.Subtype == "compact_boundary" {
			n.forgetCacheWarm(p.ID())
			report := p.CompactedTo(ev.Compact.Post)
			n.state.RecordIdleContext(p.ID(), ev.Compact.Post)
			n.contextCompacted(p.ID())
			if report && !n.successorCompacts(p) {
				n.compactionEnded(p.ID(), "")
			}
			return
		}
		if ev.Subtype == tuiFallbackSubtype {
			n.tuiFellBack(p, ev.Reason)
			return
		}
		if ev.Subtype == "task_started" || ev.Subtype == "task_updated" || ev.Subtype == "task_notification" {
			if handled, changed := n.recordStreamTaskEvent(p, ev.Subtype, line); handled {
				if changed {
					n.notifySessionsSoon()
				}
				if p.Retiring() {
					n.settleSoon(p)
				}
			}
			return
		}
		if ev.Subtype != "background_tasks_changed" {
			return
		}
		if _, _, err := n.recordBackgroundTasksChanged(p, ev.Tasks); err != nil {
			n.logf("assistant background inventory: %v", err)
			return
		}
		// A subagent/background shell starting or ending must reach the hub without waiting for the next poll;
		// notifySessionsSoon coalesces bursts (#29846).
		n.notifySessionsSoon()
		if p.Retiring() {
			n.settleSoon(p)
		}
	case "control_response":
		p.ControlResponse(ev.Response)
	case "persona_input_delivery":
		n.scheduleTUIInputReports(p.ID())
	case tuisubmit.WaitingType:
		n.inputWaiting(p, ev.Waiting, ev.Withdrawn)
	case "persona_input_recovery_warning":
		n.warnTUIInputRecovery(p.ID(), p)
	case "command_lifecycle":
		if ev.State == "started" {
			n.listPolicy.Suggestions().DropNative(p.ID())
			n.ttft.arm(p.ID(), time.Now(), ev.Command)
			p.TurnStarted(ev.Command).Send(n.peer) // the turn the message runs in (assistant_queue.go)
		}
		if p.CommandLifecycle(ev.Command, ev.State) {
			n.notifySessionsSoon() // the queue strip shows it, or no longer
		}
	case "prompt_suggestion":
		n.recordClaudePromptSuggestion(p, ev.Suggestion)
	case "rate_limit_event":
		// the account's subscription windows after a reply (#12855, usagewindows_claudestream.go)
		n.quotaWindows().AcceptClaudeStream(p.StartedWith().Launcher, p.ConfigDir(), line, time.Now())
	case "stream_event":
		if ev.ParentToolUseID != nil && *ev.ParentToolUseID != "" {
			// A subagent's stream (#4495): its words are not the conversation's live text, its start does not clear
			// the conversation's text or turn error, and its stop is not what the conversation just said. Its own
			// transcript has its words; here it only shows the conversation is at work.
			p.Active()
			return
		}
		switch ev.Event.Type {
		case "message_start":
			p.ReplyBegan(ev.Event.Message.ID)
			// A turn can start without a message from us: claude takes up a finished background task's
			// notification on its own, and a message sent meanwhile waits behind it. The result of that turn
			// cleared busy while claude went on working, so the phone showed the chat as finished. Its init (above)
			// or the queued message's started (commandLifecycle) set busy already; this is the last word.
			// A new message: the last one's text is in the transcript by now. Clear the app's live text, or a
			// message that went on to call tools stays on screen twice (its item, and the live copy) meanwhile.
			u := ev.Event.Message.Usage
			tokens := runtimeextras.CacheTotal(u.Input, u.CacheRead, u.CacheCreate)
			m := p.MessageStarted(tokens, ev.Event.Message.Model, ev.ParentToolUseID == nil)
			n.clearExitErrorBy(p)
			if m.Plausible {
				var st sessionState
				if n.state != nil {
					st, _ = n.state.get(p.ID())
				}
				n.logf("assistant %s: request attribution %s", p.ID()[:8], runtimeextras.RequestAttributionFields(p.ID(), m.First, p.Adopted(), st.IsMain, st.IsLeader, identity.InSpace(p.StartedWith().Cwd), m.Background, p.StartedWith().Agent, cmp.Or(p.StartedWith().PIDStart, "unknown"), tokens, u.CacheRead, u.CacheCreate))
			}
			if m.Resumed {
				n.listPolicy.Suggestions().DropNative(p.ID())
				n.notifySessionsSoon()
			}
			if m.Had {
				n.emitLive(p, "")
			}
		case "content_block_delta":
			if ev.Event.Delta.Text != "" || ev.Event.Delta.Thinking != "" || ev.Event.Delta.PartialJSON != "" {
				runtimeextras.LogFirstToken(n.ttft.firstToken, n.logger, p.ID(), p.StartedWith().Agent, cmp.Or(p.StartedWith().PIDStart, "unknown"))
			}
			if ev.Event.Delta.Type != "text_delta" {
				return
			}
			n.showText(p, ev.Event.Delta.Text, false)
		case "message_delta":
			if ev.Event.Delta.StopReason != "" {
				p.MessageStops(ev.Event.Delta.StopReason)
			}
		case "message_stop":
			// The finished block lands in the transcript; keep showing it until the item arrives.
			n.emitLive(p, p.WholeText())
		}
	case "assistant":
		p.WorkSeen(line)
		// Claude Code reports local command output here, then sends a successful result with no text.
		if ev.LocalCommand == claudeCompactionCanceled {
			p.CompactionCanceled()
		}
	case "result":
		n.ttft.clearPending(p.ID())
		var kinds []string
		if ev.IsError {
			kinds = n.claudeResultKinds(p.ID())
		}
		recovering := n.recoverAssistantResult(p, ev.IsError, ev.Result, kinds...)
		var lost string
		if !recovering && !ev.IsError {
			lost, _ = p.CheckFirstTurn()
		}
		n.answerOnly.ObserveResult(p.ID(), recovering) // a recovery retry keeps the answer-only fence (#33624 R5-P2)
		if !recovering {
			n.clearAssistantRecovery(p, !ev.IsError)
			if ev.IsError {
				n.handleModelRouteFailure(p, ev.Result)
			} else {
				// A turn that ended well is newer evidence than an exhausted chain: the failure card's cause and reset
				// time must not survive onto a later error, so drop the marker on any successful result (#7824).
				if r := n.modelRecovery(p.ID()); r != nil && r.ChainExhausted {
					n.clearModelRecovery(p.ID())
				}
			}
		}
		end := agentexec.TurnResult{Recovering: recovering, Succeeded: ev.Subtype == "success" && !ev.IsError,
			Result: ev.Result, InterruptAt: ev.InterruptAt, Lost: lost}
		if !recovering {
			// A failed turn (is_error, or an answer that is only an auth / upstream error) is the session's turn
			// error, as Codex's is: the apps show it failed and the push says so (#4669). The transcript may hold no
			// line for it at all (a start refused before the model ran).
			failureText, failureKind := turnend.Failure(ev.IsError, ev.Result, kinds, redactCheck)
			end.Failure = agentexec.TurnFailure{Text: failureText, Kind: agentexec.TurnFailureKind(failureKind)}
		}
		done, turn := p.ResultRead(end, line, ev.ModelUsage)
		if done.Unanswered != "" {
			n.logger.Printf("assistant %s: %s", short(p.ID()), done.Unanswered)
		}
		n.clearExitErrorBy(p)
		if done.Context > 0 {
			n.state.RecordIdleContext(p.ID(), done.Context)
		}
		if done.WindowChanged {
			n.logger.Printf("assistant %s: the model's window is %d tokens, idle compaction at %d", p.ID()[:8], done.Window, done.IdleAt)
		}
		if done.Compaction && !n.successorCompacts(p) { // /compact ended without a boundary
			var details []string
			_ = json.Unmarshal(ev.Errors, &details)
			n.compactionEnded(p.ID(), compactFailure(i18n.Lang(done.CompactLang), done.CompactCanceled, ev.IsError, ev.Result, details...))
		}
		if f, err := n.file(p.ID()); err == nil {
			n.refresh(p.ID(), f)
		}
		n.emitLive(p, "")
		if !recovering {
			if done.ReportsTurns { // it said which turn runs each message (command_lifecycle): the turn's end too
				turn.Send(n.peer)
			}
			if !done.Compaction && !ev.IsError {
				n.armClaudePromptSuggestionWait(p)
			}
			n.notifySessionsSoon() // not here on the reader: a long build held up the control answers a send waits on
			go n.checkTurnUsage(p, ev.IsError && promptTooLong(ev.Result))
			if p.CacheWarmTripped() {
				go func() {
					n := ownerOf(p, n)
					defer n.assistantExec().Life().Take(p.ID())()
					n.recycleTrippedCacheWarm(p)
				}()
			}
		}
	}
}

func (n *Node) showText(p *nodeassistant.Process, delta string, active bool) {
	text, wait := p.TextAdded(delta, active)
	if wait > 0 {
		time.AfterFunc(wait, func() { ownerOf(p, n).flushPartial(p) })
	}
	if text != "" {
		n.emitLive(p, text)
	}
}

// flushPartial is the armed send: the reply's text as it is now, unless it is empty (a new message or the turn's end
// cleared it meanwhile) or was sent already. Under deltaMu with the read, so a clear sent after the read goes after it.
func (n *Node) flushPartial(p *nodeassistant.Process) {
	n.deltaMu.Lock()
	defer n.deltaMu.Unlock()
	if text := p.TextUnsent(); text != "" {
		n.notifyLive(p, text)
	}
}

// emitLive sends p's live text ("" clears it) on the connection its conversation is on now.
func (n *Node) emitLive(p *nodeassistant.Process, text string) {
	n = ownerOf(p, n)
	n.deltaMu.Lock()
	defer n.deltaMu.Unlock()
	n.notifyLive(p, text)
}

// notifyLive sends p's live text unless another process has the conversation now (Seat.Shows). deltaMu is held
// from the look at the tables to the send, so what a replacement shows goes after it. Lock order: deltaMu, then n.mu
// and the Resident's, then, with those released, the holder's own; none of them is held for the send.
func (n *Node) notifyLive(p *nodeassistant.Process, text string) {
	if n.seat().Shows(p, text) {
		n.notifyDelta(p.ID(), text)
	}
}

// successorCompacts: another process has p's conversation and compacts it, so the compaction running is not p's to end.
func (n *Node) successorCompacts(p *nodeassistant.Process) bool {
	holder := n.seat().Holder(p.ID())
	return holder != nil && holder != p && holder.CompactionInProgress()
}

// clearExitErrorBy forgets the conversation's exit error now that p's turn moves on. A stopped process leaves none of its
// own (recordAssistantExitError), so what is there when its late output is read is a later process's, and stays.
func (n *Node) clearExitErrorBy(p *nodeassistant.Process) {
	if !p.Stopped() {
		n.clearAssistantExitError(p.ID())
	}
}

// emitDelta is emitLive by id, for what no process of n's sends: a terminal's, a remote app-server's, a rewind's clear.
func (n *Node) emitDelta(id, text string) {
	n.deltaMu.Lock()
	defer n.deltaMu.Unlock()
	n.notifyDelta(id, text)
}

func (n *Node) notifyDelta(id, text string) {
	text = transcript.CodexLiveText(text)
	n.execution().Output().RememberDelta(id, text)
	n.sendDelta(id, text)
}

func (n *Node) sendDelta(id, text string) {
	if n.peer != nil {
		_ = n.peer.Notify("session.delta", map[string]any{"session_id": id, "text": text})
	}
}

// recoverAssistantTasks runs once the session state is loaded: conversations whose background tasks or monitors
// were running when the node went down (its connection ended and it stopped its conversations, stopAtConnectionEnd,
// or a service restart killed them with it) get a message saying so, which wakes them up to re-arm what still matters.
// Without it they would wait forever for a notification that cannot come. send delivers the message (assistantSend).
// The record is cleared only once the message went: one that failed (its launcher not up yet after the restart, the
// deadline) keeps it, so the next connection tells the conversation instead of nobody ever doing so. A send that timed
// out after all but was delivered tells it twice, which is harmless; never telling it is not (#6306).
func (n *Node) recoverAssistantTasks(send func(id, text string) error) {
	n.recoverAssistantTaskBatch(context.Background(), send, nil)
}

func (n *Node) recoverAssistantTaskBatch(ctx context.Context, send func(id, text string) error, attempted map[string]bool) {
	lost, held := n.state.interruptedWork()
	for _, id := range held {
		go n.sendHeld(context.WithoutCancel(ctx), id)
	}
	for id, st := range lost {
		if ctx.Err() != nil {
			return
		}
		if attempted[id] || n.resolvedCodexAssistantDir(id, st.Cwd, nil) == "" {
			continue
		}
		tasks := st.Tasks
		n.mu.Lock()
		running := n.processes.Has(id)
		n.mu.Unlock()
		if running {
			continue
		}
		if attempted != nil {
			attempted[id] = true
		}
		if err := send(id, prompts.RenderLostTasks(tasks)); err != nil {
			n.logger.Printf("assistant %s: tell it about lost background tasks (kept for the next connection): %v", short(id), err)
			continue
		}
		n.state.forgetToldTasks(id, tasks)
		n.logger.Printf("assistant %s: %d background tasks lost in the restart, told the conversation", short(id), len(tasks))
	}
}

func (n *Node) assistantSessionsIn(pass *listRound) []proto.Session {
	n.mu.Lock()
	procs := make([]*nodeassistant.Process, 0, n.processes.Count())
	for _, p := range n.processes.Active() {
		procs = append(procs, p)
	}
	recovering := n.recoveries().Standing()
	for id, p := range recovering {
		if p != nil && !n.processes.Has(id) {
			// A model switch has already stopped the old process and not registered its replacement yet. Keep the turn
			// working: an offline row here can fail and rerun a scheduled task while its fallback is still starting.
			procs = append(procs, p)
		}
	}
	n.mu.Unlock()
	var out []proto.Session
	for _, p := range procs {
		n.reconcileStaleTurn(p) // a turn whose end the node missed is over here, for every reader of the row (#14351)
		_, chained := recovering[p.ID()]
		row := p.Row(chained, settleFor())
		busy, updated, parentTextAt := row.Busy, row.Updated, row.ParentTextAt
		status := proto.StatusDone // finished turn; the hub turns it into idle once seen
		if busy {
			status = proto.StatusWorking
		}
		turnError, turnErrorKind := row.TurnError.Text, string(row.TurnError.Kind)
		queued, interactive, withdrawable := row.Queued, row.Interactive, row.Withdrawable
		liveTasks, procModel, checksQueue := row.Tasks, row.Model, row.ChecksQueue
		if !busy {
			if st, ok := n.state.get(p.ID()); ok && st.AwaitingFirstMessage {
				status = proto.StatusIdle
			}
		}
		s := proto.Session{SessionID: p.ID(), Cwd: p.StartedWith().Cwd, Status: status, Launcher: p.StartedWith().Launcher, UpdatedAt: updated.UTC(),
			Queued: queued}
		// The proc's agent kind is authoritative for both stream-json Claude processes (cx is nil) and Codex
		// app-server ones (cx set). Gating this on cx used to leave every warm Claude assistant conversation with
		// an empty Agent on sessions.list (scheduled and direction supervisor chats whose spare Claude process stays
		// registered).
		if p.StartedWith().Agent != "" {
			s.Agent = p.StartedWith().Agent
		}
		var record turnFailure // the transcript's word on a failed turn
		var m quickMeta
		if path := n.transcriptPathIn(p.ID(), pass); path != "" {
			if st, err := pass.files().stat(path); err == nil {
				m = n.meta(path, st)
				s.Title, s.Model, s.LastText, s.Rev = m.title, m.model, snippet(nodeassistant.AnswerText(m.answer, m.lastText)), st.Size()
				s.Loop, s.Goal, s.Plan = m.loop, m.goal, m.plan
				n.setSessionContext(&s, m)
				// Background shells outlive the turn, as in a pane's session: a channel run (Lark) waits for the turn
				// they start, and a list shows them (channel.Background).
				n.setBackground(&s, m)
				s.Subagents = n.subagentsInPass(p.ID(), pass.files()) // native Agent children, as in sessions.go (#29846)
				s.ModelFallback = m.modelFallback
				n.setModelRestore(&s, path, m)
				untitled(&s, m)
				if !busy {
					s.UpdatedAt = lastUsed(m, st)
					record = m.turnErr
				} else if !chained && !m.turnClosed && (m.turnOpen || m.claudeTurn) {
					if nodekit.ApplyManagedProgress(&s, parentTextAt, m.activity, m.doingAt) {
						m.putActivity(&s)
					}
				}
			}
		}
		if len(liveTasks) > 0 {
			nodeassistant.MergeLiveBackgroundTasks(&s, liveTasks)
		}
		n.setBackgroundWait(&s) // bgwait.go: a background wait keeps a finished turn "waiting" in the lists (#29846)
		// Publish persisted/acknowledged modes even before the first turn writes a transcript file
		// (for example, an empty conversation start awaiting its first message).
		s.PermissionMode, s.Effort = n.currentModes(p.ID(), m)
		if !busy { // a finished turn's failure: what Codex's app-server said, else the transcript's (Claude Code's, a rollout's)
			if turnError != "" {
				record = reported(turnError, turnErrorKind, record)
			}
			record.set(&s)
		}
		var queueRevision string
		var queueUnverified bool
		liveCodex := p.StartedWith().Agent == "codex" && p.Codex() != nil
		if liveCodex {
			checklist, threadID := p.Codex().Plan()
			checklist.Apply(&s, m.codexPlanAt)
			n.assistantSpeedRow(p.Codex(), &s)
			// The persistent Codex queue waits while a turn runs and also while an interrupted
			// thread is paused, so project it whenever the cache has it (never only while busy).
			if threadID != "" {
				s.Queued, queueRevision, queueUnverified = p.Codex().ProjectCodexQueue(s.SessionID, threadID, codexQueueCacheTTL, func() { n.notifySessionsSoon() })
			}
		}
		// A queue-only capability set would suppress the headless defaults in assistantRewindCaps.
		n.decorateIn(&s, pass)
		if s.Capabilities != nil {
			s.Capabilities.QueueExpected = checksQueue || liveCodex
			s.Capabilities.QueueRevision = queueRevision
			s.Capabilities.QueueUnverified = queueUnverified
		}
		if liveCodex && s.Capabilities != nil {
			s.Capabilities.QueueEdit = proto.Bool(true)
			s.Capabilities.QueueSendNow = proto.Bool(true)
		}
		if interactive && s.Capabilities != nil {
			s.Capabilities.QueueEdit, s.Capabilities.QueueWithdraw = proto.Bool(false), &withdrawable
			s.SetWithdrawnQueuedIDs(n.withdrawnQueuedIDs(p.ID()))
		}
		if s.RequestedModel == nil {
			requestedModel := procModel
			s.RequestedModel = &requestedModel
		}
		if !busy && s.Suggestion == "" && turnError == "" && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) {
			s.Suggestion = n.listPolicy.Suggestions().Text(p.ID())
			if s.Suggestion == "" && n.listPolicy.Suggestions().Pending(p.ID()) {
				s.SetNativeSuggestionPending(true)
			}
		}
		out = append(out, s)
	}
	return out
}

// notifySessions pushes the session list right away instead of waiting for the next poll. A list the manager holds
// already, byte for byte, does not go again (sessions_sent.go).
func (n *Node) notifySessions() {
	if n.peer == nil {
		return
	}
	list, incomplete := n.sessionListWithCompleteness(context.Background(), false)
	n.notifyList(list, incomplete)
}

// notifySessionsSoon is notifySessions without holding the caller for the list. A message's send returns once its
// line is written (after awaitList's short wait): building the list reads every row's transcript and the hosts'
// panes, and on a computer with a few hundred sessions that took longer than the manager waits for the send (90 s),
// so a delivered message was reported failed and sent again. Asks that come while a list is being built fold into one
// more build after it, so the last list pushed has them all, and sends in a row build one list at a time. The channel
// closes once a list built after the ask has gone out.
func (n *Node) notifySessionsSoon() <-chan struct{} {
	return n.scheduleSessionsSoon(true)
}

// publishSessionsSoon coalesces runtime lists while keeping publish's startup guard and revision-only pushes.
func (n *Node) publishSessionsSoon() <-chan struct{} {
	return n.scheduleSessionsSoon(false)
}

func (n *Node) scheduleSessionsSoon(notify bool) <-chan struct{} {
	if n.peer == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	return n.listPush.Run(func(buildNotify bool) {
		if buildNotify {
			n.notifySessions()
		} else {
			list, incomplete := n.sessionListWithCompleteness(context.Background(), false)
			n.publish(list, incomplete)
		}
	}, notify)
}

// listPushWait is how long a send waits for the list that shows its conversation working, so its answer goes after
// that list as it did when the list was built inside the send (the manager drains its queues and counts rounds by
// the lists it is pushed). A list slower than this is not waited for: the answer goes first, and the list after it.
var listPushWait = 3 * time.Second

// notifyList is notifySessions with the list built.
func (n *Node) notifyList(list []proto.Session, incomplete bool) {
	if !n.canPublishSessionList() {
		n.noteSessionGateDrop("notify")
		return
	}
	list = n.visibleSessions(list)
	n.inventory.Record(list, incomplete, time.Now(), false, nil, 0)
	n.sent.Send(n.peer, list, incomplete, n.managerListPatch.Load(), false, &n.outsideListGen, 0)
}

func (n *Node) StopCause(id string) proto.StopCause            { return n.stopCause(id) }
func (n *Node) Refusal(code, reason string) error              { return refusal(code, reason, nil) }
func (n *Node) PeerCall() turnresume.PeerCall                  { return n.peer }
func (n *Node) Transcript(id string) (*transcript.File, error) { return n.file(id) }
func (n *Node) Refresh(id string, f *transcript.File) error    { return n.refresh(id, f) }
func (n *Node) EchoTag(id string, items []proto.Item) []proto.Item {
	return n.echoes.tag(id, echoInTranscript, items)
}
func (n *Node) RunnerSlot(id string) (<-chan struct{}, bool, bool) {
	s := nodeassistant.RunnerIn(id)
	if s == nil {
		return nil, false, false
	}
	return s.Done(), s.ChildFinished(), true
}
func (n *Node) ProcState(id string) (bool, bool, bool) {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil {
		return false, false, false
	}
	return p.TurnResumeState()
}
