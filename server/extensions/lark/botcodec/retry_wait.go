package botcodec

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// CodeRateLimited is the open platform's generic frequency-limit business code.
	CodeRateLimited = 99991400
	// codeOpRateLimited is Feishu's operation-level frequency-limit business code.
	codeOpRateLimited = 230429
	// CodeChatRateLimited is the per-chat / per-message frequency-limit business code.
	CodeChatRateLimited = 230020
	// CodeMessageBeingSent is Feishu's transient send/reply code indicating the message is still being sent.
	CodeMessageBeingSent = 230049

	wsMinReconnectIntervalSec = 5
	wsMaxReconnectIntervalSec = 600
	wsMaxReconnectNonceSec    = 60
	maxDurationSeconds        = math.MaxInt64 / int64(time.Second)

	// WSMinReconnectInterval is the minimum clamped server-supplied WebSocket reconnect interval.
	WSMinReconnectInterval = wsMinReconnectIntervalSec * time.Second
	// WSMaxReconnectInterval is the maximum clamped server-supplied WebSocket reconnect interval.
	WSMaxReconnectInterval = wsMaxReconnectIntervalSec * time.Second
	// WSMaxReconnectNonce is the maximum clamped server-supplied WebSocket reconnect jitter window.
	WSMaxReconnectNonce = wsMaxReconnectNonceSec * time.Second
	// WSAuthRejectionCooldown is the bounded cooldown applied when /callback/ws/endpoint rejects credentials.
	WSAuthRejectionCooldown = 10 * time.Minute
	// WSMaxRetryAfterWait caps HTTP 429 Retry-After / X-Ogw-Ratelimit-Reset waits on /callback/ws/endpoint.
	WSMaxRetryAfterWait = 10 * time.Minute
	// WSMaxReconnectDelay is the hard upper bound for WSReconnectDelay.
	WSMaxReconnectDelay = WSMaxReconnectInterval + WSMaxReconnectNonce
)

// RetryWait is the least wait before an answer is tried again. A throttled answer (HTTP 429, or code 99991400 /
// 230429 on 400 or 200 responses) names it in x-ogw-ratelimit-reset, the seconds until the gateway's window resets; a
// standard Retry-After counts when it is longer. The per-chat send limit's window is chatLimitWindow.
// https://open.feishu.cn/document/server-docs/api-call-guide/frequency-control
func RetryWait(h http.Header, status, code int, chatLimitWindow time.Duration) time.Duration {
	after := RetryAfterDelay(h.Get("Retry-After"))
	if status == http.StatusTooManyRequests || code == CodeRateLimited || code == codeOpRateLimited {
		if d, ok := parseDeltaSeconds(h.Get("X-Ogw-Ratelimit-Reset")); ok && d > 0 {
			after = max(after, d)
		}
	}
	if code == CodeChatRateLimited && chatLimitWindow > 0 {
		after = max(after, chatLimitWindow)
	}
	return after
}

// RetryAfterDelay parses a standard Retry-After header: delta seconds or an HTTP date.
func RetryAfterDelay(v string) time.Duration {
	return RetryAfterDelayAt(v, time.Now())
}

// RetryAfterDelayAt parses a standard Retry-After header relative to now.
func RetryAfterDelayAt(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if d, ok := parseDeltaSeconds(v); ok {
		return d
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

func parseDeltaSeconds(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	secs, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(v, "-") {
			return time.Duration(math.MaxInt64), true
		}
		return 0, false
	}
	if secs <= 0 {
		return 0, true
	}
	if secs >= maxDurationSeconds {
		return time.Duration(math.MaxInt64), true
	}
	return time.Duration(secs) * time.Second, true
}

// WSEndpointAuthRejected reports whether code from /callback/ws/endpoint indicates an authentication or
// credential rejection that should trigger a bounded long cooldown instead of tight retry loops.
func WSEndpointAuthRejected(code int) bool {
	switch code {
	case 1000040345, 10003, 10014, 99991660, 99991665:
		return true
	default:
		return false
	}
}

// ClampWSReconnectPolicy validates and bounds server-supplied ClientConfig.ReconnectInterval and
// ClientConfig.ReconnectNonce seconds before converting to time.Duration so extreme integers cannot
// overflow duration arithmetic. Non-positive values return 0 (unset).
func ClampWSReconnectPolicy(intervalSec, nonceSec int) (interval, nonce time.Duration) {
	if intervalSec > 0 {
		clamped := min(max(intervalSec, wsMinReconnectIntervalSec), wsMaxReconnectIntervalSec)
		interval = time.Duration(clamped) * time.Second
	}
	if nonceSec > 0 {
		clamped := min(nonceSec, wsMaxReconnectNonceSec)
		nonce = time.Duration(clamped) * time.Second
	}
	return interval, nonce
}

// WSReconnectDelay computes a bounded, non-negative reconnect delay for /callback/ws/endpoint failures
// and disconnects by combining local exponential backoff, server-supplied ReconnectInterval/ReconnectNonce,
// HTTP 429 Retry-After / X-Ogw-Ratelimit-Reset waits, and the long cooldown for endpoint auth rejections.
// randN, when non-nil, returns a random value in [0, n) for jitter; nil disables jitter.
func WSReconnectDelay(localBackoff, serverInterval, serverNonce, retryAfter time.Duration, code int, randN func(int64) int64) time.Duration {
	base := clampDuration(localBackoff, 0, WSMaxReconnectInterval)
	base = max(base, clampDuration(serverInterval, 0, WSMaxReconnectInterval))
	base = max(base, clampDuration(retryAfter, 0, WSMaxRetryAfterWait))
	if WSEndpointAuthRejected(code) {
		base = max(base, WSAuthRejectionCooldown)
	}
	jitterWindow := clampDuration(serverNonce, 0, WSMaxReconnectNonce)
	if serverInterval <= 0 && jitterWindow <= 0 {
		jitterWindow = time.Second
	}
	var jitter time.Duration
	if randN != nil && jitterWindow > 0 {
		j := randN(int64(jitterWindow))
		if j < 0 {
			j = 0
		} else if j >= int64(jitterWindow) {
			j = int64(jitterWindow) - 1
		}
		jitter = time.Duration(j)
	}
	return min(base+jitter, WSMaxReconnectDelay)
}

func clampDuration(d, lo, hi time.Duration) time.Duration {
	if d < lo {
		return lo
	}
	if d > hi {
		return hi
	}
	return d
}

// SafeTopLevelKeys extracts up to 12 sorted top-level JSON object key names (never values), keeping only safe
// identifier characters so diagnostics cannot leak tokens or URLs even if an upstream puts data in a key.
func SafeTopLevelKeys(raw json.RawMessage) []string {
	var obj map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &obj) != nil || len(obj) == 0 {
		return nil
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		if isSafeDiagnosticKey(k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	if len(keys) > 12 {
		keys = keys[:12]
	}
	return keys
}

func isSafeDiagnosticKey(k string) bool {
	if k == "" || len(k) > 48 {
		return false
	}
	for i := 0; i < len(k); i++ {
		ch := k[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' || ch == '.') {
			return false
		}
	}
	return true
}

// FlexInt64 unmarshals either a JSON number or a decimal JSON string into an int64.
type FlexInt64 struct {
	value int64
}

func (f *FlexInt64) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" || string(b) == `""` {
		f.value = 0
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			f.value = 0
			return nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil
		}
		f.value = n
		return nil
	}
	var n int64
	if err := json.Unmarshal(b, &n); err == nil {
		f.value = n
		return nil
	}
	var fl float64
	if err := json.Unmarshal(b, &fl); err == nil {
		f.value = int64(fl)
	}
	return nil
}

// Int64 returns the decoded integer value.
func (f FlexInt64) Int64() int64 { return f.value }

// FlexString unmarshals either a JSON string or a JSON integer into a trimmed string.
type FlexString struct {
	value string
}

func (f *FlexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		f.value = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		f.value = strings.TrimSpace(s)
		return nil
	}
	var n int64
	if err := json.Unmarshal(b, &n); err == nil {
		f.value = strconv.FormatInt(n, 10)
		return nil
	}
	return nil
}

// String returns the decoded string value.
func (f FlexString) String() string { return f.value }

// FlexID unmarshals either a plain JSON string ("ou_...") or a nested {"open_id": "ou_..."} object.
type FlexID struct {
	value string
}

func (f *FlexID) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		f.value = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		f.value = strings.TrimSpace(s)
		return nil
	}
	var obj struct {
		OpenID string `json:"open_id"`
		ID     string `json:"id"`
	}
	if err := json.Unmarshal(b, &obj); err == nil {
		if id := strings.TrimSpace(obj.OpenID); id != "" {
			f.value = id
		} else {
			f.value = strings.TrimSpace(obj.ID)
		}
	}
	return nil
}

// String returns the decoded identifier value.
func (f FlexID) String() string { return f.value }
