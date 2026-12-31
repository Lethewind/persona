package switchflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// quitRounds is how often a pane is asked with Ctrl+C to come back to its shell.
const quitRounds = 3

// Terminal is the pane one session's agent is replaced in, from the quit on. shells are the programs in front of it and
// dir its directory once the agent has left.
type Terminal struct {
	f         Flow
	id        string
	leg       string
	site      Site
	stillOpen func(leg string) error
	shells    []string
	dir       string
}

// Terminal is site while session id's agent is replaced there. stillOpen is its CLI's answer to what keeps the
// conversation open once the agent quit, asked of leg: the stretch the session leaves (Source.Departure).
func (f Flow) Terminal(id, leg string, site Site, stillOpen func(leg string) error) *Terminal {
	return &Terminal{f: f, id: id, leg: leg, site: site, stillOpen: stillOpen}
}

// Leave has the agent quit, and waits for its shell. before runs ahead of each key and can call it off (nil: nothing
// does). stays says how the agent runs on when it did not quit.
func (t *Terminal) Leave(ctx context.Context, stays string, before func() error) error {
	if quit, err := t.f.terminals.Quit(ctx, t.id, t.site.agent.PaneID, before); err != nil || !quit {
		if errors.Is(err, ErrRestartLater) {
			return err
		}
		return refuse(proto.CodeSwitchNotStopped, "the agent did not quit (%v); it runs %s", err, stays)
	}
	if err := t.AwaitShell(ctx); err != nil {
		t.f.log("session %s: switch: %v", t.id, err)
		return refuse(proto.CodeSwitchFailedStopped, "the agent quit, but its terminal did not come back to a shell prompt: %v", err)
	}
	return nil
}

// AwaitShell waits, once the agent left its pane, until only shells are in front of it and nothing has the conversation
// open any more.
func (t *Terminal) AwaitShell(ctx context.Context) error {
	pane := t.site.agent.PaneID
	h, ok := t.site.host.(host.ForegroundNamer)
	if !ok {
		return fmt.Errorf("%s cannot say what runs in %s", t.site.host.Kind(), pane)
	}
	deadline := time.Now().Add(exitWait)
	for {
		names, err := h.PaneForeground(ctx, t.site.ref)
		switch {
		case err != nil:
		case !onlyShells(names):
			err = fmt.Errorf("%q runs in front of %s", names, pane)
		default:
			if err = t.stillOpen(t.leg); err == nil {
				t.shells, t.dir = names, t.f.terminals.Dir(ctx, pane)
				return nil
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Clear brings the shell back in front of the pane after a start that did not come up there: an agent it left running
// (stopped on a sign-in or another screen of its own) is quit with Ctrl+C, then as AwaitShell.
func (t *Terminal) Clear(ctx context.Context) error {
	if _, ok := t.site.host.(host.ForegroundNamer); !ok {
		return fmt.Errorf("%s cannot say what runs in %s", t.site.host.Kind(), t.site.agent.PaneID)
	}
	for round := 0; round < quitRounds && !t.site.AtShell(ctx); round++ {
		_ = t.site.host.SendKeys(ctx, t.site.ref, "ctrl+c")
		time.Sleep(200 * time.Millisecond)
		_ = t.site.host.SendKeys(ctx, t.site.ref, "ctrl+c")
		for deadline := time.Now().Add(t.f.quitWait); time.Now().Before(deadline) && ctx.Err() == nil && !t.site.AtShell(ctx); {
			time.Sleep(250 * time.Millisecond)
		}
	}
	t.f.terminals.Refresh(ctx)
	return t.AwaitShell(ctx)
}

// Starting is the context of a start in this pane for the conversation in cwd: the pane adopted with its shells, cd
// first when the shell is elsewhere (--resume finds the conversation by its folder), and startWait to come up in.
func (t *Terminal) Starting(ctx context.Context, cwd string) (context.Context, context.CancelFunc) {
	ctx = t.f.terminals.StartAt(ctx, t.site, t.shells)
	if t.dir == "" || filepath.Clean(t.dir) != filepath.Clean(cwd) {
		ctx = withCdFirst(ctx)
	}
	return context.WithTimeout(ctx, startWait)
}

// CarryTodo hands the to-do the agent works on to whatever starts in its pane next, best effort: the pane's
// persona_todo_ref written as its persona_from, as a dispatcher marks a child Agent (docs/assistant/todos.md "Following
// spawned Agents"), so the new session joins the same to-do.
func (t *Terminal) CarryTodo(ctx context.Context) {
	todo := t.site.agent.Tokens["persona_todo_ref"]
	if todo == "" {
		return
	}
	if r, ok := t.site.host.(host.MetadataReporter); ok {
		if err := r.ReportMetadata(ctx, t.site.ref, "persona", map[string]*string{"persona_from": &todo}); err != nil {
			t.f.log("pane %s: could not hand its to-do on: %v", t.site.agent.PaneID, err)
		}
	}
}

// AtShell: only shells run in front of the pane, as its host says (false when it cannot say).
func (s Site) AtShell(ctx context.Context) bool {
	h, ok := s.host.(host.ForegroundNamer)
	if !ok {
		return false
	}
	names, err := h.PaneForeground(ctx, s.ref)
	return err == nil && onlyShells(names)
}

func onlyShells(names []string) bool {
	for _, name := range names {
		if !host.ShellProgram(name) {
			return false
		}
	}
	return len(names) > 0
}
