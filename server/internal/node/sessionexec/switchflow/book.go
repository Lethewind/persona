package switchflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// Book is what a resident node keeps of switches outside a session's record. A resident node makes a new Node for every
// hub connection, and a switch outlives the connection it began on (from the first Ctrl+C it runs on its own clock).
// The next connection reads the same book: it lists the session as starting, has messages and the user's Resume wait for
// the switch and picks and stops refused, instead of racing it in the agent's pane; it gets the records the switch
// writes once the old connection is gone; and the switches of sessions with no record survive the reconnect. The zero
// Book is empty and ready.
type Book struct {
	restarts Restarts
	mu       sync.Mutex
	// pending: the switches waiting for a message, of sessions with no state record (a recorded session keeps its own
	// in the record).
	pending map[string]proto.PendingSwitch
	// late: the switches whose new session is looked for still (Flow.Late), the latest last: listed and kept as under
	// way meanwhile, as that session may yet take the conversation.
	late []*lateSwitch
	// marked: the sessions a message has taken a switch up for, from before its checks until it ends (how many).
	marked map[string]int
	// flights: the replacements past their checks, from just before the quit until they end.
	flights map[string]*flight
	// resumes: the sessions the user's Resume is starting right now (how many): a switch to another CLI does not take
	// one of them up as the conversation's earlier session meanwhile (hold).
	resumes map[string]int
	// held: the records a switch wrote that its connection could no longer send, until one whose state has loaded takes
	// them (to, into records). delivering while drain gives them to it, one batch after another, so a record written
	// meanwhile goes after the ones before it. giving is the one it is given right now: a copy of it that comes back
	// unsent is older than any other held.
	held       map[string]record.Saved
	to         sessionexec.LoadedConnection[Connection]
	records    *record.Store
	delivering bool
	giving     handout
}

// handout is the record of one session being given to a connection.
type handout struct {
	to Connection
	id string
}

// Connection is what the list of one hub connection shows of a switch, also of one that began on an earlier connection.
type Connection interface {
	NotifySessions()
	NotifySessionsSoon() <-chan struct{}
	NoteModes(id, mode, effort string)
	NoteSwitchedModel(id string, ps proto.PendingSwitch)
}

// lateSwitch: its session's row, its stretch's id in the new session's history.
type lateSwitch struct {
	row proto.Session
	leg string
}

type flight struct {
	row  proto.Session
	leg  string // its stretch's id in the history of the session it starts, once known (carrying)
	done chan struct{}
	// unlisted: the earlier session a switch to another CLI resumes (hold), waited for and kept from restarting as a
	// session switching is, but no row of its own: the switch's session is the conversation's row meanwhile.
	unlisted bool
}

// Unrecorded is the switch session id waits with here, nil when none: a session with a record keeps its own there.
func (b *Book) Unrecorded(id string) *proto.PendingSwitch {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ps, ok := b.pending[id]; ok {
		return &ps
	}
	return nil
}

// Late is session id's switch whose new session is looked for still, nil when none.
func (b *Book) Late(id string) *proto.PendingSwitch {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, l := range slices.Backward(b.late) {
		if l.row.SessionID == id && l.row.PendingSwitchValue() != nil {
			return new(*l.row.PendingSwitchValue())
		}
	}
	return nil
}

// looking keeps row's switch, its stretch leg, as looked for late until done is called.
func (b *Book) looking(row proto.Session, leg string) (done func()) {
	l := &lateSwitch{row, leg}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.late = append(b.late, l)
	return func() {
		b.mu.Lock()
		b.late = slices.DeleteFunc(b.late, func(v *lateSwitch) bool { return v == l })
		b.mu.Unlock()
	}
}

// setPending keeps ps as session id's switch here (nil: none).
func (b *Book) setPending(id string, ps *proto.PendingSwitch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ps == nil {
		delete(b.pending, id)
		return
	}
	if b.pending == nil {
		b.pending = map[string]proto.PendingSwitch{}
	}
	b.pending[id] = *ps
}

// DropUnrecorded drops the switch session id waits with here.
func (b *Book) DropUnrecorded(id string) { b.setPending(id, nil) }

// Mark marks session id as having its agent replaced, from before the checks until done is called: picks and stops are
// refused at once rather than held for it.
func (b *Book) Mark(id string) (done func()) {
	b.mu.Lock()
	if b.marked == nil {
		b.marked = map[string]int{}
	}
	b.marked[id]++
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		if b.marked[id]--; b.marked[id] <= 0 {
			delete(b.marked, id)
		}
		b.mu.Unlock()
	}
}

// begin registers the replacement of session id's agent as under way, listed as row meanwhile; false when one is already.
func (b *Book) begin(id string, row proto.Session) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.flights[id] != nil {
		return false
	}
	if b.flights == nil {
		b.flights = map[string]*flight{}
	}
	b.flights[id] = &flight{row: row, done: make(chan struct{})}
	return true
}

// carrying names leg as the stretch session id's switch under way leaves in the history of the session it starts.
func (b *Book) carrying(id, leg string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if f := b.flights[id]; f != nil {
		f.leg = leg
	}
}

// hold registers session id as taken up by a switch under way (the conversation's earlier session it resumes), from
// before its first Ctrl+C until it ends: a message to it and the user's Resume of it wait (Wait), a pick, a stop and
// keys are refused (Busy), and it is not listed. end ends it. false when a switch of it is under way already, or the
// user's Resume is starting it (Resuming).
func (b *Book) hold(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.flights[id] != nil || b.resumes[id] > 0 {
		return false
	}
	if b.flights == nil {
		b.flights = map[string]*flight{}
	}
	b.flights[id] = &flight{done: make(chan struct{}), unlisted: true}
	return true
}

// Resuming registers the user's Resume of session id while it starts the session (done ends it); ok false while a
// switch of it is under way or holds it: the Resume waits for that first (Wait).
func (b *Book) Resuming(id string) (done func(), ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.flights[id] != nil {
		return nil, false
	}
	if b.resumes == nil {
		b.resumes = map[string]int{}
	}
	b.resumes[id]++
	return func() {
		b.mu.Lock()
		if b.resumes[id]--; b.resumes[id] <= 0 {
			delete(b.resumes, id)
		}
		b.mu.Unlock()
	}, true
}

// Resumed says that the user's Resume is starting session id right now.
func (b *Book) Resumed(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.resumes[id] > 0
}

// end ends what is under way of session id: those waiting for it go on, and its records are no longer held for it.
func (b *Book) end(id string) {
	b.mu.Lock()
	f := b.flights[id]
	delete(b.flights, id)
	b.mu.Unlock()
	if f != nil {
		close(f.done)
	}
}

// Serving is the connection whose state takes the records switches write now, nil when none has loaded.
func (b *Book) Serving() Connection {
	conn, _ := b.to.Serving()
	return conn
}

// InFlight: the replacement of session id's agent is under way (past its checks).
func (b *Book) InFlight(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.flights[id] != nil
}

// Busy: a message has taken a switch of session id up, or one is under way.
func (b *Book) Busy(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marked[id] > 0 || b.flights[id] != nil
}

// Wait blocks while a switch of session id is under way.
func (b *Book) Wait(ctx context.Context, id string) error {
	b.mu.Lock()
	f := b.flights[id]
	b.mu.Unlock()
	if f == nil {
		return nil
	}
	select {
	case <-f.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the agent is moving to another launcher and was not ready in time: %w", ctx.Err())
	}
}

// Listed are the rows of the switches under way that the list has not seen (the agent is quit, its new one not up, or
// its new session looked for late).
func (b *Book) Listed(seen map[string]bool) []proto.Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.Session
	for id, f := range b.flights {
		if !seen[id] && !f.unlisted {
			out = append(out, f.row)
		}
	}
	for _, l := range slices.Backward(b.late) { // a session's latest
		if id := l.row.SessionID; !seen[id] && b.flights[id] == nil {
			out, seen[id] = append(out, l.row), true
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}

// Keep takes the record v that connection from could not send its hub, when it is of a session a switch is under way or
// looked for late, of the session such a switch starts or of the stretch it leaves: for the connection whose state has
// loaded now, after what it is being given already, or held until one has. The connection that could not send has gone
// too, and takes no more. One that was given a record and could not send it returns it: a later one of that session, held
// meanwhile, stays. false: not a switch's, not taken.
func (b *Book) Keep(from Connection, v record.Saved) bool {
	b.mu.Lock()
	returned := b.giving == handout{to: from, id: v.ID()}
	// A switch to another CLI writes the record of the session it starts too, under another id: that record names the
	// switch's session as the stretch it continues.
	if !returned && !b.carries(v.ID()) && !b.carries(v.LastLeg()) {
		b.mu.Unlock()
		return false
	}
	b.to.End(from)
	if b.held == nil {
		b.held = map[string]record.Saved{}
	}
	if _, later := b.held[v.ID()]; !returned || !later {
		b.held[v.ID()] = v // the latest word of that session
	}
	start := b.Serving() != nil && !b.delivering
	b.delivering = b.delivering || start
	b.mu.Unlock()
	if start {
		b.drain()
	}
	return true
}

// carries: id is the session of a switch under way or looked for late, or its stretch's (b.mu held).
func (b *Book) carries(id string) bool {
	return id != "" && (b.flights[id] != nil || slices.ContainsFunc(slices.Collect(maps.Values(b.flights)), func(f *flight) bool { return f.leg == id }) ||
		slices.ContainsFunc(b.late, func(l *lateSwitch) bool { return l.row.SessionID == id || l.leg == id }))
}

// Join: conn begins. It takes the records switches write once its state has loaded (Receive).
func (b *Book) Join(conn Connection) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.to.Begin(conn)
}

// Receive makes conn, whose state records has loaded, the connection that takes the records switches write from now on,
// and gives it those held meanwhile. Nothing when it ended while it loaded, or a later one joined.
func (b *Book) Receive(conn Connection, records *record.Store) {
	b.mu.Lock()
	if !b.to.Loaded(conn) {
		b.mu.Unlock()
		return
	}
	b.records = records
	start := len(b.held) > 0 && !b.delivering
	b.delivering = b.delivering || start
	b.mu.Unlock()
	if start {
		b.drain()
	}
}

// drain gives the held records to the connection's record owner, a batch at a time, until none is left or no owner
// takes them; one kept while a batch is given goes in the next. Only the call that set delivering drains; no lock is
// held while the owner takes a record (AdoptSwitch writes it through that connection's hub, and may keep it back here).
func (b *Book) drain() {
	for {
		b.mu.Lock()
		to, records, held := b.Serving(), b.records, b.held
		if to == nil || len(held) == 0 {
			b.delivering = false
			b.mu.Unlock()
			return
		}
		b.held = nil
		b.mu.Unlock()
		for id, v := range held {
			b.give(handout{to: to, id: id})
			records.AdoptSwitch(v) // over what that connection loaded, the fields the switch owns
			b.give(handout{})
		}
	}
}

func (b *Book) give(h handout) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.giving = h
}

// Leave: conn has ended; records go to the next connection from now on.
func (b *Book) Leave(conn Connection) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.to.End(conn)
}
