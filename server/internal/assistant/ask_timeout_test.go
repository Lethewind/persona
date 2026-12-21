//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const timeoutAsk = "Which test framework should the new package use?"

// timeoutQuestion is an Agent's Claude Code question on mac's session, asked age ago, its card waiting an hour.
func timeoutQuestion(id, session string, age time.Duration) proto.Interaction {
	asked := time.Now().Add(-age).UTC()
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxQuestion,
		ToolName: "AskUserQuestion", ToolUseID: "toolu_" + id,
		Questions: []proto.Question{{Question: timeoutAsk, Header: "Tests",
			Options: []proto.QuestionOption{{Label: "testing"}, {Label: "testify"}}}},
		CreatedAt: asked, ExpiresAt: asked.Add(time.Hour)}
}

func questionTimeout(t *testing.T, s *Service, minutes int) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.QuestionTimeoutMinutes = &minutes })
}

// backgroundTurn: the session's turn was started by Persona (a supervision round), not by the owner.
func backgroundTurn(f *fakeHub) {
	f.setItems(supervisionInput())
}

// listedOnMac puts sessions ids on mac's list, as its node lists them, so their turns can be read.
func listedOnMac(ft *fleetTest, f *fakeHub, s *Service, ids ...string) {
	var list []proto.Session
	for _, id := range ids {
		list = append(list, proto.Session{SessionID: id, MachineID: "mac", Title: id, Cwd: "/code/app", Status: proto.StatusWorking,
			UpdatedAt: time.Now().UTC()}) // working: no terminal dialog is read for them

	}
	ft.d.setSessions("mac", list)
	b, _ := json.Marshal(map[string]any{"sessions": list})
	s.NodeEvent("mac", "sessions.changed", b)
	f.setSessions("mac", list...)
}

func stillPending(t *testing.T, s *Service, id string) {
	t.Helper()
	s.fleet.mu.Lock()
	p := s.fleet.interactions[id]
	claimed := p != nil && p.claimed
	s.fleet.mu.Unlock()
	if p == nil || claimed {
		t.Fatalf("card %s was answered (pending=%v claimed=%v)", id, p != nil, claimed)
	}
}

func fleetEndedByOf(m *fleetMem, id string) (string, *proto.Resolution) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	return m.endedBy[id], m.res[id]
}

// A supervised task's Agent asked a question nobody answered within the timeout: the manager tells it to go on with
// its best judgment and state its assumption, closes the card as answered by the timeout, and records the event. A
// question asked more recently keeps waiting.
func TestQuestionTimeoutTellsTheAgentToGoOn(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	setAgentLanguage(e.f, "en")
	questionTimeout(t, e.s, 30)
	early := timeoutQuestion("ix_q_early", "worker-2", 10*time.Minute)
	earlyDone := e.raise(early)
	q := timeoutQuestion("ix_q_late", "worker-1", 31*time.Minute)
	done := e.raise(q)

	e.s.questionTimeoutTick(time.Now())
	r := answerOf(t, done)
	answer := r.Answers[timeoutAsk]
	if r.AnsweredBy != proto.AnsweredByTimeout || !strings.Contains(answer, "within 30 minutes") ||
		!strings.Contains(answer, "best judgment") || !strings.Contains(answer, "assumption") {
		t.Fatalf("the hook got %+v", r)
	}
	if r.Outcome() != proto.OutcomeByTimeout || r.UserAllowed() {
		t.Fatalf("outcome = %s", r.Outcome())
	}
	if _, ok := e.s.pendingIx(q.ID); ok {
		t.Fatal("the answered card is still pending")
	}
	stillPending(t, e.s, early.ID)
	waitFor(t, "the history says the timeout answered", func() bool {
		by, res := fleetEndedByOf(e.st, q.ID)
		return by == db.EndedByTimeout && res != nil && res.AnsweredBy == proto.AnsweredByTimeout && strings.Contains(res.Reason, "30 minutes")
	})
	var told bool
	for _, raw := range e.toldOf(assistantwire.EventFleetResolved) {
		var done assistantwire.FleetResolved
		if json.Unmarshal(raw, &done) == nil && done.ID == assistantwire.FleetResolvedID(q.ID) && done.AnsweredBy == proto.AnsweredByTimeout && done.Answers[timeoutAsk] == answer {
			told = true
		}
	}
	if !told {
		t.Fatal("the apps were not told the timeout answered the card")
	}
	events := workEventsOf(e.s, "ask_timed_out")
	if len(events) != 1 || events[0]["id"] != q.ID || events[0]["todo"] != e.todo.ID || events[0]["minutes"] != 30 {
		t.Fatalf("ask_timed_out events = %+v", events)
	}
	// A second check answers nothing more.
	e.s.questionTimeoutTick(time.Now())
	stillPending(t, e.s, early.ID)
	if n := len(workEventsOf(e.s, "ask_timed_out")); n != 1 {
		t.Fatalf("ask_timed_out events = %d", n)
	}
	if err := e.s.resolve(early.ID, proto.Resolution{Answers: map[string]string{timeoutAsk: "testing"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, earlyDone)
}

// Off unless the owner sets it: an overdue question keeps waiting.
func TestQuestionTimeoutOffByDefault(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	if got := questionTimeoutMinutesOf(e.s.settings(context.Background())); got != 0 {
		t.Fatalf("default = %d", got)
	}
	q := timeoutQuestion("ix_q_off", "worker-1", 50*time.Minute)
	done := e.raise(q)
	e.s.questionTimeoutTick(time.Now())
	stillPending(t, e.s, q.ID)
	questionTimeout(t, e.s, 0)
	e.s.questionTimeoutTick(time.Now())
	stillPending(t, e.s, q.ID)
	if n := len(workEventsOf(e.s, "ask_timed_out")); n != 0 {
		t.Fatalf("ask_timed_out events = %d", n)
	}
	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{timeoutAsk: "testing"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

// Tool approvals, plans, terminal dialogs, forms and passwords, the assistant's own questions, other runtimes' questions
// and every card that is the owner's never go on by the timeout, in a turn no owner started; an ordinary Agent question
// beside them does.
func TestQuestionTimeoutLeavesTheOwnersCardsWaiting(t *testing.T) {
	ft := newFleetTest(t)
	listedOnMac(ft, ft.f, ft.s, "s1", "s2")
	backgroundTurn(ft.f)
	questionTimeout(t, ft.s, 30)
	old := func(id string) proto.Interaction {
		q := timeoutQuestion(id, "s1", 2*time.Hour)
		q.ExpiresAt = time.Now().Add(time.Hour)
		return q
	}
	no := false
	cases := map[string]func(*pending){
		"permission": func(p *pending) {
			p.ix.Kind, p.ix.ToolName, p.ix.Questions = proto.IxPermission, "Bash", nil
		},
		"plan":        func(p *pending) { p.ix.Kind, p.ix.ToolName, p.ix.Plan = proto.IxPlan, "ExitPlanMode", "1. Do it" },
		"elicitation": func(p *pending) { p.ix.Kind = proto.IxElicitation },
		"screen": func(p *pending) {
			p.ix.Kind, p.ix.Questions = proto.IxScreen, nil
			p.ix.Dialog = &screen.Dialog{Question: timeoutAsk, Options: []screen.Option{{Key: "1", Label: "testing"}}}
			p.local = func(context.Context, proto.Resolution) error { return nil }
		},
		"terminal question": func(p *pending) { p.local = func(context.Context, proto.Resolution) error { return nil } },
		"ask_user":          func(p *pending) { p.ix.ToolName = "ask_user" },
		"triage card":       func(p *pending) { p.ix.ToolName = workCardTool },
		"other runtime":     func(p *pending) { p.ix.ToolName = "request_user_input_async" },
		"form":              func(p *pending) { p.ix.Fields = []proto.Field{{Key: "token", Label: "Token"}} },
		"secret":            func(p *pending) { p.ix.Secret = true },
		"private":           func(p *pending) { p.ix.Private = true },
		"decision class":    func(p *pending) { p.ix.DecisionClass = proto.DecisionDirection },
		"left to the owner": func(p *pending) { p.ix.Delegate = &proto.Delegate{Reason: "about the goal"} },
		"cannot be undone":  func(p *pending) { p.ix.Reversible = &no },
		"handed to owner":   func(p *pending) { p.handedToOwner = true },
		"escalated":         func(p *pending) {},
	}
	var ids []string
	for name, change := range cases {
		id := "ix_" + strings.ReplaceAll(name, " ", "_")
		p := &pending{ix: old(id), done: make(chan proto.Resolution, 1)}
		change(p)
		putPending(ft.s, p)
		ids = append(ids, id)
	}
	ft.s.fleet.mu.Lock()
	ft.s.askUp.escalated = map[string]escalatedCard{"ix_escalated": {todo: "todo_1", at: time.Now()}}
	ft.s.fleet.mu.Unlock()
	control := old("ix_control")
	control.SessionID = "s2" // a hook card replaces its own session's screen card
	done := make(chan proto.Resolution, 1)
	go func() { r, _ := ft.s.waitInteraction(context.Background(), control); done <- r }()
	ft.waitPending(len(cases) + 1)

	ft.s.questionTimeoutTick(time.Now())
	if r := answerOf(t, done); r.AnsweredBy != proto.AnsweredByTimeout {
		t.Fatalf("the ordinary question got %+v", r)
	}
	for _, id := range ids {
		stillPending(t, ft.s, id)
	}
	if n := len(workEventsOf(ft.s, "ask_timed_out")); n != 1 {
		t.Fatalf("ask_timed_out events = %d, want only the ordinary question's", n)
	}
}

// A question in a turn the owner started, with no task supervising its session, is the owner's: it waits. One in a
// turn Persona started goes on. One whose turn cannot be read waits too, and is read again later.
func TestQuestionTimeoutKeepsTheOwnersTurn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items []proto.Item
		goOn  bool
	}{
		{"owner turn", []proto.Item{ownerInput()}, false},
		{"background turn", []proto.Item{supervisionInput()}, true},
		{"turn not read", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTest(t)
			listedOnMac(ft, ft.f, ft.s, "s1")
			ft.f.mu.Lock()
			ft.f.items = tc.items
			ft.f.mu.Unlock()
			questionTimeout(t, ft.s, 30)
			q := timeoutQuestion("ix_turn", "s1", 31*time.Minute)
			done := make(chan proto.Resolution, 1)
			go func() { r, _ := ft.s.waitInteraction(context.Background(), q); done <- r }()
			waitFor(t, "the question is pending", func() bool { _, ok := ft.s.pendingIx(q.ID); return ok })
			if tc.goOn {
				// Under the default agent_card_supervision (main_only) this standalone Agent's question went straight to
				// the owner: a route they chose, not one of their decisions, so it still goes on.
				waitFor(t, "the card stamped as the owner's by scope", func() bool { return ft.s.inputCardSource(q, false) == cardAgentCardsToOwner })
			}
			ft.s.questionTimeoutTick(time.Now())
			if tc.goOn {
				if r := answerOf(t, done); r.AnsweredBy != proto.AnsweredByTimeout {
					t.Fatalf("the hook got %+v", r)
				}
				return
			}
			stillPending(t, ft.s, q.ID)
			// Left waiting as asked: the owner's for good, a question whose turn was not read only until the recheck.
			if want := tc.items != nil; !ft.s.qTimeout.Waits(q.ID, q.CreatedAt, time.Now()) || ft.s.qTimeout.Waits(q.ID, q.CreatedAt, time.Now().Add(2*questionTimeoutRecheck)) != want {
				t.Fatalf("not left waiting as asked, owner's = %v", want)
			}
			if tc.items == nil {
				// The turn reads as Persona's later: the question goes on at the next look.
				backgroundTurn(ft.f)
				ft.s.questionTimeoutTick(time.Now())
				stillPending(t, ft.s, q.ID) // not looked at again before the recheck
				ft.s.questionTimeoutTick(time.Now().Add(questionTimeoutRecheck))
				if r := answerOf(t, done); r.AnsweredBy != proto.AnsweredByTimeout {
					t.Fatalf("the hook got %+v", r)
				}
				return
			}
			if err := ft.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{timeoutAsk: "testing"}}); err != nil {
				t.Fatal(err)
			}
			answerOf(t, done)
		})
	}
}

// An answer before the timeout wins: the check after it finds nothing to answer, and the history keeps the answer.
func TestQuestionTimeoutAnswerFirstWins(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	questionTimeout(t, e.s, 30)
	q := timeoutQuestion("ix_q_first", "worker-1", 31*time.Minute)
	done := e.raise(q)
	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{timeoutAsk: "testify"}}); err != nil {
		t.Fatal(err)
	}
	e.s.questionTimeoutTick(time.Now())
	if r := answerOf(t, done); r.AnsweredBy != "" || r.Answers[timeoutAsk] != "testify" {
		t.Fatalf("the hook got %+v", r)
	}
	if n := len(workEventsOf(e.s, "ask_timed_out")); n != 0 {
		t.Fatalf("ask_timed_out events = %d", n)
	}
	waitFor(t, "the history keeps the user's answer", func() bool {
		_, res := fleetEndedByOf(e.st, q.ID)
		return res != nil && res.AnsweredBy == "" && res.Answers[timeoutAsk] == "testify"
	})
	// The timeout's answer, claimed first, leaves a later answer nothing to take.
	q2 := timeoutQuestion("ix_q_second", "worker-1", 31*time.Minute)
	done2 := e.raise(q2)
	e.s.questionTimeoutTick(time.Now())
	if r := answerOf(t, done2); r.AnsweredBy != proto.AnsweredByTimeout {
		t.Fatalf("the hook got %+v", r)
	}
	if err := e.s.resolve(q2.ID, proto.Resolution{Answers: map[string]string{timeoutAsk: "testify"}}); err == nil {
		t.Fatal("a later answer took the card the timeout answered")
	}
}

// The deadline is the card's: a manager restart restores the pending question with the time it was asked, and the
// first check of the next manager answers it once it is due.
func TestQuestionTimeoutSurvivesAManagerRestart(t *testing.T) {
	ft := newFleetTest(t)
	listedOnMac(ft, ft.f, ft.s, "s1")
	questionTimeout(t, ft.s, 30)
	q := timeoutQuestion("ix_q_restart", "s1", 20*time.Minute)
	q.Resumable = true
	ctx, nodeGone := context.WithCancel(context.Background())
	go func() { _, _ = ft.s.waitInteraction(ctx, q) }()
	waitFor(t, "the question is pending", func() bool { _, ok := ft.s.pendingIx(q.ID); return ok })
	ft.s.questionTimeoutTick(time.Now())
	stillPending(t, ft.s, q.ID) // not due yet
	nodeGone()

	st := &restoreMem{fleetMem: ft.st}
	f2 := newFakeHub()
	backgroundTurn(f2)
	s2 := newRestartedService(t, Options{Hub: f2, Store: func() Store { return st }, Logf: testLogf(t), Devices: ft.d})
	s2.FleetUp(context.Background())
	listedOnMac(ft, f2, s2, "s1")
	if _, ok := s2.pendingIx(q.ID); !ok {
		t.Fatal("the next manager did not restore the question")
	}
	s2.questionTimeoutTick(time.Now())
	stillPending(t, s2, q.ID)
	// Due while its hook is still away: answered at once, and the hook takes the answer when it comes back.
	s2.questionTimeoutTick(q.CreatedAt.Add(30 * time.Minute))
	back := make(chan proto.Resolution, 1)
	go func() { r, _ := s2.waitInteraction(context.Background(), q); back <- r }()
	r := answerOf(t, back)
	if r.AnsweredBy != proto.AnsweredByTimeout || !strings.Contains(r.Answers[timeoutAsk], "30") {
		t.Fatalf("the hook got %+v", r)
	}
	waitFor(t, "the history says the timeout answered", func() bool {
		by, _ := fleetEndedByOf(st.fleetMem, q.ID)
		return by == db.EndedByTimeout
	})
}

// The deadline never runs past the card's own: a Claude Code hook card goes back to the terminal when it expires, so
// the question goes on a minute before that. A card with no real time it was asked has no deadline.
func TestQuestionDeadline(t *testing.T) {
	asked := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{CreatedAt: asked, ExpiresAt: asked.Add(30 * time.Minute)}
	if at, ok := questionDeadline(ix, 30*time.Minute); !ok || !at.Equal(asked.Add(29*time.Minute)) {
		t.Fatalf("capped deadline = %v %v", at, ok)
	}
	if at, ok := questionDeadline(ix, 10*time.Minute); !ok || !at.Equal(asked.Add(10*time.Minute)) {
		t.Fatalf("deadline = %v %v", at, ok)
	}
	ix.ExpiresAt = time.Time{}
	if at, ok := questionDeadline(ix, time.Hour); !ok || !at.Equal(asked.Add(time.Hour)) {
		t.Fatalf("deadline without expiry = %v %v", at, ok)
	}
	for _, zero := range []time.Time{{}, time.Unix(0, 0).UTC()} {
		if _, ok := questionDeadline(proto.Interaction{CreatedAt: zero}, time.Minute); ok {
			t.Fatalf("a card asked at %v has a deadline", zero)
		}
	}
}

// The words the Agent gets, in the owner's language, as the hook receives them.
func TestGoldenQuestionTimedOutAnswer(t *testing.T) {
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		t.Run(locale, func(t *testing.T) {
			ft := newFleetTest(t)
			listedOnMac(ft, ft.f, ft.s, "s1")
			setAgentLanguage(ft.f, locale)
			backgroundTurn(ft.f)
			questionTimeout(t, ft.s, 45)
			q := timeoutQuestion("ix_golden", "s1", 50*time.Minute)
			q.ExpiresAt = time.Now().Add(time.Hour)
			done := make(chan proto.Resolution, 1)
			go func() { r, _ := ft.s.waitInteraction(context.Background(), q); done <- r }()
			waitFor(t, "the question is pending", func() bool { _, ok := ft.s.pendingIx(q.ID); return ok })
			ft.s.questionTimeoutTick(time.Now())
			r := answerOf(t, done)
			golden(t, "question_timed_out."+locale, r.Answers[timeoutAsk])
			if !strings.Contains(r.Reason, "45") {
				t.Fatalf("reason = %q", r.Reason)
			}
		})
	}
}

// A channel card closed by the timeout says nobody answered in time, never that the user answered.
func TestQuestionTimeoutClosedCardText(t *testing.T) {
	ix := timeoutQuestion("ix_text", "s1", time.Hour)
	r := proto.Resolution{Answers: map[string]string{timeoutAsk: "go on"}, AnsweredBy: proto.AnsweredByTimeout}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		how := answerText(l, ix, r)
		got := resolutionText(l, ix, r)
		if got != i18n.T(l, "assistant-feishu_cards.by_timeout", i18n.Args{"how": how}) ||
			got == i18n.T(l, "assistant-feishu_cards.by_other", i18n.Args{"how": how}) || got == how {
			t.Fatalf("%s: %q", l, got)
		}
	}
}

func TestQuestionTimeoutSettingDefaultsAndView(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || view["question_timeout_minutes"] != float64(0) {
		t.Fatalf("effective default in API view: %d %+v", rec.Code, view)
	}
}

func TestQuestionTimeoutSettingToolApprovalAndReadback(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	tool := settingsToolAs(ctx, s, "conv1")
	if got, isErr := tool(`{"action":"get","key":"assistant.question_timeout_minutes"}`); isErr || got != "0" {
		t.Fatalf("default readback: %q error=%v", got, isErr)
	}
	for _, value := range []string{"null", "-1", "1441", "2.5", `"30"`} {
		if out, isErr := tool(fmt.Sprintf(`{"action":"set","key":"assistant.question_timeout_minutes","value":%s}`, value)); !isErr || strings.TrimSpace(out) == "" {
			t.Fatalf("invalid value %s: %q error=%v", value, out, isErr)
		}
	}
	if len(s.pendingQuestions()) != 0 {
		t.Fatal("invalid values unexpectedly created approval cards")
	}
	testGo(t, func() {
		q, ok := awaitCard(s)
		if !ok {
			return
		}
		if q.DecisionClass != proto.DecisionDirection {
			t.Errorf("approval card class = %q", q.DecisionClass)
		}
		allowed := true
		answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
			t.Errorf("approve: %v", err)
		}
	})
	if out, isErr := tool(`{"action":"set","key":"assistant.question_timeout_minutes","value":30}`); isErr || !strings.Contains(out, "30") {
		t.Fatalf("approved setting: %q error=%v", out, isErr)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.question_timeout_minutes"}`); got != "30" {
		t.Fatalf("persisted readback = %q, want 30", got)
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.question_timeout_minutes","value":30}`); isErr || !strings.Contains(out, "unchanged") && !strings.Contains(out, "没有变化") {
		t.Fatalf("same value should need no approval: %q error=%v", out, isErr)
	}
}

func TestQuestionTimeoutSettingPutValidationAndPersistence(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		return rec
	}
	for _, body := range []string{
		`{"question_timeout_minutes":-1}`, `{"question_timeout_minutes":1441}`,
		`{"question_timeout_minutes":2.5}`, `{"question_timeout_minutes":"30"}`,
	} {
		if rec := put(body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := put(`{"question_timeout_minutes":30}`); rec.Code != http.StatusOK {
		t.Fatalf("valid PUT: %d %s", rec.Code, rec.Body.String())
	}
	if got := questionTimeoutMinutesOf(s.settings(context.Background())); got != 30 {
		t.Fatalf("PUT readback = %d, want 30", got)
	}
	if rec := put(`{"notes":"unrelated setting"}`); rec.Code != http.StatusOK || questionTimeoutMinutesOf(s.settings(context.Background())) != 30 {
		t.Fatal("partial PUT reset the question timeout")
	}
	if rec := put(`{"question_timeout_minutes":0}`); rec.Code != http.StatusOK || questionTimeoutMinutesOf(s.settings(context.Background())) != 0 {
		t.Fatal("PUT did not turn the question timeout off")
	}
}
