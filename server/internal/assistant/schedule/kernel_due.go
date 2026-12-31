package schedule

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Next is when the task's own rule runs next after `after`; zero when it is off.
func (t Task) Next(after time.Time, loc *time.Location) time.Time {
	if !t.Enabled {
		return time.Time{}
	}
	switch t.Repeat {
	case RepeatDaily:
		return schedulebackoff.NextDailyRun(t.Time, t.Weekdays, after, loc)
	case RepeatCron:
		return cronNext(t.Cron, after, loc)
	}
	return t.At
}

// NextRunActive reports whether an enabled task still owns a next run after now: its Next is
// non-zero (clamped to any failure backoff) and its Until has not passed that next run. An overdue
// enabled task still counts because the scheduler owns its deferred run. requireTodoID is the stale
// sweep's extra link requirement; independent schedule_followup tasks have none.
func (t Task) NextRunActive(now time.Time, loc *time.Location, requireTodoID bool) bool {
	if requireTodoID && strings.TrimSpace(t.TodoID) == "" {
		return false
	}
	if !t.Enabled || t.Done() {
		return false
	}
	next := schedulebackoff.ClampNext(t.Enabled, t.Next(now, loc), t.FailureBackoffUntil, now)
	if next.IsZero() {
		return false
	}
	if t.Repeat != RepeatOnce && !t.Until.IsZero() && (!now.Before(t.Until) || !next.Before(t.Until)) {
		return false
	}
	return true
}

// FirstFactsDailyRun returns when the earliest enabled facts-bearing daily routine runs after now,
// zero when none is on.
func FirstFactsDailyRun(tasks []Task, now time.Time, loc *time.Location) time.Time {
	var due time.Time
	for _, t := range tasks {
		if !t.Enabled || !t.Facts || t.Repeat != RepeatDaily {
			continue
		}
		if at := schedulebackoff.NextDailyRun(t.Time, t.Weekdays, now, loc); !at.IsZero() && (due.IsZero() || at.Before(due)) {
			due = at
		}
	}
	return due
}

func (sc *Schedule) nextDue(ctx context.Context, now time.Time, loc *time.Location, adjust func(context.Context, Task, time.Time, time.Time) time.Time) time.Time {
	var next time.Time
	for _, t := range sc.Tasks {
		if t.hasModuleOwner() || !t.supportedMode() {
			continue
		}
		n := t.Next(now, loc)
		n = schedulebackoff.ClampNext(t.Enabled, n, t.FailureBackoffUntil, now)
		n = adjust(ctx, t, n, now)
		if until, ok := sc.held[t.ID]; ok && until.After(now) {
			n = until // held for the owner (runDue): looked at again when the hold ends
		}
		if t.skipMatches(loc) && (n.IsZero() || t.SkipNextAt.Before(n)) {
			n = t.SkipNextAt // consume even if the conversation is held; retry if the durable write failed
		}
		if !n.IsZero() && (next.IsZero() || n.Before(next)) {
			next = n
		}
	}
	return next
}

// dailyCatchUp is how late a daily task still runs (the hub was down at its time); later it is skipped and recorded.
const dailyCatchUp = 30 * time.Minute

// maxCatchUpMinutes bounds the per-task opt-in so a stored value cannot permit days-old backlog or make a
// startup scan walk years of cron occurrences.
const maxCatchUpMinutes = 24 * 60

// catchUpWindow is how old the latest missed calendar occurrence may be and still run. Zero on the task keeps the
// long-standing 30-minute default.
func (t Task) catchUpWindow() time.Duration {
	if t.CatchUpMinutes > 0 {
		return time.Duration(t.CatchUpMinutes) * time.Minute
	}
	return dailyCatchUp
}

func (t Task) withinCatchUp(due, now time.Time) bool {
	return now.Sub(due) < t.catchUpWindow()
}

func checkCatchUpWindow(t *Task) error {
	if err := validateCatchUpMinutes(t.CatchUpMinutes); err != nil {
		return err
	}
	if t.CatchUpMinutes > 0 && !t.Calendar() {
		return errors.New("catch_up_window_minutes applies only to daily or cron tasks")
	}
	return nil
}

func validateCatchUpMinutes(n int) error {
	if n == 0 {
		return nil
	}
	if n < 30 || n > maxCatchUpMinutes {
		return fmt.Errorf("catch_up_window_minutes: use 0 for the default, or 30 through %d", maxCatchUpMinutes)
	}
	return nil
}

type dueTask struct {
	t      Task
	due    time.Time
	manual bool
}

type dueChecks struct {
	lang      func() i18n.Lang
	blocked   func(Task) bool
	backoff   func(Task) (bool, bool)
	busy      func(*Task, map[string]time.Time) bool
	refused   func(Task) bool // the conversation's latest turn was refused, so the run waits
	ownerHold func(Task, time.Time) time.Duration
	retire    func(Task) bool
}

type dueBatch struct {
	tasks               []Task
	due                 []dueTask
	skipped, ownerSkips []ScheduleRun
	busy                map[string]struct{}
	changed             bool
}

func (task *Task) advanceInterval(now time.Time) {
	interval := time.Duration(task.EveryMinutes) * time.Minute
	task.At = task.At.Add(interval)
	if !task.At.After(now) {
		task.At = now.Add(interval).UTC()
	}
}

// CalendarDue returns the first outstanding occurrence (for owner holds) and the one the scheduler
// consumes. A lost start can be reconstructed by replaying the same selection at its recorded start time.
func (t Task) CalendarDue(now time.Time, loc *time.Location) (first, due time.Time) {
	lookback := 24 * time.Hour
	var nextFn func(time.Time) time.Time
	if t.Repeat == RepeatDaily {
		nextFn = func(after time.Time) time.Time {
			return schedulebackoff.NextDailyRun(t.Time, t.Weekdays, after, loc)
		}
	} else {
		rule, err := ParseCron(t.Cron)
		if err != nil {
			return time.Time{}, time.Time{} // checkTask refuses it; one stored before a stricter check never runs
		}
		lookback = 36 * time.Hour
		nextFn = func(after time.Time) time.Time { return rule.Next(after, loc) }
	}

	cursor := t.calendarThrough()
	last := cmp.Or(cursor, t.ArmedAt) // evaluate the first occurrence after creation, even when discovered late
	switch {
	case last.IsZero():
		last = now.Add(-2 * time.Minute) // legacy task without an arming stamp (#664)
	case now.Sub(last) > 36*time.Hour:
		last = now.Add(-lookback) // long outage or ancient arming: do not replay years (#3397)
	}
	if t.ArmedAt.After(last) {
		last = t.ArmedAt // switched on or retimed since: a run due before that was not missed (#3816)
	}
	first = nextFn(last)
	if first.IsZero() || first.After(now) {
		return time.Time{}, time.Time{}
	}
	next := first
	// Coalesce occurrences missed while the hub was down to the latest one <= now so an on-time
	// daily or cron slot is never discarded behind an earlier missed day within the lookback window.
	for n := nextFn(next); !n.IsZero() && !n.After(now); n = nextFn(n) {
		next = n
	}
	return first, next
}

func (sc *Schedule) planDue(now time.Time, loc *time.Location, checks dueChecks) dueBatch {
	// A run that goes into a conversation the owner is talking in waits (relay_drain.go runHold): it stays due,
	// nothing of it is consumed or recorded, and nextDue looks again when the hold ends.
	held := map[string]time.Time{}
	busyHeldActive := map[string]struct{}{}
	busyHold := func(t *Task) bool {
		if checks.busy(t, held) {
			busyHeldActive[t.ID] = struct{}{}
			return true
		}
		return false
	}
	refused := func(t *Task) bool {
		if checks.refused == nil || !checks.refused(*t) {
			return false
		}
		held[t.ID] = now.Add(busyHoldPoll)
		return true
	}
	waits := func(t *Task, due time.Time) bool {
		h := checks.ownerHold(*t, due)
		if h > 0 {
			held[t.ID] = now.Add(h)
		}
		return h > 0
	}
	var due []dueTask
	var skipped, ownerSkips []ScheduleRun
	changed := false
	tasks := slices.Clone(sc.Tasks)
	for i := range tasks {
		t := &tasks[i]
		// Retired module-owned collection tasks are frozen in place: never selected,
		// advanced, skipped or expired, and no skip/run record is written for them.
		if t.hasModuleOwner() {
			continue
		}
		if !t.supportedMode() {
			continue
		}
		if !t.SkipNextAt.IsZero() {
			switch {
			case !t.skipMatches(loc):
				t.clearSkip()
				changed = true
			case !t.SkipNextAt.After(now):
				ownerSkips = append(ownerSkips, t.ConsumeOwnerSkip(checks.lang()))
				changed = true
			}
		}
		if !t.Enabled {
			continue
		}
		if checks.blocked(*t) {
			held[t.ID] = now.Add(scheduleIdle)
			continue
		}
		// End time reached: turn it off and record a skip. Do not run, and do not move At.
		if t.Repeat != RepeatOnce && !t.Until.IsZero() && !now.Before(t.Until) {
			reason := i18n.T(checks.lang(), "assistant-schedule.until")
			t.Enabled = false
			t.DisabledAt = now.UTC()
			t.Started(now)
			t.ended(RunSkipped, reason, now)
			skipped = append(skipped, ScheduleRun{Kind: t.Kind(), RefID: t.ID, Title: t.Label(), SpaceAtRun: new(t.Space), Due: t.Until.UTC(), At: now.UTC(),
				Status: RunSkipped, Error: reason, Ended: true, Of: now.UTC()})
			changed = true
			continue
		}
		if schedulebackoff.Active(t.FailureBackoffUntil, now) {
			continue
		} // deterministic config/auth backoff; manual Run-now bypasses
		if capped, backoff := checks.backoff(*t); capped || backoff {
			continue // repeated empty answers (#26235): backing off or cooling down; Run now bypasses
		}
		emptyUntil := t.EmptyAnswerUntil // resetEmpty can erase the deadline before a late skip is recorded
		if t.EmptyAnswerFails >= schedulebackoff.EmptyAnswerCap {
			// The cooldown expired (or the owner changed the input): admit a fresh streak, even if its cadence is not due yet.
			t.resetEmpty()
			changed = true
		}
		switch t.Repeat {
		case RepeatDaily, RepeatCron:
			first, next := t.CalendarDue(now, loc)
			// A source conversation already running a turn (or starting one) holds the due task without consuming
			// Enabled or advancing At; SessionsUpdated wakes this loop the moment the session goes idle.
			if next.IsZero() || busyHold(t) || (!t.calendarThrough().IsZero() && waits(t, first)) || t.withinCatchUp(next, now) && refused(t) {
				continue
			}
			t.Started(now)
			changed = true
			if t.withinCatchUp(next, now) {
				due = append(due, dueTask{t: *t, due: next})
			} else { // missed by a long hub outage: skip rather than send a stale briefing
				t.ended(RunSkipped, i18n.T(checks.lang(), "assistant-schedule.missed"), now)
				skipped = append(skipped, ScheduleRun{Kind: t.Kind(), RefID: t.ID, Title: t.Label(), SpaceAtRun: new(t.Space), Due: next.UTC(), At: now.UTC(),
					Status: RunSkipped, Error: t.LastError, Of: now.UTC(),
					BackoffSkipped: next.Before(t.FailureBackoffUntil) || next.Before(emptyUntil)})
			}
		case RepeatOnce:
			if t.At.After(now) || busyHold(t) || waits(t, t.At) || refused(t) {
				continue
			}
			due = append(due, dueTask{t: *t, due: t.At})
			t.Started(now)
			t.Enabled, changed = false, true
		case RepeatInterval:
			if t.At.After(now) || busyHold(t) || waits(t, t.At) || refused(t) {
				continue
			}
			due = append(due, dueTask{t: *t, due: t.At})
			t.Started(now)
			changed = true
			t.advanceInterval(now)
		}
	}
	sc.held = held
	// A one-off that ran a day ago is only history now.
	kept := tasks[:0:0]
	for _, t := range tasks {
		if t.hasModuleOwner() {
			// Frozen module tasks are always retained verbatim, including their owner marker.
			kept = append(kept, t)
			continue
		}
		if t.Done() && now.Sub(t.LastRun) > doneKeep && checks.retire(t) {
			changed = true
			continue
		}
		kept = append(kept, t)
	}
	return dueBatch{tasks: kept, due: due, skipped: skipped, ownerSkips: ownerSkips, busy: busyHeldActive, changed: changed}
}
