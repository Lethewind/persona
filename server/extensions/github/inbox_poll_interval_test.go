package github

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParsePollIntervalBounds(t *testing.T) {
	const maxDuration = time.Duration(math.MaxInt64)

	cases := []struct {
		name string
		raw  string
		want time.Duration
	}{
		{name: "standard", raw: "120", want: 120 * time.Second},
		{name: "trimmed", raw: " 120 ", want: 120 * time.Second},
		{name: "exact max seconds", raw: "9223372036", want: 9223372036 * time.Second},
		{name: "one past max seconds", raw: "9223372037", want: maxDuration},
		{name: "10 billion seconds", raw: "10000000000", want: maxDuration},
		{name: "20 billion seconds", raw: "20000000000", want: maxDuration},
		{name: "beyond int64 range", raw: "99999999999999999999", want: maxDuration},
		{name: "zero", raw: "0", want: PollDefault},
		{name: "negative", raw: "-5", want: PollDefault},
		{name: "negative beyond int64 range", raw: "-99999999999999999999", want: PollDefault},
		{name: "invalid", raw: "abc", want: PollDefault},
		{name: "empty", raw: "", want: PollDefault},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parsePollInterval(tc.raw); got != tc.want {
				t.Fatalf("parsePollInterval(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPoller304XPollIntervalClampsOverflowAndInvalidValues(t *testing.T) {
	const maxDuration = time.Duration(math.MaxInt64)

	cases := []struct {
		header string
		want   time.Duration
	}{
		{header: "120", want: 120 * time.Second},
		{header: "9223372036", want: 9223372036 * time.Second},
		{header: "9223372037", want: maxDuration},
		{header: "10000000000", want: maxDuration},
		{header: "20000000000", want: maxDuration},
		{header: "99999999999999999999", want: maxDuration},
		{header: "0", want: PollDefault},
		{header: "-5", want: PollDefault},
		{header: "abc", want: PollDefault},
	}

	for _, tc := range cases {
		t.Run("X-Poll-Interval="+tc.header, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Poll-Interval", tc.header)
				w.WriteHeader(http.StatusNotModified)
			}))
			defer srv.Close()

			var inbox Inbox
			req := func(ctx context.Context, method, path string, hdr http.Header, _ any) (int, http.Header, error) {
				r, err := http.NewRequestWithContext(ctx, method, srv.URL+path, nil)
				if err != nil {
					return 0, nil, err
				}
				r.Header = hdr.Clone()
				resp, err := srv.Client().Do(r)
				if err != nil {
					return 0, nil, err
				}
				defer resp.Body.Close()
				return resp.StatusCode, resp.Header, nil
			}
			p := inbox.Poller(req, Rules{}, InboxIO{
				Account:   func(context.Context) string { return "me" },
				PauseLeft: func() time.Duration { return 0 },
			})

			wait, moved, err := p.Poll(t.Context())
			if err != nil || moved {
				t.Fatalf("Poll: wait=%v moved=%v err=%v", wait, moved, err)
			}
			if wait <= 0 || wait != tc.want {
				t.Fatalf("Poll wait = %v, want %v (> 0)", wait, tc.want)
			}
		})
	}
}
