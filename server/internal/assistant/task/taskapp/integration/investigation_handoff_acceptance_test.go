package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
)

func handoffAcceptanceFixture(t *testing.T, withoutCriteria bool) *dispositionFixture {
	t.Helper()
	fx := newDispositionFixture(t)
	doneWhen := []string{"Regression passes"}
	if withoutCriteria {
		doneWhen = nil
	}
	fx.seedTodo(db.TodoRow{ID: "todo_source", Title: "Audit report", Origin: "conv1"}, &db.TodoSupervisionRow{
		TodoID: "todo_source", Supervisor: "conv1", State: "accepted",
		InvestigationFindings: json.RawMessage(`{"version":1,"confirmed":1,"items":[{"id":"f1","summary":"Missing validation","next":"Repair request validation","disposition":{"follow_up_todo_ids":["todo_receiver"]}}]}`),
	})
	// No part_of or title match: the exact next action is bound only through notes.
	fx.seedTodo(db.TodoRow{ID: "todo_receiver", Title: "Complete the repair", Notes: "Repair request validation", Origin: "conv1"}, &db.TodoSupervisionRow{
		TodoID: "todo_receiver", Supervisor: "conv1", State: "pending_review", DoneWhen: doneWhen,
	})
	return fx
}

func TestInvestigationHandoffOwnerPass(t *testing.T) {
	for _, via := range []string{"http", "task_decided", "already_closed", "supervisor", "http_no_criteria", "task_decided_no_criteria", "already_closed_no_criteria", "supervisor_no_criteria"} {
		t.Run(via, func(t *testing.T) {
			fx := handoffAcceptanceFixture(t, strings.HasSuffix(via, "_no_criteria"))
			via = strings.TrimSuffix(via, "_no_criteria")
			result := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": "todo_receiver", "verdict": "accepted", "user_check": via != "supervisor",
				"note":   "Verified the repair and its regression.",
				"checks": []map[string]any{{"criterion": "Regression passes", "met": true, "evidence": "Targeted regression passed"}},
			})
			if result.IsError {
				t.Fatalf("supervisor acceptance: %+v", result)
			}
			if via != "supervisor" {
				asked, _, open := fx.readAsk("todo_receiver")
				if !open {
					t.Fatal("missing owner verification round")
				}
				if via == "already_closed" {
					// Recover a persisted legacy closure whose owner verification is unfinished.
					row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
					if err != nil {
						t.Fatal(err)
					}
					at := time.Now().UTC()
					row.DoneAt, row.DoneBy = &at, db.DoneByReview
					fx.store.mu.Lock()
					fx.store.todos[row.ID] = *row
					fx.store.mu.Unlock()
					fx.s = assistant.New(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})
				}
				if via == "task_decided" {
					if got := fx.tool("conv1", "task_decided", map[string]any{"todo_id": "todo_receiver", "option": "Pass", "said": "Looks good, passed"}); got.IsError {
						t.Fatalf("spoken Pass: %+v", got)
					}
				} else {
					code, body := fx.httpJSON(http.MethodPost, "/api/v1/todos/todo_receiver/accept", map[string]any{"asked_at": asked})
					if code != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
						t.Fatalf("owner Pass: %d %s", code, body)
					}
				}
			}
			row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
			if err != nil || row.DoneAt == nil || row.DoneBy != db.DoneByReview {
				t.Fatalf("receiver did not close by review: %+v, %v", row, err)
			}
			if _, _, open := fx.readAsk("todo_receiver"); open {
				t.Fatal("owner verification remains open")
			}
		})
	}
}

func TestInvestigationHandoffBareCompletionBlocked(t *testing.T) {
	for _, via := range []string{"todo_complete", "task_complete", "manual", "todo_complete_no_criteria", "task_complete_no_criteria", "manual_no_criteria"} {
		t.Run(via, func(t *testing.T) {
			fx := handoffAcceptanceFixture(t, strings.HasSuffix(via, "_no_criteria"))
			via = strings.TrimSuffix(via, "_no_criteria")
			if via == "manual" {
				code, body := fx.httpJSON(http.MethodPatch, "/api/v1/todos/todo_receiver", map[string]any{"done": true})
				var response struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal(body, &response); err != nil {
					t.Fatal(err)
				}
				if code != http.StatusConflict || response.Code != "outside_decision_pending" || !strings.Contains(response.Error, "Complete or reassign the investigation finding") {
					t.Fatalf("manual completion allowed: %d %s", code, body)
				}
			} else if got := fx.tool("conv1", via, map[string]any{"id": "todo_receiver"}); !got.IsError || len(got.Content) == 0 || !strings.Contains(got.Content[0].Text, "Complete or reassign the investigation finding") {
				t.Fatalf("bare completion did not hit the handoff guard: %+v", got)
			}
			row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
			if err != nil || row.DoneAt != nil {
				t.Fatalf("blocked closure mutated receiver: %+v, %v", row, err)
			}
		})
	}
}
