package deliveryverify_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func authBlockedReport(binding string) *assistantwire.DeliveryVerification {
	return &assistantwire.DeliveryVerification{
		SchemaVersion: 1,
		Binding:       binding,
		CheckedAt:     time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
		Checks: []assistantwire.DeliveryCheck{
			{
				Kind:    assistantwire.DeliveryCheckPR,
				URL:     prURL,
				Status:  assistantwire.DeliveryUnverified,
				Reason:  "pr_read_failed",
				Summary: "GitHub authentication unavailable: gh on PATH is not the official GitHub CLI and no environment authorization (no anonymous fallback)",
			},
		},
	}
}

func verifiedReport(binding string) *assistantwire.DeliveryVerification {
	return &assistantwire.DeliveryVerification{
		SchemaVersion: 1,
		Binding:       binding,
		CheckedAt:     time.Date(2026, 12, 16, 10, 5, 0, 0, time.UTC),
		Checks: []assistantwire.DeliveryCheck{
			{
				Kind:    assistantwire.DeliveryCheckPR,
				URL:     prURL,
				Status:  assistantwire.DeliveryVerified,
				Reason:  "pr_merged",
				PRState: assistantwire.DeliveryPRMerged,
			},
		},
	}
}

func TestPRReadFailureClassification(t *testing.T) {
	authReport := authBlockedReport("review:k1")
	if !deliveryverify.HasPRReadFailure(authReport) || !deliveryverify.IsAuthBlockedPRReadFailure(authReport) {
		t.Fatalf("expected auth-blocked pr_read_failed to match both predicates")
	}

	hostNotConnected := &assistantwire.DeliveryVerification{
		SchemaVersion: 1,
		Checks: []assistantwire.DeliveryCheck{{
			Kind:   assistantwire.DeliveryCheckPR,
			URL:    prURL,
			Status: assistantwire.DeliveryUnverified,
			Reason: repository.PRFollowupReasonHostNotConnected,
		}},
	}
	if !deliveryverify.HasPRReadFailure(hostNotConnected) || !deliveryverify.IsAuthBlockedPRReadFailure(hostNotConnected) {
		t.Fatalf("expected host_not_connected to match both predicates")
	}

	networkErrReport := &assistantwire.DeliveryVerification{
		SchemaVersion: 1,
		Checks: []assistantwire.DeliveryCheck{{
			Kind:    assistantwire.DeliveryCheckPR,
			Status:  assistantwire.DeliveryUnverified,
			Reason:  "pr_read_failed",
			Summary: "GitHub answered 503 (upstream): service unavailable",
		}},
	}
	if !deliveryverify.HasPRReadFailure(networkErrReport) {
		t.Fatal("expected network pr_read_failed to report HasPRReadFailure=true")
	}
	if deliveryverify.IsAuthBlockedPRReadFailure(networkErrReport) {
		t.Fatal("transient 503 pr_read_failed must not be classified as auth-blocked")
	}

	mixedMismatch := authBlockedReport("review:k1")
	mixedMismatch.Checks = append(mixedMismatch.Checks, assistantwire.DeliveryCheck{
		Kind:   assistantwire.DeliveryCheckGate,
		Status: assistantwire.DeliveryMismatch,
		Reason: "gate_failed",
	})
	if !deliveryverify.HasPRReadFailure(mixedMismatch) {
		t.Fatal("mixed mismatch report still has a pr_read_failed check")
	}
	if deliveryverify.IsAuthBlockedPRReadFailure(mixedMismatch) {
		t.Fatal("report with a real delivery mismatch must not be treated as purely auth-blocked")
	}

	if deliveryverify.HasPRReadFailure(verifiedReport("review:k1")) || deliveryverify.IsAuthBlockedPRReadFailure(verifiedReport("review:k1")) {
		t.Fatal("verified report must not match PR read failure predicates")
	}
}

func TestNonGitHubDisconnectDoesNotTriggerGitHubAuthSuppression(t *testing.T) {
	report := &assistantwire.DeliveryVerification{
		SchemaVersion: 1,
		Checks: []assistantwire.DeliveryCheck{{
			Kind:    assistantwire.DeliveryCheckPR,
			URL:     "https://gitlab.com/example/project/merge_requests/42",
			Status:  assistantwire.DeliveryUnverified,
			Reason:  repository.PRFollowupReasonHostNotConnected,
			Summary: "GitLab credentials are required to read this merge request.",
		}},
	}
	if deliveryverify.IsAuthBlockedPRReadFailure(report) {
		t.Fatal("a non-GitHub provider outage must not be classified as missing GitHub authentication")
	}
	if deliveryverify.SuppressAuthBlockedReviewWake(report, func() bool { return false }) {
		t.Fatal("missing GitHub authentication must not suppress a non-GitHub review wake")
	}
	if err := deliveryverify.AuthMissingReworkError(report, func() bool { return false }, "host_not_connected", nil); err != nil {
		t.Fatalf("missing GitHub authentication must not block non-GitHub rework: %v", err)
	}
}

func TestFreshForAuthInvalidatesPRReadFailureOnRecovery(t *testing.T) {
	const key = "round-1"
	bind := deliveryverify.ReviewBinding(key)
	failed := authBlockedReport(bind)
	verified := verifiedReport(bind)

	// While auth is missing, cached pr_read_failed stays reusable to avoid redundant probes.
	if !deliveryverify.FreshForAuth(failed, bind, func() bool { return false }) {
		t.Fatal("pr_read_failed should stay cached while auth is still missing")
	}
	if got, gotBind := deliveryverify.SelectReviewBindingForAuth(failed, key, "", true, func() bool { return false }); got != failed || gotBind != bind {
		t.Fatalf("SelectReviewBindingForAuth(auth missing) = (%p, %q), want (%p, %q)", got, gotBind, failed, bind)
	}

	// Once auth recovers, cached pr_read_failed becomes stale so the caller re-verifies PR state live.
	if deliveryverify.FreshForAuth(failed, bind, func() bool { return true }) {
		t.Fatal("pr_read_failed must be invalidated once GitHub auth is ready")
	}
	if got, gotBind := deliveryverify.SelectReviewBindingForAuth(failed, key, "", true, func() bool { return true }); got != nil || gotBind != bind {
		t.Fatalf("SelectReviewBindingForAuth(auth ready) = (%p, %q), want (nil, %q)", got, gotBind, bind)
	}

	// Verified reports remain cached after auth is ready.
	if !deliveryverify.FreshForAuth(verified, bind, func() bool { return true }) {
		t.Fatal("verified report must stay cached when auth is ready")
	}
	if got, _ := deliveryverify.SelectReviewBindingForAuth(verified, key, "", true, func() bool { return true }); got != verified {
		t.Fatalf("SelectReviewBindingForAuth(verified) = %p, want %p", got, verified)
	}
}

func TestRecoveryMergeWakeAndAuthBlockedWakeSuppression(t *testing.T) {
	failed := authBlockedReport("review:k1")
	verified := verifiedReport("review:k1")

	if !deliveryverify.CanRecoverPendingReviewMerge(failed) {
		t.Fatal("CanRecoverPendingReviewMerge(pr_read_failed) = false, want true")
	}
	if deliveryverify.CanRecoverPendingReviewMerge(verified) || deliveryverify.CanRecoverPendingReviewMerge(nil) {
		t.Fatal("CanRecoverPendingReviewMerge should be false for verified or nil reports")
	}

	if !deliveryverify.SuppressAuthBlockedReviewWake(failed, func() bool { return false }) {
		t.Fatal("expected review wake suppression while auth is missing")
	}
	if deliveryverify.SuppressAuthBlockedReviewWake(failed, func() bool { return true }) {
		t.Fatal("must stop suppressing review wakes once auth recovers")
	}
	if deliveryverify.SuppressAuthBlockedReviewWake(verified, func() bool { return false }) {
		t.Fatal("must not suppress wakes for non-auth-blocked reports")
	}
}

func TestAuthMissingReworkGuard(t *testing.T) {
	failed := authBlockedReport("review:k1")

	// Pure auth-missing rework must be refused while auth is unavailable.
	err := deliveryverify.AuthMissingReworkError(
		failed,
		func() bool { return false },
		"GitHub authentication unavailable; pr_read_failed cannot verify PR merge status",
		[]assistantwire.ReviewCheck{{Criterion: "PR merged", Met: false, Evidence: "pr_read_failed: GitHub auth missing"}},
	)
	if err == nil {
		t.Fatal("expected rework to be refused when only citing missing Hub GitHub auth")
	}

	// Genuine code defect rework must still be allowed even while Hub GitHub auth is missing.
	if err := deliveryverify.AuthMissingReworkError(
		failed,
		func() bool { return false },
		"Unit tests failed on edge case in parser",
		[]assistantwire.ReviewCheck{{Criterion: "Tests pass", Met: false, Evidence: "TestParserEdgeCase failed"}},
	); err != nil {
		t.Fatalf("genuine code defect rework was wrongly refused: %v", err)
	}

	// A free-form note that mixes an auth symptom with a real defect is not auth-only.
	if err := deliveryverify.AuthMissingReworkError(
		failed,
		func() bool { return false },
		"pr_read_failed; fix the null pointer crash in the parser",
		nil,
	); err != nil {
		t.Fatalf("rework with a mixed auth and code-defect note was wrongly refused: %v", err)
	}

	// Mixed auth + genuine code defect check must also be allowed.
	if err := deliveryverify.AuthMissingReworkError(
		failed,
		func() bool { return false },
		"pr_read_failed",
		[]assistantwire.ReviewCheck{{Criterion: "Fix null pointer crash", Met: false, Evidence: "panic in handler"}},
	); err != nil {
		t.Fatalf("rework with real unmet code check was wrongly refused: %v", err)
	}

	// Once GitHub auth is ready, guard does not block rework.
	if err := deliveryverify.AuthMissingReworkError(
		failed,
		func() bool { return true },
		"pr_read_failed",
		nil,
	); err != nil {
		t.Fatalf("rework was refused after auth recovered: %v", err)
	}
}
