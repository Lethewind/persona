package extension

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Defined in the contract package extwire (docs/server/architecture.md "Contract packages"); the old names stay.
const (
	ScopeActivityReadPrefix       = "activity.read:"
	ScopeActivityOwnerActivity    = ScopeActivityReadPrefix + "owner_activity"
	ScopeActivityOwnerWords       = ScopeActivityReadPrefix + "owner_words"
	ScopeActivityAgentConclusions = ScopeActivityReadPrefix + "agent_conclusions"
	ScopeActivityOwnerAgentWords  = ScopeActivityReadPrefix + "owner_agent_words"
	ScopeActivityChatDays         = ScopeActivityReadPrefix + "chat_days"
	ScopeActivityProjectActivity  = ScopeActivityReadPrefix + "project_activity"
	ScopeActivityMeetingMinutes   = ScopeActivityReadPrefix + "meeting_minutes"

	ScopeAgentsControl           = extwire.ScopeAgentsControl
	ScopeAgentsArchiveIdle       = extwire.ScopeAgentsArchiveIdle
	ScopeAgentsPermissionMode    = extwire.ScopeAgentsPermissionMode
	ScopeAgentsRead              = extwire.ScopeAgentsRead
	ScopeAssistantAsk            = extwire.ScopeAssistantAsk
	ScopeSpaces                  = extwire.ScopeSpaces
	ScopeCallPrefix              = extwire.ScopeCallPrefix
	ScopeDeviceRelayPrefix       = extwire.ScopeDeviceRelayPrefix
	ScopeInboxRead               = extwire.ScopeInboxRead
	ScopeInboxWrite              = extwire.ScopeInboxWrite
	ScopeKBImportStatus          = extwire.ScopeKBImportStatus
	ScopeKBRead                  = extwire.ScopeKBRead
	ScopeKBWrite                 = extwire.ScopeKBWrite
	ScopeKBPutSpeakerTurns       = extwire.ScopeKBPutSpeakerTurns
	ScopeKBReadRecordingAudio    = extwire.ScopeKBReadRecordingAudio
	ScopeKBAckRecordingAudio     = extwire.ScopeKBAckRecordingAudio
	ScopeKBRegenerateRecap       = extwire.ScopeKBRegenerateRecap
	ScopeSentRead                = extwire.ScopeSentRead
	ScopeMachinesRead            = extwire.ScopeMachinesRead
	ScopeMachineUsageRead        = "machines.usage.read"
	ScopeReviewRun               = "review.run"
	ScopeSpeechProvide           = "speech.provide"
	ScopeMachinesPair            = extwire.ScopeMachinesPair
	ScopeLaunchersRead           = extwire.ScopeLaunchersRead
	ScopeModelsCatalogRead       = extwire.ScopeModelsCatalogRead
	ScopeMachinesExec            = extwire.ScopeMachinesExec
	ScopeBrowserRun              = extwire.ScopeBrowserRun
	ScopeNotify                  = extwire.ScopeNotify
	ScopePushGrading             = extwire.ScopePushGrading
	ScopeTodosRead               = extwire.ScopeTodosRead
	ScopeTodosWrite              = extwire.ScopeTodosWrite
	ScopeTasksPlan               = extwire.ScopeTasksPlan
	ScopeTasksSchedule           = extwire.ScopeTasksSchedule
	ScopeDecisionsRaise          = extwire.ScopeDecisionsRaise
	ScopeBotsFeishuIdentity      = extwire.ScopeBotsFeishuIdentity
	ScopeBotsFeishuHandoff       = extwire.ScopeBotsFeishuHandoff
	ScopeLeadersRead             = extwire.ScopeLeadersRead
	ScopeLeadersWrite            = extwire.ScopeLeadersWrite
	ScopeAssistantDispatchPolicy = extwire.ScopeAssistantDispatchPolicy
	ScopeAssistantStartDefaults  = extwire.ScopeAssistantStartDefaults
	ScopeDispatchGuard           = extwire.ScopeDispatchGuard
	ScopeModels                  = extwire.ScopeModels
	ScopeAssistantRead           = extwire.ScopeAssistantRead
	ScopeAssistantMemoryRead     = extwire.ScopeAssistantMemoryRead
	ScopeAssistantEntriesRead    = extwire.ScopeAssistantEntriesRead
	ScopeAssistantEntriesWrite   = extwire.ScopeAssistantEntriesWrite
	ScopeTranscription           = extwire.ScopeTranscription
	ScopeMarketRefreshOwn        = extwire.ScopeMarketRefreshOwn
	ScopeAssistantEvents         = extwire.ScopeAssistantEvents
	ScopeLarkMessagesRead        = extwire.ScopeLarkMessagesRead
	ScopeHealthArchiveRead       = extwire.ScopeHealthArchiveRead
	ScopeAgentsAttention         = extwire.ScopeAgentsAttention
	ScopeConversationsQuietWrite = extwire.ScopeConversationsQuietWrite
	ScopeStyleRead               = extwire.ScopeStyleRead
	ScopeStyleWrite              = extwire.ScopeStyleWrite
	ScopeAppointmentsRead        = extwire.ScopeAppointmentsRead
	ScopeAppointmentsManage      = extwire.ScopeAppointmentsManage
	ScopeAppointmentsCall        = extwire.ScopeAppointmentsCall
)

// HubScopes are the scopes, in the order the install screen lists them.
var HubScopes = []string{ScopeKBRead, ScopeKBWrite, ScopeKBPutSpeakerTurns, ScopeKBReadRecordingAudio, ScopeKBAckRecordingAudio, ScopeKBRegenerateRecap, ScopeKBImportStatus, ScopeSentRead, ScopeInboxRead, ScopeInboxWrite, ScopeAgentsRead, ScopeAgentsAttention, ScopeAgentsControl,
	ScopeAgentsArchiveIdle, ScopeAgentsPermissionMode, ScopeMachinesRead, ScopeMachinesPair, ScopeMachinesExec, ScopeLaunchersRead, ScopeModelsCatalogRead, ScopeBrowserRun, ScopeNotify, ScopePushGrading, ScopeAssistantAsk, ScopeSpaces, ScopeAssistantRead, ScopeAssistantMemoryRead, ScopeAssistantEntriesRead, ScopeAssistantEntriesWrite,
	ScopeStyleRead, ScopeStyleWrite, ScopeAppointmentsRead, ScopeAppointmentsManage, ScopeAppointmentsCall, ScopeTodosRead, ScopeTodosWrite, ScopeTasksPlan, ScopeTasksSchedule, ScopeDecisionsRaise, ScopeBotsFeishuIdentity, ScopeBotsFeishuHandoff, ScopeLeadersRead, ScopeLeadersWrite, ScopeAssistantDispatchPolicy, ScopeAssistantStartDefaults, ScopeDispatchGuard, ScopeModels,
	ScopeTranscription, ScopeMarketRefreshOwn, ScopeAssistantEvents, ScopeConversationsQuietWrite, ScopeLarkMessagesRead, ScopeHealthArchiveRead,
	ScopeMachineUsageRead, ScopeReviewRun, ScopeSpeechProvide, ScopeActivityOwnerActivity, ScopeActivityOwnerWords, ScopeActivityAgentConclusions, ScopeActivityOwnerAgentWords, ScopeActivityChatDays, ScopeActivityProjectActivity, ScopeActivityMeetingMinutes}

// InEveryScope says whether a token of every scope (an extension granted the hub's full token the old way, hub_api,
// that gets one of every scope instead) has scope s. Scopes whose authority must be agreed to by name are left out:
// agents.archive_idle (which archives and closes long-idle coding-agent sessions),
// agents.permission_mode, push.grading (which changes how pushes are graded),
// assistant.start_defaults (which can raise what task Agents spend), decisions.raise (which can
// interrupt the owner with a new decision), dispatch.guard (which changes which conversations may hand work out),
// machines.pair (which can issue one-time pairing links for new pending computers),
// launchers.read (which names the hub's model providers, even through a redacted view),
// models.catalog.read (which names model bindings and catalog metadata, even through a redacted view),
// machines.exec (which can execute owner-confirmed commands on paired computers),
// browser.run (which runs scripts in a paired computer's browser),
// tasks.plan (which submits open supervised task-plan proposals on existing to-dos for owner approval),
// tasks.schedule (which assigns target computers for pending tasks),
// device.relay:<channel> (which communicates with paired devices on a named channel),
// market.refresh_own (which spends the source marketplace's API quota),
// lark.messages.read (which receives newly synced Lark message metadata events), and
// bots.feishu.handoff (which makes the bot write in a group and can interrupt the owner), and
// health.archive.read (which reads the owner's Apple Health records), and
// assistant.entries.write (which writes managed rulebook rules the owner's conversations follow), and
// kb.put_speaker_turns / kb.read_recording_audio / kb.ack_recording_audio / kb.regenerate_recap (the recording enhancement RPCs), and
// conversations.quiet_write (which leaves quiet bookkeeping notes in non-private assistant conversations), and
// style.write (which proposes changes to the owner's tone cards for the owner to allow).
// bots.feishu.identity stays in every scope: it names the bot and holds no secret. agents.attention stays too: it is
// event-only (opens no route) and tells less than agents.read, which every scope has. style.read stays as well: through
// it a token of every scope reads only the tone card a place resolves to (style.resolve), less than assistant.read,
// which every scope has (the built-in voice program reads its card that way); style.current, which reads every card and
// binding, needs style.read granted by name.
func InEveryScope(s string) bool {
	if s == ScopeMachineUsageRead || s == ScopeReviewRun || s == ScopeSpeechProvide || s == ScopeAppointmentsRead || s == ScopeAppointmentsManage || s == ScopeAppointmentsCall || strings.HasPrefix(s, ScopeDeviceRelayPrefix) || strings.HasPrefix(s, ScopeActivityReadPrefix) {
		return false
	}
	return s != ScopeKBImportStatus && s != ScopeKBPutSpeakerTurns && s != ScopeKBReadRecordingAudio && s != ScopeKBAckRecordingAudio && s != ScopeKBRegenerateRecap && s != ScopeAgentsArchiveIdle && s != ScopeAgentsPermissionMode && s != ScopePushGrading && s != ScopeAssistantStartDefaults && s != ScopeDecisionsRaise && s != ScopeDispatchGuard && s != ScopeMachinesPair && s != ScopeMachinesExec && s != ScopeLaunchersRead && s != ScopeModelsCatalogRead && s != ScopeBrowserRun && s != ScopeMarketRefreshOwn && s != ScopeSpaces && s != ScopeTasksPlan && s != ScopeTasksSchedule && s != ScopeLarkMessagesRead && s != ScopeBotsFeishuHandoff && s != ScopeHealthArchiveRead && s != ScopeAssistantEntriesWrite && s != ScopeConversationsQuietWrite && s != ScopeStyleWrite
}

// EveryScope is the scopes of a token of every scope (InEveryScope), in HubScopes' order.
func EveryScope() []string {
	return slices.DeleteFunc(slices.Clone(HubScopes), func(s string) bool { return !InEveryScope(s) })
}

var scopeTitles = map[string]string{
	ScopeActivityOwnerActivity:    "scope_activity_owner_activity",
	ScopeActivityOwnerWords:       "scope_activity_owner_words",
	ScopeActivityAgentConclusions: "scope_activity_agent_conclusions",
	ScopeActivityOwnerAgentWords:  "scope_activity_owner_agent_words",
	ScopeActivityChatDays:         "scope_activity_chat_days",
	ScopeActivityProjectActivity:  "scope_activity_project_activity",
	ScopeActivityMeetingMinutes:   "scope_activity_meeting_minutes",

	ScopeKBRead:                  "scope_kb_read",
	ScopeKBImportStatus:          "scope_kb_import_status",
	ScopeKBWrite:                 "scope_kb_write",
	ScopeKBPutSpeakerTurns:       "scope_kb_put_speaker_turns",
	ScopeKBReadRecordingAudio:    "scope_kb_read_recording_audio",
	ScopeKBAckRecordingAudio:     "scope_kb_ack_recording_audio",
	ScopeKBRegenerateRecap:       "scope_kb_regenerate_recap",
	ScopeSentRead:                "scope_sent_read",
	ScopeInboxRead:               "scope_inbox_read",
	ScopeInboxWrite:              "scope_inbox_write",
	ScopeAgentsRead:              "scope_agents_read",
	ScopeAgentsAttention:         "scope_agents_attention",
	ScopeAgentsControl:           "scope_agents_control",
	ScopeAgentsArchiveIdle:       "scope_agents_archive_idle",
	ScopeAgentsPermissionMode:    "scope_agents_permission_mode",
	ScopeMachinesRead:            "scope_machines_read",
	ScopeMachineUsageRead:        "scope_machine_usage_read",
	ScopeReviewRun:               "scope_review_run",
	ScopeSpeechProvide:           "scope_speech_provide",
	ScopeMachinesPair:            "scope_machines_pair",
	ScopeLaunchersRead:           "scope_launchers_read",
	ScopeModelsCatalogRead:       "scope_models_catalog_read",
	ScopeMachinesExec:            "scope_machines_exec",
	ScopeBrowserRun:              "scope_browser_run",
	ScopeNotify:                  "scope_notify",
	ScopePushGrading:             "scope_push_grading",
	ScopeAssistantAsk:            "scope_assistant_ask",
	ScopeSpaces:                  "scope_spaces",
	ScopeTodosRead:               "scope_todos_read",
	ScopeTodosWrite:              "scope_todos_write",
	ScopeTasksPlan:               "scope_tasks_plan",
	ScopeTasksSchedule:           "scope_tasks_schedule",
	ScopeDecisionsRaise:          "scope_decisions_raise",
	ScopeBotsFeishuIdentity:      "scope_bots_feishu_identity",
	ScopeBotsFeishuHandoff:       "scope_bots_feishu_handoff",
	ScopeLeadersRead:             "scope_leaders_read",
	ScopeLeadersWrite:            "scope_leaders_write",
	ScopeAssistantDispatchPolicy: "scope_assistant_dispatch_policy",
	ScopeAssistantStartDefaults:  "scope_assistant_start_defaults",
	ScopeDispatchGuard:           "scope_dispatch_guard",
	ScopeModels:                  "scope_models",
	ScopeAssistantRead:           "scope_assistant_read",
	ScopeAssistantMemoryRead:     "scope_assistant_memory_read",
	ScopeAssistantEntriesRead:    "scope_assistant_entries_read",
	ScopeAssistantEntriesWrite:   "scope_assistant_entries_write",
	ScopeTranscription:           "scope_transcription",
	ScopeMarketRefreshOwn:        "scope_market_refresh_own",
	ScopeAssistantEvents:         "scope_assistant_events",
	ScopeConversationsQuietWrite: "scope_conversations_quiet_write",
	ScopeLarkMessagesRead:        "scope_lark_messages_read",
	ScopeHealthArchiveRead:       "scope_health_archive_read",
	ScopeStyleRead:               "scope_style_read",
	ScopeStyleWrite:              "scope_style_write",
	ScopeAppointmentsRead:        "scope_appointments_read",
	ScopeAppointmentsManage:      "scope_appointments_manage",
	ScopeAppointmentsCall:        "scope_appointments_call",
}

// ScopeTitle is how the install screen says scope s; ok false for what is not a scope.
func ScopeTitle(s string) (string, bool) { return ScopeTitleIn(i18n.Default, s) }

// ScopeTitleIn names a known scope in the requested language.
func ScopeTitleIn(l i18n.Lang, s string) (string, bool) {
	if id, ok := strings.CutPrefix(s, ScopeCallPrefix); ok {
		if !idPattern.MatchString(id) {
			return "", false
		}
		return permissionText(l, "scope_call", i18n.Args{"id": id}), true
	}
	if ch, ok := strings.CutPrefix(s, ScopeDeviceRelayPrefix); ok {
		if !idPattern.MatchString(ch) {
			return "", false
		}
		return permissionText(l, "scope_device_relay", i18n.Args{"channel": ch}), true
	}
	key, ok := scopeTitles[s]
	if !ok {
		return "", false
	}
	return permissionText(l, key), true
}

// hubLine is the line for scopes (all an extension asks for, or those an upgrade adds), in HubScopes' order.
func hubLine(l i18n.Lang, title string, scopes []string) PermissionLine {
	var what []string
	for _, known := range HubScopes {
		for _, s := range scopes {
			if s == known {
				t, _ := ScopeTitleIn(l, s)
				what = append(what, t)
			}
		}
	}
	for _, s := range scopes {
		if strings.HasPrefix(s, ScopeCallPrefix) || strings.HasPrefix(s, ScopeDeviceRelayPrefix) {
			t, _ := ScopeTitleIn(l, s)
			what = append(what, t)
		}
	}
	return PermissionLine{Key: "hub", Title: title, Detail: strings.Join(what, permissionText(l, "sentence_separator"))}
}
