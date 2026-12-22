package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestGoogleErrorParsing403And401(t *testing.T) {
	t.Run("403_accessNotConfigured_SERVICE_DISABLED", func(t *testing.T) {
		body := []byte(`{
			"error": {
				"code": 403,
				"message": "Google Tasks API has not been used in project 999888777 before or it is disabled. Enable it by visiting https://console.cloud.google.com/apis/api/tasks.googleapis.com/overview?project=999888777 then retry.",
				"status": "PERMISSION_DENIED",
				"errors": [{"reason": "accessNotConfigured", "domain": "usageLimits"}],
				"details": [{
					"@type": "type.googleapis.com/google.rpc.ErrorInfo",
					"reason": "SERVICE_DISABLED",
					"metadata": {
						"activationUrl": "https://console.cloud.google.com/apis/api/tasks.googleapis.com/overview?project=999888777",
						"service": "tasks.googleapis.com"
					}
				}]
			}
		}`)
		err := parseGoogleAPIError(http.StatusForbidden, body, "SECRET_VAL")
		if !errors.Is(err, errServiceDisabled) {
			t.Fatalf("expected errServiceDisabled, got %v", err)
		}
		if errors.Is(err, errAuth) {
			t.Fatalf("HTTP 403 SERVICE_DISABLED must NEVER map to errAuth: %v", err)
		}
		var apiErr *googleAPIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("expected *googleAPIError, got %T", err)
		}
		if apiErr.ActivationURL != "https://console.cloud.google.com/apis/api/tasks.googleapis.com/overview?project=999888777" {
			t.Fatalf("unexpected activationUrl: %q", apiErr.ActivationURL)
		}
		if !strings.Contains(err.Error(), "SERVICE_DISABLED") {
			t.Fatalf("expected SERVICE_DISABLED in error text: %v", err)
		}
	})

	t.Run("403_insufficientPermissions", func(t *testing.T) {
		body := []byte(`{
			"error": {
				"code": 403,
				"message": "Request had insufficient authentication scopes.",
				"status": "PERMISSION_DENIED",
				"details": [{"reason": "ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]
			}
		}`)
		err := parseGoogleAPIError(http.StatusForbidden, body)
		if !errors.Is(err, errInsufficientScope) {
			t.Fatalf("expected errInsufficientScope, got %v", err)
		}
		if errors.Is(err, errAuth) {
			t.Fatalf("HTTP 403 scope error must NOT map to errAuth: %v", err)
		}
	})

	t.Run("403_generic_forbidden_not_errAuth", func(t *testing.T) {
		body := []byte(`{"error":{"code":403,"message":"Forbidden by policy","status":"PERMISSION_DENIED"}}`)
		err := parseGoogleAPIError(http.StatusForbidden, body)
		if !errors.Is(err, errForbidden) {
			t.Fatalf("expected errForbidden, got %v", err)
		}
		if errors.Is(err, errAuth) {
			t.Fatalf("HTTP 403 must NEVER map to errAuth: %v", err)
		}
	})

	t.Run("400_oauth_invalid_grant_with_redaction", func(t *testing.T) {
		body := []byte(`{"error":"invalid_grant","error_description":"Token has been expired or revoked. GOCSPX-secret123 ya29.abc123"}`)
		err := parseGoogleOAuthError(http.StatusBadRequest, body, "MY_SECRET_TOKEN")
		if !errors.Is(err, errAuth) {
			t.Fatalf("expected errAuth for invalid_grant, got %v", err)
		}
		s := err.Error()
		if !strings.Contains(s, "invalid_grant") || !strings.Contains(s, "expired or revoked") {
			t.Fatalf("expected invalid_grant details, got %q", s)
		}
		if strings.Contains(s, "GOCSPX-secret123") || strings.Contains(s, "ya29.abc123") {
			t.Fatalf("failed to redact Google secret/token pattern: %q", s)
		}
	})

	t.Run("unsafe_activation_url_rejected", func(t *testing.T) {
		body := []byte(`{
			"error": {
				"code": 403,
				"message": "Google Tasks API has not been used in project 123 before or it is disabled.",
				"details": [{"reason":"SERVICE_DISABLED","metadata":{"activationUrl":"https://evil.example/phish"}}]
			}
		}`)
		err := parseGoogleAPIError(http.StatusForbidden, body)
		var apiErr *googleAPIError
		if !errors.As(err, &apiErr) || apiErr.ActivationURL != "" {
			t.Fatalf("unsafe activationUrl must be dropped, got %+v", apiErr)
		}
	})
}

func TestPageNever502OnAPIErrorsAndAuthStatusDistinguishes403(t *testing.T) {
	cases := []struct {
		name            string
		oauthStatus     int
		oauthBody       string
		listsStatus     int
		listsBody       string
		tasksStatus     int
		tasksBody       string
		wantText        string
		wantEnableLink  bool
		wantAuthState   string
		wantConnectorSt string
	}{
		{
			name:            "cachedLists_403_SERVICE_DISABLED",
			oauthStatus:     http.StatusOK,
			oauthBody:       `{"access_token":"tok-1","expires_in":3600}`,
			listsStatus:     http.StatusForbidden,
			listsBody:       `{"error":{"code":403,"message":"Google Tasks API has not been used in project 12345 before or it is disabled.","status":"PERMISSION_DENIED","errors":[{"reason":"accessNotConfigured"}],"details":[{"reason":"SERVICE_DISABLED","metadata":{"activationUrl":"https://console.cloud.google.com/apis/api/tasks.googleapis.com/overview?project=12345"}}]}}`,
			wantText:        "SERVICE_DISABLED",
			wantEnableLink:  true,
			wantAuthState:   "signed_in",
			wantConnectorSt: "error",
		},
		{
			name:            "listTasks_403_insufficientPermissions",
			oauthStatus:     http.StatusOK,
			oauthBody:       `{"access_token":"tok-1","expires_in":3600}`,
			listsStatus:     http.StatusOK,
			listsBody:       `{"items":[{"id":"l1","title":"Default"}]}`,
			tasksStatus:     http.StatusForbidden,
			tasksBody:       `{"error":{"code":403,"message":"Request had insufficient authentication scopes.","details":[{"reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`,
			wantText:        "ACCESS_TOKEN_SCOPE_INSUFFICIENT",
			wantEnableLink:  false,
			wantAuthState:   "signed_in",
			wantConnectorSt: "error",
		},
		{
			name:            "oauth_400_invalid_grant",
			oauthStatus:     http.StatusBadRequest,
			oauthBody:       `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`,
			wantText:        "invalid_grant",
			wantEnableLink:  false,
			wantAuthState:   "expired",
			wantConnectorSt: "not_signed_in",
		},
		{
			name:            "tasks_401_persistent",
			oauthStatus:     http.StatusOK,
			oauthBody:       `{"access_token":"tok-bad","expires_in":3600}`,
			listsStatus:     http.StatusUnauthorized,
			listsBody:       `{"error":{"code":401,"message":"Invalid Credentials","status":"UNAUTHENTICATED"}}`,
			wantText:        "Invalid Credentials",
			wantEnableLink:  false,
			wantAuthState:   "expired",
			wantConnectorSt: "not_signed_in",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.oauthStatus)
				_, _ = w.Write([]byte(tc.oauthBody))
			}))
			defer oauthSrv.Close()

			tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/users/@me/lists":
					w.WriteHeader(tc.listsStatus)
					_, _ = w.Write([]byte(tc.listsBody))
				case "/lists/l1/tasks":
					w.WriteHeader(tc.tasksStatus)
					_, _ = w.Write([]byte(tc.tasksBody))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer tasksSrv.Close()

			a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
			v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", TZ: "UTC"}})
			if err != nil {
				t.Fatalf("page.render MUST NOT return error (would cause HTTP 502), got: %v", err)
			}
			if v == nil {
				t.Fatalf("page.render returned nil view")
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("wire.CheckView failed on diagnostic view: %v", err)
			}
			if dropped := wire.StripAssistantFieldsForPage(v); len(dropped) != 0 {
				t.Fatalf("diagnostic view has unsupported assistant fields: %v", dropped)
			}

			raw, _ := json.Marshal(v)
			s := string(raw)
			if !strings.Contains(s, tc.wantText) {
				t.Fatalf("diagnostic view missing expected error %q: %s", tc.wantText, s)
			}
			for _, actID := range []string{"refresh", "oauth-reauth", "oauth-setup-personal", "oauth-disconnect"} {
				if !strings.Contains(s, actID) {
					t.Fatalf("diagnostic view missing recovery action %q: %s", actID, s)
				}
			}

			foundEnableLink := false
			for _, sec := range v.Sections {
				for _, item := range sec.Items {
					if item.Type == wire.ComponentLink && strings.HasPrefix(item.URL, "https://console.cloud.google.com/apis/") {
						foundEnableLink = true
					}
					if item.Type == wire.ComponentText && strings.Contains(item.Text, "https://accounts.google.com/o/oauth2/") {
						t.Fatalf("page must not render naked long OAuth URL text: %q", item.Text)
					}
				}
			}
			if foundEnableLink != tc.wantEnableLink {
				t.Fatalf("enable Tasks API link mismatch: got %v, want %v", foundEnableLink, tc.wantEnableLink)
			}

			authSt, err := a.Status(context.Background())
			if err != nil {
				t.Fatalf("auth.Status: %v", err)
			}
			if authSt.State != tc.wantAuthState {
				t.Fatalf("auth.Status state=%q, want %q (msg=%q)", authSt.State, tc.wantAuthState, authSt.Message)
			}
			if !strings.Contains(authSt.Message, tc.wantText) {
				t.Fatalf("auth.Status message missing %q: %q", tc.wantText, authSt.Message)
			}
			connSt := a.status()
			if connSt["state"] != tc.wantConnectorSt {
				t.Fatalf("connector status state=%v, want %q", connSt["state"], tc.wantConnectorSt)
			}
		})
	}
}

func TestManifestV040PurePersonalNoLegacyConfigOrSecrets(t *testing.T) {
	var m struct {
		ID            string `json:"id"`
		Version       string `json:"version"`
		Configuration struct {
			Properties map[string]any `json:"properties"`
		} `json:"configuration"`
		Secrets     []any `json:"secrets"`
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if m.ID != "google-tasks" || m.Version != "0.5.4" {
		t.Fatalf("unexpected id/version: %s %s", m.ID, m.Version)
	}
	if len(m.Secrets) != 0 {
		t.Fatalf("v0.4.0 must have zero legacy secrets, got %v", m.Secrets)
	}
	if len(m.Configuration.Properties) != 4 {
		t.Fatalf("v0.5.2 must declare 4 configuration properties (default_tasklist + 3 reminder settings), got %v", m.Configuration.Properties)
	}
	if _, ok := m.Configuration.Properties["default_tasklist"]; !ok {
		t.Fatalf("missing default_tasklist in configuration.properties")
	}
	for _, forbidden := range []string{"client_id", "oauth_redirect_uri", "client_secret", "refresh_token"} {
		if _, ok := m.Configuration.Properties[forbidden]; ok {
			t.Fatalf("deprecated legacy config key %q still present in manifest", forbidden)
		}
	}
	// Verify oauthConnectView has no naked long URL in ComponentText
	ts := newTestTokenSource(t, "", "cid.apps.googleusercontent.com", "SYNTH_SECRET", "", "", defaultTokenURL)
	a := &app{client: newClient(defaultTasksBase, ts), hub: &fakeNotifier{}, receipts: newWriteStore(""), defaultTaskList: "@default", timezone: "UTC"}
	res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", TZ: "UTC", Action: "oauth-start"}})
	if err != nil {
		t.Fatalf("oauth-start: %v", err)
	}
	for _, sec := range res.View.Sections {
		for _, item := range sec.Items {
			if item.Type == wire.ComponentText && strings.Contains(item.Text, "https://accounts.google.com/") {
				t.Fatalf("oauthConnectView must not contain naked long OAuth URL text: %q", item.Text)
			}
		}
	}
}
