//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// chainPermission is an ordinary permission (no owner's word in it) raised by agent box/session.
func chainPermission(id, session string) proto.Interaction {
	now := time.Now()
	return proto.Interaction{ID: id, MachineID: "box", SessionID: session, Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"go test ./..."}`), CreatedAt: now, ExpiresAt: now.Add(48 * time.Hour)}
}

// pendingCard puts ix on the fleet as a pending card, as nodeInteraction does before it routes it.
func pendingCard(s *Service, ix proto.Interaction) *pending {
	p := &pending{ix: ix, done: make(chan proto.Resolution, 1)}
	s.fleet.mu.Lock()
	s.ixMapLocked()[ix.ID] = p
	s.fleet.mu.Unlock()
	return p
}

// chainState reads card p's route under the lock: where it waits, whether it parked, and whether the owner was told.
func chainState(s *Service, p *pending) (at string, onChain, parked, told bool, reminders int) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if p.route != nil {
		at, onChain, parked, reminders = p.route.at(), p.route.onChain, p.route.parked, p.route.reminders
	}
	return at, onChain, parked, p.told, reminders
}

// G3: a dispatched agent's card climbs through its space's lead to main and stops there, never reaching the owner.
func TestChainCardClimbsToMainAndNeverReachesTheOwner(t *testing.T) {
	s := custodyWorld(t)
	ix := chainPermission("ix_chain", "by-research")
	p := pendingCard(s, ix)
	if !s.routeOnChain(ix) {
		t.Fatal("a dispatched agent's ordinary card did not go on its custody chain")
	}
	s.fleet.mu.Lock()
	ladder := slices.Clone(p.route.ladder)
	s.fleet.mu.Unlock()
	if want := []string{"research", "lead", "main"}; !slices.Equal(ladder, want) {
		t.Fatalf("chain rungs %v, want %v", ladder, want)
	}
	now := time.Now()
	s.fleet.stateMarks.Set("server", "research", proto.StateWorking, now)
	if s.askTick(now.Add(askHoldFor + time.Minute)); chainCardAt(s, p) != "research" {
		t.Fatal("a busy rung's undelivered card climbed before its turn ended (G3)")
	}
	s.fleet.stateMarks.Set("server", "research", proto.StateIdle, now)
	now = now.Add(2 * (askHoldFor + time.Minute))
	s.askTick(now)
	if got := chainCardAt(s, p); got != "lead" {
		t.Fatalf("an idle undelivered card stayed at %q past its hold", got)
	}
	seen := []string{"research"}
	for i := range 3 * (askRemindMax + 3) {
		at, onChain, _, told, _ := chainState(s, p)
		if told || !onChain {
			t.Fatalf("tick %d: the card left its chain (told=%v onChain=%v)", i, told, onChain)
		}
		if len(seen) == 0 || seen[len(seen)-1] != at {
			seen = append(seen, at)
		}
		s.fleet.mu.Lock()
		held := p.route.held
		s.fleet.mu.Unlock()
		s.chainCardDelivered(at, ix.ID, held) // shown to its rung
		now = now.Add(askHoldFor + time.Minute)
		s.askTick(now)
	}
	at, _, parked, told, reminders := chainState(s, p)
	if at != "main" || !parked || told {
		t.Fatalf("after every hold ran out: at %q parked=%v told=%v, want parked with main and the owner never told", at, parked, told)
	}
	if reminders > askRemindMax {
		t.Fatalf("main was reminded %d times, more than %d", reminders, askRemindMax)
	}
	if want := []string{"research", "lead", "main"}; !slices.Equal(seen, want) {
		t.Fatalf("the card went through %v, want %v", seen, want)
	}
	// A turn of main's that ends without acting on the card keeps it with main too.
	s.fleet.mu.Lock()
	s.escalateChainCardWakeLocked(p, "main", now)
	if at, _, _, told, _ := chainState(s, p); at != "main" || told {
		t.Fatalf("a wake without action at main moved the card to %q (told=%v)", at, told)
	}
	// ask_escalate at main hands it on only for a card the owner must decide (why_owner).
	s.fleet.mu.Lock()
	if _, handled, err := s.escalateChainAskLocked(context.Background(), p, "main", escalation{}); !handled || err == nil ||
		!strings.Contains(err.Error(), "interaction_answer") {
		t.Fatalf("ask_escalate at main without why_owner: handled=%v err=%v, want refused", handled, err)
	}
	s.fleet.mu.Lock()
	_, handled, err := s.escalateChainAskLocked(context.Background(), p, "main", escalation{whyOwner: "spends money"})
	if handled || err != nil {
		t.Fatalf("ask_escalate at main with why_owner: handled=%v err=%v, want left to the owner's path", handled, err)
	}
	s.fleet.mu.Unlock()
}

// chainCardAt is where chain card p waits.
func chainCardAt(s *Service, p *pending) string {
	at, _, _, _, _ := chainState(s, p)
	return at
}

// G3/M3: a busy rung sees chain cards at its next tool call, once; its hold starts when shown, not when queued.
func TestChainCardsReachABusyRungInItsTurn(t *testing.T) {
	s := custodyWorld(t)
	held := time.Now().Add(-10 * time.Minute)
	var cards []*pending
	var queue []relayMsg
	for _, id := range []string{"ix_a", "ix_b"} {
		ix := chainPermission(id, "by-research")
		p := pendingCard(s, ix)
		p.route = &askRoute{machine: "server", ladder: []string{"research", "lead", "main"}, onChain: true, routedAt: held, since: held, held: held}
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
	if len(out.Content) != 2 || !strings.Contains(out.Content[1].Text, "2 updates") || !strings.Contains(out.Content[1].Text, "card ix_b") {
		t.Fatalf("the tool call did not carry both cards as one block: %+v", out.Content)
	}
	if again := s.a2aAttachInTurn(context.Background(), "research", proto.TextResult("ok", false)); len(again.Content) != 1 {
		t.Fatalf("the cards were shown twice: %+v", again.Content)
	}
	s.relays.mu.Lock()
	left := len(s.relays.st.Queue["research"])
	s.relays.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d card relays still queued after the tool call showed them", left)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	ix := chainPermission("ix_nested", b.Session)
	p := pendingCard(s, ix)
	if !s.routeOnChain(ix) {
		t.Fatal("the nested agent's card did not go on its chain")
	}
	s.fleet.mu.Lock()
	ladder := slices.Clone(p.route.ladder)
	s.fleet.mu.Unlock()
	if want := []string{a.Session, main.Session}; !slices.Equal(ladder, want) {
		t.Fatalf("rungs %v, want %v", ladder, want)
	}
	task, _ := decodeA2A(st.A2AGet(ctx, row.ID))
	if task == nil || task.State != a2aInput || !strings.Contains(task.Events[len(task.Events)-1].Text, "a2a_send") {
		t.Fatalf("the card did not reach agent-a on its task: %+v", task)
	}
	raw, _ := json.Marshal(map[string]any{"task_id": row.ID, "message_id": "deny-1", "text": "deny not needed for this run"})
	if res := s.a2aTool(ctx, a, "a2a_send", raw); res.IsError {
		t.Fatalf("agent-a's reply: %s", resultText(res))
	}
	if got := answerOf(t, p.done); got.Allow == nil || *got.Allow {
		t.Fatalf("agent-a denied the card, the agent got %+v", got)
	}
}

// M1: the owner's own card is any rung's to deny, never to allow; one off its chain can do neither.
func TestChainRungDeniesButNeverAllowsTheOwnersOwnCard(t *testing.T) {
	s := custodyWorld(t)
	ix := chainPermission("ix_owner", "by-research")
	ix.OwnerProposal = true
	p := pendingCard(s, ix)
	ctx := context.Background()
	for _, tc := range []struct {
		self  string
		allow bool
	}{{"research", true}, {"main", true}, {"loner", false}} {
		if _, err := s.answerApprovalCard(ctx, tc.self, ix, &tc.allow, "no"); err == nil {
			t.Fatalf("%s answered allow=%v on the owner's own card", tc.self, tc.allow)
		}
	}
	deny := false
	if _, err := s.answerApprovalCard(ctx, "research", ix, &deny, "not now"); err != nil {
		t.Fatalf("the dispatching conversation could not deny the owner's own card: %v", err)
	}
	if got := answerOf(t, p.done); got.Allow == nil || *got.Allow {
		t.Fatalf("the agent got %+v, want a denial", got)
	}
}

// USM-01: a space conversation's task-card hand-up without why_owner goes to its space supervisor, not the owner, and may tell main how it ends.
func TestSpaceConversationHandsItsCardUpItsChain(t *testing.T) {
	s := custodyWorld(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = nil })
	ix := chainPermission("ix_todo", "by-writing")
	p := pendingCard(s, ix)
	now := time.Now()
	p.route = &askRoute{todo: "todo_w", ladder: []string{"writing", "main"}, routedAt: now, since: now, held: now}
	raw, _ := json.Marshal(map[string]any{"todo_id": "todo_w", "reason": "the lead knows the budget"})
	if out, err := s.toolAskEscalate(context.Background(), "writing", raw); err != nil || !strings.Contains(out, "lead") {
		t.Fatalf("ask_escalate: %q %v", out, err)
	}
	if at, _, _, told, _ := chainState(s, p); at != "lead" || told {
		t.Fatalf("the card is at %q (told=%v), want with the space's supervisor and the owner not told", at, told)
	}
	s.fleet.mu.Lock()
	ladder := slices.Clone(p.route.ladder)
	s.fleet.mu.Unlock()
	if want := []string{"writing", "lead", "main"}; !slices.Equal(ladder, want) {
		t.Fatalf("ladder %v, want %v: past the space's supervisor the card still reaches main", ladder, want)
	}

}

// A task_plan agent's card reaches its space supervisor in turn like a chain card: once at the next tool call, out of the supervision entry, its hold starting when shown even while the conversation works.
func TestTaskPlanCardReachesItsBusySpaceSupervisorInItsTurn(t *testing.T) {
	s := custodyWorld(t)
	ix := chainPermission("ix_plan", "by-writing")
	p := pendingCard(s, ix)
	if !s.routeAsk(ix) {
		t.Fatal("the to-do's card was not routed to its supervisor")
	}
	s.fleet.mu.Lock()
	r := p.route
	at, todo, machine, onChain := r.at(), r.todo, r.machineAt(), r.onChain
	s.fleet.stateMarks.Set(machine, "writing", proto.StateWorking, time.Now()) // on a turn
	s.fleet.mu.Unlock()
	if at != "writing" || todo != "todo_w" || onChain || machine == "" {
		t.Fatalf("routed to %q on %q for %q (onChain=%v), want writing for todo_w", at, machine, todo, onChain)
	}
	if s.askTick(time.Now().Add(askHoldFor + time.Minute)); chainCardAt(s, p) != "writing" {
		t.Fatal("a card not shown yet climbed while its supervisor worked")
	}
	before := time.Now()
	out := s.a2aAttachInTurn(context.Background(), "writing", proto.TextResult("ok", false))
	if len(out.Content) != 2 || !strings.Contains(out.Content[1].Text, "ix_plan") {
		t.Fatalf("the busy supervisor's next tool call did not carry the card: %+v", out.Content)
	}
	if again := s.a2aAttachInTurn(context.Background(), "writing", proto.TextResult("ok", false)); len(again.Content) != 1 {
		t.Fatalf("the card was shown twice: %+v", again.Content)
	}
	if asks := s.heldAsks("todo_w", "writing"); len(asks) != 0 {
		t.Fatalf("the supervision entry lists the card shown in the turn again: %+v", asks)
	}
	s.fleet.mu.Lock()
	since, delivered := p.route.since, p.route.delivered
	s.fleet.mu.Unlock()
	if !delivered || since.Before(before) {
		t.Fatalf("its hold did not start when it was shown: delivered=%v since=%v", delivered, since)
	}
	s.askTick(since.Add(askHoldFor - time.Minute))
	if at, _, parked, _, _ := chainState(s, p); at != "writing" || parked {
		t.Fatalf("the card moved (at %q, parked=%v) before its hold from when it was shown ran out", at, parked)
	}
	// Its hold ran out though its supervisor still works: it goes up, or past its last rung back to the supervisor.
	s.askTick(since.Add(askHoldFor + time.Minute))
	if at, _, parked, told, _ := chainState(s, p); at == "writing" && !parked || told {
		t.Fatalf("the hold from when it was shown did not run out: at %q, parked=%v, told=%v", at, parked, told)
	}
}

// routedTo answers by custody: dispatcher covers its agents, a lead its space, main every agent; other rungs cannot answer.
func TestRoutedToFollowsTheCustodyChain(t *testing.T) {
	s := custodyWorld(t)
	research, loner := chainPermission("ix_research", "by-research"), chainPermission("ix_loner", "by-loner")
	p := pendingCard(s, research)
	pendingCard(s, loner)
	for _, ix := range []proto.Interaction{research, loner} {
		if !s.routeOnChain(ix) {
			t.Fatalf("%s not routed", ix.ID)
		}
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
		if _, ok := s.routedTo(tc.card, tc.self, tc.main); ok != tc.want {
			t.Errorf("routedTo(%s, %s) = %v, want %v", tc.card, tc.self, ok, tc.want)
		}
	}
	s.fleet.mu.Lock()
	if text, handled, err := s.escalateChainAskLocked(context.Background(), p, "research", escalation{}); !handled || err != nil ||
		!strings.Contains(text, "lead") {
		t.Fatalf("escalate from research: %q handled=%v err=%v", text, handled, err)
	}
	if at, _, _, told, _ := chainState(s, p); at != "lead" || told {
		t.Fatalf("after research handed it up: at %q told=%v, want lead", at, told)
	}
}

// Step 2: the owner's own card is off the chain, closing an agent in the asker's custody is not; nor is a hand-started one.
func TestOwnersOwnCardsStayOffTheChain(t *testing.T) {
	s := custodyWorld(t)
	ctx := context.Background()
	plain := chainPermission("ix_plain", "by-research")
	if s.ownersOwnCard(ctx, plain) || !s.chainCard(ctx, plain) {
		t.Fatal("an ordinary permission of a dispatched agent must climb its chain")
	}
	proposal := plain
	proposal.OwnerProposal = true
	if !s.ownersOwnCard(ctx, proposal) || s.chainCard(ctx, proposal) {
		t.Fatal("an owner proposal is the owner's own")
	}
	byHand := chainPermission("ix_hand", "started-by-hand")
	if s.chainCard(ctx, byHand) {
		t.Fatal("an agent no party started is not on a chain")
	}
	archive := func(target string) proto.Interaction {
		ix := chainPermission("ix_archive_"+target, "by-research")
		ix.ToolName = "mcp__persona__agent_archive"
		ix.ToolInput = json.RawMessage(`{"machine":"box","session_id":"` + target + `","close":true}`)
		return ix
	}
	if !s.releaseWithinCustody(ctx, archive("helper")) || s.ownersOwnCard(ctx, archive("helper")) {
		t.Fatal("closing the asker's own helper is within its custody, not the owner's decision")
	}
	if s.releaseWithinCustody(ctx, archive("by-main")) {
		t.Fatal("closing an agent outside the asker's custody is not covered")
	}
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
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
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
