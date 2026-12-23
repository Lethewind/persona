package assistant

import (
	"context"
	"slices"
	"strings"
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
		return ownTaskInput(t, it, src)
	})
}

// ownTaskInput says whether a line with a conversation source (#26538) is the task's own input rather than another
// conversation's: its start prompt (the start's client id, or its words), or words from the conversation that handed
// it out or supervises it. The checks after the source (a side-conversation wrapping, a peer, an injection) still apply.
func ownTaskInput(t Todo, it proto.Item, source *proto.MessageSource) bool {
	switch id := source.ConversationID; {
	case strings.HasPrefix(it.ClientMsgID, taskStartIDPrefix):
		return true
	case id != "" && (id == t.Origin || t.Supervision != nil && id == t.Supervision.Supervisor):
		return true
	}
	return t.Notes != "" && taskapp.SameTaskRequest(it.Text, t.Notes)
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
		row, _ := taskapp.ProbeSessionStop(ctx, m, id, s.call, s.machineFresh, s.machineProofEpoch)
		if row == nil || !s.loadWork(ctx) || s.queuedFor(id) > 0 {
			return nil
		}
		if e, ok := s.workEntry([2]string{m, id}); ok {
			if e.InteractionID != "" || e.WakeAt != nil {
				return nil
			}
			row.Work = &e.Work
		}
		if !taskapp.ProvenStoppedRow(*row) {
			return nil
		}
		return row
	})
}

// Every linked agent must be observed. A missing session or disconnected node is
// not evidence that its work ended; raw runtime status also outranks a stale UI state.
// A link another agent took over from (supersededAgents) is no longer the task's agent and is not waited for.
func taskAgentsSettled(t Todo, agents []proto.Session) bool {
	return taskAgentsSettledCurrent(t, agents, supersededAgents(t, agents))
}

// taskAgentsSettledCurrent uses the supersession decision made from the actual
// live inventory. A caller may add independently proven archived rows afterwards;
// those rows must not make an older live worker look superseded.
func taskAgentsSettledCurrent(t Todo, agents []proto.Session, gone map[[2]string]bool) bool {
	expected := 0
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil && !gone[[2]string{a.MachineID, a.SessionID}] {
			expected++
		}
	}
	agents = currentTaskAgents(agents, gone)
	if expected == 0 || len(agents) != expected {
		return false
	}
	for _, c := range agents {
		if !taskAgentSettledIn(t, agents, c) {
			return false
		}
	}
	return true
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
	for i, c := range agents {
		if !backgroundRunning(c) || stoppedOnPerson(c) {
			continue
		}
		if e, ok := s.workEntry([2]string{c.MachineID, c.SessionID}); ok && sameTurn(c, e.TurnAt) {
			w := e.Work
			if w.TurnAt.IsZero() {
				w.TurnAt = e.TurnAt
			}
			if c.Work = &w; stoppedOnPerson(c) {
				agents[i] = c
			}
		}
	}
	return agents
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
	if !s.tasks.awaitingAnswer[ref] {
		return false
	}
	delete(s.tasks.awaitingAnswer, ref)
	return true
}

func (s *Service) taskWorkCurrent(id string, work time.Time) bool {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return !s.tasks.working[id].After(work)
}

// Model calls and transcript reads can outlive a turn. Check both the observed
// turn and fresh runtime state before applying their result, including review state.
func (s *Service) taskCompletionCurrent(ctx context.Context, t Todo, work time.Time) bool {
	current, ok := s.todoNow(t.ID)
	if !ok || current.DoneAt != nil || current.Title != t.Title || current.Notes != t.Notes || autoDoneSkip(current, work, true) != "" || !s.taskWorkCurrent(t.ID, work) {
		return false
	}
	if (current.Supervision == nil) != (t.Supervision == nil) {
		return false
	}
	if current.Supervision != nil && (!slices.Equal(current.Supervision.DoneWhen, t.Supervision.DoneWhen) || current.Supervision.Round != t.Supervision.Round) {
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
	return reached && taskAgentsSettledCurrent(t, s.proveStoppedAgents(ctx, t, cur), gone)
}

func activeUnsupersededAgents(t Todo, gone map[[2]string]bool) []TodoAgent {
	active := make([]TodoAgent, 0, len(t.Agents))
	for _, a := range t.Agents {
		if a.active() && !gone[[2]string{a.MachineID, a.SessionID}] {
			active = append(active, a)
		}
	}
	return active
}

func taskSettleHolders(t Todo, agents []proto.Session, proven map[[2]string]bool, unreachable map[string]bool) string {
	gone := supersededAgents(t, agents)
	active, cur := activeUnsupersededAgents(t, gone), currentTaskAgents(agents, gone)
	return taskapp.FormatSettleHolders(len(active), func(i int) (string, string, string, bool, bool, bool, proto.Session) {
		a := active[i]
		if unreachable[a.MachineID] {
			return a.MachineID, a.SessionID, a.Title, false, true, false, proto.Session{}
		}
		c, ok := taskapp.FindListedMachineSession(cur, a.MachineID, a.SessionID)
		if !ok {
			return a.MachineID, a.SessionID, a.Title, false, false, false, proto.Session{}
		}
		check := c
		if proven[[2]string{c.MachineID, c.SessionID}] && (check.Status == proto.StatusUnknown || taskapp.ProvenStoppedRow(check)) {
			check.Status = proto.StatusIdle
		}
		return a.MachineID, a.SessionID, a.Title, true, false, taskAgentSettledIn(t, cur, check), c
	})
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
	active, mark, unconf, interrupted := activeUnsupersededAgents(t, nil), s.archiveMark(), false, false
	if len(active) == 0 {
		e, known := s.turnOf(ctx, t.ID)
		progKind, progAt, _ := supervisionTimes(t.Supervision)
		_, unconf = unconfirmedStart(ctx, s, t.ID, "", false, false)
		interrupted = roundbind.InterruptedSinceResumed(known, e.State == turnInterrupted, e.At, at, progKind, progAt)
	}
	check := taskapp.ReviewResumedStops(ctx, len(t.Agents), len(active), s.taskStartInFlight(t.ID), s.tasks.turns.settling(t.ID), unconf, interrupted,
		func(i int) (string, string) { return active[i].MachineID, active[i].SessionID },
		s.sessionsMutedWithCompleteness, s.readNodeSession, s.machineFresh, s.machineProofEpoch, s.queuedFor, func(c proto.Session) bool {
			return limitTakenUp(c, time.Now()) || transientRateLimited(c) || s.endHeld(ctx, c.MachineID, c.SessionID)
		})
	if check == nil {
		return nil, true
	}
	current := func() bool {
		cur, ok := s.todoNow(t.ID)
		return ok && cur.Supervision != nil && cur.Supervision.ResumedAt != nil && cur.Supervision.ResumedAt.Equal(at) &&
			slices.Equal(active, activeUnsupersededAgents(cur, nil)) && s.archiveMark() == mark &&
			!s.taskStartInFlight(t.ID) && !s.tasks.turns.settling(t.ID) &&
			s.taskWorkCurrent(t.ID, at.Add(time.Microsecond-time.Nanosecond)) && check()
	}
	return current, !current()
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
	e, known := s.turnOf(ctx, t.ID)
	lastRoundInterrupted := known && e.State == turnInterrupted && !e.At.Before(t.Supervision.ResumedAt.Add(-time.Second))
	return taskapp.ResumedReviewError(t.ID, rawAgents, cur, lastRoundInterrupted, len(active), func(i int) (string, string, string, bool) {
		a := active[i]
		return a.MachineID, a.SessionID, a.Title, !s.machineFresh(a.MachineID) || lists[a.MachineID].err != nil
	}, func(c proto.Session) (bool, bool, bool) {
		return taskAgentSettledIn(t, cur, c), limitTakenUp(c, now), transientRateLimited(c)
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
