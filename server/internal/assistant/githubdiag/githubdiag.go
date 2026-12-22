// Package githubdiag words a failed GitHub read for the logs and the deploy check: which kind of failure it is and the
// answer's diagnostics, with secrets and addresses redacted. It also reads GitHub through an authenticated CLI
// for the assistant's deploy checks.
//
//persona:layer library
package githubdiag

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// readError is GitHub's answer to a read that failed: its status, what kind of failure it is (rate_limit, permission,
// upstream or http) and the answer's diagnostics with secrets and addresses redacted. Only allowlisted response
// metadata is retained, never request headers or the raw body.
type readError struct {
	status int
	kind   string
	detail string
}

func (e *readError) Error() string {
	return fmt.Sprintf("GitHub answered %d (%s): %s", e.status, e.kind, e.detail)
}

var diagnosticSecrets = lazyre.New(`(?i)(?:bearer\s+\S+|(?:github_pat_|gh[pousr]_)[a-z0-9_]+|https?://[^\s"<>]+|[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,})`)
var diagnosticAddresses = lazyre.New(`(?i)\b(?:(?:[0-9]{1,3}\.){3}[0-9]{1,3}|(?:[a-f0-9]{0,4}:){2,}[a-f0-9:]*)\b`)

// Diagnostic is s with the GitHub tokens in the environment, other credentials, links, mail and IP addresses redacted,
// its white space folded and its length capped, for a log line or an error.
func Diagnostic(s string) string {
	return DiagnosticWithSecret(s, "")
}

// DiagnosticWithSecret redacts an explicit token in addition to environment tokens and standard secret patterns.
func DiagnosticWithSecret(s, secret string) string {
	if secret = strings.TrimSpace(secret); secret != "" {
		s = strings.ReplaceAll(s, secret, "[redacted]")
	}
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := strings.TrimSpace(os.Getenv(name)); token != "" {
			s = strings.ReplaceAll(s, token, "[redacted]")
		}
	}
	s = diagnosticSecrets.ReplaceAllString(s, "[redacted]")
	s = diagnosticAddresses.ReplaceAllStringFunc(s, func(value string) string {
		if net.ParseIP(value) != nil {
			return "[redacted]"
		}
		return value
	})
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 512 {
		s = s[:512] + "..."
	}
	return s
}

// ResponseError is the error a failed GitHub answer stands for: its status, its kind and its diagnostic headers.
func ResponseError(resp *http.Response) error {
	return responseErrorWithSecret(resp, "")
}

func responseErrorWithSecret(resp *http.Response, secret string) error {
	var body struct {
		Message string `json:"message"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&body)
	kind := "http"
	switch {
	case resp.StatusCode == 429 || resp.StatusCode == 403 && (resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" ||
		strings.Contains(strings.ToLower(body.Message), "rate limit")):
		kind = "rate_limit"
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		kind = "permission"
	case resp.StatusCode >= 500:
		kind = "upstream"
	}
	fields := []string{"message=" + DiagnosticWithSecret(body.Message, secret)}
	for _, name := range []string{"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Used", "X-RateLimit-Reset", "X-RateLimit-Resource", "Retry-After", "X-GitHub-Request-Id"} {
		if value := resp.Header.Get(name); value != "" {
			fields = append(fields, name+"="+DiagnosticWithSecret(value, secret))
		}
	}
	return &readError{status: resp.StatusCode, kind: kind, detail: strings.Join(fields, "; ")}
}

// IsPermission says err is, or wraps, GitHub refusing the read for authorization: no evidence that GitHub is down.
func IsPermission(err error) bool {
	var e *readError
	return errors.As(err, &e) && e.kind == "permission"
}

// NewReadError is a failed read's error as ResponseError makes it, for tests that stand in for GitHub.
func NewReadError(status int, kind, detail string) error {
	return &readError{status: status, kind: kind, detail: detail}
}
