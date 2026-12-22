package settingsmeta

import (
	"cmp"
	"slices"
	"strconv"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// Sidecar is disabled at its zero value. An adopter must explicitly enable it at the read boundary.
type Sidecar struct{ enabled bool }

func New(enabled bool) Sidecar { return Sidecar{enabled: enabled} }

// View returns a detached copy of the catalog, or no view when disabled.
func (s Sidecar) View() (assistantwire.SettingsMetadataCatalog, bool) {
	if !s.enabled {
		return assistantwire.SettingsMetadataCatalog{}, false
	}
	view := catalog()
	view.Entries = slices.Clone(view.Entries)
	return view, true
}

const (
	account       = assistantwire.SettingScopeAccount
	device        = assistantwire.SettingScopeDevice
	followAccount = assistantwire.SettingScopeFollowAccount
	basic         = assistantwire.SettingExposureBasic
	advanced      = assistantwire.SettingExposureAdvanced
	experimental  = assistantwire.SettingExposureExperimental
	low           = assistantwire.SettingRiskLow
	medium        = assistantwire.SettingRiskMedium
	high          = assistantwire.SettingRiskHigh

	off = "bool:false"
	on  = "bool:true"
)

// These groups describe the shipped baseline (Guided unless noted), not saved or effective values.
// Tests compare their key set with the private manager registry.
var catalog = sync.OnceValue(func() assistantwire.SettingsMetadataCatalog {
	var entries []assistantwire.SettingMetadata
	add := func(scope assistantwire.SettingScope, exposure assistantwire.SettingExposure, risk assistantwire.SettingRisk, baseline assistantwire.SettingDefaultID, keys ...assistantwire.SettingKey) {
		for _, key := range keys {
			entries = append(entries, assistantwire.SettingMetadata{
				Key: key, Scope: scope, Exposure: exposure, Risk: risk, Default: baseline,
				Impact: settings.ManagerEntry(string(key), nil).About,
			})
		}
	}
	assistant := func(exposure assistantwire.SettingExposure, risk assistantwire.SettingRisk, baseline assistantwire.SettingDefaultID, names ...string) {
		for _, name := range names {
			add(account, exposure, risk, baseline, assistantwire.SettingKey("assistant."+name))
		}
	}

	add(followAccount, basic, low, "choice:default", settings.UIPlacementsKey, "web.fonts.sans", "web.fonts.mono")
	assistant(experimental, medium, off,
		"wait_until", "conversation_topics_context", "conversation_topics_auto",
		"main_auto_compact_turn_end", "prioritize_owner_requests", "main_background_holds_turn",
		"agent_tasks", "task_lessons", "accept_goal_landing_check", "accept_unlanded_followup_required",
		"handoff_requires_structure", "supervision_triage", "pr_events_route_to_agent", "urgent_relay",
		"relay_no_interrupt_owner_turn", "dashboards",
	)
	add(account, experimental, medium, off,
		settings.PromptRuntimeSlimKey, settings.PromptDirectKey, settings.PromptWorkerSlimKey,
		modapi.OwnerWordsTriageEnabledKey, settings.PromptContextDedupKey,
		settings.ScheduleConclusionRelayKey, settings.ScheduleLauncherFallbackKey,
		settings.ExternalDeployVerifiersKey,
	)
	assistant(advanced, high, off, "agent_communication", "agent_cards_to_owner", "inbox_signals")
	add(account, advanced, high, off,
		settings.AgentNotesDispatchKey, settings.AgentBackgroundSearchKey, settings.CrossSpaceBorrowKey,
		settings.DoneNeedsDeliveryKey, settings.ParkWatchAutoApproveKey, settings.VisualEvidenceAnyPathKey,
	)
	assistant(advanced, medium, on, "watch_stall_guard")
	assistant(advanced, medium, "int:240", "watch_max_wait_minutes")
	assistant(advanced, medium, "int:90", "watch_stall_after_minutes")
	assistant(advanced, medium, "int:30", "watch_stall_escalate_minutes")
	assistant(advanced, medium, on, "tui_submit_confirm")
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.AgentNotesDispatchBudget(nil))),
		settings.AgentNotesDispatchBytesKey,
	)
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.ToolStartupBudget(nil))),
		settings.ToolStartupBudgetBytesKey,
	)
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.ToolDiscoveryBudget(nil))),
		settings.ToolDiscoveryBudgetBytesKey,
	)
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.PinnedSkillSummaryBudget(nil))),
		settings.PinnedSkillSummaryBytesKey,
	)
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.PinnedSkillSummaryItemBudget(nil))),
		settings.PinnedSkillSummaryItemBytesKey,
	)
	assistant(experimental, high, off,
		"space_local_review_enabled", "approval_plain_explain", "autopull_idle_directions",
		"autopull_replenish_idle_directions", "claude_interactive", "memory_dreaming", "memory_dreaming_leaders", "chat_reply_relay",
		"memory_entity_non_main", "memory_applicability", "memory_handoff_standing",
	)
	add(account, experimental, high, off, "inbox.todo_forward.enabled")
	add(account, advanced, medium, "int:10", "inbox.triage_cooldown_minutes")
	add(account, advanced, medium, "int:60", "inbox.recheck_minutes")
	assistant(advanced, high, "choice:rules_and_model", "outbound_privacy")
	assistant(advanced, high, "choice:bot", "outbound_identity")
	assistant(advanced, high, "choice:off", "outbound_voice_gate")
	assistant(advanced, high, "choice:off", "outbound_compose_mode")
	assistant(advanced, high, "choice:off", "outbound_doc_brief_mode")
	add(account, advanced, medium, "policy:compiled_non_opt_in_modules", "modules")
	assistant(advanced, high, "empty:list", "standing_authorizations", "factbooks", "machine_fallbacks")
	assistant(basic, medium, "empty:text", "notes", "todos_v2_quiet_hours")
	add(account, experimental, medium, "choice:inline", settings.ExtensionInstructionsModeKey)
	add(account, advanced, medium, "choice:default", settings.CompactInstructionsModeKey)
	add(account, advanced, medium, "empty:text", settings.CompactInstructionsCustomKey)
	assistant(advanced, medium, "int:4096", "compact_summary_max_bytes")
	assistant(basic, medium, on, "main_tasks_quiet", "approval_mirror_main")
	assistant(advanced, medium, on,
		"promise_check", "idle_auto_compact", "agy_idle_auto_compact", "kb_topics", "tool_folding",
		"auto_supervision_messages", "stale_todo_enabled",
	)
	assistant(advanced, medium, off, "idle_auto_compact_main_leads_only")
	assistant(advanced, high, on, "start_requested_tasks")
	assistant(basic, medium, off, "supervised_tasks_quiet_unread", "fold_routine_relay_replies", "main_background_to_notifications", "interject_background")
	add(account, experimental, medium, "policy:disabled_segment_rotation", settings.AutoFreshSegmentKey)
	assistant(advanced, medium, "int:30", "idle_auto_compact_minutes")
	assistant(advanced, medium, "int:300000", "idle_auto_compact_tokens")
	assistant(advanced, medium, "int:0",
		"main_auto_compact_tokens", "supervision_batch_minutes", "relay_queue_alert_minutes",
	)
	assistant(advanced, medium, "int:10", "agy_idle_auto_compact_minutes", "machine_fallback_minutes")
	assistant(advanced, medium, "int:200000", "agy_idle_auto_compact_tokens")
	assistant(advanced, medium, "int:20", "idle_release_minutes")
	assistant(advanced, medium, "int:30", "done_close_minutes")
	assistant(advanced, high, "choice:sandbox", "readonly_mode")
	assistant(advanced, high, "choice:guided", "orchestration_policy")
	add(account, advanced, medium, "empty:overrides", settings.CapabilityPinningKey)
	add(account, advanced, low, "none", settings.CapabilityUsageKey)
	add(account, experimental, medium, "choice:legacy", settings.ToolSurfaceKey)
	assistant(advanced, medium, "int:2", "max_rework_rounds")
	add(account, experimental, medium, "empty:object", settings.ReworkEscalationKey)
	add(account, advanced, medium, "empty:object", settings.TerminalCooldownKey, settings.KBRewritePacingKey)
	add(account, advanced, medium, "empty:object", settings.ReportLinesKey)
	add(account, advanced, medium, "empty:object", settings.QuotaRoutingKey)
	assistant(advanced, medium, "choice:prefer-existing", "task_workspace_preference")
	assistant(basic, high, "int:14", "recording_audio_days")
	add(account, basic, high, off, settings.RecordingDayAudioUploadKey)
	assistant(basic, high, "int:0", "recording_text_days", "minutes_days")
	assistant(advanced, high, "int:14", "recording_days")
	assistant(basic, low, on, "main_background_folded", "todos_v2_fold_children")
	assistant(advanced, medium, "int:400000", "main_compact_window")
	assistant(basic, low, off, "recent_task_chats")
	assistant(experimental, low, off, "sidebar_derived_nav")
	assistant(basic, medium, "choice:off", "meeting_attendance_default")
	assistant(basic, high, "choice:device", "meeting_transcription_default")
	add(account, advanced, high, "choice:merged", settings.DeliveryGateKey)
	assistant(advanced, medium, "int:100", "review_sample_percent")
	assistant(advanced, medium, "empty:list", "leaders", "limit_fallbacks", "rulebooks")
	add(account, advanced, low, "policy:supervision_thresholds", settings.BriefingWaitsKey)
	add(account, basic, medium, "policy:off_friday_1700_all_sources", settings.WeeklyReviewKey)
	assistant(basic, medium, "int:2", "progress_away_hours")
	add(account, advanced, medium, "int:15", modapi.OwnerWordsTriageEveryKey)
	assistant(advanced, medium, off,
		"follow_defaults_across_agents", "load_all_tools", "close_ended_terminals",
		"background_supervisor_keeps_context", "main_handoff_skips_background",
	)
	assistant(advanced, high, "choice:exclude", "tool_folding_sensitive")
	assistant(advanced, high, "choice:main_only", "agent_card_supervision")
	assistant(advanced, medium, "choice:all", "auto_supervision_mode")
	assistant(advanced, low, off, "main_supervises_own_tasks")
	assistant(advanced, medium, "int:1440", "stale_todo_after_minutes")
	assistant(advanced, medium, "int:4320", "stale_todo_brief_after_minutes")
	assistant(advanced, medium, "int:10080", "stale_todo_owner_after_minutes")
	assistant(advanced, high, "int:0", "question_timeout_minutes")
	assistant(basic, medium, "policy:main_chat_launcher_fallback", "launcher")
	add(account, advanced, high, "policy:profile_binding_inheritance", "model_profiles.bindings")
	add(account, advanced, high, "policy:live_role_defaults", "model_profiles.tiers")
	add(device, advanced, high, off, settings.DiscoveredOptInKey)
	add(followAccount, advanced, high, "policy:platform_admission_limits", "assistant.admission")
	assistant(basic, low, "choice:all_autonomous", "todos_v2_auto_seen")
	assistant(advanced, medium, "int:24", "todos_v2_pending_review_sla_hours")
	assistant(advanced, medium, "int:48", "todos_v2_can_wait_sla_hours")
	assistant(basic, medium, "int:0", "todos_v2_digest_window_minutes")
	assistant(advanced, medium, "int:4096", "memory_extension_standing_bytes")
	add(account, basic, medium, off, settings.UrgentCallOncallEnabledKey)
	add(account, basic, high, off, settings.UrgentCallOncallP0BreakQuietKey)
	add(account, basic, low, "int:3", settings.UrgentCallOncallPushWindowKey)
	add(account, basic, medium, "choice:p1", settings.UrgentCallOncallMinSeverityKey)
	add(account, basic, high, "empty:list", settings.UrgentCallOncallTrustedSendersKey)
	add(account, advanced, medium, "empty:list", settings.UrgentCallOncallTrustedChatsKey)
	add(account, basic, medium, "empty:list", settings.UrgentCallAutoTighteningsKey)

	slices.SortFunc(entries, func(a, b assistantwire.SettingMetadata) int { return cmp.Compare(a.Key, b.Key) })
	return assistantwire.SettingsMetadataCatalog{
		Schema: assistantwire.SettingsMetadataSchemaVersion, CatalogHash: schemaHash(entries), Entries: entries,
	}
})
