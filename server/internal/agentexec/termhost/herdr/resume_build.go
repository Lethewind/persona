// Resume command construction for the Herdr cluster. These are the execution-
// domain halves of the node's claudeCommandLine / resumeArgv / agentResumeArgv
// builders. The Node supplies every resolver that touches its launchers, shell
// resolution, MCP files and managed-launcher registry through BuildDeps, so
// this package never imports internal/node.
//
// Faithful move; quoting, flags and ordering are unchanged.

package herdr

import (
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// BuildDeps is the node-supplied capability set for resume command building.
// Every method is a thin adapter over an existing Node method or package seam;
// shell/package vars that tests swap are read live by the adapter.
type BuildDeps interface {
	Logf(format string, args ...any)

	Bin() string
	Home() string
	Dir() string

	PSQuote(s string) string
	LauncherQ(name string, q func(string) string) string
	LauncherIn(name, dir string, q func(string) string) string
	CommandInProfile(cmd, dir string, q func(string) string) string

	PluginDir() string
	WriteMCPConfig() error
	MCPConfigPath() string
	AllowedTools(plugin string) string
	ReadonlyHooksPlugin() string
	MCPSuffix(spec Launch, q func(string) string) string

	LocalEnvironment(name, value, command string) string
	AgentCommand(cmd string, q func(string) string, shells ...string) string
	AgentStartCommand(cmd string, q func(string) string, shells ...string) string

	RestoreShells(home string) []string
	PaneShell() string
	PSPane(shells ...string) bool

	ValidModes(mode, effort string) error
	ModeFlags(mode, effort string) string
	PlanThenFlags(mode, then string) string

	OmpKnownFile(id string) string
	LocalInvocation(program string, q func(string) string) string
	CodexLauncher(name string, q func(string) string) string
	CodexTaskFlags(text string, q func(string) string) string
	WorkAgent(kind string) (name, program string, ok bool)
	WorkAgentCommand(launcher, program, model, effort, mode string) string
	WorkAgentResume(kind, cmd, id string) string
	AgyPaneLauncherQ(launcher string, q func(string) string) string
	AgyRuntimeModelEffort(launcher, model, effort string) (string, string)
	HerdrAgentName(kind string) string
	WithHerdrAgent(agent, cmd string) string
	TakesAssign(shells ...string) bool

	// RuntimeIDMatch reports whether id matches the node's runtime session id form.
	RuntimeIDMatch(id string) bool
}

// ValidID reports whether id is a valid Persona session id.
func ValidID(id string) bool { return nodeclient.ValidSessionID(id) }

// ModeFlags is the shared --permission-mode / --effort suffix.
func ModeFlags(mode, effort string) string {
	const effortAuto = "auto"
	var b strings.Builder
	if mode != "" {
		b.WriteString(" --permission-mode " + mode)
	}
	if effort != "" && effort != effortAuto { // no flag is the model's default
		b.WriteString(" --effort " + effort)
	}
	return b.String()
}

// WithDispatchReadonlyEnv carries PERSONA_DISPATCH_READONLY=1 into a command
// when the launch is dispatch-readonly, so hooks fail closed if the node is away.
func WithDispatchReadonlyEnv(d BuildDeps, cmd string, readonly bool) string {
	if readonly {
		return d.LocalEnvironment(nodeclient.DispatchReadonlyEnv, "1", cmd)
	}
	return cmd
}

// ClaudeCommandLine is the command that starts Claude for spec with args
// (--session-id / --resume …, mode flags), quoting with q.
func ClaudeCommandLine(d BuildDeps, spec Launch, args string, q func(string) string) string {
	if runtime.GOOS == "windows" {
		q = d.PSQuote
	}
	launcher := d.LauncherQ(spec.Launcher, q)
	if spec.ConfigDir != "" {
		launcher = d.LauncherIn(spec.Launcher, spec.ConfigDir, q)
	}
	if spec.Managed {
		launcher = q(d.Bin()) + " launch " + spec.Launcher
		if runtime.GOOS == "windows" {
			launcher = "& " + q(d.Bin()) + " launch " + q(spec.Launcher)
		}
		if spec.ConfigDir != "" {
			launcher = d.CommandInProfile(launcher, spec.ConfigDir, q)
		}
	}
	cmd := launcher + " " + args
	for _, dir := range spec.AdditionalDirs {
		cmd += " --add-dir " + q(dir)
	}
	if spec.Settings != "" {
		cmd += " --settings " + q(spec.Settings)
	}
	if spec.TaskInstructionFile != "" {
		cmd += " --append-system-prompt-file " + q(spec.TaskInstructionFile)
	}
	plugin := "" // read once: the rule and --plugin-dir name the same version
	if spec.Plugins {
		plugin = d.PluginDir()
	}
	// Refresh the shared mcp.json from the same snapshot the allowedTools list
	// reads, so a resumed Agent registers exactly the namespace set it is
	// permitted. Best effort; the start boundary writes it authoritatively.
	if err := d.WriteMCPConfig(); err != nil {
		d.Logf("write agent mcp config for claude command: %v", err)
	}
	cmd += " --mcp-config " + q(d.MCPConfigPath()) + " --allowedTools " + q(d.AllowedTools(plugin))
	if spec.Model != "" {
		cmd += " --model " + q(spec.Model)
	}
	if plugin != "" {
		cmd += " --plugin-dir " + q(plugin)
	}
	if spec.Hooks != "" {
		cmd += " --plugin-dir " + q(spec.Hooks)
		if spec.DispatchReadonly {
			cmd += " --plugin-dir " + q(d.ReadonlyHooksPlugin())
		}
	}
	if spec.Display != "" {
		cmd += " --plugin-dir " + q(spec.Display)
	}
	return cmd + d.MCPSuffix(spec, q)
}

// ClaudeResumeArgv is the resume_argv of a Claude Persona started: its start
// command with --resume id, told it is Claude, with the node directory and
// without the assistant environment. ok is false when herdr would refuse it.
func ClaudeResumeArgv(d BuildDeps, spec Launch, id string) (argv []string, ok bool) {
	if !ValidID(id) || d.ValidModes(spec.Mode, spec.Effort) != nil || d.ValidModes(spec.PlanThen, "") != nil {
		return nil, false
	}
	args := "--resume " + id + d.ModeFlags(spec.Mode, spec.Effort) + d.PlanThenFlags(spec.Mode, spec.PlanThen)
	return ResumeArgv(d, func(q func(string) string) string {
		return d.WithHerdrAgent(ResumeHerdrAgent(d, "claude"),
			WithDispatchReadonlyEnv(d, ClaudeCommandLine(d, spec, args, q), spec.DispatchReadonly))
	})
}

// ResumeArgv is the resume_argv that runs command, quoted with q, in the shell
// herdr opens the restored pane with. A PowerShell pane on Windows gets
// PowerShellResumeArgv; every other shell gets `eval "<command>"` (Dquote).
func ResumeArgv(d BuildDeps, command func(q func(string) string) string) (argv []string, ok bool) {
	if runtime.GOOS == "windows" && !d.PSPane(d.RestoreShells(d.Home())...) {
		return nil, false
	}
	if shells := d.RestoreShells(d.Home()); d.PSPane(shells...) {
		return PowerShellResumeArgvIn(d.Dir(), d.AgentStartCommand(command(d.PSQuote), d.PSQuote, shells...))
	}
	cmd := d.AgentCommand(command(Dquote), Dquote, d.PaneShell())
	if !Sayable(cmd) {
		return nil, false
	}
	return []string{"eval", cmd}, true
}

// ResumeHerdrAgent is the HERDR_AGENT in front of a resume_argv, only when the
// restore shell takes VAR=val cmd. herdr on Windows does not read it.
func ResumeHerdrAgent(d BuildDeps, kind string) string {
	if !d.TakesAssign(d.PaneShell()) {
		return ""
	}
	return d.HerdrAgentName(kind)
}

// AgentResumeArgv is the resume_argv for an agent Persona started (Claude,
// Codex, a compatible CLI, pi, Cursor, Antigravity).
func AgentResumeArgv(d BuildDeps, spec Launch, id string) (argv []string, ok bool) {
	kind := spec.Agent
	if kind == "" || kind == "claude" {
		return ClaudeResumeArgv(d, spec, id)
	}
	if kind == "omp" { // omp resumes a session file, never a pane or an id
		file := d.OmpKnownFile(id)
		if file == "" {
			return nil, false
		}
		return ResumeArgv(d, func(q func(string) string) string {
			return d.LauncherQ(spec.Launcher, q) + " --resume " + q(file)
		})
	}
	if !ValidID(id) && !d.RuntimeIDMatch(id) {
		return nil, false
	}
	return ResumeArgv(d, func(q func(string) string) string {
		if kind == "codex" {
			return d.LocalInvocation(d.Bin(), q) + " codex-start --herdr-resume " +
				d.CodexLauncher(spec.Launcher, q) + d.CodexTaskFlags(spec.TaskInstructions, q) + " resume " + id
		}
		if _, program, ok := d.WorkAgent(kind); ok {
			launcher := spec.Launcher
			resumeID := id
			model := spec.Model
			effort := spec.Effort
			if kind == "agy" {
				launcher = d.AgyPaneLauncherQ(launcher, q)
				resumeID = spec.AgyConversation
				model, _ = d.AgyRuntimeModelEffort(spec.Launcher, model, effort)
				// Orchestrator model ids run without an explicit effort.
				if proto.IsOrchestratorModelID(model) {
					effort = ""
				}
			}
			return d.WithHerdrAgent(ResumeHerdrAgent(d, kind),
				d.WorkAgentResume(kind, d.WorkAgentCommand(launcher, program, model, effort, spec.Mode), resumeID))
		}
		return d.WithHerdrAgent(ResumeHerdrAgent(d, kind),
			d.LauncherQ(spec.Launcher, q)+d.CodexTaskFlags(spec.TaskInstructions, q)+" resume "+id)
	})
}
