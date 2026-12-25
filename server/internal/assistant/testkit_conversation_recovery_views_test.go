package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// guestExt is the extensions' tools for the guest tests: a connector's two (lark_agent_reply, lark_chats) and Cua's (platformtest.GuestExt).
type guestExt = platformtest.GuestExt

// callAssistantMCP is conversation session's mcp.call of name with args on machine.
func callAssistantMCP(t *testing.T, ctx context.Context, s *Service, machine, session, name, args string) proto.ToolResult {
	return platformtest.MCPCall(t, ctx, s.NodeRequest, machine, session, name, args, true)
}

// settingsToolAs is persona_settings as conversation session on the server calls it: its text, and whether it refused.
func settingsToolAs(ctx context.Context, s *Service, session string) func(args string) (string, bool) {
	return func(args string) (string, bool) {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: session})
		return r.Content[0].Text, r.IsError
	}
}

func guestService(t *testing.T) (*fakeHub, *Service, *guestExt) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server"}
	s := newTestService(t, f)
	ext := &guestExt{}
	s.SetExtensions(ext)
	return f, s, ext
}

func postConversation(t *testing.T, s *Service, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(body))
	r.Header.Set(RoleHeader, "extension")
	r.Header.Set(ExtensionHeader, "larkext")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

// ownerParams are what the hub asks for before it sends the owner's message params (nil: "go on") to conversation id
// (assistant.send_params, as hub/send.go does): the role policy they carry, or their refusal. How the send went is the
// test's to tell (hubSent).
func ownerParams(t *testing.T, s *Service, id string, params map[string]any) (string, error) {
	t.Helper()
	b := &BusHub{svc: s, helloed: make(chan struct{})}
	close(b.helloed) // the hub's hello is answered: the request does not wait for it
	if params == nil {
		params = map[string]any{"text": "go on"}
	}
	raw, err := json.Marshal(assistantwire.SendParams{MachineID: "server", SessionID: id, Params: params, Human: true})
	if err != nil {
		t.Fatal(err)
	}
	out, err := b.request(context.Background(), assistantwire.MethodSendParams, raw)
	if err != nil {
		return "", err
	}
	sent, _ := out.(map[string]any)["params"].(map[string]any)
	policy, _ := sent["supervision_instructions"].(string)
	return policy, nil
}

// ownerPolicy is the role policy the owner's next message to conversation id carries; the hub has yet to tell how it
// went (hubSent).
func ownerPolicy(t *testing.T, s *Service, id string) string {
	t.Helper()
	policy, err := ownerParams(t, s, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

// hubSent is the hub's notice of how the owner's message to conversation id went (session.assistant_sent), naming no
// message: one sent without a client_msg_id, or an older hub's notice.
func hubSent(s *Service, id, outcome string) {
	hubSentID(s, id, "", outcome)
}

// hubSentID is the hub's notice of how the owner's message msg (its client_msg_id) to conversation id went.
func hubSentID(s *Service, id, msg, outcome string) {
	s.ConversationSent(context.Background(), ConversationSent{MachineID: "server", SessionID: id, Outcome: outcome, ClientMsgID: msg})
}

// ownerMessage is the role policy the owner's message msg (its client_msg_id) to conversation id is sent with; the hub
// has yet to tell how it went (hubSentID).
func ownerMessage(t *testing.T, s *Service, id, msg string) string {
	t.Helper()
	policy, err := ownerParams(t, s, id, map[string]any{"text": "go on", "client_msg_id": msg})
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

// within waits for c, failing the test after a bound instead of hanging when a regression never sends.
func within[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	return recvWithin(t, c, 30*time.Second, what+" never came")
}

// recvWithin is c's next value, failing with msg after d: within with its own bound and failure text.
func recvWithin[T any](t testing.TB, c <-chan T, d time.Duration, msg string) (v T) {
	t.Helper()
	select {
	case v = <-c:
	case <-time.After(d):
		t.Fatal(msg)
	}
	return v
}

// dispatchedPolicy is the role policy the owner's next message to conversation id is sent with, which the node takes.
func dispatchedPolicy(t *testing.T, s *Service, id string) string {
	t.Helper()
	policy := ownerPolicy(t, s, id)
	hubSent(s, id, assistantwire.ConversationDelivered)
	return policy
}

// managerSend is the manager's own message to conversation id (call), with the role policy it carried and the node's
// answer.
func managerSend(s *Service, id string) (string, error) {
	p := map[string]any{"session_id": id, "text": "a supervision message"}
	err := s.call(context.Background(), "server", DeviceSessionSend, p, nil)
	policy, _ := p["supervision_instructions"].(string)
	return policy, err
}

func nodeTakes(string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }

// noticeBus has the hub's notices reach s as the bus takes them: read off the connection they came on (queueEvent
// stamps it), then handed to ConversationSent as event hands them, here at once rather than on a goroutine of their
// own. hello is the hub's answer to a new connection's hello (onHello).
type noticeBus struct {
	t *testing.T
	b *BusHub
	s *Service
}

func newNoticeBus(t *testing.T, s *Service) *noticeBus {
	b := NewBusHub(BusOptions{Logf: t.Logf})
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // what onHello starts once a connection is up never starts: none is
	b.mu.Lock()
	b.svc, b.ctx = s, ctx
	b.mu.Unlock()
	return &noticeBus{t, b, s}
}

func (n *noticeBus) hello() {
	n.t.Helper()
	_, hello := n.b.client.OnConnecting()
	if err := hello(json.RawMessage(`{}`)); err != nil {
		n.t.Fatal(err)
	}
}

// read is the notice of how the owner's message msg (its client_msg_id; "" none) to the lead went, as the bus reads it
// off the current connection; handle hands it on.
func (n *noticeBus) read(msg, outcome string) busEvent {
	n.t.Helper()
	raw, err := json.Marshal(ConversationSent{MachineID: "server", SessionID: "conv_lead", Outcome: outcome, ClientMsgID: msg})
	if err != nil {
		n.t.Fatal(err)
	}
	n.b.queueEvent(assistantwire.EventConversationSent, raw)
	ev, ok := n.b.events.take()
	if !ok {
		n.t.Fatal("the notice is not in line")
	}
	n.b.pending.Add(-1)
	return ev
}

func (n *noticeBus) handle(ev busEvent) {
	n.t.Helper()
	var p ConversationSent
	if err := json.Unmarshal(ev.params, &p); err != nil {
		n.t.Fatal(err)
	}
	n.s.ConversationSent(ev.ctx(context.Background()), p)
}

func (n *noticeBus) sent(msg, outcome string) { n.handle(n.read(msg, outcome)) }

func planArgsWithOverrides(t *testing.T, overrides map[string]any) json.RawMessage {
	t.Helper()
	task := map[string]any{
		"title":      "Fix login crash",
		"prompt":     "Fix the crash and add a regression test",
		"machine":    "box",
		"cwd":        "/code/app",
		"role":       "worker",
		"readonly":   false,
		"why":        "repository is on box",
		"permission": "bypassPermissions",
	}
	for k, v := range overrides {
		task[k] = v
	}
	raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// storeOver is a Store with some methods replaced, the shared type of the tests' failing, held or watched stores (each
// type that embeds Store costs the test binary a compiled wrapper per method): a func field set runs instead of the
// method of its name, and passes through by calling the store itself; a nil one runs the Store's own.
type storeOver struct {
	Store
	setting    func(ctx context.Context, key string, out any) (bool, error)
	putSetting func(ctx context.Context, key string, v any) error
	appendFeed func(ctx context.Context, row db.FeedRow) error
}

func (o *storeOver) Setting(ctx context.Context, key string, out any) (bool, error) {
	if o.setting != nil {
		return o.setting(ctx, key, out)
	}
	return o.Store.Setting(ctx, key, out)
}
func (o *storeOver) PutSetting(ctx context.Context, key string, v any) error {
	if o.putSetting != nil {
		return o.putSetting(ctx, key, v)
	}
	return o.Store.PutSetting(ctx, key, v)
}
func (o *storeOver) AppendFeed(ctx context.Context, row db.FeedRow) error {
	if o.appendFeed != nil {
		return o.appendFeed(ctx, row)
	}
	return o.Store.AppendFeed(ctx, row)
}

// devicesOver is a Devices whose CallNode a test replaces, as storeOver is for a Store: a nil callNode runs its own.
type devicesOver struct {
	Devices
	callNode func(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error)
}

func (o *devicesOver) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if o.callNode != nil {
		return o.callNode(ctx, id, method, params)
	}
	return o.Devices.CallNode(ctx, id, method, params)
}

// hubOver is a Hub with some methods replaced, as storeOver is for a Store: the shared type of the tests' failing, held
// or watched hubs. A func field set runs instead of the method of its name; a nil one runs the Hub's own.
type hubOver struct {
	Hub
	hello         func(ctx context.Context) (Hello, error)
	deviceCall    func(ctx context.Context, p DeviceCall) (json.RawMessage, error)
	appCall       func(ctx context.Context, p AppCall) (json.RawMessage, error)
	notifyRequest func(ctx context.Context, p NotifyRequest) (NotifyResult, error)
	broadcast     func(ctx context.Context, b Broadcast)
	tell          func(event string, params any) error
}

func (o *hubOver) Hello(ctx context.Context) (Hello, error) {
	if o.hello != nil {
		return o.hello(ctx)
	}
	return o.Hub.Hello(ctx)
}
func (o *hubOver) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if o.deviceCall != nil {
		return o.deviceCall(ctx, p)
	}
	return o.Hub.DeviceCall(ctx, p)
}
func (o *hubOver) AppCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if o.appCall != nil {
		return o.appCall(ctx, p)
	}
	return o.Hub.AppCall(ctx, p)
}
func (o *hubOver) NotifyRequest(ctx context.Context, p NotifyRequest) (NotifyResult, error) {
	if o.notifyRequest != nil {
		return o.notifyRequest(ctx, p)
	}
	return o.Hub.NotifyRequest(ctx, p)
}
func (o *hubOver) Broadcast(ctx context.Context, b Broadcast) {
	if o.broadcast == nil {
		o.Hub.Broadcast(ctx, b)
		return
	}
	o.broadcast(ctx, b)
}
func (o *hubOver) Tell(event string, params any) error {
	if o.tell != nil {
		return o.tell(event, params)
	}
	return o.Hub.Tell(event, params)
}

type switchGateMemStore struct {
	Store
	logicalSwitchStore
	conv *db.LogicalConversation
}

var _ logicalSwitchStore = (*switchGateMemStore)(nil)

func (m *switchGateMemStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	if m.conv != nil && m.conv.MachineID == machine && m.conv.SessionID == session {
		return m.conv, nil
	}
	return nil, nil
}

func (m *switchGateMemStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	if m.conv != nil {
		return []db.LogicalConversation{*m.conv}, nil
	}
	return nil, nil
}

func (m *switchGateMemStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}

type replyRecoveryMemStore struct {
	*delayedWaitTestStore
	mem *planMemStore
}

func (s *replyRecoveryMemStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.mem.pmu.Lock()
	defer s.mem.pmu.Unlock()
	for _, it := range s.mem.feed {
		if it.ID == id {
			return &it, nil
		}
	}
	return nil, nil
}

func (s *replyRecoveryMemStore) SettingsPrefix(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	return s.mem.SettingsPrefix(ctx, prefix)
}

func newReplyRecoveryMemStore() *replyRecoveryMemStore {
	mem := &planMemStore{memStore: &memStore{}}
	return &replyRecoveryMemStore{delayedWaitTestStore: &delayedWaitTestStore{Store: mem}, mem: mem}
}

type ownerActionTestStore struct {
	platformtest.MemStore
	mu                     sync.Mutex
	casAfterCommitErr      error
	casFailuresRemaining   int
	casEntered, casRelease chan struct{}
}

func (st *ownerActionTestStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	if st.casEntered != nil {
		st.casEntered <- struct{}{}
	}
	if st.casRelease != nil {
		<-st.casRelease
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.casFailuresRemaining > 0 {
		st.casFailuresRemaining--
		return false, errors.New("transient compare-and-swap failure")
	}
	saved, err := st.MemStore.CompareSetting(ctx, key, revision, value)
	if saved && st.casAfterCommitErr != nil {
		return false, st.casAfterCommitErr
	}
	return saved, err
}

func createOwnerTestBatch(t *testing.T, book *ownerActionBook, inputs ...string) ownerActionBatch {
	t.Helper()
	drafts := make([]ownerActionDraft, len(inputs))
	for i, input := range inputs {
		drafts[i] = ownerActionDraft{Tool: "mail_send", Input: json.RawMessage(input)}
	}
	batch, err := book.Create(context.Background(), "machine-1", "session-1", drafts)
	if err != nil {
		t.Fatalf("create batch: %v", err)
	}
	return batch
}

// ownerBuiltinTestStore adds the same revision-checked replacement primitive as
// Postgres without changing the older model fixtures' fallback write path.
type ownerBuiltinTestStore struct {
	*downStore
	afterPutProfiles atomic.Pointer[func()] // runs once; card delivery also writes settings
}

func (st *ownerBuiltinTestStore) PutSettings(ctx context.Context, values map[string]any) error {
	if st.down() {
		return errors.New("database unavailable")
	}
	if err := st.downStore.PutSettings(ctx, values); err != nil {
		return err
	}
	if hook := st.afterPutProfiles.Load(); hook != nil && values[models.ModelProfilesKey] != nil && st.afterPutProfiles.CompareAndSwap(hook, nil) {
		(*hook)()
	}
	return nil
}

func (st *ownerBuiltinTestStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	if st.down() {
		return false, errors.New("database unavailable")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	written := false
	_, err = st.memStore.UpdateSetting(ctx, key, func(stored json.RawMessage) (json.RawMessage, error) {
		var current struct {
			Revision int64 `json:"revision"`
		}
		if len(stored) > 0 {
			if err := json.Unmarshal(stored, &current); err != nil {
				return nil, err
			}
		}
		if current.Revision != revision {
			return nil, nil
		}
		written = true
		return raw, nil
	})
	return written && err == nil, err
}

func ownerBuiltinService(t *testing.T) (*Service, *fakeHub, *downStore, *ownerActionBook) {
	t.Helper()
	s, f, st := managedProfileService(t)
	cas := &ownerBuiltinTestStore{downStore: st}
	s.setStore(func() Store { return cas })
	on := true
	settings := &Settings{MachineID: "server", Main: "main", OwnerReplyApproval: &on, PersistentOwnerActionCards: &on}
	f.settings = settings
	f.zshrc = map[string][]proto.Launcher{"server": {{Name: "gw", Model: "live-old"}}}
	if err := st.PutSetting(context.Background(), settingsKey, settings); err != nil {
		t.Fatal(err)
	}
	book, ok := newOwnerActionBook(cas)
	if !ok {
		t.Fatal("owner built-in test store needs CAS")
	}
	return s, f, st, book
}

type ownerBuiltinPrepareResult struct {
	text string
	err  error
}

func prepareOwnerBuiltins(t *testing.T, s *Service, book *ownerActionBook, items []map[string]any, allow bool) (ownerActionBatch, string, []proto.Interaction) {
	t.Helper()
	args := managedJSON(t, map[string]any{"items": items})
	done := make(chan ownerBuiltinPrepareResult, 1)
	go func() {
		text, err := s.toolOwnerActionPrepare(context.Background(), "server", "main", json.RawMessage(args))
		done <- ownerBuiltinPrepareResult{text: text, err: err}
	}()
	var cards []proto.Interaction
	var early *ownerBuiltinPrepareResult
	ownerActionPoll(t, 3*time.Second, func() bool {
		select {
		case result := <-done:
			early = &result
			return true
		default:
		}
		cards = s.pendingInteractions()
		return len(cards) >= len(items)+1
	})
	if early != nil {
		t.Fatalf("built-in preparation failed before its cards: %v (%s)", early.err, early.text)
	}
	if len(cards) < len(items)+1 {
		t.Fatalf("pending built-in cards = %+v, want %d", cards, len(items)+1)
	}
	var batchCard proto.Interaction
	for _, card := range cards {
		if card.ToolName == ownerActionBatchTool {
			batchCard = card
			break
		}
	}
	if batchCard.ID == "" {
		t.Fatalf("no built-in batch card: %+v", cards)
	}
	if err := s.resolveApproved(context.Background(), batchCard.ID, proto.Resolution{Allow: &allow}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil {
			t.Fatal(result.err)
		}
		batch, found, err := book.Batch(context.Background(), batchCard.ApprovalBatchID)
		if err != nil || !found {
			t.Fatalf("read approved built-in batch: found=%v err=%v", found, err)
		}
		return batch, result.text, cards
	case <-time.After(5 * time.Second):
		t.Fatal("built-in batch decision did not release owner_action_prepare")
		return ownerActionBatch{}, "", nil
	}
}

func callOwnerBuiltin(t *testing.T, s *Service, item ownerActionItem) proto.ToolResult {
	t.Helper()
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(context.Background(), ToolCall{Name: item.Tool, Arguments: json.RawMessage(item.Canonical), MachineID: "server", SessionID: "main"})
	}()
	return recvWithin(t, done, 5*time.Second, "built-in item "+item.ID+" opened an unexpected second approval or hung")
}

func ownerBuiltinInput(tool string, input map[string]any) map[string]any {
	return map[string]any{"tool": tool, "input": input}
}

// ownerActionConnector executes through the same AskCard boundary as the real
// extensions. The side effect is only an in-memory record in this test.
type ownerActionConnector struct {
	guestExt
	svc  *Service
	mu   sync.Mutex
	sent []string
}

func (e *ownerActionConnector) ConnectorTool(name string) bool {
	return name == "mail_send" || e.guestExt.ConnectorTool(name)
}

func (e *ownerActionConnector) ToolAccess(name string) (bool, bool) {
	if name == "mail_send" {
		return true, false
	}
	return e.guestExt.ToolAccess(name)
}

func (e *ownerActionConnector) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	if name != "mail_send" {
		return e.guestExt.CallTool(ctx, machine, session, name, args, assistant)
	}
	r, err := e.svc.AskCard(ctx, proto.Interaction{MachineID: machine, SessionID: session, Kind: proto.IxPermission,
		ToolName: name, ToolInput: args, Summary: "send this exact message"})
	if err != nil {
		return proto.TextResult(err.Error(), true), true
	}
	if r.Allow == nil || !*r.Allow {
		return proto.TextResult("not approved", true), true
	}
	e.mu.Lock()
	e.sent = append(e.sent, string(args))
	e.mu.Unlock()
	return proto.TextResult("sent", false), true
}

func (e *ownerActionConnector) executions() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.sent...)
}

func ownerActionPoll(t *testing.T, timeout time.Duration, check func() bool) bool {
	t.Helper()
	timer := time.NewTimer(timeout)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer timer.Stop()
	defer ticker.Stop()
	for {
		if check() {
			return true
		}
		select {
		case <-t.Context().Done():
			t.Fatalf("owner-action poll: %v", t.Context().Err())
			return false
		case <-timer.C:
			return check()
		case <-ticker.C:
		}
	}
}

func putOwnerReplyPending(s *Service, ix proto.Interaction) {
	s.fleet.mu.Lock()
	if s.fleet.interactions == nil {
		s.fleet.interactions = map[string]*pending{}
	}
	s.fleet.interactions[ix.ID] = &pending{ix: ix, done: make(chan proto.Resolution, 1)}
	s.fleet.mu.Unlock()
}

func ownerReplyBatchIX(batch ownerActionBatch) proto.Interaction {
	return proto.Interaction{ID: ownerActionInteractionID(batch.ID, ""), MachineID: batch.MachineID, SessionID: batch.SessionID,
		Kind: proto.IxPermission, ToolName: ownerActionBatchTool, ApprovalBatchID: batch.ID, OwnerProposal: true, Resumable: true, NoExpiry: true, CreatedAt: batch.CreatedAt}
}

func sentTextsTo(f *fakeHub, sessionID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.sends {
		if sid, _ := m["session_id"].(string); sid == sessionID {
			if txt, _ := m["text"].(string); txt != "" {
				out = append(out, txt)
			}
		}
	}
	return out
}

type ownerStyleMemLedgerStore struct {
	*inboxMemStore
	mu    sync.Mutex
	rows  []db.SentAsUser
	fail  bool
	delay time.Duration
	reads atomic.Int32
}

func (st *ownerStyleMemLedgerStore) SentAsUsersForArchive(ctx context.Context, conn string, since, until time.Time) ([]db.SentAsUser, error) {
	st.reads.Add(1)
	st.mu.Lock()
	delay := st.delay
	fail := st.fail
	rows := slices.Clone(st.rows)
	st.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if fail {
		return nil, errors.New("sent_as_user ledger unavailable")
	}
	var out []db.SentAsUser
	for _, r := range rows {
		if r.Connector == conn && !r.At.Before(since) && r.At.Before(until) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (st *ownerStyleMemLedgerStore) addSent(rows ...db.SentAsUser) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.rows = append(st.rows, rows...)
}

type ownerStyleKBSource struct{ name string }

func (s ownerStyleKBSource) Name() string { return s.name }

func (s ownerStyleKBSource) Chats(context.Context, int) ([]kb.SourceChat, error) { return nil, nil }

func (s ownerStyleKBSource) Messages(context.Context, kb.SourceChat, string, int) ([]kb.SourceMessage, string, bool, error) {
	return nil, "", false, nil
}

func (s ownerStyleKBSource) Download(context.Context, string, string) error { return nil }

func newOwnerStyleHub(t *testing.T) (*inboxHub, *kb.Engine, *ownerStyleMemLedgerStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.hello.KB = &KBSettings{}
	f.hello.Owner = "Alex"
	in := newFakeInbox()
	f.inbox = in
	mem := newInboxMemStore()
	ledger := &ownerStyleMemLedgerStore{inboxMemStore: mem}
	kbo := &knowledge.Options{Dir: t.TempDir()}
	s := New(Options{Hub: f, Store: func() Store { return ledger }, Logf: testLogf(t), KB: kbo})
	t.Cleanup(func() {
		waitNeedsYouIdle(t, s)
		s.knowledge.End()
	})
	in.svc = s
	setModel(t, s, models.PurposeTranslate, ModelBinding{Provider: "legacy.kb"})
	h := &inboxHub{Service: s, f: f, in: in, st: mem}
	h.Service.inbox.init()
	e := kbEng(t, s)
	return h, e, ledger
}

const routeText = "There's an issue with the selected model (model-a). It may not exist or you may not have access to it."

// getReadiness is GET /api/v1/assistant/readiness (query: its query string) as the hub relays it, in lang.
func getReadiness(t *testing.T, s *Service, query, lang string) readiness.Readiness {
	t.Helper()
	header := map[string][]string{}
	if lang != "" {
		header["Accept-Language"] = []string{lang}
	}
	res, err := serveHTTP(context.Background(), s, assistantwire.HTTPRequest{Method: "GET", Path: "/api/v1/assistant/readiness",
		Query: query, Header: header}, s.lang)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != 200 {
		t.Fatalf("readiness: %d %s", res.Status, res.Body)
	}
	var out readiness.Readiness
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("readiness: %s", res.Body)
	}
	return out
}

func readinessStep(t *testing.T, r readiness.Readiness, id string) readiness.ReadinessStep {
	t.Helper()
	for _, st := range r.Steps {
		if st.ID == id {
			return st
		}
	}
	t.Fatalf("no step %s in %+v", id, r.Steps)
	return readiness.ReadinessStep{}
}

// readyMachine is a hub with the assistant's machine "server" on Claude Code 2.1.308, its main conversation m1.
func readyMachine(t *testing.T, main ...proto.Session) (*fakeHub, *Service, *memStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.doctor = map[string]string{"server": "2.1.308，支持 --plugin-dir"}
	f.settings = &Settings{Main: "m1"}
	if len(main) > 0 {
		f.setSessions("server", main...)
	}
	st := &memStore{}
	return f, newServiceOn(t, f, st), st
}

// setStatus shows conversation id with status in the harness's list, every other one idle.
func (d *dispatchPolicyHarness) setStatus(id, status string) {
	var list []proto.Session
	for _, c := range []string{d.mainID, d.leaderID, d.bgID, d.patrolID, d.sideID} {
		st := proto.StatusIdle
		if c == id {
			st = status
		}
		list = append(list, proto.Session{MachineID: "server", SessionID: c, Assistant: true, Status: st})
	}
	d.f.setSessions("server", list...)
}

// idle is conversation id as the harness lists it when it is idle.
func (d *dispatchPolicyHarness) idle(id string) proto.Session {
	return proto.Session{MachineID: "server", SessionID: id, Assistant: true, Status: proto.StatusIdle}
}

// send is conversation_send from → to with args (JSON members after id), which must be accepted; its result.
func (d *dispatchPolicyHarness) send(t *testing.T, from, to, args string) string {
	t.Helper()
	res := d.tool(t, from, "conversation_send", `{"id":"`+to+`",`+args+`}`)
	if res.IsError {
		t.Fatalf("conversation_send %s → %s: %s", from, to, res.Content[0].Text)
	}
	return res.Content[0].Text
}

// relayCount counts the PutSetting calls on relayKey of a newCountingRelayStore, and reads its serialized size.
type relayCount struct {
	mem        *memStore
	cntMu      sync.Mutex
	relayWrite int
}

func newCountingRelayStore() (*memOver, *relayCount) {
	c := &relayCount{mem: &memStore{}}
	return &memOver{memStore: c.mem, putSetting: func(ctx context.Context, key string, v any) error {
		if key == relayKey {
			c.cntMu.Lock()
			c.relayWrite++
			c.cntMu.Unlock()
		}
		return c.mem.PutSetting(ctx, key, v)
	}}, c
}

func (c *relayCount) writes() int {
	c.cntMu.Lock()
	defer c.cntMu.Unlock()
	return c.relayWrite
}

func (c *relayCount) raw() []byte {
	stored, _ := c.mem.Raw(relayKey)
	return slices.Clone(stored)
}

func requestSendParams(t *testing.T, s *Service, machine, id string, params map[string]any) (map[string]any, error) {
	t.Helper()
	b := &BusHub{svc: s, helloed: make(chan struct{})}
	close(b.helloed)
	raw, err := json.Marshal(assistantwire.SendParams{
		MachineID: machine, SessionID: id, Params: params, Human: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := b.request(context.Background(), assistantwire.MethodSendParams, raw)
	if err != nil {
		return nil, err
	}
	m, _ := out.(map[string]any)
	got, _ := m["params"].(map[string]any)
	return got, nil
}

func snapshotQueuedFor(snap Snapshot, id string) []string {
	for _, sv := range snap.Sessions {
		if sv.SessionID == id {
			return sv.Queued
		}
	}
	return nil
}

// relayTries records the once_id of every assistant.send try into conversation to.
func relayTries(f *fakeHub, to string) *[]string {
	var ids []string
	f.mu.Lock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		if prev != nil {
			prev(f, p)
		}
		if p["session_id"] == to {
			id, _ := p["once_id"].(string)
			ids = append(ids, id)
			if _, tied := p["client_msg_id"]; tied {
				ids = append(ids, "client_msg_id set") // a tied line reads as the owner's own message
			}
		}
	}
	f.mu.Unlock()
	return &ids
}

func triesOf(f *fakeHub, ids *[]string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), (*ids)...)
}

func (s *Service) deliverRelay(ctx context.Context, machine, to string, msg relayMsg) error {
	if held, err := s.holdMainBackground(ctx, to, msg); held {
		return err
	}
	res, round, err := s.sendRelay(ctx, machine, to, msg)
	if err != nil || res.Queued {
		return err
	}
	if round {
		s.superviseRoundAnswered(to, res)
	}
	s.relayDelivered(ctx, to, msg)
	return nil
}

func drainingNow(s *Service, id string) bool {
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	return s.relays.draining[id]
}

func drainFinished(s *Service, id string) bool {
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	return !s.relays.draining[id] && s.relays.drainActive[id] == 0
}

func drainRelayTest(t *testing.T, s *Service, c proto.Session) {
	t.Helper()
	s.drainRelays(c.MachineID, []proto.Session{c})
	waitFor(t, "the relay drain", func() bool { return drainFinished(s, c.SessionID) })
}

func stopRelayTimer(s *Service, to string) {
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	if timer := s.relays.holds[to]; timer != nil {
		timer.Stop()
		delete(s.relays.holds, to)
	}
}

func advanceRelayLook(t *testing.T, s *Service, to string, looks int) {
	t.Helper()
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	q := s.relays.st.Queue[to]
	if len(q) == 0 || q[0].Looks != looks || q[0].TriedAt.IsZero() || q[0].LookAfter.IsZero() {
		t.Fatalf("want a queued relay waiting after %d checks, got %+v", looks, q)
	}
	q[0].LookAfter = time.Now().Add(-time.Second)
}

func savedRelay(t *testing.T, store *memStore, to string) relayMsg {
	t.Helper()
	var state relayState
	if ok, err := store.Setting(t.Context(), relayKey, &state); !ok || err != nil || len(state.Queue[to]) != 1 {
		t.Fatalf("read saved relay to %s: found %v, err %v, state %+v", to, ok, err, state)
	}
	return state.Queue[to][0]
}

// Timings can be set before constructing a service (including restarts),
// or after it. Only this test's fixtures receive the immutable snapshots.
// Callbacks never consult testing.TB or the registry.
type testRelayFixtures struct {
	mu     sync.Mutex
	limits relayTimings
	books  []*relayBook
}

var relayFixtures sync.Map // testing.TB -> *testRelayFixtures

func relayFixturesFor(t testing.TB) *testRelayFixtures {
	v, loaded := relayFixtures.LoadOrStore(t, &testRelayFixtures{limits: defaultRelayTimings()})
	if !loaded {
		t.Cleanup(func() { relayFixtures.Delete(t) })
	}
	return v.(*testRelayFixtures)
}

func bindRelayTimings(t testing.TB, b *relayBook) {
	f := relayFixturesFor(t)
	f.mu.Lock()
	defer f.mu.Unlock()
	limits := f.limits
	b.timingOverride.Store(&limits)
	f.books = append(f.books, b)
}

func updateRelayTimings(t testing.TB, change func(*relayTimings)) {
	f := relayFixturesFor(t)
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.limits)
	limits := f.limits
	for _, b := range f.books {
		b.timingOverride.Store(&limits)
	}
}

func presenceTimes(t testing.TB, present, decision time.Duration) {
	t.Helper()
	updateRelayTimings(t, func(l *relayTimings) { l.present, l.decision = present, decision })
}

func ownerTurnTimes(t *testing.T, startWait, max time.Duration) {
	t.Helper()
	updateRelayTimings(t, func(l *relayTimings) { l.start, l.maxTurn = startWait, max })
}

func stopHolds(t *testing.T, s *Service) {
	t.Helper()
	t.Cleanup(func() { stopRelayCallbacks(&s.relays) })
}

func stopRelayCallbacks(b *relayBook) {
	b.holdCallbacks.Close(&b.mu, &b.holds)
}

func quiesceRelaysBeforeRestore(t testing.TB, s *Service) {
	t.Helper()
	t.Cleanup(func() {
		stopRelayCallbacks(&s.relays)
		waitFor(t, "relay drains to finish", func() bool {
			s.relays.mu.Lock()
			defer s.relays.mu.Unlock()
			for _, active := range s.relays.draining {
				if active {
					return false
				}
			}
			for _, count := range s.relays.drainActive {
				if count > 0 {
					return false
				}
			}
			return true
		})
	})
}

// queuedRelays is a copy of conversation id's queue.
func queuedRelays(s *Service, id string) []relayMsg {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]relayMsg(nil), b.st.Queue[id]...)
}

const quotedWords = "please ship the export fix before Friday, and keep the old format working"

var quotedAt = time.Date(2026, 11, 17, 4, 52, 0, 0, time.UTC)

// ownerItem is a message the owner sent from the app (it has a client message id).
func ownerItem(id, text string) proto.Item {
	return proto.Item{ID: id, Seq: 1, TS: quotedAt, Role: "user", Kind: proto.KindText, Text: text, ClientMsgID: "c-" + id}
}

// received is the item a relay leaves in the receiving conversation: the text the hub sent, from conversation from.
func received(t *testing.T, f *fakeHub, from string) proto.Item {
	t.Helper()
	text, _ := f.lastSend(t)["text"].(string)
	return proto.Item{ID: "r1", Seq: 2, TS: quotedAt.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: text,
		Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: from}}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// refuseSendsTo has the fake node refuse every assistant.send into conversation id with err, and take the others.
func refuseSendsTo(f *fakeHub, id string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		if prev != nil {
			prev(f, p)
		}
		f.failAssistant = nil
		if p["session_id"] == id {
			f.failAssistant = err
		}
	}
}

// sentTexts are the texts of the sends that went into conversation id.
func (f *fakeHub) sentTexts(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.sends {
		if a["session_id"] == id {
			text, _ := a["text"].(string)
			out = append(out, text)
		}
	}
	return out
}

// relayedPlan is task_plan's arguments for one task on box the model marks user_requested: writable unless over says
// otherwise.
func relayedPlan(over map[string]any) string {
	task := map[string]any{"title": "Fix the export", "prompt": "The export drops the old format: fix it and add a test",
		"role": "worker", "machine": "box", "cwd": "/code/app", "readonly": false, "permission": "bypassPermissions", "user_requested": true,
		"why": "the repository is on box", "done_when": []string{"the export keeps the old format"}, "expect_minutes": 30}
	for k, v := range over {
		task[k] = v
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []any{task}})
	return string(raw)
}

// startsSoFar counts the agents started so far.
func (d *dispatchPolicyHarness) startsSoFar() int {
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	return len(d.f.starts)
}

// handOver hands the owner's quoted words from the main conversation to the lead, which takes them in at once; the
// lead's transcript then ends with them.
func (d *dispatchPolicyHarness) handOver(t *testing.T) {
	t.Helper()
	d.f.setItems(ownerItem("m-owner", quotedWords))
	d.send(t, d.mainID, d.leaderID, `"text":"please fix the export","quote":"latest"`)
	d.f.setItems(received(t, d.f, d.mainID))
}

// startedPlanOf keeps a started plan of conversation conv with one writable task in cwd on box: a kind the owner
// let that conversation start.
func (d *dispatchPolicyHarness) startedPlanOf(t *testing.T, conv, cwd string) {
	t.Helper()
	now := time.Now().UTC()
	p := &TaskPlan{ID: "plan_" + randomHex(6), Conversation: conv, State: planStarted, CreatedAt: now, UpdatedAt: now,
		Tasks: []PlanTask{{Title: "Earlier work", Prompt: "earlier", Machine: "box", Cwd: cwd}}}
	if err := d.s.savePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

// planIn plans relayedPlan(over) in conversation id and says whether it started at once (the agent started) or waits
// for Start (none did).
func (d *dispatchPolicyHarness) planIn(t *testing.T, id string, over map[string]any) bool {
	t.Helper()
	before := d.startsSoFar()
	res := d.tool(t, id, "task_plan", relayedPlan(over))
	out := res.Content[0].Text
	if res.IsError {
		t.Fatalf("task_plan: %s", out)
	}
	if waitsForStart(out) {
		waitFor(t, "the start reservation to settle", func() bool { return d.s.taskStarting.Load() == 0 })
		if n := d.startsSoFar() - before; n != 0 {
			t.Fatalf("%d agents started on a plan that waits", n)
		}
		return false
	}
	waitFor(t, "the agent to start", func() bool { return d.startsSoFar() == before+1 })
	return true
}

// markHandedOver puts the hand-over mark of #11699 on conversation id directly, as a hand-over sent into it would.
func (d *dispatchPolicyHarness) markHandedOver(t *testing.T, id string) {
	t.Helper()
	b := &d.s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !d.s.relayLocked(context.Background()) {
		t.Fatal("the relay state did not load")
	}
	if b.st.Handed == nil {
		b.st.Handed = map[string]time.Time{}
	}
	b.st.Handed[id] = time.Now().UTC()
}

// stubCandidateSource is a fixed candidate source for the seam test; err makes it unreadable.
type stubCandidateSource struct {
	rows      map[string]startCandidate
	err       error
	requested *[][]string
}

func (s stubCandidateSource) candidates(_ context.Context, _ string, names []string) (map[string]startCandidate, error) {
	if s.requested != nil {
		*s.requested = append(*s.requested, slices.Clone(names))
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.rows, nil
}

// stubStartDefaults makes s ask fn for every task start's defaults; seen are the facts each start gave, in order.
func stubStartDefaults(s *Service, fn func(StartFacts) (StartDefaults, bool)) (seen func() []StartFacts) {
	var mu sync.Mutex
	var facts []StartFacts
	s.startDefaultsFor = func(_ context.Context, f StartFacts) (StartDefaults, bool, error) {
		mu.Lock()
		facts = append(facts, f)
		mu.Unlock()
		d, ok := fn(f)
		return d, ok, nil
	}
	return func() []StartFacts {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(facts)
	}
}

// saveTiers makes a model profile with these tiers in use.
func saveTiers(t *testing.T, s *Service, tiers map[string]models.ModelTier) {
	t.Helper()
	ctx := context.Background()
	ps := models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{{ID: "p", Name: "P", Tiers: tiers}}}
	if err := s.store().PutSetting(ctx, models.ModelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	if err := s.store().PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "p"}); err != nil {
		t.Fatal(err)
	}
}

// fullDefaults asks for everything: ultracode, effort max, a goal from done_when, and these presets in order.
func fullDefaults(presets ...string) StartDefaults {
	on := true
	d := StartDefaults{Ultracode: &on, Effort: "max", Goal: GoalFromDoneWhen, By: "Example"}
	for _, p := range presets {
		d.Presets = append(d.Presets, PresetChoice{Name: p})
	}
	return d
}

// defaultsTask is a writable task on box that names nothing it runs on, with two criteria.
func defaultsTask() PlanTask {
	return PlanTask{Title: "Fix the build", Prompt: "fix the build", Machine: "box", Cwd: "/Users/me/code/app",
		Permission: "bypassPermissions", DoneWhen: []string{"CI is green", "the fix is merged"}}
}

// defaultsHub is launcherFitHub (box has the launcher gateway, l4 has other; Model Settings › Agents runs gateway's
// gw-model at high) with three presets in use.
func defaultsHub(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := launcherFitHub(t)
	saveTiers(t, s, map[string]models.ModelTier{
		"deep":  {Launcher: "gateway", Model: "gw-deep", Effort: "high"},
		"quick": {Launcher: "gateway", Model: "gw-quick"},
		"plain": {Launcher: "claude", Model: "claude-plain"},
	})
	return s, f
}

// putStartDefaults sends PUT /api/v1/assistant/start-defaults as role (full, extension, read-only) and answers the code
// and body.
func putStartDefaults(t *testing.T, s *Service, role, ext, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/start-defaults", strings.NewReader(body))
	if role != "" {
		req.Header.Set(RoleHeader, role)
	}
	if ext != "" {
		req.Header.Set(ExtensionHeader, ext)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// serveJSON is a request as the hub relays it, in lang ("": none said), and its answer's body.
func serveJSON(t *testing.T, s *Service, method, path, lang, body string) (int, map[string]any) {
	t.Helper()
	header := map[string][]string{}
	if lang != "" {
		header["Accept-Language"] = []string{lang}
	}
	res, err := serveHTTP(context.Background(), s, assistantwire.HTTPRequest{Method: method, Path: path, Header: header, Body: []byte(body)}, s.lang)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("%s %s: %s", method, path, res.Body)
	}
	return res.Status, out
}

// companionLaunchers is a computer whose Antigravity companion is connected: its launcher list names the companion's
// own agy launcher (source agy) beside Claude Code's.
func companionLaunchers() []proto.Launcher {
	return []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: "agy", Agent: "agy", Source: "agy", BuiltinCompanion: true}}
}

func agyWrapperLaunchers(source string) []proto.Launcher {
	return append(companionLaunchers(), proto.Launcher{Name: "agy-wrapper", Agent: "agy", Source: source, Assistant: true})
}

// paneLaunchers is the same computer with its companion away: agy is the login shell's CLI, which runs in a pane.
func paneLaunchers() []proto.Launcher {
	return []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: "agy", Agent: "agy", Source: "zshrc"}}
}

// startHosts is the host each session.start f saw named, "" for none.
func startHosts(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var hosts []string
	for _, start := range f.starts {
		host, _ := start["host"].(string)
		hosts = append(hosts, host)
	}
	return hosts
}

var companionAwayErr = &rpc.Error{Code: proto.CodeAgyCompanionOffline, Message: "the companion is not connected"}

func shortenStartAdoptForTest(t *testing.T) {
	t.Helper()
	oldWait, oldPoll, oldRetry := taskStartAdoptWait, taskStartAdoptPoll, agentStartAdoptRetry
	taskStartAdoptWait = 5 * time.Millisecond
	taskStartAdoptPoll = time.Millisecond
	agentStartAdoptRetry = time.Millisecond
	t.Cleanup(func() {
		taskStartAdoptWait, taskStartAdoptPoll, agentStartAdoptRetry = oldWait, oldPoll, oldRetry
	})
}

func planDedicatedWorkspaceTask(t *testing.T, s *Service, over map[string]any) Todo {
	t.Helper()
	known := map[string]bool{}
	for _, todo := range s.todosOf(context.Background(), "conv1") {
		known[todo.ID] = true
	}
	fields := map[string]any{
		"title":     "fix runtime startup race",
		"readonly":  false,
		"workspace": "new",
		"launcher":  "agy",
	}
	for k, v := range over {
		fields[k] = v
	}
	raw, err := json.Marshal(briefTask(fields))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.toolTaskPlan(context.Background(), "conv1", raw); err != nil {
		t.Fatal(err)
	}
	if _, plans, err := s.feed(context.Background(), "conv1", time.Time{}); err == nil {
		for _, p := range plans {
			if p.State == planOpen {
				if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	var found Todo
	waitFor(t, "the dedicated-workspace task start to settle", func() bool {
		for _, todo := range s.todosOf(context.Background(), "conv1") {
			if known[todo.ID] {
				continue
			}
			if len(todo.Agents) == 1 {
				found = todo
				return true
			}
			if todo.StartError != "" && todo.DoneAt != nil {
				if p, i, err := s.currentPlanAssignment(context.Background(), todo); err == nil && p.Tasks[i].Error != "" {
					found = todo
					return true
				}
			}
		}
		return false
	})
	return found
}

// keptRefusal is a node's refusal of a start whose new tab's shell stopped on oh-my-zsh's update question, the tab
// kept for 10 minutes (node/shellsettle.go).
func keptRefusal(code string) error {
	data, _ := json.Marshal(map[string]any{"line": "[oh-my-zsh] Would you like to update? [Y/n]",
		"screen": "Last login: Mon Nov  9 22:01:13 on ttys004\n[oh-my-zsh] Would you like to update? [Y/n]", "pane": "w1:p2",
		"kept_until": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339), "delivered": "none"})
	return &rpc.Error{Code: code, Message: "the new tab's shell is waiting for an answer", Data: data}
}

// remedyingTask is a task of the main conversation conv1, supervised, on box, whose start failed with failure.
func remedyingTask(t *testing.T, s *Service, f *fakeHub, failure error) (Todo, *TaskPlan) {
	t.Helper()
	return remedyingTaskAs(t, s, f, failure, "conv1", "plan_r")
}

func remedyingTaskAs(t *testing.T, s *Service, f *fakeHub, failure error, supervisor, planID string) (Todo, *TaskPlan) {
	t.Helper()
	return remedyingTaskFrom(t, s, f, failure, supervisor, supervisor, planID)
}

// remedyingTaskFrom starts a task from origin's plan under an explicitly assigned supervisor. Keeping those two facts
// separate models a main-created task later put under a manual leader without rewriting its persisted plan (#5732).
func remedyingTaskFrom(t *testing.T, s *Service, f *fakeHub, failure error, origin, supervisor, planID string) (Todo, *TaskPlan) {
	t.Helper()
	ctx := context.Background()
	f.setFailStart(failure)
	todo, err := s.createTodo(ctx, "修登录", "修登录", origin, planID)
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, supervisor, []string{"PR 合并"}, 0)
	task := PlanTask{Title: "修登录", Prompt: "修登录", Machine: "box", Cwd: "/code/app", Permission: "bypassPermissions", TodoID: todo.ID}
	p := &TaskPlan{ID: planID, Conversation: origin, State: planStarted, Tasks: []PlanTask{task}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := s.savePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	s.startPlanTask(p.ID, p.Conversation, 0, task, false)
	return todoNow(s, todo.ID), p
}

// remedyState is the plan task's start remedy as stored.
func remedyState(t *testing.T, s *Service, planID string) *StartRemedy {
	t.Helper()
	p, err := s.loadPlan(context.Background(), planID)
	if err != nil {
		t.Fatal(err)
	}
	return p.Tasks[0].Start
}

// remedyHistory is conv1's feed items for todo, as kind or kind/action.
func remedyHistory(t *testing.T, s *Service, todo string) []string {
	t.Helper()
	items, err := s.feedItems(context.Background(), "conv1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		if it.Ref != todo && it.Kind != feedNotice {
			continue
		}
		k := it.Kind
		var b struct {
			Action, By string
		}
		_ = json.Unmarshal(it.Body, &b)
		if b.Action != "" {
			k += "/" + b.Action + "/" + b.By
		}
		out = append(out, k)
	}
	return out
}

// launcherRetryHub is a service whose computer box has Claude Code and the launchers work and work2 (Claude Code) and
// cx (Codex), with the launcher health records on.
func launcherRetryHub(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.sessions["box"] = nil
	f.devices = []Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
	}
	f.launcherList = []proto.Launcher{{Name: "work"}, {Name: "work2"}, {Name: "cx", Agent: "codex"}}
	f.checks = map[string]proto.LauncherCheck{}
	f.hello.Agents.LauncherHealth.Enabled = new(true)
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	return newStorelessService(t, f), f
}

// failOnWork plans a read-only task on box with launcher work and a model of its own, which the terminal cannot run:
// the task fails to start, and its plan keeps why. writable plans writable work the owner starts instead (#24899).
func failOnWork(t *testing.T, s *Service, f *fakeHub, failure error, writable ...bool) (Todo, *TaskPlan) {
	t.Helper()
	f.setFailStart(failure)
	task := map[string]any{"title": "Inspect", "prompt": "Inspect the logs", "machine": "box",
		"cwd": "/code/app", "launcher": "work", "model": "glm-4.6", "readonly": true, "why": "the logs are on box"}
	if len(writable) > 0 && writable[0] {
		task["readonly"], task["permission"] = false, "bypassPermissions"
	}
	args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	res, err := s.toolTaskPlan(context.Background(), "conv1", args)
	if err == nil && task["readonly"] == false {
		_, err = s.startPlan(ownerStart(context.Background()), planID(t, res), nil, false)
	}
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the start to fail", func() bool { return onlyTodo(s).StartError != "" && s.taskStarting.Load() == 0 })
	f.setFailStart(nil)
	todo := onlyTodo(s)
	_, p, _, err := s.remedyOf(context.Background(), todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	return todo, p
}

// retryMoves reports whether conversation's feed records a move of todo's start from launcher from to launcher to.
func retryMoves(s *Service, conversation, todo, from, to string) bool {
	items, _, _ := s.feed(context.Background(), conversation, time.Time{})
	return slices.ContainsFunc(items, func(it FeedItem) bool {
		var b startRemedyBody
		_ = json.Unmarshal(it.Body, &b)
		return it.Kind == feedStartRemedy && it.Ref == todo && b.LauncherFrom == from && b.LauncherTo == to
	})
}

func titleInputForTest(user, reply, hint string) prompts.SessionTitleInput {
	return prepareTitleInput([]titleExchange{{user: user, reply: reply}}, hint)
}

// elapse moves the bubble's clock on by d (no real wait) and lets what it woke run.
func elapse(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

// toneTestHost is a tone cards Host and store over one fixed set, for the tone card tests: only what resolving a place
// reads.
type toneTestHost struct {
	tonecards.Host
	tonecards.Sets
	set assistantwire.ToneSet
}

func (h toneTestHost) Store() tonecards.Sets                                  { return h }
func (h toneTestHost) Now() time.Time                                         { return time.Now() }
func (h toneTestHost) Owner(context.Context) string                           { return "" }
func (h toneTestHost) AssistantName(context.Context) string                   { return "" }
func (h toneTestHost) Lang(context.Context) assistantwire.ToneLang            { return assistantwire.ToneLangEN }
func (h toneTestHost) Current(context.Context) (assistantwire.ToneSet, error) { return h.set, nil }

// The sentinel cards: one bound to the owner audience, one to the public professional setting (and more bindings).
const ownerSentinel, outwardSentinel = "TONE-SENTINEL-owner-7f3a", "TONE-SENTINEL-outward-7f3a"

func storeToneSentinels(s *Service, more ...assistantwire.ToneBinding) {
	card := func(id, rules string) assistantwire.ToneCard {
		return assistantwire.ToneCard{ID: assistantwire.ToneCardID(id), Version: 1, Name: id, Rules: rules, Source: assistantwire.ToneCardSourceHandWritten}
	}
	s.rulebooksComponent.tone.Store(tonecards.New(toneTestHost{set: assistantwire.ToneSet{Revision: 1,
		Cards: []assistantwire.ToneCard{card("tc_00000000000000b1", ownerSentinel), card("tc_00000000000000b2", outwardSentinel)},
		Bindings: append([]assistantwire.ToneBinding{{Audience: assistantwire.ToneAudienceOwner, Card: "tc_00000000000000b1"},
			{Setting: assistantwire.ToneSettingPublicProfessional, Card: "tc_00000000000000b2"}}, more...)}}))
	s.ownerstyle().SetTone(s.tonecards().Resolve) // the owner style chain resolves with these, made before or after
}

// styleFleet has s's nodes take style_instructions, machine's node list the assistant conversations in its directory,
// and the sentinel cards stored.
func styleFleet(s *Service, machine string, list ...proto.Session) *fleetDevs {
	fd := newFleetDevs()
	fd.add(machine, machine)
	s.devs = &styleNodes{fleetDevs: fd}
	m, _ := s.fleetMachine(machine)
	for i := range list {
		list[i].Cwd, list[i].Assistant = m.assistantCwd(), true
	}
	fd.setSessions(machine, list)
	storeToneSentinels(s)
	return fd
}

// styleNodes are nodes that take style_instructions unless old.
type styleNodes struct {
	*fleetDevs
	old atomic.Bool
}

func (d *styleNodes) NodeAnnounced(_, capability string) bool {
	return !d.old.Load() && capability == nodeproto.AssistantStyleInstructions
}

// leadID is one of the synthetic conversation IDs used by the approval test.
func leadID(i int) string {
	return fmt.Sprintf("%08d-0000-4000-8000-%012d", i+1, i+1)
}
