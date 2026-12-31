package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/runtimebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// runtimeOf is the runtime that runs launcher name in a terminal host's start: the one offering it, unless the login
// shell or a launcher kept in Persona has that name. Those run instead, as that host's pickers list them under the
// name: a managed launcher made from a Paseo provider of the same name is started with personad launch, not through
// Paseo. nil when no runtime runs it. Where every start goes to an engine runtime that runs only its own launchers
// (Paseo with caps.same_kind) its provider of that name runs instead, whatever else has it: runtimeOfIn. Engine
// runtimes this machine does not enable never offer launchers (runtimeRegistry.hostOff), so they cannot take a name
// from an enabled runtime.
func (n *Node) runtimeOf(name string) *runtimeConn {
	if strings.HasPrefix(name, agyProfilePrefix) {
		if n.runtimes != nil {
			h := n.runtimes.launcherRuntime(agyAgent)
			if n.isBuiltinAgyRuntime(h) || (h != nil && h.localAgyRuntime()) {
				return h
			}
		}
		return nil
	}
	if shellLauncherNames()[name] {
		return nil
	}
	if _, managed := n.managed.Launcher(name); managed {
		return nil
	}
	return n.runtimes.launcherRuntime(name)
}

// engineHostOff: runtime is an engine host (Paseo, Cindy) this machine does not enable. Its providers start nothing
// here and are not listed (launchers.list), even while its runtime is connected.
func (n *Node) engineHostOff(runtime string) bool {
	_, engine := engineRuntimes[runtime]
	return engine && !n.hostEnabled(runtime)
}

// startRuntime is the runtime a terminal host's start with launcher name goes to, and the model it starts with when
// the form chose none: runtimeOf, or the runtime's own agy launcher for a managed Antigravity launcher, whatever its
// name. Checks about an agent already in a terminal (a launcher switch) ask here; a new start asks startRuntimeIn.
// nil when the start is not a runtime's.
func (n *Node) startRuntime(name string) (h *runtimeConn, model string) {
	if strings.HasPrefix(name, agyProfilePrefix) {
		return n.runtimeOf(name), ""
	}
	if h = n.runtimeOf(name); h != nil {
		return h, ""
	}
	if m, ok := n.managed.Launcher(name); ok && companionAgent(m.AgentType()) && !shellLauncherNames()[name] {
		return n.runtimes.launcherRuntime(m.AgentType()), m.Model
	}
	return nil, ""
}

// runtimeStart starts a session in the runtime a start in ctx with the launcher goes to (startRuntimeIn: on a host
// whose engine runtime runs only its own launchers, that runtime for every name it offers); false when none does.
func (n *Node) runtimeStart(ctx context.Context, p runtimeStartParams) (*proto.Session, *proto.StartInstead, error, bool) {
	h, model := n.startRuntimeIn(ctx, p.Launcher)
	if strings.HasPrefix(p.Launcher, agyProfilePrefix) && h == nil {
		return nil, nil, errors.New("agy-profile: a local Antigravity companion is required"), true
	}
	if h == nil || n.usesAgyPane(ctx, p.Launcher, p.AgentType) {
		return nil, nil, nil, false
	}
	if p.Model == "" {
		p.Model = model
	}
	s, instead, err := n.runtimeStartOn(ctx, h, p)
	return s, instead, err, true
}

const runtimeStartBudget = nodeproto.SessionStartSeconds * time.Second

func (n *Node) checkReadonlySessionIDReplayRoute(ctx context.Context, host, launcher, agentType, id string) error {
	if n == nil || n.runtimes == nil || id == "" {
		return nil
	}
	ids := n.readonlySessionIDs(nil, id)
	boundRT, _, dispatch, _, conflict := n.readonlyBindingForSessionIDs(ids...)
	if n.runtimes.isPendingReadonly(ids...) || conflict {
		return readonlyStartUnsupported()
	}
	owner, _, known := n.runtimes.belongs(id)
	expectedRT, needsTarget := runtimeextras.ReadonlyReplayExpectedRuntime(boundRT, dispatch, known, owner != nil && owner.externalEnforcedReadonlyRuntime(), owner.id)
	if !needsTarget {
		return nil
	}
	routeCtx := withStartHost(ctx, host)
	if n.usesAgyPane(routeCtx, launcher, agentType) {
		return readonlyStartUnsupported()
	}
	target, _ := n.startRuntimeIn(routeCtx, launcher)
	currentOwner := n.runtimes.ownerOf(id)
	if target == nil || !runtimeextras.ReplayRouteAllowed(expectedRT, target.id(), currentOwner == nil || currentOwner == target) {
		return readonlyStartUnsupported()
	}
	return nil
}
func (n *Node) checkReadonlyResumeHost(host, id string) error {
	if n == nil || id == "" || n.runtimes == nil {
		return nil
	}
	if n.runtimes.isPendingReadonly(n.readonlySessionIDs(nil, id)...) {
		return readonlyStartUnsupported()
	}
	if host != "" && n.enforcedReadonlyRuntimeOf(id) != "" && !runtimeextras.ReadonlyResumeHostAllowed(host, n.enforcedReadonlyRuntimeOf(id), engineRuntimes[host] != "") {
		return readonlyStartUnsupported()
	}
	return nil
}
func (n *Node) readonlyResumeRecordConflict(ctx context.Context, id string, st record.View, target *runtimeConn, p runtimeStartParams) bool {
	launcher := cmp.Or(p.Launcher, st.Launcher())
	transcript, targetRuntimeID, ownedTranscript := n.transcriptPath(id), "", ""
	if target != nil {
		targetRuntimeID = target.id()
		target.mu.Lock()
		ownedTranscript = target.transcripts[id]
		target.mu.Unlock()
	}
	return runtimeextras.ReadonlyResumeRecordBlocked(st.EngineRuntime(), targetRuntimeID, target != nil, st.Pane(), n.usesAgyPane(ctx, launcher, p.AgentType), transcript, ownedTranscript)
}
func (n *Node) runtimeResume(ctx context.Context, p runtimeStartParams) (*proto.Session, *proto.StartInstead, error, bool) {
	if p.Resume == "" || n.state == nil || n.runtimes == nil {
		return nil, nil, nil, false
	}
	id := p.Resume
	st, _ := n.state.Get(id)
	enforcedRT := n.enforcedReadonlyRuntimeOf(id)
	if n.runtimes.isPendingReadonly(n.readonlySessionIDs(nil, id)...) {
		return nil, nil, readonlyStartUnsupported(), true
	}
	if _, onEngine := engineRuntimes[n.startKind(ctx)]; onEngine && enforcedRT == "" {
		return nil, nil, nil, false
	}
	if enforcedRT != "" {
		if ex := n.exclusiveRuntime(ctx); ex != nil {
			if _, own := ex.launcherNamed(cmp.Or(p.Launcher, st.Launcher())); own {
				return nil, nil, readonlyStartUnsupported(), true
			}
		}
	}
	b := n.runtimes
	h, _, known := b.belongs(id)
	if h != nil {
		if _, engine := engineRuntimes[h.id()]; engine {
			if enforcedRT != "" {
				return nil, nil, readonlyStartUnsupported(), true
			}
			return nil, nil, nil, false
		}
	}
	external := h != nil && h.externalEnforcedReadonlyRuntime()
	if enforcedRT != "" {
		launcher := cmp.Or(p.Launcher, st.Launcher())
		b.mu.Lock()
		owner := b.owner[id]
		target := owner
		if target == nil {
			target = b.byRuntime(enforcedRT)
		}
		b.mu.Unlock()
		ownerRuntime := ""
		if owner != nil {
			ownerRuntime = owner.id()
		}
		if target == nil || n.readonlyResumeRecordConflict(ctx, id, st, target, p) {
			return nil, nil, readonlyStartUnsupported(), true
		}
		_, engine := engineRuntimes[target.id()]
		if !runtimeextras.ReadonlyResumeBindingAllowed(enforcedRT, target.id(), target.agent(), ownerRuntime, owner != nil, st.EnforceReadonlyOSSandbox(), target.agySandboxSentLocked(), n.runtimeSupportsEnforcedReadonlyForLauncher(target, launcher), engine, companionAgent(enforcedRT) && n.usesAgyPane(ctx, launcher, p.AgentType)) {
			return nil, nil, readonlyStartUnsupported(), true
		}
		p.Launcher = launcher
		return n.runtimeResumeOn(ctx, target, p, st)
	}
	switch runtimeextras.ResumeRoute(enforcedRT, known && h != nil, p.EnforceReadonly, st.DispatchReadonly(), external) {
	case "owner":
		if n.readonlyResumeRecordConflict(ctx, id, st, h, p) {
			return nil, nil, readonlyStartUnsupported(), true
		}
		return n.runtimeResumeOn(ctx, h, p, st)
	}
	if !known && (p.EnforceReadonly || st.DispatchReadonly()) && p.Launcher != "" && st.EngineRuntime() == "" && st.Pane() == "" && n.transcriptPath(id) == "" {
		target, model := n.startRuntimeIn(ctx, p.Launcher)
		if target == nil || target.traits().readonlySandbox || !target.externalEnforcedReadonlyRuntime() || n.usesAgyPane(ctx, p.Launcher, p.AgentType) {
			return nil, nil, nil, false
		}
		if n.readonlyResumeRecordConflict(ctx, id, st, target, p) {
			return nil, nil, readonlyStartUnsupported(), true
		}
		p.Model = cmp.Or(p.Model, model)
		return n.runtimeResumeOn(ctx, target, p, st)
	}
	return nil, nil, nil, false
}
func (n *Node) runtimeResumeOn(ctx context.Context, h *runtimeConn, p runtimeStartParams, st record.View) (*proto.Session, *proto.StartInstead, error, bool) {
	p.Launcher, p.Cwd = cmp.Or(p.Launcher, st.Launcher()), cmp.Or(p.Cwd, st.Cwd())
	launcherKnown := true
	if p.Launcher != "" {
		if _, launcherKnown = h.runs().launcher(n, p.Launcher); !launcherKnown {
			_, launcherKnown = h.launcherNamed(p.Launcher)
		}
	}
	h.mu.Lock()
	canStart := h.hello.Caps.Start
	h.mu.Unlock()
	_, engine := engineRuntimes[h.id()]
	sandboxed := h.traits().readonlySandbox
	if !runtimeextras.ReadonlyResumeStartAllowed(launcherKnown, canStart, engine, st.EnforceReadonlyRuntime() != "", st.EnforceReadonlyRuntime() == h.id(), st.EnforceReadonlyOSSandbox() == sandboxed && (!st.EnforceReadonlyOSSandbox() || h.agySandboxSentLocked()), n.runtimeSupportsEnforcedReadonlyForLauncher(h, p.Launcher)) {
		return nil, nil, readonlyStartUnsupported(), true
	}
	p.EnforceReadonly = true
	s, instead, err := n.runtimeStartOn(ctx, h, p)
	return s, instead, err, true
}
func (n *Node) readonlyStartReplayDecision(h *runtimeConn, p runtimeStartParams) (bool, error) {
	if p.Resume != "" || p.SessionID == "" || n == nil || n.runtimes == nil {
		return false, nil
	}
	ids := n.readonlySessionIDs(h, p.SessionID)
	_, boundRT, _, dispatch, conflict, _ := n.readonlyCallBinding(h, p.SessionID)
	enforce, reject := runtimeextras.ReadonlySessionIDReplayDecision(n.runtimes.isPendingReadonly(ids...), conflict, boundRT, h.id(), dispatch)
	if reject {
		return false, readonlyStartUnsupported()
	}
	return enforce, nil
}
func (n *Node) readonlyStartIDsBlocked(h *runtimeConn, protected bool, ids ...string) bool {
	return runtimeextras.AnyBlockedID(ids, func(id string) bool {
		roIDs := n.readonlySessionIDs(h, id)
		if n.runtimes.isPendingReadonly(roIDs...) {
			return true
		}
		boundRT, _, dispatch, _, conflict := n.readonlyBindingForSessionIDs(roIDs...)
		if conflict || (boundRT != "" && boundRT != h.id()) {
			return true
		}
		if (protected || boundRT != "" || dispatch) && n.runtimes.ownerOf(id) != nil && n.runtimes.ownerOf(id) != h {
			return true
		}
		return false
	})
}

func (h *runtimeConn) enforcedReadonlyMode(launcher string) string {
	l, _ := h.launcherNamed(cmp.Or(launcher, h.helloLauncher()))
	return secgate.EnforcedReadonlyMode(h.agent(), l.PermissionModes)
}

// runtimeStartOn starts a session in runtime h (session.start): the directory, the first message, the launcher picked
// and what the form chose with it (model, permission mode, effort), the kind of agent a launcher it does not have
// starts (agent_type, caps.same_kind), the session to continue. Fields are sent only when set: a runtime that knows
// none of them still starts its own way. Its answer is the session and what it was asked for and does not run with
// (instead: a runtime that runs only its own launchers says it), nil when it runs as asked.
func (n *Node) runtimeStartOn(ctx context.Context, h *runtimeConn, p runtimeStartParams) (*proto.Session, *proto.StartInstead, error) {
	if h.quarantined() {
		return nil, nil, runtimeextras.ErrRuntimeQuarantined(h.label())
	}
	targetID := cmp.Or(p.Resume, p.SessionID)
	_, boundRT, _, boundDispatch, _, boundLauncher := n.readonlyCallBinding(h, targetID)
	hasStickyBinding := boundRT != ""
	replayReadonly, replayErr := n.readonlyStartReplayDecision(h, p)
	if replayErr != nil {
		return nil, nil, replayErr
	}
	if n.readonlyStartIDsBlocked(h, p.EnforceReadonly || hasStickyBinding || boundDispatch, p.SessionID, p.Resume) {
		return nil, nil, readonlyStartUnsupported()
	}
	visitor, checkErr := n.sessionFlags().CheckAgentVisitor(ctx, n.guests(nil), p.Resume, p.SessionID, p.Cwd, p.Visitor, n.awaitStateLoaded)
	if checkErr != nil {
		return nil, nil, checkErr
	}
	piStart := visitor && p.Resume == "" && (p.Launcher == "pi-web" || p.Launcher == piAgent || h.agent() == piAgent)
	if piStart && (!h.canPreparePiVisitor(p.Launcher) || p.Prompt != "" || len(p.Images) > 0) {
		return nil, nil, nodekit.ErrVisitorMismatch
	}
	visitorIsolated := visitor && n.runtimeSupportsGuest(h)
	if err := nodekit.VisitorRefused(ctx, visitor, visitorIsolated, h.traits().isolatesVisitors, p.Resume != "" || piStart); err != nil {
		return nil, nil, err
	}
	before := n.sessionsBefore(visitor)
	if visitorIsolated {
		p.PermissionMode, p.EnforceReadonly, p.Orchestrator = proto.ModeDefault, false, nil
	}
	enforcedResume := hasStickyBinding || (p.Resume != "" && n.enforcedReadonlyRuntimeOf(p.Resume) != "")
	_, isEngineRuntime := engineRuntimes[h.id()]
	h.mu.Lock()
	capsReadonly, startCapGen := h.hello.Caps.Readonly, h.capGen
	h.mu.Unlock()
	startGen := h.currentProfileGen()
	_, discoveredWrapper := discoveredAgyWrapperEnv(p.Launcher)
	launcherAgent, launcherKnown := h.launcherIdentity(p.Launcher)
	if !launcherKnown {
		if own, ok := h.runs().launcher(n, p.Launcher); ok {
			launcherAgent, launcherKnown = own, true
		}
	}
	wantEnforceRO, enforceRO, rejectRO := runtimeextras.ResolveReadonlyStart(p.EnforceReadonly, enforcedResume, boundDispatch, replayReadonly, isEngineRuntime, h.isDaemon(), p.Launcher != "", launcherKnown, n.runtimeSupportsEnforcedReadonlyForLauncher(h, p.Launcher), p.PermissionMode, capsReadonly, h.agent(), launcherAgent, p.Launcher, boundLauncher, h.externalEnforcedReadonlyRuntime(), p.Shell, discoveredWrapper)
	if rejectRO {
		return nil, nil, readonlyStartUnsupported()
	}
	if enforceRO {
		p.EnforceReadonly, p.PermissionMode = true, h.enforcedReadonlyMode(p.Launcher)
	} else if wantEnforceRO && isEngineRuntime && !h.isDaemon() {
		p.PermissionMode, p.EnforceReadonly = proto.ModePlan, true
	}
	if !runtimeextras.PlanStartReadonlyAllowed(p.PermissionMode, capsReadonly) {
		return nil, nil, readonlyStartUnsupported()
	}
	// A remote companion owns its filesystem. For a fresh local start, check the
	// requested directory on this node before the companion can spawn a worker.
	if p.Resume == "" && p.Cwd != "" && h.traits().localStore && !h.remoteAgent() && !h.isDaemon() {
		w, err := n.taskDirectory(p.Cwd)
		if err != nil {
			return nil, nil, startDirectoryRefusal(p.Cwd, err)
		}
		p.Cwd = w.Cwd
	}
	if p.AgentType != "" && !sameKind(h) && h.id() != t3code.RuntimeID {
		// only a runtime that runs a launcher it lacks by its kind is told the kind, and T3 Code's bridge, which picks
		// its provider by it
		p.AgentType = ""
	}
	ctx, cancel := context.WithTimeout(ctx, runtimeStartBudget)
	defer cancel()
	p.Model, p.Effort = h.runs().modelEffort(n, p.Launcher, p.Model, p.Effort)
	var prevTaskState record.View
	if p.Resume != "" && n.state != nil {
		prevTaskState, _ = n.state.Get(p.Resume)
	}
	wirePrompt, wireTaskInstructions, effectiveTaskInstructions, taskChannel, trackTaskState, taskErr := nodekit.ResolveRuntimeTaskInstructions(ctx, p.Prompt, p.TaskInstructions, p.TaskAttachments, p.Resume, p.ContinueFollowUp, h.supportsTaskInstructions() && !visitorIsolated, prevTaskState.TaskInstructions(), prevTaskState.TaskInstructionChannel())
	if taskErr != nil {
		return nil, nil, taskErr
	}
	params := runtimeextras.BuildRuntimeStartParams(p.Cwd, wirePrompt, p.Launcher, p.Model, p.PermissionMode, p.Effort, p.Title, p.WorkspaceID, p.Resume, p.SessionID, p.AgentType, p.ClientMsgID, p.Images, p.Shell, p.OpenElsewhere, p.DeferMCP, p.EnforceReadonly || enforceRO)
	if wireTaskInstructions != "" {
		params["task_instructions"] = wireTaskInstructions
	}
	inputSession := p.SessionID
	if p.Resume == "" && h.reportsInput() && inputSession == "" {
		inputSession = newUUID()
	}
	expectedPlainID := cmp.Or(p.Resume, p.SessionID)
	account, err := h.runs().startOptions(ctx, n, h, p, cmp.Or(inputSession, p.Resume), enforceRO, params)
	if err != nil {
		return nil, nil, err
	}
	var res struct {
		Session                  json.RawMessage     `json:"session"`
		Instead                  *proto.StartInstead `json:"instead"`
		TaskInstructionsFallback bool                `json:"task_instructions_fallback,omitempty"`
	}
	if b := localws.LaunchFrom(ctx); b != nil {
		h.mu.Lock()
		supported := h.hello.Caps.BackendWorkspaceRoot
		h.mu.Unlock()
		if !supported && !b.TaskDispatch() {
			return nil, nil, refusal("backend_workspace_unsupported", "This runtime cannot start in a prepared task directory.", nil)
		}
		if supported {
			params["backend_workspace_root"] = true
		}
		if err := b.BeforeDispatch(p.SessionID); err != nil {
			return nil, nil, err
		}
	}
	// The ordinary runtime inventory is self-reported. Authorize protected
	// input only for a fresh session ID chosen here or supplied by the manager.
	var binding *runtimeInputBinding
	if p.Resume == "" && h.reportsInput() {
		if runtimeIDRe.MatchString(inputSession) && !n.hasOwnSession(inputSession) && !n.isAssistantSession(inputSession) {
			binding = n.runtimes.beginInputStart(h, inputSession)
			if binding != nil {
				params["session_id"], params["input_binding"] = inputSession, binding.proof
				expectedPlainID = inputSession
				defer n.runtimes.finishInputStart(inputSession, binding)
			}
		}
	}
	var start runtimebind.Start
	var startAllowed bool
	var roPredictedIDs []string
	roStartOK, roStartID := false, ""
	allowDispatchRO := wantEnforceRO && !enforceRO
	b := n.runtimes
	if enforceRO {
		roPredictedIDs = runtimeextras.AppendUniqueNonEmpty(runtimeextras.AppendUniqueNonEmpty(n.readonlySessionIDs(h, p.Resume), n.readonlySessionIDs(h, p.SessionID)...), n.readonlySessionIDs(h, inputSession)...)
		allowRO := func() bool {
			requestedLauncher := cmp.Or(p.Launcher, h.helloLauncher())
			return runtimeextras.ReadonlyStartWindowForIDs(h.currentProfileGen(), h.currentCapGen(), startGen, startCapGen, b.roStarts.Pending, n.readonlyBindingForSessionIDs, n.readonlyLauncherForIDs, n.trustedSandboxSessionIDs, roPredictedIDs, []string{p.Resume, p.SessionID, inputSession}, h.id(), account.sandboxed, h.traits().readonlySandbox, h.agySandboxSentLocked(), runtimeextras.OtherOwner(b.owner, h, p.SessionID, p.Resume, inputSession), requestedLauncher, n.runtimeSupportsEnforcedReadonlyForLauncher(h, requestedLauncher))
		}
		if start, startAllowed = b.beginReadonlyStart(h, allowRO, roPredictedIDs...); !startAllowed {
			return nil, nil, readonlyStartUnsupported()
		}
		defer func() { b.finishReadonlyStart(start, roStartOK, roStartID) }()
	} else {
		plainIDs := runtimeextras.AppendUniqueNonEmpty(runtimeextras.AppendUniqueNonEmpty(n.readonlySessionIDs(h, p.Resume), n.readonlySessionIDs(h, p.SessionID)...), n.readonlySessionIDs(h, expectedPlainID)...)
		plainStillWritable := func() bool {
			return runtimeextras.PlainStartAllowed(h.currentProfileGen(), h.currentCapGen(), startGen, startCapGen, b.roStarts.Pending, n.readonlyBindingForSessionIDs, plainIDs, allowDispatchRO, n.trustedSandboxSessionIDs, p.Resume, p.SessionID, expectedPlainID)
		}
		if start, startAllowed = b.beginPlainStart(h, expectedPlainID, plainIDs, plainStillWritable); !startAllowed {
			return nil, nil, readonlyStartUnsupported()
		}
	}
	sentAt := time.Now()
	if p.SessionID != "" && wirePrompt != "" {
		n.ttft.armOwned(n.runtimeTrackKey(h, startGen, p.SessionID), h.serial, startGen, sentAt, "")
	}
	if ms := runtimeextras.RuntimeStartTimeoutMS(ctx); ms > 0 {
		params["timeout_ms"] = ms
	}
	var pendingGuest *runtimereg.PendingToken[*runtimeConn]
	if visitorIsolated {
		visitorTools := assistantguest.VisitorRuntimeTools(n.discoverMCP, ctx, cmp.Or(p.Resume, p.SessionID), false)
		pendingGuest = n.beginRuntimeGuestPolicy(h, params, sessionassistant.GuestVisitor, visitorTools, cmp.Or(p.Launcher, agyAgent), p.Cwd, assistantguest.VisitorAgentRoom, p.Resume, true)
		pendingGuest.SetVisitorBinding(nodekit.ConfirmVisitor(ctx, n.peer))
		defer n.runtimes.abortGuestStart(pendingGuest)
	}
	// A workspace retry relies on the durable launch receipt. Keep its lock
	// briefly after cancellation so a crossed success or refusal can settle it.
	grace := runtimeextras.BackendStartGrace(localws.LaunchFrom(ctx) != nil)
	defer n.runtimes.underWay.Begin(h.id(), p.SessionID)()
	answered, err := n.startVisitorAs(ctx, h, before, p.SessionID, p.Cwd, p.Launcher)
	if err != nil {
		return nil, nil, localws.LaunchFrom(ctx).NotDispatched(err)
	}
	if err := h.peer.CallWithCancelGrace(ctx, "session.start", params, &res, grace); err != nil {
		_ = answered("", err)
		assistantguest.Abort(n.guests(nil), n.runtimes, ctx, h, pendingGuest, "", n.closeUnattestedRuntimeSession)
		if account.scope != "" && account.session != p.SessionID && account.session != p.Resume {
			n.existingSourceProxy().ReleaseScope(account.scope)
		}
		if grace > 0 && (errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)) {
			return nil, nil, refusal("backend_workspace_start_refused", err.Error(), nil)
		}
		if p.SessionID != "" && wirePrompt != "" && !maybeDelivered(err) {
			n.ttft.disarmOwned(n.runtimeTrackKey(h, startGen, p.SessionID), h.serial, startGen, sentAt)
		}
		n.logf("runtime %s session.start failed (reason=%s)", h.id(), creationFailureReason(err))
		return nil, nil, h.runs().callError(err, p.Launcher)
	}
	var s proto.Session
	var row struct {
		Transcript string `json:"transcript"`
	}
	if len(res.Session) > 0 {
		if err := json.Unmarshal(res.Session, &s); err != nil {
			return nil, nil, fmt.Errorf("%s: the started session: %w", h.label(), err)
		}
		_ = json.Unmarshal(res.Session, &row)
	}
	if err := answered(s.SessionID, nil); err != nil {
		return nil, nil, err
	}
	if visitorIsolated {
		if err := assistantguest.Verify(n.guests(nil), n.runtimes, ctx, h, pendingGuest, s, "", n.closeUnattestedRuntimeSession); err != nil {
			return nil, nil, err
		}
	}
	if piStart {
		if err := assistantguest.ClaimVisitor(n.state, s.SessionID, before, recordwire.VisitorStart{}, runtimeIDRe.MatchString(s.SessionID)); err != nil {
			return nil, nil, err
		}
	}
	if visitor && s.SessionID != "" && before[s.SessionID] && !n.sessionFlags().Visitor(s.SessionID) {
		return nil, nil, nodekit.ErrVisitorMismatch
	}
	if visitor && !visitorIsolated {
		if err := n.noteUnisolatedVisitorStart(before, true, &s, nil, cmp.Or(h.agent(), p.Launcher, "runtime")); err != nil {
			return nil, nil, err
		}
	}
	if account.scope != "" && s.SessionID != "" && s.SessionID != account.session {
		n.existingSourceProxy().RebindSession(account.scope, s.SessionID)
	}
	if p.Resume == "" && runtimeIDRe.MatchString(s.SessionID) {
		if strings.HasPrefix(p.Launcher, agyProfilePrefix) {
			s.Launcher = p.Launcher
		}
		if h.traits().autoMayBypass && p.PermissionMode == "auto" && s.PermissionMode == proto.ModeBypass {
			s.AutoDegraded = true
		}
		if !h.isDaemon() && s.StartError == "" {
			s.StartedByPersona = true
		}
	}
	instead := runtimereg.CleanInstead(res.Instead, func(effort string) bool { return validModes("", effort) == nil }, maxLauncherText)
	taskChannel, echoPrompt := nodekit.ApplyRuntimeTaskInstructionFallback(res.TaskInstructionsFallback, p.DeferMCP, p.Prompt, p.TaskInstructions, p.TaskAttachments, wirePrompt, taskChannel)
	roEvidence := recordwire.AcceptedStart{
		Runtime: runtimeextras.ReadonlyRuntimeBinding(enforceRO, h.id()), Sandbox: account.sandboxed,
		Dispatch: enforceRO || p.EnforceReadonly && isEngineRuntime, KeepDefaultModel: modelswitch.KeepRuntimeDefaultModel(h.agent(), p.Resume == "", p.Model),
		TaskInstructions: effectiveTaskInstructions, TaskInstructionChannel: taskChannel, HasTaskInstructions: trackTaskState,
	}
	if instead != nil {
		roEvidence.InsteadModel = instead.Model
	}
	if enforceRO && !h.isDaemon() {
		roStartID = runtimeextras.StartTaintCandidateID(s.SessionID, roPredictedIDs, runtimeIDRe.MatchString, n.readonlyExcludedID(h, start))
		if s.SessionID != "" && !slices.Contains(roPredictedIDs, s.SessionID) && start.AlreadyOwned(s.SessionID) {
			return nil, nil, readonlyStartUnsupported()
		}
	}
	if enforceRO && !h.isDaemon() && s.PermissionMode != "" && s.PermissionMode != p.PermissionMode {
		return nil, nil, n.refusedAnswer(ctx, h, p, s.SessionID, start, readonlyStartUnsupported())
	}
	acceptedTranscript := runtimeextras.StartTranscriptPath(s.SessionID, row.Transcript, namesTranscript, n.transcriptPath)
	started, err := n.listStartedAtGenWith(h, startGen, startCapGen, start, allowDispatchRO, false, s, row.Transcript, func(accepted *proto.Session) {
		if !runtimeIDRe.MatchString(accepted.SessionID) {
			return
		}
		h.runs().recordStart(n, h, accepted, p, roEvidence)
		if !h.isDaemon() && (enforceRO || roEvidence.HasTaskInstructions || (p.Resume == "" && accepted.StartError == "")) {
			n.recordRuntimeStart(h, accepted, p, acceptedTranscript, roEvidence)
		}
	})
	if err != nil {
		return nil, nil, n.refusedAnswer(ctx, h, p, s.SessionID, start, err)
	}
	roStartOK = enforceRO && roStartID != ""
	if binding != nil && started.SessionID == inputSession {
		n.runtimes.mu.Lock()
		binding.confirmed = true
		n.runtimes.mu.Unlock()
	}
	if wirePrompt != "" && started.SessionID != "" && p.SessionID == "" {
		n.ttft.armIfUnarmedOwned(n.runtimeTrackKey(h, startGen, started.SessionID), h.serial, startGen, sentAt, "")
	}
	nodekit.RecordRuntimeTaskInstructionReceipt(ctx, echoPrompt, taskChannel)
	return started, instead, nil
}

// refusedAnswer is err, which refuses a new start that h has answered with session id, for its caller. A session that a
// read-only start made (start knows the ones there already) is closed, and err stays as it is. In a task
// workspace any other keeps the workspace, as it may run, and err no longer says that nothing was delivered.
func (n *Node) refusedAnswer(ctx context.Context, h *runtimeConn, p runtimeStartParams, id string, start runtimebind.Start, err error) error {
	if p.Resume != "" || !runtimeIDRe.MatchString(id) || !sessionexec.ConfirmedNotDelivered(err) ||
		start.Readonly() && !n.readonlyExcludedID(h, start)(id) && h.closes() && n.closeUnattestedRuntimeSession(ctx, h, id) == nil || localws.LaunchFrom(ctx) == nil {
		return err
	}
	if unsaved := localws.LaunchFrom(ctx).KeepRefused(id); unsaved != nil {
		n.logf("runtime %s: refused start: session %s not in the workspace's receipt: %v", h.id(), id, unsaved)
	}
	return sessionexec.MayHaveStarted(err)
}

// recordRuntimeStart remembers a new local companion session even when later runtime inventories omit its origin.
// Only engine runtimes get an EngineRuntime binding, which also lets them resume an unlisted Agent without a transcript.
func (n *Node) recordRuntimeStart(h *runtimeConn, s *proto.Session, p runtimeStartParams, transcript string, start recordwire.AcceptedStart) {
	if n.state == nil {
		return
	}
	start.Launcher, start.Cwd, start.Remote, start.Dispatch = cmp.Or(s.Launcher, p.Launcher), cmp.Or(s.Cwd, p.Cwd), h.remoteAgent(), start.Dispatch || p.EnforceReadonly
	start.Model, start.Effort = modelswitch.RuntimeStartModel(h.agent(), p.Model, s.Model, start.InsteadModel, start.KeepDefaultModel), cmp.Or(strings.TrimSpace(s.Effort), strings.TrimSpace(p.Effort))
	n.state.AcceptStart(s.SessionID, start, transcript, engineRuntimes[h.id()])
}

// listStartedAtGen records a newly started session immediately (before runtime.sessions) and runs recomputeOwners;
// transcript is the Claude transcript the started row names (runtimetranscript.go, transcriptMoved).
func (n *Node) listStartedAtGen(h *runtimeConn, startGen uint64, started proto.Session, transcript string) (*proto.Session, error) {
	return n.listStartedAtGenWith(h, startGen, 0, runtimebind.Start{}, false, false, started, transcript, nil)
}
func (n *Node) listStartedAtGenWith(h *runtimeConn, startGen, startCapGen uint64, start runtimebind.Start, allowDispatchRO, forkClaim bool, started proto.Session, transcript string, onAccepted func(*proto.Session)) (*proto.Session, error) {
	list := n.normalizeRuntimeSessionsWithForkDenied(h, []proto.Session{started}, nil)
	if len(list) == 0 {
		return nil, fmt.Errorf("%s started a session without a valid id", h.label())
	}
	s, enforceRO := list[0], start.Readonly()
	if enforceRO && s.StartError != "" {
		return nil, fmt.Errorf("%s: %s", h.label(), s.StartError)
	}
	hID := h.id()
	known := !h.isDaemon() && namesTranscript(s.SessionID, transcript) && n.transcriptPath(transcript) != ""
	checkIDs := runtimeextras.AppendUniqueNonEmpty(n.trustedSandboxSessionIDs(s.SessionID), s.ParentSessionID, s.AskingParentSessionID())
	b := n.runtimes
	releaseROMode := runtimeextras.AcquireModeLock(&n.runtimes.roModeMu, enforceRO)
	defer releaseROMode()
	b.mu.Lock()
	awayRegistry := func() (*proto.Session, error) {
		b.mu.Unlock()
		return nil, n.runtimeAway(context.Background(), h.label())
	}
	if enforceRO {
		if b.otherConnHasSessionLocked(h, s.SessionID) {
			return awayRegistry()
		}
		if isAgyDesktopSessionID(s.SessionID) {
			if _, err := b.checkDesktopClaimLocked(h, nil, s.SessionID, startGen); err != nil {
				return awayRegistry()
			}
		}
	}
	if forkClaim {
		if _, _, err := b.checkPeerGenLocked(h, isAgyDesktopSessionID(s.SessionID), startGen, true); err != nil {
			return awayRegistry()
		}
		if b.owner[s.SessionID] != nil && b.owner[s.SessionID] != h {
			return awayRegistry()
		}
		if isAgyDesktopSessionID(s.SessionID) {
			if _, err := b.checkDesktopClaimLocked(h, nil, s.SessionID, startGen); err != nil {
				return awayRegistry()
			}
		}
	}
	h.mu.Lock()
	away := func() (*proto.Session, error) {
		h.mu.Unlock()
		b.mu.Unlock()
		return nil, n.runtimeAway(context.Background(), h.label())
	}
	if b.conns[h.serial] != h || h.superseded || h.profileGen != startGen {
		return away()
	}
	if enforceRO {
		boundRT, _, _, _, conflict := n.readonlyBindingForSessionIDs(checkIDs...)
		if h.capGen != startCapGen || (b.owner[s.SessionID] != nil && b.owner[s.SessionID] != h) || conflict || (boundRT != "" && boundRT != hID) {
			return away()
		}
		if b.roStarts.Refuses(start, s.SessionID, checkIDs...) {
			return away()
		}
	}
	var takeBack runtimebind.Clearance
	if !enforceRO {
		if allowDispatchRO && h.capGen != startCapGen {
			return away()
		}
		boundRT, _, dispatch, _, conflict := n.readonlyBindingForSessionIDs(checkIDs...)
		if conflict || (len(checkIDs) > 1 && b.roStarts.Pending(checkIDs[1:]...)) {
			return away()
		}
		c, ok := b.roStarts.CheckPlain(start, s.SessionID, boundRT != "" || dispatch && !allowDispatchRO)
		if !ok || c != (runtimebind.Clearance{}) && s.StartError != "" {
			return away()
		}
		takeBack = c
	}
	sessions := slices.Clone(h.sessions)
	previous := h.sessions
	found := false
	for i := range sessions {
		if sessions[i].SessionID == s.SessionID {
			sessions[i], found = s, true
		}
	}
	if !found {
		sessions = append(sessions, s)
	}
	h.sessions = sessions
	delete(h.stopCauses, s.SessionID)
	delete(h.closed, s.SessionID)
	if known {
		if h.transcripts == nil {
			h.transcripts = map[string]string{}
		}
		h.transcripts[s.SessionID] = transcript
	}
	h.mu.Unlock()
	b.recomputeOwners()
	if enforceRO && b.owner[s.SessionID] != h {
		h.mu.Lock()
		h.sessions = previous
		h.mu.Unlock()
		b.recomputeOwners()
		b.mu.Unlock()
		return nil, n.runtimeAway(context.Background(), h.label())
	}
	b.recordProcessesLocked(h, sessions)
	h.mu.Lock()
	if enforceRO {
		delete(h.pendingPlanModes, s.SessionID)
	}
	if h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent {
		b.markRemoteLocked(s.SessionID)
	}
	if runtimereg.StartedHere(s) || enforceRO { // enforceRO remembers the fork row even when its runtime row is only starting
		b.remember(h, s.SessionID, time.Now())
	}
	h.mu.Unlock()
	b.noteStarted(h, s.SessionID, time.Now())
	if b.owner[s.SessionID] == h {
		b.roStarts.Clear(takeBack)
	}
	var tell *runtimeConn // runs it already, and is to hear that the hub started it (runtime.driven)
	if o := b.owner[s.SessionID]; o != nil && o != h {
		o.mu.Lock()
		for _, r := range o.sessions {
			if r.SessionID == s.SessionID {
				s = r // the running one's row: its status, title, agent
				if r.Status != proto.StatusOffline && !o.drivenTold[r.SessionID] {
					if o.drivenTold == nil {
						o.drivenTold = map[string]bool{}
					}
					o.drivenTold[r.SessionID] = true
					tell = o
				}
			}
		}
		o.mu.Unlock()
	}
	if onAccepted != nil {
		onAccepted(&s)
	}
	b.mu.Unlock()
	if enforceRO {
		n.clearModesOnReadonlyBind(s.SessionID, h)
		releaseROMode()
	}
	if tell != nil && tell.peer != nil {
		_ = tell.peer.Notify("runtime.driven", map[string]any{"session_id": s.SessionID})
	}
	nodeassistant.AwaitList(n.publishSessionsSoon(), listPushWait)
	return &s, nil
}

// noteRuntimeWorking marks h's cached row for id working as soon as session.send succeeds, before the runtime's
// debounced runtime.sessions push arrives, unless the session is currently waiting on a user interaction.
func (n *Node) noteRuntimeWorking(h *runtimeConn, id string, before *proto.Session) {
	if h == nil || id == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for index := range h.sessions {
		row := &h.sessions[index]
		if row.SessionID != id || row.Status == proto.StatusBlocked {
			continue
		}
		if before != nil && (row.Status != before.Status || row.Rev != before.Rev || row.TurnError != before.TurnError || !row.UpdatedAt.Equal(before.UpdatedAt)) {
			return
		}
		next := slices.Clone(h.sessions)
		next[index].Status, next[index].UpdatedAt = proto.StatusWorking, time.Now().UTC()
		h.sessions = next
		return
	}
}
