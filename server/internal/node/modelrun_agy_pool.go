package node

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// On-demand warm `agy acp` process reuse for model.run (Antigravity).
//
// Each Node keeps a small pool of warm `agy acp` workers, one per process key (modelpool.ProcKey: the launcher and the
// channel connection it was started for), with five strict zero-side-effect guardrails:
//  1. Fail-closed capability probe: `initialize` must advertise
//     `agentCapabilities._meta.antigravity.systemPrompt.append == true`; per-request system prompts travel
//     exclusively in `session/new._meta.antigravity.systemPrompt.append` (never AGENTS.md or agent.md body).
//  2. Two-stage slash-command fallback: static built-in commands (`plan`, `grill-me`, `learn`) unioned with
//     `available_commands_update` are matched with path-safe boundaries both before acquiring the worker and
//     after `session/new` (before `session/prompt`); matches close/clean the empty session and fall back to
//     `modelRunAgyCold` (`--disable-slash-commands`).
//  3. Isolated HOME, per-session disk cleanup, and ordered teardown: workerDir (`persona-check-*`) holds an
//     empty-body zero-tool agent.md, isolated HOME with 0600 strict settings.json, immediate deletion of
//     brain/<sid>, conversations/<sid>.db*, and annotations/<sid>.pbtxt after every `session/close`, and
//     strict teardown ordering (close stdin -> SIGTERM grace -> SIGKILL -> Wait + SweepGroup -> RemoveAll).
//  4. Zero-tool enforcement and security fail-closed: `mcpServers: []`; any `session/request_permission`,
//     `elicitation/create`, unexpected server request, or non-`manage_task` `tool_call` is refused and
//     immediately destroys the worker.
//  5. Per-process isolation, caps, destroy-on-anomaly, and rotation: a request whose process key's worker is busy
//     falls back immediately to `modelRunAgyCold` without blocking; workers of different process keys coexist (at
//     most modelpool.DefaultMaxWorkers; a new key evicts the least recently used idle worker, and goes cold when
//     every worker is busy); a change of the sign-in, settings, or data root behind a key, any error, timeout,
//     cancellation, or crash destroys that key's worker; idle workers auto-evict after the pool TTL and rotate
//     after the request cap; Node.Serve closes the pool on exit.
//
// The scheduling state machine and the worker process/turn engine live in
// server/internal/agentexec/modelpool; this file owns only the Node-coupled key construction, launcher/channel
// resolution, isolated-directory preparation and command building, and supplies node text redaction through a
// narrow Port.
//
// The model and effort are not part of the process key: each request sets them on its own session
// (`session/set_model`, `session/set_config_option`), so one worker serves every model of its channel. A managed
// launcher's channel (base URL, key, proxy, environment, and the provider they imply) reaches its worker only
// through that process's environment and its own isolated settings.json; the machine's agy settings.json never names it.

// The process/warm/start key value types and their string forms live in modelpool (ProcKey, WarmKey, Launch); this file
// only builds them from the Node's launcher/channel resolution.

// agyOutputSanitizer adapts node's checkOutput/redactCheck/clipText policy to the modelpool OutputSanitizer Port.
type agyOutputSanitizer struct{}

func (agyOutputSanitizer) SummarizeOutput(s string) string { return checkOutput(s) }

func (agyOutputSanitizer) RedactAndClip(s string, n int) string { return clipText(redactCheck(s), n) }

func (n *Node) agyPool() *agyModelRunPool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyModelPool == nil {
		n.agyModelPool = newAgyModelRunPool()
	}
	return n.agyModelPool
}

func (n *Node) closeAgyModelRunPool() {
	n.mu.Lock()
	p := n.agyModelPool
	n.agyModelPool = nil
	n.mu.Unlock()
	if p != nil {
		p.Close()
	}
}

// agyWarmKeyFor is the key a request's worker has and how to start one, and the request with a managed launcher's
// default model filled in. ok is false for a request that must run cold.
func (n *Node) agyWarmKeyFor(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool) (key modelpool.WarmKey, launch modelpool.Launch, req proto.ModelRunParams, ok bool, err error) {
	req = p
	var proc modelpool.ProcKey
	provider := ""
	realDataRoot, sourceHome := n.agyDataRoot(), n.home
	profileStamp := ""
	var profileID, profileBin string
	var managedEnv []string
	if id, profile := strings.CutPrefix(p.Launcher, agyProfilePrefix); profile {
		env, err := enabledAgyProfileEnv(n.home, id)
		if err != nil {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, err
		}
		bin := n.builtinAgyExecutable()
		if bin == "" {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		profileStamp, _, err = readAgyProfileSignIn(n.home, id)
		if err != nil {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, err
		}
		proc = modelpool.NewProcKey(agyProfileScope(id), sha256.Sum256([]byte(bin)))
		profileID, profileBin = id, bin
		realDataRoot, sourceHome = env["ANTIGRAVITY_CLI_CONFIG_DIR"], ""
	} else if l, env, prov, managed := n.agyManagedChannel(ctx, p.Launcher); managed {
		// A launcher's extra arguments go before agy's subcommand in `personad launch`; with them its process is not
		// the plain `agy acp` a worker runs, so it stays cold.
		if len(l.Args) > 0 {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		provider = prov
		proc = modelpool.NewProcKey("managed:"+l.Name, modelpool.ChannelFingerprint(provider, env, l.Headers))
		managedEnv = slices.Clone(env)
		if managedEnv == nil {
			managedEnv = []string{}
		}
		// The launcher's model is its default, as `personad launch` gives it when the request names none; the model is
		// set per session, never part of the process.
		if req.Model == "" {
			req.Model = l.Model
		}
	} else if _, isManaged := n.managedLauncher(p.Launcher); isManaged {
		return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
	} else if builtinAgyBacked {
		bin := n.builtinAgyExecutable()
		if bin == "" {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		proc = modelpool.NewProcKey("builtin:"+bin, [32]byte{})
	} else {
		proc = modelpool.NewProcKey("shell:"+n.launcherForScript(p.Launcher), [32]byte{})
	}

	if managedEnv != nil {
		realDataRoot, sourceHome = n.agyDataRootForEnv(managedEnv)
	}
	settingsJSON, err := n.agyModelRunSettingsFrom(realDataRoot, provider, nil, nil)
	if err != nil {
		return modelpool.WarmKey{}, modelpool.Launch{}, p, false, err
	}
	launch = modelpool.NewLaunch(settingsJSON, managedEnv, sourceHome, profileID, profileBin)
	signInStamp := profileStamp
	if profileID == "" && provider == "" {
		// agy's own sign-in: another account replaces the worker; agy's hourly refresh of the same account's token or
		// moving the same account between token file and keychain does not (#20670).
		signInStamp = agyEffectiveSignInStamp(filepath.Join(realDataRoot, "antigravity-oauth-token"), managedEnv)
	}
	key = modelpool.NewWarmKey(proc, provider, sha256.Sum256(settingsJSON), signInStamp, realDataRoot)
	return key, launch, req, true, nil
}

// modelRunAgyWarm attempts to answer an Antigravity model.run request via the warm `agy acp` worker of its process
// key. handled == false means the caller should transparently fall back to modelRunAgyCold.
func (n *Node) modelRunAgyWarm(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, timedOut error) (ans proto.ModelRunAnswer, handled bool, err error) {
	if !p.Orchestrator.Empty() {
		return proto.ModelRunAnswer{}, false, nil
	}
	key, launch, p, ok, keyErr := n.agyWarmKeyFor(ctx, p, builtinAgyBacked)
	if keyErr != nil {
		return proto.ModelRunAnswer{}, true, keyErr
	}
	if !ok {
		return proto.ModelRunAnswer{}, false, nil
	}
	// Guardrail ④ parity: when both Model and Effort are given and conflict (e.g. `gemini-4-hydrogen-low` + `medium`),
	// fall back to cold CLI so conflict errors match `--model ... conflicts with --effort=...` identically.
	// Best-effort optional effort (e.g. DisableThinking / "off" -> "low") yields to the model's built-in suffix instead.
	if p.Model != "" && p.Effort != "" {
		if me := agyModelEffort(p.Model); me != "" && !strings.EqualFold(me, p.Effort) {
			if p.EffortOptional {
				p.Effort = ""
			} else {
				return proto.ModelRunAnswer{}, false, nil
			}
		}
	}

	pool := n.agyPool()
	worker, toDestroy, acquired := pool.acquire(key, p.Prompt)
	if !acquired {
		return proto.ModelRunAnswer{}, false, nil
	}
	if toDestroy != nil {
		toDestroy.Destroy()
	}

	keepWorker := false
	countRequest := false
	defer func() {
		pool.release(key.Proc(), worker, keepWorker, countRequest)
	}()

	if worker == nil {
		var startOutcome agyWarmStartOutcome
		worker, startOutcome, err = n.startAgyWarmWorker(ctx, p, builtinAgyBacked, key, launch, pool.Grace())
		switch startOutcome {
		case agyWarmStartOK:
			if !pool.setActive(key.Proc(), worker) {
				// Pool closed concurrently during startup.
				return proto.ModelRunAnswer{}, false, nil
			}
		case agyWarmStartUnsupported:
			pool.MarkUnsupported(key.Proc().LauncherKey())
			return proto.ModelRunAnswer{}, false, nil
		case agyWarmStartFallbackNoCache:
			return proto.ModelRunAnswer{}, false, nil
		case agyWarmStartTimeout:
			return proto.ModelRunAnswer{}, true, timedOut
		case agyWarmStartError:
			return proto.ModelRunAnswer{}, true, err
		}
	} else if !pool.setActive(key.Proc(), worker) {
		return proto.ModelRunAnswer{}, false, nil
	}

	ans, fallback, keep, counted, turnErr := worker.RunTurn(ctx, p, timedOut, func(cmds []string) {
		pool.RecordCommands(key.Proc().LauncherKey(), cmds)
	})
	keepWorker = keep
	countRequest = counted
	if fallback {
		return proto.ModelRunAnswer{}, false, nil
	}
	return ans, true, turnErr
}

type agyWarmStartOutcome int

const (
	agyWarmStartOK agyWarmStartOutcome = iota
	agyWarmStartUnsupported
	agyWarmStartFallbackNoCache
	agyWarmStartTimeout
	agyWarmStartError
)

func (n *Node) startAgyWarmWorker(
	ctx context.Context,
	p proto.ModelRunParams,
	builtinAgyBacked bool,
	key modelpool.WarmKey,
	launch modelpool.Launch,
	stopGrace time.Duration,
) (*agyWarmWorker, agyWarmStartOutcome, error) {
	workerDir, err := mkModelRunTempDir()
	if err != nil {
		return nil, agyWarmStartError, err
	}
	cleanupDir := true
	defer func() {
		if cleanupDir {
			_ = os.RemoveAll(workerDir)
		}
	}()

	wsDir := filepath.Join(workerDir, "ws")
	agentDir := filepath.Join(wsDir, ".agents", "agents", agyModelRunAgentName)
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return nil, agyWarmStartError, err
	}
	if _, err := writeTempFile(agentDir, "agent.md", modelpool.AgyWarmAgentMarkdown()); err != nil {
		return nil, agyWarmStartError, err
	}

	target, err := n.agyWarmTarget(p, builtinAgyBacked, launch)
	if err != nil {
		return nil, agyWarmStartFallbackNoCache, nil
	}
	iso, err := agygeminidir.Prepare(workerDir, key.RealDataRoot(), launch.SourceHome(), agy.SignInFiles, agygeminidir.Takes(ctx, target, runAgyGeminiDirProbe))
	if err != nil {
		return nil, agyWarmStartError, err
	}
	isoData := iso.DataDir()
	// `agy acp` ignores the top-level --settings, so the worker's settings live in its own data directory.
	if err := os.WriteFile(filepath.Join(isoData, "settings.json"), launch.SettingsJSON(), 0o600); err != nil {
		return nil, agyWarmStartError, err
	}

	cmd, err := n.buildAgyWarmCmd(p, builtinAgyBacked, launch, wsDir, iso)
	if err != nil {
		return nil, agyWarmStartFallbackNoCache, nil
	}

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, agyWarmStartError, err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, agyWarmStartError, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, agyWarmStartError, err
	}

	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	msysCmdLine(cmd)

	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		// Transient spawn/exec errors (e.g. ETXTBSY/EAGAIN during CLI upgrade) must not permanently disable warm reuse.
		return nil, agyWarmStartFallbackNoCache, nil
	}
	// Close child ends in parent immediately so EOF propagates accurately and cmd.Wait never races readers.
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()

	cleanupDir = false
	w := modelpool.NewAgyWorker(key,
		modelpool.WithAgyProcess(cmd, cmd.Process.Pid),
		modelpool.WithAgyStdio(stdinW, stdoutR, stderrR),
		modelpool.WithAgyDirs(workerDir, wsDir, iso.Home(), isoData),
		modelpool.WithAgyStopGrace(stopGrace),
		modelpool.WithAgyOutputSanitizer(agyOutputSanitizer{}),
	)
	w.Start()

	initRaw, initRPCErr, initErr := w.Call(ctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]any{"name": "persona", "version": "model-run"},
	}, w.StartupAuthCh())
	if initErr != nil || initRPCErr != nil {
		authHit := w.SawStartupAuth()
		w.Destroy()
		stderr := w.StderrText()
		if authHit || modelpool.AgyAuthError(initRPCErr.Code(), initRPCErr.Message(), initRPCErr.Data()) || modelpool.IsAgyLoggedOut(stderr) {
			return nil, agyWarmStartFallbackNoCache, nil
		}
		if modelpool.AgyTimeout(ctx, initErr) {
			return nil, agyWarmStartTimeout, nil
		}
		if iso.ByFlag() && agygeminidir.Refused(stderr) {
			// An agy older than the cached probe answer: ask it again; this request runs cold.
			agygeminidir.Forget(target)
			return nil, agyWarmStartFallbackNoCache, nil
		}
		if modelpool.AgyPermanentUnsupported(initRPCErr.Code(), initRPCErr.Message(), stderr) {
			return nil, agyWarmStartUnsupported, nil
		}
		if w.ISOHome() != "" && (initRPCErr == nil || initRPCErr.Code() == modelpool.RPCCodeStdoutClosed) && modelpool.IsAgyBinaryNotFound(w.WaitError(), stderr, w.ISOHome()) {
			return nil, agyWarmStartError, agyIsolatedHomeNotFoundError(p.Launcher, w.WaitError(), stderr)
		}
		// Transient I/O, crash, or non-capability RPC failures fall back without permanently disabling warm reuse.
		return nil, agyWarmStartFallbackNoCache, nil
	}

	// Guardrail ①: strictly verify native per-session systemPrompt.append capability.
	appendCapable, authMethodIDs, err := modelpool.ParseWarmInitialize(initRaw)
	if err != nil || !appendCapable {
		w.Destroy()
		return nil, agyWarmStartUnsupported, nil
	}
	w.MarkInitialized()

	// Guardrail ③: authenticate with gemini-api-key when the launcher's channel is the Gemini provider and initialize
	// offers it; agy reads the key from this process's environment.
	if w.Key().Provider() == agyGeminiProvider && slices.Contains(authMethodIDs, "gemini-api-key") {
		_, authRPCErr, authErr := w.Call(ctx, "authenticate", map[string]any{"methodId": "gemini-api-key"}, nil)
		if authErr != nil {
			w.Destroy()
			if modelpool.AgyTimeout(ctx, authErr) {
				return nil, agyWarmStartTimeout, nil
			}
			return nil, agyWarmStartError, errors.New("model.run: " + checkOutput(cmp.Or(w.StderrText(), authErr.Error())))
		}
		if authRPCErr != nil {
			w.Destroy()
			if modelpool.AgyAuthError(authRPCErr.Code(), authRPCErr.Message(), authRPCErr.Data()) {
				return nil, agyWarmStartError, &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + p.Launcher + " is not logged in here"}
			}
			return nil, agyWarmStartError, errors.New("model.run: " + checkOutput(authRPCErr.Error()))
		}
	}

	return w, agyWarmStartOK, nil
}

// agyWarmTarget is the agy buildAgyWarmCmd starts, for the folder-flag probe.
func (n *Node) agyWarmTarget(p proto.ModelRunParams, builtinAgyBacked bool, launch modelpool.Launch) (agygeminidir.Target, error) {
	switch {
	case launch.ProfileID() != "":
		return agygeminidir.Binary(launch.ProfileBin()), nil
	case launch.ManagedEnv() != nil:
		bin, err := agentExecutable(agyAgent)
		return agygeminidir.Binary(bin), err
	case builtinAgyBacked:
		if bin := n.builtinAgyExecutable(); bin != "" {
			return agygeminidir.Binary(bin), nil
		}
		return agygeminidir.Target{}, fmt.Errorf("model.run: %s CLI executable not found", p.Launcher)
	}
	return agygeminidir.Shell(n.launcherForScript(p.Launcher)), nil
}

func (n *Node) buildAgyWarmCmd(p proto.ModelRunParams, builtinAgyBacked bool, launch modelpool.Launch, wsDir string, iso agygeminidir.Isolation) (*exec.Cmd, error) {
	acpArgs := append(append([]string{"acp"}, iso.ACPArgs()...),
		"--agent", agyModelRunAgentName,
		"--include-default-customizations=false",
		"--disable-telemetry",
	)
	if launch.ProfileID() != "" {
		cmd := exec.Command(launch.ProfileBin(), acpArgs...)
		cmd.Dir = wsDir
		cmd.Env = agyProfileIsolatedEnv(cmd.Environ(), iso, launch.ProfileID())
		return cmd, nil
	}
	if launch.ManagedEnv() != nil {
		// A managed launcher: the agy `personad launch` would exec, with the launcher's channel environment in this
		// process only (what the launcher sets replaces the node's, as `personad launch` does). Its provider is in the
		// worker's own settings.json.
		bin, err := agentExecutable(agyAgent)
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(bin, acpArgs...)
		cmd.Dir = wsDir
		managedEnv := launch.ManagedEnv()
		base := append(withoutEnv(os.Environ(), envNames(managedEnv)), managedEnv...)
		cmd.Env = agyWarmProcessEnv(base, iso)
		return cmd, nil
	}
	if builtinAgyBacked {
		bin := n.builtinAgyExecutable()
		if bin == "" {
			return nil, fmt.Errorf("model.run: %s CLI executable not found", p.Launcher)
		}
		cmd := exec.Command(bin, acpArgs...)
		cmd.Dir = wsDir
		cmd.Env = agyWarmProcessEnv(os.Environ(), iso)
		return cmd, nil
	}

	// Shell/PATH launcher: start via loginShell so ~/.zshrc / ~/.bashrc PATH, aliases, and functions resolve under
	// the user's real HOME, then unset ANTIGRAVITY_CLI_CONFIG_DIR and hand `agy acp` its folder: by flag on its
	// command line (a wrapper passes it on with the rest), or, for an agy without the flag, by switching HOME (and
	// USERPROFILE on Windows) right before invoking it.
	launcher := n.launcherForScript(p.Launcher)
	if runtime.GOOS == "windows" {
		script := launcher + localShellArgs(acpArgs)
		if !iso.ByFlag() {
			script = localEnvironment("HOME", iso.Home(), localEnvironment("USERPROFILE", iso.Home(), script))
		}
		script = localEnvironment("AGY_CLI_DISABLE_AUTO_UPDATE", "true", localUnset("ANTIGRAVITY_CLI_CONFIG_DIR", script))
		script = powerShellAgyFileSignIn(iso.DataDir(), script)
		return loginShell(context.Background(), localDirectoryCommand(wsDir, script)), nil
	}
	var envExports strings.Builder
	envExports.WriteString("export AGY_CLI_DISABLE_AUTO_UPDATE=true")
	if !iso.ByFlag() {
		envExports.WriteString(" HOME=" + scriptPath(iso.Home()))
	}
	if a := agy.FileSignInAssignment(iso.DataDir()); a != "" {
		envExports.WriteString(" " + a)
	}
	script := "cd " + scriptPath(wsDir) +
		" && unset ANTIGRAVITY_CLI_CONFIG_DIR && " +
		envExports.String() + " && " +
		launcher + localShellArgs(acpArgs)
	return loginShell(context.Background(), script), nil
}

// agyWarmProcessEnv is a warm worker's environment. The filtering/HOME core lives
// in modelpool; node adds the file sign-in assignment from the isolation data dir.
func agyWarmProcessEnv(base []string, iso agygeminidir.Isolation) []string {
	return agy.WithFileSignIn(modelpool.WarmProcessEnv(base, !iso.ByFlag(), iso.Home()), iso.DataDir())
}

// ---- Node-side modelpool scheduling handle and key adapters (folded from modelrun_pool_shim.go, W9-B3b). ----

// agyWarmWorker is the concrete warm-worker engine. Its process/turn implementation
// lives in modelpool.AgyWorker; the alias keeps node call sites and white-box test
// helpers referring to the node name while the state and methods stay in the core.
type agyWarmWorker = modelpool.AgyWorker

// agyModelRunPool is the node-side handle to the modelpool scheduling state machine. The pool core owns slot
// selection, LRU rotation, request-count cooldown and idle-generation eviction; its key types are the shared
// modelpool values.
type agyModelRunPool struct {
	*modelpool.Pool
}

func newAgyModelRunPool() *agyModelRunPool { return &agyModelRunPool{Pool: modelpool.NewPool()} }

func agyWarmWorkerFromMP(w modelpool.Worker) *agyWarmWorker {
	if w == nil {
		return nil
	}
	return w.(*agyWarmWorker)
}

func (p *agyModelRunPool) acquire(key modelpool.WarmKey, prompt string) (*agyWarmWorker, *agyWarmWorker, bool) {
	reused, victim, acquired := p.Pool.Acquire(key, prompt)
	return agyWarmWorkerFromMP(reused), agyWarmWorkerFromMP(victim), acquired
}

func (p *agyModelRunPool) release(key modelpool.ProcKey, w *agyWarmWorker, keep bool, countRequest bool) {
	p.Pool.Release(key, w, keep, countRequest)
}

func (p *agyModelRunPool) setActive(key modelpool.ProcKey, w *agyWarmWorker) bool {
	return p.Pool.SetActive(key, w)
}
