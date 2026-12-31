package sessioncache

import (
	"encoding/json"
	"encoding/json/jsontext"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// FleetList is a computer's list of sessions as its manager told it, which the manager's patches apply to. The strings are the
// decoder's own, shared with the broadcast cache when possible. The zero FleetList knows no list. The hub's
// Machine.fleetListMu guards it.
type FleetList struct {
	pages   fleetSessionPages
	epoch   *byte    // the handshake it was told on
	raws    []string // in order, from proto.SessionListDecoder
	order   []wireids.SessionID
	muted   []string
	spaces  []assistantwire.FleetSpace
	told    []wireids.TodoID
	patches int
	asked   bool
}

// DecodeFleetList reads a FleetSessions as a manager sent it: with its rows still as they came, or decoded with it (rows nil)
// when they cannot be told apart.
func DecodeFleetList(params []byte) (p assistantwire.FleetSessions, rows []jsontext.Value, err error) {
	rest, rows, scanned := proto.ScanSessionList(params)
	if !scanned || !proto.DecodeChangedSessions {
		err = json.Unmarshal(params, &p)
		return p, nil, err
	}
	err = json.Unmarshal(rest, &p)
	return p, rows, err
}

// PublishList applies a whole list, received directly, in pages, or reconstructed from a patch.
type PublishList func(assistantwire.FleetSessions, []jsontext.Value, []wireids.SessionID, int) bool

// PublishPatch requires exact row boundaries and order for a reconstructed list.
func (b *FleetList) PublishPatch(epoch *byte, patch assistantwire.FleetSessionsPatch, limit int, publish PublishList) bool {
	full, order, patches := b.Apply(epoch, patch, limit-assistantwire.FleetSessionsEnvelopeBytes)
	if full == nil {
		return false
	}
	p, rows, err := DecodeFleetList(full)
	return err == nil && rows != nil && publish(p, rows, order, patches)
}

// DecodeRows completes a whole or rebuilt snapshot before publication. Only patches
// have an expected order, which must match every decoded row identity.
func DecodeRows(decoder *proto.SessionListDecoder, p *assistantwire.FleetSessions, rows []jsontext.Value, order []wireids.SessionID) ([]string, bool) {
	var raws []string
	if rows != nil {
		var err error
		p.Sessions, raws, err = decoder.Decode(rows)
		if err != nil {
			return nil, false
		}
	}
	return raws, order == nil || InOrder(p.Sessions, order)
}

// InOrder reports whether list is the sessions of order, in that order: a patch's expected order validates each row's identity.
func InOrder(list []proto.Session, order []wireids.SessionID) bool {
	return slices.EqualFunc(list, order, func(row proto.Session, id wireids.SessionID) bool { return row.SessionID == string(id) })
}

// Unknown forgets the rows: no patch can apply across an unreadable whole list.
func (b *FleetList) Unknown() {
	b.pages.discard()
	b.raws = nil
}

// Asked reports whether the whole list was asked for on handshake epoch, and has not come.
func (b *FleetList) Asked(epoch *byte) bool { return b.epoch == epoch && b.asked }

// Lost is b after a patch on handshake epoch that did not apply; asked: the whole list was asked for.
func (b *FleetList) Lost(epoch *byte, asked bool) {
	b.pages.discard()
	*b = FleetList{epoch: epoch, asked: asked, pages: b.pages}
}

// Take keeps list p, told on handshake epoch, whose rows are raws (nil: unknown), after patches patches.
func (b *FleetList) Take(epoch *byte, p assistantwire.FleetSessions, raws []string, patches int) {
	order := b.order
	b.pages.discard()
	*b = FleetList{epoch: epoch, pages: b.pages}
	if raws == nil || p.Incomplete || len(raws) != len(p.Sessions) {
		return
	}
	order = order[:0]
	for i := range raws {
		order = append(order, wireids.SessionID(p.Sessions[i].SessionID))
	}
	clear(order[len(order):cap(order)])
	b.raws, b.order, b.muted, b.spaces, b.told, b.patches = raws, order, p.Muted, p.Spaces, p.TodosTold, patches
}

// follows reports whether p, told on handshake epoch, is the next patch of b.
func (b *FleetList) follows(epoch *byte, p assistantwire.FleetSessionsPatch) bool {
	return b.epoch == epoch && b.raws != nil && p.Base != nil && *p.Base == b.patches && p.Rows != nil
}

// Retold takes the next patch when it says only which to-dos may be named, and reports whether it did. No list is taken for it: by
// now the hub may know more of the rows than the list it was told, as of a computer that went away.
func (b *FleetList) Retold(epoch *byte, p assistantwire.FleetSessionsPatch) bool {
	if p.TodosTold == nil || len(p.Rows) > 0 || p.Order != nil || p.Muted != nil || p.Spaces != nil || !b.follows(epoch, p) {
		return false
	}
	b.pages.discard()
	b.told, b.patches = *p.TodosTold, b.patches+1
	return true
}

// Apply rebuilds the manager's whole list, in FleetSessions field order and with the original row bytes, with the order of its
// rows and how many patches it is after. It leaves b untouched, so a malformed patch cannot change what the apps see; nil for
// one that does not apply, as one told on another handshake.
func (b *FleetList) Apply(epoch *byte, p assistantwire.FleetSessionsPatch, limit int) (full []byte, order []wireids.SessionID, patches int) {
	if !b.follows(epoch, p) {
		return nil, nil, 0
	}
	rows := make(map[wireids.SessionID]string, len(b.order))
	for i, id := range b.order {
		if _, twice := rows[id]; twice || id == "" {
			return nil, nil, 0
		}
		rows[id] = b.raws[i]
	}
	order = b.order
	if p.Order != nil {
		order = *p.Order
	}
	muted, spaces, told := b.muted, b.spaces, b.told
	if p.Muted != nil {
		muted = *p.Muted
	}
	if p.Spaces != nil {
		spaces = *p.Spaces
	}
	if p.TodosTold != nil {
		told = *p.TodosTold
	}
	machine, _ := json.Marshal(p.MachineID)
	const head, sessions = `{"machine_id":`, `,"sessions":[`
	tail := []byte{']'}
	if len(muted) > 0 {
		raw, _ := json.Marshal(muted)
		tail = append(append(tail, `,"muted":`...), raw...)
	}
	if len(spaces) > 0 {
		raw, _ := json.Marshal(spaces)
		tail = append(append(tail, `,"spaces":`...), raw...)
	}
	if len(told) > 0 {
		raw, _ := json.Marshal(told)
		tail = append(append(tail, `,"todos_told":`...), raw...)
	}
	tail = append(tail, '}')
	size := len(head) + len(machine) + len(sessions) + len(tail) + max(0, len(order)-1)
	seen := make(map[wireids.SessionID]bool, len(order))
	used := 0
	for _, id := range order {
		if id == "" || seen[id] {
			return nil, nil, 0
		}
		seen[id] = true
		if row, ok := p.Rows[id]; ok {
			size += len(row)
			used++
		} else if row, ok := rows[id]; ok {
			size += len(row)
		} else {
			return nil, nil, 0
		}
	}
	if used != len(p.Rows) || size > limit {
		return nil, nil, 0
	}
	full = append(make([]byte, 0, size), head...)
	full = append(full, machine...)
	full = append(full, sessions...)
	for i, id := range order {
		if i > 0 {
			full = append(full, ',')
		}
		if row, ok := p.Rows[id]; ok {
			full = append(full, row...)
		} else {
			full = append(full, rows[id]...)
		}
	}
	return append(full, tail...), slices.Clone(order), b.patches + 1
}
