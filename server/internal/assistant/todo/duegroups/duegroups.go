// Package duegroups splits the open to-dos of the To-dos board by when they are due (#19376), the way Apple's
// Reminders does: overdue, due today and later, in the owner's time zone, with the moment the next to-do changes
// bucket, so every client draws the same sections at the same moment (docs/protocol/protocol.md, the board's `due`).
// It reads each to-do's due the way the list's projection does (projection.DueMoments) and adds no IO of its own.
//
//persona:layer application
package duegroups

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// member is one open to-do as the buckets read it: where it stands in the list (its tie-break), when it falls due
// and the start of the owner's day that is.
type member struct {
	index   int
	id      wireids.TodoID
	at, day time.Time
	allDay  bool
	dated   bool
}

// Board is the board's due buckets at now, in loc, for the to-dos facts lists (facts[i] the list's i-th row), counting
// only those open(i) says are open (the board's open status sections). Each open to-do goes in exactly one bucket:
//
//   - overdue: now has reached the moment it falls due (its due_at, or the midnight that ends its due day); the most
//     recently due first.
//   - due_today: due later today, in loc; the all-day ones first, then by time.
//   - later: due on a later day, by day (all-day first, then by time), then the ones without a due date.
//
// Ties keep the list's order. Every bucket is listed, an empty one too. NextBoundary is the first moment after now a
// to-do changes bucket (a today one falling due, or the start of a later one's due day), zero when none will; Zone is
// loc's name, empty for the machine's own zone (the owner's is unknown).
func Board(facts []projection.Facts, open func(i int) bool, now time.Time, loc *time.Location) *assistantwire.TodoBoardDue {
	today := feedwindow.DayStart(now.In(loc))
	var overdue, dueToday, later []member
	var next time.Time
	soonest := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	for i := range facts {
		if !open(i) || facts[i].ID == "" {
			continue
		}
		at, day, allDay, dated := projection.DueMoments(&facts[i])
		mb := member{index: i, id: wireids.TodoID(facts[i].ID), at: at, day: day, allDay: allDay, dated: dated}
		switch {
		case dated && !now.Before(at):
			overdue = append(overdue, mb)
		case dated && day.Equal(today):
			dueToday = append(dueToday, mb)
			soonest(at)
		default:
			later = append(later, mb)
			if dated {
				soonest(day)
			}
		}
	}
	slices.SortStableFunc(overdue, func(a, b member) int { return cmp.Or(b.at.Compare(a.at), a.index-b.index) })
	slices.SortStableFunc(dueToday, soonestFirst)
	slices.SortStableFunc(later, soonestFirst)
	out := &assistantwire.TodoBoardDue{Groups: []assistantwire.TodoBoardDueGroup{
		group(assistantwire.TodoBoardDueKeyOverdue, overdue),
		group(assistantwire.TodoBoardDueKeyDueToday, dueToday),
		group(assistantwire.TodoBoardDueKeyLater, later),
	}}
	if !next.IsZero() {
		out.NextBoundary = next.In(loc)
	}
	if name := loc.String(); name != "Local" {
		out.Zone = name
	}
	return out
}

// soonestFirst orders dated to-dos by their day, all-day before timed on the same day, then by time; the undated
// last; ties by the list's order.
func soonestFirst(a, b member) int {
	switch {
	case a.dated != b.dated:
		if a.dated {
			return -1
		}
		return 1
	case !a.dated:
		return a.index - b.index
	}
	allDay := func(m member) int {
		if m.allDay {
			return 0
		}
		return 1
	}
	return cmp.Or(a.day.Compare(b.day), allDay(a)-allDay(b), a.at.Compare(b.at), a.index-b.index)
}

func group(key assistantwire.TodoBoardDueKey, members []member) assistantwire.TodoBoardDueGroup {
	ids := make([]wireids.TodoID, len(members))
	for i, m := range members {
		ids[i] = m.id
	}
	return assistantwire.TodoBoardDueGroup{Key: key, TotalCount: len(ids), VisibleCount: len(ids), TodoIds: ids}
}
