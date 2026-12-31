package devices

import (
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SessionDelta describes which sessions changed between consecutive snapshots of a machine's list.
// When IsFull is true, consumers must treat the entire session list as dirty.
type SessionDelta struct {
	revision     uint64
	full         bool
	changed      map[string]struct{}
	removed      map[string]struct{}
	orderChanged bool
}

// NewFullSessionDelta returns a full-refresh SessionDelta at revision rev.
func NewFullSessionDelta(rev uint64) SessionDelta {
	return SessionDelta{revision: rev, full: true}
}

// NewPatchSessionDelta returns an incremental SessionDelta for a single patch step.
func NewPatchSessionDelta(rev uint64, changed, removed map[string]struct{}, orderChanged bool) SessionDelta {
	return SessionDelta{revision: rev, changed: changed, removed: removed, orderChanged: orderChanged}
}

// Revision returns the machine deltaRevision associated with this delta.
func (d SessionDelta) Revision() uint64 { return d.revision }

// IsFull reports whether consumers must treat the entire session list as dirty.
func (d SessionDelta) IsFull() bool { return d.full }

// Changed returns the set of session IDs added or modified in this delta.
func (d SessionDelta) Changed() map[string]struct{} { return d.changed }

// Removed returns the set of session IDs removed in this delta.
func (d SessionDelta) Removed() map[string]struct{} { return d.removed }

// OrderChanged reports whether the session list ordering changed.
func (d SessionDelta) OrderChanged() bool { return d.orderChanged }

// WithChanged returns a copy of d with id marked changed, never mutating a shared map.
func (d SessionDelta) WithChanged(id string) SessionDelta {
	if id == "" || d.full {
		return d
	}
	next := maps.Clone(d.changed)
	if next == nil {
		next = make(map[string]struct{}, 4)
	}
	next[id] = struct{}{}
	d.changed = next
	return d
}

// AsFull returns a full-refresh delta preserving d's revision.
func (d SessionDelta) AsFull() SessionDelta {
	return SessionDelta{revision: d.revision, full: true}
}

// listBase is what a node's sessions.patch applies to (nodeproto.SessionListPatch, #18637): the rows of the last list
// the node wrote, as it wrote them, by id and in order, and the patches applied since that list came whole. A patch
// rebuilds the whole list, which onEvent then takes as the node's sessions.changed: the hub, the assistant and the
// apps get whole lists as before. The zero value knows no list.
type listBase struct {
	mu       sync.Mutex
	ids      []string
	raws     []string // raws[i] is ids[i]'s row: the decoder's own strings (proto.SessionListDecoder)
	sessions []proto.Session
	patches  int
	known    bool
	asked    bool // a sessions.resync went and no whole list came since: patches meanwhile are dropped unasked
	asks     int  // counts requests, so a retry knows whether its own is still the one outstanding
}

// listResyncRetry is how long a sessions.resync may go unanswered before it is written again: the note can be lost on
// its way (notes.go), and nothing else would ask while asked holds.
const listResyncRetry = 30 * time.Second

// take makes list, decoded from raws in order, the base; patched: it was rebuilt from the base by a patch.
func (b *listBase) take(list []proto.Session, raws []string, patched bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if raws == nil || len(raws) != len(list) { // a list json.Unmarshal decoded whole: no rows to patch
		b.known, b.ids, b.raws, b.sessions = false, b.ids[:0], nil, nil
		return
	}
	b.ids = b.ids[:0]
	for i := range list {
		b.ids = append(b.ids, list[i].SessionID)
	}
	// A copy, as list's keeper changes its rows in place. It reuses the base's array, which apply never hands out.
	clear(b.sessions) // lets go of the rows no longer listed
	b.raws, b.sessions, b.known = raws, append(b.sessions[:0], list...), true
	if patched {
		b.patches++
		return
	}
	b.patches, b.asked = 0, false
}

// forget: the last list did not decode; no patch applies until a whole list comes.
func (b *listBase) forget() {
	b.mu.Lock()
	b.known, b.sessions = false, nil
	b.mu.Unlock()
}

// lost: a list was dropped unread. It may have been the answer to a sessions.resync, so the next patch asks again.
func (b *listBase) lost() {
	b.mu.Lock()
	b.known, b.sessions, b.asked = false, nil, false
	b.mu.Unlock()
}

// attached: a request made on an earlier connection gets no answer on this one.
func (b *listBase) attached() {
	b.mu.Lock()
	b.asked = false
	b.mu.Unlock()
}

// apply rebuilds the whole list's sessions.changed params from a sessions.patch, and when every patched row decodes
// cleanly returns the assembled decoded sessions, row strings, and the exact SessionDelta so downstream consumers can
// avoid re-processing unchanged rows.
// nil full when the patch does not apply: no base, a base it did not count, a row it does not have, an id given
// twice or a row given for an id it does not list; ask is then true the first time (sessions.resync).
func (b *listBase) apply(params json.RawMessage) (full []byte, list []proto.Session, raws []string, delta SessionDelta, ask bool) {
	var p struct {
		Base  *int                       `json:"base"`
		Rows  map[string]json.RawMessage `json:"rows"`
		Order *[]string                  `json:"order"`
	}
	err := json.Unmarshal(params, &p)
	b.mu.Lock()
	defer b.mu.Unlock()
	fail := func() ([]byte, []proto.Session, []string, SessionDelta, bool) {
		ask, b.asked = !b.asked, true
		return nil, nil, nil, SessionDelta{full: true}, ask
	}
	if err != nil || p.Base == nil || !b.known || *p.Base != b.patches {
		return fail()
	}
	at := make(map[string]int, len(b.ids))
	size := len(`{"sessions":[]}`)
	for i, id := range b.ids {
		if _, twice := at[id]; twice {
			return fail()
		}
		at[id] = i
		size += len(b.raws[i]) + 1
	}
	order := b.ids
	if p.Order != nil {
		order = *p.Order
	}
	for _, row := range p.Rows {
		size += len(row)
	}
	full = append(make([]byte, 0, size), `{"sessions":[`...)
	canReuse := len(b.sessions) == len(b.ids)
	if canReuse {
		list = make([]proto.Session, 0, len(order))
		raws = make([]string, 0, len(order))
	}
	var changed map[string]struct{}
	if len(p.Rows) > 0 {
		changed = make(map[string]struct{}, len(p.Rows))
	}
	seen := make(map[string]bool, len(order))
	used := 0
	for i, id := range order {
		if seen[id] {
			return fail()
		}
		seen[id] = true
		if i > 0 {
			full = append(full, ',')
		}
		if row, ok := p.Rows[id]; ok {
			full, used = append(full, row...), used+1
			changed[id] = struct{}{}
			if canReuse {
				var s proto.Session
				if json.Unmarshal(row, &s) == nil {
					list = append(list, s)
					raws = append(raws, string(row))
				} else {
					canReuse, list, raws = false, nil, nil
				}
			}
			continue
		}
		j, ok := at[id]
		if !ok {
			return fail()
		}
		full = append(full, b.raws[j]...)
		if canReuse {
			list = append(list, b.sessions[j])
			raws = append(raws, b.raws[j])
		}
	}
	if used != len(p.Rows) {
		return fail()
	}
	var removed map[string]struct{}
	if p.Order != nil {
		for _, id := range b.ids {
			if !seen[id] {
				if removed == nil {
					removed = make(map[string]struct{}, 4)
				}
				removed[id] = struct{}{}
			}
		}
	}
	delta = SessionDelta{
		full:         !canReuse,
		changed:      changed,
		removed:      removed,
		orderChanged: p.Order != nil && !slices.Equal(b.ids, order),
	}
	return append(full, "]}"...), list, raws, delta, false
}

// Older nodes that only send whole lists cannot be asked to replay one.
func (m *Machine) canResyncSessionList(peer *rpc.Peer) bool {
	m.mu.Lock()
	supported := peer == m.peer && slices.Contains(m.info.Capabilities, nodeproto.SessionListPatch)
	m.mu.Unlock()
	// Once a request is out, preserve its answer even under continued pressure.
	m.listBase.mu.Lock()
	defer m.listBase.mu.Unlock()
	return supported && !m.listBase.asked
}

// resyncSessionList takes the place of a whole list from peer that the queue let go: no patch applies until another
// comes. covered: one from the same connection is already queued, so the node need not send it again. A closed or
// replaced connection's marker says nothing about the list of the current one.
func (m *Machine) resyncSessionList(peer *rpc.Peer, covered bool) {
	b := &m.listBase
	m.mu.Lock()
	if !m.servesLocked(peer) {
		m.mu.Unlock()
		return
	}
	b.mu.Lock() // under m.mu, so a new connection's attached cannot come between
	ask := !b.asked
	b.known, b.asked = false, true
	b.ids, b.raws, b.sessions = nil, nil, nil
	b.mu.Unlock()
	m.mu.Unlock()
	if ask { // several markers share one request, as patches without a base do
		m.requestWholeList(!covered)
	}
}

// requestWholeList writes sessions.resync (send) and writes it again while this connection leaves it unanswered.
// Without a connection there is nobody to ask: the next one starts with a whole list.
func (m *Machine) requestWholeList(send bool) {
	b := &m.listBase
	b.mu.Lock()
	b.asks++
	ask := b.asks
	b.mu.Unlock()
	m.mu.Lock()
	peer := m.peer
	m.mu.Unlock()
	if send {
		m.queueNote(nodeproto.EventSessionsResync, json.RawMessage(`{}`))
	}
	if peer == nil {
		return
	}
	time.AfterFunc(listResyncRetry, func() {
		m.mu.Lock()
		serves := m.servesLocked(peer)
		m.mu.Unlock()
		b.mu.Lock()
		waiting := b.asked && b.asks == ask
		b.mu.Unlock()
		if serves && waiting {
			m.requestWholeList(true)
		}
	})
}

// servesLocked reports whether peer is the machine's current, open connection.
func (m *Machine) servesLocked(peer *rpc.Peer) bool {
	if peer == nil || m.peer != peer {
		return false
	}
	select {
	case <-peer.Done():
		return false
	default:
		return true
	}
}
