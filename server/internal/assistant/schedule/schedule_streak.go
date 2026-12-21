package schedule

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// StreakLimit: how many runs in a row a repeating task may fail or be skipped before the user is told (#4658). A
// nightly task skipped five nights in a row was only five lines in the run history nobody reads; three is late
// enough to be a real problem and early enough to act on.
const StreakLimit = 3

// Counted: whether r is one of the runs a streak counts (#4658). A failed "Run now" is answered in the app, and an
// automatic retry that failed is the same failure once more (watchScheduledRun): neither counts. A not-ready skip
// waits silently for its computer or model, so it neither counts nor ends the streak. An owner skip
// was intentional and does not count either. Any run that went
// through, a retry or a "Run now" included, ends the streak: the task works.
func Counted(r ScheduleRun) bool {
	if r.Phase.Unresolved() || r.DeliveryUnknown {
		return false
	}
	return r.Status == RunOK || !r.Manual && !r.Retried && !r.NotReady && !r.ConditionSkipped && !r.OwnerSkipped && !r.BackoffSkipped
}

// RunStreak counts ref's runs in a row that did not go through, newest first, and says whether one of them was
// already told about (StreakTold) and whether the run id is one of them.
func RunStreak(runs []ScheduleRun, ref, id string) (n, newer int, told, in bool) {
	n, newer, told, in, _ = runStreakState(runs, ref, id)
	return
}

func runStreakState(runs []ScheduleRun, ref, id string) (n, newer int, told, in, deferred bool) {
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if r.RefID != ref {
			continue
		}
		if r.Ended {
			break // the task was turned off on purpose: the misses before that are a finished story
		}
		if !Counted(r) {
			continue
		}
		if r.Status == RunOK {
			break
		}
		n++
		told = told || r.StreakTold
		deferred = deferred || r.StreakDeferred
		if r.ID == id {
			in = true
		} else if !in {
			newer++
		}
	}
	return n, newer, told, in, deferred
}

// StreakToldLocked says whether sc.runs[i], just recorded (wasOK false) or just turned failed from ok (wasOK true),
// makes a repeating task's runs in a row that did not go through streakLimit or more, with none of them told yet; t is
// that task then, n how many. The run is then marked told, so this is once per streak whatever order runs record in:
// the count can jump past streakLimit when a run recorded ok turns failed after a later one (#4785). A run that goes
// through ends the streak and with it the mark. The schedule is locked.
//
// Except for explicitly deferred alerts, only a streak that was below streakLimit before this run tells (#4881):
// one that was already over it was told, even
// when no run in it carries the mark — it was told before marks existed (#4670), or its marked run has fallen out of
// the maxRuns kept. Before this run the streak was n-1 for a new run; for one that turned failed it was the runs
// newer than it, which its ok had cut off from the older ones.
func StreakToldLocked(sc *Schedule, i int, wasOK bool) (t Task, n int, tell bool) {
	return recordStreakLocked(sc, i, wasOK, false)
}

// A quiet recovery can complete a streak. Remember an unsent alert only
// for this streak, keeping older histories with no marks quiet as before.
func recordStreakLocked(sc *Schedule, i int, wasOK, suppressed bool) (t Task, n int, tell bool) {
	r := sc.Runs[i]
	if r.Ended || r.Status == RunOK || !Counted(r) {
		return Task{}, 0, false
	}
	j := sc.IndexLocked(r.RefID)
	if j < 0 || sc.Tasks[j].Repeat == RepeatOnce || sc.Tasks[j].PageID != "" {
		return Task{}, 0, false
	}
	n, newer, told, in, deferred := runStreakState(sc.Runs, r.RefID, r.ID)
	before := n - 1
	if wasOK {
		before = newer
	}
	if !in || told || n < StreakLimit || before >= StreakLimit && !deferred {
		return Task{}, 0, false
	}
	if suppressed {
		sc.Runs[i].StreakDeferred = true
		return Task{}, 0, false
	}
	sc.Runs[i].StreakTold = true
	return sc.Tasks[j], n, true
}

// PushStreak tells the originating supervisor, leader, or main conversation that t has not gone through its last
// count runs (#4658): which task, how many, and the last run's reason. Owner-subscribed briefings (Facts/Report)
// and environments with no supervisor or main conversation keep pushing to the owner. Nothing repeats it until the
// task goes through once. It says whether it handled the notice: not into a muted conversation, where the run's own
// failure notice is all the user gets (#4785).
func (c *Component) PushStreak(t Task, count int, last ScheduleRun) bool {
	if t.PageID != "" {
		c.pages.StatusChanged(t.PageID)
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if last.SessionID != "" && c.host.Muted(last.MachineID, last.SessionID) {
		return false
	}
	l := c.host.Lang(ctx)
	name := t.LabelIn(l)
	why := textfmt.Clip(textfmt.OneLine(last.Error), 300)
	policyText := name + "\n" + why
	if why == "" {
		why = i18n.T(l, "assistant-schedule.streak_unknown")
	}
	title := i18n.T(l, "assistant-schedule.streak", i18n.Args{"name": name, "count": count})
	body := i18n.T(l, "assistant-schedule.streak_body", i18n.Args{"reason": why, "count": count})
	if !t.Facts && !t.Report {
		if to, ok := c.host.ScheduleFailureTarget(ctx, t); ok {
			text := fmt.Sprintf("%s (task=%s run=%s)\n%s", title, t.ID, last.ID, body)
			if _, kept := c.host.KeepNoticeLater(to, cardScheduleStreak, title, text); kept {
				c.host.Publish(ctx)
			}
			return true
		}
	}
	// the lock screen does not name a task whose push says something sensitive (sceneuse, scene 4)
	if c.host.ExitRedact(ctx, policyText, last.SessionID, t.Space) {
		name, _ = c.host.RedactedNotice(ctx, l, t.Space)
	}
	n := assistantwire.Notification{SessionID: last.SessionID, DeviceID: last.MachineID,
		Title: i18n.T(l, "assistant-schedule.streak", i18n.Args{"name": name, "count": count}),
		Body:  body}
	if last.MachineID != "" {
		if m, ok := c.host.Device(ctx, last.MachineID); ok {
			n.Subtitle = m.Name
		}
	}
	notifID := "ntf_" + randomHex(8)
	n.ID = notifID
	_ = c.pushRoutine(ctx, cardScheduleStreak, n, t.ID, name, last.ID, assistantwire.NotificationRunStatusFailed, t.Space, true) // the task's own space: "" is the main one
	return true
}
