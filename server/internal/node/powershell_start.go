package node

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
)

// Windows platform files classify PowerShell 7 separately from refused legacy shells.
const (
	windowsPowerShellPane = "windows-powershell"
	windowsCmdPane        = "windows-cmd"
	windowsGitBashShell   = "windows-git-bash"
)

// windowsShellName normalizes a Windows shell program without depending on the test machine's path semantics.
func windowsShellName(shell string) string { return termhost.NormalizeShellName(shell) }

// windowsPowerShellProgram reports whether a reported shell program is Windows PowerShell or PowerShell 7.
func windowsPowerShellProgram(shell string) bool {
	shell = windowsShellName(shell)
	return shell == "powershell" || shell == "pwsh"
}

// windowsShellProgram includes cmd and Windows PowerShell for the classic pane's dispatch decision, and on Windows for
// whether a pane's shell is at rest (paneShellProgram).
func windowsShellProgram(shell string) bool { return termhost.IsWindowsShellProgram(shell) }

// windowsClassicShellKind selects the dispatch mode for the shells classic Herdr uses on Windows.
func windowsClassicShellKind(shell string) string {
	switch windowsShellName(shell) {
	case "pwsh":
		return windowsPowerShellPane
	case "cmd", "powershell":
		return windowsCmdPane
	case "bash", "sh":
		return windowsGitBashShell
	default:
		return windowsCmdPane
	}
}

// windowsForegroundUsable says whether the foreground answer can select the pane shell: its innermost/last program is
// a shell the node knows. An error or empty answer reaches this as nil and therefore falls through to config.
func windowsForegroundUsable(foreground []string) bool {
	return len(foreground) > 0 && windowsShellProgram(foreground[len(foreground)-1])
}

// windowsPaneShellDecision narrows the change to a host that names PowerShell and to a new classic-herdr pane. Every
// unnamed nonclassic pane returns main's empty fallback. A host-named non-PowerShell shell stays exactly as reported.
func windowsPaneShellDecision(classic bool, hostShell string, foreground []string, configShell string) []string {
	if hostShell != "" {
		return []string{windowsClassicShellKind(hostShell)}
	}
	if !classic {
		return []string{windowsCmdPane}
	}
	if windowsForegroundUsable(foreground) {
		return []string{windowsClassicShellKind(foreground[len(foreground)-1])}
	}
	if configShell != "" {
		return []string{windowsClassicShellKind(configShell)}
	}
	return []string{windowsPowerShellPane}
}

// windowsPaneShellError refuses cmd.exe before a start file or pane input can be produced.
func windowsPaneShellError(shells ...string) error {
	if len(shells) > 0 && (shells[len(shells)-1] == windowsCmdPane || windowsGitBashPane(shells...)) {
		return errors.New("the Windows terminal must run PowerShell 7 (pwsh.exe); configure its default shell before starting an Agent")
	}
	return nil
}

// windowsAdoptedPaneShells classifies the innermost shell before an adopted-pane start.
func windowsAdoptedPaneShells(names []string) []string {
	if len(names) > 0 {
		return []string{windowsClassicShellKind(names[len(names)-1])}
	}
	return names
}

// powerShellPane reports only the singleton sentinel made by windowsPaneShellDecision or windowsAdoptedPaneShells.
// A shell's name never selects the handoff by itself.
func powerShellPane(shells ...string) bool {
	return len(shells) == 1 && shells[0] == windowsPowerShellPane
}

func windowsGitBashPane(shells ...string) bool {
	return len(shells) == 1 && shells[0] == windowsGitBashShell
}

// startCommandShells preserves the shell reading the native start script.
func startCommandShells(shells []string) []string {
	return shells
}

// powerShellQuote makes s one single-quoted PowerShell string. Backslashes, dollars, backticks and operators are
// literal inside single quotes. PowerShell recognizes ASCII apostrophes and four Unicode single-quote variants as
// delimiters; double each one to keep it literal. Double-quote variants need no escape inside a single-quoted string.
func powerShellQuote(s string) string {
	return "'" + strings.NewReplacer(
		"'", "''",
		"‘", "‘‘",
		"’", "’’",
		"‚", "‚‚",
		"‛", "‛‛",
	).Replace(s) + "'"
}

// powerShellStartLine invokes the private PowerShell script with a short line.
// The anchor identifies command consumption without embedding the full Agent command.
func powerShellStartLine(bash, path, anchor string) string {
	line := "& " + powerShellQuote(path)
	if anchor != "" {
		line += "; $null = " + powerShellQuote(anchor)
	}
	return line
}

// powerShellStartShell resolves the verified shell before a script is dispatched.
// Tests can substitute the resolver without installing another shell.
var powerShellStartShell = interactiveShell
