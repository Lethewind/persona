package schedule

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
)

type retryPersistence interface {
	releaseDelayedWait(context.Context, string, string, time.Time) (bool, error)
	RescheduleDelayedWait(context.Context, DelayedWait, time.Time, bool) (bool, error)
}

func (wait DelayedWait) backoff(ctx context.Context, store retryPersistence, next time.Time, persisted bool) (bool, error) {
	if wait.Claim != "" {
		return store.releaseDelayedWait(ctx, wait.ID, wait.Claim, next)
	}
	return store.RescheduleDelayedWait(ctx, wait, next, !persisted)
}

func (sc *Schedule) acceptTasks(tasks []Task) {
	sc.Tasks, sc.persistedTasks = tasks, cloneTasks(tasks)
	for waiter, id := range sc.retryWaiters {
		if sc.retryDisabled(id) {
			delete(sc.retryWaiters, waiter)
			close(waiter)
		}
	}
}

func (sc *Schedule) retryDisabled(id string) bool {
	index := sc.IndexLocked(id)
	if index < 0 {
		return sc.Loaded
	}
	t := sc.Tasks[index]
	// A retired module task never waits for a retry: its pending waits are cancelled.
	return sc.Loaded && (t.hasModuleOwner() || (!t.Enabled && t.Repeat != RepeatOnce))
}

func (sc *Schedule) waitRetry(ctx context.Context, id string, delay time.Duration, early <-chan struct{}) error {
	if delay <= 0 || ctx.Err() != nil {
		return ctx.Err()
	}
	sc.Mu.Lock()
	if sc.retryDisabled(id) {
		sc.Mu.Unlock()
		return errOccurrenceCancelled
	}
	if sc.retryWaiters == nil {
		sc.retryWaiters = make(map[chan struct{}]string)
	}
	disabled := make(chan struct{})
	sc.retryWaiters[disabled] = id
	sc.Mu.Unlock()
	defer func() {
		sc.Mu.Lock()
		delete(sc.retryWaiters, disabled)
		sc.Mu.Unlock()
	}()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-disabled:
		return errOccurrenceCancelled
	case <-early:
	case <-timer.C:
	}
	return ctx.Err()
}

// RetryCancelled is why the retry of failed, due at now, does not go ("" when it does). cur is the task now (found:
// false when it was deleted); runs is the history, newest last.
//   - Another run of the task went out after the failed one (a Run now, or its next time): it already ran again. A
//     run confirmed not started or skipped did nothing, so the retry still goes. A lost receipt is not that proof.
//   - A one-off is switched on again, whether its new time is ahead of now or already due. runDue owns every re-armed
//     one-off; an automatic retry racing an already-due re-arm would be a second send.
//   - A repeating task switched off. (A repeating task's next time is always ahead, so its time says nothing.)
func RetryCancelled(cur Task, found bool, failed ScheduleRun, runs []ScheduleRun, now time.Time) string {
	projected := make([]scheduledrun.RetryRun, len(runs))
	for i, r := range runs {
		projected[i] = scheduledrun.NewRetryRun(r.RefID, r.At, r.Status, r.SessionID, r.DeliveryUnknown)
	}
	return scheduledrun.RetryCancelled(
		scheduledrun.NewRetryTask(cur.ID, cur.At, cur.Enabled, cur.Repeat == RepeatOnce), found,
		scheduledrun.NewRetryRun(failed.RefID, failed.At, failed.Status, failed.SessionID, failed.DeliveryUnknown), projected, now)
}
