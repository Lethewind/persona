package hubconn

// inbox.go is the package's port of the Inbox half of the built-in hub Remote
// (server/internal/modules/imessage/persona.go at the commit pinned in ../../port.json, S=7f4f1e1a3b): the
// newest conversations with contacts become ready-made Inbox things (codes masked, unread ones carry their last
// messages as triage context), kept in memory for connector.inbox.collect. The ids, cursor and text are the
// built-in's exactly, so handing the reader from the built-in to this package creates no duplicate Inbox item, chat
// or person.
//
// The built-in gated this on its local "Hand to Persona" atomic (Remote.ai, set by the manager's settings route).
// The package is not trusted to honour the switch: the host's nodes.call gate answers ErrNotHanded for every
// content read while Hand to Persona is off (or inbox visibility blocks the source). A not_handed read therefore
// does exactly what Remote.SetAI(false) did — clear the things and the context cache — and the Watch loop backs
// off to the five-minute interval (watch.go). The package itself never logs message text, numbers or names.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessage"
	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/wire"
)

// How many of the newest conversations Watch looks at, and how many of one conversation's last messages go into an
// unread thing's context (triage, the AI twin). The values are the built-in's watchChats/contextLines at S.
const (
	watchChats   = 30
	contextLines = 15
)

// inboxWindow is how far back a conversation still becomes an Inbox thing (the built-in rows used
// 7*24*time.Hour against time.Since; the injectable clock makes the parity replay deterministic).
const inboxWindow = 7 * 24 * time.Hour

// Collect is connector.inbox.collect: the threads the Watch loop last saw (unread ones open or add to an item; a
// read elsewhere or an answered one closes it). It returns the memory slice; the handler wraps it in
// wire.ConnectorCollectResult. The built-in returned nil while Hand to Persona was off; the not_handed path clears
// the slice to an empty non-nil one so the wire answer is {"things": []}.
func (c *Conn) Collect(context.Context) []wire.ConnectorInboxThing {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return slices.Clone(c.things)
}

// setHandedOff clears the Inbox memory exactly as Remote.SetAI(false) cleared things and contexts when the host
// gate refused a content read with not_handed. The newest-conversation stamp is kept, as SetAI(false) kept it.
func (c *Conn) setHandedOff() {
	c.inboxMu.Lock()
	c.things = []wire.ConnectorInboxThing{}
	c.contexts = map[string]string{}
	c.inboxMu.Unlock()
}

// rows are the inbox's things of the newest conversations, those of the last week, and the newest conversation time
// Watch compares against. Every read carries keep=contacts exactly as persona.go's rows did.
func (c *Conn) rows(ctx context.Context) ([]wire.ConnectorInboxThing, time.Time, error) {
	var page imessage.ChatsPage
	if err := c.read(ctx, imessagewire.MethodChats, map[string]any{
		"id": imessagewire.ID, "limit": watchChats, "keep": imessage.KeepContacts,
	}, &page); err != nil {
		return nil, time.Time{}, err
	}
	var newest time.Time
	var things []wire.ConnectorInboxThing
	for _, chat := range page.Chats {
		if chat.Last.After(newest) {
			newest = chat.Last
		}
		if c.now().Sub(chat.Last) > inboxWindow {
			continue
		}
		thing, err := c.thing(ctx, chat)
		if err != nil {
			return nil, time.Time{}, err
		}
		things = append(things, thing)
	}
	return things, newest, nil
}

// thing is a conversation as the inbox sees it; an unread one carries its last messages for triage. It is the
// direct port of Remote.thing to the SDK wire type ConnectorInboxThing (the built-in used connectorwire.InboxThing;
// the JSON tags are the same, so the parity goldens match field for field).
func (c *Conn) thing(ctx context.Context, chat imessage.Chat) (wire.ConnectorInboxThing, error) {
	last := strconv.FormatInt(chat.Last.UnixNano(), 10)
	t := wire.ConnectorInboxThing{
		Thread:  chat.ID,
		Kind:    "dm",
		Title:   chat.Name,
		Sender:  chat.Name,
		Preview: imessage.MaskCodes(chat.Preview),
		At:      chat.Last,
		Last:    last,
		ReplyTo: "在「信息」里回复（Persona 不替你发）",
		Tier:    wire.ConnectorTierAction,
		Tags: []wire.ConnectorTag{{
			Key: wire.ConnectorTagKeyChat, Value: chat.ID, Name: chat.Name,
		}},
	}
	if chat.Group {
		t.Kind, t.Label, t.Tier = "group", "群聊", wire.ConnectorTierFyi
		if s, _, ok := strings.Cut(t.Preview, "："); ok {
			t.Sender = s
		}
	}
	if !chat.Group && len(chat.Members) == 1 {
		t.OpenURL = "sms:" + chat.Members[0].Handle
	}
	switch {
	case chat.FromMe:
		t.Done = wire.ConnectorDoneReplied
	case chat.Unread == 0:
		t.Read = true
	default:
		text, err := c.contextText(ctx, chat.ID, last)
		if err != nil {
			return wire.ConnectorInboxThing{}, err
		}
		t.Context = text
	}
	return t, nil
}

// contextText is a conversation's last messages as text, read once for each newest message (the cache key is the
// conversation id plus the newest message's UnixNano). A failed older read yields no context, as the built-in
// context did; only the host's not_handed gate propagates so the Watch pass can clear memory and back off.
func (c *Conn) contextText(ctx context.Context, chat, last string) (string, error) {
	key := chat + "\n" + last
	c.inboxMu.Lock()
	text, ok := c.contexts[key]
	c.inboxMu.Unlock()
	if ok {
		return text, nil
	}
	var page imessage.MessagesPage
	if err := c.read(ctx, imessagewire.MethodOlder, map[string]any{
		"id": imessagewire.ID, "chat": chat, "limit": contextLines, "keep": imessage.KeepContacts,
	}, &page); err != nil {
		if errors.Is(err, ErrNotHanded) {
			return "", err
		}
		return "", nil
	}
	text = c.transcript(page.Messages)
	c.inboxMu.Lock()
	if len(c.contexts) > 200 {
		c.contexts = map[string]string{}
	}
	c.contexts[key] = text
	c.inboxMu.Unlock()
	return text, nil
}

// transcript is messages as the models read them: "Name (10-30 08:00): …" with full-width punctuation, codes masked.
// The time zone is the hub's initialize timezone (Conn.zone), never the Mac's.
func (c *Conn) transcript(msgs []imessage.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		who := "我"
		if !m.FromMe {
			who = "有人"
			if m.Sender != nil {
				who = shownPerson(*m.Sender)
			}
		}
		if m.Kind == "event" {
			who = "（群）"
		}
		fmt.Fprintf(&b, "%s（%s）：%s\n", who, m.At.In(c.zone).Format("01-02 15:04"), imessage.MaskCodes(lineText(m)))
	}
	return strings.TrimSpace(b.String())
}

// shownPerson is the person's display name: their contact name, or their number/address. The copied reader package
// has the same helper unexported (it is part of the verbatim E1 port); the hub mapping needs it too.
func shownPerson(p imessage.Person) string {
	if p.Name != "" {
		return p.Name
	}
	return p.Handle
}
