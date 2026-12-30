package channelpace

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ErrAdmissionChanged reports that the channel binding generation moved while a reply was being handled. The root maps
// it back to its own sentinel so the delivery loop's errors.Is classification is unchanged.
var ErrAdmissionChanged = errors.New("the channel admission changed")

// Retry asks the root delivery loop to retry the admission after a transient read failure.
type Retry struct{ err error }

// NewRetry wraps a transient cause for the root delivery retry classification.
func NewRetry(err error) *Retry { return &Retry{err: err} }

func (e *Retry) Error() string { return e.err.Error() }
func (e *Retry) Unwrap() error { return e.err }

// Cause returns the transient error the root wraps in its delivery retry type.
func (e *Retry) Cause() error { return e.err }

// EndedAskFor is how long a reply to a text ask that ended elsewhere is still read as a late answer to it, also while an ask
// from before it waits.
const EndedAskFor = 10 * time.Minute

// AskBook is the locked channel ask state plus the hub and reply effects AnswerAsk needs. Lock/Unlock bracket the
// book; every method but AskPort's runs under it unless it says otherwise. The state half belongs to the book's owner
// (conversation/channels), which joins it with the caller's AskPort.
type AskBook interface {
	Lock()
	Unlock()
	LoadState(ctx context.Context)
	// StateLoaded reports whether the asks are in memory.
	StateLoaded() bool
	Asks() []*channel.Ask
	SetAsks([]*channel.Ask)
	NoteEndedLocked(*channel.Ask)
	SaveStateLocked(ctx context.Context) error
	// A nonzero OwnerGeneration says that the answers come from the owner of a channel that can change hands: SaveStateLocked saves for that owner
	// alone, and an answer that is not saved is not taken.
	OwnerGeneration() int64
	BindingCurrent(Binding) bool
	EndedAsks(id string) []*channel.Ask    // that ended just now without being answered in the channel
	ForgetEnded(id string, a *channel.Ask) // nil: all of them
	Now() time.Time
	AskPort
}

// AskPort is the half of an ask outside the book: what waits at the hub, the answer handed in, and the cards. It never
// runs under the book's lock.
type AskPort interface {
	PendingIDs(ctx context.Context) map[string]time.Time
	ResolveAt(ctx context.Context, ch, askID string, r proto.Resolution, action string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error)
	BotLang(ctx context.Context) i18n.Lang
	// PutAwayIDs are the cards a computer put away: they may come back.
	PutAwayIDs() map[string]bool
	CardPort
}

// notOpen says that nothing took an answer, without a word on who ended the question.
const notOpen = "assistant-codex_delivery.gone"

// AnswerAsk takes the owner's message as the answer to the latest thing asked in the channel; false when nothing waits
// (or what waited was answered elsewhere), so the message is then ordinary. singleUseCheckpoint is nil when there is
// no delivery in flight; reply delivers the localized text to the caller's note sink or delivery notice.
func AnswerAsk(ctx context.Context, b AskBook, binding Binding, m channel.Message, text, action string, reply func(string), singleUseCheckpoint func() error) (bool, error) {
	if text == "" || b.OwnerGeneration() != 0 && (m.ChatKind == channel.ChatKindGroup || m.ChatKind == channel.ChatKindTopic) {
		return false, nil
	}
	id := binding.Channel()
	b.Lock()
	b.LoadState(ctx)
	var existing map[*channel.Ask]struct{}
	waits := false
	for _, x := range b.Asks() {
		if x.Channel == id {
			waits = true
		}
		if existing == nil {
			existing = make(map[*channel.Ask]struct{}, len(b.Asks()))
		}
		existing[x] = struct{}{}
	}
	b.Unlock()
	if !waits {
		return AnsweredElsewhere(ctx, b, id, m, text, reply), nil
	}
	putAway := b.PutAwayIDs()
	pending := b.PendingIDs(ctx)       // before the book lock: a hub call is never made under it
	maps.Copy(putAway, b.PutAwayIDs()) // a card can go or come back in between
	l := b.BotLang(ctx)
	if pending == nil {
		if singleUseCheckpoint != nil {
			return true, NewRetry(errors.New("the pending channel questions could not be read"))
		}
		return false, nil
	}
	b.Lock()
	if !b.BindingCurrent(binding) {
		b.Unlock()
		return true, ErrAdmissionChanged
	}
	n, changed := len(b.Asks()), false
	var over []func()
	defer func() { // after the lock
		for _, f := range over {
			f()
		}
	}()
	end := func(a channel.Ask, how string) { over = append(over, func() { takeDown(b, a, how) }) }
	askedAfterSnapshot := func(x *channel.Ask) bool {
		if _, known := existing[x]; known {
			return false
		}
		at, ok := pending[x.ID]
		return !ok || (!x.CreatedAt.IsZero() && !at.IsZero() && x.CreatedAt.After(at))
	}
	asks := slices.DeleteFunc(b.Asks(), func(a *channel.Ask) bool {
		if askedAfterSnapshot(a) {
			return false // asked after PendingIDs was read; not missing from the hub
		}
		at, ok := pending[a.ID]
		if !ok && putAway[a.ID] && a.AwayAt.IsZero() { // InteractionAway has not said so yet
			a.AwayAt, changed = b.Now(), true
		}
		if !a.AwayAt.IsZero() {
			if ok && at.After(a.CreatedAt) && a.MessageID == "" { // its card is back, though InteractionBack has not said so yet
				a.AwayAt, a.CreatedAt, changed = time.Time{}, at, true
			}
			if ok || b.Now().Sub(a.AwayAt) < awayAskFor {
				return false
			}
			end(*a, i18n.T(l, notOpen))
			return true
		}
		if ok && (a.CreatedAt.IsZero() || a.CreatedAt.Equal(at)) {
			return false // a timestamp-less persisted ask retains its legacy ID-only cleanup
		}
		b.NoteEndedLocked(a) // its interaction.ended was missed, or this ID now names a different occurrence
		end(*a, overText(l))
		return true
	})
	b.SetAsks(asks)
	var a *channel.Ask
	for _, x := range b.Asks() {
		if askedAfterSnapshot(x) {
			continue // asked after PendingIDs was read: this reply predates it
		}
		switch away := !x.AwayAt.IsZero(); {
		case x.Channel != id:
		case x.Refused != "" && !away && !channel.ReadsAsAnswer(x, text):
			a = nil // an ordinary message: the owner saw this card last, so the words are for no question from before it
		case (x.Later || away) && !channel.ReadsAsAnswer(x, text):
		case away && len(m.Images)+len(m.Files) > 0:
			a = nil // the conversation gets it, with what it carries: it was not meant for an earlier question either
		default:
			a = x // the latest one asked that this reply may answer
		}
	}
	if len(b.Asks()) != n || changed {
		_ = b.SaveStateLocked(ctx)
	}
	if late := lateFor(b, id, text, a); a != nil && len(late) > 0 { // it must not reach a, asked before what it is for
		if len(m.Images)+len(m.Files) > 0 {
			b.Unlock()
			return false, nil
		}
		said := i18n.T(l, "assistant-channels_plugin.answered_elsewhere")
		if waits := channel.StillAsks(l, a); waits != "" && a.AwayAt.IsZero() {
			said += "\n\n" + i18n.T(l, "assistant-channels_plugin.earlier_waits", i18n.Args{"question": i18n.Verbatim(waits)})
			b.ForgetEnded(id, nil) // told what the next reply answers: nothing that ended comes before it
		} else {
			forgetLatest(b, id, late)
		}
		b.Unlock()
		reply(said)
		return true, nil
	}
	if a == nil {
		b.Unlock()
		return AnsweredElsewhere(ctx, b, id, m, text, reply), nil
	}
	if !a.AwayAt.IsZero() { // nothing takes this answer now, and it must not reach an earlier question
		why := fleetview.EndedText(l, proto.DismissedUnreadable, "")
		if _, up := pending[a.ID]; !putAway[a.ID] && !up { // the terminal went on, or this manager started again since: nobody waits for the card any more
			why = i18n.T(l, notOpen)
			b.SetAsks(slices.DeleteFunc(b.Asks(), func(x *channel.Ask) bool { return x == a }))
			end(*a, why)
			_ = b.SaveStateLocked(ctx)
		}
		b.Unlock()
		reply(channel.AskHead(l, a) + why)
		return true, nil
	}
	undo := takeBack(a)
	// A question ask can sit at its final step while it is otherwise still pending: after a crash between ReadAnswer
	// and its resolve, or while the final resolve is still in flight. ReadAnswer only says "answer it in the app"
	// there, so step its last question back first, letting this reply finish it.
	if a.Kind == proto.IxQuestion {
		if a.Step < 0 {
			a.Step = 0
		} else if len(a.Questions) > 0 && a.Step == len(a.Questions) {
			RewindLastAnswer(a)
		}
	}
	r, done, again := channel.ReadAnswer(l, a, text)
	if done && r.Answers != nil {
		// ReadAnswer returns the ask's own Answers map by reference. The resolve runs without the channel lock and
		// marshals this map for the hub call, while another reply could meanwhile heal or rewind the same ask; detach
		// the resolution's copy here under the lock so the two never touch the same map concurrently.
		r.Answers = maps.Clone(r.Answers)
	}
	var next nextAskStep
	if !done && again == "" {
		a.At = b.Now() // asked now: what ended before this is not what a number answers
		a.OwnerGeneration = b.OwnerGeneration()
		next = prepareNextAskLocked(l, a)
	}
	// Where the channel has an owner, the checkpoint keeps what the answer changed too, or neither.
	if singleUseCheckpoint != nil {
		err := error(NewRetry(errors.New("the channel state is being read again")))
		if b.StateLoaded() || b.OwnerGeneration() == 0 {
			err = singleUseCheckpoint()
		}
		if err != nil {
			undo()
			b.Unlock()
			return true, err
		}
	}
	askID, createdAt := a.ID, a.CreatedAt
	_ = b.SaveStateLocked(ctx)
	b.Unlock()
	switch {
	case again != "":
		reply(again)
		return true, nil
	case !done:
		askNext(ctx, b, a, next, reply)
		return true, nil
	}
	var expected *time.Time
	if !createdAt.IsZero() {
		at := createdAt
		expected = &at
	}
	receipt, err := b.ResolveAt(ctx, id, askID, r, action, expected)
	how := channel.Answered(l, r) // what the owner is told, and the message says
	if !receipt.OK {
		how = fleetview.EndedText(l, receipt.EndedKey(), "assistant-channels_plugin.answered_elsewhere")
	}
	sameOccurrence := func(x *channel.Ask) bool {
		return x.ID == askID && x.CreatedAt.Equal(createdAt)
	}
	b.Lock()
	// Its card went while the reply was on its way, put away or not said yet (pending): it may come back, and if it ended
	// for good, InteractionEnded drops the ask.
	left := !receipt.OK && (receipt.Reason == assistantwire.InteractionResolveReasonUnreadable || receipt.Status == "pending")
	if err == nil {
		b.SetAsks(slices.DeleteFunc(b.Asks(), func(x *channel.Ask) bool {
			gone := sameOccurrence(x) && !left
			if gone && x.Channel == id { // its interaction.ended has not come: that would say it on the message
				end(*x, how)
			}
			return gone
		}))
		b.ForgetEnded(id, &channel.Ask{ID: askID, CreatedAt: createdAt}) // answered here: interaction.ended came before the resolve returned
	} else {
		// The answer never reached the hub: keep the ask so the owner can send it again, instead of losing a
		// multi-question ask's answers so far. ReadAnswer took its last question's answer and moved Step on; step back
		// only while this exact occurrence still waits in the book.
		if slices.Contains(b.Asks(), a) && sameOccurrence(a) {
			RewindLastAnswer(a)
		}
	}
	more := 0
	for _, x := range b.Asks() {
		// On a failed resolve this ask is still in the list and is the one the note is about: it is not "more".
		if x.Channel == id && x.AwayAt.IsZero() && !sameOccurrence(x) {
			more++
		}
	}
	if err == nil { // else the owner is asked to send it again
		forgetUnneeded(b, id)
	}
	_ = b.SaveStateLocked(ctx)
	b.Unlock()
	switch {
	case err != nil:
		reply(i18n.T(l, "assistant-channels_plugin.answer_not_sent", i18n.Args{"error": textfmt.Clip(textfmt.OneLine(err.Error()), 200)}))
	case left && receipt.Reason == "":
		reply(i18n.T(l, notOpen))
	default:
		reply(how)
	}
	if more > 0 {
		reply(i18n.T(l, "assistant-channels_plugin.more_waiting", i18n.Args{"count": more}))
	}
	return true, err
}

// An ask that ended just now protects the channel's asks from before it: a reply that reads as its answer must reach none of
// them. That lasts for EndedAskFor, until the owner is told of it or of what the next reply answers, or no ask is left to
// protect (forgetUnneeded).

// lateFor is the asks of the channel that ended just now and that text reads as the answer to. With waits, an ask still in the
// book that would take text, only those asked after waits.
func lateFor(b AskBook, id, text string, waits *channel.Ask) []*channel.Ask {
	return slices.DeleteFunc(b.EndedAsks(id), func(e *channel.Ask) bool {
		return waits != nil && !e.At.After(waits.At) || !channel.ReadsAsAnswer(e, text)
	})
}

// forgetLatest forgets the one of late that was asked last: the owner was just told of it, and what else ended is still not
// what the next reply answers.
func forgetLatest(b AskBook, id string, late []*channel.Ask) {
	b.ForgetEnded(id, slices.MaxFunc(late, func(x, y *channel.Ask) int { return x.At.Compare(y.At) }))
	forgetUnneeded(b, id)
}

func forgetUnneeded(b AskBook, id string) {
	if !slices.ContainsFunc(b.Asks(), func(x *channel.Ask) bool { return x.Channel == id }) {
		b.ForgetEnded(id, nil)
	}
}

// AnsweredElsewhere reports whether text reads as a late reply to one of the channel's asks that ended elsewhere just now,
// while no ask in the book would take it. When it does, the owner is told so and the words do not go into the conversation as
// a new message; with a picture or a file they do.
func AnsweredElsewhere(ctx context.Context, b AskBook, id string, m channel.Message, text string, reply func(string)) bool {
	b.Lock()
	late := lateFor(b, id, text, nil)
	told := len(late) > 0 && len(m.Images)+len(m.Files) == 0
	switch {
	case told:
		forgetLatest(b, id, late)
	case len(late) == 0:
		forgetUnneeded(b, id)
	}
	b.Unlock()
	if told {
		reply(i18n.T(b.BotLang(ctx), "assistant-channels_plugin.answered_elsewhere"))
	}
	return told
}

// FailureNotice tells the owner that their message did not go in, and why.
func FailureNotice(lang i18n.Lang, err error) string {
	return i18n.T(lang, "assistant-channels_plugin.not_sent", i18n.Args{"error": textfmt.Clip(textfmt.OneLine(err.Error()), 200)})
}
