package x

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPErrorCategories(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{{401, errUnauthorized}, {402, errCredits}, {403, errForbidden}} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"detail":"secret-must-not-be-reflected"}`))
			}))
			defer srv.Close()
			c := &client{base: srv.URL, http: srv.Client(), now: time.Now, limits: map[string]limit{}}
			var out any
			err := c.get(t.Context(), Keys{}, "/2/users/me", nil, &out)
			if !errors.Is(err, tc.want) || err.Error() != tc.want.Error() {
				t.Fatalf("unexpected category: %v", err)
			}
		})
	}
}

func TestRetryAfterPrecedesReset(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &client{now: func() time.Time { return now }}
	for _, tc := range []struct {
		raw  string
		want time.Time
	}{
		{"42", now.Add(42 * time.Second)},
		{now.Add(time.Minute).Format(http.TimeFormat), now.Add(time.Minute)},
		{"invalid", time.Unix(2000000000, 0)},
		{"-1", time.Unix(2000000000, 0)},
	} {
		h := http.Header{"Retry-After": {tc.raw}, "X-Rate-Limit-Reset": {"2000000000"}}
		if got := c.resetOf(h); !got.Equal(tc.want) {
			t.Fatalf("%q: got %s want %s", tc.raw, got, tc.want)
		}
	}
}
