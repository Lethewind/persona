package schedule

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type Briefing interface {
	Prepare(ctx context.Context, task *Task, at time.Time, skipIfQuiet func() bool) (skipped bool)
	InputsQuiet(ctx context.Context, task Task, at time.Time) bool
	Sent(run ScheduleRun, task Task)
	Reached(session string)
	NotStarted(ctx context.Context, task Task, run ScheduleRun, retry bool)
	Fallback(ctx context.Context, run ScheduleRun, task Task, device assistantwire.Device)
}

// routineFactsTimeout bounds briefing and routine fact preparation so a slow fact
// source cannot exhaust the dispatch context needed for execution checks and delivery.
var routineFactsTimeout = 30 * time.Second

func (c *Component) prepareRoutineFacts(ctx context.Context, task *Task, at time.Time, skip func() bool) bool {
	if c.briefing == nil || !task.isBriefing() {
		return false
	}
	factsCtx, cancel := context.WithTimeout(ctx, routineFactsTimeout)
	defer cancel()
	return c.briefing.Prepare(factsCtx, task, at, skip)
}

func (task Task) isBriefing() bool {
	return (task.Facts || task.Report) && task.PageID == ""
}

func (task Task) briefingSlot(now time.Time, loc *time.Location) time.Time {
	if !task.Enabled || !task.Until.IsZero() && !now.Before(task.Until) {
		return time.Time{}
	}
	window := task.catchUpWindow()
	due := task.Next(now.Add(-window), loc)
	if due.IsZero() || due.After(now) {
		return time.Time{}
	}
	if task.Repeat == RepeatCron {
		for next := task.Next(due, loc); !next.IsZero() && !next.After(now); next = task.Next(due, loc) {
			due = next
		}
	}
	if (task.Repeat == RepeatDaily || task.Repeat == RepeatCron) && (!due.After(task.ArmedAt) || !task.withinCatchUp(due, now)) {
		return time.Time{}
	}
	if task.skipMatches(loc) && due.Equal(task.SkipNextAt) {
		return time.Time{}
	}
	return due.UTC()
}

func (sc *Schedule) manualBriefing(task Task, now time.Time, loc *time.Location) (time.Time, proto.Session, error) {
	slot := task.briefingSlot(now, loc)
	window := task.catchUpWindow()
	for _, run := range slices.Backward(sc.Runs) {
		if run.RefID != task.ID || run.Due.IsZero() || run.Due.Before(task.ArmedAt) {
			continue
		}
		if slot.IsZero() && (!run.Manual || !run.Due.Equal(run.Of)) && !now.Before(run.Due) && now.Sub(run.Due) < window {
			slot = run.Due.UTC()
		}
		if !run.Due.Equal(slot) && !run.Due.Equal(now) {
			continue
		}
		if run.Status == RunSkipped {
			return time.Time{}, proto.Session{}, nil
		}
		if run.Status == RunOK && run.SessionID != "" {
			return slot, proto.Session{MachineID: run.MachineID, SessionID: run.SessionID}, nil
		}
		return slot, proto.Session{}, ErrTaskBusy
	}
	pending := slot.IsZero() && task.StatusRun.Before(task.LastRun) && !now.Before(task.LastRun) && now.Sub(task.LastRun) < window
	if pending || (!slot.IsZero() && !task.LastRun.Before(slot)) || task.LastRun.Equal(now) {
		return slot, proto.Session{}, ErrTaskBusy
	}
	if slot.IsZero() && task.Enabled && (task.Until.IsZero() || now.Before(task.Until)) {
		slot = now.UTC()
	}
	return slot, proto.Session{}, nil
}

// MorningFactsDue says whether the morning routine with facts on is enabled, daily, has a valid HH:MM time and
// runs on weekday (1 = Monday … 7 = Sunday).
func (c *Component) MorningFactsDue(ctx context.Context, weekday int) bool {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	defer sc.Mu.Unlock()
	for _, t := range sc.Tasks {
		if t.ID == "morning" && t.Enabled && t.Repeat == RepeatDaily && t.Facts && Hhmm.MatchString(t.Time) &&
			(len(t.Weekdays) == 0 || slices.Contains(t.Weekdays, weekday)) {
			return true
		}
	}
	return false
}

// EveningClock returns the evening routine's time even when it is off, so all-day recordings can recap 30 minutes
// earlier. An unavailable schedule or a missing valid routine returns (-1, -1), which the caller takes as 21:30.
func (c *Component) EveningClock(ctx context.Context) (int, int) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return -1, -1
	}
	defer sc.Mu.Unlock()
	for _, t := range sc.Tasks {
		if t.ID != "evening" {
			continue
		}
		if m := Hhmm.FindStringSubmatch(t.Time); m != nil {
			hh, _ := strconv.Atoi(m[1])
			mm, _ := strconv.Atoi(m[2])
			return hh, mm
		}
	}
	return -1, -1
}

// ClaimFallbackReceipt reserves the send. The timestamp alone cannot prove
// delivery because the process can exit before the channel replies.
func (c *Component) ClaimFallbackReceipt(ctx context.Context, key string) bool {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		c.host.Logf("briefing key=%q receipt=not_submitted: %v", key, err)
		return false
	}
	defer sc.Mu.Unlock()
	store := c.store()
	if _, ok := sc.BriefFallbacks[key]; ok {
		c.host.Logf("briefing key=%q receipt=existing action=suppressed", key)
		return false
	}
	if sc.writerEpoch != writerEpoch(store) {
		c.host.Logf("briefing key=%q receipt=not_submitted: stale writer", key)
		return false
	}
	if store == nil && strings.HasPrefix(key, "sent:") {
		return true
	}
	now := time.Now().UTC()
	next := maps.Clone(sc.BriefFallbacks)
	if next == nil {
		next = map[string]time.Time{}
	}
	next[key] = now
	if store != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if cas, ok := store.(settingRevisionCAS); ok {
			cur := next
			for range maxSettingCASAttempts {
				newRev, saved, err := cas.CompareSettingRevision(wctx, BriefFallbacksKey, sc.FallbacksRev, cur)
				if err != nil {
					c.host.ObserveStoreWriteErr(err)
					c.host.Logf("briefing key=%q receipt=unknown action=withheld: %v", key, err)
					return false
				}
				if saved {
					sc.FallbacksRev = newRev
					sc.BriefFallbacks = cur
					c.host.Logf("briefing key=%q receipt=committed delivery=unknown", key)
					return true
				}
				var fresh map[string]time.Time
				freshRev, _, err := cas.SettingWithRevision(wctx, BriefFallbacksKey, &fresh)
				if err != nil {
					c.host.Logf("briefing key=%q receipt=unknown action=withheld: reload after conflict: %v", key, err)
					return false
				}
				if fresh == nil {
					fresh = map[string]time.Time{}
				}
				sc.BriefFallbacks, sc.FallbacksRev = fresh, freshRev
				if _, exists := fresh[key]; exists {
					c.host.Logf("briefing key=%q receipt=existing action=suppressed", key)
					return false
				}
				cur = maps.Clone(fresh)
				cur[key] = now
			}
			c.host.Logf("briefing key=%q receipt=not_submitted: %v", key, ErrScheduleCASConflict)
			return false
		}
		if err := store.PutSetting(wctx, BriefFallbacksKey, next); err != nil {
			c.host.ObserveStoreWriteErr(err)
			c.host.Logf("briefing key=%q receipt=unknown action=withheld: %v", key, err)
			return false
		}
		c.host.Logf("briefing key=%q receipt=committed delivery=unknown", key)
	}
	sc.BriefFallbacks = next
	return true
}

// RetryNotStarted schedules the automatic one-shot retry for a failed Facts/Report routine start.
func (c *Component) RetryNotStarted(taskID string, failed modapi.BriefScheduleRun) {
	sc, err := c.LockedSchedule(c.host.RunCtx())
	if err != nil {
		return
	}
	index := slices.IndexFunc(sc.Runs, func(run ScheduleRun) bool { return run.ID == failed.ID && run.RefID == taskID })
	if index < 0 {
		sc.Mu.Unlock()
		return
	}
	run := sc.Runs[index]
	sc.Mu.Unlock()
	if !run.Manual && !run.Retried && !run.DeliveryUnknown && run.Status == RunFailed {
		c.scheduleNotStartedRetry(run)
	}
}

// TaskSpace returns the space of scheduled task id ("" for main) and whether the task exists.
func (c *Component) TaskSpace(ctx context.Context, id string) (string, bool) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return "", false
	}
	defer sc.Mu.Unlock()
	if i := sc.IndexLocked(id); i >= 0 {
		return sc.Tasks[i].Space, true
	}
	return "", false
}
