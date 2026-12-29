package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/proto"
)

const reconnectConfirmMaxRetries = 5

func (s *Service) scheduleReconnectEndRecheck(ctx context.Context, machine, todo string, row proto.Session, batch []proto.Session, connAt, at time.Time) {
	w := s.newReceiptRecheck(ctx, machine, row.SessionID, at)
	if w.Receipt.TodoID != todo {
		return // no longer the batch's task's: nothing of todo's to look at again
	}
	w.Receipt.ReconnectConfirm = true
	w.Receipt.ConnAt = connAt
	w.Receipt.RowStatus, w.Receipt.RowRev, w.Receipt.RowUpdatedAt = row.Status, row.Rev, row.UpdatedAt
	for _, m := range batch {
		w.Receipt.AddReconnectBatchMember(m.SessionID, m.Status, m.Rev, m.UpdatedAt)
	}
	if selected, persisted, arm := persistReceiptRecheck(ctx, s, w, "persist reconnect end recheck"); arm {
		s.armReceiptRecheck(selected, persisted)
	}
}

func persistReceiptRecheck(ctx context.Context, s *Service, w schedule.DelayedWait, label string) (schedule.DelayedWait, bool, bool) {
	j := &s.tasks.turns.judging
	return s.schedule().GatedReceipts(j.Write).PersistOrFallback(ctx, w, s.store() != nil, j.Stopped, j.Detach, j.StoppedErr, s.logf, label)
}

func (s *Service) runReconnectEndRecheck(ctx context.Context, w schedule.DelayedWait) (retry bool) {
	rec := w.Receipt
	if rec == nil {
		return false
	}
	machine, connAt := rec.MachineID, rec.ConnAt
	if s.devs != nil && !connAt.IsZero() && !s.devs.ConnectedAt(machine).Equal(connAt) {
		return false
	}
	if s.devs != nil {
		if sum, ok := s.devs.Summary(machine); !ok || !sum.Reachable {
			return false // connection connAt is dead; a future reconnect establishes a new connection and handles it
		}
	}
	if !s.machineFresh(machine) {
		return true
	}
	n, now := max(rec.ReconnectBatchCount(), 1), time.Now()
	rows := make([]proto.Session, 0, n)
	for i := range n {
		sid, rev, uat := rec.SessionID, rec.RowRev, rec.RowUpdatedAt
		if rec.ReconnectBatchCount() > 0 {
			sid, _, rev, uat = rec.ReconnectBatchAt(i)
		}
		row, presence, err := s.sessionState(ctx, machine, sid)
		if presence == sessionPresenceUnknown || err != nil && presence != sessionPresenceMissing {
			return true
		}
		if presence != sessionPresencePresent || row.Status == proto.StatusWorking ||
			taskapp.SessionSettleVeto(row, now) || taskapp.SessionPendingWorkVeto(row) || s.queuedFor(row.SessionID) > 0 ||
			!taskapp.ReconnectRowUnchanged(row, rev, uat) {
			return false
		}
		rows = append(rows, row)
	}
	rep, retry, ok := s.verifyReconnectRows(ctx, machine, rec.TodoID, connAt, rows, false)
	if !ok {
		return retry
	}
	// A durable task retry has no live supervision observation. Never inherit a later round.
	ctx = context.WithValue(ctx, endObservationKey{}, endObservation{at: now, machine: machine})
	s.turnEndSeen(ctx, machine, rep, now, s.inOrder)
	return false
}

// verifyReconnectRows checks that every row in a reconnect batch of task todo has a readable, closed, non-awaiting
// transcript on connection connAt (an interrupted one only once another link of its task stands for its round:
// roundbind.RoundProofs) and, each row still todo's, picks the representative session. On read failure it returns
// retry=true (and when scheduleOnReadFail is true, persists a batch ReconnectConfirm recheck).
func (s *Service) verifyReconnectRows(ctx context.Context, machine, todo string, connAt time.Time, rows []proto.Session, scheduleOnReadFail bool) (rep proto.Session, retry, ok bool) {
	gen, curConn := s.machineProofEpoch(machine)
	if !connAt.IsZero() && !curConn.Equal(connAt) || len(rows) == 0 {
		return proto.Session{}, false, false
	}
	ends, interrupted, prev := map[string]string{}, map[string]bool{}, s.fleetPrevious(machine)
	for _, row := range rows {
		items, read := s.lastTurnItems(ctx, machine, row.SessionID)
		if !read {
			if scheduleOnReadFail {
				s.scheduleReconnectEndRecheck(ctx, machine, todo, row, rows, curConn, time.Now().Add(receiptRetryAfter))
			}
			return proto.Session{}, true, false
		}
		if s.devs != nil && !connAt.IsZero() && !s.devs.ConnectedAt(machine).Equal(connAt) {
			return proto.Session{}, false, false
		}
		_, closed := turnEndForSession(row, items)
		ends[row.SessionID], interrupted[row.SessionID] = roundbind.RoundEnd(items), closed && taskapp.TurnEndInterrupted(items)
		if p, present := prev[row.SessionID]; !closed || taskTurnAwaitingAnswer(items) || !present && scheduleOnReadFail || present && p.Status == proto.StatusWorking {
			return proto.Session{}, false, false
		}
	}
	t, _ := s.taskOf(ctx, machine, rows[0].SessionID)
	p := roundbind.NewRoundProofs(rows, s.roundLink(ctx, t), func(c proto.Session) (bool, bool, string) {
		return !interrupted[c.SessionID], interrupted[c.SessionID], ends[c.SessionID]
	})
	for _, row := range rows {
		aborted := interrupted[row.SessionID]
		if aborted && !p.Releasable(row) {
			return proto.Session{}, false, false
		}
		if aborted || taskapp.ProvenStoppedRow(row) || row.Status == proto.StatusUnknown {
			s.noteProofRowAt(row, curConn, gen, aborted, ends[row.SessionID])
		}
	}
	if p.Holds(rows) { // the task's links outside the batch, on any computer, as listed and proven now, may stand for it
		raw := s.taskAgentsIn(ctx, t, machineSessions{})
		all := roundbind.WithRows(rows, currentTaskAgents(raw, supersededAgents(t, raw)))
		if _, q := s.proveStoppedRound(ctx, t, all); q.Holds(rows) {
			return proto.Session{}, false, false
		}
	}
	for _, row := range rows {
		if o, linked := s.taskOf(ctx, machine, row.SessionID); !linked || o.ID != todo {
			return proto.Session{}, false, false // linked to no task, or another, since the batch was made: no end of todo's
		}
	}
	rep, ok = roundbind.SelectRankedSession(rows, p.Rank)
	return rep, false, ok
}

func (s *Service) newReceiptRecheck(ctx context.Context, machine, sid string, at time.Time) schedule.DelayedWait {
	r := schedule.ReceiptRecheckFor(machine, sid)
	if t, ok := s.taskOf(ctx, machine, sid); ok {
		for _, a := range t.Agents {
			if a.MachineID == machine && a.SessionID == sid && a.ReleasedAt == nil && a.DismissedAt == nil {
				r.TodoID, r.LinkedAt = t.ID, a.LinkedAt
				if t.ReopenedAt != nil {
					reopened := *t.ReopenedAt
					r.ReopenedAt = &reopened
				}
				break
			}
		}
	}
	return schedule.DelayedWait{ID: scheduledrun.ReceiptWaitID(machine, sid, at), Kind: schedule.DelayedReceiptRecheck, At: at, Receipt: r}
}

// armReceiptRecheck retains the existing earliest-deadline map semantics. Superseded persisted timers lose their
// claim, so replacing the map value cannot make a later look run ahead of the earliest one.
func (s *Service) armReceiptRecheck(w schedule.DelayedWait, persisted bool) {
	if w.Receipt == nil {
		return
	}
	ref := SessionRef{MachineID: w.Receipt.MachineID, SessionID: w.Receipt.SessionID}
	s.tasks.mu.Lock()
	if s.tasks.limitLooks == nil {
		s.tasks.limitLooks = map[SessionRef]time.Time{}
	}
	if pending, ok := s.tasks.limitLooks[ref]; ok && !pending.After(w.At) && !w.Replace {
		s.tasks.mu.Unlock()
		return
	}
	s.tasks.limitLooks[ref] = w.At
	s.tasks.mu.Unlock()
	s.afterReceiptRecheck(time.Until(w.At), func(ctx context.Context) {
		s.tasks.mu.Lock()
		if s.tasks.limitLooks[ref].Equal(w.At) {
			delete(s.tasks.limitLooks, ref)
		}
		s.tasks.mu.Unlock()
		s.runReceiptRecheck(ctx, w, persisted)
	})
}

func (s *Service) afterReceiptRecheck(d time.Duration, fn func(context.Context)) {
	s.tasks.rechecks.After(d, func() (context.Context, func()) { return s.tasks.turns.judging.Ctx(s.runCtx()) }, fn)
}

// stopReceiptRechecks stops the receipt rechecks and the settle timers for good (stopTaskTimers) and waits for those
// under way.
func (s *Service) stopReceiptRechecks() {
	stopTaskTimers(s)
	waitTaskTimers(s)
	s.supervise.reportLines.Stop() // the paced summaries waiting for their window (report_line.go)
}

// waitTaskTimers waits for the receipt rechecks, settle timers and report timers under way once stopTaskTimers disarmed them.
func waitTaskTimers(s *Service) {
	s.tasks.rechecks.Wait()
	s.tasks.settle.Wait() // none before stopTaskSettleTimers disarmed them (taskapp.SettleTimers.Wait)
	s.reports.timer.Wait()
}

// stopTaskTimers stops the receipt rechecks, settle timers and report timers for good, waiting for none: none fires
// after it, and those under way see their contexts end (stopTasks).
func stopTaskTimers(s *Service) {
	s.tasks.rechecks.Stop()
	s.stopTaskSettleTimers()
	s.reports.timer.Stop()
	s.reports.mu.Lock()
	pending := len(s.reports.pending)
	s.reports.pending = nil
	s.reports.mu.Unlock()
	if pending > 0 {
		s.logf("bots: report: stopped with %d report(s) pending (dropped)", pending)
	}
}

func (s *Service) runReceiptRecheck(ctx context.Context, w schedule.DelayedWait, persisted bool) {
	if ctx.Err() != nil || w.Receipt == nil {
		return
	}
	if !persisted {
		if w.Receipt.ReconnectConfirm {
			if s.runReconnectEndRecheck(ctx, w) && w.Receipt.RetryCount < reconnectConfirmMaxRetries {
				delay := taskapp.ReconnectBackoff(w.Receipt.RetryCount, receiptRetryAfter, turnRetryMost)
				w.Receipt.RetryCount++
				w.At, w.Replace = time.Now().Add(delay), true
				s.armReceiptRecheck(w, false)
			}
			return
		}
		s.taskTurnEnded(ctx, w.Receipt.MachineID, w.Receipt.SessionID)
		return
	}
	token := randomHex(16)
	claimed, ok, err := s.schedule().GatedReceipts(s.tasks.turns.judging.Write).Claim(ctx, w.ID, token, time.Now())
	if err != nil {
		if !s.tasks.turns.judging.StoppedErr(err) {
			s.rearmReceiptRecheckAfterClaimError(ctx, w, err)
		}
		return
	}
	if !ok {
		return
	}
	current, err := s.receiptRecheckCurrent(ctx, claimed)
	if err != nil {
		s.retryClaimedReceiptRecheck(ctx, claimed, token)
		return
	}
	if !current {
		s.completeReceiptRecheck(ctx, claimed, token)
		return
	}
	if claimed.Receipt.ReconnectConfirm {
		retry := s.runReconnectEndRecheck(ctx, claimed)
		if ctx.Err() != nil {
			return
		}
		if retry && claimed.Receipt.RetryCount < reconnectConfirmMaxRetries {
			delay := taskapp.ReconnectBackoff(claimed.Receipt.RetryCount, receiptRetryAfter, turnRetryMost)
			s.retryClaimedReceiptRecheckAfter(ctx, claimed, token, delay)
			return
		}
		s.completeReceiptRecheck(ctx, claimed, token)
		return
	}
	outcome, unreachable := s.taskTurnEndedOutcome(ctx, claimed.Receipt.MachineID, claimed.Receipt.SessionID)
	if ctx.Err() != nil {
		return
	}
	if outcome == settleLater && unreachable {
		s.retryClaimedReceiptRecheck(ctx, claimed, token)
		return
	}
	s.completeReceiptRecheck(ctx, claimed, token)
}

func (s *Service) receiptRecheckCurrent(ctx context.Context, w schedule.DelayedWait) (bool, error) {
	r := w.Receipt
	if r == nil || r.TodoID == "" {
		return true, nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	t, ok := s.taskOf(ctx, r.MachineID, r.SessionID)
	if !ok || t.ID != r.TodoID || !taskapp.SameOptionalTime(t.ReopenedAt, r.ReopenedAt) {
		return false, nil
	}
	for _, a := range t.Agents {
		if a.MachineID == r.MachineID && a.SessionID == r.SessionID && a.ReleasedAt == nil && a.DismissedAt == nil {
			return a.LinkedAt.Truncate(time.Microsecond).Equal(r.LinkedAt.Truncate(time.Microsecond)), nil
		}
	}
	return false, nil
}

var sameOptionalTime = taskapp.SameOptionalTime

func (s *Service) rearmReceiptRecheckAfterClaimError(ctx context.Context, w schedule.DelayedWait, why error) {
	if ctx.Err() != nil {
		return
	}
	s.logf("claim receipt recheck %s: %v", w.ID, why)
	nextAt := schedule.DelayedWaitRetryAt()
	rescheduled, err := s.schedule().GatedReceipts(s.tasks.turns.judging.Write).Reschedule(ctx, w, nextAt, false)
	if err != nil {
		if !s.tasks.turns.judging.StoppedErr(err) {
			s.logf("rearm receipt recheck %s: %v", w.ID, err)
			s.afterReceiptRecheck(s.schedule().RecoveryDelay(), func(ctx context.Context) { s.rearmReceiptRecheckAfterClaimError(ctx, w, why) })
		}
		return
	}
	if rescheduled {
		// The failed callback may already have removed or replaced its map entry. Persist first, then force the new
		// timer past any older entry so this recheck cannot disappear until the next manager restart.
		w.At, w.Replace = nextAt, true
		s.armReceiptRecheck(w, true)
	}
}

func (s *Service) retryClaimedReceiptRecheck(ctx context.Context, w schedule.DelayedWait, token string) {
	s.retryClaimedReceiptRecheckAfter(ctx, w, token, receiptRetryAfter)
}

func (s *Service) retryClaimedReceiptRecheckAfter(ctx context.Context, w schedule.DelayedWait, token string, delay time.Duration) {
	if ctx.Err() != nil {
		return
	}
	nextAt := time.Now().Add(delay)
	released, err := s.schedule().GatedReceipts(s.tasks.turns.judging.Write).Release(ctx, w, token, nextAt)
	if err != nil {
		if !s.tasks.turns.judging.StoppedErr(err) {
			s.logf("retain receipt recheck %s: %v", w.ID, err)
			// This manager still owns the claim. Retry the release instead of arming a second local callback or
			// leaving the claimed row stranded until an unrelated restart.
			s.afterReceiptRecheck(s.schedule().RecoveryDelay(), func(ctx context.Context) { s.retryClaimedReceiptRecheckAfter(ctx, w, token, delay) })
		}
		return
	}
	if released {
		w.Claim, w.At = "", nextAt
		if w.Receipt != nil {
			w.Receipt.RetryCount++
		}
		s.armReceiptRecheck(w, true)
	}
}

// completeReceiptRecheck writes through the gate of task supervision's writes, on the recheck's context: stopped for
// good, the claim is left to the next service's recovery.
func (s *Service) completeReceiptRecheck(ctx context.Context, w schedule.DelayedWait, token string) {
	s.tasks.turns.judging.LogErr(s.schedule().GatedReceipts(s.tasks.turns.judging.Write).Complete(ctx, w.ID, token), s.logf, "finish receipt recheck %s: %v", w.ID)
}
