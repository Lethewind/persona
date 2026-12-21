package node

import (
	"context"

	termherdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// Herdr's server is not started on Windows; the platform stub lives in
// termhost/herdr/launcher_windows.go. The shell-resolution variables and
// freshPaneShells below stay node-side because they depend on the Windows
// PowerShell decision helpers in powershell_start.go.

func launchHerdrServer(ctx context.Context, bin, sock string) (<-chan error, error) {
	return termherdr.LaunchServer(ctx, bin, sock)
}

func lockHerdrDir(dir string) (func(), error) { return termherdr.LockDir(dir) }

// herdrPaneShell: herdr on Windows does not read HERDR_AGENT, so nothing types it.
var herdrPaneShell = func() string { return "" }

// herdrRestoreShells selects PowerShell 7 for Windows restore scripts.
var herdrRestoreShells = windowsRestoreShells

// adoptedPaneShells / paneShellProgram are the Windows shell classification
// seams used by panes_actions.go and shellmiss.go.
var adoptedPaneShells = windowsAdoptedPaneShells

var paneShellProgram = windowsShellProgram

// freshPaneShells resolves a new pane. Only classic herdr gets foreground/config
// detection and a PowerShell default.
func (n *Node) freshPaneShells(ctx context.Context, launch host.Launcher, created *host.Created) []string {
	classic := created.Pane.Kind == host.Herdr
	if created.Shell != "" || !classic {
		return windowsPaneShellDecision(classic, created.Shell, nil, "")
	}
	var foreground []string
	if f, ok := launch.(host.ForegroundNamer); ok {
		if names, err := f.PaneForeground(ctx, created.Pane); err == nil {
			foreground = names
		}
	}
	if windowsForegroundUsable(foreground) {
		return windowsPaneShellDecision(true, "", foreground, "")
	}
	return windowsPaneShellDecision(true, "", foreground, herdr.TerminalDefaultShell(n.home))
}
