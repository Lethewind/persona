package proto

import (
	"testing"
	"time"
)

func TestAutonomousApprovalEligible(t *testing.T) {
	allowed := []struct {
		name string
		ix   Interaction
	}{
		{"message_send_enabled_bot_sender", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{
				{Key: "larkcli:bot", Identity: OutboundIdentityBot},
				{Key: "plugone:user", Identity: OutboundIdentityUser},
			},
			DefaultSender: "larkcli:bot",
		}},
		{"mail_send", Interaction{Kind: IxPermission, ToolName: "mail_send"}},
		{"feishu_send", Interaction{Kind: IxPermission, ToolName: "mcp__feishu__send_message"}},
		{"computer_run", Interaction{Kind: IxPermission, ToolName: "computer_run"}},
		{"persona_settings", Interaction{Kind: IxPermission, ToolName: "persona_settings"}},
		{"mcp_prefixed_settings", Interaction{Kind: IxPermission, ToolName: "mcp__persona__persona_settings"}},
	}
	for _, tc := range allowed {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if !AutonomousApprovalEligible(tc.ix) {
				t.Fatalf("expected AutonomousApprovalEligible=true for %+v", tc.ix)
			}
		})
	}

	denied := []struct {
		name string
		ix   Interaction
	}{
		{"empty_kind", Interaction{ToolName: "message_send"}},
		{"plan_kind", Interaction{Kind: IxPlan, ToolName: "plan"}},
		{"question_kind", Interaction{Kind: IxQuestion, ToolName: "ask_user"}},
		{"elicitation_kind", Interaction{Kind: IxElicitation, ToolName: "mcp__auth__login"}},
		{"empty_tool", Interaction{Kind: IxPermission}},
		{"secret_flag", Interaction{Kind: IxPermission, ToolName: "message_send", Secret: true}},
		{"private_flag", Interaction{Kind: IxPermission, ToolName: "message_send", Private: true}},
		{"fields_form", Interaction{Kind: IxPermission, ToolName: "persona_settings", Fields: []Field{{Key: "password", Secret: true}}}},
		{"elicitation_payload", Interaction{Kind: IxPermission, ToolName: "mcp__ext__write", Elicitation: &Elicitation{}}},
		{"owner_proposal", Interaction{Kind: IxPermission, ToolName: "confirm_outbound", OwnerProposal: true}},
		{"decision_in_person", Interaction{Kind: IxPermission, ToolName: "computer_run", DecisionClass: DecisionInPerson}},
		{"secret_run", Interaction{Kind: IxPermission, ToolName: SecretRunTool}},
		{"mcp_secret_run", Interaction{Kind: IxPermission, ToolName: "mcp__persona__" + SecretRunTool}},
		{"legacy_mcp_secret_run", Interaction{Kind: IxPermission, ToolName: "mcp__" + legacyMCPServer + "__" + SecretRunTool}},
		{"secret_handoff", Interaction{Kind: IxPermission, ToolName: SecretHandoffTool}},
		{"command_input", Interaction{Kind: IxPermission, ToolName: CommandInputTool}},
		{"secret_store", Interaction{Kind: IxPermission, ToolName: "secret_store"}},
		{"personal_unlock", Interaction{Kind: IxPermission, ToolName: "personal_unlock"}},
		{"auth_relay", Interaction{Kind: IxPermission, ToolName: "auth_relay"}},
		{"ask_user", Interaction{Kind: IxPermission, ToolName: "ask_user"}},
		{"ui_confirm", Interaction{Kind: IxPermission, ToolName: "ui_confirm"}},
		{"urgent_call", Interaction{Kind: IxPermission, ToolName: "urgent_call"}},
		{"sender_options_empty_default", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{{Key: "plugone:user", Identity: OutboundIdentityUser}},
		}},
		{"sender_options_disabled_bot_default", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{
				{Key: "larkcli:bot", Identity: OutboundIdentityBot, Disabled: true},
				{Key: "plugone:user", Identity: OutboundIdentityUser},
			},
			DefaultSender: "larkcli:bot",
		}},
		{"sender_options_unmatched_default", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{{Key: "larkcli:bot", Identity: OutboundIdentityBot}},
			DefaultSender: "other:bot",
		}},
		{"sender_options_user_default", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{{Key: "larkcli:user", Identity: OutboundIdentityUser}},
			DefaultSender: "larkcli:user",
		}},
		{"sender_options_unknown_identity", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{{Key: "custom:x"}},
			DefaultSender: "custom:x",
		}},
		{"message_send_empty_sender_options", Interaction{
			Kind: IxPermission, ToolName: "message_send",
		}},
		{"message_send_mcp_empty_sender_options", Interaction{
			Kind: IxPermission, ToolName: "mcp__persona__message_send",
		}},
		{"message_send_dot_upper_empty_sender_options", Interaction{
			Kind: IxPermission, ToolName: "Persona.Message_Send",
		}},
		{"sender_options_duplicate_key_disabled_and_enabled_bot", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{
				{Key: "larkcli:bot", Identity: OutboundIdentityBot, Disabled: true},
				{Key: "larkcli:bot", Identity: OutboundIdentityBot},
			},
			DefaultSender: "larkcli:bot",
		}},
		{"sender_options_duplicate_key_user_and_enabled_bot", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{
				{Key: "larkcli:bot", Identity: OutboundIdentityUser},
				{Key: "larkcli:bot", Identity: OutboundIdentityBot},
			},
			DefaultSender: "larkcli:bot",
		}},
		{"sender_options_enabled_bot_invite_default", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{
				{Key: "larkcli:bot", Identity: OutboundIdentityBot, Disabled: true},
				{Key: "larkcli:bot_invite", Identity: OutboundIdentityBot},
			},
			DefaultSender: "larkcli:bot_invite",
		}},
		{"sender_options_bare_bot_invite_default", Interaction{
			Kind: IxPermission, ToolName: "message_send",
			SenderOptions: []SenderOption{
				{Key: "bot_invite", Identity: OutboundIdentityBot},
			},
			DefaultSender: "bot_invite",
		}},
	}
	for _, tc := range denied {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			if AutonomousApprovalEligible(tc.ix) {
				t.Fatalf("expected AutonomousApprovalEligible=false for %+v", tc.ix)
			}
		})
	}
}

func TestAutonomousAllowed(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	yes := true
	no := false
	ix := Interaction{
		Kind:      IxPermission,
		ToolName:  "mail_send",
		ExpiresAt: now.Add(5 * time.Minute),
	}
	validRes := Resolution{
		Allow:      &yes,
		AnsweredBy: AnsweredByAssistant,
		Reason:     "autonomous",
	}
	if !AutonomousAllowed(ix, validRes, now) {
		t.Fatal("expected valid fresh autonomous resolution to be allowed")
	}
	if validRes.UserAllowed() {
		t.Fatal("autonomous manager-attributed resolution must NEVER satisfy UserAllowed")
	}

	// No ExpiresAt is also accepted when otherwise valid.
	noExp := ix
	noExp.ExpiresAt = time.Time{}
	if !AutonomousAllowed(noExp, validRes, now) {
		t.Fatal("expected zero ExpiresAt to be accepted for valid autonomous resolution")
	}

	// Expired interaction is rejected.
	expired := ix
	expired.ExpiresAt = now.Add(-time.Second)
	if AutonomousAllowed(expired, validRes, now) {
		t.Fatal("expired interaction must be rejected")
	}

	// Bad resolutions are rejected.
	for name, r := range map[string]Resolution{
		"user_attributed": {Allow: &yes, Reason: "autonomous"},
		"wrong_reason":    {Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "supervisor: autonomous"},
		"empty_reason":    {Allow: &yes, AnsweredBy: AnsweredByAssistant},
		"allow_nil":       {AnsweredBy: AnsweredByAssistant, Reason: "autonomous"},
		"allow_false":     {Allow: &no, AnsweredBy: AnsweredByAssistant, Reason: "autonomous"},
		"cancelled":       {Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous", Cancel: true},
		"dismissed":       {Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous", Dismiss: true},
		"late":            {Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous", Late: true},
		"remembered":      {Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous", Remembered: true},
		"bot_invite_sel":  {Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous", SelectedSender: "larkcli:bot_invite"},
	} {
		t.Run("bad_resolution_"+name, func(t *testing.T) {
			if AutonomousAllowed(ix, r, now) {
				t.Fatalf("expected AutonomousAllowed=false for %s: %+v", name, r)
			}
		})
	}

	// Private / secret / DecisionInPerson interaction must reject even validRes.
	for name, badIx := range map[string]Interaction{
		"private":            {Kind: IxPermission, ToolName: "mail_send", Private: true, ExpiresAt: now.Add(time.Minute)},
		"secret":             {Kind: IxPermission, ToolName: "mail_send", Secret: true, ExpiresAt: now.Add(time.Minute)},
		"decision_in_person": {Kind: IxPermission, ToolName: "computer_run", DecisionClass: DecisionInPerson, ExpiresAt: now.Add(time.Minute)},
		"owner_proposal":     {Kind: IxPermission, ToolName: "confirm_outbound", OwnerProposal: true, ExpiresAt: now.Add(time.Minute)},
		"bot_invite_default": {
			Kind: IxPermission, ToolName: "message_send", ExpiresAt: now.Add(time.Minute),
			SenderOptions: []SenderOption{{Key: "larkcli:bot_invite", Identity: OutboundIdentityBot}},
			DefaultSender: "larkcli:bot_invite",
		},
	} {
		t.Run("bad_ix_"+name, func(t *testing.T) {
			if AutonomousAllowed(badIx, validRes, now) {
				t.Fatalf("expected AutonomousAllowed=false for %s", name)
			}
		})
	}

	for _, tc := range []struct {
		key  SenderKey
		want bool
	}{
		{"larkcli:bot_invite", true},
		{"LARKCLI:BOT_INVITE", true},
		{"bot_invite", true},
		{"larkcli:bot_invite:extra", true},
		{"larkcli:bot", false},
		{"larkcli:user", false},
		{"", false},
	} {
		if got := IsBotInviteSenderKey(tc.key); got != tc.want {
			t.Errorf("IsBotInviteSenderKey(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
}
