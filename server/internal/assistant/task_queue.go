package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/todo/queuedplans"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The admission queue. A start the admission gate refuses because the machine is briefly full (a stale 30-second
// sample, a load spike, the direction cap) is not a failed start: the task stays open, its card reads as waiting with
// the gate's reason, and this loop retries it on a timer until it starts or the bounds below are reached. Only the
// hub retries these. A pinned task under sustained resource pressure can notify its supervisor while retries continue.
// A full launcher group (admissionGroupFullKey) has no bounds: the task waits for the shared pool as long as it takes,
// and the bounds apply again from the moment another line holds it.

const (
	// admissionQueueSweep is how often the loop looks for due retries.
	admissionQueueSweep = time.Minute
	// admissionQueueInterval is the wait between a refusal and the next start attempt.
	admissionQueueInterval = 90 * time.Second
	// admissionQueueMaxAttempts bounds the number of automatic retries regardless of how short each wait was.
	admissionQueueMaxAttempts = 10
	// admissionQueueMaxWait bounds the total time a task may spend queued before its start fails for good.
	admissionQueueMaxWait = 30 * time.Minute
	// admissionQueueLookback bounds the recent-update side of the database scan; a serialized queue survives downtime.
	admissionQueueLookback = time.Hour
	// blockerWaitQueueKey marks an approved task waiting for prerequisites.
	blockerWaitQueueKey = "todo_blockers"
	// budgetPauseQueueKey marks a task silently paused by workflow budget enforcement until resumed.
	budgetPauseQueueKey = "workflow_budget_paused"
)

func (s *Service) blockerWaitQueue(ctx context.Context, refs []string) *TaskQueue {
	now := time.Now().UTC()
	reason := i18n.T(s.lang(ctx), "assistant-tasks.checking_prerequisites")
	if len(refs) > 0 {
		reason = i18n.T(s.lang(ctx), "assistant-tasks.waiting_for_prerequisites", i18n.Args{"blockers": strings.Join(refs, ", ")})
	}
	return &TaskQueue{
		Key:      blockerWaitQueueKey,
		Reason:   reason,
		QueuedAt: now,
		NextAt:   now,
		Blockers: append([]string(nil), refs...),
	}
}

// TaskQueue records a plan task waiting for an admission-gate retry. It is serialized inside the plan's task blob, so
// a hub restart resumes the wait: the loop reads NextAt back and retries when it is due.
type TaskQueue struct {
	// Reason is the last gate refusal rendered in the owner's language, shown on the task's card while it waits.
	Reason string `json:"reason"`
	// Key is the refusal's stable i18n key (admission_load, admission_stale…), empty when it cannot be resolved.
	Key string `json:"key,omitempty"`
	// Attempt is how many refusals this queueing stretch has seen.
	Attempt int `json:"attempt"`
	// QueuedAt is when the first refusal of this stretch happened.
	QueuedAt time.Time `json:"queued_at"`
	// NextAt is when the queue loop may start the task again.
	NextAt time.Time `json:"next_at"`
	// Retry: the start this record holds was itself a retry (the owner's Retry of a failed start, or task_retry), so
	// its first failure was told already. The queue loop starts it again as the same kind of start; a first start
	// that waited here and then fails is told as a first start's failure would be.
	Retry            bool               `json:"retry,omitempty"`
	Claimed          bool               `json:"claimed,omitempty"`
	Blockers         []string           `json:"blockers,omitempty"`
	Gateway          *taskGatewayWait   `json:"gateway_wait,omitempty"`
	Workspace        *taskWorkspaceWait `json:"workspace_wait,omitempty"`
	Placement        *taskPlacementWait `json:"placement_wait,omitempty"`
	ReconnectMachine string             `json:"reconnect_machine,omitempty"`
}

// queueAdmissionRefusal parks a task the admission gate refused instead of failing it. The claim held by the start
// is released in runPlanTaskStart's defer, so a queued task holds no machine or direction slot while it waits.
func (s *Service) queueAdmissionRefusal(planID string, i int, t PlanTask, err error, retry bool) {
	ctx, cancel := context.WithTimeout(context.Background(), taskFailTimeout)
	defer cancel()
	var denied *admissionDeniedError
	if !errors.As(err, &denied) {
		return // only gate refusals queue; other failures keep the ordinary failed-start path
	}
	now := time.Now().UTC()
	reason := denied.msg.Text(s.lang(ctx))
	key := ""
	if denied.reason != nil {
		key = denied.reason.Key
	}
	var q TaskQueue
	before := t.Queue
	if t.claimedGatewayStart() {
		// A peer can finish the task and clear this claim during the start's
		// preflight. Only the exact claim may become an ordinary resource wait.
		q = admissionQueueEntry(now, reason, key, retry, before)
		if !s.replaceTaskQueue(ctx, t, &q, queueQuotaStart) {
			return
		}
	} else if err := s.patchPlanTask(ctx, planID, i, func(pt *PlanTask) {
		before = pt.Queue
		q = admissionQueueEntry(now, reason, key, retry, before)
		pt.run = t.run
		pt.Queue = &q
		pt.Placement = queuedPlacement(t, &q)
		pt.Error = ""
		pt.ErrorCode, pt.ErrorArgs = "", nil
	}); err != nil {
		s.logf("task %s: admission queue: persist: %v", t.TodoID, err)
		return
	}
	if q.Attempt == 0 {
		return // the plan was no longer started
	}
	s.logf("task %s: admission queued (attempt %d): %s", t.TodoID, q.Attempt, reason)
	// The current refusal and the last saved refusal must both be resource lines. The notice's durable
	// fingerprint covers the entire queue stretch, so changed readings or a restart cannot repeat it.
	if before != nil && admissionline.ResourceRefusal(before.Key) && admissionline.ResourceRefusal(q.Key) && denied.recommended != "" && !t.canReroute() {
		s.noticeAdmissionWait(ctx, planID, t, q, now)
	}
}

func admissionQueueEntry(now time.Time, reason, key string, retry bool, before *TaskQueue) TaskQueue {
	cont := before != nil && before.Key != requestGateKey && before.Key != workspaceQueueKey && before.Key != pendingPlacementQueueKey && before.Key != blockerWaitQueueKey && before.Key != budgetPauseQueueKey
	var bAtt int
	var bAt time.Time
	var bRet, reset bool
	if cont {
		bAtt, bAt, bRet = before.Attempt, before.QueuedAt, before.Retry
		reset = before.Key == gatewayQuotaWaitKey || runtimeBusyWaitKey(before.Key) != runtimeBusyWaitKey(key) || before.Key == admissionGroupFullKey && key != admissionGroupFullKey
	}
	att, qAt, nAt, outRet, keepGW := startfailure.NextAdmissionQueue(now, admissionQueueInterval, retry, cont, reset, bAtt, bAt, bRet)
	q := TaskQueue{Reason: reason, Key: key, Attempt: att, QueuedAt: qAt, NextAt: nAt, Retry: outRet}
	if keepGW {
		q.Gateway = before.Gateway
	}
	return q
}

func admissionWaitKey(planID string, q *TaskQueue) string {
	return startfailure.AdmissionWaitKey(planID, q.QueuedAt)
}

func (s *Service) noticeAdmissionWait(ctx context.Context, planID string, t PlanTask, q TaskQueue, at time.Time) {
	todo, ok := s.todoNow(t.TodoID)
	if !ok || todo.Supervision == nil || todo.DoneAt != nil || todo.Cancelled() {
		return
	}
	s.signal(superviseSignal{Todo: t.TodoID, Kind: sigAdmissionWait, Machine: t.Machine,
		Key: admissionWaitKey(planID, &q), At: at,
		Detail: i18n.T(s.lang(ctx), "assistant-tasks.admission_queue_supervision", i18n.Args{"reason": q.Reason}),
	})
}

// noticeLongPrerequisiteQueue alerts once for an after/request-prerequisite episode queued for over fifteen minutes.
func (s *Service) noticeLongPrerequisiteQueue(ctx context.Context, p *TaskPlan, t PlanTask, now time.Time) {
	if t.Queue == nil || len(t.Queue.Blockers) == 0 || !dispatchguard.QueueReminderDue(t.Queue.QueuedAt, now) {
		return
	}
	todo, ok := s.todoNow(t.TodoID)
	if !ok || todo.DoneAt != nil || todo.Cancelled() || todo.Supervision == nil {
		return
	}
	reason, labels := s.queuedPlanDetails(t)
	detail := dispatchguard.QueuedReceipt(t.Title, reason, labels)
	key := "prerequisite-wait:" + p.ID + "@" + t.Queue.QueuedAt.UTC().Format(time.RFC3339Nano)
	s.signal(superviseSignal{Todo: t.TodoID, Kind: sigAdmissionWait, Key: key, At: now, Detail: detail})
}

func (s *Service) queuedPlanDetails(t PlanTask) (reason string, labels []string) {
	if t.Queue == nil {
		return "", nil
	}
	labels = make([]string, 0, len(t.Queue.Blockers))
	for _, id := range t.Queue.Blockers {
		title := ""
		if dep, ok := s.todoNow(id); ok {
			title = dep.Title
		}
		labels = append(labels, dispatchguard.BlockerLabel(id, title))
	}
	return t.Queue.Reason, labels
}

// prerequisiteQueueSignalHolds verifies that the exact queue episode and blockers remain before delivery.
func (s *Service) prerequisiteQueueSignalHolds(ctx context.Context, t Todo, g superviseSignal) bool {
	p, i, err := s.currentPlanAssignment(ctx, t)
	if err != nil || p.State != planStarted || i < 0 || i >= len(p.Tasks) {
		return false
	}
	q := p.Tasks[i].Queue
	return q != nil && len(q.Blockers) > 0 && g.Key == "prerequisite-wait:"+p.ID+"@"+q.QueuedAt.UTC().Format(time.RFC3339Nano)
}

func (s *Service) admissionWaitSignalHolds(ctx context.Context, t Todo, g superviseSignal) (holds bool, err error) {
	p, i, err := s.currentPlanAssignment(ctx, t)
	if errors.Is(err, errTaskNotInPlan) || errors.Is(err, errPlanNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	task := p.Tasks[i]
	return p.State == planStarted && task.Queue != nil && !task.canReroute() && task.Machine == g.Machine &&
		(t.ReopenedAt == nil || !t.ReopenedAt.After(task.Queue.QueuedAt)) && admissionWaitKey(p.ID, task.Queue) == g.Key, nil
}

// admissionQueueLoop retries queued starts until they pass the gate or exceed the queue bounds.
func (s *Service) admissionQueueLoop(ctx context.Context) {
	ticker := time.NewTicker(admissionQueueSweep)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !s.tasks.admissionClaimsRecovered.Load() {
				rctx, cancel := context.WithTimeout(ctx, taskFailTimeout)
				if err := s.recoverAdmissionQueueClaims(rctx, s.tasks.recoverBefore); err != nil {
					s.logf("admission queue: recover stale claims: %v", err)
				}
				cancel()
			}
			s.sweepAdmissionQueue(ctx)
		}
	}
}

func (s *Service) setAdmissionDispatching(todoID string, active bool) {
	if todoID == "" {
		return
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	if active {
		if s.tasks.admissionDispatching == nil {
			s.tasks.admissionDispatching = map[string]int{}
		}
		s.tasks.admissionDispatching[todoID]++
		return
	}
	if n := s.tasks.admissionDispatching[todoID]; n <= 1 {
		delete(s.tasks.admissionDispatching, todoID)
	} else {
		s.tasks.admissionDispatching[todoID] = n - 1
	}
}

func (s *Service) isAdmissionDispatching(todoID string) bool {
	if todoID == "" {
		return false
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return s.tasks.admissionDispatching[todoID] > 0
}

// admissionQueueClaimRecoverable reports whether a persisted Claimed=true queue entry belongs to an ordinary
// admission-queue retry (written by retryQueuedStart) rather than a specialized or no-replay queue whose claim
// must stay untouched across restarts.
func admissionQueueClaimRecoverable(pt PlanTask, q *TaskQueue) bool {
	return q != nil && startfailure.AdmissionQueueClaimRecoverable(q.Claimed,
		q.Key == workspaceQueueKey || q.Workspace != nil || q.Key == pendingPlacementQueueKey || q.Placement != nil ||
			q.Gateway != nil || q.Key == requestGateKey, pt.startWithoutReplay())
}

// recoverAdmissionQueueClaims resets stale Claimed=true admission-queue entries left behind by a previous hub
// process so sweepAdmissionQueue can resume retrying or expiring them per NextAt. Specialized and no-replay
// queues (workspace, pending placement, gateway quota wait, request gate, handoff) keep their persisted claim.
func (s *Service) recoverAdmissionQueueClaims(ctx context.Context, before time.Time) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	plans, err := s.readQueueCandidatePlans(ctx)
	if err != nil {
		return err
	}
	s.recoverAdmissionQueueClaimsIn(ctx, plans, before)
	return nil
}

func (s *Service) recoverAdmissionQueueClaimsIn(ctx context.Context, plans []*TaskPlan, before time.Time) {
	now := time.Now().UTC()
	for _, p := range plans {
		if p.State != planStarted || p.UpdatedAt.After(before) {
			continue
		}
		for i := range p.Tasks {
			pt := p.Tasks[i]
			q := pt.Queue
			if pt.TodoID == "" || pt.Error != "" || !admissionQueueClaimRecoverable(pt, q) {
				continue
			}
			if s.isAdmissionDispatching(pt.TodoID) || s.taskStartOnWay(pt.TodoID) {
				continue
			}
			pt.planID, pt.planIndex = p.ID, i
			if todo, ok := s.todoNow(pt.TodoID); !ok || todo.DoneAt != nil || todo.Cancelled() || db.TodoPutOff(todo.SomedayUntil) ||
				pt.hasOtherAgent(todo) ||
				s.planRequestGate(pt) != "" {
				s.replaceTaskQueue(ctx, pt, nil, queueCAS)
				continue
			}
			if pt.reconnectQueued() && pt.startAttempt == nil {
				// No durable key means a legacy node may have received the
				// claimed launch. A restart must not send that launch again.
				s.failQueuedStart(ctx, p, i, pt, q)
				continue
			}
			released := *q
			released.Claimed = false
			// Legacy in-flight claims pushed NextAt out by admissionQueueMaxWait; pull such stale deadlines back to
			// now so the next sweep resumes retrying or expiring the entry instead of stalling up to max wait.
			if !pt.reconnectQueued() && released.NextAt.After(now) && (q.Key == blockerWaitQueueKey || released.NextAt.After(now.Add(admissionQueueInterval))) {
				released.NextAt = now
			}
			if s.replaceTaskQueue(ctx, pt, &released, queueCAS) {
				s.logf("task %s: admission queue: reset stale claim from previous process", pt.TodoID)
			}
		}
	}
	s.tasks.admissionClaimsRecovered.Store(true)
}

// sweepAdmissionQueue runs one pass: due retries start again, over-bounds waits fail for good, and tasks whose todo
// ended while queued simply drop their queue.
func (s *Service) sweepAdmissionQueue(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, taskFailTimeout)
	defer cancel()
	if err := s.ensureTodosLoaded(cctx); err != nil {
		s.logf("admission queue: load todos: %v", err)
		return
	}
	now := time.Now().UTC()
	boostOn := prioritizeOwnerRequestsOf(s.settings(cctx))
	type queuedEntry struct {
		plan *TaskPlan
		idx  int
		pt   PlanTask
		todo Todo
	}
	var entries []queuedEntry
	for _, p := range s.queueCandidatePlans(cctx) {
		if p.State != planStarted {
			continue
		}
		for i := range p.Tasks {
			if p.Tasks[i].Queue != nil {
				td, _ := s.todoNow(p.Tasks[i].TodoID)
				entries = append(entries, queuedEntry{plan: p, idx: i, pt: p.Tasks[i], todo: td})
			}
		}
	}
	if boostOn && len(entries) > 1 {
		slices.SortStableFunc(entries, func(a, b queuedEntry) int {
			return autonomy.CompareAdmissionQueueEntry(true,
				a.todo.OwnerRequested, a.todo.OwnerPriorityOverride, a.todo.Priority, a.pt.Queue.QueuedAt, a.plan.CreatedAt, a.plan.ID, a.idx, a.pt.TodoID,
				b.todo.OwnerRequested, b.todo.OwnerPriorityOverride, b.todo.Priority, b.pt.Queue.QueuedAt, b.plan.CreatedAt, b.plan.ID, b.idx, b.pt.TodoID)
		})
	}
	for _, e := range entries {
		p, i, pt := e.plan, e.idx, e.pt
		q := pt.Queue
		s.noticeLongPrerequisiteQueue(cctx, p, pt, now)
		if pt.reconnectQueued() {
			s.sweepReconnectStart(cctx, p, i, pt, now)
			continue
		}
		if q.Key == workspaceQueueKey || q.Key == pendingPlacementQueueKey {
			continue
		}
		if q.Key == budgetPauseQueueKey {
			if !q.Claimed {
				wakeBudgetPausedTask(s, cctx, p, i, pt, false)
			}
			continue
		}
		if q.Gateway != nil {
			s.retryGatewayWait(cctx, p, i, pt, now)
			continue
		}
		if q.Claimed {
			continue
		}
		if q.NextAt.After(now) && !s.admissionLineClear(cctx, now, pt, q) {
			continue
		}
		if stopLossCtrl(s).Evaluate(stopLossTarget(s, cctx, pt.TodoID, "", pt.Machine, pt.Launcher, pt.Model, "")).DrainsNewOnly() {
			continue
		}
		todo, ok := s.todoNow(pt.TodoID)
		if !ok || todo.DoneAt != nil || todo.Cancelled() || db.TodoPutOff(todo.SomedayUntil) || pt.RequestGate != "" && todo.ReopenedAt != nil && todo.ReopenedAt.After(q.QueuedAt) {
			if err := s.patchPlanTask(cctx, p.ID, i, func(t *PlanTask) { t.Queue = nil }); err != nil {
				s.logf("task %s: admission queue: clear ended task: %v", pt.TodoID, err)
			}
			continue
		}
		if s.runtimeBusyExpired(cctx, q, now) {
			s.failQueuedStart(cctx, p, i, pt, q)
			continue
		}
		readiness, err := s.taskTodoReadiness(cctx, todo, pt)
		if err != nil {
			s.logf("task %s: admission queue: read prerequisites: %v", pt.TodoID, err)
			continue
		}
		if pt.RequestGate != "" {
			s.startPlanTaskAsync(p.ID, p.Conversation, i, pt, q.Retry, nil)
			continue
		}
		if !readiness.ready() {
			continue
		}
		if queueExpired(q, now) {
			s.failQueuedStart(cctx, p, i, pt, q)
			continue
		}
		s.retryQueuedStart(cctx, p, i, pt)
	}
	s.sweepWorkspaceQueues(cctx)
	budgetRuntime(s).FlushDigest(cctx, now)
	sweepExpiredStopLoss(s, cctx)
}

// admissionLineClear reports whether the single gate line that parked this queue entry passes right now, WITHOUT
// taking a claim. q.Key is the refusal's specific line (admissionDeniedError.reason), never the wrapper
// admission_refused sentence: an empty, wrapper or otherwise unknown key is not a line this read-only view can
// re-evaluate, so it returns false and the task keeps waiting for NextAt.
//
// Only the queued task's current target machine (pt.Machine) is checked: a flexible task whose current machine is
// still over its line while another computer is free keeps waiting for NextAt rather than probing reroute targets
// here, so this read-only check makes no node RPCs and cannot misfire. The check is advisory only; the retry still
// goes through the atomic gate, so a stale "clear" answer cannot admit a start the gate would refuse.
func (s *Service) admissionLineClear(ctx context.Context, now time.Time, pt PlanTask, q *TaskQueue) bool {
	// Resolve limits the same way placeStart does for this start (settings, tier/default launcher, pool),
	// so the line checked here matches the line the retry's gate enforces.
	cfg := s.admissionSettings(ctx)
	direction := s.taskDirection(ctx, &pt)
	gateOff := s.devs == nil || cfg.Enabled != nil && !*cfg.Enabled
	switch q.Key {
	case admissionGroupFullKey:
		if gateOff {
			return true
		}
		// A start-defaults rule with presets chooses a tier dynamically at dispatch time, so a task with no stored
		// launcher, tier, model or pool cannot be matched to one launcher group here without rolling a preset.
		if pt.Launcher == "" && pt.Tier == "" && pt.Model == "" && pt.Pool == "" {
			if defaults, _, ok := s.taskStartDefaults(ctx, &pt); ok && len(defaults.Presets) > 0 {
				return false
			}
		}
		launcher, err := s.fallbackTaskLauncher(ctx, pt, pt.Machine)
		if err != nil {
			return false
		}
		launcher = s.models().StartLauncher(ctx, launcher)
		lim := s.withPoolLimit(ctx,
			s.limitsForAt(ctx, now, pt.Machine, direction, pt.Project, cfg).withLauncher(cfg, launcher),
			pt.Pool, launcher)
		return s.groupViolation(lim) == nil
	case admissionRuntimePoolFullKey:
		if gateOff {
			return true
		}
		launcher, err := s.fallbackTaskLauncher(ctx, pt, pt.Machine)
		if err != nil {
			return false
		}
		lim := s.limitsForAt(ctx, now, pt.Machine, direction, pt.Project, cfg).withLauncher(cfg, s.models().StartLauncher(ctx, launcher))
		return s.machineViolation(ctx, pt.Machine, lim) == nil
	case "assistant-tasks.admission_direction_full":
		if gateOff || direction == "" {
			return true
		}
		lim := s.limitsForAt(ctx, now, pt.Machine, direction, pt.Project, cfg)
		return admissionline.DirectionLineClear(s.directionInFlight(ctx, direction), lim.DirectionCap)
	// Every reason machineViolationWith can produce, machine facts, swap and process lines included.
	case "assistant-tasks.admission_procs",
		"assistant-tasks.admission_load",
		"assistant-tasks.admission_memory", "assistant-tasks.admission_memory_reserve", "assistant-tasks.admission_host_memory",
		"assistant-tasks.admission_slots",
		"assistant-tasks.admission_swap",
		"assistant-tasks.admission_swap_memory",
		admissionline.FreeDiskKey, admissionline.FreeDiskUnknownKey,
		"assistant-tasks.admission_stale",
		"assistant-tasks.admission_no_metrics",
		"assistant-tasks.admission_no_cores",
		"assistant-tasks.admission_memory_ambiguous":
		if gateOff {
			return true
		}
		lim := s.limitsForAt(ctx, now, pt.Machine, direction, pt.Project, cfg)
		if pt.PlacementConstraints != nil {
			lim.Workload = pt.PlacementConstraints.Workload
		}
		return s.machineViolation(ctx, pt.Machine, lim) == nil
	}
	return false
}

// queueBounded says the generic attempt and time bounds apply. Group, prerequisite, quota, workspace, placement,
// blocker and busy-runtime waits manage their own.
func queueBounded(q *TaskQueue) bool {
	return q.Key != admissionGroupFullKey && q.Key != requestGateKey && q.Key != gatewayQuotaWaitKey && q.Key != workspaceQueueKey &&
		q.Key != pendingPlacementQueueKey && q.Key != blockerWaitQueueKey && q.Key != budgetPauseQueueKey && !runtimeBusyWaitKey(q.Key)
}

func queueExpired(q *TaskQueue, now time.Time) bool {
	return startfailure.AdmissionQueueExpired(queueBounded(q), q.Attempt, admissionQueueMaxAttempts, q.QueuedAt, now, admissionQueueMaxWait)
}

// retryQueuedStart starts the task again through the ordinary async start path, which re-runs the gate and either
// links the agent or parks the task again. The queue record is kept (not cleared) with Claimed set so subsequent
// sweeps - including pull-forward checks while a facts-based gate line still passes - cannot start the same task
// twice while this attempt is in flight: success or a non-gate failure clears it in runPlanTaskStart, another gate
// refusal writes a fresh unclaimed entry with the attempt counted on, the completion hook releases an orphaned claim
// on early return, and startup recovery resets stale persisted claims after a hub restart.
func (s *Service) retryQueuedStart(ctx context.Context, p *TaskPlan, i int, pt PlanTask) {
	pt.planID, pt.planIndex = p.ID, i
	prev := *pt.Queue
	next := prev
	next.Claimed = true
	s.setAdmissionDispatching(pt.TodoID, true)
	if !s.replaceTaskQueue(ctx, pt, &next, queueDispatch) {
		s.setAdmissionDispatching(pt.TodoID, false)
		return
	}
	attempted := &atomic.Bool{}
	pt.Queue = &next
	pt.launchAttempted = attempted
	s.logf("task %s: admission queue: retrying start on %s", pt.TodoID, pt.Machine)
	// The same kind of start the gate refused: a first start that now fails past the gate is told as one (#8092).
	s.startPlanTaskAsync(p.ID, p.Conversation, i, pt, next.Retry, func() {
		defer s.setAdmissionDispatching(pt.TodoID, false)
		s.releaseOrphanedQueueClaim(pt, prev, attempted.Load())
	})
}

// releaseOrphanedQueueClaim clears or unclaims pt's queue entry when runPlanTaskStart returned early without clearing
// or re-parking it (such as a request gate appearing or a transient store error in queuePlanTodo before startTaskAgent
// ran). It uses an exact compare-and-set against the claimed entry retryQueuedStart wrote, so normal success, failure
// and re-refusal paths (which already cleared or replaced the entry) are no-ops. No-replay starts that already
// attempted a node launch (or reached an unconfirmed no-replay outcome) are never unclaimed automatically.
func (s *Service) releaseOrphanedQueueClaim(pt PlanTask, prev TaskQueue, launchAttempted bool) {
	if pt.startWithoutReplay() && launchAttempted {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), taskFailTimeout)
	defer cancel()
	if todo, ok := s.todoNow(pt.TodoID); !ok || todo.DoneAt != nil || todo.Cancelled() || db.TodoPutOff(todo.SomedayUntil) ||
		pt.hasOtherAgent(todo) ||
		s.planRequestGate(pt) != "" {
		s.replaceTaskQueue(ctx, pt, nil, queueCAS)
		return
	}
	released := prev
	released.Claimed = false
	released.NextAt = time.Now().UTC().Add(admissionQueueInterval)
	s.replaceTaskQueue(ctx, pt, &released, queueCAS)
}

// clearAdmissionQueue drops a task's queue marker once a retry got past the gate: its agent started for good, or its
// start failed for another reason.
func (s *Service) clearAdmissionQueue(ctx context.Context, planID string, i int, todoID string) {
	if err := s.patchPlanTask(ctx, planID, i, func(t *PlanTask) {
		if t.TodoID == todoID && t.Queue != nil {
			t.Queue = nil
		}
	}); err != nil {
		s.logf("task %s: admission queue: clear past the gate: %v", todoID, err)
	}
}

// failQueuedStart ends a task that waited past the queue bounds: the todo fails and the ordinary failure receipt goes
// out once, naming the last gate reason so the owner knows what was full. A task_retry that waited here is given up
// as the other failed starts give it up: its start reads failed, so a later task_retry reopens the task in a new tab.
func (s *Service) failQueuedStart(ctx context.Context, p *TaskPlan, i int, pt PlanTask, q *TaskQueue) {
	limit := admissionQueueMaxWait
	if runtimeBusyWaitKey(q.Key) {
		limit = s.runtimeBusyMaxWait(ctx)
	}
	reason := i18n.T(s.lang(ctx), "assistant-tasks.admission_queue_timeout", i18n.Args{
		"limit": startfailure.WaitWords(s.lang(ctx), limit), "reason": q.Reason})
	if q.Key == reconnectStartQueue {
		reason = i18n.T(s.lang(ctx), "assistant-tasks.start_reconnect_expired")
		if q.Claimed && time.Now().Before(q.NextAt) {
			reason = i18n.T(s.lang(ctx), "assistant-tasks.start_interrupted")
		}
	}
	remedied := pt.Start != nil && pt.Start.State == remedying
	observed := pt.run
	var err error
	if observed == nil {
		err = s.queuePlanTodo(ctx, &pt)
	}
	if todo, _ := s.todoNow(pt.TodoID); err == nil && pt.hasOtherAgent(todo) {
		err = db.ErrTodoStateConflict // linked meanwhile: not a failed start
	} else if err == nil {
		err = s.failTodo(ctx, pt.TodoID, reason, pt.run) // whatever the to-do waits on by now
	}
	if err != nil {
		if errors.Is(err, db.ErrTodoRunChanged) {
			pt.planID, pt.planIndex = p.ID, i
			pt.run = observed
			s.replaceTaskQueue(ctx, pt, nil, queueCAS)
		}
		s.logf("task %s: admission queue: fail: %v", pt.TodoID, err)
		return
	}
	s.rejectPlannedHandoff(ctx, &pt, errors.New(reason))
	var failedPlacement *placement
	if err := s.patchPlanTask(ctx, p.ID, i, func(t *PlanTask) {
		t.Queue = nil
		t.Error = reason
		if t.Placement != nil {
			cp := *t.Placement
			cp.Candidates = t.Placement.cloneCandidates()
			cp.markFailed(firstNonEmpty(t.Machine, cp.Target), reason)
			t.Placement = &cp
			failedPlacement = t.Placement
		}
		if remedied && t.Start != nil {
			t.Start.State, t.Start.Pane, t.Start.At = remedyFailed, "", time.Now().UTC()
		}
	}); err != nil {
		s.logf("plan %s: task %d's queue timeout: %v", p.ID, i, err)
	}
	if failedPlacement != nil {
		s.savePlacement(ctx, failedPlacement)
	}
	s.tasks.mu.Lock()
	s.tasks.receipted[pt.TodoID] = time.Now()
	s.tasks.mu.Unlock()
	if remedied {
		s.remedyStep(ctx, p.Conversation, pt.TodoID, startRemedyBody{Action: "gave_up", By: "hub", Attempt: pt.Start.Attempt, Reason: reason})
	}
	if _, err := s.appendFeed(ctx, p.Conversation, feedReceipt, pt.TodoID, receiptBody{Title: pt.Title, State: "failed",
		Summary: i18n.T(s.lang(ctx), "assistant-tasks.failed_start", i18n.Args{"reason": reason})}); err != nil {
		s.logf("task %s: admission queue: receipt: %v", pt.TodoID, err)
	}
	if todo, ok := s.todoNow(pt.TodoID); ok {
		s.taskStartFailed(ctx, todo, pt.Machine, pt.Start, reason) // a retry's timeout is news even with the same reason (#6027)
		s.taskReport(todo, reportFailed, pt.Machine, [2]string{}, reason, nil)
	}
	s.logf("task %s: admission queue: gave up after %d attempt(s) (queue=%s): %s", pt.TodoID, q.Attempt, cmp.Or(q.Key, "admission"), q.Reason)
}

// taskQueueStore lists recently updated or durably queued plans whose task blobs may hold admission queue records.
type taskQueueStore interface {
	TaskPlansQueued(ctx context.Context, since time.Time) ([]db.TaskPlanRow, error)
}

var _ taskQueueStore = (*db.DB)(nil)

// queueCandidatePlans returns recently updated or durably queued started plans, from the database or the in-memory
// store, without returning unrelated historical plans. Queue writes refresh updated_at; created_at may be older.
func (s *Service) queueCandidatePlans(ctx context.Context) []*TaskPlan {
	plans, err := s.readQueueCandidatePlans(ctx)
	if err != nil {
		s.logf("admission queue: list plans: %v", err)
	}
	return plans
}

func (s *Service) readQueueCandidatePlans(ctx context.Context) ([]*TaskPlan, error) {
	st := s.store()
	if st == nil {
		s.tasks.mu.Lock()
		out := make([]*TaskPlan, 0, len(s.tasks.plans))
		for _, p := range s.tasks.plans {
			cp := *p
			cp.Tasks = append([]PlanTask(nil), p.Tasks...)
			out = append(out, &cp)
		}
		s.tasks.mu.Unlock()
		return out, nil
	}
	ev, ok := st.(taskQueueStore)
	if !ok {
		return nil, nil
	}
	rows, err := ev.TaskPlansQueued(ctx, time.Now().Add(-admissionQueueLookback))
	if err != nil {
		return nil, err
	}
	plans := make([]*TaskPlan, 0, len(rows))
	for _, row := range rows {
		plans = append(plans, planFromRow(row))
	}
	return plans, nil
}

// queuedTodoTasks uses the execution binding, including reused to-dos whose PlanID is empty
// or historical. A to-do with ambiguous bindings has no unique queued assignment.
func (s *Service) queuedTodoTasks(ctx context.Context) (map[string]*PlanTask, error) {
	plans, err := s.readQueueCandidatePlans(ctx)
	if err != nil {
		return nil, err
	}
	tasks := make(map[string]*PlanTask)
	for _, plan := range plans {
		if plan.State != planStarted {
			continue
		}
		for i := range plan.Tasks {
			task := &plan.Tasks[i]
			if task.TodoID == "" || task.Queue == nil {
				continue
			}
			if _, found := tasks[task.TodoID]; found {
				tasks[task.TodoID] = nil
			} else {
				tasks[task.TodoID] = task
			}
		}
	}
	return tasks, nil
}

// queuedTodoTasksForIDs batch-reads bounded queue assignments. As in the single-id path, more than one matching plan
// makes a to-do ambiguous (nil); repeated queue tasks in one plan keep the first in plan order.
func (s *Service) queuedTodoTasksForIDs(ctx context.Context, ids []string) (map[string]*PlanTask, error) {
	st, ok := s.store().(interface {
		TaskPlansQueuedForTodos(context.Context, []string) ([]db.TaskPlanRow, error)
	})
	if !ok || len(ids) == 0 {
		return map[string]*PlanTask{}, nil
	}
	rows, err := st.TaskPlansQueuedForTodos(ctx, ids)
	if err != nil {
		return nil, err
	}
	return queuedplans.Unique(rows, ids,
		func(row db.TaskPlanRow) json.RawMessage { return row.Tasks },
		func(row db.TaskPlanRow) []PlanTask { return planFromRow(row).Tasks }), nil
}
