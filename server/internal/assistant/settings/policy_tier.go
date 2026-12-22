package settings

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// RiskTier is shared by settings and the authorization engine.
type RiskTier = assistantwire.RiskTier

const (
	TierUnknown RiskTier = iota
	Tier0ReadOnly
	Tier1InternalReversible
	Tier2OwnerSixClassSoft
	Tier3HardRedLine
)

func SettingRiskTier(key, action string, hasFields, payloadGuardOK bool) RiskTier {
	key = strings.TrimSpace(key)
	if key == "" || hasFields || SensitiveKey(key) || !payloadGuardOK {
		return Tier3HardRedLine
	}
	switch BatchConflictGroup(strings.ToLower(key)) {
	// Retention setters can reduce the window. A key alone cannot prove the
	// previous data will be retained, so require the owner for every write.
	case DeliveryGateKey, ParkWatchAutoApproveKey, OrchestrationPolicyKey,
		CrossSpaceBorrowKey, DiscoveredOptInKey, AutoApproveReversibleSettingsKey,
		"assistant.outbound_privacy", "assistant.outbound_identity", "assistant.outbound_compose_mode", "assistant.outbound_doc_brief_mode", "assistant.agent_communication",
		"assistant.standing_authorizations", "assistant.modules", "assistant.recording_audio_days",
		"assistant.recording_text_days", "assistant.minutes_days":
		return Tier3HardRedLine
	}
	switch action {
	case "get", "list":
		return Tier0ReadOnly
	case "reset":
		if key == UIPlacementsKey {
			return Tier1InternalReversible
		}
	case "set", "add", "remove":
		if fleetSetting(key) || action == "set" && displaySetting(key) {
			return Tier1InternalReversible
		}
	}
	return Tier2OwnerSixClassSoft
}

func InternalFleetAutoApproved(key string) bool {
	return SettingRiskTier(key, "set", false, true) == Tier1InternalReversible && fleetSetting(key)
}

func ReversibleSettingAutoApproved(key string) bool {
	return displaySetting(key) && SettingRiskTier(key, "set", false, true) == Tier1InternalReversible
}

// SensitiveKey reports whether key names a password, key, token, secret or credential setting whose
// plaintext must never appear in approval card summaries, diffs or ToolInput.
func SensitiveKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	// Numeric context-window token thresholds and direction prompts are non-sensitive.
	switch key {
	case "assistant.idle_auto_compact_tokens", "assistant.agy_idle_auto_compact_tokens", "assistant.main_auto_compact_tokens":
		return false
	case "mail.accounts":
		return true
	}
	if _, ok := DirectionPromptID(key); ok {
		return false
	}
	if _, ok := DirectionAutoReviewPolicyID(key); ok {
		return false
	}
	if proto.SecretKey(key) {
		return true
	}
	for _, seg := range strings.FieldsFunc(key, func(r rune) bool { return r == '.' || r == '/' || r == ':' }) {
		if proto.SecretKey(seg) {
			return true
		}
	}
	return false
}

// Keep automatic approval explicit even when the shared UI catalog grows.
func displaySetting(key string) bool {
	switch key {
	case UIPlacementsKey, "assistant.main_background_folded", "assistant.recent_task_chats", "assistant.briefing_waits",
		"labs.todo_detail_layout", "labs.verify_drawer", "labs.review_report", "labs.sidebar_keep_place",
		"labs.code_projects", "labs.focused_directions", "labs.task_detail_tabs", "labs.rpg_role_icons",
		"labs.main_context_menu", "labs.hide_leader_view_bar", "labs.sidebar_derived_click_popover", "labs.timeline_highlights",
		"labs.agents_highlights", "labs.visual_answers_density", "labs.intelligent_ui_v1":
		return true
	default:
		return false
	}
}

// fleetSetting identifies reversible fleet changes with a guarded setter.
// Adding a setter descriptor alone never bypasses an approval card; permanent human/external/spend/irreversible/
// authority-expansion keys are explicitly excluded.
func fleetSetting(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" || SensitiveKey(key) {
		return false
	}
	if displaySetting(key) {
		return !strings.HasPrefix(key, "labs.")
	}
	if _, ok := DirectionAutoReviewPolicyID(key); ok {
		return true
	}
	if IsOrphanTaskModelKey(key) {
		return true
	}
	switch key {
	case "assistant.machine_fallbacks",
		"assistant.machine_fallback_minutes",
		"assistant.idle_auto_compact",
		"assistant.idle_auto_compact_main_leads_only",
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
		"assistant.main_background_to_notifications",
		"assistant.prompt_runtime_slim",
		PromptWorkerSlimKey,
		"assistant.prompt_context_dedup",
		PromptDirectKey,
		"assistant.interject_background",
		"assistant.task_workspace_preference",
		"assistant.close_ended_terminals",
		"assistant.load_all_tools",
		"assistant.tool_folding",
		ToolStartupBudgetBytesKey,
		ToolDiscoveryBudgetBytesKey,
		PinnedSkillSummaryBytesKey,
		PinnedSkillSummaryItemBytesKey,
		"assistant.main_handoff_skips_background",
		"assistant.background_supervisor_keeps_context",
		"assistant.auto_review_focus_prompt",
		"assistant.max_rework_rounds",
		"assistant.review_sample_percent",
		"assistant.agent_tasks",
		"assistant.task_lessons",
		"assistant.sidebar_derived_nav",
		"assistant.kb_topics",
		"assistant.memory_dreaming",
		"assistant.memory_dreaming_leaders",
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
		"agents.hidden_dirs",
		"agents.blocked_herdr_sessions",
		// Guarded A* keys: setters attach reversible + DecisionDirection only when deterministic payload guards pass.
		"model_profiles.tiers",
		"model_profiles.bindings",
		"model_config.kb",
		"model_config.inbox.triage",
		"model_config.agent.delegate",
		"model_config.translate",
		"assistant.launcher",
		"assistant.limit_fallbacks",
		// Reversible model profile tools (never model_profile_clear).
		"model_profile_capture",
		"model_profile_deactivate":
		return true
	default:
		return false
	}
}

// ReversibleSource keeps the original opt-in in history when it actually applies.
func ReversibleSource(key string, display, fleet bool) string {
	if display && ReversibleSettingAutoApproved(key) {
		return AutoApproveReversibleSettingsKey
	}
	if fleet && InternalFleetAutoApproved(key) {
		return InternalFleetAutonomyKey
	}
	return OrchestrationPolicyKey
}
