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

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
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
	if _, managed := n.managedLauncher(name); managed {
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
	if m, ok := n.managedLauncher(name); ok && m.AgentType() == "agy" && !shellLauncherNames()[name] {
		return n.runtimes.launcherRuntime("agy"), m.Model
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

// runtimeStartOn starts a session in runtime h (session.start): the directory, the first message, the launcher picked
// and what the form chose with it (model, permission mode, effort), the kind of agent a launcher it does not have
// starts (agent_type, caps.same_kind), the session to continue. Fields are sent only when set: a runtime that knows
// none of them still starts its own way. Its answer is the session and what it was asked for and does not run with
// (instead: a runtime that runs only its own launchers says it), nil when it runs as asked.
func (n *Node) runtimeStartOn(ctx context.Context, h *runtimeConn, p runtimeStartParams) (*proto.Session, *proto.StartInstead, error) {
	if h.quarantined() {
		return nil, nil, runtimeextras.ErrRuntimeQuarantined(h.label())
	}
	if p.Resume != "" || p.SessionID != "" {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return nil, nil, err
		}
	}
	if isGuest, isRoom, _, _, _ := n.guestSessionInfo(p.Resume, p.Cwd); isGuest {
		if isRoom {
			return nil, nil, errRoomRecord
		}
		return nil, nil, errGuestAgent
	}
	if p.SessionID != "" {
		if isGuest, isRoom, _, _, _ := n.guestSessionInfo(p.SessionID, p.Cwd); isGuest {
			if isRoom {
				return nil, nil, errRoomRecord
			}
			return nil, nil, errGuestAgent
		}
	}
	if h.agent() == agyAgent && (p.EnforceReadonly || (p.Resume != "" && n.isDispatchReadonly(p.Resume))) {
		_, isDiscoveredWrapper := discoveredAgyWrapperEnv(p.Launcher)
		if p.Shell || isDiscoveredWrapper {
			return nil, nil, readonlyStartUnsupported()
		}
		p.EnforceReadonly = true
		p.PermissionMode = proto.ModeDefault
	}
	if p.PermissionMode == "plan" {
		// Only a runtime that promises read-only starts (caps.readonly) gets one: without that promise its provider
		// may ignore the mode, or fall back to a writable one.
		h.mu.Lock()
		readonly := h.hello.Caps.Readonly
		h.mu.Unlock()
		if !readonly {
			return nil, nil, readonlyStartUnsupported()
		}
	}
	// A remote companion owns its filesystem. For a fresh local start, check the
	// requested directory on this node before the companion can spawn a worker.
	if p.Resume == "" && p.Cwd != "" && h.id() == agyRuntimeID && !h.remoteAgent() && !h.isDaemon() {
		w, err := n.taskDirectory(p.Cwd)
		if err != nil {
			return nil, nil, startDirectoryRefusal(p.Cwd, err)
		}
		p.Cwd = w.Cwd
	}
	if p.AgentType != "" && !sameKind(h) && h.id() != t3codeRuntimeID {
		// only a runtime that runs a launcher it lacks by its kind is told the kind, and T3 Code's bridge, which picks
		// its provider by it
		p.AgentType = ""
	}
	ctx, cancel := context.WithTimeout(ctx, runtimeStartBudget)
	defer cancel()
	if h.agent() == agyAgent && p.Model != "" && p.Effort != "" {
		p.Model, p.Effort = n.agyRuntimeModelEffort(p.Launcher, p.Model, p.Effort)
	}
	params := map[string]any{"cwd": p.Cwd, "prompt": p.Prompt}
	for k, v := range map[string]string{"launcher": p.Launcher, "model": p.Model, "permission_mode": p.PermissionMode,
		"effort": p.Effort, "workspace_id": p.WorkspaceID, "resume": p.Resume, "session_id": p.SessionID, "agent_type": p.AgentType,
		"client_msg_id": p.ClientMsgID} {
		if v != "" {
			params[k] = v
		}
	}
	if len(p.Images) > 0 {
		params["images"] = p.Images
	}
	if p.Shell {
		params["shell_launcher"] = true
	}
	if p.OpenElsewhere {
		params["open_elsewhere"] = true
	}
	if p.DeferMCP {
		params["defer_mcp"] = true
	}
	if h.agent() == agyAgent {
		if err := p.Orchestrator.Validate(); err != nil {
			return nil, nil, refusal("invalid_orchestrator_model", err.Error(), nil)
		}
		if orch := p.Orchestrator.Normalized(); orch != nil {
			if p.Model != "" && !proto.IsOrchestratorModelID(p.Model) {
				return nil, nil, refusal("orchestrator_requires_orchestrator_model", "Orchestrator planner and executor settings require an Orchestrator model", nil)
			}
			params["orchestrator"] = orch
		}
		if err := n.applyAgySessionParams(ctx, h, "", p.Launcher, params, p.EnforceReadonly, true); err != nil {
			return nil, nil, err
		}
	} else if !p.Orchestrator.Empty() {
		return nil, nil, errRuntimeUnsupported(h.label(), "Orchestrator")
	}
	var res struct {
		Session json.RawMessage     `json:"session"`
		Instead *proto.StartInstead `json:"instead"`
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
	inputSession := p.SessionID
	if p.Resume == "" && h.reportsInput() {
		if inputSession == "" {
			inputSession = newUUID()
		}
		if runtimeIDRe.MatchString(inputSession) && !n.hasOwnSession(inputSession) && !n.isAssistantSession(inputSession) {
			binding = n.runtimes.beginInputStart(h, inputSession)
			if binding != nil {
				params["session_id"], params["input_binding"] = inputSession, binding.proof
				defer n.runtimes.finishInputStart(inputSession, binding)
			}
		}
	}
	sentAt := time.Now()
	startGen := h.currentProfileGen()
	if p.SessionID != "" && p.Prompt != "" {
		n.ttft.armOwned(n.runtimeTrackKey(h, startGen, p.SessionID), h.serial, startGen, sentAt, "")
	}
	if ms := runtimeextras.RuntimeStartTimeoutMS(ctx); ms > 0 {
		params["timeout_ms"] = ms
	}
	// A workspace retry relies on the durable launch receipt. Keep its lock
	// briefly after cancellation so a crossed success or refusal can settle it.
	grace := runtimeextras.BackendStartGrace(localws.LaunchFrom(ctx) != nil)
	if err := h.peer.CallWithCancelGrace(ctx, "session.start", params, &res, grace); err != nil {
		if grace > 0 && (errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)) {
			return nil, nil, refusal("backend_workspace_start_refused", err.Error(), nil)
		}
		if p.SessionID != "" && p.Prompt != "" && !maybeDelivered(err) {
			n.ttft.disarmOwned(n.runtimeTrackKey(h, startGen, p.SessionID), h.serial, startGen, sentAt)
		}
		n.logf("runtime %s session.start failed (reason=%s)", h.id(), creationFailureReason(err))
		return nil, nil, runtimeextras.NormalizeAgyAuthError(h.agent() == agyAgent, err, cmp.Or(p.Launcher, agyAgent))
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
	if p.Resume == "" && runtimeIDRe.MatchString(s.SessionID) {
		if strings.HasPrefix(p.Launcher, agyProfilePrefix) {
			s.Launcher = p.Launcher
		}
		if h.agent() == agyAgent && p.PermissionMode == "auto" && s.PermissionMode == proto.ModeBypass {
			s.AutoDegraded = true
		}
		if !h.isDaemon() && s.StartError == "" {
			s.StartedByPersona = true
		}
	}
	started, err := n.listStartedAtGenWith(h, startGen, s, row.Transcript, func(accepted *proto.Session) {
		if p.Resume != "" || !runtimeIDRe.MatchString(accepted.SessionID) {
			return
		}
		if _, gerr := n.runtimes.checkPeerGen(h, isAgyDesktopSessionID(accepted.SessionID), startGen, true); gerr != nil {
			return
		}
		n.recordAgyRuntimeStart(h, accepted, p)
		if !h.isDaemon() && accepted.StartError == "" {
			transcript := row.Transcript
			if !namesTranscript(accepted.SessionID, transcript) || n.transcriptPath(transcript) == "" {
				transcript = ""
			}
			n.recordRuntimeStart(h, accepted, p, transcript)
		}
	})
	if err != nil {
		return nil, nil, err
	}
	if binding != nil && started.SessionID == inputSession {
		n.runtimes.mu.Lock()
		binding.confirmed = true
		n.runtimes.mu.Unlock()
	}
	if p.Prompt != "" && started.SessionID != "" && p.SessionID == "" {
		n.ttft.armIfUnarmedOwned(n.runtimeTrackKey(h, startGen, started.SessionID), h.serial, startGen, sentAt, "")
	}
	return started, cleanInstead(res.Instead), nil
}

// recordAgyRuntimeStart persists an explicit permission mode chosen when Persona starts a non-assistant Antigravity
// companion session. The companion keeps per-session modes in memory only, so without a persisted record a companion,
// node or machine restart falls back to local settings.json (losing bypassPermissions or escalating read-only plan).
// Starts that left permission_mode empty keep no mode override so they continue to follow local settings.json.
func (n *Node) recordAgyRuntimeStart(h *runtimeConn, s *proto.Session, p runtimeStartParams) {
	if h == nil || h.agent() != agyAgent || s == nil || s.SessionID == "" || n.state == nil {
		return
	}
	managedAgy := p.Launcher != "" && p.Launcher != agyAgent
	if p.PermissionMode == "" && !managedAgy && !p.EnforceReadonly {
		return
	}
	mode := ""
	if p.EnforceReadonly {
		mode = proto.ModeDefault
	} else if p.PermissionMode != "" {
		mode = cmp.Or(s.PermissionMode, p.PermissionMode)
	}
	autoDegraded := p.PermissionMode == "auto" && s.PermissionMode == proto.ModeBypass
	if autoDegraded {
		s.AutoDegraded = true
		n.setAutoDegraded(s.SessionID, true)
	} else if p.PermissionMode != "" {
		n.setAutoDegraded(s.SessionID, false)
	}
	launcher := cmp.Or(p.Launcher, s.Launcher, agyAgent)
	if n.state.update(s.SessionID, func(st *sessionState) bool {
		changed := false
		if mode != "" && st.AppMode != mode {
			st.AppMode = mode
			changed = true
		}
		if p.EnforceReadonly && !st.DispatchReadonly {
			st.DispatchReadonly = true
			changed = true
		}
		if p.PermissionMode != "" && st.AutoDegraded != autoDegraded {
			st.AutoDegraded = autoDegraded
			changed = true
		}
		if managedAgy && st.Launcher != launcher {
			st.Launcher = launcher
			changed = true
		}
		if h.remoteAgent() && !st.RemoteAgent {
			st.RemoteAgent = true
			changed = true
		}
		return changed
	}) {
		return
	}
	n.state.put(s.SessionID, sessionState{
		Launcher:         launcher,
		Cwd:              cmp.Or(s.Cwd, p.Cwd),
		Model:            cmp.Or(s.Model, p.Model),
		ModelEffort:      cmp.Or(s.Effort, p.Effort),
		AppMode:          mode,
		AutoDegraded:     autoDegraded,
		DispatchReadonly: p.EnforceReadonly,
		RemoteAgent:      h.remoteAgent(),
		StartedAt:        time.Now().UTC(),
	})
}

// recordRuntimeStart remembers a new local companion session even when later runtime inventories omit its origin.
// Only engine runtimes get an EngineRuntime binding, which also lets them resume an unlisted Agent without a transcript.
func (n *Node) recordRuntimeStart(h *runtimeConn, s *proto.Session, p runtimeStartParams, transcript string) {
	if n.state == nil {
		return
	}
	model := cmp.Or(strings.TrimSpace(s.Model), strings.TrimSpace(p.Model))
	effort := cmp.Or(strings.TrimSpace(s.Effort), strings.TrimSpace(p.Effort))
	if n.state.update(s.SessionID, func(st *sessionState) bool {
		changed := false
		if p.EnforceReadonly && !st.DispatchReadonly {
			st.DispatchReadonly = true
			changed = true
		}
		if h.remoteAgent() && !st.RemoteAgent {
			st.RemoteAgent = true
			changed = true
		}
		if transcript != "" && st.LaunchTranscript == "" {
			st.LaunchTranscript = transcript
			n.state.indexStartAlias(s.SessionID, transcript)
			changed = true
		}
		if model != "" && st.Model != model {
			st.Model = model
			changed = true
		}
		if effort != "" && st.ModelEffort != effort {
			st.ModelEffort = effort
			changed = true
		}
		return changed
	}) {
		return
	}
	engine := engineRuntimes[h.id()]
	n.state.put(s.SessionID, sessionState{
		Launcher: cmp.Or(s.Launcher, p.Launcher), Cwd: cmp.Or(s.Cwd, p.Cwd), StartedAt: time.Now().UTC(),
		Model: model, ModelEffort: effort,
		EngineRuntime: engine, RemoteAgent: h.remoteAgent(), LaunchTranscript: transcript,
	})
}

// listStarted records a newly started session immediately (before runtime.sessions) and runs recomputeOwners;
// transcript is the Claude transcript the started row names (runtimetranscript.go, transcriptMoved).
func (n *Node) listStarted(h *runtimeConn, started proto.Session, transcript string) (*proto.Session, error) {
	return n.listStartedAtGen(h, h.currentProfileGen(), started, transcript)
}

func (n *Node) listStartedAtGen(h *runtimeConn, startGen uint64, started proto.Session, transcript string) (*proto.Session, error) {
	return n.listStartedAtGenWith(h, startGen, started, transcript, nil)
}

func (n *Node) listStartedAtGenWith(h *runtimeConn, startGen uint64, started proto.Session, transcript string, onAccepted func(*proto.Session)) (*proto.Session, error) {
	list := n.normalizeRuntimeSessionsWithForkDenied(h, []proto.Session{started}, nil)
	if len(list) == 0 {
		return nil, fmt.Errorf("%s started a session without a valid id", h.label())
	}
	s := list[0]
	known := !h.isDaemon() && namesTranscript(s.SessionID, transcript) && n.transcriptPath(transcript) != ""
	b := n.runtimes
	b.mu.Lock()
	h.mu.Lock()
	if b.conns[h.serial] != h || h.superseded || h.profileGen != startGen {
		h.mu.Unlock()
		b.mu.Unlock()
		return nil, n.runtimeAway(context.Background(), h.label())
	}
	sessions := slices.Clone(h.sessions)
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
	h.mu.Lock()
	if h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent {
		b.markRemoteLocked(s.SessionID)
	}
	if startedHere(s) { // not while it is only starting: a takeover that fails leaves the session this machine's (#8130)
		b.remember(h, s.SessionID, time.Now())
	}
	h.mu.Unlock()
	b.noteStarted(h, s.SessionID, time.Now())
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
	b.mu.Unlock()
	if tell != nil && tell.peer != nil {
		_ = tell.peer.Notify("runtime.driven", map[string]any{"session_id": s.SessionID})
	}
	if onAccepted != nil {
		onAccepted(&s)
	}
	awaitList(n.publishSessionsSoon())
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
