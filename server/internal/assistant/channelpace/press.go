package channelpace

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PressPort is what a press needs: the locked ask book and the rest of the assistant.
type PressPort interface {
	AskFlowPort
	Presser
}

// Presser is the half of a press outside the ask book.
type Presser interface {
	NotifyPort
	AskSender
	// PendingCards are the questions waiting now, of every computer.
	PendingCards(ctx context.Context) ([]proto.Interaction, error)
}

// pressWait is how long a press waits for its result before the owner is told that it is being worked on.
const pressWait = 2 * time.Second

// pressFor is how long the answer of a press may take.
const pressFor = time.Minute

// Press takes the owner's press of a button and says what to show them. The manager has checked that the owner pressed and
// gave the press a single-use action for the card its token names; here it has to be a button of the question waiting
// now. The question's message is the ending's to change (InteractionEnded), whoever answered it.
func Press(ctx context.Context, p PressPort, in assistantwire.ChannelPress) wire.ChannelPressResult {
	l := p.BotLang(ctx)
	say := func(status wire.ChannelPressStatus, text string) wire.ChannelPressResult {
		return wire.ChannelPressResult{Status: status, Text: text}
	}
	over := say(wire.ChannelPressStatusOver, i18n.T(l, "channel-asks.press_gone"))
	tryAgain := say(wire.ChannelPressStatusRefused, i18n.T(l, "channel-asks.press_try_again"))
	cards, err := p.PendingCards(ctx)
	if err != nil {
		return tryAgain
	}
	names := func(id string, at time.Time) bool { return in.Token == channel.AskToken(in.Channel, id, at) }
	i := slices.IndexFunc(cards, func(ix proto.Interaction) bool { return names(ix.ID, ix.CreatedAt) })
	p.Lock()
	p.LoadState(ctx)
	if !p.StateLoaded() {
		p.Unlock()
		return tryAgain
	}
	var a *channel.Ask
	if j := slices.IndexFunc(p.Asks(), func(a *channel.Ask) bool { return a.Channel == in.Channel && names(a.ID, a.CreatedAt) }); j >= 0 {
		a = p.Asks()[j]
	}
	// A current process can still deliver a click from an earlier card. Never
	// reconstruct an authority-bearing button from the question alone.
	if in.OwnerGeneration != 0 && p.OwnerGeneration() != 0 && (a == nil || a.MessageID == "" || a.MessageID != string(in.MessageID) || a.OwnerGeneration != in.OwnerGeneration) {
		p.Unlock()
		return over
	}
	step := 0
	if a != nil {
		step = a.Step
		if a.Kind == proto.IxQuestion {
			if step < 0 {
				step = 0
			} else if len(a.Questions) > 0 && step == len(a.Questions) {
				// Heal a persisted final-step ask after a crash between ReadAnswer and ResolveAt.
				step = len(a.Questions) - 1
			}
		}
	}
	p.Unlock()
	switch {
	case i < 0 && a != nil && p.PutAwayIDs()[a.ID]:
		return say(wire.ChannelPressStatusRefused, fleetview.EndedText(l, proto.DismissedUnreadable, ""))
	case i < 0:
		return over
	case a == nil && !mayBeAsked(ctx, p, in.Channel, cards[i]):
		return over // its message is older than what the channel may show now
	case a == nil && len(cards[i].Questions) > 1:
		return tryAgain // its message has just gone out, and the answers so far are the ask's to keep
	}
	ix := cards[i]
	settingsCard, uiConfirmTool := p.CardRules(ix)
	answer, confirm, ok := ButtonPress(l, in.Channel, ix, step, settingsCard, uiConfirmTool, in.Token, in.Button, in.Confirmed)
	switch {
	case !ok:
		return over
	case confirm != "":
		return say(wire.ChannelPressStatusConfirm, confirm)
	}
	if len(answer.Answers) > 0 && len(ix.Questions) > 1 {
		p.Lock()
		healedNeg := a.Kind == proto.IxQuestion && a.Step < 0 && step == 0
		healedFinal := a.Kind == proto.IxQuestion && len(a.Questions) > 0 && a.Step == len(a.Questions) && step == len(a.Questions)-1
		if (!healedNeg && !healedFinal && a.Step != step) || !slices.Contains(p.Asks(), a) { // pressed twice, or typed meanwhile
			p.Unlock()
			return over
		}
		answers := map[string]string{}
		maps.Copy(answers, a.Answers)
		maps.Copy(answers, answer.Answers)
		if step+1 < len(ix.Questions) {
			undo := takeBack(a)
			a.Answers, a.Step, a.At = answers, step+1, p.Now()
			next := prepareNextAskLocked(l, a)
			if err := p.SaveStateLocked(ctx); err != nil && p.OwnerGeneration() != 0 {
				undo()
				p.Unlock()
				return tryAgain
			}
			p.Unlock()
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ChannelSendTimeout)
				defer cancel()
				askNext(ctx, p, a, next, func(text string) { _ = p.Tell(ctx, in.Channel, "", text, channel.OutNote) })
			}()
			return say(wire.ChannelPressStatusAnswered, channel.Answered(l, answer))
		}
		answer.Answers = answers // not a.Answers: a last choice that is refused must not be saved with the rest
		p.Unlock()
	}
	done := make(chan wire.ChannelPressResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pressFor)
		defer cancel()
		done <- resolvePress(ctx, p, in, ix, answer)
	}()
	wait := time.NewTimer(pressWait)
	defer wait.Stop()
	select {
	case r := <-done:
		return r
	case <-wait.C:
	}
	go func() {
		if r := <-done; r.Status != wire.ChannelPressStatusAnswered { // else the message says it
			tellCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ChannelSendTimeout)
			defer cancel()
			_ = p.Tell(tellCtx, in.Channel, string(in.MessageID), r.Text, channel.OutNote)
		}
	}()
	return say(wire.ChannelPressStatusProcessing, i18n.T(l, "channel-asks.press_processing"))
}

// resolvePress hands answer in with the press's action, which the manager takes once and only for this asking of ix.
func resolvePress(ctx context.Context, p PressPort, in assistantwire.ChannelPress, ix proto.Interaction, answer proto.Resolution) wire.ChannelPressResult {
	l := p.BotLang(ctx)
	receipt, err := p.ResolveAt(ctx, in.Channel, ix.ID, answer, in.Action, &ix.CreatedAt)
	switch {
	case err != nil:
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusRefused, Text: i18n.T(l, "assistant-channels_plugin.answer_not_sent",
			i18n.Args{"error": textfmt.Clip(textfmt.OneLine(err.Error()), 200)})}
	case !receipt.OK && receipt.Reason == assistantwire.InteractionResolveReasonUnreadable:
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusRefused, Text: fleetview.EndedText(l, receipt.EndedKey(), "")}
	case !receipt.OK:
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusOver, Text: fleetview.EndedText(l, receipt.EndedKey(), "assistant-channels_plugin.answered_elsewhere")}
	}
	p.Lock()
	p.ForgetEnded(in.Channel, channel.NewAsk(in.Channel, ix, p.Now())) // answered here: a reply after it is no late answer
	p.Unlock()
	return wire.ChannelPressResult{Status: wire.ChannelPressStatusAnswered, Text: channel.Answered(l, answer)}
}

// mayBeAsked says whether channel id may be asked ix now, as when it is announced (InteractionFanout).
func mayBeAsked(ctx context.Context, p NotifyPort, id string, ix proto.Interaction) bool {
	return slices.ContainsFunc(p.TextChannels(ctx), func(v channel.View) bool {
		return v.ID == id && asksOf(ctx, p, v, ix, func() bool { return p.IxSensitive(ctx, ix) })
	})
}
