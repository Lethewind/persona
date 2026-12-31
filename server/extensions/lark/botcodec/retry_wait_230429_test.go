package botcodec

import (
	"math"
	"net/http"
	"strconv"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestRetryWaitOpRateLimited230429(t *testing.T) {
	const codeIPWhitelist = 99991401

	cases := []struct {
		name    string
		headers map[string]string
		status  int
		code    int
		window  time.Duration
		want    time.Duration
	}{
		{
			name:    "http 400 with 230429 honors X-Ogw-Ratelimit-Reset",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": "4"},
			status:  http.StatusBadRequest,
			code:    codeOpRateLimited,
			want:    4 * time.Second,
		},
		{
			name:    "http 200 with 230429 honors X-Ogw-Ratelimit-Reset",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": "6"},
			status:  http.StatusOK,
			code:    codeOpRateLimited,
			want:    6 * time.Second,
		},
		{
			name:    "http 429 with 230429 honors X-Ogw-Ratelimit-Reset",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": "5"},
			status:  http.StatusTooManyRequests,
			code:    codeOpRateLimited,
			want:    5 * time.Second,
		},
		{
			name:    "http 400 with 230429 takes longer of Retry-After and reset",
			headers: map[string]string{"Retry-After": "9", "X-Ogw-Ratelimit-Reset": "3"},
			status:  http.StatusBadRequest,
			code:    codeOpRateLimited,
			want:    9 * time.Second,
		},
		{
			name:    "http 200 with 230429 lets longer reset win over Retry-After",
			headers: map[string]string{"Retry-After": "2", "X-Ogw-Ratelimit-Reset": "8"},
			status:  http.StatusOK,
			code:    codeOpRateLimited,
			want:    8 * time.Second,
		},
		{
			name:    "http 400 with 230429 clamps huge reset without overflow",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": strconv.FormatInt(math.MaxInt64, 10)},
			status:  http.StatusBadRequest,
			code:    codeOpRateLimited,
			want:    time.Duration(math.MaxInt64),
		},
		{
			name:    "http 400 with 99991401 ignores X-Ogw-Ratelimit-Reset",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": "15"},
			status:  http.StatusBadRequest,
			code:    codeIPWhitelist,
			want:    0,
		},
		{
			name:    "http 200 with 99991401 ignores X-Ogw-Ratelimit-Reset",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": "15"},
			status:  http.StatusOK,
			code:    codeIPWhitelist,
			want:    0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for k, v := range tc.headers {
				h.Set(k, v)
			}
			if got := RetryWait(h, tc.status, tc.code, tc.window); got != tc.want {
				t.Fatalf("RetryWait(status=%d, code=%d) = %v, want %v", tc.status, tc.code, got, tc.want)
			}
		})
	}
}

func TestRapidRetryWait230429(t *testing.T) {
	const codeIPWhitelist = 99991401
	statuses := []int{
		http.StatusOK,
		http.StatusBadRequest,
		http.StatusForbidden,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusServiceUnavailable,
	}
	codes := []int{
		0,
		CodeRateLimited,
		codeOpRateLimited,
		CodeChatRateLimited,
		CodeMessageBeingSent,
		CodeMonthlyQuotaExceeded,
		codeIPWhitelist,
	}
	headerSamples := []string{
		"",
		"-5",
		"0",
		"1",
		"7",
		"60",
		strconv.FormatInt(maxDurationSeconds-1, 10),
		strconv.FormatInt(maxDurationSeconds, 10),
		strconv.FormatInt(math.MaxInt64, 10),
		"99999999999999999999999999",
		"-99999999999999999999999999",
		"invalid",
	}

	rapid.Check(t, func(rt *rapid.T) {
		var status int
		if rapid.Bool().Draw(rt, "knownStatus") {
			status = rapid.SampledFrom(statuses).Draw(rt, "status")
		} else {
			status = rapid.IntRange(100, 599).Draw(rt, "anyStatus")
		}

		var code int
		if rapid.Bool().Draw(rt, "knownCode") {
			code = rapid.SampledFrom(codes).Draw(rt, "code")
		} else {
			code = rapid.Int().Draw(rt, "anyCode")
		}

		drawHeaderVal := func(label string) string {
			switch rapid.IntRange(0, 2).Draw(rt, label+"_kind") {
			case 0:
				return rapid.SampledFrom(headerSamples).Draw(rt, label+"_sample")
			case 1:
				return strconv.FormatInt(rapid.Int64Range(-10, 3600).Draw(rt, label+"_small"), 10)
			default:
				return strconv.FormatInt(rapid.Int64().Draw(rt, label+"_i64"), 10)
			}
		}

		h := http.Header{}
		resetVal := drawHeaderVal("reset")
		if resetVal != "" {
			h.Set("X-Ogw-Ratelimit-Reset", resetVal)
		}
		raVal := drawHeaderVal("retryAfter")
		if raVal != "" {
			h.Set("Retry-After", raVal)
		}

		var window time.Duration
		switch rapid.IntRange(0, 2).Draw(rt, "windowKind") {
		case 0:
			window = rapid.SampledFrom([]time.Duration{-time.Second, 0, time.Second, 5 * time.Second, math.MaxInt64}).Draw(rt, "windowSample")
		case 1:
			window = time.Duration(rapid.Int64Range(-10, 10).Draw(rt, "windowSmall")) * time.Second
		default:
			window = time.Duration(rapid.Int64().Draw(rt, "windowAny"))
		}

		got := RetryWait(h, status, code, window)
		if got < 0 {
			rt.Fatalf("RetryWait returned negative duration %v (status=%d code=%d reset=%q ra=%q window=%v)",
				got, status, code, resetVal, raVal, window)
		}

		raDelay := RetryAfterDelay(raVal)
		if got < raDelay {
			rt.Fatalf("RetryWait %v < Retry-After delay %v", got, raDelay)
		}

		resetDelay, resetOK := parseDeltaSeconds(resetVal)
		isRateLimited := status == http.StatusTooManyRequests || code == CodeRateLimited || code == codeOpRateLimited
		if isRateLimited && resetOK && resetDelay > 0 && got < resetDelay {
			rt.Fatalf("RetryWait %v < reset delay %v for throttled status=%d code=%d", got, resetDelay, status, code)
		}
		if code == codeIPWhitelist && status != http.StatusTooManyRequests && raDelay == 0 && got != 0 {
			rt.Fatalf("IP whitelist code %d unexpectedly honored reset header: got %v (status=%d reset=%q)",
				code, got, status, resetVal)
		}
		if code == CodeChatRateLimited && window > 0 && got < window {
			rt.Fatalf("RetryWait %v < chatLimitWindow %v for 230020", got, window)
		}
	})
}
