package focusbox

import (
	"strconv"

	"github.com/nwverse/persona/server/internal/agentexec/codex/focusbox/outboxwire"
)

type Command = outboxwire.Command
type View = outboxwire.View
type Entry = outboxwire.Entry

// History is joined separately, only after an owner and a native input match.
func (s Store) Control(t Target, c Command, manual func(Box, string, string) error) (View, error) {
	b, e := s.Read()
	if e != nil || b.Target != t {
		return View{}, ErrConflict
	}
	if c.Action != "status" && strconv.FormatUint(b.Revision, 10) != c.Revision {
		return View{}, ErrConflict
	}
	switch c.Action {
	case "status":
	case "enable", "disable":
		e = s.with(nil, func(current *Box, save func() error) error {
			if current.Target != t || current.Revision != b.Revision {
				return ErrConflict
			}
			if c.Action == "disable" {
				for _, m := range current.Rows {
					if m.State != Cancelled && m.State != Consumed {
						return ErrBlocked
					}
				}
			}
			current.Disabled = c.Action == "disable"
			return save()
		})
	case "hold":
		_, e = s.hold(t, string(c.ID), c.Text, &b)
	case "cancel":
		_, e = s.act(string(c.ID), c.Action, nil, &b)
	case "release-once", "check":
		if b.Disabled || manual == nil {
			return View{}, ErrBlocked
		}
		e = manual(b, string(c.ID), c.Action)
	default:
		return View{}, ErrBlocked
	}
	if e != nil {
		return View{}, e
	}
	if c.Action != "status" {
		b, e = s.Read()
		if e != nil || b.Target != t {
			return View{}, ErrConflict
		}
	}
	v := View{Full: b.Full(), Archived: len(b.Retired), Session: t.Session, Enabled: !b.Disabled, Revision: strconv.FormatUint(b.Revision, 10), Rows: []Entry{}}
	for _, m := range b.Rows {
		v.Rows = append(v.Rows, Entry{ID: m.ID, State: m.State})
	}
	return v, nil
}
func (s Store) Manual(b Box, id, action string, tx Transport) (string, error) {
	return s.act(id, action, tx, &b)
}

// Confirm only a native history match against the same sealed snapshot.
// A concurrent control action wins. Never retry a submission here.
func (s Store) Confirm(b Box, id string) error {
	return s.with(nil, func(current *Box, save func() error) error {
		if current.Target != b.Target || current.Revision != b.Revision || current.Disabled {
			return ErrConflict
		}
		for i := range current.Rows {
			m := &current.Rows[i]
			if string(m.ID) == id && (m.State == Unknown || m.State == Queued) {
				m.State = Consumed
				m.Text = ""
				return save()
			}
		}
		return ErrBlocked
	})
}
