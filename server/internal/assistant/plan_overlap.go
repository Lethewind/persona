package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/planproposal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	ownerOverlapOverrideReason = "Owner confirmed separate start"
	planOverlapCacheTTL        = 2 * time.Minute
	planOverlapRefreshDebounce = 150 * time.Millisecond
	// Leaves room for multiple launcher-backed dispatch similarity checks (50 s each) in one background refresh.
	planOverlapRefreshTimeout = 2 * time.Minute
	justLinkedAgentGrace      = 15 * time.Second
)

type planOverlapCache struct {
	version  uint64
	overlaps []assistantwire.PlanTaskOverlap
	at       time.Time
}

type planStartOptions struct {
	support             bool // reviewPlanPermissions: only whether each task starts, preparing and reserving nothing (refuseUnstartableCard)
	skipIndices         []int
	allowOverlapIndices []int
	shareDelegation     *devicewire.ShareDelegationRequest
	permissions         []assistantwire.TaskPermissionPreview
	startReadyOnly      bool
	pipelineReadonly    map[int]bool
	excluded            map[int]bool // already admitted or waiting for a compatible permission
}

type planOverlapConflict struct {
	taskIndex    int
	certainty    assistantwire.PlanOverlapCertainty
	todo         wireids.TodoID
	extraTodos   []wireids.TodoID
	todoTitle    string
	todoURL      string
	todoState    assistantwire.PlanOverlapTodoState
	hardIdentity bool
	err          error
}

type planOverlapConflictsError struct {
	plan      *TaskPlan
	conflicts []planOverlapConflict
}

func (e *planOverlapConflictsError) Error() string {
	if len(e.conflicts) == 0 {
		return "plan overlaps existing work"
	}
	if e.conflicts[0].err != nil {
		return e.conflicts[0].err.Error()
	}
	return "plan overlaps existing work"
}

func (e *planOverlapConflictsError) Unwrap() error {
	if len(e.conflicts) > 0 {
		return e.conflicts[0].err
	}
	return nil
}

type planOverlapMatch struct {
	overlap      assistantwire.PlanTaskOverlap
	extraTodos   []wireids.TodoID
	hardIdentity bool
	todo         Todo
}

func (s *Service) bumpTodoOverlapVersion() uint64 {
	s.tasks.mu.Lock()
	s.tasks.todoVersion++
	v := s.tasks.todoVersion
	s.tasks.mu.Unlock()
	return v
}

func (s *Service) currentTodoOverlapVersion() uint64 {
	s.tasks.mu.Lock()
	v := s.tasks.todoVersion
	s.tasks.mu.Unlock()
	return v
}

func (s *Service) setPlanOverlapCache(planID string, version uint64, overlaps []assistantwire.PlanTaskOverlap) bool {
	if planID == "" {
		return false
	}
	cloned := slices.Clone(overlaps)
	slices.SortFunc(cloned, func(a, b assistantwire.PlanTaskOverlap) int {
		return a.TaskIndex - b.TaskIndex
	})
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	prev, had := s.tasks.overlapCache[planID]
	changed := !had || !slices.Equal(prev.overlaps, cloned)
	if len(cloned) == 0 {
		delete(s.tasks.overlapCache, planID)
		return had && len(prev.overlaps) > 0
	}
	s.tasks.overlapCache[planID] = planOverlapCache{
		version:  version,
		overlaps: cloned,
		at:       time.Now(),
	}
	return changed
}

func (s *Service) clearPlanOverlapCache(planID string) {
	if planID == "" {
		return
	}
	s.tasks.mu.Lock()
	delete(s.tasks.overlapCache, planID)
	s.tasks.mu.Unlock()
}

func (s *Service) cachedPlanOverlaps(planID string) []assistantwire.PlanTaskOverlap {
	if planID == "" {
		return nil
	}
	s.tasks.mu.Lock()
	ver := s.tasks.todoVersion
	entry, ok := s.tasks.overlapCache[planID]
	s.tasks.mu.Unlock()
	if !ok || entry.version != ver || time.Since(entry.at) > planOverlapCacheTTL {
		return nil
	}
	return slices.Clone(entry.overlaps)
}

func (s *Service) planOverlapTodoURL(ctx context.Context, id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if u := todoLink(s.webBase(ctx), id); u != "" {
		return u
	}
	return deeplink.Todo(id)
}

func (s *Service) todoOverlapState(ctx context.Context, t Todo) assistantwire.PlanOverlapTodoState {
	if t.DoneAt != nil && !t.failedStart() {
		return assistantwire.PlanOverlapTodoStateDone
	}
	working := false
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" {
			continue
		}
		_, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
		if err != nil {
			if errors.Is(err, errAgentStateUnknown) || (!a.LinkedAt.IsZero() && time.Since(a.LinkedAt) <= justLinkedAgentGrace && t.PlanID != "") {
				working = true
			}
			continue
		}
		if c.State == proto.StateNeedsYou {
			return assistantwire.PlanOverlapTodoStateNeedsYou
		}
		if c.Status == proto.StatusWorking || c.State == proto.StateWorking {
			working = true
		}
	}
	if working {
		return assistantwire.PlanOverlapTodoStateWorking
	}
	if t.Supervision != nil && t.Supervision.state(t) == reviewUserCheck {
		return assistantwire.PlanOverlapTodoStateNeedsYou
	}
	return assistantwire.PlanOverlapTodoStateWaiting
}

// todoHasActiveAgent reports whether t is an open, non-cancelled, non-failed-start to-do with a live working or
// waiting-on-user agent (fixing the gap where reusableDispatchAgent excluded StateWorking).
func (s *Service) todoHasActiveAgent(ctx context.Context, t Todo) bool {
	if t.DoneAt != nil || t.Cancelled() || t.failedStart() {
		return false
	}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" {
			continue
		}
		_, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
		if err != nil {
			// During the brief window between linkTodoAgent and the node's session-list push, or when the
			// agent's live state is unknown, fail closed and treat the task as still having an active agent.
			if errors.Is(err, errAgentStateUnknown) || (!a.LinkedAt.IsZero() && time.Since(a.LinkedAt) <= justLinkedAgentGrace && t.PlanID != "") {
				return true
			}
			continue
		}
		if c.Status == proto.StatusWorking || c.State == proto.StateWorking || c.State == proto.StateNeedsYou {
			return true
		}
	}
	return false
}

func (s *Service) cachedTaskRepo(machine, dir string) string {
	machine = strings.TrimSpace(machine)
	dir = strings.TrimSpace(dir)
	if machine == "" || dir == "" {
		return ""
	}
	key := taskDirCacheKey(machine, dir)
	now := s.taskMetaNow()
	s.tasks.dirMeta.worktree.mu.Lock()
	entry, ok := s.tasks.dirMeta.worktree.entries[key]
	s.tasks.dirMeta.worktree.mu.Unlock()
	if !ok || (!entry.exp.IsZero() && now.After(entry.exp)) {
		return ""
	}
	return strings.TrimSpace(repoOfStatus(entry.val))
}

func (s *Service) samePlanScopeMachine(ctx context.Context, a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if s.sameMachine(a, b) || strings.EqualFold(a, b) {
		return true
	}
	ma, okA := s.machineByName(ctx, a)
	mb, okB := s.machineByName(ctx, b)
	if okA && okB && ma.ID != "" && ma.ID == mb.ID {
		return true
	}
	if okA && strings.EqualFold(ma.ID, b) {
		return true
	}
	return okB && strings.EqualFold(mb.ID, a)
}

func (s *Service) effectiveScopeMatches(ctx context.Context, self string, task PlanTask, todo Todo) bool {
	var agents []dispatchmatch.Location
	for _, a := range todo.Agents {
		if a.active() && a.StartError == "" {
			agents = append(agents, dispatchmatch.NewLocation(a.MachineID, a.Cwd))
		}
	}
	return dispatchmatch.EffectiveScopeMatches(task.Machine, taskRunDir(task), task.Repo, task.Project, todo.Project,
		task.scratchWorkspace(), dispatchmatch.SameOriginOrDirection(self, task.DirectionID, todo.Origin, todo.DirectionID), agents, s.hostDirs(ctx),
		func(a, b string) bool { return s.samePlanScopeMachine(ctx, a, b) }, s.cachedTaskRepo)
}

func (s *Service) overlapCandidateTodos(ctx context.Context) []Todo {
	if s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	s.todos.mu.RLock()
	todos := make([]Todo, 0, len(s.todos.todos))
	for _, t := range s.todos.todos {
		if isAskTodo(t.ID) || t.Cancelled() || t.failedStart() {
			continue
		}
		if t.DoneAt != nil && time.Since(*t.DoneAt) > dispatchRecentClose {
			continue
		}
		todos = append(todos, copyTodoLocked(t))
	}
	s.todos.mu.RUnlock()
	slices.SortFunc(todos, func(a, b Todo) int {
		if cmp := b.CreatedAt.Compare(a.CreatedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	return todos
}

func (s *Service) makeOverlapMatch(ctx context.Context, taskIndex int, certainty assistantwire.PlanOverlapCertainty, hardIdentity bool, todo Todo) *planOverlapMatch {
	return &planOverlapMatch{
		overlap: assistantwire.PlanTaskOverlap{
			TaskIndex: taskIndex,
			Certainty: certainty,
			TodoID:    wireids.TodoID(todo.ID),
			TodoTitle: strings.TrimSpace(todo.Title),
			TodoURL:   s.planOverlapTodoURL(ctx, todo.ID),
			TodoState: s.todoOverlapState(ctx, todo),
		},
		hardIdentity: hardIdentity,
		todo:         todo,
	}
}

// supersededContinuation reports whether the target closed for good strictly after this plan was created. A plan made
// at/after the close is a new explicit continuation; a zero creation time preserves legacy behavior.
func supersededContinuation(planCreatedAt time.Time, t Todo) bool {
	return !planCreatedAt.IsZero() && t.closedForGood() && t.DoneAt != nil && t.DoneAt.After(planCreatedAt)
}

// deterministicTaskOverlap is the O(N) in-memory matcher: confirmed overlaps may auto-reconcile, suspected ones need review.
func (s *Service) deterministicTaskOverlap(ctx context.Context, self, excludePlanID string, taskIndex int, task PlanTask, candidates []Todo, planCreatedAt ...time.Time) *planOverlapMatch {
	if task.Skipped {
		return nil
	}
	if continuesID := strings.TrimSpace(task.Continues); continuesID != "" {
		todo, ok, err := s.todo(ctx, continuesID)
		if err == nil && ok && len(planCreatedAt) > 0 && supersededContinuation(planCreatedAt[0], todo) {
			return s.makeOverlapMatch(ctx, taskIndex, assistantwire.PlanOverlapCertaintySuspected, false, todo)
		}
		return nil
	}

	// 1. Explicit ReuseTodo: only confirmed overlap if reusableTodo rejects it because the target is already active
	//    or closed for good (never flag an unstarted open todo that ReuseTodo is meant to take over).
	if reuseID := strings.TrimSpace(task.ReuseTodo); reuseID != "" {
		todo, ok, err := s.todo(ctx, reuseID)
		if err == nil && ok && !todo.Cancelled() && !todo.failedStart() {
			if _, reuseErr := s.reusableTodo(ctx, self, reuseID, false); reuseErr != nil {
				if todo.closedForGood() || s.todoHasActiveAgent(ctx, todo) {
					return s.makeOverlapMatch(ctx, taskIndex, assistantwire.PlanOverlapCertaintyConfirmed, true, todo)
				}
			}
		}
		return nil
	}

	// 2. ReservedTodoID already exists as a live or completed non-cancelled to-do outside this plan.
	if reservedID := strings.TrimSpace(task.ReservedTodoID); reservedID != "" {
		todo, ok, err := s.todo(ctx, reservedID)
		if err == nil && ok && !todo.Cancelled() && !todo.failedStart() && (excludePlanID == "" || todo.PlanID != excludePlanID) {
			return s.makeOverlapMatch(ctx, taskIndex, assistantwire.PlanOverlapCertaintyConfirmed, true, todo)
		}
	}

	// 3. Strong InboxItem identity match against an open non-cancelled to-do.
	if inboxID := strings.TrimSpace(task.InboxItem); inboxID != "" {
		for _, todo := range candidates {
			if todo.DoneAt != nil || (excludePlanID != "" && todo.PlanID == excludePlanID) {
				continue
			}
			if todo.InboxItem == inboxID {
				return s.makeOverlapMatch(ctx, taskIndex, assistantwire.PlanOverlapCertaintyConfirmed, true, todo)
			}
		}
	}

	var req *BriefRequest
	if task.Brief != nil {
		req = task.Brief.Request
	}
	var suspected *planOverlapMatch
	distinct := distinctReasonMap(task)
	for _, todo := range candidates {
		if excludePlanID != "" && todo.PlanID == excludePlanID {
			continue
		}
		if dispatchmatch.Covered(todo.ID, distinct) {
			continue
		}

		// 4. Same originating user message (conversation, message_id): only exact title matches
		// overlap deterministically so splitting one user request into distinct subtasks does not
		// trigger suspected overlap or require distinct_from declarations.
		sameReq := false
		if req != nil && req.Conversation != "" && req.MessageID != "" && todo.DoneAt == nil {
			if brief, ok := s.briefOfTodo(todo.ID); ok && brief.Request != nil {
				sameReq = brief.Request.Conversation == req.Conversation && brief.Request.MessageID == req.MessageID
			}
		}
		sameTitle := dispatchmatch.SameTitle(task.Title, todo.Title)
		if sameReq && sameTitle {
			if task.Readonly || !s.todoStages(ctx)[todo.ID].Readonly {
				return s.makeOverlapMatch(ctx, taskIndex, assistantwire.PlanOverlapCertaintyConfirmed, false, todo)
			}
			if suspected == nil {
				suspected = s.makeOverlapMatch(ctx, taskIndex, assistantwire.PlanOverlapCertaintySuspected, false, todo)
			}
			continue
		}

		// 5. Exact normalized title match against an active or recently done reusable to-do.
		if !sameTitle {
			continue
		}
		if todo.DoneAt == nil {
			active := s.todoHasActiveAgent(ctx, todo)
			reusable := !active && s.reusableDispatchAgent(ctx, todo)
			if !active && !reusable {
				continue
			}
			if dispatchmatch.SameOriginOrDirection(self, task.DirectionID, todo.Origin, todo.DirectionID) && s.effectiveScopeMatches(ctx, self, task, todo) && (task.Readonly || !s.todoStages(ctx)[todo.ID].Readonly) {
				return s.makeOverlapMatch(ctx, taskIndex, assistantwire.PlanOverlapCertaintyConfirmed, false, todo)
			}
		} else if time.Since(*todo.DoneAt) > dispatchRecentClose || !s.reusableDispatchAgent(ctx, todo) {
			continue
		}
		if suspected == nil {
			suspected = s.makeOverlapMatch(ctx, taskIndex, assistantwire.PlanOverlapCertaintySuspected, false, todo)
		}
	}
	return suspected
}

// planOverlaps computes per-task overlaps for an open plan using strictly O(N) in-memory deterministic checks merged
// with any fresh cached suspected overlaps (from background refresh or a prior start conflict). Never invokes an LLM.
func (s *Service) planOverlaps(ctx context.Context, p *TaskPlan) []assistantwire.PlanTaskOverlap {
	if p == nil || p.State != planOpen || len(p.Tasks) == 0 {
		return nil
	}
	candidates := s.overlapCandidateTodos(ctx)
	byIdx := map[int]assistantwire.PlanTaskOverlap{}
	for i, task := range p.Tasks {
		if task.Skipped {
			continue
		}
		if match := s.deterministicTaskOverlap(ctx, p.Conversation, p.ID, i, task, candidates, p.CreatedAt); match != nil {
			byIdx[i] = match.overlap
		}
	}
	for _, cached := range s.cachedPlanOverlaps(p.ID) {
		if cached.TaskIndex < 0 || cached.TaskIndex >= len(p.Tasks) || p.Tasks[cached.TaskIndex].Skipped {
			continue
		}
		if _, exists := byIdx[cached.TaskIndex]; exists {
			continue
		}
		if cached.TodoID != "" {
			todo, ok := s.todoNow(string(cached.TodoID))
			if !ok || todo.Cancelled() || todo.failedStart() {
				continue
			}
			cached.TodoState = s.todoOverlapState(ctx, todo)
			if cached.TodoTitle == "" {
				cached.TodoTitle = strings.TrimSpace(todo.Title)
			}
			cached.TodoURL = s.planOverlapTodoURL(ctx, todo.ID)
		}
		byIdx[cached.TaskIndex] = cached
	}
	if len(byIdx) == 0 {
		return nil
	}
	out := make([]assistantwire.PlanTaskOverlap, 0, len(byIdx))
	for _, ov := range byIdx {
		out = append(out, ov)
	}
	slices.SortFunc(out, func(a, b assistantwire.PlanTaskOverlap) int {
		return a.TaskIndex - b.TaskIndex
	})
	return out
}

func (s *Service) movePlanCAS(ctx context.Context, p *TaskPlan, from string, previous time.Time) (bool, error) {
	st := s.store()
	if st == nil {
		return s.movePlanVersion(ctx, p, from, &previous)
	}
	if _, ok := st.(interface {
		UpdateTaskPlanIfUnchanged(context.Context, string, string, string, json.RawMessage, time.Time, time.Time) (bool, error)
	}); ok {
		return s.movePlanVersion(ctx, p, from, &previous)
	}
	return s.movePlan(ctx, p, from)
}

// reconcileOpenPlansForTodo automatically marks confirmed-covered tasks on any open plan when a covering to-do
// starts or links an agent. If every task on an open plan is now covered, the plan transitions to dismissed with
// resolution="covered" and is broadcast so clients immediately remove it from "Needs you".
func (s *Service) reconcileOpenPlansForTodo(ctx context.Context, todo Todo) {
	if todo.ID == "" || todo.Cancelled() || todo.failedStart() {
		return
	}
	plans, err := s.openTaskPlans(ctx)
	if err != nil || len(plans) == 0 {
		return
	}
	single := []Todo{todo}
	var allCandidates []Todo
	for _, p := range plans {
		if p == nil || p.State != planOpen || len(p.Tasks) == 0 || (todo.PlanID != "" && p.ID == todo.PlanID) {
			continue
		}
		hasMatch := false
		for i, task := range p.Tasks {
			if task.Skipped {
				continue
			}
			if m := s.deterministicTaskOverlap(ctx, p.Conversation, p.ID, i, task, single, p.CreatedAt); m != nil && m.overlap.Certainty == assistantwire.PlanOverlapCertaintyConfirmed {
				hasMatch = true
				break
			}
		}
		if !hasMatch {
			continue
		}
		if allCandidates == nil {
			allCandidates = s.overlapCandidateTodos(ctx)
		}
		s.tasks.planEdits.acquire(p.ID)
		cur, loadErr := s.loadPlan(ctx, p.ID)
		if loadErr != nil || cur == nil || cur.State != planOpen {
			s.tasks.planEdits.release(p.ID)
			continue
		}
		changed := false
		for i := range cur.Tasks {
			if cur.Tasks[i].Skipped {
				continue
			}
			m := s.deterministicTaskOverlap(ctx, cur.Conversation, cur.ID, i, cur.Tasks[i], allCandidates, cur.CreatedAt)
			if m != nil && m.overlap.Certainty == assistantwire.PlanOverlapCertaintyConfirmed {
				cur.Tasks[i].Skipped = true
				cur.Tasks[i].CoveredBy = &assistantwire.PlanTaskCoveredBy{
					TodoID:    m.overlap.TodoID,
					TodoTitle: m.overlap.TodoTitle,
					TodoURL:   m.overlap.TodoURL,
					Auto:      true,
				}
				changed = true
			}
		}
		if !changed {
			s.tasks.planEdits.release(p.ID)
			continue
		}
		allSkipped := true
		for _, t := range cur.Tasks {
			if !t.Skipped {
				allSkipped = false
				break
			}
		}
		if allSkipped {
			cur.State = planDismissed
			cur.Resolution = planResolution(cur)
		}
		prevUpdated := cur.UpdatedAt
		now := time.Now()
		if !now.After(prevUpdated) {
			now = prevUpdated.Add(time.Nanosecond)
		}
		cur.UpdatedAt = now
		moved, moveErr := s.movePlanCAS(ctx, cur, planOpen, prevUpdated)
		if moveErr == nil && moved {
			if cur.State != planOpen {
				s.clearPlanOverlapCache(cur.ID)
			}
			s.publishTaskPlan(ctx, cur)
		}
		s.tasks.planEdits.release(p.ID)
	}
}

// scheduleOpenPlanSuspectedRefresh triggers a bounded, debounced background refresh of slow suspected overlaps
// (repository link duplicates and semantic similarity) for open plans in conversation, deduplicated by
// (conversation, todoVersion). Only runs while s.running is active so unit tests never leak background goroutines.
func (s *Service) scheduleOpenPlanSuspectedRefresh(conversation string) {
	conversation = strings.TrimSpace(conversation)
	if conversation == "" {
		return
	}
	runCtxPtr := s.running.Load()
	if runCtxPtr == nil || *runCtxPtr == nil {
		return
	}
	baseCtx := *runCtxPtr
	s.tasks.mu.Lock()
	ver := s.tasks.todoVersion
	if last, ok := s.tasks.overlapRefresh[conversation]; ok && last == ver {
		s.tasks.mu.Unlock()
		return
	}
	s.tasks.overlapRefresh[conversation] = ver
	s.tasks.mu.Unlock()

	go func() {
		timer := time.NewTimer(planOverlapRefreshDebounce)
		defer timer.Stop()
		select {
		case <-baseCtx.Done():
			return
		case <-timer.C:
		}
		ctx, cancel := context.WithTimeout(baseCtx, planOverlapRefreshTimeout)
		defer cancel()
		s.refreshOpenPlanSuspectedOverlaps(ctx, conversation, ver)
	}()
}

func (s *Service) refreshOpenPlanSuspectedOverlaps(ctx context.Context, conversation string, version uint64) {
	plans, err := s.conversationPlans(ctx, conversation)
	if err != nil {
		return
	}
	candidates := s.overlapCandidateTodos(ctx)
	for _, p := range plans {
		if p == nil || p.State != planOpen || p.directWorkerPlan() || len(p.Tasks) == 0 {
			continue
		}
		if ctx.Err() != nil || s.currentTodoOverlapVersion() != version {
			return
		}
		skip := make(map[int]bool, len(p.Tasks))
		for i, t := range p.Tasks {
			if t.Skipped {
				skip[i] = true
				continue
			}
			if s.deterministicTaskOverlap(ctx, p.Conversation, p.ID, i, t, candidates, p.CreatedAt) != nil {
				skip[i] = true
			}
		}
		var suspected []assistantwire.PlanTaskOverlap
		if repoConflicts, _, repoErr := s.checkPlanRepositoryDuplicatesAll(ctx, p.Tasks, skip, false); repoErr == nil && len(repoConflicts) > 0 {
			for _, c := range repoConflicts {
				skip[c.taskIndex] = true
				suspected = append(suspected, assistantwire.PlanTaskOverlap{
					TaskIndex: c.taskIndex,
					Certainty: assistantwire.PlanOverlapCertaintySuspected,
					TodoID:    c.todo,
					TodoTitle: c.todoTitle,
					TodoURL:   c.todoURL,
					TodoState: c.todoState,
				})
			}
		}
		for i, t := range p.Tasks {
			if s.currentTodoOverlapVersion() != version {
				return
			}
			if ctx.Err() != nil {
				break
			}
			if skip[i] || strings.TrimSpace(t.Continues) != "" || strings.TrimSpace(t.ReuseTodo) != "" {
				continue
			}
			var req *BriefRequest
			if t.Brief != nil {
				req = t.Brief.Request
			}
			if err := s.checkDispatchReuseAt(ctx, p.Conversation, p.ID, i, t, req, false, true); err != nil {
				var ov dispatchOverlap
				if errors.As(err, &ov) && ov.todoID != "" {
					suspected = append(suspected, assistantwire.PlanTaskOverlap{
						TaskIndex: i,
						Certainty: ov.certaintyOrDefault(),
						TodoID:    wireids.TodoID(ov.todoID),
						TodoTitle: strings.TrimSpace(ov.todoTitle),
						TodoURL:   s.planOverlapTodoURL(ctx, ov.todoID),
						TodoState: ov.todoState,
					})
				}
			}
		}
		if s.currentTodoOverlapVersion() != version {
			return
		}
		if s.setPlanOverlapCache(p.ID, version, suspected) {
			s.publishTaskPlan(ctx, p)
		}
	}
}

func (s *Service) planConflictsToOverlaps(ctx context.Context, conflicts []planOverlapConflict) []assistantwire.PlanTaskOverlap {
	return s.planConflictsToOverlapsHelper(ctx, conflicts)
}

func (s *Service) planConflictsToOverlapsHelper(ctx context.Context, conflicts []planOverlapConflict) []assistantwire.PlanTaskOverlap {
	if len(conflicts) == 0 {
		return nil
	}
	out := make([]assistantwire.PlanTaskOverlap, 0, len(conflicts))
	for _, c := range conflicts {
		u := c.todoURL
		if u == "" && c.todo != "" {
			u = s.planOverlapTodoURL(ctx, string(c.todo))
		}
		out = append(out, assistantwire.PlanTaskOverlap{
			TaskIndex: c.taskIndex,
			Certainty: c.certainty,
			TodoID:    c.todo,
			TodoTitle: strings.TrimSpace(c.todoTitle),
			TodoURL:   u,
			TodoState: c.todoState,
		})
	}
	slices.SortFunc(out, func(a, b assistantwire.PlanTaskOverlap) int {
		return a.TaskIndex - b.TaskIndex
	})
	return out
}

// overlapAuthorizedAgentSendTarget returns the agent_send target label and whether caller is authorized to send to
// todo's active agent(s). Callers without authorization are not advised to use agent_send.
func (s *Service) overlapAuthorizedAgentSendTarget(ctx context.Context, caller string, todo Todo) (string, bool) {
	var active []TodoAgent
	for _, agent := range todo.Agents {
		if agent.DismissedAt == nil && agent.SessionID != "" && (agent.active() || todo.DoneAt != nil && time.Since(*todo.DoneAt) <= dispatchRecentClose) {
			active = append(active, agent)
		}
	}
	if caller == "" {
		if len(active) == 1 {
			return fmt.Sprintf("machine=%s session_id=%s", active[0].MachineID, active[0].SessionID), true
		}
		return "its Agent", true
	}
	var allowed []TodoAgent
	for _, agent := range active {
		targetSpace := ""
		if row, ok := s.session(ctx, agent.MachineID, agent.SessionID); ok {
			targetSpace = runSpace(row)
		}
		if s.custodyAuthorize(ctx, "", caller, agent.MachineID, agent.SessionID, targetSpace, custody.ActionSend()).Allows() {
			allowed = append(allowed, agent)
		}
	}
	if len(allowed) == 0 {
		return "", false
	}
	if len(allowed) == 1 {
		return fmt.Sprintf("machine=%s session_id=%s", allowed[0].MachineID, allowed[0].SessionID), true
	}
	return "its Agent", true
}

func (s *Service) overlapErrorForMatch(ctx context.Context, caller string, task PlanTask, match *planOverlapMatch) error {
	todo := match.todo
	var err error
	if s.todoStages(ctx)[todo.ID].Readonly && !task.Readonly {
		err = i18n.Err(dispatchmatch.ReadonlyOverlapErrorKey(todo.DoneAt != nil), i18n.Args{"todo": todo.ID})
	} else {
		ids := []string{todo.ID}
		for _, id := range match.extraTodos {
			ids = append(ids, string(id))
		}
		target, canSend := s.overlapAuthorizedAgentSendTarget(ctx, caller, todo)
		err = dispatchmatch.ExistingTodoErrorForState(todo.ID, todo.Title, "matches this request", target, canSend, todo.DoneAt != nil, dispatchmatch.Missing(ids, distinctReasonMap(task)))
	}
	return dispatchOverlap{error: err, todoID: todo.ID, todoTitle: todo.Title, taskIndex: match.overlap.TaskIndex,
		certainty: match.overlap.Certainty, todoState: match.overlap.TodoState, hardIdentity: match.hardIdentity}
}

func appendDistinctFrom(task *PlanTask, todoID, reason string) {
	if task == nil || todoID == "" || reason == "" || task.Continues != "" {
		return
	}
	if i := slices.IndexFunc(task.DistinctFrom, func(d TaskDistinctFrom) bool { return strings.TrimSpace(d.TodoID) == todoID }); i >= 0 {
		if reason == ownerOverlapOverrideReason {
			task.DistinctFrom[i].Reason = reason
		}
		return
	}
	task.DistinctFrom = append(task.DistinctFrom, TaskDistinctFrom{TodoID: todoID, Reason: reason})
}

func (s *Service) resolvePlanStartOverlaps(ctx context.Context, p *TaskPlan, from string, retryVersion *time.Time, opts planStartOptions) (settled bool, _ *TaskPlan, _ error) {
	skipSet, allowSet, optErr := planproposal.StartIndices(len(p.Tasks), opts.skipIndices, opts.allowOverlapIndices)
	if optErr != nil {
		return false, nil, planInvalid{optErr}
	}
	prevUpdated := p.UpdatedAt
	if retryVersion != nil {
		prevUpdated = *retryVersion
	}
	candidates := s.overlapCandidateTodos(ctx)
	cachedByIdx := map[int]assistantwire.PlanTaskOverlap{}
	for _, ov := range s.cachedPlanOverlaps(p.ID) {
		cachedByIdx[ov.TaskIndex] = ov
	}

	for i := range p.Tasks {
		if !skipSet[i] || opts.excluded[i] || p.Tasks[i].Skipped {
			continue
		}
		if p.Tasks[i].CoveredBy == nil {
			if m := s.deterministicTaskOverlap(ctx, p.Conversation, p.ID, i, p.Tasks[i], candidates, p.CreatedAt); m != nil {
				p.Tasks[i].CoveredBy = &assistantwire.PlanTaskCoveredBy{
					TodoID:    m.overlap.TodoID,
					TodoTitle: m.overlap.TodoTitle,
					TodoURL:   m.overlap.TodoURL,
					Auto:      false,
				}
			} else if ov, ok := cachedByIdx[i]; ok && ov.TodoID != "" {
				p.Tasks[i].CoveredBy = &assistantwire.PlanTaskCoveredBy{
					TodoID:    ov.TodoID,
					TodoTitle: ov.TodoTitle,
					TodoURL:   ov.TodoURL,
					Auto:      false,
				}
			}
		}
		p.Tasks[i].Skipped = true
	}

	matched := make(map[int]bool, len(p.Tasks))
	var conflicts []planOverlapConflict
	for i := range p.Tasks {
		if opts.excluded[i] || p.Tasks[i].Skipped {
			continue
		}
		if m := s.deterministicTaskOverlap(ctx, p.Conversation, p.ID, i, p.Tasks[i], candidates, p.CreatedAt); m != nil {
			matched[i] = true
			conflicts = append(conflicts, planOverlapConflict{
				taskIndex:    i,
				certainty:    m.overlap.Certainty,
				todo:         m.overlap.TodoID,
				extraTodos:   m.extraTodos,
				todoTitle:    m.overlap.TodoTitle,
				todoURL:      m.overlap.TodoURL,
				todoState:    m.overlap.TodoState,
				hardIdentity: m.hardIdentity,
				err:          s.overlapErrorForMatch(ctx, p.Conversation, p.Tasks[i], m),
			})
		}
	}

	skipSlow := make(map[int]bool, len(p.Tasks))
	for i := range p.Tasks {
		skipSlow[i] = opts.excluded[i] || p.Tasks[i].Skipped || matched[i]
	}
	repoConflicts, _, repoErr := s.checkPlanRepositoryDuplicatesAll(ctx, p.Tasks, skipSlow, s.modelLedOrchestration(ctx))
	if repoErr != nil {
		return false, nil, planInvalid{repoErr}
	}
	for _, c := range repoConflicts {
		matched[c.taskIndex] = true
		conflicts = append(conflicts, c)
	}

	for i := range p.Tasks {
		if opts.excluded[i] || p.Tasks[i].Skipped || matched[i] {
			continue
		}
		var req *BriefRequest
		if p.Tasks[i].Brief != nil {
			req = p.Tasks[i].Brief.Request
		}
		if err := s.checkDispatchReuseAt(ctx, p.Conversation, p.ID, i, p.Tasks[i], req, true, false); err != nil {
			var ov dispatchOverlap
			if errors.As(err, &ov) {
				conflicts = append(conflicts, planOverlapConflict{
					taskIndex:    i,
					certainty:    ov.certaintyOrDefault(),
					todo:         wireids.TodoID(ov.todoID),
					todoTitle:    ov.todoTitle,
					todoURL:      s.planOverlapTodoURL(ctx, ov.todoID),
					todoState:    ov.todoState,
					hardIdentity: ov.hardIdentity,
					err:          err,
				})
				continue
			}
			return false, nil, err
		}
	}

	slices.SortFunc(conflicts, func(a, b planOverlapConflict) int {
		return a.taskIndex - b.taskIndex
	})

	autoCoveredAny := false
	var blocking []planOverlapConflict
	for _, c := range conflicts {
		if c.certainty == assistantwire.PlanOverlapCertaintyConfirmed {
			p.Tasks[c.taskIndex].Skipped = true
			p.Tasks[c.taskIndex].CoveredBy = &assistantwire.PlanTaskCoveredBy{
				TodoID:    c.todo,
				TodoTitle: c.todoTitle,
				TodoURL:   c.todoURL,
				Auto:      true,
			}
			autoCoveredAny = true
			continue
		}
		if allowSet[c.taskIndex] && ownerStarts(ctx) && !c.hardIdentity && c.todo != "" {
			appendDistinctFrom(&p.Tasks[c.taskIndex], string(c.todo), ownerOverlapOverrideReason)
			for _, extraID := range c.extraTodos {
				if extraID != "" {
					appendDistinctFrom(&p.Tasks[c.taskIndex], string(extraID), ownerOverlapOverrideReason)
				}
			}
			continue
		}
		blocking = append(blocking, c)
	}

	if len(blocking) > 0 {
		s.setPlanOverlapCache(p.ID, s.currentTodoOverlapVersion(), s.planConflictsToOverlaps(ctx, blocking))
		if opts.permissions == nil && autoCoveredAny && from == planOpen && !p.directWorkerPlan() {
			now := time.Now()
			if !now.After(prevUpdated) {
				now = prevUpdated.Add(time.Nanosecond)
			}
			p.UpdatedAt = now
			if moved, moveErr := s.movePlanCAS(ctx, p, from, prevUpdated); moveErr == nil && moved {
				s.publishTaskPlan(ctx, p)
			}
		}
		return false, nil, planInvalid{&planOverlapConflictsError{
			plan:      s.planWithSpace(ctx, p),
			conflicts: blocking,
		}}
	}

	remaining := 0
	for i := range p.Tasks {
		if !p.Tasks[i].Skipped {
			remaining++
		}
	}
	if remaining == 0 {
		p.State = planDismissed
		p.Resolution = planResolution(p)
		now := time.Now()
		if !now.After(prevUpdated) {
			now = prevUpdated.Add(time.Nanosecond)
		}
		p.UpdatedAt = now
		moved, moveErr := s.movePlanCAS(ctx, p, from, prevUpdated)
		if moveErr != nil {
			return false, nil, moveErr
		}
		if !moved {
			if ownerStarts(ctx) {
				current, loadErr := s.loadPlan(ctx, p.ID)
				if loadErr == nil && current != nil && current.State == planDismissed && current.Resolution == planResolutionCovered {
					return true, current, nil
				}
			}
			return false, nil, errPlanNotOpen
		}
		s.clearPlanOverlapCache(p.ID)
		s.publishTaskPlan(ctx, p)
		return true, p, nil
	}

	return false, nil, nil
}

// rewriteSkippedIntraPlanDeps rebinds or drops intra-plan After and PartOf references pointing to skipped tasks'
// ReservedTodoIDs so downstream tasks do not wait forever on tasks that were never created.
func rewriteSkippedIntraPlanDeps(tasks []PlanTask) {
	permconfirm.RewriteSkippedIntraPlanDeps(len(tasks),
		func(i int) bool { return tasks[i].Skipped },
		func(i int) string { return tasks[i].ReservedTodoID },
		func(i int) string {
			if tasks[i].CoveredBy != nil {
				return string(tasks[i].CoveredBy.TodoID)
			}
			return ""
		},
		func(i int) string { return tasks[i].PartOf },
		func(i int, v string) { tasks[i].PartOf = v },
		func(i int) []string { return tasks[i].After },
		func(i int, v []string) { tasks[i].After = v })
}

// Compare saved assignments, never the possibly abbreviated title on the to-do.
func workerAssignment(t PlanTask) dispatchmatch.Worker {
	return dispatchmatch.NewWorker(t.Parent, t.Machine, t.Cwd, t.Project).
		WithBrief(t.Title, t.Prompt, t.Goal, t.DoneWhen).
		WithExecution(t.Model, t.Permission, t.Readonly)
}

// A legacy direct dispatch can only point at work already admitted by this
// manager. It cannot become an owner grant, even when no match survives.
func (s *Service) resolveLegacyWorkerPlan(ctx context.Context, p *TaskPlan) (*TaskPlan, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, planproposal.ErrWorkerRejected
	}
	plans, err := s.conversationPlans(ctx, p.Conversation)
	if err != nil {
		return nil, planproposal.ErrWorkerRejected
	}
	tasks := make([]dispatchmatch.Worker, len(p.Tasks))
	for i, t := range p.Tasks {
		if t.ReuseTodo != "" || t.Continues != "" || t.TodoID != "" || t.Skipped || t.Role != "worker" {
			return nil, planproposal.ErrWorkerRejected
		}
		tasks[i] = workerAssignment(t)
	}
	live := make(map[string]dispatchmatch.Worker)
	titles := make(map[string]string)
	for _, other := range plans {
		if other.State != planStarted || other.ID == p.ID || other.Conversation != p.Conversation {
			continue
		}
		for _, t := range other.Tasks {
			if t.TodoID == "" || t.Parent == "" || t.Role != "worker" || t.ReuseTodo != "" || t.Continues != "" || t.Skipped || t.Error != "" {
				continue
			}
			todo, ok := s.todoNow(t.TodoID)
			if !ok || todo.PlanID != other.ID || todo.Origin != p.Conversation || todo.DoneAt != nil || todo.Cancelled() || todo.StartError != "" {
				continue
			}
			if t.Queue == nil && todo.Supervision.state(todo) != reviewPending && !slices.ContainsFunc(todo.Agents, func(a TodoAgent) bool {
				return a.active() && a.Source == sourceWorker && a.Via == t.Parent && a.StartError == "" && a.SessionID != ""
			}) {
				continue
			}
			live[t.TodoID], titles[t.TodoID] = workerAssignment(t), todo.Title
		}
	}
	ids := dispatchmatch.UniqueCoverage(tasks, live)
	if ids == nil {
		return nil, planproposal.ErrWorkerRejected
	}
	for i, id := range ids {
		p.Tasks[i].Skipped = true
		p.Tasks[i].CoveredBy = &assistantwire.PlanTaskCoveredBy{TodoID: wireids.TodoID(id), TodoTitle: titles[id], TodoURL: s.planOverlapTodoURL(ctx, id), Auto: true}
	}
	previous := p.UpdatedAt
	p.State, p.Resolution = planDismissed, planResolutionCovered
	if moved, err := s.movePlanVersion(ctx, p, planOpen, &previous); err != nil || !moved {
		return nil, planproposal.ErrWorkerRejected
	}
	s.clearPlanOverlapCache(p.ID)
	s.publishTaskPlan(ctx, p)
	return p, nil
}
