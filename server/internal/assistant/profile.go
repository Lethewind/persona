package assistant

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/admissionapi"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel/featurechanneladapt"
	"github.com/nwverse/persona/server/internal/assistant/instprep"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/todo/radar"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/settingshape"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// The assistant's own settings (settings `assistant`, docs/assistant/assistant.md "Boundary with hub"): the machine its
// conversations run on, its launcher, the user's time zone, "About me", the main conversation and the ones it replaced,
// and whether tasks from the main conversation are told only there. Only the assistant reads and writes them; hub.json's
// assistant section is their default (the hub's hello). It reports what the hub's own features need of them in every
// snapshot (Profile), and serves GET / PUT /api/v1/assistant, the warm-up and the memory routes.

// settingsKey is the setting the assistant keeps them in (the hub wrote the same JSON until 2026-11-04).
const settingsKey = settings.ProfileKey

type profileSave func(context.Context, settings.ProfileEdit, storedSettings) error

type profileEditOptions struct {
	selectMain  bool
	menu        *settings.MenuIntent // menu-only edit, in place of the general callback
	notify      *bool                // let the HTTP writer combine pin and settings notifications
	save        profileSave
	changed     *bool // conditional profile edit, including the first migration
	check       func(Settings) error
	sideRowOnly func(Settings) bool // the JSON profile was checked but not written
	leaders     func(*[]string, settings.ProfileEdit) error
}

var errAssistantSettingsUnread = errors.New("the assistant's settings could not be read")

// assistantRel is this manager's assistant directory on a machine, relative to its home (node assistant.prepare):
// assistant for the built-in manager, assistant-<id> for another (identity.AssistantDirName), in the state directory. It
// is spelled with the former state directory's name (compat.StateDir), which older nodes join to HOME as it is; a
// current node resolves either spelling to the state directory it runs on (node/assistant_guest.go assistantDirOf,
// #1681), so the spelling never decides where the directory is.
func (s *Service) assistantRel() string {
	return path.Join(compat.StateDir, identity.AssistantDirName(s.id))
}

// modelSettings are the settings in effect as the models read them (settingsView).
func (s *Service) modelSettings(ctx context.Context) models.SettingsView {
	v := s.settings(ctx)
	return models.NewSettingsView(v.MachineID, v.Main, v.mainRouteMachine(), v.Launcher, v.DefaultPermissionMode, v.LimitFallbacks, v.collaborationRolesOn()).
		WithAutomaticLimitFallbacks(autonomy.LimitFallbacksAuto(v.OrchestrationPolicy, v.LimitFallbacksOff, v.LimitFallbacks))
}

// savedLauncher is the main chat's launcher as saved ("": none); false while the settings cannot be read.
func (s *Service) savedLauncher(ctx context.Context) (string, bool) {
	v, ok := s.savedSettings(ctx)
	return v.Launcher, ok
}

// savedEffectiveLauncher is the main chat's launcher the saved settings put in effect; false while they cannot be
// read.
func (s *Service) savedEffectiveLauncher(ctx context.Context) (string, bool) {
	v, ok := s.savedSettings(ctx)
	if !ok {
		return "", false
	}
	return s.effective(ctx, v).Launcher, true
}

// Settings are the assistant's settings, as saved.
type Settings struct {
	assistantwire.UILabs
	assistantwire.InboxPaceSettings
	PromiseCheck *bool `json:"promise_check,omitempty"`
	// WorkspaceRules are used only by explicit backend preparation.
	WorkspaceRules workspacenaming.Rules `json:"workspace_rules,omitempty"`
	MachineID      string                `json:"machine_id"`
	Launcher       string                `json:"launcher"`
	// DefaultPermissionMode applies to new non-guest conversations and stopped Claude Code resumes without an explicit mode.
	// Empty selects the built-in bypassPermissions default; other agents keep legacy resume precedence, and live/explicit modes are unchanged.
	DefaultPermissionMode string `json:"default_permission_mode,omitempty"`
	// Timezone is the phone's (IANA name): routines and the snapshot read times in it, and the hub its own.
	Timezone string `json:"timezone,omitempty"`
	// TimezonePicked: the user picked Timezone by hand (#1855); while true, a device's own sync (a `timezone` written
	// without `timezone_picked`) leaves it alone. false: it follows the devices again. nil: never said (every write
	// lands, as before).
	TimezonePicked *bool `json:"timezone_picked,omitempty"`
	// Notes, once edited in the app, replace manager.json's assistant.notes.
	Notes *string `json:"notes,omitempty"`
	// OwnerAliases are the names the user explicitly adds for kb.owner; an empty list clears them.
	OwnerAliases []string `json:"owner_aliases,omitempty"`
	// Main is the main conversation (the Persona tab opens it): one long-running conversation, the others are side ones.
	Main          string `json:"main,omitempty"`
	MainSelection string `json:"main_selection,omitempty"`  // private generation, including reselection and clear
	MainMachineID string `json:"main_machine_id,omitempty"` // confirmed routing device of Main
	// DaemonAlertTargets explicitly allowlists direction conversation ids for personad daemon-alert. Empty denies all.
	DaemonAlertTargets []string `json:"daemon_alert_targets,omitempty"`
	// MainRotatedFrom links the automatically archived predecessor of the current (or next) main chat.
	MainRotatedFrom *SessionRef `json:"main_rotated_from,omitempty"`
	// Former are the main conversations replaced since (newest first, POST /api/v1/assistant/main/new): their machine
	// keeps listing them, archived, however long they are quiet.
	Former []FormerMain `json:"former_main,omitempty"`
	// MainTasksQuiet: tasks the main conversation opens are told only there, not pushed, on the Live Activity or in
	// task badges (#1731). nil is on (the default); the view always says what is in effect.
	MainTasksQuiet *bool `json:"main_tasks_quiet,omitempty"`
	// SupervisedTasksQuietUnread is opt-in (nil is off, preserving upstream defaults): when true, assistant/leader
	// dispatched supervised task sessions (agent_start / task_plan) are treated as digested by their supervisor and
	// stay out of Unread and finished-turn pushes unless escalated (needs_you) or replied to directly by the owner.
	SupervisedTasksQuietUnread *bool `json:"supervised_tasks_quiet_unread,omitempty"`
	// PromptWorkerSlim: slim first instructions for newly started task workers. An unset preference is off;
	// autonomous turns it on whatever is saved, without rewriting it (promptWorkerSlimOn).
	PromptWorkerSlim *bool `json:"prompt_worker_slim,omitempty"`
	// ApprovalMirrorMain shows eligible non-main assistant permission cards in Main too. Nil is on;
	// changing it applies to new cards, and every existing copy still resolves with its authoritative card.
	ApprovalMirrorMain            *bool `json:"approval_mirror_main,omitempty"`
	ApprovalPlainExplain          *bool `json:"approval_plain_explain,omitempty"`
	ApprovalInlinePreview         *bool `json:"approval_inline_preview,omitempty"`
	ApprovalInlinePreviewMaxChars *int  `json:"approval_inline_preview_max_chars,omitempty"`
	CrossSpaceBorrow              *bool `json:"cross_space_borrow_enabled,omitempty"` // spaceborrow (#29609); nil is off
	// ApprovalMirrorTools replaces the write-tool allowlist for new main-conversation and direct-bot
	// copies. Nil uses the default; an empty list disables both routes. Existing copies still finish.
	ApprovalMirrorTools    *[]string `json:"approval_mirror_tools,omitempty"`
	IdleAutoCompact        *bool     `json:"idle_auto_compact,omitempty"`
	IdleAutoCompactMinutes *int      `json:"idle_auto_compact_minutes,omitempty"`
	IdleAutoCompactTokens  *int      `json:"idle_auto_compact_tokens,omitempty"`
	// IdleAutoCompactMainLeadsOnly is opt-in (nil is off, preserving the default behaviour): when true, proactive idle
	// compaction of Assistant conversations is limited to the main conversation and direction leads; one-off side
	// conversations are released without an idle compaction. Pre-input compaction and task Agents are unaffected.
	IdleAutoCompactMainLeadsOnly *bool `json:"idle_auto_compact_main_leads_only,omitempty"`
	// MainAutoCompactTokens: optional token threshold for post-turn auto-compaction of the main conversation
	// (main_auto_compact.go); nil or 0 uses 75% of the effective compaction window.
	MainAutoCompactTokens *int `json:"main_auto_compact_tokens,omitempty"`
	// MainAutoCompactTurnEnd is opt-in (nil is off, preserving existing settle delay and relay queue behavior):
	// when true alongside idle_auto_compact, an over-threshold main conversation compacts shortly after turn end
	// and ahead of preemptible unattended supervision wakes.
	MainAutoCompactTurnEnd    *bool                            `json:"main_auto_compact_turn_end,omitempty"`
	IdleAutoRotate            *bool                            `json:"idle_auto_rotate,omitempty"`
	IdleAutoRotateMinutes     *int                             `json:"idle_auto_rotate_minutes,omitempty"`
	IdleAutoRotateTurns       *int                             `json:"idle_auto_rotate_turns,omitempty"`
	IdleAutoRotateDays        *int                             `json:"idle_auto_rotate_days,omitempty"`
	AgyIdleAutoCompact        *bool                            `json:"agy_idle_auto_compact,omitempty"`
	AgyIdleAutoCompactMinutes *int                             `json:"agy_idle_auto_compact_minutes,omitempty"`
	AgyIdleAutoCompactTokens  *int                             `json:"agy_idle_auto_compact_tokens,omitempty"`
	CacheKeepalive            *bool                            `json:"cache_keepalive,omitempty"`
	CacheKeepaliveMinutes     *int                             `json:"cache_keepalive_minutes,omitempty"`
	CacheKeepaliveMax         *int                             `json:"cache_keepalive_max,omitempty"`
	CacheKeepaliveCloudCode   assistantwire.CloudCodeKeepalive `json:"cache_keepalive_cloud_code,omitempty"`
	IdleReleaseMinutes        *int                             `json:"idle_release_minutes,omitempty"` // #12008, idle_compact_settings.go
	// AutoFreshSegment overrides only the fields the owner saves in Settings.
	AutoFreshSegment *assistantwire.AutoFreshSegmentPatch `json:"auto_fresh_segment,omitempty"`
	// StartRequestedTasks: a task_plan task the user asked for in so many words starts without the card's "Start"
	// (#2559). nil is on (the default).
	StartRequestedTasks       *bool  `json:"start_requested_tasks,omitempty"`
	HerdrTerminalReclaim      *bool  `json:"herdr_terminal_reclaim,omitempty"`
	HerdrTerminalGraceMinutes *int   `json:"herdr_terminal_grace_minutes,omitempty"`
	TaskWorkspacePreference   string `json:"task_workspace_preference,omitempty"`
	// ReadonlyMode leaves runtime protection unchanged unless the owner opts into prompt-only task constraints.
	ReadonlyMode string `json:"readonly_mode,omitempty"`
	// ExtensionInstructionsMode controls how extension instructions are injected ("inline" default, "indexed" opt-in).
	ExtensionInstructionsMode string `json:"extension_instructions_mode,omitempty"`
	// OrchestrationPolicy selects the autonomy tier: "guided" (the default) or "autonomous" (opt-in full autonomy,
	// owner Settings REST only). The retired "model_led" reads as guided (retireModelLedPolicy rewrites it once).
	OrchestrationPolicy string `json:"orchestration_policy,omitempty"`

	// These prompt overrides are saved through the owner-approved settings tool.
	LeaderAcceptancePrompt string `json:"leader_acceptance_prompt,omitempty"`
	AutoReviewFocusPrompt  string `json:"auto_review_focus_prompt,omitempty"`
	// MaxReworkRounds configures the stalled/low-ROI rework cap per task before
	// escalating to needs_user (and the autonomous rework ROI reminder threshold).
	// Nil / <= 0 defaults to maxReworkRounds (2). Always bounded by [1, maxTotalReworkRounds].
	MaxReworkRounds *int `json:"max_rework_rounds,omitempty"`
	// SentinelRecovery enables bounded automatic resume nudges (default on) when a supervised task's turn ends on the
	// runtime "No response requested." sentinel (#18675). An explicit false restores the historical sigUnjudged stop.
	SentinelRecovery *bool `json:"sentinel_recovery,omitempty"`
	// SentinelRecoveryMaxNudges caps the automatic resume nudges per recovery episode (default 2, clamped to [1,3]).
	SentinelRecoveryMaxNudges *int `json:"sentinel_recovery_max_nudges,omitempty"`
	// AutopullIdleDirections is opt-in (nil/false by default): active when
	// orchestration_policy is "autonomous", auto_supervision_mode is
	// "all" or "outcomes", and this flag is true; periodically wakes idle direction
	// leaders with open capacity and unattended-eligible ready to-dos.
	AutopullIdleDirections *bool `json:"autopull_idle_directions,omitempty"`
	// AutopullReplenishIdleDirections is opt-in (nil/false by default): only when
	// orchestration_policy is "autonomous", auto_supervision_mode == "all",
	// autopull_idle_directions == true, and this flag is true, Persona quietly wakes
	// idle repo-bound directions with zero active agents and zero unattended-eligible
	// ready to-dos (at most once per 24h per direction, with quality backoff) to run
	// a read-only repo scan and replenish 2-3 strictly internal ready engineering to-dos.
	AutopullReplenishIdleDirections *bool `json:"autopull_replenish_idle_directions,omitempty"`
	// PrioritizeOwnerRequests is opt-in (nil/false by default): elevates hub-verified owner-requested to-dos without an explicit override (#26979).
	PrioritizeOwnerRequests *bool `json:"prioritize_owner_requests,omitempty"`
	// RecordingDays is the old single retention of recordings (#3235): read as RecordingAudioDays while that is unset,
	// and a write of it sets RecordingAudioDays (#16412).
	RecordingDays *int `json:"recording_days,omitempty"`
	// RecordingAudioDays: how many days a recording's audio is kept (the phone deletes its copies, audio and text, at
	// it); 0 means forever, nil is RecordingDays or 14 (#16412).
	RecordingAudioDays *int `json:"recording_audio_days,omitempty"`
	// RecordingTextDays: how many days a recording's text (transcript, summary, live log, whoever wrote it) stays in the
	// knowledge base; nil or 0 means forever (#16412).
	RecordingTextDays *int `json:"recording_text_days,omitempty"`
	// MinutesDays: how many days a meeting's minutes stay once its transcript went with RecordingTextDays (#3780,
	// kb/recording_trim.go); nil or 0 means forever. Finite windows are never fewer than the text's (kb.MinutesDaysFor).
	MinutesDays *int `json:"minutes_days,omitempty"`
	// KBTopics: the knowledge base organizes knowledge points by topic (#3783, kb/topics.go). nil is on (the default).
	KBTopics *bool `json:"kb_topics,omitempty"`
	// Dashboards: conversations may draft pages the owner keeps in the sidebar (#15017, views/pages_ui.go). nil is off
	// (the default); only the owner changes it (a device with full access).
	Dashboards *bool `json:"dashboards,omitempty"`
	// MainBackgroundFolded folds main-chat background rounds (#4314); nil is on.
	MainBackgroundFolded *bool `json:"main_background_folded,omitempty"`
	// FoldRoutineRelayReplies opts the main chat into quiet completed relay reports when its background rounds fold.
	FoldRoutineRelayReplies *bool `json:"fold_routine_relay_replies,omitempty"`
	// MainBackgroundHoldsTurn holds routine main-chat background messages until the owner's next message; nil is off.
	MainBackgroundHoldsTurn *bool `json:"main_background_holds_turn,omitempty"`
	// MainBackgroundToNotifications routes routine main-chat background rounds and routine scheduled conclusions out of main chat (#24004); nil is off.
	MainBackgroundToNotifications *bool `json:"main_background_to_notifications,omitempty"`
	// MainCompactWindow: the compaction window, in tokens, the main conversation and each leader conversation are held to
	// when their launcher declares a larger one (#7314, #15318, main_compact_window.go); nil is 400000, 0 follows the
	// launcher.
	MainCompactWindow *int `json:"main_compact_window,omitempty"`
	// RecentTaskChats: the apps' sidebar Recent lists the chats a scheduled task or the background supervisor started
	// too, by last activity with the others (#8324; since #6228 they are only in All chats). Display only, one value
	// for every device. nil is off (the default).
	RecentTaskChats *bool `json:"recent_task_chats,omitempty"`
	// ConversationOrder is the user's manual order of ordinary conversation ids (#12017). Empty keeps activity-time
	// ordering. Clients append ids they do not currently hold so a limited read cannot silently discard the rest.
	ConversationOrder        []string                              `json:"conversation_order,omitempty"`
	PinnedConversations      []assistantwire.ConversationPin       `json:"pinned_conversations,omitempty"`
	AgentConversations       []assistantwire.ConversationPlacement `json:"agent_conversations,omitempty"`
	PinnedDirectionsMigrated bool                                  `json:"pinned_directions_migrated,omitempty"`
	// ConversationTagFilters is the user's exact filter-entry order above the conversation list (#12018). Nil keeps
	// the automatic all-in-use-tag row; a non-nil empty list is a deliberately customized empty row.
	ConversationTagFilters []string `json:"conversation_tag_filters"`
	// ConversationGroups are the sidebar's groups of chats in their order, each a tag and its color (#25940). Nil is
	// never set, and the filter entries stand in (convtags.Groups); an empty list is no group.
	ConversationGroups []assistantwire.ConversationGroup `json:"conversation_groups"`
	// WorkGuide enables the on-demand work guide and tools. Nil defaults to on.
	WorkGuide *bool `json:"work_guide,omitempty"`
	// PromptRuntimeSlim selects runtime-specific Assistant instructions. An unset preference is off; autonomous turns it
	// on whatever is saved, without rewriting it (promptRuntimeSlimOn).
	PromptRuntimeSlim *bool `json:"prompt_runtime_slim,omitempty"`
	// PromptDirect: stored false keeps the standard prompt profile under autonomous; unset or true there is the direct
	// profile, and guided ignores it (directPromptOn).
	PromptDirect *bool `json:"prompt_direct,omitempty"`
	// AgentNotesDispatch, AgentNotesDispatchBytes and AgentBackgroundSearch are unset by default: off, 8 KiB, off.
	UsageTaskOutcomes         *bool `json:"usage_task_outcomes,omitempty"`
	AgentNotesDispatch        *bool `json:"agent_notes_dispatch,omitempty"`
	AgentNotesDispatchBytes   *int  `json:"agent_notes_dispatch_bytes,omitempty"`
	AgentBackgroundSearch     *bool `json:"agent_background_search,omitempty"`
	assistantwire.ToolBudgets       // tool and pinned skill budget keys stay flat in the profile JSON
	// ConversationTopicsContext adds the conversation's open topics to <persona-context> and to compaction recovery
	// (#24589). The topic board itself does not depend on it. An unset preference is off.
	ConversationTopicsContext *bool `json:"conversation_topics_context,omitempty"`
	// ConversationTopicsAuto enables automatic topic organization after settled turns. An unset preference is off.
	ConversationTopicsAuto        *bool `json:"conversation_topics_auto,omitempty"`
	AutoApproveReversibleSettings *bool `json:"auto_approve_reversible_settings,omitempty"`
	// TasksKernel retains the old Labs preference for binary rollback.
	TasksKernel labsPreference `json:"tasks_kernel,omitzero"`
	// SettingsV2 stores the original Labs preference for a pre-GA binary after rollback.
	SettingsV2 labsPreference `json:"settings_v2,omitzero"`
	// TodosV2 retains the old Labs preference for binary rollback.
	TodosV2 *bool `json:"todos_v2,omitempty"`
	// RestartAutoResume resumes only supervised sessions proven interrupted by a manager or node restart.
	// nil is off (the default). It is independent of todos_v2; when both are on this stricter path is used.
	RestartAutoResume *bool `json:"restart_auto_resume,omitempty"`
	// TodosV2AutoSeen controls whether autonomously completed to-dos auto-clear unseen badges under todos_v2=true (#16098):
	// "off", "subtasks" (part_of children only), or "all_autonomous" (default when empty).
	TodosV2AutoSeen string `json:"todos_v2_auto_seen,omitempty"`
	// TodosV2PendingReviewSLAHours controls how many hours pending_review stays quiet in working under todos_v2=true
	// before escalating to needs_you (#16098): 0 (off — immediate needs_you), 12, 24 (default when nil), or 48.
	TodosV2PendingReviewSLAHours *int `json:"todos_v2_pending_review_sla_hours,omitempty"`
	// TodosV2CanWaitSLAHours controls how many hours non-critical can_wait decisions wait under todos_v2=true
	// before aging into active needs_you (#16098): 0 (off — never auto-escalate), 24, 48 (default when nil), or 72.
	TodosV2CanWaitSLAHours *int `json:"todos_v2_can_wait_sla_hours,omitempty"`
	// TodosV2FoldChildren controls whether non-urgent child tasks fold under their top-level parent goal in board
	// projection under todos_v2=true (#16098). nil is true (the default).
	TodosV2FoldChildren *bool `json:"todos_v2_fold_children,omitempty"`
	// TodosV2QuietHours is an optional 24-hour local-time quiet window ("HH:MM-HH:MM") under todos_v2=true during
	// which routine non-card, non-P0, non-notify_user pushes downgrade to LevelP2 (#16433). Empty disables it.
	TodosV2QuietHours string `json:"todos_v2_quiet_hours,omitempty"`
	// TodosV2DigestWindowMinutes is an optional burst-coalescing window in minutes under todos_v2=true (#16433):
	// 0 (default, disabled), 30, 60, or 120.
	TodosV2DigestWindowMinutes *int `json:"todos_v2_digest_window_minutes,omitempty"`
	// attentionDigest is the effective digest override from the Manager database. Its legacy JSON field remains
	// readable until the owner saves a workspace digest.
	attentionDigest *int
	// IntegrationsV2 retains the saved Labs preference for a downgrade (#14802).
	IntegrationsV2 *bool `json:"integrations_v2,omitempty"`
	// Record holds the feature channel and the Labs trials whose choice is a manager setting outside UILabs (#34178).
	featurechanneladapt.Record
	// CollaborationRoleCatalog is the retired parallel role catalog (#32131). The live roles of /model-roles are
	// the one source now (docs/assistant/collaboration-roles.md); this field stays only so an N-1 settings
	// document decodes and is written back without error or data loss. Nothing reads it as a role source.
	CollaborationRoleCatalog []assistantwire.CollaborationRoleConfig `json:"collaboration_role_catalog,omitempty"`
	VisualAnswersDensity     string                                  `json:"visual_answers_density,omitempty"`
	VisualEvidenceAnyPath    *bool                                   `json:"visual_evidence_any_path,omitempty"` // owner-gated arbitrary host image paths; default off
	// Preserve all four historical choices for peers that read this setting.
	// The rendered section has an independent hard cap of 4096 bytes.
	MemoryExtensionStandingBytes *int `json:"memory_extension_standing_bytes,omitempty"`
	// MemoryEntityNonMain enables recall for ordinary side chats and direction leaders.
	// Named spaces already recall relevant entries within their own boundaries.
	MemoryEntityNonMain   *bool `json:"memory_entity_non_main,omitempty"`
	MemoryApplicability   *bool `json:"memory_applicability,omitempty"`
	MemoryHandoffStanding *bool `json:"memory_handoff_standing,omitempty"`
	// LabsSeen is the set of experiment IDs acknowledged on any client of this assistant.
	LabsSeen []string `json:"labs_seen,omitempty"`
	// MeetingAttendanceDefault: the role a meeting recording pre-selects on the phone (off, listener, participant;
	// docs/assistant/meeting-minutes.md "Attending a meeting"); nil is off.
	MeetingAttendanceDefault *string `json:"meeting_attendance_default,omitempty"`
	// Meeting transcription stays on the device until the user chooses the hub. A nil glossary is empty;
	// a nil or empty extension reference selects the built-in transcription contribution.
	MeetingTranscriptionDefault *string   `json:"meeting_transcription_default,omitempty"`
	MeetingGlossary             *[]string `json:"meeting_glossary,omitempty"`
	// The reminders while a meeting records (#22603, meeting_guard_settings.go): after MeetingQuietMinutes with no speech
	// (nil: 20, 0: never), at MeetingLimitMinutes of recording (nil: 180, 0: never); MeetingQuietAutoEnd ends a quiet
	// meeting whose reminder nobody answered (nil: off, the owner's default).
	MeetingQuietMinutes           *int    `json:"meeting_quiet_minutes,omitempty"`
	MeetingLimitMinutes           *int    `json:"meeting_limit_minutes,omitempty"`
	MeetingQuietAutoEnd           *bool   `json:"meeting_quiet_auto_end,omitempty"`
	MeetingRoomWebRead            *bool   `json:"meeting_room_web_read,omitempty"`
	MeetingTranscriptionExtension *string `json:"meeting_transcription_extension,omitempty"`
	// MeetingTranscriptionInstall pins MeetingTranscriptionExtension to the installation the owner named
	// (transcribers.TranscriptionInstall): set with it on every PUT, never by the apps, never shown. Nil for the
	// built-in contribution (or a choice stored before pins were kept).
	MeetingTranscriptionInstall     *string `json:"meeting_transcription_install,omitempty"`
	DictationTranscriptionMode      *string `json:"dictation_transcription_mode,omitempty"`
	DictationTranscriptionExtension *string `json:"dictation_transcription_extension,omitempty"`
	DictationTranscriptionInstall   *string `json:"dictation_transcription_install,omitempty"`
	// DeliveryGate: three-tier closeout gate for PR/Issue tasks (off, merged, live; delivery.go). nil falls back to
	// DoneNeedsDelivery (true -> live, explicit false -> off) and otherwise defaults to merged.
	DeliveryGate            *string `json:"delivery_gate,omitempty"`
	ExternalDeployVerifiers *bool   `json:"external_deploy_verifiers,omitempty"`
	// DoneNeedsDelivery: legacy boolean toggle for live delivery gating (true -> live, false -> off; #3306,
	// delivery.go). Kept for backward compatibility alongside DeliveryGate.
	DoneNeedsDelivery *bool `json:"done_needs_delivery,omitempty"`
	// AgentTasks: every agent Persona starts is on a quiet, supervised todo (#3617, agent_tasks.go). nil is off (the
	// default).
	AgentTasks *bool `json:"agent_tasks,omitempty"`
	// TaskLessons: a supervised task accepted after friction teaches its project's next Agents what it learned
	// (#12295, task_lessons.go). nil is off (the default): no model call, no lesson written, no prompt changed.
	TaskLessons *bool `json:"task_lessons,omitempty"`
	// WaitUntil lets an execution Agent yield on a durable external condition instead of polling. nil is off.
	WaitUntil                      *bool `json:"wait_until,omitempty"`
	AcceptGoalLandingCheck         *bool `json:"accept_goal_landing_check,omitempty"`
	AcceptUnlandedFollowupRequired *bool `json:"accept_unlanded_followup_required,omitempty"`
	HandoffRequiresStructure       *bool `json:"handoff_requires_structure,omitempty"`
	// SpaceLocalReview is spacereview.SettingKey: an isolated space's tool-free draft review. nil is off.
	SpaceLocalReview *bool `json:"space_local_review_enabled,omitempty"`
	// MemoryDreaming consolidates durable preferences and explicit corrections from the idle main chat into
	// dreaming.md (memory_dream.go). nil falls back to manager.json's assistant.memory_dreaming (default off).
	MemoryDreaming *bool `json:"memory_dreaming,omitempty"`
	// OutboundVoiceGate selects the opt-in outbound voice gate mode (off, advisory, strict).
	// nil falls back to manager.json's assistant.outbound_voice_gate (default off).
	OutboundVoiceGate    *proto.OutboundVoiceGateMode `json:"outbound_voice_gate,omitempty"`
	OutboundComposeMode  *string                      `json:"outbound_compose_mode,omitempty"`
	OutboundDocBriefMode *string                      `json:"outbound_doc_brief_mode,omitempty"`
	// CloseEndedTerminals: when an Agent's session ends (its task is done or cancelled, it quit by itself or was told
	// to), its terminal tab is closed too, through the "Archive and close" path (#10355, agent_terminal_close.go).
	// nil is off (the default): the terminal stays, as since #4754.
	CloseEndedTerminals *bool `json:"close_ended_terminals,omitempty"`
	// AgentCardsToOwner is the older on/off form of AgentCardSupervision (#20354), read only while
	// AgentCardSupervision is unset: true resolves to "off", nil or false resolves to "main_only" (the default).
	AgentCardsToOwner *bool `json:"agent_cards_to_owner,omitempty"`
	// AgentCardSupervision controls which ordinary Agents' questions, permissions, plans and terminal dialogs go to a
	// supervising conversation first (ask_owner.go, #22285): "main_only" (default — only Agents on an open supervised
	// to-do originated by Persona's main conversation), "supervised" (any open supervised to-do), "all" (every ordinary
	// Agent, including standalone Agents' ordinary permissions), or "off" (all straight to the owner).
	AgentCardSupervision string `json:"agent_card_supervision,omitempty"`
	// AgentAutoNaming corrects recognizable placeholder names; nil is on. Manual titles are protected.
	AgentAutoNaming *bool `json:"agent_auto_naming,omitempty"`
	// AgentAutoNamingMax counts successful automatic title changes per session; nil is one.
	AgentAutoNamingMax *int `json:"agent_auto_naming_max,omitempty"`
	// AgentAutoNamingIntervalHours enables refresh after new output; nil or zero is off.
	AgentAutoNamingIntervalHours *int `json:"agent_auto_naming_interval_hours,omitempty"`

	// InboxTriageEnabled is the Inbox AI sorting, judging and recheck switch. nil is on.
	InboxTriageEnabled *bool `json:"inbox_triage_enabled,omitempty"`
	// InboxTranslateEnabled is the automatic Inbox translation pass. nil is on; manual translation is unaffected.
	InboxTranslateEnabled *bool `json:"inbox_translate_enabled,omitempty"`
	// SchedulesPaused stops automatic due-task dispatch while keeping the stored schedule and its state. nil is off.
	SchedulesPaused *bool `json:"schedules_paused,omitempty"`

	// InboxSignals: new Inbox messages the judge links to a supervised task reach its supervisor as the signal inbox
	// (#4293, supervise_inbox.go). nil is off (the default): each one is a supervisor turn.
	InboxSignals *bool `json:"inbox_signals,omitempty"`
	// InboxTodoForward: deterministically forward PR/Issue Inbox items to the bound open to-do's Agent without LLM
	// calls (#12492, inbox_forward.go). nil is off (the default): zero automatic forwards until opted in.
	InboxTodoForward *bool `json:"inbox_todo_forward,omitempty"`
	// PREventsRouteToAgent: when true, new actionable PR events observed by pr_status on an open to-do (merge conflict,
	// current-head CI failure, or current-head changes_requested / actionable review) route directly to the bound Agent
	// (send, queue, or non-user resume), falling back to supervisor wakes when unavailable (#12607, pr_status_route.go).
	// nil is off (the default), preserving existing pr_status supervision behavior.
	PREventsRouteToAgent *bool `json:"pr_events_route_to_agent,omitempty"`
	// InboxPost: the assistant may put a conversation into the Inbox (inbox_post, a task's "put it in the Inbox when
	// done", inbox_post.go). nil is on: a row only comes from the user's own request or a task they set. The Inbox
	// Sources page's switch for it.
	InboxPost *bool `json:"inbox_post,omitempty"`
	// IdleCloseHours: an agent Persona started that has been idle this many hours with nothing going on is closed
	// (tasks_idle.go); 0 turns the ordinary idle tier off, nil is 12 (the default).
	IdleCloseHours *int `json:"idle_close_hours,omitempty"`
	// DoneCloseMinutes: a done/idle Agent session with explicit completed work evidence may close after this many
	// quiet minutes when no active open-to-do hold remains; 0 turns the completed tier off, nil is 30 (the default).
	DoneCloseMinutes *int `json:"done_close_minutes,omitempty"`
	// DirectionIdleHours: a direction lead whose round left nothing that will wake it is told once in the receipt
	// (A), and after this many idle hours the main conversation gets one direction_idle line without a push (B,
	// #33595); 0 turns the notice off, nil is 3 (the default).
	DirectionIdleHours *int `json:"direction_idle_hours,omitempty"`
	// ArchiveClosedDays: a closed session idle this many days, on no to-do or only on done ones, is archived by itself
	// (agent_archive_auto.go, #3618); 0 turns it off, nil is 3 (the default).
	ArchiveClosedDays *int `json:"archive_closed_days,omitempty"`
	// ReviewSamplePercent: the share (0–100) of the finished supervised tasks that passed the judge's own check whose
	// review still goes to the main conversation (#3128, supervise_sample.go); the rest the judge closes. nil is 100:
	// every finished task waits for task_review, as before.
	ReviewSamplePercent *int `json:"review_sample_percent,omitempty"`
	// DispatchPolicy is the optional organization policy restricting which conversation classes may hand out work or
	// relay to the main or a leader conversation (dispatch_policy.go). nil or expired: every conversation behaves as
	// without it.
	DispatchPolicy *DispatchPolicy `json:"dispatch_policy,omitempty"`
	// StartDefaults is the optional policy of what task Agents start with beyond what their caller named, by the kind
	// of work (start_defaults.go). nil or expired: every task starts as without it.
	StartDefaults *StartDefaultsPolicy `json:"start_defaults,omitempty"`
	// Rulebooks are the managed rulebooks the owner set up (docs/assistant/rulebooks.md, rulebooks.go): named sets of
	// rules an extension granted assistant.entries.write curates and every owner conversation reads with
	// rulebook_read. Empty (the default): none, and the extensions' rulebook writes are refused.
	Rulebooks []assistantwire.RulebookConfig `json:"rulebooks,omitempty"`
	// Factbooks are the managed factbooks the owner set up (docs/assistant/factbooks.md, factbooks/): named ledger
	// scopes of type fact entries an extension granted assistant.entries.write mirrors when the book's
	// extension_self_write is on. Empty (the default): none, and fact writes are refused.
	Factbooks []assistantwire.FactbookConfig `json:"factbooks,omitempty"`
	// Leaders are the side conversations the user made leaders (#3133, supervise_leader.go): a task one hands out with
	// task_plan is supervised by it instead of the main conversation. Empty (the default): only the main one supervises.
	Leaders []string `json:"leaders,omitempty"`
	// LimitFallbacks are the launchers, first choice first, that a conversation the owner relies on goes on with when a
	// subscription's usage limit stops it, until that limit resets (#14435, limit_fallback.go). Empty (the default):
	// it waits for the reset (autonomous: other launchers unless LimitFallbacksOff). persona_settings writes both, PUT not.
	LimitFallbacks    []string `json:"limit_fallbacks,omitempty"`
	LimitFallbacksOff bool     `json:"limit_fallbacks_off,omitempty"`
	// MachineFallbacks are the backup computers, first choice first, that the main conversation, direction leaders, and
	// unbound default routines fail over to when the primary computer stays offline past MachineFallbackMinutes
	// (#15119, machine_fallback.go). Empty (the default) disables automatic cross-machine failover.
	MachineFallbacks []string `json:"machine_fallbacks,omitempty"`
	// MachineFallbackMinutes is how many minutes a computer must stay offline before automatic failover moves
	// conversations or falls back default routines to MachineFallbacks (#15119). nil or 0 uses the 10-minute default.
	MachineFallbackMinutes *int `json:"machine_fallback_minutes,omitempty"`
	// BriefingWaits tunes the briefing's deterministic wait rows. Nil uses the supervision thresholds. Changes use
	// persona_settings' owner approval or the allowlisted reversible-setting approval in modules.go.
	BriefingWaits moduleValue `json:"briefing_waits,omitempty"`
	// WeeklyReview preserves the pre-cutover preference during profile updates (#30273).
	WeeklyReview moduleValue `json:"weekly_review,omitempty"`
	// Task Workspace stores its progress threshold, its default-off opt-in to automatic triage and its interval here.
	ProgressAway            moduleValue `json:"progress_away_hours,omitempty"`
	OwnerWordsTriageEnabled moduleValue `json:"owner_words_triage_enabled,omitempty"`
	OwnerWordsTriageEvery   moduleValue `json:"owner_words_triage_every_minutes,omitempty"`
	// InterjectBackground: a message the user sends while a Claude conversation is still answering moves what runs in
	// the foreground (Bash commands, subagents) to the background, so the message is taken up at once instead of after
	// them (Claude Code 2.1.139 or later, node/assistant_interject.go). nil is off (the default). A round the
	// user did not start is moved to the background by their message either way (owner_preempt.go).
	InterjectBackground *bool `json:"interject_background,omitempty"`
	// ClaudeInteractive: a Claude assistant conversation runs in interactive Claude Code instead of `claude -p`
	// (#10058, node/assistant_tui.go). nil is off (the default). Observed, not documented by Anthropic: a Claude
	// subscription's 5-hour window lasts longer in interactive use; driving the interactive program from Persona may also
	// be read as a different kind of use than it is, so it is the owner's opt-in.
	ClaudeInteractive *bool `json:"claude_interactive,omitempty"`
	TUISubmitConfirm  *bool `json:"tui_submit_confirm,omitempty"` // nil = dual-evidence submit confirmation on
	// FollowDefaultsAcrossAgents: a conversation that follows the defaults is handed off to their launcher when they run
	// another kind of agent (follow_handoff.go). nil is off (the default): it keeps its own agent.
	FollowDefaultsAcrossAgents *bool `json:"follow_defaults_across_agents,omitempty"`
	// OwnerReplyApproval enables exact, one-shot approval of server-prepared connector batches. It never creates an
	// Always rule. PersistentOwnerActionCards independently keeps only reconstructable proposals pending indefinitely.
	OwnerReplyApproval         *bool `json:"owner_reply_approval,omitempty"`
	PersistentOwnerActionCards *bool `json:"persistent_owner_action_cards,omitempty"`
	// An explicitly empty phrase list disables reply approval. Do not omit it when encoding Settings: an omitted field
	// decodes as nil and would silently restore the default phrases after a write or restart.
	OwnerApprovalPhrases []string `json:"owner_reply_approval_phrases"`
	// LoadAllTools: every Persona tool of an assistant conversation is loaded up front, as before #7317. nil is off
	// (the default): only the frequently used ones are, the rest wait behind ToolSearch (tool_loading.go).
	LoadAllTools *bool                         `json:"load_all_tools,omitempty"`
	ToolSurface  assistantwire.ToolSurfaceMode `json:"sota_tool_surface,omitempty"`
	// ToolFolding is the MCP tool-folding switch (#23568); an unset value defaults on (toolfold.ToolFoldingEnabled), explicit false is the rollback.
	ToolFolding *bool `json:"tool_folding,omitempty"`
	// ToolFoldingSensitive selects the high-sensitivity treatment: "exclude" (default scene baseline) or "fold" (fold-only).
	ToolFoldingSensitive string `json:"tool_folding_sensitive,omitempty"`
	// NextSuggestions: chats that have no suggestion of their own (Persona's conversations, Codex and the other
	// runtimes) get the next message suggested by the suggest.next model after a turn (#4644, suggest_next.go). nil is
	// off (the default).
	NextSuggestions *bool `json:"next_suggestions,omitempty"`
	// MainSupervisesOwnTasks: the main conversation follows up the tasks no leader supervises itself. nil is off (the
	// default, #4927): the background supervisor does (supervise_background.go).
	MainSupervisesOwnTasks *bool `json:"main_supervises_own_tasks,omitempty"`
	// AutoSupervisionMessages is the older on/off form of AutoSupervisionMode, read only while the mode is unset: nil
	// or true is all, false is off. A write of the mode keeps it in step (mode != off) for older readers and downgrades.
	AutoSupervisionMessages *bool `json:"auto_supervision_messages,omitempty"`
	// AutoSupervisionMode: which automatic supervision messages (the follow-up messages that wake the main, leader or
	// background supervisor conversation) the assistant sends (supervise_switch.go). all (the default) sends every one;
	// outcomes only a task's terminal handoff, stop, failure, explicit done/blocked/question report and decisions, not
	// the routine checks made while it runs; off none, and what still waits is withdrawn. "" falls back to
	// AutoSupervisionMessages. The task ledger, the owner's own questions and acceptance, permission cards and approval
	// answers do not depend on it.
	AutoSupervisionMode string `json:"auto_supervision_mode,omitempty"`
	// SupervisionTriage is opt-in: eligible routine signals use the Sorting model before waking a supervisor.
	SupervisionTriage *bool `json:"supervision_triage,omitempty"`
	// PromptContextDedup enables grouped supervision entries and omits the About Me notes from compaction recovery.
	// autonomous turns it on whatever is saved, without rewriting it (promptContextDedupOn).
	PromptContextDedup *bool `json:"prompt_context_dedup,omitempty"`
	// ScheduleConclusionRelay relays scheduled runs' conclusions into the main conversation (#30415); on under autonomous.
	ScheduleConclusionRelay *bool `json:"schedule_conclusion_relay,omitempty"`
	// ScheduleLauncherFallback reruns a scheduled run that hit a usage limit or failed to start once on the next
	// launcher of its role, and escalates repeated failures to the main conversation and the Inbox (#30414); on under
	// autonomous.
	ScheduleLauncherFallback *bool `json:"schedule_launcher_fallback,omitempty"`
	// SupervisionBatchMinutes independently batches routine supervision per final recipient, anchored at its first
	// routine signal. Nil or 0 preserves the legacy shared gather and spacing. Immediate signals bypass the batch.
	SupervisionBatchMinutes *int `json:"supervision_batch_minutes,omitempty"`
	// SupervisionDigestEnabled opts into the unified routine digest: configurable per-to-do spacing and semantic
	// dedup, with fail-open model urgency screening. Nil preserves the older manager-configured batch behavior.
	SupervisionDigestEnabled *bool `json:"supervision_digest_enabled,omitempty"`
	// SupervisionTodoIntervalMinutes is the least time between routine wakes for one to-do while the digest is on.
	SupervisionTodoIntervalMinutes *int `json:"supervision_todo_interval_minutes,omitempty"`
	// SupervisionDedupWindowMinutes bounds elapsed-time semantic fingerprint suppression while the digest is on.
	SupervisionDedupWindowMinutes *int `json:"supervision_dedup_window_minutes,omitempty"`
	// StaleTodoEnabled defaults on. False suppresses supervisor, briefing and owner-escalation stale paths.
	StaleTodoEnabled *bool `json:"stale_todo_enabled,omitempty"`
	// StaleTodoAfterMinutes is the first no-next-step supervisor threshold (#25853). Nil uses 1440 minutes.
	StaleTodoAfterMinutes *int `json:"stale_todo_after_minutes,omitempty"`
	// StaleTodoUnstartedAfterMinutes is the earlier no-due-date threshold; nil uses 360 minutes.
	StaleTodoUnstartedAfterMinutes *int `json:"stale_todo_unstarted_after_minutes,omitempty"`
	// StaleTodoBriefAfterMinutes and StaleTodoOwnerAfterMinutes are the briefing and owner-escalation levels.
	// Defaults are 4320 (72h) and 10080 (7d); the complete ladder must be ordered and within 1–10080.
	StaleTodoBriefAfterMinutes *int `json:"stale_todo_brief_after_minutes,omitempty"`
	StaleTodoOwnerAfterMinutes *int `json:"stale_todo_owner_after_minutes,omitempty"`
	// QuestionTimeoutMinutes: an Agent's question that is none of the owner's six decisions and stays unanswered this
	// long is answered with "go on with your best judgment and state your assumption" (ask_timeout.go). Nil or 0 is
	// off (the default): such a question waits as before.
	QuestionTimeoutMinutes *int `json:"question_timeout_minutes,omitempty"`
	// ParkWatchAutoApprove admits every non-forbidden command watch without an approval card while true. Nil is off.
	// It never changes forbidden-command refusal and never writes the exact-command approval ledger.
	ParkWatchAutoApprove *bool `json:"park_watch_auto_approve,omitempty"`
	watchstall.Settings        // watch-stall keys stay flat in the profile JSON
	// BackgroundSupervisorKeepsContext: the background supervisor is one long conversation again from its next round,
	// keeping each later round in context, as before #7315 (rounds already run from the first turn stay on their own
	// branches). nil is off (the default): each round starts from its first turn with only that round's facts and tools
	// (supervise_round.go).
	BackgroundSupervisorKeepsContext *bool `json:"background_supervisor_keeps_context,omitempty"`
	// MainHandoffSkipsBackground: a new main conversation (New main chat, the idle rotation) carries over only the
	// owner's own recent exchanges, not the background rounds (supervision, other conversations' messages, patrols,
	// follow-ups, task notices; prompts.BackgroundRounds). false is off (the default): the recent messages are every
	// round's, as before. The summary is carried over either way.
	MainHandoffSkipsBackground bool `json:"main_handoff_skips_background,omitempty"`
	// UrgentRelay enables opt-in queue and mid-turn priority for authorized conversation_send requests.
	// false keeps normal FIFO (the default). true lets main/owner urgent and p0 messages preempt routine work,
	// with aging to prevent starvation, and lets authorized interrupt: true sends use native mid-turn preemption.
	UrgentRelay               bool  `json:"urgent_relay,omitempty"`
	RelayNoInterruptOwnerTurn *bool `json:"relay_no_interrupt_owner_turn,omitempty"` // queue machine relays behind an active owner turn (#33479); nil/false off
	// RelayQueueAlertMinutes reminds a wake-intended conversation_send sender once after its queued message waits at
	// least this many minutes without delivery. nil or 0 is off (the default).
	RelayQueueAlertMinutes *int `json:"relay_queue_alert_minutes,omitempty"`
	// ChatReplyRelay: after a conversation wrote into a Lark chat as the user, other people's new messages there are
	// told to it (chat_reply.go). nil is off (the default); on while true, and turning it off drops those still queued.
	ChatReplyRelay *bool `json:"chat_reply_relay,omitempty"`
	// ChatReplyHinted: the one-time hint that the feature exists was given to a conversation (chat_reply.go). The
	// assistant writes it itself; PUT /api/v1/assistant does not.
	ChatReplyHinted bool `json:"chat_reply_hinted,omitempty"`
	// ChatReplyMutedChats are Lark chats (by feed ID) where chat_reply relays are stopped even while
	// assistant.chat_reply_relay is on (chat_reply.go). Written through persona_settings; PUT /api/v1/assistant does not.
	ChatReplyMutedChats []chatReplyMutedChat `json:"chat_reply_muted_chats,omitempty"`
	// BackgroundSupervisor is the background supervisor's conversation, on BackgroundSupervisorMachineID, started at
	// BackgroundSupervisorAt: made on first use, "" until then. BackgroundSupervisorAnnounced: the main conversation
	// was told once that it follows up its tasks. The assistant writes these itself; PUT /api/v1/assistant does not.
	BackgroundSupervisor          string     `json:"background_supervisor,omitempty"`
	BackgroundSupervisorMachineID string     `json:"background_supervisor_machine_id,omitempty"`
	BackgroundSupervisorAt        *time.Time `json:"background_supervisor_at,omitempty"`
	BackgroundSupervisorAnnounced bool       `json:"background_supervisor_announced,omitempty"`
}

// chatReplyMutedChat is one Lark chat excluded from chat_reply relays (chat_reply.go,
// persona_settings assistant.chat_reply_relay_muted_chats).
type chatReplyMutedChat struct {
	Chat  string `json:"chat"`
	Title string `json:"title,omitempty"`
}

// FormerMain is a main conversation that was replaced, and until when it was the main one.
type FormerMain struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	Until     time.Time `json:"until"`
}

type storedSettings = settingshape.Preserving[Settings]

func withProfileDigest(record storedSettings, digest *int) storedSettings {
	v := record.Value()
	v.attentionDigest = digest
	return record.With(v)
}

// settingsBook keeps the settings read last (with no database: the only copy).
type settingsBook struct {
	change      sync.Mutex // one change at a time
	mu          sync.Mutex
	profile     settings.ProfileCache[storedSettings]
	mcpLanguage string
	autonomy    *autonomy.Engine
	// modelLedRetired: this manager moved a stored model_led to guided (retireModelLedPolicy), so the settings view
	// carries orchestration_policy_notice for the clients to tell the owner once.
	modelLedRetired atomic.Bool
}

// savedSettings returns the last persisted profile and distinguishes an outage from an empty row.
func (s *Service) savedSettings(ctx context.Context) (Settings, bool) {
	p, ok := s.prefs.profile.Load(ctx, s.store, withProfileDigest, s.logf)
	if !ok {
		return Settings{}, false
	}
	return p.Value(), true
}

// cachedSettingsRead returns the last in-memory Settings snapshot without DB or hub RPC.
func (s *Service) cachedSettingsRead() (Settings, bool) {
	p, _, _ := s.prefs.profile.Snapshot()
	if p == nil {
		return Settings{}, false
	}
	return p.Value(), true
}

func (s *Service) updateSettings(ctx context.Context, fn func(*Settings) error) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, fn, profileEditOptions{})
}

// Check the automatic edit's recorded before-image under the write lock.
func (s *Service) updateSettingsChecked(ctx context.Context, fn func(*Settings) error, check func(Settings) error) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, fn, profileEditOptions{check: check})
}

// A custom writer saves side rows atomically with the complete profile.
func (s *Service) updateSettingsSave(ctx context.Context, fn func(*Settings) error, save profileSave) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, fn, profileEditOptions{save: save})
}

func (s *Service) updateSettingsSaveChecked(ctx context.Context, fn func(*Settings) error, edit profileEditOptions) (Settings, error) {
	return s.updateProfile(ctx, func(value *Settings, _ settings.ProfileEdit) error { return fn(value) }, edit)
}

func (v Settings) normalizedPins() []assistantwire.ConversationPin {
	return convpins.Normalize(v.PinnedConversations, v.Main, v.BackgroundSupervisor, validSessionID)
}

func (s *Service) updateProfile(ctx context.Context, fn func(*Settings, settings.ProfileEdit) error, edit profileEditOptions) (Settings, error) {
	b := &s.prefs
	b.change.Lock()
	var gateChanged, notify, migrated bool
	defer func() {
		b.change.Unlock()
		if edit.notify != nil {
			*edit.notify = notify
		} else if notify {
			broadcastSettingsChanged(ctx, s)
		}
		if gateChanged {
			s.reconcileDeploymentPolicy(ctx)
		}
	}()
	mcpSettings := func(v Settings) settings.MCPToolSettings {
		v = s.effective(ctx, v)
		return settings.NewMCPToolSettings(v.ToolFolding, v.LoadAllTools, v.WorkGuide, v.Dashboards, v.OwnerReplyApproval,
			v.WaitUntil != nil && *v.WaitUntil, settings.BoolOn(v.ExternalDeployVerifiers), v.MachineID, v.Main, v.mainRouteMachine(),
			v.BackgroundSupervisor, cmp.Or(v.BackgroundSupervisorMachineID, v.MachineID), v.Leaders).WithBudgets(settings.EffectiveToolBudgets(v.ToolBudgets))
	}
	before, floor := settings.MCPToolSettings{}, ""
	var previous Settings
	if edit.changed != nil {
		edit.save = convpins.Save[storedSettings](edit.changed, &migrated)
	}
	change := func(v *Settings, write settings.ProfileEdit, changes *settings.ChangeSet) error {
		previous = *v
		// Seed leaders before the first unpin. Side-row writers defer migration.
		if !v.PinnedDirectionsMigrated && settings.Conditional(write.Store()) && edit.sideRowOnly == nil {
			if err := convpins.Migrate(ctx, write, &v.PinnedConversations, v.Leaders, s.sameMachine, func(id string) string {
				return s.directionMachine(ctx, s.effective(ctx, *v), id)
			}); err != nil {
				return err
			}
			migrated, v.PinnedDirectionsMigrated = true, true
			changes.RequireMigration()
		}
		if edit.menu != nil {
			if migrated {
				v.PinnedConversations = v.normalizedPins()
			}
			return changes.ApplyMenu(&v.UILabs, *edit.menu)
		}
		before, floor = mcpSettings(previous), deliveryGateOf(previous)
		if err := fn(v, write); err != nil {
			return err
		}
		if edit.selectMain || previous.Main != v.Main || previous.MainMachineID != v.MainMachineID {
			v.MainSelection = rand.Text()
		}
		if edit.leaders != nil {
			if err := edit.leaders(&v.Leaders, write); err != nil {
				return err
			}
		}
		v.PinnedConversations = v.normalizedPins()
		if proto.IsExternalLauncher(v.Launcher) {
			return i18n.Err("external-adapter.purpose_unsupported")
		}
		return nil
	}
	v, result, err := settings.Update(ctx, &b.profile, s.store(), withProfileDigest, change, edit.check, edit.sideRowOnly, edit.save, errAssistantSettingsUnread, s.logf)
	if err != nil || result.NoOp() {
		return v, err
	}
	if edit.menu != nil {
		notify = result.Menu().SavedChanged() || migrated && !slices.Equal(previous.normalizedPins(), v.PinnedConversations)
		return v, nil
	}
	if result.Unpair() {
		s.tags.Unpair() // still under change, never take the book lock while holding prefs.mu
	}
	priorLeads, currentLeads := previous.Leaders, v.Leaders
	if !slices.Equal(priorLeads, currentLeads) || previous.Main != v.Main || previous.BackgroundSupervisor != v.BackgroundSupervisor {
		s.directions.seats.ProfileChanged(v.Main, v.BackgroundSupervisor, currentLeads)
	}
	gateChanged = floor != deliveryGateOf(v)
	notify = !slices.Equal(previous.normalizedPins(), v.PinnedConversations)
	if len(priorLeads) != len(currentLeads) || slices.ContainsFunc(priorLeads, func(id string) bool { return !slices.Contains(currentLeads, id) }) {
		s.directionRolesChanged(context.WithoutCancel(ctx), priorLeads, currentLeads)
		notify = true
	}
	if before.Changed(mcpSettings(v)) {
		s.mcpChanges.Notify()
	}
	return v, nil
}

const (
	todosV2AutoSeenOff           = "off"
	todosV2AutoSeenSubtasks      = "subtasks"
	todosV2AutoSeenAllAutonomous = "all_autonomous"

	todosV2DefaultPendingReviewSLAHours = 24
	todosV2DefaultCanWaitSLAHours       = 48
	todosV2DefaultDigestWindowMinutes   = 0
)

var (
	todosV2AutoSeenModes           = []string{todosV2AutoSeenOff, todosV2AutoSeenSubtasks, todosV2AutoSeenAllAutonomous}
	todosV2PendingReviewSLAOptions = []int{0, 12, 24, 48}
	todosV2CanWaitSLAOptions       = []int{0, 24, 48, 72}
	todosV2DigestWindowOptions     = []int{0, 30, 60, 120}
	// memoryExtensionStandingOptions are the standing budgets the owner may choose, in bytes: 4 KB (the default),
	// 8 KB, 16 KB and 32 KB remain valid settings for older hubs.
	memoryExtensionStandingOptions = []int{memoryapp.StandingDefault, 8192, 16384, 32768}
)

// memoryExtensionStandingBytes is the owner's choice of the memory extension's standing budget (Settings.
// MemoryExtensionStandingBytes); an unset or unknown value is memoryapp.StandingDefault.
func (v Settings) memoryExtensionStandingBytes() int {
	if v.MemoryExtensionStandingBytes != nil && slices.Contains(memoryExtensionStandingOptions, *v.MemoryExtensionStandingBytes) {
		return *v.MemoryExtensionStandingBytes
	}
	return memoryapp.StandingDefault
}

// memoryExtensionStandingBytes is the owner's choice as saved now (settingsLastGood: a failed read keeps the last one
// read), for each assembly of a standing channel.
func (s *Service) memoryExtensionStandingBytes(ctx context.Context) int {
	v, _ := s.settingsLastGood(ctx)
	return v.memoryExtensionStandingBytes()
}

func (v Settings) workGuideOn() bool { return v.WorkGuide == nil || *v.WorkGuide }

func (v Settings) hasTaskWorkspaceSettings() bool {
	return len(v.Leaders) > 0 || string(v.OwnerWordsTriageEnabled) == "true" ||
		v.todosV2PendingReviewSLAHours() != todosV2DefaultPendingReviewSLAHours ||
		v.todosV2CanWaitSLAHours() != todosV2DefaultCanWaitSLAHours ||
		v.todosV2DigestWindowMinutes() != todosV2DefaultDigestWindowMinutes || v.todosV2QuietHours() != ""
}

func (v Settings) restartAutoResumeOn() bool { return settings.BoolOn(v.RestartAutoResume) }
func (v Settings) collaborationRolesOn() bool {
	return v.on(featurechannel.FeatureCollaborationRoles())
}

// on says whether feature f is on for this manager on its channel, as if every module ran: a read needing one checks it.
func (v Settings) on(f featurechannel.Feature) bool {
	return featurechanneladapt.FromSettings(v.Channel(), v.UILabs, v.Record, featurechannel.ModuleHealth()).On(f)
}

// promptContextDedupOn groups supervision entries and leaves About me out of compaction recovery: when saved on, or
// under autonomous (autonomy.PromptSlimSetting).
func (v Settings) promptContextDedupOn() bool {
	return autonomy.PromptSlimSetting(v.OrchestrationPolicy, v.PromptContextDedup)
}

// promptRuntimeSlimOn selects runtime-specific Assistant instructions: when saved on, or under autonomous.
func (v Settings) promptRuntimeSlimOn() bool {
	return autonomy.PromptSlimSetting(v.OrchestrationPolicy, v.PromptRuntimeSlim)
}

// directPromptOn is whether the main conversation has the direct prompt profile (docs/assistant/assistant.md "Prompt
// profiles"): under autonomous unless prompt_direct is stored false, never under guided. It supersedes
// promptRuntimeSlimOn for the assistant directory's instruction file.
func (v Settings) directPromptOn() bool {
	return autonomy.PromptDirectSetting(v.OrchestrationPolicy, v.PromptDirect)
}

// promptWorkerSlimOn gives newly started task workers their slim first instruction: when saved on, or under autonomous.
func (v Settings) promptWorkerSlimOn() bool {
	return autonomy.PromptSlimSetting(v.OrchestrationPolicy, v.PromptWorkerSlim)
}

func (s *Service) collaborationRolesEnabled(ctx context.Context) bool {
	v, _ := s.settingsLastGood(ctx)
	return v.collaborationRolesOn()
}

func (s *Service) reversibleSettingsEnabled(ctx context.Context) bool {
	v, ok := s.settingsLastGood(ctx)
	return ok && s.autoApproveReversibleSettings(ctx, v)
}

func (s *Service) autoApproveReversibleSettings(ctx context.Context, v Settings) bool {
	if v.AutoApproveReversibleSettings != nil {
		return *v.AutoApproveReversibleSettings
	}
	return s.hello(ctx).Assistant.AutoApproveReversibleSettings
}

// workspaceCheckpointRewindOn is the Labs trial of atomic workspace and conversation rewind, off until the owner
// turns it on.
func (v Settings) workspaceCheckpointRewindOn() bool {
	return v.on(featurechannel.FeatureWorkspaceCheckpointRewind())
}

// labsPreference distinguishes an omitted Labs preference from an explicit opt-out.
type labsPreference struct{ state uint8 }

const (
	labsUnset = settings.LabsUnset
	labsOff   = settings.LabsOff
	labsOn    = settings.LabsOn
)

func (v labsPreference) isSet() bool { return v.state != labsUnset }

func (v labsPreference) MarshalJSON() ([]byte, error) {
	return settings.MarshalLabsPreference(v.state)
}

func (v *labsPreference) UnmarshalJSON(data []byte) error {
	return settings.UnmarshalLabsPreference(data, &v.state)
}

func (v Settings) todosV2AutoSeenMode() string {
	if slices.Contains(todosV2AutoSeenModes, v.TodosV2AutoSeen) {
		return v.TodosV2AutoSeen
	}
	return todosV2AutoSeenAllAutonomous
}

func (v Settings) todosV2PendingReviewSLAHours() int {
	if v.TodosV2PendingReviewSLAHours != nil && slices.Contains(todosV2PendingReviewSLAOptions, *v.TodosV2PendingReviewSLAHours) {
		return *v.TodosV2PendingReviewSLAHours
	}
	return todosV2DefaultPendingReviewSLAHours
}

func (v Settings) todosV2CanWaitSLAHours() int {
	if v.TodosV2CanWaitSLAHours != nil && slices.Contains(todosV2CanWaitSLAOptions, *v.TodosV2CanWaitSLAHours) {
		return *v.TodosV2CanWaitSLAHours
	}
	return todosV2DefaultCanWaitSLAHours
}

func (v Settings) todosV2FoldChildrenOn() bool {
	return v.TodosV2FoldChildren == nil || *v.TodosV2FoldChildren
}

func (v Settings) todosV2QuietHours() string {
	raw := strings.TrimSpace(v.TodosV2QuietHours)
	if raw == "" {
		return ""
	}
	if _, ok := settings.ParseQuietHours(raw); !ok {
		return ""
	}
	return raw
}

func (v Settings) todosV2DigestWindowMinutes() int {
	if v.attentionDigest != nil {
		return *v.attentionDigest
	}
	if v.TodosV2DigestWindowMinutes != nil && slices.Contains(todosV2DigestWindowOptions, *v.TodosV2DigestWindowMinutes) {
		return *v.TodosV2DigestWindowMinutes
	}
	return todosV2DefaultDigestWindowMinutes
}

// prEventsRouteToAgentOn reports whether assistant.pr_events_route_to_agent is enabled (off by default; on under autonomous).
func (s *Service) prEventsRouteToAgentOn(ctx context.Context) bool {
	v := s.settings(ctx)
	return autonomy.BoolSetting(v.OrchestrationPolicy, "assistant.pr_events_route_to_agent", v.PREventsRouteToAgent)
}

// settings are the settings in effect, what the rest of the package reads (the main conversation, the machine, the time
// zone; isMain and mainTasksQuiet for short): the machine one the hub has (else the hub's default), the launcher the
// assistant's own (else hub.json's, else claude; Model configuration › Main chat goes over it: launcherNow). A read that fails once
// they were read serves those (settingsLastGood): the zero value would say there is no main conversation, which
// would let it be archived and title it by its first message for that moment.
func (s *Service) settings(ctx context.Context) Settings {
	v, _ := s.settingsLastGood(ctx)
	return s.effective(ctx, v)
}

func (s *Service) effective(ctx context.Context, v Settings) Settings {
	v.ConversationGroups = convtags.Groups(v.ConversationGroups, v.ConversationTagFilters)
	return s.profileDefaults(ctx, v)
}

// Profile writers apply manager defaults, not read projections. Saving groups derived from filters would freeze
// that list on an unrelated edit (including starting or rotating the main conversation).
func (s *Service) profileDefaults(ctx context.Context, v Settings) Settings {
	def := s.hello(ctx).Assistant
	v.MachineID, v.Launcher = settings.Placement(v.MachineID, v.Launcher, def)
	if def.SupervisionBatchMinutes != nil {
		v.SupervisionBatchMinutes = def.SupervisionBatchMinutes
	}
	return v
}

// notes is what the assistant knows about the user: edited in the app, else manager.json's assistant.notes.
func (s *Service) notes(ctx context.Context) string {
	if n := s.settings(ctx).Notes; n != nil {
		return strings.TrimSpace(*n)
	}
	return strings.TrimSpace(s.hello(ctx).OwnerNotes)
}

func quietOn(v *bool) bool { return v == nil || *v }

func inboxTriageEnabledOf(v Settings) bool    { return quietOn(v.InboxTriageEnabled) }
func inboxTranslateEnabledOf(v Settings) bool { return quietOn(v.InboxTranslateEnabled) }
func schedulesPausedOf(v Settings) bool       { return v.SchedulesPaused != nil && *v.SchedulesPaused }

// mainTasksQuiet: a task opened from the main conversation now is quiet (main_tasks_quiet, on by default).
func (s *Service) mainTasksQuiet(ctx context.Context) bool {
	return quietOn(s.settings(ctx).MainTasksQuiet)
}

func (v Settings) supervisedTasksQuietUnreadOn() bool {
	return v.SupervisedTasksQuietUnread != nil && *v.SupervisedTasksQuietUnread
}

func (s *Service) supervisedTasksQuietUnread(ctx context.Context) bool {
	return s.settings(ctx).supervisedTasksQuietUnreadOn()
}

// interjectBackground: a message sent while a conversation answers moves its foreground work to the background
// (interject_background, off by default). The owner's message to a round they did not start does so whatever this says
// (owner_preempt.go).
// claudeInteractive: Claude assistant conversations run in interactive Claude Code (claude_interactive, off by default).
func (s *Service) claudeInteractive(ctx context.Context) bool {
	v := s.settings(ctx).ClaudeInteractive
	return v != nil && *v
}

var defaultOwnerApprovalPhrases = []string{"发", "同意"} // i18n-ignore: exact affirmative owner input, not displayed text

func ownerReplyApprovalOn(v Settings) bool {
	return v.OwnerReplyApproval != nil && *v.OwnerReplyApproval
}

func persistentOwnerActionCardsOn(v Settings) bool {
	return v.PersistentOwnerActionCards != nil && *v.PersistentOwnerActionCards
}

func ownerApprovalPhrases(v Settings) ([]string, error) {
	return settings.OwnerApprovalPhrasesWithDefaults(v.OwnerApprovalPhrases, defaultOwnerApprovalPhrases)
}

func ownerApprovalPhrase(v Settings, text string) bool {
	if !ownerReplyApprovalOn(v) {
		return false
	}
	phrases, err := ownerApprovalPhrases(v)
	return err == nil && settings.OwnerApprovalPhrase(phrases, text)
}

func (s *Service) interjectBackground(ctx context.Context) bool {
	v := s.settings(ctx).InterjectBackground
	return v != nil && *v
}

// startRequestedTasks: task_plan starts the tasks the user asked for without waiting for "Start" (start_requested_tasks,
// on by default).
func (s *Service) startRequestedTasks(ctx context.Context) bool {
	return quietOn(s.settings(ctx).StartRequestedTasks)
}

// Bounds of recording_audio_days and recording_text_days (0: forever) and of the old recording_days (no forever).
const (
	minRecordingDays = 0
	maxRecordingDays = 3650
)

// recordingDaysValid: d is a saved retention within bounds (the old recording_days had no forever).
func recordingDaysValid(d *int, legacy bool) bool {
	return d != nil && *d >= minRecordingDays && *d <= maxRecordingDays && (!legacy || *d > 0)
}

// recordingAudioDays is how many days a recording's audio is kept (recording_audio_days, else the old
// recording_days, else 14); 0 means forever.
func (s *Service) recordingAudioDays(ctx context.Context) int {
	return recordingAudioDaysOf(s.settings(ctx))
}

func recordingAudioDaysOf(v Settings) int {
	if recordingDaysValid(v.RecordingAudioDays, false) {
		return *v.RecordingAudioDays
	}
	if recordingDaysValid(v.RecordingDays, true) {
		return *v.RecordingDays
	}
	return kb.DefaultRecordingDays
}

// recordingTextDays is how many days a recording's text stays in the knowledge base (recording_text_days); 0, the
// default, means forever.
func (s *Service) recordingTextDays(ctx context.Context) int {
	return recordingTextDaysOf(s.settings(ctx))
}

func recordingTextDaysOf(v Settings) int {
	if recordingDaysValid(v.RecordingTextDays, false) {
		return *v.RecordingTextDays
	}
	return kb.DefaultRecordingTextDays
}

// Bounds of minutes_days.
const (
	minMinutesDays = 0
	maxMinutesDays = 3650
)

// minutesDaysSetting is minutes_days as saved, 0 when unset or out of bounds (kb.MinutesDaysFor: the default).
func minutesDaysSetting(v Settings) int {
	if d := v.MinutesDays; d != nil && *d >= minMinutesDays && *d <= maxMinutesDays {
		return *d
	}
	return 0
}

// minutesDays is the effective minutes_days: 0 means forever (the default, and always while the text is kept
// forever); otherwise never fewer than recording_text_days.
func (s *Service) minutesDays(ctx context.Context) int {
	v := s.settings(ctx)
	return kb.MinutesDaysFor(minutesDaysSetting(v), recordingTextDaysOf(v))
}

// meetingRoles are the values of meeting_attendance_default, off (the default) first.
var meetingRoles = []string{recordingwire.AttendanceOff, recordingwire.AttendanceListener, recordingwire.AttendanceParticipant}

// meetingAttendanceDefault is the role a meeting recording pre-selects (meeting_attendance_default, off by default).
func (s *Service) meetingAttendanceDefault(ctx context.Context) string {
	return meetingAttendanceOf(s.settings(ctx))
}

// meetingAttendanceOf is meetingAttendanceDefault of settings already read (the view reads them once).
func meetingAttendanceOf(v Settings) string {
	if r := v.MeetingAttendanceDefault; r != nil && slices.Contains(meetingRoles, *r) {
		return *r
	}
	return recordingwire.AttendanceOff
}

// settingsLastGood is savedSettings, except that a transient read failure serves the settings read last when there
// are any. A false result means neither a read nor a last good copy is available. Callers whose default would be
// destructive use it: the recording retention falling back to 14 days for one
// locked-database round would make the next KB prune delete recordings the user kept for longer (#4008). Callers for
// which a stale value is risky (kbZone: moving the archive into a possibly old time zone) keep using savedSettings.
func (s *Service) settingsLastGood(ctx context.Context) (Settings, bool) {
	if v, ok := s.savedSettings(ctx); ok {
		return v, true
	}
	rejectTodoListCache(ctx)
	return s.cachedSettingsRead()
}

// ensureSettingsReadable lets channel entry points retry a cold read failure. An empty store is a valid profile.
func (s *Service) ensureSettingsReadable(ctx context.Context) error {
	if _, ok := s.settingsLastGood(ctx); !ok {
		return errAssistantSettingsUnread
	}
	return nil
}

// recordingTextDaysNow is recordingTextDays for the knowledge base's engine, which has no context of its own. A
// transient settings read failure keeps the value read last (settingsLastGood); settings never successfully read keep
// the text forever, so one locked-database round can never shorten the retention and prune recordings early.
func (s *Service) recordingTextDaysNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	if !ok {
		return 0
	}
	return recordingTextDaysOf(v)
}

// recordingAudioDaysNow is recordingAudioDays for the knowledge base's engine, read like recordingTextDaysNow; only
// settings never successfully read fall back to the default.
func (s *Service) recordingAudioDaysNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	if !ok {
		return kb.DefaultRecordingDays
	}
	return recordingAudioDaysOf(v)
}

// minutesDaysNow is minutes_days as saved for the knowledge base's engine (0: forever by default), read like
// recordingTextDaysNow: a transient failure keeps the value read last, so it never deletes minutes the user kept for
// longer. The engine raises only positive values to recording_text_days (kb.Engine.MinutesDays).
func (s *Service) minutesDaysNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	if !ok {
		return 0
	}
	return minutesDaysSetting(v)
}

// kbTopics: the knowledge base organizes knowledge points by topic (kb_topics, on by default).
func (s *Service) kbTopics(ctx context.Context) bool { return quietOn(s.settings(ctx).KBTopics) }

func (s *Service) mainBackgroundFolded(ctx context.Context) bool {
	return quietOn(s.settings(ctx).MainBackgroundFolded)
}
func (v Settings) foldRoutineRelayReplies() bool { return settings.BoolOn(v.FoldRoutineRelayReplies) }
func (v Settings) mainBackgroundHoldsTurn() bool { return settings.BoolOn(v.MainBackgroundHoldsTurn) }
func (v Settings) mainBackgroundToNotifications() bool {
	return settings.BoolOn(v.MainBackgroundToNotifications)
}
func (s *Service) recentTaskChats(ctx context.Context) bool {
	return settings.BoolOn(s.settings(ctx).RecentTaskChats)
}

// kbTopicsNow is kbTopics for the knowledge base loop, from the last settings read well: a database that does not
// answer neither starts nor stops the curation.
func (s *Service) kbTopicsNow() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	return !ok || quietOn(v.KBTopics)
}

// launcherNow is the launcher new conversations start with: Model configuration › Main chat's, else the assistant's own.
func (s *Service) launcherNow(ctx context.Context) string {
	if rec, err := s.models().ModelRecord(ctx, "assistant"); err == nil && rec.Binding.Provider != "" {
		return strings.TrimPrefix(rec.Binding.Provider, "launcher.")
	}
	return s.settings(ctx).Launcher
}

// mainLauncherNow resolves the main-only binding without changing new-chat defaults.
// An unreadable main override must not become permission to probe another launcher.
func (s *Service) mainLauncherNow(ctx context.Context) string {
	binding, err := s.models().ResolveModel(ctx, models.PurposeMain)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(binding.Provider, "launcher.")
}

// profile is what the hub's features need of the settings (Snapshot.Profile); tasks are the scheduled tasks and todos
// the open todos' agents as reported (either nil: unreadable, and Keep is left out, so the nodes keep what they list;
// Keep is left out too when what places the directions' sessions cannot be read, directionKeep). nil when the
// settings could not be read.
func (s *Service) profile(ctx context.Context, tasks []TaskView, todos *TodoReport) *Profile {
	saved, ok := s.savedSettings(ctx)
	if !ok {
		return nil
	}
	v := s.effective(ctx, saved)
	p := &Profile{MachineID: v.MachineID, Main: v.Main, MainMachineID: v.MainMachineID, Launcher: v.Launcher, Timezone: v.Timezone,
		ExtensionOwners: s.extensionOwners(ctx), Attention: s.attentionProfile(ctx),
		SupervisedTasksQuietUnread: v.supervisedTasksQuietUnreadOn(), BackgroundSupervisor: &v.BackgroundSupervisor, PinnedConversations: assistantwire.ConversationPinIDs(v.PinnedConversations)}
	if tasks != nil && todos != nil {
		if placed, err := s.directionKeep(ctx, v); err != nil {
			s.logf("assistant: keep: %v", err)
		} else if convs, ok := s.spaceKeep(ctx, v); ok {
			rows, _, err := s.logicalHistory().LogicalIndex()
			if err != nil {
				return p
			}
			v.PinnedConversations, err = convpins.Project(ctx, s.store(), v.normalizedPins(), s.sameMachine)
			if err != nil {
				return p
			}
			var canon func(string) string
			if d := s.logicalHistory().PhysicalDevices(); d != nil {
				canon = d.Canonical
			}
			p.Keep = logicalrow.ResolveKeep(keptSessions(v, tasks, todos.Links, s.leadSessions(ctx, v), convs, placed), rows, s.isArchived, canon)
		}
	}
	return p
}

// keptSessions are the conversations their machines list however long they have been quiet: main, former mains,
// scheduled tasks, open todo agents, background supervisor, current leaders, spaceKeep, and directionKeep (#4510,
// #10941, #11392, #11515). logicalrow.ResolveKeep resolves logical entries to active physical segments.
func keptSessions(v Settings, tasks []TaskView, links []TodoLink, leads, convs, placed []SessionRef) []SessionRef {
	main := []SessionRef{{MachineID: v.mainRouteMachine(), SessionID: v.Main}}
	for _, f := range v.Former {
		main = append(main, SessionRef{MachineID: f.MachineID, SessionID: f.SessionID})
	}
	background := SessionRef{MachineID: v.BackgroundSupervisorMachineID, SessionID: v.BackgroundSupervisor}
	return logicalrow.ExplicitKeep(main, tasks, links, background, v.PinnedConversations, leads, convs, placed)
}

// leadSessions are the current leaders' conversations (assistant.leaders without the main one), each on the computer
// its direction record names, else the assistant's (a leader not recorded yet, or the records unreadable). An ended
// direction is no longer in assistant.leaders, so its conversation leaves the set.
func (s *Service) leadSessions(ctx context.Context, v Settings) []SessionRef {
	spaces, _ := s.supervisors(ctx).Spaces(ctx)
	if len(v.Leaders)+len(spaces) == 0 {
		return nil
	}
	b := &s.directions
	b.mu.Lock()
	loaded := s.directionsLocked(ctx)
	out := make([]SessionRef, 0, len(v.Leaders))
	var resolveIdx []int
	for _, id := range v.Leaders {
		if id == "" || id == v.Main {
			continue
		}
		if d := b.m[id]; loaded && d != nil && d.Outside != nil {
			if d.Outside.MachineID != "" && d.Outside.SessionID != "" {
				out = append(out, SessionRef{MachineID: d.Outside.MachineID, SessionID: d.Outside.SessionID})
			}
			continue // never keep a synthetic direction id as though it were a conversation
		}
		machine := ""
		if d := b.m[id]; loaded && d != nil && d.MachineID != "" {
			machine = d.MachineID
		}
		if machine == "" {
			resolveIdx = append(resolveIdx, len(out))
		}
		out = append(out, SessionRef{MachineID: machine, SessionID: id})
	}
	b.mu.Unlock()
	for _, seat := range spaces {
		resolveIdx = append(resolveIdx, len(out))
		out = append(out, SessionRef{SessionID: seat.ID})
	}
	for _, idx := range resolveIdx {
		out[idx].MachineID = cmp.Or(s.conversationMachine(ctx, out[idx].SessionID, ""), v.MachineID)
	}
	return out
}

// settingsChanged: the hub learns them (the snapshot's profile) and the next message reads the time in the new zone.
func (s *Service) settingsChanged(ctx context.Context) {
	s.syncAutoSupervision(ctx)          // the automatic-supervision switch takes effect now (supervise_switch.go)
	s.releaseOwnerAgentCards(ctx)       // Agents' cards a supervisor holds go to the owner once that switch is on (ask_owner.go)
	s.transcriptionSettingsChanged(ctx) // only another contribution chosen drops the readiness answer
	s.ProfileChanged(ctx)
	s.syncAgyIdleCompactionToNodes(ctx)
	s.revalidateFailedStartDeferrals(ctx)
	s.publish(ctx)
}

// assistantCwd is this manager's assistant directory on d, or "" while d has not reported its home.
func (s *Service) assistantCwd(d Device) string {
	return identity.StateDirOn(d.Home, d.DataDir, identity.AssistantDirName(s.id))
}

type assistantView struct {
	assistantwire.UILabs
	assistantwire.FeatureChannels
	Sidebar *assistantwire.Sidebar `json:"sidebar,omitempty"`
	assistantwire.TodoReadMetadata
	MachineHandoffs           bool                    `json:"machine_handoffs,omitempty"`
	WorkspaceNamingVersion    string                  `json:"workspace_naming_version"`
	EffectiveWorkspaceRules   workspacenaming.Rules   `json:"effective_workspace_rules"`
	WorkspaceCleanupRetention taskworkspace.Retention `json:"workspace_cleanup_retention,omitempty"`
	SystemDefaults            *workspacenaming.Rules  `json:"system_defaults,omitempty"`
	Settings
	Manager                       string `json:"manager"`
	ConversationGroupsConditional bool   `json:"conversation_groups_conditional"`
	assistantwire.ConversationPinCapabilities
	PermissionDefaults         permissionDefaults `json:"permission_defaults"`
	Cwd                        string             `json:"cwd"`
	Conversations              []proto.Session    `json:"conversations"`
	MainSessionID              string             `json:"main_session_id,omitempty"`
	NotesEffective             string             `json:"notes_effective"`  // what the assistant is told about the user
	MainTasksQuiet             bool               `json:"main_tasks_quiet"` // in effect (the setting's own is left out while unset)
	SupervisedTasksQuietUnread bool               `json:"supervised_tasks_quiet_unread"`
	// InternalFleetAutonomy is manager.json's assistant.internal_fleet_autonomy in effect (read only: the settings
	// page shows the switch's state here, and only PUT /api/v1/settings/fleet-autonomy changes it).
	InternalFleetAutonomy         bool                             `json:"internal_fleet_autonomy"`
	ApprovalInlinePreview         bool                             `json:"approval_inline_preview"`
	ApprovalInlinePreviewMaxChars int                              `json:"approval_inline_preview_max_chars"`
	ApprovalPlainExplain          bool                             `json:"approval_plain_explain"`
	PromptWorkerSlim              bool                             `json:"prompt_worker_slim"`
	ApprovalMirrorMain            bool                             `json:"approval_mirror_main"`
	ApprovalMirrorTools           []string                         `json:"approval_mirror_tools"`
	IdleAutoCompact               bool                             `json:"idle_auto_compact"`
	IdleAutoCompactMinutes        int                              `json:"idle_auto_compact_minutes"`
	IdleAutoCompactTokens         int                              `json:"idle_auto_compact_tokens"`
	IdleAutoCompactMainLeadsOnly  bool                             `json:"idle_auto_compact_main_leads_only"`
	MainAutoCompactTokens         int                              `json:"main_auto_compact_tokens"`
	MainAutoCompactTurnEnd        bool                             `json:"main_auto_compact_turn_end"`
	IdleAutoRotate                bool                             `json:"idle_auto_rotate"`
	IdleAutoRotateMinutes         int                              `json:"idle_auto_rotate_minutes"`
	IdleAutoRotateTurns           int                              `json:"idle_auto_rotate_turns"`
	IdleAutoRotateDays            int                              `json:"idle_auto_rotate_days"`
	AgyIdleAutoCompact            bool                             `json:"agy_idle_auto_compact"`
	AgyIdleAutoCompactMinutes     int                              `json:"agy_idle_auto_compact_minutes"`
	AgyIdleAutoCompactTokens      int                              `json:"agy_idle_auto_compact_tokens"`
	CacheKeepalive                bool                             `json:"cache_keepalive"`
	CacheKeepaliveMinutes         int                              `json:"cache_keepalive_minutes"`
	CacheKeepaliveMax             int                              `json:"cache_keepalive_max"`
	CacheKeepaliveCloudCode       assistantwire.CloudCodeKeepalive `json:"cache_keepalive_cloud_code"`
	IdleReleaseMinutes            int                              `json:"idle_release_minutes"`

	AutoFreshSegment *assistantwire.AutoFreshSegmentSettings `json:"auto_fresh_segment,omitempty"`
	// StartRequestedTasks is in effect, like MainTasksQuiet.
	StartRequestedTasks             bool   `json:"start_requested_tasks"`
	HerdrTerminalReclaim            bool   `json:"herdr_terminal_reclaim"`
	HerdrTerminalGraceMinutes       int    `json:"herdr_terminal_grace_minutes"`
	TaskWorkspacePreference         string `json:"task_workspace_preference"`
	ReadonlyMode                    string `json:"readonly_mode"`
	ExtensionInstructionsMode       string `json:"extension_instructions_mode"`
	OrchestrationPolicy             string `json:"orchestration_policy"`
	OrchestrationPolicyNotice       string `json:"orchestration_policy_notice,omitempty"` // model_led_retired: model_led was moved to guided
	MaxReworkRounds                 int    `json:"max_rework_rounds"`
	AutopullIdleDirections          bool   `json:"autopull_idle_directions"`
	AutopullReplenishIdleDirections bool   `json:"autopull_replenish_idle_directions"`
	PrioritizeOwnerRequests         bool   `json:"prioritize_owner_requests"`
	CoveredByTask                   bool   `json:"covered_by_task"`
	// RecordingDays, DeliveryGate and DoneNeedsDelivery are in effect, like MainTasksQuiet. RecordingDays is the old
	// name of RecordingAudioDays, for clients from before #16412 (0: forever).
	RecordingDays      int                            `json:"recording_days"`
	RecordingAudioDays int                            `json:"recording_audio_days"`
	RecordingTextDays  int                            `json:"recording_text_days"`
	DeliveryGate       string                         `json:"delivery_gate"`
	DoneNeedsDelivery  bool                           `json:"done_needs_delivery"`
	GitHubAuthStatus   assistantwire.GitHubAuthStatus `json:"github_auth_status"`
	// MinutesDays is in effect: 0 means forever (the default); otherwise never fewer than RecordingTextDays.
	MinutesDays int `json:"minutes_days"`
	// KBTopics is in effect, like MainTasksQuiet.
	KBTopics bool `json:"kb_topics"`
	// Dashboards is in effect (off until the owner turns it on).
	Dashboards                    bool                          `json:"dashboards"`
	MainBackgroundFolded          bool                          `json:"main_background_folded"`
	FoldRoutineRelayReplies       bool                          `json:"fold_routine_relay_replies"`
	MainBackgroundHoldsTurn       bool                          `json:"main_background_holds_turn"`
	MainBackgroundToNotifications bool                          `json:"main_background_to_notifications"`
	BackgroundSeen                *assistantwire.BackgroundSeen `json:"background_seen,omitempty"`
	// RecentTaskChats is in effect, like DoneNeedsDelivery.
	RecentTaskChats               bool     `json:"recent_task_chats"`
	WorkGuide                     bool     `json:"work_guide"`
	PromptRuntimeSlim             bool     `json:"prompt_runtime_slim"`
	UsageTaskOutcomes             bool     `json:"usage_task_outcomes"`
	AgentNotesDispatch            bool     `json:"agent_notes_dispatch"`
	AgentNotesDispatchBytes       int      `json:"agent_notes_dispatch_bytes"`
	assistantwire.ToolBudgetsView          // effective tool and pinned skill budgets
	AgentBackgroundSearch         bool     `json:"agent_background_search"`
	ConversationTopicsContext     bool     `json:"conversation_topics_context"`
	ConversationTopicsAuto        bool     `json:"conversation_topics_auto"`
	TasksKernel                   bool     `json:"tasks_kernel"`       // Deprecated: Keep for clients that still check assistant.tasks-kernel.
	TaskConversations             bool     `json:"task_conversations"` // explicit independent task starts are supported
	TodosV2AutoSeen               string   `json:"todos_v2_auto_seen"`
	TodosV2PendingReviewSLAHours  int      `json:"todos_v2_pending_review_sla_hours"`
	TodosV2CanWaitSLAHours        int      `json:"todos_v2_can_wait_sla_hours"`
	TodosV2FoldChildren           bool     `json:"todos_v2_fold_children"`
	TodosV2QuietHours             string   `json:"todos_v2_quiet_hours"`
	TodosV2DigestWindowMinutes    int      `json:"todos_v2_digest_window_minutes"`
	AgentsHighlights              bool     `json:"agents_highlights"`
	TimelineHighlights            bool     `json:"timeline_highlights"`
	ReadableWorkRows              bool     `json:"readable_work_rows"`
	CollaborationRoles            bool     `json:"collaboration_roles"`
	WorkspaceCheckpointRewind     bool     `json:"workspace_checkpoint_rewind"`
	VisualAnswersDensity          string   `json:"visual_answers_density"`
	IntelligentUIV1               bool     `json:"intelligent_ui_v1"`
	VisualAnswersLane2B           bool     `json:"visual_answers_lane2b"`
	WorktreeBuildCache            bool     `json:"worktree_build_cache"`
	HealthStrengthAtlas           *bool    `json:"health_strength_atlas,omitempty"`
	SidebarDerivedNav             bool     `json:"sidebar_derived_nav"`
	LabsSeen                      []string `json:"labs_seen"`
	AutoApproveReversibleSettings bool     `json:"auto_approve_reversible_settings"`
	// MemoryExtensionStandingBytes is the saved preference: 4096, 8192, 16384 or 32768.
	MemoryExtensionStandingBytes int `json:"memory_extension_standing_bytes"`
	// MemoryEntityNonMain is in effect (the saved switch; default false): entity-mentioned memory also reaches the
	// owner's direction leaders and ordinary non-main conversations.
	MemoryEntityNonMain bool `json:"memory_entity_non_main"`
	// MemoryApplicability is in effect; MemoryHandoffStanding is the saved standing-rules switch (active only with applicability).
	MemoryApplicability   bool `json:"memory_applicability"`
	MemoryHandoffStanding bool `json:"memory_handoff_standing"`
	// MeetingAttendanceDefault is in effect (off until changed).
	MeetingAttendanceDefault      string   `json:"meeting_attendance_default"`
	MeetingTranscriptionDefault   string   `json:"meeting_transcription_default"`
	MeetingGlossary               []string `json:"meeting_glossary"`
	MeetingTranscriptionExtension string   `json:"meeting_transcription_extension"`
	MeetingTranscriptionReady     bool     `json:"meeting_transcription_ready"`
	// The meeting reminders in effect (#22603): minutes (0: never) and the auto-end.
	MeetingQuietMinutes             int    `json:"meeting_quiet_minutes"`
	MeetingLimitMinutes             int    `json:"meeting_limit_minutes"`
	MeetingQuietAutoEnd             bool   `json:"meeting_quiet_auto_end"`
	MeetingRoomWebRead              bool   `json:"meeting_room_web_read"`
	DictationTranscriptionMode      string `json:"dictation_transcription_mode"`
	DictationTranscriptionExtension string `json:"dictation_transcription_extension"`
	DictationTranscriptionReady     bool   `json:"dictation_transcription_ready"`
	// IdleCloseHours is in effect (0: ordinary idle tier off).
	IdleCloseHours int `json:"idle_close_hours"`
	// DoneCloseMinutes is in effect (0: completed-session tier off).
	DoneCloseMinutes int `json:"done_close_minutes"`
	// ArchiveClosedDays is in effect (0: off).
	ArchiveClosedDays int `json:"archive_closed_days"`
	// ReviewSamplePercent is in effect (100: every finished task waits for task_review).
	ReviewSamplePercent int `json:"review_sample_percent"`
	// InterjectBackground is in effect, like DoneNeedsDelivery.
	InterjectBackground bool `json:"interject_background"`
	// ClaudeInteractive is in effect, like DoneNeedsDelivery.
	ClaudeInteractive bool `json:"claude_interactive"`
	// FollowDefaultsAcrossAgents is in effect, like DoneNeedsDelivery.
	FollowDefaultsAcrossAgents bool `json:"follow_defaults_across_agents"`
	// Exact owner-action controls are always visible with their effective values on a hub that supports them.
	OwnerReplyApproval         bool     `json:"owner_reply_approval"`
	PersistentOwnerActionCards bool     `json:"persistent_owner_action_cards"`
	OwnerApprovalPhrases       []string `json:"owner_reply_approval_phrases"`
	// AgentTasks is in effect, like DoneNeedsDelivery.
	AgentTasks bool `json:"agent_tasks"`
	// TaskLessons is in effect, like DoneNeedsDelivery.
	TaskLessons bool `json:"task_lessons"`
	// WaitUntil is in effect for execution-agent MCP discovery and calls.
	WaitUntil                      bool `json:"wait_until"`
	AcceptGoalLandingCheck         bool `json:"accept_goal_landing_check"`
	AcceptUnlandedFollowupRequired bool `json:"accept_unlanded_followup_required"`
	HandoffRequiresStructure       bool `json:"handoff_requires_structure"`
	// MemoryDreaming is in effect (saved setting, else manager.json's assistant.memory_dreaming; default false).
	MemoryDreaming bool `json:"memory_dreaming"`
	// OutboundVoiceGate is in effect (saved setting, else manager.json's assistant.outbound_voice_gate; default off).
	OutboundVoiceGate    proto.OutboundVoiceGateMode `json:"outbound_voice_gate"`
	OutboundComposeMode  string                      `json:"outbound_compose_mode"`
	OutboundDocBriefMode string                      `json:"outbound_doc_brief_mode"`
	// CloseEndedTerminals is in effect, like DoneNeedsDelivery.
	CloseEndedTerminals bool `json:"close_ended_terminals"`
	// AgentCardsToOwner is in effect (true when AgentCardSupervision is "off"), for clients that know only the switch.
	AgentCardsToOwner bool `json:"agent_cards_to_owner"`
	// AgentCardSupervision is in effect: off, main_only, supervised or all.
	AgentCardSupervision         string `json:"agent_card_supervision"`
	AgentAutoNaming              bool   `json:"agent_auto_naming"`
	AgentAutoNamingMax           int    `json:"agent_auto_naming_max"`
	AgentAutoNamingIntervalHours int    `json:"agent_auto_naming_interval_hours"`

	InboxTriageEnabled    bool `json:"inbox_triage_enabled"`
	InboxTranslateEnabled bool `json:"inbox_translate_enabled"`
	SchedulesPaused       bool `json:"schedules_paused"`

	// InboxSignals is in effect, like DoneNeedsDelivery.
	InboxSignals bool `json:"inbox_signals"`
	// InboxTodoForward is in effect, like InboxSignals (#12492).
	InboxTodoForward bool `json:"inbox_todo_forward"`
	// PREventsRouteToAgent is in effect, like InboxSignals (false by default).
	PREventsRouteToAgent bool `json:"pr_events_route_to_agent"`
	// NextSuggestions is in effect, like DoneNeedsDelivery.
	NextSuggestions bool `json:"next_suggestions"`
	// MainSupervisesOwnTasks is in effect, like DoneNeedsDelivery: false means the background supervisor follows up
	// the tasks no leader supervises.
	MainSupervisesOwnTasks  bool `json:"main_supervises_own_tasks"`
	SupervisionBatchMinutes int  `json:"supervision_batch_minutes"`
	// SupervisionDigestEnabled is the new routine-digest switch; false also covers a hub that has not opted in.
	SupervisionDigestEnabled       bool `json:"supervision_digest_enabled"`
	SupervisionTodoIntervalMinutes int  `json:"supervision_todo_interval_minutes"`
	SupervisionDedupWindowMinutes  int  `json:"supervision_dedup_window_minutes"`
	StaleTodoEnabled               bool `json:"stale_todo_enabled"`
	StaleTodoAfterMinutes          int  `json:"stale_todo_after_minutes"`
	StaleTodoUnstartedAfterMinutes int  `json:"stale_todo_unstarted_after_minutes"`
	StaleTodoBriefAfterMinutes     int  `json:"stale_todo_brief_after_minutes"`
	StaleTodoOwnerAfterMinutes     int  `json:"stale_todo_owner_after_minutes"`
	// QuestionTimeoutMinutes is in effect: 0 when off.
	QuestionTimeoutMinutes int `json:"question_timeout_minutes"`
	// ParkWatchAutoApprove is in effect (false by default), so older clients can show the switch.
	ParkWatchAutoApprove bool `json:"park_watch_auto_approve"`
	watchstall.View           // effective values flattened into the view JSON
	// UrgentRelay and RelayQueueAlertMinutes are in effect (false / 0 when off).
	UrgentRelay               bool `json:"urgent_relay"`
	RelayQueueAlertMinutes    int  `json:"relay_queue_alert_minutes"`
	RelayNoInterruptOwnerTurn bool `json:"relay_no_interrupt_owner_turn"`
	// AutoSupervisionMessages is in effect (true unless the mode is off), for clients that know only the switch.
	AutoSupervisionMessages bool `json:"auto_supervision_messages"`
	// AutoSupervisionMode is in effect: all, outcomes or off.
	AutoSupervisionMode string `json:"auto_supervision_mode"`
	SupervisionTriage   bool   `json:"supervision_triage"`
	PromptContextDedup  bool   `json:"prompt_context_dedup"`
	// ScheduleConclusionRelay is in effect (autonomy.ScheduleConclusionRelaySetting).
	ScheduleConclusionRelay bool `json:"schedule_conclusion_relay"`
	// ScheduleLauncherFallback is in effect (autonomy.ScheduleLauncherFallbackSetting).
	ScheduleLauncherFallback bool `json:"schedule_launcher_fallback"`
}

// view is GET /api/v1/assistant; withArchived lists archived conversations too (flagged `archived`). It lists the
// assistant's own conversations; a space (space "health") lists that space's instead (docs/assistant/health.md), with
// that space's directory as Cwd.
func (s *Service) view(ctx context.Context, withArchived bool, space ...string) assistantView {
	return s.viewWithSettings(ctx, s.settings(ctx), withArchived, space...)
}

func (s *Service) viewWithSettings(ctx context.Context, v Settings, withArchived bool, space ...string) assistantView {
	v.PinnedConversations, _ = convpins.Project(ctx, s.store(), v.normalizedPins(), s.sameMachine)
	out, _, _ := s.viewWithSettingsAndTopics(ctx, v, withArchived, true, space...)
	return out
}

func (s *Service) viewWithSettingsAndTopics(ctx context.Context, v Settings, withArchived, includeTopicSummaries bool, space ...string) (assistantView, bool, error) {
	if setting, ok := s.moduleKernel(ctx).Setting(modapi.OwnerWordsTriageEnabledKey); ok {
		v.OwnerWordsTriageEnabled = moduleValue(setting.Value(json.RawMessage(v.OwnerWordsTriageEnabled)))
	}
	v.Leaders = s.listedDirectionLeaders(ctx, v.Leaders)
	v.PinnedDirectionsMigrated = false
	v.MainSelection = ""
	sp := ""
	if len(space) > 0 {
		sp = space[0]
	}
	dictationReady := s.dictationReadyNow(v)
	v.MeetingTranscriptionInstall = nil // the hub's own, never shown
	v.DictationTranscriptionInstall = nil
	// The retired v2 boolean shells stay in storage for binary rollback, but the
	// protocol-2 wire projection must never emit them. Clear the promoted copies
	// so the embedded Settings cannot serialize the rollback values.
	v.TodosV2 = nil
	v.IntegrationsV2 = nil
	v.SettingsV2 = labsPreference{}
	if sp == "" {
		v.MainMachineID = s.confirmedMainMachine(ctx, v)
	} else {
		v.PinnedConversations = nil
	}
	if from := v.MainRotatedFrom; from != nil && (sp != "" || s.conversationAvailable(ctx, from.MachineID, from.SessionID) != nil) {
		v.MainRotatedFrom = nil
	}
	v.Launcher = s.launcherNow(ctx)
	effectiveRules, _ := workspacenaming.Effective(v.WorkspaceRules, workspacenaming.Rules{})
	_, machineHandoffs := s.store().(machineHandoffStore)
	rotation := idleAutoRotateOf(v)
	policy := supervisionDigestPolicyOf(v)
	staleThresholds := staleTodoThresholdsOf(v)
	out := assistantView{MachineHandoffs: machineHandoffs && sp == "", WorkspaceNamingVersion: workspacenaming.Version, EffectiveWorkspaceRules: effectiveRules, SystemDefaults: new(workspacenaming.Defaults()), Settings: v, Manager: s.managerIdentity(), ConversationGroupsConditional: convtags.GroupWritesSupported(s.store()), PermissionDefaults: s.permissionDefaults(), Conversations: []proto.Session{}, NotesEffective: s.notes(ctx), MainTasksQuiet: quietOn(v.MainTasksQuiet), SupervisedTasksQuietUnread: v.supervisedTasksQuietUnreadOn(), FeatureChannels: featurechanneladapt.Channels(v.UILabs, v.Record, s.healthOn()),
		InternalFleetAutonomy:         s.hello(ctx).Assistant.InternalFleetAutonomy,
		TodoReadMetadata:              todoReadMetadataOf(v),
		ApprovalPlainExplain:          v.ApprovalPlainExplain != nil && *v.ApprovalPlainExplain,
		PromptWorkerSlim:              v.promptWorkerSlimOn(),
		ApprovalMirrorMain:            quietOn(v.ApprovalMirrorMain),
		ApprovalInlinePreview:         quietOn(v.ApprovalInlinePreview),
		ApprovalInlinePreviewMaxChars: proto.ApprovalInlinePreviewMaxChars(v.ApprovalInlinePreviewMaxChars),
		ApprovalMirrorTools:           approvalMirrorToolNames(v),
		StartRequestedTasks:           quietOn(v.StartRequestedTasks), RecordingDays: recordingAudioDaysOf(v), RecordingAudioDays: recordingAudioDaysOf(v),
		HerdrTerminalReclaim:      quietOn(v.HerdrTerminalReclaim),
		HerdrTerminalGraceMinutes: idleclose.TerminalGraceMinutes(v.HerdrTerminalGraceMinutes),
		RecordingTextDays:         recordingTextDaysOf(v), MinutesDays: kb.MinutesDaysFor(minutesDaysSetting(v), recordingTextDaysOf(v)),
		IdleAutoCompact: idleAutoCompactOf(v), IdleAutoCompactMinutes: idleAutoCompactMinutesOf(v), IdleAutoCompactTokens: idleAutoCompactTokensOf(v),
		IdleAutoCompactMainLeadsOnly: idleAutoCompactMainLeadsOnlyOf(v),
		MainAutoCompactTokens:        mainAutoCompactTokensOf(v), MainAutoCompactTurnEnd: mainAutoCompactTurnEndOf(v),
		IdleAutoRotate: rotation.enabled, IdleAutoRotateMinutes: rotation.minutes, IdleAutoRotateTurns: rotation.turns, IdleAutoRotateDays: rotation.days,
		AutoFreshSegment:   s.autoFreshSegmentView(v.AutoFreshSegment),
		AgyIdleAutoCompact: agyIdleAutoCompactOf(v), AgyIdleAutoCompactMinutes: agyIdleAutoCompactMinutesOf(v), AgyIdleAutoCompactTokens: agyIdleAutoCompactTokensOf(v),
		CacheKeepalive: cacheKeepaliveOf(v).Enabled, CacheKeepaliveMinutes: cacheKeepaliveOf(v).IntervalMinutes, CacheKeepaliveMax: cacheKeepaliveOf(v).MaxRequests, CacheKeepaliveCloudCode: v.CacheKeepaliveCloudCode,
		IdleReleaseMinutes: s.idleReleaseMinutes(ctx), MeetingAttendanceDefault: meetingAttendanceOf(v), KBTopics: quietOn(v.KBTopics),
		Dashboards:                  v.Dashboards != nil && *v.Dashboards,
		MeetingTranscriptionDefault: meetingTranscriptionDefaultOf(v), MeetingGlossary: meetingGlossaryOf(v),
		MeetingTranscriptionExtension: meetingTranscriptionExtensionOf(v), MeetingTranscriptionReady: s.transcriptionReadyCached(),
		MeetingQuietMinutes: meetingQuietMinutesOf(v), MeetingLimitMinutes: meetingLimitMinutesOf(v), MeetingQuietAutoEnd: meetingQuietAutoEndOf(v), MeetingRoomWebRead: meetingRoomWebReadOf(v),
		DictationTranscriptionMode: dictationModeOf(v), DictationTranscriptionExtension: dictationExtensionOf(v), DictationTranscriptionReady: dictationReady,
		TaskWorkspacePreference:         s.taskWorkspacePreference(ctx),
		WorkspaceCleanupRetention:       s.managedWorkspace().Retention(ctx),
		ReadonlyMode:                    readonlyModeOf(v),
		ExtensionInstructionsMode:       instprep.NormalizeExtensionInstructionsMode(v.ExtensionInstructionsMode),
		OrchestrationPolicy:             orchestrationPolicyOf(v),
		OrchestrationPolicyNotice:       s.modelLedRetiredNotice(),
		MaxReworkRounds:                 maxReworkRoundsOf(v),
		AutopullIdleDirections:          autopullIdleDirectionsOf(v),
		AutopullReplenishIdleDirections: autopullReplenishIdleDirectionsOf(v),
		PrioritizeOwnerRequests:         prioritizeOwnerRequestsOf(v),
		CoveredByTask:                   coveredByTaskOn(v),
		MainBackgroundFolded:            quietOn(v.MainBackgroundFolded),
		FoldRoutineRelayReplies:         v.foldRoutineRelayReplies(),
		MainBackgroundHoldsTurn:         v.mainBackgroundHoldsTurn(),
		MainBackgroundToNotifications:   v.mainBackgroundToNotifications(),
		WorkGuide:                       v.workGuideOn(),
		PromptRuntimeSlim:               v.promptRuntimeSlimOn(),
		UsageTaskOutcomes:               v.UsageTaskOutcomes != nil && *v.UsageTaskOutcomes,
		AgentNotesDispatch:              v.NotesEnabled(),
		AgentNotesDispatchBytes:         v.NotesBudget(),
		ToolBudgetsView:                 settings.ToolBudgetsView(v.ToolBudgets),
		AgentBackgroundSearch:           settings.BoolOn(v.AgentBackgroundSearch),
		ConversationTopicsContext:       settings.BoolOn(v.ConversationTopicsContext),
		ConversationTopicsAuto:          settings.BoolOn(v.ConversationTopicsAuto),
		AutoApproveReversibleSettings:   s.autoApproveReversibleSettings(ctx, v),
		TasksKernel:                     true,
		TaskConversations:               true,
		TodosV2AutoSeen:                 v.todosV2AutoSeenMode(),
		TodosV2PendingReviewSLAHours:    v.todosV2PendingReviewSLAHours(),
		TodosV2CanWaitSLAHours:          v.todosV2CanWaitSLAHours(),
		TodosV2FoldChildren:             v.todosV2FoldChildrenOn(),
		TodosV2QuietHours:               v.todosV2QuietHours(),
		TodosV2DigestWindowMinutes:      v.todosV2DigestWindowMinutes(),
		AgentsHighlights:                v.on(featurechannel.FeatureAgentsHighlights()),
		UILabs:                          v.UILabs,
		TimelineHighlights:              v.on(featurechannel.FeatureTimelineHighlights()),
		ReadableWorkRows:                v.on(featurechannel.FeatureReadableWorkRows()),
		CollaborationRoles:              v.collaborationRolesOn(),
		WorkspaceCheckpointRewind:       v.workspaceCheckpointRewindOn(),
		VisualAnswersDensity:            settings.VisualAnswersDensityMode(v.VisualAnswersDensity),
		IntelligentUIV1:                 v.on(featurechannel.FeatureIntelligentUIV1()),
		VisualAnswersLane2B:             v.on(featurechannel.FeatureVisualAnswersLane2B()),
		WorktreeBuildCache:              v.on(featurechannel.FeatureWorktreeBuildCache()),
		HealthStrengthAtlas:             s.healthStrengthAtlasView(v),
		SidebarDerivedNav:               v.on(featurechannel.FeatureSidebarDerivedNav()),
		MemoryExtensionStandingBytes:    v.memoryExtensionStandingBytes(),
		MemoryEntityNonMain:             s.memoryEntityNonMainOn(ctx),
		MemoryApplicability:             s.memoryApplicabilityOn(ctx),
		MemoryHandoffStanding:           s.memoryHandoffStandingOn(ctx),
		LabsSeen:                        append([]string{}, v.LabsSeen...),
		RecentTaskChats:                 v.RecentTaskChats != nil && *v.RecentTaskChats,
		DeliveryGate:                    deliveryGateOf(v),
		DoneNeedsDelivery:               deliveryGateOf(v) == deliveryGateLive, IdleCloseHours: int(idleclose.IdleAfter(v.IdleCloseHours) / time.Hour),
		DoneCloseMinutes:               int(idleclose.DoneAfter(v.DoneCloseMinutes) / time.Minute),
		GitHubAuthStatus:               s.githubAuthStatus(ctx),
		ArchiveClosedDays:              int(s.archiveClosedAfter(ctx) / (24 * time.Hour)),
		ReviewSamplePercent:            s.reviewSamplePercent(ctx),
		InterjectBackground:            v.InterjectBackground != nil && *v.InterjectBackground,
		ClaudeInteractive:              v.ClaudeInteractive != nil && *v.ClaudeInteractive,
		FollowDefaultsAcrossAgents:     v.FollowDefaultsAcrossAgents != nil && *v.FollowDefaultsAcrossAgents,
		OwnerReplyApproval:             ownerReplyApprovalOn(v),
		PersistentOwnerActionCards:     persistentOwnerActionCardsOn(v),
		OwnerApprovalPhrases:           settings.OwnerApprovalPhrasesForView(v.OwnerApprovalPhrases, defaultOwnerApprovalPhrases),
		AgentTasks:                     v.AgentTasks != nil && *v.AgentTasks,
		TaskLessons:                    v.TaskLessons != nil && *v.TaskLessons,
		WaitUntil:                      v.WaitUntil != nil && *v.WaitUntil,
		AcceptGoalLandingCheck:         v.AcceptGoalLandingCheck != nil && *v.AcceptGoalLandingCheck,
		AcceptUnlandedFollowupRequired: v.AcceptUnlandedFollowupRequired != nil && *v.AcceptUnlandedFollowupRequired,
		HandoffRequiresStructure:       v.HandoffRequiresStructure != nil && *v.HandoffRequiresStructure,
		MemoryDreaming:                 s.memoryDreamingOn(ctx, v),
		OutboundVoiceGate:              outboundvoice.ResolveGateMode(v.OutboundVoiceGate, s.hello(ctx).Assistant.OutboundVoiceGate),
		OutboundComposeMode:            outboundcompose.ResolveMode(v.OutboundComposeMode, s.hello(ctx).Assistant.OutboundComposeMode).String(),
		OutboundDocBriefMode:           outboundcompose.ResolveMode(v.OutboundDocBriefMode, s.hello(ctx).Assistant.OutboundDocBriefMode).String(),
		CloseEndedTerminals:            v.CloseEndedTerminals != nil && *v.CloseEndedTerminals,
		AgentCardsToOwner:              agentCardsToOwnerOf(v),
		AgentCardSupervision:           agentCardSupervisionOf(v),
		AgentAutoNaming:                quietOn(v.AgentAutoNaming),
		AgentAutoNamingMax:             agentNamingLimit(v),
		AgentAutoNamingIntervalHours:   agentNamingInterval(v),
		InboxTriageEnabled:             inboxTriageEnabledOf(v),
		InboxTranslateEnabled:          inboxTranslateEnabledOf(v),
		SchedulesPaused:                schedulesPausedOf(v),
		InboxSignals:                   v.InboxSignals != nil && *v.InboxSignals,
		InboxTodoForward:               v.InboxTodoForward != nil && *v.InboxTodoForward,
		PREventsRouteToAgent:           autonomy.BoolSetting(v.OrchestrationPolicy, "assistant.pr_events_route_to_agent", v.PREventsRouteToAgent),
		MainSupervisesOwnTasks:         !s.backgroundOn(v),
		SupervisionBatchMinutes:        supervisionBatchViewMinutes(v, policy),
		SupervisionDigestEnabled:       supervisionDigestSwitchOn(v),
		SupervisionTodoIntervalMinutes: supervisionTodoIntervalMinutesOf(v),
		SupervisionDedupWindowMinutes:  supervisionDedupWindowMinutesOf(v),
		StaleTodoEnabled:               staleTodoEnabled(v),
		StaleTodoAfterMinutes:          int(staleThresholds.Supervisor / time.Minute),
		StaleTodoUnstartedAfterMinutes: int(radar.EarlyThreshold(v.StaleTodoUnstartedAfterMinutes) / time.Minute),
		StaleTodoBriefAfterMinutes:     int(staleThresholds.Brief / time.Minute),
		StaleTodoOwnerAfterMinutes:     int(staleThresholds.Owner / time.Minute),
		QuestionTimeoutMinutes:         questionTimeoutMinutesOf(v),
		ParkWatchAutoApprove:           parkWatchAutoApproveOn(v),
		View:                           watchstall.Projection(v.Settings),
		UrgentRelay:                    v.UrgentRelay,
		RelayQueueAlertMinutes:         relaypriority.AlertMinutesOf(v.RelayQueueAlertMinutes),
		RelayNoInterruptOwnerTurn:      relaypriority.BoolPtrOn(v.RelayNoInterruptOwnerTurn),
		AutoSupervisionMessages:        autoSupervisionOf(v),
		AutoSupervisionMode:            supervisionModeOf(v),
		SupervisionTriage:              v.supervisionTriageOn(),
		PromptContextDedup:             v.promptContextDedupOn(),
		ScheduleConclusionRelay:        autonomy.ScheduleConclusionRelaySetting(v.OrchestrationPolicy, v.ScheduleConclusionRelay),
		ScheduleLauncherFallback:       autonomy.ScheduleLauncherFallbackSetting(v.OrchestrationPolicy, v.ScheduleLauncherFallback),
		NextSuggestions:                v.NextSuggestions != nil && *v.NextSuggestions}
	if out.ConversationGroupsConditional && out.ConversationGroups == nil {
		// An empty writable snapshot is [] on the wire. Leave the unset list in the stored profile alone.
		out.ConversationGroups = []assistantwire.ConversationGroup{}
	}
	if d, ok := s.device(ctx, v.MachineID); ok {
		out.Cwd = s.spaceCwd(ctx, d, sp)
	}
	out.Conversations = s.viewConversations(ctx, v, withArchived, sp)
	if sp == "" {
		out.Sidebar = sidebar.CountPtr(out.Conversations, s.managerIdentity())
		if !s.fleetOn() {
			s.fleet.sidebar.Observe(*out.Sidebar)
		}
	}
	var (
		topicsAvailable bool
		topicsErr       error
	)
	if includeTopicSummaries {
		topicsAvailable, topicsErr = s.attachConversationTopicSummaries(ctx, v.MachineID, sp, out.Conversations)
		if topicsErr != nil {
			s.logf("conversation topics: list summary projection failed: %v", topicsErr)
		}
	}
	return out, topicsAvailable, topicsErr
}

func (s *Service) viewConversations(ctx context.Context, v Settings, withArchived bool, space string) []proto.Session {
	host := sidebar.NewConversationViewHost(
		s.device,
		func(ctx context.Context, machine string) ([]proto.Session, bool) {
			m, found := s.fleetMachine(machine)
			if !found {
				return nil, false
			}
			s.seedFleetSessionViews(ctx)
			return s.decorateInventory(m.ID, s.assistantSessions(ctx, m), false, resolvedAssistantSpaces), true
		},
		s.sessions,
		s.fleetOn,
		func(ctx context.Context, c proto.Session) (string, bool) {
			return s.logicalHistory().ConversationRowSpace(ctx, c)
		},
		s.sameMachine,
		s.canonical,
		s.session,
		func(ctx context.Context) []string { return s.assistantMachines(ctx, v) },
		func(rows []proto.Session) []proto.Session { return s.dedupeAssistantConversations(v, rows) },
		func(ctx context.Context, machine string, rows []proto.Session) []proto.Session {
			return s.preserveOfflineConversations(ctx, v, machine, rows)
		},
	)
	return sidebar.ViewConversations(ctx, host, v.MachineID, v.Main, v.MainMachineID, withArchived, space)
}

func (s *Service) publishSidebar(ctx context.Context) {
	var devices []Device
	for _, m := range s.fleetMachines() {
		devices = append(devices, Device{ID: m.ID, Home: m.Home, DataDir: m.DataDir})
	}
	ctx = withRequestDevices(ctx, devices...)
	s.fleet.sidebar.Publish(s.managerIdentity(), func() []proto.Session { return s.viewConversations(ctx, s.settings(ctx), false, "") }, func(event assistantwire.SidebarEvent) {
		s.broadcastEvent(ctx, assistantwire.SidebarEvent{Type: "assistant_settings", Manager: event.Manager, Sidebar: event.Sidebar})
	})
}

func (s *Service) preserveOfflineConversations(ctx context.Context, v Settings, machineFilter string, existing []proto.Session) []proto.Session {
	host := sidebar.NewOfflinePreserveHost(
		s.store(),
		s.supervisors,
		func(ctx context.Context, id string) (sidebar.PreservedDirectionSnapshot, bool, bool) {
			d, found, loaded := s.directionSnapshot(ctx, id)
			fallback := ""
			if d.Told != nil {
				fallback = d.Told.Name
			}
			return sidebar.NewPreservedDirectionSnapshot(d.MachineID, d.Name, fallback, d.At, d.Outside != nil, d.EndedAt != nil), loaded, found
		},
		s.sameMachine,
		s.canonical,
	).WithOfflineLedgers(
		func(ctx context.Context, missing []string) ([]sidebar.PreservedDeletion, error) {
			rows, err := s.deletedConversationsSnapshot(ctx)
			var deleted []sidebar.PreservedDeletion
			for _, row := range rows {
				if slices.Contains(missing, row.ID) {
					deleted = append(deleted, sidebar.NewPreservedDeletion(row.Machine, row.ID))
				}
			}
			return deleted, err
		},
		func(ctx context.Context) (map[string]bool, error) {
			rows, err := s.archiveSnapshot(ctx)
			archived := make(map[string]bool, len(rows))
			for id, row := range rows {
				archived[id] = row != nil
			}
			return archived, err
		},
		s.readNotedSpaces,
		s.logicalHistory().ReadLogicalIndex,
		s.guestOf,
	).WithOfflineViews(
		func(ctx context.Context) map[string]*assistantwire.SessionView {
			views, _, _, _ := s.seedBookSessionViews(ctx, v)
			return views
		},
		func() map[string]assistantwire.SessionView {
			s.fleet.rep.mu.RLock()
			defer s.fleet.rep.mu.RUnlock()
			return s.fleet.rep.sessions
		},
		func(missing []string) map[[2]string]time.Time {
			seen := make(map[[2]string]time.Time)
			s.fleet.mu.Lock()
			defer s.fleet.mu.Unlock()
			for k, at := range s.fleet.seen {
				if slices.Contains(missing, k[1]) {
					seen[k] = at
				}
			}
			return seen
		},
		func(missing []string) map[string]time.Time {
			feedAt := make(map[string]time.Time, len(missing))
			s.tasks.mu.Lock()
			defer s.tasks.mu.Unlock()
			for _, id := range missing {
				for _, it := range s.tasks.feed[id] {
					if it.At.After(feedAt[id]) {
						feedAt[id] = it.At
					}
				}
			}
			return feedAt
		},
		convtags.RowTags,
	).WithOfflineMetadata(
		s.titleOf, s.titleMachine, s.physicalAliases, models.FillRequestedModel, models.ReconcileFoldedEffort,
	).WithOfflineDedupe(func(rows []proto.Session) []proto.Session { return s.dedupeAssistantConversations(v, rows) })
	return sidebar.PreserveOffline(ctx, machineFilter, v.MachineID, v.Main, v.BackgroundSupervisor, v.normalizedPins(), existing, host)
}

func (s *Service) profileRoutes() {
	s.handle("GET /api/v1/assistant", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("view") == "main-runtime" {
			apierr.WriteJSON(w, s.mainExecution(r.Context()))
			return
		}
		archived := r.URL.Query().Get("archived")
		space := r.URL.Query().Get("space")
		if !s.trackKnown(r.Context(), space) {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("space %q: not a registered space", space))
			return
		}
		cfg, membership, ok := s.settingsAndMembership(r.Context())
		caps := convpins.Capabilities(r, space == "" && settings.Conditional(s.store()))
		if ok && caps.ConversationPinsSupported && !cfg.PinnedDirectionsMigrated {
			// Re-read the pair after the conditional edit. A concurrent writer may also have changed groups.
			_, err := s.updateSettingsSaveChecked(r.Context(), func(*Settings) error { return nil }, profileEditOptions{changed: new(bool)})
			if err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, convpins.ErrUnavailable)
				return
			}
			cfg, membership, ok = s.settingsAndMembership(r.Context())
		}
		if !ok {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		isExt := r.Header.Get(RoleHeader) == roleExtension
		topicsFilter := strings.TrimSpace(r.URL.Query().Get("topics"))
		if topicsFilter != "" {
			if isExt {
				apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
				return
			}
			if topicsFilter != conversationTopicsFilterNeedsAction {
				writeConversationTopicError(w, errors.New("invalid conversation topics filter"))
				return
			}
		}
		ctx := withCachedDevices(r.Context())
		if !fullRole(r) || r.Header.Get(assistantwire.ExtensionHeader) != "" || space != "" {
			cfg.PinnedConversations = nil
		} else {
			pins, err := convpins.Project(ctx, s.store(), cfg.normalizedPins(), s.sameMachine)
			if err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, convpins.ErrUnavailable)
				return
			}
			cfg.PinnedConversations = pins
		}
		out, topicsAvailable, topicsErr := s.viewWithSettingsAndTopics(ctx, s.effective(ctx, cfg), archived == "1" || archived == "true", !isExt, space)
		if fullRole(r) && !isExt && r.Header.Get(assistantwire.ExtensionHeader) == "" && space == "" && out.MainBackgroundToNotifications {
			out.BackgroundSeen = s.notifyLog().BackgroundSeen(ctx)
		}
		out.ConversationPinCapabilities = caps
		if !isExt && fullRole(r) && space == SpaceHealth && featurechanneladapt.FromSettings(out.Channel(), out.Settings.UILabs, out.Record, featurechannel.ModuleHealth()).On(featurechannel.FeatureHealthMainChat()) {
			out.Conversations, out.MainSessionID = s.healthTell().ProjectMainChat(ctx, out.Conversations, s.Session)
		}
		membership.Apply(out.Conversations, out.Manager, s.sameMachine)
		if topicsFilter != "" {
			if !topicsAvailable || topicsErr != nil {
				writeConversationTopicError(w, errConversationTopicsUnavailable)
				return
			}
			out.Conversations = filterConversationsByTopics(out.Conversations, topicsFilter)
		}
		if tag := strings.TrimSpace(r.URL.Query().Get("tag")); tag != "" {
			out.Conversations = slices.DeleteFunc(out.Conversations, func(c proto.Session) bool { return !convtags.HasTag(c, tag) })
		}
		if isExt {
			out.StartDefaults = nil // read with its own scope (GET /api/v1/assistant/start-defaults), not assistant.ask
			out.AutoFreshSegment = nil
			out.Conversations = s.extensionViewConversations(r.Context(), out.Conversations)
		}
		settings.WriteProfile(w, r, out, isExt)
	})
	s.handle("PUT /api/v1/assistant", s.putSettings)
	s.handle(assistantwire.RoutePatchAssistantSettings, s.putSettings)
	admissionapi.RegisterRoutes(s.handle, admissionAPIHost{s})
	settings.CopyRoutes(s.handle, settingsHost{s, s})
	settings.ModelLedBundleRoutes(s.handle)
	s.autonomyRoutes()
	s.approvalExplanationRoute()
	// warm: the app opened the chat tab; get a process ready so the first message skips claude's startup, and say what
	// the main conversation still needs.
	s.handle("POST /api/v1/assistant/warm", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Launcher string `json:"launcher"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		go s.warm(in.Launcher)
		// What the main conversation still needs, for the first screen's card (docs/assistant/onboarding.md 5.1); no probe, and
		// bounded so that opening the tab stays quick.
		out := map[string]any{"ok": true}
		if rd := s.readinessQuick(r.Context(), readinessWaitWarm); rd != nil {
			out["readiness"] = rd
		}
		apierr.WriteJSON(w, out)
	})
	s.memoryDreamRoutes()
	s.handle("GET /api/v1/assistant/memory", func(w http.ResponseWriter, r *http.Request) {
		var res json.RawMessage
		op := map[string]any{"op": "list", "space": r.URL.Query().Get("space")}
		if r.URL.Query().Get("view") == "cards" {
			op["cards"] = true
		}
		if err := s.memory(r.Context(), op, &res); err != nil {
			apierr.Call(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(res)
	})
	provenance.Serve(provenance.NewHost(s, s, s.memory, func(ctx context.Context, machine, space string) (string, string, error) {
		return provenance.ResolveMemoryTarget(ctx, s, machine, s.settings(ctx).MachineID, space, s.trackKnown, s.spaceCwd, errNoAssistantMachine, errMemoryMachineOffline, badRequest)
	}, s.skillImport().RestoreArchive, s.rulebooks().RestoreSnapshot, func(ctx context.Context) {
		provenance.ResyncFleetSkills(ctx, s.ext, s.logicalHistory().PhysicalDevices(), s.DeviceList(ctx))
	}))
}

// warm gets a process ready (node assistant.warm) for the launcher on the assistant's machine; "" is what the main
// conversation's next message runs on: its pick (model_pick.go) on the main conversation's machine, else the one new
// conversations start with.
func (s *Service) warm(launcher string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	machine := cfg.MachineID
	pick, picked := models.ModelPick{}, false
	switch {
	case launcher != "":
	case cfg.Main != "":
		// Kept under the main conversation's machine, where its next message runs: that one is warmed then.
		if pick, picked = s.models().ModelPickOf(ctx, cfg.mainRouteMachine(), cfg.Main); picked {
			machine = cfg.mainRouteMachine()
		}
	default: // after /clear: the next main conversation starts on the assistant's machine with the carried pick
		if h := s.loadHandoff(ctx); h.Pick != nil {
			pick, picked = *h.Pick, true
		}
	}
	if proto.IsExternalLauncher(launcher) || picked && proto.IsExternalLauncher(pick.Launcher) {
		return // no real session exists for a prewarm's external scope
	}
	if launcher == "" && !picked {
		launcher = s.mainLauncherNow(ctx)
	}
	if _, ok := s.device(ctx, machine); !ok {
		return
	}
	cwd, err := s.prepare(ctx, machine)
	if err != nil {
		return
	}
	params := map[string]any{"cwd": cwd, "launcher": launcher, "is_main": true}
	if picked {
		err = s.models().ApplyPickFor(ctx, models.PurposeMain, params, pick)
	} else {
		err = s.models().ApplyModel(ctx, models.PurposeMain, params)
	}
	if err != nil {
		s.logf("warm model: %v", err)
		return
	}
	// The spare is adopted only by a new conversation in the same profile (node/assistant_spare.go), and a new one is
	// started in the main chat's, on a carried pick too (startMain, startOn).
	profiled := s.models().WithNewConversationProfile(ctx, machine, params)
	ctx = context.WithValue(ctx, supervisionStartup{}, supervisionrole.RoleMain())
	err = startops.Dispatch(ctx, params, profiled, func() error {
		return s.call(ctx, machine, DeviceAssistantWarm, params, nil)
	})
	if err != nil {
		s.logf("warm assistant: %v", err)
	}
}

// memory runs one memory operation (node/memory.go) on the assistant's machine (or an explicit machine_id).
func (s *Service) memory(ctx context.Context, op map[string]any, out any) error {
	return provenance.RunMemoryOp(ctx, s, op, out, s.settings(ctx).MachineID, s.trackKnown, s.spaceCwd, errNoAssistantMachine, errMemoryMachineOffline, badRequest)
}

// assistantDefaultLauncher returns the main chat's effective default launcher without mutating s.prefs' cache.
func (s *Service) assistantDefaultLauncher(ctx context.Context) string {
	var v Settings
	if cached := s.prefs.profile.Fresh(s.store() == nil); cached != nil {
		return s.effective(ctx, cached.Value()).Launcher
	}
	if st := s.store(); st != nil {
		_, _ = st.Setting(ctx, settingsKey, &v)
	}
	return s.effective(ctx, v).Launcher
}
