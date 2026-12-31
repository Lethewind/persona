package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

const codexAssistantClient = "persona"

var errCodexAssistantThreadUnresolved = errors.New("cannot resolve the Codex assistant's raw thread ID")

type codexThreadOptions struct {
	mode          string
	compactLimit  int
	compactPrompt string
	routine       string
}

func (n *Node) codexAssistantConfig(key string, opts codexThreadOptions) map[string]any {
	return nodekit.CodexAssistantConfig(nodekit.CodexThreadConfig(opts.compactLimit, opts.compactPrompt),
		[]string{"persona"}, n.bin, nodekit.AssistantMCPEnv(key, n.dir), codexToolTimeout, opts.routine)
}

// openAssistantCodex does the handshake and opens the thread: thread/start for a new conversation (Codex picks the id),
// thread/resume for an existing one.
func (n *Node) openAssistantCodex(ctx context.Context, c *nodeassistant.CodexConn, id, cwd string, resume bool, startup ...codexThreadOptions) error {
	link, native := c.StartedWith(), c.Process().NativeCodex() != nil
	_, _, execution := c.Process().Stands()
	n = ownerOf(c.Process(), n)
	timing := telemetry.NodeSendOf(ctx)
	initialHome, err := nodeassistant.InitializeCodexAssistant(ctx, codexAssistantClient, c.Call)
	if err != nil {
		return err
	}
	timing.Mark("codex_initialized", true)
	home := canonicalCodexHome(initialHome, n.home)
	if link.ResumeHome != "" && home != link.ResumeHome {
		return errors.New("Codex did not attest the expected home")
	}
	if native && !resume && n.codices != nil &&
		(home == "" || n.sessionScope != nil && !nodeassistant.SameScopePath(home, n.sessionScope.codex)) {
		return errors.New("Codex did not attest an eligible home")
	}
	if err := c.Send(map[string]any{"jsonrpc": "2.0", "method": "initialized"}); err != nil {
		return err
	}
	startModel, err := nodeassistant.ResolveCodexStartModel(ctx, c.Process().StartedWith().Agent, c.Process().StartedWith().Launcher, execution.Model, resume, firstNonEmpty(initialHome, n.codexHome()), c.Process().Command(), validateCodexConfigModel, n.managed.Launcher, managedEnv, c.Call)
	if err != nil {
		return err
	}
	if !c.Process().StartedWith().Visitor {
		// The extensions' skills are installed for Claude under .claude/skills (assistantLarkEnv); Codex reads the same format.
		if err := c.Call(ctx, "skills/extraRoots/set", map[string]any{"extraRoots": []string{filepath.Join(cwd, ".claude", "skills")}}, nil); err != nil {
			n.logger.Printf("assistant codex: skills root: %v", err)
		}
	}
	var opts codexThreadOptions
	if len(startup) > 0 {
		opts = startup[0]
	}
	mode := firstNonEmpty(opts.mode, n.codexPermissionMode(id))
	if c.Process().StartedWith().Visitor {
		mode = proto.ModePlan
	}
	params := map[string]any{"cwd": cwd}
	if execution.IsRouter() {
		approval, sandbox, _ := nodekit.CodexRouterSandbox()
		params["approvalPolicy"], params["sandbox"] = approval, sandbox
	} else if mode != "" {
		approval, sandbox := codex.ThreadPolicy(mode)
		params["approvalPolicy"], params["sandbox"] = approval, sandbox
	}
	mainCodex := !c.Process().StartedWith().Visitor && native && execution.IsMain && c.Process().Origin() != originInbox
	writeBoundary := mainCodex && n.writes().CodexApplies(ctx, c.Process().StartedWith().WritePolicy)
	if native {
		var config map[string]any
		if c.Process().StartedWith().Visitor {
			config = n.codexAssistantConfig(firstNonEmpty(string(link.VisitorID), id, link.Key), codexThreadOptions{})
			// Allow only the reviewed reply through the runtime approval gate. The
			// manager still owns the tool catalog and checks the session and request.
			config["mcp_servers.persona.tools."+assistantwire.LarkxDMReplyTool+".approval_mode"] = "approve"
			config["shell_environment_policy.inherit"] = "none"
			config["shell_environment_policy.ignore_default_excludes"] = false
			config["project_doc_max_bytes"] = 0
			others, err := codex.InheritedServers(ctx, c.Call, cwd)
			if err != nil {
				return err
			}
			for _, name := range others {
				config["mcp_servers."+name+".enabled"] = false
			}
		} else {
			opts.routine = c.Process().StartedWith().CodexRoutine
			config = n.codexAssistantConfig(link.Key, opts)
		}
		if writeBoundary {
			if err := c.TrustBoundaryHook(ctx, n.codexBoundaryCommand(link.Key), cwd, config); err != nil {
				return err
			}
		}
		if mainCodex {
			nodekit.DefaultMainToolOutput(ctx, cwd, config, c.Call)
		}
		params["config"] = config
		c.AwaitsTools(mcpcatalog.RequiresSpaceTools(identity.InSpace(c.Process().StartedWith().Cwd), c.Process().Origin() == originInbox, c.Process().StartedWith().Guest || c.Process().StartedWith().Visitor, c.Process().StartedWith().CodexRoutine+execution.Source.Routine, c.Process().StartedWith().ToolSet), n.logf)
	}
	if writeBoundary && !codexModeIsReadOnly(mode) {
		params["approvalPolicy"], params["approvalsReviewer"] = "on-request", "user"
		roots, err := n.writes().CodexRoots(ctx, true, cwd, c.Process().StartedWith().WritePolicy)
		if err != nil {
			return err
		}
		if len(roots) > 0 && !codexModeIsReadOnly(mode) {
			params["approvalPolicy"], params["sandbox"] = "on-request", "workspace-write"
		}
	}
	if startModel != "" {
		params["model"] = startModel
	}
	if !c.Process().StartedWith().Visitor {
		remainder, err := nodeassistant.CodexFallbackRemainder(execution.FixedInstructions, cwd)
		if err != nil {
			return err
		}
		memoryPrompt := ""
		if c.Process().Origin() != originInbox && n.assistantOrigin(id) != originInbox {
			var cfg proto.AssistantLark
			if nodeassistant.OneMemory(cwd) {
				cfg = n.assistantLark(ctx)
			}
			memoryPrompt = sessionassistant.CodexMemoryPrompt(link.MemDir, cfg)
		}
		system := execution.SystemLayer()
		if native && c.Process().Origin() != originInbox {
			system = n.localSystemLayer(cwd, executionOf(c.Process(), execution))
		}
		if dev := prompts.RenderCodexInstructions(memoryPrompt, nodeassistant.JoinInstructionRemainderAndPolicy(remainder, system)); dev != "" {
			params["developerInstructions"] = dev
		}
	}
	res := codex.OpenAssistantReply()
	method := "thread/start"
	rawID := id
	if resume {
		method = "thread/resume"
		if link.ResumeThread != "" {
			if err := n.checkAssistantDir(c.Process().StartedWith().Cwd, n.assistantManagerID.Load()); err != nil {
				return err
			}
			rawID = link.ResumeThread
		} else if native && strings.HasPrefix(id, "c0de-") {
			return errCodexAssistantThreadUnresolved
		}
		params["threadId"] = rawID
		params["excludeTurns"] = true
	}
	before := n.sessionsBefore(c.Process().StartedWith().Visitor && !resume)
	if before != nil && n.codices != nil {
		n.codices.mu.Lock()
		for sid, src := range n.codices.threads {
			before[sid], before[src.thread] = true, true
		}
		n.codices.mu.Unlock()
	}
	timing.Mark("codex_thread_requested", true)
	open := func() error { return c.OpenAssistantThread(ctx, method, params, res) }
	if err := nodeassistant.OpenCodexThread(ctx, resume, rawID, short(id), open, c.Call, n.logf); err != nil {
		return err
	}
	if writeBoundary {
		if res.Thread().ID == "" {
			return errors.New("Codex did not return a thread id for the main conversation write hook")
		}
		if err := c.AttestBoundaryHook(ctx, n.codexBoundaryCommand(link.Key), res.Thread().ID); err != nil {
			return err
		}
	}
	if writeBoundary && !codexModeIsReadOnly(mode) {
		if err := res.CheckBoundary(params["sandbox"] == "workspace-write"); err != nil {
			return err
		}
	}
	if res.Thread().ID == "" {
		return errors.New("no thread id")
	}
	if c.Process().StartedWith().Visitor && (!res.VisitorReadOnly() || before[res.Thread().ID]) {
		return nodekit.ErrVisitorMismatch
	}
	timing.Mark("codex_thread_opened", true)
	threadPath := stripWinExtendedPath(res.Thread().Path)
	sessionID := res.Thread().ID
	if native && !resume && n.codices != nil {
		sessionID = n.registerCodexAssistant(home, res.Thread().ID, threadPath)
		if sessionID == "" {
			return errCodexAssistantThreadUnresolved
		}
		timing.Mark("codex_registered", true)
	} else if rawID != id {
		sessionID = id
	}
	if resume && res.Thread().ID != rawID {
		if c.Process().StartedWith().Visitor {
			return nodekit.ErrVisitorMismatch
		}
		if st, ok := n.state.Get(id); ok && st.SegmentOperation() != "" && st.AwaitingFirstMessage() {
			return nodeassistant.W122SegmentMissingGeneration(ctx)
		}
		if link.ResumeHome != "" {
			return errors.New("Codex returned a different thread on resume")
		}
	}
	if runner := c.Process().RunnerProc(); runner != nil && sessionID != id {
		if err := runner.MoveTo(appServerRunnerSlot(n.dir, sessionID)); err != nil {
			return err
		}
	}
	if c.Process().StartedWith().Visitor && !resume && (before[sessionID] || !n.state.ReserveVisitor(sessionID, recordwire.VisitorStart{Launcher: c.Process().StartedWith().Launcher, Cwd: c.Process().StartedWith().Cwd})) {
		return nodekit.ErrVisitorMismatch
	}
	var permissions codex.ThreadPermissions
	res.Observe(&permissions)
	if (!resume || rawID == res.Thread().ID) && native && !c.Process().StartedWith().Guest && !c.Process().StartedWith().Visitor && c.Process().Origin() != originInbox && !writeBoundary && permissions.Probe(ctx, c.Call, res.Thread().ID) {
		permissions.Enable()
	}
	var policy nodekit.CodexPolicy // a new mode needs thread/start or thread/resume to confirm it: turn replies do not echo policy
	if !resume || rawID == res.Thread().ID {
		approval, kind := codex.TurnPolicy(mode)
		policy = nodekit.ConfirmThread(sessionID, res.Thread().ID, mode, approval, kind, res.ApprovalPolicy(), res.SandboxType())
	}
	c.BeginQueue(sessionID, resume)
	c.Opened(res.Thread().ID, permissions, policy, res.Effort(), res.Model(), transcript.CodexServiceTier(res.ServiceTier()), !resume && native)
	n.mu.Lock()
	c.Process().Named(sessionID)
	if threadPath != "" {
		n.localTranscripts.Paths().Set(sessionID, threadPath, time.Now()) // Codex said so (CODEX_HOME may not be ~/.codex)
	}
	n.mu.Unlock()
	if native {
		n.loadCodexModels(ctx, c)
	}
	c.TellGates(sessionID) // larkCheck records what it confirmed under this id: the addresses stand for it from now on
	return nil
}

// codexPermissionMode returns only a mode selected for this conversation, including a manager default.
// The transcript describes Codex's effective policy, which must not become an explicit Persona override:
// projecting a configured workspace policy onto "auto", for example, would disable its network access.
func (n *Node) codexPermissionMode(id string) string {
	n.mu.Lock()
	mode := n.settings.Mode(id)
	n.mu.Unlock()
	if mode != "" {
		return mode
	}
	if n.state != nil {
		if st, ok := n.state.Get(id); ok {
			return st.AppMode()
		}
	}
	return ""
}

// Validate the live Codex model, not the launcher's name or the model of
// the previous rollout. A stopped conversation is checked again at delivery.
func (n *Node) checkCodexAssistantPick(ctx context.Context, id, mode, effort string) error {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	st, _ := n.state.Get(id)
	if mode != "" && (st.DispatchReadonly() || st.IsSubagent() || st.Guest() != nil || st.Visitor() || st.Origin() == originInbox || n.sessionFlags().Router(id) || mode == proto.ModeBypass && codexModeIsReadOnly(st.AppMode())) {
		return nodeassistant.CodexPermissionUnavailable(ctx)
	}
	if p.NativeCodex() == nil || !p.Alive() {
		if mode == proto.ModeBypass || mode == proto.ModeDefault {
			return nodeassistant.CodexPermissionUnavailable(ctx)
		}
		return nil
	}
	return p.PickCodex(ctx, mode, effort, func(execution modelswitch.Execution) bool { return n.codexMainBarred(ctx, execution, st, p) })
}

// codexMainBarred: the main conversation's write boundary leaves no permission mode to pick.
func (n *Node) codexMainBarred(ctx context.Context, execution modelswitch.Execution, st record.View, p *nodeassistant.Process) bool {
	return (execution.IsMain || st.IsMain()) && n.writes().CodexApplies(ctx, p.StartedWith().WritePolicy)
}

// assistantCodexSend is what a message to Codex changes on the node of its process while it goes in.
type assistantCodexSend struct{ n *Node }

var _ nodeassistant.CodexEffects = assistantCodexSend{}

func (e assistantCodexSend) TurnBegins(p *nodeassistant.Process) { e.n.clearAssistantExitError(p.ID()) }

func (e assistantCodexSend) StageImages(p *nodeassistant.Process, text string, images []proto.Image) (string, []string, error) {
	n := ownerOf(p, e.n)
	paths, err := n.saveImages(images)
	if err != nil {
		return "", nil, err
	}
	return n.attachSavedOriginalImageNotes(text, paths, images, !p.StartedWith().Guest && !p.StartedWith().Visitor), paths, nil
}

func (e assistantCodexSend) AdmitTurn(ctx context.Context, c *nodeassistant.CodexConn, thread string, may codex.ThreadPermissions, execution modelswitch.Execution) (nodeassistant.CodexGrant, error) {
	n, id, start := ownerOf(c.Process(), e.n), c.Process().ID(), c.Process().StartedWith()
	native := c.Process().NativeCodex() != nil
	mode := n.codexPermissionMode(id)
	if start.Visitor {
		mode = proto.ModePlan
	}
	if !may.AllowsTurn(mode) {
		return nodeassistant.CodexGrant{}, nodeassistant.CodexSettingsUnknown(ctx)
	}
	if native && n.isDispatchReadonly(id) && !codexModeIsReadOnly(mode) {
		return nodeassistant.CodexGrant{}, nodeassistant.CodexPermissionUnavailable(ctx)
	}
	if native && start.CodexRoutine != nodeassistant.CodexRoutineScope(execution, mode) {
		return nodeassistant.CodexGrant{}, nodeassistant.ErrOriginBusy
	}
	_, main := n.writeBoundaryMain(id)
	boundary := native && (main || execution.IsMain) && c.Process().Origin() != originInbox && n.writes().CodexApplies(ctx, start.WritePolicy)
	if boundary {
		if err := c.AttestBoundaryHook(ctx, n.codexBoundaryCommand(c.StartedWith().Key), thread); err != nil {
			return nodeassistant.CodexGrant{}, err
		}
	}
	return nodeassistant.NewCodexGrant(mode, boundary, !n.steerBlocked(id)), nil
}

func (e assistantCodexSend) GrantStart(ctx context.Context, c *nodeassistant.CodexConn, grant nodeassistant.CodexGrant) (string, json.RawMessage, error) {
	n, start := ownerOf(c.Process(), e.n), c.Process().StartedWith()
	_, effort := n.modesOf(c.Process().ID())
	mode, boundary := grant.Writes()
	if !boundary || codexModeIsReadOnly(mode) { // a read-only turn writes nothing: no roots to look up
		return effort, nil, nil
	}
	roots, err := n.writes().CodexRoots(ctx, true, start.Cwd, start.WritePolicy)
	if err != nil || len(roots) == 0 {
		return effort, nil, err
	}
	policy, err := json.Marshal(writeboundary.CodexBoundaryPolicy(roots))
	return effort, policy, err
}

// Enqueued shows the message as queued until the thread/queue/changed refresh lands (#40262), with its context: Send-now
// plans by the whole text, and the projection strips the block.
func (e assistantCodexSend) Enqueued(c *nodeassistant.CodexConn, thread, text string) {
	n := ownerOf(c.Process(), e.n)
	c.AppendQueuedText(text, codexQueueCacheTTL)
	c.RefreshQueue(thread, func() { n.notifySessionsSoon() })
}

func (e assistantCodexSend) Started(p *nodeassistant.Process, at time.Time, turn string) {
	ownerOf(p, e.n).ttft.arm(p.ID(), at, turn)
}

// codexCompacted: Codex compacted the thread; the user's compaction, if one was running, is done.
func (n *Node) codexCompacted(c *nodeassistant.CodexConn) {
	n.contextCompacted(c.Process().ID()) // the snapshots it had seen were summarized away (assistant_context.go)
	manual := c.Process().CodexCompactionEnded()
	c.CompactedInTurn(manual) // whether it made room, the next request says (assistant_codex_compaction_loop.go)
	if manual {
		n.compactionEnded(c.Process().ID(), "")
	}
}

// Only the creating connection of an adopted Codex thread owns its raw ID and last acknowledged name.
func (n *Node) codexAssistantTitle(id string) *nodekit.CodexThreadTitle {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || p.Codex() == nil || p.Stopped() {
		return nil
	}
	return p.Codex().ThreadTitle()
}
