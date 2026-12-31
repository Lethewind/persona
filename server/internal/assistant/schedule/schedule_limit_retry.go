package schedule

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/limitwait"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ScheduledLimitRetry is everything watchScheduledRun's post-limit tail needs. RunOf is the unexported ScheduleRun.of
// field, kept separately so JSON recovery does not turn it into a different zero value.
type ScheduledLimitRetry struct {
	Run         ScheduleRun `json:"run"`
	RunOf       time.Time   `json:"run_of"`
	MachineName string      `json:"machine_name"`
	LimitTurn   time.Time   `json:"limit_turn"`
}

// RunScheduledLimitRetry waits at the persisted absolute deadline, validates the live schedule, then claims once.
// A crash after the claim never sends again: recovery rebuilds a recorded run's watcher or records an unknown outcome.
func (s *Component) RunScheduledLimitRetry(ctx context.Context, w DelayedWait, persisted bool) {
	retry := w.scheduledRetry()
	if retry == nil || !s.waitForRetry(ctx, retry.Run.RefID, w, persisted, nil) {
		return
	}
	durable := persisted || s.host.Store() != nil
	if durable && !persisted {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.PersistScheduledRetry(pctx, w)
		cancel()
		if err != nil {
			s.rearmScheduledWait(ctx, w, false, err)
			return
		}
		persisted = true
	}
	cur, due, err := s.scheduledLimitRetryDue(ctx, w)
	if err != nil {
		s.rearmScheduledWait(ctx, w, persisted, err)
		return
	}
	if !durable {
		if !due {
			return
		}
		s.DispatchScheduledLimitRetry(ctx, cur, w)
		return
	}
	if ctx.Err() != nil || s.host.IsStopping() {
		return
	}
	// A durable cancellation takes the same claim as a dispatch and revalidates under it. An unclaimed waiter must
	// never delete a wait another manager is about to claim.
	token := randomHex(16)
	claimed, ok, err := s.claimScheduledWait(ctx, w.ID, token, time.Now())
	if err != nil {
		s.rearmScheduledWait(ctx, w, true, err)
		return
	}
	if !ok {
		return
	}
	// Claiming can retry CAS while the owner edits the task or the conversation advances. Validate again after the
	// claim so the earlier due answer cannot authorize a stale dispatch.
	cur, due, err = s.scheduledLimitRetryDue(ctx, claimed)
	if err != nil {
		s.rearmScheduledWait(ctx, claimed, true, err)
		return
	}
	if !due {
		if err := s.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.host.Logf("cancel scheduled retry %s: %v", claimed.ID, err)
		}
		return
	}
	s.DispatchScheduledLimitRetry(ctx, cur, claimed)
}

// RetryStillDue reads the task as the schedule holds it now for the automatic retry of its failed run; false (and
// logged) when the retry does not go. The failure push sends the owner to the task, and what they did there wins
// (#5320): a Run now meanwhile already ran it (the retry ran it a second time: the mail, the message went twice), and
// a one-off moved to another time runs then (the retry ran it now, early, and it was then done).
func (c *Component) RetryStillDue(ctx context.Context, id string, failed ScheduleRun) (Task, bool) {
	cur, ok, _ := c.retryStillDueChecked(ctx, id, failed)
	return cur, ok
}

// retryStillDueChecked distinguishes cancellation from an unreadable schedule. A recovered wait may retry the latter;
// it must not mistake a database outage for the owner's cancellation.
func (c *Component) retryStillDueChecked(ctx context.Context, id string, failed ScheduleRun) (Task, bool, error) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		c.host.Logf("task %s retry: %v", id, err)
		return Task{}, false, err
	}
	var cur Task
	i := sc.IndexLocked(id)
	if i >= 0 {
		cur = sc.Tasks[i]
	}
	runs := slices.Clone(sc.Runs)
	sc.Mu.Unlock()
	if i >= 0 && cur.hasModuleOwner() {
		return Task{}, false, nil
	}
	now := time.Now()
	if c.retryNow != nil {
		now = c.retryNow()
	}
	if why := RetryCancelled(cur, i >= 0, failed, runs, now); why != "" {
		c.host.Logf("task %s: %s since its run failed; not retried", id, why)
		return Task{}, false, nil
	}
	if capped, _ := c.emptyHoldOf(ctx, cur, now); capped {
		// A consumed one-off is switched off, so RetryCancelled lets its retry go: the cap must stop it too (#26235).
		c.host.Logf("task %s: stopped after %d empty answers in a row; not retried", id, cur.EmptyAnswerFails)
		return Task{}, false, nil
	}
	return cur, true, nil
}

func (s *Component) scheduledLimitRetryDue(ctx context.Context, w DelayedWait) (Task, bool, error) {
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	retry := w.scheduledRetry()
	failed := retry.Run
	cur, ok, err := s.retryStillDueChecked(rctx, failed.RefID, failed)
	if err != nil || !ok {
		return Task{}, false, err
	}
	if w.Kind == DelayedOneOffRetry {
		if s.refusalStops(ctx, cur) {
			return Task{}, false, safetyrefusal.ErrWaits
		}
		return cur, true, nil
	}
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.host.Call(rctx, failed.MachineID, assistantwire.DeviceSessionGet, map[string]any{"session_id": failed.SessionID}, &res); err != nil {
		return Task{}, false, err
	}
	// The conversation may have gone on during the long wait. Replaying the task then could repeat work it already did.
	// A later row that only refused another immediate usage-limit turn without doing work is not progress: it often
	// comes from a queued message hitting the same exhausted limit while the retry waited, and cancelling here would
	// leave both the failed run and its conversation stopped after the reset.
	if res.OK {
		limitwait.DecorateLimit(&res.Session)
		movedOn := res.Session.Status == proto.StatusWorking ||
			(!s.host.SameTurn(res.Session, retry.LimitTurn) && !usagelimit.RefusedWithoutWork(res.Session))
		if movedOn {
			s.host.Logf("task %s run %s: its conversation went on before retry: not retried", failed.RefID, failed.ID)
			return Task{}, false, nil
		}
	}
	// An overdue wait can be restored before the first work tick has loaded the conversation's pending wake.
	if !s.host.LoadWork(rctx) {
		return Task{}, false, errors.New("session work unavailable")
	}
	if s.hasPendingTransientWake(failed.MachineID, failed.SessionID) {
		s.host.Logf("task %s run %s: transient recovery is pending on its conversation: not retried", failed.RefID, failed.ID)
		return Task{}, false, nil
	}
	return cur, true, nil
}

func (s *Component) DispatchScheduledLimitRetry(ctx context.Context, cur Task, w DelayedWait) {
	if ctx.Err() != nil || s.host.IsStopping() {
		s.retainBlockedWait(ctx, w, context.Canceled)
		return
	}
	s.sched.startInflight()
	defer s.sched.endInflight()
	failed := w.scheduledRetry().Run
	startedAt := time.Now()
	due := startedAt
	if (cur.Facts || cur.Report) && !failed.Due.IsZero() {
		due = failed.Due // one scheduled occurrence keeps its identity across the automatic retry
	}
	tracker := &scheduledDispatchTracker{ctx: ctx, failed: &failed}
	if w.Claim != "" {
		d := &ScheduledRunDispatch{
			TaskID: cur.ID, Kind: cur.Kind(), Repeat: cur.Repeat, Title: cur.Label(), Due: due.UTC(), StartedAt: startedAt.UTC(),
			MachineID: cur.MachineID, SessionID: cur.SessionID, Space: cur.Space, Push: cur.Push, DispatchPush: freezePushMode(cur.Push), Facts: cur.Facts, Report: cur.Report, PageID: cur.PageID,
		}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		marked, err := s.MarkScheduledRetryDispatching(pctx, w.ID, w.Claim, d)
		cancel()
		if err != nil {
			s.host.Logf("persist scheduled retry dispatch %s: %v", w.ID, err)
			s.rearmScheduledWait(ctx, w, true, err)
			return
		}
		if !marked {
			return
		}
		tracker.waitID, tracker.token = w.ID, w.Claim
	}
	if ctx.Err() != nil || s.host.IsStopping() {
		s.retainBlockedWait(ctx, w, context.Canceled)
		return
	}
	if _, err := s.runTaskTracked(cur, due, startedAt, false, true, tracker); err != nil {
		s.host.Logf("task %s retry: %v", failed.RefID, err)
	}
	if s.retainBlockedWait(ctx, w, tracker.blocked) {
		return
	}
	if tracker.busyDeferred && w.Claim != "" { // another message took the owner's Resume updates: the retry waits for its turn
		s.rearmScheduledWait(ctx, w, true, tracker.busyErr)
		return
	}
	// A delivered retry owns this wait until watchScheduledRun settles it. Only a run that returned without a watcher
	// (a confirmed pre-delivery failure or an already-recorded unknown send) completes it here.
	if tracker.waitID != "" && !tracker.watching {
		if err := s.CompleteDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
			s.host.Logf("finish scheduled retry %s: %v", w.ID, err)
		}
	}
}

func findScheduledRetryRun(runs []ScheduleRun, d *ScheduledRunDispatch) (ScheduleRun, bool) {
	if d == nil {
		return ScheduleRun{}, false
	}
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if scheduledrun.RetryRunMatches(d.TaskID, d.Due, d.StartedAt, r.RefID, r.Due, r.At, r.Retried, r.Manual) {
			return r, true
		}
	}
	return ScheduleRun{}, false
}

// recoverClaimedScheduledRetry upgrades a retry whose run was recorded before a crash to a durable watch. If no retry
// run exists, delivery remains unknown and the original conservative recovery applies; neither path sends again.
func (s *Component) recoverClaimedScheduledRetry(ctx context.Context, w DelayedWait) bool {
	if d := w.Dispatch; d != nil {
		sc, err := s.LockedSchedule(ctx)
		if err != nil {
			s.host.Logf("recover claimed scheduled retry %s: %v", w.ID, err)
			return false
		}
		existing, foundRun := findScheduledRetryRun(sc.Runs, d)
		sc.Mu.Unlock()
		if foundRun {
			if existing.Status == RunOK && existing.MachineID != "" && existing.SessionID != "" {
				existing.Of = d.StartedAt
				machineName := ""
				if m, ok := s.host.Device(ctx, existing.MachineID); ok {
					machineName = m.Name
				}
				updated, upgraded, err := s.upgradeClaimedScheduledDispatchToWatching(ctx, w.ID, w.Claim, existing, machineName)
				if err != nil {
					s.host.Logf("upgrade scheduled retry %s to watching: %v", w.ID, err)
					return false
				}
				if !upgraded {
					return true
				}
				return s.recoverScheduledDispatchWatch(ctx, updated)
			}
			if err := s.CompleteDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
				s.host.Logf("clear already-recorded scheduled retry %s: %v", w.ID, err)
				return false
			}
			return true
		}
	}
	found, err := s.markScheduledRetryUnknown(ctx, w.ID, w.Claim)
	if err != nil {
		s.host.Logf("recover scheduled retry %s: %v", w.ID, err)
		return false
	}
	if found && !s.recoverScheduledLimitRetry(ctx, w) {
		return false
	}
	return true
}

// recoverScheduledLimitRetry records the conservative outcome before using the ordinary failure-notification path.
// The original failed run may have been retried or not; without a receiver idempotency contract, sending again is not safe.
func (s *Component) recoverScheduledLimitRetry(ctx context.Context, w DelayedWait) bool {
	retry := w.scheduledRetry()
	if retry == nil {
		return true
	}
	run := retry.Run
	run.Of = retry.RunOf
	run.DeliveryUnknown = true
	run.Phase = assistantwire.ScheduleUnconfirmed
	body := i18n.T(s.host.Lang(ctx), "assistant-schedule.retry_unknown")
	streak, err := s.UpdateRunResultMissing(run, RunFailed, body, true)
	if err != nil {
		s.host.Logf("record recovered scheduled retry %s: %v", w.ID, err)
		return false
	}
	name := run.RefID
	space, text := "", "" // a task gone is named by its id, which says nothing
	spaceKnown := false   // and is of no space we know
	if sc, err := s.LockedSchedule(ctx); err == nil {
		if i := sc.IndexLocked(run.RefID); i >= 0 {
			t := sc.Tasks[i]
			name = t.LabelIn(s.host.Lang(ctx))
			space, text, spaceKnown = t.Space, name, true
		}
		sc.Mu.Unlock()
	}
	if !streak {
		// the lock screen does not name a task whose name says something sensitive (sceneuse, scene 4)
		if s.host.ExitRedact(ctx, text, run.SessionID, space) {
			name, _ = s.host.RedactedNotice(ctx, s.host.Lang(ctx), space)
		}
		retryTitle := i18n.T(s.host.Lang(ctx), "assistant-schedule.run_unconfirmed", i18n.Args{"name": name})
		notifID := "ntf_" + randomHex(8)
		_ = s.pushRoutine(ctx, cardScheduleLimitRetry, assistantwire.Notification{ID: notifID, Subtitle: retry.MachineName, DeviceID: run.MachineID, SessionID: run.SessionID,
			Title: retryTitle, Body: body}, run.RefID, name, run.ID, "", space, spaceKnown)
	}
	if err := s.finishUnknownScheduledRetry(context.Background(), w.ID, w.Claim); err != nil {
		s.host.Logf("finish recovered scheduled retry %s: %v", w.ID, err)
		return false
	}
	return true
}
