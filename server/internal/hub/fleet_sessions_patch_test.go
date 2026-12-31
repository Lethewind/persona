package hub

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestFleetSessionsPatchMatchesWholeLists(t *testing.T) {
	patched, whole := newMemoHub(t), newMemoHub(t)
	// The deletion overlay drops a deleted row's bytes from the broadcast cache. The next patch must still use the manager's.
	a := proto.Session{MachineID: "box", SessionID: "a", Title: "with <markup> & quotes \""}
	b := proto.Session{MachineID: "box", SessionID: "é<&", Title: "\u2028 and \u2029"}
	c := proto.Session{MachineID: "box", SessionID: "c", Title: "new"}
	b2 := b
	b2.Title = "changed"
	hidden := proto.Session{MachineID: "box", SessionID: "hidden", LastText: "private words"} // deleted, still listed
	spaces := []assistantwire.FleetSpace{{Group: "é<&", Key: "two"}, {Group: "", Key: "one"}}
	muted := []string{b.SessionID}
	steps := []struct {
		name    string
		rows    []proto.Session
		muted   []string
		spaces  []assistantwire.FleetSpace
		changes []proto.Session
		order   []wireids.SessionID
		fields  bool
	}{
		{name: "whole", rows: []proto.Session{a, b}},
		{name: "add", rows: []proto.Session{a, b, c}, changes: []proto.Session{c}, order: []wireids.SessionID{"a", "é<&", "c"}},
		{name: "reorder", rows: []proto.Session{c, a, b}, order: []wireids.SessionID{"c", "a", "é<&"}},
		{name: "remove", rows: []proto.Session{c, b}, order: []wireids.SessionID{"c", "é<&"}},
		{name: "edit", rows: []proto.Session{c, b2}, changes: []proto.Session{b2}},
		{name: "fields", rows: []proto.Session{c, b2}, muted: muted, spaces: spaces, fields: true},
		{name: "unchanged", rows: []proto.Session{c, b2}, muted: muted, spaces: spaces},
		{name: "clear", rows: []proto.Session{c, b2}, muted: []string{}, spaces: []assistantwire.FleetSpace{}, fields: true},
		{name: "add deleted", rows: []proto.Session{c, b2, hidden}, changes: []proto.Session{hidden}, order: []wireids.SessionID{"c", "é<&", "hidden"}},
		{name: "edit beside deleted", rows: []proto.Session{c, b, hidden}, changes: []proto.Session{b}},
		{name: "empty order", rows: []proto.Session{}, order: []wireids.SessionID{}},
		{name: "after empty", rows: []proto.Session{b}, changes: []proto.Session{b}, order: []wireids.SessionID{"é<&"}},
	}
	// A tombstone known to the hub is layered over the manager's independent wire list on both paths.
	tombstone := proto.Session{MachineID: "box", SessionID: "hidden"}
	tombstone.SetDeleted(true)
	for _, x := range []*memoHub{patched, whole} {
		x.m.deletedConversations = map[string]proto.Session{"hidden": tombstone}
	}
	base := 0
	for i, step := range steps {
		full := fleetPatchJSON(t, assistantwire.FleetSessions{
			MachineID: "box", Sessions: step.rows, Muted: step.muted, Spaces: step.spaces,
		})
		switch step.name {
		case "whole":
			busEvents[assistantwire.EventFleetSessions](patched.h, nil, full)
		case "unchanged":
			if len(patched.got()[0]) != 0 || len(whole.got()[0]) != 0 {
				t.Fatal("an unchanged list produces no event")
			}
			continue
		default:
			p := assistantwire.FleetSessionsPatch{
				MachineID: "box", Base: &base, Rows: map[wireids.SessionID]assistantwire.FleetSessionRow{},
			}
			for _, row := range step.changes {
				p.Rows[wireids.SessionID(row.SessionID)] = assistantwire.FleetSessionRow(fleetPatchJSON(t, row))
			}
			if step.order != nil {
				p.Order = &step.order
			}
			if step.fields {
				p.Muted, p.Spaces = &step.muted, &step.spaces
			}
			params := fleetPatchJSON(t, p)
			var fromWire assistantwire.FleetSessionsPatch
			if err := json.Unmarshal(params, &fromWire); err != nil {
				t.Fatal(err)
			}
			got, _, _ := patched.m.fleetList.Apply(nil, fromWire, patched.h.busMaxMessage()-assistantwire.FleetSessionsEnvelopeBytes)
			if !bytes.Equal(got, full) {
				t.Fatalf("%s: rebuilt\n%s\nwhole\n%s", step.name, got, full)
			}
			busEvents[assistantwire.EventFleetSessionsPatch](patched.h, nil, params)
			base++
		}
		busEvents[assistantwire.EventFleetSessions](whole.h, nil, full)
		memoCompare(t, i, patched, whole)
		if !reflect.DeepEqual(patched.h.reported.muted["box"], whole.h.reported.muted["box"]) ||
			!reflect.DeepEqual(patched.h.reported.spaces["box"], whole.h.reported.spaces["box"]) {
			t.Fatalf("%s: reported muted sessions or spaces differ", step.name)
		}
	}
}

func TestFleetSessionsPatchDropsAndResyncs(t *testing.T) {
	whole := assistantwire.EventFleetSessions
	patch := assistantwire.EventFleetSessionsPatch
	const full = `{"machine_id":"box","sessions":[{"session_id":"a","title":"before"}],"muted":["a"]}`
	const valid = `{"machine_id":"box","base":0,"rows":{"a":{"session_id":"a","title":"after"}},"muted":[]}`
	for _, tc := range []struct {
		name, params string
		initial      string
	}{
		{"missing list", `{"machine_id":"box","base":0,"rows":{"a":{"session_id":"a","title":"after"}},"order":["a"]}`, ""},
		{"ambiguous list", `{"machine_id":"box","base":0,"rows":{},"order":["a"]}`, `{"machine_id":"box","sessions":[{"session_id":"a"},{"session_id":"a"}]}`},
		{"list with empty id", `{"machine_id":"box","base":0,"rows":{},"order":["a"]}`, `{"machine_id":"box","sessions":[{"session_id":"a"},{}]}`},
		{"wrong base", `{"machine_id":"box","base":1,"rows":{"a":{"session_id":"a","title":"after"}}}`, full},
		{"missing base", `{"machine_id":"box","rows":{"a":{"session_id":"a","title":"after"}}}`, full},
		{"missing rows", `{"machine_id":"box","base":0,"order":[]}`, full},
		{"unknown id", `{"machine_id":"box","base":0,"rows":{},"order":["b"]}`, full},
		{"unexpected row", `{"machine_id":"box","base":0,"rows":{"b":{"session_id":"b"}}}`, full},
		{"duplicate id", `{"machine_id":"box","base":0,"rows":{},"order":["a","a"]}`, full},
		{"empty id", `{"machine_id":"box","base":0,"rows":{"":{"title":"after"}},"order":[""]}`, full},
		{"bad row", `{"machine_id":"box","base":0,"rows":{"a":7},"muted":[]}`, full},
		{"mismatched row", `{"machine_id":"box","base":0,"rows":{"a":{"session_id":"b"}}}`, full},
		{"bad muted", `{"machine_id":"box","base":0,"rows":{},"muted":42}`, full},
		{"bad spaces", `{"machine_id":"box","base":0,"rows":{},"spaces":42}`, full},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newMemoHub(t)
			conn, wire := fleetPatchConn(x)
			if tc.initial != "" {
				busEvents[whole](x.h, conn, json.RawMessage(tc.initial))
			}
			x.got()
			before, muted := x.m.keptSessions(), x.h.reported.muted["box"]
			// An otherwise valid patch must also wait once the hub has asked for a whole list.
			busEvents[patch](x.h, conn, json.RawMessage(tc.params))
			busEvents[patch](x.h, conn, json.RawMessage(valid))
			want := `{"event":"fleet.sessions_resync","params":{"machine_id":"box"}}` + "\n"
			if wire.String() != want {
				t.Fatalf("resync wire = %q, want %q", wire.String(), want)
			}
			if !reflect.DeepEqual(x.m.keptSessions(), before) || !reflect.DeepEqual(x.h.reported.muted["box"], muted) {
				t.Fatal("a rejected patch changed the kept list or muted sessions")
			}
			for _, messages := range x.got() {
				if len(messages) != 0 {
					t.Fatalf("a rejected patch reached an app: %q", messages)
				}
			}
			busEvents[whole](x.h, conn, json.RawMessage(full))
			busEvents[patch](x.h, conn, json.RawMessage(valid))
			if got := x.m.keptSessions(); len(got) != 1 || got[0].Title != "after" || len(x.h.reported.muted["box"]) != 0 ||
				wire.String() != want {
				t.Fatalf("whole list did not recover the stream: rows %+v, wire %q", got, wire.String())
			}
		})
	}
}

func TestFleetSessionsPatchOwnershipAndHandshake(t *testing.T) {
	x := newMemoHub(t)
	if hello := (assistantLink{x.h}).helloBase(); !hello.SessionsPatch || !hello.IncompleteSessions || !hello.TodosTold || hello.SessionsPageBytes != x.h.busMaxMessage() || busMethods[assistantwire.MethodFleetSessionsPage] == nil {
		t.Fatal("the hub did not advertise and register session list updates")
	}
	owner, wire := fleetPatchConn(x)
	other := &busConn{ident: db.BusIdentity{ID: "other"}, peer: owner.peer}
	const full = `{"machine_id":"box","sessions":[{"session_id":"a","title":"before"}]}`
	const patch = `{"machine_id":"box","base":0,"rows":{"a":{"session_id":"a","title":"after"}}}`
	x.h.busFleetSessions(owner, json.RawMessage(full))
	x.got()
	x.h.busFleetSessionsPatch(other, json.RawMessage(patch))
	if got := x.m.keptSessions()[0].Title; got != "before" || wire.Len() != 0 {
		t.Fatalf("another manager's patch applied or asked for resync: title %q, wire %q", got, wire)
	}
	if err := x.h.busAccept(t.Context(), owner, busPresence{}); err != nil { // another hello on the same connection
		t.Fatal(err)
	}
	x.h.busFleetSessionsPatch(owner, json.RawMessage(patch))
	if got := x.m.keptSessions()[0].Title; got != "before" || wire.Len() == 0 {
		t.Fatalf("patch used the previous handshake's list: title %q, wire %q", got, wire)
	}
	wire.Reset()
	x.h.busFleetSessions(owner, json.RawMessage(full))
	x.m.setArchived("other", []proto.Session{{SessionID: "old", Archived: true}})
	x.h.busFleetSessionsPatch(owner, json.RawMessage(patch))
	if _, kept := x.m.session("old"); kept || x.m.keptSessions()[0].Title != "after" || wire.Len() != 0 {
		t.Fatal("the new owner's patch did not take the whole-list path")
	}

	next := `{"machine_id":"box","base":1,"rows":{"a":{"session_id":"a","title":"stale"}}}`
	x.h.busFleetSessions(owner, json.RawMessage(`{"machine_id":"box","sessions":[7]}`))
	x.h.busFleetSessionsPatch(owner, json.RawMessage(next))
	if x.m.keptSessions()[0].Title != "after" || wire.Len() == 0 {
		t.Fatal("patch crossed an unreadable whole list")
	}
	wire.Reset()
	x.h.busFleetSessions(owner, json.RawMessage(full))
	x.h.busFleetSessionsPatch(owner, json.RawMessage(patch))
	// Even a matching base from a displaced socket must be ignored.
	x.h.bus.mu.Lock()
	delete(x.h.bus.current, owner.ident.ID)
	x.h.bus.mu.Unlock()
	x.h.busFleetSessionsPatch(owner, json.RawMessage(next))
	if x.m.keptSessions()[0].Title != "after" || wire.Len() != 0 {
		t.Fatal("a patch from a displaced socket reached the list")
	}
}

func TestFleetSessionsPatchDropsOverBudget(t *testing.T) {
	x := newMemoHub(t)
	x.h.bus.maxMessage = 180
	conn, wire := fleetPatchConn(x)
	// The replacement event and the previous whole event each fit. Together they would make a larger whole list.
	full := json.RawMessage(`{"machine_id":"box","sessions":[{"session_id":"a","title":"abcdefghijklmnopqrstuv"},{"session_id":"b","title":"abcdefghijklmnopqrstuv"}]}`)
	p := json.RawMessage(`{"machine_id":"box","base":0,"rows":{"b":{"session_id":"b","title":"abcdefghijklmnopqrstuvwxyz1234567890"}}}`)
	if len(full)+assistantwire.FleetSessionsEnvelopeBytes > x.h.busMaxMessage() ||
		len(p)+assistantwire.FleetSessionsEnvelopeBytes+len(assistantwire.EventFleetSessionsPatch)-len(assistantwire.EventFleetSessions) > x.h.busMaxMessage() {
		t.Fatal("test events must fit the budget")
	}
	x.h.busFleetSessions(conn, full)
	x.h.busFleetSessionsPatch(conn, p)
	if got := x.m.keptSessions(); len(got) != 2 || got[0].SessionID != "a" || got[1].SessionID != "b" ||
		got[1].Title != "abcdefghijklmnopqrstuv" || wire.Len() == 0 {
		t.Fatalf("an oversized whole list was accepted: %+v, wire %q", got, wire)
	}
}

func fleetPatchJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fleetPatchConn(x *memoHub) (*busConn, *bytes.Buffer) {
	wire := new(bytes.Buffer)
	c := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID}, peer: rpc.New("hub", wire), helloed: make(chan struct{})}
	c.fleetListEpoch.Store(new(byte))
	x.h.bus.current = map[string]*busConn{c.ident.ID: c}
	return c, wire
}
