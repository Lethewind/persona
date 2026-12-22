package outboundvoice

import (
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// GroupBotPrefix keeps the existing grant channel, but binds the prepared sender
// separately from the CLI's "bot". Never route a stale choice to the other bot.
const GroupBotPrefix = "bot:builtin:"

func IsGroupBotKey(key proto.SenderKey) bool {
	binding, ok := strings.CutPrefix(string(key), "larkcli:"+GroupBotPrefix)
	if !ok || len(binding) != 32 {
		return false
	}
	_, err := hex.DecodeString(binding)
	return err == nil
}

// GroupBotRequest is limited to a native group address without an account override.
func GroupBotRequest(channel, target, account, reply string, thread bool) bool {
	return (channel == "larkcli" || channel == "lark") && ValidMessageChat(target) && account == "" &&
		(reply == "" && !thread || ValidLarkReplyMessageID(reply))
}

// StandingBotOption admits only the trusted, filtered prepare result. The paired
// bot requires an exact grant and confirms the reply's chat on prepare and send.
// The CLI still uses its own separate message lookup.
func StandingBotOption(opts []assistantwire.InboxOutboundOption, target, grantTarget string) *assistantwire.InboxOutboundOption {
	if len(opts) == 1 && IsGroupBotKey(opts[0].Key) {
		o := &opts[0]
		if !o.Disabled && o.Connector == "larkcli" && string(o.Key) == o.Connector+":"+o.OptionKey &&
			o.Identity == connectorwire.OutboundIdentityBot && o.ChatScope == connectorwire.OutboundChatScopeGroup &&
			ValidMessageChat(target) && grantTarget == target && o.DispatchTarget == target && o.ResolvedTarget == target {
			return o
		}
		return nil
	}
	o, scopeOK := CompositeBotOption(opts, target)
	if !scopeOK {
		return nil
	}
	return o
}

// PreparedSendParams copies only the selected, frozen route into the dispatch request.
func PreparedSendParams(chosen assistantwire.InboxOutboundOption, key, channel, target, text string, mentions []connectorwire.OutboundMention, reply string, thread bool, account string) assistantwire.InboxOutboundSendParams {
	return assistantwire.InboxOutboundSendParams{
		Connector: chosen.Connector, OptionKey: chosen.OptionKey, RequestKey: key,
		Channel: channel, Target: target, ResolvedTarget: chosen.ResolvedTarget,
		Text: text, Mentions: mentions, ReplyTo: reply, ReplyInThread: thread,
		AccountScope: account, ChatScope: chosen.ChatScope,
	}
}

// ValidMessageChat reports whether target is a valid Feishu/Lark oc_ chat identifier.
func ValidMessageChat(target string) bool {
	if !strings.HasPrefix(target, "oc_") || len(target) < 4 || len(target) > 200 {
		return false
	}
	for _, ch := range target[3:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_') {
			return false
		}
	}
	return true
}

// ValidOutboundChannel validates an outbound connector/channel identifier.
func ValidOutboundChannel(channel string) bool {
	if channel == "" || len(channel) > 64 || !utf8.ValidString(channel) || strings.TrimSpace(channel) != channel {
		return false
	}
	if strings.Contains(channel, "..") {
		return false
	}
	for i := 0; i < len(channel); i++ {
		c := channel[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '.' && c != '_' && c != ':' && c != '-' {
			return false
		}
	}
	return true
}

// ValidOutboundToken validates a single-token outbound identifier (target, reply_to, source_account).
func ValidOutboundToken(raw string, maxBytes int) bool {
	if raw == "" || len(raw) > maxBytes || !utf8.ValidString(raw) || strings.TrimSpace(raw) != raw {
		return false
	}
	if raw == "." || raw == ".." || strings.Contains(raw, "..") || strings.HasPrefix(raw, "-") {
		return false
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) ||
			unicode.IsSpace(r) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			return false
		}
		switch r {
		case '/', '\\', '?', '#', '%', '*', '<', '>', '"', '\'', '`', '{', '}', '[', ']', '|', ';', '&', '$', '!':
			return false
		}
	}
	return true
}

// ValidOutboundTarget validates an outbound chat or recipient target identifier.
func ValidOutboundTarget(target string) bool {
	if !ValidOutboundToken(target, 200) {
		return false
	}
	if strings.HasPrefix(target, "oc_") {
		return ValidMessageChat(target)
	}
	return true
}

// MessageTarget is the oc_ chat a lark-cli thread ("larkcli:chat:<chat>[:<more>]") names; "" when thread is not one or
// the chat is not a valid oc_ identifier.
func MessageTarget(thread string) string {
	if !strings.HasPrefix(thread, "larkcli:chat:") {
		return ""
	}
	target, _, _ := strings.Cut(strings.TrimPrefix(thread, "larkcli:chat:"), ":")
	if !ValidMessageChat(target) {
		return ""
	}
	return target
}

// LarkChatFeed is the chat a Lark thread names: "chat:<feed>", "chat:<account>:<feed>" (the assistant's migratedThread).
func LarkChatFeed(thread string) (string, bool) {
	rest, ok := strings.CutPrefix(thread, "chat:")
	if !ok || rest == "" {
		return "", false
	}
	if _, feed, two := strings.Cut(rest, ":"); two {
		return feed, feed != ""
	}
	return rest, true
}

// IsBotInviteOption reports whether opt requires explicitly inviting the bot
// into the target chat before sending. Bot-invite options must never be
// auto-selected as a default sender, offered for standing rules, or approved
// autonomously.
func IsBotInviteOption(opt assistantwire.InboxOutboundOption) bool {
	return strings.EqualFold(strings.TrimSpace(opt.OptionKey), "bot_invite") || proto.IsBotInviteSenderKey(opt.Key)
}

// AllowsBotInviteDispatch reports whether an approval kind represents an
// explicit human-reviewed approval that may execute a membership-mutating
// bot_invite option. Autonomous sends, standing authorizations, composite
// one-shot grants, and agent_communication delegations are always rejected.
func AllowsBotInviteDispatch(approvalKind string) bool {
	switch strings.TrimSpace(approvalKind) {
	case "card", "user_direct":
		return true
	default:
		return false
	}
}

// ChooseDefaultSender selects the initial DefaultSender for an approval card without ever
// auto-promoting to a personal ("user") identity or a membership-mutating bot_invite option
// when the preferred sender is disabled or absent.
func ChooseDefaultSender(options []assistantwire.InboxOutboundOption, preferredChannel, preferredIdentity string) proto.SenderKey {
	if len(options) == 0 {
		return ""
	}
	for _, opt := range options {
		if IsBotInviteOption(opt) {
			continue
		}
		if opt.Connector == preferredChannel && opt.OptionKey == preferredIdentity && string(opt.Identity) == preferredIdentity {
			return opt.Key
		}
	}
	if preferredIdentity == "bot" {
		for _, opt := range options {
			if IsBotInviteOption(opt) {
				continue
			}
			if opt.Identity == connectorwire.OutboundIdentityBot {
				return opt.Key
			}
		}
	}
	return ""
}

// ChooseMessageSendDefaultSender selects the initial DefaultSender for a message_send approval card
// without auto-promoting to personal identity or bot_invite, picking cross-target options, or dropping reply_to.
func ChooseMessageSendDefaultSender(options []assistantwire.InboxOutboundOption, channel, target, replyTo, sourceAccount, preferredIdentity string) proto.SenderKey {
	if len(options) == 0 || sourceAccount != "" {
		return ""
	}
	if channel != "larkcli" && !ValidMessageChat(target) {
		return ""
	}
	eligible := func(opt assistantwire.InboxOutboundOption) bool {
		if IsBotInviteOption(opt) {
			return false
		}
		if opt.DispatchTarget != "" && opt.DispatchTarget != target {
			return false
		}
		if replyTo != "" && !OptionSupportsNativeReply(opt, target, replyTo) {
			return false
		}
		if opt.Disabled && (!ValidMessageChat(target) || opt.Connector != channel) {
			return false
		}
		return true
	}
	for _, opt := range options {
		if eligible(opt) && opt.Connector == channel && opt.OptionKey == preferredIdentity && string(opt.Identity) == preferredIdentity {
			return opt.Key
		}
	}
	if preferredIdentity == "bot" {
		for _, opt := range options {
			if eligible(opt) && opt.Identity == connectorwire.OutboundIdentityBot {
				return opt.Key
			}
		}
	}
	return ""
}

const maxChatTitleRunes = 120

// ValidLarkReplyMessageID reports whether id is a valid Feishu/Lark om_ message identifier.
func ValidLarkReplyMessageID(id string) bool {
	if !strings.HasPrefix(id, "om_") || len(id) <= 3 || len(id) > 200 {
		return false
	}
	for i := 3; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// HasVerifiedName reports whether opt carries a display name distinct from raw target IDs.
func HasVerifiedName(opt assistantwire.InboxOutboundOption, rawTarget string, sanitize func(string, int) string) bool {
	name := sanitize(opt.ResolvedName, maxChatTitleRunes)
	if name == "" {
		return false
	}
	rawTrim := strings.TrimSpace(rawTarget)
	dispTrim := strings.TrimSpace(opt.DispatchTarget)
	resTrim := strings.TrimSpace(opt.ResolvedTarget)
	if (rawTrim != "" && strings.EqualFold(name, rawTrim)) ||
		(dispTrim != "" && strings.EqualFold(name, dispTrim)) ||
		(resTrim != "" && strings.EqualFold(name, resTrim)) {
		return false
	}
	return true
}

// OptionSupportsNativeReply reports whether opt can natively reply to replyTo in rawTarget.
func OptionSupportsNativeReply(opt assistantwire.InboxOutboundOption, rawTarget, replyTo string) bool {
	if opt.Disabled || replyTo == "" {
		return false
	}
	if opt.DispatchTarget != "" && opt.DispatchTarget != rawTarget {
		return false
	}
	if opt.Connector == "larkcli" {
		return ValidLarkReplyMessageID(replyTo)
	}
	return true
}

// FirstDisabledReason returns the first sanitized unavailable reason, preferring preferredChannel.
func FirstDisabledReason(options []assistantwire.InboxOutboundOption, preferredChannel string, sanitize func(string, int) string) string {
	for _, opt := range options {
		if opt.Disabled && opt.Connector == preferredChannel {
			if reason := sanitize(opt.UnavailableReason, 240); reason != "" {
				return reason
			}
		}
	}
	for _, opt := range options {
		if opt.Disabled {
			if reason := sanitize(opt.UnavailableReason, 240); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// ToProtoSenderOptions converts prepared inbox outbound options into card SenderOptions.
func ToProtoSenderOptions(options []assistantwire.InboxOutboundOption, sanitize func(string, int) string) []proto.SenderOption {
	if len(options) == 0 {
		return nil
	}
	out := make([]proto.SenderOption, len(options))
	for i, opt := range options {
		out[i] = proto.SenderOption{
			Key:               opt.Key,
			Label:             sanitize(opt.Label, 80),
			Detail:            sanitize(opt.Detail, 160),
			Connector:         opt.Connector,
			Identity:          proto.OutboundIdentity(opt.Identity),
			ChatScope:         proto.OutboundChatScope(opt.ChatScope),
			Disabled:          opt.Disabled,
			UnavailableReason: sanitize(opt.UnavailableReason, 200),
			Hint:              sanitize(opt.Hint, 200),
		}
	}
	return out
}

// PrimaryOption selects the primary display option matching defaultSender (preferring enabled options).
func PrimaryOption(options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey) *assistantwire.InboxOutboundOption {
	if len(options) == 0 {
		return nil
	}
	if defaultSender != "" {
		for i := range options {
			if options[i].Key == defaultSender && !options[i].Disabled {
				return &options[i]
			}
		}
	}
	for i := range options {
		if !options[i].Disabled {
			return &options[i]
		}
	}
	if defaultSender != "" {
		for i := range options {
			if options[i].Key == defaultSender {
				return &options[i]
			}
		}
	}
	return &options[0]
}

// ChatTitle returns the best sanitized resolved chat title from prepared outbound options.
func ChatTitle(options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, sanitize func(string, int) string) string {
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender && !opt.Disabled {
				if title := sanitize(opt.ResolvedName, maxChatTitleRunes); title != "" {
					return title
				}
				break
			}
		}
	}
	for _, opt := range options {
		if !opt.Disabled {
			if title := sanitize(opt.ResolvedName, maxChatTitleRunes); title != "" {
				return title
			}
		}
	}
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender {
				if title := sanitize(opt.ResolvedName, maxChatTitleRunes); title != "" {
					return title
				}
				break
			}
		}
	}
	for _, opt := range options {
		if title := sanitize(opt.ResolvedName, maxChatTitleRunes); title != "" {
			return title
		}
	}
	return ""
}

// ScopeDisplay formats the localized chat-scope label for an outbound approval card.
func ScopeDisplay(l i18n.Lang, options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, title string, sanitize func(string, int) string) string {
	primary := PrimaryOption(options, defaultSender)
	if primary == nil {
		return ""
	}
	if detail := sanitize(primary.Detail, 160); detail != "" {
		return detail
	}
	name := sanitize(primary.ResolvedName, maxChatTitleRunes)
	if name == "" {
		name = sanitize(title, maxChatTitleRunes)
	}
	switch primary.ChatScope {
	case connectorwire.OutboundChatScopeGroup:
		if name != "" {
			return i18n.T(l, "assistant-outbound.scope_group", i18n.Args{"name": name})
		}
		return i18n.T(l, "assistant-outbound.scope_group_unnamed")
	case connectorwire.OutboundChatScopeOwnerDM:
		if name != "" {
			return i18n.T(l, "assistant-outbound.scope_owner_dm", i18n.Args{"name": name})
		}
		return i18n.T(l, "assistant-outbound.scope_owner_dm_unnamed")
	case connectorwire.OutboundChatScopeBotDM:
		if name != "" {
			return i18n.T(l, "assistant-outbound.scope_bot_dm", i18n.Args{"name": name})
		}
		return i18n.T(l, "assistant-outbound.scope_bot_dm_unnamed")
	default:
		return ""
	}
}

// SenderDisplay formats the localized sender summary line for an outbound approval card.
func SenderDisplay(l i18n.Lang, options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, fallbackIdentity string, sanitize func(string, int) string) string {
	if len(options) == 0 {
		return i18n.T(l, "assistant-outbound."+fallbackIdentity)
	}
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender && !opt.Disabled {
				if label := sanitize(opt.Label, 80); label != "" {
					return label
				}
				if opt.Identity.Valid() {
					return i18n.T(l, "assistant-outbound."+string(opt.Identity))
				}
			}
		}
	}
	hasEnabledUser := false
	hasEnabledBot := false
	for _, opt := range options {
		if opt.Disabled {
			continue
		}
		if opt.Identity == connectorwire.OutboundIdentityUser {
			hasEnabledUser = true
		} else if opt.Identity == connectorwire.OutboundIdentityBot {
			hasEnabledBot = true
		}
	}
	if hasEnabledUser && !hasEnabledBot {
		return i18n.T(l, "assistant-outbound.sender_choose_user")
	}
	return i18n.T(l, "assistant-outbound.sender_choose")
}

// ChannelFamily maps channel aliases onto their canonical messaging family.
func ChannelFamily(channel string) string {
	switch strings.TrimSpace(channel) {
	case "larkcli", "lark":
		return "lark"
	default:
		return strings.TrimSpace(channel)
	}
}

// VisibilityApplies reports whether an InboxVisibilityConfig applies to channel or connectorID.
func VisibilityApplies(cfg *assistantwire.InboxVisibilityConfig, channel, connectorID string) bool {
	if cfg == nil || (!cfg.DirectChats && len(cfg.Chats) == 0) {
		return false
	}
	return (channel != "" && cfg.AppliesTo(channel)) || (connectorID != "" && cfg.AppliesTo(connectorID))
}

// AnyAliasExcludedByChats reports whether any target alias or prepared option is excluded by cfg.Chats.
func AnyAliasExcludedByChats(cfg *assistantwire.InboxVisibilityConfig, channel, rawTarget string, canonicalTargets []string, options []assistantwire.InboxOutboundOption) bool {
	if cfg == nil || len(cfg.Chats) == 0 {
		return false
	}
	matchesChat := func(id string) bool {
		if id == "" {
			return false
		}
		for _, excluded := range cfg.Chats {
			if strings.TrimSpace(excluded) == id {
				return true
			}
		}
		return false
	}
	channelApplies := VisibilityApplies(cfg, channel, "")
	if channelApplies && matchesChat(rawTarget) {
		return true
	}
	anyOptionApplies := false
	for _, opt := range options {
		if !VisibilityApplies(cfg, channel, opt.Connector) {
			continue
		}
		anyOptionApplies = true
		if matchesChat(rawTarget) || matchesChat(opt.DispatchTarget) || matchesChat(opt.ResolvedTarget) {
			return true
		}
	}
	for _, ct := range canonicalTargets {
		if ct == "" {
			continue
		}
		applies := channelApplies || anyOptionApplies || (ChannelFamily(channel) == "lark" && VisibilityApplies(cfg, "larkcli", "lark"))
		if applies && matchesChat(ct) {
			return true
		}
	}
	return false
}

// AnyOptionReportsDM reports whether cfg excludes direct chats and any applicable prepared option reports a DM scope.
func AnyOptionReportsDM(cfg *assistantwire.InboxVisibilityConfig, channel string, options []assistantwire.InboxOutboundOption) bool {
	if cfg == nil || !cfg.DirectChats {
		return false
	}
	for _, opt := range options {
		if !VisibilityApplies(cfg, channel, opt.Connector) {
			continue
		}
		if opt.ChatScope == connectorwire.OutboundChatScopeOwnerDM || opt.ChatScope == connectorwire.OutboundChatScopeBotDM {
			return true
		}
	}
	return false
}

// TargetExcludedByVisibility reports whether an outbound target is excluded by cfg.Chats or DirectChats quarantine.
func TargetExcludedByVisibility(cfg *assistantwire.InboxVisibilityConfig, channel, connectorID, rawTarget, dispatchTarget, resolvedTarget string, scope connectorwire.OutboundChatScope) bool {
	if !VisibilityApplies(cfg, channel, connectorID) {
		return false
	}
	for _, excluded := range cfg.Chats {
		ex := strings.TrimSpace(excluded)
		if ex == "" {
			continue
		}
		if (rawTarget != "" && ex == rawTarget) ||
			(dispatchTarget != "" && ex == dispatchTarget) ||
			(resolvedTarget != "" && ex == resolvedTarget) {
			return true
		}
	}
	return cfg.DirectChats && scope != connectorwire.OutboundChatScopeGroup
}

// HasEnabledOption reports whether at least one prepared outbound sender option is enabled.
func HasEnabledOption(options []assistantwire.InboxOutboundOption) bool {
	for _, opt := range options {
		if !opt.Disabled {
			return true
		}
	}
	return false
}

const maxSelectedSenderKeyBytes = 200

// ValidSelectedSenderKey reports whether raw is a safe non-empty selected sender key.
func ValidSelectedSenderKey(raw proto.SenderKey) bool {
	s := string(raw)
	if s == "" || len(s) > maxSelectedSenderKeyBytes || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.IsSpace(r) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// OptionMatchesSourceAccount reports whether an outbound option key belongs to account.
func OptionMatchesSourceAccount(optionKey, account string) bool {
	if account == "" {
		return false
	}
	return optionKey == account || optionKey == "acct:"+account || strings.HasPrefix(optionKey, "acct:"+account+":")
}

// EnforceCrossChannelThreadGuard marks cross-connector options disabled when replying inside a thread/topic
// whose reply_to belongs to sourceChannel.
func EnforceCrossChannelThreadGuard(opts []assistantwire.InboxOutboundOption, sourceChannel string, replyInThread bool, lang i18n.Lang) {
	if !replyInThread || sourceChannel == "" {
		return
	}
	reason := i18n.T(lang, "assistant-outbound.larkcli_cross_channel_thread_unsupported")
	for i := range opts {
		if opts[i].Connector != sourceChannel && !opts[i].Disabled {
			opts[i].Disabled = true
			opts[i].UnavailableReason = reason
			opts[i].Hint = ""
		}
	}
}

// ChooseInboxDefaultSender picks an inbox item's default sender without silent auto-promotion.
func ChooseInboxDefaultSender(options []assistantwire.InboxOutboundOption, channel, sourceAccount, ownerIdentity string) proto.SenderKey {
	if len(options) == 0 {
		return ""
	}
	if channel == "larkcli" {
		return ChooseDefaultSender(options, "larkcli", ownerIdentity)
	}
	var sameConn []assistantwire.InboxOutboundOption
	for _, opt := range options {
		if opt.Connector == channel && !IsBotInviteOption(opt) {
			sameConn = append(sameConn, opt)
		}
	}
	if len(sameConn) == 0 {
		return ""
	}
	if sourceAccount != "" {
		var matched []assistantwire.InboxOutboundOption
		for _, opt := range sameConn {
			if OptionMatchesSourceAccount(opt.OptionKey, sourceAccount) {
				matched = append(matched, opt)
			}
		}
		if len(matched) == 1 {
			return matched[0].Key
		}
		return ""
	}
	if len(sameConn) == 1 {
		return sameConn[0].Key
	}
	return ""
}
