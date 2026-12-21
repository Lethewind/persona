package integration_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func seedDeliveryHoldTask(t *testing.T, id string, told bool) (*dispositionTestStore, *assistant.Service) {
	t.Helper()
	ctx := t.Context()
	hub := newWaitUntilIntegrationHub()
	st := newDispositionTestStore()
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "owner",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("server", proto.Session{
		SessionID: "owner", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant",
	})
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID:        id,
		Title:     "Draft rollout plan",
		Origin:    "owner",
		ItemType:  db.ItemTypeTask,
		CreatedAt: now.Add(-time.Hour),
		UpdatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID:           id,
		Supervisor:       "owner",
		SupervisorSource: "manual",
		State:            "pending_review",
		Reviews:          json.RawMessage(`[]`),
		UpdatedAt:        now.Add(-30 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	delivery := map[string]any{
		"state":   "pr",
		"gate":    "Approve rollout plan in docs/plan.md",
		"unblock": "user",
		"at":      now.Add(-20 * time.Minute),
	}
	if told {
		delivery["supervisor_told"] = now.Add(-5 * time.Minute)
	}
	if err := st.PutSetting(ctx, "assistant.todo_stages", map[string]any{
		id: map[string]any{"delivery": delivery},
	}); err != nil {
		t.Fatal(err)
	}
	service := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: newWaitUntilDevices(hub),
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
	})
	return st, service
}

// TestAcceptedRefusedOverLiveSupervisorDeliveryHold verifies Issue #32651 gap (2):
// bare task_review accepted must be refused while a supervisor-level delivery_hold stands,
// whether supervisor_told has already fired or not, and allowed once resolved or explicitly escaped.
func TestAcceptedRefusedOverLiveSupervisorDeliveryHold(t *testing.T) {
	for _, tc := range []struct {
		name string
		told bool
	}{
		{name: "signaled_hold", told: true},
		{name: "unreviewed_hold_before_settle", told: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			id := "todo_hold_" + tc.name
			st, service := seedDeliveryHoldTask(t, id, tc.told)

			res := service.Tool(ctx, assistant.ToolCall{
				Name:      "task_review",
				MachineID: "server",
				SessionID: "owner",
				Arguments: json.RawMessage(`{"todo_id":"` + id + `","verdict":"accepted","note":"Plan written"}`),
			})
			if !res.IsError || len(res.Content) != 1 {
				t.Fatalf("expected refusal over live delivery_hold, got %+v", res)
			}
			msg := res.Content[0].Text
			for _, want := range []string{"delivery hold", "needs_user", "Approve rollout plan in docs/plan.md"} {
				if !strings.Contains(msg, want) {
					t.Errorf("refusal %q missing %q", msg, want)
				}
			}
			row, err := st.GetTodo(ctx, id)
			if err != nil || row.DoneAt != nil {
				t.Fatalf("refused accept still closed task: row=%+v err=%v", row, err)
			}
			st.mu.Lock()
			sup := st.sups[id]
			st.mu.Unlock()
			var reviews []assistant.TaskReview
			if len(sup.Reviews) > 0 {
				if err := json.Unmarshal(sup.Reviews, &reviews); err != nil {
					t.Fatal(err)
				}
			}
			if len(reviews) != 0 {
				t.Fatalf("refused accept mutated supervision ledger: %+v", reviews)
			}
		})
	}
}

func TestDeliveryHoldAcceptGuardAllowPaths(t *testing.T) {
	t.Run("explicit_stale_marker_escape", func(t *testing.T) {
		ctx := t.Context()
		st, service := seedDeliveryHoldTask(t, "todo_hold_escape", true)
		res := service.Tool(ctx, assistant.ToolCall{
			Name:      "task_review",
			MachineID: "server",
			SessionID: "owner",
			Arguments: json.RawMessage(`{"todo_id":"todo_hold_escape","verdict":"accepted","note":"stale marker: owner already approved docs/plan.md in thread"}`),
		})
		if res.IsError {
			t.Fatalf("explicit stale-marker escape should allow accept, got %+v", res)
		}
		if row, err := st.GetTodo(ctx, "todo_hold_escape"); err != nil || row.DoneAt == nil {
			t.Fatalf("expected task closed after stale-marker escape: %+v err=%v", row, err)
		}
	})

	t.Run("park_clears_hold_then_accept_succeeds", func(t *testing.T) {
		ctx := t.Context()
		st, service := seedDeliveryHoldTask(t, "todo_hold_park", true)
		park := service.Tool(ctx, assistant.ToolCall{
			Name:      "task_review",
			MachineID: "server",
			SessionID: "owner",
			Arguments: json.RawMessage(`{"todo_id":"todo_hold_park","verdict":"parked","waiting_on":"external_event","until":"` + time.Now().UTC().Add(time.Hour).Format(time.RFC3339) + `","reason":"Wait for release window","evidence":{"kind":"external_event","target":"Release window","url":"https://example.com/releases/42","wake":"Release opens","next_actor":"external"}}`),
		})
		if park.IsError {
			t.Fatalf("park over delivery_hold failed: %+v", park)
		}
		acc := service.Tool(ctx, assistant.ToolCall{
			Name:      "task_review",
			MachineID: "server",
			SessionID: "owner",
			Arguments: json.RawMessage(`{"todo_id":"todo_hold_park","verdict":"accepted","note":"Release window completed and verified"}`),
		})
		if acc.IsError {
			t.Fatalf("accept after park cleared hold should succeed, got %+v", acc)
		}
		if row, err := st.GetTodo(ctx, "todo_hold_park"); err != nil || row.DoneAt == nil {
			t.Fatalf("expected task closed after park cleared hold: %+v err=%v", row, err)
		}
	})

	t.Run("needs_user_allowed_over_delivery_hold", func(t *testing.T) {
		ctx := t.Context()
		_, service := seedDeliveryHoldTask(t, "todo_hold_needs_user", true)
		res := service.Tool(ctx, assistant.ToolCall{
			Name:      "task_review",
			MachineID: "server",
			SessionID: "owner",
			Arguments: json.RawMessage(`{"todo_id":"todo_hold_needs_user","verdict":"needs_user","prior_decision":"none","new_context":"Rollout plan written in docs/plan.md requires owner approval","why_owner":"irreversible","headline":"Approve rollout plan","reason":"Approve rollout plan in docs/plan.md before production cutover","recommend":"Approve rollout","cost_of_waiting":"Rollout stays paused","options":[{"label":"Approve rollout","leads_to":"Proceed with cutover"},{"label":"Hold rollout","leads_to":"Keep current version"}]}`),
		})
		if res.IsError {
			t.Fatalf("needs_user over delivery_hold failed: %+v", res)
		}
	})

	t.Run("user_check_and_cannot_exempt", func(t *testing.T) {
		ctx := t.Context()
		_, svcCheck := seedDeliveryHoldTask(t, "todo_hold_user_check", true)
		resCheck := svcCheck.Tool(ctx, assistant.ToolCall{
			Name:      "task_review",
			MachineID: "server",
			SessionID: "owner",
			Arguments: json.RawMessage(`{"todo_id":"todo_hold_user_check","verdict":"accepted","user_check":true,"reason":"Verify rollout plan"}`),
		})
		if resCheck.IsError {
			t.Fatalf("user_check should remain allowed over delivery_hold: %+v", resCheck)
		}

		_, svcCannot := seedDeliveryHoldTask(t, "todo_hold_cannot", true)
		resCannot := svcCannot.Tool(ctx, assistant.ToolCall{
			Name:      "task_review",
			MachineID: "server",
			SessionID: "owner",
			Arguments: json.RawMessage(`{"todo_id":"todo_hold_cannot","verdict":"accepted","outcome":"cannot","reason":"Feature cancelled upstream"}`),
		})
		if resCannot.IsError {
			t.Fatalf("outcome=cannot should remain allowed over delivery_hold: %+v", resCannot)
		}
	})
}

func TestCloseoutCheckNamesPendingApprovalFiles(t *testing.T) {
	ctx := t.Context()
	hub := newWaitUntilIntegrationHub()
	st := newDispositionTestStore()
	if err := st.PutSetting(ctx, "assistant", map[string]any{"main": "owner"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "agents.triage", map[string]any{"enabled": true, "closeout": true}); err != nil {
		t.Fatal(err)
	}
	service := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: newWaitUntilDevices(hub),
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
	})

	dir := t.TempDir()
	planPath := filepath.Join(dir, "docs", "rollout-plan.md")
	if err := os.MkdirAll(filepath.Dir(planPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planPath, []byte("---\nstatus: awaiting_approval\n---\n# Rollout Plan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeInput, _ := json.Marshal(map[string]any{"file_path": planPath})
	transcript := filepath.Join(dir, "turn.jsonl")
	if err := os.WriteFile(transcript, []byte(strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"draft rollout plan"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Write","input":` + string(writeInput) + `}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bareReply := "Plan drafted.\n\n### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Did: Wrote plan\n\n---"
	worked, hasCO, missing := closeout.PendingApprovalPaths(bareReply, transcript, dir)
	if !worked || !hasCO || len(missing) != 1 || missing[0] != planPath {
		t.Fatalf("PendingApprovalPaths(bare) = (%v, %v, %v), want [%s]", worked, hasCO, missing, planPath)
	}

	params, _ := json.Marshal(assistantwire.CloseoutCheckRequest{SessionID: "s1", PendingApprovalFiles: missing})
	out, handled, err := service.NodeRequest(ctx, "box", assistantwire.MethodCloseoutCheck, params)
	if !handled || err != nil {
		t.Fatalf("NodeRequest: handled=%v err=%v", handled, err)
	}
	resp, ok := out.(assistantwire.CloseoutCheckResponse)
	if !ok {
		t.Fatalf("unexpected reply type %T", out)
	}
	for _, want := range []string{planPath, "unblock: user", "waiting"} {
		if !strings.Contains(resp.Reason, want) {
			t.Errorf("closeout check reason missing %q:\n%s", want, resp.Reason)
		}
	}

	declaredReply := "Plan drafted.\n\n### Persona work report\n\n- Status: blocked\n- Merged: n/a\n- Deployed: n/a\n- Did: Wrote plan\n- Unblock: user\n- Waiting: Approve " + planPath + "\n\n---"
	worked, hasCO, missing = closeout.PendingApprovalPaths(declaredReply, transcript, dir)
	if !worked || !hasCO || len(missing) != 0 {
		t.Fatalf("PendingApprovalPaths(declared) = (%v, %v, %v), want empty missing", worked, hasCO, missing)
	}
}

func seedLeaderDeliveryHoldTasks(t *testing.T, workerID string, told bool) (*dispositionTestStore, *assistant.Service) {
	t.Helper()
	ctx := t.Context()
	hub := newWaitUntilIntegrationHub()
	st := newDispositionTestStore()
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "owner",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("server", proto.Session{
		SessionID: "owner", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant",
	})
	hub.setSessions("box", proto.Session{
		SessionID: "lead_sess", MachineID: "box", Assistant: false, Status: proto.StatusIdle, Cwd: "/code/app",
	})
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID:        "todo_leader",
		Title:     "Coordinate rollout",
		Origin:    "owner",
		ItemType:  db.ItemTypeTask,
		CreatedAt: now.Add(-2 * time.Hour),
		UpdatedAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID:           "todo_leader",
		Supervisor:       "owner",
		SupervisorSource: "manual",
		Reviews:          json.RawMessage(`[]`),
		UpdatedAt:        now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	st.agents = append(st.agents, db.TodoAgentRow{
		TodoID:    "todo_leader",
		MachineID: "box",
		SessionID: "lead_sess",
		Source:    "leader",
		LinkedAt:  now.Add(-2 * time.Hour),
	})
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID:        workerID,
		Title:     "Draft worker plan",
		Origin:    "box/lead_sess",
		ItemType:  db.ItemTypeTask,
		CreatedAt: now.Add(-time.Hour),
		UpdatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID:           workerID,
		Supervisor:       "box/lead_sess",
		SupervisorSource: "manual",
		State:            "pending_review",
		Reviews:          json.RawMessage(`[]`),
		UpdatedAt:        now.Add(-30 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	delivery := map[string]any{
		"state":   "pr",
		"gate":    "Approve worker plan in docs/worker-plan.md",
		"unblock": "user",
		"at":      now.Add(-20 * time.Minute),
	}
	if told {
		delivery["supervisor_told"] = now.Add(-5 * time.Minute)
	}
	if err := st.PutSetting(ctx, "assistant.todo_stages", map[string]any{
		workerID: map[string]any{"delivery": delivery},
	}); err != nil {
		t.Fatal(err)
	}
	service := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: newWaitUntilDevices(hub),
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
	})
	return st, service
}

// TestLeaderReviewAcceptedRefusedOverLiveDeliveryHold verifies the P1 finding on #35740:
// leaderReview must also refuse bare accepted over a live supervisor-level delivery hold,
// with leader-supported verdicts (needs_user / rework / stale marker escape) and no parked/user_check hints.
func TestLeaderReviewAcceptedRefusedOverLiveDeliveryHold(t *testing.T) {
	t.Run("bare_accepted_refused", func(t *testing.T) {
		ctx := t.Context()
		st, service := seedLeaderDeliveryHoldTasks(t, "todo_worker_hold", true)
		res := callAgentTool(t, service, "box", "lead_sess", "task_review",
			json.RawMessage(`{"todo_id":"todo_worker_hold","verdict":"accepted","note":"Worker plan looks done"}`))
		if !res.IsError || len(res.Content) != 1 {
			t.Fatalf("expected leader accepted refusal over live delivery_hold, got %+v", res)
		}
		msg := res.Content[0].Text
		for _, want := range []string{"delivery hold", "needs_user", "rework", "stale marker:", "Approve worker plan in docs/worker-plan.md"} {
			if !strings.Contains(msg, want) {
				t.Errorf("leader refusal %q missing %q", msg, want)
			}
		}
		for _, bad := range []string{"parked", "user_check"} {
			if strings.Contains(msg, bad) {
				t.Errorf("leader refusal %q should not suggest unsupported option %q", msg, bad)
			}
		}
		if row, err := st.GetTodo(ctx, "todo_worker_hold"); err != nil || row.DoneAt != nil {
			t.Fatalf("refused leader accept closed worker task: row=%+v err=%v", row, err)
		}
	})

	t.Run("stale_marker_escape_allows_leader_accept", func(t *testing.T) {
		ctx := t.Context()
		st, service := seedLeaderDeliveryHoldTasks(t, "todo_worker_escape", true)
		res := callAgentTool(t, service, "box", "lead_sess", "task_review",
			json.RawMessage(`{"todo_id":"todo_worker_escape","verdict":"accepted","note":"stale marker: owner already approved worker plan"}`))
		if res.IsError {
			t.Fatalf("expected leader stale-marker escape to succeed, got %+v", res)
		}
		if row, err := st.GetTodo(ctx, "todo_worker_escape"); err != nil || row.DoneAt == nil {
			t.Fatalf("expected worker closed after stale-marker escape: row=%+v err=%v", row, err)
		}
	})

	t.Run("needs_user_allowed_for_leader", func(t *testing.T) {
		_, service := seedLeaderDeliveryHoldTasks(t, "todo_worker_needs_user", true)
		res := callAgentTool(t, service, "box", "lead_sess", "task_review",
			json.RawMessage(`{"todo_id":"todo_worker_needs_user","verdict":"needs_user","reason":"Approve docs/worker-plan.md","recommend":"Approve rollout"}`))
		if res.IsError {
			t.Fatalf("expected leader needs_user over delivery_hold to succeed, got %+v", res)
		}
	})
}
