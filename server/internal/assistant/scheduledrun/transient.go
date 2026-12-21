package scheduledrun

import (
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
)

const DefaultTransientDispatchBaseDelay = 5 * time.Second

// TransientBackoffDelay computes the bounded exponential backoff for a 1-based retry attempt.
func TransientBackoffDelay(base, maxDelay time.Duration, retryNumber int) time.Duration {
	if base <= 0 {
		base = DefaultTransientDispatchBaseDelay
	}
	if maxDelay < base {
		maxDelay = base
	}
	d := base
	for i := 1; i < retryNumber; i++ {
		if d >= maxDelay/2 {
			return maxDelay
		}
		d *= 2
	}
	return min(d, maxDelay)
}

// TransientBackoffDelayWithHint extends TransientBackoffDelay by honoring an optional positive retryAfter lower bound.
func TransientBackoffDelayWithHint(base, maxDelay time.Duration, retryNumber int, retryAfter time.Duration, jitter bool, int64n func(int64) int64) time.Duration {
	if int64n == nil {
		int64n = rand.Int64N
	}
	exp := TransientBackoffDelay(base, maxDelay, retryNumber)
	return modelretry.DelayWithHintRand(exp, exp, max(exp, maxDelay), 0, retryAfter, jitter, int64n)
}

var (
	transientPermanentStatusCodes = []string{"400", "402", "403", "404", "405", "409", "410", "413", "422", "501", "505"}
	transient5xxStatusCodes       = []string{"500", "502", "503", "504", "520", "521", "522", "523", "524", "529"}
	transient401StatusCodes       = []string{"401"}
	transient429StatusCodes       = []string{"429"}
	transient408StatusCodes       = []string{"408"}

	transientPermanentMarkers = []string{
		"invalid api key", "invalid_api_key", "invalid x-api-key",
		"api key missing", "missing api key", "invalid or missing api key",
		"not logged in", "please run /login", "login required", "sign in",
		"verification required", "account suspended", "account disabled",
		"token revoked", "key revoked", "revoked",
		"permission denied", "access denied", "forbidden", "permission_error",
		"invalid_request", "invalid request", "invalid_argument",
		"model_not_found", "model not found", "model does not exist",
		"there's an issue with the selected model",
		"context length", "context window", "context_length", "prompt is too long", "too many tokens",
		"usage limit", "usage_limit", "quota_exhausted", "insufficient_quota", "billing",
		"interrupted by user", "aborted by user", "user aborted", "request was aborted",
		"safeguards", "tool loop", "repeated tool", "user decision required",
	}

	transientRateLimitMarkers = []string{"rate limit", "rate_limit", "too many requests"}

	transientUpstreamMarkers = []string{
		"internal server error", "bad gateway", "service unavailable", "gateway timeout",
		"overloaded", "no capacity", "at capacity", "temporarily unavailable",
		"upstream connect error", "upstream request timeout", "upstream request failed",
		"upstream unavailable", "no eligible upstream", "no other eligible upstream",
		"no other eligible account", "upstream attempt budget",
	}

	transientNetworkMarkers = []string{
		"socket hang up", "econnreset", "connection reset", "econnrefused", "connection refused",
		"eai_again", "broken pipe", "tls handshake timeout", "network is unreachable",
		"no route to host", "stream disconnected", "stream error", "fetch failed",
		"network error", "unexpected eof",
	}
)

func hasBoundedHTTPStatus(text string, codes []string) bool {
	isWord := func(b byte) bool {
		return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_'
	}
	for i := 0; i+3 <= len(text); i++ {
		if text[i] < '4' || text[i] > '5' {
			continue
		}
		if (i > 0 && isWord(text[i-1])) || (i+3 < len(text) && isWord(text[i+3])) {
			continue
		}
		if slices.Contains(codes, text[i:i+3]) {
			return true
		}
	}
	return false
}

// ContainsAnyFold reports whether text contains any marker (case-insensitively).
func ContainsAnyFold(text string, markers []string) bool {
	low := strings.ToLower(text)
	for _, m := range markers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// HasPermanentTransientMarker reports whether text carries a permanent HTTP status code or failure marker.
func HasPermanentTransientMarker(text string) bool {
	return hasBoundedHTTPStatus(text, transientPermanentStatusCodes) || ContainsAnyFold(text, transientPermanentMarkers)
}

// ClassifyTransientErrorText classifies an error string into a transient retry class ("401", "429", "5xx", "network")
// or "" when the failure is permanent, client-actionable, or unknown. Permanent markers always win.
func ClassifyTransientErrorText(text string) string {
	t := strings.TrimSpace(text)
	if t == "" {
		return ""
	}
	if proto.UnrecoverableTurnErrorCode(t) != "" ||
		assistantwire.InlineMediaBudgetErrorText(t) ||
		assistantwire.ImageLimitErrorText(t) ||
		assistantwire.ContextTooLongErrorText(t) ||
		assistantwire.ToolSearchRefused(t) ||
		modelretry.LocalNetworkFailure(t) {
		return ""
	}
	if hasBoundedHTTPStatus(t, transientPermanentStatusCodes) || ContainsAnyFold(t, transientPermanentMarkers) {
		return ""
	}
	if hasBoundedHTTPStatus(t, transient401StatusCodes) {
		return "401"
	}
	if hasBoundedHTTPStatus(t, transient429StatusCodes) || ContainsAnyFold(t, transientRateLimitMarkers) {
		return "429"
	}
	if hasBoundedHTTPStatus(t, transient5xxStatusCodes) || ContainsAnyFold(t, transientUpstreamMarkers) {
		return "5xx"
	}
	if hasBoundedHTTPStatus(t, transient408StatusCodes) || ContainsAnyFold(t, transientNetworkMarkers) {
		return "network"
	}
	return ""
}
