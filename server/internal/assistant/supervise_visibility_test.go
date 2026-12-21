//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentSendOmitsSideConversationSender(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	assigned, err := s.createTodo(ctx, "Example task", "Fix and verify the example task.", "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, assigned.ID, "conv1", []string{"Tests pass"}, 30)
	requireSupervisionOK(t, s.linkTodoAgent(ctx, assigned.ID, "box", "s1abcdef", "Example task", "/code/app", "claude"))
	f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle})
	args := json.RawMessage(`{"machine":"box","session_id":"s1abcdef","text":"Can you explain a different change?"}`)
	if _, err := s.runTool(ctx, "server", "conv-other", "agent_send", args); err != nil {
		t.Fatal(err)
	}
	messages := sentToAgent(f)
	want := `<persona-context kind="side-conversation">
This message does not replace or complete your assigned task. Answer it separately, then continue that task.
</persona-context>
<persona-side-conversation />
Can you explain a different change?`
	failSupervisionIf(t, len(messages) != 1 || messages[0] != want || sentSources(f)[0] != "side_conversation conv-other", "side instruction = %q, want %q", messages, want)
	if _, err := s.runTool(ctx, "server", "conv1", "agent_send", args); err != nil {
		t.Fatal(err)
	}
	messages = sentToAgent(f)
	failSupervisionIf(t, len(messages) != 2 || messages[1] != "Can you explain a different change?", "owner instruction misclassified: %q", messages)
	f.setSessions("box", proto.Session{SessionID: "s2abcdef", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle})
	unassigned := json.RawMessage(`{"machine":"box","session_id":"s2abcdef","text":"Can you explain a different change?"}`)
	if _, err := s.runTool(ctx, "server", "conv-other", "agent_send", unassigned); err != nil {
		t.Fatal(err)
	}
	messages = sentToAgent(f)
	failSupervisionIf(t, len(messages) != 3 || messages[2] != "Can you explain a different change?", "unassigned instruction misclassified: %q", messages)
}

func TestSupervisionInfoNeverWakes(t *testing.T) {
	s, f := newQuietService(t)
	s.signal(superviseSignal{Todo: "todo_example", Kind: sigReport, Report: upReportProgress, Key: "step-1"})
	failSupervisionIf(t, len(s.supervise.pending) != 0 || s.supervise.timer != nil || len(f.notices()) != 0, "an info update scheduled a main-conversation wake")
	failSupervisionIf(t, (superviseSignal{Kind: sigIdle}).level() != supervisionTriage, "a stopped task is not triage")
}

func TestDigestDedupDoesNotWakeMainTwice(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	ctx := context.Background()
	assigned, err := s.createTodo(ctx, "Example task", "Collect task evidence.", "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, assigned.ID, "conv1", []string{"Evidence collected"}, 30)
	g := superviseSignal{Todo: assigned.ID, Session: "example-agent", Kind: sigIdle, Key: "first-turn", Detail: "No task handoff occurred."}
	s.signal(g)
	waitFor(t, "first synthetic supervision wake", func() bool { return len(f.notices()) == 1 })
	g.Key = "second-turn"
	g.At = time.Now().Add(-time.Minute)
	s.signal(g)
	// Make dispatch due synchronously, without a wall-clock sleep or changing the deduplication clock.
	b := &s.supervise
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer, b.last = nil, time.Time{}
	b.mu.Unlock()
	s.sendDigest(ctx)
	if notices := f.notices(); len(notices) != 1 {
		t.Fatalf("unchanged task/Agent/status/summary woke main again: %q", notices)
	}
}

func TestSupervisionSummaryDedupPersists(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	entry := prompts.SuperviseEntry{ID: "todo_example", AgentID: "agent-example", Last: "Still waiting for task evidence."}
	g := superviseSignal{Todo: entry.ID, Machine: "example-machine", Session: entry.AgentID, Kind: sigIdle, Key: "turn-one"}
	out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now)
	failSupervisionIf(t, err != nil || len(out) != 1, "first reservation: %v, %v", out, err)
	// A restarted manager has no in-memory sent keys; its Postgres setting still prevents the duplicate.
	restarted, _ := newQuietServiceOn(t, st)
	g.Key, g.Minutes = "turn-two", 12
	g.Detail = "A differently worded judge reason."
	out, _, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(12*time.Minute))
	failSupervisionIf(t, err != nil || len(out) != 0, "unchanged summary woke after restart: %v, %v", out, err)
	out, _, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(30*time.Minute))
	failSupervisionIf(t, err != nil || len(out) != 0, "unchanged routine deduplication expired: %v, %v", out, err)
}

func TestSupervisionDedupKeepsNewInformation(t *testing.T) {
	for _, changed := range []string{"task", "agent", "state", "summary", "question"} {
		t.Run(changed, func(t *testing.T) {
			s, _ := newQuietServiceOn(t, &memStore{})
			e := prompts.SuperviseEntry{ID: "todo_example", AgentID: "agent-example", Last: "No task delivery yet."}
			g := superviseSignal{Todo: e.ID, Session: e.AgentID, Kind: sigIdle, Key: "one"}
			now := time.Now()
			if _, _, _, err := s.reserveSupervision(context.Background(), []prompts.SuperviseEntry{e}, []superviseSignal{g}, now); err != nil {
				t.Fatal(err)
			}
			switch changed {
			case "task":
				g.Todo = "another-task"
			case "agent":
				g.Session = "another-agent"
			case "state":
				g.Kind = sigReview
			case "summary":
				e.Last = "Task evidence is available now."
			case "question":
				e.Ask = "Should the change be enabled?"
			}
			out, _, _, err := s.reserveSupervision(context.Background(), []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Minute))
			failSupervisionIf(t, err != nil || len(out) != 1, "new information suppressed: %v, %v", out, err)
		})
	}
}

// Signals whose news is not their agent's words (#6027): the owner's answer to a new round of a decision, a new
// round's recheck or undecidable review, a retry's failure or start. A new one goes through while the stopped agent's
// last words stay the same; the same one told again, as by a restarted manager, does not.
func TestSupervisionDedupKeepsEachNewEvent(t *testing.T) {
	for _, c := range []struct{ name, kind, first, next string }{
		{"another answer to a new round", sigOwnerCannot, "explain_first@2026-11-01T12:00:00Z", "decide_yourself@2026-11-01T12:04:00Z"},
		{"the same answer to a new round", sigOwnerCannot, "explain_first@2026-11-01T12:00:00Z", "explain_first@2026-11-01T12:04:00Z"},
		{"a new round's recheck", sigRecheck, "recheck@2026-11-01T12:00:00Z", "recheck@2026-11-01T12:04:00Z"},
		{"a new undecidable review", sigUndecidable, "undecidable@2026-11-01T12:00:00Z", "undecidable@2026-11-01T12:04:00Z"},
		{"a retry that fails the same way", sigFailed, "The new tab's shell did not take the start line.", "retry 1: The new tab's shell did not take the start line."},
		{"another retry that started", sigStarted, "retry 1", "retry 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			st := &memStore{}
			s, _ := newQuietServiceOn(t, st)
			now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
			e := prompts.SuperviseEntry{ID: "todo_example", AgentID: "agent-example", Last: "Two ways to roll it out: A or B."}
			g := superviseSignal{Todo: e.ID, Session: e.AgentID, Kind: c.kind, Key: c.first, Detail: "Synthetic detail."}
			reserve := func(s *Service, at time.Time) int {
				out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, at)
				requireSupervisionOK(t, err)
				return len(out)
			}
			failSupervisionIf(t, reserve(s, now) != 1, "the first event was not told")
			restarted, _ := newQuietServiceOn(t, st)
			failSupervisionIf(t, reserve(restarted, now.Add(5*time.Minute)) != 0, "the same event was told twice")
			g.Key = c.next
			if reserve(restarted, now.Add(6*time.Minute)) != 1 {
				t.Fatalf("the new event (key %q) was folded into the one before (key %q)", c.next, c.first)
			}
		})
	}
}

// A new turn or sweep of a signal whose key only moves with time is not news while its agent's words stay the same.
func TestSupervisionDedupFoldsANewTurnWithTheSameWords(t *testing.T) {
	for _, kind := range []string{sigIdle, sigStalled, sigInterrupted, sigUnjudged} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			s, _ := newQuietServiceOn(t, &memStore{})
			now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
			e := prompts.SuperviseEntry{ID: "todo_example", AgentID: "agent-example", Last: "Still waiting for task evidence."}
			g := superviseSignal{Todo: e.ID, Session: e.AgentID, Kind: kind, Key: "2026-11-01T12:00:00Z"}
			if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now); err != nil || len(out) != 1 {
				t.Fatalf("first: %v, %v", out, err)
			}
			g.Key = "2026-11-01T12:10:00Z"
			if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(10*time.Minute)); err != nil || len(out) != 0 {
				t.Fatalf("a new turn with the same words woke the supervisor again: %v, %v", out, err)
			}
		})
	}
}

func TestSupervisionReservationRollbackAndFailure(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	ctx := context.Background()
	e := prompts.SuperviseEntry{ID: "todo_example", Last: "Synthetic summary."}
	g := superviseSignal{Todo: e.ID, Kind: sigIdle}
	now := time.Now()
	_, _, rollback, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now)
	requireSupervisionOK(t, err)
	rollback()
	out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Second))
	failSupervisionIf(t, err != nil || len(out) != 1, "failed delivery poisoned retry: %v, %v", out, err)
	st.FailKey(superviseDedupKey, errors.New("synthetic read failure"))
	_, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Minute))
	failSupervisionIf(t, err == nil || len(kept) != 1, "read failure was treated as an empty successful history")
}

func TestSupervisionRegisteredBeforeDispatch(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	f.onAssistantSend = func(_ *fakeHub, _ map[string]any) {
		if _, err := s.toolSupervisionFinish(ctx, "conv1", json.RawMessage(`{"visibility":"silent","summary":"Handled during dispatch."}`)); err != nil {
			t.Errorf("fast tool call lost its supervision context: %v", err)
		}
	}
	requireSupervisionOK(t, s.deliverRelay(ctx, "server", "conv1", relayMsg{Tool: superviseTool, Text: "Synthetic supervision."}))
	failSupervisionIf(t, !s.supervising("conv1"), "dispatch released its own supervision hold")
	// End the first supervision turn before testing a standalone failed dispatch on conv1
	// (an overlapping failed dispatch intentionally leaves an earlier still-active lease intact).
	s.endSupervisionTurn(ctx, "conv1", time.Now(), false)
	f.onAssistantSend = nil
	f.failAssistant = errors.New("synthetic dispatch failure")
	if err := s.deliverRelay(ctx, "server", "conv1", relayMsg{Tool: superviseTool}); err == nil {
		t.Fatal("dispatch failure ignored")
	}
	failSupervisionIf(t, s.supervising("conv1"), "failed dispatch left unrelated user input held")
}

func TestSupervisionFinishVisibility(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	args := json.RawMessage(`{"visibility":"silent","summary":"Checked: no task delivery occurred."}`)
	if res, err := s.toolSupervisionFinish(ctx, "normal-user-turn", args); err != nil || !strings.Contains(res, `"noop":true`) || strings.Contains(res, `"visibility"`) {
		t.Fatalf("ordinary turn finish = %q, %v; want a harmless no-op without a fold disposition", res, err)
	}
	s.holdPushes(ctx, "conv1")
	res, err := s.toolSupervisionFinish(ctx, "conv1", args)
	var body map[string]string
	failSupervisionIf(t, err != nil || json.Unmarshal([]byte(res), &body) != nil || body["visibility"] != "silent" || body["level"] != supervisionTriage, "silent finish: %q, %v", res, err)
	failSupervisionIf(t, !s.supervising("conv1"), "silent finish released automatic notifications")
	res, err = s.toolSupervisionFinish(ctx, "conv1", json.RawMessage(`{"visibility":"user","summary":"A decision is needed."}`))
	failSupervisionIf(t, err != nil || json.Unmarshal([]byte(res), &body) != nil || body["level"] != supervisionUser, "visible finish: %q, %v", res, err)
	res, err = s.toolSupervisionFinish(ctx, "conv1", args)
	failSupervisionIf(t, !keptVisible(res, err), "a promoted turn was hidden again: %q, %v", res, err)
	s.holdPushes(ctx, "conv2")
	s.promoteSupervision("conv2")
	res, err = s.toolSupervisionFinish(ctx, "conv2", args)
	failSupervisionIf(t, !keptVisible(res, err), "a user notification or question could be hidden: %q, %v", res, err)
}

func TestInternalAcceptedReviewDisposition(t *testing.T) {
	for _, tc := range []struct {
		name           string
		verdict        string
		autoReview     bool
		autoState      string
		autoRound      int
		round          int
		parent         string
		userRequested  bool
		userCheck      bool
		missingPlan    bool
		continued      bool
		wantBackground bool
	}{
		{name: "independent clean review", verdict: reviewAccepted, autoReview: true, wantBackground: true},
		{name: "independent blocking review", verdict: reviewAccepted, autoReview: true, autoState: autoBlocking, wantBackground: true},
		{name: "running review stays visible", verdict: reviewAccepted, autoReview: true, autoState: autoRunning},
		{name: "failed review stays visible", verdict: reviewAccepted, autoReview: true, autoState: autoFailed},
		{name: "cancelled review stays visible", verdict: reviewAccepted, autoReview: true, autoState: autoCancelled},
		{name: "old-round review stays visible", verdict: reviewAccepted, autoReview: true, autoRound: 1},
		{name: "rework", verdict: reviewAccepted, round: 1, wantBackground: true},
		{name: "internal subtask", verdict: reviewAccepted, parent: "todo_parent", wantBackground: true},
		{name: "continued task uses its current plan", verdict: reviewAccepted, autoReview: true, continued: true, wantBackground: true},
		{name: "user requested wins over every internal source", verdict: reviewAccepted, autoReview: true, round: 2, parent: "todo_parent", userRequested: true},
		{name: "owner verification stays visible", verdict: reviewAccepted, autoReview: true, userCheck: true},
		{name: "needs user stays visible", verdict: reviewNeedsUser, autoReview: true},
		{name: "ordinary supervised task stays visible", verdict: reviewAccepted},
		{name: "missing plan fails open", verdict: reviewAccepted, autoReview: true, missingPlan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, f, todo := newSupervisedService(t)
			planID := "plan_" + todo.ID
			s.todos.mu.Lock()
			cur := s.todos.todos[todo.ID]
			cur.PlanID = planID
			if tc.autoReview {
				state := tc.autoState
				if state == "" {
					state = autoClean
				}
				cur.Supervision.AutoReview = &AutoReview{ID: "rv_test", State: state, Round: tc.autoRound}
			}
			cur.Supervision.Round = tc.round
			s.todos.mu.Unlock()
			if tc.missingPlan {
				s.tasks.mu.Lock()
				for _, plan := range s.tasks.plans {
					for i := range plan.Tasks {
						if plan.Tasks[i].TodoID == todo.ID {
							plan.Tasks[i].TodoID = ""
						}
					}
				}
				s.tasks.mu.Unlock()
			}
			if !tc.missingPlan {
				now := time.Now().UTC()
				if err := s.savePlan(ctx, &TaskPlan{ID: planID, Conversation: "conv1", State: planStarted, CreatedAt: now, UpdatedAt: now, Tasks: []PlanTask{{
					TodoID: todo.ID, Title: todo.Title, UserRequested: tc.userRequested, Parent: tc.parent,
				}}}); err != nil {
					t.Fatal(err)
				}
				if tc.continued {
					s.tasks.mu.Lock()
					for id, plan := range s.tasks.plans {
						if id == planID {
							continue
						}
						for i := range plan.Tasks {
							if plan.Tasks[i].TodoID == todo.ID {
								plan.Tasks[i].TodoID = ""
							}
						}
					}
					s.tasks.mu.Unlock()
					s.todos.mu.Lock()
					s.todos.todos[todo.ID].PlanID = "plan_historical_" + todo.ID
					s.todos.mu.Unlock()
					if err := s.savePlan(ctx, &TaskPlan{ID: "plan_historical_" + todo.ID, Conversation: "conv1", State: planStarted, CreatedAt: now, UpdatedAt: now, Tasks: []PlanTask{{
						Title: todo.Title, UserRequested: true,
					}}}); err != nil {
						t.Fatal(err)
					}
				}
			}
			startHeldSupervision(t, s, f, "server", "conv1")
			s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
			args := map[string]any{"verdict": tc.verdict, "user_check": tc.userCheck}
			if tc.verdict == reviewNeedsUser {
				args["reason"] = "Choose whether the internal result should be published"
				args["recommend"] = "Publish it"
			}
			res := reviewTask(t, s, todo.ID, args)
			var receipt struct {
				Background bool `json:"background"`
			}
			_ = json.Unmarshal([]byte(res), &receipt)
			if receipt.Background != tc.wantBackground {
				t.Fatalf("task_review background=%v, want %v: %s", receipt.Background, tc.wantBackground, res)
			}
			fin, err := s.toolSupervisionFinish(ctx, "conv1", json.RawMessage(`{"visibility":"silent","summary":"Handled internally."}`))
			failSupervisionIf(t, tc.wantBackground && (err != nil || !strings.Contains(fin, `"visibility":"silent"`)), "internal accepted review still promoted the round: %q, %v", fin, err)
			failSupervisionIf(t, !tc.wantBackground && !keptVisible(fin, err), "a user-visible review could be hidden by a silent finish: %q, %v", fin, err)
		})
	}
}
