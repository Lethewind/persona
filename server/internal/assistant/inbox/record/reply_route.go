package record

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Where an item's reply goes, and why one does not go out.

var (
	ErrItemDone               = i18n.ErrEnglish("inbox-errors.item_done")
	ErrMailReplyTargetChanged = i18n.ErrEnglish("inbox-errors.mail_target_changed")
	ErrInvalidSender          = i18n.Err("assistant-outbound.invalid_sender_selection")
)

// ErrReplyInDoubt: an earlier send of this reply may have gone out, so it is not sent again.
func ErrReplyInDoubt() error {
	return &rpc.Error{Code: assistantwire.CodeAssistantInDoubt, Message: i18n.T("", "rpc-errors.in_doubt")}
}

// ErrReplyUnrecorded: the attempt could not be stored, so nothing was sent.
func ErrReplyUnrecorded() error {
	return &rpc.Error{Code: assistantwire.CodeInboxSendUnrecorded, Message: i18n.T("", "inbox-errors.send_unrecorded")}
}

// FailedAttemptErr is the error a confirmation answers with for a reply attempt that failed with code and cannot be
// tried again (retryAfter: the seconds a rate limit asked for, 0 for none).
func FailedAttemptErr(code string, retryAfter int) error {
	switch code {
	case "mail_reply_target_changed":
		return ErrMailReplyTargetChanged
	case "suggestion_stale":
		return ErrSuggestionStale
	case assistantwire.CodeInboxReplyPolicyBlocked:
		return ErrReplyPolicyBlocked
	case assistantwire.CodeInboxCannotReply:
		return ErrCannotReply
	}
	var data json.RawMessage
	if retryAfter > 0 {
		data, _ = json.Marshal(map[string]int{"retry_after": retryAfter})
	}
	return &rpc.Error{Code: code, Message: i18n.T("", "inbox-errors.send_failed"), Data: data}
}

// ReplyTargetConflict is the error of a reply whose target is not the one it was written for.
func ReplyTargetConflict(it *InboxItem, g *InboxSuggestion) error {
	if FixedReplyTarget(it, g) {
		return ErrMailReplyTargetChanged
	}
	return ErrReplyTargetChanged
}

// FixedReplyTarget reports whether g answers one exact message, which its confirmation checks again.
func FixedReplyTarget(it *InboxItem, g *InboxSuggestion) bool {
	return it.Mail != nil || g.MailTarget != nil
}

// PlainReply reports whether g is one message to a chat: no exact message it must answer, and no document moves.
func PlainReply(it *InboxItem, g *InboxSuggestion) bool {
	return !FixedReplyTarget(it, g) && len(g.Changes) == 0
}

// ReplaceableReplyDraft reports whether g is a draft nobody sent yet, which newer facts may replace.
func ReplaceableReplyDraft(it *InboxItem, g *InboxSuggestion) bool {
	if g == nil {
		return false
	}
	a := SuggestionAttempt(it, g.Version)
	return inboxreconcile.ReplaceableReplyDraft(true, g.Kind, SuggestReply, g.Handback, g.ReplyPublicationPending, g.ReplyPublicationFailed, a != nil && a.Status != SuggestionFailed)
}

// ReplyDestination is the server-trusted outbound destination of an IM item. Clients never supply target, reply_to,
// reply_in_thread, or source_account on inbox routes.
type ReplyDestination struct {
	channel, target, replyTo, sourceAccount, thread string
	inThread                                        bool
}

func (d ReplyDestination) Channel() string       { return d.channel }
func (d ReplyDestination) Target() string        { return d.target }
func (d ReplyDestination) ReplyTo() string       { return d.replyTo }
func (d ReplyDestination) SourceAccount() string { return d.sourceAccount }
func (d ReplyDestination) Thread() string        { return d.thread }
func (d ReplyDestination) InThread() bool        { return d.inThread }

// ReplyDestinationOf is where it is answered; false when a chosen sender cannot answer it.
// ReplyDestinationOf extracts the server-trusted IM outbound target and
// reply/thread context from an inbox item. Non-IM and structured items (mail,
// documents, moments, non-Lark connectors, read-only items) return ok=false so
// no external connector prepare calls happen for them.
func ReplyDestinationOf(it *InboxItem, target string) (ReplyDestination, bool) {
	if it == nil {
		return ReplyDestination{}, false
	}
	var larkFeed, larkReplyTo, larkThreadKind, connThread string
	var larkAcc int
	var larkTopic, connCanReply bool
	if it.Lark != nil {
		larkFeed, larkAcc, larkReplyTo, larkTopic, larkThreadKind = it.Lark.FeedID, it.Lark.AccountID, it.Lark.ReplyTo, it.Lark.IsTopic, it.Lark.ThreadKind
	}
	if it.Connector != nil {
		connCanReply, connThread = it.Connector.CanReply, it.Connector.Thread
	}
	ch, tgt, rto, inThread, acct, thr, ok := inboxreconcile.ExtractInboxOutboundSpec(
		it.Mail != nil || it.Doc != nil || it.Moment != nil, it.Source,
		it.Lark != nil, larkFeed, larkAcc, larkReplyTo, larkTopic, larkThreadKind, MigratedThread(it),
		it.Connector != nil, connCanReply, connThread, it.Last, target,
	)
	if !ok {
		return ReplyDestination{}, false
	}
	return ReplyDestination{channel: ch, target: tgt, replyTo: rto, inThread: inThread, sourceAccount: acct, thread: thr}, true
}

// PayloadSummary is what the owner approves with the attempt, sent by selected: the payload's hash, the draft's, and
// how many of its names are unresolved.
func (a *InboxSuggestionAttempt) PayloadSummary(selectedSender proto.SenderKey) (string, string, int) {
	var mailKey string
	var changes []assistantwire.DocChange
	if a.Proposal != nil {
		if a.Proposal.MailTarget != nil {
			mailKey = outboundvoice.FormatMailTargetKey(a.Proposal.MailTarget.UID, a.Proposal.MailTarget.Version)
		}
		changes = a.Proposal.Changes
	}
	var mentions []connectorwire.OutboundMention
	if mailKey == "" {
		mentions = preparedMentions(a.Text, a.Mentions)
	}
	prep := outboundvoice.PrepareInboxReplyEnvelope(a.Target, mailKey, string(selectedSender), a.Text, mentions, changes)
	return prep.DraftPayloadHash(), prep.DraftPayloadHash(), prep.UnresolvedEntityCount()
}

// DispatchPayloadHash is the hash of what is about to be sent, to compare with the approved one.
func DispatchPayloadHash(it *InboxItem, selectedSender proto.SenderKey, text string, mentions []connector.InboxMention, changes []assistantwire.DocChange) string {
	var mailKey string
	if mt := MailTargetOf(it.Mail); mt != nil {
		mailKey = outboundvoice.FormatMailTargetKey(mt.UID, mt.Version)
	}
	var hashMentions []connectorwire.OutboundMention
	if mailKey == "" {
		hashMentions = preparedMentions(text, mentions)
	}
	return outboundvoice.ComputeInboxReplyPayloadHash(SuggestionReplyTarget(it), mailKey, string(selectedSender), text, hashMentions, changes)
}

func preparedMentions(text string, mentions []connector.InboxMention) []connectorwire.OutboundMention {
	surviving, _ := outboundtext.InboxMentionsForPrepareDetail(text, mentions)
	return surviving
}

// ClearDraft drops a draft stored before suggestions.
func (it *InboxItem) ClearDraft() {
	if a := it.Agent; a != nil && a.State == AgentDrafted {
		a.State, a.Draft, a.Note, a.Changes = AgentSkipped, "", "", nil
	}
}

// RememberRejectedDraft keeps text the user rejected, so it is not sent as the user's own later.
func (it *InboxItem) RememberRejectedDraft(text string) {
	it.RejectedReplyDraft, it.RejectedReplyDrafts = inboxreconcile.RememberRejectedDraft(it.RejectedReplyDraft, it.RejectedReplyDrafts, text)
}

// ModelDraft is a text of the model's that a reply may be made from.
type ModelDraft = outboundvoice.ModelDraft

// ModelDraftsOf are the model's texts a plain reply to it may send (#28305): its reply suggestion as the reply box
// shows it (old clients' agent.draft too), then the drafts POST /draft handed the composer. Under b.mu.
func ModelDraftsOf(it *InboxItem) []outboundvoice.ModelDraft {
	if g := CurrentSuggestion(it); g != nil && g.Kind == SuggestReply && !g.Handback && g.PublishedByExtension == "" {
		return outboundvoice.ReplyBoxDrafts(g.Text, g.Owner, g.ToneCard, it.HandedDrafts, it.HandedCards)
	}
	return outboundvoice.ReplyBoxDrafts("", nil, proto.ToneCardRef{}, it.HandedDrafts, it.HandedCards)
}
