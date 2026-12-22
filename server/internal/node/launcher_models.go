package node

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The models a launcher's agent offers, for "New Agent"'s model picker (docs/assistant/model-config.md "Choosing a model for a new Agent"): the
// list its own /model menu shows. That list is in no config file — settings.json and config.toml hold the default
// model and the gateway; the CLI makes the list from its aliases and what the gateway's /models answers — so the node
// asks the CLI itself, run the way the launcher runs it: Claude Code answers its initialize control request (headless,
// stream-json) with `models`, Codex's app-server answers model/list, and Antigravity, the Cursor CLI and TRAE CLI print
// their catalogs.
// Nothing is sent to a model. The node also reads a managed provider's gateway models (launcher_gateway_models.go):
// the CLI's answer has them only when its discovery cache was that gateway's.

// launcherModelsTTL: a list is kept this long per launcher (and managed launcher's settings); refresh skips it.
const launcherModelsTTL = 10 * time.Minute

// launcherModelsStale: a list older than launcherModelsTTL but younger than this is still answered at once, while the CLI
// is asked again in the background for the next ask (#1501): asking takes seconds (the login shell, the CLI's start,
// the gateway's /models) and the picker would wait for it every ten minutes. A changed launcher has a new key
// (catalogFingerprint), so it is never answered with its old list.
const launcherModelsStale = 24 * time.Hour

// launcherModelsTimeout covers a slow ~/.zshrc, the CLI's start and the gateway's /models.
var launcherModelsTimeout = 45 * time.Second

// Only the direct model probe asks personad launch to use the npm script's paired interpreter.
const managedModelProbeEnv = "PERSONA_MANAGED_MODEL_PROBE"

// modelCheckProbe is the model the override check asks the launcher to pass on (model_probe.go): any name the
// launcher does not fix itself.
const modelCheckProbe = "persona-model-override-check"

// catalogAgents lists the CLI agents that answer with a model catalog, and whether their shell wrappers need the
// --model forwarding probe.
var catalogAgents = map[string]struct{ checkForward bool }{
	"claude":    {checkForward: true},
	"codex":     {checkForward: true},
	traexAgent:  {checkForward: true},
	agyAgent:    {checkForward: false},
	cursorAgent: {checkForward: false},
}

var launcherModelsCache = struct {
	sync.Mutex
	at     map[string]time.Time
	got    map[string]proto.LauncherModels
	flight singleflight.Group
}{at: map[string]time.Time{}, got: map[string]proto.LauncherModels{}}

// launcherModels is the launcher's model list. agentType is the agent the user said the launcher runs (the hub's
// machine config); empty: what it runs. A launcher whose agent has no list to ask for (a compatible CLI, a runtime's) answers
// with its agent and no models.
func (n *Node) launcherModels(ctx context.Context, name, agentType string, refresh bool) (proto.LauncherModels, error) {
	if name != "claude" && !validNodeLauncherName(name) {
		return proto.LauncherModels{}, fmt.Errorf("invalid launcher %q", name)
	}
	if proto.IsExternalLauncher(name) {
		return n.externalLauncherModels(ctx, name, refresh)
	}
	if strings.HasPrefix(name, agyProfilePrefix) {
		if _, err := n.agyChannelFor(ctx, name); err != nil {
			return proto.LauncherModels{}, err
		}
		result := proto.LauncherModels{Agent: agyAgent, Models: []proto.AgentModel{}}
		if h := n.runtimeOf(name); h != nil {
			return n.liveRuntimeModels(ctx, h, agyAgent, name, refresh, result)
		}
		return result, nil
	}
	if isDesktopLauncher(name) {
		return n.claudeDesktopLauncherModels(ctx, refresh)
	}
	if isCodexAppLauncher(name) {
		return n.codexAppLauncherModels(ctx, refresh)
	}
	// A runtime's launcher, as a start in ctx's host runs it (where that host's engine runs only its own launchers, its
	// provider of the name, #8140): static advertisement or native discovery.
	h, runtimeName := n.runtimeOfIn(ctx, name), name
	if h == nil {
		h = n.modelCatalogRuntime(name)
	}
	if h == nil {
		if m, ok := n.managedLauncher(name); ok && m.AgentType() == agyAgent {
			h, runtimeName = n.runtimes.launcherRuntime(agyAgent), agyAgent
		}
	}
	if h != nil && !n.usesAgyPane(ctx, name, agentType) {
		res, _ := launcherModelsOf(h, runtimeName)
		if assistantLauncherPurpose(ctx) && h.id() == agyAgent && hasDiscoveredAgyWrapperEnv(name) {
			runtimeName = agyAgent
			// The native catalog belongs to a different account when live discovery is unavailable.
			res = proto.LauncherModels{Agent: agyAgent}
		}
		res, err := n.liveRuntimeModels(ctx, h, runtimeName, name, refresh, res)
		if err != nil || res.Agent == "claude" {
			return res, err
		}
		return n.withLocalModelsOverlay(ctx, name, res), nil
	}
	agent := n.launcherModelsAgent(ctx, name, agentType)
	if agent == ompAgent {
		// omp accepts a typed model on a new herdr or Orca start, unless its launcher pins it.
		res := proto.LauncherModels{Agent: agent, Models: []proto.AgentModel{}}
		if err := n.checkOmpStartModel(ctx, name, modelCheckProbe); err != nil {
			res.Locked = err.Error()
		} else {
			res.SupportsStartModel = true
		}
		return res, nil
	}
	if agent == agyAgent && (assistantLauncherPurpose(ctx) || n.startKind(ctx) == agyAgent) {
		// The companion is unavailable on this path. Its catalog must stay separate from the pane's cached list.
		return proto.LauncherModels{Agent: agyAgent, Models: []proto.AgentModel{}}, nil
	}
	spec, hasCatalog := catalogAgents[agent]
	if !hasCatalog {
		return n.withLocalModelsOverlay(ctx, name, proto.LauncherModels{Agent: agent, Models: []proto.AgentModel{}}), nil
	}
	key := n.home + "\x00" + name + "\x00" + agent + "\x00" + n.catalogFingerprint(name)
	var codexHome, codexModel, codexEffort string
	if agent == "codex" {
		var stamp string
		codexHome, codexModel, codexEffort, stamp = n.launcherCodexModelConfig(ctx, name)
		key += "\x00" + codexHome + "\x00" + codexModel + "\x00" + stamp
	}
	var onStore func()
	if agent == agyAgent {
		onStore = func() {
			if n.hasLiveAgyPane() {
				n.notifySessionsSoon()
			}
		}
	}
	res, err := readLauncherModelsCache(key, refresh, onStore, func() (proto.LauncherModels, error) {
		res := proto.LauncherModels{Agent: agent, Models: []proto.AgentModel{}}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), launcherModelsTimeout)
		defer cancel()
		var models, gateway []proto.AgentModel
		var localDefault *proto.LocalCLIDefault
		var listErr error
		dataRoot := n.agyDataRoot()
		isBareAgy := agent == agyAgent && name == agyAgent && filepath.IsAbs(dataRoot)
		nativeAgyScope := isBareAgy && n.nativeAgyLauncherVerified(ctx, false)
		preStamp, preAuth, preCLIGen := "", false, uint64(0)
		if isBareAgy {
			preCLIGen = agyNativeFallback.CLISuccessGen(dataRoot)
			if nativeAgyScope {
				preStamp, preAuth = agy.NativeSignInState(dataRoot, nil)
			}
		}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); models, localDefault, listErr = n.listAgentModels(ctx, name, agent) }()
		if m, ok := n.managedLauncher(name); ok && agent == "claude" {
			wg.Add(1)
			go func() { defer wg.Done(); gateway = n.gatewayModels(ctx, m) }()
		}
		if spec.checkForward {
			if _, err := n.launcherModelCheck(ctx, name, modelCheckProbe); err != nil {
				res.Locked = err.Error()
			}
		}
		wg.Wait()
		if listErr != nil {
			if isBareAgy {
				if !nativeAgyScope {
					listErr = agy.WrapModelsNonNativeError(listErr)
				} else {
					if agy.IsModelsSignOutError(listErr) {
						agyNativeFallback.MarkSignedOut(dataRoot, preStamp, preAuth)
					}
					listErr = agy.WrapModelsCLIGen(listErr, preCLIGen)
				}
			}
			return proto.LauncherModels{}, listErr
		}
		if isBareAgy {
			agyNativeFallback.NoteCLISuccess(dataRoot, nativeAgyScope, func() {
				recordAgyModelWindows(agy.ModelWindowsOf(models))
				recordAgyModelCatalog(models)
			})
		}
		if agent == "codex" && name == "codex" && len(models) == 0 {
			models = readCodexHomeModels(cmp.Or(codexHome, n.codexHome()))
		}
		if agent == "codex" {
			models = configuredCodexModelDefault(codexModel, codexEffort, models)
		}
		res.Models = withGatewayModels(models, gateway)
		res.LocalDefault = localDefault
		if agent == cursorAgent {
			res.EffortRule = proto.EffortRuleListed
		}
		return res, nil
	})
	if err != nil {
		if agent == agyAgent && name == agyAgent && !agy.IsModelsNoFallbackError(err) && ctx.Err() == nil {
			cliGen, hasGen := agy.ModelsCLIGen(err)
			if !hasGen {
				cliGen = agyNativeFallback.CLISuccessGen(n.agyDataRoot())
			}
			if liveRes, ok := n.fallbackNativeAgyModels(ctx, key, refresh, cliGen, onStore); ok {
				return n.withLocalModelsOverlay(ctx, name, liveRes), nil
			}
		}
		return proto.LauncherModels{}, err
	}
	return n.withLocalModelsOverlay(ctx, name, res), nil
}

var agyNativeFallback agy.NativeFallbackCoordinator

func (n *Node) verifiedNativeAgyCompanion(dataRoot string) (*runtimeConn, uint64, bool) {
	if n == nil || n.runtimes == nil || !filepath.IsAbs(dataRoot) {
		return nil, 0, false
	}
	h := n.runtimes.launcherRuntime(agyAgent)
	if h == nil || (!n.isBuiltinAgyRuntime(h) && !h.localAgyRuntime()) || h.agent() != agyAgent || h.remoteAgent() {
		return nil, 0, false
	}
	h.mu.Lock()
	ok := h.ready && h.peer != nil && h.daemon == "" && !h.hello.Caps.RemoteAgent && h.hello.Caps.Models
	h.mu.Unlock()
	if dir := h.agyDataDir(); !ok || !filepath.IsAbs(dir) || !sameDir(dir, dataRoot) {
		return nil, 0, false
	}
	gen, err := n.runtimes.checkPeerGen(h, false, 0, false)
	return h, gen, err == nil
}

func (n *Node) nativeAgySnapshotOK(rcNow string) bool {
	_, m1 := n.managedLauncher(agyAgent)
	_, m2 := n.managedCatalog(agyAgent)
	if m1 || m2 {
		return false
	}
	launcherCache.Lock()
	ok := !launcherCache.at.IsZero() && !launcherCache.failed && launcherCache.rc == rcNow &&
		agy.NativeLauncherSnapshotVerified(launcherCache.list, launcherCache.scripts, launcherCache.agyEnvs)
	agyBin := launcherCache.agyBin
	launcherCache.Unlock()
	lookPath, _ := exec.LookPath(agyAgent)
	return ok && agy.NativeLauncherBinaryVerified(agyBin, lookPath) && !agy.ShellRCOverridesAgyAccount(n.home)
}

func (n *Node) nativeAgyLauncherVerified(ctx context.Context, refresh bool) bool {
	rcNow := launcherRCStamp()
	launcherCache.Lock()
	needForce := refresh || launcherCache.at.IsZero() || launcherCache.failed || time.Since(launcherCache.at) >= launcherListTTL || rcNow != launcherCache.rc
	launcherCache.Unlock()
	if _, err := n.shellLaunchers(ctx, needForce); err != nil {
		return false
	}
	return n.nativeAgySnapshotOK(launcherRCStamp())
}

func (n *Node) fallbackNativeAgyModels(ctx context.Context, cacheKey string, refresh bool, cliGen uint64, onStore func()) (proto.LauncherModels, bool) {
	dataRoot := n.agyDataRoot()
	stamp, auth := agy.NativeSignInState(dataRoot, nil)
	if !filepath.IsAbs(dataRoot) || agyNativeFallback.IsSignedOut(dataRoot, stamp, auth) || !n.nativeAgyLauncherVerified(ctx, refresh) {
		return proto.LauncherModels{}, false
	}
	preRC := launcherRCStamp()
	h, gen, ok := n.verifiedNativeAgyCompanion(dataRoot)
	if !ok {
		return proto.LauncherModels{}, false
	}
	flightKey := fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%d\x00%t", dataRoot, stamp, cliGen, h.serial, gen, refresh)
	return agyNativeFallback.Fetch(ctx, flightKey, dataRoot, cliGen, func(bg context.Context) (proto.LauncherModels, error) {
		rctx, cancel := context.WithTimeout(bg, runtimeCallTimeout)
		defer cancel()
		var res proto.LauncherModels
		return res, h.peer.Call(rctx, "launchers.models", map[string]any{"launcher": agyAgent, "refresh": refresh}, &res)
	}, cleanLauncherModels, func() bool {
		_, err := n.runtimes.checkPeerGen(h, false, gen, true)
		dir := h.agyDataDir()
		curStamp, curAuth := agy.NativeSignInState(dataRoot, nil)
		curRC := launcherRCStamp()
		return err == nil && curStamp == stamp && curRC == preRC && n.nativeAgySnapshotOK(curRC) &&
			!agyNativeFallback.IsSignedOut(dataRoot, curStamp, curAuth) &&
			(n.isBuiltinAgyRuntime(h) || h.localAgyRuntime()) && filepath.IsAbs(dir) && sameDir(dir, dataRoot) && sameDir(dir, n.agyDataRoot())
	}, func(out proto.LauncherModels) bool {
		launcherModelsCache.Lock()
		if at, ok := launcherModelsCache.at[cacheKey]; refresh || (ok && time.Since(at) >= launcherModelsStale) {
			delete(launcherModelsCache.at, cacheKey)
			delete(launcherModelsCache.got, cacheKey)
		}
		launcherModelsCache.Unlock()
		win, cat := recordAgyModelWindows(agy.ModelWindowsOf(out.Models)), recordAgyModelCatalog(out.Models)
		return win || cat
	}, onStore)
}

func readLauncherModelsCache(key string, refresh bool, onStore func(), load func() (proto.LauncherModels, error)) (proto.LauncherModels, error) {
	launcherModelsCache.Lock()
	at, ok := launcherModelsCache.at[key]
	cached := launcherModelsCache.got[key]
	launcherModelsCache.Unlock()
	ask := func() (any, error) {
		res, err := load()
		if err != nil {
			return nil, err
		}
		launcherModelsCache.Lock()
		if len(launcherModelsCache.got) > 64 {
			launcherModelsCache.at, launcherModelsCache.got = map[string]time.Time{}, map[string]proto.LauncherModels{}
		}
		launcherModelsCache.at[key], launcherModelsCache.got[key] = time.Now(), res
		launcherModelsCache.Unlock()
		if onStore != nil {
			onStore()
		}
		return res, nil
	}
	if ok && !refresh {
		switch age := time.Since(at); {
		case age < launcherModelsTTL:
			return cached, nil
		case age < launcherModelsStale:
			// The kept list now, a fresh one for the next ask; an ask already running is joined, not repeated. A failed
			// one leaves the kept list as it was.
			launcherModelsCache.flight.DoChan(key, ask)
			return cached, nil
		}
	}
	v, err, _ := launcherModelsCache.flight.Do(key, ask)
	if err != nil {
		return proto.LauncherModels{}, err
	}
	return v.(proto.LauncherModels), nil
}

func (n *Node) withLocalModelsOverlay(ctx context.Context, name string, res proto.LauncherModels) proto.LauncherModels {
	_, managed := n.managedLauncher(name)
	codexHome := n.codexHome()
	if res.Agent == "codex" {
		if cfgHome, cfgModel, cfgEffort, _ := n.launcherCodexModelConfig(ctx, name); cfgHome != "" || cfgModel != "" || cfgEffort != "" {
			if cfgHome != "" {
				codexHome = cfgHome
			}
			if cfgModel != "" {
				res.Models = configuredCodexModelDefault(cfgModel, cfgEffort, res.Models)
			} else if !managed {
				res.Models = applyCodexConfigDefaults(codexHome, res.Models)
			}
		} else if !managed {
			res.Models = applyCodexConfigDefaults(codexHome, res.Models)
		}
	}
	if res.Agent == "codex" {
		if !managed && codexHome != "" {
			res.LocalDefault = codexLocalDefault(codexHome, res.Models)
		}
		return res
	}
	if res.Agent != "claude" || res.LocalDefault == nil {
		res.LocalDefault = n.localCLIDefault(res.Agent, name, res.Models)
	}
	return res
}

// knownLauncher: asking a launcher for its models runs it under the login shell, so only what this machine offers as a
// launcher is asked. One the hub's hub.json names (a wrapper the node may not list) is the hub's to vouch for.
// runnableLauncher: what the hub asks about a launcher (its probe, gateway, models, whether it forwards --model) runs it in
// a login shell as `( name … )`, so it is asked only of a launcher this machine offers (knownLauncher) or one the hub's
// hub.json names (configured). Any other word would run as a command: `reboot` (#1185).
func (n *Node) runnableLauncher(ctx context.Context, name string, configured bool) error {
	if strings.HasPrefix(name, agyProfilePrefix) {
		_, err := n.agyChannelFor(ctx, name)
		return err
	}
	if proto.IsExternalLauncher(name) {
		_, err := n.externalInventoryTarget(ctx, name, false)
		return err
	}
	if configured || n.knownLauncher(ctx, name) {
		return nil
	}
	return fmt.Errorf("unknown launcher %q", name)
}

func (n *Node) knownLauncher(ctx context.Context, name string) bool {
	if proto.IsExternalLauncher(name) {
		_, err := n.externalInventoryTarget(ctx, name, false)
		return err == nil
	}
	if name == "claude" || name == traexAgent {
		return true
	}
	if _, ok := n.managedLauncher(name); ok {
		return true
	}
	if isDesktopLauncher(name) {
		_, offered := n.withDesktopLauncher(nil)
		return offered
	}
	if isCodexAppLauncher(name) {
		_, offered := n.withCodexAppLauncher(nil)
		return offered
	}
	if n.modelCatalogRuntime(name) != nil || shellLauncherNames()[name] {
		return true // a runtime's live catalog or the shell's last list: no shell is needed to learn the models
	}
	list, err := n.launchers(ctx)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name })
}

// launcherModelsAgent is the agent the launcher runs: the user's word for it, else what the node knows of it.
func (n *Node) launcherModelsAgent(ctx context.Context, name, agentType string) string {
	switch {
	case agentType != "":
		return agentType
	case name == "claude":
		return "claude"
	case name == traexAgent:
		return traexAgent
	}
	if m, ok := n.managedLauncher(name); ok {
		return m.AgentType()
	}
	if kind := n.agentKindOf(name, ""); kind == agyAgent || kind == cursorAgent {
		return kind
	}
	if _, ok := n.codexLauncher(ctx, name); ok {
		return "codex"
	}
	if !shellLauncherNames()[name] {
		if h := n.modelCatalogRuntime(name); h != nil {
			launcher, _ := h.launcherNamed(name)
			if launcher.Agent != "" {
				return launcher.Agent
			}
			return h.agent()
		}
	}
	if d, _ := n.launcherProbeCached(ctx, name); d.Agent != "" {
		return d.Agent
	}
	return "claude" // a probe that failed: as claude, like every other start
}

// agentModelsCommand asks the launcher for its agent's models in dir. Managed Claude and Codex launchers skip the
// shell when the executable and its interpreter are already available.
func (n *Node) agentModelsCommand(ctx context.Context, name, agent, dir string, traexArgs ...string) (*exec.Cmd, error) {
	m, managed := n.managedLauncher(name)
	var args []string
	var claudeConfigDir string
	if agent == "claude" {
		var configDirs []string
		if managed && managedClaudeUsesDefaultGatewayProfile(m) {
			// The default profile can hold another gateway's model settings and discovery cache.
			claudeConfigDir = filepath.Join(dir, "claude-config")
			if err := os.Mkdir(claudeConfigDir, 0o700); err != nil {
				return nil, fmt.Errorf("create temporary Claude config directory: %w", err)
			}
			configDirs = []string{claudeConfigDir}
		}
		// No hooks: this claude is no session of the user's (Persona's own, or a hook of theirs, would see one start).
		ours := filepath.Join(dir, "settings.json")
		if err := os.WriteFile(ours, []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
			return nil, err
		}
		args = []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
			"--settings", n.claudeSettings(ctx, name, ours, dir, configDirs...)}
	}
	if managed && (agent == "claude" && canProbeManagedClaudeDirectly() || agent == "codex" && canProbeManagedCodexDirectly()) {
		if agent == "codex" {
			args = []string{"app-server"}
		}
		cmd := exec.CommandContext(ctx, n.bin, append([]string{"launch", name}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), managedModelProbeEnv+"=1")
		if claudeConfigDir != "" {
			cmd.Env = append(withoutEnv(cmd.Env, []string{"CLAUDE_CONFIG_DIR"}), "CLAUDE_CONFIG_DIR="+claudeConfigDir)
		}
		if agent == "codex" && m.BaseURL != "" && !slices.Contains(envNames(managedEnv(m)), "CODEX_HOME") {
			codexHome := filepath.Join(dir, "codex-home")
			if err := os.Mkdir(codexHome, 0o700); err != nil {
				return nil, fmt.Errorf("create temporary Codex home: %w", err)
			}
			cmd.Env = append(withoutEnv(cmd.Env, []string{"CODEX_HOME"}), "CODEX_HOME="+codexHome)
		}
		return cmd, nil
	}
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	launcher := n.launcherForScript(name)
	switch agent {
	case agyAgent:
		launcher += " models"
		if a := agy.FileSignInAssignment(n.agyDataRoot()); a != "" {
			launcher = "export " + a + "; " + launcher
		}
		launcher = `builtin printf '\036'; builtin printf '\036' >&2; ` + launcher
	case cursorAgent:
		// The built-in "cursor" launcher runs cursor-agent, not the Cursor editor's "cursor" CLI on PATH.
		if name == cursorAgent {
			launcher = "cursor-agent"
		}
		launcher = `builtin printf '\036'; NO_COLOR=1 ` + launcher + ` models`
	case traexAgent:
		// Frame the JSON separately from output printed by the interactive shell's startup files.
		launcher = `builtin printf '\036'; ` + launcher + ` "$@"`
		args = traexArgs
		if len(args) == 0 {
			args = []string{"debug", "models"}
		}
	case "codex":
		if managed {
			launcher += " app-server"
		} else {
			launcher = n.codexAppServerScript(name)
		}
	default:
		launcher += ` "$@"`
	}
	if runtime.GOOS == "windows" {
		launcher = n.launcherForScript(name)
		switch agent {
		case agyAgent:
			launcher += " models"
			launcher = powerShellAgyFileSignIn(n.agyDataRoot(), launcher)
			launcher = "[Console]::Out.Write([char]30); [Console]::Error.Write([char]30); " + launcher
		case traexAgent:
			launcher = "[Console]::Out.Write([char]30); " + launcher
			if len(args) == 0 {
				args = []string{"debug", "models"}
			}
		case "codex":
			launcher += " app-server"
		}
	}
	if claudeConfigDir != "" {
		// The shell's startup files may export a different profile. Pin this probe's profile on the launcher command.
		launcher = localEnvironment("CLAUDE_CONFIG_DIR", claudeConfigDir, launcher)
	}
	cmd := exec.CommandContext(ctx, shell, append([]string{shellFlag(shell), launcher, "persona"}, args...)...)
	if runtime.GOOS == "windows" {
		cmd = shellCLICommand(ctx, shell, launcher, args)
	}
	cmd.Dir = dir
	if claudeConfigDir != "" {
		cmd.Env = append(withoutEnv(cmd.Environ(), []string{"CLAUDE_CONFIG_DIR"}), "CLAUDE_CONFIG_DIR="+claudeConfigDir)
	}
	return cmd, nil
}

// listAgentModels asks the launcher's agent for its catalog in an empty directory and returns any proven profile default.
func (n *Node) listAgentModels(ctx context.Context, name, agent string) ([]proto.AgentModel, *proto.LocalCLIDefault, error) {
	dir, err := os.MkdirTemp("", "persona-models-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	cmd, err := n.agentModelsCommand(ctx, name, agent, dir)
	if err != nil {
		return nil, nil, err
	}
	killGroupOnCancel(cmd)
	switch agent {
	case agyAgent:
		models, err := discoverAgyModels(ctx, cmd, name)
		return models, nil, err
	case cursorAgent:
		models, err := readFramedModels(ctx, cmd, name, cursorModelList)
		return models, nil, err
	case traexAgent:
		models, err := readFramedModels(ctx, cmd, name, traexModelList)
		if (err == nil && len(models) > 0) || ctx.Err() != nil {
			return models, nil, err
		}
		// Older versions may only have the public catalog, which omits per-model effort metadata.
		fallback, fallbackErr := n.agentModelsCommand(ctx, name, agent, dir, "models", "--json")
		if fallbackErr != nil {
			return nil, nil, errors.Join(err, fallbackErr)
		}
		killGroupOnCancel(fallback)
		models, fallbackErr = readFramedModels(ctx, fallback, name, traexModelList)
		if fallbackErr != nil {
			return nil, nil, errors.Join(err, fallbackErr)
		}
		return models, nil, nil
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	var stderr tailBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("start %s: %w", name, err)
	}
	defer func() {
		_ = cmd.Cancel() // the whole group: it would sit waiting for a message
		_ = cmd.Wait()
	}()
	type result struct {
		models []proto.AgentModel
		err    error
	}
	done := make(chan result, 1)
	go func() {
		var r result
		if agent == "codex" {
			r.models, r.err = codexModelList(stdin, stdout)
		} else {
			r.models, r.err = claudeModelList(stdin, stdout)
		}
		done <- r
	}()
	select {
	case r := <-done:
		if r.err != nil {
			if detail := catalogErrorDetail(stderr.String()); detail != "" {
				return nil, nil, fmt.Errorf("%s 没有给出模型列表：%w（%s）", name, r.err, detail)
			}
			return nil, nil, fmt.Errorf("%s 没有给出模型列表：%w", name, r.err)
		}
		if agent == "claude" {
			models, local := n.launcherSettingsModelDefault(ctx, name, dir, r.models)
			return models, local, nil
		}
		return r.models, nil, nil
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("%s 在 %d 秒内没有给出模型列表", name, int(launcherModelsTimeout.Seconds()))
	}
}

func catalogErrorDetail(parts ...string) string {
	var nonEmpty []string
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			nonEmpty = append(nonEmpty, s)
		}
	}
	if len(nonEmpty) == 0 {
		return ""
	}
	return textfmt.LauncherErrorSummary(redactSecrets(strings.Join(nonEmpty, "\n")), 200)
}

func readFramedModels(ctx context.Context, cmd *exec.Cmd, name string, parse func([]byte) ([]proto.AgentModel, error)) ([]proto.AgentModel, error) {
	catalog, err := readFramedCatalog(ctx, cmd, name)
	if err != nil {
		return nil, err
	}
	return parse(catalog)
}

// readFramedCatalog runs a one-shot catalog command prefixed with 0x1e (Record Separator), isolating the CLI's output
// from ~/.zshrc banners and summarizing shell-free failure details on non-zero exit.
func readFramedCatalog(ctx context.Context, cmd *exec.Cmd, name string) ([]byte, error) {
	var stderr tailBuffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s models: %w", name, ctx.Err())
	}
	if err != nil {
		_, afterMarker, hasMarker := bytes.Cut(out, []byte{0x1e})
		if !hasMarker {
			afterMarker = out
		}
		if detail := catalogErrorDetail(stderr.String(), string(afterMarker)); detail != "" {
			return nil, fmt.Errorf("%s models failed: %w (%s)", name, err, detail)
		}
		return nil, fmt.Errorf("%s models failed: %w", name, err)
	}
	_, catalog, ok := bytes.Cut(out, []byte{0x1e})
	if !ok {
		return nil, fmt.Errorf("%s model catalog: missing catalog marker", name)
	}
	return catalog, nil
}

func cursorModelList(out []byte) ([]proto.AgentModel, error) {
	return runtimeextras.CursorModelList(out)
}

// Both catalogs use config_name for -m. The debug catalog has the visibility and effort fields.
func traexModelList(out []byte) ([]proto.AgentModel, error) {
	type row struct {
		codexCachedModel
		ID   string `json:"config_name"`
		Name string `json:"name"`
	}
	var doc struct {
		Models []row `json:"models"`
	}
	var catalog []row
	out = bytes.TrimSpace(out)
	var err error
	if len(out) > 0 && out[0] == '{' {
		err = json.Unmarshal(out, &doc)
		catalog = doc.Models
	} else {
		err = json.Unmarshal(out, &catalog)
	}
	if err != nil {
		return nil, fmt.Errorf("decode TRAE CLI model catalog: %w", err)
	}
	models := []proto.AgentModel{}
	seen := map[string]bool{}
	for _, m := range catalog {
		if !m.visible() || !proto.ValidModelID(m.ID) || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		efforts, def, _ := m.efforts()
		efforts = proto.ProjectEfforts(efforts, proto.CodexEffortLevels)
		if !slices.Contains(efforts, def) {
			def = ""
		}
		models = append(models, proto.AgentModel{ID: m.ID, Name: firstOf(m.Name, m.DisplayName, m.Slug, m.ID),
			Description: m.Description, Efforts: efforts, DefaultEffort: def})
	}
	return models, nil
}

// discoverAgyModels waits for the catalog command to exit so a failed discovery cannot cache a partial list.
func discoverAgyModels(ctx context.Context, cmd *exec.Cmd, name string) ([]proto.AgentModel, error) {
	models, windows, err := agy.DiscoverModels(ctx, cmd, name, true, dropShellStartupNoise, catalogErrorDetail, transcriptindex.ParseAgyModelWindow)
	if err != nil {
		return nil, err
	}
	recordAgyModelWindows(windows)
	recordAgyModelCatalog(models)
	return models, nil
}

// claudeModelList asks a headless claude (stream-json both ways) for the models of its /model menu.
func claudeModelList(w io.Writer, r io.Reader) ([]proto.AgentModel, error) {
	req := `{"type":"control_request","request_id":"persona-models","request":{"subtype":"initialize"}}` + "\n"
	if _, err := io.WriteString(w, req); err != nil {
		return nil, err
	}
	var models []struct {
		Value           string   `json:"value"`
		ResolvedModel   string   `json:"resolvedModel"`
		DisplayName     string   `json:"displayName"`
		Description     string   `json:"description"`
		SupportsEffort  bool     `json:"supportsEffort"`
		SupportedEffort []string `json:"supportedEffortLevels"`
	}
	err := jsonLines(r, func(line []byte) (bool, error) {
		var msg struct {
			Type     string `json:"type"`
			Response struct {
				Subtype   string          `json:"subtype"`
				RequestID string          `json:"request_id"`
				Error     string          `json:"error"`
				Response  json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(line, &msg) != nil || msg.Type != "control_response" || msg.Response.RequestID != "persona-models" {
			return false, nil
		}
		if msg.Response.Subtype == "error" {
			return true, errors.New(msg.Response.Error)
		}
		var body struct {
			Models json.RawMessage `json:"models"`
		}
		if err := json.Unmarshal(msg.Response.Response, &body); err != nil {
			return true, err
		}
		if len(body.Models) == 0 || string(body.Models) == "null" {
			return true, errors.New("这个版本的 Claude Code 不提供模型列表，升级后再试")
		}
		return true, json.Unmarshal(body.Models, &models)
	})
	if err != nil {
		return nil, err
	}
	out := make([]proto.AgentModel, 0, len(models))
	seen := map[string]bool{}
	for _, m := range models {
		// An id listed again is left out, the first stays: Claude Code lists "default" twice when its settings say
		// "model": "default", and the Android panel closed on two rows of one model (#9998).
		if m.Value == "" || seen[m.Value] {
			continue
		}
		seen[m.Value] = true
		a := proto.AgentModel{ID: m.Value, Name: m.DisplayName, Description: m.Description, Default: m.Value == "default"}
		if m.ResolvedModel != m.Value {
			a.Resolved = m.ResolvedModel
		}
		if a.Name == "" {
			a.Name = m.Value
		}
		if m.SupportsEffort {
			// Only the levels a start takes (node.validModes); the order is the CLI's, weakest first.
			for _, e := range m.SupportedEffort {
				if slices.Contains(proto.EffortLevels, e) {
					a.Efforts = append(a.Efforts, e)
				}
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// codexModelList asks a codex app-server (JSON-RPC over stdio) for model/list, page by page; hidden models are left
// out as its own picker does.
func codexModelList(w io.Writer, r io.Reader) ([]proto.AgentModel, error) {
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		readErr <- jsonLines(r, func(line []byte) (bool, error) {
			select {
			case lines <- append([]byte(nil), line...):
				return false, nil
			case <-stop:
				return true, nil
			}
		})
		close(lines)
	}()
	call := func(id int, method string, params any, into any) error {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := w.Write(append(b, '\n')); err != nil {
			return err
		}
		for line := range lines {
			var msg struct {
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &msg) != nil || msg.ID == nil || *msg.ID != id || msg.Method != "" {
				continue // a notification, or a request of the server's: nothing this asks for
			}
			if msg.Error != nil {
				return errors.New(msg.Error.Message)
			}
			if into == nil {
				return nil
			}
			return json.Unmarshal(msg.Result, into)
		}
		if err := <-readErr; err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	}
	if err := call(1, "initialize", map[string]any{"clientInfo": map[string]any{"name": "persona", "title": "Persona", "version": "1"}}, nil); err != nil {
		return nil, err
	}
	if _, err := w.Write([]byte(`{"jsonrpc":"2.0","method":"initialized"}` + "\n")); err != nil {
		return nil, err
	}
	var out []proto.AgentModel
	cursor := ""
	for page := 0; page < 20; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var res struct {
			Data []struct {
				Model         string              `json:"model"`
				ID            string              `json:"id"`
				DisplayName   string              `json:"displayName"`
				Description   string              `json:"description"`
				Hidden        bool                `json:"hidden"`
				IsDefault     bool                `json:"isDefault"`
				DefaultEffort string              `json:"defaultReasoningEffort"`
				ServiceTiers  []proto.ServiceTier `json:"serviceTiers"`
				Efforts       []struct {
					Effort string `json:"reasoningEffort"`
				} `json:"supportedReasoningEfforts"`
			} `json:"data"`
			NextCursor *string `json:"nextCursor"`
		}
		if err := call(2+page, "model/list", params, &res); err != nil {
			return nil, err
		}
		for _, m := range res.Data {
			id := m.Model // what -m / thread/start take; id names the preset
			if id == "" {
				id = m.ID
			}
			if m.Hidden || id == "" {
				continue
			}
			a := proto.AgentModel{ID: id, Name: m.DisplayName, Description: m.Description, Default: m.IsDefault, DefaultEffort: m.DefaultEffort, ServiceTiers: m.ServiceTiers}
			if a.Name == "" {
				a.Name = id
			}
			for _, e := range m.Efforts {
				if e.Effort != "" {
					a.Efforts = append(a.Efforts, e.Effort)
				}
			}
			if len(a.Efforts) == 0 && a.DefaultEffort == "none" { // a model that takes no level (a gateway catalog's) has no default one
				a.DefaultEffort = ""
			}
			out = append(out, a)
		}
		if res.NextCursor == nil || *res.NextCursor == "" {
			break
		}
		cursor = *res.NextCursor
	}
	if out == nil {
		out = []proto.AgentModel{}
	}
	return out, nil
}

// jsonLines calls fn with each line of r that looks like a JSON object (an interactive zsh may print banners first)
// until fn says it is done.
func jsonLines(r io.Reader, fn func([]byte) (bool, error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16<<20) // a gateway's whole catalogue arrives on one line
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) > 0 && line[0] != '{' && bytes.IndexByte(line, '{') > 0 {
			line = []byte(strings.TrimSpace(textfmt.StripTerminalEscapes(string(line))))
		}
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		if done, err := fn(line); done || err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

type tailBuffer = osproc.TailBuffer
