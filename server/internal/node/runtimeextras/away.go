package runtimeextras

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RejoinWindow is how long a runtime that is not connected counts as coming back after the runtime socket opened (the
// node process that serves it just started: an update, a deploy), and a built-in companion the node relaunches after
// its connection left. Those are back within seconds: the runtime SDK dials again every second while the socket is
// there, and the node relaunches a built-in companion at once after a planned restart and within a second or two after
// a crash. A minute leaves room for a slow start on a machine that is restarting everything at once; a runtime still
// away after it is not restarting (#35543). A runtime the user runs and quits (DSH, Paseo) is not coming back: nothing
// brings it back, so it is away at once.
const RejoinWindow = time.Minute

// Rejoins tells a runtime that is coming back to this computer's Persona from one that is away: it knows when the
// runtime socket opened and when a connection of each runtime the node brings back (Left) last left, by the runtime's
// id and by its name. A nil Rejoins knows neither, so it never says a runtime is coming back.
type Rejoins struct {
	mu     sync.Mutex
	opened time.Time
	left   map[string]time.Time
}

// NewRejoins is the Rejoins of a runtime socket that opened at opened.
func NewRejoins(opened time.Time) *Rejoins {
	return &Rejoins{opened: opened, left: map[string]time.Time{}}
}

// Left records that a connection of a runtime the node brings back (a built-in companion it relaunches), known by each
// of names (its id, its name; empty ones are skipped), left at at. Never for a runtime the user runs: nothing here
// brings it back. What left RejoinWindow or more before at is forgotten, so only the runtimes that left lately are kept.
func (r *Rejoins) Left(at time.Time, names ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, t := range r.left {
		if at.Sub(t) >= RejoinWindow {
			delete(r.left, name)
		}
	}
	for _, name := range names {
		if name != "" {
			r.left[name] = at
		}
	}
}

// Coming reports whether a runtime known by name (its id or its name; "" for one the node cannot name) that is not
// connected at now is coming back: the runtime socket opened, or that runtime left (Left), less than RejoinWindow
// before now.
func (r *Rejoins) Coming(name string, now time.Time) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Sub(r.opened) < RejoinWindow {
		return true
	}
	t, ok := r.left[name]
	return ok && now.Sub(t) < RejoinWindow
}

// Away is the refusal of a call about a session whose runtime is not connected to this computer's Persona, in l:
// nothing was sent, and the hub may let the app send it again. name is the runtime's (Antigravity, Paseo…); a blank
// one, a runtime the node cannot name, is worded as the app the session runs in, never with a stand-in word. coming
// (Rejoins.Coming) says it is restarting and to try again in a few seconds; otherwise the words say it is not running
// or its Persona plugin is not set up. The code and the data stay what the apps read: runtime_away, delivered none.
func Away(l i18n.Lang, name string, coming bool) error {
	var text string
	switch name = strings.TrimSpace(name); {
	case name == "" && coming:
		text = i18n.T(l, "rpc-errors.runtime_away_restarting_unnamed")
	case name == "":
		text = i18n.T(l, "rpc-errors.runtime_away_unnamed")
	case coming:
		text = i18n.T(l, "rpc-errors.runtime_away_restarting", i18n.Args{"app": name})
	default:
		text = i18n.T(l, "rpc-errors.runtime_away", i18n.Args{"app": name})
	}
	return &rpc.Error{Code: "runtime_away", Message: text, Data: json.RawMessage(`{"delivered":"none"}`)}
}

// AwayRow is a row of a runtime that left as the node keeps listing it: not running, without the work the runtime
// said it ran (queued messages, the agents it created) or a takeover it had under way (starting, or failed: the
// conversation is the transcript's, #8130), and with none of its controls but reading and sending (a message is
// refused as away, which says why); a child that waited for the user is under its creator again.
func AwayRow(s proto.Session) proto.Session {
	s.Status, s.Queued, s.Background = proto.StatusOffline, nil, nil
	if s.Hierarchy != nil && len(s.Hierarchy.QueuedUnconfirmed) > 0 {
		h := *s.Hierarchy
		h.QueuedUnconfirmed = nil
		s.Hierarchy = &h
	}
	s.Starting, s.StartError = false, ""
	if p := s.AskingParentSessionID(); p != "" {
		s.SetAskingParentSessionID("")
		s.IsSubagent, s.ParentSessionID = true, p
	}
	if c := s.Capabilities; c != nil {
		cp := *c
		cp.SupervisionPolicy = false
		cp.Fork = false
		cp.Interrupt, cp.Close, cp.Rename, cp.Modes, cp.Model = false, proto.CanModes(false), proto.CanModes(false), proto.CanModes(false), proto.CanModes(false)
		cp.Rewind, cp.RewindCode = proto.CanModes(false), proto.CanModes(false)
		cp.EditInPlace = false
		cp.QueueEdit, cp.QueueSendNow = cp.Close, cp.Close
		s.Capabilities = &cp
	}
	return s
}
