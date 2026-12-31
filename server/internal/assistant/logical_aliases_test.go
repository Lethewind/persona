//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type logicalExecutionMemStore struct {
	*memStore
	logicalhistory.LogicalConversationStore
	convs     []db.LogicalConversation
	reads     atomic.Int64
	failReads atomic.Int64
}

func (m *logicalExecutionMemStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	for i := range m.convs {
		c := m.convs[i]
		if c.MachineID == machine && c.SessionID == session {
			return &c, nil
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				return &c, nil
			}
		}
	}
	return nil, nil
}

func (m *logicalExecutionMemStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	m.reads.Add(1)
	if m.failReads.Add(-1) >= 0 {
		return nil, errors.New("index unreadable")
	}
	out := make([]db.LogicalConversation, len(m.convs))
	copy(out, m.convs)
	return out, nil
}

// A physical fleet whose former entry was absorbed into the connected computer.
// No model, CLI, or network listener is involved.
type logicalAbsorbedDevices struct{ *aliasDevs }

func (d *logicalAbsorbedDevices) PhysicalAliases(id string) []string {
	out := []string{id, d.Canonical(id)}
	for from, to := range d.alias {
		if to == d.Canonical(id) {
			out = append(out, from)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
func (d *logicalAbsorbedDevices) Has(id string) bool { return d.fleetDevs.Has(d.Canonical(id)) }
func (d *logicalAbsorbedDevices) Session(machine, session string) (proto.Session, bool) {
	return d.fleetDevs.Session(d.Canonical(machine), session)
}
func (d *logicalAbsorbedDevices) Sessions(machine string) ([]proto.Session, bool) {
	return d.fleetDevs.Sessions(d.Canonical(machine))
}
func (d *logicalAbsorbedDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.fleetDevs.CallNode(ctx, d.Canonical(machine), method, raw)
}

func absorbedPair(t *testing.T) (*Service, *fakeHub, *db.DB, *logicalAbsorbedDevices) {
	t.Helper()
	s, f, st, _ := logicalPair(t, "codex")
	activatePair(t, st)
	raw := &logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"server": "connected"}}}
	raw.add("connected", "Computer")
	raw.setSessions("connected", []proto.Session{{SessionID: "side-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "claude", Rev: 100}, {SessionID: "target-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "codex", Rev: 100}, {SessionID: "coding-only", Cwd: "/code/repo", Agent: "claude", Rev: 1}})
	s.devs = logicalTestDevices(raw, s)
	s.logicalChanged() // direct test DB activation precedes the installed physical fleet
	return s, f, st, raw
}

func TestLogicalAbsorptionPreservesAuthorityAndLiveProjection(t *testing.T) {
	s, f, st, _ := absorbedPair(t)
	ctx := t.Context()
	machine, session, _, err := s.logicalCaller(ctx, "connected", "target-chat")
	if err != nil || machine != "server" || session != "side-chat" {
		t.Fatalf("active alias: %s/%s %v", machine, session, err)
	}
	if _, _, _, err = s.logicalCaller(ctx, "connected", "side-chat"); err == nil {
		t.Fatal("retired source escaped fencing through its new machine ID")
	}
	if _, handled, err := s.logicalCall(ctx, "connected", DeviceSessionItems, json.RawMessage(`{"session_id":"target-chat"}`)); !handled || err == nil {
		t.Fatal("physical alias exposed private segment")
	}
	if list, ok := s.devs.Sessions("connected"); !ok || len(list) != 1 || list[0].SessionID != "coding-only" {
		t.Fatalf("physical list leaked segments or dropped ordinary session: %+v %v", list, ok)
	}
	if list, ok := s.devs.Sessions("server"); !ok || len(list) != 1 || list[0].SessionID != "side-chat" {
		t.Fatalf("stable public list (must not duplicate ordinary session onto alias): %+v %v", list, ok)
	}
	summary, ok := s.devs.Summary("server")
	if !ok || summary.ID != "server" {
		t.Fatalf("public summary identity: %+v %v", summary, ok)
	}
	s.NodeEvent("connected", "session.items", json.RawMessage(`{"session_id":"target-chat","history":"h2","from_seq":0,"to_seq":1,"items":[{"id":"line1#0","seq":1,"role":"assistant","kind":"text","text":"live"}]}`))
	f.mu.Lock()
	projected := false
	for _, told := range f.told {
		if told.event != devicewire.EventNode {
			continue
		}
		var event devicewire.NodeEvent
		_ = json.Unmarshal(told.params, &event)
		projected = projected || event.MachineID == "server" && strings.Contains(string(event.Params), "segment:two:line1#0")
	}
	f.mu.Unlock()
	if !projected {
		t.Fatal("absorbed callback did not reach the public stream")
	}
	// Active approval routes recorded under the former physical identity remain
	// answerable, while source approvals cannot settle today's target turn.
	if err := st.PutConversationInteraction(ctx, "active", "server", "side-chat", "server", "target-chat", 2); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := s.logicalHistory().LogicalInteractionAnswer(ctx, "active", proto.Resolution{Dismiss: true}, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("active card: %v %v", called, err)
	}
	states := s.logicalHistory().LogicalProjectStates(devicewire.States{Machines: []devicewire.State{{Machine: proto.Machine{ID: "connected"}, Connected: true}}, Absorbed: map[string]string{"server": "connected"}})
	if len(states.Machines) != 2 || states.Machines[1].Machine.ID != "server" || states.Machines[1].TransportFor != "connected" || states.Absorbed["server"] != "connected" {
		t.Fatalf("retained root transport: %+v", states)
	}
}

func TestLogicalAbsorptionKeepsDurableHistorySourceKeys(t *testing.T) {
	s, hub, st, raw := absorbedPair(t)
	rt := &historyRuntime{history: "h2", items: []proto.Item{{ID: "line1#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "persisted after reconnect"}}}
	raw.machines["connected"].call = func(method string, params json.RawMessage) (any, error) {
		switch method {
		case DeviceSessionItems:
			var p historyParams
			_ = json.Unmarshal(params, &p)
			if p.SessionID != "target-chat" {
				return nil, errors.New("retired fake source is offline")
			}
			return rt.page("connected", params)
		case DeviceAssistantHandoff:
			return map[string]any{"summary": "source summary"}, nil
		}
		return map[string]any{}, nil
	}
	// Production BusHub.DeviceCall uses the configured physical devices. This
	// fixture's Hub is separate; wire it to the same fake physical transport.
	for _, method := range []string{DeviceSessionItems, DeviceAssistantHandoff} {
		hub.answerNode(method, func(machine string, params json.RawMessage) (any, error) {
			return raw.CallNode(t.Context(), machine, method, params)
		})
	}
	s.NodeEvent("connected", "session.items", json.RawMessage(`{"session_id":"target-chat","items":[]}`))
	if !s.historyDirty(searchKey{"server", "target-chat"}) {
		t.Fatal("source-key history did not receive the synchronization hint")
	}
	s.historySweep(t.Context(), st)
	h, err := st.ConversationHistory(t.Context(), "server", "target-chat")
	if err != nil || h == nil || h.History != "h2" {
		t.Fatalf("lost original source coverage: %+v %v", h, err)
	}
	if h, err := st.ConversationHistory(t.Context(), "connected", "target-chat"); err != nil || h != nil {
		t.Fatalf("duplicated durable history under absorbed identity: %+v %v", h, err)
	}
	if !s.sameMachine("server", "connected") {
		t.Fatal("logical transport root overrode physical provider scope equivalence")
	}
}

func TestLogicalAbsorptionFailsClosedOnConflictingRootsAndDeletion(t *testing.T) {
	s, _, st, _ := absorbedPair(t)
	ctx := t.Context()
	if err := st.AdoptConversation(ctx, "connected", "target-chat", "conflicting-root", "codex", "h3"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.logicalCaller(ctx, "connected", "target-chat"); !errors.Is(err, db.ErrConversationEpoch) {
		t.Fatalf("conflicting roots granted authority: %v", err)
	}
	s.logicalChanged()
	if _, ok := s.devs.Session("connected", "target-chat"); ok {
		t.Fatal("conflicting physical session became public")
	}
	for _, row := range []deletedConversation{{Machine: "server", ID: "deleted-chat"}, {Machine: "server", ID: "hidden-segment", Hidden: true}} {
		raw, _ := json.Marshal(row)
		if err := st.PutConversationDeletion(ctx, row.Machine, row.ID, raw); err != nil {
			t.Fatal(err)
		}
		if err := s.conversationAvailable(ctx, "connected", row.ID); err == nil {
			t.Fatal("absorbed callback resurrected deleted conversation")
		}
	}
	if _, err := s.deletedConversationRows(ctx); err != nil {
		t.Fatal(err)
	} // refresh after the single-row refusals, before the list
	rows := s.deletionRows(ctx, "connected", []proto.Session{{SessionID: "deleted-chat", Assistant: true}, {SessionID: "hidden-segment", Assistant: true}}, true)
	if len(rows) != 1 || !rows[0].IsDeleted() || rows[0].MachineID != "connected" {
		t.Fatalf("deletion projection after absorption: %+v", rows)
	}
}

func TestLogicalTransportProjectionDoesNotInventPhysicalReachability(t *testing.T) {
	s, _, st, _ := historyFixture(t)
	ctx := t.Context()
	for _, p := range []struct{ root, source, target, session string }{{"a-public", "a-source", "connected", "first-target"}, {"z-public", "z-source", "a-public", "second-target"}} {
		if err := st.AdoptConversation(ctx, p.root, p.source, p.source, "claude", "history"); err != nil {
			t.Fatal(err)
		}
		if err := st.BeginConversationSwitch(ctx, p.root, p.source, db.ConversationSwitch{OperationID: "switch", ExpectedEpoch: 1, SourceSegment: p.source, Request: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
		if err := st.PrepareConversationSegment(ctx, p.root, p.source, "switch", logwire.Segment{ID: p.session, MachineID: p.target, SessionID: p.session, Engine: "codex"}, db.SegmentRoute{}, 1); err != nil {
			t.Fatal(err)
		}
		if err := st.ActivateConversationSegment(ctx, p.root, p.source, "switch", 1); err != nil {
			t.Fatal(err)
		}
	}
	s.logicalChanged()
	states := s.logicalHistory().LogicalProjectStates(devicewire.States{Machines: []devicewire.State{{Machine: proto.Machine{ID: "connected"}, Connected: true}, {Machine: proto.Machine{ID: "a-public"}, Connected: false}}})
	for _, state := range states.Machines {
		if state.Machine.ID == "a-public" && !state.Connected {
			t.Fatal("retained public root did not reach its own connected target")
		}
		if state.Machine.ID == "z-public" && state.Connected {
			t.Fatal("another logical root's projected connection impersonated an offline physical target")
		}
	}
}

// aliasRootsFixture is one computer whose id former was absorbed by current. "root" is registered under registered and
// runs in the private segment "segment"; "other" is a root under former, which keeps former a listed machine; "split"
// names a different root under each id.
func aliasRootsFixture(t *testing.T, registered string) (*Service, *logicalExecutionMemStore) {
	t.Helper()
	root := func(machine, session string, segments ...logwire.Segment) db.LogicalConversation {
		return db.LogicalConversation{MachineID: machine, SessionID: session, Epoch: int64(len(segments)), Segments: segments}
	}
	st := &logicalExecutionMemStore{memStore: &memStore{}, convs: []db.LogicalConversation{
		root(registered, "root", placeholderSegment("one", 1, registered, "root", "claude", "retired"), placeholderSegment("two", 2, "current", "segment", "claude", "active")),
		root("former", "other", placeholderSegment("three", 1, "current", "other", "claude", "active")),
		root("former", "split", placeholderSegment("four", 1, "former", "split-former", "claude", "active")),
		root("current", "split", placeholderSegment("five", 1, "current", "split-current", "claude", "active")),
	}}
	raw := &logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"former": "current"}}}
	raw.add("current", "Computer")
	var rows []proto.Session
	for _, id := range []string{"segment", "other", "split-former", "split-current"} {
		rows = append(rows, proto.Session{SessionID: id, Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "claude", Status: proto.StatusWorking, Rev: 1})
	}
	rows[1].Status = proto.StatusIdle // "other" can be deleted
	raw.setSessions("current", rows)
	f := newFakeHub()
	f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "current", []string{"current", "former"}
	f.devices = []Device{{ID: "current", Name: "Computer", Home: "/home/u", Online: true}, {ID: "former", Name: "Computer", Home: "/home/u", Online: true}}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	s.devs = logicalTestDevices(raw, s)
	s.logicalChanged()
	return s, st
}

func TestLogicalAliasReadsTheSessionOfOneRoot(t *testing.T) {
	for _, registered := range []string{"former", "current"} {
		s, st := aliasRootsFixture(t, registered)
		s.logicalHistory().RefreshLogicalIndex()
		for _, machine := range []string{"former", "current"} {
			t.Run(registered+" through "+machine, func(t *testing.T) {
				row, ok, err := fetchSession(t.Context(), s, machine, "root") // session.get
				if err != nil || !ok || row.MachineID != registered || row.SessionID != "root" || row.Status != proto.StatusWorking || row.State != proto.StateWorking {
					t.Errorf("session.get: %s/%s %s %s %v %v", row.MachineID, row.SessionID, row.Status, row.State, ok, err)
				}
				if _, ok, _ := fetchSession(t.Context(), s, machine, "segment"); ok {
					t.Error("session.get read a private segment")
				}
				if _, ok, err := fetchSession(t.Context(), s, machine, "split"); ok || !errors.Is(err, db.ErrConversationEpoch) {
					t.Errorf("session.get of conflicting roots: %v %v", ok, err)
				}
				reads := st.reads.Load()
				if row, ok := s.logicalHistory().NodeSessionNoDB(machine, "root"); !ok || row.MachineID != registered || row.SessionID != "root" || row.Status != proto.StatusWorking {
					t.Errorf("NodeSessionNoDB: %s/%s %s %v", row.MachineID, row.SessionID, row.Status, ok)
				}
				for _, id := range []string{"segment", "split"} {
					if row, ok := s.logicalHistory().NodeSessionNoDB(machine, id); ok {
						t.Errorf("NodeSessionNoDB read %s: %+v", id, row)
					}
				}
				if got := st.reads.Load(); got != reads {
					t.Errorf("NodeSessionNoDB read the store: %d -> %d", reads, got)
				}
			})
		}
		if _, ok := s.session(t.Context(), "elsewhere", "root"); ok {
			t.Error("another computer read the root")
		}
	}
}

// What is saved for a conversation keeps the id its root is registered under, whichever id found it.
func TestLogicalAliasKeepsTheRegisteredMachine(t *testing.T) {
	ctx := t.Context()
	for _, registered := range []string{"former", "current"} {
		s, _ := aliasRootsFixture(t, registered)
		if got := s.conversationMachine(ctx, "root", ""); got != registered {
			t.Errorf("registered as %s, resolved without an id: %q", registered, got)
		}
		for _, same := range []struct {
			session, a, b string
			want          bool
		}{{"root", "former", "current", true}, {"root", "former", "elsewhere", false}, {"root", "former", "", false},
			{"split", "former", "current", false}, {"rootless", "former", "current", false}, {"rootless", "former", "former", true}} {
			if s.sameConversationMachine(same.session, same.a, same.b) != same.want || s.sameConversationMachine(same.session, same.b, same.a) != same.want {
				t.Errorf("%s on %q and %q: want %v", same.session, same.a, same.b, same.want)
			}
		}
		for _, machine := range []string{"former", "current"} {
			if got := s.confirmedMainMachine(ctx, Settings{Main: "root", MachineID: machine}); got != registered {
				t.Errorf("main registered as %s, assistant on %s: confirmed on %q", registered, machine, got)
			}
			if got, _, ok := s.findSession(ctx, "root", machine); !ok || got != registered {
				t.Errorf("registered as %s, found through %s: %q %v", registered, machine, got, ok)
			}
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID, v.MainMachineID = "root", machine, "" })
			if !s.models().KeepsPickOn(ctx, "root", "former") || !s.models().KeepsPickOn(ctx, "root", "current") || s.models().KeepsPickOn(ctx, "root", "elsewhere") {
				t.Errorf("main registered as %s, assistant on %s: pick refused", registered, machine)
			}
			setSettings(t, s, func(v *Settings) { v.Main, v.MainMachineID = "split", machine })
			if former, current := s.models().KeepsPickOn(ctx, "split", "former"), s.models().KeepsPickOn(ctx, "split", "current"); former != (machine == "former") || current != (machine == "current") {
				t.Errorf("main on %s's conflicting root: former %v, current %v", machine, former, current)
			}
		}
		// On a third computer, the one root its two ids answer to is no second copy.
		if got := s.confirmedMainMachine(ctx, Settings{Main: "root", MachineID: "elsewhere"}); got != registered {
			t.Errorf("main registered as %s, assistant elsewhere: confirmed on %q", registered, got)
		}
	}
	s, st := aliasRootsFixture(t, "former")
	st.failReads.Store(2) // naming the computer and finding the root; the reads after them succeed
	s.logicalChanged()
	var refusal *i18n.Message
	if err := s.deleteConversation(ctx, "former", "other"); !errors.As(err, &refusal) || refusal.Key != "assistant-conversation_delete.err_unreadable" {
		t.Fatalf("deleted without knowing the root: %v", err)
	}
	if rows, err := s.deletedConversationsSnapshot(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("a refused deletion was kept: %v %v", rows, err)
	}
	st.failReads.Store(100)
	s.logicalChanged()
	reads := st.reads.Load()
	if s.sameConversationMachine("other", "former", "current") || st.reads.Load() != reads+1 {
		t.Fatalf("compared ids without the index, or read it %d times", st.reads.Load()-reads)
	}
	st.failReads.Store(0)
	s.logicalChanged()
	if err := s.deleteConversation(ctx, "current", "other"); err != nil {
		t.Fatal(err)
	}
	if row, ok, err := s.deletedConversation(ctx, "former", "other"); err != nil || !ok || row.Machine != "former" {
		t.Fatalf("deletion kept under %q: %v %v", row.Machine, ok, err)
	}
}

// absorbFormerServer makes s's fleet the one computer server, which rows run on and whose id former-server it absorbed.
func absorbFormerServer(s *Service, f *fakeHub, rows []proto.Session) {
	raw := &logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"former-server": "server"}}}
	raw.add("server", "Computer").call = func(method string, params json.RawMessage) (any, error) {
		return f.DeviceCall(context.Background(), DeviceCall{Device: "server", Method: method, Params: params})
	}
	raw.setSessions("server", rows)
	f.mu.Lock()
	f.devices = []Device{{ID: "server", Name: "Computer", Home: "/home/u", Online: true}, {ID: "former-server", Name: "Computer", Home: "/home/u", Online: true}}
	f.mu.Unlock()
	s.devs = logicalTestDevices(raw, s)
	s.logicalChanged()
}

// aliasPickFixture is the computer server, which absorbed former-server, whose new messages run on the launcher gw unless
// a conversation has a pick. "main" and "sup" are registered under registered; "other" keeps former-server listed.
func aliasPickFixture(t *testing.T, registered string) *Service {
	t.Helper()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	var rows []proto.Session
	st := &logicalExecutionMemStore{memStore: &memStore{}}
	for id, machine := range map[string]string{"main": registered, "sup": registered, "other": "former-server"} {
		rows = append(rows, proto.Session{SessionID: id, Cwd: "/home/u/.persona/assistant", Assistant: true, Launcher: "claude", Status: proto.StatusIdle, Rev: 1})
		st.convs = append(st.convs, db.LogicalConversation{MachineID: machine, SessionID: id, Epoch: 1, Segments: []logwire.Segment{placeholderSegment(id, 1, machine, id, "claude", "active")}})
	}
	f.setSessions("server", rows...)
	s := newServiceOn(t, f, st)
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example", Model: "m1"}})
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.gw"})
	absorbFormerServer(s, f, rows)
	return s
}

// The model picked for a conversation is the one its next message runs on, whichever ids of its computer the root, the
// settings, the pick and the message use.
func TestLogicalAliasSendsOnThePickedModel(t *testing.T) {
	ids := []string{"former-server", "server"}
	runs := func(t *testing.T, step, launcher, model, effort string, p map[string]any, err error) {
		t.Helper()
		if err != nil || p["launcher"] != launcher || p["model"] != model || p["effort"] != effort {
			t.Errorf("%s: launcher %v, model %v, effort %v, %v; want %s %s %s", step, p["launcher"], p["model"], p["effort"], err, launcher, model, effort)
		}
	}
	for _, registered := range ids {
		for _, route := range ids {
			for _, client := range ids {
				t.Run("root "+registered+", settings "+route+", client "+client, func(t *testing.T) {
					s, ctx := aliasPickFixture(t, registered), t.Context()
					setSettings(t, s, func(v *Settings) { v.Main, v.MachineID, v.MainMachineID = "main", route, route })
					put := func(machine, body string) {
						t.Helper()
						if r := putPick(t, s, "main", `{"machine_id":"`+machine+`",`+body+`}`); r.Code != http.StatusOK {
							t.Fatalf("PUT %s through %s: %d %s", body, machine, r.Code, r.Body)
						}
					}
					send := func(machine string) (map[string]any, error) {
						return s.SendParams(ctx, SendParams{MachineID: machine, SessionID: "main", Lang: "en", Params: map[string]any{"text": "hi"}})
					}
					put(client, `"launcher":"claude","model":"opus","effort":"high"`)
					for _, machine := range append([]string{client}, ids...) {
						p, err := send(machine)
						runs(t, "picked, sent through "+machine, "claude", "opus", "high", p, err)
					}
					if p, ok := s.models().ModelPickOf(ctx, route, "main"); !ok || p.Model != "opus" || p.MachineID != route {
						t.Errorf("clearing the main conversation would lose the pick: %+v %v", p, ok)
					}
					if _, ok := s.models().ModelPickOf(ctx, "elsewhere", "main"); ok {
						t.Error("another computer took the pick")
					}
					put(client, `"change":"effort","effort":"low"`)
					p, err := send(client)
					runs(t, "effort changed", "claude", "opus", "low", p, err)
					for _, machine := range ids {
						effort := map[string]string{"former-server": "medium", "server": "high"}[machine]
						release, commit, err := s.models().BeginPickEffort(ctx, machine, json.RawMessage(`{"session_id":"main","effort":"`+effort+`"}`))
						if err != nil {
							t.Fatal(err)
						}
						commit()
						release()
						p, err = send(client)
						runs(t, "session.modes through "+machine, "claude", "opus", effort, p, err)
					}
					put(client, `"pinned":true`)
					for _, machine := range ids { // picking again keeps the pin
						put(machine, `"launcher":"claude","model":"opus"`)
						picks, _ := s.models().ModelPicksSet()
						if !s.models().ConversationPinned(ctx, "former-server", "main") || !s.models().ConversationPinned(ctx, "server", "main") ||
							s.models().ConversationPinned(ctx, "elsewhere", "main") || !s.models().PinnedPicks(ctx, "main", nil, picks)["main"] {
							t.Errorf("picked again through %s: no longer pinned", machine)
						}
					}
				})
			}
		}
	}
	for _, registered := range ids { // a conversation whose recorded owner uses either id, reached without one
		for _, owner := range ids {
			for _, client := range ids {
				s := aliasPickFixture(t, registered)
				setSettings(t, s, func(v *Settings) {
					v.Main, v.MachineID, v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "main", "server", "sup", owner
				})
				if r := putPick(t, s, "sup", `{"machine_id":"`+client+`","launcher":"claude","model":"opus","effort":"high"}`); r.Code != http.StatusOK {
					t.Fatalf("PUT: %d %s", r.Code, r.Body)
				}
				machine := s.conversationMachine(t.Context(), "sup", "")
				if machine != registered {
					t.Errorf("root %s, owner %s: found on %s", registered, owner, machine)
				}
				p := map[string]any{"text": "hi"}
				err := s.models().ApplyRelay(t.Context(), machine, "sup", "", false, false, p)
				runs(t, "relay, root "+registered+", owner "+owner+", picked through "+client, "claude", "opus", "high", p, err)
			}
		}
	}
}

// Once the main conversation was switched, its pick is kept on the active segment: both ids write and read that one.
func TestLogicalAliasPicksForTheActiveSegment(t *testing.T) {
	ids := []string{"former-server", "server"}
	for _, registered := range ids {
		for _, route := range ids {
			s, f, d, _ := historyFixture(t)
			ctx := t.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(d.AdoptConversation(ctx, registered, "main-chat", "one", "claude", "h-one"))
			must(d.AdoptConversation(ctx, "former-server", "other", "other-one", "claude", "h-other"))
			must(d.BeginConversationSwitch(ctx, registered, "main-chat", db.ConversationSwitch{OperationID: "op", ExpectedEpoch: 1, SourceSegment: "one", Request: json.RawMessage(`{}`)}))
			segment := placeholderSegment("two", 0, "server", "active-chat", "claude", "")
			segment.SourceHistory, segment.Launcher, segment.Model = "h-two", "claude", "sonnet"
			must(d.PrepareConversationSegment(ctx, registered, "main-chat", "op", segment, db.SegmentRoute{}, 0))
			must(d.ActivateConversationSegment(ctx, registered, "main-chat", "op", 1))
			must(d.ResolveConversationSwitch(ctx, registered, "main-chat", "op", "accepted", ""))
			f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
				return devicewire.SegmentTarget{Registered: true, Engine: "claude", SupervisionPolicy: true, Prepare: true}, nil
			})
			for launcher, purpose := range map[string]string{"gw": "assistant", "gwmain": models.PurposeMain} {
				putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: launcher, BaseURL: "https://gw.example", Model: "m1"}})
				setModel(t, s, purpose, ModelBinding{Provider: "launcher." + launcher})
			}
			setSettings(t, s, func(v *Settings) { v.MachineID, v.MainMachineID = route, route })
			absorbFormerServer(s, f, []proto.Session{{SessionID: "active-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "claude", Launcher: "claude", Status: proto.StatusIdle, Rev: 1}})
			for client, model := range map[string]string{"former-server": "opus", "server": "haiku"} {
				step := "root " + registered + ", settings " + route + ", client " + client
				if r := putPick(t, s, "main-chat", `{"machine_id":"`+client+`","launcher":"claude","model":"`+model+`","effort":"high"}`); r.Code != http.StatusOK {
					t.Errorf("%s: PUT %d %s", step, r.Code, r.Body)
					continue
				}
				c, err := d.LogicalConversation(ctx, registered, "main-chat")
				must(err)
				if a, _ := c.Active(); a.Model != model || a.Effort != "high" {
					t.Errorf("%s: segment kept %s %s", step, a.Model, a.Effort)
				}
				for _, machine := range ids {
					if p, ok := s.models().ModelPickOf(ctx, machine, "main-chat"); !ok || p.Model != model || p.MachineID != machine {
						t.Errorf("%s: read through %s: %+v %v", step, machine, p, ok)
					}
					p, err := s.SendParams(ctx, SendParams{MachineID: machine, SessionID: "main-chat", Lang: "en", Params: map[string]any{"text": "hi"}})
					if err != nil || p["launcher"] != "claude" || p["model"] != model || p["effort"] != "high" {
						t.Errorf("%s: sent through %s: %v %v %v %v", step, machine, p["launcher"], p["model"], p["effort"], err)
					}
				}
			}
			must(s.models().ResetConversationPick(ctx, "main-chat"))
			c, err := d.LogicalConversation(ctx, registered, "main-chat")
			must(err)
			if a, _ := c.Active(); a.Launcher != "gwmain" || a.Model != "" || a.Effort != "" {
				t.Errorf("root %s, settings %s: reset to %q %q %q, not to the main conversation's default", registered, route, a.Launcher, a.Model, a.Effort)
			}
		}
	}
}

// Switch all models marks a conversation as following the defaults under one id; its next message may use the other.
func TestLogicalAliasFollowsTheDefaults(t *testing.T) {
	for _, marked := range []string{"former-server", "server"} {
		s, ctx := aliasPickFixture(t, "former-server"), t.Context()
		if err := s.store().PutSetting(ctx, models.FollowDefaultsKey, map[string]map[string]string{"main": {"machine_id": marked, "at": "2026-12-01T00:00:00Z"}}); err != nil {
			t.Fatal(err)
		}
		if !s.models().FollowsDefaults(ctx, "former-server", "main") || !s.models().FollowsDefaults(ctx, "server", "main") || s.models().FollowsDefaults(ctx, "elsewhere", "main") {
			t.Errorf("marked on %s: the ids of its computer disagree", marked)
		}
	}
}

// The model command in a chat changes and resets a pick made through either id, naming the conversation by either id. A
// pick whose version an older server kept under the id it was made with (legacy) is no conflict.
func TestLogicalAliasResetsThePickFromAChat(t *testing.T) {
	ids := []string{"former-server", "server"}
	for _, registered := range ids {
		for _, client := range ids {
			for _, target := range ids {
				for _, legacy := range []bool{false, true} {
					t.Run(fmt.Sprintf("root %s, picked through %s, command on %s, legacy %v", registered, client, target, legacy), func(t *testing.T) {
						s, f, d, _ := historyFixture(t)
						ctx := t.Context()
						putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example", Model: "m1"}})
						setModel(t, s, "assistant", ModelBinding{Provider: "launcher.gw"})
						for _, root := range [][2]string{{registered, "side-chat"}, {"former-server", "other"}} {
							if err := d.AdoptConversation(ctx, root[0], root[1], "seg-"+root[1], "claude", "h-"+root[1]); err != nil {
								t.Fatal(err)
							}
						}
						absorbFormerServer(s, f, []proto.Session{{SessionID: "side-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "claude", Launcher: "gw", Status: proto.StatusIdle, Rev: 1}})
						pick := func() {
							t.Helper()
							if r := putPick(t, s, "side-chat", `{"machine_id":"`+client+`","launcher":"gw","model":"m1","effort":"high"}`); r.Code != http.StatusOK {
								t.Fatalf("PUT: %d %s", r.Code, r.Body)
							}
						}
						if legacy {
							book, err := json.Marshal(map[string]models.ModelPick{"side-chat": {MachineID: client, Launcher: "gw", Model: "m1", Effort: "high", At: time.Now().UTC(), Source: assistantwire.ModelPickSourceApp}})
							if err != nil {
								t.Fatal(err)
							}
							for range 3 {
								if err := d.PutOriginalConversationPick(ctx, client, "side-chat", book, nil); err != nil {
									t.Fatal(err)
								}
							}
						} else {
							pick()
						}
						messages := 0
						command := func(q assistantwire.ChatModelSwitchReq, model, effort string) {
							t.Helper()
							messages++
							q.Target, q.MessageID = botTarget{Kind: targetPersona, MachineID: target, SessionID: "side-chat"}, assistantwire.ChatMessageID(fmt.Sprintf("message-%d", messages))
							for range 2 { // a redelivered command answers the same
								if got, err := (larkHost{channelData: channelData{s: s}}).SwitchSessionModel(ctx, q); err != nil || got.Outcome != assistantwire.ChatSwitched {
									t.Fatalf("command %d: %+v %v", messages, got, err)
								}
							}
							picks, _ := s.models().ModelPicksSet()
							if p := picks["side-chat"]; p.Model != model || p.Effort != effort {
								t.Fatalf("command %d left %+v, want %q %q", messages, picks["side-chat"], model, effort)
							}
						}
						reset := assistantwire.ChatModelSwitchReq{Reset: true}
						command(reset, "", "")
						pick()
						command(assistantwire.ChatModelSwitchReq{Patch: assistantwire.ChatModelPatch{Effort: "low"}}, "m1", "low")
						command(reset, "", "")
						pick()
						command(reset, "", "")
					})
				}
			}
		}
	}
}

// The preview counts what the deletion removes, through either id of the computer.
func TestLogicalAliasPreviewsTheDeletion(t *testing.T) {
	for _, registered := range []string{"former-server", "server"} {
		for _, machine := range []string{"former-server", "server"} {
			s, f, d, _ := historyFixture(t)
			for _, root := range [][2]string{{registered, "side-chat"}, {"former-server", "other"}} {
				if err := d.AdoptConversation(t.Context(), root[0], root[1], "seg-"+root[1], "claude", "h-"+root[1]); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := d.CreateAssistantPage(t.Context(), db.NewAssistantPage{ID: "pg_0000000000000001", Title: "Page", OwnerKind: "conversation", OwnerMachine: registered, OwnerRef: "side-chat", View: json.RawMessage(`{}`), CreatedMachine: registered, CreatedSession: "side-chat", At: time.Now()}); err != nil {
				t.Fatal(err)
			}
			absorbFormerServer(s, f, []proto.Session{{SessionID: "side-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Rev: 1}})
			w := serve(s, "GET", "/api/v1/assistant/conversations/side-chat/delete-preview?machine_id="+machine, "")
			if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"dashboard_count":1}` {
				t.Errorf("root %s, preview through %s: %d %s", registered, machine, w.Code, w.Body)
			}
			if err := s.deleteConversation(t.Context(), machine, "side-chat"); err != nil {
				t.Fatal(err)
			}
			if left, err := d.CountConversationAssistantPages(t.Context(), registered, "side-chat"); err != nil || left != 0 {
				t.Errorf("root %s, deleted through %s: %d left, %v", registered, machine, left, err)
			}
		}
	}
}
