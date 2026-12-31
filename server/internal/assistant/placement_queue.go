package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Two-layer automatic machine placement kernel mechanism:
//
// When task_plan omits machine, the task is persisted inside its started plan with TaskQueue.Key == "pending_placement".
// Visible tasks emit a one-way placement.pending wake event carrying only {plan_id, todo_id, batch_size}. External
// scheduler extensions granted the named-only tasks.schedule scope poll GET /api/v1/assistant/placement/pending
// (refreshing a short 60s active lease) and submit CAS assign/defer calls. The kernel re-verifies every hard constraint
// and atomically reserves an admission slot (claimIfAllowed) before starting the Agent and writing placement.go audit.
//
// Fallback is never fail-closed: with no active tasks.schedule lease (or for hidden privacy-space tasks), fallback runs
// at 0s; with an active lease, any task still unassigned after 15s falls back to admission.go:recommendMachine. Tasks
// with no matching computer remain queued up to the existing 30m admissionQueueMaxWait bound.

const (
	pendingPlacementQueueKey = "pending_placement"
	placementReasonExtension = "extension_assigned"
	placementReasonFallback  = "fallback_recommend"

	placementLeaseTTL     = 60 * time.Second
	placementDeferMin     = time.Second
	placementDeferMax     = 5 * time.Minute
	placementDeferDefault = 30 * time.Second
	placementIdleSweep    = time.Minute

	placementAssignRPCBudgetDefault = 8 * time.Second

	placementMaxCapabilities = 16
	placementMaxCandidates   = 32
	placementMaxTagRunes     = 64
	placementMaxReasonRunes  = 480
)

var (
	pendingPlacementFallbackWait  = 15 * time.Second
	pendingPlacementRetryInterval = 30 * time.Second
)

// taskPlacementWait persists automatic placement state inside TaskQueue so hub restarts resume cleanly.
type taskPlacementWait struct {
	Version      int       `json:"version"`
	BatchID      string    `json:"batch_id,omitempty"`
	BatchSize    int       `json:"batch_size,omitempty"`
	BatchIndex   int       `json:"batch_index,omitempty"`
	EnqueuedAt   time.Time `json:"enqueued_at"`
	FallbackAt   time.Time `json:"fallback_at"`
	DeferUntil   time.Time `json:"defer_until,omitempty"`
	LastReason   string    `json:"last_reason,omitempty"`
	Notified     bool      `json:"notified,omitempty"`
	CapacityOnly bool      `json:"capacity_only,omitempty"`
}

// placementSchedulerBook holds short-TTL active scheduler leases and coordinates fallback sweeps.
type placementSchedulerBook struct {
	mu              sync.Mutex
	leases          map[string]time.Time // extension id -> lease expiry
	verdicts        map[string]map[string]placementMachineVerdict
	audit           []placementAuditEntry
	assignRPCBudget time.Duration
	wake            chan struct{}
	now             func() time.Time // tests override clock without sleeps
	inFlight        placementrank.InFlightSet
	manualSweep     bool // tests disable automatic background goroutine when placementFallbackLoop is not running
	loopRunning     atomic.Bool
	cooldowns       placementrank.CooldownBook
}

type placementEventPublisher interface {
	PlacementEvent(event string, params any) error
}

func (b *BusHub) PlacementEvent(event string, params any) error { return b.notifyHub(event, params) }

func (s *Service) placementNow() time.Time {
	s.placementSched.mu.Lock()
	fn := s.placementSched.now
	s.placementSched.mu.Unlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) placementWakeChan() chan struct{} {
	s.placementSched.mu.Lock()
	defer s.placementSched.mu.Unlock()
	if s.placementSched.wake == nil {
		s.placementSched.wake = make(chan struct{}, 1)
	}
	return s.placementSched.wake
}

func (s *Service) wakePendingPlacement() {
	ch := s.placementWakeChan()
	select {
	case ch <- struct{}{}:
	default:
	}
}

// touchPlacementLease refreshes extID's short-TTL active scheduler lease.
func (s *Service) touchPlacementLease(extID string, now time.Time) time.Time {
	extID = strings.TrimSpace(extID)
	if extID == "" {
		return time.Time{}
	}
	exp := now.Add(placementLeaseTTL)
	s.placementSched.mu.Lock()
	if s.placementSched.leases == nil {
		s.placementSched.leases = map[string]time.Time{}
	}
	if previous, ok := s.placementSched.leases[extID]; !ok || !previous.After(now) {
		delete(s.placementSched.verdicts, extID)
	}
	s.placementSched.leases[extID] = exp
	s.placementSched.mu.Unlock()
	return exp
}

// hasActivePlacementLease reports whether at least one scheduler extension holds an unexpired lease at now.
func (s *Service) hasActivePlacementLease(now time.Time) bool {
	s.placementSched.mu.Lock()
	defer s.placementSched.mu.Unlock()
	active := false
	for id, exp := range s.placementSched.leases {
		if !exp.After(now) {
			delete(s.placementSched.leases, id)
			delete(s.placementSched.verdicts, id)
			continue
		}
		active = true
	}
	return active
}

// normalizePlacementConstraints validates and normalizes optional placement_constraints on t.
func (s *Service) normalizePlacementConstraints(ctx context.Context, t *PlanTask) error {
	normalized, err := admissionline.NormalizePlacementConstraints(t.PlacementConstraints, placementMaxCapabilities, placementMaxCandidates, placementMaxTagRunes, func(v string) string {
		if m, ok := s.machineByName(ctx, v); ok {
			return m.ID
		}
		return v
	})
	if err == nil {
		t.PlacementConstraints = normalized
	}
	return err
}

// normalizeToolEnv validates and normalizes optional per-task tool_env overrides on t.
func (t *PlanTask) normalizeToolEnv() error {
	if t == nil || len(t.ToolEnv) == 0 {
		if t != nil {
			t.ToolEnv = nil
		}
		return nil
	}
	norm, err := proto.SanitizeToolEnv(t.ToolEnv)
	if err != nil {
		return err
	}
	t.ToolEnv = norm
	return nil
}

// inheritTodoDispatchIsolation carries host resource_lock and tool_env overrides from prevTodo onto continuation task t.
func inheritTodoDispatchIsolation(prevTodo Todo, t *PlanTask) {
	if t == nil {
		return
	}
	if len(prevTodo.ToolEnv) > 0 {
		t.ToolEnv = proto.MergeToolEnv(prevTodo.ToolEnv, t.ToolEnv)
	}
	t.PlacementConstraints = placementrank.InheritResourceLock(prevTodo.ResourceLock, t.PlacementConstraints)
}

// setTodoDispatchIsolation attaches resource_lock and validated tool_env to the open Todo row on start.
func (s *Service) setTodoDispatchIsolation(todoID string, pc *assistantwire.PlacementConstraints, toolEnv map[string]string) {
	lock := ""
	if pc != nil {
		lock = pc.ResourceLock
	}
	if todoID == "" || (lock == "" && len(toolEnv) == 0) {
		return
	}
	s.todos.setDispatchIsolation(todoID, lock, toolEnv)
}

func (b *todoBook) setDispatchIsolation(todoID, lock string, toolEnv map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.todos[todoID]
	if t == nil {
		return
	}
	if lock != "" {
		t.ResourceLock = lock
	}
	if len(toolEnv) > 0 {
		t.ToolEnv = maps.Clone(toolEnv)
	}
}

func (s *Service) isHubDevice(ctx context.Context, d Device) bool {
	var m *proto.Machine
	if s.devs != nil {
		m, _, _ = s.devs.MachineResources(d.ID)
	}
	return s.isHubMachine(ctx, d, m)
}

// machineMatchesPlacementConstraints checks kernel-enforced hard placement constraints for candidate device d.
// Unknown capability tags are passed through because custom inventory belongs to the extension layer.
func (s *Service) machineMatchesPlacementConstraints(ctx context.Context, t PlanTask, d Device) (hitKey string, hitArgs i18n.Args, err error) {
	var m *proto.Machine
	if s.devs != nil {
		m, _, _ = s.devs.MachineResources(d.ID)
	}
	isHub := s.isHubMachine(ctx, d, m)
	if err := s.requireNodeBoundary(d, t.BoundaryConstraints); err != nil {
		return "boundary_constraints_unsupported", nil, err
	}
	if key, args, err := admissionline.CheckPlacementHardConstraints(t.spaceWorkspace(), t.Machine, d.ID, d.Name, machinePlatformOS(m), machinePlatformArch(m), isHub, s.admissionSettings(ctx), s.canonical, t.PlacementConstraints); err != nil {
		return key, args, err
	}
	return placementrank.EvaluateTaskManifestConstraints(s.devs, d.ID, firstNonEmpty(d.Name, d.ID), t.TodoID, t.PlacementConstraints, s.logf)
}

func (s *Service) preparedWorkspaceMachine(pt PlanTask) string {
	if w := pt.WorkspaceResolved; w != nil && placementrank.WorkspacePrepared(w.Created, w.Reused, pt.nodeDispatchedWorkspace()) {
		return strings.TrimSpace(w.Machine)
	}
	return ""
}

func (s *Service) devicePassesPlacementLocalChecks(ctx context.Context, pt PlanTask, d Device, pl *placement) (string, bool) {
	if prepared := s.preparedWorkspaceMachine(pt); prepared != "" && s.canonical(d.ID) != s.canonical(prepared) {
		pl.hit(d.ID, "workspace_prepared", nil)
		return "", false
	}
	if hitKey, hitArgs, err := s.machineMatchesPlacementConstraints(ctx, pt, d); err != nil {
		pl.hit(d.ID, hitKey, hitArgs)
		return "", false
	}
	dir, failKey := placementrank.CheckCandidateWorkspaceLocal(pt.Cwd, pt.scratchWorkspace() || pt.spaceWorkspace(), d, assistantWorkspace)
	if failKey != "" {
		pl.hit(d.ID, failKey, nil)
		return "", false
	}
	return dir, true
}

func (s *Service) probePlacementCandidate(probeCtx, parentCtx context.Context, pt PlanTask, machineID, dir string, checkPresence, checkStart bool, pl *placement) (eligible, structural, missingLauncher, timedOut bool) {
	if probeCtx.Err() != nil {
		return false, false, false, true
	}
	// Resolve the effective launcher on this computer even when the task names no launcher (#15953).
	req := s.planTaskLaunchReq(probeCtx, &pt)
	resolved, model, err := s.models().TaskStartCompatibilityModel(probeCtx, req, machineID)
	if err != nil {
		if placementrank.IsContextTimeout(probeCtx, err) {
			return false, false, false, true
		}
		var line *i18n.Message
		if errors.As(err, &line) {
			pl.violation(machineID, line)
		} else {
			pl.hit(machineID, "tier_unavailable", i18n.Args{"tier": pt.Tier})
		}
		return false, false, false, false
	}
	checkedLauncher, checkedModel, missing := s.models().PlacementLauncherTarget(probeCtx, req, machineID, resolved, model, checkPresence)
	if probeCtx.Err() != nil {
		return false, false, false, true
	}
	if missing {
		pl.hit(machineID, "launcher_missing", i18n.Args{"launcher": checkedLauncher})
		return false, false, true, false
	}
	if err := s.checkRolePipelineMachine(probeCtx, pt, machineID, checkPresence, false); err != nil {
		return false, false, false, placementrank.IsContextTimeout(probeCtx, err)
	}
	if dir != "" && !pt.backendWorkspace() && !pt.scratchWorkspace() {
		if status := s.taskDirectoryStatus(probeCtx, machineID, dir); status == "node_rpc_timeout" || probeCtx.Err() != nil {
			if parentCtx == nil || parentCtx.Err() == nil {
				pl.hit(machineID, "node_rpc_timeout", nil)
			}
			return false, false, false, true
		} else if status != "" {
			pl.hit(machineID, status, nil)
			return false, false, false, false
		}
	}
	// Run the same on-the-spot health probe as assignPendingPlacement.
	if h, bad := s.models().LauncherUnusableNowFor(probeCtx, machineID, checkedLauncher, checkedModel); probeCtx.Err() != nil {
		if parentCtx == nil || parentCtx.Err() == nil {
			pl.hit(machineID, "node_rpc_timeout", nil)
		}
		return false, false, false, true
	} else if bad {
		pl.hit(machineID, "launcher_unhealthy", i18n.Args{"launcher": checkedLauncher, "kind": cmp.Or(h.Kind, "unhealthy")})
		return false, true, false, false
	}
	if checkStart && s.placementHerdrBlockedProbe(probeCtx, pt, machineID, checkedLauncher) {
		pl.hit(machineID, placementHerdrUnavailable, nil)
		return false, true, false, false
	}
	if checkStart && probeCtx.Err() != nil {
		if parentCtx == nil || parentCtx.Err() == nil {
			pl.hit(machineID, "node_rpc_timeout", nil)
		}
		return false, false, false, true
	}
	return true, true, false, false
}

func (s *Service) devicePassesPlacementHardConstraints(ctx context.Context, pt PlanTask, d Device, checkPresence bool, pl *placement) (eligible, structurallyEligible bool) {
	checkCtx := ctx
	if pl == nil {
		checkCtx = context.WithValue(ctx, placementKey{}, (*placement)(nil))
	} else if placementOf(ctx) != pl {
		checkCtx = context.WithValue(ctx, placementKey{}, pl)
	}
	dir, ok := s.devicePassesPlacementLocalChecks(checkCtx, pt, d, pl)
	if !ok {
		return false, false
	}
	eligible, structural, _, _ := s.probePlacementCandidate(checkCtx, nil, pt, d.ID, dir, checkPresence, false, pl)
	return eligible, structural
}

func (s *Service) placementLocalizedErr(ctx context.Context, err error) string {
	var msg *i18n.Message
	if errors.As(err, &msg) {
		return msg.Text(s.lang(ctx))
	}
	return err.Error()
}

func placementCandidateViews(pl *placement, labelFn func(string) string) []admissionline.PlacementCandidateView {
	if pl == nil {
		return nil
	}
	out := make([]admissionline.PlacementCandidateView, len(pl.Candidates))
	for i, c := range pl.Candidates {
		hits := make([]admissionline.PlacementHitView, len(c.Hits))
		for j, h := range c.Hits {
			hits[j] = admissionline.NewPlacementHitView(h.Key, h.Args)
		}
		label := c.Machine
		if labelFn != nil {
			label = labelFn(c.Machine)
		}
		out[i] = admissionline.NewPlacementCandidateView(c.Machine, label, hits)
	}
	return out
}

func (s *Service) placementNoMatchReason(ctx context.Context, pl *placement) string {
	views := placementCandidateViews(pl, func(m string) string {
		if d, ok := s.device(ctx, m); ok {
			return firstNonEmpty(d.Name, m)
		}
		return m
	})
	return clip(oneLine(admissionline.FormatPlacementNoMatch(s.lang(ctx), views)), placementMaxReasonRunes)
}

func placementDiagnosticLog(pl *placement) string {
	return admissionline.FormatPlacementDiagnosticLog(placementCandidateViews(pl, nil))
}

func (s *Service) pendingPlacementQueueEntry(ctx context.Context, planID string, batchSize, batchIdx int, now time.Time) TaskQueue {
	batchSize = max(batchSize, 1)
	fallbackAt := now
	if s.hasActivePlacementLease(now) {
		fallbackAt = now.Add(pendingPlacementFallbackWait)
	}
	return TaskQueue{
		Reason:    i18n.T(s.lang(ctx), "assistant-tasks.placement_waiting"),
		Key:       pendingPlacementQueueKey,
		QueuedAt:  now,
		NextAt:    fallbackAt,
		Placement: &taskPlacementWait{Version: 1, BatchID: planID, BatchSize: batchSize, BatchIndex: batchIdx, EnqueuedAt: now, FallbackAt: fallbackAt, Notified: true},
	}
}

// placementWaitReason is the latest persisted diagnosis, or the initial scheduling
// message before the first placement attempt.
func (s *Service) placementWaitReason(ctx context.Context, task *PlanTask) string {
	if task == nil || task.Queue == nil || task.Queue.Key != pendingPlacementQueueKey {
		return ""
	}
	if reason := task.queueReason(); reason != "" {
		return reason
	}
	return i18n.T(s.lang(ctx), "assistant-tasks.placement_waiting")
}

func (s *Service) pendingPlacementPending(ctx context.Context, t Todo) bool {
	if t.ID == "" {
		return false
	}
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for _, pt := range p.Tasks {
			if pt.TodoID == t.ID && pt.Queue != nil && pt.Queue.Key == pendingPlacementQueueKey {
				return true
			}
		}
	}
	return false
}

func (s *Service) placementVisibleToExtensions(ctx context.Context, todoID string) bool {
	if todoID == "" {
		return false
	}
	return s.todoVerdicts(ctx, []string{todoID}, nil, nil)[todoID] == todoShown
}

func (s *Service) emitPlacementPending(planID, todoID string, batchSize int) {
	if planID == "" || todoID == "" || batchSize <= 0 {
		return
	}
	ev := assistantwire.PlacementPendingEvent{PlanID: assistantwire.PlanID(planID), TodoID: wireids.TodoID(todoID), BatchSize: batchSize}
	if pub, ok := s.hub.(placementEventPublisher); ok {
		if err := pub.PlacementEvent(assistantwire.EventPlacementPending, ev); err != nil {
			s.logf("placement: event %s: %v", todoID, err)
		}
		return
	}
	if pub, ok := s.hub.(todoEventPublisher); ok {
		if err := pub.TodoEvent(assistantwire.EventPlacementPending, ev); err != nil {
			s.logf("placement: event %s: %v", todoID, err)
		}
	}
}

func (s *Service) onPendingPlacementEnqueued(ctx context.Context, planID, todoID string, batchSize int) {
	now := s.placementNow()
	visible := s.placementVisibleToExtensions(ctx, todoID)
	activeLease := s.hasActivePlacementLease(now)
	s.logf("task %s: placement queue: enqueued (plan %s, visible=%t, active_lease=%t)", todoID, planID, visible, activeLease)
	if visible {
		s.emitPlacementPending(planID, todoID, batchSize)
	}
	needsImmediate := !visible || !activeLease
	if s.placementSched.loopRunning.Load() {
		s.wakePendingPlacement()
		return
	}
	s.placementSched.mu.Lock()
	manual := s.placementSched.manualSweep
	s.placementSched.mu.Unlock()
	if needsImmediate && !manual {
		s.taskStarting.Add(1)
		go func() {
			defer s.taskStarting.Add(-1)
			s.sweepPendingPlacement(s.runCtx())
		}()
	}
}

// placementFallbackLoop resumes persisted pending_placement tasks across hub restarts and drives 0s/15s fallback and 30m timeouts.
func (s *Service) placementFallbackLoop(ctx context.Context) {
	s.placementSched.loopRunning.Store(true)
	defer s.placementSched.loopRunning.Store(false)
	placementrank.RunDurationWakeLoop(ctx, s.placementWakeChan(), placementIdleSweep, s.sweepPendingPlacement)
}

// sweepPendingPlacement runs one pass over persisted pending_placement tasks and returns when the next check is due.
func placementBatchIndex(q *TaskQueue) int {
	if q != nil && q.Placement != nil {
		return q.Placement.BatchIndex
	}
	return 0
}

func (s *Service) sweepPendingPlacement(ctx context.Context) time.Duration {
	cctx, cancel := context.WithTimeout(ctx, taskFailTimeout)
	defer cancel()
	if err := s.ensureTodosLoaded(cctx); err != nil {
		s.logf("placement queue: load todos: %v", err)
		return placementIdleSweep
	}
	now := s.placementNow()
	activeLease := s.hasActivePlacementLease(now)
	nextWake := placementIdleSweep
	type placementEntry struct {
		plan *TaskPlan
		idx  int
		pt   PlanTask
		todo Todo
	}
	var entries []placementEntry
	for _, p := range s.queueCandidatePlans(cctx) {
		if p.State != planStarted {
			continue
		}
		for i := range p.Tasks {
			if q := p.Tasks[i].Queue; q != nil && q.Key == pendingPlacementQueueKey {
				td, _ := s.todoNow(p.Tasks[i].TodoID)
				entries = append(entries, placementEntry{plan: p, idx: i, pt: p.Tasks[i], todo: td})
			}
		}
	}
	if prioritizeOwnerRequestsOf(s.settings(cctx)) && len(entries) > 1 {
		slices.SortStableFunc(entries, func(a, b placementEntry) int {
			return autonomy.ComparePlacementEntry(true,
				a.todo.OwnerRequested, a.todo.OwnerPriorityOverride, a.todo.Priority, a.pt.Queue.QueuedAt, placementBatchIndex(a.pt.Queue), a.plan.ID, a.pt.TodoID,
				b.todo.OwnerRequested, b.todo.OwnerPriorityOverride, b.todo.Priority, b.pt.Queue.QueuedAt, placementBatchIndex(b.pt.Queue), b.plan.ID, b.pt.TodoID)
		})
	}
	for _, e := range entries {
		func() {
			p, i, pt := e.plan, e.idx, e.pt
			q := pt.Queue
			todo, ok := s.todoNow(pt.TodoID)
			if !ok || todo.DoneAt != nil || todo.Cancelled() || db.TodoPutOff(todo.SomedayUntil) {
				s.placementSched.cooldowns.ClearTask(pt.TodoID)
				placementrank.WithWriteContext(ctx, func(wctx context.Context) {
					if err := s.patchPlanTask(wctx, p.ID, i, func(t *PlanTask) {
						if t.Queue != nil && t.Queue.Key == pendingPlacementQueueKey {
							t.Queue = nil
						}
					}); err != nil {
						s.logf("task %s: placement queue: clear ended task: %v", pt.TodoID, err)
					}
				})
				return
			}
			pw := cmp.Or(q.Placement, &taskPlacementWait{Version: 1, BatchID: p.ID, BatchSize: 1, EnqueuedAt: q.QueuedAt, FallbackAt: q.NextAt})
			deadlineDue := now.Sub(q.QueuedAt) >= admissionQueueMaxWait
			if deadlineDue && !pw.CapacityOnly {
				s.placementSched.cooldowns.ClearTask(pt.TodoID)
				placementrank.WithFailWriteContext(ctx, func(wctx context.Context) {
					s.failQueuedStart(wctx, p, i, pt, q)
				})
				return
			}
			if pw.CapacityOnly && deadlineDue {
				s.noticeAdmissionWait(ctx, p.ID, pt, *q, now, "assistant-tasks.admission_queue_waiting_supervision")
			}
			if !pw.DeferUntil.IsZero() && pw.DeferUntil.After(now) {
				nextWake = placementrank.ClampSweepWake(nextWake, admissionQueueMaxWait, pw.DeferUntil.Sub(now), pw.CapacityOnly, q.QueuedAt, now)
				return
			}
			pctx, cancelProbe := placementrank.ProbeContext(ctx)
			defer cancelProbe()
			visible := s.placementVisibleToExtensions(pctx, pt.TodoID)
			if activeLease && visible && !pw.DeferUntil.IsZero() && !pw.Notified {
				placementrank.WithWriteContext(pctx, func(wctx context.Context) {
					s.emitPlacementPending(p.ID, pt.TodoID, max(pw.BatchSize, 1))
					_ = s.patchPlanTask(wctx, p.ID, i, func(t *PlanTask) {
						if t.Queue != nil && t.Queue.Key == pendingPlacementQueueKey && t.Queue.Placement != nil && t.Queue.Placement.Version == pw.Version {
							t.Queue.Placement.Notified = true
						}
					})
				})
			}
			if pw.FallbackAt.After(now) && !(q.Attempt == 0 && (!visible || !activeLease)) {
				nextWake = placementrank.ClampSweepWake(nextWake, admissionQueueMaxWait, pw.FallbackAt.Sub(now), pw.CapacityOnly, q.QueuedAt, now)
				return
			}
			s.runPlacementFallback(pctx, p, i, pt, pw.Version, now)
			nextWake = placementrank.ClampSweepWake(nextWake, admissionQueueMaxWait, pendingPlacementRetryInterval, pw.CapacityOnly, q.QueuedAt, now)
		}()
	}
	return nextWake
}

// fallbackTaskLauncher is the launcher a deferred task would start on machine, judged by the selection ResolveLaunch
// starts it with (models.TaskStartLauncher): its own launcher, else its tier's pick on that machine, else its direction
// lead's pin or its space's default, else the profile's balanced pool, else agent.new. The fallback's candidate filter
// must judge this launcher so a task without an explicit launcher never gets recommended a computer whose resolved
// launcher is missing or unhealthy, which would reject the assignment every 30s until the 30m queue deadline.
func (s *Service) fallbackTaskLauncher(ctx context.Context, pt PlanTask, machine string) (string, error) {
	return s.models().TaskStartCompatibility(ctx, s.planTaskLaunchReq(ctx, &pt), machine)
}

const placementHerdrUnavailable = "assistant-tasks.placement_hit_herdr_unavailable"

// placementHerdrBlocked asks a shortlisted terminal host whether the fitted launcher can start. The connection-time
// engine list can be stale, and a stopped server may be startable. Older nodes, timeouts and inconclusive probes
// leave the decision to the normal start path.
func (s *Service) placementHerdrBlocked(ctx context.Context, m Device, task PlanTask, resolved assistantwire.ResolvedLaunchWire, fit models.StartAgent) bool {
	host := cmp.Or(resolved.Host, task.Host, task.backendHost(), s.taskWorktreeKind(ctx, &task), m.Engine)
	return s.placementHerdrBlockedHost(ctx, m.ID, host, fit)
}

// placementHerdrBlockedHost asks a machine's terminal host whether a launcher of fit's provenance can start there.
func (s *Service) placementHerdrBlockedHost(ctx context.Context, machineID, host string, fit models.StartAgent) bool {
	if host != proto.EngineHerdr && host != proto.EngineHerdrBoth {
		return false
	}
	if !models.IsTerminalLauncherSource(fit.Source, fit.Agent) || !s.nodeAnnounced(machineID, nodeproto.HerdrServer) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var status struct {
		StartBlocked bool `json:"start_blocked"`
	}
	return s.call(ctx, machineID, "herdr.server.status", map[string]bool{"check_start": true}, &status) == nil && status.StartBlocked
}

// placementHerdrBlockedProbe runs the readiness check from the read-only candidate probe, where only the fitted
// launcher's name is known. The launcher's provenance comes from the machine's own list; an unknown launcher leaves
// the decision to the assign gate and the normal start path.
func (s *Service) placementHerdrBlockedProbe(ctx context.Context, pt PlanTask, machineID, launcher string) bool {
	m, ok := s.device(ctx, machineID)
	if !ok {
		return false
	}
	host := cmp.Or(pt.Host, pt.backendHost(), s.taskWorktreeKind(ctx, &pt), m.Engine)
	return s.placementHerdrBlockedHost(ctx, machineID, host, s.models().RetrySourceAgent(ctx, machineID, launcher))
}

// recommendPlanMachine is the read-only portion of placement. An owner
// reviewing permissions and a queued task use the same constraints and ranking.
func (s *Service) recommendPlanMachine(ctx context.Context, pt PlanTask, pl *placement) (Device, bool) {
	ranked := recommendPlanMachines(ctx, s, pt, pl)
	if len(ranked) == 0 {
		return Device{}, false
	}
	return ranked[0], true
}

func recommendPlanMachines(ctx context.Context, s *Service, pt PlanTask, pl *placement) []Device {
	pctx := placementrank.WithManifestConstraints(context.WithValue(ctx, placementKey{}, pl), pt.PlacementConstraints)
	workload := placementrank.TaskWorkload(pt.PlacementConstraints)
	now, allowForced := s.placementNow(), pt.placementForceReason() != ""
	suitable := func(checkPresence bool, onlyMissing map[string]bool) func(context.Context, Device) bool {
		return func(probeCtx context.Context, d Device) bool {
			if onlyMissing != nil && !onlyMissing[d.ID] {
				return false
			}
			probePl := cmp.Or(placementOf(probeCtx), pl)
			if !allowForced {
				if v, ok := s.currentPlacementMachineVerdict(d.ID, now); ok && v.Level == placementMachineVerdictBlocked {
					probePl.hit(d.ID, "machine_blocked_by_scheduler", nil)
					return false
				}
			}
			eligible, structural := s.devicePassesPlacementHardConstraints(probeCtx, pt, d, checkPresence, probePl)
			if structural && probePl != nil {
				probePl.considered = append(probePl.considered, d.ID)
			}
			return eligible && (pl.startable == nil || pl.startable(d.ID))
		}
	}
	ranked := recommendMachines(pctx, s, "", suitable(true, nil), workload)
	if len(ranked) == 0 && pt.Launcher == "" && pt.Tier == "" && pl != nil {
		if retry := placementrank.RetryMissingLauncherTargets(func(fn func(machine string, hits []string, clearMissing func())) {
			for i := range pl.Candidates {
				c := &pl.Candidates[i]
				keys := make([]string, len(c.Hits))
				for j, h := range c.Hits {
					keys[j] = h.Key
				}
				fn(c.Machine, keys, func() {
					c.Hits = slices.DeleteFunc(c.Hits, func(h placementHit) bool { return h.Key == "launcher_missing" })
				})
			}
		}); len(retry) > 0 {
			ranked = recommendMachines(pctx, s, "", suitable(false, retry), workload)
		}
	}
	return ranked
}

func isSharedLimitErr(err error) bool {
	var denied *admissionDeniedError
	return errors.As(err, &denied) && admissionline.SharedLimit(denied.reason)
}

func placementCapacityOnly(pl *placement, assignErr error) bool {
	key := ""
	if denied := (*admissionDeniedError)(nil); errors.As(assignErr, &denied) && denied.reason != nil {
		key = denied.reason.Key
	}
	hits := make(map[string][]string, len(pl.Candidates))
	for _, c := range pl.Candidates {
		keys := make([]string, len(c.Hits))
		for j, h := range c.Hits {
			keys[j] = h.Key
		}
		hits[c.Machine] = keys
	}
	return placementrank.CapacityOnlyFromHits(hits, key)
}

func (s *Service) runPlacementFallback(ctx context.Context, p *TaskPlan, idx int, pt PlanTask, version int, now time.Time) {
	doneInFlight, acquired := s.placementSched.inFlight.Acquire(pt.TodoID)
	if !acquired {
		return
	}
	defer doneInFlight()

	pl := newPlacement("auto", "enforce")
	pl.TaskID = pt.TodoID
	pctx := context.WithValue(s.withVisitorOrigin(ctx, p.Conversation), placementKey{}, pl)

	var failReason, lastMachine string
	var assignErr error
	assignCandidate := func(aCtx context.Context, machineID string, probeTimeout time.Duration) (placementrank.AssignFailureOutcome, error) {
		pl.Headroom = s.machineHeadroom(machineID)
		_, outcome, err := s.assignPendingPlacementChecked(aCtx, p.ID, p.Conversation, idx, pt, machineID, version, placementReasonFallback, placementrank.FormatAutoSelectionReason(s.lang(ctx), pl.Headroom), pl, probeTimeout)
		return outcome, err
	}
	policy := placementrank.ResolveSlowCandidatePolicy(s.admissionSettings(pctx).SlowCandidateBackoff)
	if policy.Enabled() && s.preparedWorkspaceMachine(pt) == "" {
		mctx := placementrank.WithManifestConstraints(pctx, pt.PlacementConstraints)
		var localDirs sync.Map
		ranked := rankedAdmissionCandidatesWithCtx(mctx, s, "", func(probeCtx context.Context, d Device) bool {
			dir, ok := s.devicePassesPlacementLocalChecks(probeCtx, pt, d, cmp.Or(placementOf(probeCtx), pl))
			if ok {
				localDirs.Store(d.ID, dir)
			}
			return ok
		}, placementrank.TaskWorkload(pt.PlacementConstraints))
		rankedIDs := make([]string, len(ranked))
		for i, r := range ranked {
			rankedIDs[i] = r.d.ID
		}
		assignCtx, cancelAssign, _ := s.placementAssignBudgetContext(pctx)
		defer cancelAssign()
		res := placementrank.RunSlowCandidateFallback(pctx, assignCtx, time.Now, s.placementNow, pt.TodoID, rankedIDs, s.canonical,
			pt.Launcher == "" && pt.Tier == "", policy, &s.placementSched.cooldowns,
			func(id string) { pl.hit(id, "candidate_cooldown", nil) },
			func(id string) { pl.hit(id, "node_rpc_timeout", nil) },
			func(probeCtx context.Context, machineID string, checkPresence bool) placementrank.ProbeCandidateResult {
				dir, _ := localDirs.Load(machineID)
				dirStr, _ := dir.(string)
				eligible, structural, missing, timedOut := s.probePlacementCandidate(probeCtx, pctx, pt, machineID, dirStr, checkPresence, true, pl)
				if structural {
					pl.considered = append(pl.considered, machineID)
				}
				return placementrank.NewProbeCandidateResult(eligible && (pl.startable == nil || pl.startable(machineID)), missing, timedOut)
			},
			func(aCtx context.Context, machineID string, probeTimeout time.Duration) placementrank.AssignCandidateResult {
				outcome, err := assignCandidate(aCtx, machineID, probeTimeout)
				return placementrank.NewAssignCandidateResult(err == nil, outcome, err)
			})
		if res.Assigned() || res.ParentCanceled() || res.VersionConflict() {
			return
		}
		lastMachine, assignErr = res.LastMachine(), res.LastErr()
	} else {
		candidates := recommendPlanMachines(pctx, s, pt, pl)
		ids := make([]string, len(candidates))
		for i, c := range candidates {
			ids[i] = c.ID
		}
		res := placementrank.RunDefaultCandidateFallback(pctx, ids, isSharedLimitErr, func(machineID string) (placementrank.AssignFailureOutcome, error) {
			return assignCandidate(pctx, machineID, 0)
		})
		if res.Assigned() || res.ParentCanceled() || res.VersionConflict() {
			return
		}
		lastMachine, assignErr = res.LastMachine(), res.LastErr()
	}
	if assignErr != nil {
		failReason = clip(oneLine(s.placementLocalizedErr(ctx, assignErr)), placementMaxReasonRunes)
	} else {
		failReason = s.placementNoMatchReason(ctx, pl)
	}

	retryAt := now.Add(pendingPlacementRetryInterval)
	capacityOnly := placementCapacityOnly(pl, assignErr)
	attempt, updated := 0, false
	writeCtx, cancelWrite := placementrank.WriteContext(ctx)
	defer cancelWrite()
	if err := s.patchPlanTask(writeCtx, p.ID, idx, func(t *PlanTask) {
		if t.TodoID != pt.TodoID || t.Queue == nil || t.Queue.Key != pendingPlacementQueueKey {
			return
		}
		if t.Queue.Placement == nil {
			t.Queue.Placement = &taskPlacementWait{Version: version, BatchID: p.ID, BatchSize: 1, EnqueuedAt: t.Queue.QueuedAt}
		}
		if t.Queue.Placement.Version != version {
			return
		}
		t.Queue.Attempt, t.Queue.QueuedAt = placementrank.NextFallbackWait(t.Queue.Placement.CapacityOnly, capacityOnly, t.Queue.Attempt, t.Queue.QueuedAt, now)
		attempt = t.Queue.Attempt
		t.Queue.Reason, t.Queue.NextAt = failReason, retryAt
		pw := t.Queue.Placement
		pw.Version, pw.LastReason, pw.DeferUntil, pw.FallbackAt, pw.Notified, pw.CapacityOnly = pw.Version+1, failReason, time.Time{}, retryAt, true, capacityOnly
		pl.ReasonKey, pl.Reason, pl.WaitAt = pendingPlacementQueueKey, failReason, retryAt
		t.Placement = pl
		updated = true
	}); err != nil {
		s.logf("task %s: placement fallback requeue: %v", pt.TodoID, err)
		return
	}
	if updated {
		if assignErr != nil {
			s.logf("task %s: placement queue (attempt %d): assign %s failed: %s", pt.TodoID, attempt, lastMachine, failReason)
		} else {
			s.logf("task %s: placement queue (attempt %d): %s [%s]", pt.TodoID, attempt, failReason, placementDiagnosticLog(pl))
		}
	}
}

func (s *Service) placementAssignBudgetContext(ctx context.Context) (context.Context, context.CancelFunc, time.Duration) {
	budget := placementAssignRPCBudgetDefault
	s.placementSched.mu.Lock()
	if s.placementSched.assignRPCBudget > 0 {
		budget = s.placementSched.assignRPCBudget
	}
	s.placementSched.mu.Unlock()
	return placementrank.AssignBudgetContext(ctx, budget)
}

type placementAssignResult struct {
	PlanID      string   `json:"plan_id"`
	TodoID      string   `json:"todo_id"`
	Machine     string   `json:"machine"`
	Cwd         string   `json:"cwd"`
	PlacementID string   `json:"placement_id"`
	Warnings    []string `json:"warnings,omitempty"`
}

// assignPendingPlacement verifies every kernel hard constraint and atomically claims an admission slot (claimIfAllowed)
// before CAS-committing the target machine into the plan and launching the Agent asynchronously.
func (s *Service) assignPendingPlacement(ctx context.Context, planID, conversation string, idx int, pt PlanTask, targetMachine string, expectedVersion int, reasonKey, reason string, audit *placement) (*placementAssignResult, error) {
	res, _, err := s.assignPendingPlacementChecked(ctx, planID, conversation, idx, pt, targetMachine, expectedVersion, reasonKey, reason, audit, 0)
	return res, err
}

func (s *Service) assignPendingPlacementChecked(ctx context.Context, planID, conversation string, idx int, pt PlanTask, targetMachine string, expectedVersion int, reasonKey, reason string, audit *placement, stage1Timeout time.Duration) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
	ctx, cancel, budget := s.placementAssignBudgetContext(s.withVisitorOrigin(ctx, conversation))
	defer cancel()
	requestCtx := placementrank.AssignRequestContext(ctx)
	stage1Ctx := ctx
	var cancelStage1 context.CancelFunc = func() {}
	if stage1Timeout > 0 {
		var ok bool
		stage1Ctx, cancelStage1, ok = placementrank.CandidateProbeContext(requestCtx, ctx, time.Now(), stage1Timeout)
		if !ok {
			return nil, placementrank.NewAssignFailureOutcome(true, false, false, false, requestCtx.Err() != nil, ctx.Err() != nil), placementrank.NodeRPCTimeout(targetMachine, budget)
		}
		defer cancelStage1()
	}
	stage1Fail := func(err error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		return nil, placementrank.NewAssignFailureOutcome(false, false, false, false, requestCtx.Err() != nil, ctx.Err() != nil), err
	}
	stage1RefusalFail := func(err error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		return nil, placementrank.NewAssignRefusalOutcome(false, requestCtx.Err() != nil, ctx.Err() != nil), err
	}
	stage1TimeoutFail := func(machine string, cause error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		return nil, placementrank.NewAssignFailureOutcome(true, false, false, false, requestCtx.Err() != nil, ctx.Err() != nil), placementrank.AssignRPCError(stage1Ctx, machine, budget, cause)
	}
	stage2Fail := func(timedOut bool, err error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		return nil, placementrank.NewAssignFailureOutcome(timedOut, true, false, false, requestCtx.Err() != nil, ctx.Err() != nil), err
	}
	if placementrank.AssignRPCError(stage1Ctx, targetMachine, budget, nil) != nil {
		return stage1TimeoutFail(targetMachine, nil)
	}
	inventory, readErr := s.deviceInventoryWithErr(stage1Ctx)
	if readErr != nil {
		return stage1Fail(placementrank.NewHTTPError(http.StatusServiceUnavailable, apierr.NodeCode(readErr), readErr, nil))
	}
	m, ok := machineNamed(inventory.Devices, targetMachine)
	if !ok {
		return stage1Fail(placementrank.NewHTTPError(http.StatusUnprocessableEntity, "unknown_machine", fmt.Errorf("unknown machine %q", targetMachine), nil))
	}
	if !m.Reachable {
		if isTimeout, uerr := placementrank.ClassifyTargetUnreachable(m.Online, m.StatusTimedOut, firstNonEmpty(m.Name, m.ID), machineOffline(firstNonEmpty(m.Name, m.ID)), machineUnavailable(m)); isTimeout {
			return stage1TimeoutFail(m.ID, uerr)
		} else {
			return stage1Fail(uerr)
		}
	}
	if err := s.enforcePlacementMachineVerdict(stage1Ctx, &pt, m.ID, false); err != nil {
		return stage1Fail(err)
	}
	if hitKey, _, err := s.machineMatchesPlacementConstraints(stage1Ctx, pt, m); err != nil {
		if placementrank.AssignRPCError(stage1Ctx, m.ID, budget, err) != nil {
			return stage1TimeoutFail(m.ID, err)
		}
		return stage1Fail(placementrank.NewHTTPError(http.StatusUnprocessableEntity, "constraint_violated", err, map[string]any{"constraint": hitKey}))
	}

	candidate := pt
	candidate.Machine = m.ID
	scratchOrSpace := candidate.scratchWorkspace() || candidate.spaceWorkspace()
	expandedCwd, failKey := placementrank.CheckCandidateWorkspaceLocal(candidate.Cwd, scratchOrSpace, m, assistantWorkspace)
	if werr := placementrank.ClassifyLocalWorkspaceFailure(failKey, firstNonEmpty(m.Name, m.ID), candidate.Cwd, func() error {
		return spacework.ScratchUnsupportedError(s.lang(ctx), firstNonEmpty(m.Name, m.ID))
	}); werr != nil {
		return stage1Fail(werr)
	}
	if !scratchOrSpace {
		candidate.Cwd = expandedCwd
		if candidate.Cwd != "" && !candidate.backendWorkspace() {
			if status := s.taskDirectoryStatus(stage1Ctx, m.ID, candidate.Cwd); status == "node_rpc_timeout" {
				return nil, placementrank.NewAssignFailureOutcome(true, false, false, false, requestCtx.Err() != nil, ctx.Err() != nil), placementrank.NodeRPCTimeout(m.ID, budget)
			} else if status != "" {
				return stage1Fail(placementrank.NewHTTPError(http.StatusUnprocessableEntity, status, i18n.Err("assistant-tasks.placement_"+status, i18n.Args{
					"directory": candidate.Cwd, "machine": firstNonEmpty(m.Name, m.ID),
				}), nil))
			}
		}
	}

	// Launcher fitting, speed/readonly/mode checks, and launcher health verification on the chosen computer.
	asked := ""
	if candidate.CallerPermission != nil {
		asked = strings.TrimSpace(*candidate.CallerPermission)
	}
	own := candidate.launchPick()
	stage1OrTimeout := func(code string, err error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		if placementrank.AssignRPCError(stage1Ctx, m.ID, budget, err) != nil {
			return stage1TimeoutFail(m.ID, err)
		}
		return stage1Fail(placementrank.NewHTTPError(http.StatusUnprocessableEntity, code, err, nil))
	}
	resolved, _, fit, _, err := s.resolvePlanTask(stage1Ctx, &candidate, launchadapt.DraftFromTaskPlan, s.taskKeep(stage1Ctx, &candidate))
	if err != nil {
		return stage1OrTimeout("launcher_unavailable", err)
	}
	if err := s.checkRolePipelineMachine(stage1Ctx, candidate, m.ID, false, false); err != nil {
		return stage1OrTimeout("launcher_unavailable", err)
	}
	resolvedLauncher := cmp.Or(resolved.LegacyLauncher, resolved.Runtime)
	if mode := dispatchcap.TaskWorkspaceMode(candidate.Capability, resolved, candidate.CallerPermission, candidate.Readonly); mode != "" && !candidate.preservePermission {
		candidate.Permission, candidate.preservePermission = mode, true
	}
	configuredMode := resolved.ConfiguredLegacyMode()
	if !candidate.preservePermission {
		if candidate.CallerPermission != nil {
			candidate.Permission = *candidate.CallerPermission
			candidate.normalizeReadonlyPermission(s.settings(stage1Ctx).Permissions.Readonly())
		}
		candidate.Permission = dispatchcap.TaskDefault(fit, candidate.Readonly, candidate.Permission, configuredMode, nil)
	}
	takesModes := fit.TakesModes()
	if !takesModes {
		if err := models.StartModesRefused(cmp.Or(candidate.Launcher, resolvedLauncher), fit.Agent, asked, own.Effort); err != nil {
			return stage1Fail(placementrank.NewHTTPError(http.StatusUnprocessableEntity, "launcher_unavailable", err, nil))
		}
		if asked != "" {
			candidate.Permission = ""
		}
	}
	if !models.StartTakesEffort(fit.Agent) {
		candidate.Effort = ""
	}
	if candidate.Permission == "" && takesModes {
		candidate.Permission = s.taskPermission(stage1Ctx, m.ID, nil)
	}
	// Name the resolved launcher and model, not the task's possibly empty fields: a default-launcher task must never
	// format a blank launcher in fixed_launcher_unhealthy, nor a tier task's model_route gate judge no model.
	// The candidate filter judges the same target, so it never selects a computer this gate then refuses (#45309).
	checkedLauncher, checkedModel, _ := s.models().PlacementLauncherTarget(stage1Ctx, s.planTaskLaunchReq(stage1Ctx, &candidate), m.ID,
		s.models().StartLauncher(stage1Ctx, cmp.Or(candidate.Launcher, resolvedLauncher)), resolved.EffectiveModel(), false)
	r, bad := s.models().LauncherUnusableNowFor(stage1Ctx, m.ID, checkedLauncher, checkedModel)
	if placementrank.AssignRPCError(stage1Ctx, m.ID, budget, nil) != nil {
		return stage1TimeoutFail(m.ID, nil)
	}
	if bad {
		return stage1Fail(placementrank.NewHTTPError(http.StatusUnprocessableEntity, "launcher_unavailable", i18n.Err("assistant-tasks.fixed_launcher_unhealthy", i18n.Args{
			"machine": m.ID, "launcher": checkedLauncher, "reason": r.Error,
		}), nil))
	}
	if s.placementHerdrBlocked(stage1Ctx, m, candidate, resolved, fit) {
		if audit != nil {
			audit.hit(m.ID, placementHerdrUnavailable, nil)
		}
		return stage1RefusalFail(placementrank.NewHTTPError(http.StatusUnprocessableEntity, "engine_missing", i18n.Err(placementHerdrUnavailable), nil))
	}
	if placementrank.AssignRPCError(stage1Ctx, m.ID, budget, nil) != nil {
		return stage1TimeoutFail(m.ID, nil)
	}
	cancelStage1()
	// Stage 2: workspace preparation and admission claim. Once resolveTaskWorkspace runs, automatic failover stops.
	if err := s.resolveTaskWorkspace(ctx, &candidate); err != nil {
		timedOut, werr := placementrank.ClassifyResolveWorkspace(ctx, m.ID, budget, err, func(e error) string {
			var re *rpc.Error
			if errors.As(e, &re) {
				return re.Code
			}
			return ""
		})
		return stage2Fail(timedOut, werr)
	}
	s.resolveTaskRepo(ctx, &candidate)
	if timeout := placementrank.AssignRPCError(ctx, m.ID, budget, nil); timeout != nil {
		return stage2Fail(true, timeout)
	}

	pl := newPlacement("auto", "enforce")
	if audit != nil {
		cp := *audit
		cp.Candidates = audit.cloneCandidates()
		pl = &cp
	}
	if pt.Placement != nil && pt.Placement.ID != "" && pt.Placement.isPending() {
		pl.ID, pl.At = pt.Placement.ID, cmp.Or(pt.Placement.At, pl.At)
	}
	pl.TaskID = pt.TodoID
	pl.markPending(m.ID)
	pl.ReasonKey = reasonKey
	pl.Reason = clip(oneLine(reason), placementMaxReasonRunes)
	pl.candidate(m.ID)

	// Atomic admission gate & slot claim. Released on any failure or CAS conflict; handed to runPlanTaskStart on success.
	var release func()
	releaseTransferred := false
	defer func() {
		if release != nil && !releaseTransferred {
			release()
		}
	}()
	if s.devs != nil && admissionline.AdmissionEnabled(s.admissionSettings(ctx)) {
		cfg := s.admissionSettings(ctx)
		direction := s.taskDirection(ctx, &candidate)
		launcher := s.models().StartLauncher(ctx, cmp.Or(candidate.Launcher, resolvedLauncher))
		lim := s.withPoolLimit(ctx, s.limitsForAt(ctx, s.placementNow(), m.ID, direction, candidate.Project, cfg).WithLauncher(cfg, launcher), candidate.Pool, launcher)
		lim = lim.WithWorkload(placementrank.TaskWorkload(candidate.PlacementConstraints))
		if candidate.PlacementConstraints != nil {
			lim = lim.WithResourceLock(candidate.PlacementConstraints.ResourceLock)
		}
		var violation *i18n.Message
		release, violation = s.claimIfAllowed(context.WithValue(ctx, placementKey{}, pl), m.ID, direction, lim)
		if violation != nil {
			if timeout := placementrank.AssignRPCError(ctx, m.ID, budget, nil); timeout != nil {
				return stage2Fail(true, timeout)
			}
			return stage2Fail(false, placementrank.NewHTTPError(http.StatusUnprocessableEntity, "admission_refused", s.admissionRefused(context.WithValue(ctx, placementKey{}, pl), &candidate, direction, launcher, violation), nil))
		}
	}

	if pl.Reason != "" {
		candidate.noteWhy(pl.Reason)
	}
	candidate.Placement = pl

	todo, _ := s.todoNow(pt.TodoID)
	readiness, readinessErr := s.taskTodoReadiness(ctx, todo, pt)
	if readinessErr != nil {
		s.logf("task %s: placement queue: read prerequisites: %v", pt.TodoID, readinessErr)
	}
	blocked := readinessErr != nil || !readiness.ready()
	// The bounded context ends before the CAS commit. A late timeout must never turn a committed assignment into a 503
	// or leave a launch running behind that response; once the CAS starts, its outcome is authoritative.
	if timeout := placementrank.AssignRPCError(ctx, m.ID, budget, nil); timeout != nil {
		return stage2Fail(true, timeout)
	}
	if err := s.enforcePlacementMachineVerdict(ctx, &candidate, m.ID, false); err != nil {
		return stage2Fail(false, err)
	}
	ctx = requestCtx

	wasRetry := false
	casResult := "not_pending"
	currentVersion := 0
	currentMachine := ""
	applyPatch := func(live *PlanTask) {
		if live.TodoID != pt.TodoID {
			casResult = "not_found"
			return
		}
		if live.Queue == nil || live.Queue.Key != pendingPlacementQueueKey {
			casResult = "already_assigned"
			currentMachine = live.Machine
			return
		}
		liveVer := 1
		if live.Queue.Placement != nil && live.Queue.Placement.Version > 0 {
			liveVer = live.Queue.Placement.Version
		}
		if liveVer != expectedVersion {
			casResult = "version_mismatch"
			currentVersion = liveVer
			return
		}
		wasRetry = live.Queue.Retry
		live.Machine, live.ForceMachine, live.ForceReason = candidate.Machine, candidate.ForceMachine, candidate.ForceReason
		live.Cwd, live.Repo, live.Workspace = candidate.Cwd, candidate.Repo, candidate.Workspace
		live.WorkspaceResolved, live.WorkspaceInferred = candidate.WorkspaceResolved, candidate.WorkspaceInferred
		live.Launcher, live.Model, live.Effort, live.Speed, live.Tier = candidate.Launcher, candidate.Model, candidate.Effort, candidate.Speed, candidate.Tier
		live.Permission, live.Why, live.Placement = candidate.Permission, candidate.Why, pl
		if blocked {
			q := s.blockerWaitQueue(ctx, readiness.refs())
			q.Retry = wasRetry
			live.Queue = q
			live.Placement = queuedPlacement(*live, q)
			pl = live.Placement
		} else {
			live.Queue = nil
		}
		casResult = "ok"
	}
	commitFail := func(conflict bool, err error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		return nil, placementrank.NewAssignFailureOutcome(false, true, true, conflict, requestCtx.Err() != nil, false), err
	}
	if !candidate.OwnerStarted {
		var patchErr error
		for attempt := 0; attempt < 2; attempt++ {
			revBlocked, standingRev, revErr := standingRevocationBlocksTask(ctx, s, candidate)
			if revErr != nil {
				return commitFail(false, fmt.Errorf("read standing authorizations: %w", revErr))
			}
			if revBlocked {
				return commitFail(false, placementrank.StandingRevokedError(false))
			}
			casResult = "not_pending"
			_, patchErr = s.editPlanTask(ctx, planID, idx, &standingRev, func(pt *PlanTask) error { applyPatch(pt); return nil })
			if errors.Is(patchErr, db.ErrSettingRevisionConflict) {
				if attempt == 0 {
					continue
				}
				return commitFail(false, placementrank.StandingRevokedError(true))
			}
			break
		}
		if patchErr != nil {
			return commitFail(false, patchErr)
		}
	} else if err := s.patchPlanTask(ctx, planID, idx, applyPatch); err != nil {
		return commitFail(false, err)
	}
	if casResult != "ok" {
		return commitFail(casResult == "version_mismatch" || casResult == "already_assigned", placementrank.CASError(casResult, expectedVersion, currentVersion, currentMachine))
	}

	s.placementSched.cooldowns.ClearTask(pt.TodoID)
	s.savePlacement(ctx, pl)
	if blocked {
		s.logf("task %s: placed on %s and waiting for prerequisites", pt.TodoID, m.ID)
	} else {
		s.logf("task %s: placement queue: assigned to %s (%s)", pt.TodoID, m.ID, pl.Reason)
		candidate.Queue = nil
		candidate.admissionRelease = release
		candidate.admissionClaimMachine = m.ID
		releaseTransferred = true
		s.startPlanTaskAsync(planID, conversation, idx, candidate, wasRetry, nil)
	}
	assignedCwd := candidate.Cwd
	if assignedCwd == "" && candidate.WorkspaceResolved != nil {
		assignedCwd = candidate.WorkspaceResolved.Path
	}
	return &placementAssignResult{
		PlanID: planID, TodoID: pt.TodoID, Machine: m.ID, Cwd: assignedCwd, PlacementID: pl.ID,
		Warnings: slices.Clone(candidate.schedulerWarnings),
	}, placementrank.AssignFailureOutcome{}, nil
}

func (s *Service) findPendingPlacementTask(ctx context.Context, todoID string) (*TaskPlan, int, PlanTask, bool) {
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for i, pt := range p.Tasks {
			if pt.TodoID == todoID {
				return p, i, pt, true
			}
		}
	}
	if todo, ok := s.todoNow(todoID); ok {
		if p, i, err := s.currentPlanAssignment(ctx, todo); err == nil {
			return p, i, p.Tasks[i], true
		}
	}
	return nil, 0, PlanTask{}, false
}

func (s *Service) deferPendingPlacement(ctx context.Context, planID string, idx int, todoID, reason string, nextAt time.Time, expectedVersion int) (int, time.Time, error) {
	now := s.placementNow()
	nextAt = placementrank.ClampDeferTime(now, nextAt, placementDeferMin, placementDeferMax, placementDeferDefault)
	reason = clip(oneLine(reason), placementMaxReasonRunes)
	fallbackAt := nextAt.Add(pendingPlacementFallbackWait)
	casResult := "not_pending"
	newVersion := 0
	currentVersion := 0
	currentMachine := ""
	if err := s.patchPlanTask(ctx, planID, idx, func(live *PlanTask) {
		if live.TodoID != todoID {
			casResult = "not_found"
			return
		}
		if live.Queue == nil || live.Queue.Key != pendingPlacementQueueKey {
			casResult = "already_assigned"
			currentMachine = live.Machine
			return
		}
		if live.Queue.Placement == nil {
			live.Queue.Placement = &taskPlacementWait{Version: 1, BatchID: planID, BatchSize: 1, EnqueuedAt: live.Queue.QueuedAt}
		}
		if live.Queue.Placement.Version != expectedVersion {
			casResult, currentVersion = "version_mismatch", live.Queue.Placement.Version
			return
		}
		live.Queue.Attempt, live.Queue.Reason, live.Queue.NextAt = live.Queue.Attempt+1, reason, nextAt
		pw := live.Queue.Placement
		pw.Version, pw.LastReason, pw.DeferUntil, pw.FallbackAt, pw.Notified = pw.Version+1, reason, nextAt, fallbackAt, false
		live.Placement = queuedPlacement(*live, live.Queue)
		newVersion, casResult = pw.Version, "ok"
	}); err != nil {
		return 0, time.Time{}, err
	}
	if casResult == "ok" {
		s.wakePendingPlacement()
		return newVersion, nextAt, nil
	}
	return 0, time.Time{}, placementrank.CASError(casResult, expectedVersion, currentVersion, currentMachine)
}

func (s *Service) checkPlacementCaller(w http.ResponseWriter, r *http.Request) (fromExtension bool, extID string, ok bool) {
	fromExt, extID, err := placementrank.ParsePlacementCallerHeaders(r, assistantwire.RoleHeader, roleFull, roleExtension, ExtensionHeader)
	if err != nil {
		apierr.Write(w, http.StatusForbidden, err)
		return false, "", false
	}
	if fromExt {
		s.touchPlacementLease(extID, s.placementNow())
	}
	return fromExt, extID, true
}

// placementRoutes registers the tasks.schedule endpoints. The pending queue uses CAS assign/defer;
// lease-owned machine verdicts and their audit are registered by placementVerdictRoutes.
func (s *Service) placementRoutes() {
	s.placementVerdictRoutes()
	s.handle("GET /api/v1/assistant/placement/pending", func(w http.ResponseWriter, r *http.Request) {
		fromExt, _, ok := s.checkPlacementCaller(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		if !s.todosReadable(ctx, w) {
			return
		}
		now := s.placementNow()
		type pendingCandidate struct {
			planID string
			pt     PlanTask
			todo   Todo
		}
		var raw []pendingCandidate
		var todoIDs []string
		for _, p := range s.queueCandidatePlans(ctx) {
			if p.State != planStarted {
				continue
			}
			for _, pt := range p.Tasks {
				if pt.TodoID == "" || pt.Queue == nil || pt.Queue.Key != pendingPlacementQueueKey {
					continue
				}
				todo, exists := s.todoNow(pt.TodoID)
				if !exists || todo.DoneAt != nil || todo.Cancelled() {
					continue
				}
				if pt.Queue.Placement != nil && !pt.Queue.Placement.DeferUntil.IsZero() && pt.Queue.Placement.DeferUntil.After(now) {
					continue
				}
				raw = append(raw, pendingCandidate{planID: p.ID, pt: pt, todo: todo})
				todoIDs = append(todoIDs, pt.TodoID)
			}
		}
		if prioritizeOwnerRequestsOf(s.settings(ctx)) && len(raw) > 1 {
			slices.SortStableFunc(raw, func(a, b pendingCandidate) int {
				return autonomy.ComparePlacementEntry(true,
					a.todo.OwnerRequested, a.todo.OwnerPriorityOverride, a.todo.Priority, a.pt.Queue.QueuedAt, placementBatchIndex(a.pt.Queue), a.planID, a.pt.TodoID,
					b.todo.OwnerRequested, b.todo.OwnerPriorityOverride, b.todo.Priority, b.pt.Queue.QueuedAt, placementBatchIndex(b.pt.Queue), b.planID, b.pt.TodoID)
			})
		}
		var hidden map[string]bool
		if fromExt && len(todoIDs) > 0 {
			hidden = s.todosHidden(ctx, todoIDs, nil)
		}
		tasks := make([]assistantwire.PlacementPendingTask, 0, len(raw))
		for _, item := range raw {
			if hidden[item.pt.TodoID] {
				continue
			}
			q, pw := item.pt.Queue, item.pt.Queue.Placement
			var ver, batchSize, batchIdx int
			var batchID, lastReason string
			var fallbackAt time.Time
			if pw != nil {
				ver, batchID, batchSize, batchIdx, fallbackAt, lastReason = pw.Version, pw.BatchID, pw.BatchSize, pw.BatchIndex, pw.FallbackAt, pw.LastReason
			}
			tasks = append(tasks, placementrank.BuildPendingTask(item.planID, item.pt.TodoID, item.pt.Role, item.pt.Readonly,
				item.pt.Launcher, item.pt.Tier, item.pt.Host, item.pt.Cwd, item.pt.MachinePolicy,
				item.pt.PlacementConstraints, q.Attempt, q.QueuedAt, q.NextAt, ver, batchID, batchSize, batchIdx, fallbackAt, lastReason, pw != nil))
		}
		apierr.WriteJSON(w, map[string]any{"lease_ttl_seconds": int(placementLeaseTTL.Seconds()), "tasks": tasks})
	})

	s.handle("POST /api/v1/assistant/placement/{todo_id}/assign", func(w http.ResponseWriter, r *http.Request) {
		fromExt, extID, ok := s.checkPlacementCaller(w, r)
		if !ok {
			return
		}
		todoID, machine, reason, version, forceMachine, forceReason, ok := placementrank.DecodeAssignAction(w, r)
		if !ok {
			return
		}
		p, idx, pt, ok := s.resolvePendingPlacementTarget(w, r.Context(), fromExt, todoID)
		if !ok {
			return
		}
		curVer := 1
		if pt.Queue != nil && pt.Queue.Placement != nil {
			curVer = pt.Queue.Placement.Version
		}
		if err := placementrank.CheckPendingWaitVersion(pt.Queue != nil && pt.Queue.Key == pendingPlacementQueueKey, pt.Machine, curVer, version); err != nil {
			placementrank.WriteErr(w, err)
			return
		}
		pt.ForceMachine, pt.ForceReason = forceMachine, forceReason
		if err := validatePlacementForceReason(&pt); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		res, err := s.assignPendingPlacement(r.Context(), p.ID, p.Conversation, idx, pt, machine, version,
			placementReasonExtension, placementrank.DefaultAssignAuditReason(reason, fromExt, extID), nil)
		if err != nil {
			placementrank.WriteErr(w, err)
			return
		}
		apierr.WriteJSON(w, placementrank.BuildAssignResponse(res.PlanID, res.TodoID, res.Machine, res.Cwd, res.PlacementID, placementStatusPending, res.Warnings))
	})

	s.handle("POST /api/v1/assistant/placement/{todo_id}/defer", func(w http.ResponseWriter, r *http.Request) {
		fromExt, _, ok := s.checkPlacementCaller(w, r)
		if !ok {
			return
		}
		todoID, reason, nextAt, version, ok := placementrank.DecodeDeferAction(w, r)
		if !ok {
			return
		}
		p, idx, pt, ok := s.resolvePendingPlacementTarget(w, r.Context(), fromExt, todoID)
		if !ok {
			return
		}
		newVer, nextAt, err := s.deferPendingPlacement(r.Context(), p.ID, idx, pt.TodoID, reason, nextAt, version)
		if err != nil {
			placementrank.WriteErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"deferred": true, "plan_id": p.ID, "todo_id": pt.TodoID, "version": newVer, "next_at": nextAt})
	})
}

func (s *Service) resolvePendingPlacementTarget(w http.ResponseWriter, ctx context.Context, fromExt bool, todoID string) (*TaskPlan, int, PlanTask, bool) {
	if !s.todosReadable(ctx, w) {
		return nil, 0, PlanTask{}, false
	}
	if fromExt && s.todosHidden(ctx, []string{todoID}, nil)[todoID] {
		apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		return nil, 0, PlanTask{}, false
	}
	todo, exists := s.todoNow(todoID)
	if !exists {
		apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		return nil, 0, PlanTask{}, false
	}
	if todo.DoneAt != nil || todo.Cancelled() {
		placementrank.WriteErr(w, placementrank.NewHTTPError(http.StatusConflict, "placement_conflict", errors.New("task is no longer open"), nil))
		return nil, 0, PlanTask{}, false
	}
	p, idx, pt, found := s.findPendingPlacementTask(ctx, todoID)
	if !found {
		placementrank.WriteErr(w, placementrank.CASError("not_found", 0, 0, ""))
		return nil, 0, PlanTask{}, false
	}
	return p, idx, pt, true
}
