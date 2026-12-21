package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskDispatchRolePipelineSurfaceAndGating(t *testing.T) {
	ctx := t.Context()
	boolPtr := func(b bool) *bool { return &b }

	newService := func(rolesOn bool) *assistant.Service {
		t.Helper()
		node := grouptest.Inventory("server", "conv1")
		f := newEvidenceFixture(t, nil, "")
		cfg := assistant.Settings{
			MachineID:          "server",
			Main:               "conv1",
			ToolSurface:        assistantwire.ToolSurfaceCompact,
			CollaborationRoles: boolPtr(rolesOn),
		}
		if err := f.store.PutSetting(ctx, "assistant", cfg); err != nil {
			t.Fatal(err)
		}
		return assistant.New(assistant.Options{
			Hub:     node,
			Devices: node.Fleet(),
			Store:   func() assistant.Store { return f.store },
			Modules: kernel.Builtin(),
			Logf:    func(string, ...any) {},
		})
	}

	dispatchToolProps := func(svc *assistant.Service) map[string]json.RawMessage {
		t.Helper()
		raw, _ := json.Marshal(assistantwire.MCPToolsQuery{
			SessionID:            "conv1",
			Assistant:            true,
			WithSOTASurface:      true,
			WithSOTASurfaceScene: true,
		})
		out, ok, err := svc.NodeRequest(ctx, "server", "mcp.tools", raw)
		if err != nil || !ok {
			t.Fatalf("mcp.tools failed: ok=%v err=%v", ok, err)
		}
		reply := out.(map[string]any)
		for _, tool := range reply["tools"].([]proto.Tool) {
			if tool.Name != "task_dispatch" {
				continue
			}
			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			return schema.Properties
		}
		t.Fatal("task_dispatch missing from compact catalog")
		return nil
	}

	callDispatch := func(svc *assistant.Service, args json.RawMessage) proto.ToolResult {
		t.Helper()
		params, _ := json.Marshal(map[string]any{
			"session_id": "conv1",
			"name":       "task_dispatch",
			"args":       args,
			"assistant":  true,
		})
		out, handled, err := svc.NodeRequest(ctx, "server", "mcp.call", params)
		if err != nil || !handled {
			t.Fatalf("mcp.call(task_dispatch) failed: handled=%v err=%v", handled, err)
		}
		return out.(proto.ToolResult)
	}

	resultText := func(res proto.ToolResult) string {
		if len(res.Content) == 0 {
			return ""
		}
		return res.Content[0].Text
	}

	pipelineArgs := json.RawMessage(`{
		"title": "Fix and review",
		"prompt": "Fix the bug in /code/app and review the commit.",
		"machine": "box",
		"cwd": "/code/app",
		"readonly": false,
		"user_requested": true,
		"role_pipeline": {
			"enabled": true,
			"stages": [
				{"role": "@dev", "prompt": "Implement the fix and commit."},
				{"role": "@review", "prompt": "Review the exact commit read-only."}
			]
		}
	}`)

	t.Run("roles_off", func(t *testing.T) {
		svc := newService(false)
		props := dispatchToolProps(svc)
		if _, has := props["role_pipeline"]; has {
			t.Fatalf("role_pipeline leaked into task_dispatch when collaboration_roles is off")
		}
		res := callDispatch(svc, pipelineArgs)
		if !res.IsError || !strings.Contains(resultText(res), "collaboration roles are off") {
			t.Fatalf("expected refusal when collaboration_roles is off, got %+v", res)
		}
	})

	t.Run("roles_on", func(t *testing.T) {
		svc := newService(true)
		props := dispatchToolProps(svc)
		if len(props["role_pipeline"]) == 0 {
			t.Fatalf("task_dispatch missing role_pipeline when collaboration_roles is on")
		}
		res := callDispatch(svc, pipelineArgs)
		if strings.Contains(resultText(res), "collaboration roles are off") {
			t.Fatalf("task_dispatch refused role_pipeline while collaboration_roles is on: %+v", res)
		}
		if res.IsError && strings.Contains(resultText(res), "does not accept") {
			t.Fatalf("task_dispatch rejected role_pipeline field while collaboration_roles is on: %+v", res)
		}
		// Ensure invalid empty stages are rejected directly by DispatchPlan before reaching task_plan.
		badArgs := json.RawMessage(`{
			"title": "Missing stages",
			"prompt": "Do work",
			"readonly": false,
			"user_requested": true,
			"role_pipeline": {"enabled": true, "stages": []}
		}`)
		bad := callDispatch(svc, badArgs)
		if !bad.IsError || !strings.Contains(resultText(bad), "requires explicit stages") {
			t.Fatalf("expected explicit stages error, got %+v", bad)
		}
	})
}
