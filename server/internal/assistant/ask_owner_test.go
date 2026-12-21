//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// listStandalone puts an Agent on no task in mac's session list, as the node reports any Agent that raised a card.
func listStandalone(e *routeEnv) {
	list := append(slices.Clone(e.agents), proto.Session{SessionID: "standalone-agent", MachineID: "mac", Title: "Spike",
		Cwd: "/code/spike", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()})
	e.sessions("mac", list...)
	e.f.setSessions("mac", list...)
}

func cardSupervisionScope(t *testing.T, s *Service, scope string) {
	t.Helper()
	setSettings(t, s, func(v *Settings) {
		v.AgentCardSupervision = scope
		v.AgentCardsToOwner = nil
	})
}

// The owner switch sends a supervised Agent's question and permission directly to the owner (#20354).
func TestAgentCardsToOwnerSkipTheSupervisor(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	cardsToOwner(t, e.s, true)
	q, p := askQuestion("ix_owner_q", "worker-1"), askPermission("ix_owner_p", "worker-2")
	e.raise(q)
	e.raise(p)
	for _, id := range []string{q.ID, p.ID} {
		waitFor(t, "card "+id+" shown", func() bool { _, ok := e.shown(id); return ok })
		if e.lastShown(id).Delegating {
			t.Fatalf("card %s is shown as delegating", id)
		}
		if heldBySupervisor(e.s, id) {
			t.Fatalf("card %s was routed to a supervisor", id)
		}
		waitFor(t, "card "+id+" pushed", func() bool { return e.pushesOf(id) > 0 })
	}
	e.settle()
	for _, to := range []string{"lead1", "conv1"} {
		for _, n := range e.f.noticesTo(to) {
			if strings.Contains(n, "ix_owner_") {
				t.Fatalf("%s was told of an Agent's card:\n%s", to, n)
			}
		}
	}
}

// The switch also covers an Agent on no task, whose card otherwise goes to the main conversation as a reviewer.
func TestAgentCardsToOwnerSkipTheReviewerForAStandaloneAgent(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	cardsToOwner(t, e.s, true)
	listStandalone(e)
	for _, ix := range []proto.Interaction{askQuestion("ix_alone_q", "standalone-agent"), askPermission("ix_alone_p", "standalone-agent")} {
		ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
		e.raise(ix)
		waitFor(t, "card "+ix.ID+" shown", func() bool { _, ok := e.shown(ix.ID); return ok })
		if e.lastShown(ix.ID).Delegating || heldBySupervisor(e.s, ix.ID) {
			t.Fatalf("card %s was handed to a reviewer", ix.ID)
		}
		if hasRelayFrom(e.s, "conv1", e.s.inputCardSource(ix, false), "interaction_id="+ix.ID) {
			t.Fatalf("card %s was relayed to the main conversation", ix.ID)
		}
	}
}

// The assistant's own conversations keep their independent reviewer with the switch on: it is about Agents' cards.
func TestAgentCardsToOwnerKeepsSupervisorsOwnReviewer(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	cardsToOwner(t, e.s, true)
	ix := askPermission("ix_lead_own", "lead1")
	ix.MachineID = "server"
	ix.ToolInput = json.RawMessage(`{"command":"ls /tmp | head"}`)
	e.raise(ix)
	waitFor(t, "the lead's own card reaches its reviewer", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentPermission, "interaction_id="+ix.ID)
	})
	if e.pushesOf(ix.ID) != 0 {
		t.Fatal("the lead's internal permission was pushed to the owner")
	}
}

// Turning the switch on hands the owner the cards a supervisor already holds, instead of leaving them for the hold.
func TestTurningAgentCardsToOwnerOnReleasesHeldCards(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	q := askQuestion("ix_held_q", "worker-1")
	e.raise(q)
	e.noticeWith("lead1", "interaction_id="+q.ID)
	if !heldBySupervisor(e.s, q.ID) || !e.lastShown(q.ID).Delegating {
		t.Fatal("with the switch off, the card is not held by the leader")
	}
	cardsToOwner(t, e.s, true)
	e.s.settingsChanged(context.Background())
	if heldBySupervisor(e.s, q.ID) {
		t.Fatal("the card is still held by the leader")
	}
	waitFor(t, "the released card shown as the owner's", func() bool {
		ix, ok := e.shown(q.ID)
		return ok && !ix.Delegating
	})
	waitFor(t, "the released card pushed", func() bool { return e.pushesOf(q.ID) > 0 })
}

// The switch defaults to off and is available to the settings tool.
func TestAgentCardsToOwnerSetting(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := context.Background()
	if e.s.agentCardsToOwner(ctx) {
		t.Fatal("the switch is on by default")
	}
	ch, err := e.s.setAgentCardsToOwner(ctx, json.RawMessage(`true`))
	if err != nil || ch.apply == nil {
		t.Fatalf("set = %+v, %v", ch, err)
	}
	if _, err := ch.apply(ctx); err != nil {
		t.Fatal(err)
	}
	if !e.s.agentCardsToOwner(ctx) {
		t.Fatal("the switch did not turn on")
	}
	if got := e.s.view(ctx, false).AgentCardsToOwner; !got {
		t.Fatal("GET /api/v1/assistant does not report the switch")
	}
}

// The owner switch takes priority over agents.delegate (#20460).
func TestAgentCardsToOwnerSuppressesQuestionDelegation(t *testing.T) {
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) {
		return DelegateResult{}, nil
	})
	cardsToOwner(t, df.s, true)
	ix := delegateQuestion("ix_owner_delegate")
	df.ask(ix)
	waitFor(t, "the question pushed to the owner", func() bool { return df.pushedFor(ix.ID) != nil })
	if n := df.delegateCalls(); n != 0 {
		t.Fatalf("the delegate model was asked %d times", n)
	}
	for _, shown := range df.shownAs(ix.ID) {
		if shown.Delegating {
			t.Fatal("the question was shown as delegating")
		}
	}
}

// The owner switch relies on the Node to identify ordinary Agents and preserves hub-recorded reviewers (#20460).
func TestAgentCardsToOwnerFailsTowardTheExistingRoute(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	cardsToOwner(t, e.s, true)
	ctx := context.Background()
	if !e.s.ownerKeepsAgentCard(ctx, askQuestion("ix_known", "worker-1")) {
		t.Fatal("a listed ordinary Agent's card is not kept for the owner")
	}
	if e.s.ownerKeepsAgentCard(ctx, askQuestion("ix_ghost", "ghost-agent")) {
		t.Fatal("a session the node does not know was treated as an ordinary Agent")
	}
	e.s.originSet(ctx, "mac", "worker-2", OriginTask, "task_scheduled", "")
	if e.s.ownerKeepsAgentCard(ctx, askPermission("ix_sched", "worker-2")) {
		t.Fatal("a scheduled assistant conversation's card lost its reviewer")
	}
	ghost := askPermission("ix_ghost_p", "ghost-agent")
	e.raise(ghost)
	if !heldBySupervisor(e.s, ghost.ID) {
		t.Fatal("an unknown session's card did not keep the existing route")
	}
}

func TestAgentCardSupervisionOfCompatibility(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name      string
		in        Settings
		wantScope string
		wantOwner bool
	}{
		{"zero defaults to main_only", Settings{}, agentCardSupervisionMainOnly, false},
		{"legacy false defaults to main_only", Settings{AgentCardsToOwner: &off}, agentCardSupervisionMainOnly, false},
		{"legacy true resolves to off", Settings{AgentCardsToOwner: &on}, agentCardSupervisionOff, true},
		{"explicit main_only wins over legacy true", Settings{AgentCardSupervision: agentCardSupervisionMainOnly, AgentCardsToOwner: &on}, agentCardSupervisionMainOnly, false},
		{"explicit supervised wins over legacy true", Settings{AgentCardSupervision: agentCardSupervisionSupervised, AgentCardsToOwner: &on}, agentCardSupervisionSupervised, false},
		{"explicit all wins over legacy true", Settings{AgentCardSupervision: agentCardSupervisionAll, AgentCardsToOwner: &on}, agentCardSupervisionAll, false},
		{"explicit off wins over legacy false", Settings{AgentCardSupervision: agentCardSupervisionOff, AgentCardsToOwner: &off}, agentCardSupervisionOff, true},
		{"unknown scope falls back to legacy true", Settings{AgentCardSupervision: "sometimes", AgentCardsToOwner: &on}, agentCardSupervisionOff, true},
		{"unknown scope falls back to main_only", Settings{AgentCardSupervision: "sometimes"}, agentCardSupervisionMainOnly, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentCardSupervisionOf(tc.in); got != tc.wantScope {
				t.Fatalf("agentCardSupervisionOf = %q, want %q", got, tc.wantScope)
			}
			if got := agentCardsToOwnerOf(tc.in); got != tc.wantOwner {
				t.Fatalf("agentCardsToOwnerOf = %v, want %v", got, tc.wantOwner)
			}
		})
	}
}

// The default main_only scope limits supervisor routing for undispatched Agents (#22285).
func TestAgentCardSupervisionDefaultMainOnly(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := context.Background()
	setSettings(t, e.s, func(v *Settings) {
		off := false
		v.AgentCardSupervision = ""
		v.AgentCardsToOwner = nil
		v.MainTasksQuiet = &off // push cards from closed main-originated tasks too
	})
	if scope, legacy := e.s.agentCardSupervision(ctx), e.s.agentCardsToOwner(ctx); scope != agentCardSupervisionMainOnly || legacy {
		t.Fatalf("default supervision = (%q, %v), want main_only with the legacy switch off", scope, legacy)
	}

	extra := []proto.Session{
		{SessionID: "main-worker", MachineID: "mac", Title: "Main task", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
		{SessionID: "main-lead-worker", MachineID: "mac", Title: "Main->Lead task", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
		{SessionID: "main-sub-worker", MachineID: "mac", Title: "Main sub-worker", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
		{SessionID: "lead-sub-worker", MachineID: "mac", Title: "Lead sub-worker", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
		{SessionID: "side-worker", MachineID: "mac", Title: "Side task", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
		{SessionID: "standalone-agent", MachineID: "mac", Title: "Manual", Cwd: "/code/spike", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
		{SessionID: "closed-main-worker", MachineID: "mac", Title: "Done main", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
	}
	allMac := append(slices.Clone(e.agents), extra...)
	e.sessions("mac", allMac...)
	e.f.setSessions("mac", allMac...)

	openTask := func(title, origin, supervisor, session, source, via string) Todo {
		task, err := e.s.createTodo(ctx, title, "", origin, "")
		if err != nil {
			t.Fatal(err)
		}
		e.s.superviseTodo(ctx, task.ID, supervisor, []string{"done"}, 30)
		if err := e.s.linkTodoAgentWithSource(ctx, task.ID, "mac", session, title, "/code/app", "claude", "", source, via); err != nil {
			t.Fatal(err)
		}
		return task
	}
	openTask("Main task", "conv1", "conv1", "main-worker", "manual", "")
	openTask("Main->Lead task", "conv1", "lead1", "main-lead-worker", "manual", "")
	openTask("Side task", "side1", "side1", "side-worker", "manual", "")
	closedMainTodo := openTask("Done main", "conv1", "conv1", "closed-main-worker", "manual", "")
	if _, _, err := e.s.updateSupervision(ctx, closedMainTodo.ID, func(v *Supervision) bool { v.State = reviewAccepted; return true }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.autoDoneTodo(ctx, closedMainTodo.ID, "accepted", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	mainLead, leadLead := leaderRef("mac", "main-task-leader"), leaderRef("mac", "lead-task-leader")
	openTask("Main task leader", "conv1", "conv1", "main-task-leader", sourceLeader, "")
	openTask("Main sub-worker", mainLead, mainLead, "main-sub-worker", sourceWorker, mainLead)
	openTask("Lead task leader", "lead1", "lead1", "lead-task-leader", sourceLeader, "")
	openTask("Lead sub-worker", leadLead, leadLead, "lead-sub-worker", sourceWorker, leadLead)
	if e.s.ownerKeepsAgentCard(ctx, askQuestion("ix_main_sub_q", "main-sub-worker")) {
		t.Fatal("task-leader worker under main-originated task should stay in main_only scope")
	}
	if e.s.ownerKeepsAgentCard(ctx, askQuestion("ix_lead_sub_q", "lead-sub-worker")) {
		t.Fatal("a dispatched task-leader worker must climb its custody chain, not go straight to the owner")
	}

	mainQ := askQuestion("ix_main_only_in_main", "main-worker")
	e.raise(mainQ)
	e.noticeWith("conv1", "interaction_id="+mainQ.ID)
	if !heldBySupervisor(e.s, mainQ.ID) || !e.lastShown(mainQ.ID).Delegating {
		t.Fatal("main-originated task card was not routed to main supervisor under default main_only")
	}
	if e.pushesOf(mainQ.ID) != 0 {
		t.Fatal("main-originated task card was pushed to owner while held by supervisor")
	}

	mainLeadP := askPermission("ix_main_only_in_lead", "main-lead-worker")
	e.raise(mainLeadP)
	e.noticeWith("lead1", "interaction_id="+mainLeadP.ID)
	if !heldBySupervisor(e.s, mainLeadP.ID) || !e.lastShown(mainLeadP.ID).Delegating {
		t.Fatal("main-originated task supervised by lead1 was not routed to lead1 under default main_only")
	}

	sidePlan := askPermission("ix_side_origin_plan", "side-worker")
	sidePlan.Kind, sidePlan.ToolName = proto.IxPlan, "ExitPlanMode"
	for _, ix := range []proto.Interaction{askQuestion("ix_lead_origin_q", "worker-1"), askPermission("ix_side_origin_p", "side-worker"), sidePlan} {
		e.raise(ix)
		waitFor(t, "dispatched card "+ix.ID+" held by its supervisor", func() bool { return heldBySupervisor(e.s, ix.ID) })
		if e.pushesOf(ix.ID) != 0 {
			t.Fatalf("dispatched agent's card %s was pushed to the owner under default main_only", ix.ID)
		}
	}
	outOfScope := []proto.Interaction{
		askQuestion("ix_standalone_q", "standalone-agent"),
		askPermission("ix_standalone_p", "standalone-agent"),
		askPermission("ix_closed_main_p", "closed-main-worker"),
	}
	for _, ix := range outOfScope {
		ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
		e.raise(ix)
		waitFor(t, "out-of-scope card "+ix.ID+" shown", func() bool { _, ok := e.shown(ix.ID); return ok })
		if e.lastShown(ix.ID).Delegating || heldBySupervisor(e.s, ix.ID) {
			t.Fatalf("out-of-scope card %s was routed to a supervisor under default main_only", ix.ID)
		}
		waitFor(t, "out-of-scope card "+ix.ID+" pushed", func() bool { return e.pushesOf(ix.ID) > 0 })
		if hasRelayFrom(e.s, "conv1", e.s.inputCardSource(ix, false), "interaction_id="+ix.ID) {
			t.Fatalf("out-of-scope card %s was relayed to main reviewer", ix.ID)
		}
	}

	waitFor(t, "out-of-scope cards recorded as agent_cards_to_owner", func() bool {
		return cardsToday(t, e.s)[cardAgentCardsToOwner].N == len(outOfScope)
	})
	if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 || len(tally.Bugs) != 0 {
		t.Fatalf("default main_only direct Agent cards produced category-0 bugs: %+v", tally.Bugs)
	}

	leadOwn := askPermission("ix_lead_internal", "lead1")
	leadOwn.MachineID = "server"
	leadOwn.ToolInput = json.RawMessage(`{"command":"ls /tmp | head"}`)
	e.raise(leadOwn)
	waitFor(t, "lead1 internal card reaches its reviewer", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentPermission, "interaction_id="+leadOwn.ID)
	})
	if e.pushesOf(leadOwn.ID) != 0 {
		t.Fatal("lead1 internal permission was pushed to the owner under default main_only")
	}

	e.s.handOverMainTasks(ctx, "conv1", "conv2")
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv2" })
	if e.s.ownerKeepsAgentCard(ctx, askQuestion("ix_after_rotate", "main-worker")) {
		t.Fatal("main-originated task lost main_only supervision after main rotation handover")
	}
}

func TestNativeCodexChildCardFollowsDirectionTask(t *testing.T) {
	e := newRouteEnv(t, newOrphanPlanFleetMem(), true)
	cardSupervisionScope(t, e.s, "") // the production default
	parent := e.agents[0]
	child := proto.Session{SessionID: "0190abcd-0001-7000-8000-000000000001", MachineID: parent.MachineID, Agent: "codex",
		Cwd: parent.Cwd, Status: proto.StatusBlocked, SourceKind: "codex_app_server", IsSubagent: true, ParentThreadID: "0190abcd-0000-7000-8000-000000000000",
		ParentSessionID: parent.SessionID}
	manual := proto.Session{SessionID: "codex-manual", MachineID: parent.MachineID, Agent: "codex", Cwd: parent.Cwd, Status: proto.StatusBlocked}
	e.listed(parent.MachineID, append(slices.Clone(e.agents), child, manual)...)
	if _, linked := e.s.taskOf(t.Context(), child.MachineID, child.SessionID); linked {
		t.Fatal("the native child must be absent from the task's direct links")
	}
	answer := func(caller string, ix proto.Interaction, session string) error {
		_, err := runJSON(t, e.s, caller, "interaction_answer", map[string]any{"machine": ix.MachineID, "session_id": session,
			"interaction_id": ix.ID, "allow": true, "reason": "This is within the task scope."})
		return err
	}
	ix := askPermission("ix_native_child_approval", child.SessionID)
	ix.Agent = "codex"
	done := e.raise(ix)
	if notice := e.noticeWith("lead1", "interaction_id="+ix.ID); !strings.Contains(notice, "session_id="+child.SessionID) || e.pushesOf(ix.ID) != 0 {
		t.Fatalf("the approval was not held for the leader with the child's full ID: %s", notice)
	}
	if todo, routed := e.s.routedTo(ix.ID, "lead1", false); !routed || todo != e.todo.ID {
		t.Fatalf("route to the leader = (%q, %v), want task %s", todo, routed, e.todo.ID)
	}
	if answer("conv2", ix, child.SessionID) == nil || answer("lead1", ix, parent.SessionID) == nil {
		t.Fatal("the child accepted an unrelated conversation or the parent's session ID")
	}
	mustDo(t, answer("lead1", ix, child.SessionID))
	if res := answerOf(t, done); res.Allow == nil || !*res.Allow || res.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("the child did not receive the leader's approval: %+v", res)
	}
	early := ix
	early.ID, early.SessionID = "codex-early-child", "0190abcd-0002-7000-8000-000000000002"
	raiseNative := func(ix proto.Interaction) <-chan []byte {
		payload := mustJSON(map[string]any{"interaction": ix, "codex_parent_session_id": parent.SessionID})
		reply := make(chan []byte, 1)
		e.raiseWG.Go(func() {
			result, _, _ := e.s.NodeRequest(e.raiseCtx, ix.MachineID, "interaction.create", payload)
			reply <- mustJSON(result)
		})
		e.noticeWith("lead1", "interaction_id="+ix.ID)
		return reply
	}
	reply := raiseNative(early)
	mustDo(t, answer("lead1", early, early.SessionID))
	got := string(recvWithin(t, reply, 5*time.Second, "missing supervisor decision"))
	if !strings.Contains(got, `"supervisor_decision":true`) || !strings.Contains(got, `"allow":true`) {
		t.Fatalf("missing supervisor approval in node reply: %s", got)
	}
	assertOwner := func(t *testing.T, ix proto.Interaction) <-chan proto.Resolution {
		t.Helper()
		done := e.raise(ix)
		if e.lastShown(ix.ID).Delegating || heldBySupervisor(e.s, ix.ID) || answer("lead1", ix, ix.SessionID) == nil {
			t.Fatalf("card %s was not restricted to the owner", ix.ID)
		}
		return done
	}
	for tool, input := range map[string]string{"Bash": `{"command":"touch sample"}`, "Edit": `{"file_path":"sample"}`} {
		t.Run("direct/"+tool, func(t *testing.T) {
			direct := askPermission("codex-direct-"+tool, parent.SessionID)
			direct.Agent, direct.ToolName, direct.ToolInput = "codex", tool, json.RawMessage(input)
			done := assertOwner(t, direct)
			if e.s.resolve(direct.ID, proto.Resolution{Allow: ptr(false), AnsweredBy: proto.AnsweredByAssistant}) == nil {
				t.Fatal("an assistant denial consumed the owner's card")
			}
			allow := tool == "Bash"
			mustDo(t, e.s.resolve(direct.ID, proto.Resolution{Allow: &allow}))
			if r := answerOf(t, done); r.Allow == nil || *r.Allow != allow || r.AnsweredBy != "" {
				t.Fatalf("owner decision = %+v, want allow=%v", r, allow)
			}
		})
	}
	assertOwner(t, askPermission("ix_native_manual", manual.SessionID))
	for _, class := range []proto.DecisionClass{proto.DecisionDirection, proto.DecisionOwnerKnows, proto.DecisionOutward,
		proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson} {
		owner := askPermission("ix_native_child_"+string(class), child.SessionID)
		owner.DecisionClass = class
		assertOwner(t, owner)
	}
	early.ID = "codex-early-child-off"
	raiseNative(early)
	cardSupervisionScope(t, e.s, agentCardSupervisionOff)
	e.s.settingsChanged(t.Context())
	waitFor(t, "unlisted child released and pushed in off", func() bool {
		return !heldBySupervisor(e.s, early.ID) && e.pushesOf(early.ID) > 0
	})
	if err := answer("lead1", early, early.SessionID); err == nil {
		t.Fatal("the leader answered an unlisted child after supervision was turned off")
	}
	assertOwner(t, askPermission("ix_native_child_off", child.SessionID))
	cardSupervisionScope(t, e.s, "")
	task := e.todo
	task.Origin, task.PlanID = "conv1", "plan-shared"
	task.Supervision = &Supervision{Supervisor: "conv1", SupervisorSource: "plan"}
	putTodo(e.s, task)
	mustDo(t, e.s.savePlan(t.Context(), &TaskPlan{ID: task.PlanID, Conversation: task.Origin, State: planStarted,
		Tasks: []PlanTask{{TodoID: task.ID, Machine: child.MachineID, Cwd: child.Cwd, Workspace: &TaskWorkspace{Mode: workspaceNew}}}}))
	choice := askQuestion("codex-child-choice", child.SessionID)
	choice.Agent, choice.ToolName, choice.CanCancel, choice.Cwd = "codex", "request_user_input", true, child.Cwd
	plan := proto.Interaction{ID: "ix_eee38421e86f011b", MachineID: child.MachineID, SessionID: child.SessionID, Cwd: child.Cwd,
		Kind: proto.IxPlan, Agent: "codex", ToolName: "ExitPlanMode", ToolUseID: "plan-1", Plan: "Run the routing tests.",
		CreatedAt: choice.CreatedAt, ExpiresAt: choice.ExpiresAt}
	if got, ok := e.s.dedicatedTaskWorkspaceCard(t.Context(), choice); !ok || got.ID != task.ID {
		t.Fatal("the child's cwd must match the dedicated task workspace")
	}
	t.Run("request_user_input", func(t *testing.T) { assertOwner(t, choice) })
	t.Run("confirmPlan", func(t *testing.T) { assertOwner(t, plan) })
	mustDo(t, e.s.patchPlanTask(t.Context(), task.PlanID, 0, func(pt *PlanTask) { pt.Readonly = true }))
	if res, decided, err := e.s.capabilityDecide(t.Context(), plan, new(bool)); err != nil || !decided || res.Approve == nil || *res.Approve {
		t.Fatalf("read-only child plan must be denied by policy: %+v, decided=%v, err=%v", res, decided, err)
	}
	child.ParentSessionID = child.ParentThreadID // The runtime's public parent mapping has not arrived yet.
	e.listed(parent.MachineID, append(slices.Clone(e.agents), child, manual)...)
	choice.ID = "codex-child-choice-unmapped-parent"
	plan.ID, plan.ToolUseID = "ix_cb386a613077a2c8", "plan-2"
	t.Run("unmapped_parent/request_user_input", func(t *testing.T) { assertOwner(t, choice) })
	t.Run("unmapped_parent/confirmPlan", func(t *testing.T) { assertOwner(t, plan) })
	cardSupervisionScope(t, e.s, agentCardSupervisionAll)
	ix.ID, ix.SessionID = "codex-manual-approval", manual.SessionID
	assertOwner(t, ix)
}

// Supervised tasks route to their supervisor; standalone Agents route to the owner.
func TestAgentCardSupervisionScopeSupervised(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	cardSupervisionScope(t, e.s, agentCardSupervisionSupervised)
	listStandalone(e)

	// Lead-originated supervised task (e.todo) routes to lead1.
	leadQ := askQuestion("ix_sup_lead_q", "worker-1")
	e.raise(leadQ)
	e.noticeWith("lead1", "interaction_id="+leadQ.ID)
	if !heldBySupervisor(e.s, leadQ.ID) || !e.lastShown(leadQ.ID).Delegating {
		t.Fatal("supervised task card was not routed to its supervisor under scope=supervised")
	}
	if e.pushesOf(leadQ.ID) != 0 {
		t.Fatal("supervised task card was pushed to owner under scope=supervised")
	}

	// Standalone ordinary Agent goes straight to owner without hitting handNonOwnerCard.
	for _, ix := range []proto.Interaction{askQuestion("ix_sup_alone_q", "standalone-agent"), askPermission("ix_sup_alone_p", "standalone-agent")} {
		ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
		e.raise(ix)
		waitFor(t, "standalone card "+ix.ID+" shown", func() bool { _, ok := e.shown(ix.ID); return ok })
		if e.lastShown(ix.ID).Delegating || heldBySupervisor(e.s, ix.ID) {
			t.Fatalf("standalone card %s went to a supervisor under scope=supervised", ix.ID)
		}
		waitFor(t, "standalone card "+ix.ID+" pushed", func() bool { return e.pushesOf(ix.ID) > 0 })
		if hasRelayFrom(e.s, "conv1", e.s.inputCardSource(ix, false), "interaction_id="+ix.ID) {
			t.Fatalf("standalone card %s was relayed to main reviewer under scope=supervised", ix.ID)
		}
	}
}

// Narrowing agent_card_supervision live releases only the held cards that now fall outside the narrower scope: a
// dispatched agent's card stays with its supervisor in every scope but "off".
func TestAgentCardSupervisionNarrowingReleasesOnlyOutOfScopeHeldCards(t *testing.T) {
	e := newRouteEnv(t, nil, true) // starts with scope=all; e.todo has Origin="lead1" on worker-1
	ctx := context.Background()
	setSettings(t, e.s, func(v *Settings) {
		off := false
		v.MainTasksQuiet = &off // push main-originated task cards when released to owner
	})
	mainTodo, err := e.s.createTodo(ctx, "Main task", "from main", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	e.s.superviseTodo(ctx, mainTodo.ID, "conv1", []string{"done"}, 30)
	if err := e.s.linkTodoAgent(ctx, mainTodo.ID, "mac", "worker-2", "补测试", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}

	leadQ := askQuestion("ix_narrow_lead", "worker-1")
	mainQ := askQuestion("ix_narrow_main", "worker-2")
	e.raise(leadQ)
	e.raise(mainQ)
	e.noticeWith("lead1", "interaction_id="+leadQ.ID)
	e.noticeWith("conv1", "interaction_id="+mainQ.ID)
	if !heldBySupervisor(e.s, leadQ.ID) || !heldBySupervisor(e.s, mainQ.ID) {
		t.Fatal("both cards should be held under scope=all")
	}

	// Narrow all -> main_only: both are dispatched agents' cards, so both stay held by their supervisors.
	cardSupervisionScope(t, e.s, agentCardSupervisionMainOnly)
	e.s.settingsChanged(ctx)
	if !heldBySupervisor(e.s, leadQ.ID) || !heldBySupervisor(e.s, mainQ.ID) || e.pushesOf(leadQ.ID)+e.pushesOf(mainQ.ID) != 0 {
		t.Fatal("a dispatched agent's card was released to the owner when narrowing to main_only")
	}

	// Narrow main_only -> off, the owner's own switch: both held cards release to the owner.
	cardSupervisionScope(t, e.s, agentCardSupervisionOff)
	e.s.settingsChanged(ctx)
	for _, id := range []string{leadQ.ID, mainQ.ID} {
		waitFor(t, id+" released to owner", func() bool {
			ix, ok := e.shown(id)
			return ok && !heldBySupervisor(e.s, id) && !ix.Delegating && e.pushesOf(id) > 0
		})
	}
}

// PUT/GET /api/v1/assistant validates agent_card_supervision, persists across restarts, and keeps the legacy
// agent_cards_to_owner boolean in sync both ways for rolling upgrades.
func TestAgentCardSupervisionAPIKeepsTheSwitchCompatible(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	if v := getAssistantView(t, s); v["agent_card_supervision"] != agentCardSupervisionMainOnly || v["agent_cards_to_owner"] != false {
		t.Fatalf("default view: scope=%v switch=%v", v["agent_card_supervision"], v["agent_cards_to_owner"])
	}
	for _, tc := range []struct {
		scope     string
		wantOwner bool
	}{
		{agentCardSupervisionSupervised, false},
		{agentCardSupervisionAll, false},
		{agentCardSupervisionOff, true},
		{agentCardSupervisionMainOnly, false},
	} {
		code, v := putAssistant(t, s, `{"agent_card_supervision":"`+tc.scope+`"}`)
		if code != http.StatusOK || v["agent_card_supervision"] != tc.scope || v["agent_cards_to_owner"] != tc.wantOwner {
			t.Fatalf("PUT scope=%s: code=%d scope=%v switch=%v", tc.scope, code, v["agent_card_supervision"], v["agent_cards_to_owner"])
		}
	}
	if code, _ := putAssistant(t, s, `{"agent_card_supervision":"sometimes"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown scope: code=%d, want 400", code)
	}
	if v := getAssistantView(t, s); v["agent_card_supervision"] != agentCardSupervisionMainOnly {
		t.Fatalf("refused write changed scope: %v", v["agent_card_supervision"])
	}
	// Scope wins over the older boolean in the same body.
	if _, v := putAssistant(t, s, `{"agent_card_supervision":"supervised","agent_cards_to_owner":true}`); v["agent_card_supervision"] != agentCardSupervisionSupervised || v["agent_cards_to_owner"] != false {
		t.Fatalf("both in one body: scope=%v switch=%v", v["agent_card_supervision"], v["agent_cards_to_owner"])
	}
	again, _ := restartedService(t, st)
	if again.agentCardSupervision(ctx) != agentCardSupervisionSupervised || getAssistantView(t, again)["agent_card_supervision"] != agentCardSupervisionSupervised {
		t.Fatal("supervised did not survive a restart")
	}
	// Legacy client writing only agent_cards_to_owner: true -> off, false -> main_only.
	if _, v := putAssistant(t, again, `{"agent_cards_to_owner":true}`); v["agent_card_supervision"] != agentCardSupervisionOff || v["agent_cards_to_owner"] != true {
		t.Fatalf("legacy switch true: scope=%v switch=%v", v["agent_card_supervision"], v["agent_cards_to_owner"])
	}
	if _, v := putAssistant(t, again, `{"agent_cards_to_owner":false}`); v["agent_card_supervision"] != agentCardSupervisionMainOnly || v["agent_cards_to_owner"] != false {
		t.Fatalf("legacy switch false: scope=%v switch=%v", v["agent_card_supervision"], v["agent_cards_to_owner"])
	}
	// Older persisted settings with only agent_cards_to_owner=true still read as off.
	old, _ := newQuietServiceOn(t, &memStore{})
	if _, err := old.updateSettings(ctx, func(v *Settings) error { on := true; v.AgentCardsToOwner = &on; return nil }); err != nil {
		t.Fatal(err)
	}
	if v := getAssistantView(t, old); v["agent_card_supervision"] != agentCardSupervisionOff || v["agent_cards_to_owner"] != true {
		t.Fatalf("older saved switch true: scope=%v switch=%v", v["agent_card_supervision"], v["agent_cards_to_owner"])
	}
}

// persona_settings: assistant.agent_card_supervision reads the scope, rejects unknown values, changes via approval
// card naming both scopes, stays in sync with the web view and legacy assistant.agent_cards_to_owner.
func TestAgentCardSupervisionPersonaSettingsTool(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})
	tool := settingsToolAs(ctx, s, "c1")
	approve := func(wantCard string) {
		testGo(t, func() {
			q, ok := awaitCard(s)
			if !ok {
				return
			}
			if wantCard != "" && cardChange(q.Summary) != wantCard {
				t.Errorf("approval card: %q want %q", q.Summary, wantCard)
			}
			allow := true
			answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
				t.Errorf("answer: %v", err)
			}
		})
	}
	if got, isErr := tool(`{"action":"get","key":"assistant.agent_card_supervision"}`); isErr || got != agentCardSupervisionMainOnly {
		t.Fatalf("default read: %q error=%v", got, isErr)
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.agent_card_supervision","value":"sometimes"}`); !isErr {
		t.Fatalf("unknown scope was accepted: %q", out)
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.agent_card_supervision","value":"main_only"}`); isErr || len(s.pendingQuestions()) != 0 {
		t.Fatalf("current scope should be a no-op: %q error=%v", out, isErr)
	}
	name := func(m string) string {
		return i18n.T(i18n.Default, "assistant-settings_tool.agent_card_supervision_"+m)
	}
	approve(i18n.T(i18n.Default, "assistant-settings_tool.change_agent_card_supervision", i18n.Args{"before": name(agentCardSupervisionMainOnly), "after": name(agentCardSupervisionSupervised)}))
	if out, isErr := tool(`{"action":"set","key":"assistant.agent_card_supervision","value":"supervised"}`); isErr {
		t.Fatalf("approved change: %q", out)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.agent_card_supervision"}`); got != agentCardSupervisionSupervised {
		t.Fatalf("read back: %q", got)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.agent_cards_to_owner"}`); got != "false" {
		t.Fatalf("legacy key under supervised: %q", got)
	}
	if v := getAssistantView(t, s); v["agent_card_supervision"] != agentCardSupervisionSupervised || v["agent_cards_to_owner"] != false {
		t.Fatalf("web view disagrees: scope=%v switch=%v", v["agent_card_supervision"], v["agent_cards_to_owner"])
	}
	// Legacy key false under supervised is a no-op (keeps supervised); true turns scope to off.
	if out, isErr := tool(`{"action":"set","key":"assistant.agent_cards_to_owner","value":false}`); isErr || len(s.pendingQuestions()) != 0 {
		t.Fatalf("false under supervised should be a no-op: %q error=%v", out, isErr)
	}
	approve("")
	if out, isErr := tool(`{"action":"set","key":"assistant.agent_cards_to_owner","value":true}`); isErr {
		t.Fatalf("legacy key true: %q", out)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.agent_card_supervision"}`); got != agentCardSupervisionOff {
		t.Fatalf("legacy key true did not set scope to off: %q", got)
	}
	if settingTitles["assistant.agent_card_supervision"] != "title_agent_card_supervision" {
		t.Fatal("no approval-card title for assistant.agent_card_supervision")
	}
}
