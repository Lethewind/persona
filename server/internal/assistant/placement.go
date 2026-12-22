package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// placementStatusPending records a queued, previewed, assigned, or in-flight start
	// that does not yet have a confirmed session_id.
	placementStatusPending = "pending"
	// placementStatusChosen records a placement whose session actually started with a
	// non-empty session_id.
	placementStatusChosen = "chosen"
	// placementStatusFailed records a placement or start attempt that failed without
	// starting a session.
	placementStatusFailed = "failed"
)

// A placement is one logical start. A transport compatibility retry uses the
// same decision. A later start (including a dequeue or resume) gets a new one.
type placement struct {
	ID                   string                                  `json:"id"`
	At                   time.Time                               `json:"at"`
	PolicyVersion        int                                     `json:"policy_version"`
	Mode                 string                                  `json:"mode"`
	Status               string                                  `json:"status,omitempty"`
	Requested            string                                  `json:"requested"`
	Target               string                                  `json:"target,omitempty"`
	Candidates           []placementCandidate                    `json:"candidates"`
	Choice               string                                  `json:"choice,omitempty"`
	Recommendation       string                                  `json:"recommendation,omitempty"`
	ReasonKey            string                                  `json:"reason_key"`
	Reason               string                                  `json:"reason,omitempty"`
	Headroom             *assistantwire.MachinePlacementHeadroom `json:"headroom,omitempty"`
	Error                string                                  `json:"error,omitempty"`
	WaitAt               time.Time                               `json:"wait_at,omitzero"`
	Reroute              *PlanReroute                            `json:"reroute,omitempty"`
	TaskID               string                                  `json:"task_id,omitempty"`
	SessionID            string                                  `json:"session_id,omitempty"`
	SchedulerAction      string                                  `json:"scheduler_action,omitempty"`
	SchedulerLevel       string                                  `json:"scheduler_level,omitempty"`
	SchedulerReason      string                                  `json:"scheduler_reason,omitempty"`
	SchedulerForceReason string                                  `json:"scheduler_force_reason,omitempty"`
	SchedulerAt          time.Time                               `json:"scheduler_at,omitzero"`
	startable            func(machine string) bool               // the computers the owner's Start card may place on (reviewPlanPermissions); nil: any
	considered           []string                                // the reachable computers recommendPlanMachine's rules allowed, whatever their state
}

type placementCandidate struct {
	Machine       string         `json:"machine"`
	Hits          []placementHit `json:"filters,omitempty"`
	LoadPerCore   *float64       `json:"load_per_core,omitempty"`
	FreeBytes     *int64         `json:"free_bytes,omitempty"`
	DiskFreeBytes *int64         `json:"disk_free_bytes,omitempty"`
	WorkingAgents *int           `json:"working_agents,omitempty"`
	SlotRatio     *float64       `json:"slot_ratio,omitempty"`
	HealthRank    *int           `json:"health_rank,omitempty"`
}

type placementHit struct {
	Key  string    `json:"key"`
	Args i18n.Args `json:"args,omitempty"`
}

type placementKey struct{}
type placementBindKey struct{}

// placementTaskKey is an alias of the shared wire key so the root placement
// read and every launch writer (including the a2ahop engine) use the identical
// context-key type. A package-local duplicate would not compare equal and the
// task id would be lost.
type placementTaskKey = assistantwire.PlacementTaskKey

func newPlacement(machine, mode string) *placement {
	p := &placement{ID: randomHex(16), At: time.Now().UTC(), PolicyVersion: 1, Mode: mode, Status: placementStatusPending, Requested: machine, ReasonKey: "requested_machine"}
	if machine != "" && machine != "auto" {
		p.candidate(machine)
	}
	return p
}

func (p *placement) markPending(target string) {
	if p == nil {
		return
	}
	p.Status = placementStatusPending
	if target != "" && target != "auto" {
		p.Target = target
	}
	p.Choice = ""
	p.SessionID = ""
	p.Error = ""
}

func (p *placement) markChosen(machine, sessionID string) {
	if p == nil {
		return
	}
	if machine == "" || sessionID == "" {
		p.markPending(machine)
		return
	}
	p.Status = placementStatusChosen
	p.Target = machine
	p.Choice = machine
	p.SessionID = sessionID
	p.Error = ""
}

func (p *placement) markFailed(target, errMsg string) {
	if p == nil {
		return
	}
	p.Status = placementStatusFailed
	if target != "" && target != "auto" {
		p.Target = target
	}
	p.Choice = ""
	p.SessionID = ""
	if errMsg != "" {
		p.Error = clip(oneLine(errMsg), 200)
	}
}

func (p *placement) normalizeForSave() {
	if p == nil {
		return
	}
	if p.SessionID != "" && p.Error == "" && p.Status != placementStatusFailed {
		p.Status = placementStatusChosen
		if p.Choice == "" {
			p.Choice = firstNonEmpty(p.Target, p.Requested)
		}
		if p.Target == "" {
			p.Target = p.Choice
		}
		return
	}
	// Never persist a confirmed choice without a confirmed session_id.
	if p.Choice != "" {
		if p.Target == "" {
			p.Target = p.Choice
		}
		p.Choice = ""
	}
	if p.Status == "" || p.Status == placementStatusChosen {
		if p.Error != "" {
			p.Status = placementStatusFailed
		} else {
			p.Status = placementStatusPending
		}
	}
}

func (p *placement) normalizedForView() *placement {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Candidates = p.cloneCandidates()
	cp.normalizeForSave()
	return &cp
}

func (p *placement) effectiveStatus() string {
	if p == nil {
		return ""
	}
	if p.Status == placementStatusFailed {
		return placementStatusFailed
	}
	if p.SessionID != "" && p.Error == "" {
		return placementStatusChosen
	}
	if p.Error != "" {
		return placementStatusFailed
	}
	return placementStatusPending
}

func (p *placement) attemptedMachine() string {
	if p == nil {
		return ""
	}
	return firstNonEmpty(p.Choice, p.Target)
}

func (p *placement) isPending() bool {
	return p != nil && p.effectiveStatus() == placementStatusPending
}
func (p *placement) isFailed() bool { return p != nil && p.effectiveStatus() == placementStatusFailed }

func placementOf(ctx context.Context) *placement {
	p, _ := ctx.Value(placementKey{}).(*placement)
	return p
}

// A stored plan can share its candidate slices with a card reader or a retry.
func (p *placement) cloneCandidates() []placementCandidate {
	candidates := slices.Clone(p.Candidates)
	for i := range candidates {
		candidates[i].Hits = slices.Clone(candidates[i].Hits)
	}
	return candidates
}

func (p *placement) candidate(id string) *placementCandidate {
	for i := range p.Candidates {
		if p.Candidates[i].Machine == id {
			return &p.Candidates[i]
		}
	}
	p.Candidates = append(p.Candidates, placementCandidate{Machine: id})
	return &p.Candidates[len(p.Candidates)-1]
}

func (p *placement) hit(id, key string, args i18n.Args) {
	if p == nil {
		return
	}
	c := p.candidate(id)
	if !slices.ContainsFunc(c.Hits, func(h placementHit) bool { return h.Key == key }) {
		c.Hits = append(c.Hits, placementHit{key, args})
	}
}

// placementHit notes on ctx's placement, when it carries one, that machine was passed over for key (the launcher
// checks' part).
func (s *Service) placementHit(ctx context.Context, machine, key string, args i18n.Args) {
	placementOf(ctx).hit(machine, key, args)
}

// placementCandidate notes machine as a candidate of ctx's placement, when it carries one, with its health rank when
// rank is not nil.
func (s *Service) placementCandidate(ctx context.Context, machine string, rank *int) {
	if p := placementOf(ctx); p != nil {
		c := p.candidate(machine)
		if rank != nil {
			c.HealthRank = rank
		}
	}
}

// placementReason says why ctx's placement, when it carries one, chose its computer.
func (s *Service) placementReason(ctx context.Context, key string) {
	if p := placementOf(ctx); p != nil {
		p.ReasonKey = key
	}
}

func (p *placement) violation(machine string, why *i18n.Message) {
	if why != nil {
		p.hit(machine, why.Key, why.Args)
	}
}

func (s *Service) savePlacement(ctx context.Context, p *placement) {
	if p == nil {
		return
	}
	p.normalizeForSave()
	rowMachine := p.Choice
	if rowMachine == "" && p.SchedulerAction != "" {
		rowMachine = p.Target
	}
	row := db.PlacementRow{ID: p.ID, TaskID: p.TaskID, Machine: rowMachine, SessionID: p.SessionID, At: p.At}
	s.todos.confirmedPlacements.SaveRecord(ctx, s.store(), p.isPending(), row, p, s.logf)
}

// confirmPendingPlacement promotes an unconfirmed placement once a session_id is observed asynchronously.
func (s *Service) confirmPendingPlacement(ctx context.Context, todoID, machine, sessionID string) {
	s.todos.confirmedPlacements.Confirm(ctx, todoID, machine, sessionID, func(write context.Context) (bool, error) {
		todo, ok := s.todoNow(todoID)
		if !ok || todo.PlanID == "" {
			return false, nil
		}
		p, i, err := s.currentPlanAssignment(write, todo)
		if err != nil {
			if errors.Is(err, errPlanNotFound) {
				return false, nil
			}
			return false, err
		}
		if pt := p.Tasks[i]; pt.TodoID != todoID || pt.Placement == nil || !pt.Placement.isPending() {
			return false, nil
		}
		var confirmedPlan *placement
		err = s.patchPlanTask(write, p.ID, i, func(pt *PlanTask) {
			if pt.TodoID != todoID || pt.Placement == nil || !pt.Placement.isPending() {
				return
			}
			cp := *pt.Placement
			cp.Candidates = pt.Placement.cloneCandidates()
			cp.markChosen(machine, sessionID)
			pt.Placement, confirmedPlan = &cp, &cp
		})
		if err != nil {
			s.logf("placement confirm plan %s/%s: %v", p.ID, todoID, err)
			return false, err
		}
		if confirmedPlan != nil {
			s.savePlacement(write, confirmedPlan)
			return true, nil
		}
		return false, nil
	}, s.store(), s.logf)
}

// beginPlacementBind is shared by manager-owned calls and the hub's devices.call.
// Only the manager can supply an enforced decision (through the local context).
// A pinned start takes no claim and never consults alternative computers.
func (s *Service) beginPlacementBind(ctx context.Context, machine string, raw json.RawMessage) func(json.RawMessage, error) {
	p, _ := ctx.Value(placementBindKey{}).(*placement)
	if p == nil {
		p = newPlacement(machine, "report")
	}
	if p.Mode == "report" {
		var target struct {
			Launcher string `json:"launcher"`
			TodoID   string `json:"todo_id"`
			Resume   string `json:"resume_session_id"`
		}
		_ = json.Unmarshal(raw, &target)
		taskID := assistantwire.PlacementTaskFromContext(ctx)
		p.TaskID = firstNonEmpty(taskID, p.TaskID, target.TodoID)
		if p.TaskID == "" && target.Resume != "" {
			if todo, ok := s.todoOfSession(ctx, machine, target.Resume); ok {
				p.TaskID = todo.ID
			}
		}
		s.reportPlacement(ctx, p, machine, target.Launcher, target.Resume)
	}
	p.candidate(machine)
	p.markPending(machine)
	s.savePlacement(ctx, p) // durable as pending while the start RPC is in flight
	return func(out json.RawMessage, callErr error) {
		var result struct {
			Session struct {
				ID         string `json:"session_id"`
				StartError string `json:"start_error"`
			} `json:"session"`
		}
		if callErr == nil && json.Unmarshal(out, &result) == nil {
			if result.Session.StartError != "" {
				p.markFailed(machine, result.Session.StartError)
				s.savePlacement(ctx, p)
				return
			}
			if result.Session.ID != "" {
				p.markChosen(machine, result.Session.ID)
				s.savePlacement(ctx, p)
				return
			}
			p.markFailed(machine, "session start returned no session_id")
			s.savePlacement(ctx, p)
			return
		}
		if callErr != nil {
			if startResultUnknown(callErr) {
				// The node may still have started the session; keep pending until adoption or creation_id confirms it.
				p.markPending(machine)
				s.savePlacement(ctx, p)
				return
			}
			p.markFailed(machine, callErr.Error())
			s.savePlacement(ctx, p)
			return
		}
		p.markFailed(machine, "session start returned invalid reply")
		s.savePlacement(ctx, p)
	}
}

func (s *Service) reportPlacement(ctx context.Context, p *placement, machine, launcher, resumeSession string) {
	if s.devs == nil {
		return
	}
	if resumeSession != "" && launcher == "" {
		if row, ok := s.devs.Session(machine, resumeSession); ok {
			launcher = row.Launcher
		}
	}
	launcher = s.models().StartLauncher(ctx, launcher)
	if h, bad := s.models().LauncherUnusable(ctx, machine, launcher); bad {
		p.hit(machine, "launcher_unhealthy", i18n.Args{"launcher": launcher, "kind": h.Kind})
	}
	if m, ok := s.devs.Summary(machine); ok && !m.Reachable {
		p.hit(machine, "offline", nil)
	}
	task := PlanTask{TodoID: p.TaskID, Machine: machine, Launcher: launcher}
	if todo, ok := s.todoNow(p.TaskID); ok {
		task.Project = todo.Project
	}
	s.placeStart(context.WithValue(ctx, placementKey{}, p), &task, placementReport)
}

func (s *Service) finishPlanPlacement(ctx context.Context, p *placement, t *PlanTask, mid, sid string, err error) {
	p.Reroute, p.Reason = t.Reroute, t.Why
	target := firstNonEmpty(mid, t.Machine, p.Target)
	var wait *gatewayQuotaWaitError
	var busy *workspaceBusyQueueError
	var denied *admissionDeniedError
	var blocked *todoStartBlocked
	var reqBlocked *requestBlocked
	var line *i18n.Message
	switch {
	case err == nil && sid != "":
		p.markChosen(target, sid)
	case errors.As(err, &wait):
		p.markPending(target)
		p.ReasonKey = wait.queue.Key
		p.hit(t.Machine, wait.queue.Key, nil)
		p.Reason = wait.queue.Reason
	case errors.As(err, &busy):
		p.markPending(target)
		p.Reason = s.workspaceWaitReason(ctx, busy.machine, busy.path, busy.ownerID, busy.ownerTitle)
		p.ReasonKey = workspaceQueueKey
		p.hit(t.Machine, workspaceQueueKey, i18n.Args{"owner": busy.ownerID})
	case errors.As(err, &denied):
		p.markPending(target)
		p.Reason = denied.msg.Text(s.lang(ctx))
	case errors.As(err, &blocked), errors.As(err, &reqBlocked):
		p.markPending(target)
		p.Reason = err.Error()
	case err != nil && startResultUnknown(err) && t.startWithoutReplay():
		p.markPending(target)
	default:
		if errors.As(err, &line) && (line.Key == "assistant-tasks.fixed_launcher_unhealthy" || line.Key == "assistant-tasks.launcher_not_on_machine" || line.Key == "assistant-tasks_workspace.busy" || line.Key == "rpc-errors.agent_assistant_workspace") {
			p.ReasonKey = line.Key
			p.violation(t.Machine, line)
			p.Reason = line.Text(s.lang(ctx))
		}
		errMsg := "session start returned no session_id"
		if err != nil {
			errMsg = err.Error()
		}
		p.markFailed(target, errMsg)
	}
	t.Placement = p
	s.savePlacement(ctx, p)
}

type placementStage int

const (
	placementReport placementStage = iota
	placementPreflight
	placementReserve
	placementPlan
)

// notePlacedPoolTask records that a pool task admitted just now owns its to-do: the pool's cap counts it from its claim
// until the agent links, then through its to-do, and never counts it against another pool on the same launcher.
func (s *Service) notePlacedPoolTask(ctx context.Context, t *PlanTask) {
	if t.Pool != "" && t.TodoID != "" {
		s.notePoolTodo(ctx, t.TodoID, t.Pool)
	}
}

// placeStart applies the built-in group, machine and direction lines. Only a flexible
// plan may score alternatives. Reports and approval previews never acquire a claim.
func (s *Service) placeStart(ctx context.Context, t *PlanTask, stage placementStage) (func(), error) {
	if s.devs == nil || !s.admissionEnabled(ctx) {
		return func() {}, nil
	}
	cfg := s.admissionSettings(ctx)
	direction := s.taskDirection(ctx, t)
	launcher := s.models().StartLauncher(ctx, t.Launcher)
	lim := s.withPoolLimit(ctx, s.limitsForAt(ctx, s.placementNow(), t.Machine, direction, t.Project, cfg).withLauncher(cfg, launcher), t.Pool, launcher)
	if t.PlacementConstraints != nil {
		lim.Workload = t.PlacementConstraints.Workload
	}
	spill := admissionline.SpillMode(cfg)
	movable := t.canReroute() || spill != admissionline.SpillOff && loadadmit.Movable(t.MachinePolicy, t.machineLocalWorkspace()) && len(admissionline.DedicatedCapabilitiesFor(cfg, t.Machine, s.canonical)) == 0
	if stage == placementReport {
		s.placementViolation(ctx, t.Machine, direction, lim)
		return nil, nil
	}
	if stage == placementPreflight {
		if violation := s.groupViolation(lim); violation != nil {
			return nil, s.admissionRefused(ctx, t, direction, launcher, violation)
		}
		if violation := s.machineViolation(ctx, t.Machine, lim); violation != nil {
			return nil, s.admissionRefused(ctx, t, direction, launcher, violation)
		}
		return nil, nil
	}
	// Keep the decision and reservation atomic, including for an alternative selected by the read-only ranking.
	release, violation := s.claimIfAllowed(ctx, t.Machine, direction, lim)
	if violation == nil {
		s.notePlacedPoolTask(ctx, t)
		return release, nil
	}
	if stage == placementPlan && movable && !admissionline.SharedLimit(violation) {
		if from, ok := s.machineByName(ctx, t.Machine); ok {
			firstBlocked := ""
			for _, ranked := range s.rankedAdmissionCandidates(placementrank.WithManifestConstraints(ctx, t.PlacementConstraints), from.ID, nil, lim.Workload) {
				alt := ranked.d
				if !t.canReroute() && s.isHubDevice(ctx, alt) {
					continue // spill-only movement keeps the hub excluded; ordinary flexible fallback is unchanged
				}
				if !s.admissionRerouteCompatible(ctx, *t, from, alt, launcher) {
					continue
				}
				altLimits := s.withPoolLimit(ctx, s.limitsForAt(ctx, s.placementNow(), alt.ID, direction, t.Project, cfg).withLauncher(cfg, launcher), t.Pool, launcher)
				altLimits.Workload = lim.Workload
				verdict, hasVerdict := s.currentPlacementMachineVerdict(alt.ID, s.placementNow())
				var refused *i18n.Message
				if hasVerdict && verdict.Level == placementMachineVerdictBlocked && t.placementForceReason() == "" {
					placementOf(ctx).hit(alt.ID, "machine_blocked_by_scheduler", nil)
					refused = s.placementViolation(ctx, alt.ID, direction, altLimits)
					if refused == nil {
						firstBlocked = firstNonEmpty(firstBlocked, alt.ID)
					}
				} else {
					var release func()
					release, refused = s.claimIfAllowed(ctx, alt.ID, direction, altLimits)
					if refused == nil {
						s.reroutePlanTask(ctx, t, from, alt, violation.Text(s.lang(ctx)))
						s.notePlacedPoolTask(ctx, t)
						return release, nil
					}
				}
				if refused != nil && admissionline.SharedLimit(refused) {
					return nil, s.admissionRefused(ctx, t, direction, launcher, refused)
				}
			}
			// Only a block that prevents placement produces a scheduler refusal and audit.
			if firstBlocked != "" {
				if err := s.enforcePlacementMachineVerdict(ctx, t, firstBlocked, false); err != nil {
					return nil, err
				}
			}
		}
	}
	return nil, s.admissionRefused(ctx, t, direction, launcher, violation)
}

func (s *Service) admissionRerouteCompatible(ctx context.Context, task PlanTask, from, alt Device, launcher string) bool {
	p := placementOf(ctx)
	if !s.taskRerouteWorkspace(ctx, task, from, alt) {
		return false
	}
	if pool := strings.TrimSpace(task.Pool); pool != "" {
		if s.execPools == nil {
			p.hit(alt.ID, "pool_unavailable", i18n.Args{"pool": pool})
			return false
		}
		if _, _, _, _, _, _, _, err := s.execPools.ResolveTask(ctx, pool, task.Project, task.Cwd, alt.ID, "", task.Model, task.Effort); err != nil {
			p.hit(alt.ID, "pool_mismatch", i18n.Args{"pool": pool})
			return false
		}
	}
	if task.Tier != "" || task.Runtime != "" || task.Channel != "" || task.Speed != "" {
		resolved, err := s.fallbackTaskLauncher(ctx, task, alt.ID)
		if err != nil {
			p.hit(alt.ID, "tier_unavailable", i18n.Args{"tier": task.Tier})
			return false
		}
		launcher = s.models().StartLauncher(ctx, resolved)
	}
	if launcher != "" {
		if !s.models().LauncherOn(ctx, alt.ID, launcher) {
			p.hit(alt.ID, "launcher_missing", nil)
			return false
		}
		if health, bad := s.models().LauncherUnusableNow(ctx, alt.ID, launcher); bad {
			p.hit(alt.ID, "launcher_unhealthy", i18n.Args{"launcher": launcher, "kind": health.Kind})
			return false
		}
		if facts, managed, why := s.machineFacts(alt.ID); managed && why == nil {
			for _, v := range loadadmit.PoolViolations(facts.Pools(), launcher) {
				p.violation(alt.ID, admissionline.Message(v.Key(), v.Args()))
				return false
			}
		}
	}
	return true
}

// queuedPlacement snapshots the refusal shown when this attempt entered the queue.
// Subsequent queue refreshes have their own status and do not start another Agent.
func queuedPlacement(task PlanTask, q *TaskQueue) *placement {
	p := task.Placement
	if p == nil || p.TaskID != task.TodoID {
		p = newPlacement(firstNonEmpty(task.Machine, "auto"), "enforce")
		p.TaskID = task.TodoID
	} else {
		cp := *p
		cp.Candidates = p.cloneCandidates()
		p = &cp
	}
	p.markPending(firstNonEmpty(task.Machine, p.Target))
	p.ReasonKey = q.Key
	if task.Machine != "" {
		p.hit(task.Machine, q.Key, nil)
	}
	p.WaitAt, p.Reason = q.NextAt, q.Reason
	return p
}

func (t PlanTask) queueReason() string {
	if p := t.Placement; p != nil && p.ReasonKey == t.Queue.Key && p.WaitAt.Equal(t.Queue.NextAt) {
		return p.Reason
	}
	return t.Queue.Reason
}

// A plan preview and a retry after a launcher failure can both pick the next
// target before startTaskAgent. Carry that target into its actual placement;
// Choice stays empty until a session_id is confirmed.
func (s *Service) previewHealthPlacement(ctx context.Context, t *PlanTask) bool {
	if t.MachinePolicy != machineFlexible {
		return false
	}
	p := newPlacement(t.Machine, "enforce")
	if !s.healthyPlace(context.WithValue(ctx, placementKey{}, p), t) {
		return false
	}
	p.markPending(t.Machine)
	p.Reason, p.Reroute = t.Why, t.Reroute
	t.Placement = p
	return true
}

// placePlanStart runs after the owner's gate. A quota wait leaves before any
// claim. The existing admission and workspace queues retain ownership of retries.
func (s *Service) placePlanStart(ctx context.Context, t *PlanTask, own models.StartPick, params map[string]any, retry bool) (Device, error) {
	// A reachable explicit target must not be replaced by health placement before its scheduler verdict is checked.
	// Unknown and offline targets keep their existing errors and detours. With no verdict table held no verdict can
	// apply, so the start skips the machine lookup (#19131 added it to every start).
	requested, requestedID, lookedUp := t.Machine, "", false
	if s.placementVerdictsHeld() {
		lookedUp = true
		if d, ok := s.machineByName(ctx, requested); ok && d.Reachable {
			requestedID = d.ID
			if err := s.enforcePlacementMachineVerdict(ctx, t, d.ID, false); err != nil {
				return Device{}, err
			}
		}
	}
	s.healthyPlace(ctx, t)
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return Device{}, fmt.Errorf("unknown machine %q", t.Machine)
	}
	// The last look, on the machine it will really start on (a retry, a remedy, a recovered start and a flexible task moved
	// by the health check all pass here): a task leader never starts on a work-trust computer.
	if assistantWorkspace(m, t.Cwd) {
		return Device{}, i18n.Err("rpc-errors.agent_assistant_workspace")
	}
	if !m.Reachable {
		placementOf(ctx).hit(m.ID, "offline", nil)
		return Device{}, machineOffline(m.Name)
	}
	if !lookedUp && s.placementVerdictsHeld() { // a verdict table arrived after the first check
		if d, ok := s.machineByName(ctx, requested); ok && d.Reachable {
			requestedID = d.ID
		}
	}
	if requestedID != "" && requestedID != m.ID {
		t.schedulerForceAudited = false
	}
	if err := s.enforcePlacementMachineVerdict(ctx, t, m.ID, false); err != nil {
		return Device{}, err
	}
	if err := s.deferGatewayStart(ctx, t, m, own, params, retry); err != nil {
		return Device{}, err
	}
	// The resource/direction admission gate (admission.go): fixed tasks are refused here, flexible tasks may have
	// been moved to a less loaded machine. The claim is stored on the task and held until its agent is linked or the
	// start fails for good (runPlanTaskStart), so it still counts while metrics and the ledger catch up.
	// If automatic placement assignment already claimed the slot for this exact machine, reuse that claim instead of
	// double-claiming.
	if t.admissionRelease != nil && t.admissionClaimMachine != "" && t.admissionClaimMachine != m.ID {
		t.admissionRelease()
		t.admissionRelease = nil
		t.admissionClaimMachine = ""
	}
	if t.admissionRelease == nil && !s.startAlreadyReceived(ctx, m, *t) {
		release, err := s.admitTaskStart(ctx, t)
		if err != nil {
			return Device{}, err
		}
		t.admissionRelease = release
		t.admissionClaimMachine = t.Machine
	}
	if m.ID != t.Machine { // a flexible reroute inside the gate: every later step must use the machine it landed on
		m, ok = s.machineByName(ctx, t.Machine)
		if !ok {
			return Device{}, fmt.Errorf("unknown machine %q", t.Machine)
		}
		if !m.Reachable {
			return Device{}, machineOffline(m.Name)
		}
		t.schedulerForceAudited = false
	}
	if err := s.enforcePlacementMachineVerdict(ctx, t, m.ID, false); err != nil {
		return Device{}, err
	}
	return m, nil
}
