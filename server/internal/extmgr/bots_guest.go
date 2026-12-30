package extmgr

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extmgr/botguard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A guest trigger (docs/extensions/bots.md "Group access for teammates"): the rules are botguard's, the record is
// assistantwire.FeishuGuestSource. Here are the lock, the save and the calls.

const botGuestKeyPrefix = "bg:" // idempotency key of the reply

// botGuestMessage takes a group message from someone who is not the owner (bots_topics.go calls it and returns).
// It never touches the owner's path: no handToAssistant, no feishu.message, no change of the owner's chat. It lets the
// next message through before it does anything a stranger could slow down.
func (h *Manager) botGuestMessage(api botport.Client, set FeishuBotSettings, ev botcard.MessageEvent, pass func()) {
	pass()
	msg := ev.Message
	sender := ev.Sender.SenderID.OpenID
	if why := set.guestAccess(sender, msg.ChatID); why != "" {
		b := &h.bots
		b.mu.Lock()
		defer b.mu.Unlock()
		if botguard.MentionsBot(msg.Mentions, b.link.Info().OpenID) { // as start-up read it: a refused trigger costs no call
			b.noteGuestAskLocked(why, sender, msg.ChatID)
		}
		return
	}
	if msg.MessageType != "text" && msg.MessageType != "post" || msg.MessageID == "" {
		return
	}
	content := botcard.ParseContent(msg.MessageType, msg.Content, msg.Mentions)
	if content.Forward || !botguard.MentionsBot(msg.Mentions, h.botOpenID(api)) {
		return
	}
	h.takeGuest(api, wire.ChannelMessage{ID: msg.MessageID, ChatID: msg.ChatID, TopicID: msg.ThreadID, TopicRoot: msg.RootID,
		Guest: &wire.ChannelGuestIdentity{SenderID: sender}, Text: content.StripLeadingMentions(msg.Mentions, nil)},
		h.saveBotSettingsLocked, func(run func()) { run() })
}

// programGuest is botGuestMessage for what the channel's program hands over, once its owner was asked for. hold fences settings
// as the owner the program was started under.
func (h *Manager) programGuest(m wire.ChannelMessage, hold *capabilitywire.Hold) error {
	b := &h.bots
	b.mu.Lock()
	err := h.loadBotsLocked(context.Background())
	why := b.set.guestAccess(m.Guest.SenderID, m.ChatID)
	if err == nil && why != "" {
		b.noteGuestAskLocked(why, m.Guest.SenderID, m.ChatID)
	}
	b.mu.Unlock()
	if err != nil || why != "" {
		return err
	}
	return h.takeGuest(nil, m, func() error {
		return h.putBotSettingsLocked(func(ctx context.Context) error {
			return capabilitywire.SaveAsOwner(ctx, h.store, hold, map[string]any{botSettingsKey: b.set})
		})
	}, func(run func()) { go run() })
}

// takeGuest takes a message of a visitor who may ask: kept by its ids first (save, under b.mu), and only then given to the
// assistant, by start. An error means that it was not kept; a message that came before, or that the rules let nobody ask,
// is over. api is nil when the bot is not the built-in's: the asker is told nothing then.
func (h *Manager) takeGuest(api botport.Client, m wire.ChannelMessage, save func() error, start func(run func())) error {
	text, sender := strings.TrimSpace(m.Text), m.Guest.SenderID
	switch question, tooLong := botguard.GuestQuestion(text); {
	case !question:
		return nil
	case tooLong:
		h.guestNote(api, m, "hub-bots_chat.guest_too_long", "")
		return nil
	}
	b := &h.bots
	b.mu.Lock()
	if err := h.loadBotsLocked(context.Background()); err != nil {
		b.mu.Unlock()
		return err
	}
	set, src := b.set.copy(), botguard.GuestSource("bg_"+handoffHex(8), m, b.clock().UTC())
	why := botguard.GuestTaken
	if set.guestAccess(sender, m.ChatID) == "" { // else the policy changed since: over without a word
		why = botguard.GuestRefused(set.GuestSources, src, set.GroupAccess.perChatHourly())
	}
	var err error
	if why == "" {
		if api == nil {
			src.Generation = b.owner.Generation
			src.AccessRevision = set.GroupAccess.Revision
		}
		err = h.saveGuestSourceLocked(src, save)
	}
	b.mu.Unlock()
	switch key := "hub-bots_chat.guest_rate_limited"; why {
	case "":
		if err != nil {
			return err
		}
	case botguard.GuestTaken:
		return nil
	case botguard.GuestBusy:
		key = "hub-bots_chat.guest_busy"
		fallthrough
	default:
		h.guestNote(api, m, key, why)
		return nil
	}
	h.audit(context.Background(), channel.Feishu, auditBotGuestTriggered, botChatActor(sender), map[string]any{
		"chat_id": m.ChatID, "guest_id": string(src.ID), "mode": string(set.GroupAccess.Mode.Effective()), "in_thread": src.InThread,
	})
	turn := assistantwire.FeishuGuestTurn{ID: src.ID, ChatID: src.ChatID,
		Conversation: src.Conv, Question: text, Tools: append([]string(nil), set.GroupAccess.GuestTools...), ExpiresAt: src.At.Add(botguard.GuestReplyFor)}
	kbScope := set.groupKBScope(m.ChatID)
	if turn.KBScopeHash = kbScopeHash(kbScope); kbScope.Active() {
		turn.Tools = append(turn.Tools, "kb_search", "kb_list", "kb_get")
	}
	if set.Handoff != nil {
		turn.Launcher = set.Handoff.Launcher
	}
	start(func() { h.runGuest(api, m, turn) })
	return nil
}

// runGuest gives a kept question to the assistant.
func (h *Manager) runGuest(api botport.Client, m wire.ChannelMessage, turn assistantwire.FeishuGuestTurn) {
	defer h.containPanic()
	if api != nil {
		turn.SenderName = h.guestName(api, m.Guest.SenderID)
	}
	if err := h.callAssistantWaiting(assistantwire.MethodFeishuGuest, turn, nil, time.Now().Add(inboundWait), 20*time.Second); err != nil {
		h.finishGuest(string(turn.ID), "failed")
		h.logf("bots: guest %s: %v", turn.ID, err)
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == assistantwire.CodeGuestBusy {
			h.guestNote(api, m, "hub-bots_chat.guest_busy", botguard.GuestBusy)
		}
	}
}

// saveGuestSourceLocked keeps src, a reply the bot may send, by save. b.mu is held.
func (h *Manager) saveGuestSourceLocked(src assistantwire.FeishuGuestSource, save func() error) error {
	b := &h.bots
	before := b.set.GuestSources
	b.set.GuestSources = botguard.GuestKept(before, src)
	err := save()
	if err != nil {
		b.set.GuestSources = before
	}
	return err
}

// guestName resolves a guest sender's display name via NameCache, returning "" when unreadable.
func (h *Manager) guestName(api botport.Client, sender string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b := &h.bots
	return b.names.ResolveWithLog(ctx, api, sender, func() time.Time { b.mu.Lock(); defer b.mu.Unlock(); return b.clock() }, h.logf, func() string { return "" })
}

// guestNote posts at most one note per chat per botguard.GuestNoteEvery, under the trigger and never into the chat, and
// audits the refusal only when the note is sent. Without api there is no note, only the audit.
func (h *Manager) guestNote(api botport.Client, m wire.ChannelMessage, key, reason string) {
	b := &h.bots
	b.mu.Lock()
	now := b.clock()
	if b.guestTold == nil {
		b.guestTold = map[string]time.Time{}
	}
	if last, ok := b.guestTold[m.ChatID]; ok && now.Sub(last) < botguard.GuestNoteEvery {
		b.mu.Unlock()
		return
	}
	b.guestTold[m.ChatID] = now
	b.mu.Unlock()
	if api != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		text, inThread := i18n.T(h.userLang(), key), m.TopicID != ""
		if _, _, err := h.replyOrSendOpt(ctx, api, m.ChatID, m.ID, botcard.TypeText, botcard.TextContent(text),
			feishuReplyUUIDIn(m.ID, "n", text, inThread), inThread, true); err != nil {
			h.logf("bots: guest note: %v", err)
		}
	}
	if reason != "" {
		h.audit(context.Background(), channel.Feishu, auditBotGuestRefused, botChatActor(""), map[string]any{"chat_id": m.ChatID, "reason": reason})
	}
}

// noteGuestAskLocked records a request the policy refused for why, so the owner can allow the person from the settings
// page. A blocked one is not recorded. b.mu is held.
func (b *botHub) noteGuestAskLocked(why, openID, chatID string) {
	if why != botGuestBlockedUser && why != botGuestBlockedChat {
		b.guestAsks = botguard.GuestAsked(b.guestAsks, openID, chatID, b.clock())
	}
}

// guestSource is the live source with that id, nil when it is gone or older than botguard.GuestReplyFor. b.mu is held.
func (h *Manager) guestSource(id string, now time.Time) *assistantwire.FeishuGuestSource {
	for i := range h.bots.set.GuestSources {
		if h.bots.set.GuestSources[i].ID == assistantwire.FeishuGuestID(id) && now.Sub(h.bots.set.GuestSources[i].At) <= botguard.GuestReplyFor {
			return &h.bots.set.GuestSources[i]
		}
	}
	return nil
}

// useGuestReply counts a reply under the source (at most botSourceReplies) before it is made.
func (h *Manager) useGuestReply(api botport.Client, id string) bool {
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	src := h.guestSource(id, b.clock().UTC())
	if src == nil || src.Ended != "" || !b.set.guestReplyAllowed(*src) {
		return false
	}
	limit := botSourceReplies
	if src.Generation != 0 {
		if api != nil || !b.loaded || !b.set.Enabled || b.owner.Generation != src.Generation || b.owner.Owner != capabilitywire.OwnerExtension {
			return false
		}
		limit = 1
	} else if !b.acceptBotEventLocked(api, "") {
		return false
	}
	if src.Document != nil {
		limit = 1 // Drive has no reply idempotency key.
	}
	if src.Replies >= limit {
		return false
	}
	src.Replies++
	save := h.saveBotSettingsLocked
	if src.Generation != 0 {
		save = func() error {
			return h.putBotSettingsLocked(func(ctx context.Context) error {
				return capabilitywire.SaveAsOwner(ctx, h.store, botport.ChannelHold(channel.Feishu, src.Generation), map[string]any{botSettingsKey: b.set})
			})
		}
	}
	if err := save(); err != nil {
		src.Replies--
		return false
	}
	return true
}

// finishGuest ends a source, and says in which chat it did. An outcome already set stays: a posted reply is not rewritten
// as a failure.
func (h *Manager) finishGuest(id, outcome string) (chatID string, changed bool) {
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.set.GuestSources {
		if src := &b.set.GuestSources[i]; string(src.ID) == id && src.Ended == "" {
			src.Ended = outcome
			h.saveBotSettingsLocked()
			return string(src.ChatID), true
		}
	}
	return "", false
}

// guestText is feishu.text with guest set: one reply, under the trigger, never a detour into the chat.
func (h *Manager) guestText(ctx context.Context, api botport.Client, id, chatID, replyTo, text string, fullAnswer bool) (any, error) {
	b := &h.bots
	b.mu.Lock()
	set := b.set.copy()
	src := h.guestSource(id, b.clock().UTC())
	var found assistantwire.FeishuGuestSource
	if src != nil {
		found = *src
	}
	b.mu.Unlock()
	switch {
	case src == nil || found.Ended != "":
		return nil, errBotSourceReply
	case chatID != "" && chatID != string(found.ChatID), replyTo != "" && replyTo != string(found.MessageID):
		return nil, errBotSourceReply
	case fullAnswer, strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > botSourceTextMax:
		return nil, errBotSourceReply
	case !set.guestReplyAllowed(found):
		return nil, errBotSourceReply
	}
	if !h.useGuestReply(api, id) {
		return nil, errBotSourceReply
	}
	text = botcard.GuestSafeText(text, h.hubHosts())
	var posted string
	var err error
	if found.Generation != 0 {
		var out channel.SendResult
		out, err = h.channelSendPiece(ctx, channel.Feishu, channel.SendParams{Ref: botGuestKeyPrefix + id, ReplyTo: string(found.MessageID), Text: text, Kind: channel.OutAnswer}, proto.ToneCardRef{})
		posted = out.MessageID
	} else if found.Document != nil {
		posted, err = api.ReplyDocumentComment(ctx, *found.Document, text)
	} else {
		posted, err = api.Reply(ctx, string(found.MessageID), botcard.TypeText, botcard.TextContent(text), botGuestKeyPrefix+id, found.InThread)
	}
	if err != nil {
		return nil, err
	}
	h.finishGuest(id, "posted")
	h.audit(context.Background(), channel.Feishu, auditBotGuestPosted, botChatActor(string(found.Sender)), map[string]any{"chat_id": string(found.ChatID), "guest_id": id})
	return map[string]any{"message_id": posted}, nil
}

func (s FeishuBotSettings) guestReplyAllowed(src assistantwire.FeishuGuestSource) bool {
	if src.Document != nil {
		return s.Owner != nil && s.Owner.OpenID == string(src.Sender)
	}
	return s.guestAccess(string(src.Sender), string(src.ChatID)) == "" && (src.Generation == 0 || s.GroupAccess.Revision == src.AccessRevision)
}

// guestCotCreate is feishu.cot_create with guest set: one agent message, under the trigger.
func (h *Manager) guestCotCreate(ctx context.Context, api botport.Client, id string) (any, error) {
	b := &h.bots
	b.mu.Lock()
	set := b.set.copy()
	src := h.guestSource(id, b.clock().UTC())
	if src != nil && src.Document != nil {
		b.mu.Unlock()
		return nil, errBotSourceReply // IM progress cards have no document-comment destination.
	}
	if src == nil || src.Ended != "" || src.Cot || set.guestAccess(string(src.Sender), string(src.ChatID)) != "" {
		b.mu.Unlock()
		return nil, errBotSourceReply
	}
	src.Cot = true
	if err := h.saveBotSettingsLocked(); err != nil {
		src.Cot = false
		b.mu.Unlock()
		return nil, err
	}
	chatID, messageID, inThread := string(src.ChatID), string(src.MessageID), src.InThread
	b.mu.Unlock()
	cot, mid, err := api.CotCreate(ctx, chatID, messageID, inThread)
	return map[string]any{"cot_id": cot, "message_id": mid}, err
}

// endGuest is feishu.guest_end: a turn over without a post. A second call changes nothing.
func (h *Manager) endGuest(ctx context.Context, id, outcome string) error {
	switch outcome {
	case "failed", "no_reply", "expired":
	default:
		return errBotSourceReply
	}
	if chatID, changed := h.finishGuest(id, outcome); changed {
		h.audit(ctx, channel.Feishu, auditBotGuestEnded, botChatActor(""), map[string]any{"chat_id": chatID, "guest_id": id, "outcome": outcome})
	}
	return nil
}

// hubHosts is the host of the hub's public URL, the one a guest's reply must not link to.
func (h *Manager) hubHosts() []string {
	if u := h.publicURL(); u != "" {
		return []string{u}
	}
	return nil
}
