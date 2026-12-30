package program

import (
	"math"
	"net/http"
	"testing"
	"time"
)

func TestParseRetryAfterSecondsBounds(t *testing.T) {
	const maxDuration = time.Duration(math.MaxInt64)

	cases := []struct {
		name   string
		raw    string
		want   time.Duration
		wantOK bool
	}{
		{name: "exact max seconds", raw: "9223372036", want: 9223372036 * time.Second, wantOK: true},
		{name: "one past max seconds", raw: "9223372037", want: maxDuration, wantOK: true},
		{name: "10 billion seconds", raw: "10000000000", want: maxDuration, wantOK: true},
		{name: "20 billion seconds", raw: "20000000000", want: maxDuration, wantOK: true},
		{name: "beyond int64 range", raw: "99999999999999999999", want: maxDuration, wantOK: true},
		{name: "trimmed positive", raw: " 60 ", want: 60 * time.Second, wantOK: true},
		{name: "zero", raw: "0", want: 0, wantOK: false},
		{name: "negative", raw: "-5", want: 0, wantOK: false},
		{name: "negative beyond int64 range", raw: "-99999999999999999999", want: 0, wantOK: false},
		{name: "http date falls through", raw: time.Now().Add(time.Minute).UTC().Format(http.TimeFormat), want: 0, wantOK: false},
		{name: "empty", raw: "", want: 0, wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseRetryAfterSeconds(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("parseRetryAfterSeconds(%q) = (%v, %v), want (%v, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestRateLimitedPollOverflowRetryAfterClampsAndBlocksLocally(t *testing.T) {
	for _, raw := range []string{"10000000000", "20000000000", "99999999999999999999"} {
		t.Run("Retry-After="+raw, func(t *testing.T) {
			c, polls := limitedNotifications(t, http.StatusTooManyRequests, func(h http.Header) {
				h.Set("Retry-After", raw)
			}, "rate limit")

			wait, moved, err := c.poller().Poll(t.Context())
			if err != nil || moved {
				t.Fatalf("first Poll: wait=%v moved=%v err=%v", wait, moved, err)
			}
			const minLongPause = 200 * 365 * 24 * time.Hour
			if wait <= minLongPause {
				t.Fatalf("first Poll wait = %v, want > %v", wait, minLongPause)
			}
			if !c.ratesLow() {
				t.Fatal("c.ratesLow() = false, want true")
			}
			if left := c.pauseLeft(); left <= minLongPause {
				t.Fatalf("c.pauseLeft() = %v, want > %v", left, minLongPause)
			}

			again, againMoved, againErr := c.poller().Poll(t.Context())
			if againErr != nil || againMoved || again <= minLongPause {
				t.Fatalf("second Poll during clamped pause: wait=%v moved=%v err=%v", again, againMoved, againErr)
			}
			if n := polls(); n != 1 {
				t.Fatalf("notifications server hits = %d, want 1 (blocked locally)", n)
			}
		})
	}
}
