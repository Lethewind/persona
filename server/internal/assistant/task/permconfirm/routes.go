package permconfirm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type planStartInput[T any] struct {
	Tasks               []T                                   `json:"tasks"`
	Remember            bool                                  `json:"remember"`
	SkipIndices         []int                                 `json:"skip_indices"`
	AllowOverlapIndices []int                                 `json:"allow_overlap_indices"`
	ScheduleGrant       bool                                  `json:"schedule_grant"`
	Permissions         []assistantwire.TaskPermissionPreview `json:"permissions"`
	StartReadyOnly      bool                                  `json:"start_ready_only"`
	ConfirmUnverified   []int                                 `json:"confirm_unverified"` // rows the owner starts although unverified (OwnerConfirmedSource)
}

type planPermissionErrorBody struct {
	Code         string                                `json:"code"`
	Error        string                                `json:"error"`
	Permissions  []assistantwire.TaskPermissionPreview `json:"permissions,omitempty"`
	ReadyCount   int                                   `json:"ready_count,omitempty"`
	BlockedCount int                                   `json:"blocked_count,omitempty"`
}

func readPlanStart[T any](w http.ResponseWriter, r *http.Request, fullRole func(*http.Request) bool) (planStartInput[T], bool) {
	var in planStartInput[T]
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot start tasks"))
		return in, false
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return in, false
		}
	}
	return in, true
}

// HandlePreview decodes a plan permission-preview request, enforces the owner role,
// and invokes run to return a PlanPermissionReview.
func HandlePreview[T any](
	w http.ResponseWriter,
	r *http.Request,
	fullRole func(*http.Request) bool,
	ownerCtx func(context.Context) context.Context,
	run func(ctx context.Context, planID string, edits []T, skipIndices, allowOverlapIndices []int) (assistantwire.PlanPermissionReview, error),
	writeErr func(http.ResponseWriter, *http.Request, error),
) {
	in, ok := readPlanStart[T](w, r, fullRole)
	if !ok {
		return
	}
	review, err := run(ownerCtx(r.Context()), r.PathValue("id"), in.Tasks, in.SkipIndices, in.AllowOverlapIndices)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	apierr.WriteJSON(w, review)
}

func writeConflictBody(w http.ResponseWriter, body planPermissionErrorBody) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(body)
}

// HandleStart decodes a plan start or reviewed permission-start request, enforcing role,
// preview presence, conflict reporting, and schedule grant propagation.
func HandleStart[T any](
	w http.ResponseWriter,
	r *http.Request,
	reviewed bool,
	fullRole func(*http.Request) bool,
	ownerCtx func(context.Context) context.Context,
	lang func(*http.Request) i18n.Lang,
	run func(ctx context.Context, planID string, edits []T, remember bool, skipIndices, allowOverlapIndices []int, permissions []assistantwire.TaskPermissionPreview, startReadyOnly bool) (any, error),
	writeErr func(http.ResponseWriter, *http.Request, error),
) {
	in, ok := readPlanStart[T](w, r, fullRole)
	if !ok {
		return
	}
	if (reviewed || in.StartReadyOnly) && len(in.Permissions) == 0 {
		writeConflictBody(w, planPermissionErrorBody{
			Code:  "permission_preview_required",
			Error: i18n.T(lang(r), "assistant-tasks.review_permissions"),
		})
		return
	}
	ctx := ownerCtx(r.Context())
	if in.ScheduleGrant {
		ctx = schedule.ScheduleGranting(ctx)
	}
	out, err := run(ctx, r.PathValue("id"), in.Tasks, in.Remember, in.SkipIndices, in.AllowOverlapIndices, MarkOwnerConfirmed(in.Permissions, in.ConfirmUnverified), in.StartReadyOnly)
	if err != nil {
		if review, conflict := ConflictReview(err); conflict {
			writeConflictBody(w, planPermissionErrorBody{
				Code:         "permission_preview_changed",
				Error:        i18n.T(lang(r), "assistant-tasks.review_permissions"),
				Permissions:  review.Permissions,
				ReadyCount:   review.ReadyCount,
				BlockedCount: review.BlockedCount,
			})
			return
		}
		writeErr(w, r, err)
		return
	}
	apierr.WriteJSON(w, out)
}

type planStartResponse struct {
	Plan        any      `json:"plan"`
	AutoCovered bool     `json:"auto_covered,omitempty"`
	Message     string   `json:"message,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
}

// NewPlanStartResponse builds the typed plan start HTTP response body.
func NewPlanStartResponse(plan any, autoCovered bool, message string, warnings []string) any {
	return planStartResponse{Plan: plan, AutoCovered: autoCovered, Message: message, Warnings: warnings}
}

// RetrySavePlan retries an optimistic plan merge step up to attempts times.
func RetrySavePlan(attempts int, step func() (bool, error)) (bool, error) {
	for range attempts {
		saved, err := step()
		if err != nil || saved {
			return saved, err
		}
	}
	return false, nil
}
