package personaltodos

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// dueMember is one active item as the buckets read it: where it stands in the list (its tie-break), when it falls
// due and the start of the owner's day that is.
type dueMember struct {
	index   int
	id      modapi.PersonalTodoID
	at, day time.Time
	allDay  bool
	dated   bool
}

// somedayNoDate matches db.SomedayNoDate: Someday with no wake-up date, which never returns to a bucket on its own.
var somedayNoDate = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// dueGroups splits items (in the list's order) at now, in loc into the To-dos board's `due` contract
// (assistantwire.TodoBoardDue, #19376, assistant/todo/duegroups), so a client reads both alike and the same item
// lands in the same bucket everywhere. The module cannot import duegroups (modules reach the core through modapi),
// so the rule is written again here; spec/fixtures/due-groups holds the cases both pass.
//
// Each active item goes in exactly one bucket:
//
//   - overdue: now has reached the moment it falls due (its due_at, or the midnight that ends its due day); the most
//     recently due first.
//   - due_today: due later today, in loc; the all-day ones first, then by time.
//   - later: due on a later day, by day (all-day first, then by time), then the ones without a due date.
//
// Ties keep the list's order, and every bucket is listed, an empty one too.
func dueGroups(items []modapi.PersonalTodo, now time.Time, loc *time.Location) assistantwire.TodoBoardDue {
	today := modapi.DayStart(now.In(loc))
	var overdue, dueToday, later []dueMember
	var next time.Time
	soonest := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	for i, item := range items {
		if !item.DoneAt.IsZero() {
			continue
		}
		if !item.SomedayUntil.IsZero() {
			if until := item.SomedayUntil.Time(); until.After(now) {
				if until.Before(somedayNoDate) {
					soonest(until)
				}
				continue
			}
		}
		mb := dueMoments(item, loc)
		mb.index, mb.id = i, item.ID
		switch {
		case mb.dated && !now.Before(mb.at):
			overdue = append(overdue, mb)
		case mb.dated && mb.day.Equal(today):
			dueToday = append(dueToday, mb)
			soonest(mb.at)
		default:
			later = append(later, mb)
			if mb.dated {
				soonest(mb.day)
			}
		}
	}
	slices.SortStableFunc(overdue, func(a, b dueMember) int { return cmp.Or(b.at.Compare(a.at), a.index-b.index) })
	slices.SortStableFunc(dueToday, dueSoonestFirst)
	slices.SortStableFunc(later, dueSoonestFirst)
	out := assistantwire.TodoBoardDue{Groups: []assistantwire.TodoBoardDueGroup{
		dueGroupOf(assistantwire.TodoBoardDueKeyOverdue, overdue),
		dueGroupOf(assistantwire.TodoBoardDueKeyDueToday, dueToday),
		dueGroupOf(assistantwire.TodoBoardDueKeyLater, later),
	}}
	if !next.IsZero() {
		out.NextBoundary = next.In(loc)
	}
	if name := loc.String(); name != "Local" {
		out.Zone = name
	}
	return out
}

// dueMoments is when item falls due (its due_at, or the midnight in loc that ends its due date) and the midnight in
// loc that starts that day; allDay says it is due on a day rather than at a moment. Undated (or an unreadable date)
// leaves dated false.
func dueMoments(item modapi.PersonalTodo, loc *time.Location) dueMember {
	if !item.DueAt.IsZero() {
		at := item.DueAt.Time()
		return dueMember{at: at, day: modapi.DayStart(at.In(loc)), dated: true}
	}
	if item.DueDate == "" {
		return dueMember{}
	}
	date, err := time.Parse("2006-01-02", item.DueDate)
	if err != nil {
		return dueMember{}
	}
	y, m, d := date.Date()
	return dueMember{at: modapi.DayStartOf(y, m, d+1, loc), day: modapi.DayStartOf(y, m, d, loc), allDay: true, dated: true}
}

// dueSoonestFirst orders dated items by their day, all-day before timed on the same day, then by time; the undated
// last; ties by the list's order.
func dueSoonestFirst(a, b dueMember) int {
	switch {
	case a.dated != b.dated:
		if a.dated {
			return -1
		}
		return 1
	case !a.dated:
		return a.index - b.index
	}
	allDay := func(m dueMember) int {
		if m.allDay {
			return 0
		}
		return 1
	}
	return cmp.Or(a.day.Compare(b.day), allDay(a)-allDay(b), a.at.Compare(b.at), a.index-b.index)
}

func dueGroupOf(key assistantwire.TodoBoardDueKey, members []dueMember) assistantwire.TodoBoardDueGroup {
	ids := make([]modapi.PersonalTodoID, len(members))
	for i, m := range members {
		ids[i] = m.id
	}
	return assistantwire.TodoBoardDueGroup{Key: key, TotalCount: len(ids), VisibleCount: len(ids), TodoIds: ids}
}
