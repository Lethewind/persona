package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/host"
)

// What Run Agent Here reads in front of a herdr pane on Windows (#9854). herdr 0.9.5 there answers pane.process_info
// with the pane's own shell alone, whatever runs inside it: a Git Bash started from PowerShell, a PowerShell started
// from Git Bash and a ping in front of PowerShell all read as the pane's shell, measured on a real Windows 11 machine.
// The node and herdr run on the same machine, so the node reads the rest from its own process table, as a POSIX
// terminal's foreground group would name it: below the program herdr names, each process that is its parent's only
// child, innermost last. Only Run Agent Here reads it; every other check keeps herdr's answer.

// paneFront is herdr's foreground for pane, names as PaneForeground gives them, followed by the processes of this
// machine below the last one herdr names (frontBelow). When a process on the way has several children it cannot be
// told which is in front, and the answer is empty: the start refuses it as unknown. A program herdr names that this
// machine does not run (it has just exited) leaves herdr's answer as it is.
// herdrPaneFront is herdr's foreground for pane, names as PaneForeground gives
// them, followed by the processes of this machine below the last one herdr
// names (frontBelow). When a process on the way has several children it cannot
// be told which is in front, and the answer is empty: the start refuses it as
// unknown. A program herdr names that this machine does not run (it has just
// exited) leaves herdr's answer as it is. It is a node-side extension of the
// moved classic host (the alias cannot declare methods on classic.Host).
func herdrPaneFront(h *herdrHost, ctx context.Context, pane host.PaneRef) ([]string, error) {
	t, err := h.Target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	procs, err := t.Client().PaneForeground(ctx, t.PaneID())
	if err != nil {
		return nil, herdrPaneError(err)
	}
	names := make([]string, 0, len(procs))
	for _, p := range procs {
		names = append(names, herdrProcessName(p))
	}
	if len(procs) == 0 {
		return names, nil
	}
	lister := h.ProcLister()
	if lister == nil {
		lister = nodeHostProcLister
	}
	table, err := lister(ctx)
	if err != nil {
		return nil, err
	}
	last, ok := translateHerdrPIDChecked(t.Client(), procs[len(procs)-1].PID)
	if !ok {
		return names, nil
	}
	if _, here := table[last]; !here {
		return names, nil
	}
	below, ok := hostproc.FrontBelow(table, last)
	if !ok {
		return nil, nil
	}
	return append(names, below...), nil
}

// windowsPromptShell reports whether a program in front of a Windows herdr pane is a shell Run Agent Here starts an
// Agent at the prompt of: the shared shells and Windows PowerShell, under any of their Windows names (case, a path,
// .exe). herdr's default shell on Windows is powershell.exe, which the shared shellProgram does not know. cmd.exe is
// not one: it reads neither the POSIX command nor the Git Bash handoff.
func windowsPromptShell(name string) bool { return termhost.IsWindowsPromptShell(name) }
