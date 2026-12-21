//go:build !assistant_shard || assistant_conversation

package topics

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The topics' test host for the tests that moved here from the root's conversation_topics_test.go and
// conversation_topics_22454_test.go (#7891). The root ran them on a whole Service over its fake hub; here the
// component runs on tp1Host, which answers the Host methods those tests reach as the root's topicsHost
// (topics_wire.go) answers them for the same fixture, and leaves every other method nil: a test that reaches one
// panics instead of reading a made-up answer. Each copy names the root code it copies.

// nilTopicsHostTP1 is the rest of the Host, nil. tp1Host embeds it one level below the FakeBase, so the base's
// methods are the FakeBase's.
type nilTopicsHostTP1 struct{ Host }

// nodeAnswerTP1 answers one method of a machine's node, as the root fake hub's answerNode does (fake_test.go).
type nodeAnswerTP1 func(machine string, raw json.RawMessage) (any, error)

// tp1Host is the topics' Host here: the platform's fake, the node answers a test gives it, and the root's answers
// for what the moved tests reach.
type tp1Host struct {
	*platformtest.FakeBase
	nilTopicsHostTP1

	mu sync.Mutex
	// main is the root settings' Main conversation (historyFixtureWithHub sets "main-chat"), and machine their
	// MachineID (the fake hub's withMachine: "server"), which is where the main conversation runs.
	main, machine string
	nodes         map[string]nodeAnswerTP1
	// events are the conversation events the component told (ConversationEvent).
	events []any
	// history is the logical history component the root's history pages come from (LogicalHistoryPage).
	history *logicalhistory.Component
}

// newTP1Host is the host with no machine, a MemStore and no node answers, as the root's newFakeHub and
// newTestService are.
func newTP1Host(t *testing.T) *tp1Host {
	t.Helper()
	h := &tp1Host{FakeBase: platformtest.NewBase(t), nodes: map[string]nodeAnswerTP1{}}
	h.HandleCalls(h.nodeCall)
	h.history = logicalhistory.New(logicalHistoryHostTP1{FakeBase: h.FakeBase}, nil)
	return h
}

// withMachine adds the assistant's machine "server" with no sessions yet, as the root fake hub's withMachine does
// (its hello names the machine, which the root settings' MachineID defaults to).
func (h *tp1Host) withMachine() *tp1Host {
	h.SetSessions("server")
	h.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{MachineID: "server"}})
	h.mu.Lock()
	h.machine = "server"
	h.mu.Unlock()
	return h
}

// setSessions sets machine's sessions, as the root fake hub's setSessions does.
func (h *tp1Host) setSessions(machine string, list ...proto.Session) { h.SetSessions(machine, list...) }

// answerNode has machine's node answer method with answer, as the root fake hub's answerNode does.
func (h *tp1Host) answerNode(method string, answer nodeAnswerTP1) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nodes[method] = answer
}

// nodeCall is a call to a machine's node: the answer a test gave for its method. The root fake hub has default
// answers for other methods (fake_test.go); the moved tests reach none of them, so here such a call fails.
func (h *tp1Host) nodeCall(_ context.Context, machine, method string, params any) (any, error) {
	h.mu.Lock()
	answer := h.nodes[method]
	h.mu.Unlock()
	if answer == nil {
		return nil, fmt.Errorf("tp1Host: no answer for %s on %s", method, machine)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return answer(machine, raw)
}

// newTestServiceTP1 is the component on the host with the machine "server" and a MemStore, as the root's
// newTestService(t, newFakeHub().withMachine()) is.
func newTestServiceTP1(t *testing.T) *Component {
	t.Helper()
	return New(newTP1Host(t).withMachine())
}

// newStorelessServiceTP1 is the component on h with no database, as the root's newStorelessService is.
func newStorelessServiceTP1(t *testing.T, h *tp1Host) *Component {
	t.Helper()
	h.SetStore(nil)
	return New(h)
}

// RunCtx is the root's Service.runCtx before Run, which is what a test's Service has: the background context.
func (h *tp1Host) RunCtx() context.Context { return context.Background() }

// ConversationEvent keeps what the component told the apps. The root's conversationEvent (service.go) broadcasts it
// through the hub unless the conversation is deleted, and none here is. A board change reaches it a second later, from
// the debounce timer of conversationTopicsChanged, often after the test that changed the board has ended; no moved
// test reads it.
func (h *tp1Host) ConversationEvent(_ context.Context, _ string, ev any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, ev)
}

// HistoryNotReady is the root's isConversationTopicHistoryNotReady (topics_wire.go), verbatim. Its first check is true
// only on tp2Host (host_tp2_test.go): in the root, the logical history makes that refusal through its Host's Refusal,
// which logicalHistoryHostTP1 leaves nil (a test on tp1Host that reached one would panic there) and
// logicalHistoryHostTP2 answers as the root does.
func (h *tp1Host) HistoryNotReady(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if isLogicalRefusalTP1(err, "missing_generation") ||
		errors.Is(err, durablehistory.ErrGenerationUnavailable) ||
		errors.Is(err, db.ErrConversationHistoryChanged) ||
		errors.Is(err, db.ErrConversationSwitchBusy) {
		return true
	}
	var callErr *rpc.Error
	if errors.As(err, &callErr) {
		if callErr.Code == "missing_generation" {
			return true
		}
		if callErr.Message == i18n.T(i18n.From(ctx), "assistant-conversation_segments.missing_generation") {
			return true
		}
	}
	return false
}

// logicalRefusalErrorTP1 and isLogicalRefusalTP1 are the root's logicalRefusalError and isLogicalRefusal
// (logical_calls.go), which HistoryNotReady asks. logicalHistoryHostTP2's Refusal (host_tp2_test.go) makes one.
type logicalRefusalErrorTP1 struct {
	code string
	rpc  *rpc.Error
}

func (e *logicalRefusalErrorTP1) Error() string { return e.rpc.Error() }
func (e *logicalRefusalErrorTP1) Unwrap() error { return e.rpc }

func isLogicalRefusalTP1(err error, code string) bool {
	var re *logicalRefusalErrorTP1
	return errors.As(err, &re) && re.code == code
}

// HistoryEligible is the root's historyEligible (durablehistory_wire.go) on what these tests set: none of their
// conversations is deleted or shadowed by another assistant's, so it is the listed row's (an assistant's, outside a
// pane), else whether sid is the main conversation on its machine.
func (h *tp1Host) HistoryEligible(ctx context.Context, machine, sid string) bool {
	if sid == "" {
		return false
	}
	if c, ok := h.historySession(ctx, machine, sid); ok {
		return c.Assistant && c.PaneID == ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return sid == h.main && machine == h.machine
}

// historySession is the root's historySession (durablehistory_wire.go) on a Service with no device layer of its own:
// machine's session as the hub lists it. It answers HistoryEligible only: the component does not ask the Host's.
func (h *tp1Host) historySession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.Session(ctx, machine, sid)
}

// The fake hub lists each physical machine under a single id.
func (h *tp1Host) PhysicalAliases(machine string) []string { return []string{machine} }

// SpaceConversationOnMachine is the root's spaceConversationOnMachine (conversations.go), which is its
// lookupConversationOnMachines on the one machine: machine's listed assistant conversation id in the space in names
// (in nil: any). The fake hub's machines have no other name, so the root's canonical ids are the machines' own, and no
// conversation here is deleted, so the root's session list is the hub's. Where conversations only start with id, the
// root sorts out the matches by its settings and logical index (dedupeAssistantConversations), which only ever
// collapses one session id listed under two machines: the matches are the root's when no two share a session id, and a
// test whose matches do stops here instead.
func (h *tp1Host) SpaceConversationOnMachine(ctx context.Context, machine, id string, in *string) (proto.Session, error) {
	allow := func(c proto.Session) bool { return in == nil || spaceOfTP1(c) == *in }
	primary, err := h.Sessions(ctx, machine)
	if errors.Is(err, assistantwire.ErrNoDevice) {
		return proto.Session{}, errors.New("the assistant's machine is not configured")
	}
	if err != nil {
		return proto.Session{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return proto.Session{}, errors.New("id is required")
	}
	seen := map[[2]string]bool{}
	var found []proto.Session
	for _, c := range primary {
		mid := cmp.Or(c.MachineID, machine)
		key := [2]string{mid, c.SessionID}
		if seen[key] {
			continue
		}
		seen[key] = true
		if !c.Assistant || !allow(c) {
			continue
		}
		c.MachineID = mid
		if c.SessionID == id {
			return c, nil
		}
		if len(id) >= 8 && strings.HasPrefix(c.SessionID, id) {
			found = append(found, c)
		}
	}
	for i := range found {
		for _, other := range found[:i] {
			if other.SessionID == found[i].SessionID {
				panic("tp1Host: one conversation listed under two machines is sorted out by the root's settings and logical index")
			}
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return proto.Session{}, fmt.Errorf("no conversation %q (conversations_list has the ids)", id)
	}
	return proto.Session{}, fmt.Errorf("%q is the start of %d conversations: give more of the id", id, len(found))
}

// spaceOfTP1 is the root's spaceOf (health.go): the session's space, else its directory's.
func spaceOfTP1(c proto.Session) string {
	if c.Space != "" {
		return c.Space
	}
	return identity.SpaceOf(c.Cwd)
}

// conversationSpaceStoreTP1 is the store method the root's readNotedSpaces reads (conversation_space.go).
type conversationSpaceStoreTP1 interface {
	ConversationSpaces(context.Context, []string) (map[string]string, error)
}

// LogicalConversationSpace is the root's logicalConversationSpace (logical_devices.go): the space noted for the
// conversation's ids (logicalrow.ConversationSpaceIDs), read from the store as the root's notedSpaceForIDs and
// readNotedSpaces read it (the root's in-memory book of spaces only saves that read). Of several noted spaces the
// root takes the strictest by each space's track policy, a settings read; every space these tests note is the
// assistant's own (""), so a test that notes another stops here instead of ranking it.
func (h *tp1Host) LogicalConversationSpace(ctx context.Context, c *db.LogicalConversation) (string, bool) {
	if c == nil {
		return "", false
	}
	ids := logicalrow.ConversationSpaceIDs(c)
	if len(ids) == 0 {
		return "", false
	}
	lookupCtx := ctx
	if _, hasDeadline := lookupCtx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		lookupCtx, cancel = context.WithTimeout(lookupCtx, 2*time.Second)
		defer cancel()
	}
	noted := map[string]string{}
	if st, ok := h.Store().(conversationSpaceStoreTP1); ok {
		got, err := st.ConversationSpaces(lookupCtx, ids)
		if err != nil {
			return "", false
		}
		noted = got
	}
	found, best := false, ""
	for _, id := range ids {
		if sp, ok := noted[id]; ok {
			if sp != "" {
				panic("tp1Host: ranking a noted space other than the assistant's own needs the root's track policy")
			}
			found, best = true, sp
		}
	}
	return best, found
}

// LogicalHistoryPage is the root's logicalHistoryPage (logicalhistory_wire.go): a page cut by the logical history
// component, over the host's node.
func (h *tp1Host) LogicalHistoryPage(ctx context.Context, st LogicalStore, c *db.LogicalConversation, p durablehistory.Params) (durablehistory.Page, error) {
	return h.history.Page(ctx, st, c, p)
}

// nilLogicalHistoryHostTP1 is the rest of the logical history's Host, nil, one level below the FakeBase.
type nilLogicalHistoryHostTP1 struct{ logicalhistory.Host }

// logicalHistoryHostTP1 is the logical history component's Host behind LogicalHistoryPage. The root reads each
// segment through Service.historyCall (durable history) and, when that does not answer, Service.logicalPhysical (the
// machine's node). Durable history answers only from a database it already keeps the conversation's history in and
// otherwise reads the node itself, so here every read goes to the node.
type logicalHistoryHostTP1 struct {
	*platformtest.FakeBase
	nilLogicalHistoryHostTP1
}

func (logicalHistoryHostTP1) HistoryAnswer(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
	return nil, false, nil
}

// MissingTranscript is the root's isMissingTranscriptErr (logical_devices.go): the node's "not_found". The root also
// reads the code of its relay's own error type (codedError), which no read here can return.
func (logicalHistoryHostTP1) MissingTranscript(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "not_found"
}

func (l logicalHistoryHostTP1) ReadPhysical(ctx context.Context, machine, method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := l.Call(ctx, machine, method, params, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// conversationTopicIntegrationModelTP1 is the root's conversationTopicIntegrationModel
// (conversation_topics_integration_test.go): the topics' model, answering each call with the result or error the test
// queued for it, or with fn.
type conversationTopicIntegrationModelTP1 struct {
	mu       sync.Mutex
	results  []ConversationTopicModelResult
	errs     []error
	requests []ai.Request
	fn       func(ai.Request) (ConversationTopicModelResult, error)
	calls    int
}

func (m *conversationTopicIntegrationModelTP1) JSONRequest(_ context.Context, req ai.Request, out any) error {
	m.mu.Lock()
	idx := m.calls
	m.calls++
	m.requests = append(m.requests, req)
	fn := m.fn
	var injectedErr error
	if idx < len(m.errs) {
		injectedErr = m.errs[idx]
	}
	var result ConversationTopicModelResult
	if idx < len(m.results) {
		result = m.results[idx]
	}
	m.mu.Unlock()
	if fn != nil {
		var err error
		result, err = fn(req)
		if err != nil {
			return err
		}
	} else if injectedErr != nil {
		return injectedErr
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (m *conversationTopicIntegrationModelTP1) Calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *conversationTopicIntegrationModelTP1) LastRequest() ai.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.requests) == 0 {
		return ai.Request{}
	}
	return m.requests[len(m.requests)-1]
}

// historyRuntimeTP1 is the root's historyRuntime (testkit_conversation_test.go): a fake normalized runtime that
// pages its items as a node does. No CLI or model process is started.
type historyRuntimeTP1 struct {
	mu      sync.Mutex
	items   []proto.Item
	history string
	offline bool
	reads   int
	after   []int
	// sdkEnd answers a cursor past the end as the runtime SDK's page() does: from_seq is the cursor, to_seq the end.
	sdkEnd bool
}

func (rt *historyRuntimeTP1) page(_ string, raw json.RawMessage) (any, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.reads++
	if rt.offline {
		return nil, errors.New("fake runtime is offline")
	}
	var p durablehistory.Params
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Strict {
		return map[string]any{"items": rt.items, "strict_read": true}, nil
	}
	from, end := 0, 0
	if p.After != nil {
		from = *p.After
		rt.after = append(rt.after, from)
	}
	if p.Through != nil {
		from = max(0, intValueTP1(p.From)-1)
	}
	for _, it := range rt.items {
		end = max(end, it.Seq)
	}
	if !rt.sdkEnd && p.Through == nil {
		end = max(end, from)
	}
	if p.Through != nil {
		end = min(end, *p.Through)
	}
	items := []proto.Item{}
	for _, it := range rt.items {
		if it.Seq <= from || (p.Before != nil && *p.Before > 0 && it.Seq >= *p.Before) || (p.Through != nil && it.Seq > *p.Through) {
			continue
		}
		items = append(items, it)
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 500
	}
	if p.Turns > 0 {
		limit = p.Turns * 2
	}
	more, hasMore := false, false
	if len(items) > limit {
		if p.After != nil || p.Through != nil {
			items = items[:limit]
			end = items[len(items)-1].Seq
			more = true
		} else {
			items = items[len(items)-limit:]
			from = items[0].Seq - 1
			hasMore = true
		}
	}
	if p.Before != nil && *p.Before > 0 {
		end = *p.Before - 1
	}
	moreAfter := more
	if p.Through != nil {
		moreAfter = false
	}
	return map[string]any{"items": items, "history": rt.history, "from_seq": from, "to_seq": end,
		"has_more": hasMore, "more_after": moreAfter, "more": p.Through != nil && more}, nil
}

// intValueTP1 is the root's intValue (durablehistory_wire.go).
func intValueTP1(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// topicsTestDBTP1 is the root's todoTestDB (testkit_todo_test.go): a clean Postgres database, skipped without
// PERSONA_TEST_DATABASE_URL. It leaves out the to-do state machine todoTestDB installs (UseTodoState): no test here
// writes a to-do, and the to-dos are not the topics' to set up.
func topicsTestDBTP1(t testing.TB) *db.DB {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set (scripts/test/test-server.sh runs this on the hub machine)")
	}
	database, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	limitTestPoolTP1(t, database)
	return database
}

// limitTestPoolTP1 is the root's limitTestPool (testkit_todo_test.go).
func limitTestPoolTP1(t testing.TB, database *db.DB) {
	t.Helper()
	raw := os.Getenv("PERSONA_TEST_DB_MAX_CONNS")
	if raw == "" {
		return
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		t.Fatalf("PERSONA_TEST_DB_MAX_CONNS=%q", raw)
	}
	if err := database.LimitPoolForTest(context.Background(), int32(n)); err != nil {
		t.Fatal(err)
	}
}

// historyFixtureTP1 is the root's historyFixtureWithHub (testkit_conversation_test.go) on the topics' host: a clean
// database, the machine "server" with its main, lead, side and coding conversations, the main conversation
// "main-chat", and a runtime that answers the history reads.
func historyFixtureTP1(t *testing.T) (*Component, *tp1Host, *db.DB, *historyRuntimeTP1) {
	t.Helper()
	database := topicsTestDBTP1(t)
	f := newTP1Host(t).withMachine()
	f.SetStore(database)
	s := New(f)
	f.mu.Lock()
	f.main = "main-chat"
	f.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100},
		proto.Session{SessionID: "lead-chat", Assistant: true, Rev: 100},
		proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 100},
		proto.Session{SessionID: "coding-agent", PaneID: "pane-1", Rev: 100})
	rt := &historyRuntimeTP1{history: "h1", items: []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question one"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer one"},
		{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "same words"},
		{ID: "a2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "answer two"},
		{ID: "u3", Seq: 5, Role: "user", Kind: proto.KindText, Text: "same words"},
		{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "answer three"},
	}}
	f.answerNode(assistantwire.DeviceSessionItems, rt.page)
	return s, f, database, rt
}

// conversationTopicIntegrationFixtureTP1 is the root's conversationTopicIntegrationFixture
// (conversation_topics_integration_test.go) on the topics' host: the side conversation adopted as a logical
// conversation in the assistant's own space, the model a fake, and one item in the runtime.
func conversationTopicIntegrationFixtureTP1(t *testing.T) (*Component, *tp1Host, *db.DB, *historyRuntimeTP1, *conversationTopicIntegrationModelTP1) {
	t.Helper()
	s, f, d, runtime := historyFixtureTP1(t)
	if err := d.AdoptConversation(t.Context(), "server", "side-chat", "one", "claude", "h1"); err != nil {
		t.Fatal(err)
	}
	if err := d.NoteConversationSpaces(t.Context(), []db.ConversationSpace{{MachineID: "server", SessionID: "side-chat", Space: ""}}); err != nil {
		t.Fatal(err)
	}
	model := &conversationTopicIntegrationModelTP1{}
	s.conversationTopicJSON = model
	runtime.items = []proto.Item{{ID: "item-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Choose the release date"}}
	return s, f, d, runtime, model
}
