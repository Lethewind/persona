package turnerr_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/turnerr"
)

func TestModelRetryNoAccountAndOverloaded(t *testing.T) {
	noAccountCases := []string{
		"API Error: 503 no_account",
		`API Error: 503 {"error":{"code":"no_account","message":"no eligible upstream account"}}`,
		"API Error: 503 no eligible upstream account is currently available",
		"API Error: Request rejected (429): no eligible upstream account",
		"upstream attempt budget is exhausted",
	}
	for _, tc := range noAccountCases {
		if !modelretry.AccountExhausted(tc) {
			t.Errorf("AccountExhausted(%q) = false, want true", tc)
		}
	}

	nonNoAccount := []string{
		"API Error: 429 Too Many Requests",
		"HTTP 503: No capacity available for model",
		"custom_no_account_metric",
	}
	for _, tc := range nonNoAccount {
		if modelretry.AccountExhausted(tc) {
			t.Errorf("AccountExhausted(%q) = true, want false", tc)
		}
	}

	overloadedCases := []string{
		"API Error: 529 Overloaded",
		`API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		"HTTP 529: Overloaded",
		"status=529",
		`{"status":529}`,
		"upstream overloaded, please retry",
		"service overloaded",
		"capacity overloaded",
		"The server is overloaded",
		"The model is currently overloaded",
	}
	for _, tc := range overloadedCases {
		if !modelretry.Overloaded(tc) {
			t.Errorf("Overloaded(%q) = false, want true", tc)
		}
	}

	nonOverloaded := []string{
		"HTTP 503: No capacity available for model",
		"API Error: 503 no_account",
		"API Error: 401 unauthorized",
		"You've hit your session limit · resets 5pm (UTC)",
		"/tmp/job-529/log.txt",
		"runner.go:529 panic",
		"12:04:05.529 info",
		"lark:f1:529 failed",
		"status 529.0 ms",
	}
	for _, tc := range nonOverloaded {
		if modelretry.Overloaded(tc) {
			t.Errorf("Overloaded(%q) = true, want false", tc)
		}
	}

	for _, falseRate := range []string{
		"dial tcp 127.0.0.1:429: connection refused",
		"session s-429-dead failed",
		"/tmp/run-429/out.log",
		"runner.go:429 error",
		"12:04:05.429 timeout",
		"lark:f1:429",
	} {
		if modelretry.RateLimited(falseRate) {
			t.Errorf("RateLimited(%q) = true, want false", falseRate)
		}
	}
	for _, trueRate := range []string{
		"API Error: 429 Too Many Requests",
		"Request rejected (429)",
		`{"code":429,"error":"rate_limit_error"}`,
		"status=429",
		"HTTP 429: throttled",
	} {
		if !modelretry.RateLimited(trueRate) {
			t.Errorf("RateLimited(%q) = false, want true", trueRate)
		}
	}
}

func TestClassifyUpstreamErrorPrecedenceAndBoundaries(t *testing.T) {
	cases := []struct {
		name string
		sess proto.Session
		want string
	}{
		{
			name: "503_no_account_token",
			sess: proto.Session{TurnError: "API Error: 503 no_account"},
			want: turnerr.UpstreamNoAccount,
		},
		{
			name: "503_no_eligible_upstream_account",
			sess: proto.Session{TurnError: "API Error: 503 no eligible upstream account"},
			want: turnerr.UpstreamNoAccount,
		},
		{
			name: "429_wrapped_no_eligible_upstream_account_beats_rate_limit",
			sess: proto.Session{
				TurnError:     "API Error: Request rejected (429): no eligible upstream account",
				TurnErrorCode: proto.TurnErrorRateLimited,
			},
			want: turnerr.UpstreamNoAccount,
		},
		{
			name: "upstream_attempt_budget_exhausted",
			sess: proto.Session{TurnError: "upstream attempt budget is exhausted"},
			want: turnerr.UpstreamNoAccount,
		},
		{
			name: "529_overloaded",
			sess: proto.Session{TurnError: "API Error: 529 Overloaded"},
			want: turnerr.UpstreamOverloaded,
		},
		{
			name: "overloaded_error_json",
			sess: proto.Session{TurnError: `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`},
			want: turnerr.UpstreamOverloaded,
		},
		{
			name: "429_rate_limit",
			sess: proto.Session{TurnError: "API Error: 429 Too Many Requests"},
			want: turnerr.UpstreamRateLimit,
		},
		{
			name: "429_rate_limit_error_json",
			sess: proto.Session{TurnError: `API Error: 429 {"type":"error","error":{"type":"rate_limit_error","message":"rate limit"}}`},
			want: turnerr.UpstreamRateLimit,
		},
		{
			name: "quota_exhausted_without_subscription_kind",
			sess: proto.Session{TurnError: "API Error: 429 quota_exhausted"},
			want: turnerr.UpstreamRateLimit,
		},
		{
			name: "subscription_usage_limit_preserved_as_non_upstream",
			sess: proto.Session{
				TurnError:     "You've hit your session limit · resets 5pm (UTC)",
				TurnErrorKind: proto.TurnErrorUsageLimit,
			},
			want: turnerr.UpstreamNone,
		},
		{
			name: "undecorated_subscription_usage_limit_preserved_as_non_upstream",
			sess: proto.Session{
				TurnError: "You've hit your session limit · resets 5pm (UTC)",
			},
			want: turnerr.UpstreamNone,
		},
		{
			name: "undecorated_agy_individual_quota_preserved_as_non_upstream",
			sess: proto.Session{
				TurnError: "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 2h30m.",
			},
			want: turnerr.UpstreamNone,
		},
		{
			name: "401_unauthorized_mentioning_rate_limit_not_upstream_rate_limit",
			sess: proto.Session{
				TurnError: "API Error: 401 unauthorized: rate_limit header missing",
			},
			want: turnerr.UpstreamNone,
		},
		{
			name: "403_forbidden_mentioning_quota_exhausted_not_upstream_rate_limit",
			sess: proto.Session{
				TurnError: "API Error: 403 forbidden: quota_exhausted",
			},
			want: turnerr.UpstreamNone,
		},
		{
			name: "400_invalid_request_mentioning_429_not_upstream_rate_limit",
			sess: proto.Session{
				TurnError: "API Error: 400 invalid_request: upstream 429 hint",
			},
			want: turnerr.UpstreamNone,
		},
		{
			name: "path_and_port_numbers_not_429_or_529",
			sess: proto.Session{
				TurnError: "failed reading /tmp/job-529/log.txt from 127.0.0.1:429 at runner.go:529 (12:04:05.529)",
			},
			want: turnerr.UpstreamNone,
		},
		{
			name: "generic_interruption_preserved_as_non_upstream",
			sess: proto.Session{
				TurnError:     "the Antigravity CLI signed in again",
				TurnErrorKind: proto.TurnErrorStopped,
			},
			want: turnerr.UpstreamNone,
		},
		{
			name: "503_no_capacity_not_conflated_with_no_account_or_529",
			sess: proto.Session{
				TurnError:     "HTTP 503: No capacity available for model",
				TurnErrorKind: proto.TurnErrorTransient,
			},
			want: turnerr.UpstreamNone,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := turnerr.ClassifySessionUpstreamError(tc.sess); got != tc.want {
				t.Fatalf("ClassifySessionUpstreamError(%+v) = %q, want %q", tc.sess, got, tc.want)
			}
		})
	}

	// Preserve existing TurnErrorCode contract for 529 Overloaded.
	if got := turnerr.TurnErrorCode("API Error: 529 Overloaded"); got != "" {
		t.Fatalf("TurnErrorCode(529 Overloaded) = %q, want empty", got)
	}
	if got := turnerr.TurnErrorCode("API Error: 503 no_account"); got != proto.TurnErrorUpstreamUnavailable {
		t.Fatalf("TurnErrorCode(503 no_account) = %q, want %q", got, proto.TurnErrorUpstreamUnavailable)
	}
}
