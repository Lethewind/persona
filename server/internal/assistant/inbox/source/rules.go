package source

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// SourceRulesFunc returns a source's owned Inbox rules, or false when it has none.
type SourceRulesFunc func(source string) (connectorwire.InboxSourceRules, bool)

// ExtensionRules reads the rules from the extension manager, as ext gives it at each call (nil: no source has any).
func ExtensionRules(ext func() any) SourceRulesFunc {
	return func(source string) (connectorwire.InboxSourceRules, bool) {
		provider, ok := ext().(interface {
			InboxSourceRules(string) (connectorwire.InboxSourceRules, bool)
		})
		if !ok {
			return nil, false
		}
		return provider.InboxSourceRules(source)
	}
}

// SetRulesFunc replaces the rule lookup of a desk that nothing uses yet (tests, which have no extension manager).
func (d *Desk) SetRulesFunc(rules SourceRulesFunc) { d.rules = rules }

// Rules returns the source-owned Inbox rules registered for source, when present.
func (d *Desk) Rules(source string) (connectorwire.InboxSourceRules, bool) {
	if d.rules == nil {
		return nil, false
	}
	return d.rules(source)
}

// MessageTarget resolves a stored connector thread's verified reply target; false when its source has no rules or the
// thread names no conversation.
func (d *Desk) MessageTarget(source, thread string) (string, bool) {
	rules, ok := d.Rules(source)
	if !ok {
		return "", false
	}
	return rules.InboxMessageTarget(thread)
}

// RequiresChosenSender says whether an automatic reply must wait for the user to choose the source's sender.
func (d *Desk) RequiresChosenSender(source string) bool {
	rules, ok := d.Rules(source)
	return ok && rules.InboxRequiresChosenSender()
}

// LimitsToolArgs says whether the hub checks the chat and thread arguments of the source's read tools.
func (d *Desk) LimitsToolArgs(source string) bool {
	rules, ok := d.Rules(source)
	return ok && rules.InboxToolVisibilityArgs()
}

// PromiseRequestItems are the ids of the items that can hold the request p answers. The open request can have
// accumulated messages since the promise was seen, so the item now at that message counts as well as the one it began.
// It is false when p names a request and the source has no rules to find it by.
func (d *Desk) PromiseRequestItems(source string, p *connectorwire.OwnerPromise) (map[string]bool, bool) {
	if p.RequestID == "" {
		return nil, true
	}
	rules, ok := d.Rules(source)
	if !ok {
		return nil, false
	}
	thread, request := rules.InboxConversationKey(string(p.ChatID), string(p.TopicID)), string(p.RequestID)
	items := map[string]bool{ItemID(source, thread, request): true}
	for _, id := range d.AtMessage(source, thread, request) {
		items[id] = true
	}
	return items, true
}

// ReplayedListed are the trusted items of a chat that hold one of the source messages, as the lists show them and with
// their context. Each item's own source says which thread the chat is, whether or not that source can be read now.
func (d *Desk) ReplayedListed(chatID string, messages []string) []record.InboxItem {
	found := d.copies(func(it *record.InboxItem) bool {
		if !it.FromTrustedSource() || it.Connector == nil {
			return false
		}
		rules, ok := d.Rules(it.Source)
		return ok && slices.Contains(messages, inboxview.LarkReplayMessage(rules.InboxConversationKey(chatID, ""), it.Connector.Thread, it.Last))
	})
	out := make([]record.InboxItem, 0, len(found))
	for _, it := range found {
		listed := it.Listed()
		listed.Context = it.Context
		out = append(out, listed)
	}
	return out
}

// HandOverBotMentions gives send each bot mention among only (all when empty) that was not handed over yet, with the
// text its source writes for it and its operation id, until send says to stop. operation names an id from its seed.
func (d *Desk) HandOverBotMentions(only []string, operation func(seed string) string, send func(id, text, op string) bool) {
	for _, it := range d.BotMentions(only) {
		rules, ok := d.Rules(it.Source)
		if !ok {
			continue
		}
		// The seed is the stored hand-off's identity: changing it would hand an item over twice.
		op := operation("lark bot handoff\n" + it.ID + "\n" + it.Last)
		text := rules.InboxHandoffText(it.Context)
		if text == "" || inboxreconcile.HandoffByOp(it.Handoffs, op) != nil {
			continue
		}
		if !send(it.ID, text, op) {
			return
		}
	}
}
