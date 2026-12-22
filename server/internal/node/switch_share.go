package node

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"

	"github.com/nwverse/persona/server/internal/node/startreceipt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

// What a node keeps of launcher switches (launcher_switch.go) outside a session's state record, in one place a
// resident node's Nodes share (attach.go, as they carry background scans, carry.go): a resident node makes a new Node
// for every hub connection, and a switch outlives the connection it began on (from the first Ctrl+C it runs on its own
// clock). Shared, the next connection's Node sees it: it lists the session as starting, has messages and the user's
// Resume wait for the switch and picks and stops refused, instead of racing it in the agent's pane; it gets the records
// the switch writes once the old Node's connection is gone; and the switches of sessions with no record (kept in
// memory) survive the reconnect. A node that serves one connection has a share of its own.

// switchShare is what a node's Nodes share of launcher switches. Its lock is never held while calling into a Node.
type switchEndpoint interface {
	notifySessions()
	notifySessionsSoon() <-chan struct{}
	noteModes(string, string, string)
	noteSwitchedModel(string, proto.PendingSwitch)
	adoptSwitch(string, sessionState)
}

func (n *Node) adoptSwitch(id string, v sessionState) { n.state.adoptSwitch(id, v) }

type switchShare struct {
	sessions assistant.Sessions
	mu       sync.Mutex
	titles   map[string]string  // custom titles awaiting a transcript (rename.go); titleMu before mu
	starts   startreceipt.Store // resident start-idempotency waiters; the disk receipt stays authoritative
	// pending: the switches waiting for a message, of sessions with no state record (a recorded session keeps its own
	// in the record).
	pending      map[string]proto.PendingSwitch
	queuedModels map[string]*queuedModel // model picks of sessions without a state record
	modelRetries map[string]queuedModelRetry
	// late: the switches to Codex whose thread is looked for still (watchLateCodex), the latest last: listed and kept as
	// under way meanwhile (decorateIn, listed, keep), as that thread may yet take the conversation.
	late []*lateSwitch
	// marked: the sessions a message has taken a switch up for, from before its checks until it ends (how many).
	marked map[string]int
	// flights: the switches past their checks, from just before the quit until they end: the row listed meanwhile, and
	// a channel closed at the end.
	flights map[string]*switchFlight
	// resumes: the sessions the user's Resume is starting right now (how many, resuming): a switch to the other engine
	// does not take one of them up as the conversation's earlier session meanwhile (hold).
	resumes map[string]int
	// held: the records a switch wrote that its Node could no longer send its hub (its connection had ended), until a
	// Node whose state has loaded takes them (to); delivering while drain gives them to it, one batch after another,
	// so a record written meanwhile goes after the ones before it.
	// restarts: the restarts in another permission mode waiting for a session's turn to end (mode_restart.go).
	restarts   map[string]*modeRestart
	efforts    map[string]effortChange   // queued terminal effort changes (effort_change.go)
	confirmed  map[string]terminalEffort // last confirmed effort of a managed Claude pane
	modesInput sessionexec.Queue         // serializes terminal mode and effort changes across hub connections
	held       map[string]sessionState
	to         sessionexec.ConnectionRef[switchEndpoint]
	delivering bool
}

// lateSwitch: its session's row, its stretch's id in the thread's history (an Antigravity pane's names its conversation).
type lateSwitch struct {
	row proto.Session
	leg string
}

type switchFlight struct {
	row  proto.Session
	leg  string // its stretch's id in the history of the session it starts, once known (carrying)
	done chan struct{}
	// unlisted: the parked session a switch to the other engine resumes (hold), waited for and kept from restarting as
	// a session switching is, but no row of its own: the switch's session is the conversation's row meanwhile.
	unlisted bool
}

// switches is n's share: the resident node's when attach set one, else one of n's own.
func (n *Node) switches() *switchShare {
	if s := n.share.Load(); s != nil {
		return s
	}
	n.share.CompareAndSwap(nil, &switchShare{sessions: assistant.NewSessions(nil)})
	return n.share.Load()
}

// pendingOf is session id's switch kept here, nil when none.
func (s *switchShare) pendingOf(id string) *proto.PendingSwitch {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ps, ok := s.pending[id]; ok {
		return &ps
	}
	return nil
}

// lateOf is session id's switch whose thread is looked for still (late), nil when none.
func (s *switchShare) lateOf(id string) *proto.PendingSwitch {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range slices.Backward(s.late) {
		if l.row.SessionID == id && l.row.PendingSwitchValue() != nil {
			return new(*l.row.PendingSwitchValue())
		}
	}
	return nil
}

// looking keeps row's switch, its stretch leg, as looked for late until done is called.
func (s *switchShare) looking(row proto.Session, leg string) (done func()) {
	l := &lateSwitch{row, leg}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.late = append(s.late, l)
	return func() {
		s.mu.Lock()
		s.late = slices.DeleteFunc(s.late, func(v *lateSwitch) bool { return v == l })
		s.mu.Unlock()
	}
}

// setPending keeps ps as session id's switch here (nil: none).
func (s *switchShare) setPending(id string, ps *proto.PendingSwitch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ps == nil {
		delete(s.pending, id)
		return
	}
	if s.pending == nil {
		s.pending = map[string]proto.PendingSwitch{}
	}
	s.pending[id] = *ps
}

// mark marks session id as having a switch taken up by a message until done is called.
func (s *switchShare) mark(id string) (done func()) {
	s.mu.Lock()
	if s.marked == nil {
		s.marked = map[string]int{}
	}
	s.marked[id]++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		if s.marked[id]--; s.marked[id] <= 0 {
			delete(s.marked, id)
		}
		s.mu.Unlock()
	}
}

// begin registers session id's switch as under way, listed as row meanwhile; false when one is already.
func (s *switchShare) begin(id string, row proto.Session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flights[id] != nil {
		return false
	}
	if s.flights == nil {
		s.flights = map[string]*switchFlight{}
	}
	s.flights[id] = &switchFlight{row: row, done: make(chan struct{})}
	return true
}

// carrying names leg as the stretch session id's switch under way leaves in the history of the session it starts.
func (s *switchShare) carrying(id, leg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.flights[id]; f != nil {
		f.leg = leg
	}
}

// hold registers session id as taken up by a switch under way (the conversation's earlier session that a switch to the
// other engine resumes, engine_switch.go), from before its first Ctrl+C until it ends: a message to it and the user's
// Resume of it wait (wait), a pick, a stop and keys are refused (busy), and it is not listed. end ends it. false when a
// switch of it is under way already, or the user's Resume is starting it (resuming).
func (s *switchShare) hold(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flights[id] != nil || s.resumes[id] > 0 {
		return false
	}
	if s.flights == nil {
		s.flights = map[string]*switchFlight{}
	}
	s.flights[id] = &switchFlight{done: make(chan struct{}), unlisted: true}
	return true
}

// resuming registers the user's Resume of session id while it starts the session (done ends it); ok false while a
// switch of it is under way or holds it: the Resume waits for that first (awaitSwitch).
func (s *switchShare) resuming(id string) (done func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flights[id] != nil {
		return nil, false
	}
	if s.resumes == nil {
		s.resumes = map[string]int{}
	}
	s.resumes[id]++
	return func() {
		s.mu.Lock()
		if s.resumes[id]--; s.resumes[id] <= 0 {
			delete(s.resumes, id)
		}
		s.mu.Unlock()
	}, true
}

// end ends session id's switch under way: those waiting for it go on, and its records are no longer held for it. It
// returns the Node serving now, the one whose state took the records (nil when none has loaded since).
func (s *switchShare) end(id string) (serving switchEndpoint) {
	s.mu.Lock()
	f := s.flights[id]
	delete(s.flights, id)
	serving = s.to.Load()
	s.mu.Unlock()
	if f != nil {
		close(f.done)
	}
	return serving
}

// serving is the Node whose state takes the records switches write now, nil when none has loaded.
func (s *switchShare) serving() switchEndpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.to.Load()
}

// inFlight: session id's switch is under way (past its checks).
func (s *switchShare) inFlight(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flights[id] != nil
}

// busy: a message has taken a switch of session id up, or one is under way.
func (s *switchShare) busy(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.marked[id] > 0 || s.flights[id] != nil
}

// wait blocks while a switch of session id is under way.
func (s *switchShare) wait(ctx context.Context, id string) error {
	s.mu.Lock()
	f := s.flights[id]
	s.mu.Unlock()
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

// listed are the rows of the switches under way that the list has not seen (the agent is quit, its new one not up, or
// its thread looked for late).
func (s *switchShare) listed(seen map[string]bool) []proto.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []proto.Session
	for id, f := range s.flights {
		if !seen[id] && !f.unlisted {
			out = append(out, f.row)
		}
	}
	for _, l := range slices.Backward(s.late) { // a session's latest
		if id := l.row.SessionID; !seen[id] && s.flights[id] == nil {
			out, seen[id] = append(out, l.row), true
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}

// keep takes the record v of session id that Node from could not send its hub, when a switch of it is under way or
// its thread looked for late, or v is the record of the session a switch to the other engine starts or of the stretch
// it leaves (an Antigravity pane's conversation; written by the switch, or its look for a late thread, which outlived
// from's connection): for the Node whose state has loaded now,
// after what it is being given already, or held until one has. A record its own Node could not send is held for the
// next one: that Node's connection has gone too, and it takes no more. false: not a switch's, not taken.
func (s *switchShare) keep(from *Node, id string, v sessionState) bool {
	s.mu.Lock()
	// A switch to the other engine (engine_switch.go) writes the record of the session it starts too, under another id:
	// that record names the switch's session as the stretch it continues.
	var leg string
	if k := len(v.EngineHistory); k > 0 {
		leg = v.EngineHistory[k-1].SessionID
	}
	if !s.carries(id) && !s.carries(leg) {
		s.mu.Unlock()
		return false
	}
	if s.to.Load() == from {
		s.to.Snapshot().Release()
	}
	if s.held == nil {
		s.held = map[string]sessionState{}
	}
	s.held[id] = v // the latest word of that session
	start := s.to.Load() != nil && !s.delivering
	s.delivering = s.delivering || start
	s.mu.Unlock()
	if start {
		s.drain()
	}
	return true
}

// carries: id is the session of a switch under way or whose thread is looked for late, or its stretch's (s.mu held).
func (s *switchShare) carries(id string) bool {
	return id != "" && (s.flights[id] != nil || slices.ContainsFunc(slices.Collect(maps.Values(s.flights)), func(f *switchFlight) bool { return f.leg == id }) ||
		slices.ContainsFunc(s.late, func(l *lateSwitch) bool { return l.row.SessionID == id || l.leg == id }))
}

// receive makes n, whose state has loaded, the Node that takes the records switches write from now on, and gives it
// those held meanwhile.
func (s *switchShare) receive(n *Node) {
	s.mu.Lock()
	s.to.Bind(n)
	start := len(s.held) > 0 && !s.delivering
	s.delivering = s.delivering || start
	s.mu.Unlock()
	if start {
		s.drain()
	}
}

// drain gives the held records to the Node that takes them, a batch at a time, until none is left or no Node takes
// them; one kept while a batch is given goes in the next. Only the call that set delivering drains; no lock is held
// while a Node takes a record (adoptSwitch writes it through that Node's hub, and may keep it back here).
func (s *switchShare) drain() {
	for {
		s.mu.Lock()
		to, held := s.to.Load(), s.held
		if to == nil || len(held) == 0 {
			s.delivering = false
			s.mu.Unlock()
			return
		}
		s.held = nil
		s.mu.Unlock()
		for id, v := range held {
			to.adoptSwitch(id, v) // over what that Node loaded, the fields the switch owns
		}
	}
}

// leave: n's connection has ended; records go to the next Node from now on.
func (s *switchShare) leave(n *Node) {
	s.mu.Lock()
	if s.to.Load() == n {
		s.to.Snapshot().Release()
	}
	s.mu.Unlock()
}
