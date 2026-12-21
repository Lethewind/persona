package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestMCPDecisionSchemaAdmission(t *testing.T) {
	node := grouptest.Inventory("server", "conv1")
	f := newEvidenceFixture(t, nil, "")
	svc := assistant.New(assistant.Options{Hub: node, Devices: node.Fleet(), Store: func() assistant.Store { return f.store }, Modules: kernel.Builtin(), Logf: func(string, ...any) {}})
	listed, handled, err := svc.NodeRequest(t.Context(), "server", "mcp.tools", json.RawMessage(`{"session_id":"conv1","assistant":true}`))
	if err != nil || !handled {
		t.Fatalf("discovery failed: %v", err)
	}
	var current string
	for _, tool := range listed.(map[string]any)["tools"].([]proto.Tool) {
		if tool.Name == "ask_user" {
			current = toolschema.Fingerprint(toolschema.Portable(tool.InputSchema))
		}
	}
	if current == "" {
		t.Fatal("ask_user missing from discovery")
	}
	sota := toolschema.Fingerprint(toolschema.Portable(prompts.SOTATool("ask_user", "en").InputSchema))
	old := toolschema.Fingerprint([]byte(`{"type":"object"}`))
	for _, tc := range []struct {
		name, hash, rec string
		accepted, retry bool
	}{
		{"unknown", "", "Proceed", false, false},
		{"current", current, "Proceed", false, false},
		{"surface", sota, "Proceed", false, false},
		{"stale", old, "Proceed", true, false},
		{"required", old, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"client_schema_hash": old, "why_owner": "irreversible", "wait": false, "questions": []any{map[string]any{"question": "Continue the rollout?", "recommend": tc.rec, "options": []map[string]string{{"label": "Proceed"}, {"label": "Pause"}}}}}
			raw, _ := json.Marshal(map[string]any{"name": "ask_user", "session_id": "conv1", "assistant": true, "args": args, "client_schema_hash": tc.hash, "client_schema_sota": tc.name == "surface"})
			out, handled, err := svc.NodeRequest(t.Context(), "server", "mcp.call", raw)
			result, ok := out.(proto.ToolResult)
			if err != nil || !handled || !ok {
				t.Fatalf("request failed: %v, handled %v, result %T", err, handled, out)
			}
			if result.IsError == tc.accepted || (result.ErrorKind == toolschema.Outdated) != tc.retry {
				t.Fatalf("kind %q: %s", result.ErrorKind, resultText(result))
			}
			if !tc.accepted && !tc.retry && !strings.Contains(resultText(result), "prior_decision") {
				t.Fatalf("wrong rejection: %s", resultText(result))
			}
		})
	}
}
