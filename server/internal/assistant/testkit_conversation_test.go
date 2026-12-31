package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/livesnapshot/snapshottest"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// Test helpers of the conversation tests that tests in other files also use. A testkit_*_test.go file
// holds helpers only (no Test, Benchmark, Fuzz or Example functions) and carries no shard
// build tag, so every shard build of this package compiles it.

// replyLedger is a store with the sent-as-user ledger, read as the manager's Postgres reads it for an archive day.
type replyLedger struct {
	*memStore
	mu   sync.Mutex
	rows []db.SentAsUser
}

func (l *replyLedger) SentAsUsersForArchive(_ context.Context, connector string, since, until time.Time) ([]db.SentAsUser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []db.SentAsUser
	for _, r := range l.rows {
		if r.Connector == connector && !r.At.Before(since) && r.At.Before(until) {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b db.SentAsUser) int { return a.At.Compare(b.At) })
	return out, nil
}

func replyJSON(t *testing.T, v any) json.RawMessage { return platformtest.JSON(t, v) }

const (
	snapshotTaskLimit     = livesnapshot.TaskLimit
	snapshotOpenTodoLimit = livesnapshot.OpenTodoLimit
)

var scopeSnapshot = livesnapshot.Scope

func fitSnapshot(s prompts.Snapshot) string { return livesnapshot.Fit(s, snapshotBudget) }

var bigSnapshot = snapshottest.BigSnapshot

var fitNow = time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)

func runes(s string) int { return utf8.RuneCountInString(s) }

func viewErrorsDB(t *testing.T) *db.DB {
	t.Helper()
	connection := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	database, err := db.Open(context.Background(), connection, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	return database
}

// Service-to-child handover can overlap. Separate service caches and DB handles
// must not turn a permanent deletion back into a visible conversation.
func sharedDeletionServices(t *testing.T) (*Service, *Service, *db.DB) {
	t.Helper()
	ctx := context.Background()
	first := todoTestDB(t)
	if err := first.PurgeSearch(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := db.Open(ctx, os.Getenv("PERSONA_TEST_DATABASE_URL"), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	f := healthHub()
	f.settings = &Settings{MachineID: "server", Main: "main-0000-0000"}
	f.sessions["server"][1].Title = "shared-private-title"
	blue, green := newServiceOn(t, f, first), newServiceOn(t, f, second)
	for _, s := range []*Service{blue, green} {
		if err := s.conversationAvailable(ctx, "server", "work-0000-0000"); err != nil {
			t.Fatal(err)
		}
	}
	return blue, green, first
}

type durableDeletionCountingStore struct {
	*memStore
	dmu            sync.Mutex
	settingReads   atomic.Int64
	singleReads    atomic.Int64
	idReads        atomic.Int64
	onSettingRead  func()
	onSingleRead   func(machine, session string)
	failSettingKey error
}

func newDurableDeletionCountingStore() *durableDeletionCountingStore {
	return &durableDeletionCountingStore{memStore: &memStore{}}
}

func (st *durableDeletionCountingStore) Setting(ctx context.Context, key string, v any) (bool, error) {
	if key == deletedConversationsKey {
		st.settingReads.Add(1)
		st.dmu.Lock()
		hook, fail := st.onSettingRead, st.failSettingKey
		st.dmu.Unlock()
		if hook != nil {
			hook()
		}
		if fail != nil {
			return false, fail
		}
	}
	return st.memStore.Setting(ctx, key, v)
}

func (st *durableDeletionCountingStore) ledgerLocked(ctx context.Context) map[string]json.RawMessage {
	rows := map[string]json.RawMessage{}
	_, _ = st.memStore.Setting(ctx, deletedConversationsKey, &rows)
	return rows
}

func (st *durableDeletionCountingStore) PutConversationDeletion(ctx context.Context, machine, session string, row json.RawMessage) error {
	st.dmu.Lock()
	defer st.dmu.Unlock()
	rows := st.ledgerLocked(ctx)
	rows[runtimeListID(machine, session)] = row
	return st.memStore.PutSetting(ctx, deletedConversationsKey, rows)
}

func (st *durableDeletionCountingStore) ConversationDeletion(ctx context.Context, machine, session string) (json.RawMessage, bool, error) {
	st.singleReads.Add(1)
	st.dmu.Lock()
	hook, fail := st.onSingleRead, st.failSettingKey
	st.dmu.Unlock()
	if hook != nil {
		hook(machine, session)
	}
	if fail != nil {
		return nil, false, fail
	}
	st.dmu.Lock()
	defer st.dmu.Unlock()
	raw, ok := st.ledgerLocked(ctx)[runtimeListID(machine, session)]
	return raw, ok, nil
}

func (st *durableDeletionCountingStore) ConversationDeletedID(ctx context.Context, session string) (bool, error) {
	st.idReads.Add(1)
	st.dmu.Lock()
	defer st.dmu.Unlock()
	for _, raw := range st.ledgerLocked(ctx) {
		var row deletedConversation
		if json.Unmarshal(raw, &row) == nil && row.ID == session {
			return true, nil
		}
	}
	return false, nil
}

// The manager's store is the database wrapped by repositorystore, and the sweeps find their stores on it by type
// assertion: a method it lacked would switch them off without a word.
var (
	_ logicalSwitchStore       = (*repositorystore.Store)(nil)
	_ logicalConversationStore = (*repositorystore.Store)(nil)
	_ conversationHistoryStore = (*repositorystore.Store)(nil)
)

// historyRuntime is a fake normalized runtime. No CLI or model process is started.
type historyRuntime struct {
	mu      sync.Mutex
	items   []proto.Item
	history string
	offline bool
	reads   int
	after   []int
	// sdkEnd answers a cursor past the end as the runtime SDK's page() does: from_seq is the cursor, to_seq the end.
	sdkEnd bool
}

func (rt *historyRuntime) page(_ string, raw json.RawMessage) (any, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.reads++
	if rt.offline {
		return nil, errors.New("fake runtime is offline")
	}
	var p historyParams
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
		from = max(0, intValue(p.From)-1)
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

func historyFixture(t *testing.T, logs ...func(string, ...any)) (*Service, *fakeHub, *db.DB, *historyRuntime) {
	t.Helper()
	logf := testLogf(t)
	if len(logs) > 0 {
		logf = logs[0]
	}
	return historyFixtureWithHub(t, logf, nil)
}

func historyFixtureWithHub(t *testing.T, logf func(string, ...any), wrapHub func(Hub) Hub) (*Service, *fakeHub, *db.DB, *historyRuntime) {
	t.Helper()
	database := todoTestDB(t)
	f := newFakeHub().withMachine()
	var hub Hub = f
	if wrapHub != nil {
		hub = wrapHub(f)
	}
	s := withSettings(t, f, New(Options{Hub: hub, Store: func() Store { return database }, Logf: logf}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat"; cfg.Leaders = []string{"lead-chat"} })
	f.mu.Lock()
	for _, id := range []string{"main-chat", "lead-chat", "side-chat", "coding-agent"} {
		f.known[id] = true
	}
	f.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100},
		proto.Session{SessionID: "lead-chat", Assistant: true, Rev: 100},
		proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 100},
		proto.Session{SessionID: "coding-agent", PaneID: "pane-1", Rev: 100})
	rt := &historyRuntime{history: "h1", items: []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question one"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer one"},
		{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "same words"},
		{ID: "a2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "answer two"},
		{ID: "u3", Seq: 5, Role: "user", Kind: proto.KindText, Text: "same words"},
		{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "answer three"},
	}}
	f.answerNode(DeviceSessionItems, rt.page)
	f.answerNode("session.item", func(_ string, raw json.RawMessage) (any, error) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if rt.offline {
			return nil, errors.New("fake runtime is offline")
		}
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		for _, it := range rt.items {
			if it.ID == p.ItemID {
				it.FullSize = 0
				return it, nil
			}
		}
		return nil, errors.New("fake source item not found")
	})
	f.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if rt.offline {
			return nil, errors.New("fake runtime is offline")
		}
		return map[string]any{"summary": "source engine compaction"}, nil
	})
	return s, f, database, rt
}

func readHistory(t *testing.T, s *Service, sid string, params map[string]any) historyPage {
	t.Helper()
	params["session_id"] = sid
	var page historyPage
	if err := s.call(t.Context(), "server", DeviceSessionItems, params, &page); err != nil {
		t.Fatal(err)
	}
	return page
}

type memHistoryStore struct {
	*fleetMem
	mu      sync.Mutex
	history map[searchKey]*db.ConversationHistory
	items   map[searchKey]map[string]logwire.Item
}

func newMemHistoryStore() *memHistoryStore {
	return &memHistoryStore{
		fleetMem: newFleetMem(), history: map[searchKey]*db.ConversationHistory{},
		items: map[searchKey]map[string]logwire.Item{},
	}
}

func (m *memHistoryStore) ConversationHistory(_ context.Context, machine, sid string) (*db.ConversationHistory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.history[searchKey{machine, sid}]
	if h == nil {
		return nil, nil
	}
	cp := *h
	cp.Coverage = append([]logwire.Range(nil), h.Coverage...)
	if h.TailSeq != nil {
		v := *h.TailSeq
		cp.TailSeq = &v
	}
	return &cp, nil
}

func (m *memHistoryStore) PutConversationPage(_ context.Context, p db.ConversationPage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := searchKey{p.MachineID, p.SessionID}
	h := m.history[k]
	if h == nil || h.History != p.History {
		if h != nil && p.ExpectedHistory != "" && p.ExpectedHistory != h.History {
			return db.ErrConversationHistoryChanged
		}
		h = &db.ConversationHistory{MachineID: p.MachineID, SessionID: p.SessionID, History: p.History}
		m.history[k] = h
		m.items[k] = map[string]logwire.Item{}
	}
	h.Revision = p.Revision
	h.Coverage = logread.MergeRanges(h.Coverage, logwire.Range{From: p.FromSeq, Through: p.ThroughSeq})
	if p.Tail {
		v := p.ThroughSeq
		h.TailSeq = &v
	}
	for _, it := range p.Items {
		row, err := logread.Bound(it)
		if err != nil {
			return err
		}
		m.items[k][it.ID] = row
	}
	return nil
}

func (m *memHistoryStore) ConversationItems(_ context.Context, machine, sid, history string, from, through, limit int, newest bool) ([]logwire.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := searchKey{machine, sid}
	h := m.history[k]
	if h == nil || h.History != history {
		return nil, nil
	}
	out := make([]logwire.Item, 0, len(m.items[k]))
	for _, row := range m.items[k] {
		if row.Item.Seq > from && row.Item.Seq <= through {
			out = append(out, row)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Item.Seq < out[j].Item.Seq })
	if limit > 0 && len(out) > limit {
		if newest {
			out = out[len(out)-limit:]
		} else {
			out = out[:limit]
		}
	}
	return out, nil
}

func (m *memHistoryStore) ConversationItemsContaining(_ context.Context, machine, sid, history string, after, through int, needle []byte, limit int) ([]logwire.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := searchKey{machine, sid}
	h := m.history[k]
	if h == nil || h.History != history {
		return nil, db.ErrConversationHistoryChanged
	}
	if len(needle) == 0 || through <= after || limit <= 0 {
		return nil, nil
	}
	var out []logwire.Item
	for _, row := range m.items[k] {
		if row.Item.Seq <= after || row.Item.Seq > through {
			continue
		}
		raw, err := json.Marshal(row.Item)
		if err != nil {
			return nil, err
		}
		if bytes.Contains(raw, needle) {
			out = append(out, row)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Item.Seq != out[j].Item.Seq {
			return out[i].Item.Seq > out[j].Item.Seq
		}
		return out[i].Item.ID > out[j].Item.ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *memHistoryStore) ConversationItem(_ context.Context, machine, sid, history, itemID string) (*logwire.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := searchKey{machine, sid}
	h := m.history[k]
	if h == nil || h.History != history {
		return nil, nil
	}
	row, ok := m.items[k][itemID]
	if !ok {
		return nil, nil
	}
	return &row, nil
}

func (m *memHistoryStore) PutConversationSummary(_ context.Context, machine, sid, history string, revision int64, summary string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.history[searchKey{machine, sid}]
	if h == nil || h.History != history {
		return db.ErrConversationHistoryChanged
	}
	h.Revision = revision
	h.Summary = summary
	h.SummaryKnown = true
	return nil
}

func (m *memHistoryStore) ConversationHistoryStats(_ context.Context) (db.ConversationHistoryStats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var stats db.ConversationHistoryStats
	stats.Conversations = int64(len(m.history))
	for _, rows := range m.items {
		stats.Items += int64(len(rows))
	}
	return stats, nil
}

const sealedCompaction = "This conversation was compacted natively by <account>: the compaction is sealed (encrypted) to that account and can't go to it now"

// extensionDo is a request of an extension's token, the hub naming the extension.
func extensionDo(e *todoEnv, method, path, body string) *httptest.ResponseRecorder {
	r := asApp(httptest.NewRequest(method, path, strings.NewReader(body)))
	r.Header.Set(RoleHeader, roleExtension)
	r.Header.Set(ExtensionHeader, "example-mover")
	w := httptest.NewRecorder()
	e.s.ServeHTTP(w, r)
	return w
}

// outcomeTimers holds the judgements again of s's held outcome lines (holdOutcomeLine) for the test to run.
type outcomeTimers struct {
	mu  sync.Mutex
	due []func()
}

func fakeOutcomeTimers(s *Service) *outcomeTimers {
	c := &outcomeTimers{}
	h := &s.outcomeLines
	h.mu.Lock()
	h.after = func(_ time.Duration, f func()) { c.mu.Lock(); c.due = append(c.due, f); c.mu.Unlock() }
	h.mu.Unlock()
	return c
}

// fire runs the judgements due now; it says how many there were.
func (c *outcomeTimers) fire() int {
	c.mu.Lock()
	due := c.due
	c.due = nil
	c.mu.Unlock()
	for _, f := range due {
		f()
	}
	return len(due)
}

var convDay = time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

// conversationsService is an assistant on "server" with its own conversations (main, work, an archived one, a
// guest's), the health space's, and an agent's session; f.items is what every session.items answers.
func conversationsService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := healthHub()
	at := func(h int) time.Time { return convDay.Add(time.Duration(h) * time.Hour) }
	f.sessions["server"] = []proto.Session{
		{MachineID: "server", SessionID: "main-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true, Title: "Persona", UpdatedAt: at(5)},
		{MachineID: "server", SessionID: "work-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true, Title: "0102 | 研究 | 一件事", UpdatedAt: at(3), Origin: "task"},
		{MachineID: "server", SessionID: "old0-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true, Title: "assistant", UpdatedAt: at(-48)},
		{MachineID: "server", SessionID: "arch-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true, Archived: true, UpdatedAt: at(2)},
		{MachineID: "server", SessionID: "gues-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true, UpdatedAt: at(4)},
		{MachineID: "server", SessionID: "slee-0000-0000", Cwd: "/home/me/.persona/health", Assistant: true, Space: SpaceHealth, UpdatedAt: at(4)},
		{MachineID: "server", SessionID: "agen-0000-0000", Cwd: "/home/me/code", UpdatedAt: at(4)},
	}
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })
	if err := s.guestSet(context.Background(), "server", "gues-0000-0000", []string{"lark_agent_reply"}); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func askConversations(t *testing.T, s *Service, method, params string, out any) error {
	t.Helper()
	res, ok, err := s.conversationsRequest(context.Background(), method, json.RawMessage(params))
	if !ok {
		t.Fatalf("%s not answered", method)
	}
	if err != nil {
		return err
	}
	b, err := rpc.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func convCode(err error) string { return codeOf(err) }

// conversationSwitchTestSettle waits until no sweep goroutine is advancing a conversation, so a test can change
// logicalhistory.SwitchPrepareLimit without racing one.
func conversationSwitchTestSettle(t *testing.T, s *Service) {
	t.Helper()
	waitFor(t, "segment sweeps to finish", func() bool {
		return s.logicalHistory().SweepIdle()
	})
}

// logicalTestDevices wraps physical devices with the logical projection bound to the service's singleton component,
// replacing the old root-package logicalDevices literal the moved wrapper no longer names.
func logicalTestDevices(d Devices, s *Service) *logicalDevices {
	return logicalhistory.NewLogicalDevices(d, s.logicalHistory())
}

// logicalTestDevicesBare wraps devices without a component for capability-only assertions that never read the index.
func logicalTestDevicesBare(d Devices) *logicalDevices {
	return logicalhistory.NewLogicalDevices(d, nil)
}

type memConvSwitchTerminalStore struct {
	*memLogicalStore

	mu             sync.Mutex
	switches       map[string]*db.ConversationSwitch
	handoffs       map[string]json.RawMessage
	claimed        map[string]bool
	acceptIdle     bool
	resolvePrepErr error
	pendingInput   map[[2]string]*db.ConversationInput
	unresolved     map[[2]string]*db.ConversationInput

	feedMu   sync.Mutex
	feedByID map[string]db.FeedRow
	feed     map[string][]db.FeedRow
}

func (s *memConvSwitchTerminalStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	return s.Store.(*memStore).UpdateSetting(ctx, key, edit)
}

func (m *memConvSwitchTerminalStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	m.feedMu.Lock()
	defer m.feedMu.Unlock()
	if _, exists := m.feedByID[row.ID]; exists {
		return errors.New("duplicate feed id")
	}
	m.feedByID[row.ID] = row
	m.feed[row.Conversation] = append(m.feed[row.Conversation], row)
	return nil
}

func (m *memConvSwitchTerminalStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	m.feedMu.Lock()
	defer m.feedMu.Unlock()
	row, ok := m.feedByID[id]
	if !ok {
		return nil, nil
	}
	cp := row
	return &cp, nil
}

func (m *memConvSwitchTerminalStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	m.feedMu.Lock()
	defer m.feedMu.Unlock()
	rows := m.feed[conversation]
	out := make([]db.FeedRow, len(rows))
	copy(out, rows)
	return out, nil
}

func (m *memConvSwitchTerminalStore) rejectedNotices(conversation string) []string {
	m.feedMu.Lock()
	defer m.feedMu.Unlock()
	var out []string
	for _, row := range m.feed[conversation] {
		var body noticeBody
		if row.Kind == feedNotice && strings.HasPrefix(row.ID, "switch-rejected-") && json.Unmarshal(row.Body, &body) == nil {
			out = append(out, body.Text)
		}
	}
	return out
}

func (m *memConvSwitchTerminalStore) AdoptConversationAliases(_ context.Context, machine, session, segID, engine, launcher, _ string, _ []string) error {
	m.memLogicalStore.mu.Lock()
	defer m.memLogicalStore.mu.Unlock()
	if m.convs[[2]string{machine, session}] != nil {
		return nil
	}
	m.convs[[2]string{machine, session}] = &db.LogicalConversation{
		MachineID: machine, SessionID: session, Epoch: 1,
		Segments: []logwire.Segment{
			reloadSegment(segID, 1, session, engine, launcher, "active"),
		},
	}
	return nil
}

func (m *memConvSwitchTerminalStore) BeginConversationSwitch(_ context.Context, machine, session string, op db.ConversationSwitch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := op
	cp.Phase = "preparing"
	cp.CreatedAt = time.Now().UTC()
	m.switches[op.OperationID] = &cp
	m.memLogicalStore.mu.Lock()
	if c := m.convs[[2]string{machine, session}]; c != nil {
		sw := cp
		c.Switch = &sw
	}
	m.memLogicalStore.mu.Unlock()
	return nil
}

func (m *memConvSwitchTerminalStore) ConversationSwitch(_ context.Context, _, _, opID string) (*db.ConversationSwitch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.switches[opID]
	if op == nil {
		return nil, nil
	}
	cp := *op
	return &cp, nil
}

func (m *memConvSwitchTerminalStore) setSwitchPhase(machine, session, opID, phase, errText string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.switches[opID]
	if op == nil {
		op = &db.ConversationSwitch{OperationID: opID, ExpectedEpoch: 1}
		m.switches[opID] = op
	}
	op.Phase = phase
	op.Error = errText
	m.memLogicalStore.mu.Lock()
	if c := m.convs[[2]string{machine, session}]; c != nil {
		if phase == "accepted" || phase == "rejected" {
			c.Switch = nil
		} else {
			sw := *op
			c.Switch = &sw
		}
	}
	m.memLogicalStore.mu.Unlock()
}

func (m *memConvSwitchTerminalStore) ResolveConversationDelivery(context.Context, string, string, string, int64, string, string) error {
	return nil
}

func (m *memConvSwitchTerminalStore) RequeueConversationInput(context.Context, string, string, string, int64, string) error {
	return nil
}

func (m *memConvSwitchTerminalStore) RecordConversationPreparedCandidate(context.Context, db.ConversationPreparedCandidate) error {
	return nil
}

func (m *memConvSwitchTerminalStore) ConversationPreparedCandidates(context.Context) ([]db.ConversationPreparedCandidate, error) {
	return nil, nil
}

func (m *memConvSwitchTerminalStore) ConversationPreparedCandidateDone(context.Context, string, string) error {
	return nil
}

func (m *memConvSwitchTerminalStore) PutConversationHandoff(_ context.Context, _, _, opID string, raw json.RawMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handoffs[opID] = append(json.RawMessage(nil), raw...)
	return nil
}

func (m *memConvSwitchTerminalStore) ConversationPreparation(_ context.Context, _, _, opID string) (json.RawMessage, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append(json.RawMessage(nil), m.handoffs[opID]...), m.claimed[opID], nil
}

func (m *memConvSwitchTerminalStore) ConversationPendingHandoff(context.Context, string, string, string) (json.RawMessage, error) {
	return nil, nil
}

func (m *memConvSwitchTerminalStore) ClearConversationPreparedSupervision(context.Context, string, string, string) error {
	return nil
}

func (m *memConvSwitchTerminalStore) ClaimConversationPreparation(_ context.Context, _, _, opID, _ string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.claimed[opID] {
		return false, nil
	}
	m.claimed[opID] = true
	return true, nil
}

func (m *memConvSwitchTerminalStore) ConversationPreparedSession(context.Context, string, string, string, string, int64) (string, error) {
	return "", nil
}

func (m *memConvSwitchTerminalStore) ResolveConversationPreparation(_ context.Context, machine, session, opID, outcome, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.resolvePrepErr != nil {
		return m.resolvePrepErr
	}
	if op := m.switches[opID]; op != nil {
		op.Phase = outcome
		op.Error = reason
	}
	if outcome == "rejected" {
		m.memLogicalStore.mu.Lock()
		if c := m.convs[[2]string{machine, session}]; c != nil {
			c.Switch = nil
		}
		m.memLogicalStore.mu.Unlock()
	}
	return nil
}

func (m *memConvSwitchTerminalStore) ConversationUnresolvedInput(_ context.Context, machine, session string) (*db.ConversationInput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in := m.unresolved[[2]string{machine, session}]
	if in == nil {
		return nil, nil
	}
	cp := *in
	return &cp, nil
}

func (m *memConvSwitchTerminalStore) ConversationInputPending(_ context.Context, machine, session string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pendingInput[[2]string{machine, session}] != nil, nil
}

func (m *memConvSwitchTerminalStore) ConversationsWithPendingInput(context.Context) (map[[2]string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[[2]string]bool{}
	for k, in := range m.pendingInput {
		out[k] = in != nil
	}
	return out, nil
}

func (m *memConvSwitchTerminalStore) ClaimConversationInput(_ context.Context, machine, session string, _ int64) (*db.ConversationInput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in := m.pendingInput[[2]string{machine, session}]
	if in == nil {
		return nil, nil
	}
	delete(m.pendingInput, [2]string{machine, session})
	cp := *in
	return &cp, nil
}

func (m *memConvSwitchTerminalStore) AcceptIdleConversationSwitch(_ context.Context, machine, session, opID string, _ int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.acceptIdle {
		return false, nil
	}
	if op := m.switches[opID]; op != nil {
		op.Phase = "accepted"
	}
	m.memLogicalStore.mu.Lock()
	if c := m.convs[[2]string{machine, session}]; c != nil {
		c.Switch = nil
	}
	m.memLogicalStore.mu.Unlock()
	return true, nil
}

func (m *memConvSwitchTerminalStore) CancelConversationSwitch(_ context.Context, machine, session, opID string, _ int64, reason string) (bool, error) {
	m.setSwitchPhase(machine, session, opID, "rejected", reason)
	return true, nil
}

func (m *memConvSwitchTerminalStore) NoteConversationSwitchError(context.Context, string, string, string, string) error {
	return nil
}

func (m *memConvSwitchTerminalStore) ConversationClosures(context.Context) ([][2]string, error) {
	return nil, nil
}

func (m *memConvSwitchTerminalStore) ConversationClosureDone(context.Context, string, string) error {
	return nil
}

func (m *memConvSwitchTerminalStore) RequeueClaimedConversationInput(context.Context, string, string, int64, db.ConversationInput, string) error {
	return nil
}

func (m *memConvSwitchTerminalStore) ConversationInputClaimCurrent(context.Context, string, string, int64, db.ConversationInput) (bool, error) {
	return true, nil
}

func (m *memConvSwitchTerminalStore) ResolveClaimedConversationDelivery(_ context.Context, machine, session string, _ int64, _ db.ConversationInput, opID, outcome string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if opID != "" {
		if op := m.switches[opID]; op != nil {
			op.Phase = outcome
		}
		m.memLogicalStore.mu.Lock()
		if c := m.convs[[2]string{machine, session}]; c != nil {
			if outcome == "rejected" {
				for i := range c.Segments {
					if c.Switch != nil && c.Segments[i].ID == c.Switch.SourceSegment {
						c.Segments[i].State = "active"
					} else {
						c.Segments[i].State = "abandoned"
					}
				}
				c.Epoch++
				c.Switch = nil
			}
		}
		m.memLogicalStore.mu.Unlock()
	}
	return nil
}

func (m *memConvSwitchTerminalStore) ResolveHistoricalConversationDelivery(context.Context, string, string, int64, db.ConversationInput, string) error {
	return nil
}

func (m *memConvSwitchTerminalStore) NoteConversationInputBlocked(context.Context, string, string, int64, db.ConversationInput, string) error {
	return nil
}

func (m *memConvSwitchTerminalStore) ResolveConversationInputManually(context.Context, string, string, string, db.ConversationInputResolution) error {
	return nil
}

func (m *memConvSwitchTerminalStore) MarkConversationSegmentDispatched(context.Context, string, string, string) error {
	return nil
}

var (
	_ logicalSwitchStore       = (*memConvSwitchTerminalStore)(nil)
	_ logicalDeliveryStore     = (*memConvSwitchTerminalStore)(nil)
	_ logicalSegmentInputStore = (*memConvSwitchTerminalStore)(nil)
)

type conversationSwitchTestItem = convswitch.ConversationSwitchItem
type conversationSwitchTestReport = convswitch.ConversationSwitchReport

type conversationSwitchTestRig struct {
	s *Service
	f *fakeHub
	d *db.DB

	mu                   sync.Mutex
	preparations         []map[string]any
	allowNonBatchPrepare bool
}

func newConversationSwitchTestRig(t *testing.T) *conversationSwitchTestRig {
	t.Helper()
	return newConversationSwitchTestRigWithHub(t, nil)
}

func newConversationSwitchTestRigWithHub(t *testing.T, wrapHub func(Hub) Hub) *conversationSwitchTestRig {
	t.Helper()
	s, f, d, _ := historyFixtureWithHub(t, func(string, ...any) {}, wrapHub)
	r := &conversationSwitchTestRig{s: s, f: f, d: d}
	f.mu.Lock()
	for _, id := range []string{"fresh-chat", "busy-chat", "target-chat", "restored-chat", "independent-chat"} {
		f.known[id] = true
	}
	f.mu.Unlock()
	r.setTurn(proto.StatusWorking)
	f.answerNode("assistant.segment.check", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		engine := "codex"
		if p["launcher"] == "sub" || p["launcher"] == "claude" {
			engine = "claude"
		}
		return devicewire.SegmentTarget{Registered: true, Engine: engine, SupervisionPolicy: true, Prepare: true}, nil
	})
	f.answerNode("assistant.segment.prepare", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		r.mu.Lock()
		allowNonBatch := r.allowNonBatchPrepare
		r.mu.Unlock()
		var state struct {
			Batches []struct {
				Items []conversationSwitchTestItem `json:"items"`
			} `json:"batches"`
		}
		found, err := r.d.Setting(context.Background(), "assistant.conversation_switches", &state)
		if err != nil || (!found && !allowNonBatch) {
			return nil, fmt.Errorf("prepare started before the batch was durable: found=%v err=%v", found, err)
		}
		durableTarget := false
		for _, batch := range state.Batches {
			for _, item := range batch.Items {
				if item.OperationID != "" && item.Target.Launcher == fmt.Sprint(p["launcher"]) && item.Target.Model == fmt.Sprint(p["model"]) && item.Target.Effort == fmt.Sprint(p["effort"]) {
					durableTarget = true
				}
			}
		}
		if !durableTarget && !allowNonBatch {
			return nil, fmt.Errorf("prepare started before its target and operation ID were durable: %+v", p)
		}
		r.mu.Lock()
		r.preparations = append(r.preparations, p)
		id := fmt.Sprintf("prepared-chat-%d", len(r.preparations))
		r.mu.Unlock()
		launcher := fmt.Sprint(p["launcher"])
		agent, model := "codex", fmt.Sprint(p["model"])
		if launcher == "sub" || launcher == "claude" {
			agent = "claude"
		}
		// answerNode handlers already run under f.mu.
		r.f.known[id] = true
		r.f.sessions["server"] = append(r.f.sessions["server"], proto.Session{SessionID: id, MachineID: "server", Assistant: true, Agent: agent, Launcher: launcher, Model: model, RequestedModel: &model, Effort: fmt.Sprint(p["effort"]), PermissionMode: fmt.Sprint(p["permission_mode"]), Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100})
		return map[string]any{"session_id": id, "prepared": true}, nil
	})
	for _, method := range []string{"assistant.segment.retire", "assistant.segment.restore"} {
		f.answerNode(method, func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
	}
	return r
}

func (r *conversationSwitchTestRig) setTurn(busyStatus string) {
	oldModel := "old-model"
	busyState := proto.StateIdle
	if busyStatus == proto.StatusWorking {
		busyState = proto.StateWorking
	}
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	rows := r.f.sessions["server"]
	haveFresh, haveBusy := false, false
	for i := range rows {
		switch rows[i].SessionID {
		case "fresh-chat":
			haveFresh = true
		case "busy-chat":
			haveBusy = true
			rows[i].Status, rows[i].State = busyStatus, busyState
		}
	}
	if !haveFresh {
		rows = append(rows, proto.Session{SessionID: "fresh-chat", MachineID: "server", Assistant: true, Agent: "claude", Launcher: "sub", Model: "transcript-model", RequestedModel: &oldModel, Effort: "high", Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100})
	}
	if !haveBusy {
		rows = append(rows, proto.Session{SessionID: "busy-chat", MachineID: "server", Assistant: true, Agent: "claude", Launcher: "sub", Model: "transcript-model", RequestedModel: &oldModel, Effort: "medium", Status: busyStatus, State: busyState, Rev: 100})
	}
	r.f.sessions["server"] = rows
}

func (r *conversationSwitchTestRig) moveBusyIndependently() {
	r.setTurn(proto.StatusIdle)
	r.f.mu.Lock()
	for i := range r.f.sessions["server"] {
		if r.f.sessions["server"][i].SessionID == "busy-chat" {
			r.f.sessions["server"][i].Launcher = "someone-elses-launcher"
			r.f.sessions["server"][i].Effort = "low"
		}
	}
	r.f.mu.Unlock()
}

func conversationSwitchTestCall(t *testing.T, s *Service, method, path, role, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		req.Header.Set(RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func conversationSwitchTestDecode(t *testing.T, code int, raw []byte) conversationSwitchTestReport {
	t.Helper()
	if code != http.StatusOK {
		t.Fatalf("conversation switch HTTP status %d: %s", code, raw)
	}
	var out conversationSwitchTestReport
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("conversation switch response %s: %v", raw, err)
	}
	return out
}

func conversationSwitchTestItemFor(t *testing.T, report conversationSwitchTestReport, id string) conversationSwitchTestItem {
	t.Helper()
	for _, item := range report.Items {
		if item.ConversationID == id {
			return item
		}
	}
	t.Fatalf("no item for %s: %+v", id, report)
	return conversationSwitchTestItem{}
}

func conversationSwitchTestStatus(t *testing.T, s *Service, id string) conversationSwitchTestReport {
	t.Helper()
	code, raw := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversation-switches/"+id, "", "")
	return conversationSwitchTestDecode(t, code, raw)
}

func conversationSwitchTestDrive(t *testing.T, s *Service, id string, outcomes map[string]string) conversationSwitchTestReport {
	t.Helper()
	var report conversationSwitchTestReport
	defer func() {
		if t.Failed() {
			t.Logf("last conversation batch report: %+v", report)
			if st, ok := s.store().(logicalSwitchStore); ok {
				for _, item := range report.Items {
					op, opErr := st.ConversationSwitch(context.Background(), item.Machine, item.ConversationID, item.OperationID)
					logical, logicalErr := st.LogicalConversation(context.Background(), item.Machine, item.ConversationID)
					pending, pendingErr := st.ConversationInputPending(context.Background(), item.Machine, item.ConversationID)
					t.Logf("completion state for %s: op=%+v opErr=%v logical=%+v logicalErr=%v pending=%v pendingErr=%v", item.ConversationID, op, opErr, logical, logicalErr, pending, pendingErr)
				}
			}
		}
	}()
	waitFor(t, "conversation batch "+id+" to reach "+fmt.Sprint(outcomes), func() bool {
		s.logicalHistory().LogicalSweep(context.Background())
		report = conversationSwitchTestStatus(t, s, id)
		for conversation, want := range outcomes {
			if conversationSwitchTestItemFor(t, report, conversation).Outcome != want {
				return false
			}
		}
		return true
	})
	conversationSwitchTestSettle(t, s)
	return report
}

func conversationSwitchTestPreparations(r *conversationSwitchTestRig) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]map[string]any, len(r.preparations))
	copy(out, r.preparations)
	return out
}

func conversationSwitchTestPreparationFor(t *testing.T, r *conversationSwitchTestRig, item conversationSwitchTestItem) map[string]any {
	t.Helper()
	operation := logicalhistory.LogicalNodeOperation(&db.LogicalConversation{MachineID: item.Machine, SessionID: item.ConversationID}, item.OperationID)
	var found []map[string]any
	for _, p := range conversationSwitchTestPreparations(r) {
		if p["operation_id"] == operation {
			found = append(found, p)
		}
	}
	if len(found) != 1 {
		t.Fatalf("prepare calls for %s operation %s: %+v", item.ConversationID, item.OperationID, found)
	}
	return found[0]
}

func liveSnap(s *Service) *prompts.Snapshot {
	return s.live.cache.Read().Snapshot()
}
