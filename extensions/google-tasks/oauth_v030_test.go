package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestParseGoogleClientJSON(t *testing.T) {
	installedRaw := `{
		"installed": {
			"client_id": "123456-installed.apps.googleusercontent.com",
			"project_id": "demo-project",
			"auth_uri": "https://accounts.google.com/o/oauth2/auth",
			"token_uri": "https://oauth2.googleapis.com/token",
			"client_secret": "GOCSPX-SYNTH_INSTALLED_SECRET",
			"redirect_uris": ["http://localhost"]
		}
	}`
	creds, err := parseGoogleClientJSON(installedRaw)
	if err != nil {
		t.Fatalf("parse installed: %v", err)
	}
	if creds.ClientType != "installed" || creds.ClientID != "123456-installed.apps.googleusercontent.com" || creds.ClientSecret != "GOCSPX-SYNTH_INSTALLED_SECRET" || creds.RedirectURI != "http://localhost" {
		t.Fatalf("unexpected installed creds: %+v", creds)
	}

	webRaw := `{
		"web": {
			"client_id": "123456-web.apps.googleusercontent.com",
			"client_secret": "GOCSPX-SYNTH_WEB_SECRET",
			"redirect_uris": ["http://127.0.0.1:8080/oauth/callback"]
		}
	}`
	webCreds, err := parseGoogleClientJSON(webRaw)
	if err != nil {
		t.Fatalf("parse web: %v", err)
	}
	if webCreds.ClientType != "web" || webCreds.RedirectURI != "http://127.0.0.1:8080/oauth/callback" || webCreds.AuthURI != defaultAuthURL || webCreds.TokenURI != defaultTokenURL {
		t.Fatalf("unexpected web creds: %+v", webCreds)
	}

	// Error cases must return clear Chinese messages and NEVER leak secret material.
	const canarySecret = "SUPER_SENSITIVE_CANARY_SECRET_999"
	badCases := []struct {
		name string
		raw  string
	}{
		{"empty", "   "},
		{"invalid_json", `{"installed": {"client_secret": "` + canarySecret + `"`},
		{"missing_wrapper", `{"client_id":"a","client_secret":"` + canarySecret + `"}`},
		{"missing_client_id", `{"installed":{"client_secret":"` + canarySecret + `"}}`},
		{"missing_client_secret", `{"installed":{"client_id":"abc.apps.googleusercontent.com"}}`},
		{"bad_auth_uri", `{"installed":{"client_id":"abc","client_secret":"` + canarySecret + `","auth_uri":"http://evil.example/auth"}}`},
		{"bad_token_uri", `{"installed":{"client_id":"abc","client_secret":"` + canarySecret + `","token_uri":"javascript:alert(1)"}}`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseGoogleClientJSON(tc.raw)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if strings.Contains(err.Error(), canarySecret) {
				t.Fatalf("error message leaked secret: %q", err.Error())
			}
		})
	}
}

func TestPersonalClientVaultEncryptionPurePersonalMode(t *testing.T) {
	const (
		personalID  = "personal-cid.apps.googleusercontent.com"
		personalSec = "SYNTH_PERSONAL_CLIENT_SECRET"
		personalRT  = "SYNTH_PERSONAL_REFRESH_TOKEN"
	)

	dataDir := t.TempDir()

	// 1. Legacy config fields passed into oauthConfig MUST be ignored in v0.4.0 pure Personal Mode.
	tsEmpty := newTokenSource(oauthConfig{
		ClientID:     "legacy-ignored.apps.googleusercontent.com",
		ClientSecret: "SYNTH_LEGACY_IGNORED",
		RefreshToken: "SYNTH_LEGACY_RT_IGNORED",
		DataDir:      dataDir,
	}, nil)
	if tsEmpty.credentialMode() != credModeNone || tsEmpty.hasClientCredentials() || tsEmpty.configured() {
		t.Fatalf("v0.4.0 must ignore legacy config/secrets, got mode=%q hasCreds=%v configured=%v", tsEmpty.credentialMode(), tsEmpty.hasClientCredentials(), tsEmpty.configured())
	}

	// 2. Save Personal Mode JSON -> encrypts oauth-client.enc (0600) with zero plaintext leakage.
	if err := tsEmpty.savePersonalClientJSON(oauthClientCreds{
		ClientID:     personalID,
		ClientSecret: personalSec,
		RedirectURI:  "http://localhost",
		AuthURI:      defaultAuthURL,
		TokenURI:     defaultTokenURL,
		ClientType:   "installed",
	}); err != nil {
		t.Fatalf("savePersonalClientJSON: %v", err)
	}
	clientEncPath := filepath.Join(dataDir, "oauth-client.enc")
	info, err := os.Stat(clientEncPath)
	if err != nil {
		t.Fatalf("stat oauth-client.enc: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 on oauth-client.enc, got %o", info.Mode().Perm())
	}
	rawEnc, err := os.ReadFile(clientEncPath)
	if err != nil {
		t.Fatalf("read oauth-client.enc: %v", err)
	}
	if strings.Contains(string(rawEnc), personalID) || strings.Contains(string(rawEnc), personalSec) {
		t.Fatalf("oauth-client.enc leaked plaintext client_id or client_secret!")
	}
	keyInfo, err := os.Stat(filepath.Join(dataDir, ".oauth-client.key"))
	if err != nil || keyInfo.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 on .oauth-client.key, err=%v", err)
	}

	// 3. Save encrypted refresh token and reload from disk -> pure Personal Mode loads both.
	if err := tsEmpty.vault.save(personalRT); err != nil {
		t.Fatalf("vault.save: %v", err)
	}
	tsReload := newTokenSource(oauthConfig{DataDir: dataDir}, nil)
	if tsReload.credentialMode() != credModePersonalJSON || !tsReload.configured() {
		t.Fatalf("expected personal_json configured on reload, got mode=%q configured=%v", tsReload.credentialMode(), tsReload.configured())
	}
	if tsReload.cfg.ClientID != personalID || tsReload.cfg.ClientSecret != personalSec {
		t.Fatalf("expected personal credentials loaded, got %q", tsReload.cfg.ClientID)
	}
}

func TestManifestAuthHandlerFullStateMachine(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") == "BAD_CODE" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "tok-auth-handler",
			"refresh_token": "rt-auth-handler",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []taskList{{ID: "l1", Title: "Default"}}})
	}))
	defer tasksSrv.Close()

	dataDir := t.TempDir()
	ts := newTokenSource(oauthConfig{
		TokenURL: oauthSrv.URL,
		DataDir:  dataDir,
	}, nil)
	notifier := &fakeNotifier{}
	a := &app{
		client:          newClient(tasksSrv.URL, ts),
		hub:             notifier,
		receipts:        newWriteStore(""),
		defaultTaskList: "@default",
		timezone:        "UTC",
	}
	handler := ext.AuthHandler(a)

	// 1. Initial auth.status -> signed_out
	rawStatus, err := handler(context.Background(), "status", nil)
	if err != nil {
		t.Fatalf("auth.status: %v", err)
	}
	st := rawStatus.(wire.AuthStatus)
	if st.State != "signed_out" {
		t.Fatalf("expected signed_out, got %+v", st)
	}

	// 2. auth.step "" -> client_json step with Personal Mode URL
	rawStep1, err := handler(context.Background(), "step", json.RawMessage(`{"step":""}`))
	if err != nil {
		t.Fatalf("auth.step start: %v", err)
	}
	p1 := rawStep1.(wire.AuthPrompt)
	if p1.Step != authStepClientJSON || p1.URL != googlePersonalSetupURL || len(p1.Fields) != 1 || !p1.Fields[0].Secret {
		t.Fatalf("unexpected client_json prompt: %+v", p1)
	}

	// 3. auth.step client_json with invalid JSON -> error returned, stays on client_json
	badParams, _ := json.Marshal(wire.AuthStepParams{
		Step:   authStepClientJSON,
		Values: map[string]string{"client_json": `{"bad": true}`},
	})
	rawStepBad, err := handler(context.Background(), "step", badParams)
	if err != nil {
		t.Fatalf("auth.step bad json: %v", err)
	}
	pBad := rawStepBad.(wire.AuthPrompt)
	if pBad.Step != authStepClientJSON || pBad.Error == "" {
		t.Fatalf("expected error on client_json, got %+v", pBad)
	}

	// 4. auth.step client_json with valid Personal JSON -> saves oauth-client.enc, notifies hub, returns authorize step
	validJSON := `{"installed":{"client_id":"personal-1.apps.googleusercontent.com","client_secret":"SYNTH_P_SEC","redirect_uris":["http://localhost"]}}`
	goodParams, _ := json.Marshal(wire.AuthStepParams{
		Step:   authStepClientJSON,
		Values: map[string]string{"client_json": validJSON},
	})
	rawStep2, err := handler(context.Background(), "step", goodParams)
	if err != nil {
		t.Fatalf("auth.step valid json: %v", err)
	}
	p2 := rawStep2.(wire.AuthPrompt)
	if p2.Step != authStepAuthorize || !strings.HasPrefix(p2.URL, "https://accounts.google.com/") {
		t.Fatalf("unexpected authorize prompt: %+v", p2)
	}
	if notifier.authChanged < 1 || len(notifier.invalidated) < 1 {
		t.Fatalf("expected hub.AuthChanged and hub.Invalidate after saving Personal JSON, got authChanged=%d invalidated=%v", notifier.authChanged, notifier.invalidated)
	}

	// 5. auth.status while waiting for callback -> pending
	rawPending, _ := handler(context.Background(), "status", nil)
	if rawPending.(wire.AuthStatus).State != "pending" {
		t.Fatalf("expected pending state, got %+v", rawPending)
	}

	// 6. auth.step authorize with valid callback URL -> Done: true + signed_in
	pu, _ := url.Parse(p2.URL)
	state := pu.Query().Get("state")
	authParams, _ := json.Marshal(wire.AuthStepParams{
		Step:   authStepAuthorize,
		Values: map[string]string{"callback_input": "http://localhost/?state=" + state + "&code=GOOD_CODE"},
	})
	rawDone, err := handler(context.Background(), "step", authParams)
	if err != nil {
		t.Fatalf("auth.step authorize: %v", err)
	}
	pDone := rawDone.(wire.AuthPrompt)
	if !pDone.Done || pDone.Account != "Google Tasks (Personal)" {
		t.Fatalf("expected Done prompt with Personal account, got %+v", pDone)
	}

	rawSignedIn, _ := handler(context.Background(), "status", nil)
	si := rawSignedIn.(wire.AuthStatus)
	if si.State != "signed_in" || !strings.Contains(si.Message, "Personal JSON") {
		t.Fatalf("expected signed_in with Personal JSON message, got %+v", si)
	}

	// 7. auth.logout -> clears token, notifies hub, returns signed_out
	prevChanged := notifier.authChanged
	rawLogout, err := handler(context.Background(), "logout", nil)
	if err != nil {
		t.Fatalf("auth.logout: %v", err)
	}
	lo := rawLogout.(wire.AuthStatus)
	if lo.State != "signed_out" {
		t.Fatalf("expected signed_out after logout, got %+v", lo)
	}
	if notifier.authChanged <= prevChanged {
		t.Fatalf("expected hub.AuthChanged on logout")
	}
}

func TestNavPagePersonalOnboardingAndCredModeBadges(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "tok-nav",
			"refresh_token": "rt-nav",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/@me/lists":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []taskList{{ID: "l1", Title: "Default"}}})
		case "/lists/l1/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{{ID: "t1", Title: "Personal Task", Status: "needsAction"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	dataDir := t.TempDir()
	ts := newTokenSource(oauthConfig{TokenURL: oauthSrv.URL, DataDir: dataDir}, nil)
	notifier := &fakeNotifier{}
	a := &app{
		client:          newClient(tasksSrv.URL, ts),
		hub:             notifier,
		receipts:        newWriteStore(""),
		defaultTaskList: "@default",
		timezone:        "UTC",
	}

	// 1. Unconfigured nav_page shows Personal Mode 3-step onboarding with ComponentLink (zero assistant_action)
	v1, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", TZ: "UTC"}})
	if err != nil {
		t.Fatalf("render unconfigured: %v", err)
	}
	if err := wire.CheckView(v1); err != nil {
		t.Fatalf("wire.CheckView personal setup: %v", err)
	}
	if dropped := wire.StripAssistantFieldsForPage(v1); len(dropped) != 0 {
		t.Fatalf("unexpected dropped assistant fields on personal setup view: %v", dropped)
	}
	foundPersonalLink := false
	for _, sec := range v1.Sections {
		for _, item := range sec.Items {
			if item.Type == wire.ComponentLink && item.URL == googlePersonalSetupURL {
				foundPersonalLink = true
			}
		}
	}
	if !foundPersonalLink {
		t.Fatalf("expected native ComponentLink for googlePersonalSetupURL in unconfigured nav_page")
	}

	// 2. Submit client_json -> saves encrypted file, starts OAuth, shows Step 3 link
	res2, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "zh-CN",
		TZ:     "UTC",
		Action: "oauth-save-json",
		Values: map[string]string{
			"client_json": `{"installed":{"client_id":"nav-p.apps.googleusercontent.com","client_secret":"SYNTH_NAV_SEC","redirect_uris":["http://localhost"]}}`,
		},
	}})
	if err != nil {
		t.Fatalf("oauth-save-json: %v", err)
	}
	if err := wire.CheckView(res2.View); err != nil {
		t.Fatalf("wire.CheckView step 3: %v", err)
	}
	if dropped := wire.StripAssistantFieldsForPage(res2.View); len(dropped) != 0 {
		t.Fatalf("unexpected dropped assistant fields on step 3 view: %v", dropped)
	}
	raw2, _ := json.Marshal(res2.View)
	if !strings.Contains(string(raw2), "已使用 Personal JSON 凭据") || !strings.Contains(string(raw2), "https://accounts.google.com/") {
		t.Fatalf("expected Personal JSON badge and auth link, got %s", raw2)
	}

	// 3. Complete OAuth -> connected view shows default "全部" view + Personal JSON badge + switch button
	pu, _ := url.Parse(a.client.auth.pendingAuthURL())
	res3, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "zh-CN",
		TZ:     "UTC",
		Action: "oauth-finish",
		Values: map[string]string{"callback_input": "http://localhost/?state=" + pu.Query().Get("state") + "&code=NAV_OK"},
	}})
	if err != nil {
		t.Fatalf("oauth-finish: %v", err)
	}
	if err := wire.CheckView(res3.View); err != nil {
		t.Fatalf("wire.CheckView connected: %v", err)
	}
	if dropped := wire.StripAssistantFieldsForPage(res3.View); len(dropped) != 0 {
		t.Fatalf("unexpected dropped assistant fields on connected view: %v", dropped)
	}
	raw3, _ := json.Marshal(res3.View)
	if !strings.Contains(string(raw3), "● 全部 (1)") || !strings.Contains(string(raw3), "已使用 Personal JSON 凭据") || !strings.Contains(string(raw3), "oauth-setup-personal") {
		t.Fatalf("expected default all view + Personal badge + switch button, got %s", raw3)
	}
}

func TestManifestV030SecurityBaseline(t *testing.T) {
	var m struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		Auth    *struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"auth"`
		Contributes struct {
			Connectors []struct {
				ID            string   `json:"id"`
				AgentTools    []string `json:"agent_tools"`
				ConfirmAlways []string `json:"confirm_always"`
			} `json:"connectors"`
		} `json:"contributes"`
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
	if m.Auth == nil || m.Auth.Title == "" {
		t.Fatalf("manifest.auth must be declared")
	}
	if len(m.Contributes.Connectors) != 1 || m.Contributes.Connectors[0].ID != "gtasks" {
		t.Fatalf("connector must be gtasks: %+v", m.Contributes.Connectors)
	}
	if ca := m.Contributes.Connectors[0].ConfirmAlways; len(ca) != 1 || ca[0] != "gtasks_delete" {
		t.Fatalf("expected confirm_always=[gtasks_delete], got %v", ca)
	}
	if len(readTools)+len(actionTools) != 5 {
		t.Fatalf("expected exactly 5 tools, got %d read + %d action", len(readTools), len(actionTools))
	}
	if len(m.Permissions.Network) != 2 {
		t.Fatalf("expected exactly 2 network domains, got %v", m.Permissions.Network)
	}
	allowed := map[string]bool{}
	for _, host := range m.Permissions.Network {
		allowed[host] = true
	}
	if !allowed["tasks.googleapis.com"] || !allowed["oauth2.googleapis.com"] {
		t.Fatalf("unexpected network allowlist: %v", m.Permissions.Network)
	}
	// Ensure program registers both connector and auth namespaces
	prog := program(newApp())
	if prog.Namespaces["connector"] == nil || prog.Namespaces["auth"] == nil {
		t.Fatalf("program must register both connector and auth namespaces")
	}
	_ = time.Second
}
