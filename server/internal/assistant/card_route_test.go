//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// chainPermission is an ordinary permission (no owner's word in it) raised by agent box/session.
func chainPermission(id, session string) proto.Interaction {
	now := time.Now()
	return proto.Interaction{ID: id, MachineID: "box", SessionID: session, Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"go test ./..."}`), CreatedAt: now, ExpiresAt: now.Add(48 * time.Hour)}
}

// pendingCard puts ix on the fleet as a pending card, as nodeInteraction does before it routes it.
func pendingCard(s *Service, ix proto.Interaction) *cardbook.Card {
	return pendCard(s, cardbooktest.Card{Ix: ix})
}

// chainState is where card p waits ("" for nowhere) and whether the owner was told of it.
func chainState(s *Service, p *cardbook.Card) (at string, told bool) {
	ix, ok := s.fleet.cards.Current(p)
	if !ok {
		return "", false
	}
	v, _ := s.fleet.cards.View(ix.ID)
	return cardbooktest.RungOf(&s.fleet.cards, ix.ID), v.Told()
}

// chainAnswers are those of the conversations in selves that may answer card id, none of them as the main conversation.
func chainAnswers(s *Service, id string, selves ...string) (may []string) {
	for _, self := range selves {
		if _, ok := s.fleet.cards.AnswersFrom(id, self, false); ok {
			may = append(may, self)
		}
	}
	return may
}

// Keep delivery under the test's control until it shows a card or advances
// its hold. The listed conversations must also exist for resume-only sends.
func busyCardRungs(t *testing.T) *Service {
	t.Helper()
	s := custodyWorld(t)
	f := s.hub.(*fakeHub)
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, row := range f.sessions["server"] {
		f.sessions["server"][i].Status = proto.StatusWorking
		f.known[row.SessionID] = true
	}
	return s
}

// G3: a dispatched agent's card climbs through its space's lead to main and stops there, never reaching the owner.
func TestChainCardClimbsToMainAndNeverReachesTheOwner(t *testing.T) {
	s := busyCardRungs(t)
	ix := chainPermission("ix_chain", "by-research")
	p := pendingCard(s, ix)
	failSupervisionIf(t, !s.routeOnChain(ix), "a dispatched agent's ordinary card did not go on its custody chain")
	if may, want := chainAnswers(s, ix.ID, "research", "writing", "lead", "loner", "main"), []string{"research", "lead", "main"}; !slices.Equal(may, want) {
		t.Fatalf("chain rungs %v, want %v", may, want)
	}
	now := time.Now()
	s.fleet.stateMarks.Set("server", "research", proto.StateWorking, now)
	if s.askTick(now.Add(askHoldFor + time.Minute)); chainCardAt(s, p) != "research" {
		t.Fatal("a busy rung's undelivered card climbed before its turn ended (G3)")
	}
	s.fleet.stateMarks.Set("server", "research", proto.StateIdle, now)
	now = now.Add(2 * (askHoldFor + time.Minute))
	s.askTick(now)
	requireSupervisionEqual(t, chainCardAt(s, p), "lead", "an idle undelivered card stayed at %q past its hold")
	seen := []string{"research"}
	for i := range 3 * (askRemindMax + 3) {
		at, told := chainState(s, p)
		// On its chain every rung may still answer, also one the card went past.
		if below := chainAnswers(s, ix.ID, "research"); told || len(below) == 0 {
			t.Fatalf("tick %d: the card left its chain (told=%v, its first rung may answer: %v)", i, told, below)
		}
		if len(seen) == 0 || seen[len(seen)-1] != at {
			seen = append(seen, at)
		}
		held, _ := cardbooktest.RungHeld(t, &s.fleet.cards, ix.ID)
		if _, ok := s.fleet.cards.NoteDelivered(cardbook.NewWake(ix.ID, at, ix.CreatedAt, held, true), time.Now()); !ok { // shown to its rung
			t.Fatalf("tick %d: the card's relay does not reach it at %s", i, at)
		}
		now = now.Add(askHoldFor + time.Minute)
		s.askTick(now)
	}
	if at, told := chainState(s, p); at != "main" || told {
		t.Fatalf("after every hold ran out: at %q told=%v, want kept with main and the owner never told", at, told)
	}
	reminders := 0
	for _, e := range workEventsOf(s, "ask_chain_escalated") {
		if e["from"] == "main" && e["to"] == "main" {
			reminders++
		}
	}
	failSupervisionIf(t, reminders == 0 || reminders > askRemindMax, "main was reminded %d times, want at least once and no more than %d", reminders, askRemindMax)
	if want := []string{"research", "lead", "main"}; !slices.Equal(seen, want) {
		t.Fatalf("the card went through %v, want %v", seen, want)
	}
	// A turn of main's that ends without acting on the card keeps it with main too.
	held, _ := cardbooktest.RungHeld(t, &s.fleet.cards, ix.ID)
	wake := cardWake{To: "main", Msg: relayMsg{Card: ix.ID, CardCreatedAt: ix.CreatedAt, CardRouted: true, At: held}}
	failSupervisionIf(t, !s.escalateCardWake(context.Background(), "server", wake), "main's wake that ended without action was not settled")
	failSupervisionIf(t, len(workEventsOf(s, "ask_chain_parked")) != 1, "main's wake without action did not leave the card parked with it")
	if at, told := chainState(s, p); at != "main" || told {
		t.Fatalf("a wake without action at main moved the card to %q (told=%v)", at, told)
	}
	// ask_escalate at main hands it on only for a card the owner must decide (why_owner).
	escalate := func(why string) error {
		_, err := s.escalateStandaloneAsk(context.Background(), "main", ix.ID, proto.Delegate{Reason: "it spends money", Recommend: "Allow it"},
			escalation{whyOwner: why}, "none", "a new fixture")
		return err
	}
	if err := escalate(""); err == nil || !strings.Contains(err.Error(), "interaction_answer") {
		t.Fatalf("ask_escalate at main without why_owner: %v, want refused", err)
	}
	if at, told := chainState(s, p); at != "main" || told {
		t.Fatalf("the refused ask_escalate moved the card to %q (told=%v)", at, told)
	}
	if err := escalate(whyIrreversible); err != nil {
		t.Fatalf("ask_escalate at main with why_owner: %v, want the owner's", err)
	}
	if at, told := chainState(s, p); at != "" || !told {
		t.Fatalf("ask_escalate at main with why_owner left the card at %q (told=%v), want the owner's", at, told)
	}
}

// #38697: a conversation that takes no message at all is passed without a hold and never sent the card; with none left
// above, the owner gets the card and why, not main for good. One that takes a message again is asked again.
func TestChainCardPassesConversationsThatTakeNoMessage(t *testing.T) {
	s := custodyWorld(t)
	f := s.hub.(*fakeHub)
	f.mu.Lock()
	f.known["main"] = true // a conversation the computer has: it takes resume_only messages when it takes any
	f.mu.Unlock()
	s.relays.setup.Unreachable().Note("lead", proto.CodeAgyChannelRequired) // it refused a message earlier
	refuseSendsTo(f, "main", &rpc.Error{Code: proto.CodeAgyChannelRequired, Message: "sign in again"})
	toLead, ix := relayTries(f, "lead"), chainPermission("ix_dead", "by-research")
	p := pendingCard(s, ix)
	failSupervisionIf(t, !s.routeOnChain(ix), "a dispatched agent's ordinary card did not go on its custody chain")
	if s.askTick(time.Now().Add(time.Minute)); chainCardAt(s, p) != "research" {
		t.Fatal("the card did not wait its hold with research, which only had not answered yet")
	}
	held, _ := cardbooktest.RungHeld(t, &s.fleet.cards, ix.ID)
	s.fleet.cards.Unroute(ix)
	cardbooktest.OnChain("server", []string{"server", "server", "server"}, []string{"research", "lead", "main"}, nil, "todo_w", held)(&s.fleet.cards, ix) // its open review (#38803): the owner's answer is that task's decision
	s.askTick(time.Now().Add(askHoldFor + time.Minute))
	waitFor(t, "the owner gets the card main refused", func() bool { _, told := chainState(s, p); return told })
	owners, _ := s.fleet.cards.View(ix.ID)
	escalated, _ := s.fleet.cards.EscalationOf(ix.ID, "", time.Now())
	reason, kept, todo := owners.Ix().Delegate, owners.Ix().Delegating || owners.Routed(), escalated.Todo()
	if reason == nil || reason.Reason == "" || kept || todo != "todo_w" || len(triesOf(f, toLead)) != 0 {
		t.Fatalf("delegate %+v, still held %v, task %q, sends to lead %v: want the owner's with a reason and its task, lead never sent it", reason, kept, todo, triesOf(f, toLead))
	}
	refuseSendsTo(f, "main", nil)
	s.relayOrQueue(context.Background(), "main", relayMsg{From: "research", FromTitle: "Research", Tool: "conversation_send", Text: "hello", At: time.Now().UTC()})
	waitFor(t, "main takes a message again", func() bool { return !s.relays.setup.Unreachable().Has("main") })
	next := chainPermission("ix_again", "by-research")
	again := pendingCard(s, next)
	s.routeOnChain(next)
	s.askTick(time.Now().Add(askHoldFor + time.Minute))
	waitFor(t, "the next card passes lead to main", func() bool { return chainCardAt(s, again) == "main" })
	if _, told := chainState(s, again); told {
		t.Fatal("main took messages again, yet the next card skipped it")
	}
}

// chainCardAt is where chain card p waits.
func chainCardAt(s *Service, p *cardbook.Card) string {
	at, _ := chainState(s, p)
	return at
}

// G3/M3: a busy rung sees chain cards at its next tool call, once; its hold starts when shown, not when queued.
func TestChainCardsReachABusyRungInItsTurn(t *testing.T) {
	s := busyCardRungs(t)
	held := time.Now().Add(-10 * time.Minute)
	var cards []*cardbook.Card
	var queue []relayMsg
	for _, id := range []string{"ix_a", "ix_b"} {
		ix := chainPermission(id, "by-research")
		p := pendCard(s, cardbooktest.Card{Ix: ix, Route: cardbooktest.OnChain("server", []string{"server", "server", "server"}, []string{"research", "lead", "main"}, nil, "", held)})
		msg := routedCardRelay(ix, cardAgentPermission, held, prompts.RoutedCard{})
		msg.CardRouted = true
		cards, queue = append(cards, p), append(queue, msg)
		s.a2aInTurn.Hold("research", "card:"+id, time.Now(), inTurnNote{Card: id, At: msg.At, Text: "card " + id, Relayed: true})
	}
	s.relays.mu.Lock()
	s.relayLocked(context.Background())
	s.relays.st.Queue = map[string][]relayMsg{"research": queue}
	s.relays.mu.Unlock()
	s.fleet.stateMarks.Set("server", "research", proto.StateWorking, time.Now())
	if s.askTick(time.Now()); chainCardAt(s, cards[0]) != "research" {
		t.Fatal("a card not shown yet climbed")
	}
	large := proto.TextResult(strings.Repeat("x", inturn.MaxInlineToolResultBytes+1), false)
	if out := s.a2aAttachInTurn(context.Background(), "research", large); len(out.Content) != 1 || s.queuedFor("research") != len(cards) {
		t.Fatalf("the oversized result consumed the cards: content=%+v queued=%d", out.Content, s.queuedFor("research"))
	}
	out := s.a2aAttachInTurn(context.Background(), "research", proto.TextResult("ok", false))
	failSupervisionIf(t, len(out.Content) != 2 || !strings.Contains(out.Content[1].Text, "2 updates") || !strings.Contains(out.Content[1].Text, "card ix_b"), "the tool call did not carry both cards as one block: %+v", out.Content)
	if again := s.a2aAttachInTurn(context.Background(), "research", proto.TextResult("ok", false)); len(again.Content) != 1 {
		t.Fatalf("the cards were shown twice: %+v", again.Content)
	}
	s.relays.mu.Lock()
	left := len(s.relays.st.Queue["research"])
	s.relays.mu.Unlock()
	failSupervisionIf(t, left != 0, "%d card relays still queued after the tool call showed them", left)
	if s.askTick(time.Now().Add(askHoldFor + time.Minute)); chainCardAt(s, cards[0]) != "lead" {
		t.Fatalf("the hold that started when it was shown ran out, and the card waits at %q, want lead", chainCardAt(s, cards[0]))
	}
}

// 1c leftover: the agent that started the asker is a rung on its A2A task, and its reply there answers the card.
func TestIntermediateAgentAnswersOnItsA2ATask(t *testing.T) {
	s, h, st, _, _, main := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	a, b := a2aRef{"box", "agent-a"}, a2aRef{"box", "agent-b"}
	h.mu.Lock()
	h.sessions["box"] = []proto.Session{{SessionID: a.Session, Status: proto.StatusWorking, Agent: "codex"},
		{SessionID: b.Session, Status: proto.StatusWorking, Agent: "codex"}}
	h.mu.Unlock()
	s.recordSubagentLink(a.Machine, a.Session, main.Machine, main.Session, proto.SubagentOriginA2A)
	s.recordSubagentLink(b.Machine, b.Session, a.Machine, a.Session, proto.SubagentOriginA2A)
	row, err := st.A2ACreate(ctx, db.A2ARow{ID: "a2a_launch_b", Owner: a2aSessionCaller(a).Owner, Request: "launch-b",
		TargetMachine: b.Machine, TargetSession: b.Session, SourceMachine: a.Machine, SourceSession: a.Session, State: a2aWorking,
		Body: json.RawMessage(`{"wake":true,"events":[],"launch":{"cwd":"/work"}}`)})
	requireSupervisionOK(t, err)
	ix := chainPermission("ix_nested", b.Session)
	p := pendingCard(s, ix)
	failSupervisionIf(t, !s.routeOnChain(ix), "the nested agent's card did not go on its chain")
	if may, want := chainAnswers(s, ix.ID, a.Session, b.Session, main.Session), []string{a.Session, main.Session}; chainCardAt(s, p) != a.Session || !slices.Equal(may, want) {
		t.Fatalf("at %q, rungs %v, want %v from its first", chainCardAt(s, p), may, want)
	}
	task, _ := decodeA2A(st.A2AGet(ctx, row.ID))
	failSupervisionIf(t, task == nil || task.State != a2aInput || !strings.Contains(task.Events[len(task.Events)-1].Text, "a2a_send"), "the card did not reach agent-a on its task: %+v", task)
	raw, _ := json.Marshal(map[string]any{"task_id": row.ID, "message_id": "deny-1", "text": "deny not needed for this run"})
	if res := s.a2aTool(ctx, a, "a2a_send", raw); res.IsError {
		t.Fatalf("agent-a's reply: %s", resultText(res))
	}
	if got := cardbooktest.Answer(t, &s.fleet.cards, p); got.Allow == nil || *got.Allow {
		t.Fatalf("agent-a denied the card, the agent got %+v", got)
	}
}

// M1: the owner's own card is any rung's to deny, never to allow; one off its chain can do neither. moved hands the card
// on as the answer is claimed, and another conversation becomes the main one: such a denial still counts, an answer that
// came of having the card, or of being the main conversation, does not.
func TestChainRungDeniesButNeverAllowsTheOwnersOwnCard(t *testing.T) {
	for name, tc := range map[string]struct {
		self                                         string
		owners, question, prepared, allow, moved, ok bool
	}{
		"dispatcher allows":               {self: "research", owners: true, allow: true},
		"main allows":                     {self: "main", owners: true, allow: true},
		"outsider denies":                 {self: "loner", owners: true},
		"dispatcher denies":               {self: "research", owners: true, ok: true},
		"dispatcher denies, moved":        {self: "research", owners: true, moved: true, ok: true},
		"agent's own card allowed, moved": {self: "research", allow: true, moved: true},
		"internal question, moved":        {self: "research", question: true, moved: true},
		"former main allows":              {self: "main", allow: true, moved: true},
		"former main allows, prepared":    {self: "main", prepared: true, allow: true, moved: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, ix := custodyWorld(t), chainPermission("ix_owner", "by-research")
			ix.OwnerProposal = tc.owners
			if tc.question {
				ix.Kind, ix.ToolName, ix.ToolInput = proto.IxQuestion, "ask_user", json.RawMessage(`{"decision_scope":"internal"}`)
				ix.Questions = []proto.Question{{Question: "Which shard?", Options: []proto.QuestionOption{{Label: "All"}, {Label: "One"}}}}
			}
			var op *cardbook.Prepared
			if tc.prepared {
				op = cardbook.NewPrepared(t.Context(), approvalops.Operation{}, false)
			}
			p := pendCard(s, cardbooktest.Card{Ix: ix, Prepared: op, Route: cardbooktest.HeldBy("", "server", nil, []string{"research"}, time.Now())})
			st := cardbooktest.AtClaim(&memStore{}, func() {
				if tc.moved {
					setSettings(t, s, func(v *Settings) { v.Main = "writing" })
					if !cardbooktest.Move(&s.fleet.cards, ix.ID, "writing", "server") {
						t.Error("the card was not handed on")
					}
				}
			})
			s.setStore(func() Store { return st })
			setSettings(t, s, func(v *Settings) { v.Main = "main" })
			var err error
			if !tc.question {
				_, err = s.answerApprovalCard(t.Context(), tc.self, ix, &tc.allow, "no")
			} else {
				_, err = runJSON(t, s, tc.self, "interaction_answer", map[string]any{"machine": "box", "session_id": ix.SessionID, "interaction_id": ix.ID, "answers": map[string]string{"Which shard?": "All"}})
			}
			if (err == nil) != tc.ok || errors.Is(err, cardanswer.ErrHandedOn) != (tc.moved && !tc.ok) || s.fleet.cards.IsCurrent(p) == tc.ok {
				t.Fatalf("answered: %v, still pending %v, want ok %v", err, s.fleet.cards.IsCurrent(p), tc.ok)
			}
			failSupervisionIf(t, tc.ok && *cardbooktest.Answer(t, &s.fleet.cards, p).Allow, "the agent got an Allow, want a denial")
		})
	}
}

// USM-01: a space conversation's task-card hand-up without why_owner goes to its space supervisor, not the owner, and may tell main how it ends.
func TestSpaceConversationHandsItsCardUpItsChain(t *testing.T) {
	s := custodyWorld(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = nil })
	ix := chainPermission("ix_todo", "by-writing")
	now := time.Now()
	p := pendCard(s, cardbooktest.Card{Ix: ix, Route: cardbooktest.HeldBy("todo_w", "server", []string{"server", "server"}, []string{"writing", "main"}, now)})
	raw, _ := json.Marshal(map[string]any{"todo_id": "todo_w", "reason": "the lead knows the budget"})
	if out, err := s.toolAskEscalate(context.Background(), "writing", raw); err != nil || !strings.Contains(out, "lead") {
		t.Fatalf("ask_escalate: %q %v", out, err)
	}
	if at, told := chainState(s, p); at != "lead" || told {
		t.Fatalf("the card is at %q (told=%v), want with the space's supervisor and the owner not told", at, told)
	}
	if may, want := chainAnswers(s, ix.ID, "writing", "lead", "main"), []string{"lead", "main"}; !slices.Equal(may, want) {
		t.Fatalf("%v may answer, want %v: those above who passed it up", may, want)
	}
	// Past the space's supervisor the card still reaches main, and past main it goes back to the task's own supervisor.
	seen := []string{"lead"}
	for range 2 {
		now = now.Add(askHoldFor + time.Minute)
		s.askTick(now)
		seen = append(seen, chainCardAt(s, p))
	}
	if want := []string{"lead", "main", "writing"}; !slices.Equal(seen, want) {
		t.Fatalf("the card went through %v, want %v", seen, want)
	}
}

// A task_plan agent's card reaches its space supervisor in turn like a chain card: once at the next tool call, out of the supervision entry, its hold starting when shown even while the conversation works.
func TestTaskPlanCardReachesItsBusySpaceSupervisorInItsTurn(t *testing.T) {
	s := custodyWorld(t)
	ix := chainPermission("ix_plan", "by-writing")
	p := pendingCard(s, ix)
	failSupervisionIf(t, !s.routeAsk(ix), "the to-do's card was not routed to its supervisor")
	at := chainCardAt(s, p)
	held, machine := cardbooktest.RungHeld(t, &s.fleet.cards, ix.ID)
	routed, _ := s.fleet.cards.View(ix.ID)
	s.fleet.stateMarks.Set(machine, "writing", proto.StateWorking, time.Now()) // on a turn
	if at != "writing" || routed.RouteTodo() != "todo_w" || machine == "" {    // a card on its custody chain has no to-do of its own
		t.Fatalf("routed to %q on %q for %q, want writing for todo_w", at, machine, routed.RouteTodo())
	}
	if s.askTick(time.Now().Add(askHoldFor + time.Minute)); chainCardAt(s, p) != "writing" {
		t.Fatal("a card not shown yet climbed while its supervisor worked")
	}
	before := time.Now()
	out := s.a2aAttachInTurn(context.Background(), "writing", proto.TextResult("ok", false))
	failSupervisionIf(t, len(out.Content) != 2 || !strings.Contains(out.Content[1].Text, "ix_plan"), "the busy supervisor's next tool call did not carry the card: %+v", out.Content)
	if again := s.a2aAttachInTurn(context.Background(), "writing", proto.TextResult("ok", false)); len(again.Content) != 1 {
		t.Fatalf("the card was shown twice: %+v", again.Content)
	}
	if asks := s.heldAsks("todo_w", "writing"); len(asks) != 0 {
		t.Fatalf("the supervision entry lists the card shown in the turn again: %+v", asks)
	}
	after := time.Now()
	if to, unsent, _ := s.fleet.cards.SignalFor(ix.ID, "todo_w"); unsent {
		t.Fatalf("a fresh signal still goes to %q for the card shown in its turn", to)
	}
	// Its hold started when it was shown (between before and after), not when it was queued.
	s.askTick(before.Add(askHoldFor - time.Second))
	if at, _ := chainState(s, p); at != "writing" {
		t.Fatalf("the card moved to %q before its hold from when it was shown ran out", at)
	}
	if again, _ := cardbooktest.RungHeld(t, &s.fleet.cards, ix.ID); !again.Equal(held) {
		t.Fatalf("the card came back to its supervisor at %v, before its hold from when it was shown ran out", again)
	}
	// Its hold ran out though its supervisor still works: it goes up, or past its last rung back to the supervisor.
	s.askTick(after.Add(askHoldFor + time.Second))
	at, told := chainState(s, p)
	if again, _ := cardbooktest.RungHeld(t, &s.fleet.cards, ix.ID); at == "writing" && again.Equal(held) || told {
		t.Fatalf("the hold from when it was shown did not run out: at %q since %v, told=%v", at, again, told)
	}
}

// routedTo answers by custody: dispatcher covers its agents, a lead its space, main every agent; other rungs cannot answer.
func TestRoutedToFollowsTheCustodyChain(t *testing.T) {
	s := busyCardRungs(t)
	research, loner := chainPermission("ix_research", "by-research"), chainPermission("ix_loner", "by-loner")
	p := pendingCard(s, research)
	pendingCard(s, loner)
	for _, ix := range []proto.Interaction{research, loner} {
		failSupervisionIf(t, !s.routeOnChain(ix), "%s not routed", ix.ID)
	}
	for _, tc := range []struct {
		card, self string
		main, want bool
	}{
		{"ix_research", "research", false, true},
		{"ix_research", "lead", false, true},
		{"ix_research", "main", true, true},
		{"ix_research", "writing", false, false}, // another member of the space
		{"ix_research", "loner", false, false},
		{"ix_loner", "loner", false, true},
		{"ix_loner", "lead", false, false}, // loner is not in the lead's space
		{"ix_loner", "main", true, true},
	} {
		if _, ok := s.fleet.cards.AnswersFrom(tc.card, tc.self, tc.main); ok != tc.want {
			t.Errorf("routedTo(%s, %s) = %v, want %v", tc.card, tc.self, ok, tc.want)
		}
	}
	if text, err := s.escalateStandaloneAsk(context.Background(), "research", research.ID, proto.Delegate{}, escalation{}, "", ""); err != nil || !strings.Contains(text, "lead") {
		t.Fatalf("escalate from research: %q %v", text, err)
	}
	if at, told := chainState(s, p); at != "lead" || told {
		t.Fatalf("after research handed it up: at %q told=%v, want lead", at, told)
	}
}

// Step 2: the owner's own card is off the chain, closing an agent in the asker's custody is not; nor is a hand-started one.
func TestOwnersOwnCardsStayOffTheChain(t *testing.T) {
	s := custodyWorld(t)
	ctx := context.Background()
	plain := chainPermission("ix_plain", "by-research")
	failSupervisionIf(t, s.ownersOwnCard(ctx, plain) || !s.chainCard(ctx, plain), "an ordinary permission of a dispatched agent must climb its chain")
	proposal := plain
	proposal.OwnerProposal = true
	failSupervisionIf(t, !s.ownersOwnCard(ctx, proposal) || s.chainCard(ctx, proposal), "an owner proposal is the owner's own")
	byHand := chainPermission("ix_hand", "started-by-hand")
	failSupervisionIf(t, s.chainCard(ctx, byHand), "an agent no party started is not on a chain")
	archive := func(target string) proto.Interaction {
		ix := chainPermission("ix_archive_"+target, "by-research")
		ix.ToolName = "mcp__persona__agent_archive"
		ix.ToolInput = json.RawMessage(`{"machine":"box","session_id":"` + target + `","close":true}`)
		return ix
	}
	failSupervisionIf(t, !s.releaseWithinCustody(ctx, archive("helper")) || s.ownersOwnCard(ctx, archive("helper")), "closing the asker's own helper is within its custody, not the owner's decision")
	failSupervisionIf(t, s.releaseWithinCustody(ctx, archive("by-main")), "closing an agent outside the asker's custody is not covered")
	if s.ownerKeepsAgentCard(ctx, plain) { // the scope governs only agents no party started
		t.Fatal("main_only kept a dispatched agent's card for the owner")
	}
	setSettings(t, s, func(v *Settings) { v.AgentCardSupervision = agentCardSupervisionOff }) // the owner's own switch
	if s.chainCard(ctx, plain) {
		t.Fatal(`with "Agents' cards to me" on, a card must go to the owner`)
	}
}

// Step 1 (G4): a dispatched workspace agent's report, web read and read-only command need no card; write and plan do, and an agent no party started has no resolved level.
func TestCapabilityDecidesBeforeACard(t *testing.T) {
	f := newFakeHub().withMachine()
	d := newFleetDevs()
	d.add("box", "Box")
	d.setSessions("box", []proto.Session{
		{MachineID: "box", SessionID: "by-main", PermissionMode: "default", Cwd: "project"},
		{MachineID: "box", SessionID: "by-hand", PermissionMode: "default"},
	})
	s := withSettings(t, f, New(Options{Hub: f, Devices: d, Logf: testLogf(t)}))
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	ctx := t.Context()
	requireSupervisionOK(t, s.ensureTodosLoaded(ctx))
	s.recordSubagentLink("box", "by-main", "server", "main", proto.SubagentOriginA2A)
	card := func(session string, kind, tool, input string) proto.Interaction {
		return proto.Interaction{ID: "ix_" + tool, MachineID: "box", SessionID: session, Kind: kind, ToolName: tool, ToolInput: json.RawMessage(input)}
	}
	for _, tc := range []struct {
		name    string
		ix      proto.Interaction
		decided bool
	}{
		{"web read", card("by-main", proto.IxPermission, "WebFetch", `{"url":"https://example.com"}`), true},
		{"report", card("by-main", proto.IxPermission, "mcp__persona__a2a_report", `{}`), true},
		{"report with no supervisor", card("by-main", proto.IxPermission, "mcp__persona__report_to_supervisor", `{}`), false},
		{"read-only command", proto.Interaction{MachineID: "box", SessionID: "by-main", Kind: proto.IxPermission, ToolName: "Bash", ReadPathsVerified: true, ToolInput: json.RawMessage(`{"command":"ls"}`)}, true},
		{"read-only command the computer did not check", card("by-main", proto.IxPermission, "Bash", `{"command":"ls"}`), false},
		{"drifted loop", proto.Interaction{MachineID: "box", SessionID: "by-main", Kind: proto.IxPermission, ToolName: "Bash", Cwd: "other", LoopPathsVerified: true, ReadPathsVerified: true, ToolInput: json.RawMessage(`{"command":"for f in a; do cat $f; done"}`)}, false},
		{"unverified command", proto.Interaction{MachineID: "box", SessionID: "by-main", Kind: proto.IxPermission, ToolName: "Bash", Cwd: "project", WorkspaceWriteVerified: true, ToolInput: json.RawMessage(`{"command":"rm file"}`)}, false},
		{"external claims", proto.Interaction{MachineID: "box", SessionID: "by-main", Kind: proto.IxPermission, Agent: "codex", ToolName: "Edit", Cwd: "project", LoopPathsVerified: true, WorkspaceWriteVerified: true, ToolInput: json.RawMessage(`{"file_path":"draft"}`)}, false},
		{"verified edit", proto.Interaction{MachineID: "box", SessionID: "by-main", Kind: proto.IxPermission, ToolName: "Edit", Cwd: "project", ToolInput: json.RawMessage(`{"file_path":"a.go"}`), WorkspaceWriteVerified: true}, true},
		{"write", card("by-main", proto.IxPermission, "Edit", `{"file_path":"a.go"}`), false},
		{"plan", card("by-main", proto.IxPlan, "ExitPlanMode", `{}`), false},
		{"started by hand", card("by-hand", proto.IxPermission, "WebFetch", `{"url":"https://example.com"}`), false},
	} {
		r, decided, err := s.capabilityDecide(ctx, tc.ix, new(bool))
		if err != nil || decided != tc.decided {
			t.Errorf("%s: decided=%v err=%v, want decided=%v", tc.name, decided, err, tc.decided)
			continue
		}
		if decided && (r.Allow == nil || !*r.Allow) {
			t.Errorf("%s: %+v, want allowed", tc.name, r)
		}
	}
}

// Dispatched full sessions auto-exit only self-entered plan mode; owner-initiated plan mode stays gated.
func TestAutonomousFullSessionAllowsSelfEnteredPlanExit(t *testing.T) {
	f, d := newFakeHub().withMachine(), newFleetDevs()
	d.add("box", "Box")
	d.setSessions("box", []proto.Session{
		{MachineID: "box", SessionID: "full-worker", PermissionMode: proto.ModePlan, Cwd: "project"},
		{MachineID: "box", SessionID: "plan-worker", PermissionMode: proto.ModePlan, Cwd: "project"},
		{MachineID: "box", SessionID: "readonly-worker", PermissionMode: proto.ModeBypass, Cwd: "project"},
	})
	st := todoTestDB(t)
	s := withSettings(t, f, New(Options{Hub: f, Devices: d, Store: func() Store { return st }, Logf: testLogf(t)}))
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	ctx := t.Context()
	requireSupervisionOK(t, s.ensureTodosLoaded(ctx))
	for _, row := range []db.CustodyRow{
		{ChildMachine: "box", ChildSession: "full-worker", ParentKind: db.CustodyParentConversation, ParentSession: "main", Origin: "todo", ResolvedLaunch: json.RawMessage(`{"machine":"box","runtime":"claude","capability":"full","legacy_mode":"bypassPermissions"}`)},
		{ChildMachine: "box", ChildSession: "plan-worker", ParentKind: db.CustodyParentConversation, ParentSession: "main", Origin: "todo", ResolvedLaunch: json.RawMessage(`{"machine":"box","runtime":"claude","capability":"workspace","legacy_mode":"plan"}`)},
		{ChildMachine: "box", ChildSession: "readonly-worker", ParentKind: db.CustodyParentConversation, ParentSession: "main", Origin: "todo", ResolvedLaunch: json.RawMessage(`{"machine":"box","runtime":"claude","capability":"readonly","legacy_mode":"bypassPermissions"}`)},
	} {
		if err := st.PutCustody(ctx, row); err != nil {
			t.Fatalf("PutCustody(%s): %v", row.ChildSession, err)
		}
	}
	for _, tc := range []struct {
		sid                  string
		selfEntered, decided bool
		approve              bool
	}{
		{"full-worker", true, true, true},
		{"full-worker", false, false, false},
		{"plan-worker", false, false, false},
		{"readonly-worker", true, true, false},
	} {
		ix := proto.Interaction{ID: "ix_" + tc.sid, MachineID: "box", SessionID: tc.sid, Kind: proto.IxPlan, ToolName: "ExitPlanMode", PlanThen: proto.ModeBypass, PlanSelfEntered: tc.selfEntered}
		r, decided, err := s.capabilityDecide(ctx, ix, new(bool))
		failSupervisionIf(t, err != nil || decided != tc.decided || (decided && (r.Approve == nil || *r.Approve != tc.approve)), "%s(self=%v): (%+v, decided=%v, err=%v)", tc.sid, tc.selfEntered, r, decided, err)
	}
}
