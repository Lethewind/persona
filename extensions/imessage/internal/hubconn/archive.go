package hubconn

// archive.go is the package's port of the knowledge-base archive half of the built-in hub Remote
// (server/internal/modules/imessage/persona.go at the commit pinned in ../../port.json, S=7f4f1e1a3b):
// connector.archive.changes asks the Mac reader for new messages by ROWID cursor (the same
// connector.changes call the built-in made: limit 300, days 30, keep contacts) and maps each reader Batch to the
// SDK wire archive batch shape the hub's knowledge base ingests. The chat id loses the "imessage-" prefix (the KB
// stores it as "<connector id>-<chat id>"), and each sender becomes PersonKey(handle) — a six-byte sha256 hex —
// with the raw handle carried only as a hashing hint (sender_handles), exactly as the built-in did. Same ids,
// cursor and text mean the hand-off adds no duplicate KB chat or person.
//
// When the host gate refuses a content read with ErrNotHanded (Hand to Persona off), the answer is the built-in's
// off result: no batches, the same cursor and more=false, with no error; the Inbox memory is cleared too.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessage"
	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/wire"
)

// changesPage is how many messages one connector.changes call asks the Mac for. The built-in Changes ignored the
// limit argument the manager passed and always used this constant; the package's archive.changes handler accepts
// the hub's limit the same way (the node call is fixed at 300).
const changesPage = 300

// ArchiveChanges is connector.archive.changes: the new messages of the conversations that go to Persona, as
// knowledge-base chat batches "imessage-<12 hex>" (the conversation's id) with people "imessage-<hash of their
// number>". The returned batches use the SDK wire types; the handler wraps them in wire.ConnectorChangesResult.
func (c *Conn) ArchiveChanges(ctx context.Context, cursor string, _ int) ([]wire.ConnectorChatBatch, string, bool, error) {
	var page imessage.ChangesPage
	err := c.read(ctx, imessagewire.MethodChanges, map[string]any{
		"id": imessagewire.ID, "cursor": cursor, "limit": changesPage,
		"days": 30, "keep": imessage.KeepContacts,
	}, &page)
	if err != nil {
		if errors.Is(err, ErrNotHanded) {
			// Hand to Persona is off at the host gate: behave exactly like Remote.Changes with c.AI() false —
			// empty page, cursor untouched, more false — and drop the Inbox memory the switch would have cleared.
			c.setHandedOff()
			return []wire.ConnectorChatBatch{}, cursor, false, nil
		}
		return nil, cursor, false, err
	}
	out := make([]wire.ConnectorChatBatch, 0, len(page.Batches))
	for _, b := range page.Batches {
		out = append(out, kbBatch(b))
	}
	return out, page.Next, page.More, nil
}

// kbBatch maps one reader Batch to a wire archive batch. It is the direct port of persona.go's kbBatch from
// connectorwire.ChatBatch/kbwire.Source* to the SDK wire types, whose JSON tags are identical.
func kbBatch(b imessage.Batch) wire.ConnectorChatBatch {
	kind := "dm"
	if b.Chat.Group {
		kind = "group"
	}
	out := wire.ConnectorChatBatch{
		Chat: &wire.ConnectorArchiveChat{
			ID:        strings.TrimPrefix(b.Chat.ID, imessagewire.ID+"-"),
			Name:      b.Chat.Name,
			Kind:      kind,
			UpdatedAt: b.Chat.Last,
		},
	}
	for _, m := range b.Messages {
		sm := wire.ConnectorArchiveMessage{
			ID:       m.ID,
			Position: m.ID,
			Mine:     m.FromMe,
			Type:     "TEXT",
			Text:     lineText(m),
			At:       m.At,
		}
		if m.Kind == "event" {
			sm.Type = "SYSTEM"
		}
		if m.Sender != nil {
			sm.SenderID = PersonKey(m.Sender.Handle)
			sm.SenderName = shownPerson(*m.Sender)
			// Hashed by the knowledge base, never kept as the raw handle; the kind literals are kbwire's
			// HandleEmail/HandlePhone values at S ("email" / "phone").
			sm.SenderHandles = []wire.KBHandle{handleOf(m.Sender.Handle)}
		}
		out.Messages = append(out.Messages, sm)
	}
	return out
}

// Handle kind values for wire.KBHandle.Kind, matching persona server/internal/kbwire/handles.go at S.
const (
	handleKindEmail = "email"
	handleKindPhone = "phone"
)

// handleOf is a Messages handle as an identity hint: an Apple ID's address or a number.
func handleOf(h string) wire.KBHandle {
	if strings.Contains(h, "@") {
		return wire.KBHandle{Kind: handleKindEmail, Value: h}
	}
	return wire.KBHandle{Kind: handleKindPhone, Value: h}
}

// PersonKey is a person's id in the knowledge base: a hash of their number or address, never the number itself.
// It is the verbatim port of persona.go's PersonKey (sha256 of the lower-cased trimmed handle, first six bytes
// hex), so the package and the built-in derive the same people ids after hand-off.
func PersonKey(handle string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(handle))))
	return hex.EncodeToString(sum[:6])
}

// lineText is a message as one line of text: what it says, what it answers, what it carries. It is the verbatim
// port of persona.go's lineText/describe over the copied reader's Message/Attachment types.
func lineText(m imessage.Message) string {
	switch {
	case m.Kind == "event":
		return m.Text
	case m.Unsent:
		return "（撤回了一条消息）"
	case m.Undecoded:
		return "[无法显示的消息]"
	}
	text := m.Text
	for _, a := range m.Attachments {
		text = strings.TrimSpace(text + " " + describe(a))
	}
	if m.ReplyTo != "" {
		text = "回复「" + m.ReplyTo + "」：" + text
	}
	return text
}

// describe renders an attachment as the one-line marker the archive and model text use.
func describe(a imessage.Attachment) string {
	switch a.Kind {
	case "image":
		return "[图片]"
	case "video":
		return "[视频]"
	case "audio":
		return "[语音]"
	}
	if a.Name != "" {
		return "[文件 " + a.Name + "]"
	}
	return "[文件]"
}
