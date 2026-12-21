package stallpolicy

import (
	"time"
)

// Least times without progress / without transcript movement that count as
// stuck, unless the task's estimate scales them (1.5× the estimate).
const (
	MinStall  = 20 * time.Minute
	MinSilent = 2 * time.Hour
)

// StallAfter is how long without progress counts as stuck for a task that should
// take expect minutes.
func StallAfter(expect int) time.Duration {
	return max(MinStall, time.Duration(expect)*time.Minute*3/2)
}

// SilentAfter is the transcript-silence threshold for unresolved waits and
// unreachable agents.
func SilentAfter(expect int) time.Duration {
	return max(MinSilent, time.Duration(expect)*time.Minute*3/2)
}

// Later returns the later of two times.
func Later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// CauseOverdue is the stuck cause for a deadline that passed. It matches
// supervisequeue.StuckOverdue.
const CauseOverdue = "overdue"

// OverdueInput is the neutral view the overdue rule decides from.
type OverdueInput struct {
	due       time.Time
	now       time.Time
	state     string
	cancelled bool
	done      bool
	hasWaits  bool
	starting  bool
	handledAt time.Time
	after     time.Duration
	lookback  time.Duration
}

// NewOverdueInput builds the overdue decision input.
func NewOverdueInput(due, now time.Time, state string, cancelled, done, hasWaits, starting bool, handledAt time.Time, after, lookback time.Duration) OverdueInput {
	return OverdueInput{
		due: due, now: now, state: state, cancelled: cancelled, done: done, hasWaits: hasWaits,
		starting: starting, handledAt: handledAt, after: after, lookback: lookback,
	}
}

// Case is the stuck stretch the watch should record.
type Case struct {
	cause   string
	since   time.Time
	minutes int
	key     string
}

// NewCase builds a case (used by tests/adapters).
func NewCase(cause string, since time.Time, minutes int, key string) Case {
	return Case{cause: cause, since: since, minutes: minutes, key: key}
}

func (c Case) Cause() string    { return c.cause }
func (c Case) Since() time.Time { return c.since }
func (c Case) Minutes() int     { return c.minutes }
func (c Case) Key() string      { return c.key }

// OverdueStuck reports whether an open supervised task is stuck because its
// deadline passed at now. Waits that are someone's on purpose are left to their
// own mechanisms. The stretch starts at the deadline; once a supervisor acted
// after it, again After later. With a positive Lookback, a deadline more than Lookback past with nothing
// done since is not raised (left to the to-do list). Pure.
func OverdueStuck(in OverdueInput) (Case, bool) {
	if in.cancelled || in.done || in.now.Before(in.due) {
		return Case{}, false
	}
	if in.state != "" && in.state != "rework" {
		return Case{}, false
	}
	if in.hasWaits || in.starting {
		return Case{}, false
	}
	since, after := in.due, time.Duration(0)
	if !in.handledAt.IsZero() && in.handledAt.After(in.due) {
		since, after = in.handledAt, in.after
	}
	if in.now.Sub(since) < after || in.lookback > 0 && since.Equal(in.due) && in.now.Sub(in.due) > in.lookback {
		return Case{}, false
	}
	return Case{
		cause:   CauseOverdue,
		since:   since,
		minutes: int(in.now.Sub(in.due).Minutes()),
		key: CauseOverdue + "@" + in.due.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano) + "@" +
			since.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano),
	}, true
}
