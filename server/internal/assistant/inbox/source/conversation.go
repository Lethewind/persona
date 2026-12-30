package source

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/larkfamily"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
)

const kindBot = string(assistantwire.InboxItemKindBot)

// Conversation names a conversation outside, to look for its items: by the ids it is known under, by the contact it is
// with, and by its chats in the knowledge base.
type Conversation struct {
	family, contact string
	ids             map[string]bool
	chats           [][2]string // each one's id at its source, and its connector
}

func NewConversation(source, contact string, ids map[string]bool, chats [][2]string) Conversation {
	return Conversation{family: family(source), contact: contact, ids: ids, chats: chats}
}

// family is the messaging system a source belongs to: several sources may read one.
func family(source string) string {
	if larkfamily.IsSource(source) {
		return "lark"
	}
	return outboundvoice.ChannelFamily(source)
}

func (c Conversation) has(it *record.InboxItem, messageTarget func(source, thread string) (string, bool)) bool {
	var larkFeed, larkSender, mailAcct, mailFrom, connThread string
	var larkGroup bool
	var connTags []connector.Tag
	if it.Lark != nil {
		larkFeed, larkSender, larkGroup = it.Lark.FeedID, it.Lark.SenderID, it.Lark.IsGroup
	}
	if it.Mail != nil {
		mailAcct, mailFrom = it.Mail.AccountID, it.Mail.From.Email
	}
	if it.Connector != nil {
		connThread, connTags = it.Connector.Thread, it.Connector.Tags
	}
	return inboxreconcile.OwnerStyleItemMatchesConversation(
		it.Source, it.Kind, family(it.Source), c.family, c.contact, c.ids,
		it.Lark != nil, larkFeed, larkSender, larkGroup,
		it.Mail != nil, mailAcct, mailFrom,
		it.Connector != nil, connThread, connTags, c.chats,
		messageTarget, outboundvoice.LarkChatFeed, inboxcontext.UnambiguousConnectorSender,
	)
}

// HasBot reports whether an item of the conversation, or of its contact, is a bot's.
func (d *Desk) HasBot(c Conversation) (found bool) {
	d.aside(func(b *Pass) {
		bots := map[string]*record.InboxItem{}
		b.Kept(func(it *record.InboxItem) {
			if it.Kind == kindBot {
				bots[it.ID] = it
			}
		})
		found = inboxreconcile.HasMatchingBotItem(bots, c.family, c.contact, c.ids, func(it *record.InboxItem) (bool, bool, bool, string, bool, string, string) {
			var larkDirect bool
			var larkSender, connFamily, connSender string
			if it.Lark != nil && !it.Lark.IsGroup {
				larkDirect, larkSender = true, it.Lark.SenderID
			}
			if it.Connector != nil {
				connFamily, connSender = family(it.Source), inboxcontext.UnambiguousConnectorSender(it.Connector.Tags)
			}
			return true, c.has(it, d.MessageTarget), larkDirect, larkSender, it.Connector != nil, connFamily, connSender
		})
	})
	return found
}

// Related is what the items of a conversation, and those merged with them, are linked to.
type Related struct {
	todos    []string
	sessions []assistantwire.SessionRef
}

func (r Related) Todos() []string                      { return r.todos }
func (r Related) Sessions() []assistantwire.SessionRef { return r.sessions }

func (r *Related) note(machine, session string) {
	if session = strings.TrimSpace(session); session != "" {
		r.sessions = append(r.sessions, assistantwire.SessionRef{MachineID: strings.TrimSpace(machine), SessionID: session})
	}
}

// RelatedTo looks at the item id and at those of c (nil: none), with everything merged with one of them. excluded says
// that cfg leaves one of them out, or that one is a direct chat of a source direct names; else to is what they are linked
// to.
func (d *Desk) RelatedTo(id string, c *Conversation, cfg *assistantwire.InboxVisibilityConfig, direct func(source string) bool) (to Related, excluded bool) {
	var pick func(*record.InboxItem) bool
	if c != nil {
		pick = func(it *record.InboxItem) bool { return c.has(it, d.MessageTarget) }
	}
	excluded = d.book.AnyRelated(id, pick, cfg, func(it *record.InboxItem) bool {
		if direct(it.Source) && (it.Lark != nil && !it.Lark.IsGroup || it.Kind == kindDM || it.Kind == kindBot) {
			return true
		}
		if it.Agent != nil {
			if todo := strings.TrimSpace(it.Agent.TodoID); todo != "" {
				to.todos = append(to.todos, todo)
			}
			to.note(it.Agent.MachineID, it.Agent.SessionID)
		}
		if it.Handling != nil {
			to.note(it.Handling.MachineID, it.Handling.SessionID)
		}
		return false
	})
	return to, excluded
}

// OfChat says whether the item came from chat c of the knowledge base, which connector reads.
func (d *Directory) OfChat(it *record.InboxItem, c *kb.Chat, connector string) bool {
	if x := it.Connector; x != nil && x.Thread != "" && x.Thread == c.SourceID && it.Source == connector {
		return true
	}
	return d.KBChat(it) == c.ID
}

// RowsOfChat are the rows of chat c that the full list shows.
func (d *Desk) RowsOfChat(c *kb.Chat, connector string) []ledger.ListedRow {
	return d.book.ListedRows(func(it *record.InboxItem) bool { return d.OfChat(it, c, connector) })
}

// OwnWriting says whether the user wrote the item themselves, or Persona did. own are the addresses of the user's mail
// accounts.
func OwnWriting(it *record.InboxItem, owner string, own []string) bool {
	if it == nil {
		return true
	}
	if it.Source == PostSource && it.Kind != inboxcontext.DeploymentSkipKind {
		return true
	}
	if it.DoneBy == connector.DoneReplied || it.DoneBy == "replied" {
		return true
	}
	if it.RepliedOf != "" && it.Last != "" && it.RepliedOf == it.Last {
		return true
	}
	if it.Agent != nil && it.Agent.SentOf != "" && it.Last != "" && it.Agent.SentOf == it.Last {
		return true
	}
	if it.Connector != nil {
		for _, tag := range it.Connector.Tags {
			if strings.EqualFold(strings.TrimSpace(tag.Key), "self") && strings.EqualFold(strings.TrimSpace(tag.Value), "true") {
				return true
			}
		}
	}

	mailAccount := ""
	if it.Mail != nil {
		mailAccount = it.AccountName
	}
	matchesOwn := inboxcontext.MatchOwnerAuthor(owner, own, mailAccount)
	if matchesOwn(it.Sender) || it.Lark != nil && matchesOwn(it.Lark.SenderID) ||
		it.Mail != nil && (matchesOwn(it.Mail.From.Email) || matchesOwn(it.Mail.From.Name)) {
		return true
	}
	if it.Connector == nil {
		return false
	}
	// Prefer explicit event sender over object author tags (e.g., an MR's owner
	// when another reviewer or CI posts an event on that MR).
	hasExplicitSender := strings.TrimSpace(it.Sender) != ""
	for _, tag := range it.Connector.Tags {
		if strings.ToLower(strings.TrimSpace(tag.Key)) == "sender" && strings.TrimSpace(tag.Value) != "" {
			hasExplicitSender = true
			if matchesOwn(tag.Value) {
				return true
			}
		}
	}
	if !hasExplicitSender {
		for _, tag := range it.Connector.Tags {
			if strings.EqualFold(strings.TrimSpace(tag.Key), "author") && matchesOwn(tag.Value) {
				return true
			}
		}
	}
	return false
}
