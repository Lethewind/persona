package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// runtimeEndpoint lists the operations that require a live manager connection.
// Local sockets, registrations and companion processes stay with RuntimeHost.
type runtimeEndpoint interface {
	useRuntimeHost(*RuntimeHost)
	runtimePeer() *rpc.Peer
	runtimePaths() (home, bin, dir string)
	gateReleaser() func([]string)
	keptSessionList() []string
	engineHostOff(string) bool
	pushLive(string, *proto.SessionLive)
	notifySessions()
	notifySessionsSoon() <-chan struct{}
	ensureAgyDesktopMCPForRuntime()
	releaseClaimedCodex()
	cursorDefaultPermissionMode() string
	runtimeAsk(context.Context, *runtimeConn, json.RawMessage) (any, error)
	runtimeTools(context.Context, *runtimeRegistry, *runtimeConn, json.RawMessage) (any, error)
	callRuntimeTool(context.Context, *runtimeRegistry, *runtimeConn, runtimeToolCall) (any, error)
	attestSessionOrigin(*runtimeRegistry, *runtimeConn, json.RawMessage) (any, error)
	attestSessionGuest(*runtimeRegistry, *runtimeConn, json.RawMessage) (any, error)
	allowRuntimeToken(string) error
	recordsLoaded() bool
	runtimeWorkerBoundToSession(*runtimeConn, string) bool
	foundTranscripts(map[string]string) map[string]string
	normalizeRuntimeSessionsWithForkDenied(*runtimeConn, []proto.Session, map[string]bool) []proto.Session
	publishRuntimeList(*runtimeConn, json.RawMessage, []proto.Session, []string, map[string]runtimeWatchAttempt, []string)
	runtimeEvent(*runtimeConn, string, json.RawMessage)
}

func (n *Node) useRuntimeHost(rh *RuntimeHost) {
	if n.runtimes != rh.reg {
		n.runtimes = rh.reg
	}
	if n.runtimeHost != rh {
		n.runtimeHost = rh
	}
}
func (n *Node) runtimePeer() *rpc.Peer                 { return n.peer }
func (n *Node) runtimePaths() (string, string, string) { return n.home, n.bin, n.dir }
func (n *Node) gateReleaser() func([]string) {
	if gp := n.existingGates(); gp != nil {
		return gp.releaseSessions
	}
	return nil
}

func (n *Node) runtimeTools(ctx context.Context, reg *runtimeRegistry, h *runtimeConn, params json.RawMessage) (any, error) {
	// The assistant's tools (ask_user, schedule_followup…) only for a runtime that runs the assistant, with the
	// command gates' tools among them (assistant_runtime.go).
	var p struct {
		Assistant  bool   `json:"assistant"`
		LeaderOnly bool   `json:"leader_only"`
		SessionID  string `json:"session_id"`
	}
	_ = json.Unmarshal(params, &p)
	if p.SessionID != "" && !reg.owns(h, p.SessionID) || h.isDaemon() && p.SessionID == "" {
		return map[string]any{"tools": []proto.Tool{}}, nil
	}
	isDesktop := h.isAgyDesktopRuntime()
	if isDesktop && p.SessionID != "" && !reg.ownsLive(h, p.SessionID) {
		return map[string]any{"tools": []proto.Tool{}}, nil
	}
	assistant := p.Assistant && h.assistant() && !isDesktop
	var isGuest bool
	var guestKind string
	var guestTools []string
	if p.SessionID != "" {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return map[string]any{"tools": []proto.Tool{}}, nil
		}
		isGuest, _, guestKind, guestTools, _ = n.guestSessionInfo(p.SessionID, "")
	}
	if isGuest && (!runtimeSessionID(p.SessionID) || !n.runtimeSupportsGuest(h) || checkGuestToolsForKind(guestKind, guestTools) != nil) {
		return map[string]any{"tools": []proto.Tool{}}, nil
	}
	mcpSID := p.SessionID
	if isGuest {
		mcpSID = n.guestMCPSessionID(p.SessionID)
	}
	query := assistantwire.MCPToolsQuery{
		SessionID: wireids.SessionID(mcpSID), Assistant: assistant,
		Guest: isGuest, LeaderOnly: p.LeaderOnly, WithVisibility: true,
	}
	if isDesktop {
		query.ToolSet = assistantwire.ToolSetDesktop
		query.LeaderOnly = false
	}
	res, err := n.discoverMCP(ctx, query)
	if err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, errors.New(string(res.Error))
	}
	if isDesktop {
		filterDesktopMCPTools(&res)
	}
	if assistant && !p.LeaderOnly && !isGuest {
		visibility := discoveryVisibility(res)
		res.Tools = append(res.Tools, visibility.Filter(n.gateTools(), compat.MCPToolIdentity)...)
		if h.remoteAgent() {
			if p.SessionID == "" {
				res.Tools = append(res.Tools, visibility.Filter(n.memoryTools(), compat.MCPToolIdentity)...)
			} else if _, ok := n.sessionAllowsMemoryTools(p.SessionID); ok {
				res.Tools = append(res.Tools, visibility.Filter(n.memoryTools(), compat.MCPToolIdentity)...)
			}
		}
	}
	if isGuest {
		res.Tools = slices.DeleteFunc(res.Tools, func(tool proto.Tool) bool {
			return !slices.Contains(guestTools, compat.MCPToolIdentity(tool.Name))
		})
	}
	if h.isDaemon() {
		res.Tools = slices.DeleteFunc(res.Tools, func(tool proto.Tool) bool {
			return !assistantwire.IsA2ATool(tool.Name) && tool.Name != assistantwire.ExpandEventTool
		})
	}
	if res.Tools == nil {
		res.Tools = []proto.Tool{}
	}
	return struct {
		Tools []proto.Tool `json:"tools"`
	}{res.Tools}, nil
}

type runtimeToolCall struct {
	Name      string          `json:"name"`
	Args      json.RawMessage `json:"args"`
	SessionID string          `json:"session_id"`
	Assistant bool            `json:"assistant"`
	OpID      string          `json:"op_id"` // the caller's; one is made when it sends none
}

func (n *Node) callRuntimeTool(ctx context.Context, reg *runtimeRegistry, h *runtimeConn, p runtimeToolCall) (any, error) {
	p.OpID = mcpOpID(p.OpID)
	p.Name = compat.MCPToolIdentity(p.Name)
	if h.isAgyDesktopRuntime() {
		if !isDesktopAllowedTool(p.Name) {
			n.logDesktopToolDecision(p.SessionID, p.Name, "runtime_rpc", "", "tool_not_allowed")
			return proto.TextResult(desktopDisallowedToolMsg(p.Name), true), nil
		}
		if p.SessionID == "" || !reg.ownsLive(h, p.SessionID) {
			n.logDesktopToolDecision(p.SessionID, p.Name, "runtime_rpc", "", "session_inactive_or_ambiguous")
			return proto.TextResult(desktopSessionUnavailableMsg(p.Name), true), nil
		}
		p.Assistant = false
	}
	if h.isDaemon() && !assistantwire.IsA2ATool(p.Name) && p.Name != assistantwire.ExpandEventTool {
		return nil, errUnsupportedForDaemons("non-A2A tools")
	}
	// As the assistant only for one of the assistant's conversations that this runtime runs.
	mcpGen, owned := reg.ownsGen(h, p.SessionID)
	if (p.Name == assistantwire.ExpandEventTool || assistantwire.IsResourceLaneTool(p.Name)) && (!owned || p.SessionID == "") {
		return proto.TextResult(verifiedSessionRequiredMsg(p.Name), true), nil
	}
	var isGuest bool
	var guestKind string
	var guestTools []string
	if p.SessionID != "" {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return toolVisibilityDenied(), nil
		}
		isGuest, _, guestKind, guestTools, _ = n.guestSessionInfo(p.SessionID, "")
	}
	assistant := p.Assistant && h.assistant() && owned && n.isAssistantSession(p.SessionID)
	if isGuest && (!runtimeSessionID(p.SessionID) || !owned || !n.runtimeSupportsGuest(h) || checkGuestToolsForKind(guestKind, guestTools) != nil || !slices.Contains(guestTools, p.Name)) {
		return toolVisibilityDenied(), nil
	}
	if !assistant && slices.Contains(callerTools, p.Name) && !owned {
		return proto.TextResult("Persona Agent tool requires a session owned by this runtime", true), nil
	}
	if p.Name == toolMailSaveAttachment { // writes on this machine (mailattachment.go)
		if !owned && p.SessionID != "" && !n.localToolVisible(ctx, "", p.Name) {
			return toolVisibilityDenied(), nil
		}
		saveSID := ""
		if owned {
			saveSID = p.SessionID
		}
		return n.saveMailAttachment(ctx, p.Args, saveSID, assistant, isGuest), nil
	}
	if g := n.gateTool(p.Name); assistant && !isGuest && g != nil {
		if !n.localToolVisible(ctx, p.SessionID, p.Name) {
			return toolVisibilityDenied(), nil
		}
		if h.remoteAgent() {
			reg.markRemote(p.SessionID)
			n.gates().markRemote(p.SessionID)
		}
		return n.assistantGateTool(ctx, g, p.SessionID, p.Args), nil
	}
	if isMemoryTool(p.Name) {
		if !h.remoteAgent() || !assistant || isGuest {
			return proto.TextResult("Memory tools require a remote assistant session", true), nil
		}
		if !n.localToolVisible(ctx, p.SessionID, p.Name) {
			return toolVisibilityDenied(), nil
		}
		return n.assistantMemoryTool(ctx, p.Name, p.SessionID, p.Args), nil
	}
	var res json.RawMessage
	mcpSID := ""
	if owned {
		mcpSID = p.SessionID
		if isGuest {
			mcpSID = n.guestMCPSessionID(p.SessionID)
		}
	}
	params := map[string]any{"name": p.Name, "args": p.Args, "session_id": mcpSID, "assistant": assistant, "guest": isGuest,
		"op_id": p.OpID}
	if assistantwire.IsResourceLaneTool(p.Name) {
		params["verified_lane_caller"] = true
	}
	if p.Name == assistantwire.ExpandEventTool {
		params["verified_event_caller"] = true
	}
	if p.SessionID != "" && !owned {
		params["visibility_unattributed"] = true
	}
	if owned {
		if origin := n.assistantOrigin(p.SessionID); origin != "" {
			params["origin"] = origin
		}
	}
	err := n.resident.HandoverHold().CallAfterConnHold(ctx, &n.mgrEpoch, func() error { return n.peer.Call(ctx, "mcp.call", params, &res) })
	if err == nil {
		tvKey, serial, gen := "", 0, uint64(0)
		if owned && reg.ownsAtGen(h, p.SessionID, mcpGen) {
			tvKey, serial, gen = n.runtimeTrackKey(h, mcpGen, p.SessionID), h.serial, mcpGen
		}
		res = n.toolViews.stripRawOwned(tvKey, serial, gen, p.Name, res)
	}
	return res, err
}

func (n *Node) publishRuntimeList(h *runtimeConn, params json.RawMessage, list []proto.Session, moved []string, rewatch map[string]runtimeWatchAttempt, live []string) {
	if n.peer != nil {
		observedModes := runtimeextras.ObservedModes(params)
		for _, s := range list {
			id, to := s.SessionID, observedModes[s.SessionID]
			requested := n.assistantModeOf(id)
			if !slices.Contains(permissionModes, to) || !slices.Contains(permissionModes, requested) || !n.runtimes.owns(h, id) {
				continue
			}
			from, report := h.observedModes.Observe(id, requested, to,
				requested == "auto" && to == proto.ModeBypass && n.autoDegradedOf(id))
			if !report {
				continue
			}
			if !slices.Contains(permissionModes, from) {
				from = requested
			}
			_ = n.peer.Notify(proto.EventModeObserved, proto.ModeObservedEvent{SessionID: wireids.SessionID(id),
				From: from, To: to, Requested: requested, Reason: proto.ModeObservedReasonDrift})
		}
	}
	for _, id := range live {
		n.pushLive(id, nil)
	}
	if !h.isDaemon() {
		for _, s := range list {
			if (s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked) && !s.Assistant && !n.runtimeAssistant(s.SessionID) {
				h.clearStopCause(s.SessionID)
				n.observedRunning(s.SessionID)
			}
		}
	}
	n.observeAgySessions(h, list)
	n.agyResumeObserve(h, list)
	n.noteAgyProfileTurns(h, list)
	for _, id := range moved {
		n.transcriptMoved(h, id)
	}
	for id, attempt := range rewatch {
		go func() {
			if err := n.runtimeWatch(h, id, attempt.since); err != nil {
				n.runtimes.watchFailed(h, id, attempt.token)
			}
		}()
	}
	n.publishSessionsSoon()
}
func runtimeRows(n runtimeEndpoint, h *runtimeConn, list []proto.Session, denied map[string]bool) []proto.Session {
	if n == nil {
		return (*Node)(nil).normalizeRuntimeSessionsWithForkDenied(h, list, denied)
	}
	return n.normalizeRuntimeSessionsWithForkDenied(h, list, denied)
}

// attestSessionOrigin handles session.attest_origin from the verified built-in Antigravity companion before it loads
// MCP servers into a new or restarted origin:inbox worker. It atomically consumes the single-use origin_token, verifies
// OS process-tree ancestry when peer PID is available, persists Origin=inbox in node state, and binds the worker PID
// before replying so the first MCP or permission callback sees the attested Inbox boundary with zero startup window.
func (n *Node) attestSessionOrigin(reg *runtimeRegistry, h *runtimeConn, params json.RawMessage) (any, error) {
	if n.state != nil && !n.recordsLoaded() {
		return nil, &rpc.Error{Code: "state_loading", Message: "session state is temporarily unavailable"}
	}
	if !n.runtimeSupportsInbox(h) {
		return nil, &rpc.Error{
			Code:    proto.CodeLauncherIncompatible,
			Message: "runtime does not support inbox origin attestation",
			Data:    json.RawMessage(`{"retryable":false}`),
		}
	}
	var p struct {
		SessionID   string `json:"session_id"`
		Origin      string `json:"origin"`
		OriginToken string `json:"origin_token"`
		WorkerPID   int    `json:"worker_pid"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("bad session.attest_origin: %w", err)
	}
	p.SessionID = strings.TrimSpace(p.SessionID)
	p.Origin = strings.TrimSpace(p.Origin)
	p.OriginToken = strings.TrimSpace(p.OriginToken)
	if p.Origin != originInbox {
		return nil, &rpc.Error{Code: "invalid_origin", Message: "session.attest_origin only supports origin inbox"}
	}
	if !runtimeSessionID(p.SessionID) {
		return nil, &rpc.Error{Code: "invalid_session_id", Message: "invalid runtime session_id"}
	}
	if p.WorkerPID <= 0 {
		return nil, &rpc.Error{Code: "invalid_worker_pid", Message: "worker_pid must be a positive integer"}
	}
	h.mu.Lock()
	runtimePID := h.pid
	h.mu.Unlock()
	if runtimePID <= 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		return nil, &rpc.Error{Code: "invalid_worker_pid", Message: "runtime peer PID is required for inbox origin attestation"}
	}
	if runtimePID > 0 && !strictDescendant(p.WorkerPID, runtimePID, parentPID) {
		return nil, &rpc.Error{Code: "invalid_worker_pid", Message: "worker_pid is not a descendant of this runtime"}
	}
	rec, err := reg.consumeOriginStart(h, p.OriginToken, p.Origin, p.SessionID)
	if err != nil {
		return nil, &rpc.Error{Code: "invalid_origin_token", Message: err.Error()}
	}
	requireFresh := rec.ExpectedSession() == ""
	if n.state != nil {
		if _, revoked := n.state.revokedGuestKind(p.SessionID); revoked {
			if requireFresh {
				return nil, &rpc.Error{Code: "session_conflict", Message: "session_id was revoked"}
			}
			return nil, &rpc.Error{Code: "invalid_origin_token", Message: "guest session was revoked"}
		}
		if requireFresh {
			if _, exists := n.state.get(p.SessionID); exists {
				return nil, &rpc.Error{Code: "session_conflict", Message: "session_id already exists in session state"}
			}
		}
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(p.SessionID, rec.Cwd()); isGuest {
		return nil, &rpc.Error{Code: "invalid_origin_token", Message: "guest session cannot attest inbox origin"}
	}
	if !requireFresh && !rec.AllowTransition() && n.assistantOrigin(p.SessionID) != originInbox {
		return nil, &rpc.Error{Code: "invalid_origin_token", Message: "session is no longer origin inbox"}
	}
	if err := reg.bindAttestedAssistantWorkerChecked(h, p.SessionID, p.WorkerPID, requireFresh, true, rec.Epoch(), rec.AbortFlag()); err != nil {
		if errors.Is(err, errAttestedSessionConflict) {
			return nil, &rpc.Error{Code: "session_conflict", Message: err.Error()}
		}
		if errors.Is(err, errOriginTokenRevoked) {
			return nil, &rpc.Error{Code: "invalid_origin_token", Message: err.Error()}
		}
		return nil, &rpc.Error{Code: "invalid_worker_pid", Message: err.Error()}
	}
	if n.state != nil {
		if !requireFresh && !rec.AllowTransition() {
			stateValid := false
			found := n.state.update(p.SessionID, func(st *sessionState) bool {
				if st.Origin != originInbox || st.Guest != nil || strings.TrimSpace(st.GuestKind) != "" || n.roomState(*st) || n.guestExtensionCwd(st.Cwd) {
					return false
				}
				stateValid = true
				changed := false
				if st.Launcher == "" && rec.Launcher() != "" {
					st.Launcher = rec.Launcher()
					changed = true
				}
				if st.Cwd == "" && rec.Cwd() != "" {
					st.Cwd = rec.Cwd()
					changed = true
				}
				if st.StartedAt.IsZero() {
					st.StartedAt = time.Now().UTC()
					changed = true
				}
				if !st.RuntimeAssistant {
					st.RuntimeAssistant = true
					changed = true
				}
				if !st.OriginKnown {
					st.OriginKnown = true
					changed = true
				}
				return changed
			})
			if !found || !stateValid || !reg.originEpochMatches(p.SessionID, rec.Epoch()) {
				reg.clearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
				return nil, &rpc.Error{Code: "invalid_origin_token", Message: "session is no longer origin inbox"}
			}
		} else if !requireFresh && rec.AllowTransition() {
			guestBlocked := false
			found := n.state.update(p.SessionID, func(st *sessionState) bool {
				if st.Guest != nil || strings.TrimSpace(st.GuestKind) != "" || n.roomState(*st) || n.guestExtensionCwd(st.Cwd) {
					guestBlocked = true
					return false
				}
				if st.Launcher == "" {
					st.Launcher = rec.Launcher()
				}
				if st.Cwd == "" {
					st.Cwd = rec.Cwd()
				}
				if st.StartedAt.IsZero() {
					st.StartedAt = time.Now().UTC()
				}
				st.RuntimeAssistant = true
				st.Origin = originInbox
				st.OriginKnown = true
				return true
			})
			if guestBlocked || !reg.originEpochMatches(p.SessionID, rec.Epoch()) {
				reg.clearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
				return nil, &rpc.Error{Code: "invalid_origin_token", Message: "session cannot attest inbox origin"}
			}
			if !found {
				n.state.put(p.SessionID, sessionState{
					Launcher:         rec.Launcher(),
					Cwd:              rec.Cwd(),
					StartedAt:        time.Now().UTC(),
					RuntimeAssistant: true,
					Origin:           originInbox,
					OriginKnown:      true,
				})
				_, revoked := n.state.revokedGuestKind(p.SessionID)
				_, stored := n.state.get(p.SessionID)
				if revoked || !stored || !reg.originEpochMatches(p.SessionID, rec.Epoch()) {
					reg.clearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
					return nil, &rpc.Error{Code: "invalid_origin_token", Message: "session cannot attest inbox origin"}
				}
			}
		} else {
			n.state.put(p.SessionID, sessionState{
				Launcher:         rec.Launcher(),
				Cwd:              rec.Cwd(),
				StartedAt:        time.Now().UTC(),
				RuntimeAssistant: true,
				Origin:           originInbox,
				OriginKnown:      true,
			})
			_, revoked := n.state.revokedGuestKind(p.SessionID)
			_, stored := n.state.get(p.SessionID)
			if revoked || !stored || !reg.originEpochMatches(p.SessionID, rec.Epoch()) {
				reg.clearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
				return nil, &rpc.Error{Code: "invalid_origin_token", Message: "origin attestation token was revoked"}
			}
		}
	}
	if !reg.recordOriginAttested(rec, p.SessionID) {
		reg.clearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
		return nil, &rpc.Error{Code: "invalid_origin_token", Message: "origin attestation token was aborted"}
	}
	return map[string]any{"ok": true}, nil
}

// attestSessionGuest handles session.attest_guest from a verified runtime advertising caps.guest_isolation before it
// loads MCP servers or runs turns for a guest/meeting.room conversation (#20011). It atomically consumes the
// single-use guest_token, verifies OS process-tree ancestry when peer PID is available, persists Guest/GuestKind/
// GuestRoomID in node state, and binds the worker PID before replying so the first MCP callback sees the attested
// guest boundary with zero startup window.
func (n *Node) attestSessionGuest(reg *runtimeRegistry, h *runtimeConn, params json.RawMessage) (any, error) {
	if n.state != nil && !n.recordsLoaded() {
		return nil, &rpc.Error{Code: "state_loading", Message: "session state is temporarily unavailable"}
	}
	if !n.runtimeSupportsGuest(h) {
		return nil, &rpc.Error{
			Code:    proto.CodeLauncherIncompatible,
			Message: "runtime does not support guest isolation attestation",
			Data:    json.RawMessage(`{"retryable":false}`),
		}
	}
	var p struct {
		SessionID  string   `json:"session_id"`
		Kind       string   `json:"kind"`
		Tools      []string `json:"tools"`
		GuestToken string   `json:"guest_token"`
		WorkerPID  int      `json:"worker_pid"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("bad session.attest_guest: %w", err)
	}
	p.SessionID = strings.TrimSpace(p.SessionID)
	p.Kind = strings.TrimSpace(p.Kind)
	p.GuestToken = strings.TrimSpace(p.GuestToken)
	if !runtimeSessionID(p.SessionID) {
		return nil, &rpc.Error{Code: "invalid_session_id", Message: "invalid runtime session_id"}
	}
	if p.WorkerPID <= 0 {
		return nil, &rpc.Error{Code: "invalid_worker_pid", Message: "worker_pid must be a positive integer"}
	}
	h.mu.Lock()
	runtimePID := h.pid
	h.mu.Unlock()
	if runtimePID <= 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		return nil, &rpc.Error{Code: "invalid_worker_pid", Message: "runtime peer PID is required for guest isolation attestation"}
	}
	if runtimePID > 0 && !strictDescendant(p.WorkerPID, runtimePID, parentPID) {
		return nil, &rpc.Error{Code: "invalid_worker_pid", Message: "worker_pid is not a descendant of this runtime"}
	}
	rec, err := reg.consumeGuestStart(h, p.GuestToken, p.Kind, p.Tools, p.SessionID)
	if err != nil {
		return nil, &rpc.Error{Code: "invalid_guest_token", Message: err.Error()}
	}
	requireFresh := rec.ExpectedSession() == ""
	if n.state != nil {
		if _, revoked := n.state.revokedGuestKind(p.SessionID); revoked {
			if requireFresh {
				return nil, &rpc.Error{Code: "session_conflict", Message: "session_id was revoked"}
			}
			return nil, &rpc.Error{Code: "invalid_guest_token", Message: "guest session was revoked"}
		}
		if requireFresh {
			if _, exists := n.state.get(p.SessionID); exists {
				return nil, &rpc.Error{Code: "session_conflict", Message: "session_id already exists in session state"}
			}
		}
	}
	if err := reg.bindAttestedAssistantWorkerChecked(h, p.SessionID, p.WorkerPID, requireFresh, true, rec.Epoch(), rec.AbortFlag()); err != nil {
		if errors.Is(err, errOriginTokenRevoked) {
			return nil, &rpc.Error{Code: "invalid_guest_token", Message: "guest attestation token was revoked"}
		}
		if errors.Is(err, errAttestedSessionConflict) {
			return nil, &rpc.Error{Code: "session_conflict", Message: err.Error()}
		}
		return nil, &rpc.Error{Code: "invalid_worker_pid", Message: err.Error()}
	}
	if n.state != nil {
		if !requireFresh {
			stateValid := false
			found := n.state.update(p.SessionID, func(st *sessionState) bool {
				if (st.Guest == nil && strings.TrimSpace(st.GuestKind) == "" && !n.roomState(*st)) || (st.Guest != nil && len(st.Guest) == 0) {
					return false
				}
				stateValid = true
				changed := false
				if st.Launcher == "" && rec.Launcher() != "" {
					st.Launcher = rec.Launcher()
					changed = true
				}
				if st.Cwd == "" && rec.Cwd() != "" {
					st.Cwd = rec.Cwd()
					changed = true
				}
				if st.StartedAt.IsZero() {
					st.StartedAt = time.Now().UTC()
					changed = true
				}
				if !st.RuntimeAssistant {
					st.RuntimeAssistant = true
					changed = true
				}
				if !slices.Equal(st.Guest, rec.Tools()) {
					st.Guest = slices.Clone(rec.Tools())
					changed = true
				}
				if st.GuestKind != rec.Kind() {
					st.GuestKind = rec.Kind()
					changed = true
				}
				return changed
			})
			if !found || !stateValid || !reg.originEpochMatches(p.SessionID, rec.Epoch()) {
				reg.clearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
				return nil, &rpc.Error{Code: "invalid_guest_token", Message: "guest session was revoked or removed"}
			}
		} else {
			n.state.put(p.SessionID, sessionState{
				Launcher:         rec.Launcher(),
				Cwd:              rec.Cwd(),
				StartedAt:        time.Now().UTC(),
				RuntimeAssistant: true,
				Guest:            slices.Clone(rec.Tools()),
				GuestKind:        rec.Kind(),
			})
			if rec.RoomSession() != "" {
				// Keep the deterministic room mapping provisional in memory until assistantSendRuntime verifies
				// session.start succeeded, so an aborted start never leaves a resurrectable guest_room_id in Postgres
				// and any abort/revoke path below preserves the room tombstone.
				n.state.setProvisionalGuestRoom(p.SessionID, rec.RoomSession())
			}
			_, revoked := n.state.revokedGuestKind(p.SessionID)
			_, stored := n.state.get(p.SessionID)
			if revoked || !stored || !reg.originEpochMatches(p.SessionID, rec.Epoch()) {
				if stored && !revoked {
					n.state.revokeGuest(p.SessionID, rec.Kind())
				}
				n.state.setProvisionalGuestRoom(p.SessionID, "")
				reg.clearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
				return nil, &rpc.Error{Code: "invalid_guest_token", Message: "guest session was revoked"}
			}
		}
	}
	if !reg.recordGuestAttested(rec, p.SessionID) {
		if requireFresh && n.state != nil {
			n.state.revokeGuest(p.SessionID, rec.Kind())
		}
		reg.clearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
		return nil, &rpc.Error{Code: "invalid_guest_token", Message: "guest attestation token was aborted"}
	}
	return map[string]any{"ok": true}, nil
}

// pkgHash is the start of a package hash for the log; "none" for a runtime that has no package hash.

func (n *Node) agyResumeObserve(h *runtimeConn, l []proto.Session) {
	if h.agent() != agyAgent || h.isDaemon() {
		return
	}
	owned := slices.DeleteFunc(slices.Clone(l), func(s proto.Session) bool { return n.runtimes.ownerOf(s.SessionID) != h })
	n.agyResume.Observe(h.serial, owned, n.stopCause, func(id string) error {
		p, _ := json.Marshal(map[string]any{"session_id": id})
		_, e, _ := n.runtimeHandle(context.Background(), h, "session.queue.send_now", p)
		return e
	})
}
