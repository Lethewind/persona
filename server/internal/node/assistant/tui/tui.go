package tui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

// AssistantTUI runs the bridge; it returns the process's exit status. matchDialog answers the start-up dialogs the
// node owns; the process entry supplies the shared table (the bridge is a separate process).
func AssistantTUI(matchDialog StartDialogMatcher, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	in := bufio.NewReaderSize(stdin, 1<<20)
	first, err := in.ReadBytes('\n')
	var spec Spec
	if err == nil {
		err = json.Unmarshal(first, &spec)
	}
	if err == nil && (spec.Session == "" || len(spec.Print) == 0) {
		err = errors.New("no session or print-mode command")
	}
	if err != nil {
		fmt.Fprintf(stderr, "assistant-tui: bad spec: %v\n", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	lines := make(chan []byte, 64)
	go func() {
		defer close(lines)
		for {
			l, err := in.ReadBytes('\n')
			if len(strings.TrimSpace(string(l))) > 0 {
				lines <- l
			}
			if err != nil {
				return
			}
		}
	}()
	b := &bridge{spec: spec, out: tuisubmit.NewStream(stdout), stderr: stderr, matchDialog: matchDialog}
	return b.run(ctx, lines, stdout)
}

// fallback runs the print-mode command in place of the interactive one that did not start, after saying so: the
// messages written meanwhile (pending) go to it first, then the rest of stdin. Its output is the bridge's.
func (b *bridge) fallback(ctx context.Context, reason string, pending [][]byte, lines <-chan []byte, stdout io.Writer) int {
	fmt.Fprintf(b.stderr, "assistant-tui: interactive Claude Code did not start: %s; running claude -p instead\n", reason)
	cmd := exec.Command(b.spec.Print[0], b.spec.Print[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = b.spec.Cwd, stdout, b.stderr
	// The environment claude -p gets from the node, which sets Env: with none, exec adds PWD=Dir, the folder as the
	// node wrote it, and Claude Code took a symlinked home's other spelling for a second working directory.
	cmd.Env = os.Environ()
	w, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil { // no notice: the node sees a process that printed nothing and exited, a failed start
		fmt.Fprintf(b.stderr, "assistant-tui: start claude -p: %v\n", err)
		return 1
	}
	// Said once claude -p runs; the node does not take it for a start (FallbackLine): claude -p's own lines are.
	b.out.Emit(map[string]any{"type": "system", "subtype": FallbackSubtype, "reason": reason})
	submitter := b.submitter()
	submitter.GiveUp(b.replayInputs) // claude -p takes the newer messages now
	go submitter.ForwardFallback(ctx, w, pending, lines)
	err = cmd.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if err != nil {
		return 1
	}
	return 0
}

// startTimeout bounds an interactive start: the shell, Claude Code and its input box.
var startTimeout = 2 * time.Minute
