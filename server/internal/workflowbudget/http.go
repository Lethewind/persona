package workflowbudget

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func decodeStrictJSON(w http.ResponseWriter, body io.ReadCloser, maxBytes int64, allowEmpty bool, dst any) error {
	if body == nil {
		if allowEmpty {
			return nil
		}
		return io.EOF
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if allowEmpty && errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	var extra struct{}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("workflowbudget: unexpected trailing JSON data")
	}
	return nil
}

// Routes binds the five full-owner workflow budget HTTP endpoints:
//   - GET /api/v1/settings/workflow-budget
//   - PUT /api/v1/settings/workflow-budget
//   - GET /api/v1/assistant/budgets
//   - GET /api/v1/assistant/budgets/{workflow_id}
//   - POST /api/v1/assistant/budgets/{workflow_id}/resume
func Routes(
	bind func(string, http.HandlerFunc),
	settingsStore func() DigestStore,
	controller func() *Controller,
	isFull func(*http.Request) bool,
	lang func(*http.Request) i18n.Lang,
	onResume func(context.Context, assistantwire.WorkflowID),
) {
	if bind == nil {
		return
	}
	langOf := func(r *http.Request) i18n.Lang {
		if lang != nil {
			return lang(r)
		}
		return i18n.Default
	}
	ctrlOf := func() *Controller {
		if controller != nil {
			return controller()
		}
		return nil
	}
	checkFull := func(w http.ResponseWriter, r *http.Request) bool {
		if isFull != nil && !isFull(r) {
			apierr.Write(w, http.StatusForbidden, errors.New(i18n.T(langOf(r), "workflow-budget.err_forbidden")))
			return false
		}
		return true
	}

	checkStore := func(w http.ResponseWriter, r *http.Request) *Controller {
		ctrl := ctrlOf()
		if ctrl == nil || !ctrl.HasStore() {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New(i18n.T(langOf(r), "workflow-budget.err_no_database")))
			return nil
		}
		return ctrl
	}

	bind("GET /api/v1/settings/workflow-budget", func(w http.ResponseWriter, r *http.Request) {
		if !checkFull(w, r) {
			return
		}
		apierr.WriteJSON(w, ctrlOf().Policy())
	})

	bind("PUT /api/v1/settings/workflow-budget", func(w http.ResponseWriter, r *http.Request) {
		if !checkFull(w, r) {
			return
		}
		var req assistantwire.WorkflowBudgetPolicy
		if err := decodeStrictJSON(w, r.Body, 8<<10, false, &req); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		norm, err := ValidatePolicy(req)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if settingsStore != nil {
			st := settingsStore()
			if st == nil {
				apierr.Write(w, http.StatusServiceUnavailable, errors.New(i18n.T(langOf(r), "workflow-budget.err_no_database")))
				return
			}
			if err := st.PutSetting(r.Context(), assistantwire.WorkflowBudgetPolicySettingKey, norm); err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, err)
				return
			}
		}
		ctrl := ctrlOf()
		if err := ctrl.SetPolicy(norm); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, ctrl.Policy())
	})

	bind("GET /api/v1/assistant/budgets", func(w http.ResponseWriter, r *http.Request) {
		if !checkFull(w, r) {
			return
		}
		ctrl := checkStore(w, r)
		if ctrl == nil {
			return
		}
		q := r.URL.Query()
		var filter State
		if rawState := strings.TrimSpace(q.Get("state")); rawState != "" {
			filter = ParseState(rawState)
			if filter == (State{}) {
				apierr.Write(w, http.StatusBadRequest, errors.New(i18n.T(langOf(r), "workflow-budget.err_invalid_state")))
				return
			}
		}
		limit := 50
		if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
			n, err := strconv.Atoi(rawLim)
			if err != nil || n <= 0 {
				apierr.Write(w, http.StatusBadRequest, errors.New("workflowbudget: limit must be a positive integer"))
				return
			}
			limit = min(n, 500)
		}
		snaps, err := ctrl.List(r.Context(), filter, limit)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		items := make([]assistantwire.WorkflowBudgetSnapshot, len(snaps))
		for i, s := range snaps {
			items[i] = s.DTO()
		}
		apierr.WriteJSON(w, assistantwire.WorkflowBudgetListResponse{Policy: ctrl.Policy(), Items: items})
	})

	bind("GET /api/v1/assistant/budgets/{workflow_id}", func(w http.ResponseWriter, r *http.Request) {
		if !checkFull(w, r) {
			return
		}
		ctrl := checkStore(w, r)
		if ctrl == nil {
			return
		}
		wf := assistantwire.WorkflowID(strings.TrimSpace(r.PathValue("workflow_id")))
		if wf == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("workflowbudget: workflow_id is required"))
			return
		}
		snap, ok, err := ctrl.Load(r.Context(), wf)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New(i18n.T(langOf(r), "workflow-budget.err_not_found")))
			return
		}
		apierr.WriteJSON(w, snap.DTO())
	})

	bind("POST /api/v1/assistant/budgets/{workflow_id}/resume", func(w http.ResponseWriter, r *http.Request) {
		if !checkFull(w, r) {
			return
		}
		ctrl := checkStore(w, r)
		if ctrl == nil {
			return
		}
		wf := assistantwire.WorkflowID(strings.TrimSpace(r.PathValue("workflow_id")))
		if wf == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("workflowbudget: workflow_id is required"))
			return
		}
		var req assistantwire.WorkflowBudgetResumeRequest
		if err := decodeStrictJSON(w, r.Body, 4<<10, true, &req); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := ValidateResumeRequest(req); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		snap, ok, err := ctrl.Resume(r.Context(), wf, req)
		if errors.Is(err, db.ErrWorkflowBudgetCompleted) {
			apierr.Write(w, http.StatusConflict, errors.New(i18n.T(langOf(r), "workflow-budget.err_completed")))
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New(i18n.T(langOf(r), "workflow-budget.err_not_found")))
			return
		}
		if onResume != nil {
			onResume(r.Context(), wf)
		}
		apierr.WriteJSON(w, snap.DTO())
	})
}
