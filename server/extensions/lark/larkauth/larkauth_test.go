package larkauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/larkauth/internal/wire"
)

func TestAuthorizationAndExpiry(t *testing.T) {
	const redirect = "https://hub.example.com/callback"
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /open-apis/authen/v2/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		var grant map[string]string
		if err := json.NewDecoder(r.Body).Decode(&grant); err != nil {
			t.Error(err)
			return
		}
		switch calls.Add(1) {
		case 1:
			if grant["grant_type"] != "authorization_code" || grant["code_verifier"] != verifier || grant["redirect_uri"] != redirect {
				t.Error("code exchange does not match the authorization request")
			}
			_, _ = w.Write([]byte(`{"access_token":"short","refresh_token":"grant","refresh_token_expires_in":600}`))
		case 2:
			if grant["grant_type"] != "refresh_token" || grant["refresh_token"] != "grant" {
				t.Error("refresh did not use the original grant")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":20064,"error":"invalid_grant","msg":"synthetic-private-message"}`))
		default:
			t.Error("single-use grant retried")
		}
	})
	mux.HandleFunc("GET /open-apis/authen/v1/user_info", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer short" {
			t.Error("identity request missing the issued token")
		}
		_, _ = w.Write([]byte(`{"data":{"open_id":"ou_owner","tenant_key":"tenant"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	app := App{AppID: "cli_test", AppSecret: "synthetic", Open: srv.URL, Accounts: srv.URL}
	page, err := url.Parse(AuthorizeURL(app.Accounts, string(app.AppID), redirect, "a+b", verifier, []string{"read", " ", "read", "offline_access"}))
	if err != nil {
		t.Fatal(err)
	}
	q := page.Query()
	if q.Get("code_challenge") != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" || q.Get("state") != "a+b" ||
		q.Get("scope") != "read offline_access" || strings.Contains(page.String(), verifier) {
		t.Fatal("incorrect authorization challenge, state or scopes")
	}
	client := NewClient(srv.Client(), func() time.Time { return now }, app, nil)
	tok, err := client.Exchange(t.Context(), "code", redirect, verifier)
	if err != nil || tok.OpenID != "ou_owner" || tok.TenantKey != "tenant" || !tok.ExpiresAt.Equal(now) ||
		!tok.RefreshExpiresAt.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("wrong owner or expiry for missing expires_in: %v", err)
	}
	_, err = client.Refresh(t.Context(), tok.RefreshToken)
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != wire.ErrKindInvalidGrant || failure.Code != 20064 ||
		strings.Contains(err.Error(), "synthetic-private-message") || calls.Load() != 2 {
		t.Fatal("revocation was lost, retried or leaked provider text")
	}
}

func TestCLIIdentityUsesTheCurrentClock(t *testing.T) {
	const raw = `{"app_id":"cli_test","missingScopes":["write"],"user":{"open_id":"ou_owner",
		"user_name":"Test","status":"needs-refresh","token_status":"needs_refresh","scope":"read read",
		"missing_scopes":["write","share"],"expires_at":"2025-12-31T23:00:00Z","refresh_expires_at":"2026-01-01T00:00:00Z"}}`
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	before, err := DecodeCLI([]byte(raw), at.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !before.LoggedIn || before.Expired || before.AppID != "cli_test" || before.OpenID != "ou_owner" ||
		!slices.Equal(before.GrantedScopes, []string{"read"}) || !slices.Equal(before.MissingScopes, []string{"write", "share"}) {
		t.Fatalf("legacy refreshable login: %+v", before)
	}
	if got, err := DecodeCLI([]byte(raw), at); err != nil || got.LoggedIn || !got.Expired {
		t.Fatal("cached report stayed signed in at refresh expiry")
	}
}

func TestCLIBrand(t *testing.T) {
	for domain, want := range map[string]string{"": "feishu", "feishu": "feishu", " LARK ": "lark", "larksuite": "lark",
		"https://open.larksuite.com/": "lark", "https://open.example.com": "feishu"} {
		if got := CLIBrand(domain); got != want {
			t.Errorf("brand for %q = %q, want %q", domain, got, want)
		}
	}
}

func TestTokenErrorPreservesNumericCodeAndRedactsProviderText(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantCode int
		wantMsg  string
	}{
		{
			name:     "expired code with oauth error",
			status:   http.StatusBadRequest,
			body:     `{"code":20037,"error":"invalid_grant","error_description":"leaked-refresh-token ou_private"}`,
			wantCode: 20037,
			wantMsg:  "invalid_grant (code 20037)",
		},
		{
			name:     "revoked code with oauth error",
			status:   http.StatusBadRequest,
			body:     `{"code":20064,"error":"invalid_grant","msg":"leaked-refresh-token"}`,
			wantCode: 20064,
			wantMsg:  "invalid_grant (code 20064)",
		},
		{
			name:     "rotation conflict code with oauth error",
			status:   http.StatusBadRequest,
			body:     `{"code":20073,"error":"invalid_grant","error_description":"already used leaked-refresh-token"}`,
			wantCode: 20073,
			wantMsg:  "invalid_grant (code 20073)",
		},
		{
			name:     "invalid token code without oauth error",
			status:   http.StatusBadRequest,
			body:     `{"code":20074,"msg":"invalid leaked-refresh-token"}`,
			wantCode: 20074,
			wantMsg:  "HTTP 400, code 20074",
		},
		{
			name:     "http 200 business error with oauth slug and numeric code",
			status:   http.StatusOK,
			body:     `{"code":20073,"error":"invalid_grant","msg":"leaked-refresh-token ou_private"}`,
			wantCode: 20073,
			wantMsg:  "invalid_grant (code 20073)",
		},
		{
			name:     "http 200 business error with numeric code only",
			status:   http.StatusOK,
			body:     `{"code":20037,"msg":"expired leaked-refresh-token"}`,
			wantCode: 20037,
			wantMsg:  "HTTP 200, code 20037",
		},
		{
			name:     "oauth error without numeric code",
			status:   http.StatusBadRequest,
			body:     `{"error":"invalid_grant","error_description":"leaked-refresh-token"}`,
			wantCode: 0,
			wantMsg:  "invalid_grant",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			app := App{AppID: "cli_test", AppSecret: "synthetic-app-secret", Open: srv.URL, Accounts: srv.URL}
			client := NewClient(srv.Client(), time.Now, app, nil)
			_, err := client.Refresh(t.Context(), "leaked-refresh-token")
			var failure *Error
			if !errors.As(err, &failure) {
				t.Fatalf("expected *Error, got %T (%v)", err, err)
			}
			if failure.Kind != wire.ErrKindInvalidGrant || failure.Code != tc.wantCode || failure.Msg != tc.wantMsg {
				t.Fatalf("got kind=%q code=%d msg=%q, want kind=%q code=%d msg=%q",
					failure.Kind, failure.Code, failure.Msg, wire.ErrKindInvalidGrant, tc.wantCode, tc.wantMsg)
			}
			if tc.wantCode != 0 && !strings.Contains(failure.Error(), fmt.Sprintf("code %d", tc.wantCode)) {
				t.Fatalf("Error() missing numeric code %d: %q", tc.wantCode, failure.Error())
			}
			for _, secret := range []string{"leaked-refresh-token", "ou_private", "synthetic-app-secret"} {
				if strings.Contains(failure.Error(), secret) || strings.Contains(failure.Msg, secret) {
					t.Fatalf("diagnostic leaked %q: %q", secret, failure.Error())
				}
			}
		})
	}
}

func TestFormatErrorDetail(t *testing.T) {
	cases := []struct {
		kind string
		code int
		msg  string
		want string
	}{
		{"invalid_grant", 20064, "invalid_grant (code 20064)", "invalid_grant: invalid_grant (code 20064)"},
		{"invalid_grant", 20037, "HTTP 400, code 20037", "invalid_grant: HTTP 400, code 20037"},
		{"invalid_grant", 20073, "invalid_grant", "invalid_grant: invalid_grant (code 20073)"},
		{"invalid_grant", 20074, "", "invalid_grant: code 20074"},
		{"invalid_grant", 0, "invalid_grant", "invalid_grant: invalid_grant"},
	}
	for _, tc := range cases {
		if got := FormatErrorDetail(tc.kind, tc.code, tc.msg); got != tc.want {
			t.Errorf("FormatErrorDetail(%q, %d, %q) = %q, want %q", tc.kind, tc.code, tc.msg, got, tc.want)
		}
	}
}

func TestRefreshTokenAndPersistTokenDurability(t *testing.T) {
	t.Run("RefreshToken aborts before calling when parent ctx already canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		called := false
		_, err := RefreshToken(ctx, func(context.Context) (string, error) {
			called = true
			return "ok", nil
		})
		if !errors.Is(err, context.Canceled) || called {
			t.Fatalf("got err=%v called=%v, want context.Canceled with called=false", err, called)
		}
	})

	t.Run("RefreshToken detaches mid-flight parent cancellation with bounded deadline", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		got, err := RefreshToken(ctx, func(rctx context.Context) (string, error) {
			cancel()
			if rctx.Err() != nil {
				return "", fmt.Errorf("detached ctx unexpectedly canceled: %w", rctx.Err())
			}
			if _, ok := rctx.Deadline(); !ok {
				return "", errors.New("detached refresh ctx missing deadline")
			}
			return "rotated", nil
		})
		if err != nil || got != "rotated" {
			t.Fatalf("got (%q, %v), want (rotated, nil)", got, err)
		}
	})

	t.Run("PersistToken detaches canceled parent ctx and retries transient failures", func(t *testing.T) {
		prev := persistTokenBackoff
		persistTokenBackoff = []time.Duration{time.Millisecond, time.Millisecond}
		t.Cleanup(func() { persistTokenBackoff = prev })

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var attempts atomic.Int32
		err := PersistToken(ctx, func(attemptCtx context.Context) (struct{}, error) {
			if attemptCtx.Err() != nil {
				return struct{}{}, fmt.Errorf("attempt ctx canceled: %w", attemptCtx.Err())
			}
			if _, ok := attemptCtx.Deadline(); !ok {
				return struct{}{}, errors.New("attempt ctx missing deadline")
			}
			if attempts.Add(1) == 1 {
				return struct{}{}, errors.New("transient db timeout")
			}
			return struct{}{}, nil
		}, nil)
		if err != nil || attempts.Load() != 2 {
			t.Fatalf("got err=%v attempts=%d, want nil with 2 attempts", err, attempts.Load())
		}
	})

	t.Run("PersistToken stops immediately on terminal error", func(t *testing.T) {
		sentinel := errors.New("no binding")
		var attempts atomic.Int32
		err := PersistToken(t.Context(), func(context.Context) (struct{}, error) {
			attempts.Add(1)
			return struct{}{}, sentinel
		}, sentinel)
		if !errors.Is(err, sentinel) || attempts.Load() != 1 {
			t.Fatalf("got err=%v attempts=%d, want sentinel with 1 attempt", err, attempts.Load())
		}
	})

	t.Run("PersistToken returns last error after exhausting retries", func(t *testing.T) {
		prev := persistTokenBackoff
		persistTokenBackoff = []time.Duration{time.Millisecond, time.Millisecond}
		t.Cleanup(func() { persistTokenBackoff = prev })

		var attempts atomic.Int32
		err := PersistToken(t.Context(), func(context.Context) (struct{}, error) {
			return struct{}{}, fmt.Errorf("attempt %d failed", attempts.Add(1))
		}, nil)
		if err == nil || attempts.Load() != persistTokenAttempts || !strings.Contains(err.Error(), fmt.Sprintf("attempt %d failed", persistTokenAttempts)) {
			t.Fatalf("got err=%v attempts=%d, want attempt %d failed", err, attempts.Load(), persistTokenAttempts)
		}
	})
}

func TestDeviceBeginPreservesStatusAndNumericCode(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantKind wire.ErrorKind
		wantCode int
		wantMsg  string
	}{
		{
			name:     "http 400 numeric code without oauth slug keeps status and code",
			status:   http.StatusBadRequest,
			body:     `{"code":20037,"msg":"sensitive-secret-text"}`,
			wantKind: wire.ErrKindOther,
			wantCode: 20037,
			wantMsg:  "HTTP 400, code 20037",
		},
		{
			name:     "http 200 numeric code with unknown oauth slug keeps status and code",
			status:   http.StatusOK,
			body:     `{"code":20064,"error":"provider_specific_slug","msg":"sensitive-secret-text"}`,
			wantKind: wire.ErrKindOther,
			wantCode: 20064,
			wantMsg:  "HTTP 200, code 20064",
		},
		{
			name:     "allowlisted oauth slug combines numeric code",
			status:   http.StatusBadRequest,
			body:     `{"code":20064,"error":"invalid_scope","error_description":"sensitive-secret-text"}`,
			wantKind: wire.ErrKindScope,
			wantCode: 20064,
			wantMsg:  "invalid_scope (code 20064)",
		},
		{
			name:     "http 200 missing device code uses fallback message",
			status:   http.StatusOK,
			body:     `{"code":0}`,
			wantKind: wire.ErrKindOther,
			wantCode: 0,
			wantMsg:  "no device code or page in the answer",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			app := App{AppID: "cli_test", AppSecret: "synthetic-app-secret", Open: srv.URL, Accounts: srv.URL}
			client := NewClient(srv.Client(), time.Now, app, nil)
			_, err := client.DeviceBegin(t.Context(), []string{"offline_access"})
			var failure *Error
			if !errors.As(err, &failure) {
				t.Fatalf("expected *Error, got %T (%v)", err, err)
			}
			if failure.Kind != tc.wantKind || failure.Code != tc.wantCode || failure.Msg != tc.wantMsg {
				t.Fatalf("got kind=%q code=%d msg=%q, want kind=%q code=%d msg=%q",
					failure.Kind, failure.Code, failure.Msg, tc.wantKind, tc.wantCode, tc.wantMsg)
			}
			if strings.Contains(failure.Error(), "sensitive-secret-text") || strings.Contains(failure.Error(), "synthetic-app-secret") {
				t.Fatalf("diagnostic leaked provider text or secret: %q", failure.Error())
			}
		})
	}
}

func TestPreserveReauthErrorAndSealTokenPair(t *testing.T) {
	const prev = "invalid_grant: invalid_grant (code 20073)"
	if got := PreserveReauthError(prev, "context canceled", context.Canceled); got != prev {
		t.Fatalf("PreserveReauthError(Canceled) = %q, want %q", got, prev)
	}
	if got := PreserveReauthError(prev, "context deadline exceeded", context.DeadlineExceeded); got != prev {
		t.Fatalf("PreserveReauthError(DeadlineExceeded) = %q, want %q", got, prev)
	}
	if got := PreserveReauthError(prev, "transient: boom", errors.New("boom")); got != "transient: boom" {
		t.Fatalf("PreserveReauthError(other) = %q, want transient: boom", got)
	}
	if got := PreserveReauthError("", "context canceled", context.Canceled); got != "context canceled" {
		t.Fatalf("PreserveReauthError(empty prev) = %q, want context canceled", got)
	}

	a, r, err := SealTokenPair("acc", "ref", func(s string) (string, error) { return "sealed:" + s, nil })
	if err != nil || a != "sealed:acc" || r != "sealed:ref" {
		t.Fatalf("SealTokenPair = (%q, %q, %v), want (sealed:acc, sealed:ref, nil)", a, r, err)
	}
	boom := errors.New("seal failed")
	if _, _, err := SealTokenPair("acc", "ref", func(s string) (string, error) {
		if s == "ref" {
			return "", boom
		}
		return "sealed:" + s, nil
	}); !errors.Is(err, boom) {
		t.Fatalf("SealTokenPair error = %v, want %v", err, boom)
	}
}
