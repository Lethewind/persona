package logicalhistory

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"testing"
)

type subagentDevices struct {
	ports.Devices
	rows  map[string]proto.Session
	calls *[]string
}

func (d *subagentDevices) Canonical(machine string) string { return machine }
func (d *subagentDevices) Watched(string, string) bool     { return false }
func (d *subagentDevices) Session(_, session string) (proto.Session, bool) {
	row, ok := d.rows[session]
	return row, ok
}
func (d *subagentDevices) Follow(_ context.Context, _, session string, on bool) error {
	*d.calls = append(*d.calls, fmt.Sprintf("follow %v %s", on, session))
	return nil
}

type subagentHost struct {
	fakeHost
	c *db.LogicalConversation
}

func (h subagentHost) LogicalConversation(_ context.Context, _ ports.LogicalConversationStore, _, session string) (*db.LogicalConversation, error) {
	if session == h.c.SessionID || slices.ContainsFunc(h.c.Segments, func(s logwire.Segment) bool { return s.SessionID == session }) {
		return h.c, nil
	}
	return nil, nil
}

type subagentServices struct {
	DeviceServices
	HistoryFeedServices
	devs    ports.Devices
	missing map[string]bool // subagents a node does not have
	calls   *[]string
	events  []string
	replay  map[string]any
}

func (w *subagentServices) DeviceLayer() ports.Devices                    { return w.devs }
func (w *subagentServices) PhysicalSameMachine(a, b string) bool          { return a == b }
func (w *subagentServices) HistorySignal(string, string, json.RawMessage) {}
func (w *subagentServices) LogicalCall(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(raw, &p)
	*w.calls = append(*w.calls, "port "+method+" "+p.SessionID)
	return nil, true, nil
}
func (w *subagentServices) NodeEvent(_, _ string, raw json.RawMessage) bool {
	var p struct {
		SessionID string `json:"session_id"`
		History   string `json:"history"`
	}
	_ = json.Unmarshal(raw, &p)
	w.events = append(w.events, p.SessionID+" "+p.History)
	return false
}

func (w *subagentServices) PhysicalCall(_ context.Context, _ PhysicalBasis, _ int64, _ *HeldLease, _, method string, params any) (json.RawMessage, error) {
	p := params.(map[string]any)
	id := p["session_id"].(string)
	*w.calls = append(*w.calls, method+" "+id)
	if w.missing[id] {
		return nil, fmt.Errorf("subagent %s not found", id)
	}
	if method == "session.watch" {
		w.replay = p
	}
	return json.Marshal(map[string]any{"session_id": id, "history": "h:" + id})
}

// subagentFixture is a conversation switched from Claude (first) to another agent (second) and back (third), each
// Claude segment with its own subagents, and one abandoned segment.
func subagentFixture(t *testing.T) (*Component, *logicalDevices, *subagentServices, *db.LogicalConversation) {
	t.Helper()
	seg := func(id string, ordinal int, session, state string) logwire.Segment {
		return logwire.Segment{ID: id, Ordinal: ordinal, MachineID: "m", SessionID: session, State: state}
	}
	conv := &db.LogicalConversation{MachineID: "m", SessionID: "first", Epoch: 3, Segments: []logwire.Segment{
		seg("s1", 1, "first", "retired"), seg("s2", 2, "second", "retired"), seg("s3", 3, "third", "active"), seg("s4", 4, "lost", "abandoned"),
	}}
	row := func(session string, agents ...proto.Subagent) proto.Session {
		for i := range agents {
			agents[i].SessionID, agents[i].ToolUseID = session+"@"+agents[i].ID, "tool-"+agents[i].ID
		}
		return proto.Session{SessionID: session, Subagents: agents}
	}
	calls := &[]string{}
	devs := &subagentDevices{calls: calls, rows: map[string]proto.Session{
		"first":  row("first", proto.Subagent{ID: "old"}, proto.Subagent{ID: "dup", Description: "first's"}),
		"second": row("second"),
		"third":  row("third", proto.Subagent{ID: "dup", Description: "third's"}, proto.Subagent{ID: "new", Running: true}),
		"lost":   row("lost", proto.Subagent{ID: "secret"}),
	}}
	base := platformtest.NewBase(t)
	base.SetStore(&struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), nil})
	w := &subagentServices{calls: calls, missing: map[string]bool{"third@old": true, "second@old": true, "third@gone": true, "second@gone": true, "first@gone": true}}
	c := New(subagentHost{fakeHost{base}, conv}, WithDeviceServices(w), WithHistoryFeedServices(w))
	ld := NewLogicalDevices(devs, c)
	w.devs = ld
	return c, ld, w, conv
}

func TestSubagentsAreListedUnderTheirConversation(t *testing.T) {
	_, ld, _, conv := subagentFixture(t)
	list := func() (out []string) {
		row, ok := ld.logicalRow(conv, false)
		if !ok {
			t.Fatal("no row")
		}
		for _, sub := range row.Subagents {
			out = append(out, sub.SessionID+" "+sub.ToolUseID+" "+sub.Description)
		}
		return out
	}
	want := []string{"first@new segment:s3:tool-new ", "first@dup segment:s3:tool-dup third's", "first@old tool-old "}
	if got := list(); !slices.Equal(got, want) {
		t.Fatalf("subagents %q, want %q", got, want)
	}
	if row, _ := ld.Devices.Session("m", "third"); row.Subagents[1].SessionID != "third@new" {
		t.Fatalf("the device's own row was rewritten: %+v", row.Subagents)
	}
	conv.ClearFloorOrdinal = 3
	want = []string{want[1], want[0]} // one segment left: in its node's own order
	if got := list(); !slices.Equal(got, want) {
		t.Fatalf("subagents after a clear %q, want %q", got, want)
	}
}

func TestSubagentCallReachesTheSegmentThatHasIt(t *testing.T) {
	c, _, w, conv := subagentFixture(t)
	call := func(method, id string) (string, bool, error) {
		*w.calls = nil
		raw, _ := json.Marshal(map[string]any{"session_id": id})
		out, handled, err := c.SubagentCall(t.Context(), nil, "m", method, id, raw)
		var p struct {
			SessionID string `json:"session_id"`
			History   string `json:"history"`
		}
		_ = json.Unmarshal(out, &p)
		return p.SessionID + " " + p.History, handled, err
	}
	for id, want := range map[string]string{"first@new": "first@new h:third@new", "first@dup": "first@dup h:third@dup", "first@old": "first@old h:first@old"} {
		if got, handled, err := call("session.items", id); err != nil || !handled || got != want {
			t.Errorf("%s: %q, %v, %v; want %q", id, got, handled, err, want)
		}
	}
	// One no row lists any more is looked for in each visible segment, never in an abandoned one.
	if _, _, err := call("session.items", "first@gone"); !subagentNotFound(err) {
		t.Errorf("a subagent no segment has: %v", err)
	}
	if want := []string{"session.items third@gone", "session.items second@gone", "session.items first@gone"}; !slices.Equal(*w.calls, want) {
		t.Errorf("looked in %q, want %q", *w.calls, want)
	}
	for method, id := range map[string]string{"session.items": "third@new", "session.watch": "lost@secret"} {
		if _, handled, err := call(method, id); !handled || err == nil || err.Error() != "private_segment" {
			t.Errorf("%s %s: %v, %v; want private_segment", method, id, handled, err)
		}
	}
	if _, _, err := call("session.send", "first@new"); err == nil || err.Error() != "unavailable" || len(*w.calls) != 0 {
		t.Errorf("a send reached a subagent: %v, %q", err, *w.calls)
	}
	for _, id := range []string{"ordinary@a", "first"} {
		if _, handled, err := call("session.items", id); handled || err != nil {
			t.Errorf("%s: handled %v, %v; want it left to the caller", id, handled, err)
		}
	}
	conv.Deleted = true
	if _, _, err := call("session.items", "first@new"); err != db.ErrConversationDeleted {
		t.Errorf("a deleted conversation's subagent: %v", err)
	}
}

// Both ways into the device layer send a public subagent id to its segment, and leave every other call to the port.
func TestSubagentCallsAreRoutedFromTheDeviceLayer(t *testing.T) {
	_, ld, w, _ := subagentFixture(t)
	request := func(ctx context.Context, method, id string) (json.RawMessage, error) {
		params, _ := json.Marshal(map[string]any{"session_id": id})
		raw, _ := json.Marshal(devicewire.NodeCall{MachineID: "m", Method: method, Params: params})
		out, _, err := ld.Request(ctx, devicewire.MethodCall, raw)
		reply, _ := out.(json.RawMessage)
		return reply, err
	}
	callNode := func(ctx context.Context, method, id string) (json.RawMessage, error) {
		return ld.CallNode(ctx, "m", method, json.RawMessage(`{"session_id":"`+id+`"}`))
	}
	for name, call := range map[string]func(context.Context, string, string) (json.RawMessage, error){"CallNode": callNode, "Request": request} {
		*w.calls = nil
		out, err := call(t.Context(), "session.items", "first@new")
		if want := `{"history":"h:third@new","session_id":"first@new"}`; err != nil || string(out) != want {
			t.Errorf("%s: %s, %v; want %s", name, out, err, want)
		}
		if _, err := call(t.Context(), "session.items", "third@new"); err == nil || err.Error() != "private_segment" {
			t.Errorf("%s: a segment's own subagent id: %v, want private_segment", name, err)
		}
		for _, method := range []string{"session.items", "session.get"} {
			id := map[string]string{"session.items": "first", "session.get": "first@new"}[method]
			if _, err := call(t.Context(), method, id); err != nil {
				t.Errorf("%s: %s %s: %v", name, method, id, err)
			}
		}
		if _, err := call(context.WithValue(t.Context(), histguard.SourceKey{}, true), "session.items", "first@new"); err != nil {
			t.Errorf("%s: a history read: %v", name, err)
		}
		if want := []string{"session.items third@new", "port session.items first", "port session.get first@new", "port session.items first@new"}; !slices.Equal(*w.calls, want) {
			t.Errorf("%s: calls %q, want %q", name, *w.calls, want)
		}
	}
}

func TestSubagentEventsCarryThePublicID(t *testing.T) {
	c, _, w, _ := subagentFixture(t)
	for _, id := range []string{"third@new", "first@old", "first@dup", "lost@secret", "ordinary@a"} {
		c.NodeEvent("m", "session.items", json.RawMessage(`{"session_id":"`+id+`","history":"`+id+`"}`))
	}
	// first@dup is an older copy of third's, and lost was abandoned.
	if want := []string{"first@new third@new", "first@old first@old", "ordinary@a ordinary@a"}; !slices.Equal(w.events, want) {
		t.Fatalf("events %q, want %q", w.events, want)
	}
}

func TestSubagentWatchAndFollowMoveWithASwitch(t *testing.T) {
	c, ld, w, conv := subagentFixture(t)
	ctx := t.Context()
	watch := func(agent string) {
		id := "first@" + agent
		if _, _, err := c.SubagentCall(ctx, nil, "m", "session.watch", id, json.RawMessage(`{"session_id":"`+id+`","since_seq":7}`)); err != nil {
			t.Fatal(err)
		}
	}
	watch("new")
	watch("old")
	if err := ld.Follow(ctx, "m", "first@new", true); err != nil {
		t.Fatal(err)
	}
	if !ld.Watched("m", "first@new") || !ld.Watched("m", "first@old") {
		t.Fatal("a watched subagent is not reported watched")
	}
	conv.Segments[2].State = "retired"
	conv.Segments = append(conv.Segments, logwire.Segment{ID: "s5", Ordinal: 5, MachineID: "m", SessionID: "fifth", State: "active"})
	w.missing["fifth@old"] = true
	*w.calls = nil
	c.rebindSubagents(ctx, conv, conv.Segments[4])
	got := slices.Sorted(slices.Values(*w.calls))
	want := []string{"follow false third@new", "follow true fifth@new", "session.unwatch first@old", "session.unwatch third@new", "session.watch fifth@new", "session.watch fifth@old"}
	if !slices.Equal(got, want) {
		t.Fatalf("switch did %q, want %q", got, want)
	}
	if _, history := w.replay["history"]; history || w.replay["session_id"] != "fifth@new" || w.replay["since_seq"] != 0 {
		t.Fatalf("replayed watch %v, want a fresh read of fifth@new", w.replay)
	}
	if ld.Watched("m", "first@old") {
		t.Fatal("a watch the new segment refused is kept")
	}
	// The binding decides whose events go out now.
	for _, id := range []string{"third@new", "fifth@new"} {
		c.NodeEvent("m", "session.items", json.RawMessage(`{"session_id":"`+id+`","history":"`+id+`"}`))
	}
	if want := []string{"first@new fifth@new"}; !slices.Equal(w.events, want) {
		t.Fatalf("events after the switch %q, want %q", w.events, want)
	}
	// Watching again where another segment now has it releases the first watch.
	*w.calls, w.missing["fifth@new"] = nil, true
	watch("new")
	if want := []string{"session.watch fifth@new", "session.watch third@new", "session.unwatch fifth@new"}; !slices.Contains(*w.calls, want[2]) {
		t.Fatalf("rewatch did %q, want %q released", *w.calls, want[2])
	}
	if _, _, err := c.SubagentCall(ctx, nil, "m", "session.unwatch", "first@new", json.RawMessage(`{"session_id":"first@new"}`)); err != nil {
		t.Fatal(err)
	}
	if err := ld.Follow(ctx, "m", "first@new", false); err != nil {
		t.Fatal(err)
	}
	if ld.Watched("m", "first@new") {
		t.Fatal("still watched after unwatch and unfollow")
	}
}
