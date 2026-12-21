package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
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

func replyJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const (
	snapshotTaskLimit     = livesnapshot.TaskLimit
	snapshotOpenTodoLimit = livesnapshot.OpenTodoLimit
)

var scopeSnapshot = livesnapshot.Scope

func fitSnapshot(s prompts.Snapshot) string { return livesnapshot.Fit(s, snapshotBudget) }

// bigSnapshot fills every section the snapshot can carry, in Chinese as the real one is (a character is three bytes,
// the budget counts characters), with lines as long as the sources let them be (#3203).
func bigSnapshot(now time.Time) prompts.Snapshot {
	line := strings.Repeat("构建在等评审结论", 20) // 160 characters, the agents' line limit
	agents := func(n int, machine string) []prompts.SnapshotAgent {
		out := make([]prompts.SnapshotAgent, n)
		for i := range out {
			out[i] = prompts.SnapshotAgent{Label: "assistant › 整理发布说明", Machine: machine, Session: "01a1c3f3", Line: line,
				Link: "http://hub.example:18660/s/hub-1/01a1c3f3", Plan: &prompts.SnapshotAgentPlan{Done: 2, Total: 5, Current: "跑全量测试"}}
		}
		return out
	}
	tasks := make([]prompts.SnapshotTask, 12)
	for i := range tasks {
		tasks[i] = prompts.SnapshotTask{ID: "todo_1", Title: "落一份很长的报告", State: "在做", Last: line[:80*3], Doing: line[:80*3]}
	}
	unaccepted := make([]prompts.SnapshotAccept, 8)
	for i := range unaccepted {
		unaccepted[i] = prompts.SnapshotAccept{Title: "上线了", Verdict: line[:120*3], Changed: line[:60*3], Since: now}
	}
	followups := make([]prompts.SnapshotFollowup, 8)
	for i := range followups {
		followups[i] = prompts.SnapshotFollowup{At: now.Add(time.Hour), Label: "看一眼构建结果"}
	}
	return prompts.Snapshot{
		Now: now, Zone: "Asia/Shanghai",
		Machines: []prompts.SnapshotMachine{{Name: "the hub machine", ID: "hub-1", Online: true}},
		Needs:    agents(6, "hub-1"), Unread: agents(6, "build-1"), Awaiting: agents(4, "build-1"),
		Waiting: agents(6, "build-2"), Done: agents(20, "build-3"), Muted: agents(4, "build-4"),
		Working:  agents(12, "hub-1"),
		Chats:    &prompts.SnapshotChats{AtMe: []prompts.SnapshotChat{{Name: "发布群", Unread: 3, Preview: line[:40*3]}}, Other: []prompts.SnapshotChat{{Name: "运维群", Unread: 9}}},
		Calendar: &prompts.SnapshotCalendar{Events: []prompts.SnapshotEvent{{Start: now, End: now.Add(time.Hour), Title: "周会"}}},
		KB:       strings.Repeat("知识库条目很长很长。\n", 30), Tasks: tasks, Unaccepted: unaccepted, UnacceptedTotal: 12,
		Approvals: []prompts.SnapshotApproval{{ID: "todo_2", Title: "合并", Stage: "CI 绿", Gate: "等你点头"}},
		Plans:     []prompts.SnapshotPlan{{At: now, Titles: []string{"a", "b"}, Tasks: 2}},
		Asked:     []prompts.SnapshotAsked{{TodoID: "todo_3", Question: "先发哪个？", At: now}},
		Followups: followups, FollowupsTotal: 11, FollowingEnabled: true,
		Following: []prompts.SnapshotFollowing{{Title: "跟进的报价", Where: "项目群", Who: "评审", Next: "再问一次", CheckAt: now}}, FollowingTotal: 1,
		Routines: []prompts.SnapshotRoutine{{Label: "早报", Rule: "每天 09:00"}}, RoutinesTotal: 1,
		Missed: []prompts.SnapshotMiss{{At: now, Label: "清单", Why: line[:60*3]}}, MissedTotal: 1,
		Notified: []prompts.SnapshotNotified{{At: now, Level: "P1", Title: "构建完成了"}, {At: now, Level: "P0", Title: "发布卡住了", Held: true}}, NotifiedTotal: 2,
	}
}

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
		{MachineID: "server", SessionID: "work-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true, Title: "0102 | 研究 | 一件事", UpdatedAt: at(3), Origin: OriginTask},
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
// logicalSwitchPrepareLimit without racing one.
func conversationSwitchTestSettle(t *testing.T, s *Service) {
	t.Helper()
	waitFor(t, "segment sweeps to finish", func() bool {
		return s.logicalHistory().SweepIdle()
	})
}

// logicalTestDevices wraps physical devices with the logical projection bound to the service's singleton component,
// replacing the old root-package logicalDevices literal the moved wrapper no longer names.
func logicalTestDevices(d Devices, s *Service) *logicalhistory.LogicalDevices {
	return logicalhistory.NewLogicalDevices(d, s.logicalHistory())
}

// logicalTestDevicesBare wraps devices without a component for capability-only assertions that never read the index.
func logicalTestDevicesBare(d Devices) *logicalhistory.LogicalDevices {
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

func (m *memConvSwitchTerminalStore) AdoptConversationAliases(_ context.Context, machine, session, segID, engine, _ string, _ []string) error {
	m.memLogicalStore.mu.Lock()
	defer m.memLogicalStore.mu.Unlock()
	if m.convs[[2]string{machine, session}] != nil {
		return nil
	}
	m.convs[[2]string{machine, session}] = &db.LogicalConversation{
		MachineID: machine, SessionID: session, Epoch: 1,
		Segments: []logwire.Segment{
			reloadSegment(segID, 1, session, engine, "sub", "active"),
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
		return segmentTarget{Registered: true, Engine: engine, SupervisionPolicy: true, Prepare: true}, nil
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
		s.logicalSweep(context.Background())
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
	operation := logicalNodeOperation(&db.LogicalConversation{MachineID: item.Machine, SessionID: item.ConversationID}, item.OperationID)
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

// guestExt is the extensions' tools for the guest tests: a connector's two (lark_agent_reply, lark_chats) and Cua's.
// mail.attachment requests it is asked are kept in attachments.
type guestExt struct {
	called, sent []string
	attachments  []proto.MailAttachmentRequest
}

func (e *guestExt) AgentTools(context.Context, bool) (agents, assistantOnly []proto.Tool) {
	return nil, []proto.Tool{{Name: "computer_run"}, {Name: "lark_chats"}, {Name: "lark_agent_reply"}}
}

func (e *guestExt) CallTool(_ context.Context, _, _, name string, _ json.RawMessage, _ bool) (proto.ToolResult, bool) {
	if name == "lark_chats" || name == "lark_agent_reply" || name == "computer_run" {
		e.called = append(e.called, name)
		return proto.TextResult("ok "+name, false), true
	}
	return proto.ToolResult{}, false
}

func (e *guestExt) ConnectorTool(name string) bool {
	return name == "lark_chats" || name == "lark_agent_reply"
}

func (e *guestExt) ToolAccess(name string) (known, readOnly bool) {
	switch name {
	case "lark_chats":
		return true, true
	case "lark_agent_reply", "computer_run":
		return true, false
	}
	return false, false
}

func (e *guestExt) AssistantSummary(context.Context, string, string) (string, bool) { return "", false }

func (e *guestExt) AssistantLark(context.Context) (proto.AssistantLark, error) {
	return proto.AssistantLark{}, nil
}

func (e *guestExt) AnswerComputerElicit(context.Context, string, json.RawMessage) (map[string]any, error) {
	return nil, nil
}

func (e *guestExt) RecordNodeSent(_ context.Context, machine string, params json.RawMessage) (any, error) {
	e.sent = append(e.sent, machine+" "+string(params))
	return struct{}{}, nil
}

func (e *guestExt) MailAttachment(_ context.Context, req proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	e.attachments = append(e.attachments, req)
	return proto.MailAttachment{Filename: "statement.pdf", Mime: "application/pdf", Size: 4, Data: []byte("%PDF")}, nil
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
	afterPutSettings func(map[string]any)
}

func (st *ownerBuiltinTestStore) PutSettings(ctx context.Context, values map[string]any) error {
	if st.down() {
		return errors.New("database unavailable")
	}
	if err := st.downStore.PutSettings(ctx, values); err != nil {
		return err
	}
	if st.afterPutSettings != nil {
		hook := st.afterPutSettings
		st.afterPutSettings = nil
		hook(values)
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
	if s.holdMainBackground(ctx, to, msg) {
		return nil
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
