package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var staleTodoIDPattern = regexp.MustCompile(`todo_[0-9a-f]+`)

type continuationFailureStore struct {
	*repositorystore.Store
	failSave bool
}

func (s *continuationFailureStore) UpdateTaskPlan(ctx context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	if s.failSave && from == "started" && to == "started" {
		return false, errors.New("injected plan save failure")
	}
	return s.Store.UpdateTaskPlan(ctx, id, from, to, tasks, at)
}

func (*continuationFailureStore) LinkTodoAgentForPlanTask(context.Context, string, string, string, string, string, string, string, string, string, bool, time.Time, string, int, string, ...*db.TodoRun) ([]string, error) {
	return nil, errors.New("injected replacement link failure")
}

type continuationReleaseFailureStore struct{ *repositorystore.Store }

func (*continuationReleaseFailureStore) ReleaseTodoAgent(context.Context, string, string, string, time.Time) error {
	return errors.New("injected predecessor release failure")
}

func TestPlannedContinuationKeepsStoredPredecessorOnWriteFailure(t *testing.T) {
	for _, tc := range []struct {
		name, status  string
		starts, links int
	}{
		{"plan save", "rejected", 0, 1},
		{"replacement link", "unknown", 1, 1},
		{"predecessor release", "unknown", 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, store := openTerminalTestDB(t)
			var fault assistant.Store = &continuationFailureStore{store, tc.name == "plan save"}
			if tc.name == "predecessor release" {
				fault = &continuationReleaseFailureStore{store}
			}
			s, h := newReadonlyFollowupServiceStore(t, fault)
			id := createStaleContinuationTarget(t, s, "Verify the previous investigation")
			plan := createStaleContinuationPlan(t, s, id)
			h.setSessions("box", proto.Session{MachineID: "box", SessionID: "agent01", Status: proto.StatusWorking})
			requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/todos/"+id+"/agents/box/agent01", "")
			code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+plan+"/start", map[string]any{})
			waitWorkspaceCond(t, "handoff write failure", func() bool {
				history, err := database.ListTodoContextHandoffs(t.Context(), id)
				return err == nil && len(history) == 1 && history[0].DeliveryStatus == tc.status &&
					strings.Contains(history[0].DeliveryError, "injected "+tc.name+" failure")
			})
			if got := h.cleanupStarts(); got != tc.starts {
				t.Fatalf("starts = %d, want %d (start response %d %s)", got, tc.starts, code, body)
			}
			links, err := database.ListAllTodoAgents(t.Context())
			if err != nil || len(links) != tc.links {
				t.Fatalf("links after %s failure = %+v, %v", tc.name, links, err)
			}
			found := false
			for _, link := range links {
				if link.TodoID != id || link.ReleasedAt != nil || link.DismissedAt != nil {
					t.Fatalf("inactive or misplaced link after %s failure: %+v", tc.name, link)
				}
				found = found || link.SessionID == "agent01"
			}
			if !found {
				t.Fatalf("missing predecessor after %s failure: %+v", tc.name, links)
			}
		})
	}
}

func createStaleContinuationTarget(t *testing.T, s *assistant.Service, title string) string {
	t.Helper()
	out, err := runToolJSON(t, s, "conv1", "task_create", map[string]any{"title": title, "notes": "Existing task notes"})
	if err != nil {
		t.Fatalf("create target task: %v (%s)", err, out)
	}
	todoID := staleTodoIDPattern.FindString(out)
	if todoID == "" {
		t.Fatalf("target todo id missing from %q", out)
	}
	return todoID
}

func staleContinuationTodo(t *testing.T, s *assistant.Service, id string) assistant.Todo {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("list todos: %d %s", code, body)
	}
	var resp struct {
		Todos []assistant.Todo `json:"todos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todos: %v (%s)", err, body)
	}
	for _, todo := range resp.Todos {
		if todo.ID == id {
			return todo
		}
	}
	t.Fatalf("todo %s not found", id)
	return assistant.Todo{}
}

func staleContinuationPlan(t *testing.T, s *assistant.Service, id string) assistant.TaskPlan {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, taskPlansPath+id, nil)
	if code != http.StatusOK {
		t.Fatalf("get plan %s: %d %s", id, code, body)
	}
	var resp struct {
		Plan assistant.TaskPlan `json:"plan"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode plan: %v (%s)", err, body)
	}
	return resp.Plan
}

func createStaleContinuationPlan(t *testing.T, s *assistant.Service, todoID string) string {
	t.Helper()
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":         "Verify the previous investigation",
		"prompt":        "Check the findings and report anything that changed.",
		"goal":          "Verify the previous investigation",
		"done_when":     []string{"Verification result reported"},
		"role":          "worker",
		"machine":       "box",
		"cwd":           "/code/app",
		"workspace":     "none",
		"readonly":      true,
		"permission":    "plan",
		"continues":     todoID,
		"continues_why": "Follow-up verification of the same task",
		"owner_step":    "outward",
		"why":           "The previous investigation produced findings to verify",
	}}})
	if err != nil {
		t.Fatalf("create continuation plan: %v (%s)", err, out)
	}
	planID := cleanupPlanID.FindString(out)
	if planID == "" {
		t.Fatalf("continuation plan id missing from %q", out)
	}
	plan := staleContinuationPlan(t, s, planID)
	if plan.State != "open" || len(plan.Tasks) != 1 || plan.Tasks[0].Continues != todoID {
		t.Fatalf("continuation plan = %+v", plan)
	}
	return planID
}

func closeStaleContinuationTodo(t *testing.T, s *assistant.Service, todoID string) assistant.Todo {
	t.Helper()
	requireCleanupHTTP(t, s, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true})
	closed := staleContinuationTodo(t, s, todoID)
	if closed.DoneAt == nil {
		t.Fatalf("todo %s was not closed: %+v", todoID, closed)
	}
	return closed
}

func assertPlanCreatedBeforeClose(t *testing.T, plan assistant.TaskPlan, closed assistant.Todo) {
	t.Helper()
	if !closed.DoneAt.After(plan.CreatedAt) {
		t.Fatalf("fixture close %v is not after plan creation %v", *closed.DoneAt, plan.CreatedAt)
	}
}

func assertContinuationReopenedAndStarted(t *testing.T, s *assistant.Service, h *readonlyFollowupHub, planID, todoID string, startsBefore int) {
	t.Helper()
	var plan assistant.TaskPlan
	waitWorkspaceCond(t, "continuation Agent start or task error", func() bool {
		plan = staleContinuationPlan(t, s, planID)
		return h.cleanupStarts() > startsBefore || len(plan.Tasks) == 1 && plan.Tasks[0].Error != ""
	})
	if h.cleanupStarts() <= startsBefore {
		todo := staleContinuationTodo(t, s, todoID)
		t.Fatalf("continuation did not start: plan task=%+v todo=%+v", plan.Tasks[0], todo)
	}
	waitWorkspaceCond(t, "closed todo to reopen", func() bool {
		todo := staleContinuationTodo(t, s, todoID)
		return todo.DoneAt == nil && todo.ReopenedAt != nil
	})
}

func TestStaleContinuationStartBlocksClosedTarget(t *testing.T) {
	s, h := newReadonlyFollowupService(t)
	todoID := createStaleContinuationTarget(t, s, "Stale continuation target")
	planID := createStaleContinuationPlan(t, s, todoID)
	plan := staleContinuationPlan(t, s, planID)
	closed := closeStaleContinuationTodo(t, s, todoID)
	assertPlanCreatedBeforeClose(t, plan, closed)
	startsBefore := h.cleanupStarts()

	code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{})
	if code != http.StatusConflict {
		t.Fatalf("Start = %d, want 409; body=%s", code, body)
	}
	var resp struct {
		Code      string                          `json:"code"`
		Conflicts []assistantwire.PlanTaskOverlap `json:"conflicts"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode overlap response: %v (%s)", err, body)
	}
	if resp.Code != "plan_overlap" || len(resp.Conflicts) != 1 {
		t.Fatalf("response = %+v, want one plan_overlap conflict; body=%s", resp, body)
	}
	ov := resp.Conflicts[0]
	if ov.TaskIndex != 0 || ov.Certainty != assistantwire.PlanOverlapCertaintySuspected ||
		ov.TodoID.String() != todoID || ov.TodoState != assistantwire.PlanOverlapTodoStateDone {
		t.Fatalf("conflict = %+v", ov)
	}
	after := staleContinuationTodo(t, s, todoID)
	if after.DoneAt == nil || !after.DoneAt.Equal(*closed.DoneAt) || after.ReopenedAt != nil {
		t.Fatalf("closed todo changed: before=%+v after=%+v", closed, after)
	}
	if got := h.cleanupStarts(); got != startsBefore {
		t.Fatalf("blocked Start launched an Agent: starts %d -> %d", startsBefore, got)
	}
	if cur := staleContinuationPlan(t, s, planID); cur.State != "open" {
		t.Fatalf("plan state = %q, want open", cur.State)
	}
}

func TestStaleContinuationOwnerOverrideReopensAndStarts(t *testing.T) {
	s, h := newReadonlyFollowupService(t)
	todoID := createStaleContinuationTarget(t, s, "Owner override continuation target")
	planID := createStaleContinuationPlan(t, s, todoID)
	plan := staleContinuationPlan(t, s, planID)
	closed := closeStaleContinuationTodo(t, s, todoID)
	assertPlanCreatedBeforeClose(t, plan, closed)
	startsBefore := h.cleanupStarts()

	code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start",
		map[string]any{"allow_overlap_indices": []int{0}})
	if code != http.StatusOK {
		t.Fatalf("owner-confirmed Start = %d, want 200; body=%s", code, body)
	}
	assertContinuationReopenedAndStarted(t, s, h, planID, todoID, startsBefore)
}

func TestContinuationPlanCreatedAfterCloseStartsWithoutOverride(t *testing.T) {
	s, h := newReadonlyFollowupService(t)
	todoID := createStaleContinuationTarget(t, s, "Already closed continuation target")
	closed := closeStaleContinuationTodo(t, s, todoID)
	planID := createStaleContinuationPlan(t, s, todoID)
	plan := staleContinuationPlan(t, s, planID)
	if !plan.CreatedAt.After(*closed.DoneAt) {
		t.Fatalf("fixture plan creation %v is not after close %v", plan.CreatedAt, *closed.DoneAt)
	}
	startsBefore := h.cleanupStarts()

	code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("Start = %d, want 200; body=%s", code, body)
	}
	assertContinuationReopenedAndStarted(t, s, h, planID, todoID, startsBefore)
}

func TestStaleContinuationCancelledTargetIsBlocked(t *testing.T) {
	s, h := newReadonlyFollowupService(t)
	todoID := createStaleContinuationTarget(t, s, "Cancelled continuation target")
	planID := createStaleContinuationPlan(t, s, todoID)
	plan := staleContinuationPlan(t, s, planID)
	if _, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "cancelled", "note": "No longer needed",
	}); err != nil {
		t.Fatalf("cancel target: %v", err)
	}
	closed := staleContinuationTodo(t, s, todoID)
	if closed.DoneAt == nil || !closed.Cancelled() {
		t.Fatalf("target was not cancelled: %+v", closed)
	}
	assertPlanCreatedBeforeClose(t, plan, closed)
	startsBefore := h.cleanupStarts()

	code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{})
	if code != http.StatusConflict || !strings.Contains(string(body), "plan_overlap") {
		t.Fatalf("Start = %d %s, want 409 plan_overlap", code, body)
	}
	after := staleContinuationTodo(t, s, todoID)
	if after.DoneAt == nil || !after.DoneAt.Equal(*closed.DoneAt) || after.ReopenedAt != nil {
		t.Fatalf("cancelled todo changed: before=%+v after=%+v", closed, after)
	}
	if got := h.cleanupStarts(); got != startsBefore {
		t.Fatalf("blocked Start launched an Agent: starts %d -> %d", startsBefore, got)
	}
}

func TestStaleContinuationRecheckRejectsCloseDuringStop(t *testing.T) {
	_, store := openTerminalTestDB(t)
	s, h := newReadonlyFollowupServiceStore(t, store)
	todoID := createStaleContinuationTarget(t, s, "Race continuation target")
	planID := createStaleContinuationPlan(t, s, todoID)
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/agent01", "")
	h.setSessions("box", proto.Session{
		SessionID: "agent01", MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking,
	})
	closedDuringStop := make(chan struct{})
	var closeCode int
	var closeBody []byte
	h.beforeStop = func() {
		closeCode, closeBody = resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true})
		close(closedDuringStop)
	}
	startsBefore := h.cleanupStarts()

	code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("Start = %d, want admission before the race; body=%s", code, body)
	}
	var plan assistant.TaskPlan
	waitWorkspaceCond(t, "takeover result", func() bool {
		plan = staleContinuationPlan(t, s, planID)
		return len(plan.Tasks) == 1 && plan.Tasks[0].Error != ""
	})
	if !strings.Contains(plan.Tasks[0].Error, "it is already done") {
		t.Fatalf("takeover error = %q, want closed-for-good refusal", plan.Tasks[0].Error)
	}
	<-closedDuringStop
	if closeCode != http.StatusOK {
		t.Fatalf("close during stop = %d %s", closeCode, closeBody)
	}
	after := staleContinuationTodo(t, s, todoID)
	if after.DoneAt == nil || after.ReopenedAt != nil {
		t.Fatalf("late close was reopened: %+v", after)
	}
	if got := h.cleanupStarts(); got != startsBefore {
		t.Fatalf("rejected takeover started an Agent: starts %d -> %d", startsBefore, got)
	}
}

func TestStaleContinuationFailedStartRemainsRetryable(t *testing.T) {
	_, store := openTerminalTestDB(t)
	ctx := t.Context()
	now := time.Now().UTC()
	planAt, doneAt := now.Add(-2*time.Hour), now.Add(-time.Hour)
	const planID, todoID = "plan_failed_continuation", "todo_failed_continuation"
	raw, err := json.Marshal([]assistant.PlanTask{{
		Title: "Retry the failed continuation", Prompt: "Retry the launch and verify the result.", Role: "worker",
		Machine: "box", Cwd: "/code/app", Readonly: true, Permission: "plan",
		Continues: todoID, ReuseTodo: todoID, ContinuesWhy: "Retry the failed launch",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: planID, Conversation: "conv1", State: "open", Tasks: raw, CreatedAt: planAt, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: todoID, Title: "Failed continuation target", Notes: "The first launch failed", Origin: "conv1",
		DoneAt: &doneAt, StartError: "synthetic launch failure", CreatedAt: planAt, UpdatedAt: doneAt,
	}); err != nil {
		t.Fatal(err)
	}
	s, h := newReadonlyFollowupServiceStore(t, store)

	code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("retry Start = %d, want 200; body=%s", code, body)
	}
	waitWorkspaceCond(t, "failed-start continuation to launch", func() bool { return h.cleanupStarts() > 0 })
	waitWorkspaceCond(t, "failed start to clear", func() bool {
		todo := staleContinuationTodo(t, s, todoID)
		return todo.DoneAt == nil && todo.StartError == "" && todo.ReopenedAt != nil
	})
}
