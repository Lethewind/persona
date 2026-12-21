//go:build !node_shard || node_larkgate

package node

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkGateRejectsInvalidClientIDBeforePoppingCard(t *testing.T) {
	t.Run("non_uuid_clientId_denied_with_zero_cards_popped", func(t *testing.T) {
		cases := []struct {
			name    string
			command string
		}{
			{
				name:    "messages_non_uuid_string",
				command: `ex POST /conversations/F1/messages '{"text":"hello","clientId":"task-1202-01"}'`,
			},
			{
				name:    "messages_numeric_clientId",
				command: `ex POST /conversations/F1/messages '{"text":"hello","clientId":12345}'`,
			},
			{
				name:    "messages_missing_hyphens_uuid",
				command: `ex POST /conversations/F1/messages '{"text":"hello","clientId":"550e8400e29b41d4a716446655440000"}'`,
			},
			{
				name:    "messages_whitespace_clientId",
				command: `ex POST /conversations/F1/messages '{"text":"hello","clientId":"   "}'`,
			},
			{
				name:    "messages_duplicate_clientId_second_bad",
				command: `ex POST /conversations/F1/messages '{"text":"hello","clientId":"550e8400-e29b-41d4-a716-446655440000","clientId":"bad"}'`,
			},
			{
				name:    "replies_non_uuid",
				command: `ex POST /messages/om_1/replies '{"text":"reply","clientId":"bad-reply-id"}'`,
			},
			{
				name:    "conversation_replies_non_uuid",
				command: `ex POST /conversations/F1/messages/om_1/replies '{"text":"reply","clientId":"bad-reply-id"}'`,
			},
			{
				name:    "scheduled_messages_non_uuid",
				command: `ex POST /conversations/F1/scheduled-messages '{"text":"later","sendAt":"2026-12-03T09:00:00Z","clientId":"sched-1"}'`,
			},
			{
				name:    "videos_non_uuid",
				command: `ex POST /conversations/F1/videos '{"clientId":"vid-1"}'`,
			},
			{
				name:    "voice_non_uuid",
				command: `ex POST /conversations/F1/voice '{"clientId":"voice-1"}'`,
			},
			{
				name:    "image_uploads_non_uuid",
				command: `ex POST /conversations/F1/image-uploads '{"clientId":"img-up-1"}'`,
			},
			{
				name:    "stickers_non_uuid",
				command: `ex POST /conversations/F1/stickers '{"clientId":"sticker-1"}'`,
			},
			{
				name:    "location_non_uuid",
				command: `ex POST /conversations/F1/location '{"clientId":"loc-1"}'`,
			},
			{
				name:    "files_query_non_uuid",
				command: `ex POST /conversations/F1/files --url-query clientId=bad-query-id`,
			},
			{
				name:    "files_query_non_uuid_with_malformed_unrelated_param",
				command: `ex POST '/conversations/F1/files?clientId=bad&note=%zz'`,
			},
			{
				name:    "outbox_delete_non_uuid_path",
				command: `ex DELETE /outbox/task-1202-01`,
			},
			{
				name:    "outbox_retry_non_uuid_path",
				command: `ex POST /outbox/task-1202-01/retry '{}'`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := newLarkEditRig(t, func(ix proto.Interaction) proto.Resolution {
					t.Errorf("approval card unexpectedly popped for %s: %+v", tc.name, ix)
					return proto.Resolution{Allow: boolp(true)}
				})
				cwd := t.TempDir()
				r.processIn(cwd, testThread)
				spec := runLarkEditHook(t, r, cwd, tc.command, nil)
				if spec["permissionDecision"] != "deny" {
					t.Fatalf("%s decision = %#v, want deny", tc.name, spec)
				}
				reason, _ := spec["permissionDecisionReason"].(string)
				if reason != larkInvalidClientIDMsg {
					t.Fatalf("%s reason = %q, want %q", tc.name, reason, larkInvalidClientIDMsg)
				}
				if got := r.cards(); got != 0 {
					t.Fatalf("%s popped %d approval card(s), want 0", tc.name, got)
				}
			})
		}
	})

	t.Run("mcp_gate_tool_rejects_non_uuid_clientId_with_zero_cards", func(t *testing.T) {
		r := newMCPGateProxyRig(t, "/api/v1")
		r.setResolve(func(ix proto.Interaction) proto.Resolution {
			t.Errorf("MCP gate tool unexpectedly popped approval card: %+v", ix)
			return proto.Resolution{Allow: boolp(true)}
		})
		res := r.callMCP("POST", "/conversations/c1/messages", `{"text":"hello","clientId":"task-1202-01"}`)
		text := callText(res)
		if res["is_error"] != true || !strings.Contains(text, larkInvalidClientIDMsg) {
			t.Fatalf("MCP gate invalid clientId = %v (text=%q)", res, text)
		}
		if len(r.askedCards()) != 0 || r.ranCount() != 0 {
			t.Fatalf("MCP gate popped %d cards or ran %d scripts", len(r.askedCards()), r.ranCount())
		}
	})

	t.Run("valid_uuid_omitted_empty_null_and_unrelated_routes_proceed_to_approval", func(t *testing.T) {
		cases := []struct {
			name    string
			command string
		}{
			{
				name:    "messages_omitted_clientId",
				command: `ex POST /conversations/F1/messages '{"text":"hello"}'`,
			},
			{
				name:    "messages_empty_clientId",
				command: `ex POST /conversations/F1/messages '{"text":"hello","clientId":""}'`,
			},
			{
				name:    "messages_null_clientId",
				command: `ex POST /conversations/F1/messages '{"text":"hello","clientId":null}'`,
			},
			{
				name:    "messages_valid_lowercase_uuid",
				command: `ex POST /conversations/F1/messages '{"text":"hello","clientId":"550e8400-e29b-41d4-a716-446655440000"}'`,
			},
			{
				name:    "messages_valid_uppercase_uuid",
				command: `ex POST /conversations/F1/messages '{"text":"hello","clientId":"550E8400-E29B-41D4-A716-446655440000"}'`,
			},
			{
				name:    "replies_valid_uuid",
				command: `ex POST /messages/om_1/replies '{"text":"reply","clientId":"11111111-2222-4333-8444-555555555555"}'`,
			},
			{
				name:    "replies_empty_clientId",
				command: `ex POST /messages/om_1/replies '{"text":"reply","clientId":""}'`,
			},
			{
				name:    "scheduled_messages_valid_uuid",
				command: `ex POST /conversations/F1/scheduled-messages '{"text":"later","clientId":"550e8400-e29b-41d4-a716-446655440000"}'`,
			},
			{
				name:    "videos_valid_uuid",
				command: `ex POST /conversations/F1/videos '{"clientId":"550e8400-e29b-41d4-a716-446655440000"}'`,
			},
			{
				name:    "voice_omitted_clientId",
				command: `ex POST /conversations/F1/voice '{"duration":5}'`,
			},
			{
				name:    "image_uploads_valid_uuid",
				command: `ex POST /conversations/F1/image-uploads '{"clientId":"550e8400-e29b-41d4-a716-446655440000"}'`,
			},
			{
				name:    "stickers_valid_uuid",
				command: `ex POST /conversations/F1/stickers '{"clientId":"550e8400-e29b-41d4-a716-446655440000"}'`,
			},
			{
				name:    "location_valid_uuid",
				command: `ex POST /conversations/F1/location '{"clientId":"550e8400-e29b-41d4-a716-446655440000"}'`,
			},
			{
				name:    "outbox_retry_valid_uuid",
				command: `ex POST /outbox/550e8400-e29b-41d4-a716-446655440000/retry '{}'`,
			},
			{
				name:    "unrelated_announcement_route_allows_non_uuid",
				command: `ex POST /announcement/send '{"title":"notice","clientId":"ann-1202"}'`,
			},
			{
				name:    "unrelated_agent_sessions_route_allows_non_uuid",
				command: `ex POST /agent-sessions/s1 '{"clientId":"sess-custom-id"}'`,
			},
			{
				name:    "unrelated_patch_messages_allows_non_uuid",
				command: `ex PATCH /messages/om_1 '{"clientId":"patch-non-uuid"}'`,
			},
			{
				name:    "openapi_uuid_field_untouched",
				command: `ex POST /conversations/F1/messages '{"text":"hello","uuid":"custom-openapi-id-1"}'`,
			},
			{
				name:    "dynamic_var_clientId_in_body_not_rejected_as_invalid_uuid",
				command: `ex POST /conversations/F1/messages "{\"text\":\"hello\",\"clientId\":\"$CID\"}"`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := newLarkEditRig(t, func(ix proto.Interaction) proto.Resolution {
					return proto.Resolution{Allow: boolp(true)}
				})
				cwd := t.TempDir()
				r.processIn(cwd, testThread)
				spec := runLarkEditHook(t, r, cwd, tc.command, nil)
				if spec["permissionDecision"] != "allow" {
					t.Fatalf("%s decision = %#v, want allow", tc.name, spec)
				}
				if got := r.cards(); got != 1 {
					t.Fatalf("%s popped %d cards, want 1", tc.name, got)
				}
			})
		}
	})

	t.Run("get_read_dynamic_query_and_file_body_do_not_trigger_clientId_error", func(t *testing.T) {
		// GET read with non-UUID clientId query must not trigger clientId write rejection.
		r := newLarkEditRig(t, func(ix proto.Interaction) proto.Resolution {
			t.Errorf("GET read unexpectedly popped card: %+v", ix)
			return proto.Resolution{Allow: boolp(true)}
		})
		cwd := t.TempDir()
		r.processIn(cwd, testThread)
		if spec := runLarkEditHook(t, r, cwd, `ex GET '/conversations/F1/messages?clientId=bad'`, nil); spec["permissionDecision"] != "allow" {
			t.Fatalf("GET messages with clientId query = %#v, want allow", spec)
		}

		// Dynamic query $(uuidgen) is handled by queryUnknown, not clientId UUID format error.
		spec := runLarkEditHook(t, r, cwd, `ex POST /conversations/F1/files --url-query "clientId=$(uuidgen)"`, nil)
		if reason, _ := spec["permissionDecisionReason"].(string); reason == larkInvalidClientIDMsg {
			t.Fatalf("dynamic query $(uuidgen) falsely triggered clientId error: %#v", spec)
		}

		// @file body is not inspected as inline JSON clientId.
		msgFile := filepath.Join(cwd, "body.json")
		if err := os.WriteFile(msgFile, []byte(`{"text":"from file","clientId":"non-uuid-in-file"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		r2 := newLarkEditRig(t, func(ix proto.Interaction) proto.Resolution {
			return proto.Resolution{Allow: boolp(true)}
		})
		r2.processIn(cwd, testThread)
		if spec := runLarkEditHook(t, r2, cwd, `ex POST /conversations/F1/messages @`+msgFile, nil); spec["permissionDecision"] != "allow" || r2.cards() != 1 {
			t.Fatalf("@file body = %#v (cards=%d), want allow with 1 card", spec, r2.cards())
		}
	})

	t.Run("configured_deny_rule_still_precedes_clientId_check", func(t *testing.T) {
		forbid := proto.LarkRule{Method: http.MethodPost, Path: "/conversations/*/messages", Action: "deny"}
		r := newLarkEditRig(t, func(ix proto.Interaction) proto.Resolution {
			t.Fatal("denied route popped card")
			return proto.Resolution{Allow: boolp(true)}
		}, forbid)
		cwd := t.TempDir()
		r.processIn(cwd, testThread)
		spec := runLarkEditHook(t, r, cwd, `ex POST /conversations/F1/messages '{"text":"hello","clientId":"bad"}'`, nil)
		reason, _ := spec["permissionDecisionReason"].(string)
		if spec["permissionDecision"] != "deny" || reason == larkInvalidClientIDMsg {
			t.Fatalf("configured deny rule = %#v, want configured deny reason", spec)
		}
	})
}
