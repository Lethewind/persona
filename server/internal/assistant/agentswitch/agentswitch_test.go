package agentswitch

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// fakeHost is a Host on platformtest's FakeBase (the store, the log, the owner's hello, the computers and their
// session lists). The node's calls go to answer; every node call, confirmation, not-done answer, supervision read,
// NodeReady and launcher scope the component asks for is recorded whole.
type fakeHost struct {
	*platformtest.FakeBase
	mu            sync.Mutex
	cards         []proto.Interaction
	unresolved    map[string]bool // machine/session: an approval or a question the owner has not answered
	readOnly      map[string]bool // session: stopped and read-only (StoppedAgent)
	allow         bool            // what ConfirmOutbound answers
	outcome       string
	confirmErr    error
	confirms      []confirmAsk
	notDone       []notDoneAsk
	supervised    bool
	supervisedErr error
	supervisions  []supervisionAsk
	connected     map[string]bool // machine
	announced     map[string]bool // machine/capability
	ready         []readyAsk
	scopeErr      error
	scopes        []scopeAsk
	answer        func(method string, params map[string]any) error // nil: every call goes
	calls         []nodeCall
}

type confirmAsk struct {
	machine, self, tool, text, summary string
	input                              string
}

type notDoneAsk struct{ outcome, declined, nothing string }

type supervisionAsk struct {
	self    string
	machine string
	session string
}

type readyAsk struct{ id, capability string }

type scopeAsk struct{ machine, launcher string }

type nodeCall struct {
	device, method string
	params         map[string]any
}

var mac = assistantwire.Device{ID: "mac", Name: "Mac"}

// newHost is a fakeHost with the computer mac, connected, whose node announced both switches; the phone lets every
// switch go.
func newHost(t *testing.T) *fakeHost {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), unresolved: map[string]bool{}, readOnly: map[string]bool{},
		allow: true, connected: map[string]bool{"mac": true},
		announced: map[string]bool{"mac/" + nodeproto.LauncherSwitchNow: true, "mac/" + nodeproto.LauncherSwitchIdle: true}}
	h.SetDevices(mac)
	h.SetSessions("mac")
	h.HandleCalls(func(_ context.Context, device, method string, params any) (any, error) {
		p := maps.Clone(params.(map[string]any))
		h.mu.Lock()
		h.calls = append(h.calls, nodeCall{device, method, p})
		answer := h.answer
		h.mu.Unlock()
		if answer != nil {
			return nil, answer(method, p)
		}
		return nil, nil
	})
	return h
}

func (h *fakeHost) nodeCalls() []nodeCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

func (h *fakeHost) FindAgent(ctx context.Context, machine, id string) (assistantwire.Device, proto.Session, error) {
	m, ok := h.MachineByName(ctx, machine)
	if !ok {
		return assistantwire.Device{}, proto.Session{}, errors.New("no such computer")
	}
	if c, ok := h.Session(ctx, m.ID, id); ok {
		return m, c, nil
	}
	return assistantwire.Device{}, proto.Session{}, errors.New("no such agent")
}

func (h *fakeHost) MachineByName(ctx context.Context, name string) (assistantwire.Device, bool) {
	for _, m := range h.DeviceList(ctx) {
		if m.ID == name || m.Name == name {
			return m, true
		}
	}
	return assistantwire.Device{}, false
}

func (h *fakeHost) DecoratedSession(machine, sid string) (proto.Session, bool) {
	return h.Session(context.Background(), machine, sid)
}

func (h *fakeHost) PendingInteractions() []proto.Interaction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.cards)
}

func (h *fakeHost) SessionUnresolvedApproval(c proto.Session) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.unresolved[c.MachineID+"/"+c.SessionID]
}

func (h *fakeHost) ConfirmOutbound(_ context.Context, machine, self, tool, text, summary string, input json.RawMessage) (bool, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.confirms = append(h.confirms, confirmAsk{machine, self, tool, text, summary, string(input)})
	return h.allow, h.outcome, h.confirmErr
}

func (h *fakeHost) OutboundNotDone(outcome, declined, nothing string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notDone = append(h.notDone, notDoneAsk{outcome, declined, nothing})
	return "not done: " + nothing
}

func (h *fakeHost) SendParams(session, text string, dismissNotice bool) map[string]any {
	p := map[string]any{"session_id": session, "text": text}
	if dismissNotice {
		p["dismiss_notice"] = true
	}
	return p
}

func (h *fakeHost) ExitText(text string) bool {
	t := strings.TrimSpace(text)
	return t == "/exit" || t == "/quit"
}

func (h *fakeHost) AutoContinueSource() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceAutoContinue}
}

func (h *fakeHost) StoppedAgent(c proto.Session) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readOnly[c.SessionID]
}

func (h *fakeHost) Stopped(c proto.Session) bool {
	return h.StoppedAgent(c) || c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted
}

func (h *fakeHost) LauncherScopeErr(_ context.Context, machine, launcher string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.scopes = append(h.scopes, scopeAsk{machine, launcher})
	return h.scopeErr
}

func (h *fakeHost) SupervisedElsewhere(_ context.Context, self string, am assistantwire.Device, c proto.Session) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.supervisions = append(h.supervisions, supervisionAsk{self, am.ID, c.SessionID})
	return h.supervised, h.supervisedErr
}

func (h *fakeHost) NodeReady(id, capability string) (connected, announced bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ready = append(h.ready, readyAsk{id, capability})
	return h.connected[id], h.connected[id] && h.announced[id+"/"+capability]
}

// agent is a running Claude Code agent id on mac, on launcher, in status.
func agent(id, launcher, status string) proto.Session {
	state := proto.StateIdle
	if status == proto.StatusWorking {
		state = proto.StateWorking
	}
	return proto.Session{SessionID: id, MachineID: "mac", Cwd: "/code/" + id, Agent: "claude", Launcher: launcher,
		Status: status, State: state}
}

// limited is agent id stopped on its subscription's usage limit.
func limited(id string) proto.Session {
	c := agent(id, "sub", proto.StatusIdle)
	c.TurnErrorKind, c.TurnError = proto.TurnErrorUsageLimit, "usage limit reached"
	return c
}

func args(t *testing.T, a map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %#v\nwant %#v", what, got, want)
	}
}

// One agent, idle, moves to the launcher asked for with the words it is sent, after the phone let them go: the pick
// with the model and effort, then the message that carries the switch out.
func TestAgentSwitchMovesAnAgentAndSendsItsWords(t *testing.T) {
	h := newHost(t)
	h.SetSessions("mac", agent("s1", "sub", proto.StatusIdle))
	var q Queue
	in := args(t, map[string]any{"machine": "Mac", "session_id": "s1", "launcher": " work ", "model": "m1", "effort": "high", "text": " go on "})
	got, err := New(h, &q).AgentSwitch(context.Background(), "server", "conv1", in)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "answer", got, "Moved s1 on Mac from launcher sub to work: the same conversation goes on in the same terminal, and it was sent: go on")
	equal(t, "node calls", h.nodeCalls(), []nodeCall{
		{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s1", "launcher": "work", "from": "sub", "model": "m1", "effort": "high"}},
		{"mac", assistantwire.DeviceSessionSend, map[string]any{"session_id": "s1", "text": "go on", "apply_switch": true, "switch_now": true}},
	})
	equal(t, "confirmation", h.confirms, []confirmAsk{{"server", "conv1", "agent_switch", "go on", "s1 · Mac → work\n\ngo on", string(in)}})
	equal(t, "node asked", h.ready, []readyAsk{{"mac", nodeproto.LauncherSwitchNow}})
	equal(t, "scope asked", h.scopes, []scopeAsk{{"mac", "work"}})
	equal(t, "supervision read", h.supervisions, []supervisionAsk{{"conv1", "mac", "s1"}})
	equal(t, "log", h.Logs(), []string{"agent_switch s1 on mac: sub → work (from conv1)"})
}

// An agent its usage limit stopped goes on without words of the caller's: the continuation, in the owner's language
// and marked as the hub's, which a task another conversation supervises gets as a side conversation.
func TestAgentSwitchContinuesAnAgentItsLimitStopped(t *testing.T) {
	h := newHost(t)
	h.SetHello(assistantwire.Hello{Locale: "ja"})
	h.SetSessions("mac", limited("s1"))
	h.supervised = true
	in := args(t, map[string]any{"machine": "mac", "session_id": "s1", "launcher": "work"})
	got, err := New(h, &Queue{}).AgentSwitch(context.Background(), "server", "conv1", in)
	if err != nil {
		t.Fatal(err)
	}
	plain := prompts.RenderAgentLimitContinue(answerlang.Of("ja"))
	text := prompts.RenderSideConversation(plain)
	equal(t, "answer", got, "Moved s1 on Mac from launcher sub to work: the same conversation goes on in the same terminal, and it was sent: "+
		textfmt.Clip(textfmt.OneLine(text), 200))
	equal(t, "node calls", h.nodeCalls(), []nodeCall{
		{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s1", "launcher": "work", "from": "sub"}},
		{"mac", assistantwire.DeviceSessionSend, map[string]any{"session_id": "s1", "text": text, "apply_switch": true, "switch_now": true,
			"message_source": &proto.MessageSource{Kind: proto.SourceAutoContinue}}},
	})
	// The phone is shown the continuation as written, before the side conversation's wrapping; the tool sent no text.
	equal(t, "confirmation", h.confirms, []confirmAsk{{"server", "conv1", "agent_switch", "", "s1 · Mac → work\n\n" + plain, string(in)}})
	equal(t, "supervision read", h.supervisions, []supervisionAsk{{"conv1", "mac", "s1"}})
	equal(t, "node asked", h.ready, []readyAsk{{"mac", nodeproto.LauncherSwitchNow}})
	equal(t, "scope asked", h.scopes, []scopeAsk{{"mac", "work"}})
	equal(t, "not done", h.notDone, []notDoneAsk(nil))
	equal(t, "log", h.Logs(), []string{"agent_switch s1 on mac: sub → work (from conv1)"})
}

// Every refusal says why and touches nothing: no node call, and none past the checks reaches the phone.
func TestAgentSwitchRefusals(t *testing.T) {
	assistantRow := agent("s1", "sub", proto.StatusIdle)
	assistantRow.Assistant = true
	codex := agent("s1", "sub", proto.StatusIdle)
	codex.Agent = "codex"
	extension := agent("s1", "sub", proto.StatusIdle)
	extension.SourceKind = "vscode"
	offline := agent("s1", "sub", proto.StatusOffline)
	for _, tc := range []struct {
		name    string
		row     proto.Session
		args    map[string]any
		set     func(h *fakeHost)
		want    string
		confirm bool // the refusal comes after the phone
	}{
		{"no launcher", agent("s1", "sub", proto.StatusIdle), map[string]any{"text": "x"}, nil,
			"launcher is required: the name of a launcher on the agent's computer", false},
		{"no such agent", agent("s2", "sub", proto.StatusIdle), map[string]any{"launcher": "work", "text": "x"}, nil,
			"no such agent", false},
		{"an unresolved approval", agent("s1", "sub", proto.StatusIdle), map[string]any{"launcher": "work", "text": "x"},
			func(h *fakeHost) { h.unresolved["mac/s1"] = true },
			"s1 has an unresolved approval or question waiting for the owner: resolve it directly first; switching never grants or dismisses approvals. Nothing was done", false},
		{"an assistant conversation", assistantRow, map[string]any{"launcher": "work", "text": "x"}, nil,
			"that is an assistant conversation, not a coding agent: its launcher is chosen in Model settings. Nothing was done", false},
		{"in an editor", extension, map[string]any{"launcher": "work", "text": "x"}, nil,
			"s1 runs in vscode, which keeps its own launcher: only a Claude Code agent in a terminal moves. Nothing was done", false},
		{"another agent", codex, map[string]any{"launcher": "work", "text": "x"}, nil,
			"s1 runs codex: only a Claude Code agent moves to another launcher. Nothing was done", false},
		{"stopped", offline, map[string]any{"launcher": "work", "text": "x"}, nil,
			"s1 has stopped, so it was not moved. agents_switch can make its next resume (the user's Resume, or agent_send with resume) come up on the launcher, or start a new agent with agent_start in its directory on that launcher. Nothing was done", false},
		{"read-only", agent("s1", "sub", proto.StatusIdle), map[string]any{"launcher": "work", "text": "x"},
			func(h *fakeHost) { h.readOnly["s1"] = true },
			"s1 has stopped, so it was not moved. agents_switch can make its next resume (the user's Resume, or agent_send with resume) come up on the launcher, or start a new agent with agent_start in its directory on that launcher. Nothing was done", false},
		{"on it already", agent("s1", "work", proto.StatusIdle), map[string]any{"launcher": "work", "text": "x"}, nil,
			"s1 runs on launcher work already: to go on, use agent_send. Nothing was done", false},
		{"no words", agent("s1", "sub", proto.StatusIdle), map[string]any{"launcher": "work"}, nil,
			"text is required: what s1 should do on the new launcher (only an agent stopped on a usage limit goes on without it). Nothing was done", false},
		{"its own quit", agent("s1", "sub", proto.StatusIdle), map[string]any{"launcher": "work", "text": " /exit "}, nil,
			"text cannot be /exit or /quit: the agent is moved to go on working. Nothing was done", false},
		{"not connected", agent("s1", "sub", proto.StatusIdle), map[string]any{"launcher": "work", "text": "x"},
			func(h *fakeHost) { h.connected["mac"] = false },
			"Mac is not connected by this manager: it cannot move agents there. Nothing was done", false},
		{"an older node", agent("s1", "sub", proto.StatusIdle), map[string]any{"launcher": "work", "text": "x"},
			func(h *fakeHost) { h.announced["mac/"+nodeproto.LauncherSwitchNow] = false },
			"Mac cannot move an agent to another launcher now: its node is offline or older than this. Update it; meanwhile the user can switch it from the agent's chat on the web. Nothing was done", false},
		{"out of scope", agent("s1", "sub", proto.StatusIdle), map[string]any{"launcher": "work", "text": "x"},
			func(h *fakeHost) { h.scopeErr = errors.New("work is out of this computer's scope") },
			"work is out of this computer's scope. Nothing was done", false},
		{"the task's supervisor unread", agent("s1", "sub", proto.StatusIdle), map[string]any{"launcher": "work", "text": "x"},
			func(h *fakeHost) { h.supervisedErr = errors.New("to-dos unavailable") },
			"to-dos unavailable", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			h.SetSessions("mac", tc.row)
			if tc.set != nil {
				tc.set(h)
			}
			a := map[string]any{"machine": "mac", "session_id": "s1"}
			maps.Copy(a, tc.args)
			got, err := New(h, &Queue{}).AgentSwitch(context.Background(), "server", "conv1", args(t, a))
			if err == nil || err.Error() != tc.want || got != "" {
				t.Fatalf("got %q, %v; want the error %q", got, err, tc.want)
			}
			if calls := h.nodeCalls(); len(calls) != 0 {
				t.Fatalf("node calls: %+v", calls)
			}
			if asked := len(h.confirms) == 1; asked != tc.confirm {
				t.Fatalf("confirmations: %+v", h.confirms)
			}
		})
	}
}

// A switch the owner did not let go moves nothing, and the model is told how the card ended.
func TestAgentSwitchTheOwnerDidNotLetGo(t *testing.T) {
	h := newHost(t)
	h.SetSessions("mac", agent("s1", "sub", proto.StatusIdle))
	h.allow, h.outcome = false, proto.OutcomeDeclined
	got, err := New(h, &Queue{}).AgentSwitch(context.Background(), "server", "conv1", args(t, map[string]any{"machine": "mac", "session_id": "s1", "launcher": "work", "text": "x"}))
	if err != nil || got != "not done: the agent was not moved and nothing was sent" {
		t.Fatalf("got %q, %v", got, err)
	}
	equal(t, "not done", h.notDone, []notDoneAsk{{proto.OutcomeDeclined,
		"The user declined on the phone: the agent was not moved and nothing was sent.", "the agent was not moved and nothing was sent"}})
	if calls := h.nodeCalls(); len(calls) != 0 {
		t.Fatalf("node calls: %+v", calls)
	}
}

// A switch whose message did not go is dropped again by picking the launcher the agent ran on; one off its launcher
// that was asked back onto it is left to the node, since picking that launcher is the switch back.
func TestAgentSwitchDropsASwitchWhoseMessageDidNotGo(t *testing.T) {
	refused := &rpc.Error{Code: proto.CodeSwitchBusy, Message: "busy"}
	h := newHost(t)
	h.SetSessions("mac", agent("s1", "sub", proto.StatusIdle))
	h.answer = func(method string, _ map[string]any) error {
		if method == assistantwire.DeviceSessionSend {
			return refused
		}
		return nil
	}
	_, err := New(h, &Queue{}).AgentSwitch(context.Background(), "server", "conv1", args(t, map[string]any{"machine": "mac", "session_id": "s1", "launcher": "work", "text": "x"}))
	if err == nil || err.Error() != "s1 was not moved to work: busy. Nothing was sent" {
		t.Fatalf("err %v", err)
	}
	equal(t, "node calls", h.nodeCalls(), []nodeCall{
		{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s1", "launcher": "work", "from": "sub"}},
		{"mac", assistantwire.DeviceSessionSend, map[string]any{"session_id": "s1", "text": "x", "apply_switch": true, "switch_now": true}},
		{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s1", "launcher": "sub", "from": "sub"}},
	})
	equal(t, "log", h.Logs(), []string(nil))

	back := newHost(t)
	off := agent("s1", "kimi", proto.StatusIdle)
	off.OffLauncher = true
	back.SetSessions("mac", off)
	back.answer = h.answer
	_, err = New(back, &Queue{}).AgentSwitch(context.Background(), "server", "conv1", args(t, map[string]any{"machine": "mac", "session_id": "s1", "launcher": "kimi", "text": "x"}))
	if err == nil || err.Error() != "s1 was not moved to kimi: busy. Nothing was sent" {
		t.Fatalf("the switch back: err %v", err)
	}
	// No third call: picking kimi again would not drop the switch back, it is the switch back.
	equal(t, "the switch back's node calls", back.nodeCalls(), []nodeCall{
		{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s1", "launcher": "kimi", "from": "kimi"}},
		{"mac", assistantwire.DeviceSessionSend, map[string]any{"session_id": "s1", "text": "x", "apply_switch": true, "switch_now": true}},
	})
	equal(t, "the switch back's log", back.Logs(), []string(nil))
}

// A switch the node has begun goes on when its caller stops waiting: the node calls run on a context of their own.
func TestAgentSwitchOutlivesItsCaller(t *testing.T) {
	h := newHost(t)
	h.SetSessions("mac", agent("s1", "sub", proto.StatusIdle))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var callErrs []error
	h.HandleCalls(func(cctx context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceSessionModes {
			cancel() // the caller stops waiting once the pick is made
		}
		mu.Lock()
		defer mu.Unlock()
		callErrs = append(callErrs, cctx.Err())
		return nil, nil
	})
	if _, err := New(h, &Queue{}).AgentSwitch(ctx, "server", "conv1", args(t, map[string]any{"machine": "mac", "session_id": "s1", "launcher": "work", "text": "x"})); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	equal(t, "the calls' contexts", callErrs, []error{nil, nil})
}

// What agents_switch plans for each agent, by its state, as its preview says: nothing is asked or moved. The filters
// keep the computer asked for and leave out the archived agents; a loop counts as busy.
func TestAgentsSwitchPreviewPlansEachAgentByItsState(t *testing.T) {
	h := newHost(t)
	box := assistantwire.Device{ID: "box", Name: "Box"}
	h.SetDevices(mac, box)
	persona := agent("s4stop", "sub", proto.StatusOffline)
	persona.StartedByPersona = true
	stranger := agent("s5gone", "sub", proto.StatusOffline)
	waiting := agent("s6wait", "sub", proto.StatusBlocked)
	h.unresolved["mac/s6wait"] = true
	assistantRow := agent("s7chat", "sub", proto.StatusIdle)
	assistantRow.Assistant = true
	looping := agent("sxloop", "sub", proto.StatusIdle)
	looping.Loop = &proto.LoopInfo{Kind: "goal"}
	archived := agent("syarch", "sub", proto.StatusIdle)
	archived.Archived = true
	elsewhere := agent("szbox", "sub", proto.StatusIdle)
	elsewhere.MachineID = "box"
	h.SetSessions("mac", agent("s3busy", "sub", proto.StatusWorking), agent("s2idle", "sub", proto.StatusIdle), limited("s1limit"),
		persona, stranger, waiting, assistantRow, agent("s8there", "work", proto.StatusIdle), agent("s9other", "kimi", proto.StatusIdle),
		looping, archived)
	h.SetSessions("box", elsewhere)
	got, err := New(h, &Queue{}).AgentsSwitch(context.Background(), "server", "conv1",
		args(t, map[string]any{"launcher": "work", "from_launcher": "sub", "machine": "Mac", "preview": true}))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "answer", got, "Preview, nothing done yet (→ launcher work): 1 switched_and_continued, 1 switched, 1 switched_on_resume, 2 queued, 1 refused\n"+
		"- s1limit · machine=mac session_id=s1limit · launcher=sub: will switch now and continue (its usage limit stopped it)\n"+
		"- s2idle · machine=mac session_id=s2idle · launcher=sub: will switch now, nothing sent (idle)\n"+
		"- s3busy · machine=mac session_id=s3busy · launcher=sub: will be queued: busy now, switches when its turn ends\n"+
		"- s4stop · machine=mac session_id=s4stop · launcher=sub: stopped: will switch, takes effect when it is resumed\n"+
		"- s6wait · machine=mac session_id=s6wait · launcher=sub: refused, nothing changed: has an unresolved approval or question: resolve it directly with the owner first; switching never grants or dismisses approvals\n"+
		"- sxloop · machine=mac session_id=sxloop · launcher=sub: will be queued: busy now, switches when its turn ends\n")
	if calls, confirms := h.nodeCalls(), h.confirms; len(calls) != 0 || len(confirms) != 0 {
		t.Fatalf("a preview moved or asked: %+v %+v", calls, confirms)
	}
	idle := readyAsk{"mac", nodeproto.LauncherSwitchIdle}
	equal(t, "node asked", h.ready, []readyAsk{idle, idle, idle, idle, idle})
	work := scopeAsk{"mac", "work"}
	equal(t, "scope asked", h.scopes, []scopeAsk{work, work, work, work, work})
}

// The agents a call names are each planned once, however often or by whichever name of their computer they are named.
func TestAgentsSwitchPlansANamedAgentOnce(t *testing.T) {
	h := newHost(t)
	h.SetSessions("mac", agent("s1", "sub", proto.StatusIdle))
	got, err := New(h, &Queue{}).AgentsSwitch(context.Background(), "server", "conv1", args(t, map[string]any{"launcher": "work", "preview": true,
		"agents": []map[string]any{{"machine": "mac", "session_id": "s1"}, {"machine": "Mac", "session_id": "s1"}}}))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "answer", got, "Preview, nothing done yet (→ launcher work): 1 switched\n"+
		"- s1 · machine=mac session_id=s1 · launcher=sub: will switch now, nothing sent (idle)\n")
	equal(t, "node asked", h.ready, []readyAsk{{"mac", nodeproto.LauncherSwitchIdle}})
}

// The batch goes after one confirmation: the idle agent is switched with nothing sent, the one its limit stopped
// goes on with the continuation, the stopped one's resume is pointed at the launcher, the busy one is queued and the
// queue saved, and one the node finds busy is queued too.
func TestAgentsSwitchCarriesOutTheBatch(t *testing.T) {
	h := newHost(t)
	persona := agent("s4stop", "sub", proto.StatusOffline)
	persona.StartedByPersona = true
	h.SetSessions("mac", limited("s1limit"), agent("s2idle", "sub", proto.StatusIdle), agent("s3busy", "sub", proto.StatusWorking),
		persona, agent("s5full", "sub", proto.StatusIdle))
	h.answer = func(method string, p map[string]any) error {
		if method == assistantwire.DeviceSessionSwitch && p["session_id"] == "s5full" && p["launcher"] == nil {
			return &rpc.Error{Code: proto.CodeSwitchBusy, Message: "busy"}
		}
		return nil
	}
	var q Queue
	in := args(t, map[string]any{"launcher": "work", "model": "m1"})
	got, err := New(h, &q).AgentsSwitch(context.Background(), "server", "conv1", in)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "answer", got, "Done (→ launcher work): 1 switched_and_continued, 1 switched, 1 switched_on_resume, 2 queued\n"+
		"- s1limit · machine=mac session_id=s1limit · launcher=sub: switched and continued\n"+
		"- s2idle · machine=mac session_id=s2idle · launcher=sub: switched, nothing sent; it waits there for the next message\n"+
		"- s3busy · machine=mac session_id=s3busy · launcher=sub: queued: busy now, switches when its turn ends\n"+
		"- s4stop · machine=mac session_id=s4stop · launcher=sub: switched (takes effect when resumed): its next Resume comes up there\n"+
		"- s5full · machine=mac session_id=s5full · launcher=sub: queued: busy now, switches when its turn ends\n")
	equal(t, "confirmation", h.confirms, []confirmAsk{{"server", "conv1", "agents_switch", "",
		"→ work\n\ns1limit · Mac (switched_and_continued)\ns2idle · Mac (switched)\ns3busy · Mac (queued)\ns4stop · Mac (switched_on_resume)\ns5full · Mac (switched)", string(in)}})
	bySession := map[string][]nodeCall{}
	for _, c := range h.nodeCalls() {
		id := c.params["session_id"].(string)
		bySession[id] = append(bySession[id], c)
	}
	pick := func(id string) nodeCall {
		return nodeCall{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": id, "launcher": "work", "from": "sub", "model": "m1"}}
	}
	equal(t, "calls", bySession, map[string][]nodeCall{
		"s1limit": {pick("s1limit"), {"mac", assistantwire.DeviceSessionSend, map[string]any{"session_id": "s1limit",
			"text": prompts.RenderAgentLimitContinue(answerlang.Of("")), "apply_switch": true, "switch_now": true,
			"message_source": &proto.MessageSource{Kind: proto.SourceAutoContinue}}}},
		"s2idle": {pick("s2idle"), {"mac", assistantwire.DeviceSessionSwitch, map[string]any{"session_id": "s2idle"}}},
		"s4stop": {{"mac", assistantwire.DeviceSessionSwitch, map[string]any{"session_id": "s4stop", "launcher": "work", "from": "sub", "model": "m1"}}},
		"s5full": {pick("s5full"), {"mac", assistantwire.DeviceSessionSwitch, map[string]any{"session_id": "s5full"}},
			{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s5full", "launcher": "sub", "from": "sub"}}},
	})
	_, items, _, _ := q.QueueStateForTest()
	for k, w := range items {
		if w.At.IsZero() || w.seq == 0 {
			t.Fatalf("%s queued without its time or generation: %+v", k, w)
		}
		w.At, w.seq = time.Time{}, 0
		items[k] = w
	}
	queued := map[string]queuedSwitch{
		"mac/s3busy": {Machine: "mac", Session: "s3busy", Launcher: "work", Model: "m1", From: "sub", By: "conv1"},
		"mac/s5full": {Machine: "mac", Session: "s5full", Launcher: "work", Model: "m1", From: "sub", By: "conv1"},
	}
	equal(t, "queue", items, queued)
	// The store keeps the same switches, without their generation, which is the queue's own.
	var saved map[string]queuedSwitch
	if ok, err := h.Store().Setting(context.Background(), switchQueueKey, &saved); !ok || err != nil {
		t.Fatalf("saved %v, %v", ok, err)
	}
	for k, w := range saved {
		if w.At.IsZero() {
			t.Fatalf("%s saved without its time: %+v", k, w)
		}
		w.At = time.Time{}
		saved[k] = w
	}
	equal(t, "saved", saved, queued)
	equal(t, "supervision read", h.supervisions, []supervisionAsk{{"conv1", "mac", "s1limit"}})
	idle := readyAsk{"mac", nodeproto.LauncherSwitchIdle}
	equal(t, "node asked", h.ready, []readyAsk{idle, idle, idle, idle, idle})
	work := scopeAsk{"mac", "work"}
	equal(t, "scope asked", h.scopes, []scopeAsk{work, work, work, work, work})
	equal(t, "not done", h.notDone, []notDoneAsk(nil))
	logs := h.Logs()
	slices.Sort(logs)
	equal(t, "log", logs, []string{
		"agents_switch s1limit on mac: sub → work (switched_and_continued, from conv1)",
		"agents_switch s2idle on mac: sub → work (switched, from conv1)",
		"agents_switch s3busy on mac: queued → work for the end of its turn",
		"agents_switch s4stop on mac: stopped; resumes on work now (from conv1)",
		"agents_switch s5full on mac: queued → work for the end of its turn",
	})
}

// The batch the owner did not let go moves nothing and queues nothing.
func TestAgentsSwitchTheOwnerDidNotLetGo(t *testing.T) {
	h := newHost(t)
	h.SetSessions("mac", agent("s1", "sub", proto.StatusWorking))
	h.allow, h.outcome = false, "expired"
	var q Queue
	got, err := New(h, &q).AgentsSwitch(context.Background(), "server", "conv1", args(t, map[string]any{"launcher": "work"}))
	if err != nil || got != "not done: no agent was moved and nothing was sent" {
		t.Fatalf("got %q, %v", got, err)
	}
	equal(t, "not done", h.notDone, []notDoneAsk{{"expired", "The user declined on the phone: no agent was moved and nothing was sent.",
		"no agent was moved and nothing was sent"}})
	if loaded, items, _, _ := q.QueueStateForTest(); loaded || len(items) != 0 || len(h.nodeCalls()) != 0 {
		t.Fatalf("queued %v %+v, calls %+v", loaded, items, h.nodeCalls())
	}
}

// A queued switch goes when its agent's turn ends; it is dropped when its agent stopped, went, moved meanwhile, runs
// there already, waits on the owner, or was queued over a day ago; it stays while the agent is busy.
func TestQueueRunsAtTheEndOfATurnAndDropsWhatNoLongerApplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHost(t)
		now := time.Now().UTC()
		old := now.Add(-25 * time.Hour)
		moved := agent("s4moved", "kimi", proto.StatusIdle)
		waiting := agent("s6wait", "sub", proto.StatusBlocked)
		h.unresolved["mac/s6wait"] = true
		h.SetSessions("mac", agent("s1done", "sub", proto.StatusIdle), agent("s2busy", "sub", proto.StatusWorking),
			agent("s3gone", "sub", proto.StatusOffline), moved, agent("s5there", "work", proto.StatusIdle), waiting,
			agent("s7old", "sub", proto.StatusIdle), agent("s8other", "sub", proto.StatusIdle))
		var q Queue
		queued := func(id string, at time.Time) queuedSwitch {
			return queuedSwitch{Machine: "mac", Session: id, Launcher: "work", From: "sub", At: at}
		}
		items := map[string]queuedSwitch{}
		for _, id := range []string{"s1done", "s2busy", "s3gone", "s4moved", "s5there", "s6wait", "s9absent"} {
			items["mac/"+id] = queued(id, now)
		}
		items["mac/s7old"] = queued("s7old", old)
		other := queuedSwitch{Machine: "box", Session: "s8other", Launcher: "work", From: "sub", At: now}
		items["box/s8other"] = other
		q.SeedQueueForTest(true, items, nil, nil)
		c := New(h, &q)
		c.Listed("mac")
		synctest.Wait()
		equal(t, "node calls", h.nodeCalls(), []nodeCall{
			{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s1done", "launcher": "work", "from": "sub"}},
			{"mac", assistantwire.DeviceSessionSwitch, map[string]any{"session_id": "s1done"}},
		})
		_, left, running, _ := q.QueueStateForTest()
		equal(t, "left", left, map[string]queuedSwitch{"mac/s2busy": queued("s2busy", now), "box/s8other": other})
		equal(t, "running", running, map[string]bool{})
		if c.QueuedLauncher("mac", "s2busy") != "work" || c.QueuedLauncher("mac", "s1done") != "" {
			t.Fatal("QueuedLauncher does not read the queue")
		}
		var saved map[string]queuedSwitch
		if _, err := h.Store().Setting(context.Background(), switchQueueKey, &saved); err != nil {
			t.Fatal(err)
		}
		equal(t, "saved", saved, map[string]queuedSwitch{"mac/s2busy": queued("s2busy", now), "box/s8other": other})
		logs := h.Logs()
		slices.Sort(logs)
		equal(t, "log", logs, []string{
			"agents_switch s1done on mac: queued switch sub → work carried out (continued: false)",
			"agents_switch s3gone on mac: queued switch to work dropped: it stopped or is gone",
			"agents_switch s4moved on mac: queued switch to work dropped: it moved to another launcher meanwhile",
			"agents_switch s5there on mac: queued switch to work dropped: it runs there already",
			"agents_switch s6wait on mac: queued switch to work dropped: has an unresolved approval or question",
			"agents_switch s7old on mac: queued switch to work dropped: queued over a day ago",
			"agents_switch s9absent on mac: queued switch to work dropped: it stopped or is gone",
		})
	})
}

// A queued agent its limit stopped goes on with the continuation; one that stopped meanwhile, which Persona
// started, has its resume pointed at the launcher instead.
func TestQueueContinuesOrRetargetsWhatStoppedMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHost(t)
		persona := agent("s2stop", "sub", proto.StatusOffline)
		persona.StartedByPersona = true
		h.SetSessions("mac", limited("s1limit"), persona)
		var q Queue
		now := time.Now().UTC()
		q.SeedQueueForTest(true, map[string]queuedSwitch{
			"mac/s1limit": {Machine: "mac", Session: "s1limit", Launcher: "work", Effort: "low", From: "sub", At: now},
			"mac/s2stop":  {Machine: "mac", Session: "s2stop", Launcher: "work", Model: "m2", From: "sub", At: now},
		}, nil, nil)
		New(h, &q).runSwitchQueue(context.Background(), "mac")
		synctest.Wait()
		bySession := map[string][]nodeCall{}
		for _, c := range h.nodeCalls() {
			id := c.params["session_id"].(string)
			bySession[id] = append(bySession[id], c)
		}
		equal(t, "calls", bySession, map[string][]nodeCall{
			"s1limit": {{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s1limit", "launcher": "work", "from": "sub", "effort": "low"}},
				{"mac", assistantwire.DeviceSessionSend, map[string]any{"session_id": "s1limit", "text": prompts.RenderAgentLimitContinue(answerlang.Of("")),
					"apply_switch": true, "switch_now": true, "message_source": &proto.MessageSource{Kind: proto.SourceAutoContinue}}}},
			"s2stop": {{"mac", assistantwire.DeviceSessionSwitch, map[string]any{"session_id": "s2stop", "launcher": "work", "from": "sub", "model": "m2"}}},
		})
		if _, left, _, _ := q.QueueStateForTest(); len(left) != 0 {
			t.Fatalf("left %+v", left)
		}
	})
}

// A queued switch the node finds busy again stays, and is not tried again before switchRetryAfter; queueing it anew
// clears the wait.
func TestQueueTriesABusyAgentAgainLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHost(t)
		h.SetSessions("mac", agent("s1", "sub", proto.StatusIdle))
		h.answer = func(method string, _ map[string]any) error {
			if method == assistantwire.DeviceSessionSwitch {
				return &rpc.Error{Code: proto.CodeSwitchBusy, Message: "busy"}
			}
			return nil
		}
		var q Queue
		c := New(h, &q)
		w := queuedSwitch{Machine: "mac", Session: "s1", Launcher: "work", From: "sub", At: time.Now().UTC()}
		q.SeedQueueForTest(true, map[string]queuedSwitch{"mac/s1": w}, nil, nil)
		c.runSwitchQueue(context.Background(), "mac")
		synctest.Wait()
		_, items, running, retry := q.QueueStateForTest()
		equal(t, "kept", items, map[string]queuedSwitch{"mac/s1": w})
		equal(t, "running", running, map[string]bool{})
		equal(t, "retry", retry, map[string]time.Time{"mac/s1": time.Now().Add(switchRetryAfter)})
		equal(t, "log", h.Logs(), []string{"agents_switch s1 on mac: queued switch to work waits: busy again"})

		calls := len(h.nodeCalls())
		c.runSwitchQueue(context.Background(), "mac")
		synctest.Wait()
		if got := len(h.nodeCalls()); got != calls {
			t.Fatalf("tried again before the wait was over: %d calls, had %d", got, calls)
		}
		c.queueSwitch(context.Background(), &switchItem{m: mac, c: agent("s1", "sub", proto.StatusWorking)}, switchTarget{Launcher: "work"}, "conv2")
		if _, _, _, retry := q.QueueStateForTest(); len(retry) != 0 {
			t.Fatalf("queued anew, still waits: %v", retry)
		}
	})
}

// The queue is read from the store once: what was queued meanwhile stays, a read that fails is tried again on the
// next look, and without a store a session list runs nothing while nothing was ever queued.
func TestQueueLoadsOnce(t *testing.T) {
	h := newHost(t)
	stored := queuedSwitch{Machine: "mac", Session: "s1", Launcher: "work", From: "sub", At: time.Unix(100, 0).UTC()}
	if err := h.Store().PutSetting(context.Background(), switchQueueKey, map[string]queuedSwitch{"mac/s1": stored}); err != nil {
		t.Fatal(err)
	}
	var q Queue
	c := New(h, &q)
	meanwhile := queuedSwitch{Machine: "mac", Session: "s2", Launcher: "kimi", From: "sub", At: time.Unix(200, 0).UTC()}
	q.SeedQueueForTest(false, map[string]queuedSwitch{"mac/s2": meanwhile}, nil, nil)
	h.MemStore().FailSettings(errors.New("read failed"))
	c.loadSwitchQueue(context.Background())
	if loaded, items, _, _ := q.QueueStateForTest(); loaded || len(items) != 1 {
		t.Fatalf("a failed read loaded it: %v %+v", loaded, items)
	}
	equal(t, "log", h.Logs(), []string{"switch queue: read: read failed"})
	h.MemStore().FailSettings(nil)
	c.loadSwitchQueue(context.Background())
	loaded, items, running, retry := q.QueueStateForTest()
	equal(t, "loaded", loaded, true)
	equal(t, "items", items, map[string]queuedSwitch{"mac/s1": stored, "mac/s2": meanwhile})
	equal(t, "running", running, map[string]bool{})
	equal(t, "retry", retry, map[string]time.Time{})
	later := queuedSwitch{Machine: "mac", Session: "s3", Launcher: "work", From: "sub", At: time.Unix(300, 0).UTC()}
	if err := h.Store().PutSetting(context.Background(), switchQueueKey, map[string]queuedSwitch{"mac/s3": later}); err != nil {
		t.Fatal(err)
	}
	c.loadSwitchQueue(context.Background())
	if _, items, _, _ := q.QueueStateForTest(); len(items) != 2 {
		t.Fatalf("read twice: %+v", items)
	}

	bare := newHost(t)
	bare.SetStore(nil)
	bare.SetSessions("mac", agent("s1", "sub", proto.StatusIdle))
	var none Queue
	New(bare, &none).Listed("mac")
	if loaded, _, _, _ := none.QueueStateForTest(); loaded {
		t.Fatal("a list without a store and without a queued switch read the queue")
	}
	New(bare, &none).saveSwitchQueue(context.Background())
	if logs := bare.Logs(); len(logs) != 0 {
		t.Fatalf("logs %v", logs)
	}
}

// The usage-limit question with stop and wait selected is all an agent may wait on for its switch to go now: next
// to any other card, or with another choice selected, the switch waits on the owner.
func TestTheUsageLimitQuestionAloneLetsTheSwitchGo(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "screen", "testdata", "claude-limit-question.txt"))
	if err != nil {
		t.Fatal(err)
	}
	stop := string(raw)
	other := strings.Replace(strings.Replace(stop, "❯ 1.", "  1.", 1), "  2.", "❯ 2.", 1)
	card := func(kind, id, screen string) proto.Interaction {
		return proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: kind, Screen: screen}
	}
	blocked := agent("s1", "sub", proto.StatusBlocked)
	blocked.PendingInteractions = 1
	for _, tc := range []struct {
		name  string
		cards []proto.Interaction
		goes  bool
	}{
		{"stop and wait selected", []proto.Interaction{card(proto.IxScreen, "a", stop)}, true},
		{"another choice", []proto.Interaction{card(proto.IxScreen, "a", other)}, false},
		{"beside a permission", []proto.Interaction{card(proto.IxScreen, "a", stop), card(proto.IxPermission, "b", "")}, false},
		{"no card yet", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			h.cards = tc.cards
			h.unresolved["mac/s1"] = true
			c := New(h, &Queue{})
			if got := c.limitQuestionOnly(blocked); got != tc.goes {
				t.Fatalf("limitQuestionOnly = %v", got)
			}
			if got := c.switchAwaitsOwner(blocked); got == tc.goes {
				t.Fatalf("switchAwaitsOwner = %v", got)
			}
			if got := c.stoppedOnLimit(blocked); got != tc.goes {
				t.Fatalf("stoppedOnLimit = %v", got)
			}
		})
	}
}

func TestSwitchWaitsOnlyForBlockingBackground(t *testing.T) {
	s := proto.Session{Status: proto.StatusIdle, Background: []proto.BackgroundTask{{Kind: "shell", Daemon: true}}}
	if switchWaits(s) {
		t.Fatal("daemon delayed switch")
	}
	s.Background = append(s.Background, proto.BackgroundTask{Kind: "monitor"})
	if !switchWaits(s) {
		t.Fatal("switch ignored active monitor")
	}
}

type failReadOnceStore struct {
	platform.Store
	mu       sync.Mutex
	failNext bool
	err      error
}

func (s *failReadOnceStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	fail := s.failNext
	s.failNext = false
	err := s.err
	s.mu.Unlock()
	if fail {
		return false, err
	}
	return s.Store.Setting(ctx, key, out)
}

// A transient read failure while loading the switch queue must not let a subsequent write wipe previously persisted
// switches, and once the later load succeeds it must persist any items queued in memory during the outage.
func TestQueueSaveBeforeLoadPreservesStoredSwitches(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	mem := h.MemStore()
	stored := queuedSwitch{Machine: "mac", Session: "s1", Launcher: "work", From: "sub", At: time.Unix(100, 0).UTC(), By: "conv1"}
	if err := mem.PutSetting(ctx, switchQueueKey, map[string]queuedSwitch{"mac/s1": stored}); err != nil {
		t.Fatal(err)
	}
	h.SetStore(&failReadOnceStore{Store: mem, failNext: true, err: errors.New("transient read failed")})

	var q Queue
	c := New(h, &q)
	if got := c.queueSwitch(ctx, &switchItem{m: mac, c: agent("s2", "sub", proto.StatusWorking)}, switchTarget{Launcher: "kimi"}, "conv2"); got != switchQueued {
		t.Fatalf("queueSwitch = %q, want %q", got, switchQueued)
	}

	var saved map[string]queuedSwitch
	if ok, err := mem.Setting(ctx, switchQueueKey, &saved); !ok || err != nil {
		t.Fatalf("read store after failed load: ok=%v err=%v", ok, err)
	}
	equal(t, "stored switches preserved before load", saved, map[string]queuedSwitch{"mac/s1": stored})

	// Once the database recovers, loading merges the pre-load queued item and persists both entries.
	c.loadSwitchQueue(ctx)
	loaded, items, _, _ := q.QueueStateForTest()
	equal(t, "loaded", loaded, true)
	if _, ok := items["mac/s1"]; !ok {
		t.Fatalf("merged queue missing persisted mac/s1: %+v", items)
	}
	if _, ok := items["mac/s2"]; !ok {
		t.Fatalf("merged queue missing pre-load mac/s2: %+v", items)
	}

	var persisted map[string]queuedSwitch
	if ok, err := mem.Setting(ctx, switchQueueKey, &persisted); !ok || err != nil {
		t.Fatalf("read store after recovery load: ok=%v err=%v", ok, err)
	}
	if _, ok := persisted["mac/s1"]; !ok {
		t.Fatalf("persisted queue missing mac/s1: %+v", persisted)
	}
	if got, ok := persisted["mac/s2"]; !ok || got.Launcher != "kimi" || got.By != "conv2" {
		t.Fatalf("persisted queue missing merged mac/s2: %+v", persisted)
	}
}

// A queued usage-limit continuation for an agent supervised by another conversation must be framed as a side
// conversation, matching immediate switches.
func TestQueuedLimitContinueWrapsSideConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHost(t)
		h.SetHello(assistantwire.Hello{Locale: "ja"})
		h.SetSessions("mac", limited("s1limit"))
		h.supervised = true
		var q Queue
		now := time.Now().UTC()
		q.SeedQueueForTest(true, map[string]queuedSwitch{
			"mac/s1limit": {Machine: "mac", Session: "s1limit", Launcher: "work", From: "sub", At: now, By: "conv1"},
		}, nil, nil)
		New(h, &q).runSwitchQueue(context.Background(), "mac")
		synctest.Wait()

		wantText := prompts.RenderSideConversation(prompts.RenderAgentLimitContinue(answerlang.Of("ja")))
		equal(t, "supervision read", h.supervisions, []supervisionAsk{{"conv1", "mac", "s1limit"}})
		equal(t, "node calls", h.nodeCalls(), []nodeCall{
			{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s1limit", "launcher": "work", "from": "sub"}},
			{"mac", assistantwire.DeviceSessionSend, map[string]any{
				"session_id":     "s1limit",
				"text":           wantText,
				"apply_switch":   true,
				"switch_now":     true,
				"message_source": &proto.MessageSource{Kind: proto.SourceAutoContinue},
			}},
		})
	})
}
