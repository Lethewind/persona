package briefingadapt

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The value persona_settings shows is the defaults until a value is stored, and stored values come back as written.
func TestSettingValueAndCheck(t *testing.T) {
	def, _ := json.Marshal(Defaults())
	if got := string(value(nil)); got != string(def) || got != `{"stalled_minutes":20,"silent_minutes":120,"orphan_minutes":10,"card_minutes":3,"max_rows":15}` {
		t.Fatalf("default value %s", got)
	}
	for _, bad := range []string{`{}`, `{"stalled_minutes":20,"silent_minutes":120,"orphan_minutes":10,"card_minutes":3,"max_rows":0}`,
		`{"stalled_minutes":0,"silent_minutes":120,"orphan_minutes":10,"card_minutes":3,"max_rows":15}`,
		`{"stalled_minutes":20,"silent_minutes":120,"orphan_minutes":10,"card_minutes":3,"max_rows":101}`,
		`{"stalled_minutes":10081,"silent_minutes":120,"orphan_minutes":10,"card_minutes":3,"max_rows":15}`, `"15"`, `[`} {
		if _, err := check(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if got, err := check(json.RawMessage(`null`)); err != nil || got != nil {
		t.Fatalf("null = %s, %v; want the defaults (nil)", got, err)
	}
	raw := `{"max_rows":7,"stalled_minutes":25,"silent_minutes":150,"orphan_minutes":12,"card_minutes":4}`
	stored, err := check(json.RawMessage(raw))
	if err != nil || string(stored) != `{"stalled_minutes":25,"silent_minutes":150,"orphan_minutes":12,"card_minutes":4,"max_rows":7}` {
		t.Fatalf("stored %s, %v", stored, err)
	}
	if got := describe(echoPrompts{})(value(stored), "zh-Hans"); got != "zh-Hans:assistant-settings_tool.briefing_waits_line{cards=4,orphan=12,rows=7,silent=150,stalled=25}" {
		t.Fatalf("describe %q", got)
	}
}

func TestRules(t *testing.T) {
	w := WaitsOf(nil)
	if w.CardAfter() != 3*time.Minute || w.OrphanAfter() != 10*time.Minute || w.StalledAfter(0) != 20*time.Minute ||
		w.SilentAfter(0) != 2*time.Hour || w.StalledAfter(40) != time.Hour || w.SilentAfter(100) != 150*time.Minute {
		t.Fatalf("rules %+v", w)
	}
	if got := WaitsOf(json.RawMessage(`not json`)); got != Defaults() {
		t.Fatalf("unreadable stored value: %+v", got)
	}
}

func TestWaitsOfDefaultsAndFoldBounds(t *testing.T) {
	def := Defaults()
	if got := WaitsOf(json.RawMessage(`{"stalled_minutes":30}`)); got != (waits{
		StalledMinutes: 30,
		SilentMinutes:  def.SilentMinutes,
		OrphanMinutes:  def.OrphanMinutes,
		CardMinutes:    def.CardMinutes,
		MaxRows:        def.MaxRows,
	}) {
		t.Errorf("partial stored waits = %+v", got)
	}
	for _, raw := range []string{`{}`, ` null `} {
		if got := WaitsOf(json.RawMessage(raw)); got != def {
			t.Errorf("WaitsOf(%s) = %+v, want defaults %+v", raw, got, def)
		}
	}
	if got := WaitsOf(json.RawMessage(`{"stalled_minutes":0,"silent_minutes":10081,"orphan_minutes":-5,"card_minutes":4,"max_rows":-3}`)); got != (waits{
		StalledMinutes: def.StalledMinutes,
		SilentMinutes:  def.SilentMinutes,
		OrphanMinutes:  def.OrphanMinutes,
		CardMinutes:    4,
		MaxRows:        def.MaxRows,
	}) {
		t.Errorf("out-of-range stored waits = %+v", got)
	}

	now := time.Unix(1700000000, 0).UTC()
	d := modapi.BriefDirection{
		Waits: []modapi.BriefWait{
			{Kind: "stalled", Since: now, TodoID: "other-1"},
			{Kind: "stalled", Since: now.Add(time.Minute), TodoID: "other-2"},
		},
	}
	(waits{MaxRows: -1}).FoldDirection(&d)
	if len(d.Waits) != 0 || d.More != 2 {
		t.Errorf("negative MaxRows fold: kept=%d more=%d, want 0 and 2", len(d.Waits), d.More)
	}
}

// Owner waits come first and are never folded; the others are ordered by age, then key, and bounded by MaxRows.
func TestFoldKeepsEveryOwnerWait(t *testing.T) {
	now := time.Now()
	var rows []modapi.BriefWait
	for i := 0; i < 17; i++ {
		rows = append(rows, modapi.BriefWait{Kind: "stalled", Since: now.Add(time.Duration(i) * time.Minute), TodoID: fmt.Sprintf("other-%02d", i)})
	}
	for i := 0; i < 20; i++ {
		kind := []string{"needs_user", "question", "permission", "private"}[i%4]
		rows = append(rows, modapi.BriefWait{Kind: kind, Since: now.Add(time.Duration(i) * time.Minute), TodoID: fmt.Sprintf("owner-%02d", i)})
	}
	d := modapi.BriefDirection{Waits: rows}
	Defaults().FoldDirection(&d)
	keep, more := d.Waits, d.More
	if len(keep) != 35 || more != 2 {
		t.Fatalf("kept %d, more %d; want 35 and 2", len(keep), more)
	}
	for n, row := range keep {
		if owner := OwnerWait(row.Kind); owner != (n < 20) {
			t.Fatalf("row %d (%+v) out of place", n, row)
		}
	}
	if keep[20].TodoID != "other-00" || keep[34].TodoID != "other-14" {
		t.Fatalf("the others are not oldest first: %s … %s", keep[20].TodoID, keep[34].TodoID)
	}
	same := []modapi.BriefWait{{Kind: "stalled", Since: now, TodoID: "b"}, {Kind: "stalled", Since: now, TodoID: "a"}}
	d.Waits = same
	Defaults().FoldDirection(&d)
	if d.Waits[0].TodoID != "a" {
		t.Fatalf("ties are not broken by key: %v", d.Waits)
	}
}

type fakeHost struct {
	t        *testing.T
	tasks    *fakeTasks
	todos    *fakeTodos
	inbox    *fakeInbox
	later    *fakeLater
	schedule *fakeSchedule
	feed     *fakeFeed
	delivery *fakeDelivery
	dayRecap *fakeDayRecap
	prompts  *fakePrompts
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	return &fakeHost{
		t:        t,
		tasks:    &fakeTasks{lang: "en", web: "https://hub.example", loc: time.UTC, fleetReady: true, feishuPushes: true},
		todos:    &fakeTodos{titles: map[string]string{}},
		inbox:    &fakeInbox{},
		later:    &fakeLater{},
		schedule: &fakeSchedule{claimed: map[string]bool{}, morningDue: true},
		feed:     &fakeFeed{},
		delivery: &fakeDelivery{},
		dayRecap: &fakeDayRecap{},
		prompts:  &fakePrompts{},
	}
}

func NewInstalledTestRunner(t *testing.T, resolve Resolve) *Runner {
	runner := newRunner(newFakeHost(t))
	runner.resolve = resolve
	return runner
}

func newRunner(host *fakeHost) *Runner {
	if host == nil {
		return &Runner{logf: func(string, ...any) {}, resolve: testResolve}
	}
	return New(testResolve, host.t.Logf, host.tasks, host.todos, host.inbox, host.later, host.dayRecap, host.schedule, host.feed, host.delivery, host.prompts)
}

func (r *Runner) Start(ctx context.Context, task modapi.BriefTaskInfo, now time.Time) string {
	text, _ := r.StartUnlessQuiet(ctx, task, now, nil)
	return text
}

func (r *Runner) StartUnlessQuiet(ctx context.Context, task modapi.BriefTaskInfo, now time.Time, skip func() bool) (string, bool) {
	text, skipped, _ := r.Prepare(ctx, task, now, skip)
	return text, skipped
}

func (r *Runner) StartReport(ctx context.Context, task modapi.BriefTaskInfo, now time.Time) string {
	task.Facts, task.Report = false, true
	text, _, _ := r.Prepare(ctx, task, now, nil)
	return text
}

type fakeTasks struct {
	lang, web    string
	loc          *time.Location
	fleetReady   bool
	feishuPushes bool
	board        []modapi.BriefBoardRow
	asks         map[string]modapi.BriefAsk
	done         []modapi.BriefDone
	failures     []modapi.BriefFailure
	failTotal    int
	northStar    modapi.BriefNorthStar
	confirm      modapi.BriefConfirmations
	setup        *modapi.BriefSetup
	setupTold    int
	digestMarked bool
	digest       []modapi.BriefTask
	overview     assistantwire.OverviewDigest
	overviewErr  error
	charts       bool
	topicRows    []assistantwire.ConversationTopicProgress
}

func (f *fakeTasks) BotLang(context.Context) string          { return f.lang }
func (f *fakeTasks) WebBase(context.Context) string          { return f.web }
func (f *fakeTasks) Location(context.Context) *time.Location { return f.loc }
func (f *fakeTasks) FleetReady() bool                        { return f.fleetReady }
func (f *fakeTasks) FeishuPushesOn(context.Context) bool     { return f.feishuPushes }
func (f *fakeTasks) BoardRows(context.Context, string, string, time.Time) []modapi.BriefBoardRow {
	return f.board
}
func (f *fakeTasks) OverviewDigest(context.Context, string, int) (assistantwire.OverviewDigest, error) {
	return f.overview, f.overviewErr
}
func (f *fakeTasks) FeishuCardChartsEnabled(context.Context) bool { return f.charts }
func (f *fakeTasks) AskCopy(id, _ string) (modapi.BriefAsk, bool) {
	a, ok := f.asks[id]
	return a, ok
}
func (f *fakeTasks) TodayFinished(context.Context, time.Time, *time.Location) []modapi.BriefDone {
	return f.done
}
func (f *fakeTasks) TodayFailures(context.Context, time.Time, *time.Location) ([]modapi.BriefFailure, int) {
	return f.failures, f.failTotal
}
func (f *fakeTasks) NorthStar(context.Context, time.Time, *time.Location, string) modapi.BriefNorthStar {
	return f.northStar
}
func (f *fakeTasks) Confirmations(context.Context, time.Time, *time.Location, string) modapi.BriefConfirmations {
	return f.confirm
}
func (f *fakeTasks) Leaders(context.Context, time.Time) []modapi.BriefLeader { return nil }
func (f *fakeTasks) Directions(context.Context, time.Time, string, string) ([]modapi.BriefDirection, []modapi.BriefDisabledRoutine) {
	return nil, nil
}
func (f *fakeTasks) Captures(context.Context, string, time.Time) []string { return nil }
func (f *fakeTasks) TaskBriefDigest(_ context.Context, _ time.Time, _ *time.Location, mark bool) ([]modapi.BriefTask, []modapi.BriefTask) {
	if mark {
		f.digestMarked = true
	}
	return f.digest, nil
}
func (f *fakeTasks) SetupFor(context.Context, time.Time, *time.Location, string, string) *modapi.BriefSetup {
	return f.setup
}
func (f *fakeTasks) SetupTold(setup *modapi.BriefSetup, _ time.Time) {
	if setup != nil {
		f.setupTold++
	}
}
func (f *fakeTasks) LinkMachine(machine string) string {
	if machine == "former-server" {
		return "server"
	}
	return machine
}
func (f *fakeTasks) TopicProgress(context.Context, string) []assistantwire.ConversationTopicProgress {
	return append([]assistantwire.ConversationTopicProgress(nil), f.topicRows...)
}

type fakeTodos struct {
	open      []modapi.BriefTodoProgress
	titles    map[string]string
	followups []modapi.BriefPRFollowup
}

func (f *fakeTodos) OpenProgressTodos(context.Context) []modapi.BriefTodoProgress { return f.open }
func (f *fakeTodos) TodoTitle(id string) (string, bool)                           { v, ok := f.titles[id]; return v, ok }
func (f *fakeTodos) StalePRFollowups(context.Context, time.Time, string) []modapi.BriefPRFollowup {
	return f.followups
}

func (f *fakeTodos) DeferredSupervision(context.Context, time.Time) []modapi.BriefDeferredSupervision {
	return nil
}
func (f *fakeTodos) SupervisionBriefed(context.Context, []string, time.Time) {}

type fakeInbox struct {
	signals    []modapi.BriefInboxSignal
	sourceSync []string
}

func (f *fakeInbox) FollowingSignals(context.Context) []modapi.BriefInboxSignal { return f.signals }

func (f *fakeInbox) SourceSyncFacts(context.Context, time.Time, string) []string { return f.sourceSync }

func TestSourceSyncFactsSurviveModelFailure(t *testing.T) {
	ctx := t.Context()
	h := newFakeHost(t)
	const line = "Mail is behind. Open Settings › Inbox Sources."
	h.inbox.sourceSync = []string{line}
	r := newRunner(h)
	now := time.Now().UTC()
	task := modapi.BriefTaskInfo{ID: "daily", Label: "Daily", Report: true}
	r.StartReport(ctx, task, now)
	r.NotStarted(ctx, task, modapi.BriefScheduleRun{RefID: task.ID, Due: now}, false)
	var notice string
	for _, item := range h.feed.items {
		if item.kind == "notice" {
			raw, err := json.Marshal(item.body)
			if err != nil {
				t.Fatal(err)
			}
			var body struct{ Text string }
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			notice = body.Text
		}
	}
	if !strings.Contains(notice, line) {
		t.Errorf("existing notice renderer has no fixed facts: %q", notice)
	}
	if len(h.delivery.fallbacks) != 1 {
		t.Fatalf("fallback deliveries = %d, want 1", len(h.delivery.fallbacks))
	}
	_, plain, _ := r.RenderCards(h.delivery.fallbacks[0].Facts, "Daily", "", "Model unavailable", "", "")
	if !strings.Contains(plain, line) {
		t.Errorf("fallback card omitted fixed facts: %q", plain)
	}
}

type fakeLater struct {
	rows  []modapi.BriefBoardRow
	total int
}

func (f *fakeLater) Rows(context.Context, string, string, time.Time, int) ([]modapi.BriefBoardRow, int) {
	return f.rows, f.total
}

type fakeSchedule struct {
	mu         sync.Mutex
	morningDue bool
	claimed    map[string]bool
	retried    []string
}

func (f *fakeSchedule) MorningFactsDue(context.Context, int) bool { return f.morningDue }
func (f *fakeSchedule) ClaimFallbackReceipt(_ context.Context, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claimed[key] {
		return false
	}
	f.claimed[key] = true
	return true
}
func (f *fakeSchedule) RetryNotStarted(taskID string, _ modapi.BriefScheduleRun) {
	f.retried = append(f.retried, taskID)
}

type fakeFeedEntry struct {
	id, session, kind, ref string
	body                   any
}
type fakeFeed struct{ items []fakeFeedEntry }

func (f *fakeFeed) AppendOnce(_ context.Context, id, session, kind, ref string, body any) error {
	f.items = append(f.items, fakeFeedEntry{id: id, session: session, kind: kind, ref: ref, body: body})
	return nil
}

type fakeMirrorPost struct {
	to        assistantwire.LarkMirror
	lang      string
	cards     []*assistantwire.BotCard
	fallbacks []string
	key       string
	sent      func()
}

type fakeDelivery struct {
	fallbacks []modapi.BriefFallbackSend
	mirrors   []fakeMirrorPost
	listed    int
}

func (f *fakeDelivery) PostMirror(_ context.Context, to assistantwire.LarkMirror, lang string, cards []*assistantwire.BotCard, fallbacks []string, key string, sent func()) {
	f.mirrors = append(f.mirrors, fakeMirrorPost{to: to, lang: lang, cards: cards, fallbacks: fallbacks, key: key, sent: sent})
}

func (f *fakeDelivery) ResolveFallbackTarget(context.Context, modapi.BriefTaskInfo, modapi.BriefScheduleRun) (string, modapi.BriefDevice, bool) {
	return "main", modapi.BriefDevice{ID: "m1", Name: "Host"}, true
}

func (f *fakeDelivery) SendFallback(_ context.Context, req modapi.BriefFallbackSend) {
	f.fallbacks = append(f.fallbacks, req)
}
func (f *fakeDelivery) MarkListed(*modapi.BriefSnapshot) { f.listed++ }

func TestPostMirrorPreservesPagesAndCompletion(t *testing.T) {
	h := newFakeHost(t)
	r := newRunner(h)
	first, second := &assistantwire.BotCard{}, &assistantwire.BotCard{}
	to := assistantwire.LarkMirror{SessionRef: assistantwire.SessionRef{MachineID: "m1", SessionID: "s1"}}
	sent := false
	var evidence string
	r.logf = func(format string, args ...any) { evidence = fmt.Sprintf(format, args...) }
	r.PostMirror(context.Background(), to, "en", []modapi.BriefCardPage{
		{Card: first, Fallback: "first"},
		{Card: second, Fallback: "second"},
	}, "brief-key", "sent:mirror:occurrence", func() { sent = true })
	if len(h.delivery.mirrors) != 1 {
		t.Fatalf("mirror posts = %d, want 1", len(h.delivery.mirrors))
	}
	got := h.delivery.mirrors[0]
	if got.to.SessionRef != to.SessionRef || got.lang != "en" || got.key != "brief-key" {
		t.Fatalf("mirror metadata changed: %+v", got)
	}
	if len(got.cards) != 2 || got.cards[0] != first || got.cards[1] != second {
		t.Fatalf("mirror cards changed or reordered: %+v", got.cards)
	}
	if !slices.Equal(got.fallbacks, []string{"first", "second"}) {
		t.Fatalf("mirror fallbacks = %v", got.fallbacks)
	}
	if sent || evidence != "" {
		t.Fatal("completion ran before the delivery port confirmed the send")
	}
	got.sent()
	if !sent || !strings.Contains(evidence, "sent:mirror:occurrence") || !strings.Contains(evidence, "delivery=confirmed scope=first_card") {
		t.Fatalf("missing mirror confirmation: %q", evidence)
	}
}

type fakeDayRecap struct{ recs []modapi.BriefDayRecording }

func (f *fakeDayRecap) TodaysRecordings(context.Context, time.Time, *time.Location) []modapi.BriefDayRecording {
	return f.recs
}

type fakePrompts struct {
	lastBrief modapi.BriefFacts
}

func (f *fakePrompts) RenderBriefFacts(b modapi.BriefFacts) string {
	f.lastBrief = b
	return fmt.Sprintf("facts:waiting=%d,done=%d,failed=%d,accept=%d,later=%d",
		b.WaitingTotal, b.DoneTotal, b.FailedTotal, b.AcceptTotal, b.LaterTotal)
}
func (*fakePrompts) RenderNorthStarFacts(lines []string) string { return strings.Join(lines, "\n") }
func (*fakePrompts) BriefDayRunes(d *modapi.BriefDay) int {
	n := 0
	for _, p := range d.Parts {
		n += len([]rune(p.Summary))
	}
	for _, e := range d.Timeline {
		n += len([]rune(e.Title)) + 20
	}
	for _, a := range d.Actions {
		n += len([]rune(a.Who)) + len([]rune(a.What)) + 10
	}
	return n
}
func (*fakePrompts) BoardRowMarkdown(_ string, n int, r modapi.BriefBoardRow) string {
	return fmt.Sprintf("**%d** %s", n, r.Summary)
}
func (*fakePrompts) OpenStageBar(_, stage string) string { return stage }
func (*fakePrompts) BoardRowPlain(_ string, n int, r modapi.BriefBoardRow) string {
	return fmt.Sprintf("%d. %s", n, r.Summary)
}
func (*fakePrompts) Translate(_ string, key string, args map[string]any) string {
	if args != nil {
		if n, ok := args["n"]; ok {
			return fmt.Sprintf("%s=%v", key, n)
		}
		if text, ok := args["text"]; ok {
			return fmt.Sprintf("%s:%v", key, text)
		}
	}
	return key
}
func (*fakePrompts) StripContext(s string) string { return s }

// Register wires the runner; Start/Sent/Claim/Push/Reached/Grace and Body wire JSON work purely over modapi ports.
func TestRunnerLifecycleAndWireJSON(t *testing.T) {
	h := newFakeHost(t)
	now := time.Now().UTC()
	h.tasks.board = []modapi.BriefBoardRow{
		{Blocking: true, ID: "ix_1", Summary: "Wait Q", From: "Agent", Machine: "m1", Session: "ag1", Waited: 5 * time.Minute},
		{Blocking: false, ID: "todo_1", Summary: "Verify T", From: "Agent", Asked: now.Add(-time.Hour)},
	}
	h.tasks.asks = map[string]modapi.BriefAsk{
		"todo_1": {Changed: "fixed bug", Verdict: "done", Outcome: "decide", Recommend: "ship", Decide: true},
	}
	h.tasks.done = []modapi.BriefDone{
		{ID: "todo_1", Title: "Waiting verify", At: now.Add(-time.Hour)}, // excluded from Done because in Accept
		{ID: "todo_2", Title: "Finished", At: now.Add(-2 * time.Hour)},
	}
	h.tasks.failures = []modapi.BriefFailure{
		{Kind: "routine", ID: "morning", Title: "Self retry"},
		{Kind: "routine", ID: "patrol", Title: "Other patrol", Why: "503"},
	}
	h.tasks.failTotal = 2
	h.tasks.setup = &modapi.BriefSetup{Week: "2026-W47", Suggestions: []modapi.BriefSetupSuggestion{{ID: "delegate", Setting: "x", Count: 3, Text: "Enable delegate"}}}
	h.todos.titles["todo_1"] = "Fix login"
	h.todos.open = []modapi.BriefTodoProgress{
		{ID: "todo_1", Title: "Skipped accept", CreatedAt: now.Add(-3 * time.Hour), Active: true},
		{ID: "todo_p2", Title: "Newer", Stage: "develop", CreatedAt: now.Add(-time.Hour), Active: true},
		{ID: "todo_p1", Title: "Older", Stage: "review", CreatedAt: now.Add(-2 * time.Hour), Active: true},
	}

	r := newRunner(h)
	model := r.Start(context.Background(), modapi.BriefTaskInfo{ID: "morning", Label: "Morning", Facts: true}, now)
	if !h.tasks.digestMarked || model != "facts:waiting=1,done=1,failed=1,accept=1,later=0" {
		t.Fatalf("Start: digestMarked=%v model=%q", h.tasks.digestMarked, model)
	}
	if r.TaskRunCount() != 1 {
		t.Fatalf("TaskRunCount = %d, want 1", r.TaskRunCount())
	}

	// Sent attaches the run and writes the `brief` feed item once (retried writes none).
	r.Sent(modapi.BriefScheduleRun{RefID: "morning", SessionID: "sess1", Due: now})
	if r.TaskRunCount() != 0 || !r.HasSession("sess1") || len(h.feed.items) != 1 {
		t.Fatalf("after Sent: tasks=%d has=%v feed=%d", r.TaskRunCount(), r.HasSession("sess1"), len(h.feed.items))
	}
	raw, err := json.Marshal(h.feed.items[0].body)
	if err != nil {
		t.Fatal(err)
	}
	var body modapi.BriefBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.DoneTotal != 1 || body.FailedTotal != 1 || len(body.Accept) != 1 || body.Accept[0].Title != "Fix login" ||
		body.Accept[0].Recommend != "ship" || len(body.Progress) != 2 || body.Progress[0].ID != "todo_p1" {
		t.Fatalf("body = %+v", body)
	}
	if !strings.Contains(string(raw), `"lines":[]`) || !strings.Contains(string(raw), `"sources":[]`) {
		t.Fatalf("empty wire lists became null: %s", raw)
	}

	// Claim succeeds once for this turn, rejects duplicates with claimed=true, and Push sends counts once.
	run, claimed := r.Claim("sess1", "⏰ Morning", "turn1", false)
	if run == nil || claimed {
		t.Fatalf("first Claim = %v, %v", run, claimed)
	}
	if run2, claimed2 := r.Claim("sess1", "⏰ Morning", "turn1", false); run2 != nil || !claimed2 {
		t.Fatalf("duplicate Claim = %v, %v", run2, claimed2)
	}
	if got := r.Push("sess1", "en", true); got == "" || h.delivery.listed != 1 {
		t.Fatalf("first Push = %q, listed=%d", got, h.delivery.listed)
	}
	if got := r.Push("sess1", "en", true); got != "" {
		t.Fatalf("second Push = %q, want empty", got)
	}
	r.Reached("sess1")
	if h.tasks.setupTold != 1 {
		t.Fatalf("setupTold = %d, want 1", h.tasks.setupTold)
	}
	if g := r.Grace(context.Background(), now, 9*60); g != Grace {
		t.Fatalf("Grace = %d, want %d", g, Grace)
	}
}

func TestRunnerFallbackAndNotStarted(t *testing.T) {
	h := newFakeHost(t)
	h.tasks.northStar = modapi.BriefNorthStar{Lines: []string{"NS line"}, HasStore: true}
	r := newRunner(h)
	now := time.Now().UTC()
	due := now.Truncate(time.Minute)
	task := modapi.BriefTaskInfo{ID: "daily", Label: "Daily", Report: true}
	if got := r.StartReport(context.Background(), task, now); got != "NS line" {
		t.Fatalf("StartReport = %q, want north-star lines", got)
	}
	// Pre-delivery failure delivers from by-task snapshot and schedules one retry; duplicate occurrence is deduped.
	sched := modapi.BriefScheduleRun{ID: "run1", RefID: "daily", Due: due}
	r.NotStarted(context.Background(), task, sched, true)
	if len(h.feed.items) != 1 || !strings.HasPrefix(h.feed.items[0].id, "feed_brief_fallback_") ||
		len(h.delivery.fallbacks) != 1 || !slices.Equal(h.schedule.retried, []string{"daily"}) {
		t.Fatalf("NotStarted: feed=%+v fallbacks=%+v retried=%v", h.feed.items, h.delivery.fallbacks, h.schedule.retried)
	}
	delivered := h.delivery.fallbacks[0]
	if delivered.Run.SessionID != "main" || delivered.Run.MachineID != "m1" || delivered.Device.ID != delivered.Run.MachineID || delivered.Device.Name != "Host" {
		t.Fatalf("wrong pre-dispatch delivery target: %+v / %+v", delivered.Run, delivered.Device)
	}
	// Second failure for the same routine+due is deduplicated by ClaimFallbackReceipt.
	r.NotStarted(context.Background(), task, sched, false)
	if len(h.delivery.fallbacks) != 1 {
		t.Fatalf("duplicate occurrence delivered %d fallbacks, want 1", len(h.delivery.fallbacks))
	}
}

func TestDayMergesAndBounds(t *testing.T) {
	h := newFakeHost(t)
	now := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	h.dayRecap.recs = []modapi.BriefDayRecording{
		{
			ID: "r1", Part: 1, StartedAt: start, Duration: 3600, Chars: 100,
			SpanStart: start, SpanEnd: now, HasCoverage: true, CoverageTo: 3600,
			Gaps: []modapi.BriefDayCoverageGap{{From: 600, To: 1500, Reason: "interrupted"}},
			Recap: &modapi.BriefDayRecap{
				GeneratedAt: start.Add(2 * time.Hour), CoversTo: 3600, Summary: "Morning summary",
				Timeline: []modapi.BriefDayTimelineEntry{{From: 60, To: 120, Meeting: true, Title: "Standup"}},
				Actions: []modapi.BriefDayRecapAction{
					{At: 100, Who: "Bo", What: "Unconfirmed"},
					{At: 120, Who: "Bo", What: "Already todo", TodoID: "t1"},
				},
			},
		},
		{ID: "r2", Part: 2, StartedAt: start.Add(2 * time.Hour), Duration: 1800, Chars: 0, SpanStart: start.Add(2 * time.Hour), SpanEnd: now},
	}
	day := newRunner(h).Day(context.Background(), now, time.UTC)
	if day == nil || day.From != "08:00" || day.To != "20:00" || day.Transcribed != "10:30" ||
		len(day.Parts) != 2 || day.Parts[1].State != "none" || day.Parts[1].Recorded != 30 ||
		len(day.Timeline) != 1 || !day.Timeline[0].Meeting || len(day.Actions) != 1 || len(day.Gaps) != 1 {
		t.Fatalf("Day = %+v", day)
	}
}

// max_rows bounds only the non-owner tail, in main as well as every leader. Every owner-wait row remains, even when
// owner rows alone exceed the configured limit; the folded rows become one direction-level "N more" count.
func TestFoldBriefDirectionKeepsEveryOwnerWait(t *testing.T) {
	waits := Defaults()
	now := time.Now().UTC()
	for _, ownerDirection := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner_direction_%v", ownerDirection), func(t *testing.T) {
			d := modapi.BriefDirection{Owner: ownerDirection}
			for i := 0; i < 20; i++ {
				d.Waits = append(d.Waits, modapi.BriefWait{TodoID: fmt.Sprintf("owner-%02d", i), Kind: "needs_user", Since: now.Add(time.Duration(i) * time.Minute)})
			}
			for i := 0; i < 17; i++ {
				d.Waits = append(d.Waits, modapi.BriefWait{TodoID: fmt.Sprintf("other-%02d", i), Kind: "stalled", Since: now.Add(time.Duration(i) * time.Minute)})
			}
			waits.FoldDirection(&d)
			if len(d.Waits) != 35 || d.More != 2 {
				t.Fatalf("kept %d rows, more %d; want 35 and 2", len(d.Waits), d.More)
			}
			for i := 0; i < 20; i++ {
				if d.Waits[i].Kind != "needs_user" {
					t.Fatalf("owner row %d was folded or sorted behind another wait: %+v", i, d.Waits[i])
				}
			}
		})
	}
}

func TestGapNormalizationWaitsValidationAndLaterRouteGuards(t *testing.T) {
	// 1. Blank/whitespace and "?" coverage gap reasons merge and never push len(d.Gaps) past DayReasons;
	// inverted gap spans (To < From) do not subtract from valid gap minutes.
	h := newFakeHost(t)
	now := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	h.dayRecap.recs = []modapi.BriefDayRecording{
		{
			ID: "r1", Part: 1, StartedAt: start, Duration: 18000, Chars: 100,
			SpanStart: start, SpanEnd: now, HasCoverage: true, CoverageTo: 18000,
			Gaps: []modapi.BriefDayCoverageGap{
				{From: 0, To: 600, Reason: ""},             // 10m unknown
				{From: 600, To: 720, Reason: "   "},        // 2m unknown
				{From: 720, To: 840, Reason: "?"},          // 2m unknown -> total 14m, count 3
				{From: 900, To: 1800, Reason: "offline"},   // 15m
				{From: 2400, To: 1800, Reason: "offline"},  // inverted (-10m): must not reduce 15m to 5m
				{From: 3000, To: 4200, Reason: "muted"},    // 20m
				{From: 4500, To: 5400, Reason: "call"},     // 15m
				{From: 5500, To: 6300, Reason: "sleep"},    // 13m
				{From: 6400, To: 7060, Reason: "charging"}, // 11m
				{From: 7200, To: 7500, Reason: "tiny"},     // 5m (7th distinct reason -> folded)
			},
		},
		{
			ID: "r2", Part: 2, StartedAt: start, Duration: 18000, Chars: 100,
			SpanStart: start, SpanEnd: now, HasCoverage: true, CoverageTo: 18000,
			Gaps: []modapi.BriefDayCoverageGap{
				{From: 0, To: 600, Reason: "?"}, // duplicate of part 1's [0,600] "" gap
			},
		},
	}
	day := newRunner(h).Day(context.Background(), now, time.UTC)
	if len(day.Gaps) > DayReasons {
		t.Fatalf("len(day.Gaps) = %d, exceeds DayReasons (%d): %+v", len(day.Gaps), DayReasons, day.Gaps)
	}
	unknownCount := 0
	offlineMin := 0
	for _, g := range day.Gaps {
		if g.Reason == "?" {
			unknownCount++
			if g.Count != 3 || g.Minutes != 14 {
				t.Fatalf("merged '?' gap = %+v, want Count=3 Minutes=14", g)
			}
		}
		if g.Reason == "offline" {
			offlineMin = g.Minutes
		}
	}
	if unknownCount != 1 || offlineMin != 15 {
		t.Fatalf("unknownCount=%d offlineMin=%d, want 1 and 15 (gaps=%+v)", unknownCount, offlineMin, day.Gaps)
	}

	// 2. check rejects unknown fields and trailing JSON; FoldDirection breaks ties by (TodoID, InteractionID) tuple.
	for _, bad := range []string{
		`{"stalled_minutes":20,"silent_minutes":120,"orphan_minutes":10,"card_minutes":3,"max_rows":15,"stalled":5}`,
		`{"stalled_minutes":20,"silent_minutes":120,"orphan_minutes":10,"card_minutes":3,"max_rows":15}{}`,
		`null {}`,
	} {
		if _, err := check(json.RawMessage(bad)); err == nil {
			t.Fatalf("check accepted invalid JSON %s", bad)
		}
	}
	dir := modapi.BriefDirection{
		Waits: []modapi.BriefWait{
			{Kind: "stalled", Since: now, TodoID: "todo_10", InteractionID: "a"},
			{Kind: "stalled", Since: now, TodoID: "todo_1", InteractionID: "z"},
		},
	}
	Defaults().FoldDirection(&dir)
	if dir.Waits[0].TodoID != "todo_1" {
		t.Fatalf("FoldDirection tie-break inverted TodoID order: %+v", dir.Waits)
	}
}

// echoPrompts echoes what a setting's line asks the host's catalog for: the language, the key and the arguments in
// key order (the words themselves: assistant/settings's TestModuleSettingCardLinesInTheOwnersLanguage).
type echoPrompts struct{ modapi.PromptPort }

func (echoPrompts) Translate(lang, key string, args map[string]any) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(args)) {
		parts = append(parts, k+"="+fmt.Sprint(args[k]))
	}
	if len(parts) == 0 {
		return lang + ":" + key
	}
	return lang + ":" + key + "{" + strings.Join(parts, ",") + "}"
}

func TestFollowingMidnightDST(t *testing.T) {
	ptr := func(ts time.Time) *time.Time { return &ts }
	for _, tc := range []struct {
		zone          string
		prevDayStart  time.Time
		dstDayStart   time.Time
		afterDSTStart time.Time
	}{
		{
			zone:          "America/Havana",
			prevDayStart:  time.Date(2026, 3, 7, 5, 0, 0, 0, time.UTC), // 2026-03-07 00:00 -05:00
			dstDayStart:   time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC), // 2026-03-08 01:00 -04:00
			afterDSTStart: time.Date(2026, 3, 9, 4, 0, 0, 0, time.UTC), // 2026-03-09 00:00 -04:00
		},
		{
			zone:          "America/Santiago",
			prevDayStart:  time.Date(2026, 9, 5, 4, 0, 0, 0, time.UTC), // 2026-09-05 00:00 -04:00
			dstDayStart:   time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC), // 2026-09-06 01:00 -03:00
			afterDSTStart: time.Date(2026, 9, 7, 3, 0, 0, 0, time.UTC), // 2026-09-07 00:00 -03:00
		},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Skipf("timezone %s unavailable: %v", tc.zone, err)
			}
			signals := []modapi.BriefInboxSignal{
				{ID: "before-prev", Open: true, Title: "before-prev", Now: inboxNowWaiting, CheckAt: ptr(tc.prevDayStart.Add(-time.Nanosecond))},
				{ID: "prev-start", Open: true, Title: "prev-start", Now: inboxNowWaiting, CheckAt: ptr(tc.prevDayStart)},
				{ID: "prev-noon", Open: true, Title: "prev-noon", Now: inboxNowWaiting, CheckAt: ptr(tc.prevDayStart.Add(12 * time.Hour))},
				{ID: "prev-end", Open: true, Title: "prev-end", Now: inboxNowWaiting, CheckAt: ptr(tc.dstDayStart.Add(-time.Nanosecond))},
				{ID: "dst-start", Open: true, Title: "dst-start", Now: inboxNowWaiting, CheckAt: ptr(tc.dstDayStart)},
				{ID: "dst-late", Open: true, Title: "dst-late", Now: inboxNowWaiting, CheckAt: ptr(tc.afterDSTStart.Add(-30 * time.Minute))},
				{ID: "after-dst", Open: true, Title: "after-dst", Now: inboxNowWaiting, CheckAt: ptr(tc.afterDSTStart)},
			}

			// Day before midnight spring-forward must include all items on prevDay and exclude dstDayStart.
			_, dueBefore := Following(signals, tc.prevDayStart.Add(9*time.Hour), loc)
			var gotBefore []string
			for _, f := range dueBefore {
				gotBefore = append(gotBefore, f.Title)
			}
			wantBefore := []string{"prev-start", "prev-noon", "prev-end"}
			if !slices.Equal(gotBefore, wantBefore) {
				t.Fatalf("day before DST due = %v, want %v", gotBefore, wantBefore)
			}

			// Midnight spring-forward day itself must include items from dstDayStart until afterDSTStart.
			_, dueOn := Following(signals, tc.dstDayStart.Add(9*time.Hour), loc)
			var gotOn []string
			for _, f := range dueOn {
				gotOn = append(gotOn, f.Title)
			}
			wantOn := []string{"dst-start", "dst-late"}
			if !slices.Equal(gotOn, wantOn) {
				t.Fatalf("on DST day due = %v, want %v", gotOn, wantOn)
			}
		})
	}
}

func (r *Runner) Claim(session, asked, turn string, cut bool) (*modapi.BriefRun, bool) {
	run, _, claimed := r.ClaimMirror(session, asked, turn, cut)
	return run, claimed
}

func (r *Runner) Push(session, lang string, report bool) string {
	text, _, _ := r.ClaimPush(session, lang, report)
	return text
}

func TestDirectionIDsKeepMainAndFirstOccurrence(t *testing.T) {
	ids, index := DirectionIDs("main", []string{"z", "", "main", "a", "z"})
	if !slices.Equal(ids, []string{"main", "z", "a"}) || !maps.Equal(index, map[string]int{"main": 0, "z": 1, "a": 2}) {
		t.Fatalf("direction order %q, index %v", ids, index)
	}
	ids, index = DirectionIDs("", []string{"lead"})
	if !slices.Equal(ids, []string{"lead"}) || !maps.Equal(index, map[string]int{"lead": 0}) {
		t.Fatalf("unexpected owner without a main chat: %q, %v", ids, index)
	}
}

func TestDisabledRoutinesSortByDirectionThenID(t *testing.T) {
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	rows := []modapi.BriefDisabledRoutine{
		{Direction: "Beta", ID: "a", Title: "Daily"},
		{Direction: "Alpha", ID: "c", Title: "Patrol", DisabledAt: &at},
		{Direction: "Alpha", ID: "b", Title: "Report"},
	}
	FormatDisabledRoutines("en", rows, func(since time.Time) string {
		if !since.Equal(at) {
			t.Fatalf("unexpected disable time %v", since)
		}
		return "2 hours"
	})
	if rows[0].ID != "b" || rows[1].ID != "c" || rows[2].ID != "a" ||
		!strings.Contains(rows[1].Line, "2 hours") || strings.Contains(rows[0].Line, "2 hours") {
		t.Fatalf("disabled routines lost their order or disable time: %+v", rows)
	}
}

func TestFeedRowsKeepChatAndAcceptanceTargetsSeparate(t *testing.T) {
	asked := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	row := modapi.BriefBoardRow{ID: "task", Summary: "Summary", Machine: "machine", Session: "chat", Asked: asked}
	f := &modapi.BriefSnapshot{
		Waiting: []modapi.BriefBoardRow{row}, Later: []modapi.BriefBoardRow{row},
		Accept: []modapi.BriefBoardRow{row}, Changed: map[string]string{"task": "Current title"},
	}
	r := Runner{todos: &fakeTodos{
		titles:    map[string]string{"task": "Current title"},
		followups: []modapi.BriefPRFollowup{{TodoID: "task"}, {TodoID: "unknown"}, {TodoID: "task", Title: "Recorded"}},
	}}
	body := r.Body(f, "Brief")
	for _, chat := range []modapi.BriefBodyRow{body.Waiting[0], body.Later[0]} {
		if chat.MachineID != row.Machine || chat.SessionID != row.Session || !chat.AskedAt.IsZero() {
			t.Fatalf("chat row lost its target or inherited an acceptance round: %+v", chat)
		}
	}
	a := body.Accept[0]
	if a.MachineID != "" || a.SessionID != "" || !a.AskedAt.Equal(asked) || a.Title != "Current title" || a.Detail != "" {
		t.Fatalf("acceptance row: %+v", a)
	}
	if p := body.PRFollowups; len(p) != 3 || p[0].Title != a.Title || p[1].Title != "unknown" || p[2].Title != "Recorded" {
		t.Fatalf("follow-up titles: %+v", p)
	}
}
