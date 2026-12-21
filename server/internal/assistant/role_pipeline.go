package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The multi-role stage pipeline (docs/assistant/collaboration-roles.md, Labs: collaboration_roles): one ordered Postgres document per to-do; receipts satisfy the stage contract and never infer completion from silence.

var (
	errRolePipelineOff      = errors.New("collaboration roles are off")
	errRolePipelineNotFound = rolepipeline.ErrNotFound
	errRolePipelineConflict = rolepipeline.ErrConflict
	errRolePipelineInvalid  = rolepipeline.ErrInvalid
)

const rolePipelineBodyMost = 64 << 10

type rolePipelineBook struct {
	mu       sync.Mutex
	byTodo   map[string]*assistantwire.RolePipeline
	starting map[string]bool
}

type rolePipelineStore interface {
	TodoRolePipeline(ctx context.Context, todoID string) (*db.TodoRolePipelineRow, error)
	PutTodoRolePipeline(ctx context.Context, todoID string, pipeline json.RawMessage, expectedRevision int64, at time.Time) (*db.TodoRolePipelineRow, error)
	DeleteTodoRolePipeline(ctx context.Context, todoID string) error
}

func (s *Service) collaborationRoles(ctx context.Context) []assistantwire.CollaborationRole {
	if !s.collaborationRolesEnabled(ctx) {
		return nil
	}
	profile, err := s.models().RoleSnapshot(ctx)
	if err != nil || profile == nil {
		return nil
	}
	return rolepipeline.Catalog(profile.Tiers, models.SuperviseRole)
}

func (s *Service) rolePipelineOn(ctx context.Context) bool {
	return s.settings(ctx).collaborationRolesOn()
}

func (s *Service) dispatchRolePipelineForTodo(ctx context.Context, todoID string) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil || p == nil {
		return
	}
	if t, ok := s.todoNow(todoID); ok {
		s.dispatchRoleStage(ctx, t, p)
	}
}

func (s *Service) rolePipelineStore() rolePipelineStore {
	st, _ := s.store().(rolePipelineStore)
	return st
}

type rolePipelineBatchStore interface {
	TodoRolePipelines(ctx context.Context, todoIDs []string) ([]*db.TodoRolePipelineRow, error)
}

func (s *Service) hydrateTodoRolePipelines(ctx context.Context, list []listedTodo) {
	if !s.rolePipelineOn(ctx) {
		for i := range list {
			list[i].RolePipeline = nil
		}
		return
	}
	ids := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for i := range list {
		if id := list[i].ID; id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	summaries := make(map[string]*assistantwire.RolePipelineSummary, len(ids))
	var missing []string
	s.rolePipelines.mu.Lock()
	for _, id := range ids {
		if p := s.rolePipelines.byTodo[id]; p != nil {
			summaries[id] = rolepipeline.SummaryOf(p)
		} else {
			missing = append(missing, id)
		}
	}
	s.rolePipelines.mu.Unlock()
	for id, p := range s.loadMissingRolePipelines(ctx, missing) {
		summaries[id] = rolepipeline.SummaryOf(p)
		s.scheduleSeatTimeoutFor(ctx, id, p.Current, p)
	}
	for i := range list {
		list[i].RolePipeline = summaries[list[i].ID]
	}
}

// loadMissingRolePipelines reads and caches the persisted rows for ids, at most one batch query.
func (s *Service) loadMissingRolePipelines(ctx context.Context, ids []string) map[string]*assistantwire.RolePipeline {
	loaded := map[string]*assistantwire.RolePipeline{}
	if !s.rolePipelineOn(ctx) || len(ids) == 0 {
		return loaded
	}
	st := s.rolePipelineStore()
	if st == nil {
		return loaded
	}
	var rows []*db.TodoRolePipelineRow
	if batch, ok := st.(rolePipelineBatchStore); ok {
		var err error
		if rows, err = batch.TodoRolePipelines(ctx, ids); err != nil {
			s.logf("collaboration pipelines: read the list projection: %v", err)
			return loaded
		}
	} else {
		for _, id := range ids {
			if row, err := st.TodoRolePipeline(ctx, id); err == nil {
				rows = append(rows, row)
			}
		}
	}
	for _, row := range rows {
		if row == nil || row.TodoID == "" {
			continue
		}
		var p assistantwire.RolePipeline
		if json.Unmarshal(row.Pipeline, &p) != nil {
			continue
		}
		p.Revision = row.Revision
		loaded[row.TodoID] = rolepipeline.Clone(&p)
	}
	if len(loaded) == 0 {
		return loaded
	}
	s.rolePipelines.mu.Lock()
	if s.rolePipelines.byTodo == nil {
		s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	for id, p := range loaded {
		if s.rolePipelines.byTodo[id] == nil {
			s.rolePipelines.byTodo[id] = rolepipeline.Clone(p)
		}
	}
	s.rolePipelines.mu.Unlock()
	return loaded
}

// loadRolePipeline reads the cached document, or the store row once; a missing document is (nil, nil).
func (s *Service) loadRolePipeline(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	if !s.rolePipelineOn(ctx) {
		return nil, nil
	}
	s.rolePipelines.mu.Lock()
	if p := s.rolePipelines.byTodo[todoID]; p != nil {
		out := rolepipeline.Clone(p)
		s.rolePipelines.mu.Unlock()
		return out, nil
	}
	s.rolePipelines.mu.Unlock()
	st := s.rolePipelineStore()
	if st == nil {
		return nil, nil
	}
	row, err := st.TodoRolePipeline(ctx, todoID)
	if errors.Is(err, db.ErrTodoRolePipelineNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(row.Pipeline, &p); err != nil {
		return nil, err
	}
	p.Revision = row.Revision
	s.rolePipelines.mu.Lock()
	if s.rolePipelines.byTodo == nil {
		s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	s.rolePipelines.byTodo[todoID] = rolepipeline.Clone(&p)
	s.rolePipelines.mu.Unlock()
	s.scheduleSeatTimeoutFor(ctx, todoID, p.Current, &p)
	s.rolePipelines.mu.Lock()
	fresh := rolepipeline.Clone(s.rolePipelines.byTodo[todoID])
	s.rolePipelines.mu.Unlock()
	if fresh != nil {
		return fresh, nil
	}
	return &p, nil
}

// rearmRolePipelineTimeouts restores persisted pending/running seat timers after a manager restart.
func (s *Service) rearmRolePipelineTimeouts(ctx context.Context) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	s.todos.mu.RLock()
	ids := make([]string, 0, len(s.todos.todos))
	for id := range s.todos.todos {
		ids = append(ids, id)
	}
	s.todos.mu.RUnlock()
	for id, p := range s.loadMissingRolePipelines(ctx, ids) {
		s.scheduleSeatTimeoutFor(ctx, id, p.Current, p)
	}
}

// saveRolePipeline writes with compare-and-set on expected revision and returns the new revision.
func (s *Service) saveRolePipeline(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	p.UpdatedAt = now
	if st := s.rolePipelineStore(); st != nil {
		data, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		row, err := st.PutTodoRolePipeline(ctx, string(p.TodoID), data, expected, now)
		if errors.Is(err, db.ErrTodoRolePipelineConflict) {
			return nil, errRolePipelineConflict
		}
		if err != nil {
			return nil, err
		}
		p.Revision = row.Revision
	} else {
		s.rolePipelines.mu.Lock()
		if s.rolePipelines.byTodo == nil {
			s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
		}
		cur := s.rolePipelines.byTodo[string(p.TodoID)]
		if expected == 0 && cur != nil || expected != 0 && (cur == nil || cur.Revision != expected) {
			s.rolePipelines.mu.Unlock()
			return nil, errRolePipelineConflict
		}
		p.Revision = expected + 1
		s.rolePipelines.byTodo[string(p.TodoID)] = rolepipeline.Clone(p)
		s.rolePipelines.mu.Unlock()
		s.todosChanged(ctx)
		return rolepipeline.Clone(p), nil
	}
	s.rolePipelines.mu.Lock()
	if s.rolePipelines.byTodo == nil {
		s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	s.rolePipelines.byTodo[string(p.TodoID)] = rolepipeline.Clone(p)
	s.rolePipelines.mu.Unlock()
	s.todosChanged(ctx)
	return rolepipeline.Clone(p), nil
}

func (s *Service) deleteRolePipeline(ctx context.Context, todoID string) {
	if st := s.rolePipelineStore(); st != nil {
		if err := st.DeleteTodoRolePipeline(ctx, todoID); err != nil {
			s.logf("task %s: deleting its collaboration pipeline: %v", todoID, err)
		}
	}
	s.rolePipelines.mu.Lock()
	delete(s.rolePipelines.byTodo, todoID)
	s.rolePipelines.mu.Unlock()
}

// createRolePipeline validates, stores and dispatches the first stage to the to-do's working agent.
func (s *Service) createRolePipeline(ctx context.Context, todo Todo, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	p, err := s.createRolePipelineDocument(ctx, todo, in, now)
	if err != nil {
		return nil, err
	}
	s.dispatchRoleStage(ctx, todo, p)
	return p, nil
}

// createRolePipelineDocument writes the durable pipeline without sending its first prompt.
func (s *Service) createRolePipelineDocument(ctx context.Context, todo Todo, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	prev, err := s.loadRolePipeline(ctx, todo.ID)
	if err != nil {
		return nil, err
	}
	if prev != nil && prev.State != assistantwire.RolePipelineCancelled && (prev.Delivery != nil || len(prev.Attempts) > 0 || prev.PersonalTurn != nil) {
		return nil, fmt.Errorf("%w: it already has receipts; cancel it first", errRolePipelineConflict)
	}
	p, err := rolepipeline.Normalize(todo.ID, cmpOr(in.Title, todo.Title), in, maxReworkRoundsOf(s.settings(ctx)), now, s.collaborationRoles(ctx))
	if err != nil {
		return nil, err
	}
	for i, stage := range p.Stages {
		if stage.PersonalAgent != nil {
			target, err := rolepipeline.Resolve(ctx, s.ext, stage.PersonalAgent)
			if err != nil {
				return nil, err
			}
			p.Stages[i].PersonalAgent = target
		}
	}
	expected := int64(0)
	if prev != nil {
		expected = prev.Revision
	}
	p.Revision = expected
	saved, err := s.saveRolePipeline(ctx, p, expected, now)
	if err != nil {
		return nil, err
	}
	return saved, nil
}

func (s *Service) applyRolePipelineReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	saved, decision, err := rolepipeline.ApplyReceipt(
		func() (*assistantwire.RolePipeline, error) {
			// A personal stage finishes only through its live turn (rolepipeline.FinishTurn).
			p, err := s.loadRolePipeline(ctx, todoID)
			if err != nil || p == nil {
				return p, err
			}
			return p, rolepipeline.CheckTurn(p, "")
		},
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return s.saveRolePipeline(ctx, p, expected, now)
		}, in, expected, now)
	if err != nil {
		return saved, decision, err
	}
	s.releaseResolvedSeats(ctx, todoID, saved, in.StageIndex, decision)
	return saved, decision, nil
}

// rolePipelineBlocksReview is true while a running pipeline has not passed its final contract.
func (s *Service) rolePipelineBlocksReview(ctx context.Context, t Todo) (bool, string) {
	if !s.rolePipelineOn(ctx) {
		return false, ""
	}
	p, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil {
		return false, ""
	}
	return rolepipeline.BlocksReview(p)
}

type rolePipelineReportOutcome = rolepipeline.ReportOutcome

// syncRolePipelineTaskReview makes task_review authoritative over a pipeline that reached pending_review.
func (s *Service) syncRolePipelineTaskReview(ctx context.Context, t Todo, verdict, note string, now time.Time) {
	p, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil || p == nil || p.State == assistantwire.RolePipelineCancelled {
		return
	}
	changed, dispatch := rolepipeline.SyncTaskReview(p, verdict, oneLine(note), now)
	if !changed {
		return
	}
	saved, err := s.saveRolePipeline(ctx, p, p.Revision, now)
	if err != nil {
		s.logf("task %s: task_review pipeline sync: %v", t.ID, err)
		return
	}
	if dispatch {
		if cur, ok := s.todoNow(t.ID); ok {
			s.dispatchRoleStage(ctx, cur, saved)
		}
	}
}

// markRolePipelineReview moves the supervision ledger to pending_review and wakes the supervisor.
func (s *Service) markRolePipelineReview(ctx context.Context, t Todo, p *assistantwire.RolePipeline, now time.Time) {
	if p == nil || t.Supervision == nil || t.Supervision.Supervisor == "" {
		return
	}
	_, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		if v == nil {
			return false
		}
		switch v.State {
		case reviewAccepted, reviewCancelled, reviewUserCheck:
			return false
		}
		if v.State == reviewPending && v.Waits == nil {
			return false
		}
		v.State, v.Waits = reviewPending, nil
		return true
	})
	if err != nil {
		s.logf("task %s: role pipeline review state: %v", t.ID, err)
		return
	}
	if !changed {
		return
	}
	s.todosChanged(ctx)
	s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: fmt.Sprintf("role-pipeline:%s:%d", t.ID, p.Revision),
		Detail: "Collaboration pipeline: the final stage passed; review the result with task_review.", At: now})
}

// recordRoleStageProgress keeps the task card working after an intermediate stage or rework dispatch.
func (s *Service) recordRoleStageProgress(ctx context.Context, t Todo, machine, session, note string, now time.Time) error {
	if err := s.recordTaskRuntimeReport(ctx, t, machine, session, upReportProgress, assistantwire.TaskPhaseWorking, nil, "", nil, now); err != nil {
		return err
	}
	s.noteProgress(ctx, t.ID, TaskProgress{Kind: upReportProgress, Text: clip(oneLine(note), 200), At: now.UTC(),
		machine: s.canonical(machine), session: session})
	return nil
}

func (s *Service) bindRoleStageSession(ctx context.Context, todoID string, session assistantwire.RolePipelineStageSession, now time.Time) {
	if session.SessionID == "" {
		return
	}
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil || p == nil || !rolepipeline.BindStageSession(p, session, now) {
		return
	}
	if _, err := s.saveRolePipeline(ctx, p, p.Revision, now); err != nil {
		s.logf("task %s: bind stage %d session: %v", todoID, session.StageIndex+1, err)
	}
}

// Resolve once, before deciding whether the existing session can take this stage.
func (s *Service) resolveRoleWorker(ctx context.Context, t Todo, d assistantwire.LaunchDraftInput) (assistantwire.ResolvedLaunchWire, *models.TierPick, error) {
	ceiling, source := s.callerCapabilityCeiling(ctx, s.conversationMachine(ctx, t.Origin, ""), t.Origin, true)
	resolved, pick, err := s.models().ResolveLaunch(ctx, models.LaunchResolveReq{Draft: d, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, FailClosedReadonly: true, Caller: assistantwire.LaunchCallerInput{Ceiling: ceiling, CeilingSource: source, Outbound: "allowed"}})
	if err != nil {
		return resolved, nil, err
	}
	pick = s.models().CheckResolvedTaskQuota(ctx, resolved, pick)
	if pick != nil && pick.QuotaBlocked {
		return resolved, nil, errors.New(pick.QuotaNote)
	}
	return resolved, pick, nil
}

func (s *Service) startRoleWorker(ctx context.Context, t Todo, resolved assistantwire.ResolvedLaunchWire, pick *models.TierPick, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error) {
	params := map[string]any{"prompt": s.withRoleInstruction(ctx, resolved.Runtime, prompt, pick), "tab_name": localTabName(title), "cwd": resolved.Workdir}
	if key != "" {
		params["idempotency_key"] = key
	}
	if resolved.Capability == "readonly" {
		params["readonly"] = true
	}
	if pick != nil && pick.Tier.Orchestrator != (proto.OrchestratorConfig{}) {
		params["orchestrator"] = pick.Tier.Orchestrator
	}
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	c, err := s.startResolved(startCtx, resolved, params, launchCustodyMeta{ParentKind: db.CustodyParentConversation, ParentSession: supervisorOf(t), Origin: "role-stage", TodoID: t.ID})
	if err == nil && c.SessionID == "" && key == "" {
		err = errors.New("no session was started")
	}
	return c, err
}

// releaseRoleStageAgent unlinks the agent a finished stage ran on, leaving its terminal and worktree intact.
func (s *Service) releaseRoleStageAgent(ctx context.Context, todoID, machine, session string) {
	if machine == "" || session == "" {
		return
	}
	if st := s.todoDB(); st != nil {
		if err := st.UnlinkTodoAgent(ctx, todoID, machine, session); err != nil {
			s.logf("task %s: unlink finished stage agent: %v", todoID, err)
		}
	}
	now := time.Now().UTC()
	s.todos.mu.Lock()
	if target := s.todos.todos[todoID]; target != nil {
		for i := range target.Agents {
			if target.Agents[i].MachineID == machine && target.Agents[i].SessionID == session {
				target.Agents[i].ReleasedAt = &now
				target.Agents[i].DismissedAt = &now
				break
			}
		}
		target.UpdatedAt = now
	}
	if s.todos.activeBySession[[2]string{machine, session}] == todoID {
		delete(s.todos.activeBySession, [2]string{machine, session})
	}
	s.todos.mu.Unlock()
	s.linksChanged(ctx)
	s.todosChanged(ctx)
}

// handoffRoleStage starts a fresh Agent for a stage the live session cannot satisfy.
func (s *Service) handoffRoleStage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stageIndex int) {
	agent, active := rolePipelineAgent(t)
	var prev assistantwire.RolePipelineStageSession
	if active {
		prev = rolepipeline.LiveStageSession(p, assistantwire.RolePipelineMachineID(agent.MachineID), assistantwire.RolePipelineSessionID(agent.SessionID), agent.Agent, agent.Cwd)
	} else {
		var found bool
		prev, found = rolepipeline.PriorStageSession(p, stageIndex)
		if !found {
			return
		}
	}
	stage := p.Stages[stageIndex]
	block := func(err error) {
		s.logf("task %s: stage %d handoff: %v", t.ID, stageIndex+1, err)
		_, _, _ = s.applyRolePipelineReceipt(ctx, t.ID, assistantwire.RolePipelineReceipt{StageIndex: stageIndex, Kind: assistantwire.RoleReceiptBlocked, Summary: clip(oneLine(err.Error()), 300)}, p.Revision, time.Now())
	}
	cwd := cmp.Or(prev.Cwd, agent.Cwd)
	d := rolepipeline.WorkerDraft(p, stage, string(prev.MachineID), cwd)
	resolved, pick, err := s.resolveRoleWorker(ctx, t, d)
	if err != nil {
		block(err)
		return
	}
	launch := rolepipeline.ResolvedStage(stage, resolved)
	if active && !rolepipeline.NeedsHandoff(p, prev, launch) {
		s.sendRoleStageMessage(ctx, t, p, stageIndex)
		return
	}
	go func() {
		h := personalHost{s, t}
		target := assistantwire.RolePipelineStageSession{StageIndex: stageIndex, MachineID: prev.MachineID, Cwd: cwd, Agent: launch.Runtime, Launcher: launch.Launcher, Model: launch.Model, Effort: launch.Effort, Channel: launch.Channel, ReadOnly: launch.ReadOnly, Worktree: launch.Worktree}
		previous := prev.SessionID
		if !active {
			previous = ""
		}
		claimed, err := rolepipeline.ClaimDelivery(ctx, h, p, target, previous, time.Now())
		if err != nil {
			return
		}
		if launch.Worktree {
			cwd, err = rolepipeline.PrepareWorkspace(ctx, h, claimed, prev, func() (string, error) {
				wt, err := s.newWorktree(ctx, string(prev.MachineID), cwd, fmt.Sprintf("role-%s-%d", short(t.ID), stageIndex+1))
				return wt.Path, err
			})
			if err != nil {
				return
			}
		}
		resolved.Workdir = cwd
		op := claimed.Delivery
		if !rolepipeline.StillClaimed(ctx, h, op) {
			return
		}
		c, err := s.startRoleWorker(ctx, t, resolved, pick, s.roleStageMessage(ctx, t, p, stageIndex), t.Title, op.Key)
		if sendUnknown(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || err == nil && c.SessionID == "" {
			return
		}
		if err := rolepipeline.FinishDelivery(ctx, h, op, assistantwire.RolePipelineSessionID(c.SessionID), c.Agent, err, time.Now()); err != nil {
			s.logf("task %s: record handoff: %v", t.ID, err)
		}
	}()
}

func (s *Service) updateRolePipeline(ctx context.Context, todoID string, now time.Time, mutate func(*assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error)) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return rolepipeline.Update(
		func() (*assistantwire.RolePipeline, error) { return s.loadRolePipeline(ctx, todoID) },
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return s.saveRolePipeline(ctx, p, expected, now)
		}, now, mutate)
}

// releaseResolvedSeats releases every read-only seat session once a parallel verification round has resolved.
func (s *Service) releaseResolvedSeats(ctx context.Context, todoID string, p *assistantwire.RolePipeline, stageIndex int, decision assistantwire.RolePipelineDecision) {
	if !rolepipeline.ShouldReleaseSeats(p, stageIndex, decision) {
		return
	}
	s.releaseSeats(ctx, todoID, p.Stages[stageIndex].VerifySeats)
}

func (s *Service) releaseSeats(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat) {
	for _, seat := range seats {
		if seat.MachineID != "" && seat.SessionID != "" {
			s.releaseRoleStageAgent(ctx, todoID, string(seat.MachineID), string(seat.SessionID))
		}
	}
}

type verifySeatStart struct {
	role    assistantwire.CollaborationRoleSlug
	machine assistantwire.RolePipelineMachineID
	session assistantwire.RolePipelineSessionID
	runtime string
	cwd     string
	err     error
}

// dispatchParallelVerify starts one read-only session per seat at the locked upstream commit, releasing the writer.
func (s *Service) dispatchParallelVerify(ctx context.Context, todoID string, stageIndex int) {
	s.rolePipelines.mu.Lock()
	if s.rolePipelines.starting == nil {
		s.rolePipelines.starting = map[string]bool{}
	}
	if s.rolePipelines.starting[todoID] {
		s.rolePipelines.mu.Unlock()
		return
	}
	s.rolePipelines.starting[todoID] = true
	s.rolePipelines.mu.Unlock()
	defer func() {
		s.rolePipelines.mu.Lock()
		delete(s.rolePipelines.starting, todoID)
		s.rolePipelines.mu.Unlock()
	}()
	now := time.Now()
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil || !rolepipeline.ParallelStageActive(p, stageIndex) {
		return
	}
	t, ok := s.todoNow(todoID)
	if !ok {
		return
	}
	head := rolepipeline.LastProducedHead(p)
	if head == "" {
		s.failParallelSeats(ctx, todoID, stageIndex, "there is no upstream commit to verify")
		return
	}
	p, _, err = s.updateRolePipeline(ctx, todoID, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !rolepipeline.ParallelStageActive(p, stageIndex) {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		changed := rolepipeline.LockParallelHead(p, stageIndex, head)
		if len(p.Stages[stageIndex].VerifySeats) == 0 {
			p.Stages[stageIndex].VerifySeats = rolepipeline.InitialSeats(p.Stages[stageIndex].ParallelRoles)
			changed = true
		}
		return assistantwire.RolePipelineDecision{}, changed, nil
	})
	if err != nil || !rolepipeline.ParallelStageActive(p, stageIndex) {
		return
	}
	stage := p.Stages[stageIndex]
	var pending []assistantwire.CollaborationRoleSlug
	for _, seat := range stage.VerifySeats {
		if seat.State == assistantwire.RolePipelineSeatStatePending && seat.SessionID == "" {
			pending = append(pending, seat.Role)
		}
	}
	if len(pending) == 0 {
		s.scheduleSeatTimeoutFor(ctx, todoID, stageIndex, p)
		return
	}
	ref, ok := rolepipeline.PriorStageSession(p, stageIndex)
	if !ok || ref.MachineID == "" || ref.Cwd == "" {
		if agent, active := rolePipelineAgent(t); active {
			ref = rolepipeline.LiveStageSession(p, assistantwire.RolePipelineMachineID(agent.MachineID), assistantwire.RolePipelineSessionID(agent.SessionID), agent.Agent, agent.Cwd)
			ok = ref.MachineID != "" && ref.Cwd != ""
		}
	}
	cwd := ref.Cwd
	if wt := rolepipeline.ExistingPipelineWorktree(p, stageIndex); wt != "" {
		cwd = wt
	}
	if !ok || ref.MachineID == "" || cwd == "" {
		s.failParallelSeats(ctx, todoID, stageIndex, "no workspace is available for the verification seats")
		return
	}
	// Record the writer session before the seats release it, so rework or a later stage can hand off from it.
	if active, linked := rolePipelineAgent(t); linked && active.SessionID != "" {
		prev := rolepipeline.PreviousProducingStage(p, stageIndex)
		prevStage := p.Stages[prev]
		s.bindRoleStageSession(ctx, todoID, assistantwire.RolePipelineStageSession{StageIndex: prev,
			MachineID: assistantwire.RolePipelineMachineID(active.MachineID), SessionID: assistantwire.RolePipelineSessionID(active.SessionID),
			Agent: active.Agent, Cwd: active.Cwd, ReadOnly: prevStage.ReadOnly, Worktree: prevStage.Worktree}, now)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var finalP *assistantwire.RolePipeline
	var finalDec assistantwire.RolePipelineDecision
	for _, role := range pending {
		wg.Go(func() {
			r := s.startVerifySeat(ctx, t, p, stage, role, ref.MachineID, cwd, head)
			result := rolepipeline.SeatStartResult{Role: r.role, MachineID: r.machine, SessionID: r.session}
			if r.err != nil {
				result.Err = r.err.Error()
			}
			updated, dec, uerr := s.updateRolePipeline(ctx, todoID, time.Now(), func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
				d, changed := rolepipeline.ApplySeatStart(p, stageIndex, result, time.Now())
				return d, changed, nil
			})
			if uerr != nil {
				s.logf("task %s: verification seat %s: %v", todoID, role, uerr)
			}
			if r.err == nil && r.session != "" {
				// Persist and link this seat immediately so an early report finds its session supervised.
				live := false
				if uerr == nil && updated != nil {
					if seatRole, found := rolepipeline.ActiveSeatForSession(updated, stageIndex, r.machine, r.session); found && seatRole == r.role {
						if lerr := s.linkTodoAgentMembership(ctx, todoID, string(r.machine), string(r.session), t.Title, r.cwd, r.runtime, "", "role-seat", "", todoAgentLinkMode{}); lerr != nil {
							s.logf("task %s: verification seat %s link: %v", todoID, r.role, lerr)
						} else {
							live = true
						}
					}
				}
				if live {
					// Cancellation may have landed between the save and the link: re-check and release if gone.
					if curP, lerr := s.loadRolePipeline(ctx, todoID); lerr != nil {
						live = false
					} else {
						_, live = rolepipeline.ActiveSeatForSession(curP, stageIndex, r.machine, r.session)
					}
				}
				if !live {
					s.releaseRoleStageAgent(ctx, todoID, string(r.machine), string(r.session))
				}
			}
			if uerr == nil && updated != nil && dec.State != "" && !dec.Waiting {
				mu.Lock()
				if finalP == nil {
					finalP, finalDec = updated, dec
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	reference := finalP
	if reference == nil {
		if latest, lerr := s.loadRolePipeline(ctx, todoID); lerr == nil {
			reference = latest
		}
	}
	live := make(map[assistantwire.RolePipelineSessionID]bool)
	if reference != nil && stageIndex >= 0 && stageIndex < len(reference.Stages) {
		for _, seat := range reference.Stages[stageIndex].VerifySeats {
			if seat.SessionID != "" {
				live[seat.SessionID] = true
			}
		}
	}
	if cur, ok := s.todoNow(todoID); ok {
		for _, a := range cur.Agents {
			if a.SessionID == "" || a.ReleasedAt != nil || a.DismissedAt != nil || live[assistantwire.RolePipelineSessionID(a.SessionID)] {
				continue
			}
			s.releaseRoleStageAgent(ctx, todoID, a.MachineID, a.SessionID)
		}
	}
	if finalP != nil {
		s.finishParallelRound(ctx, todoID, finalP, stageIndex, finalDec, time.Now())
		return
	}
	if reference != nil {
		s.scheduleSeatTimeoutFor(ctx, todoID, stageIndex, reference)
	}
}

// startVerifySeat resolves one seat role through /model-roles and starts its independent read-only session.
func (s *Service) startVerifySeat(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage,
	role assistantwire.CollaborationRoleSlug, machine assistantwire.RolePipelineMachineID, cwd, head string) verifySeatStart {
	out := verifySeatStart{role: role, machine: machine, cwd: cwd}
	stage.Role, stage.ReadOnly, stage.Worktree = role, true, false
	prompt := rolepipeline.VerifySeatMessage(p, p.Current, string(stage.Kind), role, head, string(s.lang(ctx)))
	resolved, pick, err := s.resolveRoleWorker(ctx, t, rolepipeline.WorkerDraft(p, stage, string(machine), cwd))
	if err != nil {
		out.err = err
		return out
	}
	c, err := s.startRoleWorker(ctx, t, resolved, pick, prompt, t.Title+" · "+string(role), "")
	out.err, out.session, out.runtime = err, assistantwire.RolePipelineSessionID(c.SessionID), cmp.Or(c.Agent, resolved.Runtime)
	return out
}

func (s *Service) scheduleSeatTimeoutFor(ctx context.Context, todoID string, stageIndex int, p *assistantwire.RolePipeline) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	deadline, ok := rolepipeline.NextSeatDeadline(p, stageIndex, rolepipeline.SeatTimeout)
	if !ok {
		return
	}
	if time.Until(deadline) <= 0 {
		s.expireVerifySeats(ctx, todoID, stageIndex)
		return
	}
	time.AfterFunc(time.Until(deadline), func() { s.expireVerifySeats(context.Background(), todoID, stageIndex) })
}

func (s *Service) finishParallelRound(ctx context.Context, todoID string, saved *assistantwire.RolePipeline, stageIndex int, decision assistantwire.RolePipelineDecision, now time.Time) {
	if decision.Waiting {
		s.scheduleSeatTimeoutFor(ctx, todoID, stageIndex, saved)
		return
	}
	s.releaseResolvedSeats(ctx, todoID, saved, stageIndex, decision)
	if cur, ok := s.todoNow(todoID); ok {
		s.afterParallelDecision(ctx, cur, saved, decision, now)
	}
}

// expireVerifySeats degrades timed-out seats to failed so a stuck seat never blocks the pipeline forever.
func (s *Service) expireVerifySeats(ctx context.Context, todoID string, stageIndex int) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	now := time.Now()
	saved, decision, err := s.updateRolePipeline(ctx, todoID, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if p.Current != stageIndex || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		dec, changed := rolepipeline.ExpireSeats(p, now, rolepipeline.SeatTimeout)
		if !changed {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		return dec, true, nil
	})
	if err != nil || saved == nil {
		return
	}
	s.finishParallelRound(ctx, todoID, saved, stageIndex, decision, now)
}

// failParallelSeats fails every outstanding seat with reason (no upstream commit, no workspace) and settles.
func (s *Service) failParallelSeats(ctx context.Context, todoID string, stageIndex int, reason string) {
	now := time.Now()
	saved, decision, err := s.updateRolePipeline(ctx, todoID, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !rolepipeline.ParallelStageActive(p, stageIndex) {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		changed := false
		for _, seat := range append([]assistantwire.RolePipelineVerifySeat(nil), p.Stages[stageIndex].VerifySeats...) {
			if rolepipeline.SeatFailed(p, stageIndex, seat.Role, reason, now) {
				changed = true
			}
		}
		if !changed {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		if dec, resolved := rolepipeline.SettleSeats(p, now); resolved {
			return dec, true, nil
		}
		return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}, true, nil
	})
	if err != nil || saved == nil {
		s.logf("task %s: parallel verification failure: %v", todoID, err)
		return
	}
	s.finishParallelRound(ctx, todoID, saved, stageIndex, decision, now)
}

// afterParallelDecision wakes the supervisor for the final pass or dispatches the next/rework stage.
func (s *Service) afterParallelDecision(ctx context.Context, t Todo, p *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) {
	if decision.WaitReview {
		s.markRolePipelineReview(ctx, t, p, now)
		return
	}
	if decision.Rework || (decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning) {
		s.dispatchRoleStage(ctx, t, p)
	}
}

func (s *Service) sendRoleStageMessage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stageIndex int) {
	agent, ok := rolePipelineAgent(t)
	if !ok {
		return
	}
	target := rolepipeline.LiveStageSession(p, assistantwire.RolePipelineMachineID(agent.MachineID), assistantwire.RolePipelineSessionID(agent.SessionID), agent.Agent, agent.Cwd)
	target.StageIndex, target.ReadOnly = stageIndex, p.Stages[stageIndex].ReadOnly
	if err := rolepipeline.SendStage(ctx, personalHost{s, t}, p, target, s.roleStageMessage(ctx, t, p, stageIndex), sendUnknown); err != nil {
		s.logf("task %s: pipeline stage %d message: %v", t.ID, stageIndex+1, err)
	}
}

// roleStageMessage is the compact handoff an advancing stage receives on an existing or newly started Agent.
func (s *Service) roleStageMessage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stageIndex int) string {
	return rolepipeline.StageMessage(p, stageIndex, string(s.lang(ctx)), t.Title, t.Notes)
}

// dispatchRoleStage sends the current stage's prompt to the to-do's working agent. No agent yet is not an error: the
// document is durable and the app shows the stage waiting. The agent reports back through report_to_supervisor.
func (s *Service) dispatchRoleStage(ctx context.Context, t Todo, p *assistantwire.RolePipeline) {
	if p == nil || p.Delivery != nil || !s.rolePipelineOn(ctx) || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) ||
		p.Current < 0 || p.Current >= len(p.Stages) {
		return
	}
	if len(p.Stages[p.Current].ParallelRoles) > 0 {
		go s.dispatchParallelVerify(context.WithoutCancel(ctx), t.ID, p.Current)
		return
	}
	if rolepipeline.PersonalStage(p) {
		if _, err := s.beginPersonalStage(ctx, t, p, ""); err != nil {
			s.logf("task %s: dispatch personal stage: %v", t.ID, err)
		}
		return
	}
	agent, ok := rolePipelineAgent(t)
	if !ok {
		if _, has := rolepipeline.PriorStageSession(p, p.Current); has {
			go s.handoffRoleStage(context.WithoutCancel(ctx), t, p, p.Current)
		} else {
			s.resumeRolePlan(ctx, t, p)
		}
		return
	}
	if rolepipeline.StageBoundToAgent(p, assistantwire.RolePipelineMachineID(agent.MachineID), assistantwire.RolePipelineSessionID(agent.SessionID)) {
		return
	}
	s.handoffRoleStage(context.WithoutCancel(ctx), t, p, p.Current)
}

func rolePipelineAgent(t Todo) (TodoAgent, bool) {
	for i := len(t.Agents) - 1; i >= 0; i-- {
		a := t.Agents[i]
		if a.SessionID != "" && a.ReleasedAt == nil && a.DismissedAt == nil {
			return a, true
		}
	}
	return TodoAgent{}, false
}

// rolePipelineReport feeds a report_to_supervisor receipt into an active pipeline and reports its outcome.
func (s *Service) rolePipelineReport(ctx context.Context, t Todo, machine, session, kind, head, artifactRef, verdict, summary string, findings, evidence []string, now time.Time) rolePipelineReportOutcome {
	if !s.rolePipelineOn(ctx) {
		return rolePipelineReportOutcome{}
	}
	p, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil {
		return rolePipelineReportOutcome{Note: "Collaboration pipeline: could not read its state: " + err.Error(), Handled: true, Refused: true}
	}
	if p == nil || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) {
		return rolePipelineReportOutcome{}
	}
	if rolepipeline.PersonalStage(p) {
		return rolePipelineReportOutcome{Handled: true, Refused: true, Note: "This stage is assigned to a personal Agent."}
	}
	if kind != upReportDone && kind != upReportBlocked {
		return rolePipelineReportOutcome{}
	}
	receiptKind := assistantwire.RoleReceiptDone
	if kind == upReportBlocked {
		receiptKind = assistantwire.RoleReceiptBlocked
	}
	in := assistantwire.RolePipelineReceipt{
		StageIndex: p.Current, Kind: receiptKind, Head: head, ArtifactRef: artifactRef, Verdict: verdict,
		Summary: summary, Findings: append(append([]string{}, findings...), evidence...),
	}
	in.SeatRole, err = rolepipeline.Reporter(p, machine, session)
	if err != nil {
		return rolePipelineReportOutcome{Note: err.Error(), Handled: true, Refused: true}
	}
	expected := rolepipeline.ReportRevision(p, in)
	saved, decision, err := s.applyRolePipelineReceipt(ctx, t.ID, in, expected, now)
	if err != nil {
		return rolePipelineReportOutcome{Note: "Collaboration pipeline: receipt not accepted: " + err.Error(), Handled: true, Refused: true}
	}
	if cur, ok := s.todoNow(t.ID); ok && (decision.Rework || (decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning)) {
		s.dispatchRoleStage(ctx, cur, saved)
	}
	out := rolepipeline.OutcomeFor(decision, in.SeatRole)
	if out.WaitReview {
		if cur, ok := s.todoNow(t.ID); ok {
			s.markRolePipelineReview(ctx, cur, saved, now)
		}
	}
	return out
}

func (s *Service) rolePipelineRoutes() {
	s.handleTodoAndTask(assistantwire.RouteTodoRolePipelineDispatch, assistantwire.RouteTaskRolePipelineDispatch, s.dispatchPersonalRoute)
	s.handleTodoAndTask(assistantwire.RouteTodoRolePipeline, assistantwire.RouteTaskRolePipeline, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot read a pipeline"))
			return
		}
		if !s.rolePipelineOn(r.Context()) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		p, err := s.loadRolePipeline(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if p == nil {
			apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", errRolePipelineNotFound)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.handleTodoAndTask(assistantwire.RouteTodoRolePipelineStart, assistantwire.RouteTaskRolePipelineStart, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.rolePipelineOn(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		var in assistantwire.RolePipelineStartRequest
		if err := decodeBody(w, r, &in, rolePipelineBodyMost); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		t, ok := s.todoNow(r.PathValue("id"))
		if !ok || t.DoneAt != nil || t.Cancelled() {
			apierr.WriteCode(w, http.StatusConflict, "todo_not_open", errors.New("the to-do is not open"))
			return
		}
		p, err := s.createRolePipelineDocument(ctx, t, in, time.Now())
		if err == nil {
			if rolepipeline.PersonalStage(p) {
				p, err = s.beginPersonalStage(ctx, t, p, roleDispatchDevice(r))
			} else {
				s.dispatchRoleStage(ctx, t, p)
			}
		}
		if err != nil {
			rolePipelineWriteError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.handleTodoAndTask(assistantwire.RouteTodoRolePipelineReceipt, assistantwire.RouteTaskRolePipelineReceipt, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.rolePipelineOn(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		var in assistantwire.RolePipelineReceiptRequest
		if err := decodeBody(w, r, &in, rolePipelineBodyMost); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		saved, decision, err := s.applyRolePipelineReceipt(ctx, r.PathValue("id"), in.Receipt, in.ExpectedRevision, time.Now())
		if err != nil {
			rolePipelineWriteError(w, err)
			return
		}
		if t, ok := s.todoNow(r.PathValue("id")); ok {
			if decision.WaitReview {
				s.markRolePipelineReview(ctx, t, saved, time.Now())
			}
			if decision.Rework || (decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning) {
				s.dispatchRoleStage(ctx, t, saved)
			}
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved, Decision: &decision})
	})
	s.handleTodoAndTask(assistantwire.RouteTodoRolePipelineHotSwap, assistantwire.RouteTaskRolePipelineHotSwap, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.rolePipelineOn(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		var in assistantwire.RolePipelineHotSwapRequest
		if err := decodeBody(w, r, &in, rolePipelineBodyMost); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		p, err := s.hotSwapRole(ctx, r.PathValue("id"), in, time.Now())
		if err != nil {
			rolePipelineWriteError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.handleTodoAndTask(assistantwire.RouteTodoRolePipelineCancel, assistantwire.RouteTaskRolePipelineCancel, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.rolePipelineOn(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		p, err := s.loadRolePipeline(ctx, r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if p == nil {
			apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", errRolePipelineNotFound)
			return
		}
		if p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
			apierr.WriteCode(w, http.StatusConflict, "pipeline_not_running", errors.New("the pipeline is not running"))
			return
		}
		p.State = assistantwire.RolePipelineCancelled
		p.PersonalTurn = nil
		saved, err := s.saveRolePipeline(ctx, p, p.Revision, time.Now())
		if err != nil {
			rolePipelineWriteError(w, err)
			return
		}
		if p.Current >= 0 && p.Current < len(saved.Stages) {
			s.releaseSeats(ctx, string(saved.TodoID), saved.Stages[p.Current].VerifySeats)
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved})
	})
	s.handle(assistantwire.RouteTodoRolePipelineRoleCatalog, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot read the role catalog"))
			return
		}
		ctx := r.Context()
		out := assistantwire.CollaborationRolesResponse{Roles: s.collaborationRoles(ctx)}
		if r.URL.Query().Get("personal_agents") == "1" && roleDispatchDevice(r) != "" && s.rolePipelineOn(ctx) {
			out.PersonalAgents = rolepipeline.PersonalAgents(ctx, s.ext, "")
		}
		apierr.WriteJSON(w, out)
	})
	s.handle(assistantwire.RouteTodoRolePipelineRoleConfig, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change the role catalog"))
			return
		}
		var in assistantwire.CollaborationRolesConfigRequest
		if err := decodeBody(w, r, &in, rolePipelineBodyMost); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.CollaborationRolesResponse{Roles: s.collaborationRoles(r.Context())})
	})
}

// hotSwapRole changes the current stage's role in place, keeping its workspace and permission ceiling.
func (s *Service) hotSwapRole(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	in.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(in.Role))))
	if !rolepipeline.ValidRoleSlug(string(in.Role)) {
		return nil, fmt.Errorf("%w: role must be @name", errRolePipelineInvalid)
	}
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errRolePipelineNotFound
	}
	idx, from, changed, err := rolepipeline.PrepareHotSwap(p, in, s.collaborationRoles(ctx))
	if err != nil {
		return nil, err
	}
	if !changed {
		return p, nil
	}
	stage := &p.Stages[idx]
	if stage.PersonalAgent != nil {
		if err := rolepipeline.HotSwapPersonal(p, idx, from, in, now); err != nil {
			return nil, err
		}
		return s.saveRolePipeline(ctx, p, p.Revision, now)
	}
	machine := ""
	if t, ok := s.todoNow(todoID); ok {
		if agent, working := rolePipelineAgent(t); working {
			machine = agent.MachineID
		}
	}
	role, _ := rolepipeline.Find(s.collaborationRoles(ctx), string(in.Role))
	stage.Launcher, stage.Runtime, stage.Model = cmp.Or(in.Launcher, role.Launcher), cmp.Or(in.Runtime, role.Runtime), cmp.Or(in.Model, role.Model)
	swap := assistantwire.RolePipelineHotSwap{StageIndex: idx, FromRole: from, ToRole: in.Role, Runtime: in.Runtime, Launcher: in.Launcher, Model: in.Model, Reason: clip(strings.TrimSpace(in.Reason), 300), At: now}
	p.HotSwaps = append(p.HotSwaps, swap)
	if len(p.HotSwaps) > 20 {
		p.HotSwaps = p.HotSwaps[len(p.HotSwaps)-20:]
	}
	saved, err := s.saveRolePipeline(ctx, p, p.Revision, now)
	if err == nil && idx == p.Current && machine != "" {
		if t, ok := s.todoNow(todoID); ok {
			s.dispatchRoleStage(ctx, t, saved)
		}
	}
	return saved, err
}

func rolePipelineWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errRolePipelineOff):
		apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", err)
	case errors.Is(err, errRolePipelineNotFound):
		apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", err)
	case errors.Is(err, errRolePipelineConflict):
		apierr.WriteCode(w, http.StatusConflict, "pipeline_conflict", err)
	case errors.Is(err, errRolePipelineInvalid):
		apierr.WriteCode(w, http.StatusBadRequest, "pipeline_invalid", err)
	default:
		apierr.Write(w, http.StatusServiceUnavailable, err)
	}
}

func roleDispatchDevice(r *http.Request) string {
	if !requestrole.OwnFullDevice(r) {
		return ""
	}
	return sanitizeOriginDeviceID(r.Header.Get(assistantwire.DeviceIDHeader))
}

// A later stage has no live originating device. A session with a background
// lease may proceed through the connector's own checks; otherwise only the
// owner can initiate the turn, from the current revision of the task rail.
func (s *Service) dispatchPersonalRoute(w http.ResponseWriter, r *http.Request) {
	device := roleDispatchDevice(r)
	if device == "" {
		apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
		return
	}
	ctx := r.Context()
	if !s.rolePipelineOn(ctx) {
		rolePipelineWriteError(w, errRolePipelineOff)
		return
	}
	var in struct {
		Revision int64 `json:"expected_revision"`
	}
	if err := decodeBody(w, r, &in, rolePipelineBodyMost); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	id := r.PathValue("id")
	p, err := s.loadRolePipeline(ctx, id)
	if err != nil {
		rolePipelineWriteError(w, err)
		return
	}
	t, ok := s.todoNow(id)
	if !ok || t.DoneAt != nil || t.Cancelled() || !rolepipeline.PersonalStage(p) || p.Revision != in.Revision || p.PersonalTurn == nil || p.PersonalTurn.ID != "" {
		rolePipelineWriteError(w, errRolePipelineConflict)
		return
	}
	saved, err := s.beginPersonalStage(ctx, t, p, device)
	if err != nil {
		rolePipelineWriteError(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved})
}

// personalHost runs one to-do's personal stage through the rolepipeline component.
type personalHost struct {
	s *Service
	t Todo
}

func (h personalHost) ConnectorTool(name string) bool { return h.s.ext.ConnectorTool(name) }
func (h personalHost) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	return h.s.ext.CallTool(ctx, machine, session, name, args, assistant)
}
func (h personalHost) Load(ctx context.Context) (*assistantwire.RolePipeline, error) {
	return h.s.loadRolePipeline(ctx, h.t.ID)
}
func (h personalHost) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.s.saveRolePipeline(ctx, p, expected, now)
}
func (h personalHost) On(ctx context.Context) bool { return h.s.rolePipelineOn(ctx) }
func (h personalHost) Title() string               { return h.t.Title }
func (h personalHost) Message(ctx context.Context, p *assistantwire.RolePipeline) string {
	return h.s.roleStageMessage(ctx, h.t, p, p.Current)
}
func (h personalHost) Send(ctx context.Context, name string, args json.RawMessage, device string) (proto.ToolResult, bool) {
	sid := cmp.Or(h.t.Origin, h.s.settings(ctx).Main)
	cc := h.s.connectorCallContext(ctx, sid)
	cc.OriginDeviceID = device
	ctx = connector.WithCallContext(connector.WithoutOwnerCaller(ctx), cc)
	if device != "" {
		ctx = connector.ConfirmEach(ctx)
	}
	return h.s.ext.CallTool(ctx, h.s.conversationMachine(ctx, sid, ""), sid, name, args, true)
}
func (h personalHost) Advance(ctx context.Context, saved *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision) {
	if decision.WaitReview {
		h.s.markRolePipelineReview(ctx, h.t, saved, time.Now())
	}
	if decision.Rework || decision.Accepted && decision.State == assistantwire.RolePipelineRunning {
		h.s.dispatchRoleStage(ctx, h.t, saved)
	}
}
func (h personalHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

func (s *Service) beginPersonalStage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error) {
	return rolepipeline.ClaimTurn(ctx, personalHost{s, t}, p, device, assistantwire.RoleTurnID(randomHex(16)), time.Now())
}

func (s *Service) pollPersonalStages(ctx context.Context) {
	if s.ext == nil || !s.rolePipelineOn(ctx) {
		return
	}
	var ids []string
	if st, ok := s.store().(interface {
		PersonalRolePipelineIDs(context.Context) ([]string, error)
	}); ok {
		var err error
		if ids, err = st.PersonalRolePipelineIDs(ctx); err != nil {
			s.logf("personal stage poll: %v", err)
			return
		}
	} else {
		s.rolePipelines.mu.Lock()
		for id, p := range s.rolePipelines.byTodo {
			if p.PersonalTurn != nil && p.PersonalTurn.ID != "" {
				ids = append(ids, id)
			}
		}
		s.rolePipelines.mu.Unlock()
	}
	if len(ids) == 0 || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	for _, id := range ids {
		if t, ok := s.todoNow(id); ok && ctx.Err() == nil && t.DoneAt == nil && !t.Cancelled() {
			rolepipeline.PollTurn(ctx, personalHost{s, t}, time.Now())
		}
	}
}

func (h personalHost) Call(ctx context.Context, machine, method string, params, out any) error {
	return h.s.call(ctx, machine, method, params, out)
}
func (h personalHost) Link(ctx context.Context, ss assistantwire.RolePipelineStageSession) error {
	return h.s.linkTodoAgentMembership(ctx, h.t.ID, string(ss.MachineID), string(ss.SessionID), h.t.Title, ss.Cwd, ss.Agent, "", "role-stage", "", todoAgentLinkMode{})
}
func (h personalHost) Release(ctx context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) {
	h.s.releaseRoleStageAgent(ctx, h.t.ID, string(machine), string(session))
}

func (s *Service) pollRoleDeliveries(ctx context.Context) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	s.rolePipelines.mu.Lock()
	pending := rolepipeline.Outstanding(s.rolePipelines.byTodo)
	s.rolePipelines.mu.Unlock()
	for id, p := range pending {
		if t, ok := s.todoNow(id); ok {
			if err := rolepipeline.ReconcileDelivery(ctx, personalHost{s, t}, p, time.Now()); err != nil {
				s.logf("task %s: check handoff: %v", id, err)
			}
		}
	}
}
