package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
	"github.com/nwverse/persona/server/internal/proto"
)

const sendAsUserScope = "im:message:send_as_user"

// validLarkReplyMessageID reports whether id is a safe Lark Open Platform
// message ID ("om_...") suitable for lark-cli im +messages-reply.
func validLarkReplyMessageID(id string) bool {
	return strings.HasPrefix(id, "om_") && len(id) > 3 && adapter.ValidMessageID(id)
}

var (
	_ connectorwire.OutboundSender    = (*Connector)(nil)
	_ connectorwire.MessageChatReader = (*Connector)(nil)
)

// PrepareOutbound returns read-only sender options for Lark chats through
// lark-cli. It never performs writes and honors private/excluded chat
// visibility controls without leaking excluded chat metadata.
func (c *Connector) PrepareOutbound(ctx context.Context, req connectorwire.OutboundPrepare) (connectorwire.OutboundPrepareResult, error) {
	if req.Channel != "lark" && req.Channel != "larkcli" {
		return connectorwire.OutboundPrepareResult{Supported: false}, nil
	}
	lang := c.lang(ctx)
	target := strings.TrimSpace(req.Target)
	defaultIsUser := connectorwire.PreferredOutboundIdentity(ctx) == connectorwire.OutboundIdentityUser
	unavailable := func(reason string, includeUser bool) (connectorwire.OutboundPrepareResult, error) {
		disabled := func(identity connectorwire.OutboundIdentity, label string) connectorwire.OutboundOption {
			return connectorwire.OutboundOption{
				OptionKey: string(identity), Identity: identity, Label: label,
				ChatScope: connectorwire.OutboundChatScopeUnknown, Disabled: true, UnavailableReason: reason,
			}
		}
		opts := []connectorwire.OutboundOption{disabled(connectorwire.OutboundIdentityBot, i18n.T(lang, "assistant-outbound.sender_bot_label"))}
		if includeUser {
			opts = append(opts, disabled(connectorwire.OutboundIdentityUser, i18n.T(lang, "assistant-outbound.sender_user_label")))
		}
		return connectorwire.OutboundPrepareResult{Supported: true, Options: opts}, nil
	}
	if !validChatID(target) {
		return unavailable(i18n.T(lang, "assistant-outbound.larkcli_unsupported_target"), false)
	}
	if c == nil || c.runner == nil {
		return unavailable(i18n.T(lang, "assistant-outbound.larkcli_not_installed"), false)
	}

	c.inboxMu.Lock()
	visInvalid := c.managedInboxVisibilityInvalid
	_, visExcluded := c.inboxExcludeChats[target]
	_, visManagedExcluded := c.managedInboxExcludeChats[target]
	visDirect := c.inboxExcludeDirectChats || c.managedInboxExcludeDirectChats
	c.inboxMu.Unlock()
	if visInvalid || visExcluded || visManagedExcluded {
		return unavailable(i18n.T(lang, "assistant-outbound.larkcli_chat_excluded"), defaultIsUser)
	}

	replyTo := strings.TrimSpace(req.ReplyTo)
	shouldPrefetchReply := !visDirect && validLarkReplyMessageID(replyTo)
	if shouldPrefetchReply {
		if _, _, known := c.knownReplyMessage(replyTo); known {
			shouldPrefetchReply = false
		}
	}

	var (
		botChat          adapter.Chat
		botErr           error
		auth             adapter.AuthStatus
		authErr          error
		botReplyPrefetch *replyMessageLookup
		prefetchCanceled atomic.Bool
	)

	prefetchCtx, cancelPrefetch := context.WithCancel(ctx)
	defer cancelPrefetch()

	var preflightWG sync.WaitGroup
	preflightWG.Add(2)
	go func() {
		defer preflightWG.Done()
		botChat, botErr = c.runner.GetChatAs(ctx, "bot", target)
		if botErr != nil || c.replyChatExcluded(target, botChat.ChatType, botChat.ChatMode) {
			prefetchCanceled.Store(true)
			cancelPrefetch()
		}
	}()
	go func() {
		defer preflightWG.Done()
		auth, authErr = c.runner.AuthStatus(ctx)
	}()
	if shouldPrefetchReply {
		preflightWG.Add(1)
		go func() {
			defer preflightWG.Done()
			msg, found, err := c.runner.MessageAs(prefetchCtx, "bot", replyTo)
			botReplyPrefetch = &replyMessageLookup{
				msg:   msg,
				found: found,
				err:   err,
			}
		}()
	}
	preflightWG.Wait()

	var (
		chatType string
		chatMode string
		chatName string
		recKind  string
	)
	if botErr == nil {
		chatType = botChat.ChatType
		chatMode = botChat.ChatMode
		chatName = strings.TrimSpace(botChat.Name)
	}
	if authErr == nil && auth.LoggedIn && !auth.Expired &&
		((chatType == "" && chatMode == "") || chatName == "") {
		rec := c.conversationChat(ctx, target)
		recKind = rec.kind
		if chatType == "" && chatMode == "" {
			switch rec.kind {
			case "dm":
				chatType = "p2p"
			case "group":
				chatType = "group"
			}
		}
		if chatName == "" {
			chatName = strings.TrimSpace(rec.name)
		}
	}

	// Re-acquire inboxMu after external CLI calls to close any TOCTOU window if
	// visibility controls changed concurrently, matching threads.go ChatTitle.
	c.inboxMu.Lock()
	excluded := c.replyChatExcludedLocked(target, chatType, chatMode)
	if !excluded && chatName == "" && (recKind == "dm" || chatType == "p2p" || chatMode == "p2p") {
		chatName = c.inboxChatTitleLocked(target)
	}
	c.inboxMu.Unlock()
	if excluded {
		chatName = ""
	}

	botScope := connectorwire.OutboundChatScopeUnknown
	userScope := connectorwire.OutboundChatScopeUnknown
	if !excluded {
		if direct, known := directChatType(chatType, chatMode); known {
			if direct {
				userScope = connectorwire.OutboundChatScopeOwnerDM
				if botErr == nil {
					botScope = connectorwire.OutboundChatScopeBotDM
				} else {
					botScope = connectorwire.OutboundChatScopeOwnerDM
				}
			} else {
				botScope = connectorwire.OutboundChatScopeGroup
				userScope = connectorwire.OutboundChatScopeGroup
			}
		}
	}

	if botErr == nil && !excluded && botScope == connectorwire.OutboundChatScopeGroup &&
		strings.EqualFold(strings.TrimSpace(botChat.ChatType), "public") &&
		authErr == nil && auth.LoggedIn && !auth.Expired &&
		cli.HasChatMembersReadScope(auth.GrantedScopes) {
		if c.confirmBotAbsentInChat(ctx, auth, target) {
			botErr = &adapter.Error{Kind: adapter.KindBotNotInChat}
		}
	}

	var offerBotInvite bool
	if !excluded && botErr != nil && adapter.KindOf(botErr) == adapter.KindBotNotInChat {
		inviteMeta, ok, inviteExcluded := c.prepareBotInvite(ctx, auth, authErr, target, botScope)
		if inviteExcluded {
			excluded = true
			chatName = ""
		} else if ok {
			offerBotInvite = true
			if chatName == "" && inviteMeta.Name() != "" {
				chatName = inviteMeta.Name()
			}
			if botScope == connectorwire.OutboundChatScopeUnknown {
				botScope = connectorwire.OutboundChatScopeGroup
				userScope = connectorwire.OutboundChatScopeGroup
			}
		}
	}

	option := func(identity connectorwire.OutboundIdentity, scope connectorwire.OutboundChatScope, label string) connectorwire.OutboundOption {
		return connectorwire.OutboundOption{
			OptionKey: string(identity), Label: label, Identity: identity, ChatScope: scope,
			Detail: outboundScopeDetail(lang, scope, chatName), ResolvedTarget: target, ResolvedName: chatName,
		}
	}
	botOpt := option(connectorwire.OutboundIdentityBot, botScope, i18n.T(lang, "assistant-outbound.sender_bot_label"))
	if botErr != nil {
		botOpt.Disabled = true
		botOpt.UnavailableReason = outboundBotUnavailableReason(lang, botErr, botScope)
	}
	options := []connectorwire.OutboundOption{botOpt}
	if offerBotInvite {
		invite := option(connectorwire.OutboundIdentityBot, connectorwire.OutboundChatScopeGroup, i18n.T(lang, "assistant-outbound.sender_bot_invite_label"))
		invite.OptionKey = "bot_invite"
		invite.Hint = i18n.T(lang, "assistant-outbound.sender_bot_invite_hint")
		options = append(options, invite)
	}

	hasSendAsUser := authErr == nil && auth.LoggedIn && !auth.Expired && slices.Contains(auth.GrantedScopes, sendAsUserScope)
	if hasSendAsUser || defaultIsUser {
		userLabel := i18n.T(lang, "assistant-outbound.sender_user_label")
		if authErr == nil {
			if name := strings.TrimSpace(auth.UserName); name != "" {
				userLabel = i18n.T(lang, "assistant-outbound.sender_user_label_named", i18n.Args{"name": name})
			}
		}
		userOpt := option(connectorwire.OutboundIdentityUser, userScope, userLabel)
		switch {
		case authErr != nil:
			userOpt.Disabled = true
			userOpt.UnavailableReason = outboundUserUnavailableReason(lang, authErr)
		case !auth.LoggedIn || auth.Expired:
			userOpt.Disabled = true
			userOpt.UnavailableReason = i18n.T(lang, "assistant-outbound.larkcli_not_signed_in")
		case !slices.Contains(auth.GrantedScopes, sendAsUserScope):
			userOpt.Disabled = true
			userOpt.UnavailableReason = i18n.T(lang, "assistant-outbound.larkcli_missing_send_as_user")
		}
		options = append(options, userOpt)
	}

	if excluded {
		reason := i18n.T(lang, "assistant-outbound.larkcli_chat_excluded")
		for i := range options {
			options[i].Disabled = true
			options[i].UnavailableReason = reason
			options[i].Hint = ""
		}
		return connectorwire.OutboundPrepareResult{
			Supported: true,
			Options:   options,
		}, nil
	}

	replyPreview := ""
	if (replyTo != "" || req.ReplyInThread) && !validLarkReplyMessageID(replyTo) {
		if req.ReplyInThread {
			// Fail closed: never allow posting a top-level message when a
			// reply inside an unaddressable cross-channel thread was requested.
			reason := i18n.T(lang, "assistant-outbound.larkcli_cross_channel_thread_unsupported")
			for i := range options {
				if !options[i].Disabled {
					options[i].Disabled = true
					options[i].UnavailableReason = reason
				}
			}
		} else {
			// Plain quote-reply across channels: allow sending as a new chat
			// message with an explicit hint on selectable options.
			hint := i18n.T(lang, "assistant-outbound.larkcli_cross_channel_reply_as_new")
			for i := range options {
				if !options[i].Disabled {
					options[i].Hint = appendLarkCLIHint(options[i].Hint, hint)
				}
			}
		}
	} else if replyTo != "" {
		replyCache := map[string]replyMessageLookup{}
		if botReplyPrefetch != nil && !prefetchCanceled.Load() {
			replyCache["bot"] = *botReplyPrefetch
		}
		confirmedSameChat := false
		enabledRemaining := false
		for i := range options {
			if options[i].Disabled {
				continue
			}
			if confirmedSameChat {
				enabledRemaining = true
				continue
			}
			lookupIdentity := options[i].OptionKey
			if lookupIdentity == "bot_invite" {
				lookupIdentity = "user"
			}
			preview, confirmed, failRes := c.verifyAndPreviewReplyTargetWithCache(ctx, lang, lookupIdentity, target, replyTo, replyCache)
			if failRes != nil {
				options[i].Disabled = true
				options[i].UnavailableReason = failRes.Reason
				options[i].Hint = ""
				continue
			}
			enabledRemaining = true
			if confirmed {
				confirmedSameChat = true
				if preview != "" {
					replyPreview = preview
				}
			}
		}
		if !enabledRemaining {
			replyPreview = ""
		}
	}

	if len(req.Mentions) > 0 {
		degradedByIdx := make([][]string, len(options))
		var wg sync.WaitGroup
		for i := range options {
			if options[i].Disabled {
				continue
			}
			wg.Add(1)
			go func(idx int, opt connectorwire.OutboundOption) {
				defer wg.Done()
				degradedByIdx[idx] = c.prepareOptionDegradedMentions(ctx, opt, target, req.Mentions)
			}(i, options[i])
		}
		wg.Wait()
		for i := range options {
			if degraded := degradedByIdx[i]; len(degraded) > 0 {
				mentionHint := i18n.T(lang, "assistant-outbound.larkcli_mentions_plain_text", i18n.Args{
					"mentions": formatLarkCLIMentionHintList(degraded),
				})
				options[i].Hint = appendLarkCLIHint(options[i].Hint, mentionHint)
			}
		}
	}

	return connectorwire.OutboundPrepareResult{
		Supported:    true,
		Options:      options,
		ReplyPreview: replyPreview,
	}, nil
}

// SendOutbound delivers one approved message through lark-cli strictly as the
// chosen option's identity ("bot", "bot_invite", or "user"). For "bot_invite",
// it adds the bot via `--as user`, invalidates the chat cache, and sends strictly
// `--as bot`. It never falls back to another identity on failure.
func (c *Connector) SendOutbound(ctx context.Context, req connectorwire.OutboundSend) (connectorwire.OutboundSendResult, error) {
	lang := c.lang(ctx)
	if req.Channel != "lark" && req.Channel != "larkcli" {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}, nil
	}
	isBotInvite := req.OptionKey == "bot_invite"
	if req.OptionKey != "bot" && req.OptionKey != "user" && !isBotInvite {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  "unsupported lark-cli sender option",
		}, nil
	}
	precheckIdentity, sendIdentity := req.OptionKey, req.OptionKey
	if isBotInvite {
		precheckIdentity, sendIdentity = "user", "bot"
	}
	target := strings.TrimSpace(req.Target)
	if !validChatID(target) {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unsupported_target"),
		}, nil
	}
	requestKey := strings.TrimSpace(req.RequestKey)
	if strings.TrimSpace(req.Text) == "" || requestKey == "" {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  "outbound send requires non-empty text and request_key",
		}, nil
	}
	replyTo := strings.TrimSpace(req.ReplyTo)
	useReply := false
	if replyTo != "" || req.ReplyInThread {
		if validLarkReplyMessageID(replyTo) {
			useReply = true
		} else if req.ReplyInThread {
			return connectorwire.OutboundSendResult{
				Outcome: connectorwire.OutboundOutcomeRefused,
				Reason:  i18n.T(lang, "assistant-outbound.larkcli_cross_channel_thread_unsupported"),
			}, nil
		}
	}
	if c == nil || c.runner == nil {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_installed"),
		}, nil
	}
	if c.outboundChatExcluded(ctx, precheckIdentity, target) {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_chat_excluded"),
		}, nil
	}
	if useReply {
		if failRes := c.verifyReplyTarget(ctx, lang, precheckIdentity, target, replyTo); failRes != nil {
			return *failRes, nil
		}
	}
	if isBotInvite {
		if failRes := c.inviteBotForApprovedSend(ctx, lang, target); failRes != nil {
			return *failRes, nil
		}
	}

	sendText := c.resolveOutboundTextMentions(ctx, sendIdentity, target, req.Text, req.Mentions)

	var (
		raw json.RawMessage
		err error
	)
	if useReply {
		raw, err = c.runner.ReplyTextAs(ctx, sendIdentity, replyTo, sendText, requestKey, req.ReplyInThread)
	} else {
		raw, err = c.runner.SendTextAs(ctx, sendIdentity, target, sendText, requestKey)
	}
	if err != nil {
		if sendIdentity == "bot" && adapter.KindOf(err) == adapter.KindBotNotInChat {
			c.runner.InvalidateChatCache(target)
		}
		return mapOutboundSendError(lang, err), nil
	}
	ref := proto.CleanMessageRef(adapter.SentMessageID(raw))
	if useReply && ref == replyTo {
		// Never record the parent message id as the newly created reply's ref.
		ref = ""
	}
	return connectorwire.OutboundSendResult{
		Outcome:      connectorwire.OutboundOutcomeSent,
		MessageRef:   ref,
		RecallAction: recallActionMessageSend,
		Target: map[string]string{
			"chat":     target,
			"identity": sendIdentity,
		},
	}, nil
}

func (c *Connector) prepareBotInvite(ctx context.Context, auth adapter.AuthStatus, authErr error, target string, botScope connectorwire.OutboundChatScope) (cli.ChatInviteMeta, bool, bool) {
	if c == nil || c.runner == nil || authErr != nil {
		return cli.ChatInviteMeta{}, false, false
	}
	if botScope == connectorwire.OutboundChatScopeOwnerDM || botScope == connectorwire.OutboundChatScopeBotDM {
		return cli.ChatInviteMeta{}, false, false
	}
	if !auth.LoggedIn || auth.Expired || !cli.ValidAppID(auth.AppID) || !cli.HasChatMembersWriteScope(auth.GrantedScopes) {
		return cli.ChatInviteMeta{}, false, false
	}
	lookupCtx, cancel := context.WithTimeout(ctx, prepareChatMembersTimeout)
	defer cancel()
	meta, err := c.runner.GetChatInviteMetaAsUser(lookupCtx, target)
	if err != nil {
		return cli.ChatInviteMeta{}, false, false
	}
	if c.replyChatExcluded(target, "", meta.ChatMode()) {
		return meta, false, true
	}
	if !cli.CanOfferBotInvite(meta, auth.LoggedIn, auth.Expired, auth.AppID, auth.OpenID, auth.GrantedScopes) {
		return meta, false, false
	}
	return meta, true, false
}

func (c *Connector) inviteBotForApprovedSend(ctx context.Context, lang i18n.Lang, target string) *connectorwire.OutboundSendResult {
	auth, authErr := c.runner.FreshAuthStatus(ctx)
	if authErr != nil {
		res := mapOutboundInviteError(lang, authErr)
		return &res
	}
	if !auth.LoggedIn || auth.Expired {
		return &connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_signed_in"),
		}
	}
	if !cli.ValidAppID(auth.AppID) {
		return &connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.bot_invite_failed"),
		}
	}
	if !cli.HasChatMembersWriteScope(auth.GrantedScopes) {
		return &connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_missing_permission"),
		}
	}
	meta, metaErr := c.runner.GetChatInviteMetaAsUser(ctx, target)
	if metaErr != nil {
		res := mapOutboundInviteError(lang, metaErr)
		return &res
	}
	if c.replyChatExcluded(target, "", meta.ChatMode()) {
		return &connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_chat_excluded"),
		}
	}
	if !cli.CanOfferBotInvite(meta, auth.LoggedIn, auth.Expired, auth.AppID, auth.OpenID, auth.GrantedScopes) {
		return &connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.bot_invite_failed"),
		}
	}
	if err := c.runner.AddChatBotAsUser(ctx, target, auth.AppID); err != nil {
		res := mapOutboundInviteError(lang, err)
		return &res
	}
	c.runner.InvalidateChatCache(target)
	return nil
}

func (c *Connector) confirmBotAbsentInChat(ctx context.Context, auth adapter.AuthStatus, target string) bool {
	if c == nil || c.runner == nil {
		return false
	}
	lookupCtx, cancel := context.WithTimeout(ctx, prepareChatMembersTimeout)
	defer cancel()

	botOpenID := ""
	if auth.AppID != "" {
		c.inboxMu.Lock()
		if c.inboxBotAppID == auth.AppID {
			botOpenID = c.inboxBotOpenID
		}
		c.inboxMu.Unlock()
	}
	if botOpenID == "" {
		id, err := c.runner.BotOpenID(lookupCtx)
		if err != nil || !adapter.ValidOpenID(id) {
			return false
		}
		botOpenID = id
		if auth.AppID != "" {
			c.inboxMu.Lock()
			c.inboxBotAppID, c.inboxBotOpenID = auth.AppID, id
			c.inboxMu.Unlock()
		}
	}
	bots, err := c.runner.ChatBotOpenIDsAs(lookupCtx, "user", target)
	if err != nil {
		return false
	}
	return !slices.Contains(bots, botOpenID)
}

func (c *Connector) outboundChatExcluded(ctx context.Context, identity, target string) bool {
	c.inboxMu.Lock()
	invalid := c.managedInboxVisibilityInvalid
	_, listed := c.inboxExcludeChats[target]
	_, managedListed := c.managedInboxExcludeChats[target]
	allDirect := c.inboxExcludeDirectChats || c.managedInboxExcludeDirectChats
	c.inboxMu.Unlock()
	if invalid || listed || managedListed {
		return true
	}
	if !allDirect {
		return false
	}
	if c.runner == nil {
		return true
	}
	chat, err := c.runner.GetChatAs(ctx, identity, target)
	if err != nil && identity != "user" {
		chat, err = c.runner.GetChat(ctx, target)
	}
	if err != nil {
		return true
	}
	// Re-acquire inboxMu after external CLI calls to close any TOCTOU window
	// if visibility controls changed concurrently.
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return c.replyChatExcludedLocked(target, chat.ChatType, chat.ChatMode)
}

func (c *Connector) knownReplyMessageChat(replyTo string) (chatID string, excluded bool, ok bool) {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	var (
		matchedChat string
		matched     bool
	)
	for thread, thing := range c.inboxThings {
		if releaseMessageID(strings.TrimSpace(thing.Last)) != releaseMessageID(replyTo) {
			continue
		}
		cid, valid := chatIDFromThread(thread)
		if !valid || cid == "" {
			return "", true, true
		}
		_, listed := c.inboxExcludeChats[cid]
		_, managedListed := c.managedInboxExcludeChats[cid]
		if c.managedInboxVisibilityInvalid || listed || managedListed || c.replyThingExcludedLocked(thing) {
			return "", true, true
		}
		if matched && matchedChat != cid {
			return "", true, true
		}
		matchedChat = cid
		matched = true
	}
	if !matched {
		return "", false, false
	}
	return matchedChat, false, true
}

// MessageChat resolves the owning chat_id of a Lark message ID ("om_...") under
// an explicit identity ("bot" or "user"). Unlike PrepareOutbound's manual-card
// fallback, it is strictly fail-closed: missing scopes without a readable
// fallback, missing messages, invalid IDs, visibility-excluded chats (including
// DirectChats exclusions), and lookup errors never succeed.
func (c *Connector) MessageChat(ctx context.Context, identity, messageID string) (string, bool, error) {
	if identity != "bot" && identity != "user" {
		return "", false, adapter.ErrInvalidIdentity
	}
	messageID = strings.TrimSpace(messageID)
	if !validLarkReplyMessageID(messageID) {
		return "", false, adapter.ErrInvalidMessageID
	}
	if c == nil || c.runner == nil {
		return "", false, &adapter.Error{Kind: adapter.KindNotInstalled}
	}
	if knownChat, excluded, ok := c.knownReplyMessageChat(messageID); ok {
		if excluded || !validChatID(knownChat) {
			return "", false, nil
		}
		return knownChat, true, nil
	}
	lookupIdentity := identity
	chatID, found, err := c.runner.MessageChatIDAs(ctx, identity, messageID)
	if err != nil {
		if identity == "bot" && errors.Is(err, adapter.ErrMessageReadScopeMissing) {
			lookupIdentity = "user"
			chatID, found, err = c.runner.MessageChatIDAs(ctx, "user", messageID)
		}
		if err != nil {
			return "", false, err
		}
	}
	chatID = strings.TrimSpace(chatID)
	if !found || !validChatID(chatID) {
		return "", false, nil
	}
	if c.outboundChatExcluded(ctx, lookupIdentity, chatID) {
		return "", false, nil
	}
	return chatID, true, nil
}

func (c *Connector) knownReplyMessage(replyTo string) (chatID, preview string, ok bool) {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	for thread, thing := range c.inboxThings {
		if releaseMessageID(strings.TrimSpace(thing.Last)) != releaseMessageID(replyTo) {
			continue
		}
		if cid, valid := chatIDFromThread(thread); valid && cid != "" {
			if c.replyThingExcludedLocked(thing) {
				return cid, "", true
			}
			return cid, formatLarkReplyPreviewText(thing.Sender, thing.Preview), true
		}
	}
	return "", "", false
}

func formatLarkReplyPreviewText(sender, body string) string {
	body = strings.Join(strings.Fields(strings.TrimSpace(body)), " ")
	if body == "" {
		return ""
	}
	sender = strings.Join(strings.Fields(strings.TrimSpace(sender)), " ")
	out := body
	if sender != "" {
		out = sender + ": " + body
	}
	runes := []rune(out)
	if len(runes) > 160 {
		return string(runes[:160]) + "…"
	}
	return out
}

func formatLarkMessagePreview(msg adapter.Message) string {
	if msg.Deleted || len(msg.Content) == 0 {
		return ""
	}
	text := strings.TrimSpace(conversationText(msg.Content))
	if text == "" {
		return ""
	}
	// Do not surface raw opaque JSON payloads from non-text message types.
	if strings.HasPrefix(text, "{") && strings.HasSuffix(text, "}") && msg.MsgType != "" && msg.MsgType != "text" {
		return ""
	}
	return formatLarkReplyPreviewText(msg.Sender.Name, text)
}

// verifyReplyTarget verifies that replyTo belongs to target via in-memory
// inboxThings or read-only `im +messages-mget` before invoking ReplyTextAs.
func (c *Connector) verifyReplyTarget(ctx context.Context, lang i18n.Lang, identity, target, replyTo string) *connectorwire.OutboundSendResult {
	_, _, failRes := c.verifyAndPreviewReplyTarget(ctx, lang, identity, target, replyTo)
	return failRes
}

type replyMessageLookup struct {
	msg   adapter.Message
	found bool
	err   error
}

// verifyAndPreviewReplyTarget verifies that replyTo belongs to target via
// in-memory inboxThings or read-only `im +messages-mget`, returning a concise
// preview when verified.
//
// Fail-closed rules:
//   - Cross-chat mismatches, missing messages, pure forbidden/permission_denied
//     responses, and unclassified errors always fail closed (zero writes).
//   - For identity == "user", auth/login/expired/missing-scope errors always
//     fail closed (never fail open).
//   - Only for identity == "bot", when bot lookup specifically fails with
//     adapter.ErrMessageReadScopeMissing AND the fallback user lookup also lacks
//     user read capability (KindNotLoggedIn, KindExpired, KindUnsupportedVersion,
//     or ErrMessageReadScopeMissing), may a bot-only setup proceed once target
//     itself has passed chat-ID and visibility checks (confirmedSameChat=false).
func (c *Connector) verifyAndPreviewReplyTarget(ctx context.Context, lang i18n.Lang, identity, target, replyTo string) (preview string, confirmedSameChat bool, failRes *connectorwire.OutboundSendResult) {
	return c.verifyAndPreviewReplyTargetWithCache(ctx, lang, identity, target, replyTo, nil)
}

func (c *Connector) verifyAndPreviewReplyTargetWithCache(ctx context.Context, lang i18n.Lang, identity, target, replyTo string, cache map[string]replyMessageLookup) (preview string, confirmedSameChat bool, failRes *connectorwire.OutboundSendResult) {
	refuse := func(reason string) (string, bool, *connectorwire.OutboundSendResult) {
		return "", false, &connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  reason,
		}
	}
	unavailable := func(reason string) (string, bool, *connectorwire.OutboundSendResult) {
		return "", false, &connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  reason,
		}
	}

	if knownChat, knownPreview, ok := c.knownReplyMessage(replyTo); ok {
		if knownChat != target {
			return refuse(i18n.T(lang, "assistant-outbound.larkcli_reply_target_mismatch"))
		}
		return knownPreview, true, nil
	}

	fetchMessage := func(ident string) (adapter.Message, bool, error) {
		if cache != nil {
			if cached, ok := cache[ident]; ok {
				return cached.msg, cached.found, cached.err
			}
		}
		msg, found, err := c.runner.MessageAs(ctx, ident, replyTo)
		if cache != nil {
			cache[ident] = replyMessageLookup{msg: msg, found: found, err: err}
		}
		return msg, found, err
	}

	msg, found, err := fetchMessage(identity)
	if err != nil {
		if identity == "bot" && errors.Is(err, adapter.ErrMessageReadScopeMissing) {
			userMsg, userFound, userErr := fetchMessage("user")
			if userErr == nil {
				if !userFound || userMsg.ChatID != target {
					return refuse(i18n.T(lang, "assistant-outbound.larkcli_reply_target_mismatch"))
				}
				return formatLarkMessagePreview(userMsg), true, nil
			}
			if errors.Is(userErr, adapter.ErrMessageReadScopeMissing) ||
				adapter.KindOf(userErr) == adapter.KindNotLoggedIn ||
				adapter.KindOf(userErr) == adapter.KindExpired ||
				adapter.KindOf(userErr) == adapter.KindUnsupportedVersion {
				return "", false, nil
			}
			err = userErr
		}
		switch adapter.KindOf(err) {
		case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
			return unavailable(i18n.T(lang, "assistant-outbound.larkcli_not_installed"))
		case adapter.KindNotLoggedIn, adapter.KindExpired:
			return unavailable(i18n.T(lang, "assistant-outbound.larkcli_not_signed_in"))
		case adapter.KindRateLimited:
			return unavailable(i18n.T(lang, "assistant-outbound.larkcli_unavailable"))
		case adapter.KindBotNotInChat:
			if identity == "bot" {
				c.runner.InvalidateChatCache(target)
			}
			return refuse(i18n.T(lang, "assistant-outbound.bot_not_in_chat"))
		case adapter.KindMissingPermission:
			return refuse(i18n.T(lang, "assistant-outbound.larkcli_missing_permission"))
		default:
			return refuse(i18n.T(lang, "assistant-outbound.larkcli_reply_target_mismatch"))
		}
	}
	if !found || msg.ChatID != target {
		return refuse(i18n.T(lang, "assistant-outbound.larkcli_reply_target_mismatch"))
	}
	return formatLarkMessagePreview(msg), true, nil
}

func (c *Connector) inboxChatTitleLocked(chatID string) string {
	prefix := "larkcli:chat:" + chatID
	if thing, ok := c.inboxThings[prefix]; ok && !c.replyThingExcludedLocked(thing) {
		if title := strings.TrimSpace(thing.Title); title != "" && title != chatID {
			return title
		}
	}
	var (
		bestTitle  string
		bestAt     time.Time
		bestThread string
	)
	for thread, thing := range c.inboxThings {
		if !strings.HasPrefix(thread, prefix+":thread:") || c.replyThingExcludedLocked(thing) {
			continue
		}
		title := strings.TrimSpace(thing.Title)
		if title == "" || title == chatID {
			continue
		}
		if bestTitle == "" || thing.At.After(bestAt) || (thing.At.Equal(bestAt) && thread < bestThread) {
			bestTitle, bestAt, bestThread = title, thing.At, thread
		}
	}
	return bestTitle
}

func outboundScopeDetail(lang i18n.Lang, scope connectorwire.OutboundChatScope, name string) string {
	switch scope {
	case connectorwire.OutboundChatScopeGroup:
		if name != "" {
			return i18n.T(lang, "assistant-outbound.scope_group", i18n.Args{"name": name})
		}
		return i18n.T(lang, "assistant-outbound.scope_group_unnamed")
	case connectorwire.OutboundChatScopeOwnerDM:
		if name != "" {
			return i18n.T(lang, "assistant-outbound.scope_owner_dm", i18n.Args{"name": name})
		}
		return i18n.T(lang, "assistant-outbound.scope_owner_dm_unnamed")
	case connectorwire.OutboundChatScopeBotDM:
		if name != "" {
			return i18n.T(lang, "assistant-outbound.scope_bot_dm", i18n.Args{"name": name})
		}
		return i18n.T(lang, "assistant-outbound.scope_bot_dm_unnamed")
	default:
		return ""
	}
}

func outboundBotUnavailableReason(lang i18n.Lang, err error, scope connectorwire.OutboundChatScope) string {
	switch adapter.KindOf(err) {
	case adapter.KindBotNotInChat:
		if scope == connectorwire.OutboundChatScopeOwnerDM {
			return i18n.T(lang, "assistant-outbound.bot_not_in_dm")
		}
		return i18n.T(lang, "assistant-outbound.bot_not_in_chat")
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return i18n.T(lang, "assistant-outbound.larkcli_not_installed")
	case adapter.KindMissingPermission:
		return i18n.T(lang, "assistant-outbound.larkcli_missing_permission")
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return i18n.T(lang, "assistant-outbound.larkcli_not_signed_in")
	default:
		return i18n.T(lang, "assistant-outbound.larkcli_unavailable")
	}
}

func outboundUserUnavailableReason(lang i18n.Lang, err error) string {
	switch adapter.KindOf(err) {
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return i18n.T(lang, "assistant-outbound.larkcli_not_installed")
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return i18n.T(lang, "assistant-outbound.larkcli_not_signed_in")
	case adapter.KindMissingPermission:
		return i18n.T(lang, "assistant-outbound.larkcli_missing_permission")
	default:
		return i18n.T(lang, "assistant-outbound.larkcli_unavailable")
	}
}

func mapOutboundInviteError(lang i18n.Lang, err error) connectorwire.OutboundSendResult {
	switch {
	case errors.Is(err, adapter.ErrBotInvitePendingApproval):
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.bot_invite_pending_approval"),
		}
	case errors.Is(err, adapter.ErrBotInviteRejected), errors.Is(err, adapter.ErrInvalidAppID):
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.bot_invite_failed"),
		}
	}
	switch adapter.KindOf(err) {
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_installed"),
		}
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_signed_in"),
		}
	case adapter.KindRateLimited, adapter.KindTimeout:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.bot_invite_failed"),
		}
	case adapter.KindMissingPermission:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_missing_permission"),
		}
	default:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.bot_invite_failed"),
		}
	}
}

func mapOutboundSendError(lang i18n.Lang, err error) connectorwire.OutboundSendResult {
	switch adapter.KindOf(err) {
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_installed"),
		}
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_signed_in"),
		}
	case adapter.KindRateLimited:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}
	case adapter.KindBotNotInChat:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.bot_not_in_chat"),
		}
	case adapter.KindMissingPermission:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_missing_permission"),
		}
	case adapter.KindTimeout:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnknown,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}
	default:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnknown,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}
	}
}

// isLarkCLIAtTagRef reports whether ref can be rendered natively as a lark-cli
// <at user_id="..."> XML tag ("all" or an Open Platform "ou_..." open_id).
// Pure numeric user IDs, whitespace-padded refs, and other non-open_id refs
// cannot be emitted as <at> tags and degrade to plain text on lark-cli.
func isLarkCLIAtTagRef(ref string) bool {
	if isAllMentionRef(ref) {
		return true
	}
	return adapter.ValidOpenID(ref)
}

func sanitizeLarkCLIMentionLabel(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(clean)
	if len(runes) > 80 {
		return string(runes[:80]) + "…"
	}
	return clean
}

func formatLarkCLIMentionHintList(labels []string) string {
	const maxListed = 4
	if len(labels) <= maxListed {
		return strings.Join(labels, ", ")
	}
	return strings.Join(labels[:3], ", ") + fmt.Sprintf(" +%d", len(labels)-3)
}

func appendLarkCLIHint(existing, addition string) string {
	existing = strings.TrimSpace(existing)
	addition = strings.TrimSpace(addition)
	if addition == "" {
		return existing
	}
	if existing == "" {
		return addition
	}
	if strings.Contains(existing, addition) {
		return existing
	}
	return existing + " " + addition
}
