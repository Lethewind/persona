package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/host"
)

// codexExitStallWait is how long a Codex start whose marker is gone may show only a static shell in front before the
// start is judged dead. The generic claudeGoneWait stays short because that path has usually already named the agent;
// a fresh Codex start on a heavily loaded machine can spend tens of seconds in Persona's own zsh/personad launch chain
// after the marker file was consumed and before the native Codex process appears (#21297). An own start wrapper in
// the foreground argv and pane-content progress renew the window regardless of this value. It is a var so tests can
// shrink it; the overall codexStartWait still bounds the whole start.
var codexExitStallWait = 45 * time.Second

// A consumed start file proves the command reached the shell. Allow time for
// the shell to hand the terminal to the child and for wrappers to launch it.
type paneStartExit struct {
	file string

	// since is the first sample at which a plain shell (not Persona's own start wrapper) was in front with a static
	// pane and the marker gone; any other state resets it.
	since time.Time
	// lastScreen/haveScreen detect pane-content progress, which renews since.
	lastScreen string
	haveScreen bool
}

func (p *paneStartExit) reset() {
	p.since = time.Time{}
	p.lastScreen = ""
	p.haveScreen = false
}

// check reports the engine as exited only after a plain shell has stayed in front, on an unchanged pane, for the
// engine's stall window with the start marker gone. Persona's own launch wrapper counts as "still starting" even
// though its process name is zsh (#21297). screen is the pane text the caller already read; when empty check reads
// the pane itself for the final diagnostic.
func (p *paneStartExit) check(ctx context.Context, n *Node, pane, engine, screen string) error {
	if p == nil || p.file == "" {
		return nil
	}
	if _, err := os.Stat(p.file); !errors.Is(err, fs.ErrNotExist) {
		p.reset() // the marker still exists (or its state is uncertain): the start has not consumed it yet
		return nil
	}
	front := n.startForegroundState(ctx, pane)
	if !front.allShell || front.ownWrapper {
		// A non-shell process (personad, node, codex…) is launching, or the shell in front is our own start wrapper.
		p.reset()
		return nil
	}
	if screen != "" {
		if p.haveScreen && screen != p.lastScreen {
			p.reset() // the pane is still drawing: that is progress, not an exit
		}
		p.lastScreen = screen
		p.haveScreen = true
	}
	wait := claudeGoneWait
	if engine == "Codex" {
		wait = codexExitStallWait
	}
	if p.since.IsZero() {
		p.since = time.Now()
	}
	if time.Since(p.since) < wait {
		return nil
	}
	if strings.TrimSpace(screen) == "" {
		screen, _ = n.readPane(ctx, pane, "recent-unwrapped", 20)
	}
	return fmt.Errorf("%s exited during startup\n%s", engine, strings.TrimSpace(lastLines(screen, 8)))
}

// foregroundState is what paneStartExit needs to tell "back at an idle shell" from "our own slow launch chain".
type foregroundState struct {
	// allShell is true when every foreground program is a shell (the historical shellInFront meaning).
	allShell bool
	// ownWrapper is true when a foreground process's argv is Persona's own agent-start wrapper.
	ownWrapper bool
}

// foregroundArgvNamer is a host that reports foreground process argument vectors, not only argv0 names.
type foregroundArgvNamer interface {
	PaneForegroundArgv(ctx context.Context, pane host.PaneRef) ([][]string, error)
}

// startForegroundState classifies the pane's foreground for exit detection. A lookup that fails or names no process
// yields allShell=false, matching shellInFront's conservative "do not declare an exit" default.
func (n *Node) startForegroundState(ctx context.Context, pane string) foregroundState {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return foregroundState{}
	}
	if av, ok := h.(foregroundArgvNamer); ok {
		argvs, err := av.PaneForegroundArgv(ctx, ref)
		if err != nil || len(argvs) == 0 {
			return foregroundState{}
		}
		st := foregroundState{allShell: true}
		for _, argv := range argvs {
			if len(argv) == 0 || !shellProgram(argv[0]) || hostproc.ShellRunsCommand(argv) {
				st.allShell = false
			}
			if termhost.OwnStartWrapperArgv(argv) {
				st.ownWrapper = true
			}
		}
		return st
	}
	if fn, ok := h.(host.ForegroundNamer); ok {
		names, err := fn.PaneForeground(ctx, ref)
		if err != nil || len(names) == 0 {
			return foregroundState{}
		}
		all := true
		for _, name := range names {
			if !shellProgram(name) {
				all = false
			}
		}
		return foregroundState{allShell: all}
	}
	return foregroundState{}
}

func startupErrorLine(text string, prefixes ...string) string {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "│┃╎•✖×⎿"))
		for _, prefix := range prefixes {
			if strings.HasPrefix(line, prefix) {
				return strings.TrimSpace(strings.TrimRight(line, "│┃╎ "))
			}
		}
	}
	return ""
}

func (n *Node) codexStartupFailure(ctx context.Context, pane, text string, exit []*paneStartExit) error {
	if i := strings.LastIndex(text, codexStartError); i >= 0 {
		reason, _, _ := strings.Cut(text[i:], "\n")
		return errors.New(strings.TrimSpace(reason))
	}
	if reason := startupErrorLine(text, "Error: Failed to resume session", "Failed to resume session"); reason != "" {
		return errors.New(reason)
	}
	if len(exit) > 0 {
		return exit[0].check(ctx, n, pane, "Codex", text)
	}
	return nil
}
