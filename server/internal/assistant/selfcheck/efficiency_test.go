package selfcheck

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestIsValidPRURLAndContainsPRURL(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"github_pull", "https://github.com/nwverse/persona/pull/42", true},
		{"github_pull_files", "https://github.com/nwverse/persona/pull/42/files", true},
		{"github_pull_commit_sha", "https://github.com/nwverse/persona/pull/42/commits/abcdef123456", true},
		{"github_pull_check_id", "https://github.com/nwverse/persona/pull/42/checks/987654", true},
		{"github_pull_query_and_punct", "https://github.com/nwverse/persona/pull/42?w=1).", true},
		{"github_pull_cjk_punct", "https://github.com/nwverse/persona/pull/99\u3002", true},
		{"gitlab_dash_mr", "https://gitlab.example.com/group/sub/project/-/merge_requests/108", true},
		{"gitlab_dash_mr_diffs", "https://gitlab.example.com/group/project/-/merge_requests/108/diffs", true},
		{"gitlab_plain_mr", "https://git.example.com/org/repo/merge_requests/17", true},
		{"gitea_pulls", "https://gitea.example.com/org/repo/pulls/7", true},
		{"bitbucket_pull_requests", "https://bitbucket.example.com/org/repo/pull-requests/15", true},
		{"reject_github_issue", "https://github.com/nwverse/persona/issues/42", false},
		{"reject_zero_number", "https://github.com/nwverse/persona/pull/0", false},
		{"reject_non_numeric", "https://github.com/nwverse/persona/pull/abc", false},
		{"reject_missing_owner_repo", "https://example.com/pull/42", false},
		{"reject_bare_relative", "pull/42", false},
		{"reject_unknown_subpath", "https://git.example.com/org/repo/pull/42/arbitrary/extra", false},
		{"reject_multi_segment_files_tail", "https://github.com/org/repo/pull/42/files/arbitrary/extra", false},
		{"reject_two_segment_files_tail", "https://github.com/org/repo/pull/42/files/extra", false},
		{"reject_bad_commit_sha", "https://github.com/org/repo/pull/42/commits/not-a-sha", false},
		{"reject_bad_check_id", "https://github.com/org/repo/pull/42/checks/not-a-number", false},
		{"reject_non_http_scheme", "ftp://github.com/org/repo/pull/42", false},
		{"reject_empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsValidPRURL(tc.raw); got != tc.want {
				t.Fatalf("IsValidPRURL(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	if !ContainsPRURL("Shipped fix in https://github.com/org/app/pull/123, ready.") {
		t.Fatal("ContainsPRURL missed valid PR URL in prose")
	}
	for _, cjkCase := range []string{
		"\u5df2\u5408\u5165 https://github.com/org/repo/pull/42\uff0c\u5df2\u5b8c\u6210\u56de\u5f52\u6d4b\u8bd5",
		"\uff08https://github.com/org/repo/pull/42\uff09\u5df2\u9a8c\u8bc1",
		"https://github.com/org/repo/pull/42\u3002\u6b21\u306e\u30bf\u30b9\u30af\u3078",
	} {
		if !ContainsPRURL(cjkCase) {
			t.Fatalf("ContainsPRURL missed CJK mid-sentence PR URL: %q", cjkCase)
		}
	}
	if ContainsPRURL("Tracked in https://github.com/org/app/issues/123 and pull/456") {
		t.Fatal("ContainsPRURL matched non-PR issue or bare text")
	}
}

func TestComputeEfficiencyWindowingDedupAutoReviewAndZeroSafety(t *testing.T) {
	until := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	win24h := until.Add(-24 * time.Hour)
	win7d := until.Add(-7 * 24 * time.Hour)

	samples := []TodoSample{
		// 1. Completed in 24h with structured PRURL + incidental MR in notes -> structured PR wins (1 unique PR).
		NewTodoSample(false).
			WithCompleted(until.Add(-2*time.Hour)).
			WithURLs("https://github.com/org/repo/pull/10").
			WithTexts("Follow-up https://gitlab.example.com/org/repo/-/merge_requests/11").
			WithAutoReview(until.Add(-3*time.Hour), false, assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeClean, 0),
		// 2. Completed at exact win24hStart (INCLUDED in 24h and 7d), issue URL only (NOT a PR deliverable).
		NewTodoSample(false).
			WithCompleted(win24h).
			WithTexts("Closed https://github.com/org/repo/issues/99").
			WithAutoReview(win24h, false, assistantwire.AutoReviewRunStateBlocking, assistantwire.AutoReviewOutcomeBlocking, 2),
		// 3. Completed in 7d (outside 24h) at exact win7dStart (INCLUDED in 7d) with known stored PR link.
		NewTodoSample(false).
			WithCompleted(win7d).
			WithKnownPR(true).
			WithAutoReview(win7d, false, assistantwire.AutoReviewRunStateClean, "", 0),
		// 4. Completed in 7d (3d ago) with prose GitLab MR URL; review failed (permission blocked).
		NewTodoSample(false).
			WithCompleted(until.Add(-72*time.Hour)).
			WithTexts("Merged https://git.example.com/team/app/merge_requests/55").
			WithAutoReview(until.Add(-70*time.Hour), false, assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomePermissionBlocked, 0),
		// 5. Completed at exact until -> EXCLUDED by half-open [start, until)!
		NewTodoSample(false).
			WithCompleted(until).
			WithURLs("https://github.com/org/repo/pull/77").
			WithAutoReview(until, false, assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeClean, 0),
		// 6. Completed before win7dStart -> EXCLUDED.
		NewTodoSample(false).
			WithCompleted(win7d.Add(-time.Second)).
			WithURLs("https://github.com/org/repo/pull/78").
			WithAutoReview(win7d.Add(-time.Second), false, assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeClean, 0),
		// 7. ProbeDir todo -> EXCLUDED from both completed todos and auto-reviews.
		NewTodoSample(true).
			WithCompleted(until.Add(-1*time.Hour)).
			WithURLs("https://github.com/org/repo/pull/79").
			WithAutoReview(until.Add(-1*time.Hour), false, assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeClean, 0),
		// 8. Open todo with probeDir auto-review -> EXCLUDED from auto-review counts.
		NewTodoSample(false).
			WithAutoReview(until.Add(-1*time.Hour), true, assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, 0),
		// 9. Open todo with in-progress / skipped / cancelled auto-reviews -> NOT counted as terminal clean/blocking/failed.
		NewTodoSample(false).
			WithAutoReview(until.Add(-30*time.Minute), false, assistantwire.AutoReviewRunStateRunning, "", 0),
		NewTodoSample(false).
			WithAutoReview(until.Add(-40*time.Minute), false, assistantwire.AutoReviewRunStateSkipped, assistantwire.AutoReviewOutcomeSkipped, 0),
		NewTodoSample(false).
			WithAutoReview(until.Add(-50*time.Minute), false, assistantwire.AutoReviewRunStateCancelled, assistantwire.AutoReviewOutcomeCancelled, 0),
		// 10. Open todo with fallback StartedAt timestamp (no EndedAt) and Outcome-only failed timeout.
		NewTodoSample(false).
			WithAutoReview(until.Add(-4*time.Hour), false, "", assistantwire.AutoReviewOutcomeTimedOut, 0),
		// 11. Open todo with clean state + blocking > 0 -> counted as blocking defensively.
		NewTodoSample(false).
			WithAutoReview(until.Add(-5*time.Hour), false, assistantwire.AutoReviewRunStateClean, "", 1),
	}

	eff := ComputeEfficiency(samples, win7d, win24h, until, 4_000_000, false)
	if eff.Unknown {
		t.Fatalf("expected Unknown=false, got %+v", eff)
	}
	if eff.TodosCompleted24h != 2 || eff.TodosCompleted7d != 4 {
		t.Fatalf("completed = (%d, %d), want (2, 4)", eff.TodosCompleted24h, eff.TodosCompleted7d)
	}
	if eff.PRDeliverables24h != 1 || eff.PRDeliverables7d != 3 {
		t.Fatalf("pr deliverables = (%d, %d), want (1, 3)", eff.PRDeliverables24h, eff.PRDeliverables7d)
	}
	if eff.UniquePRDeliverables24h != 1 || eff.UniquePRDeliverables7d != 3 {
		t.Fatalf("unique pr deliverables = (%d, %d), want (1, 3)", eff.UniquePRDeliverables24h, eff.UniquePRDeliverables7d)
	}
	if eff.AutoReviewClean7d != 2 || eff.AutoReviewBlocking7d != 2 || eff.AutoReviewFailed7d != 2 {
		t.Fatalf("auto reviews = clean:%d blocking:%d failed:%d, want 2/2/2",
			eff.AutoReviewClean7d, eff.AutoReviewBlocking7d, eff.AutoReviewFailed7d)
	}
	if math.Abs(eff.AutoReviewCleanRate7d-0.5) > 1e-9 {
		t.Fatalf("clean rate = %v, want 0.5", eff.AutoReviewCleanRate7d)
	}
	if eff.AutoReviewEffectivePassRate7d == nil || math.Abs(*eff.AutoReviewEffectivePassRate7d-1.0/3.0) > 1e-9 {
		t.Fatalf("effective pass rate = %v, want 1/3", eff.AutoReviewEffectivePassRate7d)
	}
	if eff.AutoReviewCoverage7d == nil || math.Abs(*eff.AutoReviewCoverage7d-2.0/3.0) > 1e-9 {
		t.Fatalf("coverage = %v, want 2/3", eff.AutoReviewCoverage7d)
	}
	if eff.TokensPerCompletedTodo7d != 1_000_000 {
		t.Fatalf("tokens/todo = %d, want 1000000", eff.TokensPerCompletedTodo7d)
	}

	// UsageUnknown MUST force TokensPerCompletedTodo7d == 0 even when TotalTokens7d > 0.
	effUnknownUsage := ComputeEfficiency(samples, win7d, win24h, until, 4_000_000, true)
	if effUnknownUsage.TokensPerCompletedTodo7d != 0 {
		t.Fatalf("expected tokens/todo = 0 when usageUnknown=true, got %d", effUnknownUsage.TokensPerCompletedTodo7d)
	}

	// Zero-denominator safety: empty samples -> strictly 0 rate & 0 tokens/todo, finite JSON.
	empty := ComputeEfficiency(nil, win7d, win24h, until, 500_000, false)
	if empty.AutoReviewCleanRate7d != 0 || empty.TokensPerCompletedTodo7d != 0 ||
		empty.AutoReviewEffectivePassRate7d != nil || empty.AutoReviewCoverage7d != nil {
		t.Fatalf("expected zeros and nil optional rates on empty samples, got %+v", empty)
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty efficiency: %v", err)
	}
	if strings.Contains(string(raw), "NaN") || strings.Contains(string(raw), "Inf") {
		t.Fatalf("non-finite JSON output: %s", raw)
	}
	if HasEfficiencySignal(empty) || HasEfficiencyDisplay(empty) {
		t.Fatalf("empty efficiency should have no signal/display: %+v", empty)
	}
	unknownEff := &assistantwire.SelfCheckEfficiency{Unknown: true}
	if !HasEfficiencySignal(unknownEff) || HasEfficiencyDisplay(unknownEff) {
		t.Fatalf("unknown efficiency should signal true and display false")
	}
}

func TestFormatCompactTokens(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{-5, "0"},
		{0, "0"},
		{950, "950"},
		{1_000, "1K"},
		{12_500, "12.5K"},
		{1_000_000, "1M"},
		{2_340_000, "2.3M"},
		{3_400_000_000, "3.4B"},
	}
	for _, tc := range cases {
		if got := FormatCompactTokens(tc.in); got != tc.want {
			t.Errorf("FormatCompactTokens(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizePRURLAndExtractPRURLs(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		want   string
		wantOK bool
	}{
		{"host_case_and_repo_case", "HTTPS://GitHub.COM/Org/Repo/pull/42/", "https://github.com/org/repo/pull/42", true},
		{"www_github", "https://www.github.com/Org/Repo/pull/42", "https://github.com/org/repo/pull/42", true},
		{"http_to_https", "http://github.com/org/repo/pull/42", "https://github.com/org/repo/pull/42", true},
		{"http_default_port_80", "http://github.com:80/org/repo/pull/42", "https://github.com/org/repo/pull/42", true},
		{"https_default_port_443", "https://github.com:443/org/repo/pull/42", "https://github.com/org/repo/pull/42", true},
		{"http_custom_port_kept", "http://git.example.com:8080/Org/Repo/merge_requests/12", "http://git.example.com:8080/org/repo/-/merge_requests/12", true},
		{"query_and_fragment", "https://github.com/org/repo/pull/42?w=1#discussion_r9", "https://github.com/org/repo/pull/42", true},
		{"subpath_files", "https://github.com/org/repo/pull/42/files", "https://github.com/org/repo/pull/42", true},
		{"subpath_commits_sha", "https://github.com/org/repo/pull/42/commits/abcdef123456", "https://github.com/org/repo/pull/42", true},
		{"subpath_checks_id", "https://github.com/org/repo/pull/42/checks/12345", "https://github.com/org/repo/pull/42", true},
		{"angle_wrappers", "<https://github.com/org/repo/pull/42>", "https://github.com/org/repo/pull/42", true},
		{"paren_and_dot", "(https://github.com/org/repo/pull/42).", "https://github.com/org/repo/pull/42", true},
		{"backticks", "`https://github.com/org/repo/pull/42`", "https://github.com/org/repo/pull/42", true},
		{"cjk_wrappers", "\uff08https://github.com/org/repo/pull/42\uff09\u3002", "https://github.com/org/repo/pull/42", true},
		{"gitlab_plain_to_dash", "https://www.gitlab.com/Team/App/merge_requests/12", "https://gitlab.com/team/app/-/merge_requests/12", true},
		{"gitlab_dash_diffs", "https://gitlab.com/Team/App/-/merge_requests/12/diffs", "https://gitlab.com/team/app/-/merge_requests/12", true},
		{"gitlab_nested_custom_host", "https://gitlab.example.com/Group/Sub/App/merge_requests/77", "https://gitlab.example.com/group/sub/app/-/merge_requests/77", true},
		{"gitea_pulls", "https://gitea.example.com/Org/Repo/pulls/7", "https://gitea.example.com/org/repo/pulls/7", true},
		{"bitbucket_pull_requests", "https://bitbucket.example.com/Org/Repo/pull-requests/15", "https://bitbucket.example.com/org/repo/pull-requests/15", true},
		{"api_github_pulls", "https://api.github.com/repos/Org/Repo/pulls/42", "https://github.com/org/repo/pull/42", true},
		{"api_github_pulls_files", "http://api.github.com/repos/Org/Repo/pulls/42/files", "https://github.com/org/repo/pull/42", true},
		{"reject_api_github_non_repos", "https://api.github.com/org/repo/pull/42", "", false},
		{"reject_api_github_files_extra", "https://api.github.com/repos/org/repo/pulls/42/files/extra", "", false},
		{"reject_files_extra", "https://github.com/org/repo/pull/42/files/extra", "", false},
		{"reject_issue", "https://github.com/org/repo/issues/42", "", false},
		{"reject_ftp", "ftp://github.com/org/repo/pull/42", "", false},
		{"reject_zero", "https://github.com/org/repo/pull/0", "", false},
		{"reject_userinfo", "https://user:pass@example.com/org/repo/pull/42", "", false},
		{"reject_user_only", "https://user@example.com/org/repo/pull/42", "", false},
		{"reject_encoded_slash_upper", "https://github.com/org/repo/pull%2F42", "", false},
		{"reject_encoded_slash_lower", "https://github.com/a%2fb/repo/pull/42", "", false},
		{"reject_encoded_backslash", "https://github.com/org/repo%5Cpull/42", "", false},
		{"reject_encoded_space", "https://github.com/org%20x/repo/pull/42", "", false},
		{"reject_encoded_control", "https://github.com/org/repo/pull/42%0a", "", false},
		{"reject_dot_segment", "https://github.com/org/./repo/pull/42", "", false},
		{"reject_dotdot_segment", "https://github.com/org/../repo/pull/42", "", false},
		{"reject_double_slash", "https://github.com/org//repo/pull/42", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := NormalizePRURL(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("NormalizePRURL(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
			}
		})
	}

	got := ExtractPRURLs(
		[]string{
			"http://www.github.com:80/Org/Repo/pull/42/files?w=1",
			"https://github.com/org/repo/pull/42#top",
			"https://github.com/org/repo/pull/42/files/extra",
		},
		[]string{
			"See (https://gitlab.example.com/Team/App/merge_requests/12) and https://github.com/org/repo/pull/42.",
			"And diff https://gitlab.example.com/team/app/-/merge_requests/12/diffs plus https://github.com/org/repo/issues/9.",
		},
	)
	want := []string{
		"https://github.com/org/repo/pull/42",
		"https://gitlab.example.com/team/app/-/merge_requests/12",
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ExtractPRURLs = %v, want %v", got, want)
	}
}

func TestComputeEfficiencyUniquePRsEffectivePassRateAndCoverage(t *testing.T) {
	until := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	win24h := until.Add(-24 * time.Hour)
	win7d := until.Add(-7 * 24 * time.Hour)

	t.Run("duplicate PR across 3 todos deduplicates to 1 unique PR", func(t *testing.T) {
		samples := []TodoSample{
			NewTodoSample(false).WithCompleted(until.Add(-1 * time.Hour)).WithURLs("https://github.com/org/repo/pull/42"),
			NewTodoSample(false).WithCompleted(until.Add(-2 * time.Hour)).WithURLs("http://www.github.com/Org/Repo/pull/42/files?w=1"),
			NewTodoSample(false).WithCompleted(until.Add(-48 * time.Hour)).WithTexts("https://github.com/org/repo/pull/42#discussion"),
		}
		eff := ComputeEfficiency(samples, win7d, win24h, until, 0, false)
		if eff.PRDeliverables24h != 2 || eff.PRDeliverables7d != 3 {
			t.Fatalf("legacy PRDeliverables = (%d, %d), want (2, 3)", eff.PRDeliverables24h, eff.PRDeliverables7d)
		}
		if eff.UniquePRDeliverables24h != 1 || eff.UniquePRDeliverables7d != 1 {
			t.Fatalf("unique PRDeliverables = (%d, %d), want (1, 1)", eff.UniquePRDeliverables24h, eff.UniquePRDeliverables7d)
		}
		if eff.AutoReviewCoverage7d == nil || *eff.AutoReviewCoverage7d != 0 {
			t.Fatalf("coverage = %v, want explicit 0.0", eff.AutoReviewCoverage7d)
		}
	})

	t.Run("multi-PR single todo counts 1 legacy deliverable and 2 unique PRs", func(t *testing.T) {
		samples := []TodoSample{
			NewTodoSample(false).WithCompleted(until.Add(-1*time.Hour)).
				WithURLs("https://github.com/org/repo/pull/10", "https://github.com/org/repo/pull/11"),
		}
		eff := ComputeEfficiency(samples, win7d, win24h, until, 0, false)
		if eff.PRDeliverables24h != 1 || eff.PRDeliverables7d != 1 || eff.UniquePRDeliverables24h != 2 || eff.UniquePRDeliverables7d != 2 {
			t.Fatalf("unexpected deliverables: %+v", eff)
		}
	})

	t.Run("zero clean and 3 failed yields explicit 0.0 effective pass rate serialized in JSON", func(t *testing.T) {
		samples := []TodoSample{
			NewTodoSample(false).WithAutoReview(until.Add(-1*time.Hour), false, assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, 0),
			NewTodoSample(false).WithAutoReview(until.Add(-2*time.Hour), false, assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeFailed, 0),
			NewTodoSample(false).WithAutoReview(until.Add(-3*time.Hour), false, assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeUnavailable, 0),
		}
		eff := ComputeEfficiency(samples, win7d, win24h, until, 0, false)
		if eff.AutoReviewEffectivePassRate7d == nil || *eff.AutoReviewEffectivePassRate7d != 0 {
			t.Fatalf("effective pass rate = %v, want explicit 0.0", eff.AutoReviewEffectivePassRate7d)
		}
		if eff.AutoReviewCoverage7d != nil {
			t.Fatalf("coverage with 0 PRs = %v, want nil", eff.AutoReviewCoverage7d)
		}
		raw, err := json.Marshal(eff)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"auto_review_effective_pass_rate_7d":0`) {
			t.Fatalf("expected explicit 0 in JSON, got %s", raw)
		}
		if strings.Contains(string(raw), `"auto_review_coverage_7d"`) {
			t.Fatalf("expected nil coverage omitted in JSON, got %s", raw)
		}
	})

	t.Run("unit-aligned coverage credits open sibling review and excludes failed skipped probe", func(t *testing.T) {
		samples := []TodoSample{
			// PR 1: completed with failed review, but covered by open sibling todo with clean review below.
			NewTodoSample(false).WithCompleted(until.Add(-2*time.Hour)).
				WithURLs("https://github.com/org/repo/pull/1").
				WithAutoReview(until.Add(-3*time.Hour), false, assistantwire.AutoReviewRunStateFailed, "", 0),
			// Open sibling todo reviewing PR 1 cleanly in 7d -> covers PR 1!
			NewTodoSample(false).
				WithURLs("HTTP://WWW.GITHUB.COM/Org/Repo/pull/1/files").
				WithAutoReview(until.Add(-1*time.Hour), false, assistantwire.AutoReviewRunStateClean, "", 0),
			// PR 2: completed with valid review whose timestamp was slightly before win7dStart -> covered because completed in 7d!
			NewTodoSample(false).WithCompleted(until.Add(-10*time.Hour)).
				WithURLs("https://github.com/org/repo/pull/2").
				WithAutoReview(win7d.Add(-2*time.Hour), false, assistantwire.AutoReviewRunStateBlocking, "", 1),
			// PR 3: completed, only reviewed by a probe review and a skipped review -> NOT covered!
			NewTodoSample(false).WithCompleted(until.Add(-12*time.Hour)).
				WithURLs("https://github.com/org/repo/pull/3").
				WithAutoReview(until.Add(-13*time.Hour), false, assistantwire.AutoReviewRunStateSkipped, "", 0),
			NewTodoSample(false).
				WithURLs("https://github.com/org/repo/pull/3").
				WithAutoReview(until.Add(-1*time.Hour), true, assistantwire.AutoReviewRunStateClean, "", 0),
			// PR 4: completed, open sibling has running/cancelled review -> NOT covered!
			NewTodoSample(false).WithCompleted(until.Add(-14 * time.Hour)).
				WithURLs("https://github.com/org/repo/pull/4"),
			NewTodoSample(false).
				WithURLs("https://github.com/org/repo/pull/4").
				WithAutoReview(until.Add(-1*time.Hour), false, assistantwire.AutoReviewRunStateRunning, "", 0),
			NewTodoSample(false).
				WithURLs("https://github.com/org/repo/pull/4").
				WithAutoReview(until.Add(-1*time.Hour), false, assistantwire.AutoReviewRunStateCancelled, "", 0),
			// Extra open sibling reviewed PR 99 (not completed in 7d) -> must NOT push coverage above 1.0 or add to denominator!
			NewTodoSample(false).
				WithURLs("https://github.com/org/repo/pull/99").
				WithAutoReview(until.Add(-1*time.Hour), false, assistantwire.AutoReviewRunStateClean, "", 0),
		}
		eff := ComputeEfficiency(samples, win7d, win24h, until, 0, false)
		if eff.UniquePRDeliverables7d != 4 {
			t.Fatalf("UniquePRDeliverables7d = %d, want 4", eff.UniquePRDeliverables7d)
		}
		if eff.AutoReviewCoverage7d == nil || math.Abs(*eff.AutoReviewCoverage7d-0.5) > 1e-9 {
			t.Fatalf("AutoReviewCoverage7d = %v, want 0.5 (2/4)", eff.AutoReviewCoverage7d)
		}
		// Ensure HasEfficiencyDisplay triggers on UniquePRDeliverables alone.
		if !HasEfficiencyDisplay(&assistantwire.SelfCheckEfficiency{UniquePRDeliverables7d: 1}) {
			t.Fatal("expected HasEfficiencyDisplay true for UniquePRDeliverables7d > 0")
		}
	})

	t.Run("reference exclusions and structured vs free-text separation prevent false coverage", func(t *testing.T) {
		samples := []TodoSample{
			// Completed todo with only a reference PR repeated in Notes/DoneReason -> NOT counted as deliverable.
			NewTodoSample(false).WithCompleted(until.Add(-1*time.Hour)).
				WithExcludedURLs("https://github.com/org/repo/pull/500").
				WithTexts("Inspired by https://github.com/org/repo/pull/500/files").
				WithAutoReview(until.Add(-1*time.Hour), false, assistantwire.AutoReviewRunStateClean, "", 0),
			// Completed todo with structured primary PR #10 and incidental PR #20 in Notes -> only #10 counted and covered.
			NewTodoSample(false).WithCompleted(until.Add(-2*time.Hour)).
				WithURLs("https://github.com/org/repo/pull/10").
				WithTexts("Related to https://github.com/org/repo/pull/20").
				WithAutoReview(until.Add(-2*time.Hour), false, assistantwire.AutoReviewRunStateClean, "", 0),
			// Completed text-only todo delivering PR #20 (with failed review) + reference PR #500 -> only #20 counted (uncovered).
			NewTodoSample(false).WithCompleted(until.Add(-3*time.Hour)).
				WithExcludedURLs("https://github.com/org/repo/pull/500").
				WithTexts("Shipped https://github.com/org/repo/pull/20 (ref https://github.com/org/repo/pull/500)").
				WithAutoReview(until.Add(-3*time.Hour), false, assistantwire.AutoReviewRunStateFailed, "", 0),
			// Unlinked open todo with clean review casually mentioning PR #20 in Notes -> MUST NOT cover PR #20!
			NewTodoSample(false).
				WithTexts("Checked https://github.com/org/repo/pull/20 while investigating").
				WithAutoReview(until.Add(-1*time.Hour), false, assistantwire.AutoReviewRunStateClean, "", 0),
		}
		eff := ComputeEfficiency(samples, win7d, win24h, until, 0, false)
		if eff.PRDeliverables7d != 2 || eff.UniquePRDeliverables7d != 2 {
			t.Fatalf("deliverables = (legacy:%d, unique:%d), want (2, 2)", eff.PRDeliverables7d, eff.UniquePRDeliverables7d)
		}
		if eff.AutoReviewCoverage7d == nil || math.Abs(*eff.AutoReviewCoverage7d-0.5) > 1e-9 {
			t.Fatalf("coverage = %v, want 0.5 (only PR #10 covered, PR #20 uncovered)", eff.AutoReviewCoverage7d)
		}
	})
}
