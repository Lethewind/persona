package channelpace

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The messages with buttons: sending one, and saying on it how its question ended. What waits is the ask book's, as for a
// question in text; channel.Ask.MessageID is the message its buttons are on.

// CardPort is what a question with buttons needs from the root. No method is called under the book lock.
type CardPort interface {
	// DrawsButtons: channel id takes questions with buttons (asks: buttons).
	DrawsButtons(ctx context.Context, id string) bool
	// CardRules are ButtonApprovable's arguments for ix.
	CardRules(ix proto.Interaction) (settingsCard bool, uiConfirmTool string)
	// SendCard sends text with ask's buttons, once: channel.ErrNoButtons says that nothing was sent because the chat app
	// takes no buttons or text needs more than one message; after any other error the message may be there.
	SendCard(ctx context.Context, id, ref, text, replyTo string, ask *wire.ChannelAsk) (messageID string, err error)
	// EditCard replaces a message's text and takes its buttons off, in the background.
	EditCard(id, messageID, text string)
}

// maxOverText is how much of a question its message keeps once it is over, in characters.
const maxOverText = 1200

// takeDown has the message with a's buttons say how the question ended, in place of the buttons. a is no longer in the
// book, or a copy of one that is.
func takeDown(p CardPort, a channel.Ask, how string) {
	if a.MessageID != "" {
		p.EditCard(a.Channel, a.MessageID, how+"\n\n"+channel.Clip(a.Text, maxOverText))
	}
}

// overText is how a question ended when no more is known.
func overText(l i18n.Lang) string { return EndedHow(l, proto.Interaction{}, nil, nil) }

// sendAsk asks ix in channel id, with buttons where the channel draws them and the question has some, else in text.
// waits is channel.AskText's, and true for a choice of sender without its buttons, which goes to the app.
func sendAsk(ctx context.Context, p AskFlowPort, id string, ix proto.Interaction) (a *channel.Ask, waits bool, err error) {
	l, reply, ref := p.BotLang(ctx), channel.ApprovalReplyTo(p.Runs(id), ix.MachineID, ix.SessionID), "ask:"+ix.ID
	if gen := p.OwnerGeneration(); gen != 0 {
		reply = ""
		ref += ":" + strconv.FormatInt(gen, 10)
	}
	if p.DrawsButtons(ctx, id) {
		a = channel.NewAsk(id, ix, p.Now())
		settingsCard, uiConfirmTool := p.CardRules(ix)
		var ask *wire.ChannelAsk
		if a.Text, waits, ask = ButtonAsk(l, ix, a, settingsCard, uiConfirmTool); ask == nil {
			return a, waits, p.Send(ctx, id, ref, a.Text, channel.OutAsk, reply)
		}
		if a.MessageID, err = p.SendCard(ctx, id, ref+":"+ask.Token, a.Text, reply, ask); !errors.Is(err, channel.ErrNoButtons) {
			return a, waits, err
		}
		if len(ix.SenderOptions) > 0 { // as in ButtonAsk: a typed yes would not say which
			a.Text = channel.RefuseInApp(l, ix, a)
			return a, true, p.Send(ctx, id, ref, a.Text, channel.OutAsk, reply)
		}
	}
	a = channel.NewAsk(id, ix, p.Now())
	a.Text, waits = channel.AskText(l, ix, a)
	return a, waits, p.Send(ctx, id, ref, a.Text, channel.OutAsk, reply)
}

type nextAskStep struct {
	step   int
	before channel.Ask
	answer string
	text   string
}

// prepareNextAskLocked captures the completed step's card snapshot and clears
// MessageID before persisting the step transition, so concurrent completions or
// endings cannot double-edit the previous card or observe a stale MessageID.
func prepareNextAskLocked(l i18n.Lang, a *channel.Ask) nextAskStep {
	step, before := a.Step, *a
	if step <= 0 || step >= len(a.Questions) {
		return nextAskStep{}
	}
	answer := a.Answers[a.Questions[step-1].Question]
	before.Answers = nil // detach mutable map reference before leaving the lock
	a.MessageID, a.Text = "", channel.QuestionText(l, a, step)
	return nextAskStep{step: step, before: before, answer: answer, text: a.Text}
}

// askNext asks the question a is at now, the one before it answered: that one's message says the answer, and this one
// comes with its own buttons, or through reply where it has none.
func askNext(ctx context.Context, b AskBook, a *channel.Ask, next nextAskStep, reply func(string)) {
	l := b.BotLang(ctx)
	takeDown(b, next.before, i18n.T(l, "channel-asks.press_chose", i18n.Args{"answer": i18n.Verbatim(next.answer)}))
	if next.text == "" {
		return
	}
	b.Lock()
	waits := a.Step == next.step && slices.Contains(b.Asks(), a)
	b.Unlock()
	if !waits {
		return
	}
	ask := stepAsk(l, &next.before)
	if ask == nil || !b.DrawsButtons(ctx, next.before.Channel) {
		reply(next.text)
		return
	}
	ref := "ask:" + next.before.ID + ":" + ask.Token + ":" + ask.Actions[0].ID
	if next.before.OwnerGeneration != 0 {
		ref += ":" + strconv.FormatInt(next.before.OwnerGeneration, 10)
	}
	message, err := b.SendCard(ctx, next.before.Channel, ref, next.text, "", ask)
	if errors.Is(err, channel.ErrNoButtons) {
		reply(next.text)
		return
	}
	if err != nil {
		return // it may be there: a second one would ask twice
	}
	b.Lock()
	waits = a.Step == next.step && slices.Contains(b.Asks(), a)
	if waits {
		a.MessageID = message
		_ = b.SaveStateLocked(ctx)
	}
	b.Unlock()
	if !waits { // answered or over while it was on its way
		before := next.before
		before.MessageID, before.Text = message, next.text
		takeDown(b, before, overText(l))
	}
}
