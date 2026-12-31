package switchflow

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	sidA           = "11111111-1111-4111-8111-111111111111"
	sidC           = "33333333-3333-4333-8333-333333333333"
	switchedThread = "01a19a00-0000-7000-8000-000000000001"
)

// shown is one connection's list.
type shown struct {
	Connection
	records *record.Store
}

func connected() shown { return shown{records: recordtest.New(nil)} }

func (shown) NotifySessions()                               {}
func (shown) NoteModes(string, string, string)              {}
func (shown) NoteSwitchedModel(string, proto.PendingSwitch) {}

// choices keeps the model picks of sessions with no record, as modelpool.TerminalPicks does.
type choices map[string]*recordwire.QueuedModel

func (c choices) Queued(id string) *recordwire.QueuedModel   { return c[id] }
func (c choices) Queue(id string, q *recordwire.QueuedModel) { c[id] = q }
func (c choices) DropQueued(id string)                       { delete(c, id) }

type noGrants struct{ panes.GrantStore }

func (noGrants) Save()            {}
func (noGrants) Sweep(panes.View) {}

// panesWith is a pane book in which session id's agent runs.
func panesWith(id string) *panes.PaneBook { return panesRunning(id, "claude") }

func panesRunning(id, agent string) *panes.PaneBook {
	b := &panes.PaneBook{}
	v := b.View()
	b.CommitScan(noGrants{}, panes.NewScanPlan(v, v.Epoch(), 0, map[string]host.Agent{id: {PaneID: "w1:p1", Agent: agent}}, nil, panes.AgyScan{}))
	return b
}

// A switch to the other engine whose connection went away hands on the record of the session it started too (its
// last stretch names the switch's session), as it does its own session's; any other record is not a switch's.
func TestSwitchShareKeepsTheRecordOfTheSessionAnEngineSwitchStarts(t *testing.T) {
	old := connected()
	share := &Book{}
	share.begin(sidA, proto.Session{SessionID: sidA, Starting: true})
	defer share.end(sidA)
	started := recordtest.Row{Launcher: "cx", Cwd: "/w", EngineHistory: []proto.EngineLeg{{SessionID: sidA, Agent: "claude", Until: time.Now()}}}
	if !share.Keep(old, recordtest.Saved(switchedThread, started)) {
		t.Fatal("the started session's record was not kept")
	}
	if share.Keep(old, recordtest.Saved(sidC, recordtest.Row{Launcher: "claude", Cwd: "/w"})) {
		t.Error("another session's record was kept")
	}
	next := connected()
	share.Join(next)
	share.Receive(next, next.records)
	if st, ok := recordtest.Get(next.records, switchedThread); !ok || len(st.EngineHistory) != 1 || st.EngineHistory[0].SessionID != sidA {
		t.Fatalf("the next Node has %+v (%v)", st, ok)
	}
}

// The new session's record and the stretch's own (an Antigravity pane's conversation, as the switch names it) are kept for
// the next connection while a switch is under way, or its new session looked for late; and a later look that ended does
// not hide the one before it (#33523).
func TestASwitchUnderWayKeepsItsRecords(t *testing.T) {
	ps := proto.PendingSwitch{Launcher: "cx", Agent: "codex", At: time.Now().Add(-MaxAge - time.Second)}
	for _, late := range []bool{false, true} {
		b := &Book{}
		row, leg := proto.Session{SessionID: sidA, Starting: !late, SessionPending: &proto.SessionPending{PendingSwitch: &ps}}, "agy-c1"
		if late {
			defer b.looking(row, leg)()
			b.looking(row, sidA)()
			if got := b.Late(sidA); got == nil || got.Agent != "codex" {
				t.Errorf("the switch looked for late is %+v", got)
			}
		} else if b.begin(sidA, row) {
			defer b.end(sidA)
			b.carrying(sidA, leg)
		}
		// Shown past MaxAge, also when a launcher of its own CLI was picked since.
		records := recordtest.New(map[string]recordtest.Row{sidA: {Launcher: "claude", PendingSwitch: &ps}})
		if late {
			records.QueueLauncher(sidA, &proto.PendingSwitch{Launcher: "claude-b", At: time.Now()})
		}
		st, _ := records.Get(sidA)
		for _, r := range []proto.Session{row, {SessionID: sidA}} {
			if got := (Flow{book: b, records: records}).Shown(&r, st, true); got == nil || got.Agent != "codex" {
				t.Errorf("a switch under way (late %v) past MaxAge is shown as %+v", late, got)
			}
		}
		if listed := b.Listed(map[string]bool{}); len(listed) != 1 || listed[0].SessionID != sidA {
			t.Errorf("a switch under way (late %v) is not listed: %+v", late, listed)
		}
		for id, v := range map[string]recordtest.Row{switchedThread: {EngineHistory: []proto.EngineLeg{{SessionID: leg, Agent: "agy"}}}, leg: {}} {
			if !b.Keep(connected(), recordtest.Saved(id, v)) {
				t.Errorf("the record of %s, of a switch (late %v), is not kept", id, late)
			}
		}
	}
}

// The records a switch on the last connection's Node writes reach the Node that serves now in the order they were
// written: one written while an earlier one is being given to it goes after it, not before (the earlier one would
// win). And a Node that cannot write either (its connection gone too) leaves them for the next one, without looping.
func TestSwitchShareGivesRecordsInOrder(t *testing.T) {
	old := connected()
	share := &Book{}
	share.begin(sidA, proto.Session{SessionID: sidA, Starting: true})
	older := recordtest.Row{Launcher: "work", Cwd: "/w", PendingSwitch: &proto.PendingSwitch{Launcher: "work"}}
	newer := recordtest.Row{Launcher: "claude", Cwd: "/w"}
	share.Keep(old, recordtest.Saved(sidA, older)) // held: no Node takes them yet

	next := connected()
	var during string
	recordtest.OnSave(next.records, func(id string, v recordtest.Row) {
		if v.Launcher == "work" { // while the older one is given, the switch writes again
			share.Keep(old, recordtest.Saved(sidA, newer))
			cur, _ := recordtest.Get(next.records, sidA)
			during = cur.Launcher
		}
	})
	share.Join(next)
	share.Receive(next, next.records)
	if during != "work" {
		t.Errorf("the newer record went in while the older one was being given (now %q)", during)
	}
	if st, _ := recordtest.Get(next.records, sidA); st.Launcher != "claude" || st.PendingSwitch != nil {
		t.Fatalf("the serving Node has %+v", st)
	}

	// A Node whose own writes fail takes no more: the record waits for the next one.
	gone := connected()
	gone.records.Connect(func(_ string, v record.Saved) { share.Keep(gone, v) }, nil)
	share.Join(gone)
	done := make(chan struct{})
	go func() {
		defer close(done)
		share.Receive(gone, gone.records)
		share.Keep(old, recordtest.Saved(sidA, older))
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("giving records to a Node that cannot write them never ends")
	}
	last := connected()
	share.Join(last)
	share.Receive(last, last.records)
	if st, _ := recordtest.Get(last.records, sidA); st.Launcher != "work" {
		t.Errorf("the next Node did not get the record: %+v", st)
	}
	share.end(sidA)
}

// A connection that is given a record and cannot write it returns that one after the switch wrote a later one: the later
// one is what the next connection gets, and a record returned after the switch ended is still a switch's.
func TestAReturnedRecordLeavesALaterOne(t *testing.T) {
	for _, later := range []bool{true, false} {
		old, b := connected(), &Book{}
		b.begin(sidA, proto.Session{SessionID: sidA, Starting: true})
		b.Keep(old, recordtest.Saved(sidA, recordtest.Row{Launcher: "first", Cwd: "/w"}))
		gone := connected()
		b.Join(gone)
		gone.records.Connect(func(_ string, v record.Saved) {
			if later {
				b.Keep(old, recordtest.Saved(sidA, recordtest.Row{Launcher: "second", Cwd: "/w"}))
			}
			b.end(sidA)
			if !b.Keep(gone, v) {
				t.Error("the record that came back was not taken")
			}
		}, nil)
		b.Receive(gone, gone.records)
		next := connected()
		b.Join(next)
		b.Receive(next, next.records)
		if st, _ := recordtest.Get(next.records, sidA); st.Launcher != map[bool]string{true: "second", false: "first"}[later] {
			t.Errorf("a later record %v: the next connection has %+v", later, st)
		}
	}
}

// State that loads after its connection ended, or after a later one began, takes nothing: the records go to the
// connection there is, whichever of the two loads first and whether the old one has ended.
func TestALateLoadTakesNoRecords(t *testing.T) {
	for _, ended := range []bool{true, false} {
		for _, lateFirst := range []bool{true, false} {
			b, late, next := &Book{}, connected(), connected()
			b.begin(sidA, proto.Session{SessionID: sidA, Starting: true})
			b.Join(late)
			if ended {
				b.Leave(late)
			}
			b.Join(next)
			if lateFirst {
				b.Receive(late, late.records)
			}
			b.Receive(next, next.records)
			b.Receive(late, late.records)
			b.Leave(late)
			b.Keep(late, recordtest.Saved(sidA, recordtest.Row{Launcher: "work", Cwd: "/w"}))
			if b.Serving() != Connection(next) {
				t.Errorf("ended %v, late first %v: the connection serving is not the last to begin", ended, lateFirst)
			}
			if st, _ := recordtest.Get(next.records, sidA); st.Launcher != "work" {
				t.Errorf("ended %v, late first %v: it has %+v", ended, lateFirst, st)
			}
			if _, ok := late.records.Get(sidA); ok {
				t.Errorf("ended %v, late first %v: the late one took the record", ended, lateFirst)
			}
		}
	}
}

// Two marks of one session (two messages taking a switch up at once, or a pick and a message) end one at a time: the
// session is still taken up until the last one ends.
func TestSwitchMarksCount(t *testing.T) {
	s := &Book{}
	first, second := s.Mark(sidA), s.Mark(sidA)
	first()
	if !s.Busy(sidA) {
		t.Error("the first mark's end cleared the second")
	}
	second()
	if s.Busy(sidA) {
		t.Error("still marked after both ended")
	}
}

// A late Codex thread leaves the session switched away from as it is when the user took that one up again meanwhile
// (a switch picked for it since).
func TestTookUpAgain(t *testing.T) {
	bound, records := panesWith(sidA), recordtest.New(map[string]recordtest.Row{sidA: {Launcher: "claude"}})
	f := Flow{book: &Book{}, records: records, panes: bound}
	left := time.Now().Add(-time.Minute)
	records.QueueLauncher(sidA, &proto.PendingSwitch{Launcher: "cx", Agent: "codex", At: time.Now()})
	if !f.tookUpAgain(sidA, left) {
		t.Error("a session that runs, with a switch picked since, counts as not taken up")
	}
	f.panes = &panes.PaneBook{}
	if !f.tookUpAgain(sidA, left) {
		t.Error("a switch picked since does not count")
	}
	records.QueueLauncher(sidA, &proto.PendingSwitch{Launcher: "cx", Agent: "codex", At: left.Add(-time.Hour)})
	if f.tookUpAgain(sidA, left) {
		t.Error("a switch picked before the session was left counts")
	}
}

// settled is the CLI a switch moved to, once its session runs.
type settled struct {
	Target
	mode string
}

func (s settled) RecordedAs(*Move) (model, effort, mode string) { return "", "", s.mode }
func (settled) AcceptedModel(*Move, string)                     {}

type noTabs struct{ Terminals }

func (noTabs) MoveTab(context.Context, Site, string, string) {}

// A session Persona had no record of gets one with the mode it was started in and the boundaries of the one it continues.
func TestEngineSwitchedToCodexKeepsBypassAppMode(t *testing.T) {
	const freshCodex = "01a19a00-0000-7000-8000-00000000c0df"
	records := recordtest.New(nil)
	f := Flow{book: &Book{}, records: records, terminals: noTabs{}, conn: connected()}
	m := &Move{id: sidA, prev: recordtest.View(t, sidA, recordtest.Row{BoundaryConstraints: &proto.BoundaryConstraints{NoGitPushMerge: true, WritableRoots: []string{"/w"}}}),
		ps: proto.PendingSwitch{Launcher: "cx", Agent: "codex"}, mode: proto.ModeBypass,
		plan: &Plan{from: "claude", to: "codex", cwd: "/w", site: NewSite(host.Agent{PaneID: "w1:p1", Cwd: "/w"}, nil, host.PaneRef{}), target: settled{mode: proto.ModeBypass}}}
	f.settle(context.Background(), m, freshCodex, false)
	if st, _ := recordtest.Get(records, freshCodex); st.AppMode != proto.ModeBypass || !st.BoundaryConstraints.Equal(m.prev.BoundaryConstraints()) {
		t.Fatalf("codex state after bypass switch = %+v, want AppMode=%q BoundaryConstraints=%+v", st, proto.ModeBypass, m.prev.BoundaryConstraints())
	}
}

// A read-only session stays read-only in the session it moves to, whatever that one's record said, and one that was
// read-only already stays so.
func TestSettleOnlyTightens(t *testing.T) {
	for _, from := range []bool{false, true} {
		for _, to := range []bool{false, true} {
			records := recordtest.New(map[string]recordtest.Row{switchedThread: {Launcher: "cx", DispatchReadonly: to}})
			f := Flow{book: &Book{}, records: records, terminals: noTabs{}, conn: connected()}
			m := &Move{id: sidA, prev: recordtest.View(t, sidA, recordtest.Row{DispatchReadonly: from}), ps: proto.PendingSwitch{Launcher: "cx", Agent: "codex"},
				plan: &Plan{from: "claude", to: "codex", target: settled{}}}
			f.settle(context.Background(), m, switchedThread, false)
			if st, _ := recordtest.Get(records, switchedThread); st.DispatchReadonly != (from || to) {
				t.Errorf("read-only %v moved to read-only %v: %v", from, to, st.DispatchReadonly)
			}
		}
	}
}

// One choice waits at a time: a switch takes the place of a model pick that waits, and the other way round, for a session
// with a record and for one without.
func TestASwitchAndAModelPickReplaceEachOther(t *testing.T) {
	for _, recorded := range []bool{false, true} {
		rows := map[string]recordtest.Row{}
		if recorded {
			rows[sidA] = recordtest.Row{Launcher: "claude"}
		}
		f := Flow{book: &Book{}, picks: choices{}, records: recordtest.New(rows), conn: connected()}
		pick := &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: "opus", At: time.Now()}}
		f.QueueModel(sidA, pick)
		f.put(sidA, &proto.PendingSwitch{Launcher: "work", At: time.Now()})
		if f.QueuedModel(sidA) != nil || f.Pending(sidA) == nil {
			t.Errorf("recorded %v: a switch left model %+v, switch %+v", recorded, f.QueuedModel(sidA), f.Pending(sidA))
		}
		f.QueueModel(sidA, pick)
		if f.QueuedModel(sidA) == nil || f.Pending(sidA) != nil {
			t.Errorf("recorded %v: a model pick left model %+v, switch %+v", recorded, f.QueuedModel(sidA), f.Pending(sidA))
		}
	}
}

// told is a connection that notes what its list would show of a session each time it is told.
type told struct {
	shown
	see func()
}

func (c told) NotifySessions() { c.see() }

// A pick taken back restores what waited before the list is told, once: no look of it finds neither.
func TestAPickTakenBackShowsWhatWaited(t *testing.T) {
	model := &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: "opus", At: time.Now()}}
	failed := &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: "opus", At: time.Now(), Error: "no"}}
	before := &proto.PendingSwitch{Launcher: "work", At: time.Now()}
	for _, recorded := range []bool{false, true} {
		for _, c := range []struct {
			name   string
			before *proto.PendingSwitch
			model  *recordwire.QueuedModel
		}{{"a switch", before, nil}, {"a model", nil, model}, {"a model that failed", nil, failed}, {"nothing", nil, nil}} {
			rows := map[string]recordtest.Row{}
			if recorded {
				rows[sidA] = recordtest.Row{Launcher: "claude"}
			}
			records, looks := recordtest.New(rows), 0
			f := Flow{book: &Book{}, picks: choices{}, records: records, turns: sessionexec.NewDirectory()}
			f.conn = told{see: func() {
				looks++
				st, ok := records.Get(sidA)
				ps, q := f.Waits(&proto.Session{SessionID: sidA}, st, ok)
				if (ps != nil) != (c.before != nil) || (q != nil) != (c.model != nil) || ps != nil && ps.Launcher != "work" {
					t.Errorf("%s, recorded %v: the list shows switch %+v, model %+v", c.name, recorded, ps, q)
				}
			}}
			ps := proto.PendingSwitch{Launcher: "other", At: time.Now()}
			f.set(sidA, &ps)
			Picked{f: f, id: sidA, ps: ps, before: c.before, model: c.model}.Undo()
			if looks != 1 {
				t.Errorf("%s, recorded %v: the list was told %d times", c.name, recorded, looks)
			}
		}
	}
}

// switchesAfter has a session's model pick give way to a switch between a look for the switch and one for the model.
type switchesAfter struct {
	choices
	swap func()
}

func (c switchesAfter) Queued(id string) *recordwire.QueuedModel {
	c.swap()
	return c.choices.Queued(id)
}

// While one choice takes the other's place, a row shows one of them: from the one record it read, or, with no record, by a
// second look.
func TestARowShowsOneOfTwoChoicesThatSwap(t *testing.T) {
	model := &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: "opus", At: time.Now()}}
	ps := &proto.PendingSwitch{Launcher: "work", At: time.Now()}
	picks := choices{sidA: model}
	f := Flow{book: &Book{}, records: recordtest.New(nil), conn: connected()}
	f.picks = switchesAfter{picks, func() { f.book.setPending(sidA, ps); picks.DropQueued(sidA) }}
	if got, q := f.Waits(&proto.Session{SessionID: sidA}, record.View{}, false); got == nil || q != nil {
		t.Errorf("with no record: switch %+v, model %+v", got, q)
	}
	records := recordtest.New(map[string]recordtest.Row{sidA: {Launcher: "claude"}})
	f = Flow{book: &Book{}, picks: choices{}, records: records, conn: connected()}
	f.QueueModel(sidA, model)
	st, _ := records.Get(sidA)
	f.set(sidA, ps)
	if got, q := f.Waits(&proto.Session{SessionID: sidA}, st, true); got != nil || q == nil {
		t.Errorf("from the record read before the swap: switch %+v, model %+v", got, q)
	}
}
