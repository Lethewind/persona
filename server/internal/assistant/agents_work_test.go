//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The Agents business (agents_*.go, docs/assistant/agent-work.md): the triage of a stopped turn, what the manager does about
// it, its cards and their answers, the switches. The hub's machine "box" is the fake's; what the hub shows of it is
// the hub's tests' (hub/agents_link_test.go).

func TestTriageRules(t *testing.T) {
	ask := proto.Session{Status: proto.StatusDone, PendingInteractions: 1}
	if _, _, skip := triageRules(ask, time.UTC, ""); !skip {
		t.Fatal("a session asking on its own card is not triaged")
	}
	w, by, _ := triageRules(proto.Session{Status: proto.StatusDone, TurnError: "API Error: 503 upstream"}, time.UTC, "")
	if w == nil || w.On != proto.WaitTransient || by != "rule" {
		t.Fatalf("transient: %+v %s", w, by)
	}
	w, _, _ = triageRules(proto.Session{Status: proto.StatusDone, TurnError: "OAuth token has expired"}, time.UTC, "")
	if w == nil || w.On != proto.WaitUser || len(w.Questions) != 1 {
		t.Fatalf("sign-in: %+v", w)
	}
	w, _, _ = triageRules(proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{}}}, time.UTC, "")
	if w == nil || w.On != proto.WaitExternal || w.Wait != "" {
		t.Fatalf("background: %+v", w)
	}
	w, _, _ = triageRules(proto.Session{Status: proto.StatusDone, Loop: &proto.LoopInfo{Kind: "wakeup"}}, time.UTC, "")
	if w == nil || w.On != proto.WaitExternal {
		t.Fatalf("loop: %+v", w)
	}
	if w, _, skip := triageRules(proto.Session{Status: proto.StatusDone, LastText: "改好了"}, time.UTC, ""); w != nil || skip {
		t.Fatalf("plain answer goes to the model: %+v", w)
	}
}

// codexFailedTurn is a Codex turn the model service failed, as the hub lists it (#2185): its last words are from before
// the error, which the node reported with Codex's kind.
func codexFailedTurn(id, errText, kind string) proto.Session {
	c := stopped(id, "我先跑一下测试")
	c.StartedByPersona = true
	c.Agent, c.TurnError, c.TurnErrorKind = "codex", errText, kind
	return c
}

// The kind the agent's record gives decides over the words: Codex says what failed (#2185).
func TestTriageRulesCodexTurnError(t *testing.T) {
	for _, tc := range []struct {
		text, kind, on string
	}{
		{"Selected model is at capacity. Please try a different model.", proto.TurnErrorTransient, proto.WaitTransient},
		{"unexpected status 503 Service Unavailable: upstream overloaded", proto.TurnErrorTransient, proto.WaitTransient},
		{"stream error: upstream overloaded", proto.TurnErrorUser, proto.WaitUser},
		{"You've hit your usage limit.", proto.TurnErrorUser, proto.WaitUser},
		{"unexpected status 503 Service Unavailable", "", proto.WaitTransient}, // no kind: the words
		{"unexpected status 401 Unauthorized", "", proto.WaitUser},
		{"API Error: 500 The model's safeguards flagged this request.", proto.TurnErrorTransient, proto.WaitUser},
		{"API Error: 503 content_filter", "", proto.WaitUser},
	} {
		w, by, skip := triageRules(codexFailedTurn("s1", tc.text, tc.kind), time.UTC, "")
		if skip || w == nil || w.Phase != proto.WorkBlocked || w.On != tc.on || by != "rule" {
			t.Errorf("%q (%s): %+v %s", tc.text, tc.kind, w, by)
		}
	}
}

// A Codex turn the model service cut off gets "Continue" like Claude Code's, though its answer is no error (#2185).
func TestCodexTurnErrorIsContinued(t *testing.T) {
	s, f := workService(t)
	f.setSessions("box", codexFailedTurn("s1", "unexpected status 503 Service Unavailable", proto.TurnErrorTransient))
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if e.WakeAt == nil || e.Work.On != proto.WaitTransient || e.Work.By != "rule" {
		t.Fatalf("entry %+v", e)
	}
	s.workTick(context.Background(), time.Now().Add(31*time.Second))
	if got := f.sentToAgents(); len(got) != 1 || got[0] != "s1: "+autoContinueTextForTest(continueText) {
		t.Fatalf("sent %v", got)
	}
}

// A 503 gets "Continue" after the backoff, once; three runs of it and the user is asked.
// Claude Code's own words for a network blip (no "connection" / "timeout" in them) are retried, not a card (#4644).
func TestUnreachableAPIIsContinued(t *testing.T) {
	s, f := workService(t)
	f.setSessions("box", apiErrorTurn("s1", "API Error: Can't reach the API server — check your internet or DNS (EAI_AGAIN)"))
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if e.WakeAt == nil || e.Work.On != proto.WaitTransient || len(e.Work.Questions) != 0 || len(f.sentToAgents()) != 0 {
		t.Fatalf("entry %+v, sent %v", e, f.sentToAgents())
	}
}

func TestTransientErrorIsContinued(t *testing.T) {
	s, f := workService(t)
	const errText = "API Error: 503 Service Unavailable"
	f.setSessions("box", apiErrorTurn("s1", errText))
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if e.WakeAt == nil || e.Work.On != proto.WaitTransient || len(f.sentToAgents()) != 0 {
		t.Fatalf("entry %+v, sent %v", e, f.sentToAgents())
	}
	if d := time.Until(*e.WakeAt); d < 7*time.Second || d > 16*time.Second {
		t.Fatalf("first retry in %v", d)
	}
	if w, ok := reportOf(t, s, "s1"); !ok || w.WakeAt.IsZero() || !w.TurnAt.Equal(turnEnd) {
		t.Fatalf("the hub is told the retry: %+v", w)
	}
	ctx := context.Background()
	s.workTick(ctx, time.Now())
	if len(f.sentToAgents()) != 0 {
		t.Fatal("sent before the backoff")
	}
	s.workTick(ctx, time.Now().Add(16*time.Second))
	s.workTick(ctx, time.Now().Add(17*time.Second))
	if got := f.sentToAgents(); len(got) != 1 || got[0] != "s1: "+autoContinueTextForTest(continueText) {
		t.Fatalf("sent %v", got)
	}

	for i := 1; i <= 4; i++ {
		s.workStarted(ctx, "box", "s1", time.Now())
		c := apiErrorTurn("s1", errText)
		c.UpdatedAt = turnEnd.Add(time.Duration(i) * time.Minute)
		f.setSessions("box", c)
		triage(t, s, "s1")
		e = entryOf(t, s, "s1")
		if i == 4 {
			if e.WakeAt != nil || !e.Work.WakeAt.IsZero() || e.Work.Attempts != e.Work.Max || e.Work.Max != 4 {
				t.Fatalf("retry limit did not stop the session: %+v", e)
			}
			break
		}
		if e.WakeAt == nil || e.Work.On != proto.WaitTransient {
			t.Fatalf("attempt %d stopped early: %+v", i, e)
		}
		s.workTick(ctx, *e.WakeAt)
	}
	if len(f.sentToAgents()) != 4 || len(s.workCards()) != 0 {
		t.Fatalf("sent %v, cards %+v", f.sentToAgents(), s.workCards())
	}
}

// Whatever the user did meanwhile wins: the manager sends nothing once the session moved on.
func TestWorkGuardYieldsToTheUser(t *testing.T) {
	for name, change := range map[string]func(*proto.Session){
		"working":       func(c *proto.Session) { c.Status = proto.StatusWorking },
		"new turn":      func(c *proto.Session) { c.UpdatedAt = c.UpdatedAt.Add(time.Minute) },
		"queued input":  func(c *proto.Session) { c.Queued = []string{"先别动"} },
		"seen in herdr": func(c *proto.Session) { c.Status = proto.StatusIdle },
	} {
		t.Run(name, func(t *testing.T) {
			s, f := workService(t)
			f.setSessions("box", apiErrorTurn("s1", "API Error: 503 upstream"))
			triage(t, s, "s1")
			c := apiErrorTurn("s1", "API Error: 503 upstream")
			change(&c)
			f.setSessions("box", c)
			s.workTick(context.Background(), time.Now().Add(time.Minute))
			if got := f.sentToAgents(); len(got) != 0 {
				t.Fatalf("sent %v", got)
			}
			if e := entryOf(t, s, "s1"); e.WakeAt != nil && name != "working" {
				t.Fatalf("wake left: %+v", e)
			}
		})
	}
}

// "I'll run the live tests after the deploy": the manager wakes it after the wait it named, and later ones double.
func TestExternalWaitWakes(t *testing.T) {
	s, f := workService(t)
	f.triage = `{"phase":"blocked","on":"external","line":"等部署跑完再跑线上测试",
		"wait":{"what":"部署跑完","then":"跑线上测试","check_minutes":5}}`
	reply := "已经触发部署，部署完我再跑线上测试。"
	f.setItems(proto.Item{Kind: proto.KindText, Role: "assistant", Text: reply})
	f.setSessions("box", stopped("s1", reply))
	triage(t, s, "s1")
	if len(f.triageAsked) != 1 || !strings.Contains(f.triageAsked[0].User, "部署完我再跑线上测试") {
		t.Fatalf("the model was not shown the reply: %+v", f.triageAsked)
	}
	e := entryOf(t, s, "s1")
	if e.WakeAt == nil || e.Work.On != proto.WaitExternal || e.Work.Every != 5 {
		t.Fatalf("entry %+v", e)
	}
	if d := time.Until(*e.WakeAt); d < 4*time.Minute || d > 6*time.Minute {
		t.Fatalf("wake in %v", d)
	}
	s.workTick(context.Background(), time.Now().Add(6*time.Minute))
	got := f.sentToAgents()
	if len(got) != 1 || !strings.Contains(got[0], "部署跑完") || !strings.Contains(got[0], "先停下来问用户") {
		t.Fatalf("sent %v", got)
	}
	if e := entryOf(t, s, "s1"); e.Wakes != 1 || e.WakeAt != nil {
		t.Fatalf("after the wake: %+v", e)
	}
}

// A risky wait the agent did not ask about is neither carded nor woken: the hub never invents the question.
func TestRiskyNextStepIsNotCarded(t *testing.T) {
	for _, reply := range []string{
		`{"phase":"blocked","on":"external","line":"CI 过了就推","wait":{"what":"CI 通过","then":"push 到 beta","check_minutes":5}}`,
		`{"phase":"blocked","on":"external","line":"等审核","wait":{"what":"审核","then":"部署到线上","check_minutes":30}}`,
		`{"phase":"blocked","on":"external","line":"等","wait":{"what":"CI","then":"跑一下","check_minutes":5,"risky":true}}`,
	} {
		s, f := workService(t)
		f.triage = reply
		f.setSessions("box", stopped("s1", "等着"))
		triage(t, s, "s1")
		e := entryOf(t, s, "s1")
		if e.WakeAt != nil || e.InteractionID != "" || len(s.workCards()) != 0 {
			t.Fatalf("%s: entry %+v", reply, e)
		}
		s.workTick(context.Background(), time.Now().Add(time.Hour))
		if got := f.sentToAgents(); len(got) != 0 {
			t.Fatalf("%s: sent %v", reply, got)
		}
	}
}

// The agent asks for the push itself and the user says "do it once it's ready": that approval is recorded, and the
// next turn still waiting on the same step is woken without another card.
func TestApprovedRiskyWaitIsWokenWithoutCard(t *testing.T) {
	s, f := workService(t)
	f.setSessions("box", stopped("s1", "CI 过了要推到 beta 吗？"))
	card := ruleWorkCard(t, s, "s1", proto.WorkState{Line: "等 CI", Wait: "CI 通过", Then: "push 到 beta", Every: 5,
		Questions: []proto.Question{choice("CI 过了要推到 beta 吗？", "等好了就去做", "先别做")}})
	answerCard(t, s, card.ID, proto.Resolution{Answers: map[string]string{card.Questions[0].Question: answerGo}})
	s.work.mu.Lock()
	_, approved := s.work.approved[[2]string{"box", "s1"}]
	s.work.mu.Unlock()
	if !approved {
		t.Fatal("the answer did not record the approval")
	}
	s.workStarted(context.Background(), "box", "s1", time.Now())

	f.triage = `{"phase":"blocked","on":"external","line":"CI 还在跑","wait":{"what":"CI 通过","then":"push 到 beta","check_minutes":5,"risky":true,"approved":true}}`
	next := stopped("s1", "CI 还在跑，过了我就推到 beta")
	next.UpdatedAt = turnEnd.Add(10 * time.Minute)
	f.setSessions("box", next)
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if len(s.workCards()) != 0 || e.InteractionID != "" || e.WakeAt == nil || e.Work.On != proto.WaitExternal {
		t.Fatalf("an approved risky wait was carded: %+v, cards %d", e, len(s.workCards()))
	}
	before := len(f.sentToAgents())
	s.workTick(context.Background(), time.Now().Add(6*time.Minute))
	got := f.sentToAgents()
	if len(got) != before+1 || !strings.Contains(got[len(got)-1], "用户已经同意") {
		t.Fatalf("wake %v", got[before:])
	}
}

// The decision a turn ends on becomes a card; the answer goes back to the agent. Going on without it withdraws it; a
// muted session gets none.
func TestDecisionCard(t *testing.T) {
	s, f := workService(t)
	decision := []proto.Question{
		{Question: "用哪个方案？", Header: "方案", Options: []proto.QuestionOption{{Label: "用 D4", Description: "推荐"}, {Label: "用 D2"}}},
		choice("要不要推到 beta？", "推", "先不推"),
	}
	f.setSessions("box", stopped("s1", "用哪个方案？要不要推到 beta？"))
	ruleCard(t, s, "s1", "等你选方案", decision...)
	cards := s.workCards()
	if len(cards) != 1 || len(cards[0].Questions) != 2 || cards[0].Questions[0].Options[0].Label != "用 D4" ||
		cards[0].SessionTitle != "修登录" || cards[0].Summary != "等你选方案" || !cards[0].NoHandBack || !cards[0].ExpiresAt.Equal(turnEnd.Add(workCardTTL)) {
		t.Fatalf("cards %+v", cards)
	}
	if w, _ := reportOf(t, s, "s1"); w.InteractionID != wireids.InteractionID(cards[0].ID) || w.Line != "等你选方案" {
		t.Fatalf("report %+v", w)
	}
	answerCard(t, s, cards[0].ID, proto.Resolution{Answers: map[string]string{"用哪个方案？": "用 D4", "要不要推到 beta？": "先不推"}})
	got := f.sentToAgents()
	if len(got) != 1 || !strings.Contains(got[0], "用哪个方案？ → 用 D4") || !strings.Contains(got[0], "先不推") {
		t.Fatalf("sent %v", got)
	}
	if e := entryOf(t, s, "s1"); e.InteractionID != "" || len(s.workCards()) != 0 {
		t.Fatalf("after the answer: %+v", e)
	}
	// Another answer to it (delivered twice) is none of the cards' any more: it goes to the questions, which have none.
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: cards[0].ID}); err == nil {
		t.Fatal("a second answer was taken")
	}

	// Another turn asks; the user answers in the terminal instead: the card goes.
	f.setSessions("box", stopped("s1", "x"), stopped("s2", "用哪个方案？要不要推到 beta？"))
	ruleCard(t, s, "s2", "等你选方案", decision...)
	if len(s.workCards()) != 1 {
		t.Fatal("no card for s2")
	}
	s.workStarted(context.Background(), "box", "s2", time.Now())
	if len(s.workCards()) != 0 {
		t.Fatal("card not withdrawn when the agent went on")
	}

	f.muted = map[string][]string{"box": {"s3"}}
	f.setSessions("box", stopped("s3", "用哪个方案？要不要推到 beta？"))
	triage(t, s, "s3")
	if e, _ := s.workEntry([2]string{"box", "s3"}); e.InteractionID != "" || len(s.workCards()) != 0 {
		t.Fatalf("muted: %+v", e)
	}
}

func TestDoneIsTriaged(t *testing.T) {
	s, f := workService(t)
	f.triage = `{"phase":"done","line":"已合并 PR #12，测试全过","artifacts":[{"kind":"pr","ref":"https://github.com/example/app/pull/12"},{"kind":"weird","ref":"x"}]}`
	f.setSessions("box", stopped("s1", "合好了"))
	triage(t, s, "s1")
	w, ok := reportOf(t, s, "s1")
	if !ok || w.Phase != proto.WorkDone || len(w.Artifacts) != 1 || w.By != "model" {
		t.Fatalf("done: %+v", w)
	}
	// Triaged once per turn.
	triage(t, s, "s1")
	if len(f.triageAsked) != 1 {
		t.Fatalf("asked %d times", len(f.triageAsked))
	}
}

// An agent waiting for another is woken when that one stops.
func TestAgentWaitWakesWhenTheOtherStops(t *testing.T) {
	s, f := workService(t)
	other := proto.Session{SessionID: "abcdef123456", Title: "合 PR", Status: proto.StatusWorking, UpdatedAt: turnEnd}
	f.triage = `{"phase":"blocked","on":"agent","line":"等合 PR 那个做完再 rebase",
		"wait":{"what":"合 PR 做完","then":"rebase","check_minutes":30,"agent":"abcdef12"}}`
	f.setSessions("box", stopped("s1", "等隔壁合完我再 rebase"), other)
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if e.Work.On != proto.WaitAgent || e.Work.Agent == nil || e.Work.Agent.SessionID != wireids.SessionID(other.SessionID) {
		t.Fatalf("entry %+v", e.Work)
	}
	s.workTick(context.Background(), time.Now())
	if len(f.sentToAgents()) != 0 {
		t.Fatal("woken while the other works")
	}
	other.Status, other.LastText = proto.StatusDone, "合好了"
	f.setSessions("box", stopped("s1", "等隔壁合完我再 rebase"), other)
	s.workTick(context.Background(), time.Now())
	if got := f.sentToAgents(); len(got) != 1 || !strings.Contains(got[0], "合好了") {
		t.Fatalf("sent %v", got)
	}
}

func TestTriageWorkSanitizes(t *testing.T) {
	others := map[string]proto.WorkAgent{"abcd1234": {MachineID: "box", SessionID: "abcd1234-x"}}
	now := time.Now()
	if w := triageWork(triageOut{Phase: "maybe"}, others, now, ""); w.Phase != "" {
		t.Fatalf("made-up phase: %+v", w)
	}
	if w := triageWork(triageOut{Phase: "blocked", On: "whoever", Line: "x"}, others, now, ""); w.On != proto.WaitUser {
		t.Fatalf("unknown on: %+v", w)
	}
	var out triageOut
	_ = json.Unmarshal([]byte(`{"phase":"blocked","on":"agent","wait":{"what":"它","agent":"abcd1234"}}`), &out)
	if w := triageWork(out, others, now, ""); w.On != proto.WaitAgent || w.Agent == nil {
		t.Fatalf("known agent: %+v", w)
	}
	_ = json.Unmarshal([]byte(`{"phase":"blocked","on":"agent","wait":{"what":"它","agent":"zzz"}}`), &out)
	if w := triageWork(out, others, now, ""); w.On != proto.WaitExternal || w.Agent != nil {
		t.Fatalf("unknown agent: %+v", w)
	}
	out = triageOut{}
	_ = json.Unmarshal([]byte(`{"phase":"blocked","on":"user","line":"点链接","link":{"url":"javascript:alert(1)"}}`), &out)
	if w := triageWork(out, others, now, ""); w.Link != nil {
		t.Fatalf("bad link kept: %+v", w.Link)
	}
	out = triageOut{}
	_ = json.Unmarshal([]byte(`{"phase":"blocked","on":"user","line":"点链接","link":{"url":"https://example.com/device","minutes":10}}`), &out)
	if w := triageWork(out, others, now, ""); w.Link == nil || w.Link.ExpiresAt.IsZero() || w.Link.ExpiresAt.Sub(now) < 9*time.Minute {
		t.Fatalf("link: %+v", w.Link)
	}
	out = triageOut{}
	_ = json.Unmarshal([]byte(`{"phase":"blocked","on":"user","line":"选一个","questions":[{"question":"用 A 还是 B？","options":[{"label":"A"},{"label":"B"}]}]}`), &out)
	if w := triageWork(out, others, now, ""); len(w.Questions) != 0 {
		t.Fatalf("the model's questions were kept: %+v", w.Questions) // a reply's prose is never a card (workByModel)
	}
}

func TestSummarizeWork(t *testing.T) {
	at := turnEnd
	ev := func(kind, sid string, after float64, d map[string]any) db.WorkEvent {
		if d == nil {
			d = map[string]any{}
		}
		if after > 0 {
			d["after"] = after
		}
		return db.WorkEvent{At: at.Add(time.Duration(after) * time.Second), MachineID: "box", SessionID: sid, Kind: kind, Detail: d}
	}
	s := summarizeWork(24, []db.WorkEvent{
		ev("triaged", "s1", 0, map[string]any{"phase": "done", "by": "model"}),
		ev("triaged", "s2", 0, map[string]any{"phase": "blocked", "on": "user", "by": "model"}),
		ev("triaged", "s3", 0, map[string]any{"phase": "", "by": "model"}),
		ev("failed", "s4", 0, nil),
		ev("continued", "s5", 0, nil),
		ev("seen", "s1", 60, map[string]any{"phase": "done"}),
		ev("seen", "s1", 120, map[string]any{"phase": "done"}), // the same turn: no second wait
		ev("seen", "s2", 30, map[string]any{"phase": "blocked", "on": "user"}),
		ev("resumed", "s5", 40, map[string]any{"phase": "blocked", "on": "transient", "by": "hub"}),
		ev("sample", "", 0, map[string]any{"unread": 4.0, "needs_you": 1.0}),
		ev("sample", "", 0, map[string]any{"unread": 2.0}),
	})
	if s.Triaged["done"] != 1 || s.Triaged["blocked/user"] != 1 || s.Triaged["unsure"] != 1 || s.Triaged["failed"] != 1 {
		t.Fatalf("triaged %v", s.Triaged)
	}
	if s.Actions["continued"] != 1 || s.Resumed["hub"] != 1 {
		t.Fatalf("actions %v resumed %v", s.Actions, s.Resumed)
	}
	if s.Unread.Samples != 2 || s.Unread.Avg != 3 || s.Unread.Max != 4 || s.Unread.Last != 2 {
		t.Fatalf("unread %+v", s.Unread)
	}
	if w := s.Waits["done"]; w.N != 1 || w.Median != 60 {
		t.Fatalf("waits %+v", s.Waits)
	}
	if _, ok := s.Waits["blocked/transient"]; ok {
		t.Fatal("a wait the manager ended is no wait for the user")
	}
}

func TestTriageOff(t *testing.T) {
	s, f := workService(t)
	s.work.switches = &TriageSwitches{TransientRetry: new(false)}
	f.setSessions("box", apiErrorTurn("s1", "API Error: 503 upstream"))
	s.workTurnEnded(context.Background(), "box", "s1")
	if _, ok := s.workEntry([2]string{"box", "s1"}); ok {
		t.Fatal("triaged while off")
	}
	if r := s.workReport(context.Background()); r == nil || r.On || len(r.Sessions) != 0 {
		t.Fatalf("report while off: %+v", r)
	}
}

func waitForTriage(t *testing.T, s *Service, sid string) {
	t.Helper()
	key := [2]string{"box", sid}
	waitFor(t, "triage of "+sid, func() bool {
		s.work.mu.Lock()
		defer s.work.mu.Unlock()
		return !s.work.triaging[key] && s.work.entries[key] != nil
	})
}

// Turns that ended while the manager could not hear of them are triaged when it looks.
func TestBackfillTriagesUnread(t *testing.T) {
	s, f := workService(t)
	c := apiErrorTurn("s1", "API Error: 503 upstream")
	c.UpdatedAt = time.Now().Add(-time.Hour)
	old := apiErrorTurn("s2", "API Error: 503 upstream")
	old.UpdatedAt = time.Now().Add(-3 * 24 * time.Hour)
	seen := apiErrorTurn("s3", "API Error: 503 upstream")
	seen.UpdatedAt, seen.State = time.Now().Add(-time.Hour), proto.StateIdle
	f.setSessions("box", c, old, seen)
	s.workTick(context.Background(), time.Now())
	waitForTriage(t, s, "s1")
	for _, sid := range []string{"s2", "s3"} {
		if _, ok := s.workEntry([2]string{"box", sid}); ok {
			t.Fatalf("%s was triaged", sid)
		}
	}
	if len(f.sentToAgents()) != 0 {
		t.Fatal("sent at once")
	}

	// It connects again: the next tick looks again at once, not a minute later.
	base := time.Now()
	later := apiErrorTurn("s6", "API Error: 503 upstream")
	later.UpdatedAt = base.Add(-time.Minute)
	f.setSessions("box", c, old, seen, later)
	synctest.Test(t, func(t *testing.T) {
		s.workTick(context.Background(), base.Add(time.Second))
		elapse(200 * time.Millisecond)
		if _, ok := s.workEntry([2]string{"box", "s6"}); ok {
			t.Fatal("looked again before a minute without a reconnect")
		}
	})
	s.workReconnected()
	s.workTick(context.Background(), base.Add(2*time.Second))
	waitForTriage(t, s, "s6")
}

// Off until the user turns it on; turning a part off stops what it had going.
func TestTriageSwitches(t *testing.T) {
	if sw := newTestService(t, newFakeHub()).triageSwitches(context.Background()); sw != (TriageSwitches{}) {
		t.Fatalf("default %+v, want all off", sw)
	}
	on := true
	f := newFakeHub()
	f.hello.Agents.Triage.Enabled = &on
	if sw := newTestService(t, f).triageSwitches(context.Background()); !sw.Enabled || sw.Decide {
		t.Fatalf("hub.json's default %+v", sw)
	}
	s, f := workService(t)
	f.setSessions("box", stopped("s1", "A 还是 B？"), apiErrorTurn("s2", "API Error: 503 upstream"))
	ruleCard(t, s, "s1", "选哪个", choice("A 还是 B？", "A", "B"))
	triage(t, s, "s2")
	if len(s.workCards()) != 1 || entryOf(t, s, "s2").WakeAt == nil {
		t.Fatal("setup")
	}
	ctx := context.Background()
	if err := s.putTriageSwitches(ctx, TriageSwitches{Enabled: true, Wake: true, TransientRetry: new(false)}); err != nil {
		t.Fatal(err)
	}
	if len(s.workCards()) != 0 || entryOf(t, s, "s1").InteractionID != "" {
		t.Fatal("card stayed with decide off")
	}
	if entryOf(t, s, "s2").WakeAt != nil {
		t.Fatal("retry stayed with transient_retry off")
	}
	s.workTick(ctx, time.Now().Add(time.Hour))
	if got := f.sentToAgents(); len(got) != 0 {
		t.Fatalf("sent %v", got)
	}
	if !strings.Contains(f.eventTypes(), "agents.triage") {
		t.Fatalf("the apps were not told: %s", f.eventTypes())
	}
	if snap := f.lastSnapshot(); snap.Work == nil || !snap.Work.On || len(snap.Interactions) != 0 {
		t.Fatalf("the hub was not told: %+v", snap.Work)
	}
	// The routes: GET says them, PUT from an answer-only device is refused.
	w := serve(s, "GET", "/api/v1/agents/triage", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"wake":true`) {
		t.Fatalf("GET %d %s", w.Code, w.Body)
	}
	if w := serveAs(s, "answer", "PUT", "/api/v1/agents/triage", `{"enabled":false}`); w.Code != 403 {
		t.Fatalf("answer-only PUT %d", w.Code)
	}
}

func TestGoldenAgentTriage(t *testing.T) {
	s, f := workService(t)
	f.hello.Owner = "示例用户"
	f.devices = []Device{{ID: "box", Name: "示例电脑", Online: true, Reachable: true}}
	f.triage = `{"phase":"done","line":"做完了"}`
	reply := "修好了，PR：https://github.com/example/app/pull/7，CI 在跑，过了要我合并吗？"
	f.setItems(proto.Item{Kind: proto.KindText, Role: "user", Text: "把登录页的崩溃修好，提 PR"},
		proto.Item{Kind: proto.KindText, Role: "assistant", Text: reply})
	other := proto.Session{SessionID: "abcdef123456", Title: "跑基准", Cwd: "/code/bench", Status: proto.StatusWorking, Activity: "在跑测试"}
	f.setSessions("box", stopped("s1", reply), other)
	ctx := context.Background()
	v := s.newWorkView(ctx)
	c, _ := v.session("box", "s1")
	if _, _, err := s.triageTurnModel(ctx, v, "box", c); err != nil {
		t.Fatal(err)
	}
	if len(f.triageAsked) != 1 {
		t.Fatalf("%d triage calls", len(f.triageAsked))
	}
	call := f.triageAsked[0]
	golden(t, "agent_triage.system", prompts.RenderJSONOnly(call.System)) // as the hub's models.json sends it
	golden(t, "agent_triage.user", regexp.MustCompile(`现在：[^\n]+`).ReplaceAllString(call.User, "现在：YYYY-MM-DD HH:MM Day"))

	golden(t, "agent_wake.timer", renderWake(agentWake{Attempt: 2, Wait: "部署跑完", Then: "跑线上测试"}))
	golden(t, "agent_wake.agent", renderWake(agentWake{Attempt: 1, Wait: "合 PR 那个做完", Then: "rebase", Agent: "合 PR", AgentLine: "合好了"}))
	golden(t, "agent_wake.approved", renderWake(agentWake{Attempt: 1, Wait: "CI 通过", Then: "push 到 beta", Approved: "push 到 beta"}))
	golden(t, "agent_triage_input.approved", prompts.RenderAgentTriageInput(prompts.AgentTriageInput{Now: "2026-01-02 09:00 Fri",
		Agent: "修登录", Machine: "示例电脑", Reply: "CI 还在跑", ApprovedWait: "CI 通过", ApprovedThen: "push 到 beta"}))
	golden(t, "agent_wake.task_approved", renderWake(agentWake{Attempt: 1, Wait: "发布质检跑完", Then: "推进后续发布", Approved: "推进后续发布", ApprovedByTask: true}))
	golden(t, "agent_triage_input.task_approved", prompts.RenderAgentTriageInput(prompts.AgentTriageInput{Now: "2026-01-02 09:00 Fri",
		Agent: "修登录", Machine: "示例电脑", Reply: "质检还在跑", ApprovedWait: "发布质检跑完", ApprovedThen: "推进后续发布", ApprovedByTask: true}))
	golden(t, "agent_answer", renderAnswer([]agentAnswerItem{{"用哪个方案？", "用 D4"}, {"要不要推到 beta？", "先不推"}}, ""))
}

// The manager restarts: what it found and the cards it had out come back from the database (a card whose machine is
// not back yet once it is), the switches too; a card whose turn went on while it was away goes.
func TestWorkComesBackAfterARestart(t *testing.T) {
	f := newFakeHub()
	f.sessions["box"] = nil
	st := &workMemStore{eventLag: 20 * time.Millisecond}
	ctx := context.Background()
	s := newServiceOn(t, f, st)
	if err := s.putTriageSwitches(ctx, TriageSwitches{Enabled: true, Decide: true, Wake: true, AutoContinue: true}); err != nil {
		t.Fatal(err)
	}
	recent := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	c1, c2 := stopped("s1", "A 还是 B？"), stopped("s2", "A 还是 B？")
	c1.UpdatedAt, c2.UpdatedAt = recent, recent
	f.setSessions("box", c1, c2)
	ruleCard(t, s, "s1", "选哪个", choice("A 还是 B？", "A", "B"))
	ruleCard(t, s, "s2", "选哪个", choice("A 还是 B？", "A", "B"))
	if len(s.workCards()) != 2 {
		t.Fatal("setup: two cards")
	}
	first := entryOf(t, s, "s1").InteractionID

	// Restarted while the machine is not back; what the old one recorded is in the database (its writes are async).
	s.waitWorkEvents()
	f.devices = []Device{{ID: "box", Name: "box", Online: false, Reachable: false}}
	s = newServiceOn(t, f, st)
	if sw := s.triageSwitches(ctx); !sw.Enabled || !sw.Decide {
		t.Fatalf("switches %+v", sw)
	}
	snap := s.snapshotWithCards(ctx)
	if snap.Work == nil || len(snap.Work.Sessions) != 2 || len(snap.Interactions) != 0 {
		t.Fatalf("read back with the machine away: %+v %+v", snap.Work, snap.Interactions)
	}
	if entryOf(t, s, "s1").InteractionID != first {
		t.Fatal("the card was forgotten while its machine was away")
	}
	// The machine is back; s2 went on meanwhile (its turn_started was missed).
	f.devices = nil
	c2.Status = proto.StatusWorking
	f.setSessions("box", c1, c2)
	s.workTick(ctx, time.Now())
	cards := s.workCards()
	if len(cards) != 1 || cards[0].ID != first || cards[0].SessionTitle != "修登录" {
		t.Fatalf("cards %+v", cards)
	}
	if e := entryOf(t, s, "s2"); e.InteractionID != "" {
		t.Fatalf("s2 kept its card: %+v", e)
	}
	answerCard(t, s, first, proto.Resolution{Answers: map[string]string{"A 还是 B？": "A"}})
	if got := f.sentToAgents(); len(got) != 1 || !strings.Contains(got[0], "A 还是 B？ → A") {
		t.Fatalf("sent %v", got)
	}
	s.waitWorkEvents()
	if w := serve(s, "GET", "/api/v1/agents/work/stats?hours=1", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"blocked/user":2`) {
		t.Fatalf("stats %d %s", w.Code, w.Body)
	}
}

// The hub restarted (and the node with it): a red-line card waiting for the user comes back under the same id, whatever
// the session looks like while its node is coming back — looked at (idle), still blocked on its own question, or not
// yet read (no time on it). Only a later turn or the agent working again ends it.
func TestRedLineCardSurvivesAHubRestart(t *testing.T) {
	f := newFakeHub()
	f.sessions["box"] = nil
	st := &workMemStore{}
	ctx := context.Background()
	s := newServiceOn(t, f, st)
	if err := s.putTriageSwitches(ctx, TriageSwitches{Enabled: true, Decide: true}); err != nil {
		t.Fatal(err)
	}
	recent := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	c := stopped("s1", "先部署哪边？")
	c.UpdatedAt = recent
	f.setSessions("box", c)
	ruleCard(t, s, "s1", "等你定部署顺序", choice("先部署哪边？", "先部署后端", "先别部署"))
	id := entryOf(t, s, "s1").InteractionID
	if id == "" {
		t.Fatal("setup: no card")
	}
	s.waitWorkEvents()

	for _, back := range []struct {
		name string
		edit func(*proto.Session)
	}{
		{"looked at", func(c *proto.Session) { c.Status = proto.StatusIdle }},
		{"not read yet", func(c *proto.Session) { c.UpdatedAt = time.Time{} }},
		{"blocked", func(c *proto.Session) { c.Status = proto.StatusBlocked }},
	} {
		after := c
		back.edit(&after)
		f.setSessions("box", after)
		s = newServiceOn(t, f, st) // the hub has no card up: it restarted
		s.workTick(ctx, time.Now())
		if e := entryOf(t, s, "s1"); e.InteractionID != id {
			t.Fatalf("%s: the card was forgotten: %+v", back.name, e)
		}
	}
	// Its node has read the session again: the card is out, the same one, and its answer goes to the agent.
	f.setSessions("box", c)
	s = newServiceOn(t, f, st)
	s.workTick(ctx, time.Now())
	if cards := s.workCards(); len(cards) != 1 || cards[0].ID != id {
		t.Fatalf("cards %+v", cards)
	}
	answerCard(t, s, id, proto.Resolution{Answers: map[string]string{"先部署哪边？": "先别部署"}})
	if got := f.sentToAgents(); len(got) != 1 || !strings.Contains(got[0], "先别部署") {
		t.Fatalf("sent %v", got)
	}

	// A later turn ends a card read back after a restart.
	c.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	f.setSessions("box", c)
	ruleCard(t, s, "s1", "再问一次", choice("先部署哪边？", "先部署后端", "先别部署"))
	second := entryOf(t, s, "s1").InteractionID
	if second == "" || second == id {
		t.Fatalf("setup: second card %q", second)
	}
	s.waitWorkEvents()
	later := c
	later.UpdatedAt = c.UpdatedAt.Add(time.Minute)
	f.setSessions("box", later)
	s = newServiceOn(t, f, st)
	s.workTick(ctx, time.Now())
	if e := entryOf(t, s, "s1"); e.InteractionID != "" {
		t.Fatalf("a card outlived its turn: %+v", e)
	}
}

// A pass that cannot read a machine's sessions decides nothing about them: a wake due then goes a minute later.
func TestWakeWaitsWhenTheHubCannotSay(t *testing.T) {
	s, f := workService(t)
	f.setSessions("box", apiErrorTurn("s1", "API Error: 503 upstream"))
	triage(t, s, "s1")
	f.mu.Lock()
	f.devices = []Device{{ID: "box", Name: "box", Online: true, Reachable: true}}
	delete(f.sessions, "box") // sessions.list on it fails
	f.mu.Unlock()
	now := time.Now().Add(time.Minute)
	s.workTick(context.Background(), now)
	e := entryOf(t, s, "s1")
	if e.WakeAt == nil || !e.WakeAt.After(now) || len(f.sentToAgents()) != 0 {
		t.Fatalf("entry %+v, sent %v", e, f.sentToAgents())
	}
}

// The manager restarted: an answer the hub kept while it was away comes before it reported anything and still finds
// its card (the work is read back first); one for nothing it has is final (gone). A card the hub still has up stays
// up as it is, whatever the session looks like, as when the triage was the hub's.
func TestAnswerAfterARestart(t *testing.T) {
	f := newFakeHub()
	f.sessions["box"] = nil
	st := &workMemStore{}
	ctx := context.Background()
	s := newServiceOn(t, f, st)
	if err := s.putTriageSwitches(ctx, TriageSwitches{Enabled: true, Decide: true}); err != nil {
		t.Fatal(err)
	}
	recent := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	c1, c2 := stopped("s1", "A 还是 B？"), stopped("s2", "A 还是 B？")
	c1.UpdatedAt, c2.UpdatedAt = recent, recent
	f.setSessions("box", c1, c2)
	ruleCard(t, s, "s1", "选哪个", choice("A 还是 B？", "A", "B"))
	ruleCard(t, s, "s2", "选哪个", choice("A 还是 B？", "A", "B"))
	one, two := entryOf(t, s, "s1").InteractionID, entryOf(t, s, "s2").InteractionID

	// The hub still has s2's card up; s2 was looked at in herdr meanwhile (master kept such a card).
	f.hubCards = []proto.Interaction{s.workCards()[0], s.workCards()[1]}
	c2.Status = proto.StatusIdle
	f.setSessions("box", c1, c2)
	s = newServiceOn(t, f, st)
	answerCard(t, s, one, proto.Resolution{Answers: map[string]string{"A 还是 B？": "A"}})
	if got := f.sentToAgents(); len(got) != 1 || !strings.Contains(got[0], "A 还是 B？ → A") {
		t.Fatalf("sent %v", got)
	}
	if cards := s.workCards(); len(cards) != 1 || cards[0].ID != two {
		t.Fatalf("the card the hub has up went: %+v", cards)
	}
	raw, _ := json.Marshal(proto.Resolution{Answers: map[string]string{"A 还是 B？": "A"}})
	_, err := s.Action(ctx, Action{Op: "answer", InteractionID: one, Answer: raw})
	if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != CodeGone {
		t.Fatalf("a second answer: %v", err)
	}
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: "ix_nothing"}); !errors.As(err, new(*rpc.Error)) {
		t.Fatalf("an answer to no question: %v", err)
	}
}

// A failed send returns its error and preserves the original card for an explicit retry.
func TestAnswerThatDidNotGoPutsTheCardBack(t *testing.T) {
	s, f := workService(t)
	f.setSessions("box", stopped("s1", "Blue or green?"))
	first := ruleCard(t, s, "s1", "Choose a color", choice("Blue or green?", "Blue", "Green")).ID
	failure := errors.New("box: offline")
	f.failSend = failure
	resolution := proto.Resolution{Answers: map[string]string{"Blue or green?": "Blue"}}
	if _, err := s.workAnswer(context.Background(), first, resolution); !errors.Is(err, failure) {
		t.Fatalf("failure swallowed: %v", err)
	}
	if cards := s.workCards(); len(cards) != 1 || cards[0].ID != first {
		t.Fatalf("card identity changed: %+v", cards)
	}
	f.failSend = nil
	answerCard(t, s, first, resolution)
	if got := f.sentToAgents(); len(got) != 1 || len(s.workCards()) != 0 {
		t.Fatalf("sent %v, cards %+v", got, s.workCards())
	}
}

type launcherRefreshWorkHub struct {
	Hub      Hub
	t        *testing.T
	attempts int
}

func (h *launcherRefreshWorkHub) deviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method != DeviceSessionSend {
		return h.Hub.DeviceCall(ctx, p)
	}
	h.attempts++
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 3*time.Minute {
		h.t.Errorf("Continue's send deadline %v does not cover a launcher refresh", deadline)
	}
	var params map[string]any
	if err := json.Unmarshal(p.Params, &params); err != nil {
		h.t.Fatal(err)
	}
	if p.Device != "mac" || params["session_id"] != "s1" || params["text"] != continueText || params["apply_switch"] != nil {
		h.t.Errorf("Continue did not use an ordinary send to the same session: %+v", params)
	}
	if h.attempts == 1 {
		return nil, &rpc.Error{Code: "not_delivered", Message: "provider update could not be applied", Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func TestWorkCardContinueWaitsForManagedLauncherRefresh(t *testing.T) {
	ft := newFleetTestNoStore(t)
	s := ft.s
	h := &launcherRefreshWorkHub{Hub: ft.f, t: t}
	s.hub = &hubOver{Hub: ft.f, deviceCall: h.deviceCall}
	now := time.Now().UTC()
	row := proto.Session{SessionID: "s1", Agent: "claude", PaneID: "w1:p1", Launcher: "work", Status: proto.StatusDone, UpdatedAt: now}
	ft.d.setSessions("mac", []proto.Session{row})
	question, answer := "The provider refused the request. What next?", answerLabel("en", answerHandled)
	w := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, TurnAt: now, Questions: []proto.Question{{
		Question: question, Options: []proto.QuestionOption{{Label: answer}},
	}}}
	id := s.openCard("mac", row, w)
	w.InteractionID = wireids.InteractionID(id)
	s.work.mu.Lock()
	s.work.loaded = true
	s.work.entries[[2]string{"mac", row.SessionID}] = &db.SessionWork{MachineID: "mac", SessionID: row.SessionID,
		TurnAt: now, InteractionID: id, Work: w}
	s.work.mu.Unlock()
	defer s.waitWorkEvents()
	resolution := proto.Resolution{Answers: map[string]string{question: answer}}
	if _, err := s.workAnswer(context.Background(), id, resolution); err == nil {
		t.Fatal("failed refresh was acknowledged")
	}
	cards := s.workCards()
	if h.attempts != 1 || len(cards) != 1 || cards[0].ID != id {
		t.Fatalf("pre-delivery failure did not restore the card, attempts=%d, cards=%+v", h.attempts, cards)
	}
	answerCard(t, s, cards[0].ID, resolution)
	if h.attempts != 2 || len(s.workCards()) != 0 {
		t.Fatalf("successful Continue did not retire the card, attempts=%d, cards=%+v", h.attempts, s.workCards())
	}
}

// A repeated callback while the answer is still being sent (a redelivered webhook, a second tap, phone and watch
// together) is answered OK and the first instruction reaches the agent once, not twice; a different answer racing it
// is ignored.
func TestWorkCardAnswerDeliveredOnce(t *testing.T) {
	s, f := workService(t)
	f.setSessions("box", stopped("s1", "A 还是 B？"))
	card := ruleCard(t, s, "s1", "选哪个", choice("A 还是 B？", "A", "B")).ID

	inside := make(chan struct{})
	release := make(chan struct{})
	defer func() { // let the in-flight goroutine return when the test ends early
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	f.onSend = func(f *fakeHub, _ map[string]any) {
		close(inside)
		<-release
	}
	rawA, _ := json.Marshal(proto.Resolution{Answers: map[string]string{"A 还是 B？": "A"}})
	rawB, _ := json.Marshal(proto.Resolution{Answers: map[string]string{"A 还是 B？": "B"}})
	var firstErr error
	done := make(chan struct{})
	go func() {
		_, firstErr = s.Action(context.Background(), Action{Op: "answer", InteractionID: card, Answer: rawA})
		close(done)
	}()
	<-inside
	// The same callback again (with a different answer) while the first send is in flight. Without the claim it
	// queues on the fake's lock and sends a second instruction once the first returns.
	type actionOut struct {
		r   ActionResult
		err error
	}
	again := make(chan actionOut, 1)
	go func() {
		r, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: card, Answer: rawB})
		again <- actionOut{r, err}
	}()
	select {
	case a := <-again:
		if a.err != nil || !a.r.OK {
			t.Fatalf("the repeated callback: %+v %v", a.r, a.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the repeated callback blocked behind the first send instead of being answered at once")
	}
	close(release)
	<-done
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	if got := f.sentToAgents(); len(got) != 1 || !strings.Contains(got[0], "A 还是 B？ → A") || strings.Contains(got[0], "→ B") {
		t.Fatalf("sent %v", got)
	}
	s.work.mu.Lock()
	left := s.work.answering[card]
	s.work.mu.Unlock()
	if left {
		t.Fatal("the answering mark was left")
	}
	// A repeat after the delivery finished is gone, as before.
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: card, Answer: rawA}); err == nil {
		t.Fatal("a later repeat was accepted")
	} else if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != CodeGone {
		t.Fatalf("a later repeat: %v", err)
	}
}

// While an answer is being sent, a tick can find the card "not out" and put it back under the same id: once the
// delivery finished, the turn's work no longer names the card, so the resurrected card must go too. Otherwise a later
// tap on it finds and sends the same instruction again.
func TestDeliveredCardResurrectedByTickGoesAfterSend(t *testing.T) {
	s, f := workService(t)
	f.setSessions("box", stopped("s1", "A 还是 B？"))
	card := ruleCard(t, s, "s1", "选哪个", choice("A 还是 B？", "A", "B")).ID
	v := s.newWorkView(context.Background()) // the session view from before the send blocks it
	v.machines()                             // read the device and session before the fake's lock is held by the send
	v.sessions("box")

	inside := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	f.onSend = func(f *fakeHub, _ map[string]any) {
		close(inside)
		<-release
	}
	raw, _ := json.Marshal(proto.Resolution{Answers: map[string]string{"A 还是 B？": "A"}})
	finished := make(chan struct{})
	go func() {
		_, _ = s.Action(context.Background(), Action{Op: "answer", InteractionID: card, Answer: raw})
		close(finished)
	}()
	<-inside
	// A tick while the send is in flight (the delay keeps its snapshot publish off the fake's held lock).
	workPublishDelay = time.Hour
	s.cardTick(context.Background(), v, [2]string{"box", "s1"}, turnEnd.Add(time.Minute))
	workPublishDelay = 0
	if cards := s.workCards(); len(cards) != 1 || cards[0].ID != card {
		t.Fatalf("the tick did not put the card back: %+v", cards)
	}
	close(release)
	<-finished
	if cards := s.workCards(); len(cards) != 0 {
		t.Fatalf("the resurrected card stayed after the delivery: %+v", cards)
	}
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: card, Answer: raw}); err == nil {
		t.Fatal("the resurrected card could still be answered")
	} else if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != CodeGone {
		t.Fatalf("the resurrected card: %v", err)
	}
	if got := f.sentToAgents(); len(got) != 1 {
		t.Fatalf("sent %v", got)
	}
}

// Each wake looks at its session right before it is sent, not at what the pass read: the user went on with the
// second while the first was being sent.
func TestWakeLooksRightBefore(t *testing.T) {
	s, f := workService(t)
	f.setSessions("box", apiErrorTurn("s1", "API Error: 503 upstream"), apiErrorTurn("s2", "API Error: 503 upstream"))
	triage(t, s, "s1")
	triage(t, s, "s2")
	f.onSend = func(f *fakeHub, p map[string]any) {
		for i := range f.sessions["box"] {
			f.sessions["box"][i].Status = proto.StatusWorking // the user typed into the other one meanwhile
		}
	}
	s.workTick(context.Background(), time.Now().Add(time.Minute))
	if got := f.sentToAgents(); len(got) != 1 {
		t.Fatalf("sent %v", got)
	}
}

// The user's "Do it once it's ready", given on the agent's own question, holds while the agent keeps waiting: the next
// turn still waiting on the same step is woken without another card (#3824). A riskier step, another target, "hold
// off", and the user's own message all end it.
func TestApprovedWaitIsNotAskedAgain(t *testing.T) {
	asked := func(s *Service) proto.Interaction {
		return ruleWorkCard(t, s, "s1", proto.WorkState{Line: "等 CI", Wait: "CI 通过", Then: "push 到 beta", Every: 5,
			Questions: []proto.Question{choice("CI 过了要推到 beta 吗？", "推", "先不推")}})
	}
	s, f := workService(t)
	f.setSessions("box", stopped("s1", "CI 过了要推到 beta 吗？"))
	card := asked(s)
	answerCard(t, s, card.ID, proto.Resolution{Answers: map[string]string{card.Questions[0].Question: answerGo}})
	s.workStarted(context.Background(), "box", "s1", time.Now()) // the answer set it going

	// It checked, CI still runs; the model makes the push the user's, in its own words.
	f.triage = `{"phase":"blocked","on":"user","line":"CI 还在跑，过了再推","wait":{"what":"CI 跑完","then":"把分支 push 到 beta","check_minutes":5,"risky":true,"approved":true}}`
	next := stopped("s1", "CI 还在跑，过了我就推到 beta")
	next.UpdatedAt = turnEnd.Add(10 * time.Minute)
	f.setSessions("box", next)
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if len(s.workCards()) != 0 || e.InteractionID != "" || e.WakeAt == nil || e.Work.On != proto.WaitExternal {
		t.Fatalf("asked again: %+v, cards %d", e, len(s.workCards()))
	}
	if !strings.Contains(f.triageAsked[len(f.triageAsked)-1].User, "用户已经同意") {
		t.Fatal("the triage was not told of the approval")
	}
	before := len(f.sentToAgents())
	s.workTick(context.Background(), time.Now().Add(6*time.Minute))
	got := f.sentToAgents()
	if len(got) != before+1 || !strings.Contains(got[len(got)-1], "用户已经同意") {
		t.Fatalf("wake %v", got[before:])
	}

	// A riskier step than the one approved is not woken, even when the model calls it the same.
	s.workStarted(context.Background(), "box", "s1", time.Now())
	f.triage = `{"phase":"blocked","on":"external","line":"等 CI","wait":{"what":"CI 跑完","then":"push 并部署到线上","check_minutes":5,"approved":true}}`
	next.UpdatedAt = turnEnd.Add(20 * time.Minute)
	f.setSessions("box", next)
	triage(t, s, "s1")
	if e := entryOf(t, s, "s1"); e.WakeAt != nil || e.InteractionID != "" || len(s.workCards()) != 0 {
		t.Fatalf("a riskier step rode on the approval: %+v", e)
	}

	// Same words, another target: the model says it is not the approved step, so nothing is woken.
	s3, f3 := workService(t)
	f3.setSessions("box", stopped("s1", "CI 过了要推到 beta 吗？"))
	card = asked(s3)
	answerCard(t, s3, card.ID, proto.Resolution{Answers: map[string]string{card.Questions[0].Question: answerGo}})
	s3.workStarted(context.Background(), "box", "s1", time.Now())
	f3.triage = `{"phase":"blocked","on":"external","line":"CI 过了 push 到 master","wait":{"what":"CI 通过","then":"push 到 master","check_minutes":5,"risky":true}}`
	next = stopped("s1", "CI 过了我就 push 到 master")
	next.UpdatedAt = turnEnd.Add(10 * time.Minute)
	f3.setSessions("box", next)
	triage(t, s3, "s1")
	if e := entryOf(t, s3, "s1"); e.WakeAt != nil || e.InteractionID != "" || len(s3.workCards()) != 0 {
		t.Fatalf("another target rode on the approval: %+v", e)
	}

	// "Don't do it yet" instead of "do it once it's ready" records no approval.
	s4, f4 := workService(t)
	f4.setSessions("box", stopped("s1", "CI 过了要推到 beta 吗？"))
	card = asked(s4)
	answerCard(t, s4, card.ID, proto.Resolution{Answers: map[string]string{card.Questions[0].Question: answerHold}})
	s4.work.mu.Lock()
	_, approved := s4.work.approved[[2]string{"box", "s1"}]
	s4.work.mu.Unlock()
	if approved {
		t.Fatal("先别做 recorded an approval")
	}

	// The user writes to it themselves: their earlier yes is gone, so the same step is not woken.
	s2, f2 := workService(t)
	f2.setSessions("box", stopped("s1", "CI 过了要推到 beta 吗？"))
	card = asked(s2)
	answerCard(t, s2, card.ID, proto.Resolution{Answers: map[string]string{card.Questions[0].Question: answerGo}})
	s2.workStarted(context.Background(), "box", "s1", time.Now().Add(3*time.Minute)) // not the manager's send
	next = stopped("s1", "CI 还在跑，过了我就推到 beta")
	next.UpdatedAt = turnEnd.Add(10 * time.Minute)
	f2.setSessions("box", next)
	f2.triage = `{"phase":"blocked","on":"external","line":"等 CI","wait":{"what":"CI 跑完","then":"push 到 beta","check_minutes":5,"risky":true}}`
	triage(t, s2, "s1")
	if e := entryOf(t, s2, "s1"); e.WakeAt != nil || e.InteractionID != "" {
		t.Fatalf("approval outlived the user's own message: %+v", e)
	}
}

const testBrokenModelRouteError = "There's an issue with the selected model (provider/missing-model). It may not exist or you may not have access to it. Run /model to pick a different model."

func brokenModelCardFixture(t *testing.T, supervised bool) (*Service, *fakeHub, Todo, proto.Interaction) {
	t.Helper()
	ft := newFleetTest(t)
	s, f := ft.s, ft.f
	on := true
	f.setHello(func(h *Hello) { h.Agents.Delegate.Enabled = &on })
	turn := time.Now().UTC().Truncate(time.Second)
	row := apiErrorTurn("s1", testBrokenModelRouteError)
	row.MachineID, row.UpdatedAt = "mac", turn
	ft.d.setSessions("mac", []proto.Session{row})
	f.setSessions("mac", row)

	var todo Todo
	if supervised {
		f.settings = &Settings{Main: "main-conv"}
		todo = Todo{
			ID:          "todo_broken_model",
			Title:       "Arbitrate report",
			Origin:      "main-conv",
			Supervision: &Supervision{Supervisor: "main-conv"},
			Agents: []TodoAgent{{
				MachineID: "mac",
				SessionID: row.SessionID,
			}},
		}
		putTodo(s, todo)
	}

	return s, f, todo, pendingModelCard(t, s, row)
}

func pendingModelCard(t *testing.T, s *Service, row proto.Session) proto.Interaction {
	t.Helper()
	w, _, _ := triageRules(row, time.UTC, "en")
	if w == nil || len(w.Questions) != 1 {
		t.Fatalf("missing model question: %+v", w)
	}
	w.TurnAt = row.UpdatedAt
	ix := workCard("mac", row, *w, "work_broken_model")
	w.InteractionID = wireids.InteractionID(ix.ID)
	s.work.mu.Lock()
	s.work.init()
	s.work.entries[[2]string{"mac", row.SessionID}] = &db.SessionWork{MachineID: "mac", SessionID: row.SessionID, TurnAt: w.TurnAt, InteractionID: ix.ID, Work: *w}
	s.work.cards[ix.ID] = ix
	s.work.loaded = true
	s.work.mu.Unlock()
	pendCard(s, cardbooktest.Card{Ix: ix, Local: func(ctx context.Context, r proto.Resolution) error {
		_, err := s.workAnswer(ctx, ix.ID, r)
		return err
	}})
	return ix
}

func TestModelFailureTriageSupervisorReceipt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		option  int
		receipt bool
	}{
		{"defer", 1, false}, {"continue", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, ix := brokenModelCardFixture(t, true)
			q := ix.Questions[0]
			if ix.ToolName != workCardTool || len(q.Options) != 2 || q.Options[1].Action != proto.QuestionOptionDefer {
				t.Fatalf("unexpected triage: %+v", ix)
			}
			ok, sent, err := s.answerQuestion(t.Context(), ix.MachineID, ix.SessionID, ix.ID, map[string]string{q.Question: q.Options[tc.option].Label}, "", todo.Origin)
			if err != nil || !ok || sent != tc.receipt || len(s.workCards()) != 0 {
				t.Fatalf("answered=%v receipt=%v err=%v sends=%v", ok, sent, err, f.sentToAgents())
			}
			if !tc.receipt {
				e, found := s.workEntry([2]string{ix.MachineID, ix.SessionID})
				if !found || !e.Work.Deferred || e.WakeAt != nil || len(f.sentToAgents()) != 0 {
					t.Fatalf("dismissal woke child: %+v sends=%v", e, f.sentToAgents())
				}
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.agentSent) != 2 || !strings.HasPrefix(stringOf(f.agentSent[0]["client_msg_id"]), "work-answer:") || !strings.HasPrefix(stringOf(f.agentSent[1]["client_msg_id"]), "card-receipt-") {
				t.Fatalf("expected answer then attribution: %v", f.agentSent)
			}
		})
	}
}

func TestModelRouteCustomAnswerHandsOffToSupervisor(t *testing.T) {
	s, f, todo, ix := brokenModelCardFixture(t, true)
	question := ix.Questions[0].Question
	if err := s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{question: "Switch to Gemini 4"}}); err != nil {
		t.Fatalf("resolve custom answer on broken model card: %v", err)
	}
	if got := f.sentToAgents(); len(got) != 0 {
		t.Fatalf("custom answer was sent to broken-model session: %v", got)
	}
	if cards := s.workCards(); len(cards) != 0 {
		t.Fatalf("broken-model card still pending: %+v", cards)
	}
	stored, ok := s.workEntry([2]string{"mac", "s1"})
	if !ok || !stored.Work.Deferred {
		t.Fatalf("expected deferred work entry after handoff, got ok=%v work=%+v", ok, stored.Work)
	}
	g, pending := pendingSuperviseSignal(s, todo.ID, sigIdle)
	if !pending || !g.Handoff || !strings.Contains(g.Detail, "Switch to Gemini 4") {
		t.Fatalf("supervisor signal missing replacement instruction: pending=%v signal=%+v", pending, g)
	}
}

func TestModelRouteReanswerHandsOffToSupervisor(t *testing.T) {
	s, f, todo, ix := brokenModelCardFixture(t, true)
	question := ix.Questions[0].Question
	skipLabel := answerLabel("en", answerSkip)
	res := proto.Resolution{
		AnsweredBy: proto.AnsweredByAssistant,
		Reason:     "skip first",
		Answers:    map[string]string{question: skipLabel},
	}
	if err := s.resolve(ix.ID, res); err != nil {
		t.Fatalf("assistant answer: %v", err)
	}
	// Persist the assistant-delegated resolution in the interaction store as resolveAnswer records it.
	if st, ok := s.store().(*fleetMem); ok {
		st.fmu.Lock()
		st.recs = append(st.recs, db.InteractionRecord{Interaction: ix, Status: "resolved", Resolution: &res})
		st.status[ix.ID] = "resolved"
		st.res[ix.ID] = &res
		st.fmu.Unlock()
	}

	code, err := s.reanswer(context.Background(), ix.ID, map[string]string{question: "Switch to Gemini 4"})
	if code != 0 || err != nil {
		t.Fatalf("reanswer returned (%d, %v), want (0, nil)", code, err)
	}
	if got := f.sentToAgents(); len(got) != 0 {
		t.Fatalf("reanswer sent to broken-model session: %v", got)
	}
	if !strings.Contains(f.eventTypes(), "interaction_reanswered") {
		t.Fatalf("missing interaction_reanswered event: %s", f.eventTypes())
	}
	g, pending := pendingSuperviseSignal(s, todo.ID, sigIdle)
	if !pending || !g.Handoff || !strings.Contains(g.Detail, "Switch to Gemini 4") {
		t.Fatalf("supervisor signal missing reanswer handoff: pending=%v signal=%+v", pending, g)
	}
}

func TestModelRouteStandaloneCustomAnswerRefusedWithoutSend(t *testing.T) {
	s, f, _, ix := brokenModelCardFixture(t, false)
	question := ix.Questions[0].Question

	err := s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{question: "Switch to Gemini 4"}})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != errModelRouteUnavailable.Code {
		t.Fatalf("expected %s error, got %v", errModelRouteUnavailable.Code, err)
	}
	if got := f.sentToAgents(); len(got) != 0 {
		t.Fatalf("refused answer still sent to session: %v", got)
	}
	if cards := s.workCards(); len(cards) != 1 {
		t.Fatalf("expected card to remain pending after refusal, got %+v", cards)
	}

	// Standalone reanswer on an assistant-resolved card returns 409 Conflict without sending.
	delegatedIx := ix
	delegatedIx.ID = "work_broken_reanswer"
	delegatedRes := proto.Resolution{
		AnsweredBy: proto.AnsweredByAssistant,
		Reason:     "skip first",
		Answers:    map[string]string{question: answerLabel("en", answerSkip)},
	}
	if st, ok := s.store().(*fleetMem); ok {
		st.fmu.Lock()
		st.recs = append(st.recs, db.InteractionRecord{Interaction: delegatedIx, Status: "resolved", Resolution: &delegatedRes})
		st.status[delegatedIx.ID] = "resolved"
		st.res[delegatedIx.ID] = &delegatedRes
		st.fmu.Unlock()
	}
	code, reErr := s.reanswer(context.Background(), delegatedIx.ID, map[string]string{question: "Switch to Gemini 4"})
	if code != http.StatusConflict || !errors.Is(reErr, errModelRouteUnavailable) {
		t.Fatalf("expected 409 errModelRouteUnavailable from reanswer, got (%d, %v)", code, reErr)
	}
	if got := f.sentToAgents(); len(got) != 0 {
		t.Fatalf("reanswer refusal still sent to session: %v", got)
	}

	// Explicit "Continue" option stays allowed when the user fixed the provider externally.
	if err := s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{question: answerLabel("en", answerHandled)}}); err != nil {
		t.Fatalf("continue option unexpectedly refused: %v", err)
	}
	if got := f.sentToAgents(); len(got) != 1 || !strings.Contains(got[0], continueText) {
		t.Fatalf("expected explicit Continue to send %q, got %v", continueText, got)
	}
}

func TestModelRouteCustomAnswerRefusedWhenSupervisionOff(t *testing.T) {
	s, f, _, ix := brokenModelCardFixture(t, true)
	f.settings = &Settings{Main: "main-conv", AutoSupervisionMode: supervisionModeOff}
	s.prefs.profile.Replace(new(storedSettings{}.With(Settings{Main: "main-conv", AutoSupervisionMode: supervisionModeOff})), time.Now())
	question := ix.Questions[0].Question

	err := s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{question: "Switch to Gemini 4"}})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != errModelRouteUnavailable.Code {
		t.Fatalf("expected %s error with supervision off, got %v", errModelRouteUnavailable.Code, err)
	}
	if got := f.sentToAgents(); len(got) != 0 {
		t.Fatalf("custom answer sent while supervision off: %v", got)
	}
	if cards := s.workCards(); len(cards) != 1 {
		t.Fatalf("card should stay pending when supervision cannot accept handoff, got %+v", cards)
	}
}

func TestModelRouteFallbackUnavailableRefusesTypedContinue(t *testing.T) {
	ft := newFleetTest(t)
	s, f := ft.s, ft.f
	turn := time.Now().UTC().Truncate(time.Second)
	row := apiErrorTurn("s1", fallbackRouteError)
	row.MachineID, row.UpdatedAt = "mac", turn
	row.ModelFallback = refusalFallback()
	ft.d.setSessions("mac", []proto.Session{row})
	f.setSessions("mac", row)

	ix := pendingModelCard(t, s, row)
	question := ix.Questions[0].Question
	err := s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{question: answerLabel("en", answerHandled)}})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != errModelRouteUnavailable.Code {
		t.Fatalf("expected %s error on typed continue for fallback-unavailable card, got %v", errModelRouteUnavailable.Code, err)
	}
	if got := f.sentToAgents(); len(got) != 0 {
		t.Fatalf("typed continue sent on fallback-unavailable card: %v", got)
	}
}

// A stopped Agent cannot receive Continue, but the manager can still retire its own card. Resolving that card removes
// the pending count that made the offline session Needs you and kept archive disabled (#6600).
func TestStoppedAgentWorkCardDismissClearsNeedsYou(t *testing.T) {
	ft := newFleetTestNoStore(t)
	s := ft.s
	turn := time.Now().UTC().Truncate(time.Second)
	row := apiErrorTurn("s1", "API Error: model unavailable")
	row.MachineID, row.Status, row.State = "mac", proto.StatusOffline, proto.StateOffline
	row.UpdatedAt = turn
	row.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true}
	row.ReadOnlyReason = "stopped"
	ft.d.setSessions("mac", []proto.Session{row})

	ix := pendingModelCard(t, s, row)
	question := ix.Questions[0].Question
	if ix.Questions[0].Options[0].Action != "" || ix.Questions[0].Options[1].Action != proto.QuestionOptionDefer {
		t.Fatalf("work-card actions were not explicit: %+v", ix.Questions[0].Options)
	}
	before := listed(t, s, "mac", row.SessionID)
	if before.State != proto.StateNeedsYou || before.PendingInteractions != 1 || !archiveread.ArchiveBusy(before) {
		t.Fatalf("pending stopped session: state %s, pending %d, busy %v", before.State, before.PendingInteractions, archiveread.ArchiveBusy(before))
	}
	if err := s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{question: answerLabel("en", answerHandled)}}); err == nil {
		t.Fatal("Continue was accepted for a stopped Agent")
	} else {
		var rpcErr *rpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != "agent_stopped" {
			t.Fatalf("Continue refusal: %v", err)
		}
	}
	if got := ft.f.sentToAgents(); len(got) != 0 {
		t.Fatalf("Continue sent to a stopped Agent: %v", got)
	}
	if got := listed(t, s, "mac", row.SessionID); got.State != proto.StateNeedsYou || got.PendingInteractions != 1 {
		t.Fatalf("refused answer changed the pending card: %+v", got)
	}

	if err := s.resolve(ix.ID, proto.Resolution{Dismiss: true}); err != nil {
		t.Fatalf("dismiss stopped Agent's work card: %v", err)
	}
	after := listed(t, s, "mac", row.SessionID)
	if after.State != proto.StateOffline || after.PendingInteractions != 0 || archiveread.ArchiveBusy(after) {
		t.Fatalf("after dismiss: state %s, pending %d, busy %v", after.State, after.PendingInteractions, archiveread.ArchiveBusy(after))
	}
	stored, ok := s.workEntry([2]string{"mac", row.SessionID})
	if len(s.workCards()) != 0 || !ok || !stored.Work.Deferred {
		t.Fatal("the manager did not retire the dismissed work card")
	}
	if got := ft.f.sentToAgents(); len(got) != 0 {
		t.Fatalf("dismiss sent a message: %v", got)
	}
}
