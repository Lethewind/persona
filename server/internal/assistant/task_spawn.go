package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type taskSpawnLaunchKey struct{}

func (s *Service) withRoleInstruction(ctx context.Context, agent, prompt string, pick *models.TierPick) string {
	if pick == nil || pick.Tier.Prompt == "" || !s.collaborationRolesEnabled(ctx) {
		return prompt
	}
	return agentprompt.WithContext(agent, prompt, pick.Tier.Prompt)
}

// taskSpawn keeps a separate coding session on its caller's task. Unlike a leader's task_plan, it creates no task,
// role or supervision level. The node supplies the caller; none of those identities come from tool arguments.
func (s *Service) taskSpawn(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	a, err := assistantwire.DecodeTaskSpawn(args, s.collaborationRolesEnabled(ctx))
	if err != nil {
		return "", err
	}
	machine = s.canonical(machine)
	// A read-only collaboration role confines the child even when the parent session is writable: no explicit
	// permission is part of a task_spawn, so the role's contract settles it to Plan instead of failing the handoff.
	roleReadonly := false
	if _, roleTier, found, err := s.models().RolePolicy(ctx, a.Tier); err == nil && found && roleTier.Readonly {
		roleReadonly = true
	}
	t, ok := s.spawnTask(ctx, machine, session)
	if !ok {
		return "", errors.New("task_spawn requires an active Agent on an open supervised task; ask your supervisor to assign one")
	}
	// One supervised handoff layer (#11999): a session already linked as a spawned child does the work itself and
	// cannot hand out another supervised session. Discovery uses the same decision (spawnTools).
	if spawnedCaller(t, machine, session) {
		return "", fmt.Errorf("task_spawn is limited to one supervised handoff layer: you are a spawned child of task %s (%s); do this part of the work here, with your own in-session subagents if it splits, or report to your supervisor (report_to_supervisor) if another supervised task is needed. Nothing was started", t.ID, t.Title)
	}
	// Resolve the current assignment once: its prompt is the verbatim-copy baseline, and it also supplies the
	// permission/model when this caller is that assignment's own Agent. No bound plan (including an ambiguous
	// binding) falls back to Todo.Notes per #11999; a real plan read failure fails closed instead of comparing
	// against stale text.
	plan, planIndex, planErr := s.currentPlanAssignment(ctx, t)
	if planErr != nil && !errors.Is(planErr, errTaskNotInPlan) {
		return "", errors.New("task_spawn cannot read this task's current assignment; nothing was started; ask your supervisor, do not retry")
	}
	parentAssignment := t.Notes
	if planErr == nil && planIndex >= 0 && planIndex < len(plan.Tasks) {
		parentAssignment = plan.Tasks[planIndex].Prompt
	}
	// Refuse a verbatim copy of the caller's persisted assignment: the child must get a bounded subtask, not the
	// whole parent assignment. Exact trimmed equality only; scope narrowing with background kept still passes.
	if strings.TrimSpace(parentAssignment) == a.Prompt {
		return "", errors.New("task_spawn refuses a prompt identical to the parent assignment: give the child a bounded subtask with its scope, what not to do, and the evidence to return rather than copying the whole assignment; ask your supervisor if the whole task must be re-run. Nothing was started")
	}
	parent, ok := s.session(ctx, machine, session)
	if !ok || parent.Assistant || parent.Cwd == "" || parent.Launcher == "" {
		return "", errors.New("Persona cannot verify this Agent's directory and launcher; ask your supervisor, nothing was started")
	}
	ceiling, source := s.callerCapabilityCeiling(ctx, machine, session)
	assigned := false
	for _, agent := range t.Agents {
		if agent.MachineID == machine && agent.SessionID == session && agent.active() &&
			(agent.Source == "manual" || agent.Source == sourceLeader || agent.Source == sourceWorker) {
			assigned = true
		}
	}
	var assignment *PlanTask
	if assigned && planErr == nil && planIndex >= 0 && planIndex < len(plan.Tasks) && plan.Tasks[planIndex].Machine == machine {
		assignment = &plan.Tasks[planIndex]
	}
	if roleReadonly {
		ceiling = "readonly"
	}
	assignedMode := ""
	if assignment != nil {
		assignedMode = firstNonEmpty(assignment.StartPermission, assignment.Permission)
	}
	mode := dispatchcap.SpawnMode(ceiling, parent.PermissionMode, assignedMode)
	project := t.Project
	if project == "" {
		if _, d, ok := s.directionForTodo(ctx, t); ok {
			project = d.Project
		}
	}
	assignmentLauncherDefault := assignment != nil && assignment.LauncherDefaultModel && s.models().StartLauncher(ctx, assignment.Launcher) == parent.Launcher
	parentModel := s.taskSpawnModel(ctx, machine, parent, assignment)
	parentDefaults := assistantwire.LaunchDefaultsInput{
		Machine:    machine,
		Workdir:    parent.Cwd,
		Launcher:   parent.Launcher,
		Model:      parentModel,
		Effort:     parent.Effort,
		Capability: mode,
	}
	if parentResolved, ok := s.resolvedLaunchFor(ctx, machine, session); ok && (parent.Launcher == "" || parentResolved.LegacyLauncher == "" || parentResolved.LegacyLauncher == parent.Launcher) {
		parentDefaults = parentResolved.DefaultsInput()
		parentDefaults.Machine = machine
		parentDefaults.Workdir = parent.Cwd
		parentDefaults.Launcher = firstNonEmpty(parent.Launcher, parentResolved.LegacyLauncher)
		parentDefaults.Model = firstNonEmpty(parentModel, parentResolved.EffectiveModel())
		parentDefaults.Effort = firstNonEmpty(parent.Effort, parentResolved.Effort)
		parentDefaults.Capability = mode
	}
	launcherDefault := assignmentLauncherDefault || parent.RequestedModel != nil && *parent.RequestedModel == ""
	if launcherDefault {
		parentDefaults.Model = ""
	}
	caller := assistantwire.LaunchCallerInput{Ceiling: ceiling, CeilingSource: source, ParentMachine: machine, ParentSession: session, Outbound: "allowed"}
	child := PlanTask{TodoID: t.ID, Project: project, Supervisor: t.Supervision.Supervisor,
		Title: a.Title, Prompt: a.Prompt, Machine: machine, Cwd: parent.Cwd,
		Launcher: parent.Launcher, Model: parentDefaults.Model, Effort: parent.Effort,
		Permission: mode, Readonly: mode == "plan", preservePermission: true, spawnedSubagent: true,
		LauncherDefaultModel: launcherDefault}
	if roleReadonly {
		child.Capability = "readonly"
	}
	child.DelegatedReadScopes, err = readAccess(s).Grant(ctx, machine, session, false, a.ReadScopes)
	if err != nil {
		return "", err
	}
	child.Tier = a.Tier
	override := a.OverridesExecution()
	if override {
		if child.Tier != "" {
			child.Launcher, child.Model, child.Effort = "", "", ""
			child.LauncherDefaultModel = false
		}
		if a.Model != "" {
			child.Model, child.LauncherDefaultModel = a.Model, false
		}
		child.Effort, child.Speed = firstNonEmpty(a.Effort, child.Effort), a.Speed
	} else if resolved, _, rerr := s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
		Draft:   assistantwire.LaunchDraftInput{Machine: machine, Workdir: parent.Cwd, Todo: t.ID, LegacyPermissionMode: mode, ReadonlyWork: mode == "plan"},
		DraftFn: launchadapt.DraftFromTaskSpawn, SpaceDefaults: &parentDefaults,
		FailClosedReadonly: true, Caller: caller, SkipModelDefaults: launcherDefault,
	}); rerr == nil {
		child.Resolved = &resolved
		child.Launcher = firstNonEmpty(resolved.LegacyLauncher, parent.Launcher)
		child.Model, child.Effort = firstNonEmpty(parentDefaults.Model, resolved.EffectiveModel()), resolved.Effort
	}
	if err := checkStopLossStart(s, ctx, t.ID, machine, child.Launcher, child.Model); err != nil {
		return "", fmt.Errorf("task_spawn: %w", err)
	}
	// A caller disconnecting must not abandon a start before its ownership is recorded.
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	startCtx = context.WithValue(startCtx, taskSpawnLaunchKey{}, caller)
	startCtx = budgetRuntime(s).WithChildTodoScope(startCtx, t.ID, t.Origin)
	mid, sid, err := s.startTaskAgent(startCtx, &child, false)
	// This path is not wrapped by runPlanTaskStart, so release the gate's claim itself once the child is linked or the
	// start has failed for good (by then the ledger carries the linked agent, or nothing runs).
	if child.admissionRelease != nil {
		defer child.admissionRelease()
	}
	if err != nil {
		return "", fmt.Errorf("task_spawn: %w; do not retry an uncertain start, ask your supervisor", err)
	}
	current, active := s.spawnTask(startCtx, machine, session)
	if !active || current.ID != t.ID {
		err = errors.New("the caller's task changed or closed during the start")
	} else {
		err = s.linkTodoAgentWithSource(startCtx, t.ID, mid, sid, a.Title, child.Cwd, child.startedAgent, "", "spawned", machine+"/"+session)
	}
	if err != nil {
		stopCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer stop()
		stopErr := s.call(stopCtx, mid, deviceSessionStop, map[string]any{"session_id": sid}, nil)
		return "", fmt.Errorf("child %s/%s was not linked: %w; stop result: %v; tell your supervisor", mid, sid, err, stopErr)
	}
	s.recordSubagentLink(mid, sid, machine, session, proto.SubagentOriginSpawned)
	if override && child.Resolved != nil {
		s.recordCustodyResolvedLaunch(startCtx, mid, sid, *child.Resolved, launchCustodyMeta{
			ParentMachine: machine, ParentSession: session, Origin: proto.SubagentOriginSpawned, TodoID: t.ID,
		})
	}
	if s.fleetOn() {
		go s.publishSessions(mid)
	}
	t, ok = s.ensureSupervisor(startCtx, t.ID)
	if !ok {
		return "", fmt.Errorf("child %s/%s was linked, but the task closed or lost its supervisor; tell your supervisor", mid, sid)
	}
	receipt := map[string]any{"machine_id": mid, "session_id": sid, "todo_id": t.ID,
		"supervisor": t.Supervision.Supervisor, "parent": machine + "/" + session}
	if override && child.Resolved != nil {
		receipt["launch"] = child.Resolved
	}
	out, _ := json.Marshal(receipt)
	return string(out), nil
}

// An assignment identifies its own Agent's model. Other managed sessions report the exact launch argument,
// including an empty value for the launcher's default. Only older or observed sessions need a catalog lookup.
func (s *Service) taskSpawnModel(ctx context.Context, machine string, parent proto.Session, assignment *PlanTask) string {
	if assignment != nil && s.models().StartLauncher(ctx, assignment.Launcher) == parent.Launcher {
		if assignment.LauncherDefaultModel {
			return ""
		}
		if assignment.Model != "" {
			return assignment.Model
		}
	}
	return s.models().InheritedSpawnModel(ctx, machine, parent)
}

func (s *Service) spawnTask(ctx context.Context, machine, session string) (Todo, bool) {
	t, ok := s.taskOf(ctx, machine, session)
	return t, session != "" && ok && !t.Cancelled() && t.Supervision != nil && t.Supervision.Supervisor != ""
}

// spawnedCaller reports whether the caller is an active to-do Agent linked as a task_spawn child. The source is the
// layer verdict (#11999): display ancestry, titles and directories never decide it.
func spawnedCaller(t Todo, machine, session string) bool {
	for _, a := range t.Agents {
		if a.MachineID == machine && a.SessionID == session && a.active() && a.Source == sourceSpawned {
			return true
		}
	}
	return false
}

func (s *Service) spawnTools(ctx context.Context, machine, session string) []proto.Tool {
	machine = s.canonical(machine)
	t, ok := s.spawnTask(ctx, machine, session)
	if !ok || spawnedCaller(t, machine, session) {
		return nil
	}
	if s.collaborationRolesEnabled(ctx) {
		return toolsNamed([]string{"task_spawn"})
	}
	tool := prompts.InheritedTaskSpawnTool(s.toolLanguage(ctx))
	return []proto.Tool{{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema}}
}
