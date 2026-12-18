package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const codexAssistantClient = "persona"

var errCodexAssistantThreadUnresolved = errors.New("cannot resolve the Codex assistant's raw thread ID")

type codexThreadOptions struct {
	mode          string
	compactLimit  int
	compactPrompt string
}

func (c *codexConn) assistantMCPNames() []string {
	names := []string{"persona"}
	if !c.p.personaMCPOnly {
		names = append(names, compat.MCPServer)
	}
	return names
}

func (n *Node) codexAssistantConfig(key string, servers []string, opts codexThreadOptions) map[string]any {
	return nodekit.CodexAssistantConfig(nodekit.CodexThreadConfig(opts.compactLimit, opts.compactPrompt),
		servers, n.bin, assistantMCPEnv(key, n.dir), codexToolTimeout)
}

// start does the handshake and opens the thread: thread/start for a new conversation (Codex picks the id),
// thread/resume for an existing one.
func (c *codexConn) start(ctx context.Context, id, cwd string, resume bool, startup ...codexThreadOptions) error {
	n := c.p.ownerOr(c.n)
	var init struct {
		CodexHome string `json:"codexHome"`
	}
	clientName := codexAssistantClient
	if c.p.agent == traexAgent {
		clientName = "traex-persona"
	}
	if err := c.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": clientName, "title": "Persona", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true, "requestAttestation": false},
	}, &init); err != nil {
		return err
	}
	home := canonicalCodexHome(init.CodexHome, n.home)
	if c.resumeSource.home != "" && home != c.resumeSource.home {
		return errors.New("Codex did not attest the expected home")
	}
	if c.p.agent == "codex" && !resume && n.codices != nil &&
		(home == "" || n.sessionScope != nil && !sameScopePath(home, n.sessionScope.codex)) {
		return errors.New("Codex did not attest an eligible home")
	}
	if err := c.send(map[string]any{"jsonrpc": "2.0", "method": "initialized"}); err != nil {
		return err
	}
	if c.p.agent == "codex" && c.p.model.Model == "" && (c.p.launcher == "" || c.p.launcher == "codex") {
		if err := validateCodexConfigModel(firstNonEmpty(init.CodexHome, n.codexHome())); err != nil {
			return err
		}
	}
	// The extensions' skills are installed for Claude under .claude/skills (assistantLarkEnv); Codex reads the same format.
	if err := c.call(ctx, "skills/extraRoots/set", map[string]any{"extraRoots": []string{filepath.Join(cwd, ".claude", "skills")}}, nil); err != nil {
		n.logger.Printf("assistant codex: skills root: %v", err)
	}
	var opts codexThreadOptions
	if len(startup) > 0 {
		opts = startup[0]
	}
	mode := firstNonEmpty(opts.mode, n.codexPermissionMode(id))
	params := map[string]any{"cwd": cwd}
	if c.p.agent == traexAgent {
		mode = traexPermissionMode(c.p.origin, mode)
		if mode != proto.ModeBypass {
			params["approvalsReviewer"] = "user"
		}
	}
	if mode != "" {
		approval, sandbox := codexPolicy(mode)
		params["approvalPolicy"], params["sandbox"] = approval, sandbox
	}
	mainCodex := c.p.agent == "codex" && c.p.model.IsMain && c.p.origin != originInbox
	writeBoundary := mainCodex && n.codexBoundaryApplies(ctx, c.p.writeLaunchPolicy)
	if c.p.agent == "codex" {
		config := n.codexAssistantConfig(c.key, c.assistantMCPNames(), opts)
		if writeBoundary {
			if err := c.trustBoundaryHook(ctx, cwd, config); err != nil {
				return err
			}
		}
		if mainCodex {
			nodekit.DefaultMainToolOutput(ctx, cwd, config, c.call)
		}
		params["config"] = config
	}
	if writeBoundary && !codexModeIsReadOnly(mode) {
		params["approvalPolicy"], params["approvalsReviewer"] = "on-request", "user"
		roots, err := n.codexBoundaryRoots(ctx, true, cwd, c.p.writeLaunchPolicy)
		if err != nil {
			return err
		}
		if len(roots) > 0 && !codexModeIsReadOnly(mode) {
			params["approvalPolicy"], params["sandbox"] = "on-request", "workspace-write"
		}
	}
	if c.p.model.Model != "" {
		params["model"] = c.p.model.Model
	}
	// AGENTS.md supplies the bounded entry. Codex has no native .agents/rules loader, so the exact remainder
	// travels on both start and resume through its authoritative developer-instruction channel.
	remainder, err := assistantInstructionRemainder(cwd, true)
	if err != nil {
		return err
	}
	memoryPrompt := ""
	if c.p.origin != originInbox && n.assistantOrigin(id) != originInbox && !(oneMemory(cwd) && n.assistantLark(ctx).AutoMemoryOff) {
		memoryPrompt = codexMemoryPrompt(c.memDir)
	}
	system := c.p.model.systemLayer()
	if c.p.agent == "codex" && c.p.origin != originInbox {
		system = n.localSystemLayer(cwd, c.p.model)
	}
	if dev := prompts.RenderCodexInstructions(memoryPrompt, joinInstructionRemainderAndPolicy(remainder, system)); dev != "" {
		params["developerInstructions"] = dev
	}
	var res struct {
		Model          string          `json:"model"`
		ServiceTier    json.RawMessage `json:"serviceTier"`
		ApprovalPolicy json.RawMessage `json:"approvalPolicy"`
		Sandbox        struct {
			Type string `json:"type"`
		} `json:"sandbox"`
		Thread struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		} `json:"thread"`
	}
	method := "thread/start"
	rawID := id
	if resume {
		method = "thread/resume"
		if c.resumeSource.thread != "" {
			if err := n.checkAssistantDir(c.p.cwd, n.assistantManagerID.Load()); err != nil {
				return err
			}
			rawID = c.resumeSource.thread
		} else if c.p.agent == "codex" && strings.HasPrefix(id, "c0de-") {
			return errCodexAssistantThreadUnresolved
		}
		params["threadId"] = rawID
		params["excludeTurns"] = true
	}
	if err := c.openAssistantThread(ctx, method, params, &res); err != nil {
		if resume && nodekit.IsCodexArchivedError(err) {
			n.logger.Printf("assistant codex %s: thread is archived, unarchiving once and retrying resume", short(id))
			if unarchiveErr := c.call(ctx, "thread/unarchive", map[string]any{"threadId": rawID}, nil); unarchiveErr != nil {
				return fmt.Errorf("codex thread %s is archived and could not be unarchived: %w", short(id), unarchiveErr)
			}
			if retryErr := c.openAssistantThread(ctx, method, params, &res); retryErr != nil {
				return retryErr
			}
		} else {
			return err
		}
	}
	if writeBoundary {
		if res.Thread.ID == "" {
			return errors.New("Codex did not return a thread id for the main conversation write hook")
		}
		if err := c.attestBoundaryHook(ctx, res.Thread.ID); err != nil {
			return err
		}
	}
	if writeBoundary && !codexModeIsReadOnly(mode) {
		var approval string
		if err := json.Unmarshal(res.ApprovalPolicy, &approval); err != nil || approval != "on-request" {
			return errors.New("Codex did not attest the main conversation's approval policy")
		}
		if params["sandbox"] == "workspace-write" && res.Sandbox.Type != "workspaceWrite" {
			return errors.New("Codex did not attest the main conversation's workspace sandbox")
		}
	}
	if res.Thread.ID == "" {
		return errors.New("no thread id")
	}
	threadPath := stripWinExtendedPath(res.Thread.Path)
	sessionID := res.Thread.ID
	if c.p.agent == "codex" && !resume && n.codices != nil {
		sessionID = n.registerCodexAssistant(home, res.Thread.ID, threadPath)
		if sessionID == "" {
			return errCodexAssistantThreadUnresolved
		}
	} else if rawID != id {
		sessionID = id
	}
	if resume && res.Thread.ID != rawID {
		if c.p.agent == traexAgent {
			return errors.New("TRAE CLI returned a different thread on resume")
		}
		if st, ok := n.state.get(id); ok && st.SegmentOperation != "" && st.AwaitingFirstMessage {
			return missingSegmentGeneration(ctx)
		}
		if c.resumeSource.home != "" {
			return errors.New("Codex returned a different thread on resume")
		}
	}
	if c.p.agent == traexAgent {
		wantApproval, _ := codexPolicy(mode)
		wantSandbox := codexSandboxPolicy(mode, "")["type"]
		var approval string
		if err := json.Unmarshal(res.ApprovalPolicy, &approval); err != nil || approval != wantApproval || res.Sandbox.Type != wantSandbox {
			return errors.New("TRAE CLI did not attest the requested approval and sandbox policy")
		}
	}
	if c.p.runner != nil && sessionID != id {
		if err := runnerSlots.bindSession(c.p.runner, appServerRunnerSlot(n.dir, sessionID)); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.threadID = res.Thread.ID
	if !resume && c.p.agent == "codex" {
		c.title = nodekit.NewCodexThreadTitle(c.threadID, c.call)
	}
	// A new mode needs thread/start or thread/resume to confirm it. Turn replies do not echo policy.
	c.policy = nodekit.CodexPolicy{}
	if !resume || rawID == res.Thread.ID {
		spec := codexPolicySpec(mode)
		c.policy = nodekit.ConfirmThread(sessionID, c.threadID, mode, spec.approval, spec.turnType, res.ApprovalPolicy, res.Sandbox.Type)
	}
	c.speedModel = res.Model
	c.serviceTier = codexServiceTier(res.ServiceTier)
	c.mu.Unlock()
	n.mu.Lock()
	c.p.mu.Lock()
	c.p.id = sessionID
	c.p.mu.Unlock()
	if threadPath != "" {
		n.paths[sessionID] = threadPath // Codex said so (CODEX_HOME may not be ~/.codex)
		if n.pathsAt == nil {
			n.pathsAt = map[string]time.Time{}
		}
		n.pathsAt[sessionID] = time.Now()
	}
	n.mu.Unlock()
	if c.p.agent == "codex" {
		c.loadSpeedModels(ctx)
	}
	if c.nameGates != nil { // larkCheck records what it confirmed under this id (p.id): the addresses stand for it from now on
		c.nameGates(sessionID)
	}
	return nil
}

// openAssistantThread gives a writer outside this node's runner table a brief chance to exit.
// A retry here only opens the thread. The assistant has not sent any user input.
func (c *codexConn) openAssistantThread(ctx context.Context, method string, params map[string]any, out any) error {
	err := c.call(ctx, method, params, out)
	if method != "thread/resume" || c.p.agent != "codex" {
		return err
	}
	return nodekit.RetryCodexResume(ctx, err, codexWriterConflict, func(retry context.Context) error {
		return c.call(retry, method, params, out)
	})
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

// codexPolicy maps the explicitly selected permission mode or capability level to native thread and turn settings.
// Full access disables command approvals; connector confirmations remain in their proxies and CLI wrappers.
func codexPolicy(mode string) (approval, sandbox string) {
	spec := codexPolicySpec(mode)
	return spec.approval, spec.threadSandbox
}

// codexSandboxPolicy is the turn's sandbox. Read-only uses readOnly with networkAccess enabled (for loopback reporting
// and HTTPS reads while kernel-denying disk writes); workspace-write keeps network open under untrusted approvals and
// closed under on-request/auto so network egress escalates; full access uses dangerFullAccess.
func codexSandboxPolicy(mode, memDir string) map[string]any {
	return codexPolicySpec(mode).sandboxPolicy(memDir)
}

// deliver starts an idle thread or sends a follow-up to the active thread.
// live is the optional <persona-context> block (assistant_context.go).
func (c *codexConn) deliver(ctx context.Context, live, text string, images []proto.Image, skills ...assistantskills.Entry) error {
	n := c.p.ownerOr(c.n)
	input := []map[string]any{}
	for _, skill := range skills {
		input = append(input, map[string]any{"type": "skill", "name": skill.Name, "path": skill.Path})
	}
	if live != "" {
		input = append(input, map[string]any{"type": "text", "text": live, "text_elements": []any{}})
	}
	if strings.TrimSpace(text) != "" || len(images) == 0 {
		input = append(input, map[string]any{"type": "text", "text": text, "text_elements": []any{}})
	}
	// Local files: the rollout records their paths, which the app shows as thumbnails (transcript/codex.go).
	paths, err := n.saveImages(images)
	if err != nil {
		return err
	}
	for _, p := range paths {
		input = append(input, map[string]any{"type": "localImage", "path": p})
	}
	c.p.mu.Lock()
	sessionID := c.p.id
	model := c.p.model.Model
	isMain := c.p.model.IsMain
	useEffort, modelEffort := c.p.model.UseEffort, c.p.model.Effort
	c.p.mu.Unlock()
	c.mu.Lock()
	thread, turn := c.threadID, c.turnID
	waiting := len(c.asks) != 0
	c.mu.Unlock()
	_, main := n.writeBoundaryMain(sessionID)
	writeBoundary := c.p.agent == "codex" && (main || isMain) && c.p.origin != originInbox && n.codexBoundaryApplies(ctx, c.p.writeLaunchPolicy)
	if writeBoundary {
		if err := c.attestBoundaryHook(ctx, thread); err != nil {
			return err
		}
	}
	if turn != "" {
		// Older Assistant sends omit the choice and merge into the live turn.
		if explicitQueue(ctx) || waiting || c.p.compactionInProgress() || n.steerBlocked(sessionID) {
			return c.queueInput(ctx, thread, input)
		}
		err := c.call(ctx, "turn/steer", map[string]any{"threadId": thread, "input": input, "expectedTurnId": turn}, nil)
		if err == nil {
			if c.p != nil {
				c.p.printed()
			}
			return nil
		}
		if !codexNoActiveTurn(err) {
			return codexSendError(err)
		}
	}
	_, effort := n.modesOf(sessionID)
	mode := n.codexPermissionMode(sessionID)
	if useEffort {
		effort = modelEffort
	}
	params := map[string]any{"threadId": thread, "input": input}
	if c.p.agent == traexAgent {
		mode = traexPermissionMode(c.p.origin, mode)
		if mode != proto.ModeBypass {
			params["approvalsReviewer"] = "user"
		}
		params["capabilities"] = map[string]any{"mcpServers": c.assistantMCPNames(), "skills": nil}
	}
	if mode != "" {
		approval, _ := codexPolicy(mode)
		params["approvalPolicy"], params["sandboxPolicy"] = approval, codexSandboxPolicy(mode, c.memDir)
	}
	if writeBoundary && !codexModeIsReadOnly(mode) { // a read-only turn writes nothing: no roots to look up
		params["approvalPolicy"], params["approvalsReviewer"] = "on-request", "user"
		roots, err := n.codexBoundaryRoots(ctx, true, c.p.cwd, c.p.writeLaunchPolicy)
		if err != nil {
			return err
		}
		if len(roots) > 0 {
			params["approvalPolicy"], params["sandboxPolicy"] = "on-request", codexBoundaryPolicy(roots)
		}
	}
	if model != "" {
		params["model"] = model
	}
	if effort != "" && effort != effortAuto { // auto: the model's own default, which is no effort at all for Codex
		params["effort"] = effort
	}
	var res struct {
		Turn struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"turn"`
	}
	// No evidence from an earlier turn survives a failed or ambiguous start.
	c.mu.Lock()
	c.policy.EndTurn()
	c.mu.Unlock()
	sentAt := time.Now()
	if err := c.call(ctx, "turn/start", params, &res); err != nil {
		return err
	}
	if c.p != nil {
		c.p.printed()
	}
	n.ttft.arm(sessionID, sentAt, res.Turn.ID)
	c.mu.Lock()
	if res.Turn.ID != "" && c.endedTurnID != res.Turn.ID {
		c.turnID = res.Turn.ID
		c.policy.StartTurn(thread, res.Turn.ID, res.Turn.Status, mode, params)
	}
	c.mu.Unlock()
	return nil
}

// interrupt stops the running turn; the process and its thread stay for the next message. The turn's commands go
// too: turn/interrupt leaves a running command behind as a background terminal (a `sleep 120` kept running), so
// they are cleaned up like Claude's are when its process is killed.
func (c *codexConn) interrupt(ctx context.Context) error {
	c.mu.Lock()
	thread, turn := c.threadID, c.turnID
	c.mu.Unlock()
	if thread == "" {
		return nil
	}
	if turn != "" {
		if err := c.call(ctx, "turn/interrupt", map[string]any{"threadId": thread, "turnId": turn}, nil); err != nil {
			return err
		}
	}
	return c.cleanBackgroundTerminals(ctx)
}

// cleanBackgroundTerminals asks Codex to stop PTY-hosted background terminals. The response acknowledges that
// Codex queued the operation. Discard lists from before or during the RPC and keep the previous inventory until
// a subsequent list observes what is running.
func (c *codexConn) cleanBackgroundTerminals(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	if thread == "" {
		return nil
	}
	p := c.p
	p.mu.Lock()
	p.tasksCleaning++
	p.invalidateUpdateTasksLocked()
	p.mu.Unlock()
	err := c.call(ctx, "thread/backgroundTerminals/clean", map[string]any{"threadId": thread}, nil)
	p.mu.Lock()
	p.tasksCleaning--
	p.invalidateUpdateTasksLocked()
	p.mu.Unlock()
	if err != nil {
		p.ownerOr(c.n).logger.Printf("assistant codex %s: clean background terminals: %v", short(thread), err)
	}
	return err
}

// compact asks Codex to compact the thread (the user's compaction, assistant_compact.go); it reports the end with
// thread/compacted or a contextCompaction item, or a turn that ends without one.
func (c *codexConn) compact(ctx context.Context) error {
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	return c.call(ctx, "thread/compact/start", map[string]any{"threadId": thread}, nil)
}

// compacted: Codex compacted the thread; the user's compaction, if one was running, is done.
func (c *codexConn) compacted() {
	c.p.ownerOr(c.n).contextCompacted(c.p.id) // the snapshots it had seen were summarized away (assistant_context.go)
	c.p.mu.Lock()
	manual := c.p.manual
	c.p.manual, c.p.compacting = false, false
	c.p.mu.Unlock()
	c.compactedInTurn(manual) // whether it made room, the next request says (assistant_codex_compaction_loop.go)
	if manual {
		c.p.ownerOr(c.n).compactionEnded(c.p.id, "")
	}
}

// readBackgroundTasks requires the app-server to return an explicit terminal inventory.
func (c *codexConn) readBackgroundTasks(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	if thread == "" {
		return nil, errors.New("no Codex thread for background inventory")
	}
	var res struct {
		Data *[]*struct {
			Command string `json:"command"`
		} `json:"data"`
	}
	if err := c.call(ctx, "thread/backgroundTerminals/list", map[string]any{"threadId": thread}, &res); err != nil {
		return nil, err
	}
	if res.Data == nil {
		return nil, errors.New("Codex background inventory is missing")
	}
	tasks := make([]string, 0, len(*res.Data))
	for _, t := range *res.Data {
		if t == nil {
			return nil, errors.New("Codex background terminal entry is null")
		}
		tasks = append(tasks, "后台命令："+unwrapShell(t.Command))
	}
	return tasks, nil
}

// refreshIdleCodexTasks refreshes a live, idle Codex process's cached background terminals.
// Codex app-server emits no push notification when a background terminal exits, so callers
// refresh before letting stale tasks block a restart.
func (p *assistantProc) refreshIdleCodexTasks(ctx context.Context, requireObservation bool) {
	p.mu.Lock()
	done := p.tasksSyncDone
	refresh := p.cx != nil && !p.busy && !p.compacting && (done != nil || len(p.tasks) > 0 || requireObservation && !p.tasksObserved)
	p.mu.Unlock()
	if refresh && p.alive() {
		if done != nil {
			p.cx.waitTaskSync(ctx, done)
		} else {
			p.cx.syncTasks(ctx)
		}
	}
}

// Only the creating connection of an adopted Codex thread owns its raw ID and last acknowledged name.
func (n *Node) codexAssistantTitle(id string) *nodekit.CodexThreadTitle {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || p.cx == nil || p.stopped.Load() {
		return nil
	}
	p.cx.mu.Lock()
	defer p.cx.mu.Unlock()
	return p.cx.title
}
