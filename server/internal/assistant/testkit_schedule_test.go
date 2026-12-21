package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/schedule/scheduletest"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Test helpers of the schedule tests that tests in other files also use. A testkit_*_test.go file
// holds helpers only (no Test, Benchmark, Fuzz or Example functions) and carries no shard
// build tag, so every shard build of this package compiles it.

// planUpdateStore is planMemStore whose plans can also change state, so a task_plan starts on it.
type planUpdateStore struct{ *planMemStore }

func (m planUpdateStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	p, ok := m.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State, p.Tasks, p.UpdatedAt = to, tasks, at
	m.plans[id] = p
	return true, nil
}

// availEvents are the details of the availability events of kind the service recorded, oldest first.
func availEvents(s *Service, kind string) []map[string]any {
	var out []map[string]any
	for _, e := range testEvents(s) {
		if e.Kind == kind {
			out = append(out, e.Detail)
		}
	}
	return out
}

// briefRunEnv is a morning routine that has run once on a fake hub, with Feishu paired and its pushes on.
type briefRunEnv struct {
	t     *testing.T
	s     *Service
	f     *fakeHub
	sess  proto.Session
	mu    sync.Mutex
	posts []map[string]any
	feat  *FeishuFeatures // what the owner has switched on (nil: main, pushes, reports)
}

const briefSummary = "今天先把登录崩溃验收掉。"

// newBriefRunEnv starts the morning routine (facts as given) and gives its conversation the model's answer; the
// board has two waiting cards and one task to verify.
func newBriefRunEnv(t *testing.T, facts bool) *briefRunEnv { return newBriefRunEnvWith(t, facts, nil) }

// newBriefRunEnvWith is newBriefRunEnv with more on the board when the run starts (its facts are worked out then).
func newBriefRunEnvWith(t *testing.T, facts bool, more func(e *briefRunEnv)) *briefRunEnv {
	t.Helper()
	if facts {
		needsBriefingModule(t)
	}
	return briefRunEnvWith(t, facts, more)
}

// briefRunEnvWith is newBriefRunEnvWith whether or not this build has the briefing module (modules_test.go).
func briefRunEnvWith(t *testing.T, facts bool, more func(e *briefRunEnv), off ...string) *briefRunEnv {
	t.Helper()
	f := newFakeHub().withMachine()
	e := &briefRunEnv{t: t, f: f}
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		feat := FeishuFeatures{Main: true, Pushes: true, Reports: true}
		e.mu.Lock()
		if e.feat != nil {
			feat = *e.feat
		}
		e.mu.Unlock()
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0), PublicURL: testWeb, Features: feat}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		e.mu.Lock()
		e.posts = append(e.posts, m)
		n := len(e.posts)
		e.mu.Unlock()
		return map[string]any{"message_id": fmt.Sprintf("om_brief_%d", n)}, nil
	})
	f.answerApp(AppFeishu, FeishuUpdateCard, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	e.s = withSettings(t, f, New(Options{Hub: f, Logf: testLogf(t), ModulesOff: off}))
	e.s.fleet.interactions = map[string]*pending{}
	e.s.todos.loaded, e.s.todos.todos, e.s.todos.activeBySession = true, map[string]*Todo{}, map[[2]string]string{}
	e.s.accept.loaded, e.s.accept.asks = true, map[string]*acceptAsk{}
	setTasks(e.s, schedule.Task{ID: "morning", Title: "早报", Prompt: "给我今天的早报", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true, Facts: facts})

	e.waiting("ix_old", "旧的问题", 90*time.Minute)
	e.waiting("ix_new", "新的问题", 5*time.Minute)
	e.verify("todo_v1", "修登录崩溃", "登录不再崩溃", 30*time.Hour)
	if more != nil {
		more(e)
	}

	sess, err := runNow(t, e.s, "morning")
	if err != nil {
		t.Fatal(err)
	}
	e.sess = sess
	f.setSessions("server", proto.Session{SessionID: sess.SessionID, Assistant: true})
	f.setItems(proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "⏰ 早报"}, proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: briefSummary})
	return e
}

func (e *briefRunEnv) waiting(id, question string, age time.Duration) {
	e.s.fleet.mu.Lock()
	defer e.s.fleet.mu.Unlock()
	e.s.fleet.interactions[id] = &pending{ix: proto.Interaction{ID: id, MachineID: "server", SessionID: "ag_" + id, Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: question}}, CreatedAt: time.Now().Add(-age)}}
}

func (e *briefRunEnv) verify(id, title, changed string, age time.Duration) {
	e.s.todos.todos[id] = &Todo{ID: id, Title: title, Origin: "conv1"}
	e.s.accept.asks[id] = &acceptAsk{MessageID: "om_" + id, Messages: []string{"om_" + id}, AskedAt: time.Now().Add(-age), MachineID: "server",
		SessionID: "ag_" + id, Changed: changed}
}

// features changes what the bot's owner has switched on.
func (e *briefRunEnv) features(f FeishuFeatures) {
	e.mu.Lock()
	e.feat = &f
	e.mu.Unlock()
	e.s.larkModule().ForgetStatus()
}

// mirror ends the routine's turn: the answer goes to Feishu.
func (e *briefRunEnv) mirror() {
	e.t.Helper()
	e.s.feishuMirror(context.Background(), e.sess.MachineID, e.sess.SessionID)
}

func (e *briefRunEnv) cards() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, p := range e.posts {
		c, _ := p["card"].(string)
		out = append(out, c)
	}
	return out
}

// at is hour:minute today in the owner's zone.
func (e *briefRunEnv) at(hour, minute int) time.Time {
	loc := e.s.location(context.Background())
	now := time.Now().In(loc)
	return time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, loc)
}

// reminded is how many "still not verified" cards were sent.
func (e *briefRunEnv) reminded() int {
	n := 0
	for _, c := range e.cards() {
		if strings.Contains(c, "还没验收") {
			n++
		}
	}
	return n
}

func (s *Service) briefCard(f *briefFacts, label, answer string) (*botcard.Card, string, []string) {
	pages, plain, shown := s.scheduleCards(f, label, answer, "", "", "")
	return (*botcard.Card)(pages[0].Card), plain, shown
}

func initBriefFallbackState(s *Service) {
	s.fleet.mu.Lock()
	s.fleet.interactions = map[string]*pending{}
	s.fleet.mu.Unlock()
	s.todos.mu.Lock()
	s.todos.loaded, s.todos.todos, s.todos.activeBySession = true, map[string]*Todo{}, map[[2]string]string{}
	s.todos.mu.Unlock()
	s.accept.mu.Lock()
	s.accept.loaded, s.accept.asks = true, map[string]*acceptAsk{}
	s.accept.mu.Unlock()
	s.fleetUp.Store(true)
}

func (e *briefRunEnv) briefItems() []FeedItem {
	e.t.Helper()
	items, _, err := e.s.feed(context.Background(), e.sess.SessionID, time.Time{})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []FeedItem
	for _, it := range items {
		if it.Kind == feedBrief {
			out = append(out, it)
		}
	}
	return out
}

// The model-only Inbox facts in a routine briefing (briefing.go). All items and times are synthetic.
func briefFollowingTestTime(at time.Time) *time.Time { return &at }

func briefFollowingTestTitles(rows []prompts.BriefFollow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Title
	}
	return out
}

// briefFollowingTestCopy copies every field these tests can ask the pure function to read, including pointed-to state.
func briefFollowingTestCopy(items []InboxItem) []InboxItem {
	out := append([]InboxItem(nil), items...)
	for i := range out {
		if items[i].DoneAt != nil {
			at := *items[i].DoneAt
			out[i].DoneAt = &at
		}
		if items[i].Follow != nil {
			f := *items[i].Follow
			if f.CheckAt != nil {
				at := *f.CheckAt
				f.CheckAt = &at
			}
			out[i].Follow = &f
		}
		if items[i].Handling != nil {
			h := *items[i].Handling
			if h.Since != nil {
				at := *h.Since
				h.Since = &at
			}
			out[i].Handling = &h
		}
	}
	return out
}

// later is a question of an Agent (session ag_<id>) on to-do todo, asked age ago, put into the queue.
func (e *briefRunEnv) later(id, todo, text string, age time.Duration) {
	e.t.Helper()
	if _, ok := e.s.todos.todos[todo]; !ok {
		e.s.todos.todos[todo] = &Todo{ID: todo, Title: todo, Origin: "conv1"}
	}
	if _, ok, _ := e.s.laterQueue(context.Background(), todo, "server", "ag_"+id, text, time.Now().Add(-age)); !ok {
		e.t.Fatalf("question %s was not queued", id)
	}
}

// later is the same for the facts-only tests.
func (e *briefEnv) later(todo, text string, age time.Duration) laterAsk {
	e.s.todos.todos[todo] = &Todo{ID: todo, Title: todo, Origin: "conv1"}
	a, ok, _ := e.s.laterQueue(context.Background(), todo, "box", "ag1", text, e.clk.Now().Add(-age))
	if !ok {
		panic("not queued")
	}
	return a
}

// working is an open task with an Agent that is working on it.
func (e *briefRunEnv) working(id, title, stage string, age time.Duration, sessions *[]proto.Session) {
	session := "ag_" + id
	e.s.todos.todos[id] = &Todo{ID: id, Title: title, Origin: "conv1", Stage: stage, CreatedAt: time.Now().Add(-age),
		Agents: []TodoAgent{{MachineID: "server", SessionID: session}}}
	*sessions = append(*sessions, proto.Session{SessionID: session, State: proto.StateWorking, Status: proto.StatusWorking})
}

const (
	briefDayRunes   = 4000
	briefDayReasons = 6
	briefDayRanges  = 5
	briefDayParts   = 5
	briefDaySummary = 300
	briefDayTitle   = 60
	briefDayWhat    = 100
)

const feedBrief = modapi.FeedKindBrief

type (
	briefProgress       = modapi.BriefTaskProgress
	briefBody           = modapi.BriefBody
	briefBodyRow        = modapi.BriefBodyRow
	briefBodyPRFollowup = modapi.BriefPRFollowup
)

func (s *Service) briefFactsAt(ctx context.Context, now time.Time, self string) *briefFacts {
	r, ok := s.briefingRunner(context.Background())
	if !ok {
		return nil
	}
	return r.FactsAt(ctx, now, self)
}

func (s *Service) briefModelText(f *briefFacts) string {
	r, ok := s.briefingRunner(context.Background())
	if !ok {
		return ""
	}
	return r.ModelText(f)
}

func (s *Service) briefBodyOf(f *briefFacts, title string) briefBody {
	r, ok := s.briefingRunner(context.Background())
	if !ok {
		return briefBody{}
	}
	return r.Body(f, title)
}

func (s *Service) briefSetSessionRun(session string, run *briefRun) {
	if r := s.retainedBriefingRunner(); r != nil {
		r.SetSessionRun(session, run)
	}
}

func (s *Service) briefSetTaskRun(taskID string, run *briefRun) {
	if r := s.retainedBriefingRunner(); r != nil {
		r.SetTaskRun(taskID, run)
	}
}

func (s *Service) briefTaskRunCount() int {
	r, ok := s.briefingRunner(context.Background())
	if !ok {
		return 0
	}
	return r.TaskRunCount()
}

func briefRunnerForTest(t *testing.T) *briefingadapt.Runner {
	t.Helper()
	needsBriefingModule(t)
	return newTestService(t, newFakeHub().withMachine()).backgroundComponents.briefing
}

func briefFollowing(t *testing.T, items []InboxItem, now time.Time, loc *time.Location) (waiting, due []prompts.BriefFollow) {
	t.Helper()
	return briefRunnerForTest(t).Following(toBriefInboxSignals(items), now, loc)
}

func briefDayBound(t *testing.T, d *prompts.BriefDay) {
	t.Helper()
	briefRunnerForTest(t).BoundDay(d)
}

// briefEnv is a bot and an assistant as the board's tests have them, with helpers for what the briefing lists.
type briefEnv struct{ *boardEnv }

func newBriefEnv(t *testing.T) *briefEnv {
	t.Helper()
	needsBriefingModule(t)
	e := &briefEnv{newBoardEnv(t)}
	e.s.accept.loaded, e.s.accept.asks = true, map[string]*acceptAsk{}
	return e
}

// verify is a task waiting for the owner to verify it, asked age ago.
func (e *briefEnv) verify(id, title string, age time.Duration) {
	e.s.todos.todos[id] = &Todo{ID: id, Title: title, Origin: "conv1"}
	e.s.accept.asks[id] = &acceptAsk{MessageID: "om_" + id, Messages: []string{"om_" + id}, AskedAt: e.clk.Now().Add(-age),
		MachineID: "box", SessionID: "ag1", Changed: title + " changed", Link: testWeb + "/todos?id=" + id}
}

// closed is a task closed age ago (startError: it never started).
func (e *briefEnv) closed(id, title string, age time.Duration, startError string) {
	at := e.clk.Now().Add(-age)
	e.s.todos.todos[id] = &Todo{ID: id, Title: title, Origin: "conv1", DoneAt: &at, StartError: startError}
}

// nudge marks the bot as having nudged under the card of ix.
func (e *briefEnv) nudge(ix proto.Interaction) {
	keepChatCard(e.s, ix.ID, &botCard{MessageID: "om_" + ix.ID, Ix: ix, At: ix.CreatedAt, NudgedAt: e.clk.Now()})
}

var needsHealthModule = platformtest.NeedsHealthModule

type intakeTestStore struct {
	memStore
	platformtest.HealthIntakeRows
}

func intakeHTTP(s *Service, method, path, body, role string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(RoleHeader, role)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

type healthTellMemStore struct {
	memStore
	platformtest.HealthTellReceipts
}

func healthTellService(t *testing.T) (*Service, *fakeHub, *healthTellMemStore) {
	t.Helper()
	f := healthHub()
	f.devices[0].Online = true
	f.answerNode(DeviceAssistantPrepare, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Dir string `json:"dir"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]any{"cwd": "/home/me/" + p.Dir}, nil
	})
	st := &healthTellMemStore{}
	s := newServiceOn(t, f, st)
	setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
	return s, f, st
}

func tellHealth(t *testing.T, s *Service, id, text string) assistantwire.HealthTellReceipt {
	t.Helper()
	b, _ := json.Marshal(assistantwire.HealthTell{ClientID: id, Text: text})
	w := intakeHTTP(s, "POST", "/api/v1/assistant/health/tell", string(b), "answer")
	if w.Code != 202 && w.Code != 200 {
		t.Fatalf("receipt: %d %s", w.Code, w.Body)
	}
	var r assistantwire.HealthTellReceipt
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// healthHub is a fake hub with one machine: the main conversation and another of the assistant's own, and two of the
// health space's (docs/assistant/health.md).
func healthHub() *fakeHub {
	f := claudeMDHub(Device{ID: "server", Name: "服务器", Kind: "local", Home: "/home/me"})
	f.sessions["server"] = []proto.Session{
		{SessionID: "main-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true, Title: "Persona", LastText: "今天的会"},
		{SessionID: "work-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true, Title: "1105 | 研究 | 工作的事", LastText: "工作"},
		{SessionID: "sleep-000-0000", Cwd: "/home/me/.persona/health", Assistant: true, Space: SpaceHealth, Title: "睡眠", LastText: "睡了 6 小时"},
		{SessionID: "steps-000-0000", Cwd: "/home/me/.persona/health", Assistant: true, Title: "步数", LastText: "8000 步"}, // Space from its directory
	}
	return f
}

func spaceTool(t *testing.T, s *Service, self, name, args string) (string, bool) {
	t.Helper()
	res := s.Tool(context.Background(), ToolCall{MachineID: "server", SessionID: self, Name: name, Arguments: json.RawMessage(args)})
	b, _ := json.Marshal(res)
	return string(b), res.IsError
}

// answerOutbound answers the next permission card on the phone (allow or not), checking it is tool's from conversation self
// and says what goes out.
func answerOutbound(t *testing.T, s *Service, self, tool, says string, allow bool) {
	t.Helper()
	answerOutboundIn(t, s, self, tool, says, "/home/me/.persona/health", allow)
}

// answerOutboundIn is answerOutbound for a conversation in directory cwd.
func answerOutboundIn(t *testing.T, s *Service, self, tool, says, cwd string, allow bool) {
	t.Helper()
	testGo(t, func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) { // sleep-ok: poll interval of a deadline loop; moved unchanged from health_test.go (#22704)
			if qs := s.pendingQuestions(); len(qs) == 1 {
				ix := qs[0]
				summaryMatches := strings.Contains(ix.Summary, says)
				if s.inputCardSource(ix, false) == cardConfirmOutbound {
					summaryMatches = summaryMatches || strings.Contains(string(ix.ToolInput), says)
				}
				if ix.Kind != proto.IxPermission || ix.ToolName != tool || ix.SessionID != self || !summaryMatches ||
					ix.Cwd != cwd {
					t.Errorf("card: %+v", ix)
				}
				raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
				if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: ix.ID, Answer: raw}); err != nil {
					t.Error(err)
				}
				return
			}
		}
		t.Error("no card on the phone")
	})
}

func askRecord(t *testing.T, database *db.DB, id string) *db.InteractionRecord {
	t.Helper()
	rec, err := database.InteractionRecord(context.Background(), id)
	if err != nil || rec == nil {
		t.Fatalf("history of %s: %v %v", id, rec, err)
	}
	return rec
}

// expireRecorded is askTodoEnv.expireWith with the card's history written as the fleet writes it in a manager
// (fleet_ix_own.go: the card when it goes up, "expired" before the tool hears of it); this env runs without the fleet.
func expireRecorded(e *askTodoEnv, database *db.DB, args string) (proto.Interaction, string) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan string, 1)
	go func() {
		text, err := e.s.toolAskUser(ctx, "server", "c1x1x1", json.RawMessage(args))
		if err != nil {
			text = "error: " + err.Error()
		}
		done <- text
	}()
	var ix proto.Interaction
	waitFor(e.t, "the question card", func() bool {
		if qs := e.s.pendingQuestions(); len(qs) == 1 {
			ix = qs[0]
			return true
		}
		return false
	})
	expired := proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}
	if err := database.InsertInteraction(ctx, ix); err != nil {
		e.t.Fatal(err)
	}
	if err := database.FinishInteraction(ctx, ix.ID, "expired", &expired); err != nil {
		e.t.Fatal(err)
	}
	answer, _ := json.Marshal(expired)
	if _, err := e.s.Action(ctx, Action{Op: "answer", InteractionID: ix.ID, Answer: answer}); err != nil {
		e.t.Fatal(err)
	}
	select {
	case text := <-done:
		return ix, text
	case <-ctx.Done():
		e.t.Fatal("ask_user did not return")
		return ix, ""
	}
}

// reportItems are the report items in conv1's feed, with their bodies decoded.
func reportItems(t *testing.T, s *Service) []reportBody {
	t.Helper()
	items, _, err := s.feed(context.Background(), "conv1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var out []reportBody
	for _, it := range items {
		if it.Kind != feedReport {
			continue
		}
		var b reportBody
		if err := json.Unmarshal(it.Body, &b); err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func pendingSignals(s *Service) int {
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	return len(s.supervise.pending)
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// attestScheduleOwnerTurn records a hub-vouched owner message via SendParams
// and populates the fake node's latest-turn transcript with that exact item.
func attestScheduleOwnerTurn(t *testing.T, s *Service, f *fakeHub, machine, session, text string) string {
	t.Helper()
	ctx := t.Context()
	f.mu.Lock()
	if f.sessions == nil {
		f.sessions = map[string][]proto.Session{}
	}
	if _, ok := f.sessions[machine]; !ok {
		f.sessions[machine] = []proto.Session{}
	}
	f.mu.Unlock()
	clientID := "owner-" + randomHex(8)
	s.originSet(ctx, machine, session, OriginUser, "", "")
	if _, err := s.SendParams(ctx, SendParams{
		MachineID: machine, SessionID: session, Human: true,
		Params: map[string]any{"client_msg_id": clientID, "text": text},
	}); err != nil {
		t.Fatal(err)
	}
	f.setItems(proto.Item{
		ID: "u_" + randomHex(4), Role: "user", Kind: proto.KindText, ClientMsgID: clientID, Text: text,
	})
	return clientID
}

// attestScheduleOwner records a hub-vouched current-turn owner message asking
// to create or update recurring schedules, for existing tests whose focus is
// schedule behavior rather than the consent card itself.
func attestScheduleOwner(t *testing.T, s *Service, machine, session string) {
	t.Helper()
	f, ok := s.hub.(*fakeHub)
	if !ok {
		t.Fatalf("attestScheduleOwner requires *fakeHub, got %T", s.hub)
	}
	attestScheduleOwnerTurn(t, s, f, machine, session, "每天定时帮我新建或修改这个周期任务")
}

// grantFixture is a task service on box (repoMachine) with one scheduled task, "deps", that runs in conversations of
// its own: the owner set it up to update the repository's dependencies. The node answers session.items with the
// fixture's items, whole (has_more false).
type grantFixture struct {
	t     *testing.T
	s     *Service
	f     *fakeHub
	mu    sync.Mutex
	items []proto.Item
	plans int // task_plan calls so far: each after the first is a task of its own (see plan)
}

func newGrantFixture(t *testing.T, tasks ...schedule.Task) *grantFixture {
	t.Helper()
	st := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
	f := newFakeHub().withMachine() // the assistant's own machine, where a round's conversation starts
	f.sessions["box"] = nil
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	s := newServiceOn(t, f, st)
	repoMachine(f, nil)
	if len(tasks) == 0 {
		tasks = []schedule.Task{depsTask()}
	}
	setTasks(s, tasks...)
	g := &grantFixture{t: t, s: s, f: f}
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		return map[string]any{"items": slices.Clone(g.items), "has_more": false}, nil
	})
	return g
}

func (g *grantFixture) setItems(items []proto.Item) {
	numberItems(items)
	g.mu.Lock()
	g.items = items
	g.mu.Unlock()
}

func depsTask() schedule.Task {
	return schedule.Task{ID: "deps", Title: "Dependency update", Prompt: "Update the app's dependencies and open a PR", Repeat: schedule.RepeatDaily,
		Time: "09:00", Enabled: true, CreatedBy: "assistant"}
}

// round runs task id the way the scheduler does and gives its conversation the turn that round started: what came
// before (earlier), the prompt the hub sent, written now, then whatever the agent did (extra), ending with the
// task_plan call being made. It returns the conversation's machine and id.
func (g *grantFixture) round(id string, earlier []proto.Item, extra ...proto.Item) (string, string) {
	g.t.Helper()
	return g.roundAs(id, false, earlier, extra...)
}

// roundAs is round, as the automatic retry of a failed run when retried.
func (g *grantFixture) roundAs(id string, retried bool, earlier []proto.Item, extra ...proto.Item) (string, string) {
	g.t.Helper()
	task, ok := taskByID(g.s, id)
	if !ok {
		g.t.Fatalf("no task %s", id)
	}
	now := time.Now()
	sess, err := g.s.schedule().RunTask(task, now, now, true, retried) // Run now: a round the hub starts too
	if err != nil {
		g.t.Fatal(err)
	}
	text, _ := g.f.lastSend(g.t)["text"].(string)
	if !strings.Contains(text, "message-source") {
		text = prompts.MessageSourceText(text, schedule.TaskMessageSource(task))
	}
	items := slices.Clone(earlier)
	items = append(items, proto.Item{Role: "user", Kind: proto.KindText, Text: text, TS: time.Now()})
	items = append(items, extra...)
	items = append(items, toolUse("mcp__persona__task_plan"))
	g.setItems(items)
	return sess.MachineID, sess.SessionID
}

// numberItems gives items the seqs a transcript would (from 1).
func numberItems(items []proto.Item) {
	for i := range items {
		items[i].Seq = i + 1
	}
}

// plan is task_plan from conversation session on machine with one writable task in cwd; it returns the plan's id
// and what the tool said.
func (g *grantFixture) plan(machine, session, cwd string, extra ...map[string]any) (string, string) {
	g.t.Helper()
	// Each plan is its own task: the same title in the same repository while an earlier one still runs is that task
	// again (#20861), which is not what these rounds are about.
	g.plans++
	title := "Update dependencies"
	if g.plans > 1 {
		title = fmt.Sprintf("Update dependencies (%d)", g.plans)
	}
	task := map[string]any{"title": title, "prompt": "Update and open a PR", "role": "worker",
		"machine": "box", "cwd": cwd, "permission": "bypassPermissions", "why": "the repository is on box", "schedule": "other",
		"schedule_title": "Forged", "schedule_basis": "forged"}
	for _, e := range extra {
		for k, v := range e {
			task[k] = v
		}
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []any{task}})
	out, err := g.s.toolTaskPlanFrom(context.Background(), machine, session, raw)
	if err != nil {
		g.t.Fatal(err)
	}
	return planIDPattern.FindString(out), out
}

func waitsForStart(out string) bool { return strings.Contains(out, "nothing has started") }

func toolUse(name string) proto.Item {
	return proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: name, ToolInput: json.RawMessage(`{}`)}
}

// roundTaskPlan is a round's task_plan of one dependency update in cwd, as the round's own conversation calls it.
func roundTaskPlan(g *grantFixture, machine, session, cwd string) (string, error) {
	raw, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{"title": "Update dependencies", "prompt": "Update and open a PR",
		"role": "worker", "machine": "box", "cwd": cwd, "permission": "bypassPermissions", "why": "the repository is on box"}}})
	return g.s.toolTaskPlanFrom(context.Background(), machine, session, raw)
}

// newestRun is the newest run of task id in session.
func newestRun(t *testing.T, s *Service, id, session string) schedule.ScheduleRun {
	t.Helper()
	sc, err := s.schedule().LockedSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Mu.Unlock()
	for i := len(sc.Runs) - 1; i >= 0; i-- {
		if sc.Runs[i].RefID == id && sc.Runs[i].SessionID == session {
			return sc.Runs[i]
		}
	}
	t.Fatalf("no run of %s in %s", id, session)
	return schedule.ScheduleRun{}
}

// run is what runDue does for one due task: read it as it is now, then run it.
func runNow(t *testing.T, h *Service, id string) (proto.Session, error) {
	t.Helper()
	task, ok := taskByID(h, id)
	if !ok {
		t.Fatalf("no task %s", id)
	}
	now := time.Date(2026, 11, 2, 1, 0, 0, 0, time.UTC)
	return h.schedule().RunTask(task, now, now, false, false)
}

// turnDurationItem is the item the transcript reader makes of Claude Code's system/turn_duration line: the turn it closes ended.
var testTurnDurationID atomic.Uint64

func turnDurationItem() proto.Item {
	return proto.Item{ID: fmt.Sprintf("turn-duration-%d", testTurnDurationID.Add(1)), Role: "system", Kind: "turn_duration",
		TurnDuration: &proto.TurnDuration{DurationMS: 4100, Source: "claude_turn_duration", ParentUUID: "p1"}}
}

// transcriptChat keeps the root fixtures' method shape while sharing the real transcript implementation.
type transcriptChat struct {
	*scheduletest.TranscriptChat
	file *transcript.File
	mu   *sync.Mutex
}

func newTranscriptChat(t *testing.T, codex bool) *transcriptChat {
	t.Helper()
	chat := scheduletest.NewTranscriptChat(t, codex)
	return &transcriptChat{TranscriptChat: chat, file: chat.File(), mu: chat.Mutex()}
}
func (c *transcriptChat) write(line string)     { c.Write(line) }
func (c *transcriptChat) user(text string)      { c.User(text) }
func (c *transcriptChat) assistant(text string) { c.Assistant(text) }
func (c *transcriptChat) end()                  { c.End() }
func (c *transcriptChat) toolCall(result string) {
	c.ToolCall(result)
}
func (c *transcriptChat) queued(text string) { c.Queued(text) }
func (c *transcriptChat) page(turns int) []proto.Item {
	return c.Page(turns)
}

func guardDiscoveryCursorForTest(s *Service, ctx context.Context, machine, session string, assistant bool, base string) string {
	cursor, _ := s.guardDiscoveryCursorChecked(ctx, machine, session, assistant, base, visibilityOpen)
	return cursor
}

func scheduleState(s *Service) ([]schedule.Task, []schedule.ScheduleRun) {
	sc := s.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	return append([]schedule.Task{}, sc.Tasks...), append([]schedule.ScheduleRun{}, sc.Runs...)
}

func scheduleRequest(s *Service, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/assistant/"+path, strings.NewReader(body)))
	return w
}

// readyHub is a fake hub whose main conversation is ready (the computer "server" with Claude Code on it), so
// scheduled runs are not skipped for want of one (schedule_ready.go).
func readyHub() *fakeHub {
	f := newFakeHub().withMachine()
	f.doctor = map[string]string{"server": "2.1.308"}
	return f
}

func setTasks(s *Service, tasks ...schedule.Task) *schedule.Schedule {
	sc := s.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	sc.Tasks = tasks
	sc.Mu.Unlock()
	return sc
}

func taskByID(s *Service, id string) (schedule.Task, bool) {
	sc := s.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if i := sc.IndexLocked(id); i >= 0 {
		return sc.Tasks[i], true
	}
	return schedule.Task{}, false
}

func scheduleStore(t *testing.T) *db.DB {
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
	database.UseTodoState(statestore.Machine{}) // tests write to-dos and ledgers through it directly
	// The process shares one database (dbtest.Main), so also forget the settings an earlier test saved: a main
	// conversation left there reroutes this test's schedule notices (scheduleFailureTarget) away from the owner push.
	for _, k := range []string{schedule.TasksKey, schedule.RoutinesKey, schedule.FollowupsKey, schedule.RunsKey, settingsKey} {
		if err := database.PutSetting(context.Background(), k, nil); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func waitRuns(t *testing.T, s *Service, n int) []schedule.ScheduleRun {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sc := s.schedule().LoadSchedule(context.Background())
		sc.Mu.Lock()
		runs := append([]schedule.ScheduleRun(nil), sc.Runs...)
		sc.Mu.Unlock()
		if len(runs) >= n {
			return runs
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d runs, have %+v", n, runs)
		}
		time.Sleep(10 * time.Millisecond) // sleep-ok: poll interval of a deadline loop; moved unchanged from schedule_test.go (#22704)
	}
}

// routineTierFixture: one computer with launchers alpha and beta, Main chat on alpha, and two profiles. Economy (in
// use) has only core, on alpha; performance has core on beta and deep.
func routineTierFixture(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	f.launcherList = []proto.Launcher{{Name: "alpha", Source: "zshrc", Agent: "claude"}, {Name: "beta", Source: "zshrc", Agent: "claude"}}
	s := newTestService(t, f)
	setTasks(s)
	efforts := []string{"low", "medium", "high", "xhigh", "max"}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{
			{ID: "default", Resolved: "m-default", Default: true, Efforts: efforts},
			{ID: "m-fast", Efforts: efforts},
			{ID: "m-deep", Efforts: efforts},
		}}, nil
	})
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.alpha", Model: "m-fast", Effort: "low"})
	putTierProfiles(t, s, "economy",
		map[string]models.ModelTier{"core": {Launcher: "alpha", Model: "m-fast", Effort: "medium"}},
		map[string]models.ModelTier{"core": {Launcher: "beta", Model: "m-deep", Effort: "high"}, "deep": {Launcher: "beta", Effort: "xhigh"}})
	return s, f
}

func pendingFor(s *Service, todo string) []superviseSignal {
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	var out []superviseSignal
	for _, g := range s.supervise.pending {
		if g.Todo == todo {
			out = append(out, g)
		}
	}
	return out
}

// agentAtWork lists todo's Agent as working, as the incident's was: an answer relayed to it would be delivered.
func agentAtWork(f *fakeHub, todo Todo) {
	c := idleAgent(time.Now())
	c.MachineID, c.SessionID = todo.Agents[0].MachineID, todo.Agents[0].SessionID
	c.Status, c.State = proto.StatusWorking, proto.StateWorking
	f.setSessions(c.MachineID, c)
}

func todoProgressTask(todoID string) schedule.Task {
	return schedule.Task{ID: "progress-check", Title: "Backfill check", Prompt: "Advance the backfill",
		TodoID: todoID, Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, Push: schedule.PushAsked}
}

func assessTodoRun(t *testing.T, s *Service, id string, change func()) (schedule.ScheduleRun, schedule.ScheduleTodoAssessment) {
	t.Helper()
	task, _ := taskByID(s, id)
	before, _ := s.scheduledTodoSnapshot(t.Context(), task, schedule.ScheduleRun{})
	task.TodoBefore = &before
	run := schedule.ScheduleRun{RefID: task.ID, At: time.Now().UTC(), Status: schedule.RunOK, MachineID: "server", SessionID: "check",
		TodoProgress: &schedule.ScheduleTodoAssessment{TodoID: task.TodoID, State: "pending"}}
	run.ID = s.schedule().RecordRun(run)
	if change != nil {
		change()
	}
	s.schedule().FinishScheduledTodo(t.Context(), task, run)
	_, runs := scheduleState(s)
	for _, r := range runs {
		if r.ID == run.ID && r.TodoProgress != nil {
			return run, *r.TodoProgress
		}
	}
	t.Fatal("missing assessment")
	return run, schedule.ScheduleTodoAssessment{}
}

// assessTodoBaseline runs task id's first linked check, which only sets the baseline the next one compares with.
// checkAskedTwice runs todo's progress check until it found no progress twice and so asked the owner, and returns the
// check and that decision.
func checkAskedTwice(t *testing.T, s *Service, todo string) (schedule.Task, *acceptAsk) {
	t.Helper()
	s.todoAskAfter = time.Nanosecond
	task := todoProgressTask(todo)
	setTasks(s, task)
	assessTodoBaseline(t, s, task.ID)
	assessTodoRun(t, s, task.ID, nil)
	assessTodoRun(t, s, task.ID, nil)
	return task, askOf(s, todo)
}

func assessTodoBaseline(t *testing.T, s *Service, id string) {
	t.Helper()
	if _, result := assessTodoRun(t, s, id, nil); result.State != "baseline" || result.NoProgress != 0 {
		t.Fatalf("the first linked run was more than a baseline: %+v", result)
	}
}

// limitRun runs task p in conversation s1 on server, its turn ending, once its watcher read it working, on Claude Code's
// usage-limit line, the session then as end makes it. It returns once the run is recorded failed, with that watcher
// ("goroutine N"): once it has ended, no retry it decided (the went-on and resumes paths) can follow; one it rearmed
// after a failed check runs on a goroutine of its own.
func limitRun(t *testing.T, n *fakeHub, h *Service, end func(*proto.Session)) string {
	t.Helper()
	h.schedule().SetTurnPoll(20 * time.Millisecond)
	n.items = []proto.Item{{Role: "assistant", Kind: "text", Text: limitText}}
	setTasks(h, schedule.Task{ID: "p", Title: "值守", Prompt: "go", Repeat: schedule.RepeatInterval, EveryMinutes: 30, At: time.Now().Add(-time.Minute), Enabled: true,
		MachineID: "server", CreatedBy: "assistant"})
	n.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true,
		Cwd: "/home/me/.persona/assistant"})
	from := n.callCount()
	if _, err := runNow(t, h, "p"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run's watcher to read its turn working", func() bool { return n.watcherReadAfter(from, "s1") != "" })
	n.mu.Lock()
	for i := range n.sessions["server"] {
		c := &n.sessions["server"][i]
		c.Status, c.State, c.LastText = proto.StatusDone, proto.StateIdle, limitText
		if end != nil {
			end(c)
		}
	}
	n.mu.Unlock()
	waitFor(t, "the failed run", func() bool {
		sc := h.schedule().LoadSchedule(context.Background())
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		return slices.ContainsFunc(sc.Runs, func(r schedule.ScheduleRun) bool {
			return r.RefID == "p" && r.Status == schedule.RunFailed && strings.Contains(r.Error, "You've hit your")
		})
	})
	if p := n.pushedBy(time.Now().Add(2 * time.Second)); len(p) == 0 || p[0].Title != "定时任务失败：值守" {
		t.Fatalf("the failure is pushed: %+v", p)
	}
	return n.watcherReadAfter(from, "s1")
}

func retried(h *Service) bool {
	sc := h.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	return slices.ContainsFunc(sc.Runs, func(r schedule.ScheduleRun) bool { return r.RefID == "p" && r.Retried })
}

func newTaskExecutionWaitService(t *testing.T, f *fakeHub, h Hub, assistantConfig string) *Service {
	t.Helper()
	if assistantConfig != "" {
		file := filepath.Join(t.TempDir(), managerconf.File)
		raw := `{"assistant":` + assistantConfig + `}`
		if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := readOwnConfig(file)
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.hello = c.Over(f.hello)
		f.mu.Unlock()
	}
	st := &memStore{}
	return withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))
}
