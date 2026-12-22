//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const resultFixtureText = "The requested checks passed."

func takeReportingTurn(t *testing.T, s *Service, f *fakeHub, todo Todo, turn string, rev int64) taskTurn {
	t.Helper()
	items := turnPage(turn, resultFixtureText, true)
	f.setItems(items...)
	row := turnRow(proto.StatusDone, rev, resultFixtureText)
	nodeListed(s, f, row)
	end, ok := turnEndOf(items)
	if !ok {
		t.Fatal("missing the completed turn")
	}
	work := workMark(s, todo.ID)
	if work.IsZero() {
		work = time.Now()
	}
	e, _ := s.takeTurn(t.Context(), todo, row, items, end, true, work, turnDone)
	return e
}

func TestTaskResultReportsAfterPassiveViewing(t *testing.T) {
	for _, state := range []string{"still viewing", "left after reading"} {
		t.Run(state, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			for range 3 {
				setTaskViewer(t, s, "box", "s1", true)
				s.markSeen(t.Context(), "box", "s1")
				setTaskViewer(t, s, "box", "s1", false)
			}
			if state == "still viewing" {
				setTaskViewer(t, s, "box", "s1", true)
			}
			e := takeReportingTurn(t, s, f, todo, "first-result", 10)
			if !s.resumeTurn(t.Context(), todo, e) {
				t.Fatal("passive viewing stopped recovery from reporting completed work")
			}
			waitFor(t, "the parent to receive the result", func() bool { return len(f.notices()) == 1 })
			if len(f.notices()) != 1 || todoNow(s, todo.ID).DoneAt != nil || len(f.retires()) != 0 {
				t.Fatalf("parent notices=%d, Agent retirements=%d, done=%v", len(f.notices()), len(f.retires()), todoNow(s, todo.ID).DoneAt)
			}
		})
	}
}

func TestTaskResultPassiveEventsDoNotExtendOwnerInputProtection(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	ref := SessionRef{MachineID: "box", SessionID: "s1"}
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, ref)
	spokenAt := clock.Now()
	var hold *taskCloseHoldError
	if ok, err := s.autoDoneTodo(ctx, todo.ID, "Completed", time.Time{}); ok || !errors.As(err, &hold) {
		t.Fatalf("owner message must protect close: %v, %v", ok, err)
	}
	retire, release := s.retirementContext(ctx, ref.MachineID, ref.SessionID)
	if !errors.Is(retire.Err(), context.Canceled) {
		t.Errorf("owner message must protect retirement: %v", retire.Err())
	}
	release()

	clock.advance(taskUserIdle - time.Minute)
	setTaskViewer(t, s, "box", "s1", true)
	s.markSeen(ctx, "box", "s1")
	seen := s.seenAt("box", "s1")
	clock.advance(time.Second)
	setTaskViewer(t, s, "box", "s1", false)
	if seen.IsZero() || s.seenAt("box", "s1") != seen {
		t.Fatal("leaving changed the read receipt")
	}
	if err := s.taskCloseActivityError(ctx, todo, spokenAt.Add(taskUserIdle-time.Second)); err == nil {
		t.Fatal("owner protection expired early")
	}
	clock.advance(time.Minute - time.Second)
	if err := s.taskCloseActivityError(ctx, todo, clock.Now()); err != nil {
		t.Errorf("read or leave extended owner protection: %v", err)
	}
	if retire, release := s.retirementContext(ctx, "box", "s1"); retire.Err() != nil {
		release()
		t.Errorf("read or leave kept retirement protected: %v", retire.Err())
	} else {
		release()
	}
	if len(f.retires()) != 0 {
		t.Fatal("checking retirement eligibility stopped an Agent")
	}
}

func TestTaskResultVerdictSurvivesHoldAndRestart(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, f, todo := newSupervisedServiceOn(t, database)
	ctx := t.Context()
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "held-result", 10)
	s.autoFinishTask(todo, e.Work, true)
	if got, _ := s.turnOf(ctx, todo.ID); got.Judged == nil || got.Judged.Check.Verdict != verdictDone {
		t.Fatal("the result was held without storing its successful verdict")
	}
	wait := readTestResult(t, s, todo.ID)
	if wait.State != "waiting" || !wait.CanSend || wait.ID == "" || len(f.notices()) != 0 {
		t.Fatalf("held result: %+v, notices=%d", wait, len(f.notices()))
	}
	stopSupervisionTimers(s)
	next, nextHub := restartedOn(t, database)
	next.taskActivity.now = clock.Now
	items, row := turnPage("held-result", resultFixtureText, true), turnRow(proto.StatusDone, 10, resultFixtureText)
	nextHub.setItems(items...)
	nodeListed(next, nextHub, row)
	if err := next.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readTestResult(t, next, todo.ID); got != wait {
		t.Fatalf("restart changed the held result: got %+v, want %+v", got, wait)
	}
	clock.advance(taskUserIdle + time.Second)
	sweeps(t, next, todo.ID, 2)
	waitFor(t, "delivery after restart", func() bool { return len(nextHub.notices()) == 1 })
	if got := countTurns(t, next, todo.ID, f, nextHub); got.judgments != 1 || got.messages != 1 {
		t.Fatalf("expiry after restart: %+v, want one judge call and one parent delivery", got)
	}
	next.taskWorking(ctx, "box", "s1", startRow{})
	if got := readTestResult(t, next, todo.ID); got.ID != "" {
		t.Fatalf("new work kept the previous result eligible: %+v", got)
	}
	e = takeReportingTurn(t, next, nextHub, todoNow(next, todo.ID), "new-result", 20)
	nextHub.mu.Lock()
	nextHub.judge = `{"verdict":"done","reason":"The follow-up is ready."}`
	nextHub.mu.Unlock()
	next.autoFinishTask(todoNow(next, todo.ID), e.Work, true)
	if got := countTurns(t, next, todo.ID, f, nextHub); got.judgments != 2 {
		t.Fatalf("new turn reused an old verdict: %+v", got)
	}
}

func TestTaskResultManualAndAutomaticSendDeliverOnce(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "held-result", 10)
	s.autoFinishTask(todo, e.Work, true)
	result := readTestResult(t, s, todo.ID)
	if result.ID == "" {
		t.Error("the current held result has no send action")
	}
	if rec := postTestResult(s, todo.ID, "previous-result"); rec.Code != http.StatusConflict {
		t.Errorf("stale result send: %d %s", rec.Code, rec.Body.String())
	}
	clock.advance(taskUserIdle)
	saved, _ := s.turnOf(ctx, todo.ID)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		s.resumeTurn(ctx, todo, saved)
	})
	wg.Go(func() {
		<-start
		rec := postTestResult(s, todo.ID, result.ID)
		if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
			t.Errorf("send result now: %d %s", rec.Code, rec.Body.String())
		}
	})
	close(start)
	wg.Wait()
	waitFor(t, "confirmed parent delivery", func() bool { return readTestResult(t, s, todo.ID).State == "delivered" })
	sweeps(t, s, todo.ID, 3)
	s.sendDigest(ctx)
	got := countTurns(t, s, todo.ID, f)
	if got.judgments != 1 || got.messages != 1 || len(f.retires()) != 0 {
		t.Fatalf("overlapping requests: %+v, retirements=%d", got, len(f.retires()))
	}
	if result := readTestResult(t, s, todo.ID); result.State != "delivered" || result.CanSend {
		t.Fatalf("expected a delivered result without a send action: %+v", result)
	}
}

func TestTaskResultSendNowKeepsCloseProtectionAndCanRetry(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "send-now", 10)
	s.autoFinishTask(todo, e.Work, true)
	result := readTestResult(t, s, todo.ID)
	if result.State != "waiting" || !result.CanSend {
		t.Fatalf("the current result should be held: %+v", result)
	}
	f.mu.Lock()
	f.failAssistant = &rpc.Error{Code: "unheard_of", Message: "The parent refused this send"}
	f.mu.Unlock()
	if rec := postTestResult(s, todo.ID, result.ID); rec.Code != http.StatusAccepted {
		t.Fatalf("send before expiry: %d %s", rec.Code, rec.Body.String())
	}
	waitFor(t, "a retryable refusal", func() bool { return readTestResult(t, s, todo.ID).State == "retryable" })
	if retry := readTestResult(t, s, todo.ID); !retry.CanSend || retry.ID != result.ID {
		t.Fatalf("the refused send lost its retry: %+v", retry)
	}
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	if rec := postTestResult(s, todo.ID, result.ID); rec.Code != http.StatusAccepted {
		t.Fatalf("retry before expiry: %d %s", rec.Code, rec.Body.String())
	}
	waitFor(t, "the parent to confirm the retried report", func() bool { return readTestResult(t, s, todo.ID).State == "delivered" })
	if ok, err := s.autoDoneTodo(ctx, todo.ID, "Checked", e.Work); ok || err == nil || len(f.retires()) != 0 {
		t.Fatalf("sending bypassed close or retirement protection: closed=%v err=%v retirements=%d", ok, err, len(f.retires()))
	}
	if got := countTurns(t, s, todo.ID, f); got.judgments != 1 || got.messages != 1 {
		t.Fatalf("retry should use the same judgment and produce one delivery: %+v", got)
	}
	if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{
		"todo_id": todo.ID, "verdict": reviewAccepted, "user_check": true,
		"checks": completeReviewChecks(todo),
	}); err != nil {
		t.Fatalf("personal verification could not keep the child available: %v", err)
	}
	todo = todoNow(s, todo.ID)
	if todo.DoneAt != nil || todo.Supervision.State != reviewUserCheck || len(f.retires()) != 0 {
		t.Fatalf("personal verification closed or retired the Agent: %+v", todo)
	}
}

func TestTaskResultFromPriorRunCannotBeSent(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, f, todo := newSupervisedServiceOn(t, database)
	ctx := t.Context()
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "prior-run", 10)
	s.autoFinishTask(todo, e.Work, true)
	result := readTestResult(t, s, todo.ID)
	if result.ID == "" {
		t.Fatal("missing result for the first run")
	}
	run, err := database.ReadTodoRun(ctx, todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.QueueTodoRun(ctx, todo.ID, true, &run); err != nil {
		t.Fatal(err)
	}
	if got := readTestResult(t, s, todo.ID); got.ID != "" {
		t.Fatalf("a changed run still offers the previous result: %+v", got)
	}
	if rec := postTestResult(s, todo.ID, result.ID); rec.Code != http.StatusConflict {
		t.Fatalf("a previous run's send: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMainBackgroundHoldsTurnExemptsTaskResultDigest(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) { v.MainBackgroundHoldsTurn = new(true) })
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "held-result", 10)
	s.autoFinishTask(todo, e.Work, true)
	res := readTestResult(t, s, todo.ID)
	if res.State != assistantwire.TaskResultWaiting || res.ID == "" {
		t.Fatalf("held result = %+v, want waiting with id", res)
	}
	if rec := postTestResult(s, todo.ID, res.ID); rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("send result now: %d %s", rec.Code, rec.Body.String())
	}
	waitFor(t, "confirmed task-result delivery", func() bool { return readTestResult(t, s, todo.ID).State == assistantwire.TaskResultDelivered })
	if len(laterFor(s, "conv1")) != 0 || len(f.notices()) != 1 {
		t.Fatalf("later=%d notices=%d, want 0 and 1", len(laterFor(s, "conv1")), len(f.notices()))
	}
}

func readTestResult(t *testing.T, s *Service, id string) taskResultReport {
	t.Helper()
	var body struct {
		Todo struct {
			Result taskResultReport `json:"result_report"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(getJSON(t, s, "/api/v1/todos/"+id), &body); err != nil {
		t.Fatal(err)
	}
	return body.Todo.Result
}

func postTestResult(s *Service, id string, resultID assistantwire.TaskResultID) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(map[string]assistantwire.TaskResultID{"result_id": resultID})
	return serve(s, http.MethodPost, "/api/v1/todos/"+id+"/send-result", string(raw))
}
