package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/transcript"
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
	link := c.StartedWith()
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
	if c.Process().StartedWith().Agent == "codex" && !resume && n.codices != nil &&
		(home == "" || n.sessionScope != nil && !sameScopePath(home, n.sessionScope.codex)) {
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
		approval, sandbox := codexPolicy(mode)
		params["approvalPolicy"], params["sandbox"] = approval, sandbox
	}
	mainCodex := !c.Process().StartedWith().Visitor && c.Process().StartedWith().Agent == "codex" && execution.IsMain && c.Process().Origin() != originInbox
	writeBoundary := mainCodex && n.codexBoundaryApplies(ctx, c.Process().StartedWith().WritePolicy)
	if c.Process().StartedWith().Agent == "codex" {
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
		roots, err := n.codexBoundaryRoots(ctx, true, cwd, c.Process().StartedWith().WritePolicy)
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
			if oneMemory(cwd) {
				cfg = n.assistantLark(ctx)
			}
			memoryPrompt = sessionassistant.CodexMemoryPrompt(link.MemDir, cfg)
		}
		system := execution.SystemLayer()
		if c.Process().StartedWith().Agent == "codex" && c.Process().Origin() != originInbox {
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
		} else if c.Process().StartedWith().Agent == "codex" && strings.HasPrefix(id, "c0de-") {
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
	if c.Process().StartedWith().Agent == "codex" && !resume && n.codices != nil {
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
		if st, ok := n.state.get(id); ok && st.SegmentOperation != "" && st.AwaitingFirstMessage {
			return nodeassistant.W122SegmentMissingGeneration(w122SegmentDeps{}, ctx)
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
	if c.Process().StartedWith().Visitor && !resume && (before[sessionID] || !n.state.claimVisitorThread(sessionID, c.Process().StartedWith().Cwd, c.Process().StartedWith().Launcher)) {
		return nodekit.ErrVisitorMismatch
	}
	var permissions codex.ThreadPermissions
	res.Observe(&permissions)
	if (!resume || rawID == res.Thread().ID) && c.Process().StartedWith().Agent == "codex" && !c.Process().StartedWith().Guest && !c.Process().StartedWith().Visitor && c.Process().Origin() != originInbox && !writeBoundary && permissions.Probe(ctx, c.Call, res.Thread().ID) {
		permissions.Enable()
	}
	var policy nodekit.CodexPolicy // a new mode needs thread/start or thread/resume to confirm it: turn replies do not echo policy
	if !resume || rawID == res.Thread().ID {
		approval, kind := codex.TurnPolicy(mode)
		policy = nodekit.ConfirmThread(sessionID, res.Thread().ID, mode, approval, kind, res.ApprovalPolicy(), res.SandboxType())
	}
	c.BeginQueue(sessionID, resume)
	c.Opened(res.Thread().ID, permissions, policy, res.Effort(), res.Model(), transcript.CodexServiceTier(res.ServiceTier()), !resume && c.Process().StartedWith().Agent == "codex")
	n.mu.Lock()
	c.Process().Named(sessionID)
	if threadPath != "" {
		n.paths[sessionID] = threadPath // Codex said so (CODEX_HOME may not be ~/.codex)
		if n.pathsAt == nil {
			n.pathsAt = map[string]time.Time{}
		}
		n.pathsAt[sessionID] = time.Now()
	}
	n.mu.Unlock()
	if c.Process().StartedWith().Agent == "codex" {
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
	mode := n.modes[id].Mode
	n.mu.Unlock()
	if mode != "" {
		return mode
	}
	if n.state != nil {
		if st, ok := n.state.get(id); ok {
			return st.AppMode
		}
	}
	return ""
}

func codexPolicy(mode string) (approval, sandbox string) {
	return codex.ThreadPolicy(mode)
}

// Validate the live Codex model, not the launcher's name or the model of
// the previous rollout. A stopped conversation is checked again at delivery.
func (n *Node) checkCodexAssistantPick(ctx context.Context, id, mode, effort string) error {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	st, _ := n.state.get(id)
	if mode != "" && (st.DispatchReadonly || st.IsSubagent || st.Guest != nil || st.Visitor || st.Origin == originInbox || n.isRouterSession(id) || mode == proto.ModeBypass && codexModeIsReadOnly(st.AppMode)) {
		return nodeassistant.CodexPermissionUnavailable(ctx)
	}
	if p == nil || p.StartedWith().Agent != "codex" || p.Codex() == nil || !p.Alive() {
		if mode == proto.ModeBypass || mode == proto.ModeDefault {
			return nodeassistant.CodexPermissionUnavailable(ctx)
		}
		return nil
	}
	return p.PickCodex(ctx, mode, effort, func(execution modelswitch.Execution) bool { return n.codexMainBarred(ctx, execution, st, p) })
}

// codexMainBarred: the main conversation's write boundary leaves no permission mode to pick.
func (n *Node) codexMainBarred(ctx context.Context, execution modelswitch.Execution, st sessionState, p *nodeassistant.Process) bool {
	return (execution.IsMain || st.IsMain) && n.codexBoundaryApplies(ctx, p.StartedWith().WritePolicy)
}

// deliverCodex starts an idle thread or sends a follow-up to the active thread.
// live is the optional <persona-context> block (assistant_context.go).
func (n *Node) deliverCodex(ctx context.Context, c *nodeassistant.CodexConn, live, text string, images []proto.Image, skills ...assistantskills.Entry) error {
	n = ownerOf(c.Process(), n)
	// Local files: the rollout records their paths, which the app shows as thumbnails (transcript/codex.go).
	paths, err := n.saveImages(images)
	if err != nil {
		return err
	}
	wireText := n.attachSavedOriginalImageNotes(text, paths, images, !c.Process().StartedWith().Guest && !c.Process().StartedWith().Visitor)
	inputRaw := nodeassistant.W123BuildCodexInput(live, wireText, skills, paths)
	var input []map[string]any
	if err := json.Unmarshal(inputRaw, &input); err != nil {
		return err
	}
	if c.Process().StartedWith().Agent == "codex" {
		defer c.Process().HoldSettings()()
	}
	sessionID := c.Process().ID()
	execution := c.Process().Runs()
	model := execution.Model
	isMain := execution.IsMain
	useEffort, modelEffort := execution.UseEffort, execution.Effort
	thread, turn, waiting, permissions := c.Standing()
	mode := n.codexPermissionMode(sessionID)
	if c.Process().StartedWith().Visitor {
		mode = proto.ModePlan
	}
	if !permissions.AllowsTurn(mode) {
		return nodeassistant.CodexSettingsUnknown(ctx)
	}
	if c.Process().StartedWith().Agent == "codex" && n.isDispatchReadonly(sessionID) && !codexModeIsReadOnly(mode) {
		return nodeassistant.CodexPermissionUnavailable(ctx)
	}
	if c.Process().StartedWith().Agent == "codex" && c.Process().StartedWith().CodexRoutine != nodeassistant.CodexRoutineScope(execution, mode) {
		return errAssistantOriginBusy
	}
	_, main := n.writeBoundaryMain(sessionID)
	writeBoundary := c.Process().StartedWith().Agent == "codex" && (main || isMain) && c.Process().Origin() != originInbox && n.codexBoundaryApplies(ctx, c.Process().StartedWith().WritePolicy)
	if writeBoundary {
		if err := c.AttestBoundaryHook(ctx, n.codexBoundaryCommand(c.StartedWith().Key), thread); err != nil {
			return err
		}
	}
	if turn != "" {
		// Older Assistant sends omit the choice and merge into the live turn.
		if sessionassistant.QueuesExplicitly(ctx) || waiting || c.Process().CompactionInProgress() || n.steerBlocked(sessionID) {
			if err := c.QueueInput(ctx, thread, sessionexec.SendTrace(ctx), input); err != nil {
				return err
			}
			// Optimistic projection until the thread/queue/changed refresh lands: the list must
			// show the queued message immediately (#40262). Keep the full wire text (context
			// included) so Send-now planning matches; projection strips the context block.
			c.AppendQueuedText(nodeassistant.CodexInputTextRaw(inputRaw), codexQueueCacheTTL)
			n.refreshAssistantCodexQueue(c, thread)
			return nil
		}
		err := c.Call(ctx, "turn/steer", map[string]any{"threadId": thread, "input": input, "expectedTurnId": turn}, nil)
		if err == nil {
			if c.Process() != nil {
				c.Process().Printed()
			}
			return nil
		}
		if !codexdaemon.TurnEnded(err) {
			return codexdaemon.SendError(err)
		}
	}
	_, effort := n.modesOf(sessionID)
	if useEffort {
		effort = modelEffort
	}
	paramsRaw, err := nodeassistant.W123CodexTurnParams(ctx, w123CodexBoundaryPolicies{n: n, c: c}, thread, inputRaw,
		model, effort, mode, c.StartedWith().MemDir, execution.IsRouter(), writeBoundary, permissions)
	if err != nil {
		return err
	}
	var params map[string]any
	if err := json.Unmarshal(paramsRaw, &params); err != nil {
		return err
	}
	if c.Process().StartedWith().Agent == "codex" {
		if err := c.CheckModelEffort(model, effort); err != nil {
			return err
		}
	}
	var res struct {
		Turn struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"turn"`
	}
	// No evidence from an earlier turn survives a failed or ambiguous start.
	c.TurnAsked()
	sentAt, err := c.StartTurn(ctx, thread, params, &res)
	if err != nil {
		return err
	}
	if c.Process() != nil {
		c.Process().Printed()
	}
	n.ttft.arm(sessionID, sentAt, res.Turn.ID)
	c.TurnAccepted(thread, res.Turn.ID, res.Turn.Status, mode, params)
	return nil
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

type w123CodexBoundaryPolicies struct {
	n *Node
	c *nodeassistant.CodexConn
}

func (d w123CodexBoundaryPolicies) BoundaryTurnPolicy(ctx context.Context) (json.RawMessage, error) {
	roots, err := d.n.codexBoundaryRoots(ctx, true, d.c.Process().StartedWith().Cwd, d.c.Process().StartedWith().WritePolicy)
	if err != nil {
		return nil, err
	}
	if len(roots) == 0 {
		return nil, nil
	}
	return nodeassistant.W123CodexRaw(codexBoundaryPolicy(roots)), nil
}
