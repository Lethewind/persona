package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/instprep"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/idlecompact"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// putSettings applies the partial profile update for PUT and PATCH /api/v1/assistant.
func (s *Service) putSettings(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change settings"))
		return
	}
	ctx := r.Context()
	response := func() assistantView {
		out := s.view(ctx, false)
		out.ConversationPinCapabilities = convpins.Capabilities(r, settings.Conditional(s.store()))
		return out
	}
	var in struct {
		Settings
		assistantwire.FeatureEdit
		ExpectedUILabs               map[string]*bool                  `json:"expected_ui_labs"`
		CacheKeepaliveCloudCode      *assistantwire.CloudCodeKeepalive `json:"cache_keepalive_cloud_code"`
		AutoFreshSegmentPatch        json.RawMessage                   `json:"auto_fresh_segment"`
		ConversationTagFilters       json.RawMessage                   `json:"conversation_tag_filters"`
		LeaderOrder                  *[]string                         `json:"leader_order"`
		ExpectedWorkGuide            *bool                             `json:"expected_work_guide"`
		TasksKernel                  *bool                             `json:"tasks_kernel"`          // Deprecated: Legacy write input (assistant.tasks-kernel).
		ExpectedTasksKernel          *bool                             `json:"expected_tasks_kernel"` // Deprecated: Legacy write check (assistant.tasks-kernel).
		ExpectedAgentsHighlights     *bool                             `json:"expected_agents_highlights"`
		ExpectedTimelineHighlights   *bool                             `json:"expected_timeline_highlights"`
		ExpectedReadableWorkRows     *bool                             `json:"expected_readable_work_rows"`
		ExpectedCheckpointRewind     *bool                             `json:"expected_workspace_checkpoint_rewind"`
		ExpectedCollaborationRoles   *bool                             `json:"expected_collaboration_roles"`
		ExpectedCoveredByTask        *bool                             `json:"expected_covered_by_task"`
		ExpectedVisualAnswersDensity *string                           `json:"expected_visual_answers_density"`
		ExpectedIntelligentUIV1      *bool                             `json:"expected_intelligent_ui_v1"`
		ExpectedVisualAnswersLane2B  *bool                             `json:"expected_visual_answers_lane2b"`
		WorktreeBuildCache           *bool                             `json:"worktree_build_cache"`
		ExpectedWorktreeBuildCache   *bool                             `json:"expected_worktree_build_cache"`
		ExpectedHealthStrengthAtlas  *bool                             `json:"expected_health_strength_atlas"`
		SidebarDerivedNav            *bool                             `json:"sidebar_derived_nav"`
		ExpectedSidebarDerivedNav    *bool                             `json:"expected_sidebar_derived_nav"`
		VisualAnswersDensityRaw      json.RawMessage                   `json:"visual_answers_density"`
		WorkspaceRulesPatch          json.RawMessage                   `json:"workspace_rules"`
		WorkspaceCleanupRetention    taskworkspace.Retention           `json:"workspace_cleanup_retention"`
		Permission                   json.RawMessage                   `json:"default_permission_mode"`
		Readonly                     json.RawMessage                   `json:"readonly_mode"`
		ExtensionInstructionsMode    *string                           `json:"extension_instructions_mode"`
		OrchestrationPolicyRaw       json.RawMessage                   `json:"orchestration_policy"`
		ConfirmAutonomous            *bool                             `json:"confirm_autonomous"`
		OwnerWordsTriagePatch        json.RawMessage                   `json:"owner_words_triage_enabled"`
		// Supervision prompts are saved only after the persona_settings approval. Keep ignoring these keys here.
		LeaderAcceptancePromptIgnored json.RawMessage `json:"leader_acceptance_prompt"`
		AutoReviewFocusPromptIgnored  json.RawMessage `json:"auto_review_focus_prompt"`
		MinutesRetention              json.RawMessage `json:"minutes_days"`
		TranscriptionMode             json.RawMessage `json:"meeting_transcription_default"`
		Glossary                      json.RawMessage `json:"meeting_glossary"`
		TranscriptionExtension        json.RawMessage `json:"meeting_transcription_extension"`
		DictationMode                 json.RawMessage `json:"dictation_transcription_mode"`
		DictationExtension            json.RawMessage `json:"dictation_transcription_extension"`
		TodosV2QuietHoursPatch        json.RawMessage `json:"todos_v2_quiet_hours"`
	}
	raw, fields, err := settings.DecodeProfilePatch(r, &in)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	in.PinnedConversations = nil
	in.AgentConversations = nil
	in.PinnedDirectionsMigrated = false
	if fields.Has("conversation_groups") && settings.Conditional(s.store()) {
		if s.tagEditor().PutLegacyGroupList(w, r, raw, s.prefs.profile.Expire) {
			apierr.WriteJSON(w, response())
		}
		return
	}
	if in.OwnerWordsTriagePatch != nil {
		setting, ok := s.moduleKernel(r.Context()).Setting(modapi.OwnerWordsTriageEnabledKey)
		if !ok {
			apierr.Write(w, http.StatusBadRequest, unavailableModuleSetting(modapi.OwnerWordsTriageEnabledKey))
			return
		}
		value, err := setting.Check(in.OwnerWordsTriagePatch)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		in.OwnerWordsTriageEnabled = moduleValue(value)
	}
	if fields.Has(daemonalert.ProfileField) {
		targets, targetErr := daemonalert.CheckTargets(in.DaemonAlertTargets)
		if targetErr != nil {
			apierr.Write(w, http.StatusBadRequest, targetErr)
			return
		}
		in.DaemonAlertTargets = targets
	}
	labsSeen, err := settings.NormalizeLabsSeen(in.LabsSeen)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.Permission != nil {
		if err := json.Unmarshal(in.Permission, &in.DefaultPermissionMode); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if in.Permission != nil && !slices.Contains(proto.PermissionModes, in.DefaultPermissionMode) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-schedule.bad_permission_mode", i18n.Args{"mode": strconv.Quote(in.DefaultPermissionMode)}))
		return
	}
	resets := settings.UILabResets(raw, in.UILabs, in.ExpectedUILabs)
	if (in.Permission != nil || in.WorkGuide != nil || in.PromptRuntimeSlim != nil || in.ConversationTopicsContext != nil || in.ConversationTopicsAuto != nil ||
		in.AutoApproveReversibleSettings != nil ||
		in.UsageTaskOutcomes != nil || in.AgentNotesDispatch != nil || in.AgentNotesDispatchBytes != nil || in.AgentBackgroundSearch != nil || settings.ToolBudgetsTouched(in.ToolBudgets) ||
		in.RestartAutoResume != nil || in.TasksKernel != nil || jsonHasKey(raw, "tasks_kernel") ||
		in.TodosV2AutoSeen != "" || in.TodosV2PendingReviewSLAHours != nil ||
		in.TodosV2CanWaitSLAHours != nil || in.TodosV2FoldChildren != nil ||
		in.TodosV2QuietHoursPatch != nil || in.TodosV2DigestWindowMinutes != nil ||
		in.UILabs != (assistantwire.UILabs{}) || len(resets) != 0 || in.AgentsHighlights != nil || in.TimelineHighlights != nil || in.ReadableWorkRows != nil || in.WorkspaceCheckpointRewind != nil || in.CollaborationRoles != nil || in.MemoryExtensionStandingBytes != nil ||
		settings.VisualAnswersTouched(in.VisualAnswersDensityRaw, in.IntelligentUIV1, in.VisualAnswersLane2B) ||
		in.WorktreeBuildCache != nil || in.HealthStrengthAtlas != nil || in.SidebarDerivedNav != nil ||
		in.MemoryDreaming != nil || in.OutboundVoiceGate != nil || in.OutboundComposeMode != nil || in.OutboundDocBriefMode != nil || in.MemoryEntityNonMain != nil || in.MemoryApplicability != nil || in.MemoryHandoffStanding != nil || in.ApprovalPlainExplain != nil || in.PromptWorkerSlim != nil || in.WaitUntil != nil || in.FeatureChannel != nil || in.FeatureOverrides != nil) && !s.explicitSettingsTarget(w, r) {
		return
	}
	if in.HealthStrengthAtlas != nil && !s.healthOn() {
		apierr.Write(w, http.StatusBadRequest, unavailableModuleSetting("health_strength_atlas"))
		return
	}
	if !settings.AcceptGraduatedLabs(w, in.TasksKernel, in.ExpectedTasksKernel) || !settings.AcceptFeatureEdit(w, fields, in.FeatureEdit, s.healthOn()) {
		return
	}
	if menu := fields.OnlyMenu(in.UILabs, in.ExpectedUILabs, resets); menu != nil {
		saved, err := s.updateProfile(ctx, nil, profileEditOptions{menu: menu})
		if err != nil {
			writeSettingsSaveError(w, err)
		} else {
			apierr.WriteJSON(w, map[string]any{"manager": s.managerIdentity(), "main_context_menu": saved.MainContextMenu})
		}
		return
	}
	if fields.OnlyLabsSeen(in.LabsSeen != nil) {
		if err := settings.PutLabsSeen(ctx, settingsHost{s, s}, labsSeen); err != nil {
			writeSettingsSaveError(w, err)
		} else {
			apierr.WriteJSON(w, response())
		}
		return
	}
	if err := settings.ValidateVisualAnswers(in.VisualAnswersDensityRaw, in.ExpectedVisualAnswersDensity, &in.VisualAnswersDensity); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.Readonly != nil {
		if err := json.Unmarshal(in.Readonly, &in.ReadonlyMode); err != nil || !validReadonlyMode(in.ReadonlyMode) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_readonly_mode"))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	var extInstrMode string
	if in.ExtensionInstructionsMode != nil {
		if err := instprep.ValidateExtensionInstructionsModeHTTP(in.ExtensionInstructionsMode, &extInstrMode); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	if in.OrchestrationPolicyRaw != nil {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if code, err := settings.ValidateOrchestrationPolicyHTTP(in.OrchestrationPolicyRaw, in.ConfirmAutonomous, &in.OrchestrationPolicy); err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, code, err)
			return
		}
	}
	if in.MaxReworkRounds != nil || fields.Has("max_rework_rounds") {
		if in.MaxReworkRounds == nil || !validMaxReworkRounds(*in.MaxReworkRounds) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_max_rework_rounds", i18n.Args{"max": maxTotalReworkRounds}))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	for _, b := range []struct {
		val        *bool
		field, err string
	}{
		{in.AutopullIdleDirections, "autopull_idle_directions", "assistant-profile.bad_autopull_idle_directions"},
		{in.AutopullReplenishIdleDirections, "autopull_replenish_idle_directions", "assistant-profile.bad_autopull_replenish_idle_directions"},
		{in.PrioritizeOwnerRequests, "prioritize_owner_requests", "assistant-profile.bad_prioritize_owner_requests"},
		{in.CoveredByTask, "covered_by_task", "assistant-profile.bad_covered_by_task"},
	} {
		if b.val == nil && !fields.Has(b.field) {
			continue
		}
		if b.val == nil {
			apierr.Write(w, http.StatusBadRequest, i18n.Err(b.err))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	if in.TaskWorkspacePreference != "" && !validWorkspacePreference(in.TaskWorkspacePreference) {
		apierr.Write(w, http.StatusBadRequest, errors.New("task_workspace_preference must be prefer-existing or prefer-new"))
		return
	}
	retentionTouched := fields.Has("workspace_cleanup_retention")
	if retentionTouched {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if _, valid := in.WorkspaceCleanupRetention.Grace(); !valid && in.WorkspaceCleanupRetention != taskworkspace.RetentionOff {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_workspace_cleanup_retention", i18n.Err("http-status.bad_request"))
			return
		}
	}
	if len(in.WorkspaceRulesPatch) > 0 {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if _, err := workspacenaming.Patch(workspacenaming.Rules{}, in.WorkspaceRulesPatch); err != nil {
			namingError(w, err)
			return
		}
	}
	if in.DispatchPolicy != nil && len(in.DispatchPolicy.Rules) > 0 {
		if err := in.DispatchPolicy.validate(true, time.Now().UTC()); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if in.StartDefaults != nil && len(in.StartDefaults.Rules) > 0 {
		if err := in.StartDefaults.validate(true, time.Now().UTC()); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		in.StartDefaults.By = "owner" // this route is full credentials only
	}
	before, readable := s.settingsLastGood(ctx)
	before = s.effective(ctx, before)
	before.LabsSeen, err = settings.MergeLabsSeen(before.LabsSeen, labsSeen)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	machine := before.MachineID
	if in.MachineID != "" {
		if _, ok := s.device(ctx, in.MachineID); !ok {
			apierr.Write(w, http.StatusBadRequest, errors.New("unknown machine"))
			return
		}
		machine = in.MachineID
	}
	var launcherEdit models.DefaultLauncherEdit
	if in.Launcher != "" {
		launcherEdit, err = s.models().PrepareDefaultLauncher(ctx, machine, in.Launcher)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		if err := s.checkLauncher(ctx, machine, in.Launcher); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if d := in.RecordingDays; d != nil && !recordingDaysValid(d, true) {
		apierr.Write(w, http.StatusBadRequest, errors.New("recording_days must be 1–3650"))
		return
	}
	for _, d := range []*int{in.RecordingAudioDays, in.RecordingTextDays} {
		if d != nil && !recordingDaysValid(d, false) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_recording_days"))
			return
		}
	}
	var conversationTagFilters []string
	tagFiltersWritten := len(in.ConversationTagFilters) > 0
	if tagFiltersWritten && !bytes.Equal(bytes.TrimSpace(in.ConversationTagFilters), []byte("null")) {
		if err := json.Unmarshal(in.ConversationTagFilters, &conversationTagFilters); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		var err error
		conversationTagFilters, err = convtags.NormalizeFilters(conversationTagFilters)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	conversationGroups, groupsErr := convtags.NormalizeGroups(in.ConversationGroups)
	conversationOrder, orderErr := normalizeConversationOrder(in.ConversationOrder)
	if orderErr = cmp.Or(groupsErr, orderErr); orderErr != nil {
		apierr.Write(w, http.StatusBadRequest, orderErr)
		return
	}
	var leaderOrder []string
	if in.LeaderOrder != nil {
		var leaderOrderErr error
		leaderOrder, leaderOrderErr = normalizeLeaderOrder(*in.LeaderOrder)
		if leaderOrderErr != nil {
			apierr.Write(w, http.StatusBadRequest, leaderOrderErr)
			return
		}
	}
	if in.CacheKeepaliveCloudCode != nil && !in.CacheKeepaliveCloudCode.Valid() || in.CacheKeepaliveMinutes != nil && (*in.CacheKeepaliveMinutes < 1 || *in.CacheKeepaliveMinutes > 55) || in.CacheKeepaliveMax != nil && (*in.CacheKeepaliveMax < 1 || *in.CacheKeepaliveMax > 144) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_cache_keepalive"))
		return
	}
	if m := in.IdleAutoCompactMinutes; m != nil && (*m < idlecompact.MinMinutes || *m > idlecompact.MaxMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_idle_auto_compact_minutes"))
		return
	}
	if err := settings.ValidateBudgetSettings(in.AgentNotesDispatchBytes, in.ToolBudgets); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if err := validateIdleAutoRotate(in.Settings); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	var autoFreshPatch assistantwire.AutoFreshSegmentPatch
	if in.AutoFreshSegmentPatch != nil {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if s.store() == nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		autoFreshPatch, err = segmentrotate.DecodeAutoFreshSegmentPatch(in.AutoFreshSegmentPatch)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if m := in.SupervisionBatchMinutes; m != nil && (*m < 0 || *m > maxSupervisionBatchMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_supervision_batch_minutes"))
		return
	}
	if in.StaleTodoAfterMinutes != nil && !validStaleTodoAfterMinutes(*in.StaleTodoAfterMinutes) || in.StaleTodoUnstartedAfterMinutes != nil && !validStaleTodoAfterMinutes(*in.StaleTodoUnstartedAfterMinutes) ||
		in.StaleTodoBriefAfterMinutes != nil && !validStaleTodoAfterMinutes(*in.StaleTodoBriefAfterMinutes) ||
		in.StaleTodoOwnerAfterMinutes != nil && !validStaleTodoAfterMinutes(*in.StaleTodoOwnerAfterMinutes) {
		apierr.Write(w, http.StatusBadRequest, errors.New("stale todo thresholds must be integers from 1 to 10080 minutes"))
		return
	}
	if in.StaleTodoAfterMinutes != nil || in.StaleTodoBriefAfterMinutes != nil || in.StaleTodoOwnerAfterMinutes != nil {
		merged := s.settings(ctx)
		if in.StaleTodoAfterMinutes != nil {
			merged.StaleTodoAfterMinutes = in.StaleTodoAfterMinutes
		}
		if in.StaleTodoBriefAfterMinutes != nil {
			merged.StaleTodoBriefAfterMinutes = in.StaleTodoBriefAfterMinutes
		}
		if in.StaleTodoOwnerAfterMinutes != nil {
			merged.StaleTodoOwnerAfterMinutes = in.StaleTodoOwnerAfterMinutes
		}
		if !validStaleTodoLadder(rawStaleTodoThresholds(merged)) {
			apierr.Write(w, http.StatusBadRequest, errors.New("stale todo thresholds must be ordered: supervisor <= briefing <= owner escalation"))
			return
		}
	}
	if !validSupervisionDigestMinutes(in.SupervisionTodoIntervalMinutes) || !validSupervisionDigestMinutes(in.SupervisionDedupWindowMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_supervision_digest_minutes"))
		return
	}
	if m := in.QuestionTimeoutMinutes; m != nil && (*m < 0 || *m > maxQuestionTimeoutMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_question_timeout_minutes"))
		return
	}
	if msg := watchstall.ValidateWrite(in.WatchMaxWaitMinutes, in.WatchStallAfterMinutes, in.WatchStallEscalateMinutes); msg != "" {
		apierr.Write(w, http.StatusBadRequest, errors.New(msg))
		return
	}
	if m := in.RelayQueueAlertMinutes; m != nil && (*m < 0 || *m > relaypriority.MaxQueueAlertMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_relay_queue_alert_minutes"))
		return
	}
	if n := in.IdleAutoCompactTokens; n != nil && (*n < idlecompact.MinTokens || *n > idlecompact.MaxTokens) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_idle_auto_compact_tokens"))
		return
	}
	if n := in.MainAutoCompactTokens; n != nil && !validMainAutoCompactTokens(*n) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_main_auto_compact_tokens"))
		return
	}
	if m := in.AgyIdleAutoCompactMinutes; m != nil && !assistantwire.AgyIdleMinutesValid(*m) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_agy_idle_auto_compact_minutes"))
		return
	}
	if n := in.AgyIdleAutoCompactTokens; n != nil && !assistantwire.AgyIdleTokensValid(*n) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_agy_idle_auto_compact_tokens"))
		return
	}
	if m := in.IdleReleaseMinutes; m != nil && (*m < idlecompact.MinReleaseMinutes || *m > idlecompact.MaxReleaseMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_idle_release_minutes"))
		return
	}
	if in.MinutesRetention != nil {
		if err := json.Unmarshal(in.MinutesRetention, &in.MinutesDays); err != nil || in.MinutesDays == nil ||
			*in.MinutesDays < minMinutesDays || *in.MinutesDays > maxMinutesDays {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_minutes_days"))
			return
		}
	}
	if m := in.MeetingAttendanceDefault; m != nil && !slices.Contains(meetingRoles, *m) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-meeting.bad_default_role"))
		return
	}
	if err := checkMeetingGuard(in.Settings); err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, codeBadMeetingGuard, err)
		return
	}
	if in.OutboundVoiceGate != nil && !in.OutboundVoiceGate.Valid() {
		apierr.Write(w, http.StatusBadRequest, errors.New("outbound_voice_gate must be off, advisory or strict"))
		return
	}
	if !proto.ValidApprovalInlinePreviewMaxChars(in.ApprovalInlinePreviewMaxChars) {
		apierr.Write(w, http.StatusBadRequest, errors.New("approval_inline_preview_max_chars must be 0 or 200-16000"))
		return
	}
	if err := settings.ValidateOptions(
		settings.OptionalString(in.OutboundComposeMode, []string{"off", "shadow", "enforce"}, "outbound_compose_mode must be off, shadow or enforce"),
		settings.OptionalString(in.OutboundDocBriefMode, []string{"off", "shadow", "enforce"}, "outbound_doc_brief_mode must be off, shadow or enforce"),
		settings.OptionalString(in.DeliveryGate, deliveryGates, "delivery_gate must be off, merged or live"),
		settings.StringOption(in.AutoSupervisionMode, supervisionModes, "auto_supervision_mode must be all, outcomes or off"),
		settings.StringOption(in.AgentCardSupervision, agentCardSupervisionScopes, "agent_card_supervision must be off, main_only, supervised or all"),
		settings.StringOption(in.TodosV2AutoSeen, todosV2AutoSeenModes, "todos_v2_auto_seen must be off, subtasks or all_autonomous"),
		settings.IntOption(in.TodosV2PendingReviewSLAHours, todosV2PendingReviewSLAOptions, "todos_v2_pending_review_sla_hours must be 0, 12, 24 or 48"),
		settings.IntOption(in.TodosV2CanWaitSLAHours, todosV2CanWaitSLAOptions, "todos_v2_can_wait_sla_hours must be 0, 24, 48 or 72"),
		settings.IntOption(in.TodosV2DigestWindowMinutes, todosV2DigestWindowOptions, "todos_v2_digest_window_minutes must be 0, 30, 60 or 120"),
		settings.IntOption(in.MemoryExtensionStandingBytes, memoryExtensionStandingOptions, memoryExtensionStandingBytesInvalid)); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	var todosV2QuietHours string
	if in.TodosV2QuietHoursPatch != nil {
		var qh *string
		if err := json.Unmarshal(in.TodosV2QuietHoursPatch, &qh); err != nil || qh == nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)"))
			return
		}
		todosV2QuietHours = strings.TrimSpace(*qh)
		if todosV2QuietHours != "" {
			if _, ok := settings.ParseQuietHours(todosV2QuietHours); !ok {
				apierr.Write(w, http.StatusBadRequest, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)"))
				return
			}
		}
	}
	if code := s.readMeetingTranscriptionSettings(&in.Settings, in.TranscriptionMode, in.Glossary, in.TranscriptionExtension); code != "" {
		apierr.WriteCode(w, http.StatusBadRequest, code, i18n.Err("assistant-meeting."+code))
		return
	}
	if code := s.readDictationSettings(&in.Settings, in.DictationMode, in.DictationExtension); code != "" {
		apierr.WriteCode(w, http.StatusBadRequest, code, errors.New(code))
		return
	}
	if p := in.ReviewSamplePercent; p != nil && (*p < 0 || *p > 100) {
		apierr.Write(w, http.StatusBadRequest, errors.New("review_sample_percent must be 0–100"))
		return
	}
	if p := in.MainCompactWindow; p != nil && !validMainCompactWindow(*p) {
		apierr.Write(w, http.StatusBadRequest, errors.New("main_compact_window must be 0 or 100000–10000000"))
		return
	}
	if d := in.IdleCloseHours; d != nil && (*d < 0 || *d > idleclose.MaxIdleCloseHours) {
		apierr.Write(w, http.StatusBadRequest, errors.New("idle_close_hours must be 0–8760"))
		return
	}
	if d := in.DoneCloseMinutes; d != nil && !idleclose.ValidDoneMinutes(*d) {
		apierr.Write(w, http.StatusBadRequest, errors.New("done_close_minutes must be 0–525600"))
		return
	}
	if d := in.DirectionIdleHours; d != nil && (*d < 0 || *d > directionwake.IdleHoursMax) {
		apierr.Write(w, http.StatusBadRequest, errors.New("direction_idle_hours must be 0–8760"))
		return
	}
	if d := in.ArchiveClosedDays; d != nil && (*d < 0 || *d > maxArchiveClosedDays) {
		apierr.Write(w, http.StatusBadRequest, errors.New("archive_closed_days must be 0–3650"))
		return
	}
	if err := validateAgentNamingSettings(in.Settings); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.OwnerApprovalPhrases != nil {
		if _, err := ownerApprovalPhrases(Settings{OwnerApprovalPhrases: in.OwnerApprovalPhrases}); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if (in.AgentAutoNaming != nil || in.AgentAutoNamingMax != nil || in.AgentAutoNamingIntervalHours != nil) && !s.explicitSettingsTarget(w, r) {
		return
	}
	if in.Timezone != "" {
		if _, err := time.LoadLocation(in.Timezone); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if !readable {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	if in.Launcher != "" {
		if err := s.models().ChangeDefaultLauncher(ctx, launcherEdit); err != nil {
			if errors.Is(err, models.ErrModelConflict) {
				apierr.Write(w, http.StatusConflict, err)
				return
			}
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
	}
	if in.Main != "" && in.Main != "-" {
		// The user's from now on, as a main conversation started as one (startMain): no extension keeps its mode.
		if err := s.originMadeMain(ctx, in.Main); err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
	}
	launcher := s.launcherNow(ctx)
	var mainMachine string
	if in.Main != "" && in.Main != "-" && in.Main != before.Main {
		mainMachine = s.confirmedMainMachine(ctx, Settings{Main: in.Main, MachineID: machine})
	} else if (in.MachineID != "" || in.Main != "") && in.Main != "-" {
		mainMachine = s.confirmedMainMachine(ctx, before)
		if mainMachine == "" && before.Main != "" && in.MachineID != "" {
			// Keep the legacy route while its inventory is missing. This is a
			// routing hint only; the node must still attest actual execution.
			mainMachine = before.MachineID
		}
	}
	var labsSeenChanged, leadersReordered, notify bool
	var beforeTodoSettings Settings
	var save profileSave
	if in.TodosV2DigestWindowMinutes != nil && s.store() != nil {
		save = saveSettingsWithAttentionDigest
	}
	if minutes := in.HerdrTerminalGraceMinutes; minutes != nil && (*minutes < 1 || *minutes > 1440) {
		apierr.Write(w, http.StatusBadRequest, errors.New("herdr_terminal_grace_minutes must be between 1 and 1440"))
		return
	}
	if retentionTouched {
		save = s.workspaceRetentionWriter(in.WorkspaceCleanupRetention, in.TodosV2DigestWindowMinutes != nil)
	}
	saved, err := s.updateSettingsSaveChecked(ctx, func(v *Settings) error {
		beforeTodoSettings = *v
		if err := settings.PatchLabs(&v.UILabs, &v.Record, in.UILabs, in.ExpectedUILabs, resets, in.FeatureEdit); err != nil {
			return err
		}
		if in.OwnerWordsTriagePatch != nil {
			v.OwnerWordsTriageEnabled = in.OwnerWordsTriageEnabled
		}
		seen, err := settings.MergeLabsSeen(v.LabsSeen, labsSeen)
		if err != nil {
			return err
		}
		labsSeenChanged = len(seen) > len(v.LabsSeen)
		v.LabsSeen = seen
		if err := settings.CheckLabsConflicts(in.VisualAnswersDensityRaw, in.ExpectedVisualAnswersDensity, v.VisualAnswersDensity,
			settings.BoolLock("work guide", in.WorkGuide, in.ExpectedWorkGuide, v.workGuideOn()),
			settings.BoolLock("agents_highlights", in.AgentsHighlights, in.ExpectedAgentsHighlights, v.on(featurechannel.FeatureAgentsHighlights())),
			settings.BoolLock("timeline_highlights", in.TimelineHighlights, in.ExpectedTimelineHighlights, v.on(featurechannel.FeatureTimelineHighlights())),
			settings.BoolLock("workspace_checkpoint_rewind", in.WorkspaceCheckpointRewind, in.ExpectedCheckpointRewind, v.workspaceCheckpointRewindOn()),
			settings.BoolLock("readable_work_rows", in.ReadableWorkRows, in.ExpectedReadableWorkRows, v.on(featurechannel.FeatureReadableWorkRows())),
			settings.BoolLock("collaboration_roles", in.CollaborationRoles, in.ExpectedCollaborationRoles, v.collaborationRolesOn()),
			settings.BoolLock("covered_by_task", in.CoveredByTask, in.ExpectedCoveredByTask, coveredByTaskOn(*v)),
			settings.BoolLock("intelligent_ui_v1", in.IntelligentUIV1, in.ExpectedIntelligentUIV1, v.on(featurechannel.FeatureIntelligentUIV1())),
			settings.BoolLock("visual_answers_lane2b", in.VisualAnswersLane2B, in.ExpectedVisualAnswersLane2B, v.on(featurechannel.FeatureVisualAnswersLane2B())),
			settings.BoolLock("health_strength_atlas", in.HealthStrengthAtlas, in.ExpectedHealthStrengthAtlas, v.on(featurechannel.FeatureHealthStrengthAtlas())),
			settings.BoolLock("worktree_build_cache", in.WorktreeBuildCache, in.ExpectedWorktreeBuildCache, v.on(featurechannel.FeatureWorktreeBuildCache())),
			settings.BoolLock("sidebar_derived_nav", in.SidebarDerivedNav, in.ExpectedSidebarDerivedNav, v.on(featurechannel.FeatureSidebarDerivedNav()))); err != nil {
			return err
		}
		if len(in.WorkspaceRulesPatch) > 0 {
			rules, err := workspacenaming.Patch(v.WorkspaceRules, in.WorkspaceRulesPatch)
			if err != nil {
				return err
			}
			v.WorkspaceRules = rules
		}
		*v = s.profileDefaults(ctx, *v)
		v.MachineID, v.Launcher = machine, cmp.Or(in.Launcher, launcher)
		if in.Main == "-" {
			v.Main, v.MainMachineID = "", ""
			v.MainRotatedFrom = nil
		} else if in.Main != "" && in.Main != before.Main {
			v.Main, v.MainMachineID = in.Main, mainMachine
			v.MainRotatedFrom = nil
		} else if v.Main == before.Main && v.MainMachineID == "" {
			v.MainMachineID = mainMachine
		}
		v.Timezone = settings.ZoneWritten(v.Timezone, v.TimezonePicked, in.Timezone, in.TimezonePicked)
		v.TimezonePicked = cmp.Or(in.TimezonePicked, v.TimezonePicked)
		v.Notes = cmp.Or(in.Notes, v.Notes)
		if in.OwnerAliases != nil {
			v.OwnerAliases = knowledge.OwnerAliases(in.OwnerAliases)
		}
		if fields.Has(daemonalert.ProfileField) {
			v.DaemonAlertTargets = in.DaemonAlertTargets
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.MainTasksQuiet, in.MainTasksQuiet),
			settings.CopyBool(&v.SupervisedTasksQuietUnread, in.SupervisedTasksQuietUnread),
			settings.CopyBool(&v.ApprovalPlainExplain, in.ApprovalPlainExplain),
			settings.CopyBool(&v.PromptWorkerSlim, in.PromptWorkerSlim),
			settings.CopyBool(&v.ScheduleConclusionRelay, in.ScheduleConclusionRelay),
			settings.CopyBool(&v.ScheduleLauncherFallback, in.ScheduleLauncherFallback),
			settings.CopyBool(&v.ApprovalMirrorMain, in.ApprovalMirrorMain),
			settings.CopyBool(&v.ApprovalInlinePreview, in.ApprovalInlinePreview),
		)
		if in.ApprovalInlinePreviewMaxChars != nil {
			v.ApprovalInlinePreviewMaxChars = proto.NormalizeApprovalInlinePreviewMaxChars(in.ApprovalInlinePreviewMaxChars)
		}
		if in.ApprovalMirrorTools != nil {
			tools := cleanApprovalMirrorTools(*in.ApprovalMirrorTools)
			v.ApprovalMirrorTools = &tools
		}
		if in.CacheKeepalive != nil {
			v.CacheKeepalive = in.CacheKeepalive
		}
		if in.CacheKeepaliveMinutes != nil {
			v.CacheKeepaliveMinutes = in.CacheKeepaliveMinutes
		}
		if in.CacheKeepaliveMax != nil {
			v.CacheKeepaliveMax = in.CacheKeepaliveMax
		}
		if in.CacheKeepaliveCloudCode != nil {
			v.CacheKeepaliveCloudCode = *in.CacheKeepaliveCloudCode
		}
		if in.IdleAutoCompact != nil {
			v.IdleAutoCompact = in.IdleAutoCompact
		}
		if in.IdleAutoCompactMinutes != nil {
			v.IdleAutoCompactMinutes = in.IdleAutoCompactMinutes
		}
		if in.IdleAutoCompactTokens != nil {
			v.IdleAutoCompactTokens = in.IdleAutoCompactTokens
		}
		if in.IdleAutoCompactMainLeadsOnly != nil {
			v.IdleAutoCompactMainLeadsOnly = in.IdleAutoCompactMainLeadsOnly
		}
		if in.MainAutoCompactTokens != nil {
			if *in.MainAutoCompactTokens == 0 {
				v.MainAutoCompactTokens = nil
			} else {
				n := *in.MainAutoCompactTokens
				v.MainAutoCompactTokens = &n
			}
		}
		if in.MainAutoCompactTurnEnd != nil {
			v.MainAutoCompactTurnEnd = in.MainAutoCompactTurnEnd
		}
		applyIdleAutoRotate(v, in.Settings)
		if in.AutoFreshSegmentPatch != nil {
			if _, err := s.applyAutoFreshSegment(v, autoFreshPatch); err != nil {
				return err
			}
		}
		if in.AgyIdleAutoCompact != nil {
			v.AgyIdleAutoCompact = in.AgyIdleAutoCompact
		}
		if in.AgyIdleAutoCompactMinutes != nil {
			v.AgyIdleAutoCompactMinutes = in.AgyIdleAutoCompactMinutes
		}
		if in.AgyIdleAutoCompactTokens != nil {
			v.AgyIdleAutoCompactTokens = in.AgyIdleAutoCompactTokens
		}
		if in.IdleReleaseMinutes != nil {
			v.IdleReleaseMinutes = in.IdleReleaseMinutes
		}
		if in.StartRequestedTasks != nil {
			v.StartRequestedTasks = in.StartRequestedTasks
		}
		if in.HerdrTerminalReclaim != nil {
			v.HerdrTerminalReclaim = in.HerdrTerminalReclaim
		}
		if in.HerdrTerminalGraceMinutes != nil {
			v.HerdrTerminalGraceMinutes = in.HerdrTerminalGraceMinutes
		}
		if in.TaskWorkspacePreference != "" {
			v.TaskWorkspacePreference = in.TaskWorkspacePreference
		}
		if in.Readonly != nil {
			v.ReadonlyMode = in.ReadonlyMode
		}
		if in.ExtensionInstructionsMode != nil {
			v.ExtensionInstructionsMode = extInstrMode
		}
		if in.OrchestrationPolicyRaw != nil {
			v.OrchestrationPolicy = in.OrchestrationPolicy
		}
		if in.MaxReworkRounds != nil {
			n := *in.MaxReworkRounds
			v.MaxReworkRounds = &n
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.SentinelRecovery, in.SentinelRecovery),
			settings.CopyBool(&v.AutopullIdleDirections, in.AutopullIdleDirections),
			settings.CopyBool(&v.AutopullReplenishIdleDirections, in.AutopullReplenishIdleDirections),
			settings.CopyBool(&v.PrioritizeOwnerRequests, in.PrioritizeOwnerRequests),
			settings.CopyBool(&v.CoveredByTask, in.CoveredByTask),
		)
		if in.SentinelRecoveryMaxNudges != nil {
			n := *in.SentinelRecoveryMaxNudges
			if n < 1 {
				n = 1
			}
			if n > 3 {
				n = 3
			}
			v.SentinelRecoveryMaxNudges = &n
		}
		if in.RecordingDays != nil { // the old name: a client from before #16412 sets the audio's days
			v.RecordingAudioDays = in.RecordingDays
		}
		if in.RecordingAudioDays != nil {
			v.RecordingAudioDays = in.RecordingAudioDays
		}
		if in.RecordingTextDays != nil {
			v.RecordingTextDays = in.RecordingTextDays
		}
		if in.MinutesDays != nil {
			v.MinutesDays = in.MinutesDays
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.KBTopics, in.KBTopics),
			settings.CopyBool(&v.Dashboards, in.Dashboards),
			settings.CopyBool(&v.MainBackgroundFolded, in.MainBackgroundFolded),
			settings.CopyBool(&v.FoldRoutineRelayReplies, in.FoldRoutineRelayReplies),
			settings.CopyBool(&v.MainBackgroundHoldsTurn, in.MainBackgroundHoldsTurn),
			settings.CopyBool(&v.MainBackgroundToNotifications, in.MainBackgroundToNotifications),
			settings.CopyBool(&v.WorkGuide, in.WorkGuide),
			settings.CopyBool(&v.PromptRuntimeSlim, in.PromptRuntimeSlim),
			settings.CopyBool(&v.ConversationTopicsContext, in.ConversationTopicsContext),
			settings.CopyBool(&v.ConversationTopicsAuto, in.ConversationTopicsAuto),
			settings.CopyBool(&v.RestartAutoResume, in.RestartAutoResume),
		)
		if in.MainCompactWindow != nil {
			v.MainCompactWindow = in.MainCompactWindow
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.UsageTaskOutcomes, in.UsageTaskOutcomes),
			settings.CopyBool(&v.AgentNotesDispatch, in.AgentNotesDispatch),
			settings.CopyBool(&v.AgentBackgroundSearch, in.AgentBackgroundSearch),
		)
		if in.AgentNotesDispatchBytes != nil {
			v.AgentNotesDispatchBytes = in.AgentNotesDispatchBytes
		}
		if in.TodosV2AutoSeen != "" {
			v.TodosV2AutoSeen = in.TodosV2AutoSeen
		}
		if in.TodosV2PendingReviewSLAHours != nil {
			v.TodosV2PendingReviewSLAHours = in.TodosV2PendingReviewSLAHours
		}
		if in.TodosV2CanWaitSLAHours != nil {
			v.TodosV2CanWaitSLAHours = in.TodosV2CanWaitSLAHours
		}
		if in.TodosV2QuietHoursPatch != nil {
			v.TodosV2QuietHours = todosV2QuietHours
		}
		if in.TodosV2DigestWindowMinutes != nil {
			v.setAttentionDigest(*in.TodosV2DigestWindowMinutes, false)
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.TodosV2FoldChildren, in.TodosV2FoldChildren),
			settings.CopyBool(&v.AutoApproveReversibleSettings, in.AutoApproveReversibleSettings),
			settings.CopyBool(&v.AgentsHighlights, in.AgentsHighlights),
			settings.CopyBool(&v.TimelineHighlights, in.TimelineHighlights),
			settings.CopyBool(&v.WorkspaceCheckpointRewind, in.WorkspaceCheckpointRewind),
			settings.CopyBool(&v.ReadableWorkRows, in.ReadableWorkRows),
			settings.CopyBool(&v.CollaborationRoles, in.CollaborationRoles),
			settings.CopyBool(&v.HealthStrengthAtlas, in.HealthStrengthAtlas),
			settings.CopyBool(&v.WorktreeBuildCache, in.WorktreeBuildCache),
			settings.CopyBool(&v.SidebarDerivedNav, in.SidebarDerivedNav),
			settings.CopyBool(&v.RecentTaskChats, in.RecentTaskChats),
		)
		settings.ApplyVisualAnswers(&v.VisualAnswersDensity, &v.IntelligentUIV1, &v.VisualAnswersLane2B, in.VisualAnswersDensityRaw, in.VisualAnswersDensity, in.IntelligentUIV1, in.VisualAnswersLane2B)
		if in.MemoryExtensionStandingBytes != nil {
			v.MemoryExtensionStandingBytes = in.MemoryExtensionStandingBytes
		}
		if in.ConversationOrder != nil {
			v.ConversationOrder = conversationOrder
		}
		if in.ConversationGroups != nil {
			v.ConversationGroups = conversationGroups
		}
		if in.LeaderOrder != nil {
			reordered := convpins.ReorderLeaders(v.Leaders, leaderOrder)
			if !slices.Equal(v.Leaders, reordered) {
				v.Leaders = reordered
				leadersReordered = true
			}
		}
		if tagFiltersWritten {
			v.ConversationTagFilters = conversationTagFilters
		}
		if in.MeetingAttendanceDefault != nil {
			v.MeetingAttendanceDefault = in.MeetingAttendanceDefault
		}
		if in.MeetingTranscriptionDefault != nil {
			v.MeetingTranscriptionDefault = in.MeetingTranscriptionDefault
		}
		if in.MeetingGlossary != nil {
			v.MeetingGlossary = in.MeetingGlossary
		}
		putMeetingGuard(v, in.Settings)
		if in.MeetingTranscriptionExtension != nil {
			v.MeetingTranscriptionExtension = in.MeetingTranscriptionExtension
			v.MeetingTranscriptionInstall = in.MeetingTranscriptionInstall // readMeetingTranscriptionSettings's, never the body's
		}
		if in.DictationTranscriptionMode != nil {
			v.DictationTranscriptionMode = in.DictationTranscriptionMode
		}
		if in.DictationTranscriptionExtension != nil {
			v.DictationTranscriptionExtension = in.DictationTranscriptionExtension
			v.DictationTranscriptionInstall = in.DictationTranscriptionInstall
		}
		if in.IdleCloseHours != nil {
			v.IdleCloseHours = in.IdleCloseHours
		}
		if in.DoneCloseMinutes != nil {
			v.DoneCloseMinutes = in.DoneCloseMinutes
		}
		if in.DirectionIdleHours != nil {
			v.DirectionIdleHours = in.DirectionIdleHours
		}
		if in.ArchiveClosedDays != nil {
			v.ArchiveClosedDays = in.ArchiveClosedDays
		}
		if in.DeliveryGate != nil {
			v.DeliveryGate = in.DeliveryGate
			v.DoneNeedsDelivery = nil
		} else if in.DoneNeedsDelivery != nil {
			v.DoneNeedsDelivery = in.DoneNeedsDelivery
			v.DeliveryGate = nil
		}
		if in.ReviewSamplePercent != nil {
			v.ReviewSamplePercent = in.ReviewSamplePercent
		}
		if in.InterjectBackground != nil {
			v.InterjectBackground = in.InterjectBackground
		}
		if in.ClaudeInteractive != nil {
			v.ClaudeInteractive = in.ClaudeInteractive
		}
		if in.FollowDefaultsAcrossAgents != nil {
			v.FollowDefaultsAcrossAgents = in.FollowDefaultsAcrossAgents
		}
		if in.OwnerReplyApproval != nil {
			v.OwnerReplyApproval = in.OwnerReplyApproval
		}
		if in.PersistentOwnerActionCards != nil {
			v.PersistentOwnerActionCards = in.PersistentOwnerActionCards
		}
		if in.OwnerApprovalPhrases != nil {
			v.OwnerApprovalPhrases = in.OwnerApprovalPhrases
		}
		if in.AgentTasks != nil {
			v.AgentTasks = in.AgentTasks
		}
		if in.TaskLessons != nil {
			v.TaskLessons = in.TaskLessons
		}
		if in.WaitUntil != nil {
			v.WaitUntil = in.WaitUntil
		}
		v.AcceptGoalLandingCheck = cmp.Or(in.AcceptGoalLandingCheck, v.AcceptGoalLandingCheck)
		v.AcceptUnlandedFollowupRequired = cmp.Or(in.AcceptUnlandedFollowupRequired, v.AcceptUnlandedFollowupRequired)
		v.HandoffRequiresStructure = cmp.Or(in.HandoffRequiresStructure, v.HandoffRequiresStructure)
		if in.MemoryDreaming != nil {
			v.MemoryDreaming = in.MemoryDreaming
		}
		if in.OutboundVoiceGate != nil {
			v.OutboundVoiceGate = in.OutboundVoiceGate
		}
		v.OutboundComposeMode = cmp.Or(in.OutboundComposeMode, v.OutboundComposeMode)
		v.OutboundDocBriefMode = cmp.Or(in.OutboundDocBriefMode, v.OutboundDocBriefMode)
		if in.MemoryEntityNonMain != nil {
			v.MemoryEntityNonMain = in.MemoryEntityNonMain
		}
		if in.MemoryApplicability != nil {
			v.MemoryApplicability = in.MemoryApplicability
		}
		if in.MemoryHandoffStanding != nil {
			v.MemoryHandoffStanding = in.MemoryHandoffStanding
		}
		if in.CloseEndedTerminals != nil {
			v.CloseEndedTerminals = in.CloseEndedTerminals
		}
		if in.AgentCardSupervision != "" {
			// The scope wins over the older switch in the same body, and keeps it in step for older readers.
			toOwner := in.AgentCardSupervision == agentCardSupervisionOff
			v.AgentCardSupervision, v.AgentCardsToOwner = in.AgentCardSupervision, &toOwner
		} else if in.AgentCardsToOwner != nil {
			v.AgentCardsToOwner = in.AgentCardsToOwner
			v.AgentCardSupervision = agentCardSupervisionMainOnly
			if *in.AgentCardsToOwner {
				v.AgentCardSupervision = agentCardSupervisionOff
			}
		}
		if in.AgentAutoNaming != nil {
			v.AgentAutoNaming = in.AgentAutoNaming
		}
		if in.AgentAutoNamingMax != nil {
			v.AgentAutoNamingMax = in.AgentAutoNamingMax
		}
		if in.AgentAutoNamingIntervalHours != nil {
			v.AgentAutoNamingIntervalHours = in.AgentAutoNamingIntervalHours
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.InboxTriageEnabled, in.InboxTriageEnabled),
			settings.CopyBool(&v.InboxTranslateEnabled, in.InboxTranslateEnabled),
			settings.CopyBool(&v.SchedulesPaused, in.SchedulesPaused),
		)
		if in.InboxSignals != nil {
			v.InboxSignals = in.InboxSignals
		}
		if in.InboxTodoForward != nil {
			v.InboxTodoForward = in.InboxTodoForward
		}
		if in.PREventsRouteToAgent != nil {
			v.PREventsRouteToAgent = in.PREventsRouteToAgent
		}
		if in.InboxPost != nil {
			v.InboxPost = in.InboxPost
		}
		if in.NextSuggestions != nil {
			v.NextSuggestions = in.NextSuggestions
		}
		if in.MainSupervisesOwnTasks != nil {
			v.MainSupervisesOwnTasks = in.MainSupervisesOwnTasks
		}
		if in.SupervisionBatchMinutes != nil {
			v.SupervisionBatchMinutes = in.SupervisionBatchMinutes
		}
		if in.SupervisionDigestEnabled != nil {
			v.SupervisionDigestEnabled = in.SupervisionDigestEnabled
		}
		if in.SupervisionTodoIntervalMinutes != nil {
			v.SupervisionTodoIntervalMinutes = in.SupervisionTodoIntervalMinutes
		}
		if in.SupervisionDedupWindowMinutes != nil {
			v.SupervisionDedupWindowMinutes = in.SupervisionDedupWindowMinutes
		}
		if in.StaleTodoEnabled != nil {
			v.StaleTodoEnabled = in.StaleTodoEnabled
		}
		if in.StaleTodoAfterMinutes != nil {
			v.StaleTodoAfterMinutes = in.StaleTodoAfterMinutes
		}
		if in.StaleTodoUnstartedAfterMinutes != nil {
			v.StaleTodoUnstartedAfterMinutes = in.StaleTodoUnstartedAfterMinutes
		}
		if in.StaleTodoBriefAfterMinutes != nil {
			v.StaleTodoBriefAfterMinutes = in.StaleTodoBriefAfterMinutes
		}
		if in.StaleTodoOwnerAfterMinutes != nil {
			v.StaleTodoOwnerAfterMinutes = in.StaleTodoOwnerAfterMinutes
		}
		if in.QuestionTimeoutMinutes != nil {
			v.QuestionTimeoutMinutes = in.QuestionTimeoutMinutes
		}
		if in.ParkWatchAutoApprove != nil {
			v.ParkWatchAutoApprove = in.ParkWatchAutoApprove
		}
		watchstall.ApplyPatch(&v.Settings, &in.Settings.Settings)
		settings.ApplyToolBudgets(&v.ToolBudgets, in.ToolBudgets)
		if in.RelayQueueAlertMinutes != nil {
			v.RelayQueueAlertMinutes = in.RelayQueueAlertMinutes
		}
		relaypriority.ApplyBoolPtr(&v.RelayNoInterruptOwnerTurn, in.RelayNoInterruptOwnerTurn)
		if in.SupervisionTriage != nil {
			v.SupervisionTriage = in.SupervisionTriage
		}
		if in.PromptContextDedup != nil {
			v.PromptContextDedup = in.PromptContextDedup
		}
		if in.AutoSupervisionMode != "" {
			// The mode wins over the older switch in the same body, and keeps it in step for older readers.
			on := in.AutoSupervisionMode != supervisionModeOff
			v.AutoSupervisionMode, v.AutoSupervisionMessages = in.AutoSupervisionMode, &on
		} else if in.AutoSupervisionMessages != nil {
			v.AutoSupervisionMessages = in.AutoSupervisionMessages
			v.AutoSupervisionMode = supervisionModeOff
			if *in.AutoSupervisionMessages {
				v.AutoSupervisionMode = supervisionModeAll
			}
		}
		if in.DefaultPermissionMode != "" {
			v.DefaultPermissionMode = in.DefaultPermissionMode
		}
		if in.DispatchPolicy != nil {
			// A non-empty policy was validated above before any other change; empty rules clear it.
			if len(in.DispatchPolicy.Rules) == 0 {
				v.DispatchPolicy = nil
			} else {
				v.DispatchPolicy = in.DispatchPolicy
			}
		}
		if in.StartDefaults != nil { // the same for the start defaults (start_defaults.go)
			if len(in.StartDefaults.Rules) == 0 {
				v.StartDefaults = nil
			} else {
				v.StartDefaults = in.StartDefaults
			}
		}
		return nil
	}, profileEditOptions{save: save, notify: &notify, selectMain: in.Main != ""})
	if err != nil {
		writeSettingsSaveError(w, err)
		return
	}
	if labsSeenChanged {
		settings.PublishLabsSeen(ctx, settingsHost{s, s}, saved.LabsSeen)
	}
	if retentionTouched {
		s.todos.reclaimWake.Notify()
	}
	todoProjectionChanged := todoRevisionPrefsOf(saved) != todoRevisionPrefsOf(beforeTodoSettings)
	if todoProjectionChanged {
		s.todoRevisionChanged()
	}
	strengthAtlasChanged := settings.BoolOn(beforeTodoSettings.HealthStrengthAtlas) != settings.BoolOn(saved.HealthStrengthAtlas)
	if notify || strengthAtlasChanged || retentionTouched || todoProjectionChanged || leadersReordered || saved.todosV2AutoSeenMode() != beforeTodoSettings.todosV2AutoSeenMode() ||
		saved.todosV2QuietHours() != beforeTodoSettings.todosV2QuietHours() ||
		saved.todosV2DigestWindowMinutes() != beforeTodoSettings.todosV2DigestWindowMinutes() ||
		settings.UILabsChanged(beforeTodoSettings.UILabs, saved.UILabs) ||
		assistantwire.LabChoiceOf(beforeTodoSettings.AutoApproveReversibleSettings) != assistantwire.LabChoiceOf(saved.AutoApproveReversibleSettings) ||
		saved.on(featurechannel.FeatureAgentsHighlights()) != beforeTodoSettings.on(featurechannel.FeatureAgentsHighlights()) ||
		saved.on(featurechannel.FeatureTimelineHighlights()) != beforeTodoSettings.on(featurechannel.FeatureTimelineHighlights()) ||
		saved.workspaceCheckpointRewindOn() != beforeTodoSettings.workspaceCheckpointRewindOn() ||
		saved.collaborationRolesOn() != beforeTodoSettings.collaborationRolesOn() ||
		settings.VisualAnswersChanged(beforeTodoSettings.VisualAnswersDensity, saved.VisualAnswersDensity, beforeTodoSettings.IntelligentUIV1, saved.IntelligentUIV1, beforeTodoSettings.VisualAnswersLane2B, saved.VisualAnswersLane2B) ||
		settings.BoolOn(saved.WorktreeBuildCache) != settings.BoolOn(beforeTodoSettings.WorktreeBuildCache) ||
		settings.BoolOn(saved.SidebarDerivedNav) != settings.BoolOn(beforeTodoSettings.SidebarDerivedNav) ||
		saved.supervisedTasksQuietUnreadOn() != beforeTodoSettings.supervisedTasksQuietUnreadOn() || saved.FeatureChannel != beforeTodoSettings.FeatureChannel {
		broadcastSettingsChanged(ctx, s)
	}
	if agyIdleAutoCompactOf(beforeTodoSettings) != agyIdleAutoCompactOf(saved) {
		s.logf("assistant: agy_idle_auto_compact changed: %v -> %v (route=PUT /api/v1/assistant client=%q)", agyIdleAutoCompactOf(beforeTodoSettings), agyIdleAutoCompactOf(saved), r.Header.Get("X-Persona-Client"))
	}
	if settings.BoolOn(beforeTodoSettings.WorktreeBuildCache) != settings.BoolOn(saved.WorktreeBuildCache) {
		s.logf("assistant: worktree_build_cache changed: %t -> %t (route=PUT /api/v1/assistant client=%q)", settings.BoolOn(beforeTodoSettings.WorktreeBuildCache), settings.BoolOn(saved.WorktreeBuildCache), r.Header.Get("X-Persona-Client"))
	}
	if settings.BoolOn(beforeTodoSettings.SidebarDerivedNav) != settings.BoolOn(saved.SidebarDerivedNav) {
		s.logf("assistant: sidebar_derived_nav changed: %t -> %t (route=PUT /api/v1/assistant client=%q)", settings.BoolOn(beforeTodoSettings.SidebarDerivedNav), settings.BoolOn(saved.SidebarDerivedNav), r.Header.Get("X-Persona-Client"))
	}
	s.settingsChanged(ctx)
	if schedulesPausedOf(beforeTodoSettings) != schedulesPausedOf(saved) {
		s.schedule().WakeSchedule() // re-check the due list immediately on pause and resume
	}
	if strengthAtlasChanged {
		s.healthStrengthAtlasChanged(ctx)
	}
	if in.OutboundVoiceGate != nil || in.ApprovalInlinePreview != nil || in.ApprovalInlinePreviewMaxChars != nil {
		_, _ = s.invalidateAssistantLark(ctx)
	}
	if leadersReordered {
		s.directionTreeSoon()
	}
	// Revoke already captured requests as part of a policy edit. Forwarding stays
	// available; only a subsequent genuine request can rearm the snapshot.
	cacheBefore, cacheAfter := cacheKeepaliveOf(before), cacheKeepaliveOf(saved)
	if (in.CacheKeepalive != nil || in.CacheKeepaliveMinutes != nil || in.CacheKeepaliveMax != nil || in.CacheKeepaliveCloudCode != nil) && cacheBefore != cacheAfter {
		clearCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		for _, ref := range s.cacheKeepaliveRefs(ctx, before) {
			_ = s.call(clearCtx, ref.MachineID, "assistant.cache_clear", map[string]any{"session_id": ref.SessionID, "cache_keepalive_enabled": cacheAfter.Enabled}, nil)
		}
	}
	if in.SupervisionBatchMinutes != nil && supervisionBatchMinutesOf(s.settings(ctx)) != supervisionBatchMinutesOf(before) ||
		in.SupervisionDigestEnabled != nil || in.SupervisionTodoIntervalMinutes != nil || in.SupervisionDedupWindowMinutes != nil {
		s.rescheduleSupervision()
	}
	if in.MeetingTranscriptionExtension != nil || in.DictationTranscriptionExtension != nil {
		s.transcriptionReadinessChanged() // named again: probed again (the answer stands meanwhile)
	}
	if after := s.settings(ctx).Dashboards; in.Dashboards != nil && (before.Dashboards != nil && *before.Dashboards) != (after != nil && *after) {
		s.viewsComp().PagesListChanged(ctx) // the sidebar's Dashboards come or go (views/pages_events.go)
	}
	if in.Main != "" && in.Main != "-" && in.Main != before.Main {
		if before.Main != "" {
			s.handOverMainTasks(context.WithoutCancel(ctx), before.Main, in.Main)  // its open tasks follow the main conversation (main_handover.go)
			s.handOverMainAlways(context.WithoutCancel(ctx), before.Main, in.Main) // its Always-allow grants follow once (#16158)
		} else {
			s.handOverFormerMainTasks(context.WithoutCancel(ctx)) // after newMain / clearMain, old main sits in Former
			if len(before.Former) > 0 && before.Former[0].SessionID != "" && before.Former[0].SessionID != in.Main {
				s.handOverMainAlways(context.WithoutCancel(ctx), before.Former[0].SessionID, in.Main)
			}
		}
	}
	out := response()
	if notice := settings.OrchestrationPolicyNotice(in.OrchestrationPolicyRaw); notice != "" {
		out.OrchestrationPolicyNotice = notice // model_led was written and saved as guided: the client tells the owner once
	}
	apierr.WriteJSON(w, out)
}

// checkLauncher: the assistant runs Claude Code (claude -p), Codex (codex app-server) or an agent runtime that says it
// can (its launcher has assistant: docs/integrations/runtimes.md "Assistant"); anything else would fail every message. One that can't
// be probed now goes.
func (s *Service) checkLauncher(ctx context.Context, machine, launcher string) error {
	if proto.IsExternalLauncher(launcher) {
		return i18n.Err("external-adapter.purpose_unsupported")
	}
	if launcher == "claude" {
		return nil
	}
	if _, ok := s.device(ctx, machine); !ok || s.runtimeAssistantLauncher(ctx, machine, launcher) {
		return nil
	}
	var res struct {
		Detail proto.LauncherDetail `json:"detail"`
	}
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err := s.call(pctx, machine, DeviceLaunchersProbe, map[string]any{"name": launcher}, &res)
	cancel()
	if err == nil && res.Detail.Agent != "" && res.Detail.Agent != "claude" && res.Detail.Agent != "codex" {
		return i18n.Err("assistant-profile.launcher_agent", i18n.Args{"launcher": launcher, "agent": res.Detail.Agent})
	}
	return nil
}

// runtimeAssistantLauncher: launcher is one an agent runtime on machine offers to run the assistant (the node's
// launchers.list says assistant), not a login-shell launcher to probe.
func (s *Service) runtimeAssistantLauncher(ctx context.Context, machine, launcher string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var res struct {
		Launchers []proto.Launcher `json:"launchers"`
	}
	if err := s.models().CachedLauncherList(ctx, machine, launcherlist.ReadIn(""), &res); err != nil {
		return false
	}
	return slices.ContainsFunc(res.Launchers, func(l proto.Launcher) bool { return l.Name == launcher && l.Assistant })
}

func writeSettingsSaveError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, settings.ErrLabsConflict):
		apierr.WriteCode(w, http.StatusConflict, "configuration_conflict", err)
	case errors.Is(err, settings.ErrProfileConflict):
		apierr.Write(w, http.StatusConflict, err)
	case errors.Is(err, settings.ErrLabsSeenLimit), errors.Is(err, segmentrotate.ErrAutoFreshSegmentPatch):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, errAssistantSettingsUnread):
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}
