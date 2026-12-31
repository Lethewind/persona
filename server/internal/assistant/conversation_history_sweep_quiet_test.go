//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// quietSweepStore is the hub's store for the history sweep's quiet tests: in memory, with a durable deletion ledger as
// the database has, counting the reads a sweep makes for each conversation it visits.
type quietSweepStore struct {
	*durableLogicalMemStore
	ledgerMu sync.Mutex
	ledger   map[searchKey]json.RawMessage
	// logical are the authoritative logical lookups (a read-only transaction each in the database), ledger the
	// deletion-ledger reads, switches the history-switch reads and stored the stored-history reads.
	logical, ledgerReads, switches, stored atomic.Int32
}

func newQuietSweepStore() *quietSweepStore {
	hist := newMemHistoryStore()
	return &quietSweepStore{
		durableLogicalMemStore: &durableLogicalMemStore{
			memLogicalStore: &memLogicalStore{Store: hist, convs: map[[2]string]*db.LogicalConversation{}},
			memHistoryStore: hist,
		},
		ledger: map[searchKey]json.RawMessage{},
	}
}

func (m *quietSweepStore) LogicalConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	m.logical.Add(1)
	return m.memLogicalStore.LogicalConversation(ctx, machine, session)
}

func (m *quietSweepStore) ConversationHistory(ctx context.Context, machine, session string) (*db.ConversationHistory, error) {
	m.stored.Add(1)
	return m.memHistoryStore.ConversationHistory(ctx, machine, session)
}

func (m *quietSweepStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	if key == conversationHistoryKey {
		m.switches.Add(1)
	}
	return m.durableLogicalMemStore.Setting(ctx, key, dst)
}

func (m *quietSweepStore) PutConversationDeletion(_ context.Context, machine, session string, row json.RawMessage) error {
	m.ledgerMu.Lock()
	defer m.ledgerMu.Unlock()
	m.ledger[searchKey{machine, session}] = row
	return nil
}

func (m *quietSweepStore) ConversationDeletion(_ context.Context, machine, session string) (json.RawMessage, bool, error) {
	m.ledgerReads.Add(1)
	m.ledgerMu.Lock()
	defer m.ledgerMu.Unlock()
	row, ok := m.ledger[searchKey{machine, session}]
	return row, ok, nil
}

func (m *quietSweepStore) ConversationDeletedID(_ context.Context, session string) (bool, error) {
	m.ledgerMu.Lock()
	defer m.ledgerMu.Unlock()
	for k := range m.ledger {
		if k.session == session {
			return true, nil
		}
	}
	return false, nil
}

// deleteConversation is what deleting a chat leaves in the database: its ledger record, and no stored history.
func (m *quietSweepStore) deleteConversation(t *testing.T, machine, session string) {
	t.Helper()
	row, err := json.Marshal(deletedConversation{Machine: machine, ID: session, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.PutConversationDeletion(t.Context(), machine, session, row); err != nil {
		t.Fatal(err)
	}
	m.memHistoryStore.mu.Lock()
	delete(m.memHistoryStore.history, searchKey{machine, session})
	delete(m.memHistoryStore.items, searchKey{machine, session})
	m.memHistoryStore.mu.Unlock()
}

// sweepReads is what one sweep read of the store, by kind.
type sweepReads struct{ logical, ledger, switches, stored int32 }

func (r sweepReads) total() int32 { return r.logical + r.ledger + r.switches + r.stored }

func (m *quietSweepStore) reads() sweepReads {
	return sweepReads{m.logical.Load(), m.ledgerReads.Load(), m.switches.Load(), m.stored.Load()}
}

func (r sweepReads) minus(o sweepReads) sweepReads {
	return sweepReads{r.logical - o.logical, r.ledger - o.ledger, r.switches - o.switches, r.stored - o.stored}
}

// quietSweep is a manager on one computer, "server", whose listed Assistant conversations each have their own runtime
// history, with the history clock held still until a test moves it.
type quietSweep struct {
	t        *testing.T
	s        *Service
	f        *fakeHub
	physical *fleetDevs
	st       *quietSweepStore
	mu       sync.Mutex
	now      time.Time
	rts      map[string]*historyRuntime
	sessions []proto.Session
}

func newQuietSweep(t *testing.T, st *quietSweepStore, ids ...string) *quietSweep {
	t.Helper()
	q := &quietSweep{t: t, f: newFakeHub().withMachine(), st: st, now: time.Now(), rts: map[string]*historyRuntime{}}
	for _, id := range ids {
		q.rts[id] = &historyRuntime{history: "h-" + id, items: []proto.Item{
			{ID: id + "-u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question"},
			{ID: id + "-a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer"},
		}}
		q.sessions = append(q.sessions, proto.Session{SessionID: id, Cwd: "/home/u/.persona/assistant", Assistant: true,
			Agent: "claude", Status: proto.StatusIdle, Rev: 100})
	}
	q.physical = newFleetDevs()
	q.physical.add("server", "Server")
	q.physical.setSessions("server", append([]proto.Session(nil), q.sessions...))
	q.f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		q.mu.Lock()
		rt := q.rts[p.SessionID]
		q.mu.Unlock()
		if rt == nil {
			return nil, fmt.Errorf("no runtime history for %s", p.SessionID)
		}
		return rt.page(machine, raw)
	})
	q.f.answerNode(DeviceAssistantHandoff, func(string, json.RawMessage) (any, error) {
		return map[string]any{"summary": "summary"}, nil
	})
	q.start()
	if m, ok := q.s.fleetMachineByID("server", false); !ok || !fleetIsAssistant(m, q.sessions[0]) {
		t.Fatalf("precondition: the listed sessions must be Assistant conversations (machine known: %v)", ok)
	}
	return q
}

// start is a manager starting on the hub's store with nothing in memory: on the test's first sweep, and after a restart.
func (q *quietSweep) start() {
	q.t.Helper()
	q.s = withSettings(q.t, q.f, New(Options{Hub: q.f, Store: func() Store { return q.st }, Logf: testLogf(q.t)}))
	q.s.devs = logicalTestDevices(q.physical, q.s)
	q.s.logicalChanged()
	durablehistory.UseClock(q.s.durableHistory(), func() time.Time {
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.now
	})
}

// setDown takes the computer off the hub (down) or brings it back.
func (q *quietSweep) setDown(down bool) {
	q.f.setMachineDown(q.s, "server", down)
}

// tell is the node telling the manager of new lines in id (a session.items event).
func (q *quietSweep) tell(id string) {
	q.s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"`+id+`","items":[]}`))
}

// sweep runs one history sweep and returns what it read of the store and of each runtime.
func (q *quietSweep) sweep() (sweepReads, map[string]int) {
	q.t.Helper()
	before := q.st.reads()
	sources := map[string]int{}
	q.mu.Lock()
	for id, rt := range q.rts {
		rt.mu.Lock()
		sources[id] = -rt.reads
		rt.mu.Unlock()
	}
	q.mu.Unlock()
	q.s.historySweep(q.t.Context(), q.st)
	q.mu.Lock()
	for id, rt := range q.rts {
		rt.mu.Lock()
		sources[id] += rt.reads
		rt.mu.Unlock()
	}
	q.mu.Unlock()
	return q.st.reads().minus(before), sources
}

// settle sweeps until every conversation's stored history is complete and found so: a pull, then a sweep that finds
// it complete.
func (q *quietSweep) settle() {
	q.t.Helper()
	q.sweep()
	q.sweep()
}

// advance moves the history clock on by d.
func (q *quietSweep) advance(d time.Duration) {
	q.mu.Lock()
	q.now = q.now.Add(d)
	q.mu.Unlock()
}

// write appends an item to id's runtime history and raises its revision, as a turn on the node does.
func (q *quietSweep) write(id, text string) {
	q.mu.Lock()
	rt := q.rts[id]
	q.mu.Unlock()
	rt.mu.Lock()
	seq := len(rt.items) + 1
	rt.items = append(rt.items, proto.Item{ID: fmt.Sprintf("%s-x%d", id, seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: text})
	rt.mu.Unlock()
	q.mu.Lock()
	for i := range q.sessions {
		if q.sessions[i].SessionID == id {
			q.sessions[i].Rev++
		}
	}
	list := append([]proto.Session(nil), q.sessions...)
	q.mu.Unlock()
	q.physical.setSessions("server", list)
}

// stored is id's stored history: its tail and whether it covers the runtime's whole history.
func (q *quietSweep) stored(id string) (tail int, ok bool) {
	q.t.Helper()
	h, err := q.st.memHistoryStore.ConversationHistory(q.t.Context(), "server", id)
	if err != nil {
		q.t.Fatal(err)
	}
	if h == nil || h.TailSeq == nil {
		return 0, false
	}
	return *h.TailSeq, true
}

// A conversation the computer lists no more is copied from its history scan when the manager judges it its assistant's
// by its directory, whatever the node marks; a session the node marks an assistant's in another directory is not (#28304).
func TestHistorySweepCopiesQuietConversationsTheManagerJudgesItsOwn(t *testing.T) {
	q := newQuietSweep(t, newQuietSweepStore(), "a-chat")
	q.rts["quiet-chat"], q.rts["agent-chat"] = q.rts["a-chat"], q.rts["a-chat"]
	scan := map[string]any{"rows": []proto.Session{{SessionID: "quiet-chat", Cwd: "/home/u/.persona/assistant", Rev: 100},
		{SessionID: "agent-chat", Assistant: true, Cwd: "/home/u/code", Rev: 100}}}
	q.f.answerNode("sessions.history", func(string, json.RawMessage) (any, error) { return scan, nil })
	q.sweep()
	if _, quiet := q.stored("quiet-chat"); !quiet {
		t.Fatal("the assistant's quiet conversation was not copied")
	}
	if _, agent := q.stored("agent-chat"); agent {
		t.Fatal("a session outside the assistant's directories was copied")
	}
}

func TestHistorySweepReadsOnlyThePhysicalSessionList(t *testing.T) {
	q := newQuietSweep(t, newQuietSweepStore(), "a-chat")
	devs, physical := countingLists(q.physical)
	q.s.devs.(*logicalDevices).Devices = devs
	q.s.historySweep(t.Context(), q.st)
	if tail, ok := q.stored("a-chat"); !ok || tail != 2 {
		t.Fatalf("history was not synchronized: tail %d, present %v", tail, ok)
	}
	if got := physical.lists(); got != 1 {
		t.Fatalf("session lists read = %d, want 1", got)
	}
	t.Logf("session lists read = %d", physical.lists())
}

// A history sweep over conversations whose stored history is complete, with nothing told of them since, no new
// revision and no probe due, reads nothing of the database for them: not the logical lookup, the deletion ledger, the
// history switch or the stored history (#21969 left the logical lookup, a read-only transaction for each alias of each
// listed conversation, at about 0.6 sweeps a second).
func TestHistorySweepReadsNothingForUnchangedConversations(t *testing.T) {
	q := newQuietSweep(t, newQuietSweepStore(), "a-chat", "b-chat", "c-chat")
	q.settle()
	for _, id := range []string{"a-chat", "b-chat", "c-chat"} {
		if tail, ok := q.stored(id); !ok || tail != 2 {
			t.Fatalf("%s was not stored whole before the quiet sweeps: tail %d, stored %v", id, tail, ok)
		}
	}
	for round := range 3 {
		reads, sources := q.sweep()
		if reads.total() != 0 {
			t.Fatalf("quiet sweep %d over 3 unchanged conversations read the database %d time(s) (logical lookups %d, ledger %d, history switch %d, stored history %d); want 0",
				round+1, reads.total(), reads.logical, reads.ledger, reads.switches, reads.stored)
		}
		for id, n := range sources {
			if n != 0 {
				t.Fatalf("quiet sweep %d read %s's runtime history %d time(s)", round+1, id, n)
			}
		}
	}
}

// What the quiet sweeps leave out still gets synchronized: a conversation the node tells of, one whose revision moved
// with nothing told and one rewritten at the same revision (at its probe). Each goes through the authoritative logical
// lookup before its source is read, and the others stay quiet meanwhile.
func TestHistorySweepStillSynchronizesWhatChanged(t *testing.T) {
	q := newQuietSweep(t, newQuietSweepStore(), "a-chat", "b-chat", "c-chat")
	q.settle()

	q.write("b-chat", "told")
	q.tell("b-chat")
	reads, sources := q.sweep()
	if tail, _ := q.stored("b-chat"); tail != 3 {
		t.Fatalf("the turn the node told of was not stored: tail %d", tail)
	}
	if reads.logical != 1 || sources["a-chat"] != 0 || sources["c-chat"] != 0 {
		t.Fatalf("told of b-chat only: %d logical lookup(s) (want 1, before its pull), runtime reads %v", reads.logical, sources)
	}

	q.sweep() // b-chat found complete after its pull: settled
	q.write("c-chat", "untold")
	reads, _ = q.sweep()
	if tail, _ := q.stored("c-chat"); tail != 3 {
		t.Fatalf("a new revision with nothing told was not stored: tail %d", tail)
	}
	if reads.logical != 1 {
		t.Fatalf("a new revision with nothing told: %d logical lookup(s); want 1, before its pull", reads.logical)
	}

	q.settle()
	if reads, _ := q.sweep(); reads.total() != 0 {
		t.Fatalf("settled again, the sweep still read %+v", reads)
	}
	rt := q.rts["a-chat"]
	rt.mu.Lock()
	rt.items = append(rt.items, proto.Item{ID: "a-chat-same-rev", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "same revision"})
	rt.mu.Unlock()
	if _, sources := q.sweep(); sources["a-chat"] != 0 {
		t.Fatal("read a quiet conversation's runtime before its probe was due")
	}
	q.advance(durablehistory.MaxIdleProbeInterval)
	reads, _ = q.sweep()
	reads2, _ := q.sweep()
	if tail, _ := q.stored("a-chat"); tail != 3 {
		t.Fatalf("the probe did not find the same-revision rewrite: tail %d", tail)
	}
	if reads.logical > 2 || reads.logical+reads2.logical != 3 {
		t.Fatalf("with every probe due the sweeps made %d+%d logical lookup(s); want <=2 then remainder totaling 3", reads.logical, reads2.logical)
	}
}

// A deleted conversation the node still lists, and goes on writing to, is never synchronized back, whether its deletion
// is in the ledger (its logical row gone) or its logical row is marked deleted; once found deleted it costs the sweep no
// read until the node tells of it, its revision moves or its probe falls due, and each of those checks it again.
func TestHistorySweepDoesNotBringBackADeletedConversation(t *testing.T) {
	st := newQuietSweepStore()
	q := newQuietSweep(t, st, "a-chat", "b-chat", "c-chat")
	q.settle()
	st.deleteConversation(t, "server", "b-chat")
	st.deleteConversation(t, "server", "c-chat")
	st.memLogicalStore.mu.Lock()
	st.memLogicalStore.convs[[2]string{"server", "c-chat"}] = &db.LogicalConversation{MachineID: "server", SessionID: "c-chat", Deleted: true}
	st.memLogicalStore.mu.Unlock()
	notBack := func(when string, sources map[string]int) {
		t.Helper()
		for _, id := range []string{"b-chat", "c-chat"} {
			if _, ok := q.stored(id); ok {
				t.Fatalf("%s: deleted %s was synchronized back", when, id)
			}
			if sources[id] != 0 {
				t.Fatalf("%s: read deleted %s's runtime %d time(s)", when, id, sources[id])
			}
		}
	}

	q.write("b-chat", "after deletion")
	q.write("c-chat", "after deletion")
	q.tell("b-chat")
	q.tell("c-chat")
	reads, sources := q.sweep()
	notBack("told", sources)
	if reads.logical != 2 || reads.ledger == 0 {
		t.Fatalf("told of both: %d logical lookup(s), %d ledger read(s); want both looked up and the ledger read", reads.logical, reads.ledger)
	}
	reads, sources = q.sweep()
	notBack("quiet", sources)
	if reads.total() != 0 {
		t.Fatalf("found deleted with nothing new since, the sweep still read %+v", reads)
	}

	q.tell("b-chat")
	reads, sources = q.sweep()
	notBack("told again", sources)
	if reads.logical != 1 || reads.ledger == 0 {
		t.Fatalf("told of b-chat again: %d logical lookup(s), %d ledger read(s); want it checked again", reads.logical, reads.ledger)
	}
	q.write("c-chat", "a new revision")
	reads, sources = q.sweep()
	notBack("new revision", sources)
	if reads.logical != 1 {
		t.Fatalf("c-chat's revision moved: %d logical lookup(s); want it checked again", reads.logical)
	}
	q.advance(durablehistory.MaxIdleProbeInterval)
	reads, sources = q.sweep()
	notBack("probe due", sources)
	if reads.logical != 3 {
		t.Fatalf("with every probe due the sweep made %d logical lookup(s); want one for each of the 3", reads.logical)
	}
}

// A computer that was away comes back with turns it took meanwhile, and a manager that restarted knows nothing of its
// last looks: the next sweep catches each up.
func TestHistorySweepCatchesUpAfterReconnectAndRestart(t *testing.T) {
	st := newQuietSweepStore()
	q := newQuietSweep(t, st, "a-chat", "b-chat")
	q.settle()

	q.setDown(true)
	q.write("a-chat", "while away")
	if reads, sources := q.sweep(); reads.total() != 0 || sources["a-chat"] != 0 {
		t.Fatalf("swept a computer that is away: %+v, runtime reads %v", reads, sources)
	}
	q.setDown(false)
	q.sweep()
	if tail, _ := q.stored("a-chat"); tail != 3 {
		t.Fatalf("the turn taken while away was not caught up after the reconnect: tail %d", tail)
	}

	q.write("b-chat", "while the manager restarted")
	q.start()
	reads, _ := q.sweep()
	if tail, _ := q.stored("b-chat"); tail != 3 {
		t.Fatalf("the turn taken across the restart was not caught up: tail %d", tail)
	}
	if reads.logical != 2 {
		t.Fatalf("after a restart the sweep made %d logical lookup(s); want one for each of the 2", reads.logical)
	}
	q.settle()
	if reads, _ := q.sweep(); reads.total() != 0 {
		t.Fatalf("settled after the restart, the sweep still read %+v", reads)
	}
}

// pendingSweepStore is the logical conversations and their undelivered input for logicalSweep, counting how the sweep
// asks which conversations have any.
type pendingSweepStore struct {
	Store
	logicalSwitchStore
	mu      sync.Mutex
	rows    []db.LogicalConversation
	pending map[[2]string]bool
	// each are the questions for one conversation, batch those for all of them at once.
	each, batch, closures atomic.Int32
	batchErr              error
	advanced              chan [2]string
}

func (m *pendingSweepStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]db.LogicalConversation(nil), m.rows...), nil
}

func (m *pendingSweepStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.rows {
		if c.MachineID == machine && c.SessionID == session {
			return &c, nil
		}
	}
	return nil, nil
}

func (m *pendingSweepStore) ConversationPreparedCandidates(context.Context) ([]db.ConversationPreparedCandidate, error) {
	return nil, nil
}

func (m *pendingSweepStore) ConversationInputPending(_ context.Context, machine, session string) (bool, error) {
	m.each.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pending[[2]string{machine, session}], nil
}

func (m *pendingSweepStore) ConversationsWithPendingInput(context.Context) (map[[2]string]bool, error) {
	m.batch.Add(1)
	if m.batchErr != nil {
		return nil, m.batchErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[[2]string]bool, len(m.pending))
	for k, v := range m.pending {
		out[k] = v
	}
	return out, nil
}

func (m *pendingSweepStore) ConversationClosures(context.Context) ([][2]string, error) {
	m.closures.Add(1)
	return nil, nil
}

// ConversationUnresolvedInput is the first thing advancing a conversation asks; the test only needs to know it began.
func (m *pendingSweepStore) ConversationUnresolvedInput(_ context.Context, machine, session string) (*db.ConversationInput, error) {
	m.advanced <- [2]string{machine, session}
	return nil, context.Canceled
}

func newPendingSweep(t *testing.T, n int, pending ...string) (*Service, *pendingSweepStore) {
	t.Helper()
	st := &pendingSweepStore{Store: newMemHistoryStore(), pending: map[[2]string]bool{}, advanced: make(chan [2]string, n)}
	for i := range n {
		id := fmt.Sprintf("chat-%d", i)
		st.rows = append(st.rows, db.LogicalConversation{MachineID: "server", SessionID: id, Epoch: 1,
			Segments: []logwire.Segment{reloadSegment("seg-"+id, 1, id, "claude", "claude", "active")}})
	}
	for _, id := range pending {
		st.pending[[2]string{"server", id}] = true
	}
	return newServiceOn(t, newFakeHub().withMachine(), st), st
}

// logicalSweep finds the conversations with undelivered input in one read, not an EXISTS for each logical conversation
// (108 of them a sweep on a hub measured, at about 0.6 sweeps a second), and still advances each that has some, and each
// with a switch in progress.
func TestLogicalSweepAsksOnceWhichConversationsHaveInput(t *testing.T) {
	s, st := newPendingSweep(t, 6, "chat-3")
	st.rows[5].Switch = &db.ConversationSwitch{OperationID: "op-5", ExpectedEpoch: 1, Phase: "preparing", CreatedAt: time.Now()}
	s.logicalHistory().LogicalSweep(t.Context())
	want := map[[2]string]bool{{"server", "chat-3"}: true, {"server", "chat-5"}: true}
	for len(want) > 0 {
		select {
		case got := <-st.advanced:
			if !want[got] {
				t.Fatalf("advanced %v, which has no input, no switch and nothing to close", got)
			}
			delete(want, got)
		case <-time.After(5 * time.Second):
			t.Fatalf("not advanced: %v", want)
		}
	}
	if each := st.each.Load(); each != 0 {
		t.Fatalf("the sweep asked %d conversations one by one whether they had input; want one read for all", each)
	}
	if batch := st.batch.Load(); batch != 1 {
		t.Fatalf("the sweep read the conversations with input %d time(s); want 1", batch)
	}
	select {
	case extra := <-st.advanced:
		t.Fatalf("advanced %v, which has no input, no switch and nothing to close", extra)
	case <-time.After(100 * time.Millisecond):
	}
}

// When the read of which conversations have input fails, the sweep advances none of them, as it did when each
// conversation's own read failed, and still goes on to the segments waiting to be closed.
func TestLogicalSweepAdvancesNothingWhenTheInputReadFails(t *testing.T) {
	s, st := newPendingSweep(t, 3, "chat-1")
	st.rows[2].Switch = &db.ConversationSwitch{OperationID: "op-2", ExpectedEpoch: 1, Phase: "preparing", CreatedAt: time.Now()}
	st.batchErr = errors.New("database unavailable")
	s.logicalHistory().LogicalSweep(t.Context())
	select {
	case got := <-st.advanced:
		t.Fatalf("advanced %v without knowing which conversations have input", got)
	case <-time.After(100 * time.Millisecond):
	}
	if each := st.each.Load(); each != 0 {
		t.Fatalf("fell back to asking %d conversations one by one", each)
	}
	if closures := st.closures.Load(); closures != 1 {
		t.Fatalf("the closures were read %d time(s); want 1", closures)
	}
}
