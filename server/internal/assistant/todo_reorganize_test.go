//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func reorganizeRequest(s *Service, role, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/reorganize", strings.NewReader(body))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func mustReorgOK(t *testing.T, s *Service, body, label string) todoReorganizeResponse {
	t.Helper()
	w := reorganizeRequest(s, "full", body)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: got %d, want 200: %s", label, w.Code, w.Body.String())
	}
	var resp todoReorganizeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%s decode: %v", label, err)
	}
	return resp
}

func mustCreateReorgTodo(t *testing.T, s *Service, title, notes, origin, plan, sup string, criteria []string) Todo {
	t.Helper()
	ctx := context.Background()
	td, err := s.createTodo(ctx, title, notes, origin, plan)
	requireSupervisionOK(t, err)
	if sup != "" {
		requireSupervisionOK(t, s.superviseTodo(ctx, td.ID, sup, criteria, 0))
	}
	return td
}

func TestTodoReorganizeAllStatesAndValidation(t *testing.T) {
	ctx := context.Background()
	s, f := transferEnv(t)
	goal := mustCreateReorgTodo(t, s, "Parent goal", "", "", "", "", nil)
	personal := mustCreateReorgTodo(t, s, "Personal reminder", "buy coffee", "", "", "", nil)
	unstarted := mustCreateReorgTodo(t, s, "Unstarted task", "", "lead0001", "plan_u1", "lead0001", []string{"ready"})
	running := mustCreateReorgTodo(t, s, "Running supervised task", "", "lead0001", "plan_r1", "", nil)
	requireSupervisionOK(t, s.linkTodoAgent(ctx, running.ID, "box", "leadw001", "Lead Worker", "/repo", "claude"))
	requireSupervisionOK(t, s.superviseTodo(ctx, running.ID, "lead0001", []string{"tests pass"}, 0))
	completed := mustCreateReorgTodo(t, s, "Completed task", "", "lead0001", "plan_c1", "lead0001", []string{"shipped"})
	requireSupervisionOK(t, supervisionEditError(s.editTodo(ctx, completed.ID, todoDoneEdit(true))))

	for _, role := range []string{"read", "watch", "answer"} {
		if w := reorganizeRequest(s, role, fmt.Sprintf(`{"ids":[%q],"direction_id":"lead0001"}`, personal.ID)); w.Code != http.StatusForbidden {
			t.Fatalf("role %q: got %d, want 403: %s", role, w.Code, w.Body.String())
		}
	}
	tooMany := make([]string, maxReorganizeIDs+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("todo_%03d", i)
	}
	rawTooMany, _ := json.Marshal(map[string]any{"ids": tooMany, "direction_id": "lead0001"})
	for _, tc := range []struct {
		name, body string
		code       int
	}{
		{"empty_ids", `{"ids":[],"direction_id":"lead0001"}`, http.StatusBadRequest},
		{"blank_ids", `{"ids":["  ",""],"direction_id":"lead0001"}`, http.StatusBadRequest},
		{"too_many_ids", string(rawTooMany), http.StatusBadRequest},
		{"no_fields", fmt.Sprintf(`{"ids":[%q]}`, personal.ID), http.StatusBadRequest},
		{"missing_part_of", fmt.Sprintf(`{"ids":[%q],"part_of":"todo_nonexistent"}`, personal.ID), http.StatusBadRequest},
		{"missing_id", fmt.Sprintf(`{"ids":[%q,"todo_missing"],"direction_id":"lead0001"}`, personal.ID), http.StatusNotFound},
		{"self_loop", fmt.Sprintf(`{"ids":[%q],"part_of":%q}`, goal.ID, goal.ID), http.StatusBadRequest},
	} {
		if w := reorganizeRequest(s, "full", tc.body); w.Code != tc.code {
			t.Fatalf("%s: got %d, want %d: %s", tc.name, w.Code, tc.code, w.Body.String())
		}
	}
	if got, _ := s.todoNow(personal.ID); got.DirectionID != "" {
		t.Fatalf("partial write leaked on 404: direction_id=%q", got.DirectionID)
	}

	sentBefore := f.sent()
	body, _ := json.Marshal(map[string]any{"ids": []string{personal.ID, unstarted.ID, running.ID, completed.ID, running.ID}, "part_of": goal.ID, "direction_id": "lead0002"})
	resp := mustReorgOK(t, s, string(body), "batch reorganize")
	if len(resp.Updated) != 4 || len(resp.TransferredIDs) != 0 {
		t.Fatalf("batch response: updated=%d transferred=%v", len(resp.Updated), resp.TransferredIDs)
	}
	for _, id := range []string{personal.ID, unstarted.ID, running.ID, completed.ID} {
		if got, ok := s.todoNow(id); !ok || got.PartOf != goal.ID || got.DirectionID != "lead0002" {
			t.Fatalf("todo %s: ok=%v part_of=%q direction_id=%q", id, ok, got.PartOf, got.DirectionID)
		}
	}
	gotRunning, _ := s.todoNow(running.ID)
	if gotRunning.Origin != "lead0001" || gotRunning.Supervision == nil || gotRunning.Supervision.Supervisor != "lead0001" ||
		len(gotRunning.Agents) != 1 || gotRunning.Agents[0].SessionID != "leadw001" || gotRunning.Agents[0].ReleasedAt != nil {
		t.Fatalf("running task mutated: %+v", gotRunning)
	}
	s.todos.mu.RLock()
	activeTodo := s.todos.activeBySession[[2]string{"box", "leadw001"}]
	s.todos.mu.RUnlock()
	if activeTodo != running.ID || f.sent() != sentBefore {
		t.Fatalf("activeTodo=%q sent=%d->%d", activeTodo, sentBefore, f.sent())
	}
	if gotCompleted, _ := s.todoNow(completed.ID); gotCompleted.DoneAt == nil || gotCompleted.Supervision == nil || gotCompleted.Supervision.Supervisor != "lead0001" {
		t.Fatalf("completed task mutated: %+v", gotCompleted)
	}
	leaf := mustCreateReorgTodo(t, s, "Leaf item", "", "", "", "", nil)
	mustReorgOK(t, s, fmt.Sprintf(`{"ids":[%q],"part_of":%q}`, leaf.ID, personal.ID), "attach leaf")
	if w := reorganizeRequest(s, "full", fmt.Sprintf(`{"ids":[%q],"part_of":%q}`, goal.ID, personal.ID)); w.Code != http.StatusBadRequest {
		t.Fatalf("2-hop cycle: got %d, want 400: %s", w.Code, w.Body.String())
	}
	if w := reorganizeRequest(s, "full", fmt.Sprintf(`{"ids":[%q],"part_of":%q}`, goal.ID, leaf.ID)); w.Code != http.StatusBadRequest {
		t.Fatalf("3-hop cycle: got %d, want 400: %s", w.Code, w.Body.String())
	}
	mustReorgOK(t, s, fmt.Sprintf(`{"ids":[%q],"part_of":"","direction_id":""}`, personal.ID), "detach personal")
	if got, _ := s.todoNow(personal.ID); got.PartOf != "" || got.DirectionID != "" {
		t.Fatalf("detached personal: part_of=%q direction_id=%q", got.PartOf, got.DirectionID)
	}
}

func TestTodoReorganizeIncludeChildrenSubtreeAndTransferSupervision(t *testing.T) {
	ctx := context.Background()
	s, f := transferEnv(t)
	root := mustCreateReorgTodo(t, s, "Initiative root", "", "lead0001", "plan_root", "lead0001", []string{"root done"})
	childRunning := mustCreateReorgTodo(t, s, "Child running task", "", "lead0001", "plan_child", "", nil)
	requireSupervisionOK(t, s.linkTodoAgent(ctx, childRunning.ID, "box", "leadw001", "Lead Worker", "/repo", "claude"))
	requireSupervisionOK(t, s.superviseTodo(ctx, childRunning.ID, "lead0001", []string{"child done"}, 0))
	grandPersonal := mustCreateReorgTodo(t, s, "Grandchild personal", "", "", "", "", nil)
	childCompleted := mustCreateReorgTodo(t, s, "Child completed task", "", "lead0001", "plan_done", "lead0001", []string{"shipped"})
	requireSupervisionOK(t, supervisionEditError(s.editTodo(ctx, childCompleted.ID, todoDoneEdit(true))))
	mustReorgOK(t, s, fmt.Sprintf(`{"ids":[%q,%q],"part_of":%q}`, childRunning.ID, childCompleted.ID, root.ID), "attach children")
	mustReorgOK(t, s, fmt.Sprintf(`{"ids":[%q],"part_of":%q}`, grandPersonal.ID, childRunning.ID), "attach grandchild")

	mustReorgOK(t, s, fmt.Sprintf(`{"ids":[%q],"direction_id":"lead0001"}`, root.ID), "root only")
	if got, _ := s.todoNow(root.ID); got.DirectionID != "lead0001" {
		t.Fatalf("root direction_id=%q", got.DirectionID)
	}
	if got, _ := s.todoNow(childRunning.ID); got.DirectionID != childRunning.DirectionID {
		t.Fatalf("child direction changed with include_children=false, got %q", got.DirectionID)
	}
	w := reorganizeRequest(s, "full", fmt.Sprintf(`{"ids":[%q],"direction_id":"dir_non_leader","include_children":true,"transfer_supervision":true}`, root.ID))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "is not a current direction") {
		t.Fatalf("non-leader subtree: %d %s", w.Code, w.Body.String())
	}
	if got, _ := s.todoNow(root.ID); got.DirectionID != "lead0001" || got.Supervision == nil || got.Supervision.Supervisor != "lead0001" {
		t.Fatalf("refused reorganize changed root: dir=%q sup=%+v", got.DirectionID, got.Supervision)
	}
	for _, td := range []Todo{childRunning, grandPersonal, childCompleted} {
		if got, _ := s.todoNow(td.ID); got.DirectionID != td.DirectionID {
			t.Fatalf("refused reorganize wrote todo %s direction_id=%q", td.ID, got.DirectionID)
		}
	}

	sentBefore := f.sent()
	transferResp := mustReorgOK(t, s, fmt.Sprintf(`{"ids":[%q],"direction_id":"lead0002","include_children":true,"transfer_supervision":true}`, root.ID), "active leader transfer")
	wantTransferred, gotTransferred := []string{root.ID, childRunning.ID}, slices.Clone(transferResp.TransferredIDs)
	slices.Sort(wantTransferred)
	slices.Sort(gotTransferred)
	if len(transferResp.Updated) != 4 || !slices.Equal(gotTransferred, wantTransferred) {
		t.Fatalf("transfer response: updated=%d transferred=%v want %v", len(transferResp.Updated), gotTransferred, wantTransferred)
	}
	for _, id := range []string{root.ID, childRunning.ID} {
		if got, _ := s.todoNow(id); got.DirectionID != "lead0002" || got.Supervision == nil || got.Supervision.Supervisor != "lead0002" || got.Supervision.SupervisorSource != "explicit" {
			t.Fatalf("todo %s not transferred: dir=%q sup=%+v", id, got.DirectionID, got.Supervision)
		}
	}
	if got, _ := s.todoNow(grandPersonal.ID); got.DirectionID != "lead0002" || got.Supervision != nil {
		t.Fatalf("personal grandchild unexpected: dir=%q sup=%+v", got.DirectionID, got.Supervision)
	}
	if got, _ := s.todoNow(childCompleted.ID); got.DirectionID != "lead0002" || got.DoneAt == nil || got.Supervision == nil || got.Supervision.Supervisor != "lead0001" {
		t.Fatalf("completed child unexpected: dir=%q done=%v sup=%+v", got.DirectionID, got.DoneAt, got.Supervision)
	}
	if gotChild, _ := s.todoNow(childRunning.ID); gotChild.Origin != "lead0001" || len(gotChild.Agents) != 1 || gotChild.Agents[0].SessionID != "leadw001" || gotChild.Agents[0].ReleasedAt != nil || f.sent() != sentBefore {
		t.Fatalf("childRunning mutated or messaged: %+v sent=%d->%d", gotChild, sentBefore, f.sent())
	}
	clearResp := mustReorgOK(t, s, fmt.Sprintf(`{"ids":[%q],"direction_id":"","include_children":true,"transfer_supervision":true}`, root.ID), "clear direction_id subtree")
	failSupervisionIf(t, len(clearResp.TransferredIDs) != 0, "clearing direction_id transferred supervision: %v", clearResp.TransferredIDs)
	for _, id := range []string{root.ID, childRunning.ID, grandPersonal.ID, childCompleted.ID} {
		if got, _ := s.todoNow(id); got.DirectionID != "" {
			t.Fatalf("todo %s direction_id=%q, want empty", id, got.DirectionID)
		}
	}
}

func TestTodoReorganizePreservesAgentAndSupervisor(t *testing.T) {
	s, _, _ := briefService(t, "Reorganize a task without disrupting its Agent")
	ctx := context.Background()
	parent := mustCreateReorgTodo(t, s, "Parent initiative", "", "", "", "", nil)
	child := mustCreateReorgTodo(t, s, "Child task", "", "conv1", "plan_1", "", nil)
	requireSupervisionOK(t, s.linkTodoAgent(ctx, child.ID, "box", "sess_live", "Worker", "/tmp", "claude"))
	requireSupervisionOK(t, s.superviseTodo(ctx, child.ID, "conv1", []string{"verified"}, 0))
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"dir_alpha"} })
	mustReorgOK(t, s, fmt.Sprintf(`{"ids":[%q],"part_of":%q,"direction_id":"dir_alpha"}`, child.ID, parent.ID), "reorganize")
	if got, ok := s.todoNow(child.ID); !ok || got.PartOf != parent.ID || got.DirectionID != "dir_alpha" || got.Origin != "conv1" ||
		got.Supervision == nil || got.Supervision.Supervisor != "conv1" || len(got.Agents) != 1 || got.Agents[0].SessionID != "sess_live" || got.Agents[0].ReleasedAt != nil {
		t.Fatalf("child state lost after reorganization: ok=%v %+v", ok, got)
	}
}
