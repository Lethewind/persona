package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

func (n *Node) codexAssistantArgs(key string, boundary bool) []string {
	args := []string{"--disable", "memories", "--enable", "mcp_tool_list_changed"}
	if boundary {
		args = append(args, codexhooks.BoundaryArgs(n.codexBoundaryCommand(key))...)
	}
	return args
}

// codexAppServerScript starts an unmanaged Codex for Assistant or model discovery.
// An absolute executable bypasses the shell function that forwards the subcommand and configuration.
func (n *Node) codexAppServerScript(name string) string {
	if argv, ok := n.codexArgv(name); ok && len(argv) == 1 && filepath.IsAbs(argv[0]) {
		return codexstart.AssistantPathPrelude + scriptPath(argv[0]) + ` app-server "$@"`
	}
	return codexShell(n.launcherForScript(name))
}

// codexShell runs the launcher with `codex` turned into `codex <its flags> app-server <ours>`: the launcher's
// function sets what it sets (env, -c model_provider, -m …) exactly as when it starts the TUI.
// Use alias-safe definitions and calls: zsh expands aliases while parsing the script.
func codexShell(launcher string) string { return codexstart.CodexShell(launcher, "app-server") }

// codexAssistantCommand is the command that runs the Codex assistant's app-server with launcher in shell.
func (n *Node) codexAssistantCommand(shell, launcher string, args []string, resume bool) *exec.Cmd {
	return nodeassistant.CodexAssistantCommand(w123bCodexCommandDeps{n}, shell, launcher, args, resume)
}

func (n *Node) spawnAssistantAppServer(agent, id, cwd, launcher string, resume, spare bool, mode string, options ...modelExecution) (*nodeassistant.Process, error) {
	if agent == traexAgent {
		// The in-tree TRAE app-server launch is retired; active TRAE is owned by the runtime/remote-driver extension.
		// The closed family and its read-only history remain, but the main repository no longer starts the CLI.
		return nil, unsupportedAgentTypeError(traexAgent)
	}
	execution := executionOption(options)
	if err := execution.check(agent); err != nil {
		return nil, err
	}
	var source codexSource
	if agent == "codex" && (resume || id != "") {
		if !resume {
			return nil, errCodexAssistantThreadUnresolved
		}
		st, _ := n.state.Get(id)
		var err error
		if cwd, err = n.codexAssistantResumeDir(id, st); err != nil {
			return nil, err
		}
		var ok bool
		source, ok = n.codexAssistantResumeSource(id, nil)
		if !ok {
			return nil, errCodexAssistantThreadUnresolved
		}
	}
	if err := n.prepareAssistantCwd(cwd, execution.Strict); err != nil {
		return nil, err
	}
	var catalog string
	if id != "" {
		catalog = n.launchCatalog(context.Background(), id, cwd, "", false, false)
	}
	procOrigin := execution.Origin
	if procOrigin == "" && !execution.OriginKnown && id != "" {
		procOrigin = n.assistantOrigin(id)
	}
	visitor := execution.Visitor || n.sessionFlags().Visitor(id)
	var visitorID string
	if visitor && !resume && execution.StartupContext != nil {
		visitorID = sessionassistant.NewIDFrom(execution.StartupContext)
	}
	if visitor && !resume && visitorID == "" {
		return nil, nodekit.ErrVisitorMismatch
	}
	var root, memDir string
	if procOrigin == originInbox || visitor {
		root = n.realDir(cwd)
	} else {
		root, memDir = n.codexDirs(cwd)
	}
	key := "proc-" + randHex(8)
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	startup := codexThreadOptions{mode: mode}
	var writePolicy proto.AssistantWriteBoundary
	startup.compactLimit = n.assistantCompactionPolicy(launcher, cwd, "", execution).codexLimit()
	startup.compactPrompt = n.assistantCompactInstructions(id)
	if procOrigin != originInbox && !visitor {
		writePolicy = n.writes().Launch(context.Background(), id, execution.Execution)
	}
	args := n.codexAssistantArgs(key, !writePolicy.IsZero())
	if visitor {
		args = agentexec.VisitorCodexArgs(n.bin, n.dir, firstNonEmpty(visitorID, id, key), true)
	}
	cmd := n.codexAssistantCommand(shell, launcher, args, resume)
	if source.home != "" {
		cmd.Env = identity.Environment(cmd.Env, "CODEX_HOME="+source.home)
	}
	cmd.Dir = root
	gateEnv, releaseGates, nameGates := n.assistantLarkEnvNamed(cwd, id) // its addresses at the gate proxy go with the process
	categories := categoriesFromEnv(gateEnv)
	started := false
	defer func() { // from its start on the process lets go of them (CleanUp)
		if !started {
			releaseGates()
		}
	}()
	// The app-server runs in a runner named by its process key (sessionhost_codex.go): it outlives this node
	// process, and a hot update hands it to the next one instead of stopping it.
	timing := telemetry.NodeSendOf(nodekit.StartContext(execution.StartupContext))
	timing.Mark("codex_runner_requested", true)
	runner, err := n.prepareCodexRunner(key, id, agent)
	if err != nil {
		return nil, err
	}
	defer runner.Abort()
	var proc atomic.Pointer[nodeassistant.Process]
	runner.OnRetire(codexRunnerRetire(n.dir, &proc))
	gateEnv = nodeassistant.RunnerGateEnv(gateEnv, runner.Endpoints().GateBase, n.gates().Addr())
	cmd.Env = identity.Environment(cmd.Env, gateEnv...)
	cmd.Env = identity.Environment(cmd.Env, modelswitch.ModelSourceEnvironment(sourceSession(assistantModelSource(execution), id), n.bin)...)
	if agent == "codex" {
		cmd, err = n.writes().ConfineCodex(writePolicy, cwd, cmd, n.codexHome())
		if err != nil {
			return nil, err
		}
	}
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	msysCmdLine(cmd)
	processExecution := execution
	processExecution.StartupContext = nil // a live or resident process must never keep the completed RPC's context
	if processExecution.IsRouter() || n.sessionFlags().Router(id) {
		processExecution.SessionProfile = assistantwire.SessionProfileRouter
	}
	p, err := n.startPrepared(context.Background(), id, cwd, launcher, nodeassistant.NewLaunch(agentexec.ProcessStart{Agent: agent, Cmd: cmd,
		Fingerprint: n.executionFingerprint(launcher, processExecution), ProcKey: n.processKey(launcher, processExecution),
		CatalogDigest: catalog, CodexRoutine: nodeassistant.CodexRoutineScope(processExecution.Execution, firstNonEmpty(mode, n.codexPermissionMode(id))),
		WritePolicy: writePolicy, Categories: categories.Value, CategoriesKnown: categories.Known, Origin: procOrigin, Visitor: visitor},
		processExecution.Execution, processExecution.opening, runner,
		assistantCodexStart{n: n, id: id, root: root, resume: resume, spare: spare, main: execution.IsMain, startup: startup, timing: timing, proc: &proc}).
		Resumes(resume).Holds(releaseGates).AsAppServer(agentexec.CodexLink{Key: key, VisitorID: agentexec.VisitorID(visitorID), MemDir: memDir,
		ResumeHome: source.home, ResumeThread: source.thread, ResumePath: source.path}, nameGates))
	started = p != nil
	if err != nil {
		return nil, err
	}
	timing.Mark("codex_spawn_ready", true)
	return p, nil
}

// assistantCodexStart is what a start of an app-server changes on n outside its process.
type assistantCodexStart struct {
	n                   *Node
	id, root            string // the conversation, "" for a new one; its workspace as Codex gets it
	resume, spare, main bool
	startup             codexThreadOptions
	timing              telemetry.NodeSendTiming
	proc                *atomic.Pointer[nodeassistant.Process] // whose record its runner's end removes (codexRunnerRetire)
}

func (s assistantCodexStart) Launched(string, *nodeassistant.Runner) {
	s.timing.Mark("codex_runner_started", true)
}

func (s assistantCodexStart) Installed(p *nodeassistant.Process) {
	s.proc.Store(p)
	s.n.mu.Lock()
	s.n.processes.Register("", p.Codex().StartedWith().Key, p)
	s.n.mu.Unlock()
	s.n.seat().Connects(p)
	p.Lives()
}

func (s assistantCodexStart) OpenThread(p *nodeassistant.Process) error {
	ctx, cancel := context.WithTimeout(telemetry.WithNodeSend(context.Background(), s.timing), codexStartTimeout)
	defer cancel()
	err := s.n.openAssistantCodex(ctx, p.Codex(), s.id, s.root, s.resume, s.startup)
	s.timing.Mark("codex_handshake", err == nil)
	if err == nil && s.id == "" { // a new thread received its session ID as it opened
		link := p.Codex().StartedWith()
		p.CatalogTold(s.n.launchCatalog(ctx, firstNonEmpty(string(link.VisitorID), p.ID()), p.StartedWith().Cwd, "", false, false))
	}
	return err
}

func (s assistantCodexStart) ThreadOpened(p *nodeassistant.Process) {
	if !s.spare && s.n.publishSession(p) && p.StartedWith().Agent == "codex" { // with its thread id, a new thread's too (write_boundary_starts.go)
		s.n.recordWriteBoundaryStart(p.ID(), s.main, p.Origin() == originInbox, p.StartedWith().WritePolicy)
	}
}

// codexDirs is the workspace and the memory directory (made if missing) as Codex gets them, symlinks resolved: both
// are writable roots, and its macOS sandbox refuses one with a symlink in it (~/.persona → .persona, a ~/.claude kept in
// dotfiles), turning every command down before it runs. Only Codex sees the real paths; the session keeps its cwd.
func (n *Node) codexDirs(cwd string) (root, memDir string) {
	memDir = n.memoryOwner().ForUse(cwd)
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		n.logger.Printf("assistant codex: memory dir: %v", err)
	}
	return n.realDir(cwd), n.realDir(memDir)
}

func (n *Node) realDir(dir string) string {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		n.logger.Printf("assistant codex: resolve %s: %v", dir, err)
		return dir
	}
	return real
}

// codexSparePort is one send's access to the node primitives codexspare needs
// to reconcile a fresh Codex cold start after a recycled adopted spare.
type codexSparePort struct{ n *Node }

func (p codexSparePort) AbandonFreshStart(id string) {
	p.n.state.AbandonStart(id)
	p.n.mu.Lock()
	p.n.localTranscripts.Paths().Delete(id)
	p.n.settings.Delete(id)
	p.n.mu.Unlock()
	p.n.ultracodeBook.Forget(id)
}

func (p codexSparePort) Lock(id string) func() { return p.n.assistantExec().Life().Take(id) }

// w123bCodexCommandDeps adapts the node's launcher registry and shell/PowerShell
// helpers to the extracted Codex command builder.
type w123bCodexCommandDeps struct{ n *Node }

func (d w123bCodexCommandDeps) BaseEnv() []string {
	return withoutEnv(os.Environ(), []string{categoriesEnv, categoriesFileEnv})
}
func (d w123bCodexCommandDeps) ClearEnv(env, clear []string) []string { return withoutEnv(env, clear) }
func (d w123bCodexCommandDeps) NodeDir() string                       { return d.n.dir }
func (d w123bCodexCommandDeps) LauncherForScript(name string) string {
	return d.n.launcherForScript(name)
}
func (d w123bCodexCommandDeps) ManagedLauncher(name string) (proto.ManagedLauncher, bool) {
	return d.n.managed.Launcher(name)
}
func (d w123bCodexCommandDeps) CodexCatalog(l proto.ManagedLauncher) string {
	catalog, _ := d.n.codexCatalogFor(l)
	return catalog
}
func (d w123bCodexCommandDeps) ManagedEnv(l proto.ManagedLauncher) []string { return managedEnv(l) }
func (d w123bCodexCommandDeps) LaunchArgv(provider proto.ManagedLauncher, args []string, model string, env []string, catalog string) []string {
	return managedLaunchArgv("codex", args, provider.Args, provider.CodexProvider, model, env, catalog)
}
func (d w123bCodexCommandDeps) EnvClearFor(l proto.ManagedLauncher) []string { return envClearFor(l) }
func (d w123bCodexCommandDeps) OtherSpelling(key string) []string            { return otherSpelling(key) }
func (d w123bCodexCommandDeps) ShellEnvCarriers(assignments []string) (args, env []string) {
	return codexstart.ShellEnvCarriers(assignments)
}
func (d w123bCodexCommandDeps) ShellFlag(shell string) string { return shellFlag(shell) }
func (d w123bCodexCommandDeps) WithOpGuardEnv(env []string, dir string) []string {
	return secgate.WithOpGuardEnv(env, dir)
}
func (d w123bCodexCommandDeps) PowerShellCodexCommand(command string, args []string, routeCodex bool) string {
	return powerShellCodexCommand(command, args, routeCodex)
}
func (d w123bCodexCommandDeps) PowerShellProcessScript(command string) string {
	return powerShellProcessScript(command)
}
func (d w123bCodexCommandDeps) PowerShellManagedEnvironment(managed []string) string {
	return powerShellManagedEnvironment(managed)
}
func (d w123bCodexCommandDeps) AppServerScript(launcher string) string {
	return d.n.codexAppServerScript(launcher)
}
