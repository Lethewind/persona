package schedule

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type taskExecutor interface {
	runTaskOnce(Task, time.Time, time.Time, bool, bool, int, *scheduledDispatchTracker) taskAttemptResult
	finishFailure(taskAttemptResult) (proto.Session, error)
}

type dispatchKernel struct {
	state    *Schedule
	verify   func(context.Context, *scheduledDispatchTracker) error
	executor taskExecutor
	stopped  func() bool
	logf     func(string, ...any)
	retry    transientRetryConfig
	jitter   func(int64) int64
}

var errOccurrenceCancelled = errors.New("scheduled occurrence cancelled")

func (dispatch *scheduledDispatchTracker) check(ctx context.Context) error {
	if dispatch == nil || dispatch.authorize == nil {
		return nil
	}
	dispatch.blocked = dispatch.authorize(ctx)
	return dispatch.blocked
}

func (kernel dispatchKernel) permission(task Task, dispatch *scheduledDispatchTracker) func(context.Context) error {
	started := dispatch.occurrence
	if started.IsZero() {
		started = task.LastRun
	}
	return func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if kernel.stopped() {
			return context.Canceled
		}
		sc := kernel.state
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		index := sc.IndexLocked(task.ID)
		if index < 0 {
			return errOccurrenceCancelled
		}
		current := sc.Tasks[index]
		if current.hasModuleOwner() {
			return errOccurrenceCancelled
		}
		if !current.supportedMode() || current.Repeat != task.Repeat || !current.occurrenceStart(dispatch.calendarOccurrence).Equal(started) {
			return errOccurrenceCancelled
		}
		if dispatch.definition != "" && dispatch.definition != dispatchDefinition(current) {
			return errOccurrenceCancelled
		}
		if current.Repeat == RepeatOnce && current.Enabled || current.Repeat != RepeatOnce && !current.Enabled {
			return errOccurrenceCancelled
		}
		if dispatch.failed != nil && RetryCancelled(current, true, *dispatch.failed, sc.Runs, time.Now()) != "" {
			return errOccurrenceCancelled
		}
		return kernel.verify(ctx, dispatch)
	}
}

func (kernel dispatchKernel) run(t Task, due, now time.Time, manual, retried bool, initialAttempt int, dispatch *scheduledDispatchTracker) (proto.Session, error) {
	if !dispatch.occurrence.IsZero() || dispatch.failed != nil {
		dispatch.authorize = kernel.permission(t, dispatch)
	}
	attempt := initialAttempt
	legacyFinalRetry := retried && initialAttempt == 0
	for {
		res := kernel.executor.runTaskOnce(t, due, now, manual, retried || attempt > 0, attempt, dispatch)
		if dispatch.blocked != nil {
			return proto.Session{}, dispatch.blocked
		}
		if res.handled {
			return res.sess, res.err
		}
		toolStartup, toolReason := toolStartupPreDeliveryReason(res.err)
		maxRetries := kernel.retry.dispatchMaxRetries
		if toolStartup {
			maxRetries = kernel.retry.toolStartupMaxRetries()
		}
		canRetry := !manual && !res.unknown && !kernel.stopped() &&
			!legacyFinalRetry && maxRetries > 0 && attempt >= 0 && attempt < maxRetries &&
			isTransientPreDeliveryError(res.err)
		if !canRetry {
			if attempt > 0 {
				res.run.Retried = true
			}
			return kernel.executor.finishFailure(res)
		}
		nextAttempt := attempt + 1
		var delay time.Duration
		if toolStartup {
			delay = kernel.retry.toolStartupDelay(nextAttempt)
			kernel.logf("task %s pre-delivery tool startup failure (%d/%d, reason=%s), retrying in %s: %v",
				res.task.ID, nextAttempt, maxRetries, toolReason, delay.Round(time.Millisecond), res.err)
		} else {
			errText := ""
			if res.err != nil {
				errText = res.err.Error()
			}
			delay = kernel.retry.dispatchDelay(nextAttempt, errText, time.Now(), kernel.jitter)
			kernel.logf("task %s pre-delivery transient failure (%d/%d), retrying in %s: %v",
				res.task.ID, nextAttempt, maxRetries, delay.Round(time.Millisecond), res.err)
		}
		if err := kernel.state.waitRetry(dispatch.ctx, t.ID, delay, nil); err != nil {
			dispatch.blocked = err
			return proto.Session{}, transientCancelErr(dispatch.ctx, res.err)
		}
		if kernel.stopped() {
			dispatch.blocked = context.Canceled
			return proto.Session{}, dispatch.blocked
		}
		cur, ok := kernel.state.transientPreDeliveryStillDue(res.task.ID, now)
		if !ok {
			return proto.Session{}, res.err
		}
		if dispatch.authorize == nil {
			dispatch.authorize = kernel.permission(cur, dispatch)
		}
		t = cur
		attempt = nextAttempt
	}
}

// transientPreDeliveryStillDue verifies before a pre-delivery retry that the task still exists, remains eligible,
// and has not already been superseded by a newer run (such as a concurrent manual Run now).
func (sc *Schedule) transientPreDeliveryStillDue(taskID string, startedAt time.Time) (Task, bool) {
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	i := sc.IndexLocked(taskID)
	if i < 0 {
		return Task{}, false
	}
	cur := sc.Tasks[i]
	if cur.Repeat == RepeatOnce {
		if cur.Enabled && (!cur.LastRun.IsZero() || (!startedAt.IsZero() && cur.At.After(startedAt))) {
			return Task{}, false // re-armed one-off now belongs to RunDue
		}
	} else if !cur.Enabled {
		return Task{}, false
	}
	if !startedAt.IsZero() && cur.LastRun.After(startedAt) {
		return Task{}, false
	}
	for _, r := range slices.Backward(sc.Runs) {
		if r.RefID == cur.ID && !startedAt.IsZero() && r.At.After(startedAt) &&
			r.Status != RunSkipped && (r.SessionID != "" || r.DeliveryUnknown) {
			return Task{}, false
		}
	}
	return cur, true
}
