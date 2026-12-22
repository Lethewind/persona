package meetings

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// The owner's auto-join rules: matches become rule bookings ahead of time, never twice, what the owner booked wins an
// overlap, a skip or a cancel sticks, and joining off, another account or a restart behave as for every booking.

// mine is o as the owner organizes it (accepted).
func mine(o meetingwire.Occurrence) meetingwire.Occurrence {
	o.IsOrganizer, o.Answer = true, meetingwire.AnswerAccepted
	return o
}

// answered is o with the owner's answer.
func answered(o meetingwire.Occurrence, a meetingwire.Answer) meetingwire.Occurrence {
	o.Answer = a
	return o
}

// rulesOn is a rule set at the fake provider with kinds on (title with keywords), and the exclusions given.
func rulesOn(keywords []string, kinds ...meetingwire.MeetingRuleKind) meetingwire.MeetingRuleSet {
	set := meetingwire.MeetingRuleSet{Provider: "fake"}
	for _, k := range kinds {
		r := meetingwire.MeetingRule{Kind: k, On: true}
		if k == meetingwire.MeetingRuleKindTitle {
			r.Keywords = keywords
		}
		set.Rules = append(set.Rules, r)
	}
	return set
}

func (r *rig) setRules(t *testing.T, set meetingwire.MeetingRuleSet) meetingwire.MeetingRuleSet {
	t.Helper()
	out, err := r.svc.SetRules(t.Context(), set)
	if err != nil {
		t.Fatalf("SetRules(%+v): %v", set, err)
	}
	return out
}

// ruleBookings are the listed bookings a rule made, by event.
func (r *rig) ruleBookings(t *testing.T) map[meetingwire.MeetingEventID]meetingwire.MeetingBooking {
	t.Helper()
	out := map[meetingwire.MeetingEventID]meetingwire.MeetingBooking{}
	for _, b := range r.bookings(t) {
		if b.Source == meetingwire.MeetingBookingSourceRule {
			if b.Next == nil {
				t.Fatalf("a rule booking without its meeting: %+v", b)
			}
			out[b.Next.EventID] = b
		}
	}
	return out
}

func eventsOf(m map[meetingwire.MeetingEventID]meetingwire.MeetingBooking) []string {
	var out []string
	for e := range m {
		out = append(out, string(e))
	}
	slices.Sort(out)
	return out
}

func TestARuleMatches(t *testing.T) {
	start := base.Add(26 * time.Hour)
	plain := occ("e_0", "", "Weekly Budget sync", start, time.Hour, "123456789")
	cases := []struct {
		name string
		set  meetingwire.MeetingRuleSet
		o    meetingwire.Occurrence
		want meetingwire.MeetingRuleKind // "" for no match
	}{
		{"organizer", rulesOn(nil, meetingwire.MeetingRuleKindOrganizer), mine(plain), meetingwire.MeetingRuleKindOrganizer},
		{"organizer: someone else's", rulesOn(nil, meetingwire.MeetingRuleKindOrganizer), answered(plain, meetingwire.AnswerAccepted), ""},
		{"title, any case", rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindTitle), answered(plain, meetingwire.AnswerAccepted), meetingwire.MeetingRuleKindTitle},
		{"title, one of several", rulesOn([]string{"retro", "SYNC"}, meetingwire.MeetingRuleKindTitle), answered(plain, meetingwire.AnswerTentative), meetingwire.MeetingRuleKindTitle},
		{"title, no keyword in it", rulesOn([]string{"retro"}, meetingwire.MeetingRuleKindTitle), answered(plain, meetingwire.AnswerAccepted), ""},
		{"accepted", rulesOn(nil, meetingwire.MeetingRuleKindAccepted), answered(plain, meetingwire.AnswerAccepted), meetingwire.MeetingRuleKindAccepted},
		{"accepted: only maybe", rulesOn(nil, meetingwire.MeetingRuleKindAccepted), answered(plain, meetingwire.AnswerTentative), ""},
		{"first rule in order", rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindTitle, meetingwire.MeetingRuleKindOrganizer), mine(plain), meetingwire.MeetingRuleKindOrganizer},
		{"all off", meetingwire.MeetingRuleSet{Provider: "fake"}, mine(plain), ""},
		{"title words across a run of spaces", rulesOn([]string{"weekly sync"}, meetingwire.MeetingRuleKindTitle),
			answered(occ("e_0", "", "Weekly  \tSync review", start, time.Hour, "123456789"), meetingwire.AnswerAccepted), meetingwire.MeetingRuleKindTitle},
	}
	exclusions := []struct {
		name string
		edit func(set *meetingwire.MeetingRuleSet, o *meetingwire.Occurrence)
		want bool
	}{
		{"declined", func(_ *meetingwire.MeetingRuleSet, o *meetingwire.Occurrence) { o.Declined = true }, false},
		{"declined, unanswered let in", func(s *meetingwire.MeetingRuleSet, o *meetingwire.Occurrence) {
			o.Declined, s.IncludeUnanswered = true, true
		}, false},
		{"no online meeting", func(_ *meetingwire.MeetingRuleSet, o *meetingwire.Occurrence) { o.Meeting = "" }, false},
		{"private", func(_ *meetingwire.MeetingRuleSet, o *meetingwire.Occurrence) { o.Private = true }, false},
		{"private, let in", func(s *meetingwire.MeetingRuleSet, o *meetingwire.Occurrence) {
			o.Private, s.IncludePrivate = true, true
		}, true},
		{"excluded keyword", func(s *meetingwire.MeetingRuleSet, _ *meetingwire.Occurrence) { s.ExcludeKeywords = []string{"WEEKLY"} }, false},
		{"other excluded keyword", func(s *meetingwire.MeetingRuleSet, _ *meetingwire.Occurrence) { s.ExcludeKeywords = []string{"1:1"} }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rs, err := rulesOf(c.set)
			if err != nil {
				t.Fatal(err)
			}
			k, ok := rs.match(c.o)
			if k != c.want || ok != (c.want != "") {
				t.Fatalf("match = %q %v, want %q", k, ok, c.want)
			}
		})
	}
	for _, x := range exclusions {
		t.Run("exclusion "+x.name, func(t *testing.T) {
			set := rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindOrganizer, meetingwire.MeetingRuleKindTitle)
			o := mine(plain)
			x.edit(&set, &o)
			rs, err := rulesOf(set)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := rs.match(o); ok != x.want {
				t.Fatalf("match = %v, want %v", ok, x.want)
			}
		})
	}
	t.Run("a title rule kept without keywords", func(t *testing.T) {
		rs := &ruleSet{Rules: []keptRule{{Kind: meetingwire.MeetingRuleKindTitle, On: true}}}
		if _, ok := rs.match(mine(plain)); ok || rs.active() {
			t.Fatal("a title rule without keywords matched")
		}
	})
	t.Run("not answered", func(t *testing.T) {
		for _, a := range []meetingwire.Answer{meetingwire.AnswerNone, ""} {
			set := rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindTitle)
			rs, _ := rulesOf(set)
			if _, ok := rs.match(answered(plain, a)); ok {
				t.Fatalf("a meeting not answered (%q) matched with unanswered ones left out", a)
			}
			set.IncludeUnanswered = true
			rs, _ = rulesOf(set)
			if _, ok := rs.match(answered(plain, a)); !ok {
				t.Fatalf("a meeting not answered (%q) did not match with unanswered ones let in", a)
			}
			acc, _ := rulesOf(meetingwire.MeetingRuleSet{Provider: "fake", IncludeUnanswered: true,
				Rules: []meetingwire.MeetingRule{{Kind: meetingwire.MeetingRuleKindAccepted, On: true}}})
			if _, ok := acc.match(answered(plain, a)); ok {
				t.Fatal("the accepted rule matched a meeting not answered")
			}
		}
	})
}

func TestRulesAreCheckedWhenSet(t *testing.T) {
	r := newRig(t)
	long := strings.Repeat("x", maxKeywordLen+1)
	many := make([]string, maxKeywords+1)
	for i := range many {
		many[i] = strings.Repeat("k", i+1)
	}
	for name, set := range map[string]meetingwire.MeetingRuleSet{
		"a kind twice":           {Provider: "fake", Rules: []meetingwire.MeetingRule{{Kind: "organizer"}, {Kind: "organizer", On: true}}},
		"an unknown kind":        {Provider: "fake", Rules: []meetingwire.MeetingRule{{Kind: "everything", On: true}}},
		"a title rule, no words": {Provider: "fake", Rules: []meetingwire.MeetingRule{{Kind: "title", On: true, Keywords: []string{"  "}}}},
		"a keyword too long":     {Provider: "fake", Rules: []meetingwire.MeetingRule{{Kind: "title", On: true, Keywords: []string{long}}}},
		"too many keywords":      {Provider: "fake", ExcludeKeywords: many},
	} {
		if _, err := r.svc.SetRules(t.Context(), set); err != meetingwire.ErrBadInput {
			t.Errorf("%s: SetRules = %v, want ErrBadInput", name, err)
		}
	}
	got := r.setRules(t, meetingwire.MeetingRuleSet{Provider: "fake", ExcludeKeywords: []string{" 1:1 ", "1:1", "Hiring  loop"},
		Rules: []meetingwire.MeetingRule{{Kind: "title", On: true, Keywords: []string{"Budget", "budget", " Review "}}}})
	if len(got.Rules) != 3 || got.Rules[1].Kind != meetingwire.MeetingRuleKindTitle || !slices.Equal(got.Rules[1].Keywords, []string{"Budget", "Review"}) ||
		got.Rules[0].On || got.Rules[2].On || !slices.Equal(got.ExcludeKeywords, []string{"1:1", "Hiring loop"}) || got.IncludePrivate || got.IncludeUnanswered {
		t.Fatalf("kept = %+v", got)
	}
	if _, err := r.svc.SetRules(t.Context(), meetingwire.MeetingRuleSet{Provider: "nobody"}); err != meetingwire.ErrNotFound {
		t.Fatalf("rules at a provider not in the build: %v", err)
	}
	sets, err := r.svc.Rules(t.Context())
	if err != nil || len(sets.Sets) != 1 || sets.Sets[0].Provider != "fake" || !slices.Equal(sets.Sets[0].Rules[1].Keywords, []string{"Budget", "Review"}) {
		t.Fatalf("Rules = %+v, %v", sets, err)
	}
}

// With no rule on, nothing is booked: the assistant joins only what the owner picks.
func TestNoRuleIsOnUntilTheOwnerTurnsOneOn(t *testing.T) {
	r := newRig(t)
	start := base.Add(3 * time.Hour)
	r.setCalendar(mine(occ("own_0", "", "Planning", start, time.Hour, "111111111")))
	sets, err := r.svc.Rules(t.Context())
	if err != nil || len(sets.Sets) != 1 {
		t.Fatalf("Rules = %+v, %v", sets, err)
	}
	for _, rule := range sets.Sets[0].Rules {
		if rule.On {
			t.Fatalf("a rule is on by default: %+v", sets.Sets[0])
		}
	}
	if s := sets.Sets[0]; s.IncludePrivate || s.IncludeUnanswered || len(s.Rules) != len(meetingwire.MeetingRuleKinds) {
		t.Fatalf("defaults = %+v", s)
	}
	r.at(base.Add(time.Minute))
	r.at(start.Add(-4 * time.Minute))
	if n := len(r.bookings(t)); n != 0 || len(r.p.joined()) != 0 {
		t.Fatalf("with no rule on: %d bookings, joins %+v", n, r.p.joined())
	}
	if r.p.calendarAsk != 0 {
		t.Fatalf("the calendar was read %d times with no booking and no rule on", r.p.calendarAsk)
	}
}

func TestARuleBooksItsMatchesAheadAndTheyAreJoined(t *testing.T) {
	r := newRig(t)
	soon := base.Add(2 * time.Hour)
	tomorrow := base.Add(26 * time.Hour)
	r.setCalendar(
		mine(occ("own_0", "", "Planning", soon, time.Hour, "111111111")),
		answered(occ("budget_0", "", "Budget review", tomorrow, time.Hour, "222222222"), meetingwire.AnswerAccepted),
		answered(occ("other_0", "", "Lunch talk", tomorrow.Add(2*time.Hour), time.Hour, "333333333"), meetingwire.AnswerAccepted),
		mine(occ("phone_0", "", "Call with a supplier", tomorrow.Add(4*time.Hour), time.Hour, "")),            // no online meeting
		mine(occ("later_0", "", "Quarterly", base.Add(8*24*time.Hour), time.Hour, "444444444")),               // beyond the 7 days
		mine(occ("going_0", "", "Already going on", base.Add(-10*time.Minute), time.Hour, "555555555")),       // started
		answered(occ("maybe_0", "", "Budget dry run", tomorrow.Add(6*time.Hour), time.Hour, "666666666"), ""), // not answered
	)
	r.setRules(t, rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindOrganizer, meetingwire.MeetingRuleKindTitle))
	r.at(base.Add(time.Minute))
	got := r.ruleBookings(t)
	if !slices.Equal(eventsOf(got), []string{"budget_0", "own_0"}) {
		t.Fatalf("rule bookings = %v", eventsOf(got))
	}
	if b := got["own_0"]; b.Rule != meetingwire.MeetingRuleKindOrganizer || b.Repeat != meetingwire.MeetingBookingRepeatOnce || b.Title != "Planning" {
		t.Fatalf("booking = %+v", b)
	}
	if b := got["budget_0"]; b.Rule != meetingwire.MeetingRuleKindTitle {
		t.Fatalf("booking = %+v", b)
	}
	if up, _ := r.svc.Upcoming(t.Context(), time.Time{}, 14); !slices.ContainsFunc(up.Events, func(e meetingwire.MeetingOccurrence) bool {
		return e.EventID == "own_0" && e.BookingID == got["own_0"].ID
	}) {
		t.Fatalf("the listed meeting is not marked booked: %+v", up.Events)
	}

	// Sweeping again books nothing more.
	r.at(base.Add(2 * time.Minute))
	if again := r.ruleBookings(t); len(again) != 2 || again["own_0"].ID != got["own_0"].ID {
		t.Fatalf("sweeping again changed the rule bookings: %v", eventsOf(again))
	}

	r.at(soon.Add(-4 * time.Minute))
	if joins := r.p.joined(); len(joins) != 1 || joins[0].Event != "own_0" {
		t.Fatalf("joins = %+v", joins)
	}
	if logs := r.host.logText(); strings.Contains(logs, "Planning") || strings.Contains(logs, "udget") || strings.Contains(logs, "111111111") {
		t.Fatalf("the logs carry a title, a keyword or a number: %s", logs)
	}
}

// A meeting the calendar gains later is booked when the calendar is read again (every refresh while a rule is on); one
// that no longer matches goes, quietly.
func TestRulesFollowTheCalendar(t *testing.T) {
	r := newRig(t)
	a := mine(occ("a_0", "", "Planning", base.Add(26*time.Hour), time.Hour, "111111111"))
	r.setCalendar(a)
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	if got := r.ruleBookings(t); !slices.Equal(eventsOf(got), []string{"a_0"}) {
		t.Fatalf("rule bookings = %v", eventsOf(got))
	}
	b := mine(occ("b_0", "", "Design", base.Add(30*time.Hour), time.Hour, "222222222"))
	declined := a
	declined.Declined = true
	r.setCalendar(declined, b)
	r.at(base.Add(5 * time.Minute)) // within refresh: not read again
	if got := r.ruleBookings(t); !slices.Equal(eventsOf(got), []string{"a_0"}) {
		t.Fatalf("rule bookings before the calendar is read again = %v", eventsOf(got))
	}
	r.at(base.Add(refresh + 2*time.Minute))
	if got := r.ruleBookings(t); !slices.Equal(eventsOf(got), []string{"b_0"}) {
		t.Fatalf("rule bookings after the calendar is read again = %v", eventsOf(got))
	}
	r.setCalendar(b, mine(occ("c_0", "", "Gone soon", base.Add(31*time.Hour), time.Hour, "333333333")))
	r.at(base.Add(2*refresh + 3*time.Minute))
	r.setCalendar(b)
	r.at(base.Add(3*refresh + 4*time.Minute))
	if got := r.ruleBookings(t); !slices.Equal(eventsOf(got), []string{"b_0"}) {
		t.Fatalf("rule bookings after a meeting was cancelled = %v", eventsOf(got))
	}
	if n := r.p.notices(); len(n) != 0 {
		t.Fatalf("the owner was told of rule bookings that went: %q", n)
	}
}

// An event the owner (or the chat) booked is never booked again by a rule: one meeting, a series, or a typed number at
// that time; and booking what a rule booked makes that booking the owner's, never a second one.
func TestARuleNeverBooksWhatIsBookedAlready(t *testing.T) {
	r := newRig(t)
	day := base.Add(26 * time.Hour)
	r.setCalendar(
		mine(occ("one_0", "", "Planning", day, time.Hour, "111111111")),
		mine(occ("wk_1", "wk_0", "Weekly", day.Add(2*time.Hour), time.Hour, "222222222")),
		mine(occ("wk_2", "wk_0", "Weekly", day.Add(7*24*time.Hour-time.Hour), time.Hour, "222222222")),
		mine(occ("typed_0", "", "Typed", day.Add(4*time.Hour), time.Hour, "333333333")),
		mine(occ("chat_0", "", "From chat", day.Add(6*time.Hour), time.Hour, "444444444")),
		mine(occ("free_0", "", "Free", day.Add(8*time.Hour), time.Hour, "555555555")),
	)
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "one_0"})
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "wk_1"}))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", Input: "333333333", Start: day.Add(4 * time.Hour)})
	if _, err := r.svc.Book(t.Context(), Booking(meetingwire.MeetingBookingSourceChat, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "chat_0"})); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Skip(t.Context(), r.bookingOf(t, "wk_1").ID, "wk_2"); err != nil { // skipped by the owner
		t.Fatal(err)
	}
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	if got := r.ruleBookings(t); !slices.Equal(eventsOf(got), []string{"free_0"}) {
		t.Fatalf("rule bookings = %v, want only the meeting nothing booked", eventsOf(got))
	}
	ruled := r.ruleBookings(t)["free_0"]
	owned := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "free_0"})
	if owned.ID != ruled.ID || owned.Source != meetingwire.MeetingBookingSourceOwner || owned.Rule != "" {
		t.Fatalf("booking a rule's meeting = %+v, want the same booking, now the owner's", owned)
	}
	r.setRules(t, meetingwire.MeetingRuleSet{Provider: "fake"}) // all off: the owner's own stays
	if n := len(r.bookings(t)); n != 5 {
		t.Fatalf("%d bookings after the rules were turned off, want the owner's 5", n)
	}
}

// bookingOf is the listed booking whose next meeting is event.
func (r *rig) bookingOf(t *testing.T, event meetingwire.MeetingEventID) meetingwire.MeetingBooking {
	t.Helper()
	for _, b := range r.bookings(t) {
		if b.Next != nil && b.Next.EventID == event {
			return b
		}
	}
	t.Fatalf("no booking of %s: %+v", event, r.bookings(t))
	return meetingwire.MeetingBooking{}
}

// What the owner booked is joined over what a rule booked when they overlap, whichever starts first; the owner is told
// in the provider's chat of the rule's meeting skipped. Between two rule bookings the store's order holds.
func TestWhatTheOwnerBookedBeatsARulesMatch(t *testing.T) {
	r := newRig(t)
	ruled := base.Add(2 * time.Hour)
	r.setCalendar(
		mine(occ("rule_0", "", "Planning", ruled, time.Hour, "111111111")),
		answered(occ("own_0", "", "Interview", ruled.Add(30*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted),
		mine(occ("r1_0", "", "Standup", ruled.Add(3*time.Hour), time.Hour, "333333333")),
		mine(occ("r2_0", "", "Retro", ruled.Add(3*time.Hour+30*time.Minute), time.Hour, "444444444")),
	)
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	own := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "own_0"})
	rb := r.ruleBookings(t)["rule_0"]
	if !slices.Contains(own.Overlaps, rb.ID) || !own.OverlapFirst {
		t.Fatalf("the owner's booking does not show it is joined over the rule's: %+v", own)
	}
	if v := r.ruleBookings(t)["rule_0"]; v.OverlapFirst || !slices.Contains(v.Overlaps, own.ID) {
		t.Fatalf("the rule's booking shows it is joined first: %+v", v)
	}

	r.at(ruled.Add(-4 * time.Minute)) // the rule's meeting starts first
	if joins := r.p.joined(); len(joins) != 0 {
		t.Fatalf("the rule's meeting was joined over the owner's: %+v", joins)
	}
	want := i18n.T(i18n.En, "hub-meetings.booking_skipped_rule", i18n.Args{"meeting": "“Planning”", "other": "“Interview”"})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want %q", n, want)
	}
	r.at(ruled.Add(26 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 1 || joins[0].Event != "own_0" {
		t.Fatalf("joins = %+v, want the owner's meeting", joins)
	}
	r.p.set(func(p *fakeProvider) { p.holds[joins[0].JoinID] = meetingwire.HoldNone })

	// Two rule matches: the one that starts first.
	r.at(ruled.Add(3*time.Hour - 4*time.Minute))
	r.at(ruled.Add(3*time.Hour + 26*time.Minute))
	if joins = r.p.joined(); len(joins) != 2 || joins[1].Event != "r1_0" {
		t.Fatalf("joins = %+v, want the rule meeting that starts first", joins)
	}
	want = i18n.T(i18n.En, "hub-meetings.booking_skipped_overlap", i18n.Args{"meeting": "“Retro”", "other": "“Standup”"})
	if n := r.p.notices(); len(n) != 2 || n[1] != want {
		t.Fatalf("notices = %q, want %q last", n, want)
	}
}

// A rule's wait gives way to a meeting the owner books later that overlaps it, even one that starts after it; a meeting
// the assistant is in already is never left.
func TestARulesWaitGivesWayToTheOwnersMeeting(t *testing.T) {
	r := newRig(t)
	ruled := base.Add(2 * time.Hour)
	r.setCalendar(
		mine(occ("rule_0", "", "Planning", ruled, time.Hour, "111111111")),
		answered(occ("own_0", "", "Interview", ruled.Add(10*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted),
	)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(ruled.Add(-4 * time.Minute))
	first := r.p.joined()
	if len(first) != 1 || first[0].Event != "rule_0" {
		t.Fatalf("joins = %+v", first)
	}
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "own_0"})
	r.at(ruled.Add(6 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 2 || joins[1].Event != "own_0" || !slices.Contains(r.p.stops(), first[0].JoinID) || r.p.overlapped {
		t.Fatalf("joins = %+v, stops %v: the rule's wait did not give way", joins, r.p.stops())
	}
	want := i18n.T(i18n.En, "hub-meetings.booking_skipped_rule", i18n.Args{"meeting": "“Planning”", "other": "“Interview”"})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want %q", n, want)
	}
}

// Skipping a rule's booking, or cancelling it, sticks: no rule books that meeting again, across a restart; and a meeting
// the owner cancelled their own booking of is not booked by a rule either.
func TestASkipOrACancelOfARuleMatchSticks(t *testing.T) {
	r := newRig(t)
	day := base.Add(26 * time.Hour)
	r.setCalendar(
		mine(occ("a_0", "", "Planning", day, time.Hour, "111111111")),
		mine(occ("b_0", "", "Design", day.Add(2*time.Hour), time.Hour, "222222222")),
		mine(occ("c_0", "", "Hiring", day.Add(4*time.Hour), time.Hour, "333333333")),
		mine(occ("wk_1", "wk_0", "Weekly", day.Add(6*time.Hour), time.Hour, "444444444")),
	)
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "c_0"})
	weekly := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "wk_1"}))
	if _, err := r.svc.Cancel(t.Context(), r.bookingOf(t, "c_0").ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Cancel(t.Context(), weekly.ID, meetingwire.MeetingBookingRepeatSeries); err != nil {
		t.Fatal(err)
	}
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	got := r.ruleBookings(t)
	if !slices.Equal(eventsOf(got), []string{"a_0", "b_0"}) {
		t.Fatalf("rule bookings = %v, want none of what the owner cancelled", eventsOf(got))
	}
	skipped, err := r.svc.Skip(t.Context(), got["a_0"].ID, "")
	if err != nil || skipped.ID != got["a_0"].ID || skipped.Next != nil || skipped.Rule != meetingwire.MeetingRuleKindOrganizer {
		t.Fatalf("Skip = %+v, %v", skipped, err)
	}
	if _, err := r.svc.Cancel(t.Context(), got["b_0"].ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
		t.Fatal(err)
	}
	r.at(base.Add(refresh + 2*time.Minute))
	r.svc = r.restart()
	r.at(base.Add(2*refresh + 3*time.Minute))
	if got := r.ruleBookings(t); len(got) != 0 {
		t.Fatalf("a rule booked again what the owner skipped or cancelled: %v", eventsOf(got))
	}
	r.at(day.Add(-4 * time.Minute))
	if joins := r.p.joined(); len(joins) != 0 {
		t.Fatalf("joins = %+v", joins)
	}
}

// Turning a rule off takes its bookings with it, and stops a wait it was handed (a meeting the assistant is in goes on).
func TestTurningARuleOffDropsItsBookings(t *testing.T) {
	r := newRig(t)
	soon := base.Add(time.Hour)
	r.setCalendar(
		mine(occ("a_0", "", "Planning", soon, time.Hour, "111111111")),
		mine(occ("b_0", "", "Design", soon.Add(3*time.Hour), time.Hour, "222222222")),
		answered(occ("c_0", "", "Budget", soon.Add(5*time.Hour), time.Hour, "333333333"), meetingwire.AnswerAccepted),
	)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setRules(t, rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindOrganizer, meetingwire.MeetingRuleKindTitle))
	r.at(soon.Add(-4 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 1 || joins[0].Event != "a_0" {
		t.Fatalf("joins = %+v", joins)
	}
	r.setRules(t, rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindTitle))
	if got := r.ruleBookings(t); !slices.Equal(eventsOf(got), []string{"c_0"}) {
		t.Fatalf("rule bookings = %v, want only the title rule's", eventsOf(got))
	}
	if !slices.Contains(r.p.stops(), joins[0].JoinID) {
		t.Fatalf("the wait of the rule turned off was not stopped: %v", r.p.stops())
	}
	r.at(soon.Add(3*time.Hour - 4*time.Minute))
	if n := len(r.p.joined()); n != 1 {
		t.Fatalf("a meeting of the rule turned off was joined: %+v", r.p.joined())
	}
}

// Turning off one rule keeps a booking and any active wait when another enabled rule still matches the meeting,
// updating the booking's attributed rule instead of dropping it or stopping its wait.
func TestTurningOneOverlappingRuleOffKeepsStillMatchedBookingsAndWaits(t *testing.T) {
	t.Run("active wait", func(t *testing.T) {
		r := newRig(t)
		soon := base.Add(time.Hour)
		r.setCalendar(
			mine(occ("a_0", "", "Budget review", soon, time.Hour, "111111111")),
			mine(occ("b_0", "", "Design", soon.Add(3*time.Hour), time.Hour, "222222222")),
		)
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		r.setRules(t, rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindOrganizer, meetingwire.MeetingRuleKindTitle))
		r.at(soon.Add(-4 * time.Minute))
		joins := r.p.joined()
		if len(joins) != 1 || joins[0].Event != "a_0" {
			t.Fatalf("joins = %+v", joins)
		}

		// Disabling organizer while title ("budget") stays enabled must keep a_0's wait and drop only b_0.
		r.setRules(t, rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindTitle))
		if slices.Contains(r.p.stops(), joins[0].JoinID) {
			t.Fatalf("active wait for still-matched meeting was stopped: %v", r.p.stops())
		}
		if got := r.ruleBookings(t); slices.Contains(eventsOf(got), "b_0") {
			t.Fatalf("unmatched booking b_0 survived: %v", eventsOf(got))
		}
	})

	t.Run("stale view preserves booking id and reassigns rule", func(t *testing.T) {
		r := newRig(t)
		later := base.Add(26 * time.Hour)
		r.setCalendar(
			mine(occ("a_0", "", "Budget review", later, time.Hour, "111111111")),
			mine(occ("b_0", "", "Design", later.Add(2*time.Hour), time.Hour, "222222222")),
		)
		r.setRules(t, rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindOrganizer, meetingwire.MeetingRuleKindTitle))
		r.at(base.Add(time.Minute))
		before := r.ruleBookings(t)["a_0"]
		if before.Rule != meetingwire.MeetingRuleKindOrganizer {
			t.Fatalf("before rule = %q, want organizer", before.Rule)
		}

		// Expire the cached calendar view so SetRules cannot rely on applyRules to re-create bookings.
		r.clock.set(base.Add(ruleViewAge + 2*time.Minute))
		r.setRules(t, rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindTitle))
		got := r.ruleBookings(t)
		if !slices.Equal(eventsOf(got), []string{"a_0"}) {
			t.Fatalf("rule bookings = %v, want [a_0]", eventsOf(got))
		}
		if after := got["a_0"]; after.ID != before.ID || after.Rule != meetingwire.MeetingRuleKindTitle {
			t.Fatalf("after = %+v, want same ID %s with rule title", after, before.ID)
		}
	})
}

// Join online meetings off, another account and an unpairing stop every rule booking; nothing of them is joined or told.
// The rules stay the account's: back on, the same account's rules book again from the calendar; another account's
// rules are dropped.
func TestJoiningOffAnotherOwnerOrAnUnpairingStopsTheRuleBookings(t *testing.T) {
	for name, change := range map[string]func(p *fakeProvider){
		"joining off":     func(p *fakeProvider) { p.state = meetingwire.BindingOff },
		"another account": func(p *fakeProvider) { p.owner = "acct-2" },
		"unpaired":        func(p *fakeProvider) { p.state, p.owner = meetingwire.BindingOff, "" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			soon := base.Add(2 * time.Hour)
			r.setCalendar(mine(occ("a_0", "", "Planning", soon, time.Hour, "111111111")))
			r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
			r.at(base.Add(time.Minute))
			if len(r.ruleBookings(t)) != 1 {
				t.Fatal("no rule booking")
			}
			r.p.set(change)
			r.at(base.Add(2 * time.Minute))
			r.at(soon.Add(-4 * time.Minute))
			if joins := r.p.joined(); len(joins) != 0 {
				t.Fatalf("joined after %s: %+v", name, joins)
			}
			if stored := r.host.stored(); strings.Contains(stored, `"source":"rule"`) {
				t.Fatalf("a rule booking is kept after %s: %s", name, stored)
			}
			switch name {
			case "another account":
				sets, err := r.svc.Rules(t.Context())
				if err != nil || sets.Sets[0].Rules[0].On {
					t.Fatalf("another account sees the rules: %+v, %v", sets, err)
				}
				if strings.Contains(r.host.stored(), `"owner":"acct-1"`) {
					t.Fatalf("the rules of the account before are kept: %s", r.host.stored())
				}
			default:
				if _, err := r.svc.Rules(t.Context()); err != meetingwire.ErrOff {
					t.Fatalf("Rules while off = %v", err)
				}
				r.p.set(func(p *fakeProvider) { p.state, p.owner = meetingwire.BindingReady, "acct-1" })
				r.at(base.Add(3 * time.Minute))
				if got := r.ruleBookings(t); !slices.Equal(eventsOf(got), []string{"a_0"}) {
					t.Fatalf("back on, the account's rules book = %v", eventsOf(got))
				}
			}
			if n := r.p.notices(); len(n) != 0 {
				t.Fatalf("notices = %q", n)
			}
		})
	}
}

// A restart reads the rules and their bookings back: nothing is booked twice, and the bookings are joined.
func TestRulesHoldAcrossARestart(t *testing.T) {
	r := newRig(t)
	soon := base.Add(2 * time.Hour)
	r.setCalendar(
		mine(occ("a_0", "", "Planning", soon, time.Hour, "111111111")),
		answered(occ("b_0", "", "Budget", soon.Add(2*time.Hour), time.Hour, "222222222"), meetingwire.AnswerAccepted),
	)
	r.setRules(t, rulesOn([]string{"budget"}, meetingwire.MeetingRuleKindOrganizer, meetingwire.MeetingRuleKindTitle))
	r.at(base.Add(time.Minute))
	before := r.ruleBookings(t)
	r.svc = r.restart()
	r.at(base.Add(2 * time.Minute))
	after := r.ruleBookings(t)
	if len(after) != 2 || after["a_0"].ID != before["a_0"].ID || after["b_0"].ID != before["b_0"].ID {
		t.Fatalf("after a restart: %v (was %v)", eventsOf(after), eventsOf(before))
	}
	sets, err := r.svc.Rules(t.Context())
	if err != nil || !sets.Sets[0].Rules[0].On || !sets.Sets[0].Rules[1].On {
		t.Fatalf("the rules after a restart: %+v, %v", sets, err)
	}
	r.at(soon.Add(-4 * time.Minute))
	r.svc = r.restart() // the meeting handed over: not booked again by its rule
	r.at(soon.Add(-3 * time.Minute))
	r.p.set(func(p *fakeProvider) {
		for id := range p.holds {
			p.holds[id] = meetingwire.HoldNone
		}
	})
	r.at(soon.Add(-2 * time.Minute))
	r.at(soon.Add(-time.Minute))
	if joins := r.p.joined(); len(joins) != 1 || joins[0].Event != "a_0" {
		t.Fatalf("joins = %+v, want the meeting once", joins)
	}
	if _, ok := r.ruleBookings(t)["a_0"]; ok {
		t.Fatal("the meeting handed over was booked again by its rule")
	}
}

// The rules' bookings never take the owner's room, and are bounded themselves (the earliest kept).
func TestRuleBookingsAreBounded(t *testing.T) {
	r := newRig(t)
	var cal []meetingwire.Occurrence
	for i := range maxRuleBookings + 10 {
		cal = append(cal, mine(occ("m"+strings.Repeat("x", i)+"_0", "", "Meeting", base.Add(time.Duration(i+1)*time.Hour), 30*time.Minute, "111111111")))
	}
	r.setCalendar(cal...)
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	got := r.ruleBookings(t)
	if len(got) != maxRuleBookings {
		t.Fatalf("%d rule bookings, want %d", len(got), maxRuleBookings)
	}
	last := cal[maxRuleBookings-1].Event
	if _, ok := got[last]; !ok {
		t.Fatalf("the earliest are not the ones kept: missing %s", last)
	}
	r.setCalendar(append(cal, answered(occ("own_0", "", "Owner's", base.Add(200*time.Hour), time.Hour, "222222222"), meetingwire.AnswerAccepted))...)
	if _, err := r.svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "own_0"})); err != nil {
		t.Fatalf("the owner's booking with the rules' room full: %v", err)
	}
}

// Without a recent calendar view, editing the rules drops at once what no rule joins any more, judged on the meeting as
// last read, and the next sweep reads the calendar for the rules.
func TestEditingTheRulesWithoutARecentViewJudgesOnWhatWasRead(t *testing.T) {
	r := newRig(t)
	r.setCalendar(mine(occ("a_0", "", "Planning", base.Add(26*time.Hour), time.Hour, "111111111")))
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	if got := r.ruleBookings(t); len(got) != 1 {
		t.Fatalf("rule bookings = %v", eventsOf(got))
	}
	r.clock.set(base.Add(ruleViewAge + 2*time.Minute)) // the view read then is no longer recent
	set := rulesOn(nil, meetingwire.MeetingRuleKindOrganizer)
	set.ExcludeKeywords = []string{"planning"}
	r.setRules(t, set)
	if got := r.ruleBookings(t); len(got) != 0 {
		t.Fatalf("a booking an exclusion now leaves out is kept until the next read: %v", eventsOf(got))
	}
	asked := r.p.calendarAsk
	r.at(base.Add(ruleViewAge + 3*time.Minute))
	if r.p.calendarAsk != asked+1 {
		t.Fatalf("the calendar was read %d times after the rules changed, want once", r.p.calendarAsk-asked)
	}
	if got := r.ruleBookings(t); len(got) != 0 {
		t.Fatalf("rule bookings after the read = %v", eventsOf(got))
	}
}

// A rule's wait whose meeting is cancelled ends quietly (the owner never booked it); one the owner booked themselves
// while it waits is theirs, and never gives way as a rule's.
func TestARuleWaitTakenOverOrCancelled(t *testing.T) {
	t.Run("cancelled", func(t *testing.T) {
		r := newRig(t)
		soon := base.Add(time.Hour)
		a := mine(occ("a_0", "", "Planning", soon, time.Hour, "111111111"))
		r.setCalendar(a)
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(soon.Add(-4 * time.Minute))
		if len(r.p.joined()) != 1 {
			t.Fatalf("joins = %+v", r.p.joined())
		}
		r.setCalendar()
		r.at(soon.Add(-4*time.Minute + refresh))
		if n := r.p.notices(); len(n) != 0 {
			t.Fatalf("the owner was told of a rule's meeting that went: %q", n)
		}
		if !slices.Contains(r.p.stops(), r.p.joined()[0].JoinID) {
			t.Fatalf("the wait of a cancelled meeting was not stopped: %v", r.p.stops())
		}
	})
	t.Run("taken over by the owner", func(t *testing.T) {
		r := newRig(t)
		soon := base.Add(time.Hour)
		r.setCalendar(
			mine(occ("a_0", "", "Planning", soon, time.Hour, "111111111")),
			answered(occ("b_0", "", "Interview", soon.Add(20*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted),
		)
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(soon.Add(-4 * time.Minute))
		first := r.p.joined()
		if len(first) != 1 {
			t.Fatalf("joins = %+v", first)
		}
		if b := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a_0"}); b.Source != meetingwire.MeetingBookingSourceOwner {
			t.Fatalf("booking a rule's meeting = %+v", b)
		}
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b_0"})
		r.at(soon.Add(-3 * time.Minute))
		if slices.Contains(r.p.stops(), first[0].JoinID) {
			t.Fatal("the owner's own wait gave way as a rule's")
		}
	})
}
