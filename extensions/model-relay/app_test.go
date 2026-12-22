package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestAppInitWiresConfigAndSecret verifies the initialize path decodes the
// configuration and the hub-sealed secret into a ready snapshot, and that the
// handler built from the app proxies with the sealed credential.
func TestAppInitWiresConfigAndSecret(t *testing.T) {
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		if got := r.Header.Get("X-Api-Key"); got != "sealed-key-123" {
			t.Errorf("upstream key = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	a := newApp()
	cfgJSON, _ := json.Marshal(Config{
		UpstreamBaseURL:        srv.URL,
		AuthMode:               "x-api-key",
		UpstreamTimeoutSeconds: 30,
	})
	init := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": "sealed-key-123"},
		Hub:     wire.HubInfo{URL: "https://hub.example.com"},
	}}
	if _, err := a.init(context.Background(), init, nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	if !a.current().ready {
		t.Fatalf("snapshot not ready: %s", a.current().reason)
	}
	if got := a.hubURL(); got != "https://hub.example.com" {
		t.Fatalf("hubURL = %q", got)
	}

	handler := a.httpHandler()
	ts := httptest.NewServer(handler)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+extensionPrefix+"/v1/messages", strings.NewReader(anthropicBody))
	req.Header.Set(HeaderRole, "full")
	req.Header.Set(HeaderDevice, "dev-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if hits, _, _, _ := up.snapshot(); hits != 1 {
		t.Fatalf("upstream hits = %d", hits)
	}
}

// TestAppInitMissingSecretStaysUnready proves a missing secret produces a 503
// for an authenticated caller rather than a startup error.
func TestAppInitMissingSecretStaysUnready(t *testing.T) {
	a := newApp()
	cfgJSON, _ := json.Marshal(Config{UpstreamBaseURL: "https://upstream.example.com"})
	init := &ext.Init{InitializeParams: wire.InitializeParams{Config: cfgJSON}}
	if _, err := a.init(context.Background(), init, nil); err != nil {
		t.Fatalf("init should tolerate a missing secret: %v", err)
	}
	rec := httptest.NewRecorder()
	req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())
	a.httpHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d want 503", rec.Code)
	}
}

// TestProgramExposesStatusPage verifies the program registers the status UI
// contribution under the manifest id and keeps the packaged manifest.
func TestProgramExposesStatusPage(t *testing.T) {
	a := newApp()
	p := a.program()
	if p.ID != "model-relay" || p.Version != "0.1.0" {
		t.Fatalf("program id/version = %q/%q", p.ID, p.Version)
	}
	if _, ok := p.UI["status"]; !ok {
		t.Fatal("status page not registered")
	}
	var m map[string]any
	if err := json.Unmarshal(p.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["tags"]; ok {
		t.Fatal("program manifest must be packaged without tags")
	}
}
