package meetings

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// sweepTo sweeps every half hour from now until at.
func (r *rig) sweepTo(at time.Time) {
	for now := r.clock.Now(); now.Before(at); now = now.Add(30 * time.Minute) {
		r.at(now)
	}
	r.at(at)
}

func TestASkippedMeetingPutOffStaysSkipped(t *testing.T) {
	r := newRig(t)
	start := base.Add(2 * time.Hour)
	next := occ("k_2", "k_0", "Sync", start.Add(7*24*time.Hour), time.Hour, "888888888")
	r.setCalendar(occ("k_1", "k_0", "Sync", start, time.Hour, "888888888"), next)
	b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "k_1"}))
	if _, err := r.svc.Skip(t.Context(), b.ID, "k_1"); err != nil {
		t.Fatal(err)
	}
	putOff := start.Add(72 * time.Hour)
	r.setCalendar(occ("k_1", "k_0", "Sync", putOff, time.Hour, "888888888"), next)
	r.sweepTo(putOff.Add(-time.Hour))
	r.svc = r.restart()
	r.sweepTo(putOff.Add(-time.Minute))
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("joined the meeting the owner skipped, once it was put off: %+v", j)
	}
	// Long past its new start the mark goes, and the series goes on.
	r.sweepTo(putOff.Add(doneKeep + time.Hour))
	if got := r.svc.kept().bookings[b.ID].Skipped; len(got) != 0 {
		t.Fatalf("the skipped meeting is long past and still marked: %+v", got)
	}
	r.at(next.Start.Add(-time.Minute))
	if j := r.p.joined(); len(j) != 1 || j[0].Event != "k_2" {
		t.Fatalf("joined %+v, want only the next meeting of the series", j)
	}
}

func TestACancelledRuleMeetingPutOffIsNotBookedAgain(t *testing.T) {
	r := newRig(t)
	start := base.Add(2 * time.Hour)
	r.setCalendar(mine(occ("m_0", "", "Planning", start, time.Hour, "111111111")))
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	if _, err := r.svc.Cancel(t.Context(), r.bookingOf(t, "m_0").ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
		t.Fatal(err)
	}
	putOff := start.Add(72 * time.Hour)
	r.setCalendar(mine(occ("m_0", "", "Planning", putOff, time.Hour, "111111111")))
	r.sweepTo(putOff.Add(-time.Hour))
	r.svc = r.restart()
	r.sweepTo(putOff.Add(-time.Minute))
	if got := r.ruleBookings(t); len(got) != 0 {
		t.Fatalf("a rule booked the meeting the owner cancelled, once it was put off: %+v", got)
	}
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("a rule joined the meeting the owner cancelled, once it was put off: %+v", j)
	}
}

// The rules pass a meeting for other reasons than the owner's no. One the assistant was in, moved to another day, is
// booked and joined again, as it always was.
func TestARuleMeetingMovedAfterItWasJoinedIsJoinedAgain(t *testing.T) {
	r := newRig(t)
	start := base.Add(2 * time.Hour)
	r.setCalendar(mine(occ("m_0", "", "1:1", start, time.Hour, "111111111")))
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	r.at(start.Add(-time.Minute))
	if j := r.p.joined(); len(j) != 1 {
		t.Fatalf("joined %+v, want the meeting once", j)
	}
	r.at(start.Add(50 * time.Minute))
	r.p.set(func(p *fakeProvider) {
		for id := range p.holds {
			p.holds[id] = meetingwire.HoldNone
		}
	})
	r.at(start.Add(time.Hour))
	again := start.Add(7 * 24 * time.Hour)
	r.setCalendar(mine(occ("m_0", "", "1:1", again, time.Hour, "111111111")))
	r.sweepTo(again.Add(-time.Minute))
	if j := r.p.joined(); len(j) != 2 {
		t.Fatalf("joined %d times, want again on the new day", len(j))
	}
}

// Handed over, put off while the assistant waits for it to start, then cancelled: the owner's no is what counts.
func TestACancelAfterAMovedWaitIsKept(t *testing.T) {
	r := newRig(t)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	start := base.Add(2 * time.Hour)
	r.setCalendar(mine(occ("m_0", "", "Planning", start, time.Hour, "111111111")))
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	r.at(start.Add(-4 * time.Minute))
	putOff := start.Add(72 * time.Hour)
	r.setCalendar(mine(occ("m_0", "", "Planning", putOff, time.Hour, "111111111")))
	for at := start.Add(-3 * time.Minute); at.Before(start.Add(20 * time.Minute)); at = at.Add(time.Minute) {
		r.at(at)
	}
	if _, err := r.svc.Cancel(t.Context(), r.bookingOf(t, "m_0").ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
		t.Fatal(err)
	}
	r.sweepTo(putOff.Add(-time.Minute))
	if j := r.p.joined(); len(j) != 1 {
		t.Fatalf("joined %d times, want no more after the owner cancelled it", len(j))
	}
}

// Down for days, and the calendar cannot be read yet: another no from the owner does not drop the earlier ones, whose
// meetings may have been put off meanwhile.
func TestANoBeforeTheCalendarIsReadKeepsTheEarlierOnes(t *testing.T) {
	start := base.Add(2 * time.Hour)
	putOff := start.Add(72 * time.Hour)
	down := func(r *rig, moved ...meetingwire.Occurrence) {
		r.setCalendar(moved...)
		r.clock.set(putOff.Add(-2 * time.Hour))
		r.svc = r.restart()
		r.p.set(func(p *fakeProvider) { p.viewErr = errors.New("unreachable") })
		r.at(r.clock.Now())
	}
	back := func(t *testing.T, r *rig) {
		t.Helper()
		r.p.set(func(p *fakeProvider) { p.viewErr = nil })
		r.sweepTo(putOff.Add(-time.Minute))
		if j := r.p.joined(); len(j) != 0 {
			t.Fatalf("joined what the owner had said no to: %+v", j)
		}
	}
	t.Run("skip", func(t *testing.T) {
		r := newRig(t)
		next := occ("k_2", "k_0", "Sync", start.Add(7*24*time.Hour), time.Hour, "888888888")
		r.setCalendar(occ("k_1", "k_0", "Sync", start, time.Hour, "888888888"), next)
		b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "k_1"}))
		if _, err := r.svc.Skip(t.Context(), b.ID, "k_1"); err != nil {
			t.Fatal(err)
		}
		r.at(base.Add(time.Minute))
		down(r, occ("k_1", "k_0", "Sync", putOff, time.Hour, "888888888"), next)
		if _, err := r.svc.Skip(t.Context(), b.ID, "k_2"); err != nil {
			t.Fatal(err)
		}
		back(t, r)
	})
	t.Run("cancel", func(t *testing.T) {
		r := newRig(t)
		other := mine(occ("n_0", "", "Review", start.Add(5*24*time.Hour), time.Hour, "222222222"))
		r.setCalendar(mine(occ("m_0", "", "Planning", start, time.Hour, "111111111")), other)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))
		if _, err := r.svc.Cancel(t.Context(), r.bookingOf(t, "m_0").ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
			t.Fatal(err)
		}
		down(r, mine(occ("m_0", "", "Planning", putOff, time.Hour, "111111111")), other)
		if _, err := r.svc.Cancel(t.Context(), r.bookingOf(t, "n_0").ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
			t.Fatal(err)
		}
		back(t, r)
	})
}

// A calendar that does not say when a meeting starts does not make its mark one that never goes.
func TestASkippedMeetingKeepsItsStartWhenTheCalendarSaysNone(t *testing.T) {
	r := newRig(t)
	start := base.Add(2 * time.Hour)
	next := occ("k_2", "k_0", "Sync", start.Add(7*24*time.Hour), time.Hour, "888888888")
	r.setCalendar(occ("k_1", "k_0", "Sync", start, time.Hour, "888888888"), next)
	b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "k_1"}))
	if _, err := r.svc.Skip(t.Context(), b.ID, "k_1"); err != nil {
		t.Fatal(err)
	}
	r.setCalendar(meetingwire.Occurrence{Event: "k_1", Series: "k_0", Title: "Sync", Meeting: "888888888"}, next)
	r.sweepTo(base.Add(time.Hour))
	if got := r.svc.kept().bookings[b.ID].Skipped; len(got) != 1 || !got[0].Start.Equal(start) {
		t.Fatalf("skipped = %+v, want the start it had", got)
	}
}
