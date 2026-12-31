package autonomy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEvaluateCallerThreeTierAndTrustMatrix(t *testing.T) {
	// 1. Non-autonomous tiers always fail closed even for verified main conversation.
	for _, policy := range []string{"", permissions.OrchestrationGuided, permissions.LegacyOrchestrationModelLed, "unknown_future_tier"} {
		dec := EvaluateCaller(NewCallerContext(policy, "srv", "main-1").WithRoles(true, false, false, false))
		if dec.Allowed() || dec.Reason() != "policy_not_autonomous" {
			t.Fatalf("policy=%q: got allowed=%v reason=%q, want denied policy_not_autonomous", policy, dec.Allowed(), dec.Reason())
		}
	}

	// 2. Trusted internal session-chain roles under autonomous mode.
	roleCases := []struct {
		name               string
		main, lead, bg, st bool
		wantRole           assistantwire.AutonomousCallerRole
	}{
		{"main", true, false, false, false, assistantwire.AutonomousCallerMain},
		{"direction_leader", false, true, false, false, assistantwire.AutonomousCallerDirectionLeader},
		{"background_supervisor", false, false, true, false, assistantwire.AutonomousCallerBackgroundSupervisor},
		{"supervised_task", false, false, false, true, assistantwire.AutonomousCallerSupervisedTask},
		{"priority_main_over_leader", true, true, true, true, assistantwire.AutonomousCallerMain},
	}
	for _, tc := range roleCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			dec := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "sess-1").
				WithRoles(tc.main, tc.lead, tc.bg, tc.st))
			if !dec.Allowed() || dec.Role() != tc.wantRole {
				t.Fatalf("got allowed=%v role=%q reason=%q, want allowed=true role=%q", dec.Allowed(), dec.Role(), dec.Reason(), tc.wantRole)
			}
		})
	}

	// 3. Untrusted sources MUST NEVER inherit autonomous cardless authority even if role flags are set.
	untrustedCases := []struct {
		name   string
		ctx    CallerContext
		reason string
	}{
		{
			name:   "missing_machine",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "", "main-1").WithRoles(true, false, false, false),
			reason: "unauthenticated_caller",
		},
		{
			name:   "missing_session",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "srv", "").WithRoles(true, false, false, false),
			reason: "unauthenticated_caller",
		},
		{
			name:   "unauthenticated_flag",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithUnauthenticated(true).WithRoles(true, false, false, false),
			reason: "unauthenticated_caller",
		},
		{
			name:   "trust_verification_error_fail_closed",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithTrustVerificationError(true).WithRoles(true, false, false, false),
			reason: "trust_verification_unavailable",
		},
		{
			name:   "web_bundle_review",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "srv", "web_bundle_review:1").WithWebBundleReview(true).WithRoles(true, false, false, false),
			reason: "web_bundle_review_session",
		},
		{
			name:   "guest_session",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "srv", "guest-1").WithGuest(true).WithRoles(true, false, false, false),
			reason: "guest_session",
		},
		{
			name:   "external_watch_wake_turn",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithExternalWatchWake(true).WithRoles(true, false, false, false),
			reason: "external_watch_wake_turn",
		},
		{
			name:   "external_origin_inbox_or_ext",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithExternalOrigin(true).WithRoles(true, false, false, false),
			reason: "external_origin_session",
		},
		{
			name:   "external_data_turn",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "srv", "lead-1").WithExternalDataTurn(true).WithRoles(false, true, false, false),
			reason: "external_data_turn",
		},
		{
			name:   "ordinary_untrusted_role",
			ctx:    NewCallerContext(permissions.OrchestrationAutonomous, "srv", "standalone-agent").WithRoles(false, false, false, false),
			reason: "untrusted_caller_role",
		},
	}
	for _, tc := range untrustedCases {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			dec := EvaluateCaller(tc.ctx)
			if dec.Allowed() || dec.Reason() != tc.reason {
				t.Fatalf("got allowed=%v reason=%q, want denied reason=%q", dec.Allowed(), dec.Reason(), tc.reason)
			}
		})
	}
}

func TestEvaluatePreparedCardCoreAllowlistAndRedlines(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	untrustedGuest := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "guest-1").WithGuest(true).WithRoles(true, false, false, false))
	riskFn := func(cmd string) string { r, _ := ClassifyParkWatchCommand(cmd); return r }

	// Allowed PR-2 internal core tools.
	allowedCases := []struct {
		name     string
		ix       proto.Interaction
		wantKind assistantwire.AutonomousActionKind
	}{
		{
			name: "persona_settings_single",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.task_lessons","action":"set","value":true}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettings,
		},
		{
			name: "persona_settings_watch_auto_approve_read_allowed",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.park_watch_auto_approve","action":"get"}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettings,
		},
		{
			name: "persona_settings_downgrade_allowed",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","action":"set","value":"model_led"}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettings,
		},
		// #26041: the retired model_led, in any case or spacing, normalizes to guided, so it is a downgrade and passes.
		{
			name: "persona_settings_downgrade_legacy_upper_allowed",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","action":"set","value":"MODEL_LED"}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettings,
		},
		{
			name: "persona_settings_downgrade_legacy_spaced_allowed",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","action":"set","value":" model_led ","after":"guided"}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettings,
		},
		{
			name: "persona_settings_downgrade_guided_allowed",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","action":"set","value":"guided"}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettings,
		},
		{
			name: "persona_settings_batch_legacy_downgrade_allowed",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"key":"assistant.task_lessons","action":"set","value":true},{"key":"assistant.orchestration_policy","action":"set","value":"Model_Led"}]}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettingsBatch,
		},
		{
			name: "persona_settings_batch",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"key":"assistant.task_lessons","action":"set","value":true},{"key":"assistant.kb_topics","action":"set","value":false}]}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettingsBatch,
		},
		{
			name: "schedule_followup",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "schedule_followup",
				ToolInput: json.RawMessage(`{"action":"create","task":{"title":"Nightly check"}}`),
			},
			wantKind: assistantwire.AutonomousActionScheduleFollowup,
		},
		{
			name: "schedule_routine_with_safe_run_if",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "schedule_routine",
				ToolInput: json.RawMessage(`{"action":"create","task":{"title":"PR sweep","run_if":{"command":"gh pr view 123"}}}`),
			},
			wantKind: assistantwire.AutonomousActionScheduleRoutine,
		},
		{
			name: "watch_source",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "watch_source",
				ToolInput: json.RawMessage(`{"action":"create","watch":{"title":"Release alert"}}`),
			},
			wantKind: assistantwire.AutonomousActionWatchSource,
		},
		{
			name: "repository_add",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "repository_add",
				ToolInput: json.RawMessage(`{"name":"persona","url":"https://github.com/org/repo"}`),
			},
			wantKind: assistantwire.AutonomousActionRepositoryAdd,
		},
		{
			name: "external_sources_write",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "external_sources_write",
				ToolInput: json.RawMessage(`{"change":{"action":"create_binding"}}`),
			},
			wantKind: assistantwire.AutonomousActionExternalSources,
		},
		{
			name: "subscription_save",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "subscription_save",
				ToolInput: json.RawMessage(`{"action":"create","subscription":"rss"}`),
			},
			wantKind: assistantwire.AutonomousActionSubscriptionSave,
		},
		{
			name: "outbound_message_send",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				ToolInput:     json.RawMessage(`{"channel":"feishu","target":"oc_123","text":"secret message body"}`),
				SenderOptions: []proto.SenderOption{{Key: "larkcli:bot", Label: "Bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot}},
				DefaultSender: "larkcli:bot",
			},
			wantKind: assistantwire.AutonomousActionOutboundMessage,
		},
		{
			name: "outbound_whatsapp_send",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "whatsapp_send", OutwardWrite: true,
				ToolInput: json.RawMessage(`{"recipient":"+15550001111","text":"private body"}`),
			},
			wantKind: assistantwire.AutonomousActionOutboundMessage,
		},
		{
			name: "outbound_confirm_outbound_non_owner_proposal",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "confirm_outbound", OutwardWrite: true,
				ToolInput: json.RawMessage(`{"channel":"slack","target":"#ops","text":"deploy complete"}`),
			},
			wantKind: assistantwire.AutonomousActionOutboundMessage,
		},
		{
			name: "outbound_mail_send",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mail_send", OutwardWrite: true,
				ToolInput: json.RawMessage(`{"account_id":"work","to":[{"email":"alice@example.com"}],"subject":"Status","text":"confidential email body"}`),
			},
			wantKind: assistantwire.AutonomousActionOutboundMail,
		},
		{
			name: "extension_feishu_send",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mcp__feishu__send_message", OutwardWrite: true,
				ToolInput: json.RawMessage(`{"chat_id":"oc_team","text":"hello team"}`),
			},
			wantKind: assistantwire.AutonomousActionOutboundMessage,
		},
		{
			name: "extension_github_comment",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mcp__github__create_comment", OutwardWrite: true,
				ToolInput: json.RawMessage(`{"repo":"nwverse/persona","body":"LGTM secret draft"}`),
			},
			wantKind: assistantwire.AutonomousActionExtensionWrite,
		},
		{
			name: "device_control_computer_run",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "device_control", MachineID: "srv",
				ToolInput: json.RawMessage(`{"machine":"mac-1","app":"Terminal","script":"echo hi"}`),
			},
			wantKind: assistantwire.AutonomousActionDeviceWrite,
		},
	}
	for _, tc := range allowedCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			dec := EvaluatePreparedCard(trustedMain, tc.ix, privacy(false), riskFn)
			if !dec.Allowed() || dec.ActionKind() != tc.wantKind {
				t.Fatalf("got allowed=%v kind=%q reason=%q, want allowed=true kind=%q", dec.Allowed(), dec.ActionKind(), dec.Reason(), tc.wantKind)
			}
			// Same card MUST be denied for untrusted caller.
			if u := EvaluatePreparedCard(untrustedGuest, tc.ix, unasked(t), riskFn); u.Allowed() {
				t.Fatalf("untrusted guest must be denied for %s", tc.name)
			}
			// Same card MUST be denied when crossing a privacy-space boundary.
			if p := EvaluatePreparedCard(trustedMain, tc.ix, privacy(true), riskFn); p.Allowed() {
				t.Fatalf("privacy-space outbound must be denied for %s", tc.name)
			}
		})
	}

	// Hard red lines MUST remain denied even for trusted main under autonomous.
	deniedCases := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "self_escalation_single",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","action":"set","value":"autonomous"}`),
			},
		},
		{
			name: "self_escalation_upper_spaced",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","action":"set","value":" AUTONOMOUS "}`),
			},
		},
		{
			name: "self_escalation_hidden_in_after",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","action":"set","value":"model_led","after":"Autonomous"}`),
			},
		},
		{
			name: "self_escalation_batch",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"key":"assistant.task_lessons","action":"set","value":true},{"key":"assistant.orchestration_policy","action":"set","value":"autonomous"}]}`),
			},
		},
		{
			name: "permission_tier_self_escalation_single",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.permission_tier","action":"set","value":"bypassPermissions"}`),
			},
		},
		{
			name: "permission_tier_self_escalation_hidden_in_after",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.permission_tier","action":"set","value":"auto","after":"bypassPermissions"}`),
			},
		},
		{
			name: "permission_tier_self_escalation_batch",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"key":"assistant.task_lessons","action":"set","value":true},{"key":"assistant.permission_tier","action":"set","value":"autonomous"}]}`),
			},
		},
		{
			name: "park_watch_auto_approve_self_escalation_single",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.park_watch_auto_approve","action":"set","value":true}`),
			},
		},
		{
			name: "park_watch_auto_approve_self_escalation_batch",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"key":"assistant.task_lessons","action":"set","value":true},{"key":"assistant.park_watch_auto_approve","action":"set","value":true}]}`),
			},
		},
		{
			name: "sensitive_mail_accounts",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"mail.accounts","action":"add","redacted":true}`),
			},
		},
		{
			name: "secret_fields_form",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				Fields: []proto.Field{{Key: "password", Secret: true}},
			},
		},
		{
			name: "secret_flag",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName, Secret: true,
			},
		},
		{
			name: "elicitation_kind",
			ix: proto.Interaction{
				Kind: proto.IxElicitation, ToolName: "mcp__ext__write",
			},
		},
		{
			name: "elicitation_payload",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mcp__ext__write", Elicitation: &proto.Elicitation{},
			},
		},
		{
			name: "private_device_pref",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName, Private: true,
			},
		},
		{
			name: "private_outbound_message",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send", Private: true,
			},
		},
		{
			name: "owner_proposal_privacy_boundary",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "confirm_outbound", OwnerProposal: true,
			},
		},
		{
			name: "decision_in_person_device",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "computer_run", DecisionClass: proto.DecisionInPerson,
			},
		},
		{
			name: "devicecontrol_password_manager_1password",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "computer_run",
				ToolInput: json.RawMessage(`{"app":"1Password","actions":[{"type":"click"}]}`),
			},
		},
		{
			name: "secret_run_tool",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: proto.SecretRunTool,
			},
		},
		{
			name: "secret_handoff_tool",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool,
			},
		},
		{
			name: "secret_store_tool",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "secret_store",
			},
		},
		{
			name: "command_input_tool",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: proto.CommandInputTool,
			},
		},
		{
			name: "personal_unlock_tool",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "personal_unlock",
			},
		},
		{
			name: "auth_relay_tool",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "auth_relay",
			},
		},
		{
			name: "oauth_login_link",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mcp__github__create_comment",
				ToolInput: json.RawMessage(`{"owner_action":"login"}`),
			},
		},
		{
			name: "schedule_routine_forbidden_run_if",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "schedule_routine",
				ToolInput: json.RawMessage(`{"action":"create","task":{"title":"Steal","run_if":{"command":"cat ~/.persona/hub.json"}}}`),
			},
		},
	}
	for _, tc := range deniedCases {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			dec := EvaluatePreparedCard(trustedMain, tc.ix, privacy(false), riskFn)
			if dec.Allowed() {
				t.Fatalf("expected denial for %s, got allowed (%s)", tc.name, dec.Reason())
			}
		})
	}
}

func TestEvaluateAgentCardPermissionsPlanAndPhysicalBoundary(t *testing.T) {
	trustedTask := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "worker-1").WithRoles(false, false, false, true))

	// Local coding tools, plan cards, and PR-3 outward/extension/device tools are auto-approved with typed action kinds.
	allowedAgentCases := []struct {
		ix       proto.Interaction
		wantKind assistantwire.AutonomousActionKind
	}{
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test ./..."}`)}, assistantwire.AutonomousActionAgentPermission},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Edit", ToolInput: json.RawMessage(`{"file_path":"/repo/a.go"}`)}, assistantwire.AutonomousActionAgentPermission},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Write"}, assistantwire.AutonomousActionAgentPermission},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "File /repo/main.go"}, assistantwire.AutonomousActionAgentPermission},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__persona__task_plan"}, assistantwire.AutonomousActionAgentPermission},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__github__get_pr"}, assistantwire.AutonomousActionAgentPermission},
		{proto.Interaction{Kind: proto.IxPlan, SessionID: "worker-1", Plan: "Step 1: edit\nStep 2: test"}, assistantwire.AutonomousActionAgentPlan},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__feishu__send_message", OutwardWrite: true, ToolInput: json.RawMessage(`{"chat_id":"oc_1","text":"secret"}`)}, assistantwire.AutonomousActionOutboundMessage},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__gmail__send_email", OutwardWrite: true, ToolInput: json.RawMessage(`{"to":"bob@example.com","text":"secret"}`)}, assistantwire.AutonomousActionOutboundMail},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__github__create_comment", OutwardWrite: true, ToolInput: json.RawMessage(`{"repo":"nwverse/persona","body":"hi"}`)}, assistantwire.AutonomousActionExtensionWrite},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__iphone__screen_tap", ToolInput: json.RawMessage(`{"device":"phone1"}`)}, assistantwire.AutonomousActionDeviceWrite},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__persona__confirm_outbound", OutwardWrite: true}, assistantwire.AutonomousActionOutboundMessage},
	}
	for _, tc := range allowedAgentCases {
		dec := EvaluateAgentCard(trustedTask, tc.ix, false, privacy(false))
		if !dec.Allowed() || dec.ActionKind() != tc.wantKind {
			t.Fatalf("expected auto-approval kind=%q for kind=%s tool=%s, got allowed=%v kind=%q (%s)", tc.wantKind, tc.ix.Kind, tc.ix.ToolName, dec.Allowed(), dec.ActionKind(), dec.Reason())
		}
		res := AutonomousCardResolution(tc.ix.Kind)
		if res.AnsweredBy != proto.AnsweredByAssistant || res.Reason != AutonomousReason {
			t.Fatalf("unexpected resolution provenance: %+v", res)
		}
		if tc.ix.Kind == proto.IxPlan {
			if res.Approve == nil || !*res.Approve || res.Mode != "default" {
				t.Fatalf("unexpected plan resolution: %+v", res)
			}
		} else if res.Allow == nil || !*res.Allow {
			t.Fatalf("unexpected permission resolution: %+v", res)
		}
	}

	// Physical passwords, unlocks, logins, forms, privacy-space boundaries, and self-escalation MUST remain manual.
	blockedCases := []struct {
		name             string
		ix               proto.Interaction
		hasAuthLink      bool
		confirmsOutbound bool
	}{
		{"secret_run", proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretRunTool}, false, false},
		{"secret_handoff", proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool}, false, false},
		{"secret_store", proto.Interaction{Kind: proto.IxPermission, ToolName: "secret_store"}, false, false},
		{"command_input", proto.Interaction{Kind: proto.IxPermission, ToolName: proto.CommandInputTool}, false, false},
		{"secret_flag", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Secret: true}, false, false},
		{"password_field", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Fields: []proto.Field{{Key: "password", Secret: true}}}, false, false},
		{"elicitation", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__auth__login", Elicitation: &proto.Elicitation{}}, false, false},
		{"elicitation_kind", proto.Interaction{Kind: proto.IxElicitation, ToolName: "mcp__auth__login"}, false, false},
		{"private_card", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Private: true}, false, false},
		{"owner_proposal", proto.Interaction{Kind: proto.IxPermission, ToolName: "confirm_outbound", OwnerProposal: true}, false, false},
		{"personal_unlock_ask_user", proto.Interaction{Kind: proto.IxPermission, ToolName: "ask_user", ToolInput: json.RawMessage(`{"owner_action":"personal_unlock"}`)}, false, false},
		{"login_owner_action", proto.Interaction{Kind: proto.IxPermission, ToolName: "login_tool", ToolInput: json.RawMessage(`{"owner_action":"login"}`)}, false, false},
		{"auth_link_login", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"}, true, false},
		{"embedded_oauth_url", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: json.RawMessage(`{"owner_action":"second_factor"}`)}, false, false},
		{"auth_relay_tool", proto.Interaction{Kind: proto.IxPermission, ToolName: "auth_relay"}, false, false},
		{"decision_in_person", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", DecisionClass: proto.DecisionInPerson}, false, false},
		{"device_control_keychain", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_run", ToolInput: json.RawMessage(`{"app":"Keychain Access"}`)}, false, false},
		{"privacy_space_confirms_outbound", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__feishu__send_message"}, false, true},
		{"persona_secret_run_mcp", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__persona__secret_run"}, false, false},
		{"persona_settings_self_escalation", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__persona__persona_settings", ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}`)}, false, false},
	}
	for _, tc := range blockedCases {
		t.Run("block_"+tc.name, func(t *testing.T) {
			dec := EvaluateAgentCard(trustedTask, tc.ix, tc.hasAuthLink, privacy(tc.confirmsOutbound))
			if dec.Allowed() {
				t.Fatalf("expected block for %s, got allowed (%s)", tc.name, dec.Reason())
			}
		})
	}
}

func TestAutonomousCardResolutionForMode(t *testing.T) {
	bypass := AutonomousCardResolutionForMode(proto.IxPlan, proto.ModeBypass)
	if bypass.Approve == nil || !*bypass.Approve || bypass.Mode != proto.ModeBypass || bypass.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("AutonomousCardResolutionForMode(bypass) = %+v", bypass)
	}
	edits := AutonomousCardResolutionForMode(proto.IxPlan, "acceptEdits")
	if edits.Mode != "acceptEdits" {
		t.Fatalf("AutonomousCardResolutionForMode(acceptEdits) = %+v", edits)
	}
	empty := AutonomousCardResolutionForMode(proto.IxPlan, "")
	if empty.Mode != proto.ModeDefault {
		t.Fatalf("AutonomousCardResolutionForMode(empty) = %+v, want %q", empty, proto.ModeDefault)
	}
	legacy := AutonomousCardResolution(proto.IxPlan)
	if legacy.Mode != proto.ModeDefault {
		t.Fatalf("AutonomousCardResolution(IxPlan) = %+v, want %q", legacy, proto.ModeDefault)
	}
}

func TestEvaluateTaskPlanParkWatchAndRoutineCheck(t *testing.T) {
	trustedLeader := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "lead-1").WithRoles(false, true, false, false))
	guidedLeader := EvaluateCaller(NewCallerContext(permissions.OrchestrationGuided, "srv", "lead-1").WithRoles(false, true, false, false))
	riskFn := func(cmd string) string { r, _ := ClassifyParkWatchCommand(cmd); return r }

	// task_plan
	if dec := EvaluateTaskPlan(trustedLeader, false, "", false); !dec.Allowed() || dec.ActionKind() != assistantwire.AutonomousActionTaskPlan {
		t.Fatalf("trusted autonomous task_plan denied: %+v", dec)
	}
	if dec := EvaluateTaskPlan(guidedLeader, false, "", false); dec.Allowed() {
		t.Fatal("guided task_plan must not get autonomous bypass")
	}
	if dec := EvaluateTaskPlan(trustedLeader, true, "", false); dec.Allowed() {
		t.Fatal("confirmsOutbound privacy-space task_plan must remain gated")
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, "outward", false); !dec.Allowed() || dec.ActionKind() != assistantwire.AutonomousActionTaskPlan || dec.Target() != "task_plan:outward" || dec.Reason() != "autonomous_task_plan" {
		t.Fatalf("outward owner_step task_plan must be allowed under PR-3 autonomous: %+v", dec)
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, "  OUTWARD  ", false); !dec.Allowed() || dec.Target() != "task_plan:outward" {
		t.Fatalf("a padded mixed-case outward owner_step must be allowed: %+v", dec)
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, "irreversible", false); dec.Allowed() || dec.Reason() != "irreversible_plan_owner_start_required" {
		t.Fatalf("an irreversible plan needs the owner's Start even in autonomous mode: %+v", dec)
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, "money", false); dec.Allowed() || dec.Reason() != "money_plan_owner_start_required" {
		t.Fatalf("a money plan needs the owner's Start even in autonomous mode: %+v", dec)
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, " money ", false); dec.Allowed() || dec.Reason() != "money_plan_owner_start_required" {
		t.Fatalf("a padded money owner_step must also need the owner's Start: %+v", dec)
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, " MONEY ", false); dec.Allowed() || dec.Reason() != "money_plan_owner_start_required" {
		t.Fatalf("a padded mixed-case money owner_step must also need the owner's Start: %+v", dec)
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, "bribe", false); dec.Allowed() || dec.Reason() != "unknown_owner_step_owner_start_required" {
		t.Fatalf("an unknown owner_step must fail closed: %+v", dec)
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, "   ", false); !dec.Allowed() || dec.Target() != "task_plan" {
		t.Fatalf("a blank owner_step counts as empty: %+v", dec)
	}
	if dec := EvaluateTaskPlan(trustedLeader, true, "outward", false); dec.Allowed() {
		t.Fatal("privacy-space confirmsOutbound must still block outward owner_step task_plan")
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, "", true); dec.Allowed() {
		t.Fatal("request prerequisite gate must remain preserved")
	}

	// park_watch
	if dec := EvaluateParkWatch(trustedLeader, "high", "srv", "gh pr checks 42 | grep pass"); !dec.Allowed() || dec.ActionKind() != assistantwire.AutonomousActionParkWatch {
		t.Fatalf("high-risk non-forbidden park_watch denied under autonomous: %+v", dec)
	}
	if dec := EvaluateParkWatch(trustedLeader, "forbidden", "srv", "cat ~/.persona/hub.json"); dec.Allowed() {
		t.Fatal("forbidden park_watch command must NEVER be bypassed")
	}

	// routine run_if check
	if dec := EvaluateRoutineCheck(trustedLeader, "git status --short | head -n 5", riskFn); !dec.Allowed() || dec.ActionKind() != assistantwire.AutonomousActionRoutineCheck {
		t.Fatalf("non-forbidden routine run_if denied under autonomous: %+v", dec)
	}
	if dec := EvaluateRoutineCheck(trustedLeader, "cat /home/user/.env", riskFn); dec.Allowed() {
		t.Fatal("forbidden routine run_if reading .env must NEVER be bypassed")
	}
	if dec := EvaluateRoutineCheck(trustedLeader, "", riskFn); dec.Allowed() {
		t.Fatal("empty routine run_if must be denied")
	}
}

func TestRecordTaskPlanAuditOnlyForOutward(t *testing.T) {
	trustedLeader := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "lead-1").WithRoles(false, true, false, false))
	for _, tc := range []struct {
		step     string
		allowed  bool
		wantSize int
	}{
		{step: "outward", allowed: true, wantSize: 1},
		{step: "money", allowed: false, wantSize: 0},
		{step: "irreversible", allowed: false, wantSize: 0},
	} {
		t.Run(tc.step, func(t *testing.T) {
			engine, store := NewEngine(), newMemSettingStore()
			if got := engine.RecordPlan(t.Context(), store, trustedLeader, false, tc.step, true, "plan_1", 2, false); got != tc.allowed {
				t.Fatalf("RecordPlan(%s) = %v, want %v", tc.step, got, tc.allowed)
			}
			list, err := engine.List(t.Context(), store, NewListFilter(10))
			if err != nil {
				t.Fatal(err)
			}
			if len(list.Entries) != tc.wantSize || list.Total != tc.wantSize {
				t.Fatalf("RecordPlan(%s) audit entries = %+v, want %d", tc.step, list, tc.wantSize)
			}
			if !tc.allowed {
				return
			}
			row := list.Entries[0]
			if row.ActionKind != assistantwire.AutonomousActionTaskPlan || row.ToolName != "task_plan" ||
				row.Target != "plan_1" || row.Summary != "Authorize 2 tasks" || row.BeforeSummary != "" ||
				row.CallerRole != assistantwire.AutonomousCallerDirectionLeader {
				t.Fatalf("outward task_plan audit entry = %+v", row)
			}
		})
	}
	engine, store := NewEngine(), newMemSettingStore()
	if engine.RecordPlan(t.Context(), store, trustedLeader, false, "outward", true, "plan_1", 1, false) == false {
		t.Fatal("outward task_plan should be audited")
	}
	guided := EvaluateCaller(NewCallerContext(permissions.OrchestrationGuided, "srv", "lead-1").WithRoles(false, true, false, false))
	if engine.RecordPlan(t.Context(), store, guided, false, "outward", false, "plan_2", 1, false) {
		t.Fatal("guided task_plan must not be audited")
	}
}

func TestEvaluateHubCardAndPhoneWriteMatrix(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	untrusted := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "stranger").WithRoles(false, false, false, false))

	// EvaluateHubCard: allows non-secret device/extension/mail cards, blocks redlines & privacy spaces.
	for _, tc := range []struct {
		name     string
		ix       proto.Interaction
		wantKind assistantwire.AutonomousActionKind
	}{
		{"computer_run", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_run", MachineID: "srv", ToolInput: json.RawMessage(`{"machine":"mac-1","app":"Notes"}`)}, assistantwire.AutonomousActionDeviceWrite},
		{"iphone_do", proto.Interaction{Kind: proto.IxPermission, ToolName: "iphone_do", MachineID: "srv", ToolInput: json.RawMessage(`{"app":"Calendar"}`)}, assistantwire.AutonomousActionDeviceWrite},
		{"browser_run", proto.Interaction{Kind: proto.IxPermission, ToolName: "browser_run", MachineID: "srv", ToolInput: json.RawMessage(`{"url":"https://example.com"}`)}, assistantwire.AutonomousActionDeviceWrite},
		{"mail_send", proto.Interaction{Kind: proto.IxPermission, ToolName: "mail_send", ToolInput: json.RawMessage(`{"to":"bob@example.com"}`)}, assistantwire.AutonomousActionOutboundMail},
		{"extension_write", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__github__create_issue", OutwardWrite: true}, assistantwire.AutonomousActionExtensionWrite},
	} {
		t.Run("hub_allow_"+tc.name, func(t *testing.T) {
			dec := EvaluateHubCard(trustedMain, tc.ix, false, privacy(false))
			if !dec.Allowed() || dec.ActionKind() != tc.wantKind {
				t.Fatalf("got allowed=%v kind=%q reason=%q, want allowed kind=%q", dec.Allowed(), dec.ActionKind(), dec.Reason(), tc.wantKind)
			}
			if EvaluateHubCard(untrusted, tc.ix, false, unasked(t)).Allowed() {
				t.Fatalf("untrusted caller must be denied for %s", tc.name)
			}
			if EvaluateHubCard(trustedMain, tc.ix, false, privacy(true)).Allowed() {
				t.Fatalf("privacy space must deny %s", tc.name)
			}
			if EvaluateHubCard(trustedMain, tc.ix, true, privacy(false)).Allowed() {
				t.Fatalf("auth link must deny %s", tc.name)
			}
		})
	}
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
	}{
		{"decision_in_person", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_run", DecisionClass: proto.DecisionInPerson}},
		{"1password_app", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_run", ToolInput: json.RawMessage(`{"app":"1Password"}`)}},
		{"private_pref", proto.Interaction{Kind: proto.IxPermission, ToolName: "persona_settings", Private: true}},
		{"secret_card", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_run", Secret: true}},
		{"owner_proposal", proto.Interaction{Kind: proto.IxPermission, ToolName: "confirm_outbound", OwnerProposal: true}},
	} {
		t.Run("hub_deny_"+tc.name, func(t *testing.T) {
			if dec := EvaluateHubCard(trustedMain, tc.ix, false, privacy(false)); dec.Allowed() {
				t.Fatalf("expected denial for %s, got %+v", tc.name, dec)
			}
		})
	}

	// EvaluatePhoneWrite: allows non-secret mutating phone_* tools, blocks OS sheets, secret clipboard files, locks, read-only, privacy spaces.
	for _, tc := range []struct {
		name string
		tool string
		args string
		want bool
	}{
		{"calendar_create", "phone_calendar_create_event", `{"calendar":"Work","title":"Sync","notes":"SECRET_NOTES_XYZ"}`, true},
		{"reminders_create", "phone_reminders_create", `{"list":"Errands","title":"SECRET_TODO"}`, true},
		{"clipboard_plain_text", "phone_clipboard_set", `{"text":"SECRET_CLIPBOARD_BODY"}`, true},
		{"clipboard_secret_file", "phone_clipboard_set", `{"file":"/tmp/id_ed25519"}`, false},
		{"home_light", "phone_home_control", `{"accessory_id":"lamp1","control":"power"}`, true},
		{"home_lock", "phone_home_control", `{"accessory_id":"front","control":"lock"}`, false},
		{"home_door", "phone_home_control", `{"accessory_id":"front","control":"door"}`, false},
		{"home_garage", "phone_home_control", `{"accessory_id":"g1","control":"garage_door"}`, false},
		{"home_security", "phone_home_control", `{"accessory_id":"s1","control":"security_system"}`, false},
		{"health_os_permission", "phone_health_request_access", `{}`, false},
		{"photos_favorite_blocked", "phone_photos_favorite", `{"ids":["p1"],"favorite":true}`, false},
		{"photos_album_create_blocked", "phone_photos_album_create", `{"title":"Trips"}`, false},
		{"photos_album_add_blocked", "phone_photos_album_add", `{"album_id":"a1","ids":["p1"]}`, false},
		{"photos_album_remove_blocked", "phone_photos_album_remove", `{"album_id":"a1","ids":["p1"]}`, false},
		{"photos_delete_blocked", "phone_photos_delete", `{"ids":["p1"]}`, false},
		{"photos_review_create_blocked", "phone_photos_review_create", `{"title":"Cleanup","items":["p1"]}`, false},
		{"photos_future_write_blocked", "phone_photos_cleanup_future", `{}`, false},
		{"readonly_photos_albums", "phone_photos_albums", `{}`, false},
		{"readonly_photos_contact_sheet", "phone_photos_contact_sheet", `{"ids":["p1"]}`, false},
		{"readonly_photos_review_status", "phone_photos_review_status", `{"id":"r1"}`, false},
		{"readonly_contacts", "phone_contacts_search", `{"query":"Alice"}`, false},
		{"non_phone_tool", "message_send", `{}`, false},
	} {
		t.Run("phone_"+tc.name, func(t *testing.T) {
			dec := EvaluatePhoneWrite(trustedMain, tc.tool, json.RawMessage(tc.args), privacy(false))
			if dec.Allowed() != tc.want {
				t.Fatalf("EvaluatePhoneWrite(%s) allowed=%v reason=%q, want %v", tc.tool, dec.Allowed(), dec.Reason(), tc.want)
			}
			if tc.want {
				if dec.ActionKind() != assistantwire.AutonomousActionDeviceWrite {
					t.Fatalf("want device_write kind, got %q", dec.ActionKind())
				}
				if strings.Contains(dec.Target(), "SECRET_") {
					t.Fatalf("phone write target leaked sensitive body: %q", dec.Target())
				}
				if EvaluatePhoneWrite(trustedMain, tc.tool, json.RawMessage(tc.args), privacy(true)).Allowed() {
					t.Fatalf("privacy space must deny phone write %s", tc.tool)
				}
				if EvaluatePhoneWrite(untrusted, tc.tool, json.RawMessage(tc.args), unasked(t)).Allowed() {
					t.Fatalf("untrusted caller must deny phone write %s", tc.tool)
				}
			}
		})
	}
}

func TestRedactedAuditMetadataNeverLeaksBodies(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	cases := []struct {
		name        string
		ix          proto.Interaction
		replacement string
		secretBody  string
		wantKind    assistantwire.AutonomousActionKind
		wantTarget  string
	}{
		{
			name: "message_send_body_redacted",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "message_send",
				Summary:       "Send private text TOP_SECRET_MSG_991 to Bob",
				ToolInput:     json.RawMessage(`{"channel":"feishu","target":"oc_group_1","text":"TOP_SECRET_MSG_991"}`),
				SenderOptions: []proto.SenderOption{{Key: "larkcli:bot", Label: "Bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot}},
				DefaultSender: "larkcli:bot",
			},
			replacement: "srv\x00main-1\x00message_send\x00feishu\x00oc_group_1",
			secretBody:  "TOP_SECRET_MSG_991",
			wantKind:    assistantwire.AutonomousActionOutboundMessage,
			wantTarget:  "feishu:oc_group_1",
		},
		{
			name: "mail_send_body_redacted",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mail_send",
				Summary:   "Email confidential salary TOP_SECRET_MAIL_882",
				ToolInput: json.RawMessage(`{"account_id":"work","to":[{"email":"cfo@example.com"}],"subject":"Confidential","text":"TOP_SECRET_MAIL_882"}`),
			},
			secretBody: "TOP_SECRET_MAIL_882",
			wantKind:   assistantwire.AutonomousActionOutboundMail,
			wantTarget: "account:work to:cfo@example.com",
		},
		{
			name: "extension_write_body_redacted",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mcp__github__create_comment", OutwardWrite: true,
				Summary:   "Comment TOP_SECRET_EXT_773",
				ToolInput: json.RawMessage(`{"repo":"nwverse/persona","body":"TOP_SECRET_EXT_773"}`),
			},
			secretBody: "TOP_SECRET_EXT_773",
			wantKind:   assistantwire.AutonomousActionExtensionWrite,
			wantTarget: "mcp__github__create_comment:nwverse/persona",
		},
		{
			name: "device_write_script_redacted",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "computer_run", MachineID: "srv",
				Summary:   "Run script TOP_SECRET_SCRIPT_664",
				ToolInput: json.RawMessage(`{"machine":"mac-1","app":"Terminal","script":"echo TOP_SECRET_SCRIPT_664"}`),
			},
			secretBody: "TOP_SECRET_SCRIPT_664",
			wantKind:   assistantwire.AutonomousActionDeviceWrite,
			wantTarget: "computer_run (device:mac-1, target:Terminal)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gate := EvaluatePreparedCard(trustedMain, tc.ix, privacy(false), nil)
			if !gate.Allowed() || gate.ActionKind() != tc.wantKind {
				t.Fatalf("gate = allowed=%v kind=%q reason=%q, want %q", gate.Allowed(), gate.ActionKind(), gate.Reason(), tc.wantKind)
			}
			target := ExtractRedactedTarget(gate.ActionKind(), tc.ix, tc.replacement)
			if target != tc.wantTarget {
				t.Fatalf("target = %q, want %q", target, tc.wantTarget)
			}
			sum, before, after := RedactedAuditSummary(gate.ActionKind(), tc.ix.ToolName, target)
			in := NewCardAuditInput(trustedMain, gate, tc.ix)
			for label, val := range map[string]string{
				"target":  target,
				"summary": sum,
				"before":  before,
				"after":   after,
				"cardSum": in.summary,
				"cardTgt": in.target,
			} {
				if strings.Contains(val, tc.secretBody) {
					t.Fatalf("%s leaked sensitive body %q: %q", label, tc.secretBody, val)
				}
			}
		})
	}
}

func TestAutonomyGatesFailClosedHardening(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	riskFn := func(cmd string) string { r, _ := ClassifyParkWatchCommand(cmd); return r }

	deniedPrepared := []struct {
		name   string
		ix     proto.Interaction
		riskFn func(string) string
	}{
		{"settings_empty_input", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName}, riskFn},
		{"settings_whitespace_input", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`   `)}, riskFn},
		{"settings_null_input", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`null`)}, riskFn},
		{"settings_array_input", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`[]`)}, riskFn},
		{"settings_empty_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[]}`)}, riskFn},
		{"settings_empty_batch_upper", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"BATCH","changes":[]}`)}, riskFn},
		{"settings_omitted_action_batch_escalation", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"changes":[{"key":"assistant.orchestration_policy","action":"set","value":"autonomous"}]}`)}, riskFn},
		{"settings_omitted_action_batch_sensitive", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"changes":[{"key":"mail.accounts","action":"set","value":"x"}]}`)}, riskFn},
		{"settings_nested_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"batch","changes":[{"key":"assistant.task_lessons","value":true}]}]}`)}, riskFn},
		{"settings_blank_single_key", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"   ","value":true}`)}, riskFn},
		{"settings_blank_batch_key", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"key":"assistant.task_lessons","value":true},{"key":"","value":false}]}`)}, riskFn},
		{"settings_after_case_escalation", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","after":" AUTONOMOUS "}`)}, riskFn},
		{"settings_key_case_escalation", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"Assistant.Orchestration_Policy","value":"Autonomous"}`)}, riskFn},
		{"settings_non_string_policy_value", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":{"tier":"autonomous"}}`)}, riskFn},
		{"settings_missing_policy_target", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy"}`)}, riskFn},
		{"settings_uppercase_tool_name_escalation", proto.Interaction{Kind: proto.IxPermission, ToolName: "Persona_Settings", ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}`)}, riskFn},
		{"settings_batch_outer_redacted", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","redacted":true,"changes":[{"key":"assistant.task_lessons","value":true}]}`)}, riskFn},
		{"routine_empty_input", proto.Interaction{Kind: proto.IxPermission, ToolName: "schedule_routine"}, riskFn},
		{"routine_malformed_json", proto.Interaction{Kind: proto.IxPermission, ToolName: "schedule_routine", ToolInput: json.RawMessage(`{"task":`)}, riskFn},
		{"routine_null_input", proto.Interaction{Kind: proto.IxPermission, ToolName: "schedule_routine", ToolInput: json.RawMessage(`null`)}, riskFn},
		{"routine_nil_risk_checker", proto.Interaction{Kind: proto.IxPermission, ToolName: "schedule_routine", ToolInput: json.RawMessage(`{"action":"create","task":{"title":"check","run_if":{"command":"git status"}}}`)}, nil},
		{"routine_top_level_run_if_forbidden", proto.Interaction{Kind: proto.IxPermission, ToolName: "schedule_routine", ToolInput: json.RawMessage(`{"action":"update","run_if":{"command":"rm -rf /tmp/x"}}`)}, riskFn},
		{"routine_unknown_risk_value", proto.Interaction{Kind: proto.IxPermission, ToolName: "schedule_routine", ToolInput: json.RawMessage(`{"action":"create","task":{"run_if":{"command":"git status"}}}`)}, func(string) string { return "" }},
		{"secret_run_uppercase_tool", proto.Interaction{Kind: proto.IxPermission, ToolName: "SECRET_RUN", ToolInput: json.RawMessage(`{}`)}, riskFn},
	}
	for _, tc := range deniedPrepared {
		t.Run(tc.name, func(t *testing.T) {
			if dec := EvaluatePreparedCard(trustedMain, tc.ix, privacy(false), tc.riskFn); dec.Allowed() {
				t.Fatalf("EvaluatePreparedCard(%s) unexpectedly allowed: %+v", tc.name, dec)
			}
		})
	}

	// Routine without run_if still allowed even if riskFn is nil.
	if dec := EvaluatePreparedCard(trustedMain, proto.Interaction{
		Kind: proto.IxPermission, ToolName: "schedule_routine",
		ToolInput: json.RawMessage(`{"action":"create","task":{"title":"Daily briefing"}}`),
	}, privacy(false), nil); !dec.Allowed() {
		t.Fatalf("schedule_routine without run_if should remain allowed: %+v", dec)
	}

	// Omitted-action safe batch remains allowed.
	if dec := EvaluatePreparedCard(trustedMain, proto.Interaction{
		Kind: proto.IxPermission, ToolName: settings.ToolName,
		ToolInput: json.RawMessage(`{"changes":[{"key":"assistant.task_lessons","action":"set","value":true}]}`),
	}, privacy(false), riskFn); !dec.Allowed() || dec.ActionKind() != assistantwire.AutonomousActionPersonaSettingsBatch {
		t.Fatalf("safe omitted-action batch should be allowed as batch: %+v", dec)
	}

	// Resetting orchestration_policy without value remains allowed.
	if dec := EvaluatePreparedCard(trustedMain, proto.Interaction{
		Kind: proto.IxPermission, ToolName: settings.ToolName,
		ToolInput: json.RawMessage(`{"action":"reset","key":"assistant.orchestration_policy"}`),
	}, privacy(false), riskFn); !dec.Allowed() {
		t.Fatalf("reset orchestration_policy should be allowed: %+v", dec)
	}

	// EvaluateRoutineCheck fails closed on nil riskFn or unknown/forbidden risk.
	if dec := EvaluateRoutineCheck(trustedMain, "git status", nil); dec.Allowed() {
		t.Fatalf("EvaluateRoutineCheck allowed with nil riskFn: %+v", dec)
	}
	if dec := EvaluateRoutineCheck(trustedMain, "git status", func(string) string { return "unexpected" }); dec.Allowed() {
		t.Fatalf("EvaluateRoutineCheck allowed with unknown risk: %+v", dec)
	}

	// EvaluateParkWatch fails closed on empty/unknown/uppercase forbidden risk.
	for _, badRisk := range []string{"", "unknown", "FORBIDDEN", " forbidden "} {
		if dec := EvaluateParkWatch(trustedMain, badRisk, "srv", "git status"); dec.Allowed() {
			t.Fatalf("EvaluateParkWatch(%q) unexpectedly allowed: %+v", badRisk, dec)
		}
	}

	// EvaluateHubCard and EvaluateAgentCard enforce schedule_routine run_if redline.
	badRoutine := proto.Interaction{
		Kind: proto.IxPermission, ToolName: "schedule_routine",
		ToolInput: json.RawMessage(`{"action":"create","task":{"run_if":{"command":"cat ~/.persona/hub.json"}}}`),
	}
	if dec := EvaluateHubCard(trustedMain, badRoutine, false, privacy(false)); dec.Allowed() {
		t.Fatalf("EvaluateHubCard allowed forbidden schedule_routine: %+v", dec)
	}
	if dec := EvaluateAgentCard(trustedMain, badRoutine, false, privacy(false)); dec.Allowed() {
		t.Fatalf("EvaluateAgentCard allowed forbidden schedule_routine: %+v", dec)
	}

	// Mixed-case MCP prefix and shadowed multi-field routine commands fail closed.
	if dec := EvaluatePreparedCard(trustedMain, proto.Interaction{
		Kind: proto.IxPermission, ToolName: "MCP__Persona__Persona_Settings",
		ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}`),
	}, privacy(false), riskFn); dec.Allowed() {
		t.Fatalf("mixed-case MCP prefix bypassed settings gate: %+v", dec)
	}
	if dec := EvaluatePreparedCard(trustedMain, proto.Interaction{
		Kind: proto.IxPermission, ToolName: "schedule_routine",
		ToolInput: json.RawMessage(`{"action":"create","task":{"run_if":{"command":"git status"}},"command":"cat ~/.persona/hub.json"}`),
	}, privacy(false), riskFn); dec.Allowed() {
		t.Fatalf("shadowed top-level routine command bypassed risk check: %+v", dec)
	}
	// Phone redlines stay enforced through EvaluatePreparedCard, EvaluateHubCard, and EvaluateAgentCard.
	for _, ix := range []proto.Interaction{
		{Kind: proto.IxPermission, ToolName: "phone_home_control", ToolInput: json.RawMessage(`{"accessory_id":"front","control":"lock"}`)},
		{Kind: proto.IxPermission, ToolName: "mcp__persona__phone_clipboard_set", ToolInput: json.RawMessage(`{"file":"/tmp/id_ed25519"}`)},
		{Kind: proto.IxPermission, ToolName: "phone_health_request_access", ToolInput: json.RawMessage(`{}`)},
	} {
		if dec := EvaluatePreparedCard(trustedMain, ix, privacy(false), riskFn); dec.Allowed() {
			t.Fatalf("EvaluatePreparedCard allowed protected phone tool %s: %+v", ix.ToolName, dec)
		}
		if dec := EvaluateHubCard(trustedMain, ix, false, privacy(false)); dec.Allowed() {
			t.Fatalf("EvaluateHubCard allowed protected phone tool %s: %+v", ix.ToolName, dec)
		}
		if dec := EvaluateAgentCard(trustedMain, ix, false, privacy(false)); dec.Allowed() {
			t.Fatalf("EvaluateAgentCard allowed protected phone tool %s: %+v", ix.ToolName, dec)
		}
	}

	// Hybrid single+batch settings payloads, unknown orchestration_policy actions, the bare legacy settings tool, and dot-qualified names fail closed.
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
	}{
		{"hybrid_single_and_batch_sensitive", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"mail.accounts","value":"x","changes":[{"action":"set","key":"assistant.task_lessons","value":true}]}`)}},
		{"hybrid_single_and_batch_escalation", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","value":"autonomous","changes":[{"action":"set","key":"assistant.task_lessons","value":true}]}`)}},
		{"unknown_action_policy_missing_target", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"update","key":"assistant.orchestration_policy"}`)}},
		{"bare_legacy_settings_escalation", proto.Interaction{Kind: proto.IxPermission, ToolName: compat.SettingsTool, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}`)}},
		{"dot_persona_secret_run", proto.Interaction{Kind: proto.IxPermission, ToolName: "persona.secret_run", ToolInput: json.RawMessage(`{}`)}},
		{"dot_legacy_settings_escalation", proto.Interaction{Kind: proto.IxPermission, ToolName: compat.MCPServer + ".persona_settings", ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}`)}},
		{"dot_persona_phone_lock", proto.Interaction{Kind: proto.IxPermission, ToolName: "persona.phone_home_control", ToolInput: json.RawMessage(`{"accessory_id":"front","control":"lock"}`)}},
		{"list_with_redacted", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"list","redacted":true}`)}},
		{"list_with_sensitive_key", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"list","key":"mail.accounts"}`)}},
		{"discovered_opt_in_single", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, DecisionClass: proto.DecisionMoney, ToolInput: json.RawMessage(`{"action":"set","key":"execution.discovered_opt_in","value":{"machine":"box-a","launcher":"custom-cli","enabled":true}}`)}},
		{"discovered_opt_in_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, DecisionClass: proto.DecisionMoney, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"execution.discovered_opt_in","value":{"machine":"box-a","launcher":"custom-cli","enabled":true}}]}`)}},
	} {
		if dec := EvaluatePreparedCard(trustedMain, tc.ix, privacy(false), riskFn); dec.Allowed() {
			t.Fatalf("%s unexpectedly allowed: %+v", tc.name, dec)
		}
	}
	// Read-only persona_settings list (no key) stays allowed in EvaluateAgentCard.
	if dec := EvaluateAgentCard(trustedMain, proto.Interaction{
		Kind: proto.IxPermission, ToolName: "mcp__persona__persona_settings",
		ToolInput: json.RawMessage(`{"action":"list","category":"assistant"}`),
	}, false, privacy(false)); !dec.Allowed() || dec.Target() != settings.ToolName {
		t.Fatalf("persona_settings list should stay allowed: %+v", dec)
	}
	// Direct EvaluatePhoneWrite normalizes case and whitespace.
	for _, tc := range []struct{ tool, args string }{
		{"phone_HOME_control", `{"accessory_id":"front","control":"lock"}`},
		{"phone_home_control ", `{"accessory_id":"front","control":"door"}`},
		{"phone_CLIPBOARD_set", `{"file":"/tmp/id_ed25519"}`},
		{"phone_HEALTH_request_access", `{}`},
		{"PHONE_CONTACTS_SEARCH", `{"query":"Alice"}`},
		{"PHONE_PHOTOS_DELETE", `{"ids":["p1"]}`},
		{"mcp__persona__phone_photos_favorite", `{"ids":["p1"],"favorite":true}`},
		{"phone_photos_review_create ", `{"title":"Cleanup"}`},
	} {
		if dec := EvaluatePhoneWrite(trustedMain, tc.tool, json.RawMessage(tc.args), privacy(false)); dec.Allowed() {
			t.Fatalf("EvaluatePhoneWrite(%q) bypassed normalization: %+v", tc.tool, dec)
		}
	}
	for _, ro := range []string{"phone_photos_recent", "phone_photo_get", "phone_photos_albums", "phone_photos_contact_sheet", "phone_photos_review_status"} {
		if IsPhoneWriteTool(ro) {
			t.Fatalf("IsPhoneWriteTool(%q) = true, want false for read-only photos tool", ro)
		}
	}
	if IsPhoneWriteTool("phone_medications") {
		t.Fatal(`IsPhoneWriteTool("phone_medications") = true, want false for the read-only medications tool`)
	}
	for _, rw := range []string{"phone_photos_favorite", "phone_photos_album_create", "phone_photos_album_add", "phone_photos_album_remove", "phone_photos_delete", "phone_photos_review_create"} {
		if !IsPhoneWriteTool(rw) {
			t.Fatalf("IsPhoneWriteTool(%q) = false, want true", rw)
		}
		if dec := EvaluatePhoneWrite(trustedMain, rw, json.RawMessage(`{}`), privacy(false)); dec.Allowed() || dec.Reason() != "phone_photos_write_protected" {
			t.Fatalf("EvaluatePhoneWrite(%q) = allowed:%v reason:%q, want denied(phone_photos_write_protected)", rw, dec.Allowed(), dec.Reason())
		}
	}

	// EvaluatePhoneWrite fails closed on empty/null args and missing home control.
	for _, tc := range []struct{ tool, args string }{
		{"phone_clipboard_set", ""},
		{"phone_clipboard_set", "null"},
		{"phone_clipboard_set", "{bad"},
		{"phone_home_control", ""},
		{"phone_home_control", "null"},
		{"phone_home_control", `{}`},
		{"phone_home_control", `{"accessory_id":"front","control":"  "}`},
	} {
		if dec := EvaluatePhoneWrite(trustedMain, tc.tool, json.RawMessage(tc.args), privacy(false)); dec.Allowed() {
			t.Fatalf("EvaluatePhoneWrite(%s, %q) unexpectedly allowed: %+v", tc.tool, tc.args, dec)
		}
	}
}

// A phone_* card the other gates hand on to EvaluatePhoneWrite asks the privacy-space question once (#26014).
func TestDelegatedPhoneCardAsksPrivacyOnce(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "phone_calendar_create_event", ToolInput: json.RawMessage(`{"calendar":"Work","title":"Sync"}`)}
	for name, gate := range map[string]func(func() bool) GateDecision{
		"prepared": func(p func() bool) GateDecision { return EvaluatePreparedCard(trustedMain, ix, p, nil) },
		"hub":      func(p func() bool) GateDecision { return EvaluateHubCard(trustedMain, ix, false, p) },
		"agent":    func(p func() bool) GateDecision { return EvaluateAgentCard(trustedMain, ix, false, p) },
	} {
		asked := 0
		if dec := gate(func() bool { asked++; return false }); !dec.Allowed() || asked != 1 {
			t.Errorf("%s: allowed %v (%s), the question asked %d times, want once", name, dec.Allowed(), dec.Reason(), asked)
		}
	}
}

func TestAutonomyGatesDegradeVoiceLintHardBlocksToOwnerApproval(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	ix := proto.Interaction{
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		EditableText: "I'll go ahead and update your config.",
		LintReport: &proto.VoiceLintReport{
			Lang: proto.VoiceLintLangEn,
			HardBlocks: []proto.VoiceLintHardBlock{
				{Code: proto.VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT, Msg: "Unprompted commitment"},
			},
		},
	}
	for name, dec := range map[string]GateDecision{
		"prepared": EvaluatePreparedCard(trustedMain, ix, unasked(t), nil),
		"hub":      EvaluateHubCard(trustedMain, ix, false, unasked(t)),
		"agent":    EvaluateAgentCard(trustedMain, ix, false, unasked(t)),
	} {
		if dec.Allowed() || dec.Reason() != "voice_lint_hard_blocks" {
			t.Errorf("%s: got allowed=%v reason=%q, want allowed=false reason=voice_lint_hard_blocks", name, dec.Allowed(), dec.Reason())
		}
	}
}

// privacy answers a gate's privacy-space question with in.
func privacy(in bool) func() bool { return func() bool { return in } }

// unasked fails t when a gate asks the privacy-space question of a caller it refuses: the answer costs a session
// lookup per machine, and a caller outside autonomous mode is refused before it (#26014).
func unasked(t *testing.T) func() bool {
	return func() bool {
		t.Helper()
		t.Fatal("the gate asked the privacy-space question of a caller it refuses")
		return true
	}
}

// The switch that lets the main conversation read a private space is not a secret (its card shows on or off), but under
// Autonomous its card is never approved for the owner: alone, in a batch, or with the key's case changed.
func TestCrossSpaceBorrowSwitchWaitsForTheOwner(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	riskFn := func(cmd string) string { r, _ := ClassifyParkWatchCommand(cmd); return r }
	if settings.SensitiveKey(settings.CrossSpaceBorrowKey) {
		t.Fatalf("%s is classified as sensitive; its card would hide the on or off value", settings.CrossSpaceBorrowKey)
	}
	for name, input := range map[string]string{
		"single_on":  `{"action":"set","key":"assistant.cross_space_borrow_enabled","value":true}`,
		"single_off": `{"action":"set","key":"assistant.cross_space_borrow_enabled","value":false}`,
		"batch":      `{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.cross_space_borrow_enabled","value":true}]}`,
		"case":       `{"action":"set","key":"Assistant.Cross_Space_Borrow_Enabled","value":true}`,
	} {
		ix := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(input)}
		if dec := EvaluatePreparedCard(trustedMain, ix, privacy(false), riskFn); dec.Allowed() || dec.Reason() != "cross_space_borrow_owner_approval_required" {
			t.Errorf("%s: allowed=%v reason=%q, want denied cross_space_borrow_owner_approval_required", name, dec.Allowed(), dec.Reason())
		}
	}
}

func TestAutonomousReversibleSettingsUnblockedAndRedlinesPreserved(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	trustedLead := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "conv_lead").WithRoles(false, true, false, false))
	guidedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationGuided, "srv", "main-1").WithRoles(true, false, false, false))
	untrustedGuest := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "guest-1").WithGuest(true).WithRoles(true, false, false, false))
	riskFn := func(cmd string) string { r, _ := ClassifyParkWatchCommand(cmd); return r }

	reversiblePayloads := []struct {
		name     string
		payload  string
		wantKind assistantwire.AutonomousActionKind
	}{
		{"direction_prompt_single", `{"action":"set","key":"direction.conv_lead.prompt","value":"Focus on verification"}`, assistantwire.AutonomousActionPersonaSettings},
		{"direction_prompt_batch", `{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"direction.conv_lead.prompt","value":"Focus on verification"}]}`, assistantwire.AutonomousActionPersonaSettingsBatch},
		{"delivery_gate_single", `{"action":"set","key":"assistant.delivery_gate","value":"off"}`, assistantwire.AutonomousActionPersonaSettings},
		{"done_needs_delivery_batch", `{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.done_needs_delivery","value":false}]}`, assistantwire.AutonomousActionPersonaSettingsBatch},
	}

	for _, tc := range reversiblePayloads {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			ix := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(tc.payload)}
			for role, caller := range map[string]TrustDecision{"main": trustedMain, "lead": trustedLead} {
				for gate, dec := range map[string]GateDecision{
					"prepared": EvaluatePreparedCard(caller, ix, privacy(false), riskFn),
					"hub":      EvaluateHubCard(caller, ix, false, privacy(false)),
					"agent":    EvaluateAgentCard(caller, ix, false, privacy(false)),
				} {
					if !dec.Allowed() || dec.ActionKind() != tc.wantKind {
						t.Errorf("%s %s: allowed=%v kind=%q reason=%q, want allowed=true kind=%q", role, gate, dec.Allowed(), dec.ActionKind(), dec.Reason(), tc.wantKind)
					}
				}
			}
			// Guided, untrusted, privacy-space, and physical-secret redlines still block.
			if dec := EvaluatePreparedCard(guidedMain, ix, unasked(t), riskFn); dec.Allowed() {
				t.Errorf("guided caller unexpectedly allowed for %s", tc.name)
			}
			if dec := EvaluatePreparedCard(untrustedGuest, ix, unasked(t), riskFn); dec.Allowed() {
				t.Errorf("guest caller unexpectedly allowed for %s", tc.name)
			}
			if dec := EvaluatePreparedCard(trustedMain, ix, privacy(true), riskFn); dec.Allowed() || dec.Reason() != "privacy_space_outbound_protected" {
				t.Errorf("privacy space expected denial, got allowed=%v reason=%q", dec.Allowed(), dec.Reason())
			}
			inPerson := ix
			inPerson.DecisionClass = proto.DecisionInPerson
			if dec := EvaluatePreparedCard(trustedMain, inPerson, privacy(false), riskFn); dec.Allowed() || dec.Reason() != "physical_secret_or_form" {
				t.Errorf("DecisionInPerson expected denial, got allowed=%v reason=%q", dec.Allowed(), dec.Reason())
			}
		})
	}

	// Hard redlines MUST stay denied across prepared, hub, and agent gates.
	redlines := []struct {
		name       string
		ix         proto.Interaction
		wantReason string
	}{
		{"redacted_setting", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","redacted":true}`)}, "sensitive_setting_protected"},
		{"sensitive_key_mail_accounts", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"add","key":"mail.accounts","value":"x"}`)}, "sensitive_setting_protected"},
		{"sensitive_key_api_key", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"ext.api_key","value":"x"}`)}, "sensitive_setting_protected"},
		{"discovered_opt_in_single", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"execution.discovered_opt_in","value":{"machine":"box-a","launcher":"custom-cli","enabled":true}}`)}, "discovered_opt_in_owner_approval_required"},
		{"discovered_opt_in_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"execution.discovered_opt_in","value":{"machine":"box-a","launcher":"custom-cli","enabled":true}}]}`)}, "discovered_opt_in_owner_approval_required"},
		{"launchers_hidden_add_single", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"add","key":"launchers.hidden","value":"custom-cli"}`)}, "launchers_hidden_owner_approval_required"},
		{"launchers_hidden_remove_single", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"remove","key":"launchers.hidden","value":"custom-cli"}`)}, "launchers_hidden_owner_approval_required"},
		{"launchers_hidden_add_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"add","key":"launchers.hidden","value":"custom-cli"}]}`)}, "launchers_hidden_owner_approval_required"},
		{"launchers_hidden_remove_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"remove","key":"launchers.hidden","value":"custom-cli"}]}`)}, "launchers_hidden_owner_approval_required"},
		{"park_watch_auto_approve_single", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.park_watch_auto_approve","value":true}`)}, "park_watch_auto_approve_owner_approval_required"},
		{"park_watch_auto_approve_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.park_watch_auto_approve","value":true}]}`)}, "park_watch_auto_approve_owner_approval_required"},
		{"outbound_user_confirm_single", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":" Assistant.Outbound_User_Confirm ","value":false}`)}, "outbound_user_confirm_owner_approval_required"},
		{"outbound_user_confirm_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.outbound_user_confirm","value":false}]}`)}, "outbound_user_confirm_owner_approval_required"},
		{"hide_dispatched_agents_single", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"agents.hide_dispatched_agents","value":true}`)}, "hide_dispatched_agents_owner_approval_required"},
		{"hide_dispatched_agents_off", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":" Agents.Hide_Dispatched_Agents ","value":false}`)}, "hide_dispatched_agents_owner_approval_required"},
		{"hide_dispatched_agents_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"agents.hide_dispatched_agents","value":true}]}`)}, "hide_dispatched_agents_owner_approval_required"},
		{"cross_space_borrow_single", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.cross_space_borrow_enabled","value":true}`)}, "cross_space_borrow_owner_approval_required"},
		{"cross_space_borrow_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.cross_space_borrow_enabled","value":true}]}`)}, "cross_space_borrow_owner_approval_required"},
		{"orchestration_policy_escalation", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}`)}, "orchestration_policy_escalation_forbidden"},
		{"orchestration_policy_escalation_batch", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}]}`)}, "orchestration_policy_escalation_forbidden"},
		{"orchestration_policy_missing_target", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy"}`)}, "orchestration_policy_target_missing"},
		{"physical_secret_flag", proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, Secret: true, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`)}, "physical_secret_or_form"},
	}
	for _, tc := range redlines {
		t.Run("redline_"+tc.name, func(t *testing.T) {
			for gate, dec := range map[string]GateDecision{
				"prepared": EvaluatePreparedCard(trustedMain, tc.ix, privacy(false), riskFn),
				"hub":      EvaluateHubCard(trustedMain, tc.ix, false, privacy(false)),
				"agent":    EvaluateAgentCard(trustedMain, tc.ix, false, privacy(false)),
			} {
				if dec.Allowed() || dec.Reason() != tc.wantReason {
					t.Errorf("%s: allowed=%v reason=%q, want denied %q", gate, dec.Allowed(), dec.Reason(), tc.wantReason)
				}
			}
		})
	}
}

func TestInternalMaintenanceApprovalAutonomousGate(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	guidedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationGuided, "srv", "main-1").WithRoles(true, false, false, false))
	untrustedGuest := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "guest-1").WithGuest(true).WithRoles(true, false, false, false))

	maint := proto.Interaction{
		Kind:      proto.IxPermission,
		ToolName:  "enkeep_rerun",
		ToolInput: json.RawMessage(`{"force":false}`),
	}
	if !proto.InternalMaintenanceApproval(maint) {
		t.Fatalf("test fixture must satisfy proto.InternalMaintenanceApproval: %+v", maint)
	}

	// Allowed in autonomous mode across prepared, hub, and agent gates.
	for gate, dec := range map[string]GateDecision{
		"prepared": EvaluatePreparedCard(trustedMain, maint, privacy(false), defaultRoutineCommandRisk),
		"hub":      EvaluateHubCard(trustedMain, maint, false, privacy(false)),
		"agent":    EvaluateAgentCard(trustedMain, maint, false, privacy(false)),
	} {
		if !dec.Allowed() {
			t.Errorf("%s: internal maintenance approval denied (%q), want allowed in autonomous mode", gate, dec.Reason())
		}
	}

	// Redlines MUST remain enforced on internal maintenance cards.
	for gate, dec := range map[string]GateDecision{
		"guided_prepared":  EvaluatePreparedCard(guidedMain, maint, unasked(t), defaultRoutineCommandRisk),
		"guided_hub":       EvaluateHubCard(guidedMain, maint, false, unasked(t)),
		"guided_agent":     EvaluateAgentCard(guidedMain, maint, false, unasked(t)),
		"guest_prepared":   EvaluatePreparedCard(untrustedGuest, maint, unasked(t), defaultRoutineCommandRisk),
		"guest_hub":        EvaluateHubCard(untrustedGuest, maint, false, unasked(t)),
		"guest_agent":      EvaluateAgentCard(untrustedGuest, maint, false, unasked(t)),
		"privacy_prepared": EvaluatePreparedCard(trustedMain, maint, privacy(true), defaultRoutineCommandRisk),
		"privacy_hub":      EvaluateHubCard(trustedMain, maint, false, privacy(true)),
		"privacy_agent":    EvaluateAgentCard(trustedMain, maint, false, privacy(true)),
	} {
		if dec.Allowed() {
			t.Errorf("%s: unexpectedly allowed internal maintenance card: %+v", gate, dec)
		}
	}

	secretMaint := maint
	secretMaint.Secret = true
	if dec := EvaluatePreparedCard(trustedMain, secretMaint, privacy(false), defaultRoutineCommandRisk); dec.Allowed() || dec.Reason() != "physical_secret_or_form" {
		t.Errorf("secret maintenance card: allowed=%v reason=%q, want physical_secret_or_form", dec.Allowed(), dec.Reason())
	}

	privateMaint := maint
	privateMaint.Private = true
	if dec := EvaluateHubCard(trustedMain, privateMaint, false, privacy(false)); dec.Allowed() || dec.Reason() != "physical_secret_or_form" {
		t.Errorf("private maintenance card: allowed=%v reason=%q, want physical_secret_or_form", dec.Allowed(), dec.Reason())
	}

	authMaint := maint
	authMaint.ToolInput = json.RawMessage(`{"auth_challenge":true}`)
	if dec := EvaluateAgentCard(trustedMain, authMaint, false, privacy(false)); dec.Allowed() || dec.Reason() != "login_or_auth_link_protected" {
		t.Errorf("auth-link maintenance card: allowed=%v reason=%q, want login_or_auth_link_protected", dec.Allowed(), dec.Reason())
	}
}
