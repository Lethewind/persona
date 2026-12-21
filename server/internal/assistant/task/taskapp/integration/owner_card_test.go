package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestOwnerCardSharedReviewReservation(t *testing.T) {
	s, _, id, _ := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"done"}`)
	review := ownerReview(id)
	call := func(name string, args map[string]any, want string) {
		t.Helper()
		_, err := runToolOn(t, s, "server", "main0001", name, args)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("%s expected %q, got %v", name, want, err)
		}
	}
	call("task_review", review, "")
	review["new_context"] = "A third region is ready"
	call("task_review", review, "pending")
	call("ask_user", ownerAsk(id), "pending")
	if got := len(readStaleTodo(t, s, id).Supervision.Reviews); got != 1 {
		t.Fatalf("recorded %d reviews", got)
	}
}

func ownerReview(id string) map[string]any {
	return map[string]any{
		"todo_id": id, "verdict": "needs_user", "why_owner": "priority",
		"prior_decision": "none", "new_context": "Both designs passed testing",
		"headline": "Pick approach", "recommend": "Option A", "cost_of_waiting": "Delays release",
		"options": []map[string]string{
			{"label": "Option A", "leads_to": "Keep existing API"},
			{"label": "Option B", "leads_to": "Add new endpoint"},
		},
	}
}

func ownerAsk(id string) map[string]any {
	return map[string]any{
		"todo_id": id, "why_owner": "priority", "wait": false,
		"prior_decision": "none", "new_context": "Both designs passed testing",
		"questions": []map[string]any{{
			"question": "Pick APPROACH?", "recommend": "Option B",
			"options": []map[string]string{{"label": "Option B"}, {"label": "Option A"}},
		}},
	}
}

func TestOwnerCardAskBlocksReview(t *testing.T) {
	s, _, id, _ := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"done"}`)
	if _, err := runToolOn(t, s, "server", "main0001", "ask_user", ownerAsk(id)); err != nil {
		t.Fatal(err)
	}
	if _, err := runToolOn(t, s, "server", "main0001", "task_review", ownerReview(id)); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("reverse admission: %v", err)
	}
}

func TestOwnerCardReviewAnswer(t *testing.T) {
	s, _, id, _ := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"done"}`)
	args := ownerReview(id)
	review := func(want string) {
		t.Helper()
		_, err := runToolOn(t, s, "server", "main0001", "task_review", args)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("want %q, got %v", want, err)
		}
	}
	review("")
	at := readStaleTodo(t, s, id).Supervision.Reviews[0].At
	answer := func(response string) {
		t.Helper()
		code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/tasks/"+id+"/accept", map[string]any{"asked_at": at, "response": response})
		if code != http.StatusOK {
			t.Fatalf("answer %s: %d %s", response, code, body)
		}
	}
	answer("explain_first")
	review("pending")
	answer("not_what_i_asked")
	review("recently closed")
	args["new_context"] = "The backup region failed the new health check"
	review("")
}

// The same decision raised again in the same round is a repeat; after a rework it is the next round's and gets its
// own card although it reads the same.
func TestOwnerCardNextReworkRound(t *testing.T) {
	s, _, id, _ := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"done"}`)
	review := func(args map[string]any, want string) {
		t.Helper()
		_, err := runToolOn(t, s, "server", "main0001", "task_review", args)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("want %q, got %v", want, err)
		}
	}
	review(ownerReview(id), "")
	review(ownerReview(id), "already pending")
	at := readStaleTodo(t, s, id).Supervision.Reviews[0].At
	code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/tasks/"+id+"/accept", map[string]any{"asked_at": at, "response": "not_what_i_asked"})
	if code != http.StatusOK {
		t.Fatalf("answer: %d %s", code, body)
	}
	review(ownerReview(id), "recently closed")
	review(map[string]any{"todo_id": id, "verdict": "rework", "note": "Compare the remaining design tradeoffs."}, "")
	review(ownerReview(id), "")
	review(ownerReview(id), "already pending")
	if v := readStaleTodo(t, s, id).Supervision; v.Round != 1 || len(v.Reviews) != 3 || v.Reviews[2].Verdict != "needs_user" {
		t.Fatalf("next round: %+v", v)
	}
}

func TestOwnerCardPromotedRework(t *testing.T) {
	for _, pending := range []bool{false, true} {
		fx := newDispositionFixture(t)
		const id = "todo_capped"
		fx.seedTodo(db.TodoRow{ID: id, Title: "Compare designs", Origin: "conv1"}, &db.TodoSupervisionRow{TodoID: id, Supervisor: "conv1", State: "pending_review", Round: 10})
		if pending {
			if res := fx.tool("conv1", "ask_user", ownerAsk(id)); res.IsError {
				t.Fatal(toolResultText(res))
			}
		}
		args := ownerReview(id)
		args["verdict"] = "rework"
		args["note"] = "Compare the remaining design tradeoffs."
		res := fx.tool("conv1", "task_review", args)
		if pending {
			if !res.IsError || !strings.Contains(toolResultText(res), "pending") {
				t.Fatalf("cap bypass: %s", toolResultText(res))
			}
			continue
		}
		if res.IsError {
			t.Fatal(toolResultText(res))
		}
		rows, err := fx.store.ListTodoSupervision(t.Context())
		if err != nil || len(rows) != 1 {
			t.Fatalf("ledger: %v %v", rows, err)
		}
		var reviews []struct {
			Verdict string `json:"verdict"`
			Key     string `json:"decision_key"`
		}
		if err := json.Unmarshal(rows[0].Reviews, &reviews); err != nil || len(reviews) != 1 || reviews[0].Verdict != "needs_user" || reviews[0].Key == "" {
			t.Fatalf("promoted review: %s (%v)", rows[0].Reviews, err)
		}
		if res := fx.tool("conv1", "ask_user", ownerAsk(id)); !res.IsError || !strings.Contains(toolResultText(res), "pending") {
			t.Fatalf("promoted review missing: %s", toolResultText(res))
		}
	}
}

func TestOwnerCardWithdrawReopen(t *testing.T) {
	fx, store := newLegacyFindingsFixture(t)
	fx.store = store.dispositionTestStore
	const id = "todo_reopen_decision"
	fx.seedTodo(db.TodoRow{ID: id, Title: "Compare designs", Origin: "conv1"}, &db.TodoSupervisionRow{TodoID: id, Supervisor: "conv1", State: "pending_review", DoneWhen: []string{"tests pass"}})
	review := func(args map[string]any) {
		t.Helper()
		if res := fx.tool("conv1", "task_review", args); res.IsError {
			t.Fatal(toolResultText(res))
		}
	}
	review(ownerReview(id))
	original, _, pending := fx.readAsk(id)
	if !pending {
		t.Fatal("initial review did not open a decision")
	}
	review(map[string]any{"todo_id": id, "verdict": "accepted", "withdraw_needs_user": true, "note": "Both designs passed and the choice can be deferred.", "checks": acceptChecks()})
	if row, err := store.GetTodo(t.Context(), id); err != nil || row.DoneAt == nil {
		t.Fatalf("withdraw: %+v %v", row, err)
	}
	// This in-memory fixture has no PostgreSQL topology transaction. Reopen
	// the stored task without touching its history, then reload both from storage.
	done := false
	row, err := store.EditTodo(t.Context(), id, db.TodoEdit{Done: &done}, time.Now().UTC())
	if err != nil || row == nil || row.DoneAt != nil || row.DoneBy != "" {
		t.Fatalf("reopen: %+v %v", row, err)
	}
	fx.s = newServiceWithStore(t, fx, store)
	review(ownerReview(id))
	if current, _, open := fx.readAsk(id); !open || current == original {
		t.Fatal("no new decision after withdrawal")
	}
}
