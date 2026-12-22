//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCrossMachinePlanContinuationExecuteApproval(t *testing.T) {
	const writableChoice = "授权在一号机可写落地并实测"
	const researchChoice = "继续只读调研"
	for _, tc := range []struct {
		name, mode, requested, want, target      string
		card, recommended, unbound, invalidScope bool
		stale, superseded, manual, laterScope    bool
		research, question, changed              bool
	}{
		{name: "no approval", mode: "execute", requested: "default"},
		{name: "no approval inherits plan", mode: "execute", want: "plan"},
		{name: "unbound card grants nothing", mode: "execute", requested: "default", card: true, unbound: true},
		{name: "manual note is not approval", mode: "execute", manual: true, invalidScope: true},
		{name: "approval before predecessor", mode: "execute", stale: true, invalidScope: true},
		{name: "decision on another todo", mode: "execute", invalidScope: true},
		{name: "ordinary question card grants nothing", mode: "execute", requested: "default", question: true, invalidScope: true},
		{name: "recommended research option denies writes", mode: "execute", requested: "default", card: true, research: true, recommended: true, invalidScope: true},
		{name: "other research option denies writes", mode: "execute", requested: "default", card: true, research: true, invalidScope: true},
		{name: "superseded after binding", mode: "execute", requested: "default", card: true, superseded: true},
		{name: "later scope revision supersedes binding", mode: "execute", requested: "default", card: true, laterScope: true},
		{name: "scope still research", mode: "research", requested: "default", card: true, unbound: true},
		{name: "Chinese card permits inferred default", mode: "execute", want: "default", target: "box", card: true},
		{name: "Chinese recommended option permits explicit default", mode: "execute", requested: "default", want: "default", target: "box", card: true, recommended: true},
		{name: "Chinese card grant stays on the offered computer", mode: "execute", requested: "default", card: true, recommended: true, changed: true},
		{name: "acceptEdits refused", mode: "execute", requested: "acceptEdits", target: "box", card: true, changed: true},
		{name: "auto refused", mode: "execute", requested: "auto", target: "box", card: true, changed: true},
		{name: "bypassPermissions refused", mode: "execute", requested: "bypassPermissions", target: "box", card: true, changed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database := managerDB(t)
			var err error
			e, todo, _ := setupHandoffFixture(t, database, "codex", "codex", "plan", proto.Session{
				SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
			})
			e.s.mainPlansWait = false
			var decisionID string
			if tc.card {
				choice, other := writableChoice, researchChoice
				if tc.research {
					choice, other = researchChoice, writableChoice
				}
				recommend := other
				if tc.recommended {
					recommend = choice
				}
				answerCrossMachineDecision(t, e, todo.ID, recommend, choice, writableChoice, researchChoice)
				rows, err := database.ListTodoDecisions(ctx, todo.ID, false)
				index := slices.IndexFunc(rows, func(row db.TodoDecisionRow) bool { return row.Choice == choice })
				if err != nil || index < 0 || rows[index].Source != db.DecisionCard || rows[index].GrantsExecute != !tc.research || !strings.HasPrefix(rows[index].SourceMessage, askDecisionPrefix) {
					t.Fatalf("expected an owner-authored Chinese card decision: %+v (%v)", rows, err)
				}
				if !tc.unbound {
					decisionID = rows[index].ID
				}
			}
			if tc.question {
				question := askQuestion("ix_scope", "agent01")
				question.MachineID, question.TodoID = "box", wireids.TodoID(todo.ID)
				e.s.cardDecisions(ctx, question, proto.Resolution{Answers: map[string]string{"用哪个分支？": writableChoice}}, "resolved")
				rows, err := database.ListTodoDecisions(ctx, todo.ID, false)
				index := slices.IndexFunc(rows, func(row db.TodoDecisionRow) bool { return row.SourceMessage == question.ID })
				if err != nil || index < 0 || rows[index].Source != db.DecisionCard || rows[index].GrantsExecute {
					t.Fatalf("ordinary question answer gained authority: %+v (%v)", rows, err)
				}
				decisionID = rows[index].ID
			}
			if tc.manual || tc.stale {
				at := time.Now().UTC()
				asked := at.Add(-time.Microsecond)
				if tc.stale {
					at = todo.Agents[0].LinkedAt.Add(-time.Minute)
					asked = at.Add(-time.Microsecond)
				}
				decision := db.TodoDecisionRow{ID: "dec_execute", TodoID: todo.ID, Source: db.DecisionCard, Question: "Which work mode should the continuation use?",
					Choice: writableChoice, SourceMachine: "box", SourceSession: "agent01", SourceMessage: askDecisionPrefix + asked.Format(time.RFC3339Nano), GrantsExecute: true, CreatedAt: at}
				if tc.manual {
					decision.Source = db.DecisionManual
				}
				if inserted, err := database.InsertTodoDecision(ctx, decision); err != nil || !inserted {
					t.Fatalf("record card decision: inserted %v, error %v", inserted, err)
				}
				decisionID = decision.ID
			}
			if tc.invalidScope && decisionID == "" {
				other := e.create("a different task")
				decisionID = "dec_other"
				decision := db.TodoDecisionRow{ID: decisionID, TodoID: other.ID, Source: db.DecisionCard, Question: "Which work mode?",
					Choice: writableChoice, SourceMachine: "box", SourceSession: "agent01", SourceMessage: "ix_other", CreatedAt: time.Now().UTC()}
				if inserted, err := database.InsertTodoDecision(ctx, decision); err != nil || !inserted {
					t.Fatalf("record decision for another to-do: inserted %v, error %v", inserted, err)
				}
			}
			scope, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "work_mode": tc.mode, "decision_id": decisionID,
				"change": "Record the effective mode for the remaining tests.", "why": "Keep the handoff aligned with scope."})
			_, err = e.s.toolTaskScope(ctx, "server", "m1", scope)
			if tc.invalidScope {
				var blocked handoffBlockerError
				if !errors.As(err, &blocked) || blocked.code != "permission_escalation" || !strings.Contains(err.Error(), "decision_id") {
					t.Fatalf("invalid scope decision was accepted: %v", err)
				}
				if tc.requested == "" {
					return
				}
			} else if err != nil {
				t.Fatalf("record scope: %v", err)
			}
			if decisionID != "" && !tc.invalidScope {
				brief, ok := e.s.briefOfTodo(todo.ID)
				event := brief.Log[len(brief.Log)-1]
				if !ok || event.DecisionID != decisionID || !event.ScopeRevision.Equal(brief.scopeRevision()) {
					t.Fatalf("scope did not retain decision and revision: %+v", event)
				}
			}
			if tc.superseded {
				revoke := db.TodoDecisionRow{ID: "dec_revoke", TodoID: todo.ID, Source: db.DecisionManual, Question: "Which work mode?", Choice: "继续只读排查", SupersedesID: decisionID, CreatedAt: time.Now().UTC()}
				if inserted, err := database.InsertTodoDecision(ctx, revoke); err != nil || !inserted {
					t.Fatalf("supersede card decision: inserted %v, error %v", inserted, err)
				}
			}
			if tc.laterScope {
				later, _ := json.Marshal(map[string]string{"todo_id": todo.ID, "change": "Change another scope item", "why": "Revised agreement"})
				if _, err := e.s.toolTaskScope(ctx, "server", "m1", later); err != nil {
					t.Fatal(err)
				}
			}
			continuation := map[string]any{
				"title": "Continue the work", "prompt": "Continue the remaining work.", "machine": "server", "cwd": "/code/app", "launcher": "codex", "role": "worker", "readonly": false,
				"continues": todo.ID, "continues_why": "Move to the other computer", "user_requested": true,
			}
			if tc.requested != "" {
				continuation["permission"] = tc.requested
			}
			if tc.target != "" { // since #35900 the owner's grant is for the computer and runtime its card offered
				continuation["machine"], continuation["launcher"] = tc.target, nil
			}
			raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{continuation}})
			out, err := e.s.toolTaskPlan(ctx, "m1", raw)
			if tc.want == "" { // a bound grant refuses any other target or mode as changed (#35900); without one it is an escalation
				var blocked handoffBlockerError
				escalated := errors.As(err, &blocked) && blocked.code == "permission_escalation"
				if (tc.changed && !errors.Is(err, permconfirm.ErrExecutionPermissionChanged)) || (!tc.changed && !escalated) || len(taskStartMachines(e.f)) != 0 {
					t.Fatalf("expected permission refusal, got %q (%v)", out, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("plan continuation: %v", err)
			}
			plan, err := e.s.loadPlan(ctx, planIDRe.FindString(out))
			if err != nil || plan.Tasks[0].Permission != tc.want || plan.Tasks[0].Readonly != (tc.want == "plan") {
				t.Fatalf("wanted %q, found %+v (%v)", tc.want, plan, err)
			}
			waitFor(t, "replacement agent started", func() bool {
				return len(todoNow(e.s, todo.ID).Agents) == 2 && e.s.taskStarting.Load() == 0
			})
			if machines := taskStartMachines(e.f); len(machines) != 1 || machines[0] != continuation["machine"] {
				t.Fatalf("replacement did not land on the target: %v", machines)
			}
			e.f.mu.Lock()
			defer e.f.mu.Unlock()
			if len(e.f.starts) != 1 || e.f.starts[0]["permission_mode"] != tc.want {
				t.Fatalf("replacement did not start in %q: %+v", tc.want, e.f.starts)
			}
		})
	}
}

func answerCrossMachineDecision(t *testing.T, e *threadEnv, todoID, recommend, choice, writableChoice, researchChoice string) {
	t.Helper()
	if _, _, err := e.s.updateSupervision(t.Context(), todoID, func(supervision *Supervision) bool {
		supervision.Supervisor, supervision.State = "m1", reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	review := ryokanDecision()
	review["todo_id"] = todoID
	review["reason"] = "Which work mode should the continuation use?"
	review["recommend"] = recommend
	review["options"] = []map[string]any{
		{"label": researchChoice, "leads_to": "Keep inspecting the repository"},
		{"label": writableChoice, "leads_to": "Apply the proposed fix", "grants_execute": true},
	}
	raw, _ := json.Marshal(review)
	if _, err := e.s.runTool(t.Context(), "server", "m1", "task_review", raw); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/todos/" + todoID + "/asks/" + askDecisionPrefix + viewRound(t, e.s, todoID, askDecisionPrefix) + "/answer"
	answer := map[string]string{"option": choice}
	if choice == writableChoice { // since #35900 the writable option takes the mode the owner picked for its offered target
		answer["execution_mode"], answer["execution_revision"] = proto.ModeDefault, e.s.executionOffer(t.Context(), todoNow(e.s, todoID)).Revision
	}
	body, _ := json.Marshal(answer)
	req := httptest.NewRequest("POST", path, strings.NewReader(string(body)))
	ownerAppHeaders(req)
	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner card answer: %d %s", rec.Code, rec.Body)
	}
}

func TestContinuationOwnerStepsRemainTyped(t *testing.T) {
	for step, want := range map[string]struct {
		source string
		kind   int
	}{
		ownerStepMoney:        {cardPlanMoney, cardCatMoney},
		ownerStepOutward:      {cardPlanOutward, cardCatOutward},
		ownerStepIrreversible: {cardPlanIrreversible, cardCatIrreversible},
	} {
		t.Run(step, func(t *testing.T) {
			e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
				SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
			})
			e.s.mainPlansWait = false
			raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{{
				"title": "Continue with owner step", "prompt": "Finish the authorized work.",
				"machine": "box", "cwd": "/code/app", "launcher": "profiles-ag", "role": "worker", // Codex cannot take the inherited default
				"continues": todo.ID, "continues_why": "Switch launcher", "user_requested": true, "owner_step": step,
			}}})
			if err != nil {
				t.Fatal(err)
			}
			res, err := e.s.toolTaskPlan(context.Background(), "m1", raw)
			if err != nil || !strings.Contains(res, "nothing has started") || len(taskStartMachines(e.f)) != 0 {
				t.Fatalf("owner step bypassed: %s %v", res, err)
			}
			if pushes := e.f.pushed(); len(pushes) != 1 || pushes[0].CardID != planIDRe.FindString(res) {
				t.Fatalf("owner card not pushed once: %+v", pushes)
			}
			if c := cardsToday(t, e.s)[want.source]; c.Category != want.kind || c.N != 1 {
				t.Fatalf("owner step not typed: %+v", c)
			}
			if c := cardsToday(t, e.s)[cardPlanWaiting]; c.N != 0 {
				t.Fatalf("zero-category push: %+v", c)
			}
		})
	}
}

func TestAuthorizedContinuationHardGates(t *testing.T) {
	for _, code := range []string{"permission_escalation", "unresolved_approval"} {
		t.Run(code, func(t *testing.T) {
			sess := proto.Session{SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle}
			if code == "unresolved_approval" {
				sess.Status, sess.State, sess.PendingInteractions = proto.StatusBlocked, proto.StateNeedsYou, 1
			}
			e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", sess)
			e.s.mainPlansWait = false
			permission := "default"
			if code == "permission_escalation" {
				permission = "bypassPermissions"
			}
			raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{{
				"title": "Continue the task", "prompt": "Continue the remaining work.", "machine": "box", "cwd": "/code/app",
				"launcher": "codex", "role": "worker", "permission": permission,
				"continues": todo.ID, "continues_why": "Switch launcher", "user_requested": true,
			}}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.s.toolTaskPlan(context.Background(), "m1", raw)
			var blocker handoffBlockerError
			if !errors.As(err, &blocker) || blocker.code != code {
				t.Fatalf("expected %s, got %v", code, err)
			}
			if len(taskStartMachines(e.f)) != 0 || len(e.f.stopped) != 0 || len(e.f.pushed()) != 0 || todoCount(e.s) != 1 {
				t.Fatalf("hard gate had side effects: starts=%v pushes=%+v", taskStartMachines(e.f), e.f.pushed())
			}
			if h := e.s.latestTodoContextHandoff(context.Background(), todo.ID); h != nil {
				t.Fatalf("refused plan generated handoff: %+v", h)
			}
		})
	}
}

func TestNonOwnerPlanWaitsDoNotPush(t *testing.T) {
	t.Run("ordinary_conversation_without_start_authority", func(t *testing.T) {
		s, f := newQuietService(t)
		s.mainPlansWait = false
		f.known["side1"] = true
		res, err := s.toolTaskPlan(context.Background(), "side1", planArgs(false))
		if err != nil || !strings.Contains(res, "nothing has started") || len(taskStartMachines(f)) != 0 || len(f.pushed()) != 0 {
			t.Fatalf("ordinary conversation acquired authority or pushed: %s %v %+v", res, err, f.pushed())
		}
		p, err := s.loadPlan(context.Background(), planIDRe.FindString(res))
		if err != nil || p.State != planOpen {
			t.Fatalf("waiting plan was lost: %+v %v", p, err)
		}
	})

	t.Run("request_prerequisites", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		root := requestTestSetup(t, e)
		e.must("PATCH", "/api/v1/todos/"+root.ID, `{"require_accepted_after":true}`)
		first := requestTestPiece(t, e.s, root, "First prerequisite")
		dependent := requestTestPiece(t, e.s, root, "Dependent work", first.ID)
		e.s.mainPlansWait = false
		plan := requestTestPlan(t, e.s, dependent)
		if plan.State != planOpen || plan.Tasks[0].RequestGate != root.ID || len(taskStartMachines(e.f)) != 0 || len(e.f.pushed()) != 0 {
			t.Fatalf("request gate bypassed or pushed: %+v %+v", plan, e.f.pushed())
		}
		if _, err := e.s.startPlan(context.Background(), plan.ID, nil, false); err == nil {
			t.Fatal("automatic start bypassed request gate")
		}
	})

	t.Run("private_track_confirmation", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
		})
		e.s.mainPlansWait = false
		setSettings(t, e.s, func(v *Settings) { v.Leaders = []string{"m1"} })
		e.sessions("server", proto.Session{SessionID: "m1", MachineID: "server", Assistant: true, Space: SpaceHealth, Status: proto.StatusIdle})
		raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"title": "Continue private work", "prompt": "Continue the existing task.", "machine": "box", "cwd": "/code/app",
			"launcher": "profiles-ag", "role": "worker", "continues": todo.ID, "continues_why": "Switch launcher", // Codex cannot take the inherited default
		}}})
		if err != nil {
			t.Fatal(err)
		}
		res, err := e.s.toolTaskPlan(context.Background(), "m1", raw)
		if err != nil || !strings.Contains(res, "nothing has started") || len(taskStartMachines(e.f)) != 0 || len(e.f.pushed()) != 0 {
			t.Fatalf("private boundary bypassed or pushed: %s %v %+v", res, err, e.f.pushed())
		}
		if h := e.s.latestTodoContextHandoff(context.Background(), todo.ID); h != nil {
			t.Fatalf("private content handed off before confirmation: %+v", h)
		}
	})
}
