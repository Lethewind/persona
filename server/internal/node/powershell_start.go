package node

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// Windows PowerShell pane-shell classification and quoting live in
// agentexec/termhost/hostproc. These minimal zero-var adapters remain for
// out-of-slice root callers and the untouched Windows re-exec test.

const (
	windowsPowerShellPane = hostproc.WindowsPowerShellPane
	windowsGitBashShell   = hostproc.WindowsGitBashShell
)

func windowsShellName(shell string) string { return termhost.NormalizeShellName(shell) }

func windowsPowerShellProgram(shell string) bool { return hostproc.WindowsPowerShellProgram(shell) }

func windowsPaneShellDecision(classic bool, hostShell string, foreground []string, configShell string) []string {
	return hostproc.WindowsPaneShellDecision(classic, hostShell, foreground, configShell)
}

func windowsPaneShellError(shells ...string) error { return hostproc.WindowsPaneShellError(shells...) }

func powerShellPane(shells ...string) bool { return hostproc.PowerShellPane(shells...) }

func powerShellQuote(s string) string { return hostproc.PowerShellQuote(s) }

func powerShellStartLine(bash, path, anchor string) string {
	return hostproc.PowerShellStartLine(bash, path, anchor)
}

// cdThen keeps the root-owned PowerShell/OS shell quoting.
func cdThen(dir, cmd string, shells ...string) string {
	if powerShellPane(shells...) {
		return "Set-Location -LiteralPath " + powerShellQuote(dir) + "; " + cmd
	}
	sep := " && "
	for _, sh := range shells {
		switch strings.TrimPrefix(filepath.Base(sh), "-") {
		case "nu", "elvish":
			sep = "; "
		}
	}
	return "cd " + shellQuote(dir) + sep + cmd
}
