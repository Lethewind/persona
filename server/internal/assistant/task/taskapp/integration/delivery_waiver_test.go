package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
)

// waiverGitHubExt answers just the merge fact the gate needs; the hub reports no
// commit, so the deployment leg is the deterministic "unverifiable target".
type waiverGitHubExt struct {
	assistant.ExtensionTools
}

func (waiverGitHubExt) GitHubGet(_ context.Context, path string, out any) (bool, error) {
	if path == "/repos/o/r/pulls/9" {
		return true, json.Unmarshal([]byte(`{"merged":true,"merge_commit_sha":"`+strings.Repeat("a", 40)+`"}`), out)
	}
	return true, nil
}

// seedNonPRDeliveryTask builds a supervised execute task whose explicit
// completion contract still names a PR but whose delivery moved off-PR (a TCC
// release plus a worker deploy, or a cancelled PR replaced by another delivery).
func seedNonPRDeliveryTask(t *testing.T, database *db.DB, store *repositorystore.Store, taskID, mode string, now time.Time) {
	t.Helper()
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "owner", "tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateTodo(ctx, db.TodoRow{ID: taskID, Title: "Delivery moved off PR", Origin: "owner", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	briefID := "brief_" + taskID
	brief := map[string]any{
		"id": briefID, "goal": "Deliver without a PR", "work_mode": "execute", "completion_mode": mode,
	}
	raw, _ := json.Marshal(brief)
	if _, err := database.CreateTaskBrief(ctx, db.TaskBriefRow{ID: briefID, Brief: raw, State: json.RawMessage(`{}`), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{TodoID: taskID, BriefID: briefID, LinkedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: taskID, Supervisor: "owner", State: "pending_review", DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
}

func waiverReviewArgs(taskID, decisionID string) json.RawMessage {
	return json.RawMessage(`{"todo_id":"` + taskID + `","verdict":"accepted","note":"Owner confirmed the off-PR delivery",` +
		`"owner_delivery_decision_id":"` + decisionID + `","checks":[]}`)
}

// TestOwnerDeliveryDecisionClosesPRRequiredTaskWithoutPR reproduces the second
// real deadlock: completion_mode=draft with zero delivery PR links refused
// forever ("requires a delivery PR for draft"). A current, high-trust owner
// decision that the delivery form changed is the controlled exit.
func TestOwnerDeliveryDecisionClosesPRRequiredTaskWithoutPR(t *testing.T) {
	ctx := context.Background()
	database, store := openTerminalTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	const task = "todo_nonpr_waiver"
	seedNonPRDeliveryTask(t, database, store, task, "draft", now)

	decision := db.TodoDecisionRow{
		ID: "dec_owner_delivery", TodoID: task, Question: "Close with the TCC release and worker deploy instead of a PR?",
		Choice: "Confirm non-PR delivery and close", Source: db.DecisionCard,
		SourceMachine: "n37-box", SourceSession: "owner", AskID: "todo:decision@round", CreatedAt: now.Add(time.Hour),
	}
	if _, err := database.InsertTodoDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}

	service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
	result := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner", Arguments: waiverReviewArgs(task, decision.ID)})
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("waived acceptance failed: %+v", result)
	}
	if row, err := database.GetTodo(ctx, task); err != nil || row.DoneAt == nil {
		t.Fatalf("owner-waived task did not close: %+v, %v", row, err)
	}
}

// TestAskBoundManualDecisionAlsoWaives covers the real c51 evidence shape: an
// owner decision recorded through the accept/card commit carries an AskID even
// though its source is "manual".
func TestAskBoundManualDecisionAlsoWaives(t *testing.T) {
	ctx := context.Background()
	database, store := openTerminalTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	const task = "todo_nonpr_askbound"
	seedNonPRDeliveryTask(t, database, store, task, "draft", now)
	decision := db.TodoDecisionRow{
		ID: "dec_askbound", TodoID: task, Question: "Reclassify the PR links and close?", Choice: "Change delivery form and close",
		Source: db.DecisionManual, AskID: "todo:decision@2026-12-13T09:18:19Z", CreatedAt: now.Add(2 * time.Hour),
	}
	if _, err := database.InsertTodoDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
	result := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner", Arguments: waiverReviewArgs(task, decision.ID)})
	if result.IsError {
		t.Fatalf("ask-bound manual decision should waive: %+v", result)
	}
	if row, _ := database.GetTodo(ctx, task); row.DoneAt == nil {
		t.Fatal("ask-bound waiver did not close the task")
	}
}

// TestVerifiedMergedPRWithoutDeploymentTargetWaivedByOwnerDecision reproduces
// the first real deadlock: explicit verified gate, PR merged, but no deployment
// target can prove liveness. The machine path hard-refuses unverified; a
// current owner decision lifts exactly that deployment leg.
func TestVerifiedMergedPRWithoutDeploymentTargetWaivedByOwnerDecision(t *testing.T) {
	ctx := context.Background()
	database, store := openTerminalTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	const task = "todo_verified_unverified"
	seedNonPRDeliveryTask(t, database, store, task, "verified", now)
	if _, _, err := store.ImportTodoRepositoryLinkDetails(ctx, task, []repository.LinkInput{
		{URL: "https://github.com/o/r/pull/9", Role: repository.LinkRoleDelivery},
	}, "explicit"); err != nil {
		t.Fatal(err)
	}
	decision := db.TodoDecisionRow{
		ID: "dec_live_confirmed", TodoID: task, Question: "Production release is live; the hub cannot inspect this target. Confirm and close?",
		Choice: "Confirmed live, close", Source: db.DecisionCard, SourceMachine: "n37-box", SourceSession: "owner",
		AskID: "todo:decision@round", CreatedAt: now.Add(time.Hour),
	}
	if _, err := database.InsertTodoDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
	service.SetExtensions(waiverGitHubExt{})
	args := waiverReviewArgs(task, decision.ID)

	// Without the decision reference the same verified/unverifiable delivery stays hard.
	refused := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner",
		Arguments: json.RawMessage(strings.Replace(string(args), `"owner_delivery_decision_id":"`+decision.ID+`"`, `"owner_delivery_decision_id":""`, 1))})
	if !refused.IsError || !strings.Contains(refused.Content[0].Text, "no applicable deployment target") {
		t.Fatalf("verified unverified target should stay hard without waiver: %+v", refused)
	}
	if row, _ := database.GetTodo(ctx, task); row.DoneAt != nil {
		t.Fatal("unwaived verified task closed")
	}

	result := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner", Arguments: args})
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("owner decision should lift the unverified deployment leg: %+v", result)
	}
	if row, err := database.GetTodo(ctx, task); err != nil || row.DoneAt == nil {
		t.Fatalf("waived verified task did not close: %+v, %v", row, err)
	}
}

// TestCrossPurposeHighTrustDecisionDoesNotWaive reproduces the review's trust
// boundary: a current, provenance-valid owner card whose choice defers or keeps
// the task open ("do not merge yet", "keep RESOLVED pending regression") must
// not waive the gate even though it is a genuine owner decision on this task.
func TestCrossPurposeHighTrustDecisionDoesNotWaive(t *testing.T) {
	for _, tc := range []struct {
		name   string
		slug   string
		choice string
	}{
		{name: "do not merge until review", slug: "defer_merge", choice: "先不合，12-19 跟其它 Draft 一起复盘"},
		{name: "keep resolved pending regression", slug: "keep_regression", choice: "保持 RESOLVED，等完整回归后再关"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			database, store := openTerminalTestDB(t)
			now := time.Now().UTC().Truncate(time.Second)
			task := "todo_cross_purpose_" + tc.slug
			seedNonPRDeliveryTask(t, database, store, task, "draft", now)
			decision := db.TodoDecisionRow{
				ID: "dec_cross_" + tc.slug, TodoID: task, Question: "What should happen with the remaining MRs?",
				Choice: tc.choice, Source: db.DecisionCard,
				SourceMachine: "n37-box", SourceSession: "owner", AskID: "todo:decision@round", CreatedAt: now.Add(time.Hour),
			}
			if _, err := database.InsertTodoDecision(ctx, decision); err != nil {
				t.Fatal(err)
			}
			service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
			result := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner", Arguments: waiverReviewArgs(task, decision.ID)})
			if !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "requires a delivery PR") {
				t.Fatalf("deferring high-trust choice must not waive: %+v", result)
			}
			if row, _ := database.GetTodo(ctx, task); row.DoneAt != nil {
				t.Fatal("cross-purpose decision closed the task")
			}
		})
	}
}

// TestUnprovenDecisionDoesNotWaiveMissingPR is the fail-closed counterweight:
// an agent-written decision, a stale decision, or an unknown id must keep the
// PR requirement hard.
func TestUnprovenDecisionDoesNotWaiveMissingPR(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dec     db.TodoDecisionRow
		wantMsg string
	}{
		{name: "agent decision", dec: db.TodoDecisionRow{ID: "dec_agent", Source: db.DecisionAgent, CreatedAt: time.Now().UTC().Add(time.Hour)}, wantMsg: "requires a delivery PR"},
		{name: "bare manual without ask binding", dec: db.TodoDecisionRow{ID: "dec_bare", Source: db.DecisionManual, SourceMachine: "box", SourceSession: "c", CreatedAt: time.Now().UTC().Add(time.Hour)}, wantMsg: "requires a delivery PR"},
		{name: "decision before task", dec: db.TodoDecisionRow{ID: "dec_old", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "c", CreatedAt: time.Now().UTC().Add(-time.Hour)}, wantMsg: "requires a delivery PR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			database, store := openTerminalTestDB(t)
			now := time.Now().UTC().Truncate(time.Second)
			task := "todo_nonpr_reject_" + tc.name
			seedNonPRDeliveryTask(t, database, store, task, "draft", now)
			tc.dec.TodoID = task
			if _, err := database.InsertTodoDecision(ctx, tc.dec); err != nil {
				t.Fatal(err)
			}
			args := waiverReviewArgs(task, tc.dec.ID)
			service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
			result := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner", Arguments: args})
			if !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, tc.wantMsg) {
				t.Fatalf("expected %q refusal, got %+v", tc.wantMsg, result)
			}
			if row, _ := database.GetTodo(ctx, task); row.DoneAt != nil {
				t.Fatal("unproven decision closed the task")
			}
		})
	}
}
