package permconfirm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/task/planproposal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ApplyPlanEditFields applies owner-editable plan fields onto the target task pointers.
// It returns an error when the machine edit violates locality rules.
func ApplyPlanEditFields(
	machine, machinePolicy *string,
	eMachine, eMachinePolicy string,
	workspaceLocality placementrank.WorkspaceLocality,
	title, prompt, cwd, launcher, model, tier, effort, speed, permission *string,
	eTitle, ePrompt, eCwd, eLauncher, eModel, eTier, eEffort, eSpeed, ePermission string,
	callerPermission **string,
	forceMachine *bool,
	forceReason *string,
	repo *string,
	eForceMachine bool,
	eForceReason string,
	clearOnReroute func(),
	clearWorkspaceResolved func(),
	clearInferredWorkspace func(),
	clearResolved func(),
	clearForceAudit func(),
) error {
	res, err := placementrank.ApplyPlanMachineEdit(*machine, *machinePolicy, eMachine, eMachinePolicy, workspaceLocality)
	if err != nil {
		return err
	}
	*machine, *machinePolicy = res.Machine(), res.MachinePolicy()
	if res.ClearReroute() {
		clearOnReroute()
	}
	if res.ClearWorkspaceResolved() {
		clearWorkspaceResolved()
	}
	if res.ClearedToAuto() {
		*forceMachine, *forceReason = false, ""
		if repo != nil {
			*repo = ""
		}
		if res.ClearInferredWorkspace() {
			clearInferredWorkspace()
		}
	}
	if eForceMachine || strings.TrimSpace(eForceReason) != "" {
		*forceMachine, *forceReason = eForceMachine, strings.TrimSpace(eForceReason)
		clearForceAudit()
	}
	placementrank.ApplyTrimmed(title, eTitle)
	placementrank.ApplyTrimmed(prompt, ePrompt)
	placementrank.ApplyTrimmed(cwd, eCwd)
	if placementrank.ApplyLaunchFields(launcher, model, tier, effort, speed, eLauncher, eModel, eTier, eEffort, eSpeed) {
		clearResolved()
	}
	if s := strings.TrimSpace(ePermission); s != "" && s != strings.TrimSpace(*permission) {
		*permission = s
		clearResolved()
		*callerPermission = &s
	}
	return nil
}

// EnforceReadonlyRole enforces a read-only collaboration role's contract on a task.
// lookup returns (name, tier, found) from the caller's cache or model catalog.
func EnforceReadonlyRole(
	tier *string,
	collabRolesOn bool,
	readonly *bool,
	capability, permission *string,
	callerPermission **string,
	lookup func(string) (string, models.ModelTier, bool, error),
) error {
	t := strings.TrimSpace(*tier)
	if t == "" && !collabRolesOn {
		return nil
	}
	name, roleTier, found, err := lookup(t)
	if err != nil || !found || !roleTier.Readonly {
		return nil
	}
	if !*readonly {
		if request := models.WriteIntent(*capability, *permission, ""); request != "" {
			return i18n.Err("assistant-model_profiles.err_role_readonly_write", i18n.Args{
				"tier": i18n.Verbatim(name), "request": i18n.Verbatim(request),
			})
		}
	}
	*tier = t
	*readonly = true
	*capability = "readonly"
	*permission = "plan"
	planned := "plan"
	*callerPermission = &planned
	return nil
}

// NodeRefusal reports whether err is a node's coded refusal (*rpc.Error other than transport failures).
func NodeRefusal(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	switch re.Code {
	case "", "internal", "node_unreachable", "timeout":
		return false
	}
	return true
}

// DecisionWaitsForSupervisor reports whether a failed decision send is recorded and handed to the supervisor.
func DecisionWaitsForSupervisor(err error, noAgent bool, delivered string, acceptStoreErr error) bool {
	if noAgent {
		return true
	}
	if err == nil || NodeRefusal(err) || delivered != "none" || errors.Is(err, acceptStoreErr) {
		return false
	}
	var m *i18n.Message
	if errors.As(err, &m) {
		return m.Key == "assistant-tasks.route_offline"
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" {
		return true
	}
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, apierr.ErrOffline) {
		return true
	}
	return errors.As(err, &re) && delivered == "none"
}

// ApplyConfirmedTask applies a re-validated preview onto task fields (or keeps native default).
func ApplyConfirmedTask(
	fresh assistantwire.TaskPermissionPreview,
	confirmation **assistantwire.TaskPermissionPreview,
	deferred *bool,
	permission, permSource, machine, machinePolicy, nativePerm *string,
	callerPermission **string,
	preservePermission, readonly *bool,
	capability *string,
	fixedMachine string,
) {
	if IsNativeConfirmation(fresh) {
		*permSource, *deferred, *nativePerm = "native", false, ""
		return
	}
	cp := fresh
	*confirmation, *deferred = &cp, false
	*permission, *permSource = fresh.Effective, fresh.Source
	eff := fresh.Effective
	*callerPermission, *preservePermission = &eff, true
	*machine, *machinePolicy = fresh.Machine, fixedMachine
	*nativePerm = ""
	if fresh.Effective == proto.ModePlan && !dispatchcap.NamedWriteCapability(*capability) {
		*readonly, *capability = true, "readonly"
	}
}

// BindGrantFields writes a verified execution decision grant onto task fields.
func BindGrantFields(
	grant db.TodoDecisionRow,
	machine, machinePolicy, tier, launcher, execDecisionID, permSource, permission *string,
	callerPermission **string,
	readonlyApproved, preservePermission *bool,
	fixedMachine string,
) {
	*machine, *machinePolicy, *tier = grant.SourceMachine, fixedMachine, grant.ExecutionRole
	if *tier == "" {
		*launcher = grant.ExecutionLauncher
	}
	mode := grant.ExecutionMode
	*execDecisionID, *permSource, *permission, *callerPermission = grant.ID, grant.ExecutionSource, mode, &mode
	*readonlyApproved, *preservePermission = true, true
}

// WritePlanStartErr writes overlap, worker rejection, or generic plan errors to w.
func WritePlanStartErr(
	w http.ResponseWriter,
	lang i18n.Lang,
	err error,
	writeOverlap func(http.ResponseWriter) bool,
	writeFallback func(http.ResponseWriter, error),
) {
	if WriteWorkerRejected(w, lang, err) {
		return
	}
	if writeOverlap != nil && writeOverlap(w) {
		return
	}
	writeFallback(w, err)
}

// ConfirmPlanTasks validates reviewed permissions and applies confirmed modes (or marks deferred).
func ConfirmPlanTasks[T any](
	ctx context.Context,
	submitted []assistantwire.TaskPermissionPreview,
	review PlanReview,
	startReadyOnly, started bool,
	tasks []T,
	isDeferred func(*T) bool,
	isSkipped func(*T) bool,
	skipIndices []int,
	setExcluded func(int),
	markDeferred func(*T, bool),
	prepareStage func(int, *T, assistantwire.RolePipelineStage),
	applyConfirmed func(*T, assistantwire.TaskPermissionPreview),
) error {
	_ = ctx
	w := review.review
	if err := CheckConfirmedReview(submitted, w.Permissions, w.ReadyCount, w.BlockedCount, startReadyOnly); err != nil {
		return err
	}
	for i, fresh := range w.Permissions {
		t := &tasks[i]
		if started && !isDeferred(t) {
			setExcluded(i)
			continue
		}
		if i < len(submitted) && ownerConfirms(submitted[i], fresh) {
			fresh = asOwnerConfirmed(fresh)
		}
		deferred := fresh.Reason != "" && !ownerConfirmed(fresh)
		markDeferred(t, deferred)
		if deferred {
			setExcluded(i)
			continue
		}
		if !isSkipped(t) && !slices.Contains(skipIndices, i) {
			if stage, ok := review.InitialStage(i); ok {
				prepareStage(i, t, stage)
			}
			applyConfirmed(t, fresh)
		}
	}
	return nil
}

// ResumedUnchanged reports whether every task a permission resume claims (each one not excluded) is still as the
// owner's review read it. A started plan's other tasks keep saving their progress while the owner reviews, so a resume
// admits over the plan's current save rather than the reviewed version, and claims nothing once a resumed task changed.
func ResumedUnchanged[T any](current, reviewed []T, excluded map[int]bool, encode func([]T) json.RawMessage) bool {
	if len(current) != len(reviewed) {
		return false
	}
	for i := range current {
		if !excluded[i] && (i >= len(reviewed) || !slices.Equal(encode(current[i:i+1]), encode(reviewed[i:i+1]))) {
			return false
		}
	}
	return true
}

// WriteOverlapConflict writes a localized plan overlap conflict JSON response.
func WriteOverlapConflict(w http.ResponseWriter, lang i18n.Lang, count int, todoID, todoURL, todoTitle, fallback string, conflicts, plan any) {
	apierr.WriteBody(w, http.StatusConflict, planproposal.OverlapErrorBody(lang, count, todoID, todoURL, todoTitle, fallback, conflicts, plan))
}
