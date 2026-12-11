package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The user's own reply or reaction in the source, reported by a connector as evidence (InboxThing.OwnerResponse,
// #21483). A connector used to say only "replied", and the item was filed whatever the reply said: "I'll send the
// draft tomorrow" left nothing open to remind the user. A reaction it did not report at all.
//
// Now, for an open "Needs you" item that no conversation actively handles, not waiting on Persona's own send, and with
// no suggestion other than a replaceable reply draft, the evidence is kept on the item (OwnerResponse) instead of
// filing it, and the settle pass (settleInbox) asks the triage model what it means (prompts/inbox/settled.md):
//
//   - replied: the response settles the request (an answer, the result, or for a reaction, an acknowledgment of a
//     request that asks for nothing more): filed done_by replied with a self_replied entry ("you replied" or "you
//     reacted");
//   - over: the matter is over for another reason: filed done_by manager;
//   - committed: the user took on more work: the item stays open and gets a to-do suggestion (SuggestTodo), which
//     the user confirms or dismisses as usual;
//   - open, or unclear: left alone.
//
// SettledOf keeps the evidence's Position once filed, so a hand reopen never files it again on the same response; a
// verdict that left it open is not asked again for the same Position (settleSeen). A connector that reports no
// evidence, and items in other tiers, keep the old behavior.

// deferOwnerReply says whether a "replied" thing for open should wait for the settle pass instead of filing open now
// (deferred), and keeps its evidence on the item when so; changed is true only when that evidence is new, since the
// connector reports the same reply on every collect. Under b.mu.
func (b *inboxBook) deferOwnerReply(open *InboxItem, t connector.InboxThing, now time.Time) (deferred, changed bool) {
	r := t.OwnerResponse
	if t.Done != connector.DoneReplied || r == nil || r.Kind != connectorwire.OwnerResponseReply || r.Position == "" ||
		!open.open() {
		return false, false
	}
	if ownSend(open, t.Last) || (t.Last != "" && t.Last == r.Position && ownSend(open, "")) {
		// Persona's own confirmed send already answered open.Last: keep open without storing evidence or falling
		// through to settleThing (including connectors whose t.Last is the reply position r.Position).
		return true, false
	}
	if settledAtOrAfter(open.SettledOf, r.Position) {
		return true, false // filed on this reply once and reopened by hand: the same reply never files it again
	}
	if open.Tier == TierAction &&
		(open.OwnerResponse != nil && open.OwnerResponse.Position == r.Position || b.settleSeen[open.ID] == r.Position) {
		return true, false
	}
	b.noteOwnerChatActive(open, r.At, now)
	canceledDebounce := false
	if a := open.Agent; a != nil && a.SessionID == "" && !a.DebounceUntil.IsZero() && !a.savingRetry {
		b.roundWrite(open)
		a.Pending, a.Wake, a.Back, a.RetryAfter, a.DebounceUntil, a.DeferredAt, a.WakeSlot = nil, false, "", nil, time.Time{}, nil, false
		b.setHandling(open, HandlingDone, "", now)
		canceledDebounce = true
	}
	if open.Tier == TierAction && blocksOwnerReplyFiling(open) {
		// Holding a non-replaceable suggestion/tombstone/attempt: the user/conversation workflow owns it, and a
		// repeated DoneReplied report must not file past that.
		return true, canceledDebounce
	}
	if open.Tier == TierAction && !open.VisibilityExcluded && !open.externallyRouted() &&
		!ownSend(open, "") && conversationHandles(open) {
		// An active processing/retry turn owns this item: never file past it via settleThing. During savingRetry,
		// avoid mutating open under inbox_retry's write; otherwise keep the new evidence so settleInbox judges it
		// once handling settles back to HandlingDone/HandlingFailed.
		if open.Agent != nil && open.Agent.savingRetry {
			return true, false
		}
		return true, b.keepOwnerResponse(open, r) || canceledDebounce
	}
	if !ownerResponseJudged(open) {
		return false, canceledDebounce
	}
	return true, b.keepOwnerResponse(open, r) || canceledDebounce
}

// takeOwnerResponse records the evidence an ordinary (not done) move of open carries: a reaction is kept for the
// settle pass, and a move without one clears what the item held (the reaction was taken off, or new messages came
// after the user's reply). Under b.mu. true when the item changed.
func (b *inboxBook) takeOwnerResponse(open *InboxItem, t connector.InboxThing) bool {
	r := t.OwnerResponse
	if r == nil || r.Kind != connectorwire.OwnerResponseReaction || r.Position == "" {
		if open.OwnerResponse == nil {
			return false
		}
		b.roundWrite(open)
		open.OwnerResponse = nil
		return true
	}
	return b.keepOwnerResponse(open, r)
}

// keepOwnerResponse puts r on it when it is new and makes the next settle pass look at it. Under b.mu.
func (b *inboxBook) keepOwnerResponse(it *InboxItem, r *connectorwire.OwnerResponse) bool {
	keep := *r
	keep.Text = clip(strings.TrimSpace(keep.Text), 1000)
	if it.OwnerResponse != nil && *it.OwnerResponse == keep {
		return false
	}
	b.roundWrite(it)
	it.OwnerResponse = &keep
	b.settleAgain(it)
	return true
}

// initOwnerResponse records a reaction on a newly admitted item so the settle pass judges it once triage makes it
// Needs you. Under b.mu.
func initOwnerResponse(it *InboxItem, r *connectorwire.OwnerResponse) {
	if r == nil || r.Kind != connectorwire.OwnerResponseReaction || r.Position == "" {
		return
	}
	keep := *r
	keep.Text = clip(strings.TrimSpace(keep.Text), 1000)
	it.OwnerResponse = &keep
}

// suggestionVersion returns the item's current suggestion version, or 0 when none is present. Under b.mu.
func suggestionVersion(it *InboxItem) int {
	if g := currentSuggestion(it); g != nil {
		return g.Version
	}
	return 0
}

func replaceableReplyDraft(it *InboxItem, g *InboxSuggestion) bool {
	if g == nil {
		return false
	}
	a := suggestionAttempt(it, g.Version)
	return inboxreconcile.ReplaceableReplyDraft(true, g.Kind, SuggestReply, g.Handback, g.ReplyPublicationPending, g.ReplyPublicationFailed, a != nil && a.Status != suggestionFailed)
}
func settleSuggestionAllowed(it *InboxItem) bool {
	g := currentSuggestion(it)
	return g == nil || replaceableReplyDraft(it, g)
}
func blocksOwnerReplyFiling(it *InboxItem) bool { return !settleSuggestionAllowed(it) }
func settledAtOrAfter(settledOf, pos string) bool {
	return pos != "" && settledOf != "" && (pos == settledOf || positionAfter(settledOf, pos))
}

// clearSupersededReplyDraft removes a waiting reply draft superseded by the owner's own response or settlement
// (including an old-app Agent draft mirror), recording any superseded on-demand text in RejectedReplyDrafts so reply
// policy cannot treat it as an owner-authored direct send, and leaving durable suggestion attempts untouched. When
// close is true, any bound processing conversation is closed with closeWhy and closed reports whether a stop notice was
// queued for delivery. Under b.mu.
func (b *inboxBook) clearSupersededReplyDraft(it *InboxItem, closeWhy string, close bool, now time.Time) bool {
	if it.Suggestion != nil && it.Suggestion.OnDemand {
		rememberRejectedReplyDraft(it, it.Suggestion.Text)
	}
	closed := false
	if close {
		closed = b.closeHandling(it, closeWhy, now)
	}
	it.Suggestion = nil
	it.ReplyInstruction = nil
	clearDraft(it)
	if !close && it.Agent != nil && it.Handling != nil {
		b.setHandling(it, HandlingDone, "", now)
	}
	return closed
}

// ownerResponseJudged: an item whose evidence the settle pass judges rather than filing it on the report: open,
// visible, not externally routed, "Needs you", not actively handled by a conversation, not waiting on Persona's own
// send, with no suggestion other than a replaceable reply draft. Under b.mu.
func ownerResponseJudged(it *InboxItem) bool {
	return it.open() && !it.VisibilityExcluded && !it.externallyRouted() &&
		it.Tier == TierAction && !conversationHandles(it) && !ownSend(it, "") && settleSuggestionAllowed(it)
}

func conversationHandles(it *InboxItem) bool {
	h, a := it.Handling, it.Agent
	hState, aState := "", ""
	if h != nil {
		hState = h.State
	}
	var wake, hasDef, wakeSlot, savingRetry bool
	if a != nil {
		aState, wake, hasDef, wakeSlot, savingRetry = a.State, a.Wake, a.DeferredAt != nil, a.WakeSlot, a.savingRetry
	}
	return inboxreconcile.ConversationActivelyHandles(h != nil, hState, HandlingLooking, HandlingAgent, HandlingWaiting,
		a != nil, aState, AgentQueued, AgentRunning, wake, hasDef, wakeSlot, savingRetry)
}

// ownerResponseCandidate: an item the settle pass should judge now. Under b.mu.
func ownerResponseCandidate(it *InboxItem) bool {
	r := it.OwnerResponse
	return r != nil && r.Position != "" && !settledAtOrAfter(it.SettledOf, r.Position) && ownerResponseJudged(it)
}

// judgeOwnerResponse asks the triage model what the user's response means for one item: the write when it moved
// the item (filed, or a to-do offered) and whether closeHandling queued a stop notice, else nil.
func (s *Service) judgeOwnerResponse(ctx context.Context, it *InboxItem) (*inboxWrite, bool) {
	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	b := &s.inbox
	allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, it)
	if visibilityErr != nil {
		s.logf("inbox: judging the owner's response on %s: %v; again on the next pass", it.ID, visibilityErr)
		b.mu.Lock()
		b.settleAgain(it)
		b.mu.Unlock()
		return nil, false
	}
	if !allowed {
		return nil, false
	}
	b.mu.Lock()
	if !ownerResponseCandidate(it) || b.settleSeen[it.ID] == it.OwnerResponse.Position {
		b.mu.Unlock()
		return nil, false
	}
	r := *it.OwnerResponse
	sugVer := suggestionVersion(it)
	title, summary, context := it.Title, it.Summary, it.Context
	b.mu.Unlock()

	line := prompts.InboxSettledLine{Mine: true, Text: r.Text, Reaction: r.Reaction, ReplyTo: r.On}
	if r.Kind == connectorwire.OwnerResponseReaction {
		line.Text = ""
	}
	if !r.At.IsZero() {
		line.At = r.At.In(s.location(ctx)).Format("01-02 15:04")
	}
	verdict, ok := s.askSettledVerdict(ctx, title, summary, context, []prompts.InboxSettledLine{line})
	if !ok {
		return nil, false // a failed call is asked again once settleEvery has passed
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if !ownerResponseCandidate(it) || *it.OwnerResponse != r || suggestionVersion(it) != sugVer {
		// Moved (or a fresh draft replaced the card) while the model was asked: the answer is for what it held then.
		// The next pass looks again rather than settleEvery later, which would leave a new reply unjudged for that long.
		s.logf("inbox: %s moved while its owner's response was judged; again on the next pass", it.ID)
		b.settleAgain(it)
		return nil, false
	}
	now := time.Now()
	w := beginWrite(it)
	tell := false
	switch verdict.state {
	case SettledReplied:
		tell = b.settleOwnerResponse(it, r, verdict.why, now)
	case SettledOver:
		tell = b.settleItem(it, SettledOver, verdict.why, "", r.Position, now)
	case settledCommitted:
		b.settleSeen[it.ID] = r.Position
		if !b.offerFollowUpTodo(it, cmpText(verdict.todo, r.Text, it.Summary), now) {
			return nil, false
		}
	default:
		b.settleSeen[it.ID] = r.Position
		return nil, false
	}
	b.settle(w)
	return w, tell
}

// settleAgain lets the next settle pass take it again instead of after settleEvery. Under b.mu.
func (b *inboxBook) settleAgain(it *InboxItem) {
	delete(b.settleAsked, it.ID)
}

// settleOwnerResponse files it on the user's own reply or reaction and reports whether closeHandling queued a stop
// notice for a processing conversation. Under b.mu.
func (b *inboxBook) settleOwnerResponse(it *InboxItem, r connectorwire.OwnerResponse, why string, now time.Time) bool {
	if r.Kind != connectorwire.OwnerResponseReaction {
		b.noteOwnerChatActive(it, r.At, now)
		return b.settleItem(it, SettledReplied, why, r.Position, r.Position, now)
	}
	closed := b.clearSupersededReplyDraft(it, "self_replied", true, now)
	l := b.userLang()
	b.chainAdd(it, InboxChainEntry{Kind: ChainSelfReplied, At: now.UTC(), Via: it.Source, Detail: why,
		Text: i18n.T(l, "assistant-inbox_chain.self_reacted", i18n.Args{"source": b.sourceName(it.Source)})})
	it.done(now, "replied")
	it.SettledOf = r.Position
	it.OwnerResponse = nil
	return closed
}

// offerFollowUpTodo puts a to-do suggestion on it for the follow-up the user took on, cleanly replacing any waiting
// reply draft; nothing is created until they confirm it. Returns false when nothing was offered. Under b.mu.
func (b *inboxBook) offerFollowUpTodo(it *InboxItem, text string, now time.Time) bool {
	text = clip(oneLine(text), 200)
	if text == "" || !settleSuggestionAllowed(it) {
		return false
	}
	if legacySuggestion(it) != nil {
		it.SuggestSeq = max(it.SuggestSeq, 1)
	}
	if g := currentSuggestion(it); g != nil {
		it.SuggestSeq = max(it.SuggestSeq, g.Version)
	}
	b.clearSupersededReplyDraft(it, "", false, now)
	it.SuggestSeq++
	it.Suggestion = &InboxSuggestion{Version: it.SuggestSeq, Kind: SuggestTodo, Text: text, At: now.UTC()}
	b.chainAdd(it, InboxChainEntry{Kind: ChainHandling, At: now.UTC(), Detail: text,
		Text: i18n.T(b.userLang(), "assistant-inbox_chain.suggested_todo")})
	return true
}

func cmpText(texts ...string) string { return inboxreconcile.FirstNonBlank(texts...) }
