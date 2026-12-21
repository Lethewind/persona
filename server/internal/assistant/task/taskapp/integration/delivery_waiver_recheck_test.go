package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/db"
)

// TestWaiverAttestationDoesNotDriftRecheckFingerprint is the end-to-end
// regression for the post-merge review finding: the waiver stores its decision
// reference in VerifiedDelivery.OwnerAttestation, but the recheck fingerprint
// must ignore that audit-only slot. Otherwise a re-review that keeps naming the
// same waiver decision computes a different key and is rejected forever as a
// delivery change. The full chain runs on real Postgres: waiver user_check
// accepted -> delivery changes -> owner Pass refused and a recheck queued ->
// supervisor re-review with the same decision id and the fresh key succeeds.
func TestWaiverAttestationDoesNotDriftRecheckFingerprint(t *testing.T) {
	ctx := context.Background()
	database, store := openTerminalTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	const task = "todo_waiver_recheck_fp"
	seedNonPRDeliveryTask(t, database, store, task, "draft", now)
	const decisionID = "dec_waiver_recheck_fp"
	decision := db.TodoDecisionRow{
		ID: decisionID, TodoID: task, Question: "Confirm the off-PR delivery and close?",
		Choice: "确认非PR交付并结项", Source: db.DecisionCard,
		SourceMachine: "n37-box", SourceSession: "owner", AskID: "todo:decision@round", CreatedAt: now.Add(time.Hour),
	}
	if _, err := database.InsertTodoDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})

	// 1. The waiver-backed owner-check review is accepted and stays for the owner Pass.
	first := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner",
		Arguments: json.RawMessage(`{"todo_id":"` + task + `","verdict":"accepted","user_check":true,"note":"owner verify",` +
			`"owner_delivery_decision_id":"` + decisionID + `","checks":[]}`)})
	if first.IsError {
		t.Fatalf("waiver user_check review failed: %+v", first)
	}

	// 2. Read the ask round the owner Pass route expects.
	var book map[string]map[string]any
	if _, err := store.Setting(ctx, "assistant.acceptance", &book); err != nil {
		t.Fatal(err)
	}
	asked, _ := book[task]["asked_at"].(string)
	if asked == "" {
		t.Fatal("no acceptance ask round recorded")
	}

	// 3. The substantive delivery changes (a new, unreadable-host delivery PR).
	if _, _, err := store.ImportTodoRepositoryLinkDetails(ctx, task, []repository.LinkInput{
		{URL: "https://gitlab.example.test/team/project/-/merge_requests/7", Role: repository.LinkRoleDelivery},
	}, "explicit"); err != nil {
		t.Fatal(err)
	}

	// 4. The owner Pass is safely refused and queues a delivery recheck key.
	passRec := httptest.NewRecorder()
	passReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/tasks/"+task+"/accept",
		strings.NewReader(`{"asked_at":"`+asked+`"}`))
	service.ServeHTTP(passRec, passReq)
	if passRec.Code != http.StatusUnprocessableEntity || !strings.Contains(passRec.Body.String(), "todo_accept_delivery_changed") {
		t.Fatalf("owner Pass should be refused as delivery changed: %d %s", passRec.Code, passRec.Body.String())
	}
	key := latestRecheckKey(t, database, task)
	if key == "" {
		t.Fatal("no delivery recheck key queued after changed Pass")
	}

	// 5. The supervisor re-reviews with the fresh key AND the same waiver id.
	// The attestation reference must not make this key mismatch the queued one.
	recheck := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner",
		Arguments: json.RawMessage(`{"todo_id":"` + task + `","verdict":"accepted","user_check":true,` +
			`"delivery_review_key":"` + key + `","note":"rechecked","owner_delivery_decision_id":"` + decisionID + `","checks":[]}`)})
	if recheck.IsError {
		t.Fatalf("re-review with same waiver decision must clear the recheck, got: %+v", recheck)
	}
	if got := latestRecheckKey(t, database, task); got != "" {
		t.Fatalf("recheck was not cleared by the matching re-review, still key %q", got)
	}
}

// latestRecheckKey returns the pending delivery recheck key of the task's
// latest accepted review, or "" when none is pending.
func latestRecheckKey(t *testing.T, database *db.DB, taskID string) string {
	t.Helper()
	ledger, err := database.ListTodoSupervision(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	for _, row := range ledger {
		if row.TodoID == taskID {
			raw = row.Reviews
		}
	}
	if len(raw) == 0 {
		t.Fatal("no supervision reviews")
	}
	var reviews []struct {
		Verdict         string `json:"verdict"`
		DeliveryRecheck *struct {
			Key string `json:"key"`
		} `json:"delivery_recheck"`
	}
	if err := json.Unmarshal(raw, &reviews); err != nil {
		t.Fatal(err)
	}
	// Only the latest accepted review carries the live recheck state, matching
	// ownerDeliveryReview/readDeliveryRecheck; older reviews keep their historical
	// delivery_recheck snapshot.
	for i := len(reviews) - 1; i >= 0; i-- {
		if reviews[i].Verdict == "accepted" {
			if reviews[i].DeliveryRecheck != nil {
				return reviews[i].DeliveryRecheck.Key
			}
			return ""
		}
	}
	return ""
}
