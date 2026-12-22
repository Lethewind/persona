package x

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestConnectionClassificationWithoutSavedSideEffects(t *testing.T) {
	for _, tc := range []struct {
		status         int
		body, category string
	}{
		{200, `{"data":{"id":"1234","username":"example"}}`, "ok"},
		{200, `{"errors":[{"title":"not found"}]}`, "account_not_found"},
		{401, `{"detail":"synthetic-bearer"}`, "invalid_credentials"},
		{402, `{"title":"CreditsDepleted"}`, "credits_depleted"},
		{403, `{"type":"client-not-enrolled"}`, "insufficient_permission"},
		{403, `{"type":"unsupported-authentication"}`, "insufficient_permission"},
		{403, `{"detail":"bookmark.read"}`, "insufficient_permission"},
		{429, `{"title":"RateLimitExceeded"}`, "rate_limited"},
		{429, `{"title":"UsageCapExceeded"}`, "usage_cap_exceeded"},
	} {
		t.Run(fmt.Sprintf("%s-%s", tc.category, tc.body), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/2/users/by/username/X" {
					t.Error("unexpected probe endpoint")
				}
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			dir := t.TempDir()
			c := New(Settings{}, Options{Base: server.URL, Locale: "en", DataDir: dir})
			c.keys = Keys{AuthMode: "bearer", BearerToken: "synthetic-bearer"}
			c.secrets = &bearerSecrets{raw: []byte("unchanged")}
			c.state.BudgetUsed = 17
			before, _ := json.Marshal(c.state)
			result := c.TestConnection(context.Background())
			after, _ := json.Marshal(c.state)
			if result.Category != tc.category || result.Message == "" || result.Ok != (tc.category == "ok") {
				t.Fatalf("result %+v", result)
			}
			if strings.Contains(result.Message, "synthetic-bearer") {
				t.Fatal("probe leaked credentials")
			}
			if string(before) != string(after) || len(c.api.limits) != 0 || string(c.secrets.(*bearerSecrets).raw) != "unchanged" {
				t.Fatal("probe changed state")
			}
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 0 {
				t.Fatal("probe wrote data")
			}
		})
	}
}

func TestConnectionDoesNotRotateExpiredOAuthCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/2/users/me" {
			t.Error("probe attempted token rotation")
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	c := New(Settings{AuthMode: "oauth2"}, Options{Base: server.URL, Locale: "en"})
	c.keys = Keys{AuthMode: "oauth2", ClientID: "synthetic-client", AccessToken: "expired-access", RefreshToken: "synthetic-refresh", ExpiresAt: time.Now().Add(-time.Hour)}
	result := c.TestConnection(context.Background())
	if result.Category != "invalid_credentials" || c.keys.RefreshToken != "synthetic-refresh" {
		t.Fatal("expired probe rotated credentials")
	}
}
