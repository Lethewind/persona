//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// lineOf is the line the bus writes for an event and its params.
func lineOf(t *testing.T, event string, params any) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := rpc.New("m", &b).Notify(event, params); err != nil {
		t.Fatalf("Notify(%s): %v", event, err)
	}
	return b.Bytes()
}

// fleet.sessions and fleet.live go to the hub as the bytes json.Marshal wrote, marked so (rpc.Marshaled), and the
// line the bus writes for them is byte for byte the one it wrote when they went as json.RawMessage: with HTML
// characters, U+2028 and U+2029, control characters, invalid UTF-8, quotes and backslashes in the rows, for an empty
// list, and for a list that does not encode (told as null, as before).
func TestFleetEventsGoOutAsTheSameLine(t *testing.T) {
	var wire bytes.Buffer
	h := newLineHub(&wire, true)
	d := newFleetDevs()
	d.add("mac", `Mac <1> & "two"`)
	s := New(Options{Hub: &hubOver{Hub: h.Hub, tell: h.tell}, Logf: func(string, ...any) {}, Devices: d})
	nasty := []proto.Session{
		{SessionID: "s1", Agent: "claude", PaneID: "p1", Status: proto.StatusWorking, Cwd: "/code/\xff\xfe bad/\xe2\x82",
			Title: `<b>fix</b> & "ship" \ it`, LastText: "a\u2028b\u2029c \x00\x1f\x7f </script>"},
		{SessionID: "s2", Agent: "codex", PaneID: "p2", Status: proto.StatusDone, Cwd: "/code/app", Title: "测试 🚀 é",
			LastText: "All <tests> pass & nothing is left.", AwaitsReply: true},
	}
	changed := append([]proto.Session(nil), nasty...)
	changed[1].LastText = "It is 1 < 2 > 0 now."
	unencodable := append([]proto.Session(nil), changed...)
	unencodable[0].UpdatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) // json.Marshal refuses the year
	for _, list := range [][]proto.Session{nasty, {}, changed, unencodable} {
		d.setSessions("mac", list)
		s.publishSessions("mac")
		s.fleetLive().TellLive(s.fleetLive().FleetSnapshot())
	}
	if got := h.toldOf(assistantwire.EventFleetSessions); got != 4 {
		t.Fatalf("told %d lists, want 4", got)
	}
	if got := h.toldOf(assistantwire.EventFleetLive); got < 2 {
		t.Fatalf("told %d fleet states, want the ones that differ", got)
	}
	var want bytes.Buffer // every line, as json.RawMessage params wrote it
	nulls := map[string]int{}
	for i, v := range h.values {
		event := h.events[i]
		m, ok := v.(rpc.Marshaled)
		if !ok {
			t.Fatalf("%s was told as %T, want rpc.Marshaled", event, v)
		}
		line, was := lineOf(t, event, v), lineOf(t, event, json.RawMessage(m))
		if !bytes.Equal(line, was) {
			t.Errorf("%s:\n%q\nas json.RawMessage it was\n%q", event, line, was)
		}
		want.Write(was)
		if len(m) == 0 { // it did not encode: null, as before
			if string(line) != `{"event":"`+event+`","params":null}`+"\n" {
				t.Errorf("%s that did not encode: %q", event, line)
			}
			nulls[event]++
			continue
		}
		// They are what json.Marshal writes: decoded and marshaled again they are the same bytes (the invalid UTF-8
		// was replaced the first time), compact, and inside the line untouched.
		var again []byte
		var err error
		if event == assistantwire.EventFleetSessions {
			var p assistantwire.FleetSessions
			if err = json.Unmarshal(m, &p); err == nil {
				again, err = json.Marshal(p)
			}
		} else {
			var p assistantwire.FleetLive
			if err = json.Unmarshal(m, &p); err == nil {
				again, err = json.Marshal(p)
			}
		}
		if err != nil || !bytes.Equal(again, m) {
			t.Errorf("%s is not json.Marshal's bytes (%v):\n%s\nmarshaled again\n%s", event, err, m, again)
		}
		if by := `{"event":"` + event + `","params":` + string(m) + "}\n"; string(line) != by {
			t.Errorf("%s: the line is not the params as they are:\n%q", event, line)
		}
	}
	if nulls[assistantwire.EventFleetSessions] != 1 {
		t.Errorf("%d lists told as null, want the one that does not encode", nulls[assistantwire.EventFleetSessions])
	}
	if !bytes.Equal(wire.Bytes(), want.Bytes()) {
		t.Errorf("the wire carried\n%q\nwant\n%q", wire.Bytes(), want.Bytes())
	}
	for _, text := range []string{`\u003cb\u003efix\u003c/b\u003e \u0026 \"ship\" \\ it`, `a\u2028b\u2029c \u0000\u001f`, "/code/\ufffd\ufffd bad/\ufffd\ufffd", "测试 🚀 é"} {
		if !bytes.Contains(wire.Bytes(), []byte(text)) {
			t.Errorf("the wire has no %q", text)
		}
	}
}

// fleetMachineByList is fleetMachine as it was: every machine built to pick the one with the id's canonical form.
func fleetMachineByList(s *Service, id string) (fleetMachine, bool) {
	if s.devs == nil || id == "" {
		return fleetMachine{}, false
	}
	canon := s.devs.Canonical(id)
	for _, m := range s.strictFleetMachines() {
		if m.ID == canon {
			return m, true
		}
	}
	return fleetMachine{}, false
}

// fleetMachine asks the devices for one machine and gets what the whole list gave: for a machine, an id another one
// absorbed, an id no machine has, the empty id, and with no devices at all.
func TestFleetMachineIsTheListedOne(t *testing.T) {
	d := &aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"box-link": "box", "gone-link": "gone"}}
	d.add("mac", "Mac")
	d.add("box", "").home = "/home/box"
	s := New(Options{Hub: newFakeHub(), Logf: testLogf(t), Devices: d})
	for _, id := range []string{"mac", "box", "box-link", "gone-link", "nobody", ""} {
		got, ok := s.fleetMachine(id)
		want, wok := fleetMachineByList(s, id)
		if got != want || ok != wok {
			t.Errorf("fleetMachine(%q) = %+v, %v; through the list %+v, %v", id, got, ok, want, wok)
		}
	}
	if got, ok := s.fleetMachine("box-link"); !ok || got.ID != "box" || got.Home != "/home/box" || got.manager != s.id {
		t.Fatalf("the absorbed id's machine = %+v, %v", got, ok)
	}
	if got := s.machineName("box-link"); got != "box-link" { // no name: the id asked by, as before
		t.Fatalf("machineName = %q", got)
	}
	none := New(Options{Hub: newFakeHub(), Logf: testLogf(t)})
	if got, ok := none.fleetMachine("mac"); ok || got != (fleetMachine{}) {
		t.Fatalf("with no devices: %+v, %v", got, ok)
	}
}

var errLogicalIndexTestRead = errors.New("logical index test read failed")

type logicalIndexTestStore struct {
	*fleetMem
	logicalConversationStore
	reads    atomic.Int32
	failNext atomic.Bool
	fail     atomic.Bool
}

func (st *logicalIndexTestStore) LogicalConversations(ctx context.Context) ([]db.LogicalConversation, error) {
	st.reads.Add(1)
	if st.failNext.Swap(false) || st.fail.Load() {
		return nil, errLogicalIndexTestRead
	}
	return st.logicalConversationStore.LogicalConversations(ctx)
}
func newLogicalIndexFleet(t *testing.T, apart bool) (*fleetTest, *logicalIndexTestStore) {
	t.Helper()
	backend := &logicalExecutionMemStore{convs: []db.LogicalConversation{{
		MachineID: "mac", SessionID: "logical", Epoch: 2, Revision: 8,
		Segments: []logwire.Segment{
			placeholderSegment("old", 1, "mac", "logical", "claude", "retired"),
			placeholderSegment("active", 2, "mac", "segment", "claude", "active"),
		},
	}}}
	st := &logicalIndexTestStore{fleetMem: newFleetMem(), logicalConversationStore: backend}
	f, d := newFakeHub(), newFleetDevs()
	f.hello.ArchivedApart = apart
	d.add("mac", "Mac")
	d.setSessions("mac", []proto.Session{
		{SessionID: "offline", Agent: "claude", Status: proto.StatusOffline},
		{SessionID: "idle", Agent: "claude", Status: proto.StatusIdle},
		{SessionID: "segment", Agent: "claude", Status: proto.StatusIdle},
	})
	s := New(Options{Hub: f, Store: func() Store { return st }, Devices: d, Logf: func(string, ...any) {}})
	return &fleetTest{t: t, s: s, d: d, f: f, st: st.fleetMem}, st
}
func TestFleetLogicalIndexTransientRead(t *testing.T) {
	for _, mode := range []struct {
		name  string
		apart bool
	}{{"whole", false}, {"archived_apart", true}} {
		t.Run(mode.name, func(t *testing.T) {
			ft, store := newLogicalIndexFleet(t, mode.apart)
			s := ft.s
			before := s.publishList("mac")
			assertLogicalIndexFleetRows(t, before)
			published := ft.lastList("mac")
			assertLogicalIndexFleetRows(t, published)
			sent, archived := len(ft.toldOf(assistantwire.EventFleetSessions)), len(ft.toldOf(assistantwire.EventFleetArchived))
			s.logicalChanged()
			store.failNext.Store(true)
			sameRowsJSON(t, "publish during failed read", s.publishList("mac"), before)
			if store.failNext.Load() {
				t.Fatal("publish did not attempt an index read")
			}
			sameRowsJSON(t, "publish after recovery", s.publishList("mac"), before)
			live := s.decoratedInto("mac", nil)
			assertLogicalIndexFleetRows(t, live)
			s.logicalChanged()
			store.failNext.Store(true)
			got := s.decoratedInto("mac", slices.Clone(live))
			sameRowsJSON(t, "live round during failed read", got, live)
			if store.failNext.Load() {
				t.Fatal("live round did not attempt an index read")
			}
			sameRowsJSON(t, "live round after recovery", s.decoratedInto("mac", got), live)
			sameRowsJSON(t, "publish after live round", s.publishList("mac"), before)
			sameRowsJSON(t, "list at the hub", ft.lastList("mac"), published)
			if n, a := len(ft.toldOf(assistantwire.EventFleetSessions)), len(ft.toldOf(assistantwire.EventFleetArchived)); n != sent || a != archived {
				t.Fatalf("a transient read changed the publication counts: sessions %d → %d, archived %d → %d", sent, n, archived, a)
			}
		})
	}
}
func TestFleetLogicalIndexUnknownRead(t *testing.T) {
	for _, mode := range []struct {
		name  string
		apart bool
	}{{"whole", false}, {"archived_apart", true}} {
		t.Run(mode.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ft, store := newLogicalIndexFleet(t, mode.apart)
				s := ft.s
				if mode.apart {
					old := proto.Session{MachineID: "mac", SessionID: "archived", Agent: "claude"}
					if err := store.PutSetting(context.Background(), agentArchivesKey, map[string]agentArchive{
						runtimeListID("mac", "archived"): {Session: archiveSnapshot(old), Archived: true},
					}); err != nil {
						t.Fatal(err)
					}
				}
				before := s.publishList("mac")
				assertLogicalIndexFleetRows(t, before)
				live := s.decoratedInto("mac", nil)
				sent, archived := len(ft.toldOf(assistantwire.EventFleetSessions)), len(ft.toldOf(assistantwire.EventFleetArchived))
				time.Sleep(fleetinventory.MaxStale) // sleep-ok: advances the synctest clock to the expiry boundary
				store.fail.Store(true)
				checkMarks := func(step string) {
					t.Helper()
					s.fleet.mu.Lock()
					defer s.fleet.mu.Unlock()
					for _, row := range before {
						mark, ok := s.fleet.stateMarks.Get("mac", row.SessionID)
						if !ok || mark.State() != row.State || !mark.At().Equal(row.StateSince) {
							t.Fatalf("%s changed %s's mark to %+v", step, row.SessionID, mark)
						}
					}
				}
				if list, known := s.publishListAtArchiveMark("mac"); known || len(list) != 0 {
					t.Fatalf("publication treated an unknown read as known: %t, %v", known, list)
				}
				checkMarks("publish")
				if got := s.decoratedInto("mac", live); len(got) != 0 {
					t.Fatalf("live round used expired rows: %v", got)
				}
				checkMarks("live round")
				if _, err := s.listedSessions(context.Background(), "mac"); !errors.Is(err, errUnknownSessionList) {
					t.Fatalf("listedSessions returned %v for an unknown list", err)
				}
				checkMarks("listedSessions")
				if _, _, err := s.archivedInventory(context.Background(), "mac"); !errors.Is(err, errUnknownSessionList) {
					t.Fatalf("archivedInventory returned %v for an unknown list", err)
				}
				checkMarks("archivedInventory")
				s.fleet.mu.Lock()
				s.fleet.screenAnswered = map[string]answeredScreen{"screen": {machine: "mac", session: "idle"}}
				s.fleet.mu.Unlock()
				s.sessionsChanged("mac")
				s.fleet.mu.Lock()
				_, keptScreen := s.fleet.screenAnswered["screen"]
				s.fleet.mu.Unlock()
				if !keptScreen {
					t.Fatal("an unknown list cleared the screen answer guard")
				}
				if n, a := len(ft.toldOf(assistantwire.EventFleetSessions)), len(ft.toldOf(assistantwire.EventFleetArchived)); n != sent || a != archived {
					t.Fatalf("published an unknown list: sessions %d → %d, archived %d → %d", sent, n, archived, a)
				}
				store.fail.Store(false)
				ft.d.setSessions("mac", []proto.Session{
					{SessionID: "idle", Agent: "claude", Status: proto.StatusWorking},
					{SessionID: "segment", Agent: "claude", Status: proto.StatusIdle},
				})
				after := s.publishList("mac")
				if len(after) != 2 || len(ft.toldOf(assistantwire.EventFleetSessions)) != sent+1 {
					t.Fatal("the first good changed list was not published")
				}
				s.fleet.mu.Lock()
				defer s.fleet.mu.Unlock()
				if _, ok := s.fleet.stateMarks.Get("mac", "offline"); ok {
					t.Fatal("successful removal kept the removed session's mark")
				}
				for _, row := range before {
					mark, ok := s.fleet.stateMarks.Get("mac", row.SessionID)
					switch row.SessionID {
					case "idle":
						if !ok || mark.State() != proto.StateWorking || !mark.At().After(row.StateSince) {
							t.Fatalf("a real state change did not advance the mark: %+v", mark)
						}
					case "logical":
						if !ok || mark.State() != row.State || !mark.At().Equal(row.StateSince) {
							t.Fatalf("recovery changed a surviving row's mark: %+v", mark)
						}
					}
				}
			})
		})
	}
}
func assertLogicalIndexFleetRows(t *testing.T, rows []proto.Session) {
	t.Helper()
	seen := map[string]string{}
	for _, row := range rows {
		if row.StateSince.IsZero() {
			t.Fatalf("no state_since for %s", row.SessionID)
		}
		seen[row.SessionID] = row.State
	}
	if len(rows) != 3 || seen["offline"] != proto.StateOffline || seen["idle"] != proto.StateIdle || seen["logical"] == "" {
		t.Fatalf("want offline, idle and projected logical rows, got %v", seen)
	}
}
func TestFleetLogicalIndexRemovedMachine(t *testing.T) {
	for _, logical := range []bool{false, true} {
		name := "physical"
		if logical {
			name = "logical_projection"
		}
		t.Run(name, func(t *testing.T) {
			var ft *fleetTest
			if logical {
				ft, _ = newLogicalIndexFleet(t, true)
			} else {
				ft = newFleetTest(t)
			}
			ft.d.add("gone", "Gone")
			ft.d.setSessions("gone", []proto.Session{{SessionID: "idle", Agent: "claude", Status: proto.StatusIdle}})
			s := ft.s
			if got := s.publishList("gone"); len(got) != 1 {
				t.Fatalf("initial list length = %d", len(got))
			}
			live := s.decoratedInto("gone", nil)
			sent := len(ft.toldOf(assistantwire.EventFleetSessions))
			ft.d.mu.Lock()
			delete(ft.d.machines, "gone")
			ft.d.order = slices.DeleteFunc(ft.d.order, func(id string) bool { return id == "gone" })
			ft.d.mu.Unlock()
			s.decoratedInto("gone", live)
			s.fleet.mu.Lock()
			_, marked := s.fleet.stateMarks.Get("gone", "idle")
			s.fleet.mu.Unlock()
			if !marked {
				t.Fatal("live round cleared a mark from a removed machine")
			}
			if got, known := s.publishListAtArchiveMark("gone"); !known || len(got) != 0 {
				t.Fatalf("removed machine list = %v, known = %t", got, known)
			}
			if got := ft.lastList("gone"); len(got) != 0 || len(ft.toldOf(assistantwire.EventFleetSessions)) != sent+1 {
				t.Fatalf("a removed machine's list was not cleared at the hub: %v", got)
			}
			s.fleet.mu.Lock()
			defer s.fleet.mu.Unlock()
			if _, ok := s.fleet.stateMarks.Get("gone", "idle"); ok {
				t.Fatal("publish kept a mark from a removed machine")
			}
		})
	}
}

type unknownSessionListDevices struct {
	fleetDevs *fleetDevs
	unknown   atomic.Bool
}

func (d *unknownSessionListDevices) Sessions(machine string) ([]proto.Session, bool) {
	if d.unknown.Load() {
		return nil, false
	}
	return d.fleetDevs.Sessions(machine)
}
func (d *unknownSessionListDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	if d.unknown.Load() {
		return dst, false
	}
	return d.fleetDevs.AppendSessions(dst, machine)
}
func TestFleetUnknownDeviceSessionList(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	d, o := &unknownSessionListDevices{fleetDevs: ft.d}, overDevs(ft.d)
	o.sessions, o.appendSessions = d.Sessions, d.AppendSessions
	s.devs = o
	ft.d.setSessions("mac", []proto.Session{{SessionID: "idle", Agent: "claude", Status: proto.StatusIdle}})
	before := s.publishList("mac")
	if len(before) != 1 || before[0].StateSince.IsZero() {
		t.Fatalf("initial list = %v", before)
	}
	d.unknown.Store(true)
	if got, known := s.publishListAtArchiveMark("mac"); known || len(got) != 0 {
		t.Fatalf("unknown device list = %v, known = %t", got, known)
	}
	if got := s.decoratedInto("mac", slices.Clone(before)); len(got) != 0 {
		t.Fatalf("unknown append supplied %d rows", len(got))
	}
	d.unknown.Store(false)
	sameRowsJSON(t, "recovered device list", s.publishList("mac"), before)
	if got := len(ft.toldOf(assistantwire.EventFleetSessions)); got != 1 {
		t.Fatalf("told %d lists, want 1", got)
	}
}

// A root hosted on another computer participates in both fleet rounds during a brief outage.
// Only a usable index snapshot can confirm its removal and drop its cross-machine fold.
func TestFleetLogicalIndexProjectedOnlyRoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, store := newLogicalIndexFleet(t, false)
		s := ft.s
		const root, session = "logical-root", "root-chat"
		backend := store.logicalConversationStore.(*logicalExecutionMemStore)
		initial := backend.convs
		backend.convs = append(slices.Clip(initial), db.LogicalConversation{
			MachineID: root, SessionID: session, Epoch: 1, Revision: 1,
			Segments: []logwire.Segment{placeholderSegment("root-active", 1, "mac", "root-segment", "claude", "active")},
		})
		s.logicalChanged()
		if !s.devs.Has(root) || ft.d.Has(root) {
			t.Fatal("fixture must start with a projected-only root")
		}
		child := proto.Session{SessionID: "root-segment", ParentSessionID: "idle", Agent: "claude", Status: proto.StatusWorking}
		child.SetParentMachineID("mac")
		physical, _ := ft.d.Sessions("mac")
		ft.d.setSessions("mac", append(physical, child))
		child.SessionID = session
		s.fleet.foldMu.Lock()
		s.fleet.foldMeta = map[string][]fleetinventory.Entry{
			root:  fleetinventory.Entries([]proto.Session{child}, nil),
			"mac": fleetinventory.Entries(physical, nil),
		}
		s.fleet.folds = fleetinventory.FoldFleetEntries(s.fleet.foldMeta)
		s.updateCrossEdgesLocked(root, map[string]bool{"mac": true})
		s.fleet.foldMu.Unlock()
		checkFold := func(stage string, want bool) {
			t.Helper()
			s.pruneRemovedFoldMachines()
			s.fleet.foldMu.Lock()
			defer s.fleet.foldMu.Unlock()
			_, meta := s.fleet.foldMeta[root]
			_, fold := s.fleet.folds[root]
			if meta != want || fold != want || s.fleet.crossChildren["mac"][root] != want || s.fleet.crossParents[root]["mac"] != want {
				t.Fatalf("%s: projected root fold and edges, want present = %t (meta = %t, fold = %t)", stage, want, meta, fold)
			}
		}
		isRoot := func(m fleetMachine) bool { return m.ID == root }
		store.fail.Store(true)
		s.logicalChanged()
		checkFold("fresh outage", true)
		machines := s.fleetMachines()
		if !slices.ContainsFunc(machines, isRoot) {
			t.Fatal("fresh outage: fleet enumeration omitted the projected root")
		}
		_, summaryOK := s.devs.Summary(root)
		_, sessionOK := s.devs.Session(root, session)
		if s.devs.Has(root) || summaryOK || sessionOK || slices.ContainsFunc(s.strictFleetMachines(), isRoot) {
			t.Fatal("fresh outage: a strict device read used the last-good snapshot")
		}
		for _, m := range machines {
			s.publishSessions(m.ID)
		}
		if rowNamed(ft.lastList(root), session) == nil {
			t.Fatal("fresh outage: the hub did not receive the projected root's row")
		}
		agents, _, _ := s.fleetLive().FleetInputs()
		if !slices.ContainsFunc(agents, func(a fleetlive.Input) bool { return a.Session.MachineID == root && a.Session.SessionID == session }) {
			t.Fatal("fresh outage: the live fleet round omitted the projected root's row")
		}
		synctest.Wait()
		time.Sleep(fleetinventory.MaxStale + time.Millisecond) // sleep-ok: advances the synctest clock past expiry
		if machines := s.fleetMachines(); len(machines) != 1 || machines[0].ID != "mac" {
			t.Fatalf("expired outage: want only the physical machine, got %v", machines)
		}
		checkFold("expired outage", true)
		sent := len(ft.toldOf(assistantwire.EventFleetSessions))
		s.publishSessions(root)
		if len(ft.toldOf(assistantwire.EventFleetSessions)) != sent || rowNamed(ft.lastList(root), session) == nil {
			t.Fatal("expired outage: publication did not leave the last list at the hub")
		}
		store.fail.Store(false)
		checkFold("recovered with root", true)
		if !slices.ContainsFunc(s.fleetMachines(), isRoot) {
			t.Fatal("recovered index omitted the projected root")
		}
		backend.convs = initial
		s.logicalChanged()
		checkFold("confirmed removal", false)
		if slices.ContainsFunc(s.fleetMachines(), isRoot) {
			t.Fatal("fleet enumerated a confirmed-removed root")
		}
	})
}
func TestFleetListBurstReusesLogicalIndex(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, store := newLogicalIndexFleet(t, false)
		t.Cleanup(func() {
			if q := ft.s.fleet.q.ch; q != nil {
				close(q)
			}
		})
		// The first publication also populates the sidebar. Measure subsequent identical lists.
		ft.s.NodeEvent("mac", "sessions.changed", nil)
		synctest.Wait()
		assertLogicalIndexFleetRows(t, ft.lastList("mac"))
		before := store.reads.Load()
		for range 5 {
			ft.s.NodeEvent("mac", "sessions.changed", nil)
			synctest.Wait()
		}
		if n := store.reads.Load() - before; n != 0 {
			t.Fatalf("unchanged lists forced %d index reads inside the cache window", n)
		}
		ft.s.logicalChanged()
		ft.s.NodeEvent("mac", "sessions.changed", nil)
		synctest.Wait()
		if n := store.reads.Load() - before; n != 1 {
			t.Fatalf("a structural change triggered %d index reads, want 1", n)
		}
	})
}
func TestFleetLogicalAppendPreservesPrefixAndSource(t *testing.T) {
	ft, _ := newLogicalIndexFleet(t, false)
	buf := make([]proto.Session, 1, 8)
	buf[0].SessionID = "prefix"
	rows, ok := ft.s.devs.AppendSessions(buf, "mac")
	if !ok || len(rows) != 4 {
		t.Fatalf("got %d rows, known=%t", len(rows), ok)
	}
	for i, id := range []string{"prefix", "offline", "idle", "logical"} {
		if rows[i].SessionID != id {
			t.Fatalf("row %d: got %q, want %q", i, rows[i].SessionID, id)
		}
	}
	rows[1].SessionID = "changed"
	source, _ := ft.d.Sessions("mac")
	if source[0].SessionID != "offline" || source[2].SessionID != "segment" {
		t.Fatal("projection modified the underlying device inventory")
	}
}

type slowSpaceStore struct {
	*logicalSpaceMemStore
	reads atomic.Int32
}

func (st *slowSpaceStore) ConversationSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	st.reads.Add(1)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(1500 * time.Millisecond): // Below the per-read timeout, on the virtual clock.
	}
	return st.logicalSpaceMemStore.ConversationSpaces(ctx, ids)
}

// Offline roots can have a known default space and an unrecorded active segment.
// Repeated list reads must not serialize one store round trip per missing segment.
func TestFleetOfflineSpaceBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, st := offlineSpaceFleet()
		st.spaces["a-part"] = "private"
		hasPrivate := func(row proto.Session) bool {
			return row.LogicalPlaceholder && row.SessionID == "a" && row.Space == "private"
		}
		start := time.Now()
		for range 2 {
			rows, _, ok, err := s.localSessions("mac")
			if err != nil || !ok || len(rows) != 8 || !slices.ContainsFunc(rows, hasPrivate) {
				t.Fatalf("expected eight rows including the private placeholder, got %d, ok=%t, err=%v", len(rows), ok, err)
			}
		}
		t.Logf("two full reads: %d space queries in %v", st.reads.Load(), time.Since(start))
		if n := st.reads.Load(); n > 4 {
			t.Fatalf("got %d space queries, want at most one per projection and decoration", n)
		}
		st.spaceErr = errors.New("unavailable")
		rows, _, _, err := s.localSessions("mac")
		if err != nil || !slices.ContainsFunc(rows, hasPrivate) {
			t.Fatalf("a failed lookup for another root hid a cached private space: %v", err)
		}
	})
}
func offlineSpaceFleet() (*Service, *slowSpaceStore) {
	st := &slowSpaceStore{logicalSpaceMemStore: &logicalSpaceMemStore{fleetMem: newFleetMem(), spaces: map[string]string{}}}
	for _, root := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		st.logical = append(st.logical, db.LogicalConversation{MachineID: "mac", SessionID: root, Epoch: 2, Segments: []logwire.Segment{
			placeholderSegment(root, 1, "mac", root, "claude", "retired"),
			placeholderSegment(root+"-part", 2, "mac", root+"-part", "claude", "active"),
		}})
		st.spaces[root] = ""
	}
	d := newFleetDevs()
	d.add("mac", "Mac")
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }, Devices: d})
	return s, st
}

// Invalidate the in-progress HTTP build during its first slow lookup. The
// retry must still return the open task within the original request budget.
func TestFleetOfflineDirectionRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, st := offlineSpaceFleet()
		s.dtree.after = func(time.Duration, func()) {}
		if err := s.ensureTodosLoaded(t.Context()); err != nil {
			t.Fatal(err)
		}
		s.todos.mu.Lock()
		task := &Todo{ID: "task", Title: "Review", Agents: []TodoAgent{{MachineID: "mac", SessionID: "b"}}}
		s.todos.todos[task.ID] = task
		s.todos.indexTodoLocked(task, true)
		s.todos.mu.Unlock()
		start := time.Now()
		time.AfterFunc(time.Second, s.directionTreeSoon)
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/assistant/directions/tree?conversation_homes=1", nil))
		t.Logf("tree HTTP %d, %d space queries in %v", w.Code, st.reads.Load(), time.Since(start))
		if w.Code != http.StatusOK || ctx.Err() != nil {
			t.Fatalf("tree request failed: %d %v", w.Code, ctx.Err())
		}
		var tree directionTree
		if err := json.Unmarshal(w.Body.Bytes(), &tree); err != nil {
			t.Fatal(err)
		}
		for _, group := range append(tree.Directions, tree.Conversations...) {
			if slices.ContainsFunc(group.Tasks, func(item treeTask) bool { return item.ID == task.ID }) {
				return
			}
		}
		t.Fatal("tree omitted the open task")
	})
}
func TestFleetOfflineSidebarBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, st := offlineSpaceFleet()
		st.spaces["a-part"] = "private"
		delete(st.spaces, "b")
		ctx := withRequestDevices(t.Context(), Device{ID: "mac"})
		view := func() []proto.Session {
			return s.viewConversations(ctx, Settings{MachineID: "mac"}, false, "")
		}
		got := view()
		if len(got) != 6 || slices.ContainsFunc(got, func(row proto.Session) bool {
			return row.SessionID == "a" || row.SessionID == "b" || row.Space != ""
		}) {
			t.Fatalf("default sidebar included a private or unknown space or lost a known row: %d rows", len(got))
		}
		if n := st.reads.Load(); n > 2 {
			t.Fatalf("got %d space queries for one sidebar, want at most one for projection and one for authorization", n)
		}
		st.spaces["b-part"] = ""
		if got := view(); len(got) != 7 {
			t.Fatalf("newly recorded segment missing: got %d rows", len(got))
		}
		st.spaceErr = errors.New("unavailable")
		if got := view(); len(got) != 0 {
			t.Fatalf("unresolved spaces must fail closed: got %d rows", len(got))
		}
	})
}
