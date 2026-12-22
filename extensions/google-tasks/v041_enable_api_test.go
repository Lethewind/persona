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
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestProjectIDExtractionValidationAndEnableURL(t *testing.T) {
	// 1. Valid project_id in installed & web JSON
	installedJSON := `{"installed":{"client_id":"c1.apps.googleusercontent.com","project_id":"my-personal-proj-42","client_secret":"SYNTH_SEC_1","redirect_uris":["http://localhost"]}}`
	creds, err := parseGoogleClientJSON(installedJSON)
	if err != nil {
		t.Fatalf("parse installed with project_id: %v", err)
	}
	if creds.ProjectID != "my-personal-proj-42" {
		t.Fatalf("expected project_id my-personal-proj-42, got %q", creds.ProjectID)
	}

	webJSON := `{"web":{"client_id":"c2.apps.googleusercontent.com","project_id":"web-proj-01","client_secret":"SYNTH_SEC_2","redirect_uris":["http://localhost"]}}`
	webCreds, err := parseGoogleClientJSON(webJSON)
	if err != nil {
		t.Fatalf("parse web with project_id: %v", err)
	}
	if webCreds.ProjectID != "web-proj-01" {
		t.Fatalf("expected project_id web-proj-01, got %q", webCreds.ProjectID)
	}

	// 2. Dirty/injected project_id must be silently dropped (never concatenated into URL)
	for _, bad := range []string{"../evil", "my_proj", "UPPER-CASE", "ab", "proj?foo=bar", "proj#frag"} {
		raw := `{"installed":{"client_id":"c3.apps.googleusercontent.com","project_id":"` + bad + `","client_secret":"SYNTH_SEC_3"}}`
		c, err := parseGoogleClientJSON(raw)
		if err != nil {
			t.Fatalf("valid JSON with bad project_id %q should not fail parse: %v", bad, err)
		}
		if c.ProjectID != "" {
			t.Fatalf("dirty project_id %q must be dropped, got %q", bad, c.ProjectID)
		}
	}

	// 3. URL priority: safe activationUrl > ?project=<project_id> > generic library URL
	if got := tasksAPIEnableURL("my-personal-proj-42", "https://console.cloud.google.com/apis/api/tasks.googleapis.com/overview?project=12345"); got != "https://console.cloud.google.com/apis/api/tasks.googleapis.com/overview?project=12345" {
		t.Fatalf("expected safe activationUrl priority, got %q", got)
	}
	if got := tasksAPIEnableURL("my-personal-proj-42", "https://evil.example/phish"); got != "https://console.cloud.google.com/apis/library/tasks.googleapis.com?project=my-personal-proj-42" {
		t.Fatalf("expected project_id fallback when activationUrl unsafe, got %q", got)
	}
	if got := tasksAPIEnableURL("", ""); got != googleTasksAPILibraryURL {
		t.Fatalf("expected generic library URL fallback, got %q", got)
	}

	// 4. Backward compatibility: oauth-client.enc saved WITHOUT project_id still loads cleanly
	dataDir := t.TempDir()
	tsOld := newTokenSource(oauthConfig{DataDir: dataDir}, nil)
	if err := tsOld.savePersonalClientJSON(oauthClientCreds{
		ClientID:     "old.apps.googleusercontent.com",
		ClientSecret: "SYNTH_OLD_SEC",
		RedirectURI:  "http://localhost",
	}); err != nil {
		t.Fatalf("save old creds: %v", err)
	}
	tsReloadOld := newTokenSource(oauthConfig{DataDir: dataDir}, nil)
	if !tsReloadOld.hasClientCredentials() || tsReloadOld.projectID() != "" || tsReloadOld.tasksEnableURL(nil) != googleTasksAPILibraryURL {
		t.Fatalf("old oauth-client.enc reload mismatch: hasCreds=%v pid=%q url=%q", tsReloadOld.hasClientCredentials(), tsReloadOld.projectID(), tsReloadOld.tasksEnableURL(nil))
	}

	// 5. New oauth-client.enc WITH project_id persists and reloads project_id
	if err := tsReloadOld.savePersonalClientJSON(creds); err != nil {
		t.Fatalf("save new creds with project_id: %v", err)
	}
	tsReloadNew := newTokenSource(oauthConfig{DataDir: dataDir}, nil)
	if tsReloadNew.projectID() != "my-personal-proj-42" {
		t.Fatalf("reloaded project_id mismatch: %q", tsReloadNew.projectID())
	}
	if got := tsReloadNew.tasksEnableURL(nil); got != "https://console.cloud.google.com/apis/library/tasks.googleapis.com?project=my-personal-proj-42" {
		t.Fatalf("unexpected tasksEnableURL after reload: %q", got)
	}
}

func TestAuthHandlerImmediateProbe403PreservesTokenAndRetries(t *testing.T) {
	var apiEnabled atomic.Bool

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "tok-probe",
			"refresh_token": "rt-probe-keep",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !apiEnabled.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{
				"error": {
					"code": 403,
					"message": "Google Tasks API has not been used in project my-proj-99 before or it is disabled.",
					"status": "PERMISSION_DENIED",
					"errors": [{"reason": "accessNotConfigured"}],
					"details": [{"reason": "SERVICE_DISABLED"}]
				}
			}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []taskList{{ID: "l1", Title: "My Tasks"}},
		})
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
	handler := ext.AuthHandler(a)

	// 1. Save Personal JSON with project_id -> authorize step mentions project_id enable URL
	jsonParams, _ := json.Marshal(wire.AuthStepParams{
		Step: authStepClientJSON,
		Values: map[string]string{
			"client_json": `{"installed":{"client_id":"p99.apps.googleusercontent.com","project_id":"my-proj-99","client_secret":"SYNTH_SEC_99","redirect_uris":["http://localhost"]}}`,
		},
	})
	rawAuth, err := handler(context.Background(), "step", jsonParams)
	if err != nil {
		t.Fatalf("step client_json: %v", err)
	}
	pAuth := rawAuth.(wire.AuthPrompt)
	if !strings.Contains(pAuth.Hint, "https://console.cloud.google.com/apis/library/tasks.googleapis.com?project=my-proj-99") {
		t.Fatalf("authorize prompt hint must include project_id enable URL, got: %s", pAuth.Hint)
	}

	// 2. Exchange code while Tasks API is disabled -> returns enable_api step, preserves oauth-token.enc, status is NOT expired!
	pu, _ := url.Parse(pAuth.URL)
	exchParams, _ := json.Marshal(wire.AuthStepParams{
		Step:   authStepAuthorize,
		Values: map[string]string{"callback_input": "http://localhost/?state=" + pu.Query().Get("state") + "&code=CODE_99"},
	})
	rawEnable, err := handler(context.Background(), "step", exchParams)
	if err != nil {
		t.Fatalf("step authorize: %v", err)
	}
	pEnable := rawEnable.(wire.AuthPrompt)
	if pEnable.Done || pEnable.Step != authStepEnableAPI {
		t.Fatalf("expected non-Done enable_api step, got %+v", pEnable)
	}
	if pEnable.URL != "https://console.cloud.google.com/apis/library/tasks.googleapis.com?project=my-proj-99" {
		t.Fatalf("expected precise project_id enable URL, got %q", pEnable.URL)
	}
	if len(pEnable.Fields) != 0 {
		t.Fatalf("enable_api step must not force user to fill fields, got %+v", pEnable.Fields)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "oauth-token.enc")); err != nil {
		t.Fatalf("oauth-token.enc MUST be preserved on 403 SERVICE_DISABLED: %v", err)
	}
	stRaw, _ := handler(context.Background(), "status", nil)
	st := stRaw.(wire.AuthStatus)
	if st.State != "signed_in" {
		t.Fatalf("auth.status must NOT report expired on 403 SERVICE_DISABLED, got %+v", st)
	}

	// 3. User enables Tasks API -> taps retry on enable_api step -> Done: true!
	apiEnabled.Store(true)
	retryParams, _ := json.Marshal(wire.AuthStepParams{Step: authStepEnableAPI})
	rawDone, err := handler(context.Background(), "step", retryParams)
	if err != nil {
		t.Fatalf("step enable_api retry: %v", err)
	}
	pDone := rawDone.(wire.AuthPrompt)
	if !pDone.Done || pDone.Account != "Google Tasks (Personal)" {
		t.Fatalf("expected Done after enabling Tasks API, got %+v", pDone)
	}
}

func TestPageEnableAPIGuideAndRetryButtonTransitionsToTasks(t *testing.T) {
	var apiEnabled atomic.Bool

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "tok-page-probe",
			"refresh_token": "rt-page-probe",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !apiEnabled.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{
				"error": {
					"code": 403,
					"message": "Google Tasks API has not been used in project page-proj-7 before or it is disabled.",
					"errors": [{"reason": "accessNotConfigured"}],
					"details": [{"reason": "SERVICE_DISABLED"}]
				}
			}`))
			return
		}
		switch r.URL.Path {
		case "/users/@me/lists":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []taskList{{ID: "l1", Title: "Default"}}})
		case "/lists/l1/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{{ID: "t1", Title: "After Enable Task", Status: "needsAction"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	dataDir := t.TempDir()
	ts := newTokenSource(oauthConfig{TokenURL: oauthSrv.URL, DataDir: dataDir}, nil)
	a := &app{
		client:          newClient(tasksSrv.URL, ts),
		hub:             &fakeNotifier{},
		receipts:        newWriteStore(""),
		defaultTaskList: "@default",
		timezone:        "UTC",
	}

	// 1. Save Personal JSON with project_id -> Step 3 connect view must show native ComponentLink to ?project=page-proj-7
	res1, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "zh-CN",
		TZ:     "UTC",
		Action: "oauth-save-json",
		Values: map[string]string{
			"client_json": `{"installed":{"client_id":"p7.apps.googleusercontent.com","project_id":"page-proj-7","client_secret":"SYNTH_SEC_7","redirect_uris":["http://localhost"]}}`,
		},
	}})
	if err != nil {
		t.Fatalf("oauth-save-json: %v", err)
	}
	if err := wire.CheckView(res1.View); err != nil {
		t.Fatalf("wire.CheckView connect view: %v", err)
	}
	if dropped := wire.StripAssistantFieldsForPage(res1.View); len(dropped) != 0 {
		t.Fatalf("unexpected dropped assistant fields on connect view: %v", dropped)
	}
	foundEnableLink := false
	for _, sec := range res1.View.Sections {
		for _, item := range sec.Items {
			if item.Type == wire.ComponentLink && item.URL == "https://console.cloud.google.com/apis/library/tasks.googleapis.com?project=page-proj-7" {
				foundEnableLink = true
			}
		}
	}
	if !foundEnableLink {
		t.Fatalf("connect view missing native ComponentLink with ?project=page-proj-7")
	}

	// 2. Finish OAuth while Tasks API is disabled -> diagnostic page with "我已启用，立即重试" + enable ComponentLink + preserved token
	pu, _ := url.Parse(a.client.auth.pendingAuthURL())
	res2, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "zh-CN",
		TZ:     "UTC",
		Action: "oauth-finish",
		Values: map[string]string{"callback_input": "http://localhost/?state=" + pu.Query().Get("state") + "&code=PAGE_CODE"},
	}})
	if err != nil {
		t.Fatalf("oauth-finish must not return error on 403 SERVICE_DISABLED: %v", err)
	}
	if err := wire.CheckView(res2.View); err != nil {
		t.Fatalf("wire.CheckView diagnostic view: %v", err)
	}
	if dropped := wire.StripAssistantFieldsForPage(res2.View); len(dropped) != 0 {
		t.Fatalf("unexpected dropped assistant fields on diagnostic view: %v", dropped)
	}
	raw2, _ := json.Marshal(res2.View)
	if !strings.Contains(string(raw2), "我已启用，立即重试") || !strings.Contains(string(raw2), "https://console.cloud.google.com/apis/library/tasks.googleapis.com?project=page-proj-7") {
		t.Fatalf("diagnostic view missing '我已启用，立即重试' or project enable link: %s", raw2)
	}

	// 3. Enable API -> click "我已启用，立即重试" (refresh) -> immediately enters task list view!
	apiEnabled.Store(true)
	res3, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "zh-CN",
		TZ:     "UTC",
		Action: "refresh",
	}})
	if err != nil {
		t.Fatalf("refresh after enabling API: %v", err)
	}
	raw3, _ := json.Marshal(res3.View)
	if !strings.Contains(string(raw3), "After Enable Task") || !strings.Contains(string(raw3), "● 全部 (1)") {
		t.Fatalf("expected normal task list view after retry, got %s", raw3)
	}
}
