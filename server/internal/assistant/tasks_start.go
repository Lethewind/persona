package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// ---- starting and dismissing a plan ----

var errPlanNotOpen = errors.New("this plan was already started or dismissed")

// errDuplicateQueuedStart suppresses a launch when the same to-do already has a live Agent. It is not a start failure:
// the to-do stays open and the existing Agent keeps running.
type errDuplicateQueuedStart struct {
	detail string
	key    string
}

func (e *errDuplicateQueuedStart) Error() string { return e.detail }

// checkQueuedStartDuplicate is the final pre-launch guard. Only confirmed stopped/released links allow a replacement;
// an unreachable machine or unknown live state fails closed. A freshly linked own start attempt is recognized by its
// unresolved start marker and left to the existing idempotent recovery rather than reported as somebody else.
func (s *Service) checkQueuedStartDuplicate(ctx context.Context, t *PlanTask) error {
	if t == nil || t.TodoID == "" || t.Queue == nil || t.startAttempt != nil || t.run != nil || t.ReuseTodo != "" || t.reconnectReplay {
		return nil
	}
	todo, ok := s.todoNow(t.TodoID)
	if !ok || todo.DoneAt != nil || todo.Cancelled() {
		return nil
	}
	for _, a := range todo.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.SessionID == "" {
			continue
		}
		row, stopped, listed, listErr := s.todoAgentStopPresenceRow(ctx, a)
		if listErr == nil && stopped {
			continue // a confirmed-stopped row or an authoritative absence; unknown/unreachable stays closed
		}
		machine, session := a.MachineID, a.SessionID
		if listErr != nil || !listed {
			machine, session = a.MachineID, ""
		} else if row.SessionID != "" {
			session = row.SessionID
		}
		queuedAt := t.Queue.QueuedAt.UTC().Format(time.RFC3339Nano)
		key := dispatchguard.DuplicateSignalKey(t.planID, t.planIndex, queuedAt)
		return &errDuplicateQueuedStart{detail: dispatchguard.DuplicateStartDetail(t.TodoID, machine, session), key: key}
	}
	return nil
}

func (s *Service) handleDuplicateQueuedStart(ctx context.Context, t *PlanTask, dup *errDuplicateQueuedStart) {
	s.replaceTaskQueue(ctx, *t, nil, queueCAS)
	s.signal(superviseSignal{Todo: t.TodoID, Kind: sigCheck, Report: checkErrorReport,
		Key: dup.key, Machine: t.Machine, Detail: dup.detail})
}

// planInvalid is a start the user's edits make impossible as they are (a model that is no model id): 400.
type planInvalid struct{ error }

func (e planInvalid) Unwrap() error { return e.error }

// startPlan opens a todo for each task of the open plan id and starts their Agents in the background; remember lets
// this kind start without asking next time. On the owner's Start it also grants the scheduled round that planned it
// each task's kind, outside the health space (#8045).
func (s *Service) startPlan(ctx context.Context, id string, edits []PlanTask, remember bool) (*TaskPlan, error) {
	return s.startPlanWithReleaseOptions(ctx, id, edits, remember, nil, planStartOptions{})
}

func (s *Service) startPlanWithOptions(ctx context.Context, id string, edits []PlanTask, remember bool, opts planStartOptions) (*TaskPlan, error) {
	return s.startPlanWithReleaseOptions(ctx, id, edits, remember, nil, opts)
}

type automaticPlanRelease struct {
	replacement   *TaskPlan
	checkStanding bool
	worker        bool
}

func (s *Service) startPlanWithReleaseOptions(ctx context.Context, id string, edits []PlanTask, remember bool, automatic *automaticPlanRelease, opts planStartOptions) (_ *TaskPlan, err error) {
	// An automatic start and a delayed tap must share one admission and its saved result.
	s.tasks.planStarts.acquire(id)
	defer s.tasks.planStarts.release(id)
	p, err := s.loadPlan(ctx, id)
	if err != nil {
		return nil, err
	}
	resume := ownerStarts(ctx) && automatic == nil && len(opts.permissions) > 0 && hasDeferredPermissions(p)
	if !resume && ownerStarts(ctx) && (p.State == planStarted || p.State == planDismissed && p.Resolution == planResolutionCovered) {
		return p, nil
	}
	from := p.State
	if !resume && from != planOpen && (automatic == nil || automatic.replacement == nil || !failedAutomaticRelease(p)) {
		return nil, errPlanNotOpen
	}
	// Decide from the original assignment, before edits or overlap overrides.
	if p.directWorkerPlan() && (automatic == nil || !automatic.worker) {
		return s.resolveLegacyWorkerPlan(ctx, p)
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	var retryVersion *time.Time
	var reviewed *TaskPlan // a resume's plan as the owner's permission review read it
	if resume {
		retryVersion, reviewed = new(p.UpdatedAt), clonePlan(p)
	}
	admitted := false
	if automatic != nil && automatic.replacement != nil {
		release := automatic.replacement
		if !p.UpdatedAt.Equal(release.UpdatedAt) {
			return nil, errPlanNotOpen
		}
		p.Tasks = release.Tasks
		if from == planStarted {
			version := p.UpdatedAt
			retryVersion = &version
		}
		// Take a copy before admission resolves workspaces and fills the task's launch fields.
		attempt := *p
		attempt.Tasks = slices.Clone(p.Tasks)
		defer func() {
			if err != nil && !admitted && !errors.Is(err, errStandingRequiresCard) {
				s.recordAutomaticStartFailure(ctx, &attempt, retryVersion, err)
			}
		}()
	}
	irreversible := planOwnerStep(p.Tasks) == ownerStepIrreversible
	if irreversible {
		if !ownerStarts(ctx) {
			return nil, planInvalid{i18n.Err("assistant-tasks.irreversible_plan_owner_start")}
		}
		if len(edits) > len(p.Tasks) {
			return nil, planInvalid{i18n.Err("assistant-tasks.irreversible_plan_scope_changed")}
		}
	}
	supervisors := make([]string, len(p.Tasks))
	if opts.permissions != nil {
		if !ownerStarts(ctx) || automatic != nil {
			return nil, planInvalid{i18n.Err("assistant-tasks.review_permissions")}
		}
		if err := s.confirmPlanPermissions(ctx, p, edits, &opts); err != nil {
			return nil, err
		}
	} else {
		for i := range min(len(edits), len(p.Tasks)) {
			if err := applyTaskEdit(&p.Tasks[i], edits[i]); err != nil {
				return nil, err
			}
		}
	}
	if settled, settledPlan, ovErr := s.resolvePlanStartOverlaps(ctx, p, from, retryVersion, opts); ovErr != nil {
		return nil, ovErr
	} else if settled {
		admitted = true
		return settledPlan, nil
	}
	rewriteSkippedIntraPlanDeps(p.Tasks)
	for i := range p.Tasks {
		if opts.excluded[i] || p.Tasks[i].Skipped {
			continue
		}
		task := &p.Tasks[i]
		task.CloseTabOnAccept = ownerStarts(ctx) && i < len(edits) && edits[i].CloseTabOnAccept
		task.TerminalTarget, task.TerminalCleanup = taskTerminalTarget{}, ""
		task.TerminalAuthorized = false
		if task.CloseTabOnAccept && (task.ReuseTodo != "" || task.Continues != "" || task.Parent != "") {
			return nil, planInvalid{errors.New("close_tab_on_accept requires a new to-do from this plan")}
		}
		if task.Parent == "" { // Recheck waiting cards against the current to-do before resolving permissions.
			takeCtx := ctx
			if ownerStarts(ctx) && task.ProposalDigest != "" && task.ReuseTodo != "" {
				takeCtx = context.WithValue(ctx, ownerBackendTodoKey{}, task.ReuseTodo)
			}
			if err := s.takeOver(takeCtx, p.Conversation, task, false); err != nil {
				return nil, planInvalid{fmt.Errorf("task %d: %w", i+1, err)}
			}
		}
		if task.Continues != "" && task.HandoffOperationID != "" {
			if strings.TrimSpace(task.Permission) == "plan" {
				task.Readonly = true
			}
			if strings.TrimSpace(task.Permission) != "" || task.Readonly {
				task.preservePermission = true
			}
		}
		p.Tasks[i].normalizeReadonlyPermission(readonlyModeOf(s.settings(ctx)))
		p.Tasks[i].Machine = strings.TrimSpace(p.Tasks[i].Machine)
		if err := validatePlacementForceReason(&p.Tasks[i]); err != nil {
			return nil, planInvalid{err}
		}
		if err := s.normalizePlacementConstraints(ctx, &p.Tasks[i]); err != nil {
			return nil, planInvalid{err}
		}
		if err := p.Tasks[i].normalizeMachinePolicy(); err != nil {
			return nil, planInvalid{err}
		}
		if p.Tasks[i].Machine == "" && (p.Tasks[i].backendWorkspace() || p.Tasks[i].containerWorkspace()) {
			return nil, planInvalid{errors.New("workspace.backend and workspace.container require an explicit machine")}
		}
		if err := models.CheckModelID(p.Tasks[i].Model); err != nil { // typed on the card (#1644): refused before anything starts
			return nil, planInvalid{err}
		}
		if err := p.Tasks[i].ModelAliases.Validate(); err != nil {
			return nil, planInvalid{err}
		}
		if p.Tasks[i].AgyMode != nil {
			v := strings.TrimSpace(*p.Tasks[i].AgyMode)
			if !agentprompt.ValidAgyMode(v) {
				return nil, planInvalid{fmt.Errorf("agy_mode %q must be empty, %q, %q or %q", *p.Tasks[i].AgyMode, agentprompt.AgyModeBoost, agentprompt.AgyModeGoal, agentprompt.AgyModeTeamwork)}
			}
			if v != "" {
				if origin, guest := s.taskOriginAndGuestFor(ctx, &p.Tasks[i], p.Conversation); guest || origin == OriginInbox {
					return nil, planInvalid{fmt.Errorf("agy_mode is not allowed in %s conversations", agyRestrictionLabel(origin, guest))}
				}
			}
			p.Tasks[i].AgyMode = &v
		}
		preview := p.Tasks[i]
		draftIn := assistantwire.LaunchDraftInput{
			Machine: preview.Machine, Pool: preview.Pool, Workdir: preview.Cwd, Host: preview.Host, Preset: preview.Tier,
			Runtime: preview.Runtime, Channel: preview.Channel, Launcher: preview.Launcher,
			Model: preview.Model, Effort: preview.Effort, Speed: preview.Speed,
			Capability: preview.Capability, LegacyPermissionMode: preview.Permission,
			ReadonlyWork: preview.Readonly, Todo: preview.TodoID,
		}
		if err := s.models().PreflightTaskDraft(ctx, models.LaunchResolveReq{Draft: draftIn, Lang: s.lang(ctx), Space: s.taskDispatchSpace(ctx, task.Supervisor)}); err != nil {
			return nil, planInvalid{err}
		}
		if p.Tasks[i].Machine != "" {
			if !s.placeTask(ctx, &p.Tasks[i]) {
				return nil, i18n.Err("assistant-tasks.task_no_machine", i18n.Args{"task": p.Tasks[i].Title, "machine": strconv.Quote(p.Tasks[i].Machine)})
			}
			needPreResolve := proto.FasterSpeed(strings.TrimSpace(task.Speed)) || strings.TrimSpace(task.Tier) != "" || task.Continues != ""
			if (needPreResolve || ownerStarts(ctx) || preview.Resolved == nil) && (task.TodoID == "" || !s.taskStartOnWay(task.TodoID)) {
				resolved, _, _, _, rerr := s.resolvePlanTask(ctx, &preview, launchadapt.DraftFromTaskPlan, nil)
				if rerr == nil && needPreResolve {
					preview.Launcher = cmp.Or(resolved.LegacyLauncher, resolved.Runtime)
					p.Tasks[i].Resolved = preview.Resolved
				} else if rerr != nil && (models.IsEffortRefusal(rerr) || proto.FasterSpeed(strings.TrimSpace(task.Speed))) {
					return nil, planInvalid{rerr}
				}
			}
		}
		p.Tasks[i].Permission = strings.TrimSpace(p.Tasks[i].Permission)
		if task.Continues != "" {
			if prevTodo, ok := s.todoNow(task.Continues); ok {
				resolvedLauncher := cmp.Or(task.Launcher, preview.Launcher)
				providerSwitch := s.isProviderSwitchContinuation(ctx, prevTodo, task.Machine, resolvedLauncher) || task.HandoffOperationID != ""
				if providerSwitch && dispatchcap.ReadonlyIntent(task.Readonly, task.Permission, task.Capability) {
					task.Readonly = true
				}
				if err := s.checkContinuationBlockers(ctx, prevTodo, task.Machine, task.Permission, task.Readonly, providerSwitch, task.ReadonlyOwnerApproved); err != nil {
					return nil, planInvalid{fmt.Errorf("task %d: %w", i+1, err)}
				}
				if providerSwitch && task.HandoffOperationID == "" {
					task.HandoffOperationID = "op_" + randomHex(12)
				}
			}
		}
		task.RequestGate = s.planRequestGate(*task)
		if task.RequestGate != "" {
			if !ownerStarts(ctx) {
				return nil, planInvalid{i18n.Err("assistant-tasks.request_owner_start")}
			}
			if task.Continues != "" {
				return nil, planInvalid{i18n.Err("assistant-tasks.request_new_plan")}
			}
			if task.ReuseTodo != "" && !task.pieceEdit().empty() {
				return nil, planInvalid{i18n.Err("assistant-tasks.request_edit_piece")}
			}
			if err := s.planPieces(task); err != nil {
				return nil, planInvalid{err}
			}
		}
		if err := s.normalizeDispatchWorkspace(ctx, "", p.Conversation, task); err != nil {
			return nil, planInvalid{err}
		}
		if strings.TrimSpace(task.Cwd) == "" && !task.backendWorkspace() && !s.canInferContainerWorkspace(ctx, *task) && !task.scratchWorkspace() && !task.spaceWorkspace() {
			return nil, planInvalid{errors.New("title, prompt and cwd are required")}
		}
		if p.Tasks[i].Machine != "" {
			if err := s.resolveTaskWorkspace(ctx, &p.Tasks[i]); err != nil {
				return nil, planInvalid{err}
			}
			s.resolveTaskRepo(ctx, &p.Tasks[i]) // where it runs after the card's edits (its workspace, not the plan's cwd)
		} else if p.Tasks[i].ReservedTodoID == "" {
			p.Tasks[i].ReservedTodoID = firstNonEmpty(p.Tasks[i].ReuseTodo, p.Tasks[i].TodoID, "todo_"+randomHex(8))
		}
		if task.Continues != "" && task.Brief == nil {
			// Cards saved before briefs must bind the current scope before they can start.
			if err := s.planBriefs(ctx, "", p.Conversation, p.Tasks[i:i+1]); err != nil {
				return nil, planInvalid{err}
			}
		}
		if err := s.checkContinuationScope(task); err != nil {
			return nil, planInvalid{err}
		}
		if supervisors[i], err = s.planTaskSupervisor(ctx, p.Conversation, *task); err != nil {
			return nil, err
		}
	}
	// Waiting cards may have changed, or gained a conflicting association, since planning.
	if repoConflicts, _, repoErr := s.checkPlanRepositoryDuplicatesAll(ctx, p.Tasks, opts.excluded, s.modelLedOrchestration(ctx)); repoErr != nil {
		return nil, planInvalid{repoErr}
	} else if len(repoConflicts) > 0 {
		return nil, planInvalid{&planOverlapConflictsError{
			plan:      s.planWithSpace(ctx, p),
			conflicts: repoConflicts,
		}}
	}
	// Recheck every explicit target before the plan changes state or any to-do/session is created.
	for i := range p.Tasks {
		if opts.excluded[i] || p.Tasks[i].Skipped {
			continue
		}
		if err := s.enforcePlacementMachineVerdict(ctx, &p.Tasks[i], p.Tasks[i].Machine, true); err != nil {
			return nil, err
		}
	}
	for i := range p.Tasks {
		if opts.excluded[i] || p.Tasks[i].Skipped {
			continue
		}
		p.Tasks[i].OwnerStarted = ownerStarts(ctx)
		if irreversible {
			continue
		}
		p.Tasks[i].rememberKind = remember
		if schedule.ScheduleGrants(ctx) && ownerStarts(ctx) && p.Tasks[i].Schedule != "" && !p.Tasks[i].Readonly && !s.selfPolicy(ctx, p.Conversation).ConfirmOutbound {
			p.Tasks[i].grantSchedule = p.Tasks[i].Schedule
		}
	}
	var ok bool
	if automatic != nil && automatic.checkStanding {
		for attempt := 0; attempt < 2; attempt++ {
			blocked, curRev := standingRevocationBlocksAutoStart(ctx, s, p.Tasks)
			if blocked {
				if from == planOpen && !automatic.worker {
					persistOpenPlanStandingConfirmedScopes(ctx, s, id, p.Tasks)
				}
				return nil, planInvalid{errStandingRequiresCard}
			}
			p.State = planStarted
			ok, err = s.movePlanWithStandingRevision(ctx, p, from, retryVersion, curRev)
			if errors.Is(err, db.ErrSettingRevisionConflict) {
				p.State = from
				if attempt == 0 {
					continue
				}
				return nil, planInvalid{errStandingRequiresCard}
			}
			break
		}
	} else if resume { // claim the deferred tasks over the plan's current save: its started tasks keep moving
		ok, err = s.saveAdmittedTasks(ctx, p, opts, reviewed)
	} else {
		p.State = planStarted
		ok, err = s.movePlanVersion(ctx, p, from, retryVersion)
	}
	if err != nil {
		return nil, err
	}
	if !ok {
		if ownerStarts(ctx) {
			current, err := s.loadPlan(ctx, id)
			if err != nil {
				return nil, err
			}
			if current.State == planStarted {
				return current, nil
			}
		}
		return nil, errPlanNotOpen
	}
	s.clearPlanOverlapCache(p.ID)
	admitted = true
	planOwners := map[string]Todo{}
	planQueuedKeys := map[string]bool{}
	pendingPlacementBatchSize := 0
	for i := range p.Tasks {
		if !opts.excluded[i] && !p.Tasks[i].Skipped && p.Tasks[i].Machine == "" && p.Tasks[i].RequestGate == "" {
			pendingPlacementBatchSize++
		}
	}
	pendingPlacementBatchIdx := 0
	var createdTodos []Todo
	for i := range p.Tasks {
		t := &p.Tasks[i]
		if opts.excluded[i] || t.Skipped {
			continue
		}
		s.refreshSoftInbox(ctx, t)
		if t.InboxNotice != "" {
			if _, err := s.appendFeedOnce(ctx, p.ID+fmt.Sprintf("-inbox-%d", i), p.Conversation, feedNotice, p.ID, noticeBody{Text: i18n.T(s.lang(ctx), "assistant-tasks.inbox_link_removed")}); err != nil {
				s.logf("Inbox link notice: %v", err)
			}
		}
		if err := s.checkPlannedInbox(ctx, p.Conversation, *t); err != nil {
			t.Error = err.Error()
			continue
		}
		var todo Todo
		createdWithBlockers := false
		if t.ReuseTodo != "" {
			// The todo is already there with its own title, notes and task card in the conversation's feed (a Lark topic
			// opened it): the task runs on it, and nothing is made or shown twice.
			takeCtx := ctx
			if ownerStarts(ctx) && t.ProposalDigest != "" {
				takeCtx = context.WithValue(ctx, ownerBackendTodoKey{}, t.ReuseTodo)
			}
			t.startPlanCreatedAt = p.CreatedAt
			t.startAllowOverlap = ownerStarts(ctx) && slices.Contains(opts.allowOverlapIndices, i)
			todo, err = s.takeTodoForTask(takeCtx, p.ID, p.Conversation, t)
			if err != nil {
				t.Error = err.Error()
				s.rejectPlannedHandoff(ctx, t, err)
				continue
			}
			s.applyTaskDispatchDefaults(ctx, p.Conversation, supervisors[i], t, &todo)
			var edit db.TodoEdit
			if origin := cmp.Or(p.Conversation, supervisors[i]); todo.Origin == "" && origin != "" {
				edit.Origin = &origin
			}
			if t.Project != "" && todo.Project != t.Project {
				edit.Project = &t.Project
			}
			if t.Audience != "" && todo.Audience != t.Audience {
				edit.Audience = &t.Audience
			}
			if t.DirectionID != "" && todo.DirectionID != t.DirectionID {
				edit.DirectionID = &t.DirectionID
			}
			if edit.Origin != nil || edit.Project != nil || edit.Audience != nil || edit.DirectionID != nil {
				if updated, err := s.editTodo(ctx, todo.ID, edit); err != nil {
					s.logf("task %s: dispatch metadata: %v", todo.ID, err)
				} else {
					todo = updated
				}
			}
		} else {
			s.applyTaskDispatchDefaults(ctx, p.Conversation, supervisors[i], t, nil)
			title, retitle := s.taskTitle(ctx, t.Title, t.Prompt) // the assistant's own title stays when it is a real one
			if t.InboxItem != "" {
				s.tasks.mu.Lock()
				s.tasks.reusing[t.ReservedTodoID] = true
				s.tasks.mu.Unlock()
			}
			row := s.newTaskTodoRow(ctx, t.ReservedTodoID, title, t.Prompt, p.Conversation, p.ID, t.Project, t.InboxItem, t.Audience, t.DirectionID)
			row.OwnerRequested = t.OwnerRequestedVerified
			blockers := s.approvedTaskBlockerBindings(ctx, *t)
			createdWithBlockers = blockers.needed(t.After)
			if createdWithBlockers {
				row.PartOf, row.After = t.PartOf, t.After
			}
			if t.containerWorkspace() && len(t.Workspace.Container.SelectedRepoIDs) > 0 {
				todo, err = s.insertTaskTodoWithRepositories(ctx, row, t.Workspace.Container.SelectedRepoIDs, blockers)
			} else {
				todo, err = s.insertTaskTodo(ctx, row, nil, blockers)
			}
			if err != nil {
				if t.InboxItem != "" {
					s.releaseTakenTodo(t.ReservedTodoID)
				}
				t.Error = err.Error()
				continue
			}
			if retitle {
				s.nameTodoLater(ctx, todo.ID, title, t.Prompt)
			}
		}
		if keep, err := s.linkPlannedInbox(ctx, p.Conversation, *t, todo); err != nil {
			t.Error = err.Error()
			if keep {
				t.TodoID = todo.ID
			}
			if t.ReuseTodo != "" {
				s.releaseTakenTodo(t.ReuseTodo)
			} else {
				if !keep {
					if err := s.deleteTodo(ctx, todo.ID); err != nil {
						s.logf("task %s: undo Inbox admission: %v", todo.ID, err)
					}
				}
				s.releaseTakenTodo(todo.ID)
			}
			continue
		}
		if !createdWithBlockers {
			todo, err = s.startPieces(ctx, *t, todo)
			if err != nil {
				t.Error = err.Error()
				s.releaseTakenTodo(t.ReuseTodo)
				continue
			}
		}
		t.TodoID = todo.ID
		t.TodoWriteSeq = s.trevision.writes.Load()
		// A plan that asked for a collaboration-role pipeline creates its durable document as part of the same start.
		// A newly launched Stage 0 uses that stage's prompt, runtime and model as the Agent's first message; a reused,
		// already linked to-do gets the prompt through the production dispatch path.
		readonly, reviewedStage := opts.pipelineReadonly[i]
		if !reviewedStage {
			readonly = dispatchcap.ReadonlyIntent(t.Readonly, t.Permission, t.Capability)
		}
		if spec, enabled := rolepipeline.StartRequest(t.RolePipeline, s.collaborationRoles(ctx), readonly); enabled && s.rolePipelineOn(ctx) {
			var saved *assistantwire.RolePipeline
			if t.ReuseTodo == "" || len(spec.Stages) > 0 && spec.Stages[0].PersonalAgent != nil {
				saved, err = s.createRolePipelineDocument(ctx, todo, spec, time.Now())
			} else {
				saved, err = s.createRolePipeline(ctx, todo, spec, time.Now())
			}
			if err != nil {
				t.Error = err.Error()
				s.logf("task %s: create its collaboration pipeline: %v", todo.ID, err)
				held := t.ReuseTodo
				if held == "" && t.InboxItem != "" {
					held = todo.ID
				}
				s.releaseTakenTodo(held)
				continue
			}
			if t.ReuseTodo == "" && saved != nil && len(saved.Stages) > 0 {
				stage := saved.Stages[0]
				if stage.PersonalAgent == nil {
					s.prepareRolePlanStart(ctx, t, stage, rolepipeline.StageMessage(saved, 0, string(s.lang(ctx)), t.Title, t.Prompt))
				}
			}
		}
		if t.RequestGate != "" {
			// Persist the approved edges, including edges inherited from a reused to-do.
			t.After = cleanIDs(slices.Concat(t.After, todo.After))
			t.Queue = s.prerequisiteQueue(ctx, *t, s.requestBlockers(ctx, *t))
		} else if t.Machine == "" {
			q := s.pendingPlacementQueueEntry(ctx, p.ID, pendingPlacementBatchSize, pendingPlacementBatchIdx, s.placementNow())
			pendingPlacementBatchIdx++
			t.Queue = &q
		}
		if t.Queue == nil && t.Workspace != nil && t.Workspace.Mode == workspaceExisting && (!t.WorkspaceInferred || t.Workspace.Queue) && t.WorkspaceResolved != nil {
			effMachine := s.effectiveBoardMachine(t.Machine)
			wsPath := t.WorkspaceResolved.Path
			wsKey := effMachine + "\x00" + s.taskDirKey(ctx, t.Machine)(wsPath)
			owner := s.taskWorkspaceOwner(ctx, t.Machine, wsPath, t.TodoID)
			if owner == nil {
				if prev, ok := planOwners[wsKey]; ok {
					cp := prev
					owner = &cp
				}
			}
			if owner != nil && s.shouldQueueExistingWorkspace(ctx, *t, owner) {
				q := s.workspaceQueueEntry(ctx, effMachine, wsPath, owner.ID, owner.Title, false, nil)
				t.Queue = &q
				planQueuedKeys[wsKey] = true
			} else if owner == nil {
				planOwners[wsKey] = Todo{ID: todo.ID, Title: todo.Title}
			}
		}
		if t.Queue == nil {
			readiness, err := s.taskTodoReadiness(ctx, todo, *t)
			if err != nil {
				s.logf("task %s: approved start: read prerequisites: %v", todo.ID, err)
			}
			if err != nil || !readiness.ready() {
				t.Queue = s.blockerWaitQueue(ctx, readiness.refs())
			}
		}
		if t.Queue != nil {
			t.Placement = queuedPlacement(*t, t.Queue)
		}
		s.briefStarted(ctx, p, t, todo) // what was asked, kept from now on (task_brief_plan.go)
		// The planning lead owns its task from the first dispatch; main owns its own plans. A task leader's worker
		// keeps its leader Agent through supervisors[i].
		if sup := supervisors[i]; sup != "" {
			if t.Parent == "" && t.ReuseTodo == "" && sup != p.Conversation {
				s.taskCard(ctx, sup, todo.ID, "")
			}
			if err := s.supervisePlanTask(ctx, todo.ID, sup, t); err != nil {
				s.failPlanSupervision(ctx, todo, t, err)
				continue
			}
			todo = s.applyPlanTaskDue(ctx, todo, t, time.Now()) // every supervised task has a deadline (plan_due.go)
		}
		if err := s.queuePlanTodo(ctx, t); err != nil {
			t.Error = err.Error()
			s.releaseTakenTodo(firstNonEmpty(t.ReuseTodo, t.TodoID))
			continue
		}
		createdTodos = append(createdTodos, todo)
		if t.Parent != "" { // a task leader's worker: supervised by its leader's agent, with no conversation to show a card in
			continue
		}
		if t.ReuseTodo != "" {
			continue
		}
		if _, err := s.appendFeed(ctx, p.Conversation, feedTask, todo.ID, nil); err != nil {
			s.logf("task %s: feed: %v", todo.ID, err)
		}
	}
	if saved, err := s.saveAdmittedTasks(ctx, p, opts, nil); err != nil || !saved { // keep the todo ids
		err = cmp.Or(err, errPlanNotOpen)
		s.logf("plan %s: %v", p.ID, err)
		if len(opts.excluded) > 0 || slices.ContainsFunc(p.Tasks, func(task PlanTask) bool { return task.RequestGate != "" || task.HandoffID != "" }) {
			for i := range p.Tasks {
				if opts.excluded[i] || p.Tasks[i].Skipped {
					continue
				}
				task := &p.Tasks[i]
				if task.Error == "" {
					s.rejectPlannedHandoff(ctx, task, err)
				}
				s.releaseTakenTodo(firstNonEmpty(task.ReuseTodo, task.TodoID))
			}
			return nil, err
		}
	} else {
		s.signalPlannedWriteConflicts(ctx, p)
	}
	s.broadcastEvent(ctx, assistantwire.TaskPlanEvent[*TaskPlan]{Type: assistantwire.TaskPlanChanged, Plan: s.planWithSpace(ctx, p)})
	s.issuePlanShareGrants(ctx, p, ownerStarts(ctx) && automatic == nil, opts.excluded)
	for i := range p.Tasks {
		task := p.Tasks[i]
		if opts.excluded[i] || task.Skipped || task.TodoID == "" || task.Error != "" || task.Queue != nil || task.Workspace == nil ||
			task.Workspace.Mode != workspaceExisting || (task.WorkspaceInferred && !task.Workspace.Queue) || task.WorkspaceResolved == nil {
			continue
		}
		effMachine := s.effectiveBoardMachine(task.Machine)
		wsKey := effMachine + "\x00" + s.taskDirKey(ctx, task.Machine)(task.WorkspaceResolved.Path)
		if planQueuedKeys[wsKey] {
			s.preclaimWorkspace(ctx, effMachine, task.WorkspaceResolved.Path, task.TodoID)
		}
	}
	var queuedRecheck []workspaceTarget
	for i := range p.Tasks {
		if task := p.Tasks[i]; !opts.excluded[i] && !task.Skipped && task.TodoID != "" && task.Error == "" {
			held := task.ReuseTodo
			if held == "" && task.InboxItem != "" {
				held = task.TodoID
			}
			if task.Queue != nil && task.Placement != nil {
				s.savePlacement(ctx, task.Placement)
			}
			if task.Queue != nil && task.Queue.Key == pendingPlacementQueueKey {
				s.releaseTakenTodo(held)
				batchSize := pendingPlacementBatchSize
				if task.Queue.Placement != nil && task.Queue.Placement.BatchSize > 0 {
					batchSize = task.Queue.Placement.BatchSize
				}
				s.onPendingPlacementEnqueued(ctx, p.ID, task.TodoID, batchSize)
				continue
			}
			if task.Queue != nil && task.Queue.Key == blockerWaitQueueKey {
				s.releaseTakenTodo(held)
				continue
			}
			if task.Queue != nil && task.Queue.Key == workspaceQueueKey && task.Queue.Workspace != nil {
				s.releaseTakenTodo(held)
				queuedRecheck = append(queuedRecheck, workspaceTarget{machine: task.Queue.Workspace.Machine, path: task.Queue.Workspace.Path})
				continue
			}
			if opts.shareDelegation != nil && task.Queue == nil && task.Continues == "" && task.ReuseTodo == "" {
				req := *opts.shareDelegation
				task.shareDelegation = &req
			}
			s.startPlanTaskAsync(p.ID, p.Conversation, i, task, false, func() { s.releaseTakenTodo(held) })
		}
	}
	for _, target := range queuedRecheck {
		s.drainWorkspaceQueue(ctx, target.machine, target.path)
	}
	for _, created := range createdTodos {
		s.reconcileOpenPlansForTodo(ctx, created)
	}
	s.scheduleOpenPlanSuspectedRefresh(p.Conversation)
	return p, nil
}

// recordAutomaticStartFailure settles an attempt before it creates any to-do. Keep the result on the plan so clients
// can show the normal failed handoff and reconnecting clients see the same outcome.
func (s *Service) recordAutomaticStartFailure(ctx context.Context, plan *TaskPlan, previous *time.Time, cause error) {
	if errors.Is(cause, errPlanNotOpen) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	if plan.directWorkerPlan() {
		// Admission may have committed even when its caller saw cancellation.
		// Re-read on a fresh deadline and only decide the exact saved draft.
		current, err := s.loadPlan(ctx, plan.ID)
		if err != nil || current.State != planOpen || current.Conversation != plan.Conversation || len(current.Tasks) != len(plan.Tasks) ||
			!current.UpdatedAt.Truncate(time.Microsecond).Equal(plan.UpdatedAt.Truncate(time.Microsecond)) {
			return
		}
		if slices.ContainsFunc(current.Tasks, func(t PlanTask) bool {
			return t.TodoID != "" || t.StartOpID != "" || t.LaunchClaimID != "" || t.startAttempt != nil || t.Queue != nil || t.run != nil
		}) {
			return
		}
		version := current.UpdatedAt
		plan, previous = current, &version
	}
	from := plan.State
	plan.State = planStarted
	reason := automaticStartFailureText(s.lang(ctx), cause)
	for i := range plan.Tasks {
		plan.Tasks[i].Error = reason
		plan.Tasks[i].automaticStartFailed = true
	}
	if moved, err := s.movePlanVersion(ctx, plan, from, previous); err != nil {
		s.logf("plan %s: record automatic start failure: %v", plan.ID, err)
	} else if moved {
		s.publishTaskPlan(ctx, plan)
	}
}

func automaticStartFailureText(lang i18n.Lang, err error) string {
	var invalid planInvalid
	if errors.As(err, &invalid) {
		err = invalid.error
	}
	var overlap dispatchOverlap
	var message *i18n.Message
	switch {
	case errors.As(err, &overlap):
		return i18n.T(lang, "assistant-tasks.automatic_start_overlap")
	case errors.Is(err, context.DeadlineExceeded):
		return i18n.T(lang, "assistant-tasks.automatic_start_timeout")
	case errors.As(err, &message) && len(message.Args) == 0:
		return message.Text(lang)
	case invalid.error != nil:
		return i18n.T(lang, "assistant-tasks.automatic_start_invalid")
	default:
		return i18n.T(lang, "assistant-tasks.automatic_start_unavailable")
	}
}

// applyTaskDispatchDefaults fills in the task direction and audience from its supervisor and origin.
func (s *Service) applyTaskDispatchDefaults(ctx context.Context, conversation, supervisor string, t *PlanTask, existing *Todo) {
	effSup := cmp.Or(supervisor, t.Supervisor, conversation)
	seat, isLeaderSup := s.activeSupervisor(ctx, effSup)
	if t.DirectionID == "" && (existing == nil || existing.DirectionID == "") && seat.IsDirection() {
		t.DirectionID = effSup
	}
	subtask := t.PartOf != "" || t.Parent != "" || existing != nil && existing.PartOf != ""
	if t.Audience == "" && (existing == nil || existing.Audience == "") && (isLeaderSup || (!t.UserRequested && !t.OwnerDelivery) || subtask) {
		t.Audience = db.AudienceAutonomous
	}
}

// failPlanSupervision closes a prepared card whose required ledger could not be stored. Keeping TodoID preserves the
// visible failed-start link; Error keeps the async dispatcher from starting an unsupervised Agent.
func (s *Service) failPlanSupervision(ctx context.Context, todo Todo, t *PlanTask, cause error) {
	reason := clip(oneLine(fmt.Sprintf("record supervision: %v", cause)), 200)
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	if err := s.failTodo(fctx, todo.ID, reason); err != nil {
		s.logf("task %s: fail after supervision error: %v", todo.ID, err)
	}
	t.Error = reason
	// No async start body will run, so release every claim that body would have released.
	held := t.ReuseTodo
	if held == "" && t.InboxItem != "" {
		held = todo.ID
	}
	s.releaseTakenTodo(held)
	s.releaseTaskWorkspace(todo.ID)
	if t.admissionRelease != nil {
		t.admissionRelease()
		t.admissionRelease = nil
	}
}

// supervisePlanTask keeps a continuation's ledger in step with its brief even
// if the scope changed between accepting the card and preparing dispatch.
func (s *Service) supervisePlanTask(ctx context.Context, id, supervisor string, t *PlanTask) error {
	_, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		if v.assigned() {
			supervisor = v.Supervisor // a transfer that won before this write stays authoritative
		} else if s.supervisionRoleOf(ctx, supervisor).IsLeader() || s.liveSideSupervisor(ctx, supervisor) {
			v.SupervisorSource = "plan"
		}
		if t.MultiIssueReport {
			v.Investigation = cmp.Or(v.Investigation, &investigationFindings{})
			v.Investigation.Required = true
		}
		if t.Continues == "" {
			v.Supervisor, v.DoneWhen, v.ExpectMinutes = supervisor, cleanDoneWhen(t.DoneWhen), t.ExpectMinutes
			return true
		}
		brief, ok := s.briefOfTodo(t.Continues)
		if !ok {
			return false
		}
		v.Supervisor, v.DoneWhen, v.ExpectMinutes = supervisor, cleanDoneWhen(brief.Criteria), brief.ExpectMinutes
		return true
	})
	if err != nil {
		s.logf("task %s: supervision: %v", id, err)
	}
	return err
}

// notReusable is the refusal of a todo_id: it says why, so the assistant can plan again without it.
func notReusable(id, why string) error {
	return fmt.Errorf("todo_id %s cannot be used: %s (leave todo_id out and the task gets a todo of its own)", id, why)
}

func (s *Service) taskTodoForConversation(ctx context.Context, conversation, id string) (Todo, error) {
	t, ok, err := s.todo(ctx, id)
	if err != nil {
		return Todo{}, err
	}
	if !ok {
		return Todo{}, notReusable(id, "there is no such todo")
	}
	if conversation != "" && (t.Origin == conversation || supervisorOf(t) == conversation ||
		(supervisorOf(t) == "" && t.DirectionID == conversation && s.supervisionRoleOf(ctx, conversation).IsLeader())) {
		return t, nil
	}
	return Todo{}, tododir.TaskTodoRefusal(id, s.todoHolderPhrase(ctx, t))
}

func (s *Service) conversationPhrase(ctx context.Context, id string) string {
	_, _, leaderRef := parseLeaderRef(id)
	return tododir.ConversationPhrase(id, s.isMain(ctx, id), s.supervisionRoleOf(ctx, id).IsLeader(), leaderRef)
}

func (s *Service) todoHolderPhrase(ctx context.Context, t Todo) string {
	return tododir.HolderPhrase(supervisorOf(t), t.DirectionID, t.Origin,
		func(id string) bool { return s.supervisionRoleOf(ctx, id).IsLeader() },
		func(id string) string { return s.conversationPhrase(ctx, id) })
}

// reusableTodo says whether a plan from conversation may run on todo id: same conversation, not closed for good
// (a failed start is retried), no pending request/workspace/placement start or remedy, no live Agent or unresolved
// start, and no other plan taking it. A stopped linked Agent is returned for release; an unreachable computer counts
// as working. When taking, the caller already holds the plan and start claims.
func (s *Service) reusableTodo(ctx context.Context, conversation, id string, taking bool) (stopped []TodoAgent, err error) {
	t, err := s.taskTodoForConversation(ctx, conversation, id)
	if err != nil && ownerStarts(ctx) && ctx.Value(ownerBackendTodoKey{}) == id {
		// The owner route authorized this exact manual to-do.
		if manual, ok := s.todoNow(id); ok && manual.Origin == "" && supervisorOf(manual) == "" {
			t, err = manual, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if t.closedForGood() {
		return nil, notReusable(id, "it is already done")
	}
	if s.requestStartPending(ctx, t) {
		return nil, notReusable(id, "an approved start for this request piece is already waiting or its launch is unconfirmed")
	}
	if s.workspaceQueuePending(ctx, t) {
		return nil, notReusable(id, "a start for this to-do is already queued for its workspace")
	}
	if s.pendingPlacementPending(ctx, t) {
		return nil, notReusable(id, "a start for this to-do is already queued for automatic machine placement")
	}
	if t.Origin != "" && !todoHasActiveAgent(t) {
		p, i, err := s.currentPlanAssignment(ctx, t)
		if err != nil && !errors.Is(err, errTaskNotInPlan) {
			return nil, err
		}
		if err == nil && (p.Tasks[i].reconnectQueued() || p.Tasks[i].startAttempt != nil) {
			return nil, notReusable(id, "this to-do already has an unresolved Agent start: use task_retry")
		}
	}
	if s.startRemedying(ctx, t) {
		return nil, notReusable(id, "its start is being remedied in the tab its computer keeps: use task_retry")
	}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		if !s.todoAgentStopped(ctx, a) {
			return nil, notReusable(id, "an agent is already working on it")
		}
		stopped = append(stopped, a)
	}
	if !taking {
		s.tasks.mu.Lock()
		busy, starting := s.tasks.reusing[id], s.tasks.retrying[id] != nil
		s.tasks.mu.Unlock()
		if busy {
			return nil, notReusable(id, "another plan is starting an agent on it")
		}
		if starting {
			return nil, notReusable(id, errStartingAgain)
		}
	}
	return stopped, nil
}

// errStartingAgain is why a to-do whose agent is starting again (a Retry, task_retry, a new agent after stopped
// ones, another plan taking it over: tasksState.retrying) is not taken by a plan.
const errStartingAgain = "its agent is starting again already (a Retry, or a new agent on it): wait for how that start ends"

// startRemedying: t's start did not come up and is being remedied in the tab its computer keeps (start_remedy.go).
// Only a supervised task's start is ever remedied, so the plans are read for those alone; a plan that can't be read
// says nothing is being remedied. task_retry's mark on a start that had failed for good keeps no tab (no until): its
// start is on its way under the start claim while it runs, and once the to-do is no longer a failed start, a mark left
// behind (its manager stopped meanwhile) remedies nothing.
func (s *Service) startRemedying(ctx context.Context, t Todo) bool {
	if t.Supervision == nil {
		return false
	}
	p, i, err := s.currentPlanAssignment(ctx, t)
	if err != nil {
		return false
	}
	r := p.Tasks[i].Start
	return r != nil && r.State == remedying && (!r.Until.IsZero() || t.failedStart())
}

// todoAgentStopped: nothing runs agent a now, so a new agent may take over its to-do: its session is listed stopped
// (switchStopped) or archived, its computer is gone from the hub, or its computer authoritatively confirms via
// session.info that no such session exists there. An unlisted session whose existence cannot be ruled out (for
// example, an aged-out Antigravity session still on disk beyond the recent list cap, an away runtime, a known
// no_transcript session, or an unreachable computer) stays fail-closed as not stopped.
func (s *Service) todoAgentStopped(ctx context.Context, a TodoAgent) bool {
	_, stopped, listed, listErr := s.todoAgentStopPresenceRow(ctx, a)
	if stopped || listed || listErr != nil {
		return stopped
	}
	return s.todoAgentConfirmedMissing(ctx, a)
}

// todoAgentStopPresence is todoAgentStopped plus listed: listed says a session list answered and some row names
// a.SessionID as its own id or one of its aliases. Aliases matter for Antigravity: while an agy-<conversation> runs
// in a terminal pane, the node lists the pane row and puts agy-<conversation> in its aliases, so matching the row id
// alone would call a live Agent absent. A listed live session therefore stays fail-closed against a contradictory
// stop answer; an id no row or alias names can still be settled by the computer's authoritative "no such session"
// stop answer.
func (s *Service) todoAgentStopPresence(ctx context.Context, a TodoAgent) (stopped, listed bool) {
	_, stopped, listed, _ = s.todoAgentStopPresenceRow(ctx, a)
	return stopped, listed
}

// todoAgentStopPresenceRow checks a's computer session list once, matching by SessionID or Aliases so an Antigravity
// conversation running in a terminal pane under a pane row is still seen as live. Any live matching row wins, and among
// live matches a terminal-backed row takes precedence so continuation never routes a terminal pane to session.close.
func (s *Service) todoAgentStopPresenceRow(ctx context.Context, a TodoAgent) (row proto.Session, stopped, listed bool, listErr error) {
	list, err := s.sessions(ctx, a.MachineID)
	if errors.Is(err, ErrNoDevice) {
		return proto.Session{}, true, false, nil
	}
	if err != nil {
		return proto.Session{}, false, false, err
	}
	live := false
	liveHasTerminal := false
	for _, c := range list {
		if !sessionNamesID(c, a.SessionID) {
			continue
		}
		cLive := !(c.Archived || switchStopped(c))
		cTerm := c.PaneID != "" || (c.Capabilities != nil && c.Capabilities.Terminal)
		if !listed {
			row = c
			listed = true
		}
		if cLive {
			if !live || (cTerm && !liveHasTerminal) {
				row = c
				liveHasTerminal = cTerm
			}
			live = true
		}
	}
	if !listed {
		return proto.Session{}, false, false, nil
	}
	return row, !live, true, nil
}

// sessionNamesID reports whether row is id or names id as another of its machine-known ids (proto.Session.Aliases).
func sessionNamesID(row proto.Session, id string) bool {
	return proto.SessionNamesID(row, id)
}

// otherTodoOwnsNamedSession reports whether an ACTIVE row id/alias the machine lists for a.SessionID is
// already the live Agent of another open to-do. It closes the agy companion-uuid vs pane-row split that
// the exact-id activeBySession guard cannot see. A list error returns false and leaves the existing
// fail-closed stop path in charge.
func (s *Service) otherTodoOwnsNamedSession(ctx context.Context, a TodoAgent, todoID string) bool {
	list, err := s.sessions(ctx, a.MachineID)
	if err != nil {
		return false
	}
	ids := map[string]struct{}{a.SessionID: {}}
	for _, c := range list {
		if !sessionNamesID(c, a.SessionID) {
			continue
		}
		ids[c.SessionID] = struct{}{}
		for _, al := range c.Aliases() {
			ids[al] = struct{}{}
		}
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for id := range ids {
		if owner := s.todos.activeBySession[[2]string{a.MachineID, id}]; owner != "" && owner != todoID {
			return true
		}
	}
	return false
}

// todoAgentConfirmedMissing probes a's computer directly via session.info to confirm that no such session exists
// there. Only an authoritative missing-session refusal (not_found with confirmed_missing=true or reason=unknown_session)
// returns true; existing/aged-out sessions, no_transcript, away runtimes, older nodes, and transport errors stay false.
func (s *Service) todoAgentConfirmedMissing(ctx context.Context, a TodoAgent) bool {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.call(cctx, a.MachineID, "session.info", map[string]any{"session_id": a.SessionID}, nil)
	return sessionConfirmedMissing(err)
}

// sessionConfirmedMissing reports whether err is a node's authoritative confirmation that a session does not exist.
func sessionConfirmedMissing(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeSessionNotFound || len(re.Data) == 0 {
		return false
	}
	var data struct {
		Reason           string `json:"reason"`
		ConfirmedMissing bool   `json:"confirmed_missing"`
	}
	if json.Unmarshal(re.Data, &data) != nil {
		return false
	}
	return data.ConfirmedMissing || data.Reason == proto.NotFoundUnknownSession
}

// agyCompanionIDRe is the Antigravity companion row id agy-<conversation-uuid> shape the node's
// agyConversationID recognizes. For this id the node's plain "invalid session id" stop answer is not
// proof the conversation is gone: a live pane normally carries it only as an alias, and when two panes
// report one conversation the node leaves that alias off both rows. Pane/worker-derived agy ids (the
// form a task links, e.g. the short agy-<8hex> worker id) are instead checked by the node's agyPaneRow,
// so the same text is an id-specific "no such live pane" answer for them.
var agyCompanionIDRe = lazyre.New(`^agy-[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// stopErrSaysSessionGone reports whether a session.stop error is the reached computer's authoritative answer that
// the target session does not exist there: the typed not_found code current nodes and runtimes return
// (sessionNotFound) for every id form, or the legacy plain "invalid session id %q" text older Persona nodes send
// for a non-standard row id they no longer know. The legacy branch is tightly bounded (review P2): a plain handler
// error crosses RPC with an EMPTY code (re.Code == "" is required), the text must name this exact session id, and
// the id must be an Antigravity pane/worker row (agy- prefix, but not the companion agy-<uuid> form the node cannot
// certify from that text alone). Other non-hex otherSession ids such as omp-w1-p2 stay fail-closed: their legacy
// text is not an id-specific gone answer this hub may forgive. Transport, timeout, offline and refusal errors are
// none of these, so a computer that cannot be reached is never read as a stopped agent.
func stopErrSaysSessionGone(err error, sessionID string) bool {
	if err == nil {
		return false
	}
	if sessionNotFound(err) {
		return true
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	if re.Code != "" || re.Message != fmt.Sprintf("invalid session id %q", sessionID) {
		return false
	}
	return legacyAgyPaneID(sessionID)
}

// legacyAgyPaneID reports whether id is an Antigravity pane/worker-derived row id: agy-prefixed but not
// the companion agy-<conversation-uuid> shape. Only this form may use the node's legacy empty-code
// invalid-id text as an authoritative gone signal.
func legacyAgyPaneID(id string) bool {
	return strings.HasPrefix(id, "agy-") && !agyCompanionIDRe.MatchString(id)
}

func (s *Service) claimTodoTakeover(id string) error {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	if s.tasks.reusing[id] {
		return notReusable(id, "another plan is starting an agent on it")
	}
	st, claimed := s.claimTaskStartLocked(id)
	if !claimed {
		return notReusable(id, errStartingAgain)
	}
	s.tasks.reusing[id], s.tasks.taking[id] = true, st
	return nil
}

// takeTodoForTask is the todo a started plan's task runs on (PlanTask.ReuseTodo), rechecked and held until its Agent
// links (releaseTakenTodo). The hold is also the to-do's start claim, so a Retry and plan takeover cannot both start
// it; stopped predecessor links are let go first so the new Agent works in a new supervision round (#10365).
func (s *Service) takeTodoForTask(ctx context.Context, planID, conversation string, task *PlanTask) (Todo, error) {
	id := task.ReuseTodo
	if err := s.claimTodoTakeover(id); err != nil {
		return Todo{}, err
	}
	if err := s.takeOver(ctx, conversation, task, false); err != nil {
		s.releaseTakenTodo(id)
		return Todo{}, err
	}
	var stopped []TodoAgent
	var err error
	if task.Continues == id {
		stopped, err = s.stopPlannedPredecessor(ctx, conversation, task)
	} else {
		stopped, err = s.reusableTodo(ctx, conversation, id, true)
	}
	if err != nil {
		s.releaseTakenTodo(id)
		return Todo{}, err
	}
	plans, err := s.planExecutionHistory(ctx)
	if err != nil {
		s.releaseTakenTodo(id)
		return Todo{}, err
	}
	var carriedSourceAt time.Time
	for _, p := range plans {
		if p.ID == planID {
			continue
		}
		for i, old := range p.Tasks {
			if old.TodoID == id {
				if task.DueSource != dueExplicit && p.CreatedAt.After(carriedSourceAt) {
					task.DueSource, carriedSourceAt = stallpolicy.CarryDueSource(old.DueSource), p.CreatedAt
				}
				if err := s.patchPlanTask(ctx, p.ID, i, func(t *PlanTask) { t.TodoID = "" }); err != nil {
					s.releaseTakenTodo(id)
					return Todo{}, err
				}
			}
		}
	}
	if err := s.releaseStoppedAgents(ctx, id, stopped); err != nil {
		s.releaseTakenTodo(id)
		return Todo{}, err
	}
	if task.Continues == id {
		if cur, ok := s.todoNow(id); !task.startAllowOverlap && ok && supersededContinuation(task.startPlanCreatedAt, cur) {
			err = notReusable(id, "it is already done")
		} else {
			err = s.reopenTodo(ctx, id)
		}
		if err != nil {
			s.releaseTakenTodo(id)
			return Todo{}, err
		}
	} else if cur, ok := s.todoNow(id); ok && cur.failedStart() {
		// A failed start taken up through todo_id is open again, its error cleared, as a Retry reopens it: the new
		// agent works on it, and it is not counted closed meanwhile (#10365). Another assistant sharing the store
		// that reopened it first is starting it again itself: not a second agent.
		_, _, reopened, err := s.reopenFailedTodo(ctx, id)
		if err == nil && !reopened {
			err = notReusable(id, errStartingAgain)
		}
		if err != nil {
			s.releaseTakenTodo(id)
			return Todo{}, err
		}
	}
	// The new Agent's work is a new round of its supervision: an earlier round's acceptance is history now (#11553).
	s.startSupervisionRound(ctx, id)
	t, _ := s.todoNow(id)
	return formatTodo(t), nil
}

// runtimeCanClose reports whether c is a non-terminal runtime session that explicitly advertises session.close.
// Terminal-backed sessions (including pi/omp inside a terminal pane) and assistant conversations never match.
func runtimeCanClose(c proto.Session) bool { return idleclose.RuntimeCanClose(c) }

// runtimeCanInterruptOnly reports whether c is a non-terminal runtime session without session.close
// (such as Antigravity Desktop, DSH, Managed Agents, or opencode TUI) whose execution is controlled by session.interrupt.
func runtimeCanInterruptOnly(c proto.Session) bool {
	return c.SourceKind == proto.SourceRuntime &&
		!c.Assistant &&
		c.PaneID == "" &&
		c.Capabilities != nil &&
		!c.Capabilities.Terminal &&
		(c.Capabilities.Close == nil || !*c.Capabilities.Close) &&
		c.Capabilities.Interrupt
}

// stopContinuedAgent stops one active predecessor Agent during a task_plan(continues=...) handoff (#16231).
// Terminal-backed Agents always use session.stop so their terminal pane stays open (#4754).
// Non-terminal runtime sessions use their declared lifecycle control: session.close when Capabilities.Close is true
// (e.g. native Antigravity companion, Paseo, Opencode companion, Grok, Orca, T3Code, Cindy, Pi Web), or
// session.interrupt when Close is unavailable and Interrupt is true while busy (e.g. Antigravity Desktop, DSH,
// Managed Agents, Opencode TUI). The legacy close fallback requires a successful list that shows no terminal
// for the session. A listed idle read-only session needs no fallback.
func (s *Service) stopContinuedAgent(ctx context.Context, a TodoAgent, sess proto.Session, listed bool, listErr error) error {
	targetID := a.SessionID
	if listed && sess.SessionID != "" && (sess.PaneID != "" || runtimeCanClose(sess) || runtimeCanInterruptOnly(sess)) {
		targetID = sess.SessionID
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	switch {
	case listErr == nil && runtimeCanClose(sess):
		return s.call(cctx, a.MachineID, "session.close", map[string]any{"session_id": targetID}, nil)
	case listed && runtimeCanInterruptOnly(sess):
		if !taskapp.RuntimeSessionBusy(sess) {
			return nil
		}
		return s.call(cctx, a.MachineID, "session.interrupt", map[string]any{"session_id": targetID}, nil)
	default:
		err := s.call(cctx, a.MachineID, deviceSessionStop, map[string]any{"session_id": targetID}, nil)
		canFallbackClose := listErr == nil &&
			!sess.Assistant &&
			sess.PaneID == "" &&
			!(listed && taskapp.UncontrollableIdleSession(sess)) &&
			(sess.Capabilities == nil || (!sess.Capabilities.Terminal && (sess.Capabilities.Close == nil || *sess.Capabilities.Close)))
		if canFallbackClose && isNoTerminalStopError(err) {
			return s.call(cctx, a.MachineID, "session.close", map[string]any{"session_id": targetID}, nil)
		}
		return err
	}
}

// stopContinuedTaskAgents is an explicit handoff, not the idle task-closure pass: stop the old process but keep its
// terminal and history. A refusal leaves the handoff failed on this to-do, with no replacement Agent.
func (s *Service) stopContinuedTaskAgents(ctx context.Context, todo Todo) ([]TodoAgent, error) {
	var stopped []TodoAgent
	for _, a := range todo.Agents {
		if !a.active() {
			continue
		}
		s.todos.mu.RLock()
		other := s.todos.activeBySession[[2]string{a.MachineID, a.SessionID}]
		s.todos.mu.RUnlock()
		if other != "" && other != todo.ID {
			// A historical link cannot authorize stopping an Agent that now belongs to another task.
			// Return only this to-do's stale link for release, not the other to-do's live link.
			// releaseStoppedAgents does not stop the process.
			stopped = append(stopped, a)
			continue
		}
		if agyCompanionIDRe.MatchString(a.SessionID) && s.otherTodoOwnsNamedSession(ctx, a, todo.ID) {
			// The exact-id guard misses the agy companion-uuid vs live pane-row alias split: the node
			// would resolve the uuid to that other to-do's pane and quit its Agent. Release only this
			// stale link without the stop, as in the exact-id cross-to-do case.
			stopped = append(stopped, a)
			continue
		}
		if _, ok := s.device(ctx, a.MachineID); !ok {
			return nil, fmt.Errorf("continues: cannot confirm agent %s/%s stopped: its computer is unavailable", a.MachineID, a.SessionID)
		}
		var sess proto.Session
		var hasSess bool
		if c, ok := s.decoratedSession(a.MachineID, a.SessionID); ok {
			sess, hasSess = c, true
		} else if c, ok := s.session(ctx, a.MachineID, a.SessionID); ok {
			sess, hasSess = c, true
		}
		liveRow, isStopped, listed, listErr := s.todoAgentStopPresenceRow(ctx, a)
		if listErr != nil {
			return nil, continuesAgentStateUnknownErr("assistant-tools.continues_agent_state_unknown", todo.ID, a.MachineID, a.SessionID, listErr)
		}
		if !hasSess {
			if listed {
				sess, hasSess = liveRow, true
			} else {
				sess = proto.Session{MachineID: a.MachineID, SessionID: a.SessionID}
			}
		}
		if s.sessionUnresolvedApproval(sess) || (listed && s.sessionUnresolvedApproval(liveRow)) {
			return nil, handoffBlockerError{
				code: "unresolved_approval",
				msg:  fmt.Sprintf("continues: agent %s/%s on to-do %s has an unresolved approval or question; resolve it first", a.MachineID, short(a.SessionID), todo.ID),
			}
		}
		// A finished, view-only Codex history row has no process control to invoke. Its
		// explicit final/idle status can settle a timed-out predecessor, but absence
		// of capabilities alone must never release live or unknown work.
		if todo.Supervision != nil && todo.Supervision.state(todo) == reviewTimedOut && listed &&
			liveRow.SourceKind == "codex_history" && !liveRow.Assistant && !liveRow.IsSubagent &&
			(liveRow.Status == proto.StatusDone || liveRow.Status == proto.StatusIdle) &&
			!taskapp.RuntimeSessionBusy(liveRow) && liveRow.PendingInteractions == 0 && liveRow.Loop == nil &&
			liveRow.PaneID == "" && liveRow.Capabilities != nil && liveRow.Capabilities.Read &&
			!liveRow.Capabilities.Send && !liveRow.Capabilities.Terminal && !liveRow.Capabilities.Interrupt &&
			(liveRow.Capabilities.Close == nil || !*liveRow.Capabilities.Close) {
			isStopped = true
		}
		// A list row that is live (listed and not stopped) contradicting the stop answer stays hard.
		// "listed but stopped" only reaches stop for the companion-uuid verification call and may be
		// reconciled by an authoritative not_found from the node.
		liveListed := listed && !isStopped
		confirmedMissing := false
		if !isStopped && !listed {
			var info struct {
				SessionID string          `json:"session_id"`
				StopCause proto.StopCause `json:"stop_cause"`
			}
			cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := s.call(cctx, a.MachineID, "session.info", map[string]any{"session_id": a.SessionID}, &info)
			cancel()
			confirmedMissing = sessionConfirmedMissing(err)
			// timed_out is written only after the original stop succeeds. Pair it with
			// the node's still-current timeout provenance: a resumed process clears that
			// mark. Snapshot absence alone is not evidence of a stopped Agent.
			timeoutStopped := err == nil && info.SessionID == a.SessionID && info.StopCause == proto.StopTimeout &&
				todo.Supervision != nil && todo.Supervision.state(todo) == reviewTimedOut &&
				!taskapp.RuntimeSessionBusy(sess) && !s.sessionUnresolvedApproval(sess) && sess.Loop == nil
			if confirmedMissing || timeoutStopped {
				s.endSessionCards(a.MachineID, a.SessionID)
				isStopped = true
			} else if s.probeUnlistedSession(ctx, a.MachineID, a.SessionID, false) != sessionPresenceMissing {
				// Absent from the hub cache without an authoritative missing confirmation on a
				// listed connection (for example, stale hub cache while node says exists:true,
				// closed listing gate, or probe error): refuse to stop or close it.
				return nil, continuesAgentStateUnknownErr("assistant-tools.continues_agent_state_unknown", todo.ID, a.MachineID, a.SessionID, nil)
			}
		}
		// For the companion agy-<uuid> form a stopped exact row can coexist with two live panes whose
		// double attribution made the node omit the alias, so presence alone cannot certify it stopped:
		// always ask the node's raw-pane authority for that form even when the list says stopped, unless
		// session.info already certified confirmed_missing (which vetoes on raw pane attribution and presence lock).
		if (!isStopped || agyCompanionIDRe.MatchString(a.SessionID)) && !confirmedMissing {
			target := sess
			if listed {
				target = liveRow
			}
			err := s.stopContinuedAgent(ctx, a, target, listed, listErr)
			switch {
			case err == nil:
				s.endSessionCards(a.MachineID, a.SessionID)
			case listed && isNoTerminalStopError(err) && taskapp.UncontrollableIdleSession(target):
				s.logf("continues: agent %s/%s on to-do %s is read-only, has no terminal or launcher control, and is idle; treating it as stopped and releasing its link",
					a.MachineID, a.SessionID, todo.ID)
				s.endSessionCards(a.MachineID, a.SessionID)
			case liveListed || !stopErrSaysSessionGone(err, a.SessionID):
				// A session the list shows live, or any uncertain/refusal error, stays fail-closed: the handoff fails
				// and a retry can reconcile it. Only an absent row plus the computer's own "no such session" answer is
				// the idempotent already-gone case (an orphaned agy worker after its companion restarted).
				return nil, fmt.Errorf("continues: cannot stop agent %s/%s on to-do %s: %w", a.MachineID, a.SessionID, todo.ID, err)
			default:
				s.logf("continues: agent %s/%s on to-do %s is no longer on its computer; letting its stale link go: %v",
					a.MachineID, a.SessionID, todo.ID, err)
				s.endSessionCards(a.MachineID, a.SessionID)
			}
		}
		stopped = append(stopped, a)
	}
	return stopped, nil
}

func isNoTerminalStopError(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "no_terminal"
}

// todoAgentReleaser is the store's letting go of one agent link (released_at only); a store without it keeps that in
// memory only.
type todoAgentReleaser interface {
	ReleaseTodoAgent(ctx context.Context, todoID, machineID, sessionID string, at time.Time) error
}

var _ todoAgentReleaser = (*db.DB)(nil)

// releaseStoppedAgents lets go of the stopped agents still linked to todo id (reusableTodo), so the agent taking it
// over is the one the to-do and its follow-up see. They stay in its history. still, when given, is asked with the
// write lock held whether what the caller decided before it still holds: nothing is released when it does not.
func (s *Service) releaseStoppedAgents(ctx context.Context, id string, stopped []TodoAgent, still ...func() bool) error {
	if len(stopped) == 0 {
		return nil
	}
	now := time.Now().UTC()
	s.todos.writing.Lock()
	if len(still) > 0 && !still[0]() {
		s.todos.writing.Unlock()
		return errTodoLinksChanged
	}
	if st, ok := s.todoDB().(todoAgentReleaser); ok {
		for _, a := range stopped {
			if err := st.ReleaseTodoAgent(ctx, id, a.MachineID, a.SessionID, now); err != nil {
				s.todos.writing.Unlock()
				return err
			}
		}
	}
	s.todos.mu.Lock()
	if t, ok := s.todos.todos[id]; ok {
		for _, a := range stopped {
			for i := range t.Agents {
				if t.Agents[i].MachineID == a.MachineID && t.Agents[i].SessionID == a.SessionID && t.Agents[i].ReleasedAt == nil {
					t.Agents[i].ReleasedAt = &now
				}
			}
			if key := [2]string{a.MachineID, a.SessionID}; s.todos.activeBySession[key] == id {
				delete(s.todos.activeBySession, key)
			}
		}
		t.UpdatedAt = now
	}
	s.todos.mu.Unlock()
	s.todos.writing.Unlock()
	s.logf("task %s: let go of %d stopped agent(s) for the agent taking it over", id, len(stopped))
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	for _, a := range stopped {
		s.drainWorkspaceQueue(ctx, a.MachineID, a.Cwd)
	}
	return nil
}

// releaseTakenTodo lets go of a todo takeTodoForTask held, and ends the start it claimed with it; id "" is nothing.
func (s *Service) releaseTakenTodo(id string) {
	if id == "" {
		return
	}
	s.tasks.mu.Lock()
	delete(s.tasks.reusing, id)
	st := s.tasks.taking[id]
	delete(s.tasks.taking, id)
	s.tasks.mu.Unlock()
	if st != nil {
		s.endTaskStart(id, st, proto.Session{})
	}
}

// taskStartTimeout bounds one start of a task's agent: a busy machine's shell can take minutes to run claude
// (node's claudeStartWait, #1396).
var taskStartTimeout = nodeproto.SessionStartSeconds * time.Second

func (t *PlanTask) planStartTimeout() time.Duration {
	repositories := 0
	if w := t.WorkspaceResolved; w != nil {
		repositories = len(w.Repositories)
	}
	if t.containerWorkspace() {
		repositories = max(repositories, len(t.Workspace.Container.SelectedRepoIDs))
	}
	if repositories == 0 && t.WorkspaceResolved == nil && t.backendOperationID() != "" {
		// Admission loads an unresolved operation's frozen repository set after the start deadline is set.
		repositories = repositorywire.MaxTaskRepositories
	}
	if repositories == 0 {
		return taskStartTimeout
	}
	return taskStartTimeout + assistantwire.BackendWorkspacePrepareTimeout(repositories) + 2*assistantwire.BackendWorkspaceRPCTimeout
}

// taskFailTimeout bounds recording a failed start (the todo, the plan, the receipt), after the start's own time.
const taskFailTimeout = 30 * time.Second

// startPlanTask starts one task's agent and links it to the task's todo. A failed start ends the task: the todo is
// done with why (so nothing shows it as going on, #1077), the plan keeps the error, and the conversation gets a
// receipt — one per task: a retry that fails again (retry) updates the error the receipt shows (clients read it off
// the todo). A task the user finished while its agent was still starting (#2954) is not a failed start: the agent
// that did start stays in the task and the close loop retires it (tasks_close.go). Use startPlanTaskAsync to
// schedule it: go startPlanTask would register too late for the manager's idle check.
func (s *Service) startPlanTask(planID, conversation string, i int, t PlanTask, retry bool) {
	s.taskStarting.Add(1)
	defer s.taskStarting.Add(-1)
	s.runPlanTaskStart(planID, conversation, i, t, retry)
}

// startPlanTaskAsync reserves the start before launching its goroutine: the request may return before the
// goroutine is scheduled, and the manager must not see that gap as idle. Keep the reservation through cleanup.
func (s *Service) startPlanTaskAsync(planID, conversation string, i int, t PlanTask, retry bool, after func()) {
	s.taskStarting.Add(1)
	go func() {
		defer s.taskStarting.Add(-1)
		s.runPlanTaskStart(planID, conversation, i, t, retry, func(PlanTask) {
			if after != nil {
				after()
			}
		})
	}()
}

// activateDeferredTaskStart attaches the Companion's MCP servers and starts its first turn through the same ordinary
// send path a later message uses. Its client_msg_id is the id session.start carried, so an uncertain answer is never
// retried into a second first turn.
func (s *Service) activateDeferredTaskStart(ctx context.Context, t *PlanTask, mid, sid string) error {
	d := t.deferredStart
	if d == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskStartTimeout)
	defer cancel()
	params := map[string]any{"session_id": sid, "text": d.text, "client_msg_id": d.clientMsgID}
	// The Companion node enforces read-only dispatch in its default mode.
	// Replaying the launcher's requested mode here would be a forbidden
	// mode switch before the first prompt (runtimeextras.BuildRuntimeSendBase).
	if t.Readonly {
		params["permission_mode"] = proto.ModeDefault
	} else if d.permissionMode != "" {
		params["permission_mode"] = d.permissionMode
	}
	if len(d.images) > 0 {
		params["images"] = d.images
	}
	return s.call(ctx, mid, DeviceSessionSend, params, nil)
}

// closeDeferredTaskStart discards a newly created ACP session that provably never got its first prompt. It stops only
// the Agent and leaves the user's terminal open. It is not used for an uncertain activation: that session may already
// be running and remains linked for recovery instead.
func (s *Service) closeDeferredTaskStart(ctx context.Context, t *PlanTask, mid, sid string) {
	if t.deferredStart == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	if err := s.call(ctx, mid, deviceSessionStop, map[string]any{"session_id": sid}, nil); err != nil {
		s.logf("task %s: close deferred Companion session %s/%s: %v", t.TodoID, mid, sid, err)
	}
}

// deferBlockedTaskStart returns a known-unsent start to a retryable queue.
func (s *Service) deferBlockedTaskStart(ctx context.Context, t PlanTask, blocked *todoStartBlocked, retry bool) {
	if blocked.err != nil {
		s.logf("task %s: defer start: read prerequisites: %v", t.TodoID, blocked.err)
	}
	q := s.blockerWaitQueue(ctx, blocked.refs)
	q.Retry = retry
	policy := queueCAS
	switch {
	case t.RequestGate != "" && t.Queue != nil:
		policy = queueOwnerStart
	case t.claimedGatewayStart():
		policy = queueQuotaStart
	}
	if t.Queue != nil && (blocked.err != nil || blocked.after && t.Queue.Workspace != nil) {
		*q = *t.Queue
		q.Claimed, q.NextAt = false, time.Now().UTC()
		if ws := t.Queue.Workspace; ws != nil && len(blocked.refs) > 0 {
			*q = s.workspaceAfterWaitEntry(ctx, ws.Machine, ws.Path, blocked.refs, t.Queue)
		}
	}
	s.replaceTaskQueue(ctx, t, q, policy)
}

type todoRunStore interface {
	ReadTodoRun(context.Context, string) (db.TodoRun, error)
	QueueTodoRun(context.Context, string, bool, *db.TodoRun) (db.TodoRun, error)
}

func (s *Service) readTodoRun(ctx context.Context, id string) (*db.TodoRun, error) {
	st, ok := s.store().(todoRunStore)
	if !ok {
		return nil, nil
	}
	run, err := st.ReadTodoRun(ctx, id)
	return &run, err
}

func (s *Service) queuePlanTodo(ctx context.Context, t *PlanTask) error {
	run, err := s.queueTodoRun(ctx, t.TodoID, t.ReuseTodo != "" && t.run == nil && !t.reconnectQueued(), t.run)
	if err == nil {
		t.run = run
	}
	return err
}

func (s *Service) queueTodoRun(ctx context.Context, id string, restart bool, expected *db.TodoRun) (*db.TodoRun, error) {
	st, ok := s.store().(todoRunStore)
	if !ok {
		return nil, nil
	}
	run, err := st.QueueTodoRun(ctx, id, restart, expected)
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// runPlanTaskStart is the shared start body; its caller owns the idle reservation through every return path.
func taskStartUnconfirmed(err error) bool {
	var lost startLinkLost
	return startResultUnknown(err) || errors.As(err, &lost) || nodeMayHaveTaken(err) || errCode(err) == "identity_conflict"
}

func (s *Service) runPlanTaskStart(planID, conversation string, i int, t PlanTask, retry bool, onDone ...func(PlanTask)) {
	t.planID, t.planIndex = planID, i
	t.startSince = time.Now().UTC()
	runOnDone := sync.OnceFunc(func() {
		for _, fn := range onDone {
			if fn != nil {
				fn(t)
			}
		}
	})
	defer runOnDone()
	ctx, cancel := context.WithTimeout(context.Background(), t.planStartTimeout())
	defer cancel()
	if t.RequestGate != "" {
		queued := t.Queue
		if !s.claimRequestStart(ctx, &t) {
			return
		}
		if now := time.Now(); queueExpired(queued, now) || s.runtimeBusyExpired(ctx, queued, now) {
			task := &TaskPlan{ID: planID, Conversation: conversation}
			s.failQueuedStart(ctx, task, i, t, queued)
			return
		}
	} else if s.planRequestGate(t) != "" {
		s.logf("task %s: prerequisites changed before dispatch; make a new plan", t.TodoID)
		s.rejectPlannedHandoff(ctx, &t, i18n.Err("assistant-tasks.request_new_plan"))
		return
	}
	if !retry {
		if err := s.checkQueuedStartDuplicate(ctx, &t); err != nil {
			var duplicate *errDuplicateQueuedStart
			if errors.As(err, &duplicate) {
				s.handleDuplicateQueuedStart(ctx, &t, duplicate)
				return
			}
		}
	}
	if err := s.queuePlanTodo(ctx, &t); err != nil {
		if errors.Is(err, db.ErrTodoStateConflict) || errors.Is(err, db.ErrTodoRunChanged) {
			if duplicateErr := s.checkQueuedStartDuplicate(ctx, &t); duplicateErr != nil {
				var duplicate *errDuplicateQueuedStart
				if errors.As(duplicateErr, &duplicate) {
					s.handleDuplicateQueuedStart(ctx, &t, duplicate)
					return
				}
			}
		}
		// A claimed gateway start is not swept again, so its entry has to go here once the store says the to-do no
		// longer waits for this start: another manager on the same database closed it or linked its Agent. The
		// refusal above comes before the start's own check (checkClaimedGatewayStart in startTaskAgent), and a
		// conflict alone can also be a write that raced this one, so the durable check decides.
		if t.Queue != nil && (errors.Is(err, db.ErrTodoRunChanged) || errors.Is(s.checkClaimedGatewayStart(ctx, t), errGatewayTaskHandled)) {
			s.replaceTaskQueue(ctx, t, nil, queueCAS)
		}
		s.logf("task %s: dispatch round: %v", t.TodoID, err)
		return
	}
	release := sync.OnceFunc(func() {
		if t.admissionRelease != nil {
			t.admissionRelease()
			t.admissionRelease = nil
		}
		s.releaseTaskWorkspace(t.TodoID)
		runOnDone()
	})
	defer release()
	restoreStage := t.Queue != nil && !t.roleInitial && t.ReuseTodo == "" && t.RolePipeline != nil && t.RolePipeline.Enabled && s.rolePipelineOn(ctx)
	if startsWithPersonalAgent(t) || restoreStage {
		p, err := s.loadRolePipeline(ctx, t.TodoID)
		todo, ok := s.todoNow(t.TodoID)
		if err != nil || p == nil || !ok || !s.rolePipelineOn(ctx) {
			return
		}
		if rolepipeline.PersonalStage(p) {
			s.dispatchRoleStage(ctx, todo, p)
			return
		}
		_, bound := rolepipeline.StageSessionFor(p, p.Current)
		if p.Delivery != nil || restoreStage && bound || p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework {
			if restoreStage && s.replaceTaskQueue(ctx, t, nil, queueCAS) && p.State == assistantwire.RolePipelineCancelled {
				if _, err := s.failTodoIf(ctx, t.TodoID, i18n.T(s.lang(ctx), "assistant-tasks.request_new_plan"), unstartedTodo, t.run); err != nil {
					s.logf("task %s: settle cancelled role start: %v", t.TodoID, err)
				}
			}
			return
		}
		if restoreStage && !startsWithPersonalAgent(t) {
			t.roleInitial, t.rolePrompt = true, rolepipeline.StageMessage(p, p.Current, string(s.lang(ctx)), t.Title, t.Prompt)
		} else {
			s.prepareRolePlanStart(ctx, &t, p.Stages[p.Current], s.roleStageMessage(ctx, todo, p, p.Current))
		}
	}
	placed, placedWhy, placedPermission := t.Machine, t.Why, t.Permission
	if t.Role == roleLeader { // legacy one-shot tool discovery may wait for this link (task_leader.go)
		s.leaderStarts.Add(1)
		defer s.leaderStarts.Add(-1)
	}
	t.Permission = strings.TrimSpace(t.Permission)
	mid, sid, err := s.startTaskAgent(ctx, &t, retry)
	waitForReconnect := func(err error) bool {
		if errors.Is(err, startfailure.ErrStillPending) && t.reconnectReplay {
			return true
		}
		if t.reconnectReplay || (!errors.Is(err, startfailure.ErrStillPending) && !s.reconnectStartError(ctx, t, err)) {
			return false
		}
		wait, stop := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
		defer stop()
		return s.parkReconnectStart(wait, t, retry)
	}
	if waitForReconnect(err) {
		return
	}
	var duplicate *errDuplicateQueuedStart
	if errors.As(err, &duplicate) {
		s.handleDuplicateQueuedStart(ctx, &t, duplicate)
		return
	}
	var holdErr *standingLaunchHoldError
	if errors.As(err, &holdErr) {
		s.createStandingHoldPlan(ctx, planID, conversation, i, t, holdErr, release)
		return
	}
	var blocked *todoStartBlocked
	var lost startLinkLost
	var quota *gatewayQuotaWaitError
	var wsWait *workspaceBusyQueueError
	if err != nil && !errors.As(err, &quota) && !errors.As(err, &wsWait) && !errors.As(err, &blocked) && !workflowbudget.IsPaused(err) && !taskapp.StopLossDrained(err) {
		s.humanSent.planGrants.Drop(t.planID, t.planIndex, t.TodoID)
	}
	if !t.reconnectReplay && !t.startWithoutReplay() && errors.As(err, &lost) && lost.back {
		// The link took the start's answer and the machine, back, does not show the agent: start it once more, with
		// a whole start's time of its own (the first may have spent its own on the dead link). Not counted against
		// the launcher (#7511).
		s.logf("task %s: start: %v; the link to %s dropped and came back without the agent; starting once more", t.TodoID, err, t.Machine)
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), t.planStartTimeout())
		defer rcancel()
		ctx = rctx
		mid, sid, err = s.startTaskAgent(ctx, &t, retry)
	} else if !t.reconnectReplay && t.startAttempt == nil && !t.startWithoutReplay() && err != nil && ctx.Err() == nil && !models.StartStalled(err) &&
		!errors.As(err, &quota) && !errors.As(err, &wsWait) && !errors.As(err, &blocked) && !workflowbudget.IsPaused(err) && !stoploss.IsBlocked(err) {
		// The machine's link dropped (a node restarting, a tunnel blinking): try once more after a moment. Any other
		// launcher failure may move a flexible task, after verifying its directory on the destination.
		// An unknown result (the wait ran out or the link dropped while the answer was out) already went through
		// adoption inside startTaskAgent: neither a blind retry nor a reroute may run, since the node can still be
		// creating that first session and either one would open a second agent (#6540).
		unknown := startResultUnknown(err)
		shouldRetry := taskapp.TransientStartErr(err) && !unknown
		if !shouldRetry && t.MachinePolicy == machineFlexible && !unknown {
			shouldRetry = s.previewHealthPlacement(ctx, &t)
		}
		if shouldRetry && (errors.Is(err, errMachineOffline) || errors.Is(err, apierr.ErrOffline)) {
			// Not sent: no connection to the machine. The retry waits a moment and then for the link to come back
			// (#7511), not only a fixed moment that a reconnect taking a minute outlasts; still down when the wait
			// ends, it fails as offline at once without reaching the machine.
			s.logf("task %s: start: %v; retrying once %s is back", t.TodoID, err, t.Machine)
			select {
			case <-time.After(s.taskStartRetry()):
			case <-ctx.Done():
			}
			if ctx.Err() == nil {
				s.waitMachineBack(ctx, t.Machine)
			}
			if ctx.Err() == nil {
				mid, sid, err = s.startTaskAgent(ctx, &t, retry)
			}
		} else if shouldRetry {
			s.logf("task %s: start: %v; retrying", t.TodoID, err)
			select {
			case <-time.After(s.taskStartRetry()):
				mid, sid, err = s.startTaskAgent(ctx, &t, retry)
			case <-ctx.Done():
			}
		}
	}
	if errors.As(err, &holdErr) {
		s.createStandingHoldPlan(ctx, planID, conversation, i, t, holdErr, release)
		return
	}
	if !t.reconnectReplay && err != nil && autoRetryableStart(err) {
		var cancels []context.CancelFunc
		ctx, mid, sid, err = s.autoRetryStart(ctx, &t, retry, mid, sid, err, &cancels)
		defer func() {
			for _, c := range cancels {
				c()
			}
		}()
	}
	if errors.As(err, &holdErr) {
		s.createStandingHoldPlan(ctx, planID, conversation, i, t, holdErr, release)
		return
	}
	mid, sid, err = s.reconcileUnconfirmedAttempt(ctx, &t, mid, sid, err)
	if errors.Is(err, startfailure.ErrAttemptSuperseded) || waitForReconnect(err) {
		return
	}
	if t.reconnectReplay && errors.Is(err, db.ErrTodoCompleted) {
		return
	}
	if errors.As(err, &duplicate) {
		s.handleDuplicateQueuedStart(ctx, &t, duplicate)
		return
	}
	if pe, ok := workflowbudget.AsPaused(err); ok && pe.IsWorkflowPaused() {
		parkBudgetPausedTask(s, ctx, planID, conversation, i, t, pe, retry)
		return
	}
	if errors.As(err, &blocked) {
		s.deferBlockedTaskStart(ctx, t, blocked, retry)
		return
	}
	if errors.As(err, &quota) {
		if saveErr := s.persistGatewayWait(ctx, t, quota.queue); saveErr != nil {
			s.logf("task %s: save gateway quota wait: %v", t.TodoID, saveErr)
			err = i18n.Err("assistant-tasks.gateway_quota_unsaved")
		} else {
			return
		}
	}
	if errors.Is(err, errGatewayTaskHandled) {
		s.replaceTaskQueue(ctx, t, nil, queueCAS)
		return
	}
	var quotaState *gatewayQueueStateError
	if errors.As(err, &quotaState) {
		s.logf("task %s: queued launch eligibility unconfirmed: %v", t.TodoID, quotaState)
		return
	}
	if s.startAttemptSuperseded(ctx, planID, i, t) {
		return
	}
	planUpdate := t
	if isAdmissionDenied(err) || errors.As(err, &wsWait) || !t.reconnectReplay && runtimeBusyRefused(err) {
		planUpdate.Placement = nil
	}
	if t.Machine != placed || t.Why != placedWhy || t.Permission != placedPermission {
		s.updatePlanTask(ctx, planID, i, planUpdate)
	} else if planUpdate.Placement != nil {
		// Recording the decision must not pin launch defaults or overwrite a workspace saved at admission.
		patchSettlementTask(s, ctx, planID, i, t, "save placement on plan", func(pt *PlanTask) {
			pt.Placement = t.Placement
		})
	}
	launched := err == nil
	linkedDone := false
	if !launched && t.Dispatch != nil {
		if t.tierChoice == nil || !t.tierChoice.QuotaBlocked {
			t.Dispatch.QuotaNote = ""
		}
		// A failed start keeps its dispatch, with the candidate's failed starts in a row, for the next try to read
		// (candidate_keep.go: three re-pick).
		patchSettlementTask(s, ctx, planID, i, t, "record dispatch", func(pt *PlanTask) {
			pt.Dispatch = t.Dispatch
		})
	}
	markLaunchedStage := func(st *todoStage) {
		st.Readonly = t.Readonly
		if t.Readonly {
			st.ReadonlyOrigin, st.ReadonlyAt = true, t.startSince.UTC()
		}
	}
	if launched {
		// The start's own context can be spent already: an unanswered start whose session was just reconciled
		// (#6540) reaches here after taskStartTimeout, and a database write on that context fails at once, which
		// would fail the task although its agent is running. The link gets its own time, like the bookkeeping below.
		linkCtx, linkCancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
		if t.roleInitial {
			if p, perr := s.loadRolePipeline(linkCtx, t.TodoID); perr == nil && p != nil && len(p.Stages) > 0 {
				stage := p.Stages[p.Current]
				launcher, model, effort := "", stage.Model, ""
				if t.Dispatch != nil {
					launcher, model, effort = t.Dispatch.Launcher, cmp.Or(t.Dispatch.Model, model), t.Dispatch.Effort
				}
				s.bindRoleStageSession(linkCtx, t.TodoID, assistantwire.RolePipelineStageSession{StageIndex: p.Current,
					MachineID: assistantwire.RolePipelineMachineID(mid), SessionID: assistantwire.RolePipelineSessionID(sid), Agent: t.startedAgent,
					Launcher: launcher, Model: model, Effort: effort, Cwd: t.Cwd, ReadOnly: stage.ReadOnly,
					Worktree: t.Workspace != nil && t.Workspace.Mode == workspaceNew}, time.Now())
			}
		}
		if t.TerminalTarget.Machine != "" {
			if saveErr := s.patchPlanTask(linkCtx, planID, i, func(pt *PlanTask) {
				if sameStartSettlement(*pt, t) && pt.CloseTabOnAccept && pt.TerminalCleanup == "" && pt.TerminalTarget.Machine == "" {
					pt.TerminalTarget = t.TerminalTarget
				}
			}); saveErr != nil {
				s.logf("task %s: record terminal identity: %v", t.TodoID, saveErr)
			}
		}
		if t.deferredStart == nil {
			// Record launch scope and stage kind before publishing the link so observers never read an empty StageKind
			// or missing read-only launch scope right after the Agent is linked (#26261).
			s.restage(linkCtx, t.TodoID, markLaunchedStage)
		}
		err = s.linkPlanAgent(linkCtx, t, mid, sid, false)
		linkCancel()
		if errors.Is(err, db.ErrStartAttemptSuperseded) || errors.Is(err, startfailure.ErrAttemptSuperseded) {
			return
		}
		if errors.Is(err, db.ErrTodoCompleted) {
			// The user tapped "Done" while the agent was starting (a busy machine takes minutes, #1396). The task stays
			// done and its agent stays in it: nothing reads failed, and the close loop still finds the agent to retire.
			retryCtx, retryCancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
			err = s.linkPlanAgent(retryCtx, t, mid, sid, true)
			retryCancel()
			if errors.Is(err, db.ErrStartAttemptSuperseded) || errors.Is(err, startfailure.ErrAttemptSuperseded) {
				return
			}
			linkedDone = err == nil
			if err != nil {
				s.logf("task %s: link to the finished task: %v", t.TodoID, err)
			}
		}
		if err == nil {
			patchSettlementTask(s, ctx, planID, i, t, "record dispatch", func(pt *PlanTask) {
				pt.Dispatch = t.Dispatch
				pt.WorkspaceError = nil
				pt.StartOpID, pt.startAttempt = "", nil
				pt.Error, pt.ErrorCode, pt.ErrorArgs, pt.RetryWith = "", "", nil, nil
				if t.Queue != nil {
					pt.Queue = nil
				}
			})
		}
	}
	if err == nil && t.deferredStart != nil {
		if linkedDone {
			// The owner finished the task while its ACP identity was being created. No first prompt is needed now.
			s.closeDeferredTaskStart(ctx, &t, mid, sid)
		} else {
			err = s.activateDeferredTaskStart(ctx, &t, mid, sid)
			if err != nil && sendUnknown(err) {
				// The role link is durable and the send may already be running. Keep it exactly as an adopted unknown start:
				// no close, failure receipt or blind second Agent; a later send uses the now-linked identity.
				s.logf("task %s: deferred Companion activation has an unknown result; keeping the linked session: %v", t.TodoID, err)
				err = nil
			}
		}
	}
	if err != nil && t.deferredStart != nil {
		// Linking failed before any prompt, or activation definitely refused it: this new ACP session is safe to reclaim.
		s.closeDeferredTaskStart(ctx, &t, mid, sid)
	}
	if err == nil {
		if t.deferredStart != nil {
			// Only an Agent actually handed out changes the latest launch scope. A saved or waiting plan must not erase
			// the read-only predecessor that a later continuation still has to answer for.
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
			s.restage(rctx, t.TodoID, markLaunchedStage)
			rcancel()
		}
		if !linkedDone {
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
			if recErr := s.RecordSupervisedTaskActive(rctx, t.TodoID, mid, sid, s.runtimeBootEpoch()); recErr != nil {
				s.logf("task %s: record active recovery checkpoint: %v", t.TodoID, recErr)
			}
			rcancel()
		}
		if t.HandoffID != "" {
			hctx, hcancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
			_, _ = s.recordTodoHandoffDelivery(hctx, t.HandoffID, mid, sid, t.startedAgent, handoffDeliveryAccepted, "")
			hcancel()
		}
		s.remedyStarted(context.WithoutCancel(ctx), planID, conversation, i, t) // after an assistant's retry (start_remedy.go)
		return
	}
	if t.RequestGate != "" {
		var blocked *requestBlocked
		if errors.As(err, &blocked) {
			s.requeueRequestStart(ctx, t, blocked.ids)
			return
		}
	}
	if t.startWithoutReplay() {
		if launched || taskStartUnconfirmed(err) {
			if t.launchAttempted != nil {
				t.launchAttempted.Store(true)
			}
			if t.HandoffID != "" {
				hctx, hcancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
				_, _ = s.recordTodoHandoffDelivery(hctx, t.HandoffID, t.Machine, "", "", handoffDeliveryUnknown, err.Error())
				hcancel()
			}
			s.logf("task %s: queued launch unconfirmed, not replaying: %v", t.TodoID, err)
			return
		}
	}
	if errors.As(err, &wsWait) {
		s.queueWorkspaceBusy(planID, i, t, wsWait, retry)
		return
	}
	if !t.reconnectReplay && isAdmissionDenied(err) {
		s.queueAdmissionRefusal(planID, i, t, err, retry)
		return
	}
	if !t.reconnectReplay && runtimeBusyRefused(err) {
		s.queueRuntimeBusy(planID, i, t, err, retry)
		return
	}
	s.logf("task %s: start: %v", t.TodoID, err)
	ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	code, args := models.CodedStartRefusal(err)
	if slCode, slArgs, ok := taskapp.StopLossErrorCodeArgs(err); ok {
		code, args = slCode, slArgs
	} else if code == "" {
		code, args = startfailure.FromWords(err.Error()) // a missing directory, Claude Code's sign-in screen (#24265)
	}
	reason := startfailure.FormatReason(s.startFailureText(ctx, t.Machine, s.models().StartLauncher(ctx, t.Launcher), err), code != "", err)
	if t.Queue != nil && !t.reconnectReplay {
		// A queued start got past the gate and failed otherwise: its wait is over, and its card reads what happened
		// next rather than "waiting" until the queue's bounds run out (#8092).
		s.clearSettlementQueue(ctx, planID, i, t)
	}
	if args["launcher"] == "" {
		if args == nil {
			args = map[string]string{}
		}
		args["launcher"] = s.models().StartLauncher(ctx, t.Launcher)
	}
	if !t.usesPreparedWorkspace() && t.RequestGate == "" && !stoploss.IsBlocked(err) && s.beginRemedy(ctx, planID, i, t, err, code, args, reason) {
		return
	}
	if !taskapp.StopLossDrained(err) {
		if superseded, ferr := s.failStartAttempt(ctx, planID, i, t, reason); superseded {
			return
		} else if ferr != nil {
			s.logf("task %s: fail: %v", t.TodoID, ferr)
			return
		}
	}
	if t.reconnectReplay {
		s.clearSettlementQueue(ctx, planID, i, t)
	}
	remedied := t.Start != nil && t.Start.State == remedying
	var retryWith []string
	if m, ok := s.machineByName(ctx, t.Machine); ok {
		failed := t
		failed.ErrorCode, failed.ErrorArgs = code, args
		retryWith = s.retryLaunchers(ctx, m, failed, err)
	}
	var failedPlacement *placement
	keepAttempt := launched || t.startAttempt != nil && !definiteRecordedStartFailure(err)
	if perr := s.patchPlanTask(ctx, planID, i, func(pt *PlanTask) {
		if !sameStartSettlement(*pt, t) {
			return
		}
		pt.Error = err.Error()
		if !keepAttempt && t.startAttempt != nil && pt.startAttempt != nil && pt.startAttempt.Key == t.startAttempt.Key {
			pt.StartOpID, pt.startAttempt = "", nil
		}
		var problem *taskworkspace.Problem
		if errors.As(err, &problem) {
			pt.WorkspaceError = problem
		} else if t.usesPreparedWorkspace() && t.backendRequest != nil {
			pt.WorkspaceError = taskworkspace.Failure("engine_start_failed", "start", t.backendRequest.OperationID, "", t.Cwd)
		}
		pt.ErrorCode, pt.ErrorArgs, pt.RetryWith = code, args, retryWith
		if pt.Placement != nil && !pt.Placement.isFailed() {
			cp := *pt.Placement
			cp.Candidates = pt.Placement.cloneCandidates()
			cp.markFailed(firstNonEmpty(t.Machine, cp.Target), reason)
			pt.Placement = &cp
			failedPlacement = pt.Placement
		}
		if remedied && pt.Start != nil {
			pt.Start.State, pt.Start.Pane, pt.Start.At = remedyFailed, "", time.Now().UTC()
		}
	}); perr != nil {
		s.logf("plan %s: task %d's start error: %v", planID, i, perr)
	}
	if failedPlacement != nil {
		s.savePlacement(ctx, failedPlacement)
	}
	if t.HandoffID != "" {
		_, _ = s.recordTodoHandoffDelivery(ctx, t.HandoffID, t.Machine, "", "", handoffDeliveryRejected, err.Error())
	}
	s.tasks.mu.Lock()
	s.tasks.receipted[t.TodoID] = time.Now()
	s.tasks.mu.Unlock()
	if remedied {
		s.remedyStep(ctx, conversation, t.TodoID, startRemedyBody{Action: "gave_up", By: "hub", Attempt: t.Start.Attempt, Reason: reason})
	}
	if retry && !remedied {
		return
	}
	_, _ = s.appendFeed(ctx, conversation, feedReceipt, t.TodoID, receiptBody{Title: t.Title, State: "failed",
		Summary: i18n.T(s.lang(ctx), "assistant-tasks.failed_start", i18n.Args{"reason": reason}), RetryWith: retryWith})
	if todo, ok, err := s.todo(ctx, t.TodoID); err == nil && ok {
		s.taskStartFailed(ctx, todo, t.Machine, t.Start, reason)
		s.taskReport(todo, reportFailed, t.Machine, [2]string{}, reason, nil)
	}
}

var (
	errTaskNotRetryable = i18n.Err("assistant-tasks.not_retryable")
	errTaskNotInPlan    = i18n.Err("assistant-tasks.not_in_plan")
	errMachineOffline   = errors.New("machine offline") // matched with errors.Is; the text is machineOffline's
)

// machineOffline is errMachineOffline for machine name, said in the request's language.
func machineOffline(name string) error {
	return offlineError{i18n.Err("assistant-tasks.machine_offline", i18n.Args{"name": name})}
}

type offlineError struct{ msg error }

func (e offlineError) Error() string        { return e.msg.Error() }
func (e offlineError) Unwrap() error        { return e.msg }
func (e offlineError) Is(target error) bool { return target == errMachineOffline }

var errTaskPlanHistory = errors.New("task plan execution history is unavailable")

type planExecutionHistoryStore interface {
	TaskPlansMadeSince(ctx context.Context, since time.Time) ([]db.TaskPlanRow, error)
}

// planExecutionHistory lists every started or dismissed plan across conversations. Main-chat handoffs move open
// to-dos without moving their plans, so no single Origin/Supervisor/historical conversation is a complete search scope.
func (s *Service) planExecutionHistory(ctx context.Context) ([]*TaskPlan, error) {
	if st := s.store(); st != nil {
		history, ok := st.(planExecutionHistoryStore)
		if !ok {
			return nil, errTaskPlanHistory
		}
		rows, err := history.TaskPlansMadeSince(ctx, time.Time{})
		if err != nil {
			return nil, err
		}
		plans := make([]*TaskPlan, 0, len(rows))
		for _, row := range rows {
			plans = append(plans, planFromRow(row))
		}
		return plans, nil
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	var plans []*TaskPlan
	for _, plan := range s.tasks.plans {
		if plan.State != planStarted && plan.State != planDismissed {
			continue
		}
		cp := *plan
		cp.Tasks = append([]PlanTask(nil), plan.Tasks...)
		plans = append(plans, &cp)
	}
	return plans, nil
}

// planHistoryOnce is planExecutionHistory read at most once, when first asked: one sweep over the open tasks
// (remedyWatch) shares it, as it lists each machine once (machineSessions), instead of reading and decoding every plan
// ever started for each to-do with no plan id of its own (#8770). Its plans are read only. A failed first read is
// shared too, so that pass defers every remedy expiry to the next sweep, which builds a fresh closure and tries again.
func (s *Service) planHistoryOnce() func(context.Context) ([]*TaskPlan, error) {
	var (
		read  bool
		plans []*TaskPlan
		err   error
	)
	return func(ctx context.Context) ([]*TaskPlan, error) {
		if !read {
			read = true
			plans, err = s.planExecutionHistory(ctx)
		}
		return plans, err
	}
}

func (s *Service) planAssignmentCandidates(ctx context.Context, todoID string) ([]*TaskPlan, error) {
	store, ok := s.store().(interface {
		StartedTaskPlansForTodo(context.Context, string) ([]db.TaskPlanRow, error)
	})
	if !ok {
		return s.planExecutionHistory(ctx)
	}
	rows, err := store.StartedTaskPlansForTodo(ctx, todoID)
	if err != nil {
		return nil, err
	}
	plans := make([]*TaskPlan, 0, len(rows))
	for _, row := range rows {
		plans = append(plans, planFromRow(row))
	}
	return plans, nil
}

// currentPlanAssignment resolves the execution binding, which is not the to-do's historical PlanID after a same-to-do
// continuation. An exact binding in the same owning conversation keeps the ordinary direct lookup cheap. A handoff or
// retired binding requires a global started-plan check: exactly one exact TodoID is current; guessing or merging
// candidates could restore the wrong permission, so absence and ambiguity both fail closed with errTaskNotInPlan.
func (s *Service) currentPlanAssignment(ctx context.Context, todo Todo) (*TaskPlan, int, error) {
	return s.currentPlanAssignmentIn(ctx, todo, nil)
}

// currentPlanAssignmentIn can use a sweep's shared history for the global check. With no shared history it queries
// the to-do's exact binding.
func (s *Service) currentPlanAssignmentIn(ctx context.Context, todo Todo, history func(context.Context) ([]*TaskPlan, error)) (*TaskPlan, int, error) {
	if todo.PlanID != "" {
		p, loadErr := s.loadPlan(ctx, todo.PlanID)
		if loadErr != nil && !errors.Is(loadErr, errPlanNotFound) {
			return nil, 0, loadErr
		}
		if loadErr == nil {
			i := slices.IndexFunc(p.Tasks, func(t PlanTask) bool { return t.TodoID == todo.ID })
			sameOwner := p.Conversation == todo.Origin && (todo.Supervision == nil || todo.Supervision.Supervisor == "" || todo.Supervision.Supervisor == p.Conversation)
			if i >= 0 && sameOwner {
				return p, i, nil
			}
		}
	}
	if history == nil {
		history = func(ctx context.Context) ([]*TaskPlan, error) {
			return s.planAssignmentCandidates(ctx, todo.ID)
		}
	}
	plans, err := history(ctx)
	if err != nil {
		return nil, 0, err
	}
	var found *TaskPlan
	foundAt := -1
	for _, candidate := range plans {
		if candidate.State != planStarted {
			continue
		}
		for i, task := range candidate.Tasks {
			if task.TodoID != todo.ID {
				continue
			}
			if found != nil {
				return nil, 0, errTaskNotInPlan
			}
			found, foundAt = candidate, i
		}
	}
	if found == nil {
		return nil, 0, errTaskNotInPlan
	}
	return found, foundAt, nil
}

// retryTask starts again the agent of a task that did not start (#1396): the same task as its plan has it (machine,
// directory, prompt, launcher, model, permission, title), in the same todo — reopened, its error and the plan's
// cleared — so the task shows as starting where it was, not as a second one. A task already
// starting again, or started since, is answered as it is: a double tap starts one agent. A machine that is offline is
// refused before anything changes. A task that is open is not started again: one whose agent the model service cut
// off is told to go on (continueTask).
// The todo it answers is as the apps get it.
func (s *Service) retryTask(ctx context.Context, todoID string) (json.RawMessage, error) {
	return s.retryTaskWith(ctx, todoID, retryWith{})
}

// retryTaskWith is retryTask, on another launcher of the same computer when with names one (retryOn, #10365): checked
// before the to-do is reopened, a refusal changes nothing. The same launcher goes back to the tab its last start
// stopped in while the computer keeps it (keptTabOf), so a shell question answered there meanwhile does not stop it
// again in a new tab; another launcher opens a new one. With an answer, that answer is typed into the tab first
// (answerKeptTab), and only a failed start whose question it answers starts again: refused, nothing changes. So with a
// launcher: when another start of the task is on its way (a Retry, task_retry, a plan taking the to-do over) or it
// started since, nothing starts on the launcher asked for, and that is refused rather than answered as if it had.
func (s *Service) retryTaskWith(ctx context.Context, todoID string, with retryWith) (json.RawMessage, error) {
	view, started, err := s.retryTaskStart(ctx, todoID, with)
	if err == nil && !started && with.launcher != "" {
		return nil, retryRefused{i18n.Err("assistant-tasks.retry_launcher_not_started", i18n.Args{"launcher": with.launcher})}
	}
	return view, err
}

// retryTaskStart is retryTaskWith; started: this call started the task's agent again (else the to-do is answered as
// it is: another start is on its way, or it started since, a cut-off agent of it told to go on unless a launcher was
// named).
func (s *Service) retryTaskStart(ctx context.Context, todoID string, with retryWith) (_ json.RawMessage, started bool, _ error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, false, err
	}
	cur, ok, err := s.todo(ctx, todoID)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, db.ErrTodoNotFound
	}
	if cur.Origin == "" {
		return nil, false, errTaskNotRetryable
	}
	if !with.failedAt.IsZero() && (cur.DoneAt == nil || !cur.DoneAt.Equal(with.failedAt) || !cur.failedStart()) {
		view, err := s.todoView(ctx, todoID)
		return view, false, err
	}
	if cur.DoneAt == nil {
		if with.answer == "" && with.launcher == "" && with.model == "" && !todoHasActiveAgent(cur) {
			if p, i, err := s.currentPlanAssignment(ctx, cur); err == nil && p.Tasks[i].reconnectQueued() {
				return s.retryReconnectStart(ctx, p, i)
			}
		}
		if with.answer != "" { // open: started again, or remedied by the assistant
			return nil, false, errAnswerNotWaiting
		}
		if with.launcher != "" { // open: started again since; another launcher is for a failed start, not a Continue
			view, err := s.todoView(ctx, todoID)
			return view, false, err
		}
		view, err := s.continueTask(ctx, cur)
		return view, false, err
	}
	failed := cur.failedStart()
	var st *taskStart
	busy := s.taskStartOnWay(todoID)
	if failed {
		var claimed bool
		st, claimed = s.claimTaskStart(todoID)
		busy = !claimed
	}
	if busy || !failed {
		if with.answer != "" { // another start is on its way, or it is done: one answer is typed by one start
			return nil, false, errAnswerNotWaiting
		}
		if !busy && cur.DoneAt != nil {
			return nil, false, errTaskNotRetryable // done by hand or by the hub, not a failed start
		}
		view, err := s.todoView(ctx, todoID)
		return view, false, err
	}
	defer func() {
		if !started {
			s.endTaskStart(todoID, st, proto.Session{})
		}
	}()
	p, i, err := s.currentPlanAssignment(ctx, cur)
	if err != nil {
		return nil, false, err
	}
	if s.todoStages(ctx)[todoID].Readonly && (p.Tasks[i].Continues != todoID || p.Tasks[i].Readonly) { // a started writable continuation passed the owner's gate
		p.Tasks[i].Readonly, p.Tasks[i].Capability = true, "readonly"
	}
	if p.Tasks[i].PermissionConfirmation != nil {
		p.Tasks[i].preservePermission = true
	}
	p.Tasks[i].normalizeReadonlyPermission(readonlyModeOf(s.settings(ctx)))
	t := p.Tasks[i]
	if t.RequestGate != "" || s.planRequestGate(t) != "" {
		return nil, false, retryRefused{i18n.Err("assistant-tasks.request_new_plan")}
	}
	t.Permission = strings.TrimSpace(t.Permission)
	if t.PermissionConfirmation != nil && t.Machine == "" {
		return nil, false, permconfirm.ErrExecutionPermissionChanged
	}
	if t.Machine == "" {
		if with.answer != "" {
			return nil, false, errAnswerNotWaiting
		}
		if with.launcher == "" && with.model != "" {
			return nil, false, planInvalid{i18n.Err("assistant-tasks.retry_model_without_launcher")}
		}
		if err := models.CheckModelID(with.model); err != nil {
			return nil, false, planInvalid{err}
		}
		from := s.ranLauncher(ctx, t)
		if with.launcher != "" {
			t.Launcher, t.Model, t.Tier = with.launcher, with.model, ""
			t.LauncherDefaultModel = with.model == ""
			t.Effort, t.Speed, t.Runtime, t.Channel, t.Host = models.RetrySwitchBinding(t.Effort, t.Speed, t.Runtime, t.Channel, t.Host, from, with.launcher)
			t.RetryWith = nil
		}
		reopened, run, ok, err := s.reopenFailedTodo(ctx, todoID, *cur.DoneAt)
		if err != nil {
			return nil, false, err
		}
		view, err := json.Marshal(reopened)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			return view, false, nil
		}
		t.run = run
		q := s.pendingPlacementQueueEntry(ctx, p.ID, 1, 0, s.placementNow())
		q.Retry = true
		var savedPlacement *placement
		if err := s.patchPlanTask(ctx, p.ID, i, func(pt *PlanTask) {
			*pt = t
			pt.Queue = &q
			pt.Placement = nil
			pt.Placement = queuedPlacement(*pt, &q)
			savedPlacement = pt.Placement
			pt.WorkspaceError = nil
			pt.Error, pt.ErrorCode, pt.ErrorArgs, pt.RetryWith = "", "", nil, nil
		}); err != nil {
			s.logf("task %s: retry placement requeue failed (plan %s): %v", todoID, p.ID, err)
			if ferr := s.failTodo(ctx, todoID, err.Error(), t.run); ferr != nil {
				s.logf("task %s: retry placement rollback fail: %v", todoID, ferr)
			}
			return nil, false, err
		}
		if savedPlacement != nil {
			s.savePlacement(ctx, savedPlacement)
		}
		if with.launcher != "" && with.launcher != from && with.by != "" {
			s.remedyStep(ctx, p.Conversation, todoID, startRemedyBody{Action: "retry", By: with.by, LauncherFrom: from, LauncherTo: with.launcher})
		}
		s.logf("task %s: retrying its start via placement queue (plan %s)", todoID, p.ID)
		started = true
		s.endTaskStart(todoID, st, proto.Session{})
		s.onPendingPlacementEnqueued(ctx, p.ID, todoID, 1)
		return view, true, nil
	}
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return nil, false, i18n.Err("assistant-tasks.no_machine", i18n.Args{"machine": strconv.Quote(t.Machine)})
	}
	if !m.Reachable {
		return nil, false, machineOffline(m.Name)
	}
	launcher, model, from := t.Launcher, t.Model, s.ranLauncher(ctx, t)
	now := time.Now()
	inPane := keptTabOf(t, now)
	previousAttempt := t.startAttempt
	expired := with.answer == "" && previousAttempt.Expired(now)
	if err := s.retryOn(ctx, &t, m, with); err != nil {
		return nil, false, err
	}
	if err := s.checkRetryPermissions(ctx, t); err != nil {
		return nil, false, err
	}
	moved := t.Launcher != launcher && t.Launcher != from // on another launcher than the one that failed
	if moved || t.Model != model {                        // another launcher/model starts in a new tab with a fresh start op id
		inPane = ""
	}
	typed := false
	if with.answer != "" {
		if typed, err = s.answerKeptTab(ctx, m, t, inPane, with.answer); err != nil {
			return nil, false, err
		}
	} else if t.startAttempt == nil || expired {
		if view, reconciled, rerr := s.reconcileBeforeManualRetry(ctx, p.ID, i, cur, t, m, with); rerr != nil {
			return nil, false, rerr
		} else if reconciled {
			return view, false, nil
		}
		if t.startAttempt != nil {
			t.StartOpID, t.startAttempt = "", nil
		}
	} else if moved || t.Model != model || with.launcher != "" {
		return nil, false, retryRefused{i18n.Err("assistant-tasks.start_outcome_unknown")}
	}
	if moved || t.Model != model {
		// Previous StartOpID was already reconciled as not pending/started; switching
		// launcher or model must obtain a fresh op_id rather than reusing the old one.
		t.StartOpID = ""
	}
	reopened, run, ok, err := s.reopenFailedTodo(ctx, todoID, *cur.DoneAt)
	if err != nil {
		return nil, false, err
	}
	view, err := json.Marshal(reopened)
	if err != nil {
		return nil, false, err
	}
	if !ok { // another assistant sharing the store reopened it first
		return view, false, nil
	}
	t.run = run
	if t.startAttempt != nil {
		attempt := *t.startAttempt
		attempt.Since = time.Now().UTC()
		t.startAttempt = &attempt
	}
	applied := false
	err = s.patchPlanTask(ctx, p.ID, i, func(pt *PlanTask) {
		if expired && (pt.TodoID != todoID || pt.startAttempt == nil || pt.startAttempt.Key != previousAttempt.Key) {
			return
		}
		*pt = t
		pt.WorkspaceError = nil
		pt.Error, pt.ErrorCode, pt.ErrorArgs, pt.RetryWith = "", "", nil, nil
		applied = true
	})
	if expired && err == nil && !applied {
		err = errTaskNotRetryable
	}
	if err != nil {
		s.logf("plan %s: %v", p.ID, err)
		if expired {
			if ferr := s.failTodo(ctx, todoID, err.Error(), run); ferr != nil {
				s.logf("task %s: retry rollback failed: %v", todoID, ferr)
			}
			return nil, false, err
		}
	}
	if moved && with.by != "" { // the step the task's history shows: who moved it to which launcher
		s.remedyStep(ctx, p.Conversation, todoID, startRemedyBody{Action: "retry", By: with.by, LauncherFrom: from, LauncherTo: t.Launcher})
	}
	switch { // the answer's id, never what a prompt asked for
	case with.answer != "" && typed:
		s.remedyStep(ctx, p.Conversation, todoID, startRemedyBody{Action: "answer", By: with.by, Choice: with.answer})
	case with.answer != "": // the question had left the tab's last line (answered at the computer): not the owner's answer
		s.remedyStep(ctx, p.Conversation, todoID, startRemedyBody{Action: "answer_not_typed", By: with.by, Choice: with.answer})
	}
	s.logf("task %s: retrying its start on %s", todoID, m.ID)
	started = true
	t.inPane = inPane
	s.startPlanTaskAsync(p.ID, p.Conversation, i, t, true, func() { s.endTaskStart(todoID, st, proto.Session{}) })
	return view, true, nil
}

// reconcileBeforeManualRetry checks whether a previous timed-out start for cur
// is still running or already created a live unlinked session in its dedicated
// workspace, adopting it back onto the original to-do instead of spawning a
// duplicate concurrent Agent in the same worktree (#21106).
func (s *Service) reconcileBeforeManualRetry(ctx context.Context, planID string, index int, cur Todo, t PlanTask, m Device, with retryWith) (json.RawMessage, bool, error) {
	opID := cmp.Or(t.StartOpID, t.HandoffID)
	unresolved := t.startAttempt == nil && opID != "" && t.Placement != nil && t.Placement.isPending()
	unresolvedRefusal := func() (json.RawMessage, bool, error) {
		if !unresolved {
			return nil, false, nil
		}
		return nil, false, retryRefused{fmt.Errorf("could not confirm whether the previous start on %s is still pending or created a session; retry after its status becomes available instead of starting a duplicate", m.Name)}
	}
	attachExisting := func(row proto.Session) (json.RawMessage, bool, error) {
		reopened, run, ok, err := s.reopenFailedTodo(ctx, cur.ID, *cur.DoneAt)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			view, err := json.Marshal(reopened)
			return view, true, err
		}
		t.run = run
		t.startedAgent = row.Agent
		sid := row.SessionID
		source, via := t.linkSource()
		err = s.linkTodoAgentMembership(ctx, t.TodoID, m.ID, sid, t.Title, cmp.Or(row.Cwd, t.Cwd), row.Agent, "", source, via,
			todoAgentLinkMode{recovered: &row}, t.run)
		if err == nil {
			s.estimateAdmitted(ctx, t, m.ID, sid)
		}
		if err != nil {
			if ferr := s.failTodo(ctx, cur.ID, err.Error(), run); ferr != nil {
				s.logf("task %s: rollback manual retry adoption fail: %v", cur.ID, ferr)
			}
			return nil, false, err
		}
		// Adoption confirms the same logical start; do not leave its original placement pending/failed.
		var confirmed *placement
		if err := s.patchPlanTask(ctx, planID, index, func(pt *PlanTask) {
			if pt.TodoID != cur.ID {
				return
			}
			pt.StartOpID, pt.startAttempt = "", nil
			pt.WorkspaceError = nil
			pt.Error, pt.ErrorCode, pt.ErrorArgs, pt.RetryWith = "", "", nil, nil
			if pt.Placement == nil || pt.Placement.Status == placementStatusChosen {
				return
			}
			cp := *pt.Placement
			cp.Candidates = pt.Placement.cloneCandidates()
			cp.markChosen(m.ID, sid)
			pt.Placement = &cp
			confirmed = pt.Placement
		}); err != nil {
			s.logf("plan %s: confirm manual retry adoption placement: %v", planID, err)
		}
		if confirmed != nil {
			s.savePlacement(ctx, confirmed)
		}
		s.logf("task %s: manual retry adopted existing live session %s/%s instead of launching a duplicate", cur.ID, m.ID, sid)
		view, err := s.todoView(ctx, cur.ID)
		return view, true, err
	}

	if t.startAttempt != nil {
		row, err := s.expiredStartSession(ctx, t, m)
		if err != nil {
			return nil, false, err
		}
		if row.SessionID != "" {
			if with.launcher != "" {
				return nil, false, retryRefused{i18n.Err("assistant-tasks.start_outcome_unknown")}
			}
			return attachExisting(row)
		}
	} else if opID != "" {
		if st, ok := s.queryStartOpStatus(ctx, m.ID, opID); ok {
			switch st.State {
			case proto.StartStatusPending:
				return nil, false, retryRefused{fmt.Errorf("a previous start for this task is still running on %s; wait for it to settle instead of starting a duplicate", m.Name)}
			case proto.StartStatusStarted:
				if sid := strings.TrimSpace(st.SessionID.String()); sid != "" {
					if linked, lok := s.knownTodoSessionIDs(ctx, m.ID); lok {
						sess, _ := s.session(ctx, m.ID, sid)
						sess.SessionID = sid
						if !startfailure.SessionBelongsToOtherTodo(sess, cur.ID, linked) {
							if with.launcher != "" {
								return nil, false, retryRefused{fmt.Errorf("a previous start already created session %s on %s; inspect or stop it before starting on %s", sid, m.Name, with.launcher)}
							}
							return attachExisting(sess)
						}
					}
				}
			}
		}
	}

	for _, a := range cur.Agents {
		if !a.active() {
			continue
		}
		if _, presence, serr := s.sessionState(ctx, a.MachineID, a.SessionID); presence == sessionPresenceUnknown {
			return nil, false, retryRefused{continuesAgentStateUnknownErr("assistant-tools.retry_agent_state_unknown", cur.ID, a.MachineID, a.SessionID, serr)}
		}
	}

	wsDir, dedicated := t.dedicatedWorkspaceDir()
	checkDedicated := dedicated && !startfailure.PreLaunchWorkspaceFailure(t.workspaceErrorStage())
	list, err := s.sessions(ctx, m.ID)
	if err != nil {
		if checkDedicated || t.startAttempt != nil {
			return nil, false, retryRefused{agentListUnavailableErr(m.Name, cur.ID, err)}
		}
		return unresolvedRefusal()
	}
	if !s.currentConnectionListed(m.ID) && (unresolved || checkDedicated || t.startAttempt != nil) {
		return nil, false, retryRefused{agentStateUnknownErr(m.Name, cur.ID)}
	}
	linked, ok := s.knownTodoSessionIDs(ctx, m.ID)
	if !ok {
		if t.startAttempt != nil {
			return nil, false, retryRefused{i18n.Err("assistant-tasks.start_outcome_unknown")}
		}
		return unresolvedRefusal()
	}
	// Exact creation_id reconciliation applies to both dedicated and shared workspaces.
	for _, c := range list {
		if !liveWorkspaceSession(c) || c.CreationID() != cur.ID {
			continue
		}
		if startfailure.SessionOwnedByAnyTodo(linked, c) {
			if t.startAttempt != nil {
				return nil, false, retryRefused{i18n.Err("assistant-tasks.start_outcome_unknown")}
			}
			continue
		}
		if with.launcher != "" {
			return nil, false, retryRefused{fmt.Errorf("a previous start already created session %s on %s; inspect or stop it before starting on %s", c.SessionID, m.Name, with.launcher)}
		}
		return attachExisting(c)
	}
	if unresolved || !checkDedicated {
		if unresolved {
			return unresolvedRefusal()
		}
		return nil, false, nil
	}
	since := cur.CreatedAt
	if cur.ReopenedAt != nil && cur.ReopenedAt.After(since) {
		since = *cur.ReopenedAt
	}
	dirKey := s.taskDirKey(ctx, m.ID)
	var live []proto.Session
	for _, c := range list {
		if !liveWorkspaceSession(c) || startfailure.SessionBelongsToOtherTodo(c, cur.ID, linked) ||
			!sessionMatchesTaskDir(dirKey, c, wsDir) || !startfailure.FreshForDedicatedReconcile(c, since) {
			continue
		}
		if c.SourceKind != proto.SourceRuntime && !c.StartedByPersona {
			continue
		}
		live = append(live, c)
	}
	if len(live) == 0 {
		return nil, false, nil
	}
	if len(live) == 1 && with.launcher == "" {
		return attachExisting(live[0])
	}
	ids := make([]string, 0, len(live))
	for _, c := range live {
		ids = append(ids, c.SessionID)
	}
	return nil, false, retryRefused{fmt.Errorf("workspace %s on %s already has live session(s) (%s); inspect or stop them instead of launching another concurrent Agent", wsDir, m.Name, strings.Join(ids, ", "))}
}

// continueText is what goes on a cut-off turn: what the chat's "Retry" on an API error card sends.
const continueText = "继续"

// continueHold bounds how long a sent "Continue" keeps further taps from sending another while the agent takes it up.
var continueHold = 30 * time.Second

// continueTask tells the agent of a task whose latest turn the model service cut off (#1516) to go on, as the chat's
// "Retry" on the error card does; the task shows as in progress again once the agent works. One "Continue" per cut: taps while
// one is on its way, or before the agent took it up, answer the todo as it is, as does a task with no agent cut off.
// The agent's machine offline is refused.
func (s *Service) continueTask(ctx context.Context, cur Todo) (json.RawMessage, error) {
	if cur.Supervision != nil && cur.Supervision.state(cur) == reviewTimedOut {
		return s.continueTimedOut(ctx, cur)
	}
	cut := cutAgent(s.taskAgents(ctx, cur))
	if cut.SessionID == "" {
		return s.todoView(ctx, cur.ID)
	}
	if proto.UnrecoverableTurnErrorCode(cut.TurnError) != "" || cut.TurnErrorKind == proto.TurnErrorUnrecoverable ||
		cut.TurnErrorCode == proto.TurnErrorCompactionSealed {
		return nil, i18n.Err("assistant-agents_work.conversation_invalid")
	}
	at := s.cutRow(cut) // the turn picked, by the identity it shows by: every check below goes by it
	m, ok := s.device(ctx, cut.MachineID)
	if !ok || !m.Reachable {
		name := cut.MachineID
		if ok {
			name = m.Name
		}
		return nil, machineOffline(name)
	}
	st, claimed := s.claimTaskStart(cur.ID)
	if !claimed {
		return s.todoView(ctx, cur.ID)
	}
	release := func() { s.endTaskStart(cur.ID, st, proto.Session{}) }
	if now := cutAgent(s.taskAgents(ctx, cur)); now.SessionID != cut.SessionID || now.TurnError != cut.TurnError || continueTakenUp(now, cut, at) {
		release()
		return s.todoView(ctx, cur.ID)
	}
	if stoppedAgent(cut) { // it stopped since (read-only, #4754): a new agent goes on with the task (tasks_successor.go)
		var started proto.Session
		defer func() { s.endTaskStart(cur.ID, st, started) }() // a message that waited for it goes to the new agent
		if live, _ := liveTaskAgents(s.taskAgents(ctx, cur)); len(live) > 0 {
			return s.todoView(ctx, cur.ID) // another agent of the task still runs: it is that one's
		}
		var err error
		if started, err = s.startTaskSuccessor(ctx, cur, cut, continueText); err != nil {
			_, st.uncertain = errors.AsType[*uncertainTaskStart](err)
			return nil, err
		}
		return s.todoView(ctx, cur.ID)
	}
	if err := s.call(ctx, cut.MachineID, DeviceSessionSend, map[string]any{"session_id": cut.SessionID, "text": continueText}, nil); err != nil {
		release()
		return nil, err
	}
	s.tasks.softFail.Load().Reset(s.canonical(cut.MachineID), cut.SessionID)
	s.logf("task %s: told %s/%s to go on after: %s", cur.ID, cut.MachineID, cut.SessionID, clip(oneLine(cut.TurnError), 120))
	go func() {
		defer release()
		ctx := context.WithoutCancel(ctx)
		n := 0
		for end := time.Now().Add(continueHold); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if n++; s.continuePolled != nil {
				s.continuePolled(n)
			}
			// Still cut off by the same error: not taken up yet. The session is as the node lists it: Claude Code's error
			// is its last words, a Codex turn's the node's own TurnError (no words of its answer, #2185).
			c, ok := s.session(ctx, cut.MachineID, cut.SessionID)
			if !ok {
				continue // no answer this time: nothing says it took it up, the claim stays (until continueHold)
			}
			if c.Status == proto.StatusWorking || continueTakenUp(c, cut, at) {
				return // it took it up: a later cut may be continued again
			}
		}
	}()
	return s.todoView(ctx, cur.ID)
}

// cutAgent is the agent among agents whose turn was cut off (a turn error) latest; none when no turn was.
func cutAgent(agents []proto.Session) proto.Session {
	var cut proto.Session
	for _, c := range agents {
		if c.TurnError != "" && (cut.SessionID == "" || c.UpdatedAt.After(cut.UpdatedAt)) {
			cut = c
		}
	}
	return cut
}

// cutRow is the identity of cut's turn that Continue goes by (continueTakenUp): for the hub's own word on a turn with
// no output (silent_turns.go), the row its verdict was made at, which is what the verdict holds by; a row read later
// (a moment late, its time corrected since) is no other turn. Otherwise the row as picked.
func (s *Service) cutRow(cut proto.Session) rowAt {
	if proto.SilentTurnKind(cut.TurnErrorKind) {
		if m, ok := s.quietMarks(cut.MachineID)[cut.SessionID]; ok {
			return m.rowAt
		}
	}
	return rowOf(cut)
}

// continueTakenUp: agent c (the node's row, or the lists') is no longer at cut, the turn "Continue" was sent for, at
// row at (cutRow). The hub's own word on a turn with no output (silent_turns.go) is not on the node's row: that turn
// is over once the verdict no longer holds for c (rowAt.holds, the very check that shows it), so the guard is never let
// go while the verdict still shows. Otherwise the error that cut it off is gone: Claude Code's is its last words, a
// Codex turn's the node's own TurnError (#2185).
func continueTakenUp(c, cut proto.Session, at rowAt) bool {
	if proto.SilentTurnKind(cut.TurnErrorKind) {
		return !at.holds(c)
	}
	return strings.TrimSpace(c.LastText) != cut.TurnError && c.TurnError != cut.TurnError
}

// taskStartRetryDelay is how long a task waits before its one retry after a start the new tab's terminal was not
// ready for, or a flexible task's move (Service.taskRetry shortens it in tests). A start that found no connection to
// its machine waits for the link instead (waitMachineBack, tasks_start_link.go).
const taskStartRetryDelay = 3 * time.Second

// taskStartRetry is the wait before a failed task start's one retry: taskStartRetryDelay unless tests set taskRetry.
func (s *Service) taskStartRetry() time.Duration {
	if s.taskRetry > 0 {
		return s.taskRetry
	}
	return taskStartRetryDelay
}

// Bounds of the bounded retry before a needs recheck treats a node as unreachable: agentReachBackoff before the
// second try and doubled before the third; agentReachMax bounds one whole recheck, machines included (tests shorten).
var (
	agentReachAttempts = 3
	agentReachBackoff  = 300 * time.Millisecond
	agentReachMax      = 2 * time.Second
)

// taskPlanWithdrawnEvent: a conversation withdrew a plan card of its own (task_plan_withdraw). Detail: plan,
// conversation, reason, tasks (their titles).
const taskPlanWithdrawnEvent = "task_plan_withdrawn"

// withoutWithdrawn is plans less those their own conversation withdrew (task_plan_withdrawn in events): dismissed as
// the owner's Dismiss leaves them, but the owner did not answer them, so they say nothing about which kinds of task the
// owner starts or turns down (rulePlanRuns, the setup suggestions).
func withoutWithdrawn(plans []*TaskPlan, events []db.WorkEvent) []*TaskPlan {
	withdrawn := map[string]bool{}
	for _, e := range events {
		if id, _ := e.Detail["plan"].(string); e.Kind == taskPlanWithdrawnEvent && id != "" {
			withdrawn[id] = true
		}
	}
	out := make([]*TaskPlan, 0, len(plans))
	for _, p := range plans {
		if !withdrawn[p.ID] && p.Resolution != planResolutionCovered {
			out = append(out, p)
		}
	}
	return out
}

// toolTaskPlanWithdraw is task_plan_withdraw: the conversation that put up plan card plan_id takes it down while nothing
// of it has started, as the owner's Dismiss does (dismissPlan), its reason kept as a task_plan_withdrawn work event
// (#6739). A card whose work was done elsewhere, or that the owner dropped, otherwise waited for "Start" in every list
// of what is the owner's to handle until they dismissed it themselves. Another conversation's plan, and one that
// started or was dismissed, are refused, and nothing changes.
func (s *Service) toolTaskPlanWithdraw(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		PlanID string `json:"plan_id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	reason, err := remedyReason(a.Reason)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(a.PlanID)
	if id == "" {
		return "", errors.New("plan_id is required: the plan's id, as task_plan's answer or the snapshot's plans waiting to start give it")
	}
	p, err := s.loadPlan(ctx, id)
	if err != nil {
		return "", fmt.Errorf("plan %s: %w", id, err)
	}
	if p.Conversation != self {
		return "", fmt.Errorf("plan %s was put up by another conversation: only that one withdraws it (or the user dismisses it); nothing was changed", id)
	}
	if p.State != planOpen {
		return "", fmt.Errorf("plan %s is %s, no longer waiting for Start: nothing was withdrawn", id, p.State)
	}
	if p, err = s.dismissPlan(ctx, id); err != nil {
		return "", fmt.Errorf("plan %s: %w; nothing was withdrawn", id, err)
	}
	titles := make([]string, 0, len(p.Tasks))
	for _, t := range p.Tasks {
		titles = append(titles, t.Title)
	}
	s.workEvent("", self, taskPlanWithdrawnEvent, map[string]any{"plan": id, "conversation": self, "reason": reason, "tasks": titles})
	s.logf("plan %s: withdrawn by its conversation %s: %s", id, short(self), reason)
	return fmt.Sprintf("Withdrew plan %s (%d task(s): %s): its card no longer waits for Start. Reason kept: %s", id, len(titles),
		strings.Join(titles, "; "), reason), nil
}

func (s *Service) dismissPlan(ctx context.Context, id string) (*TaskPlan, error) {
	p, err := s.loadPlan(ctx, id)
	if err != nil {
		return nil, err
	}
	if p.State != planOpen {
		return nil, errPlanNotOpen
	}
	p.State = planDismissed
	ok, err := s.movePlan(ctx, p, planOpen)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errPlanNotOpen
	}
	s.broadcastEvent(ctx, assistantwire.TaskPlanEvent[*TaskPlan]{Type: assistantwire.TaskPlanChanged, Plan: s.planWithSpace(ctx, p)})
	return p, nil
}

// failedStart is whether a start's error counts against its candidate: a start that waits in a queue (admission, a
// workspace, a gateway's quota) or was handled elsewhere did not fail.
func failedStart(err error) bool {
	var quota *gatewayQuotaWaitError
	var wsWait *workspaceBusyQueueError
	return err != nil && !errors.As(err, &quota) && !errors.As(err, &wsWait) && !isAdmissionDenied(err) &&
		!errors.Is(err, errGatewayTaskHandled) && !workflowbudget.IsPaused(err) && !stoploss.IsBlocked(err)
}

// A plan may reach its first terminal after one or more personal Agent turns.
func (s *Service) prepareRolePlanStart(ctx context.Context, t *PlanTask, stage assistantwire.RolePipelineStage, prompt string) {
	t.rolePrompt, t.roleInitial = prompt, true
	// Keep the role as the request. Placement resolves its live candidates on the target.
	t.Tier, t.Launcher, t.Channel, t.Model, t.Effort, t.Speed = strings.TrimPrefix(string(stage.Role), "@"), "", "", "", "", ""
	t.callerPick, t.Resolved = nil, nil
	if stage.ReadOnly {
		t.Readonly, t.Permission, t.Capability = true, "plan", "readonly"
	}
	if stage.Worktree && !t.usesPreparedWorkspace() && (t.Workspace == nil || t.Workspace.Mode != workspaceNew) {
		t.Workspace = &TaskWorkspace{Mode: workspaceNew}
	}
}

func startsWithPersonalAgent(t PlanTask) bool {
	return t.RolePipeline != nil && t.RolePipeline.Enabled && len(t.RolePipeline.Stages) > 0 && t.RolePipeline.Stages[0].PersonalAgent != nil
}

func (s *Service) resumeRolePlan(ctx context.Context, t Todo, p *assistantwire.RolePipeline) {
	if t.PlanID == "" || p.Current == 0 || p.Stages[0].PersonalAgent == nil || len(p.StageSessions) > 0 {
		return
	}
	plan, err := s.loadPlan(ctx, t.PlanID)
	if err != nil {
		return
	}
	for i, task := range plan.Tasks {
		if task.TodoID == t.ID && startsWithPersonalAgent(task) {
			s.startPlanTaskAsync(plan.ID, plan.Conversation, i, task, false, nil)
			return
		}
	}
}
