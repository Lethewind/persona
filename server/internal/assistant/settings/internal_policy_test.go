package settings

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInternalFleetAllowlistAndHardLocks(t *testing.T) {
	allowed := []string{
		"assistant.main_background_folded",
		"assistant.recent_task_chats",
		"assistant.briefing_waits",
		"assistant.machine_fallbacks",
		"assistant.machine_fallback_minutes",
		"assistant.idle_auto_compact",
		"assistant.idle_auto_compact_minutes",
		"assistant.idle_auto_compact_tokens",
		"assistant.main_auto_compact_tokens",
		"assistant.main_compact_window",
		"assistant.agy_idle_auto_compact",
		"assistant.agy_idle_auto_compact_minutes",
		"assistant.agy_idle_auto_compact_tokens",
		"assistant.idle_release_minutes",
		"assistant.idle_auto_rotate",
		"assistant.idle_auto_rotate_minutes",
		"assistant.idle_auto_rotate_turns",
		"assistant.idle_auto_rotate_days",
		"assistant.main_tasks_quiet",
		"assistant.approval_mirror_main",
		"assistant.approval_plain_explain",
		"assistant.supervised_tasks_quiet_unread",
		"assistant.fold_routine_relay_replies",
		"assistant.prompt_runtime_slim",
		PromptWorkerSlimKey,
		"assistant.prompt_context_dedup",
		"assistant.interject_background",
		"assistant.task_workspace_preference",
		"assistant.close_ended_terminals",
		"assistant.load_all_tools",
		"assistant.tool_folding",
		"assistant.main_handoff_skips_background",
		"assistant.background_supervisor_keeps_context",
		"assistant.leader_acceptance_prompt",
		"assistant.auto_review_focus_prompt",
		"assistant.max_rework_rounds",
		"assistant.delivery_gate",
		"assistant.done_needs_delivery",
		"assistant.review_sample_percent",
		"assistant.leaders",
		"assistant.agent_tasks",
		"assistant.task_lessons",
		"assistant.kb_topics",
		"assistant.memory_dreaming",
		"assistant.memory_extension_standing_bytes",
		"assistant.auto_supervision_mode",
		"assistant.auto_supervision_messages",
		"assistant.supervision_triage",
		"assistant.supervision_batch_minutes",
		"assistant.main_supervises_own_tasks",
		"assistant.inbox_signals",
		"inbox.todo_forward.enabled",
		"assistant.pr_events_route_to_agent",
		"assistant.admission",
		"assistant.todos_v2_auto_seen",
		"assistant.todos_v2_pending_review_sla_hours",
		"assistant.todos_v2_can_wait_sla_hours",
		"assistant.todos_v2_fold_children",
		"assistant.todos_v2_quiet_hours",
		"assistant.todos_v2_digest_window_minutes",
		"assistant.weekly_review",
		"assistant.progress_away_hours",
		"assistant.owner_words_triage_enabled",
		"assistant.owner_words_triage_every_minutes",
		"assistant.notes",
		"direction.lead1.prompt",
		"direction.lead1.auto_review_policy",
		"agents.hidden_dirs",
		"agents.blocked_herdr_sessions",
		"model_config.task.old_task",
		"model_profiles.tiers",
		"model_profiles.bindings",
		"model_config.kb",
		"model_config.inbox.triage",
		"model_config.agent.delegate",
		"model_config.translate",
		"assistant.launcher",
		"assistant.limit_fallbacks",
		"model_profile_capture",
		"model_profile_deactivate",
	}
	for _, key := range allowed {
		if !InternalFleetAutoApproved(key) {
			t.Errorf("InternalFleetAutoApproved(%q) = false, want true", key)
		}
	}

	// Permanent hard-locks: NEVER allowed even with internal_fleet_autonomy enabled.
	hardLocked := []string{
		"",
		AutoApproveReversibleSettingsKey,
		InternalFleetAutonomyKey,
		"assistant.outbound_identity",
		"assistant.outbound_privacy",
		"assistant.outbound_voice_gate",
		"assistant.chat_reply_relay",
		"assistant.chat_reply_relay_muted_chats",
		"mail.accounts",
		"assistant.api_key",
		"assistant.secret_token",
		"assistant.claude_interactive",
		"assistant.meeting_attendance_default",
		"assistant.meeting_transcription_default",
		"assistant.recording_audio_days",
		"assistant.recording_text_days",
		"assistant.recording_days",
		"assistant.minutes_days",
		"modules",
		"assistant.modules",
		"extension.voice.enabled",
		"extension.demo",
		"model_profile_clear",
		"assistant.standing_authorizations",
		"assistant.rulebooks",
		"assistant.factbooks",
		"tasks.trust",
		"assistant.readonly_mode",
		"assistant.tool_folding_sensitive",
		"urgent_call.rules",
		"assistant.start_requested_tasks",
		"assistant.agent_card_supervision",
		"assistant.agent_cards_to_owner",
		"assistant.question_timeout_minutes",
		"assistant.orchestration_policy",
		"assistant.autopull_idle_directions",
		"assistant.autopull_replenish_idle_directions",
		"inbox.agent.enabled",
		"inbox.agent.auto_start_agent",
		"inbox.agent.auto_start_delay_minutes",
		"inbox.agent.auto_start_delay_seconds",
		"inbox.agent.auto_start_off_hours_only",
		"inbox.agent.auto_start_off_hours_delay_minutes",
		"inbox.agent.concurrency",
		"inbox.agent.group_debounce_seconds",
		"inbox.agent.dm_debounce_seconds",
		"inbox.agent.active_chat_cooldown_seconds",
		"inbox.agent.session_reuse_window_minutes",
	}
	for _, key := range hardLocked {
		if InternalFleetAutoApproved(key) {
			t.Errorf("hard-locked key %q must NOT be in InternalFleetAutoApproved", key)
		}
	}

	// Original 3-key switch allowlist must remain strictly unchanged.
	if ReversibleSettingAutoApproved("assistant.notes") || ReversibleSettingAutoApproved("model_profiles.tiers") {
		t.Fatal("ReversibleSettingAutoApproved must remain strictly the original 3 keys")
	}

	// Device preferences: only the 4 non-gesture display preferences.
	for _, okKey := range []devicewire.DevicePrefKey{
		devicewire.DevicePrefKeyDeviceTheme,
		devicewire.DevicePrefKeyDeviceLanguage,
		devicewire.DevicePrefKeyDeviceTextSize,
		devicewire.DevicePrefKeyDeviceSettingsScrollMode,
	} {
		if !InternalFleetDevicePrefAllowed(okKey) {
			t.Errorf("device pref %q should be allowed", okKey)
		}
	}
	for _, badKey := range []devicewire.DevicePrefKey{
		devicewire.DevicePrefKeyDevicePwaInstall,
		devicewire.DevicePrefKeyDeviceNotificationPermission,
	} {
		if InternalFleetDevicePrefAllowed(badKey) {
			t.Errorf("gesture device pref %q must never be auto-approved", badKey)
		}
	}
}

func TestPayloadGuards(t *testing.T) {
	isAPI := func(name string) bool { return name == "metered" }
	warn := func(launcher, model string) string {
		if launcher == "proxy" || model == "claude-metered" {
			return "paid api warning"
		}
		return ""
	}

	// 1. Removing a dead tier or editing aliases/description/reordering subscription launchers passes.
	beforeSub := assistantwire.ModelTier{
		Candidates: []assistantwire.TierCandidate{
			{Launcher: "claude", Model: "sonnet"},
			{Launcher: "dead-endpoint", Model: "old"},
		},
	}
	afterCleaned := assistantwire.ModelTier{
		Description: "Cleaned",
		Aliases:     []string{"fast"},
		Candidates: []assistantwire.TierCandidate{
			{Launcher: "codex", Model: "gpt-5"},
			{Launcher: "claude", Model: "sonnet"},
		},
	}
	if v := evaluateTierEditGuard([]tierChange{{ID: "p1", Tier: "std", Before: &beforeSub, After: &afterCleaned}}, isAPI, warn); v.DecisionClass() != proto.DecisionDirection || !v.ReversibleOK() {
		t.Fatalf("clean tier edit verdict = %+v, want DecisionDirection + ReversibleOK", v)
	}
	if v := evaluateTierEditGuard([]tierChange{{ID: "p1", Tier: "std", Before: &beforeSub, After: nil}}, isAPI, warn); v.DecisionClass() != proto.DecisionDirection || !v.ReversibleOK() {
		t.Fatalf("tier removal verdict = %+v, want DecisionDirection + ReversibleOK", v)
	}

	// 2. Adding metered API launcher or warning model stays DecisionMoney + non-reversible.
	afterAPI := assistantwire.ModelTier{
		Candidates: []assistantwire.TierCandidate{{Launcher: "metered", Model: "m1"}},
	}
	if v := evaluateTierEditGuard([]tierChange{{ID: "p1", Tier: "std", Before: &beforeSub, After: &afterAPI}}, isAPI, warn); v.DecisionClass() != proto.DecisionMoney || v.ReversibleOK() {
		t.Fatalf("metered API tier verdict = %+v, want DecisionMoney + !ReversibleOK", v)
	}
	afterWarn := assistantwire.ModelTier{
		Candidates: []assistantwire.TierCandidate{{Launcher: "proxy", Model: "m1"}},
	}
	if v := evaluateTierEditGuard([]tierChange{{ID: "p1", Tier: "std", Before: &beforeSub, After: &afterWarn}}, isAPI, warn); v.DecisionClass() != proto.DecisionMoney || v.ReversibleOK() {
		t.Fatalf("API warning tier verdict = %+v, want DecisionMoney + !ReversibleOK", v)
	}

	// 3. Elevating permission_mode to bypassPermissions stays DecisionInPerson + non-reversible.
	afterBypass := assistantwire.ModelTier{
		Candidates: []assistantwire.TierCandidate{{Launcher: "claude", PermissionMode: "bypassPermissions"}},
	}
	if v := evaluateTierEditGuard([]tierChange{{ID: "p1", Tier: "std", Before: &beforeSub, After: &afterBypass}}, isAPI, warn); v.DecisionClass() != proto.DecisionInPerson || v.ReversibleOK() {
		t.Fatalf("bypass escalation verdict = %+v, want DecisionInPerson + !ReversibleOK", v)
	}

	// 4. Editing description on a tier whose candidate ALREADY had bypassPermissions does not count as escalation.
	beforeBypass := assistantwire.ModelTier{
		Candidates: []assistantwire.TierCandidate{{Launcher: "claude", PermissionMode: "bypassPermissions"}},
	}
	afterBypassDesc := beforeBypass
	afterBypassDesc.Description = "Keep existing mode"
	if v := evaluateTierEditGuard([]tierChange{{ID: "p1", Tier: "std", Before: &beforeBypass, After: &afterBypassDesc}}, isAPI, warn); v.DecisionClass() != proto.DecisionDirection || !v.ReversibleOK() {
		t.Fatalf("existing bypass description edit = %+v, want DecisionDirection + ReversibleOK", v)
	}

	// 5. Model profile bindings guard.
	beforeProf := assistantwire.ModelProfile{
		ID:       "p1",
		Purposes: map[string]assistantwire.ModelBinding{"assistant": {Provider: "launcher.claude"}},
	}
	afterProfSub := assistantwire.ModelProfile{
		ID:       "p1",
		Purposes: map[string]assistantwire.ModelBinding{"assistant": {Provider: "launcher.codex"}},
	}
	isAPIProv := func(id string) bool { return id == "launcher.metered" || id == "legacy.ai" }
	bindWarn := func(b assistantwire.ModelBinding) string {
		if b.Provider == "launcher.proxy" {
			return "warn"
		}
		return ""
	}
	if v := EvaluateProfileBindingsGuard(beforeProf, afterProfSub, isAPIProv, isAPI, bindWarn); v.DecisionClass() != proto.DecisionDirection || !v.ReversibleOK() {
		t.Fatalf("subscription profile binding = %+v", v)
	}
	afterProfAPI := assistantwire.ModelProfile{
		ID:       "p1",
		Purposes: map[string]assistantwire.ModelBinding{"kb": {Provider: "launcher.metered"}},
	}
	if v := EvaluateProfileBindingsGuard(beforeProf, afterProfAPI, isAPIProv, isAPI, bindWarn); v.DecisionClass() != proto.DecisionMoney || v.ReversibleOK() {
		t.Fatalf("API profile binding = %+v", v)
	}
	afterProfBypass := assistantwire.ModelProfile{
		ID:       "p1",
		Purposes: map[string]assistantwire.ModelBinding{"assistant": {Provider: "launcher.claude", PermissionMode: "bypassPermissions"}},
	}
	if v := EvaluateProfileBindingsGuard(beforeProf, afterProfBypass, isAPIProv, isAPI, bindWarn); v.DecisionClass() != proto.DecisionInPerson || v.ReversibleOK() {
		t.Fatalf("bypass profile binding = %+v", v)
	}

	// 6. Model group, launcher, and limit_fallbacks guards.
	if v := EvaluateModelGroupGuard("launcher", "", assistantwire.ModelBinding{Provider: "launcher.sub"}); v.DecisionClass() != proto.DecisionDirection || !v.ReversibleOK() {
		t.Fatalf("non-API model group = %+v", v)
	}
	if v := EvaluateModelGroupGuard("api", "", assistantwire.ModelBinding{Provider: "launcher.paid"}); v.DecisionClass() != proto.DecisionMoney || v.ReversibleOK() {
		t.Fatalf("API model group = %+v", v)
	}
	if v := EvaluateLauncherGuard(false, "", ""); v.DecisionClass() != proto.DecisionDirection || !v.ReversibleOK() {
		t.Fatalf("subscription launcher = %+v", v)
	}
	if v := EvaluateLauncherGuard(true, "", ""); v.DecisionClass() != proto.DecisionMoney || v.ReversibleOK() {
		t.Fatalf("API launcher = %+v", v)
	}
	if v := EvaluateLimitFallbacksGuard([]string{"claude", "dead"}, []string{"codex", "claude"}, isAPI, func(l string) string { return warn(l, "") }); v.DecisionClass() != proto.DecisionDirection || !v.ReversibleOK() {
		t.Fatalf("subscription limit_fallbacks = %+v", v)
	}
	if v := EvaluateLimitFallbacksGuard([]string{"claude"}, []string{"claude", "metered"}, isAPI, func(l string) string { return warn(l, "") }); v.DecisionClass() != proto.DecisionMoney || v.ReversibleOK() {
		t.Fatalf("API limit_fallbacks = %+v", v)
	}
}
