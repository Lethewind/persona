package meetings

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// BookingInput is one booking asked for and by whom: the owner's route, and the assistant's chat tool and the owner's
// auto-join rules (their sources), all call Book with it.
type BookingInput struct {
	source   meetingwire.MeetingBookingSource
	provider meetingwire.MeetingProviderID
	event    meetingwire.MeetingEventID
	repeat   meetingwire.MeetingBookingRepeat
	input    string
	start    time.Time
	passcode string
}

// OwnerBooking is what the owner's route books (POST /api/v1/meetings/bookings).
func OwnerBooking(req meetingwire.MeetingBookingRequest) BookingInput {
	return Booking(meetingwire.MeetingBookingSourceOwner, req)
}

// Booking is req booked by source (the chat tool's and the rules' way in).
func Booking(source meetingwire.MeetingBookingSource, req meetingwire.MeetingBookingRequest) BookingInput {
	return BookingInput{source: source, provider: req.Provider, event: req.EventID, repeat: req.Repeat, input: req.Input,
		start: req.Start, passcode: req.Passcode}
}

// ---- the owner's routes ----

// Bookings is every booking of the providers that can join meetings here (GET /api/v1/meetings/bookings), by the start
// of its next meeting. meetingwire.ErrNotReady: they cannot be read now (a client shows that, never an empty list).
func (s *Service) Bookings(ctx context.Context) (meetingwire.MeetingBookings, error) {
	none := meetingwire.MeetingBookings{Bookings: []meetingwire.MeetingBooking{}}
	if !s.On() {
		return none, meetingwire.ErrOff
	}
	if err := s.ready(ctx); err != nil {
		return none, err
	}
	out, unknown := s.view()
	if unknown {
		return none, meetingwire.ErrNotReady // a provider that cannot tell yet: never a list without its bookings
	}
	return out, nil
}

// Book books a meeting (POST /api/v1/meetings/bookings, and the chat's and the rules' sources): a calendar occurrence,
// every occurrence of its repeating event, or a typed meeting at a start, for the provider's account now. Booking what
// that account booked already answers that booking (with the passcode given now). A series takes over the once
// bookings of its occurrences: the earliest booked one's place in the overlap order and, when no passcode is given, the
// earliest readable passcode of them (the one holding the assistant included), one that can no longer be read only
// when none can. The answer comes once the booking is kept; a meeting that starts within the lead is handed over by
// the loop at once.
func (s *Service) Book(ctx context.Context, in BookingInput) (meetingwire.MeetingBooking, error) {
	r, err := s.book(ctx, in)
	return r.booking, err
}

// booked is what Book did, as one write decided it: the booking that covers the meeting; whether it was made now
// (else it covered the meeting already) and whether the passcode given now replaced the one it had; and the once
// bookings a series took over, as they were shown.
type booked struct {
	booking               meetingwire.MeetingBooking
	made, passcodeChanged bool
	folded                []meetingwire.MeetingBooking
}

func (s *Service) book(ctx context.Context, in BookingInput) (booked, error) {
	var none booked
	repeat := in.repeat
	if repeat == "" {
		repeat = meetingwire.MeetingBookingRepeatOnce
	}
	if !repeat.Valid() || !in.source.Valid() {
		return none, meetingwire.ErrBadInput
	}
	if err := s.ready(ctx); err != nil {
		return none, err
	}
	bnd, order, err := s.order(ctx, in.provider, in.event, in.input, in.passcode)
	if err != nil {
		return none, err
	}
	now := s.clock()
	b := &booking{Kind: kindBooking, ID: meetingwire.MeetingBookingID(newID()), Provider: bnd.p.ID(), Repeat: repeat,
		Source: in.source, Owner: bnd.b.Account, Gen: bnd.b.Gen, Created: now, passcode: order.Passcode}
	if order.Event != "" {
		o, err := s.occurrence(ctx, bnd, order.Event)
		if err != nil {
			return none, meetingwire.ErrNotFound
		}
		if b.series() && o.o.Series == "" {
			return none, meetingwire.ErrBadInput
		}
		inst := instanceOf(o.o, o.at) // read when the calendar said it, never when it was picked
		b.First, b.Next, b.Series = inst, inst, o.o.Series
		if !b.series() {
			b.Event = o.o.Event
		}
	} else {
		if b.series() || in.start.IsZero() || in.start.After(now.Add(maxAhead)) || !in.start.Add(typedLength).After(now) {
			return none, meetingwire.ErrBadInput
		}
		_, display, _ := bnd.p.ParseMeeting(in.input)
		inst := instance{Start: in.start.UTC(), Meeting: order.Meeting, Display: display}
		b.First, b.Next, b.Typed = inst, inst, &typedKey{Meeting: order.Meeting, Start: in.start.UTC()}
	}

	var kept meetingwire.MeetingBookingID
	var r booked
	err = s.commit(ctx, func(next *state) error {
		if s.revoking(b.Provider) {
			return meetingwire.ErrNotReady
		}
		if err := next.refused(b.Provider, b.Owner, b.Gen); err != nil {
			return err // joining there moved on since the order was made: never kept under an older generation
		}
		if same := sameIn(next, b); same != nil {
			kept = same.ID
			taken := same.byRule() && !b.byRule()
			if taken {
				if next.count() >= maxBookings {
					return meetingwire.ErrLimit
				}
				same.Source, same.Rule = b.Source, "" // the owner (or the chat) asked for it now: theirs, never a rule's to drop
				if h := next.holder; h != nil && h.Booking == same.ID {
					h.ByRule = false // its wait is the owner's now too: it never gives way as a rule's
				}
			}
			if b.passcode == "" || b.passcode == same.passcode {
				if taken {
					return nil
				}
				return errUnchanged
			}
			same.passcode, same.passcodeLost = b.passcode, false // used from its next hand-over
			r.passcodeChanged = true
			return nil
		}
		var folded, once []*booking // once: every once booking of its occurrences, folded or holding the assistant
		if b.series() {
			h := next.holder
			for id, o := range next.bookings { // the once bookings of its occurrences fold into it
				if o.series() || o.Provider != b.Provider || o.Owner != b.Owner || o.Series != b.Series {
					continue
				}
				if once = append(once, o); h != nil && h.Booking == id {
					if o.byRule() && !b.byRule() {
						// The owner asked for its series: the occurrence a rule's wait holds is theirs now too, never a
						// rule's to give way or be dropped.
						o.Source, o.Rule = b.Source, ""
						h.ByRule = false
					}
					continue // the one that holds the assistant goes on as it is: the series takes over after it
				}
				folded = append(folded, o)
			}
			bySeq := func(x, y *booking) int { return cmp.Compare(x.Seq, y.Seq) }
			slices.SortFunc(folded, bySeq)
			slices.SortFunc(once, bySeq)
			for _, o := range folded {
				r.folded = append(r.folded, viewIn(next, o, now))
			}
			for _, o := range folded {
				delete(next.bookings, o.ID)
			}
			// An occurrence the assistant is at already (a once booking's hand-over, or a join now) is the series'
			// handed over: it goes on from the one after. Only a hold of this generation is in sight (scoped): a revoked
			// one never is.
			if h != nil && h.State != holdStopping && h.Provider == b.Provider && h.Account == b.Owner && h.Inst.Event != "" {
				if h.Booking != "" && next.bookings[h.Booking] != nil && next.bookings[h.Booking].Series == b.Series && !b.done(h.Inst) {
					b.Done = append(b.Done, mark{Event: h.Inst.Event, Start: h.Inst.Start})
				}
				if b.Next.Event == h.Inst.Event {
					if !b.done(b.Next) {
						b.Done = append(b.Done, mark{Event: b.Next.Event, Start: b.Next.Start})
					}
					b.Next = instance{}
					if n, ok := s.nextCached(next, b, now); ok {
						b.Next = n
					}
				}
			}
		}
		next.meta.Seq++
		b.Seq = next.meta.Seq
		if len(folded) > 0 {
			b.Seq = folded[0].Seq // the series stands where the earliest booked of them stood
		}
		if b.passcode == "" { // the earliest readable passcode; one that can no longer be read only when none can
			i := slices.IndexFunc(once, func(o *booking) bool { return o.passcode != "" })
			if i < 0 {
				i = slices.IndexFunc(once, func(o *booking) bool { return o.passcodeLost })
			}
			if i >= 0 {
				b.passcode, b.passcodeLost, b.PasscodeEnc = once[i].passcode, once[i].passcodeLost, once[i].PasscodeEnc
			}
		}
		next.bookings[b.ID] = b
		if !b.byRule() && next.count() > maxBookings {
			return meetingwire.ErrLimit
		}
		kept = b.ID
		return nil
	})
	if err != nil {
		return none, err
	}
	if r.made = kept == b.ID; r.made {
		s.logf("booked %s (%s, %s, %s)", b.ID, b.Provider, b.Repeat, b.Source)
	}
	s.Kick()
	r.booking, err = s.viewOf(kept)
	return r, err
}

// sameIn is the booking of st that already covers what b would, for the same account and generation; nil when none.
func sameIn(st *state, b *booking) *booking {
	for _, o := range st.bookings {
		if o.Provider != b.Provider || o.Owner != b.Owner || o.Gen != b.Gen || !o.acts() {
			continue // another account's, or revoked (another generation): never the one that covers it
		}
		switch {
		case b.series() && o.series() && o.Series == b.Series:
			return o
		case !b.series() && b.Event != "" && (o.Event == b.Event || (o.series() && b.Series != "" && o.Series == b.Series &&
			!o.skipped(b.Next.Event) && !o.done(b.Next))):
			return o
		case b.Typed != nil && o.Typed != nil && o.Typed.Meeting == b.Typed.Meeting && o.Typed.Start.Equal(b.Typed.Start):
			return o
		}
	}
	return nil
}

// Cancel cancels a booking (DELETE /api/v1/meetings/bookings/{id}?repeat=): expect is what the owner was shown it
// covers (once, or a whole series), and a booking that is not that is refused (meetingwire.ErrChanged), never cancelled
// wider than asked. A wait it was handed to is stopped (kept as a stop until the provider let it go, across a
// restart); a meeting the assistant is in goes on. The answer, once kept, is the bookings left.
func (s *Service) Cancel(ctx context.Context, id meetingwire.MeetingBookingID, expect meetingwire.MeetingBookingRepeat) (meetingwire.MeetingBookings, error) {
	if !s.On() {
		return meetingwire.MeetingBookings{}, meetingwire.ErrOff
	}
	if !expect.Valid() {
		return meetingwire.MeetingBookings{}, meetingwire.ErrBadInput
	}
	now := s.clock()
	err := s.commit(ctx, func(next *state) error {
		b := next.bookings[id]
		if b == nil {
			return meetingwire.ErrNotFound
		}
		if b.Repeat != expect {
			return meetingwire.ErrChanged
		}
		delete(next.bookings, id)
		passed(next, b, now) // what the owner cancelled no rule books again
		if h := next.holder; h != nil && h.Booking == id && h.State != holdJoined {
			next.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now)
		}
		return nil
	})
	if err != nil {
		return meetingwire.MeetingBookings{}, err
	}
	s.logf("the owner cancelled booking %s", id)
	if err := s.stopNow(ctx); err != nil {
		s.logf("keeping the waits stopped: %v (asked again by the next sweep)", err)
	}
	s.Kick()
	out, _ := s.view()
	return out, nil
}

// Skip skips one occurrence of a series booking, the one event names or its next (POST
// /api/v1/meetings/bookings/{id}/skip), stopping a wait it was handed to, and answers the booking once kept. Skipped
// occurrences ahead are never forgotten: past maxSkipped more are refused (meetingwire.ErrLimit).
func (s *Service) Skip(ctx context.Context, id meetingwire.MeetingBookingID, event meetingwire.MeetingEventID) (meetingwire.MeetingBooking, error) {
	if !s.On() {
		return meetingwire.MeetingBooking{}, meetingwire.ErrOff
	}
	now := s.clock()
	event = meetingwire.MeetingEventID(strings.TrimSpace(string(event)))
	s.learn(ctx, id, event) // its start, when it was never read: kept with the skip
	var skipped *meetingwire.MeetingBooking
	err := s.commit(ctx, func(next *state) error {
		b := next.bookings[id]
		if b == nil {
			return meetingwire.ErrNotFound
		}
		if !b.series() && b.byRule() {
			// A rule's booking is one meeting: skipping it ends it, and no rule books that meeting again.
			v := viewIn(next, b, now)
			v.Next, v.Overlaps, v.OverlapFirst = nil, nil, false
			skipped = &v
			delete(next.bookings, id)
			passed(next, b, now)
			if h := next.holder; h != nil && h.Booking == id && h.State != holdJoined {
				next.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now)
			}
			return nil
		}
		if !b.series() {
			return meetingwire.ErrBadInput
		}
		skip := mark{Event: event}
		shown := shownOf(next, b)
		switch {
		case skip.Event == "" || skip.Event == shown.Event:
			skip = mark{Event: shown.Event, Start: shown.Start}
		default:
			s.mu.Lock()
			if o, ok := s.cals[calKey{b.Provider, b.Owner}].lookup(skip.Event); ok {
				skip.Start = o.o.Start.UTC()
			}
			s.mu.Unlock()
		}
		if skip.Event == "" {
			return errUnchanged
		}
		if len(b.Skipped) >= maxSkipped { // else the sweep does, once it knows which were put off
			b.prune(now)
		}
		if !b.skipped(skip.Event) {
			if len(b.Skipped) >= maxSkipped {
				return meetingwire.ErrLimit
			}
			b.Skipped = append(b.Skipped, skip) // a start not known: kept until the calendar says it
		}
		if h := next.holder; h != nil && h.Booking == id && h.Inst.Event == skip.Event && h.State != holdJoined {
			next.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now)
		}
		if b.Next.Event == skip.Event {
			b.Next = instance{} // its next one, from what was read of the calendar (the loop reads it again)
			if n, ok := s.nextCached(next, b, now); ok {
				b.Next = n
			}
		}
		return nil
	})
	if err != nil {
		return meetingwire.MeetingBooking{}, err
	}
	s.logf("the owner skipped one meeting of booking %s", id)
	if err := s.stopNow(ctx); err != nil {
		s.logf("keeping the waits stopped: %v (asked again by the next sweep)", err)
	}
	if skipped != nil {
		s.Kick()
		return *skipped, nil
	}
	s.fillNext(ctx, id)
	s.Kick()
	return s.viewOf(id)
}

// lookup is one occurrence of c (nil-safe).
func (c *calCache) lookup(id meetingwire.MeetingEventID) (seen, bool) {
	if c == nil {
		return seen{}, false
	}
	o, ok := c.events[id]
	return o, ok
}

// Revoke drops at once and for good what provider's joining generation (meetingwire.Binding.Gen) no longer covers:
// joining there was turned off (or off and on again), or its owner left or changed, and the provider moved its
// generation in the same write. Every booking, hold and notice made under another generation goes (all of the
// provider's while it is off or cannot tell); the wait the hold was handed to is kept to stop (letGo). Turning joining
// on again revives none of them, and the next sweep revokes the same way whatever this one could not keep (a restart or
// a failed write in between included): the provider's generation, never this call, is what revokes. Until it is kept,
// nothing of that provider is booked, handed over, joined or told (pending); one that failed is tried again by the
// sweep, paced (revocations), and the loop is woken to plan for it.
func (s *Service) Revoke(ctx context.Context, provider meetingwire.MeetingProviderID) error {
	err := s.revoke(ctx, provider)
	if err != nil {
		s.Kick()
	}
	return err
}

// revoke is Revoke without waking the loop (the sweep's own: a revocation that keeps failing never spins it). Only the
// last revocation of the provider begun clears its pending, so one that failed is never taken for kept by an earlier
// one that ended after it; a failed one is tried again no sooner than loadBackoff.
func (s *Service) revoke(ctx context.Context, provider meetingwire.MeetingProviderID) error {
	if provider == "" {
		return nil
	}
	s.mu.Lock()
	s.revokes++
	seq := s.revokes
	r := s.pending[provider]
	if r == nil {
		r = &revoking{}
		s.pending[provider] = r
	}
	r.seq = seq
	s.mu.Unlock()
	s.forget(provider, "")
	now := s.clock()
	dropped := 0
	err := s.commitAll(ctx, func(next *state) error {
		bd, present := s.live(provider) // as it is at the moment of the write
		dropped = revokeIn(next, provider, bd, present, now)
		return nil
	})
	if err != nil {
		s.logf("revoking the %s bookings: %v (kept pending)", provider, err)
		s.mu.Lock()
		if r := s.pending[provider]; r != nil { // none: a revocation begun after this one was kept, covering it
			r.retry = s.clock().Add(loadBackoff)
		}
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	if r := s.pending[provider]; r != nil && r.seq == seq {
		delete(s.pending, provider)
	}
	s.mu.Unlock()
	if dropped > 0 {
		s.logf("dropped %d bookings of %s: joining was turned off or its account left or changed", dropped, provider)
	}
	if err := s.stopNow(ctx); err != nil {
		s.logf("keeping the waits stopped: %v (asked again by the next sweep)", err)
	}
	return nil
}

// revoked reports whether what was made under generation gen for account at provider is revoked by the provider's
// binding now (bd; present false: absent from the build, nothing is revoked): joining there is off or cannot tell, its
// account is another, or its generation moved.
func revoked(bd bound, present bool, account string, gen uint64) bool {
	if !present {
		return false
	}
	switch bd.b.State {
	case meetingwire.BindingOff, meetingwire.BindingUnknown:
		return true
	}
	return bd.b.Account == "" || bd.b.Account != account || bd.b.Gen != gen
}

// revokeIn drops from next what provider's binding (bd) revokes: its bookings, the hold (let go: its join kept to stop)
// and the notices still to tell; it answers how many bookings went.
func revokeIn(next *state, provider meetingwire.MeetingProviderID, bd bound, present bool, now time.Time) int {
	dropped := 0
	for id, b := range next.bookings {
		if b.Provider == provider && revoked(bd, present, b.Owner, b.Gen) {
			delete(next.bookings, id)
			dropped++
		}
	}
	if h := next.holder; h != nil && h.Provider == provider && revoked(bd, present, h.Account, h.Gen) {
		next.letGo(now) // the provider lets its joins go with the generation; its wait is asked to stop all the same
	}
	next.outbox = slices.DeleteFunc(next.outbox, func(n *notice) bool {
		return n.Provider == provider && revoked(bd, present, n.Account, n.Gen)
	})
	next.rules = slices.DeleteFunc(next.rules, func(rs *ruleSet) bool { // another account's rules never apply
		return rs.Provider == provider && rulesRevoked(bd, present, rs.Owner)
	})
	return dropped
}

// passed keeps what booking b (cancelled or skipped by the owner) was for as passed by its account's rules: its meeting,
// or its whole series, so no rule books it again.
func passed(next *state, b *booking, now time.Time) {
	switch {
	case b.series():
		next.rulesFor(b.Provider, b.Owner).passSeries(b.Series)
	case b.Event != "":
		m := shownOf(next, b)
		if !m.known() {
			m = b.First
		}
		next.rulesFor(b.Provider, b.Owner).pass(mark{Event: b.Event, Start: m.Start, Owner: true}, now)
	}
}

// ---- views ----

// The owner sees what the providers' bindings cover now (a scoped snapshot, shown): the current account's bookings
// under the current generation, and their hold; only those are shown, overlapped or ranked.

// viewOf is booking id as the owner sees it now (the one it was folded into, or none when it ended at once).
func (s *Service) viewOf(id meetingwire.MeetingBookingID) (meetingwire.MeetingBooking, error) {
	snap := s.snapshot()
	if snap == nil {
		return meetingwire.MeetingBooking{}, meetingwire.ErrNotReady
	}
	b := snap.bookings[id]
	if b == nil || !snap.shown(b) {
		return meetingwire.MeetingBooking{}, meetingwire.ErrNotFound
	}
	return viewIn(snap, b, s.clock()), nil
}

// view is every booking of the account each provider of this build is for now, by its next meeting's start; unknown
// is true when a provider that holds bookings cannot tell yet (its bookings are not shown meanwhile).
func (s *Service) view() (out meetingwire.MeetingBookings, unknown bool) {
	now := s.clock()
	snap, bs := s.snapshotWith()
	out = meetingwire.MeetingBookings{Bookings: []meetingwire.MeetingBooking{}}
	if snap == nil {
		return out, false
	}
	for _, b := range snap.bookings {
		switch {
		case snap.shown(b):
			out.Bookings = append(out.Bookings, viewIn(snap, b, now))
		case b.acts() && bs[b.Provider].b.State == meetingwire.BindingUnknown:
			unknown = true
		}
	}
	slices.SortFunc(out.Bookings, func(a, b meetingwire.MeetingBooking) int {
		switch {
		case a.Next == nil && b.Next == nil:
		case a.Next == nil:
			return 1
		case b.Next == nil:
			return -1
		default:
			if c := a.Next.Start.Compare(b.Next.Start); c != 0 {
				return c
			}
		}
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out, unknown
}

// shownOf is the meeting b's view shows: the one it handed over while that holds the assistant, else its next.
func shownOf(st *state, b *booking) instance {
	if h := st.holder; h != nil && h.Booking == b.ID && h.State != holdStopping {
		return h.Inst
	}
	return b.Next
}

// rank is where a meeting stands in the overlap rule: its start, then the order its booking was made (seq), then its
// booking's id, so two never tie.
type rank struct {
	start time.Time
	seq   uint64
	id    meetingwire.MeetingBookingID
}

// rankOf is booking b's meeting m in the overlap rule.
func rankOf(b *booking, m instance) rank { return rank{m.Start, b.Seq, b.ID} }

// over reports whether a meeting (ranked ra; aRule: a rule booked it) is joined over an overlapping one (rb, bRule):
// what the owner (or the chat) booked over what a rule booked, else by rank.
func over(aRule bool, ra rank, bRule bool, rb rank) bool {
	if aRule != bRule {
		return bRule
	}
	return ra.before(rb)
}

// before reports whether a is joined over b: it starts first; at the same start, it was booked first.
func (a rank) before(b rank) bool {
	if !a.start.Equal(b.start) {
		return a.start.Before(b.start)
	}
	if a.seq != b.seq {
		return a.seq < b.seq
	}
	return a.id < b.id
}

// viewIn is b as the owner sees it: the shown meeting's own details, its join, and the other bookings of the current
// accounts (st, scoped) whose meeting overlaps it (at any provider: the assistant is in one meeting at a time).
func viewIn(st *state, b *booking, now time.Time) meetingwire.MeetingBooking {
	m := shownOf(st, b)
	names := m
	if !names.known() {
		names = b.First
	}
	v := meetingwire.MeetingBooking{ID: b.ID, Provider: b.Provider, Repeat: b.Repeat, Source: b.Source, Rule: b.Rule, Title: names.Title,
		Private: names.Private, MeetingDisplay: names.Display, CreatedAt: b.Created, PasscodeUnreadable: b.passcodeLost}
	if !m.known() {
		return v
	}
	v.Next = &meetingwire.MeetingBookingOccurrence{EventID: m.Event, Start: m.Start, End: m.End}
	if h := st.holder; h != nil && h.Booking == b.ID && h.State != holdStopping {
		v.Next.JoinID = h.Join
		switch h.State {
		case holdWaiting:
			v.Next.JoinState = meetingwire.MeetingJoinStateWaiting
		case holdJoined:
			v.Next.JoinState = meetingwire.MeetingJoinStateJoined
		}
	}
	win := true
	for _, o := range st.bookings {
		om := shownOf(st, o)
		if o.ID == b.ID || !st.shown(o) || !om.overlaps(m) || sameMeeting(o, om, b, m) {
			continue
		}
		v.Overlaps = append(v.Overlaps, o.ID)
		if !over(b.byRule(), rankOf(b, m), o.byRule(), rankOf(o, om)) {
			win = false
		}
	}
	slices.Sort(v.Overlaps)
	v.OverlapFirst = len(v.Overlaps) > 0 && win
	return v
}

// sameMeeting reports whether booking a's meeting am and booking b's meeting bm are one meeting (the same calendar
// occurrence of the same account): never an overlap of the assistant with itself.
func sameMeeting(a *booking, am instance, b *booking, bm instance) bool {
	return a.Provider == b.Provider && a.Owner == b.Owner && am.Event != "" && am.Event == bm.Event
}

// markBooked notes on the listed meetings (events, read as listed) the booking that covers each (and what it covers),
// the other bookings of the current accounts whose meeting overlaps it, whether it is the one joined over those, and the
// assistant's join of it: all as the providers' bindings cover them now (a scoped snapshot), never a revoked one's.
func (s *Service) markBooked(events []meetingwire.MeetingOccurrence, listed []meetingwire.Occurrence, now time.Time) {
	snap := s.snapshot()
	if snap == nil {
		return
	}
	covering := func(provider meetingwire.MeetingProviderID, o meetingwire.Occurrence) *booking {
		for _, b := range snap.bookings {
			if b.Provider != provider || !snap.shown(b) {
				continue
			}
			inst := instanceOf(o, time.Time{})
			if (b.Event != "" && b.Event == o.Event) || (b.series() && o.Series != "" && b.Series == o.Series &&
				!b.skipped(o.Event) && !o.Declined && (!b.done(inst) || shownOf(snap, b).Event == o.Event)) {
				return b
			}
		}
		return nil
	}
	type taken struct {
		inst instance
		by   *booking
	}
	var booked []taken
	for i, o := range listed {
		if b := covering(events[i].Provider, o); b != nil {
			booked = append(booked, taken{instanceOf(o, time.Time{}), b})
		}
	}
	for _, b := range snap.bookings {
		if m := shownOf(snap, b); !b.calendar() && m.known() && snap.shown(b) {
			booked = append(booked, taken{m, b})
		}
	}
	for i, o := range listed {
		own := covering(events[i].Provider, o)
		me := instanceOf(o, time.Time{})
		mine := rank{me.Start, snap.meta.Seq + 1, "~"} // an unbooked one is ranked as if the owner booked it now
		mineRule := false
		if own != nil {
			events[i].BookingID, events[i].BookingRepeat, mine, mineRule = own.ID, own.Repeat, rankOf(own, me), own.byRule()
		}
		if h := snap.holder; h != nil && h.Provider == events[i].Provider && covers(snap.binds, h.Provider, h.Account, h.Gen) &&
			h.Inst.Event == o.Event && o.Event != "" {
			switch h.State {
			case holdWaiting:
				events[i].JoinState = meetingwire.MeetingJoinStateWaiting
			case holdJoined:
				events[i].JoinState = meetingwire.MeetingJoinStateJoined
			}
		}
		win := true
		for _, t := range booked {
			if (t.inst.Event == o.Event && t.inst.Event != "") || (own != nil && t.by.ID == own.ID) || !t.inst.overlaps(me) ||
				slices.Contains(events[i].Overlaps, t.by.ID) {
				continue
			}
			events[i].Overlaps = append(events[i].Overlaps, t.by.ID)
			if !over(mineRule, mine, t.by.byRule(), rankOf(t.by, t.inst)) {
				win = false
			}
		}
		events[i].OverlapFirst = len(events[i].Overlaps) > 0 && win
	}
}

// fillNext gives series booking id its next occurrence when none is known: from its account's calendar, read now (no
// lock is held meanwhile) when nothing was read of it yet. The loop reads it otherwise.
func (s *Service) fillNext(ctx context.Context, id meetingwire.MeetingBookingID) {
	snap := s.snapshot()
	b := snap.bookings[id]
	if b == nil || !b.series() || b.Next.known() {
		return
	}
	k := calKey{b.Provider, b.Owner}
	s.mu.Lock()
	c := s.cals[k]
	read := c != nil && !c.read.IsZero()
	s.mu.Unlock()
	if !read {
		bd, ok := s.live(b.Provider)
		if !ok || bd.b.State != meetingwire.BindingReady || bd.b.Account != b.Owner {
			return
		}
		now := s.clock()
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		cal, err := bd.p.Calendar(callCtx, b.Owner, now.Add(-calendarBack), now.Add(bookingWindow))
		cancel()
		if err != nil || cal.Access != meetingwire.MeetingCalendarAccessReady {
			return
		}
		at := s.clock()
		s.cache(k, cal.Occurrences, at, false)
		s.keepView(k, cal.Occurrences, at)
		s.mu.Lock()
		if c := s.cals[k]; c != nil {
			c.read = at
		}
		s.mu.Unlock()
	}
	now := s.clock()
	found := false
	if err := s.commit(ctx, func(next *state) error {
		cur := next.bookings[id]
		if cur == nil || cur.Next.known() {
			found = true
			return errUnchanged
		}
		n, ok := s.nextCached(next, cur, now)
		if !ok {
			return errUnchanged
		}
		cur.Next, found = n, true
		return nil
	}); err != nil || found {
		return // not kept: the loop finds it (it reads a series whose next is not known)
	}
	// None in the calendar view: the series' own occurrences (one read; the loop goes on from there).
	bd, ok := s.live(b.Provider)
	if !ok || bd.b.State != meetingwire.BindingReady || bd.b.Account != b.Owner {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	occ, err := bd.p.Series(callCtx, b.Owner, b.Series, now.Add(-calendarBack), now.Add(seriesHorizon))
	cancel()
	if err != nil {
		return
	}
	now = s.clock()
	if err := s.commit(ctx, func(next *state) error {
		cur := next.bookings[id]
		if cur == nil || cur.Next.known() {
			return errUnchanged
		}
		o, ok := nextIn(next, cur, occ, now)
		if !ok {
			return errUnchanged
		}
		cur.Next, cur.SeriesRead = instanceOf(o, now), now
		return nil
	}); err != nil {
		s.logf("keeping booking %s's next meeting: %v (the loop reads it again)", id, err)
	}
}

// learn reads one occurrence of booking id's account by its id when nothing was read of it (best effort, no lock held).
func (s *Service) learn(ctx context.Context, id meetingwire.MeetingBookingID, event meetingwire.MeetingEventID) {
	snap := s.snapshot()
	if snap == nil || event == "" {
		return
	}
	b := snap.bookings[id]
	if b == nil {
		return
	}
	k := calKey{b.Provider, b.Owner}
	if _, ok := s.cached(k, event); ok {
		return
	}
	bd, ok := s.live(b.Provider)
	if !ok || bd.b.State != meetingwire.BindingReady || bd.b.Account != b.Owner {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	o, st, err := bd.p.Event(callCtx, b.Owner, event)
	cancel()
	if err == nil && st == meetingwire.EventFound {
		s.remember(k, o, s.clock())
	}
}
