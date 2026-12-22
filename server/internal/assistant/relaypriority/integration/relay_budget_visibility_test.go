package integration_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestConversationRelayBudgetMatchesReceiverExpandAccess(t *testing.T) {
	for _, tc := range []struct {
		name       string
		denyExpand bool
	}{
		{name: "receiver with expand_event keeps compact summary"},
		{name: "receiver without expand_event receives complete text", denyExpand: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newPriorityRelayStore()
			const mainID, leadID = "main-conv", "lead-conv"
			st.seedSetting("assistant", map[string]any{
				"machine_id": "server",
				"main":       mainID,
				"leaders":    []string{leadID},
			})
			rule := assistantwire.ToolVisibilityRule{}
			if tc.denyExpand {
				rule.Denylist = []string{assistantwire.ExpandEventTool}
			}
			st.seedSetting("assistant.tool_visibility", assistantwire.ToolVisibilityPolicies{
				Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{assistantwire.ToolRoleMain: rule},
			})
			svc, hub := newPriorityRelayService(st,
				proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
				proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Direction Lead"},
			)

			long := "Complete relay opening\n" + strings.Repeat("technical detail 0123456789\n", 400) + "\nFinal implementation step"
			res := callConversationSend(t, svc, leadID, map[string]any{"id": mainID, "text": long})
			if res.IsError {
				t.Fatalf("conversation_send failed: %+v", res)
			}
			sends := hub.snapshotSends()
			if len(sends) != 1 {
				t.Fatalf("delivered %d messages, want 1", len(sends))
			}
			text := sends[0].Text
			if tc.denyExpand {
				if len(text) > 5<<10 || !utf8.ValidString(text) || strings.Contains(text, long) || strings.Contains(text, "Final implementation step") || strings.Contains(text, `"event_id"`) || !strings.Contains(text, "…") {
					t.Fatalf("receiver without expand_event got an unbounded or invalid fallback: %d bytes", len(text))
				}
				return
			}
			if strings.Contains(text, long) || strings.Contains(text, "Final implementation step") || !strings.Contains(text, `"event_id"`) || !strings.Contains(text, "expand_event") {
				t.Fatalf("receiver with expand_event lost the existing compact summary: %d bytes", len(text))
			}
		})
	}
}
