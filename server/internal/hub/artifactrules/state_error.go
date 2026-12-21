package artifactrules

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// StateErrorVerdict maps a page-storage store error to its HTTP status and stable error code. The order matters:
// the typed conflict error is recognized with errors.As before the sentinel checks. It is the single source of the
// status/code table the Hub handlers write; the response body and i18n text stay in the root HTTP layer.
func StateErrorVerdict(err error) (status int, code string) {
	var conflict *db.ArtifactStateConflictError
	switch {
	case errors.As(err, &conflict):
		return http.StatusConflict, "CONFLICT"
	case errors.Is(err, db.ErrArtifactNotFound):
		return http.StatusNotFound, "NOT_FOUND"
	case errors.Is(err, db.ErrArtifactStateLocked):
		return http.StatusForbidden, "STATE_LOCKED"
	case errors.Is(err, db.ErrArtifactStateQuotaExceeded):
		return http.StatusConflict, "QUOTA_EXCEEDED"
	case errors.Is(err, db.ErrArtifactStateValueTooLarge):
		return http.StatusRequestEntityTooLarge, "VALUE_TOO_LARGE"
	case errors.Is(err, db.ErrArtifactStateInvalidKey), errors.Is(err, db.ErrArtifactStateInvalidScope):
		return http.StatusBadRequest, "INVALID_KEY"
	case errors.Is(err, db.ErrArtifactStateInvalidValue):
		return http.StatusBadRequest, "INVALID_VALUE"
	case errors.Is(err, db.ErrArtifactStateAppendOnly):
		return http.StatusForbidden, "APPEND_ONLY"
	case errors.Is(err, db.ErrArtifactGuestAppendDisabled):
		return http.StatusForbidden, "GUEST_APPEND_DISABLED"
	default:
		return http.StatusServiceUnavailable, "UNAVAILABLE"
	}
}

// StateBusError maps a page-storage store error to the assistant bus's typed rpc error. The messages are the
// stable English bus text peers and card code match on; the HTTP layer has its own i18n mapping.
func StateBusError(err error) error {
	var ce *db.ArtifactStateConflictError
	switch {
	case errors.Is(err, db.ErrArtifactNotFound):
		return &rpc.Error{Code: "not_found", Message: "published page not found"}
	case errors.Is(err, db.ErrArtifactStateInvalidScope):
		return &rpc.Error{Code: "invalid_scope", Message: "invalid state scope (use mine, public-read or guest-append)"}
	case errors.Is(err, db.ErrArtifactStateAppendOnly):
		return GuestAppendWriteError()
	case errors.Is(err, db.ErrArtifactStateInvalidKey):
		return &rpc.Error{Code: "invalid_key", Message: "invalid state key"}
	case errors.Is(err, db.ErrArtifactStateInvalidValue):
		return &rpc.Error{Code: "invalid_value", Message: "invalid JSON value for page state"}
	case errors.Is(err, db.ErrArtifactStateValueTooLarge):
		return &rpc.Error{Code: "value_too_large", Message: "page state value exceeds the maximum allowed size"}
	case errors.Is(err, db.ErrArtifactStateQuotaExceeded):
		return &rpc.Error{Code: "quota_exceeded", Message: "published page data quota exceeded"}
	case errors.Is(err, db.ErrArtifactStateLocked):
		return &rpc.Error{Code: "state_locked", Message: "published page data is read-only"}
	case errors.As(err, &ce):
		if ce.Current == nil {
			return &rpc.Error{Code: "conflict", Message: "published page data changed (key does not exist)"}
		}
		return &rpc.Error{Code: "conflict", Message: fmt.Sprintf("published page data changed (current rev %d)", ce.Current.Revision)}
	default:
		return StateBusUnavailableError()
	}
}

// GuestAppendWriteError is the bus answer to an assistant write into the guest-append scope: only visitors and the
// owner's page add entries there, and nobody edits one.
func GuestAppendWriteError() error {
	return &rpc.Error{Code: "append_only", Message: "guest-append entries are added by the page's visitors; read them with state_list or state_get, remove one with state_delete"}
}

// StateBusUnavailableError is the bus answer when page storage cannot be reached.
func StateBusUnavailableError() error {
	return &rpc.Error{Code: "unavailable", Message: "web publishing is temporarily unavailable"}
}
