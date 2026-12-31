package visiblewrite

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

var fallbackVisibleTextFields = []string{
	"text",
	"body",
	"message",
	"content",
	"summary",
	"title",
	"subject",
	"markdown",
	"html",
	"xml",
	"note",
}

// FallbackVisibleTextFields returns a defensive copy of the default argument field names scanned
// when a write tool fails closed to AudienceHumanExternal or omits explicit visible_text_fields.
func FallbackVisibleTextFields() []string {
	return slices.Clone(fallbackVisibleTextFields)
}

var builtinPolicies = buildBuiltinPolicies()

func buildBuiltinPolicies() map[string]ToolPolicy {
	m := make(map[string]ToolPolicy, 300)
	add := func(p ToolPolicy) {
		if _, dup := m[p.toolName]; dup {
			panic("visiblewrite: duplicate built-in tool policy: " + p.toolName)
		}
		m[p.toolName] = p
	}
	addAll := func(audience Audience, names ...string) {
		for _, name := range names {
			add(NewToolPolicy(name, audience))
		}
	}

	// --- Built-in prompts.ToolNames(): AudienceHumanExternal (10) ---
	add(NewToolPolicy("agent_communication", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"text"})))
	add(NewToolPolicy("bot_group_reply", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"text"})))
	add(NewToolPolicy("channel_reply", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"text"})))
	add(NewToolPolicy("github_comment", AudienceHumanExternal,
		WithFormat(FormatMarkdown), WithVisibleTextFields([]string{"body"}), WithDefaultAutolinks([]string{"#"})))
	add(NewToolPolicy("github_review", AudienceHumanExternal,
		WithFormat(FormatMarkdown), WithVisibleTextFields([]string{"body"}), WithDefaultAutolinks([]string{"#"})))
	add(NewToolPolicy("inbox_draft", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"text", "changes[].value"})))
	add(NewToolPolicy("inbox_suggest", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"text", "changes[].value"})))
	add(NewToolPolicy("mail_send", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"subject", "text", "html"})))
	add(NewToolPolicy("message_send", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"text"})))
	add(NewToolPolicy("propose_external_actions", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"items[].text"})))

	// --- Built-in prompts.ToolNames(): AudienceReadOnly ---
	addAll(AudienceReadOnly,
		// agents
		"a2a_get", "a2a_read", "a2a_sessions",
		"agent_autoname_receipt", "agent_read", "agents_list", "machines_list", "task_start_screen",
		// assistant
		"conversation_read", "conversations_list", "expand_event", "extension_discover",
		"direction_get", "external_sources_read", "model_profile_get", "model_profiles_list", "outbound_doc_prepare", "owner_messages",
		"repositories_list", "repository_get", "view_get",
		// browser, cloud, computer, dispatch, entries, fold
		"browser_fetch_download", "browser_look",
		"cloud_hosts",
		"computer_state", "home_terminal_read", "bgjob_status",
		"dispatch_read",
		"decisions_query", "rulebook_read",
		"persona_tools_search",
		// github, imessage, inbox, iphone
		"github_checks", "github_diff", "github_read", "github_search",
		"imessage_chats", "imessage_inbox_things", "imessage_read", "imessage_search",
		"inbox_folders", "inbox_get", "inbox_list",
		"iphone_look", "iphone_status",
		// kb, larkcli, mail, meeting, messaging, orca
		"kb_agent_read", "kb_agent_search", "kb_folder_read", "kb_folder_search",
		"kb_get", "kb_graph", "kb_history_status", "kb_list", "kb_search",
		"larkcli_chats", "larkcli_messages", "larkcli_search",
		"mail_accounts", "mail_mailboxes", "mail_read", "mail_search",
		"meeting_artifacts", "meeting_earlier", "meeting_lines", "meeting_read_doc",
		"meeting_bookings", "meeting_upcoming",
		"lark_image",
		"orca_bot_list", "orca_bot_read",
		// personal-todos, health device reads, phone, places, resource, schedule, space, subscriptions
		"personal_todo_list",
		"health_devices_query", "health_tell_list", "health_workout_receipt",
		"phone_write_queue_list",
		"list_places",
		"resource_get", "resource_status",
		"list_followups",
		"space_local_review",
		"connector_inbox_things", "subscription_dry_run", "subscription_get",
		"subscription_list", "subscription_sources",
		// task-workspace, task, todo, voice
		"workspace_decision_groups", "workspace_hierarchy_get", "workspace_merge_train",
		"workspace_okr_get", "workspace_progress_read", "workspace_sorting_items", "workspace_task_trace",
		"workspace_write_conflicts",
		"task_get", "task_list",
		"todo_decisions", "todo_get", "todo_list", "todo_repositories_get",
		"list_agents", "search_knowledge",
		"voice_get_status", "voice_kb_get", "voice_schedule_list", "voice_todo_list",
	)

	// --- Built-in prompts.ToolNames(): AudienceMachineOrAdmin ---
	addAll(AudienceMachineOrAdmin,
		// agents
		"a2a_cancel", "a2a_report", "a2a_send",
		"agent_archive", "agent_autoname", "agent_interrupt", "agent_modes",
		"agent_send", "agent_send_advanced", "agent_start", "agent_supervise",
		"agent_switch", "agent_transfer", "agent_unarchive", "agents_switch",
		"machine_redeploy", "task_dispatch", "task_plan", "task_plan_withdraw",
		"task_retry", "task_review", "task_scope", "task_spawn", "task_start_keys",
		// assistant
		// The Code Mode orchestrator submits operations; each target retains its own audience and approval policy.
		"code_exec", "conversations_switch", "external_sources_write", "launcher_import", "model_probe",
		"model_profile_capture", "model_profile_clear", "model_profile_deactivate",
		"model_profile_rollback", "model_profile_switch", "owner_action_prepare",
		"persona_settings", "secret_run", "supervision_finish", "watch_source",
		// browser, cloud, computer, dispatch, files, fold, inbox, iphone, kb, leader, mail, orca, phone, repositories
		"browser_run", "cloud_host_action", "computer_run",
		"dispatch_start", "file_transfer", "persona_tool_call",
		"inbox_replay", "iphone_do",
		"kb_history_plan", "kb_history_resume", "kb_history_stop",
		"leader_task_plan", "leader_task_review",
		"mail_save_attachment", "orca_bot_send", "phone_write_queue_cancel",
		// meetings: the meeting bot booked into or taken out of the owner's meetings; no prose of the model's is shown
		"meeting_book", "meeting_cancel",
		"repository_add",
		// resource, schedule, skills, subscriptions, supervisor
		"resource_acquire", "resource_cancel", "resource_lane",
		"resource_lane_control", "resource_release", "resource_renew",
		"cancel_followup", "delete_routine", "schedule_followup",
		"schedule_routine", "schedule_run_quiet", "schedule_state_set",
		"skill_import",
		"subscription_run", "subscription_save",
		"report_to_supervisor", "wait_until",
		// task-workspace, task, todo, voice
		"workspace_attention_prefs", "workspace_fork", "workspace_profiles", "workspace_progress",
		"workspace_progress_done", "workspace_progress_write",
		"workspace_sorting_apply", "workspace_sorting_done",
		"task_external_run", "task_gates", "task_links",
		"todo_bind_thread", "todo_evidence_add", "todo_external_run",
		"todo_repositories_set", "todo_repository_links_add",
		"todo_repository_links_set", "todo_workspace",
		"ask_persona", "delegate_task", "meeting_delegate_task",
		"remain_silent", "send_to_agent",
		"voice_answer_card", "voice_stop_target",
	)

	// --- Built-in prompts.ToolNames(): AudienceOwnerInternal ---
	addAll(AudienceOwnerInternal,
		// agents
		"ask_escalate", "direction_name", "interaction_answer", "leader_progress", "task_decided",
		// assistant
		"ask_user", "ask_user_withdraw",
		"conversation_archive", "conversation_new", "conversation_rename",
		"conversation_send", "conversation_tags_set", "conversation_unarchive",
		"inbox_reconcile", "message_react", "notify_user", "page", "urgent_call", "view_show", "view_update",
		// entries, health, inbox, kb, mail, meeting, personal-todos, places, space
		"decision_record",
		"health_intake", "health_strength",
		"health_tell_receive", "health_workout_report",
		"inbox_move", "inbox_post",
		"kb_update", "memory_remember", "kb_relations",
		"mail_move",
		"meeting_highlights_set", "meeting_photo_note", "meeting_topics_set",
		"personal_todo_complete", "personal_todo_create", "personal_todo_delegate", "personal_todo_update",
		"save_place",
		"space_state_update",
		// task-workspace, task, todo, voice
		"workspace_decisions_batch", "workspace_directions", "workspace_hierarchy_set",
		"workspace_merge",
		"workspace_reorganize", "workspace_retitle", "workspace_split",
		"task_complete", "task_create", "task_decisions", "task_delete", "task_reopen", "task_update",
		"concern_report", "todo_complete", "todo_create", "todo_decision_add",
		"bgjob_register", "bgjob_update", "bgjob_ack", "todo_delete", "todo_merge", "todo_reopen", "todo_split", "todo_update", "todo_visual",
		"avatar_expression", "avatar_motion", "change_look",
	)

	// --- Built-in phone tools (phoneConfirmedTools + phone_notify + foreground tools) ---
	add(NewToolPolicy("phone_messages_compose", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"body"})))
	addAll(AudienceOwnerInternal,
		"phone_calendar_create_event",
		"phone_calendar_update_event",
		"phone_calendar_delete_event",
		"phone_reminders_create",
		"phone_reminders_complete",
		"phone_reminders_update",
		"phone_reminders_delete",
		"phone_health_write_sample",
		"phone_alarm_create",
		"phone_timer_start",
		"phone_alarm_cancel",
		"phone_call_start",
		"phone_contacts_create",
		"phone_contacts_update",
		"phone_photos_favorite",
		"phone_photos_album_create",
		"phone_photos_album_add",
		"phone_photos_album_remove",
		"phone_photos_delete",
		"phone_photos_review_create",
		"phone_notify",
		"phone_clipboard_set",
	)
	addAll(AudienceMachineOrAdmin,
		"phone_shortcuts_register",
		"phone_home_control",
		"phone_home_run_scene",
		"phone_health_request_access",
	)
	addAll(AudienceReadOnly,
		"phone_clipboard_get",
	)

	// --- Built-in larkcli write routes (used by PR 4 CLI write-gate integration) ---
	add(NewToolPolicy("larkcli:docs.create", AudienceHumanExternal,
		WithFormat(FormatMarkdown), WithVisibleTextFields([]string{"title", "markdown", "content"})))
	add(NewToolPolicy("larkcli:docs.update", AudienceHumanExternal,
		WithFormat(FormatMarkdown), WithVisibleTextFields([]string{"markdown", "content", "title"})))
	add(NewToolPolicy("larkcli:docs.block_replace", AudienceHumanExternal,
		WithFormat(FormatXMLFragment), WithVisibleTextFields([]string{"xml", "content", "blocks[].xml", "operations[].xml", "operations[].content"})))
	add(NewToolPolicy("larkcli:sheets.write", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"values", "rows[].values", "cells[].value", "text", "content"})))
	add(NewToolPolicy("larkcli:bitable.write", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"fields.text", "fields.content", "fields.summary", "text", "content", "summary"})))
	add(NewToolPolicy("larkcli:im.send", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"text", "content"})))
	add(NewToolPolicy("larkcli:im.reply", AudienceHumanExternal,
		WithFormat(FormatPlain), WithVisibleTextFields([]string{"text", "content"})))

	return m
}

// LookupBuiltin returns the exact built-in ToolPolicy registered for toolName, if any.
func LookupBuiltin(toolName string) (ToolPolicy, bool) {
	p, ok := builtinPolicies[strings.TrimSpace(toolName)]
	if !ok {
		return ToolPolicy{}, false
	}
	return p.clone(), true
}

// ResolvePolicy resolves the effective ToolPolicy for toolName:
//  1. Built-in exact policy always wins for built-in names (never downgraded by a manifest).
//  2. Otherwise a valid manifestPolicy applies (except a write tool cannot be downgraded to read_only).
//  3. Otherwise fail-closed: isWrite == true defaults to AudienceHumanExternal scanning
//     FallbackVisibleTextFields(); isWrite == false defaults to AudienceReadOnly.
func ResolvePolicy(toolName string, manifestPolicy *connectorwire.VisibleWritePolicy, isWrite bool) ToolPolicy {
	name := strings.TrimSpace(toolName)
	if builtin, ok := LookupBuiltin(name); ok {
		return builtin
	}
	if manifestPolicy != nil {
		if aud, ok := ParseAudience(manifestPolicy.Audience); ok && (!isWrite || aud != AudienceReadOnly) {
			format := FormatPlain
			if parsedFmt, ok := ParseContentFormat(manifestPolicy.Format); ok {
				format = parsedFmt
			}
			fields := cleanUniqueStrings(manifestPolicy.VisibleTextFields)
			if aud == AudienceHumanExternal && len(fields) == 0 {
				fields = fallbackVisibleTextFields
			}
			return NewToolPolicy(name, aud, WithFormat(format), WithVisibleTextFields(fields))
		}
	}
	if isWrite {
		return NewToolPolicy(name, AudienceHumanExternal,
			WithFormat(FormatPlain), WithVisibleTextFields(fallbackVisibleTextFields))
	}
	return NewToolPolicy(name, AudienceReadOnly)
}
