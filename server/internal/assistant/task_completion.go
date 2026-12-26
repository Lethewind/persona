package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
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
		p.Kind, p.Text, p.At, items, since, workerReportArguments)
}

// History rows are addresses for proveStoppedRound. A missing or unreadable
// transcript cannot satisfy the existing native turn-end requirement.
func (s *Service) stoppedHistory(ctx context.Context, t Todo, listed []proto.Session, gone map[[2]string]bool) []proto.Session {
	if t.Supervision == nil || t.Supervision.parking() != nil || len(listed) >= len(t.Agents) {
		return listed
	}
	return taskapp.WithStoppedHistory(ctx, listed, gone, len(t.Agents), func(i int) (string, string, bool) {
		a := t.Agents[i]
		return a.MachineID, a.SessionID, a.active()
	}, func(ctx context.Context, m, id string) *proto.Session {
		return taskapp.ProbeStoppedHistoryRow(ctx, m, id, s.call, s.machineFresh, s.machineProofEpoch, s.loadWork, s.queuedFor, func(m, id string) (proto.WorkState, bool, bool, bool) {
			e, ok := s.workEntry([2]string{m, id})
			return e.Work, e.InteractionID != "", e.WakeAt != nil, ok
		})
	})
}

// Every linked agent must be observed. A missing session or disconnected node is
// not evidence that its work ended; raw runtime status also outranks a stale UI state.
// A link another agent took over from (supersededAgents) is no longer the task's agent and is not waited for.
func taskAgentsSettled(t Todo, agents []proto.Session) bool {
	return ((*Service)(nil)).taskAgentsSettledCurrent(t, agents, supersededAgents(t, agents))
}

// taskAgentsSettledCurrent uses the supersession decision made from the actual
// live inventory. A caller may add independently proven archived rows afterwards;
// those rows must not make an older live worker look superseded.
func (s *Service) taskAgentsSettledCurrent(t Todo, agents []proto.Session, gone map[[2]string]bool) bool {
	return taskapp.TaskAgentsSettledCurrent(len(t.Agents), func(i int) (string, string, bool) {
		a := t.Agents[i]
		return a.MachineID, a.SessionID, a.active()
	}, agents, gone, func(cur []proto.Session, c proto.Session) bool { return s.taskAgentSettledIn(t, cur, c) })
}

func (s *Service) taskAgentSettledIn(t Todo, agents []proto.Session, c proto.Session) bool {
	return (s == nil || s.queuedFor(c.SessionID) == 0) && taskAgentSettledIn(t, agents, c)
}

// taskAgentSettledIn is taskAgentSettled for c, one of task t's current agents (agents, without the superseded ones):
// an agent that reported t done in this round also settles with background commands started before that report that
// only wait, were moved from the foreground or stalled (#16418). A report is tied to the machine and session that sent
// it, so another agent linked to t cannot inherit it.
func taskAgentSettledIn(t Todo, agents []proto.Session, c proto.Session) bool {
	reportAt, ok := taskReportedDone(t, c)
	wait := len(agents) == 1 && t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil &&
		t.WaitState.WaitingOn.Valid() && (c.BackgroundWorking || c.State != proto.StateWorking)
	return taskAgentSettledReported(c, ok && len(agents) > 0, reportAt, wait)
}

// taskAgentSettled: c's turn is over and nothing of it goes on: no question or card waits, no background work runs
// (stalled background commands alone do not count, #16418), and no "Continue" is due by itself.
func taskAgentSettled(c proto.Session) bool {
	return taskAgentSettledReported(c, false, time.Time{}, false)
}

// taskAgentSettledReported is taskAgentSettled; reportedDone/reportAt: c reported its task done in this round at
// reportAt, so background commands left behind from before that report that only wait, were moved from the foreground
// or stalled do not hold it (taskapp.BackgroundLeftOver). A turn that stopped on a person also settles with its background
// work left running (#14899). A structured wait on a single-worker task serves the same purpose.
func taskAgentSettledReported(c proto.Session, reportedDone bool, reportAt time.Time, reportedWait bool) bool {
	return taskapp.AgentSettled(c, reportedDone, reportAt, reportedWait || stoppedOnPerson(c))
}

// stoppedOnPerson: c's current turn, as its work state has it, ended with a closeout that says it stopped on a person.
// Background work it left running then does not keep that turn from settling: its end is no stretch still going on but
// a wait its task's supervisor or owner must hear of (#14899).
func stoppedOnPerson(c proto.Session) bool {
	w := c.Work
	return w != nil && w.Closeout != nil && !w.TurnAt.IsZero() && sameTurn(c, w.TurnAt) && closeoutWaitsOnPerson(*w.Closeout)
}

// withPersonWait is agents with the work state the triage put for an agent's current turn when that turn, left with
// background work, stopped on a person (stoppedOnPerson) and its listed row does not carry that state yet: the lists
// take the triage's state only with the next publish (publishSoon), and the triage settles such a turn at once
// (triageTurn, #14899). Every other row stays as listed.
func (s *Service) withPersonWait(agents []proto.Session) []proto.Session {
	return taskapp.WithPersonWait(agents, stoppedOnPerson, sameTurn, func(m, id string) (proto.WorkState, time.Time, bool) {
		e, ok := s.workEntry([2]string{m, id})
		return e.Work, e.TurnAt, ok
	})
}

func taskReportedDone(t Todo, c proto.Session) (time.Time, bool) {
	v := t.Supervision
	if v == nil || v.Progress == nil {
		return time.Time{}, false
	}
	return taskapp.TaskReportedDone(t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil,
		true, v.Progress.Kind, v.Progress.At, v.UpdatedAt, v.Progress.machine, v.Progress.session, t.ReopenedAt, c)
}

func supersededAgents(t Todo, agents []proto.Session) map[[2]string]bool {
	return taskapp.SupersededAgents(len(t.Agents), func(i int) (string, string, bool, time.Time) {
		a := t.Agents[i]
		return a.MachineID, a.SessionID, a.active(), a.LinkedAt
	}, agents)
}

func currentTaskAgents(agents []proto.Session, gone map[[2]string]bool) []proto.Session {
	return taskapp.CurrentTaskAgents(agents, gone)
}

func taskTurnAwaitingAnswer(items []proto.Item) bool { return taskapp.TaskTurnAwaitingAnswer(items) }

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
	agents, reached := s.taskAgentsReached(ctx, t)
	gone := supersededAgents(t, agents)
	cur := currentTaskAgents(agents, gone)
	if reached {
		cur = s.stoppedHistory(ctx, t, cur, gone)
		cur = s.restoreUnlistedPendingAgents(ctx, t, cur, gone)
	}
	return reached && s.taskAgentsSettledCurrent(t, s.proveStoppedAgents(ctx, t, cur), gone)
}

func activeUnsupersededAgents(t Todo, gone map[[2]string]bool) []TodoAgent {
	return slices.DeleteFunc(slices.Clone(t.Agents), func(a TodoAgent) bool {
		return !a.active() || gone[[2]string{a.MachineID, a.SessionID}]
	})
}

func taskSettleHolders(t Todo, agents []proto.Session, proven map[[2]string]bool, unreachable map[string]bool) string {
	gone := supersededAgents(t, agents)
	active, cur := activeUnsupersededAgents(t, gone), currentTaskAgents(agents, gone)
	return taskapp.FormatTaskSettleHolders(len(active), func(i int) (string, string, string) {
		return active[i].MachineID, active[i].SessionID, active[i].Title
	}, cur, proven, unreachable, func(rows []proto.Session, c proto.Session) bool { return taskAgentSettledIn(t, rows, c) })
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
	if s.staleAcceptRefusalAtWork(t.ID, reviewAccepted, true, true, &at) == nil {
		return nil, false
	}
	active, mark, roundRefused := activeUnsupersededAgents(t, nil), s.archiveMark(), false
	_, unconf := unconfirmedStart(ctx, s, t.ID, "", false, false) // read only, and used only when no agent is linked
	check := taskapp.ReviewResumedStops(ctx, len(t.Agents), len(active), s.taskStartInFlight(t.ID), s.tasks.turns.settling(t.ID), unconf, func() bool {
		roundRefused = s.resumedRoundStop(ctx, t, at).Refuses()
		return roundRefused
	},
		func(i int) (string, string) { return active[i].MachineID, active[i].SessionID },
		s.sessionsMutedWithCompleteness, s.readNodeSession, s.machineFresh, s.machineProofEpoch, s.queuedFor, func(c proto.Session) bool {
			return limitTakenUp(c, time.Now()) || transientRateLimited(c) || s.endHeld(ctx, c.MachineID, c.SessionID)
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
	e, known, loaded := s.turnLookup(context.Background(), id)
	var extra []time.Time
	var curTimer, curHeard, curUnconf bool
	if strict {
		extra, curTimer = resumedSendAndTimerState(s, cur)
		curHeard, _ = s.turnStartHeard(id)
	}
	roundbind.RunLocked(&s.tasks.turns.mu, func() { _, curUnconf = s.tasks.turns.doc.UnconfirmedStart[id] })
	return roundbind.ResumedReviewStillCurrent(true, true, cur.Supervision.ResumedAt, at, slices.Equal(active, activeUnsupersededAgents(cur, nil)), s.archiveMark() == mark, s.taskStartInFlight(id), s.tasks.turns.settling(id), s.taskWorkCurrent(id, at.Add(time.Microsecond-time.Nanosecond)), !loaded || roundbind.InterruptedSinceResumed(known, e.State == turnInterrupted, e.At, at, progKind, progAt), strict, cur.DoneAt != nil, cur.Cancelled(), curHeard, curTimer, curUnconf, cur.Supervision.AutoReview != nil && cur.Supervision.AutoReview.State == autoRunning, cur.Supervision.FollowedUpAt, lastRev, extra)
}

func (s *Service) resumedRoundStop(ctx context.Context, t Todo, at time.Time) taskapp.RoundStop {
	return resumedRoundStopRead(ctx, s, t, at, s.lastTurnItems)
}

func resumedRoundStopRead(ctx context.Context, s *Service, t Todo, at time.Time, read func(context.Context, string, string) ([]proto.Item, bool)) taskapp.RoundStop {
	e, known := s.turnOf(ctx, t.ID)
	progKind, progAt, _ := supervisionTimes(t.Supervision)
	return taskapp.ResumedRoundStop(ctx, roundbind.InterruptedSinceResumed(known, e.State == turnInterrupted, e.At, at, progKind, progAt), slices.DeleteFunc(slices.Clone(t.Agents), func(a TodoAgent) bool { return a.Source == sourceReview }),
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
	gone := supersededAgents(t, rawAgents)
	cur := s.stoppedHistory(ctx, t, currentTaskAgents(rawAgents, gone), gone)
	cur, active, now := s.proveStoppedAgents(ctx, t, cur), activeUnsupersededAgents(t, gone), time.Now()
	return taskapp.ResumedReviewError(t.ID, rawAgents, cur, func() taskapp.RoundStop { return s.resumedRoundStop(ctx, t, *t.Supervision.ResumedAt) }, len(active), func(i int) (string, string, string, bool) {
		a := active[i]
		return a.MachineID, a.SessionID, a.Title, !s.machineFresh(a.MachineID) || lists[a.MachineID].err != nil
	}, func(c proto.Session) (bool, bool, bool) {
		return s.taskAgentSettledIn(t, cur, c), limitTakenUp(c, now), transientRateLimited(c)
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
