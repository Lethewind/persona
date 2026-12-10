package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Handled elsewhere (docs/assistant/inbox.md "Handled elsewhere"): an open item the owner already dealt with in the
// source, or that the other side closed, is filed without the owner pressing Done. Two places find it:
//
//   - grouping: the model relating a batch says an open event is settled (group.md "settled"), from the batch's own
//     lines (the other side's "done, thanks", the owner's own lines);
//   - settleInbox below: the owner's own reply makes no batch (a connector hands only other people's messages), so a
//     pass reads the conversation after each open "Needs you" event through the connector's group tool and files the
//     event when the owner answered there (a direct chat: any message of theirs; a group: one quoting or in the
//     thread of the event's messages), else asks the triage model about what came after.
//
// Either way the chain says why (self_replied, or done with the reason), the item can be reopened as usual, and
// SettledOf keeps the evidence so a reopened item is not filed again on it.

// How an item was settled: the group answer's "settled", the settle model's "state".
const (
	SettledReplied = "replied" // the owner answered in the source
	SettledOver    = "over"    // the other side closed it, or someone else answered
	// settledCommitted: the owner took on more work; the item stays open and is offered a to-do (#21483).
	settledCommitted = "committed"
)

const (
	settleEvery   = 20 * time.Minute // an item is looked at again at most this often
	settleSpacing = time.Minute      // passes start at most this often (rounds come every few seconds on chat events)
	settlePerPass = 8                // items one pass looks at
	settleAround  = 5                // messages either side of the event's newest the pass reads (the group tool cuts at 8 KB)
	settleTimeout = time.Minute      // one item: the read and the model
)

// settleItem files an open item handled elsewhere: how is SettledReplied (done_by replied, a self_replied entry at
// position) or SettledOver (done_by manager, a done entry saying so); why is the model's short reason, evidence the
// newest position it looked at ("": the item's own newest). Any superseded reply draft is cleared and handling closed;
// returns true when closeHandling queued a stop notice for a bound processing conversation. Under b.mu.
func (b *inboxBook) settleItem(it *InboxItem, how, why, position, evidence string, now time.Time) bool {
	l := b.userLang()
	closed := false
	switch how {
	case SettledReplied:
		closed = b.clearSupersededReplyDraft(it, "self_replied", true, now)
		link := &InboxChainLink{Type: LinkSource, Position: position}
		b.chainAdd(it, InboxChainEntry{Kind: ChainSelfReplied, At: now.UTC(), Via: it.Source, Detail: why, Link: link,
			Text: i18n.T(l, "assistant-inbox_chain.self_replied", i18n.Args{"source": b.sourceName(it.Source)})})
		it.done(now, "replied")
	case SettledOver:
		closed = b.clearSupersededReplyDraft(it, "read", true, now)
		it.done(now, doneByManager)
		b.chainAdd(it, InboxChainEntry{Kind: ChainDone, At: now.UTC(), By: doneByManager, Detail: why,
			Text: i18n.T(l, "assistant-inbox_chain.done_over")})
	default:
		return false
	}
	it.SettledOf = cmp.Or(evidence, position, it.Last)
	it.OwnerResponse = nil
	return closed
}

// settleMsg is one message the connector's group tool answers (the Lark plugin's: newest last).
type settleMsg struct {
	ID      string `json:"id"`
	Pos     string `json:"pos"`
	At      string `json:"at"`
	Sender  string `json:"sender"`
	Text    string `json:"text"`
	ReplyTo string `json:"reply_to"`
	Thread  string `json:"thread"`
	Mine    bool   `json:"mine"`
}

// settleMessages reads the messages of a group tool's answer, as many as are whole: the hub cuts an answer past 8 KB.
func settleMessages(result string) []settleMsg {
	parsed := inboxcontext.ParseSettleMessages(result)
	if parsed == nil {
		return nil
	}
	out := make([]settleMsg, len(parsed))
	for i, m := range parsed {
		out[i] = settleMsg{ID: m.ID(), Pos: m.Pos(), At: m.At(), Sender: m.Sender(), Text: m.Text(), ReplyTo: m.ReplyTo(), Thread: m.Thread(), Mine: m.Mine()}
	}
	return out
}

func positionAfter(a, b string) bool { return inboxcontext.PositionAfter(a, b) }

// settleAnchor returns the message id to anchor messages_around: InboxLark.ReplyTo when present, else the newest
// message id named in Context ("… (id=<id>…)"), or "" when none is known.
func settleAnchor(it *InboxItem) string {
	if it == nil || it.Lark == nil {
		return ""
	}
	if anchor := strings.TrimSpace(it.Lark.ReplyTo); anchor != "" {
		return anchor
	}
	return inboxcontext.ExtractLastContextID(it.Context)
}

// settleGroupToolUnsupported reports errors showing a connector does not expose group.tool / messages_around.
func settleGroupToolUnsupported(err error) bool {
	if err == nil {
		return false
	}
	if unsupported(err) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "does not relate batches") || strings.Contains(msg, "no group")
}

// settleConversation returns the connector and conversation thread to read through messages_around for a Lark item:
// a grouping event's own connector/thread, or for an ungrouped migrated Lark direct chat its migrated connector and
// chat thread ("chat:<feed>" or "chat:<account>:<feed>"). Under b.mu.
func settleConversation(it *InboxItem) (connectorID, thread string, ok bool) {
	if it == nil || it.Lark == nil {
		return "", "", false
	}
	if it.Group != nil {
		if it.Group.Connector == "" || it.Group.Thread == "" {
			return "", "", false
		}
		return it.Group.Connector, it.Group.Thread, true
	}
	if it.Source != migratedConnectorID || it.Connector != nil || it.Lark.IsGroup ||
		it.Kind == KindGroup || it.Kind == KindMention || it.Kind == KindBot || it.Lark.FeedID == "" {
		return "", "", false
	}
	thread = migratedThread(it)
	return migratedConnectorID, thread, thread != ""
}

// settleCandidate: an open "Needs you" Lark event (grouped, or an ungrouped migrated direct chat) without connector
// owner-response evidence (which owns the item through ownerResponseCandidate to prevent settleSeen ping-pong), not
// actively handled by its conversation, not waiting on Persona's own send, with no suggestion other than a replaceable
// reply draft, and whose newest message from someone else is known (the group tool's anchor). Under b.mu.
func settleCandidate(it *InboxItem) bool {
	if !it.open() || it.VisibilityExcluded || it.externallyRouted() || it.Tier != TierAction ||
		it.Lark == nil || it.Last == "" || it.OwnerResponse != nil ||
		conversationHandles(it) || ownSend(it, "") || !settleSuggestionAllowed(it) ||
		settleAnchor(it) == "" {
		return false
	}
	_, _, ok := settleConversation(it)
	return ok
}

// settleCandidateLocked is settleCandidate that also skips connectors known not to support group.tool / messages_around.
// Under b.mu.
func (b *inboxBook) settleCandidateLocked(it *InboxItem) bool {
	if !settleCandidate(it) {
		return false
	}
	connectorID, _, ok := settleConversation(it)
	return ok && !b.settleNoGroup[connectorID]
}

// settleInbox looks, in the background, at up to settlePerPass open "Needs you" events not looked at for settleEvery,
// the longest unasked first, and files those handled elsewhere: a Lark event (grouped, or an ungrouped migrated direct
// chat) by reading its conversation, an item whose connector reported the user's reply or reaction by judging that.
// One pass at a time.
func (s *Service) settleInbox(ctx context.Context) {
	b := &s.inbox
	if !b.settling.TryLock() {
		return
	}
	now := time.Now()
	b.mu.Lock()
	if b.settleAsked == nil {
		b.settleAsked, b.settleSeen = map[string]time.Time{}, map[string]string{}
	}
	if now.Sub(b.settlePass) < settleSpacing {
		b.mu.Unlock()
		b.settling.Unlock()
		return
	}
	b.settlePass = now
	for id := range b.settleAsked { // what is no longer a candidate is forgotten (asked again if it becomes one)
		if it := b.items[id]; it == nil || !b.settleCandidateLocked(it) && !ownerResponseCandidate(it) {
			delete(b.settleAsked, id)
		}
	}
	for id := range b.settleSeen { // keep seen positions while open so dismissing a committed to-do does not re-ask
		if it := b.items[id]; it == nil || !it.open() {
			delete(b.settleSeen, id)
		}
	}
	var todo []*InboxItem
	for _, it := range b.items {
		cand := b.settleCandidateLocked(it)
		ev := ownerResponseCandidate(it) && b.settleSeen[it.ID] != it.OwnerResponse.Position
		if (cand || ev) && now.Sub(b.settleAsked[it.ID]) >= settleEvery {
			todo = append(todo, it)
		}
	}
	slices.SortFunc(todo, func(x, y *InboxItem) int {
		if c := b.settleAsked[x.ID].Compare(b.settleAsked[y.ID]); c != 0 {
			return c
		}
		return y.UpdatedAt.Compare(x.UpdatedAt)
	})
	todo = todo[:min(len(todo), settlePerPass)]
	for _, it := range todo {
		b.settleAsked[it.ID] = now
	}
	b.mu.Unlock()
	if len(todo) == 0 {
		b.settling.Unlock()
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer b.settling.Unlock()
		var filed []*inboxWrite
		var tell []*inboxWrite
		for _, it := range todo {
			b.mu.Lock()
			evidence := ownerResponseCandidate(it) && b.settleSeen[it.ID] != it.OwnerResponse.Position
			skip := !evidence && !b.settleCandidateLocked(it)
			b.mu.Unlock()
			if skip {
				continue
			}
			judge := s.settleOne
			if evidence { // the connector reported the user's reply or reaction: judge that (inbox_owner_response.go)
				judge = s.judgeOwnerResponse
			}
			if w, closeTell := judge(ctx, it); w != nil {
				filed = append(filed, w)
				if closeTell {
					tell = append(tell, w)
				}
			}
		}
		// Undone when its row can't be written: the next pass finds it again.
		failed := s.saveWrites(ctx, filed, "its filing as handled elsewhere")
		b.mu.Lock()
		for _, w := range filed {
			if w.undone {
				delete(b.settleSeen, w.it.ID)
				b.settleAgain(w.it)
			}
		}
		b.mu.Unlock()
		for _, w := range tell {
			if !w.undone && !failed[w.it.ID] {
				s.tellSoon(ctx, w.it)
			}
		}
	}()
}

// settleSnapshot is what settleOne reads of an item under b.mu.
type settleSnapshot struct {
	connector, thread, anchor, last, start, settledOf string
	group                                             bool
	sugVer                                            int
	title, summary, context                           string
	// others are the newest positions of the conversation's other open events: in a direct chat, the owner's message
	// after one of those answers that one, not necessarily this.
	others []string
}

// settleSnapshotLocked reads it's settle snapshot and sibling open events in the same conversation. Under b.mu.
func (b *inboxBook) settleSnapshotLocked(it *InboxItem) (settleSnapshot, bool) {
	connectorID, thread, ok := settleConversation(it)
	anchor := settleAnchor(it)
	if !ok || anchor == "" {
		return settleSnapshot{}, false
	}
	snap := settleSnapshot{connector: connectorID, thread: thread, anchor: anchor, last: it.Last,
		start: it.Lark.StartPosition, settledOf: it.SettledOf, group: it.Lark.IsGroup, sugVer: suggestionVersion(it),
		title: it.Title, summary: it.Summary, context: it.Context}
	for _, o := range b.items {
		if o == it || !o.open() {
			continue
		}
		if oc, ot, ok := settleConversation(o); ok && oc == snap.connector && ot == snap.thread {
			snap.others = append(snap.others, o.Last)
		}
	}
	return snap, true
}

// settleOne looks at one item: the filing when it filed it (and whether closeHandling queued a stop notice), else nil.
func (s *Service) settleOne(ctx context.Context, it *InboxItem) (*inboxWrite, bool) {
	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, it)
	if visibilityErr != nil || !allowed {
		return nil, false
	}
	b := &s.inbox
	b.mu.Lock()
	if !b.settleCandidateLocked(it) {
		b.mu.Unlock()
		return nil, false
	}
	snap, ok := b.settleSnapshotLocked(it)
	if !ok {
		b.mu.Unlock()
		return nil, false
	}
	asked := b.settleSeen[it.ID]
	b.mu.Unlock()

	var res struct {
		Result string `json:"result"`
	}
	args, _ := json.Marshal(map[string]any{"message": snap.anchor, "n": settleAround})
	err := s.appCall(ctx, AppInbox, inboxGroupTool, map[string]any{"source": snap.connector,
		"call": connector.GroupToolCall{Thread: snap.thread, Name: connector.GroupMessagesAround, Args: args}}, &res)
	if err != nil {
		if settleGroupToolUnsupported(err) {
			b.mu.Lock()
			if b.settleNoGroup == nil {
				b.settleNoGroup = map[string]bool{}
			}
			b.settleNoGroup[snap.connector] = true
			b.mu.Unlock()
		} else {
			s.logf("inbox: looking for %s handled elsewhere: %v", it.ID, err)
		}
		return nil, false
	}
	msgs := settleMessages(res.Result)
	_, _, newest := settleVerdict(snap, msgs)
	// The owner's own message after the event used to file it without a model; what it says decides now (#21483): an
	// answer files it, "I'll send it tomorrow" leaves it open with a to-do offered.
	if newest == "" || newest == asked { // nothing after the event, or the model already said "open" to exactly these
		return nil, false
	}
	allowed, visibilityErr = s.inboxVisibilityModelAllowed(ctx, it)
	if visibilityErr != nil || !allowed {
		return nil, false
	}
	how, why, todo, at, answered := s.askSettled(ctx, snap, msgs)
	if !answered { // a failed call is asked again next time
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.settleCandidateLocked(it) || it.Last != snap.last || it.SettledOf != snap.settledOf || suggestionVersion(it) != snap.sugVer {
		// Moved (or a fresh draft replaced the card) while the model was asked: re-evaluate on the next pass.
		b.settleAgain(it)
		return nil, false
	}
	b.settleSeen[it.ID] = newest
	if how == "" {
		return nil, false
	}
	w := beginWrite(it)
	tell := false
	if how == settledCommitted {
		if !b.offerFollowUpTodo(it, cmpText(todo, it.Summary), time.Now()) {
			return nil, false
		}
	} else {
		tell = b.settleItem(it, how, why, at, newest, time.Now())
	}
	b.settle(w)
	return w, tell
}

func settleFloor(snap settleSnapshot) string {
	return inboxcontext.SettleFloor(snap.settledOf, snap.last)
}

const recalledText = inboxcontext.RecalledMessageText

func settleVerdict(snap settleSnapshot, msgs []settleMsg) (how, at, newest string) {
	in := make([]inboxcontext.SettleMessage, len(msgs))
	for i, m := range msgs {
		in[i] = inboxcontext.NewSettleMessage(m.ID, m.Pos, m.At, m.Sender, m.Text, m.ReplyTo, m.Thread, m.Mine)
	}
	return inboxcontext.EvalSettleVerdict(snap.anchor, snap.context, snap.last, snap.start, snap.settledOf, snap.group, snap.others, in)
}

// askSettled asks the triage model whether the event is over given what came after it (after settleFloor): how ""
// when it is not; at is the position the verdict rests on (the owner's first later message for a reply, else the
// newest later one); answered is false when the model could not be asked or said nothing usable. A "replied" with no
// message of the owner's after the event is taken as "over": the chain never says the owner replied when they didn't.
// A "committed" (the owner took on more work) comes back as how settledCommitted, with todo the follow-up to offer.
func (s *Service) askSettled(ctx context.Context, snap settleSnapshot, msgs []settleMsg) (how, why, todo, at string, answered bool) {
	floor := settleFloor(snap)
	var later []prompts.InboxSettledLine
	mine := ""
	for _, m := range msgs {
		if !positionAfter(m.Pos, floor) || m.Mine && m.Text == recalledText {
			continue
		}
		line := prompts.InboxSettledLine{Sender: m.Sender, Text: m.Text, Mine: m.Mine, ReplyTo: m.ReplyTo, Thread: m.Thread}
		if t, err := time.Parse(time.RFC3339, m.At); err == nil {
			line.At = t.Format("01-02 15:04")
		}
		later = append(later, line)
		at = m.Pos
		if m.Mine && mine == "" {
			mine = m.Pos
		}
	}
	if len(later) == 0 {
		return "", "", "", "", false
	}
	v, ok := s.askSettledVerdict(ctx, snap.title, snap.summary, snap.context, later)
	if !ok {
		return "", "", "", "", false
	}
	switch {
	case v.state == SettledReplied && mine != "":
		return SettledReplied, v.why, "", mine, true
	case v.state == SettledReplied || v.state == SettledOver:
		return SettledOver, v.why, "", at, true
	case v.state == settledCommitted && mine != "":
		return settledCommitted, v.why, v.todo, mine, true
	}
	return "", "", "", "", true // open, or a commitment nobody but the owner could make
}

// settledVerdict is the settle model's answer: state replied, over, committed or open; why its short reason; todo
// the follow-up a committed owner took on.
type settledVerdict struct{ state, why, todo string }

// askSettledVerdict asks the triage model (prompts/inbox/settled.md) about an event and what came after it. ok is
// false when the model could not be asked or answered no known state.
func (s *Service) askSettledVerdict(ctx context.Context, title, summary, context string, later []prompts.InboxSettledLine) (settledVerdict, bool) {
	hello := s.hello(ctx)
	system := prompts.RenderInboxSettled(prompts.InboxSettled{Language: answerLanguage(hello.Locale), Owner: hello.Owner})
	input := prompts.RenderInboxSettledInput(prompts.InboxSettledInput{Language: answerLanguage(hello.Locale), Title: title, Summary: summary,
		Context: context, Later: later})
	var out struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
		Todo   string `json:"todo"`
	}
	if err := s.inboxModelJSON(ctx, purposeTriage, system, input, 0, &out); err != nil {
		s.logf("inbox: asking whether %q is over: %v", clip(title, 40), err)
		return settledVerdict{}, false
	}
	switch out.State {
	case SettledReplied, SettledOver, settledCommitted, "open":
		return settledVerdict{state: out.State, why: clip(oneLine(out.Reason), 30), todo: clip(oneLine(out.Todo), 200)}, true
	}
	return settledVerdict{}, false
}
