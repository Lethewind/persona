package healthstatus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type testCaller struct {
	t      *testing.T
	status assistantwire.GitHubAuthStatus
	calls  int
}

func (c *testCaller) Call(_ context.Context, method string, _ any, out any) error {
	c.calls++
	if method != assistantwire.MethodGitHubAuthStatus {
		return errors.New("unexpected bus method")
	}
	target, ok := out.(*assistantwire.GitHubAuthStatus)
	if !ok {
		return errors.New("unexpected bus response type")
	}
	*target = c.status
	return nil
}

func testStatus() assistantwire.GitHubAuthStatus {
	return assistantwire.GitHubAuthStatus{
		State: assistantwire.GitHubAuthMissing, Reason: "cli_not_found",
		CheckedAt: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC),
	}
}

func readHealth(t *testing.T, token string, public bool, authorize AuthorizeFunc, proof ProofFunc, caller *testCaller) (*httptest.ResponseRecorder, *assistantwire.GitHubAuthStatus) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	Write(rec, req, public, Metadata{hubID: "hub", hubName: "Hub", updateConfirmed: true}, authorize, proof, caller)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d, want 200", rec.Code)
	}
	var body struct {
		GitHubAuthStatus *assistantwire.GitHubAuthStatus `json:"github_auth_status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return rec, body.GitHubAuthStatus
}

func TestAuthenticatedHealthIncludesGitHubAuthStatus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		token     string
		principal Principal
		public    bool
	}{
		{name: "user", token: "valid-user", principal: Principal{id: "device"}, public: true},
		{name: "extension without assistant scope", token: "valid-extension", principal: Principal{id: "extension:health-reader", extension: true, manager: "assistant"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caller := &testCaller{t: t, status: testStatus()}
			authorize := func(_ context.Context, token string) (Principal, bool) {
				return tc.principal, token == tc.token
			}
			rec, got := readHealth(t, tc.token, tc.public, authorize, func(*http.Request, string, string, string) bool { return true }, caller)
			if got == nil || *got != caller.status || caller.calls != 1 {
				t.Fatalf("authenticated health GitHub status = %+v, calls=%d", got, caller.calls)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("authenticated health cache control = %q, want no-store", rec.Header().Get("Cache-Control"))
			}
			if strings.Contains(rec.Body.String(), tc.token) {
				t.Fatal("health response contained the presented credential")
			}
		})
	}
}

func TestUnauthenticatedHealthOmitsGitHubAuthStatus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		token     string
		principal Principal
		ok        bool
	}{
		{name: "anonymous"},
		{name: "invalid token", token: "invalid"},
		{name: "public local-only credential", token: "local-only", principal: Principal{}, ok: true},
		{name: "public extension without proof", token: "extension", principal: Principal{id: "extension:health-reader", extension: true, manager: "assistant"}, ok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caller := &testCaller{t: t, status: testStatus()}
			authorize := func(_ context.Context, token string) (Principal, bool) {
				return tc.principal, tc.ok && token == tc.token
			}
			rec, got := readHealth(t, tc.token, true, authorize, func(*http.Request, string, string, string) bool { return false }, caller)
			if got != nil || caller.calls != 0 || strings.Contains(rec.Body.String(), "github_auth_status") {
				t.Fatalf("unauthenticated health exposed GitHub status: %+v, calls=%d, body=%s", got, caller.calls, rec.Body.String())
			}
		})
	}
}
