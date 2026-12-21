package runtimereg

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	MaxLiveVerbRunes       = 120
	MaxLiveRetryErrorRunes = 256
	// LiveAtMillis formats timestamps with millisecond precision so Web
	// token-rate measuring uses the runtime's generation clock even when
	// nanoseconds happen to be 0.
	LiveAtMillis = "2006-01-02T15:04:05.000Z"
)

// SanitizeLive bounds and normalizes a runtime's session.live push. A fully
// empty status (every field zero) is dropped so a no-op push never stores or
// forwards state.
func SanitizeLive(in *proto.SessionLive, now time.Time) *proto.SessionLive {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Verb = ClipLiveLine(cp.Verb, MaxLiveVerbRunes)
	cp.RetryError = ClipLiveLine(cp.RetryError, MaxLiveRetryErrorRunes)
	if cp.ElapsedS < 0 {
		cp.ElapsedS = 0
	}
	if cp.TokensDown < 0 {
		cp.TokensDown = 0
	}
	if cp.ThoughtS < 0 {
		cp.ThoughtS = 0
	}
	if cp.RetryAttempt < 0 {
		cp.RetryAttempt = 0
	}
	if cp.RetryMax < 0 {
		cp.RetryMax = 0
	}
	if cp.Verb == "" && cp.ElapsedS == 0 && cp.TokensDown == 0 && !cp.Thinking && cp.ThoughtS == 0 && !cp.Paused &&
		cp.RetryError == "" && cp.RetryAttempt == 0 && cp.RetryMax == 0 {
		return nil
	}
	cp.At = FormatLiveAt(cp.At, now)
	return &cp
}

// FormatLiveAt parses an RFC3339 timestamp when present and normalizes it to UTC;
// zero-nanosecond timestamps render with millisecond precision.
func FormatLiveAt(raw string, now time.Time) string {
	t := now
	if s := strings.TrimSpace(raw); s != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
			t = parsed
		}
	}
	t = t.UTC()
	if t.Nanosecond() == 0 {
		return t.Format(LiveAtMillis)
	}
	return t.Format(time.RFC3339Nano)
}

// ClipLiveLine collapses whitespace runs and truncates to maxRunes.
func ClipLiveLine(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	if s == "" {
		return ""
	}
	if r := []rune(s); len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return s
}

// SameLive reports whether two live statuses carry identical values.
func SameLive(a, b *proto.SessionLive) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
