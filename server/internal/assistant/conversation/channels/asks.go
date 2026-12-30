package channels

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// askSlots is the state half of channelpace's ask ports over the book. It never leaves this package: a caller hands in
// the other half, and gets the outcome.
type askSlots struct {
	b    *Book
	from *capabilitywire.Hold // whom an answer has to come from; nil: the channel cannot change hands
}

func (s askSlots) Lock()                          { s.b.mu.Lock() }
func (s askSlots) Unlock()                        { s.b.mu.Unlock() }
func (s askSlots) LoadState(ctx context.Context)  { s.b.loadStateLocked(ctx) }
func (s askSlots) StateLoaded() bool              { return s.b.stLoaded }
func (s askSlots) Asks() []*channel.Ask           { return s.b.st.Asks }
func (s askSlots) SetAsks(a []*channel.Ask)       { s.b.st.Asks = a }
func (s askSlots) NoteEndedLocked(a *channel.Ask) { s.b.marks.NoteEnded(a, s.b.now()) }
func (s askSlots) OwnerGeneration() int64 {
	if s.from != nil {
		return s.from.Tenure.Generation
	}
	return 0
}
func (s askSlots) SaveStateLocked(ctx context.Context) error {
	if s.from == nil || !s.b.stLoaded {
		return s.b.saveStateLocked()
	}
	return s.saveAsOwner(ctx, map[string]any{StateKey: s.b.st})
}

// saveAsOwner saves values from the owner alone, and without any only asks whether it is the owner now.
func (s askSlots) saveAsOwner(ctx context.Context, values map[string]any) error {
	return capabilitywire.SaveAsOwner(ctx, s.b.host.ChannelStore(), s.from, values)
}
func (s askSlots) BindingCurrent(r channelpace.Binding) bool {
	return s.b.currentLocked(r)
}
func (s askSlots) EndedAsks(id string) []*channel.Ask    { return s.b.marks.EndedAsks(id, s.b.now()) }
func (s askSlots) ForgetEnded(id string, a *channel.Ask) { s.b.marks.ForgetEnded(id, a) }
func (s askSlots) Now() time.Time                        { return s.b.now() }
func (s askSlots) Runs(id string) []channel.Run          { return s.b.Runs(id) }
func (s askSlots) GenerationLocked(id string) uint64     { return s.b.bindings.Generation(id) }
func (s askSlots) EndedForLocked(ix proto.Interaction) bool {
	return s.b.marks.EndedFor(ix)
}

type askBook struct {
	askSlots
	channelpace.AskPort
}

func (a askBook) ResolveAt(ctx context.Context, ch, askID string, r proto.Resolution, action string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	if err := a.saveAsOwner(ctx, nil); err != nil {
		return assistantwire.InteractionResolveReceipt{}, err
	}
	return a.AskPort.ResolveAt(ctx, ch, askID, r, action, expected)
}

type askFlow struct {
	askSlots
	channelpace.AskSender
}

func (f askFlow) AskInChannel(ctx context.Context, id string, ix proto.Interaction) {
	f.b.Ask(ctx, f.AskSender, id, ix)
}

type pressBook struct {
	askSlots
	channelpace.Presser
}

func (p pressBook) ResolveAt(ctx context.Context, ch, askID string, r proto.Resolution, action string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	return askBook{p.askSlots, p.Presser}.ResolveAt(ctx, ch, askID, r, action, expected)
}

// Answer takes message m as the answer to what waits in r's channel (channelpace.AnswerAsk). d is its delivery, nil
// for none: it is pinned, at r's generation then, before an answer goes out that cannot go out twice.
func (b *Book) Answer(ctx context.Context, p channelpace.AskPort, r channelpace.Binding, d *Delivery, m channel.Message, text, action string, reply func(string)) (bool, error) {
	var pin func() error
	slots := askSlots{b: b}
	if d != nil {
		slots.from = d.owner()
		pin = func() error {
			c := d.checkpoint
			c.SingleUse = true
			var kept map[string]any
			if slots.from != nil { // the owner's answer is kept with its receipt, or neither
				kept = map[string]any{StateKey: b.st}
			}
			return d.checkpointAt(ctx, r.Generation(), c, kept, slots.from)
		}
	}
	return channelpace.AnswerAsk(ctx, askBook{slots, p}, r, m, text, action, reply, pin)
}

// Ask asks card ix in channel id (channelpace.AskInChannel).
func (b *Book) Ask(ctx context.Context, p channelpace.AskSender, id string, ix proto.Interaction) {
	slots := askSlots{b: b, from: botport.ChannelHold(id, 0)}
	if slots.from != nil {
		st, ok := b.host.ChannelStore().(capabilitywire.TenureReader)
		if !ok {
			return
		}
		held, err := st.CapabilityTenure(ctx, slots.from.Capability)
		if err != nil || held.Owner != slots.from.Tenure.Owner || held.Extension != slots.from.Tenure.Extension {
			return
		}
		slots.from.Tenure = held
	}
	channelpace.AskInChannel(ctx, askFlow{slots, p}, id, ix)
}

// Press takes the owner's press of a button (channelpace.Press). It counts when it comes from the channel's owner now; what
// it saves and hands in asks again.
func (b *Book) Press(ctx context.Context, p channelpace.Presser, in assistantwire.ChannelPress) (out wire.ChannelPressResult, err error) {
	slots := askSlots{b: b, from: botport.ChannelHold(in.Channel, in.OwnerGeneration)}
	if err := slots.saveAsOwner(ctx, nil); err != nil {
		return out, channelpace.CallError(err)
	}
	return channelpace.Press(ctx, pressBook{slots, p}, in), nil
}

// CardEnded drops the asks of a card that is over (channelpace.InteractionEnded).
func (b *Book) CardEnded(ctx context.Context, p channelpace.AskPort, ix proto.Interaction, how string, inChat bool) {
	channelpace.InteractionEnded(ctx, askBook{askSlots{b: b}, p}, ix, how, inChat)
}

// CardAway keeps the asks of a card its computer put away (channelpace.InteractionAway).
func (b *Book) CardAway(ctx context.Context, ix proto.Interaction) {
	channelpace.InteractionAway(ctx, askBook{askSlots: askSlots{b: b}}, ix)
}

// CardBack has the asks of a card that is back wait for its answer again (channelpace.InteractionBack).
func (b *Book) CardBack(ctx context.Context, p channelpace.AskSender, ix proto.Interaction) {
	b.ScreenReopened(ix)
	channelpace.InteractionBack(ctx, askFlow{askSlots{b: b}, p}, ix)
}

// ---- the marks of cards, pushes and follows ----

// CatchUp compares the cards waiting at the hub with those heard of and asked for.
func (b *Book) CatchUp(ixs []proto.Interaction) channelpace.CatchUpResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	var asks []*channel.Ask
	if b.stLoaded {
		asks = b.st.Asks
	}
	return b.marks.CatchUp(ixs, slices.Clone(asks))
}

// Announced notes that card ix was raised; false when a later raising of it is known, or this one ended already.
func (b *Book) Announced(ix proto.Interaction) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.AcceptAnnouncement(ix)
}

// HoldAnnounced has card id not announced: something else asks it.
func (b *Book) HoldAnnounced(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks.HoldAnnounced(id)
}

// CardOver notes that card ix ended.
func (b *Book) CardOver(ix proto.Interaction) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks.ApplyEnded(ix, time.Now())
}

// Over reports whether card id ended lately.
func (b *Book) Over(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.Ended(id)
}

// OverFor reports whether this very asking of card ix ended lately.
func (b *Book) OverFor(ix proto.Interaction) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.EndedFor(ix)
}

// ScreenReopened lets a screen's card be asked again after its computer was away.
func (b *Book) ScreenReopened(ix proto.Interaction) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks.ReopenScreenEnd(ix)
}

// Pushed notes that a conversation's push reached channel ch.
func (b *Book) Pushed(ch, machine, session string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks.MarkPushed(ch, machine, session, b.now())
}

// PushedLately reports whether one did just now.
func (b *Book) PushedLately(ch, machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.PushedLately(ch, machine, session, b.now())
}

// Replied notes that a conversation replied to a chat's message itself.
func (b *Book) Replied(ch, machine, session, replyTo string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks.NoteRepliedIn(ch, machine, session, replyTo, b.now())
}

// RepliedLately reports whether it did so in channel ch just now.
func (b *Book) RepliedLately(ch, machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.RepliedLately(ch, machine, session, b.now())
}

// SendingAnswers is how many answers are going out now.
func (b *Book) SendingAnswers() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.AnsweringCount()
}

// NodeSessions notes which sessions a machine says Persona started.
func (b *Book) NodeSessions(machine string, list []proto.Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks.UpdateNodeOwned(machine, list)
}

// NodeStarted reports whether the machine last said so of session.
func (b *Book) NodeStarted(machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.NodeOwned(machine, session)
}

// Follow counts one more run on a conversation and reports whether it is the first: only then is the hub asked.
func (b *Book) Follow(machine, session string) (first bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.Follow(machine, session)
}

// Unfollow is the other end, and reports whether that was the last.
func (b *Book) Unfollow(machine, session string) (last bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.Unfollow(machine, session)
}

// FollowAsked notes whether the hub took a follow; one it did not is asked again after retry.
func (b *Book) FollowAsked(machine, session string, failed bool, retry time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks.FollowResult(machine, session, failed, time.Now().Add(retry))
}

// FollowRetryDue reports whether a failed follow is to be asked again now, once.
func (b *Book) FollowRetryDue(machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.TakeFollowRetry(machine, session, time.Now())
}

// Following are the conversations followed.
func (b *Book) Following() [][2]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.FollowKeys()
}

// Handover is what the next manager takes over: the answers and pushes of late that keep takes, at most limit each.
func (b *Book) Handover(keep func(time.Time) bool, limit int) (answered, pushed map[string]time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks.HandoverSnapshot(keep, limit)
}

// TakeOver is the other end.
func (b *Book) TakeOver(answered, pushed map[string]time.Time, keep func(time.Time) bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks.HandoverRestore(answered, pushed, keep)
}
