package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/limitwait"
	"github.com/nwverse/persona/server/internal/assistant/models"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// taskStartIDPrefix starts the client message id of a task's first prompt (startTaskAgent).
const taskStartIDPrefix = "task-start:"

func taskTurnSource(t Todo, items []proto.Item) (from, source string) {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	return taskapp.TaskTurnSource(sup, items, func(it proto.Item, src *proto.MessageSource) bool {
		return taskapp.OwnTaskInput(taskStartIDPrefix, t.Origin, sup, t.Notes, it, src)
	})
}

func freshTaskDoneReport(t Todo, items []proto.Item, since time.Time) (text string, evidence []string, ok bool) {
	if t.Supervision == nil || t.Supervision.Progress == nil {
		return "", nil, false
	}
	v, p := t.Supervision, t.Supervision.Progress
	return taskapp.FreshTaskDoneReport(t.Title, t.Notes, t.CreatedAt, t.ReopenedAt, v.UpdatedAt, v.DoneWhen,
		p.Kind, p.Text, p.At, items, since, turnread.SupervisorReport)
}

// History rows are addresses for proveStoppedRound. A missing or unreadable
// transcript cannot satisfy the existing native turn-end requirement.
func (s *Service) stoppedHistory(ctx context.Context, t Todo, listed []proto.Session, gone map[[2]string]bool) []proto.Session {
	if t.Supervision == nil || t.Supervision.Parking() != nil || len(listed) >= len(t.Agents) {
		return listed
	}
	return taskapp.WithStoppedHistory(ctx, listed, gone, len(t.Agents), func(i int) (string, string, bool) {
		a := t.Agents[i]
		return a.MachineID, a.SessionID, a.Active()
	}, func(ctx context.Context, m, id string) *proto.Session {
		return taskapp.ProbeStoppedHistoryRow(ctx, m, id, s.call, s.machineFresh, s.tasks.turns.ProofEpoch, s.loadWork, s.queuedFor, func(m, id string) (proto.WorkState, bool, bool, bool) {
			e, ok := s.workEntry([2]string{m, id})
			return e.Work, e.InteractionID != "", e.WakeAt != nil, ok
		})
	})
}

// Every linked agent must be observed. A missing session or disconnected node is
// not evidence that its work ended; raw runtime status also outranks a stale UI state.
// A link another agent took over from (supersededAgents) is no longer the task's agent and is not waited for.
func taskAgentsSettled(t Todo, agents []proto.Session) bool {
	return ((*Service)(nil)).taskAgentsSettledCurrent(t, agents, todobook.SupersededAgents(t, agents))
}

// taskAgentsSettledCurrent uses the supersession decision made from the actual
// live inventory. A caller may add independently proven archived rows afterwards;
// those rows must not make an older live worker look superseded.
func (s *Service) taskAgentsSettledCurrent(t Todo, agents []proto.Session, gone map[[2]string]bool) bool {
	return taskapp.TaskAgentsSettledCurrent(len(t.Agents), func(i int) (string, string, bool) {
		a := t.Agents[i]
		return a.MachineID, a.SessionID, a.Active()
	}, agents, gone, func(cur []proto.Session, c proto.Session) bool { return s.taskAgentSettledIn(t, cur, c) })
}

func (s *Service) taskAgentSettledIn(t Todo, agents []proto.Session, c proto.Session) bool {
	return (s == nil || s.queuedFor(c.SessionID) == 0) && todobook.TaskAgentSettledIn(t, agents, c)
}

// taskAgentSettled: c's turn is over and nothing of it goes on: no question or card waits, no background work runs
// (stalled background commands alone do not count, #16418), and no "Continue" is due by itself.
func taskAgentSettled(c proto.Session) bool {
	return todobook.TaskAgentSettledReported(c, false, time.Time{}, false)
}

// withPersonWait is agents with the work state the triage put for an agent's current turn when that turn, left with
// background work, stopped on a person (stoppedOnPerson) and its listed row does not carry that state yet: the lists
// take the triage's state only with the next publish (publishSoon), and the triage settles such a turn at once
// (triageTurn, #14899). Every other row stays as listed.
func (s *Service) withPersonWait(agents []proto.Session) []proto.Session {
	return taskapp.WithPersonWait(agents, todobook.StoppedOnPerson, sameTurn, func(m, id string) (proto.WorkState, time.Time, bool) {
		e, ok := s.workEntry([2]string{m, id})
		return e.Work, e.TurnAt, ok
	})
}

func todoAgentAt(t Todo) func(int) (string, string, bool, bool, time.Time) {
	return func(i int) (string, string, bool, bool, time.Time) {
		a := t.Agents[i]
		return a.MachineID, a.SessionID, a.Active(), a.Source == sourceSpawned, a.LinkedAt
	}
}
func settledRoundAgents(ctx context.Context, s *Service, t Todo, raw []proto.Session, reached bool) ([]proto.Session, []proto.Session, roundbind.RoundProofs, map[[2]string]bool, bool) {
	return roundbind.SettledRoundAgents(len(t.Agents), todoAgentAt(t), raw, reached, s.machineFresh,
		func(cur []proto.Session, gone map[[2]string]bool) []proto.Session {
			return s.stoppedHistory(ctx, t, cur, gone)
		},
		func(cur []proto.Session) ([]proto.Session, roundbind.RoundProofs) {
			return s.proveStoppedRound(ctx, t, cur)
		})
}
func releaseReplacedRoundAgents(ctx context.Context, s *Service, t Todo, last proto.Session, gone map[[2]string]bool, proofs roundbind.RoundProofs, since time.Time) Todo {
	if t.Supervision == nil || s.tasks.judging.Stopped() {
		return t
	}
	if replaced := roundbind.CollectReplacedAgents(t.Agents, func(a TodoAgent) (string, string, bool, bool, time.Time) {
		return a.MachineID, a.SessionID, a.Active(), a.Source == sourceSpawned, a.LinkedAt
	}, last, gone, proofs.InterruptedKey); len(replaced) > 0 {
		_ = s.releaseStoppedAgents(ctx, t.ID, replaced, func() bool { return s.taskWorkCurrent(t.ID, since) })
		if cur, ok := s.todoNow(t.ID); ok {
			return cur
		}
	}
	return t
}

// A final answer can arrive after an idle tick without another working tick.
// Retry only a receipt held for that answer, rather than notifying the turn twice.
func (s *Service) takeTaskAnswerRetry(machine, sid string) bool {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	ref := SessionRef{MachineID: machine, SessionID: sid}
	ok := s.tasks.awaitingAnswer[ref]
	delete(s.tasks.awaitingAnswer, ref)
	return ok
}

func taskWorkAt(s *Service, id string) time.Time {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return s.tasks.working[id]
}

func (s *Service) taskWorkCurrent(id string, work time.Time) bool {
	return !taskWorkAt(s, id).After(work)
}

// Model calls and transcript reads can outlive a turn. Check both the observed
// turn and fresh runtime state before applying their result, including review state.
func (s *Service) taskCompletionCurrent(ctx context.Context, t Todo, work time.Time) bool {
	current, ok := s.todoNow(t.ID)
	if !ok || current.DoneAt != nil || current.Title != t.Title || current.Notes != t.Notes || s.autoDoneSkipForWork(ctx, current, work, true) != "" || !s.taskWorkCurrent(t.ID, work) {
		return false
	}
	if (current.Supervision == nil) != (t.Supervision == nil) || current.Supervision != nil && (!slices.Equal(current.Supervision.DoneWhen, t.Supervision.DoneWhen) || current.Supervision.Round != t.Supervision.Round || !roundbind.SameReviewTimes(current.Supervision.Reviews, t.Supervision.Reviews, func(r TaskReview) time.Time { return r.At })) {
		return false
	}
	return s.taskRuntimeSettled(ctx, current) && s.taskWorkCurrent(t.ID, work)
}

func (s *Service) taskRuntimeSettled(ctx context.Context, t Todo) bool {
	raw, reached := s.taskAgentsReached(ctx, t)
	_, agents, _, gone, ok := settledRoundAgents(ctx, s, t, raw, reached)
	if ok {
		agents = s.restoreUnlistedPendingAgents(ctx, t, agents, gone)
	}
	return ok && s.taskAgentsSettledCurrent(t, agents, gone)
}

func activeUnsupersededAgents(t Todo, gone map[[2]string]bool) []TodoAgent {
	return slices.DeleteFunc(slices.Clone(t.Agents), func(a TodoAgent) bool {
		return !a.Active() || gone[[2]string{a.MachineID, a.SessionID}]
	})
}

func taskSettleHolders(t Todo, agents []proto.Session, proven map[[2]string]bool, unreachable map[string]bool) string {
	gone := todobook.SupersededAgents(t, agents)
	active, cur := activeUnsupersededAgents(t, gone), todobook.CurrentTaskAgents(agents, gone)
	return taskapp.FormatTaskSettleHolders(len(active), func(i int) (string, string, string) {
		return active[i].MachineID, active[i].SessionID, active[i].Title
	}, cur, proven, unreachable, func(rows []proto.Session, c proto.Session) bool { return todobook.TaskAgentSettledIn(t, rows, c) })
}

// Review may answer a stranded round only while the same links and work
// edge are current. Collect evidence outside completionMu, then check again
// inside it. ApplySupervisedWorking stores the edge at microsecond precision.
func (s *Service) resumedReview(ctx context.Context, t Todo) (stillStopped func() bool, blocked bool) {
	if cur, ok := s.todoNow(t.ID); ok {
		t = cur
	}
	if t.Supervision == nil || t.DoneAt != nil || t.Supervision.ResumedAt == nil {
		return nil, false
	}
	at := *t.Supervision.ResumedAt
	if s.staleAcceptRefusalAtWork(t.ID, todobook.ReviewAccepted, true, true, &at) == nil {
		return nil, false
	}
	active, mark, roundRefused := activeUnsupersededAgents(t, nil), s.archiveMark(), false
	_, unconf := s.tasks.turns.Unconfirmed(ctx, t.ID) // read only, and used only when no agent is linked
	check := taskapp.ReviewResumedStops(ctx, len(t.Agents), len(active), s.taskStartInFlight(t.ID), s.tasks.judging.Has(t.ID), unconf, func() bool {
		roundRefused = s.resumedRoundStop(ctx, t, at).Refuses()
		return roundRefused
	},
		func(i int) (string, string) { return active[i].MachineID, active[i].SessionID },
		s.sessionsMutedWithCompleteness, s.readNodeSession, s.machineFresh, s.tasks.turns.ProofEpoch, s.queuedFor, func(c proto.Session) bool {
			return limitwait.LimitTakenUp(c, time.Now()) || models.TransientRateLimited(c) || s.endHeld(ctx, c.MachineID, c.SessionID)
		})
	if check == nil {
		if roundRefused {
			return nil, true
		}
		return resumedNoNewWork(ctx, s, t)
	}
	current := func() bool { return resumedReviewStillCurrent(s, t.ID, at, active, mark, false) && check() }
	return current, !current()
}

func resumedReviewStillCurrent(s *Service, id string, at time.Time, active []TodoAgent, mark uint64, strict bool) bool {
	cur, ok := s.todoNow(id)
	if !ok || cur.Supervision == nil {
		return false
	}
	progKind, progAt, lastRev := supervisionTimes(cur.Supervision)
	e, known, loaded := s.tasks.turns.Lookup(context.Background(), id)
	var extra []time.Time
	var curTimer, curHeard, curUnconf bool
	if strict {
		extra, curTimer = resumedSendAndTimerState(s, cur)
		curHeard, _ = s.turnStartHeard(id)
	}
	curUnconf = s.tasks.turns.ReviewUnconfirmed(id)
	return roundbind.ResumedReviewStillCurrent(true, true, cur.Supervision.ResumedAt, at, slices.Equal(active, activeUnsupersededAgents(cur, nil)), s.archiveMark() == mark, s.taskStartInFlight(id), s.tasks.judging.Has(id), s.taskWorkCurrent(id, at.Add(time.Microsecond-time.Nanosecond)), !loaded || roundbind.InterruptedSinceResumed(known, e.State == turns.Interrupted, e.At, at, progKind, progAt), strict, cur.DoneAt != nil, cur.Cancelled(), curHeard, curTimer, curUnconf, cur.Supervision.AutoReview != nil && cur.Supervision.AutoReview.State == todobook.AutoRunning, cur.Supervision.FollowedUpAt, lastRev, extra)
}

func (s *Service) resumedRoundStop(ctx context.Context, t Todo, at time.Time) taskapp.RoundStop {
	return resumedRoundStopRead(ctx, s, t, at, s.lastTurnItems)
}

func resumedRoundStopRead(ctx context.Context, s *Service, t Todo, at time.Time, read func(context.Context, string, string) ([]proto.Item, bool)) taskapp.RoundStop {
	e, known, _ := s.tasks.turns.Lookup(ctx, t.ID)
	progKind, progAt, _ := supervisionTimes(t.Supervision)
	return taskapp.ResumedRoundStop(ctx, roundbind.InterruptedSinceResumed(known, e.State == turns.Interrupted, e.At, at, progKind, progAt), slices.DeleteFunc(slices.Clone(t.Agents), func(a TodoAgent) bool { return a.Source == todobook.SourceReview }),
		func(a TodoAgent) (string, string, *time.Time) { return a.MachineID, a.SessionID, a.ReleasedAt }, read, s.readNodeSession, at)
}

func (s *Service) resumedAcceptError(ctx context.Context, t Todo) error {
	if cur, ok := s.todoNow(t.ID); ok {
		t = cur
	}
	if t.Supervision == nil || t.Supervision.ResumedAt == nil {
		return taskapp.ResumedWorkError(t.ID)
	}
	lists := machineSessions{}
	rawAgents := s.withPersonWait(s.taskAgentsIn(ctx, t, lists))
	_, cur, _, gone, _ := settledRoundAgents(ctx, s, t, rawAgents, true)
	active, now := s.taskRunLinks(ctx, activeUnsupersededAgents(t, gone)), time.Now()
	return taskapp.ResumedReviewError(t.ID, rawAgents, cur, func() taskapp.RoundStop { return s.resumedRoundStop(ctx, t, *t.Supervision.ResumedAt) }, len(active), func(i int) (string, string, string, bool) {
		a := active[i]
		return a.MachineID, a.SessionID, a.Title, !s.machineFresh(a.MachineID) || lists[a.MachineID].err != nil
	}, func(c proto.Session) (bool, bool, bool) {
		return s.taskAgentSettledIn(t, cur, c), limitwait.LimitTakenUp(c, now), models.TransientRateLimited(c)
	})
}

// A turn that starts before this lock invalidates the judgment. One that starts
// afterwards reopens the automatically closed task through taskWorking.
func (s *Service) finishCurrentTask(ctx context.Context, id, reason string, work time.Time, runs ...*db.TodoRun) (bool, error) {
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	if !s.taskWorkCurrent(id, work) {
		return false, nil
	}
	return s.autoDoneTodo(ctx, id, reason, work, runs...)
}
