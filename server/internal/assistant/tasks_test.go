//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The hub's end-to-end tests of tasks (real todos, a real node) are hub/tasks_test.go; these need the assistant's own
// state or timing.

func TestStoreLessFeedKeepsAnEarlierCardAtItsPosition(t *testing.T) {
	s := New(Options{Hub: newFakeHub()})
	ctx := t.Context()
	later, err := s.appendFeed(ctx, "conv1", feedTask, "task1", nil)
	if err != nil {
		t.Fatal(err)
	}
	earlier, err := s.appendFeedAt(ctx, "conv1", feedPlan, "plan1", nil, later.At.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.feedItems(ctx, "conv1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID != earlier.ID || items[1].ID != later.ID {
		t.Fatalf("feed = %+v, want plan %s before task %s", items, earlier.ID, later.ID)
	}
}

// A dropped link is retried once: the machine back by then, the task starts as usual; still down, the task ends.
func TestTaskStartRetriesADroppedLink(t *testing.T) {
	s, f := newTaskService(t)
	s.taskRetry = 300 * time.Millisecond
	f.offline["box"] = true // offline when the task starts
	time.AfterFunc(100*time.Millisecond, func() { f.mu.Lock(); f.offline["box"] = false; f.mu.Unlock() })
	if _, err := s.toolTaskPlan(context.Background(), "conv1", planArgs(true)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the retried start to link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	if todo := onlyTodo(s); todo.DoneAt != nil || todo.StartError != "" {
		t.Fatalf("todo = %+v", todo)
	}
	if len(f.starts) != 1 {
		t.Fatalf("%d starts", len(f.starts))
	}

	s2, f2 := newTaskService(t)
	s2.taskRetry = 300 * time.Millisecond
	f2.offline["box"] = true // and it stays down
	if _, err := s2.toolTaskPlan(context.Background(), "conv1", planArgs(true)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the todo to end", func() bool { return onlyTodo(s2).DoneAt != nil })
	if todo := onlyTodo(s2); !strings.Contains(todo.StartError, "offline") || len(todo.Agents) != 0 {
		t.Fatalf("todo = %+v", todo)
	}
	waitFor(t, "the receipt", func() bool { return strings.Contains(feedKinds(s2, "conv1"), "receipt") })
	if len(f2.starts) != 0 {
		t.Fatalf("%d starts reached a machine that was down", len(f2.starts))
	}
}

// When the task's agent ends a turn and waits for nothing, the conversation gets one receipt with the agent's last
// words and its PR; the next turn's end after more work gets another.
func TestTaskReceipt(t *testing.T) {
	s, f := newTaskService(t)
	todo := startedTask(t, s, f)
	ctx := context.Background()
	artifactNodeProof(f, "https://github.com/o/r/pull/901", "contributor", "contributor", "fix/login", "fix/login", "abc", "abc")
	turn := func(status, text string) {
		f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: status, LastText: text, UpdatedAt: time.Now()})
		if status == proto.StatusWorking {
			s.taskWorking(ctx, "box", "s1", startRow{})
		} else {
			s.taskTurnEnded(ctx, "box", "s1")
		}
	}
	turn(proto.StatusWorking, "")
	turn(proto.StatusDone, "修好了，提了 https://github.com/o/r/pull/901")
	items, _, _ := s.feed(ctx, "conv1", time.Time{})
	var rb receiptBody
	_ = json.Unmarshal(items[len(items)-1].Body, &rb)
	if items[len(items)-1].Kind != feedReceipt || rb.State != "done" || rb.PR != "https://github.com/o/r/pull/901" || rb.Title != "修登录崩溃" {
		t.Fatalf("receipt = %+v", rb)
	}
	// The same stillness again is no new receipt.
	turn(proto.StatusIdle, "修好了")
	if n := strings.Count(feedKinds(s, "conv1"), "receipt"); n != 1 {
		t.Fatalf("%d receipts", n)
	}
	time.Sleep(5 * time.Millisecond)
	turn(proto.StatusWorking, "")
	s.tasks.mu.Lock()
	noted := s.tasks.working[todo.ID].After(s.tasks.receipted[todo.ID])
	s.tasks.mu.Unlock()
	if !noted {
		t.Fatal("the new work is not noted")
	}
	turn(proto.StatusDone, "又改了一处")
	if n := strings.Count(feedKinds(s, "conv1"), "receipt"); n != 2 {
		t.Fatalf("%d receipts after more work", n)
	}
}

// A turn that ends to wait for its background workflow is no end of the task (#2935): the hub reports the agent
// working (backgroundState) while the run goes on, so no receipt, nothing judged or closed; the turn its notification
// wakes is judged as usual.
func TestTaskReceiptWaitsForWorkflow(t *testing.T) {
	s, f := newTaskService(t)
	startedTask(t, s, f)
	ctx := context.Background()
	run := proto.Workflow{TaskID: "w1", RunID: "wf_1", Name: "parity-audit", Status: proto.WorkflowRunning, Running: true}
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})
	s.taskWorking(ctx, "box", "s1", startRow{})
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateWorking, LastText: "审计在后台跑，等它的结果", UpdatedAt: time.Now(), Workflows: []proto.Workflow{run},
		Background: []proto.BackgroundTask{{ID: "w1", Kind: "workflow", RunID: "wf_1"}}})
	s.taskTurnEnded(ctx, "box", "s1")
	if n := strings.Count(feedKinds(s, "conv1"), "receipt"); n != 0 {
		t.Fatalf("%d receipts while the workflow runs", n)
	}
	run.Status, run.Running = proto.WorkflowCompleted, false
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateUnread, LastText: "审计做完了，清单在 #1", UpdatedAt: time.Now(), Workflows: []proto.Workflow{run}, WokeByTask: true})
	s.taskTurnEnded(ctx, "box", "s1")
	if n := strings.Count(feedKinds(s, "conv1"), "receipt"); n != 1 {
		t.Fatalf("%d receipts after the workflow", n)
	}
}

// The "Today" card: one a day per conversation, at the start of the day, with what finished and what waits.
func TestTodayCard(t *testing.T) {
	s, f := newTaskService(t)
	todo := startedTask(t, s, f)
	ctx := context.Background()
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusBlocked,
		State: proto.StateNeedsYou, PendingInteractions: 1, UpdatedAt: time.Now()})
	if _, err := s.appendFeed(ctx, "conv1", feedReceipt, "todo_old", receiptBody{Title: "夜里的活", State: "done"}); err != nil {
		t.Fatal(err)
	}
	it, made, err := s.ensureToday(ctx, "conv1")
	if err != nil || !made || it.Kind != feedToday {
		t.Fatalf("today = %+v made=%v err=%v", it, made, err)
	}
	var body todayBody
	_ = json.Unmarshal(it.Body, &body)
	if len(body.Done) != 1 || body.Done[0].Title != "夜里的活" || body.Date != it.Ref || body.Done[0].At.IsZero() {
		t.Fatalf("body = %+v", body)
	}
	if len(body.Waiting) != 1 || body.Waiting[0].ID.String() != todo.ID || body.Waiting[0].At.IsZero() {
		t.Fatalf("waiting = %+v (state %s)", body.Waiting, taskState(todo, s.taskAgents(ctx, todo)))
	}
	loc := s.location(ctx)
	now := time.Now().In(loc)
	if want := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc); !it.At.Equal(want) {
		t.Fatalf("at %v, want the start of the day %v", it.At, want)
	}
	again, made, err := s.ensureToday(ctx, "conv1")
	if err != nil || made || again.ID != it.ID {
		t.Fatalf("second call made another: %+v made=%v err=%v", again, made, err)
	}
}

// The "Today" card says what did not go through overnight (#4124): the conversation's tasks whose agent did not start and
// the scheduled runs that failed or were skipped since yesterday 18:00, newest first, each with a short reason.
func TestTodayCardListsWhatFailed(t *testing.T) {
	s, f := newTaskService(t)
	s.taskRetry = 10 * time.Millisecond // the wait for box to come back, which it never does
	ctx := context.Background()
	f.offline["box"] = true // the task's agent does not start
	if _, err := s.toolTaskPlan(ctx, "conv1", planArgs(true)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the task to fail", func() bool { return onlyTodo(s).StartError != "" })
	failed := onlyTodo(s)
	now := time.Now()
	sc := s.schedule().LoadSchedule(ctx)
	sc.Mu.Lock()
	sc.Runs = []schedule.ScheduleRun{
		{ID: "run_old", RefID: "p", Title: "巡检", At: now.Add(-40 * time.Hour), Status: schedule.RunFailed, Error: "前天的，不算"},
		{ID: "run_ok", RefID: "m", Title: "早报", At: now.Add(-2 * time.Hour), Status: schedule.RunOK},
		{ID: "run_skip", RefID: "w", Title: "值守", At: now.Add(-90 * time.Minute), Status: schedule.RunSkipped, Error: "Persona 停机，错过了时间"},
		{ID: "run_fail", RefID: "p", Title: "巡检", At: now.Add(-time.Hour), Status: schedule.RunFailed,
			Error: "API Error: 503 upstream attempt budget is exhausted, " + strings.Repeat("重试也一样", 20)},
	}
	sc.Mu.Unlock()

	it, _, err := s.ensureToday(ctx, "conv1")
	if err != nil {
		t.Fatal(err)
	}
	var body todayBody
	_ = json.Unmarshal(it.Body, &body)
	if body.FailedTotal != 3 || len(body.Failed) != 3 {
		t.Fatalf("failed: %d of %d, want 3 of 3 (the run before yesterday 18:00 and the one that worked left out)", len(body.Failed), body.FailedTotal)
	}
	for i := 1; i < len(body.Failed); i++ { // newest first
		if body.Failed[i].At.After(body.Failed[i-1].At) {
			t.Fatalf("not newest first: %+v", body.Failed)
		}
	}
	byID := map[string]todayFailed{}
	for _, x := range body.Failed {
		byID[string(x.Kind)+"/"+string(x.ID)] = x
	}
	if x, ok := byID["task/"+failed.ID]; !ok || !strings.Contains(x.Why, "offline") || x.At.IsZero() {
		t.Fatalf("the task that did not start: %+v", body.Failed)
	}
	if x := byID["routine/p"]; x.Ref != "run_fail" || x.Skipped || !strings.HasPrefix(x.Why, "API Error: 503") {
		t.Fatalf("the failed run: %+v", x)
	}
	if x := byID["routine/w"]; !x.Skipped || !strings.Contains(x.Why, "停") {
		t.Fatalf("the skipped run: %+v (%+v)", x, body.Failed)
	}
	for _, x := range body.Failed {
		if n := len([]rune(x.Why)); n > 61 {
			t.Fatalf("a reason is kept short: %d runes: %q", n, x.Why)
		}
	}

	// A run that started before 18:00 but ended (was recorded) after one that started later is still left out, and the
	// later one still counted: the history is in the order runs ended, not by At.
	// Then ten more overnight: the scheduled runs are the hub's, so another conversation's card shows them too (not
	// conv1's task), the newest eight and how many there are.
	sc.Mu.Lock()
	sc.Runs = append(sc.Runs, schedule.ScheduleRun{ID: "run_late", RefID: "q", Title: "慢的", At: now.Add(-30 * time.Hour), Status: schedule.RunFailed})
	for i := 0; i < 10; i++ {
		sc.Runs = append(sc.Runs, schedule.ScheduleRun{ID: "run_x", RefID: "x", Title: "值守", At: now.Add(-time.Duration(10-i) * time.Minute), Status: schedule.RunFailed})
	}
	sc.Mu.Unlock()
	it2, _, err := s.ensureToday(ctx, "conv2")
	if err != nil {
		t.Fatal(err)
	}
	var body2 todayBody
	_ = json.Unmarshal(it2.Body, &body2)
	if len(body2.Failed) != 8 || body2.FailedTotal != 12 {
		t.Fatalf("capped: %d of %d, want 8 of 12", len(body2.Failed), body2.FailedTotal)
	}
	if body2.Failed[0].At.Before(body2.Failed[7].At) {
		t.Fatalf("the newest eight, not the oldest: %+v", body2.Failed)
	}
}

// Kinds remembered with "Start these right away from now on" are listed and can be forgotten (Postgres: on the hub machine).
func TestTaskTrust(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set (scripts/test/test-server.sh runs this on the hub machine)")
	}
	database, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.PutSetting(context.Background(), trustSetting, nil); err != nil {
		t.Fatal(err)
	}
	h := newServiceOn(t, newFakeHub(), database)
	h.trustKinds(context.Background(), []PlanTask{{Machine: "box", Cwd: "/code/app"}, {Machine: "box", Cwd: "/code/docs", Readonly: true}})
	list, err := h.trustList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Key != "box|/code/app|edit" || list[1].Readonly != true {
		t.Fatalf("list = %+v", list)
	}
	if !h.planStartsAtOnce(context.Background(), []PlanTask{{Machine: "box", Cwd: "/code/app"}}) {
		t.Fatal("a trusted kind should start at once")
	}
	if ok, err := h.forgetTrust(context.Background(), "box|/code/app|edit"); !ok || err != nil {
		t.Fatalf("forget: %v %v", ok, err)
	}
	if h.planStartsAtOnce(context.Background(), []PlanTask{{Machine: "box", Cwd: "/code/app"}}) {
		t.Fatal("a forgotten kind still starts at once")
	}
	if ok, _ := h.forgetTrust(context.Background(), "nope"); ok {
		t.Fatal("forgot a kind that was never remembered")
	}
}

// Remembering a kind while tasks.trust cannot be read remembers nothing rather than replacing the kinds remembered
// before with the new plan's; once the read works again the kind is added to them.
func TestTrustFailedReadKeepsRememberedKinds(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s := newServiceOn(t, newFakeHub(), st)
	s.trustKinds(ctx, []PlanTask{{Machine: "m1", Cwd: "/a"}, {Machine: "m1", Cwd: "/b", Readonly: true}})

	st.FailKey(trustSetting, errors.New("db blip"))
	s.trustKinds(ctx, []PlanTask{{Machine: "m2", Cwd: "/c"}})
	if s.planStartsAtOnce(ctx, []PlanTask{{Machine: "m1", Cwd: "/a"}}) {
		t.Fatal("a plan started at once on a trust list that could not be read")
	}
	st.FailKey(trustSetting, nil)

	want := []string{"m1|/a|edit", "m1|/b|read"}
	if got := storedTrust(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("after a failed read: %q, want %q", got, want)
	}
	s.trustKinds(ctx, []PlanTask{{Machine: "m2", Cwd: "/c"}})
	want = append(want, "m2|/c|edit")
	if got := storedTrust(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the read works again: %q, want %q", got, want)
	}
}

// Plans remembered at the same time, and a forget racing them, keep every kind the others remembered.
func TestTrustConcurrentChangesKeepEveryKind(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s := newServiceOn(t, newFakeHub(), st)
	s.trustKinds(ctx, []PlanTask{{Machine: "box", Cwd: "/gone"}})

	const n = 16
	done := make(chan error, n+1)
	for i := range n {
		go func() {
			s.trustKinds(ctx, []PlanTask{{Machine: "box", Cwd: fmt.Sprintf("/p%02d", i)}})
			done <- nil
		}()
	}
	go func() {
		ok, err := s.forgetTrust(ctx, "box|/gone|edit")
		if err == nil && !ok {
			err = errors.New("not remembered")
		}
		done <- err
	}()
	for range n + 1 {
		if err := <-done; err != nil {
			t.Fatalf("forget: %v", err)
		}
	}

	want := make([]string, n)
	for i := range want {
		want[i] = fmt.Sprintf("box|/p%02d|edit", i)
	}
	if got := storedTrust(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("kept %d kinds: %q, want %q", len(got), got, want)
	}
}

// Forgetting a kind while tasks.trust cannot be read is an error (the route answers 503) and keeps every kind.
func TestTrustForgetWithFailedReadKeepsTheList(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s := newServiceOn(t, newFakeHub(), st)
	s.trustKinds(ctx, []PlanTask{{Machine: "box", Cwd: "/a"}, {Machine: "box", Cwd: "/b"}})

	st.FailKey(trustSetting, errors.New("db blip"))
	if ok, err := s.forgetTrust(ctx, "box|/a|edit"); err == nil || ok {
		t.Fatalf("forget on a failed read: %v %v, want an error", ok, err)
	}
	st.FailKey(trustSetting, nil)

	want := []string{"box|/a|edit", "box|/b|edit"}
	if got := storedTrust(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("after a failed forget: %q, want %q", got, want)
	}
	if ok, err := s.forgetTrust(ctx, "box|/a|edit"); !ok || err != nil {
		t.Fatalf("forget: %v %v", ok, err)
	}
	if got, want := storedTrust(t, st), []string{"box|/b|edit"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the forget: %q, want %q", got, want)
	}
}

// A todo the user reopened is not closed again by the work before it, nor when that is not known (a receipt lost to
// a restart); a todo made by hand is never closed by the judge: in neither is the model asked.
func TestAutoFinishLeavesAReopenedTask(t *testing.T) {
	s, f := newTaskService(t)
	f.judge = `{"verdict":"done","reason":"做完了"}`
	reopened := time.Now().Add(-time.Minute)
	putTodo(s, Todo{ID: "todo_r", Title: "修", Origin: "conv1", ReopenedAt: &reopened, CreatedAt: reopened.Add(-time.Hour), Agents: []TodoAgent{{MachineID: "box", SessionID: "s9"}}})
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s9", Status: proto.StatusDone})
	f.setItems(proto.Item{Kind: proto.KindText, Role: "assistant", Text: "全部做完了，PR 已合并"})
	putTodo(s, Todo{ID: "todo_h", Title: "自己记的事", CreatedAt: reopened})
	s.autoFinishTask(todoNow(s, "todo_r"), reopened.Add(-time.Second), true)
	s.autoFinishTask(todoNow(s, "todo_r"), time.Time{}, false)
	s.autoFinishTask(todoNow(s, "todo_h"), time.Now(), true)
	if todoNow(s, "todo_r").DoneAt != nil || todoNow(s, "todo_h").DoneAt != nil || f.judged != 0 {
		t.Fatalf("closed: %+v %+v, %d judgments", todoNow(s, "todo_r"), todoNow(s, "todo_h"), f.judged)
	}
	// Work after the reopen is judged and delivered for review, not closed again (#5732).
	s.autoFinishTask(todoNow(s, "todo_r"), time.Now(), true)
	if got := todoNow(s, "todo_r"); got.DoneAt != nil || got.Check == nil || got.Check.Verdict != verdictDone || f.judged != 1 {
		t.Fatalf("not judged after new work: %+v, %d judgments", got, f.judged)
	}
}

// The agent of a task the supervisor accepted is sent more on its card and works again: the task is open again while
// again while it does, and the turn's end is followed as ever — cut off by the model service, an interrupted receipt; a
// finished one, a done receipt and a new delivery judgment, still without automatic closure (#5892, #5732).
func TestClosedTaskReopensWhenItsAgentWorksAgain(t *testing.T) {
	s, f := newTaskService(t)
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	todo := startedTask(t, s, f)
	ctx := context.Background()
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "设计稿写好了", 0)
	reportCleanFindings(t, s, todo)
	raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "做完了"})
	if _, err := s.runTool(ctx, "server", "conv1", "task_review", raw); err != nil {
		t.Fatalf("accept before more work: %v", err)
	}
	if _, ok := s.taskOf(ctx, "box", "s1"); ok {
		t.Fatal("a closed task still follows its agent")
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := s.routeToTask(ctx, "conv1", todo.ID, "Please continue with the remaining cases"); err != nil {
		t.Fatalf("send more after acceptance: %v", err)
	}
	agentTurn(s, f, proto.StatusWorking, "", 0)
	got := todoNow(s, todo.ID)
	if got.DoneAt != nil || got.ReopenedAt == nil || got.DoneBy != "" || got.DoneReason != "" {
		t.Fatalf("still closed while its agent works again: %+v", got)
	}
	if _, ok := s.taskOf(ctx, "box", "s1"); !ok {
		t.Fatal("the agent no longer counts for the task")
	}
	s.tasks.mu.Lock()
	noted := s.tasks.working[todo.ID].After(*got.ReopenedAt)
	s.tasks.mu.Unlock()
	if !noted {
		t.Fatal("the work is not noted after the reopen: the judge would not look at it")
	}

	lastReceipt := func() receiptBody {
		items, _, _ := s.feed(ctx, "conv1", time.Time{})
		var rb receiptBody
		_ = json.Unmarshal(items[len(items)-1].Body, &rb)
		if items[len(items)-1].Kind != feedReceipt {
			t.Fatalf("last feed item is %s, not a receipt", items[len(items)-1].Kind)
		}
		return rb
	}
	agentTurn(s, f, proto.StatusDone, "API Error: 503 upstream unavailable", 0)
	if rb := lastReceipt(); rb.State != "interrupted" {
		t.Fatalf("a cut-off turn of the reopened task: receipt = %+v", rb)
	}
	if todoNow(s, todo.ID).DoneAt != nil {
		t.Fatal("closed on a cut-off turn")
	}

	f.judge = `{"verdict":"done","reason":"做完了"}`
	time.Sleep(5 * time.Millisecond)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "总览出好了", 0)
	if rb := lastReceipt(); rb.State != "done" {
		t.Fatalf("a finished turn of the reopened task: receipt = %+v", rb)
	}
	if got := todoNow(s, todo.ID); got.DoneAt != nil || got.Check == nil || got.Check.Verdict != verdictDone {
		t.Fatalf("the work after the reopen is not judged: %+v", got)
	}
}

// Only a task the hub judged done or its supervisor accepted opens again, and only for an agent that still belongs to it: not
// a cancelled task or one the user closed (done by hand while its agent still started, #2954), not one whose start failed (that goes
// through Retry), not one the agent was released or dismissed from, and not when the agent works for an open todo now. An
// accepted one only when its conversation or supervisor sent the agent more since, whether or not its plan started the
// agent: any other turn of it is other work (#6726, #7539). The send goes through noteAgentSend, and its turn starts before
// the send returns: the task stays closed until the send's answer is in, and reopens then.
func TestWhichClosedTaskReopens(t *testing.T) {
	done := time.Now().Add(-time.Hour)
	released := done.Add(time.Minute)
	task := func(doneBy string, a TodoAgent) Todo {
		return Todo{ID: "todo_a", Title: "a", Origin: "conv1", CreatedAt: done, DoneAt: &done, DoneBy: doneBy, Agents: []TodoAgent{a}}
	}
	s1 := TodoAgent{MachineID: "box", SessionID: "s1"}
	failed := task(db.DoneByAuto, s1)
	failed.StartError = "no such launcher"
	accepted := task(db.DoneByReview, s1)
	accepted.Supervision = &Supervision{State: reviewAccepted}
	legacyCancelled := task(db.DoneByReview, s1)
	legacyCancelled.Supervision = &Supervision{State: reviewCancelled}
	handedOn := task(db.DoneByReview, s1) // its supervision moved to conv2
	handedOn.Supervision = &Supervision{Supervisor: "conv2", State: reviewAccepted}
	planned := task(db.DoneByReview, s1) // its plan started the agent
	planned.PlanID, planned.Supervision = "plan_1", &Supervision{State: reviewAccepted}
	for _, c := range []struct {
		name  string
		todos []Todo
		from  string // the conversation that last sent the agent text ("": none)
		early bool   // that send went before the acceptance
		// reopens: the turn opens it again
		reopens bool
		owner   string // "view": the owner has the agent's page open; "message": they messaged it just now (#6819)
	}{
		{"judged done", []Todo{task(db.DoneByAuto, s1)}, "", false, true, ""},
		{"accepted, its plan started the agent", []Todo{planned}, "", false, false, ""},
		{"accepted, its plan started the agent, its conversation sent more", []Todo{planned}, "conv1", false, true, ""},
		{"accepted, its plan started the agent, sent before the acceptance", []Todo{planned}, "conv1", true, false, ""},
		{"accepted, its plan started the agent, the owner chats on its page", []Todo{planned}, "", false, false, "view"},
		{"accepted, its plan started the agent, the owner just messaged it", []Todo{planned}, "", false, false, "message"},
		{"accepted, its plan started the agent, its conversation sent more while the owner looks", []Todo{planned}, "conv1", false, true, "view"},
		{"accepted, its plan started the agent, its conversation sent more while the owner messages it", []Todo{planned}, "conv1", false, true, "message"},
		{"accepted, the owner chats on its page", []Todo{accepted}, "", false, false, "view"},
		{"judged done, the owner chats on its page", []Todo{task(db.DoneByAuto, s1)}, "", false, true, "view"},
		{"reviewed, other work", []Todo{task(db.DoneByReview, s1)}, "", false, false, ""},
		{"accepted, other work", []Todo{accepted}, "", false, false, ""},
		{"accepted, its conversation sent more", []Todo{accepted}, "conv1", false, true, ""},
		{"reviewed, its conversation sent more", []Todo{task(db.DoneByReview, s1)}, "conv1", false, true, ""},
		{"accepted, its supervisor sent more", []Todo{handedOn}, "conv2", false, true, ""},
		{"accepted, another conversation sent", []Todo{accepted}, "conv9", false, false, ""},
		{"accepted, sent before the acceptance", []Todo{accepted}, "conv1", true, false, ""},
		{"cancelled", []Todo{task(db.DoneByCancelled, s1)}, "", false, false, ""},
		{"legacy cancelled", []Todo{legacyCancelled}, "", false, false, ""},
		{"closed by the user", []Todo{task("", s1)}, "", false, false, ""},
		{"start failed", []Todo{failed}, "", false, false, ""},
		{"released", []Todo{task(db.DoneByAuto, TodoAgent{MachineID: "box", SessionID: "s1", ReleasedAt: &released})}, "", false, false, ""},
		{"dismissed", []Todo{task(db.DoneByAuto, TodoAgent{MachineID: "box", SessionID: "s1", DismissedAt: &released})}, "", false, false, ""},
		{"works for an open todo", []Todo{task(db.DoneByAuto, s1), {ID: "todo_h", Title: "自己记的事", CreatedAt: done, Agents: []TodoAgent{s1}}}, "", false, false, ""},
		{"another agent", []Todo{task(db.DoneByAuto, TodoAgent{MachineID: "box", SessionID: "s2"})}, "", false, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			s, f := newTaskService(t)
			var note *agentSendNote
			noted := func() {
				var err error
				if note, err = s.noteAgentSend(ctx, c.from, "box", "s1", "", "More for it"); err != nil {
					t.Fatal(err)
				}
			}
			if c.from != "" && c.early { // sent while the task was open still
				noted()
			}
			for _, td := range c.todos {
				putTodo(s, td)
			}
			if c.from != "" && !c.early {
				noted()
			}
			switch c.owner {
			case "view":
				setTaskViewer(t, s, "box", "s1", true)
			case "message":
				s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
			}
			agentTurn(s, f, proto.StatusWorking, "", 0) // its turn starts before the send returns
			if note != nil {
				if got := todoNow(s, "todo_a"); got.DoneAt == nil {
					t.Fatalf("reopened before the send's answer was in: %+v", got)
				}
				note.sent(ctx, nil)
			}
			got := todoNow(s, "todo_a")
			if reopened := got.DoneAt == nil && got.ReopenedAt != nil; reopened != c.reopens {
				t.Fatalf("reopened = %v, want %v: %+v", reopened, c.reopens, got)
			}
		})
	}
}

// An accepted task whose agent goes on with other work stays accepted (#6726): a turn nobody sent it, and one another
// conversation's agent_send started, leave it closed; its own conversation's agent_send, or the owner's message on its
// card (routeToTask), open it again.
func TestAcceptedTaskReopensOnlyForItsOwnWork(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	const sid = "s1abcdef"
	turn := func(state string) {
		status := proto.StatusIdle
		if state == proto.StateWorking {
			status = proto.StatusWorking
		}
		f.setSessions("box", proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: status, State: state, UpdatedAt: time.Now()})
		if state == proto.StateWorking {
			s.taskWorking(ctx, "box", sid, startRow{})
		}
	}
	accept := func() {
		done := time.Now()
		putTodo(s, Todo{ID: "todo_a", Title: "写方案", Origin: "conv1", CreatedAt: done.Add(-time.Hour), DoneAt: &done,
			DoneBy: db.DoneByReview, Supervision: &Supervision{Supervisor: "conv1", State: reviewAccepted},
			Agents: []TodoAgent{{MachineID: "box", SessionID: sid}}})
		s.todos.mu.Lock()
		delete(s.todos.activeBySession, [2]string{"box", sid}) // closed again: as setTodoRow does
		s.todos.mu.Unlock()
		turn(proto.StateIdle)
		time.Sleep(5 * time.Millisecond)
	}
	open := func() bool { return todoNow(s, "todo_a").DoneAt == nil }
	send := func(from, text string) {
		t.Helper()
		if _, err := runJSON(t, s, from, "agent_send", map[string]any{"machine": "box", "session_id": sid, "text": text}); err != nil {
			t.Fatalf("agent_send from %s: %v", from, err)
		}
	}

	accept()
	turn(proto.StateWorking) // its own timer, a message from another session, the owner in its own session
	if open() {
		t.Fatal("a turn nobody sent for the task reopened it")
	}
	turn(proto.StateIdle)
	send("conv7", "顺便看下 520 的盯盘")
	turn(proto.StateWorking)
	if open() {
		t.Fatal("another conversation's agent_send reopened it")
	}
	turn(proto.StateIdle)
	send("conv1", "第三节再补一张表")
	turn(proto.StateWorking)
	if got := todoNow(s, "todo_a"); got.DoneAt != nil || got.ReopenedAt == nil {
		t.Fatalf("its own conversation's agent_send did not reopen it: %+v", got)
	}

	accept()
	turn(proto.StateIdle)
	if _, err := s.routeToTask(ctx, "conv1", "todo_a", "结论那段再短一点"); err != nil {
		t.Fatalf("the owner's message on the card: %v", err)
	}
	turn(proto.StateWorking)
	if !open() {
		t.Fatal("the owner's message on its card did not reopen it")
	}
}

// A task's line in the snapshot follows its agent as the cards do (#1583): the step of one that has only run tools
// and said nothing, its words and step while it works, its words once it stopped, and its running subagents on top
// of its own progress, never instead of it.
func TestSnapshotTaskFollowsTheAgent(t *testing.T) {
	now := time.Date(2026, 11, 4, 11, 52, 0, 0, time.UTC)
	todo := Todo{ID: "todo_1", Title: "hub 重启无感"}
	started := now.Add(-3*time.Minute - 10*time.Second)
	lead := proto.Session{MachineID: "mac-a", SessionID: "b00502b8-82a3", State: proto.StateWorking, UpdatedAt: now,
		Activity: "在跑测试", ActivityAt: &started}

	got := snapshotTask(todo, "working", []proto.Session{lead}, now)
	if got.Last != "" || got.Doing != "在跑测试" || got.DoingFor != "3 分钟" || got.Session != "b00502b8" {
		t.Fatalf("tools only, no words: %+v", got)
	}

	lead.LastText = "已建 issue 并认领，\n两个只读子任务在调查"
	lead.Subagents = []proto.Subagent{
		{ID: "a1", Description: "Hub children lifecycle survey", Running: true, LastText: "子任务的话"},
		{ID: "a2", Description: "Client reconnect survey", Running: true},
		{ID: "a3", Description: "早就做完的", Running: false},
	}
	got = snapshotTask(todo, "working", []proto.Session{lead}, now)
	if got.Last != "已建 issue 并认领， 两个只读子任务在调查" || got.Doing != "在跑测试" ||
		!reflect.DeepEqual(got.Subagents, []string{"Hub children lifecycle survey", "Client reconnect survey"}) {
		t.Fatalf("with subagents: %+v", got)
	}
	golden(t, "assistant_snapshot.tasks", prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC",
		Tasks: []prompts.SnapshotTask{
			snapshotTask(Todo{ID: "todo_2", Title: "只跑工具"}, "working", []proto.Session{{MachineID: "mac-a",
				SessionID: "c1", State: proto.StateWorking, UpdatedAt: now, Activity: "在读 tasks.go", ActivityAt: &started}}, now),
			got,
		}}))
	// #2935, #11261: a run in the background shows on its task row (whose turn ended to wait for it), while the Agents
	// section keeps only the working count.
	wfLead := proto.Session{MachineID: "mac-a", SessionID: "d4a7f6ff-4a9b", State: proto.StateWorking, UpdatedAt: now,
		LastText: "审计在后台跑，等结果", Workflows: []proto.Workflow{
			{TaskID: "w1", Name: "parity-audit", Running: true, Status: proto.WorkflowRunning, Phases: []string{"Audit", "Verify"},
				Phase: "Verify", PhaseIndex: 2, AgentsStarted: 185, AgentsDone: 169, StartedAt: now.Add(-14 * time.Minute)},
			{TaskID: "w0", Name: "早就停了的", Status: proto.WorkflowKilled},
		}}
	wfTask := snapshotTask(Todo{ID: "todo_3", Title: "各端对齐审计"}, "working", []proto.Session{wfLead}, now)
	if len(wfTask.Workflows) != 1 || wfTask.Workflows[0].For != "14 分钟" {
		t.Fatalf("task workflows: %+v", wfTask.Workflows)
	}
	golden(t, "assistant_snapshot.workflows", prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC",
		Working: []prompts.SnapshotAgent{{Label: "各端对齐审计"}}, Tasks: []prompts.SnapshotTask{wfTask}}))
	linked := got
	linked.Link = todoLink("https://hub.example.com", "todo_1")
	golden(t, "assistant_snapshot.links", prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC",
		Needs: []prompts.SnapshotAgent{{Label: "修 CI", Machine: "mac-a", Session: "b00502b8", Line: "要你批准推送",
			Link: sessionLink("https://hub.example.com", "mac-a", "b00502b8-82a3", false)}},
		Tasks: []prompts.SnapshotTask{linked},
		Unaccepted: []prompts.SnapshotAccept{{Title: "飞书机器人任务进展", Verdict: "✅ 做完了：已部署，按下面验收", Changed: "多了任务进展开关",
			Link: "https://hub.example.com/settings?tab=feishu", Since: now.Add(-24 * time.Hour)},
			{Title: "调研能不能直连", Verdict: "⛔ 做不了：对方接口不对外开放", Link: "https://hub.example.com/s/box/s1", Since: now}},
		UnacceptedTotal: 3}))
	// The calendar only carries the meetings still to come: a review in the evening must not read an empty one as a day
	// without meetings (#4596), so the line says what it leaves out.
	golden(t, "assistant_snapshot.calendar", prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC",
		Calendar: &prompts.SnapshotCalendar{Events: []prompts.SnapshotEvent{
			{Start: now.Add(time.Hour), End: now.Add(90 * time.Minute), Title: "方案评审"},
			{Start: now.Add(3 * time.Hour), End: now.Add(4 * time.Hour), Title: "发布会"}}}}))

	lead.State, lead.Subagents = proto.StateUnread, nil
	if got = snapshotTask(todo, "unread", []proto.Session{lead}, now); got.Doing != "" || got.DoingFor != "" || got.Last == "" {
		t.Fatalf("stopped: its words, not the step it stopped on: %+v", got)
	}
}

// A task with several agents is shown with the one its state is about (#4192): "waiting for the user" names the agent that waits for
// the user and what it said, not another one that moved later; so do "interrupted", "done" and "in progress". Stopped: the latest.
func TestSnapshotTaskShowsTheAgentItsStateIsAbout(t *testing.T) {
	now := time.Date(2026, 11, 6, 21, 0, 0, 0, time.UTC)
	todo := Todo{ID: "todo_1", Title: "两台电脑一起改"}
	asking := proto.Session{MachineID: "mac-a", SessionID: "aaaa1111-0001", State: proto.StateNeedsYou, PendingInteractions: 1,
		UpdatedAt: now.Add(-10 * time.Minute), LastText: "要不要把旧接口一起删掉？"}
	cut := proto.Session{MachineID: "mac-a", SessionID: "cccc3333-0003", State: proto.StateIdle, TurnError: "API Error: 529 overloaded",
		UpdatedAt: now.Add(-8 * time.Minute), LastText: "API Error: 529 overloaded"}
	finished := proto.Session{MachineID: "mac-b", SessionID: "dddd4444-0004", State: proto.StateUnread,
		UpdatedAt: now.Add(-6 * time.Minute), LastText: "PR 开好了"}
	busy := proto.Session{MachineID: "mac-b", SessionID: "eeee5555-0005", State: proto.StateWorking,
		UpdatedAt: now.Add(-4 * time.Minute), LastText: "在跑测试"}
	seen := proto.Session{MachineID: "mac-b", SessionID: "bbbb2222-0002", State: proto.StateIdle,
		UpdatedAt: now.Add(-time.Minute), LastText: "已经提交了"}
	// Waits for the user too, longer: the newer of the two stands for the task.
	older := proto.Session{MachineID: "mac-a", SessionID: "ffff6666-0006", State: proto.StateNeedsYou, PendingInteractions: 1,
		UpdatedAt: now.Add(-20 * time.Minute), LastText: "先确认一下分支"}

	for _, c := range []struct {
		name   string
		agents []proto.Session
		state  string
		want   proto.Session
	}{
		{"needs you", []proto.Session{asking, cut, finished, busy, seen}, "needs_you", asking},
		{"needs you, two waiting", []proto.Session{older, asking, seen}, "needs_you", asking},
		{"interrupted", []proto.Session{cut, finished, busy, seen}, "interrupted", cut},
		{"unread", []proto.Session{finished, busy, seen}, "unread", finished},
		{"working", []proto.Session{busy, seen}, "working", busy},
		{"stopped", []proto.Session{asking, seen}, "followup", seen},
	} {
		if c.state == "followup" { // the agents as they were, all stopped now
			c.agents[0].State, c.agents[0].PendingInteractions = proto.StateIdle, 0
		}
		if st := taskState(todo, c.agents); st != c.state {
			t.Fatalf("%s: state %s, want %s", c.name, st, c.state)
		}
		got := snapshotTask(todo, c.state, c.agents, now)
		if got.Session != short(c.want.SessionID) || got.Machine != c.want.MachineID || got.Last != c.want.LastText {
			t.Fatalf("%s: shown with %s/%s %q, want %s/%s %q", c.name, got.Machine, got.Session, got.Last, c.want.MachineID, short(c.want.SessionID), c.want.LastText)
		}
	}
}

// The snapshot's links are the web app's own routes (web/src/lib/router.ts), on the hub's public_url; none without
// one (#2194).
func TestSnapshotLinks(t *testing.T) {
	web := "https://hub.example.com"
	for _, c := range []struct{ got, want string }{
		{sessionLink(web, "mac-a", "b00502b8-82a3", false), web + "/s/mac-a/b00502b8-82a3"},
		{sessionLink(web, "mac a", "x/y", false), web + "/s/mac%20a/x%2Fy"},
		{sessionLink(web, "mac-a", "c1", true), web + "/persona/c1"},
		{todoLink(web, "todo_1"), web + "/todos/todo_1"},
		{todoLink(web, "a b"), web + "/todos/a%20b"},
		{sessionLink("", "mac-a", "c1", false), ""},
		{todoLink("", "todo_1"), ""},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

// A task the user asked for themselves starts without the card's "Start" while start_requested_tasks is on (the
// default, #2559); one the assistant came up with still waits, and with the setting off the asked-for one waits too.
func TestTaskPlanStartsWhatTheUserAskedFor(t *testing.T) {
	plan := func(requested bool) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"title": "修登录崩溃", "prompt": "iPad 横屏时登录页崩溃，修好并补测试", "machine": "box", "cwd": "/code/app",
			"readonly": false, "permission": "bypassPermissions", "user_requested": requested, "why": "这个仓库最近在 box 上",
			"model_aliases": map[string]string{"haiku_model": "vendor/fast"},
		}}})
		return raw
	}

	s, f := newTaskService(t)
	seedVerifiedOwnerTurn(t, s, f, s.mainMachine(context.Background()), "conv1", "修登录崩溃")
	if !s.startRequestedTasks(context.Background()) {
		t.Fatal("start_requested_tasks should be on by default")
	}
	res, err := s.toolTaskPlan(context.Background(), "conv1", plan(true))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "Queued 1 task(s) for dispatch without asking") {
		t.Fatalf("result = %q", res)
	}
	waitFor(t, "the agent to start", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.starts) == 1 })

	s2, f2 := newTaskService(t)
	seedVerifiedOwnerTurn(t, s2, f2, s2.mainMachine(context.Background()), "conv1", "修登录崩溃")
	f.mu.Lock()
	aliases, _ := json.Marshal(f.starts[0]["model_aliases"])
	f.mu.Unlock()
	if string(aliases) != `{"haiku_model":"vendor/fast"}` {
		t.Fatalf("node aliases: %s", aliases)
	}
	if res, err := s2.toolTaskPlan(context.Background(), "conv1", plan(false)); err != nil || !strings.Contains(res, "nothing has started") {
		t.Fatalf("an inferred task: %q %v", res, err)
	}
	// One inferred task keeps the whole plan waiting.
	mixed, _ := json.Marshal(map[string]any{"tasks": []map[string]any{
		{"title": "修登录崩溃", "prompt": "修", "machine": "box", "cwd": "/code/app", "permission": "bypassPermissions", "user_requested": true, "why": "-"},
		{"title": "顺便升级依赖", "prompt": "升级", "machine": "box", "cwd": "/code/app", "permission": "bypassPermissions", "user_requested": false, "why": "-"},
	}})
	if res, err := s2.toolTaskPlan(context.Background(), "conv1", mixed); err != nil || !strings.Contains(res, "nothing has started") {
		t.Fatalf("a mixed plan: %q %v", res, err)
	}

	setSettings(t, s2, func(v *Settings) { off := false; v.StartRequestedTasks = &off })
	if res, err := s2.toolTaskPlan(context.Background(), "conv1", plan(true)); err != nil || !strings.Contains(res, "nothing has started") {
		t.Fatalf("with the setting off: %q %v", res, err)
	}
	waitFor(t, "the start reservation to settle", func() bool { return s2.taskStarting.Load() == 0 })
	f2.mu.Lock()
	defer f2.mu.Unlock()
	if len(f2.starts) != 0 {
		t.Fatalf("%d agents started without the user", len(f2.starts))
	}
}

// A task the user finishes while its agent is still starting (a busy machine takes minutes, #1396) stays done: no
// start error over it, the agent that did start stays in the task — so the close loop (tasks_close.go) retires it
// instead of it working for no task at all (#2954).
func TestTaskFinishedWhileItsAgentStarts(t *testing.T) {
	ctx := context.Background()
	s, f := newTaskService(t)
	todo, err := s.createTodo(ctx, "修登录崩溃", "修好并补测试", "conv1", "plan_x")
	if err != nil {
		t.Fatal(err)
	}
	// "Done", tapped while the start is on its way: PATCH /api/v1/todos/{id} {"done":true}.
	done := time.Now().UTC()
	if _, ok := s.applyTodoRow(ctx, todo.ID, db.TodoRow{ID: todo.ID, Title: todo.Title, Notes: todo.Notes,
		CreatedAt: todo.CreatedAt, UpdatedAt: done, DoneAt: &done}, nil); !ok {
		t.Fatal("applyTodoRow")
	}
	// ... and the start finishes after it.
	s.startPlanTask("plan_x", "conv1", 0, PlanTask{Title: todo.Title, Prompt: "修好并补测试", Machine: "box",
		Cwd: "/code/app", Permission: "bypassPermissions", TodoID: todo.ID}, false)

	starts := len(startsOf(f))
	if starts != 1 {
		t.Fatalf("session.start calls = %d", starts)
	}
	got := todoNow(s, todo.ID)
	if got.DoneAt == nil || !got.DoneAt.Equal(done) {
		t.Fatalf("the task the user finished is not done any more: %v", got.DoneAt)
	}
	if got.StartError != "" {
		t.Fatalf("the task the user finished shows a start error: %q", got.StartError)
	}
	if st := taskState(got, nil); st != "done" {
		t.Fatalf("the task the user finished reads as %q", st)
	}
	if len(got.Agents) != 1 || got.Agents[0].SessionID != "s1" || got.Agents[0].MachineID != "box" || got.Agents[0].ReleasedAt != nil {
		t.Fatalf("the agent that started is not kept in the task: %+v", got.Agents)
	}

	// "Retry" would reopen the task the user finished: it is not a failed start, so it is refused.
	if _, err := s.retryTask(ctx, todo.ID); !errors.Is(err, errTaskNotRetryable) {
		t.Fatalf("retry answered %v", err)
	}
	if got := todoNow(s, todo.ID); got.DoneAt == nil {
		t.Fatalf("retry reopened the task the user finished")
	}

	// The agent that started is a done task's agent: once still, the close loop retires it.
	shorten(t, &taskCloseIdle, 0)
	f.setSessions("box", idleAgent(time.Now().Add(-time.Hour)))
	s.closeDoneTaskAgents(ctx, taskCloseRefused{}, doneSeen{})
	if got := f.retires(); len(got) != 1 || got[0] != "s1" {
		t.Fatalf("the agent that started is not retired: %v", got)
	}
}

// A task that ended several stretches of work overnight has several receipts: the "Today" card lists it once, by its
// latest receipt, and not as done when that one says it was cut off afterwards.
func TestTodayCardListsEachTaskOnce(t *testing.T) {
	s, _ := newTaskService(t)
	ctx := context.Background()
	for _, r := range []struct {
		ref   string
		state string
	}{{"todo_a", "done"}, {"todo_a", "done"}, {"todo_b", "done"}, {"todo_b", "interrupted"}, {"todo_c", "done"}} {
		if _, err := s.appendFeed(ctx, "conv1", feedReceipt, r.ref, receiptBody{Title: r.ref, State: r.state}); err != nil {
			t.Fatal(err)
		}
	}
	it, _, err := s.ensureToday(ctx, "conv1")
	if err != nil {
		t.Fatal(err)
	}
	var body todayBody
	_ = json.Unmarshal(it.Body, &body)
	var ids []string
	for _, d := range body.Done {
		ids = append(ids, d.ID.String())
	}
	if strings.Join(ids, ",") != "todo_a,todo_c" {
		t.Fatalf("done = %v, want each finished task once (todo_b was cut off after)", ids)
	}
}

// A task whose agent stopped with the work unfinished has a done receipt but an open todo: not listed as done (#6153).
func TestTodayCardListsOnlyFinishedTasks(t *testing.T) {
	s, f := newTaskService(t)
	open := startedTask(t, s, f)
	ctx := context.Background()
	if _, err := s.appendFeed(ctx, "conv1", feedReceipt, open.ID, receiptBody{Title: open.Title, State: "done"}); err != nil {
		t.Fatal(err)
	}
	it, _, err := s.ensureToday(ctx, "conv1")
	if err != nil {
		t.Fatal(err)
	}
	var body todayBody
	_ = json.Unmarshal(it.Body, &body)
	if len(body.Done) != 0 {
		t.Fatalf("done = %+v, want nothing: the todo is still open", body.Done)
	}
}

// A start that uses up all its time (a busy machine's shell never ran claude) still ends the task: recording the
// failure gets its own time. On the start's spent context the store refused the write and the task showed "starting" with
// no agent for ever (#4510).
func TestTaskStartTimingOutStillEndsTheTask(t *testing.T) {
	shorten(t, &taskStartTimeout, 300*time.Millisecond)
	shortTaskStartAdopt(t) // #6540: reconcile, then fail at once
	todoStores(t, func(t *testing.T, _ *todoEnv, database *db.DB) {
		ctx := context.Background()
		f := newFakeHub()
		f.sessions["box"] = nil
		f.settings = &Settings{Timezone: "Asia/Shanghai"}
		f.slowStart = true
		s := newStorelessService(t, f)
		if database != nil {
			s = newServiceOn(t, f, database)
		}
		todo, err := s.createTodo(ctx, "清理旧名字", "全仓清理", "conv1", "plan_x")
		if err != nil {
			t.Fatal(err)
		}
		s.startPlanTask("plan_x", "conv1", 0, PlanTask{Title: todo.Title, Prompt: "全仓清理", Machine: "box", Cwd: "/code/app",
			Permission: "bypassPermissions", TodoID: todo.ID}, false)
		got := todoNow(s, todo.ID)
		if got.DoneAt == nil || !strings.Contains(got.StartError, "deadline") {
			t.Fatalf("the timed-out start left the task open: done %v, error %q", got.DoneAt, got.StartError)
		}
		if database != nil {
			row, err := database.GetTodo(ctx, todo.ID)
			if err != nil || row == nil || row.DoneAt == nil || row.StartError == "" {
				t.Fatalf("the store did not record the failed start: %+v %v", row, err)
			}
		}
	})
}

// gatedPlanStore holds each read of a started plan until all n writers of its tasks have come: n reads held together
// (writers that do not lock the plan, each about to write back a copy without the others' fields), or every writer not
// through yet holding or waiting on the plan's lock (patchPlanTask). Either way the writes overlap as much as they can.
type gatedPlanStore struct {
	*profileTaskStore
	s        *Service
	mu       sync.Mutex
	n        int // the reads to hold (0: none)
	reading  int // held now
	released int // let through
	timedOut bool
	// writeBackOnly makes the barrier count only the read-modify-write reads inside
	// (*Service).patchPlanTask. Since #22095 the start path also reads the plan once
	// through taskOriginAndGuestFor before launching; that unlocked facts lookup is not
	// one of the overlapping writers the rendezvous exists to synchronize.
	writeBackOnly bool
	// then runs once, right after the next read of a started plan: another writer landing before the reader writes.
	then func(id string)
}

func newGatedPlanStore() *gatedPlanStore {
	return &gatedPlanStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
}

// hold makes the next n reads of a started plan wait for each other (gatedPlanStore).
func (st *gatedPlanStore) hold(n int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.n, st.reading, st.released, st.timedOut = n, 0, 0, false
}

// done is whether all the held reads were let through, and whether one of them waited in vain.
func (st *gatedPlanStore) done() (bool, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.released >= st.n, st.timedOut
}

func (st *gatedPlanStore) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	row, err := st.profileTaskStore.TaskPlan(ctx, id)
	if err != nil || row.State != planStarted {
		return row, err
	}
	// The barrier rendezvous is meant to overlap the four writers' read-modify-write
	// reads inside patchPlanTask. Other reads of the same started plan are legitimate
	// read-only lookups (since #22095 the start defaults load the plan through
	// taskOriginAndGuestFor before launching); counting them consumes barrier slots
	// and makes the rendezvous time out even though every writer arrives.
	if st.writeBackOnly && !calledFromPatchPlanWrite() {
		return row, nil
	}
	st.mu.Lock()
	then, held := st.then, st.reading+st.released < st.n
	st.then = nil
	if held {
		st.reading++
	}
	st.mu.Unlock()
	if then != nil {
		then(id)
	}
	if !held {
		return row, nil
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) { // sleep-ok: polls the plan lock's waiter count, which nothing signals, until the deadline
		st.mu.Lock()
		left, late := st.n-st.released, time.Now().After(deadline)
		if st.reading >= left || st.s.tasks.planEdits.waiting(id) >= left || late {
			st.timedOut = st.timedOut || late
			st.reading--
			st.released++
			st.mu.Unlock()
			return row, nil
		}
		st.mu.Unlock()
	}
}

// calledFromPatchPlanWrite reports whether the current TaskPlan read runs inside
// (*Service).patchPlanTask's loadPlan read-modify-write path. The frame walk is
// test-only synchronization bookkeeping; patchPlanTask is a large non-inlined method.
func calledFromPatchPlanWrite() bool {
	pc := make([]uintptr, 32)
	n := runtime.Callers(0, pc)
	frames := runtime.CallersFrames(pc[:n])
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, "(*Service).patchPlanTask") {
			return true
		}
		if !more {
			return false
		}
	}
}

// setTask changes task i of plan id as another writer would, past the assistant.
func (st *gatedPlanStore) setTask(id string, i int, change func(*PlanTask)) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	row := st.plans[id]
	p := planFromRow(row)
	change(&p.Tasks[i])
	row.Tasks, _ = json.Marshal(p.Tasks)
	st.plans[id] = row
}

// startTogetherHub is a fake hub whose machines answer no session.start until n have come: starts that fail together,
// each past the launcher's health check before the first failure counts against it. It keeps the last plan the apps
// were told of.
type startTogetherHub struct {
	*fakeHub
	mu       sync.Mutex
	n, came  int
	all      chan struct{} // closed when n came
	lastPlan *TaskPlan
	planSeen chan struct{} // closed again by each task_plan notification
}

func (h *startTogetherHub) lastTold() *TaskPlan {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastPlan
}

func (h *startTogetherHub) planComplete(p *TaskPlan) bool {
	if p == nil {
		return false
	}
	for _, task := range p.Tasks {
		if task.Error == "" {
			return false
		}
	}
	return true
}

func (h *startTogetherHub) Broadcast(ctx context.Context, b Broadcast) {
	var ev struct {
		Type string    `json:"type"`
		Plan *TaskPlan `json:"plan"`
	}
	if json.Unmarshal(b.Message, &ev) == nil && ev.Type == "task_plan" {
		h.mu.Lock()
		h.lastPlan = ev.Plan
		seen := h.planSeen
		h.planSeen = make(chan struct{})
		h.mu.Unlock()
		if seen != nil {
			close(seen)
		}
	}
	h.fakeHub.Broadcast(ctx, b)
}

func (h *startTogetherHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == DeviceSessionStart {
		h.mu.Lock()
		if h.came++; h.came == h.n {
			close(h.all)
		}
		h.mu.Unlock()
		select {
		case <-h.all:
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	return h.fakeHub.DeviceCall(ctx, p)
}

// planTasks is a plan of n read-only tasks on box, task i titled "task i".
func planTasks(n int) json.RawMessage {
	var tasks []map[string]any
	for i := range n {
		tasks = append(tasks, map[string]any{"title": fmt.Sprintf("task %d", i), "prompt": fmt.Sprintf("look at part %d", i),
			"machine": "box", "cwd": "/code/app", "readonly": true})
	}
	raw, _ := json.Marshal(map[string]any{"tasks": tasks})
	return raw
}

// storedPlan is the one plan st has.
func storedPlan(t *testing.T, st *gatedPlanStore) *TaskPlan {
	t.Helper()
	st.planMu.Lock()
	defer st.planMu.Unlock()
	if len(st.plans) != 1 {
		t.Fatalf("%d plans", len(st.plans))
	}
	for _, row := range st.plans {
		return planFromRow(row)
	}
	return nil
}

// Tasks of one plan whose starts fail together each keep their error, with its code for the card's remedy: each failed
// start wrote back the plan it read before the others wrote theirs, so only the last one's error stayed (#2192).
func TestPlanTasksFailingTogetherAllKeepTheirError(t *testing.T) {
	const n = 4
	st := newGatedPlanStore()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	f.failStart = &rpc.Error{Code: proto.CodeLauncherMissing, Message: "terminal has no launcher", Data: json.RawMessage(`{"where":"terminal","launcher":"work"}`)}
	h := &startTogetherHub{fakeHub: f, n: n, all: make(chan struct{})}
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))
	st.s = s
	st.hold(n)
	if _, err := s.toolTaskPlan(context.Background(), "conv1", planTasks(n)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "every start's failure to be written", func() bool {
		done, _ := st.done()
		// A launch can have passed the read barrier and still be about to record its start error.
		return done && s.tasks.planEdits.len() == 0 && s.taskStarting.Load() == 0
	})
	if _, timedOut := st.done(); timedOut {
		t.Fatal("the plan's writers did not all come")
	}
	// The last writer releases the plan lock only after its broadcast returns: wait for that final notification too.
	var told *TaskPlan
	for !h.planComplete(h.lastTold()) {
		h.mu.Lock()
		seen := h.planSeen
		h.mu.Unlock()
		select {
		case <-seen:
		case <-time.After(10 * time.Second):
			t.Fatalf("the apps did not receive the complete failed plan: %+v", h.lastTold())
		}
	}
	told = h.lastTold()
	for what, p := range map[string]*TaskPlan{"stored": storedPlan(t, st), "told to the apps last": told} {
		if p == nil || len(p.Tasks) != n {
			t.Fatalf("%s plan: %+v", what, p)
		}
		for i, task := range p.Tasks {
			if task.TodoID == "" || task.Error == "" || task.ErrorCode != proto.CodeLauncherMissing || task.ErrorArgs["launcher"] != "work" {
				t.Errorf("%s plan: task %d lost its start error: %+v", what, i, task)
			}
		}
	}
}

// Tasks moved to another machine and their plan's other tasks failing to start at the same time all keep what they
// recorded: where the moved ones run and why the others did not start (#2192).
func TestPlanTaskMovesAndFailuresAllStay(t *testing.T) {
	const n = 4
	ctx := context.Background()
	st := newGatedPlanStore()
	// The two start goroutines also read the plan once in taskOriginAndGuestFor
	// (#22095) before launching; the barrier must rendezvous only the four
	// patchPlanTask write-back reads that overlap the plan lock.
	st.writeBackOnly = true
	s, f := newTaskServiceOn(t, st)
	st.s = s
	f.failStart = errors.New("Failed to authenticate")
	p := &TaskPlan{ID: "plan_rmw", Conversation: "conv1", State: planStarted, CreatedAt: time.Now().UTC()}
	for i := range n {
		todo, err := s.createTodo(ctx, fmt.Sprintf("task %d", i), "look", p.Conversation, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		p.Tasks = append(p.Tasks, PlanTask{Title: todo.Title, Prompt: "look", Machine: "box", Cwd: "/code/app", Readonly: true, TodoID: todo.ID})
	}
	if err := s.savePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	st.hold(n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if i%2 == 0 { // moved: where it runs now
				s.updatePlanTask(ctx, p.ID, i, PlanTask{Machine: fmt.Sprintf("mac%d", i), Cwd: "/work", Why: "box is busy"})
				return
			}
			s.startPlanTask(p.ID, p.Conversation, i, p.Tasks[i], false)
		})
	}
	wg.Wait()
	if _, timedOut := st.done(); timedOut {
		t.Fatal("the plan's writers did not all come")
	}
	for i, task := range storedPlan(t, st).Tasks {
		switch {
		case i%2 == 0 && (task.Machine != fmt.Sprintf("mac%d", i) || task.Cwd != "/work" || task.Error != ""):
			t.Errorf("moved task %d: %+v", i, task)
		case i%2 == 1 && (task.Machine != "box" || !strings.Contains(task.Error, "Failed to authenticate")):
			t.Errorf("failed task %d: %+v", i, task)
		}
	}
	if s.tasks.planEdits.len() != 0 {
		t.Fatalf("%d plan locks kept", s.tasks.planEdits.len())
	}
}

// A retried task clears only its own error on the plan card: what another task of the plan recorded while the retry
// looked up the machine and reopened the todo stays. The retry wrote back the plan as it had read it (#2192).
func TestRetryKeepsWhatTheOtherTasksRecorded(t *testing.T) {
	ctx := context.Background()
	st := newGatedPlanStore()
	s, f := newTaskServiceOn(t, st)
	st.s = s
	f.failStart = &rpc.Error{Code: "open_elsewhere", Message: "open elsewhere"} // not held against the launcher: the retry goes
	if _, err := s.toolTaskPlan(ctx, "conv1", planTasks(2)); err != nil {
		t.Fatal(err)
	}
	var p *TaskPlan
	waitFor(t, "both starts to fail", func() bool {
		p = storedPlan(t, st)
		for _, task := range p.Tasks {
			if task.Error == "" || todoNow(s, task.TodoID).StartError == "" {
				return false
			}
		}
		return s.tasks.planEdits.len() == 0
	})
	f.setFailStart(nil)
	st.mu.Lock()
	st.then = func(id string) {
		st.setTask(id, 1, func(task *PlanTask) { task.Error = "open elsewhere again" })
	}
	st.mu.Unlock()
	if _, err := s.retryTask(ctx, p.Tasks[0].TodoID); err != nil {
		t.Fatal(err)
	}
	if got := storedPlan(t, st).Tasks; got[0].Error != "" || got[1].Error != "open elsewhere again" {
		t.Fatalf("retried task's error %q, the other task's %q", got[0].Error, got[1].Error)
	}
	waitFor(t, "the retried agent", func() bool { return len(todoNow(s, p.Tasks[0].TodoID).Agents) == 1 })
}

// A plan card in the main conversation waiting for the user's "Start" has no todo yet, so nothing else in the snapshot
// shows it: the snapshot lists it, so the morning brief brings it up (#4453). A started plan, and one from another
// conversation, are not listed.
func TestSnapshotListsPlansWaitingToStart(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main1", "box" })
	_ = f
	if _, err := s.toolTaskPlan(ctx, "main1", planArgs(false)); err != nil { // edits code: waits for "Start"
		t.Fatal(err)
	}
	if _, err := s.toolTaskPlan(ctx, "conv1", planArgs(false)); err != nil { // another conversation's
		t.Fatal(err)
	}
	loc := s.location(ctx)
	plans, total := s.snapshotPlans(ctx, loc, time.Now())
	if total != 1 || len(plans) != 1 || plans[0].Tasks != 1 || len(plans[0].Titles) != 1 || plans[0].Titles[0] != "修登录崩溃" {
		t.Fatalf("plans waiting: %+v (%d)", plans, total)
	}
	text := prompts.RenderSnapshot(prompts.Snapshot{Now: time.Now().In(loc), Zone: loc.String(), Plans: plans, PlansTotal: total})
	if !strings.Contains(text, "等用户点「开始」的计划") || !strings.Contains(text, "修登录崩溃") {
		t.Fatalf("snapshot: %s", text)
	}
	// Started: it is a task now, no longer a card waiting.
	items, ps, _ := s.feed(ctx, "main1", time.Time{})
	for _, it := range items {
		if it.Kind == feedPlan {
			if _, err := s.startPlan(ctx, ps[it.Ref].ID, nil, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	if plans, total := s.snapshotPlans(ctx, loc, time.Now()); total != 0 || len(plans) != 0 {
		t.Fatalf("a started plan is not waiting: %+v", plans)
	}
}

// The conversation that put up a plan card withdraws it while nothing of it has started (#6739): with a reason, kept as
// a work event; the card no longer waits for Start, and the snapshot no longer lists it. Another conversation's plan, an
// empty reason, an unknown plan, and one already started or withdrawn are refused, and nothing changes.
func TestTaskPlanWithdraw(t *testing.T) {
	s, _ := newTaskService(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main1", "box" })
	plan := func() string {
		t.Helper()
		if _, err := s.toolTaskPlan(ctx, "main1", planArgs(false)); err != nil { // edits code: waits for "Start"
			t.Fatal(err)
		}
		items, _, _ := s.feed(ctx, "main1", time.Time{})
		return items[len(items)-1].Ref
	}
	withdraw := func(self, id, reason string) (string, error) {
		return runJSON(t, s, self, "task_plan_withdraw", map[string]any{"plan_id": id, "reason": reason})
	}
	state := func(id string) string {
		p, err := s.loadPlan(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return p.State
	}
	id := plan()
	loc := s.location(ctx)
	if plans, _ := s.snapshotPlans(ctx, loc, time.Now()); len(plans) != 1 || plans[0].ID != id ||
		!strings.Contains(prompts.RenderSnapshot(prompts.Snapshot{Now: time.Now().In(loc), Zone: loc.String(), Plans: plans,
			PlansTotal: 1}), "（"+id+"）") {
		t.Fatalf("the snapshot does not name plan %s: %+v", id, plans)
	}
	for _, c := range []struct{ name, self, id, reason string }{
		{"another conversation's", "conv1", id, "别处做完了"},
		{"no reason", "main1", id, "  "},
		{"unknown plan", "main1", "plan_nope", "别处做完了"},
	} {
		if _, err := withdraw(c.self, c.id, c.reason); err == nil {
			t.Fatalf("%s: withdrawn", c.name)
		}
		if got := state(id); got != planOpen {
			t.Fatalf("%s: plan is %s", c.name, got)
		}
	}
	if len(testEvents(s)) != 0 {
		t.Fatalf("a refusal recorded: %+v", testEvents(s))
	}
	out, err := withdraw("main1", id, "三件都已由别的任务做完")
	if err != nil {
		t.Fatal(err)
	}
	if got := state(id); got != planDismissed || !strings.Contains(out, "修登录崩溃") {
		t.Fatalf("withdrawn: plan %s, answer %q", got, out)
	}
	if ev := testEvents(s); len(ev) != 1 || ev[0].Kind != taskPlanWithdrawnEvent || ev[0].Detail["plan"] != id ||
		ev[0].Detail["reason"] != "三件都已由别的任务做完" || ev[0].Detail["conversation"] != "main1" {
		t.Fatalf("record: %+v", ev)
	}
	if plans, total := s.snapshotPlans(ctx, loc, time.Now()); total != 0 || len(plans) != 0 {
		t.Fatalf("a withdrawn plan still waits: %+v", plans)
	}
	if _, err := withdraw("main1", id, "再撤一次"); err == nil {
		t.Fatal("a withdrawn plan withdrawn again")
	}
	started := plan()
	if _, err := s.startPlan(ctx, started, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := withdraw("main1", started, "不做了"); err == nil || state(started) != planStarted {
		t.Fatalf("a started plan: %v, %s", err, state(started))
	}
	if len(testEvents(s)) != 1 {
		t.Fatalf("records: %+v", testEvents(s))
	}
}

// A plan its own conversation withdrew is no answer of the owner's (#6739): the owner's starts before and after it count
// as a run, as if it had never been put up; one the owner dismissed starts the count again.
func TestWithdrawnPlanIsNoOwnerAnswer(t *testing.T) {
	task := PlanTask{Title: "改代码", Machine: "box", Cwd: "/code/app", OwnerStarted: true}
	plan := func(id, state string) *TaskPlan { return &TaskPlan{ID: id, State: state, Tasks: []PlanTask{task}} }
	plans := []*TaskPlan{plan("plan_a", planStarted), plan("plan_w", planDismissed), plan("plan_b", planStarted)}
	k := trustKey(task)
	if runs, _ := rulePlanRuns(plans); runs[k] != 1 {
		t.Fatalf("dismissed by the owner: run %d, want 1", runs[k])
	}
	withdrawn := []db.WorkEvent{{Kind: taskPlanWithdrawnEvent, Detail: map[string]any{"plan": "plan_w"}},
		{Kind: taskReviewedEvent, Detail: map[string]any{"plan": "plan_a"}}}
	if runs, _ := rulePlanRuns(withoutWithdrawn(plans, withdrawn)); runs[k] != 2 {
		t.Fatalf("withdrawn by its conversation: run %d, want 2", runs[k])
	}
}

// A task opened from a side conversation that nobody supervises (no main conversation) pushes a failure notification
// when its agent cannot start, with reason and next steps, unless muted (#5081). One the main conversation supervises
// pushes nothing: its failed start is the supervisor's to retry or remedy, and the owner hears only what it passes up.
func TestSideConversationTaskFailedToStartPushes(t *testing.T) {
	ctx := context.Background()

	// 0. Supervised by the main conversation: no push.
	s0, f0 := newTaskService(t)
	s0.taskRetry = 10 * time.Millisecond
	f0.hello.Assistant.MachineID = "box"
	f0.hello.Assistant.Machines = []string{"box"}
	setSettings(t, s0, func(v *Settings) { v.Main, v.MachineID = "main1", "box" })
	f0.failStart = errors.New("Failed to authenticate")
	if _, err := s0.toolTaskPlan(ctx, "side1", planArgs(true)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the supervised task to fail", func() bool { return onlyTodo(s0).StartError != "" })
	if v := onlyTodo(s0).Supervision; v == nil || v.Supervisor != "main1" {
		t.Fatalf("the side task is not supervised by main: %+v", v)
	}
	if got := f0.pushed(); len(got) != 0 {
		t.Fatalf("a supervised failed start was pushed to the owner: %+v", got)
	}

	s, f := newTaskService(t)
	s.taskRetry = 10 * time.Millisecond
	f.hello.Assistant.MachineID = "box"
	f.hello.Assistant.Machines = []string{"box"}
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "", "box" })
	f.failStart = errors.New("Failed to authenticate")

	// 1. Normal failure push from an unsupervised side conversation.
	if _, err := s.toolTaskPlan(ctx, "side1", planArgs(true)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the task to fail", func() bool { return onlyTodo(s).StartError != "" })
	waitFor(t, "push to arrive", func() bool { return len(f.pushed()) == 1 })

	pushed := f.pushed()
	if pushed[0].SessionID != "side1" {
		t.Fatalf("SessionID = %q, want side1", pushed[0].SessionID)
	}
	if pushed[0].Title != "「修登录崩溃」没开起来" {
		t.Fatalf("Title = %q", pushed[0].Title)
	}
	if pushed[0].Level == "P0" {
		t.Fatal("a task failure is P1 (held for the briefing with push tiering on), not P0")
	}
	if !strings.Contains(pushed[0].Body, "Failed to authenticate") || !strings.Contains(pushed[0].Body, "打开对话点『重试』，或换一台电脑再派") {
		t.Fatalf("Body = %q", pushed[0].Body)
	}

	// 2. Muted side conversation pushes nothing.
	s2, f2 := newTaskService(t)
	f2.hello.Assistant.MachineID = "box"
	f2.hello.Assistant.Machines = []string{"box"}
	setSettings(t, s2, func(v *Settings) { v.Main, v.MachineID = "", "box" })
	f2.failStart = errors.New("Failed to authenticate")
	s2.fleet.mutesMu.Lock()
	s2.fleet.mutes = &Pins{Sessions: []string{"box/side_muted"}}
	s2.fleet.mutesMu.Unlock()
	if _, err := s2.toolTaskPlan(ctx, "side_muted", planArgs(true)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the task to fail", func() bool { return onlyTodo(s2).StartError != "" })
	time.Sleep(100 * time.Millisecond)
	if len(f2.pushed()) != 0 {
		t.Fatalf("muted conversation pushed: %+v", f2.pushed())
	}

	// 3. Health space conversation omits task title.
	s3, f3 := newTaskService(t)
	f3.hello.Assistant.MachineID = "box"
	f3.hello.Assistant.Machines = []string{"box"}
	setSettings(t, s3, func(v *Settings) { v.Main, v.MachineID = "", "box" })
	f3.setSessions("box", proto.Session{SessionID: "health1", Space: SpaceHealth})
	f3.failStart = errors.New("Failed to authenticate")
	if _, err := s3.toolTaskPlan(ctx, "health1", planArgs(true)); err != nil {
		t.Fatal(err)
	}
	f3.mu.Lock()
	f3.pushes = nil
	f3.mu.Unlock()

	items, ps, _ := s3.feed(ctx, "health1", time.Time{})
	for _, it := range items {
		if it.Kind == feedPlan {
			if _, err := s3.startPlan(ctx, ps[it.Ref].ID, nil, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	waitFor(t, "the task to fail", func() bool { return onlyTodo(s3).StartError != "" })
	waitFor(t, "push to arrive", func() bool { return len(f3.pushed()) == 1 })
	hpushed := f3.pushed()
	if hpushed[0].Title != "任务没开起来" || strings.Contains(hpushed[0].Title, "修登录崩溃") {
		t.Fatalf("health Title = %q, want no task name", hpushed[0].Title)
	}
}

// #5302: an agent's own task list is the task's progress in the snapshot, and the agents' too; a report to the
// supervisor newer than the plan stands alone.
func TestSnapshotShowsTheAgentsPlan(t *testing.T) {
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	planAt := now.Add(-10 * time.Minute)
	lead := proto.Session{MachineID: "mac-a", SessionID: "e1f2a3b4-1", State: proto.StateWorking, UpdatedAt: now,
		LastText: "先复现", Plan: &proto.PlanInfo{Done: 3, Total: 5, Current: "Reproducing the crash in landscape", At: planAt}}
	planned := snapshotTask(Todo{ID: "todo_1", Title: "修横屏崩溃"}, "working", []proto.Session{lead}, now)
	if p := planned.Plan; p == nil || p.Done != 3 || p.Total != 5 || p.Current != "Reproducing the crash in landscape" {
		t.Fatalf("task plan: %+v", p)
	}
	older := planned
	older.ID, older.Title = "todo_4", "修横屏布局"
	reported(&older, &TaskProgress{Kind: "progress", Text: "在找视图", At: planAt.Add(-time.Minute)}, lead, now.Location())
	if older.Plan == nil || older.Reported == nil {
		t.Fatalf("an older report hides the plan: %+v", older)
	}
	newer := snapshotTask(Todo{ID: "todo_2", Title: "修竖屏"}, "working", []proto.Session{lead}, now)
	reported(&newer, &TaskProgress{Kind: "progress", Step: 4, Steps: 5, Text: "崩溃复现了，在改", At: now.Add(-2 * time.Minute)}, lead, now.Location())
	if newer.Plan != nil || newer.Reported == nil {
		t.Fatalf("a newer report stands alone: %+v", newer)
	}
	none := snapshotTask(Todo{ID: "todo_3", Title: "没有计划"}, "working", []proto.Session{{MachineID: "mac-a", SessionID: "c1", State: proto.StateWorking, UpdatedAt: now, LastText: "在看"}}, now)
	if none.Plan != nil {
		t.Fatalf("no plan: %+v", none.Plan)
	}
	idle := snapshotPlan(proto.Session{Plan: &proto.PlanInfo{Done: 2, Total: 2, At: planAt}})
	golden(t, "assistant_snapshot.plan", prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC",
		// An agent's row carries its plan; finished-unread agents have no rows (#16606), so this one awaits a reply.
		Awaiting: []prompts.SnapshotAgent{{Label: "整理文档", Machine: "mac-a", Session: "a9b8c7d6", Plan: idle}},
		Working:  []prompts.SnapshotAgent{{Label: "修横屏崩溃", Plan: planned.Plan}, {Label: "没有计划"}},
		Tasks:    []prompts.SnapshotTask{planned, older, newer, none}}))
}

// Don't Start on a card that is no longer open (withdrawn by its conversation, or started meanwhile) answers 200 with
// the plan as it is: a client that missed the event shows what happened. It used to answer 409, and an iOS app that
// held the card from an old read kept it in Needs You, refusing every tap, until it was restarted.
func TestTaskPlanDismissOfAPlanNoLongerOpen(t *testing.T) {
	s, _ := newTaskService(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main1", "box" })
	planN := 0
	plan := func() string {
		t.Helper()
		planN++
		raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"title": fmt.Sprintf("修登录崩溃 %d", planN), "prompt": "iPad 横屏时登录页崩溃，修好并补测试", "machine": "box", "cwd": "/code/app",
			"role": "worker", "readonly": false, "why": "这个仓库最近在 box 上", "permission": "bypassPermissions",
		}}})
		if _, err := s.toolTaskPlan(ctx, "main1", raw); err != nil {
			t.Fatal(err)
		}
		items, _, _ := s.feed(ctx, "main1", time.Time{})
		return items[len(items)-1].Ref
	}
	dismiss := func(id string) (int, TaskPlan) {
		t.Helper()
		w := request(s, http.MethodPost, "/api/v1/task-plans/"+id+"/dismiss", "")
		var out struct {
			Plan TaskPlan `json:"plan"`
		}
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return w.Code, out.Plan
	}

	withdrawn := plan()
	if _, err := runJSON(t, s, "main1", "task_plan_withdraw", map[string]any{"plan_id": withdrawn, "reason": "done elsewhere"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // tapped again: the same answer
		if code, p := dismiss(withdrawn); code != http.StatusOK || p.ID != withdrawn || p.State != planDismissed {
			t.Fatalf("dismissing a withdrawn plan: %d %+v", code, p)
		}
	}

	started := plan()
	if _, err := s.startPlan(ctx, started, nil, false); err != nil {
		t.Fatal(err)
	}
	if code, p := dismiss(started); code != http.StatusOK || p.State != planStarted {
		t.Fatalf("dismissing a started plan: %d %+v", code, p)
	}
	if cur, err := s.loadPlan(ctx, started); err != nil || cur.State != planStarted {
		t.Fatalf("the started plan moved: %+v %v", cur, err)
	}

	if code, _ := dismiss("plan_nope"); code != http.StatusNotFound {
		t.Fatalf("an unknown plan: %d", code)
	}
	open := plan()
	if code, p := dismiss(open); code != http.StatusOK || p.State != planDismissed {
		t.Fatalf("dismissing an open plan: %d %+v", code, p)
	}
}

func TestNextMainSnapshotAfterOwnerStartsPlan(t *testing.T) {
	ctx := context.Background()
	for _, direct := range []bool{false, true} {
		name := "standard"
		if direct {
			name = "direct"
		}
		t.Run(name, func(t *testing.T) {
			s, _ := newTaskService(t)
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main1", "box" })
			if _, err := s.toolTaskPlan(ctx, "main1", planArgs(false)); err != nil {
				t.Fatal(err)
			}
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous; v.PromptDirect = &direct })
			if s.settings(ctx).directPromptOn() != direct {
				t.Fatal("wrong profile")
			}
			plans, total := s.snapshotPlans(ctx, s.location(ctx), time.Now())
			if total != 1 || len(plans) != 1 {
				t.Fatalf("pending %d", total)
			}
			id := plans[0].ID
			read := func() (string, int64) {
				return s.contextSnapshotRev(ctx, "", false, true, false, true, "box", "main1", nil)
			}
			before, r0 := read()
			if !strings.Contains(before, id) {
				t.Fatalf("missing pending plan id in warm snapshot: %q", before)
			}
			started, err := s.startPlan(ownerStart(ctx), id, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			after, r1 := read()
			todo := started.Tasks[0].TodoID
			if r1 <= r0 || todo == "" || !strings.Contains(after, todo) || !strings.Contains(after, id) || !(strings.Contains(after, "started") || strings.Contains(after, "已开始")) {
				t.Fatalf("transition %d->%d, plan %s, todo %s, after=%q", r0, r1, id, todo, after)
			}
			recent := s.snapshotRecentPlans(ctx, "main1", s.location(ctx), time.Now(), nil)
			if len(recent) != 1 || !recent[0].OwnerAction || recent[0].State != "started" || recent[0].LaunchState == "" {
				t.Fatalf("missing recent action: %+v", recent)
			}
			if pending, total := s.snapshotPlans(ctx, s.location(ctx), time.Now()); total != 0 || len(pending) != 0 {
				t.Fatal("stale pending plan")
			}
		})
	}
}
