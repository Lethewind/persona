package autonomy

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMessageSendSenderAllowsAutonomous(t *testing.T) {
	botEnabled := proto.SenderOption{Key: "larkcli:bot", Label: "Bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot}
	botDisabled := proto.SenderOption{Key: "larkcli:bot", Label: "Bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot, Disabled: true}
	botInviteEnabled := proto.SenderOption{Key: "larkcli:bot_invite", Label: "Invite bot & send as bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot}
	userEnabled := proto.SenderOption{Key: "plugone:user", Label: "Me", Connector: "plugone", Identity: proto.OutboundIdentityUser}
	larkUserEnabled := proto.SenderOption{Key: "larkcli:user", Label: "Me", Connector: "larkcli", Identity: proto.OutboundIdentityUser}
	unknownIdentity := proto.SenderOption{Key: "custom:sender", Label: "Custom", Connector: "custom", Identity: ""}

	cases := []struct {
		name          string
		identity      string
		options       []proto.SenderOption
		defaultSender proto.SenderKey
		want          bool
	}{
		{
			name:          "empty_identity_enabled_bot",
			identity:      "",
			options:       []proto.SenderOption{botEnabled},
			defaultSender: "larkcli:bot",
			want:          true,
		},
		{
			name:          "bot_identity_enabled_bot",
			identity:      "bot",
			options:       []proto.SenderOption{botEnabled},
			defaultSender: "larkcli:bot",
			want:          true,
		},
		{
			name:          "bot_identity_case_insensitive",
			identity:      " BOT ",
			options:       []proto.SenderOption{botEnabled, userEnabled},
			defaultSender: "larkcli:bot",
			want:          true,
		},
		{
			name:          "user_identity_always_denied_even_with_bot_option",
			identity:      "user",
			options:       []proto.SenderOption{botEnabled, larkUserEnabled},
			defaultSender: "larkcli:bot",
			want:          false,
		},
		{
			name:          "user_identity_upper_always_denied",
			identity:      "USER",
			options:       []proto.SenderOption{botEnabled},
			defaultSender: "larkcli:bot",
			want:          false,
		},
		{
			name:          "unknown_identity_denied",
			identity:      "delegate",
			options:       []proto.SenderOption{botEnabled},
			defaultSender: "larkcli:bot",
			want:          false,
		},
		{
			name:          "disabled_bot_with_enabled_user_denied",
			identity:      "bot",
			options:       []proto.SenderOption{botDisabled, userEnabled},
			defaultSender: "larkcli:bot",
			want:          false,
		},
		{
			name:          "empty_default_sender_denied",
			identity:      "bot",
			options:       []proto.SenderOption{userEnabled},
			defaultSender: "",
			want:          false,
		},
		{
			name:          "whitespace_default_sender_denied",
			identity:      "bot",
			options:       []proto.SenderOption{botEnabled},
			defaultSender: "   ",
			want:          false,
		},
		{
			name:          "padded_default_sender_denied",
			identity:      "bot",
			options:       []proto.SenderOption{botEnabled},
			defaultSender: " larkcli:bot ",
			want:          false,
		},
		{
			name:          "unmatched_default_sender_denied",
			identity:      "bot",
			options:       []proto.SenderOption{botEnabled},
			defaultSender: "other:bot",
			want:          false,
		},
		{
			name:          "enabled_user_default_denied",
			identity:      "bot",
			options:       []proto.SenderOption{larkUserEnabled},
			defaultSender: "larkcli:user",
			want:          false,
		},
		{
			name:          "unknown_option_identity_denied",
			identity:      "bot",
			options:       []proto.SenderOption{unknownIdentity},
			defaultSender: "custom:sender",
			want:          false,
		},
		{
			name:          "empty_options_denied",
			identity:      "bot",
			options:       nil,
			defaultSender: "larkcli:bot",
			want:          false,
		},
		{
			name:          "duplicate_key_disabled_and_enabled_bot_denied",
			identity:      "bot",
			options:       []proto.SenderOption{botDisabled, botEnabled},
			defaultSender: "larkcli:bot",
			want:          false,
		},
		{
			name:          "duplicate_key_user_and_enabled_bot_denied",
			identity:      "bot",
			options:       []proto.SenderOption{{Key: "larkcli:bot", Identity: proto.OutboundIdentityUser}, botEnabled},
			defaultSender: "larkcli:bot",
			want:          false,
		},
		{
			name:          "duplicate_key_two_enabled_bots_denied",
			identity:      "bot",
			options:       []proto.SenderOption{botEnabled, botEnabled},
			defaultSender: "larkcli:bot",
			want:          false,
		},
		{
			name:          "enabled_bot_invite_default_denied",
			identity:      "bot",
			options:       []proto.SenderOption{botDisabled, botInviteEnabled},
			defaultSender: "larkcli:bot_invite",
			want:          false,
		},
		{
			name:          "disabled_bot_with_enabled_bot_invite_denied",
			identity:      "bot",
			options:       []proto.SenderOption{botDisabled, botInviteEnabled, larkUserEnabled},
			defaultSender: "larkcli:bot",
			want:          false,
		},
		{
			name:          "bot_invite_identity_denied",
			identity:      "bot_invite",
			options:       []proto.SenderOption{botInviteEnabled},
			defaultSender: "larkcli:bot_invite",
			want:          false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MessageSendSenderAllowsAutonomous(tc.identity, tc.options, tc.defaultSender); got != tc.want {
				t.Fatalf("MessageSendSenderAllowsAutonomous(%q, %+v, %q) = %v, want %v",
					tc.identity, tc.options, tc.defaultSender, got, tc.want)
			}
		})
	}
}

func TestAllCardGatesEnforceOutboundSenderGuard(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext("autonomous", "srv", "main-1").WithRoles(true, false, false, false))
	untrustedGuest := EvaluateCaller(NewCallerContext("autonomous", "srv", "guest-1").WithGuest(true).WithRoles(true, false, false, false))

	botEnabled := proto.SenderOption{Key: "larkcli:bot", Label: "Bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot}
	botDisabled := proto.SenderOption{Key: "larkcli:bot", Label: "Bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot, Disabled: true}
	botInviteEnabled := proto.SenderOption{Key: "larkcli:bot_invite", Label: "Invite bot & send as bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot}
	userEnabled := proto.SenderOption{Key: "plugone:user", Label: "Me", Connector: "plugone", Identity: proto.OutboundIdentityUser}
	unknownOpt := proto.SenderOption{Key: "custom:x", Label: "Custom", Connector: "custom"}

	runAllGates := func(caller TrustDecision, ix proto.Interaction, priv func() bool) map[string]GateDecision {
		return map[string]GateDecision{
			"prepared": EvaluatePreparedCard(caller, ix, priv, defaultRoutineCommandRisk),
			"hub":      EvaluateHubCard(caller, ix, false, priv),
			"agent":    EvaluateAgentCard(caller, ix, false, priv),
		}
	}

	allowedCases := []struct {
		name     string
		ix       proto.Interaction
		wantKind assistantwire.AutonomousActionKind
	}{
		{
			name: "message_send_enabled_bot_only",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{botEnabled},
				DefaultSender: "larkcli:bot",
			},
			wantKind: assistantwire.AutonomousActionOutboundMessage,
		},
		{
			name: "message_send_enabled_bot_with_enabled_user",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{botEnabled, userEnabled},
				DefaultSender: "larkcli:bot",
			},
			wantKind: assistantwire.AutonomousActionOutboundMessage,
		},
		{
			name: "non_message_send_with_enabled_bot_sender_options",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "confirm_outbound", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{botEnabled, userEnabled},
				DefaultSender: "larkcli:bot",
			},
			wantKind: assistantwire.AutonomousActionOutboundMessage,
		},
		{
			name: "non_message_send_without_sender_options_mail_send",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mail_send", OutwardWrite: true,
				ToolInput: json.RawMessage(`{"account_id":"work","to":[{"email":"alice@example.com"}]}`),
			},
			wantKind: assistantwire.AutonomousActionOutboundMail,
		},
		{
			name: "non_message_send_without_sender_options_github_comment",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mcp__github__create_comment", OutwardWrite: true,
				ToolInput: json.RawMessage(`{"repo":"nwverse/persona","body":"LGTM"}`),
			},
			wantKind: assistantwire.AutonomousActionExtensionWrite,
		},
		{
			name: "non_message_send_without_sender_options_schedule_followup",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "schedule_followup",
				ToolInput: json.RawMessage(`{"action":"create","task":{"title":"Check"}}`),
			},
			wantKind: assistantwire.AutonomousActionScheduleFollowup,
		},
	}

	for _, tc := range allowedCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			for gateName, dec := range runAllGates(trustedMain, tc.ix, privacy(false)) {
				if !dec.Allowed() || dec.ActionKind() != tc.wantKind {
					t.Errorf("%s: got allowed=%v kind=%q reason=%q, want allowed=true kind=%q",
						gateName, dec.Allowed(), dec.ActionKind(), dec.Reason(), tc.wantKind)
				}
			}
		})
	}

	deniedCases := []struct {
		name       string
		ix         proto.Interaction
		wantReason string
	}{
		{
			name: "message_send_disabled_bot_with_enabled_user",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{botDisabled, userEnabled},
				DefaultSender: "larkcli:bot",
			},
			wantReason: "outbound_sender_unavailable",
		},
		{
			name: "message_send_empty_default_sender",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{userEnabled},
				DefaultSender: "",
			},
			wantReason: "outbound_sender_selection_required",
		},
		{
			name: "message_send_unmatched_default_sender",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{botEnabled},
				DefaultSender: "missing:bot",
			},
			wantReason: "outbound_sender_unavailable",
		},
		{
			name: "message_send_enabled_user_default",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{userEnabled},
				DefaultSender: "plugone:user",
			},
			wantReason: "outbound_user_identity_owner_approval_required",
		},
		{
			name: "message_send_unknown_identity_option",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{unknownOpt},
				DefaultSender: "custom:x",
			},
			wantReason: "outbound_user_identity_owner_approval_required",
		},
		{
			name: "message_send_empty_sender_options",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
			},
			wantReason: "outbound_sender_unverified",
		},
		{
			name: "message_send_mcp_prefixed_empty_sender_options",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mcp__persona__message_send", OutwardWrite: true,
			},
			wantReason: "outbound_sender_unverified",
		},
		{
			name: "message_send_dot_prefixed_upper_empty_sender_options",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Persona.Message_Send", OutwardWrite: true,
			},
			wantReason: "outbound_sender_unverified",
		},
		{
			name: "non_message_send_with_user_sender_option_denied",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "confirm_outbound", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{userEnabled},
				DefaultSender: "plugone:user",
			},
			wantReason: "outbound_user_identity_owner_approval_required",
		},
		{
			name: "non_message_send_with_disabled_bot_sender_option_denied",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "confirm_outbound", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{botDisabled, userEnabled},
				DefaultSender: "larkcli:bot",
			},
			wantReason: "outbound_sender_unavailable",
		},
		{
			name: "duplicate_sender_key_denied_fail_closed",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{botDisabled, botEnabled},
				DefaultSender: "larkcli:bot",
			},
			wantReason: "outbound_sender_unavailable",
		},
		{
			name: "message_send_enabled_bot_invite_default_denied",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{botDisabled, botInviteEnabled},
				DefaultSender: "larkcli:bot_invite",
			},
			wantReason: "outbound_bot_invite_owner_approval_required",
		},
		{
			name: "message_send_disabled_bot_with_enabled_bot_invite_denied",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				SenderOptions: []proto.SenderOption{botDisabled, botInviteEnabled, userEnabled},
				DefaultSender: "larkcli:bot",
			},
			wantReason: "outbound_sender_unavailable",
		},
	}

	for _, tc := range deniedCases {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			for gateName, dec := range runAllGates(trustedMain, tc.ix, privacy(false)) {
				if dec.Allowed() || dec.Reason() != tc.wantReason {
					t.Errorf("%s: got allowed=%v reason=%q, want allowed=false reason=%q",
						gateName, dec.Allowed(), dec.Reason(), tc.wantReason)
				}
			}
		})
	}

	t.Run("precedence_untrusted_and_voice_lint_and_privacy_preserved", func(t *testing.T) {
		unverifiedMsg := proto.Interaction{
			Kind:     proto.IxPermission,
			ToolName: "message_send",
		}
		// Untrusted caller fails before privacy callback and before sender guard.
		for gateName, dec := range runAllGates(untrustedGuest, unverifiedMsg, unasked(t)) {
			if dec.Allowed() || dec.Reason() != "guest_session" {
				t.Errorf("%s untrusted: got allowed=%v reason=%q, want guest_session", gateName, dec.Allowed(), dec.Reason())
			}
		}
		// VoiceLintHardBlocks fails before privacy callback and before sender guard.
		hardBlocked := unverifiedMsg
		hardBlocked.LintReport = &proto.VoiceLintReport{
			Lang:       proto.VoiceLintLangEn,
			HardBlocks: []proto.VoiceLintHardBlock{{Code: proto.VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT, Msg: "blocked"}},
		}
		for gateName, dec := range runAllGates(trustedMain, hardBlocked, unasked(t)) {
			if dec.Allowed() || dec.Reason() != "voice_lint_hard_blocks" {
				t.Errorf("%s hard_blocks: got allowed=%v reason=%q, want voice_lint_hard_blocks", gateName, dec.Allowed(), dec.Reason())
			}
		}
		// Privacy-space outbound fails before sender guard.
		for gateName, dec := range runAllGates(trustedMain, unverifiedMsg, privacy(true)) {
			if dec.Allowed() || dec.Reason() != "privacy_space_outbound_protected" {
				t.Errorf("%s privacy: got allowed=%v reason=%q, want privacy_space_outbound_protected", gateName, dec.Allowed(), dec.Reason())
			}
		}
		// OwnerOnly prepared operation fails closed even for a valid enabled-bot message_send card,
		// while untrusted/voice-lint/privacy-space checks retain precedence.
		validBotMsg := proto.Interaction{
			Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
			SenderOptions: []proto.SenderOption{botEnabled},
			DefaultSender: "larkcli:bot",
		}
		ownerOp := approval.Operation{OwnerOnly: true}
		if dec := EvaluatePreparedCard(trustedMain, validBotMsg, privacy(false), defaultRoutineCommandRisk, ownerOp); dec.Allowed() || dec.Reason() != "owner_approval_required" {
			t.Errorf("OwnerOnly prepared card: got allowed=%v reason=%q, want owner_approval_required", dec.Allowed(), dec.Reason())
		}
		if dec := EvaluatePreparedCard(untrustedGuest, validBotMsg, unasked(t), defaultRoutineCommandRisk, ownerOp); dec.Allowed() || dec.Reason() != "guest_session" {
			t.Errorf("OwnerOnly untrusted precedence: got allowed=%v reason=%q, want guest_session", dec.Allowed(), dec.Reason())
		}
		if dec := EvaluatePreparedCard(trustedMain, validBotMsg, privacy(true), defaultRoutineCommandRisk, ownerOp); dec.Allowed() || dec.Reason() != "privacy_space_outbound_protected" {
			t.Errorf("OwnerOnly privacy precedence: got allowed=%v reason=%q, want privacy_space_outbound_protected", dec.Allowed(), dec.Reason())
		}
	})

	t.Run("pre_execution_persona_mcp_message_send_prompt_allowed_only_in_agent_gate", func(t *testing.T) {
		for _, serverName := range []string{"", "persona"} {
			preExecIx := proto.Interaction{
				Kind:          proto.IxPermission,
				ToolName:      "mcp__persona__message_send",
				MCPServerName: serverName,
				OutwardWrite:  false,
				ToolInput:     json.RawMessage(`{"channel":"larkcli","target":"oc_team","text":"hello"}`),
			}
			if dec := EvaluateAgentCard(trustedMain, preExecIx, false, privacy(false)); !dec.Allowed() {
				t.Fatalf("EvaluateAgentCard(server=%q) denied pre-execution Persona MCP prompt: %q", serverName, dec.Reason())
			}
			// Prepared and Hub gates MUST NEVER weaken for stripped-SenderOptions message_send.
			if dec := EvaluatePreparedCard(trustedMain, preExecIx, privacy(false), defaultRoutineCommandRisk); dec.Allowed() || dec.Reason() != "outbound_sender_unverified" {
				t.Fatalf("EvaluatePreparedCard(server=%q) = allowed=%v reason=%q, want outbound_sender_unverified", serverName, dec.Allowed(), dec.Reason())
			}
			if dec := EvaluateHubCard(trustedMain, preExecIx, false, privacy(false)); dec.Allowed() || dec.Reason() != "outbound_sender_unverified" {
				t.Fatalf("EvaluateHubCard(server=%q) = allowed=%v reason=%q, want outbound_sender_unverified", serverName, dec.Allowed(), dec.Reason())
			}
		}

		// EvaluateAgentCard MUST still deny non-pre-execution variants.
		for _, tc := range []struct {
			name       string
			ix         proto.Interaction
			wantReason string
		}{
			{
				name: "outward_write_true",
				ix: proto.Interaction{
					Kind: proto.IxPermission, ToolName: "mcp__persona__message_send", OutwardWrite: true,
				},
				wantReason: "outbound_sender_unverified",
			},
			{
				name: "non_empty_user_sender_options",
				ix: proto.Interaction{
					Kind: proto.IxPermission, ToolName: "mcp__persona__message_send",
					SenderOptions: []proto.SenderOption{userEnabled}, DefaultSender: "plugone:user",
				},
				wantReason: "outbound_user_identity_owner_approval_required",
			},
			{
				name: "bare_message_send_without_mcp_prefix",
				ix: proto.Interaction{
					Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: false,
				},
				wantReason: "outbound_sender_unverified",
			},
			{
				name: "foreign_mcp_server_name",
				ix: proto.Interaction{
					Kind: proto.IxPermission, ToolName: "mcp__persona__message_send", MCPServerName: "external",
				},
				wantReason: "outbound_sender_unverified",
			},
			{
				name: "with_gated_command",
				ix: proto.Interaction{
					Kind: proto.IxPermission, ToolName: "mcp__persona__message_send",
					GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite},
				},
				wantReason: "outbound_sender_unverified",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if dec := EvaluateAgentCard(trustedMain, tc.ix, false, privacy(false)); dec.Allowed() || dec.Reason() != tc.wantReason {
					t.Fatalf("EvaluateAgentCard(%s) = allowed=%v reason=%q, want denied %q", tc.name, dec.Allowed(), dec.Reason(), tc.wantReason)
				}
			})
		}
	})
}

func TestEvaluateAgentCardGatedCommandUserMessageSendGuard(t *testing.T) {
	trustedTask := EvaluateCaller(NewCallerContext("autonomous", "srv", "worker-1").WithRoles(false, false, false, true))

	blocked := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "gated_command_with_message_preview",
			ix: proto.Interaction{
				Kind:           proto.IxPermission,
				ToolName:       "IM CLI",
				OutwardWrite:   true,
				GatedCommand:   &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli im +messages-send"}},
				MessagePreview: &proto.ApprovalMessagePreview{TargetID: "oc_team", Body: "hello"},
			},
		},
		{
			name: "gated_command_with_editable_text",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "IM Gate",
				OutwardWrite: true,
				EditableText: "hello team",
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"ex POST"}},
			},
		},
		{
			name: "gated_command_cli_send_loop_without_preview",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "IM CLI",
				OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, Script: true, References: []string{"lark-cli im +messages-send"}},
			},
		},
		{
			name: "gated_command_cli_reply_without_preview",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "IM CLI",
				OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli im +messages-reply"}},
			},
		},
		// Vector (a): other lark-cli IM / raw API / mail write subcommands without preview.
		{
			name: "vector_a_im_messages_create",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli im messages create"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli im messages create --receive-id oc_team --content '{\"text\":\"hi\"}'"}`),
			},
		},
		{
			name: "vector_a_im_messages_forward",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli im messages forward"}},
			},
		},
		{
			name: "vector_a_im_messages_urgent",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli im messages urgent"}},
			},
		},
		{
			name: "vector_a_im_threads_forward",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli im threads forward"}},
			},
		},
		{
			name: "vector_a_im_reactions_create",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli im reactions create"}},
			},
		},
		{
			name: "vector_a_api_post_im_messages",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli api POST"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli api POST /open-apis/im/v1/messages --data '{\"msg_type\":\"text\"}'"}`),
			},
		},
		{
			name: "vector_a_mail_send",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli mail +send"}},
			},
		},
		// Vector (b): non-lark-cli HTTP CommandGates without preview or editable text (file body, $VAR, compound, non-text).
		{
			name: "vector_b_http_command_gate_no_preview_no_editable",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM Gate", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, LocalFiles: true, References: []string{"ex POST"}},
				ToolInput:    json.RawMessage(`{"command":"ex POST /conversations/oc_team/messages @/tmp/body.json"}`),
			},
		},
		{
			name: "vector_b_http_command_gate_compound_script",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM Gate", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, Script: true, References: []string{"ex POST"}},
				ToolInput:    json.RawMessage(`{"command":"ex POST /conversations/oc_team/messages '{\"text\":\"hi\"}' && echo ok"}`),
			},
		},
		// Vector (c): opaque/unknown risk, script wrapper, bare lark-cli, unparseable/spoofed ToolInput.
		{
			name: "vector_c_unknown_risk",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandUnknown, References: []string{"lark-cli docs +update"}},
			},
		},
		{
			name: "vector_c_script_true_with_benign_ref",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, Script: true, References: []string{"lark-cli docs +update"}},
			},
		},
		{
			name: "vector_c_bare_lark_cli_ref",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli"}},
			},
		},
		{
			name: "vector_c_empty_references",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "IM CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite},
			},
		},
		{
			name: "vector_c_tool_input_mismatched_im_command",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Docs CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli docs +update"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli im messages create --receive-id oc_team"}`),
			},
		},
		{
			name: "vector_c_tool_input_shell_expansion",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Docs CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli docs +update"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli docs +update --doc-id $DOC_ID"}`),
			},
		},
		{
			name: "vector_c_tool_input_compound_chain",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Docs CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli docs +update"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli docs +update --doc-id d1 && lark-cli im +messages-send --chat-id oc_1 --text hi"}`),
			},
		},
		{
			name: "vector_c_tool_input_malformed_json",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Docs CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli docs +update"}},
				ToolInput:    json.RawMessage(`{bad`),
			},
		},
		// Vector (d): References capped at gatedSummaryMaxNames=3 could have dropped a 4th IM send.
		{
			name: "vector_d_references_at_truncation_cap",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Docs CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{
					Risk:       proto.GatedCommandWrite,
					References: []string{"lark-cli docs +update", "lark-cli sheets +write", "lark-cli wiki +create"},
				},
			},
		},
		// Vector (e): comment, reply, reaction, and share-to-chat outbound emits across allowed non-IM domains.
		{
			name: "vector_e_task_comment_shortcut",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Task CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli task +comment"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli task +comment --task-id t_1 --content hello"}`),
			},
		},
		{
			name: "vector_e_task_comment_without_tool_input",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Task CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli task +comment"}},
			},
		},
		{
			name: "vector_e_task_comment_positional_list_spoof",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Task CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli task +comment"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli task +comment list"}`),
			},
		},
		{
			name: "vector_e_drive_add_comment",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Drive CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli drive +add-comment"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli drive +add-comment --file-token f_1 --content hi"}`),
			},
		},
		{
			name: "vector_e_drive_file_comments_create_v2",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Drive CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli drive file.comments create_v2"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli drive file.comments create_v2 --file-token f_1"}`),
			},
		},
		{
			name: "vector_e_docs_reply_comment",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Docs CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli docs +reply-comment"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli docs +reply-comment --doc-id d_1 --reply-id r_1"}`),
			},
		},
		{
			name: "vector_e_base_comment_mismatched_tool_input",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Base CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli base +update"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli base +comment --app-token a_1 --content hi"}`),
			},
		},
		{
			name: "vector_e_drive_share_to_chat",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Drive CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli drive +share-to-chat"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli drive +share-to-chat --chat-id oc_1 --file-token f_1"}`),
			},
		},
		{
			name: "vector_e_task_add_reaction",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Task CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli task +add-reaction"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli task +add-reaction --task-id t_1 --emoji THUMBSUP"}`),
			},
		},
		{
			name: "vector_e_always_keys_send_key_backstop",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Docs CLI", OutwardWrite: true,
				AlwaysKeys:   []string{"lark:CLI /docs/+add-comment"},
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli docs +update"}},
			},
		},
		{
			name: "read_risk_outward_write_with_im_send_tool_input_still_blocked",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Sheets CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandRead, References: []string{"lark-cli sheets +cells-get"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli im +messages-send --chat-id oc_1 --text hi"}`),
			},
		},
		{
			name: "read_risk_outward_write_script_still_blocked",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Sheets CLI", OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandRead, Script: true, References: []string{"lark-cli sheets +cells-get"}},
			},
		},
	}
	for _, tc := range blocked {
		t.Run("block_"+tc.name, func(t *testing.T) {
			dec := EvaluateAgentCard(trustedTask, tc.ix, false, privacy(false))
			if dec.Allowed() || dec.Reason() != "outbound_user_identity_owner_approval_required" {
				t.Fatalf("EvaluateAgentCard(%s) = allowed=%v reason=%q, want denied outbound_user_identity_owner_approval_required",
					tc.name, dec.Allowed(), dec.Reason())
			}
		})
	}

	allowed := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "gated_command_explicit_bot_actor_not_outward_write",
			ix: proto.Interaction{
				Kind:           proto.IxPermission,
				ToolName:       "IM CLI",
				OutwardWrite:   false,
				GatedCommand:   &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli im +messages-send"}},
				MessagePreview: &proto.ApprovalMessagePreview{TargetID: "oc_team", Body: "bot update"},
			},
		},
		{
			name: "gated_command_non_message_write",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "Docs CLI",
				OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli docs +update"}},
			},
		},
		{
			name: "gated_command_non_message_write_with_clean_tool_input",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "Docs CLI",
				OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli docs +update"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli --profile work docs +update --doc-id doxcn123 --title Summary"}`),
			},
		},
		{
			name: "gated_command_calendar_write_with_args_input",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "Calendar CLI",
				OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli calendar +create"}},
				ToolInput:    json.RawMessage(`{"args":["calendar","+create","--summary","Sync"]}`),
			},
		},
		{
			name: "gated_command_task_create_non_comment_write",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "Task CLI",
				OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli task +create"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli task +create --summary Followup"}`),
			},
		},
		{
			name: "non_gated_mcp_feishu_send_unchanged",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "mcp__feishu__send_message",
				OutwardWrite: true,
				ToolInput:    json.RawMessage(`{"chat_id":"oc_team","text":"hello"}`),
			},
		},
		{
			name: "gated_command_verified_readonly_non_im_not_outward_write",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "Sheets CLI",
				OutwardWrite: false,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandRead, References: []string{"lark-cli sheets +cells-get"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli sheets +cells-get --spreadsheet-token sht1 --range A1:B5"}`),
			},
		},
		{
			name: "gated_command_verified_readonly_non_im_clean_invocation",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "Sheets CLI",
				OutwardWrite: true,
				GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandRead, References: []string{"lark-cli sheets +cells-get"}},
				ToolInput:    json.RawMessage(`{"command":"lark-cli sheets +cells-get --spreadsheet-token sht1 --range A1:B5"}`),
			},
		},
		{
			name: "non_gated_bash_command",
			ix: proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				ToolInput: json.RawMessage(`{"command":"git status"}`),
			},
		},
	}
	for _, tc := range allowed {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			dec := EvaluateAgentCard(trustedTask, tc.ix, false, privacy(false))
			if !dec.Allowed() {
				t.Fatalf("EvaluateAgentCard(%s) unexpectedly denied: %q", tc.name, dec.Reason())
			}
		})
	}
}
