package meetings

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// The sweep brings the bookings up to date and hands over those whose time came. It runs one at a time, but never
// holds a lock while it asks a provider anything: it decides on a snapshot, asks, and keeps what it learned in a commit
// that checks the state is still what it decided on. The owner's changes (Book, Cancel, Skip, Revoke) never wait for it.
//
//   - It reads each provider's binding when it needs it (live), never once for the whole sweep: its snapshots and
//     commits see only what the bindings cover at that moment (scoped), and every ask to join, word to the owner and
//     stop of the hold's wait passes gate then.
//   - A write that fails stops the sweep there (wrote), also inside a step's loop: nothing after it is decided on what
//     was not kept. A revocation that cannot be kept stays pending instead (its provider blocked) and is tried again
//     first in the sweeps after loadBackoff, never waking the loop itself.

// errStale: the state moved on since the sweep decided; the next sweep decides again.
var errStale = errors.New("changed meanwhile")

type sweep struct {
	s     *Service
	ctx   context.Context
	calls int // reads this sweep may still make
	// views are the calendars read in this sweep.
	views map[calKey][]meetingwire.Occurrence
	// blocked: the hold's provider cannot tell where it is: nothing is handed over.
	blocked bool
	// failed: a write of this sweep failed: it does nothing more (wrote).
	failed bool
	// lookups and series are the reads the views left to make (a once meeting missing from its view, a series with
	// none in it): made after the hand-overs, so those that are due come first in the sweep's budget.
	lookups, series []meetingwire.MeetingBookingID
}

// Sweep brings the bookings up to date with the providers and their calendars and hands over those whose time came;
// it answers when it wants to run next.
func (s *Service) Sweep(ctx context.Context) time.Time {
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	if err := s.ready(ctx); err != nil {
		return s.clock().Add(loadBackoff)
	}
	sw := &sweep{s: s, ctx: ctx, calls: sweepCalls, views: map[calKey][]meetingwire.Occurrence{}}
	for _, step := range []func(){sw.revocations, sw.stopWaits, sw.holdState, sw.reads, sw.rules, sw.reconcile, sw.checkHold,
		sw.handOvers, sw.followUps, sw.stopWaits, sw.tell} {
		if sw.failed {
			break // a write failed: the next sweep starts over from what was kept
		}
		step()
	}
	return sw.wake()
}

// wrote looks at what a write of this sweep answered, and whether it was kept: one that failed (anything but the state
// having moved on meanwhile, which is decided again) ends the sweep, so nothing after it is decided on what was not
// kept (TestASweepLooksAtEveryWrite).
func (sw *sweep) wrote(err error) bool {
	if err != nil && !errors.Is(err, errStale) {
		sw.failed = true
		sw.s.logf("a sweep stopped: %v", err)
	}
	return err == nil
}

// ready is provider id's binding, read now, while it joins meetings (for account, when not "").
func (sw *sweep) ready(id meetingwire.MeetingProviderID, account string) (bound, bool) {
	b, ok := sw.s.live(id)
	return b, ok && b.b.State == meetingwire.BindingReady && b.b.Account != "" && (account == "" || b.b.Account == account)
}

// current is booking b's provider while it can join meetings for b's account under b's generation: only then is b
// handed over.
func (sw *sweep) current(b *booking) (bound, bool) {
	bd, ok := sw.ready(b.Provider, b.Owner)
	return bd, ok && bd.b.Gen == b.Gen
}

// spend takes one read of the sweep's budget; false when none is left.
func (sw *sweep) spend() bool {
	if sw.calls <= 0 {
		return false
	}
	sw.calls--
	return true
}

// ---- revocations and accounts ----

// revocations keeps the revocations still pending, and revokes what each provider's binding no longer covers: all of
// one turned off, and whatever was made for another account or under another joining generation (a revocation whose
// write failed, or never ran before a restart, is made here). One that cannot tell is left as it is. One that failed
// lately waits for its retry (paced), its provider blocked meanwhile. The waits to stop stay until their provider says
// they let go (stopNow), whatever account it is for now.
func (sw *sweep) revocations() {
	s := sw.s
	now := s.clock()
	s.mu.Lock()
	pending := slices.Sorted(maps.Keys(s.pending))
	s.mu.Unlock()
	for _, p := range pending {
		if s.revokeDue(p, now) {
			_ = s.revoke(sw.ctx, p) // one that cannot be kept stays pending: its provider stays blocked
		}
	}
	snap := s.kept() // what is revoked is out of sight of every other step: only here is it looked for
	for id, bd := range s.bindings() {
		if bd.b.State == meetingwire.BindingUnknown || !s.revokeDue(id, now) {
			continue
		}
		has := snap.holder != nil && snap.holder.Provider == id && revoked(bd, true, snap.holder.Account, snap.holder.Gen)
		for _, b := range snap.bookings {
			has = has || (b.Provider == id && revoked(bd, true, b.Owner, b.Gen))
		}
		for _, n := range snap.outbox {
			has = has || (n.Provider == id && revoked(bd, true, n.Account, n.Gen))
		}
		for _, rs := range snap.rules {
			has = has || (rs.Provider == id && rulesRevoked(bd, true, rs.Owner))
		}
		if has {
			_ = s.revoke(sw.ctx, id) // one that cannot be kept stays pending: its provider stays blocked
		}
	}
}

// revokeDue reports whether provider id may be revoked now: none of its revocations failed lately.
func (s *Service) revokeDue(id meetingwire.MeetingProviderID, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.pending[id]
	return r == nil || !now.Before(r.retry)
}

// ---- stopping waits ----

// stopWaits is stopNow in a sweep.
func (sw *sweep) stopWaits() { sw.wrote(sw.s.stopNow(sw.ctx)) }

// stopNow stops the waits kept to stop: a provider that says the join waits no more (or is in its meeting, which goes
// on) lets it go; one that cannot tell yet, or still waits, is asked again later. A stop names the join it stops by
// that join's own id, whatever generation it was made under (stopping a revoked one is what revoking is): it never
// reaches another join.
func (s *Service) stopNow(ctx context.Context) error {
	snap := s.snapshot()
	if snap == nil || len(snap.stops) == 0 {
		return nil
	}
	now := s.clock()
	type result struct {
		join  meetingwire.MeetingJoinID
		drop  bool
		retry time.Time
	}
	var results []result
	for _, x := range snap.stops {
		if now.Before(x.RetryAt) {
			continue
		}
		b, ok := s.live(x.Provider)
		switch {
		case !ok:
			continue // absent from the build: kept as it is
		case b.b.State == meetingwire.BindingUnknown:
			if x.moot(now) {
				s.logf("a wait the %s join could not say it let go is past its own give-up; no longer asked", x.Provider)
				results = append(results, result{join: x.Join, drop: true})
			}
			continue // cannot tell yet: kept
		}
		// Asked to stop also when the provider is off or another account's now (it may still hold the wait): kept
		// until the provider says the wait let go.
		b.p.StopJoin(ctx, x.Join)
		switch held := b.p.Holds(ctx, x.Join); {
		case held == meetingwire.HoldNone, held == meetingwire.HoldInMeeting:
			results = append(results, result{join: x.Join, drop: true})
		case held == meetingwire.HoldUnknown && x.moot(now):
			s.logf("a wait the %s join could not say it let go is past its own give-up; no longer asked", x.Provider)
			results = append(results, result{join: x.Join, drop: true})
		default:
			p := pace{fails: x.Tries}
			p.failed(s.clock(), 0)
			results = append(results, result{join: x.Join, retry: p.next})
		}
	}
	if len(results) == 0 {
		return nil
	}
	return s.commit(ctx, func(next *state) error {
		for _, r := range results {
			i := slices.IndexFunc(next.stops, func(x *stop) bool { return x.Join == r.join })
			if i < 0 {
				continue
			}
			if r.drop {
				next.stops = slices.Delete(next.stops, i, i+1)
				continue
			}
			next.stops[i].Tries++
			next.stops[i].RetryAt = r.retry
		}
		return nil
	})
}

// moot reports whether stop x's wait is long past its own give-up (a provider's wait never outlives it), or, with its
// give-up not known, whether it was kept to stop longer than stopKeep: a provider that still cannot tell is not asked
// any more.
func (x *stop) moot(now time.Time) bool {
	end := x.GiveUp
	if end.IsZero() {
		end = x.Since.Add(stopKeep)
	}
	return now.After(end.Add(stopGrace))
}

// ---- the hold ----

// holdState asks the hold's provider where its join is: still waiting or in the meeting keeps it, nothing held lets it
// go; a pending one (the answer was never kept) is asked again with the same join id. A provider that cannot tell
// blocks every hand-over of this sweep. It looks at the hold as kept, whatever its generation: one revoked, or of a
// provider no longer in the build, is let go here, before anything else is decided.
func (sw *sweep) holdState() {
	s := sw.s
	snap := s.kept()
	h := snap.holder
	if h == nil {
		return
	}
	b, present := s.live(h.Provider)
	switch {
	case !present:
		sw.wrote(s.letHoldGo(sw.ctx, *h)) // its provider left the build: nothing of it holds the assistant (its join is kept to stop)
		return
	case b.b.State == meetingwire.BindingUnknown:
		sw.blocked = true
		return
	case revoked(b, true, h.Account, h.Gen):
		// Joining there is off, for another account or another generation: let go, unless its revocation could not be
		// kept yet (then only it lets the hold go, paced, and the hold stays until then).
		if pending, err := s.letRevokedGo(sw.ctx, *h); pending {
			sw.blocked = true
		} else {
			sw.wrote(err)
		}
		return
	}
	now := s.clock()
	if h.State == holdStopping {
		// Its meeting changed: the wait is asked to stop until the provider says it let go.
		switch s.stopHeld(sw.ctx, *h) {
		case meetingwire.HoldNone:
			sw.wrote(s.letHoldGo(sw.ctx, *h))
		case meetingwire.HoldInMeeting:
			sw.wrote(s.gotInWhileStopping(sw.ctx, *h)) // the meeting began before it let go: the assistant stays in it
		default:
			sw.blocked = true
		}
		return
	}
	if h.State == holdPending {
		bk := snap.bookings[h.Booking]
		var owner *booking // a meeting the owner asked for that a rule's hand-over not answered yet gives way to
		if h.ByRule && h.Booking != "" && bk != nil {
			owner = ownerAgainst(s.snapshot(), h, now) // only bookings in sight (snapshot), as handOvers sees them
		}
		switch {
		case h.Booking != "" && bk != nil && h.Inst.Event != "" && bk.skipped(h.Inst.Event):
			// Occurrence skipped while its hand-over was pending: never ask Join again; stop any
			// lingering wait at the provider and release the hold once it lets go (a meeting the
			// assistant already joined stays in progress).
			switch s.stopHeld(sw.ctx, *h) {
			case meetingwire.HoldNone:
				sw.wrote(s.letHoldGo(sw.ctx, *h))
			case meetingwire.HoldInMeeting:
				sw.wrote(s.setHold(sw.ctx, h.Key, holdJoined))
			default:
				sw.blocked = true
			}
			return
		case h.Booking != "" && bk != nil && !h.Inst.until().After(now):
			// Its meeting ended before the provider answered: given up now, never held past it waiting for the next
			// try (the meeting after it is not kept waiting), unless the provider says the assistant is in it after all.
			switch b.p.Holds(sw.ctx, h.Join) {
			case meetingwire.HoldInMeeting:
				sw.wrote(s.setHold(sw.ctx, h.Key, holdJoined))
			case meetingwire.HoldUnknown:
				sw.blocked = true
			default:
				sw.wrote(s.giveUp(sw.ctx, *h, "booking_no_answer"))
			}
			return
		case h.Booking == "" && s.asked(h.Key):
			// The owner's join now, still being asked: its provider may not know it before it answers (settle).
			sw.blocked = true
			return
		case h.Booking == "" || bk == nil:
			// The owner's join now (its answer went to the owner: never asked again, so never waited for), or a
			// booking cancelled meanwhile: where the provider has it says it all, at once.
			switch b.p.Holds(sw.ctx, h.Join) {
			case meetingwire.HoldNone:
				sw.wrote(s.letHoldGo(sw.ctx, *h))
			case meetingwire.HoldWaiting:
				sw.wrote(s.setHold(sw.ctx, h.Key, holdWaiting))
			case meetingwire.HoldInMeeting:
				sw.wrote(s.setHold(sw.ctx, h.Key, holdJoined))
			default:
				sw.blocked = true
			}
			return
		case owner != nil:
			// A rule's hand-over the provider has not answered yet gives way to the owner's overlapping meeting before
			// it is asked again, as a rule's wait does (handOvers): never joined ahead of it once the provider recovers.
			switch s.stopHeld(sw.ctx, *h) {
			case meetingwire.HoldNone:
				sw.giveWay(*h, owner)
			case meetingwire.HoldWaiting:
				sw.wrote(s.setHold(sw.ctx, h.Key, holdWaiting)) // taken after all: the wait gives way (handOvers)
			case meetingwire.HoldInMeeting:
				sw.wrote(s.setHold(sw.ctx, h.Key, holdJoined)) // its meeting began with the assistant in it: it stays
			default:
				sw.blocked = true
			}
			return
		case now.Before(h.RetryAt):
			sw.blocked = true
			return
		case bk.passcodeLost:
			// Its passcode can no longer be read: never asked again without it. A join the provider took before keeps.
			switch b.p.Holds(sw.ctx, h.Join) {
			case meetingwire.HoldWaiting:
				sw.wrote(s.setHold(sw.ctx, h.Key, holdWaiting))
			case meetingwire.HoldInMeeting:
				sw.wrote(s.setHold(sw.ctx, h.Key, holdJoined))
			case meetingwire.HoldNone:
				sw.wrote(s.giveUp(sw.ctx, *h, "booking_passcode_unreadable"))
			default:
				sw.blocked = true
			}
			return
		}
		// Asked before and never answered (cut off by a restart, or the provider did not answer): the same id again.
		s.logf("booking %s's hand-over was not answered; asking the %s join again", h.Booking, h.Provider)
		j, err := s.askJoin(i18n.With(sw.ctx, s.host.UserLang()), h.Provider, orderOf(*h, bk), nil)
		if !sw.wrote(s.settle(sw.ctx, h.Key, h.Provider, h.Account, j, err)) {
			return
		}
		if cur := s.kept().holder; cur != nil && cur.State == holdPending {
			sw.blocked = true
		}
		return
	}
	switch b.p.Holds(sw.ctx, h.Join) {
	case meetingwire.HoldNone:
		sw.wrote(s.letHoldGo(sw.ctx, *h))
	case meetingwire.HoldWaiting:
		if h.State != holdWaiting {
			sw.wrote(s.setHold(sw.ctx, h.Key, holdWaiting))
		}
	case meetingwire.HoldInMeeting:
		if h.State != holdJoined {
			sw.wrote(s.setHold(sw.ctx, h.Key, holdJoined))
		}
	default:
		sw.blocked = true
	}
}

// orderOf is the join order of hold h of booking b.
func orderOf(h hold, b *booking) meetingwire.JoinOrder {
	return meetingwire.JoinOrder{Account: h.Account, Gen: h.Gen, JoinID: h.Join, Meeting: h.Inst.Meeting, Passcode: b.passcode,
		Event: h.Inst.Event, Title: h.Inst.Title, Organizer: h.Inst.Organizer, GiveUp: h.Inst.End, Private: h.Inst.Private,
		Background: true}
}

// setHold keeps the hold key names in state.
func (s *Service) setHold(ctx context.Context, key, st string) error {
	return s.commit(ctx, func(next *state) error {
		if next.holder == nil || next.holder.Key != key || next.holder.State == st {
			return errUnchanged
		}
		next.holder.State = st
		return nil
	})
}

// gotInWhileStopping keeps that stopping hold h's wait got into its meeting before it let go: the assistant stays in
// it, and it is its booking's meeting again (no longer its next: a series goes on to the one after).
func (s *Service) gotInWhileStopping(ctx context.Context, h hold) error {
	now := s.clock()
	return s.commit(ctx, func(next *state) error {
		cur := next.holder
		if cur == nil || cur.Key != h.Key || cur.State != holdStopping {
			return errUnchanged
		}
		cur.State = holdJoined
		b := next.bookings[cur.Booking]
		if b == nil {
			return nil
		}
		if b.series() && !b.done(cur.Inst) {
			b.Done = append(b.Done, mark{Event: cur.Inst.Event, Start: cur.Inst.Start}) // handed over after all
		}
		if !b.Next.known() || b.Next.Event != cur.Inst.Event {
			return nil
		}
		b.Behind = nil
		if !b.series() {
			b.Next = instance{}
			return nil
		}
		if !b.done(b.Next) {
			b.Done = append(b.Done, mark{Event: b.Next.Event, Start: b.Next.Start})
		}
		b.Next = instance{}
		if n, ok := s.nextCached(next, b, now); ok {
			b.Next = n
		}
		return nil
	})
}

// letRevokedGo lets hold h go, which its provider's joining revokes (off, another account or another generation), unless
// that provider's revocation is pending: what a revocation revokes only it drops (revocations, paced by its backoff), so
// nothing else writes for it meanwhile, and the hold stays until then (pending). Every revoked hold is let go here
// (TestOnlyAPendingRevocationDropsWhatItRevokes).
func (s *Service) letRevokedGo(ctx context.Context, h hold) (pending bool, err error) {
	if s.revoking(h.Provider) {
		return true, nil
	}
	return false, s.letHoldGo(ctx, h)
}

// letHoldGo lets hold h go while it is still the hold (state.letGo: its join kept to stop until the provider says it
// let go): a once booking whose meeting that was ends with it. It sees the hold whatever its generation (commitAll):
// a revoked one is let go here.
func (s *Service) letHoldGo(ctx context.Context, h hold) error {
	now := s.clock()
	return s.commitAll(ctx, func(next *state) error {
		if next.holder == nil || next.holder.Key != h.Key {
			return errUnchanged
		}
		next.letGo(now)
		if b := next.bookings[h.Booking]; b != nil && !b.series() && !b.Next.known() {
			delete(next.bookings, b.ID) // its meeting was handed over and is done with
		}
		return nil
	})
}

// settle keeps the provider's answer to the join hold key asked: waiting or joined keeps the hold (with the provider's
// own give-up), a failure lets it go (a booking's: the provider told the owner), and a provider that did not answer is
// asked again later with the same id. An answer for a hold that is gone meanwhile (cancelled, revoked) stops its wait.
func (s *Service) settle(ctx context.Context, key string, provider meetingwire.MeetingProviderID, account string, j meetingwire.MeetingJoin, jerr error) error {
	now := s.clock()
	err := s.commit(ctx, func(next *state) error {
		h := next.holder
		if h == nil || h.Key != key {
			if jerr == nil && j.JoinID != "" && j.State == meetingwire.MeetingJoinStateWaiting {
				next.addStop(provider, account, j.JoinID, j.GiveUpAt, now) // nobody wants it any more
				return nil
			}
			return errUnchanged
		}
		b := next.bookings[h.Booking]
		end := func() {
			next.letGo(now)
			if b != nil && !b.series() && !b.Next.known() {
				delete(next.bookings, b.ID)
			}
		}
		tell := func(notice string) {
			if b == nil {
				return
			}
			if key := noticeKey(b, notice, h.Inst); !b.told(key) {
				next.tell(b, key, noticeText(s.host.UserLang(), notice, h.Inst, instance{}), now)
				b.Told = append(b.Told, key)
			}
		}
		switch {
		case errors.Is(jerr, meetingwire.ErrAccountChanged), errors.Is(jerr, meetingwire.ErrOff):
			end()
		case errors.Is(jerr, meetingwire.ErrBadInput):
			tell("booking_not_joinable") // its number is not one the provider can join
			end()
		case jerr != nil && h.Booking == "":
			// The owner's join now: the error was their answer, and it is never asked again. Kept pending until the
			// provider says where its join is (holdState, releaseIfFree), which the next sweep or join asks at once.
			h.Tries++
		case jerr != nil:
			h.Tries++
			p := pace{fails: h.Tries - 1}
			p.failed(now, 0)
			h.RetryAt = p.next
			if end := h.Inst.until(); h.RetryAt.After(end) {
				h.RetryAt = end // never waited for past its meeting's end: then it is given up (holdState)
			}
			if !h.Inst.until().After(now) {
				tell("booking_no_answer")
				end()
			}
		case j.State == meetingwire.MeetingJoinStateJoined:
			h.State, h.GiveUp, h.Tries, h.RetryAt = holdJoined, j.GiveUpAt, 0, time.Time{}
			adopt(h, j)
		case j.State == meetingwire.MeetingJoinStateWaiting:
			h.State, h.GiveUp, h.Tries, h.RetryAt = holdWaiting, j.GiveUpAt, 0, time.Time{}
			adopt(h, j)
			if h.Booking != "" && (b == nil || h.Inst.Event != "" && b.skipped(h.Inst.Event)) {
				next.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now) // cancelled or skipped while the provider was asked
			}
		default:
			end() // failed or cancelled at once
		}
		return nil
	})
	if err != nil {
		s.logf("keeping a join's answer: %v", err)
	}
	return err
}

// ---- the calendars ----

// reads reads the calendar of each account that has calendar bookings, every refresh, or sooner for a series whose next
// is not known; a calendar that failed is read again later and later.
func (sw *sweep) reads() {
	s := sw.s
	snap := s.snapshot()
	now := s.clock()
	need := map[calKey]bool{}
	for _, b := range snap.bookings {
		if _, ok := sw.ready(b.Provider, b.Owner); !ok || !b.calendar() || !b.acts() {
			continue
		}
		k := calKey{b.Provider, b.Owner}
		s.mu.Lock()
		c := s.cals[k]
		var read time.Time
		paced := true
		if c != nil {
			read, paced = c.read, c.pace.due(now)
		}
		s.mu.Unlock()
		if paced && (now.Sub(read) >= refresh || (b.series() && !b.Next.known())) {
			need[k] = true
		}
	}
	for _, rs := range snap.rules {
		if _, ok := sw.ready(rs.Provider, rs.Owner); !ok || !rs.active() {
			continue
		}
		k := calKey{rs.Provider, rs.Owner}
		s.mu.Lock()
		c := s.cals[k]
		due := c == nil || (c.pace.due(now) && now.Sub(c.read) >= refresh)
		s.mu.Unlock()
		if due {
			need[k] = true // the rules decide on a view read every refresh
		}
	}
	if h := snap.holder; h != nil && h.State == holdWaiting && h.Inst.Event != "" && now.Sub(h.Inst.Read) >= refresh {
		if _, ok := sw.ready(h.Provider, h.Account); ok {
			need[calKey{h.Provider, h.Account}] = true
		}
	}
	keys := slices.SortedFunc(maps.Keys(need), func(a, b calKey) int { return strings.Compare(string(a.provider), string(b.provider)) })
	for _, k := range keys {
		if !sw.spend() {
			return
		}
		b, _ := sw.ready(k.provider, k.account)
		callCtx, cancel := context.WithTimeout(sw.ctx, callTimeout)
		cal, err := b.p.Calendar(callCtx, k.account, now.Add(-calendarBack), now.Add(bookingWindow))
		cancel()
		at := s.clock() // the read took time
		s.mu.Lock()
		c := s.cals[k]
		if c == nil {
			c = &calCache{}
			s.cals[k] = c
		}
		var logAccess meetingwire.MeetingCalendarAccess
		switch {
		case errors.Is(err, meetingwire.ErrAccountChanged):
		case err != nil:
			c.pace.failed(at, 0)
		case cal.Access != meetingwire.MeetingCalendarAccessReady:
			c.pace.failed(at, grantBackoff)
			if c.lastAccess != cal.Access {
				c.lastAccess = cal.Access
				logAccess = cal.Access
			}
		default:
			c.pace.ok()
			c.read = at
			c.lastAccess = cal.Access
		}
		s.mu.Unlock()
		if err != nil {
			s.logf("reading the %s calendar for the bookings: %v", k.provider, err)
			continue
		}
		if logAccess != "" {
			s.logf("calendar %s for %s: backing off %s", logAccess, k.provider, grantBackoff)
		}
		if cal.Access == meetingwire.MeetingCalendarAccessReady {
			s.cache(k, cal.Occurrences, at, false)
			s.keepView(k, cal.Occurrences, at)
			sw.views[k] = cal.Occurrences
		}
	}
}

// eligible reports whether series booking b may still join o: not over, not handed over, not skipped, not declined,
// not the one it holds.
func eligible(st *state, b *booking, o meetingwire.Occurrence, now time.Time) bool {
	inst := instanceOf(o, time.Time{})
	held := st.holder != nil && st.holder.State != holdStopping && st.holder.Booking == b.ID && st.holder.Inst.Event == o.Event
	return o.Series == b.Series && !b.done(inst) && !b.skipped(o.Event) && !o.Declined && o.End.After(now) && !held
}

// nextIn is the first occurrence of occurrences b may still join.
func nextIn(st *state, b *booking, occurrences []meetingwire.Occurrence, now time.Time) (meetingwire.Occurrence, bool) {
	var best meetingwire.Occurrence
	found := false
	for _, o := range occurrences {
		if eligible(st, b, o, now) && (!found || o.Start.Before(best.Start)) {
			best, found = o, true
		}
	}
	return best, found
}

// nextCached is series booking b's next occurrence from what was read of its account's calendar (no read).
func (s *Service) nextCached(st *state, b *booking, now time.Time) (instance, bool) {
	s.mu.Lock()
	c := s.cals[calKey{b.Provider, b.Owner}]
	var occ []meetingwire.Occurrence
	at := map[meetingwire.MeetingEventID]time.Time{}
	if c != nil {
		for _, e := range c.events {
			occ = append(occ, e.o)
			at[e.o.Event] = e.at
		}
	}
	s.mu.Unlock()
	o, ok := nextIn(st, b, occ, now)
	if !ok {
		return instance{}, false
	}
	return instanceOf(o, at[o.Event]), true
}

// reconcile brings the bookings of each calendar read in this sweep up to date with it, then asks what the view could
// not say: a once meeting missing from it (cancelled, or moved out of it), and a series with none in it.
func (sw *sweep) reconcile() {
	s := sw.s
	now := s.clock()
	lang := s.host.UserLang()
	var lookups, series []meetingwire.MeetingBookingID
	defer func() { sw.lookups, sw.series = lookups, series }()
	for k, view := range sw.views {
		if sw.failed {
			return
		}
		byEvent := map[meetingwire.MeetingEventID]meetingwire.Occurrence{}
		for _, o := range view {
			byEvent[o.Event] = o
		}
		ok := sw.wrote(s.commit(sw.ctx, func(next *state) error {
			for id, b := range next.bookings {
				if b.Provider != k.provider || b.Owner != k.account || !b.acts() {
					continue
				}
				for i := range b.Skipped {
					b.Skipped[i].follow(byEvent)
				}
				b.prune(now)
				switch {
				case b.series():
					o, found := byEvent[b.Next.Event]
					if m, ok := asRead(b, o, found); ok {
						tellMissed(next, b, m, lang, now)
					}
					if o, ok := nextIn(next, b, view, now); ok {
						b.Next = instanceOf(o, now)
						continue
					}
					beyond := b.Next.known() && !b.Next.Start.Before(now.Add(bookingWindow))
					if !beyond {
						b.Next = instance{}
					}
					if !beyond || now.Sub(b.SeriesRead) >= seriesCheckEvery {
						series = append(series, id)
					}
				case b.Event != "" && b.Next.known():
					o, found := byEvent[b.Event]
					switch {
					case !found:
						lookups = append(lookups, id) // cancelled, or moved out of the view: asked by its id
					case o.Declined, !o.End.After(now):
						// The owner is not going, or it is over: quietly, unless it went by while another held the assistant.
						if m, ok := asRead(b, o, true); ok {
							tellMissed(next, b, m, lang, now)
						}
						delete(next.bookings, id)
					default:
						b.Next = instanceOf(o, now)
					}
				}
			}
			return nil
		}))
		if !ok {
			return
		}
	}
}

// followUps makes the reads the views left to make, with what is left of the sweep's budget, until a write fails.
func (sw *sweep) followUps() {
	for _, id := range sw.lookups {
		if sw.failed {
			return
		}
		sw.lookup(id)
	}
	for _, id := range sw.series {
		if sw.failed {
			return
		}
		sw.readSeries(id)
	}
}

// paced reports whether booking id may be asked about now (it failed lately: not yet).
func (s *Service) paced(id meetingwire.MeetingBookingID, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.backoff[id]
	return p == nil || p.due(now)
}

func (s *Service) failedOn(id meetingwire.MeetingBookingID, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.backoff[id]
	if p == nil {
		p = &pace{}
		s.backoff[id] = p
	}
	p.failed(now, 0)
}

func (s *Service) okOn(id meetingwire.MeetingBookingID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.backoff, id)
}

// lookup asks the calendar about once booking id's meeting by its id: found (wherever it moved) it is the booking's
// next; gone ends the booking, and the owner is told; a failure asks again later. False when it could not ask now.
func (sw *sweep) lookup(id meetingwire.MeetingBookingID) bool {
	s := sw.s
	now := s.clock()
	snap := s.snapshot()
	b := snap.bookings[id]
	if b == nil || b.Event == "" || !s.paced(id, now) {
		return false
	}
	bd, ok := sw.ready(b.Provider, b.Owner)
	if !ok || !sw.spend() {
		return false
	}
	callCtx, cancel := context.WithTimeout(sw.ctx, callTimeout)
	o, st, err := bd.p.Event(callCtx, b.Owner, b.Event)
	cancel()
	now = s.clock()
	if err != nil {
		s.logf("reading booking %s's meeting: %v", id, err)
		s.failedOn(id, now)
		return false
	}
	s.okOn(id)
	// Kept whatever is decided below: the rules never book again from the view what was read here (dropped, gone).
	s.saw(calKey{b.Provider, b.Owner}, b.Event, o, st == meetingwire.EventFound, now)
	lang := s.host.UserLang()
	sw.wrote(s.commit(sw.ctx, func(next *state) error {
		cur := next.bookings[id]
		if cur == nil || cur.Event != b.Event {
			return errUnchanged
		}
		switch {
		case st != meetingwire.EventFound:
			delete(next.bookings, id)
			if !cur.byRule() { // a rule's goes quietly: the owner never booked it
				next.tell(cur, noticeKey(cur, "gone", cur.Next), noticeText(lang, "booking_event_gone", cur.Next, instance{}), now)
			}
		case o.Declined, !o.End.After(now):
			if m, ok := asRead(cur, o, true); ok {
				tellMissed(next, cur, m, lang, now)
			}
			delete(next.bookings, id)
		default:
			if cur.byRule() {
				// A rule's meeting as the calendar says it now: one no rule joins any more (made private, an excluded
				// word in its title, no longer matching, the owner's answer changed) goes, quietly.
				k, ok := ruleMatch(next, cur.Provider, cur.Owner, o)
				if !ok {
					delete(next.bookings, id)
					s.logf("booking %s no longer matches its rule; dropped", id)
					return nil
				}
				cur.Rule = k
			}
			cur.Next = instanceOf(o, now)
		}
		return nil
	}))
	return true
}

// readSeries asks a series booking's own occurrences: its next one; none ahead, or the series gone, ends the booking
// and the owner is told; a read that could not tell asks again later.
func (sw *sweep) readSeries(id meetingwire.MeetingBookingID) {
	s := sw.s
	now := s.clock()
	snap := s.snapshot()
	b := snap.bookings[id]
	if b == nil || !b.series() || !s.paced(id, now) {
		return
	}
	bd, ok := sw.ready(b.Provider, b.Owner)
	if !ok || !sw.spend() {
		return
	}
	callCtx, cancel := context.WithTimeout(sw.ctx, callTimeout)
	occ, err := bd.p.Series(callCtx, b.Owner, b.Series, now.Add(-calendarBack), now.Add(seriesHorizon))
	cancel()
	now = s.clock()
	gone := errors.Is(err, meetingwire.ErrSeriesGone)
	if err != nil && !gone {
		s.logf("reading booking %s's series: %v", id, err)
		s.failedOn(id, now)
		return
	}
	s.okOn(id)
	lang := s.host.UserLang()
	sw.wrote(s.commit(sw.ctx, func(next *state) error {
		cur := next.bookings[id]
		if cur == nil || cur.Series != b.Series {
			return errUnchanged
		}
		cur.SeriesRead = now
		i := slices.IndexFunc(occ, func(o meetingwire.Occurrence) bool { return o.Event == cur.Next.Event })
		var o meetingwire.Occurrence
		if i >= 0 {
			o = occ[i]
		}
		if m, ok := asRead(cur, o, i >= 0); ok {
			tellMissed(next, cur, m, lang, now)
		}
		if o, found := nextIn(next, cur, occ, now); found && !gone {
			cur.Next = instanceOf(o, now)
			return nil
		}
		if !gone && slices.ContainsFunc(occ, func(o meetingwire.Occurrence) bool { return o.End.After(now) && o.Series == cur.Series }) {
			cur.Next = instance{} // some ahead, all skipped or declined for now
			return nil
		}
		// Deleted, left, or no occurrence ahead: the series is over for this booking.
		delete(next.bookings, id)
		if h := next.holder; h != nil && h.Booking == id && h.State != holdJoined {
			next.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now)
		}
		name := shownOf(next, cur)
		if !name.known() {
			name = cur.First
		}
		next.tell(cur, noticeKey(cur, "ended", instance{}), noticeText(lang, "booking_series_ended", name, instance{}), now)
		return nil
	}))
}

// checkHold asks again about the meeting a booking's wait is for, while it waits: moved, renumbered, declined or gone,
// the wait is stopped, and the hold is let go only once the provider says the wait ended (stopping until then, and
// nothing else is handed over); a moved one is joined at its new time (a series' too), a gone one ends a once booking
// (told). A meeting that began meanwhile goes on.
func (sw *sweep) checkHold() {
	s := sw.s
	snap := s.snapshot()
	h := snap.holder
	if h == nil || h.State != holdWaiting || h.Booking == "" || h.Inst.Event == "" {
		return
	}
	bd, ok := sw.ready(h.Provider, h.Account)
	if !ok {
		return
	}
	now := s.clock()
	k := calKey{h.Provider, h.Account}
	var o meetingwire.Occurrence
	found, known := false, false
	if view, ok := sw.views[k]; ok {
		for _, x := range view {
			if x.Event == h.Inst.Event {
				o, found = x, true
			}
		}
		known = found
	}
	if !known && now.Sub(h.Inst.Read) >= refresh {
		if !s.paced(h.Booking, now) || !sw.spend() {
			return
		}
		callCtx, cancel := context.WithTimeout(sw.ctx, callTimeout)
		x, st, err := bd.p.Event(callCtx, h.Account, h.Inst.Event)
		cancel()
		now = s.clock()
		if err != nil {
			s.failedOn(h.Booking, now) // asked again later and later, not every minute
			return
		}
		s.okOn(h.Booking)
		o, found, known = x, st == meetingwire.EventFound, true
		s.saw(k, h.Inst.Event, o, found, now)
	}
	if !known {
		return
	}
	same := found && !o.Declined && o.Start.Equal(h.Inst.Start) && o.Meeting == h.Inst.Meeting
	// A rule's wait goes on only while a rule still joins its meeting as the calendar says it now, whatever else changed
	// (moved or renumbered too): one no rule joins any more is never joined at its new time or number.
	unmatched := h.ByRule && found && !o.Declined && !ruleMatches(snap, h.Provider, h.Account, o)
	if same && !unmatched {
		sw.wrote(s.commit(sw.ctx, func(next *state) error {
			if next.holder == nil || next.holder.Key != h.Key || next.holder.State != holdWaiting {
				return errUnchanged
			}
			next.holder.Inst = instanceOf(o, now)
			return nil
		}))
		return
	}
	s.logf("booking %s's meeting changed while its wait went on; the wait is stopped", h.Booking)
	held := s.stopHeld(sw.ctx, *h)
	switch held {
	case meetingwire.HoldInMeeting:
		sw.wrote(s.setHold(sw.ctx, h.Key, holdJoined)) // the meeting began first: the assistant is in it, and stays
		return
	case meetingwire.HoldUnknown:
		sw.blocked = true // revoked since, or its provider cannot tell: its revocation, or the next sweep, sees to it
		return
	}
	lang := s.host.UserLang()
	sw.wrote(s.commit(sw.ctx, func(next *state) error {
		cur := next.holder
		if cur == nil || cur.Key != h.Key || cur.State != holdWaiting {
			return errUnchanged
		}
		if held == meetingwire.HoldNone {
			next.letGo(now)
		} else {
			cur.State = holdStopping // let go once the provider says the wait ended; nothing is handed over until then
		}
		b := next.bookings[cur.Booking]
		if b == nil {
			return nil
		}
		switch {
		case found && b.byRule() && cur.ByRule && !ruleMatches(next, b.Provider, b.Owner, o):
			// No rule joins it any more, judged again on the rules as kept now (the owner may have booked it meanwhile:
			// then it is theirs, and goes on as moved): it goes, quietly.
			if !b.series() {
				delete(next.bookings, b.ID)
			}
		case !found:
			if !b.series() {
				delete(next.bookings, b.ID)
				if !b.byRule() { // a rule's goes quietly: the owner never booked it
					next.tell(b, noticeKey(b, "gone", cur.Inst), noticeText(lang, "booking_event_gone", cur.Inst, instance{}), now)
				}
			}
		case o.Declined || !o.End.After(now):
			if !b.series() {
				delete(next.bookings, b.ID)
			}
		default:
			// Moved or renumbered: joined as it is now, once the wait let go.
			b.Done = slices.DeleteFunc(b.Done, func(m mark) bool { return m.Event == cur.Inst.Event })
			if !b.series() || !b.Next.known() || o.Start.Before(b.Next.Start) {
				b.Next = instanceOf(o, now)
			}
		}
		return nil
	}))
	if held != meetingwire.HoldNone {
		sw.blocked = true
	}
}

// ---- handing over ----

// handOvers hands over the bookings whose time came, one at a time (the assistant is in one meeting at a time): the
// earliest first, at the same start the one booked first. Each is asked about again shortly before (fresh). Against the
// hold:
//   - an earlier meeting that overlaps a wait that has not started takes it over: the wait is stopped first, and must
//     have let go; its meeting is skipped (told once);
//   - an earlier meeting that does not overlap it: the early wait is stopped the same way and goes back to be the
//     booking's next, handed over again once the earlier meeting lets the assistant go;
//   - a later one that overlaps it is skipped (told once); one right after it waits for it to let go, and is told when it
//     was missed that way (the meeting before overran).
func (sw *sweep) handOvers() {
	s := sw.s
	sw.markBehind()
	defer sw.markBehind()
	for range 2 * sweepCalls {
		if sw.blocked || sw.failed {
			return
		}
		now := s.clock()
		lead := s.leadTime()
		snap := s.snapshot()
		if !snap.free() && snap.holder == nil {
			return // a hold out of sight (revoked meanwhile, or its provider cannot tell): let go or asked first
		}
		if h := snap.holder; h != nil && h.State == holdWaiting && h.Booking != "" && h.ByRule {
			// A rule's wait gives way to a meeting the owner asked for that overlaps it as soon as that is booked,
			// before either starts: never only once the owner's turns due, by when the rule's may be under way.
			if o := ownerAgainst(snap, h, now); o != nil {
				if !sw.preempt(*h, o) {
					return
				}
				continue
			}
		}
		var due []*booking
		for _, b := range snap.bookings {
			if _, ok := sw.current(b); !ok || s.revoking(b.Provider) || !b.acts() || !b.Next.known() ||
				b.Next.Start.Add(-lead).After(now) || !s.paced(b.ID, now) {
				continue
			}
			due = append(due, b)
		}
		if len(due) == 0 {
			return
		}
		slices.SortFunc(due, func(a, b *booking) int {
			ra, rb := rankOf(a, a.Next), rankOf(b, b.Next)
			switch {
			case ra.before(rb):
				return -1
			case rb.before(ra):
				return 1
			}
			return 0
		})
		c := due[0]
		if !c.Next.until().After(now) {
			// Missed: behind a meeting that held the assistant (told), or while nothing could hand it over.
			if other, ok := missedBehind(snap, c, c.Next); ok {
				sw.pass(c, "booking_skipped_busy", &hold{Inst: other})
			} else {
				sw.pass(c, "", nil)
			}
			continue
		}
		if c.calendar() && now.Sub(c.Next.Read) > fresh {
			if !sw.confirm(c) {
				return
			}
			continue // decided again on what the calendar said
		}
		if c.passcodeLost {
			sw.pass(c, "booking_passcode_unreadable", nil)
			continue
		}
		if h := snap.holder; h != nil && (h.State == holdWaiting || h.State == holdJoined) && h.Booking != c.ID && atMeeting(h, c, c.Next) {
			sw.pass(c, "", nil) // the assistant is at that very meeting already (another booking's, or a join now)
			continue
		}
		if other, ok := ownerOver(snap, c); ok {
			sw.pass(c, "booking_skipped_rule", &hold{Inst: other}) // a rule's meeting gives way to one the owner asked for
			continue
		}
		if h := snap.holder; h != nil {
			span := h.span()
			earlier := rankOf(c, c.Next).before(rank{h.Inst.Start, h.Seq, h.Booking})
			switch {
			case h.State == holdPending || h.State == holdStopping:
				return // it waits for that one to be settled (markBehind keeps it)
			case h.State == holdWaiting && h.Booking != "" && h.ByRule && !c.byRule() && span.overlaps(c.Next):
				if !sw.preempt(*h, c) { // a rule's wait gives way to the owner's meeting, whichever starts first
					return
				}
				continue
			case h.State == holdWaiting && h.Booking != "" && earlier && span.overlaps(c.Next):
				if !sw.preempt(*h, c) {
					return
				}
				continue
			case h.State == holdWaiting && h.Booking != "" && earlier:
				if !sw.yield(*h) {
					return
				}
				continue
			case span.overlaps(c.Next) && h.State == holdJoined && earlier:
				sw.pass(c, "booking_skipped_busy", h) // it starts first, but the assistant is in the other already
				continue
			case span.overlaps(c.Next):
				sw.pass(c, "booking_skipped_overlap", h)
				continue
			default:
				return // right after the meeting that holds the assistant: it waits for that one to let go
			}
		}
		if !sw.handOver(c) {
			return
		}
	}
}

// markBehind keeps, for each booking whose next meeting's turn came (or went by) while another meeting holds the
// assistant, the meeting it waits behind: missing it that way is told, also once that one let go, and whatever else
// this sweep could not do (a hold whose provider cannot tell, a wait that will not stop).
func (sw *sweep) markBehind() {
	s := sw.s
	snap := s.snapshot()
	h := snap.holder
	if h == nil {
		return
	}
	now := s.clock()
	lead := s.leadTime()
	type marked struct {
		id meetingwire.MeetingBookingID
		m  instance
	}
	var marks []marked
	for _, b := range snap.bookings {
		m := b.Next
		if !b.acts() || !m.known() || m.Start.Add(-lead).After(now) || atMeeting(h, b, m) || !h.Since.Before(m.until()) ||
			(b.Behind.of(m) && sameInst(b.Behind.Other, h.Inst)) {
			continue
		}
		marks = append(marks, marked{b.ID, m})
	}
	if len(marks) == 0 || sw.failed {
		return
	}
	sw.wrote(s.commit(sw.ctx, func(next *state) error {
		cur := next.holder
		if cur == nil || cur.Key != h.Key {
			return errUnchanged
		}
		for _, x := range marks {
			// Only the meeting it was decided on: one skipped or moved meanwhile is not marked for the next one.
			if b := next.bookings[x.id]; b != nil && sameInst(b.Next, x.m) {
				b.Behind = &behind{For: mark{Event: b.Next.Event, Start: b.Next.Start}, Other: cur.Inst}
			}
		}
		return nil
	}))
}

// atMeeting reports whether hold h is the assistant at b's meeting m already: b's own hand-over of it, or of m as it is
// now (moved or renumbered: the same event), or another's hold of that same calendar occurrence (another booking of
// it, or a join now) at the same provider and account, under the same generation.
func atMeeting(h *hold, b *booking, m instance) bool {
	if h == nil || h.Provider != b.Provider || h.Account != b.Owner || h.Gen != b.Gen {
		return false
	}
	if h.Booking == b.ID && sameInst(h.Inst, m) {
		return true
	}
	return h.Inst.Event != "" && h.Inst.Event == m.Event
}

// ownerOver is a meeting the owner (or the chat, or a join now) asked for that rule booking c's next meeting overlaps:
// what the owner asked for is joined over what a rule booked, whichever starts first. False when c is not a rule's, or
// none overlaps it.
func ownerOver(st *state, c *booking) (instance, bool) {
	if !c.byRule() {
		return instance{}, false
	}
	if h := st.holder; h != nil && h.State != holdStopping && !h.ByRule && h.Booking != c.ID && h.span().overlaps(c.Next) &&
		!atMeeting(h, c, c.Next) {
		return h.Inst, true
	}
	ids := slices.Sorted(maps.Keys(st.bookings))
	for _, id := range ids {
		o := st.bookings[id]
		if o.byRule() || o.ID == c.ID || !st.shown(o) {
			continue
		}
		if m := shownOf(st, o); m.overlaps(c.Next) && !sameMeeting(o, m, c, c.Next) {
			return m, true
		}
	}
	return instance{}, false
}

// ownerAgainst is a booking the owner (or the chat) made whose meeting overlaps rule hold h's (another meeting than
// h's own) and is not over at now; nil when none does.
func ownerAgainst(st *state, h *hold, now time.Time) *booking {
	ids := slices.Sorted(maps.Keys(st.bookings))
	for _, id := range ids {
		o := st.bookings[id]
		if o.byRule() || o.ID == h.Booking || !st.shown(o) {
			continue
		}
		m := shownOf(st, o)
		if m.known() && m.until().After(now) && m.overlaps(h.span()) && !(o.Provider == h.Provider && o.Owner == h.Account && m.Event != "" && m.Event == h.Inst.Event) {
			return o
		}
	}
	return nil
}

// missedBehind is the meeting that held the assistant while b's meeting m went by: the one m's turn waited behind (also
// when m moved since, unless it was over before that meeting began), or the hold kept since before m ended (another
// meeting's).
func missedBehind(st *state, b *booking, m instance) (instance, bool) {
	if x := b.Behind; x != nil && x.For.Event == m.Event && (x.For.Start.Equal(m.Start) || x.Other.Start.Before(m.until())) {
		return x.Other, true
	}
	if h := st.holder; h != nil && h.Since.Before(m.until()) && !atMeeting(h, b, m) {
		return h.Inst, true
	}
	return instance{}, false
}

// asRead is b's next meeting at the time the calendar gives it now (o, when found: one moved went by, or not, at its
// new time); false when the owner declined it (nothing is told of a meeting they are not going to).
func asRead(b *booking, o meetingwire.Occurrence, found bool) (instance, bool) {
	m := b.Next
	if !found {
		return m, true
	}
	if o.Declined {
		return m, false
	}
	m.Start, m.End = o.Start.UTC(), o.End.UTC()
	return m, true
}

// tellMissed tells, once, that b's meeting m (its next) went by unjoined while another meeting held the assistant.
func tellMissed(next *state, b *booking, m instance, lang i18n.Lang, now time.Time) {
	if !m.known() || m.until().After(now) {
		return
	}
	other, ok := missedBehind(next, b, m)
	if !ok {
		return
	}
	key := noticeKey(b, "booking_skipped_busy", m)
	if b.told(key) {
		return
	}
	next.tell(b, key, noticeText(lang, "booking_skipped_busy", m, other), now)
	b.Told = append(b.Told, key)
}

// yield stops hold h's early wait so that a meeting that starts before it (and does not overlap it) takes the assistant:
// only once the provider says the wait let go; h's meeting goes back to be its booking's next, nothing skipped, nothing
// told. False when the wait did not let go.
func (sw *sweep) yield(h hold) bool {
	s := sw.s
	if s.stopHeld(sw.ctx, h) != meetingwire.HoldNone {
		return false
	}
	now := s.clock()
	err := s.commit(sw.ctx, func(next *state) error {
		if next.holder == nil || next.holder.Key != h.Key {
			return errStale
		}
		next.letGo(now)
		b := next.bookings[h.Booking]
		if b == nil {
			return nil
		}
		b.Done = slices.DeleteFunc(b.Done, func(m mark) bool { return m.Event == h.Inst.Event && m.Start.Equal(h.Inst.Start) })
		if !b.series() || !b.Next.known() || h.Inst.Start.Before(b.Next.Start) {
			b.Next = h.Inst
		}
		return nil
	})
	if err == nil {
		s.logf("booking %s's early wait was stopped for a meeting that comes before it; it is handed over again later", h.Booking)
	}
	return sw.wrote(err)
}

// confirm asks the calendar about c's next meeting right before its hand-over; false when it could not.
func (sw *sweep) confirm(c *booking) bool {
	if c.series() {
		bd, ok := sw.ready(c.Provider, c.Owner)
		if !ok || !sw.spend() {
			return false
		}
		callCtx, cancel := context.WithTimeout(sw.ctx, callTimeout)
		o, st, err := bd.p.Event(callCtx, c.Owner, c.Next.Event)
		cancel()
		now := sw.s.clock()
		if err != nil {
			sw.s.failedOn(c.ID, now)
			return false
		}
		sw.s.saw(calKey{c.Provider, c.Owner}, c.Next.Event, o, st == meetingwire.EventFound, now)
		lang := sw.s.host.UserLang()
		return sw.wrote(sw.s.commit(sw.ctx, func(next *state) error {
			cur := next.bookings[c.ID]
			if cur == nil || cur.Next.Event != c.Next.Event {
				return errUnchanged
			}
			if st == meetingwire.EventFound && eligible(next, cur, o, now) {
				cur.Next = instanceOf(o, now) // as it is now: moved or renumbered, followed
				return nil
			}
			if m, ok := asRead(cur, o, st == meetingwire.EventFound); ok {
				tellMissed(next, cur, m, lang, now) // over already: told when it went by behind another meeting
			}
			cur.Next = instance{} // cancelled, declined or over: the series goes on to its next one
			if n, ok := sw.s.nextCached(next, cur, now); ok && n.Event != c.Next.Event {
				cur.Next = n
			}
			return nil
		}))
	}
	return sw.lookup(c.ID)
}

// pass is c done with its next meeting without joining it: a once booking ends, a series goes on to its next. notice
// (an i18n key under hub-meetings) is told once, naming the meeting and the one that holds the assistant (other).
func (sw *sweep) pass(c *booking, notice string, other *hold) {
	s := sw.s
	now := s.clock()
	lang := s.host.UserLang()
	sw.wrote(s.commit(sw.ctx, func(next *state) error {
		b := next.bookings[c.ID]
		if b == nil || !sameInst(b.Next, c.Next) {
			return errUnchanged
		}
		m := b.Next
		if notice != "" {
			key := noticeKey(b, notice, m)
			if !b.told(key) {
				var o instance
				if other != nil {
					o = other.Inst
				}
				next.tell(b, key, noticeText(lang, notice, m, o), now)
				b.Told = append(b.Told, key)
			}
		}
		if !b.series() {
			delete(next.bookings, b.ID)
			if m.Event != "" {
				next.passFor(b.Provider, b.Owner, mark{Event: m.Event, Start: m.Start}, now) // passed: no rule books it again
			}
			return nil
		}
		b.Behind = nil
		b.Done = append(b.Done, mark{Event: m.Event, Start: m.Start})
		b.Next = instance{}
		if n, ok := s.nextCached(next, b, now); ok {
			b.Next = n
		}
		return nil
	}))
	if other != nil {
		s.logf("booking %s skipped a meeting that overlaps one the assistant is held by", c.ID)
	}
}

// preempt stops the wait of hold h so that c, which starts first or is the owner's, takes the assistant: only once the
// provider says the wait let go; h's booking then passes that meeting (told once). False when it did not let go.
func (sw *sweep) preempt(h hold, c *booking) bool {
	if sw.s.stopHeld(sw.ctx, h) != meetingwire.HoldNone {
		return false
	}
	return sw.giveWay(h, c)
}

// giveWay lets hold h go, its wait stopped (the provider holds nothing for it), for booking c: h's meeting is skipped
// (told once, as passed over for c). False when that could not be kept.
func (sw *sweep) giveWay(h hold, c *booking) bool {
	s := sw.s
	now := s.clock()
	lang := s.host.UserLang()
	err := s.commit(sw.ctx, func(next *state) error {
		if next.holder == nil || next.holder.Key != h.Key {
			return errStale
		}
		next.letGo(now)
		b := next.bookings[h.Booking]
		if b == nil {
			return nil
		}
		notice := "booking_skipped_overlap"
		if b.byRule() && !c.byRule() {
			notice = "booking_skipped_rule"
		}
		key := noticeKey(b, notice, h.Inst)
		if !b.told(key) {
			next.tell(b, key, noticeText(lang, notice, h.Inst, c.Next), now)
			b.Told = append(b.Told, key)
		}
		if !b.series() {
			delete(next.bookings, b.ID)
		}
		return nil
	})
	if err == nil {
		s.logf("booking %s's wait was stopped for booking %s", h.Booking, c.ID)
	}
	return sw.wrote(err)
}

// handOver hands c's next meeting to its provider's join: the hold is kept first (with the join's id), then the
// provider is asked, then its answer is kept (settle). False when the hold could not be kept.
func (sw *sweep) handOver(c *booking) bool {
	s := sw.s
	now := s.clock()
	join := meetingwire.MeetingJoinID(newID())
	key := fmt.Sprintf("%s/%s/%d", c.ID, c.Next.Event, c.Next.Start.Unix())
	var h hold
	var bk booking
	err := s.commit(sw.ctx, func(next *state) error {
		b := next.bookings[c.ID]
		if b == nil || !sameInst(b.Next, c.Next) || !next.free() || next.refused(b.Provider, b.Owner, b.Gen) != nil {
			return errStale // b's binding no longer covers it now (it cannot tell, or b is out of sight: scoped)
		}
		h = hold{Kind: kindHold, Key: key, Booking: b.ID, Seq: b.Seq, Provider: b.Provider, Account: b.Owner, Gen: b.Gen,
			ByRule: b.byRule(), Inst: b.Next, Join: join, State: holdPending, Since: now}
		next.holder = &h
		if !b.series() && b.Next.Event != "" {
			next.passFor(b.Provider, b.Owner, mark{Event: b.Next.Event, Start: b.Next.Start}, now) // handed over: no rule books it again
		}
		if b.series() {
			b.Done = append(b.Done, mark{Event: b.Next.Event, Start: b.Next.Start})
		}
		b.Behind = nil
		b.Next = instance{}
		if b.series() {
			if n, ok := s.nextCached(next, b, now); ok {
				b.Next = n
			}
		}
		bk = *b
		return nil
	})
	if err != nil {
		if !errors.Is(err, errStale) {
			s.failedOn(c.ID, now)
		}
		sw.wrote(err)
		return false
	}
	s.logf("booking %s's meeting starts soon; handing it to the %s join", c.ID, c.Provider)
	j, jerr := s.askJoin(i18n.With(sw.ctx, s.host.UserLang()), c.Provider, orderOf(h, &bk), nil)
	if jerr != nil {
		s.logf("booking %s: %v", c.ID, jerr)
	}
	return sw.wrote(s.settle(sw.ctx, key, c.Provider, c.Owner, j, jerr))
}

// ---- telling the owner ----

// noticeKey names one notice of b about meeting m (told once).
func noticeKey(b *booking, kind string, m instance) string {
	at := ""
	if m.known() {
		at = m.Start.UTC().Format("0601021504")
	}
	return fmt.Sprintf("%s-%s-%s-%s", b.ID, strings.TrimPrefix(kind, "booking_"), m.Event, at)
}

// noticeText is notice (an i18n key under hub-meetings) in lang, naming m (and other).
func noticeText(lang i18n.Lang, notice string, m, other instance) string {
	args := i18n.Args{"meeting": meetingName(lang, m)}
	if other.known() || other.Title != "" || other.Display != "" {
		args["other"] = meetingName(lang, other)
	}
	return i18n.T(lang, "hub-meetings."+notice, args)
}

// meetingName is how a notice names a meeting: its title, or (a private event, a typed meeting) its number as the
// owner reads it, never a private title.
func meetingName(lang i18n.Lang, m instance) string {
	if t := strings.TrimSpace(m.Title); t != "" && !m.Private {
		return i18n.T(lang, "hub-meetings.meeting_titled", i18n.Args{"title": t})
	}
	if d := strings.TrimSpace(m.Display); d != "" {
		return i18n.T(lang, "hub-meetings.meeting_number", i18n.Args{"number": d})
	}
	return i18n.T(lang, "hub-meetings.meeting_unnamed", nil)
}

// tell tells the owner what is kept to tell, each on its provider's channel for the account it is for, through gate at
// that moment (tellOwner): one revoked since (joining there off, another account or generation) is dropped, never told;
// one whose provider cannot tell yet waits; one that fails is told again later, up to maxTries times.
func (sw *sweep) tell() {
	s := sw.s
	snap := s.kept() // revoked ones too: those are dropped here
	if len(snap.outbox) == 0 {
		return
	}
	now := s.clock()
	type result struct {
		key   string
		drop  bool
		retry time.Time
	}
	var results []result
	for _, n := range snap.outbox {
		if now.Before(n.RetryAt) {
			continue
		}
		err := s.tellOwner(sw.ctx, *n)
		switch {
		case errors.Is(err, meetingwire.ErrNotReady), errors.Is(err, meetingwire.ErrNotFound):
			continue // its provider cannot tell yet, its revocation is pending, or it is not in the build: kept
		case err == nil, errors.Is(err, meetingwire.ErrAccountChanged), errors.Is(err, meetingwire.ErrOff):
			results = append(results, result{key: n.Key, drop: true}) // told, or revoked since: never told
		case n.Tries+1 >= maxTries:
			s.logf("telling the owner a notice failed %d times; given up: %v", maxTries, err)
			results = append(results, result{key: n.Key, drop: true})
		default:
			p := pace{fails: n.Tries}
			p.failed(s.clock(), 0)
			results = append(results, result{key: n.Key, retry: p.next})
		}
	}
	if len(results) == 0 {
		return
	}
	sw.wrote(s.commitAll(sw.ctx, func(next *state) error {
		for _, r := range results {
			i := slices.IndexFunc(next.outbox, func(n *notice) bool { return n.Key == r.key })
			if i < 0 {
				continue
			}
			if r.drop {
				next.outbox = slices.Delete(next.outbox, i, i+1)
				continue
			}
			next.outbox[i].Tries++
			next.outbox[i].RetryAt = r.retry
		}
		return nil
	}))
}

// ---- the next run ----

// wake is when the loop wants to run next: a hand-over, a read, a hold to ask about, a stop or a notice to try again
// (the loop looks at the clock every maxLoopWait anyway).
func (sw *sweep) wake() time.Time {
	s := sw.s
	now := s.clock()
	wake := now.Add(maxLoopWait)
	soonest := func(t time.Time) {
		if !t.IsZero() && t.Before(wake) {
			wake = t
		}
	}
	snap := s.snapshot()
	lead := s.leadTime()
	s.mu.Lock()
	for _, b := range snap.bookings {
		if _, ok := sw.ready(b.Provider, b.Owner); !ok || !b.acts() {
			continue
		}
		if b.Next.known() {
			t := b.Next.Start.Add(-lead)
			if p := s.backoff[b.ID]; p != nil && p.next.After(t) {
				t = p.next
			}
			soonest(t)
		}
		if c := s.cals[calKey{b.Provider, b.Owner}]; c != nil && b.calendar() {
			soonest(later(c.read.Add(refresh), c.pace.next))
		}
	}
	s.mu.Unlock()
	if h := snap.holder; h != nil && h.State == holdPending {
		soonest(h.RetryAt)
	}
	for _, x := range snap.stops {
		soonest(x.RetryAt)
	}
	for _, n := range snap.outbox {
		soonest(n.RetryAt)
	}
	s.mu.Lock()
	for _, r := range s.pending {
		soonest(r.retry) // a revocation that failed: tried again then
	}
	s.mu.Unlock()
	return later(wake, now.Add(minLoopWait))
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// sameInst reports whether a and b are the same meeting as last read (its occurrence, time and reference).
func sameInst(a, b instance) bool {
	return a.Event == b.Event && a.Start.Equal(b.Start) && a.End.Equal(b.End) && a.Meeting == b.Meeting
}

// remember keeps o in k's calendar as read at at, also in the whole view the rules decide on when it is there: a
// meeting read again by its id is never decided on as it was before (TestADroppedRuleMeetingIsNotBookedAgainFromTheView).
func (s *Service) remember(k calKey, o meetingwire.Occurrence, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cals[k]
	if c == nil {
		c = &calCache{}
		s.cals[k] = c
	}
	if c.events == nil {
		c.events = map[meetingwire.MeetingEventID]seen{}
	}
	if _, ok := c.events[o.Event]; ok || len(c.events) < maxCached {
		c.events[o.Event] = seen{o, at}
	}
	if i := slices.IndexFunc(c.view, func(x meetingwire.Occurrence) bool { return x.Event == o.Event }); i >= 0 {
		c.view[i] = o // the view's readers take copies (ruleView)
	}
}

// dropSeen drops occurrence id, which the calendar says is gone, from k's calendar and its whole view.
func (s *Service) dropSeen(k calKey, id meetingwire.MeetingEventID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cals[k]
	if c == nil {
		return
	}
	delete(c.events, id)
	c.view = slices.DeleteFunc(c.view, func(x meetingwire.Occurrence) bool { return x.Event == id })
}

// saw keeps what the calendar answered about occurrence id of k just now (o when found, else gone).
func (s *Service) saw(k calKey, id meetingwire.MeetingEventID, o meetingwire.Occurrence, found bool, at time.Time) {
	if found {
		s.remember(k, o, at)
		return
	}
	s.dropSeen(k, id)
}

// adopt makes h follow the join the provider answered with: one it followed already for the same meeting (asked from
// elsewhere first) answers under its own id.
func adopt(h *hold, j meetingwire.MeetingJoin) {
	if j.JoinID != "" && j.JoinID != h.Join {
		h.Join = j.JoinID
	}
}

// giveUp lets hold h go without its meeting (it cannot be joined: notice says why, told once): a once booking ends, a
// series goes on to its next.
func (s *Service) giveUp(ctx context.Context, h hold, notice string) error {
	now := s.clock()
	lang := s.host.UserLang()
	return s.commit(ctx, func(next *state) error {
		if next.holder == nil || next.holder.Key != h.Key {
			return errUnchanged
		}
		next.letGo(now)
		b := next.bookings[h.Booking]
		if b == nil {
			return nil
		}
		if key := noticeKey(b, notice, h.Inst); !b.told(key) {
			next.tell(b, key, noticeText(lang, notice, h.Inst, instance{}), now)
			b.Told = append(b.Told, key)
		}
		if !b.series() {
			delete(next.bookings, b.ID)
		}
		return nil
	})
}
