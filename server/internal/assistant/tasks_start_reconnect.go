package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

const reconnectStartQueue = "machine_reconnect"

type taskStartAttempt struct {
	Key           proto.StartIdempotencyKey `json:"idempotency_key"`
	Machine       string                    `json:"machine_id"`
	Launcher      string                    `json:"launcher,omitempty"`
	TerminalToken string                    `json:"terminal_token,omitempty"`
	Since         time.Time                 `json:"since"`
}

func (a *taskStartAttempt) Expired(now time.Time) bool {
	return a != nil && startfailure.AttemptKeyExpired(true, a.Key, now)
}

func (a *taskStartAttempt) KeyString() string {
	if a != nil {
		return string(a.Key)
	}
	return ""
}

func (s *Service) nodeCapability(m Device, cap string, fallback bool) bool {
	if physical := s.logicalHistory().PhysicalDevices(); physical != nil && physical.Has(m.ID) {
		if d, ok := physical.(nodeAnnouncer); ok {
			return d.NodeAnnounced(m.ID, cap)
		}
	}
	return fallback
}
func (s *Service) supportsStartIdempotency(m Device) bool {
	return s.nodeCapability(m, nodeproto.StartIdempotency, m.StartIdempotency)
}
func (s *Service) supportsTodoCreationID(m Device) bool {
	return s.nodeCapability(m, nodeproto.TodoCreationID, m.TodoCreationID)
}

func (t PlanTask) canWaitForReconnect() bool {
	return t.planID != "" && t.TodoID != "" && t.Machine != "" &&
		t.inPane == "" && !t.usesPreparedWorkspace() && !t.startWithoutReplay()
}

func (s *Service) ensureStartAttempt(ctx context.Context, t *PlanTask, machine, launcher string) error {
	existingMatches := t.startAttempt != nil && startfailure.AttemptMatchesBinding(t.startAttempt.Machine, machine, t.startAttempt.Launcher, launcher)
	var persisted *taskStartAttempt
	var persistedOpID, persistedActionKey string
	err := startfailure.EnsureAttempt(t.startAttempt != nil, existingMatches, func() (bool, error) {
		candidate := &taskStartAttempt{Key: proto.NewStartIdempotencyKey(time.Now()), Machine: machine, Launcher: launcher, Since: t.startSince}
		if t.CloseTabOnAccept {
			candidate.TerminalToken = newStartSessionID()
		}
		saved := false
		err := s.patchPlanTask(ctx, t.planID, t.planIndex, func(pt *PlanTask) {
			if pt.TodoID == t.TodoID {
				if pt.startAttempt == nil {
					pt.startAttempt, pt.StartOpID, pt.Machine, pt.run = candidate, string(candidate.Key), machine, t.run
					pt.dispatchActionKey = t.dispatchActionKey
				}
				persisted, persistedOpID, persistedActionKey = pt.startAttempt, pt.StartOpID, pt.dispatchActionKey
				saved = startfailure.AttemptMatchesBinding(pt.startAttempt.Machine, machine, pt.startAttempt.Launcher, launcher)
			}
		})
		return saved, err
	})
	if err == nil && persisted != nil {
		t.startAttempt, t.StartOpID, t.dispatchActionKey = persisted, persistedOpID, persistedActionKey
	}
	return err
}

func (s *Service) reconnectStartError(ctx context.Context, t PlanTask, err error) bool {
	if err == nil || !t.canWaitForReconnect() || t.startAttempt == nil && t.StartOpID != "" {
		return false
	}
	immediate, needQueueCap, needMachineDown := startfailure.ReconnectStartMatch(
		err, t.startAttempt != nil, errors.Is(err, errMachineOffline), models.StartWaitEnded(err))
	if immediate || needMachineDown && !s.machineUp(context.WithoutCancel(ctx), t.startAttempt.Machine) {
		return true
	}
	if !needQueueCap {
		return false
	}
	if t.startAttempt != nil {
		return true
	}
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartListTimeout)
	defer cancel()
	m, ok := s.reconnectStartMachine(read, t)
	return ok && (m.StartIdempotency || s.supportsStartIdempotency(m))
}

func (t PlanTask) reconnectQueued() bool { return t.Queue != nil && t.Queue.Key == reconnectStartQueue }

func reconnectStartPending(todo Todo, task *PlanTask) bool {
	return task != nil && task.reconnectQueued() && !task.Queue.Claimed && todoWaitsForStart(todo, task.Queue.QueuedAt)
}

func unconfirmedStartFailure(err error) bool {
	return startfailure.AttemptUnconfirmed(err, startResultUnknown(err), nodeDelivered(err)) || taskStartUnconfirmed(err)
}

func definiteRecordedStartFailure(err error) bool {
	return permconfirm.IsUnstartable(err) || startfailure.AutoRetryClearsRecordedAttempt(true, startfailure.RecordedStartFailure(err), unconfirmedStartFailure(err))
}

func (s *Service) parkReconnectStart(ctx context.Context, t PlanTask, retry bool) bool {
	var key proto.StartIdempotencyKey
	if t.startAttempt != nil {
		t.startSince, key = t.startAttempt.Since, t.startAttempt.Key
	}
	todo, ok := s.todoNow(t.TodoID)
	return startfailure.ParkReconnect(ok && todoWaitsForStart(todo, t.startSince), t.startAttempt != nil, key, time.Now().UTC(),
		func(expires time.Time) bool {
			q := &TaskQueue{Key: reconnectStartQueue, QueuedAt: t.startSince, NextAt: expires, Retry: retry,
				Reason: i18n.T(s.lang(ctx), "assistant-tasks.waiting_for_computer"), ReconnectMachine: t.Machine}
			if m, hasM := s.reconnectStartMachine(ctx, t); hasM {
				q.ReconnectMachine = m.ID
			}
			return s.replaceTaskQueue(ctx, t, q, queueReconnectWait)
		},
		func() { s.todosChanged(ctx) })
}

func todoWaitsForStart(todo Todo, since time.Time) bool {
	return startfailure.TodoWaitsForStart(todo.Origin, todo.StartError, todo.DoneAt != nil, todo.Cancelled(), todoHasActiveAgent(todo), todo.ReopenedAt, since)
}

func (s *Service) checkReconnectTodo(ctx context.Context, t PlanTask) error {
	todo, ok := s.todoNow(t.TodoID)
	return startfailure.CheckReconnectTodo(ok && todoWaitsForStart(todo, t.Queue.QueuedAt),
		func() error { _, err := s.queueTodoRun(ctx, t.TodoID, false, t.run); return err },
		db.ErrTodoNotFound, db.ErrTodoRunChanged, db.ErrTodoStateConflict, db.ErrTodoCompleted)
}

func (s *Service) reconnectStartMachine(ctx context.Context, t PlanTask) (Device, bool) {
	attemptMachine, queueMachine := "", ""
	if t.startAttempt != nil {
		attemptMachine = t.startAttempt.Machine
	}
	if t.reconnectQueued() {
		queueMachine = t.Queue.ReconnectMachine
	}
	target := startfailure.ReconnectStartTarget(t.Machine, t.startAttempt != nil, attemptMachine, t.reconnectQueued(), queueMachine)
	m, ok := s.machineByName(ctx, target)
	if !ok || t.startAttempt != nil && m.ID != target {
		return Device{}, false
	}
	if physical := s.logicalHistory().PhysicalDevices(); physical != nil && physical.Has(m.ID) {
		m.Reachable = slices.Contains(physical.ConnectedNodeIDs(), m.ID)
	}
	return m, true
}

func (s *Service) retryReconnectStarts(ctx context.Context, machine string) {
	if machine == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, taskFailTimeout)
	defer cancel()
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	now := time.Now()
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for i, pt := range p.Tasks {
			if pt.StandingHoldPlanID == "" && pt.reconnectQueued() && !pt.Queue.Claimed && now.Before(pt.Queue.NextAt) {
				if m, ok := s.reconnectStartMachine(ctx, pt); ok && m.ID == machine && m.Reachable {
					s.dispatchReconnectStart(ctx, p, i, pt)
				}
			}
		}
	}
}

func (s *Service) dispatchReconnectStart(ctx context.Context, p *TaskPlan, i int, t PlanTask) bool {
	st, claimed := s.claimTaskStart(t.TodoID)
	if !claimed {
		return false
	}
	t.planID, t.planIndex = p.ID, i
	q := *t.Queue
	q.Claimed = true
	if todo, ok := s.todoNow(t.TodoID); !ok || !todoWaitsForStart(todo, t.Queue.QueuedAt) || !s.replaceTaskQueue(ctx, t, &q, queueDispatch) {
		s.endTaskStart(t.TodoID, st, proto.Session{})
		return false
	}
	s.todosChanged(ctx)
	t.Queue, t.reconnectReplay, t.Machine = &q, true, q.ReconnectMachine
	s.taskStarting.Add(1)
	go func() {
		defer s.taskStarting.Add(-1)
		s.runPlanTaskStart(p.ID, p.Conversation, i, t, q.Retry, func(final PlanTask) {
			defer s.endTaskStart(t.TodoID, st, proto.Session{})
			t.startAttempt, t.run = final.startAttempt, final.run
			s.releaseReconnectClaim(s.runCtx(), t)
		})
	}()
	return true
}

func (s *Service) releaseReconnectClaim(ctx context.Context, t PlanTask) {
	var next *TaskQueue
	if todo, ok := s.todoNow(t.TodoID); ok && todoWaitsForStart(todo, t.Queue.QueuedAt) {
		q := *t.Queue
		q.Claimed, next = false, &q
	}
	if s.replaceTaskQueue(ctx, t, next, queueReconnectWait) {
		s.todosChanged(ctx)
	}
}

func (s *Service) sweepReconnectStart(ctx context.Context, p *TaskPlan, i int, t PlanTask, now time.Time) {
	t.planID, t.planIndex = p.ID, i
	todo, ok := s.todoNow(t.TodoID)
	switch startfailure.ReconnectSweepAction(t.Queue.Claimed, ok && todoWaitsForStart(todo, t.Queue.QueuedAt), !now.Before(t.Queue.NextAt), func() bool {
		m, hasM := s.reconnectStartMachine(ctx, t)
		return hasM && m.Reachable
	}) {
	case "clear":
		s.replaceTaskQueue(ctx, t, nil, queueCAS)
	case "fail":
		claim := *t.Queue
		claim.Claimed = true
		if s.replaceTaskQueue(ctx, t, &claim, queueDispatch) {
			t.Queue = &claim
			s.failQueuedStart(ctx, p, i, t, &claim)
			s.releaseReconnectClaim(ctx, t)
		}
	case "dispatch":
		s.dispatchReconnectStart(ctx, p, i, t)
	}
}

func (s *Service) retryReconnectStart(ctx context.Context, p *TaskPlan, i int) (json.RawMessage, bool, error) {
	t := p.Tasks[i]
	m, ok := s.reconnectStartMachine(ctx, t)
	started, err := startfailure.RetryReconnect(ok, m.Reachable, t.Queue.Claimed, time.Now().Before(t.Queue.NextAt),
		machineOffline(m.Name), errTaskNotRetryable, func() bool { return s.dispatchReconnectStart(ctx, p, i, t) })
	if err != nil {
		return nil, false, err
	}
	view, err := s.todoView(ctx, t.TodoID)
	return view, started, err
}

func (s *Service) startNodeReachable(ctx context.Context, machine string) {
	s.invalidateDevicesList()
	s.retryReconnectStarts(ctx, s.canonical(machine))
}

func (s *Service) startAlreadyReceived(ctx context.Context, m Device, t PlanTask) bool {
	if t.startAttempt == nil || !s.supportsStartIdempotency(m) {
		return false
	}
	st, err := s.keyedStartStatus(ctx, m.ID, t.startAttempt.Key)
	return err == nil && st.State == proto.StartStatusStarted && st.SessionID != ""
}

func (s *Service) keyedStartStatus(ctx context.Context, machine string, key proto.StartIdempotencyKey) (proto.StartStatus, error) {
	read, cancel := context.WithTimeout(ctx, agentStartListTimeout)
	defer cancel()
	var st proto.StartStatus
	return st, s.call(read, machine, proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: key}, &st)
}

func (s *Service) expiredStartSession(ctx context.Context, t PlanTask, m Device) (proto.Session, error) {
	unknown := retryRefused{i18n.Err("assistant-tasks.start_outcome_unknown")}
	return startfailure.ExpiredStartOutcome(
		t.startAttempt.Machine == m.ID && s.supportsStartIdempotency(m) && s.currentConnectionListed(m.ID),
		unknown,
		func() (proto.StartStatus, error) { return s.keyedStartStatus(ctx, m.ID, t.startAttempt.Key) },
		func(sid string) (proto.Session, bool, bool, bool, error) {
			a := TodoAgent{MachineID: m.ID, SessionID: sid}
			row, stopped, listed, err := s.todoAgentStopPresenceRow(ctx, a)
			if err != nil || !s.currentConnectionListed(m.ID) {
				return proto.Session{}, false, false, false, unknown
			}
			return row, stopped, listed, !listed && s.todoAgentConfirmedMissing(ctx, a), nil
		})
}
