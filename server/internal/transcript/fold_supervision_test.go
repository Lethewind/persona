package transcript

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSideConversationMarkerSurvivesTranscriptParsing(t *testing.T) {
	text := prompts.RenderSideConversation("Can you explain the unrelated change?")
	for _, peer := range []bool{false, true} {
		line := map[string]any{"type": "user", "uuid": "synthetic-user", "timestamp": "2026-11-01T12:00:00Z", "message": map[string]any{"role": "user", "content": text}}
		if peer {
			line["origin"] = map[string]any{"kind": "peer", "name": "Persona", "body": text}
		}
		raw, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		items := ParseLine(1, raw, &Meta{})
		found := false
		for _, item := range items {
			found = found || strings.Contains(item.Text, "<persona-side-conversation />")
		}
		if !found {
			t.Fatalf("side provenance stripped (peer=%v): %+v", peer, items)
		}
	}
}

func TestFoldPreservesSupervisionVisibility(t *testing.T) {
	cases := []struct {
		name, tool, input, result string
		failed, visible           bool
	}{
		{"notification", "mcp__persona__notify_user", `{}`, "Notification sent.", false, true},
		{"question", "mcp__persona__ask_user", `{}`, "The user answered.", false, true},
		{"urgent-call", "mcp__persona__urgent_call", `{}`, "Urgent alert sent.", false, true},
		{"explicit", "mcp__persona__supervision_finish", `{"visibility":"user"}`, `{"visibility":"user","summary":"Decision needed."}`, false, true},
		{"downgraded-promoted-silent", "mcp__persona__supervision_finish", `{"visibility":"silent"}`, `{"downgraded":true,"level":"user","noop":true,"ok":true,"reason":"already_visible","requested_visibility":"silent","summary":"Already notified.","visibility":"user"}`, false, true},
		{"failed-silent", "mcp__persona__supervision_finish", `{"visibility":"silent"}`, `{"visibility":"silent"}`, true, false},
		{"invalid-disposition", "mcp__persona__supervision_finish", `{"visibility":"user"}`, `not JSON`, false, false},
		{"failed", "mcp__persona__notify_user", `{}`, "Not sent.", true, false},
		{"accepted-review", "mcp__persona__task_review", `{"verdict":"accepted"}`, "Accepted.", false, true},
		{"internal-accepted-review", "mcp__persona__task_review", `{"verdict":"accepted"}`, `{"background":true,"message":"Accepted."}`, false, false},
		{"user-check-accepted-review", "mcp__persona__task_review", `{"verdict":"accepted","user_check":true}`, `{"background":true,"message":"Accepted."}`, false, true},
		{"legacy-notification", "mcp__" + compat.MCPServer + "__notify_user", `{}`, "Notification sent.", false, true},
		{"legacy-question", "mcp__" + compat.MCPServer + "__ask_user", `{}`, "The user answered.", false, true},
		{"legacy-explicit", "mcp__" + compat.MCPServer + "__supervision_finish", `{}`, `{"visibility":"user"}`, false, true},
		{"legacy-accepted-review", "mcp__" + compat.MCPServer + "__task_review", `{"verdict":"accepted"}`, "Accepted.", false, true},
		{"legacy-failed", "mcp__" + compat.MCPServer + "__notify_user", `{}`, "Not sent.", true, false},
		{"agy-notification", "mcp_persona_notify_user", `{}`, "Notification sent.", false, true},
		{"agy-scoped-notification", "mcp_persona_0c671287_notify_user", `{}`, "Notification sent.", false, true},
		{"agy-scoped-finish", "mcp_persona_55a1c59d_supervision_finish", `{"visibility":"user"}`, `{"visibility":"user"}`, false, true},
		{"agy-wrapped-user-finish", "mcp_persona_supervision_finish", `{"visibility":"user"}`, "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n{\"visibility\":\"user\"}", false, true},
		{"agy-wrapped-failed-silent", "mcp_persona_supervision_finish", `{"visibility":"silent"}`, "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n{\"visibility\":\"silent\"}", true, false},
		{"plain-created-at-not-stripped", "mcp_persona_supervision_finish", `{"visibility":"user"}`, "Created At: yesterday\n{\"visibility\":\"user\"}", false, false},
		{"agy-legacy-scoped-review", "mcp_" + compat.MCPServer + "_0c671287_task_review", `{"verdict":"accepted"}`, "Accepted.", false, true},
		{"agy-other-server", "mcp_persona_other_notify_user", `{}`, "Not a Persona notification.", false, false},
		{"decision-review", "task_review", `{"verdict":"needs_user"}`, "Decision card sent.", false, true},
		{"rework", "task_review", `{"verdict":"rework"}`, "Sent back.", false, false},
		{"wrapped-question", "persona_tool_call", `{"name":"ask_user","arguments":{}}`, "The user answered.", false, true},
		{"wrapped-explicit-finish", "mcp__persona__persona_call", `{"name":"supervision_finish","arguments":{"visibility":"user"}}`, `{"visibility":"user"}`, false, true},
		{"wrapped-user-check", "mcp__persona__persona_tool_call", `{"name":"task_review","arguments":{"verdict":"accepted","user_check":true}}`, `{"background":true}`, false, true},
		{"wrapped-owner-escalation", "persona_call", `{"name":"ask_escalate","arguments":{}}`, "The user is asked now.", false, true},
		{"wrapped-internal-escalation", "persona_call", `{"name":"ask_escalate","arguments":{}}`, `{"background":true}`, false, false},
		{"malformed-wrapper", "persona_tool_call", `{"name":"ask_user","arguments":[]}`, "The user answered.", false, false},
		{"foreign-wrapper", "mcp__example__persona_tool_call", `{"name":"ask_user","arguments":{}}`, "The user answered.", false, false},
		{"other-server-notification", "mcp__example__notify_user", `{}`, "Not a Persona notification.", false, false},
		{"other-server-disposition", "mcp__example__supervision_finish", `{"visibility":"silent"}`, `{"visibility":"silent"}`, false, false},
		{"ask-escalate-owner", "mcp__persona__ask_escalate", `{"interaction_id":"ix_1","reason":"Owner decision"}`, "The user is asked now, with your reason and recommendation.", false, true},
		{"ask-escalate-task-owner", "mcp__persona__ask_escalate", `{"todo_id":"t_1","why_owner":"only_owner_knows","reason":"Owner decision"}`, "The user is asked now: 1 card(s) of task t_1 went to them as one, with your reason and recommendation.", false, true},
		{"ask-escalate-task-low-distraction", "mcp__persona__ask_escalate", `{"todo_id":"t_1","why_owner":"priority","reason":"Priority choice"}`, `Low-distraction mode is on and this is not the user's alone (why_owner "priority", no p0): 1 card(s) of task t_1 went to their Needs you list and briefing without a push, with your reason and recommendation.`, false, true},
		{"ask-escalate-internal-structured-chain", "mcp__persona__ask_escalate", `{"interaction_id":"ix_1","reason":"Need lead"}`, `{"background":true,"message":"The card went one level up its custody chain, to main."}`, false, false},
		{"ask-escalate-internal-structured-minimal", "mcp__persona__ask_escalate", `{"interaction_id":"ix_1","reason":"Need lead"}`, `{"background":true}`, false, false},
		{"ask-escalate-internal-structured-space-climb", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Need space lead"}`, `{"background":true,"message":"1 card(s) of task t_1 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters."}`, false, false},
		{"ask-escalate-internal-legacy-chain", "mcp__persona__ask_escalate", `{"interaction_id":"ix_1","reason":"Need lead"}`, "The card went one level up its custody chain, to main.", false, false},
		{"ask-escalate-internal-legacy-space-climb", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Need space lead"}`, "2 card(s) of task t_1 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.", false, false},
		{"ask-escalate-internal-agy-wrapped-space-climb", "mcp_persona_ask_escalate", `{"todo_id":"t_1","reason":"Need space lead"}`, "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n{\"background\":true,\"message\":\"1 card(s) of task t_1 went one level up, to lead-ops, with your reason; the owner is not asked.\"}", false, false},
		{"ask-escalate-background-false-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"background":false,"message":"The user is asked now."}`, false, true},
		{"ask-escalate-error-field-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"background":true,"error":"owner escalation failed"}`, false, true},
		{"ask-escalate-unknown-field-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"background":true,"message":"climbed","extra":1}`, false, true},
		{"ask-escalate-duplicate-key-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"background":false,"background":true}`, false, true},
		{"ask-escalate-duplicate-message-key-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"background":true,"message":"a","message":"b"}`, false, true},
		{"ask-escalate-escaped-duplicate-key-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"background":true,"back\u0067round":false}`, false, true},
		{"ask-escalate-trailing-second-json-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"background":true}{"x":1}`, false, true},
		{"ask-escalate-missing-background-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"message":"1 card(s) of task t_1 went one level up, to lead-ops, with your reason; the owner is not asked."}`, false, true},
		{"ask-escalate-non-string-message-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"background":true,"message":123}`, false, true},
		{"ask-escalate-non-object-json-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `[{"background":true}]`, false, true},
		{"ask-escalate-trailing-garbage-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, `{"background":true} The user is asked now.`, false, true},
		{"ask-escalate-legacy-chain-empty-target-fail-closed", "mcp__persona__ask_escalate", `{"interaction_id":"ix_1","reason":"Owner decision"}`, "The card went one level up its custody chain, to .", false, true},
		{"ask-escalate-legacy-chain-leading-newline-fail-closed", "mcp__persona__ask_escalate", `{"interaction_id":"ix_1","reason":"Owner decision"}`, "\nThe card went one level up its custody chain, to main.", false, true},
		{"ask-escalate-legacy-chain-trailing-newline-fail-closed", "mcp__persona__ask_escalate", `{"interaction_id":"ix_1","reason":"Owner decision"}`, "The card went one level up its custody chain, to main.\n", false, true},
		{"ask-escalate-legacy-chain-appended-text-fail-closed", "mcp__persona__ask_escalate", `{"interaction_id":"ix_1","reason":"Owner decision"}`, "The card went one level up its custody chain, to main. The user is asked now.", false, true},
		{"ask-escalate-legacy-chain-newline-fail-closed", "mcp__persona__ask_escalate", `{"interaction_id":"ix_1","reason":"Owner decision"}`, "The card went one level up its custody chain, to main.\nThe user is asked now.", false, true},
		{"ask-escalate-legacy-space-leading-newline-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, "\n1 card(s) of task t_1 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.", false, true},
		{"ask-escalate-legacy-space-trailing-newline-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, "1 card(s) of task t_1 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.\n", false, true},
		{"ask-escalate-legacy-space-appended-text-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, "1 card(s) of task t_1 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters. The user is asked now.", false, true},
		{"ask-escalate-legacy-space-newline-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, "1 card(s) of task t_1 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.\nThe user is asked now.", false, true},
		{"ask-escalate-legacy-space-empty-target-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, "1 card(s) of task t_1 went one level up, to , with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.", false, true},
		{"ask-escalate-unanchored-prose-fail-closed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Owner decision"}`, "Escalated to owner (note: the owner is not asked phrase inside prose).", false, true},
		{"ask-escalate-failed", "mcp__persona__ask_escalate", `{"todo_id":"t_1","reason":"Retry"}`, "task t_1 has no card waiting", true, false},
		{"other-tool", "Read", `{}`, "Synthetic file.", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{
				{ID: "thought", Seq: 1, Kind: proto.KindThinking, Text: "Checking this supervision signal."},
				{ID: "call", Seq: 2, Kind: proto.KindToolUse, ToolUseID: "call-example", ToolName: tc.tool, ToolInput: json.RawMessage(tc.input)},
				{ID: "result", Seq: 3, Kind: proto.KindToolResult, ToolUseID: "call-example", Text: tc.result, IsError: tc.failed},
			}
			folded := FoldWork(items)
			preserveNotification := !tc.failed && supervisionToolName(tc.tool) == "notify_user"
			if preserveNotification {
				if len(folded) != 3 || folded[1].ID != "call" || folded[2].ID != "result" || string(folded[1].ToolInput) != tc.input {
					t.Fatalf("successful notification payload must survive history folding: %+v", folded)
				}
				if !HasUserVisibleAction(folded) {
					t.Fatalf("preserved notification lost promotion: %+v", folded)
				}
			} else if len(folded) != 1 || folded[0].Fold == nil || folded[0].Fold.SupervisionUser != tc.visible {
				t.Fatalf("folded visibility: %+v, want %v", folded, tc.visible)
			}
			if len(items) != 3 || items[2].Text != tc.result {
				t.Fatal("folding discarded the audit transcript")
			}
		})
	}
}

func TestFoldKeepsNotificationContentWhileFoldingOtherWork(t *testing.T) {
	items := []proto.Item{
		{ID: "thought-before", Seq: 1, Kind: proto.KindThinking, Text: "Checking the result."},
		{ID: "read-before", Seq: 2, Kind: proto.KindToolUse, ToolUseID: "read-before", ToolName: "Read"},
		{ID: "read-before-result", Seq: 3, Kind: proto.KindToolResult, ToolUseID: "read-before", Text: "Synthetic source."},
		{ID: "notify", Seq: 4, Kind: proto.KindToolUse, ToolUseID: "notify", ToolName: "mcp__persona__persona_call", ToolInput: json.RawMessage(`{"name":"notify_user","arguments":{"title":"Release ready","body":"All checks passed."}}`)},
		{ID: "notify-result", Seq: 5, Kind: proto.KindToolResult, ToolUseID: "notify", Text: "Notification sent."},
		{ID: "thought-after", Seq: 6, Kind: proto.KindThinking, Text: "Recording the result."},
		{ID: "read-after", Seq: 7, Kind: proto.KindToolUse, ToolUseID: "read-after", ToolName: "Read"},
		{ID: "read-after-result", Seq: 8, Kind: proto.KindToolResult, ToolUseID: "read-after", Text: "Synthetic result."},
	}
	folded := FoldWork(items)
	if len(folded) != 4 || folded[0].Kind != proto.KindFold || folded[3].Kind != proto.KindFold {
		t.Fatalf("unrelated work must stay folded around the notification: %+v", folded)
	}
	if folded[1].ID != "notify" || string(folded[1].ToolInput) != string(items[3].ToolInput) || folded[2].ID != "notify-result" {
		t.Fatalf("notification content was not retained: %+v", folded)
	}
	failed := append([]proto.Item(nil), items...)
	failed[4].IsError = true
	failedFold := FoldWork(failed)
	if len(failedFold) != 1 || failedFold[0].Kind != proto.KindFold {
		t.Fatalf("a failed notification needs no visible content card: %+v", failedFold)
	}
}

func TestFoldPluginNotificationContent(t *testing.T) {
	for _, tc := range []struct {
		name, tool string
		preserve   bool
	}{
		{name: "persona-plugin", tool: "mcp__plugin_persona__notify_user", preserve: true},
		{name: "legacy-persona-plugin", tool: "mcp__plugin_" + compat.MCPServer + "__notify_user", preserve: true},
		{name: "unrelated-plugin", tool: "mcp__plugin_example__notify_user", preserve: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{
				{ID: "thought", Seq: 1, Kind: proto.KindThinking, Text: "Checking the result."},
				{ID: "notify", Seq: 2, Kind: proto.KindToolUse, ToolUseID: "notify", ToolName: tc.tool, ToolInput: json.RawMessage(`{"title":"Release ready","body":"All checks passed."}`)},
				{ID: "notify-result", Seq: 3, Kind: proto.KindToolResult, ToolUseID: "notify", Text: "Notification sent."},
			}
			folded := FoldWork(items)
			if !tc.preserve {
				if len(folded) != 1 || folded[0].Fold == nil || folded[0].Fold.SupervisionUser {
					t.Fatalf("an unrelated plugin notification must fold without promotion: %+v", folded)
				}
				return
			}
			if len(folded) != 3 || folded[1].ID != "notify" || string(folded[1].ToolInput) != string(items[1].ToolInput) || folded[2].ID != "notify-result" {
				t.Fatalf("plugin notification content must survive history folding: %+v", folded)
			}
			if !HasUserVisibleAction(folded) {
				t.Fatalf("preserved plugin notification lost promotion: %+v", folded)
			}
		})
	}
}

func TestFoldRetainsSilentFinishAlongsideAReply(t *testing.T) {
	const agyWrappedSilent = "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n{\"level\":\"triage\",\"summary\":\"All quiet.\",\"visibility\":\"silent\"}"
	for _, tc := range []struct {
		name, tool, receipt, reply string
	}{
		{"canonical", "mcp__persona__supervision_finish", `{"visibility":"silent"}`, "The example build passed."},
		{"agy-scoped", "mcp_persona_55a1c59d_supervision_finish", `{"visibility":"silent"}`, "The example build passed."},
		{"agy-wrapped-headers", "mcp_persona_supervision_finish", agyWrappedSilent, "OK"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{
				{ID: "thought", Seq: 1, Kind: proto.KindThinking},
				{ID: "call", Seq: 2, Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: tc.tool,
					ToolInput: json.RawMessage(`{"visibility":"user"}`)},
				{ID: "result", Seq: 3, Kind: proto.KindToolResult, ToolUseID: "finish", Text: tc.receipt},
				{ID: "reply", Seq: 4, Kind: proto.KindText, Role: "assistant", Text: tc.reply},
			}
			for _, fold := range []func([]proto.Item) []proto.Item{FoldWork, FoldWorkLatest} {
				page := fold(items)
				if len(page) != len(items) || page[1].ID != "call" || page[2].ID != "result" || page[3].ID != "reply" {
					t.Fatalf("silent disposition and reply must survive transit together: %+v", page)
				}
			}
		})
	}
}

func TestCompletedSilentSupervisionRound(t *testing.T) {
	input := proto.Item{Role: "user", Kind: proto.KindText, Text: prompts.MessageSourceText("Check the work", &proto.MessageSource{Kind: proto.SourceSupervision})}
	finish := proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp__persona__supervision_finish"}
	receipt := proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"silent","summary":"Handled."}`}
	close := proto.Item{Kind: "turn_duration", TS: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{name: "successful silent", items: []proto.Item{input, finish, receipt, close}, want: true},
		{name: "successful wrapped silent", items: []proto.Item{
			input, {Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp_persona_00cafe01_persona_tool_call",
				ToolInput: json.RawMessage(`{"name":"supervision_finish","arguments":{"visibility":"silent"}}`)}, receipt, close,
		}, want: true},
		{name: "ordinary reply remains inside the quiet round", items: []proto.Item{input, finish, receipt, {Role: "assistant", Kind: proto.KindText, Text: "Notes retained in Background activity."}, close}, want: true},
		{name: "silent receipt with closing hint and the required closing line folds", items: []proto.Item{
			input, finish,
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"silent","summary":"Checked.","level":"triage","hint":"Now output one short closing sentence."}`},
			{Role: "assistant", Kind: proto.KindText, Text: "Checked the task and everything looks fine."},
			close,
		}, want: true},
		{name: "silent round with several localized closing sentences still folds", items: []proto.Item{
			input, finish,
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"silent","summary":"已核查任务，运行正常。","level":"triage","hint":"Now output one short closing sentence, in the same language as the summary."}`},
			{Role: "assistant", Kind: proto.KindText, Text: "已核查该任务，当前运行正常。后续如有关键变化我会再同步。"},
			close,
		}, want: true},
		{name: "agy wrapped silent receipt with fallback OK reply", items: []proto.Item{
			input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp_persona_supervision_finish"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n{\"level\":\"triage\",\"summary\":\"Handled.\",\"visibility\":\"silent\"}"},
			{Role: "assistant", Kind: proto.KindText, Text: "OK"},
			close,
		}, want: true},
		{name: "agy wrapped user finish stays visible", items: []proto.Item{
			input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp_persona_supervision_finish"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n{\"visibility\":\"user\"}"},
			{Role: "assistant", Kind: proto.KindText, Text: "Needs your decision."},
			close,
		}, want: false},
		{name: "plain text Created At does not forge a silent receipt", items: []proto.Item{
			input,
			finish,
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: "Created At: yesterday\n{\"visibility\":\"silent\"}"},
			{Role: "assistant", Kind: proto.KindText, Text: "OK"},
			close,
		}, want: false},
		{name: "direct user input", items: []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Check the work"}, finish, receipt, close}},
		{name: "ordinary no-op receipt is not a silent disposition", items: []proto.Item{input, finish, {Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"ok":true,"noop":true,"message":"End normally."}`}, close}},
		{name: "downgraded promoted-silent receipt stays visible and never folds silently", items: []proto.Item{input, finish, {Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"downgraded":true,"level":"user","noop":true,"ok":true,"reason":"already_visible","requested_visibility":"silent","summary":"Already notified.","visibility":"user"}`}, close}},
		{name: "failed receipt", items: []proto.Item{input, finish, {Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"silent"}`, IsError: true}, close}},
		{name: "malformed receipt", items: []proto.Item{input, finish, {Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `not JSON`}, close}},
		{name: "unpaired receipt", items: []proto.Item{input, finish, {Role: "user", Kind: proto.KindToolResult, ToolUseID: "another-call", Text: `{"visibility":"silent"}`}, close}},
		{name: "empty tool use id is not a pair", items: []proto.Item{input, {Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__supervision_finish"}, {Role: "user", Kind: proto.KindToolResult, Text: `{"visibility":"silent"}`}, close}},
		{name: "other server receipt", items: []proto.Item{input, {Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp__example__supervision_finish"}, receipt, close}},
		{name: "notification promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "notify", ToolName: "notify_user"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "notify", Text: "sent"}, finish, receipt, close}},
		{name: "question promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "ask", ToolName: "ask_user"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "ask", Text: "answered"}, finish, receipt, close}},
		{name: "owner ask_escalate promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "The user is asked now, with your reason and recommendation."}, finish, receipt, close}},
		{name: "owner task ask_escalate promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "The user is asked now: 1 card(s) of task t_1 went to them as one, with your reason and recommendation."}, finish, receipt, close}},
		{name: "owner ask_escalate low-distraction promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "The card is in the user's Needs you list and briefing without a push, with your reason and recommendation."}, finish, receipt, close}},
		{name: "owner task ask_escalate low-distraction promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `Low-distraction mode is on and this is not the user's alone (why_owner "priority", no p0): 1 card(s) of task t_1 went to their Needs you list and briefing without a push, with your reason and recommendation.`}, finish, receipt, close}},
		{name: "internal structured custody-chain ask_escalate stays silent", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `{"background":true,"message":"The card went one level up its custody chain, to main."}`}, finish, receipt, close}, want: true},
		{name: "internal structured space-chain climbTaskAsks stays silent", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `{"background":true,"message":"1 card(s) of task todo_42 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters."}`}, finish, receipt, close}, want: true},
		{name: "internal legacy custody-chain ask_escalate stays silent", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "The card went one level up its custody chain, to main."}, finish, receipt, close}, want: true},
		{name: "internal legacy space-chain climbTaskAsks stays silent", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "2 card(s) of task todo_42 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters."}, finish, receipt, close}, want: true},
		{name: "agy wrapped internal space-chain climbTaskAsks stays silent", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp_persona_ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n1 card(s) of task todo_42 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters."}, finish, receipt, close}, want: true},
		{name: "fail-closed background false ask_escalate promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `{"background":false,"message":"1 card(s) of task todo_42 went one level up, to lead-ops, with your reason; the owner is not asked."}`}, finish, receipt, close}},
		{name: "fail-closed mixed error field ask_escalate promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `{"background":true,"error":"owner escalation failed"}`}, finish, receipt, close}},
		{name: "fail-closed duplicate background key ask_escalate promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `{"background":false,"background":true}`}, finish, receipt, close}},
		{name: "fail-closed duplicate message key ask_escalate promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `{"background":true,"message":"a","message":"b"}`}, finish, receipt, close}},
		{name: "fail-closed escaped duplicate key ask_escalate promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `{"background":true,"back\u0067round":false}`}, finish, receipt, close}},
		{name: "fail-closed trailing second json value ask_escalate promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `{"background":true}{"x":1}`}, finish, receipt, close}},
		{name: "fail-closed trailing token json ask_escalate promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `{"background":true} {"error":"owner escalation failed"}`}, finish, receipt, close}},
		{name: "fail-closed non-object json ask_escalate promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: `[{"background":true}]`}, finish, receipt, close}},
		{name: "fail-closed legacy space-chain leading newline promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "\n1 card(s) of task todo_42 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters."}, finish, receipt, close}},
		{name: "fail-closed legacy space-chain trailing newline promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "1 card(s) of task todo_42 went one level up, to lead-ops, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.\n"}, finish, receipt, close}},
		{name: "fail-closed legacy standalone chain leading newline promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "\nThe card went one level up its custody chain, to main."}, finish, receipt, close}},
		{name: "fail-closed legacy standalone chain trailing newline promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "The card went one level up its custody chain, to main.\n"}, finish, receipt, close}},
		{name: "fail-closed legacy space-chain with appended owner text promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "1 card(s) of task todo_42 went one level up, to lead-ops, with your reason; the owner is not asked. The user is asked now."}, finish, receipt, close}},
		{name: "fail-closed legacy standalone chain with appended owner text promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "The card went one level up its custody chain, to main. The user is asked now."}, finish, receipt, close}},
		{name: "fail-closed legacy standalone chain empty target promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "The card went one level up its custody chain, to ."}, finish, receipt, close}},
		{name: "fail-closed unanchored ask_escalate text promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "esc", ToolName: "mcp__persona__ask_escalate"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "esc", Text: "The user is asked now; note that the owner is not asked in other cases."}, finish, receipt, close}},
		{name: "accepted review promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"accepted"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: "accepted"}, finish, receipt, close}},
		{name: "internal accepted review stays silent", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"accepted"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: `{"background":true,"message":"accepted"}`}, finish, receipt, close}, want: true},
		{name: "user-check accepted review promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"accepted","user_check":true}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: `{"background":true,"message":"accepted"}`}, finish, receipt, close}},
		{name: "needs-user review promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"needs_user"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: "card sent"}, finish, receipt, close}},
		{name: "needs-user review promotion even with a malformed background marker", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"needs_user"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: `{"background":true,"message":"card sent"}`}, finish, receipt, close}},
		{name: "rework is not a user promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"rework"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: "returned"}, finish, receipt, close}, want: true},
		{name: "parked without escalation is not a user promotion", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"parked"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: "parked until next week"}, finish, receipt, close}, want: true},
		{name: "parked review escalated to owner promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(`{"verdict":"parked"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: "was NOT parked. The owner was asked whether to postpone it."}, finish, receipt, close}},
		{name: "rework review escalated to owner promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(`{"verdict":"rework"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: "Rework cap exceeded; task waits for the user."}, finish, receipt, close}},
		{name: "rework review escalated json promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"rework"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: `{"needs_user":true,"verdict":"needs_user"}`}, finish, receipt, close}},
		{name: "folded owner alert attempt promotes", items: []proto.Item{input,
			{Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 2, OwnerAlert: proto.FoldOwnerAlertAttempt}}, finish, receipt, close}},
		{name: "folded parked review escalation via FoldWork promotes", items: FoldWork([]proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: input.Text},
			{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(`{"verdict":"parked"}`)},
			{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: "The owner was asked whether to postpone it."},
			{ID: "f1", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp__persona__supervision_finish"},
			{ID: "fr1", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: receipt.Text},
			{ID: "a1", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Asked the owner to confirm postponement."},
			close,
		})},
		{name: "explicit user finish", items: []proto.Item{input, finish, {Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"user"}`}, close}},
		{name: "folded promotion", items: []proto.Item{input, {Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{SupervisionUser: true}}, finish, receipt, close}},
		{name: "item promotion", items: []proto.Item{input, {Role: "assistant", Kind: proto.KindThinking, SupervisionUser: true}, finish, receipt, close}},
		{name: "injected user promotion", items: []proto.Item{{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Level: "user"}, Source: &proto.MessageSource{Kind: proto.SourceSupervision}}, finish, receipt, close}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompletedSilentSupervisionRound(tc.items); got != tc.want {
				t.Fatalf("CompletedSilentSupervisionRound = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStripToolResultTimestampHeaders(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{
			"4-line duplicate headers",
			"Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n{\"visibility\":\"silent\"}",
			`{"visibility":"silent"}`,
		},
		{
			"2-line crlf with immediate Output",
			"Created At: 2026-11-23T09:10:40.123Z\r\nCompleted At: 2026-11-23T09:10:44.456Z\r\nOutput:\r\n{\"visibility\":\"silent\"}",
			`{"visibility":"silent"}`,
		},
		{
			"ordinary Created At untouched",
			"Created At: 2026-11-23\nCompleted At: 2026-11-23\nhello",
			"Created At: 2026-11-23\nCompleted At: 2026-11-23\nhello",
		},
		{
			"single Created At untouched",
			"Created At: 2026-11-23T16:10:40+08:00\nhello",
			"Created At: 2026-11-23T16:10:40+08:00\nhello",
		},
		{
			"non-leading timestamps untouched",
			"Note:\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nhello",
			"Note:\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nhello",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripToolResultTimestampHeaders(tc.input); got != tc.want {
				t.Fatalf("StripToolResultTimestampHeaders(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestFoldPreservesOwnerAlertAttemptOnFailedCalls(t *testing.T) {
	cases := []struct {
		name  string
		tool  string
		input string
		res   string
		isErr bool
		want  bool
	}{
		{"failed notify_user", "mcp__persona__notify_user", `{}`, "delivery failed", true, true},
		{"failed ask_user", "mcp__persona__ask_user", `{}`, "delivery failed", true, true},
		{"failed urgent_call", "mcp__persona__urgent_call", `{}`, "delivery failed", true, true},
		{"failed task_review needs_user", "mcp__persona__task_review", `{"verdict":"needs_user"}`, "failed", true, true},
		{"failed task_review accepted user_check", "mcp__persona__task_review", `{"verdict":"accepted","user_check":true}`, "failed", true, true},
		{"failed task_review accepted", "mcp__persona__task_review", `{"verdict":"accepted"}`, "failed", true, true},
		{"internal accepted task_review ok", "mcp__persona__task_review", `{"verdict":"accepted"}`, `{"background":true}`, false, false},
		{"failed ask_escalate", "mcp__persona__ask_escalate", `{}`, "failed", true, true},
		{"internal ask_escalate ok", "mcp__persona__ask_escalate", `{}`, `{"background":true}`, false, false},
		{"failed supervision_finish user", "mcp__persona__supervision_finish", `{"visibility":"user"}`, "failed", true, true},
		{"silent supervision_finish", "mcp__persona__supervision_finish", `{"visibility":"silent"}`, `{"visibility":"silent"}`, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{
				{ID: "thought", Seq: 1, Kind: proto.KindThinking, Text: "Checking owner-facing tool."},
				{ID: "call", Seq: 2, Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: tc.tool, ToolInput: json.RawMessage(tc.input)},
				{ID: "res", Seq: 3, Kind: proto.KindToolResult, ToolUseID: "c1", Text: tc.res, IsError: tc.isErr},
			}
			if got := HasOwnerAlertAttempt(items); got != tc.want {
				t.Fatalf("HasOwnerAlertAttempt(unfolded) = %v, want %v", got, tc.want)
			}
			folded := FoldWork(items)
			if got := HasOwnerAlertAttempt(folded); got != tc.want {
				t.Fatalf("HasOwnerAlertAttempt(folded) = %v, want %v (folded=%+v)", got, tc.want, folded)
			}
		})
	}
}

func TestClippedDispatcherAndReusedToolIDFailVisible(t *testing.T) {
	// R06: clipped persona_tool_call envelope (zz_persona_clipped) and incomplete Stored must fail visible.
	clippedDispatcher := []proto.Item{
		{ID: "c1", Seq: 1, Kind: proto.KindToolUse, ToolUseID: "d1", ToolName: "mcp__persona__persona_tool_call",
			ToolInput: json.RawMessage(`{"name":"ask_user","arguments":{},"zz_persona_clipped":{"note":"clipped"}}`)},
		{ID: "r1", Seq: 2, Kind: proto.KindToolResult, ToolUseID: "d1", Text: "failed", IsError: true},
	}
	if !HasOwnerAlertAttempt(clippedDispatcher) {
		t.Fatal("R06: clipped persona_tool_call envelope bypassed HasOwnerAlertAttempt")
	}
	incompleteDispatcher := []proto.Item{
		{ID: "c1", Seq: 1, Kind: proto.KindToolUse, ToolUseID: "d2", ToolName: "persona.persona_tool_call",
			ToolInput: json.RawMessage(`{"name":"read_file","arguments":{}}`), Stored: &proto.StoredItem{Complete: false}},
	}
	if !HasOwnerAlertAttempt(incompleteDispatcher) {
		t.Fatal("R06: incomplete Stored persona_tool_call bypassed HasOwnerAlertAttempt")
	}

	// R19: reused ToolUseID across calls cannot borrow a later call's internal receipt.
	reused := []proto.Item{
		{ID: "c1", Seq: 1, Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "mcp__persona__ask_escalate"},
		{ID: "r1", Seq: 2, Kind: proto.KindToolResult, ToolUseID: "t1", Text: "escalate failed", IsError: true},
		{ID: "c2", Seq: 3, Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "mcp__persona__ask_escalate"},
		{ID: "r2", Seq: 4, Kind: proto.KindToolResult, ToolUseID: "t1", Text: `{"background":true}`},
	}
	if !HasOwnerAlertAttempt(reused) {
		t.Fatal("R19: failed ask_escalate borrowed later call's background receipt via reused ToolUseID")
	}
	reusedUnpaired := []proto.Item{
		{ID: "c1", Seq: 1, Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "mcp__persona__ask_escalate"},
		{ID: "c2", Seq: 2, Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "mcp__persona__ask_escalate"},
		{ID: "r2", Seq: 3, Kind: proto.KindToolResult, ToolUseID: "t1", Text: `{"background":true}`},
	}
	if !HasOwnerAlertAttempt(reusedUnpaired) {
		t.Fatal("R19: unpaired ask_escalate borrowed later call's background receipt via reused ToolUseID")
	}
}
