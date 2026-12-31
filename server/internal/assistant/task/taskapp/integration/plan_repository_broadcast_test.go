package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type planRepoConflictStore struct {
	*dispositionTestStore
	links map[string][]string
}

func (s *planRepoConflictStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	set := repository.TaskSet{TodoID: id}
	for _, url := range s.links[id] {
		set.Repositories = append(set.Repositories, repository.TaskRepository{Links: []repository.TaskLink{{CanonicalURL: url}}})
	}
	return set, nil
}

func (s *planRepoConflictStore) CreateTodoWithRepositories(ctx context.Context, row db.TodoRow, _ repository.CreateBindings) error {
	return s.CreateTodo(ctx, row)
}

func (s *planRepoConflictStore) SetTodoRepositories(_ context.Context, id string, _ repository.SetInput) (repository.TaskSet, error) {
	return s.TodoRepositories(context.Background(), id)
}

func (s *planRepoConflictStore) SetTodoRepositoryLinks(_ context.Context, id, _ string, _ repository.LinksInput) (repository.TaskSet, error) {
	return s.TodoRepositories(context.Background(), id)
}

func TestRepositoryConflictBroadcastUsesStoredPlan(t *testing.T) {
	const link = "https://github.com/example/project/issues/42"
	st := &planRepoConflictStore{dispositionTestStore: newDispositionTestStore(), links: map[string][]string{}}
	now := time.Now().UTC()
	if err := st.CreateTodo(t.Context(), db.TodoRow{
		ID: "todo_repo_conflict", Title: "Existing unrelated work", Origin: "conv1", ItemType: db.ItemTypeTask,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	s, h := newReadonlyFollowupServiceStore(t, st)
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Follow up issue 42", "goal": "Investigate the linked issue", "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none", "permission": "bypassPermissions",
		"readonly": false, "owner_step": "irreversible", "why": "Check the issue",
		"prompt": "Investigate " + link, "done_when": []string{"Issue findings reported"},
	}}})
	if err != nil {
		t.Fatalf("task_plan: %v (%s)", err, out)
	}
	planID := cleanupPlanID.FindString(out)
	if planID == "" {
		t.Fatalf("no plan id in %s", out)
	}

	// The link appears after planning so the conflict is found by Start's late repository check.
	st.links["todo_repo_conflict"] = []string{link}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, taskPlansPath+planID, nil)
	if code != http.StatusOK {
		t.Fatalf("GET stored plan = %d %s", code, body)
	}
	var stored struct{ Plan assistant.TaskPlan }
	if err := json.Unmarshal(body, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Plan.Tasks) != 1 || stored.Plan.Tasks[0].Title != "Follow up issue 42" {
		t.Fatalf("unexpected stored plan before Start: %+v", stored.Plan.Tasks)
	}

	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-preview", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("permission preview = %d %s", code, body)
	}
	var review assistantwire.PlanPermissionReview
	if err := json.Unmarshal(body, &review); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	broadcastBeforeStart := len(h.broadcasts)
	h.mu.Unlock()
	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-start", map[string]any{
		"permissions": review.Permissions,
	})
	if code != http.StatusConflict {
		t.Fatalf("Start = %d %s, want 409 repository conflict", code, body)
	}
	var conflict struct{ Plan *assistant.TaskPlan }
	if err := json.Unmarshal(body, &conflict); err != nil || conflict.Plan == nil || len(conflict.Plan.Tasks) != 1 {
		t.Fatalf("decode conflict: %v %s", err, body)
	}
	if conflict.Plan.Tasks[0].PermissionConfirmation == nil {
		t.Fatalf("409 response did not retain the request attempt: %+v", conflict.Plan.Tasks[0])
	}

	broadcast := assertPlanBroadcastOverlaps(t, h, planID, 1, broadcastBeforeStart)
	assertPlanBroadcastMatchesStored(t, broadcast, &stored.Plan)
}
