package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) setCursorDefaultPermissionMode(mode string) {
	mode = n.cursorStarts.SetDefaultMode(mode)
	if n.runtimeHost != nil { // outlives this connection: its bridge starts with the mode while no hub is connected
		n.runtimeHost.setCursorACPDefaultMode(mode)
	}
}

// cursorDefaultPermissionMode is what a bridge that starts during this connection takes (runtimeEndpoint).
func (n *Node) cursorDefaultPermissionMode() string { return n.cursorStarts.DefaultMode() }

func (n *Node) cursorACPEnabled() bool {
	return n != nil && n.cursorStarts.ACP() && cursor.ACPEnabled(n.dir)
}

func (n *Node) isCursorACPSession(id string) bool {
	if id == "" {
		return false
	}
	if n.runtimes != nil {
		if h, _, _ := n.runtimes.belongs(id); h != nil && h.id() == cursor.ACPRuntimeID {
			return true
		}
	}
	return cursor.HasACPDiskSession(n.home, id)
}

func (n *Node) willRouteCursorACPStart(ctx context.Context, host, inPane, resume, launcher, agentType string) bool {
	if inPane != "" || adoptedPane(ctx) != nil {
		return false
	}
	startCtx := withStartHost(ctx, host)
	if _, engine := engineRuntimes[n.startKind(startCtx)]; engine {
		return false
	}
	if n.runtimes == nil {
		return false
	}
	n.runtimes.mu.Lock()
	h := n.runtimes.byRuntime(cursor.ACPRuntimeID)
	n.runtimes.mu.Unlock()
	if h == nil {
		return false
	}
	if resume != "" {
		return n.isCursorACPSession(resume)
	}
	kind := n.startAgentType(launcher, agentType)
	return workAgentKind(launcher, kind) == cursorAgent && n.cursorACPEnabled()
}

func (n *Node) tryStartCursorACP(ctx context.Context, host, inPane, resume, launcher, agentType string, rp runtimeStartParams) (*proto.Session, error, bool) {
	// Never intercept starts targeted at an existing terminal pane.
	if inPane != "" || adoptedPane(ctx) != nil {
		return nil, nil, false
	}
	// Never intercept starts explicitly targeting an engine runtime (Paseo/Orca/Cindy/T3Code).
	startCtx := withStartHost(ctx, host)
	if _, engine := engineRuntimes[n.startKind(startCtx)]; engine {
		return nil, nil, false
	}

	h := (*runtimeConn)(nil)
	if n.runtimes != nil {
		n.runtimes.mu.Lock()
		h = n.runtimes.byRuntime(cursor.ACPRuntimeID)
		n.runtimes.mu.Unlock()
	}

	if strings.EqualFold(strings.TrimSpace(rp.Model), "default") {
		rp.Model = ""
	}

	// Resuming a known Cursor ACP session routes directly to cursor-acp.
	if resume != "" {
		if !n.isCursorACPSession(resume) {
			return nil, nil, false
		}
		if h == nil {
			return nil, refusal(cursor.CodeACPUnavailable, "Cursor ACP runtime is not connected to resume this session.", nil), true
		}
		if rp.Model != "" {
			if concrete, err := n.cursorPaneStartModel(ctx, cmp.Or(launcher, cursorAgent), rp.Model, rp.Effort); err == nil && concrete != "" {
				rp.Model = concrete
			}
		}
		rp.Resume = resume
		s, _, err := n.runtimeStartOn(startCtx, h, rp)
		return s, err, true
	}

	// Only handle Cursor launches.
	kind := n.startAgentType(launcher, agentType)
	if workAgentKind(launcher, kind) != cursorAgent {
		return nil, nil, false
	}

	// Global switch to fall back to terminal mode.
	if !n.cursorACPEnabled() {
		return nil, nil, false
	}

	// Resolve folded model + effort into concrete `--model` ID before starting ACP.
	// If the CLI model catalog is unavailable (e.g. cursor-agent not in PATH during tests),
	// still let cursor-acp validate and apply (model, effort) against live ACP configOptions.
	if rp.Model != "" {
		if concrete, err := n.cursorPaneStartModel(ctx, launcher, rp.Model, rp.Effort); err == nil && concrete != "" {
			rp.Model = concrete
		} else if err != nil && h == nil {
			return nil, err, true
		}
	}

	if h == nil {
		// Bridge not connected: fall back to terminal if local terminal engine is available.
		if _, termErr := n.launcherFor(n.startKind(startCtx)); termErr == nil {
			return nil, nil, false
		} else {
			return nil, refusal(cursor.CodeACPUnavailable, fmt.Sprintf("Cursor ACP runtime is unavailable and no local terminal engine is available (%v).", termErr), nil), true
		}
	}

	s, _, err := n.runtimeStartOn(startCtx, h, rp)
	if err == nil {
		return s, nil, true
	}

	code := rpcCode(err)
	if code == cursor.CodeACPAuthRequired {
		// Never fall back to terminal when Cursor CLI is simply not signed in.
		return nil, err, true
	}
	if cursor.ShouldFallbackStartError(code) {
		// Automatically fall back to terminal ONLY when a local terminal engine is available.
		if _, termErr := n.launcherFor(n.startKind(startCtx)); termErr == nil {
			n.logf("cursor-acp start failed (%v); falling back to terminal", err)
			return nil, nil, false
		} else {
			return nil, refusal(code, fmt.Sprintf("Cursor ACP failed (%s) and no local terminal engine is available (%v).", err.Error(), termErr), nil), true
		}
	}
	return nil, err, true
}

func (n *Node) cursorPreCompactPath() string {
	if n == nil || strings.TrimSpace(n.dir) == "" {
		return ""
	}
	return filepath.Join(n.dir, "run", cursor.PreCompactSnapshotsFile)
}

func (n *Node) activeCursorACPBridge() *cursor.ACPBridge {
	if n == nil || n.runtimeHost == nil {
		return nil
	}
	st := n.runtimeHost.cursorACP()
	st.mu.Lock()
	b := st.active
	st.mu.Unlock()
	return b
}

func (n *Node) cursorACPRuntime() *runtimeConn {
	if n == nil || n.runtimes == nil {
		return nil
	}
	n.runtimes.mu.Lock()
	h := n.runtimes.byRuntime(cursor.ACPRuntimeID)
	n.runtimes.mu.Unlock()
	return h
}

func (n *Node) cursorAssistantCapable() bool {
	return n.cursorACPEnabled() && n.cursorACPRuntime() != nil
}

func (n *Node) cursorAssistantLauncher(launcher string) bool {
	if launcher == "" || proto.IsExternalLauncher(launcher) {
		return false
	}
	if launcher == cursorAgent {
		return true
	}
	l, managed := n.managed.Launcher(launcher)
	return managed && l.AgentType() == cursorAgent
}

func (n *Node) cursorAssistantRoute(id, launcher string) (*runtimeConn, bool) {
	isSession := false
	if id != "" && n.runtimeAssistant(id) {
		if n.isCursorACPSession(id) {
			isSession = true
		} else if n.state != nil {
			if st, ok := n.state.Get(id); ok && st.Launcher() == cursorAgent {
				isSession = true
			}
		}
	}
	if !isSession && !n.cursorAssistantLauncher(launcher) {
		return nil, false
	}
	return n.cursorACPRuntime(), isSession
}

func (n *Node) closeCursorACPAssistantSession(ctx context.Context, h *runtimeConn, id string) error {
	if h == nil || id == "" {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := h.closer().Close(cctx, agentexec.SessionBinding(id), agentexec.CloseRequest{})
	return err
}

func (n *Node) cursorBridgeHost() cursor.AssistantBridgeHost {
	if n == nil {
		return nil
	}
	return nodeCursorBridgeHost{n: n}
}

type nodeCursorBridgeHost struct{ n *Node }

func (h nodeCursorBridgeHost) CursorACPEnabled() bool { return h.n.cursorACPEnabled() }
func (h nodeCursorBridgeHost) NodeInfo() (bin, dir string) {
	_, bin, dir = h.n.runtimePaths()
	return bin, dir
}
func (h nodeCursorBridgeHost) CursorAssistantRootsPath() string {
	if strings.TrimSpace(h.n.dir) == "" {
		return ""
	}
	return filepath.Join(h.n.dir, "run", cursor.AssistantRootsFile)
}
func (h nodeCursorBridgeHost) PreCompactPath() string { return h.n.cursorPreCompactPath() }
func (h nodeCursorBridgeHost) PreCompactStore() *cursor.PreCompactStore {
	return &h.n.cursor.preCompact
}
func (h nodeCursorBridgeHost) AssistantRootStore() *cursor.AssistantRootStore {
	return &h.n.cursor.roots
}
func (h nodeCursorBridgeHost) ContextWindowLookup(model string, recorded, used int) int {
	return transcriptindex.ContextWindowOf(model, recorded, used)
}
func (h nodeCursorBridgeHost) IsSessionDispatchReadonly(sessionID string) bool {
	if h.n.state == nil || sessionID == "" {
		return false
	}
	st, ok := h.n.state.Get(sessionID)
	return ok && st.DispatchReadonly()
}
func (h nodeCursorBridgeHost) VerifyMCPAssistantLineage(workerPID int, assistantSessionID string) bool {
	boundID, rt, ok := h.n.mcpAssistantOf(workerPID, nil, parentPID, assistantSessionID)
	return ok && rt == nil && boundID == assistantSessionID
}
func (h nodeCursorBridgeHost) IsAssistantOrRuntimeAssistant(sessionID string) bool {
	return h.n.isAssistantSession(sessionID) || h.n.runtimeAssistant(sessionID)
}
func (h nodeCursorBridgeHost) VerifyRuntimeSessionPID(sessionID string, workerPID int) bool {
	rt := h.n.cursorACPRuntime()
	return rt != nil && h.n.runtimes != nil && h.n.runtimes.owns(rt, sessionID) && h.n.runtimes.sessionForPID(rt, workerPID) == sessionID
}
func (h nodeCursorBridgeHost) CursorAssistantSessionCwd(sessionID string) string {
	if h.n.state == nil {
		return ""
	}
	st, _ := h.n.state.Get(sessionID)
	return st.Cwd()
}
func (h nodeCursorBridgeHost) IsAuthoritativeCursorAssistantSession(sessionID string) bool {
	if !h.n.cursorACPEnabled() || h.n.state == nil || !cursor.IsAuthoritativeAssistantID(sessionID) {
		return false
	}
	sessionID = strings.TrimSpace(sessionID)
	st, ok := h.n.state.Get(sessionID)
	return ok && st.RuntimeAssistant() && (st.Launcher() == "" || st.Launcher() == cursorAgent) &&
		strings.TrimSpace(st.Pane()) == "" && st.Origin() != originInbox && len(st.Guest()) == 0 && st.GuestKind() == "" && st.GuestRoomID() == ""
}

func (n *Node) sendCursorInput(ctx context.Context, t nodeassistant.Target, h *runtimeConn, id, cwd, launcher, text string, images []proto.Image, mode, effort string, execution modelExecution, isMain, callerModeExplicit bool, origin string, originKnown bool, selected []assistantskills.Entry) (string, error) {
	if err := cursor.ValidateAssistantSend(ctx, n.cursorACPEnabled(), h != nil, origin == originInbox, execution.Strict, execution.ConfigDir != "", !execution.Orchestrator.Empty(), func(code, msg string, retryable bool, reason string) error {
		data := map[string]any{"retryable": retryable}
		if reason != "" {
			data["reason"] = reason
		}
		return refusal(code, msg, data)
	}); err != nil {
		return "", err
	}
	var st record.View
	if id != "" && n.state != nil {
		if st, _ = n.state.Get(id); !st.RuntimeAssistant() {
			return "", fmt.Errorf("session %s is not a Cursor assistant conversation", id)
		}
	}
	if cwd == "" && st.Cwd() == "" {
		if id != "" {
			if row, _, ok := n.runtimes.rowOf(id); ok && row.Cwd != "" {
				cwd = row.Cwd
			}
		}
		if cwd == "" {
			cwd = assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant")
		}
	}
	if cwd = n.runtimeAssistantCwd(id, cwd, st); cwd == "" {
		cwd = identity.AssistantDir(n.home)
	}
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		return "", err
	}
	n.assistantRuntimeSkillsForSend(cwd)
	eff, model := cmp.Or(effort, execution.Effort), strings.TrimSpace(execution.Model)
	if strings.EqualFold(model, "default") {
		model = ""
	}
	mode = cursor.NormalizeAssistantMode(mode, id == "", n.cursorStarts.DefaultMode)
	resolvedModel := model
	if resolvedModel != "" {
		if concrete, err := n.cursorPaneStartModel(ctx, cmp.Or(launcher, cursorAgent), resolvedModel, eff); err == nil && concrete != "" {
			resolvedModel = concrete
		}
	}
	startedNew := false
	fixed, _ := nodeassistant.ReadPreparedInstructions(cwd, true)
	effOpening, nextOpening, _ := nodeassistant.ResolveExecutionOpening(id != "", st.Opening(), false, record.NewOpeningInputs(fixed, "", "", "", ""))
	effFixed, _, _, _, _ := effOpening.Parts()
	if id == "" {
		startParams := map[string]any{"cwd": cwd, "assistant_bind_self": true}
		if mode != "" {
			startParams["permission_mode"] = mode
		}
		if resolvedModel != "" {
			startParams["model"] = resolvedModel
		}
		if eff != "" {
			startParams["effort"] = eff
		}
		s, err := n.runtimeStartWith(ctx, h, startParams)
		if err != nil {
			return "", cursor.AssistantError(ctx, err)
		}
		if id = strings.TrimSpace(s.SessionID); id == "" {
			return "", errors.New("cursor-acp returned empty session id")
		}
		startedNew = true
		t.Opened(id)
		defer n.execution().Writes().Take(id)()
		if n.state != nil {
			n.state.StartCursor(id, cmp.Or(launcher, cursorAgent), cwd, model, eff, mode, callerModeExplicit, isMain, recordwire.SendOrigin{Origin: origin, Known: originKnown}, execution.Source, execution.FollowsSetting, nextOpening)
		}
		if mode != "" || eff != "" {
			n.noteModes(id, mode, eff)
		}
	}
	if strings.TrimSpace(text) == "" && len(images) == 0 {
		return id, nil
	}
	live, commit := "", func() {}
	if !execution.Public {
		live, commit = n.turnContext(id, n.assistantContextForCwd(ctx, id, cwd, text, ""))
	}
	remainder, err := nodeassistant.RuntimeContextFixed(false, false, effFixed, cwd, true)
	if err != nil {
		return "", err
	}
	live = nodeassistant.JoinInstructionRemainderAndPolicy(prompts.RenderRuntimeInstructionRemainder(remainder), live)
	if startedNew || st.AwaitingFirstMessage() {
		if inst := n.runtimeInstructionsWithTools(cwd, n.memoryOwner().ForUse(cwd), false); inst != "" {
			live = strings.TrimSpace(inst + "\n" + live)
		}
	}
	if len(selected) > 0 {
		live = strings.TrimSpace(live + "\n" + localext.Instructions(selected))
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeSendCallTimeout(h))
	wireText, deliveryImages := n.ensureOriginalImageNotes(text, true, images)
	t.ThroughCursor(h.sender(), callerModeExplicit)
	res, err := t.Send(cctx, t.Binding(), agentexec.SendRequest{
		Delivery: agentexec.Delivery{Text: wireText, Images: deliveryImages}, Context: live, Mode: mode, Model: resolvedModel, Effort: eff,
	})
	cancel()
	if err != nil {
		return "", cursor.AssistantError(ctx, err)
	}
	commit()
	if n.state != nil {
		n.state.CursorDelivered(id, cmp.Or(launcher, cursorAgent), cwd, mode, callerModeExplicit, isMain, nextOpening)
	}
	if res.Queued() {
		markSendQueued(ctx)
	}
	n.notifySessions()
	return id, nil
}
