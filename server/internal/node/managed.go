package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretref"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Launchers kept by the hub ("Settings › Model", docs/integrations/launchers.md): the manager names the ones in this
// computer's scope on connect and on every change (launchers.catalog), the secrets of each withheld; they come when the
// node needs them (launchers.pull) and stay in this process's memory. A manager from before the catalog sends them all
// with their secrets (launchers.managed). A managed launcher runs as `personad launch <name> …`, which asks this node
// over the local socket for its settings and execs claude with them: the key is never written to a file, typed into a
// terminal or put on a command line.

// setManaged is launchers.managed (an older manager): every entry with its secrets.
func (n *Node) setManaged(list []proto.ManagedLauncher) {
	n.managed.SetManaged(list)
	forgetOfflineScan() // cached transcript rows include the launcher's context window
	n.ensureCursorHooksAsync()
}

// setCatalog is launchers.catalog: the providers in this computer's scope. A pushed one (delivery push) is fetched right
// away, one after another in the background.
func (n *Node) setCatalog(list []proto.ManagedLauncher) {
	prefetch := n.managed.SetCatalog(list)
	forgetOfflineScan()
	n.ensureCursorHooksAsync()
	if len(prefetch) > 0 {
		go func() {
			for _, name := range prefetch {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				if err := n.ensureManaged(ctx, name); err != nil {
					n.logf("launcher %s: not kept on this computer: %v", name, err)
				}
				cancel()
			}
		}()
	}
}

// Peer is the current connection's peer for the managed-launcher pull owner.
func (n *Node) Peer() *rpc.Peer { return n.peer }

// ensureManaged fetches a withheld managed launcher's settings through the connection's peer.
func (n *Node) ensureManaged(ctx context.Context, name string) error {
	return n.managed.Ensure(ctx, name, n)
}

// localLauncher says whether name is a launcher that is this computer's own CLI (proto.ManagedLauncher.Local):
// Persona adds no environment or settings of its own to it.
func (n *Node) localLauncher(name string) bool {
	l, ok := n.managed.Launcher(name)
	return ok && l.Local
}

// gatewayManaged says whether name is a launcher Persona runs on a gateway and key of its own. A local launcher signs
// in as the computer's own does, and switching a conversation treats it as one.
func (n *Node) gatewayManaged(name string) bool {
	l, ok := n.managed.Launcher(name)
	return ok && !l.Local
}

// readyLocalLauncher pulls the settings of name when it is a local launcher held without them (on demand, after a
// restart): its config directory is in them, and a switch that does not know it would resume in the wrong place.
func (n *Node) readyLocalLauncher(ctx context.Context, name string) error {
	if l, ok := n.managed.Launcher(name); ok && l.Local && l.Withheld {
		_, err := n.readyManagedLauncher(ctx, name)
		return err
	}
	return nil
}

// launcherCommand is what starts claude for a launcher name in a shell: the name itself (a ~/.zshrc function, or
// claude), or `personad launch <name>` for a managed one. Plain claude gets the machine's claude_start_dir as its
// CLAUDE_CONFIG_DIR when one is set: a computer whose claude is logged in under a profile directory, not ~/.claude,
// would otherwise answer every agent with "Not logged in" (#1459).
func (n *Node) launcherCommand(name string) string { return n.launcherCommandQ(name, shellQuote) }

// launcherCommandQ is launcherCommand quoting with q (herdrresume.go quotes without apostrophes).
func (n *Node) launcherCommandQ(name string, q func(string) string) string {
	if runtime.GOOS == "windows" {
		if proto.IsExternalLauncher(name) {
			return "throw 'External launcher is unavailable on Windows'"
		}
		if _, managed := n.managed.Launcher(name); managed {
			return "& " + powerShellQuote(n.bin) + " launch " + powerShellQuote(name)
		}
		command := "& " + powerShellQuote(name)
		if name == "claude" {
			if dir := n.claudeStartDir.Load(); dir != nil && *dir != "" {
				command = localEnvironment("CLAUDE_CONFIG_DIR", *dir, command)
			}
		}
		return command
	}
	if proto.IsExternalLauncher(name) {
		return "false" // only externalCLICommand may execute a locally registered adapter
	}
	if _, ok := n.managed.Launcher(name); ok {
		return q(n.bin) + " launch " + name
	}
	if n.isAgyRemoteCLI(name, false) {
		// The program itself: model lists and sign-in checks ask the same agy; only a pane's start and resume line
		// add --remote-agent (agyPaneLauncherQ).
		return agyAgent
	}
	if name == "claude" {
		if d := n.claudeStartDir.Load(); d != nil && *d != "" {
			return "CLAUDE_CONFIG_DIR=" + shellDirQ(*d, q) + " " + name
		}
	}
	if name == "codex" {
		if words, ok := mprobe.DefaultDiscovery.CodexArgv(name); ok && len(words) == 1 && filepath.IsAbs(words[0]) { // the ChatGPT app's codex, which the shell does not find
			return q(words[0])
		}
	}
	if filepath.IsAbs(name) {
		return q(name)
	}
	return name
}

// shellDirQ quotes a directory for a shell command with q, keeping a leading ~/ as "$HOME"/ so it is the home of the
// shell that runs it.
func shellDirQ(p string, q func(string) string) string {
	if p == "~" {
		return `"$HOME"`
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return `"$HOME"/` + q(rest)
	}
	return q(p)
}

func managedEnv(l proto.ManagedLauncher) []string {
	switch l.AgentType() {
	case "codex":
		var env []string
		if base := l.LaunchBaseURL(); base != "" {
			env = append(env, "OPENAI_BASE_URL="+base)
		}
		if l.APIKey != "" {
			env = append(env, "OPENAI_API_KEY="+l.APIKey)
		}
		env = withLauncherEnv(env, l)
		env = codexstart.WithCodexHeaders(env, l.Headers)
		if effectiveBase := envValue(env, "OPENAI_BASE_URL"); modelhttp.OpenCodeGo(effectiveBase) && envValue(env, codexstart.OpenCodeSessionEnv) == "" {
			session := cmp.Or(modelhttp.OpenCodeSessionHeaderValue(l.Headers), modelhttp.OpenCodeSessionID("launcher:"+cmp.Or(l.Name, effectiveBase)))
			env = append(env, codexstart.OpenCodeSessionEnv+"="+session)
		}
		return env
	case "agy":
		var env []string
		if l.BaseURL != "" {
			env = append(env, "GOOGLE_GEMINI_BASE_URL="+l.BaseURL)
		}
		if l.APIKey != "" {
			env = append(env, "GEMINI_API_KEY="+l.APIKey)
		}
		return withLauncherEnv(env, l)
	}
	return envList(providerEnv(l, "", "", false))
}

// withLauncherEnv adds the proxy fields and then the launcher's explicit environment (#5953).
func withLauncherEnv(env []string, l proto.ManagedLauncher) []string {
	for _, kv := range launcherProxyVars(l) {
		env = append(env, kv[0]+"="+kv[1])
	}
	for _, kv := range launcherEnvOverrides(l.Env) {
		env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, kv[0]+"=") })
		env = append(env, kv[0]+"="+kv[1])
	}
	return env
}

// envNames are the names env (KEY=value entries) sets.
func envNames(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		out = append(out, k)
	}
	return out
}

// artifactsOff turns Claude Code's Artifact tool off for a claude a managed launcher runs. Artifacts publish to
// claude.ai, which a gateway with an API key is not. Claude Code turns the tool on by default (since 2.1.26x), and an
// interactive session then sends the Artifact skills in its system message; a gateway that cannot carry them refuses
// the first request ("400 request is not representable on this edge: Claude Code Artifacts are enabled"), so every
// Agent started in herdr through it failed on its first turn while `claude -p` went on working. The environment
// variable reaches `personad launch` (headless runs) and the settings env alike; the settings file also says
// enableArtifact: false (mergeManagedSettings): off in --settings wins over the other settings sources.
const artifactsOff = "CLAUDE_CODE_DISABLE_ARTIFACT=1"

// managedSettingsEnv is managedEnv as a settings "env" map (providerEnv). Settings env wins over the process env, so
// the user's ~/.claude/settings.json (another gateway, another token) would otherwise replace a managed launcher's.
// The reply limit Persona works out is left to the process env, which `personad launch` sets for the model the
// session runs (sessionOutput); one the provider's own environment sets is pinned like the rest of it.
func managedSettingsEnv(l proto.ManagedLauncher) map[string]string {
	return unpinnedOutput(pinnedEnv(providerEnv(l, "", "", false)))
}

// agentExecutables: where the login shell found each CLI, and did not (#35407); shellAgentPathFunc: a test hook.
var agentExecutables, shellAgentPathFunc = launchhook.NewExecutableBook(mprobe.DiscoveryListTTL, mprobe.DiscoveryRetry, 15*time.Second), shellAgentPath

// agentSystemDirs are the system-wide install directories agentExecutable and commonNodePaths look in (Homebrew,
// /usr/local). A test that must not find the machine's own install points them elsewhere, as it does PATH and HOME.
var agentSystemDirs = []string{"/opt/homebrew/bin", "/usr/local/bin"}

// distroNodeDir is where a Linux distribution's package manager puts node, and so where `npm install -g` with that
// node puts claude. commonNodePaths looks there after agentSystemDirs; a test points it elsewhere with them (#6257).
var distroNodeDir = "/usr/bin"

// agentExecutableOnDisk finds a CLI on PATH or in the usual install locations without running shell startup files.
func agentExecutableOnDisk(bin string) string {
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	home := userHome()
	var candidates []string
	if jsEnv := strings.TrimSpace(os.Getenv("PERSONA_NODEJS")); jsEnv != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(jsEnv), bin))
	}
	candidates = append(candidates, filepath.Join(home, ".local", "bin", bin))
	if runtime.GOOS == "windows" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", bin+".exe"))
		if bin == "codex" {
			if local := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(local) {
				candidates = append(candidates, filepath.Join(local, "Programs", "OpenAI", "Codex", "bin", "codex.exe"))
			}
			candidates = append(candidates, codexstart.BundledAppCLI())
		}
	}
	for _, dir := range agentSystemDirs {
		candidates = append(candidates, filepath.Join(dir, bin))
	}
	candidates = append(candidates,
		filepath.Join(home, ".claude", "local", bin),
		filepath.Join(home, ".volta", "bin", bin),
	)
	for _, dir := range nvmVersionsDirs(home) {
		candidates = append(candidates, nvmBinPaths(dir, bin)...)
	}
	for _, np := range commonNodePaths() {
		candidates = append(candidates, filepath.Join(filepath.Dir(np), bin))
	}
	seen := map[string]bool{}
	for _, p := range candidates {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if st, err := os.Stat(p); err == nil && !st.IsDir() && (st.Mode().Perm()&0111 != 0 || runtime.GOOS == "windows") {
			return p
		}
	}
	return ""
}

func agentExecutable(bin string) (string, error) {
	if p := agentExecutableOnDisk(bin); p != "" {
		return p, nil
	}
	lookups, invalidated := mprobe.DefaultDiscovery.Counters() // a changed or refreshed list, or an extra PATH change, looks in the login shell again
	listed := launchhook.ListedAs(lookups, invalidated)
	if path := agentExecutables.Find(bin, listed, time.Now(), shellAgentPathFunc); path != "" {
		return path, nil
	}

	if bin == "codex" {
		if p := bundledCodexCLI(); p != "" {
			return p, nil
		}
	}

	return "", fmt.Errorf("%s not found in PATH or the usual install locations (node service environment; add its bin directory to PATH and restart the node, or symlink into ~/.local/bin)", bin)
}

// shellAgentPath is where the login shell finds bin, settled when it ran the lookup to the end ("" then: no bin).
func shellAgentPath(ctx context.Context, bin string) (string, bool) {
	quoted := shellQuote(bin)
	if runtime.GOOS == "windows" {
		quoted = powerShellQuote(bin)
	}
	out, err := launcherShellOutput(ctx, launchhook.AgentPathScript(runtime.GOOS == "windows", quoted))
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", false // exited early or timed out: nothing is known
	}
	return launchhook.ParseAgentPath(string(out))
}

func claudeExecutable() (string, error) { return agentExecutable("claude") }

func managedProbeExecutable(agent string) string {
	path := agentExecutableOnDisk(agent)
	if path == "" && agent == "codex" {
		return bundledCodexCLI()
	}
	return path
}

// A managed model probe can skip the user's rc file when its CLI and interpreter are already available.
func canProbeManagedDirectly(agent string) bool {
	if runtime.GOOS == "windows" {
		return true // keep the Windows executable and wrapper handling in Launch
	}
	exe := managedProbeExecutable(agent)
	if exe == "" {
		return false
	}
	dir, needsNode := launcherNodeDir(exe)
	if dir != "" {
		return true
	}
	if !needsNode {
		// An arbitrary wrapper may depend on tools added by the user's shell.
		return codexdiscovery.IsNativeExecutable(exe)
	}
	_, err := exec.LookPath("node")
	return err == nil
}

type launcherEnvResponse struct {
	// Local and Program: a launcher that is the computer's own CLI (proto.ManagedLauncher.Local) and the program it
	// runs. An older node sends neither, and is never given one.
	Local   bool   `json:"local"`
	Program string `json:"program"`
	Agent   string `json:"agent"`
	Model   string `json:"model"`
	Effort  string `json:"effort"`
	// ModelDefaultEfforts maps each declared model ID to its gateway-reported DefaultEffort; launchEffort uses the
	// one for the model the session runs when Effort is empty. Its named type lives in modelswitch so the node root
	// ratchet does not count the response DTO as root state.
	ModelDefaultEfforts modelswitch.ModelEffortDefaults `json:"model_default_efforts"`
	Env                 []string                        `json:"env"`
	Clear               []string                        `json:"clear"` // what to drop from the shell's env first (envClearFor)
	Args                []string                        `json:"args"`
	Error               string                          `json:"error"`
	Config              string                          `json:"config_fingerprint"`
	ModelDefaults       map[string]string               `json:"model_defaults"`
	// the provider's models that take no thinking level: Effort is not passed when the session runs one
	// (launchEffort); and its models' reported reply limits, for the limit of the model the session runs
	// (sessionOutput). An older node sends neither: Effort and Env as before.
	NoEffort  []string       `json:"no_effort"`
	MaxOutput map[string]int `json:"max_output_tokens"`
	// for a provider whose bypass list joins the inherited ones (mergesNoProxy): the user's settings env's lists, which
	// come before the shell's. An older node does not send it: the provider's list alone.
	NoProxyMerge map[string]string `json:"no_proxy_merge"`
	// for a Codex provider whose gateway serves Codex's model catalog (codex_catalog.go): its URL, and the codex
	// whose version the node checked. An older node sends neither: no catalog, as before.
	CodexCatalogURL   string `json:"codex_catalog_url"`
	CodexCatalogCodex string `json:"codex_catalog_codex"`
	// the node's PERSONA_MODEL_SOURCE_HOSTS, which a pane's shell need not carry (modelswitch.AdoptSourceHosts). An older node
	// does not send it: the process's own, as before.
	ModelSourceHosts string `json:"model_source_hosts"`
	// DisableOneMillionSuffix keeps bare gateway model IDs unmarked when resolving [1m] tier aliases at launch.
	DisableOneMillionSuffix bool `json:"disable_one_million_suffix"`
}

func (resp *launcherEnvResponse) claudeArgs(args []string, nodeDir string, warn func(string)) ([]string, error) {
	launcherArgs := nodekit.LauncherArgsBesidePromptFile(runtime.GOOS, nodeDir, resp.Args, args)
	if resp.Local {
		return resp.localClaudeArgv(args, launcherArgs), nil // no --settings of Persona's, as a shell launcher gets none
	}
	// Translate gateway tiers before assembling the command, then use the arguments Claude will actually see.
	args = modelswitch.GatewayModelArgsFor(args, resp.Env, resp.DisableOneMillionSuffix, warn)
	launcherArgs = modelswitch.GatewayModelArgsFor(launcherArgs, resp.Env, resp.DisableOneMillionSuffix, warn)
	argv := claude.ManagedArgv(args, launcherArgs, "", "")
	argv, env, err := managedClaudeLaunchOverrideFor(argv, resp.Env, resp.Model, resp.ModelDefaults, resp.DisableOneMillionSuffix, nodeDir)
	if err != nil {
		return nil, err
	}
	model := sessionModelFor(argv[1:], nil, env, resp.DisableOneMillionSuffix)
	resp.Clear = modelswitch.WithProviderToolSearch(resp.Clear, env)
	resp.Env, resp.Clear = sessionOutput(env, resp.Clear, resp.MaxOutput, model)
	effort := launchEffort(resp.Effort, resp.ModelDefaultEfforts, resp.NoEffort, model)
	return claudePowerShellArgs(context.Background(), nodeDir, claude.EffortArgs(argv, len(argv)-len(args), effort))
}

// localClaudeArgv is the command line of a local launcher: its program, the registered arguments, the registered
// model when neither they nor the caller name one, and the caller's arguments as given. No tier alias is rewritten
// and no setting is touched: the program answers for its own gateway and models.
func (resp *launcherEnvResponse) localClaudeArgv(args, launcherArgs []string) []string {
	argv := claude.ManagedArgv(args, launcherArgs, "", "")
	argv[0] = cmp.Or(resp.Program, "claude")
	own := len(argv) - len(args) // where the caller's arguments start
	if resp.Model != "" && modelArg(argv[1:]) == "" {
		argv = slices.Insert(argv, own, "--model", resp.Model)
		own += 2
	}
	// A local launcher may carry its own model list and defaults (checkLocal does not reject Models): resolve the
	// level for the model this start actually names, exactly as the managed path does. No tier alias is rewritten.
	model := modelArg(argv[1:])
	if model == "" {
		model = resp.Model
	}
	effort := launchEffort(resp.Effort, resp.ModelDefaultEfforts, resp.NoEffort, model)
	return claude.EffortArgs(argv, own, effort)
}

// localProgram is the file a local launcher runs: its program's name on this process's PATH, or the path given (a "~/"
// one in this computer's home). Only a file: a shell function or alias of the same name is never run, so a function
// that calls the launcher cannot recurse.
func localProgram(program string) (string, error) {
	if rest, ok := strings.CutPrefix(program, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		program = filepath.Join(home, rest)
	}
	return exec.LookPath(cmp.Or(program, "claude"))
}

// Launch is `personad launch [--ticket <ticket>] <name> [claude args…]`: the managed launcher's settings from the
// local node, a hand-off's values with a ticket (secretenv.go), then claude.
func Launch(ctx context.Context, name string, args []string, ticket string) error {
	line, err := nodeclient.Dial(ctx, launcherEnvRequest(name))
	if err != nil {
		return fmt.Errorf("personad launch %s: %w", name, err)
	}
	var resp launcherEnvResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		return errors.New("personad launch " + name + ": " + resp.Error)
	}
	agent := resp.Agent
	if agent == "" {
		agent = "claude"
	}
	var exe string
	if resp.Local {
		if exe, err = localProgram(resp.Program); err != nil {
			return errors.New(nodekit.LocalProgramLine(name, cmp.Or(resp.Program, "claude"), err))
		}
	} else if os.Getenv(managedModelProbeEnv) == "1" {
		// Prefer the probe's on-disk CLI before agentExecutable would look in the user's shell.
		exe = managedProbeExecutable(agent)
	}
	if exe == "" && os.Getenv("PERSONA_HERDR_NATIVE") == "1" {
		exe = herdrCoreNativeExecutable(agent)
		if exe == "" {
			return fmt.Errorf("personad launch: %s native executable not found", agent)
		}
	}
	if exe == "" {
		exe, err = agentExecutable(agent)
		if err != nil {
			return fmt.Errorf("personad launch: %w", err)
		}
	}
	nodeDir := nodeclient.DataDir()
	owner := managedLaunchOwnerFor(agent)
	argv, env, err := owner.beforeTicket(name, &resp, args, nodeDir)
	if err != nil {
		return err
	}
	if ticket != "" { // last: a launcher that fails above leaves the ticket for nothing else
		secrets, err := fetchSecretEnv(ctx, ticket)
		if err != nil {
			return errors.New("personad launch " + name + ": " + err.Error())
		}
		for _, k := range envNames(secrets) { // the launcher's own settings are never replaced by a hand-off
			if slices.Contains(envNames(resp.Env), k) {
				return errors.New("personad launch " + name + ": " + k + " is the provider's own setting, not a secret to hand over")
			}
		}
		env = append(withoutEnv(env, envNames(secrets)), secrets...)
	}
	catalog := resp.CodexCatalogURL
	// The node checked another codex than this one (another PATH): this one is asked, within the version probe timeout. That
	// is after the node answered (not part of LaunchNodeWait), and a fresh process has no version kept.
	if catalog != "" && !sameFile(exe, resp.CodexCatalogCodex) && !codexmodel.ReadsCatalog(codexVersionAt(context.Background(), exe)) {
		catalog = ""
	}
	argv, env, err = owner.postTicketArgv(name, nodeDir, &resp, args, argv, env, catalog)
	if err != nil {
		return err
	}
	env = withoutEnv(env, []string{codexBypassEnv, managedModelProbeEnv})
	exe, argv, env, err = owner.prepareNative(ctx, &resp, exe, argv, env)
	if err != nil {
		return err
	}
	env = withOpGuardEnv(env, nodeDir)
	exe, argv, env, _, err = launchExecWithHook(ctx, name, agent, owner, exe, argv, env)
	if err != nil {
		return fmt.Errorf("personad launch %s: %w", name, err)
	}
	handled, err := owner.afterHook(ctx, exe, argv, env)
	if err != nil {
		return err
	}
	if handled {
		return nil
	}
	return osproc.Exec(exe, argv, env)
}

// LaunchWithSecrets is `personad launch --ticket <ticket> [--shell] -- <command> [args…]` (withSecretTicket): the
// command with a hand-off's values in its environment (secretenv.go), the rest of the environment as the shell gave it.
// The command is plain claude, a launcher script by its absolute path, or with shell a function or alias of the login
// shell, which personad starts the way the launchers are listed (loginShellProgram, shellFlag) to run it
// (secretLaunchArgv). The values are fetched only once the command is known to be one of these.
func LaunchWithSecrets(ctx context.Context, ticket string, shell bool, argv []string) error {
	var exe string
	var err error
	if os.Getenv("PERSONA_HERDR_NATIVE") == "1" && len(argv) > 0 {
		argv, err = herdrCoreFallbackArgv(herdrCoreNativeExecutable(argv[0]), argv)
		if err == nil {
			exe = argv[0]
		}
	} else {
		exe, argv, err = secretLaunchArgv(shell, argv, loginShellProgram)
	}
	if err != nil {
		return err
	}
	secrets, err := fetchSecretEnv(ctx, ticket)
	if err != nil {
		return errors.New("personad launch " + argv[0] + ": " + err.Error())
	}
	env := append(withoutEnv(os.Environ(), envNames(secrets)), secrets...)
	env = withOpGuardEnv(env, nodeclient.DataDir())
	if launchhook.Configured(env) {
		if err := readonlyreport.LaunchHookGuard(env); err != nil {
			return err
		}
		home, _ := os.UserHomeDir()
		cwd, _ := os.Getwd()
		agent := ""
		if len(argv) > 0 {
			agent = filepath.Base(argv[0])
		}
		hookExe, hookArgv, hookEnv, wrapped, hookErr := launchhook.Apply(ctx, "launch-with-secrets", agent, "", exe, argv, env, cwd, home, identity.DataDir(home))
		if hookErr != nil {
			return fmt.Errorf("personad launch: %w", hookErr)
		}
		if wrapped {
			exe, argv, env = hookExe, hookArgv, hookEnv
		}
	}
	return osproc.Exec(exe, argv, env)
}

// secretLaunchArgv is what LaunchWithSecrets execs for argv: plain claude where the PATH (or the node) finds it; a
// launcher script by its absolute path, an executable regular file (a link to one counts); with shell, the login shell
// running `<name> "$@"` with the arguments after it, name a shell word, so neither it nor the arguments are parsed
// again (#20563).
func secretLaunchArgv(shell bool, argv []string, loginShellProgram func() string) (string, []string, error) {
	if len(argv) == 0 {
		return "", nil, errors.New("personad launch --ticket: -- needs a command")
	}
	name := argv[0]
	switch {
	case shell:
		if !shellcmd.NameRe.MatchString(name) {
			return "", nil, errors.New("personad launch --ticket --shell: not a shell function or alias name")
		}
		sh := loginShellProgram()
		exe, err := exec.LookPath(sh)
		if err != nil {
			return "", nil, fmt.Errorf("personad launch: the login shell %s: %w", sh, err)
		}
		if runtime.GOOS == "windows" {
			return exe, shellCLICommand(context.Background(), sh, "& "+powerShellQuote(name), argv[1:]).Args, nil
		}
		return exe, append([]string{sh, shellFlag(sh), name + ` "$@"`, name}, argv[1:]...), nil
	case name == "claude":
		exe, err := exec.LookPath(name)
		if err != nil {
			if exe, err = agentExecutable(name); err != nil {
				return "", nil, fmt.Errorf("personad launch: %w", err)
			}
		}
		return exe, argv, nil
	case filepath.IsAbs(name):
		st, err := os.Stat(name)
		if err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
			return "", nil, errors.New("personad launch --ticket: " + name + " is not an executable file")
		}
		return name, argv, nil
	}
	return "", nil, errors.New("personad launch --ticket: only -- claude, a launcher script's path, or --shell -- <function or alias>")
}

// crossManagedProfileEnv reports whether CLAUDE_CONFIG_DIR points to another launcher's private Persona profile
// (<nodeDir>/profiles/<other> with other != launcher), so Launch must not mutate that profile's .claude.json.
func crossManagedProfileEnv(env []string, launcher, nodeDir string) bool {
	dir := strings.TrimSpace(envValue(env, "CLAUDE_CONFIG_DIR"))
	if dir == "" || nodeDir == "" || launcher == "" {
		return false
	}
	profilesRoot := filepath.Join(nodeDir, "profiles")
	cleanDir := filepath.Clean(dir)
	owner := filepath.Base(cleanDir)
	return owner != launcher && sameScopePath(cleanDir, filepath.Join(profilesRoot, owner))
}

// launchArgv builds the argument vector for starting an agent.
// For Claude Code, provider effort is passed as --effort only when the arguments carry no --effort (#2307), and
// Launch leaves it out for a session model the gateway says takes none (launchEffort, #8798).
// codexCatalog is the model catalog URL of a Codex provider's gateway, "" for none (codexstart.ManagedProviderArgs).
func launchArgv(agent string, args, respArgs []string, respEffort, respModel string, respEnv []string, codexCatalog string) []string {
	return codexstart.BuildManagedLaunchArgv(agent, args, respArgs, respEffort, respModel,
		agentexec.WithoutModelArgs,
		func(merged []string) []string { return codexstart.ManagedProviderArgs(merged, respEnv, codexCatalog) },
		codexstart.ValueFlags,
		func() string {
			if provider := agyLauncherProvider(respEnv); provider != "" {
				return agyProviderSettings(provider)
			}
			return ""
		})
}

// managedProbeProgram rewrites a node-based CLI to its node interpreter for a
// model probe only; every other command keeps its own interpreter and PATH.
func managedProbeProgram(exe string, argv []string) (string, []string) {
	if os.Getenv(managedModelProbeEnv) != "1" {
		return exe, argv
	}
	if dir, _ := launcherNodeDir(exe); dir != "" {
		nodeExe := filepath.Join(dir, "node")
		return nodeExe, append([]string{nodeExe, exe}, argv[1:]...)
	}
	return exe, argv
}

// launchExec is what `personad launch` execs (exe, argv, env; argv[0] is the
// agent's name): in the agent sandbox when it is on (agentsandbox.go), and the
// family owner decides its own sandbox verdict and probe interpreter.
func launchExec(agent string, owner managedLaunchOwner, exe string, argv, env []string) (string, []string, []string, sandbox.AgentStatus) {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	rest := argv[1:]
	inner := func() *sandbox.StatusReason {
		return owner.sandboxReason(rest, env, cwd, home)
	}
	logf := func(format string, a ...any) { fmt.Fprintf(os.Stderr, "personad launch: "+format+"\n", a...) }
	command := append([]string{exe}, rest...)
	if probeExe, probeArgv := owner.probeProgram(exe, argv); probeExe != exe || !slices.Equal(probeArgv, argv) {
		exe, argv = probeExe, probeArgv
		command = append([]string{exe}, argv[1:]...)
	}
	wrapped, wenv, st := wrapAgent("launch "+agent, home, identity.DataDir(home), cwd, settingsArgs(rest), inner, command, env, logf)
	if wrapped[0] == exe {
		return exe, argv, env, st
	}
	return wrapped[0], wrapped, wenv, st
}

// launchExecWithHook runs the optional external launch-exec hook (PERSONA_LAUNCH_EXEC_HOOK) inside `personad launch`
// after launch.key authentication has completed, before falling back to launchExec when the hook is off or passes
// through. When the hook wraps the command, Persona's built-in agent sandbox is skipped to avoid nested sandboxing.
func launchExecWithHook(ctx context.Context, launcher, agent string, owner managedLaunchOwner, exe string, argv, env []string) (string, []string, []string, sandbox.AgentStatus, error) {
	if launchhook.Configured(env) {
		if err := readonlyreport.LaunchHookGuard(env); err != nil {
			return "", nil, nil, sandbox.AgentStatus{}, err
		}
		guarded, err := owner.beforeHook(ctx, exe, argv, env)
		if err != nil {
			return "", nil, nil, sandbox.AgentStatus{}, err
		}
		argv = guarded
		home, _ := os.UserHomeDir()
		cwd, _ := os.Getwd()
		reqExe, reqArgv := exe, argv
		if probeExe, probeArgv := owner.probeProgram(exe, argv); probeExe != exe || !slices.Equal(probeArgv, argv) {
			reqExe, reqArgv = probeExe, probeArgv
		}
		hookExe, hookArgv, hookEnv, wrapped, err := launchhook.Apply(ctx, "launch", agent, launcher, reqExe, reqArgv, env, cwd, home, identity.DataDir(home))
		if err != nil {
			return "", nil, nil, sandbox.AgentStatus{}, err
		}
		if wrapped {
			return hookExe, hookArgv, hookEnv, sandbox.AgentStatus{State: sandbox.AgentActive}, nil
		}
	}
	finalExe, finalArgv, finalEnv, st := launchExec(agent, owner, exe, argv, env)
	return finalExe, finalArgv, finalEnv, st, nil
}

// launcherEnv answers `personad launch` on the local socket: a withheld provider's secrets are fetched first.
func (n *Node) launcherEnv(name string) map[string]any {
	l, ok := n.managed.Launcher(name)
	if !ok {
		return map[string]any{"error": "no launcher " + name + " in Persona (设置 › 模型), or the hub has not sent it yet"}
	}
	if l.Withheld {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		var err error
		l, err = n.readyManagedLauncher(ctx, name)
		cancel()
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
	}
	if l.Name == "" { // removed from the catalog while its settings were being fetched
		return map[string]any{"error": "no managed launcher " + name + " on this computer"}
	}
	if strings.TrimSpace(l.Headers) != "" && !l.CustomHeadersSupported() {
		return map[string]any{"error": "custom_headers_unsupported: this runtime cannot send provider headers on the selected model path; clear them in Settings › Model Providers"}
	}
	env := managedEnv(l)
	out := map[string]any{"env": env, "clear": envClearFor(l), "args": l.Args, "agent": l.AgentType(), "model": l.Model}
	if l.Local {
		out["local"], out["program"] = true, l.ProgramName()
	}
	if l.AgentType() == "claude" {
		out["config_fingerprint"] = managedClaudeFingerprint(l)
		if !l.Local {
			out["model_defaults"] = managedClaudeModelDefaults(l, env)
		}
		if l.DisableOneMillionSuffix {
			out["disable_one_million_suffix"] = true
		}
	}
	// The launcher's own effort is the default for every session model; an empty one follows the session model's
	// DefaultEffort (model_default_efforts, launchEffort). Either can be withheld for a no_effort model.
	modelEfforts := modelswitch.ModelEffortDefaultsFor(l)
	if l.Effort != "" {
		out["effort"] = l.Effort
	}
	if len(modelEfforts) > 0 {
		out["model_default_efforts"] = modelEfforts
	}
	if (l.Effort != "" || len(modelEfforts) > 0) && len(noEffortModels(l)) > 0 { // the models it is not passed for (launchEffort)
		out["no_effort"] = noEffortModels(l)
	}
	if limits := outputLimits(l); limits != nil && l.AgentType() == "claude" { // the session model's limit (sessionOutput)
		out["max_output_tokens"] = limits
	}
	if catalog, codex := n.codexCatalogFor(l); catalog != "" { // waited for briefly: it never holds a start long
		out["codex_catalog_url"], out["codex_catalog_codex"] = catalog, codex
	}
	if mergesNoProxy(l) {
		out["no_proxy_merge"] = n.userNoProxy(l)
	}
	if hosts := strings.TrimSpace(os.Getenv(modelhttp.SourceHostsEnv)); hosts != "" && (l.AgentType() == "codex" || l.AgentType() == agyAgent) {
		out["model_source_hosts"] = hosts // a pane's shell need not carry the node's allowlist (modelswitch.AdoptSourceHosts)
	}
	return out
}

// launcherDefinition is a ~/.zshrc launcher's function body (a wrapper script's text, pathlaunchers.go), for its page
// in "Settings › Model", with anything that looks like a key or token replaced by •••.
func (n *Node) launcherDefinition(ctx context.Context, name string) (string, error) {
	if proto.IsExternalLauncher(name) {
		return "", nodeassistant.ExternalRefusal(ctx, "adapter_probe_unsupported")
	}
	if !shellcmd.NameRe.MatchString(name) {
		return "", fmt.Errorf("invalid launcher %q", name)
	}
	if path := n.scriptLauncher(ctx, name); path != "" {
		return scriptText(path, n.home)
	}
	script := "whence -f " + name + " 2>/dev/null || type " + name
	if runtime.GOOS == "windows" {
		script = "(Get-Command -Name " + powerShellQuote(name) + " -ErrorAction Stop).Definition"
	}
	out, err := oneShot(loginShell(ctx, script)).Output()
	if err != nil && len(out) == 0 {
		return "", fmt.Errorf("no launcher %s on this machine", name)
	}
	return secretref.MaskFreeText(strings.TrimSpace(string(out))), nil
}

// managedLaunchOwner is the one family decision for a managed launch. Launch
// selects an owner once from the authenticated launcher identity and then
// runs the same ordered steps; each owner overrides only steps its CLI differs
// in. The default owner implements the generic environment replacement and
// argv assembly.
type managedLaunchOwner interface {
	beforeTicket(name string, resp *launcherEnvResponse, args []string, nodeDir string) ([]string, []string, error)
	postTicketArgv(name, nodeDir string, resp *launcherEnvResponse, args, argv, env []string, catalog string) ([]string, []string, error)
	prepareNative(ctx context.Context, resp *launcherEnvResponse, exe string, argv, env []string) (string, []string, []string, error)
	sandboxReason(rest []string, env []string, cwd, home string) *sandbox.StatusReason
	probeProgram(exe string, argv []string) (string, []string)
	beforeHook(ctx context.Context, exe string, argv, env []string) ([]string, error)
	afterHook(ctx context.Context, exe string, argv, env []string) (bool, error)
}

// managedLaunchOwnerFor selects the owner once; the empty agent is the Claude
// compatibility default. This switch is the only family decision in the
// common launch flow.
func managedLaunchOwnerFor(agent string) managedLaunchOwner {
	switch agent {
	case "claude", "":
		return &claudeLaunchOwner{launchOwner: launchOwner{agent: "claude"}}
	case "codex":
		return &codexLaunchOwner{launchOwner: launchOwner{agent: "codex"}}
	case agyAgent:
		return &agyLaunchOwner{launchOwner: launchOwner{agent: agyAgent}}
	default:
		return &launchOwner{agent: agent}
	}
}

// launchOwner is the generic behavior for every launcher without a dedicated
// native step.
type launchOwner struct {
	agent string
}

func (o *launchOwner) beforeTicket(_ string, resp *launcherEnvResponse, _ []string, _ string) ([]string, []string, error) {
	// What the launcher sets replaces the shell's: with both, the agent would read the shell's (the first).
	return nil, append(withoutEnv(os.Environ(), envNames(resp.Env)), resp.Env...), nil
}

func (o *launchOwner) postTicketArgv(_, _ string, resp *launcherEnvResponse, args, _, env []string, catalog string) ([]string, []string, error) {
	return launchArgv(o.agent, args, resp.Args, "", resp.Model, resp.Env, catalog), env, nil
}

func (o *launchOwner) prepareNative(_ context.Context, _ *launcherEnvResponse, exe string, argv, env []string) (string, []string, []string, error) {
	return exe, argv, env, nil
}

func (o *launchOwner) sandboxReason(rest []string, env []string, cwd, home string) *sandbox.StatusReason {
	return sandbox.NewStatusReason("node-doctor.sandbox_unmanaged_agent", i18n.Args{"agent": o.agent})
}

func (o *launchOwner) probeProgram(exe string, argv []string) (string, []string) { return exe, argv }

func (o *launchOwner) beforeHook(_ context.Context, _ string, argv, _ []string) ([]string, error) {
	return argv, nil
}

func (o *launchOwner) afterHook(_ context.Context, _ string, argv, _ []string) (bool, error) {
	return false, nil
}

// claudeLaunchOwner merges the gateway settings and the Claude environment.
type claudeLaunchOwner struct {
	launchOwner
}

func (o *claudeLaunchOwner) beforeTicket(name string, resp *launcherEnvResponse, args []string, nodeDir string) ([]string, []string, error) {
	if len(resp.Clear) == 0 && !resp.Local {
		resp.Clear = legacyEnvClear
	}
	warn := func(msg string) { fmt.Fprintf(os.Stderr, "personad launch %s: %s\n", name, msg) }
	argv, err := resp.claudeArgs(args, nodeDir, warn)
	if err != nil {
		return nil, nil, fmt.Errorf("personad launch %s: %w", name, err)
	}
	if !resp.Local {
		resp.Clear = modelswitch.InheritedOutputClear(resp.Clear, resp.Env, os.Getenv) // a session Persona launched runs this one
	}
	resp.Clear, resp.Env = modelswitch.LaunchEnvFor(resp.Clear, resp.Env, os.Getenv("PERSONA_ASSISTANT") == "1")
	if resp.NoProxyMerge != nil { // the inherited bypasses still hold for what claude runs
		resp.Env = modelswitch.WithInheritedNoProxy(resp.Env, func(k string) string { return cmp.Or(resp.NoProxyMerge[k], os.Getenv(k)) })
	}
	env := append(withoutEnv(os.Environ(), resp.Clear), resp.Env...)
	// A proxy the shell still names that no longer answers would hold every request (deadproxy.go, #5953). A local
	// launcher's program keeps the shell's environment as it is: its proxies, its cache and its key are its own.
	if !resp.Local {
		env = netdiag.WithoutDeadProxies(env, resp.Env, envValue(resp.Env, "ANTHROPIC_BASE_URL"),
			func(msg string) { fmt.Fprintf(os.Stderr, "personad launch %s: %s\n", name, msg) })
	}
	if os.Getenv("PERSONA_ASSISTANT") == "1" && !resp.Local {
		argv, env, err = applyCacheProxyNoProxy(argv, env, resp.Clear, resp.NoProxyMerge, nodeDir, os.Getenv)
		if err != nil {
			return nil, nil, fmt.Errorf("personad launch %s: %w", name, err)
		}
	}
	if !resp.Local && !crossManagedProfileEnv(env, name, nodeDir) {
		if err := claude.ApproveAPIKey(env); err != nil { // agentexec/claude/apikeyapproval.go: else Claude asks whether to use the key, default No
			fmt.Fprintf(os.Stderr, "personad launch %s: could not mark the API key as approved for Claude Code: %v\n", name, err)
		}
	}
	return argv, env, nil
}

func (o *claudeLaunchOwner) postTicketArgv(name, nodeDir string, resp *launcherEnvResponse, _, argv, env []string, _ string) ([]string, []string, error) {
	if resp.Config != "" && os.Getenv("PERSONA_ASSISTANT") != "1" {
		stamp := managedLaunchStamp(name, resp.Config, settingsArg(argv), nodeDir)
		env = append(withoutEnv(env, []string{managedLaunchConfigEnv}), managedLaunchConfigEnv+"="+stamp)
	}
	return argv, env, nil
}

func (o *claudeLaunchOwner) sandboxReason(rest []string, env []string, cwd, home string) *sandbox.StatusReason {
	return claudeInnerReason(rest, env, cwd, home, nil)
}

func (o *claudeLaunchOwner) probeProgram(exe string, argv []string) (string, []string) {
	return managedProbeProgram(exe, argv)
}

// codexLaunchOwner owns the Codex native-process boundary and command checks.
type codexLaunchOwner struct {
	launchOwner
}

func (o *codexLaunchOwner) postTicketArgv(name, nodeDir string, resp *launcherEnvResponse, args, argv, env []string, catalog string) ([]string, []string, error) {
	var err error
	argv, env, err = o.launchOwner.postTicketArgv(name, nodeDir, resp, args, argv, env, catalog)
	if err != nil {
		return nil, nil, err
	}
	if os.Getenv(codexBypassEnv) == "1" {
		argv = codexstart.BypassArgs(argv, codexstart.ValueFlags)
	}
	return argv, env, nil
}

func (o *codexLaunchOwner) prepareNative(ctx context.Context, resp *launcherEnvResponse, exe string, argv, env []string) (string, []string, []string, error) {
	// The provider wrapper is another native process boundary. Resolve npm's shim too; never let cmd.exe parse the
	// first message on this final hop.
	var err error
	exe, env, err = codexstart.StartProgram(exe, true, env)
	if err != nil {
		return "", nil, nil, fmt.Errorf("%s %w", codexStartError, err)
	}
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	if err := guardCodexWritableSymlinks(ctx, argv, env, cwd, home); err != nil {
		return "", nil, nil, err
	}
	if hosts := modelswitch.AdoptSourceHosts(resp.ModelSourceHosts); hosts != "" {
		env = append(withoutEnv(env, []string{modelhttp.SourceHostsEnv}), hosts)
	}
	argv, env = modelswitch.CodexModelSource(argv, env, cwd, home)
	return exe, argv, env, nil
}

func (o *codexLaunchOwner) sandboxReason(rest []string, env []string, cwd, home string) *sandbox.StatusReason {
	return codexInnerReason(append([]string{"codex"}, rest...), env, cwd, home)
}

func (o *codexLaunchOwner) probeProgram(exe string, argv []string) (string, []string) {
	return managedProbeProgram(exe, argv)
}

func (o *codexLaunchOwner) beforeHook(ctx context.Context, exe string, argv, env []string) ([]string, error) {
	if hookVar := (codexBoundary{}).HookVar(env); hookVar != "" {
		return codexstart.EnsureNoSharedDaemon(ctx, exe, argv, env, hookVar)
	}
	return argv, nil
}

func (o *codexLaunchOwner) afterHook(_ context.Context, _ string, argv, _ []string) (bool, error) {
	if err := codexstart.CheckCommandLine(argv); err != nil {
		return false, fmt.Errorf("%s %w", codexStartError, err)
	}
	return false, nil
}

// agyLaunchOwner adds the Antigravity source proxy and child hand-off.
type agyLaunchOwner struct {
	launchOwner
}

func (o *agyLaunchOwner) prepareNative(_ context.Context, resp *launcherEnvResponse, exe string, argv, env []string) (string, []string, []string, error) {
	if hosts := modelswitch.AdoptSourceHosts(resp.ModelSourceHosts); hosts != "" {
		env = append(withoutEnv(env, []string{modelhttp.SourceHostsEnv}), hosts)
	}
	return exe, argv, env, nil
}

func (o *agyLaunchOwner) afterHook(_ context.Context, exe string, argv, env []string) (bool, error) {
	return sourceproxy.RunLaunchChild(exe, argv, env)
}
