package node

import (
	"context"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// This file is the node-side shim for the Herdr-core terminal-host cluster,
// which now lives in server/internal/agentexec/termhost/herdr. The node keeps
// the type alias so every existing reference and the host registry keep
// working, and wires the platform capabilities the execution package cannot
// own: the process scan, the agy presence probe and the Windows login shell.

// herdrCoreHost is the moved herdr.CoreHost.
type herdrCoreHost = herdr.CoreHost

// newHerdrCoreHost builds the Herdr-core host with the node's platform adapters.
func newHerdrCoreHost(c *herdrcore.Client) *herdrCoreHost {
	return herdr.NewCoreHost(c,
		herdr.WithProcLister(nodeHostProcLister),
		herdr.WithPresenceSession(agyPresenceSession),
		herdr.WithWindowsLoginShell(windowsLoginShell),
	)
}

// nodeHostProcLister adapts the node's rich process table to the typed hostproc
// projection the execution domain consumes.
func nodeHostProcLister(ctx context.Context) (map[int]hostproc.Proc, error) {
	procs, err := listProcs(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int]hostproc.Proc, len(procs))
	for pid, p := range procs {
		out[pid] = hostproc.NewProc(p.ppid, p.tty, p.cmd)
	}
	return out, nil
}

// herdrCorePaneEnv is the variable herdr-core sets in every terminal: its address.
const herdrCorePaneEnv = nodeclient.HerdrCorePaneEnv

// herdrAppDoc is the Herdr app's layout document on the core.
const herdrAppDoc = "herdr-app"

const (
	herdrSpaceLabel = "herdr.space"
	herdrTabLabel   = "herdr.tab"
	herdrWhereLabel = "where"
)

// dirSpace prefixes the space of a terminal the Herdr app does not place (started with hc run): its directory.
const dirSpace = "dir:"

// herdrSeenLabel is the turn the app last showed of a terminal; a new one has shown none.
const herdrSeenLabel = "herdr.seen"

// layoutTries bounds one change of the layout document on conflict.
const layoutTries = 4

// hcAppTerminalEnv is the terminal identity the Herdr app gives the shells it opens.
var hcAppTerminalEnv = map[string]string{"TERM": "xterm-256color", "COLORTERM": "truecolor", "TERM_PROGRAM": "ghostty"}

// shellEnv is the node-side name for the moved implementation, used by the
// environment tests and any node caller.
func shellEnv(env []string) map[string]string { return herdr.ShellEnv(env) }

// fromTerminal is the node-side projection with the node's agy presence probe.
func fromTerminal(t herdrcore.Terminal) host.Agent {
	return herdr.FromTerminal(t, agyPresenceSession)
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" && v != "." && v != "/" {
			return v
		}
	}
	return ""
}

// shellProgram reports whether a foreground program's name or path identifies a shell.
func shellProgram(name string) bool { return host.ShellProgram(name) }

// hcShell: a program herdr-core runs as a terminal's shell, including Windows PowerShell names.
func hcShell(name string) bool { return shellProgram(name) || windowsPowerShellProgram(name) }

// isShell reports whether the foreground program is a shell (a login shell's name starts with "-").
func isShell(fg *herdrcore.Foreground) bool {
	return hcShell(fg.Name) || len(fg.Argv) > 0 && hcShell(fg.Argv[0])
}

// nestedHerdr reports whether the foreground is classic herdr's client.
func nestedHerdr(fg *herdrcore.Foreground) bool {
	if fg.Name == "herdr" {
		return true
	}
	return len(fg.Argv) > 0 && filepath.Base(fg.Argv[0]) == "herdr"
}

// stripSpinner drops the glyph a busy TUI puts before its title.
func stripSpinner(title string) string { return host.StripSpinner(title) }
