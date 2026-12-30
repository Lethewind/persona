package ledgertest

import (
	"time"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// SourceRules stands in for the extension manager: lark-cli is the one source with Inbox rules. Its connector
// (modules/lark/connector/larkcli) is a module, which the core's tests cannot import, so these are its rules on the
// same formats.
func SourceRules(source string) (connectorwire.InboxSourceRules, bool) {
	return larkRules{}, source == "larkcli"
}

type larkRules struct{}

func (larkRules) InboxConversationKey(chatID, topicID string) string {
	return formats.ConversationKey(chatID, topicID)
}
func (larkRules) InboxMessageTarget(thread string) (string, bool) {
	chat, ok := formats.ChatIDFromThread(thread)
	if !ok || !formats.ValidChatID(chat) {
		return "", false
	}
	return chat, true
}
func (larkRules) InboxHandoffText(context string) string {
	return prompts.RenderLarkBotHandoff(context)
}
func (larkRules) InboxRequiresChosenSender() bool { return true }
func (larkRules) InboxToolVisibilityArgs() bool   { return true }
func (larkRules) InboxTriageRules() bool          { return true }
func (larkRules) InboxLatestText(kind, preview, _, _ string) string {
	if kind == "dm" {
		return preview
	}
	return ""
}
func (larkRules) InboxCurrentMessages(context string, at time.Time) []string {
	return formats.CurrentMessages(context, at)
}
func (larkRules) InboxCurrentContext(context string) string { return formats.CurrentContext(context) }
