package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type inboxReadTestHub struct {
	testHub
	inboxConfig json.RawMessage
}

func (*inboxReadTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Locale: "en",
		Assistant: w.Placement{
			MachineID:    "server",
			Machines:     []string{"server", "work-mac"},
			WorkMachines: []string{"work-mac"},
		},
	}, nil
}

func (h *inboxReadTestHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == w.InboxConfigMethod && len(h.inboxConfig) > 0 {
		return h.inboxConfig, nil
	}
	return h.testHub.AppCall(ctx, call)
}

func TestInboxReadToolsPromptDefinitions(t *testing.T) {
	for _, name := range inboxreconcile.ReadToolNames {
		tool := prompts.Tool(name)
		if tool.Name != name || strings.TrimSpace(tool.Description) == "" {
			t.Fatalf("unexpected prompt tool metadata for %s: %+v", name, tool)
		}
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s invalid input schema JSON: %v", name, err)
		}
		if schema["type"] != "object" {
			t.Fatalf("%s schema type = %v, want object", name, schema["type"])
		}
	}
}

func TestInboxReadToolsEndToEndAgentAndVisibility(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	visible := assistant.InboxItem{
		ID:        "visible-1",
		Source:    "github",
		Kind:      "mention",
		Title:     "Review PR #35774",
		Sender:    "Alice",
		Preview:   "Please take a look at the AGY MCP fix",
		Summary:   "PR review requested",
		Tier:      assistant.TierAction,
		Urgent:    true,
		Folder:    "work/reviews",
		Recap:     "Waiting on final check",
		UpdatedAt: now.Add(-5 * time.Minute),
		Last:      "msg-1",
	}
	excludedDM := assistant.InboxItem{
		ID:        "excluded-dm",
		Source:    "lark",
		Kind:      assistant.KindDM,
		Title:     "Private DM",
		Sender:    "PrivateSender",
		Preview:   "Confidential message",
		UpdatedAt: now.Add(-2 * time.Minute),
		Last:      "msg-2",
		Lark:      &assistant.InboxLark{FeedID: "oc_private_dm"},
	}
	visRaw, err := json.Marshal(visible)
	if err != nil {
		t.Fatal(err)
	}
	exclRaw, err := json.Marshal(excludedDM)
	if err != nil {
		t.Fatal(err)
	}
	guestRaw, err := json.Marshal(map[string]any{
		"guest-1": map[string]any{
			"machine_id": "server",
			"tools":      []string{"mail_read", inboxreconcile.ListToolName, inboxreconcile.GetToolName},
			"at":         now.Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tasksRaw, err := json.Marshal([]map[string]any{{
		"id":             "rt-page",
		"page_id":        "page-1",
		"run_machine_id": "server",
		"run_session_id": "page-routine-1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfgRaw, err := json.Marshal(w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{DirectChats: true, Sources: []string{"lark"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	st := &failingReconcileStore{
		items: map[string][]byte{
			visible.ID:    visRaw,
			excludedDM.ID: exclRaw,
		},
		settings: map[string][]byte{
			"assistant":        []byte(`{"machine_id":"server"}`),
			"assistant.guests": guestRaw,
			"assistant.tasks":  tasksRaw,
		},
	}
	svc := assistant.New(assistant.Options{
		Hub:     &inboxReadTestHub{inboxConfig: cfgRaw},
		Store:   func() assistant.Store { return st },
		Devices: mcpTestDevices{machine: "server"},
		Modules: []modapi.Module{},
	})

	mcpTools := func(machine, session string, isAssistant, guest bool, toolSet string) []proto.Tool {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"session_id": session,
			"assistant":  isAssistant,
			"guest":      guest,
			"tool_set":   toolSet,
		})
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := svc.NodeRequest(ctx, machine, "mcp.tools", raw)
		if err != nil || !handled {
			t.Fatalf("mcp.tools(%s,%s): handled=%v err=%v", machine, session, handled, err)
		}
		tools, ok := out.(map[string]any)["tools"].([]proto.Tool)
		if !ok {
			t.Fatalf("mcp.tools(%s,%s): unexpected payload %T", machine, session, out)
		}
		return tools
	}

	mcpCall := func(machine string, payload map[string]any) proto.ToolResult {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := svc.NodeRequest(ctx, machine, "mcp.call", raw)
		if err != nil || !handled {
			t.Fatalf("mcp.call(%s): handled=%v err=%v", machine, handled, err)
		}
		res, ok := out.(proto.ToolResult)
		if !ok {
			t.Fatalf("mcp.call(%s): unexpected output %T", machine, out)
		}
		return res
	}

	hasTool := func(tools []proto.Tool, name string) bool {
		return slices.ContainsFunc(tools, func(tl proto.Tool) bool { return tl.Name == name })
	}

	// 1. Persona-started coding Agent (e.g. Herdr agy) discovers inbox_list & inbox_get, including during early startup (session="").
	for _, sid := range []string{"", "agy-w1-p1"} {
		tools := mcpTools("server", sid, false, false, "")
		if !hasTool(tools, inboxreconcile.ListToolName) || !hasTool(tools, inboxreconcile.GetToolName) {
			t.Fatalf("coding agent (sid=%q) missing inbox read tools", sid)
		}
	}

	// 2. Owner assistant conversation discovers them.
	asstTools := mcpTools("server", "conv-owner", true, false, "")
	if !hasTool(asstTools, inboxreconcile.ListToolName) || !hasTool(asstTools, inboxreconcile.GetToolName) {
		t.Fatal("owner assistant conversation missing inbox read tools")
	}

	// 3. Unauthorized callers must NOT discover inbox_list / inbox_get.
	for _, tc := range []struct {
		name, machine, sid, toolSet string
		asst, guest                 bool
	}{
		{"guest session", "server", "guest-1", "", true, false},
		{"guest hint", "server", "guest-hint", "", false, true},
		{"desktop toolset", "server", "agy-desktop-1", w.ToolSetDesktop, false, false},
		{"work machine agent", "work-mac", "agy-w9-p1", "", false, false},
		{"page routine", "server", "page-routine-1", "", true, false},
	} {
		tools := mcpTools(tc.machine, tc.sid, tc.asst, tc.guest, tc.toolSet)
		if hasTool(tools, inboxreconcile.ListToolName) || hasTool(tools, inboxreconcile.GetToolName) {
			t.Errorf("%s should not discover inbox read tools", tc.name)
		}
	}

	// 4. Coding Agent calls inbox_list: sees visible-1 and never sees excluded-dm.
	listRes := mcpCall("server", map[string]any{
		"session_id": "agy-w1-p1", "assistant": false,
		"name": inboxreconcile.ListToolName, "args": json.RawMessage(`{"status":"open"}`),
	})
	if listRes.IsError || len(listRes.Content) == 0 {
		t.Fatalf("agent inbox_list failed: %+v", listRes)
	}
	listText := listRes.Content[0].Text
	if !strings.Contains(listText, "id=visible-1") || !strings.Contains(listText, "Review PR #35774") {
		t.Fatalf("agent inbox_list missing visible item:\n%s", listText)
	}
	if strings.Contains(listText, "excluded-dm") || strings.Contains(listText, "Confidential") {
		t.Fatalf("agent inbox_list leaked visibility-excluded DM:\n%s", listText)
	}

	// 5. Coding Agent calls inbox_get on visible-1: gets full details.
	getRes := mcpCall("server", map[string]any{
		"session_id": "agy-w1-p1", "assistant": false,
		"name": inboxreconcile.GetToolName, "args": json.RawMessage(`{"id":"visible-1"}`),
	})
	if getRes.IsError || len(getRes.Content) == 0 {
		t.Fatalf("agent inbox_get failed: %+v", getRes)
	}
	getText := getRes.Content[0].Text
	for _, want := range []string{"id: visible-1", "title: Review PR #35774", "folder: work/reviews", "Waiting on final check", "Please take a look at the AGY MCP fix"} {
		if !strings.Contains(getText, want) {
			t.Errorf("inbox_get missing %q:\n%s", want, getText)
		}
	}

	// 6. Coding Agent calls inbox_get on excluded-dm: refused as not found without leaking details.
	exclRes := mcpCall("server", map[string]any{
		"session_id": "agy-w1-p1", "assistant": false,
		"name": inboxreconcile.GetToolName, "args": json.RawMessage(`{"id":"excluded-dm"}`),
	})
	if !exclRes.IsError || len(exclRes.Content) == 0 || !strings.Contains(exclRes.Content[0].Text, "not found") || strings.Contains(exclRes.Content[0].Text, "Confidential") {
		t.Fatalf("excluded-dm should fail as not found: %+v", exclRes)
	}

	// 7. Owner assistant calls inbox_list and inbox_get successfully too.
	asstList := mcpCall("server", map[string]any{
		"session_id": "conv-owner", "assistant": true,
		"name": inboxreconcile.ListToolName, "args": json.RawMessage(`{}`),
	})
	if asstList.IsError || len(asstList.Content) == 0 || !strings.Contains(asstList.Content[0].Text, "id=visible-1") {
		t.Fatalf("assistant inbox_list failed: %+v", asstList)
	}

	// 8. Unauthorized callers refused on mcp.call.
	for _, tc := range []struct {
		name, machine string
		payload       map[string]any
	}{
		{"work machine agent", "work-mac", map[string]any{"session_id": "agy-w9-p1", "assistant": false, "name": inboxreconcile.ListToolName, "args": json.RawMessage(`{}`)}},
		{"guest session", "server", map[string]any{"session_id": "guest-1", "assistant": true, "name": inboxreconcile.ListToolName, "args": json.RawMessage(`{}`)}},
		{"guest hint", "server", map[string]any{"session_id": "guest-hint", "assistant": false, "guest": true, "name": inboxreconcile.GetToolName, "args": json.RawMessage(`{"id":"visible-1"}`)}},
		{"page routine", "server", map[string]any{"session_id": "page-routine-1", "assistant": true, "name": inboxreconcile.ListToolName, "args": json.RawMessage(`{}`)}},
	} {
		res := mcpCall(tc.machine, tc.payload)
		if !res.IsError {
			t.Errorf("%s should be denied on mcp.call, got: %+v", tc.name, res)
		}
	}
}
