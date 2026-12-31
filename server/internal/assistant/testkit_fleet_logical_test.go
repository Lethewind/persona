package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/logicalhistorytest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/sharedresources"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// agyTurn is a conversation switched from Claude Code (segment one, frozen at line 6) to agy (segment two, from
// offset 6), whose Antigravity companion pages its transcript as the runtime SDK does (historyRuntime.sdkEnd).
// While a turn runs the companion numbers the turn's live steps itself; when the turn ends agy's export replaces
// them with fewer steps under a new history (renumber), so a cursor taken during the turn lies past the new end.
type agyTurn struct {
	s   *Service
	f   *fakeHub
	d   *db.DB
	agy *historyRuntime
}

var (
	// agyLiveSteps is the turn as the companion streams it: one step per thought, tool call, tool result and message.
	agyLiveSteps = []proto.Item{
		{ID: "step1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "When does the ferry leave?"},
		{ID: "step2", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "Look up the timetable."},
		{ID: "step3", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolName: "WebSearch", ToolUseID: "call1"},
		{ID: "step4", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call1", Text: "09:00, 13:00"},
		{ID: "step5", Seq: 5, Role: "assistant", Kind: proto.KindThinking, Text: "Check the way back."},
		{ID: "step6", Seq: 6, Role: "assistant", Kind: proto.KindToolUse, ToolName: "WebSearch", ToolUseID: "call2"},
		{ID: "step7", Seq: 7, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call2", Text: "17:00"},
		{ID: "step8", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "LiveDraftWord: the ferry leaves at nine"},
	}
	// agyExportedSteps is the same turn in agy's export, in fewer steps.
	agyExportedSteps = []proto.Item{
		{ID: "step1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "When does the ferry leave?"},
		{ID: "step2", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "WebSearch", ToolUseID: "call1"},
		{ID: "step3", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call1", Text: "09:00, 13:00"},
		{ID: "step4", Seq: 4, Role: "assistant", Kind: proto.KindThinking, Text: "Look up the timetable and the way back."},
		{ID: "step5", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "ExportWord: the ferry leaves at nine"},
	}
)

func agyTurnFixture(t *testing.T) *agyTurn {
	t.Helper()
	s, f, d, _ := logicalPair(t, "agy")
	claude := &historyRuntime{history: "h1", items: []proto.Item{
		{ID: "c1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Plan the island trip"},
		{ID: "c6", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Here is the plan"},
	}}
	agy := &historyRuntime{history: "h2", sdkEnd: true, items: agyLiveSteps}
	f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.SessionID == "target-chat" {
			return agy.page(machine, raw)
		}
		return claude.page(machine, raw)
	})
	f.answerNode("session.watch", func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
	activatePair(t, d)
	return &agyTurn{s: s, f: f, d: d, agy: agy}
}

// read is a reader's next page after its cursor, on the path the apps and the search index take.
func (x *agyTurn) read(t *testing.T, after int) historyPage {
	t.Helper()
	var page historyPage
	params := map[string]any{"session_id": "side-chat", "after_seq": after, "lazy_images": true}
	if err := x.s.call(t.Context(), "server", DeviceSessionItems, params, &page); err != nil {
		t.Fatalf("read after %d: %v", after, err)
	}
	return page
}

// renumber ends the turn: agy's export replaces the live steps under a new history, and the node lists the
// rewritten transcript with a new rev.
func (x *agyTurn) renumber() {
	x.agy.mu.Lock()
	x.agy.history, x.agy.items = "h2:export", agyExportedSteps
	x.agy.mu.Unlock()
	x.f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Agent: "claude", Rev: 100},
		proto.Session{SessionID: "target-chat", Assistant: true, Agent: "agy", Rev: 101})
}

func (x *agyTurn) searchHits(t *testing.T, word string) int {
	t.Helper()
	rows, err := x.d.SearchAssistantItems(t.Context(), []string{"server"}, []string{"side-chat"}, searchtext.Words(word), 10)
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

// lastWatch is the params of the last session.watch the node got.
func (x *agyTurn) lastWatch(t *testing.T) map[string]any {
	t.Helper()
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	for i := len(x.f.calls) - 1; i >= 0; i-- {
		if x.f.calls[i].Method == "session.watch" {
			var p map[string]any
			if err := json.Unmarshal(x.f.calls[i].Params, &p); err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	t.Fatal("the node got no session.watch")
	return nil
}

// event hands the node's session.items event to the manager and returns what reached the apps, if anything.
func (x *agyTurn) event(t *testing.T, raw string) (historyPage, bool) {
	t.Helper()
	x.f.mu.Lock()
	x.f.told = nil
	x.f.mu.Unlock()
	x.s.NodeEvent("server", "session.items", json.RawMessage(raw))
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	for _, sent := range x.f.told {
		var e devicewire.NodeEvent
		if sent.event != devicewire.EventNode || json.Unmarshal(sent.params, &e) != nil || e.Event != "session.items" {
			continue
		}
		var page struct {
			SessionID string `json:"session_id"`
			historyPage
		}
		if err := json.Unmarshal(e.Params, &page); err != nil {
			t.Fatal(err)
		}
		if e.MachineID == "server" && page.SessionID == "side-chat" {
			return page.historyPage, true
		}
	}
	return historyPage{}, false
}

func logicalPair(t *testing.T, engine string, source ...string) (*Service, *fakeHub, *db.DB, *db.LogicalConversation) {
	t.Helper()
	s, f, d, _ := historyFixture(t, func(string, ...any) {})
	src := "claude"
	if len(source) > 0 {
		src = source[0]
	}
	ctx := t.Context()
	for _, method := range []string{"assistant.segment.restore", "assistant.segment.retire"} {
		f.answerNode(method, func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
	}
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Agent: src, Rev: 100}, proto.Session{SessionID: "target-chat", Assistant: true, Agent: engine, Rev: 100})
	if err := d.AdoptConversation(ctx, "server", "side-chat", "one", src, "h1"); err != nil {
		t.Fatal(err)
	}
	p, _ := json.Marshal(convswitch.LogicalSwitchRequest{OperationID: "operation", ExpectedEpoch: 1, MachineID: "server", Launcher: engine, Model: "target-model", Effort: "medium"})
	mustDo(t, d.BeginConversationSwitch(ctx, "server", "side-chat", db.ConversationSwitch{OperationID: "operation", ExpectedEpoch: 1, SourceSegment: "one", Request: p}))
	if err := d.PutConversationHandoff(ctx, "server", "side-chat", "operation", json.RawMessage(`{"summary":"fake source summary","recent":[{"role":"user","text":"same conversation"}]}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.PrepareConversationSegment(ctx, "server", "side-chat", "operation", logicalFixtureTarget(engine), db.SegmentRoute{}, 6); err != nil {
		t.Fatal(err)
	}
	c, err := d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	return s, f, d, c
}

func logicalFixtureTarget(engine string) logwire.Segment {
	return logwire.Segment{ID: "two", MachineID: "server", SessionID: "target-chat", Engine: engine, SourceHistory: "h2", Launcher: engine, Model: "target-model", Effort: "medium"}
}

func activatePair(t *testing.T, d *db.DB) *db.LogicalConversation {
	t.Helper()
	ctx := t.Context()
	if err := d.ActivateConversationSegment(ctx, "server", "side-chat", "operation", 1); err != nil {
		t.Fatal(err)
	}
	c, err := d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func logicalSummaryTestTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := logicalhistory.SummaryTimeout
	logicalhistory.SummaryTimeout = d
	t.Cleanup(func() { logicalhistory.SummaryTimeout = old })
}

type mainHandoff = logicalhistorytest.MainHandoff

func logicalSummaryTestHandoff() mainHandoff {
	return mainHandoff{Recent: []struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}{{Role: "user", Text: "fake recent turn"}}}
}

// machineFallbackTestRig sets up a multi-machine conversation-switch fixture backed by real Postgres,
// with configurable per-machine online status, work-machine flags, SupervisionPolicy support, and
// persisted Postgres ConversationHistory.
type machineFallbackTestRig struct {
	*conversationSwitchTestRig
	mu               sync.Mutex
	online           map[string]bool
	workMachines     map[string]bool
	supervisionOK    map[string]bool
	sends            []DeviceCall
	closed           []string
	preparedByTarget map[string]string
}

func newMachineFallbackRig(t *testing.T) *machineFallbackTestRig {
	t.Helper()
	base := newConversationSwitchTestRig(t)
	r := &machineFallbackTestRig{
		conversationSwitchTestRig: base,
		online:                    map[string]bool{"server": true, "backup-a": true, "backup-b": true, "work-pc": true},
		workMachines:              map[string]bool{"work-pc": true},
		supervisionOK:             map[string]bool{"server": true, "backup-a": true, "backup-b": true, "work-pc": true},
		preparedByTarget:          map[string]string{},
	}

	base.f.mu.Lock()
	base.f.hello.Assistant.Machines = []string{"server", "backup-a", "backup-b", "work-pc"}
	base.f.hello.Assistant.WorkMachines = []string{"work-pc"}
	for _, id := range []string{"server", "backup-a", "backup-b", "work-pc"} {
		if _, ok := base.f.sessions[id]; !ok {
			base.f.sessions[id] = []proto.Session{}
		}
	}
	base.f.mu.Unlock()
	r.syncDevices()

	// Offline machines reject direct node RPCs with apierr.ErrOffline.
	checkOnline := func(machine string) error {
		r.mu.Lock()
		on := r.online[machine]
		r.mu.Unlock()
		if !on {
			return apierr.ErrOffline
		}
		return nil
	}

	base.f.answerNode("assistant.segment.check", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		engine := "codex"
		if p["launcher"] == "sub" || p["launcher"] == "claude" {
			engine = "claude"
		}
		r.mu.Lock()
		sup := r.supervisionOK[machine]
		r.mu.Unlock()
		return devicewire.SegmentTarget{Registered: true, Engine: engine, SupervisionPolicy: sup, Prepare: true}, nil
	})

	base.f.answerNode("assistant.segment.prepare", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		r.conversationSwitchTestRig.mu.Lock()
		r.preparations = append(r.preparations, p)
		id := fmt.Sprintf("prepared-%s-%d", machine, len(r.preparations))
		r.conversationSwitchTestRig.mu.Unlock()

		r.mu.Lock()
		r.preparedByTarget[id] = machine
		r.mu.Unlock()

		launcher := fmt.Sprint(p["launcher"])
		agent := "claude"
		if launcher != "sub" && launcher != "claude" {
			agent = "codex"
		}
		r.f.known[id] = true
		r.f.sessions[machine] = append(r.f.sessions[machine], proto.Session{
			SessionID: id, MachineID: machine, Assistant: true, Agent: agent, Launcher: launcher,
			PermissionMode: fmt.Sprint(p["permission_mode"]), Status: proto.StatusIdle, State: proto.StateIdle,
			Rev: 100,
		})
		return map[string]any{"session_id": id, "prepared": true}, nil
	})

	base.f.answerNode("assistant.segment.retire", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	})

	base.f.answerNode("assistant.segment.restore", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	})

	base.f.answerNode("session.close", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		r.mu.Lock()
		r.closed = append(r.closed, machine+"/"+fmt.Sprint(p["session_id"]))
		r.mu.Unlock()
		return map[string]bool{"ok": true}, nil
	})

	base.f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		toSeq := 2
		return historyPage{
			History: "gen-" + fmt.Sprint(p["session_id"]),
			ToSeq:   &toSeq,
			Items: []proto.Item{
				{ID: "i1", Seq: 1, Kind: proto.KindText, Role: "user", Text: "hello"},
				{ID: "i2", Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "world"},
			},
		}, nil
	})

	base.f.answerNode(DeviceAssistantHandoff, func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		return mainHandoff{Summary: "live summary"}, nil
	})

	for _, method := range []string{DeviceSessionSend, DeviceAssistantSend} {
		m := method
		base.f.answerNode(m, func(machine string, raw json.RawMessage) (any, error) {
			if err := checkOnline(machine); err != nil {
				return nil, err
			}
			r.mu.Lock()
			r.sends = append(r.sends, DeviceCall{Device: machine, Method: m, Params: append(json.RawMessage(nil), raw...)})
			r.mu.Unlock()
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			return map[string]any{"ok": true, "session_id": p["session_id"]}, nil
		})
	}

	return r
}

func (r *machineFallbackTestRig) syncDevices() {
	r.mu.Lock()
	devs := make([]Device, 0, 4)
	for _, id := range []string{"server", "backup-a", "backup-b", "work-pc"} {
		on := r.online[id]
		devs = append(devs, Device{
			ID: id, Name: id, Online: on, Reachable: on,
		})
	}
	r.mu.Unlock()
	r.f.mu.Lock()
	r.f.devices = devs
	r.f.mu.Unlock()
}

func (r *machineFallbackTestRig) setOnline(machine string, on bool) {
	r.mu.Lock()
	r.online[machine] = on
	r.mu.Unlock()
	r.syncDevices()
}

func (r *machineFallbackTestRig) seedHistory(t *testing.T, machine, sid, summary string) {
	t.Helper()
	ctx := context.Background()
	err := r.d.PutConversationPage(ctx, db.ConversationPage{
		MachineID: machine, SessionID: sid, History: "pg-gen-" + sid, Revision: 100, FromSeq: 0, ThroughSeq: 2,
		Tail: true,
		Items: []proto.Item{
			{ID: "u1", Seq: 1, Kind: proto.KindText, Role: "user", Text: "remember project alpha"},
			{ID: "a1", Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "noted project alpha"},
		},
	})
	if err != nil {
		t.Fatalf("seed conversation page: %v", err)
	}
	if summary != "" {
		if err := r.d.PutConversationSummary(ctx, machine, sid, "pg-gen-"+sid, 100, summary); err != nil {
			t.Fatalf("seed conversation summary: %v", err)
		}
	}
}

func (r *machineFallbackTestRig) sendsOn(machine string) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []map[string]any
	for _, call := range r.sends {
		if call.Device == machine {
			var p map[string]any
			_ = json.Unmarshal(call.Params, &p)
			out = append(out, p)
		}
	}
	return out
}

func (r *machineFallbackTestRig) closedSessions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.closed))
	copy(out, r.closed)
	return out
}

// Keep unused error import check satisfied if errors is used in future assertions.
var _ = errors.Is

type privacyHub struct {
	*fakeHub
	phoneCalls int
}

func (f *privacyHub) AppCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if p.AppID == assistantwire.AppPhone {
		f.phoneCalls++
		if p.Method == assistantwire.PhoneTools {
			return json.Marshal(map[string]any{"tools": []proto.Tool{{Name: "phone_contacts"}}})
		}
		return json.Marshal(proto.TextResult("phone result", false))
	}
	return f.fakeHub.AppCall(ctx, p)
}

type privacyExt struct {
	guestExt
	lark proto.AssistantLark
}

func (e *privacyExt) AgentTools(_ context.Context, assistant bool) ([]proto.Tool, []proto.Tool) {
	agents := []proto.Tool{{Name: "mail_search"}}
	if assistant {
		return agents, []proto.Tool{{Name: "lark_chats"}, {Name: "computer_run"}}
	}
	return agents, nil
}

func (e *privacyExt) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	if name == "mail_search" {
		e.Called = append(e.Called, name)
		return proto.TextResult("mail result", false), true
	}
	if !assistant {
		return proto.ToolResult{}, false
	}
	return e.guestExt.CallTool(ctx, machine, session, name, args, assistant)
}

func (e *privacyExt) AssistantLark(context.Context) (proto.AssistantLark, error) {
	e.Called = append(e.Called, "assistant.lark")
	return e.lark, nil
}

func privacyService(t *testing.T) (*Service, *fleetDevs, *privacyHub, *privacyExt) {
	t.Helper()
	f := &privacyHub{fakeHub: newFakeHub().withMachine()}
	f.hello.Assistant.Machines = []string{"server", "twin", "other", "work"}
	f.hello.Models.InboxAgentMachine = "twin"
	d := newFleetDevs()
	for _, id := range f.hello.Assistant.Machines {
		d.add(id, id)
	}
	d.machines["work"].trust = "work"
	s := New(Options{Hub: f, Devices: d, Logf: testLogf(t)})
	e := &privacyExt{}
	s.SetExtensions(e)
	return s, d, f, e
}

func privacyRequest(t *testing.T, s *Service, machine, method string, p any) any {
	t.Helper()
	raw, _ := json.Marshal(p)
	out, handled, err := s.NodeRequest(context.Background(), machine, method, raw)
	if err != nil || !handled {
		t.Fatalf("%s: %v handled=%v", method, err, handled)
	}
	return out
}

func privacyTools(t *testing.T, s *Service, machine, session string, assistant bool) []string {
	t.Helper()
	out := privacyRequest(t, s, machine, "mcp.tools", map[string]any{"session_id": session, "assistant": assistant})
	var names []string
	for _, tool := range out.(map[string]any)["tools"].([]proto.Tool) {
		names = append(names, tool.Name)
	}
	return names
}

func privacyCall(t *testing.T, s *Service, machine, session, name string, assistant bool) proto.ToolResult {
	t.Helper()
	return privacyRequest(t, s, machine, "mcp.call", map[string]any{"session_id": session, "name": name, "assistant": assistant, "args": map[string]any{}}).(proto.ToolResult)
}

// trustStore is memStore with what the devices say of the hub's pending computers: the computers in pending, or err
// for every read (the hub has not handed them over).
type trustStore struct {
	*memStore
	mu      sync.Mutex
	pending []string
	err     error
	reads   int
}

func (s *trustStore) PendingMachineIDs(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	return slices.Clone(s.pending), nil
}

// newServiceTrust is newServiceOn with st as what says which computers are pending (nil: nothing does).
func newServiceTrust(t *testing.T, f *fakeHub, st Store, trust MachineTrust) *Service {
	t.Helper()
	return withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Trust: trust, Logf: testLogf(t)}))
}

func (s *trustStore) set(pending []string, err error) {
	s.mu.Lock()
	s.pending, s.err = pending, err
	s.mu.Unlock()
}

type resourceDevs struct {
	*fleetDevs
	machines map[string]*proto.Machine
	samples  map[string]*proto.MetricSample
	versions map[string]*bool
}

func (d *resourceDevs) MachineResources(id string) (*proto.Machine, *proto.MetricSample, *bool) {
	return d.machines[id], d.samples[id], d.versions[id]
}

func automaticCloseout(waiting, artifact string, evidence map[string]any) string {
	body := "<closeout status=\"blocked\" merged=\"no\" deployed=\"no\">\nwaiting: " + waiting + "\n"
	if artifact != "" {
		body += "artifact: " + artifact + "\n"
	}
	if evidence != nil {
		raw, _ := json.Marshal(evidence)
		body += "park: " + string(raw) + "\n"
	}
	return body + "</closeout>"
}

func automaticFixture(t *testing.T, reply string) (*Service, *fakeHub, Todo, proto.Session, time.Time) {
	t.Helper()
	s, f, task, c, _ := mechanicalFixture(t)
	holdDigest(s)
	now := time.Now().UTC().Truncate(time.Second)
	c.UpdatedAt, c.LastText = now.Add(-time.Hour), reply
	f.setSessions("box", c)
	task.Delivery, task.Origin, task.PRURL = nil, "conv1", ""
	task.Supervision.UpdatedAt = now.Add(-2 * time.Hour)
	s.todos.mu.Lock()
	copy := copyTodoLocked(&task)
	s.todos.todos[task.ID] = &copy
	s.todos.mu.Unlock()
	return s, f, task, c, now
}

func automaticMetadata(t *testing.T, v *Supervision) map[string]any {
	t.Helper()
	if v == nil || len(v.Reviews) == 0 {
		t.Fatal("automatic parking did not persist a review")
	}
	raw, err := json.Marshal(v.Reviews[len(v.Reviews)-1])
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	a, ok := r["automatic"].(map[string]any)
	if !ok {
		t.Fatalf("no durable automatic metadata: %s", raw)
	}
	return a
}

const externalPRSource = "https://github.com/example/app/pull/12"

func externalPRParkArgs(source string) map[string]any {
	evidence := testParkEvidence("external_event", "the upstream change", source, "The PR becomes terminal")
	evidence["pr_event"] = "terminal"
	return map[string]any{"verdict": "parked", "reason": "Waiting for the recorded external object",
		"waiting_on": todobook.ParkExternalEvent, "until": "2d",
		"evidence": evidence}
}

type externalPRForge struct {
	fakeForge
	terminal string
	calls    []string
	before   func()
}

func (f *externalPRForge) PRStatus(_ context.Context, repo string, number int) (stages.TodoPRStatus, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s#%d", repo, number))
	if f.before != nil {
		before := f.before
		f.before = nil
		before()
	}
	if repo == "example/app" && number == 12 {
		return stages.TodoPRStatus{State: f.terminal}, nil
	}
	return stages.TodoPRStatus{State: "open", HeadOID: "other-head"}, nil
}

func externalPRReceipt(t *testing.T, task Todo) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(task.Supervision.Reviews)
	var reviews []map[string]any
	if err := json.Unmarshal(raw, &reviews); err != nil || len(reviews) == 0 {
		t.Fatalf("reviews: %s %v", raw, err)
	}
	receipt, _ := reviews[len(reviews)-1]["external_pr"].(map[string]any)
	return receipt
}

// #10527: an external-event park may name the worker's existing pending owner prompt by its interaction id.
// The tests read the JSON contract rather than production struct fields so they compile against the pre-fix hub.
const parkOwnerInteractionID = "ix_read_only_permission"

func parkOwnerPrompt() proto.Interaction {
	now := time.Now().UTC()
	deadline := now.Add(6 * time.Hour)
	return proto.Interaction{
		ID: parkOwnerInteractionID, MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion,
		ToolName: "AskUserQuestion", CreatedAt: now.Add(-5 * time.Minute), ExpiresAt: now.Add(2 * time.Hour),
		Questions: []proto.Question{{
			Question: "Allow read-only access to the connector?",
			Options:  []proto.QuestionOption{{Label: "Allow read-only"}, {Label: "Later", Action: proto.QuestionOptionDefer}},
		}},
		Delegate: &proto.Delegate{What: "Read-only connector preflight", Deadline: &deadline},
	}
}

const personReplyContactURL = "https://applink.feishu.cn/client/thread/open?open_chat_id=oc_example&open_thread_id=omt_example&thread_position=1"

func personReplyParkAt(now time.Time) time.Time {
	return now.UTC().Truncate(time.Second).Add(-5 * time.Minute)
}

// These raw JSON fixtures are shared with the PostgreSQL entrypoint tests. Keep provider observations as maps so
// removing the production wire types still leaves this test compiling and failing at its behavior assertions.
func personReplyParkArgs(now time.Time) map[string]any {
	sent := now.UTC().Truncate(time.Second).Add(-10 * time.Minute)
	return map[string]any{
		"verdict": "parked", "reason": "Waiting for the named reviewer to reply", "waiting_on": "someone_else", "until": "3d",
		"evidence": map[string]any{
			"kind": "person_reply", "next_actor": "external", "target": "ou_peer", "wake": "The named reviewer replies in the topic",
			"contact": map[string]any{"channel": "Feishu topic", "url": personReplyContactURL, "sender": "task supervisor",
				"sent_at": sent.Format(time.RFC3339), "request": "Please reply with the requested decision.", "status": "sent"},
			"reply": map[string]any{"source": "larkcli", "brand": "feishu", "app_id": "cli_example", "account_open_id": "ou_owner",
				"person_open_id": "ou_peer", "chat_id": "oc_example", "thread_id": "omt_example", "request_message_id": "om_request"},
		},
	}
}

func personReplyObservation(now time.Time) map[string]any {
	base := now.UTC().Truncate(time.Second)
	watch := map[string]any{"source": "larkcli", "brand": "feishu", "app_id": "cli_example", "account_open_id": "ou_owner",
		"person_open_id": "ou_peer", "chat_id": "oc_example", "thread_id": "omt_example", "request_message_id": "om_request"}
	return map[string]any{
		"watch": watch,
		"request": map[string]any{"id": "om_request", "sender_id": "ou_owner", "sender_type": "user", "id_type": "open_id",
			"chat_id": "oc_example", "thread_id": "omt_example", "url": "https://applink.feishu.cn/client/thread/open?thread_position=1&open_thread_id=omt_example&open_chat_id=oc_example",
			"at": base.Add(-10 * time.Minute).Format(time.RFC3339), "before": base.Add(-10*time.Minute + time.Second).Format(time.RFC3339)},
		"reply": map[string]any{"id": "om_reply", "sender_id": "ou_peer", "sender_type": "user", "id_type": "open_id",
			"chat_id": "oc_example", "thread_id": "omt_example", "at": base.Add(-2 * time.Minute).Format(time.RFC3339),
			"before": base.Add(-2*time.Minute + time.Second).Format(time.RFC3339)},
		"checked_at": base.Format(time.RFC3339),
	}
}

func parkPersonReply(t *testing.T, s *Service, todo Todo, now time.Time) {
	t.Helper()
	if _, err := reviewErr(s, todo.ID, personReplyParkArgs(now)); err != nil {
		t.Fatalf("park person reply task: %v", err)
	}
	if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool {
		p := v.Parking()
		if p == nil || len(v.Reviews) == 0 {
			return false
		}
		v.Reviews[len(v.Reviews)-1].At = personReplyParkAt(now)
		return true
	}); err != nil {
		t.Fatalf("set deterministic park time: %v", err)
	}
}

// parkFor parks the supervised task of newSupervisedService for what, waiting on on, until until.
func parkFor(t *testing.T, s *Service, id, what, on, until string) {
	t.Helper()
	if on == todobook.ParkOwnerPriority {
		seedLegacyPark(t, s, id, what, on, until)
	} else {
		kind, target, sourceURL, wake := "person_reply", "the design team", "", "The design team replies with the requested decision"
		switch on {
		case todobook.ParkExternalEvent:
			kind, target, sourceURL, wake = "external_event", "the upstream release", "https://example.com/releases/next", "The upstream release is published"
		case parkDate:
			kind, target, sourceURL, wake = "date", "the agreed date", "https://example.com/events/agreed-window", "The recorded date arrives"
			at, err := parseParkUntil(until, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			until = at.UTC().Format(time.RFC3339)
		}
		args := map[string]any{"verdict": "parked", "reason": what, "waiting_on": on, "until": until,
			"evidence": testParkEvidence(kind, target, sourceURL, wake)}
		if _, err := reviewErr(s, id, args); err != nil {
			t.Fatal(err)
		}
	}
	if cur := todoNow(s, id); cur.Supervision.StateOf(cur) != todobook.ReviewParked {
		t.Fatalf("not parked: %+v", cur.Supervision)
	}
}

// holdDigest keeps the next supervision message back, as after any message that just went: a notice raised waits.
func holdDigest(s *Service) {
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.last = time.Now().Add(time.Hour)
	s.supervise.mu.Unlock()
}

// releaseDigest lets the supervision message holdDigest kept back go now.
func releaseDigest(s *Service) {
	b := &s.supervise
	b.mu.Lock()
	b.init()
	b.last = time.Time{}
	s.scheduleDigestLocked(time.Now())
	b.mu.Unlock()
}

// ledgerDown is a database whose supervision ledger cannot be written while down is set.
type ledgerDown struct {
	DB   *db.DB
	down atomic.Bool
}

func (d *ledgerDown) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if d.down.Load() {
		return errors.New("the database did not answer")
	}
	return d.DB.PutTodoSupervision(ctx, r)
}

// requireParkEnded checks the one change besides its receipt that ending a park makes to review history (#10798):
// the park that ended records park_ended_at, no earlier than the park and no later than the wake. It returns after
// with that field reset, so the caller still compares every other field with before.
func requireParkEnded(t *testing.T, before *Supervision, after []TaskReview, wokeBy time.Time) []TaskReview {
	t.Helper()
	park := before.Parking()
	if park == nil {
		t.Fatal("no current park to end")
	}
	if len(after) != len(before.Reviews) {
		t.Fatalf("review history length=%d, want unchanged %d", len(after), len(before.Reviews))
	}
	out := slices.Clone(after)
	ended := 0
	for i := range out {
		r, was := &out[i], before.Reviews[i]
		if r.ParkEndedAt.Equal(was.ParkEndedAt) {
			continue
		}
		ended++
		if r.Verdict != todobook.ReviewParked || !r.At.Equal(park.At) || !was.ParkEndedAt.IsZero() {
			t.Fatalf("park_ended_at changed on review %d (%s at %v, was %v), not on the park that ended (at %v)",
				i, r.Verdict, r.At, was.ParkEndedAt, park.At)
		}
		if r.ParkEndedAt.Before(park.At) || r.ParkEndedAt.After(wokeBy) {
			t.Fatalf("park_ended_at %v is outside the park: from %v to the wake by %v", r.ParkEndedAt, park.At, wokeBy)
		}
		r.ParkEndedAt = was.ParkEndedAt
	}
	if ended != 1 {
		t.Fatalf("park_ended_at was recorded on %d reviews, want exactly the park that ended", ended)
	}
	return out
}

// wakeBound is the latest time a wake run at pass time now can have recorded: the pass time, or for a write that
// takes the wall clock, the moment the wake returned.
func wakeBound(now time.Time) time.Time {
	if wall := time.Now(); wall.After(now) {
		return wall
	}
	return now
}

// testParkEvidence is a source-backed park fixture for admission tests. Its receipt was sent before the test starts.
func testParkEvidence(kind, target, sourceURL, wake string) map[string]any {
	evidence := map[string]any{"kind": kind, "next_actor": "external", "target": target, "wake": wake}
	switch kind {
	case "person_reply":
		evidence["contact"] = map[string]any{"channel": "GitHub discussion", "url": "https://example.com/messages/42", "sender": "task supervisor",
			"sent_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), "request": "Please reply with the agreed decision.", "status": "sent"}
	case "merge_review":
		evidence["url"], evidence["ready"] = sourceURL, true
		evidence["contact"] = map[string]any{"channel": "GitHub review request", "url": "https://example.com/messages/43", "sender": "task supervisor",
			"sent_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), "request": "Please review and merge this ready change.", "status": "sent"}
	case "external_event", "date":
		evidence["url"] = sourceURL
	}
	return evidence
}

// waitingPark is a complete parked review: the task waits for someone else, for three days.
func waitingPark() map[string]any {
	return map[string]any{"verdict": "parked", "reason": "The design team has to pick the icon set first", "waiting_on": "someone_else", "until": "3d",
		"evidence": testParkEvidence("person_reply", "design team", "", "The design team replies with its icon choice")}
}

// seedLegacyPark records an old park directly in the persisted supervision ledger. Legacy owner_priority rows remain
// readable, but new task_review admissions must use needs_user for an owner decision.
func seedLegacyPark(t *testing.T, s *Service, id, reason, waitingOn, until string) {
	t.Helper()
	at := time.Now().UTC()
	deadline, err := parseParkUntil(until, at)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.updateSupervision(context.Background(), id, func(v *Supervision) bool {
		v.State = todobook.ReviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: at, Verdict: todobook.ReviewParked, Reason: reason, Until: deadline, WaitingOn: waitingOn, Parks: 1})
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

// noSessions is a lookup that finds no session: the to-do's agents are closed.
func noSessions(string, string) (proto.Session, bool) { return proto.Session{}, false }

// listCountingDevs counts the copies of a machine's whole list (Sessions): a reader of one row makes none.
type listCountingDevs struct{ n atomic.Int64 }

// countingLists is d counting its copies into the listCountingDevs it returns.
func countingLists(d *fleetDevs) (*devsOver, *listCountingDevs) {
	o, c := overDevs(d), &listCountingDevs{}
	o.sessions = func(id string) ([]proto.Session, bool) { c.n.Add(1); return d.Sessions(id) }
	return o, c
}

func (d *listCountingDevs) lists() int { return int(d.n.Load()) }

// settle waits until no background pass has copied a machine's whole list for a quiet window (longer than the live
// loop's 100 ms coalescing): a pass the fixture started counts too, so the count after it belongs to the call under
// test alone, not to whenever the background work happened to land.
func (d *listCountingDevs) settle() {
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	for {
		n := d.lists()
		<-poll.C
		if d.lists() == n {
			return
		}
	}
}

type spaceA2AStore struct {
	*memA2AStore
	rows []db.Track
}

func (st *spaceA2AStore) Tracks(context.Context) ([]db.Track, error) { return st.rows, nil }

func spaceA2AFixture(t *testing.T) (s *Service, h *a2aTestHub, st *spaceA2AStore, space, other, main, peer a2aRef) {
	t.Helper()
	st = &spaceA2AStore{memA2AStore: newMemA2AStore(), rows: []db.Track{
		{Slug: "qa-notes", Kind: trackKindSpace, Title: "QA notes", Template: trackTemplateSpace, Revision: 1},
		{Slug: "qa-other", Kind: trackKindSpace, Title: "QA other", Template: trackTemplateSpace, Revision: 1},
		{Slug: "qa-money", Kind: trackKindSpace, Title: "QA money", Template: trackTemplateSpace, DefaultCategories: []string{categoryFinance}, Revision: 1},
	}}
	f := newFakeHub()
	h = &a2aTestHub{fakeHub: f}
	f.hello.Agents.A2A = assistantwire.A2AConfig{}
	f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "mac", []string{"mac"}
	space, other, main = a2aRef{"mac", "space-0001"}, a2aRef{"mac", "space-0002"}, a2aRef{"mac", "main-0001"}
	peer = a2aRef{"box", "runtime.peer-0001"}
	f.sessions["mac"] = []proto.Session{
		{SessionID: space.Session, Assistant: true, Space: "qa-notes", Status: proto.StatusIdle, Agent: "claude", PermissionMode: "acceptEdits"},
		{SessionID: other.Session, Assistant: true, Space: "qa-other", Status: proto.StatusIdle, Agent: "claude"},
		{SessionID: main.Session, Assistant: true, Status: proto.StatusIdle, Agent: "claude"},
		{SessionID: "space-money-0001", Assistant: true, Space: "qa-money", Status: proto.StatusIdle, Agent: "claude"},
	}
	f.sessions["box"] = []proto.Session{{SessionID: peer.Session, Status: proto.StatusIdle, Agent: "pi",
		SourceKind: "runtime", Capabilities: &proto.SessionCapabilities{Send: true, Read: true}}}
	s = New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
	s.models().AllowAllDiscovered(true)
	installTestTrackKinds(s)
	setSettings(t, s, func(v *Settings) { v.MachineID = "mac" })
	return s, h, st, space, other, main, peer
}

func spaceA2ACall(t *testing.T, s *Service, from a2aRef, tool string, args map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.mcpCall(t.Context(), from.Machine, from.Session, tool, raw, false)
}

func processMemA2A(t *testing.T, s *Service, st *memA2AStore, cfg assistantwire.A2AConfig, id string) *a2aTask {
	t.Helper()
	return a2aProcessOne(t, s, st, cfg, id)
}

func a2aProcessOne(t *testing.T, s *Service, st a2aStore, cfg assistantwire.A2AConfig, id string) *a2aTask {
	t.Helper()
	ctx := t.Context()
	task, err := decodeA2A(st.A2AGet(ctx, id))
	if err != nil || task == nil {
		t.Fatalf("get task %s: %v %v", id, task, err)
	}
	if err := s.a2aProcess(ctx, st, cfg, task); err != nil {
		t.Fatal(err)
	}
	task, err = decodeA2A(st.A2AGet(ctx, id))
	if err != nil || task == nil {
		t.Fatalf("get processed task %s: %v %v", id, task, err)
	}
	return task
}

func a2aAssistantWakeFixture(t *testing.T) (*Service, *a2aTestHub, *memA2AStore, assistantwire.A2AConfig, a2aCaller, a2aRef) {
	t.Helper()
	st := newMemA2AStore()
	f := newFakeHub()
	h := &a2aTestHub{fakeHub: f}
	cfg := assistantwire.A2AConfig{Machines: []string{"mac", "box"}, PublicURL: "https://persona.example.com"}
	f.hello.Agents.A2A = cfg
	f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "mac", []string{"mac"}
	caller := a2aRef{"box", "agent-0001"}
	target := a2aRef{"mac", "main-0001"}
	f.sessions[caller.Machine] = []proto.Session{
		{SessionID: caller.Session, Status: proto.StatusWorking, Agent: "codex"},
	}
	f.sessions[target.Machine] = []proto.Session{
		// Idle-released headless assistant conversation: offline, no Capabilities (node markStopped skips assistants).
		{SessionID: target.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
	}
	s := New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
	setSettings(t, s, func(v *Settings) {
		v.MachineID = target.Machine
		v.Main = target.Session
	})
	return s, h, st, cfg, a2aSessionCaller(caller), target
}

func agentNameRecordOf(s *Service, machine, sid string) agentnaming.Record {
	return s.agentNaming().LedgerRecord(agentnaming.Key(machine, sid))
}

func namingFixture(t *testing.T, answer func(http.ResponseWriter, *http.Request)) (*Service, *fakeHub, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not a naming call
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		answer(w, r)
	}))
	t.Cleanup(model.Close)
	f := newFakeHub().withMachine()
	f.ownModels = true
	// Different configured defaults prove that the sorting purpose is used, not title processing.
	f.hello.Models.AI = ai.Config{BaseURL: model.URL, APIKey: "fixture", Model: "processing"}
	f.hello.Models.TriageAI = &ai.Config{BaseURL: model.URL, APIKey: "fixture", Model: "sorting", ReasoningEffort: "off"}
	f.sessions["server"] = []proto.Session{func() proto.Session {
		c := proto.Session{SessionID: "s1", Title: "◐ Claude Code", TitleSource: proto.TitleSourcePrompt, Status: proto.StatusWorking, UpdatedAt: time.Now()}
		c.SetOutputTokens(123)
		return c
	}()}
	f.items = []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "用中文工作，最后用中文汇报。修复 PDF 导出时丢失图片的问题。"}, {Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "正在检查导出图片的路径。"}, {Seq: 3, Role: "user", Kind: proto.KindText, Text: "先保证导出文件里能看到图片。"}}
	return newTestService(t, f), f, calls
}

const (
	adapterID       = "acme-code"
	adapterProvider = "node:" + adapterID
	adapterHost     = "code.example.com"
	adapterRepo     = "https://" + adapterHost + "/team/app"
	adapterTaskLink = adapterRepo + "/reviews/12"
)

type repositoryAdapterNode struct {
	online, advertised bool
	connected          time.Time
	inventory          []repositorywire.AdapterInfo
	reply              func(repositorywire.AdapterCallRequest) (repositorywire.AdapterCallResponse, error)
}

func adapterRegistration(hosts ...string) repositorywire.AdapterInfo {
	return repositorywire.AdapterInfo{ID: adapterID, Name: "Acme Code", Hosts: hosts, State: repositorywire.AdapterAvailable,
		LinkKinds: []repository.LinkLabel{{Kind: "pull_request", Label: "Review"}}}
}

func exampleAdapterNode(hosts ...string) repositoryAdapterNode {
	return repositoryAdapterNode{online: true, advertised: true, connected: time.Unix(100, 0),
		inventory: []repositorywire.AdapterInfo{adapterRegistration(hosts...)}, reply: exampleAdapterReply}
}

type repositoryAdapterRPC struct {
	machine string
	method  string
	request repositorywire.AdapterCallRequest
}

type repositoryAdapterDevices struct {
	fakeDevices
	mu    sync.Mutex
	nodes map[string]repositoryAdapterNode
	calls []repositoryAdapterRPC
}

func (d *repositoryAdapterDevices) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []devices.Summary
	for id, n := range d.nodes {
		out = append(out, devices.Summary{ID: id, Online: n.online, RepoAdapters: n.advertised})
	}
	return out
}

func (d *repositoryAdapterDevices) ConnectedNodeIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ids []string
	for id, n := range d.nodes {
		if n.online && !n.connected.IsZero() {
			ids = append(ids, id)
		}
	}
	return ids
}

func (d *repositoryAdapterDevices) ConnectedAt(id string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.nodes[id].connected
}

func (d *repositoryAdapterDevices) CallNode(_ context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	call := repositoryAdapterRPC{machine: id, method: method}
	if method == repositorywire.MethodRepoAdapterCall {
		if err := json.Unmarshal(params, &call.request); err != nil {
			return nil, err
		}
	}
	d.mu.Lock()
	n := d.nodes[id]
	d.calls = append(d.calls, call)
	d.mu.Unlock()
	if !n.online || !n.advertised {
		return nil, apierr.ErrOffline
	}
	switch method {
	case repositorywire.MethodRepoAdapterInventory:
		return json.Marshal(repositorywire.AdapterInventoryResponse{Adapters: n.inventory})
	case repositorywire.MethodRepoAdapterCall:
		reply, err := n.reply(call.request)
		if err != nil {
			return nil, err
		}
		return json.Marshal(reply)
	default:
		return nil, fmt.Errorf("unexpected method %s", method)
	}
}

func (d *repositoryAdapterDevices) set(id string, node repositoryAdapterNode) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nodes[id] = node
}

func (d *repositoryAdapterDevices) takeCalls() []repositoryAdapterRPC {
	d.mu.Lock()
	defer d.mu.Unlock()
	calls := d.calls
	d.calls = nil
	return calls
}

func adapterSuccess(data any) (repositorywire.AdapterCallResponse, error) {
	raw, err := json.Marshal(data)
	return repositorywire.AdapterCallResponse{OK: true, Data: raw}, err
}

func exampleAdapterReply(req repositorywire.AdapterCallRequest) (repositorywire.AdapterCallResponse, error) {
	switch req.Op {
	case repositorywire.AdapterOpRepoGet:
		return adapterSuccess(repositorywire.AdapterRepoGetResult{InstanceURL: "https://" + adapterHost, Path: "team/app",
			CanonicalURL: adapterRepo, CloneURL: "git@" + adapterHost + ":team/app.git", DisplayName: "Team App"})
	case repositorywire.AdapterOpLinkResolve:
		return adapterSuccess(repositorywire.AdapterLinkResolveResult{Kind: repositorywire.AdapterLinkPullRequest, Number: "12",
			CanonicalURL: adapterTaskLink, Title: "Review the app", State: repositorywire.AdapterLinkOpen})
	default:
		return repositorywire.AdapterCallResponse{}, fmt.Errorf("unexpected operation %s", req.Op)
	}
}

func reviewAdapterDevices(s *Service, link, detail repositorywire.AdapterLinkState) *repositoryAdapterDevices {
	node := exampleAdapterNode(adapterHost)
	if detail != "" {
		node.inventory[0].Capabilities = []repositorywire.AdapterCapability{repositorywire.AdapterCapabilityPRStatus}
	}
	node.reply = func(req repositorywire.AdapterCallRequest) (repositorywire.AdapterCallResponse, error) {
		switch req.Op {
		case repositorywire.AdapterOpLinkResolve:
			return adapterSuccess(repositorywire.AdapterLinkResolveResult{
				Kind: repositorywire.AdapterLinkPullRequest, Number: "12", CanonicalURL: adapterTaskLink, State: link,
			})
		case repositorywire.AdapterOpPRGet:
			var p repositorywire.AdapterPRGetParams
			if err := json.Unmarshal(req.Params, &p); err != nil || p.Repo.Provider != adapterProvider ||
				p.Repo.Path != "team/app" || p.URL != adapterTaskLink || p.Number != "12" {
				return repositorywire.AdapterCallResponse{}, fmt.Errorf("invalid pr.get selector: %+v", p)
			}
			out := repositorywire.AdapterPRGetResult{
				Number: "12", CanonicalURL: adapterTaskLink, State: detail, Title: "Check the app",
				Draft: true, Author: "alice", ViewerIsAuthor: true, HeadRef: "fix/check-app", BaseRef: "main",
				HeadSHA: "0123456789abcdef0123456789abcdef01234567", Mergeable: "conflicting",
				ReviewState: repositorywire.AdapterReviewChangesRequested, CIState: repositorywire.AdapterCIFailure,
				UpdatedAt: "2026-12-04T14:30:00+08:00",
			}
			if detail == repositorywire.AdapterLinkMerged {
				out.MergeCommit = "fedcba9876543210fedcba9876543210fedcba98"
				out.MergedAt = "2026-12-04T06:29:00Z"
			}
			return adapterSuccess(out)
		default:
			return exampleAdapterReply(req)
		}
	}
	d := &repositoryAdapterDevices{nodes: map[string]repositoryAdapterNode{"computer-a": node}}
	s.devs = d
	return d
}

func checkReviewAdapterCalls(t *testing.T, calls []repositoryAdapterRPC, want ...repositorywire.AdapterOp) {
	t.Helper()
	var got []repositorywire.AdapterOp
	for _, c := range calls {
		if c.method == repositorywire.MethodRepoAdapterCall {
			got = append(got, c.request.Op)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("adapter calls = %v, want %v", got, want)
	}
}

// createdCard is ix as the manager registers it when its agent asks (waitRegisteredInteraction, the Codex sync):
// stamped, and bound to the to-do its agent works on at that moment (#23886). Its answer counts for that to-do only,
// whatever the agent works on by the time the owner answers; a card never bound (one an older manager made) counts
// for none.
func createdCard(s *Service, ix proto.Interaction) proto.Interaction {
	if ix.CreatedAt.IsZero() {
		ix.CreatedAt = time.Now().UTC()
	}
	return s.bindInteractionTodo(context.Background(), ix)
}

// Agent-send wake helpers shared with the untagged supervisor_follow_up_test.go and the fleet cluster tests.
// They live in this untagged testkit file so every shard build can resolve them (TestAssistantShardRefs).
func pendingAgentSendWakes(s *Service) []superviseSignal {
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	var wakes []superviseSignal
	for _, g := range s.supervise.pending {
		if g.Kind == sigAgentSendReplies {
			wakes = append(wakes, g)
		}
	}
	return wakes
}

func expectAgentSendWake(t *testing.T, s *Service, self, todo string, details ...string) superviseSignal {
	t.Helper()
	wakes := pendingAgentSendWakes(s)
	if len(wakes) != 1 || wakes[0].To != self || wakes[0].Todo != todo {
		t.Fatalf("reply wakes = %+v, want one for %q on to-do %q", wakes, self, todo)
	}
	for _, detail := range details {
		if !strings.Contains(wakes[0].Detail, detail) {
			t.Errorf("wake detail %q does not contain %q", wakes[0].Detail, detail)
		}
	}
	return wakes[0]
}

func agentSendWakeSession(id, title string) proto.Session {
	return proto.Session{SessionID: id, Title: title, Cwd: "/code/app", Status: proto.StatusIdle, Rev: 1}
}

func itemReads(f *fakeHub) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.itemReads
}

// taskLedger is every todo as stored (the user's own included: todosOf leaves them out) and every item of these
// conversations' feeds, for a before and after that a send must leave alone.
func taskLedger(t *testing.T, s *Service, convs ...string) string {
	t.Helper()
	s.todos.mu.RLock()
	todos := make([]Todo, 0, len(s.todos.todos))
	for _, td := range s.todos.todos {
		copy := copyTodoLocked(td)
		if copy.Supervision != nil {
			// These snapshots guard ownership and lifecycle; task_followup_test.go checks send receipts separately.
			copy.Supervision.FollowedUpAt = nil
		}
		todos = append(todos, copy)
	}
	s.todos.mu.RUnlock()
	slices.SortFunc(todos, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
	feeds := map[string][]assistantwire.FeedItem{}
	for _, c := range convs {
		items, _, err := s.feed(t.Context(), c, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		feeds[c] = items
	}
	b, err := json.Marshal(map[string]any{"todos": todos, "feeds": feeds})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// failTodoLoadStore: its todo book (to-dos and their agents, #22980) cannot be read; the rest delegates to memory.
type failTodoLoadStore struct {
	*profileTaskStore
	todoStore
	block <-chan struct{}
}

func newFailTodoLoadStore() *failTodoLoadStore {
	return &failTodoLoadStore{profileTaskStore: &profileTaskStore{
		memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
}
func (st *failTodoLoadStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return nil, errors.New("the todo book is unavailable")
}
func (st *failTodoLoadStore) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	if st.block != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-st.block:
		}
	}
	return nil, errors.New("the todo book is unavailable")
}

// parkEvidenceArgs uses the public tool's JSON contract so these tests still
// compile against the pre-change production code. It lives in the untagged
// fleet testkit because both fleet- and channels_ext-shard tests reference it.
func parkEvidenceArgs(kind string) map[string]any {
	e := map[string]any{"kind": kind, "next_actor": "external", "target": "reviewer-a", "wake": "The named reviewer replies in the linked thread"}
	a := map[string]any{"verdict": "parked", "reason": "The requested review is outside the Agent's control",
		"waiting_on": "someone_else", "until": "3d", "evidence": e}
	switch kind {
	case "person_reply", "merge_review":
		e["contact"] = map[string]any{"channel": "project discussion", "url": "https://example.org/messages/request-1",
			"sender": "requester-a", "sent_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano),
			"request": "Please review the ready change and reply in this thread", "status": "sent"}
		if kind == "merge_review" {
			e["ready"], e["url"] = true, "https://github.com/example/project/pull/42"
		}
	case "external_event":
		a["waiting_on"] = "external_event"
		e["target"], e["url"], e["wake"] = "upstream check run 42", "https://example.org/checks/42", "The bound check run completes"
	case "date":
		a["waiting_on"], a["until"] = "date", time.Now().UTC().Add(72*time.Hour).Format(time.RFC3339Nano)
		e["target"], e["url"], e["wake"] = "the announced application window", "https://example.org/announcements/applications", "The recorded opening date arrives"
	}
	return a
}

// resourceDefinitionsKey and resourceMirrorKey are the shared resources' settings of the definitions and of a
// resource's mirror, which orchestration_policy_test.go seeds (internal/assistant/sharedresources' test hooks).
const resourceDefinitionsKey = sharedresources.DefinitionsSettingKey

func resourceMirrorKey(id string) string { return sharedresources.MirrorSettingKey(id) }

func stringOf(v any) string { s, _ := v.(string); return s }

func (ft *fleetTest) watchAttribution(id string, first error, want int) {
	card, _ := ft.s.fleet.cards.PinNamed(id)
	view, ok := ft.s.fleet.cards.View(id)
	if !ok {
		ft.t.Fatalf("card %s is not pending", id)
	}
	waiting, err := ft.s.fleet.cards.Await(card)
	if err != nil {
		ft.t.Fatal(err)
	}
	attempts := 0
	ft.f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		if m["steer"] != true || !cardreceipt.IsAttribution(proto.Item{Role: "user", Kind: proto.KindText, Text: stringOf(m["text"])}) {
			return nil, nil
		}
		attempts++
		if view.Codex() {
			if _, ok := ft.s.pendingIx(id); ok {
				ft.t.Error("attributed before settlement")
			}
		} else {
			released := false
			select {
			case <-waiting.Resolved():
				released = true
			default:
			}
			if released != (attempts > 1) {
				ft.t.Errorf("attempt %d, released=%v", attempts, released)
			}
		}
		if attempts == 1 {
			return nil, first
		}
		return map[string]any{}, nil
	})
	ft.t.Cleanup(func() {
		if attempts != want {
			ft.t.Errorf("attribution attempts=%d want %d", attempts, want)
		}
	})
}
