//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery/deliverytest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/decisioncard"
)

func conclusionBubble(t *testing.T, onlyConclusions bool, fn func(t *testing.T, s *Service, f *fakeHub, todo Todo, posts func() []string)) {
	t.Helper()
	inBubble(true, func(t *testing.T) {
		s, f := quietIn(t, nil)
		endFleetQueue(t, s)
		todo := dispatchReviewTask(t, s, f)
		fn(t, s, f, todo, bubbleReportCards(t, s, f, onlyConclusions))
	})(t)
}

// A supervised research task that ends with "cannot be done" is one card: that verdict, the reason, the link; its closing is not a line of the task report as well. The supervisor checked it, so the card says so and nothing waits for the owner's "OK" (#3240).
func TestSupervisedCannotBeDoneIsOneConclusionCard(t *testing.T) {
	needsLarkLayer(t)
	conclusionBubble(t, false, func(t *testing.T, s *Service, f *fakeHub, todo Todo, posts func() []string) {
		waitsForReview(t, s, f, todo.ID, "查了，对方接口不对外开放，直连做不了。文档 https://docs.example.com/api")
		waitFor(t, "the turn's report", func() bool { return len(cardsWith(posts(), "这一轮做完")) == 1 }) // the switch is off: as before
		before := len(posts())
		res := reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "outcome": "cannot", "reason": "对方接口不对外开放",
			"link": "https://docs.example.com/api", "note": "调研结论：做不了"})
		if !strings.Contains(res, "conclusion card") {
			t.Fatalf("the review's answer does not say the card went out: %s", res)
		}
		elapse(6 * testReportDelay)
		after := posts()[before:]
		if len(after) != 1 {
			t.Fatalf("%d cards after the review, want the conclusion only:\n%s", len(after), strings.Join(after, "\n---\n"))
		}
		card := after[0]
		for _, want := range []string{"结论：修登录崩溃", "⛔ 做不了：对方接口不对外开放", "https://docs.example.com/api", "督办已核对证据"} {
			if !strings.Contains(card, want) {
				t.Errorf("card lacks %q:\n%s", want, card)
			}
		}
		if strings.Contains(card, `"a":"accept"`) {
			t.Errorf("the card still asks the owner:\n%s", card)
		}
		if strings.Contains(card, "🏁") || strings.Contains(card, "改了什么") {
			t.Fatalf("not a conclusion card:\n%s", card)
		}
		a := askOf(s, todo.ID)
		if a == nil || !a.Conclusion || a.Outcome != acceptance.OutcomeCannot || a.MessageID == "" || a.AcceptedAt.IsZero() || !a.BySupervisor {
			t.Fatalf("ask %+v", a)
		}
		ctx := context.Background()
		if _, total := s.snapshotUnaccepted(ctx, s.location(ctx)); total != 0 {
			t.Fatalf("%d waiting for the owner", total)
		}
	})
}

// A conclusion with no link given takes the task's own: a web address in the review's evidence before the agent's chat.
func TestConclusionFindsItsLink(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, posts, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "做完了")
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "note": "做完了",
		"checks": []ReviewCheck{
			{Criterion: "PR 合并到 master", Met: true, Evidence: "https://github.com/o/r/pull/7 merged"},
			{Criterion: "浅色 / 深色截图贴进 PR", Met: true, Evidence: "both screenshots verified"},
		}})
	cards := cardsWith(posts(), "结论：")
	if len(cards) != 1 || !strings.Contains(cards[0], "https://github.com/o/r/pull/7") || !strings.Contains(cards[0], "✅ 做完了：做完了") {
		t.Fatalf("cards %q", cards)
	}
}

// Deployed work keeps its "Please verify" card, now with the verdict line on top; the review that accepts the task then sends no second card.
func TestDeployedWorkKeepsPleaseVerifyWithTheVerdictOnTop(t *testing.T) {
	needsLarkLayer(t)
	conclusionBubble(t, false, func(t *testing.T, s *Service, f *fakeHub, todo Todo, posts func() []string) {
		s.ownerVerifiesAll = true
		f.judge = `{"changed":"飞书机器人多了任务进展开关","link":"https://hub.example.com/settings?tab=feishu","how":"打开设置看开关"}`
		agentTurn(s, f, proto.StatusWorking, "", 0)
		s.setTaskStage(t.Context(), todo.ID, "", "https://github.com/o/r/pull/9")
		s.setTaskDelivery(t.Context(), todo.ID, stages.TodoDelivery{State: stages.DeliveryLive, At: time.Now()})
		turnWithRecordedDeployment(t, s, f)
		waitFor(t, "the 请验收 card", func() bool { a := askOf(s, todo.ID); return a != nil && a.MessageID != "" })
		card := acceptCardOf(posts())
		top, lines := strings.Index(card, "✅ 做完了：已部署，按下面验收"), strings.Index(card, "改了什么")
		if top < 0 || lines < 0 || top > lines {
			t.Fatalf("the verdict line is not on top of the three lines:\n%s", card)
		}
		f.judge = `{"verdict":"done","reason":"已部署"}`
		elapse(time.Millisecond) // Give the next turn its own timestamp.
		agentTurn(s, f, proto.StatusWorking, "", 0)
		turnWithRecordedDeployment(t, s, f)
		waitFor(t, "the review", func() bool { return todoNow(s, todo.ID).Supervision.State == todobook.ReviewPending })
		reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "note": "上线了", "checks": completeReviewChecks(todoNow(s, todo.ID))})
		elapse(6 * testReportDelay)
		if n := len(cardsWith(posts(), "结论：")); n != 0 {
			t.Fatalf("%d conclusion cards for deployed work", n)
		}
		if n := countAcceptCards(posts()); n != 1 {
			t.Fatalf("%d 请验收 cards", n)
		}
		// The supervisor checked it: its "Please verify" is passed for the owner, who is not asked to press "Pass" (#3240).
		ctx := context.Background()
		if a := askOf(s, todo.ID); a == nil || a.AcceptedAt.IsZero() || !a.BySupervisor {
			t.Fatalf("the ask is not passed by the supervisor: %+v", a)
		}
		if _, total := s.snapshotUnaccepted(ctx, s.location(ctx)); total != 0 {
			t.Fatalf("%d still waiting for the owner", total)
		}
	})
}

// A task sent back twice and still short goes to the owner only as a decision they can answer (#3804): a third rework that states none is refused and changes nothing, so the supervisor states one; with one, the card asks that, not with the rework the agent was told.
func TestReworkOverAsksTheOwnerHowToGoOn(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, posts, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "补了一部分")
	if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool { v.Round = todobook.MaxReworkRounds; return true }); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "rework", "note": "把深色截图补上，再跑一遍 CI"})
	_, err := s.runTool(context.Background(), "server", "conv1", "task_review", raw)
	if err == nil || !strings.Contains(err.Error(), "sent back 2 times") || !strings.Contains(err.Error(), "why_owner") {
		t.Fatalf("a third rework with no decision: %v", err)
	}
	if v := todoNow(s, todo.ID).Supervision; v.State != todobook.ReviewPending || len(v.Reviews) != 0 || askOf(s, todo.ID) != nil {
		t.Fatalf("the refused rework changed the task: %+v, ask %+v", v, askOf(s, todo.ID))
	}
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "rework", "note": "把深色截图补上，再跑一遍 CI",
		"why_owner": "priority", "reason": "返工了 2 轮还没做完，接下来怎么办", "recommend": "再返工一轮",
		"options":         []map[string]string{{"label": "就这样收下", "leads_to": "缺深色截图，直接合并"}, {"label": "再返工一轮", "leads_to": "再等大约半小时"}},
		"cost_of_waiting": "PR 一直开着"})
	cards := cardsWith(posts(), "拍板：")
	if len(cards) != 1 || !strings.Contains(cards[0], "🤔 要你拍板：返工了 2 轮还没做完，接下来怎么办") || !strings.Contains(cards[0], `"content":"待拍板"`) || strings.Contains(cards[0], "深色截图补上") {
		t.Fatalf("cards %q", cards)
	}
	// The recommended option is listed first whatever order the review gave them in.
	if a := askOf(s, todo.ID); a == nil || len(a.Options) != 2 || a.Options[0].Label != "再返工一轮" || todoNow(s, todo.ID).Supervision.State != todobook.ReviewNeedsUser {
		t.Fatalf("ask %+v", a)
	}
}

// "Needs your decision" carries the recommended option: "OK" takes it, which goes into the task's agent; the card is over then.
func TestDecisionCarriesTheRecommendationAndOKTakesIt(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, posts, notes := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	res := reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%",
		"note": "要用户定上线方式"})
	if !strings.Contains(res, `"OK" takes the recommendation`) {
		t.Fatalf("answer: %s", res)
	}
	cards := cardsWith(posts(), "拍板：")
	if len(cards) != 1 {
		t.Fatalf("%d decision cards", len(cards))
	}
	for _, want := range []string{"待拍板", "🤔 要你拍板：先灰度还是直接全量", "推荐：先灰度 10%", "按推荐来", "回「OK」就按推荐来"} {
		if !strings.Contains(cards[0], want) {
			t.Errorf("card lacks %q:\n%s", want, cards[0])
		}
	}
	// Any collapsible details panel rendered on a decision card must use the bordered chevron Panel style.
	decisioncard.AssertStyledDecisionPanelAndCardLimits(t, cards[0], false)
	mid := askOf(s, todo.ID).MessageID
	sent := len(sentToAgent(f))
	if !s.acceptReply(context.Background(), "om_ok", "OK", false, mid) {
		t.Fatal("not taken")
	}
	got := sentToAgent(f)[sent:]
	if len(got) != 1 || !strings.Contains(got[0], "先灰度 10%") {
		t.Fatalf("to the agent: %q", got)
	}
	if n := notes(); len(n) == 0 || !strings.Contains(n[len(n)-1], "按推荐来") {
		t.Fatalf("notes %q", n)
	}
	// Decided: the task no longer waits for the owner, so the agent's next stop goes back to the supervisor.
	if st := todoNow(s, todo.ID).Supervision.State; st == todobook.ReviewNeedsUser {
		t.Fatalf("still waits for the owner: %q", st)
	}
	// Taken once: a second "OK" takes nothing more.
	s.acceptReply(context.Background(), "om_ok2", "OK", false, mid)
	if n := len(sentToAgent(f)); n != sent+1 {
		t.Fatalf("%d sends after a second OK", n-sent)
	}
}

// With only_conclusions on, a task's turn ending (an intermediate state) is not pushed; its conclusion still is.
func TestOnlyConclusionsPushesNoProgress(t *testing.T) {
	needsLarkLayer(t)
	conclusionBubble(t, true, func(t *testing.T, s *Service, f *fakeHub, todo Todo, posts func() []string) {
		waitsForReview(t, s, f, todo.ID, "查完了，可以做，方案见 https://docs.example.com/plan")
		elapse(6 * testReportDelay)
		if p := posts(); len(p) != 0 {
			t.Fatalf("pushed before the conclusion:\n%s", strings.Join(p, "\n---\n"))
		}
		reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "reason": "能做，方案已写好", "link": "https://docs.example.com/plan",
			"checks": completeReviewChecks(todoNow(s, todo.ID))})
		elapse(6 * testReportDelay)
		if p := posts(); len(p) != 1 || !strings.Contains(p[0], "✅ 做完了：能做，方案已写好") {
			t.Fatalf("posts:\n%s", strings.Join(p, "\n---\n"))
		}
	})
}

// The web briefing, the briefing's Lark card and the board say the conclusion in the same words as its own card.
func TestBriefingSaysTheSameVerdictAsTheCard(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, posts, _ := conclusionService(t, false)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "查了，做不了")
	judgeConcluded(t, s, todo.ID)
	const verdict = "⛔ 做不了：对方接口不对外开放"
	if len(cardsWith(posts(), botcard.EscapeMarkdown(verdict))) != 1 {
		t.Fatalf("the card does not say %q", verdict)
	}
	if s.briefingOn() {
		facts := s.briefFactsAt(ctx, time.Now(), "")
		body := s.briefBodyOf(facts, "早报")
		var row *briefBodyRow
		for i := range body.Accept {
			if body.Accept[i].ID == todo.ID {
				row = &body.Accept[i]
			}
		}
		if row == nil || row.Verdict != verdict || row.Outcome != acceptance.OutcomeCannot {
			t.Fatalf("the brief's row %+v", row)
		}
		card, _, _ := s.briefCard(facts, "早报", "")
		if js := card.JSON(); !strings.Contains(js, botcard.EscapeMarkdown(verdict)) || !strings.Contains(js, "知道了") {
			t.Fatalf("the briefing card does not say it:\n%s", js)
		}
	}
	var onBoard bool
	for _, r := range s.boardRows(ctx, s.botLang(ctx), s.webBase(ctx), time.Now()) {
		onBoard = onBoard || r.id == todo.ID && strings.Contains(r.summary, verdict)
	}
	if !onBoard {
		t.Fatal("the board does not say it")
	}
}

// A recommendation whose transport fails is still the owner's recorded choice. The web receipt says delivery is pending, the round ends, and a repeat replays the same receipt instead of inserting another decision.
func TestRecommendationCannotReachTheAgentStillRecordsTheAnswer(t *testing.T) {
	database := todoTestDB(t)
	s, f, todo, _, _ := conclusionServiceOn(t, database, false)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%"})
	a := askOf(s, todo.ID)
	f.mu.Lock()
	f.failSend = errors.New("node down")
	f.mu.Unlock()
	asked, _ := json.Marshal(a.AskedAt)
	body := `{"asked_at":` + string(asked) + `}`
	status, reply := serveJSON(t, s, "POST", "/api/v1/todos/"+todo.ID+"/accept", "zh-Hans", body)
	if status != http.StatusAccepted || reply["delivered"] != "pending" {
		t.Fatalf("the web button: %d %v", status, reply)
	}
	if got := askOf(s, todo.ID); got.AcceptedAt.IsZero() || got.Answer == nil || todoNow(s, todo.ID).Supervision.State == todobook.ReviewNeedsUser {
		t.Fatalf("answer not settled: %+v", got)
	}
	rows, err := database.ListTodoDecisions(ctx, todo.ID, true)
	if err != nil || len(rows) != 1 || rows[0].Choice != "先灰度 10%" {
		t.Fatalf("decisions: %+v %v", rows, err)
	}
	status, reply = serveJSON(t, s, "POST", "/api/v1/todos/"+todo.ID+"/accept", "zh-Hans", body)
	if status != http.StatusAccepted || reply["delivered"] != "pending" {
		t.Fatalf("the repeated press: %d %v", status, reply)
	}
	rows, err = database.ListTodoDecisions(ctx, todo.ID, true)
	if err != nil || len(rows) != 1 {
		t.Fatalf("repeat inserted another decision: %+v %v", rows, err)
	}
}

// Hold the automatic send's session lookup while the user completes the task. The request context marks only that lookup, not completion's publication or outcome reads.
type conclusionLookupKey struct{}
type conclusionLookupHub struct {
	*fakeHub
	entered, release chan struct{}
}

func (h *conclusionLookupHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == DeviceSessionsList && ctx.Value(conclusionLookupKey{}) != nil {
		close(h.entered)
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.fakeHub.DeviceCall(ctx, p)
}

func TestLateTaskDecisionDoesNotSendAfterCompletion(t *testing.T) {
	for _, action := range []string{"recommendation", "rework"} {
		for _, reopen := range []bool{false, true} {
			name := action + map[bool]string{false: "/done", true: "/reopened"}[reopen]
			t.Run(name, func(t *testing.T) {
				s, f, todo := newSupervisedService(t)
				f.setSessions("box", idleAgent(time.Now().Add(-time.Hour)))
				reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "Choose a rollout", "recommend": "Use staged rollout"})
				a := askOf(s, todo.ID)
				h := &conclusionLookupHub{fakeHub: f, entered: make(chan struct{}), release: make(chan struct{})}
				setHub(s, h)
				var release sync.Once
				defer release.Do(func() { close(h.release) })
				ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), conclusionLookupKey{}, true), 5*time.Second)
				defer cancel()
				done := make(chan error, 1)
				sent := len(sentToAgent(f))
				go func() {
					var err error
					if action == "recommendation" {
						_, err = s.acceptTry(ctx, todo.ID, a.MessageID)
					} else {
						raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "rework", "note": "Run one more test"})
						_, err = s.toolTaskReview(ctx, "conv1", raw)
					}
					done <- err
				}()
				select {
				case <-h.entered:
				case <-ctx.Done():
					t.Fatal("automatic send did not reach session lookup")
				}
				e := &todoEnv{t: t, s: s, f: f}
				e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
				if reopen {
					e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":false}`)
				}
				release.Do(func() { close(h.release) })
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("stale automatic send was not refused")
					}
				case <-ctx.Done():
					t.Fatal("automatic send did not finish after lookup was released")
				}
				if got := len(sentToAgent(f)); got != sent {
					t.Fatalf("stale %s sent %d messages after completion", action, got-sent)
				}
				if listedAsk(t, s, todo.ID) != nil {
					t.Fatal("the old decision is still pending")
				}
				if !reopen {
					s.taskWorking(context.Background(), "box", "s1", turns.StartRow{})
					if got := todoNow(s, todo.ID); got.DoneAt == nil || got.DoneBy != "" {
						t.Fatalf("late supervisor work changed the user's completion: %+v", got)
					}
				}
			})
		}
	}
}

// A task-card message still goes through, but an unknown stop needs a successor, not an implicit resume.
func TestCompletedTaskDirectMessageStillReachesAgent(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	c := idleAgent(time.Now().Add(-time.Hour))
	c.Status, c.PaneID = proto.StatusOffline, ""
	f.setSessions("box", c)
	e := &todoEnv{t: t, s: s, f: f}
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
	sent := len(sentToAgent(f))
	started := len(startCalls(f))
	if _, err := s.routeToTask(context.Background(), todo.Origin, todo.ID, "Check one more case"); err != nil {
		t.Fatal(err)
	}
	starts := startCalls(f)[started:]
	prompt := ""
	if len(starts) == 1 {
		prompt, _ = starts[0]["prompt"].(string)
	}
	if len(sentToAgent(f)) != sent || len(starts) != 1 || starts[0]["resume_session_id"] != nil ||
		!strings.HasSuffix(prompt, "Check one more case") {
		t.Fatalf("unknown stop was resumed or lost the user's message: %v", starts)
	}
	s.taskWorking(context.Background(), "box", "s1", turns.StartRow{})
	if todoNow(s, todo.ID).DoneAt == nil {
		t.Fatal("direct user input reopened a user-completed task")
	}
}

// A recommendation is recorded in the to-do's decisions only once it reached the agent: a send that fails records nothing, and the retry that goes through records it once.
func TestRecommendationIsRecordedOnlyOnceItReachedTheAgent(t *testing.T) {
	database := todoTestDB(t)
	f := newFakeHub().withMachine()
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Title: "上线", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle})
	s := newKBServiceOn(t, f, database)
	shortAgentReach(s)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "上线方式", "定上线方式", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1", "上线", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	decisions := func() []db.TodoDecisionRow {
		list, err := database.ListTodoDecisions(ctx, todo.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	a := acceptance.Ask{Conclusion: true, Outcome: acceptance.OutcomeDecide, Reason: "先灰度还是直接全量", Recommend: "先灰度 10%"}
	f.mu.Lock()
	f.failSend = errors.New("node down")
	f.mu.Unlock()
	if _, _, err := s.takeRecommendation(ctx, todo.ID, a); err == nil {
		t.Fatal("no error while the agent cannot be reached")
	}
	if list := decisions(); len(list) != 0 {
		t.Fatalf("recorded though it did not reach the agent: %+v", list)
	}
	f.mu.Lock()
	f.failSend = nil
	f.mu.Unlock()
	if _, _, err := s.takeRecommendation(ctx, todo.ID, a); err != nil {
		t.Fatal(err)
	}
	if list := decisions(); len(list) != 1 || list[0].Choice != "先灰度 10%" {
		t.Fatalf("decisions after the retry: %+v", list)
	}
}

// A failed recommendation transport returns 202 pending after committing the decision, not the old 502 accept_not_taken that claimed nothing had been recorded.
func TestAcceptRouteRecordsRecommendationBeforeDeliveryFailure(t *testing.T) {
	database := todoTestDB(t)
	s, f, todo, _, _ := conclusionServiceOn(t, database, false)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%"})
	a := askOf(s, todo.ID)
	f.mu.Lock()
	f.failSend = errors.New("node down")
	f.mu.Unlock()
	asked, _ := json.Marshal(a.AskedAt)
	status, body := serveJSON(t, s, "POST", "/api/v1/todos/"+todo.ID+"/accept", "zh-Hans", `{"asked_at":`+string(asked)+`}`)
	if status != http.StatusAccepted || body["delivered"] != "pending" {
		t.Fatalf("%d %v, want recorded pending", status, body)
	}
	rows, err := database.ListTodoDecisions(ctx, todo.ID, true)
	if err != nil || len(rows) != 1 {
		t.Fatalf("decision not recorded: %+v %v", rows, err)
	}
	if got := askOf(s, todo.ID); got.AcceptedAt.IsZero() || got.Answer == nil {
		t.Fatalf("ask not settled: %+v", got)
	}
}

// The web button's answer says it in the request's language (whatever the bot's): a 502's error, and the reason a recorded decision did not reach its Agent (an offline computer, which the hub words itself, #17431), not the default language.
func TestAcceptRouteReasonReadsInTheRequestLanguage(t *testing.T) {
	for _, tc := range []struct {
		bot, request string
		want         i18n.Lang
	}{
		{"en", "zh-Hans", i18n.ZhHans},
		{"zh-Hans", "en", i18n.En},
	} {
		for _, offline := range []bool{true, false} {
			s, f, todo, _, _ := conclusionService(t, false)
			f.mu.Lock()
			f.hello.Locale = tc.bot
			f.mu.Unlock()
			waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
			reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%"})
			a := askOf(s, todo.ID)
			f.mu.Lock()
			f.failSend = errors.New("node down")
			if offline {
				f.failSend = i18n.Err("assistant-tasks.route_offline")
			}
			f.mu.Unlock()
			asked, _ := json.Marshal(a.AskedAt)
			status, body := serveJSON(t, s, "POST", "/api/v1/todos/"+todo.ID+"/accept", tc.request, `{"asked_at":`+string(asked)+`}`)
			if offline {
				if want := i18n.T(tc.want, "assistant-tasks.route_offline"); status != http.StatusOK || body["delivered"] != "none" || body["reason"] != want {
					t.Fatalf("bot %s, request %s: %d %v, want reason %q", tc.bot, tc.request, status, body, want)
				}
				continue
			}
			if status != http.StatusAccepted || body["delivered"] != "pending" {
				t.Fatalf("bot %s, request %s: %d %v, want recorded pending", tc.bot, tc.request, status, body)
			}
		}
	}
}

// A reply on a Lark card claims this exact decision. Only proven non-delivery
// permits handing it back, including after a manager restart.
func TestDecisionAnsweredInWordsStaysDecidedWhenTheSendFails(t *testing.T) {
	needsLarkLayer(t)
	deliverytest.CheckFeishuReplies(t, todoTestDB, func(t *testing.T, database *db.DB) deliverytest.Feishu {
		s, f, todo, _, notes := conclusionServiceOn(t, database, false)
		waitsForReview(t, s, f, todo.ID, "Two options are ready.")
		reviewTask(t, s, todo.ID, rolloutDecision())
		s.stopSuperviseTimers()
		agentAtWork(f, todo)
		a, link := askOf(s, todo.ID), todo.Agents[0]
		return deliverytest.Feishu{
			Handback: deliverytest.Handback{Task: todo.ID, Machine: link.MachineID, Session: link.SessionID, AskedAt: a.AskedAt,
				OnNode: func(method string, reply deliverytest.NodeReply) { f.answerNode(method, reply) },
				Restart: func(...Store) {
					s = newServiceOn(t, f, database)
					s.stopSuperviseTimers()
					setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
					if !s.accept.Ready(context.Background()) {
						t.Fatal("the book could not be read")
					}
				},
				Receipt: func() *agentdelivery.DecisionAnswerReceipt { return askOf(s, todo.ID).Answer },
				Wake:    func() { wakeRound(s) },
				Sent:    func() []map[string]any { return assistantSendsTo(f, "conv1") },
			},
			Lang: s.botLang(t.Context()), Notes: notes,
			Reply: func(message, choice string) bool {
				return s.acceptReply(t.Context(), message, choice, false, a.MessageID)
			},
			Answered: func() bool {
				return !askOf(s, todo.ID).AcceptedAt.IsZero() && todoNow(s, todo.ID).Supervision.State != todobook.ReviewNeedsUser
			},
			Reconcile: func() error {
				if err := s.ensureTodosLoaded(t.Context()); err != nil {
					return err
				}
				return s.deliverRecordedDecision(t.Context(), todo.ID, a.AskedAt)
			},
		}
	})
}

func TestFeishuConclusionQuestionGoesToSupervisorWithoutAnswering(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "Two options: start with ten percent or defer the rollout.")
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "Which rollout do you want?", "recommend": "Start with ten percent"})
	a := askOf(s, todo.ID)
	before := len(sentToAgent(f))
	var ev botcard.MessageEvent
	ev.Message.ChatType, ev.Message.ParentID, ev.Message.MessageType = "p2p", a.MessageID, "text"
	ev.Message.MessageID, ev.Message.Content = "om_background", `{"text":"能补充一下这个决定的背景吗"}`
	feishuSay(t, s, f, nil, ev, "")
	task := todoNow(s, todo.ID)
	if got := askOf(s, todo.ID); got == nil || !got.AcceptedAt.IsZero() || task.Supervision.State != todobook.ReviewNeedsUser ||
		task.DoneAt != nil || len(sentToAgent(f)) != before {
		t.Fatalf("the question changed the decision or sent to the Agent: ask=%+v task=%+v sends=%v", got, task.Supervision, sentToAgent(f))
	}
	text := sendOnceText(f)
	if !strings.Contains(text, "能补充一下这个决定的背景吗") || !strings.Contains(text, todo.ID) {
		t.Fatalf("question and task context did not reach supervisor: %q", text)
	}
	// The existing option still answers this exact card after the clarification.
	ev.Message.MessageID, ev.Message.Content = "om_choice", `{"text":"B"}`
	feishuSay(t, s, f, nil, ev, "")
	if got := askOf(s, todo.ID); got == nil || got.AcceptedAt.IsZero() {
		t.Fatalf("explicit option did not answer: %+v", got)
	}
	sends := sentToAgent(f)[before:]
	if len(sends) != 1 || !strings.Contains(sends[0], "先不动") {
		t.Fatalf("agent got %v, want just the selected option", sends)
	}
}

// Verification asks (!a.Conclusion) reflect the to-do's effective delivery state across locales and every surface (Lark card, GET /todos ask, briefing feed, briefing card, snapshot), while preserving empty outcome (#14539).
func TestConclusionVerificationCopyFollowsDeliveryState(t *testing.T) {
	verifyAsk := &acceptance.Ask{}
	for _, tc := range []struct {
		name     string
		lang     i18n.Lang
		delivery *stages.TodoDelivery
		want     string
	}{
		{"zh live", i18n.ZhHans, &stages.TodoDelivery{State: stages.DeliveryLive}, "✅ 做完了：已部署，按下面验收"},
		{"zh pr", i18n.ZhHans, &stages.TodoDelivery{State: stages.DeliveryPR}, "✅ 做完了：停在 PR，未部署，按下面验收"},
		{"zh merged", i18n.ZhHans, &stages.TodoDelivery{State: stages.DeliveryMerged}, "✅ 做完了：已合未部署，按下面验收"},
		{"zh off", i18n.ZhHans, &stages.TodoDelivery{State: stages.DeliveryOff, Gate: "Feature disabled by default"}, "✅ 做完了：已部署但默认关着，按下面验收"},
		{"zh none", i18n.ZhHans, &stages.TodoDelivery{State: stages.DeliveryNone}, "✅ 做完了：请验收结果"},
		{"zh nil", i18n.ZhHans, nil, "✅ 做完了：请验收结果"},
		{"en live", i18n.En, &stages.TodoDelivery{State: stages.DeliveryLive}, "✅ Done: deployed, check it below"},
		{"en pr", i18n.En, &stages.TodoDelivery{State: stages.DeliveryPR}, "✅ Done: PR open, not deployed yet; check it below"},
		{"en merged", i18n.En, &stages.TodoDelivery{State: stages.DeliveryMerged}, "✅ Done: merged, not deployed yet; check it below"},
		{"en off", i18n.En, &stages.TodoDelivery{State: stages.DeliveryOff, Gate: "Feature disabled by default"}, "✅ Done: deployed, off by default; check it below"},
		{"en none", i18n.En, &stages.TodoDelivery{State: stages.DeliveryNone}, "✅ Done: please verify the result below"},
		{"en nil", i18n.En, nil, "✅ Done: please verify the result below"},
		{"ja live", i18n.Ja, &stages.TodoDelivery{State: stages.DeliveryLive}, "✅ 完了：デプロイ済み。下の手順で確認してください"},
		{"ja pr", i18n.Ja, &stages.TodoDelivery{State: stages.DeliveryPR}, "✅ 完了：PR で停止中・未デプロイ。下の手順で確認してください"},
		{"ja merged", i18n.Ja, &stages.TodoDelivery{State: stages.DeliveryMerged}, "✅ 完了：マージ済み・未デプロイ。下の手順で確認してください"},
		{"ja off", i18n.Ja, &stages.TodoDelivery{State: stages.DeliveryOff, Gate: "Feature disabled by default"}, "✅ 完了：デプロイ済み・既定でオフ。下の手順で確認してください"},
		{"ja none", i18n.Ja, &stages.TodoDelivery{State: stages.DeliveryNone}, "✅ 完了：結果を確認してください"},
		{"ja nil", i18n.Ja, nil, "✅ 完了：結果を確認してください"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := verdictText(tc.lang, verifyAsk, tc.delivery); got != tc.want {
				t.Fatalf("verdictText(%q, %+v) = %q, want %q", tc.lang, tc.delivery, got, tc.want)
			}
		})
	}
	// A conclusion keeps its own reason regardless of delivery state.
	concl := &acceptance.Ask{Conclusion: true, Outcome: acceptance.OutcomeDone, Reason: "已完成方案"}
	if got := verdictText(i18n.ZhHans, concl, &stages.TodoDelivery{State: stages.DeliveryMerged}); got != "✅ 做完了：已完成方案" {
		t.Fatalf("conclusion verdictText = %q", got)
	}

	// End-to-end: accepted + user_check with delivery.state=merged under default delivery_gate=merged must never
	// claim "已部署，按下面验收" on any surface, and must keep Outcome == "".
	needsLarkLayer(t)
	s, f, todo, posts, _ := conclusionService(t, false)
	ctx := t.Context()
	s.setTaskDelivery(ctx, todo.ID, stages.TodoDelivery{State: stages.DeliveryMerged, Gate: "等待部署", Unblock: stages.UnblockOther, At: time.Now().UTC()})
	waitsForReview(t, s, f, todo.ID, "PR 已合并，等待部署。")
	reviewTask(t, s, todo.ID, map[string]any{
		"verdict":    "accepted",
		"user_check": true,
		"note":       "合并完成，请验收",
		"checks":     completeReviewChecks(todoNow(s, todo.ID)),
	})
	waitFor(t, "user_check accept card", func() bool { a := askOf(s, todo.ID); return a != nil && a.MessageID != "" })

	const wantVerdict = "✅ 做完了：已合未部署，按下面验收"
	const forbidden = "已部署，按下面验收"

	// 1. Lark accept card
	card := acceptCardOf(posts())
	if !strings.Contains(card, wantVerdict) || strings.Contains(card, forbidden) {
		t.Fatalf("accept card verdict mismatch:\n%s", card)
	}

	// 2. todoAsks (GET /api/v1/todos) preserves empty Outcome and AskedAt
	asks := s.todoAsks(ctx)
	gotAsk, ok := asks[todo.ID]
	if !ok {
		t.Fatalf("todoAsks missing %s", todo.ID)
	}
	if gotAsk.Verdict != wantVerdict || gotAsk.Outcome != "" || gotAsk.AskedAt.IsZero() {
		t.Fatalf("todoAsks[%s] = %+v, want verdict=%q outcome=\"\" non-zero asked_at", todo.ID, gotAsk, wantVerdict)
	}

	// 3. Briefing feed and briefing card
	t.Run("briefing", func(t *testing.T) {
		needsBriefingModule(t)
		facts := s.briefFactsAt(ctx, time.Now(), "")
		body := s.briefBodyOf(facts, "早报")
		var row *briefBodyRow
		for i := range body.Accept {
			if body.Accept[i].ID == todo.ID {
				row = &body.Accept[i]
			}
		}
		if row == nil || row.Verdict != wantVerdict || row.Outcome != "" {
			t.Fatalf("brief body row = %+v, want verdict=%q outcome=\"\"", row, wantVerdict)
		}
		briefCard, _, _ := s.briefCard(facts, "早报", "")
		if js := briefCard.JSON(); !strings.Contains(js, botcard.EscapeMarkdown(wantVerdict)) || strings.Contains(js, forbidden) {
			t.Fatalf("brief card verdict mismatch:\n%s", js)
		}
	})

	// 4. Snapshot
	snap, total := s.snapshotUnaccepted(ctx, s.location(ctx))
	if total != 1 || len(snap) != 1 || snap[0].Verdict != wantVerdict {
		t.Fatalf("snapshotUnaccepted = (%+v, %d), want verdict=%q", snap, total, wantVerdict)
	}

	// 5. Effective delivery (currentDelivery): a recorded pr hold promoted to merged by polled PR facts uses merged copy.
	prURL := "https://github.com/o/r/pull/42"
	now := time.Now().UTC()
	s.setTaskStage(ctx, todo.ID, "review", prURL)
	s.setTaskDelivery(ctx, todo.ID, stages.TodoDelivery{State: stages.DeliveryPR, Gate: "等待合入", Unblock: stages.UnblockOther, At: now.Add(-time.Minute)})
	if err := s.applyPRStatus(ctx, todoNow(s, todo.ID), stages.TodoPRStatus{URL: prURL, State: "merged", CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
	if got := s.todoAsks(ctx)[todo.ID].Verdict; got != wantVerdict {
		t.Fatalf("currentDelivery-promoted verdict = %q, want %q", got, wantVerdict)
	}
}

// askConclusion preserves a legacy needs_user decision's full multi-paragraph Reason up to decisionReasonMaxRunes (2000) for API clients, splits out a concise <=120-rune Headline plus collapsible EvidenceDetail, tightens leads_to and cost_of_waiting to <=80 runes (routing overflow into EvidenceDetail without loss), and keeps summaries compact.
func TestAskConclusionPreservesLongDecisionTextAndCompactSummary(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "MR is ready and waiting on reviewer assignment.")
	para1 := "Context: " + strings.Repeat("a", 180)
	para2 := "Question: " + strings.Repeat("b", 180)
	rawReason := "  " + para1 + "\r\n\r\n\r\n  " + para2 + "  \n"
	wantReason := para1 + "\n\n" + para2
	longLeads := "Assigns service-alpha reviewers now and enables automated checks across every release branch immediately without waiting."
	longCost := "Leaving the release train paused delays downstream verification and extends the freeze window across two cycles."
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"reason":          rawReason,
		"recommend":       "Assign reviewers now",
		"cost_of_waiting": longCost,
		"options": []map[string]any{
			{"label": "Assign reviewers now", "leads_to": longLeads},
			{"label": "Wait until tomorrow", "leads_to": "Delays release by one day."},
		},
	})
	a := askOf(s, todo.ID)
	if a == nil || a.Reason != wantReason {
		t.Fatalf("decision reason = %q (len=%d), want %q (len=%d)", a.Reason, utf8.RuneCountInString(a.Reason), wantReason, utf8.RuneCountInString(wantReason))
	}
	if n := utf8.RuneCountInString(a.Headline); n == 0 || n > decisionHeadlineMaxRunes {
		t.Fatalf("headline len=%d, want 1..%d (%q)", n, decisionHeadlineMaxRunes, a.Headline)
	}
	if n := utf8.RuneCountInString(a.CostOfWaiting); n == 0 || n > decisionCostOfWaitingMaxRunes {
		t.Fatalf("cost_of_waiting len=%d, want 1..%d (%q)", n, decisionCostOfWaitingMaxRunes, a.CostOfWaiting)
	}
	if len(a.Options) < 1 || utf8.RuneCountInString(a.Options[0].LeadsTo) > decisionOptionLeadsToMaxRunes {
		t.Fatalf("option[0].LeadsTo len=%d, want <= %d (%q)", utf8.RuneCountInString(a.Options[0].LeadsTo), decisionOptionLeadsToMaxRunes, a.Options[0].LeadsTo)
	}
	// Overflow from long reason stays in EvidenceDetail, while long leads_to and cost_of_waiting keep their full
	// untruncated text in OptionLeadsFull/CostOfWaitingFull for the collapsible panel and Web/API clients.
	if !strings.Contains(a.EvidenceDetail, para2) {
		t.Errorf("EvidenceDetail missing reason overflow %q:\n%s", para2, a.EvidenceDetail)
	}
	if fullOptionLeadsTo(a, 0) != longLeads {
		t.Errorf("fullOptionLeadsTo(0) = %q, want %q", fullOptionLeadsTo(a, 0), longLeads)
	}
	if fullCostOfWaiting(a) != longCost {
		t.Errorf("fullCostOfWaiting = %q, want %q", fullCostOfWaiting(a), longCost)
	}
	ask := listedAsk(t, s, todo.ID)
	if ask == nil || ask["question"] != wantReason {
		t.Fatalf("listed ask.question = %v, want multi-paragraph full reason", ask["question"])
	}
	if ask["cost_of_waiting"] != longCost {
		t.Fatalf("listed ask.cost_of_waiting = %v, want full %q", ask["cost_of_waiting"], longCost)
	}
	if opts, _ := ask["options"].([]any); len(opts) < 1 || opts[0].(map[string]any)["leads_to"] != longLeads {
		t.Fatalf("listed ask.options[0].leads_to = %v, want full %q", ask["options"], longLeads)
	}
	// Single-line summary / push fallback stays compact and free of newlines.
	summary := askSummary(i18n.En, a)
	if strings.Contains(summary, "\n") {
		t.Fatalf("askSummary should stay single-line, got %q", summary)
	}
	if n := utf8.RuneCountInString(summary); n > decisionSummaryMaxRunes+1 {
		t.Fatalf("askSummary len=%d exceeds compact limit %d", n, decisionSummaryMaxRunes+1)
	}

	// Over-limit values still clip cleanly at decisionReasonMaxRunes.
	overLimit := strings.Repeat("x", decisionReasonMaxRunes+100)
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":   "needs_user",
		"reason":    overLimit,
		"recommend": "Assign reviewers now",
	})
	a = askOf(s, todo.ID)
	wantClipped := clip(overLimit, decisionReasonMaxRunes)
	if a == nil || a.Reason != wantClipped {
		t.Fatalf("over-limit decision reason len=%d, want %d", utf8.RuneCountInString(a.Reason), utf8.RuneCountInString(wantClipped))
	}
}

// conclusionLink follows the documented fallback order: explicit link -> stage PR / PRURL -> canonical saved repository delivery PR/MR (skipping reference links) -> note/checks URL -> agent session -> to-do page (#14659).
func TestConclusionLinkFallbackOrderIncludesRepositoryDeliveryPRs(t *testing.T) {
	const (
		explicitLink = "https://docs.example.com/decision/1"
		stagePR      = "https://github.com/example/app/pull/42"
		repoMR       = "https://gitlab.example.com/team/app/-/merge_requests/1468"
		refPR        = "https://github.com/example/upstream/pull/99"
		noteURL      = "https://docs.example.com/from-note"
	)
	st := &fakeTodoRepoStore{
		planMemStore: &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
		repos:        map[string][]repository.TaskRepository{},
	}
	f := newFakeHub().withMachine()
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_me", PublicURL: "https://hub.example.com"}, nil
	})
	s := newServiceOn(t, f, st)
	ctx := t.Context()
	todo, err := s.createTodo(ctx, "Review MR", "Review delivery MR", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1", "Review MR", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}

	// Reference-only repo links do not override a URL in note/checks.
	st.repos[todo.ID] = []repository.TaskRepository{{
		RepoID: "repo_1",
		Links: []repository.TaskLink{
			{Kind: "issue", Number: "10", CanonicalURL: "https://github.com/example/app/issues/10", Role: repository.LinkRoleDelivery},
			{Kind: "pull_request", Number: "99", CanonicalURL: refPR, Role: repository.LinkRoleReference},
		},
	}}
	if got := s.conclusionLink(ctx, todoNow(s, todo.ID), conclusionInput{Note: "See " + noteURL + "."}); got != noteURL {
		t.Fatalf("reference PR should be skipped in favor of note URL: got %q, want %q", got, noteURL)
	}

	// Saved canonical repository delivery MR wins over note/checks URL and agent session link.
	st.repos[todo.ID] = []repository.TaskRepository{{
		RepoID: "repo_1",
		Links: []repository.TaskLink{
			{Kind: "pull_request", Number: "99", CanonicalURL: refPR, Role: repository.LinkRoleReference},
			{Kind: "pull_request", Number: "1468", CanonicalURL: repoMR, Role: repository.LinkRoleDelivery},
		},
	}}
	if got := s.conclusionLink(ctx, todoNow(s, todo.ID), conclusionInput{Note: "See " + noteURL}); got != repoMR {
		t.Fatalf("delivery repository MR fallback: got %q, want %q", got, repoMR)
	}

	// Empty role defaults to delivery (legacy saved links).
	st.repos[todo.ID][0].Links[1].Role = ""
	if got := s.conclusionLink(ctx, todoNow(s, todo.ID), conclusionInput{Note: "See " + noteURL}); got != repoMR {
		t.Fatalf("empty-role delivery repository MR fallback: got %q, want %q", got, repoMR)
	}

	// Stage PR takes precedence over repository delivery MR.
	s.setTaskStage(ctx, todo.ID, "review", stagePR)
	if got := s.conclusionLink(ctx, todoNow(s, todo.ID), conclusionInput{Note: "See " + noteURL}); got != stagePR {
		t.Fatalf("stage PR precedence: got %q, want %q", got, stagePR)
	}

	// Explicit in.Link takes precedence over stage PR.
	if got := s.conclusionLink(ctx, todoNow(s, todo.ID), conclusionInput{Link: explicitLink, Note: "See " + noteURL}); got != explicitLink {
		t.Fatalf("explicit link precedence: got %q, want %q", got, explicitLink)
	}

	// Invalid explicit link (non-http scheme) is ignored and falls back cleanly.
	if got := s.conclusionLink(ctx, todoNow(s, todo.ID), conclusionInput{Link: "javascript:alert(1)"}); got != stagePR {
		t.Fatalf("invalid explicit link fallback: got %q, want %q", got, stagePR)
	}

	// With no PR, repo delivery link, or note URL: falls back to agent session link, then to-do page when no agent.
	plainTodo, err := s.createTodo(ctx, "Plain task", "No PR yet", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, plainTodo.ID, "box", "s1", "Plain task", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	cur := todoNow(s, plainTodo.ID)
	if got := s.conclusionLink(ctx, cur, conclusionInput{}); got != "https://hub.example.com/s/box/s1" {
		t.Fatalf("agent session fallback: got %q", got)
	}
	cur.Agents = nil
	if got := s.conclusionLink(ctx, cur, conclusionInput{}); got != "https://hub.example.com/todos/"+plainTodo.ID {
		t.Fatalf("todo page fallback: got %q", got)
	}
}

// Multi-paragraph long needs_user reasons stay single-line and bounded in boardRows / briefing summaries while the decision card API (listedAsk) still delivers the full multi-paragraph text.
func TestBoardRowsAndBriefAskKeepLongDecisionSummaryCompactSingleLine(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "Release candidate is ready for owner decision.")
	para1 := "Background: " + strings.Repeat("a", 280)
	para2 := "Decision needed: " + strings.Repeat("b", 280)
	fullReason := para1 + "\n\n" + para2
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":   "needs_user",
		"reason":    fullReason,
		"recommend": "Ship today",
		"options": []map[string]any{
			{"label": "Ship today", "leads_to": "Deploys to production tonight."},
			{"label": "Hold", "leads_to": "Waits for tomorrow morning."},
		},
	})

	// Full multi-paragraph text is preserved in TodoAsk.Question, while wire TodoAsk.Verdict stays compact and single-line.
	ask := listedAsk(t, s, todo.ID)
	if ask == nil || ask["question"] != fullReason {
		t.Fatalf("listed ask.question = %v, want full multi-paragraph reason", ask["question"])
	}
	verdict, _ := ask["verdict"].(string)
	if verdict == "" || strings.Contains(verdict, "\n") {
		t.Fatalf("listed ask.verdict must be non-empty single-line, got %q", verdict)
	}
	if n := utf8.RuneCountInString(verdict); n > decisionSummaryMaxRunes+1 {
		t.Fatalf("listed ask.verdict len=%d exceeds decisionSummaryMaxRunes+1 (%d): %q", n, decisionSummaryMaxRunes+1, verdict)
	}

	// Board rows (used by boardRowMarkdown, boardCard, briefing, workbench) stay single-line and compact.
	rows := s.boardRows(t.Context(), i18n.En, "https://hub.example.com", time.Now())
	var found *boardRow
	for i := range rows {
		if rows[i].id == todo.ID {
			found = &rows[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("todo %s missing from boardRows", todo.ID)
	}
	if strings.Contains(found.summary, "\n") || strings.Contains(found.detail, "\n") {
		t.Fatalf("boardRow must stay single-line: summary=%q detail=%q", found.summary, found.detail)
	}
	if n := utf8.RuneCountInString(found.detail); n > decisionSummaryMaxRunes+1 {
		t.Fatalf("boardRow.detail len=%d exceeds decisionSummaryMaxRunes+1 (%d)", n, decisionSummaryMaxRunes+1)
	}
	if n := utf8.RuneCountInString(found.summary); n > decisionSummaryMaxRunes+80 {
		t.Fatalf("boardRow.summary len=%d unexpectedly large: %q", n, found.summary)
	}

	// BriefAsk port stays single-line and compact too.
	briefAsk, ok := (briefTaskPort{s: s}).AskCopy(todo.ID, string(i18n.En))
	if !ok {
		t.Fatalf("briefTaskPort.AskCopy returned !ok for %s", todo.ID)
	}
	if strings.Contains(briefAsk.Verdict, "\n") {
		t.Fatalf("briefAsk.Verdict must stay single-line, got %q", briefAsk.Verdict)
	}
	if n := utf8.RuneCountInString(briefAsk.Verdict); n > decisionSummaryMaxRunes+1 {
		t.Fatalf("briefAsk.Verdict len=%d exceeds decisionSummaryMaxRunes+1 (%d)", n, decisionSummaryMaxRunes+1)
	}
}
