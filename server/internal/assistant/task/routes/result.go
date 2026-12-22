package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ResultHandler serves the owner-only result release on both task routes.
func (c *Component) ResultHandler(
	track func(context.Context, string) (context.Context, func(), bool),
	release func(context.Context, string, assistantwire.TaskResultID) (*assistantwire.TaskResultReport, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-tasks.result_owner_only"))
			return
		}
		var in struct {
			ResultID assistantwire.TaskResultID `json:"result_id"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in) != nil || in.ResultID == "" {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-tasks.result_id_required"))
			return
		}
		id := r.PathValue("id")
		ctx, leave, ok := track(r.Context(), id)
		if !ok {
			apierr.Write(w, http.StatusServiceUnavailable, c.host.TodosUnavailable())
			return
		}
		defer leave()
		if err := c.host.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, c.host.TodosUnavailable())
			return
		}
		out, err := release(ctx, id, in.ResultID)
		switch {
		case errors.Is(err, db.ErrTodoNotFound):
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-todos.not_found"))
		case errors.Is(err, taskapp.ErrTaskResultChanged):
			apierr.WriteCode(w, http.StatusConflict, "task_result_changed", i18n.Err("assistant-tasks.result_changed"))
		case err != nil:
			c.host.Logf("task result: release: %v", err)
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-tasks.result_retryable"))
		default:
			if out.State == assistantwire.TaskResultSending {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(out)
			} else {
				apierr.WriteJSON(w, out)
			}
		}
	}
}
