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

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Translate only settings that can be preserved on the server that will own the
// thread. For example, a profile or a provider wrapper can change its identity.
// The parsing core lives in codexstart; this wrapper rebuilds the wire params
// map the live app-server call and the tests consume.
func codexStartParams(argv []string, cwd string, e modelExecution) (params map[string]any, endpoint string) {
	argv = codexstart.WithoutDefaultModel(argv)
	plan := codexstart.PlanArgs(argv, cwd, codexstart.NewExecution(e.Model, e.Effort, e.ServiceTier), codex.StartPorts())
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
	return codexstart.ShouldPrepare(codexstart.WithoutDefaultModel(argv), cwd,
		codexstart.NewExecution(runs.Model, runs.Effort, runs.ServiceTier), dedicatedInstructions, codex.StartPorts())
}

func codexStartHasReadOnlyNetworkConfig(params map[string]any) bool {
	cfg, _ := params["config"].(map[string]any)
	mode, _ := cfg["sandbox_mode"].(string)
	profile, _ := cfg["default_permissions"].(string)
	return codex.StartHasReadOnlyNetworkConfig(mode, profile)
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
		ResolveSocket: codexdaemon.SocketPath,
		Lstat:         os.Lstat,
		Private:       codexdaemon.PrivateSocket,
		Refused:       codexdaemon.SocketRefused,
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
			if secgate.OpGuardActive(n.dir) {
				restore = append(restore, secgate.OpGuardEnvList(n.dir)...)
				restore = append(restore, secgate.OpGuardBinCarrierEnv+"="+secgate.OpGuardBinDir(n.dir))
			}
			shell := codexStartShellProgram()
			plan := codexstart.PlanDaemonCommand(shell, shellFlag(shell), codexstart.ShellRestoreEnv, secgate.OpGuardShellRestorePathSnippet,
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
	if _, _, err := codexdaemon.ValidateEndpoint(endpoint); err != nil {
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

// sendFirst sends a new thread its first message, once, over the connection that made it, whichever others list the
// thread by now. That connection gone, any other that has the thread is asked as for every message; while there is none,
// the message waits (codexstart.SendFirst). began: when the start did.
func (t *codexPreparedThread) sendFirst(ctx context.Context, text string, began time.Time) error {
	n, own := t.server.n, withSessionRoute(ctx, proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: remoteRouteID(t.server)})
	return codexstart.SendFirst(ctx, began, func() (nobody bool, err error) {
		if err = n.sendCodex(own, t.public, text, nil); rpcCode(err) != codeRouteUnavailable {
			return false, err
		}
		if _, _, err = n.codexOwner(t.public); errors.Is(err, errCodexNoOwner) {
			if src, ok := n.codexSource(t.public); !ok || !codexDesktopChat(src) { // the Codex App may have it
				return true, codexOwnerRefusal(err, "")
			}
		}
		return false, n.sendCodex(ctx, t.public, text, nil)
	})
}

func (t *codexPreparedThread) discard() {
	c := t.server
	c.mu.Lock()
	if c.discardedStarts == nil {
		c.discardedStarts = map[string]time.Time{}
	}
	c.discardedStarts[t.raw] = time.Now()
	c.queues.Forget(c.threads[t.raw].publicID)
	delete(c.threads, t.raw)
	c.mu.Unlock()
	r := c.n.codices
	r.mu.Lock()
	delete(r.threads, codexSourceID(c.spec.Home, t.raw, r.config.LegacyHome))
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	params := map[string]any{"threadId": t.raw}
	_ = c.wire.Call(ctx, "thread/unsubscribe", params, nil)
	// A history read can leave an empty rollout. Use Codex's reversible archive
	// operation so that the abandoned start is also removed from active history.
	if codexstart.RolloutExists(t.path) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := c.wire.Call(ctx, "thread/archive", params, nil); err != nil {
			c.n.logf("codex %s: archive unused thread: %v", t.raw, err)
		}
	}
	c.n.notifyCodex()
}

// A nil thread and nil error allow terminal fallback. An ambiguous creation error
// stops the start: retrying could create a second conversation.
func (n *Node) prepareCodexEffort(ctx context.Context, launch host.Launcher, argv []string, cwd string, e modelExecution, reportToken string) (*codexPreparedThread, error) {
	if n.codices == nil {
		return nil, nil
	}
	params, endpoint := codexStartParams(argv, cwd, e)
	if params == nil {
		return nil, nil
	}
	if reportToken != "" {
		if endpoint != "" {
			return nil, errors.New("Codex read-only reporting channel cannot be attached to an explicit --remote app-server")
		}
		readonlyreport.AddThreadConfig(params, n.bin, n.dir, reportToken)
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
	if sourced, _ := modelswitch.CodexModelSource(argv, append(os.Environ(), modelswitch.ModelSourceEnvironment(e.Source, n.bin)...), cwd, n.home); len(sourced) != len(argv) {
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
	var models map[string]agentexec.CodexModelEfforts
	if e.Effort != "" {
		models = c.startEffortModels(ctx)
		if model, _ := params["model"].(string); model != "" {
			if err := codexstart.CheckCatalogEffort(models, model, e.Effort); err != nil {
				return nil, err
			}
		}
	}
	var reply codex.ThreadReply[remoteThreadData]
	err := c.wire.Call(ctx, "thread/start", params, &reply)
	var re *nodekit.CodexError
	if errors.As(err, &re) && codexstart.MethodNotFound(re.Code) {
		return nil, nil // the server has no thread/start method
	}
	if err != nil {
		return nil, readonlyreport.Refusal(reportToken, err)
	}
	if !validID(reply.Thread().ID) {
		return nil, readonlyreport.Refusal(reportToken, errors.New("Codex thread/start returned no valid thread ID"))
	}
	t := &codexPreparedThread{server: c, raw: reply.Thread().ID, path: reply.Thread().Path}
	keep := false
	defer func() {
		if !keep {
			t.discard()
		}
	}()
	if e.Effort != "" {
		if err := codexstart.CheckCatalogEffort(models, reply.Model(), e.Effort); err != nil {
			return nil, err
		}
	}
	if reply.Thread().Ephemeral {
		return nil, readonlyreport.Refusal(reportToken, errors.New("Codex app-server created an ephemeral thread that cannot be resumed"))
	}
	// Check effective permissions before resuming so terminal fallback can preserve the flags.
	if wantApproval, explicit := params["approvalPolicy"].(string); !codexStartPreservesWriteAccess(params, reply.Sandbox()) ||
		explicit && !codexstart.ApprovalPolicyMatches(reply.ApprovalPolicy(), wantApproval) {
		return nil, readonlyreport.OptionalRefusal(reportToken, "thread/start did not preserve the requested read-only permissions")
	}
	tier := transcript.CodexServiceTier(reply.ServiceTier())
	if e.ServiceTier != "" && e.ServiceTier != tier {
		return nil, readonlyreport.OptionalRefusal(reportToken, "thread/start did not preserve the requested service tier")
	}
	needsSettingsMaterialize := false
	if reply.Thread().Path != "" && !codexstart.RolloutExists(reply.Thread().Path) {
		// Codex 0.169+ defers the rollout until the first turn. A full read of a
		// paginated thread writes its initial history before listing turns. On
		// 0.169.1+ that listing returns -32601 (list_turns is not supported yet)
		// until settings are written to the materialized thread. Confirm the file
		// before applying settings.
		if reply.Thread().HistoryMode == "paginated" {
			err := c.wire.Call(ctx, "thread/read", map[string]any{"threadId": t.raw, "includeTurns": true}, nil)
			var readErr *nodekit.CodexError
			if err != nil {
				if errors.As(err, &readErr) && codexstart.ListTurnsUnsupported(readErr.Code, readErr.Message) {
					needsSettingsMaterialize = true
				} else {
					return nil, readonlyreport.Refusal(reportToken, err)
				}
			}
		}
		if !codexstart.RolloutExists(reply.Thread().Path) {
			if endpoint != "" {
				return nil, errors.New("Codex app-server did not persist the new thread for resume")
			}
			return nil, readonlyreport.OptionalRefusal(reportToken, "app-server created a thread but did not persist its rollout for resume")
		}
	}
	effort, err := reply.PrepareSettings(ctx, c.wire.Call, e.Effort, needsSettingsMaterialize)
	if err != nil {
		return nil, readonlyreport.OptionalRefusal(reportToken, err.Error())
	}
	if reportToken != "" {
		if err := readonlyreport.VerifyPreparedStatus(ctx, t.raw, c.wire.Call, func(err error) bool {
			var re *nodekit.CodexError
			return errors.As(err, &re) && codexstart.MethodNotFound(re.Code)
		}); err != nil {
			return nil, readonlyreport.Refusal(reportToken, err)
		}
	}
	threadPath := stripWinExtendedPath(reply.Thread().Path)
	t.public = n.registerCodex(c.spec.Home, t.raw, threadPath)
	if t.public == "" || n.codexBlocked(t.public) {
		return nil, readonlyreport.OptionalRefusal(reportToken, "could not register the prepared thread")
	}
	c.mu.Lock()
	thread := c.threads[t.raw]
	thread.id, thread.publicID, thread.cwd, thread.path = t.raw, t.public, cwd, threadPath
	thread.model, thread.effort, thread.joined, thread.status = reply.Model(), effort, true, proto.StatusDone
	thread.serviceTier = tier
	if thread.permissions.Revision() == 0 {
		reply.Observe(&thread.permissions)
	}
	thread.created = time.Now()
	c.queues.BeginThread(t.public, false)
	thread.revision++
	if thread.files == nil {
		thread.files = map[string][]string{}
	}
	if thread.queueEpoch == nil {
		thread.queueEpoch = new(byte)
	}
	c.threads[t.raw] = thread
	c.mu.Unlock()
	c.checkPermissionSupport(ctx, thread)
	keep = true
	return t, nil
}

func (c *codexRemote) startEffortModels(ctx context.Context) map[string]agentexec.CodexModelEfforts {
	c.mu.Lock()
	models := c.models
	c.mu.Unlock()
	if models == nil {
		// The connection's asynchronous model/list may still be in flight.
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		models, _ = readCodexModels(ctx, c.wire.Call)
	}
	return models
}
