package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/app"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const testBotSecretsKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestConformance(t *testing.T) {
	t.Setenv("PERSONA_EXTENSION_DATA", t.TempDir())
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatalf("manifest schema validation failed: %v", err)
	}
	exttest.Check(t, manifest, exttest.Serve(t, program()))
}

func TestMCPToolsConformance(t *testing.T) {
	t.Setenv("PERSONA_EXTENSION_DATA", t.TempDir())
	exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program()))
}

func TestMultiBotLifecycleReceiptsAndSealing(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("PERSONA_EXTENSION_DATA", dataDir)
	svc := app.New(version, manifest)
	prog := svc.Program()

	initParams := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: app.ExtensionID, Version: version, DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: testBotSecretsKey},
		},
	}
	ctx := context.Background()
	if _, err := prog.Init(ctx, initParams, nil); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	mcpHandler := prog.Namespaces[ext.MCPToolsNamespace]

	// 1. Describe + Do for Bot #1 (non-secret metadata via MCP tool).
	descRaw, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: "feishubots_upsert_bot",
		Args:         wire.MCPToolArguments(`{"bot_id":"oncall-bot","name":"Oncall Bot"}`),
	})
	descRes, err := mcpHandler(ctx, "describe", descRaw)
	if err != nil {
		t.Fatalf("describe failed: %v", err)
	}
	if d, ok := descRes.(wire.MCPToolDescribeResult); !ok || d.Summary == "" {
		t.Fatalf("unexpected describe result: %#v", descRes)
	}

	do1Raw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "req-1",
		Args: wire.MCPToolArguments(`{
			"bot_id": "oncall-bot",
			"name": "Oncall Bot",
			"enabled": false,
			"app_id": "cli_oncall_1",
			"system_prompt": "You are an SRE oncall triage specialist.",
			"route_mode": "per_thread",
			"permit_mode": "ask_owner",
			"default_shadow": true,
			"meeting_auto_join": true,
			"meeting_title_keywords": ["复盘", "Postmortem"],
			"meeting_qa_enabled": true,
			"meeting_wake_keywords": ["小助", "helper"],
			"meeting_qa_cooldown_sec": 12,
			"meeting_space": "meeting-room",
			"meeting_launcher": "fast-launcher",
			"meeting_model": "fast-model",
			"meeting_effort": "low"
		}`),
	})
	firstRes, err := mcpHandler(ctx, "do", do1Raw)
	if err != nil {
		t.Fatalf("upsert oncall-bot failed: %v", err)
	}

	// Replaying the exact same request_id + args returns cached result.
	replayRes, err := mcpHandler(ctx, "do", do1Raw)
	if err != nil {
		t.Fatalf("exact replay failed: %v", err)
	}
	if replayRes.(wire.MCPToolCallResult).Text != firstRes.(wire.MCPToolCallResult).Text {
		t.Fatalf("replay returned different result")
	}

	// Reusing the same request_id with DIFFERENT args must return conflict.
	conflictRaw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "req-1",
		Args:         wire.MCPToolArguments(`{"bot_id":"different-bot","name":"Other"}`),
	})
	if _, err := mcpHandler(ctx, "do", conflictRaw); err == nil {
		t.Fatal("expected conflict error when reusing request_id with different args")
	}

	// A failed write must NOT record a receipt; retrying the same request_id must still execute and fail cleanly.
	failJoinRaw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_join_meeting",
		RequestID:    "req-fail-1",
		Args:         wire.MCPToolArguments(`{"bot_id":"missing-bot","meeting_no":"123456789"}`),
	})
	if _, err := mcpHandler(ctx, "do", failJoinRaw); err == nil {
		t.Fatal("expected first call to fail")
	}
	if _, err := mcpHandler(ctx, "do", failJoinRaw); err == nil {
		t.Fatal("expected retried failed request_id to fail again rather than returning fake success")
	}

	// 2. Save sealed App Secret via declarative UI action (never via MCP tool args).
	uiRes, err := prog.UI[app.ExtensionID].Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: app.ExtensionID,
			Action:       "save_bot",
			Values: map[string]string{
				"bot_id":        "oncall-bot",
				"app_id":        "cli_oncall_1",
				"app_secret":    "sec_secret_should_not_leak",
				"system_prompt": "You are an SRE oncall triage specialist.",
			},
		},
	})
	if err != nil || strings.Contains(uiRes.Toast, "失败") {
		t.Fatalf("UI save_bot with secret failed: %+v, %v", uiRes, err)
	}

	// 3. Do for Bot #2 (Architecture Review Bot with different prompt and new_each isolation).
	do2Raw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "req-2",
		Args: wire.MCPToolArguments(`{
			"bot_id": "review-bot",
			"name": "Review Bot",
			"enabled": false,
			"app_id": "cli_review_2",
			"system_prompt": "You are a strict architecture reviewer.",
			"route_mode": "new_each",
			"permit_mode": "owner_only"
		}`),
	})
	if _, err := mcpHandler(ctx, "do", do2Raw); err != nil {
		t.Fatalf("upsert review-bot failed: %v", err)
	}

	// 4. Add wildcard L2.5 triage rule to Bot #1.
	ruleRaw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_set_rule",
		RequestID:    "req-3",
		Args: wire.MCPToolArguments(`{
			"bot_id": "oncall-bot",
			"rule_id": "dynamic-oncall",
			"chat_id": "*",
			"chat_name_pattern": "(?i)oncall",
			"chat_exclude_pattern": "(?i)\\[solved\\]",
			"mode": "triage",
			"trigger_on_join": true,
			"cooldown_sec": 180
		}`),
	})
	if _, err := mcpHandler(ctx, "do", ruleRaw); err != nil {
		t.Fatalf("set rule failed: %v", err)
	}

	// 5. Read list via mcp_tools.call and verify both bots present and secrets redacted.
	listRaw, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         wire.MCPToolArguments(`{}`),
	})
	res, err := mcpHandler(ctx, "call", listRaw)
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	listText := res.(wire.MCPToolCallResult).Text
	if strings.Contains(listText, "sec_secret_should_not_leak") {
		t.Fatalf("secret leaked in output: %s", listText)
	}
	if !strings.Contains(listText, "oncall-bot") || !strings.Contains(listText, "review-bot") || !strings.Contains(listText, "dynamic-oncall") {
		t.Fatalf("missing expected bots/rules in list output: %s", listText)
	}
	for _, want := range []string{`"qa_enabled": true`, `"小助"`, `"qa_cooldown_sec": 12`, `"meeting-room"`, `"fast-launcher"`, `"fast-model"`, `"low"`} {
		if !strings.Contains(listText, want) {
			t.Fatalf("expected meeting Q&A field %s in feishubots_list output: %s", want, listText)
		}
	}

	// Verify UI action rejects invalid meeting_qa_cooldown_sec and saves valid Q&A fields.
	badUIRes, err := prog.UI[app.ExtensionID].Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: app.ExtensionID,
			Action:       "save_bot",
			Values: map[string]string{
				"bot_id":                  "review-bot",
				"meeting_qa_cooldown_sec": "not-a-number",
			},
		},
	})
	if err != nil || !strings.Contains(badUIRes.Toast, "失败") {
		t.Fatalf("expected UI validation error for non-integer cooldown, got %+v, %v", badUIRes, err)
	}
	goodUIRes, err := prog.UI[app.ExtensionID].Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: app.ExtensionID,
			Action:       "save_bot",
			Values: map[string]string{
				"bot_id":                  "review-bot",
				"meeting_qa_enabled":      "true",
				"meeting_wake_keywords":   "reviewer, 评审助手",
				"meeting_qa_cooldown_sec": "15",
				"meeting_space":           "rev-space",
				"meeting_launcher":        "rev-launcher",
				"meeting_model":           "rev-model",
				"meeting_effort":          "minimal",
			},
		},
	})
	if err != nil || strings.Contains(goodUIRes.Toast, "失败") {
		t.Fatalf("UI save_bot with meeting Q&A fields failed: %+v, %v", goodUIRes, err)
	}

	// 6. Render declarative UI page and validate against Persona's View schema.
	view, err := prog.UI[app.ExtensionID].Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: app.ExtensionID}})
	if err != nil {
		t.Fatalf("ui render failed: %v", err)
	}
	viewJSON, _ := json.Marshal(view)
	if err := exttest.CheckView(viewJSON, false); err != nil {
		t.Fatalf("CheckView failed: %v", err)
	}

	// 7. Execute scheduled meeting auto-join runner cleanly.
	if _, err := prog.Schedules["meeting-auto-join"](ctx, nil, wire.ScheduleRunParams{
		Contribution: "meeting-auto-join",
		Run:          "20261222T013000Z-test01",
		Attempt:      1,
	}); err != nil {
		t.Fatalf("schedule run failed: %v", err)
	}
}
