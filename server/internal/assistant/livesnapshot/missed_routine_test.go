package livesnapshot

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
)

func missedTestTask() schedule.Task {
	return schedule.Task{ID: "routine_example", Title: "Example review", Repeat: schedule.RepeatDaily, Time: "09:00",
		Enabled: true, ArmedAt: time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)}
}

func assertMissedCount(t *testing.T, task schedule.Task, runs []schedule.ScheduleRun, now time.Time, sending map[string]bool, want int) []schedule.RadarFailure {
	t.Helper()
	got := missedRoutineFailures([]schedule.Task{task}, runs, sending, now, func(task schedule.Task) string { return task.SessionID })
	if len(got) != want {
		t.Fatalf("missed failures=%+v, want %d rows", got, want)
	}
	return got
}

func TestMissedRoutineGraceNormalRunAndDisabled(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	assertMissedCount(t, task, nil, now, nil, 1)

	normal := schedule.ScheduleRun{ID: "run_ok", RefID: task.ID, At: time.Date(2030, 1, 10, 9, 5, 0, 0, time.UTC),
		Status: schedule.RunOK, Phase: "succeeded"}
	assertMissedCount(t, task, []schedule.ScheduleRun{normal}, now, nil, 0)

	early := time.Date(2030, 1, 10, 9, 20, 0, 0, time.UTC)
	yesterdayOK := normal
	yesterdayOK.At = time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC)
	assertMissedCount(t, task, []schedule.ScheduleRun{yesterdayOK}, early, nil, 0)

	disabled := task
	disabled.Enabled = false
	assertMissedCount(t, disabled, nil, now, nil, 0)
}

func TestMissedRoutineSuppressions(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	yesterdayOK := schedule.ScheduleRun{ID: "run_ok", RefID: task.ID,
		At: time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC), Status: schedule.RunOK}
	due := time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)

	skip := task
	skip.SkipNextAt = due
	assertMissedCount(t, skip, []schedule.ScheduleRun{yesterdayOK}, now, nil, 0)
	assertMissedCount(t, task, []schedule.ScheduleRun{yesterdayOK}, now, map[string]bool{task.ID: true}, 0)

	active := schedule.ScheduleRun{ID: "run_active", RefID: task.ID, At: due.Add(time.Minute), Phase: "running"}
	assertMissedCount(t, task, []schedule.ScheduleRun{active}, now, nil, 0)

	conditionSkip := schedule.ScheduleRun{ID: "run_condition", RefID: task.ID, At: due.Add(time.Minute),
		Status: schedule.RunSkipped, ConditionSkipped: true}
	assertMissedCount(t, task, []schedule.ScheduleRun{conditionSkip}, now, nil, 0)

	opted := task
	opted.CatchUpMinutes = 120
	ten := time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC)
	assertMissedCount(t, opted, []schedule.ScheduleRun{yesterdayOK}, ten, nil, 0)
}

func TestMissedRoutineExplicitAckAndFutureOccurrence(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.RadarMissedAck = &schedule.RadarAck{At: now, By: "conv_supervisor",
		AlertAt: time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)}
	assertMissedCount(t, task, nil, now, nil, 0)

	task.RadarMissedAck.At = time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	task.RadarMissedAck.AlertAt = time.Date(2030, 1, 9, 9, 0, 0, 0, time.UTC)
	yesterdayOK := schedule.ScheduleRun{ID: "run_ok", RefID: task.ID,
		At: time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC), Status: schedule.RunOK}
	got := assertMissedCount(t, task, []schedule.ScheduleRun{yesterdayOK}, now, nil, 1)
	if got[0].Kind != schedule.RadarAlertMissed || got[0].Reason != "not_triggered" {
		t.Fatalf("alert=%+v", got[0])
	}
}

func TestMissedRoutineRecordedMissCooldownAndAggregation(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.Repeat = schedule.RepeatCron
	task.Cron = "0 * * * *"

	recent := schedule.ScheduleRun{ID: "run_missed_recent", RefID: task.ID,
		At: time.Date(2030, 1, 10, 10, 45, 0, 0, time.UTC), Due: time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC),
		Status: schedule.RunSkipped}
	recentRow := assertMissedCount(t, task, []schedule.ScheduleRun{recent}, now, nil, 1)
	if !recentRow[0].At.Equal(recent.Due) {
		t.Fatalf("cooldown replaced the recorded miss with a newer occurrence: %+v", recentRow[0])
	}

	older := recent
	older.At = time.Date(2030, 1, 10, 5, 0, 0, 0, time.UTC)
	older.Due = older.At
	got := assertMissedCount(t, task, []schedule.ScheduleRun{older}, now, nil, 1)
	if !got[0].At.Equal(time.Date(2030, 1, 10, 6, 0, 0, 0, time.UTC)) {
		t.Fatalf("after cooldown alert at %s, want the next untriggered occurrence", got[0].At)
	}

	latest := recent
	latest.ID = "run_missed_latest"
	latest.At = time.Date(2030, 1, 10, 11, 50, 0, 0, time.UTC)
	latest.Due = time.Date(2030, 1, 10, 11, 0, 0, 0, time.UTC)
	got = assertMissedCount(t, task, []schedule.ScheduleRun{recent, latest}, now, nil, 1)
	if got[0].Count != 2 {
		t.Fatalf("burst count=%d, want 2 aggregated occurrences", got[0].Count)
	}
}

func TestMissedRoutineInvalidStoredCronAlerts(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.Repeat = schedule.RepeatCron
	task.Cron = "not-a-cron-expression"
	got := assertMissedCount(t, task, nil, now, nil, 1)
	if got[0].Reason != "invalid_cron" {
		t.Fatalf("invalid cron alert=%+v", got[0])
	}
	task.Enabled = false
	assertMissedCount(t, task, nil, now, nil, 0)
}

func TestMissedRoutineUnrecordedRestartStart(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.StatusRun = time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC)
	task.LastRun = time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)
	got := assertMissedCount(t, task, nil, now, nil, 1)
	if got[0].Reason != "unrecorded_start" || !got[0].At.Equal(task.LastRun) {
		t.Fatalf("lost restart start alert=%+v", got[0])
	}
	assertMissedCount(t, task, nil, now, map[string]bool{task.ID: true}, 0)

	recorded := schedule.ScheduleRun{ID: "run_recorded", RefID: task.ID, At: task.LastRun, Status: schedule.RunFailed}
	assertMissedCount(t, task, []schedule.ScheduleRun{recorded}, now, nil, 0)

	task.StatusRun = time.Time{}
	got = assertMissedCount(t, task, nil, now, nil, 1)
	if got[0].Reason != "unrecorded_start" || !got[0].At.Equal(task.LastRun) {
		t.Fatalf("zero StatusRun first-start loss was not detected: %+v", got[0])
	}
}

func TestMissedRoutineAcknowledgedRecordedSkipDoesNotResurrect(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	run := schedule.ScheduleRun{ID: "run_late_skip", RefID: task.ID, Status: schedule.RunSkipped,
		Due: time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC), At: time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC)}
	task.RadarMissedAck = &schedule.RadarAck{At: time.Date(2030, 1, 10, 9, 30, 0, 0, time.UTC), AlertAt: run.Due}
	assertMissedCount(t, task, []schedule.ScheduleRun{run}, now, nil, 0)
}

func TestMissedRoutineRecoveryEndsCooldownForNewMiss(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.Repeat = schedule.RepeatCron
	task.Cron = "0 * * * *"
	missed := schedule.ScheduleRun{ID: "run_missed", RefID: task.ID, Status: schedule.RunSkipped,
		Due: time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC), At: time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC)}
	recovered := schedule.ScheduleRun{ID: "run_ok", RefID: task.ID, Status: schedule.RunOK,
		At: time.Date(2030, 1, 10, 10, 45, 0, 0, time.UTC), Phase: "succeeded"}
	got := assertMissedCount(t, task, []schedule.ScheduleRun{missed, recovered}, now, nil, 1)
	if !got[0].At.Equal(time.Date(2030, 1, 10, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("new miss after recovery alert at %s", got[0].At)
	}
}

func TestMissedRoutineBackoffExpiryDoesNotReplayOldOccurrence(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	for _, field := range []string{"failure", "empty"} {
		t.Run(field, func(t *testing.T) {
			task := missedTestTask()
			task.LastRun = time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC)
			until := time.Date(2030, 1, 10, 11, 30, 0, 0, time.UTC)
			if field == "failure" {
				task.FailureBackoffUntil = until
			} else {
				task.EmptyAnswerUntil = until
			}
			assertMissedCount(t, task, nil, now, nil, 0)
		})
	}
}

func TestMissedRoutineBusySkipIsNotMissed(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	run := schedule.ScheduleRun{ID: "run_busy", RefID: task.ID, Status: schedule.RunSkipped, BusySkipped: true,
		Due: time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC), At: time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)}
	assertMissedCount(t, task, []schedule.ScheduleRun{run}, now, nil, 0)
}

type staticScheduleReader struct {
	tasks []schedule.Task
	runs  []schedule.ScheduleRun
}

func (r staticScheduleReader) PeekSchedule(context.Context) ([]schedule.Task, []schedule.ScheduleRun, map[string]bool, error) {
	return r.tasks, r.runs, nil, nil
}

func TestScheduleHealthTerminalTodoClearsFailure(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := schedule.Task{ID: "routine_linked", TodoID: "todo_example", Title: "Linked work", Enabled: true}
	failed := schedule.ScheduleRun{ID: "run_failed", RefID: task.ID, TodoID: task.TodoID, At: now.Add(-time.Hour),
		Status: schedule.RunFailed, Error: "502"}
	src := staticScheduleReader{tasks: []schedule.Task{task}, runs: []schedule.ScheduleRun{failed}}
	for _, done := range []bool{false, true} {
		got := ScheduleHealth(context.Background(), src, now, "", func(context.Context, schedule.Task) (string, bool) { return "main", true }, func(string) TodoFacts {
			return TodoFacts{ID: "todo_example", Done: done}
		}, nil)
		if done && len(got) != 0 {
			t.Fatalf("terminal to-do did not clear radar rows: %+v", got)
		}
		if !done && len(got) != 1 {
			t.Fatalf("open to-do should keep the failure visible: %+v", got)
		}
	}
}
