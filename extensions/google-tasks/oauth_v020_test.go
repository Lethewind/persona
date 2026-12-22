package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestOAuthPKCEFlowEncryptedVaultAndAntiReplay(t *testing.T) {
	const (
		clientID     = "test-cid.apps.googleusercontent.com"
		clientSecret = "SYNTH_CLIENT_SECRET_V020"
		refreshTok   = "SYNTH_REFRESH_TOKEN_V020_SECRET"
		accessTok    = "SYNTH_ACCESS_TOKEN_V020"
	)
	var receivedChallenge string
	var tokenExchanges atomic.Int32

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenExchanges.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if r.Form.Get("grant_type") != "authorization_code" {
			t.Errorf("unexpected grant_type: %s", r.Form.Get("grant_type"))
		}
		if r.Form.Get("client_id") != clientID || r.Form.Get("client_secret") != clientSecret {
			t.Errorf("client credentials mismatch")
		}
		verifier := r.Form.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
		if gotChallenge != receivedChallenge {
			t.Errorf("PKCE S256 mismatch: verifier challenge %q != %q", gotChallenge, receivedChallenge)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  accessTok,
			"refresh_token": refreshTok,
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	dataDir := t.TempDir()
	ts := newTestTokenSource(t, dataDir, clientID, clientSecret, "", "", oauthSrv.URL)

	// 1. Start OAuth -> verify PKCE S256 + state + exact tasks scope
	authURL, err := ts.startOAuth()
	if err != nil {
		t.Fatalf("startOAuth: %v", err)
	}
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse authURL: %v", err)
	}
	q := u.Query()
	if q.Get("scope") != tasksScope || q.Get("access_type") != "offline" || q.Get("prompt") != "consent" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("unexpected auth params: %v", q)
	}
	if q.Get("redirect_uri") != "http://localhost" {
		t.Fatalf("expected default redirect_uri http://localhost, got %q", q.Get("redirect_uri"))
	}
	state := q.Get("state")
	receivedChallenge = q.Get("code_challenge")
	if state == "" || receivedChallenge == "" {
		t.Fatalf("missing state or code_challenge")
	}

	// 2. Reject mismatched state (CSRF)
	if err := ts.exchangeCode(context.Background(), "http://localhost/?state=WRONG_STATE&code=abc"); err == nil {
		t.Fatal("expected state mismatch error")
	}
	if tokenExchanges.Load() != 0 {
		t.Fatalf("should not call token endpoint on state mismatch")
	}

	// 3. Reject error callback
	if err := ts.exchangeCode(context.Background(), "http://localhost/?error=access_denied&state="+state); err == nil {
		t.Fatal("expected error on access_denied")
	}

	// 4. Valid full callback URL exchange
	callbackURL := "http://localhost/?state=" + url.QueryEscape(state) + "&code=VALID_CODE_1"
	if err := ts.exchangeCode(context.Background(), callbackURL); err != nil {
		t.Fatalf("exchangeCode valid URL: %v", err)
	}
	if tokenExchanges.Load() != 1 {
		t.Fatalf("expected 1 exchange call, got %d", tokenExchanges.Load())
	}

	// 5. Replay same callback URL MUST be rejected (single-use state)
	if err := ts.exchangeCode(context.Background(), callbackURL); err == nil {
		t.Fatal("expected replay rejection")
	}

	// 6. Verify AES-256-GCM encrypted vault on disk (0600, no plaintext token)
	vaultPath := filepath.Join(dataDir, "oauth-token.enc")
	info, err := os.Stat(vaultPath)
	if err != nil {
		t.Fatalf("stat vault: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 permissions, got %o", info.Mode().Perm())
	}
	rawFile, err := os.ReadFile(vaultPath)
	if err != nil {
		t.Fatalf("read vault: %v", err)
	}
	if strings.Contains(string(rawFile), refreshTok) || strings.Contains(string(rawFile), accessTok) || strings.Contains(string(rawFile), clientSecret) {
		t.Fatalf("encrypted vault file leaked plaintext secret/token!")
	}

	// 7. New tokenSource with same DataDir loads encrypted Personal client + refresh_token
	tsReload := newTokenSource(oauthConfig{
		TokenURL: oauthSrv.URL,
		DataDir:  dataDir,
	}, nil)
	if !tsReload.configured() {
		t.Fatal("reloaded tokenSource should decrypt and load refresh_token")
	}

	// 8. Wrong client_secret cannot decrypt stored token
	wrongVault := newTokenVault(dataDir, clientID, "DIFFERENT_SECRET")
	if got, err := wrongVault.load(); err == nil && got != "" {
		t.Fatal("wrong client_secret must not decrypt stored token")
	}

	// 9. Raw code paste with custom redirect URI
	tsCustom := newTestTokenSource(t, "", clientID, clientSecret, "", "https://developers.google.com/oauthplayground", oauthSrv.URL)
	customURL, err := tsCustom.startOAuth()
	if err != nil {
		t.Fatalf("startOAuth custom: %v", err)
	}
	cu, _ := url.Parse(customURL)
	if cu.Query().Get("redirect_uri") != "https://developers.google.com/oauthplayground" {
		t.Fatalf("expected custom redirect_uri, got %q", cu.Query().Get("redirect_uri"))
	}
	receivedChallenge = cu.Query().Get("code_challenge")
	if err := tsCustom.exchangeCode(context.Background(), "RAW_AUTH_CODE_42"); err != nil {
		t.Fatalf("exchangeCode raw code: %v", err)
	}
	if !tsCustom.configured() {
		t.Fatal("tsCustom should be configured after raw code exchange")
	}
}

func TestNavPageOAuthConnectAndDisconnect(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "tok-connected",
			"refresh_token": "rt-connected",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/@me/lists":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []taskList{{ID: "l1", Title: "Default"}}})
		case "/lists/l1/tasks":
			today := time.Now().UTC().Format("2006-01-02") + "T00:00:00.000Z"
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{{ID: "t1", Title: "Connected Task", Status: "needsAction", Due: today}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	dataDir := t.TempDir()
	ts := newTestTokenSource(t, dataDir, "cid.apps.googleusercontent.com", "SYNTH_SECRET", "", "", oauthSrv.URL)
	a := &app{
		client:          newClient(tasksSrv.URL, ts),
		hub:             &fakeNotifier{},
		receipts:        newWriteStore(""),
		defaultTaskList: "@default",
		timezone:        "UTC",
	}

	// Step 1: Initial render shows Connect Google Account view
	v1, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", TZ: "UTC"}})
	if err != nil {
		t.Fatalf("render before connect: %v", err)
	}
	raw1, _ := json.Marshal(v1)
	if !strings.Contains(string(raw1), "连接 Google 账号") || !strings.Contains(string(raw1), "oauth-start") {
		t.Fatalf("expected OAuth connect onboarding view, got %s", raw1)
	}

	// Step 2: Click oauth-start -> generates link & renders Open URL + callback input
	res2, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", TZ: "UTC", Action: "oauth-start"}})
	if err != nil {
		t.Fatalf("action oauth-start: %v", err)
	}
	raw2, _ := json.Marshal(res2.View)
	if !strings.Contains(string(raw2), "https://accounts.google.com/o/oauth2/v2/auth") || !strings.Contains(string(raw2), "callback_input") {
		t.Fatalf("expected auth link and callback input, got %s", raw2)
	}

	// Extract state from pending URL
	pu, _ := url.Parse(a.client.auth.pendingAuthURL())
	state := pu.Query().Get("state")

	// Step 3: Submit callback URL -> exchanges token, saves encrypted file, switches to task view!
	res3, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "zh-CN",
		TZ:     "UTC",
		Action: "oauth-finish",
		Values: map[string]string{"callback_input": "http://localhost/?state=" + state + "&code=MY_CODE"},
	}})
	if err != nil {
		t.Fatalf("action oauth-finish: %v", err)
	}
	raw3, _ := json.Marshal(res3.View)
	if !strings.Contains(string(raw3), "Connected Task") || !strings.Contains(string(raw3), "oauth-disconnect") {
		t.Fatalf("expected task view with disconnect button after connect, got %s", raw3)
	}

	// Step 4: Disconnect -> removes encrypted file and returns to connect view
	res4, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", TZ: "UTC", Action: "oauth-disconnect"}})
	if err != nil {
		t.Fatalf("action oauth-disconnect: %v", err)
	}
	raw4, _ := json.Marshal(res4.View)
	if !strings.Contains(string(raw4), "连接 Google 账号") {
		t.Fatalf("expected connect view after disconnect, got %s", raw4)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "oauth-token.enc")); !os.IsNotExist(err) {
		t.Fatalf("expected oauth-token.enc to be removed after disconnect, err=%v", err)
	}
}

func TestConnectorIDToolPrefixAndZeroAssistantAction(t *testing.T) {
	// 1. Manifest connector ID must match connectorID ("gtasks")
	var m struct {
		Version     string `json:"version"`
		Contributes struct {
			Connectors []struct {
				ID string `json:"id"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if m.Version != "0.5.4" {
		t.Fatalf("expected version 0.5.4, got %q", m.Version)
	}
	if len(m.Contributes.Connectors) != 1 || m.Contributes.Connectors[0].ID != connectorID || connectorID != "gtasks" {
		t.Fatalf("connector id mismatch: manifest=%+v const=%q", m.Contributes.Connectors, connectorID)
	}

	// 2. Every read tool and action tool MUST have "<connectorID>_" prefix (Hub registry owned() contract)
	prefix := connectorID + "_"
	for _, td := range append(append([]toolDef{}, readTools...), actionTools...) {
		if !strings.HasPrefix(td.Name, prefix) {
			t.Fatalf("tool %q does not start with connector prefix %q", td.Name, prefix)
		}
	}

	// 3. nav_page OAuth link view must use native ComponentLink and have ZERO dropped assistant_action fields
	ts := newTestTokenSource(t, "", "cid.apps.googleusercontent.com", "SYNTH_SECRET", "", "", defaultTokenURL)
	notifier := &fakeNotifier{}
	a := &app{client: newClient(defaultTasksBase, ts), hub: notifier, receipts: newWriteStore(""), defaultTaskList: "@default", timezone: "UTC"}
	res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", TZ: "UTC", Action: "oauth-start"}})
	if err != nil {
		t.Fatalf("oauth-start: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("wire.CheckView failed: %v", err)
	}
	if dropped := wire.StripAssistantFieldsForPage(res.View); len(dropped) != 0 {
		t.Fatalf("nav_page view has unsupported assistant fields (would warn in Hub): %v", dropped)
	}
	foundLink := false
	for _, sec := range res.View.Sections {
		for _, item := range sec.Items {
			if item.Type == wire.ComponentLink && strings.HasPrefix(item.URL, "https://accounts.google.com/") {
				foundLink = true
			}
		}
	}
	if !foundLink {
		t.Fatalf("expected ComponentLink for Google OAuth URL in nav_page view")
	}
}

func TestDefaultAllViewAndCounts(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-all", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02") + "T00:00:00.000Z"
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/@me/lists":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []taskList{
					{ID: "l1", Title: "My Tasks"},
					{ID: "l2", Title: "Other"},
				},
			})
		case "/lists/l1/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []task{
					{ID: "t1", Title: "Overdue Bill", Status: "needsAction", Due: yesterday},
					{ID: "t2", Title: "No Due Idea", Status: "needsAction"},
				},
			})
		case "/lists/l2/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []task{
					{ID: "t3", Title: "Second List Item", Status: "needsAction"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", TZ: "UTC"}})
	if err != nil {
		t.Fatalf("render default view: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("wire.CheckView: %v", err)
	}
	if dropped := wire.StripAssistantFieldsForPage(v); len(dropped) != 0 {
		t.Fatalf("unexpected dropped assistant fields: %v", dropped)
	}
	raw, _ := json.Marshal(v)
	s := string(raw)
	for _, want := range []string{"● 全部 (3)", "今天 (0)", "逾期 (1)", "近期 (0)", "Overdue Bill", "No Due Idea", "Second List Item"} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %q in default all view, got %s", want, s)
		}
	}
}
