// Package modelretry classifies temporary model failures and bounds retry delays.
package modelretry

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var permanentStatusCodes = []string{"400", "401", "402", "403", "404", "405", "409", "410", "413", "422", "501", "505"}
var upstream5xxStatusCodes = []string{"500", "502", "503", "504", "520", "521", "522", "523", "524", "529"}
var timeoutStatusCodes = []string{"408"}
var rateLimitStatusCodes = []string{"429"}
var overloadedStatusCodes = []string{"529"}

func isASCIIWordByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_'
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// hasHTTPStatusCode matches a 3-digit HTTP status code while rejecting path, port,
// timestamp, hyphenated-ID, and dotted-number contexts (e.g. /tmp/job-529/log.txt,
// runner.go:529, 127.0.0.1:429, 12:04:05.529, s-429-dead, lark:f1:529).
func hasHTTPStatusCode(text string, codes []string) bool {
	for i := 0; i+3 <= len(text); i++ {
		if text[i] < '4' || text[i] > '5' {
			continue
		}
		if i > 0 {
			prev := text[i-1]
			switch {
			case isASCIIWhitespace(prev), prev == '(', prev == '[', prev == '=':
			case prev == ':' && i >= 2 && text[i-2] == '"': // JSON {"code":429}
			default:
				continue
			}
		}
		j := i + 3
		if j < len(text) {
			next := text[j]
			switch {
			case isASCIIWhitespace(next), next == ')', next == ']', next == ',', next == ';', next == '}':
			case (next == ':' || next == '.') && (j+1 == len(text) || isASCIIWhitespace(text[j+1])):
			default:
				continue
			}
		}
		tok := text[i : i+3]
		for _, c := range codes {
			if tok == c {
				return true
			}
		}
	}
	return false
}

func hasStatusCode(text string, codes []string) bool {
	for i := 0; i+3 <= len(text); i++ {
		if text[i] < '4' || text[i] > '5' {
			continue
		}
		if (i > 0 && isASCIIWordByte(text[i-1])) || (i+3 < len(text) && isASCIIWordByte(text[i+3])) {
			continue
		}
		tok := text[i : i+3]
		for _, c := range codes {
			if tok == c {
				return true
			}
		}
	}
	return false
}

// containsFoldASCII matches an ASCII lowercase marker case-insensitively without allocating a lowercased copy.
func containsFoldASCII(text, lowerMarker string) bool {
	for i := 0; i+len(lowerMarker) <= len(text); i++ {
		c := text[i]
		if c == lowerMarker[0] || (c >= 'A' && c <= 'Z' && c+('a'-'A') == lowerMarker[0]) {
			if strings.EqualFold(text[i:i+len(lowerMarker)], lowerMarker) {
				return true
			}
		}
	}
	return false
}

func containsMarker(text string, markers []string) bool {
	for _, marker := range markers {
		if containsFoldASCII(text, marker) {
			return true
		}
	}
	return false
}

// hasASCIIWordToken matches an ASCII lowercase token case-insensitively on ASCII word boundaries.
func hasASCIIWordToken(text, lowerToken string) bool {
	n := len(lowerToken)
	if n == 0 || len(text) < n {
		return false
	}
	for i := 0; i+n <= len(text); i++ {
		if (i > 0 && isASCIIWordByte(text[i-1])) || (i+n < len(text) && isASCIIWordByte(text[i+n])) {
			continue
		}
		if strings.EqualFold(text[i:i+n], lowerToken) {
			return true
		}
	}
	return false
}

// Temporary requires positive evidence of a recoverable failure. Permanent
// evidence wins even when an error also quotes an upstream temporary failure.
func Temporary(text string) bool {
	return !Permanent(text) && (AccountExhausted(text) || LocalNetworkFailure(text) || RateLimited(text) || upstreamFailure(text) ||
		gatewayFailure(text) || containsMarker(text, transientNetworkWords))
}

var accountExhaustedWords = []string{
	"no other eligible account",
	"no eligible upstream",
	"no other eligible upstream",
	"upstream attempt budget is exhausted",
	"upstream attempt budget exhausted",
}

var rateLimitWords = []string{"rate limit", "rate_limit", "too many requests"}

var overloadedWords = []string{
	"overloaded_error",
	"server_is_overloaded",
	"upstream overloaded",
	"service overloaded",
	"capacity overloaded",
	"model overloaded",
	"api overloaded",
	"is overloaded",
	"are overloaded",
	"currently overloaded",
	"temporarily overloaded",
	"error: overloaded",
}

var upstreamServerWords = []string{
	"internal server error",
	"bad gateway",
	"service unavailable",
	"gateway timeout",
	"overloaded",
	"no capacity",
	"at capacity",
	"temporarily unavailable",
	"upstream connect error",
	"upstream request timeout",
	"upstream request failed",
	"upstream unavailable",
}

var capacityUnavailableWords = []string{
	"no capacity",
	"at capacity",
	"capacity is temporarily unavailable",
	"capacity unavailable",
}

var gatewayFailureWords = []string{
	"timed out", "timeout", "deadline exceeded", "econnrefused", "eai_again",
	"connection refused", "connection error", "network is unreachable", "no route to host",
	"can't reach the api server", "unable to connect to api", "no response from api",
}

var transientNetworkWords = []string{
	"socket hang up", "econnreset", "connection reset", "connection closed", "connection lost", "network error",
	"fetch failed", "stream disconnected", "stream error", "cut off mid-stream", "cut off mid stream",
	"response ended prematurely", "stream ended unexpectedly", "unexpected eof", "premature close",
}

// upstreamStreamWords are response-stream interruptions after a request reached the model gateway. They are kept
// separate from local network failures: a closed response stream can be how a gateway reports a rejected upstream
// translation, and replaying the identical request may fail the same way.
var upstreamStreamWords = []string{
	"connection closed", "cut off mid-stream", "cut off mid stream", "response ended prematurely",
	"stream ended unexpectedly", "unexpected eof", "premature close",
}

var localNetworkFailureWords = []string{
	"no such host",
	"enotfound",
	"eai_noname",
	"eai_nodata",
	"eai_fail",
	"nodename nor servname",
	"name or service not known",
	"no such host is known",
	"could not resolve host",
	"failed to lookup address information",
	"dns lookup failed",
	"dns resolution failed",
	"dns error",
	"nxdomain",
	"dns 解析失败", // i18n-ignore: matches localized gateway DNS error
	"域名解析失败",   // i18n-ignore: matches localized gateway DNS error
	"network is unreachable",
	"network unreachable",
	"enetunreach",
	"network is down",
	"enetdown",
	"no route to host",
	"ehostunreach",
	"host is down",
	"ehostdown",
	"failedtoopensocket",
	"econnrefused",
	"connection refused",
	"proxyconnect",
	"unable to connect to proxy",
	"failed to connect to proxy",
	"proxy connection refused",
}

var permanentClientWords = []string{
	"unauthorized", "authentication", "permission denied", "access denied", "forbidden", "invalid api key",
	"api key missing", "missing api key", "not logged in", "sign in", "login required", "token expired",
	"verification required",
	"invalid_request", "invalid request", "model_not_found", "model not found", "model does not exist",
	"context length", "context window", "context_length", "prompt is too long", "too many tokens",
	"interrupted by user", "aborted by user", "user aborted", "request was aborted", "cancelled", "canceled",
	"tool loop", "repeated tool", "user decision required",
}

var permanentQuotaWords = []string{
	"usage limit", "usage_limit", "quota_exhausted", "insufficient_quota",
	"spending_cap_exceeded", "spending cap exceeded",
}

// AccountExhausted recognizes a provider response saying that its upstream
// account pool has no account available for another attempt. It remains a
// transient classification; the caller's policy decides whether to retry it.
func AccountExhausted(text string) bool {
	return containsMarker(text, accountExhaustedWords) || hasASCIIWordToken(text, "no_account")
}

// Overloaded recognizes an upstream 529 or explicit model/service overload error,
// distinct from permanent failures and account-pool exhaustion.
func Overloaded(text string) bool {
	if Permanent(text) || AccountExhausted(text) {
		return false
	}
	return hasHTTPStatusCode(text, overloadedStatusCodes) ||
		containsMarker(text, overloadedWords) ||
		strings.EqualFold(strings.TrimSpace(text), "overloaded")
}

// LocalNetworkFailure recognizes host-side reachability failures—DNS
// resolution errors, unreachable networks/routes/sockets, refused connections,
// and local proxy failures—indicating the machine itself cannot reach the
// endpoint (for example offline, VPN disconnected, or local proxy down).
// Automatic continuation on the same launcher cannot fix these, while manual
// Retry remains available once connectivity returns.
//
// Explicit upstream HTTP 5xx/429 responses and upstream-server wording are
// excluded: reaching the remote gateway proves local connectivity works (for
// example, HTTP 502 Bad Gateway reporting an upstream connection refused).
func LocalNetworkFailure(text string) bool {
	if Permanent(text) || RateLimited(text) || upstreamFailure(text) {
		return false
	}
	return containsMarker(text, localNetworkFailureWords)
}

// RateLimited recognizes throttling by HTTP status or provider error text.
func RateLimited(text string) bool {
	return hasHTTPStatusCode(text, rateLimitStatusCodes) || containsMarker(text, rateLimitWords)
}

// CapacityUnavailable recognizes transient upstream model-capacity shortages
// (such as HTTP 503 "No capacity available for model ...") distinct from
// permanent failures and 429 rate or quota limits.
func CapacityUnavailable(text string) bool {
	return !Permanent(text) && !RateLimited(text) && containsMarker(text, capacityUnavailableWords)
}

func upstreamFailure(text string) bool {
	return hasStatusCode(text, upstream5xxStatusCodes) || containsMarker(text, upstreamServerWords)
}

func gatewayFailure(text string) bool {
	return hasStatusCode(text, timeoutStatusCodes) || containsMarker(text, gatewayFailureWords)
}

func upstreamStreamFailure(text string) bool {
	return containsMarker(text, upstreamStreamWords)
}

// UpstreamServerError recognizes an upstream 5xx, a response stream cut off after the request reached the gateway,
// or a gateway/capacity outage (including explicit account-pool exhaustion), distinct from 4xx client/auth failures,
// 429 rate limits, subscription usage limits, and local socket timeouts.
func UpstreamServerError(text string) bool {
	return AccountExhausted(text) || !Permanent(text) && !RateLimited(text) &&
		(upstreamFailure(text) || upstreamStreamFailure(text))
}

// GatewayOrUpstreamFailure also recognizes timeouts and failed connections to
// the gateway, which need not carry a server response.
func GatewayOrUpstreamFailure(text string) bool {
	return AccountExhausted(text) || !Permanent(text) && !RateLimited(text) &&
		(upstreamFailure(text) || upstreamStreamFailure(text) || gatewayFailure(text))
}

// PermanentClientError recognizes non-quota 4xx, auth, request, context, or user-abort
// permanent errors (excluding quota_exhausted / insufficient_quota markers).
func PermanentClientError(text string) bool {
	return hasHTTPStatusCode(text, permanentStatusCodes) || containsMarker(text, assistantwire.AuthErrorWords) ||
		assistantwire.InlineMediaBudgetErrorText(text) || containsMarker(text, permanentClientWords)
}

// Permanent recognizes explicit evidence that continuation cannot fix.
func Permanent(text string) bool {
	return PermanentClientError(text) || containsMarker(text, permanentQuotaWords)
}

const MaxDelay = 30 * time.Minute

// Delay returns exponential equal jitter in [ceiling/2, ceiling]. Saturating
// before multiplication keeps arbitrarily late attempts and large bases safe.
func Delay(base time.Duration, attempt int, limited bool) time.Duration {
	ceiling := Ceiling(base, attempt, limited)
	return ceiling/2 + time.Duration(rand.Int64N(int64(ceiling-ceiling/2)+1))
}

func Ceiling(base time.Duration, attempt int, limited bool) time.Duration {
	if base <= 0 {
		base = 15 * time.Second
	}
	d := min(base, MaxDelay)
	if limited {
		d = min(d, MaxDelay/4) * 4
	}
	for i := 0; i < max(attempt, 0) && d < MaxDelay; i++ {
		d = min(d, MaxDelay/2) * 2
	}
	return min(d, MaxDelay)
}

// DelayWithHint computes a bounded retry delay for a 0-based attempt, honoring
// an optional positive retryAfter hint and optional bounded jitter.
//
// Exponential backoff grows from base as base * 2^attempt (defaulting base to
// 15s and maxDelay to MaxDelay when non-positive) and is clamped to
// [minDelay, maxDelay]. When retryAfter > 0, it is clamped to
// [computedFloor, maxDelay] so retries never fire earlier than the upstream
// requested nor stall indefinitely on unbounded hints.
//
// When jitter is true:
//   - Without retryAfter: equal jitter in [max(minDelay, ceiling/2), ceiling],
//     or when minDelay >= ceiling (floor-preserving backoff), bounded positive
//     jitter in [ceiling, min(ceiling+ceiling/4, maxDelay)].
//   - With retryAfter: bounded positive jitter in
//     [hint, min(max(ceiling, hint+hint/4), maxDelay)].
func DelayWithHint(base, minDelay, maxDelay time.Duration, attempt int, retryAfter time.Duration, jitter bool) time.Duration {
	return DelayWithHintRand(base, minDelay, maxDelay, attempt, retryAfter, jitter, rand.Int64N)
}

// DelayWithHintRand is DelayWithHint with an injectable random source int64n(n)
// returning a value in [0, n) for deterministic tests. When int64n is nil it
// uses rand.Int64N.
func DelayWithHintRand(base, minDelay, maxDelay time.Duration, attempt int, retryAfter time.Duration, jitter bool, int64n func(int64) int64) time.Duration {
	if base <= 0 {
		base = 15 * time.Second
	}
	if maxDelay <= 0 {
		maxDelay = MaxDelay
	}
	if minDelay < 0 {
		minDelay = 0
	}
	if minDelay > maxDelay {
		minDelay = maxDelay
	}
	ceiling := min(base, maxDelay)
	for i := 0; i < max(attempt, 0) && ceiling < maxDelay; i++ {
		ceiling = min(ceiling, maxDelay/2) * 2
	}
	ceiling = max(min(ceiling, maxDelay), minDelay)

	if !jitter {
		if retryAfter > 0 {
			return min(max(ceiling, retryAfter), maxDelay)
		}
		return ceiling
	}
	if int64n == nil {
		int64n = rand.Int64N
	}
	var low, high time.Duration
	if retryAfter > 0 {
		floor := max(minDelay, ceiling/2)
		hint := min(max(retryAfter, floor), maxDelay)
		low = hint
		spread := hint / 4
		high = max(ceiling, hint+min(spread, maxDelay-hint))
	} else if minDelay >= ceiling {
		low = ceiling
		spread := ceiling / 4
		high = ceiling + min(spread, maxDelay-ceiling)
	} else {
		low = max(minDelay, ceiling/2)
		high = ceiling
	}
	if high <= low {
		return low
	}
	span := int64(high - low)
	if span == math.MaxInt64 {
		return low + time.Duration(int64n(span))
	}
	return low + time.Duration(int64n(span+1))
}

// StartRetryDelay computes a bounded jittered start-retry delay with base as
// the floor and cap max(base, maxDelay), honoring any positive retryAfter hint.
// Returns 0 when both base and retryAfter are non-positive.
func StartRetryDelay(base, maxDelay, retryAfter time.Duration) time.Duration {
	if base <= 0 && retryAfter <= 0 {
		return 0
	}
	if base <= 0 {
		base = retryAfter
	}
	return DelayWithHint(base, base, max(base, maxDelay), 0, retryAfter, true)
}

// Wait sleeps for delay unless ctx finishes first, returning true when delay
// elapsed. Always stops its timer on return.
func Wait(ctx context.Context, delay time.Duration) bool {
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	if ctx == nil {
		<-timer.C
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// WaitRetry sleeps for delay unless runCtx finishes or callCtx is explicitly
// canceled (context.Canceled). A per-attempt context.DeadlineExceeded on
// callCtx does not abort the wait, because the next retry attempt receives a
// fresh timeout. Always stops its timer on return.
func WaitRetry(callCtx, runCtx context.Context, delay time.Duration) bool {
	if (runCtx != nil && runCtx.Err() != nil) || (callCtx != nil && errors.Is(callCtx.Err(), context.Canceled)) {
		return false
	}
	if delay <= 0 {
		return true
	}
	var runDone, callDone <-chan struct{}
	if runCtx != nil {
		runDone = runCtx.Done()
	}
	if callCtx != nil && callCtx.Err() == nil {
		callDone = callCtx.Done()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-runDone:
			return false
		case <-callDone:
			if errors.Is(callCtx.Err(), context.Canceled) {
				return false
			}
			callDone = nil
		case <-timer.C:
			return true
		}
	}
}
