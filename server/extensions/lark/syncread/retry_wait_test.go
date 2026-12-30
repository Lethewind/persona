package syncread

import (
	"math"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

func TestRetryWaitAtBoundsAndHTTPDate(t *testing.T) {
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
		name   string
		h      http.Header
		status int
		code   int
		want   time.Duration
	}{
		{
			name:   "Retry-After below clamp boundary",
			h:      headerWith("Retry-After", "9223372035"),
			status: http.StatusTooManyRequests,
			want:   9223372035 * time.Second,
		},
		{
			name:   "Retry-After at maxDurationSeconds clamps",
			h:      headerWith("Retry-After", "9223372036"),
			status: http.StatusTooManyRequests,
			want:   maxDuration,
		},
		{
			name:   "Retry-After 9223372037 clamps",
			h:      headerWith("Retry-After", "9223372037"),
			status: http.StatusTooManyRequests,
			want:   maxDuration,
		},
		{
			name:   "Retry-After 10000000000 clamps",
			h:      headerWith("Retry-After", "10000000000"),
			status: http.StatusTooManyRequests,
			want:   maxDuration,
		},
		{
			name:   "Retry-After 20000000000 clamps",
			h:      headerWith("Retry-After", "20000000000"),
			status: http.StatusTooManyRequests,
			want:   maxDuration,
		},
		{
			name:   "Retry-After beyond int64 clamps",
			h:      headerWith("Retry-After", "99999999999999999999"),
			status: http.StatusTooManyRequests,
			want:   maxDuration,
		},
		{
			name:   "X-Ogw-Ratelimit-Reset at maxDurationSeconds clamps",
			h:      headerWith("X-Ogw-Ratelimit-Reset", "9223372036"),
			status: http.StatusBadRequest,
			code:   codeRateLimited,
			want:   maxDuration,
		},
		{
			name:   "X-Ogw-Ratelimit-Reset 10000000000 clamps",
			h:      headerWith("X-Ogw-Ratelimit-Reset", "10000000000"),
			status: http.StatusBadRequest,
			code:   codeRateLimited,
			want:   maxDuration,
		},
		{
			name:   "X-Ogw-Ratelimit-Reset beyond int64 clamps",
			h:      headerWith("X-Ogw-Ratelimit-Reset", "99999999999999999999"),
			status: http.StatusBadRequest,
			code:   codeRateLimited,
			want:   maxDuration,
		},
		{
			name:   "HTTP-date future",
			h:      headerWith("Retry-After", now.Add(45*time.Second).UTC().Format(http.TimeFormat)),
			status: http.StatusTooManyRequests,
			want:   45 * time.Second,
		},
		{
			name:   "HTTP-date past",
			h:      headerWith("Retry-After", now.Add(-10*time.Second).UTC().Format(http.TimeFormat)),
			status: http.StatusTooManyRequests,
			want:   0,
		},
		{
			name:   "larger of Retry-After HTTP-date and X-Ogw-Ratelimit-Reset",
			h:      headerWith("Retry-After", now.Add(20*time.Second).UTC().Format(http.TimeFormat), "X-Ogw-Ratelimit-Reset", "50"),
			status: http.StatusTooManyRequests,
			want:   50 * time.Second,
		},
		{
			name:   "larger of Retry-After seconds and X-Ogw-Ratelimit-Reset",
			h:      headerWith("Retry-After", "40", "X-Ogw-Ratelimit-Reset", "15"),
			status: http.StatusTooManyRequests,
			want:   40 * time.Second,
		},
		{
			name:   "zero and negative seconds yield zero on 429",
			h:      headerWith("Retry-After", "0", "X-Ogw-Ratelimit-Reset", "-5"),
			status: http.StatusTooManyRequests,
			want:   0,
		},
		{
			name:   "chat rate limit floors to 1s",
			h:      headerWith("Retry-After", "0"),
			status: http.StatusBadRequest,
			code:   codeChatRateLimited,
			want:   time.Second,
		},
		{
			name:   "drive download rate limit floors to 1s",
			h:      headerWith("Retry-After", "-5"),
			status: http.StatusBadRequest,
			code:   codeDriveDownloadRateLimited,
			want:   time.Second,
		},
		{
			name:   "non-rate-limit status returns 0 even with Retry-After",
			h:      headerWith("Retry-After", "30"),
			status: http.StatusInternalServerError,
			code:   0,
			want:   0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryWaitAt(tc.h, tc.status, tc.code, now); got != tc.want {
				t.Fatalf("retryWaitAt(..., status=%d, code=%d) = %v, want %v", tc.status, tc.code, got, tc.want)
			}
		})
	}

	if got := retryWait(headerWith("Retry-After", "12"), http.StatusTooManyRequests, 0); got != 12*time.Second {
		t.Fatalf("retryWait(429, Retry-After=12) = %v, want 12s", got)
	}
	if got := retryWait(headerWith("Retry-After", "12"), http.StatusOK, 0); got != 0 {
		t.Fatalf("retryWait(200, Retry-After=12) = %v, want 0", got)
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

func TestSyncerHonoursHTTPDateAndClampedOverflowRetryAfter(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)

	var chatCalls, msgCalls atomic.Int32
	f.Handle("/open-apis/im/v1/chats", func(w http.ResponseWriter, _ *http.Request) {
		if chatCalls.Add(1) == 1 {
			w.Header().Set("Retry-After", clk.Now().Add(35*time.Second).UTC().Format(http.TimeFormat))
			syncreadtest.WriteCode(w, http.StatusTooManyRequests, 0, "too many")
			return
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{map[string]any{"chat_id": "oc_a", "name": "Team"}}})
	})
	f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, _ *http.Request) {
		if msgCalls.Add(1) == 1 {
			w.Header().Set("Retry-After", "10000000000")
			syncreadtest.WriteCode(w, http.StatusTooManyRequests, 0, "too many")
			return
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{textMsg("om_1", "oc_a", "ou_peer", "hi", clk.Now().Add(-time.Minute))}})
	})
	emptySearch(f)
	syncreadtest.EmptyDocs(f)

	res, err := s.Run(t.Context(), b, staticToken("u-token"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	wantSleeps := []time.Duration{35 * time.Second, time.Minute}
	if got := s.slept(); !slices.Equal(got, wantSleeps) {
		t.Fatalf("slept = %v, want %v (HTTP-date +35s then capped 1m backoff)", got, wantSleeps)
	}
	if len(res.Errors) != 0 || len(res.Messages) != 1 {
		t.Fatalf("errors=%+v messages=%+v", res.Errors, res.Messages)
	}
}
