package orcahost

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/textlang"
)

// How the owner's answer to an item's card reaches the bot (docs/integrations/orca.md "Items as cards", #41191). An
// Orca that takes the owner's comment gets it (bots.items.owner.comment). Since 1.4.272 Orca takes one only from its
// own apps, and the local socket is not one: the answer then goes into the bot's chat as the owner's message, which
// Orca tells every bot to record on the item. It goes there once, whatever happens in between, and an answer that did
// not get there is never dropped: the question comes back as a new card that says why. What is known of a question is
// kept over a restart of the node (keepItems), an answer before it is sent.

const (
	// orcaItemTries is how often an answer is sent while Orca does not say whether it took it, each time as the same
	// operation; after that the owner is asked again and told so.
	orcaItemTries = 3
	// orcaItemQuestionMax bounds the question's line in the message, in bytes: an ask without decisions can open with a
	// paragraph.
	orcaItemQuestionMax = 300
)

// answerItem gives the owner's answer to card to the bot, and settles a, the question's entry under key, with what
// became of it.
func (b *Bridge) answerItem(ctx context.Context, key string, a *orcaItemAsk, it proto.OrcaBotItem, card, answer string) {
	lang := orcaItemLang(it, answer)
	m := orcawire.BotAnswer{Card: card, Lang: string(lang)}
	if !b.holdAnswer(key, a, m, time.Time{}) {
		return
	}
	if !b.takesNoComment() {
		// The card's id is the request's: an answer sent again lands once in Orca.
		err := b.c.AnswerBotItem(ctx, it.ItemID, it.Question.EventID, answer, card)
		switch {
		case ctx.Err() != nil:
			return // the next bridge goes on with what was kept
		case err == nil:
			b.itemAnswered(key, a)
			return
		case !orcaOwnerItemWriteRefused(err):
			b.logf("orca bridge: answering item %s: %v (offered again while it waits on the question)", it.ItemID, err)
			b.settleItem(key, a, orcaItemFailure(lang, err))
			return
		}
		b.noteNoComment()
	}
	chat, err := b.itemChat(ctx, a.bot, it)
	switch {
	case ctx.Err() != nil:
		return
	case errors.Is(err, orcart.ErrNotRunning):
		b.settleItem(key, a, orcaItemFailure(lang, err))
		return
	case err != nil || chat == "":
		b.logf("orca bridge: answering item %s: no open chat of its bot (%v)", it.ItemID, err)
		b.settleItem(key, a, i18n.T(lang, "node-orca-items.no_chat"))
		return
	}
	m.Chat, m.Words = chat, orcaItemWords(lang, it, answer)
	b.sendItemMessage(ctx, key, a, m)
}

// sendItemMessage sends m and settles a with what became of it. While Orca does not say whether it took it, the next
// read of the items sends the same operation again (offerItem) instead of asking the owner again.
func (b *Bridge) sendItemMessage(ctx context.Context, key string, a *orcaItemAsk, m orcawire.BotAnswer) {
	if !b.holdAnswer(key, a, m, time.Time{}) {
		return // the item may have moved on while Orca was refusing the comment
	}
	err := b.postItemMessage(ctx, m)
	if ctx.Err() != nil {
		return // the next bridge sends what was kept, as the same operation
	}
	if err != nil {
		b.logf("orca bridge: sending the answer to card %s into %s: %v", m.Card, m.Chat, err)
	}
	lang := i18n.Lang(m.Lang)
	switch {
	case err == nil:
		b.itemAnswered(key, a)
	case orcart.IsCode(err, "agent_session_operation_conflict"):
		// Orca knows this card's answer in other words or in another chat: whether that one arrived is not known, and
		// this one was not sent.
		b.settleItem(key, a, i18n.T(lang, "node-orca-items.unknown"))
	case orcart.Refused(err), m.Tries == 0 && errors.Is(err, orcart.ErrNotRunning):
		b.settleItem(key, a, orcaItemFailure(lang, err))
	default:
		if !errors.Is(err, orcart.ErrNotRunning) {
			m.Tries++
		}
		if m.Tries >= orcaItemTries {
			b.settleItem(key, a, i18n.T(lang, "node-orca-items.unknown"))
			return
		}
		b.holdAnswer(key, a, m, b.now())
	}
}

// postItemMessage sends m as the owner's message (agentSession.send, queued behind a running turn), at most once for
// its card: the operation id is made from the card's id alone, so a retry, a bridge started again and another day all
// send the same operation, and Orca does nothing for one it has taken, in whichever chat. The id's time says nothing:
// Orca keeps what it took of the messages for as long as the chat, and does not ask how old their ids are.
func (b *Bridge) postItemMessage(ctx context.Context, m orcawire.BotAnswer) error {
	w := b.write(m.Chat, "")
	w.OperationID = orcart.OperationID(time.UnixMilli(0), m.Card)
	defer b.wroteTo(m.Chat)
	return b.c.SendSession(ctx, w, m.Words, nil)
}

// itemChat is the chat an answer goes to: the one the item was raised in while it is open in Orca, else its bot's open
// Home Chat, "" when it has none.
func (b *Bridge) itemChat(ctx context.Context, bot string, it proto.OrcaBotItem) (string, error) {
	raised := string(it.ChatSessionID)
	b.mu.Lock()
	open := false
	for persona, orca := range b.orcaOf {
		open = open || orca == raised && !b.closed[persona]
	}
	b.mu.Unlock()
	if open {
		return raised, nil
	}
	home, _, _, err := b.c.BotHome(ctx, proto.OrcaRef(bot))
	return string(home), err
}

// takesNoComment reports that the Orca running now has refused an owner's comment from this socket. It is known for as
// long as that runtime runs: one started again, after an update too, is tried again.
func (b *Bridge) takesNoComment() bool {
	id := b.c.RuntimeID()
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	return id != "" && id == b.bots.noComment
}

// noteNoComment remembers that the Orca running now takes no owner's comment from this socket.
func (b *Bridge) noteNoComment() {
	id := b.c.RuntimeID()
	b.logf("orca bridge: this Orca takes no comment on a bot's item from here: answers go into the bot's chat")
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	b.bots.noComment = id
}

// itemAnswered settles a: the bot has the owner's answer. Orca lists the question until the bot has recorded that on its
// item, a turn later or never; the owner has done their part, so the bot's row asks it no more (BotRoster).
func (b *Bridge) itemAnswered(key string, a *orcaItemAsk) {
	b.changeItem(key, a, func() { a.answer, a.done, a.reached = nil, true, true })
	b.local.BotsChanged(nil)
}

// settleItem ends a without an answer that reached the bot: handed back or expired (failed ""), its question is not
// offered again while the item waits on it; else the next read offers it as a new card that starts with failed, why the
// bot did not get the last answer.
func (b *Bridge) settleItem(key string, a *orcaItemAsk, failed string) {
	b.changeItem(key, a, func() {
		a.answer = nil
		if failed == "" {
			a.done = true
			return
		}
		a.failed, a.retryAt = failed, b.now()
		a.over()
	})
}

// holdAnswer keeps m, the owner's answer to a, until it is known what became of it. The next read from at on sends it
// again; at zero, it is being sent now. False means the question is gone and the send must not start.
func (b *Bridge) holdAnswer(key string, a *orcaItemAsk, m orcawire.BotAnswer, at time.Time) bool {
	return b.changeItem(key, a, func() { a.answer, a.retryAt = &m, at })
}

// changeItem reports whether a was still current and the change was applied and kept.
func (b *Bridge) changeItem(key string, a *orcaItemAsk, change func()) bool {
	b.bots.keeping.Lock()
	defer b.bots.keeping.Unlock()
	b.bots.mu.Lock()
	known := b.bots.asks[key] == a
	if known {
		change()
	}
	b.bots.mu.Unlock()
	if known {
		b.keepItemsLocked()
	}
	return known
}

// keepItems has the node keep what is known of the questions. One on the phone is kept with its card and the session that
// is on: a bridge started again asks for the same one, and the hub goes on with it, answered meanwhile or not.
func (b *Bridge) keepItems() {
	b.bots.keeping.Lock()
	defer b.bots.keeping.Unlock()
	b.keepItemsLocked()
}

func (b *Bridge) keepItemsLocked() {
	kept := []orcawire.BotQuestion{}
	b.bots.mu.Lock()
	for key, a := range b.bots.asks {
		if a.attempt > 0 || a.done || a.answer != nil || a.card != "" {
			kept = append(kept, orcawire.BotQuestion{Key: key, Bot: a.bot, Attempt: a.attempt, Card: a.card, Session: a.session,
				Done: a.done, Reached: a.reached, Failed: a.failed, Answer: a.answer})
		}
	}
	b.bots.mu.Unlock()
	slices.SortFunc(kept, func(x, y orcawire.BotQuestion) int { return strings.Compare(x.Key, y.Key) })
	b.local.KeepBotQuestions(kept)
}

// knownItems takes over, once, what the bridge before this one kept (keepItems). An answer that had no chat yet may
// have reached Orca as the owner's comment: its question comes back and says so.
func (b *Bridge) knownItems() {
	b.bots.known.Do(func() {
		kept := b.local.BotQuestions()
		b.bots.mu.Lock()
		defer b.bots.mu.Unlock()
		if b.bots.asks == nil {
			b.bots.asks = map[string]*orcaItemAsk{}
		}
		for _, q := range kept {
			a := &orcaItemAsk{bot: q.Bot, retryAt: b.now(), attempt: q.Attempt, card: q.Card, session: q.Session,
				done: q.Done, reached: q.Reached, failed: q.Failed, answer: q.Answer}
			if m := a.answer; m != nil && m.Chat == "" {
				a.answer, a.failed = nil, i18n.T(i18n.Lang(m.Lang), "node-orca-items.unknown")
				a.over()
			}
			b.bots.asks[q.Key] = a
		}
	})
}

// orcaItemFailure is why an answer did not reach the bot, in lang; "" for no error.
func orcaItemFailure(lang i18n.Lang, err error) string {
	var e *orcart.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, orcart.ErrNotRunning):
		return i18n.T(lang, "node-orca-items.not_running")
	case orcart.Refused(err) && errors.As(err, &e):
		return i18n.T(lang, "node-orca-items.refused", i18n.Args{"detail": cmp.Or(strings.TrimSpace(e.Message), e.Code)})
	}
	return i18n.T(lang, "node-orca-items.unknown")
}

// orcaItemLang is the language an item is written in, as far as its question, title and the owner's answer tell; else
// English.
func orcaItemLang(it proto.OrcaBotItem, answer string) i18n.Lang {
	return i18n.Resolve(textlang.Of(joinParagraphs(answer, it.Title, it.Question.Text))).Or(i18n.En)
}

// orcaItemWords is an item's answer as the owner's message in the bot's chat: which item, by number and title, then a
// line for each question answered, "<its first line> → <answer>" (Orca's own form for several). Words typed for an ask
// with several decisions go as they are. It is no prompt (docs/assistant/prompts.md): it tells the bot nothing but what
// the owner answered, and the owner reads it in the chat as their own words.
func orcaItemWords(lang i18n.Lang, it proto.OrcaBotItem, answer string) string {
	q := it.Question
	question := ""
	switch len(q.Decisions) {
	case 0:
		question = cmp.Or(orcaQuestionLine(q.Text), orcaQuestionLine(q.Gist))
	case 1:
		question = orcaQuestionLine(q.Decisions[0].Question)
	}
	if question != "" {
		answer = textfmt.Cut(question, orcaItemQuestionMax) + " → " + answer
	}
	return i18n.T(lang, "node-orca-items.message", i18n.Args{"number": it.Number, "title": i18n.Verbatim(strings.TrimSpace(it.Title))}) +
		"\n" + answer
}
