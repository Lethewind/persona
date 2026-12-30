package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// A message that already went out to an item's chat may have answered it.

// TargetKey names a chat.
type TargetKey = approvaldurable.TargetKey

// TargetKeyOf is the chat it is answered in. target is the source-verified chat parsed from the connector thread;
// targetKnown says the source rule supplied it (false keeps the generic tag/thread fallback for sources without rules).
func TargetKeyOf(it *InboxItem, target string, targetKnown bool) approvaldurable.TargetKey {
	if it == nil {
		return approvaldurable.TargetKey{}
	}
	var lf, ltk, lr, ct string
	var la int
	var lg, lt bool
	var tags []connector.Tag
	if it.Lark != nil {
		lf, la, lg, lt, ltk, lr = it.Lark.FeedID, it.Lark.AccountID, it.Lark.IsGroup, it.Lark.IsTopic, it.Lark.ThreadKind, it.Lark.ReplyTo
	}
	if it.Connector != nil {
		ct, tags = it.Connector.Thread, it.Connector.Tags
	}
	acct, kind, conn, target, thread, ok := inboxreconcile.ExtractInboxTargetScope(
		it.Mail != nil || it.Doc != nil || it.Moment != nil, it.Source, it.Kind,
		it.Lark != nil, lf, la, lg, lt, ltk, lr, it.Connector != nil, ct, tags, MigratedConnectorID, target, targetKnown, outboundvoice.LarkChatFeed,
	)
	if !ok {
		return approvaldurable.TargetKey{}
	}
	return approvaldurable.NewTargetKey(acct, kind, conn, target, thread)
}

func messageIDsOf(it *InboxItem) []string {
	var lr string
	if it.Lark != nil {
		lr = it.Lark.ReplyTo
	}
	return inboxreconcile.ExtractInboxMessageIDs(it.Last, it.LastAlias, lr, it.Meta)
}

func (it *InboxItem) waitsOnOwner() bool {
	return it.Open() && (it.Handling == nil || it.Handling.State == HandlingDone || it.Handling.State == HandlingFailed)
}

// SendFacts are messages that went out to one chat, under the names its peers have.
type SendFacts struct {
	facts    []approvaldurable.SendFact
	peers    []approvaldurable.TargetKey
	targetOf func(*InboxItem) approvaldurable.TargetKey
}

func NewSendFacts(facts []approvaldurable.SendFact, peers []approvaldurable.TargetKey, targetOf func(*InboxItem) approvaldurable.TargetKey) SendFacts {
	return SendFacts{facts: facts, peers: peers, targetOf: targetOf}
}

func (f SendFacts) Empty() bool { return len(f.facts) == 0 }

// Reach reports whether it is open and in the same chat as from, under any peer's name.
func (f SendFacts) Reach(from, it *InboxItem) bool {
	if it == nil || !it.Open() {
		return false
	}
	key, src := f.targetOf(it).ChatOnly(), f.targetOf(from)
	return key.Valid() && approvaldurable.MatchTargetKeyAgainstPeers(key, src.Connector(), src.AccountScope(), f.peers)
}

// SendSettlement is what a message that went out does to an item.
type SendSettlement = supervisepure.SendSettlementDecision

// Answer is what the first of the messages that answered it does; false when none did. edited says the user changed
// g's text. only says no other open item is in that person's chat.
func (f SendFacts) Answer(it *InboxItem, g *InboxSuggestion, edited, only bool) (SendSettlement, bool) {
	kind := f.targetOf(it).Kind()
	for _, fact := range f.facts {
		if it.OwnSend("") && fact.InboxItemID() == it.ID {
			continue
		}
		view := supervisepure.NewSendFactView(fact.Delivered(), fact.Identity(), true, fact.TargetKind(), fact.SettledSeq(), fact.At(), fact.ReplyTo(), fact.InboxItemID(), fact.SuggestionVersion(), false)
		if d := it.sendSettlement(view, g, kind, edited, only && kind == connectorwire.TargetKindUserP2P); d.ClearDraft() {
			return d, true
		}
	}
	return SendSettlement{}, false
}

func (it *InboxItem) sendSettlement(fact supervisepure.SendFactView, g *InboxSuggestion, kind connectorwire.TargetKind, edited, only bool) SendSettlement {
	return inboxreconcile.EvaluateSendFactSettlement(fact, it.ID, it.Open(), kind, true, g.Kind, g.Version, ReplaceableReplyDraft(it, g), edited, g.DraftSeq, g.DraftSeqKnown, g.At,
		it.Handling != nil && it.Handling.State == HandlingAgent, it.waitsOnOwner(), it.UpdatedAt, it.ArrivedAt, it.Last, only, messageIDsOf(it))
}

// SettleSent drops the draft a message that went out made needless; the item waits for the other side when d says so.
func (it *InboxItem) SettleSent(d SendSettlement, now time.Time) {
	if !d.ClearDraft() {
		return
	}
	if it.Suggestion != nil && it.Suggestion.OnDemand {
		it.RememberRejectedDraft(it.Suggestion.Text)
	}
	it.Suggestion = nil
	it.ClearDraft()
	it.ResetFollowChecks()
	if d.AdvanceState() && it.Agent != nil && it.Agent.SessionID != "" {
		if d.SynthesizeFollow() {
			follow := DefaultFollow(now)
			if it.Follow != nil {
				follow.Who, follow.Next = it.Follow.Who, it.Follow.Next
			}
			it.Follow = follow
		}
		it.SetHandling(HandlingWaiting, "", now)
	}
}

// Direct reports whether it is a chat with one person.
func (f SendFacts) Direct(it *InboxItem) bool {
	return f.targetOf(it).Kind() == connectorwire.TargetKindUserP2P
}

// SentMessage is one message that just went out, under every name its chat has, and the line that tells about it.
type SentMessage struct {
	event    approvaldurable.SendFactEvent
	peers    []approvaldurable.TargetKey
	note     string
	targetOf func(*InboxItem) approvaldurable.TargetKey
}

func NewSentMessage(event approvaldurable.SendFactEvent, peers []approvaldurable.TargetKey, note string, targetOf func(*InboxItem) approvaldurable.TargetKey) SentMessage {
	return SentMessage{event: event, peers: peers, note: note, targetOf: targetOf}
}

// Reach reports whether it is open and in the message's chat.
func (m SentMessage) Reach(it *InboxItem) bool {
	if it == nil || !it.Open() {
		return false
	}
	key := m.targetOf(it).ChatOnly()
	return key.Valid() && approvaldurable.MatchTargetKeyAgainstPeers(key, m.event.Connector(), m.event.AccountScope(), m.peers)
}

// Settle does to it what the message means for its suggestion, and reports whether that changed it: the draft goes, or
// its note says that a message went out. alone says no other open item is in the chat.
func (m SentMessage) Settle(it *InboxItem, alone bool, now time.Time) bool {
	g, ev := CurrentSuggestion(it), m.event
	if g == nil || it.OwnSend("") && ev.InboxItemID() == it.ID {
		return false
	}
	a := SuggestionAttempt(it, g.Version)
	edited := g.ReplyInstruction != "" || it.ReplyInstruction != nil || a != nil && a.Text != "" && a.Text != g.Text
	view := supervisepure.NewSendFactView(ev.Delivered(), ev.Identity(), true, ev.TargetKind(), ev.SettledSeq(), ev.At(), ev.ReplyTo(), ev.InboxItemID(), ev.SuggestionVersion(), false)
	d := it.sendSettlement(view, g, m.targetOf(it).Kind(), edited, alone && ev.TargetKind() == connectorwire.TargetKindUserP2P)
	if d.ClearDraft() {
		it.SettleSent(d, now)
		return true
	}
	if !d.Annotate() || it.Suggestion == nil {
		return false
	}
	note, changed := inboxreconcile.PrependSendFactNote(it.Suggestion.Note, m.note, 600)
	if changed {
		it.Suggestion.Note = note
	}
	return changed
}
