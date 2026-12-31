package integration_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParallelReadonlyPlanPreviewConflictBroadcastAndOwnerOverride(t *testing.T) {
	s, h := newReadonlyFollowupService(t)
	startsBeforeAudit := h.cleanupStarts()
	auditID, auditSession := startReadonlyAudit(t, s, h, "Inspect queue behavior", false)
	h.resumeFakeHub.mu.Lock()
	for i := range h.resumeFakeHub.sessions["box"] {
		if h.resumeFakeHub.sessions["box"][i].SessionID == auditSession {
			h.resumeFakeHub.sessions["box"][i].Status = proto.StatusWorking
			h.resumeFakeHub.sessions["box"][i].State = proto.StateWorking
		}
	}
	h.resumeFakeHub.mu.Unlock()

	code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos", map[string]any{"title": "Queue delivery"})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("create shared parent = %d %s", code, body)
	}
	var parent struct {
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(body, &parent); err != nil || parent.Todo.ID == "" {
		t.Fatalf("decode shared parent: %v %s", err, body)
	}

	h.setConvItems("conv1", proto.Item{ID: "msg-reference", Role: "user", Kind: proto.KindText,
		Text: "Proceed separately from " + auditID, TS: time.Now().UTC()})

	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{
		parallelWritablePlanTask("Apply queue migration", auditID, parent.Todo.ID),
		parallelWritablePlanTask("Verify queue migration", auditID, parent.Todo.ID),
	}})
	if err != nil {
		t.Fatalf("task_plan: %v (%s)", err, out)
	}
	planID := cleanupPlanID.FindString(out)
	if planID == "" {
		t.Fatalf("no plan id in %s", out)
	}

	code, body = resumeHTTPJSON(t, s, http.MethodGet, taskPlansPath+planID, nil)
	if code != http.StatusOK {
		t.Fatalf("get plan = %d %s", code, body)
	}
	var card struct {
		Plan assistant.TaskPlan `json:"plan"`
	}
	if err := json.Unmarshal(body, &card); err != nil {
		t.Fatal(err)
	}
	if card.Plan.Start == nil || len(card.Plan.Start.Overlaps) != 2 {
		t.Fatalf("initial card overlaps = %+v, want 2", card.Plan.Start)
	}
	storedBeforeFailedStart := card.Plan
	for i, ov := range card.Plan.Start.Overlaps {
		if ov.TaskIndex != i || ov.Certainty != assistantwire.PlanOverlapCertaintySuspected || ov.TodoID.String() != auditID {
			t.Fatalf("overlap %d = %+v, want suspected for task %d and %s", i, ov, i, auditID)
		}
	}

	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-preview", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("baseline permission-preview = %d %s", code, body)
	}
	var baselineReview assistantwire.PlanPermissionReview
	if err := json.Unmarshal(body, &baselineReview); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	broadcastBeforeStart := len(h.broadcasts)
	h.mu.Unlock()
	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-start",
		map[string]any{"permissions": baselineReview.Permissions})
	if code != http.StatusConflict || !strings.Contains(string(body), "plan_overlap") {
		t.Fatalf("plain permission-start = %d %s, want 409 plan_overlap", code, body)
	}
	var conflict struct {
		Conflicts []assistantwire.PlanTaskOverlap `json:"conflicts"`
		Plan      *assistant.TaskPlan             `json:"plan"`
	}
	if err := json.Unmarshal(body, &conflict); err != nil {
		t.Fatal(err)
	}
	if len(conflict.Conflicts) != 2 || conflict.Plan == nil || conflict.Plan.Start == nil || len(conflict.Plan.Start.Overlaps) != 2 {
		t.Fatalf("409 body lost conflicts/plan: %s", body)
	}
	broadcast := assertPlanBroadcastOverlaps(t, h, planID, 2, broadcastBeforeStart)
	assertPlanBroadcastMatchesStored(t, broadcast, &storedBeforeFailedStart)

	previewBody := map[string]any{"allow_overlap_indices": []int{0, 1}, "skip_indices": []int{}}
	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-preview", previewBody)
	if code != http.StatusOK {
		t.Fatalf("owner-override preview = %d %s", code, body)
	}
	var review assistantwire.PlanPermissionReview
	if err := json.Unmarshal(body, &review); err != nil {
		t.Fatal(err)
	}
	if review.ReadyCount != 2 || len(review.Permissions) != 2 {
		t.Fatalf("override preview = %+v, want two ready tasks", review)
	}
	startBody := map[string]any{"allow_overlap_indices": []int{0, 1}, "permissions": review.Permissions}
	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-start", startBody)
	if code != http.StatusOK {
		t.Fatalf("owner-override permission-start = %d %s", code, body)
	}
	waitWorkspaceCond(t, "both parallel writable tasks to start", func() bool {
		return h.cleanupStarts() == startsBeforeAudit+3
	})
}

func parallelWritablePlanTask(title, auditID, parentID string) map[string]any {
	return map[string]any{
		"title": title, "goal": title + " with verified results", "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none",
		"permission": "bypassPermissions", "readonly": false, "owner_step": "irreversible",
		"why":           "The shared queue parent keeps the two implementation checks together",
		"prompt":        inventoryCleanupPrompt + " " + title,
		"done_when":     []string{title + " completed and verified"},
		"out_of_bounds": []string{"Leave unrelated queue data untouched"},
		"part_of":       parentID,
		"distinct_from": []map[string]string{{"todo_id": auditID, "reason": "Separate writable implementation from the read-only investigation"}},
	}
}

func assertPlanBroadcastOverlaps(t *testing.T, h *readonlyFollowupHub, planID string, want, since int) *assistant.TaskPlan {
	t.Helper()
	h.mu.Lock()
	broadcasts := append([]assistant.Broadcast(nil), h.broadcasts...)
	h.mu.Unlock()
	if since > len(broadcasts) {
		t.Fatalf("broadcast cursor %d is beyond %d messages", since, len(broadcasts))
	}
	for _, b := range broadcasts[since:] {
		var event assistantwire.TaskPlanEvent[*assistant.TaskPlan]
		if json.Unmarshal(b.Message, &event) != nil || event.Type != assistantwire.TaskPlanChanged || event.Plan == nil || event.Plan.ID != planID {
			continue
		}
		if event.Plan.Start != nil && len(event.Plan.Start.Overlaps) == want {
			return event.Plan
		}
	}
	t.Fatalf("no new task_plan broadcast for %s carried %d overlaps (%d new broadcasts, %d total)", planID, want, len(broadcasts)-since, len(broadcasts))
	return nil
}

func assertPlanBroadcastMatchesStored(t *testing.T, broadcast, stored *assistant.TaskPlan) {
	t.Helper()
	if broadcast == nil || stored == nil || len(broadcast.Tasks) != len(stored.Tasks) {
		t.Fatalf("broadcast/stored task count = %+v/%+v", broadcast, stored)
	}
	for i := range stored.Tasks {
		got, want := broadcast.Tasks[i], stored.Tasks[i]
		if got.Title != want.Title || got.ReservedTodoID != want.ReservedTodoID ||
			got.Permission != want.Permission || got.PermissionSource != want.PermissionSource ||
			got.PermissionDeferred != want.PermissionDeferred ||
			!reflect.DeepEqual(got.PermissionConfirmation, want.PermissionConfirmation) {
			t.Fatalf("broadcast task %d carries uncommitted Start state: got %+v, stored %+v", i, got, want)
		}
	}
}
