package autonomy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The owner-conversation and trusted-schedule roles: admitted only in autonomous mode, after every taint check, and
// ranked below the internal session-chain roles.
func TestEvaluateCallerOwnerConversationAndTrustedScheduleMatrix(t *testing.T) {
	owner := func(policy string) CallerContext {
		return NewCallerContext(policy, "srv", "owner-1").WithOwnerConversation(true)
	}
	sched := func(policy string) CallerContext {
		return NewCallerContext(policy, "srv", "run-1").WithTrustedSchedule(true)
	}

	// 1. guided, model_led, empty and unknown tiers deny both roles exactly as before.
	for _, policy := range []string{"", settings.OrchestrationGuided, settings.LegacyOrchestrationModelLed, "future_tier"} {
		for name, cc := range map[string]CallerContext{"owner": owner(policy), "schedule": sched(policy)} {
			if d := EvaluateCaller(cc); d.Allowed() || d.Reason() != "policy_not_autonomous" || d.Role() != "" {
				t.Fatalf("%s policy=%q: allowed=%v role=%q reason=%q, want policy_not_autonomous", name, policy, d.Allowed(), d.Role(), d.Reason())
			}
		}
	}

	// 2. autonomous admits each role with its own audit role and reason.
	for _, tc := range []struct {
		name   string
		cc     CallerContext
		role   assistantwire.AutonomousCallerRole
		reason string
	}{
		{"owner_conversation", owner(settings.OrchestrationAutonomous), assistantwire.AutonomousCallerOwnerConversation, "trusted_owner_conversation"},
		{"trusted_schedule", sched(settings.OrchestrationAutonomous), assistantwire.AutonomousCallerTrustedSchedule, "trusted_schedule_run"},
		{"schedule_over_owner", sched(settings.OrchestrationAutonomous).WithOwnerConversation(true), assistantwire.AutonomousCallerTrustedSchedule, "trusted_schedule_run"},
		{"supervised_over_schedule", sched(settings.OrchestrationAutonomous).WithRoles(false, false, false, true), assistantwire.AutonomousCallerSupervisedTask, "trusted_supervised_task_chain"},
		{"main_over_owner", owner(settings.OrchestrationAutonomous).WithRoles(true, false, false, false), assistantwire.AutonomousCallerMain, "trusted_main"},
	} {
		d := EvaluateCaller(tc.cc)
		if !d.Allowed() || d.Role() != tc.role || d.Reason() != tc.reason || !d.Role().Valid() {
			t.Fatalf("%s: allowed=%v role=%q reason=%q, want role %q reason %q", tc.name, d.Allowed(), d.Role(), d.Reason(), tc.role, tc.reason)
		}
	}

	// 3. Every taint vetoes both roles, in the same order as for the internal roles.
	taints := []struct {
		name   string
		taint  func(CallerContext) CallerContext
		reason string
	}{
		{"unauthenticated", func(c CallerContext) CallerContext { return c.WithUnauthenticated(true) }, "unauthenticated_caller"},
		{"trust_verification_error", func(c CallerContext) CallerContext { return c.WithTrustVerificationError(true) }, "trust_verification_unavailable"},
		{"web_bundle_review", func(c CallerContext) CallerContext { return c.WithWebBundleReview(true) }, "web_bundle_review_session"},
		{"guest", func(c CallerContext) CallerContext { return c.WithGuest(true) }, "guest_session"},
		{"external_watch_wake", func(c CallerContext) CallerContext { return c.WithExternalWatchWake(true) }, "external_watch_wake_turn"},
		{"external_origin", func(c CallerContext) CallerContext { return c.WithExternalOrigin(true) }, "external_origin_session"},
		{"external_data_turn", func(c CallerContext) CallerContext { return c.WithExternalDataTurn(true) }, "external_data_turn"},
		{"all_taints_first_wins", func(c CallerContext) CallerContext {
			return c.WithTrustVerificationError(true).WithGuest(true).WithExternalOrigin(true).WithExternalDataTurn(true)
		}, "trust_verification_unavailable"},
	}
	for _, tc := range taints {
		for name, cc := range map[string]CallerContext{"owner": owner(settings.OrchestrationAutonomous), "schedule": sched(settings.OrchestrationAutonomous)} {
			d := EvaluateCaller(tc.taint(cc))
			wantEmptyRole := tc.name != "external_data_turn"
			if d.Allowed() || d.Reason() != tc.reason || (wantEmptyRole && d.Role() != "") || (!wantEmptyRole && !d.AllowedForInternalLowRisk()) {
				t.Fatalf("%s %s: allowed=%v lowRisk=%v role=%q reason=%q, want %q", name, tc.name, d.Allowed(), d.AllowedForInternalLowRisk(), d.Role(), d.Reason(), tc.reason)
			}
		}
	}

	// 4. Missing identity fails closed even with both roles claimed.
	for _, cc := range []CallerContext{
		NewCallerContext(settings.OrchestrationAutonomous, "", "owner-1").WithOwnerConversation(true).WithTrustedSchedule(true),
		NewCallerContext(settings.OrchestrationAutonomous, "srv", " ").WithOwnerConversation(true).WithTrustedSchedule(true),
	} {
		if d := EvaluateCaller(cc); d.Allowed() || d.Reason() != "unauthenticated_caller" {
			t.Fatalf("missing identity: allowed=%v reason=%q", d.Allowed(), d.Reason())
		}
	}

	// 5. An unregistered session (no role the server verified) stays untrusted; a role set then cleared does too.
	for _, cc := range []CallerContext{
		NewCallerContext(settings.OrchestrationAutonomous, "srv", "stranger"),
		owner(settings.OrchestrationAutonomous).WithOwnerConversation(false),
		sched(settings.OrchestrationAutonomous).WithTrustedSchedule(false),
	} {
		if d := EvaluateCaller(cc); d.Allowed() || d.Reason() != "untrusted_caller_role" {
			t.Fatalf("unverified caller: allowed=%v reason=%q", d.Allowed(), d.Reason())
		}
	}
}

func TestAutonomousWireEnumsStayBackwardCompatible(t *testing.T) {
	for _, r := range []assistantwire.AutonomousCallerRole{
		assistantwire.AutonomousCallerMain, assistantwire.AutonomousCallerDirectionLeader, assistantwire.AutonomousCallerBackgroundSupervisor,
		assistantwire.AutonomousCallerSupervisedTask, "owner_conversation", "trusted_schedule",
	} {
		if !r.Valid() {
			t.Fatalf("role %q not valid", r)
		}
	}
	if assistantwire.AutonomousCallerRole("owner").Valid() || !assistantwire.AutonomousActionKind("todo_manage").Valid() ||
		assistantwire.AutonomousActionTodoManage != "todo_manage" {
		t.Fatal("unexpected wire enum validity")
	}
}
