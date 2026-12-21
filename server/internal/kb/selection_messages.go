package kb

import (
	"strings"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// ChatFacts are what a source reports about a chat (kbwire.SourceChat, connectorwire.HistoryChat).
type ChatFacts struct {
	Source string // the knowledge base's source name (a connector id, or one of its archive sources)
	ID     string // the source's stable chat id (the per-item key)
	Kind   string // dm | group | bot | official | system; any other kind is outside the selection (Selected)
	// ChatDomain says the facts come from an IM/conversation chat source: a connector that declares the chat-history
	// capability (its history.chats speaks the closed chat-kind vocabulary) or a built-in chat module. For such a
	// source an empty or unrecognized Kind is normalized to group by EffectiveKind (fail closed, as the history
	// import always did). Non-chat archive sources (mail, issues, pull requests, subscriptions) leave it false, so
	// their own domain kinds stay outside the chat selection and keep the pre-selection full archive.
	ChatDomain bool
	// Bot: the other side is a bot (a dm with a bot, a group of bots), whatever the kind.
	Bot       bool
	Muted     bool
	Collapsed bool
	Done      bool
}

// ChatFactsOf are the facts of a chat as a daily batch lists it. The chat-domain flag is not known from the wire
// chat alone; Engine.Ingest sets it from the Source's optional ChatDomainSource interface.
func ChatFactsOf(source string, sc SourceChat) ChatFacts {
	return ChatFacts{Source: source, ID: sc.ID, Kind: sc.Kind, Bot: sc.Bot, Muted: sc.Muted, Collapsed: sc.Collapsed, Done: sc.Done}
}

// ChatDomainSource is implemented by a kb.Source whose archive batches are IM/conversation chats governed by the
// chat message rules. The knowledge component implements it on its connector source from the archives projection's
// history capability; sources that archive non-chat items (mail, issues, pull requests, subscriptions) do not.
type ChatDomainSource interface {
	ChatDomain() bool
}

// IsKnownChatKind reports whether kind is one of the five chat kinds the selection's kind rules know. The history
// protocol's connectorwire.HistoryKinds is the same closed vocabulary; kb keeps its own copy because the selection
// is the single evaluator every path goes through.
func IsKnownChatKind(kind string) bool {
	switch kind {
	case RuleDM, RuleGroup, RuleBot, RuleOfficial, ChatKindSystem:
		return true
	}
	return false
}

// NormalizeChatKind is the one kind rule daily ingestion and the history import share:
//   - a known chat kind passes through unchanged;
//   - an empty or unknown kind from a chat-domain source is normalized to group, so a connector that omits or
//     invents a kind cannot bypass the selection and flood the knowledge base (the group rule defaults off; the
//     personal mentions/mine rules still apply at their level);
//   - any other kind from a non-chat source (mail, issue, pr, subscription, …) is returned unchanged and stays
//     outside the chat selection, preserving the pre-selection behavior of archiving everything for text days.
func NormalizeChatKind(kind string, chatDomain bool) string {
	if IsKnownChatKind(kind) {
		return kind
	}
	if chatDomain {
		return RuleGroup
	}
	return kind
}

// EffectiveKind is the kind the rules match on: NormalizeChatKind with these facts' domain.
func (c ChatFacts) EffectiveKind() string {
	return NormalizeChatKind(c.Kind, c.ChatDomain)
}

// Selected says the selection decides about the chat: its kind is one the kind rules know (dm, group, bot,
// official, system), or it is a chat-domain fact whose unknown/empty kind NormalizeChatKind turns into group.
// A chat of any other kind from a non-chat source (mail, an issue, a pull request, a subscription) is kept as
// before the selection: everything, for text_days.
func (c ChatFacts) Selected() bool {
	return IsKnownChatKind(c.Kind) || c.ChatDomain
}

// MessageFacts are what a source reports about a message, and whether it is within a personal rule's context.
type MessageFacts struct {
	Mine         bool
	ReactedMine  bool // the owner placed an emoji reaction on this message
	Mentioned    bool // the owner by name
	MentionedAll bool // an @all: a mention only with include_all
	// SenderBot: the message's sender is a bot/app or an AI agent as the source reported it
	// (kbwire.SourceMessage.SenderType "bot" or "agent"). Empty/unreported and "user" are false: the
	// selection fails open so a source that does not report the class never drops a real person.
	SenderBot   bool
	NearMine    bool // within Selection.MineContext messages of one the owner sent
	NearMention bool // within Selection.MentionContext messages of one that mentions the owner
}

// SenderIsBot reports whether the source-reported sender class is an automated sender: the standard
// vocabulary is "bot" (a bot/app account) and "agent" (an AI agent), matched case- and
// surrounding-space-insensitively. Any other value — including "" (the source did not report it) and
// "user" — is false. This is the one normalization every SenderBot fact and history anchor
// re-judgement goes through.
func SenderIsBot(senderType kbwire.SourceSenderType) bool {
	switch kbwire.SourceSenderType(strings.ToLower(strings.TrimSpace(string(senderType)))) {
	case kbwire.SourceSenderBot, kbwire.SourceSenderAgent:
		return true
	default:
		return false
	}
}

// MessageFactsOf are a message's own facts (NearMine is the caller's: it knows the neighbours).
func MessageFactsOf(m SourceMessage) MessageFacts {
	return MessageFacts{
		Mine:         m.Mine,
		ReactedMine:  hasOwnerReaction(m),
		Mentioned:    m.Mentioned,
		MentionedAll: m.MentionedAll,
		SenderBot:    SenderIsBot(m.SenderType),
	}
}

// MentionOwns is the single mention-anchor predicate of the selection: whether a message's own facts
// make it a valid mention of the owner under the source's effective mentions rule. It counts a named
// mention (Mentioned) or an @all when the rule's IncludeAll is on (nil defaults to on), and rejects
// bot/agent senders when the rule sets IgnoreBotSenders to true. It is shared by matches(RuleMentions)
// (daily ingestion and WriteHistory evaluation) and by every history anchor decision — the backward
// AnchorFilter seed predicates and the positional around-page re-judgement — so per-source overrides
// and HistoryView rules can never grow a parallel mention interpretation.
//
// It judges only the message itself: a NearMention context neighbour is not an anchor and is matched
// separately by matches. The rule's On switch is not read here; callers gate anchor selection on the
// read plan (ReadChat / HistoryReadChat), which already encodes whether the mentions rule stores.
// With IgnoreBotSenders nil or false the result is exactly the historical
// `Mentioned || (MentionedAll && include_all)` test.
func (s *Selection) MentionOwns(source string, m MessageFacts) bool {
	r := s.EffectiveMessageRule(source, RuleMentions)
	mention := m.Mentioned
	if !mention && m.MentionedAll && (r.IncludeAll == nil || *r.IncludeAll) {
		mention = true
	}
	if !mention {
		return false
	}
	if r.IgnoreBotSenders != nil && *r.IgnoreBotSenders && m.SenderBot {
		return false
	}
	return true
}

// ruleDays are a message rule's days, resolved: its own, else text_days; attachments its own, else the source's,
// never more than its text days. An off rule keeps text_days (the safety rule: turning a rule off only stops new
// writes, it never shortens what is kept).
func (s *Selection) ruleDays(ret Retention, source, name string) (text, att int) {
	text, att = s.ruleRaw(ret, source, name)
	return text, min(att, text)
}

// ruleRaw is ruleDays without the attachment cap.
func (s *Selection) ruleRaw(ret Retention, source, name string) (text, att int) {
	text, att = ret.Text(), ret.SourceAttachments(source)
	r := s.EffectiveMessageRule(source, name)
	if r.On {
		if r.Days != nil {
			text = *r.Days
		}
		if r.AttachmentDays != nil {
			att = *r.AttachmentDays
		}
	}
	return text, att
}

func (s *Selection) matches(name string, c ChatFacts, m MessageFacts) bool {
	kind := c.EffectiveKind()
	switch name {
	case RuleMentions:
		// The message's own mention claim goes through the one MentionOwns predicate (include_all and
		// IgnoreBotSenders included); a NearMention context neighbour matches regardless of its own
		// sender class because it is kept as the context of a valid anchor.
		return s.MentionOwns(c.Source, m) || m.NearMention
	case RuleMine:
		return m.Mine || m.NearMine || m.ReactedMine
	case RuleDM:
		return kind == RuleDM && !c.Bot
	case RuleGroup:
		return kind == RuleGroup && !c.Bot && !c.Muted && !c.Collapsed && !c.Done
	case RuleBot:
		return kind == RuleBot || c.Bot
	case RuleOfficial:
		return kind == RuleOfficial || kind == ChatKindSystem
	case RuleMuted:
		return c.Muted
	case RuleCollapsed:
		return c.Collapsed
	case RuleDone:
		return c.Done
	}
	return false
}

// personal: the rules a per-item "read, but do not store" keeps.
func personal(name string) bool { return name == RuleMentions || name == RuleMine }

// decide runs the levels, keeping only the rules keep allows.
func (s *Selection) decide(ret Retention, c ChatFacts, m MessageFacts, keep func(string) bool) Decision {
	for _, level := range s.Messages.Order {
		var matched, on []string
		for _, name := range level {
			if keep != nil && !keep(name) || !s.matches(name, c, m) {
				continue
			}
			matched = append(matched, name)
			if s.EffectiveMessageRule(c.Source, name).On {
				on = append(on, name)
			}
		}
		if len(matched) == 0 {
			continue
		}
		if len(on) == 0 {
			return Decision{Rule: strings.Join(matched, "+")}
		}
		d := Decision{Store: true, Rule: strings.Join(on, "+")}
		for _, name := range on {
			text, att := s.ruleDays(ret, c.Source, name)
			d.Days, d.AttachmentDays = max(d.Days, text), max(d.AttachmentDays, att)
		}
		return d
	}
	return Decision{}
}

// Evaluate decides one message of a chat. A chat outside the selection (ChatFacts.Selected false) is stored as
// before it, with text_days and the source's attachment days (RuleItem is not used; Rule is "").
func (s *Selection) Evaluate(ret Retention, c ChatFacts, m MessageFacts) Decision {
	if !c.Selected() {
		text := ret.Text()
		return Decision{Store: true, Days: text, AttachmentDays: min(ret.SourceAttachments(c.Source), text)}
	}
	if it := s.Item(c.Source, ItemChat, c.ID); it != nil {
		switch {
		case !it.Read:
			return Decision{Rule: RuleItem}
		case !it.Store:
			return s.decide(ret, c, m, personal)
		}
		d := s.decide(ret, c, m, nil)
		if !d.Store || it.Days != nil {
			text := ret.Text()
			if it.Days != nil {
				text = *it.Days
			}
			att := ret.SourceAttachments(c.Source)
			if d.Store {
				att = d.AttachmentDays
			}
			return Decision{Store: true, Rule: RuleItem, Days: text, AttachmentDays: min(att, text)}
		}
		return d // the rule that would otherwise decide, with its days
	}
	return s.decide(ret, c, m, nil)
}

// UsualRule is the rule that decides a plain message of the chat (not the owner's, mentioning no one): what the
// retention ledger leaves unrecorded. "" for a chat outside the selection, or one no rule matches.
func (s *Selection) UsualRule(ret Retention, c ChatFacts) string {
	if !c.Selected() {
		return ""
	}
	return s.Evaluate(ret, c, MessageFacts{}).Rule
}

// LineDays are the text and attachment days of a stored line of a chat whose deciding rule was rule (Decision.Rule;
// a line without a ledger entry has the chat's usual rule), as the document says now: a rule's days may have changed
// since. An off rule, an unknown one and "" keep text_days; a level's union keeps the largest; a per-item setting
// that stores the chat with days applies to every line (attachments: the rule's, else the source's, within those days).
func (s *Selection) LineDays(ret Retention, source, chatID, rule string) (text, att int) {
	if days, ok := s.itemDays(source, chatID); ok {
		att = ret.SourceAttachments(source)
		if rule != "" && rule != RuleItem {
			att = 0
			for _, name := range strings.Split(rule, "+") {
				_, a := s.ruleRaw(ret, source, name)
				att = max(att, a)
			}
		}
		return days, min(att, days)
	}
	return s.lineDays(ret, source, rule)
}

// itemDays: a per-item setting stores the chat with days of its own.
func (s *Selection) itemDays(source, chatID string) (int, bool) {
	if it := s.Item(source, ItemChat, chatID); it != nil && it.Read && it.Store && it.Days != nil {
		return *it.Days, true
	}
	return 0, false
}

func (s *Selection) lineDays(ret Retention, source, rule string) (text, att int) {
	text0, att0 := ret.Text(), min(ret.SourceAttachments(source), ret.Text())
	if s == nil || rule == "" || rule == RuleItem {
		return text0, att0
	}
	for i, name := range strings.Split(rule, "+") {
		t, a := s.ruleDays(ret, source, name)
		if i == 0 {
			text, att = t, a
			continue
		}
		text, att = max(text, t), max(att, a)
	}
	return text, att
}

// dayBounds are the fewest and most text and attachment days any line of a chat can have (LineDays), and an
// attachment no line refers to (the source's attachment days within text_days), so pruning reads a day file only
// when its lines may differ.
func (s *Selection) dayBounds(ret Retention, source, chatID string) (minText, maxText, minAtt, maxAtt int) {
	text0, att0 := ret.Text(), min(ret.SourceAttachments(source), ret.Text())
	minText, maxText, minAtt, maxAtt = text0, text0, att0, att0
	if s == nil {
		return
	}
	addAtt := func(a int) { minAtt, maxAtt = min(minAtt, a), max(maxAtt, a) }
	if days, ok := s.itemDays(source, chatID); ok {
		minText, maxText = days, days
		addAtt(min(ret.SourceAttachments(source), days))
		for _, name := range MessageRuleNames {
			_, a := s.ruleRaw(ret, source, name)
			addAtt(min(a, days))
		}
		return
	}
	for _, name := range MessageRuleNames {
		t, a := s.ruleDays(ret, source, name)
		minText, maxText = min(minText, t), max(maxText, t)
		addAtt(a)
	}
	return
}

type ReadPlan = kbwire.ReadPlan

// ReadChat is the read plan of a chat: whether anything of it is stored, all of it or what the personal rules keep.
func (s *Selection) ReadChat(ret Retention, c ChatFacts) ReadPlan {
	if !c.Selected() {
		return ReadPlan{Read: true, Whole: true, Days: ret.Text()}
	}
	if it := s.Item(c.Source, ItemChat, c.ID); it != nil && !it.Read {
		return ReadPlan{}
	}
	var p ReadPlan
	plain := s.Evaluate(ret, c, MessageFacts{})
	mine := s.Evaluate(ret, c, MessageFacts{Mine: true})
	mention := s.Evaluate(ret, c, MessageFacts{Mentioned: true})
	everyone := s.Evaluate(ret, c, MessageFacts{MentionedAll: true})
	for _, d := range []Decision{plain, mine, mention, everyone} {
		if d.Store {
			p.Days = max(p.Days, d.Days)
		}
	}
	if plain.Store {
		p.Read, p.Whole = true, true
		return p
	}
	p.Mine, p.Mentions = mine.Store, mention.Store || everyone.Store
	if p.Mine {
		p.Context = s.MineContext(c.Source)
	}
	if p.Mentions {
		p.MentionContext = s.MentionContext(c.Source)
		// The sender filter is part of the mentions fingerprint only. Whole reads return earlier via the
		// plain rule and mine-only plans have no mention anchors, so the bit stays false for them; this
		// keeps toggling the filter from falsely widening those plans' approval/state comparison. Resolve
		// through EffectiveMessageRule so per-source and history views apply.
		if r := s.EffectiveMessageRule(c.Source, RuleMentions); r.IgnoreBotSenders != nil && *r.IgnoreBotSenders {
			p.IgnoreBotSenders = true
		}
	}
	p.Read = p.Mine || p.Mentions
	p.Personal = p.Read
	return p
}
