package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type ownerTodoHandoffPlan struct {
	pred           todoPredecessorInfo
	task           PlanTask
	targetLauncher string
	targetAgent    string
}

func (s *Service) prepareOwnerTodoHandoff(ctx context.Context, todo Todo, req todoHandoffPostRequest) (ownerTodoHandoffPlan, int, string, error) {
	pred, hasPred := s.todoPredecessor(ctx, todo)
	if source := req.expectedSource; source.SessionID != "" {
		if !hasPred || pred.agent.SessionID != source.SessionID || pred.agent.MachineID != source.MachineID ||
			!machineHandoffOwnsAgent(todo, source.MachineID, source.SessionID) {
			return ownerTodoHandoffPlan{}, http.StatusConflict, "source_changed", i18n.Err("assistant-machine_handoff.agent_changed")
		}
		req.Launcher = pred.launcher()
	}
	if req.Rerun || req.expectedSource.SessionID != "" {
		history, err := s.listTodoContextHandoffs(ctx, todo.ID)
		if err != nil {
			return ownerTodoHandoffPlan{}, http.StatusServiceUnavailable, "handoff_unavailable", err
		}
		if len(history) > 0 && (history[0].DeliveryStatus == handoffDeliveryPending || history[0].DeliveryStatus == handoffDeliveryUnknown) {
			return ownerTodoHandoffPlan{}, http.StatusConflict, "prior_unconfirmed", i18n.Err("assistant-machine_handoff.prior_unconfirmed")
		}
	}
	targetMachine := cmp.Or(req.Machine, pred.agent.MachineID)
	m, ok := s.machineByName(ctx, targetMachine)
	if !ok {
		return ownerTodoHandoffPlan{}, http.StatusBadRequest, "unknown_machine", fmt.Errorf("unknown machine %q", targetMachine)
	}
	if !m.Reachable {
		return ownerTodoHandoffPlan{}, http.StatusConflict, "machine_offline", machineOffline(m.Name)
	}
	if err := s.models().LauncherScopeErr(ctx, m.ID, req.Launcher); err != nil {
		return ownerTodoHandoffPlan{}, http.StatusConflict, models.ScopeRefusalCode(err), err
	}

	// Unresolved approval, unknown-agent-state, and permission-escalation checks run before anything touches the predecessor.
	// When the predecessor's permission mode cannot be established, default conservatively to "default" so
	// target launcher defaults (e.g. Auto Accept) never silently escalate permissions.
	effectivePerm := cmp.Or(req.Permission, pred.permission(), "default")
	if err := s.checkContinuationBlockers(ctx, todo, targetMachine, effectivePerm, effectivePerm == "plan", true, false); err != nil {
		return ownerTodoHandoffPlan{}, http.StatusConflict, continuationBlockerCode(err, "handoff_blocked"), err
	}

	targetCwd := pred.cwd()
	if targetCwd == "" {
		return ownerTodoHandoffPlan{}, http.StatusConflict, "missing_workspace", fmt.Errorf("to-do %s has no workspace directory to continue in", todo.ID)
	}
	if assistantWorkspace(m, targetCwd) {
		return ownerTodoHandoffPlan{}, http.StatusBadRequest, "invalid_workspace", i18n.Err("rpc-errors.agent_assistant_workspace")
	}

	if req.Rerun || req.expectedSource.SessionID != "" {
		ws, err := s.taskWorkspaceResolve(ctx, m.ID, targetCwd)
		if err != nil || !ws.Available || !proto.NodeAbs(ws.Cwd) || assistantWorkspace(m, ws.Cwd) {
			return ownerTodoHandoffPlan{}, http.StatusConflict, "workspace_unavailable", i18n.Err("assistant-machine_handoff.workspace")
		}
		targetCwd = ws.Cwd
	}

	// Resolve via DraftFromHandoff -> launch.Resolve before stopping or unlinking the predecessor.
	var prevDefs *assistantwire.LaunchDefaultsInput
	if prev, ok := s.resolvedLaunchFor(ctx, pred.agent.MachineID, pred.agent.SessionID); ok {
		d := prev.DefaultsInput()
		prevDefs = &d
	}
	resolved, picked, err := s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine: m.ID, Workdir: targetCwd, Launcher: req.Launcher,
			Preset: req.Tier, Model: req.Model, Effort: req.Effort, Speed: req.Speed,
			LegacyPermissionMode: effectivePerm, ReadonlyWork: effectivePerm == "plan", Todo: todo.ID,
		},
		DraftFn:       launchadapt.DraftFromHandoff,
		SpaceDefaults: prevDefs,
		TaskDispatch:  true,
		Target:        &m,
		Caller:        assistantwire.LaunchCallerInput{Ceiling: effectivePerm, Outbound: "allowed"},
	}.WithPlacementHealth())
	if err != nil {
		status, code := gates.ClassifyHandoffLaunchError(err)
		return ownerTodoHandoffPlan{}, status, code, err
	}
	launcher := cmp.Or(resolved.LegacyLauncher, resolved.Runtime, req.Launcher)
	targetAgent := cmp.Or(resolved.Runtime, s.models().LauncherAgent(ctx, m.ID, launcher))
	if err := models.StartModesRefused(launcher, targetAgent, req.Permission, req.Effort); err != nil {
		return ownerTodoHandoffPlan{}, http.StatusBadRequest, "unsupported_launch_modes", err
	}
	if r, bad := s.models().LauncherUnusableNowFor(ctx, m.ID, launcher, resolved.EffectiveModel()); bad { // a preset's model too
		return ownerTodoHandoffPlan{}, http.StatusConflict, "launcher_unhealthy", i18n.Err("assistant-tasks.fixed_launcher_unhealthy", i18n.Args{
			"machine": m.ID, "launcher": launcher, "reason": r.Error,
		})
	}

	opID := req.OperationID
	if opID == "" {
		opID = "op_" + randomHex(12)
	}
	prompt := req.Prompt
	if prompt == "" {
		prompt = fmt.Sprintf("Continue to-do %s (%s) from the recorded handoff context above.", todo.ID, todo.Title)
	}
	resolved.RequestedPreset = cmp.Or(resolved.RequestedPreset, req.Tier)
	dispatch := picked.TaskDispatch(nil, false)
	taskLauncher, taskModel := launcher, resolved.EffectiveModel()
	if picked != nil && !picked.Bypass {
		// Preserve the selection as a role request when starting. A selected fallback launcher is
		// not an explicit override of the role's first candidate.
		taskLauncher, taskModel = req.Launcher, req.Model
	} else if !req.Preview && taskModel != "" {
		if _, blocked := s.models().ModelQuotaUnavailableNow(ctx, m.ID, taskLauncher, taskModel); blocked {
			return ownerTodoHandoffPlan{}, http.StatusConflict, "launcher_unhealthy", i18n.Err("assistant-start.model_quota_unavailable", i18n.Args{"model": taskModel})
		}
	}
	bc := proto.MergeBoundaryConstraints(s.sessionBoundaryConstraints(ctx, pred.agent.MachineID, pred.agent.SessionID), s.todoBoundaryConstraints(todo.ID, nil))
	if err := s.requireNodeBoundary(m, bc); err != nil {
		return ownerTodoHandoffPlan{}, http.StatusConflict, proto.CodeNodeOutdated, err
	}
	resolvedCopy := resolved
	resolvedCopy.BoundaryConstraints = bc.Clone()
	var pc *assistantwire.PlacementConstraints
	if todo.ResourceLock != "" {
		pc = &assistantwire.PlacementConstraints{ResourceLock: todo.ResourceLock}
	}
	return ownerTodoHandoffPlan{
		pred: pred, targetLauncher: launcher, targetAgent: targetAgent,
		task: PlanTask{
			Title: todo.Title, Prompt: prompt, Machine: m.ID, MachinePolicy: machineFixed, Cwd: targetCwd,
			Launcher: taskLauncher, Runtime: resolved.Runtime, Channel: resolved.Channel, Tier: resolved.Preset,
			Model: taskModel, Effort: resolved.Effort, Speed: resolved.Speed, Permission: effectivePerm, Dispatch: dispatch,
			PlacementConstraints: pc, ToolEnv: maps.Clone(todo.ToolEnv),
			Readonly: effectivePerm == "plan", BoundaryConstraints: bc.Clone(), Continues: todo.ID, ReuseTodo: todo.ID, TodoID: todo.ID,
			OwnerStarted: true, HandoffOperationID: opID, preservePermission: true, Resolved: &resolvedCopy,
		},
	}, 0, "", nil
}

func (s *Service) executeOwnerTodoHandoff(ctx context.Context, todoID string, req todoHandoffPostRequest) (*TodoContextHandoff, int, string, error) {
	markUnchanged := s.todos.marks.Unchanged(todoID)
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, http.StatusServiceUnavailable, "todos_unavailable", errTodosUnavailable
	}
	req.OperationID, req.Machine, req.Launcher = strings.TrimSpace(req.OperationID), strings.TrimSpace(req.Machine), strings.TrimSpace(req.Launcher)
	req.Model, req.Effort = strings.TrimSpace(req.Model), strings.TrimSpace(req.Effort)
	req.Tier, req.Speed = strings.TrimSpace(req.Tier), strings.TrimSpace(req.Speed)
	req.Prompt, req.Permission = strings.TrimSpace(req.Prompt), strings.TrimSpace(req.Permission)
	if st, code, err := gates.ValidateOwnerHandoffRequest(req.Rerun, req.Regenerate, req.DeferOnMissingSources, req.Tier, req.Launcher, req.Prompt, req.expectedSource.SessionID, req.OperationID); err != nil {
		return nil, st, code, err
	}
	if !req.Preview {
		claim, claimErr := s.claimTodoTakeover(todoID)
		if claimErr == nil {
			defer s.tasks.starts.Finish(claim, proto.Session{}, false)
		}
		if req.OperationID != "" {
			existing, err := s.getTodoContextHandoffByOp(ctx, todoID, req.OperationID)
			if err != nil {
				return nil, http.StatusServiceUnavailable, "handoff_unavailable", err
			}
			if existing != nil {
				if dc.NeedsRecover(req.dispatchCheck, claimErr == nil, existing) {
					recovered, unavailable, rerr := dc.RecoveredHandoff(ctx, s.store(), existing, s.getTodoContextHandoffByOp, todoID, req.OperationID)
					if rerr != nil {
						if unavailable {
							return nil, http.StatusServiceUnavailable, "handoff_unavailable", rerr
						}
						return nil, http.StatusConflict, "dispatch_changed", rerr
					}
					existing = recovered
				}
				return replayOwnerHandoff(*existing, req.Rerun)
			}
		}
		if claimErr != nil {
			return nil, http.StatusConflict, "handoff_in_progress", claimErr
		}
	}
	if (req.Rerun || req.Tier != "" || req.Speed != "") && !s.collaborationRolesEnabled(ctx) {
		return nil, http.StatusConflict, "collaboration_roles_disabled", i18n.Err("assistant-model_profiles.err_roles_disabled")
	}
	todo, ok, err := s.todo(ctx, todoID)
	if err != nil {
		return nil, http.StatusServiceUnavailable, "handoff_unavailable", err
	}
	if !ok {
		return nil, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found")
	}
	plan, status, code, err := s.prepareOwnerTodoHandoff(ctx, todo, req)
	if err != nil {
		return nil, status, code, err
	}
	task := &plan.task
	if req.ownerTakesUp {
		task.handedOver = func(Todo) bool { return markUnchanged() } // a mark put on since the owner asked stays
	}
	if req.Rerun {
		original, err := s.todoRerunPrompt(ctx, todo)
		if err != nil {
			return nil, http.StatusServiceUnavailable, "handoff_unavailable", err
		}
		if original == "" {
			return nil, http.StatusConflict, "rerun_request_unavailable", i18n.Err("assistant-machine_handoff.rerun_request")
		}
		task.Prompt, task.freshRerun = original, true
	}
	if brief, ok := s.briefOfTodo(todoID); ok {
		task.Brief = &brief
	} else if !req.Preview && !req.DeferOnMissingSources && !req.Rerun {
		brief, err := s.ensureTaskBrief(ctx, todo)
		if err != nil {
			return nil, http.StatusServiceUnavailable, "handoff_unavailable", err
		}
		task.Brief = &brief
	}
	if task.Brief != nil {
		task.DoneWhen = task.Brief.Criteria
		task.BoundaryConstraints = proto.MergeBoundaryConstraints(task.BoundaryConstraints, task.Brief.BoundaryConstraints)
		if task.Resolved != nil {
			task.Resolved.BoundaryConstraints = task.BoundaryConstraints.Clone()
		}
	}
	snapshot := s.continuationSnapshot(ctx, todo, plan.pred, *task, plan.targetLauncher, plan.targetAgent, task.HandoffOperationID, false)
	if req.Preview {
		return &snapshot, http.StatusOK, "", nil
	}
	if req.DeferOnMissingSources && len(snapshot.MissingSources) > 0 {
		return &snapshot, http.StatusConflict, "missing_sources", fmt.Errorf("handoff deferred: %d source(s) missing or truncated", len(snapshot.MissingSources))
	}

	saved, created, err := s.persistTodoContextHandoff(ctx, snapshot)
	if err != nil {
		return nil, http.StatusServiceUnavailable, "handoff_persist_failed", err
	}
	if !created {
		return replayOwnerHandoff(saved, req.Rerun)
	}
	task.HandoffID = string(saved.ID)
	todo, err = s.recheckContinuationSnapshot(ctx, task, saved)
	if err != nil {
		return s.finishOwnerHandoff(ctx, saved, handoffLaunchResult{
			status: http.StatusConflict, code: continuationBlockerCode(err, "handoff_blocked"), err: err,
		})
	}
	if s.agentTasks(ctx) {
		s.ensureSupervisor(ctx, todoID)
	}
	if req.dispatchCheck != nil {
		ctx, err = s.dispatchExecutor().Reserve(ctx, saved, req.dispatchCheck)
		if err != nil {
			return s.finishOwnerHandoff(ctx, saved, handoffLaunchResult{status: http.StatusConflict, code: "dispatch_changed", err: err})
		}
	}
	replacementRun := dc.ReplacementRun(ctx, s.store(), todoID, req.qualityNext)
	stopped, err := s.stopContinuedTaskAgents(ctx, todo)
	if err != nil {
		return s.finishOwnerHandoff(ctx, saved, handoffLaunchResult{
			status: http.StatusConflict, code: continuationBlockerCode(err, "workspace_not_quiescent"), err: err,
		})
	}
	h, status, code, err := s.finishOwnerHandoff(ctx, saved, s.launchOwnerContinuation(ctx, task, todo, stopped, plan.targetAgent))
	if err == nil && req.qualityNext {
		if writeErr := dc.RecordReplacement(ctx, s.store(), todoID, task.HandoffOperationID, h, task.dispatchTarget, replacementRun); writeErr != nil {
			s.logf("dispatch handoff evidence unavailable: %T", writeErr)
		}
	}
	return h, status, code, err
}

func replayOwnerHandoff(saved TodoContextHandoff, rerun bool) (*TodoContextHandoff, int, string, error) {
	if (saved.Strategy == handoffStrategyOriginalRerun) != rerun {
		return nil, http.StatusConflict, "handoff_operation_conflict", i18n.Err("assistant-machine_handoff.handoff_action_changed")
	}
	return &saved, http.StatusOK, "", nil
}

type handoffLaunchResult struct {
	status  int
	code    string
	err     error
	machine string
	session string
	agent   string
}

func (s *Service) launchOwnerContinuation(ctx context.Context, task *PlanTask, todo Todo, stopped []TodoAgent, targetAgent string) handoffLaunchResult {
	defer s.releaseTaskWorkspace(task.TodoID)
	start, cancel := context.WithTimeout(ctx, task.planStartTimeout())
	mid, sid, err := s.startTaskAgent(start, task, false)
	cancel()
	if err != nil {
		if taskStartUnconfirmed(err) {
			return handoffLaunchResult{status: http.StatusAccepted, code: "delivery_unknown", err: err}
		}
		return handoffLaunchResult{status: http.StatusConflict, code: "target_start_rejected", err: err}
	}

	// The predecessor links survive a definite rejection. Change the task's round only
	// once the usual start pipeline has confirmed a replacement.
	link, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	result := handoffLaunchResult{status: http.StatusServiceUnavailable, machine: mid, session: sid, agent: cmp.Or(task.startedAgent, targetAgent)}
	if err := s.releaseStoppedAgents(link, todo.ID, stopped); err != nil {
		result.code, result.err = "release_failed", fmt.Errorf("replacement started but releasing the predecessor links failed: %w", err)
		return result
	}
	if todo.DoneAt != nil {
		if err := s.reopenTodo(link, todo.ID); err != nil {
			result.code, result.err = "reopen_failed", fmt.Errorf("replacement started but reopening the to-do failed: %w", err)
			return result
		}
	}
	s.startSupervisionRound(link, todo.ID)
	s.restage(link, todo.ID, func(st *todoStage) {
		st.NoReportChannelSessions = taskapp.RecordNoReportChannel(st.NoReportChannelSessions, s.canonical(mid), sid, task.verifiedReportChannel)
	})
	if err := s.linkPlanAgent(link, *task, mid, sid, false); err != nil {
		// Retain the same confirmed session if the first link write failed.
		if err := s.linkPlanAgent(link, *task, mid, sid, false); err != nil {
			result.code, result.err = "link_failed", fmt.Errorf("replacement started but linking it to the to-do failed: %w", err)
			return result
		}
	}
	result.status = http.StatusOK
	return result
}

func (s *Service) finishOwnerHandoff(ctx context.Context, saved TodoContextHandoff, result handoffLaunchResult) (*TodoContextHandoff, int, string, error) {
	status, detail := gates.ClassifyHandoffDelivery(result.err, result.status, result.session, handoffDeliveryAccepted, handoffDeliveryRejected, handoffDeliveryUnknown)
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	updated, err := s.recordTodoHandoffDelivery(write, string(saved.ID), result.machine, result.session, result.agent, status, detail)
	if err != nil {
		return &saved, http.StatusServiceUnavailable, "handoff_delivery_record_failed",
			errors.Join(result.err, fmt.Errorf("record handoff delivery: %w", err))
	}
	if result.status == http.StatusAccepted {
		result.err = nil // the saved handoff carries the unconfirmed outcome
	}
	return &updated, result.status, result.code, result.err
}

func continuationBlockerCode(err error, fallback string) string {
	var blocker handoffBlockerError
	if errors.As(err, &blocker) {
		return blocker.code
	}
	return fallback
}

func (s *Service) continuationSnapshot(ctx context.Context, todo Todo, pred todoPredecessorInfo, task PlanTask, launcher, agent, operationID string, refresh bool) TodoContextHandoff {
	var supersedes assistantwire.TodoHandoffID
	if prev := s.latestTodoContextHandoff(ctx, todo.ID); prev != nil {
		supersedes = prev.ID
	}
	targetModel := task.Model
	targetTier := task.Tier
	if task.Resolved != nil {
		targetModel = cmp.Or(task.Resolved.EffectiveModel(), targetModel)
		targetTier = cmp.Or(task.Resolved.Preset, targetTier)
	}
	targetContext := task.Context
	if targetTier != "" && !task.freshRerun && s.collaborationRolesEnabled(ctx) {
		if catalog, err := s.models().ActiveTiers(ctx); err == nil && catalog != nil {
			targetContext += "\n" + catalog.Tiers[targetTier].Prompt
		}
	}
	return s.buildTodoContextHandoff(ctx, todoHandoffBuildInput{
		todo: todo, source: pred, brief: task.Brief, operationID: operationID, supersedesID: supersedes,
		targetMachine: task.Machine, targetLauncher: launcher, targetAgent: agent, targetCwd: taskRunDir(task),
		targetModel: targetModel, targetTier: targetTier, prompt: task.Prompt, context: targetContext,
		continuesWhy: task.ContinuesWhy, rerun: task.freshRerun, refresh: refresh,
	})
}

// prepareContinuationHandoff runs under the plan's takeover claim, before any predecessor is stopped.
func (s *Service) prepareContinuationHandoff(ctx context.Context, task *PlanTask, todo Todo) (*TodoContextHandoff, error) {
	pred, found := s.todoPredecessor(ctx, todo)
	if !found {
		return nil, nil
	}
	// Once the start claim ends, the node may still be creating the replacement. A fresh
	// plan would have a different operation ID and could launch a second Agent.
	history, err := s.listTodoContextHandoffs(ctx, todo.ID)
	if err != nil {
		return nil, err
	}
	if len(history) > 0 && (history[0].DeliveryStatus == handoffDeliveryUnknown ||
		history[0].DeliveryStatus == handoffDeliveryPending && string(history[0].ID) != task.HandoffID) {
		return nil, i18n.Err("assistant-machine_handoff.prior_unconfirmed")
	}
	launcher := s.models().StartLauncher(ctx, strings.TrimSpace(task.Launcher))
	agent := s.models().LauncherAgent(ctx, task.Machine, launcher)
	model := strings.TrimSpace(task.Model)
	tier := task.Tier
	if keep := s.taskKeep(ctx, task); keep != nil || (task.Resolved == nil && task.Tier != "") {
		resolved, _, _, _, err := s.resolvePlanTask(ctx, task, launchadapt.DraftFromTaskPlan, keep)
		if err != nil {
			return nil, err
		}
		launcher, agent = cmp.Or(resolved.LegacyLauncher, resolved.Runtime, launcher), cmp.Or(resolved.Runtime, agent)
		model = cmp.Or(resolved.EffectiveModel(), model)
		tier = cmp.Or(resolved.Preset, tier)
	} else if task.Resolved != nil {
		launcher = cmp.Or(task.Resolved.LegacyLauncher, task.Resolved.Runtime, launcher)
		agent = cmp.Or(task.Resolved.Runtime, agent)
		model = cmp.Or(task.Resolved.EffectiveModel(), model)
		tier = cmp.Or(task.Resolved.Preset, tier)
	}
	opID, refresh := task.HandoffOperationID, false
	if opID == "" {
		if s.classifyContinuationSwitch(ctx, pred, task.Machine, launcher, agent, model, tier).any() {
			task.HandoffOperationID = "op_" + randomHex(12)
			opID = task.HandoffOperationID
		} else {
			// Same machine, launcher, Agent, model and role: a clean session still loses the predecessor's
			// decisions, diff and gaps, so an explicit continuation refreshes its context instead of silently
			// dropping the handoff. It is not a provider switch: the existing approval, readonly-role and
			// permission gates are unchanged.
			refresh = true
			opID = "op_" + randomHex(12)
		}
	}
	// An older waiting plan may omit a permission. Bind it to the predecessor before
	// the launcher's defaults can fill it, and keep an explicitly read-only plan read-only.
	task.Permission = cmp.Or(task.Permission, pred.permission(), "default")
	task.Readonly = task.Readonly || dispatchcap.ReadonlyIntent(false, task.Permission, task.Capability)
	task.preservePermission = true
	if refresh && task.HandoffID != "" {
		// A retried refresh reuses the artifact built against the same predecessor.
		if saved, err := s.getTodoContextHandoff(ctx, task.HandoffID); err == nil && saved != nil && saved.TodoID.String() == todo.ID {
			return saved, nil
		}
	}
	snapshot := s.continuationSnapshot(ctx, todo, pred, *task, launcher, agent, opID, refresh)
	saved, _, err := s.persistTodoContextHandoff(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	task.HandoffID = string(saved.ID)
	return &saved, nil
}

func (s *Service) stopPlannedPredecessor(ctx context.Context, conversation string, task *PlanTask) ([]TodoAgent, error) {
	todo, err := s.taskTodoForConversation(ctx, conversation, task.ReuseTodo)
	if err != nil {
		return nil, err
	}
	if !task.startAllowOverlap && supersededContinuation(task.startPlanCreatedAt, todo) {
		return nil, taskapp.NotReusable(task.ReuseTodo, "it is already done")
	}
	if s.planRequestGate(*task) != "" || s.requestStartPending(ctx, todo) {
		return nil, i18n.Err("assistant-tasks.request_new_plan")
	}
	if err := s.heldByStart(ctx, todo, true); err != nil {
		return nil, err
	}
	if task.Brief != nil {
		if err := s.checkContinuationScope(task); err != nil {
			return nil, err
		}
	}
	snapshot, err := s.prepareContinuationHandoff(ctx, task, todo)
	if err != nil {
		return nil, err
	}
	if snapshot == nil {
		return s.stopContinuedTaskAgents(ctx, todo)
	}
	todo, err = s.recheckContinuationSnapshot(ctx, task, *snapshot)
	if err != nil {
		return nil, err
	}
	return s.stopContinuedTaskAgents(ctx, todo)
}

func (s *Service) rejectPlannedHandoff(ctx context.Context, task *PlanTask, cause error) {
	s.recordPlannedHandoff(ctx, task, task.Machine, "", handoffDeliveryRejected, cause.Error())
}

func (s *Service) recordPlannedHandoff(ctx context.Context, task *PlanTask, mid, sid, status, detail string) {
	taskapp.RecordPlannedHandoff(ctx, taskFailTimeout, cmp.Or(task.TodoID, task.ReuseTodo), task.HandoffID, mid, sid, task.startedAgent, status, detail,
		s.recordTodoHandoffDelivery, s.logf)
}

func (s *Service) recheckContinuationSnapshot(ctx context.Context, task *PlanTask, snapshot TodoContextHandoff) (Todo, error) {
	todo, ok, err := s.todo(ctx, snapshot.TodoID.String())
	if err != nil {
		return Todo{}, err
	}
	if !ok {
		return Todo{}, errors.New("to-do disappeared during handoff")
	}
	pred, ok := s.todoPredecessor(ctx, todo)
	if !ok || pred.agent.MachineID != snapshot.SourceMachine.String() || pred.agent.SessionID != snapshot.SourceSession.String() {
		return Todo{}, handoffBlockerError{code: "source_changed", msg: i18n.Err("assistant-machine_handoff.agent_changed").Error()}
	}
	if err := s.checkContinuationScope(task); err != nil {
		return Todo{}, err
	}
	if err := checkHandoffBrief(task, snapshot); err != nil {
		return Todo{}, err
	}
	// The predecessor can change modes while the transcript and workspace are read.
	if live, ok := s.session(ctx, snapshot.SourceMachine.String(), snapshot.SourceSession.String()); ok && live.PermissionMode != "" {
		pred.session, pred.hasSess = live, true
	}
	if snapshot.Strategy == handoffStrategySameProfileRefresh {
		// A same-profile refresh only carries context from the predecessor to a clean session. It is not a provider
		// switch, so the plan's own gates (explicit permission for escalation, owner Start for a writable
		// continuation, readonly roles and unresolved approvals checked before the plan start) stay in force.
		return todo, nil
	}
	return todo, s.checkContinuationPermission(ctx, todo, pred, task.Machine, task.Permission, task.Readonly, task.ReadonlyOwnerApproved || ownerStarts(ctx))
}

func checkHandoffBrief(task *PlanTask, snapshot TodoContextHandoff) error {
	if snapshot.BriefRevision != "" && snapshot.BriefRevision != handoffBriefRevision(task.Brief) {
		return continuationScopeChanged(task.Continues)
	}
	return nil
}

// The manager supplies the checked owner handoff path. Advice cannot select
// a launcher or send text to a worker.
func (s *Service) dispatchExecutor() *dc.Executor {
	return dc.NewExecutor(s.ext, s.store(), s.readTodoRun, s.getDispatchMode, s.ReworkProfile, s.ReworkRouting,
		func(id, machine, session string) ([]string, bool) {
			todo, ok := s.todoNow(id)
			if !ok {
				return nil, false
			}
			return settledTodoView(todo).Criteria(machine, session)
		},
		func(ctx context.Context, id, key string, next models.TierCandidate, brief string, check func(context.Context) error) (string, string, error) {
			req := todoHandoffPostRequest{OperationID: "dispatch_" + key, Launcher: next.Launcher, Model: next.Model, Effort: next.Effort, Prompt: brief, DeferOnMissingSources: true, dispatchCheck: check}
			h, _, _, err := s.executeOwnerTodoHandoff(ctx, id, req)
			return dc.HandoffTarget(h, err)
		})
}
