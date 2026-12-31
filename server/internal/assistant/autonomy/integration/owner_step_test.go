package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
)

func ownerStepPlanArgs(t *testing.T, steps ...string) json.RawMessage {
	t.Helper()
	tasks := make([]map[string]any, 0, len(steps))
	for i, step := range steps {
		tasks = append(tasks, map[string]any{
			"title":      "Owner step " + step + " " + string(rune('A'+i)),
			"prompt":     "Complete the requested step",
			"machine":    "server",
			"cwd":        "/home/dev/work",
			"role":       "worker",
			"readonly":   false,
			"why":        "this repository lives on server",
			"permission": "bypassPermissions",
			"owner_step": step,
		})
	}
	raw, err := json.Marshal(map[string]any{"tasks": tasks})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestOwnerStepMixedPlanWaitsAndOutwardControlStarts(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		steps       []string
		wantWaiting bool
	}{
		{"outward_then_money", []string{"outward", "money"}, true},
		{"money_then_outward", []string{"money", "outward"}, true},
		{"outward_then_irreversible", []string{"outward", "irreversible"}, true},
		{"outward_only_control", []string{"outward"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
			hub.mu.Lock()
			hub.startSession = true
			hub.mu.Unlock()
			res := svc.Tool(ctx, assistant.ToolCall{
				Name: "task_plan", MachineID: "server", SessionID: "main-sess",
				Arguments: ownerStepPlanArgs(t, tc.steps...),
			})
			if res.IsError {
				t.Fatalf("task_plan: %+v", res)
			}
			text := toolResultText(res)
			if tc.wantWaiting {
				if !strings.Contains(text, "needs the user's Start") || strings.Contains(text, "without asking") {
					t.Fatalf("mixed batch %v did not wait for the owner's Start: %s", tc.steps, text)
				}
				if got := hub.sessionStartCount(); got != 0 {
					t.Fatalf("mixed batch %v started %d agent(s) without the owner's Start", tc.steps, got)
				}
				return
			}
			if !strings.Contains(text, "Queued 1 task(s) for dispatch without asking") {
				t.Fatalf("outward-only control did not auto-start: %s", text)
			}
			waitUntilTrue(t, "outward control session.start reached the node", func() bool {
				return hub.sessionStartCount() > 0
			})
			todoID := todoIDRe.FindString(text)
			if todoID == "" {
				t.Fatalf("outward-only control has no todo id: %s", text)
			}
			waitUntilTrue(t, "outward control linked an agent session", func() bool {
				agents, _ := fetchTodoView(t, svc, todoID)["agents"].([]any)
				return len(agents) > 0
			})
		})
	}
}
