package larkauth

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The host can persist diagnostics. Never quote a response body or arbitrary
// description, which can echo a credential submitted with the request.
func oauthDiagnostic(code string) string {
	switch code {
	case "invalid_grant", "invalid_scope", "invalid_client", "invalid_request",
		"unsupported_grant_type", "unauthorized_client", "access_denied", "expired_token":
		return code
	}
	return ""
}

// oauthDiagnosticWithCode combines an allowlisted OAuth error slug with the platform's
// numeric error code (when non-zero) without quoting any free-form provider text.
func oauthDiagnosticWithCode(oauthErr string, platformCode int) string {
	msg := oauthDiagnostic(oauthErr)
	if msg == "" {
		return ""
	}
	if platformCode != 0 {
		return fmt.Sprintf("%s (code %d)", msg, platformCode)
	}
	return msg
}

// FormatErrorDetail formats a redacted sync error detail string while preserving any
// non-zero platform error code for troubleshooting without duplicating it.
func FormatErrorDetail(kind string, code int, msg string) string {
	msg = strings.TrimSpace(msg)
	if code != 0 {
		tag := "code " + strconv.Itoa(code)
		if !strings.Contains(msg, tag) {
			if msg == "" {
				msg = tag
			} else {
				msg += " (" + tag + ")"
			}
		}
	}
	return strings.TrimSpace(kind + ": " + msg)
}

// PreserveReauthError keeps a previously recorded re-authorization diagnostic when a
// subsequent run ends with context cancellation rather than a fresh authentication error.
func PreserveReauthError(prevErr, nextErr string, runErr error) string {
	if prevErr != "" && (errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded)) {
		return prevErr
	}
	return nextErr
}
