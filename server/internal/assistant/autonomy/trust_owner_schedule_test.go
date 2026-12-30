package autonomy

import (
	"context"
	"errors"
	"strings"
	"testing"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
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
	for _, policy := range []string{"", permissions.OrchestrationGuided, permissions.LegacyOrchestrationModelLed, "future_tier"} {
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
		{"owner_conversation", owner(permissions.OrchestrationAutonomous), assistantwire.AutonomousCallerOwnerConversation, "trusted_owner_conversation"},
		{"trusted_schedule", sched(permissions.OrchestrationAutonomous), assistantwire.AutonomousCallerTrustedSchedule, "trusted_schedule_run"},
		{"schedule_over_owner", sched(permissions.OrchestrationAutonomous).WithOwnerConversation(true), assistantwire.AutonomousCallerTrustedSchedule, "trusted_schedule_run"},
		{"supervised_over_schedule", sched(permissions.OrchestrationAutonomous).WithRoles(false, false, false, true), assistantwire.AutonomousCallerSupervisedTask, "trusted_supervised_task_chain"},
		{"main_over_owner", owner(permissions.OrchestrationAutonomous).WithRoles(true, false, false, false), assistantwire.AutonomousCallerMain, "trusted_main"},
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
		for name, cc := range map[string]CallerContext{"owner": owner(permissions.OrchestrationAutonomous), "schedule": sched(permissions.OrchestrationAutonomous)} {
			d := EvaluateCaller(tc.taint(cc))
			wantEmptyRole := tc.name != "external_data_turn"
			if d.Allowed() || d.Reason() != tc.reason || (wantEmptyRole && d.Role() != "") || (!wantEmptyRole && !d.AllowedForInternalLowRisk()) {
				t.Fatalf("%s %s: allowed=%v lowRisk=%v role=%q reason=%q, want %q", name, tc.name, d.Allowed(), d.AllowedForInternalLowRisk(), d.Role(), d.Reason(), tc.reason)
			}
		}
	}

	// 4. Missing identity fails closed even with both roles claimed.
	for _, cc := range []CallerContext{
		NewCallerContext(permissions.OrchestrationAutonomous, "", "owner-1").WithOwnerConversation(true).WithTrustedSchedule(true),
		NewCallerContext(permissions.OrchestrationAutonomous, "srv", " ").WithOwnerConversation(true).WithTrustedSchedule(true),
	} {
		if d := EvaluateCaller(cc); d.Allowed() || d.Reason() != "unauthenticated_caller" {
			t.Fatalf("missing identity: allowed=%v reason=%q", d.Allowed(), d.Reason())
		}
	}

	// 5. An unregistered session (no role the server verified) stays untrusted; a role set then cleared does too.
	for _, cc := range []CallerContext{
		NewCallerContext(permissions.OrchestrationAutonomous, "srv", "stranger"),
		owner(permissions.OrchestrationAutonomous).WithOwnerConversation(false),
		sched(permissions.OrchestrationAutonomous).WithTrustedSchedule(false),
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

func TestOwnerChannelTaskPlanEligibleMatrixAndProperty(t *testing.T) {
	for _, tc := range []struct {
		name        string
		by, origin  string
		visitor     bool
		dm, tree    string
		sameMachine bool
		spaceBlock  bool
		want        bool
	}{
		{"owner_lark_agent", "start", "lark_agent", false, "", "", true, false, true},
		{"owner_channel", "start", "channel", false, "", "", true, false, true},
		{"backfill_lark_agent_denied", "backfill", "lark_agent", false, "", "", true, false, false},
		{"empty_by_denied", "", "channel", false, "", "", true, false, false},
		{"visitor_flag_denied", "start", "lark_agent", true, "", "", true, false, false},
		{"dm_visitor_denied", "start", "channel", false, "dm-root", "", true, false, false},
		{"visitor_tree_denied", "start", "channel", false, "", "visitor-root", true, false, false},
		{"unsure_visitor_tree_denied", "start", "lark_agent", false, "", "unsure", true, false, false},
		{"other_machine_denied", "start", "lark_agent", false, "", "", false, false, false},
		{"privacy_space_denied", "start", "lark_agent", false, "", "", true, true, false},
		{"extension_origin_denied", "start", "extension", false, "", "", true, false, false},
		{"inbox_origin_denied", "start", "inbox", false, "", "", true, false, false},
		{"meeting_origin_denied", "start", "meeting", false, "", "", true, false, false},
		{"aside_origin_denied", "start", "aside", false, "", "", true, false, false},
		{"task_origin_denied", "start", "task", false, "", "", true, false, false},
		{"user_origin_not_channel_helper", "start", "user", false, "", "", true, false, false},
	} {
		if got := OwnerChannelTaskPlanEligible(tc.by, tc.origin, tc.visitor, tc.dm, tc.tree, tc.sameMachine, tc.spaceBlock); got != tc.want {
			t.Errorf("%s: OwnerChannelTaskPlanEligible = %v, want %v", tc.name, got, tc.want)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		by := rapid.SampledFrom([]string{"", "start", "backfill", "other"}).Draw(rt, "by")
		origin := rapid.SampledFrom([]string{"", "lark_agent", "channel", "user", "extension", "inbox", "meeting", "aside", "task", "spawned"}).Draw(rt, "origin")
		visitor := rapid.Bool().Draw(rt, "visitor")
		dm := rapid.SampledFrom([]string{"", "dm-1"}).Draw(rt, "dm")
		tree := rapid.SampledFrom([]string{"", "v-1", "unsure"}).Draw(rt, "tree")
		sameMachine := rapid.Bool().Draw(rt, "sameMachine")
		spaceBlocked := rapid.Bool().Draw(rt, "spaceBlocked")
		got := OwnerChannelTaskPlanEligible(by, origin, visitor, dm, tree, sameMachine, spaceBlocked)
		want := by == "start" && (origin == "lark_agent" || origin == "channel") &&
			!visitor && dm == "" && tree == "" && sameMachine && !spaceBlocked
		if got != want {
			rt.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestOwnerChannelAppTurnCardPredicatesMatrixAndProperty(t *testing.T) {
	permOutward := proto.Interaction{Kind: proto.IxPermission, ToolName: "exampleim_send", OutwardWrite: true}
	permMsgSend := proto.Interaction{Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true}
	permSettings := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName}
	permRepo := proto.Interaction{Kind: proto.IxPermission, ToolName: "repository_add"}
	permSchedule := proto.Interaction{Kind: proto.IxPermission, ToolName: "schedule_followup"}
	permWatch := proto.Interaction{Kind: proto.IxPermission, ToolName: "watch_source"}
	permBash := proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"}

	for _, tc := range []struct {
		name             string
		ix               proto.Interaction
		op               approvalops.Operation
		confirm, preview bool
		want             bool
	}{
		{"ext_outward_off_preview_on", permOutward, approvalops.Operation{OwnerOnly: true, OutwardUserConfirmable: true}, false, true, true},
		{"ext_outward_confirm_on_denied", permOutward, approvalops.Operation{OwnerOnly: true, OutwardUserConfirmable: true}, true, true, false},
		{"ext_outward_preview_off_denied", permOutward, approvalops.Operation{OwnerOnly: true, OutwardUserConfirmable: true}, false, false, false},
		{"ext_outward_flag_false_denied", proto.Interaction{Kind: proto.IxPermission, ToolName: "exampleim_send", OutwardWrite: false}, approvalops.Operation{OwnerOnly: true, OutwardUserConfirmable: true}, false, true, false},
		{"ext_plain_owner_only_denied", permOutward, approvalops.Operation{OwnerOnly: true, OutwardUserConfirmable: false}, false, true, false},
		{"message_send_non_owner_only", permMsgSend, approvalops.Operation{OwnerOnly: false}, false, true, true},
		{"message_send_owner_only_denied", permMsgSend, approvalops.Operation{OwnerOnly: true}, false, true, false},
		{"message_send_confirm_on_denied", permMsgSend, approvalops.Operation{OwnerOnly: false}, true, true, false},
		{"message_send_preview_off_denied", permMsgSend, approvalops.Operation{OwnerOnly: false}, false, false, false},
		{"non_permission_kind_denied", proto.Interaction{Kind: proto.IxPlan, ToolName: "exampleim_send", OutwardWrite: true}, approvalops.Operation{OutwardUserConfirmable: true}, false, true, false},
		{"persona_settings_denied", permSettings, approvalops.Operation{}, false, true, false},
		{"repository_add_denied", permRepo, approvalops.Operation{}, false, true, false},
		{"schedule_followup_denied", permSchedule, approvalops.Operation{}, false, true, false},
		{"watch_source_denied", permWatch, approvalops.Operation{}, false, true, false},
		{"bash_denied", permBash, approvalops.Operation{}, false, true, false},
	} {
		if got := PreparedCardAllowsOwnerChannelAppTurn(tc.ix, tc.op, tc.confirm, tc.preview); got != tc.want {
			t.Errorf("PreparedCardAllowsOwnerChannelAppTurn(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name                                string
		ix                                  proto.Interaction
		ownerOnlyExtWrite, confirm, preview bool
		want                                bool
	}{
		{"offered_ext_outward_allowed", permOutward, true, false, true, true},
		{"not_offered_ext_denied", permOutward, false, false, true, false},
		{"confirm_on_denied", permOutward, true, true, true, false},
		{"preview_off_denied", permOutward, true, false, false, false},
		{"outward_write_false_denied", proto.Interaction{Kind: proto.IxPermission, ToolName: "exampleim_send"}, true, false, true, false},
		{"non_permission_denied", proto.Interaction{Kind: proto.IxQuestion, ToolName: "exampleim_send", OutwardWrite: true}, true, false, true, false},
	} {
		if got := HubCardAllowsOwnerChannelAppTurn(tc.ix, tc.ownerOnlyExtWrite, tc.confirm, tc.preview); got != tc.want {
			t.Errorf("HubCardAllowsOwnerChannelAppTurn(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	previewed := previewedSend(nil)
	if !AgentCardAllowsOwnerChannelAppTurn(previewed, false) {
		t.Fatal("AgentCardAllowsOwnerChannelAppTurn(previewed, confirm=false) = false, want true")
	}
	if AgentCardAllowsOwnerChannelAppTurn(previewed, true) {
		t.Fatal("AgentCardAllowsOwnerChannelAppTurn(previewed, confirm=true) = true, want false")
	}
	if AgentCardAllowsOwnerChannelAppTurn(permBash, false) {
		t.Fatal("AgentCardAllowsOwnerChannelAppTurn(Bash, confirm=false) = true, want false")
	}
	if AgentCardAllowsOwnerChannelAppTurn(previewedSend(func(ix *proto.Interaction) { ix.Kind = proto.IxPlan }), false) {
		t.Fatal("AgentCardAllowsOwnerChannelAppTurn(IxPlan) = true, want false")
	}

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{proto.IxPermission, proto.IxPlan, proto.IxQuestion, proto.IxElicitation, ""}).Draw(rt, "kind")
		tool := rapid.SampledFrom([]string{
			"message_send", "MESSAGE_SEND", "exampleim_send", settings.ToolName,
			"repository_add", "schedule_followup", "watch_source", "Bash", "",
		}).Draw(rt, "tool")
		outward := rapid.Bool().Draw(rt, "outward")
		ownerOnly := rapid.Bool().Draw(rt, "ownerOnly")
		confirmable := rapid.Bool().Draw(rt, "confirmable")
		confirm := rapid.Bool().Draw(rt, "confirm")
		preview := rapid.Bool().Draw(rt, "preview")

		ix := proto.Interaction{Kind: kind, ToolName: tool, OutwardWrite: outward}
		op := approvalops.Operation{OwnerOnly: ownerOnly, OutwardUserConfirmable: confirmable}

		gotPrepared := PreparedCardAllowsOwnerChannelAppTurn(ix, op, confirm, preview)
		wantPrepared := !confirm && kind == proto.IxPermission && preview &&
			((confirmable && outward) || (strings.EqualFold(tool, "message_send") && !ownerOnly))
		if gotPrepared != wantPrepared {
			rt.Fatalf("PreparedCardAllowsOwnerChannelAppTurn = %v, want %v", gotPrepared, wantPrepared)
		}

		// Sensitive non-outbound tools without OutwardUserConfirmable+OutwardWrite are never eligible.
		if !confirmable && !strings.EqualFold(tool, "message_send") && gotPrepared {
			rt.Fatalf("non-outbound tool %q unexpectedly eligible", tool)
		}

		ownerOnlyExtWrite := rapid.Bool().Draw(rt, "ownerOnlyExtWrite")
		gotHub := HubCardAllowsOwnerChannelAppTurn(ix, ownerOnlyExtWrite, confirm, preview)
		wantHub := ownerOnlyExtWrite && kind == proto.IxPermission && outward && !confirm && preview
		if gotHub != wantHub {
			rt.Fatalf("HubCardAllowsOwnerChannelAppTurn = %v, want %v", gotHub, wantHub)
		}
	})
}

func TestTurnOriginPageHumanItemsMatrixAndProperty(t *testing.T) {
	u1 := proto.Item{ID: "line1#0", Role: "user", Kind: proto.KindText, ClientMsgID: "c1", Text: "send report"}
	u2 := proto.Item{ID: "line2#0", Role: "user", Kind: proto.KindText, ClientMsgID: "c2", Text: "different"}
	sysWake := proto.Item{ID: "line3#0", Role: "system", Kind: proto.KindText, Wake: true, Text: "scheduled_task_fire"}
	asstWake := proto.Item{ID: "line3#1", Role: "assistant", Kind: proto.KindText, Wake: true, Text: "background wake"}
	userWake := proto.Item{ID: "line3#2", Role: "user", Kind: proto.KindText, Wake: true, ClientMsgID: "c1", Text: "send report"}
	nonUserTask := proto.Item{ID: "line4#0", Role: "system", Kind: proto.KindText, Task: &proto.TaskNote{Kind: "task", Title: "bg"}}
	nonUserSource := proto.Item{ID: "line5#0", Role: "system", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceScheduledTask}}
	userInjected := proto.Item{ID: "line6#0", Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedFollowup}, Text: "follow up"}
	userHubDispatched := proto.Item{ID: "line7#0", Role: "user", Kind: proto.KindText, ClientMsgID: "task-start:t1", Text: "send report"}
	userCI := proto.Item{ID: "line8#0", Role: "user", Kind: proto.KindText, ClientMsgID: "ci-123", Text: "send report"}
	userWaitWake := proto.Item{ID: "line9#0", Role: "user", Kind: proto.KindText, ClientMsgID: "wait-until:w1", Text: "wait wake"}
	userQueued := proto.Item{ID: "line10#0", Role: "user", Kind: proto.KindText, ClientMsgID: "c1", Queued: true, Text: "send report"}
	userBlank := proto.Item{ID: "line11#0", Role: "user", Kind: proto.KindText, ClientMsgID: "c1", Text: "   "}
	subagentToolResult := proto.Item{
		ID: "line12#0", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_sub_1",
		Task: &proto.TaskNote{Kind: "agent", TaskID: "sub-1", ToolUseID: "toolu_sub_1", Status: "completed", SyncResult: true},
		Text: "subagent summary",
	}
	queuedBackgroundSubagentReport := proto.Item{
		ID: "line12#1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_bg_1",
		Task: &proto.TaskNote{Kind: "agent", TaskID: "bg-1", ToolUseID: "toolu_bg_1", Status: "completed", Detail: "queued report"},
		Text: "queued background subagent report",
	}
	subagentWakeToolResult := proto.Item{
		ID: "line13#0", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_sub_2", Wake: true,
		Task: &proto.TaskNote{Kind: "agent", TaskID: "sub-2", ToolUseID: "toolu_sub_2", Status: "completed", SyncResult: true},
		Text: "background subagent wake",
	}

	for _, tc := range []struct {
		name     string
		page     proto.TurnOriginPage
		maxItems int
		wantOK   bool
		wantLen  int
	}{
		{"plain_items_ok", proto.TurnOriginPage{Items: []proto.Item{u1}}, 10, true, 1},
		{"ordinary_subagent_tool_result_ok", proto.TurnOriginPage{Items: []proto.Item{u1, subagentToolResult}}, 10, true, 2},
		{"ordinary_subagent_tool_result_with_origin_ok", proto.TurnOriginPage{
			Items:      []proto.Item{u1, subagentToolResult},
			TurnOrigin: &proto.TurnOrigin{Complete: true, AllRoleProvenance: true, Opening: &u1, UserItems: []proto.Item{u1}},
		}, 10, true, 1},
		{"queued_background_subagent_report_without_sync_result_denied", proto.TurnOriginPage{Items: []proto.Item{u1, queuedBackgroundSubagentReport}}, 10, false, 0},
		{"queued_background_subagent_report_in_turn_origin_denied", proto.TurnOriginPage{
			Items:      []proto.Item{u1, queuedBackgroundSubagentReport},
			TurnOrigin: &proto.TurnOrigin{Complete: true, AllRoleProvenance: true, Opening: &u1, UserItems: []proto.Item{u1, queuedBackgroundSubagentReport}},
		}, 10, false, 0},
		{"wake_subagent_tool_result_denied", proto.TurnOriginPage{Items: []proto.Item{u1, subagentWakeToolResult}}, 10, false, 0},
		{"empty_items_denied", proto.TurnOriginPage{}, 10, false, 0},
		{"partial_denied", proto.TurnOriginPage{Items: []proto.Item{u1}, Partial: true}, 10, false, 0},
		{"fallback_denied", proto.TurnOriginPage{Items: []proto.Item{u1}, Fallback: true}, 10, false, 0},
		{"capped_without_origin_denied", proto.TurnOriginPage{Items: []proto.Item{u1, u2}}, 2, false, 0},
		{"capped_with_older_node_origin_without_all_role_provenance_denied", proto.TurnOriginPage{
			Items:      []proto.Item{u1, u2},
			TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &u1, UserItems: []proto.Item{u1}},
		}, 2, false, 0},
		{"capped_with_complete_all_role_origin_ok", proto.TurnOriginPage{
			Items:      []proto.Item{u1, u2},
			TurnOrigin: &proto.TurnOrigin{Complete: true, AllRoleProvenance: true, Opening: &u1, UserItems: []proto.Item{u1}},
		}, 2, true, 1},
		{"uncapped_with_older_node_origin_ok", proto.TurnOriginPage{
			Items:      []proto.Item{u1},
			TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &u1, UserItems: []proto.Item{u1}},
		}, 10, true, 1},
		{"incomplete_origin_denied", proto.TurnOriginPage{
			Items:      []proto.Item{u1},
			TurnOrigin: &proto.TurnOrigin{Complete: false, Opening: &u1, UserItems: []proto.Item{u1}},
		}, 10, false, 0},
		{"nil_opening_denied", proto.TurnOriginPage{
			Items:      []proto.Item{u1},
			TurnOrigin: &proto.TurnOrigin{Complete: true, UserItems: []proto.Item{u1}},
		}, 10, false, 0},
		{"mismatched_opening_denied", proto.TurnOriginPage{
			Items:      []proto.Item{u1},
			TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &u2, UserItems: []proto.Item{u1}},
		}, 10, false, 0},
		{"mixed_system_wake_in_turn_origin_denied", proto.TurnOriginPage{
			Items:      []proto.Item{u1, sysWake},
			TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &u1, UserItems: []proto.Item{u1, sysWake}},
		}, 10, false, 0},
		{"mixed_assistant_wake_in_items_denied", proto.TurnOriginPage{
			Items: []proto.Item{u1, asstWake},
		}, 10, false, 0},
		{"mixed_user_wake_denied", proto.TurnOriginPage{
			Items: []proto.Item{u1, userWake},
		}, 10, false, 0},
		{"mixed_non_user_task_denied", proto.TurnOriginPage{
			Items: []proto.Item{u1, nonUserTask},
		}, 10, false, 0},
		{"mixed_non_user_task_in_page_items_with_turn_origin_denied", proto.TurnOriginPage{
			Items:      []proto.Item{u1, nonUserTask},
			TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &u1, UserItems: []proto.Item{u1}},
		}, 10, false, 0},
		{"mixed_non_user_task_in_turn_origin_denied", proto.TurnOriginPage{
			Items:      []proto.Item{u1, nonUserTask},
			TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &u1, UserItems: []proto.Item{u1, nonUserTask}},
		}, 10, false, 0},
		{"mixed_non_user_source_denied", proto.TurnOriginPage{
			Items: []proto.Item{u1, nonUserSource},
		}, 10, false, 0},
		{"mixed_non_user_source_in_page_items_with_turn_origin_denied", proto.TurnOriginPage{
			Items:      []proto.Item{u1, nonUserSource},
			TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &u1, UserItems: []proto.Item{u1}},
		}, 10, false, 0},
		{"mixed_user_injected_denied", proto.TurnOriginPage{
			Items: []proto.Item{u1, userInjected},
		}, 10, false, 0},
		{"hub_dispatched_client_msg_id_denied", proto.TurnOriginPage{
			Items: []proto.Item{userHubDispatched},
		}, 10, false, 0},
		{"ci_client_msg_id_denied", proto.TurnOriginPage{
			Items: []proto.Item{userCI},
		}, 10, false, 0},
		{"wait_until_wake_source_denied", proto.TurnOriginPage{
			Items: []proto.Item{u1, userWaitWake},
		}, 10, false, 0},
		{"queued_opening_denied", proto.TurnOriginPage{
			Items: []proto.Item{userQueued},
		}, 10, false, 0},
		{"blank_opening_denied", proto.TurnOriginPage{
			Items: []proto.Item{userBlank},
		}, 10, false, 0},
	} {
		got, ok := TurnOriginPageHumanItems(tc.page, tc.maxItems)
		if ok != tc.wantOK || len(got) != tc.wantLen {
			t.Errorf("%s: got (len=%d, ok=%v), want (len=%d, ok=%v)", tc.name, len(got), ok, tc.wantLen, tc.wantOK)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		partial := rapid.Bool().Draw(rt, "partial")
		fallback := rapid.Bool().Draw(rt, "fallback")
		itemCount := rapid.IntRange(0, 4).Draw(rt, "itemCount")
		maxItems := rapid.IntRange(1, 5).Draw(rt, "maxItems")
		hasOrigin := rapid.Bool().Draw(rt, "hasOrigin")
		complete := rapid.Bool().Draw(rt, "complete")
		allRoleProv := rapid.Bool().Draw(rt, "allRoleProv")
		openingMatches := rapid.Bool().Draw(rt, "openingMatches")
		userItemCount := rapid.IntRange(0, 2).Draw(rt, "userItemCount")
		hasSubagentResult := rapid.Bool().Draw(rt, "hasSubagentResult")
		injectProvenance := rapid.SampledFrom([]string{
			"none", "wake", "task", "bg_subagent_report", "source", "injected", "from", "hub_id", "ci_id",
		}).Draw(rt, "injectProvenance")
		extraRole := rapid.SampledFrom([]string{"user", "system", "assistant", ""}).Draw(rt, "extraRole")

		makeTainted := func() (proto.Item, bool) {
			it := proto.Item{ID: "line99#0", Role: extraRole, Kind: proto.KindText, Text: "extra"}
			switch injectProvenance {
			case "none":
				return proto.Item{}, false
			case "wake":
				it.Wake = true
				return it, true
			case "task":
				it.Task = &proto.TaskNote{Kind: "task", Title: "bg"}
				return it, true
			case "bg_subagent_report":
				return queuedBackgroundSubagentReport, true
			case "source":
				it.Source = &proto.MessageSource{Kind: proto.SourceScheduledTask}
				return it, true
			case "injected":
				it.Injected = &proto.Injected{Kind: proto.InjectedFollowup}
				return it, true
			case "from":
				it.From = "peer-session"
				return it, true
			case "hub_id":
				it.Role = "user"
				it.ClientMsgID = "task-start:t1"
				return it, true
			case "ci_id":
				it.Role = "user"
				it.ClientMsgID = "ci-9"
				return it, true
			default:
				return proto.Item{}, false
			}
		}

		taintedInPageOnly := rapid.Bool().Draw(rt, "taintedInPageOnly")
		taintedItem, hasTainted := makeTainted()
		items := make([]proto.Item, itemCount)
		for i := range items {
			items[i] = u1
		}
		if hasSubagentResult && itemCount > 0 {
			items = append(items, subagentToolResult)
		}
		if hasTainted && itemCount > 0 && (!hasOrigin || taintedInPageOnly) {
			items = append(items, taintedItem)
		}
		page := proto.TurnOriginPage{Items: items, Partial: partial, Fallback: fallback}
		if hasOrigin {
			userItems := make([]proto.Item, userItemCount)
			for i := range userItems {
				userItems[i] = u1
			}
			if hasTainted && userItemCount > 0 && !taintedInPageOnly {
				userItems = append(userItems, taintedItem)
			}
			var opening *proto.Item
			if openingMatches {
				cp := u1
				opening = &cp
			} else {
				cp := u2
				opening = &cp
			}
			page.TurnOrigin = &proto.TurnOrigin{Complete: complete, AllRoleProvenance: allRoleProv, Opening: opening, UserItems: userItems}
		}

		got, ok := TurnOriginPageHumanItems(page, maxItems)
		capped := len(items) >= maxItems
		wantOK := !partial && !fallback && len(items) > 0 && !hasTainted
		if wantOK {
			if hasOrigin {
				wantOK = complete && openingMatches && userItemCount > 0 && (!capped || allRoleProv)
			} else {
				wantOK = !capped
			}
		}
		if ok != wantOK {
			rt.Fatalf("TurnOriginPageHumanItems ok=%v, want %v (page=%+v, max=%d, taint=%s/%s)", ok, wantOK, page, maxItems, injectProvenance, extraRole)
		}
		if ok && len(got) == 0 {
			rt.Fatal("ok=true with empty items")
		}
	})
}

func TestResolveOutboundCallerMatrix(t *testing.T) {
	ctx := context.Background()
	ownerAllowed := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "lark-1").WithOwnerConversation(true))
	extOrigin := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "lark-1").WithExternalOrigin(true))
	untrustedRole := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "chan-1"))
	tainted := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "lark-1").WithExternalDataTurn(true).WithOwnerConversation(true))
	guest := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "lark-1").WithGuest(true))
	guided := EvaluateCaller(NewCallerContext(permissions.OrchestrationGuided, "srv", "lark-1").WithOwnerConversation(true))

	u1 := proto.Item{ID: "line1#0", Role: "user", Kind: proto.KindText, ClientMsgID: "c1", Text: "send report"}
	validPage := proto.TurnOriginPage{Items: []proto.Item{u1}}
	okFetch := func(context.Context) (proto.TurnOriginPage, error) { return validPage, nil }
	okMatch := func(id, _ string, _ bool, _ string) bool { return id == "c1" }
	neverUnattended := func(context.Context) bool { return false }

	for _, tc := range []struct {
		name            string
		base            TrustDecision
		eligible        bool
		channelEligible bool
		unattended      func(context.Context) bool
		fetch           func(context.Context) (proto.TurnOriginPage, error)
		match           func(id, words string, picture bool, line string) bool
		wantAllowed     bool
		wantFetchCalled bool
	}{
		{"upgrades_external_origin_on_verified_app_turn", extOrigin, true, true, neverUnattended, okFetch, okMatch, true, true},
		{"upgrades_untrusted_role_personal_channel_on_verified_app_turn", untrustedRole, true, true, neverUnattended, okFetch, okMatch, true, true},
		{"ineligible_card_never_probes", extOrigin, false, true, neverUnattended, okFetch, okMatch, false, false},
		{"channel_origin_ineligible_never_probes", extOrigin, true, false, neverUnattended, okFetch, okMatch, false, false},
		{"nil_unattended_callback_fails_closed", extOrigin, true, true, nil, okFetch, okMatch, false, false},
		{"unattended_before_fetch_never_probes", extOrigin, true, true, func(context.Context) bool { return true }, okFetch, okMatch, false, false},
		{"external_data_taint_never_probes", tainted, true, true, neverUnattended, okFetch, okMatch, false, false},
		{"guest_never_probes", guest, true, true, neverUnattended, okFetch, okMatch, false, false},
		{"guided_never_probes", guided, true, true, neverUnattended, okFetch, okMatch, false, false},
		{"fetch_error_fails_closed", extOrigin, true, true, neverUnattended, func(context.Context) (proto.TurnOriginPage, error) {
			return proto.TurnOriginPage{}, errors.New("rpc down")
		}, okMatch, false, true},
		{"human_send_mismatch_fails_closed", extOrigin, true, true, neverUnattended, okFetch, func(string, string, bool, string) bool { return false }, false, true},
		{"partial_page_fails_closed", extOrigin, true, true, neverUnattended, func(context.Context) (proto.TurnOriginPage, error) {
			p := validPage
			p.Partial = true
			return p, nil
		}, okMatch, false, true},
		{"mixed_non_user_wake_fails_closed", extOrigin, true, true, neverUnattended, func(context.Context) (proto.TurnOriginPage, error) {
			wake := proto.Item{ID: "line2#0", Role: "system", Kind: proto.KindText, Wake: true, Text: "scheduled_task_fire"}
			return proto.TurnOriginPage{
				Items:      []proto.Item{u1, wake},
				TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &u1, UserItems: []proto.Item{u1, wake}},
			}, nil
		}, okMatch, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetchCalled := false
			got := ResolveOutboundCaller(ctx, "srv", "lark-1", tc.eligible,
				func(ownerChannel bool) TrustDecision {
					if ownerChannel {
						return ownerAllowed
					}
					return tc.base
				},
				func() bool { return tc.channelEligible },
				tc.unattended,
				func(c context.Context) (proto.TurnOriginPage, error) {
					fetchCalled = true
					return tc.fetch(c)
				},
				tc.match,
			)
			if got.Allowed() != tc.wantAllowed || fetchCalled != tc.wantFetchCalled {
				t.Fatalf("got allowed=%v (reason=%q) fetchCalled=%v, want allowed=%v fetchCalled=%v",
					got.Allowed(), got.Reason(), fetchCalled, tc.wantAllowed, tc.wantFetchCalled)
			}
		})
	}

	t.Run("unattended_transition_during_fetch_fails_closed", func(t *testing.T) {
		checks := 0
		fetchCalled := false
		upgraded := false
		got := ResolveOutboundCaller(ctx, "srv", "lark-1", true,
			func(ownerChannel bool) TrustDecision {
				if ownerChannel {
					upgraded = true
					return ownerAllowed
				}
				return extOrigin
			},
			func() bool { return true },
			func(context.Context) bool {
				checks++
				return checks > 1
			},
			func(context.Context) (proto.TurnOriginPage, error) {
				fetchCalled = true
				return validPage, nil
			},
			okMatch,
		)
		if got.Allowed() || !fetchCalled || upgraded || checks != 2 {
			t.Fatalf("TOCTOU unattended transition: allowed=%v fetchCalled=%v upgraded=%v checks=%d, want false/true/false/2",
				got.Allowed(), fetchCalled, upgraded, checks)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		unattendedBefore := rapid.Bool().Draw(rt, "unattendedBefore")
		unattendedAfter := rapid.Bool().Draw(rt, "unattendedAfter")
		hasWake := rapid.Bool().Draw(rt, "hasWake")
		wakeRole := rapid.SampledFrom([]string{"user", "system", "assistant", ""}).Draw(rt, "wakeRole")
		useTurnOrigin := rapid.Bool().Draw(rt, "useTurnOrigin")

		items := []proto.Item{u1}
		if hasWake {
			items = append(items, proto.Item{ID: "line2#0", Role: wakeRole, Kind: proto.KindText, Wake: true, Text: "wake"})
		}
		page := proto.TurnOriginPage{Items: items}
		if useTurnOrigin {
			op := u1
			page.TurnOrigin = &proto.TurnOrigin{Complete: true, Opening: &op, UserItems: items}
		}

		unattendedCalls := 0
		fetchCalled := false
		got := ResolveOutboundCaller(ctx, "srv", "lark-1", true,
			func(ownerChannel bool) TrustDecision {
				if ownerChannel {
					return ownerAllowed
				}
				return extOrigin
			},
			func() bool { return true },
			func(context.Context) bool {
				unattendedCalls++
				if unattendedCalls == 1 {
					return unattendedBefore
				}
				return unattendedAfter
			},
			func(context.Context) (proto.TurnOriginPage, error) {
				fetchCalled = true
				return page, nil
			},
			okMatch,
		)
		wantAllowed := !unattendedBefore && !unattendedAfter && !hasWake
		if got.Allowed() != wantAllowed {
			rt.Fatalf("ResolveOutboundCaller allowed=%v, want %v (before=%v after=%v hasWake=%v role=%q origin=%v)",
				got.Allowed(), wantAllowed, unattendedBefore, unattendedAfter, hasWake, wakeRole, useTurnOrigin)
		}
		if unattendedBefore && fetchCalled {
			rt.Fatal("fetchTurn must not run when unattended before fetch")
		}
	})
}
