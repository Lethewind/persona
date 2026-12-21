package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexStartPorts wires the node-owned TOML and capability helpers into the
// leaf argv planner.
func codexStartPorts() codexstart.Ports {
	return codexstart.NewPorts(
		func(raw string) int { return int(codexReadOnlyNetworkConfigBit(raw)) },
		func(raw string) (string, bool) {
			override := map[string]any{}
			if err := setSourceOverride(override, raw); err != nil {
				return "", false
			}
			instructions, ok := override["developer_instructions"].(string)
			return instructions, ok
		},
	)
}

// Translate only settings that can be preserved on the server that will own the
// thread. For example, a profile or a provider wrapper can change its identity.
// The parsing core lives in codexstart; this wrapper rebuilds the wire params
// map the live app-server call and the tests consume.
func codexStartParams(argv []string, cwd string, e modelExecution) (params map[string]any, endpoint string) {
	argv = withoutCodexDefaultModel(argv)
	plan := codexstart.PlanArgs(argv, cwd, codexstart.NewExecution(e.Model, e.Effort, e.ServiceTier), codexStartPorts())
	if !plan.OK() {
		return nil, ""
	}
	params = map[string]any{}
	for _, f := range plan.WireFields() {
		params[f.Key()] = f.Value()
	}
	config := map[string]any{}
	for _, raw := range plan.ConfigOverrides() {
		if err := setSourceOverride(config, raw); err != nil {
			return nil, ""
		}
	}
	if plan.Effort() != "" {
		config["model_reasoning_effort"] = plan.Effort()
	}
	if len(config) != 0 {
		params["config"] = config
	}
	return params, plan.Endpoint()
}

func shouldPrepareCodexThread(argv []string, cwd string, runs modelExecution, dedicatedInstructions bool) bool {
	return codexstart.ShouldPrepare(withoutCodexDefaultModel(argv), cwd,
		codexstart.NewExecution(runs.Model, runs.Effort, runs.ServiceTier), dedicatedInstructions, codexStartPorts())
}

func codexStartPreservesWriteAccess(params map[string]any, sandbox json.RawMessage) bool {
	roots, _ := params["runtimeWorkspaceRoots"].([]string)
	mode, explicit := params["sandbox"].(string)
	return codexstart.PreservesWriteAccess(roots, mode, explicit, codexStartHasReadOnlyNetworkConfig(params), sandbox, sameDir)
}

func (n *Node) readyStartRemote(home, endpoint string) *codexRemote {
	n.codices.mu.Lock()
	var remote *codexRemote
	for _, c := range n.codices.remotes {
		if c.spec.Home == home && c.spec.Endpoint == endpoint {
			remote = c
			break
		}
	}
	n.codices.mu.Unlock()
	if remote != nil {
		remote.mu.Lock()
		defer remote.mu.Unlock()
		if remote.ready {
			return remote
		}
	}
	return nil
}

func codexDaemonNeedsStart(ctx context.Context, socket string) bool {
	return codexstart.DaemonNeedsStart(ctx, socket, codexstart.SocketProbePorts{
		ResolveSocket: codexSocketPath,
		Lstat:         os.Lstat,
		Private:       privateSocket,
		Refused:       codexSocketRefused,
	})
}

func (n *Node) startEffortRemote(ctx context.Context, home, endpoint, exe string, pane []string) *codexRemote {
	home = canonicalCodexHome(home, n.home)
	if home == "" {
		return nil
	}
	socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
	local := endpoint == "" || endpoint == "unix://" || endpoint == "unix://"+socket
	if local {
		endpoint = "unix://" + socket
	}
	if c := n.readyStartRemote(home, endpoint); c != nil {
		return c
	}
	cfg := n.codexInventory()
	if !local || n.sessionScope != nil || cfg.Discovery != nil && !*cfg.Discovery {
		return nil
	}
	if codexDaemonNeedsStart(ctx, socket) {
		daemonDir := n.codexDaemonDir()
		if daemonDir == "" {
			return nil
		}
		cmd := exec.CommandContext(ctx, exe, "app-server", "daemon", "start")
		var daemonExtraEnv []string
		if runtime.GOOS != "windows" {
			// Load the launcher's shell environment, then restore the selected Codex home and the
			// 1Password CLI guard after interactive rc files run.
			restore := []string{"CODEX_HOME=" + home}
			if opGuardActive(n.dir) {
				restore = append(restore, opGuardEnvList(n.dir)...)
				restore = append(restore, opGuardBinCarrierEnv+"="+opGuardBinDir(n.dir))
			}
			shell := codexStartShellProgram()
			plan := codexstart.PlanDaemonCommand(shell, shellFlag(shell), codexShellRestoreEnv, opGuardShellRestorePathSnippet,
				"persona-codex-daemon", daemonDir, exe, restore)
			cmd = exec.CommandContext(ctx, plan.Program(), plan.Args()...)
			daemonExtraEnv = plan.ExtraEnv()
		}
		cmd.Dir = daemonDir
		env := append(append(cmd.Environ(), pane...), codexStartMarker, "CODEX_HOME="+home)
		env = withOpGuardEnv(env, n.dir)
		cmd.Env = append(env, daemonExtraEnv...)
		cmd.WaitDelay = time.Second
		if err := cmd.Run(); err != nil {
			return nil
		}
	}
	if _, _, err := validateCodexEndpoint(endpoint); err != nil {
		return nil
	}
	n.discoverCodex()
	// The node's regular inventory loop owns this connection beyond the start.
	for ctx.Err() == nil {
		if c := n.readyStartRemote(home, endpoint); c != nil {
			return c
		}
		sleepCtx(ctx, 100*time.Millisecond)
	}
	return nil
}

type codexPreparedThread struct {
	server      *codexRemote
	raw, public string
	path        string
}

func (t *codexPreparedThread) attachArgs(argv []string) []string {
	return codexstart.AttachArgs(argv, t.server.spec.Endpoint, t.raw)
}

func (t *codexPreparedThread) discard() {
	c := t.server
	c.mu.Lock()
	if c.discardedStarts == nil {
		c.discardedStarts = map[string]time.Time{}
	}
	c.discardedStarts[t.raw] = time.Now()
	delete(c.threads, t.raw)
	c.mu.Unlock()
	r := c.n.codices
	r.mu.Lock()
	delete(r.threads, codexSourceID(c.spec.Home, t.raw, r.config.LegacyHome))
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	params := map[string]any{"threadId": t.raw}
	_ = c.wire.call(ctx, "thread/unsubscribe", params, nil)
	// A history read can leave an empty rollout. Use Codex's reversible archive
	// operation so that the abandoned start is also removed from active history.
	if codexRolloutExists(t.path) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := c.wire.call(ctx, "thread/archive", params, nil); err != nil {
			c.n.logf("codex %s: archive unused thread: %v", t.raw, err)
		}
	}
	c.n.notifyCodex()
}

func codexRolloutExists(path string) bool { return codexstart.RolloutExists(path) }

// A nil thread and nil error allow terminal fallback. An ambiguous creation error
// stops the start: retrying could create a second conversation.
func (n *Node) prepareCodexEffort(ctx context.Context, launch host.Launcher, argv []string, cwd string, e modelExecution) (*codexPreparedThread, error) {
	if n.codices == nil {
		return nil, nil
	}
	params, endpoint := codexStartParams(argv, cwd, e)
	if params == nil {
		return nil, nil
	}
	if owner, ok := launch.(interface{ Kind() string }); ok && owner.Kind() == host.Orca && endpoint == "" {
		return nil, nil
	}
	pane := codexPaneEnv(launch)
	exe, home, _ := n.codexStartCLI(ctx, argv, pane, nil, cwd)
	if exe == "" || !sameDir(home, n.codexHome()) {
		return nil, nil
	}
	// Process-specific attribution headers depend on environment bindings that a
	// shared daemon cannot inherit. Preserve that launcher's native configuration.
	if sourced, _ := codexModelSource(argv, append(os.Environ(), modelSourceEnvironment(e.Source, n.bin)...), cwd, n.home); len(sourced) != len(argv) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c := n.startEffortRemote(ctx, home, endpoint, exe, pane)
	if c == nil {
		return nil, nil
	}
	// The app-server accepts even efforts outside its model catalog in thread/start
	// and settings/update. Validate the selected model when the catalog knows it.
	var models map[string]codexModelEfforts
	if e.Effort != "" {
		models = c.startEffortModels(ctx)
		if model, _ := params["model"].(string); model != "" {
			if err := checkCodexStartEffort(models, model, e.Effort); err != nil {
				return nil, err
			}
		}
	}
	var reply struct {
		Thread      remoteThreadData
		ServiceTier json.RawMessage `json:"serviceTier"`
		Model       string
		Effort      string          `json:"reasoningEffort"`
		Sandbox     json.RawMessage `json:"sandbox"`

		ApprovalPolicy json.RawMessage `json:"approvalPolicy"`
	}
	err := c.wire.call(ctx, "thread/start", params, &reply)
	var re *codexError
	if errors.As(err, &re) && codexstart.MethodNotFound(re.Code) {
		return nil, nil // the server has no thread/start method
	}
	if err != nil {
		return nil, err
	}
	if !validID(reply.Thread.ID) {
		return nil, errors.New("Codex thread/start returned no valid thread ID")
	}
	t := &codexPreparedThread{server: c, raw: reply.Thread.ID, path: reply.Thread.Path}
	keep := false
	defer func() {
		if !keep {
			t.discard()
		}
	}()
	if e.Effort != "" {
		if err := checkCodexStartEffort(models, reply.Model, e.Effort); err != nil {
			return nil, err
		}
	}
	if reply.Thread.Ephemeral {
		return nil, errors.New("Codex app-server created an ephemeral thread that cannot be resumed")
	}
	// Check effective permissions before resuming so terminal fallback can preserve the flags.
	if wantApproval, explicit := params["approvalPolicy"].(string); !codexStartPreservesWriteAccess(params, reply.Sandbox) ||
		explicit && !codexstart.ApprovalPolicyMatches(reply.ApprovalPolicy, wantApproval) {
		return nil, nil
	}
	tier := codexServiceTier(reply.ServiceTier)
	if e.ServiceTier != "" && e.ServiceTier != tier {
		return nil, nil
	}
	needsSettingsMaterialize := false
	if reply.Thread.Path != "" && !codexRolloutExists(reply.Thread.Path) {
		// Codex 0.169+ defers the rollout until the first turn. A full read of a
		// paginated thread writes its initial history before listing turns. On
		// 0.169.1+ that listing returns -32601 (list_turns is not supported yet)
		// until settings are written to the materialized thread. Confirm the file
		// before applying settings.
		if reply.Thread.HistoryMode == "paginated" {
			err := c.wire.call(ctx, "thread/read", map[string]any{"threadId": t.raw, "includeTurns": true}, nil)
			var readErr *codexError
			if err != nil {
				if errors.As(err, &readErr) && codexstart.ListTurnsUnsupported(readErr.Code, readErr.Message) {
					needsSettingsMaterialize = true
				} else {
					return nil, err
				}
			}
		}
		if !codexRolloutExists(reply.Thread.Path) {
			if endpoint != "" {
				return nil, errors.New("Codex app-server did not persist the new thread for resume")
			}
			return nil, nil
		}
	}
	effort := reply.Effort
	if e.Effort != "" {
		err = c.wire.call(ctx, "thread/settings/update", map[string]any{"threadId": t.raw, "effort": e.Effort}, nil)
		switch {
		case errors.As(err, &re) && codexstart.MethodNotFound(re.Code):
			// Older servers can confirm the start configuration in the creation reply,
			// unless paginated bootstrap still requires a settings event before resume.
			if needsSettingsMaterialize {
				return nil, nil
			}
		case err == nil || (errors.As(err, &re) && re.Code == -32602):
			// An acknowledgement has no settings. Read the live thread before opening
			// the pane, including after a rejection that may have partially applied.
			var read struct {
				Thread remoteThreadData
			}
			if err := c.wire.call(ctx, "thread/read", map[string]any{"threadId": t.raw, "includeTurns": false}, &read); err != nil || read.Thread.ID != t.raw {
				return nil, nil
			}
			effort = read.Thread.Effort
		default:
			return nil, nil
		}
		if effort != e.Effort {
			return nil, nil
		}
	} else if needsSettingsMaterialize {
		// When starting without an explicit effort on a paginated thread whose
		// materialization hit -32601 (list_turns), TUI bootstrap thread/resume also
		// fails with -32601 until a non-empty thread/settings/update writes a
		// thread_settings_applied event. Re-apply the thread's active model (or
		// effort) without overriding configured defaults.
		update := map[string]any{"threadId": t.raw}
		switch {
		case reply.Model != "":
			update["model"] = reply.Model
		case reply.Effort != "":
			update["effort"] = reply.Effort
		default:
			return nil, nil
		}
		if err := c.wire.call(ctx, "thread/settings/update", update, nil); err != nil {
			return nil, nil
		}
	}
	threadPath := stripWinExtendedPath(reply.Thread.Path)
	t.public = n.registerCodex(c.spec.Home, t.raw, threadPath)
	if t.public == "" || n.codexBlocked(t.public) {
		return nil, nil
	}
	c.mu.Lock()
	thread := c.threads[t.raw]
	thread.id, thread.publicID, thread.cwd, thread.path = t.raw, t.public, cwd, threadPath
	thread.model, thread.effort, thread.joined, thread.status = reply.Model, effort, true, proto.StatusDone
	thread.serviceTier = tier
	thread.created = time.Now()
	thread.revision++
	if thread.files == nil {
		thread.files = map[string][]string{}
	}
	c.threads[t.raw] = thread
	c.mu.Unlock()
	keep = true
	return t, nil
}

func (c *codexRemote) startEffortModels(ctx context.Context) map[string]codexModelEfforts {
	c.mu.Lock()
	models := c.models
	c.mu.Unlock()
	if models == nil {
		// The connection's asynchronous model/list may still be in flight.
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		models, _ = readCodexModels(ctx, c.wire.call)
	}
	return models
}

func checkCodexStartEffort(models map[string]codexModelEfforts, model, effort string) error {
	m, ok := models[model]
	if !ok {
		return nil
	}
	return codexstart.CheckEffort(m.levels, model, effort)
}
