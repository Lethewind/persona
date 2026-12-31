package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/connector"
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

const (
	settleSpacing = time.Minute // passes start at most this often (rounds come every few seconds on chat events)
	settleAround  = 5           // messages either side of the event's newest the pass reads (the group tool cuts at 8 KB)
	settleTimeout = time.Minute // one item: the read and the model
)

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

// settleInbox looks, in the background, at up to source.SettlePerPass open "Needs you" events not looked at for the recheck
// interval, the longest unasked first, and files those handled elsewhere: a Lark event (grouped, or an ungrouped migrated
// direct chat) by reading its conversation, an item whose connector reported the user's reply or reaction by judging
// that. One pass at a time.
func (s *Service) settleInbox(ctx context.Context) {
	b := &s.inbox
	if s.models().PurposeDisabled(ctx, purposeTriageRecheck) || !b.settling.TryLock() { // rechecks switched off: no pass
		return
	}
	now, every := triagepace.Now(), triagepace.RecheckEvery(s.settings(ctx).InboxPaceSettings)
	if now.Sub(b.settlePass) < settleSpacing {
		b.settling.Unlock()
		return
	}
	b.settlePass = now
	todo := b.sources.SettleBatch(now, every)
	if len(todo) == 0 {
		b.settling.Unlock()
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer b.settling.Unlock()
		var filed []*ledger.Write
		var tell []*ledger.Write
		for _, r := range todo {
			response, conversation := b.sources.SettleBy(r)
			if !response && !conversation || s.models().PurposeDisabled(ctx, purposeTriageRecheck) { // switched off during the pass: the rest wait
				continue
			}
			judge := s.settleOne
			if response { // the connector reported the user's reply or reaction: judge that (inbox_owner_response.go)
				judge = s.judgeOwnerResponse
			}
			if w, closeTell := judge(ctx, r); w != nil {
				filed = append(filed, w)
				if closeTell {
					tell = append(tell, w)
				}
			}
		}
		// Undone when its row can't be written: the next pass finds it again.
		failed := s.inbox.SaveWrites(ctx, filed, "its filing as handled elsewhere")
		b.sources.SettleUndone(filed)
		for _, w := range tell {
			if !w.Undone() && !failed[w.Ref().ID()] {
				s.tellSoon(ctx, w.Ref())
			}
		}
	}()
}

// settleOne looks at one item: the filing when it filed it (and whether CloseHandling queued a stop notice), else nil.
func (s *Service) settleOne(ctx context.Context, r ledger.Ref) (*ledger.Write, bool) {
	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	allowed, visibilityErr := s.inboxRefModelAllowed(ctx, r)
	if visibilityErr != nil || !allowed {
		return nil, false
	}
	snap, ok := s.inbox.sources.Conversation(r)
	if !ok {
		return nil, false
	}

	var res struct {
		Result string `json:"result"`
	}
	args, _ := json.Marshal(map[string]any{"message": snap.Anchor(), "n": settleAround})
	err := s.appCall(ctx, AppInbox, inboxGroupTool, map[string]any{"source": snap.Connector(),
		"call": connector.GroupToolCall{Thread: snap.Thread(), Name: connector.GroupMessagesAround, Args: args}}, &res)
	if err != nil {
		if inboxcontext.SettleToolUnsupported(err) {
			s.inbox.sources.Ungrouped(snap.Connector())
		} else {
			s.logf("inbox: looking for %s handled elsewhere: %v", r.ID(), err)
		}
		return nil, false
	}
	msgs := settleMessages(res.Result)
	_, _, newest := snap.Verdict(settleIn(msgs))
	// The owner's own message after the event used to file it without a model; what it says decides now (#21483): an
	// answer files it, "I'll send it tomorrow" leaves it open with a to-do offered.
	if newest == "" || newest == snap.Asked() { // nothing after the event, or the model already said "open" to exactly these
		return nil, false
	}
	// What concerns the owner, or anything no grouping model read in the group's batches (it would see a close).
	if !snap.Concerns(s.inbox.pace.ModelRead(snap.Connector(), snap.Thread()), settleIn(msgs), triagepace.Named(append([]string{s.hello(ctx).Owner}, s.settings(ctx).OwnerAliases...))) {
		return nil, false // nothing after it concerns the owner (a group's own talk): it keeps its grade, no model asked
	}
	allowed, visibilityErr = s.inboxRefModelAllowed(ctx, r)
	if visibilityErr != nil || !allowed {
		return nil, false
	}
	how, why, todo, at, answered := s.askSettled(ctx, snap, msgs)
	if !answered { // a failed call is asked again next time
		return nil, false
	}
	return snap.Read(how, why, todo, at, newest, time.Now())
}

// settleIn is msgs as inboxcontext reads them.
func settleIn(msgs []settleMsg) []inboxcontext.SettleMessage {
	in := make([]inboxcontext.SettleMessage, len(msgs))
	for i, m := range msgs {
		in[i] = inboxcontext.NewSettleMessage(m.ID, m.Pos, m.At, m.Sender, m.Text, m.ReplyTo, m.Thread, m.Mine)
	}
	return in
}

// askSettled asks the triage model whether the event is over given what came after it (after settleFloor): how ""
// when it is not; at is the position the verdict rests on (the owner's first later message for a reply, else the
// newest later one); answered is false when the model could not be asked or said nothing usable. A "replied" with no
// message of the owner's after the event is taken as "over": the chain never says the owner replied when they didn't.
// A "committed" (the owner took on more work) comes back as how source.SettledCommitted, with todo the follow-up to offer.
func (s *Service) askSettled(ctx context.Context, snap source.Settling, msgs []settleMsg) (how, why, todo, at string, answered bool) {
	later, newestPos, mine := inboxcontext.BuildSettlePromptLines(inboxcontext.SettleFloor(snap.Item().SettledOf, snap.Item().Last), settleIn(msgs))
	if len(later) == 0 {
		return "", "", "", "", false
	}
	v, ok := s.askSettledVerdict(ctx, snap.Item().Title, snap.Item().Summary, snap.Item().Context, later)
	if !ok {
		return "", "", "", "", false
	}
	how, why, todo, at = inboxcontext.MapSettledVerdict(v.state, v.why, v.todo, mine, newestPos)
	return how, why, todo, at, true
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
	if err := s.inboxModelJSON(ctx, purposeTriageRecheck, system, input, 0, &out); err != nil {
		s.logf("inbox: asking whether %q is over: %v", clip(title, 40), err)
		return settledVerdict{}, false
	}
	switch out.State {
	case source.SettledReplied, source.SettledOver, source.SettledCommitted, "open":
		return settledVerdict{state: out.State, why: clip(oneLine(out.Reason), 30), todo: clip(oneLine(out.Todo), 200)}, true
	}
	return settledVerdict{}, false
}
