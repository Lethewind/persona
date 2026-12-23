package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The multi-role stage pipeline (docs/assistant/collaboration-roles.md, Labs: collaboration_roles): one ordered Postgres document per to-do; receipts satisfy the stage contract and never infer completion from silence.

const rolePipelineBodyMost = 64 << 10

type rolePipelineBook struct {
	mu       sync.Mutex
	byTodo   map[string]*assistantwire.RolePipeline
	starting map[parallelStart]bool
}

type parallelStart struct {
	todoID       string
	createdAt    time.Time
	stage, round int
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
	loaded := map[string]*assistantwire.RolePipeline{}
	var missing []string
	s.rolePipelines.mu.Lock()
	for _, id := range ids {
		if p := s.rolePipelines.byTodo[id]; p != nil {
			loaded[id] = p
		} else {
			missing = append(missing, id)
		}
	}
	s.rolePipelines.mu.Unlock()
	for id, p := range s.loadMissingRolePipelines(ctx, missing) {
		loaded[id] = p
	}
	s.projectRolePipelines(ctx, list, loaded)
}

// projectRolePipelines builds the server's single authoritative pipeline summary for each row: stored document,
// task phase/wait state and the bound stage session's live state fused into effective_state.
func (s *Service) projectRolePipelines(ctx context.Context, list []listedTodo, loaded map[string]*assistantwire.RolePipeline) {
	if len(loaded) == 0 {
		return
	}
	now, lists := time.Now().UTC(), machineSessions{}
	for i := range list {
		p := loaded[list[i].ID]
		if p == nil {
			continue
		}
		t, supState, ask := list[i].Todo, list[i].Todo.Supervision.state(list[i].Todo), (*assistantwire.TodoDecisionAsk)(nil)
		if list[i].Ask != nil {
			ask = &list[i].Ask.TodoDecisionAsk
		}
		var agents []proto.Session
		if rolepipeline.ObservesLive(p) || p.State == assistantwire.RolePipelineNeedsUser {
			agents = s.taskAgentsIn(ctx, t, lists)
		}
		list[i].RolePipeline = rolepipeline.SummaryWithFacts(p, agents, now, rolepipeline.TaskFacts{
			Done: t.DoneAt != nil, Cancelled: t.Cancelled(), StartFailed: t.StartError != "",
			Waiting: t.WaitingKind != "" && t.WaitingKind != db.WaitingKindOwnerDecision && t.WaitingKind != db.WaitingKindOwnerAction ||
				t.WaitState != nil && t.WaitState.WaitingOn != assistantwire.WaitUser || supState == reviewParked,
			TakenOver:    externalRunActive(t.ExternalRun),
			DecisionOpen: rolepipeline.OpenDecision(t.DoneAt != nil, list[i].decisionHidden(), supState == reviewNeedsUser, supState == reviewUserCheck, ask),
			Reworking:    supState == reviewRework,
		})
	}
}

// loadMissingRolePipelines reads and caches the persisted rows for ids, at most one batch query.
func (s *Service) loadMissingRolePipelines(ctx context.Context, ids []string) map[string]*assistantwire.RolePipeline {
	return rolepipeline.LoadMissing(ctx, rolePipelineStoreHost{s}, ids)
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
	s.todos.mu.RLock()
	ids := make([]string, 0, len(s.todos.todos))
	for id := range s.todos.todos {
		ids = append(ids, id)
	}
	s.todos.mu.RUnlock()
	s.loadMissingRolePipelines(ctx, ids)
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
	h.s.rolePipelines.mu.Lock()
	defer h.s.rolePipelines.mu.Unlock()
	if p := h.s.rolePipelines.byTodo[todoID]; p != nil {
		return rolepipeline.Clone(p)
	}
	return nil
}
func (h rolePipelineStoreHost) SetCached(todoID string, p *assistantwire.RolePipeline) {
	h.s.rolePipelines.mu.Lock()
	if h.s.rolePipelines.byTodo == nil {
		h.s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	cur := h.s.rolePipelines.byTodo[todoID]
	if cur == nil || p.CreatedAt.After(cur.CreatedAt) || p.CreatedAt.Equal(cur.CreatedAt) && p.Revision > cur.Revision {
		h.s.rolePipelines.byTodo[todoID] = rolepipeline.Clone(p)
	}
	h.s.rolePipelines.mu.Unlock()
}
func (h rolePipelineStoreHost) DropCached(todoID string) {
	h.s.rolePipelines.mu.Lock()
	delete(h.s.rolePipelines.byTodo, todoID)
	h.s.rolePipelines.mu.Unlock()
}
func (h rolePipelineStoreHost) SaveCached(ctx context.Context, p *assistantwire.RolePipeline, expected int64) (*assistantwire.RolePipeline, error) {
	h.s.rolePipelines.mu.Lock()
	if h.s.rolePipelines.byTodo == nil {
		h.s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	cur := h.s.rolePipelines.byTodo[string(p.TodoID)]
	saved, err := rolepipeline.CleanupCached(cur, p, expected)
	if err == nil {
		h.s.rolePipelines.byTodo[string(p.TodoID)] = rolepipeline.Clone(p)
	}
	h.s.rolePipelines.mu.Unlock()
	return saved, err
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
	return rolepipeline.CreateDocument(ctx, rolePipelineManagerHost{s}, todo.ID, todo.Title, in, now)
}

// createRolePipelineDocument writes the durable pipeline without sending its first prompt.
func (s *Service) createRolePipelineDocument(ctx context.Context, todo Todo, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.CreateDocumentOnly(ctx, rolePipelineManagerHost{s}, todo.ID, todo.Title, in, now)
}

func (s *Service) applyRolePipelineReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return rolepipeline.ApplyPipelineReceipt(ctx, rolePipelineManagerHost{s}, todoID, in, expected, now)
}

// rolePipelineBlocksReview is true while a running pipeline has not passed its final contract.
func (s *Service) rolePipelineBlocksReview(ctx context.Context, t Todo) (bool, string) {
	return rolepipeline.BlocksReviewOperation(ctx, rolePipelineManagerHost{s}, t.ID)
}

type rolePipelineReportOutcome = rolepipeline.ReportOutcome

type rolePipelineReviewCommit = rolepipeline.ReviewCommit

// planRolePipelineReview computes the pure pipeline transition for a review and, when it dispatches a rework, the
// handoff intent committed with that same document revision.
func (s *Service) planRolePipelineReview(ctx context.Context, t Todo, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time, withDispatch bool) (*rolePipelineReviewCommit, error) {
	return rolepipeline.PlanReviewOperation(ctx, rolePipelineManagerHost{s}, t.ID, verdict, note, checks, requestKey, now, withDispatch)
}

// preflightRolePipelineRework validates a supervisor rework against an existing pipeline before any review ledger or
// feed write. It is strictly read-only: no cache write, seat settlement or timer is started.
func (s *Service) preflightRolePipelineRework(ctx context.Context, t Todo, note string, checks []assistantwire.ReviewCheck, now time.Time) error {
	return rolepipeline.CheckPreflightRework(ctx, rolePipelineManagerHost{s}, t.ID, note, checks, now)
}

// preflightUserCheckFeedbackPipeline validates owner feedback on a user_check task before any write.
func (s *Service) preflightUserCheckFeedbackPipeline(ctx context.Context, t Todo, note string, now time.Time) (bool, error) {
	return s.preflightUserCheckFeedbackPipelineRequest(ctx, t, note, "", now)
}

func (s *Service) preflightUserCheckFeedbackPipelineRequest(ctx context.Context, t Todo, note, requestKey string, now time.Time) (bool, error) {
	return rolepipeline.PreflightUserCheckFeedbackRequest(ctx, rolePipelineManagerHost{s}, t.ID, note, requestKey, now)
}

// syncRolePipelineTaskReview makes task_review (and task lifecycle closure) authoritative over the pipeline.
func (s *Service) syncRolePipelineTaskReview(ctx context.Context, t Todo, verdict, note string, now time.Time) rolepipeline.TaskReviewSync {
	res, err := s.syncRolePipelineTaskReviewChecks(ctx, t, verdict, note, nil, now)
	if err != nil {
		s.logf("task %s: task_review pipeline sync: %v", t.ID, err)
	}
	return res
}

// syncRolePipelineTaskReviewChecks applies task_review to the pipeline with evidence.
func (s *Service) syncRolePipelineTaskReviewChecks(ctx context.Context, t Todo, verdict, note string, checks []assistantwire.ReviewCheck, now time.Time) (rolepipeline.TaskReviewSync, error) {
	return s.syncRolePipelineTaskReviewRequest(ctx, t, verdict, note, checks, "", now)
}

// syncRolePipelineTaskReviewRequest applies task_review to the pipeline with evidence and an optional operation key.
func (s *Service) syncRolePipelineTaskReviewRequest(ctx context.Context, t Todo, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time) (rolepipeline.TaskReviewSync, error) {
	return rolepipeline.SyncTaskReviewRequest(ctx, rolePipelineManagerHost{s}, t.ID, verdict, note, checks, requestKey, now)
}

// finishRolePipelineReviewCommit releases superseded seats, updates the cache after a transactional commit and runs
// the prepared handoff or send. A routing failure is returned so callers never report an unrouted rework as success.
func (s *Service) finishRolePipelineReviewCommit(ctx context.Context, t Todo, commit *rolePipelineReviewCommit, saved *assistantwire.RolePipeline) error {
	return rolepipeline.FinishReviewCommit(ctx, rolePipelineManagerHost{s}, t.ID, commit, saved)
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
		if live == nil || !live.CreatedAt.Equal(p.CreatedAt) || live.Revision != p.Revision || live.ReworkRounds != p.ReworkRounds ||
			live.State != assistantwire.RolePipelinePendingReview || !rolepipeline.FinalPassed(live) {
			guardErr = rolepipeline.ErrConflict
			return false
		}
		return true
	}
	v, changed, err := s.updateSupervisionGuarded(ctx, t.ID, guard, func(v *Supervision) bool {
		if v.State == reviewAccepted || v.State == reviewCancelled || taskapp.OwnerDecisionHeld(v.State) ||
			v.Waits != nil && (v.Waits.InteractionID != "" || taskapp.PendingOwnerQuestion(t.ID, s.pendingQuestions())) {
			return false
		}
		if park := v.parking(); park != nil && park.Evidence != nil && park.Evidence.Kind == "watch" {
			return false
		}
		if v.State == reviewPending && v.Waits == nil {
			return false
		}
		v.State, v.Waits, v.ResumedAt = reviewPending, nil, nil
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
	if v.State != reviewPending || v.Waits != nil {
		return rolepipeline.ErrConflict
	}
	if changed {
		s.todosChanged(ctx)
		s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: fmt.Sprintf("role-pipeline:%s:%d", t.ID, p.Revision),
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
		machine: s.canonical(machine), session: session})
	return nil
}

func (s *Service) bindRoleStageSession(ctx context.Context, todoID string, session assistantwire.RolePipelineStageSession, now time.Time) {
	rolepipeline.BindSessionOperation(ctx, rolePipelineManagerHost{s}, todoID, session, now)
}

// Resolve once, before deciding whether the existing session can take this stage.
func (s *Service) resolveRoleWorker(ctx context.Context, t Todo, d assistantwire.LaunchDraftInput, confirmed *PlanTask) (assistantwire.ResolvedLaunchWire, *models.TierPick, error) {
	ceiling, source := s.callerCapabilityCeiling(ctx, s.conversationMachine(ctx, t.Origin, ""), t.Origin, true)
	var fit models.StartAgent
	resolved, pick, err := s.models().ResolveTaskPlacement(ctx, models.LaunchResolveReq{OutAgent: &fit, Draft: d, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, FailClosedReadonly: true, Caller: assistantwire.LaunchCallerInput{Ceiling: ceiling, CeilingSource: source, Outbound: "allowed"}})
	if err != nil {
		return resolved, nil, err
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
	return resolved, pick, nil
}

func (s *Service) startRoleWorker(ctx context.Context, t Todo, resolved assistantwire.ResolvedLaunchWire, pick *models.TierPick, confirmed *PlanTask, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error) {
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
			linked = a.LinkedAt.Equal(expected.LinkedAt) && a.Source == expected.Source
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
	s.todos.unlockMutated()
	s.todos.writing.Unlock()
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	return nil
}

// dispatchParallelVerify starts one read-only session per seat at the locked upstream commit, releasing the writer.
func (s *Service) dispatchParallelVerify(ctx context.Context, todoID string, stageIndex int) {
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil {
		s.logf("task %s: load verification stage: %v", todoID, err)
		return
	}
	if !rolepipeline.ParallelStageActive(p, stageIndex) {
		return
	}
	key := parallelStart{todoID, p.CreatedAt.UTC(), stageIndex, p.ReworkRounds}
	s.rolePipelines.mu.Lock()
	if s.rolePipelines.starting == nil {
		s.rolePipelines.starting = map[parallelStart]bool{}
	}
	if s.rolePipelines.starting[key] {
		s.rolePipelines.mu.Unlock()
		return
	}
	s.rolePipelines.starting[key] = true
	s.rolePipelines.mu.Unlock()
	defer func() {
		s.rolePipelines.mu.Lock()
		delete(s.rolePipelines.starting, key)
		s.rolePipelines.mu.Unlock()
	}()
	if t, ok := s.todoNow(todoID); ok {
		rolepipeline.DispatchParallel(ctx, &roleLinkHost{personalHost: personalHost{s, t}}, p)
	}
}

// Record the active producer before the seats release it, so rework follows this checkout.
func (h personalHost) Producer(ctx context.Context, p *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool) {
	return rolepipeline.ProducerStage(ctx, rolePipelineManagerHost{h.s}, h.t.ID, p)
}

func (h personalHost) StartSeat(ctx context.Context, p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage, ref assistantwire.RolePipelineStageSession, head string) (proto.Session, error) {
	return rolepipeline.StartSeatWorker(ctx, rolePipelineManagerHost{h.s}, h.t.ID, p, stage, ref, head)
}

// h.t is the snapshot taken before starting the seats. A session linked
// again during fan-out belongs to its new assignment.
func (h personalHost) ReleaseProducers(ctx context.Context) error {
	var errs []error
	for _, a := range h.t.Agents {
		if a.Source == "role-seat" || a.SessionID == "" || a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		if err := h.s.releaseRoleStageAgent(ctx, h.t.ID, a); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
	return rolepipeline.DispatchStage(ctx, rolePipelineManagerHost{s}, t.ID, p)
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
func (s *Service) rolePipelineReport(ctx context.Context, t Todo, machine, session, kind, head, artifactRef, verdict, summary string, findings, evidence []string, now time.Time) rolePipelineReportOutcome {
	return rolepipeline.HandleReport(ctx, personalHost{s, t}, machine, session, kind, head, artifactRef, verdict, summary, findings, evidence, now)
}

func (s *Service) rolePipelineRoutes() {
	rolepipeline.RegisterRoutes(rolePipelineRouteHost{s}, sanitizeOriginDeviceID)
}

// rolePipelineRouteHost bridges the pipeline route component to the manager's service state.
type rolePipelineRouteHost struct{ s *Service }

func (h rolePipelineRouteHost) HandleTodoAndTask(todoRoute, taskRoute string, fn http.HandlerFunc) {
	h.s.handleTodoAndTask(todoRoute, taskRoute, fn)
}
func (h rolePipelineRouteHost) Handle(pattern string, fn http.HandlerFunc) { h.s.handle(pattern, fn) }
func (h rolePipelineRouteHost) FullRole(r *http.Request) bool              { return fullRole(r) }
func (h rolePipelineRouteHost) Enabled(ctx context.Context) bool           { return h.s.rolePipelineOn(ctx) }
func (h rolePipelineRouteHost) Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	return h.s.loadRolePipeline(ctx, todoID)
}
func (h rolePipelineRouteHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.s.ensureTodosLoaded(ctx)
}
func (h rolePipelineRouteHost) TodoOpen(_ context.Context, todoID string) bool {
	t, ok := h.s.todoNow(todoID)
	return ok && t.DoneAt == nil && !t.Cancelled()
}
func (h rolePipelineRouteHost) CreateDocument(ctx context.Context, todoID string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	t, ok := h.s.todoNow(todoID)
	if !ok {
		return nil, rolepipeline.ErrNotFound
	}
	return h.s.createRolePipelineDocument(ctx, t, in, now)
}
func (h rolePipelineRouteHost) BeginPersonal(ctx context.Context, todoID string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error) {
	t, ok := h.s.todoNow(todoID)
	if !ok {
		return nil, rolepipeline.ErrNotFound
	}
	return h.s.beginPersonalStage(ctx, t, p, device)
}
func (h rolePipelineRouteHost) Dispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error {
	if t, ok := h.s.todoNow(todoID); ok {
		return h.s.dispatchRoleStage(ctx, t, p)
	}
	return nil
}
func (h rolePipelineRouteHost) MarkReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	return rolePipelineManagerHost{h.s}.MarkReviewState(ctx, todoID, p, now)
}
func (h rolePipelineRouteHost) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.s.saveRolePipeline(ctx, p, expected, now)
}
func (h rolePipelineRouteHost) ReleaseSeats(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat) {
	rolepipeline.ReleaseSeats(ctx, h.s.roleLinks(todoID), seats)
}
func (h rolePipelineRouteHost) ApplyReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return h.s.applyRolePipelineReceipt(ctx, todoID, in, expected, now)
}
func (h rolePipelineRouteHost) HotSwap(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.s.hotSwapRole(ctx, todoID, in, now)
}
func (h rolePipelineRouteHost) CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole {
	return h.s.collaborationRoles(ctx)
}
func (h rolePipelineRouteHost) PersonalAgents(ctx context.Context) []assistantwire.RolePersonalAgent {
	return rolepipeline.PersonalAgents(ctx, h.s.ext, "")
}
func (h rolePipelineRouteHost) CurrentMachine(todoID string) string {
	if t, ok := h.s.todoNow(todoID); ok {
		if agent, working := rolePipelineAgent(t); working {
			return agent.MachineID
		}
	}
	return ""
}

type rolePipelineManagerHost struct{ s *Service }

func (h rolePipelineManagerHost) On(ctx context.Context) bool { return h.s.rolePipelineOn(ctx) }
func (h rolePipelineManagerHost) Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	return h.s.loadRolePipeline(ctx, todoID)
}
func (h rolePipelineManagerHost) LoadReadOnly(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	return rolepipeline.LoadReadOnly(ctx, rolePipelineStoreHost{h.s}, todoID)
}
func (h rolePipelineManagerHost) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.s.saveRolePipeline(ctx, p, expected, now)
}
func (h rolePipelineManagerHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h rolePipelineManagerHost) Title(todoID string) string {
	t, _ := h.s.todoNow(todoID)
	return t.Title
}
func (h rolePipelineManagerHost) Notes(todoID string) string {
	t, _ := h.s.todoNow(todoID)
	return t.Notes
}
func (h rolePipelineManagerHost) Lang(ctx context.Context) string { return string(h.s.lang(ctx)) }
func (h rolePipelineManagerHost) Agent(todoID string) (machine, session, agent, cwd string, ok bool) {
	t, present := h.s.todoNow(todoID)
	if !present {
		return "", "", "", "", false
	}
	a, linked := rolePipelineAgent(t)
	if !linked {
		return "", "", "", "", false
	}
	return a.MachineID, a.SessionID, a.Agent, a.Cwd, true
}
func (h rolePipelineManagerHost) Confirmed(ctx context.Context, todoID string, stage assistantwire.RolePipelineStage) (any, string, string, error) {
	if stage.ReadOnly {
		return nil, "", "", nil
	}
	t, ok := h.s.todoNow(todoID)
	if !ok {
		return nil, "", "", nil
	}
	confirmed, err := h.s.confirmedExecution(ctx, t)
	if err != nil {
		return nil, "", "", err
	}
	// A read-only investigation never grants the implementation stage write access.
	if confirmed != nil && dispatchcap.ReadonlyIntent(confirmed.Readonly, confirmed.Permission, confirmed.Capability) {
		confirmed = nil
	}
	mode, planCap := confirmed.replacementPermission()
	if confirmed == nil {
		return nil, mode, planCap, nil
	}
	return confirmed, mode, planCap, nil
}
func (h rolePipelineManagerHost) NonGit(ctx context.Context, todoID string, worker any) bool {
	if confirmed, ok := worker.(*PlanTask); ok && confirmed != nil {
		return confirmed.Repo == ""
	}
	t, ok := h.s.todoNow(todoID)
	if !ok || t.PlanID == "" {
		return false
	}
	plan, i, err := h.s.findPlanAssignment(ctx, t, nil)
	if err != nil || plan == nil || i < 0 {
		return false
	}
	return plan.Tasks[i].Repo == ""
}
func (h rolePipelineManagerHost) ResolveLaunch(ctx context.Context, todoID string, d assistantwire.LaunchDraftInput, worker any) (assistantwire.ResolvedLaunchWire, any, error) {
	t, ok := h.s.todoNow(todoID)
	if !ok {
		return assistantwire.ResolvedLaunchWire{}, nil, fmt.Errorf("task %s is not loaded", todoID)
	}
	confirmed, _ := worker.(*PlanTask)
	resolved, pick, err := h.s.resolveRoleWorker(ctx, t, d, confirmed)
	if err != nil {
		return resolved, nil, err
	}
	return resolved, pick, nil
}
func (h rolePipelineManagerHost) ResolvedLaunchFor(machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
	return h.s.resolvedLaunchFor(context.Background(), machine, session)
}
func (h rolePipelineManagerHost) ObservedMode(machine, session string) string {
	live, _ := h.s.nodeSession(machine, session)
	return live.PermissionMode
}
func (h rolePipelineManagerHost) CheckWorkerMode(machine, session, mode, planCap string) error {
	if live, ok := h.s.nodeSession(machine, session); ok && !permconfirm.MatchesWorkerMode(mode, planCap, live.PermissionMode, true) {
		return permconfirm.ErrExecutionPermissionChanged
	}
	return nil
}
func (h rolePipelineManagerHost) ApplyReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return rolepipeline.ApplyPipelineReceipt(ctx, h, todoID, in, expected, now)
}
func (h rolePipelineManagerHost) NewWorktree(ctx context.Context, todoID string, stageIndex int, machine, cwd string) (string, error) {
	wt, err := h.s.newWorktree(ctx, machine, cwd, fmt.Sprintf("role-%s-%d", short(todoID), stageIndex+1))
	return wt.Path, err
}
func (h rolePipelineManagerHost) StartWorker(ctx context.Context, todoID string, resolved assistantwire.ResolvedLaunchWire, pick, worker any, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error) {
	t, ok := h.s.todoNow(todoID)
	if !ok {
		t = Todo{ID: todoID, Title: title}
	}
	tierPick, _ := pick.(*models.TierPick)
	confirmed, _ := worker.(*PlanTask)
	return h.s.startRoleWorker(ctx, t, resolved, tierPick, confirmed, prompt, title, key)
}
func (h rolePipelineManagerHost) Delivery(todoID string) rolepipeline.DeliveryHost {
	return h.s.roleLinks(todoID)
}
func (s *Service) roleLinks(todoID string) *roleLinkHost {
	t, ok := s.todoNow(todoID)
	if !ok {
		t = Todo{ID: todoID}
	}
	return &roleLinkHost{personalHost: personalHost{s, t}}
}
func (h rolePipelineManagerHost) Dispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error {
	return rolepipeline.DispatchStage(ctx, h, todoID, p)
}
func (h rolePipelineManagerHost) Unknown(err error) bool { return sendUnknown(err) }
func (h rolePipelineManagerHost) CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole {
	return h.s.collaborationRoles(ctx)
}
func (h rolePipelineManagerHost) MaxReworkRounds(ctx context.Context) int {
	return maxReworkRoundsOf(h.s.settings(ctx))
}
func (h rolePipelineManagerHost) Connector() rolepipeline.Connector { return h.s.ext }
func (h rolePipelineManagerHost) BeginPersonal(ctx context.Context, todoID string, p *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
	t, ok := h.s.todoNow(todoID)
	if !ok {
		return nil, fmt.Errorf("task %s is not loaded", todoID)
	}
	return h.s.beginPersonalStage(ctx, t, p, "")
}
func (h rolePipelineManagerHost) ParallelDispatch(ctx context.Context, todoID string, stageIndex int) {
	go h.s.dispatchParallelVerify(context.WithoutCancel(ctx), todoID, stageIndex)
}
func (h rolePipelineManagerHost) ResumePlan(ctx context.Context, todoID string, p *assistantwire.RolePipeline) {
	if t, ok := h.s.todoNow(todoID); ok {
		h.s.resumeRolePlan(ctx, t, p)
	}
}
func (h rolePipelineManagerHost) MarkReviewState(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	t, ok := h.s.todoNow(todoID)
	if !ok {
		return rolepipeline.ErrNotFound
	}
	return h.s.markRolePipelineReview(ctx, t, p, now)
}

// hotSwapRole changes the current stage's role in place, keeping its workspace and permission ceiling.
func (s *Service) hotSwapRole(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.HotSwap(ctx, rolePipelineRouteHost{s}, todoID, in, now)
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
	return rolepipeline.AdvanceStage(ctx, rolePipelineManagerHost{h.s}, h.t.ID, saved, decision, now)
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
func (h personalHost) CheckRecovered(ctx context.Context, ss assistantwire.RolePipelineStageSession) error {
	if ss.ReadOnly {
		return nil
	}
	confirmed, err := h.s.confirmedExecution(ctx, h.t)
	if err != nil || confirmed == nil {
		return err
	}
	if ss.Cwd != taskRunDir(*confirmed) || string(ss.MachineID) != confirmed.Machine {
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
	return h.link(ctx, ss, "role-stage")
}
func (h *roleLinkHost) LinkSeat(ctx context.Context, ss assistantwire.RolePipelineStageSession) error {
	return h.link(managerhost.WithAgentStartTime(ctx, ss.At), ss, "role-seat")
}
func (h *roleLinkHost) link(ctx context.Context, ss assistantwire.RolePipelineStageSession, source string) error {
	a := TodoAgent{MachineID: string(ss.MachineID), SessionID: string(ss.SessionID), Source: source}
	err := h.s.linkTodoAgentMembership(ctx, h.t.ID, a.MachineID, a.SessionID, h.t.Title, ss.Cwd, ss.Agent, "", source, "", todoAgentLinkMode{linkedAt: &a.LinkedAt})
	if err == nil {
		h.linked.Store([2]string{a.MachineID, a.SessionID}, a)
	}
	return err
}
func (h *roleLinkHost) Release(ctx context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) {
	if a, ok := h.linked.Load([2]string{string(machine), string(session)}); ok {
		h.release(ctx, a.(TodoAgent))
		return
	}
	h.releaseSnapshot(ctx, machine, session)
}
func (h personalHost) releaseSnapshot(ctx context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) bool {
	for _, a := range h.t.Agents {
		if a.MachineID == string(machine) && a.SessionID == string(session) {
			h.release(ctx, a)
			return true
		}
	}
	return false
}
func (h personalHost) ReleaseSeat(ctx context.Context, seat assistantwire.RolePipelineVerifySeat) {
	// A sibling can finish linking after this report took its task snapshot.
	if !h.releaseSnapshot(ctx, seat.MachineID, seat.SessionID) && !seat.StartedAt.IsZero() {
		h.release(ctx, TodoAgent{MachineID: string(seat.MachineID), SessionID: string(seat.SessionID), Source: "role-seat", LinkedAt: seat.StartedAt})
	}
}
func (h personalHost) release(ctx context.Context, a TodoAgent) {
	if err := h.s.releaseRoleStageAgent(ctx, h.t.ID, a); err != nil {
		h.s.logf("task %s: %v", h.t.ID, err)
	}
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
			if err := rolepipeline.ReconcileDelivery(ctx, &roleLinkHost{personalHost: personalHost{s, t}}, p, time.Now()); err != nil {
				s.logf("task %s: check handoff: %v", id, err)
			}
		}
	}
}
