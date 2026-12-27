package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/planproposal"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// queuedPlanReceipt describes a task whose start was not initiated. Exact blocker IDs are resolved to titles from the
// current to-do book; an unknown/deleted ID stays visible instead of being dropped.
func (s *Service) queuedPlanReceipt(t PlanTask) string {
	reason, labels := s.queuedPlanDetails(t)
	return dispatchguard.QueuedReceipt(t.Title, reason, labels)
}

// ---- the assistant's task_plan tool ----

// planTaskIn is a task as task_plan's arguments have it. Its todo_id is the todo to run on (PlanTask.ReuseTodo); the
// plan's own todo_id, the todo a started task became, is the hub's to set, and the shallower field wins in JSON.
type planTaskIn struct {
	ReadScopes json.RawMessage `json:"read_scopes"`
	PlanTask
	taskContractInput
	TodoID        string   `json:"todo_id"`
	WritePrefixes []string `json:"write_prefixes,omitempty"`
	ForceParallel bool     `json:"force_parallel,omitempty"`
	ChangedFiles  []string `json:"changed_files,omitempty"`
}

// toolTaskPlanFrom is task_plan from the conversation sessionID running on machine (where its attachments are).
func (s *Service) toolTaskPlanFrom(ctx context.Context, machine, sessionID string, args json.RawMessage) (string, error) {
	return s.taskPlanFrom(ctx, machine, sessionID, args, nil)
}

// rolePolicyLookup caches one plan's role lookup, so several tasks naming the same role read the catalog once.
type rolePolicyLookup struct {
	name  string
	tier  models.ModelTier
	found bool
}

// enforceReadonlyRole applies a read-only collaboration role's contract while the plan is made: a task that names a
// write capability or permission mode is refused before a card exists, and one that names neither is locked to the
// read-only capability. The same contract is enforced again at the start (models.resolveLaunch), so a catalog change
// between the card and Start cannot widen it. A catalog read failure here is not made a plan failure: the start's
// resolution reports it.
func (s *Service) enforceReadonlyRole(ctx context.Context, t *PlanTask, cache map[string]rolePolicyLookup) error {
	return permconfirm.EnforceReadonlyRole(&t.Tier, s.collaborationRolesEnabled(ctx), &t.Readonly, &t.Capability, &t.Permission, &t.CallerPermission,
		func(tier string) (string, models.ModelTier, bool, error) {
			if l, ok := cache[tier]; ok {
				return l.name, l.tier, l.found, nil
			}
			n, rt, f, err := s.models().RolePolicy(ctx, tier)
			if err == nil {
				cache[tier] = rolePolicyLookup{name: n, tier: rt, found: f}
			}
			return n, rt, f, err
		})
}

// taskPlanFrom is task_plan from sessionID: a conversation (scope nil), or the agent of the task leader's task in scope,
// which plans workers beneath that task only and starts them at once (task_leader.go).
func (s *Service) taskPlanFrom(ctx context.Context, machine, sessionID string, args json.RawMessage, scope *leaderScope) (result string, returnErr error) {
	var schedulerWarnings []string
	ctx = context.WithValue(ctx, placementWarningsContextKey{}, &schedulerWarnings)
	defer func() {
		if returnErr == nil && len(schedulerWarnings) > 0 {
			raw, _ := json.Marshal(map[string]any{"warnings": schedulerWarnings})
			result += "\n" + string(raw)
		}
		if returnErr != nil && scope == nil {
			s.noteRoundOverlap(ctx, machine, sessionID, returnErr)
		}
	}()
	wait, err := agentwait.WaitDuration(args)
	if err != nil {
		return "", err
	}
	var a struct{ Tasks []PlanTask }
	var previewParents bool
	var contracts []taskContract
	lead := "" // optional initial leader assignment; omission keeps the planning lead or main
	if scope != nil {
		tasks, err := scope.workerTasks(args)
		if err != nil {
			return "", err
		}
		a.Tasks = tasks
	} else {
		var in struct {
			ReadScopes     json.RawMessage `json:"read_scopes"`
			Tasks          []planTaskIn    `json:"tasks"`
			Supervisor     string          `json:"supervisor"`
			PreviewParents bool            `json:"preview_parents"`
		}
		if err := taskapp.DecodePlanTasks(args, &in); err != nil {
			return "", err
		}
		previewParents = in.PreviewParents
		var err error
		if lead, err = s.planSupervisor(ctx, sessionID, in.Supervisor); err != nil {
			return "", err
		}
		for i, t := range in.Tasks {
			contract, err := t.validatedContract()
			if err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			contracts = append(contracts, contract)
			t.PlanTask.ReuseTodo = strings.TrimSpace(t.TodoID)
			t.PlanTask.Parent = "" // the hub's, set only for a task leader's workers
			t.PlanTask.Supervisor = lead
			t.PlanTask.readSelector = toolscope.Select(in.ReadScopes, t.ReadScopes)
			t.PlanTask.WriteScope = nil
			if len(t.WritePrefixes) > 0 || len(t.ChangedFiles) > 0 {
				t.PlanTask.WriteScope = &planWriteScope{WritePrefixes: t.WritePrefixes, ChangedFiles: t.ChangedFiles, ForceParallel: t.ForceParallel}
			}
			a.Tasks = append(a.Tasks, t.PlanTask)
		}
	}
	if len(a.Tasks) == 0 {
		return "", fmt.Errorf("tasks is empty")
	}
	if len(a.Tasks) > 8 {
		return "", fmt.Errorf("at most 8 tasks in one plan")
	}
	if scope != nil {
		if err := s.checkLeaderRoom(ctx, scope, len(a.Tasks)); err != nil {
			return "", err
		}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", fmt.Errorf("todos are unavailable: %v", err)
	}
	caller := sessionID
	if scope != nil {
		caller = scope.agent.SessionID
	}
	for i := range a.Tasks {
		task := &a.Tasks[i]
		task.DelegatedReadScopes, err = readAccess(s).Grant(ctx, s.canonical(machine), caller, scope == nil, task.readSelector)
		task.readSelector = nil
		if err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
	}
	if previewParents {
		return s.previewPlanParents(ctx, machine, sessionID, a.Tasks)
	}
	modelLed := s.modelLedOrchestration(ctx)
	// Inspect the original fields before goal clipping or any workspace/brief side effects.
	policyWarnings, err := s.checkPlanRepositoryDuplicatesForPolicy(ctx, a.Tasks, modelLed)
	if err != nil {
		return "", err
	}
	var origin *briefRecord
	for i := range a.Tasks {
		task := &a.Tasks[i]
		if task.Continues == "" && task.ReuseTodo == "" {
			if origin == nil {
				value := s.briefOrigin(ctx, machine, sessionID)
				origin = &value
			}
			if err := s.checkDispatchReuse(ctx, sessionID, *task, origin.Request); err != nil {
				return "", err
			}
		}
	}
	reused := map[string]bool{}
	modes := map[string]string{} // each computer's Claude Code default mode, read once for this plan
	rolePolicies := map[string]rolePolicyLookup{}
	dispatchSession := sessionID
	if scope != nil && scope.task.Origin != "" {
		dispatchSession = scope.task.Origin
	}
	quotaPreviews := make([]string, len(a.Tasks))
	requestedTerminalCleanup := false
	for i := range a.Tasks {
		t := &a.Tasks[i]
		t.WaitInputID = ""
		t.BackendStartDigest, t.Origin, t.ProposalDigest = "", "", ""
		t.WorkspaceError = nil
		requestedPermission := strings.TrimSpace(t.Permission)
		asked := requestedPermission // the caller's own, before read-only replaces it
		if t.Readonly && (requestedPermission != "plan" || t.Continues == "" && t.ReuseTodo == "") {
			asked = ""
		}
		callerPermission := asked
		t.CallerPermission = &callerPermission
		if err := s.enforceReadonlyRole(ctx, t, rolePolicies); err != nil {
			if prior, ok := s.todoNow(cmp.Or(strings.TrimSpace(t.Continues), strings.TrimSpace(t.ReuseTodo))); ok {
				s.observeReadonlyGuard(prior, sessionID)
			}
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.Continues, t.ContinuesWhy = strings.TrimSpace(t.Continues), clip(oneLine(t.ContinuesWhy), 300)
		t.LauncherDefaultModel = false // the hub's: a tool call cannot import another start's native-default choice
		t.StartPermission = ""
		t.PermissionSource, t.ExecutionDecisionID = "", ""
		t.PermissionConfirmation, t.PermissionDeferred, t.NativePermission = nil, false, ""
		t.RetryFromAgent, t.RetryFromAllowAll = "", false // a new plan cannot import another retry's provenance
		t.normalizeReadonlyPermission(readonlyModeOf(s.settings(ctx)))
		if _, err := s.previewRolePlan(ctx, *t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.TodoID, t.TodoWriteSeq, t.StartOpID, t.Error, t.ErrorCode, t.ErrorArgs, t.RetryWith, t.Prerequisites = "", 0, "", "", "", nil, nil, nil
		t.CoveredBy, t.Skipped = nil, false
		t.HandoffID, t.HandoffOperationID, t.handoffLauncherSwitch = "", "", false
		t.WorkspaceResolved, t.ReservedTodoID, t.WorkspaceInferred = nil, "", false
		t.OwnerStarted, t.OwnerRequestedVerified, t.OwnerDelivery, t.LaunchClaimID, t.StandingHoldPlanID, t.StandingConfirmedScopes = false, false, false, "", "", nil // the hub's: only the owner's Start / verified turn sets them
		t.MemoryTopic = nil                                                                                                                                            // the hub's: the plan's own confirmation decision sets it (below)
		t.ConfirmOutbound = nil
		t.RequestGate, t.Queue = "", nil
		requestedTerminalCleanup = requestedTerminalCleanup || t.CloseTabOnAccept || t.TerminalCleanup != "" || t.TerminalTarget != (taskTerminalTarget{}) || t.TerminalAuthorized
		t.CloseTabOnAccept, t.TerminalTarget, t.TerminalCleanup = false, taskTerminalTarget{}, ""
		t.TerminalAuthorized = false
		// The hub's too: the scheduled round this plan comes from is the hub's to tell (scheduledRoundOf, #8045).
		t.Schedule, t.ScheduleTitle, t.ScheduleBasis = "", "", ""
		// Reroute is hub-owned: drop any reroute a model passes in task_plan args, so healthyPlace seeds it only from a
		// real health detour and its first-detour guard keeps the true original machine (#2271).
		t.Reroute, t.Placement, t.Turn1Failover = nil, nil, nil
		t.Dispatch = nil // the hub's: written by the start that resolves the tier
		t.Resolved = nil // the hub's: written by launch.Resolve
		t.Title, t.Prompt, t.Cwd = strings.TrimSpace(t.Title), strings.TrimSpace(t.Prompt), strings.TrimSpace(t.Cwd)
		t.Machine = placementrank.NormalizeAutoMachine(t.Machine)
		if t.Continues != "" && t.Cwd == "" && t.Workspace != nil && t.Workspace.Mode == workspaceExisting {
			t.Cwd = t.Workspace.Existing
		}
		if err := validatePlacementForceReason(t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.Model = strings.TrimSpace(t.Model)
		t.Speed = strings.TrimSpace(t.Speed)
		t.Permission = strings.TrimSpace(t.Permission)
		if t.AgyMode != nil {
			v := strings.TrimSpace(*t.AgyMode)
			if !agentprompt.ValidAgyMode(v) {
				return "", fmt.Errorf("task %d: agy_mode %q must be empty, %q, %q or %q", i+1, *t.AgyMode, agentprompt.AgyModeBoost, agentprompt.AgyModeGoal, agentprompt.AgyModeTeamwork)
			}
			if v != "" {
				var extra []string
				if scope == nil {
					extra = append(extra, sessionID)
				} else {
					extra = append(extra, scope.task.Origin)
					if scope.task.Supervision != nil {
						extra = append(extra, scope.task.Supervision.Supervisor)
					}
				}
				if origin, guest := s.taskOriginAndGuestFor(ctx, t, extra...); guest || origin == OriginInbox {
					return "", fmt.Errorf("task %d: agy_mode is not allowed in %s conversations", i+1, agyRestrictionLabel(origin, guest))
				}
			}
			t.AgyMode = &v
		}
		if t.Pool = strings.TrimSpace(t.Pool); t.Pool != "" {
			if err := s.applyTaskPool(ctx, t); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			// The pool's mode counts as the one asked for: a continuation that switches provider does not
			// replace it with its predecessor's (below).
			asked = *t.CallerPermission
		}
		if err := s.normalizePlacementConstraints(ctx, t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if err := t.normalizeMachinePolicy(); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if err := s.normalizeDispatchWorkspace(ctx, machine, dispatchSession, t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if t.Host = strings.TrimSpace(t.Host); models.CheckStartHostName(t.Host) != nil {
			return "", fmt.Errorf("task %d: %w", i+1, models.CheckStartHostName(t.Host))
		}
		if t.OwnerStep = strings.TrimSpace(t.OwnerStep); !validOwnerStep(t.OwnerStep) {
			return "", fmt.Errorf("task %d: owner_step must be empty, %q, %q or %q", i+1, ownerStepMoney, ownerStepOutward, ownerStepIrreversible)
		}
		aud, err := todoAudience(t.Audience)
		if err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.Audience = aud
		t.DirectionID = strings.TrimSpace(t.DirectionID)
		if err := s.checkTodoDirectionLabel(ctx, t.DirectionID); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if len(t.BlockedByPR) > 0 {
			normPRs, err := parseBlockedByPRURLs(t.BlockedByPR)
			if err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			t.BlockedByPR = normPRs
		}
		if modelLed && scope == nil && strings.TrimSpace(t.Role) == "" {
			t.Role = "worker"
		}
		if err := t.checkRole(scope != nil); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if t.Machine == "" && (t.backendWorkspace() || t.containerWorkspace()) {
			return "", fmt.Errorf("task %d: workspace.backend and workspace.container require an explicit machine", i+1)
		}
		if t.ExpectMinutes < 0 {
			return "", fmt.Errorf("task %d: expect_minutes must be zero or a positive number of minutes", i+1)
		}
		t.DoneWhen, t.ExpectMinutes = cleanDoneWhen(t.DoneWhen), min(t.ExpectMinutes, 24*60)
		if t.Due, err = stallpolicy.NormalizeDue(t.Due, time.Now(), s.location(ctx), schedule.ReadToolTime, dayLayout); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.DueSource = "" // the hub's (plan_due.go)
		if t.Due != "" {
			t.DueSource = dueExplicit
		}
		if t.Title == "" || t.Prompt == "" || t.Cwd == "" && !t.backendWorkspace() && !s.canInferContainerWorkspace(ctx, *t) && !t.scratchWorkspace() && !t.spaceWorkspace() {
			return "", fmt.Errorf("task %d: title, prompt and cwd are required", i+1)
		}
		t.Brief = nil // the hub's (planBriefs below), never the tool call's
		t.Goal, t.OutOfBounds = clip(oneLine(t.Goal), 300), cleanDoneWhen(t.OutOfBounds)
		var parentBC *proto.BoundaryConstraints
		if scope != nil {
			parentBC = s.sessionBoundaryConstraints(ctx, scope.agent.MachineID, scope.agent.SessionID)
		}
		if t.BoundaryConstraints, err = gates.ValidatePlanBoundary(t.BoundaryConstraints, parentBC); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.StartedWhy = clip(oneLine(t.StartedWhy), 300)
		t.EstimateSource, t.EstimateEvidence = "", nil
		t.EstimateCalibration = true // hub-owned provenance of this tool's dispatch
		if t.Continues == "" || t.ExpectMinutes > 0 {
			t.ExpectMinutes, t.EstimateSource = automaticEstimate(t.ExpectMinutes, "")
		}
		if advisory, err := briefRequiredForPolicy(t, modelLed); err != nil && !(s.briefsOptional && t.Continues == "") {
			return "", fmt.Errorf("task %d (%s): %w", i+1, t.Title, err)
		} else if advisory != "" {
			policyWarnings = append(policyWarnings, advisory)
		}
		if scope == nil {
			if err := s.takeOver(ctx, sessionID, t, true); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			if t.ExecutionDecisionID != "" {
				asked = t.Permission
			}
		}
		t.InboxOptOut = false
		t.InboxHandoff = ""
		t.InboxMatch, t.InboxMatchText, t.InboxNotice, t.InboxCandidates = "", "", "", nil
		if err := s.planInboxSource(ctx, machine, sessionID, t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if err := t.ModelAliases.Validate(); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if scope == nil { // a task leader has none to give and keeps its task's project
			atts, err := cleanAttachments(t.Attachments)
			if err == nil {
				atts, err = s.checkAttachments(ctx, machine, sessionID, atts)
			}
			if err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			t.Attachments, t.Mentioned, t.AttachFrom = atts, s.mentionedAttachments(ctx, machine, sessionID, t.Prompt+"\n\n"+t.Context, atts), ""
			t.Project = s.inheritedProject(ctx, sessionID, t.Project) // #31854
			if t.Project, err = s.todoProject(ctx, t.Project); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
		}
		if len(t.Attachments)+len(t.Mentioned) > 0 {
			t.AttachFrom = machine
		}
		if t.Machine == "" {
			if s.autoTaskUsesAssistantWorkspace(ctx, t) {
				return "", fmt.Errorf("task %d: %w", i+1, i18n.Err("rpc-errors.agent_assistant_workspace"))
			}
			if err := s.checkPlanDirectory(ctx, *t); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			draftIn := assistantwire.LaunchDraftInput{
				Pool: t.Pool, Workdir: t.Cwd, Host: t.Host, Preset: t.Tier,
				Runtime: t.Runtime, Channel: t.Channel, Launcher: t.Launcher,
				Model: t.Model, Effort: t.Effort, Speed: t.Speed,
				Capability: t.Capability, LegacyPermissionMode: t.Permission,
				ReadonlyWork: t.Readonly, Todo: t.TodoID,
			}
			if err := s.models().PreflightTaskDraft(ctx, models.LaunchResolveReq{Draft: draftIn, Lang: s.lang(ctx), Space: s.taskDispatchSpace(ctx, t.Supervisor)}); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			if t.Continues != "" {
				if prevTodo, ok := s.todoNow(t.Continues); ok {
					if err := s.checkContinuationBlockers(ctx, prevTodo, t.Machine, t.Permission, t.Readonly, false, t.ReadonlyOwnerApproved); err != nil {
						return "", fmt.Errorf("task %d: %w", i+1, err)
					}
				}
			}
			if t.ReservedTodoID == "" {
				t.ReservedTodoID = firstNonEmpty(t.ReuseTodo, t.TodoID, "todo_"+randomHex(8))
			}
			continue
		}
		if !s.placeTask(ctx, t) {
			return "", fmt.Errorf("task %d: unknown machine %q (machines: %s)", i+1, t.Machine, s.machineIDs(ctx))
		}
		fitMachine, fitOK := s.machineByName(ctx, t.Machine)
		if fitOK && assistantWorkspace(fitMachine, t.Cwd) {
			return "", fmt.Errorf("task %d: %w", i+1, i18n.Err("rpc-errors.agent_assistant_workspace"))
		}
		if err := s.requireNodeBoundary(fitMachine, t.BoundaryConstraints); fitOK && err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if err := s.preflightPlacementMachineVerdict(ctx, t, t.Machine, true); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if strings.TrimSpace(t.Launcher) == "" {
			t.defaulted = true
		}
		preview, targetPtr, keep := *t, (*Device)(nil), s.taskKeep(ctx, t)
		if fitOK {
			targetPtr = &fitMachine
		}
		resolved, pick, fit, params, err := s.resolvePlanTask(ctx, &preview, launchadapt.DraftFromTaskPlan, keep, targetPtr)
		if err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if pick != nil && pick.QuotaNote != "" {
			quotaPreviews[i] = pick.QuotaNote
		}
		preview.Launcher = cmp.Or(resolved.LegacyLauncher, resolved.Runtime)
		if preview.Machine != t.Machine || s.previewHealthPlacement(ctx, &preview) {
			t.Placement = preview.Placement
		}
		t.Machine, t.Cwd, t.Why, t.Reroute = preview.Machine, preview.Cwd, preview.Why, preview.Reroute
		if t.Machine != fitMachine.ID {
			fitMachine, fitOK = s.machineByName(ctx, t.Machine)
		}
		if fitOK && assistantWorkspace(fitMachine, t.Cwd) {
			return "", fmt.Errorf("task %d: %w", i+1, i18n.Err("rpc-errors.agent_assistant_workspace"))
		}
		if err := s.checkPlanDirectory(ctx, *t); err != nil {
			// When a pool placed this task on a machine lacking the local directory, clone the linked repository if possible.
			if t.Pool != "" && (t.Workspace == nil || t.Workspace.Mode == workspaceNone) && s.taskCanCloneOnMachine(ctx, *t, t.Machine) {
				t.Workspace = &TaskWorkspace{Mode: workspaceNew}
			} else {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
		}
		takesModes, own := true, t.launchPick()
		if t.Machine != string(resolved.Machine) {
			targetPtr = nil
			if fitOK {
				targetPtr = &fitMachine
			}
			if resolved, _, fit, params, err = s.resolvePlanTask(ctx, t, launchadapt.DraftFromTaskPlan, keep, targetPtr); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
		} else {
			t.Resolved = preview.Resolved
		}
		// The Antigravity companion runs nothing but agy: a task that names it for another kind of launcher is refused
		// here, before any task is created, as agent_start refuses it, not when the task starts (#30253).
		if err := models.CheckHostLauncher(params, fit); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if err := s.checkRolePipelineMachine(ctx, *t, t.Machine, false, false); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.noteWhy(models.FormatLaunchNotices(resolved, s.lang(ctx)))
		if resolved.SwappedLauncher() {
			t.Launcher, t.Model, t.Effort = cmp.Or(resolved.LegacyLauncher, resolved.Runtime), resolved.EffectiveModel(), resolved.Effort
		}
		resolvedLauncher, configuredMode := cmp.Or(resolved.LegacyLauncher, resolved.Runtime), resolved.ConfiguredLegacyMode()
		// Evaluate continuation blockers and provider-switch handoff guards after healthyPlace and fitPlanTask have
		// resolved the actual landing machine, launcher and model (#12980, #26447).
		if t.Continues != "" {
			if prevTodo, ok := s.todoNow(t.Continues); ok {
				targetAgent := ""
				if fitOK {
					targetAgent = fit.Agent
				}
				sw := s.continuationSwitchKind(ctx, prevTodo, t.Machine, resolvedLauncher, targetAgent, resolved.EffectiveModel(), cmp.Or(resolved.Preset, t.Tier))
				providerSwitch := sw.any()
				if providerSwitch {
					if pred, ok := s.todoPredecessor(ctx, prevTodo); ok {
						srcPerm := cmp.Or(pred.permission(), "default")
						// A plan predecessor is always the read-only ceiling, even in prompt mode where
						// normalizeReadonlyPermission already replaced an explicit input with default.
						// A bypass predecessor keeps bypass only when no explicit mode was named and the
						// target runs allow-all; every other read-only source stays narrowed.
						inherit := asked == ""
						if t.Readonly {
							inherit = srcPerm == "plan" ||
								requestedPermission == "" && srcPerm == "bypassPermissions" && fitOK && fit.AllowAll()
						}
						if inherit {
							if grant, ok := s.continuationExecution(ctx, prevTodo, pred); !t.Readonly && ok {
								srcPerm = cmp.Or(grant.ExecutionMode, proto.ModeDefault)
							}
							t.Permission = srcPerm
							cp := t.Permission
							t.CallerPermission = &cp
							t.Resolved = nil
						}
					}
					if dispatchcap.ReadonlyIntent(t.Readonly, t.Permission, t.Capability) {
						t.Readonly = true
					}
					if t.Permission != "" || t.Readonly {
						t.preservePermission = true
					}
				}
				if t.ReadonlyScopeChange && !providerSwitch {
					t.ReadonlyOwnerApproved = s.freshReadonlyContinuation(ctx, machine, sessionID, prevTodo, t)
				}
				if err := s.checkContinuationBlockers(ctx, prevTodo, t.Machine, t.Permission, t.Readonly, providerSwitch, t.ReadonlyOwnerApproved); err != nil {
					return "", fmt.Errorf("task %d: %w", i+1, err)
				}
				if t.Readonly && fitOK && t.Resolved == nil {
					if _, _, _, _, err := s.resolvePlanTask(ctx, t, launchadapt.DraftFromTaskPlan, keep, &fitMachine); err != nil {
						return "", fmt.Errorf("task %d: %w", i+1, err)
					}
				}
				if providerSwitch {
					t.HandoffOperationID = "op_" + randomHex(12)
					t.handoffLauncherSwitch = sw.launcherChanged
				}
			}
		}
		if mode := dispatchcap.TaskWorkspaceMode(t.Capability, resolved, t.CallerPermission, t.Readonly); mode != "" && !t.preservePermission {
			t.Permission, t.preservePermission = mode, true
		}
		if fitOK {
			if !t.preservePermission && !dispatchcap.ExplicitCallerPermission(t.CallerPermission) {
				t.Permission = dispatchcap.TaskDefault(fit, t.Readonly, t.Permission, configuredMode, func() bool {
					return s.planCallerCapabilityCeiling(ctx, machine, sessionID) >= dispatchcap.PlanCeilingRank("full")
				})
			}
			// Check the caller's choices before saving a plan for a launcher with limited start options.
			if takesModes = fit.TakesModes(); !takesModes {
				if err := models.StartModesRefused(cmp.Or(t.Launcher, resolvedLauncher), fit.Agent, asked, own.Effort); err != nil {
					return "", fmt.Errorf("task %d: %w", i+1, err)
				}
				if asked != "" { // a work agent's, not refused: the card shows none, as none will run
					t.Permission = ""
				}
			}
			if !models.StartTakesEffort(fit.Agent) {
				t.Effort = ""
			}
		}
		// Unset: settled on the computer it lands on, so the card shows what will run (tasks_permission.go). An agent
		// that takes no mode gets none: a read-only task keeps its plan, which only says it is read-only.
		if t.Permission == "" && takesModes {
			t.Permission = s.taskPermission(ctx, t.Machine, modes)
		}
		if t.PermissionSource == "" && t.Permission != "" {
			t.PermissionSource = permconfirm.TaskModeSource(resolved, fit, t.Permission, s.settings(ctx).DefaultPermissionMode)
		}
		if err := s.resolveTaskWorkspace(ctx, t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if fitOK && (t.Workspace == nil || t.Workspace.Mode == workspaceNone || t.Workspace.Mode == workspaceExisting) {
			targetDir := t.Cwd
			if t.WorkspaceResolved != nil && t.WorkspaceResolved.Path != "" {
				targetDir = t.WorkspaceResolved.Path
			}
			if warn := managedworkspace.BaseDirDispatchWarning(s.settings(ctx).WorkspaceRules, fitMachine.Home, fitMachine.HomeReal, targetDir, t.Title); warn != "" {
				policyWarnings = append(policyWarnings, warn)
			}
		}
		s.resolveTaskRepo(ctx, t) // the kind planStartsAtOnce looks up
	}
	for i, t := range a.Tasks {
		if t.ReuseTodo == "" {
			continue
		}
		if reused[t.ReuseTodo] {
			return "", fmt.Errorf("task %d: todo_id %s is already the todo of another task in this plan", i+1, t.ReuseTodo)
		}
		reused[t.ReuseTodo] = true
		if t.Continues == "" {
			if _, err := s.reusableTodo(ctx, sessionID, t.ReuseTodo, false); err != nil {
				return "", fmt.Errorf("task %d: %v", i+1, err)
			}
		}
	}
	if scope == nil {
		for i := range a.Tasks {
			if err := s.planPieces(&a.Tasks[i]); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			a.Tasks[i].RequestGate = s.planRequestGate(a.Tasks[i])
		}
	}
	if err := s.planBriefsFromOrigin(ctx, machine, sessionID, a.Tasks, origin, contracts...); err != nil {
		return "", err
	}
	for i := range a.Tasks {
		if err := s.matchPlannedInbox(ctx, machine, sessionID, &a.Tasks[i]); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
	}
	turnProv := schedule.TurnUnknown
	if scope == nil {
		turnProv = s.schedule().TurnProvenance(ctx, machine, sessionID)
		ctx = schedule.WithTurnProvenance(ctx, machine, sessionID, turnProv)
	}
	hasWritable := slices.ContainsFunc(a.Tasks, func(t PlanTask) bool { return !t.Readonly && !s.pureReadOnlyRolePipeline(ctx, t) })
	if scope == nil && slices.ContainsFunc(a.Tasks, func(t PlanTask) bool { return t.UserRequested }) {
		// Separate owner-facing result delivery from dispatch authority before clearing unverified requests.
		for i := range a.Tasks {
			if a.Tasks[i].UserRequested && (a.Tasks[i].Readonly || turnProv != schedule.TurnScheduled) {
				a.Tasks[i].OwnerDelivery = true
			}
		}
		switch {
		case turnProv == schedule.TurnUnknown:
			for i := range a.Tasks {
				a.Tasks[i].UserRequested = false
			}
		case turnProv == schedule.TurnInteractive && s.verifiedOwnerRequestTurn(ctx, machine, sessionID):
			for i := range a.Tasks {
				a.Tasks[i].OwnerRequestedVerified = a.Tasks[i].UserRequested
			}
		default:
			var currentReq *BriefRequest
			var loadedCurrent bool
			for i := range a.Tasks {
				t := &a.Tasks[i]
				verified := t.UserRequested && t.Brief != nil && s.handedWords(sessionID, t.Brief.Request)
				if !verified && t.UserRequested && t.Continues != "" {
					if !loadedCurrent {
						origin := s.briefOrigin(ctx, machine, sessionID)
						currentReq, loadedCurrent = origin.Request, true
					}
					verified = s.handedWords(sessionID, currentReq)
				}
				t.UserRequested, t.OwnerRequestedVerified = verified, verified
			}
		}
	}
	orchestrates := scope == nil && s.planSupervisorOrchestrates(ctx, machine, sessionID, a.Tasks)
	var redact, confirmOutbound bool
	var space string
	if scope == nil {
		redact, confirmOutbound, space = s.applyPlanPrivacy(ctx, machine, sessionID, a.Tasks)
	}
	var round schedule.Task
	var inRound bool
	if scope == nil && !confirmOutbound {
		if round, inRound = s.schedule().ScheduledRoundOf(ctx, machine, sessionID); inRound && round.GrantEligible() && s.schedule().ClaudeConversation(ctx, machine, sessionID) {
			for i := range a.Tasks { // the card offers to let this schedule start these by itself
				a.Tasks[i].Schedule, a.Tasks[i].ScheduleTitle, a.Tasks[i].ScheduleBasis = round.ID, round.LabelIn(s.lang(ctx)), round.RunGrantBasis
			}
		}
	}
	if wait > 0 && len(a.Tasks) == 1 && scope == nil {
		a.Tasks[0].WaitInputID = "wait_" + randomHex(16)
	}
	for i := range a.Tasks {
		if a.Tasks[i].ReuseTodo == "" {
			s.applyTaskDispatchDefaults(ctx, sessionID, cmp.Or(a.Tasks[i].Supervisor, sessionID), &a.Tasks[i], nil)
		}
	}
	var reuseSpace *string
	if scope == nil {
		callerSpace := s.agentCallerSpace(ctx, machine, sessionID)
		reuseSpace = &callerSpace
	}
	dups := s.planDuplicates(ctx, a.Tasks, reuseSpace) // before the plan's own todos exist
	reuse := reuseHintText("task_plan", s.planReuseHints(ctx, sessionID, a.Tasks))
	conflictHints := s.planWriteScopeConflicts(ctx, a.Tasks)
	if len(policyWarnings) > 0 {
		conflictHints += "\n" + strings.Join(policyWarnings, "\n")
	}
	now := time.Now().UTC()
	p := &TaskPlan{ID: "plan_" + randomHex(6), Conversation: sessionID, Tasks: a.Tasks, State: planOpen, CreatedAt: now, UpdatedAt: now}
	var granted func() func(PlanTask) bool
	if inRound {
		granted = func() func(PlanTask) bool { return s.scheduleGrantCover(ctx, round, machine, sessionID) }
	}
	standingRevoked, _ := standingRevocationBlocksAutoStart(ctx, s, p.Tasks)
	if scope != nil && standingRevoked {
		return "", errors.New("standing authorization was revoked for a target directory; ask the owner to confirm this work in the main conversation")
	}
	step := planOwnerStep(p.Tasks)
	hardGate := confirmOutbound || step != "" || standingRevoked || requestedTerminalCleanup ||
		(scope == nil && hasWritable && turnProv == schedule.TurnUnknown) ||
		slices.ContainsFunc(p.Tasks, func(task PlanTask) bool { return task.RequestGate != "" || task.continuationNeedsOwner(orchestrates) })
	readonlyChange := slices.ContainsFunc(p.Tasks, func(t PlanTask) bool { return t.ReadonlyScopeChange })
	needsOwner := hardGate || readonlyChange
	var autoStartReasons []string
	if scope == nil && !needsOwner && !orchestrates {
		autoStartReasons = s.planAutoStartReasons(ctx, p.Tasks, granted)
	}
	automatic := scope == nil && !needsOwner && (orchestrates || autoStartReasons != nil)
	auditedFleet := false
	var pending *TaskPlan
	if scope == nil && !standingRevoked && !requestedTerminalCleanup {
		pending = s.pendingPlanForRelease(ctx, p)
	}
	if scope == nil && !automatic && !standingRevoked && !requestedTerminalCleanup {
		fresh := orchestrates && !slices.ContainsFunc(p.Tasks, func(t PlanTask) bool { return t.ReadonlyScopeChange && !t.ReadonlyOwnerApproved })
		eligible := !hardGate && (!hasWritable || turnProv == schedule.TurnInteractive) && (!readonlyChange || fresh) && s.planFleetAutonomyAllowed(ctx, machine, sessionID, space, p.Tasks)
		auditPlan := p
		if pending != nil {
			cp := *p
			cp.ID = pending.ID
			auditPlan = &cp
		}
		if (!readonlyChange || eligible) && s.tryAutonomousTaskPlan(ctx, machine, sessionID, confirmOutbound, step, auditPlan, eligible) {
			automatic, auditedFleet = true, eligible
			if readonlyChange {
				ctx = taskapp.WithAuditedStart(ctx, machine)
			}
		}
	}
	if scope == nil && !automatic {
		if err := s.refuseUnstartableCard(ctx, p, permconfirm.OutcomeNotSaved); err != nil {
			return "", err
		}
	}
	var replacement *TaskPlan
	if automatic && pending != nil {
		p.ID, p.CreatedAt, p.UpdatedAt = pending.ID, pending.CreatedAt, pending.UpdatedAt
		replacement = p
	}
	if automatic && replacement == nil { // #40773: strict start gate before save; p.ID keeps structured-plan approval
		preflight := ctx
		var admit *taskapp.ReadonlyClosedAdmit
		var caller autonomy.TrustDecision
		if scope == nil && orchestrates && !needsOwner && hasWritable && space == "" && !s.handedOver(sessionID) &&
			slices.ContainsFunc(p.Tasks, func(t PlanTask) bool { return !t.Readonly && len(t.DistinctFrom) > 0 }) && !s.sessionSpacePolicyBlocked(ctx, machine, sessionID) {
			caller = s.autonomousCaller(ctx, machine, sessionID)
			if caller.CanAdmitReadonlyClosedPlan() && s.trustedReadonlyFollowup(ctx, p.Tasks) {
				preflight, admit = taskapp.CollectReadonlyClosed(ctx)
			}
		}
		for i, task := range p.Tasks {
			if err := s.checkDispatchReuseAt(preflight, p.Conversation, p.ID, i, task, task.Brief.Request, true, false); err != nil {
				return "", err
			}
		}
		if ids := admit.MatchedTodoIDs(); len(ids) > 0 {
			if !s.autonomyEngine().RecordReadonlyClosedPlan(ctx, s.store(), caller, p.ID, len(p.Tasks), ids) {
				return "", i18n.Err(dispatchmatch.ReadonlyOverlapErrorKey(true), i18n.Args{"todo": ids[0]})
			}
			admit.Freeze(p.ID, machine)
			ctx = preflight
		}
	}
	if replacement == nil {
		if err := s.savePlan(ctx, p); err != nil {
			// A cancelled insert may have committed. Only a verified draft can be settled.
			if scope != nil {
				s.recordAutomaticStartFailure(ctx, p, nil, err)
			}
			return "", err
		}
	}
	showPlan := func(ctx context.Context, plan *TaskPlan) { s.appendPlanFeed(ctx, sessionID, plan, now) }
	if scope != nil { // no card: a leader's workers start at once, subject to the same standing-revocation gate
		started, err := s.startPlanWithReleaseOptions(ctx, p.ID, nil, false, &automaticPlanRelease{checkStanding: true, worker: true}, planStartOptions{})
		if err != nil {
			s.recordAutomaticStartFailure(ctx, p, nil, err)
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Queued %d worker(s) beneath your task %s for dispatch:\n", len(started.Tasks), scope.task.ID)
		for _, t := range started.Tasks {
			if t.Error != "" {
				fmt.Fprintf(&b, "- %s on %s: dispatch failed: %s\n", t.Title, t.Machine, t.Error)
			} else if t.Queue != nil {
				b.WriteString(s.queuedPlanReceipt(t))
				fmt.Fprintf(&b, " → todo %s on %s\n", t.TodoID, t.Machine)
			} else {
				fmt.Fprintf(&b, "- %s → todo %s on %s (dispatching)\n", t.Title, t.TodoID, t.Machine)
			}
		}
		b.WriteString("This is not confirmation that any agent started: you are told when one fails to start. A worker that has " +
			"report_to_supervisor reports to you in a message, and they cannot hand work on.")
		b.WriteString(s.planReceiptNotes(ctx, started.Tasks, dups, conflictHints))
		b.WriteString(quotaPreviewNotes(s.lang(ctx), started.Tasks, quotaPreviews))
		return b.String() + s.planReceiptLinks(ctx, started.Tasks), nil
	}
	var shareTurn *sharedelegation.VerifiedTurn
	if scope == nil && !inRound {
		if turn, ok := s.verifiedShareTurn(ctx, machine, sessionID); ok {
			shareTurn = &turn
		}
	}
	waitCard := func() (string, error) {
		if shareTurn != nil {
			s.recordTaskPlanShareOrigin(ctx, p.ID, shareTurn.Issuer(), shareTurn.OwnerSubject())
		}
		showPlan(ctx, p)
		s.broadcastEvent(ctx, assistantwire.TaskPlanEvent[*TaskPlan]{Type: assistantwire.TaskPlanChanged, Plan: s.planWithSpace(ctx, s.planWithSuggestion(ctx, p, s.lang(ctx)))})
		s.scheduleOpenPlanSuspectedRefresh(p.Conversation)
		var b strings.Builder
		fmt.Fprintf(&b, "Plan %s needs the user's Start on its card; nothing has started through this call.\n", p.ID)
		for _, t := range p.Tasks {
			fmt.Fprintf(&b, "- %s: waiting for the user to tap Start\n", t.Title)
			if t.ReadonlyScopeChange {
				tid := cmp.Or(t.Continues, t.ReuseTodo, t.TodoID)
				prev, _ := s.todoNow(tid)
				b.WriteString(i18n.T(s.lang(ctx), dispatchmatch.ReadonlyScopeWaitHintKey(prev.closedForGood()), i18n.Args{"todo": tid}) + "\n")
			}
		}
		b.WriteString("After the user taps Start, check the task cards or context snapshot for the outcome.")
		b.WriteString(s.planReceiptNotes(ctx, p.Tasks, reuse+dups, conflictHints))
		b.WriteString(quotaPreviewNotes(s.lang(ctx), p.Tasks, quotaPreviews))
		if _, talking := s.ownersPresent(time.Now())[sessionID]; talking {
			return b.String(), nil
		}
		if step == "" {
			return b.String(), nil
		}
		titles := make([]string, 0, len(p.Tasks))
		for _, t := range p.Tasks {
			titles = append(titles, t.Title)
		}
		l := s.lang(ctx)
		title := i18n.T(l, "assistant-tasks.plan_waiting", i18n.Args{"n": len(p.Tasks)})
		if len(titles) == 1 {
			title = i18n.T(l, "assistant-tasks.plan_waiting_single")
		}
		here := s.settings(ctx).MachineID
		machineName := "Persona"
		if m, ok := s.device(ctx, here); ok {
			machineName = m.Name
		}
		body := strings.Join(titles, i18n.T(l, "assistant-tasks.list_sep"))
		if redact {
			title, body = s.redactedNotice(ctx, l, space)
		}
		s.push(withCard(ctx, planCardSource(step)), Notification{CardID: p.ID, Subtitle: machineName, DeviceID: here, SessionID: sessionID, Title: title, Body: body})
		if lead != "" || s.supervisionRoleOf(ctx, sessionID).IsLeader() {
			s.lreports.plansDue.Store(true)
			s.directionsSoon()
		}
		return b.String(), nil
	}
	if !automatic {
		return waitCard()
	}
	var startOpts planStartOptions
	if shareTurn != nil {
		req := shareTurn.Request()
		startOpts.shareDelegation = &req
	}
	started, err := s.startPlanWithReleaseOptions(ctx, p.ID, nil, false, &automaticPlanRelease{replacement: replacement, checkStanding: true}, startOpts)
	if errors.Is(err, errStandingRequiresCard) {
		if err := s.refuseUnstartableCard(ctx, p, permconfirm.FallbackOutcome(replacement != nil)); err != nil { // its card must start too
			if replacement == nil { // a reused card stays as it was (startPlanWithReleaseOptions); a new one keeps the refusal
				s.recordAutomaticStartFailure(context.WithoutCancel(ctx), p, nil, err)
			}
			return "", err
		}
		if existing, lerr := s.loadPlan(ctx, p.ID); lerr == nil && existing.State == planOpen {
			p = existing
			return waitCard()
		}
		if replacement != nil {
			p.ID, p.State, p.CreatedAt, p.UpdatedAt = "plan_"+randomHex(6), planOpen, now, now
			if serr := s.savePlan(ctx, p); serr != nil {
				return "", serr
			}
		}
		return waitCard()
	}
	if replacement == nil {
		if err == nil {
			showPlan(ctx, started)
		} else {
			// The tool's cancellation must not prevent publishing the durable outcome.
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
			s.recordAutomaticStartFailure(recordCtx, p, nil, err)
			if current, loadErr := s.loadPlan(recordCtx, p.ID); loadErr == nil && current.State == planStarted {
				showPlan(recordCtx, current)
			}
			cancel()
		}
	}
	if err != nil {
		return "", err
	}
	var b strings.Builder
	supervisor := ""
	fmt.Fprintf(&b, "Queued %d task(s) for dispatch without asking (plan %s):\n", len(started.Tasks), started.ID)
	seat, _ := s.activeSupervisor(ctx, sessionID)
	for i, t := range started.Tasks {
		reason := "delegated by the direction lead"
		if orchestrates && !seat.IsDirection() {
			reason = "released by you as their supervisor"
		} else if !orchestrates && i < len(autoStartReasons) {
			reason = autoStartReasons[i]
		} else if auditedFleet {
			reason = cardpolicy.FleetAutonomyPlanReason
		} else if !orchestrates {
			reason = "autonomous policy"
		}
		if t.Error != "" {
			fmt.Fprintf(&b, "- %s: automatic dispatch failed (%s) on %s: %s\n", t.Title, reason, t.Machine, t.Error)
		} else if t.Queue != nil {
			b.WriteString(s.queuedPlanReceipt(t))
			fmt.Fprintf(&b, " Automatic release: %s; todo %s on %s.%s\n", reason, t.TodoID, t.Machine, dispatchcap.EchoTask(t.Resolved, t.Permission))
			if todo, ok := s.todoNow(t.TodoID); ok && todo.Supervision != nil {
				supervisor = todo.Supervision.Supervisor
			}
		} else {
			fmt.Fprintf(&b, "- %s: automatic start initiated (%s) → todo %s on %s (dispatching)%s\n", t.Title, reason, t.TodoID, t.Machine, dispatchcap.EchoTask(t.Resolved, t.Permission))
			if todo, ok := s.todoNow(t.TodoID); ok && todo.Supervision != nil {
				supervisor = todo.Supervision.Supervisor
			}
		}
	}
	b.WriteString("This is not confirmation that any agent started. Startup can still fail; the task cards and context snapshot show the outcome.")
	switch {
	case supervisor == "":
	case supervisor == sessionID:
		b.WriteString(" You supervise them: a supervision message comes when one needs you (review it with task_review).")
	case supervisor == s.settings(ctx).Main:
		b.WriteString(" The main conversation supervises them (its supervision messages and task_review); this conversation " +
			"gets a one-line notice with the task's link when each one ends.")
	default:
		fmt.Fprintf(&b, " Leader conversation %s supervises them: their supervision messages go there, and it reviews them with task_review.", supervisor)
	}
	b.WriteString(s.planReceiptNotes(ctx, started.Tasks, reuse+dups, conflictHints))
	links := s.planReceiptLinks(ctx, started.Tasks)
	if wait > 0 && len(started.Tasks) == 1 && scope == nil && started.Tasks[0].Error == "" && started.Tasks[0].Queue == nil {
		t := started.Tasks[0]
		receipt := s.waitAgentReply(ctx, b.String()+links, t.WaitInputID, wait, func(ctx context.Context) (string, string, error) {
			todo, ok, err := s.todo(ctx, t.TodoID)
			if !ok || err != nil {
				return "", "", nil
			}
			if todo.StartError != "" {
				return "", "", errors.New(todo.StartError)
			}
			if len(todo.Agents) > 0 {
				a := todo.Agents[len(todo.Agents)-1]
				return a.MachineID, a.SessionID, nil
			}
			return "", "", nil
		})
		if settled, err := s.loadPlan(ctx, started.ID); err == nil && len(settled.Tasks) == 1 && settled.Tasks[0].Dispatch != nil {
			return receipt + taskPlanRoutingNotes(s.lang(ctx), settled.Tasks), nil
		}
		return receipt + quotaPreviewNotes(s.lang(ctx), started.Tasks, quotaPreviews), nil
	}
	return b.String() + quotaPreviewNotes(s.lang(ctx), started.Tasks, quotaPreviews) + links, nil
}

// applyPlanPrivacy marks tasks with the privacy verdict on their words. redact is the space policy's; confirmOutbound is
// the verdict's, which also knows whether the plan stays inside the privacy boundary.
func (s *Service) applyPlanPrivacy(ctx context.Context, machine, sessionID string, tasks []PlanTask) (redact, confirmOutbound bool, space string) {
	var out strings.Builder
	for _, t := range tasks {
		out.WriteString(t.Title + "\n")
	}
	for _, t := range tasks {
		out.WriteString(t.Prompt + "\n" + t.Context + "\n\n")
	}
	targets := make([]outboundonce.PlanTarget, len(tasks))
	for i, t := range tasks {
		targets[i] = planTarget(t)
	}
	confirmOutbound, redact, space, u := s.outboundGate().Plan(ctx, machine, sessionID, out.String(), targets)
	if confirmOutbound && u.Known {
		for i := range tasks {
			tasks[i].MemoryTopic = slices.Clone(u.Categories)
		}
	}
	for i := range tasks {
		tasks[i].ConfirmOutbound = &confirmOutbound
	}
	return redact, confirmOutbound, space
}

// planTarget is where planned task t runs, as the outbound gate reads it.
func planTarget(t PlanTask) outboundonce.PlanTarget {
	space, existing := "", ""
	if t.spaceWorkspace() {
		space = t.Workspace.Space
	} else if t.Workspace != nil && t.Workspace.Mode == workspaceExisting {
		existing = t.Workspace.Existing
	}
	return outboundonce.NewPlanTarget(t.Machine, space, t.spaceWorkspace(), taskRunDir(t), existing, t.ReuseTodo)
}
func (s *Service) appendPlanFeed(ctx context.Context, sessionID string, plan *TaskPlan, now time.Time) {
	stored := *s.planWithSpace(ctx, plan)
	stored.Start = nil
	if _, err := s.appendFeedAt(ctx, sessionID, feedPlan, plan.ID, map[string]any{"plan": &stored}, now); err != nil {
		s.logf("task plan %s: feed: %v", plan.ID, err)
	}
}
func (s *Service) planReceiptNotes(ctx context.Context, tasks []PlanTask, startHints, conflicts string) string {
	return startHints + s.inboxPlanNotes(ctx, tasks) + conflicts + taskPlanEstimateNotes(tasks) +
		taskPlanDueNotes(tasks, s.location(ctx)) + taskPlanRoutingNotes(s.lang(ctx), tasks)
}
func (s *Service) planReceiptLinks(ctx context.Context, tasks []PlanTask) string {
	web := s.webBase(ctx)
	if web == "" {
		return ""
	}
	var links []string
	for _, task := range tasks {
		if todo, ok := s.todoNow(task.TodoID); ok {
			if link := tododir.ReceiptMarkdownLink(todo.Title, todoLink(web, todo.ID)); link != "" {
				links = append(links, link)
			}
		}
	}
	return tododir.PlanReceiptLinks(links)
}

// A supervisor can release a revised brief for the same work that was waiting for the owner or failed automatic
// admission. Keep that plan's card and use the newly authorized prompt.
func (s *Service) pendingPlanForRelease(ctx context.Context, release *TaskPlan) *TaskPlan {
	if len(release.Tasks) == 0 || slices.ContainsFunc(release.Tasks, func(t PlanTask) bool { return !canReusePendingCard(t) }) {
		return nil
	}
	plans, err := s.automaticReleasePlans(ctx, release.Conversation)
	if err != nil {
		return nil
	}
	var pending *TaskPlan
	for _, plan := range plans {
		// A batch waiting for the owner's Start keeps its own controls.
		singleOpen := plan.State == planOpen && len(plan.Tasks) == 1
		if (!singleOpen && !failedAutomaticRelease(plan)) || !slices.EqualFunc(plan.Tasks, release.Tasks, samePendingWork) {
			continue
		}
		if pending != nil {
			return nil
		}
		pending = plan
	}
	return pending
}
func failedAutomaticRelease(plan *TaskPlan) bool {
	return plan.State == planStarted && len(plan.Tasks) > 0 && !slices.ContainsFunc(plan.Tasks, func(t PlanTask) bool {
		return !t.automaticStartFailed || t.TodoID != "" || t.Skipped || t.CoveredBy != nil
	})
}
func canReusePendingCard(t PlanTask) bool {
	return t.Brief != nil && t.Brief.Request != nil && t.Brief.Request.Conversation != "" && t.Brief.Request.MessageID != "" &&
		t.TodoID == "" && t.ReuseTodo == "" && t.Continues == "" && t.Parent == "" && t.InboxItem == "" && t.Schedule == "" &&
		t.OwnerStep == "" && t.RequestGate == "" && len(t.MemoryTopic) == 0 && (t.ConfirmOutbound == nil || !*t.ConfirmOutbound)
}
func samePendingWork(pending, release PlanTask) bool {
	retry := pending.automaticStartFailed
	exclusions := distinctReasonMap(release)
	if _, excluded := exclusions[pending.ReservedTodoID]; !canReusePendingCard(pending) || excluded {
		return false
	}
	a, b := pending.Brief, release.Brief
	if retry {
		// Rewriting the explanation for an existing overlap or changing an exclusion can be part of retrying.
		// A plan that was waiting for the owner still requires the original scope and the stricter distinct-work guard.
		for _, old := range pending.DistinctFrom {
			if _, retained := exclusions[old.TodoID]; !retained {
				return false
			}
		}
	} else if len(pending.DistinctFrom) != 0 || !slices.Equal(a.OutOfBounds, b.OutOfBounds) {
		return false
	}
	return a.Request.Conversation == b.Request.Conversation && a.Request.MessageID == b.Request.MessageID && a.Request.Text == b.Request.Text &&
		pending.Title == release.Title && a.Goal == b.Goal && slices.Equal(a.DoneWhen, b.DoneWhen) &&
		a.WorkModeNow == b.WorkModeNow && a.CompletionModeNow == b.CompletionModeNow &&
		pending.Machine == release.Machine && pending.Cwd == release.Cwd && pending.Readonly == release.Readonly &&
		pending.Permission == release.Permission && pending.Project == release.Project && pending.DirectionID == release.DirectionID &&
		pending.Supervisor == release.Supervisor && pending.Role == release.Role && pending.PartOf == release.PartOf &&
		pending.Launcher == release.Launcher && pending.Model == release.Model && pending.Tier == release.Tier &&
		pending.Effort == release.Effort && pending.Speed == release.Speed && reflect.DeepEqual(pending.Ultracode, release.Ultracode) &&
		reflect.DeepEqual(pending.DelegatedReadScopes, release.DelegatedReadScopes) && reflect.DeepEqual(pending.AgyMode, release.AgyMode) &&
		pending.BoundaryConstraints.Equal(release.BoundaryConstraints) &&
		slices.Equal(pending.After, release.After) && reflect.DeepEqual(pending.BlockedByPR, release.BlockedByPR) &&
		reflect.DeepEqual(pending.Workspace, release.Workspace)
}

// Main and active supervisors can delegate to each other. Omission keeps the default assignment.
func applyTaskEdit(task *PlanTask, edit PlanTask) error {
	before := *task
	if err := applyPlanEdit(task, edit); err != nil {
		return planInvalid{err}
	}
	if before.OwnerStep == ownerStepIrreversible && irreversibleScopeChanged(before, *task, edit) {
		return planInvalid{i18n.Err("assistant-tasks.irreversible_plan_scope_changed")}
	}
	return nil
}
func (s *Service) planSupervisor(ctx context.Context, self, lead string) (string, error) {
	return permconfirm.CheckPlanSupervisor(self, lead, s.supervises(ctx, self),
		func(id string) bool { return s.isMain(ctx, id) },
		func(id string) error { return s.validateSupervisorLead(ctx, id) })
}

// applyPlanEdit takes what the user changed on the card; an empty field keeps the assistant's.
func applyPlanEdit(t *PlanTask, e PlanTask) error {
	if err := permconfirm.ApplyPlanEditFields(
		&t.Machine, &t.MachinePolicy, e.Machine, e.MachinePolicy, t.workspaceLocality(e.Workspace),
		&t.Title, &t.Prompt, &t.Cwd, &t.Launcher, &t.Model, &t.Tier, &t.Effort, &t.Speed, &t.Permission,
		e.Title, e.Prompt, e.Cwd, e.Launcher, e.Model, e.Tier, e.Effort, e.Speed, e.Permission,
		&t.CallerPermission, &t.ForceMachine, &t.ForceReason, &t.Repo, e.ForceMachine, e.ForceReason,
		func() {
			t.Resolved, t.Reroute, t.Placement, t.schedulerForceAudited, t.schedulerWarnings = nil, nil, nil, false, nil
		},
		func() { t.WorkspaceResolved = nil },
		func() { t.Workspace, t.WorkspaceInferred = nil, false },
		func() { t.Resolved = nil },
		func() { t.schedulerForceAudited = false },
	); err != nil {
		return err
	}
	t.RolePipeline = cmp.Or(e.RolePipeline, t.RolePipeline)
	if e.ModelAliases != nil {
		t.ModelAliases = e.ModelAliases
	}
	if e.Workspace != nil {
		t.Workspace, t.WorkspaceResolved, t.WorkspaceInferred = e.Workspace, nil, false
		if e.Workspace.Mode == workspaceScratch && strings.TrimSpace(e.Cwd) == "" {
			t.Cwd = ""
		}
	}
	t.Ultracode = cmp.Or(e.Ultracode, t.Ultracode)
	if e.AgyMode != nil {
		t.AgyMode = models.CopyString(e.AgyMode)
	}
	return nil
}
func agyRestrictionLabel(origin string, guest bool) string {
	return planproposal.AgyRestrictionLabel(origin, guest)
}
func (s *Service) writePlanStartErr(w http.ResponseWriter, r *http.Request, err error) {
	lang := s.requestLang(r)
	permconfirm.WritePlanStartErr(w, lang, err, func(w http.ResponseWriter) bool {
		var multi *planOverlapConflictsError
		if errors.As(err, &multi) && len(multi.conflicts) > 0 {
			first := multi.conflicts[0]
			var conflicts any
			if list := s.planConflictsToOverlaps(r.Context(), multi.conflicts); len(list) > 0 {
				conflicts = list
			}
			var fallback string
			if id := string(first.todo); id != "" && first.todoURL == "" {
				fallback = todoLink(s.webBase(r.Context()), id)
			}
			permconfirm.WriteOverlapConflict(w, lang, len(multi.conflicts), string(first.todo), first.todoURL, first.todoTitle, fallback, conflicts, multi.plan)
			return true
		}
		var overlap dispatchOverlap
		if errors.As(err, &overlap) {
			permconfirm.WriteOverlapConflict(w, lang, 1, overlap.todoID, "", overlap.todoTitle, todoLink(s.webBase(r.Context()), overlap.todoID), nil, nil)
			return true
		}
		return false
	}, planErr)
}
func planErr(w http.ResponseWriter, err error) {
	permconfirm.WritePlanErr(w, err,
		func(w http.ResponseWriter, e error) bool {
			var p *placementHTTPError
			if errors.As(e, &p) {
				writePlacementErr(w, p)
				return true
			}
			return false
		},
		func(e error) (error, bool) {
			var inv planInvalid
			return inv.error, errors.As(e, &inv)
		}, errPlanNotFound, errPlanNotOpen)
}
func hasDeferredPermissions(p *TaskPlan) bool {
	return p.State == planStarted && slices.ContainsFunc(p.Tasks, func(t PlanTask) bool { return t.PermissionDeferred })
}
func (t PlanTask) on(machine string) PlanTask { t.Machine = machine; return t } // t placed on machine
func permissionWorkspace(t PlanTask) string {
	return permconfirm.PermissionWorkspace(t.WorkspaceResolved, t.Machine, t.Cwd, t.Workspace)
}
func (s *Service) executionOffer(ctx context.Context, todo Todo) *assistantwire.TodoExecutionPermission {
	pred, ok := s.todoPredecessor(ctx, todo)
	if !ok || !pred.executionNeedsApproval() || pred.agent.SessionID != lastAgent(todo).SessionID {
		return nil
	}
	preview := s.previewTaskPermission(ctx, PlanTask{Machine: pred.agent.MachineID, Cwd: pred.cwd(), Supervisor: supervisorOf(todo), TodoID: todo.ID}, "", false, false)
	var scope string
	if brief, exists := s.briefOfTodo(todo.ID); exists {
		scope = brief.scopeRevision().UTC().String()
	}
	return permconfirm.BuildExecutionOffer(preview, pred.agent.SessionID, pred.agent.LinkedAt, scope)
}
func (s *Service) checkExecutionMode(ctx context.Context, todo Todo, ask *acceptAsk, index int) (context.Context, error) {
	var grants bool
	var offer *assistantwire.TodoExecutionPermission
	if index >= 0 {
		grants, offer = ask.Options[index].GrantsExecute, ask.Options[index].ExecutionPermission
	}
	return permconfirm.CheckExecutionMode(ctx, ctx.Value(ownerDecisionCardKey{}) == true, ask.ByDefault, ask.Check, ask.OutsideID, index >= 0, grants, offer, func() *assistantwire.TodoExecutionPermission { return s.executionOffer(ctx, todo) })
}
func (s *Service) bindExecutionGrant(ctx context.Context, t *PlanTask, grant db.TodoDecisionRow) error {
	machine, _ := s.machineByName(ctx, cmp.Or(t.Machine, grant.SourceMachine))
	if err := permconfirm.BindWorkspace(grant, machine.Home, machine.HomeReal, t.Launcher, t.Host, t.Tier, taskRunDir(*t), t.Machine, t.Permission, t.Capability, s.sameMachine, &t.Cwd, &t.Workspace); err != nil {
		return err
	}
	permconfirm.BindGrantFields(grant, &t.Machine, &t.MachinePolicy, &t.Tier, &t.Launcher, &t.ExecutionDecisionID, &t.PermissionSource, &t.Permission, &t.CallerPermission, &t.ReadonlyOwnerApproved, &t.preservePermission, machineFixed)
	return nil
}
func (s *Service) checkExecutionStart(ctx context.Context, t *PlanTask, m Device, r assistantwire.ResolvedLaunchWire, fit models.StartAgent) error {
	todo, exists := s.todoNow(t.Continues)
	if !exists {
		return permconfirm.ErrExecutionPermissionChanged
	}
	pred, _ := s.todoPredecessor(ctx, todo)
	grant, ok := s.continuationExecution(ctx, todo, pred)
	if err := permconfirm.ValidateExecutionStart(t.Readonly, t.Permission, m.ID, m.Engine, t.Machine, t.ExecutionDecisionID, r, fit, grant, ok); err != nil {
		return err
	}
	return s.bindExecutionGrant(ctx, t, grant)
}

// previewTaskPermission is t's row on the owner's Start card. support judges only whether t's launcher starts its mode,
// before anything is prepared (task_plan's refusal, the card's placement): it resolves no workspace, and an unsupported
// row's allowed modes are all its target accepts (permconfirm.EvaluateResolvedPermission); skipDefaults: no start defaults.
func (s *Service) previewTaskPermission(ctx context.Context, t PlanTask, requested string, support, skipDefaults bool) (p assistantwire.TaskPermissionPreview) {
	requested = strings.TrimSpace(requested)
	p = assistantwire.TaskPermissionPreview{Requested: requested, Source: "device", Reason: "unverified", AllowedModes: []string{}, Machine: t.Machine, Workspace: permissionWorkspace(t), RoleHandle: t.Tier, Launcher: t.Launcher, Host: t.Host, Model: t.Model}
	defer func() {
		p.Revision = permconfirm.Revision([]any{p, t.Title, t.Prompt, t.Cwd, t.Workspace, t.Capability, t.Continues, t.ExecutionDecisionID})
	}()
	if t.ExecutionDecisionID != "" {
		todo, exists := s.todoNow(t.Continues)
		pred, _ := s.todoPredecessor(ctx, todo)
		grant, ok := s.continuationExecution(ctx, todo, pred)
		if !exists || !ok || grant.ID != t.ExecutionDecisionID || s.bindExecutionGrant(ctx, &t, grant) != nil || requested != "" && requested != grant.ExecutionMode {
			p.Reason = "scope_changed"
			return p
		}
	}
	if t.CallerPermission != nil {
		t.Permission = strings.TrimSpace(*t.CallerPermission)
	}
	readonly := dispatchcap.ReadonlyIntent(t.Readonly, t.Permission, t.Capability)
	if (readonly || dispatchcap.IsPlanCapability(t.Capability)) && requested != "" && requested != proto.ModePlan {
		p.Effective, p.Reason = proto.ModePlan, "readonly"
		return p
	}
	if requested != "" {
		t.Permission, t.CallerPermission = requested, &requested
	}
	if err := s.enforceReadonlyRole(ctx, &t, map[string]rolePolicyLookup{}); err != nil {
		p.Effective, p.Reason = proto.ModePlan, "readonly"
		return p
	}
	if t.backendWorkspace() && p.Workspace == "" && !support {
		if err := s.resolveTaskWorkspaceForDispatch(ctx, &t, false); err != nil {
			return p
		}
		p.Workspace = permissionWorkspace(t)
	}
	managed := func() bool {
		var cfg string
		if t.Resolved != nil {
			cfg = t.Resolved.ConfiguredLegacyMode()
		}
		return permconfirm.AgentManagedPermission(ctx, s.models(), s.settings(ctx).DefaultPermissionMode, s.collaborationRolesEnabled(ctx), t.Readonly, t.ExecutionDecisionID, t.Capability, t.Permission, t.PermissionConfirmation != nil, cfg, t.Tier)
	}
	if t.Machine == "" || t.Pool != "" || !support && !proto.NodeAbs(p.Workspace) {
		if t.Pool != "" && s.taskDispatchSpace(ctx, t.Supervisor) == "" && managed() {
			permconfirm.MarkAgentManaged(&p)
		}
		return p
	}
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok || !m.Reachable {
		return permconfirm.Unverified(p, assistantwire.PlanUnverifiedCauseComputerOffline)
	}
	t.Machine, t.MachinePolicy = m.ID, machineFixed
	if !skipDefaults {
		if defaults, _, apply := s.taskStartDefaults(ctx, &t); apply {
			s.applyStartPreset(ctx, &t, t.launchPick(), defaults, map[string]any{}) // sets t's tier
		}
	}
	r, _, fit, _, err := s.resolvePlanTask(ctx, &t, nil, s.taskKeep(ctx, &t), &m)
	if err != nil || t.Machine != m.ID || string(r.Machine) != m.ID {
		return p
	}
	permconfirm.FillTarget(&p, m.ID, m.Engine, r, fit)
	if t.backendWorkspace() && t.backendHost() != "" && t.backendHost() != p.Host {
		return p
	}
	permconfirm.EvaluateResolvedPermission(&p, m.ID, m.Engine, r, fit, readonly, t.Readonly, support, t.Permission, t.Capability, t.ExecutionDecisionID, t.PermissionSource, requested, s.settings(ctx).DefaultPermissionMode, t.CallerPermission, func() string { return s.taskPermission(ctx, m.ID, nil) }, managed)
	return p
}

// refuseUnstartableCard refuses p when its Start card would show a task nobody can start (permconfirm.RefuseUnstartablePlan).
func (s *Service) refuseUnstartableCard(ctx context.Context, p *TaskPlan, outcome string) error {
	rev, err := s.reviewPlanPermissions(ctx, p, nil, planStartOptions{support: true})
	return permconfirm.RefuseUnstartablePlan(rev.Review(), err, outcome, func(i int) (string, bool) { return p.Tasks[i].Capability, p.Tasks[i].Machine == "" })
}
func (s *Service) previewPlanPermissions(w http.ResponseWriter, r *http.Request) {
	permconfirm.HandlePreview[PlanTask](w, r, fullRole, ownerStart, func(ctx context.Context, id string, edits []PlanTask, skip, allow []int) (assistantwire.PlanPermissionReview, error) {
		p, err := s.loadPlan(ctx, id)
		if err != nil {
			return assistantwire.PlanPermissionReview{}, err
		}
		if err := permconfirm.PreviewPlanContext(p.State == planOpen, hasDeferredPermissions(p), p.directWorkerPlan(), errPlanNotOpen); err != nil {
			return assistantwire.PlanPermissionReview{}, err
		}
		rev, err := s.reviewPlanPermissions(ctx, p, edits, planStartOptions{skipIndices: skip, allowOverlapIndices: allow})
		return rev.Review(), err
	}, s.writePlanStartErr)
}
func (s *Service) handlePlanStart(w http.ResponseWriter, r *http.Request, reviewed bool) {
	permconfirm.HandleStart[PlanTask](w, r, reviewed, fullRole, ownerStart, s.requestLang, func(ctx context.Context, id string, edits []PlanTask, remember bool, skip, allow []int, perms []assistantwire.TaskPermissionPreview, readyOnly bool) (any, error) {
		p, err := s.startPlanWithOptions(ctx, id, edits, remember, planStartOptions{skipIndices: skip, allowOverlapIndices: allow, permissions: perms, startReadyOnly: readyOnly})
		if err != nil {
			return nil, err
		}
		if permconfirm.ShouldRecordPlanOutcome(hasDeferredPermissions(p)) {
			s.recordSecondOpinionPlanOutcome(ctx, p, assistantwire.SecondOpinionActionApprovedAsIs)
		}
		covered := p.State == planDismissed && p.Resolution == planResolutionCovered
		var msg string
		if covered && p.directWorkerPlan() {
			msg = i18n.T(s.requestLang(r), "assistant-tasks.worker_plan_covered")
		}
		return permconfirm.NewPlanStartResponse(s.planWithSpace(r.Context(), p), covered, msg, placementSchedulerWarnings(p.Tasks)), nil
	}, s.writePlanStartErr)
}
func (s *Service) reviewPlanPermissions(ctx context.Context, p *TaskPlan, edits []PlanTask, opts planStartOptions) (permconfirm.PlanReview, error) {
	ctx = s.withVisitorOrigin(ctx, p.Conversation)
	if len(edits) > len(p.Tasks) {
		return permconfirm.PlanReview{}, planInvalid{i18n.Err("assistant-tasks.review_permissions")}
	}
	return permconfirm.BuildPlanReview(p.Tasks, opts.skipIndices, opts.allowOverlapIndices, p.State == planStarted,
		func(t PlanTask) bool { return t.Skipped }, func(t PlanTask) bool { return t.PermissionDeferred },
		func(i int, _ PlanTask) (assistantwire.TaskPermissionPreview, *assistantwire.RolePipelineStage, error) {
			task := &p.Tasks[i]
			var requested string
			if i < len(edits) {
				before := *task
				if err := applyTaskEdit(task, edits[i]); err != nil {
					return assistantwire.TaskPermissionPreview{}, nil, err
				}
				if req, restore := permconfirm.FilterStartPermissionEdit(before.Permission, task.Permission); restore {
					requested, task.Permission, task.CallerPermission = req, before.Permission, before.CallerPermission
				}
			}
			cand := *task
			var stage *assistantwire.RolePipelineStage
			var pipe *assistantwire.RolePipeline
			if task.RolePipeline != nil && task.RolePipeline.Enabled {
				var err error
				pipe, err = s.previewRolePlan(ctx, cand)
				if err != nil || pipe == nil || len(pipe.Stages) == 0 || pipe.Stages[0].PersonalAgent != nil || cand.ReuseTodo != "" {
					return permconfirm.UnverifiedPreview(cand.Title, cand.Prompt, cand.Machine, cand.Cwd, cand.Workspace, cand.Launcher, taskRunDir(cand), requested, cand.RolePipeline), nil, nil
				}
				st := pipe.Stages[0]
				stage = &st
				s.prepareRolePlanStart(ctx, &cand, st, "")
			}
			if cand.Machine == "" && cand.Pool == "" && !cand.backendWorkspace() && !cand.containerWorkspace() && s.normalizePlacementConstraints(ctx, &cand) == nil {
				// Where its launcher starts its mode (with its start defaults' tier), else where placement would: its row says why.
				starts, plain := newPlacement("auto", "enforce"), newPlacement("auto", "enforce")
				reason := func(id string) string {
					return s.previewTaskPermission(ctx, cand.on(id), requested, true, false).Reason
				}
				starts.startable = func(id string) bool { return reason(id) != "unsupported" }
				for _, pl := range []*placement{starts, plain} {
					if m, ok := s.recommendPlanMachine(ctx, cand, pl); ok {
						cand.Machine = m.ID
						break
					}
				}
				if cand.Machine == "" {
					cand.Machine = permconfirm.NoComputerStarts(plain.considered, reason)
				}
			}
			if cand.Machine != "" && pipe != nil {
				if err := s.checkRolePipelineStages(ctx, *task, pipe.Stages, cand.Machine, false, true); err != nil {
					return assistantwire.TaskPermissionPreview{}, nil, planInvalid{err}
				}
			}
			if cand.Machine != "" && cand.Pool == "" && !cand.backendWorkspace() && !opts.support && s.placeTask(ctx, &cand) {
				if cand.ReservedTodoID == "" {
					cand.ReservedTodoID = firstNonEmpty(cand.ReuseTodo, cand.TodoID, "todo_"+permconfirm.Revision([]any{p.ID, i})[:16])
				}
				if err := s.normalizeDispatchWorkspace(ctx, "", p.Conversation, &cand); err != nil || s.resolveTaskWorkspace(ctx, &cand) != nil {
					return permconfirm.UnverifiedPreview(cand.Title, cand.Prompt, cand.Machine, cand.Cwd, cand.Workspace, cand.Launcher, taskRunDir(cand), requested, cand.RolePipeline), nil, nil
				}
			}
			fresh := s.previewTaskPermission(ctx, cand, requested, opts.support, opts.support)
			if opts.support && fresh.Reason == "unsupported" { // judged again as its start will be: with its start defaults' tier
				fresh = s.previewTaskPermission(ctx, cand, requested, true, false)
			}
			if fresh.Reason == "" && !opts.support {
				p.Tasks[i].ReservedTodoID = cand.ReservedTodoID
			}
			if task.RolePipeline != nil {
				fresh.Revision = permconfirm.Revision([]any{fresh.Revision, task.RolePipeline, stage})
			}
			if !opts.support {
				var snapshot string
				if draft := cand.dispatchedWorkspace; draft != nil && draft.Plan() != nil {
					snapshot = draft.Plan().Source.Repositories.Digest
				}
				binding := permconfirm.ReviewWorktree(&fresh, cand.Cwd, cand.Workspace, cand.WorkspaceResolved, snapshot, s.managedWorkspace().CheckoutIdentity(ctx, cand.Machine))
				if opts.permissions != nil {
					task.confirmedWorktree = binding
				}
			}
			return fresh, stage, nil
		},
		func(t PlanTask) []string { return t.After }, func(t PlanTask) string { return t.PartOf },
		func(t PlanTask) string { return t.ReservedTodoID }, func(t PlanTask) string { return t.ReuseTodo },
		planproposal.StartIndices, func(err error) error { return planInvalid{err} })
}
func (s *Service) confirmPlanPermissions(ctx context.Context, p *TaskPlan, edits []PlanTask, opts *planStartOptions) error {
	rev, err := s.reviewPlanPermissions(ctx, p, edits, *opts)
	if err != nil {
		return err
	}
	opts.excluded = make(map[int]bool)
	return permconfirm.ConfirmPlanTasks(ctx, opts.permissions, rev, opts.startReadyOnly, p.State == planStarted, p.Tasks,
		func(t *PlanTask) bool { return t.PermissionDeferred }, func(t *PlanTask) bool { return t.Skipped }, opts.skipIndices,
		func(i int) { opts.excluded[i] = true }, func(t *PlanTask, d bool) { t.PermissionDeferred = d },
		func(i int, t *PlanTask, st assistantwire.RolePipelineStage) {
			if opts.pipelineReadonly == nil {
				opts.pipelineReadonly = make(map[int]bool)
			}
			opts.pipelineReadonly[i] = dispatchcap.ReadonlyIntent(t.Readonly, t.Permission, t.Capability)
			if !rolepipeline.PreserveWritablePlanTask(st.ReadOnly, opts.pipelineReadonly[i]) {
				s.prepareRolePlanStart(ctx, t, st, "")
			}
		},
		func(t *PlanTask, fresh assistantwire.TaskPermissionPreview) {
			if !rolepipeline.SkipReadonlyStageConfirmation(t.RolePipeline != nil && t.RolePipeline.Enabled, dispatchcap.ReadonlyIntent(t.Readonly, t.Permission, t.Capability), fresh.Effective) {
				permconfirm.ApplyConfirmedTask(fresh, &t.PermissionConfirmation, &t.PermissionDeferred, &t.Permission, &t.PermissionSource, &t.Machine, &t.MachinePolicy, &t.NativePermission, &t.CallerPermission, &t.preservePermission, &t.Readonly, &t.Capability, machineFixed)
			}
		})
}
func (s *Service) saveAdmittedTasks(ctx context.Context, p *TaskPlan, opts planStartOptions, reviewed *TaskPlan) (bool, error) {
	if len(opts.excluded) == 0 && reviewed == nil { // reviewed: a permission resume claiming its deferred tasks
		return s.movePlan(ctx, p, planStarted)
	}
	s.tasks.planEdits.acquire(p.ID)
	defer s.tasks.planEdits.release(p.ID)
	saved, err := permconfirm.RetrySavePlan(3, func() (bool, error) {
		cur, err := s.loadPlan(ctx, p.ID)
		if err != nil {
			return false, err
		}
		if cur.State != planStarted || len(cur.Tasks) != len(p.Tasks) || reviewed != nil && !permconfirm.ResumedUnchanged(cur.Tasks, reviewed.Tasks, opts.excluded, marshalPlanTasks) {
			return false, errPlanNotOpen
		}
		for i := range opts.excluded {
			p.Tasks[i] = cur.Tasks[i]
		}
		return s.movePlanVersion(ctx, p, planStarted, &cur.UpdatedAt)
	})
	if err == nil && !saved {
		return false, errPlanNotOpen
	}
	return saved, err
}

func (t *PlanTask) launchConfirmation() (*assistantwire.TaskPermissionPreview, error) {
	return t.confirmedWorktree.Target(t.PermissionConfirmation, t.Machine, t.Cwd, t.Workspace, t.WorkspaceResolved)
}

func (s *Service) checkRetryPermissions(ctx context.Context, t PlanTask) error {
	if t.PermissionConfirmation == nil {
		return nil
	}
	target, err := t.launchConfirmation()
	if err != nil {
		return err
	}
	fresh := s.previewTaskPermission(ctx, t, target.Effective, false, false)
	if fresh.Reason != "" || !permconfirm.SameTarget(*target, fresh) {
		return permconfirm.ErrExecutionPermissionChanged
	}
	return nil
}

func (t *PlanTask) checkRole(byLeader bool) error { return planproposal.CheckRole(t.Role, byLeader) }

// planPushOver: a plan card is decided anywhere (Start, Don't start, a withdrawal). Its push carried the plan's id as
// its card (Notification.CardID), so the card is over everywhere at once (resolveCard).
func (s *Service) planPushOver(id string) { s.resolveCard(id) }

// planSupervisorOrchestrates requires a supervision role and a ceiling covering every task.
func (s *Service) planSupervisorOrchestrates(ctx context.Context, machine, sessionID string, tasks []PlanTask) bool {
	return s.hasPlanSupervisionRole(ctx, machine, sessionID) && s.planCapabilityCovers(ctx, machine, sessionID, tasks)
}
func (s *Service) hasPlanSupervisionRole(ctx context.Context, machine, sessionID string) bool {
	home := cmp.Or(machine, s.directionMachine(ctx, s.settings(ctx), sessionID))
	isMain := machine == "" && s.isMain(ctx, sessionID) || machine != "" && s.isMainOn(ctx, machine, sessionID)
	isBg := machine == "" && s.isBackground(ctx, sessionID) || machine != "" && s.isBackgroundCallerOn(ctx, machine, sessionID)
	return permconfirm.HasPlanSupervisionRole(sessionID, home,
		func() bool { _, g, err := s.guestOf(ctx, home, sessionID); return err != nil || g },
		s.supervisionRoleOf(ctx, sessionID).IsLeader(), isMain, s.mainPlansWait, isBg,
		func() (bool, bool) {
			if r, ok := s.workingSupervisionRole(ctx, home, sessionID); ok {
				return true, r.IsMain()
			}
			return false, false
		})
}
func (s *Service) callerCapabilityCeiling(ctx context.Context, machine, sessionID string, assistantEntry ...bool) (string, string) {
	machine = s.canonical(machine)
	resolved, resOK := s.resolvedLaunchFor(ctx, machine, sessionID)
	readonly, roErr := s.isReadonlyTaskSession(ctx, machine, sessionID)
	proof := devicewire.SourcePermissionFrom(ctx)
	home := cmp.Or(machine, s.directionMachine(ctx, s.settings(ctx), sessionID))
	c, ok := proto.Session{}, false
	if home != "" {
		c, ok = s.nodeSession(home, sessionID)
		if !ok && !s.isMain(ctx, sessionID) {
			c, ok = s.session(ctx, home, sessionID)
		}
	}
	trusted := (len(assistantEntry) > 0 && assistantEntry[0] && !s.dispatchedAgent(ctx, machine, sessionID)) || s.isMain(ctx, sessionID) || s.supervisionRoleOf(ctx, sessionID).IsLeader() || ok && c.Assistant
	return permconfirm.CallerCapabilityCeiling(sessionID, resOK, resolved.Capability, resolved.LegacyMode, roErr != nil, readonly, proof.Valid() && proof.Session == sessionID, proof.Class, trusted, c.PermissionMode)
}
func (s *Service) planCallerCapabilityCeiling(ctx context.Context, machine, sessionID string) int {
	level, _ := s.callerCapabilityCeiling(ctx, machine, sessionID, true)
	return dispatchcap.PlanCeilingRank(level)
}

func (s *Service) planCapabilityCovers(ctx context.Context, machine, sessionID string, tasks []PlanTask) bool {
	return permconfirm.PlanCapabilityCovers(s.planCallerCapabilityCeiling(ctx, machine, sessionID), len(tasks), func(i int) (bool, bool, string, string, bool) {
		t := tasks[i]
		return t.Skipped, t.Readonly, t.Permission, t.Capability, t.CallerPermission != nil && *t.CallerPermission == "bypassPermissions"
	})
}

func (s *Service) trustedReadonlyFollowup(ctx context.Context, tasks []PlanTask) bool {
	homes, covered := s.trustHomes(ctx), s.trustCover(ctx)
	for _, t := range tasks {
		if t.Skipped || t.Readonly {
			continue
		}
		h := homes[t.Machine]
		if !s.confirmedFleetMachine(ctx, t.Machine) || !trustedTask(covered, t) || !cardpolicy.ValidFleetTaskDir(taskRunDir(t), h.home, h.real) ||
			strings.TrimSpace(t.Cwd) != "" && !cardpolicy.ValidFleetTaskDir(t.Cwd, h.home, h.real) {
			return false
		}
	}
	return true
}

func (s *Service) planFleetAutonomyAllowed(ctx context.Context, machine, sessionID, space string, tasks []PlanTask) bool {
	homes := s.trustHomes(ctx)
	return permconfirm.PlanFleetAutonomyAllowed(len(tasks), space, s.trustedInternalCaller(ctx, machine, sessionID), s.planCapabilityCovers(ctx, machine, sessionID, tasks),
		func(i int) (bool, bool, string, string, string, string) {
			t := tasks[i]
			h := homes[t.Machine]
			return t.Skipped, s.confirmedFleetMachine(ctx, t.Machine), t.Cwd, taskRunDir(t), h.home, h.real
		})
}

func quotaPreviewNotes(lang i18n.Lang, tasks []PlanTask, notes []string) string {
	return permconfirm.QuotaPreviewNotes(lang, len(tasks), func(i int) (string, string, string, bool) {
		var n string
		if i < len(notes) {
			n = notes[i]
		}
		return tasks[i].Title, n, tasks[i].Error, tasks[i].Dispatch != nil
	})
}

// taskPlanRoutingNotes carries the recorded routing and read-only fallback reasons into a synchronous task_plan receipt.
func taskPlanRoutingNotes(lang i18n.Lang, tasks []PlanTask) string {
	var b strings.Builder
	for _, task := range tasks {
		task.Dispatch.WriteReceiptNotes(&b, task.Title)
		if task.Resolved != nil {
			if note := models.FormatReadonlyFallbackReceipt(*task.Resolved, lang); note != "" {
				fmt.Fprintf(&b, "\n%s: %s", task.Title, note)
			}
		}
	}
	return b.String()
}

// confirmedExecution returns only an owner-confirmed launch for the current
// assignment. A conversation's mode or a previous plan is never a task grant.
func (s *Service) confirmedExecution(ctx context.Context, todo Todo) (*PlanTask, error) {
	p, i, err := s.findPlanAssignment(ctx, todo, nil)
	if err != nil || p == nil && todo.PlanID == "" {
		return nil, err
	}
	if p == nil {
		p, err = s.loadPlan(ctx, todo.PlanID)
		if err != nil {
			return nil, err
		}
	}
	if i < 0 {
		// A failed dispatch can leave only a reservation. A direct retry
		// may proceed on its own authority, never on a reserved grant.
		for _, t := range p.Tasks {
			if t.ReservedTodoID == todo.ID && t.TodoID == "" && t.PermissionConfirmation == nil && t.ExecutionDecisionID == "" && !t.PermissionDeferred {
				return nil, nil
			}
		}
		return nil, permconfirm.ErrExecutionPermissionChanged
	}
	t := p.Tasks[i]
	if err := permconfirm.CheckStartPreconditions(t.PermissionDeferred, t.PermissionConfirmation, t.Permission, t.CallerPermission); err != nil {
		return nil, err
	}
	if t.PermissionConfirmation == nil && t.ExecutionDecisionID == "" {
		return nil, nil
	}
	// Unconfirmed continuations run under the current caller after a handoff.
	if err := permconfirm.ValidateReplacementOwner(p.Conversation, todo.Origin, t.Supervisor, supervisorOf(todo), func() string {
		lead, _ := s.defaultPlanSupervisor(ctx, p.Conversation, t.Parent)
		return lead
	}); err != nil {
		return nil, err
	}
	// Recovered stage sessions also use this assignment, without a new launch.
	if _, err := t.launchConfirmation(); err != nil {
		return nil, err
	}
	return &t, nil
}

// Replacements must pass the same target and permission checks as the original
// launch. Do this before sending the stage prompt, including on session reuse.
func (s *Service) checkReplacement(ctx context.Context, t *PlanTask, m Device, r assistantwire.ResolvedLaunchWire, fit models.StartAgent, cwd string) error {
	if t == nil {
		return nil
	}
	if t.ExecutionDecisionID != "" {
		if err := s.checkExecutionStart(ctx, t, m, r, fit); err != nil {
			return err
		}
		if taskRunDir(*t) != cwd {
			return permconfirm.ErrExecutionPermissionChanged
		}
	}
	target, err := t.launchConfirmation()
	if err != nil {
		return err
	}
	return permconfirm.ValidateTaskPermissionStart(target, t.Readonly, t.Permission, t.Capability, m.ID, m.Engine, cwd, t.backendHost(), r, fit)
}

func (t *PlanTask) replacementPermission() (mode, planCap string) {
	if t == nil {
		return "", ""
	}
	return t.Permission, dispatchcap.PlanLaunchCapability(t.Readonly, t.Permission, t.Capability)
}

func (t *PlanTask) checkReplacementParams(params map[string]any) error {
	if t == nil {
		return nil
	}
	target, err := t.launchConfirmation()
	if err != nil {
		return err
	}
	return permconfirm.CheckLaunchParams(t.ExecutionDecisionID, target, taskRunDir(*t), t.Permission, params)
}

// Some runtimes omit the native mode. Interrupt a contradictory receipt
// before publishing the worker. Custody already records late responses.
func (s *Service) checkStartedPermission(ctx context.Context, t *PlanTask, machine string, sess proto.Session, live bool) error {
	if t == nil || t.PermissionConfirmation == nil && t.ExecutionDecisionID == "" || dispatchcap.ReadonlyIntent(t.Readonly, t.Permission, t.Capability) ||
		permconfirm.MatchesWorkerMode(t.Permission, t.Capability, sess.PermissionMode, live) {
		return nil
	}
	if sess.SessionID != "" {
		ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.call(ictx, machine, deviceSessionInterrupt, map[string]any{"session_id": sess.SessionID}, nil); err != nil {
			return fmt.Errorf("%w (%s: %v)", permconfirm.ErrExecutionPermissionChanged, sess.SessionID, err)
		}
	}
	return fmt.Errorf("%w (%s)", permconfirm.ErrExecutionPermissionChanged, sess.SessionID)
}
