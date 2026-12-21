package livesnapshot

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Only the host is in memory. RunDue, run history, radar rendering and the tool all use the same component.
type radarHost struct{ schedule.Host }
type radarModels struct{ models.Host }

func (radarModels) Store() platform.Store                 { return nil }
func (radarHost) Store() platform.Store                   { return nil }
func (radarHost) Models() *models.Component               { return models.New(radarModels{}) }
func (radarHost) Lang(context.Context) i18n.Lang          { return i18n.En }
func (radarHost) Location(context.Context) *time.Location { return time.UTC }
func (radarHost) IsStopping() bool                        { return false }
func (radarHost) OwnerHold(time.Time) func(schedule.Task, time.Time) time.Duration {
	return func(schedule.Task, time.Time) time.Duration { return 0 }
}
func (radarHost) SnapshotOld()                                          {}
func (radarHost) Publish(context.Context)                               {}
func (radarHost) Event(context.Context, map[string]any)                 {}
func (radarHost) SelfSpace(context.Context, string) (string, bool)      { return "", true }
func (radarHost) CrossSpaceDenied(context.Context, string, string) bool { return false }
func (radarHost) ScheduleFailureTarget(context.Context, schedule.Task) (string, bool) {
	return "main", true
}

func TestMissedRoutineBackoffSkipThroughRunDueAndRadar(t *testing.T) {
	ctx := t.Context()
	due := time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)
	now := due.Add(50 * time.Minute)
	for _, tc := range []struct {
		name       string
		empty      bool
		until      time.Time
		suppressed bool
	}{
		{"failure", false, now, true},
		{"empty answer cap", true, now, true},
		{"exact expiry is eligible", false, due, false},
		{"after empty answer expiry", true, due.Add(-time.Minute), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := radarHost{}
			c := schedule.New(host)
			task := missedTestTask()
			task.LastRun = tc.until.Add(-time.Hour)
			task.StatusRun = task.LastRun
			if tc.empty {
				task.EmptyAnswerFails, task.EmptyAnswerUntil = schedulebackoff.EmptyAnswerCap, tc.until
			} else {
				task.FailureBackoffUntil = tc.until
			}
			sc := c.LoadSchedule(ctx)
			sc.Tasks = []schedule.Task{task}
			sc.Runs = []schedule.ScheduleRun{{ID: "failed", RefID: task.ID, At: task.LastRun, Status: schedule.RunFailed, Error: "503"}}
			c.RunDue(ctx, now)
			tasks, runs, _, err := c.PeekSchedule(ctx)
			if err != nil || len(runs) != 2 || runs[1].Status != schedule.RunSkipped || !runs[1].Due.Equal(due) ||
				runs[1].BackoffSkipped != tc.suppressed || schedule.Counted(runs[1]) == tc.suppressed {
				t.Fatalf("recorded skips: %+v, %v", runs, err)
			}
			if tc.empty && !tasks[0].EmptyAnswerUntil.IsZero() {
				t.Fatal("expired empty-answer cooldown was not reset")
			}
			rows := ScheduleHealth(ctx, c, now, "", host.ScheduleFailureTarget, nil, nil)
			if len(rows) == 0 || !strings.Contains(rows[0].Reason, "alert_id=failure:") {
				t.Fatalf("the original failure disappeared: %+v", rows)
			}
			if tc.suppressed && len(rows) != 1 || !tc.suppressed && (len(rows) != 2 || !strings.Contains(rows[1].Reason, "alert_id=missed:")) {
				t.Fatalf("wrong missed alert after cooldown: %+v", rows)
			}
		})
	}
}

func TestMissedRoutineMainCanAcknowledgeOwnConversation(t *testing.T) {
	ctx := t.Context()
	host := radarHost{}
	c := schedule.New(host)
	task := missedTestTask()
	due := time.Date(2025, 1, 10, 9, 0, 0, 0, time.UTC)
	task.ArmedAt = due.Add(-time.Hour)
	sc := c.LoadSchedule(ctx)
	sc.Tasks = []schedule.Task{task}
	now := due.Add(time.Hour)
	render := func() string {
		rows := ScheduleHealth(ctx, c, now, "", host.ScheduleFailureTarget, nil, nil)
		return AddRadar(&prompts.Snapshot{MatterHealth: rows}, &prompts.AssistantContext{Main: true, Direct: true, Language: "English"}, "main", map[string]bool{}, now)
	}
	id := fmt.Sprintf("missed:%d", due.Unix())
	if got := render(); !strings.Contains(got, "task="+task.ID+"; alert_id="+id) {
		t.Fatalf("main did not receive the actionable row: %s", got)
	}
	args := []byte(fmt.Sprintf(`{"id":%q,"ack_alert":%q}`, task.ID, id))
	if _, err := c.ToolScheduleRoutine(ctx, "machine", "main", args); err != nil {
		t.Fatal(err)
	}
	if got := render(); got != "" || sc.Tasks[0].RadarMissedAck == nil || sc.Tasks[0].RadarMissedAck.By != "main" {
		t.Fatalf("acknowledgement did not clear the row: %s", got)
	}
	now = now.Add(24 * time.Hour)
	if got := render(); !strings.Contains(got, fmt.Sprintf("alert_id=missed:%d", due.Add(24*time.Hour).Unix())) {
		t.Fatalf("acknowledgement hid the next missed occurrence: %s", got)
	}
}

func TestMissedRoutineReroutingPreservesPrivateOrigin(t *testing.T) {
	task := missedTestTask()
	task.SessionID = "private"
	now := task.ArmedAt.Add(2 * time.Hour)
	rows := ScheduleHealth(t.Context(), staticScheduleReader{tasks: []schedule.Task{task}}, now, "", radarHost{}.ScheduleFailureTarget, nil, nil)
	if len(rows) != 1 || rows[0].Owner != "main" || rows[0].Origin != task.SessionID {
		t.Fatalf("lost the original session when resolving the supervisor: %+v", rows)
	}
	text := AddRadar(&prompts.Snapshot{MatterHealth: rows}, &prompts.AssistantContext{Main: true, Language: "English"}, "main", map[string]bool{"private": true}, now)
	if strings.Contains(text, "alert_id=") || !strings.Contains(text, "alerts=1") {
		t.Fatalf("a private session must contribute only to the count: %s", text)
	}
}
