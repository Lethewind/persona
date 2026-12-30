// Resume command construction for the Herdr cluster: the text of a Claude
// start and of a resume_argv, and how herdr's restore starts each agent again.
// Everything here works on values: the node resolves launchers, tools and
// plugins and picks the shell, this package words the command.

package herdr

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// ValidID reports whether id is a valid Persona session id.
func ValidID(id string) bool { return nodeclient.ValidSessionID(id) }

// Restore is how herdr's restore starts an agent again. The zero Restore is
// Claude's, as an agent kind of "" is.
type Restore struct{ agent string }

// RestoreOf is the Restore of an agent kind.
func RestoreOf(agent string) Restore {
	if agent == "claude" {
		agent = ""
	}
	return Restore{agent}
}

// IsClaude: by Claude's start line with --resume.
func (r Restore) IsClaude() bool { return r.agent == "" }

// ByFile: by the session file, never a pane or an id.
func (r Restore) ByFile() bool { return r.agent == "omp" }

// ByCodexStart: through personad codex-start.
func (r Restore) ByCodexStart() bool { return r.agent == "codex" }

// ByConversation: by the native conversation the pane runs, not the session's id.
func (r Restore) ByConversation() bool { return r.agent == AgyAgent }

// BehindVisitor: a visitor's runs behind the visitor's parent, as its first start did.
func (r Restore) BehindVisitor() bool { return r.agent == "pi" }

// WithDispatchReadonlyEnv carries PERSONA_DISPATCH_READONLY=1 into a command
// when the launch is dispatch-readonly, so hooks fail closed if the node is away.
func WithDispatchReadonlyEnv(cmd string, readonly bool) string {
	if readonly {
		return hostproc.LocalEnvironment(nodeclient.DispatchReadonlyEnv, "1", cmd)
	}
	return cmd
}

// WithVisitorEnv disables Claude Code auto-memory and tool search in the process environment for a visitor Agent.
func WithVisitorEnv(cmd string, visitor bool) string {
	if !visitor {
		return cmd
	}
	cmd = hostproc.LocalEnvironment("ENABLE_TOOL_SEARCH", "false", cmd)
	return hostproc.LocalEnvironment("CLAUDE_CODE_DISABLE_AUTO_MEMORY", "1", cmd)
}

// ClaudeLine is what a Claude start line needs besides its Launch: the
// launcher as typed, the arguments that name the session, Persona's MCP file
// with the tools granted, and the plugins. The zero value starts nothing.
type ClaudeLine struct {
	launcher, args                 string
	mcpConfig, tools, mcpSuffix    string
	skillsPlugin, readonlyHooksDir string
}

// NewClaudeLine starts from the launcher as typed and args (--session-id /
// --resume …, mode flags).
func NewClaudeLine(launcher, args string) ClaudeLine {
	return ClaudeLine{launcher: launcher, args: args}
}

// WithMCP names Persona's MCP file, the tools it grants, and the owner's own
// servers (suffix, as typed).
func (l ClaudeLine) WithMCP(config, tools, suffix string) ClaudeLine {
	l.mcpConfig, l.tools, l.mcpSuffix = config, tools, suffix
	return l
}

// WithPlugins names Persona's skills plugin and the read-only hooks' plugin.
func (l ClaudeLine) WithPlugins(skills, readonlyHooks string) ClaudeLine {
	l.skillsPlugin, l.readonlyHooksDir = skills, readonlyHooks
	return l
}

// Command is the command that starts Claude for spec, quoting with q. A
// visitor's gets no directories, skills, built-in tools or servers of the owner.
func (l ClaudeLine) Command(spec Launch, q func(string) string) string {
	cmd := l.launcher + " " + l.args
	if !spec.Visitor {
		for _, dir := range spec.AdditionalDirs {
			cmd += " --add-dir " + q(dir)
		}
	}
	if spec.Settings != "" {
		cmd += " --settings " + q(spec.Settings)
	}
	if spec.Visitor {
		cmd += " --setting-sources " + q("")
	}
	if spec.TaskInstructionFile != "" {
		cmd += " --append-system-prompt-file " + q(spec.TaskInstructionFile)
	}
	cmd += " --mcp-config " + q(l.mcpConfig) + " --allowedTools " + q(l.tools)
	if spec.Visitor {
		cmd += " --tools " + q("")
	}
	if spec.Model != "" {
		cmd += " --model " + q(spec.Model)
	}
	if l.skillsPlugin != "" && spec.Plugins && !spec.Visitor {
		cmd += " --plugin-dir " + q(l.skillsPlugin)
	}
	if spec.Hooks != "" {
		cmd += " --plugin-dir " + q(spec.Hooks)
		if spec.DispatchReadonly {
			cmd += " --plugin-dir " + q(l.readonlyHooksDir)
		}
	}
	if spec.Display != "" && !spec.SkipLiveReplies {
		cmd += " --plugin-dir " + q(spec.Display)
	}
	if spec.Visitor {
		return cmd + " --strict-mcp-config"
	}
	return cmd + l.mcpSuffix
}

// CdResume is cmd run in dir ("" changes nothing). It goes outside the agent's
// environment assignments, so they still bind to the agent rather than to cd.
func CdResume(dir, cmd string, q func(string) string, shells ...string) string {
	if dir == "" {
		return cmd
	}
	if hostproc.PowerShellPane(shells...) {
		return "Set-Location -LiteralPath " + hostproc.PowerShellQuote(dir) + " -ErrorAction Stop; " + cmd
	}
	sep := " && "
	for _, sh := range shells {
		switch strings.TrimPrefix(filepath.Base(sh), "-") {
		case "nu", "elvish":
			sep = "; "
		}
	}
	return "cd " + q(dir) + sep + cmd
}

// EvalResumeArgv is the resume_argv that runs cmd, quoted with Dquote, in a
// restored pane's POSIX shell; ok is false when herdr would refuse it.
func EvalResumeArgv(cmd string) (argv []string, ok bool) {
	if !Sayable(cmd) {
		return nil, false
	}
	return []string{"eval", cmd}, true
}
