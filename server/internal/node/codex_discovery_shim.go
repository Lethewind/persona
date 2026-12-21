package node

import (
	"maps"
	"os"
	"runtime"
	"slices"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
)

// The Codex process argv/environment classification core lives in
// agentexec/codex/codexdiscovery (node-free). This file keeps the connection-scoped
// codexProcess shape (its unexported fields are read across the takeover/registry
// call sites), the user-process table walk and the historical node identifiers as
// thin wrappers (#33387, Wave 4 Track 4-Codex).

const (
	tmuxPaneEnv           = "TMUX_PANE"
	orcaTerminalHandleEnv = "ORCA_TERMINAL_HANDLE"
)

type codexProcess struct {
	pid            int
	home, endpoint string
	pane           string
	// herdrSession is the herdr session pane is in ("" the default server; herdr.EnvSession): the registry writes the
	// pane as the herdr host does (node herdrPaneIn).
	herdrSession string
	// desktop is true for the Codex desktop App GUI process or its bundled stdio app-server, not for CLI or unrelated
	// app-server processes.
	desktop    bool
	tmuxPane   string // TMUX_PANE (e.g. "%11")
	tmuxSocket string // tmux server socket extracted from TMUX ("" for the default server)
	herdrCore  string // HC_TERMINAL_ID
	ternPane   string // TERN_PANE
	orcaHandle string // ORCA_TERMINAL_HANDLE
	orcaPane   string // ORCA_PANE_KEY / ORCA_AGENT_PANE
}

func (p codexProcess) hasTakeoverTerminal() bool {
	return p.pane != "" || p.tmuxPane != "" || p.herdrCore != "" || p.ternPane != "" || p.orcaHandle != "" || p.orcaPane != ""
}

func mapCodexDiscoveryProcess(p codexdiscovery.Process) codexProcess {
	return codexProcess{
		pid:          p.PID,
		home:         p.Home,
		endpoint:     p.Endpoint,
		pane:         p.Pane,
		herdrSession: p.HerdrSession,
		desktop:      p.Desktop,
		tmuxPane:     p.TmuxPane,
		tmuxSocket:   p.TmuxSocket,
		herdrCore:    p.HerdrCore,
		ternPane:     p.TernPane,
		orcaHandle:   p.OrcaHandle,
		orcaPane:     p.OrcaPane,
	}
}

func codexProcessArgs(pid int, args []string, env string) (codexProcess, bool) {
	p, ok := codexdiscovery.ParseArgs(pid, args, env)
	return mapCodexDiscoveryProcess(p), ok
}

func codexDesktopAppGUI(exe string) bool { return codexdiscovery.DesktopAppGUI(exe) }

func isRegularFile(path string) bool { return codexdiscovery.IsRegularFile(path) }

func scanCodexProcesses() []codexProcess {
	out, _ := scanCodexProcessesChecked()
	return out
}

// scanCodexProcessesChecked is scanCodexProcesses, and whether the processes could be listed and read: a resume
// (codex_resume.go) must not take "could not tell" for "no Codex holds it". Windows reads its process table
// (scanCodexProcessesOS).
func scanCodexProcessesChecked() ([]codexProcess, bool) {
	if runtime.GOOS == "windows" {
		return scanCodexProcessesOS()
	}
	var out []codexProcess
	ok := true
	// The shared walk of this user's processes (userProcesses: /proc, or macOS's process table), which the Claude scan
	// took moments ago in steady state (runCodex).
	if procs, complete, listed := userProcessArgv(false); listed {
		ok = complete
		for _, pid := range slices.Sorted(maps.Keys(procs)) {
			args := procs[pid]
			// Read no environments of unrelated processes.
			if _, ok := codexProcessArgs(pid, args, ""); !ok {
				continue
			}
			env, err := readProcEnviron(pid)
			if err != nil {
				if !os.IsNotExist(err) { // exited since the walk is fine; unreadable is not
					ok = false
				}
				continue
			}
			if p, ok := codexProcessArgs(pid, args, env); ok {
				out = append(out, p)
			}
		}
		return out, ok
	}
	return scanCodexProcessesPS()
}

// scanCodexProcessesPS is the scan from `ps -E`, which prints every process of the user with its environment: what
// macOS runs when its process table cannot be listed in-process (userProcessArgv).
func scanCodexProcessesPS() ([]codexProcess, bool) {
	ps, ok := codexdiscovery.ScanPS()
	out := make([]codexProcess, 0, len(ps))
	for _, p := range ps {
		out = append(out, mapCodexDiscoveryProcess(p))
	}
	return out, ok
}
