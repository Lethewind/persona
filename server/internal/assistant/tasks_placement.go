package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

const (
	machineFixed    = placementrank.MachinePolicyFixed
	machineFlexible = placementrank.MachinePolicyFlexible
)

func (t *PlanTask) workspaceLocality(override *TaskWorkspace) placementrank.WorkspaceLocality {
	ws, inferred, mode := cmp.Or(override, t.Workspace), t.WorkspaceInferred && override == nil, ""
	if ws != nil {
		mode = ws.Mode
	}
	return placementrank.NewWorkspaceLocality(t.inPane != "", t.Start != nil && t.Start.State == remedying && t.Start.Pane != "", t.usesPreparedWorkspace(), mode, inferred, t.WorkspaceResolved != nil && (t.WorkspaceResolved.Created || t.WorkspaceResolved.Reused))
}

func (t *PlanTask) normalizeMachinePolicy() error {
	p, err := placementrank.NormalizeMachinePolicy(t.MachinePolicy, t.machineLocalWorkspace())
	if err == nil {
		t.MachinePolicy = p
	}
	return err
}

func (t *PlanTask) machineLocalWorkspace() bool {
	return placementrank.MachineLocalWorkspace(t.workspaceLocality(nil))
}
func (t *PlanTask) canReroute() bool {
	return placementrank.CanReroute(t.MachinePolicy, t.machineLocalWorkspace())
}

func (s *Service) taskRerouteWorkspace(ctx context.Context, task PlanTask, from, alt Device) bool {
	p := placementOf(ctx)
	if key, args, err := s.machineMatchesPlacementConstraints(ctx, task, alt); err != nil {
		p.hit(alt.ID, key, args)
		return false
	}
	if key, args, err := placementrank.CheckSameOSDeviceReroute(s.devs, task.Machine, from, alt, s.canonical, task.PlacementConstraints); err != nil {
		p.hit(alt.ID, key, args)
		return false
	}
	if s.checkRolePipelineMachine(ctx, task, alt.ID, true, false) != nil {
		return false
	}
	cwd, probe, failKey := placementrank.CheckRerouteWorkspaceLocal(task.spaceWorkspace(), task.scratchWorkspace(), task.backendWorkspace(), task.Cwd, alt, func() string { return s.rerouteCwd(ctx, task, from, alt) }, assistantWorkspace)
	if failKey != "" {
		p.hit(alt.ID, failKey, nil)
		return false
	}
	return !probe || s.taskDirectoryExists(ctx, alt.ID, cwd)
}

// rerouteCwd keeps the probed repository mapping when a task is persisted on the target machine.
func (s *Service) rerouteCwd(ctx context.Context, task PlanTask, from, alt Device) string {
	fallback := placementrank.RehomeFallback(s.devs, task.Cwd, from, alt, models.Rehome)
	return standing.MappedRepoPath(ctx, s, s.admissionSettings(ctx).RepoPaths, from.ID, taskRunDir(task), alt.ID, alt.Name, fallback)
}

// placeTask names t's machine by its id and makes ~ in its directory that machine's home; false: no such machine.
func (s *Service) placeTask(ctx context.Context, t *PlanTask) bool {
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return false
	}
	t.Machine = m.ID
	t.Cwd = proto.ExpandHome(t.Cwd, m.Home)
	return true
}

func (s *Service) healthyPlace(ctx context.Context, t *PlanTask) bool {
	if !t.canReroute() {
		return false
	}
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return false
	}
	launcher := s.models().StartLauncher(ctx, t.Launcher)
	suitable := func(alt Device) bool { return s.taskRerouteWorkspace(ctx, *t, m, alt) }
	var alt Device
	var note string
	var moved bool
	if t.tierChoice != nil && t.tierChoice.QuotaBlocked {
		alt, moved = s.models().HealthyMachine(ctx, launcher, m.ID, func(alt Device) bool {
			return s.models().TaskQuotaCheck(t.tierChoice.TaskQuotaContext(ctx), alt.ID, launcher, t.Model).Available && suitable(alt)
		})
		if moved {
			note = s.models().QuotaMachineDetourNote(ctx, m, alt, t.tierChoice)
			if t.Dispatch != nil {
				t.Dispatch.QuotaNote = note
			}
		}
	} else {
		alt, note, moved = s.models().HealthDetour(ctx, m, launcher, suitable)
	}
	t.noteWhy(note)
	if moved {
		// Keep the machine the task was first placed on across repeated moves; each move refreshes the landing and the
		// health-check reason. Names, not ids, go on the card/receipt (#2271).
		if t.Reroute == nil {
			t.Reroute = &PlanReroute{FromMachine: firstNonEmpty(m.Name, m.ID)}
		}
		reroute := *t.Reroute
		t.Reroute = &reroute
		t.Reroute.ToMachine = firstNonEmpty(alt.Name, alt.ID)
		t.Reroute.Reason = note
		if t.scratchWorkspace() {
			t.Machine, t.Cwd, t.WorkspaceResolved = alt.ID, "", nil
		} else {
			t.Machine, t.Cwd = alt.ID, s.rerouteCwd(ctx, *t, m, alt)
		}
	}
	return moved
}

func (t *PlanTask) noteWhy(note string) { t.Why = placementrank.AppendWhyNote(t.Why, note) }

func checkAliasAgent(aliases proto.ModelAliases, agent models.StartAgent) error {
	return placementrank.CheckAliasAgent(len(aliases) > 0, agent.Agent)
}

func (s *Service) fitTaskLauncher(ctx context.Context, t *PlanTask, m Device, own models.StartPick, params map[string]any) (models.StartAgent, error) {
	var agent models.StartAgent
	space, preset := "", ""
	if t.Resolved != nil && t.Resolved.Preset != "" {
		if s.collaborationRolesEnabled(ctx) || (t.Tier == "" && own.Tier == "") {
			preset, space = t.Resolved.Preset, s.taskDispatchSpace(ctx, t.Supervisor)
		}
	}
	resolved, pick, err := s.models().FitTaskLaunch(ctx, models.LaunchResolveReq{
		Draft:      assistantwire.LaunchDraftInput{Machine: m.ID, Pool: t.Pool, Workdir: t.Cwd, Host: t.Host, Preset: cmp.Or(own.Tier, t.Tier), Runtime: t.Runtime, Channel: t.Channel, Launcher: own.Launcher, Model: own.Model, Effort: own.Effort, Speed: own.Speed, Capability: t.Capability, LegacyPermissionMode: own.Permission, ReadonlyWork: t.Readonly, Todo: t.TodoID},
		EntryPoint: "task_plan",
		Target:     &m, OutAgent: &agent, Space: space, SkipModelDefaults: t.LauncherDefaultModel,
		ExcludeFamilies: slices.Clone(t.ExcludeFamilies), ExcludeLauncher: t.turn1SkipLauncher, ExcludeModel: t.turn1SkipModel,
	}, preset, own.ExplicitLauncher(), params)
	if err != nil {
		return models.StartAgent{}, err
	}
	cp := resolved.WithReadonlyMode(t.startReadonlyMode(s.settings(ctx).Permissions.Readonly()))
	t.Resolved = &cp
	if pick != nil {
		t.tierChoice = pick
	}
	s.models().ApplyResolvedToParams(ctx, cp, params, agent)
	if err := checkAliasAgent(t.ModelAliases, agent); err != nil {
		return agent, err
	}
	t.noteWhy(models.FormatLaunchNotices(resolved, s.lang(ctx)))
	t.Launcher, t.Model, t.Effort, t.Speed = cmp.Or(resolved.LegacyLauncher, resolved.Runtime), resolved.EffectiveModel(), resolved.Effort, resolved.Speed
	return agent, nil
}

// taskDirectoryExists checks a flexible task's directory, coalescing probes.
func (s *Service) taskDirectoryExists(ctx context.Context, machine, dir string) bool {
	status := s.taskDirectoryStatus(ctx, machine, dir)
	if status == "" {
		return true
	}
	placementOf(ctx).hit(machine, status, nil)
	return false
}

// taskDirectoryStatus returns an empty key for an existing directory, or the placement diagnostic for the probe.
func (s *Service) taskDirectoryStatus(ctx context.Context, machine, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	flightKey := taskDirCacheKey(machine, dir)
	cacheKey := ""
	if pl := placementOf(ctx); pl != nil && pl.ID != "" {
		cacheKey = pl.ID + "\x00" + flightKey
	}
	status, err := s.tasks.dirMeta.dirStatus.getOrFetch(
		ctx, s.taskMetaNow, flightKey, cacheKey, 5*time.Second,
		func(status string) bool { return status == "" }, nil,
		func(callCtx context.Context) (string, error) {
			return taskapp.ProbeDirectoryStatus(callCtx, machine, dir, s.call)
		},
	)
	return taskapp.DirectoryProbeStatus(status, err)
}

type deferredTaskStart struct {
	carried        assembled
	linkedAt       time.Time // identity of the provisional link while the first prompt is in flight
	text           string
	images         []proto.Image
	clientMsgID    string
	permissionMode string
}

// startTaskAgent starts t and returns the machine and session it reached.
func (s *Service) startTaskAgent(ctx context.Context, t *PlanTask, retry bool) (mid, sid string, err error) {
	if err := permconfirm.CheckStartPreconditions(t.PermissionDeferred, t.PermissionConfirmation, t.Permission, t.CallerPermission); err != nil {
		return "", "", err
	}
	if t.PermissionConfirmation != nil {
		t.preservePermission = true
	}
	t.NativePermission = ""
	ctx = requestrole.WithVisitor(context.WithValue(ctx, placementTaskKey{}, t.TodoID), s.visitorTodo(ctx, t.TodoID)) // a visitor's to-do's Agent is theirs, whatever its node takes
	if err := gates.OwnerStartError(t.OwnerStep, t.OwnerStarted); err != nil {
		return "", "", err
	}
	shareDel := t.shareDelegation
	t.shareDelegation = nil
	replayLauncher := ""
	if t.startAttempt != nil || t.reconnectReplay {
		policy := t.MachinePolicy
		t.MachinePolicy = machineFixed
		if t.startAttempt != nil {
			t.Machine = t.startAttempt.Machine
			replayLauncher = t.verifiableAttemptLauncher()
		}
		defer func() { t.MachinePolicy = policy }()
	}
	// An earlier attempt's route: this one may not be Codex. Only a keyed start is replayed as it was.
	if why := taskapp.DropCodexRouteNote(t.Why); t.startAttempt == nil && why != t.Why {
		s.saveTaskWhy(ctx, t, why)
	}
	p := newPlacement(t.Machine, "enforce")
	if prev := t.Placement; prev != nil && prev.isPending() && (prev.TaskID == "" && t.Reroute != nil || prev.ReasonKey == placementReasonExtension || prev.ReasonKey == placementReasonFallback) {
		// Start on the landing shown on the plan card or chosen by automatic placement, retaining its audit evidence.
		if prev.ID != "" && (prev.ReasonKey == placementReasonExtension || prev.ReasonKey == placementReasonFallback) {
			p.ID = prev.ID
			if !prev.At.IsZero() {
				p.At = prev.At
			}
		}
		p.Requested, p.Target, p.ReasonKey, p.Reason, p.Headroom = prev.Requested, firstNonEmpty(prev.Target, t.Machine), prev.ReasonKey, prev.Reason, prev.Headroom
		p.Candidates = prev.cloneCandidates()
	}
	p.TaskID = t.TodoID
	ctx = context.WithValue(ctx, placementKey{}, p)
	defer func() { s.finishPlanPlacement(ctx, p, t, mid, sid, err) }()
	t.startedAgent = ""
	t.deferredStart, t.dispatchTarget = nil, nil
	if err := s.checkClaimedGatewayStart(ctx, *t); err != nil {
		return "", "", err
	}
	if err := s.checkRequestStart(ctx, *t); err != nil {
		return "", "", err
	}
	if err := s.checkTodoStartReadiness(ctx, *t); err != nil {
		return "", "", err
	}
	if t.startAttempt != nil && replayLauncher == "" {
		return s.reconcileKeyedOutcome(ctx, t, &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: i18n.T(s.lang(ctx), "assistant-tasks.start_outcome_unknown")}, false)
	}
	if (t.HandoffID != "" || t.HandoffOperationID != "") && (t.Permission != "" || t.Readonly) {
		t.preservePermission = true
	}
	t.normalizeReadonlyPermission(s.settings(ctx).Permissions.Readonly())
	settledPermission := t.Permission
	if err := t.normalizeMachinePolicy(); err != nil {
		return "", "", err
	}
	// The task's own names survive read-back; defaults and tier choices are resolved again.
	firstTry := t.callerPick == nil
	if t.callerPick == nil {
		own := t.launchPick()
		if t.CallerPermission != nil && !t.preservePermission {
			own.Permission = *t.CallerPermission // settled Permission is not the caller's choice on a read-back task
		}
		t.callerPick = &own
	}
	caller := *t.callerPick
	// Later tries restore the named inputs before applying current defaults.
	if !firstTry {
		if t.startFilled.Any() || !t.startNamed.Launcher {
			t.Launcher, t.Tier = caller.Launcher, caller.Tier
			t.Runtime, t.Channel = "", ""
		}
		if t.startFilled.Any() || !t.startNamed.NoModel {
			t.Model = caller.Model
		}
		if t.startFilled.Any() || !t.startNamed.Effort {
			t.Effort = caller.Effort
		}
		t.Speed = caller.Speed
		if !t.preservePermission {
			t.Permission = caller.Permission
		}
		t.Ultracode, t.AgyMode = models.CopyBool(caller.Ultracode), models.CopyString(caller.AgyMode)
		t.Resolved = nil
	}
	t.startFilled, t.startNamed = models.StartFill{}, models.StartNamed{}
	if replayLauncher != "" {
		origTier, origDefaulted := t.Tier, t.defaulted
		t.Launcher, t.Tier, t.Runtime, t.Channel, t.defaulted = replayLauncher, "", "", "", false
		defer func() { t.Tier, t.defaulted = origTier, origDefaulted }()
	}
	// A self-planning constraint applies only while a policy rule asks for it on this try.
	t.planFirst = false
	params := map[string]any{"model_source": models.PlanModelSource(t.TodoID, t.Schedule), "launcher": t.Launcher, "model": t.Model, "effort": t.Effort, "speed": t.Speed, "tier": t.Tier}
	if len(t.ModelAliases) != 0 {
		params["model_aliases"] = t.ModelAliases
	}
	if t.Host != "" {
		params["host"] = t.Host // before the fit: an engine host's runtime runs its own launchers (#8140)
	}
	// Start defaults apply before and after launcher resolution.
	defaults, facts, withDefaults := s.taskStartDefaults(ctx, t)
	presetNote := ""
	if withDefaults {
		presetNote = s.applyStartPreset(ctx, t, caller, defaults, params)
	}
	if dc.StartObserveGuard(firstTry, retry, t.reconnectReplay, t.HandoffID, t.ReuseTodo, t.TodoID) {
		if observe := s.initialDispatch(ctx, t, params, caller); observe != nil {
			defer func() {
				if err == nil {
					observe(mid, sid, t.Model, t.Effort)
				}
			}()
		}
	}
	if tier, _ := params["tier"].(string); strings.TrimSpace(tier) != "" {
		t.Tier = strings.TrimSpace(tier)
	}
	if t.startFilled.Preset {
		t.Resolved = nil
	}
	var keep *models.TierKeep
	if k := s.taskKeep(ctx, t); k != nil {
		prof, _ := s.models().ActiveTiers(ctx)
		if models.KeepsTier(prof, params, k.Prev) {
			if strings.TrimSpace(t.Tier) == "" {
				t.Tier = k.Prev.Tier
			}
			keep = k
		}
	}
	own := models.PickOf(params)
	var m Device
	var resolved assistantwire.ResolvedLaunchWire
	var tierPickRes *models.TierPick
	var fit models.StartAgent
	defer func() {
		if err != nil && t.admissionRelease != nil {
			t.admissionRelease()
			t.admissionRelease, t.admissionClaimMachine = nil, ""
		}
	}()
	resolveCtx := models.WithRetryDeferUnhealthy(ctx, retry, t.autoRetrying)
	placedEarly := t.Tier == "" && !t.canReroute() && t.Machine != "" && !s.collaborationRolesEnabled(ctx)
	if placedEarly {
		if m, err = s.placePlanStart(ctx, t, own, params, retry); err != nil {
			return "", "", err
		}
		resolved, tierPickRes, fit, _, err = s.resolvePlanTask(resolveCtx, t, launchadapt.DraftFromTaskPlan, keep, &m)
	} else {
		resolved, tierPickRes, fit, _, err = s.resolvePlanTask(resolveCtx, t, launchadapt.DraftFromTaskPlan, keep)
	}
	if err != nil {
		err = s.models().FixedQuotaRefusal(ctx, t.Machine, placementrank.IsFixed(t.MachinePolicy), err)
		if t.startAttempt != nil {
			return s.reconcileKeyedOutcome(ctx, t, err, false)
		}
		return "", "", err
	}
	s.models().ApplyResolvedToParams(ctx, resolved, params, fit)
	t.Dispatch, t.tierChoice = nil, tierPickRes
	if t.Dispatch = tierPickRes.TaskDispatch(keep, t.startFilled.Preset); t.Dispatch != nil {
		defer func() {
			if err != nil && t.Dispatch != nil && failedStart(err) {
				t.Dispatch.Failed++
			}
			if err == nil && sid != "" {
				row := models.ModelRoutingOf(*tierPickRes, mid)
				row.TodoID, row.PlanID, row.TaskIndex, row.SessionID = t.TodoID, t.planID, t.planIndex, sid
				s.models().RecordModelRouting(ctx, row)
			}
		}()
	}
	if t.defaulted || t.Launcher == "" {
		own.Launcher, t.defaulted = "", true
	}
	t.Launcher, t.Model, t.Effort, t.Speed = cmp.Or(resolved.LegacyLauncher, resolved.Runtime), resolved.EffectiveModel(), resolved.Effort, resolved.Speed
	if notice := models.FormatLaunchNotices(resolved, s.lang(ctx)); notice != "" {
		t.noteWhy(notice)
		if !t.startFilled.Preset && resolved.SwappedLauncher() {
			t.startNamed.Launcher, t.startNamed.NoModel = true, resolved.EffectiveModel() == ""
		}
	}
	if !placedEarly {
		if m, err = s.placePlanStart(ctx, t, own, params, retry); err != nil {
			return "", "", err
		}
	}
	if (t.startAttempt != nil || t.reconnectReplay) && !s.supportsStartIdempotency(m) {
		return "", "", &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(s.lang(ctx), "assistant-tasks.start_replay_requires_update")}
	}
	if t.reconnectReplay {
		if todo, ok := s.todoNow(t.TodoID); !ok || !todoWaitsForStart(todo, t.Queue.QueuedAt) {
			return "", "", db.ErrTodoCompleted
		}
	}
	rerouted := m.ID != string(resolved.Machine)
	if tierPickRes != nil {
		if rerouted {
			if t.Dispatch != nil && t.Dispatch.QuotaNote == tierPickRes.QuotaNote {
				t.Dispatch.QuotaNote = "" // the estimate belongs to the original computer
			}
		} else if tierPickRes.QuotaBlocked {
			return "", "", errors.New(tierPickRes.QuotaNote)
		}
	}
	if t.Parent != "" && params["host"] == nil && s.taskWorktreeKind(ctx, t) == proto.EngineOrca {
		params["host"] = proto.EngineOrca
	}
	// If placement rerouted to a different computer, re-resolve on m.ID and verify explicit choices did not drift.
	if rerouted {
		if t.Host == "" && resolved.Host == "companion" {
			delete(params, "host") // the new computer must advertise support for this launcher independently
		}
		fit, err = s.fitTaskLauncher(ctx, t, m, own, params)
		if err != nil {
			return "", "", err
		}
		if t.Resolved != nil {
			resolved = *t.Resolved
		}
		if t.tierChoice != nil && t.tierChoice != tierPickRes {
			tierPickRes = t.tierChoice
			t.Dispatch = tierPickRes.TaskDispatch(keep, t.startFilled.Preset)
			if tierPickRes.QuotaBlocked {
				return "", "", errors.New(tierPickRes.QuotaNote)
			}
		}
	}
	checkFinalQuota := rerouted
	if tierPickRes != nil {
		checkedModel := cmp.Or(tierPickRes.ResolvedModel, tierPickRes.Tier.Model)
		checkFinalQuota = rerouted || tierPickRes.Tier.Launcher != t.Launcher || checkedModel != t.Model
	}
	if checkFinalQuota && t.Launcher != "" {
		if block := s.models().TaskQuotaBlock(tierPickRes.TaskQuotaContext(ctx), m.ID, t.Launcher, t.Model); block != nil {
			return "", "", errors.New(block.QuotaNote)
		}
	}
	if err := models.CheckHostLauncher(params, fit); err != nil {
		return "", "", err
	}
	companion := false
	if t.inPane != "" || t.backendWorkspace() {
		if t.Host == "" && resolved.Host == "companion" {
			delete(params, "host")
		}
	} else if t.Host == "" && resolved.Host == "companion" {
		params["host"], companion = proto.HostAgy, true
	}
	if t.CallerPermission != nil && !t.preservePermission {
		keepSettled := false
		if retry && settledPermission != "" && *t.CallerPermission == "" && t.RetryFromAgent != "" {
			// The failed agent kind is durable evidence; launcher names can change meaning across queued reroutes.
			keepSettled = t.RetryFromAgent == fit.Agent && !t.RetryFromAllowAll
		}
		if keepSettled {
			t.Permission = settledPermission
		} else {
			t.Permission = *t.CallerPermission // a different runtime settles from the caller's value, not an earlier try's mode
			t.normalizeReadonlyPermission(s.settings(ctx).Permissions.Readonly())
		}
	}
	if mode := dispatchcap.TaskWorkspaceMode(t.Capability, resolved, t.CallerPermission, t.Readonly); mode != "" && !t.preservePermission {
		t.Permission, t.preservePermission = mode, true
	}
	t.preservePermission = t.preservePermission || (t.CallerPermission != nil && strings.TrimSpace(*t.CallerPermission) != "" && !t.Readonly) // X3/G20: explicit writable caller mode survives allow-all absorption; readonly keeps the ceiling settlement below
	t.Model = resolved.EffectiveModel()
	configuredMode := resolved.ConfiguredLegacyMode()
	delete(params, "permission_mode")
	if !t.preservePermission {
		t.Permission = dispatchcap.TaskDefault(fit, t.Readonly, t.Permission, configuredMode, nil)
	}
	modes := fit.TakesModes()
	if !t.preservePermission && t.CallerPermission != nil && t.Permission == "" && modes {
		t.Permission = s.taskPermission(ctx, t.Machine, nil)
	}
	if t.PermissionSource == "native" && modes && (configuredMode != "" || dispatchcap.ExplicitCallerPermission(t.CallerPermission)) {
		return "", "", permconfirm.ErrExecutionPermissionChanged
	}
	if t.ExecutionDecisionID == "" && t.PermissionConfirmation == nil && t.Permission != "" && t.PermissionSource != "native" {
		t.PermissionSource = permconfirm.TaskModeSource(resolved, fit, t.Permission, s.settings(ctx).Permissions.DefaultMode())
	}
	if !models.StartTakesEffort(fit.Agent) {
		delete(params, "effort")
		t.Effort = ""
	}
	if withDefaults { // only what the task left open, after the fit, which may itself have filled some in
		s.applyStartExtras(ctx, t, caller, facts, defaults, fit.Agent, params, presetNote)
	}
	defaultGoal := s.applyStartGoal(ctx, t, defaults, withDefaults, fit.Agent, models.DefaultGoalRefusedOn(m, params, fit), params)
	if t.startAttempt == nil && (placementrank.IsFixed(t.MachinePolicy) || (t.Tier != "" && !t.startFilled.Preset) || retry || t.autoRetrying) {
		launcher := s.models().StartLauncher(ctx, t.Launcher)
		r, bad := s.models().LauncherUnusableNowFor(ctx, m.ID, launcher, t.Model)
		if bad && r.Kind == models.ErrKindUsageLimit && tierPickRes != nil {
			available, _, _ := s.models().AvailabilityOn(m.ID).Check(ctx, launcher)
			bad = !available
		}
		if bad && !(retry && (r.Kind == models.ErrKindNotInTerminal || (!t.autoRetrying && r.Kind == models.ErrKindTerminalReview))) && !(t.autoRetrying && r.Kind == models.ErrKindTimeout) {
			return "", "", i18n.Err("assistant-tasks.fixed_launcher_unhealthy", i18n.Args{
				"machine": m.ID, "launcher": t.Launcher, "reason": r.Error,
			})
		}
	}
	if _, blocked := s.models().ModelQuotaUnavailableNow(ctx, m.ID, t.Launcher, t.Model); blocked {
		return "", "", i18n.Err("assistant-start.model_quota_unavailable", i18n.Args{"model": t.Model})
	}
	if err := s.checkRequestStart(ctx, *t); err != nil {
		return "", "", err
	}
	confirmation, err := t.launchConfirmation()
	if err != nil {
		return "", "", err
	}
	if err := permconfirm.ValidateTaskPermissionStart(confirmation, t.Readonly, t.Permission, t.Capability, m.ID, m.Engine, permissionWorkspace(*t), t.backendHost(), resolved, fit); err != nil {
		return "", "", err
	}
	if t.ExecutionDecisionID != "" {
		if err := s.checkExecutionStart(ctx, t, m, resolved, fit); err != nil {
			return "", "", err
		}
	}
	sourceCwd, sourceRunDir := t.Cwd, taskRunDir(*t)
	if err := s.admitTaskWorkspace(ctx, t); err != nil {
		return "", "", err
	}
	if t.usesPreparedWorkspace() || (t.Workspace != nil && t.Workspace.Mode == workspaceNew && t.WorkspaceResolved != nil && t.WorkspaceResolved.Created) {
		defer func() {
			if err == nil || startResultUnknown(err) {
				return
			}
			if t.usesPreparedWorkspace() {
				s.releaseUnusedBackendStart(ctx, t)
				return
			}
			var hold *standingLaunchHoldError
			if errors.As(err, &hold) && t.WorkspaceResolved != nil && t.WorkspaceResolved.Path != "" {
				rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				remErr := s.call(rctx, t.Machine, "worktree.remove", map[string]any{"path": t.WorkspaceResolved.Path}, nil)
				rcancel()
				if remErr == nil {
					hold.releasedWorktree = true
				} else {
					s.logf("task %s: release unused worktree %s: %v", t.TodoID, t.WorkspaceResolved.Path, remErr)
				}
			}
		}()
	}
	if t.rememberKind { // "start these directly": the machine and repository that run, now that admission fixed them
		t.rememberKind = false
		s.trustKinds(ctx, []PlanTask{*t})
	}
	if t.grantSchedule != "" { // "let this scheduled task start these": the same kind, the schedule's own (#8045)
		id := t.grantSchedule
		t.grantSchedule = ""
		s.grantScheduleKind(ctx, id, *t)
	}
	effectiveAgyMode := ""
	if t.AgyMode != nil {
		effectiveAgyMode = strings.TrimSpace(*t.AgyMode)
	}
	if facts.Guest || facts.Origin == conversationhistory.OriginInbox {
		if effectiveAgyMode != "" {
			s.logf("task %s: agy_mode %q blocked (%s)", t.TodoID, effectiveAgyMode, agyRestrictionLabel(facts.Origin, facts.Guest))
		}
		effectiveAgyMode = ""
	}
	taskPrompt, promptContinues := cmpOr(t.rolePrompt, t.Prompt), t.Continues
	var handoff *TodoContextHandoff
	freshRerun := false
	if t.HandoffID != "" {
		handoff, err = s.getTodoContextHandoff(ctx, t.HandoffID)
		if err != nil {
			return "", "", err
		}
		if handoff == nil || handoff.TodoID.String() != t.TodoID {
			return "", "", errors.New("the saved handoff for this to-do is unavailable")
		}
		if err := checkHandoffBrief(t, *handoff); err != nil {
			return "", "", err
		}
		if !retry {
			params["op_id"] = string(handoff.ID)
		}
		freshRerun = handoff.Strategy == handoffStrategyOriginalRerun
		if freshRerun {
			taskPrompt, promptContinues = handoff.Summary, ""
		}
	}
	prompt := agentprompt.ApplyAgyMode(fit.Agent, effectiveAgyMode, taskPrompt)
	prompt = s.withRoleInstruction(ctx, fit.Agent, prompt, tierPickRes)
	if handoff != nil && !freshRerun {
		handoffContext := strings.TrimSpace(handoff.Summary)
		if handoff.Budget != nil && s.collaborationRolesEnabled(ctx) {
			handoffContext = strings.TrimSpace(prompts.RenderEngineHandoffMessage(prompts.EngineHandoffMessage{
				From: handoff.SourceAgent, To: handoff.TargetAgent, Model: handoff.TargetModel,
				FromTier: handoff.SourceTier, ToTier: handoff.TargetTier, HandoffID: string(handoff.ID), TodoID: handoff.TodoID.String(),
				Text: handoffContext,
			}))
			params["compact_handoff_id"] = string(handoff.ID)
		}
		prompt = agentprompt.WithContext(fit.Agent, prompt, handoffContext)
	}
	if t.usesPreparedWorkspace() && len(t.WorkspaceResolved.Repositories) > 0 {
		rows, err := json.Marshal(t.WorkspaceResolved.Repositories)
		if err != nil {
			return "", "", err
		}
		prompt += "\n\n" + prompts.RenderWorkspaceRepositories(string(rows), answerLanguage(s.hello(ctx).Locale))
	}
	cfg := s.settings(ctx)
	slim := t.Role != roleLeader && cfg.Prompt.WorkerSlim()
	current, ok := s.todoNow(t.TodoID)
	investigation := t.Readonly || t.MultiIssueReport || ok && current.Supervision != nil && !current.Supervision.Investigation.UnreportedEmpty()
	var rules []string
	if investigation && !slim {
		rules = append(rules, prompts.RenderTaskInvestigation())
	}
	if strings.TrimSpace(t.Context) != "" {
		prompt += "\n\n" + t.Context
	}
	if promptContinues != "" && !slim {
		prompt += "\n\n" + prompts.RenderTaskContinuation(prompts.TaskContinuation{TodoID: promptContinues, Readonly: t.Readonly})
	}
	language := answerLanguage(s.hello(ctx).Locale)
	prompt = prompts.WithReadonlyTaskConstraint(prompt, language, t.Readonly)
	if !t.Readonly && t.OwnerStep == ownerStepIrreversible {
		prompt += "\n\n" + prompts.RenderIrreversibleTaskConstraint(language)
	}
	if t.planFirst && !slim {
		prompt += "\n\n" + prompts.RenderPlanFirstTaskConstraint()
	}
	var entry prompts.TaskHandoff // none verified: no to-do
	if t.TodoID != "" {
		entryHost := models.TaskEntryHost(m, params, t.inPane != "")
		entry = s.taskEntryWithHost(ctx, m.ID, fit, entryHost)
	}
	t.verifiedReportChannel = entry.VerifiedEntry()
	entry.Readonly, entry.Language = t.Readonly, language
	contract := s.tbriefs.EffectiveOfTodo(s, t.TodoID, t.Brief)
	criteria := t.DoneWhen
	if t.Role != roleLeader {
		criteria = workerPromptCriteria(t)
	}
	if slim {
		if len(t.DoneWhen) > 0 {
			prompt += "\n\n" + prompts.RenderSlimTaskDoneWhen(criteria, language)
		}
		rules = append(rules, prompts.RenderSlimTaskHandoff(slimTaskHandoffInput(ctx, s, entry, t, contract.WorkModeNow, promptContinues, t.TodoID != "", investigation, ok && current.RolePipeline != nil)))
	} else {
		if len(t.DoneWhen) > 0 { // what the supervisor will check (supervise.go)
			prompt += "\n\n" + prompts.RenderTaskDoneWhen(criteria)
		}
		if t.TodoID != "" {
			rules = append(rules, prompts.RenderTaskHandoff(entry))
		}
		switch {
		case t.Role == roleLeader: // the leader uses the same verified entry as the handoff note above
			rules = append(rules, prompts.RenderTaskLeader(prompts.TaskLeader{Terminal: entry.Terminal()}))
		case t.Parent != "":
			rules = append(rules, prompts.RenderTaskWorker(s.autonomousOrchestration(ctx)))
		}
	}
	prompt = taskapp.WithOutOfBounds(prompt, t.OutOfBounds, contract.OutOfBounds, handoff != nil && !freshRerun)
	// Keep the attachment syntax available even when the task does not explicitly ask for a file (#10511).
	if slim {
		rules = append(rules, taskapp.SlimWorkerTaskFiles(language, []string{t.Prompt, t.Goal, t.Context}, t.DoneWhen))
	} else {
		rules = append(rules, prompts.RenderTaskFiles(language))
	}
	delivery := !t.Readonly && s.deliveryGateForMode(ctx, contract.CompletionModeNow) == deliveryGateLive
	if delivery {
		rules = append(rules, prompts.RenderTaskDelivery(string(s.lang(ctx))))
	}
	supervised := t.Supervisor != "" || t.Parent != "" || ok && current.Supervision != nil && current.Supervision.Supervisor != ""
	skipCloseout := closeout.SkipBriefForSupervisedTask(supervised, slim, t.verifiedReportChannel, delivery)
	if !skipCloseout {
		if brief := s.closeoutBrief(ctx, m.ID, delivery); brief != "" {
			rules = append(rules, brief)
		}
	}
	// Project, direction and decision context follows the assignment unless skipped.
	direction := s.taskDirectionOf(ctx, t)
	includeMemory, slimMemory := knowledge.ProjectMemoryDispatchBehavior(knowledge.ResolveProjectMemoryMode(t.ProjectMemoryMode, t.SkipProjectMemory, slim))
	background := ""
	if includeMemory {
		background = s.projectHandoffContextForTodoMode(ctx, m.ID, t.Cwd, direction, s.todoForPlanContext(t), slimMemory)
	}
	var repoPaths []string
	if t.usesPreparedWorkspace() {
		for _, repo := range t.WorkspaceResolved.Repositories {
			if repo.AbsolutePath == t.Cwd {
				continue
			}
			repoPaths = append(repoPaths, repo.AbsolutePath)
			if includeMemory {
				if info := s.projectHandoffContextForTodoMode(ctx, m.ID, repo.AbsolutePath, direction, Todo{}, slimMemory); info != "" {
					background = strings.TrimSpace(background + "\n\n" + repo.AbsolutePath + "\n" + info)
				}
			}
		}
	}
	if !freshRerun {
		if decisions := s.todoHandoffDecisionsContext(ctx, t.TodoID); decisions != "" {
			background = strings.TrimSpace(background + "\n\n" + decisions)
		}
	}
	handoffTask := *t
	handoffTask.Goal = contract.Goal
	carried := s.handOffMemory(ctx, handoffTask, m.ID)
	if memory := carried.dispatch.Slot(); memory != "" {
		background = strings.TrimSpace(background + "\n\n" + memory)
		noteCtx, todoID := context.WithoutCancel(ctx), t.TodoID
		defer func() {
			if err == nil && sid != "" && t.deferredStart == nil {
				s.noteHandOffMemory(noteCtx, t.Supervisor, todoID, carried)
			}
		}()
	}
	if background != "" {
		prompt += "\n\n" + background
	}
	if len(rules) > 0 {
		framework := strings.Join(rules, "\n\n")
		if m.TaskInstructions {
			params["task_instructions"] = framework
		} else {
			prompt += "\n\n" + framework // old nodes must receive every required rule
		}
	}
	if s.settings(ctx).NotesEnabled() && !facts.Guest {
		if todo, ok := s.todoNow(t.TodoID); ok && todo.Origin != "" && todo.DoneAt == nil {
			prompt = s.withAgentNotes(ctx, m, t.Cwd, t.TodoID, t.AgentNotes, prompt)
		}
	}
	basePrompt := prompt
	var handed handedAttachments
	if len(t.Attachments)+len(t.Mentioned) > 0 {
		handed = s.handAttachments(ctx, t.AttachFrom, m.ID, t.Attachments, t.Mentioned)
	}
	buildPrompt := func(list standing.StandingAuthorizations) (string, error) {
		pText, err := s.withStandingAuthorizationsFromList(ctx, list, m.ID, t.Cwd, basePrompt, repoPaths...)
		if err != nil {
			return "", err
		}
		if handed.text() != "" {
			pText = withAttachments(pText, handed)
			if params["task_instructions"] != nil {
				params["task_attachments"] = handed.text()
				pText = strings.TrimSuffix(pText, "\n\n"+handed.text())
			}
		}
		if t.spaceWorkspace() && t.WorkspaceResolved != nil {
			pText = s.withSpaceTaskPrompt(ctx, pText, t.Workspace, nodeproto.SpaceWorkspaceResult{
				SpaceDir: t.WorkspaceResolved.SpaceDir, TargetDir: t.WorkspaceResolved.TargetDir,
			}, t.Readonly)
		}
		return pText, nil
	}
	if t.TodoID != "" {
		if current, ok := s.todoNow(t.TodoID); ok && len(current.Images) > 0 {
			rows, err := s.todoImageContents(ctx, current)
			if err != nil {
				return "", "", err
			}
			params["images"] = todoProtoImages(rows)
		}
	}
	params["cwd"], params["prompt"], params["tab_name"] = t.Cwd, basePrompt, localTabName(t.Title)
	agentnaming.SetExplicitStartTitle(params, t.Title)
	startID := taskStartIDPrefix + newStartSessionID()
	if t.startAttempt != nil {
		startID = taskStartIDPrefix + string(t.startAttempt.Key)
	}
	params["client_msg_id"], params["message_source"] = cmp.Or(t.WaitInputID, startID), &proto.MessageSource{Kind: proto.SourceConversation}
	if w := t.WorkspaceResolved; w != nil && w.WorkspaceID != "" {
		params["workspace_id"] = w.WorkspaceID
		if w.Created || w.Reused {
			params["reopen_worktree_workspace"] = true
		}
	}
	ctx, unlockTaskSpace, err := s.withTaskSpaceStart(ctx, *t, m, params)
	if err != nil {
		return "", "", err
	}
	defer unlockTaskSpace()
	if t.Model != "" {
		params["model"] = t.Model
	}
	if mode := fit.TaskStartMode(t.Permission, t.Capability, resolved, t.CallerPermission, t.Readonly, func() string {
		return s.taskPermission(ctx, m.ID, nil)
	}); mode != "" {
		params["permission_mode"] = mode
	} // else none, plan included: a read-only task's first message carries the constraint (above)
	confirmation, err = t.launchConfirmation()
	if err != nil {
		return "", "", err
	}
	if err := permconfirm.CheckLaunchParams(t.ExecutionDecisionID, confirmation, sourceCwd, t.Permission, params); err != nil {
		return "", "", err
	}
	if t.Ultracode != nil && *t.Ultracode {
		params["ultracode"] = true
	}
	if t.inPane != "" { // a retry in the tab an earlier try did not start in (start_remedy.go)
		params["in_pane"] = t.inPane
	}
	var res struct {
		Session                       proto.Session            `json:"session"`
		Terminal                      *devicewire.TaskTerminal `json:"task_terminal,omitempty"`
		Instead                       *proto.StartInstead      `json:"instead"`
		ReadonlyReportChannelVerified *bool                    `json:"readonly_report_channel_verified,omitempty"`
		TaskInstructionChannel        string                   `json:"task_instruction_channel,omitempty"`
	}
	picked, _ := params["launcher"].(string)
	target := dc.ResolveStartTarget(ctx, s.store(), params, t.run != nil || t.HandoffID != "", t.StartOpID)
	if target == nil {
		t.dispatchActionKey = ""
	}
	startLauncher := s.models().StartLauncher(ctx, picked)
	if t.canWaitForReconnect() && (t.startAttempt != nil || t.StartOpID == "" && s.supportsStartIdempotency(m)) {
		if err := s.ensureStartAttempt(ctx, t, m.ID, startLauncher); err != nil {
			return "", "", err
		}
		params["idempotency_key"] = t.startAttempt.Key
		params["op_id"] = t.StartOpID // older managers can still reconcile this launch
	}
	t.TerminalTarget = taskTerminalTarget{}
	terminalToken := ""
	if t.CloseTabOnAccept && !retry && t.inPane == "" {
		if t.startAttempt != nil {
			terminalToken = t.startAttempt.TerminalToken
		} else {
			terminalToken = newStartSessionID()
		}
		params["task_terminal_token"] = terminalToken
	}
	if t.startAttemptAt.IsZero() {
		t.startAttemptAt = time.Now().UTC()
	}
	knownIDs := t.preStartSessionIDs
	if knownIDs == nil {
		lctx, lcancel := context.WithTimeout(ctx, agentStartListTimeout)
		knownIDs, _ = s.knownSessionIDs(lctx, m.ID)
		lcancel()
		t.preStartSessionIDs = knownIDs
	}
	if _, hasOp := params["op_id"]; !hasOp && t.TodoID != "" && t.startAttempt == nil {
		if t.StartOpID == "" {
			t.StartOpID = "op_" + randomHex(12)
			if t.planID != "" && !t.ordinaryAdmissionClaim() {
				pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
				if saveErr := s.patchPlanTask(pctx, t.planID, t.planIndex, func(pt *PlanTask) {
					if pt.TodoID == t.TodoID && pt.StartOpID == "" {
						pt.StartOpID, pt.dispatchActionKey = t.StartOpID, t.dispatchActionKey
					}
				}); saveErr != nil {
					s.logf("task %s: save start_op_id: %v", t.TodoID, saveErr)
				}
				pcancel()
			}
		}
		params["op_id"] = t.StartOpID
	}
	if t.TodoID != "" && s.supportsTodoCreationID(m) {
		params["todo_creation_id"] = t.TodoID
	}
	if _, dedicated := t.dedicatedWorkspaceDir(); t.TodoID != "" && dedicated {
		params["exclusive_workspace"] = true
	}
	expectID := ""
	if s.models().LauncherAgent(ctx, m.ID, s.models().StartLauncher(ctx, picked)) == "claude" {
		expectID = newStartSessionID()
		params["session_id"] = expectID
	}
	s.setPlanThen(ctx, m.ID, params, t.Capability)
	if assistantwire.TaskEnforcesReadonly(t.Readonly, t.Resolved) {
		params["enforce_readonly"] = true
	}
	if len(t.ToolEnv) > 0 {
		params["tool_env"] = maps.Clone(t.ToolEnv)
	}
	if t.BoundaryConstraints.Active() {
		if err := s.requireNodeBoundary(m, t.BoundaryConstraints); err != nil {
			return "", "", err
		}
		params[proto.ParamBoundaryConstraints] = t.BoundaryConstraints.Clone()
	}
	deferredImages, _ := params["images"].([]proto.Image)
	companionTarget := t.inPane == "" && !t.backendWorkspace() && params["host"] == proto.HostAgy
	// A role-bearing Companion start must not attach MCP before linkPlanAgent can answer its identity-scoped tools/list.
	// The real ACP id comes back first; only a Companion that actually answers Starting is activated after the link.
	if companionTarget && (t.Role == roleLeader || t.Parent != "") && (agentprompt.DeferredTaskPrompt(prompt, params) != "" || len(deferredImages) > 0) {
		params["defer_mcp"] = true
	}
	noteDeferredStart := func(session proto.Session, dedicatedTaskChannel bool) {
		if params["defer_mcp"] != true || !session.Starting {
			return
		}
		clientMsgID, _ := params["client_msg_id"].(string)
		permMode, _ := params["permission_mode"].(string)
		// Resolution can enforce read-only even without the legacy task flag.
		if params["enforce_readonly"] == true {
			permMode = proto.ModeDefault
		}
		t.deferredStart = &deferredTaskStart{carried: carried, text: agentprompt.DeferredTaskPromptForChannel(prompt, params, dedicatedTaskChannel), images: append([]proto.Image(nil), deferredImages...), clientMsgID: clientMsgID, permissionMode: permMode}
	}
	budgetReserved, budgetCtx := false, ctx
	callNode := func() error {
		if err := s.checkContinuationScope(t); err != nil {
			return err
		}
		if err := s.checkRequestStart(ctx, *t); err != nil {
			return err
		}
		if err := s.checkClaimedGatewayStart(ctx, *t); err != nil {
			return err
		}
		if err := s.checkTodoDispatch(ctx, *t); err != nil {
			return err
		}
		if t.reconnectReplay {
			if err := s.checkReconnectTodo(ctx, *t); err != nil {
				return err
			}
		}
		builtPrompt, err := s.prepareStandingLaunchAttempt(ctx, t, sourceCwd, sourceRunDir, buildPrompt)
		if err != nil {
			return err
		}
		paramsModel, _ := params["model"].(string)
		if err := checkStopLossStart(s, ctx, t.TodoID, m.ID, startLauncher, cmp.Or(paramsModel, resolved.EffectiveModel(), t.Model)); err != nil {
			return err
		}
		if !budgetReserved {
			var rerr error
			if budgetCtx, rerr = budgetRuntime(s).ReservePlanTask(ctx, t.TodoID, t.spawnedSubagent, retry, t.autoRetrying, t.budgetChildCharged); rerr != nil {
				return rerr
			}
			budgetReserved, t.budgetChildCharged = true, true
		}
		prompt = builtPrompt
		params["prompt"] = prompt
		todo, _ := s.todoNow(t.TodoID)
		taskSrcMachine, taskSrcSessions := "", []string{t.Supervisor, supervisorOf(todo), todo.Origin}
		if spawn, ok := ctx.Value(taskSpawnLaunchKey{}).(assistantwire.LaunchCallerInput); ok {
			taskSrcMachine, taskSrcSessions = s.canonical(spawn.ParentMachine), append([]string{spawn.ParentSession}, taskSrcSessions...)
		}
		s.autonomyEngine().PropagateAndAttachTaskTaint(ctx, taskSrcMachine, taskSrcSessions, todo.InboxItem, facts.Origin, carried.dispatch.Inspect(builtPrompt), params, time.Now())
		res.TaskInstructionChannel = ""
		bindCtx := context.WithValue(carried.dispatch.Bind(budgetCtx), placementBindKey{}, p)
		if req, ok := sharedelegation.ConsumeTaskDelegation(&shareDel, &s.humanSent.planGrants, t.planID, t.planIndex, t.TodoID, retry, t.reconnectReplay, s.supportsTodoCreationID(m)); ok {
			bindCtx = devicewire.WithShareDelegation(bindCtx, req)
		}
		if t.ordinaryAdmissionClaim() && t.startAttempt == nil {
			if err := s.recordAdmissionLaunch(ctx, t, m.ID); err != nil {
				return &gatewayQueueStateError{cause: err}
			}
		}
		if !t.usesPreparedWorkspace() {
			if t.launchAttempted != nil {
				bindCtx = context.WithValue(bindCtx, launchAttemptedKey{}, t.launchAttempted)
			}
			return s.call(bindCtx, m.ID, DeviceSessionStart, params, &res)
		}
		return s.startBackendTask(bindCtx, t, params, &res)
	}
	noticeTodoID := t.TodoID
	if t.spawnedSubagent || ctx.Value(taskSpawnLaunchKey{}) != nil {
		noticeTodoID = ""
	}
	start := func() error {
		return s.startWithCodexRoute(noticeTodoID, fit.Agent, params, callNode, func() {
			s.saveTaskWhy(ctx, t, placementrank.AppendWhyNote(t.Why, i18n.T(s.lang(ctx), taskapp.CodexRouteNoticeKey)))
		})
	}
	sentAt := time.Now()
	if skipCloseout && expectID != "" {
		s.stages().NoteSlimCloseoutSkip(s.canonical(m.ID), expectID)
		defer func() {
			if err != nil {
				s.stages().ClearSlimCloseoutSkip(s.canonical(m.ID), expectID)
			}
		}()
	}
	err = start()
	// Extras the agent it landed on cannot have (ultracode #3596, a start goal: start_defaults.go) are each dropped
	// once, in whatever order the node refuses them; both refusals come before anything starts.
	var skipped string
	var refused bool
	for range 3 {
		if reason, no := s.goalRefusal(err, params); no {
			delete(params, "goal")
			s.logf("task %s: start: %s; starting without a goal", t.TodoID, reason)
			if !defaultGoal { // a goal the owner never asked for is no news on the task's card
				t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.start_goal_skipped", i18n.Args{"reason": reason}))
			}
			err = start()
			continue
		}
		if reason, no := s.ultracodeRefusal(ctx, err, params); no {
			skipped, refused = reason, true
			delete(params, "ultracode")
			s.logf("task %s: start: %s; starting without ultracode", t.TodoID, skipped)
			err = start()
			continue
		}
		// The companion the hub picked went away before the start reached it: nothing ran, and the start goes to the
		// computer's default host instead (a pane), never for a read-only task, which does not fall back to a pane.
		if companionAway(err, companion) && !t.Readonly && t.PermissionConfirmation == nil && t.ExecutionDecisionID == "" {
			companion = false
			delete(params, "host")
			delete(params, "defer_mcp")
			s.logf("task %s: start: the Antigravity companion is not connected on %s; starting in its default host", t.TodoID, m.ID)
			if err := s.checkContinuationScope(t); err != nil {
				return "", "", err
			}
			if err := s.checkRequestStart(ctx, *t); err != nil {
				return "", "", err
			}
			err = start()
			continue
		}
		break
	}
	finish := func(mid string, sess proto.Session, live bool) (string, string, error) {
		t.NativePermission = sess.PermissionMode
		resolved.Workdir = t.Cwd
		resolved.DelegatedReadScopes, resolved.BoundaryConstraints = t.DelegatedReadScopes, t.BoundaryConstraints.Clone()
		resolved.Agent, resolved.ActualModel = cmp.Or(sess.Agent, resolved.Agent), sess.Model
		t.Resolved = &resolved
		if dispatch := t.Dispatch; dispatch != nil {
			dispatch.RequestedTier = resolved.RequestedPreset
			dispatch.Effort, dispatch.Speed, dispatch.ActualModel = resolved.Effort, resolved.Speed, resolved.ActualModel
		}
		meta := launchCustodyMeta{Origin: "task_plan", TodoID: t.TodoID}
		if spawn, ok := ctx.Value(taskSpawnLaunchKey{}).(assistantwire.LaunchCallerInput); ok {
			meta.ParentKind, meta.ParentMachine, meta.ParentSession, meta.Origin = db.CustodyParentAgent, spawn.ParentMachine, spawn.ParentSession, proto.SubagentOriginSpawned
		} else {
			parent := t.Supervisor
			if parent == "" {
				todo, _ := s.todoNow(t.TodoID)
				parent = cmp.Or(supervisorOf(todo), todo.Origin)
			}
			meta.ParentKind, meta.ParentMachine, meta.ParentSession = todoCustodyParent(parent)
		}
		s.recordCustodyResolvedLaunch(ctx, mid, sess.SessionID, resolved, meta)
		if err := s.checkStartedPermission(ctx, t, mid, sess, live); err != nil {
			return mid, sess.SessionID, err
		}
		if ct, _ := params[proto.ParamContentTaint].(*proto.ContentTaint); ct.Active() {
			s.autonomyEngine().SetSessionContentTaint(s.canonical(mid), sess.SessionID, ct, time.Now())
		}
		t.startedAgent = cmp.Or(sess.Agent, fit.Snapshot)
		noteDeferredStart(sess, !live && res.TaskInstructionChannel != "")
		if err := checkStopLossPostStart(s, ctx, t.TodoID, mid, cmp.Or(sess.Launcher, sess.Agent, startLauncher), cmp.Or(sess.Model, resolved.EffectiveModel(), t.Model), sess.SessionID); err != nil {
			return "", "", err
		}
		s.agentNaming().NameAgentTabLater(agentnaming.TabNameStart(mid, sess, params["tab_name"].(string), t.Title))
		return mid, sess.SessionID, nil
	}
	if err != nil {
		var stateErr *gatewayQueueStateError
		var blocked *todoStartBlocked
		var holdErr *standingLaunchHoldError
		if workflowbudget.IsPaused(err) || stoploss.IsBlocked(err) {
			_ = s.clearRecordedStartAttempt(context.WithoutCancel(ctx), t)
			return "", "", err
		}
		if err == errGatewayTaskHandled || errors.As(err, &stateErr) || errors.As(err, &blocked) || errors.As(err, &holdErr) || errors.Is(err, errLaunchClaimMismatch) {
			return "", "", err
		}
		if params["visitor_bind"] != nil {
			knownIDs = nil
		}
		attrLauncher := startLauncher
		if t.startAttempt != nil && t.startAttempt.Launcher != "" {
			attrLauncher = t.startAttempt.Launcher
		}
		s.models().RecordStartFailure(ctx, m.ID, attrLauncher, err)
		if t.startAttempt != nil && (startfailure.AttemptUnconfirmed(err, startResultUnknown(err), nodeDelivered(err)) || s.reconnectStartError(ctx, *t, err)) {
			return "", "", err // only replay the saved key on its original computer
		}
		if _, dedicated := t.dedicatedWorkspaceDir(); refusedWith(err, proto.CodeWorkspaceSessionActive) && dedicated {
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartListTimeout)
			rm, rsid, found, _, _ := s.startedMeanwhile(rctx, *t)
			rcancel()
			if found && rsid != "" {
				s.logf("task %s: workspace already holds late session %s/%s; adopting instead of failing", t.TodoID, rm, rsid)
				sess, _ := s.session(context.WithoutCancel(ctx), rm, rsid)
				sess.SessionID = rsid
				return finish(rm, sess, true)
			}
		}
		if startResultUnknown(err) {
			if opID := cmp.Or(t.StartOpID, t.HandoffID); opID != "" {
				qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartListTimeout)
				st, ok := s.queryStartOpStatus(qctx, m.ID, opID)
				qcancel()
				if ok {
					switch st.State {
					case proto.StartStatusStarted:
						if rsid := strings.TrimSpace(st.SessionID.String()); rsid != "" {
							if linked, lok := s.knownTodoSessionIDs(context.WithoutCancel(ctx), m.ID); lok {
								sess, _ := s.session(context.WithoutCancel(ctx), m.ID, rsid)
								sess.SessionID = rsid
								if !startfailure.SessionBelongsToOtherTodo(sess, t.TodoID, linked) {
									s.logf("task %s: start.status(%s) confirmed session %s/%s; adopting", t.TodoID, opID, m.ID, rsid)
									return finish(m.ID, sess, true)
								}
							}
						}
					case proto.StartStatusPending:
						// The node confirmed the original start is still running; hand back to auto-retry's
						// start.status wait rather than polling or launching another start (#21106).
						return "", "", err
					}
				}
			}
		}
		if !t.usesPreparedWorkspace() && startResultUnknown(err) {
			if t.startWithoutReplay() {
				if expectID != "" {
					lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartListTimeout)
					session, found := s.adoptStartedSession(lookup, m, s.models().StartLauncher(ctx, picked), t.Cwd, expectID, nil)
					cancel()
					if found {
						return finish(m.ID, session, true)
					}
				}
				return "", "", err
			}
			// The node may still have built the tab and launched the agent. Ask the machine itself before this is
			// called a failure: an adopted session returns through the normal success path, so the task is linked
			// once, with no failure receipt, retry or reroute (and no duplicate agent on another computer, #6540).
			if sess, ok := s.adoptTaskStartSession(ctx, m, s.models().StartLauncher(ctx, picked), t.Cwd, expectID, knownIDs, t.TodoID); ok {
				s.logf("task %s: start answered late on %s; adopted session %s from the machine's own list", t.TodoID, m.ID, sess.SessionID)
				return finish(m.ID, sess, true)
			}
			// Nothing found, and the link took the answer (it closed, or the machine is not reachable now): the
			// node may not have had the start at all. Wait for the link to come back and look once more; still
			// nothing, the caller starts it once again (#7511). A link that stayed up is a busy node: no retry.
			if s.startLinkDown(ctx, m.ID, err) {
				back := s.waitMachineBack(ctx, m.ID)
				if back {
					// A start that may have reached the node is looked for until the node's own start has run out
					// of time, so a retry never opens a second agent beside one still being built (#6540).
					if sess, ok := s.adoptTaskStartSessionUntil(ctx, m, s.models().StartLauncher(ctx, picked), t.Cwd, expectID, knownIDs, startMayHaveArrived(err, sentAt), t.TodoID); ok {
						s.logf("task %s: start's link dropped; adopted session %s on %s after it reconnected", t.TodoID, sess.SessionID, m.ID)
						return finish(m.ID, sess, true)
					}
				}
				return "", "", startLinkLost{err: err, machine: m.Name, back: back}
			}
		}
		return "", "", err
	}
	// Hosts may report the prepared directory with different separators, case or
	// a trailing separator. Use the same node-aware identity as workspace claims.
	if t.usesPreparedWorkspace() {
		dirKey := s.taskDirKey(ctx, m.ID)
		if dirKey(res.Session.Cwd) != dirKey(t.Cwd) {
			return "", "", taskworkspace.Failure("result_mismatch", "start", t.WorkspaceResolved.OperationID, "", t.Cwd)
		}
	}
	if res.Session.SessionID == "" || res.Session.MachineID != "" && res.Session.MachineID != m.ID {
		return "", "", &rpc.Error{Code: "identity_conflict", Message: i18n.T(s.lang(ctx), "assistant-tasks.start_identity_conflict")}
	}
	if terminalToken != "" && res.Terminal != nil && res.Terminal.Token == terminalToken &&
		res.Terminal.SessionID == res.Session.SessionID && res.Terminal.PaneID == res.Session.PaneID && !res.Session.Starting {
		t.TerminalTarget = taskTerminalTarget{Machine: m.ID, TaskTerminal: *res.Terminal}
	}
	ran := models.RanLauncher(s.models().StartLauncher(ctx, picked), res.Instead, res.Session)
	if res.Session.StartError != "" || res.Session.Starting {
		observed := res.Session
		observed.Launcher = ran
		s.models().FollowStarts(ctx, DeviceSessions{MachineID: m.ID, Sessions: []proto.Session{observed}})
		if observed.StartError != "" {
			return "", "", models.SessionStartErr(observed)
		}
	}
	if !res.Session.Starting {
		s.models().RecordStartSuccess(ctx, m.ID, ran)
	}
	// The engine ran a launcher of the same kind, its own default model or a lower effort in place of what the task
	// asked for (#8140): the task names what runs, and its why says so.
	if note := s.models().StartInsteadNote(ctx, m, res.Instead, res.Session); note != "" {
		if res.Instead.Launcher != "" && ran != picked {
			t.Launcher, t.Tier, t.startNamed.Launcher = ran, "", true
		}
		if res.Instead.Model != "" {
			t.Model, t.startNamed.NoModel = "", true
		}
		if res.Instead.Effort != "" {
			t.Effort, t.startNamed.Effort = res.Session.Effort, true
		}
		t.noteWhy(note)
	}
	if refused { // only once it started here: a task moved elsewhere after a failed start asks again
		off := false
		t.Ultracode = &off // a retry does not ask again
		if t.callerPick != nil {
			t.callerPick.Ultracode = models.CopyBool(t.Ultracode) // nor a policy's later rule: off is the task's own now
		}
		t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.ultracode_skipped", i18n.Args{"reason": skipped}))
	}
	if res.ReadonlyReportChannelVerified != nil {
		t.verifiedReportChannel = *res.ReadonlyReportChannelVerified
	}
	t.dispatchTarget = target
	return finish(m.ID, res.Session, false)
}

// taskStartAdoptWait bounds how long after an unanswered task start the hub asks the machine for the session its
// node may still be creating: a node's tab.create can land after the hub's wait ended (a tab 23 seconds late in
// #6540's incident). taskStartAdoptPoll is the pause between lists. Vars so tests shorten them instead of sleeping
// through the production bounds.
var (
	taskStartAdoptWait         = 30 * time.Second
	taskStartAdoptPoll         = 2 * time.Second
	taskStartFinalAdoptTimeout = time.Minute
)

func (s *Service) adoptTaskStartSession(ctx context.Context, m Device, launcher, cwd, expectID string, knownIDs map[string]bool, todoID ...string) (proto.Session, bool) {
	return s.adoptTaskStartSessionUntil(ctx, m, launcher, cwd, expectID, knownIDs, time.Time{}, todoID...)
}

func (s *Service) adoptTaskStartSessionUntil(ctx context.Context, m Device, launcher, cwd, expectID string, knownIDs map[string]bool, until time.Time, todoID ...string) (proto.Session, bool) {
	return taskapp.AdoptTaskStartSessionUntil(ctx, knownIDs != nil || expectID != "", taskStartAdoptWait, taskStartAdoptPoll, taskStartFinalAdoptTimeout, until, func(actx context.Context) (proto.Session, bool) {
		return s.adoptStartedSession(actx, m, launcher, cwd, expectID, knownIDs, todoID...)
	})
}

// updatePlanTask keeps the machine, directory and why task i of started plan planID runs with now, its actual launch
// permission, and its ultracode when the start went without it. Of its launcher, model, effort, speed and tier it keeps
// the task's own (storedLaunch), not what a tier, Model configuration › Agents or a start-defaults policy filled in on
// this try: a later start reading the task back must not take those for its own choice (#12618).
func (s *Service) updatePlanTask(ctx context.Context, planID string, i int, t PlanTask) {
	launch := t.storedLaunch()
	if err := s.patchPlanTask(ctx, planID, i, func(pt *PlanTask) {
		if t.TodoID != "" && !sameStartSettlement(*pt, t) {
			return
		}
		pt.Machine, pt.Cwd, pt.Why = t.Machine, t.Cwd, t.Why
		if t.Placement != nil {
			pt.Placement = t.Placement
		}
		pt.Reroute, pt.Ultracode, pt.AgyMode = t.Reroute, launch.Ultracode, launch.AgyMode
		pt.Workspace, pt.WorkspaceResolved, pt.MachinePolicy = t.Workspace, t.WorkspaceResolved, t.MachinePolicy
		pt.WorkspaceInferred, pt.ReservedTodoID = t.WorkspaceInferred, t.ReservedTodoID
		pt.Launcher, pt.Model, pt.Effort, pt.Speed, pt.Tier = launch.Launcher, launch.Model, launch.Effort, launch.Speed, launch.Tier
		pt.LauncherDefaultModel = t.LauncherDefaultModel
		pt.Permission = launch.Permission
		pt.StartPermission = t.Permission
		pt.PermissionSource = t.PermissionSource
		pt.NativePermission = t.NativePermission
	}); err != nil {
		s.logf("plan %s: %v", planID, err)
	}
}

// startWithCodexRoute runs start, calling asksInTerminal once when Codex falls back to a terminal its approvals and
// questions wait in: a note for the task, never a conversation row. plan and bypassPermissions starts never ask
// (enforce_readonly under another mode can); worker-spawned subagents (an empty todoID) are their parent's business.
// A typed pre-launch refusal is safe to retry; never replay an uncertain start.
func (s *Service) startWithCodexRoute(todoID, agent string, params map[string]any, start func() error, asksInTerminal func()) error {
	effort, _ := params["effort"].(string)
	if agent != "codex" || effort == "" || params["codex_effort_fallback"] == proto.CodexFallbackAnnounced {
		return start()
	}
	mode, _ := params["permission_mode"].(string)
	mode = strings.TrimSpace(mode)
	if mode == proto.ModeBypass {
		params["codex_effort_fallback"] = proto.CodexFallbackAnnounced
		return start()
	}
	// Without the parameter the node picks the same route and falls back in one call.
	if todoID == "" || mode == proto.ModePlan {
		return start()
	}
	params["codex_effort_fallback"] = proto.CodexFallbackNotify
	err := start()
	if task, ok := s.todoNow(todoID); !refusedWith(err, proto.CodeCodexEffortTerminal) || !ok || task.DoneAt != nil {
		return err
	}
	params["codex_effort_fallback"] = proto.CodexFallbackAnnounced
	asksInTerminal()
	return start()
}

// saveTaskWhy sets t's reason line, on its stored card too: a settlement may never come, or see no change to save.
func (s *Service) saveTaskWhy(ctx context.Context, t *PlanTask, why string) {
	t.Why = why
	if t.planID != "" {
		patchSettlementTask(s, ctx, t.planID, t.planIndex, *t, "save the reason line", func(pt *PlanTask) { pt.Why = why })
	}
}

// taskKeep is what a start of t keeps of its previous Agent: the dispatch its plan recorded (a retry, a queued or
// restarted start read back), else the latest dispatch recorded for its to-do (a task_plan continuation, which shares
// the to-do it continues). nil for a first start, or when the previous Agent did not run on a tier.
func (s *Service) taskKeep(ctx context.Context, t *PlanTask) *models.TierKeep {
	if t.freshRerun {
		return nil
	}
	todo := cmp.Or(t.TodoID, t.ReuseTodo, t.Continues)
	var prev *models.TaskDispatch
	if t.Dispatch != nil {
		d := *t.Dispatch
		prev = &d
	} else if st, ok := s.store().(models.ModelRoutingLatest); ok && todo != "" {
		read, cancel := context.WithTimeout(ctx, estimateReadTimeout)
		row, err := st.LatestModelRouting(read, todo)
		cancel()
		if err != nil {
			s.logf("task %s: previous dispatch: %v", todo, err)
		}
		if row != nil {
			var detail models.ModelRoutingDetail
			_ = json.Unmarshal(row.Detail, &detail)
			prev = &models.TaskDispatch{Tier: row.Tier, Candidate: row.Candidate, Of: row.Of, Launcher: row.Launcher, Model: row.Model, Reason: row.Reason, Args: detail.Args}
		}
	}
	if prev == nil || strings.TrimSpace(prev.Tier) == "" || models.PresetDispatch(prev.Args) {
		return nil
	}
	keep := &models.TierKeep{Prev: *prev}
	if td, ok, err := s.todo(ctx, todo); todo != "" && err == nil && ok && td.Supervision != nil {
		keep.Rework = dc.KeepReworkRounds(td.ReopenedAt, len(td.Supervision.Reviews), func(i int) (time.Time, string, string, bool) {
			return td.Supervision.Reviews[i].At, td.Supervision.Reviews[i].Verdict, td.Supervision.Reviews[i].ReworkKind, td.Supervision.Reviews[i].UserCheck
		})
	}
	return keep
}

func (s *Service) taskDispatchSpace(ctx context.Context, supervisor string) string {
	space := ""
	if supervisor != "" && s.settings(ctx).Main != supervisor {
		space, _ = s.selfSpace(ctx, supervisor)
	}
	return space
}

// planTaskLaunchReq is the part of t's dispatch request that chooses what it starts: its draft, its space, the
// direction lead whose pin it follows and whether it skips the model defaults. resolvePlanTask starts t with it and
// fallbackTaskLauncher judges the computers t could start on with it, so the two never disagree on the launcher.
func (s *Service) planTaskLaunchReq(ctx context.Context, t *PlanTask) models.LaunchResolveReq {
	launcher, model, perm := t.Launcher, t.Model, t.Permission
	if t.defaulted {
		launcher = ""
		if t.callerPick != nil && t.callerPick.Model == "" {
			model = ""
		}
	}
	if t.CallerPermission != nil && !t.preservePermission {
		perm = *t.CallerPermission
	}
	return models.LaunchResolveReq{
		Draft:      assistantwire.LaunchDraftInput{Machine: t.Machine, Pool: t.Pool, Workdir: t.Cwd, Host: t.Host, Preset: t.Tier, Runtime: t.Runtime, Channel: t.Channel, Launcher: launcher, Model: model, Effort: t.Effort, Speed: t.Speed, Capability: t.Capability, LegacyPermissionMode: perm, ReadonlyWork: t.Readonly, Todo: t.TodoID},
		EntryPoint: "task_plan", Space: s.taskDispatchSpace(ctx, t.Supervisor), DirectionID: s.taskPinDirection(ctx, t), TaskDispatch: true,
		SkipModelDefaults: t.LauncherDefaultModel, RequireLauncher: t.Pool != "",
		ExcludeFamilies: slices.Clone(t.ExcludeFamilies), ExcludeLauncher: t.turn1SkipLauncher, ExcludeModel: t.turn1SkipModel,
	}
}

func (s *Service) resolvePlanTask(ctx context.Context, t *PlanTask, draftFn func(assistantwire.LaunchDraftInput) kitoutcome.Of[launch.LaunchDraft, launch.Fail], keep *models.TierKeep, target ...*Device) (assistantwire.ResolvedLaunchWire, *models.TierPick, models.StartAgent, map[string]any, error) {
	if draftFn == nil {
		draftFn = launchadapt.DraftFromTaskPlan
	}
	var tgt *Device
	if len(target) > 0 {
		tgt = target[0]
	}
	var agent models.StartAgent
	req := s.planTaskLaunchReq(ctx, t)
	if t.ExecutionDecisionID != "" {
		req.Draft.Runtime, req.Draft.Channel = "", ""
	}
	if placementrank.IsFixed(t.MachinePolicy) {
		req = req.WithPlacementHealth()
	}
	req.DraftFn, req.Keep, req.DescribePreset, req.Target, req.OutAgent = draftFn, keep, true, tgt, &agent
	req.FailClosedReadonly, req.Caller = true, assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"}
	if spawn, ok := ctx.Value(taskSpawnLaunchKey{}).(assistantwire.LaunchCallerInput); ok {
		req.DraftFn, req.Caller, req.IgnorePresetPermission = launchadapt.DraftFromTaskSpawn, spawn, true
	}
	resolved, pick, err := s.models().ResolveTaskPlacement(ctx, req)
	if failed := models.HealthBlockedLauncher(err); failed != "" && t.canReroute() {
		candidate := *t
		candidate.Launcher = failed
		if s.previewHealthPlacement(ctx, &candidate) {
			req.Target = nil
			req.Draft.Machine, req.Draft.Workdir = candidate.Machine, candidate.Cwd
			resolved, pick, err = s.models().ResolveTaskPlacement(ctx, req)
			if err == nil {
				t.Machine, t.Cwd, t.Why, t.Reroute, t.Placement, t.WorkspaceResolved = candidate.Machine, candidate.Cwd, candidate.Why, candidate.Reroute, candidate.Placement, candidate.WorkspaceResolved
			}
		}
	}
	if err != nil {
		return assistantwire.ResolvedLaunchWire{}, pick, models.StartAgent{}, nil, err
	}
	if t.ExecutionDecisionID != "" && permconfirm.CheckSelection(t.Runtime, t.Channel, resolved) != nil {
		return assistantwire.ResolvedLaunchWire{}, pick, models.StartAgent{}, nil, permconfirm.ErrExecutionPermissionChanged
	}
	if t.Resolved != nil && !t.Resolved.SameExplicitChoicesForModel(resolved, t.Model) {
		return assistantwire.ResolvedLaunchWire{}, pick, models.StartAgent{}, nil, errors.New("resolved launch drifted from explicit preflight choices")
	}
	cp, params := resolved.WithReadonlyMode(t.startReadonlyMode(s.settings(ctx).Permissions.Readonly())), map[string]any{}
	t.Resolved = &cp
	s.models().ApplyResolvedToParams(ctx, cp, params, agent)
	return cp, pick, agent, params, nil
}
