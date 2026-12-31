package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The multi-role stage pipeline (docs/assistant/collaboration-roles.md, Labs: collaboration_roles): one ordered Postgres document per to-do; receipts satisfy the stage contract and never infer completion from silence.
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
	return s.settings(ctx).Features.On(featurechannel.FeatureCollaborationRoles())
}
func (s *Service) checkRolePipelineMachine(ctx context.Context, t PlanTask, machine string, checkPresence, allowOffline bool) error {
	if !s.rolePipelineOn(ctx) || t.RolePipeline == nil || !t.RolePipeline.Enabled || machine == "" {
		return nil
	}
	var pipe *assistantwire.RolePipeline
	if t.TodoID != "" {
		pipe, _ = s.loadRolePipeline(ctx, t.TodoID)
	}
	if pipe == nil {
		var err error
		if pipe, err = s.previewRolePlan(ctx, t); err != nil || pipe == nil {
			return err
		}
	}
	return s.checkRolePipelineStages(ctx, t, pipe.Stages, machine, checkPresence, allowOffline)
}
func (s *Service) checkRolePipelineStages(ctx context.Context, t PlanTask, stages []assistantwire.RolePipelineStage, machine string, checkPresence, allowOffline bool) error {
	if m, ok := s.machineByName(ctx, machine); ok {
		machine = m.ID
	}
	return s.models().PipelineStageCompatibility(ctx, s.planTaskLaunchReq(ctx, &t), stages, machine, checkPresence, allowOffline)
}
func (s *Service) dispatchRolePipelineForTodo(ctx context.Context, todoID string) {
	if p, err := s.loadRolePipeline(ctx, todoID); s.rolePipelineOn(ctx) && err == nil && p != nil {
		if t, ok := s.todoNow(todoID); ok {
			s.dispatchRoleStage(ctx, t, p)
		}
	}
}

func (s *Service) hydrateTodoRolePipelines(ctx context.Context, list []listedTodo) error {
	if !s.rolePipelineOn(ctx) {
		return nil
	}
	_, err := s.todoFactsOf(ctx, list, s.location(ctx), s.viewBook.Now())
	return err
}

func (s *Service) projectionPipelines(ctx context.Context, list []listedTodo) (map[string]*assistantwire.RolePipeline, error) {
	if !s.rolePipelineOn(ctx) {
		return nil, nil
	}
	gen := s.todos.gen.Load()
	host := rolePipelineStoreHost{s}
	loaded, missing, pipeGen := s.rolePipelines.CachedManyWithGen(todoQueuedPlanIDs(list))
	if len(missing) == 0 {
		return loaded, ctx.Err()
	}
	fresh, err := todolist.ReadPipelines(ctx, host.Store(), missing)
	if err != nil {
		return nil, err
	}
	s.rolePipelines.MergeFetched(pipeGen, missing, fresh, loaded,
		func(id string, p *assistantwire.RolePipeline) bool {
			s.todos.mu.RLock()
			resident := gen == s.todos.gen.Load() && s.todos.todos[id] != nil
			if resident {
				host.SetCached(id, p)
			}
			s.todos.mu.RUnlock()
			return resident
		},
		func(id string, _ *assistantwire.RolePipeline) *assistantwire.RolePipeline {
			if current := host.Cached(id); current != nil {
				host.ScheduleTimeout(ctx, id, current)
				return host.Cached(id)
			}
			return nil
		})
	return loaded, ctx.Err()
}

type taskFactsOnly struct{}

func (s *Service) projectRolePipelines(ctx context.Context, list []listedTodo, facts []projection.Facts, runs todoRunInputs, superseded map[string][2]string, now time.Time) error {
	if ctx.Value(taskFactsOnly{}) == true {
		return nil
	}
	loaded, err := s.projectionPipelines(ctx, list)
	if err != nil {
		return err
	}
	if len(loaded) == 0 {
		for i := range list {
			list[i].RolePipeline = nil
		}
		return ctx.Err()
	}
	if superseded == nil {
		superseded = s.todoSupersededFor(list, now)
	}
	for i := range list {
		id := list[i].ID
		p := loaded[id]
		if p == nil {
			list[i].RolePipeline = nil
			continue
		}
		_, isSuperseded := superseded[id]
		if isSuperseded && p.State != assistantwire.RolePipelineCompleted && p.State != assistantwire.RolePipelineCancelled {
			s.syncRolePipelineLifecycle(ctx, list[i].Todo, rolepipeline.TaskReviewSuperseded, now)
			p = cmp.Or(s.rolePipelines.Cached(id), p)
		}
		tf := s.rolePipelineRowFacts(ctx, list[i], &facts[i])
		tf.Superseded = isSuperseded
		list[i].RolePipeline = todolist.PipelineSummary(p, tf, facts[i].Agents, runs.sessions, now)
	}
	return ctx.Err()
}

// Sync the authoritative task occurrence and its pipeline with the same writer fence used by reopen. Dispatching a
// reopened stage and releasing retired seats re-enter the task membership writer, so both run after Unlock.
func (s *Service) syncRolePipelineLifecycle(ctx context.Context, expected Todo, verdict string, now time.Time) {
	s.todos.writing.Lock()
	cur, ok := s.todoNow(expected.ID)
	if ok && verdict == rolepipeline.TaskReviewSuperseded {
		_, ok = s.todoSupersededFor([]listedTodo{{Todo: cur}}, now)[cur.ID]
	}
	var saved *assistantwire.RolePipeline
	var res rolepipeline.TaskReviewSync
	if ok && cur.CreatedAt.Equal(expected.CreatedAt) && cur.StartError == expected.StartError &&
		rolepipeline.SameLifecycleTimes(cur.DoneAt, expected.DoneAt, cur.ReopenedAt, expected.ReopenedAt) {
		saved, res = rolepipeline.SyncTaskLifecycle(ctx, s.rolePipelineManagerHost(), expected.ID, verdict, now)
	}
	s.todos.writing.Unlock()
	if saved == nil {
		return
	}
	if len(saved.RetiredSeats) > 0 {
		if err := rolepipeline.ReleaseRetiredSeatsFor(ctx, s.rolePipelineManagerHost(), expected.ID, saved, now); err != nil {
			s.logf("task %s: release retired pipeline seats: %v", expected.ID, err)
		}
	}
	if res.Dispatch {
		if t, ok := s.todoNow(expected.ID); ok {
			if err := s.dispatchRoleStage(ctx, t, saved); err != nil {
				s.logf("task %s: dispatch reopened collaboration pipeline: %v", expected.ID, err)
			}
		}
	}
}

// loadRolePipeline reads the cached document, or the store row once; a missing document is (nil, nil).
func (s *Service) loadRolePipeline(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	return rolepipeline.Load(ctx, rolePipelineStoreHost{s}, todoID)
}

// rearmRolePipelineTimeouts restores persisted pending/running seat timers after a manager restart.
func (s *Service) rearmRolePipelineTimeouts(ctx context.Context) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	ids := s.todos.pipelineScanIDs()
	for id := range rolepipeline.LoadMissing(ctx, rolePipelineStoreHost{s}, ids) {
		if p := s.rolePipelines.Cached(id); p != nil {
			rolepipeline.ScheduleReceiptNudge(ctx, s.roleLinks(id), p)
		}
	}
}

func (b *todoBook) pipelineScanIDs() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.PipelineScanIDs(b.todos)
}

// saveRolePipeline writes with compare-and-set on expected revision and returns the new revision.
func (s *Service) saveRolePipeline(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.Save(ctx, rolePipelineStoreHost{s}, p, expected, now)
}
func (s *Service) deleteRolePipeline(ctx context.Context, todoID string) {
	rolepipeline.Delete(ctx, rolePipelineStoreHost{s}, todoID)
}

// rolePipelineStoreHost adapts Service's cache and store for the pipeline persistence component.
type rolePipelineStoreHost struct{ s *Service }

func (h rolePipelineStoreHost) On(ctx context.Context) bool { return h.s.rolePipelineOn(ctx) }
func (h rolePipelineStoreHost) Store() rolepipeline.PipelineStore {
	st, _ := h.s.store().(rolepipeline.PipelineStore)
	return st
}
func (h rolePipelineStoreHost) Cached(todoID string) *assistantwire.RolePipeline {
	return h.s.rolePipelines.Cached(todoID)
}
func (h rolePipelineStoreHost) SetCached(todoID string, p *assistantwire.RolePipeline) {
	h.s.rolePipelines.SetCached(todoID, p)
}
func (h rolePipelineStoreHost) PutCachedIfAbsent(todoID string, p *assistantwire.RolePipeline) {
	h.s.rolePipelines.PutCachedIfAbsent(todoID, p)
}
func (h rolePipelineStoreHost) DropCached(todoID string) {
	h.s.rolePipelines.DropCached(todoID)
}
func (h rolePipelineStoreHost) SaveCached(ctx context.Context, p *assistantwire.RolePipeline, expected int64) (*assistantwire.RolePipeline, error) {
	return h.s.rolePipelines.SaveCached(p, expected)
}
func (h rolePipelineStoreHost) LoadMissing(ctx context.Context, ids []string) map[string]*assistantwire.RolePipeline {
	return rolepipeline.LoadMissing(ctx, h, ids)
}
func (h rolePipelineStoreHost) ScheduleTimeout(ctx context.Context, todoID string, p *assistantwire.RolePipeline) {
	rolepipeline.ScheduleSeatTimeout(ctx, h.s.roleLinks(todoID), p.Current, p)
}
func (h rolePipelineStoreHost) Changed(ctx context.Context) { h.s.todosChanged(ctx) }
func (h rolePipelineStoreHost) Logf(format string, args ...any) {
	h.s.logf(format, args...)
}

// createRolePipeline validates, stores and dispatches the first stage to the to-do's working agent.
func (s *Service) createRolePipeline(ctx context.Context, todo Todo, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.CreateDocument(ctx, s.rolePipelineManagerHost(), todo.ID, todo.Title, in, now)
}

// createRolePipelineDocument writes the durable pipeline without sending its first prompt.
func (s *Service) createRolePipelineDocument(ctx context.Context, todo Todo, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.CreateDocumentOnly(ctx, s.rolePipelineManagerHost(), todo.ID, todo.Title, in, now)
}

// rolePipelineBlocksReview is true while a running pipeline has not passed its final contract.
func (s *Service) rolePipelineBlocksReview(ctx context.Context, t Todo) (bool, string) {
	return rolepipeline.BlocksReviewOperation(ctx, s.rolePipelineManagerHost(), t.ID)
}

// preflightUserCheckFeedbackPipeline validates owner feedback on a user_check task before any write.
func (s *Service) preflightUserCheckFeedbackPipeline(ctx context.Context, t Todo, note string, now time.Time) (bool, error) {
	return s.preflightUserCheckFeedbackPipelineRequest(ctx, t, note, "", now)
}
func (s *Service) preflightUserCheckFeedbackPipelineRequest(ctx context.Context, t Todo, note, requestKey string, now time.Time) (bool, error) {
	return rolepipeline.PreflightUserCheckFeedbackRequest(ctx, s.rolePipelineManagerHost(), t.ID, note, requestKey, now)
}

type rolePipelineReviewCommit = rolepipeline.ReviewCommit

func (s *Service) applyRolePipelineReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return rolepipeline.ApplyPipelineReceipt(ctx, s.rolePipelineManagerHost(), todoID, in, expected, now)
}

// planRolePipelineReview computes the pure pipeline transition for a review and the committed rework handoff intent.
func (s *Service) planRolePipelineReview(ctx context.Context, t Todo, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time, withDispatch bool) (*rolePipelineReviewCommit, error) {
	return rolepipeline.PlanReviewOperation(ctx, s.rolePipelineManagerHost(), t.ID, verdict, note, checks, requestKey, now, withDispatch)
}

// preflightRolePipelineRework validates a supervisor rework before any review ledger or feed write (read-only).
func (s *Service) preflightRolePipelineRework(ctx context.Context, t Todo, note string, checks []assistantwire.ReviewCheck, now time.Time) error {
	_, err := rolepipeline.CheckPreflightRework(ctx, s.rolePipelineManagerHost(), t.ID, note, checks, now)
	return err
}

// finishRolePipelineReviewCommit releases superseded seats, updates the cache and runs the prepared handoff or send.
func (s *Service) finishRolePipelineReviewCommit(ctx context.Context, t Todo, commit *rolePipelineReviewCommit, saved *assistantwire.RolePipeline) error {
	return rolepipeline.FinishReviewCommit(ctx, s.rolePipelineManagerHost(), t.ID, commit, saved)
}

// syncRolePipelineTaskReview makes task_review (and task lifecycle closure) authoritative over the pipeline.
func (s *Service) syncRolePipelineTaskReview(ctx context.Context, t Todo, verdict, note string, now time.Time) rolepipeline.TaskReviewSync {
	res, err := s.syncRolePipelineTaskReviewRequest(ctx, t, verdict, note, nil, "", now)
	if err != nil {
		s.logf("task %s: task_review pipeline sync: %v", t.ID, err)
	}
	return res
}

// syncRolePipelineTaskReviewRequest applies task_review to the pipeline with evidence and an optional operation key.
func (s *Service) syncRolePipelineTaskReviewRequest(ctx context.Context, t Todo, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time) (rolepipeline.TaskReviewSync, error) {
	return rolepipeline.SyncTaskReviewRequest(ctx, s.rolePipelineManagerHost(), t.ID, verdict, note, checks, requestKey, now)
}

// markRolePipelineReview moves the supervision ledger to pending_review and wakes the supervisor.
func (s *Service) markRolePipelineReview(ctx context.Context, t Todo, p *assistantwire.RolePipeline, now time.Time) error {
	if t.Supervision == nil || t.Supervision.Supervisor == "" {
		return nil
	}
	if p == nil || p.State != assistantwire.RolePipelinePendingReview || !rolepipeline.FinalPassed(p) {
		return rolepipeline.ErrConflict
	}
	var guardErr error
	guard := func(current Todo) bool {
		if current.DoneAt != nil || current.Supervision == nil || current.Supervision.Round != t.Supervision.Round ||
			current.Supervision.Supervisor != t.Supervision.Supervisor {
			guardErr = rolepipeline.ErrConflict
			return false
		}
		live, err := rolepipeline.LoadReadOnly(ctx, rolePipelineStoreHost{s}, t.ID)
		if err != nil {
			guardErr = fmt.Errorf("check the final pipeline receipt: %w", err)
			return false
		}
		if !rolepipeline.LiveMatchesPendingReview(live, p) {
			guardErr = rolepipeline.ErrConflict
			return false
		}
		return true
	}
	v, changed, err := s.updateSupervisionGuarded(ctx, t.ID, guard, func(v *Supervision) bool {
		if v.State == todobook.ReviewAccepted || v.State == todobook.ReviewCancelled || taskapp.OwnerDecisionHeld(v.State) ||
			v.Waits != nil && (v.Waits.InteractionID != "" || taskapp.PendingOwnerQuestion(t.ID, s.pendingQuestions())) {
			return false
		}
		if park := v.Parking(); park != nil && park.Evidence != nil && park.Evidence.Kind == "watch" {
			return false
		}
		if v.State == todobook.ReviewPending && v.Waits == nil {
			return false
		}
		v.State, v.Waits, v.ResumedAt = todobook.ReviewPending, nil, nil
		return true
	}, db.TodoSupervisionGuard{Pipeline: &db.TodoRolePipelineWrite{ExpectedRevision: p.Revision}})
	if errors.Is(err, db.ErrTodoRolePipelineConflict) {
		rolePipelineStoreHost{s}.DropCached(t.ID)
		return rolepipeline.ErrConflict
	}
	if err != nil {
		return fmt.Errorf("save the collaboration pipeline review: %w", err)
	}
	if guardErr != nil {
		return guardErr
	}
	if v.State != todobook.ReviewPending || v.Waits != nil {
		return rolepipeline.ErrConflict
	}
	if changed {
		s.todosChanged(ctx)
		s.signal(superviseSignal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: fmt.Sprintf("role-pipeline:%s:%d", t.ID, p.Revision),
			Detail: "Collaboration pipeline: the final stage passed; review the result with task_review.", At: now})
	}
	return nil
}

// recordRoleStageProgress keeps the task card working after an intermediate stage or rework dispatch.
func (s *Service) recordRoleStageProgress(ctx context.Context, t Todo, machine, session, note string, now time.Time) error {
	if err := s.recordTaskRuntimeReport(ctx, t, machine, session, upReportProgress, assistantwire.TaskPhaseWorking, nil, "", nil, now); err != nil {
		return err
	}
	s.noteProgress(ctx, t.ID, TaskProgress{Kind: upReportProgress, Text: clip(oneLine(note), 200), At: now.UTC(),
		Machine: s.canonical(machine), Session: session})
	return nil
}
func (s *Service) bindRoleStageSession(ctx context.Context, todoID string, session assistantwire.RolePipelineStageSession, now time.Time) {
	rolepipeline.BindSessionOperation(ctx, s.rolePipelineManagerHost(), todoID, session, now)
}

// Resolve once, before deciding whether the existing session can take this stage.
func (s *Service) resolveRoleWorker(ctx context.Context, t Todo, d assistantwire.LaunchDraftInput, confirmed *PlanTask) (assistantwire.ResolvedLaunchWire, *models.TierPick, error) {
	ctx = s.withVisitorOrigin(ctx, t.Origin)
	ceiling, source := s.callerCapabilityCeiling(ctx, s.conversationMachine(ctx, t.Origin, ""), t.Origin, true)
	var fit models.StartAgent
	resolved, pick, err := s.models().ResolveTaskPlacement(ctx, models.LaunchResolveReq{OutAgent: &fit, Draft: d, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, EntryPoint: "task_plan", FailClosedReadonly: true, Caller: assistantwire.LaunchCallerInput{Ceiling: ceiling, CeilingSource: source, Outbound: "allowed"}})
	if err != nil {
		return resolved, nil, err
	}
	if d.ReadonlyWork { // its message says so; a role that is only limited to plan is not told, so nothing loosens it
		resolved = resolved.WithReadonlyMode(s.followupReadonlyMode(ctx, t))
	}
	if !d.ReadonlyWork && d.LegacyPermissionMode != "" && (resolved.EffectiveLegacyMode() != d.LegacyPermissionMode || !fit.SupportsPermissionMode(d.LegacyPermissionMode) || resolved.Capability == "readonly") {
		return resolved, nil, permconfirm.ErrExecutionPermissionChanged
	}
	if confirmed != nil {
		m, ok := s.device(ctx, d.Machine)
		if !ok {
			return resolved, nil, permconfirm.ErrExecutionPermissionChanged
		}
		if err := s.checkReplacement(ctx, confirmed, m, resolved, fit, d.Workdir); err != nil {
			return resolved, nil, err
		}
	}
	if pick != nil && pick.QuotaBlocked {
		return resolved, nil, errors.New(pick.QuotaNote)
	}
	if bc := s.todoBoundaryConstraints(t.ID, confirmed); bc.Active() {
		resolved.BoundaryConstraints = bc
		m, ok := s.machineByName(ctx, cmp.Or(string(resolved.Machine), d.Machine))
		if !ok {
			m = Device{ID: cmp.Or(string(resolved.Machine), d.Machine)}
		}
		if err := s.requireNodeBoundary(m, bc); err != nil {
			return resolved, nil, err
		}
	}
	return resolved, pick, nil
}
func (s *Service) startRoleWorker(ctx context.Context, t Todo, resolved assistantwire.ResolvedLaunchWire, pick *models.TierPick, confirmed *PlanTask, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error) {
	params := rolepipeline.WorkerParams(resolved, pick != nil && pick.Tier.Readonly, func() dispatchcap.TaskLauncher { return s.models().StartAgentForResolved(ctx, resolved) }, key)
	params["prompt"], params["tab_name"] = s.withRoleInstruction(ctx, resolved.Runtime, prompt, pick), localTabName(title)
	agentnaming.SetExplicitStartTitle(params, title)
	if bc := proto.MergeBoundaryConstraints(resolved.BoundaryConstraints, s.todoBoundaryConstraints(t.ID, confirmed)); bc.Active() {
		resolved.BoundaryConstraints, params[proto.ParamBoundaryConstraints] = bc, bc
	}
	if pick != nil && pick.Tier.Orchestrator != (proto.OrchestratorConfig{}) {
		params["orchestrator"] = pick.Tier.Orchestrator
	}
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	c, err := s.startResolved(startCtx, resolved, params, launchCustodyMeta{ParentKind: db.CustodyParentConversation, ParentSession: supervisorOf(t), Origin: "role-stage", TodoID: t.ID, confirmed: confirmed})
	if err == nil && c.SessionID == "" && key == "" {
		err = errors.New("no session was started")
	}
	return c, err
}

// releaseRoleStageAgent unlinks the agent a finished stage ran on, leaving its terminal and worktree intact.
func (s *Service) releaseRoleStageAgent(ctx context.Context, todoID string, expected TodoAgent) error {
	machine, session := expected.MachineID, expected.SessionID
	if machine == "" || session == "" {
		return nil
	}
	s.todos.writing.Lock()
	t, _ := s.todoNow(todoID)
	var linked bool
	for _, a := range t.Agents {
		if a.MachineID == machine && a.SessionID == session && a.ReleasedAt == nil && a.DismissedAt == nil {
			linked = rolepipeline.SameLinkTime(a.LinkedAt, expected.LinkedAt) && a.Source == expected.Source
			break
		}
	}
	if !linked {
		s.todos.writing.Unlock()
		return nil
	}
	if st := s.todoDB(); st != nil {
		if err := st.UnlinkTodoAgent(ctx, todoID, machine, session); err != nil {
			s.todos.writing.Unlock()
			return fmt.Errorf("unlink finished stage agent: %w", err)
		}
	}
	now := time.Now().UTC()
	s.todos.mu.Lock()
	if target := s.todos.todos[todoID]; target != nil {
		for i := range target.Agents {
			a := &target.Agents[i]
			if a.MachineID == machine && a.SessionID == session {
				a.ReleasedAt, a.DismissedAt = &now, &now
				break
			}
		}
		target.UpdatedAt = now
	}
	key := [2]string{machine, session}
	if s.todos.activeBySession[key] == todoID {
		delete(s.todos.activeBySession, key)
	}
	s.todos.unlockMutated(todoID)
	s.todos.writing.Unlock()
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	return nil
}

// dispatchParallelVerify starts one read-only session per seat at the locked upstream commit, releasing the writer.
func (s *Service) dispatchParallelVerify(ctx context.Context, todoID string, requested *assistantwire.RolePipeline) {
	if t, ok := s.todoNow(todoID); ok {
		rolepipeline.DispatchParallelVerify(ctx, todoID, requested, &roleLinkHost{personalHost: personalHost{s, t}}, &s.rolePipelines)
	}
}

// Record the active producer before the seats release it, so rework follows this checkout.
func (h personalHost) Producer(ctx context.Context, p *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool) {
	return rolepipeline.ProducerStage(ctx, h.s.rolePipelineManagerHost(), h.t.ID, p)
}
func (h personalHost) StartSeat(ctx context.Context, p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage, ref assistantwire.RolePipelineStageSession, head string) (proto.Session, error) {
	return rolepipeline.StartSeatWorker(ctx, h.s.rolePipelineManagerHost(), h.t.ID, p, stage, ref, head)
}

// h.t is the snapshot taken before starting the seats. A session linked
// again during fan-out belongs to its new assignment.
func (h personalHost) ReleaseProducers(ctx context.Context) error {
	return rolepipeline.ReleaseMatching(h.t.Agents, func(a TodoAgent) bool {
		return a.Source != "role-seat" && a.SessionID != "" && a.Active()
	}, func(a TodoAgent) error { return h.s.releaseRoleStageAgent(ctx, h.t.ID, a) })
}
func (h personalHost) NextStage(ctx context.Context, p *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) {
	if err := h.Advance(ctx, p, decision, now); err != nil {
		h.Logf("task %s: follow up verification seats: %v", h.t.ID, err)
	}
}

// roleStageMessage is the compact handoff an advancing stage receives on an existing or newly started Agent.
func (s *Service) roleStageMessage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stageIndex int) string {
	return rolepipeline.StageMessage(p, stageIndex, string(s.lang(ctx)), t.Title, t.Notes)
}

// dispatchRoleStage sends the current stage's prompt to the to-do's working agent. No agent yet is not an error: the
// document is durable and the app shows the stage waiting. The agent reports back through report_to_supervisor.
func (s *Service) dispatchRoleStage(ctx context.Context, t Todo, p *assistantwire.RolePipeline) error {
	return rolepipeline.DispatchStage(ctx, s.rolePipelineManagerHost(), t.ID, p)
}
func rolePipelineAgent(t Todo) (TodoAgent, bool) {
	for i := len(t.Agents) - 1; i >= 0; i-- {
		a := t.Agents[i]
		if a.Source != "role-seat" && a.SessionID != "" && a.ReleasedAt == nil && a.DismissedAt == nil {
			return a, true
		}
	}
	return TodoAgent{}, false
}

// rolePipelineReport feeds a report_to_supervisor receipt into an active pipeline and reports its outcome.
func (s *Service) rolePipelineReport(ctx context.Context, t Todo, machine, session, kind, head, artifactRef, verdict, summary string, findings, evidence []string, now time.Time) rolepipeline.ReportOutcome {
	return rolepipeline.HandleReport(ctx, personalHost{s, t}, machine, session, kind, head, artifactRef, verdict, summary, findings, evidence, now)
}

func (s *Service) rolePipelineRoutes() {
	rolepipeline.RegisterRoutes(s.rolePipelineRouteHost(), sanitizeOriginDeviceID)
}

// Both actions and detail reads use the list's task neighborhood. The pipeline comes
// from the caller's snapshot, so projection cannot reread or reconcile a different revision.
func (s *Service) readRolePipelineTask(ctx context.Context, id string, doc *assistantwire.RolePipeline, now time.Time) (rolepipeline.TaskFacts, *assistantwire.RolePipelineSummary) {
	cfg, ok := s.settingsLastGood(ctx)
	ids, _ := s.todoDetailNeighborhood(id, false)
	unavailable := rolepipeline.TaskFacts{ReadFailed: true}
	// The list tolerates an unavailable decision ledger by omitting asks. An action cannot.
	if _, readable, _ := s.accept.Read(id); !ok || ids == nil || !readable {
		return unavailable, nil
	}
	legacy := !rolepipeline.TaskRoute(ctx)
	list, err := s.collectTodoReadRows(ctx, false, false, ids, cfg.Zone.Location())
	if err != nil {
		return unavailable, nil
	}
	p := s.projectTodoReads(context.WithValue(ctx, taskFactsOnly{}, true), list, now, s.todoSupersededFor(list, now), cfg, true, legacy)
	if p.err != nil || p.taskListErr != nil {
		return unavailable, nil
	}
	for i, row := range list {
		if row.ID == id {
			view, wait := p.views[i], p.waits[i]
			if !legacy {
				view, wait = p.tasks[i].view, p.tasks[i].wait
			}
			return todolist.ProjectPipelineTask(doc, s.rolePipelineRowFacts(ctx, row, &p.facts[i]), &p.facts[i], view, wait, now)
		}
	}
	return unavailable, nil
}

func (s *Service) rolePipelineRouteHost() rolepipeline.RouteHost {
	h := rolepipeline.NewRouteHost()
	h.HandleTodoAndTaskFn = s.handleTodoAndTask
	h.HandleFn = s.handle
	h.HandleTaskFn = s.handleTask
	h.FullRoleFn = fullRole
	h.EnabledFn = s.rolePipelineOn
	h.LoadFn = s.loadRolePipeline
	h.EnsureTodosLoadedFn = s.ensureTodosLoaded
	h.TodoOpenFn = func(_ context.Context, id string) bool {
		return rolepipeline.TodoResult(s.todoNow, id, func(t Todo) bool { return t.DoneAt == nil && !t.Cancelled() }, false)
	}
	h.CreateDocumentFn = func(ctx context.Context, id string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
		return rolepipeline.RequireTodo(s.todoNow, id, func(t Todo) (*assistantwire.RolePipeline, error) {
			return s.createRolePipelineDocument(ctx, t, in, now)
		})
	}
	h.BeginPersonalFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error) {
		return rolepipeline.RequireTodo(s.todoNow, id, func(t Todo) (*assistantwire.RolePipeline, error) { return s.beginPersonalStage(ctx, t, p, device) })
	}
	h.DispatchFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline) error {
		return rolepipeline.TodoResult(s.todoNow, id, func(t Todo) error { return s.dispatchRoleStage(ctx, t, p) }, nil)
	}
	h.MarkReviewFn = s.rolePipelineManagerHost().MarkReviewState
	h.SaveFn = s.saveRolePipeline
	h.ReleaseSeatsFn = func(ctx context.Context, id string, seats []assistantwire.RolePipelineVerifySeat) error {
		return rolepipeline.ReleaseRetiredSeats(ctx, s.roleLinks(id), seats, func(seat assistantwire.RolePipelineVerifySeat) error {
			return s.releaseRoleStageAgent(ctx, id, TodoAgent{MachineID: string(seat.MachineID), SessionID: string(seat.SessionID), Source: "role-seat", LinkedAt: seat.StartedAt})
		})
	}
	h.ApplyReceiptFn = rolepipeline.GuardedReceiptWriter(s.rolePipelineManagerHost)
	h.CollaborationRolesFn = s.collaborationRoles
	h.PersonalAgentsFn = func(ctx context.Context) []assistantwire.RolePersonalAgent {
		return rolepipeline.PersonalAgents(ctx, s.ext, "")
	}
	h.CurrentMachineFn = func(id string) string {
		t, _ := s.todoNow(id)
		a, _ := rolePipelineAgent(t)
		return a.MachineID
	}
	h.LangFn = func(ctx context.Context) string { return string(s.botLang(ctx)) }
	rolepipeline.BindTaskView(h, s.readRolePipelineTask, s.roleLinks)
	h.RetryStartFn = func(ctx context.Context, id string, failedAt time.Time) (bool, error) {
		_, started, err := s.retryTaskStart(ctx, id, retryWith{by: "user", failedAt: failedAt})
		return rolepipeline.RetryStartResult(started, err, errTaskNotRetryable, errTaskNotInPlan)
	}
	h.RedispatchKeyedFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline, key string, now time.Time) error {
		return rolepipeline.RedispatchStageWithKey(ctx, s.rolePipelineManagerHost(), id, p, key, now)
	}
	h.NudgeReceiptFn = func(ctx context.Context, id string, op assistantwire.RolePipelineRecoveryOp, now time.Time) error {
		return rolepipeline.NudgeReceiptFor(ctx, id, op, string(s.lang(ctx)), now, s.roleLinks(id), s.loadRolePipeline)
	}
	h.SupervisorFn = func(ctx context.Context, id string) (string, string, bool) {
		t, _ := s.todoNow(id)
		sup := supervisorOf(t)
		return sup, t.Title, sup != "" && s.autoSupervisionOn(ctx) && !s.runtimeWithoutSupervisionPolicy(ctx, s.conversationMachine(ctx, sup, ""), sup)
	}
	h.NotifySupervisorFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline, key, note string, now time.Time) error {
		return rolepipeline.NotifySupervisorFor(ctx, id, p, key, note, now, string(s.lang(ctx)), h.SupervisorFn, func(_, k, detail string, at time.Time) error {
			machine := s.conversationMachine(ctx, p.Supervisor, "")
			msg := relayMsg{Tool: superviseTool, From: superviseTool, Text: detail, WakeReason: k, At: at, TriedAt: at, Urgent: true, OnceID: relayMsgIDText(p.Supervisor, relayMsg{Tool: superviseTool}, k)}
			return rolepipeline.SendOnce(func() (bool, error) { return s.relayArrived(machine, p.Supervisor, msg) },
				func() (bool, error) { return s.tryDirectRelayWithHold(ctx, machine, p.Supervisor, &msg) })
		})
	}
	h.SkipReviewFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error {
		t, ok := s.todoNow(id)
		if !ok {
			return rolepipeline.ErrNotFound
		}
		if t.DoneAt != nil || t.Supervision == nil || !rolepipeline.SkipReviewAllowed(p) {
			return nil
		}
		_, _, err := s.updateSupervisionGuarded(ctx, id, func(cur Todo) bool { return cur.DoneAt == nil }, func(v *Supervision) bool {
			if v.State != todobook.ReviewPending {
				return false
			}
			v.State = todobook.ReviewAccepted
			v.PendingSince, v.Waits, v.ResumedAt, v.CardlessToldAt = nil, nil, nil, nil
			return true
		}, db.TodoSupervisionGuard{Pipeline: &db.TodoRolePipelineWrite{ExpectedRevision: p.Revision}})
		s.todosChanged(ctx)
		return err
	}
	return h
}

func (s *Service) rolePipelineManagerHost() rolepipeline.ManagerHost {
	h := rolepipeline.NewManagerHost()
	h.OnFn = func(ctx context.Context) bool { return s.rolePipelineOn(ctx) }
	h.LoadFn = s.loadRolePipeline
	h.LoadReadOnlyFn = func(ctx context.Context, id string) (*assistantwire.RolePipeline, error) {
		return rolepipeline.LoadReadOnly(ctx, rolePipelineStoreHost{s}, id)
	}
	h.SaveFn = s.saveRolePipeline
	h.LogfFn = s.logf
	h.TitleFn = func(id string) string { t, _ := s.todoNow(id); return t.Title }
	h.NotesFn = func(id string) string { t, _ := s.todoNow(id); return t.Notes }
	h.LangFn = func(ctx context.Context) string { return string(s.lang(ctx)) }
	h.AgentFn = func(id string) (machine, session, agent, cwd string, ok bool) {
		t, present := s.todoNow(id)
		a, linked := rolePipelineAgent(t)
		return a.MachineID, a.SessionID, a.Agent, a.Cwd, present && linked
	}
	h.ConfirmedFn = func(ctx context.Context, id string, stage assistantwire.RolePipelineStage) (any, string, string, error) {
		t, ok := s.todoNow(id)
		if stage.ReadOnly || !ok {
			return nil, "", "", nil
		}
		confirmed, err := s.confirmedExecution(ctx, t)
		if err != nil {
			return nil, "", "", err
		}
		if confirmed != nil && dispatchcap.ReadonlyIntent(confirmed.Readonly, confirmed.Permission, confirmed.Capability) {
			confirmed = nil
		}
		if confirmed == nil {
			mode, planCap := s.autonomousPlanStagePermission(ctx, t, string(stage.Role))
			return nil, mode, planCap, nil
		}
		mode, planCap := confirmed.replacementPermission()
		return confirmed, mode, planCap, nil
	}
	h.NonGitFn = func(ctx context.Context, id string, worker any) bool {
		if confirmed, ok := worker.(*PlanTask); ok && confirmed != nil {
			return confirmed.Repo == ""
		}
		t, ok := s.todoNow(id)
		if !ok || t.PlanID == "" {
			return false
		}
		plan, i, err := s.findPlanAssignment(ctx, t, nil)
		return err == nil && plan != nil && plan.Tasks[i].Repo == ""
	}
	h.ResolveLaunchFn = func(ctx context.Context, id string, d assistantwire.LaunchDraftInput, worker any) (assistantwire.ResolvedLaunchWire, any, error) {
		t, ok := s.todoNow(id)
		if !ok {
			return assistantwire.ResolvedLaunchWire{}, nil, fmt.Errorf("task %s is not loaded", id)
		}
		confirmed, _ := worker.(*PlanTask)
		return s.resolveRoleWorker(ctx, t, d, confirmed)
	}
	h.ResolvedLaunchForFn = func(machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
		return s.resolvedLaunchFor(context.Background(), machine, session)
	}
	h.ObservedModeFn = func(machine, session string) string {
		live, _ := s.nodeSession(machine, session)
		return live.PermissionMode
	}
	h.CheckWorkerModeFn = func(machine, session, mode, planCap string) error {
		if live, ok := s.nodeSession(machine, session); ok && !permconfirm.MatchesWorkerMode(mode, planCap, live.PermissionMode, true) {
			return permconfirm.ErrExecutionPermissionChanged
		}
		return nil
	}
	h.ApplyReceiptFn = func(ctx context.Context, id string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
		return rolepipeline.ApplyPipelineReceipt(ctx, h, id, in, expected, now)
	}
	h.NewWorktreeFn = func(ctx context.Context, id string, stageIndex int, machine, cwd string, permit rolepipeline.WorkspacePermit) (string, error) {
		wt, err := rolepipeline.NewAgentWorktree(ctx, s.call, machine, cwd, fmt.Sprintf("role-%s-%d", short(id), stageIndex+1), "", false, permit)
		return wt.Path, err
	}
	h.StartWorkerFn = func(ctx context.Context, id string, resolved assistantwire.ResolvedLaunchWire, pick, worker any, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error) {
		t := rolepipeline.TodoResult(s.todoNow, id, func(t Todo) Todo { return t }, Todo{ID: id, Title: title})
		tierPick, _ := pick.(*models.TierPick)
		confirmed, _ := worker.(*PlanTask)
		return s.startRoleWorker(ctx, t, resolved, tierPick, confirmed, prompt, title, key)
	}
	h.DeliveryFn = func(id string) rolepipeline.DeliveryHost { return s.roleLinks(id) }
	h.DispatchFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline) error {
		return rolepipeline.DispatchStage(ctx, h, id, p)
	}
	h.UnknownFn = sendUnknown
	h.CollaborationRolesFn = s.collaborationRoles
	h.MaxReworkRoundsFn = func(ctx context.Context) int { return maxReworkRoundsOf(s.settings(ctx)) }
	h.ConnectorFn = func() rolepipeline.Connector { return s.ext }
	h.BeginPersonalFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
		return rolepipeline.RequireTodo(s.todoNow, id, func(t Todo) (*assistantwire.RolePipeline, error) { return s.beginPersonalStage(ctx, t, p, "") })
	}
	h.ParallelDispatchFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline) {
		go s.dispatchParallelVerify(context.WithoutCancel(ctx), id, p)
	}
	h.ResumePlanFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline) {
		rolepipeline.WithTodo(s.todoNow, id, func(t Todo) { s.resumeRolePlan(ctx, t, p) })
	}
	h.MarkReviewStateFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error {
		t, err := rolepipeline.RequireTodoLoaded(ctx, id, s.todoNow, s.ensureTodosLoaded, func() bool { return s.todoDB() != nil }, rolepipeline.ErrNotFound)
		if err != nil {
			return err
		}
		return s.markRolePipelineReview(ctx, t, p, now)
	}
	h.RedispatchFn = func(ctx context.Context, id string, _ *assistantwire.RolePipeline, now time.Time) error {
		return rolepipeline.ReconcileRecovery(ctx, s.rolePipelineRouteHost(), id, now)
	}
	return h
}

// planInForce: p was started and is of the conversation that has t now. Only such a plan decides t's permission.
func planInForce(t Todo, p *TaskPlan) bool {
	return p.State == planStarted && rolepipeline.SamePlanOwner(p.Conversation, t.Origin, supervisorOf(t))
}

func matchPlanTask(todoID string, p *TaskPlan) (index int, named, clear bool) {
	return rolepipeline.MatchPlanTaskIndex(todoID, len(p.Tasks), func(i int) (string, string, bool) {
		return p.Tasks[i].TodoID, p.Tasks[i].ReservedTodoID, p.Tasks[i].Skipped
	})
}

// autonomousPlanStagePermission recovers bypassPermissions for a writable role stage from prior bypass custody or
// inherits the global Full access tier for an unrestricted initial writer, failing closed to workspace otherwise.
func (s *Service) autonomousPlanStagePermission(ctx context.Context, t Todo, stageRole ...string) (string, string) {
	p, at, err := s.findPlanAssignment(ctx, t, nil)
	clear := true
	if p == nil && err == nil && t.PlanID != "" {
		if p, err = s.loadPlan(ctx, t.PlanID); err == nil {
			at, _, clear = matchPlanTask(t.ID, p)
		}
	}
	var pt PlanTask
	if p != nil && at >= 0 {
		pt = p.Tasks[at]
	}
	originMachine := s.conversationMachine(ctx, t.Origin, "")
	ceiling, _ := s.callerCapabilityCeiling(ctx, originMachine, t.Origin, true)
	var tiers map[string]assistantwire.ModelTier
	role := ""
	if len(stageRole) > 0 {
		role = stageRole[0]
		if prof, _ := s.models().RoleSnapshot(ctx); prof != nil {
			tiers = prof.Tiers
		}
	}
	return rolepipeline.ResolveAutonomousStagePermission(ctx, s.rolePipelineManagerHost(), t.ID, func(fn func(string, string)) {
		for _, a := range t.Agents {
			fn(a.MachineID, a.SessionID)
		}
	}, err == nil && clear && (p == nil || planInForce(t, p)), pt.Readonly, pt.PermissionDeferred, pt.Permission, pt.Capability,
		s.settings(ctx).Permissions.Tier(), ceiling,
		t.InboxItem != "" || t.Origin == "" || t.Origin == conversationhistory.OriginInbox || s.callerRestrictions(ctx, s.canonical(originMachine), t.Origin) != (callerRestrictions{}), role, tiers)
}

func (s *Service) roleLinks(todoID string) *roleLinkHost {
	t, ok := s.todoNow(todoID)
	if !ok {
		t = Todo{ID: todoID}
	}
	return &roleLinkHost{personalHost: personalHost{s, t}}
}

// hotSwapRole changes the current stage's role in place, keeping its workspace and permission ceiling.
func (s *Service) hotSwapRole(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.HotSwap(ctx, s.rolePipelineRouteHost(), todoID, in, now)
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
func (h personalHost) Advance(ctx context.Context, saved *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) error {
	if decision.WaitReview && h.t.Supervision != nil {
		return h.s.markRolePipelineReview(ctx, h.t, saved, now)
	}
	return rolepipeline.AdvanceStage(ctx, h.s.rolePipelineManagerHost(), h.t.ID, saved, decision, now)
}
func (h personalHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h personalHost) Lang(ctx context.Context) string { return string(h.s.lang(ctx)) }
func (h personalHost) TaskFactsFor(ctx context.Context) rolepipeline.TaskFacts {
	t, _ := h.s.todoNow(h.t.ID)
	return h.s.rolePipelineTaskFacts(ctx, t, time.Now().UTC())
}
func (h personalHost) TargetSessionLink(_ context.Context, m assistantwire.RolePipelineMachineID, s assistantwire.RolePipelineSessionID) (time.Time, bool, bool) {
	t, found := h.s.todoNow(h.t.ID)
	if !found {
		return time.Time{}, false, false
	}
	if cur, ok := h.s.todos.activeTodo([2]string{string(m), string(s)}); !ok || cur.ID != t.ID {
		return time.Time{}, false, true
	}
	at, active := rolepipeline.ActiveLinkTime(t.Agents, func(a TodoAgent) (time.Time, bool) {
		return a.LinkedAt, a.MachineID == string(m) && a.SessionID == string(s) && a.Active()
	})
	return at, active, true
}
func (h personalHost) SaveIfTargetLinked(ctx context.Context, p *assistantwire.RolePipeline, expected int64,
	m assistantwire.RolePipelineMachineID, s assistantwire.RolePipelineSessionID, linkedAt, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.CommitIfTargetLinked(ctx, rolePipelineStoreHost{h.s}, h.s.todos.writing.Lock, h.s.todos.writing.Unlock,
		func() (time.Time, bool, bool) { return h.TargetSessionLink(ctx, m, s) }, p, expected, string(m), string(s), linkedAt, now, h.s.todosChanged)
}

func (h personalHost) StageSessions(ctx context.Context, p *assistantwire.RolePipeline) ([]proto.Session, bool) {
	t, found := h.s.todoNow(h.t.ID)
	if !found {
		return nil, false
	}
	if ss, ok := rolepipeline.StageSessionFor(p, p.Current); ok && ss.SessionID != "" {
		if !slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.MachineID == string(ss.MachineID) && a.SessionID == string(ss.SessionID) && a.ReleasedAt == nil && a.DismissedAt == nil
		}) {
			return nil, true
		}
		list, _, complete, err := h.s.sessionsMutedWithCompleteness(ctx, string(ss.MachineID))
		return list, complete && err == nil
	}
	return h.s.taskAgents(ctx, t), true
}

func (s *Service) beginPersonalStage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error) {
	return rolepipeline.ClaimTurn(ctx, personalHost{s, t}, p, device, assistantwire.RoleTurnID(randomHex(16)), time.Now())
}

func (s *Service) pollPersonalStages(ctx context.Context) {
	rolepipeline.PollPersonalTurns(ctx, s.rolePipelineOn(ctx), s.ext != nil, func(ctx context.Context) ([]string, error) {
		if st, ok := s.store().(interface {
			PersonalRolePipelineIDs(context.Context) ([]string, error)
		}); ok {
			return st.PersonalRolePipelineIDs(ctx)
		}
		return s.rolePipelines.PersonalTurnIDs(), nil
	}, s.ensureTodosLoaded, func(id string) bool { t, ok := s.todoNow(id); return ok && t.DoneAt == nil && !t.Cancelled() },
		func(ctx context.Context, id string) {
			if t, ok := s.todoNow(id); ok {
				rolepipeline.PollTurn(ctx, personalHost{s, t}, time.Now())
			}
		}, s.logf)
}

func (h personalHost) Call(ctx context.Context, machine, method string, params, out any) error {
	return h.s.call(ctx, machine, method, params, out)
}
func (h personalHost) CheckRecovered(ctx context.Context, ss assistantwire.RolePipelineStageSession) error {
	if ss.ReadOnly {
		return nil
	}
	confirmed, err := h.s.confirmedExecution(ctx, h.t)
	if err != nil || confirmed == nil {
		return err
	}
	if !rolepipeline.SameStagePath(ss.Cwd, taskRunDir(*confirmed)) || string(ss.MachineID) != confirmed.Machine {
		return permconfirm.ErrExecutionPermissionChanged
	}
	sess, _ := h.s.nodeSession(string(ss.MachineID), string(ss.SessionID))
	return h.s.checkStartedPermission(ctx, confirmed, string(ss.MachineID), sess, true)
}

// Concurrent starts may add links after the task snapshot. Keep their exact assignment for late cleanup.
type roleLinkHost struct {
	personalHost
	linked sync.Map // [2]string -> TodoAgent
}

func (h *roleLinkHost) Link(ctx context.Context, ss assistantwire.RolePipelineStageSession) error {
	return h.link(ctx, ss, "role-stage", time.Time{}, nil)
}
func (h *roleLinkHost) LinkSeat(ctx context.Context, ss assistantwire.RolePipelineStageSession, current func(*assistantwire.RolePipeline) bool) error {
	return h.link(ctx, ss, "role-seat", ss.At, current)
}
func (h *roleLinkHost) link(ctx context.Context, ss assistantwire.RolePipelineStageSession, source string, started time.Time, current func(*assistantwire.RolePipeline) bool) error {
	a := TodoAgent{MachineID: string(ss.MachineID), SessionID: string(ss.SessionID), Source: source}
	mode := todoAgentLinkMode{linkedAt: &a.LinkedAt, fixedLinkedAt: started}
	if source == "role-seat" {
		mode.still = func() bool {
			active := rolepipeline.SeatLinkCurrent(ctx, rolePipelineStoreHost{h.s}, h.t.ID, current)
			t, _ := h.s.todoNow(h.t.ID)
			for _, cur := range t.Agents {
				if cur.MachineID == a.MachineID && cur.SessionID == a.SessionID && cur.ReleasedAt == nil && cur.DismissedAt == nil {
					return active && cur.Source == source && rolepipeline.SameLinkTime(cur.LinkedAt, started)
				}
			}
			return active
		}
	}
	err := h.s.linkTodoAgentMembership(ctx, h.t.ID, a.MachineID, a.SessionID, h.t.Title, ss.Cwd, ss.Agent, "", source, "", mode)
	if err == nil {
		h.linked.Store([2]string{a.MachineID, a.SessionID}, a)
	}
	return err
}
func (h *roleLinkHost) Release(ctx context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) {
	if err := h.ReleaseDelivery(ctx, machine, session); err != nil {
		h.s.logf("task %s: %v", h.t.ID, err)
	}
}
func (h *roleLinkHost) ReleaseDelivery(ctx context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) error {
	if a, ok := h.linked.Load([2]string{string(machine), string(session)}); ok {
		return h.s.releaseRoleStageAgent(ctx, h.t.ID, a.(TodoAgent))
	}
	return rolepipeline.ReleaseMatching(h.t.Agents, func(a TodoAgent) bool {
		return a.MachineID == string(machine) && a.SessionID == string(session)
	}, func(a TodoAgent) error { return h.s.releaseRoleStageAgent(ctx, h.t.ID, a) })
}
func (h personalHost) ReleaseSeat(ctx context.Context, seat assistantwire.RolePipelineVerifySeat) error {
	return h.s.releaseRoleStageAgent(ctx, h.t.ID, TodoAgent{MachineID: string(seat.MachineID), SessionID: string(seat.SessionID), Source: "role-seat", LinkedAt: seat.StartedAt})
}

func (s *Service) pollRoleDeliveries(ctx context.Context) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	now := time.Now().UTC()
	rolepipeline.PollPendingTodo(ctx, &s.rolePipelines, s.rolePipelines.Outstanding(), now, s.todoNow,
		func(t Todo) rolepipeline.TaskFacts { return s.rolePipelineTaskFacts(ctx, t, now) },
		func(ctx context.Context, id string, t Todo, p *assistantwire.RolePipeline, now time.Time) error {
			if rolepipeline.PendingParallelStarts(p) {
				go s.dispatchParallelVerify(context.WithoutCancel(ctx), id, p)
			}
			return rolepipeline.ReconcileDelivery(ctx, &roleLinkHost{personalHost: personalHost{s, t}}, p, now, s.rolePipelineManagerHost())
		},
		func(ctx context.Context, id string, now time.Time) error {
			if t, ok := s.todoNow(id); ok {
				if verdict, closed := rolepipeline.ClosedTodoVerdict(t.DoneAt != nil, t.Cancelled()); closed {
					s.syncRolePipelineLifecycle(ctx, t, verdict, now)
				}
			}
			err := rolepipeline.ReconcileRecovery(ctx, s.rolePipelineRouteHost(), id, now)
			t, _ := s.todoNow(id)
			if p := s.rolePipelines.Cached(id); p != nil && p.ReopenPending && t.DoneAt == nil && t.ReopenedAt != nil && t.ReopenedAt.After(p.ClosedAt) {
				s.syncRolePipelineLifecycle(ctx, t, rolepipeline.TaskReviewReopened, now)
			}
			return err
		}, s.logf)
}

func (s *Service) rolePipelineTaskFacts(ctx context.Context, t Todo, now time.Time) rolepipeline.TaskFacts {
	facts, _ := s.readRolePipelineTask(ctx, t.ID, nil, now)
	return facts
}

func (s *Service) rolePipelineRowFacts(ctx context.Context, row listedTodo, facts *projection.Facts) rolepipeline.TaskFacts {
	t := row.Todo
	state := assistantwire.ReconcileReviewState(t.Supervision.StateOf(t))
	task := todolist.PipelineFacts(facts, state, row.decisionHidden(), rolepipeline.TaskFacts{Cancelled: t.Cancelled(), TakenOver: externalRunActive(t.ExternalRun), Closed: t.ClosedForGood(), OwnerHeld: todobook.OwnerHeld(t.Supervision), Lang: string(s.botLang(ctx)), SupervisorSession: supervisorOf(t)})
	return task
}
