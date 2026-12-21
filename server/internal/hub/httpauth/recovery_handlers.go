package httpauth

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/i18n"
	recoveryops "github.com/nwverse/persona/server/internal/operations/recovery"
)

// RecoveryService is the read-only whole-install recovery inventory port.
type RecoveryService interface {
	Overview(context.Context) (recoveryops.Overview, error)
	Inspect(context.Context, string) (recoveryops.Check, error)
	Verify(context.Context, string) (recoveryops.Check, error)
}

// ServeRecoveryOverview serves GET /api/v1/hub/recovery.
func ServeRecoveryOverview(w http.ResponseWriter, r *http.Request, svc RecoveryService, actor string, full bool, logf func(string, ...any)) {
	if !recoveryAllowed(w, actor, full, "overview", logf) {
		return
	}
	overview, err := svc.Overview(r.Context())
	auditRecovery(actor, "overview", recoveryops.Check{State: "passed"}, err, logf)
	if err != nil {
		writeRecoveryError(w, err)
		return
	}
	writeJSON(w, overview)
}

// ServeRecoveryBundleCheck serves POST /api/v1/hub/recovery/bundles/{id}/inspect and /verify.
func ServeRecoveryBundleCheck(w http.ResponseWriter, r *http.Request, action string, run func(context.Context, string) (recoveryops.Check, error), actor string, full bool, logf func(string, ...any)) {
	if !recoveryAllowed(w, actor, full, action, logf) {
		return
	}
	check, err := run(r.Context(), r.PathValue("id"))
	auditRecovery(actor, action, check, err, logf)
	if err != nil {
		writeRecoveryError(w, err)
		return
	}
	writeJSON(w, check)
}

func recoveryAllowed(w http.ResponseWriter, actor string, full bool, action string, logf func(string, ...any)) bool {
	if full {
		return true
	}
	if logf != nil {
		logf("recovery: action=%s device=%s result=forbidden", action, recoveryActor(actor))
	}
	writeErr(w, http.StatusForbidden, i18n.Err("hub-recovery.err_full_only"))
	return false
}

func auditRecovery(actor, action string, check recoveryops.Check, err error, logf func(string, ...any)) {
	if logf == nil {
		return
	}
	result := check.State
	if result == "" {
		result = "failed"
	}
	if errors.Is(err, recoveryops.ErrBusy) {
		result = "busy"
	} else if err != nil {
		result = "failed"
	}
	logf("recovery: action=%s device=%s result=%s", action, recoveryActor(actor), result)
}

func recoveryActor(id string) string {
	if id != "" {
		return id
	}
	return "hub-token"
}

func writeRecoveryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, recoveryops.ErrInvalidBundleID):
		writeErr(w, http.StatusBadRequest, i18n.Err("hub-recovery.err_bundle_id"))
	case errors.Is(err, recoveryops.ErrBusy):
		writeErr(w, http.StatusConflict, i18n.Err("hub-recovery.err_busy"))
	case errors.Is(err, recoveryops.ErrBundleNotFound):
		writeErr(w, http.StatusNotFound, i18n.Err("hub-recovery.err_bundle_not_found"))
	default:
		// Operational errors can contain paths, database URLs and key material.
		// The terminal commands retain the detailed redacted diagnostic instead.
		writeErr(w, http.StatusServiceUnavailable, i18n.Err("hub-recovery.err_unavailable"))
	}
}
