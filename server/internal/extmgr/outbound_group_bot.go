package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// groupBotSnapshot applies the scheduled delivery allowlist to a group only.
// A connection, a pairing and the owner's opt-in are all necessary. Do not
// hold the settings lock over the network reads or the actual write.
func (h *Manager) groupBotSnapshot(chat string) (botport.Client, string) {
	// A late approval cannot retain a fallback that a fresh prepare would
	// no longer offer. Do not redirect its payload to the newly enabled CLI.
	if h.connectors.Get("larkcli") != nil && h.connectors.Enabled("larkcli") {
		return nil, ""
	}
	if h.cfg == nil || !botport.Available(h.modules()) || h.drQuarantined() ||
		outboundvoice.TargetExcludedByVisibility(h.cfg.Inbox.Visibility, "larkcli", "lark", chat, chat, chat, connectorwire.OutboundChatScopeGroup) {
		return nil, ""
	}
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	set, api := b.set, b.api
	if !b.loaded || !set.Enabled || api == nil || b.conn == nil || !b.conn.State().Connected ||
		b.base == nil || b.base.Err() != nil || set.Owner == nil || set.Owner.OpenID == "" || set.Owner.At.IsZero() ||
		set.Owner.ChatID == chat || !botChatAllowed(set, chat) || set.groupChatBlocked(chat) {
		return nil, ""
	}
	// Pin the app, pairing generation and destination without exposing account
	// metadata on approval cards. This is an identity, never an authorization.
	sum := sha256.Sum256([]byte(api.Domain() + "\x00" + api.AppID() + "\x00" + set.Owner.OpenID + "\x00" + set.Owner.At.UTC().Format(time.RFC3339Nano) + "\x00" + chat))
	return api, outboundvoice.GroupBotPrefix + hex.EncodeToString(sum[:16])
}

// verifiedGroupBot is used both to offer the choice and at dispatch, even
// for a recovered card. A readable chat or a saved enrollment is insufficient.
func (h *Manager) verifiedGroupBot(ctx context.Context, chat, reply, expected string) (botport.Client, string) {
	ctx, cancel := context.WithTimeout(ctx, outboundPrepareTimeout)
	defer cancel()
	api, key := h.groupBotSnapshot(chat)
	if api == nil || expected != "" && expected != key || ctx.Err() != nil {
		return nil, ""
	}
	mode, _, err := api.ChatKind(ctx, chat)
	if err != nil || (mode != "group" && mode != "topic") {
		return nil, ""
	}
	if reply != "" {
		items, err := api.Message(ctx, reply)
		if err != nil || len(items) != 1 || items[0].Deleted || items[0].MessageID != reply || items[0].ChatID != chat {
			return nil, ""
		}
	}
	in, err := api.InChat(ctx, chat)
	if err != nil || !in {
		return nil, ""
	}
	current, binding := h.groupBotSnapshot(chat)
	if current != api || key != binding || ctx.Err() != nil {
		return nil, ""
	}
	return api, key
}

func (h *Manager) prepareGroupBot(ctx context.Context, p assistantwire.InboxOutboundPrepareParams) []assistantwire.InboxOutboundOption {
	_, key := h.verifiedGroupBot(ctx, p.Target, p.ReplyTo, "")
	if key == "" {
		return nil
	}
	return []assistantwire.InboxOutboundOption{{
		Key: proto.SenderKey("larkcli:" + key), Connector: "larkcli", OptionKey: key,
		Label:    i18n.T(i18n.From(ctx), "assistant-outbound.bot"),
		Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup,
		DispatchTarget: p.Target, ResolvedTarget: p.Target,
	}}
}

func (h *Manager) sendGroupBot(ctx context.Context, p assistantwire.InboxOutboundSendParams) assistantwire.InboxOutboundSendResult {
	// Unavailable is reserved for a proven pre-transport refusal. Once Send
	// or Reply is invoked, an ambiguous receipt must never permit a fallback.
	unavailable := assistantwire.InboxOutboundSendResult{Outcome: connectorwire.OutboundOutcomeUnavailable}
	if !outboundvoice.GroupBotRequest(p.Channel, p.Target, "", p.ReplyTo, p.ReplyInThread) ||
		p.AccountScope != "default" || p.ChatScope != connectorwire.OutboundChatScopeGroup || p.ResolvedTarget != p.Target ||
		p.RequestKey == "" || callerKey(p.RequestKey, feishuMaxUUID) != p.RequestKey {
		return unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, outboundSendTimeout)
	defer cancel()
	api, _ := h.verifiedGroupBot(ctx, p.Target, p.ReplyTo, p.OptionKey)
	if api == nil {
		return unavailable
	}
	content := botcard.TextContent(p.Text)
	var id string
	var err error
	if p.ReplyTo != "" {
		id, err = api.Reply(ctx, p.ReplyTo, botcard.TypeText, content, p.RequestKey, p.ReplyInThread)
	} else {
		id, err = api.Send(ctx, "chat_id", p.Target, botcard.TypeText, content, p.RequestKey)
	}
	if err != nil || !outboundvoice.ValidLarkReplyMessageID(id) {
		return assistantwire.InboxOutboundSendResult{Outcome: connectorwire.OutboundOutcomeUnknown}
	}
	return assistantwire.InboxOutboundSendResult{Outcome: connectorwire.OutboundOutcomeSent, MessageRef: id}
}
