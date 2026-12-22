package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
)

// MethodGitHubAuthStatus returns the assistant's cached read-only GitHub authentication readiness to the hub.
const MethodGitHubAuthStatus = "assistant.github_auth_status"

// GitHubAuthStatusMethod is the typed bus descriptor for MethodGitHubAuthStatus.
var GitHubAuthStatusMethod = buswire.Method[buswire.None, GitHubAuthStatus]{Name: MethodGitHubAuthStatus}

// GitHubAuthState reports whether the hub can authenticate read-only GitHub delivery checks.
type GitHubAuthState string

const (
	GitHubAuthReady   GitHubAuthState = "ready"
	GitHubAuthMissing GitHubAuthState = "missing"
	GitHubAuthError   GitHubAuthState = "error"
)

// Valid reports whether s is a known GitHub authentication readiness state.
func (s GitHubAuthState) Valid() bool {
	switch s {
	case GitHubAuthReady, GitHubAuthMissing, GitHubAuthError:
		return true
	}
	return false
}

// GitHubAuthStatus is the read-only GitHub authentication readiness projection exposed by the hub.
// It carries only non-sensitive status codes and never includes tokens, credentials, or raw paths.
type GitHubAuthStatus struct {
	State     GitHubAuthState `json:"state"`
	Reason    string          `json:"reason,omitempty"`
	CheckedAt time.Time       `json:"checked_at,omitzero"`
}
