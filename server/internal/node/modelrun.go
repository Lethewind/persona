package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/modelrunreg"
	"github.com/nwverse/persona/server/internal/node/secgate/cmdrules"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// model.run (docs/assistant/model-config.md "Running API purposes on a launcher", #5823, #12027): an API purpose's
// request answered by a launcher's CLI on this computer, with the user's own login here. Supports Claude Code
// (`claude -p`), Codex (`codex exec`), and Antigravity (`agy`). Every run executes headless, once, inside a fresh temp
// directory (`persona-check-*`) that is deleted afterwards, with strict zero-tool, zero-MCP, zero-hook, and
// no-session-persistence isolation. If an installed CLI lacks required isolation flags, the run fails closed instead of
// falling back to an unisolated invocation. The prompt and the answer are never logged.

// modelRunTimeout bounds a run when the manager names no time, and modelRunMax the most it may name, should its
// rpc.cancel never come.
const (
	modelRunTimeout = 2 * time.Minute
	modelRunMax     = 10 * time.Minute

	// agyModelRunAgentName is the workspace-scoped custom agent written inside the temporary directory for each agy
	// model.run invocation. Its frontmatter clears all tools, MCP servers, skills, plugins, and shell execution.
	// The canonical value lives in modelpool; this alias keeps the node call sites and the pool file compiling.
	agyModelRunAgentName = modelpool.AgyModelRunAgentName
)

// modelRunSlots: at most this many runs at a time on this computer; the others wait within their own time.
// ponytail: a fixed two, a setting if someone's computer takes more.
var modelRunSlots = make(chan struct{}, 2)

// An API purpose's request answered by a launcher here; the handler zeroes the params it is handed.
func init() { nodeRPC(proto.MethodModelRun, (*Node).modelRun) }

// modelRun answers model.run. params are zeroed once read.
func (n *Node) modelRun(ctx context.Context, params json.RawMessage) (any, error) {
	var p proto.ModelRunParams
	err := json.Unmarshal(params, &p)
	clear(params)
	if err != nil {
		return nil, errors.New("model.run: bad params") // the decoder's error is not repeated: it may quote them
	}
	if p.Launcher != "claude" && !validNodeLauncherName(p.Launcher) {
		return nil, fmt.Errorf("model.run: invalid launcher %q", p.Launcher)
	}
	if err := n.runnableLauncher(ctx, p.Launcher, p.Configured); err != nil {
		return nil, err // a word that is no launcher here would run as a command
	}
	if err := (modelExecution{Model: p.Model}).checkModel(); err != nil {
		return nil, err
	}
	timeout := modelRunTimeout
	if p.TimeoutMS > 0 {
		timeout = min(time.Duration(p.TimeoutMS)*time.Millisecond, modelRunMax)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	timedOut := &rpc.Error{Code: proto.CodeModelRunTimeout, Message: fmt.Sprintf("model.run: no answer in %s", timeout.Round(time.Second))}
	select {
	case modelRunSlots <- struct{}{}:
		defer func() { <-modelRunSlots }()
	case <-ctx.Done():
		return nil, timedOut
	}
	// Resolve the read-only agent decision through the unified Rules engine at
	// the model-invocation purpose; the resulting family drives the strict
	// closed-set parse and the registered headless invoker.
	plan, err := n.resolveLauncherPlan(ctx, p.Launcher, agentexec.ModelInvocation)
	if err != nil {
		return nil, fmt.Errorf("model.run: %s: %w", p.Launcher, err)
	}
	agent := string(plan.Adapter.Family)
	if err := p.Orchestrator.Validate(); err != nil {
		return nil, err
	}
	if !p.Orchestrator.Empty() {
		if agent != agyAgent {
			return nil, fmt.Errorf("model.run: orchestrator settings require an Antigravity launcher")
		}
		if p.Model != "" && !proto.IsOrchestratorModelID(p.Model) {
			return nil, fmt.Errorf("model.run: orchestrator settings require an Orchestrator model")
		}
	}
	_, managed := n.managedLauncher(p.Launcher)
	rt := n.runtimeOf(p.Launcher)
	builtinAgyBacked := false
	// Permit runtime-backed execution only for the verified built-in Antigravity companion (which wraps the local `agy`
	// CLI directly) and an external one verified to be the node's own local agy sign-in (localAgyAccount, #28936):
	// either way the run is the node's own agy. Refuse all other non-managed runtimes (external agy runtimes on
	// another account, Paseo, DSH, etc.) so model.run never silently executes on a different local account or
	// unsupported runtime backend.
	if rt != nil && !managed {
		if agent != agyAgent || !n.isBuiltinAgyRuntime(rt) && !rt.localAgyRuntime() {
			return nil, fmt.Errorf("model.run: %s runs on runtime %s, which can't answer these requests: choose a Claude Code, Codex, or Antigravity launcher", p.Launcher, rt.label())
		}
		builtinAgyBacked = true
	}
	// An explicitly unknown family fails with a typed miss instead of a
	// silent default driver; known families without a headless invoker on
	// this build (omp, cursor, pi, traex) fail at the registry lookup below.
	family, err := agentexec.ParseFamily(agent)
	if err != nil {
		return nil, fmt.Errorf("model.run: %s runs %s, which can't answer these requests: choose a Claude Code, Codex, or Antigravity launcher: %w", p.Launcher, agent, err)
	}
	key := modelrunreg.KeyForFamily(family)
	invoker, err := agentexec.LookupModelInvoker(n.modelRunRegistry(), key)
	if err != nil {
		return nil, fmt.Errorf("model.run: %s runs %s, which can't answer these requests: choose a Claude Code, Codex, or Antigravity launcher: %w", p.Launcher, agent, err)
	}
	if err := validModesFor(agent, "", p.Effort); err != nil {
		return nil, err
	}
	return modelrunreg.Call(ctx, invoker, key, n, p, timedOut, builtinAgyBacked)
}

// SetDriverRegistry injects the process-level agentexec registry; direct
// construction and tests use the built-in default.
func (n *Node) SetDriverRegistry(registry *agentexec.Registry) { n.driverRegistry = registry }

func (n *Node) modelRunRegistry() *agentexec.Registry {
	if n.driverRegistry != nil {
		return n.driverRegistry
	}
	return modelrunreg.Default()
}

func (n *Node) isBuiltinAgyRuntime(h *runtimeConn) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	builtin := h.ready && h.daemon == "" && h.builtinAgy && h.hello.Runtime == agyRuntimeID
	inst := h.hello.Instance
	h.mu.Unlock()
	if !builtin {
		return false
	}
	if n.runtimeHost != nil {
		if cur := n.runtimeHost.builtinAgyInstance(); cur != "" && cur != inst {
			return false
		}
	}
	return true
}

// localAgyRuntime: h is a ready external agy companion verified to be the node's own local agy sign-in when it said
// hello (RuntimeHost.localAgyAccount).
func (h *runtimeConn) localAgyRuntime() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && h.localAgy
}

func (n *Node) builtinAgyExecutable() string {
	if n.runtimeHost != nil {
		if bin := n.runtimeHost.builtinAgyExecutable(); bin != "" {
			return bin
		}
	}
	return findAgyExecutable()
}

func mkModelRunTempDir() (string, error) {
	return os.MkdirTemp("", launcherCheckDir) // a check's name: the session list drops what a run leaves (launchercheck.go)
}

func writeTempFile(dir, name, text string) (string, error) {
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, []byte(text), 0o600)
}

// RunClaudeModel executes a single isolated turn via `claude -p`.
func (n *Node) RunClaudeModel(ctx context.Context, p proto.ModelRunParams, dir string, timedOut error) (proto.ModelRunAnswer, error) {
	defer n.removeCheckProject(dir)
	var b strings.Builder
	// -p: headless non-interactive print mode (reads prompt from stdin, exits after completion).
	b.WriteString(" -p")
	// --output-format json: emits a structured JSON envelope with result text, modelUsage, and token usage.
	b.WriteString(" --output-format json")
	// --max-turns 1: hard cap at a single model turn so no multi-step agent loop can occur.
	b.WriteString(" --max-turns 1")
	// --no-session-persistence: prevents writing session transcripts to disk or polluting user session history.
	b.WriteString(" --no-session-persistence")
	// --tools '': disables every built-in Claude Code tool (Bash, Read, Write, Edit, WebFetch, etc.).
	b.WriteString(" --tools ''")
	// --strict-mcp-config: ignores user/project MCP server configs so zero MCP tools are loaded.
	b.WriteString(" --strict-mcp-config")
	if p.System != "" {
		// --system-prompt-file: loads the system prompt from a 0600 temp file instead of exposing it on argv.
		path, err := writeTempFile(dir, "system.md", p.System)
		if err != nil {
			return proto.ModelRunAnswer{}, err
		}
		b.WriteString(" --system-prompt-file " + scriptPath(path))
	}
	if p.Model != "" {
		b.WriteString(" --model " + localShellQuote(p.Model))
	}
	if p.Effort != "" {
		b.WriteString(" --effort " + p.Effort)
	}
	// disableAllHooks: prevents user/project/Persona lifecycle hooks from executing during a background API run.
	// verbose:false keeps the output one result object whatever the user's verbose setting is (#24079).
	ours, err := writeTempFile(dir, "settings.json", `{"disableAllHooks":true,"verbose":false}`)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	settings, err := n.sourceClaudeSettings(ctx, p.Launcher, dir, n.claudeSettings(ctx, p.Launcher, ours, dir), "", modelhttp.Source{Role: "background"})
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	b.WriteString(scriptSettingsFlag(settings))
	in, err := writeTempFile(dir, "prompt.md", p.Prompt)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	cmd := loginShell(ctx, "cd "+scriptPath(dir)+" && "+n.launcherForScript(p.Launcher)+b.String()+" < "+scriptPath(in))
	if runtime.GOOS == "windows" {
		input, openErr := os.Open(in)
		if openErr != nil {
			return proto.ModelRunAnswer{}, openErr
		}
		defer input.Close()
		cmd = loginShell(ctx, n.launcherForScript(p.Launcher)+b.String())
		cmd.Dir, cmd.Stdin = dir, input
	}
	killGroupOnCancel(cmd)
	raw, runErr := cmd.CombinedOutput() // claude -p repeats no prompt: what it prints is its result or its error
	text := strings.TrimSpace(string(raw))
	if ctx.Err() != nil {
		return proto.ModelRunAnswer{}, timedOut
	}
	if r, ok := modelpool.ParseClaudeResult(text); ok && !r.IsError() {
		return proto.ModelRunAnswer{Text: r.Result(), Model: r.Model(), Usage: r.Usage()}, nil
	} else if ok {
		text = r.Result()
	}
	if low := strings.ToLower(text); strings.Contains(low, "not logged in") || strings.Contains(low, "run /login") {
		return proto.ModelRunAnswer{}, &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + p.Launcher + " is not logged in here"}
	}
	if modelpool.IsIsolationFlagError(text) {
		return proto.ModelRunAnswer{}, fmt.Errorf("model.run: %s CLI does not support required isolation flags; update %s: %s", p.Launcher, p.Launcher, checkOutput(text))
	}
	msg := checkOutput(text)
	if msg == "" && runErr != nil {
		msg = clipText(redactCheck(runErr.Error()), 400)
	}
	return proto.ModelRunAnswer{}, errors.New("model.run: " + msg)
}

// tomlString formats s as a TOML basic string (JSON string escaping is a strict subset of TOML basic strings).
func tomlString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// modelRunCodexCommand uses native execution when possible and preserves shell launchers otherwise.
func (n *Node) modelRunCodexCommand(ctx context.Context, launcher string, args []string, dir string, input *os.File) (*exec.Cmd, error) {
	if provider, ok := n.managedLauncher(launcher); ok && provider.AgentType() == "codex" {
		provider, err := n.readyManagedLauncher(ctx, launcher)
		if err != nil {
			return nil, err
		}
		bin, err := agentExecutable("codex")
		if err != nil {
			return nil, err
		}
		managed := managedEnv(provider)
		env := append(withoutEnv(os.Environ(), envNames(managed)), managed...)
		argv := launchArgv("codex", args, provider.Args, "", provider.Model, managed, "")
		return n.resolvedCodexCommand(ctx, bin, argv, withOpGuardEnv(env, n.dir), dir, input)
	}
	if cmd, handled, err := n.nativeModelRunCodexCommand(ctx, launcher, args, dir, input); handled {
		return cmd, err
	}
	var bin string
	var launch Probe
	var err error
	if words, ok := n.codexArgv(launcher); ok && len(words) == 1 && filepath.IsAbs(words[0]) {
		bin = words[0]
		launch, err = shellEnvProbe(ctx)
	} else {
		launch, err = n.codexRunProbe(ctx, launcher)
		if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(launch.File), ".ps1") {
			cmd := loginShell(ctx, localInvocation(launch.File, localShellQuote)+localShellArgs(args))
			cmd.Dir, cmd.Stdin = dir, input
			cmd.Env = append(cmd.Environ(), modelSourceEnvironment(modelhttp.Source{Role: "background"}, n.bin)...)
			return cmd, nil
		}
		if err == nil && (launch.Agent != "codex" || launch.envUnknown) {
			return nil, errors.New("model.run: cannot isolate Codex launcher")
		}
	}
	if err != nil {
		return nil, err
	}
	env := launch.Shell
	if env == nil {
		env = envListToMap(os.Environ())
	}
	for _, key := range launch.Unset {
		delete(env, key)
	}
	maps.Copy(env, launch.Env)
	if bin == "" {
		if runtime.GOOS == "windows" {
			bin = agentExecutableOnDisk("codex")
		} else {
			bin = cmdrules.ResolveBareExec("codex", env["PATH"], dir)
		}
	}
	argv := append([]string{bin}, launch.Args...)
	return n.resolvedCodexCommand(ctx, bin, append(argv, args...), envList(env), dir, input)
}

func (n *Node) codexRunProbe(ctx context.Context, launcher string) (Probe, error) {
	if launcher != "codex" || runtime.GOOS == "windows" {
		return n.launcherProbe(ctx, launcher)
	}
	script := `function __persona_run { codex "$@"; }
if [[ -n "${ZSH_VERSION-}" ]] && (( $+functions[codex] )); then
  functions[__persona_run]=$functions[codex]
fi
` + probeScript("__persona_run")
	cmd := loginShell(ctx, script)
	killGroupOnCancel(cmd)
	out, err := cmd.Output()
	if err != nil {
		return Probe{}, err
	}
	launch, ok := parseProbe(string(out))
	if !ok {
		return Probe{}, errProbeUnseen
	}
	return launch, nil
}

func (n *Node) resolvedCodexCommand(ctx context.Context, bin string, argv, env []string, dir string, input *os.File) (*exec.Cmd, error) {
	return modelpool.ResolveCodexCommand(ctx, bin, argv, env, dir, input, n.home, n.codexResolvePorts())
}

// RunCodexModel executes a single isolated turn via `codex exec`. The run
// orchestration core lives in modelpool; this adapter supplies the Node's
// command builder and redaction ports.
func (n *Node) RunCodexModel(ctx context.Context, p proto.ModelRunParams, dir string, timedOut error) (proto.ModelRunAnswer, error) {
	return modelpool.RunCodexModel(ctx, p, dir, timedOut, n.codexRunDeps())
}

// agyModelRunSettings builds the strict, zero-permission settings payload passed via `agy --settings` (cold) or written
// as the warm worker's own isolated settings.json. provider is the model provider the run's launcher implies
// (agyLauncherProvider): "gemini" sets modelProvider, "" leaves agy on its own Google sign-in. The provider is never
// read from the user's settings.json, so one launcher's channel cannot leak into another's run; only customModelsConfig
// is kept from it. Permissions, hooks, statusLine, title, and trustedWorkspaces are never inherited.
func (n *Node) agyModelRunSettings(provider string, orch *proto.OrchestratorConfig, catalog []proto.AgentModel) ([]byte, error) {
	return n.agyModelRunSettingsFrom(n.agyDataRoot(), provider, orch, catalog)
}

func agySettingsPorts() modelpool.AgySettingsPorts {
	return modelpool.NewAgySettingsPorts(agyOrchestratorSettingsMap, func(path string) (json.RawMessage, error) {
		return os.ReadFile(path)
	})
}

func (n *Node) agyModelRunSettingsFrom(dataRoot, provider string, orch *proto.OrchestratorConfig, catalog []proto.AgentModel) ([]byte, error) {
	return modelpool.AgyModelRunSettingsFrom(dataRoot, provider, orch, catalog, agySettingsPorts())
}

// agyDataRootForEnv resolves the effective Antigravity data directory and home directory for a managed launcher's
// environment overrides; the precedence core lives in modelpool. The Node supplies its home and data-root fallback.
func (n *Node) agyDataRootForEnv(env []string) (dataRoot, sourceHome string) {
	return modelpool.AgyDataRootForEnv(env, n.home, n.agyDataRoot())
}

// RunAgyModel answers an Antigravity model.run request, reusing the Node's on-demand warm `agy acp` worker when all
// zero-side-effect guardrails hold and transparently falling back to modelRunAgyCold otherwise.
func (n *Node) RunAgyModel(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, timedOut error) (proto.ModelRunAnswer, error) {
	if id, profile := strings.CutPrefix(p.Launcher, agyProfilePrefix); profile {
		var done func()
		ctx, done = n.trackAgyProfileCall(ctx, id)
		defer done()
		defer n.noteAgyProfileUse(p.Launcher) // its quota is read again shortly (usagewindows_agy_afteruse.go)
	}
	if !strings.HasPrefix(p.Launcher, agyProfilePrefix) && n.launcherRemoteAgent(p.Launcher) {
		// Its agy runs on remote agents, in a terminal pane only; a one-shot request has no pane, and `agy -p` and
		// `agy acp` refuse --remote-agent (proto.Launcher.RemoteAgent).
		return proto.ModelRunAnswer{}, refusal("agy_remote_agent_pane_only",
			fmt.Sprintf("launcher %s runs Antigravity on remote agents in a terminal pane only; pick another launcher for model requests", p.Launcher), nil)
	}
	if ans, handled, err := n.modelRunAgyWarm(ctx, p, builtinAgyBacked, timedOut); handled {
		return ans, err
	}
	return n.modelRunAgyCold(ctx, p, builtinAgyBacked, timedOut)
}

func (n *Node) writeAgyModelRunFilesFrom(dir, dataRoot, system, provider string, orch *proto.OrchestratorConfig, catalog []proto.AgentModel) (string, error) {
	return modelpool.WriteAgyModelRunFiles(dir, dataRoot, system, provider, orch, catalog, agySettingsPorts())
}

// modelRunAgyCold executes a single isolated turn via `agy --input-format stream-json --output-format stream-json`.
func (n *Node) modelRunAgyCold(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, timedOut error) (proto.ModelRunAnswer, error) {
	dir, err := mkModelRunTempDir()
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	defer os.RemoveAll(dir)

	realDataRoot, sourceHome := n.agyDataRoot(), n.home
	provider := ""
	profileID, profile := strings.CutPrefix(p.Launcher, agyProfilePrefix)
	if profile {
		env, err := enabledAgyProfileEnv(n.home, profileID)
		if err != nil {
			return proto.ModelRunAnswer{}, err
		}
		realDataRoot, sourceHome = env["ANTIGRAVITY_CLI_CONFIG_DIR"], ""
	} else if _, managedEnv, selected, managed := n.agyManagedChannel(ctx, p.Launcher); managed {
		provider = selected
		realDataRoot, sourceHome = n.agyDataRootForEnv(managedEnv)
	}
	var agyCatalog []proto.AgentModel
	if !p.Orchestrator.Empty() {
		if c, err := n.launcherModels(ctx, p.Launcher, agyAgent, false); err == nil {
			agyCatalog = c.Models
		} else if c, ok := n.agyRuntimeModels(); ok {
			agyCatalog = c.Models
		}
	}
	settingsPath, err := n.writeAgyModelRunFilesFrom(dir, realDataRoot, p.System, provider, p.Orchestrator, agyCatalog)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	// Pass the user prompt via NDJSON on stdin (`--input-format stream-json`) so prompt text never appears on argv or
	// in process listings (`ps`), avoids ARG_MAX limits on large payloads, and guarantees a single turn (1 line + EOF).
	if profile {
		return n.modelRunAgyProfileCold(ctx, p, profileID, dir, realDataRoot, settingsPath, timedOut)
	}
	inPath, err := writeTempFile(dir, "input.ndjson", string(agentexec.AgyModelRunInput(p.Prompt)))
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}

	launcherCmd := n.launcherForScript(p.Launcher)
	target := agygeminidir.Shell(launcherCmd)
	if builtinAgyBacked {
		bin := n.builtinAgyExecutable()
		if bin == "" {
			return proto.ModelRunAnswer{}, fmt.Errorf("model.run: %s CLI executable not found", p.Launcher)
		}
		target = agygeminidir.Binary(bin)
		launcherCmd = scriptPath(bin)
		if runtime.GOOS == "windows" {
			launcherCmd = "& " + launcherCmd
		}
	}

	runCold := func(iso agygeminidir.Isolation, includeEffort bool) (proto.ModelRunAnswer, bool, error) {
		params := p
		if !includeEffort {
			params.Effort = ""
		}
		args := append(iso.TopArgs(), agentexec.AgyModelRunArgs(params, settingsPath, agyModelRunAgentName)...)
		for i, arg := range args {
			if arg == settingsPath || arg == iso.GeminiDir() {
				args[i] = scriptPath(arg)
			} else {
				args[i] = localShellQuote(arg)
			}
		}
		// The login shell sources ~/.zshrc with the user's HOME; agy gets its own folder by flag (or a replaced HOME on
		// its invocation only), so it reads no global hooks/MCP/skills from ~/.gemini/config and persists nothing into
		// the real ~/.gemini/antigravity-cli. The updater stays off (matching modelRunAgyWarm), so cold runs never spawn
		// `agy --bg-updater` and `agy --version` child processes.
		script := "cd " + scriptPath(dir) + " && export AGY_CLI_DISABLE_AUTO_UPDATE=true"
		if a := agy.FileSignInAssignment(iso.DataDir()); a != "" {
			script += " " + a
		}
		script += " && "
		if !iso.ByFlag() {
			script += "HOME=" + scriptPath(iso.Home()) + " "
		}
		script += launcherCmd + " " + strings.Join(args, " ") + " < " + scriptPath(inPath)
		runCtx, cancelRun := context.WithCancelCause(ctx)
		defer cancelRun(nil)

		cmd := loginShell(runCtx, script)
		if runtime.GOOS == "windows" {
			input, openErr := os.Open(inPath)
			if openErr != nil {
				return proto.ModelRunAnswer{}, false, openErr
			}
			defer input.Close()
			cmd = loginShell(runCtx, powerShellAgyFileSignIn(iso.DataDir(), localEnvironment("AGY_CLI_DISABLE_AUTO_UPDATE", "true", launcherCmd+" "+strings.Join(args, " "))))
			cmd.Dir, cmd.Stdin = dir, input
			env := append(withoutEnv(cmd.Environ(), []string{"AGY_CLI_DISABLE_AUTO_UPDATE"}), "AGY_CLI_DISABLE_AUTO_UPDATE=true")
			if !iso.ByFlag() {
				env = append(withoutEnv(env, []string{"HOME", "USERPROFILE"}), "HOME="+iso.Home(), "USERPROFILE="+iso.Home())
			}
			cmd.Env = agy.WithFileSignIn(env, iso.DataDir())
		}
		killGroupOnCancel(cmd)
		return runAgyModelCommandInDetailed(runCtx, cancelRun, cmd, p, iso.Home(), timedOut)
	}

	return runAgyColdIsolated(ctx, p, dir, realDataRoot, sourceHome, target, runCold)
}

// runAgyColdIsolated prepares the run's agy folder (by flag when the agy takes it), runs, repeats once without the
// optional effort agy refused, and once under a replaced HOME when the agy refused the folder flag.
func runAgyColdIsolated(ctx context.Context, p proto.ModelRunParams, dir, realDataRoot, sourceHome string, target agygeminidir.Target,
	run func(iso agygeminidir.Isolation, includeEffort bool) (proto.ModelRunAnswer, bool, error)) (proto.ModelRunAnswer, error) {
	byFlag := agygeminidir.Takes(ctx, target, runAgyGeminiDirProbe)
	return modelpool.RunAgyColdIsolated(ctx, p, byFlag, agygeminidir.ErrRefused,
		func(byFlag bool) (agygeminidir.Isolation, error) {
			return agygeminidir.Prepare(dir, realDataRoot, sourceHome, agy.SignInFiles, byFlag)
		},
		func() { agygeminidir.Forget(target) },
		run,
	)
}

// runAgyGeminiDirProbe asks the target's agy for its `acp --help` (agygeminidir.Takes), a shell launcher through the
// login shell as a run starts it.
func runAgyGeminiDirProbe(ctx context.Context, t agygeminidir.Target) (string, bool) {
	pctx, cancel := agygeminidir.ProbeContext(ctx)
	defer cancel()
	cmd := loginShell(pctx, "export AGY_CLI_DISABLE_AUTO_UPDATE=true && "+t.Command()+" acp --help </dev/null")
	if t.Bin() != "" {
		cmd = exec.CommandContext(pctx, t.Bin(), "acp", "--help")
		cmd.Env, cmd.Dir = append(withoutEnv(os.Environ(), []string{"AGY_CLI_DISABLE_AUTO_UPDATE"}), "AGY_CLI_DISABLE_AUTO_UPDATE=true"), os.TempDir()
	} else if runtime.GOOS == "windows" {
		cmd = loginShell(pctx, localEnvironment("AGY_CLI_DISABLE_AUTO_UPDATE", "true", t.Command()+" acp --help"))
	}
	killGroupOnCancel(cmd)
	return agygeminidir.Run(pctx, cmd)
}

func (n *Node) modelRunAgyProfileCold(ctx context.Context, p proto.ModelRunParams, id, dir, realDataRoot, settingsPath string, timedOut error) (proto.ModelRunAnswer, error) {
	bin := n.builtinAgyExecutable()
	if bin == "" {
		return proto.ModelRunAnswer{}, errors.New("model.run: Antigravity CLI executable not found")
	}
	run := func(iso agygeminidir.Isolation, includeEffort bool) (proto.ModelRunAnswer, bool, error) {
		params := p
		if !includeEffort {
			params.Effort = ""
		}
		runCtx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		cmd := exec.CommandContext(runCtx, bin, append(iso.TopArgs(), agentexec.AgyModelRunArgs(params, settingsPath, agyModelRunAgentName)...)...)
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(agentexec.AgyModelRunInput(p.Prompt))
		cmd.Env = agyProfileIsolatedEnv(cmd.Environ(), iso, id)
		killGroupOnCancel(cmd)
		return runAgyModelCommandInDetailed(runCtx, cancel, cmd, p, iso.Home(), timedOut)
	}
	return runAgyColdIsolated(ctx, p, dir, realDataRoot, "", agygeminidir.Binary(bin), run)
}

func runAgyModelCommandIn(ctx context.Context, cancel context.CancelCauseFunc, cmd *exec.Cmd, p proto.ModelRunParams, isoHome string, timedOut error) (proto.ModelRunAnswer, error) {
	ans, _, err := runAgyModelCommandInDetailed(ctx, cancel, cmd, p, isoHome, timedOut)
	return ans, err
}

func runAgyModelCommandInDetailed(ctx context.Context, cancel context.CancelCauseFunc, cmd *exec.Cmd, p proto.ModelRunParams, isoHome string, timedOut error) (proto.ModelRunAnswer, bool, error) {
	deps := modelpool.NewAgyRunDeps(
		checkOutput,
		func(s string) string { return clipText(redactCheck(s), 400) },
		agygeminidir.Refused,
		agygeminidir.ErrRefused,
		agyIsolatedHomeNotFoundError,
	)
	return modelpool.RunAgyModelCommandInDetailed(ctx, cancel, cmd, p, isoHome, timedOut, deps)
}

func agyIsolatedHomeNotFoundError(launcher string, runErr error, output string) error {
	detail := checkOutput(output)
	if detail == "" && runErr != nil {
		detail = clipText(redactCheck(runErr.Error()), 140)
	} else if detail != "" {
		detail = clipText(detail, 140)
	}
	return modelpool.AgyIsolatedHomeNotFoundError(launcher, detail)
}
