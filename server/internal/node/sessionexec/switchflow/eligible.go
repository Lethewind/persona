package switchflow

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Held is what has a session, as this computer knows it, the zero Held nothing but its terminal. Whether that keeps a
// switch out is keeps' to say.
type Held struct{ by int }

// What can have a session, any of them at once (NewHeld).
const (
	HeldByAssistant = 1 << iota // an assistant's conversation
	HeldByGuest
	HeldByVisitor
	HeldByAppServer // a Codex thread an app-server or another program runs
	HeldAsCodex     // a Codex thread, wherever it runs
	HeldAsTraex
	HeldByRuntime
	HeldUnread // an agent in a terminal whose conversation nothing here reads
)

// NewHeld is a session that all of by have, joined with |.
func NewHeld(by int) Held { return Held{by} }

func (h Held) any(of int) bool { return h.by&of != 0 }

const guestKeeps = "a guest conversation cannot switch launchers or models"

// keeps says why a session so held does not switch, "" when it may. across: to another CLI, for which every CLI that can
// be left passes; else only one that changes launchers itself.
func (h Held) keeps(across bool) string {
	switch {
	case h.any(HeldByAssistant):
		return "an assistant conversation switches in its own chip"
	case h.any(HeldByGuest):
		return guestKeeps
	case !across && h.any(HeldByAppServer|HeldAsCodex|HeldAsTraex):
		return "this is a Codex session"
	case across && h.any(HeldByAppServer|HeldAsTraex):
		return "this Codex session runs outside a terminal Persona drives"
	case h.any(HeldByRuntime):
		return "a runtime runs this session"
	case h.any(HeldUnread):
		return "another agent runs in this terminal"
	}
	return ""
}

// Site is the pane session id's agent runs in, refused with unsupported when it is not one the agent can be replaced in:
// what has the session keeps it, no switch leaves its CLI (across: to another one), or its terminal cannot say what runs
// in front.
func (f Flow) Site(ctx context.Context, id string, across bool, unsupported func(string) error) (Site, error) {
	if why := f.sessions.Held(id).keeps(across); why != "" {
		return Site{}, unsupported(why)
	}
	site, err := f.sessions.Site(ctx, id)
	if err != nil {
		if coded := (*rpc.Error)(nil); errors.As(err, &coded) {
			return Site{}, err
		}
		return Site{}, unsupported(err.Error())
	}
	if cli := f.sessions.CLI(site.agent.Agent); cli.relaunch == nil && (!across || cli.source == nil) {
		return Site{}, unsupported(site.agent.Agent + " runs in this terminal")
	}
	if _, ok := site.host.(host.ForegroundNamer); !ok {
		return Site{}, unsupported(site.host.Kind() + " cannot say what runs in the agent's terminal")
	}
	return site, nil
}

// unfitNow says why session id does not switch at once (switch_now), "" when it does: only an agent that changes
// launchers itself, running in one of Persona's terminals.
func (f Flow) unfitNow(id string) string {
	if f.sessions.Held(id).any(HeldByAppServer) {
		return "session " + id + " is a Codex session outside Persona's terminals: it keeps its launcher"
	}
	a, live := f.panes.View().AgentOK(id)
	if !live {
		return "session " + id + " is not running in one of Persona's terminals: there is no agent to switch"
	}
	if f.sessions.CLI(a.Agent).relaunch == nil {
		return "session " + id + " runs " + a.Agent + ", not " + f.sessions.CLI("").title + ": it keeps its launcher"
	}
	return ""
}
