package deliveryverify

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var errAuthMissingRework = errors.New("cannot send task back for Agent rework solely because GitHub authentication is unavailable; restore Hub GitHub authentication and re-verify the PR instead")

// HasPRReadFailure reports whether report contains an unverified PR or commit-PR read failure that can be
// re-checked once code-host authentication recovers.
func HasPRReadFailure(report *assistantwire.DeliveryVerification) bool {
	if report == nil {
		return false
	}
	for _, check := range report.Checks {
		if check.Status != assistantwire.DeliveryUnverified {
			continue
		}
		switch check.Kind {
		case assistantwire.DeliveryCheckPR:
			if check.Reason == "pr_read_failed" || check.Reason == repository.PRFollowupReasonHostNotConnected {
				return true
			}
		case assistantwire.DeliveryCheckCommit:
			if check.Reason == "commit_pr_read_failed" {
				return true
			}
		}
	}
	return false
}

// IsAuthBlockedPRReadFailure reports whether report failed PR reading due to missing host authentication and has
// no delivery mismatch findings that require Agent rework.
func IsAuthBlockedPRReadFailure(report *assistantwire.DeliveryVerification) bool {
	if report == nil {
		return false
	}
	authBlocked := false
	for _, check := range report.Checks {
		if check.Status == assistantwire.DeliveryMismatch {
			return false
		}
		if check.Kind == assistantwire.DeliveryCheckPR && check.Status == assistantwire.DeliveryUnverified && isGitHubPRCheck(check) {
			if check.Reason == repository.PRFollowupReasonHostNotConnected ||
				check.Reason == "pr_read_failed" && isAuthFailureText(check.Summary) {
				authBlocked = true
			}
		}
	}
	return authBlocked
}

// FreshForAuth reports whether report is still reusable for binding. Once GitHub authentication is ready,
// cached pr_read_failed reports are treated as stale so recovery re-verifies PR state live.
func FreshForAuth(report *assistantwire.DeliveryVerification, binding string, githubAuthReady func() bool) bool {
	if !Fresh(report, binding) {
		return false
	}
	if HasPRReadFailure(report) && githubAuthReady != nil && githubAuthReady() {
		return false
	}
	return true
}

// SelectReviewBindingForAuth returns a reusable cached report when FreshForAuth holds, otherwise the binding to recompute.
func SelectReviewBindingForAuth(existing *assistantwire.DeliveryVerification, reviewKey, reportBind string, reviewPending bool, githubAuthReady func() bool) (*assistantwire.DeliveryVerification, string) {
	reviewBind := ReviewBinding(reviewKey)
	if FreshForAuth(existing, reviewBind, githubAuthReady) {
		return existing, reviewBind
	}
	if FreshForAuth(existing, reportBind, githubAuthReady) {
		return existing, reportBind
	}
	if !reviewPending && reportBind != "" {
		return nil, reportBind
	}
	return nil, reviewBind
}

// CanRecoverPendingReviewMerge reports whether a pending_review task whose PR was previously unreadable should wake
// its supervisor once the PR is observed merged after authentication recovers.
func CanRecoverPendingReviewMerge(report *assistantwire.DeliveryVerification) bool {
	return HasPRReadFailure(report)
}

// SuppressAuthBlockedReviewWake reports whether periodic pending_review wakes should be suppressed while
// authentication remains unavailable for a task blocked solely by an auth PR-read failure.
func SuppressAuthBlockedReviewWake(report *assistantwire.DeliveryVerification, githubAuthReady func() bool) bool {
	if !IsAuthBlockedPRReadFailure(report) {
		return false
	}
	return githubAuthReady == nil || !githubAuthReady()
}

// AuthMissingReworkError blocks sending a task back for Agent rework when the task is blocked solely by missing
// GitHub authentication and every cited rework reason only reflects that verification/authentication gap.
func AuthMissingReworkError(report *assistantwire.DeliveryVerification, githubAuthReady func() bool, note string, checks []assistantwire.ReviewCheck) error {
	if !IsAuthBlockedPRReadFailure(report) {
		return nil
	}
	if githubAuthReady != nil && githubAuthReady() {
		return nil
	}
	var reasons []string
	if trimmed := strings.TrimSpace(note); trimmed != "" {
		reasons = append(reasons, trimmed)
	}
	for _, c := range checks {
		if c.Met {
			continue
		}
		if ev := strings.TrimSpace(c.Evidence); ev != "" {
			reasons = append(reasons, ev)
		} else if crit := strings.TrimSpace(c.Criterion); crit != "" {
			reasons = append(reasons, crit)
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	for _, r := range reasons {
		if !isAuthVerificationReworkText(r) {
			return nil
		}
	}
	return errAuthMissingRework
}

func isGitHubPRCheck(check assistantwire.DeliveryCheck) bool {
	raw := check.URL
	if raw == "" {
		raw = check.Subject
	}
	host, ok := repository.RemoteHost(raw)
	return ok && host == "github.com"
}

func isAuthFailureText(s string) bool {
	lower := strings.ToLower(s)
	for _, needle := range []string{
		"github authentication unavailable",
		"authenticated github cli unavailable",
		"no anonymous fallback",
		"not the official github cli",
		"configured github cli path",
		"not_signed_in",
		"token_file",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func isAuthVerificationReworkText(s string) bool {
	matched := false
	for _, clause := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return r == ';' || r == ':' }) {
		clause = strings.TrimSpace(clause)
		if clause == "" {
			continue
		}
		if !isAuthVerificationClause(clause) {
			return false
		}
		matched = true
	}
	return matched
}

func isAuthVerificationClause(clause string) bool {
	for _, exact := range []string{
		"github authentication unavailable",
		"authenticated github cli unavailable",
		"no anonymous fallback",
		"not the official github cli",
		"configured github cli path",
		"not_signed_in",
		"token_file",
		"pr_read_failed",
		"commit_pr_read_failed",
		"delivery_host_unavailable",
		"host_not_connected",
		"github auth",
		"github auth missing",
		"gh auth",
		"gh auth missing",
		"delivery status temporarily cannot be verified",
		"cannot verify pr",
		"unable to verify pr",
		"cannot read pr",
	} {
		if clause == exact {
			return true
		}
	}
	for _, code := range []string{"pr_read_failed", "commit_pr_read_failed"} {
		for _, suffix := range []string{" cannot verify pr", " cannot verify pr merge status", " unable to verify pr", " cannot read pr"} {
			if clause == code+suffix {
				return true
			}
		}
	}
	return false
}
