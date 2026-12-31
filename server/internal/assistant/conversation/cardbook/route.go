package cardbook

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardroute"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Routed is what putting a card on its way to the user came to.
type Routed = int

const (
	RouteStale    Routed = iota // the card was answered, told or replaced: nothing is to be announced for it
	RouteAlready                // it is on its way already
	RouteMoved                  // who answers for its agent changed meanwhile: resolve the reviewer again
	RouteNoTime                 // too little time is left for a reviewer: it is shown to the user, without a push
	RouteAttached               // it waits with its first conversation now
)

// openLocked is the card of ix's occurrence while nobody answered it and the user was not told of it.
func (b *Book) openLocked(ix proto.Interaction) *Card {
	c := b.cards[ix.ID]
	if c == nil || c.claimed || c.told || !c.isOccurrence(ix.CreatedAt) {
		return nil
	}
	return c
}

func (c *Card) holdLocked(r *cardroute.Route) proto.Interaction {
	c.route, c.ix.Delegating = r, true
	return c.ix
}

func (c *Card) unrouteLocked() proto.Interaction {
	c.route, c.ix.Delegating = nil, false
	return c.ix
}

func (c *Card) releaseUndecidedLocked(lang i18n.Lang, reasonKey string) proto.Interaction {
	if cardpolicy.InternalQuestion(c.ix) && (c.ix.Delegate == nil || c.ix.Delegate.Reason == "") {
		c.ix.Delegate = cardpolicy.WithOwnerReason(c.ix.Delegate, i18n.T(lang, reasonKey))
	}
	return c.unrouteLocked()
}

// Ladder is the conversations a card goes through, nearest first, with the computer each runs on.
type Ladder struct {
	home            string
	rungs, machines []string
}

// NewLadder is rungs on machines; home is where a rung without a computer of its own is reached.
func NewLadder(home string, machines, rungs []string) Ladder {
	return Ladder{home: home, machines: machines, rungs: rungs}
}

// RouteAsk puts ix with the first supervisor of task todo.
func (b *Book) RouteAsk(ix proto.Interaction, todo string, l Ladder, now time.Time) Routed {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.openLocked(ix)
	if c == nil {
		return RouteStale
	}
	c.holdLocked(cardroute.Ask(todo, l.home, l.machines, l.rungs, now))
	return RouteAttached
}

// RouteRestored puts ix, read back after a restart, with its supervisor again. A question may have rung the user
// before the restart; an approval rings when its time is up.
func (b *Book) RouteRestored(ix proto.Interaction, todo string, l Ladder, now time.Time) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.openLocked(ix)
	if c == nil {
		return proto.Interaction{}, false
	}
	return c.holdLocked(cardroute.Restored(todo, l.home, l.machines, l.rungs, ix.Kind == proto.IxQuestion, now)), true
}

// RouteChain puts ix on the custody chain of the agent that raised it; tasks are the A2A tasks its agent rungs are
// asked on, work the task the owner's answer is recorded as.
func (b *Book) RouteChain(ix proto.Interaction, l Ladder, tasks []string, work string, now time.Time) (proto.Interaction, Routed) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.openLocked(ix)
	switch {
	case c == nil:
		return proto.Interaction{}, RouteStale
	case c.route != nil:
		return proto.Interaction{}, RouteAlready
	}
	return c.holdLocked(cardroute.Chain(l.home, l.machines, l.rungs, tasks, work, now)), RouteAttached
}

// Review is the one internal reviewer a card is handed to.
type Review struct {
	todo, home, reviewer string
	hold, least          time.Duration
	bounded, unattended  bool
	ownership            uint64
	checked              bool
}

// NewReview hands a card of task todo to reviewer on computer home until the card ends.
func NewReview(todo, home, reviewer string) Review {
	return Review{todo: todo, home: home, reviewer: reviewer}
}

// For bounds the review to hold, or half the card's time when that is less; a card with no more than least left is
// shown to the user instead.
func (r Review) For(hold, least time.Duration) Review {
	r.hold, r.least, r.bounded = hold, least, true
	return r
}

// Unattended keeps the card with its reviewer to its end unless the reviewer fails.
func (r Review) Unattended() Review { r.unattended = true; return r }

// ResolvedAt makes the hand-over depend on nobody having changed who answers for a card since ownership was read.
func (r Review) ResolvedAt(ownership uint64) Review {
	r.ownership, r.checked = ownership, true
	return r
}

// RouteReview hands ix to its internal reviewer.
func (b *Book) RouteReview(ix proto.Interaction, r Review, now time.Time) (proto.Interaction, Routed) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.openLocked(ix)
	switch {
	case c == nil:
		return proto.Interaction{}, RouteStale
	case c.route != nil:
		return proto.Interaction{}, RouteAlready
	case r.checked && b.ownership != r.ownership:
		return proto.Interaction{}, RouteMoved
	}
	until := ix.ExpiresAt
	if r.bounded {
		left := ix.ExpiresAt.Sub(now)
		if r.home == "" || left <= r.least {
			c.ix.Delegating = false
			return c.ix, RouteNoTime
		}
		until = now.Add(min(r.hold, left/2))
	}
	route := cardroute.Internal(r.todo, r.home, r.reviewer, until, now)
	if r.bounded {
		route.MarkBounded()
	}
	if r.unattended {
		route.MarkUnattended()
	}
	return c.holdLocked(route), RouteAttached
}

// Unroute takes ix off its way and leaves it on the apps, not told: while nobody answered it or was told of it.
func (b *Book) Unroute(ix proto.Interaction) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.openLocked(ix)
	if c == nil {
		return proto.Interaction{}, false
	}
	return c.unrouteLocked(), true
}

// UnroutePrivate is Unroute for a private card, which may have been told already.
func (b *Book) UnroutePrivate(ix proto.Interaction) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[ix.ID]
	if c == nil || c.claimed || !c.isOccurrence(ix.CreatedAt) {
		return proto.Interaction{}, false
	}
	return c.unrouteLocked(), true
}

// UnrouteUnsent takes card id off the review that began at routed, whose reviewer could not be told.
func (b *Book) UnrouteUnsent(id string, routed time.Time) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || c.route == nil || !c.route.BindsOccurrence(routed, false) {
		return proto.Interaction{}, false
	}
	return c.unrouteLocked(), true
}

// Ownership numbers who answers for the cards' agents; ChangeOwnership moves it on.
func (b *Book) Ownership() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ownership
}

// ChangeOwnership notes that someone else answers for an agent now, so a hand-over resolved before is not committed.
func (b *Book) ChangeOwnership() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ownership++
}

type routeMove struct {
	Ix        proto.Interaction
	Todo      string
	From, To  string
	Machine   string
	Step      int
	Held      time.Time
	NeedsUser bool // moved early: the rung waits for the user itself
}

// RouteMove is one card that went to, or is reminded at, conversation To.
type RouteMove = routeMove

type ownerCheck struct {
	Ix        proto.Interaction
	Todo      string
	parked    bool
	card      *Card
	route     *cardroute.Route
	at        string
	step      int
	held      time.Time
	reminders int
}

// OwnerCheck is a card past its last rung that may be the owner's alone: KeepParked keeps it when it is not.
type OwnerCheck = ownerCheck

type overdue struct {
	Up, Remind, Chain   []RouteMove
	Check, Exhausted    []OwnerCheck
	ToUser, Unreachable map[string][]string // by task, the cards no conversation can take
	Rehand, Shown       []proto.Interaction // to find another reviewer for; back in the app without a push
}

// Overdue is what AdvanceOverdue moved, for the caller to deliver.
type Overdue = overdue

// Holds bounds how long a card waits at one rung.
type Holds struct {
	rung, busy time.Duration
	reminders  int
}

// NewHolds is a hold of rung, up to busy while the conversation is on a turn, and reminders at the last one.
func NewHolds(rung, busy time.Duration, reminders int) Holds {
	return Holds{rung: rung, busy: busy, reminders: reminders}
}

// AdvanceOverdue moves every card held long enough one conversation up. The rungs' states are read under the same
// hold as the cards: a rung that starts its turn meanwhile must not lose a card it was just given time for. dead says
// which conversations take no message, internal which cards need another reviewer.
func (b *Book) AdvanceOverdue(now time.Time, h Holds, sessions Rungs, dead func(string) bool, lang i18n.Lang, internal func(proto.Interaction) bool) Overdue {
	out := Overdue{ToUser: map[string][]string{}, Unreachable: map[string][]string{}}
	b.mu.Lock()
	defer b.mu.Unlock()
	keys := make(map[[2]string]struct{})
	for _, c := range b.cards {
		if c.route != nil && !c.claimed {
			if at, machine := c.route.At(), c.route.MachineAt(); at != "" && machine != "" {
				keys[[2]string{machine, at}] = struct{}{}
			}
		}
	}
	states := sessions.RungStates(keys)
	for _, c := range b.cards {
		if c.route != nil && !c.claimed {
			c.advanceLocked(&out, now, h, states, dead, lang, internal)
		}
	}
	return out
}

func (c *Card) advanceLocked(out *Overdue, now time.Time, h Holds, states map[[2]string]string, dead func(string) bool, lang i18n.Lang, internal func(proto.Interaction) bool) {
	r, id := c.route, c.ix.ID
	// A rung whose conversation takes no message is passed at once; with none left to go to, the owner decides (#38697).
	if dead(r.At()) && !cardpolicy.RungLeft(r.Step(), r.Len(), r.OnChain(), r.Parked(), func(i int) bool { return dead(r.RungAt(i)) }) {
		c.ix.Delegate = cardpolicy.WithOwnerReason(c.ix.Delegate, i18n.T(lang, "assistant-supervisors.unreachable"))
		if !cardpolicy.InternalQuestion(c.ix) {
			task := cmp.Or(r.Todo(), r.Work())
			out.Unreachable[task] = append(out.Unreachable[task], id)
			return
		}
		r.BecomeStandalone(now) // nobody can review it: its hold ends here, below, without a push
	}
	if until := r.StandaloneUntil(); !until.IsZero() {
		at, machine := r.At(), r.MachineAt()
		published, hasPublished := states[[2]string{machine, at}]
		busy := hasPublished && published == stateWorking
		if busy && !dead(at) && now.Sub(r.Held()) < h.busy && now.Before(c.ix.ExpiresAt) &&
			r.PauseStandalone(now, h.busy, c.ix.ExpiresAt, cardpolicy.ChainExpirySafety) {
			return
		}
		if r.StandaloneDue(now, c.ix.ExpiresAt, cardpolicy.ChainExpirySafety, busy) && now.Before(c.ix.ExpiresAt) {
			out.Shown = append(out.Shown, c.releaseUndecidedLocked(lang, "assistant-supervisors.review_timeout"))
		}
		return
	}
	if r.Len() == 0 {
		switch {
		case c.ix.Kind == proto.IxScreen: // stays with its supervisor until it is escalated
		case internal(c.ix):
			out.Rehand = append(out.Rehand, c.unrouteLocked())
		default:
			out.ToUser[r.Todo()] = append(out.ToUser[r.Todo()], id)
		}
		return
	}
	at, machine := r.At(), r.MachineAt()
	published, hasPublished := states[[2]string{machine, at}]
	needsYou := hasPublished && published == stateNeedsYou
	busy := hasPublished && published == stateWorking
	ownerOnly := c.ix.Kind == proto.IxPermission || c.ix.Kind == proto.IxPlan
	early := ownerOnly && !r.Parked() && r.Step()+1 < r.Len() && needsYou
	if !early {
		shown := r.OnChain() && r.Delivered() || !r.OnChain() && r.ShownInTurn()
		switch cardpolicy.AskCardHold(now, r.Held(), r.Since(), c.ix.ExpiresAt, r.OnChain(), shown, busy,
			r.DeliveryFailedAt().Equal(r.Held()), dead(at), h.rung, h.busy) {
		case cardpolicy.HoldMove:
		case cardpolicy.HoldPause:
			r.PauseHold(now)
			return
		default:
			return
		}
	}
	switch {
	case r.OnChain(): // it climbs to the main conversation and waits there, never the user's
		if to, m, step := r.ClimbChain(now, h.reminders); to != "" {
			out.Chain = append(out.Chain, RouteMove{Ix: c.ix, From: at, To: to, Machine: m, Step: step, Held: r.Held()})
		}
	case !r.Parked() && r.Step()+1 < r.Len():
		to := r.Advance(now)
		out.Up = append(out.Up, RouteMove{Ix: c.ix, Todo: r.Todo(), From: at, To: to, Step: r.Step(), NeedsUser: early})
	case !c.ix.Private && cardpolicy.MayBeHardOwnerOnly(c.ix):
		r.ResetRungClock(now)
		out.Check = append(out.Check, OwnerCheck{Ix: c.ix, Todo: r.Todo(), parked: r.Parked()})
	case r.Parked():
		if r.NoteParkedReminder(now, h.reminders) {
			out.Remind = append(out.Remind, RouteMove{Ix: c.ix, Todo: r.Todo(), To: r.At(), Step: r.Reminders()})
		} else if cardpolicy.MayBeRuleUserWorkCard(c.ix) {
			out.Exhausted = append(out.Exhausted, OwnerCheck{
				Ix: c.ix, Todo: r.Todo(), parked: true,
				card: c, route: r, at: r.At(), step: r.Step(), held: r.Held(), reminders: r.Reminders(),
			})
		}
	default: // past its last rung: back to the task's supervisor, not the user, and kept there
		r.ParkAtSupervisor(now)
		out.Remind = append(out.Remind, RouteMove{Ix: c.ix, Todo: r.Todo(), To: r.RungAt(0), Step: 1})
	}
}

// KeepParked keeps a checked card, which is not the owner's alone, with its supervisor; ok says to remind it.
func (b *Book) KeepParked(check OwnerCheck, h Holds) (m RouteMove, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[check.Ix.ID]
	if c == nil || c.claimed || c.route == nil || c.route.Len() == 0 {
		return RouteMove{}, false
	}
	r := c.route
	if check.parked {
		if !r.CountParkedReminder(h.reminders) {
			return RouteMove{}, false
		}
		return RouteMove{Ix: c.ix, Todo: r.Todo(), To: r.At(), Step: r.Reminders()}, true
	}
	r.MarkParkedAtRungZero()
	return RouteMove{Ix: c.ix, Todo: r.Todo(), To: r.RungAt(0), Step: 1}, true
}
