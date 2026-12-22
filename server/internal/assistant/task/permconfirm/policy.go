package permconfirm

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Revision hashes a canonical snapshot into a deterministic hex revision token.
func Revision(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// FillTarget populates target identity fields on p from the resolved machine, launch, and runtime fit.
func FillTarget(p *assistantwire.TaskPermissionPreview, machineID, machineEngine string, r assistantwire.ResolvedLaunchWire, fit models.StartAgent) {
	p.Machine, p.RoleHandle = machineID, r.Preset
	p.RoleLabel = cmp.Or(r.PresetDisplayName, r.Preset)
	p.Launcher, p.Host = cmp.Or(r.LegacyLauncher, r.Runtime), cmp.Or(r.Host, machineEngine)
	p.Agent, p.Model = fit.Agent, r.EffectiveModel()
}

// SameTarget reports whether two previews name the exact same effective mode and execution target.
func SameTarget(a, b assistantwire.TaskPermissionPreview) bool {
	return a.Effective == b.Effective && a.Machine == b.Machine && a.RoleHandle == b.RoleHandle &&
		a.Launcher == b.Launcher && a.Agent == b.Agent && a.Host == b.Host &&
		a.Model == b.Model && a.Workspace == b.Workspace
}

// MarkAgentManaged marks p as an engine-managed launch with no explicit permission override.
func MarkAgentManaged(p *assistantwire.TaskPermissionPreview) {
	p.Source, p.Requested, p.Effective, p.Reason = "native", "", "", ""
}

// IsNativeConfirmation reports whether fresh represents an unpinned native-default launch.
func IsNativeConfirmation(fresh assistantwire.TaskPermissionPreview) bool {
	return fresh.Source == "native" && fresh.Reason == "" && fresh.Requested == "" && fresh.Effective == ""
}

// PermissionWorkspace pins the resolved destination workspace path for confirmation.
// When a non-"none" workspace is requested without a resolved path on the target machine,
// it returns empty so callers treat the destination as unverified.
func PermissionWorkspace(resolvedPath, resolvedMachine, taskMachine, cwd string, hasNonNoneWorkspace bool) string {
	if resolvedPath != "" && resolvedMachine == taskMachine && proto.NodeAbs(resolvedPath) {
		return resolvedPath
	}
	if hasNonNoneWorkspace {
		return ""
	}
	return cwd
}

// SupportsConfirmedMode reports whether the host/launcher/agent combination supports
// passing and enforcing mode explicitly, judged by what the node's start passes for it. Terminal Claude takes an
// explicit permission flag; agy its own flag in a pane for accept-edits and Allow all (node/workagent.go agyModeFlags;
// none for default, which its local settings decide), and its companion applies the mode (runtime.js), but not auto,
// which either can turn into Allow all; terminal Cursor --force for Allow all (cursorModeFlags; its other modes are
// its own settings); the Orca bridge the modes its launcher lists. Allow all is also what an Auto Accept launcher
// always runs, and the widest mode, so a runtime engine passed it (Paseo's providers) cannot run wider.
// Generic runtimes can degrade auto to bypass, and terminal Codex uses local config for modes other than plan and
// bypass.
//
// The launcher's listed modes count through fit.SupportsPermissionMode: a runtime's list narrows its agent, but
// Claude Code's modes are fixed (proto.Launcher.PermissionModes, dispatchcap's profile), and its start ignores a list
// (ApplyResolvedToParams), so a list on a herdr-hosted Claude Code launcher must not refuse Full access here. An
// external wrapper and a runtime engine's provider are the exceptions: they are offered only the modes their own list
// proves they take.
func SupportsConfirmedMode(machineEngine string, launch assistantwire.ResolvedLaunchWire, fit models.StartAgent, mode string) bool {
	if mode == "" || fit.Snapshot == "" || fit.Snapshot != fit.Agent || !fit.SupportsPermissionMode(mode) {
		return false
	}
	host := cmp.Or(launch.Host, machineEngine)
	isExternal := externalLauncher(launch, fit)
	listed := fit.PermissionModes.Has(mode)
	// A wrapper (#38042), or a runtime engine's provider, takes only what its own list proves.
	if (isExternal || proto.RuntimeEngine(host)) && fit.PermissionModes != 0 && !listed {
		return false
	}
	terminalHost := host == "" || host == proto.EngineHerdrBoth || proto.IsEngineHost(host) && !proto.RuntimeEngine(host)
	terminal := (models.IsTerminalLauncherSource(fit.Source, fit.Agent) || isExternal) && terminalHost
	agyHost := fit.Agent == "agy" && (host == proto.HostAgy || host == "companion")
	// The Orca bridge passes the mode its launcher lists, and Claude Code's four, which it lists none of by protocol
	// (orcahost bridge_start.go, bridge_controls.go orcaPermissionModes).
	orca := fit.Source == proto.EngineOrca && (listed || fit.Agent == "claude" && fit.PermissionModes == 0)
	if mode == proto.ModeBypass {
		return fit.AutoAccept || orca || terminal && slices.Contains([]string{"claude", "codex", "agy", "cursor"}, fit.Agent) || agyHost ||
			proto.RuntimeEngine(host) && models.StartTakesModes(fit.Agent)
	}
	// agy's companion applies the mode; a pane passes a flag only for accept-edits (AgyModeFlags passes none for default).
	// Its auto can turn into Allow all (#35900).
	agy := fit.Agent == "agy" && mode != "auto" && (agyHost || terminal && mode == "acceptEdits")
	return !fit.AutoAccept && (agy || orca || terminal && fit.Agent == "claude")
}

// externalLauncher reports whether the launch runs a local external wrapper (#38042).
func externalLauncher(launch assistantwire.ResolvedLaunchWire, fit models.StartAgent) bool {
	return proto.IsExternalLauncher(launch.LegacyLauncher) || fit.Source == proto.ExternalLauncherSource
}

// acceptedModes are the modes Persona can confirm a start of the resolved target in, for task_plan's refusal to name:
// plan when a proven launcher's runtime holds a read-only start (a wrapper's list names it; task_plan refuses one for
// the others), then each mode SupportsConfirmedMode confirms. An unproven launcher accepts none: its row is only ever
// unverified.
func acceptedModes(machineEngine string, r assistantwire.ResolvedLaunchWire, fit models.StartAgent) []string {
	var out []string
	wrapperLacksPlan := externalLauncher(r, fit) && fit.PermissionModes != 0 && !fit.PermissionModes.Has(proto.ModePlan)
	orca := fit.Source == proto.EngineOrca // the Orca bridge refuses a read-only start
	if fit.Agent != "" && fit.Snapshot == fit.Agent && fit.SupportsPermissionMode(proto.ModePlan) && dispatchcap.PlanRuntimeSupported(fit.Agent) && !wrapperLacksPlan && !orca {
		out = append(out, proto.ModePlan)
	}
	for _, mode := range []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass} {
		if SupportsConfirmedMode(machineEngine, r, fit, mode) {
			out = append(out, mode)
		}
	}
	return out
}

// settledByHub reports whether a task's mode is only the hub's own default (Settings, Claude Code's settings on the
// computer, a launcher's Allow all): nothing names one, neither the caller, a confirmation or decision it carries, the
// owner's choice on the card, nor a role, space or model configuration.
func settledByHub(capability string, callerPerm *string, r assistantwire.ResolvedLaunchWire, execDecisionID, requested string, readonly bool) bool {
	return strings.TrimSpace(capability) == "" && !dispatchcap.ExplicitCallerPermission(callerPerm) && r.ConfiguredLegacyMode() == "" &&
		execDecisionID == "" && requested == "" && !readonly
}

// TaskModeSource labels the configuration layer responsible for the resolved mode.
func TaskModeSource(resolved assistantwire.ResolvedLaunchWire, fit models.StartAgent, mode, defaultPerm string) string {
	switch resolved.Sources.Capability {
	case "preset":
		return "role"
	case "space_default":
		return "space"
	case "model_config":
		return "agent"
	case "explicit":
		return "explicit"
	}
	if !fit.AllowAll() && mode != "" && defaultPerm == mode {
		return "global"
	}
	return "launcher"
}

// AgentManagedPermission reports whether a task carries no explicit or inherited permission
// intent and may stay on the Agent's native default path.
func AgentManagedPermission(ctx context.Context, modelSvc *models.Component, defaultPerm string, collabRolesOn, readonly bool, execDecisionID, capability, permission string, hasConfirmation bool, resolvedConfiguredMode, tier string) bool {
	if readonly || execDecisionID != "" || capability != "" || permission != "" ||
		hasConfirmation || defaultPerm != "" || resolvedConfiguredMode != "" {
		return false
	}
	if tier != "" || collabRolesOn {
		_, role, found, err := modelSvc.RolePolicy(ctx, tier)
		if err != nil || !found || role.Readonly || role.PermissionMode != "" {
			return false
		}
		for _, c := range role.Candidates {
			if c.PermissionMode != "" {
				return false
			}
		}
	}
	b, err := modelSvc.ResolveModel(ctx, "agent.new")
	return err == nil && b.PermissionMode == ""
}

// BuildExecutionOffer derives the owner decision card execution permission offer from preview.
func BuildExecutionOffer(preview assistantwire.TaskPermissionPreview, sessionID string, linkedAt time.Time, scope string) *assistantwire.TodoExecutionPermission {
	offer := &assistantwire.TodoExecutionPermission{
		Mode: cmp.Or(preview.Effective, preview.Requested, proto.ModeDefault), Source: preview.Source,
		RoleLabel: preview.RoleLabel, RoleHandle: preview.RoleHandle, Machine: preview.Machine, Launcher: preview.Launcher,
		Agent: preview.Agent, Host: preview.Host, Workspace: preview.Workspace, Reason: preview.Reason,
		AllowedModes: preview.AllowedModes,
	}
	switch {
	case preview.Source == "native":
		// A new writable grant always needs a verifiable explicit mode.
		offer.Reason, offer.AllowedModes = "unverified", []string{}
	case offer.Mode == proto.ModePlan || offer.Reason == "readonly":
		offer.Reason, offer.AllowedModes = "readonly", []string{}
	case offer.Reason == "unsupported" && slices.Contains(offer.AllowedModes, proto.ModeDefault):
		// A narrower alternative requires its own explicit selection.
		offer.AllowedModes = []string{proto.ModeDefault}
	case offer.Reason != "":
		offer.AllowedModes = []string{}
	}
	offer.Revision = Revision([]any{preview.Revision, sessionID, linkedAt, scope})
	return offer
}

// RefreshAskOptionOffers re-evaluates pending decision option permission offers against live settings.
func RefreshAskOptionOffers(options []assistantwire.TodoDecisionOption, fetchOffer func() *assistantwire.TodoExecutionPermission) []assistantwire.TodoDecisionOption {
	if !slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool { return o.ExecutionPermission != nil }) {
		return options
	}
	offer := fetchOffer()
	cloned := slices.Clone(options)
	for i, o := range cloned {
		if o.ExecutionPermission != nil {
			if offer == nil || offer.Workspace != o.ExecutionPermission.Workspace {
				cloned[i].ExecutionPermission = &assistantwire.TodoExecutionPermission{Mode: proto.ModeDefault, Source: "device", Reason: "unverified", AllowedModes: []string{}}
			} else {
				cloned[i].ExecutionPermission = offer
			}
		}
	}
	return cloned
}

// CheckExecutionMode validates the owner-selected execution mode and offer revision against current settings.
func CheckExecutionMode(ctx context.Context, ownerCard, byDefault bool, check, outsideID string, hasOption bool, grantsExecute bool, offer *assistantwire.TodoExecutionPermission, currentOffer func() *assistantwire.TodoExecutionPermission) (context.Context, error) {
	mode := ExecutionMode(ctx)
	if mode == "" {
		if hasOption && offer != nil && ownerCard {
			return ctx, ErrExecutionPermissionChanged
		}
		return ctx, nil
	}
	if !hasOption || !ownerCard || byDefault || check != "" || outsideID != "" {
		return ctx, ErrExecutionPermissionChanged
	}
	if !grantsExecute || offer == nil {
		return ctx, ErrExecutionPermissionChanged
	}
	revision := ExecutionRevision(ctx)
	current := currentOffer()
	if current == nil || revision == "" || revision != current.Revision || offer.Workspace != current.Workspace ||
		!slices.Contains(current.AllowedModes, mode) {
		return ctx, ErrExecutionPermissionChanged
	}
	return WithVerifiedOffer(ctx, current), nil
}

// ValidateExecutionGrant ensures a continuation task still matches the exact assignment approved on the card.
func ValidateExecutionGrant(grant db.TodoDecisionRow, launcher, host, tier, cwd, runDir string, sameMachine bool, hasMachine bool, permission, capability string, wsNonNone, wsExisting bool, wsExistingPath string) error {
	if grant.ExecutionWorkspace == "" || !proto.NodeAbs(grant.ExecutionWorkspace) ||
		grant.ExecutionLauncher == "" || grant.ExecutionAgent == "" ||
		launcher != "" && launcher != grant.ExecutionLauncher ||
		host != "" && host != grant.ExecutionHost ||
		tier != "" && tier != grant.ExecutionRole ||
		cwd != grant.ExecutionWorkspace || runDir != grant.ExecutionWorkspace ||
		hasMachine && !sameMachine ||
		permission != "" && permission != grant.ExecutionMode ||
		capability != "" && capability != dispatchcap.ModeRequiredCeiling(grant.ExecutionMode) {
		return ErrExecutionPermissionChanged
	}
	if wsNonNone && (!wsExisting || wsExistingPath != grant.ExecutionWorkspace) {
		return ErrExecutionPermissionChanged
	}
	return nil
}

// ValidateExecutionStart verifies a continuation launch against its recorded owner decision grant.
func ValidateExecutionStart(readonly bool, permission, machineID, machineEngine, taskMachine, execDecisionID string, launch assistantwire.ResolvedLaunchWire, fit models.StartAgent, grant db.TodoDecisionRow, grantOK bool) error {
	if !SupportsConfirmedMode(machineEngine, launch, fit, permission) || readonly ||
		machineID != taskMachine || launch.Capability == "readonly" || launch.LegacyMode != permission {
		return ErrExecutionPermissionChanged
	}
	if !grantOK || grant.ID != execDecisionID || grant.ExecutionMode != permission || grant.ExecutionRole != launch.Preset ||
		grant.ExecutionLauncher != cmp.Or(launch.LegacyLauncher, launch.Runtime) || grant.ExecutionAgent != fit.Agent ||
		grant.ExecutionHost != cmp.Or(launch.Host, machineEngine) {
		return ErrExecutionPermissionChanged
	}
	return nil
}

// ValidateReplacementOwner checks a saved approval, not the authority to
// start new work. A space lead may supervise a plan created by another
// conversation. A transfer must not move the old conversation's grant.
func ValidateReplacementOwner(planner, origin, assigned, supervisor string, defaultLead func() string) error {
	if planner != origin {
		return ErrExecutionPermissionChanged
	}
	if supervisor == "" || supervisor == planner || supervisor == assigned {
		return nil
	}
	if assigned == "" && supervisor == defaultLead() {
		return nil
	}
	return ErrExecutionPermissionChanged
}

// CheckStartPreconditions rejects deferred starts or drifted confirmed permissions before dispatch.
func CheckStartPreconditions(deferred bool, p *assistantwire.TaskPermissionPreview, permission string, callerPermission *string) error {
	if deferred {
		return ErrExecutionPermissionChanged
	}
	if p != nil {
		if p.Reason != "" && !ownerConfirmed(*p) || p.Revision == "" || p.Effective == "" || permission != p.Effective ||
			callerPermission == nil || *callerPermission != p.Effective {
			return ErrExecutionPermissionChanged
		}
	}
	return nil
}

// ValidateTaskPermissionStart verifies that a confirmed plan task still matches its resolved start target.
func ValidateTaskPermissionStart(p *assistantwire.TaskPermissionPreview, readonly bool, permission, capability, machineID, machineEngine, workspace, backendHost string, r assistantwire.ResolvedLaunchWire, fit models.StartAgent) error {
	if p == nil {
		return nil
	}
	actual := assistantwire.TaskPermissionPreview{}
	FillTarget(&actual, machineID, machineEngine, r, fit)
	actual.Effective, actual.Workspace = permission, workspace
	if p.Revision == "" || p.Reason != "" && !ownerConfirmed(*p) || p.Effective == "" || !SameTarget(*p, actual) || !slices.Contains(p.AllowedModes, permission) ||
		backendHost != "" && backendHost != p.Host {
		return ErrExecutionPermissionChanged
	}
	if p.Effective == proto.ModePlan {
		if r.Capability != dispatchcap.PlanLaunchCapability(readonly, permission, capability) ||
			!fit.SupportsPermissionMode(proto.ModePlan) || !models.StartTakesModes(fit.Agent) || fit.Snapshot == "" {
			return ErrExecutionPermissionChanged
		}
		return nil
	}
	if readonly || r.Capability == "readonly" || r.LegacyMode != permission ||
		!SupportsConfirmedMode(machineEngine, r, fit, permission) && !(ownerConfirmed(*p) && fit.SupportsPermissionMode(permission)) ||
		ownerConfirmed(*p) && overWorkspaceCeiling(permission, capability, r) {
		return ErrExecutionPermissionChanged
	}
	return nil
}

// overWorkspaceCeiling says mode needs more than a workspace ceiling the task or its resolved launch has: the owner's
// confirmation of an unverified row never lifts the ceiling, as a verified row leaves such a mode out of its choices.
func overWorkspaceCeiling(mode, capability string, r assistantwire.ResolvedLaunchWire) bool {
	return (capability == "workspace" || r.Capability == "workspace") && dispatchcap.ModeRequiredCeiling(mode) == "full"
}

// MatchesWorkerMode checks a node observation against a confirmed launch.
// Only a live observation can follow ExitPlanMode. Never treat that transition
// as permission to skip the initial plan or exceed its approved ceiling.
func MatchesWorkerMode(permission, capability, actual string, live bool) bool {
	if actual == "" || actual == permission {
		return true
	}
	return live && permission == proto.ModePlan && proto.PlanAfterMode(actual) != "" &&
		dispatchcap.Covers(dispatchcap.PlanLaunchCapability(false, permission, capability), dispatchcap.ModeRequiredCeiling(actual))
}

// CheckLaunchParams verifies that final launch parameters preserve the confirmed cwd and permission mode.
func CheckLaunchParams(execDecisionID string, p *assistantwire.TaskPermissionPreview, sourceCwd, taskPerm string, params map[string]any) error {
	if execDecisionID != "" && (params["cwd"] != sourceCwd || params["permission_mode"] != taskPerm) {
		return ErrExecutionPermissionChanged
	}
	if p != nil && (params["cwd"] != p.Workspace || params["permission_mode"] != p.Effective) {
		return ErrExecutionPermissionChanged
	}
	return nil
}

// EvaluateResolvedPermission finishes previewTaskPermission once machine, launch, and runtime fit are resolved. A
// support judgement (task_plan's refusal) lists, for an unsupported row, every mode the target accepts
// (acceptedModes) rather than those the card offers within the task's capability.
func EvaluateResolvedPermission(
	p *assistantwire.TaskPermissionPreview,
	machineID, machineEngine string,
	r assistantwire.ResolvedLaunchWire,
	fit models.StartAgent,
	readonly, taskReadonly, support bool,
	taskPerm, taskCap, execDecisionID, permSource, requested, defaultPerm string,
	callerPerm *string,
	taskPermissionFn func() string,
	agentManagedFn func() bool,
) {
	if support {
		defer func() {
			if p.Reason == "unsupported" {
				p.AllowedModes = acceptedModes(machineEngine, r, fit)
			}
		}()
	}
	readonlyIntent := readonly || taskReadonly || r.Capability == "readonly" || r.LegacyMode == proto.ModePlan || dispatchcap.IsPlanCapability(taskCap)
	if fit.Agent == "" || fit.Snapshot == "" {
		// Nothing proves what agent the launcher runs, so no mode can be verified. The row stays unverified and names
		// the mode the task explicitly asks for (its own, its workspace's or its role's), the one the owner may confirm
		// (OwnerConfirmable), not a default guessed from the unproven agent; a read-only task's stays as it was.
		if agentManagedFn() {
			MarkAgentManaged(p)
			return
		}
		if *p = Unverified(*p, CauseAgentUnknown); !readonlyIntent {
			p.Requested = cmp.Or(taskPerm, dispatchcap.TaskWorkspaceMode(taskCap, r, callerPerm, false), r.ConfiguredLegacyMode())
		}
		// A mode no start would take reads unsupported, as on the verified path below, so the owner is never offered a
		// confirmation that cannot launch: one above a workspace task's ceiling, one the launcher's agent does not take,
		// or any on a continuation bound to an execution grant (its start needs a proven agent, ValidateExecutionStart).
		if p.Requested != "" && !readonlyIntent && (overWorkspaceCeiling(p.Requested, taskCap, r) ||
			fit.Agent != "" && !fit.SupportsPermissionMode(p.Requested) || execDecisionID != "") {
			p.Reason, p.UnverifiedCause = "unsupported", ""
		}
		return
	}
	if !models.StartTakesModes(fit.Agent) && !dispatchcap.IsPlanCapability(taskCap) {
		// It starts in no mode whatever the task says (task_plan saves none): its own settings decide, and a read-only
		// task is held to reading by its first message.
		MarkAgentManaged(p)
		return
	}
	if readonlyIntent {
		p.Effective, p.Source = proto.ModePlan, "explicit"
		if requested != "" && requested != proto.ModePlan {
			p.Reason = "readonly"
			return
		}
		p.Requested = proto.ModePlan
		if !fit.SupportsPermissionMode(proto.ModePlan) || !models.StartTakesModes(fit.Agent) {
			p.Reason = "unsupported"
			return
		}
		p.AllowedModes, p.Reason = []string{proto.ModePlan}, ""
		return
	}
	mode := cmp.Or(taskPerm, dispatchcap.TaskWorkspaceMode(taskCap, r, callerPerm, false), r.ConfiguredLegacyMode())
	if mode == "" {
		mode = dispatchcap.TaskDefault(fit, false, "", "", nil)
		if mode == "" {
			mode = taskPermissionFn()
		}
	}
	p.Requested, p.Source = mode, TaskModeSource(r, fit, mode, defaultPerm)
	if execDecisionID != "" {
		p.Source = permSource
	} else if requested != "" {
		p.Source = "once"
	}
	for _, candidate := range []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass} {
		if execDecisionID != "" && candidate != mode ||
			strings.EqualFold(strings.TrimSpace(taskCap), "workspace") && dispatchcap.ModeRequiredCeiling(candidate) == "full" {
			continue
		}
		if SupportsConfirmedMode(machineEngine, r, fit, candidate) {
			p.AllowedModes = append(p.AllowedModes, candidate)
		}
	}
	if !slices.Contains(p.AllowedModes, mode) {
		// A mode only the hub settled, which this launcher takes but Persona cannot confirm (Codex's own config, a
		// runtime's), goes to the start as it would without the card: the Agent's own settings decide.
		if agentManagedFn() || fit.SupportsPermissionMode(mode) && !SupportsConfirmedMode(machineEngine, r, fit, mode) &&
			settledByHub(taskCap, callerPerm, r, execDecisionID, requested, readonly || taskReadonly) {
			MarkAgentManaged(p)
			return
		}
		p.Reason = "unsupported"
		return
	}
	p.Effective, p.Reason = mode, ""
}

// RefuseUnstartable is task_plan's refusal, when the plan is submitted, of a task whose resolved target can never be
// confirmed in the mode it would run: its preview's reason is unsupported, which the owner's Start card could only
// show as a pending item that nobody can start or clear. accepted (acceptedModes) is what the target does take, named
// with the capability that asks for each so the calling model can correct the task; nothing is downgraded for it.
// capability is the one the task named, placed that the card chose its computer, outcome what became of the plan
// (OutcomeNotSaved and the others). An unverified target is not refused: the owner may still confirm it on the card.
func RefuseUnstartable(p assistantwire.TaskPermissionPreview, accepted []string, capability string, placed bool, outcome string) error {
	if p.Reason != "unsupported" {
		return nil
	}
	asked := p.Requested
	if c := strings.ToLower(strings.TrimSpace(capability)); c != "" {
		asked += " (capability=" + c + ")"
	} else if p.Source != "" {
		asked += " (permission source: " + p.Source + ")"
	}
	runs := cmp.Or(models.KindName(p.Agent), "an Agent Persona cannot verify")
	where := fmt.Sprintf("%s on %s runs %s", p.Launcher, p.Machine, runs)
	if placed {
		where = fmt.Sprintf("no computer this task may go to can start it: %s on %s (the one it would go to) runs %s", p.Launcher, p.Machine, runs)
	}
	takes := "Persona can confirm no start there, so choose another machine or launcher"
	if len(accepted) > 0 {
		takes = "Persona confirms a start there only with " + acceptedCapabilities(accepted) + ": ask for one of those, or choose another machine or launcher"
	}
	return unstartable{fmt.Errorf("%s, which Persona cannot start in %s, %s; %s", where, asked, outcome, takes)}
}

// What became of a plan task_plan refused (RefuseUnstartable's outcome).
const (
	OutcomeNotSaved    = "so the plan was not saved and no Start card was made"
	OutcomeStartFailed = "so its start failed and no Start card was made"
	OutcomeCardKept    = "so this revision was not saved and the plan's earlier Start card stays as it was"
)

// FallbackOutcome is what became of an automatic plan whose fallback to a Start card was refused: a revision of a
// card it reuses leaves that card as it was.
func FallbackOutcome(reused bool) string {
	if reused {
		return OutcomeCardKept
	}
	return OutcomeStartFailed
}

// unstartable is RefuseUnstartable's error, whose text a failed automatic start keeps (IsUnstartable).
type unstartable struct{ error }

func (u unstartable) Unwrap() error { return u.error }

// IsUnstartable reports whether err is task_plan's refusal of a task nobody can start (RefuseUnstartable).
func IsUnstartable(err error) bool {
	var u unstartable
	return errors.As(err, &u)
}

// RefuseUnstartablePlan refuses a plan the owner's Start card is what would start when the card's support review of it
// (rev, an unsupported row's allowed modes being all its target accepts) shows a task nobody can start
// (RefuseUnstartable); task(i) is the capability task i named and whether the card chose its computer, outcome what
// became of the plan. A review that failed refuses nothing: the card says what it could not check.
func RefuseUnstartablePlan(rev assistantwire.PlanPermissionReview, err error, outcome string, task func(int) (string, bool)) error {
	if err != nil {
		return nil
	}
	for i, p := range rev.Permissions {
		capability, placed := task(i)
		if err := RefuseUnstartable(p, p.AllowedModes, capability, placed, outcome); err != nil {
			return unstartable{fmt.Errorf("task %d: %w", i+1, err)}
		}
	}
	return nil
}

// NoComputerStarts is, for a task placement could put on no computer, the computer that names why when none of those
// placement's rules considered (considered: reachable computers its constraints, dedicated isolation and workspace
// allow) can start it (reason(id), its support judgement there, is unsupported on each): the card's row then says the
// mode is unsupported there, which task_plan refuses. "" when one might start it, or placement considered none (an
// offline computer is never considered): the row stays unverified, and the card waits for one.
func NoComputerStarts(considered []string, reason func(id string) string) string {
	for _, id := range considered {
		if reason(id) != "unsupported" {
			return ""
		}
	}
	if len(considered) == 0 {
		return ""
	}
	return considered[0]
}

// acceptedCapabilities names each mode with the capability that asks for it, in the order given:
// "capability=readonly (plan), capability=workspace (default, acceptEdits), capability=full (bypassPermissions)".
// plan also stands for capability=plan, which starts in it on a runtime with a plan phase.
func acceptedCapabilities(modes []string) string {
	var order []string
	byCap := map[string][]string{}
	for _, mode := range modes {
		c := dispatchcap.ModeRequiredCeiling(mode)
		if mode == proto.ModePlan {
			c = "readonly"
		}
		if _, seen := byCap[c]; !seen {
			order = append(order, c)
		}
		byCap[c] = append(byCap[c], mode)
	}
	parts := make([]string, len(order))
	for i, c := range order {
		parts[i] = "capability=" + c + " (" + strings.Join(byCap[c], ", ") + ")"
	}
	return strings.Join(parts, ", ")
}

// UnverifiedPreview builds an unverified preview for a task whose target cannot be verified ahead of start.
func UnverifiedPreview(title, prompt, machine, cwd string, workspace any, launcher, runDir, requested string, rolePipeline any) assistantwire.TaskPermissionPreview {
	return assistantwire.TaskPermissionPreview{
		Requested: requested, Reason: "unverified", UnverifiedCause: CauseTargetUnresolved, Machine: machine,
		Launcher: launcher, Workspace: runDir, AllowedModes: []string{},
		Revision: Revision([]any{title, prompt, machine, cwd, workspace, launcher, requested, rolePipeline}),
	}
}

// BlockDependents propagates deferred status across after/part_of links and returns (readyCount, blockedCount).
func BlockDependents(previews []assistantwire.TaskPermissionPreview, afters [][]string, partOfs, reservedIDs, reuseIDs []string) (readyCount, blockedCount int) {
	dependents := make(map[string][]int)
	var blocked []int
	for i, preview := range previews {
		if preview.Revision == "" && preview.Reason == "" {
			continue
		}
		readyCount++
		if preview.Reason != "" {
			blocked = append(blocked, i)
		} else {
			for _, id := range afters[i] {
				if trimmed := strings.TrimSpace(id); trimmed != "" {
					dependents[trimmed] = append(dependents[trimmed], i)
				}
			}
			if parent := strings.TrimSpace(partOfs[i]); parent != "" {
				dependents[parent] = append(dependents[parent], i)
			}
		}
	}
	for len(blocked) > 0 {
		idx := blocked[0]
		blocked = blocked[1:]
		blockedCount++
		readyCount--
		// An unverified or owner-confirmable upstream row is not a hard-blocked invalid target;
		// keep ready downstream tasks unblocked so confirming the upstream row starts the batch cleanly.
		if previews[idx].Reason == "unverified" || previews[idx].OwnerConfirmable || OwnerConfirmable(previews[idx]) {
			continue
		}
		for _, id := range []string{reservedIDs[idx], reuseIDs[idx]} {
			if id == "" {
				continue
			}
			for _, dep := range dependents[id] {
				if previews[dep].Reason != "" {
					continue
				}
				previews[dep].Reason = "blocked_dependency"
				blocked = append(blocked, dep)
			}
		}
	}
	return readyCount, blockedCount
}

// RewriteSkippedIntraPlanDeps rebinds or drops intra-plan After and PartOf references pointing
// to skipped tasks' reserved IDs so downstream tasks never wait on uncreated tasks.
func RewriteSkippedIntraPlanDeps(
	n int,
	skipped func(int) bool,
	reservedID func(int) string,
	coveredTodoID func(int) string,
	partOf func(int) string,
	setPartOf func(int, string),
	after func(int) []string,
	setAfter func(int, []string),
) {
	if n == 0 {
		return
	}
	replacements := map[string]string{}
	for i := range n {
		if !skipped(i) {
			continue
		}
		res := strings.TrimSpace(reservedID(i))
		if res == "" {
			continue
		}
		replacements[res] = coveredTodoID(i)
	}
	if len(replacements) == 0 {
		return
	}
	for i := range n {
		if skipped(i) {
			continue
		}
		if po := strings.TrimSpace(partOf(i)); po != "" {
			if rep, ok := replacements[po]; ok {
				setPartOf(i, rep)
			}
		}
		deps := after(i)
		if len(deps) == 0 {
			continue
		}
		next := make([]string, 0, len(deps))
		seen := make(map[string]bool, len(deps))
		for _, id := range deps {
			trimmed := strings.TrimSpace(id)
			if trimmed == "" {
				continue
			}
			if rep, ok := replacements[trimmed]; ok {
				if rep == "" || seen[rep] {
					continue
				}
				seen[rep] = true
				next = append(next, rep)
				continue
			}
			if seen[trimmed] {
				continue
			}
			seen[trimmed] = true
			next = append(next, trimmed)
		}
		setAfter(i, next)
	}
}

type planPermissionConflict struct {
	review assistantwire.PlanPermissionReview
}

func (e *planPermissionConflict) Error() string {
	return i18n.ErrEnglish("assistant-tasks.review_permissions").Error()
}

func samePreviewSlice(a, b []assistantwire.TaskPermissionPreview) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		pa, pb := a[i], b[i]
		if ownerConfirms(pa, pb) {
			pa.Source = pb.Source // the owner's confirmation marks the row it confirms, nothing else differs
		}
		// owner_confirmable and unverified_cause are the server's own notes on the row, derived from the rest of it: a
		// client from before a note drops it when it sends the preview back, and ownerConfirms reads the fresh row only.
		pa.OwnerConfirmable, pb.OwnerConfirmable, pa.UnverifiedCause, pb.UnverifiedCause = false, false, "", ""
		if len(pa.AllowedModes) == 0 && len(pb.AllowedModes) == 0 {
			pa.AllowedModes, pb.AllowedModes = nil, nil
		}
		if !reflect.DeepEqual(pa, pb) {
			return false
		}
	}
	return true
}

// CheckConfirmedReview refuses a plan start whose submitted preview drifted from the fresh review
// or still has blocked rows when startReadyOnly is false or nothing is ready.
func CheckConfirmedReview(submitted, fresh []assistantwire.TaskPermissionPreview, readyCount, blockedCount int, startReadyOnly bool) error {
	ready, blocked := readyCount, blockedCount
	for i := range min(len(submitted), len(fresh)) {
		if ownerConfirms(submitted[i], fresh[i]) {
			ready, blocked = ready+1, blocked-1
		}
	}
	if !samePreviewSlice(submitted, fresh) || blocked > 0 && (!startReadyOnly || ready == 0) {
		return &planPermissionConflict{review: assistantwire.PlanPermissionReview{
			Permissions: fresh, ReadyCount: readyCount, BlockedCount: blockedCount,
		}}
	}
	return nil
}

// ConflictReview extracts the fresh PlanPermissionReview when err is a permission preview conflict.
func ConflictReview(err error) (*assistantwire.PlanPermissionReview, bool) {
	var conflict *planPermissionConflict
	if errors.As(err, &conflict) {
		review := conflict.review
		return &review, true
	}
	return nil, false
}

// FindContinuationDecision matches an execute-granting decision card recorded after linkedAt and before scopeAt.
func FindContinuationDecision(decisions []db.TodoDecisionRow, todoID, decisionID, machineID, sessionID, askDecisionPrefix string, linkedAt, scopeAt time.Time) (db.TodoDecisionRow, bool) {
	if decisionID == "" || linkedAt.IsZero() {
		return db.TodoDecisionRow{}, false
	}
	for _, decision := range decisions {
		if decision.ID != decisionID || decision.TodoID != todoID || !decision.GrantsExecute || decision.Source != db.DecisionCard ||
			decision.SourceMachine != machineID || decision.SourceSession != sessionID ||
			!decision.CreatedAt.After(linkedAt) || decision.CreatedAt.After(scopeAt) {
			continue
		}
		if stamp, ok := strings.CutPrefix(decision.SourceMessage, askDecisionPrefix); ok {
			asked, err := time.Parse(time.RFC3339Nano, stamp)
			return decision, err == nil && asked.After(linkedAt) && !asked.After(decision.CreatedAt)
		}
		return db.TodoDecisionRow{}, false
	}
	return db.TodoDecisionRow{}, false
}

// ContinuationPermissionAllowed reports whether a provider-switch continuation stays within
// its predecessor's permission rank or matches a verified owner execute grant.
func ContinuationPermissionAllowed(source, target string, predPlanReadonly, targetReadonly, ownerWritableApproval bool, predMachine, targetMachine string, grantOK bool, grant db.TodoDecisionRow) bool {
	source = cmp.Or(source, "default")
	target = strings.TrimSpace(target)
	if (target == "" && !targetReadonly) || taskapp.PermissionRank(target, targetReadonly) <= taskapp.PermissionRank(source, predPlanReadonly) {
		return true
	}
	if targetMachine == predMachine && ownerWritableApproval && predPlanReadonly && !targetReadonly {
		return true
	}
	if !targetReadonly && grantOK && target == cmp.Or(grant.ExecutionMode, proto.ModeDefault) &&
		(grant.ExecutionMode == "" || targetMachine == grant.SourceMachine) {
		return true
	}
	return false
}

// SessionUnresolvedApproval reports whether c has an unresolved approval or pending interaction.
func SessionUnresolvedApproval(c proto.Session, pending []proto.Interaction) bool {
	if c.PendingInteractions > 0 || c.Status == proto.StatusBlocked {
		return true
	}
	if c.MachineID != "" && c.SessionID != "" {
		for _, ix := range pending {
			if ix.MachineID == c.MachineID && ix.SessionID == c.SessionID {
				return true
			}
		}
	}
	return false
}

// PredecessorModel chooses the effective model label for a predecessor agent.
func PredecessorModel(sess proto.Session, planModel string) string {
	requested := ""
	if sess.RequestedModel != nil {
		requested = *sess.RequestedModel
	}
	return strings.TrimSpace(cmp.Or(requested, planModel, sess.Model))
}

// PredecessorLauncher chooses the effective launcher label for a predecessor agent.
func PredecessorLauncher(hasSess bool, sess proto.Session, planLauncher, agentName string) string {
	if hasSess && sess.Launcher != "" {
		return sess.Launcher
	}
	if planLauncher != "" {
		return planLauncher
	}
	if hasSess && sess.Agent != "" {
		return sess.Agent
	}
	if agentName != "" {
		return agentName
	}
	return "claude"
}

// PredecessorAgentKind chooses the effective agent kind for a predecessor agent.
func PredecessorAgentKind(hasSess bool, sess proto.Session, agentName string) string {
	if hasSess && sess.Agent != "" {
		return sess.Agent
	}
	if agentName != "" {
		return agentName
	}
	return "claude"
}

// PredecessorCwd chooses the working directory for a predecessor agent.
func PredecessorCwd(hasSess bool, sess proto.Session, agentCwd string) string {
	if hasSess && sess.Cwd != "" {
		return sess.Cwd
	}
	return agentCwd
}

// PredecessorPermission chooses the effective permission mode for a predecessor agent.
func PredecessorPermission(hasSess bool, sess proto.Session, planPerm string, planReadonly bool) string {
	if hasSess {
		if m := strings.TrimSpace(sess.PermissionMode); m != "" {
			return m
		}
	}
	if planPerm != "" {
		return planPerm
	}
	if planReadonly {
		return "plan"
	}
	return ""
}
