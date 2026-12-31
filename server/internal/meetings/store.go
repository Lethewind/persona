package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// What the manager's settings keep (meetingwire.SettingBookings): one list of records, each with its kind, written
// whole in one write. A meta record (the format's version and the bookings' order), the bookings, the one hold (the
// meeting that holds the assistant now), the waits still to stop and the notices still to tell. A booking's passcode is
// sealed (passcode_enc, which the manager's key rotation re-seals in place).
//
//   - A booking, the hold and a notice carry their provider's joining generation (meetingwire.Binding.Gen) they were
//     made under. The provider keeps its generation itself, in the same write that turns joining off or on or changes
//     its account: whatever carries an older one is revoked (never handed over, joined or told), even when the write
//     that drops it here failed or never ran (a restart between the two).
//   - Every change and every decision sees only what the providers' bindings allow at that moment (scoped: their
//     bindings are read inside the commit, under its lock): a booking, the hold or a notice of another generation or
//     account, of a provider that is off, or of one absent from the build, is out of sight, never decided on, changed
//     or shown, and written back as it was. What a provider that cannot tell yet holds stays in sight, as it is: nothing
//     of it acts or is shown until it can tell (gate, shown). Only a revocation and the bookkeeping of what was let go
//     or told see it all (commitAll, kept).
//
//   - Nothing changes until it is kept: every change is made on a copy, sealed and written whole, and only a write that
//     succeeded becomes the state (commit). A seal or a write that fails changes nothing and the caller is told.
//   - Nothing is decided before the first read succeeded (or found nothing kept): until then every change is refused
//     (meetingwire.ErrNotReady) and the read is tried again.
//   - A record or a field this build does not know is kept as it was, and a list written by a newer format is never
//     written over: it is read, and every change is refused.
//   - The owner's auto-join rules are kept here too (rules.go), one rules record per provider and account, so a rule
//     turned off and the bookings it made go in one write. A rules record is the account's, under any generation: it
//     is in sight while its provider joins meetings for that account (or cannot tell), and dropped by the revocation
//     once another account joins meetings there.

// storeSchema is the format this build writes.
const storeSchema = 2

const (
	kindMeta    = "meta"
	kindBooking = "booking"
	kindHold    = "hold"
	kindStop    = "stop"
	kindNotice  = "notice"
	kindRules   = "rules"
)

// extra is the fields of a kept record this build does not know, written back as they were.
type extra map[string]json.RawMessage

// meta is the list's own record.
type meta struct {
	Kind   string `json:"kind"`
	Schema int    `json:"schema"`
	// Seq is the last booking order given: each booking takes the next, and keeps it (the overlap rule's tie-break).
	Seq uint64 `json:"seq"`

	extra extra
}

// booking is one meeting the owner booked the assistant into ahead, or a whole repeating series of them.
type booking struct {
	Kind     string                           `json:"kind"`
	ID       meetingwire.MeetingBookingID     `json:"id"`
	Provider meetingwire.MeetingProviderID    `json:"provider"`
	Repeat   meetingwire.MeetingBookingRepeat `json:"repeat"`
	Source   meetingwire.MeetingBookingSource `json:"source"`
	// Rule is the auto-join rule that made it (source rule only).
	Rule meetingwire.MeetingRuleKind `json:"rule,omitempty"`
	// Owner is the provider's account that booked: the booking is that account's only.
	Owner   string    `json:"owner"`
	Created time.Time `json:"created"`
	// Seq is the booking's place in the order bookings were made; Gen its provider's joining generation when it was
	// made (meetingwire.Binding.Gen): under another one it is revoked.
	Seq uint64 `json:"seq"`
	Gen uint64 `json:"gen"`
	// Event is a once booking's calendar occurrence ("" for a typed meeting); Series the repeating event a series
	// booking joins (and the one a once booking's occurrence is of).
	Event  meetingwire.MeetingEventID  `json:"event,omitempty"`
	Series meetingwire.MeetingSeriesID `json:"series,omitempty"`
	// Typed is a typed meeting as it was booked (never changed): booking it again finds this booking.
	Typed *typedKey `json:"typed,omitempty"`
	// PasscodeEnc is the passcode sealed.
	PasscodeEnc string `json:"passcode_enc,omitempty"`
	// First is the meeting as booked: what names the booking while no next one is known.
	First instance `json:"first"`
	// Next is the next meeting it joins (no start: none known yet).
	Next instance `json:"next,omitzero"`
	// Done are the occurrences of a series handed over (by event and start); Skipped those the owner skipped (by event:
	// a skipped one stays skipped when it moves; its start when known). A past one goes after doneKeep; a skipped one
	// ahead, or one whose start is not known, never goes.
	Done    []mark `json:"done,omitempty"`
	Skipped []mark `json:"skipped,omitempty"`
	// Told are the notices told for it already, so each is told once.
	Told []string `json:"told,omitempty"`
	// Behind is the meeting that held the assistant while a next meeting's turn came: missing that one behind it is told.
	Behind *behind `json:"behind,omitempty"`
	// SeriesRead is when the series' own occurrences were last read.
	SeriesRead time.Time `json:"series_read,omitzero"`

	passcode     string // opened from PasscodeEnc
	passcodeLost bool   // PasscodeEnc can no longer be opened (its key is gone)
	extra        extra
}

// typedKey is a typed meeting: the provider's reference and its start, as booked.
type typedKey struct {
	Meeting string    `json:"meeting"`
	Start   time.Time `json:"start"`
}

// instance is one meeting of a booking as the calendar last said it (or as typed): every detail of that one meeting,
// so what is shown and told of it is its own, never the next one's.
type instance struct {
	Event     meetingwire.MeetingEventID `json:"event,omitempty"`
	Start     time.Time                  `json:"start,omitzero"`
	End       time.Time                  `json:"end,omitzero"` // zero for a typed meeting
	Meeting   string                     `json:"meeting,omitempty"`
	Display   string                     `json:"display,omitempty"`
	Title     string                     `json:"title,omitempty"`
	Private   bool                       `json:"private,omitempty"`
	Organizer bool                       `json:"organizer,omitempty"`
	// Answer is the owner's answer to it as the calendar last said it (what a rule decides on).
	Answer meetingwire.Answer `json:"answer,omitempty"`
	// Read is when the calendar last said this (zero: a typed meeting, or never read).
	Read time.Time `json:"read,omitzero"`
}

// mark is one occurrence of a series by its event and start.
type mark struct {
	Event meetingwire.MeetingEventID `json:"event"`
	Start time.Time                  `json:"start"`
	// Owner: the owner skipped or cancelled it (kept for the meetings the rules passed, which are passed for other
	// reasons too).
	Owner bool `json:"owner,omitempty"`
}

// behind is a booking's meeting (For) whose turn came while another (Other) held the assistant.
type behind struct {
	For   mark     `json:"for"`
	Other instance `json:"other"`
}

// of says whether it was kept for meeting m.
func (x *behind) of(m instance) bool {
	return x != nil && x.For.Event == m.Event && x.For.Start.Equal(m.Start)
}

func (m instance) known() bool { return !m.Start.IsZero() }

// until is when the meeting ends: its end, or typedLength past the start of a typed one.
func (m instance) until() time.Time {
	if !m.End.IsZero() {
		return m.End
	}
	return m.Start.Add(typedLength)
}

// overlaps reports whether m and o are both known and share some time.
func (m instance) overlaps(o instance) bool {
	return m.known() && o.known() && m.Start.Before(o.until()) && o.Start.Before(m.until())
}

// instanceOf is o as a booking keeps it, read at read.
func instanceOf(o meetingwire.Occurrence, read time.Time) instance {
	return instance{Event: o.Event, Start: o.Start.UTC(), End: o.End.UTC(), Meeting: o.Meeting, Display: o.Display,
		Title: o.Title, Private: o.Private, Organizer: o.IsOrganizer, Answer: o.Answer, Read: read.UTC()}
}

// occurrence is m as the calendar said it when last read (what a rule decides on when no fresher view is read).
func (m instance) occurrence() meetingwire.Occurrence {
	return meetingwire.Occurrence{Event: m.Event, Title: m.Title, Start: m.Start, End: m.End, Meeting: m.Meeting,
		Display: m.Display, IsOrganizer: m.Organizer, Private: m.Private, Answer: m.Answer}
}

func (b *booking) calendar() bool { return b.Event != "" || b.series() }
func (b *booking) byRule() bool   { return b.Source == meetingwire.MeetingBookingSourceRule }
func (b *booking) series() bool   { return b.Repeat == meetingwire.MeetingBookingRepeatSeries }
func (b *booking) acts() bool     { return b.Repeat.Valid() } // a repeat this build does not know is kept, never acted on

func (b *booking) done(o instance) bool {
	return slices.ContainsFunc(b.Done, func(m mark) bool { return m.Event == o.Event && m.Start.Equal(o.Start) })
}

func (b *booking) skipped(id meetingwire.MeetingEventID) bool {
	return slices.ContainsFunc(b.Skipped, func(m mark) bool { return m.Event == id })
}

func (b *booking) told(key string) bool { return slices.Contains(b.Told, key) }

// follow brings the start of m, a meeting the owner said no to, up to date with byEvent, the calendar as last read: a
// mark is dropped long after its start, and a meeting put off has not been yet. Whether it changed.
func (m *mark) follow(byEvent map[meetingwire.MeetingEventID]meetingwire.Occurrence) bool {
	o, ok := byEvent[m.Event]
	if !ok || o.Start.IsZero() || m.Start.Equal(o.Start) {
		return false
	}
	m.Start = o.Start.UTC()
	return true
}

// prune drops the handed-over and skipped occurrences long past, and the notices of those.
func (b *booking) prune(now time.Time) {
	old := func(m mark) bool { return !m.Start.IsZero() && now.Sub(m.Start) > doneKeep } // one whose start is not known stays
	b.Done = slices.DeleteFunc(b.Done, old)
	b.Skipped = slices.DeleteFunc(b.Skipped, old)
	if len(b.Done) > maxDone {
		b.Done = b.Done[len(b.Done)-maxDone:] // handed over: the oldest are past
	}
	if len(b.Told) > maxTold {
		b.Told = b.Told[len(b.Told)-maxTold:]
	}
}

// hold is the one meeting that holds the assistant: handed to a provider's join, by a booking or by the owner's join
// now, until the provider says the join holds nothing any more (it ended, failed or was stopped).
type hold struct {
	Kind string `json:"kind"`
	// Key names what was handed over (the booking and its occurrence); Booking is "" for the owner's join now.
	Key      string                        `json:"key"`
	Booking  meetingwire.MeetingBookingID  `json:"booking,omitempty"`
	Seq      uint64                        `json:"seq,omitempty"`
	Provider meetingwire.MeetingProviderID `json:"provider"`
	Account  string                        `json:"account"`
	// Gen is the provider's joining generation the join was asked under: under another one the hold is let go.
	Gen uint64 `json:"gen,omitempty"`
	// ByRule: an auto-join rule's booking was handed over (what the owner asked for is joined over it).
	ByRule bool     `json:"by_rule,omitempty"`
	Inst   instance `json:"instance"`
	// Join is the join's id, chosen before the provider was asked: asking again finds the same join.
	Join meetingwire.MeetingJoinID `json:"join"`
	// State is pending (asked, the answer not kept yet), waiting or joined.
	State  string    `json:"state"`
	GiveUp time.Time `json:"give_up,omitzero"`
	Since  time.Time `json:"since"`
	// Tries and RetryAt pace asking again a pending one the provider could not answer.
	Tries   int       `json:"tries,omitempty"`
	RetryAt time.Time `json:"retry_at,omitzero"`

	extra extra
}

// What a hold's State says.
const (
	holdPending = "pending"
	holdWaiting = "waiting"
	holdJoined  = "joined"
	// holdStopping: the wait was stopped (its meeting changed) and has not let go yet; nothing else is handed over.
	holdStopping = "stopping"
)

// stop is a join to stop (the hold let it go: its booking was cancelled, skipped or revoked, its meeting ended or
// changed): kept until the provider says it holds nothing waiting any more, so a restart stops it too. GiveUp is when
// its wait gives up by itself: a provider that still cannot tell long after that is not asked any more.
type stop struct {
	Kind     string                        `json:"kind"`
	Provider meetingwire.MeetingProviderID `json:"provider"`
	Account  string                        `json:"account"`
	Join     meetingwire.MeetingJoinID     `json:"join"`
	Since    time.Time                     `json:"since"`
	GiveUp   time.Time                     `json:"give_up,omitzero"`
	Tries    int                           `json:"tries,omitempty"`
	RetryAt  time.Time                     `json:"retry_at,omitzero"`

	extra extra
}

// notice is one thing to tell the owner, kept until told (each once: Key).
type notice struct {
	Kind     string                        `json:"kind"`
	Key      string                        `json:"key"`
	Provider meetingwire.MeetingProviderID `json:"provider"`
	Account  string                        `json:"account"`
	Gen      uint64                        `json:"gen,omitempty"` // its booking's: under another one it is never told
	Text     string                        `json:"text"`
	Since    time.Time                     `json:"since"`
	Tries    int                           `json:"tries,omitempty"`
	RetryAt  time.Time                     `json:"retry_at,omitzero"`

	extra extra
}

// state is everything kept, as it is now (s.st) or as a change makes it (a copy, until committed).
type state struct {
	meta     meta
	bookings map[meetingwire.MeetingBookingID]*booking
	holder   *hold
	stops    []*stop
	outbox   []*notice
	rules    []*ruleSet
	unknown  []json.RawMessage // records of a kind this build does not know
	// hidden is what a scoped state keeps out of sight (scoped): written back as it was (whole); binds are the
	// bindings it was scoped by.
	hidden *state
	binds  map[meetingwire.MeetingProviderID]bound
}

func newState() *state {
	return &state{meta: meta{Kind: kindMeta, Schema: storeSchema}, bookings: map[meetingwire.MeetingBookingID]*booking{}}
}

// clone is a deep copy: a change edits it freely.
func (st *state) clone() *state {
	out := &state{meta: st.meta, bookings: make(map[meetingwire.MeetingBookingID]*booking, len(st.bookings)),
		unknown: slices.Clone(st.unknown)}
	out.meta.extra = maps.Clone(st.meta.extra)
	for id, b := range st.bookings {
		c := *b
		if b.Typed != nil {
			t := *b.Typed
			c.Typed = &t
		}
		if b.Behind != nil {
			x := *b.Behind
			c.Behind = &x
		}
		c.Done, c.Skipped, c.Told, c.extra = slices.Clone(b.Done), slices.Clone(b.Skipped), slices.Clone(b.Told), maps.Clone(b.extra)
		out.bookings[id] = &c
	}
	if st.holder != nil {
		h := *st.holder
		h.extra = maps.Clone(st.holder.extra)
		out.holder = &h
	}
	for _, x := range st.stops {
		c := *x
		c.extra = maps.Clone(x.extra)
		out.stops = append(out.stops, &c)
	}
	for _, n := range st.outbox {
		c := *n
		c.extra = maps.Clone(n.extra)
		out.outbox = append(out.outbox, &c)
	}
	for _, rs := range st.rules {
		out.rules = append(out.rules, rs.clone())
	}
	return out
}

// covers reports whether provider's binding (bs, read now) covers what was made for account under generation gen: the
// provider is in the build and joins meetings for that very account, under that generation. Only what it covers is
// decided on, acted on or shown; anything else waits for its revocation (off, another account or generation), for its
// provider to tell (unknown), or for its provider to be in the build again (absent), as it is.
func covers(bs map[meetingwire.MeetingProviderID]bound, provider meetingwire.MeetingProviderID, account string, gen uint64) bool {
	bd, ok := bs[provider]
	return ok && bd.b.State == meetingwire.BindingReady && bd.b.Account != "" && bd.b.Account == account && bd.b.Gen == gen
}

// inSight reports whether what was made for account under generation gen at provider is in sight of the changes and
// decisions made with bindings bs: its provider is in the build, and its binding covers it or cannot tell yet (it is
// not taken for revoked: it pauses, and gate lets nothing of it act).
func inSight(bs map[meetingwire.MeetingProviderID]bound, provider meetingwire.MeetingProviderID, account string, gen uint64) bool {
	bd, ok := bs[provider]
	return ok && (bd.b.State == meetingwire.BindingUnknown || covers(bs, provider, account, gen))
}

// scoped is st as the bindings bs allow it: its bookings, hold and notices in sight (inSight); the rest (revoked, or of
// a provider absent from the build) is kept out of sight in hidden, so no change made on it and no decision made from
// it ever sees, changes or acts on any of that.
func (st *state) scoped(bs map[meetingwire.MeetingProviderID]bound) *state {
	out := &state{meta: st.meta, bookings: map[meetingwire.MeetingBookingID]*booking{}, stops: st.stops, unknown: st.unknown,
		hidden: &state{bookings: map[meetingwire.MeetingBookingID]*booking{}}, binds: bs}
	for id, b := range st.bookings {
		if inSight(bs, b.Provider, b.Owner, b.Gen) {
			out.bookings[id] = b
		} else {
			out.hidden.bookings[id] = b
		}
	}
	if h := st.holder; h != nil && inSight(bs, h.Provider, h.Account, h.Gen) {
		out.holder = h
	} else if h != nil {
		out.hidden.holder = h
	}
	for _, n := range st.outbox {
		if inSight(bs, n.Provider, n.Account, n.Gen) {
			out.outbox = append(out.outbox, n)
		} else {
			out.hidden.outbox = append(out.hidden.outbox, n)
		}
	}
	for _, rs := range st.rules {
		if rulesInSight(bs, rs.Provider, rs.Owner) {
			out.rules = append(out.rules, rs)
		} else {
			out.hidden.rules = append(out.hidden.rules, rs)
		}
	}
	return out
}

// shown reports whether booking b of scoped state st is shown to the owner, overlapped or ranked: its provider's
// binding covers it (one that cannot tell yet shows nothing of it meanwhile).
func (st *state) shown(b *booking) bool {
	return b.acts() && covers(st.binds, b.Provider, b.Owner, b.Gen)
}

// whole is scoped st with what it kept out of sight back as it was. errStale when a change took the hold while a hold
// out of sight is kept (the assistant is in one meeting at a time: that one is let go first, by its revocation).
func (st *state) whole() (*state, error) {
	x := st.hidden
	if x == nil {
		return st, nil
	}
	out := &state{meta: st.meta, bookings: maps.Clone(st.bookings), holder: st.holder, stops: st.stops,
		outbox: append(slices.Clone(st.outbox), x.outbox...), rules: append(slices.Clone(st.rules), x.rules...), unknown: st.unknown}
	maps.Copy(out.bookings, x.bookings)
	if x.holder != nil {
		if st.holder != nil {
			return nil, errStale
		}
		out.holder = x.holder
	}
	return out, nil
}

// refused is why what is made for account under generation gen at provider is not covered by the bindings scoped
// state st was made with (nil: it is): meetingwire.ErrOff, or ErrNotReady (the provider cannot tell, or moved on since:
// asked again, it is made for the binding as it is then).
func (st *state) refused(provider meetingwire.MeetingProviderID, account string, gen uint64) error {
	if covers(st.binds, provider, account, gen) {
		return nil
	}
	if bd, ok := st.binds[provider]; ok && bd.b.State == meetingwire.BindingOff {
		return meetingwire.ErrOff
	}
	return meetingwire.ErrNotReady
}

// free reports whether nothing holds the assistant, in sight or not.
func (st *state) free() bool {
	return st.holder == nil && (st.hidden == nil || st.hidden.holder == nil)
}

// count is how many bookings the owner (or the chat) made are kept, in sight or not: the rules' own are bounded apart
// (maxRuleBookings), so they never take the owner's room.
func (st *state) count() int {
	n := 0
	for _, all := range []*state{st, st.hidden} {
		if all == nil {
			continue
		}
		for _, b := range all.bookings {
			if !b.byRule() {
				n++
			}
		}
	}
	return n
}

// addStop keeps a join to stop (once), whose wait gives up by itself at giveUp (zero: not known).
func (st *state) addStop(provider meetingwire.MeetingProviderID, account string, join meetingwire.MeetingJoinID, giveUp, now time.Time) {
	if join == "" || slices.ContainsFunc(st.stops, func(x *stop) bool { return x.Provider == provider && x.Join == join }) {
		return
	}
	st.stops = append(st.stops, &stop{Kind: kindStop, Provider: provider, Account: account, Join: join, Since: now, GiveUp: giveUp})
}

// letGo lets the hold go, keeping a stop for its join in the same change: whatever the provider may still hold of it
// (a wait it took, an answer that was lost) is asked to stop, and checked, until the provider says it let go, across a
// restart (stopNow). Every release of the hold goes through it; a meeting the assistant is in goes on (a provider never
// ends one when asked to stop). It answers the hold let go (nil when there was none).
func (st *state) letGo(now time.Time) *hold {
	h := st.holder
	if h == nil {
		return nil
	}
	st.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now)
	st.holder = nil
	return h
}

// givesUp is when h's wait gives up by itself: the provider's give-up, or its meeting's end, whichever is later.
func (h *hold) givesUp() time.Time {
	return later(h.GiveUp, h.Inst.until())
}

// span is h's meeting with the provider's give-up as its end when it has none of its own (a typed meeting).
func (h *hold) span() instance {
	span := h.Inst
	if span.End.IsZero() && !h.GiveUp.IsZero() {
		span.End = h.GiveUp
	}
	return span
}

// tell keeps a notice of booking b (once by key), for its provider's account and generation.
func (st *state) tell(b *booking, key, text string, now time.Time) {
	if slices.ContainsFunc(st.outbox, func(n *notice) bool { return n.Key == key }) {
		return
	}
	st.outbox = append(st.outbox, &notice{Kind: kindNotice, Key: key, Provider: b.Provider, Account: b.Owner, Gen: b.Gen, Text: text, Since: now})
}

// ---- reading and writing ----

// errUnchanged makes a commit's change write nothing.
var errUnchanged = errors.New("unchanged")

// errNewerFormat: the kept list was written by a newer format: it is never written over.
var errNewerFormat = errors.New("the bookings were kept by a newer version: changes are refused until it runs again")

// ready reads the kept bookings, once that succeeds: until then every change is refused (meetingwire.ErrNotReady) and
// the read is tried again no sooner than loadRetry. Callers wait for a read under way.
func (s *Service) ready(ctx context.Context) error {
	s.loadMu.Lock()
	defer s.loadMu.Unlock()
	if s.loaded {
		return nil
	}
	now := s.clock()
	if now.Before(s.loadRetry) {
		return fmt.Errorf("%w: %v", meetingwire.ErrNotReady, s.loadErr)
	}
	var raw json.RawMessage
	readCtx, cancel := context.WithTimeout(ctx, saveTimeout)
	found, err := s.host.Setting(readCtx, bookingsKey, &raw)
	cancel()
	st := newState()
	if err == nil && found && len(raw) > 0 && string(raw) != "null" {
		st, err = s.decode(raw)
	}
	if err != nil {
		s.loadErr, s.loadRetry = err, s.clock().Add(loadBackoff)
		s.logf("reading the bookings: %v", err)
		return fmt.Errorf("%w: %v", meetingwire.ErrNotReady, err)
	}
	s.mu.Lock()
	s.st = st
	s.mu.Unlock()
	s.loaded, s.loadErr = true, nil
	return nil
}

// decode reads the kept list.
func (s *Service) decode(raw json.RawMessage) (*state, error) {
	var records []json.RawMessage
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("the kept bookings are not a list: %w", err)
	}
	st := newState()
	for _, rec := range records {
		var head struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(rec, &head); err != nil {
			return nil, fmt.Errorf("a kept booking record is not an object: %w", err)
		}
		switch head.Kind {
		case kindMeta:
			m := meta{}
			x, err := decodeRecord(rec, &m)
			if err != nil {
				return nil, err
			}
			m.extra = x
			st.meta = m
		case kindBooking, "": // a record without a kind: a booking of the first format
			b := &booking{}
			x, err := decodeRecord(rec, b)
			if err != nil {
				return nil, err
			}
			b.Kind, b.extra = kindBooking, x
			if b.ID == "" || b.Provider == "" {
				st.unknown = append(st.unknown, rec) // not one this build can act on: kept as it is
				continue
			}
			if b.PasscodeEnc != "" {
				if pw, err := s.host.OpenSecret(b.PasscodeEnc); err != nil {
					// Kept sealed as it is: the booking says it, and is never joined without it.
					s.logf("booking %s's passcode can no longer be read: %v", b.ID, err)
					b.passcodeLost = true
				} else {
					b.passcode = pw
				}
			}
			st.bookings[b.ID] = b
		case kindHold:
			h := &hold{}
			x, err := decodeRecord(rec, h)
			if err != nil {
				return nil, err
			}
			h.extra = x
			if st.holder != nil {
				// Only one is ever written; a second is a wait to stop rather than lost.
				st.stops = append(st.stops, &stop{Kind: kindStop, Provider: h.Provider, Account: h.Account, Join: h.Join, Since: h.Since,
					GiveUp: h.givesUp()})
				continue
			}
			st.holder = h
		case kindStop:
			x := &stop{}
			e, err := decodeRecord(rec, x)
			if err != nil {
				return nil, err
			}
			x.extra = e
			st.stops = append(st.stops, x)
		case kindNotice:
			n := &notice{}
			e, err := decodeRecord(rec, n)
			if err != nil {
				return nil, err
			}
			n.extra = e
			st.outbox = append(st.outbox, n)
		case kindRules:
			rs := &ruleSet{}
			e, err := decodeRecord(rec, rs)
			if err != nil {
				return nil, err
			}
			rs.extra = e
			if rs.Provider == "" || rs.Owner == "" || st.ruleSet(rs.Provider, rs.Owner) != nil {
				st.unknown = append(st.unknown, rec) // not one this build can act on: kept as it is
				continue
			}
			st.rules = append(st.rules, rs)
		default:
			st.unknown = append(st.unknown, rec)
		}
	}
	if st.meta.Schema == 0 {
		st.meta.Schema = storeSchema
	}
	var unnumbered []*booking
	for _, b := range st.bookings {
		st.meta.Seq = max(st.meta.Seq, b.Seq)
		if b.Seq == 0 {
			unnumbered = append(unnumbered, b)
		}
	}
	// Bookings of the first format have no place in the order: they take the next ones, in the order they were made
	// (the same on every read, and kept with the next write).
	slices.SortFunc(unnumbered, func(a, b *booking) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	for _, b := range unnumbered {
		st.meta.Seq++
		b.Seq = st.meta.Seq
		if h := st.holder; h != nil && h.Booking == b.ID && h.Seq == 0 {
			h.Seq = b.Seq
		}
	}
	return st, nil
}

// encode is st as kept, passcodes sealed: any seal that fails fails it whole (nothing is written without a booking).
func (s *Service) encode(st *state) (json.RawMessage, error) {
	records := make([]json.RawMessage, 0, 1+len(st.bookings)+len(st.stops)+len(st.outbox)+len(st.rules)+len(st.unknown)+1)
	m := st.meta
	m.Kind, m.Schema = kindMeta, max(m.Schema, storeSchema)
	rec, err := encodeRecord(m, m.extra)
	if err != nil {
		return nil, err
	}
	records = append(records, rec)
	bookings := slices.Collect(maps.Values(st.bookings))
	slices.SortFunc(bookings, func(a, b *booking) int {
		if a.Seq != b.Seq {
			if a.Seq < b.Seq {
				return -1
			}
			return 1
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	for _, b := range bookings {
		k := *b
		k.Kind = kindBooking
		if b.passcode != "" {
			sealed, err := s.host.SealSecret(b.passcode)
			if err != nil {
				return nil, fmt.Errorf("sealing booking %s's passcode: %w", b.ID, err)
			}
			k.PasscodeEnc = sealed
		} else if !b.passcodeLost {
			k.PasscodeEnc = ""
		}
		rec, err := encodeRecord(k, b.extra)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	if h := st.holder; h != nil {
		k := *h
		k.Kind = kindHold
		rec, err := encodeRecord(k, h.extra)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	for _, x := range st.stops {
		k := *x
		k.Kind = kindStop
		rec, err := encodeRecord(k, x.extra)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	for _, n := range st.outbox {
		k := *n
		k.Kind = kindNotice
		rec, err := encodeRecord(k, n.extra)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	for _, rs := range st.rules {
		k := *rs
		k.Kind = kindRules
		rec, err := encodeRecord(k, rs.extra)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	records = append(records, st.unknown...)
	return json.Marshal(records)
}

// commit makes change on a copy of the state as the providers' bindings cover it at that moment (scoped: read under
// the commit's lock, never a snapshot taken before), keeps it with what that kept out of sight as it was, and only then
// makes it the state. change answering errUnchanged writes nothing (and commit answers nil); any other error, a seal or
// a write that fails, changes nothing and is answered. Commits run one at a time, each on the state the last left.
func (s *Service) commit(ctx context.Context, change func(next *state) error) error {
	return s.write(ctx, true, change)
}

// commitAll is commit on the whole state, out of sight included: only a revocation, and the hold let go and the
// notices told, are kept this way (TestOnlyARevocationSeesWhatIsRevoked).
func (s *Service) commitAll(ctx context.Context, change func(next *state) error) error {
	return s.write(ctx, false, change)
}

func (s *Service) write(ctx context.Context, scoped bool, change func(next *state) error) error {
	if err := s.ready(ctx); err != nil {
		return err
	}
	s.commitMu.Lock()
	defer s.commitMu.Unlock()
	var bs map[meetingwire.MeetingProviderID]bound
	if scoped {
		bs = s.bindings()
	}
	s.mu.Lock()
	next := s.st.clone()
	s.mu.Unlock()
	if next.meta.Schema > storeSchema {
		return fmt.Errorf("%w: %w", meetingwire.ErrNotReady, errNewerFormat)
	}
	if scoped {
		next = next.scoped(bs)
	}
	if err := change(next); err != nil {
		if errors.Is(err, errUnchanged) {
			return nil
		}
		return err
	}
	next, err := next.whole()
	if err != nil {
		return err
	}
	raw, err := s.encode(next)
	if err != nil {
		s.logf("keeping the bookings: %v", err)
		return fmt.Errorf("%w: %v", meetingwire.ErrNotReady, err)
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if err := s.host.PutSetting(writeCtx, bookingsKey, raw); err != nil {
		s.logf("keeping the bookings: %v", err)
		return fmt.Errorf("%w: %v", meetingwire.ErrNotReady, err)
	}
	s.mu.Lock()
	s.st = next
	s.mu.Unlock()
	return nil
}

// snapshot is a copy of the state as the providers' bindings, read now, cover it (scoped; nil before the first read):
// what every decision and every view is made from.
func (s *Service) snapshot() *state {
	st, _ := s.snapshotWith()
	return st
}

// snapshotWith is snapshot with the bindings it was scoped by.
func (s *Service) snapshotWith() (*state, map[meetingwire.MeetingProviderID]bound) {
	bs := s.bindings()
	st := s.kept()
	if st == nil {
		return nil, bs
	}
	return st.scoped(bs), bs
}

// kept is a copy of the whole state as kept, out of sight included (nil before the first read): only for a revocation,
// the hold to let go and the notices to tell (TestOnlyARevocationSeesWhatIsRevoked), and the tests.
func (s *Service) kept() *state {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st == nil {
		return nil
	}
	return s.st.clone()
}

// ---- records that keep what they do not know ----

var knownKeys sync.Map // reflect.Type -> map[string]bool

// jsonKeys are the JSON keys of v's struct type.
func jsonKeys(v any) map[string]bool {
	t := reflect.TypeOf(v)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if k, ok := knownKeys.Load(t); ok {
		return k.(map[string]bool)
	}
	keys := map[string]bool{}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		keys[name] = true
	}
	knownKeys.Store(t, keys)
	return keys
}

// decodeRecord reads data into v and answers the fields v does not know.
func decodeRecord(data []byte, v any) (extra, error) {
	if err := json.Unmarshal(data, v); err != nil {
		return nil, fmt.Errorf("reading a kept booking record: %w", err)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	for k := range jsonKeys(v) {
		delete(all, k)
	}
	if len(all) == 0 {
		return nil, nil
	}
	return all, nil
}

// encodeRecord writes v with the fields it does not know (x) as they were read.
func encodeRecord(v any, x extra) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil || len(x) == 0 {
		return raw, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	for k, val := range x {
		if _, ok := all[k]; !ok {
			all[k] = val
		}
	}
	return json.Marshal(all)
}
