package livesnapshot

import (
	"cmp"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/schedule/radarview"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// missedRoutineDefaultGrace covers the scheduler's 30-minute catch-up window plus dispatch/owner-hold margin.
	missedRoutineDefaultGrace = 45 * time.Minute
	// missedRoutineDispatchMargin is added to an opted-in catch-up window before declaring a silent miss.
	missedRoutineDispatchMargin = 15 * time.Minute
	// missedRoutineCooldown suppresses a new occurrence's row just after a recorded miss; the earlier row already
	// surfaced the outage, and a burst of missed occurrences stays aggregated into one row per routine.
	missedRoutineCooldown = 6 * time.Hour
	missedRoutineHistory  = 7 * 24 * time.Hour
)

type routineRunEvidence struct {
	latest      schedule.ScheduleRun
	latestAt    time.Time
	unresolved  bool
	lastMissed  time.Time
	missedCount int
}

func scheduleRunAt(run schedule.ScheduleRun) time.Time {
	if !run.At.IsZero() {
		return run.At
	}
	return run.Of
}

func genericMissedSkip(run schedule.ScheduleRun) bool {
	return run.Status == schedule.RunSkipped && !run.Manual && !run.ConditionSkipped && !run.OwnerSkipped &&
		!run.NotReady && !run.Ended && !run.Quiet && !run.BusySkipped && !run.BackoffSkipped
}

func missedOccurrenceAt(run schedule.ScheduleRun) time.Time {
	if !run.Due.IsZero() {
		return run.Due
	}
	return scheduleRunAt(run)
}

func missedRoutineGrace(task schedule.Task) time.Duration {
	grace := missedRoutineDefaultGrace
	if task.CatchUpMinutes >= 30 {
		grace = time.Duration(task.CatchUpMinutes)*time.Minute + missedRoutineDispatchMargin
	}
	return grace
}

// missedRoutineFailures finds enabled daily/cron occurrences that never produced a run, and generic missed-window
// skips recorded by the scheduler. Intentional owner/condition/readiness/end-time skips, active attempts, backoff,
// paused tasks and explicit acknowledgements never alert. At most one row per routine is returned.
func missedRoutineFailures(tasks []schedule.Task, runs []schedule.ScheduleRun, sending map[string]bool, now time.Time, owner func(schedule.Task) string) []schedule.RadarFailure {
	evidence := make(map[string]*routineRunEvidence)
	for _, run := range runs {
		at := scheduleRunAt(run)
		e := evidence[run.RefID]
		if e == nil {
			e = &routineRunEvidence{}
			evidence[run.RefID] = e
		}
		if at.After(e.latestAt) || at.Equal(e.latestAt) && run.ID > e.latest.ID {
			e.latest, e.latestAt = run, at
		}
		if run.Phase.Unresolved() {
			e.unresolved = true
		}
		if genericMissedSkip(run) && !at.Before(now.Add(-missedRoutineHistory)) {
			e.lastMissed = maxTime(e.lastMissed, at)
			if !at.Before(now.Add(-missedRoutineCooldown)) {
				e.missedCount++
			}
		}
	}

	out := make([]schedule.RadarFailure, 0)
	for _, task := range tasks {
		if !task.Enabled || task.Done() || !task.Calendar() || sending[task.ID] ||
			task.FailureBackoffUntil.After(now) || task.EmptyAnswerUntil.After(now) || task.LastPhase.Unresolved() {
			continue
		}
		if !task.Until.IsZero() && !now.Before(task.Until) {
			continue
		}
		e := evidence[task.ID]
		if e != nil && e.unresolved {
			continue
		}
		if task.Repeat == schedule.RepeatCron {
			if _, err := schedule.ParseCron(task.Cron); err != nil {
				at := maxTime(task.ArmedAt, task.CreatedAt)
				at = maxTime(at, task.LastRun)
				if at.IsZero() || radarview.Acknowledged(task.RadarMissedAck, at) {
					continue
				}
				failure := missedFailure(task, owner(task), schedule.ScheduleRun{}, at, 1)
				failure.Reason = "invalid_cron"
				out = append(out, failure)
				continue
			}
		}
		if due, ok := unrecordedStartDue(task, e, now); ok {
			out = append(out, missedFailure(task, owner(task), schedule.ScheduleRun{}, due, 1))
			out[len(out)-1].Reason = "unrecorded_start"
			continue
		}
		latest := task.LastRun
		if e != nil && e.latestAt.After(latest) {
			latest = e.latestAt
		}
		cursor := latest
		if cursor.IsZero() {
			cursor = task.ArmedAt
			if cursor.IsZero() {
				cursor = task.CreatedAt
			}
		} else if task.ArmedAt.After(cursor) {
			cursor = task.ArmedAt
		}
		if cursor.IsZero() {
			continue
		}
		// Next is strictly after its cursor. An occurrence at the exact end of a hold is eligible.
		for _, until := range []time.Time{task.FailureBackoffUntil, task.EmptyAnswerUntil} {
			if until.After(cursor) {
				cursor = until.Add(-time.Nanosecond)
			}
		}
		if ack := task.RadarMissedAck; ack != nil {
			cursor = maxTime(cursor, ack.AlertAt) // a silent miss has no run to advance the cursor
		}
		due := task.Next(cursor, now.Location())
		if due.IsZero() || due.After(now.Add(-missedRoutineGrace(task))) || !task.Until.IsZero() && !due.Before(task.Until) {
			// No overdue expected occurrence. A scheduler-recorded miss is still current until a later run starts.
			if e == nil || !genericMissedSkip(e.latest) {
				continue
			}
			latestAt := missedOccurrenceAt(e.latest)
			if radarview.Acknowledged(task.RadarMissedAck, latestAt) || e.latestAt.Before(now.Add(-missedRoutineHistory)) {
				continue
			}
			out = append(out, missedFailure(task, owner(task), e.latest, latestAt, max(1, e.missedCount)))
			continue
		}
		if !task.SkipNextAt.IsZero() && task.SkipNextAt.Unix() == due.Unix() {
			continue // the owner explicitly skipped this exact occurrence
		}
		if radarview.Acknowledged(task.RadarMissedAck, due) {
			continue
		}
		if e != nil && !e.lastMissed.IsZero() && now.Sub(e.lastMissed) < missedRoutineCooldown && due.After(e.lastMissed) {
			latestAt := missedOccurrenceAt(e.latest)
			if genericMissedSkip(e.latest) && !radarview.Acknowledged(task.RadarMissedAck, latestAt) {
				// Keep the unacknowledged recorded outage as one stable row instead of replacing it with every newer occurrence.
				out = append(out, missedFailure(task, owner(task), e.latest, latestAt, max(1, e.missedCount)))
				continue
			}
		}
		out = append(out, missedFailure(task, owner(task), schedule.ScheduleRun{}, due, 1))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At.Equal(out[j].At) {
			return out[i].TaskID < out[j].TaskID
		}
		return out[i].At.After(out[j].At)
	})
	return out
}

// unrecordedStartDue recognizes an attempt marked before dispatch but lost across a restart: LastRun advanced while
// StatusRun still names the previous outcome and no run history starts at LastRun. Active attempts are filtered by
// sending/unresolved evidence before this helper. Replay the scheduler at the lost start, including first-run catch-up.
func unrecordedStartDue(task schedule.Task, e *routineRunEvidence, now time.Time) (time.Time, bool) {
	baseline := maxTime(task.StatusRun, maxTime(task.ArmedAt, task.CreatedAt))
	if baseline.IsZero() || !task.LastRun.After(baseline) || e != nil && !e.latestAt.Before(task.LastRun) {
		return time.Time{}, false
	}
	started := task.LastRun
	task.LastRun = task.StatusRun
	_, due := task.CalendarDue(started, now.Location())
	if due.IsZero() || !due.After(baseline) || due.Before(task.FailureBackoffUntil) || due.Before(task.EmptyAnswerUntil) ||
		due.After(now.Add(-missedRoutineGrace(task))) ||
		!task.Until.IsZero() && !due.Before(task.Until) || radarview.Acknowledged(task.RadarMissedAck, due) {
		return time.Time{}, false
	}
	return due, true
}

func missedFailure(task schedule.Task, owner string, run schedule.ScheduleRun, at time.Time, count int) schedule.RadarFailure {
	title := strings.TrimSpace(task.Title)
	if title == "" {
		title = strings.TrimSpace(run.Title)
	}
	origin := strings.TrimSpace(task.SessionID)
	machine := task.MachineID
	if origin == "" {
		origin = strings.TrimSpace(run.OriginSessionID)
		machine = run.OriginMachineID
	}
	todoID := strings.TrimSpace(task.TodoID)
	if id := strings.TrimSpace(run.TodoID); id != "" {
		todoID = id
	}
	return schedule.RadarFailure{
		TaskID:    assistantwire.RadarTaskID(task.ID),
		TodoID:    assistantwire.RadarTodoID(todoID),
		Title:     title,
		Owner:     cmp.Or(owner, origin),
		Origin:    origin,
		MachineID: assistantwire.RadarMachineID(machine),
		Kind:      schedule.RadarAlertMissed,
		Reason:    "not_triggered",
		At:        at,
		Count:     count,
	}
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
