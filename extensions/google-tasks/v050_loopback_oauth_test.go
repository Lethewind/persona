package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestValidateLoopbackCallbackURL(t *testing.T) {
	valid := []string{
		"",
		"http://127.0.0.1:43210/callback",
		"http://localhost:8080/callback",
		"http://[::1]:9000/api/v1/auth/extension-loopback/token123",
		"HTTP://LOCALHOST:7777/",
		"http://127.0.0.1:1/cb",
		"http://127.0.0.1:65535/cb/path",
	}
	for _, raw := range valid {
		if err := validateLoopbackCallbackURL(raw); err != nil {
			t.Errorf("validateLoopbackCallbackURL(%q) = %v, want nil", raw, err)
		}
	}

	invalid := []string{
		"https://127.0.0.1:8080/callback",
		"https://example.com/callback",
		"http://example.com:8080/callback",
		"http://127.0.0.2:8080/callback",
		"http://0.0.0.0:8080/callback",
		"http://[::ffff:127.0.0.1]:8080/callback",
		"http://localhost.evil.com:8080/callback",
		"http://127.0.0.1/callback",
		"http://localhost/callback",
		"http://[::1]/callback",
		"http://127.0.0.1:0/callback",
		"http://127.0.0.1:65536/callback",
		"http://127.0.0.1:08080/callback",
		"http://127.0.0.1:8080",
		"http://user@127.0.0.1:8080/callback",
		"http://127.0.0.1:8080/callback#frag",
		"http://127.0.0.1:8080\\callback",
		"http://127.0.0.1:8080/call back",
		"http://127.0.0.1:8080/callback\n",
		"javascript:alert(1)",
		"http://127.0.0.1:8080/" + strings.Repeat("a", 2050),
	}
	for _, raw := range invalid {
		if err := validateLoopbackCallbackURL(raw); err == nil {
			t.Errorf("validateLoopbackCallbackURL(%q) = nil, want error", raw)
		}
	}
}

func TestLoopbackOAuthFullFlowPKCEAndInvalidState(t *testing.T) {
	for _, cb := range []string{
		"http://127.0.0.1:43210/callback",
		"http://localhost:43211/oauth/cb",
		"http://[::1]:43212/api/v1/auth/extension-loopback/tok",
	} {
		t.Run(cb, func(t *testing.T) {
			var tokenCalls atomic.Int32
			var gotRedirect, gotVerifier string

			oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tokenCalls.Add(1)
				if err := r.ParseForm(); err != nil {
					t.Errorf("parse form: %v", err)
				}
				gotRedirect = r.FormValue("redirect_uri")
				gotVerifier = r.FormValue("code_verifier")
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "SYNTH_LOOPBACK_AT",
					"refresh_token": "SYNTH_LOOPBACK_RT",
					"expires_in":    3600,
				})
			}))
			defer oauthSrv.Close()

			tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"items":[{"id":"@default","title":"My Tasks"}]}`))
			}))
			defer tasksSrv.Close()

			dir := t.TempDir()
			ts := newTokenSource(oauthConfig{
				TokenURL: oauthSrv.URL,
				AuthURL:  defaultAuthURL,
				DataDir:  dir,
			}, oauthSrv.Client())
			fakeHub := &fakeNotifier{}
			a := &app{
				client:          newClient(tasksSrv.URL, ts),
				hub:             fakeHub,
				receipts:        newWriteStore(""),
				reminders:       newReminderStore(""),
				defaultTaskList: "@default",
				timezone:        "UTC",
			}
			a.client.http = tasksSrv.Client()

			h := ext.AuthHandler(a)
			ctx := context.Background()

			// 1. Before client_json is saved, step "" still requests client_json even with callback_url.
			rawStart, _ := json.Marshal(wire.AuthStepParams{Step: "", CallbackURL: cb})
			out, err := h(ctx, "step", rawStart)
			if err != nil {
				t.Fatalf("step start: %v", err)
			}
			p1 := out.(wire.AuthPrompt)
			if p1.Step != authStepClientJSON || p1.Kind != "" {
				t.Fatalf("expected client_json prompt first, got %+v", p1)
			}

			// 2. Submitting client_json with callback_url transitions directly into loopback_oauth prompt.
			clientJSON := `{"installed":{"client_id":"cid-loopback.apps.googleusercontent.com","client_secret":"SYNTH_LOOPBACK_CS","project_id":"demo-loopback-proj","redirect_uris":["http://localhost"]}}`
			rawSave, _ := json.Marshal(wire.AuthStepParams{
				Step:        authStepClientJSON,
				Values:      map[string]string{"client_json": clientJSON},
				CallbackURL: cb,
			})
			out, err = h(ctx, "step", rawSave)
			if err != nil {
				t.Fatalf("step client_json: %v", err)
			}
			p2 := out.(wire.AuthPrompt)
			if p2.Kind != wire.AuthPromptKindLoopbackOauth || p2.Step != authStepAuthorize {
				t.Fatalf("expected loopback_oauth authorize prompt, got %+v", p2)
			}
			if p2.State == "" || p2.URL == "" || p2.ExpiresAt.IsZero() {
				t.Fatalf("loopback prompt missing state/url/expires_at: %+v", p2)
			}
			parsedAuth, err := url.Parse(p2.URL)
			if err != nil {
				t.Fatalf("parse auth url: %v", err)
			}
			if parsedAuth.Query().Get("redirect_uri") != cb {
				t.Fatalf("redirect_uri = %q, want %q", parsedAuth.Query().Get("redirect_uri"), cb)
			}
			if parsedAuth.Query().Get("state") != string(p2.State) {
				t.Fatalf("URL state = %q, prompt state = %q", parsedAuth.Query().Get("state"), p2.State)
			}
			challenge := parsedAuth.Query().Get("code_challenge")
			if challenge == "" || parsedAuth.Query().Get("code_challenge_method") != "S256" {
				t.Fatalf("missing PKCE S256 challenge in auth URL: %s", p2.URL)
			}

			// Status should report pending while awaiting loopback callback.
			st, err := a.Status(ctx)
			if err != nil || st.State != "pending" {
				t.Fatalf("expected pending status, got %+v err=%v", st, err)
			}

			// 3. Invalid state must be rejected without calling token endpoint or killing pending flow.
			for _, badVals := range []map[string]string{
				{"code": "good-code", "state": "wrong-state"},
				{"code": "good-code", "state": ""},
				{"error": "access_denied", "state": string(p2.State)},
			} {
				rawBad, _ := json.Marshal(wire.AuthStepParams{Step: authStepAuthorize, Values: badVals})
				outBad, err := h(ctx, "step", rawBad)
				if err != nil {
					t.Fatalf("bad callback err=%v", err)
				}
				pb := outBad.(wire.AuthPrompt)
				if pb.Done || pb.Error == "" {
					t.Fatalf("expected rejection for %v, got %+v", badVals, pb)
				}
			}
			if tokenCalls.Load() != 0 {
				t.Fatalf("token endpoint must not be called on invalid state/error, got %d calls", tokenCalls.Load())
			}

			// 4. Valid code + matching state completes exchange with loopback redirect_uri and PKCE verifier.
			rawFinish, _ := json.Marshal(wire.AuthStepParams{
				Step:   authStepAuthorize,
				Values: map[string]string{"code": "good-auth-code", "state": string(p2.State)},
			})
			outDone, err := h(ctx, "step", rawFinish)
			if err != nil {
				t.Fatalf("loopback finish: %v", err)
			}
			pDone := outDone.(wire.AuthPrompt)
			if !pDone.Done || pDone.Account == "" {
				t.Fatalf("expected Done=true after valid loopback callback, got %+v", pDone)
			}
			if tokenCalls.Load() != 1 {
				t.Fatalf("expected 1 token exchange call, got %d", tokenCalls.Load())
			}
			if gotRedirect != cb {
				t.Fatalf("token exchange redirect_uri = %q, want %q", gotRedirect, cb)
			}
			sum := sha256.Sum256([]byte(gotVerifier))
			if gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:]); gotChallenge != challenge {
				t.Fatalf("PKCE verifier does not match challenge: got %q want %q", gotChallenge, challenge)
			}

			// 5. Replaying the exact same code + state must be rejected (single-use anti-replay).
			outReplay, err := h(ctx, "step", rawFinish)
			if err != nil {
				t.Fatalf("replay call error: %v", err)
			}
			if pr := outReplay.(wire.AuthPrompt); pr.Done || pr.Error == "" {
				t.Fatalf("expected replay rejection, got %+v", pr)
			}
			if tokenCalls.Load() != 1 {
				t.Fatalf("replay must not hit token endpoint, got %d calls", tokenCalls.Load())
			}
		})
	}
}

func TestLoopbackOAuth403ServiceDisabledTransitionsToEnableAPI(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "SYNTH_AT_403",
			"refresh_token": "SYNTH_RT_403",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	var enabled atomic.Bool
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !enabled.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"Tasks API has not been used in project my-proj-123 before or it is disabled.","status":"PERMISSION_DENIED","errors":[{"reason":"accessNotConfigured"}],"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","metadata":{"activationUrl":"https://console.developers.google.com/apis/api/tasks.googleapis.com/overview?project=my-proj-123"}}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"@default","title":"My Tasks"}]}`))
	}))
	defer tasksSrv.Close()

	dir := t.TempDir()
	ts := newTokenSource(oauthConfig{TokenURL: oauthSrv.URL, AuthURL: defaultAuthURL, DataDir: dir}, oauthSrv.Client())
	if err := ts.savePersonalClientJSON(oauthClientCreds{
		ClientID:     "cid.apps.googleusercontent.com",
		ClientSecret: "SYNTH_CS",
		ProjectID:    "my-proj-123",
	}); err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(tasksSrv.URL, ts), hub: &fakeNotifier{}, receipts: newWriteStore(""), reminders: newReminderStore(""), defaultTaskList: "@default", timezone: "UTC"}
	a.client.http = tasksSrv.Client()

	ctx := context.Background()
	p1, err := a.StepParams(ctx, wire.AuthStepParams{Step: "", CallbackURL: "http://127.0.0.1:45555/cb"})
	if err != nil || p1.Kind != wire.AuthPromptKindLoopbackOauth || p1.State == "" {
		t.Fatalf("unexpected start prompt: %+v err=%v", p1, err)
	}

	// Callback succeeds token exchange but hits 403 SERVICE_DISABLED -> transitions to enable_api step.
	p2, err := a.StepParams(ctx, wire.AuthStepParams{
		Step:   authStepAuthorize,
		Values: map[string]string{"code": "code-403", "state": string(p1.State)},
	})
	if err != nil {
		t.Fatalf("callback step: %v", err)
	}
	if p2.Done || p2.Step != authStepEnableAPI || !strings.Contains(p2.URL, "project=my-proj-123") {
		t.Fatalf("expected enable_api prompt with project enable link, got %+v", p2)
	}
	if !ts.configured() {
		t.Fatal("token must remain encrypted and saved when Tasks API is disabled")
	}

	// Enable API and retry step -> Done: true.
	enabled.Store(true)
	p3, err := a.StepParams(ctx, wire.AuthStepParams{Step: authStepEnableAPI})
	if err != nil || !p3.Done {
		t.Fatalf("expected Done=true after enabling API, got %+v err=%v", p3, err)
	}
}

func TestLoopbackOAuthGracefulFallbackAndInvalidCallbackURL(t *testing.T) {
	dir := t.TempDir()
	ts := newTokenSource(oauthConfig{TokenURL: defaultTokenURL, AuthURL: defaultAuthURL, DataDir: dir}, nil)
	if err := ts.savePersonalClientJSON(oauthClientCreds{
		ClientID:     "cid-fallback.apps.googleusercontent.com",
		ClientSecret: "SYNTH_CS_FALLBACK",
		ProjectID:    "fallback-proj-42",
	}); err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(defaultTasksBase, ts), hub: &fakeNotifier{}, receipts: newWriteStore(""), reminders: newReminderStore(""), defaultTaskList: "@default", timezone: "UTC"}

	// 1. Empty callback_url gracefully falls back to legacy Personal Mode fields step.
	p, err := a.StepParams(context.Background(), wire.AuthStepParams{Step: ""})
	if err != nil {
		t.Fatalf("fallback step: %v", err)
	}
	if p.Kind != "" || p.Step != authStepAuthorize || len(p.Fields) != 1 || p.Fields[0].Name != "callback_input" {
		t.Fatalf("expected legacy callback_input step when callback_url empty, got %+v", p)
	}
	if !strings.Contains(p.Hint, "project=fallback-proj-42") {
		t.Fatalf("expected project direct enable link in fallback hint, got %q", p.Hint)
	}
	u, err := url.Parse(p.URL)
	if err != nil || u.Query().Get("redirect_uri") != defaultRedirectURI {
		t.Fatalf("expected default redirect_uri %q in fallback, got %q", defaultRedirectURI, p.URL)
	}

	// 2. Non-loopback callback_url must be rejected with typed ext.Error.
	_, err = a.StepParams(context.Background(), wire.AuthStepParams{
		Step:        "",
		CallbackURL: "https://evil.example.com/steal",
	})
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != "invalid" {
		t.Fatalf("expected ext.Error invalid for non-loopback callback_url, got %v", err)
	}

	// 3. Expired loopback state is rejected.
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	pLB, err := a.StepParams(context.Background(), wire.AuthStepParams{
		Step:        "",
		CallbackURL: "http://127.0.0.1:49999/cb",
	})
	if err != nil || pLB.Kind != wire.AuthPromptKindLoopbackOauth {
		t.Fatalf("start loopback: %+v %v", pLB, err)
	}
	now = now.Add(oauthFlowTTL + time.Second)
	pExp, err := a.StepParams(context.Background(), wire.AuthStepParams{
		Step:   authStepAuthorize,
		Values: map[string]string{"code": "late-code", "state": string(pLB.State)},
	})
	if err != nil || pExp.Done || pExp.Error == "" {
		t.Fatalf("expected expired state rejection, got %+v err=%v", pExp, err)
	}
}
