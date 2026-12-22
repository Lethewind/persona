package outboundvoice

import "github.com/nwverse/persona/server/internal/proto"

// The sent-as-user row of an audited outward write (the assistant's auditedOutboundMessage): how it was let through
// and where it went, as the row first has them (docs/extensions/connectors.md "Sent as the user").

// KindCompositeOneShot is the approval kind of a write a composite one-shot decision allowed.
const KindCompositeOneShot = "composite_one_shot"

// AuditThrough is an audited outward write's let_through, its outcome pending until the send settles: a direct send's
// surface and chosen sender (kind user_direct); else the approval's kind, id and scenario, with a card's id, chosen
// sender and the draft the owner changed (editedFrom, already cut as the row's text is), or a composite one-shot's
// decision, to-do and chosen sender.
func AuditThrough(kind, id, surface, scenario, selectedSender, editedFrom, decision, todo string) map[string]string {
	if kind == "user_direct" {
		return map[string]string{"kind": kind, "surface": surface, "selected_sender": selectedSender, "outcome": "pending"}
	}
	through := map[string]string{"kind": kind, "authorization_id": id, "scenario": scenario, "outcome": "pending"}
	set := func(key, value string) {
		if value != "" {
			through[key] = value
		}
	}
	switch kind {
	case "standing_authorization":
		if IsGroupBotKey(proto.SenderKey(selectedSender)) {
			set("selected_sender", selectedSender)
		}
	case "card":
		through["interaction_id"] = id
		set("selected_sender", selectedSender)
		set("edited_from", editedFrom)
	case KindCompositeOneShot:
		set("decision_id", decision)
		set("todo_id", todo)
		set("selected_sender", selectedSender)
	}
	return through
}

// AuditTarget is where an audited outward write went: the chat and the identity it was sent as, the recipient when
// it is not the chat, the thread, the connector (source) when a sender was chosen, the message it replied to and
// whether in that message's thread.
func AuditTarget(source, chat, identity, recipient, thread, selectedSender, replyTo string, replyInThread bool) map[string]string {
	target := map[string]string{"chat": chat, "identity": identity}
	if recipient != "" && recipient != chat {
		target["recipient"] = recipient
	}
	if thread != "" {
		target["thread"] = thread
	}
	if selectedSender != "" {
		target["connector"] = source
	}
	if replyTo != "" {
		target["reply_to"] = replyTo
	}
	if replyInThread {
		target["reply_in_thread"] = "true"
	}
	return target
}
