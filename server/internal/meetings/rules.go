package meetings

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// The owner's auto-join rules (docs/protocol/protocol.md "Auto-join rules"): with a rule on, the assistant joins the
// meetings it matches as well as the ones the owner picked. No rule is on until the owner turns one on.
//
//   - A rule set is the owner's at one provider, for one account (a rules record in the bookings' list, store.go): the
//     meetings the owner organizes, those whose title contains a keyword, and those the owner accepted, with the
//     exclusions every rule keeps (title keywords, private events, meetings not answered; a declined one never).
//   - The sweep reads the calendar every refresh while a rule is on, and books each meeting a rule matches that has not
//     started and starts within ruleHorizon, as a once booking of source rule that names the rule: the booking list
//     shows it, and the owner skips it or turns the rule off there. One that a booking covers already (the owner's or
//     the chat's: its meeting, its series or its number at that time), one the rules passed (the owner skipped or
//     cancelled it, or the assistant was handed it already) and one beyond the rules' room (maxRuleBookings) is not
//     booked. A rule booking whose meeting no rule matches any more goes, quietly, unless it was handed over; its meeting
//     is matched again whenever it is read by its id (right before the hand-over, and while its wait goes on, moved or
//     not), and that read replaces it in the view the rules decide on (remember), so a dropped one is not booked again.
//   - What the owner booked beats what a rule booked (handOvers, ownerOver): a rule's meeting that overlaps one the owner
//     asked for is skipped, and the owner is told in the provider's chat; a rule's wait, or its hand-over the provider
//     has not answered yet (holdState), gives way to the owner's meeting.
//     Between two rule bookings the store's own order holds.
//   - A rule booking is a booking like any other: for its account under its generation, so turning joining off, another
//     account or an unpairing revokes it with the rest. The rules themselves are the account's: kept while joining is
//     off, and dropped by the revocation once another account joins meetings at that provider.
//
// The logs never carry a keyword or a title.

const (
	ruleHorizon     = 7 * 24 * time.Hour // a rule books the meetings it matches that start within this
	ruleViewAge     = 2 * refresh        // a rule decides only on a calendar view read this recently
	maxRuleBookings = 50                 // the most bookings the rules of one account keep at once (the earliest)
	maxKeywords     = 20                 // the most keywords one list keeps
	maxKeywordLen   = 40                 // the longest keyword, in characters
	maxPassed       = 200                // the most meetings one account's rules remember as passed
	maxPassedSeries = 100                // the most series one account's rules remember as cancelled
)

// ruleSet is the owner's auto-join rules at one provider, for one account.
type ruleSet struct {
	Kind     string                        `json:"kind"`
	Provider meetingwire.MeetingProviderID `json:"provider"`
	Owner    string                        `json:"owner"`
	// Rules are the rules as the owner set them, each kind once (one of a kind this build does not know is kept).
	Rules []keptRule `json:"rules,omitempty"`
	// ExcludeKeywords, IncludePrivate and IncludeUnanswered hold for every rule.
	ExcludeKeywords   []string `json:"exclude_keywords,omitempty"`
	IncludePrivate    bool     `json:"include_private,omitempty"`
	IncludeUnanswered bool     `json:"include_unanswered,omitempty"`
	// Passed are the meetings no rule books (again): the owner skipped or cancelled them, or the assistant was handed
	// them. One past goes after doneKeep.
	Passed []mark `json:"passed,omitempty"`
	// PassedSeries are the repeating events whose series booking the owner cancelled: no rule books their meetings.
	PassedSeries []meetingwire.MeetingSeriesID `json:"passed_series,omitempty"`
	Updated      time.Time                     `json:"updated,omitzero"`

	extra extra
}

// keptRule is one rule as kept.
type keptRule struct {
	Kind     meetingwire.MeetingRuleKind `json:"kind"`
	On       bool                        `json:"on,omitempty"`
	Keywords []string                    `json:"keywords,omitempty"`
}

func (rs *ruleSet) clone() *ruleSet {
	c := *rs
	c.Rules = make([]keptRule, len(rs.Rules))
	for i, r := range rs.Rules {
		r.Keywords = slices.Clone(r.Keywords)
		c.Rules[i] = r
	}
	c.ExcludeKeywords, c.Passed, c.PassedSeries = slices.Clone(rs.ExcludeKeywords), slices.Clone(rs.Passed), slices.Clone(rs.PassedSeries)
	c.extra = maps.Clone(rs.extra)
	return &c
}

// rule is the kept rule of kind (nil: never set).
func (rs *ruleSet) rule(kind meetingwire.MeetingRuleKind) *keptRule {
	if rs == nil {
		return nil
	}
	for i := range rs.Rules {
		if rs.Rules[i].Kind == kind {
			return &rs.Rules[i]
		}
	}
	return nil
}

// on reports whether the rule of kind joins meetings: turned on (a title rule with a keyword).
func (rs *ruleSet) on(kind meetingwire.MeetingRuleKind) bool {
	r := rs.rule(kind)
	return r != nil && kind.Valid() && r.On && (kind != meetingwire.MeetingRuleKindTitle || len(r.Keywords) > 0)
}

// active reports whether some rule of rs joins meetings.
func (rs *ruleSet) active() bool {
	return slices.ContainsFunc(meetingwire.MeetingRuleKinds, rs.on)
}

// match is the rule that joins occurrence o, the first in the kinds' order; false when none does: o is declined, has
// no meeting the provider can join, or an exclusion leaves it out.
func (rs *ruleSet) match(o meetingwire.Occurrence) (meetingwire.MeetingRuleKind, bool) {
	if o.Declined || strings.TrimSpace(o.Meeting) == "" || titleHas(o.Title, rs.ExcludeKeywords) || (o.Private && !rs.IncludePrivate) {
		return "", false
	}
	accepted := o.Answer == meetingwire.AnswerAccepted
	if !accepted && !o.IsOrganizer && o.Answer != meetingwire.AnswerTentative && !rs.IncludeUnanswered {
		return "", false // not answered (or the provider cannot say)
	}
	for _, k := range meetingwire.MeetingRuleKinds {
		if !rs.on(k) {
			continue
		}
		switch k {
		case meetingwire.MeetingRuleKindOrganizer:
			if o.IsOrganizer {
				return k, true
			}
		case meetingwire.MeetingRuleKindTitle:
			if titleHas(o.Title, rs.rule(k).Keywords) {
				return k, true
			}
		case meetingwire.MeetingRuleKindAccepted:
			if accepted || o.IsOrganizer {
				return k, true
			}
		}
	}
	return "", false
}

// titleHas reports whether title contains one of keywords, whatever their case and however its spaces run (keywords
// are kept one-spaced).
func titleHas(title string, keywords []string) bool {
	t := strings.ToLower(oneSpaced(title))
	return slices.ContainsFunc(keywords, func(k string) bool {
		k = strings.ToLower(strings.TrimSpace(k))
		return k != "" && strings.Contains(t, k)
	})
}

// passed reports whether the rules passed o: no rule books it.
func (rs *ruleSet) passed(o meetingwire.Occurrence) bool {
	return slices.ContainsFunc(rs.Passed, func(m mark) bool { return m.Event == o.Event }) ||
		(o.Series != "" && slices.Contains(rs.PassedSeries, o.Series))
}

// pass keeps m as passed: no rule books that meeting (again). What the owner said no to is kept as that, whatever it was
// passed for before.
func (rs *ruleSet) pass(m mark, now time.Time) {
	if m.Event == "" {
		return
	}
	if i := slices.IndexFunc(rs.Passed, func(x mark) bool { return x.Event == m.Event }); i >= 0 {
		if m.Owner && !rs.Passed[i].Owner {
			rs.Passed[i] = m
		}
		return
	}
	if len(rs.Passed) >= maxPassed { // else applyRules does, once it knows which were put off
		rs.prune(now)
	}
	rs.Passed = append(rs.Passed, m)
	if len(rs.Passed) > maxPassed {
		rs.Passed = rs.Passed[len(rs.Passed)-maxPassed:]
	}
}

// passSeries keeps series as passed: no rule books its meetings.
func (rs *ruleSet) passSeries(series meetingwire.MeetingSeriesID) {
	if series == "" || slices.Contains(rs.PassedSeries, series) {
		return
	}
	rs.PassedSeries = append(rs.PassedSeries, series)
	if len(rs.PassedSeries) > maxPassedSeries {
		rs.PassedSeries = rs.PassedSeries[len(rs.PassedSeries)-maxPassedSeries:]
	}
}

// prune drops the passed meetings long past; whether any went.
func (rs *ruleSet) prune(now time.Time) bool {
	n := len(rs.Passed)
	rs.Passed = slices.DeleteFunc(rs.Passed, func(m mark) bool { return !m.Start.IsZero() && now.Sub(m.Start) > doneKeep })
	return len(rs.Passed) != n
}

// rulesInSight reports whether the rules of account at provider are in sight of the changes and decisions made with
// bindings bs: the provider joins meetings for that account now, or cannot tell yet.
func rulesInSight(bs map[meetingwire.MeetingProviderID]bound, provider meetingwire.MeetingProviderID, account string) bool {
	bd, ok := bs[provider]
	return ok && (bd.b.State == meetingwire.BindingUnknown || (bd.b.State == meetingwire.BindingReady && bd.b.Account == account))
}

// rulesRevoked reports whether provider's binding (bd; present false: absent from the build) drops the rules of
// account: another account joins meetings there now.
func rulesRevoked(bd bound, present bool, account string) bool {
	return present && bd.b.State == meetingwire.BindingReady && bd.b.Account != "" && bd.b.Account != account
}

// ruleSet is the rules of account at provider in st (nil: none).
func (st *state) ruleSet(provider meetingwire.MeetingProviderID, account string) *ruleSet {
	for _, rs := range st.rules {
		if rs.Provider == provider && rs.Owner == account {
			return rs
		}
	}
	return nil
}

// rulesFor is the rules of account at provider in st, made (all off) when there are none.
func (st *state) rulesFor(provider meetingwire.MeetingProviderID, account string) *ruleSet {
	if rs := st.ruleSet(provider, account); rs != nil {
		return rs
	}
	rs := &ruleSet{Kind: kindRules, Provider: provider, Owner: account}
	st.rules = append(st.rules, rs)
	return rs
}

// passFor keeps meeting m of account at provider as passed by the rules, when the account has rules.
func (st *state) passFor(provider meetingwire.MeetingProviderID, account string, m mark, now time.Time) {
	if rs := st.ruleSet(provider, account); rs != nil {
		rs.pass(m, now)
	}
}

// covered reports whether a booking of account at provider in st already decides occurrence o: one of it, one of its
// series (which joins, skipped or handed over), one of its number at that time, or the hold at it.
func covered(st *state, provider meetingwire.MeetingProviderID, account string, o meetingwire.Occurrence) bool {
	m := instanceOf(o, time.Time{})
	for _, b := range st.bookings {
		if b.Provider != provider || b.Owner != account || !b.acts() {
			continue
		}
		switch {
		case b.Event != "" && b.Event == o.Event,
			b.series() && o.Series != "" && b.Series == o.Series,
			b.Typed != nil && b.Typed.Meeting == o.Meeting && instance{Start: b.Typed.Start, Meeting: b.Typed.Meeting}.overlaps(m):
			return true
		}
	}
	h := st.holder
	return h != nil && h.Provider == provider && h.Account == account &&
		((h.Inst.Event != "" && h.Inst.Event == o.Event) || (h.Inst.Event == "" && h.Inst.Meeting == o.Meeting && h.span().overlaps(m)))
}

// ruleMatch is the rule of account at provider in st that joins occurrence o as the calendar says it now; false when
// none does (or the account has no rules).
func ruleMatch(st *state, provider meetingwire.MeetingProviderID, account string, o meetingwire.Occurrence) (meetingwire.MeetingRuleKind, bool) {
	rs := st.ruleSet(provider, account)
	if rs == nil {
		return "", false
	}
	return rs.match(o)
}

// ruleMatches reports whether a rule of account at provider in st joins occurrence o as the calendar says it now.
func ruleMatches(st *state, provider meetingwire.MeetingProviderID, account string, o meetingwire.Occurrence) bool {
	_, ok := ruleMatch(st, provider, account, o)
	return ok
}

// dropUnmatched drops the rule bookings of account at provider in next that no rule joins any more, judged on their
// meeting as last read (the one a wait was handed, while it has not begun): a booking still matched by another enabled
// rule stays with its Rule updated, while a wait whose booking is dropped is stopped (a meeting the assistant is in
// goes on). It answers how many went.
func dropUnmatched(next *state, provider meetingwire.MeetingProviderID, account string, now time.Time) int {
	dropped := 0
	rs := next.ruleSet(provider, account)
	h := next.holder
	for id, b := range next.bookings {
		if b.Provider != provider || b.Owner != account || !b.byRule() || b.series() {
			continue
		}
		m := b.Next
		held := h != nil && h.Booking == id
		if !m.known() {
			if held && (h.State == holdWaiting || h.State == holdPending) {
				m = h.Inst
			} else if rs.on(b.Rule) {
				continue // handed over and in its meeting, or nothing to judge on
			} else {
				delete(next.bookings, id)
				if held && h.State != holdJoined {
					next.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now)
				}
				dropped++
				continue
			}
		}
		if k, ok := ruleMatch(next, provider, account, m.occurrence()); ok {
			b.Rule = k
			continue
		}
		delete(next.bookings, id)
		if held && h.State != holdJoined {
			next.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now)
		}
		dropped++
	}
	return dropped
}

// applyRules brings the rule bookings of account at provider (under generation gen) in next up to date with view, the
// calendar as read at read: every meeting a rule on matches that has not started and starts within ruleHorizon is
// booked, unless a booking covers it, the rules passed it or their room is full; a rule booking whose meeting is gone
// from the view, or that no rule matches any more while it is ahead, goes, quietly, unless it was handed over. It
// answers how many were booked and dropped, and whether anything changed.
func (s *Service) applyRules(next *state, provider meetingwire.MeetingProviderID, account string, gen uint64,
	view []meetingwire.Occurrence, read, now time.Time) (booked, dropped int, changed bool) {
	rs := next.ruleSet(provider, account)
	if rs == nil {
		return 0, 0, false
	}
	byEvent := map[meetingwire.MeetingEventID]meetingwire.Occurrence{}
	matched := map[meetingwire.MeetingEventID]meetingwire.MeetingRuleKind{}
	var ahead []meetingwire.Occurrence
	for _, o := range view {
		byEvent[o.Event] = o
		k, ok := rs.match(o)
		if !ok {
			continue
		}
		matched[o.Event] = k
		if o.Start.After(now) && !o.Start.After(now.Add(ruleHorizon)) {
			ahead = append(ahead, o)
		}
	}
	for i := range rs.Passed {
		if m := &rs.Passed[i]; m.Owner && m.follow(byEvent) {
			changed = true
		}
	}
	changed = rs.prune(now) || changed
	kept := 0
	for id, b := range next.bookings {
		if b.Provider != provider || b.Owner != account || !b.byRule() {
			continue
		}
		if b.series() || b.Event == "" {
			kept++
			continue
		}
		if !b.Next.known() {
			// Handed over: it ends with its join, unless its wait has not begun and no rule joins the meeting as the
			// calendar says it now (an exclusion or a keyword changed meanwhile): then the wait is stopped.
			_, inView := byEvent[b.Event]
			_, ok := matched[b.Event]
			if h := next.holder; inView && !ok && h != nil && h.Booking == id && (h.State == holdWaiting || h.State == holdPending) {
				delete(next.bookings, id)
				next.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now)
				dropped++
				continue
			}
			kept++
			continue
		}
		_, inView := byEvent[b.Event]
		k, ok := matched[b.Event]
		switch {
		case !inView, !ok && b.Next.until().After(now):
			delete(next.bookings, id)
			if h := next.holder; h != nil && h.Booking == id && h.State != holdJoined {
				next.addStop(h.Provider, h.Account, h.Join, h.givesUp(), now)
			}
			dropped++
		case ok && k != b.Rule:
			b.Rule, changed = k, true
			kept++
		default:
			kept++
		}
	}
	slices.SortFunc(ahead, func(a, b meetingwire.Occurrence) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		return strings.Compare(string(a.Event), string(b.Event))
	})
	for _, o := range ahead {
		if kept >= maxRuleBookings {
			break
		}
		if rs.passed(o) || covered(next, provider, account, o) {
			continue
		}
		inst := instanceOf(o, read)
		next.meta.Seq++
		b := &booking{Kind: kindBooking, ID: meetingwire.MeetingBookingID(newID()), Provider: provider,
			Repeat: meetingwire.MeetingBookingRepeatOnce, Source: meetingwire.MeetingBookingSourceRule, Rule: matched[o.Event],
			Owner: account, Gen: gen, Created: now, Seq: next.meta.Seq, Event: o.Event, Series: o.Series, First: inst, Next: inst}
		next.bookings[b.ID] = b
		kept++
		booked++
	}
	return booked, dropped, changed || booked+dropped > 0
}

// ruleView is the calendar view last read whole for k, with when, while it is recent enough to decide on.
func (s *Service) ruleView(k calKey, now time.Time) ([]meetingwire.Occurrence, time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cals[k]
	if c == nil || c.viewRead.IsZero() || now.Sub(c.viewRead) > ruleViewAge {
		return nil, time.Time{}, false
	}
	return slices.Clone(c.view), c.viewRead, true
}

// keepView keeps the whole calendar view of k read at read (what the rules decide on).
func (s *Service) keepView(k calKey, occurrences []meetingwire.Occurrence, read time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cals[k]
	if c == nil {
		c = &calCache{}
		s.cals[k] = c
	}
	c.view, c.viewRead = slices.Clone(occurrences), read
}

// rules turns the owner's rules into bookings, for each account whose rules are on and whose calendar view is recent
// (reads reads it), until a write fails.
func (sw *sweep) rules() {
	s := sw.s
	snap := s.snapshot()
	for _, rs := range snap.rules {
		if sw.failed {
			return
		}
		bd, ok := sw.ready(rs.Provider, rs.Owner)
		if !ok || s.revoking(rs.Provider) {
			continue
		}
		now := s.clock()
		view, read, fresh := s.ruleView(calKey{rs.Provider, rs.Owner}, now)
		if !fresh {
			continue
		}
		booked, dropped := 0, 0
		ok = sw.wrote(s.commit(sw.ctx, func(next *state) error {
			if next.refused(rs.Provider, rs.Owner, bd.b.Gen) != nil {
				return errUnchanged // the binding moved on since: the next sweep decides again
			}
			changed := false
			booked, dropped, changed = s.applyRules(next, rs.Provider, rs.Owner, bd.b.Gen, view, read, now)
			if !changed {
				return errUnchanged
			}
			return nil
		}))
		if ok && booked+dropped > 0 {
			s.logf("the %s rules booked %d meetings and dropped %d", rs.Provider, booked, dropped)
		}
	}
}

// ---- the owner's routes ----

// Rules is the owner's auto-join rules at each provider that can join meetings now (GET /api/v1/meetings/rules), every
// kind listed (off when never set). meetingwire.ErrOff: no provider can; ErrNotReady: none can tell yet, or the
// bookings cannot be read.
func (s *Service) Rules(ctx context.Context) (meetingwire.MeetingRuleSets, error) {
	out := meetingwire.MeetingRuleSets{Sets: []meetingwire.MeetingRuleSet{}}
	bs := s.bindings()
	ready := readyOf(bs)
	if len(ready) == 0 {
		for _, b := range bs {
			if b.b.State == meetingwire.BindingUnknown {
				return out, meetingwire.ErrNotReady
			}
		}
		return out, meetingwire.ErrOff
	}
	if err := s.ready(ctx); err != nil {
		return out, err
	}
	snap := s.snapshot()
	for _, b := range ready {
		out.Sets = append(out.Sets, wireRules(b.p.ID(), snap.ruleSet(b.p.ID(), b.b.Account)))
	}
	return out, nil
}

// SetRules replaces the owner's rules at a provider (PUT /api/v1/meetings/rules), for its account now, and answers them
// as kept. A rule turned off takes its bookings with it at once (a wait handed one is stopped; a meeting the assistant
// is in goes on); with a recent calendar view the rules are applied in the same write, else the loop reads the
// calendar and applies them.
func (s *Service) SetRules(ctx context.Context, in meetingwire.MeetingRuleSet) (meetingwire.MeetingRuleSet, error) {
	var none meetingwire.MeetingRuleSet
	want, err := rulesOf(in)
	if err != nil {
		return none, err
	}
	bd, err := s.readyProvider(in.Provider)
	if err != nil {
		return none, err
	}
	if err := s.ready(ctx); err != nil {
		return none, err
	}
	provider, account, gen := bd.p.ID(), bd.b.Account, bd.b.Gen
	now := s.clock()
	view, read, fresh := s.ruleView(calKey{provider, account}, now)
	var kept *ruleSet
	dropped := 0
	err = s.commit(ctx, func(next *state) error {
		if s.revoking(provider) {
			return meetingwire.ErrNotReady
		}
		if err := next.refused(provider, account, gen); err != nil {
			return err // joining there moved on since the provider was read
		}
		rs := next.rulesFor(provider, account)
		unknown := slices.DeleteFunc(slices.Clone(rs.Rules), func(r keptRule) bool { return r.Kind.Valid() })
		rs.Rules = append(want.Rules, unknown...)
		rs.ExcludeKeywords, rs.IncludePrivate, rs.IncludeUnanswered = want.ExcludeKeywords, want.IncludePrivate, want.IncludeUnanswered
		rs.Updated = now
		// What no rule joins any more goes at once, waits included, judged on the meetings as last read; bookings still
		// matched by another enabled rule stay with their attributed rule updated. With a recent view the rules are
		// applied to it too; without one the calendar is due for a read (a view older than ruleViewAge was read more
		// than refresh ago), which the sweep Kick wakes makes at once.
		dropped += dropUnmatched(next, provider, account, now)
		if fresh {
			_, gone, _ := s.applyRules(next, provider, account, gen, view, read, now)
			dropped += gone
		}
		kept = rs.clone()
		return nil
	})
	if err != nil {
		return none, err
	}
	s.logf("the owner set the %s rules (%d on); %d rule bookings dropped", provider, countOn(kept), dropped)
	if err := s.stopNow(ctx); err != nil {
		s.logf("keeping the waits stopped: %v (asked again by the next sweep)", err)
	}
	s.Kick()
	return wireRules(provider, kept), nil
}

// countOn is how many rules of rs join meetings.
func countOn(rs *ruleSet) int {
	n := 0
	for _, k := range meetingwire.MeetingRuleKinds {
		if rs.on(k) {
			n++
		}
	}
	return n
}

// rulesOf is the rule set the owner asked for, checked: each known kind once, keywords trimmed and without repeats (at
// most maxKeywords of at most maxKeywordLen characters), a title rule on only with a keyword. meetingwire.ErrBadInput
// otherwise.
func rulesOf(in meetingwire.MeetingRuleSet) (*ruleSet, error) {
	out := &ruleSet{}
	for _, r := range in.Rules {
		if !r.Kind.Valid() || out.rule(r.Kind) != nil {
			return nil, meetingwire.ErrBadInput
		}
		k := keptRule{Kind: r.Kind, On: r.On}
		if r.Kind == meetingwire.MeetingRuleKindTitle {
			words, err := keywordsOf(r.Keywords)
			if err != nil {
				return nil, err
			}
			if k.On && len(words) == 0 {
				return nil, meetingwire.ErrBadInput
			}
			k.Keywords = words
		}
		out.Rules = append(out.Rules, k)
	}
	words, err := keywordsOf(in.ExcludeKeywords)
	if err != nil {
		return nil, err
	}
	out.ExcludeKeywords, out.IncludePrivate, out.IncludeUnanswered = words, in.IncludePrivate, in.IncludeUnanswered
	return out, nil
}

// keywordsOf is in trimmed, without empty ones or repeats (whatever their case).
func keywordsOf(in []string) ([]string, error) {
	var out []string
	for _, w := range in {
		w = oneSpaced(w)
		if w == "" || slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, w) }) {
			continue
		}
		if utf8.RuneCountInString(w) > maxKeywordLen {
			return nil, meetingwire.ErrBadInput
		}
		out = append(out, w)
	}
	if len(out) > maxKeywords {
		return nil, meetingwire.ErrBadInput
	}
	return out, nil
}

// oneSpaced is w trimmed, each run of spaces one space.
func oneSpaced(w string) string {
	var b strings.Builder
	for i, f := range strings.Fields(w) {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(f)
	}
	return b.String()
}

// wireRules is rs (nil: none set) as the owner sees it at provider: every known kind, in order.
func wireRules(provider meetingwire.MeetingProviderID, rs *ruleSet) meetingwire.MeetingRuleSet {
	out := meetingwire.MeetingRuleSet{Provider: provider, Rules: []meetingwire.MeetingRule{}}
	for _, k := range meetingwire.MeetingRuleKinds {
		r := meetingwire.MeetingRule{Kind: k}
		if kept := rs.rule(k); kept != nil {
			r.On, r.Keywords = kept.On, slices.Clone(kept.Keywords)
		}
		out.Rules = append(out.Rules, r)
	}
	if rs != nil {
		out.ExcludeKeywords, out.IncludePrivate, out.IncludeUnanswered = slices.Clone(rs.ExcludeKeywords), rs.IncludePrivate, rs.IncludeUnanswered
	}
	return out
}
