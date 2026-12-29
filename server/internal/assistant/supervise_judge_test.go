//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const fullReport = "Super Relay 新空间加模型做完了：PR https://github.com/o/r/pull/77 已合并，已部署，接口实测返回新模型列表。"

func TestSupervisedProviderFailureNotifiesSupervisorOnce(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	const failure = "Please run /login · API Error: 403 Forbidden"
	f.setItems(text("assistant", failure))
	agentTurn(s, f, proto.StatusWorking, "", 0)
	waitFor(t, "the worker starts", func() bool { return !workMark(s, todo.ID).IsZero() })
	s.fleet.rep.mu.Lock()
	if s.fleet.rep.links == nil {
		s.fleet.rep.links = map[[2]string]assistantwire.TodoLink{}
	}
	s.fleet.rep.links[[2]string{"box", "s1"}] = assistantwire.TodoLink{TodoID: todo.ID, Supervised: true}
	s.fleet.rep.mu.Unlock()
	rows := s.decorateInventory("box", []proto.Session{{SessionID: "s1", Status: proto.StatusBlocked,
		LastText: failure, UpdatedAt: time.Now()}}, false)
	if row := rows[0]; row.State == proto.StateNeedsYou || row.AwaitsReply || row.TurnError == "" || row.Status != proto.StatusDone {
		t.Fatalf("provider failure projected as user action: %+v", row)
	}
	f.setSessions("box", rows...)
	s.taskTurnEnded(t.Context(), "box", "s1")
	waitFor(t, "the supervisor's failure signal", func() bool {
		return signalled(s, f, todo.ID, sigInterrupted, "403 Forbidden")
	})
	sweeps(t, s, todo.ID, 2)
	failSupervisionIf(t, signalled(s, f, todo.ID, sigNeedsYou, ""), "provider failure requested user input")
	waitFor(t, "one supervisor notice", func() bool { return len(f.notices()) == 1 })
	feed, err := s.rawFeed(t.Context(), todo.Origin, todo.CreatedAt)
	requireSupervisionOK(t, err)
	var receipts int
	for _, item := range feed {
		if body, ok := interruptedBody(item); ok {
			receipts++
			if body.Summary == "" || strings.Contains(body.Summary, "/login") {
				t.Fatalf("unexpected user-facing summary: %q", body.Summary)
			}
		}
	}
	failSupervisionIf(t, receipts != 1, "interruption receipts = %d, want 1", receipts)
	if f.judged != 0 {
		t.Fatalf("model errors must not be judged as task replies: %d calls", f.judged)
	}
}

// A replay of #3111's first case: the task's agent reported the work done; the user then asked it in its terminal
// "好了吗？" and it answered "好了，全部完成。" and stopped. The judge is given the earlier report with the short
// answer, and the task waits for review: no "stopped short" message.
func TestSupervisedDoneAfterTheUsersOwnCheck(t *testing.T) {
	fastJudgeRetry(t)
	s, f, todo := newSupervisedService(t)
	f.mu.Lock()
	f.pageTurns = true
	prompt, _ := f.starts[0]["prompt"].(string)
	// A judge that can tell it is done only from the report: the short answer alone is unsure.
	f.judgeBy = func(in string) string {
		if strings.Contains(in, "pull/77 已合并") {
			return `{"verdict":"done","reason":"已合并并部署"}`
		}
		return `{"verdict":"unsure","reason":"只说好了"}`
	}
	f.mu.Unlock()
	f.setItems(text("user", prompt), text("assistant", fullReport), text("user", "好了吗？"), text("assistant", "好了，全部完成。"))
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "好了，全部完成。", 0)
	waitFor(t, "the message", func() bool { return len(f.notices()) == 1 })

	n := entryLine(f.notices()[0])
	failSupervisionIf(t, !strings.Contains(n, "待逐项复核，不代表完成（已合并并部署）") || strings.Contains(n, "没做完") || strings.Contains(n, "没判断出来"), "message:\n%s", n)
	if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending {
		t.Fatalf("not waiting for review: %+v", v)
	}
	f.mu.Lock()
	in := f.judgeAsked[len(f.judgeAsked)-1]
	f.mu.Unlock()
	for _, want := range []string{"它上一轮的回复（同一个会话里，这一轮之前）：\n" + fullReport, "这一轮收到的请求（不一定来自用户，不替代原任务）：\n好了吗？", "它的回复：\n好了，全部完成。"} {
		if !strings.Contains(in, want) {
			t.Errorf("judge input lacks %q:\n%s", want, in)
		}
	}
}

// A transient judgment failure is asked again inline. A valid unsure verdict still tells the supervisor the hub could
// not tell, never that the agent stopped short.
func TestSupervisedUnjudgedIsNotStoppedShort(t *testing.T) {
	fastJudgeRetry(t)
	s, f, todo := newSupervisedService(t)
	f.mu.Lock()
	f.pageTurns = true
	f.judgeFails = 1 // one hiccup: the second call says done
	f.mu.Unlock()
	f.setItems(text("assistant", fullReport))

	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, fullReport, 0)
	waitFor(t, "the review message", func() bool { return len(f.notices()) == 1 })
	if n := f.notices()[0]; !strings.Contains(n, "待逐项复核，不代表完成") {
		t.Fatalf("after one failure:\n%s", n)
	}
	if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending {
		t.Fatalf("not waiting for review: %+v", v)
	}

	// More work, and this time the judge returns a valid unsure verdict.
	f.mu.Lock()
	f.judge = `{"verdict":"unsure","reason":"证据不足"}`
	f.mu.Unlock()
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "又改了一处", 0)
	waitFor(t, "the second message", func() bool { return len(f.notices()) == 2 })
	n := entryLine(f.notices()[1])
	failSupervisionIf(t, !strings.Contains(n, "Agent 停下了，hub 没判断出来是不是做完了（不是说没做完）（看不出做没做完：证据不足）") || strings.Contains(n, "停下了，但没做完"), "after an unsure judgment:\n%s", n)
}

// With no model set up for the judge, the supervisor hears that the judge has no model, not that the model erred: a
// retry will not mend it, and the supervisor reads the reply itself.
func TestSupervisedUnjudgedSaysTheJudgeHasNoModel(t *testing.T) {
	fastJudgeRetry(t)
	s, f, _ := newSupervisedService(t)
	f.mu.Lock()
	f.pageTurns = true
	f.hello.Models.AI, f.hello.Models.TriageAI = ai.Config{}, nil
	f.mu.Unlock()
	s.settingsChanged(context.Background())
	if _, err := s.models().PurposeModel("inbox.judge").Complete(context.Background(), "", "reply", 16); !ai.IsNotConfigured(err) {
		t.Fatalf("the judge has a model: %v", err)
	}
	f.setItems(text("assistant", fullReport))
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, fullReport, 0)
	waitFor(t, "the supervisor's message", func() bool { return len(f.notices()) == 1 })
	n := entryLine(f.notices()[0])
	failSupervisionIf(t, !strings.Contains(n, "signal=unjudged") || !strings.Contains(n, "判定模型未配置") || strings.Contains(n, "判定模型出错"), "no model for the judge:\n%s", n)
}

// #3111's second case: a task accepted by its review is opened again when its agent is sent more; that work, not
// judged done, tells the supervisor nothing ("stopped short" was wrong); judged done, it waits for review again.
func TestAcceptedTaskFollowUpIsNotStoppedShort(t *testing.T) {
	fastJudgeRetry(t)
	s, f, todo := newSupervisedService(t)
	f.mu.Lock()
	f.pageTurns = true
	f.mu.Unlock()
	ctx := context.Background()
	f.setItems(text("assistant", fullReport))
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, fullReport, 0)
	waitFor(t, "the review message", func() bool { return len(f.notices()) == 1 })
	raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "可以", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	requireSupervisionOK(t, supervisionEditError(s.runTool(ctx, "server", "conv1", "task_review", raw)))
	if got := todoNow(s, todo.ID); got.DoneAt == nil {
		t.Fatalf("not closed: %+v", got)
	}

	// Its agent is sent more (the owner's message on its card: a turn nobody sent leaves it closed, #7539): the task
	// is open again.
	requireSupervisionOK(t, supervisionEditError(s.routeToTask(ctx, "conv1", todo.ID, "顺手把 README 也改一下")))
	f.setItems(text("assistant", fullReport), text("user", "顺手把 README 也改一下"), text("assistant", "README 改了一半"))
	agentTurn(s, f, proto.StatusWorking, "", 0)
	reopened := todoNow(s, todo.ID)
	if reopened.DoneAt != nil || reopened.Supervision.State != reviewAccepted {
		t.Fatalf("not reopened by its agent's work: %+v %+v", reopened, reopened.Supervision)
	}
	// That work judged not finished, unsure or not at all: the supervisor is not told (signal is synchronous).
	for _, j := range []struct {
		c   taskDoneCheck
		err error
	}{
		{taskDoneCheck{Verdict: verdictNotDone, Reason: "还差一处"}, nil},
		{taskDoneCheck{Verdict: verdictUnsure, Reason: "看不出"}, nil},
		{taskDoneCheck{}, errors.New("judge: 400")},
	} {
		s.superviseJudged(ctx, reopened, time.Now(), j.c, j.err)
		if k := stopSignals(s, todo.ID); k != "" {
			t.Fatalf("%+v %v: told %s", j.c, j.err, k)
		}
	}
	// The same stop of a task never reviewed is told (the guard is only for one closed by review). The judgment reads
	// the task as it is now (#21624), so the ledger itself goes back to unreviewed for this, then to accepted again.
	setReviewState := func(state string) {
		t.Helper()
		if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
			v.State = state
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	setReviewState("")
	s.superviseJudged(ctx, todoNow(s, todo.ID), time.Now(), taskDoneCheck{Verdict: verdictNotDone, Reason: "还差一处"}, nil)
	requireSupervisionEqual(t, stopSignals(s, todo.ID), sigIdle, "an open task's stop: %q")
	setReviewState(reviewAccepted)
	s.supervise.mu.Lock()
	delete(s.supervise.pending, todo.ID+"|"+sigIdle)
	s.supervise.mu.Unlock()

	f.judge = `{"verdict":"done","reason":"README 也改好了"}`
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "README 也改好了", 0)
	waitFor(t, "the review again", func() bool { return len(f.notices()) == 2 })
	if n := f.notices()[1]; !strings.Contains(n, "待逐项复核，不代表完成（README 也改好了）") {
		t.Fatalf("message:\n%s", n)
	}
}

// entryLine is a supervision message's first task line (what it says of the task, without the instructions).
func entryLine(msg string) string {
	for _, l := range strings.Split(msg, "\n") {
		if strings.HasPrefix(l, "1. 任务") {
			return l
		}
	}
	return ""
}

// stopSignals names the stopped-short or unjudged signal waiting or told for todo id ("" none).
func stopSignals(s *Service, id string) string {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, k := range []string{sigIdle, sigUnjudged} {
		if _, ok := b.pending[id+"|"+k]; ok {
			return k
		}
		if _, ok := b.sent[id+"|"+k]; ok {
			return k
		}
	}
	return ""
}

// A side turn (a peer's message, another conversation) never brings the earlier report along: only the user's own
// follow-up in the task's session does (#3111).
func TestEarlierReportNotForSideTurns(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	f.mu.Lock()
	f.pageTurns = true
	f.mu.Unlock()
	peer := text("user", "好了吗？")
	peer.From = "another-agent"
	f.setItems(text("assistant", fullReport), peer, text("assistant", "好了，全部完成。"))
	replies, _, _ := s.taskReplies(context.Background(), todoNow(s, todo.ID))
	failSupervisionIf(t, len(replies) != 1 || replies[0].Source != "peer" || replies[0].Earlier != "", "replies = %+v", replies)
	f.setItems(text("assistant", fullReport), text("user", "好了吗？"), text("assistant", "好了，全部完成。"))
	replies, _, _ = s.taskReplies(context.Background(), todoNow(s, todo.ID))
	failSupervisionIf(t, len(replies) != 1 || replies[0].Source != "" || replies[0].Earlier != fullReport, "own follow-up: %+v", replies)
}

type judgeRunDevs struct {
	outageTestDevices
	err   error
	sawMu sync.Mutex
	saw   []proto.ModelRunParams
}

func (d *judgeRunDevs) Has(id string) bool { return id == "server" || id == "box" }

func (d *judgeRunDevs) CallNode(_ context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != proto.MethodModelRun || id != "server" {
		return nil, fmt.Errorf("unexpected %s on %s", method, id)
	}
	var p proto.ModelRunParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	d.sawMu.Lock()
	d.saw = append(d.saw, p)
	d.sawMu.Unlock()
	if p.Prompt == "probe" || strings.Contains(p.Prompt, "修登录崩溃") {
		return nil, d.err
	}
	return json.Marshal(proto.ModelRunAnswer{Text: cmp.Or(`{"state":"finished"}`, p.Prompt), Model: "m-run"})
}

func (d *judgeRunDevs) clearSaw() {
	d.sawMu.Lock()
	d.saw = nil
	d.sawMu.Unlock()
}

func (d *judgeRunDevs) sawCalls() []proto.ModelRunParams {
	d.sawMu.Lock()
	defer d.sawMu.Unlock()
	return append([]proto.ModelRunParams(nil), d.saw...)
}

// startJudgeRecovery takes one closed agent turn through the supervision sweep without a separate turn-ended event.
func startJudgeRecovery(t *testing.T, s *Service, f *fakeHub, todo Todo, reply string) {
	t.Helper()
	f.mu.Lock()
	f.pageTurns = true
	f.mu.Unlock()
	f.setItems(turnPage("turn-1", reply, true)...)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, reply, 0)
	waitFor(t, "the initial judgment to start", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.judged > 0
	})
	turnsQuiet(t, s, todo.ID)
}

// A call failure is not an unjudged outcome. The existing sweep retries it with backoff and tells the supervisor once,
// with the service failure named, only after the bounded retries have all failed.
func TestSupervisedJudgeServiceErrorRetriesThenReportsOnce(t *testing.T) {
	fastJudgeRetry(t)
	shortTurnRetries(t, 0)
	s, f, todo := newSupervisedService(t)
	f.judge = "not-json" // a 200 reply that cannot be parsed as a judgment
	startJudgeRecovery(t, s, f, todo, "the work is finished")
	if !s.noteProgress(t.Context(), todo.ID, TaskProgress{Kind: upReportDone, At: time.Now(), Text: "Saved completion report",
		Evidence: []string{"Test suite passed"}}) {
		t.Fatal("completion report was not saved")
	}
	requireSupervisionEqual(t, f.judged, 2, "the initial pass made %d calls, want the existing immediate retry (2)")
	for retry := 0; retry < 4; retry++ {
		if got := stopSignals(s, todo.ID); got != "" {
			t.Fatalf("before deferred retry %d: told %q instead of waiting", retry+1, got)
		}
		sweeps(t, s, todo.ID, 1)
	}
	waitFor(t, "one exhausted judgment-service signal", func() bool { return len(f.notices()) == 1 })
	requireSupervisionEqual(t, f.judged, 6, "model calls = %d, want two immediate plus four deferred (6)")
	n := entryLine(f.notices()[0])
	failSupervisionIf(t, !strings.Contains(n, "signal=unjudged") || !strings.Contains(n, "判定服务出错（自动重判 4 次仍失败）"), "the exhausted signal does not name the service failure and retries:\n%s", n)
	if notice := f.notices()[0]; !strings.Contains(notice, "Saved completion report") || !strings.Contains(notice, "Test suite passed") {
		t.Fatalf("fallback omitted the saved report or evidence:\n%s", notice)
	}
	before := f.judged
	stillTurns(t, "no duplicate after exhaustion", turnCounts{receipts: 1, judgments: 6, messages: 1}, s, todo.ID, f)
	if f.judged != before {
		t.Fatalf("the exhausted turn was judged again: %d → %d", before, f.judged)
	}
}

func TestSupervisedJudgeRecoversAfterFallback(t *testing.T) {
	fastJudgeRetry(t)
	shortTurnRetries(t, 0)
	s, f, todo := newSupervisedService(t)
	f.judge = "not-json"
	startJudgeRecovery(t, s, f, todo, "the work is finished")
	sweeps(t, s, todo.ID, taskDoneDeferredRetries)
	waitFor(t, "the fallback was told", func() bool { return len(f.notices()) == 1 })
	e, ok := s.turnOf(t.Context(), todo.ID)
	if !ok || e.Judged == nil || e.Judged.RetryAt.IsZero() {
		t.Fatalf("missing recovery schedule: %+v", e.Judged)
	}
	// A failed background probe preserves the fallback and schedules the next probe.
	advanceJudgeRecovery(t, s, todo)
	e, _ = s.turnOf(t.Context(), todo.ID)
	failSupervisionIf(t, e.Judged == nil || e.Judged.Err == "" || e.Signal == nil || e.Signal.Told == nil || len(f.notices()) != 1, "probe replaced the fallback: %+v", e)
	f.mu.Lock()
	f.judge = `{"verdict":"done","reason":"verified"}`
	f.mu.Unlock()
	advanceJudgeRecovery(t, s, todo)
	waitFor(t, "recovered judgment", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	e, _ = s.turnOf(t.Context(), todo.ID)
	if e.Judged == nil || !e.Judged.RetryAt.IsZero() || e.Judged.Check.Verdict != verdictDone {
		t.Fatalf("recovery did not replace the failed judgment: %+v", e.Judged)
	}
}

func advanceJudgeRecovery(t *testing.T, s *Service, todo Todo) {
	t.Helper()
	b := &s.tasks.turns
	b.mu.Lock()
	e := b.doc.Turns[todo.ID]
	j := *e.Judged
	j.RetryAt = time.Now().Add(-time.Minute)
	e.Judged = &j
	b.doc.Turns[todo.ID] = e
	b.mu.Unlock()
	sweeps(t, s, todo.ID, 1)
}

func TestMissingReplyKeepsSavedCompletionEvidence(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	ctx := t.Context()
	work := time.Now().Add(-time.Minute)
	if !s.noteProgress(ctx, todo.ID, TaskProgress{Kind: upReportDone, At: time.Now(), Text: "Saved completion report",
		Evidence: []string{"Test suite passed"}}) {
		t.Fatal("completion report was not saved")
	}
	check, _ := taskDoneWithoutModel(nil, false, false, false)
	s.superviseJudged(ctx, todo, work, check, nil)
	g := superviseSignal{Todo: todo.ID, Kind: sigUnjudged, Key: work.UTC().Format(time.RFC3339Nano)}
	entry, ok := s.digestEntry(ctx, g, "")
	failSupervisionIf(t, !ok || entry.Said != "Saved completion report" || !slices.Contains(entry.Evidence, "Test suite passed"), "missing evidence in supervisor entry: %+v", entry)
	if check.reasonKey != checkReasonNoReply {
		t.Fatalf("missing reply got %q", check.reasonKey)
	}
	if _, err := s.appendFeed(ctx, todo.Supervision.Supervisor, feedReport, todo.ID,
		reportBody{Kind: upReportDone, Text: "Durable completion report", Evidence: []string{"Persisted artifact"}}); err != nil {
		t.Fatal(err)
	}
	s.clearDoneProgress(ctx, todo.ID)
	entry, ok = s.digestEntry(ctx, g, "")
	failSupervisionIf(t, !ok || entry.Said != "Durable completion report" || !slices.Contains(entry.Evidence, "Persisted artifact"), "missing durable report in supervisor entry: %+v", entry)
}

func TestFailedJudgmentRecoveryRespectsSupervisorReview(t *testing.T) {
	fastJudgeRetry(t)
	shortTurnRetries(t, 0)
	s, f, todo := newSupervisedService(t)
	f.judge = "not-json"
	startJudgeRecovery(t, s, f, todo, "the work is finished")
	sweeps(t, s, todo.ID, taskDoneDeferredRetries)
	waitFor(t, "the fallback was told", func() bool { return len(f.notices()) == 1 })
	if _, _, err := s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool {
		v.State = reviewUserCheck
		v.Reviews = append(v.Reviews, TaskReview{At: time.Now(), Verdict: reviewAccepted, UserCheck: true})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	advanceJudgeRecovery(t, s, todo)
	if f.judged != 2+taskDoneDeferredRetries || todoNow(s, todo.ID).Supervision.State != reviewUserCheck {
		t.Fatalf("recovery interfered with manual review: calls=%d", f.judged)
	}
}

// A request failure that recovers before the deferred retry produces no unjudged signal. The retry reads the reply as
// it is then, rather than judging the snapshot that failed earlier.
func TestSupervisedJudgeRetryUsesLatestReply(t *testing.T) {
	fastJudgeRetry(t)
	shortTurnRetries(t, 0)
	s, f, todo := newSupervisedService(t)
	f.judgeFails = 2 // both calls of the initial pass fail; the deferred pass can answer
	startJudgeRecovery(t, s, f, todo, "the earlier reply")
	requireSupervisionEqual(t, stopSignals(s, todo.ID), "", "the failed initial pass told %q before its deferred retry")
	row := turnRow(proto.StatusDone, 4, "the latest reply")
	f.setItems(turnPage("turn-1", "the latest reply", true)...)
	f.setSessions("box", row)
	s.tasks.mu.Lock()
	s.tasks.working[todo.ID] = time.Now() // a start heard while the retry was pending: judge that stretch, not e.Work
	s.tasks.mu.Unlock()
	s.watchTurn(context.Background(), todo, []proto.Session{row})
	turnsQuiet(t, s, todo.ID)
	waitFor(t, "the recovered review", func() bool { return len(f.notices()) == 1 })
	requireSupervisionEqual(t, f.judged, 3, "model calls = %d, want two failed calls and one deferred success")
	f.mu.Lock()
	last := f.judgeAsked[len(f.judgeAsked)-1]
	f.mu.Unlock()
	failSupervisionIf(t, !strings.Contains(last, "the latest reply") || strings.Contains(last, "the earlier reply"), "the deferred judgment did not read the latest reply:\n%s", last)
	if got := entryLine(f.notices()[0]); !strings.Contains(got, "signal=review") || strings.Contains(got, "没判断出来") {
		t.Fatalf("the recovered judgment produced the wrong signal:\n%s", got)
	}
}

// An expired judge context still belongs to the service-failure path: it gets the same bounded deferred retries and
// exhausted wording rather than falling through to the generic "judgment did not land" cap.
func TestSupervisedJudgeTimeoutUsesDeferredRetry(t *testing.T) {
	oldTimeout := taskDoneTimeout
	taskDoneTimeout = 50 * time.Millisecond
	t.Cleanup(func() { taskDoneTimeout = oldTimeout })
	shortTurnRetries(t, 0)
	s, f, todo := newSupervisedService(t)
	f.mu.Lock()
	f.judgeDelay = time.Second // the caller's much shorter context expires first
	f.sessionsContextCheck = true
	f.mu.Unlock()
	startJudgeRecovery(t, s, f, todo, "the work is finished")
	requireSupervisionEqual(t, f.judged, 1, "a timed-out initial call was retried inline: %d calls, want 1")
	for retry := 0; retry < 4; retry++ {
		if got := stopSignals(s, todo.ID); got != "" {
			t.Fatalf("before deferred retry %d after timeout: told %q", retry+1, got)
		}
		sweeps(t, s, todo.ID, 1)
	}
	waitFor(t, "one exhausted timeout signal", func() bool { return len(f.notices()) == 1 })
	requireSupervisionEqual(t, f.judged, 5, "model calls = %d, want one initial plus four deferred (5)")
	if got := entryLine(f.notices()[0]); !strings.Contains(got, "signal=unjudged") || !strings.Contains(got, "判定服务出错（自动重判 4 次仍失败）") {
		t.Fatalf("the exhausted timeout was mislabeled:\n%s", got)
	}
}

// A valid unsure verdict is a judgment, not a service failure: it keeps the existing immediate unjudged behavior.
func TestSupervisedJudgeUnsureStillReportsImmediately(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	f.judge = `{"verdict":"unsure","reason":"not enough evidence"}`
	startJudgeRecovery(t, s, f, todo, "the work is finished")
	requireSupervisionEqual(t, stopSignals(s, todo.ID), sigUnjudged, "a valid unsure judgment was deferred or changed: %q")
	requireSupervisionEqual(t, f.judged, 1, "a valid unsure judgment made %d model calls, want 1")
	waitFor(t, "the immediate unjudged signal", func() bool { return len(f.notices()) == 1 })
	if got := entryLine(f.notices()[0]); !strings.Contains(got, "看不出做没做完") || strings.Contains(got, "判定服务出错") {
		t.Fatalf("a valid unsure judgment was mislabeled:\n%s", got)
	}
}

// When inbox.judge runs through model.run (such as codex exec) and hits quota exhaustion or a rate limit, modelRunErr
// wraps ai.PausedError so done.go skips the inline retry and deferTaskDoneJudgment short-circuits immediately instead
// of burning four deferred backoff passes and reporting exhausted retries.
func TestSupervisedJudgeCodexQuotaAndRateLimitShortCircuitRetries(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		wantQuota bool
	}{
		{
			name:      "coded codex quota",
			err:       &rpc.Error{Code: proto.CodeModelRunQuota, Message: "model.run: You've hit your usage limit. Try again at 5:00 PM."},
			wantQuota: true,
		},
		{
			name:      "uncoded usage_limit_reached fallback",
			err:       errors.New("model.run: usage_limit_reached: weekly quota exhausted"),
			wantQuota: true,
		},
		{
			name:      "coded codex rate limit",
			err:       &rpc.Error{Code: proto.CodeModelRunRateLimit, Message: "model.run: 429 Too Many Requests: rate limit reached"},
			wantQuota: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastJudgeRetry(t)
			shortTurnRetries(t, 0)
			f := newFakeHub()
			f.sessions["box"], f.sessions["server"] = nil, nil
			f.settings = &Settings{Timezone: "Asia/Shanghai"}
			f.pageTurns = true
			f.hello.Models.TriageAI = &ai.Config{BaseURL: "http://unused.invalid", ViaMachine: "server", RunLauncher: "codex", Model: "gpt-6.1-terra"}
			devs := &judgeRunDevs{outageTestDevices: outageTestDevices{hub: f}, err: tc.err}
			s, todo := newSupervisedServiceOnHub(t, f, nil, Options{Devices: devs})

			_, probeErr := s.models().PurposeModel("inbox.judge").Complete(context.Background(), "", "probe", 16)
			if paused, quota := modelPaused(probeErr); !ai.IsPaused(probeErr) || !paused || quota != tc.wantQuota {
				t.Fatalf("purposeModel err = %v; IsPaused=%v modelPaused=(%v,%v), want quota=%v", probeErr, ai.IsPaused(probeErr), paused, quota, tc.wantQuota)
			}
			devs.clearSaw()

			f.setItems(turnPage("turn-1", "the work is finished", true)...)
			agentTurn(s, f, proto.StatusWorking, "", 0)
			agentTurn(s, f, proto.StatusDone, "the work is finished", 0)
			waitFor(t, "immediate unjudged signal without deferred retries", func() bool { return len(f.notices()) == 1 })
			turnsQuiet(t, s, todo.ID)

			saw := devs.sawCalls()
			judgeCalls := 0
			for _, p := range saw {
				if strings.Contains(p.Prompt, "修登录崩溃") {
					judgeCalls++
				}
			}
			if judgeCalls != 1 {
				t.Fatalf("codex inbox.judge model.run calls = %d (total=%d), want 1 (no inline or deferred retries)", judgeCalls, len(saw))
			}
			e, ok := s.turnOf(context.Background(), todo.ID)
			failSupervisionIf(t, !ok || e.JudgeFailures != 0 || e.Signal == nil || e.Signal.Kind != sigUnjudged, "turn ledger = %+v; want JudgeFailures=0 and sigUnjudged", e)
			n := entryLine(f.notices()[0])
			failSupervisionIf(t, !strings.Contains(n, "signal=unjudged") || strings.Contains(n, "自动重判"), "expected immediate unjudged without exhausted-retry label, got:\n%s", n)
		})
	}
}

type settleTrackStore struct {
	*profileTaskStore
	mu      sync.Mutex
	running map[string]bool
	settled []string
}

func newSettleTrackStore() *settleTrackStore {
	return &settleTrackStore{
		profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
		running:          make(map[string]bool),
	}
}

func (s *settleTrackStore) StartTodoWork(_ context.Context, id string) error {
	s.mu.Lock()
	s.running[id] = true
	s.mu.Unlock()
	return nil
}

func (s *settleTrackStore) SettleTodoWork(_ context.Context, id string, _ *db.TodoRun) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settled = append(s.settled, id)
	was := s.running[id]
	s.running[id] = false
	return was, nil
}

func (s *settleTrackStore) settledIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.settled...)
}

func TestReportingTaskOpenStopSettlesCanonicalExecution(t *testing.T) {
	st := newSettleTrackStore()
	f := newFakeHub()
	f.sessions["box"] = nil
	s := newQuietServiceOnHub(t, f, st, shortSuperviseTimings, Options{})
	ctx := t.Context()
	s.markReporter(ctx, "server", "reporter1")

	args := json.RawMessage(`{"machine":"box","cwd":"/code/app","prompt":"Audit the library tags"}`)
	requireSupervisionOK(t, supervisionEditError(s.runTool(ctx, "server", "reporter1", "agent_start", args)))
	todo := onlyTodo(s)
	requireSupervisionOK(t, st.StartTodoWork(ctx, todo.ID))
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: todo.Agents[0].SessionID, Status: proto.StatusDone, State: proto.StateIdle})
	s.applyTaskDone(ctx, todo, time.Now(), true, taskDoneCheck{Verdict: verdictNotDone, Reason: "More checks pending"}, nil)

	if got := st.settledIDs(); len(got) != 1 || got[0] != todo.ID {
		t.Fatalf("settled ids = %v, want [%s]", got, todo.ID)
	}
}

func TestSupervisedStoppedSettlesCanonicalExecution(t *testing.T) {
	unconfiguredErr := func() error {
		_, err := ai.New(ai.Config{}).Chat(context.Background(), ai.Request{})
		return err
	}()
	for _, tc := range []struct {
		name       string
		check      taskDoneCheck
		err        error
		outage     bool
		wantSettle bool
	}{
		{name: "not_done", check: taskDoneCheck{Verdict: verdictNotDone, Reason: "checks incomplete"}, wantSettle: true},
		{name: "non_outage_unsure", check: taskDoneCheck{Verdict: verdictUnsure, Reason: "ambiguous result"}, wantSettle: true},
		{name: "unconfigured_judge", check: taskDoneCheck{}, err: unconfiguredErr, wantSettle: true},
		{name: "outage_unsure_stays_running", check: taskDoneCheck{Verdict: verdictUnsure, Reason: "no reply", reasonKey: checkReasonNoReply}, outage: true, wantSettle: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newSettleTrackStore()
			s, f, todo := newSupervisedServiceOn(t, st)
			ctx := t.Context()
			requireSupervisionOK(t, st.StartTodoWork(ctx, todo.ID))
			sess := proto.Session{MachineID: "box", SessionID: todo.Agents[0].SessionID, Status: proto.StatusDone, State: proto.StateIdle}
			if tc.outage {
				sess.TurnError = "503 Service Unavailable: no eligible upstream account"
				sess.TurnErrorCode = proto.TurnErrorUpstreamUnavailable
			}
			f.setSessions("box", sess)
			s.superviseJudged(ctx, todoNow(s, todo.ID), time.Now(), tc.check, tc.err)

			got := st.settledIDs()
			if tc.wantSettle && (len(got) != 1 || got[0] != todo.ID) {
				t.Fatalf("settled ids after %s = %v, want [%s]", tc.name, got, todo.ID)
			}
			if !tc.wantSettle && len(got) != 0 {
				t.Fatalf("settled ids after %s = %v, want none", tc.name, got)
			}
		})
	}
}

// While the judge is down, every stopped task is told unjudged with the same reason. Those stops are not urgent: they
// wait for the ordinary spacing and go out together, instead of each waking the main conversation two minutes after
// the last. An unjudged stop the judge did read (unsure) stays urgent.
func TestJudgeOutageStopsAreNotUrgent(t *testing.T) {
	down := superviseSignal{Todo: "todo_1", Kind: sigUnjudged, Key: "k1", Detail: "判定模型未配置", JudgeDown: true}
	unsure := superviseSignal{Todo: "todo_2", Kind: sigUnjudged, Key: "k2", Detail: "看不出做没做完"}
	if down.immediate() || down.waitsOnDecision() || !unsure.immediate() {
		t.Fatalf("urgent: down %v (decision %v), unsure %v", down.immediate(), down.waitsOnDecision(), unsure.immediate())
	}
	p := superviseTimings{gather: time.Second, every: 10 * time.Minute, urgent: 2 * time.Minute}
	now := time.Now()
	down.At, unsure.At = now, now
	if wait, ok := digestWait(now, now, []superviseSignal{down}, p); !ok || wait < 9*time.Minute {
		t.Fatalf("a judge-outage stop is due in %s after a message", wait)
	}
	if wait, ok := digestWait(now, now, []superviseSignal{unsure}, p); !ok || wait > 3*time.Minute {
		t.Fatalf("an unsure stop is due in %s after a message", wait)
	}
	// Several stops during the outage are due together, with the first.
	other := down
	other.Todo, other.Key, other.At = "todo_3", "k3", now.Add(time.Minute)
	if a, _ := digestWait(now, now, []superviseSignal{down, other}, p); a > 10*time.Minute {
		t.Fatalf("two outage stops are due in %s", a)
	}
}

// End to end with no model set up for the judge: the stop still reaches the supervisor, marked as a judge outage on
// the signal and on the turn's ledger (so a replay after a restart is batched as the first telling was).
func TestJudgeWithoutModelMarksTheStopAsOutage(t *testing.T) {
	fastJudgeRetry(t)
	s, f, todo := newSupervisedService(t)
	f.pageTurns = true
	f.mu.Lock()
	f.hello.Models.AI, f.hello.Models.TriageAI = ai.Config{}, nil
	f.mu.Unlock()
	s.settingsChanged(context.Background())
	f.setItems(text("assistant", fullReport))
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, fullReport, 0)
	waitFor(t, "the supervisor's message", func() bool { return len(f.notices()) == 1 })
	e, ok := s.turnOf(context.Background(), todo.ID)
	if !ok || e.Signal == nil || e.Signal.Kind != sigUnjudged || !e.Signal.JudgeDown {
		t.Fatalf("turn ledger: %+v", e.Signal)
	}
}
