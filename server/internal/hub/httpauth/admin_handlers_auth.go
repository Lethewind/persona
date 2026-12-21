package httpauth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The administrator auth/setup/password HTTP handlers. Bodies are the exact hub-root logic moved behind the Admin
// component seam; status codes, error codes/messages and JSON shapes are unchanged.

// SetupCodeLive reports whether an unspent, unexpired code exists.
func (a *Admin) SetupCodeLive() bool { return a.setup.Live() }

// NewSetupCode replaces the live code and returns plaintext + expiry.
func (a *Admin) NewSetupCode() (string, time.Time) { return a.setup.NewCode() }

// UseSetupCode checks and spends a code.
func (a *Admin) UseSetupCode(code string) bool { return a.setup.Use(code) }

// LogSetupCode emits the same startup/command log line the root emitted.
func (a *Admin) LogSetupCode(code string, expires time.Time) {
	where := "from this machine (loopback)"
	if a.d.FirstSetup() == FirstSetupCode {
		where = "(admin.first_setup is \"code\": from any source)"
	}
	a.logf("admin: first-run setup code %s (10 minutes, until %s): needed to set the admin password %s; "+
		"personad hub admin setup-code prints a new one", code, expires.UTC().Format(time.RFC3339), where)
}

// Startup logs a setup code when the store has no password.
func (a *Admin) Startup(ctx context.Context, store AdminStore) {
	hash, err := store.AdminPasswordHash(ctx)
	if err != nil || hash != "" {
		return
	}
	code, exp := a.NewSetupCode()
	a.LogSetupCode(code, exp)
}

// HandleState is GET /api/v1/admin/state.
func (a *Admin) HandleState(w http.ResponseWriter, r *http.Request) {
	store, ok := a.adminDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	s, err := a.CurrentSession(r)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	v, err := a.StateView(r, store, s)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	// Someone is at the setup page from loopback and the startup code has run out: log a new one to read.
	if v.SetupCodeRequired && !a.SetupCodeLive() {
		code, exp := a.NewSetupCode()
		a.LogSetupCode(code, exp)
	}
	writeJSON(w, v)
}

// HandleSetup is POST /api/v1/admin/setup.
func (a *Admin) HandleSetup(w http.ResponseWriter, r *http.Request) {
	store, ok := a.adminDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	var in struct {
		Password  string `json:"password"`
		SetupCode string `json:"setup_code"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	if !a.CanSetup(r) {
		writeErrCode(w, http.StatusForbidden, "setup_local_only",
			errors.New("set the first password from the hub's own network, or run personad hub admin reset-password on the hub's machine"))
		return
	}
	if a.SetupCodeRequired(r) {
		if a.rateLimited(w, r) {
			return
		}
		if strings.TrimSpace(in.SetupCode) == "" {
			writeErrCode(w, http.StatusForbidden, "setup_code_required",
				errors.New("the first password needs the setup code: the admin link personad hub setup printed, the hub log, or personad hub admin setup-code"))
			return
		}
		if problem := AdminPasswordProblem(in.Password); problem != nil { // before spending the code
			writeErrCode(w, http.StatusBadRequest, "weak_password", problem)
			return
		}
		if !a.UseSetupCode(in.SetupCode) {
			a.failed(r)
			a.logf("admin: wrong or expired setup code from %s", MaskedSourceAddr(a.remoteIP(r)))
			writeErrCode(w, http.StatusUnauthorized, "bad_setup_code",
				errors.New("wrong or expired setup code: personad hub admin setup-code prints a new one"))
			return
		}
	}
	if problem := AdminPasswordProblem(in.Password); problem != nil {
		writeErrCode(w, http.StatusBadRequest, "weak_password", problem)
		return
	}
	hash, err := HashAdminPassword(in.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	set, err := store.SetAdminPassword(r.Context(), hash, true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !set {
		writeErrCode(w, http.StatusConflict, "already_set", errors.New("the administrator password is already set"))
		return
	}
	a.logf("admin: administrator password set (source %s)", MaskedSourceAddr(a.remoteIP(r)))
	a.signedIn(w, r, store)
}

// HandleLogin is POST /api/v1/admin/login.
func (a *Admin) HandleLogin(w http.ResponseWriter, r *http.Request) {
	store, ok := a.adminDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	if a.rateLimited(w, r) {
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	hash, err := store.AdminPasswordHash(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if hash == "" {
		writeErrCode(w, http.StatusConflict, "not_set", errors.New("no administrator password yet: set one first"))
		return
	}
	if len(in.Password) > AdminPasswordBytes || !CheckAdminPassword(hash, in.Password) {
		a.failed(r)
		a.logf("admin: wrong password from %s", MaskedSourceAddr(a.remoteIP(r)))
		writeErrCode(w, http.StatusUnauthorized, "bad_password", errors.New("wrong password"))
		return
	}
	a.signedIn(w, r, store)
}

// HandleLogout is POST /api/v1/admin/logout.
func (a *Admin) HandleLogout(w http.ResponseWriter, r *http.Request) {
	store, ok := a.adminDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	// The browser forgets the cookie either way; when the row could not be deleted, say so,
	// because a copy of the cookie still signs in until the session expires.
	c, err := CompatibleAdminCookie(r)
	if err == nil && c.Value != "" {
		if err := store.DeleteAdminSession(r.Context(), SHA256Hex(c.Value)); err != nil {
			a.logf("admin: sign-out from %s could not end the session: %v", MaskedSourceAddr(a.remoteIP(r)), err)
			clearCookie(w, r)
			writeErrCode(w, http.StatusInternalServerError, "logout_failed", errors.New("signed out here, but the session could not be ended on the hub: it may still be valid"))
			return
		}
	}
	clearCookie(w, r)
	writeJSON(w, map[string]any{"ok": true})
}

// HandleReload is POST /api/v1/admin/reload (master token over loopback).
func (a *Admin) HandleReload(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !a.remoteIP(r).IsLoopback() || tok == "" || !IsMasterToken(r, a.d.Token, true) {
		writeErrCode(w, http.StatusForbidden, "forbidden", errors.New("reload needs the master token over loopback"))
		return
	}
	if a.d.Reload == nil {
		writeErr(w, http.StatusInternalServerError, errors.New("reload unavailable"))
		return
	}
	if err := a.d.Reload(); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "access": a.scopeNow().Access})
}

// HandlePassword is POST /api/v1/admin/password.
func (a *Admin) HandlePassword(w http.ResponseWriter, r *http.Request) {
	store, ok := a.adminDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	if a.rateLimited(w, r) {
		return
	}
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	hash, err := store.AdminPasswordHash(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if len(in.Current) > AdminPasswordBytes || !CheckAdminPassword(hash, in.Current) {
		a.failed(r)
		writeErrCode(w, http.StatusUnauthorized, "bad_password", errors.New("the current password is wrong"))
		return
	}
	if problem := AdminPasswordProblem(in.New); problem != nil {
		writeErrCode(w, http.StatusBadRequest, "weak_password", problem)
		return
	}
	next, err := HashAdminPassword(in.New)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	c, cookieErr := CompatibleAdminCookie(r)
	if cookieErr != nil || c == nil {
		writeErr(w, http.StatusUnauthorized, i18n.Err("hub-compatibility.admin_session_missing"))
		return
	}
	if err := store.SetAdminPasswordSignOut(r.Context(), next, SHA256Hex(c.Value)); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	a.logf("admin: administrator password changed; other sessions signed out")
	writeJSON(w, map[string]any{"ok": true})
}

// HandleSetupCode is POST /api/v1/admin/setup-code (master token over loopback).
func (a *Admin) HandleSetupCode(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !a.remoteIP(r).IsLoopback() || tok == "" || !IsMasterToken(r, a.d.Token, true) {
		writeErrCode(w, http.StatusForbidden, "forbidden", errors.New("setup codes need the master token over loopback"))
		return
	}
	store, ok := a.adminDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	hash, err := store.AdminPasswordHash(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if hash != "" {
		writeErrCode(w, http.StatusConflict, "already_set", errors.New("the administrator password is already set: sign in, or personad hub admin reset-password"))
		return
	}
	code, expires := a.NewSetupCode()
	a.logf("admin: a new first-run setup code was printed by personad hub admin setup-code")
	writeJSON(w, map[string]any{"code": code, "expires_at": expires.UTC()})
}
