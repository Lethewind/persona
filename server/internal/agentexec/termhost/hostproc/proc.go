// Package hostproc holds the typed process-table projection the terminal hosts
// share: one process (parent, controlling terminal, command), the parent/child
// tree and the nearest supported agent reached below a wrapper foreground.
//
// The node kernel keeps the platform process scan and its own rich proc value;
// the terminal-host drivers receive a narrow Lister and the typed Proc
// projection, so the execution domain never reaches into internal/node.
//
//persona:layer application
package hostproc

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
)

// Proc is one process: its parent and its controlling terminal ("" when none).
// Fields stay unexported: the projection is a value the tree helpers read, and
// the node adapter builds it through NewProc.
type Proc struct {
	ppid int
	tty  string
	cmd  string
}

// NewProc builds a process projection.
func NewProc(ppid int, tty, cmd string) Proc { return Proc{ppid: ppid, tty: tty, cmd: cmd} }

// PPID is the parent process id.
func (p Proc) PPID() int { return p.ppid }

// TTY is the controlling terminal ("" when none).
func (p Proc) TTY() string { return p.tty }

// Cmd is the process command (argv0 or the resolved command line).
func (p Proc) Cmd() string { return p.cmd }

// Lister reads the process table once. The node injects its platform scan;
// tests inject a fixed table. It is a function so callers can pass a literal
// or an adapter; List also satisfies the interface-style call sites that read
// the table through a List method.
type Lister func(context.Context) (map[int]Proc, error)

// List implements the interface form of Lister.
func (l Lister) List(ctx context.Context) (map[int]Proc, error) { return l(ctx) }

// ListFunc is an alias kept for callers that name the adapter explicitly.
type ListFunc = Lister

// Children is each process's children, in pid order.
func Children(procs map[int]Proc) map[int][]int {
	children := map[int][]int{}
	for pid, p := range procs {
		if p.ppid > 0 && p.ppid != pid {
			children[p.ppid] = append(children[p.ppid], pid)
		}
	}
	for _, c := range children {
		slices.Sort(c)
	}
	return children
}

// FrontBelow names the processes in procs below pid, outermost first: pid's
// only child, that one's only child, and so on to a process with no child. ok
// is false when a process on the way, pid included, has more than one child. A
// cycle (the sole child is already on the walk) stops and reports ok.
func FrontBelow(procs map[int]Proc, pid int) (names []string, ok bool) {
	children := Children(procs)
	for seen := map[int]bool{pid: true}; ; {
		kids := children[pid]
		switch {
		case len(kids) == 0:
			return names, true
		case len(kids) > 1:
			return nil, false
		case seen[kids[0]]:
			return names, true
		}
		pid = kids[0]
		seen[pid] = true
		names = append(names, procs[pid].Cmd())
	}
}

// AgentBelow is the nearest supported agent process below pid, breadth first; 0
// when there is none. It never descends through a nested classic herdr client.
func AgentBelow(procs map[int]Proc, children map[int][]int, pid int) int {
	seen := map[int]bool{pid: true}
	queue := slices.Clone(children[pid])
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if seen[p] {
			continue
		}
		seen[p] = true
		cmd := procs[p].cmd
		if strings.EqualFold(strings.TrimSuffix(filepath.Base(cmd), ".exe"), "herdr") {
			continue
		}
		if host.AgentProgram(cmd) != "" || host.ClaudeVersionName(cmd) {
			return p
		}
		queue = append(queue, children[p]...)
	}
	return 0
}

// ShellRunsCommand reports whether argv is a shell executing a script or -c
// command rather than running as an interactive prompt (for example
// "bash /path/to/wrapper" or "sh -c 'claude ...'").
func ShellRunsCommand(argv []string) bool {
	if len(argv) <= 1 {
		return false
	}
	args := argv[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "" {
			continue
		}
		if arg == "--" || arg == "-" {
			return i+1 < len(args) && args[i+1] != ""
		}
		if arg == "--command" || strings.HasPrefix(arg, "--command=") {
			return true
		}
		if arg == "-o" || arg == "+o" || arg == "-O" || arg == "+O" || arg == "--rcfile" || arg == "--init-file" || arg == "--debug-output" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "--") {
			continue
		}
		if arg[0] == '-' || arg[0] == '+' {
			if arg[0] == '-' {
				flags := arg[1:]
				if strings.ContainsRune(flags, 'c') {
					return true
				}
				if strings.ContainsRune(flags, 's') {
					return false
				}
			}
			continue
		}
		return true
	}
	return false
}
