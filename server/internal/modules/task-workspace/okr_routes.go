package taskworkspace

import (
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func okrRoutes(store *okrStore) []workspaceRoute {
	return []workspaceRoute{
		{"GET", "/okr/directions/{id}", serveWorkspace(store, func(r *http.Request) (okrwire.Board, error) {
			direction, err := okrPathDirection(r, "")
			if err != nil {
				return okrwire.Board{}, err
			}
			query := r.URL.Query()
			return store.board(r.Context(), okrwire.DirectionQuery{
				DirectionID: direction,
				TenureID:    okrwire.TenureID(query.Get("tenure_id")),
			})
		})},
	}
}

func okrPathDirection(r *http.Request, body okrwire.DirectionID) (okrwire.DirectionID, error) {
	path := okrwire.DirectionID(r.PathValue("id"))
	if path == "" {
		return "", okrInvalidf("direction id is required")
	}
	if body != "" && body != path {
		return "", okrInvalidf("direction id in the body does not match the path")
	}
	return path, nil
}

// WriteError keeps the HTTP statuses predictable: missing directions are 404, disabled permissions are 403, invalid
// requests are 400, and a host without record storage is 503.
func (s *okrStore) WriteError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errOKRUnavailable), errors.Is(err, modapi.ErrRecordUnavailable), errors.Is(err, modapi.ErrRecordBusy):
		status = http.StatusServiceUnavailable
	case errors.Is(err, errOKRNotFound):
		status = http.StatusNotFound
	case errors.Is(err, errOKRForbidden):
		status = http.StatusForbidden
	case errors.Is(err, errOKRConflict), errors.Is(err, modapi.ErrRecordConflict):
		status = http.StatusConflict
	case errors.Is(err, errOKRInvalid), errors.Is(err, modapi.ErrRecordInvalid), errors.Is(err, modapi.ErrRecordCursor), errors.Is(err, modapi.ErrRecordQuota):
		status = http.StatusBadRequest
	}
	if status >= http.StatusInternalServerError {
		http.Error(w, http.StatusText(status), status)
		return
	}
	http.Error(w, err.Error(), status)
}
