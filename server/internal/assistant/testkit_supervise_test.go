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

	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs/briefstest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Test helpers of the supervise tests that tests in other files also use. A testkit_*_test.go file holds helpers only (no Test, Benchmark, Fuzz or Example functions) and carries no shard build tag, so every shard build of this package compiles it.
// updatedCards keeps the cards the bot redraws.
func updatedCards(f *fakeHub) func() []string {
	var mu sync.Mutex
	var cards []string
	f.answerApp(AppFeishu, FeishuUpdateCard, func(p json.RawMessage) (any, error) {
		var m struct {
			Card string `json:"card"`
		}
		_ = json.Unmarshal(p, &m)
		mu.Lock()
		cards = append(cards, m.Card)
		mu.Unlock()
		return map[string]any{}, nil
	})
	return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), cards...) }
}

type conclusionFailStore struct {
	Store
	unavailable atomic.Bool
}

func (s *conclusionFailStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == acceptancetest.Key && (s.unavailable.Load() || ctx.Err() != nil) {
		return errors.New("synthetic acceptance store unavailable")
	}
	return s.Store.PutSetting(ctx, key, value)
}

// closeAndReopen is a to-do the hub's judge closed and the owner (or a change asked for) reopened.
func closeAndReopen(t *testing.T, s *Service, id string) {
	t.Helper()
	ctx := context.Background()
	if ok, err := s.autoDoneTodo(ctx, id, "做完了", time.Now().Add(-time.Minute)); err != nil || !ok {
		t.Fatalf("auto done: %v %v", ok, err)
	}
	requireSupervisionOK(t, s.reopenTodo(ctx, id))
	failSupervisionIf(t, onlyTodo(s).ReopenedAt == nil, "not reopened")
}

const deployedReply = "已合入 https://github.com/o/r/pull/9 并已部署到 n37。打开 https://hub.example.com/settings?tab=feishu 能看到新开关"

// These acceptance fixtures start with a recorded task PR. The deploy checker tests exercise the node proof separately.
func turnWithRecordedDeployment(t *testing.T, s *Service, f *fakeHub) {
	t.Helper()
	if s.deploy.forge == nil {
		s.deploy.forge = &fakeForge{merged: true, sha: mergeSHA}
	}
	if todo, ok := s.openTodoOfAgent("box", "s1"); ok && todo.PRURL == "" {
		s.setTaskStage(t.Context(), todo.ID, "", "https://github.com/o/r/pull/9")
	}
	agentTurn(s, f, proto.StatusDone, deployedReply, 0)
}

// acceptService is reportService with the small model answering the "Please verify" lines, the cards' updates and notes kept.
func acceptService(t *testing.T, stores ...Store) (*Service, *fakeHub, func() []string) {
	t.Helper()
	s, f, posts := reportService(t, true, stores...)
	s.ownerVerifiesAll = true // these tests cover the owner's "Please verify" (a big feature's; ownerVerifies)
	f.judge = `{"changed":"飞书机器人多了任务进展开关","link":"https://hub.example.com/settings?tab=feishu","how":"打开设置 › 飞书机器人，应看到「任务进展发到飞书」"}`
	f.answerApp(AppFeishu, FeishuUpdateCard, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	f.answerApp(AppFeishu, FeishuText, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	return s, f, posts
}

// askOf is a copy of task id's round, nil while there is none. A claim still going out reads as a round asked at no time.
func askOf(s *Service, id string) *acceptance.Ask {
	a, ok := s.accept.Ask(id)
	if !ok && !s.accept.Concerns(context.Background(), id, time.Now(), acceptance.Task{}) {
		return nil
	}
	a.EvidenceDetail = stripFixtureBrief(a.EvidenceDetail)
	return &a
}

// rereadAsks has s read the acceptance book from its store again, as after a restart.
func rereadAsks(s *Service) {
	s.waitSpaceBackfillScan() // it publishes, and so reads the book
	s.accept = newAcceptance(s)
}

const fixturePriorDecision, fixtureNewContext = "none in fixture", "new fixture context"

// stripFixtureBrief removes the standard fixture brief from records older assertions compare exactly.
func stripFixtureBrief(s string) string {
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
		s = strings.ReplaceAll(s, "\n\n"+decisionbrief.ContextText(l, fixturePriorDecision, fixtureNewContext), "")
	}
	return s
}
func acceptCardOf(posts []string) string {
	for _, p := range posts {
		if strings.Contains(p, "请验收") {
			return p
		}
	}
	return ""
}
func countAcceptCards(posts []string) (n int) {
	for _, p := range posts {
		if strings.Contains(p, "请验收") {
			n++
		}
	}
	return n
}

// waitAcceptCard waits for the final ask (MessageID stored only after botPost), so ask reads do not race it under -race.
func waitAcceptCard(t *testing.T, s *Service, id string, posts func() []string) {
	t.Helper()
	waitFor(t, "the 请验收 card", func() bool { a := askOf(s, id); return a != nil && a.MessageID != "" && acceptCardOf(posts()) != "" })
}
func acceptedForUserCheck(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	return acceptedForUserCheckOn(t, nil)
}
func acceptedForUserCheckOn(t *testing.T, store Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f, todo, _, _ := conclusionServiceOn(t, store, false)
	waitsForReview(t, s, f, todo.ID, "The layout is ready to inspect.")
	f.judge = `{"changed":"The layout is updated","link":"","how":"Inspect the task page"}`
	receipt := reviewTask(t, s, todo.ID, map[string]any{
		"verdict": "accepted", "user_check": true, "note": "Ready for the owner's check",
		"checks": completeReviewChecks(todoNow(s, todo.ID)),
	})
	failSupervisionIf(t, !strings.Contains(receipt, "main conversation's Pending acceptance filter") || strings.Contains(receipt, "verification under Needs you"), "verification receipt must name its actual entry: %s", receipt)
	return s, f, todoNow(s, todo.ID)
}
func runJSON(t *testing.T, s *Service, self, name string, args map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	return s.runTool(context.Background(), "server", self, name, raw)
}

// conclusionService is newSupervisedService with the Lark bot on (task reports on with the execution steps, the card as before #3218, and only_conclusions as given): the cards it posts and the notes it writes are kept.
func conclusionService(t *testing.T, onlyConclusions bool) (s *Service, f *fakeHub, todo Todo, posts, notes func() []string) {
	t.Helper()
	return conclusionServiceOn(t, nil, onlyConclusions)
}

// conclusionServiceOn is conclusionService with st as its database (nil: none).
func conclusionServiceOn(t *testing.T, st Store, onlyConclusions bool) (s *Service, f *fakeHub, todo Todo, posts, notes func() []string) {
	t.Helper()
	return conclusionServiceWithHub(t, st, onlyConclusions, nil)
}

// conclusionServiceWithHub is conclusionServiceOn with wrap installing a Hub wrapper around f before New starts any background work.
func conclusionServiceWithHub(t *testing.T, st Store, onlyConclusions bool, wrap func(*fakeHub) Hub) (s *Service, f *fakeHub, todo Todo, posts, notes func() []string) {
	t.Helper()
	f = newFakeHub()
	f.sessions["box"] = nil
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	var opts Options
	if wrap != nil {
		opts.Hub = wrap(f)
	}
	s, todo = newSupervisedServiceOnHub(t, f, st, opts)
	s.reports.mu.Lock()
	s.reports.delay = testReportDelay
	s.reports.mu.Unlock()
	var mu sync.Mutex
	var cards, said []string
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_me", PublicURL: "https://hub.example.com",
			Features: FeishuFeatures{Main: true, Cards: true, Reports: true, ReportSteps: true, OnlyConclusions: onlyConclusions}}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m struct {
			Card string `json:"card"`
		}
		_ = json.Unmarshal(p, &m)
		mu.Lock()
		cards = append(cards, m.Card)
		mu.Unlock()
		return map[string]any{"message_id": "om_c"}, nil
	})
	f.answerApp(AppFeishu, FeishuUpdateCard, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	f.answerApp(AppFeishu, FeishuText, func(p json.RawMessage) (any, error) {
		var m map[string]string
		_ = json.Unmarshal(p, &m)
		mu.Lock()
		said = append(said, m["text"])
		mu.Unlock()
		return map[string]any{}, nil
	})
	keep := func(list *[]string) func() []string {
		return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), *list...) }
	}
	return s, f, todo, keep(&cards), keep(&said)
}

// reviewTask runs task_review on todo from the main conversation and returns what it answers.
func reviewTask(t *testing.T, s *Service, todo string, args map[string]any) string {
	t.Helper()
	args["todo_id"] = todo
	if args["verdict"] == reviewAccepted {
		if _, supplied := args["checks"]; !supplied {
			args["checks"] = completeReviewChecks(todoNow(s, todo))
		}
	}
	asDecision(args)
	raw, _ := json.Marshal(args)
	res, err := s.runTool(context.Background(), "server", "conv1", "task_review", raw)
	failSupervisionIf(t, err != nil, "task_review %v: %v", args, err)
	return res
}

// asDecision fills what a needs_user review must carry where another test left it out; supplied values stay. A review without reason or recommend is still refused.
func asDecision(args map[string]any) {
	if args["verdict"] != "needs_user" {
		return
	}
	if _, ok := args["why_owner"]; !ok {
		args["why_owner"] = whyIrreversible
		if rev, _ := args["reversible"].(bool); rev {
			args["why_owner"] = whyPriority
		}
	}
	if _, ok := args["options"]; !ok {
		if rec, _ := args["recommend"].(string); rec != "" {
			args["options"] = []map[string]string{{"label": rec, "leads_to": "照推荐的做"}, {"label": "先不动", "leads_to": "任务停在这里"}}
		}
	}
	if _, ok := args["cost_of_waiting"]; !ok {
		args["cost_of_waiting"] = "任务停着等你"
	}
	for key, value := range map[string]string{"prior_decision": fixturePriorDecision, "new_context": fixtureNewContext} {
		if _, ok := args[key]; !ok {
			args[key] = value
		}
	}
}

// waitsForReview has the task's agent finish a turn with reply until the judge's "done" puts the task up for review.
func waitsForReview(t *testing.T, s *Service, f *fakeHub, todo, reply string) {
	t.Helper()
	f.judge = `{"verdict":"done","reason":"调研有结论了"}`
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, reply, 0)
	waitFor(t, "the review", func() bool { return todoNow(s, todo).Supervision.State == reviewPending })
}
func cardsWith(posts []string, want string) (out []string) {
	for _, p := range posts {
		if strings.Contains(p, want) {
			out = append(out, p)
		}
	}
	return out
}

// judgeConcluded closes supervised todo, a big feature (high priority, #3205), as the done judge does (judgeClose) with a cannot conclusion, which still waits for the owner's "OK": a big feature is the owner's to look at (#3356).
func judgeConcluded(t *testing.T, s *Service, todo string) {
	t.Helper()
	ctx := context.Background()
	s.todos.mu.Lock()
	s.todos.todos[todo].Priority = "high"
	s.todos.mu.Unlock()
	requireSupervisionOK(t, supervisionChangeError(s.updateSupervision(ctx, todo, func(v *Supervision) bool {
		v.State = reviewAccepted
		v.Reviews = append(v.Reviews, TaskReview{At: time.Now().UTC(), Verdict: reviewAccepted, By: reviewerJudge})
		return true
	})))
	if ok, err := s.reviewDoneTodo(ctx, todo, "判官核对通过", true); err != nil || !ok {
		t.Fatalf("close: %v %v", ok, err)
	}
	cur := todoNow(s, todo)
	s.askConclusion(ctx, cur, conclusionInput{Outcome: acceptance.OutcomeCannot, Reason: "对方接口不对外开放", Link: "https://docs.example.com/api",
		Verified: supervisorVerified(cur)})
}
func completeReviewChecks(todo Todo) []ReviewCheck {
	if todo.Supervision == nil {
		return nil
	}
	checks := make([]ReviewCheck, 0, len(todo.Supervision.DoneWhen))
	for _, criterion := range todo.Supervision.DoneWhen {
		checks = append(checks, ReviewCheck{Criterion: criterion, Met: true, Evidence: "verified: " + criterion})
	}
	return checks
}

// cannedJSON is a jsonModel that answers every call with the same JSON (or error) and keeps what it was asked.
type cannedJSON struct {
	answer       string
	err          error
	calls        int
	system, user string
}

func (m *cannedJSON) JSON(_ context.Context, system, user string, out any) error {
	m.calls++
	m.system, m.user = system, user
	if m.err != nil {
		return m.err
	}
	return json.Unmarshal([]byte(m.answer), out)
}

func doneReply(text string) taskDoneReply {
	return taskDoneReply{TaskDoneReply: prompts.TaskDoneReply{Machine: "desk", Ask: "Fix the login retry", Text: text}}
}

func findingTask(t *testing.T, st Store) (*Service, Todo) {
	t.Helper()
	s, _, todo := findingTaskWithHub(t, st)
	return s, todo
}

func findingTaskWithHub(t *testing.T, st Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	return findingTaskWithOpts(t, st, Options{})
}

func findingTaskWithOpts(t *testing.T, st Store, opts Options) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceWithOpts(t, st, shortSuperviseTimings, opts)
	holdDigest(s)
	raw := json.RawMessage(`{"tasks":[{"title":"Investigate request problems","prompt":"Find and classify each error.","goal":"A list of findings","machine":"box","cwd":"/code/app","readonly":true,"multi_issue_report":true}]}`)
	planAndStart(t, s, "conv1", raw)
	waitFor(t, "investigation Agent linked", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	failSupervisionIf(t, todo.Supervision == nil || todo.Supervision.Investigation == nil || todo.Supervision.Investigation.Version != 0, "explicit plan did not opt in: %+v", todo.Supervision)
	return s, f, todo
}

func reportFindings(t *testing.T, s *Service, todo Todo, findings []investigationFinding) *investigationFindings {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"kind": "done", "text": "Investigation report is ready.", "findings": findings})
	requireSupervisionOK(t, err)
	worker := todo.Agents[0]
	requireSupervisionOK(t, supervisionEditError(s.reportToSupervisor(context.Background(), worker.MachineID, worker.SessionID, raw, time.Now())))
	return todoNow(s, todo.ID).Supervision.Investigation
}

func confirmTestFindings(s *Service, id string, version uint64, dispositions ...findingDisposition) (string, error) {
	return reviewErr(s, id, map[string]any{
		"verdict": reviewFindings, "findings_review": findingReview{Version: version, Dispositions: dispositions},
	})
}

var (
	investigateLogs = investigationFinding{ID: "logs", Summary: "Missing detailed log", Next: "Diagnose the missing log", Source: "report#logs"}
)

func (e *todoEventEnv) reports(at time.Time, stuckToo bool) []assistantwire.LeaderReportEvent {
	e.t.Helper()
	e.s.leaderReportsSync(context.Background(), at, stuckToo)
	var out []assistantwire.LeaderReportEvent
	for _, ev := range e.told() {
		if ev.name != assistantwire.EventLeaderReport {
			continue
		}
		var r assistantwire.LeaderReportEvent
		requireSupervisionOK(e.t, json.Unmarshal(ev.raw, &r))
		out = append(out, r)
	}
	return out
}

// leaderTask is a task of leader lead, created now.
func (e *todoEventEnv) leaderTask(title, lead string) string {
	e.t.Helper()
	id := e.create(title).ID
	e.s.superviseTodo(context.Background(), id, lead, []string{"it works"}, 0)
	return id
}

// worked gives todo id an agent that worked on it and was let go: it has started, so it can be stuck (taskStuck).
func (e *todoEventEnv) worked(id string) {
	e.t.Helper()
	gone := time.Now().UTC().Add(-time.Hour)
	e.s.todos.mu.Lock()
	t := e.s.todos.todos[id]
	t.Agents = append(t.Agents, TodoAgent{MachineID: "mac", SessionID: "s-worked", Cwd: "/home/owner/work", LinkedAt: gone.Add(-time.Hour), ReleasedAt: &gone})
	e.s.todos.mu.Unlock()
}

func (e *todoEventEnv) review(id, verdict, note string) {
	e.t.Helper()
	_, _, err := e.s.updateSupervision(context.Background(), id, func(v *Supervision) bool {
		v.State = verdict
		v.Reviews = append(v.Reviews, TaskReview{At: time.Now().UTC(), Verdict: verdict, Note: note})
		return true
	})
	requireSupervisionOK(e.t, err)
}

// ownerSend is what the hub does with the owner's message to conversation id: UserSpoke, then SendParams.
func ownerSend(t *testing.T, s *Service, id, text string) map[string]any {
	t.Helper()
	ctx := context.Background()
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: id})
	params, err := s.SendParams(ctx, SendParams{MachineID: "server", SessionID: id, Params: map[string]any{"text": text}})
	requireSupervisionOK(t, err)
	return params
}

// reportingWithTask is a reporting conversation lark1 (working) whose task's agent s1 on box is working.
func reportingWithTask(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := newQuietService(t)
	ctx := context.Background()
	f.known["lark1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lark1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	s.markReporter(ctx, "server", "lark1")
	planAndStart(t, s, "lark1", planArgs(true))
	waitFor(t, "the link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	agentTurn(s, f, proto.StatusWorking, "", 0)
	return s, f
}

// interrupted are the sessions session.interrupt was called for, as machine/session.
func (f *fakeHub) interrupted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.Method != "session.interrupt" {
			continue
		}
		var a struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(c.Params, &a)
		out = append(out, c.Device+"/"+a.SessionID)
	}
	return out
}

func (f *fakeHub) sentTo(id string) int { return len(assistantSendsTo(f, id)) }

// waitReportQueue waits for the scheduled report send to finish, including batches that produce no card.
func waitReportQueue(t *testing.T, s *Service) {
	t.Helper()
	waitFor(t, "the report queue", func() bool {
		s.reports.sending.Lock()
		defer s.reports.sending.Unlock()
		s.reports.mu.Lock()
		defer s.reports.mu.Unlock()
		return !s.reports.timer.Armed() && len(s.reports.pending) == 0
	})
}

// testReportDelay is the tests' reportDelay: short, set on each service (never the shared constant).
const testReportDelay = 50 * time.Millisecond

// reportService is a task service whose Feishu bot is paired, with reports on (or off) and the execution steps on (the card as it was before #3218), recording the posts.
func reportService(t *testing.T, on bool, stores ...Store) (*Service, *fakeHub, func() []string) {
	t.Helper()
	return reportServiceWith(t, FeishuFeatures{Main: true, Cards: true, Reports: on, ReportSteps: true}, stores...)
}

// reportServiceWith is reportService with the bot's switches as given.
func reportServiceWith(t *testing.T, feats FeishuFeatures, stores ...Store) (*Service, *fakeHub, func() []string) {
	t.Helper()
	var st Store
	if len(stores) > 0 {
		st = stores[0]
	}
	s, f := newTaskServiceOn(t, st)
	s.reports.mu.Lock()
	s.reports.delay = testReportDelay
	s.reports.mu.Unlock()
	var mu sync.Mutex
	var posts []string
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_me", PublicURL: "https://hub.example.com",
			Features: feats}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m struct {
			Card string `json:"card"`
		}
		_ = json.Unmarshal(p, &m)
		mu.Lock()
		posts = append(posts, m.Card)
		mu.Unlock()
		return map[string]any{"message_id": "om_r"}, nil
	})
	return s, f, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), posts...)
	}
}

// selfCheckTestStore implements confirmationStore, northStarStore, modelUsageStore, and selfCheckSentAsUserArchiveStore in memory for deterministic self-check unit tests without requiring Postgres.
type selfCheckTestStore struct {
	*memStore
	confirmCounts  []db.ConfirmationCount
	confirmErr     error
	nsCards        []db.NorthStarCard
	nsErr          error
	modelUsage     map[string]db.ModelUsage
	sentAsUser     []db.SentAsUser
	cardSettingErr error
	putSettingsErr error // what PutSettings answers (nil: memStore's)
}

func (s *selfCheckTestStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	if s.cardSettingErr != nil && (key == cardLedgerKey || key == cardLedgerToldKey) {
		return false, s.cardSettingErr
	}
	return s.memStore.Setting(ctx, key, dst)
}

func (s *selfCheckTestStore) PutSettings(ctx context.Context, values map[string]any) error {
	if s.putSettingsErr != nil {
		return s.putSettingsErr
	}
	return s.memStore.PutSettings(ctx, values)
}

func (s *selfCheckTestStore) MarkConfirmationNotified(context.Context, string, time.Time, time.Time, string) error {
	return nil
}

func (s *selfCheckTestStore) MarkConfirmationAutoAuthorized(context.Context, string, time.Time, time.Time, string, string) error {
	return nil
}

func (s *selfCheckTestStore) ConfirmationCounts(context.Context, time.Time, time.Time) ([]db.ConfirmationCount, error) {
	if s.confirmErr != nil {
		return nil, s.confirmErr
	}
	return s.confirmCounts, nil
}

func (s *selfCheckTestStore) NorthStarCards(_ context.Context, since, until time.Time) ([]db.NorthStarCard, error) {
	if s.nsErr != nil {
		return nil, s.nsErr
	}
	// Mimic Postgres inclusive <= $2 filter on user_notified_at / auto_authorized_at so half-open tests verify the -1µs clamp.
	var out []db.NorthStarCard
	in := func(t *time.Time) bool { return t != nil && !t.Before(since) && !t.After(until) }
	for _, c := range s.nsCards {
		if in(c.UserNotifiedAt) || in(c.AutoAuthorizedAt) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *selfCheckTestStore) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return nil, nil
}

func (s *selfCheckTestStore) AddModelCall(context.Context, time.Time, db.ModelCall) error { return nil }

func (s *selfCheckTestStore) ModelUsageByPurpose(context.Context, time.Time, int) (map[string]db.ModelUsage, error) {
	return s.modelUsage, nil
}

func (s *selfCheckTestStore) SentAsUsersForArchive(_ context.Context, connector string, since, until time.Time) ([]db.SentAsUser, error) {
	var out []db.SentAsUser
	for _, row := range s.sentAsUser {
		if (connector == "" || row.Connector == connector) && !row.At.Before(since) && row.At.Before(until) {
			out = append(out, row)
		}
	}
	return out, nil
}

func saveDispatchAuthorizations(t *testing.T, database *db.DB, grants ...StandingAuthorization) {
	t.Helper()
	requireSupervisionOK(t, database.PutSetting(t.Context(), standingAuthorizationsKey,
		StandingAuthorizations{Revision: 1, Authorizations: grants}))
}

func routeStandingGrant() StandingAuthorization {
	return StandingAuthorization{ID: "sa_route", MachineID: "mac", Directory: "/code/app", Actions: []string{"merge"},
		Conditions: []string{}, Quote: "Merge changes in this repository without asking again.", Source: "Main conversation", GrantedAt: time.Now().UTC(), Reversible: true}
}

func standingRegistryGrant() StandingAuthorization {
	return StandingAuthorization{MachineID: "box", Directory: "/code/example", Actions: []string{"merge"}, Conditions: []string{"ci_green", "no_conflicts"}, Quote: "Merge the example project when checks pass and there are no conflicts.", Source: "main conversation, user message", Reversible: true}
}

func standingJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	requireSupervisionOK(t, err)
	return raw
}

func startCount(f *fakeHub) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.starts)
}

// assignSupervisor makes conversation to the task's explicitly assigned supervisor, apart from the main one.
func assignSupervisor(t *testing.T, s *Service, id, to string) {
	t.Helper()
	requireSupervisionOK(t, supervisionChangeError(s.updateSupervision(context.Background(), id, func(v *Supervision) bool {
		v.Supervisor, v.SupervisorSource = to, "explicit"
		return true
	})))
}

func stuckLedgerTask(now time.Time) Todo {
	return Todo{ID: "todo_sample", Title: "sample", CreatedAt: now.Add(-3 * time.Hour),
		Supervision: &Supervision{Supervisor: "conv1", UpdatedAt: now.Add(-3 * time.Hour)}}
}

func stoppedFixture(now time.Time) (Todo, []proto.Session) {
	at := now.Add(-superviseAllStoppedAfter)
	t := Todo{ID: "task", Title: "Example task", Supervision: &Supervision{Supervisor: "supervisor", ExpectMinutes: 1440}}
	var sessions []proto.Session
	for _, id := range []string{"first", "second"} {
		t.Agents = append(t.Agents, TodoAgent{MachineID: "box", SessionID: id})
		sessions = append(sessions, proto.Session{MachineID: "box", SessionID: id, State: proto.StateUnread,
			Status: proto.StatusDone, StateSince: at, UpdatedAt: at, LastText: "Waiting for the other agent",
			Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitAgent, Wait: "the other agent's review", TurnAt: at}})
	}
	return t, sessions
}

// reviewNode is the fake node's side of a review: the change git.review reports, the copy worktree.snapshot makes, and what the manager asked of it.
type reviewNode struct {
	change     proto.GitReview
	snapshots  []map[string]any  // worktree.snapshot params
	onSnapshot func()            // optional failure injection after the copy exists
	closed     []string          // session.close ids
	stopped    []string          // session.stop ids
	stopErr    error             // refuse session.stop until cleared
	removed    []map[string]any  // worktree.remove params
	reads      map[string]string // session id → text its items carry
}

const reviewCopy = "/wt/app/review-fix-login"

const reviewWork = "/wt/app/fix-login"

// withReviewNode answers f's node calls for a review as n says. f.mu is held while an answer runs.
func withReviewNode(f *fakeHub, n *reviewNode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nodes == nil {
		f.nodes = map[string]nodeAnswer{}
	}
	f.nodes["git.review"] = func(_ string, _ json.RawMessage) (any, error) { return n.change, nil }
	f.nodes["worktree.snapshot"] = func(_ string, raw json.RawMessage) (any, error) {
		var a map[string]any
		_ = json.Unmarshal(raw, &a)
		n.snapshots = append(n.snapshots, a)
		if n.onSnapshot != nil {
			n.onSnapshot()
		}
		cwd, _ := a["cwd"].(string)
		return proto.WorktreeSnapshot{Path: reviewCopy, Root: cwd, Head: "abc123"}, nil
	}
	f.nodes["session.close"] = func(_ string, raw json.RawMessage) (any, error) {
		var a struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &a)
		n.closed = append(n.closed, a.SessionID)
		return map[string]any{"ok": true}, nil
	}
	f.nodes[deviceSessionStop] = func(_ string, raw json.RawMessage) (any, error) {
		var a struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &a)
		n.stopped = append(n.stopped, a.SessionID)
		if n.stopErr != nil {
			return nil, n.stopErr
		}
		return map[string]any{"ok": true}, nil
	}
	f.nodes["worktree.remove"] = func(_ string, raw json.RawMessage) (any, error) {
		var a map[string]any
		_ = json.Unmarshal(raw, &a)
		n.removed = append(n.removed, a)
		return proto.WorktreeRemoved{Removed: true}, nil
	}
	f.nodes[DeviceSessionItems] = func(_ string, raw json.RawMessage) (any, error) {
		var a struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &a)
		if text, ok := n.reads[a.SessionID]; ok {
			return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: text}}}, nil
		}
		return map[string]any{"items": f.items}, nil
	}
}

func (n *reviewNode) answer(f *fakeHub, sid, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n.reads == nil {
		n.reads = map[string]string{}
	}
	n.reads[sid] = text
}

func (n *reviewNode) cleaned(f *fakeHub) ([]string, []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(n.closed), slices.Clone(n.removed)
}

func (n *reviewNode) stoppedOf(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(n.stopped)
}

func reviewChangeOf() proto.GitReview {
	return proto.GitReview{Root: "/code/app", Scope: proto.ReviewBranch, Base: proto.GitReviewBase{Short: "0a1b2c3", Subject: "init"},
		Files: []proto.GitReviewFile{{Path: "login/view.swift", Status: "modified", Added: 1, Deleted: 1,
			Hunks: []proto.GitHunk{{OldStart: 10, NewStart: 10, Lines: []string{" let w = width", "-if landscape { crash() }", "+if landscape { layout() }"}}}}}}
}

// reviewConfigured turns the review on for s, with its own launcher and model.
func reviewConfigured(f *fakeHub) {
	f.mu.Lock()
	f.hello.Agents.Review = assistantwire.ReviewConfig{Launcher: "claude-review", Model: "review-model"}
	if f.hello.Models.Launchers == nil {
		f.hello.Models.Launchers = map[string][]ConfiguredLauncher{}
	}
	if !slices.ContainsFunc(f.hello.Models.Launchers["box"], func(l ConfiguredLauncher) bool { return l.Name == "claude-review" }) {
		f.hello.Models.Launchers["box"] = append(f.hello.Models.Launchers["box"], ConfiguredLauncher{Launcher: proto.Launcher{Name: "claude-review", Agent: "claude"}, AgentType: "claude"})
	}
	f.mu.Unlock()
}

// startsOf are the session.start params f got.
func startsOf(f *fakeHub) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.starts)
}

func autoReviewOf(s *Service, id string) AutoReview {
	if a := todoNow(s, id).Supervision.AutoReview; a != nil {
		return *a
	}
	return AutoReview{}
}

func autoReviewTask(t *testing.T, store Store) (*Service, *fakeHub, Todo, *reviewNode) {
	t.Helper()
	s, f, todo := newSupervisedServiceOn(t, store)
	editReviewPlan(t, s, todo, func(task *PlanTask) {
		task.Cwd, task.Readonly = reviewWork, false
		task.Workspace = &TaskWorkspace{Mode: workspaceNew}
		task.WorkspaceResolved = &TaskWorkspaceResolved{Machine: "box", Path: reviewWork, Created: true}
	})
	setReviewWorkMode(t, s, todo, assistantwire.WorkModeExecute)
	reviewConfigured(f)
	n := &reviewNode{change: reviewChangeOf()}
	n.change.Root = reviewWork
	withReviewNode(f, n)
	withReviewWorktreeStatus(f)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	return s, f, todo, n
}

func withReviewWorktreeStatus(f *fakeHub) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes["worktree.status"] = func(_ string, raw json.RawMessage) (any, error) {
		var in struct{ Cwd string }
		_ = json.Unmarshal(raw, &in)
		if strings.HasPrefix(in.Cwd, "/wt/app/") {
			return proto.WorktreeStatus{Path: in.Cwd, Worktree: true, Root: "/code/app"}, nil
		}
		return proto.WorktreeStatus{Path: in.Cwd}, nil
	}
}

func editReviewPlan(t *testing.T, s *Service, todo Todo, change func(*PlanTask)) {
	t.Helper()
	requireSupervisionOK(t, s.patchPlanTask(t.Context(), todo.PlanID, 0, change))
}

func setReviewWorkMode(t *testing.T, s *Service, todo Todo, mode assistantwire.WorkMode) {
	t.Helper()
	if b, ok := s.tbriefs.OfTodo(s, todo.ID); ok && b.WorkModeNow == mode {
		return
	}
	if _, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
		"todo_id": todo.ID, "change": "Update the work contract", "why": "The owner confirmed the scope", "work_mode": mode,
	}); err != nil {
		t.Fatal(err)
	}
}

func reviewWorker(status string) proto.Session {
	return proto.Session{SessionID: "s1", MachineID: "box", Cwd: reviewWork, WorkspaceCwd: reviewWork,
		RepoRoot: "/code/app", Worktree: reviewWork, Agent: "claude", Status: status, UpdatedAt: time.Now()}
}

func reviewWorkerTurn(s *Service, f *fakeHub, status, text string) {
	worker := reviewWorker(status)
	worker.LastText = text
	f.setSessions("box", worker)
	if status == proto.StatusWorking {
		s.taskWorking(context.Background(), "box", "s1", startRow{})
	} else {
		s.taskTurnEnded(context.Background(), "box", "s1")
	}
}

// newBackgroundService permits legacy background review. Independent review still needs an explicit opt-in.
func newBackgroundService(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	return newBackgroundServiceOn(t, nil)
}

func newBackgroundServiceOn(t *testing.T, st Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f, todo := newSupervisedServiceOn(t, st)
	s.noBackground = false
	f.mu.Lock()
	f.made = 100
	f.mu.Unlock()
	return s, f, todo
}

// tellLegacyBackground delivers a real pre-#5732 signal to an existing background conversation, granting its closeout permission for that task. Tests of legacy model, decision and review behavior use this rather than bypassing the gate.
func tellLegacyBackground(t *testing.T, s *Service, f *fakeHub, todoID, background string) {
	t.Helper()
	s.signal(superviseSignal{Todo: todoID, Kind: sigInterrupted, Key: "legacy-notice", To: background, At: time.Now()})
	waitFor(t, "the legacy background notification", func() bool { return strings.Contains(strings.Join(f.noticesTo(background), "\n"), todoID) })
	// Visibility precedes deliverDigest's grant defer. Use the production read barrier before inspecting or restarting.
	failSupervisionIf(t, !s.legacyBackgroundNotice(context.Background(), background, todoID), "the visible legacy notice did not publish its closeout grant")
}

// conversationStarts are the assistant.send calls that started a conversation (no session id).
func conversationStarts(f *fakeHub) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.sends), func(a map[string]any) bool {
		id, _ := a["session_id"].(string)
		return id != ""
	})
}

// cardlessRuns holds, for each manager runCardlessManager started, what cancels its run context.
var cardlessRuns sync.Map

// runCardlessManager gives s a run context that stopCardlessManager cancels, as a manager's Run has. A digest timer reads the run context when it fires (sendDigest(s.runCtx())). Without one of its own, a timer that fired just before the stop read context.Background, waited for digestMu, and digested after the stop. The store's failure was cleared by then, so it spent the claim the next manager had to recover (#13631). Call it before the watch whose failure the restart recovers.
func runCardlessManager(t *testing.T, s *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s.running.Store(&ctx)
	cardlessRuns.Store(s, cancel)
	t.Cleanup(func() {
		cardlessRuns.Delete(s)
		cancel()
	})
}

// A restart ends the old manager before the failed store recovers. Its retry timer must not race the new manager and turn this process-crash fixture into two writers sharing one outbox.
func stopCardlessManager(s *Service) {
	if stop, ok := cardlessRuns.LoadAndDelete(s); ok {
		stop.(context.CancelFunc)() // what a timer that already fired read
	}
	stopSupervisionTimers(s)
}

// pendingCardlessSignal returns the queued card-less signal for id, failing the test if it is not there. quietDigest keeps the supervision digest from running in a test that reads what is pending and needs no message to go out. The card-less claim is immediate, so holdDigest does not keep it in, and a digest takes what it delivers out of the pending signals (#13877).
func quietDigest(s *Service) {
	setSuperviseTimings(s, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
}

// setSuperviseTimings changes s's supervision timings under the locks every reader of them holds, digestMu then b.mu in sendDigest's order, so a digest or timer reading them meanwhile does not race the write.
func setSuperviseTimings(s *Service, p superviseTimings) {
	b := &s.supervise
	b.digestMu.Lock()
	defer b.digestMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	s.superviseTimes = p
}

// logicalHistoryMemStore combines in-memory durable conversation history with an in-memory logical conversation store so tests can exercise switched logical conversations (e.g., Claude Code -> Antigravity) without Postgres.
type logicalHistoryMemStore struct {
	*memHistoryStore
	lmu        sync.Mutex
	logical    []db.LogicalConversation
	dispatched map[string]bool
	epochRace  func() error // runs first in each epoch check, AcquireConversationLease's too (nil: none)
	observe    func() error // what ObserveConversationRevision answers (nil: nil)
}

var (
	_ conversationHistoryStore = (*logicalHistoryMemStore)(nil)
	_ logicalConversationStore = (*logicalHistoryMemStore)(nil)
	_ logicalSegmentInputStore = (*logicalHistoryMemStore)(nil)
)

func newLogicalHistoryMemStore(conversations ...db.LogicalConversation) *logicalHistoryMemStore {
	return &logicalHistoryMemStore{
		memHistoryStore: newMemHistoryStore(), logical: conversations, dispatched: map[string]bool{},
	}
}

func (st *logicalHistoryMemStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	st.lmu.Lock()
	defer st.lmu.Unlock()
	out := make([]db.LogicalConversation, len(st.logical))
	for i, c := range st.logical {
		c.Segments = slices.Clone(c.Segments)
		out[i] = c
	}
	return out, nil
}

func (st *logicalHistoryMemStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	st.lmu.Lock()
	defer st.lmu.Unlock()
	for _, c := range st.logical {
		if c.MachineID == machine && c.SessionID == session {
			cp := c
			cp.Segments = slices.Clone(c.Segments)
			return &cp, nil
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				cp := c
				cp.Segments = slices.Clone(c.Segments)
				return &cp, nil
			}
		}
	}
	return nil, nil
}

func (st *logicalHistoryMemStore) CheckConversationEpoch(ctx context.Context, machine, session string, epoch int64) (*db.LogicalConversation, error) {
	if st.epochRace != nil {
		if err := st.epochRace(); err != nil {
			return nil, err
		}
	}
	c, err := st.LogicalConversation(ctx, machine, session)
	if err != nil {
		return nil, err
	}
	if c == nil || c.Epoch != epoch {
		return nil, db.ErrConversationEpoch
	}
	return c, nil
}

func (st *logicalHistoryMemStore) AcquireConversationLease(ctx context.Context, req db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	c, err := st.CheckConversationEpoch(ctx, req.Machine, req.Session, req.Epoch)
	if err != nil {
		return nil, nil, err
	}
	return memConversationLease(req), c, nil
}

func (st *logicalHistoryMemStore) RenewConversationLease(_ context.Context, l *db.ConversationLease, ttl time.Duration) (time.Time, error) {
	l.ExpiresAt = time.Now().Add(ttl)
	return l.ExpiresAt, nil
}

func (st *logicalHistoryMemStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}

// memConversationLease is the lease an in-memory store grants: nothing else contends for it.
func memConversationLease(req db.ConversationLeaseRequest) *db.ConversationLease {
	return &db.ConversationLease{ID: "mem-lease", Token: "mem-token", Machine: req.Machine, Session: req.Session, Epoch: req.Epoch, Kind: req.Kind, InputMsgID: req.InputMsgID, ExpiresAt: time.Now().Add(req.TTL)}
}

func (st *logicalHistoryMemStore) AdoptConversationAliases(context.Context, string, string, string, string, string, []string) error {
	return nil
}

func (st *logicalHistoryMemStore) BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error {
	return nil
}

func (st *logicalHistoryMemStore) PrepareConversationSegment(context.Context, string, string, string, logwire.Segment, db.SegmentRoute, int) error {
	return nil
}

func (st *logicalHistoryMemStore) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}

func (st *logicalHistoryMemStore) ResolveConversationSwitch(context.Context, string, string, string, string, string) error {
	return nil
}

func (st *logicalHistoryMemStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}

func (st *logicalHistoryMemStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}

func (st *logicalHistoryMemStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	if st.observe != nil {
		return st.observe()
	}
	return nil
}

func (st *logicalHistoryMemStore) ConversationSegmentClosed(context.Context, string) error {
	return nil
}

func (st *logicalHistoryMemStore) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}

func (st *logicalHistoryMemStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}

func (st *logicalHistoryMemStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}

func (st *logicalHistoryMemStore) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}

func (st *logicalHistoryMemStore) ConversationSegmentDispatched(_ context.Context, _, _, segID string) (bool, error) {
	st.lmu.Lock()
	defer st.lmu.Unlock()
	return st.dispatched[segID], nil
}

func (st *logicalHistoryMemStore) MarkConversationSegmentDispatched(_ context.Context, _, _, segID string) error {
	st.lmu.Lock()
	defer st.lmu.Unlock()
	st.dispatched[segID] = true
	return nil
}

// relayWriteWatch records each durable relay state so a test can stop at any write and check that the review survives.
type relayWriteWatch struct {
	Store
	writes []relayState
}

func (s *relayWriteWatch) PutSetting(ctx context.Context, key string, v any) error {
	if key == relayKey {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		var state relayState
		if err := json.Unmarshal(raw, &state); err != nil {
			return err
		}
		s.writes = append(s.writes, state)
	}
	return s.Store.PutSetting(ctx, key, v)
}

// setSuperviseTimingsForTest waits out an in-flight digest and stops its timer before changing timings. Every production read is under at least one of these locks; the tests must not write the configuration concurrently.
func setSuperviseTimingsForTest(s *Service, timings superviseTimings) {
	b := &s.supervise
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer, b.timerAt = nil, time.Time{}
	s.superviseTimes = timings
}

// endNotices are the task-end notices sent into conversation id.
func endNotices(f *fakeHub, id string) []string {
	var out []string
	for _, n := range f.noticesTo(id) {
		if strings.Contains(n, "这段对话派出去的任务") {
			out = append(out, n)
		}
	}
	return out
}

// settledDigests waits until nothing waits in s's gather and no digest is running, and checks that no digest left a key marked taken behind it.
func settledDigests(t *testing.T, s *Service) {
	t.Helper()
	b := &s.supervise
	waitFor(t, "the gather to empty", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return len(b.pending) == 0
	})
	// The digest that took the last signal holds digestMu until it is done.
	b.digestMu.Lock()
	defer b.digestMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	failSupervisionIf(t, len(b.taken) != 0, "still taken after every digest finished: %v", b.taken)
}

// reviewTestTask plans one supervised task from conv1 and waits for either its linked Agent or its failed start.
func reviewTestTask(t *testing.T, s *Service, f *fakeHub, over map[string]any, startErr error) Todo {
	t.Helper()
	known := map[string]bool{}
	for _, todo := range s.todosOf(context.Background(), "conv1") {
		known[todo.ID] = true
	}
	f.setFailStart(startErr)
	raw, err := json.Marshal(briefTask(over))
	requireSupervisionOK(t, err)
	planAndStart(t, s, "conv1", raw)
	var found Todo
	waitFor(t, "the planned task's start result", func() bool {
		for _, todo := range s.todosOf(context.Background(), "conv1") {
			if known[todo.ID] {
				continue
			}
			if startErr == nil && len(todo.Agents) == 1 {
				found = todo
				return true
			}
			// A failed start records the to-do's failure first and the plan task's error after it (#18538), so the
			// start result is whole only once the plan shows the error too.
			if startErr != nil && todo.StartError != "" && todo.DoneAt != nil {
				if p, i, err := s.currentPlanAssignment(context.Background(), todo); err == nil && p.Tasks[i].Error != "" {
					found = todo
					return true
				}
			}
		}
		return false
	})
	f.setFailStart(nil)
	return found
}

func failedStartReviewService(t *testing.T, withStore bool) (*Service, *fakeHub, Store) {

	t.Helper()
	var st Store
	if withStore {
		st = todoTestDB(t)
	}
	s, f := newQuietServiceOn(t, st)
	s.reports.mu.Lock()
	s.reports.delay = time.Hour
	s.reports.mu.Unlock()
	t.Cleanup(func() { s.reports.timer.Cancel() })
	return s, f, st
}

// Mutex waits are not durably blocking in testing/synctest. Observe the exact mutex in the goroutine stack instead of guessing when it has joined the queue; the address distinguishes restore's relay-lock wait from its later book wait.
func waitForSuperviseMutex(t *testing.T, method string, mu *sync.Mutex) {
	t.Helper()
	lock := fmt.Sprintf("lockSlow(%p)", mu)
	waitFor(t, method+" waiting for its test-held mutex", func() bool {
		for _, stack := range goroutineStacks() {
			if strings.Contains(stack, "[sync.Mutex.Lock]") && strings.Contains(stack, lock) &&
				strings.Contains(stack, "(*Service)."+method+"(") {
				return true
			}
		}
		return false
	})
}

const linkedPRURL = "https://github.com/example/repo/pull/12"

// agentTask is a supervised task of conv1 whose agent is the secretary sec00001 on box.
func agentTask(t *testing.T, s *Service, f *fakeHub) Todo {
	t.Helper()
	secretary(f)
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "sec00001",
		"text": "修登录崩溃", "task": map[string]any{"title": "修登录崩溃", "done_when": []string{"PR 合并"}}}); err != nil {
		t.Fatal(err)
	}
	return onlyTodo(s)
}

// closeTodo marks task id done, as an accepted review leaves it.
func closeTodo(t *testing.T, s *Service, id string) {
	t.Helper()
	now := time.Now()
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	s.todos.todos[id].DoneAt = &now
}

// continuesTask records that to-do next carries on to-do prev (task_brief_todos.continues).
func continuesTask(t testing.TB, s *Service, next, prev string) {
	t.Helper()
	briefstest.SeedLink(t, &s.tbriefs, s, next, "brief_x", prev)
}

// continuesService is a quiet service whose inbox saves to st, with the inbox signals on and the supervisor's message held back, so what waits can be read.
func continuesService(t *testing.T) (*Service, *inboxMemStore) {
	t.Helper()
	st := newInboxMemStore()
	s, _ := newQuietServiceOn(t, st)
	requireSupervisionOK(t, s.inboxReady(context.Background()))
	s.superviseTimes.gather = time.Hour
	turnInboxSignalsOn(t, s)
	return s, st
}

// heldItem is linkedItem kept in the inbox, as a pass finds it.
func heldItem(s *Service, todo string) *record.InboxItem {
	it := linkedItem(s, "lark:f1:12", todo, "12", "改好了，你再试试", 1)
	s.inbox.Hold()
	s.inbox.look().Items()[it.ID] = it
	s.inbox.Release()
	return it
}

func linkOf(s *Service, it *record.InboxItem) string {
	s.inbox.Hold()
	defer s.inbox.Release()
	return it.Agent.TodoID
}

// turnInboxSignalsOn turns assistant.inbox_signals on.
func turnInboxSignalsOn(t *testing.T, s *Service) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { on := true; v.InboxSignals = &on })
}

// supervisedTodo is a task of the main conversation conv1 under its supervision.
func supervisedTodo(t *testing.T, s *Service, title string) Todo {
	t.Helper()
	ctx := context.Background()
	todo, err := s.createTodo(ctx, title, "做"+title, "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, todo.ID, "conv1", []string{"PR 合并"}, 0)
	return todoNow(s, todo.ID)
}

// linkedItem is an Inbox item the judge linked to task todo, its newest batch of count messages just received (Last last) and taken by the twin's pass.
func linkedItem(s *Service, id, todo, last, preview string, count int) *record.InboxItem {
	b := &s.inbox
	b.Hold()
	defer b.Release()
	it := &record.InboxItem{ID: id, Source: "lark", Kind: KindDM, Title: "客户端发版群", Sender: "陈晓", UpdatedAt: time.Now(),
		Agent: &record.InboxAgent{State: record.AgentQueued, TodoID: todo}}
	receive(b, it, last, preview, count)
	return it
}

// receive puts a new batch of count messages into it, as a source's round does (noteReceived), and the twin's pass takes it (escalate: Of). Under b.mu.
func receive(b *inboxBook, it *record.InboxItem, last, preview string, count int) {
	prev := source.SeenOf(it)
	it.Last, it.Preview, it.Count, it.TriagedAt = last, preview, it.Count+count, last
	b.bare().NoteReceived(it, prev, nil)
	it.Agent.Of = last
}

// pendingInbox is the inbox signal waiting for task todo, if any.
func pendingInbox(s *Service, todo string) (superviseSignal, bool) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	g, ok := b.pending[todo+"|"+sigInbox]
	return g, ok
}

// fastJudgeRetry makes a failed judgment's second call come at once.
func fastJudgeRetry(t *testing.T) {
	t.Helper()
	old := taskDoneRetryAfter
	taskDoneRetryAfter = time.Millisecond
	t.Cleanup(func() { taskDoneRetryAfter = old })
}

func text(role, s string) proto.Item { return proto.Item{Kind: proto.KindText, Role: role, Text: s} }

// noticesTo are the texts sent into assistant conversation id.
func (f *fakeHub) noticesTo(id string) []string {
	var out []string
	for _, a := range assistantSendsTo(f, id) {
		text, _ := a["text"].(string)
		out = append(out, text)
	}
	return out
}

// newLeaderService plans work from direction lead1, which owns its task from dispatch through review.
func newLeaderService(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	return newLeaderServiceOn(t, nil)
}

func newLeaderServiceOn(t *testing.T, st Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	return newLeaderServiceFromAgentNumberOn(t, st, 0)
}

// Public agent tools require at least eight characters of the session id. A seeded fake counter lets those tests exercise the real tool without relaxing its lookup contract; older fixtures keep their usual s1, s2 ids.
func newLeaderServiceFromAgentNumberOn(t *testing.T, st Store, agentNumber int) (*Service, *fakeHub, Todo) {
	t.Helper()
	return newConversationPlanServiceOn(t, st, "lead1", agentNumber)
}

func newConversationPlanServiceOn(t *testing.T, st Store, conversation string, agentNumber int) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, st)
	f.agents = agentNumber
	f.judge = `{"verdict":"done","reason":"PR 已合并"}`
	f.known["lead1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "修登录崩溃", "prompt": "iPad 横屏时登录页崩溃，修好并补测试", "machine": "box", "cwd": "/code/app", "readonly": true,
		"why": "这个仓库最近在 box 上", "done_when": []string{"PR 合并到 main"}, "expect_minutes": 30,
	}}})
	res := planAndStart(t, s, conversation, raw)
	failSupervisionIf(t, !strings.Contains(res, "You supervise them"), "the leader conversation is not told who supervises: %s", res)
	waitFor(t, "the link", func() bool { return len(onlyTodo(s).Agents) == 1 && s.taskStarting.Load() == 0 })
	tokenSendDone(t, s, "box") // tests swap the hub next: the link's detached to-do token sync and the tab naming call it
	waitAgentTabNaming(t, s)
	todo := onlyTodo(s)
	if v := todo.Supervision; v == nil || v.Supervisor != conversation || len(v.DoneWhen) != 1 {
		t.Fatalf("supervision = %+v", todo.Supervision)
	}
	return s, f, todo
}

func mechanicalFixture(t *testing.T) (*Service, *fakeHub, Todo, proto.Session, time.Time) {
	t.Helper()
	s, f := workService(t)
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	c := stopped("mech-agent", "finished at PR")
	c.MachineID, c.Cwd = "box", "/code/repo"
	f.setSessions("box", c)
	todo := Todo{ID: "todo-mechanical", Title: "Ship change", PRURL: "https://github.com/example/repo/pull/12",
		Agents:      []TodoAgent{{MachineID: "box", SessionID: c.SessionID, Cwd: c.Cwd, Source: "manual"}},
		Delivery:    &TodoDelivery{State: deliveryPR, Unblock: unblockOther, Gate: "upstream review", At: now.Add(-time.Hour)},
		Supervision: &Supervision{Supervisor: "conv1", DoneWhen: []string{"live and verified"}, UpdatedAt: now.Add(-2 * time.Hour)}}
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	copy := copyTodoLocked(&todo)
	s.todos.todos[todo.ID] = &copy
	s.todos.mu.Unlock()
	setPR := func(pr map[string]any) {
		f.answerNode("git.pr", func(string, json.RawMessage) (any, error) {
			return map[string]any{"pr": pr}, nil
		})
	}
	setPR(map[string]any{"url": todo.PRURL, "state": "OPEN", "review": "REVIEW_REQUIRED", "mergeable": "MERGEABLE",
		"head_oid": "head-1", "checks_state": "pending", "checks_complete": true, "reviews_complete": true,
		"threads_complete": true, "threads": []any{}})
	return s, f, todo, c, now
}

// supervisionTo are the supervision messages sent into conversation id that carry signal kind.
func supervisionTo(f *fakeHub, id, kind string) []string {
	var out []string
	for _, n := range f.noticesTo(id) {
		if strings.Contains(n, "📋 督办") && strings.Contains(n, "signal="+kind) {
			out = append(out, n)
		}
	}
	return out
}

func newOwnerDeliveryDevs() *fleetDevs {
	devs := newFleetDevs()
	worker := devs.add("box", "Worker")
	worker.connected = time.Now().UTC().Add(-time.Minute)
	hub := devs.add("server", "Hub")
	hub.connected = time.Now().UTC().Add(-time.Minute)
	devs.setSessions("server", []proto.Session{{
		MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle,
	}})
	return devs
}

// archivedOwnerDeliveryTask leaves a judged read-only result turn on disk while removing its worker from the machine's current live inventory. The original conversation has an open cardless supervision round carrying no result-turn id.
func archivedOwnerDeliveryTask(t *testing.T, online bool) (*Service, *fakeHub, *fleetDevs, Todo, time.Time) {
	t.Helper()
	devs := newOwnerDeliveryDevs()
	s, f, todo, at := ownerDeliveryTaskWithDevs(t, nil, devs)
	archiveOwnerDeliveryWorker(devs, online)
	ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
	return s, f, devs, todo, at
}

func archiveOwnerDeliveryWorker(devs *fleetDevs, online bool) {
	devs.mu.Lock()
	defer devs.mu.Unlock()
	worker := devs.machines["box"]
	worker.connected = time.Now().UTC().Add(-time.Minute)
	worker.away = !online
	worker.sessions = nil
	worker.call = func(method string, _ json.RawMessage) (any, error) {
		if method == DeviceSessionsList {
			return map[string]any{"sessions": []proto.Session{}}, nil
		}
		return map[string]any{}, nil
	}
}

const investigationAnswer = "Both samples have the same checksum."

func ownerDeliveryTask(t *testing.T, st Store) (*Service, *fakeHub, Todo, time.Time) {
	t.Helper()
	return ownerDeliveryTaskWithDevs(t, st, nil)
}

func ownerDeliveryTaskWithDevs(t *testing.T, st Store, devs Devices) (*Service, *fakeHub, Todo, time.Time) {
	t.Helper()
	s, f := newQuietServiceWithOpts(t, st, heldSuperviseTimings(), Options{Devices: devs})
	t.Cleanup(func() { todosTold(t, s) })
	todo := startOwnerDeliveryTask(t, s, PlanTask{Title: "Compare two samples", Prompt: "Check whether the samples match.", Cwd: "/code/app"})
	f.mu.Lock()
	f.judge = `{"verdict":"done","reason":"The read-only checks are complete."}`
	f.mu.Unlock()
	return s, f, todo, ownerDeliveryAgentTurn(t, s, f, todo.ID)
}

func startOwnerDeliveryTask(t *testing.T, s *Service, task PlanTask) Todo {
	t.Helper()
	task.Readonly, task.UserRequested = true, true
	return startReviewPlanTask(t, s, "conv1", task)
}

func startReviewPlanTask(t *testing.T, s *Service, self string, task PlanTask) Todo {
	t.Helper()
	ctx := t.Context()
	task.Machine = "box"
	raw, err := json.Marshal(map[string][]PlanTask{"tasks": {task}})
	requireSupervisionOK(t, err)
	planAndStart(t, s, self, raw)
	plans, err := s.conversationPlans(ctx, self)
	requireSupervisionOK(t, err)
	index := slices.IndexFunc(plans, func(p *TaskPlan) bool { return len(p.Tasks) == 1 && p.Tasks[0].Title == task.Title })
	failSupervisionIf(t, index < 0, "missing task plan")
	plan := plans[index]
	if plan.State == planOpen {
		requireSupervisionOK(t, supervisionEditError(s.startPlan(ctx, plan.ID, nil, false)))
	}
	var todo Todo
	waitFor(t, "task Agent", func() bool {
		s.todos.mu.RLock()
		defer s.todos.mu.RUnlock()
		for _, td := range s.todos.todos {
			if td.PlanID == plan.ID && len(td.Agents) == 1 {
				todo = copyTodoLocked(td)
				return true
			}
		}
		return false
	})
	return todo
}

func planAndStart(t *testing.T, s *Service, conv string, raw json.RawMessage) string {
	t.Helper()
	receipt, err := s.toolTaskPlan(t.Context(), conv, raw)
	requireSupervisionOK(t, err)
	if strings.Contains(receipt, "needs the user's Start") {
		requireSupervisionOK(t, supervisionEditError(s.startPlan(t.Context(), planIDRe.FindString(receipt), nil, false)))
	}
	return receipt
}

func reportCleanFindings(t *testing.T, s *Service, todo Todo, text ...string) {
	t.Helper()
	body := "Verified clean."
	if len(text) > 0 && text[0] != "" {
		body = text[0]
	}
	raw, _ := json.Marshal(map[string]any{"kind": "done", "text": body, "findings": []any{}})
	a := todo.Agents[len(todo.Agents)-1]
	if _, err := s.reportToSupervisor(t.Context(), a.MachineID, a.SessionID, raw, time.Now()); err != nil {
		t.Fatalf("reportCleanFindings(%s): %v", todo.ID, err)
	}
}

func ownerDeliveryAgentTurn(t *testing.T, s *Service, f *fakeHub, id string) time.Time {
	t.Helper()
	agent := todoNow(s, id).Agents[0]
	ctx := t.Context()
	setStatus := func(status, state, text string) {
		f.mu.Lock()
		rows := slices.DeleteFunc(f.sessions[agent.MachineID], func(row proto.Session) bool { return row.SessionID == agent.SessionID })
		rows = append(rows, proto.Session{
			MachineID: agent.MachineID, SessionID: agent.SessionID, Cwd: agent.Cwd, Agent: "claude",
			Status: status, State: state, LastText: text, UpdatedAt: time.Now(),
		})
		f.sessions[agent.MachineID] = rows
		snapshot := slices.Clone(rows)
		f.mu.Unlock()
		if setter, ok := s.devs.(interface{ setSessions(string, []proto.Session) }); ok {
			setter.setSessions(agent.MachineID, snapshot)
		}
	}
	setStatus(proto.StatusWorking, proto.StateWorking, "")
	s.taskWorking(ctx, agent.MachineID, agent.SessionID, startRow{})
	now := time.Now().UTC()
	reportCleanFindings(t, s, todoNow(s, id))
	items := ownerDeliveryReply(ownerDeliveryInput(now, false), now)
	items[2].ID = now.Format(time.RFC3339Nano)
	ownerDeliveryHistory(f, agent.SessionID, items...)
	setStatus(proto.StatusDone, proto.StateUnread, investigationAnswer)
	s.taskTurnEnded(ctx, agent.MachineID, agent.SessionID)
	waitFor(t, "supervisor review", func() bool { return todoNow(s, id).Supervision.State == reviewPending })
	turn, ok := s.turnOf(t.Context(), id)
	failSupervisionIf(t, !ok || turn.Key != items[2].ID, "missing Agent turn: %+v", turn)
	return items[2].TS
}

func ownerDeliveryHistory(f *fakeHub, conversation string, items ...proto.Item) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sentItems == nil {
		f.sentItems = make(map[string][]proto.Item)
	}
	f.sentItems[conversation] = items
}

func ownerDeliveryInput(at time.Time, supervision bool) proto.Item {
	in := proto.Item{ID: "input", Seq: 1, TS: at, Role: "user", Kind: proto.KindText, Text: "What did you find?"}
	if supervision {
		in.Source = &proto.MessageSource{Kind: proto.SourceSupervision}
	}
	return in
}

func ownerDeliveryReply(input proto.Item, at time.Time, middle ...proto.Item) []proto.Item {
	items := append([]proto.Item{input}, middle...)
	return append(items,
		proto.Item{ID: "result", Seq: 4, TS: at, Role: "assistant", Kind: proto.KindText, Text: investigationAnswer},
		proto.Item{ID: "end", Seq: 5, TS: at.Add(time.Nanosecond), Kind: "turn_duration"})
}

// seedParkUntil records a current parked review with the given Until on id.
func (e *todoEventEnv) seedParkUntil(id string, until time.Time) {
	e.t.Helper()
	requireSupervisionOK(e.t, supervisionChangeError(e.s.updateSupervision(context.Background(), id, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{
			At: time.Now().UTC(), Verdict: reviewParked, Until: until, WaitingOn: parkSomeoneElse, Parks: 1,
		})
		return true
	})))
}

// storedSupervisePending reads the durable outbox without depending on its in-memory representation.
func storedSupervisePending(t *testing.T, s *Service) map[string]superviseSignal {
	t.Helper()
	var state struct {
		Pending map[string]superviseSignal `json:"supervise_pending"`
	}
	requireSupervisionOK(t, supervisionEditError(s.store().Setting(context.Background(), relayKey, &state)))
	return state.Pending
}

// simulateSupervisionRestart clears memory only after digest and restoration can no longer use the old state. Replacing the whole book would replace its mutexes while timers still reference them.
func simulateSupervisionRestart(t *testing.T, s *Service) {
	t.Helper()
	b := &s.supervise
	b.digestMu.Lock()
	b.pendingLoadMu.Lock()
	b.dedupMu.Lock()
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer, b.timerAt = nil, time.Time{}
	b.pending, b.pendingLoaded, b.sent, b.dedup = nil, false, nil, nil
	b.queued, b.last, b.asks = nil, time.Time{}, nil
	b.legacyBackground, b.failSeen, b.taken = nil, nil, nil // taken is never persisted (#17838)
	b.mu.Unlock()
	b.dedupMu.Unlock()
	b.pendingLoadMu.Unlock()
	b.digestMu.Unlock()
	s.relays.mu.Lock()
	s.relays.loaded = false
	s.relays.mu.Unlock()
}

// markLeaderTurnSignalled puts a terminated turn and its untold signal on the real turn ledger.
func markLeaderTurnSignalled(t *testing.T, s *Service, g superviseSignal) {
	t.Helper()
	last := proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()}
	if _, again := s.takeTurn(context.Background(), Todo{ID: g.Todo}, last, nil, turnClose{Key: "turn-" + g.Key}, true, time.Now().Add(-time.Hour), turnDone); again {
		t.Fatal("the terminated test turn was already taken")
	}
	if told, _ := s.turnSignalled(g); told {
		t.Fatal("the test turn signal was told before delivery")
	}
}

func queuedDigestFixture(t *testing.T, titles ...string) (*Service, *fakeHub, []Todo) {
	t.Helper()
	s, f := newQuietService(t)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	var tasks []Todo
	var signals []superviseSignal
	for _, title := range titles {
		task, err := s.createTodo(context.Background(), title, "Check the example", "conv1", "")
		requireSupervisionOK(t, err)
		s.superviseTodo(context.Background(), task.ID, "conv1", []string{"Verified"}, 0)
		tasks = append(tasks, task)
		signals = append(signals, superviseSignal{Todo: task.ID, Kind: sigInterrupted, Key: "interrupted", Detail: "Capacity unavailable"}, superviseSignal{Todo: task.ID, Kind: sigUnjudged, Key: "unjudged", Detail: "Needs review"})
	}
	failSupervisionIf(t, !s.deliverDigest(context.Background(), s.settings(context.Background()), "conv1", signals, "", time.Now(), time.Time{}), "digest not queued")
	failSupervisionIf(t, s.queuedFor("conv1") != 1, "expected one digest")
	waitFor(t, "the backfill's read of the to-dos", s.spaceBackfillScanIdle)
	return s, f, tasks
}

func drainQueuedDigest(t *testing.T, s *Service, f *fakeHub) {
	t.Helper()
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", idle)
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "drain completed", func() bool { return !drainingNow(s, "conv1") })
}

// deliveryReviewService is a supervised task with a GitHub PR, the hub running oldHub and the forge as given, with delivery_gate=live (legacy done_needs_delivery=true) unless off (delivery_gate=off).
func deliveryReviewService(t *testing.T, forge *fakeForge, hub *runningHub, off bool) (*Service, Todo) {
	t.Helper()
	return deliveryReviewServiceOn(t, forge, hub, off, nil)
}

func deliveryReviewServiceOn(t *testing.T, forge *fakeForge, hub *runningHub, off bool, st Store) (*Service, Todo) {
	t.Helper()
	s, _, todo := newSupervisedServiceOn(t, st)
	s.deploy.forge = forge
	if hub != nil {
		s.deploy.hubBuild = hub.build
	} else { // a hub that does not say its commit: nothing to check the deploy against
		s.deploy.hubBuild = func(context.Context) (string, string, error) { return "dev", "", nil }
	}
	s.deploy.listPaths = []string{}
	if off {
		setDeliveryGate(t, s, deliveryGateOff)
	} else {
		deliveryOn(t, s)
	}
	s.setTaskStage(context.Background(), todo.ID, "review", "https://github.com/o/r/pull/9")
	return s, todo
}

func setDeliveryGate(t *testing.T, s *Service, gate string) {
	t.Helper()
	if _, err := s.updateSettings(context.Background(), func(v *Settings) error {
		v.DeliveryGate = &gate
		v.DoneNeedsDelivery = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type scopeChangeForge struct {
	*fakeForge
	change func()
}

func (f scopeChangeForge) PRMerge(ctx context.Context, repo string, number int) (bool, string, error) {
	f.change()
	return f.fakeForge.PRMerge(ctx, repo, number)
}

func acceptReview(s *Service, todo string, extra map[string]any) (string, error) {
	args := map[string]any{"todo_id": todo, "verdict": "accepted", "note": "做完了",
		"checks": []ReviewCheck{
			{Criterion: "PR 合并到 master", Met: true, Evidence: "draft PR"},
			{Criterion: "浅色 / 深色截图贴进 PR", Met: true, Evidence: "both screenshots verified"},
		}}
	for k, v := range extra {
		args[k] = v
	}
	raw, _ := json.Marshal(args)
	return s.runTool(context.Background(), "server", "conv1", "task_review", raw)
}

// memRepoStore adds in-memory todoRepositoryStore and task_plan/feed support to memStore so repository-linked delivery gate tests run without requiring PostgreSQL.
type memRepoStore struct {
	*memStore
	sets         map[string]repository.TaskSet
	plans        map[string]db.TaskPlanRow
	todoReposErr error
}

func newMemRepoStore() *memRepoStore {
	return &memRepoStore{memStore: &memStore{}, sets: map[string]repository.TaskSet{}, plans: map[string]db.TaskPlanRow{}}
}

func (m *memRepoStore) CreateTaskPlan(_ context.Context, row db.TaskPlanRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.plans[row.ID] = row
	return nil
}

func (m *memRepoStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.plans[id]
	if !ok {
		return nil, nil
	}
	cp := row
	return &cp, nil
}

func (m *memRepoStore) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range m.plans {
		if conv == "" || row.Conversation == conv {
			out = append(out, row)
		}
	}
	return out, nil
}

func (m *memRepoStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return memPlansByID(m.plans, ids), nil
}

func (m *memRepoStore) UpdateTaskPlan(_ context.Context, id, from, to string, body json.RawMessage, at time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.plans[id]
	if !ok || (from != "" && row.State != from) {
		return false, nil
	}
	row.State, row.Tasks, row.UpdatedAt = to, body, at
	m.plans[id] = row
	return true, nil
}

func (m *memRepoStore) AppendFeed(context.Context, db.FeedRow) error { return nil }

func (m *memRepoStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}

func (m *memRepoStore) FeedItem(context.Context, string) (*db.FeedRow, error) { return nil, nil }

func (m *memRepoStore) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

func (m *memRepoStore) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}

func (m *memRepoStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.todoReposErr != nil {
		return repository.TaskSet{}, m.todoReposErr
	}
	if set, ok := m.sets[id]; ok {
		return set, nil
	}
	return repository.TaskSet{SchemaVersion: 1, TodoID: id, Repositories: []repository.TaskRepository{}}, nil
}

func (m *memRepoStore) CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error {
	return nil
}

func (m *memRepoStore) SetTodoRepositories(_ context.Context, id string, in repository.SetInput) (repository.TaskSet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.sets[id]
	cur.SchemaVersion, cur.TodoID, cur.Revision = 1, id, cur.Revision+1
	cur.Repositories = make([]repository.TaskRepository, 0, len(in.Repositories))
	for _, r := range in.Repositories {
		row := repository.TaskRepository{RepoID: r.RepoID}
		for _, l := range r.Links {
			if l.Resolved != nil {
				row.Links = append(row.Links, l.Resolved.Link)
			} else if _, link, err := repository.ParseTaskLinkInput(l); err == nil {
				row.Links = append(row.Links, link)
			}
		}
		cur.Repositories = append(cur.Repositories, row)
	}
	m.sets[id] = cur
	return cur, nil
}

func (m *memRepoStore) SetTodoRepositoryLinks(_ context.Context, id, repoID string, in repository.LinksInput) (repository.TaskSet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.sets[id]
	cur.SchemaVersion, cur.TodoID, cur.Revision = 1, id, cur.Revision+1
	var links []repository.TaskLink
	for _, l := range in.Links {
		if l.Resolved != nil {
			links = append(links, l.Resolved.Link)
		} else if _, link, err := repository.ParseTaskLinkInput(l); err == nil {
			links = append(links, link)
		}
	}
	for i := range cur.Repositories {
		if cur.Repositories[i].RepoID == repoID {
			cur.Repositories[i].Links = links
			m.sets[id] = cur
			return cur, nil
		}
	}
	cur.Repositories = append(cur.Repositories, repository.TaskRepository{RepoID: repoID, Links: links})
	m.sets[id] = cur
	return cur, nil
}

// backgroundSignals are the signals an existing background conversation can receive for explicitly addressed legacy notices. Without that explicit legacy target, all of them stay with main for new assistant-dispatched work (#5732).
var backgroundSignals = []string{sigReview, sigReviewNudge, sigIdle, sigUnjudged, sigNeedsYou, sigStalled, sigNoProgress, sigTimedOut, sigAllStopped, sigInterrupted,
	sigPRConflict, sigDraftPR, sigPRMerged, sigReport, sigOrphaned, sigRecovered, sigAsk, sigDecide, sigDecisionReply, sigRecheck, sigUndecidable, sigDeliveryHold, sigCardlessWait,
	sigOwnerCannot, sigParkedDue, sigParkedSummary, sigParkDecided, sigInbox, sigNeedsUserExternalInfo, sigOwnerPresent, sigOverdue, sigCheck,
	sigStuck, sigStuckEscalated}

// assistantSendsTo are the assistant.send params that went to conversation id, in order.
func assistantSendsTo(f *fakeHub, id string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, a := range f.sends {
		if a["session_id"] == id {
			out = append(out, a)
		}
	}
	return out
}

// lastSendTo is the last assistant.send to conversation id (nil: none).
func lastSendTo(f *fakeHub, id string) map[string]any {
	all := assistantSendsTo(f, id)
	if len(all) == 0 {
		return nil
	}
	return all[len(all)-1]
}

// listRound has the assistant's machine list the main conversation idle and the background supervisor id in status (Starting when starting).
func listRound(f *fakeHub, id, status string, starting bool) []proto.Session {
	list := []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: id, MachineID: "server", Assistant: true, Status: status, Starting: starting}}
	f.setSessions("server", list...)
	return list
}

// withBackgroundBG1 has bg1 be the background supervisor on the assistant's machine, started an hour ago and idle.
func withBackgroundBG1(t *testing.T, s *Service, f *fakeHub) string {
	t.Helper()
	at := time.Now().Add(-time.Hour).UTC()
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = "bg1", "server", &at
	})
	f.mu.Lock()
	f.known["bg1"] = true
	f.mu.Unlock()
	listRound(f, "bg1", proto.StatusIdle, false)
	return "bg1"
}

func reviewSignal(s *Service, id string) (superviseSignal, bool) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	g, ok := b.pending[id+"|"+sigReview]
	return g, ok
}

func sampleAt(t *testing.T, s *Service, pct int) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.ReviewSamplePercent = &pct })
}

func getAssistantView(t *testing.T, s *Service) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("GET: %d %v %s", rec.Code, err, rec.Body.String())
	}
	return view
}

// restartedService is a new manager on the database st that keeps the saved settings (a restart does not rewrite them the way the other fixtures do) and finds the main conversation where it was.
func restartedService(t *testing.T, st Store) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	s := newServiceOn(t, f, st)
	shortSupervise(t, s)
	f.hello.Assistant.MachineID = "server"
	f.known["conv1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	return s, f
}

// putAssistant writes body to PUT /api/v1/assistant and answers the status and the view.
func putAssistant(t *testing.T, s *Service, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
	var view map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	return rec.Code, view
}

func putSupervisionMode(t *testing.T, s *Service, mode string) map[string]any {
	t.Helper()
	code, view := putAssistant(t, s, `{"auto_supervision_mode":"`+mode+`"}`)
	failSupervisionIf(t, code != http.StatusOK, "PUT mode %s: %d %v", mode, code, view)
	return view
}

// shortSuperviseTimings are the supervision timings shortSupervise gives a test's Service.
var shortSuperviseTimings = superviseTimings{gather: 20 * time.Millisecond, every: 150 * time.Millisecond, urgent: 60 * time.Millisecond}

// shortSupervise makes s's supervision messages come at once and often, for a test. The timings are s's own, not the package's: a digest timer still running after the test ends reads only them, never another test's. Pending and in-flight digest timers are stopped and drained when the test ends.
func shortSupervise(t testing.TB, s *Service) {
	t.Helper()
	superviseTimed(t, s, shortSuperviseTimings)
}

// heldSuperviseTimings are shortSuperviseTimings with an hour's gather: no digest goes out during the test.
func heldSuperviseTimings() superviseTimings {
	times := shortSuperviseTimings
	times.gather = time.Hour
	return times
}

// superviseTimed is shortSupervise with times as s's timings. Call it before anything of s can set a digest timer: the timer reads the timings with no lock of their own.
func superviseTimed(t testing.TB, s *Service, times superviseTimings) {
	t.Helper()
	s.superviseTimes = times
	t.Cleanup(s.stopSuperviseTimers)
}

// stopSupervisionTimers lets a test drive watch and delivery explicitly. Once stopped, neither scheduling path can arm another digest and any in-flight timer callback finishes before this returns.
func stopSupervisionTimers(s *Service) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.running.Store(&ctx)
	s.stopSuperviseTimers()
}

// supervisedBubble runs fn in a synctest bubble on newSupervisedService's task: its digests, windows and cleanup pass on the bubble's clock, and a window that is to see nothing ends only once nothing can run before its end. The hub starts no fake model, for tests that ask none: a model server's listener never counts as durably blocked.
func supervisedBubble(t *testing.T, fn func(t *testing.T, s *Service, f *fakeHub, todo Todo)) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeHub()
		f.sessions["box"], f.settings, f.ownModels = nil, &Settings{Timezone: "Asia/Shanghai"}, true
		s, todo := newSupervisedServiceOnHub(t, f, nil, Options{})
		// Runs ahead of the fixture's stopSuperviseTimers, which waits on digestMu: a digest still confirming its send
		// holds it, and a mutex wait never counts as blocked, so the clock would stand still. Stopped, no timer starts one.
		t.Cleanup(func() {
			s.supervise.mu.Lock()
			s.supervise.stopped = true
			s.supervise.mu.Unlock()
			for !s.supervise.digestMu.TryLock() {
				time.Sleep(time.Millisecond) // sleep-ok: the digest finishes on the bubble's clock
			}
			s.supervise.digestMu.Unlock()
		})
		fn(t, s, f, todo)
	})
}

// newSupervisedService is newQuietService with a task handed out from the main conversation, its agent s1 on box at work, and the criteria given.
func newSupervisedService(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	return newSupervisedServiceOn(t, nil)
}

// newSupervisedServiceOn is newSupervisedService with st as its database (nil: none).
func newSupervisedServiceOn(t *testing.T, st Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	return newSupervisedServiceWithOpts(t, st, Options{})
}

// newSupervisedServiceWithOpts is newSupervisedServiceOn with caller-supplied Options (such as Logf) installed before New starts any background work.
func newSupervisedServiceWithOpts(t *testing.T, st Store, opts Options) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceWithOpts(t, st, shortSuperviseTimings, opts)
	return s, f, dispatchReviewTask(t, s, f)
}

// newSupervisedServiceOnHub is newSupervisedServiceWithOpts on a caller-constructed fakeHub f (for tests that wrap f in opts.Hub).
func newSupervisedServiceOnHub(t *testing.T, f *fakeHub, st Store, opts Options) (*Service, Todo) {
	t.Helper()
	s := newQuietServiceOnHub(t, f, st, shortSuperviseTimings, opts)
	return s, dispatchReviewTask(t, s, f)
}

func dispatchReviewTask(t *testing.T, s *Service, f *fakeHub) Todo {
	t.Helper()
	t.Cleanup(func() { todosTold(t, s) })
	f.mu.Lock()
	f.judge = `{"verdict":"done","reason":"PR 已合并"}`
	f.mu.Unlock()
	// This fixture implements a repair. Read-only investigations declare their findings separately.
	raw, _ := json.Marshal(map[string][]PlanTask{"tasks": {{Machine: "box",
		Title: "修登录崩溃", Prompt: "iPad 横屏时登录页崩溃，修好并补测试", Cwd: "/code/app", Role: "worker",
		Why: "这个仓库最近在 box 上", DoneWhen: []string{"PR 合并到 master", " ", "浅色 / 深色截图贴进 PR", "PR 合并到 master"}, ExpectMinutes: 30,
	}}})
	planAndStart(t, s, "conv1", raw)
	waitFor(t, "the link", func() bool { return len(onlyTodo(s).Agents) == 1 && s.taskStarting.Load() == 0 })
	waitAgentTabNaming(t, s) // the start's detached tab naming asks agent.title: callers count model and node calls
	f.setSessions("box", reviewWorker(proto.StatusOffline))
	todo := onlyTodo(s)
	if v := todo.Supervision; v == nil || len(v.DoneWhen) != 2 || v.ExpectMinutes != 30 || v.Supervisor != "conv1" {
		t.Fatalf("supervision = %+v", todo.Supervision)
	}
	return todo
}

// sentToAgent: the words each send gave an Agent (agentWords); sentSources: the source each carried.
func sentToAgent(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.agentSent {
		out = append(out, agentWords(a))
	}
	return out
}

func sentSources(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.agentSent {
		out = append(out, agentSource(a))
	}
	return out
}

// agentSource is the source block one of Persona's conversations puts on what it sends an Agent itself (#26538), as "kind conversation"; agentWords is the text after it.
func agentSource(a map[string]any) string {
	text, _ := a["text"].(string)
	if src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: text}); src != nil && src.Title == "" &&
		(src.Kind == proto.SourceConversation || src.Kind == proto.SourceSideConversation) {
		return src.Kind + " " + src.ConversationID
	}
	return ""
}

func agentWords(a map[string]any) string {
	text, _ := a["text"].(string)
	if agentSource(a) != "" {
		_, text, _ = strings.Cut(text, "</persona-context>\n")
	}
	return text
}

type blockingRelayStore struct {
	*memStore
	block   bool
	mu      sync.Mutex
	started chan struct{}
	release chan struct{}
	once    sync.Once
	onDone  func()
}

func (b *blockingRelayStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == relayKey {
		b.mu.Lock()
		block := b.block
		b.mu.Unlock()
		if block {
			b.once.Do(func() { close(b.started) })
			<-b.release
			if b.onDone != nil {
				b.onDone()
			}
			return false, errors.New("injected relay read failure")
		}
	}
	return b.memStore.Setting(ctx, key, out)
}

// laterFor is what is kept for conversation id (relay_later.go).
func laterFor(s *Service, id string) []relayMsg {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.st.Later[id])
}

// toldResolved reports whether the assistant told the hub that card id is over (EventFleetResolved).
func toldResolved(f *fakeHub, id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.told {
		var r assistantwire.FleetResolved
		if e.event == assistantwire.EventFleetResolved && json.Unmarshal(e.params, &r) == nil && r.ID == assistantwire.FleetResolvedID(id) {
			return true
		}
	}
	return false
}

// mustSupervisionRole is the policy a conversation of role runs on; side carries the fixed safety fragment (#41245).
func mustSupervisionRole(t *testing.T, role supervisionrole.Role) string {
	t.Helper()
	if role == supervisionrole.RoleSide() {
		return prompts.RenderSupervisionSafety()
	}
	text := supervisionPolicy(role)
	failSupervisionIf(t, text == "", "empty supervision policy")
	return text
}

func mustSupervisionInstructions(t *testing.T, s *Service, ctx context.Context, machine, id string) string {
	t.Helper()
	text, err := s.supervisionInstructions(ctx, machine, id)
	requireSupervisionOK(t, err)
	return text
}

func reviewAs(s *Service, self, todo string, fields map[string]any) (string, error) {
	fields["todo_id"] = todo
	raw, _ := json.Marshal(fields)
	return s.runTool(context.Background(), "server", self, "task_review", raw)
}

var silentSupervisionFinish = json.RawMessage(`{"visibility":"silent","summary":"Checked the task."}`)

// ownerDecision is a needs_user review a decision the owner can answer (#3804).
func ownerDecision(todoID string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": todoID, "verdict": "needs_user", "why_owner": "only_owner_knows",
		"reason": "两版公告选哪一版", "recommend": "A 版", "cost_of_waiting": "公告晚一天发",
		"options": []map[string]string{{"label": "A 版", "leads_to": "今天发 A 版"}, {"label": "B 版", "leads_to": "今天发 B 版"}}})
	return raw
}

// stopOnOwner makes the task's agent stop with drafts for the owner to pick from, and the judge say so (needs_user).
func stopOnOwner(t *testing.T, s *Service, f *fakeHub, todoID string) {
	t.Helper()
	f.judge = `{"verdict":"needs_user","reason":"两版草稿等用户挑一版再发"}`
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "两版公告草稿都写好了，等你挑一版我再发。", 0)
	waitFor(t, "the owner wait on the ledger", func() bool { return todoNow(s, todoID).Supervision.Waits != nil })
}

// wakeRound has explicitly addressed legacy signals gs go out now, as the digest's timer would. New task signals still default to main (#5732); these fixtures name the already configured background conversation to exercise old notices.
func wakeRound(s *Service, gs ...superviseSignal) {
	b := &s.supervise
	legacy := s.settings(context.Background()).BackgroundSupervisor
	b.mu.Lock()
	b.init()
	for _, g := range gs {
		if g.At.IsZero() {
			g.At = time.Now().Add(-time.Minute)
		}
		if g.To == "" {
			g.To = legacy
		}
		b.pending[g.id()] = g
		// These fixtures bypass signal, so establish the durable outbox entry that sendDigest requires before delivery.
		s.updateSupervisePending(func(pending map[string]superviseSignal) { pending[g.id()] = g })
	}
	for id, g := range b.pending {
		g.hold = superviseSignal{}.hold // the round is due: past any put-back's hold too
		b.pending[id] = g
	}
	b.last = time.Time{}
	b.mu.Unlock()
	s.sendDigest(context.Background())
}

func ownerAppHeaders(r *http.Request) {
	r.Header.Set(RoleHeader, roleFull)
	r.Header.Set(assistantwire.PersonHeader, "1")
}

// pendingSuperviseSignal reads one pending supervision signal by its "todoID|kind" key. Shared with the untagged supervisor_follow_up_test.go and the supervise cluster tests; kept in this untagged testkit so every shard build resolves it (TestAssistantShardRefs).
func pendingSuperviseSignal(s *Service, todoID, kind string) (superviseSignal, bool) {
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	g, ok := s.supervise.pending[todoID+"|"+kind]
	return g, ok
}

// A supervised task waiting for review, after its agent stopped with lastText as its last reply. The done judge says it finished, so the ledger is in pending_review.
func guardedReviewTask(t *testing.T, lastText string) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f, todo := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, lastText, 0)
	waitFor(t, "wait for review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	return s, f, todo
}

func reviewRaw(t *testing.T, todoID string, fields map[string]any) json.RawMessage {
	t.Helper()
	args := map[string]any{"todo_id": todoID}
	for k, v := range fields {
		args[k] = v
	}
	raw, err := json.Marshal(args)
	requireSupervisionOK(t, err)
	return raw
}

// metChecks are the task's two done_when criteria, each met with evidence, so a bare accept passes the criteria check.
func metChecks() []ReviewCheck {
	return []ReviewCheck{
		{Criterion: "PR 合并到 master", Met: true, Evidence: "pull/901 merged"},
		{Criterion: "浅色 / 深色截图贴进 PR", Met: true, Evidence: "both attached"},
	}
}

// driftPolicyTestStore wraps memStore with optional track registry, info categories, and conversation-space lookup (with error injection) for privacy isolation regression tests.
type driftPolicyTestStore struct {
	*infoCategoryMemStore
	spacesErr error
	spaces    map[string]string
	plans     []db.TaskPlanRow
}

func (st *driftPolicyTestStore) NoteConversationSpaces(_ context.Context, rows []db.ConversationSpace) error {
	if st.spaces == nil {
		st.spaces = map[string]string{}
	}
	for _, r := range rows {
		st.spaces[r.SessionID] = r.Space
	}
	return nil
}

func (st *driftPolicyTestStore) ConversationSpaces(_ context.Context, sessions []string) (map[string]string, error) {
	if st.spacesErr != nil {
		return nil, st.spacesErr
	}
	out := map[string]string{}
	for _, id := range sessions {
		if sp, ok := st.spaces[id]; ok {
			out[id] = sp
		}
	}
	return out, nil
}

func (st *driftPolicyTestStore) CreateTaskPlan(_ context.Context, row db.TaskPlanRow) error {
	st.plans = append(st.plans, row)
	return nil
}
func (st *driftPolicyTestStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	for i := range st.plans {
		if st.plans[i].ID == id {
			cp := st.plans[i]
			return &cp, nil
		}
	}
	return nil, nil
}
func (st *driftPolicyTestStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	return memPlanSliceByID(st.plans, ids), nil
}
func (st *driftPolicyTestStore) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	var out []db.TaskPlanRow
	for _, r := range st.plans {
		if r.Conversation == conv {
			out = append(out, r)
		}
	}
	return out, nil
}
func (st *driftPolicyTestStore) TaskPlansQueued(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	return append([]db.TaskPlanRow(nil), st.plans...), nil
}
func (st *driftPolicyTestStore) UpdateTaskPlan(_ context.Context, id, fromState, toState string, tasks json.RawMessage, at time.Time) (bool, error) {
	for i := range st.plans {
		if st.plans[i].ID == id && (fromState == "" || st.plans[i].State == fromState) {
			st.plans[i].State, st.plans[i].Tasks, st.plans[i].UpdatedAt = toState, tasks, at
			return true, nil
		}
	}
	return false, nil
}
func (st *driftPolicyTestStore) AppendFeed(context.Context, db.FeedRow) error { return nil }
func (st *driftPolicyTestStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}

// Keep the check at the call site so failures name the scenario and the failing observation. Arguments must be safe even on a successful path.
func failSupervisionIf(t testing.TB, failed bool, format string, args ...any) {
	t.Helper()
	if failed {
		t.Fatalf(format, args...)
	}
}

func requireSupervisionOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// keptVisible: a silent supervision_finish on a promoted turn got the visible downgraded no-op (#35468), never a silent receipt.
func keptVisible(raw string, err error) bool {
	return err == nil && strings.Contains(raw, `"downgraded":true`) && strings.Contains(raw, `"visibility":"user"`) && !strings.Contains(raw, `"visibility":"silent"`)
}

func installStaleTestTodo(s *Service, task Todo) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.todos[task.ID] = &task
	s.todos.loaded = true
}

func requireSupervisionEqual[T comparable](t testing.TB, got, want T, format string) {
	t.Helper()
	failSupervisionIf(t, got != want, format, got)
}

func requireSupervisionText(t testing.TB, text, part string, want bool, format string) {
	t.Helper()
	failSupervisionIf(t, strings.Contains(text, part) != want, format, text)
}

// Only the error matters when a fixture sets the initial supervisor or review state.
func supervisionEditError[T any](_ T, err error) error              { return err }
func supervisionChangeError(_ Supervision, _ bool, err error) error { return err }
