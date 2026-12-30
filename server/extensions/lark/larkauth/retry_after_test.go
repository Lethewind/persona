package larkauth

import (
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/larkauth/internal/wire"
)

func TestRetryAfterBoundsAndHTTPDate(t *testing.T) {
	const maxDuration = time.Duration(math.MaxInt64)
	now := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)

	headerWith := func(kv ...string) http.Header {
		h := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return h
	}

	cases := []struct {
		name string
		h    http.Header
		want time.Duration
	}{
		{name: "Retry-After below clamp boundary", h: headerWith("Retry-After", "9223372035"), want: 9223372035 * time.Second},
		{name: "Retry-After at maxDurationSeconds clamps", h: headerWith("Retry-After", "9223372036"), want: maxDuration},
		{name: "Retry-After 9223372037 clamps", h: headerWith("Retry-After", "9223372037"), want: maxDuration},
		{name: "Retry-After 10000000000 clamps", h: headerWith("Retry-After", "10000000000"), want: maxDuration},
		{name: "Retry-After 20000000000 clamps", h: headerWith("Retry-After", "20000000000"), want: maxDuration},
		{name: "Retry-After beyond int64 clamps", h: headerWith("Retry-After", "99999999999999999999"), want: maxDuration},
		{name: "X-Ogw-Ratelimit-Reset at maxDurationSeconds clamps", h: headerWith("X-Ogw-Ratelimit-Reset", "9223372036"), want: maxDuration},
		{name: "X-Ogw-Ratelimit-Reset 9223372037 clamps", h: headerWith("X-Ogw-Ratelimit-Reset", "9223372037"), want: maxDuration},
		{name: "X-Ogw-Ratelimit-Reset 10000000000 clamps", h: headerWith("X-Ogw-Ratelimit-Reset", "10000000000"), want: maxDuration},
		{name: "X-Ogw-Ratelimit-Reset 20000000000 clamps", h: headerWith("X-Ogw-Ratelimit-Reset", "20000000000"), want: maxDuration},
		{name: "X-Ogw-Ratelimit-Reset beyond int64 clamps", h: headerWith("X-Ogw-Ratelimit-Reset", "99999999999999999999"), want: maxDuration},
		{name: "zero", h: headerWith("Retry-After", "0"), want: 0},
		{name: "negative", h: headerWith("Retry-After", "-5"), want: 0},
		{name: "negative beyond int64", h: headerWith("Retry-After", "-99999999999999999999"), want: 0},
		{name: "HTTP-date future", h: headerWith("Retry-After", now.Add(45*time.Second).UTC().Format(http.TimeFormat)), want: 45 * time.Second},
		{name: "HTTP-date past", h: headerWith("Retry-After", now.Add(-10*time.Second).UTC().Format(http.TimeFormat)), want: 0},
		{name: "larger of both headers", h: headerWith("Retry-After", "12", "X-Ogw-Ratelimit-Reset", "45"), want: 45 * time.Second},
		{name: "empty headers", h: http.Header{}, want: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryAfter(tc.h, now); got != tc.want {
				t.Fatalf("retryAfter = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseDeltaSecondsBounds(t *testing.T) {
	const maxDuration = time.Duration(math.MaxInt64)
	if d, ok := parseDeltaSeconds("9223372035"); !ok || d != 9223372035*time.Second {
		t.Fatalf("9223372035 = (%v, %v)", d, ok)
	}
	for _, raw := range []string{"9223372036", "9223372037", "10000000000", "20000000000", "99999999999999999999"} {
		if d, ok := parseDeltaSeconds(raw); !ok || d != maxDuration {
			t.Fatalf("parseDeltaSeconds(%q) = (%v, %v), want (%v, true)", raw, d, ok, maxDuration)
		}
	}
	for _, raw := range []string{"0", "-5"} {
		if d, ok := parseDeltaSeconds(raw); !ok || d != 0 {
			t.Fatalf("parseDeltaSeconds(%q) = (%v, %v), want (0, true)", raw, d, ok)
		}
	}
	for _, raw := range []string{"", "abc", "-99999999999999999999"} {
		if d, ok := parseDeltaSeconds(raw); ok || d != 0 {
			t.Fatalf("parseDeltaSeconds(%q) = (%v, %v), want (0, false)", raw, d, ok)
		}
	}
}

func TestIdentifyOverflowRetryAfterFailsFastWithoutWrapping(t *testing.T) {
	const maxDuration = time.Duration(math.MaxInt64)
	now := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		header string
		value  string
	}{
		{header: "Retry-After", value: "20000000000"},
		{header: "Retry-After", value: "10000000000"},
		{header: "X-Ogw-Ratelimit-Reset", value: "20000000000"},
	} {
		t.Run(tc.header+"="+tc.value, func(t *testing.T) {
			var userInfoCalls atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("POST /open-apis/authen/v2/oauth/token", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"access_token":"tok","refresh_token":"ref","expires_in":3600}`))
			})
			mux.HandleFunc("GET /open-apis/authen/v1/user_info", func(w http.ResponseWriter, r *http.Request) {
				userInfoCalls.Add(1)
				w.Header().Set(tc.header, tc.value)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"code":99991400,"msg":"rate limited"}`))
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()

			app := App{AppID: "cli_test", AppSecret: "synthetic", Open: srv.URL, Accounts: srv.URL}
			client := NewClient(srv.Client(), func() time.Time { return now }, app, nil)

			_, err := client.Exchange(t.Context(), "code", "https://hub.example.com/callback", "verifier")
			var le *Error
			if !errors.As(err, &le) {
				t.Fatalf("expected *Error, got %T (%v)", err, err)
			}
			if le.Kind != wire.ErrKindRateLimited || le.RetryAfter != maxDuration {
				t.Fatalf("got kind=%q retryAfter=%v, want kind=%q retryAfter=%v",
					le.Kind, le.RetryAfter, wire.ErrKindRateLimited, maxDuration)
			}
			if got := userInfoCalls.Load(); got != 1 {
				t.Fatalf("user_info calls = %d, want 1 (fail fast without retry)", got)
			}
		})
	}
}
