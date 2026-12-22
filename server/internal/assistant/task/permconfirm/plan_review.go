package permconfirm

import (
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/task/planproposal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// PlanReview is the internal review result including stage zero snapshots for pipelines.
type PlanReview struct {
	review        assistantwire.PlanPermissionReview
	initialStages map[int]assistantwire.RolePipelineStage
}

// Review returns the public wire review payload.
func (r PlanReview) Review() assistantwire.PlanPermissionReview { return r.review }

// InitialStage returns the previewed stage zero for task index i, if any.
func (r PlanReview) InitialStage(i int) (assistantwire.RolePipelineStage, bool) {
	if r.initialStages == nil {
		return assistantwire.RolePipelineStage{}, false
	}
	stage, ok := r.initialStages[i]
	return stage, ok
}

// BuildPlanReview runs permission review across all eligible tasks of a plan, preserving
// stable task indices and propagating blocked_dependency across after/part_of links.
func BuildPlanReview[T any](
	tasks []T,
	skipIndices, allowOverlapIndices []int,
	started bool,
	isSkipped func(T) bool,
	isDeferred func(T) bool,
	reviewOne func(i int, task T) (assistantwire.TaskPermissionPreview, *assistantwire.RolePipelineStage, error),
	aftersOf func(T) []string,
	partOfOf func(T) string,
	reservedIDOf func(T) string,
	reuseIDOf func(T) string,
	startIndices func(n int, skip, allow []int) (map[int]bool, map[int]bool, error),
	wrapInvalid func(error) error,
) (PlanReview, error) {
	skip, _, err := startIndices(len(tasks), skipIndices, allowOverlapIndices)
	if err != nil {
		return PlanReview{}, wrapInvalid(err)
	}
	out := PlanReview{review: assistantwire.PlanPermissionReview{Permissions: make([]assistantwire.TaskPermissionPreview, len(tasks))}}
	afters := make([][]string, len(tasks))
	partOfs := make([]string, len(tasks))
	reservedIDs := make([]string, len(tasks))
	reuseIDs := make([]string, len(tasks))
	for i, task := range tasks {
		afters[i] = aftersOf(task)
		partOfs[i] = partOfOf(task)
		reservedIDs[i] = reservedIDOf(task)
		reuseIDs[i] = reuseIDOf(task)
		if isSkipped(task) || (started && !isDeferred(task)) || skip[i] {
			out.review.Permissions[i] = assistantwire.TaskPermissionPreview{AllowedModes: []string{}}
			continue
		}
		preview, stage, err := reviewOne(i, task)
		if err != nil {
			return out, err
		}
		if stage != nil {
			if out.initialStages == nil {
				out.initialStages = make(map[int]assistantwire.RolePipelineStage)
			}
			out.initialStages[i] = *stage
		}
		if preview.AllowedModes == nil {
			preview.AllowedModes = []string{}
		}
		out.review.Permissions[i] = preview
	}
	out.review.ReadyCount, out.review.BlockedCount = BlockDependents(out.review.Permissions, afters, partOfs, reservedIDs, reuseIDs)
	for i := range out.review.Permissions { // the server says why a row is unverified and which the owner may confirm
		p := &out.review.Permissions[i]
		p.UnverifiedCause = unverifiedCause(*p)
		p.OwnerConfirmable = OwnerConfirmable(*p)
	}
	return out, nil
}

// WritePlanErr maps standard plan errors to HTTP responses.
func WritePlanErr(w http.ResponseWriter, err error, writePlacement func(http.ResponseWriter, error) bool, isInvalid func(error) (error, bool), notFound, notOpen error) {
	var inner error
	switch {
	case writePlacement != nil && writePlacement(w, err):
		return
	case isInvalid != nil && func() bool { var ok bool; inner, ok = isInvalid(err); return ok }():
		apierr.Write(w, http.StatusBadRequest, inner)
	case errors.Is(err, notFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, notOpen):
		apierr.Write(w, http.StatusConflict, err)
	default:
		apierr.Write(w, http.StatusServiceUnavailable, err)
	}
}

// WriteWorkerRejected writes the conflict body when a direct worker plan is rejected.
func WriteWorkerRejected(w http.ResponseWriter, lang i18n.Lang, err error) bool {
	if !errors.Is(err, planproposal.ErrWorkerRejected) {
		return false
	}
	apierr.WriteBody(w, http.StatusConflict, planproposal.WorkerRejection(lang))
	return true
}

// CheckOwnerStartContext enforces that reviewed plan starts come from an owner start context.
func CheckOwnerStartContext(owner, automatic bool) error {
	if !owner || automatic {
		return i18n.Err("assistant-tasks.review_permissions")
	}
	return nil
}

// PreviewPlanContext checks that a plan can be permission-previewed.
func PreviewPlanContext(open, deferred, directWorker bool, notOpen error) error {
	if !open && !deferred {
		return notOpen
	}
	if directWorker {
		return planproposal.ErrWorkerRejected
	}
	return nil
}

// ShouldRecordPlanOutcome reports whether a started plan should record the owner outcome now.
func ShouldRecordPlanOutcome(deferred bool) bool { return !deferred }

// FilterStartPermissionEdit restores the original permission when a user edit changed it,
// returning the requested override so preview can validate it independently.
func FilterStartPermissionEdit(beforePerm, afterPerm string) (requested string, restore bool) {
	if afterPerm == beforePerm {
		return "", false
	}
	return afterPerm, true
}
