package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// taskDoneDeferredRetries is how many judgment passes the supervision sweep makes after the initial pass (which already
// has one inline retry). With the 30-second sweep and taskapp.TurnRetryBackoff's 1m/2m backoff, exhaustion takes about four minutes.
// Four retries absorb short provider and parse failures without leaving a stopped task pending indefinitely or letting
// one turn generate unbounded model calls during a longer outage.
const taskDoneDeferredRetries = 4

var errTaskDoneJudgeExhausted = errors.New("judgment service failed")

const taskDoneRecoveryInterval = 15 * time.Minute

func (s *Service) retryFailedTaskJudgment(ctx context.Context, t Todo, e taskTurn, row proto.Session) {
	if !s.failedJudgmentCurrent(ctx, t, e) {
		return
	}
	items, read := s.lastTurnItems(ctx, row.MachineID, row.SessionID)
	end, closed := turnEndForSession(row, items)
	if !read || !(closed && (e.of(row, end) || e.sameUnnamed(row, items, end)) ||
		!closed && e.Key == "" && e.sameRow(row)) {
		s.deferFailedJudgmentProbe(ctx, t.ID, e.Judged)
		return
	}
	s.autoFinishTaskMode(t, e.Work, true, false, &e)
}

func (s *Service) failedJudgmentCurrent(ctx context.Context, t Todo, expected taskTurn) bool {
	if !s.judgmentRunCurrent(ctx, t.ID, expected.Judged.Run) {
		return false
	}
	current, ok := s.todoNow(t.ID)
	if !ok || current.Supervision == nil || current.DoneAt != nil ||
		current.Phase == assistantwire.TaskPhaseWaiting || !sameTaskRuntime(t, current) ||
		current.Supervision.Supervisor != t.Supervision.Supervisor {
		return false
	}
	var linked bool
	for _, a := range current.Agents {
		if !a.active() {
			continue
		}
		if a.LinkedAt.After(expected.Judged.At) {
			return false
		}
		linked = linked || a.MachineID == expected.Machine && a.SessionID == expected.Session
	}
	if !linked {
		return false
	}
	switch current.Supervision.state(current) {
	case "", reviewRework:
	default:
		return false
	}
	for _, review := range current.Supervision.Reviews {
		if !review.At.Before(expected.Judged.At) {
			return false
		}
	}
	turn, ok := s.turnOf(ctx, t.ID)
	return ok && turn.Judged == expected.Judged && turn.Work.Equal(expected.Work) &&
		turn.Machine == expected.Machine && turn.Session == expected.Session && turn.Key == expected.Key
}

func (s *Service) completionFallbackReport(ctx context.Context, t Todo, work time.Time) (string, []string) {
	v := t.Supervision
	if v.UpdatedAt.After(work) {
		work = v.UpdatedAt
	}
	if t.ReopenedAt != nil && t.ReopenedAt.After(work) {
		work = *t.ReopenedAt
	}
	if p := v.Progress; p != nil && !p.At.Before(work) {
		if p.Kind != upReportDone {
			return "", nil
		}
		if p.Detail != "" {
			return p.Detail, slices.Clone(p.Evidence)
		}
		return p.Text, slices.Clone(p.Evidence)
	}
	items, err := s.rawFeed(ctx, v.Supervisor, work)
	if err != nil {
		return "", nil
	}
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.Kind != feedReport || item.Ref != t.ID {
			continue
		}
		var report reportBody
		if json.Unmarshal(item.Body, &report) == nil && report.Kind == upReportDone {
			return report.Text, report.Evidence
		}
		break
	}
	return "", nil
}

// A failed probe keeps the original fallback and moves only the next attempt. Stopped for good (stopTasks), nothing is
// moved: the next service probes it.
func (s *Service) deferFailedJudgmentProbe(ctx context.Context, id string, expected *turnJudged) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.doc.Turns[id]
	if !ok || e.Judged != expected || b.judging.Stopped() {
		return
	}
	j := *expected
	j.RetryAt = time.Now().UTC().Add(taskDoneRecoveryInterval)
	e.Judged = &j
	b.doc.Turns[id] = e
	s.saveTurnsLocked(ctx)
}

// deferTaskDoneJudgment records a failed supervised judgment on its durable turn and keeps the turn unjudged while a
// deferred retry remains. A successful later pass overwrites this state with its verdict. A new turn starts at zero.
// Stopped for good (stopTasks), no failure is counted and the judgment is left to the next service (deferred).
func (s *Service) deferTaskDoneJudgment(ctx context.Context, t Todo, work time.Time, judgeErr error) (deferred bool, err error) {
	if errors.Is(judgeErr, db.ErrWriterLeaseLost) && !s.tasks.turns.judging.Stopped() {
		return true, nil
	}
	if t.Supervision == nil || judgeErr == nil || ai.IsPaused(judgeErr) || ai.IsNotConfigured(judgeErr) {
		return false, judgeErr
	}
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.judging.Stopped() {
		return true, nil
	} else if !s.turnsLocked(ctx) {
		return false, judgeErr
	}
	e, ok := b.doc.Turns[t.ID]
	if !ok || e.State != turnDone || e.Judged != nil || !e.Work.Equal(work) {
		return false, judgeErr
	}
	e.JudgeFailures++
	e.JudgeError = clip(oneLine(judgeErr.Error()), 300)
	b.doc.Turns[t.ID] = e
	saveErr := s.saveTurnsLocked(ctx)
	if e.JudgeFailures > taskDoneDeferredRetries {
		return false, fmt.Errorf("%w after %d deferred retries: %w", errTaskDoneJudgeExhausted, taskDoneDeferredRetries, judgeErr)
	}
	if saveErr != nil {
		// The turn was already read from the durable ledger. Keep this pass's count in memory rather than wake the
		// supervisor merely because persisting its retry budget failed; the next successful write includes it.
		s.logf("task %s: done judge retry %d/%d kept in memory: %v", t.ID, e.JudgeFailures, taskDoneDeferredRetries, saveErr)
	}
	s.logf("task %s: done judge: %v (deferred retry %d/%d)", t.ID, judgeErr, e.JudgeFailures, taskDoneDeferredRetries)
	return true, nil
}
