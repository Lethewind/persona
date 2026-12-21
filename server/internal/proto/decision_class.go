package proto

import "strings"

// DecisionClass identifies which of the owner's six decision classes a trusted
// server-produced card belongs to (docs/assistant/assistant.md "Card ledger").
// Untrusted runtimes and nodes cannot declare it; node/runtimes_events.go and
// assistant/fleet_ix.go strip it from incoming runtime/node interactions.
type DecisionClass string

const (
	DecisionDirection    DecisionClass = "direction"    // 1: goals and direction
	DecisionOwnerKnows   DecisionClass = "owner_knows"  // 2: only the owner knows
	DecisionOutward      DecisionClass = "outward"      // 3: outward as the owner
	DecisionMoney        DecisionClass = "money"        // 4: money
	DecisionIrreversible DecisionClass = "irreversible" // 5: irreversible, never said
	DecisionInPerson     DecisionClass = "in_person"    // 6: only the owner in person
)

// CodeOwnerOnlyCard is the 403 an extension's token gets for an answer that would allow, approve or submit a card
// only the owner decides (#19438): a form or secret card, an owner action proposal, an extension page's own
// confirmation, a money, irreversible or in-person decision, or an approval the assistant may not give either. The
// body's reason says which (form_or_secret, owner_action, extension_page, decision_class, owner_approval); the card
// stays pending, and declining or dismissing it is still allowed.
const CodeOwnerOnlyCard = "owner_only_card"

// Valid reports whether c names one of the owner's six decision classes.
func (c DecisionClass) Valid() bool {
	switch c {
	case DecisionDirection, DecisionOwnerKnows, DecisionOutward, DecisionMoney, DecisionIrreversible, DecisionInPerson:
		return true
	default:
		return false
	}
}

// HigherDecisionClass returns the higher-precedence valid decision class between a and b,
// used when a single batch approval covers multiple owner actions.
func HigherDecisionClass(a, b DecisionClass) DecisionClass {
	if decisionClassRank(b) > decisionClassRank(a) {
		return b
	}
	if a.Valid() {
		return a
	}
	if b.Valid() {
		return b
	}
	return ""
}

func decisionClassRank(c DecisionClass) int {
	switch c {
	case DecisionDirection:
		return 1
	case DecisionOwnerKnows:
		return 2
	case DecisionOutward:
		return 3
	case DecisionMoney:
		return 4
	case DecisionIrreversible:
		return 5
	case DecisionInPerson:
		return 6
	default:
		return 0
	}
}

// SettingDecisionClass classifies a persona_settings write confirmation card by its canonical
// setting key, action, and whether the owner must fill fields on the phone (e.g. a password).
// An empty key returns "" so an untagged/unknown card remains visible as a ledger defect.
func SettingDecisionClass(key, action string, hasFields bool) DecisionClass {
	if hasFields {
		return DecisionInPerson
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	action = strings.TrimSpace(action)

	// 5: irreversible / data retention / stopping active capabilities.
	if rest, ok := strings.CutPrefix(key, "extension."); ok && strings.HasSuffix(rest, ".enabled") && len(rest) > len(".enabled") {
		return DecisionIrreversible
	}
	switch key {
	case "assistant.delivery_gate", "assistant.done_needs_delivery":
		return DecisionInPerson
	case "assistant.recording_audio_days",
		"assistant.recording_text_days",
		"assistant.recording_days",
		"assistant.minutes_days",
		"modules",
		"assistant.modules":
		return DecisionIrreversible
	case "mail.accounts":
		if action == "remove" {
			return DecisionIrreversible
		}
		return DecisionInPerson
	}

	// 3: outward identity, voice gate, and reply-relay behavior.
	switch key {
	case "assistant.outbound_identity",
		"assistant.outbound_voice_gate",
		"assistant.outbound_compose_mode",
		"assistant.outbound_doc_brief_mode",
		"assistant.chat_reply_relay",
		"assistant.chat_reply_relay_muted_chats":
		return DecisionOutward
	}

	// 4: model, launcher, and provider selection affecting paid spend.
	switch {
	case key == "assistant.launcher",
		key == "assistant.limit_fallbacks",
		key == "assistant.meeting_transcription_default",
		key == "execution.discovered_opt_in",
		strings.HasPrefix(key, "model_profiles."),
		strings.HasPrefix(key, "model_config."),
		strings.HasPrefix(key, "models."):
		return DecisionMoney
	}

	// 2: personal facts, triage rules, notification/distraction preferences, privacy boundaries, extension prefs.
	switch {
	case key == "assistant.notes",
		key == "inbox.rules",
		strings.HasPrefix(key, "inbox.rules."),
		key == "inbox.agent_rules",
		key == "notifications.low_distraction",
		key == "urgent_call.rules",
		key == "assistant.urgent_call_rules",
		key == "assistant.main_tasks_quiet",
		key == "assistant.approval_mirror_main",
		key == "appearance.ui_placements",
		key == "assistant.main_background_folded",
		key == "assistant.fold_routine_relay_replies",
		key == "assistant.main_background_to_notifications",
		key == "assistant.recent_task_chats",
		key == "assistant.briefing_waits",
		key == "assistant.interject_background",
		strings.HasPrefix(key, "assistant.todos_v2_"),
		strings.HasPrefix(key, "assistant.todos_v2."),
		key == "assistant.kb_topics",
		key == "assistant.meeting_attendance_default",
		key == "assistant.task_workspace_preference",
		key == "agents.hidden_dirs",
		key == "assistant.hidden_dirs",
		key == "agents.blocked_herdr_sessions",
		key == "assistant.blocked_herdr_sessions",
		key == "agents.blocked_claude_dirs",
		key == "agents.blocked_codex_dirs",
		strings.HasPrefix(key, "extension."):
		return DecisionOwnerKnows
	}

	// 1: goals, direction prompts, autonomy/trust rules, and supervision policy.
	return DecisionDirection
}

// ConnectorVerbDecisionClass classifies an external connector write verb (from connector.WriteVerb)
// into the matching owner decision class, or "" when the verb is empty or unrecognized.
func ConnectorVerbDecisionClass(verb string) DecisionClass {
	switch strings.ToLower(strings.TrimSpace(verb)) {
	case "send", "reply", "forward", "comment", "publish", "share", "invite", "react":
		return DecisionOutward
	case "buy", "purchase", "pay", "charge", "order", "subscribe":
		return DecisionMoney
	case "delete", "remove", "destroy", "erase", "purge", "trash", "archive", "move", "close", "cancel", "revoke", "reset", "drop", "wipe", "uninstall":
		return DecisionIrreversible
	default:
		return ""
	}
}
