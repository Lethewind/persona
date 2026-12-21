package channelpace

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// AskFlowPort is what the text-ask fan-out needs from the root: the locked ask
// book, the channel's runs for the approval reply target, the binding
// generation fence and the terminal-occurrence guard, and the send effect.
// GenerationLocked and EndedForLocked assume the caller holds the book lock.
type AskFlowPort interface {
	AskBook
	Send(ctx context.Context, id, ref, text, kind, replyTo string) error
	Runs(id string) []channel.Run
	GenerationLocked(id string) uint64
	EndedForLocked(ix proto.Interaction) bool
}

// AskInChannel sends one interaction card as a text ask to id unless that
// occurrence is already known. A send failure means the channel is not there
// yet, so the ask is not remembered (the app still has the card). An
// answerable ask is appended only when the binding generation and the
// terminal-occurrence guard still hold under the book lock.
func AskInChannel(ctx context.Context, p AskFlowPort, id string, ix proto.Interaction) {
	p.Lock()
	p.LoadState(ctx)
	known := slices.ContainsFunc(p.Asks(), func(a *channel.Ask) bool {
		return a.Channel == id && SameAskOccurrence(a, ix)
	})
	generation := p.GenerationLocked(id)
	now := p.Now()
	p.Unlock()
	if known {
		return
	}
	a := channel.NewAsk(id, ix, now)
	text, answerable := channel.AskText(p.BotLang(ctx), ix, a)
	reply := channel.ApprovalReplyTo(p.Runs(id), ix.MachineID, ix.SessionID)
	if err := p.Send(ctx, id, "ask:"+ix.ID, text, channel.OutAsk, reply); err != nil {
		return // not asked there (nowhere to send to yet): the app has it
	}
	if !answerable {
		return
	}
	p.Lock()
	if !p.EndedForLocked(ix) && p.GenerationLocked(id) == generation &&
		!slices.ContainsFunc(p.Asks(), func(x *channel.Ask) bool {
			return x.Channel == id && SameAskOccurrence(x, ix)
		}) {
		p.SetAsks(append(p.Asks(), a))
		_ = p.SaveStateLocked(ctx)
	}
	p.Unlock()
}

// InteractionEnded drops the channel asks naming ix and remembers each as a
// late-answer marker unless inChat (the owner wrote into the conversation, so
// their next words are not a late answer). The book is loaded only when the
// root has loaded its state; a process that never loaded asks has nothing to
// drop.
func InteractionEnded(ctx context.Context, b AskBook, ix proto.Interaction, inChat bool) {
	b.Lock()
	defer b.Unlock()
	if !b.StateLoaded() {
		return
	}
	n := len(b.Asks())
	b.SetAsks(slices.DeleteFunc(b.Asks(), func(a *channel.Ask) bool {
		if !SameAskOccurrence(a, ix) {
			return false
		}
		if !inChat {
			b.NoteEndedLocked(a)
		}
		return true
	}))
	if len(b.Asks()) != n {
		_ = b.SaveStateLocked(ctx)
	}
}
