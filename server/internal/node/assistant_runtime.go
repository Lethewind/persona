package node

// The assistant on an agent runtime (docs/integrations/runtimes.md "Assistant"; DSH first, docs/integrations/dsh.md "Assistant"): a runtime that declares
// the assistant capability runs the conversation, driven with the runtime protocol's own session calls. What is the
// assistant's stays here, as for Claude and Codex: the conversation's state (launcher, directory), the live snapshot
// each message starts with, the permission mode, the shared memory, and the gated skill commands Feishu goes through
// (larkgate.go; Auth-held credentials never leave the node). Nothing in this file is any one runtime's.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/secgate"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/runtimebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// assistantOnRuntime is assistantAgent's answer for a launcher a runtime offers as an assistant launcher.
const assistantOnRuntime = "runtime"

// assistantCall are the calls about an assistant conversation on a runtime that the assistant answers (node.handle).
var assistantCall = map[string]bool{
	"session.send":                true,
	proto.MethodSessionSendUnseen: true,
	"session.interrupt":           true,
	"session.close":               true,
	"session.modes":               true,
	"session.rewind":              true,
	"assistant.permissions.reset": true,
}

// assistantRuntime is the runtime offering launcher as an assistant launcher (caps.assistant), nil when none does or
// the login shell has a launcher of that name (except discovered agy account wrappers routed through isolated ACP channel
// pools when an assistant-capable agy runtime is connected).
func (n *Node) assistantRuntime(launcher string) *runtimeConn {
	if strings.HasPrefix(launcher, agyProfilePrefix) {
		h := n.runtimeOf(launcher)
		if h != nil && h.assistant() {
			return h
		}
		return nil
	}
	if launcher == "" {
		return nil
	}
	if shellLauncherNames()[launcher] {
		if hasDiscoveredAgyWrapperEnv(launcher) {
			return n.runtimes.discoveredAgyAssistant()
		}
		return nil
	}
	if m, ok := n.managed.Launcher(launcher); ok && m.AgentType() == "agy" {
		if h := n.runtimes.launcherRuntime("agy"); h != nil && h.assistant() {
			return h
		}
	}
	h := n.runtimeOf(launcher)
	if h == nil || !h.assistant() {
		return nil
	}
	return h
}

// Only the local Antigravity companion receives account settings discovered in the login shell.
func (b *runtimeRegistry) discoveredAgyAssistant() *runtimeConn {
	h := b.launcherRuntime(agyAgent)
	if h == nil || h.id() != agyAgent || h.agent() != agyAgent || h.isDaemon() || h.remoteAgent() || !h.assistant() {
		return nil
	}
	return h
}

// canResumeAgy asks the owning companion to load the session without sending input.
// An unsupported check or a generic success without the session receipt requires a handoff.
func (n *Node) canResumeAgy(ctx context.Context, h *runtimeConn, launcher, id string) bool {
	if h == nil || h.remoteAgent() || h.isDaemon() || !n.runtimes.owns(h, id) {
		return false
	}
	channel, err := n.agyChannelForRuntime(n.withSessionAgySource(ctx, id), h, launcher)
	if err != nil {
		return false
	}
	params := map[string]any{"session_id": id}
	if channel != nil {
		params["channel"] = channel
	}
	var result struct {
		Loaded string `json:"loaded_session"`
	}
	check, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return h.peer.Call(check, "session.check_resume", params, &result) == nil && result.Loaded == id
}

// runtimeAssistant: id is an assistant conversation a runtime runs.
func (n *Node) runtimeAssistant(id string) bool { return n.runtimeAssistantIn(id, nil) }

// runtimeAssistantIn is runtimeAssistant with the list pass's path resolutions and guest-directory memo (nil for fresh checks).
func (n *Node) runtimeAssistantIn(id string, pass *listRound) bool {
	return runtimeSessionID(id) && n.isAssistantSessionIn(id, pass)
}
func (n *Node) strictRuntimeSession(id string, strict bool) bool {
	if !strict {
		return false
	}
	_, _, known := n.runtimes.belongs(id)
	return known
}

// assistantRuntimeRoute classifies the resolved launcher and the existing conversation.
func (n *Node) assistantRuntimeRoute(id, launcher string, strictRuntime bool) (*runtimeConn, bool) {
	return n.assistantRuntime(launcher), n.runtimeAssistant(id) || strictRuntime
}

// runtimeSessionID: id is shaped like a runtime's conversation. Claude's and Codex's ids are uuids (validID); a
// runtime's are its own (DSH: session-<uuid>).
func runtimeSessionID(id string) bool { return id != "" && !validID(id) && runtimeIDRe.MatchString(id) }
func (n *Node) runtimeAssistantCwd(id, cwd string, st record.View) string {
	if cwd != "" {
		return cwd
	}
	if st.Cwd() != "" {
		return st.Cwd()
	}
	if id != "" {
		if row, _, ok := n.runtimes.rowOf(id); ok && row.Cwd != "" {
			return row.Cwd
		}
	}
	return identity.AssistantDir(n.home)
}

// assistantEnvForRuntime returns nil unless the local runtime explicitly accepts dedicated-worker environments and
// session is known (reusing session-scoped proxy leases idempotently per (session, command)).
func (n *Node) assistantEnvForRuntime(h *runtimeConn, cwd, session string) map[string]string {
	if h == nil || !h.assistantEnvironment() || session == "" {
		return nil
	}
	env, _, _ := n.assistantEnvForRuntimeLease(h, cwd, session)
	return env
}

// guestEnvForRuntime returns the minimal isolated environment for a guest runtime worker:
// never syncs owner skills, never creates owner gate wrappers or proxy leases, and never exposes
// PERSONA_ASSISTANT_BIN, PERSONA_SPACE, PERSONA_CATEGORIES, or owner CLI profiles. It always passes a clean
// PATH (with op-guard when active) so the companion never falls back to owner assistantSearchPaths.
func (n *Node) guestEnvForRuntime(h *runtimeConn) map[string]string {
	if h == nil || !h.assistantEnvironment() {
		return nil
	}
	return nodekit.GuestRuntimeEnv(n.dir, n.home, secgate.WithOpGuardEnv)
}

// assistantEnvForRuntimeLease builds the runtime assistant environment and returns lifecycle hooks when session is
// empty (a new session.start): call bind(id) once session.start returns an id, or release() if starting fails.
func (n *Node) assistantEnvForRuntimeLease(h *runtimeConn, cwd, session string) (map[string]string, func(), func(string)) {
	if h == nil || !h.assistantEnvironment() {
		return nil, func() {}, func(string) {}
	}
	entries, release, bind := n.assistantRuntimeEnv(cwd, session)
	return nodekit.RuntimeEnv(entries), release, bind
}

// runtimeSupervisionRole is the task follow-up role the manager resolved for this send (the execution assistant.go
// hands the runtime path), and whether there is one to go by.
func runtimeSupervisionRole(ctx context.Context) (assistantwire.SupervisionRole, bool) {
	e, ok := ctx.Value(runtimeCacheExecutionKey{}).(modelExecution)
	return e.SupervisionRole, ok
}

// runtimeDelivery is what one message to a runtime's conversation may still have to change while its request puts it there.
type runtimeDelivery struct {
	n             *Node
	h             *runtimeConn
	id            string
	gen, capGen   uint64 // of h, as the message was admitted
	readonly      bool
	state         record.View
	mode          string // the permission mode the message asked for
	effort        string
	modeExplicit  bool
	keepsMode     bool // the conversation's records take a changed mode only once the message is in (an origin change)
	bypassed      bool // the message went without the automatic mode
	refused       error
	putOpeningOff func(*agentexec.SendRequest) // has the message go in on the opening the runtime runs on
}

// admit checks the read-only hold on the conversation again, for a message in mode.
func (r *runtimeDelivery) admit(ctx context.Context, mode string) error {
	n := r.n
	if r.id == "" {
		return nil
	}
	_, enforce, state, err := n.readonlyCallGate(ctx, r.h, r.id, r.state, r.gen, r.capGen, r.readonly, mode, true, false)
	if err != nil {
		return err
	}
	if enforce {
		if o := n.runtimes.ownerOf(r.id); o != nil && o != r.h {
			return readonlyStartUnsupported()
		}
	}
	r.readonly, r.state = enforce, state
	return nil
}

// goesBypass has the conversation ask for nothing from now on: its runtime has no automatic mode.
func (r *runtimeDelivery) goesBypass() {
	n := r.n
	r.bypassed = true
	if !r.keepsMode {
		n.noteModes(r.id, proto.ModeBypass, r.effort)
		n.writeModes(r.id, "", proto.ModeBypass, r.effort, r.modeExplicit, false)
		n.setAutoDegraded(r.id, true)
	}
}

func (r *runtimeDelivery) route() nodeassistant.Route {
	return nodeassistant.NewRoute(r.h.sender(), runtimeSendCallTimeout(r.h))
}

func (r *runtimeDelivery) PutOpeningOff(ctx context.Context, req agentexec.SendRequest) (agentexec.SendRequest, nodeassistant.Route, error) {
	r.putOpeningOff(&req)
	if r.refused = r.admit(ctx, r.mode); r.refused != nil {
		return req, nodeassistant.Route{}, r.refused
	}
	return req, r.route(), nil
}

func (r *runtimeDelivery) DropAutoMode(ctx context.Context) (nodeassistant.Route, bool, error) {
	if r.h.agent() != agyAgent {
		return nodeassistant.Route{}, false, nil
	}
	if r.refused = r.admit(ctx, proto.ModeBypass); r.refused != nil {
		return nodeassistant.Route{}, false, r.refused
	}
	r.goesBypass()
	return r.route(), true, nil
}

// sendRuntimeInput is admitAssistant on a runtime (h, nil when it is not connected): a new conversation is started
// there (session.start with assistant), then the message goes with the snapshot as its context unless public is true,
// the conversation's permission mode and its memory directory; a new conversation's first message also carries the
// instructions only a runtime needs (memory, Feishu). Runtimes that advertise caps.supervision_policy receive manager-owned
// supervision_instructions as an explicit protocol field on session.start and session.send, with the tone card
// (style_instructions) joined after it; non-capable runtimes keep the runtimePolicyDropped boundary (refusing
// supervision deliveries, dropping policy for owner messages) and never get a card.
func (n *Node) sendRuntimeInput(ctx context.Context, target nodeassistant.Target, h *runtimeConn, id, cwd, launcher, text string, images []proto.Image, mode string, public, strict, modeExplicit bool, origin string, originKnown bool, selected []assistantskills.Entry, previousStopAt int64, modelEffortPolicy ...string) (string, error) {
	hasInput := strings.TrimSpace(text) != "" || len(images) != 0
	if id != "" && hasInput {
		if active := n.runtimes.activeCompaction(id); active != nil && !active.silent {
			return "", runtimeCompactingRefusal(ctx)
		}
	}
	var pickedModel, pickedEffort, policy, style string
	if len(modelEffortPolicy) > 0 {
		pickedModel = modelEffortPolicy[0]
	}
	if len(modelEffortPolicy) > 1 {
		pickedEffort = modelEffortPolicy[1]
	}
	if len(modelEffortPolicy) > 2 {
		policy = modelEffortPolicy[2]
	}
	if len(modelEffortPolicy) > 3 {
		style = modelEffortPolicy[3] // the tone card, joined after the policy (modelExecution.systemLayer)
	}
	var st record.View
	var known bool
	if n.state != nil {
		st, known = n.state.Get(id)
	}
	rawCwd := cwd
	if rawCwd == "" {
		rawCwd = st.Cwd()
	}
	if rawCwd == "" && id != "" {
		if row, _, ok := n.runtimes.rowOf(id); ok && row.Cwd != "" {
			rawCwd = row.Cwd
		}
	}
	cwd = n.runtimeAssistantCwd(id, cwd, st)
	if launcher == "" {
		launcher = st.Launcher()
	}
	if pickedModel == "" {
		if m, ok := n.managed.Launcher(launcher); ok && m.Model != "" {
			pickedModel = m.Model
		}
	}
	if h == nil && id != "" { // its own runtime: the one that has the conversation
		var label string
		if h, label, _ = n.runtimes.belongs(id); h == nil {
			if label == "" {
				label = launcher
			}
			return "", n.runtimeAway(ctx, label)
		}
	}
	if h == nil {
		return "", n.runtimeAway(ctx, launcher)
	}
	roGen, roCapGen := h.currentProfileGen(), h.currentCapGen()
	var roEnforce bool
	var roState record.View
	if id != "" {
		var roErr error
		_, roEnforce, roState, roErr = n.readonlyCallGate(ctx, h, id, st, roGen, roCapGen, false, "", false, false)
		if roErr != nil {
			return "", roErr
		}
		if roEnforce {
			if o := n.runtimes.ownerOf(id); o != nil && o != h {
				return "", readonlyStartUnsupported()
			}
		}
	}
	ctxGuestTools := nodekit.GuestToolsFrom(ctx)
	guestTools := runtimereg.CanonicalTools(ctxGuestTools)
	guestKind := strings.TrimSpace(nodekit.GuestKindFrom(ctx))
	infoGuest, infoRoom, infoKind, infoTools, _ := n.guests(nil).Resolve(id, rawCwd)
	isRoom := infoRoom || (guestKind == "" && n.guestPaths(nil).Room(rawCwd))
	if len(guestTools) == 0 && len(infoTools) > 0 {
		guestTools = infoTools
	}
	if guestKind == "" {
		if infoKind != "" {
			guestKind = infoKind
		} else if isRoom {
			guestKind = sessionassistant.GuestMeeting
		}
	}
	isGuest := ctxGuestTools != nil || len(guestTools) > 0 || guestKind != "" || isRoom || infoGuest
	visitor := !isGuest && (nodekit.VisitorFrom(ctx) || n.sessionFlags().Visitor(id))
	if visitor && id == "" && (launcher == "pi-web" || h.agent() == piAgent) &&
		(!h.canPreparePiVisitor(launcher) || hasInput || n.state == nil || sessionassistant.NewIDFrom(ctx) == "") {
		return "", nodekit.ErrVisitorMismatch
	}
	visitorIsolated := visitor && n.runtimeSupportsGuest(h)
	if err := nodekit.VisitorRefused(ctx, visitor, visitorIsolated, h.agent() == agyAgent, id != "" || launcher == "pi-web" || h.agent() == piAgent); err != nil {
		return "", err
	}
	useGuestPolicy := isGuest || visitorIsolated
	noOwnerData := isGuest || visitor
	// A split workspace start must stay on the verified companion through dispatch.
	if expected, ok := ctx.Value(workspaceRuntimeKey{}).(*runtimeConn); ok && (expected != h || !n.workspaceRuntime(h, launcher) || noOwnerData || origin == originInbox || (id == "") == hasInput) {
		return "", errors.New("invalid workspace runtime or input")
	}
	if isGuest {
		if !n.runtimeSupportsGuest(h) {
			return "", assistantguest.ErrAgent
		}
		if err := n.guestPaths(nil).ValidateRuntimePolicy(isRoom, guestKind, guestTools, rawCwd); err != nil {
			return "", err
		}
		guestKind = sessionassistant.GuestRuntimeKind(guestKind)
	} else if visitorIsolated {
		guestKind = sessionassistant.GuestVisitor
		guestTools = assistantguest.VisitorRuntimeTools(n.discoverMCP, ctx, cmp.Or(id, sessionassistant.NewIDFrom(ctx)), true)
	}
	if noOwnerData {
		mode, public, policy, style = proto.ModeDefault, true, "", ""
	}
	if origin == originInbox && !noOwnerData {
		if !n.runtimeSupportsInbox(h) {
			return "", refusal(proto.CodeLauncherIncompatible, i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"), map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"})
		}
		if mode == "auto" || mode == proto.ModePlan {
			mode = proto.ModeDefault
		}
	}
	supportsPolicy := h.supervisionPolicy()
	remote := h.remoteAgent()
	wasRemote := st.RemoteAgent()
	if !supportsPolicy && policy != "" {
		if base, _ := prompts.SplitCodeModeGuidance(policy); base != "" {
			if err := n.runtimePolicyDropped(ctx, id); err != nil {
				return "", err
			}
		}
		policy = ""
	}
	role, roleKnown := runtimeSupervisionRole(ctx)
	startedNew := id == ""
	execMeta, _ := ctx.Value(runtimeCacheExecutionKey{}).(modelExecution)
	newRO := startedNew && execMeta.EnforceReadonly
	if !startedNew && execMeta.EnforceReadonly && !roEnforce {
		return "", readonlyStartUnsupported()
	}
	effectiveROLauncher := launcher
	if newRO {
		var roLauncherOK bool
		effectiveROLauncher, roLauncherOK = runtimeextras.AssistantROLauncherDecision(h.agent() == agyAgent, h.helloLauncher(), launcher, func() bool { return n.runtimeSupportsEnforcedReadonly(h) }, func(l string) bool { return n.runtimeSupportsEnforcedReadonlyForLauncher(h, l) })
		if !roLauncherOK {
			return "", readonlyStartUnsupported()
		}
	}
	router := !noOwnerData && (execMeta.IsRouter() || st.SessionProfile() == string(assistantwire.SessionProfileRouter))
	if router {
		if !h.routerIsolation() {
			return "", refusal(assistantwire.CodeRouterRuntimeUnsupported, "this runtime does not support isolated router sessions", nil)
		}
		var modeErr error
		if mode, modeErr = modelswitch.ResolveRouterMode(true, mode, modeExplicit); modeErr != nil {
			return "", refusal(assistantwire.CodeRouterPermissionUnsupported, modeErr.Error(), nil)
		}
	}
	if roEnforce || newRO {
		mode = proto.ModeDefault
	}
	customPrompt, promptUnsupported := modelswitch.ResolveRuntimeSystemPrompt(supportsPolicy, noOwnerData, execMeta.SystemPrompt, st.SystemPrompt())
	if promptUnsupported {
		return "", refusal(assistantwire.CodeSystemPromptRuntime, "this runtime does not support custom router system_prompt", nil)
	}
	isAgy := h.agent() == agyAgent
	main, mainKnown := ctx.Value(nodeassistant.RuntimeMainConversationKey{}).(bool)
	if !mainKnown {
		main = st.IsMain()
	}
	main = main && !noOwnerData && origin != originInbox
	if !supportsPolicy {
		style = ""
	}
	prep := n.preparedPrompt(cwd)
	resolvedPolicy := runtimeextras.RuntimeMainPolicy(main && isAgy && supportsPolicy, cmp.Or(prep.supervisionReference, prep.guidedReference), role, policy)
	if !noOwnerData {
		n.assistantRuntimeSkillsForSend(cwd) // before the opening record lists them
	}
	effFixed, policy, role, roleKnown, style, customPrompt, prevFixed, prevPolicy, nextOpening := nodeassistant.ResolveRuntimeOpening(
		startedNew, st.Opening(), noOwnerData, cwd, h.agent() != "claude", resolvedPolicy, role, roleKnown, style, customPrompt, st.SupervisionInstructions())
	refreshed := nextOpening.Refreshes(st.Opening())
	if (startedNew || refreshed) && isAgy && !remote && origin != originInbox && h.openingRecord() { // a remote agent cannot read local skill files
		nextOpening = nodeassistant.WithRuntimeSkills(nextOpening, cwd, n.logf)
	}
	openingPending := supportsPolicy && !noOwnerData && id != "" && known && (refreshed || prevFixed != effFixed || prevPolicy != policy || st.StyleInstructions() != style || st.SystemPrompt() != customPrompt)
	revision := roleKnown && prompts.SameRolePolicyRevision(prevPolicy, policy, st.SupervisionRole(), role)
	// An ordinary message goes in on the policy the runtime runs, also after the role changed; a supervision delivery for
	// a new role waits for the current work.
	ordinary := roleKnown && !sessionassistant.IsSupervision(ctx)
	canDefer := prevPolicy == policy || revision || ordinary || (roleKnown && policy != "" && nodeassistant.FirstRegistrationBaseline(st.SupervisionRole(), prevPolicy))
	deferOpening := func() {
		if prevPolicy != policy {
			n.logf("assistant %s: %s", short(id), nodeassistant.DeferredPolicyNotice(revision, st.SupervisionRole(), role))
		}
		effFixed, policy, style, customPrompt = prevFixed, prevPolicy, st.StyleInstructions(), st.SystemPrompt()
		nextOpening, openingPending, roleKnown = nil, false, false
	}
	if openingPending && n.runtimeStatus(h, id) == proto.StatusWorking {
		if !canDefer {
			n.logf("assistant %s: refused a message: its task follow-up role changed (%q to %q) while the runtime works", short(id), st.SupervisionRole(), role)
			return "", refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
		}
		deferOpening()
	}
	execMeta.Execution = nodeassistant.EffectiveCacheWarmExecution(execMeta.Execution, policy, style, customPrompt)
	execMeta.Execution.FixedInstructions = effFixed
	opening := cmp.Or(nextOpening, st.Opening()) // the stored one: no record, or a refresh put off until the runtime is idle
	system := nodeassistant.JoinOpeningSystemLayer(effFixed, policy, style, customPrompt, opening.SkillList())
	rotates := runtimeextras.PolicyRotates(h.supervisionPolicyRotates(), supportsPolicy && !noOwnerData && id != "" && known, system,
		nodeassistant.JoinOpeningSystemLayer(prevFixed, prevPolicy, st.StyleInstructions(), st.SystemPrompt(), st.Opening().SkillList()))
	originChanged := !noOwnerData && !startedNew && ((known && modelswitch.AssistantOriginToolPolicy(st.Origin()) != modelswitch.AssistantOriginToolPolicy(origin)) || (!known && origin == originInbox))
	if originChanged {
		if status := n.runtimeStatus(h, id); status == proto.StatusWorking || status == proto.StatusBlocked {
			return "", nodeassistant.ErrOriginBusy
		}
		if !hasInput {
			return "", errors.New("changing runtime assistant origin requires input to restart the worker")
		}
	}
	var agyChannel *agyChannelSpec
	var agyScope string
	defer func() {
		if agyScope != "" {
			n.existingSourceProxy().ReleaseScope(agyScope)
		}
	}()
	rtSource := assistantModelSource(execMeta)
	if execMeta.Source.Role == "" && known && st.ModelSource().Role != "" {
		rtSource = st.ModelSource().Safe()
	}
	localAgy := isAgy && localAgyCompactionRuntime(h)
	if isAgy {
		agyCtx, _ := sourceproxy.WithSessionSource(ctx, rtSource, id, newUUID)
		var err error
		if agyChannel, err = n.agyChannelForRuntime(agyCtx, h, launcher); err != nil {
			return "", err
		}
		if startedNew && agyChannel != nil {
			agyScope = agyChannel.Scope
		}
	}
	orch := sessionassistant.OrchestratorFrom(ctx)
	if err := orch.Validate(); err != nil {
		return "", refusal("invalid_orchestrator_model", err.Error(), nil)
	}
	if isGuest {
		if !orch.Empty() {
			return "", refusal("unsupported", "guest sessions do not support orchestrator settings", nil)
		}
		orch = nil
	} else if visitor {
		orch = nil
	}
	if !orch.Empty() {
		if !isAgy {
			return "", refusal("unsupported", "orchestrator settings require an Antigravity runtime", nil)
		}
		if pickedModel != "" && !proto.IsOrchestratorModelID(pickedModel) {
			return "", refusal("orchestrator_requires_orchestrator_model", "Orchestrator planner and executor settings require an Orchestrator model", nil)
		}
	}
	if isAgy && proto.IsOrchestratorModelID(pickedModel) {
		pickedEffort = ""
	}
	if isAgy && pickedModel != "" && pickedEffort != "" {
		pickedModel, pickedEffort = n.agyRuntimeModelEffort(launcher, pickedModel, pickedEffort)
	}
	writeProfile, boundaryErr := n.writes().Runtime(ctx, h.writeSupport(), cwd, main, n.knownAgyDirs)
	if boundaryErr != nil {
		return "", boundaryErr
	}
	var memDir string
	var writer bool
	if !noOwnerData && origin != originInbox {
		cfg := n.assistantLark(ctx)
		shared := nodeassistant.OneMemory(cwd)
		writer = shared && cfg.PrimaryMemoryWriter
		if !shared || !cfg.AutoMemoryOff {
			memDir = n.memoryOwner().ForUse(cwd)
		}
	}
	var environment map[string]string
	releaseEnv := func() {}
	bindEnv := func(string) {}
	if noOwnerData {
		environment = n.guestEnvForRuntime(h)
	} else {
		environment, releaseEnv, bindEnv = n.assistantEnvForRuntimeLease(h, cwd, id)
	}
	environment, releaseCache, bindCache, restartCache := n.agyCacheWarmEnvironment(h, id, launcher, agyChannel, environment, noOwnerData || origin == originInbox, execMeta)
	defer releaseCache()
	turn := agentexec.SendRequest{Assistant: true}
	if newRO {
		if isAgy {
			if err := h.runs().limitTurn(ctx, n, h, "", launcher, &turn, true, false); err != nil {
				return "", err
			}
			if len(turn.ReadonlySandbox) == 0 {
				return "", readonlyStartUnsupported()
			}
		} else {
			turn.EnforceReadonly = true
		}
	}
	if router {
		turn.Profile, turn.BuiltinTools = string(assistantwire.SessionProfileRouter), []string{}
	}
	turn.RestartWorker = restartCache
	if main && isAgy {
		turn.Writes = agentexec.NewWriteBoundary(writeProfile.ForRuntime(h.writeSupport().Profiles()))
	}
	standing := !noOwnerData && origin != originInbox && h.standingMemory()
	tellOpening := !noOwnerData && origin != originInbox && h.openingRecord()
	turn.Opening = nodeassistant.RuntimeOpening(tellOpening, opening, cwd)
	var firstMemory string
	if writer && standing {
		memDir = runtimeextras.MemoryUnderHome(n.home, memDir)
	}
	turn.MemoryDir, turn.MemoryRules, firstMemory = runtimeextras.RuntimeMemory(memDir, standing, writer)
	turn.Env = environment
	var channelErr error
	if turn.Channel, turn.NativeChannel, channelErr = runtimeextras.AgyAssistantChannel(ctx, isAgy, startedNew, noOwnerData, st.Launcher() != launcher, agyChannel); channelErr != nil {
		releaseEnv()
		return "", channelErr
	}
	turn.Model, turn.Effort, turn.Orchestrator = pickedModel, pickedEffort, orch
	var inboxPolicy *inboxRuntimePolicy
	if origin == originInbox && !noOwnerData {
		p := n.inboxRuntimePolicy(cwd)
		inboxPolicy = &p
	}
	confirmedRoom := ""
	before := n.sessionsBefore(visitor)
	startAutoDegraded := false
	if startedNew {
		startParams := map[string]any{"cwd": cwd, "assistant": true}
		nodekit.ApplyRuntimeRouterParams(startParams, router)
		if nodekit.VisitorRuntime(ctx) != "" {
			startParams["session_id"] = sessionassistant.NewIDFrom(ctx)
		}
		runtimeextras.CopyStartMemory(startParams, turn)
		if turn.Opening != nil {
			startParams["opening"] = turn.Opening
		}
		if main && isAgy {
			writeboundary.ApplyRuntimeProfile(startParams, writeProfile, h.writeSupport().Profiles())
		}
		runtimeextras.CopyStartLaunchParams(startParams, turn, mode, system, supportsPolicy && !noOwnerData)
		if newRO {
			if !isAgy && effectiveROLauncher != "" {
				startParams["launcher"] = effectiveROLauncher
			}
			runtimeextras.PutTurnLimits(startParams, agentexec.SendRequest{EnforceReadonly: turn.EnforceReadonly, ReadonlySandbox: turn.ReadonlySandbox})
		}
		var pendingOrigin *runtimereg.PendingToken[*runtimeConn]
		if (origin == originInbox || useGuestPolicy) && n.state != nil {
			if err := n.awaitStateLoaded(ctx); err != nil {
				releaseEnv()
				return "", err
			}
		}
		if origin == originInbox && !noOwnerData {
			originToken := randHex(16)
			pendingOrigin = n.runtimes.beginOriginStart(h, originToken, originInbox, launcher, cwd, "")
			defer n.runtimes.abortOriginStart(pendingOrigin)
			startParams["origin"] = originInbox
			startParams["origin_token"] = originToken
			startParams["inbox_policy"] = *inboxPolicy
		}
		var pendingGuest *runtimereg.PendingToken[*runtimeConn]
		if useGuestPolicy {
			roomID := ""
			if isGuest {
				roomID = sessionassistant.NewIDFrom(ctx)
			}
			pendingGuest = n.beginRuntimeGuestPolicy(h, startParams, guestKind, guestTools, launcher, cwd, roomID, "", false)
			pendingGuest.SetVisitorBinding(nodekit.ConfirmVisitor(ctx, n.peer))
			defer n.runtimes.abortGuestStart(pendingGuest)
		}
		requestedStartMode := mode
		var onROAccepted func(*proto.Session)
		if newRO && n.state != nil {
			onROAccepted = func(accepted *proto.Session) {
				n.state.AcceptReadonlyAssistant(accepted.SessionID, recordwire.AcceptedStart{Launcher: effectiveROLauncher, Cwd: cwd,
					Dispatch: true, Runtime: h.id(), Sandbox: isAgy && turn.ReadonlySandbox != nil}, main, origin, originKnown)
			}
		}
		s, routerIsolated, err := n.runtimeStartWithAck(ctx, h, startParams, before, effectiveROLauncher, roGen, roCapGen, onROAccepted)
		if err != nil && origin != originInbox && !noOwnerData && !router && h.agent() == agyAgent && mode == "auto" && runtimeextras.IsAgyAutoModeUnavailableErr(err) {
			mode = proto.ModeBypass
			startAutoDegraded = true
			startParams["permission_mode"] = mode
			s, routerIsolated, err = n.runtimeStartWithAck(ctx, h, startParams, nil, effectiveROLauncher, roGen, roCapGen, onROAccepted)
		}
		if err != nil {
			releaseEnv()
			if pendingOrigin != nil {
				if attestedID, ok := n.runtimes.abortOriginStartIfUnattested(pendingOrigin); ok && attestedID != "" {
					n.closeUnattestedRuntimeSession(ctx, h, attestedID)
				}
			}
			if pendingGuest != nil {
				revokeKind := ""
				if isGuest {
					revokeKind = guestKind
				}
				assistantguest.Abort(n.guests(nil), n.runtimes, ctx, h, pendingGuest, revokeKind, n.closeUnattestedRuntimeSession)
			}
			return "", n.localizeSupervisionRefusal(ctx, runtimeextras.NormalizeAgyPreExecError(isAgy, err, cmp.Or(launcher, agyAgent)))
		}
		if origin == originInbox && !noOwnerData {
			attestedID, attested := n.runtimes.attestedSessionOf(pendingOrigin)
			if !attested || attestedID == "" || s.SessionID == "" || s.SessionID != attestedID {
				if id2, ok2 := n.runtimes.abortOriginStartIfUnattested(pendingOrigin); ok2 && attestedID == "" {
					attestedID = id2
				}
				releaseEnv()
				if s.SessionID != "" {
					n.closeUnattestedRuntimeSession(ctx, h, s.SessionID)
				}
				if attestedID != "" && attestedID != s.SessionID {
					n.closeUnattestedRuntimeSession(ctx, h, attestedID)
				}
				return "", errors.New("antigravity inbox session failed origin attestation")
			}
			if s.PermissionMode == "auto" || s.PermissionMode == proto.ModePlan ||
				(requestedStartMode != proto.ModeBypass && s.PermissionMode == proto.ModeBypass) {
				releaseEnv()
				n.closeUnattestedRuntimeSession(ctx, h, s.SessionID)
				return "", errors.New("antigravity inbox session escalated permission mode")
			}
		}
		if useGuestPolicy {
			revokeKind := ""
			if isGuest {
				revokeKind = guestKind
			}
			if err := assistantguest.Verify(n.guests(nil), n.runtimes, ctx, h, pendingGuest, *s, revokeKind, n.closeUnattestedRuntimeSession); err != nil {
				releaseEnv()
				return "", err
			}
		}
		if visitor && s.SessionID != "" && before[s.SessionID] && !n.sessionFlags().Visitor(s.SessionID) {
			releaseEnv()
			return "", nodekit.ErrVisitorMismatch
		}
		if visitor && !visitorIsolated && s.SessionID != "" {
			n.logf("%s", nodekit.VisitorUnisolatedLog(s.SessionID, cmp.Or(h.agent(), launcher, "runtime")))
		}
		if err := nodekit.CheckRouterStartResponse(router, routerIsolated, s.PermissionMode); err != nil {
			releaseEnv()
			n.closeUnattestedRuntimeSession(ctx, h, s.SessionID)
			return "", err
		}
		if s.PermissionMode != "" && !newRO {
			if origin != originInbox && requestedStartMode == "auto" && s.PermissionMode == proto.ModeBypass {
				startAutoDegraded = true
			}
			mode = s.PermissionMode
		}
		id = s.SessionID
		target.Opened(id)
		if agyScope != "" && id != "" {
			n.existingSourceProxy().RebindSession(agyScope, id)
			agyScope = ""
		}
		bindCache(id)
		if localAgy && id != "" {
			defer n.execution().Writes().Take(id)()
		}
		if id == "" {
			releaseEnv()
		} else {
			bindEnv(id)
			h.writes.Started(id, writeProfile, main, isAgy)
			if n.state != nil {
				if persisted, ok := n.state.Get(id); ok {
					st, known, startAutoDegraded = persisted, true, false // the record says it now
				}
			}
			if isGuest && n.state != nil {
				if roomID := sessionassistant.NewIDFrom(ctx); roomID != "" {
					n.state.ConfirmGuestRoom(id, roomID, cwd, launcher)
					n.state.DiscardGuestRoom(id)
					confirmedRoom = roomID
				}
			}
		}
	}
	if remote {
		n.gates().MarkRemote(id)
	}
	// Defer persisting st.Origin and mode changes across an origin-policy transition until session.send succeeds (or
	// session.attest_origin atomically persists Origin=inbox), so a failed send neither weakens an existing Inbox
	// session nor elevates its permission mode nor hides originChanged on retry.
	if roEnforce || newRO {
		mode = proto.ModeDefault
	}
	deferOriginPersist := !startedNew && originChanged
	if deferOriginPersist {
		if mode != "" {
			turn.Mode = mode
		} else if origin != originInbox {
			if m := n.assistantModeOf(id); m != "" {
				turn.Mode = m
			}
		}
	} else {
		n.noteModes(id, mode, pickedEffort)
		if m := n.assistantModeOf(id); m != "" {
			turn.Mode = m
		}
	}
	if roEnforce || newRO {
		turn.Mode = proto.ModeDefault
	}
	if roEnforce {
		if isAgy {
			if err := h.runs().limitTurn(ctx, n, h, id, cmp.Or(roState.Launcher(), launcher), &turn, true, false); err != nil {
				return "", err
			}
		} else {
			turn.EnforceReadonly = true
		}
	}
	effectivePolicy := func() recordwire.RuntimePolicy {
		return recordwire.RuntimePolicy{Policy: policy, Style: style, Prompt: customPrompt, Role: role, Supported: supportsPolicy, RoleKnown: roleKnown, Router: router}
	}
	establishes := recordwire.RuntimeSend{
		Launcher: launcher, ReadonlyLauncher: effectiveROLauncher, Cwd: cwd, RequestedID: wireids.SessionID(sessionassistant.NewIDFrom(ctx)), StartOp: nodekit.StartOpIDFrom(ctx),
		From: recordwire.SendOrigin{Origin: origin, Known: originKnown, Visitor: visitor, Router: router}, Policy: effectivePolicy(),
		Started: startedNew, Known: known, Degraded: startAutoDegraded, Remote: remote, RemoteBefore: wasRemote, Main: main,
		HasInput: hasInput, Strict: strict, KeepOrigin: deferOriginPersist,
	}
	var toldOpening *record.OpeningRecord
	if !noOwnerData {
		toldOpening = nextOpening
	}
	if isGuest {
		establishes.Guest = &recordwire.GuestTools{Kind: recordwire.GuestKind(guestKind), Tools: guestTools}
	}
	if newRO {
		establishes.ReadonlyRuntime, establishes.Agy, establishes.Sandboxed = h.id(), isAgy, turn.ReadonlySandbox != nil
	}
	var mismatch bool
	if st, mismatch = n.state.RememberRuntimeSend(id, establishes, sourceSession(rtSource, id), toldOpening, func() bool { return before[id] && !n.sessionFlags().Visitor(id) }); mismatch {
		releaseEnv()
		return "", nodekit.ErrVisitorMismatch
	}
	if newRO {
		roEnforce, roState = true, st
	}
	if !deferOriginPersist {
		n.writeModes(id, "", mode, pickedEffort, modeExplicit && origin != originInbox, false)
		if startedNew {
			if st.AutoDegraded() {
				n.setAutoDegraded(id, true)
			} else if mode != "" {
				n.setAutoDegraded(id, false)
			}
		} else if modeExplicit && mode != "" && mode != "auto" {
			n.setAutoDegraded(id, false)
		}
	}
	if !hasInput {
		if localAgy && startedNew {
			n.observeAgyCompactionsLocked(h, id, true)
		}
		nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait)
		return id, nil
	}
	if isAgy && id != "" && !noOwnerData && !originChanged {
		// Warm the hub MCP snapshot while context building and agy ACP startup run,
		// so session/resume's 5s preload timer hits the local cache or joins the in-flight RPC.
		n.prewarmMCPDiscovery(id, true, localext.RuntimePrewarmQuery(id, cwd))
	}
	if !startedNew && !originChanged && isAgy {
		if err := n.agyIdleCompactBeforeInput(ctx, h, id, text, images, true, true); err != nil {
			return "", err
		}
	}
	if id != "" && n.state != nil {
		if rk, revoked := n.state.RevokedGuestKind(id); revoked {
			if rk == sessionassistant.GuestMeeting {
				return "", assistantguest.ErrRoomRecord
			}
			return "", assistantguest.ErrAgent
		}
	}
	var agyCompaction *agyCompactionCursor
	if localAgy {
		agyCompaction = n.observeAgyCompactionsLocked(h, id, startedNew)
		defer n.observeAgyCompactionsLocked(h, id, false)
	}
	// A message that is only a slash command goes on its own: with the context block in front, an agent that runs its own
	// commands (Antigravity's /compact) takes the line for plain text, records it as `/compact/compact` and runs nothing.
	// The snapshot is not marked as sent, so the next message carries it. A conversation's first message keeps its block:
	// it holds the instructions the runtime needs. Antigravity's own workflow commands are different: agy still needs
	// them at byte 0, but they run with Persona context, which its runtime puts after the command body.
	workflow := false
	isInbox := origin == originInbox || (!originKnown && st.Origin() == originInbox)
	if h.agent() == agentprompt.Antigravity {
		if ordered, ok := agentprompt.WorkflowCommand(text); ok {
			// Keep workflow commands out of bare control-command handling (so Persona context, beforeSend, and
			// ttft/working tracking remain intact even on restricted conversations), and promote to byte 0 only
			// for trusted non-inbox, non-guest sessions.
			workflow = true
			if !isInbox && !isGuest {
				text = ordered
			}
		}
	}
	command := nodekit.RuntimeCommandOnly(text, len(images)) && !st.AwaitingFirstMessage() && !workflow
	if rotates {
		// The new native session has none of the conversation: this input carries the full context and the
		// compaction recovery, as the first input after a compaction does.
		n.logf("assistant %s: the runtime starts a new session for its changed supervision policy: the message carries the full context", short(id))
		n.contextCompacted(id)
	}
	live, commit := "", func() {}
	if !command {
		if !public {
			live, commit = n.turnContext(id, n.assistantContextForCwd(ctx, id, cwd, text, runtimeextras.ClientMsgIDFrom(ctx)))
		}
		// Runtimes with caps.supervision_policy receive fixed instructions out of band; other runtimes
		// receive their frozen fixed instructions (or legacy remainder) via turn context.
		if remainder, err := nodeassistant.RuntimeContextFixed(supportsPolicy, noOwnerData, effFixed, cwd, h.agent() != "claude"); err != nil {
			return "", err
		} else if remainder != "" {
			live = nodeassistant.JoinInstructionRemainderAndPolicy(prompts.RenderRuntimeInstructionRemainder(remainder), live)
		}
		if !noOwnerData && st.AwaitingFirstMessage() {
			memoryTools := h.remoteAgent() && origin != originInbox && n.guests(nil).Tools(id) == nil && !visitor && cwd != "" && identity.IsAssistantDir(filepath.Clean(cwd))
			if inst := nodeassistant.RuntimeInstructionsWithTools(w123GateDeps{n}, cwd, firstMemory, memoryTools, writer && (!standing || memDir == "")); inst != "" {
				live = strings.TrimSpace(inst + "\n" + live)
			}
		}
	}
	if len(selected) > 0 && !noOwnerData {
		skillBlock := localext.Instructions(selected)
		if live != "" {
			live = strings.TrimSpace(live + "\n" + skillBlock)
		} else {
			live = skillBlock
		}
	}
	// Forward explicit client_msg_id and independent relay once_id without mixing them (#5225, #33163).
	wireText, deliveryImages := n.ensureOriginalImageNotes(text, !noOwnerData, images)
	turn.Delivery = agentexec.Delivery{ClientMsgID: wireids.ClientMsgID(runtimeextras.ClientMsgIDFrom(ctx)), Text: wireText, Images: deliveryImages}
	turn.OnceID = runtimeextras.OnceIDFrom(ctx)
	if !noOwnerData {
		turn.Context = live
	}
	if supportsPolicy && !noOwnerData {
		turn.Supervision = &system
	}
	turn.WakeOnSend, _ = ctx.Value(a2aIdleKey{}).(bool)
	var resumePendingOrigin *runtimereg.PendingToken[*runtimeConn]
	if origin == originInbox && !noOwnerData {
		turn.Origin = new(originInbox)
		if inboxPolicy != nil {
			turn.InboxPolicy = inboxPolicy.ForRuntime()
		}
		// Always issue a fresh one-time origin_token on inbox session.send (including right after session.start)
		// so that if the worker crashed and respawned before session.send, the companion can synchronously
		// re-attest the new worker PID before loadSession.
		resumeToken := randHex(16)
		if !startedNew && originChanged {
			resumePendingOrigin = n.runtimes.beginOriginStartTransition(h, resumeToken, originInbox, launcher, cwd, id)
			defer n.runtimes.abortOriginStart(resumePendingOrigin)
			turn.RestartWorker = true
		} else {
			resumePendingOrigin = n.runtimes.beginOriginStart(h, resumeToken, originInbox, launcher, cwd, id)
			defer func() {
				if resumePendingOrigin != nil {
					n.runtimes.abortOriginStart(resumePendingOrigin)
				}
			}()
		}
		turn.OriginToken = resumeToken
	} else if originChanged && !noOwnerData {
		n.runtimes.revokeOriginStartsForSession(h, id)
		turn.Origin, turn.RestartWorker = new(""), true
	}
	var resumePendingGuest *runtimereg.PendingToken[*runtimeConn]
	if useGuestPolicy {
		// Always issue a fresh one-time guest_token on guest session.send so a respawned worker must
		// synchronously re-attest its PID before loading or running a turn.
		resumeRoomID := ""
		if isGuest {
			resumeRoomID = cmp.Or(confirmedRoom, st.GuestRoomID())
		}
		resumePendingGuest, turn.Guest = n.beginGuestIsolation(h, guestKind, guestTools, launcher, cwd, resumeRoomID, id)
		defer func() {
			if resumePendingGuest != nil {
				n.runtimes.abortGuestStart(resumePendingGuest)
			}
		}()
	}
	compactCommand := command && nodekit.RuntimeCommandWord(text) == "/compact"
	var beforeSend *proto.Session
	if h.agent() == agyAgent && !command {
		if row, ok := h.row(id); ok {
			beforeSend = &row
		}
	}
	if sessionassistant.Interjects(ctx) && !command && !noOwnerData && !isInbox && !originChanged {
		native, err := n.steerRuntime(ctx, h, id, true)
		if err != nil {
			return "", err
		}
		turn.Steer = native
		if native && beforeSend != nil && beforeSend.Status == proto.StatusWorking {
			wrappedNote := "<persona-context>\n" + strings.TrimSpace(prompts.RenderInterject(prompts.Interject{Background: false})) + "\n</persona-context>"
			if turn.Context != "" {
				wrappedNote = strings.TrimSpace(turn.Context + "\n\n" + wrappedNote)
			}
			turn.Context = wrappedNote
		}
	}
	sentAt := time.Now()
	requestedSendMode := turn.Mode
	restoreTools := func() {}
	put := &runtimeDelivery{n: n, h: h, id: id, gen: roGen, capGen: roCapGen, readonly: roEnforce, state: roState, mode: requestedSendMode,
		effort: pickedEffort, modeExplicit: modeExplicit, keepsMode: deferOriginPersist, putOpeningOff: func(turn *agentexec.SendRequest) {
			deferOpening()
			restoreTools()
			turn.Supervision = new(nodeassistant.JoinOpeningSystemLayer(effFixed, policy, style, customPrompt, st.Opening().SkillList()))
			turn.Opening = cmp.Or(nodeassistant.RuntimeOpening(tellOpening, st.Opening(), cwd), turn.Opening)
		}}
	// Validate before arming telemetry or taking the agy in-flight slot so a fail-closed refusal leaves no bookkeeping.
	if err := put.admit(ctx, requestedSendMode); err != nil {
		return "", err
	}
	ttftGen := h.currentProfileGen()
	ttftKey := n.runtimeTrackKey(h, ttftGen, id)
	if !command {
		n.ttft.armOwned(ttftKey, h.serial, ttftGen, sentAt, "")
	}
	if ack := n.runtimeModeAckOf(id); requestedSendMode == "" || !ack.By(h) || ack.Mode() != requestedSendMode {
		n.setRuntimeModeAck(id, h, "") // a turn that may change the mode confirms nothing until the runtime answers (#25843)
	}
	n.invalidateRuntimeReadFlights(id)
	defer n.invalidateRuntimeReadFlights(id)
	h.writes.Sending(id, writeProfile, main, isAgy)
	if refreshed && nextOpening != nil {
		restoreTools = h.toolLists.Drop(id) // the runtime loads the session again (runtimeOpening): its MCP servers list the current tools
	}
	finishAgy := n.runtimes.agyWorkBegin(h, "session.send", id)
	target.ThroughRuntime(put, put.route(), isAgy, launcher, openingPending && canDefer, origin != originInbox && !noOwnerData && !router)
	said, err := target.Send(ctx, target.Binding(), turn)
	if put.refused != nil {
		finishAgy(err, false)
		if !command {
			n.ttft.disarmOwned(ttftKey, h.serial, ttftGen, sentAt)
		}
		return "", err
	}
	if put.bypassed {
		mode, turn.Mode = proto.ModeBypass, proto.ModeBypass
	} else if err == nil && router {
		if rErr := nodekit.CheckRouterSendResponse(said.PermissionMode, said.RouterIsolated); rErr != nil {
			finishAgy(rErr, false)
			n.closeUnattestedRuntimeSession(ctx, h, id)
			return "", rErr
		}
	} else if err == nil && useGuestPolicy {
		if pm := said.PermissionMode; pm != "" && pm != proto.ModeDefault {
			escErr := errors.New("guest runtime session escalated permission mode")
			finishAgy(escErr, false)
			if resumePendingGuest != nil {
				n.runtimes.releaseGuestStartRecForCall(resumePendingGuest, false, escErr)
				resumePendingGuest = nil
			}
			if isGuest {
				n.state.RevokeGuest(id, guestKind, "")
			}
			n.closeUnattestedRuntimeSession(ctx, h, id)
			return "", escErr
		}
	} else if err == nil && origin != originInbox && !noOwnerData && !router && h.agent() == agyAgent && requestedSendMode == "auto" && !n.enforceRuntimeDispatchReadonly(h, n.readonlySessionIDs(h, id)...) {
		if said.PermissionMode == proto.ModeBypass {
			mode = proto.ModeBypass
			put.goesBypass()
		}
	}
	finishAgy(err, false)
	if err == nil && !rotates && said.ContextReset {
		// The runtime started a new session although the node expected none (its record of the policy differed): the
		// next input carries everything again, so nothing the model needs stays lost.
		n.logf("assistant %s: the runtime reported a new session the node did not expect: the next message carries the full context", short(id))
		n.contextCompacted(id)
	}
	if sent := turn.Mode; err == nil && !isGuest && sent != "" && !n.enforceRuntimeDispatchReadonly(h, n.readonlySessionIDs(h, id)...) {
		n.setRuntimeModeAck(id, h, cmp.Or(said.PermissionMode, sent)) // the mode the runtime took this turn in (#25843)
	}
	if resumePendingOrigin != nil && (startedNew || !originChanged) {
		n.runtimes.releaseOriginStartRecForCall(resumePendingOrigin, err == nil && said.Queued(), err)
		resumePendingOrigin = nil
	}
	if resumePendingGuest != nil {
		n.runtimes.releaseGuestStartRecForCall(resumePendingGuest, err == nil && said.Queued(), err)
		resumePendingGuest = nil
	}
	if err == nil && origin == originInbox && !startedNew && originChanged && resumePendingOrigin != nil {
		if attestedID, attested := n.runtimes.abortOriginStartIfUnattested(resumePendingOrigin); !attested || attestedID != id {
			n.closeUnattestedRuntimeSession(ctx, h, id)
			return "", errors.New("antigravity inbox session failed origin re-attestation")
		}
	}
	if err = runtimeextras.NormalizeAgyPreExecError(isAgy, err, cmp.Or(launcher, agyAgent)); err != nil {
		n.logRuntimeSendErr(h, "session.send", id, err)
		if sessionexec.ConfirmedNotDelivered(err) {
			restoreTools() // it still runs on the stored opening
		}
		if origin == originInbox && !startedNew && originChanged && resumePendingOrigin != nil {
			if attestedID, attested := n.runtimes.abortOriginStartIfUnattested(resumePendingOrigin); attested && attestedID == id {
				n.closeUnattestedRuntimeSession(ctx, h, id)
			}
		}
		if runtimeextras.ReclaimFailedNewAgySession(startedNew && !known && isAgy, id, err, func(sid string) {
			releaseEnv()
			n.closeUnattestedRuntimeSession(ctx, h, sid)
			if n.state != nil {
				n.state.AbandonStart(sid)
			}
		}) {
			h.writes.Abandoned(id)
		}
		if !command && !maybeDelivered(err) {
			n.ttft.disarmOwned(ttftKey, h.serial, ttftGen, sentAt)
		}
		if isRPCError(err) {
			return "", n.localizeSupervisionRefusal(ctx, n.runtimeBackgroundRefusal(ctx, id, err))
		}
		return "", fmt.Errorf("%s: %w", h.label(), err)
	}
	if deferOriginPersist {
		if origin != originInbox {
			n.runtimes.demoteAttestedWorker(h, id)
		}
		n.state.ConfirmRuntimeOrigin(id, launcher, cwd, origin, originKnown)
		n.noteModes(id, mode, pickedEffort)
		n.writeModes(id, "", mode, pickedEffort, modeExplicit && origin != originInbox, false)
		if put.bypassed {
			n.setAutoDegraded(id, true)
		} else if modeExplicit && mode != "" && mode != "auto" {
			n.setAutoDegraded(id, false)
		}
	}
	bindCache(id)
	n.state.AcceptInput(id, previousStopAt, false, sessionassistant.HeldID(ctx))
	if h.agent() == agyAgent {
		n.clearAgyStopped(id, sentAt)
	}
	queued := said.Queued()
	h.writes.Sent(id, writeProfile, main, isAgy, queued, turn.Steer)
	if queued {
		if !command {
			n.ttft.disarmOwned(ttftKey, h.serial, ttftGen, sentAt)
		}
		sessionexec.MarkQueued(ctx, said.QueuedDurable)
	}
	if !compactCommand && !queued && (st.AwaitingFirstMessage() || beforeSend != nil) {
		n.noteRuntimeWorking(h, id, beforeSend)
	}
	nextOpening = nextOpening.WithToolList(h.toolLists.List(id), "") // a new revision loads the session again: no digest to compare
	if noOwnerData || nextOpening != nil && st.Opening().Equal(nextOpening) {
		nextOpening = nil
	}
	n.state.RuntimeDelivered(id, st, effectivePolicy(), nextOpening)
	commit()
	if compactCommand {
		// The runtime summarizes the conversation: the blocks it was told are gone, so the next message tells it everything
		// again, as after Persona's own compaction.
		n.explicitRuntimeContextCompacted(id, agyCompaction)
	}
	nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait) // as a Claude conversation's send: not the whole list's time
	return id, nil
}

// assistantSendResult builds the assistant.send answer: queued (the runtime holds the input behind its active turn;
// nil: this send cannot tell, left out), queued_durable, duplicate (a repeat answered with its first send's receipt:
// nothing new went in), and the permission_mode a runtime may have degraded to.
func (n *Node) assistantSendResult(id string, queued *sessionexec.QueueReceipt) map[string]any {
	res := map[string]any{"session_id": id}
	if queued != nil {
		res["queued"] = queued.Queued()
		if queued.Durable() {
			res["queued_durable"] = true
		}
		if queued.Replayed() {
			res["duplicate"] = true
		}
	}
	if id != "" {
		if n.codexAssistantTitle(id) != nil {
			res["codex_title"] = true
		}
		if m := n.assistantModeOf(id); m != "" {
			res["permission_mode"] = m
		}
		if runtimeSessionID(id) && n.guests(nil).Tools(id) != nil {
			res["guest_runtime"] = true
		}
	}
	return res
}

// assistantModeOf is the permission mode the conversation was last set to (session.modes, or a message's),
// falling back to the persisted session state after a node restart, "" none.
func (n *Node) assistantModeOf(id string) string {
	n.mu.Lock()
	mode := n.settings.Mode(id)
	n.mu.Unlock()
	if mode != "" || n.state == nil {
		return mode
	}
	st, _ := n.state.Get(id)
	return st.AppMode()
}

// assistantInterruptRuntime stops the turn of an assistant conversation a runtime runs; nothing when it is away.
func (n *Node) assistantInterruptRuntime(ctx context.Context, id string, sourceReason ...string) error {
	h, label, _ := n.runtimes.belongs(id)
	if h == nil {
		return n.runtimeAway(ctx, label)
	}
	_, err := n.interruptRuntimeTurn(ctx, h, id, false, nodekit.DefaultSourceReason(sourceReason, "assistant_interrupt", "stop")...)
	if err == nil {
		n.runtimes.revokeOriginStartsForSession(h, id)
		n.runtimes.revokeGuestStartsForSession(h, id)
	}
	return err
}

// sender is h's own driver, for a message.
func (h *runtimeConn) sender() agentexec.Sender {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.driverHello.Driver()
}

// closer is h's own driver, for a close.
func (h *runtimeConn) closer() agentexec.Closer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.driverHello.Driver()
}

// interruptRuntimeTurn stops just the turn, through h's own driver. Only an explicit Stop revokes startup authorizations.
func (n *Node) interruptRuntimeTurn(ctx context.Context, h *runtimeConn, id string, interactive bool, sourceReason ...string) (agentexec.InterruptOutcome, error) {
	if h != nil && h.quarantined() {
		return 0, runtimeextras.ErrRuntimeQuarantined(h.label())
	}
	if _, err := n.runtimes.checkDispatchCtx(h, id, isAgyDesktopSessionID(id), runtimeDispatchFrom(ctx)); err != nil {
		return 0, err
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeCallTimeout)
	defer cancel()
	n.invalidateRuntimeReadFlights(id)
	defer n.invalidateRuntimeReadFlights(id)
	source, reason := nodekit.ResolveInterruptMeta(interactive, sourceReason...)
	n.logf("runtime %s session.interrupt (session=%s, source=%s, reason=%s, interactive=%v)", h.id(), id, source, reason, interactive)
	h.mu.Lock()
	driver := h.driverHello.Driver()
	h.mu.Unlock()
	finishAgy := n.runtimes.agyWorkBegin(h, "session.interrupt", id)
	outcome, err := driver.Interrupt(cctx, agentexec.SessionBinding(id), agentexec.InterruptRequest{Interactive: interactive, Source: source, Reason: reason})
	finishAgy(err, outcome == agentexec.InterruptSettled)
	return outcome, err
}

// closeUnattestedRuntimeSession immediately terminates a runtime session that failed origin attestation or
// self-escalated permissions, clearing any bound worker PID so no turn or MCP call can use it.
func (n *Node) closeUnattestedRuntimeSession(ctx context.Context, h *runtimeConn, id string) (err error) {
	if id == "" {
		return nil
	}
	if n.runtimes != nil {
		n.runtimes.revokeOriginStartsForSession(h, id)
		n.runtimes.revokeGuestStartsForSession(h, id)
	}
	if h != nil && h.peer != nil {
		n.logf("runtime %s session.close (session=%s, source=startup_rollback, reason=unattested_session)", h.id(), id)
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, err = h.closer().Close(cctx, agentexec.SessionBinding(id), agentexec.CloseRequest{Source: "startup_rollback", Reason: "unattested_session"})
	}
	if n.runtimes != nil {
		n.runtimes.clearAttestedWorker(h, id)
	}
	return err
}

// runtimeStartWith starts a session on h with params (cwd and the rest) and lists it right away (runtimeStart).
func (n *Node) runtimeStartWith(ctx context.Context, h *runtimeConn, params map[string]any) (*proto.Session, error) {
	s, _, err := n.runtimeStartWithAck(ctx, h, params, nil, "", 0, 0, nil)
	return s, err
}
func (n *Node) runtimeStartWithAck(ctx context.Context, h *runtimeConn, params map[string]any, visitorBefore map[string]bool, roLauncher string, roGen, roCapGen uint64, onROAccepted func(*proto.Session)) (*proto.Session, bool, error) {
	cctx, cancel := context.WithTimeout(ctx, runtimeStartBudget)
	defer cancel()
	callParams := maps.Clone(params)
	if callParams == nil {
		callParams = map[string]any{}
	}
	if ms := runtimeextras.RuntimeStartTimeoutMS(cctx); ms > 0 {
		callParams["timeout_ms"] = ms
	}
	startGen := h.currentProfileGen()
	given, _ := callParams["session_id"].(string)
	cwd, _ := callParams["cwd"].(string)
	defer n.runtimes.underWay.Begin(h.id(), given)()
	startCapGen := h.currentCapGen()
	enforceRO := callParams["enforce_readonly"] == true || callParams["readonly_sandbox"] != nil
	var start runtimebind.Start
	roSucceeded, roFinalID := false, ""
	if enforceRO {
		var ok bool
		start, ok = n.runtimes.beginReadonlyStart(h, func() bool {
			return h.currentProfileGen() == cmp.Or(roGen, startGen) && h.currentCapGen() == cmp.Or(roCapGen, startCapGen) && (roLauncher == "" && n.runtimeSupportsEnforcedReadonly(h) || roLauncher != "" && n.runtimeSupportsEnforcedReadonlyForLauncher(h, roLauncher))
		})
		if !ok {
			return nil, false, readonlyStartUnsupported()
		}
		defer func() { n.runtimes.finishReadonlyStart(start, roSucceeded, roFinalID) }()
	}
	answered, err := n.startVisitorAs(ctx, h, visitorBefore, given, cwd, "")
	if err != nil {
		return nil, false, err
	}
	var raw json.RawMessage
	if err := h.peer.Call(cctx, "session.start", callParams, &raw); err != nil {
		return nil, false, answered("", err)
	}
	sess, isolated, err := nodekit.DecodeRuntimeStartReply(raw)
	if err = cmp.Or(err, answered(sess.SessionID, nil)); err != nil {
		return nil, false, err
	}
	if visitorBefore != nil && h.agent() == piAgent {
		if err := assistantguest.ClaimVisitor(n.state, sess.SessionID, visitorBefore, recordwire.VisitorStart{}, runtimeIDRe.MatchString(sess.SessionID)); err != nil {
			return nil, false, err
		}
	}
	if !enforceRO {
		s, err := n.listStartedAtGen(h, startGen, sess, "")
		return s, isolated, err
	}
	roFinalID = runtimeextras.StartTaintCandidateID(sess.SessionID, nil, runtimeIDRe.MatchString, n.readonlyExcludedID(h, start))
	if start.AlreadyOwned(sess.SessionID) {
		return nil, false, readonlyStartUnsupported()
	}
	if sess.PermissionMode != "" && sess.PermissionMode != proto.ModeDefault {
		return nil, false, readonlyStartUnsupported()
	}
	if sess.StartError != "" {
		return nil, false, fmt.Errorf("%s: %s", h.label(), sess.StartError)
	}
	s, err := n.listStartedAtGenWith(h, cmp.Or(roGen, startGen), cmp.Or(roCapGen, startCapGen), start, false, false, sess, "", onROAccepted)
	if err != nil {
		return nil, false, err
	}
	roSucceeded, roFinalID = true, s.SessionID
	return s, isolated, nil
}
func (n *Node) runtimeInstructionsWithTools(cwd, memDir string, memoryTools bool) string {
	return nodeassistant.RuntimeInstructionsWithTools(w123GateDeps{n}, cwd, memDir, memoryTools, nodeassistant.OneMemory(cwd) && n.primaryMemoryWriter(context.Background()))
}

// assistantRuntimeSkillsForSend refreshes skills only while this process still has the prepare's connector state.
// After a restart, disk state can prove only the instruction fallback; running a full sync then would treat forgotten
// connectors as signed out and remove their skills before the manager's next prepare.
func (n *Node) assistantRuntimeSkillsForSend(cwd string) {
	nodeassistant.AssistantRuntimeSkillsForSend(w123GateDeps{n}, cwd)
}

// assistantRuntimeSkills puts the assistant's skills where agent runtimes look for a project's (<cwd>/.agents/skills),
// beside Claude's (.claude/skills, assistantLarkEnv).
func (n *Node) assistantRuntimeSkills(cwd string) {
	nodeassistant.AssistantRuntimeSkills(w123GateDeps{n}, cwd)
}

// gateScript finds a command gate's skill in this runtime view, the owner's skills, or the main assistant.
func (n *Node) gateScript(cwd string, g *proto.CommandGate) string {
	if g == nil {
		return ""
	}
	return assistantskills.GateScript(cwd, assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant"), assistantskills.UserDir(), g.Script)
}

// gateTool is the command gate offering the runtime tool name, nil when none does.
func (n *Node) gateTool(name string) *proto.CommandGate {
	return nodeassistant.GateTool(w123GateDeps{n}, name)
}

// gateTools are the runtime tools of the command gates whose skill is on this machine (the user's skills, or already
// in the assistant's directory).
func (n *Node) gateTools() []proto.Tool {
	return nodeassistant.GateTools(w123GateDeps{n})
}

// assistantGateTool runs a gated command for an assistant conversation on a runtime: the gate decides first, as for a
// Bash call of Claude's or a local assistant_environment runtime's (larkCheckOutcome: reads go, writes are confirmed on
// the phone with editable text for eligible proxy-authenticated send/reply calls, the configured rules deny), then the
// skill's script runs here with the gate's credentials in its environment only.
func (n *Node) assistantGateTool(ctx context.Context, g *proto.CommandGate, session string, raw json.RawMessage) proto.ToolResult {
	return nodeassistant.AssistantGateTool(ctx, w123GateDeps{n}, g, session, raw)
}

func fileExists(p string) bool {
	return runtimeextras.FileExists(p, nil)
}
func transcriptFileExistsIn(p string, pass *listFS) bool {
	return runtimeextras.FileExists(p, pass.pathPresence)
}

// w123GateDeps adapts the node's state, skill mutex and Lark gate machinery to
// the node/assistant gate-tool port. The core keeps the tool policy; the root
// keeps credential leases, the phone outcome type and process preparation.
type w123GateDeps struct{ n *Node }

func (d w123GateDeps) BaseEnv() []string {
	return withoutEnv(os.Environ(), []string{categoriesEnv, categoriesFileEnv})
}
func (d w123GateDeps) PrepareCommand(cmd *exec.Cmd) {
	killGroupOnCancel(cmd)
	osproc.MSYSCmdLine(cmd)
}
func (d w123GateDeps) Lark(ctx context.Context) proto.AssistantLark { return d.n.assistantLark(ctx) }
func (d w123GateDeps) GateScript(cwd string, g *proto.CommandGate) string {
	return d.n.gateScript(cwd, g)
}
func (d w123GateDeps) StateCwd(session string) string {
	st, _ := d.n.state.Get(session)
	return st.Cwd()
}
func (d w123GateDeps) Home() string { return d.n.home }
func (d w123GateDeps) LarkEnv(cwd, session string) ([]string, func()) {
	return d.n.assistantLarkEnv(cwd, session)
}
func (d w123GateDeps) RuntimeTitle(session string) (string, bool) {
	if row, _, ok := d.n.runtimes.rowOf(session); ok {
		return row.Title, true
	}
	return "", false
}
func (d w123GateDeps) EditableCall(cfg proto.AssistantLark, command, cwd string) (any, string, bool) {
	call, _, original, editable := d.n.editableLarkCall(cfg, command, cwd)
	return call, original, editable
}
func (d w123GateDeps) CheckOutcome(ctx context.Context, session, cwd, command string, ix proto.Interaction) (nodeassistant.LarkGateOutcome, error) {
	out, err := d.n.larkCheckOutcome(ctx, session, cwd, command, ix)
	if err != nil {
		return nodeassistant.LarkGateOutcome{}, err
	}
	return nodeassistant.NewLarkGateOutcome(out.decision, out.reason, out.userNote,
		out.editedText, out.editedFrom, out.card, out.pending, out.dismiss, out.userDenied), nil
}
func (d w123GateDeps) ApplyEdit(ctx context.Context, cfg proto.AssistantLark, session string, card proto.LarkLetThrough, call any, edited string) error {
	return d.n.applyLarkProxyEdit(ctx, cfg, session, card, call.(larkgate.LarkCall), edited)
}
func (d w123GateDeps) DirectoryPrepared(cwd string) bool { return d.n.assistantDirectoryPrepared(cwd) }
func (d w123GateDeps) InstructionPrepared(cwd string) bool {
	return d.n.assistantInstructionDirectoryPrepared(cwd)
}
func (d w123GateDeps) SyncSkillDir(cwd, target string) { d.n.syncRuntimeSkillDir(cwd, target) }
func (d w123GateDeps) LockSkills()                     { d.n.assistantState.assistantSkillsMu.Lock() }
func (d w123GateDeps) UnlockSkills()                   { d.n.assistantState.assistantSkillsMu.Unlock() }
func (d w123GateDeps) Logf(format string, args ...any) { d.n.logger.Printf(format, args...) }
func (d w123GateDeps) RandHex(n int) string            { return randHex(n) }
