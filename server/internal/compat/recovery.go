// Package compat holds protocol-compatibility policy shared by the hub and its clients.
//
// recovery.go is the narrow fail-closed surface an upgrade-recovering hub opens to a rejected
// client. Keeping the decisions pure and dependency-free lets the hub root package stay within
// its line budget and lets every route/code/identity combination be tested without a database.
package compat

import (
	"context"
	"strings"
)

// Compatibility rejection codes. They mirror upgrade.HubPolicy's result codes; literals keep
// this low-level package from importing internal/upgrade (which would pull the database graph).
const (
	CodeAppTooOld = "app_too_old"
	CodeHubTooOld = "hub_too_old"
)

// PlatformCLI is the command-line client platform prefix sent as "cli/<version>".
const PlatformCLI = "cli"

// ProtocolExemptRole reports credentials that run their own negotiation and are not held to the
// client protocol floor by the HTTP/hello admission checks: Persona Link, mesh peers and
// extensions. The role strings are the hub principal role identities.
func ProtocolExemptRole(role string) bool {
	switch role {
	case "link", "link_pair", "peer", "peer_pair", "extension":
		return true
	}
	return false
}

// StaticRecoveryPatterns are routes an authenticated client may reach even when its protocol is
// rejected, independent of whether the client or the hub is the older party: recovery status and
// bundle inspection/verification, Android package downloads and the update status/history/backup
// surface. The browser-login approve exception is an exact path check kept in the hub.
var StaticRecoveryPatterns = map[string]struct{}{
	"POST /api/v1/auth/tokens":                       {},
	"GET /api/v1/app/android/latest":                 {},
	"GET /api/v1/app/android/apk":                    {},
	"GET /api/v1/hub/recovery":                       {},
	"POST /api/v1/hub/recovery/bundles/{id}/inspect": {},
	"POST /api/v1/hub/recovery/bundles/{id}/verify":  {},
	"GET /api/v1/hub/update":                         {},
	"GET /api/v1/hub/update/history":                 {},
	"GET /api/v1/hub/update/backup-scope":            {},
	"GET /api/v1/hub/update/backups":                 {},
	"GET /api/v1/hub/update/backups/{id}/entries":    {},
	"POST /api/v1/hub/update/backups/{id}/apply":     {},
}

// HubUpdateRecoveryPatterns are the update lifecycle routes a newer client may drive while the
// HUB is the older party (CodeHubTooOld). Without them a hub stuck in recovery cannot be told to
// check, download, apply or cancel its own update: the deadlock this policy breaks. They are
// deliberately closed for CodeAppTooOld, because a client that is itself too old must not steer
// a hub update (one-way safety).
var HubUpdateRecoveryPatterns = map[string]struct{}{
	"POST /api/v1/hub/update/check":     {},
	"GET /api/v1/hub/update/check/{id}": {},
	"POST /api/v1/hub/update":           {},
	"POST /api/v1/hub/update/cancel":    {},
}

// SelfTokenListPattern and SelfTokenRevokePattern name the only credential routes a rejected
// device may use on its own behalf.
const (
	SelfTokenListPattern   = "GET /api/v1/auth/tokens"
	SelfTokenRevokePattern = "DELETE /api/v1/auth/tokens/{id}"
)

// IsStaticRecoveryPattern reports whether pattern is on the code-independent recovery allowlist.
func IsStaticRecoveryPattern(pattern string) bool {
	_, ok := StaticRecoveryPatterns[pattern]
	return ok
}

// RecoveryAdmit decides whether a protocol-rejected request may pass the admission gate.
//
// code is the rejection code (CodeAppTooOld/CodeHubTooOld); pattern is the ServeMux
// "METHOD /path/{id}" pattern resolved before the inner mux runs; tokenID is the {id} path
// segment; whoID is the authenticated principal's credential id (empty for the master token).
//
// The second result is true only for the self credential list: its handler must then answer with
// just the caller's own id and no other devices. Revocation is allowed solely for the caller's
// own credential; every other credential stays rejected.
func RecoveryAdmit(code, pattern, tokenID, whoID string) (allow, selfList bool) {
	// Hub update recovery is a hub-level action: the master/operator token (empty id) and the
	// CLI must be able to repair an old hub. It is gated by code (hub_too_old) only.
	if code == CodeHubTooOld && hubUpdatePattern(pattern) {
		return true, false
	}
	if whoID == "" {
		return false, false // the master token owns no device credential to self-revoke
	}
	switch {
	case pattern == SelfTokenListPattern:
		return true, true
	case pattern == SelfTokenRevokePattern:
		return tokenID != "" && tokenID == whoID, false
	}
	return false, false
}

func hubUpdatePattern(pattern string) bool {
	_, ok := HubUpdateRecoveryPatterns[pattern]
	return ok
}

// SelfTokenID returns the credential id segment of /api/v1/auth/tokens/{id}, or "" for any other
// shape. Admission runs before the inner ServeMux populates PathValue, so the single segment is
// read from the path here; query strings are excluded because callers pass URL.Path.
func SelfTokenID(path string) string {
	const prefix = "/api/v1/auth/tokens/"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	id := strings.TrimPrefix(path, prefix)
	if id == "" || strings.Contains(id, "/") {
		return ""
	}
	return id
}

// TooOldMessageKey selects the localized rejection key for a client platform. The command-line
// client is a program, not the Persona app, so it gets CLI wording instead of "update the app".
// Platforms arrive either as the normalized "cli" token or as the bounded "cli/<version>" form.
func TooOldMessageKey(code, platform string) string {
	base := strings.TrimSpace(platform)
	if slash := strings.IndexByte(base, '/'); slash >= 0 {
		base = base[:slash]
	}
	cli := strings.EqualFold(base, PlatformCLI)
	switch {
	case cli && code == CodeHubTooOld:
		return "hub-selfupdate.hub_too_old_cli"
	case cli:
		return "hub-selfupdate.app_too_old_cli"
	case code == CodeHubTooOld:
		return "hub-selfupdate.hub_too_old"
	default:
		return "hub-selfupdate.app_too_old"
	}
}

// recoverySelfListKey carries the self-only credential-list scope through the request context.
type recoverySelfListKey struct{}

// WithRecoverySelfList marks a request as a recovery-scoped GET /auth/tokens.
func WithRecoverySelfList(ctx context.Context) context.Context {
	return context.WithValue(ctx, recoverySelfListKey{}, true)
}

// RecoverySelfList reports whether the request must answer with only the caller's own credential id.
func RecoverySelfList(ctx context.Context) bool {
	yes, _ := ctx.Value(recoverySelfListKey{}).(bool)
	return yes
}
