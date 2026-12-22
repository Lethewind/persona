package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManifestAndInboxContract(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	inboxMeta, err := pluginkit.CheckManifest(raw)
	if err != nil {
		t.Fatalf("CheckManifest: %v", err)
	}
	if !inboxMeta.Fallback(connectorID) {
		t.Fatalf("expected connector %q to declare fallback capability", connectorID)
	}
	if err := pluginkit.CheckStandardSettings(raw); err != nil {
		t.Fatalf("CheckStandardSettings: %v", err)
	}

	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "tags")
	delete(m, "replaces")
	delete(m, "icon")
	packagedRaw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateJSON("Manifest", packagedRaw); err != nil {
		t.Fatalf("Manifest schema validation: %v", err)
	}
}

func TestConformance(t *testing.T) {
	h := exttest.CheckConnectors(t, manifest, exttest.Serve(t, newApp(false, nil).program()))

	var st wire.ConnectorStatus
	if err := h.Call("connector.status", wire.ConnectorParams{Contribution: connectorID}, &st); err != nil {
		t.Fatalf("connector.status: %v", err)
	}
	if st.State != wire.ConnectorStateNotConfigured {
		t.Fatalf("expected not_configured when empty, got %+v", st)
	}

	var cat wire.ConnectorCatalog
	if err := h.Call("connector.catalog.list", wire.ConnectorParams{Contribution: connectorID}, &cat); err != nil {
		t.Fatalf("connector.catalog.list: %v", err)
	}
	if err := wire.CheckConnectorCatalog(cat); err != nil {
		t.Fatalf("CheckConnectorCatalog: %v", err)
	}
	for _, s := range cat.Sources {
		for _, tool := range s.Tools {
			if tool.Name == "download_attachment" {
				t.Fatalf("download_attachment must not be exposed as a background catalog subscription tool")
			}
		}
	}

	var catRes wire.ConnectorCallResult
	if err := h.Call("connector.catalog.call", wire.ConnectorCatalogCallParams{
		Contribution: connectorID,
		Source:       connectorID,
		Tool:         "download_attachment",
	}, &catRes); err == nil {
		t.Fatalf("expected non-catalog tool call to fail")
	}

	if err := h.Call("connector.inbox.reply", wire.ConnectorInboxReply{
		Contribution: connectorID,
		Thread:       "t1",
		Text:         "reply",
	}, nil); err == nil {
		t.Fatalf("expected inbox.reply to fail in read-only extension")
	}
}

func TestSettingsCheckValidationAndRedaction(t *testing.T) {
	secretVal := "hpcm_synthetic_secret_value_123456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/me" {
			http.NotFound(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch auth {
		case "Bearer " + secretVal:
			_, _ = w.Write([]byte(`{"data":{"key":{"id":7,"name":"ro","scopes":["mail.read"],"effectiveRole":"user"},"user":{"id":11,"username":"alice","role":"user"}}}`))
		case "Bearer hpcm_missing_scope_123456":
			_, _ = w.Write([]byte(`{"data":{"key":{"id":8,"name":"empty","scopes":["mailbox.read"],"effectiveRole":"user"},"user":{"id":11,"username":"alice","role":"user"}}}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"invalid key ` + secretVal + `"},"requestId":"req-auth-1"}`))
		}
	}))
	defer srv.Close()

	a := newApp(true, srv.Client())
	ctx := context.Background()

	runCheck := func(cfgJSON string, key string) wire.SettingsCheckResult {
		params := wire.SettingsCheckParams{
			Config:  json.RawMessage(cfgJSON),
			Secrets: map[string]string{"api_key": key},
		}
		rawParams, _ := json.Marshal(params)
		resAny, err := a.settingsNamespace(ctx, "check", rawParams)
		if err != nil {
			t.Fatalf("settings.check error: %v", err)
		}
		return resAny.(wire.SettingsCheckResult)
	}

	if res := runCheck(`{"base_url":"`+srv.URL+`"}`, secretVal); !res.Ok {
		t.Fatalf("expected valid settings check to succeed, got %+v", res)
	}

	if res := runCheck(`{"base_url":"http://mail.example.com"}`, secretVal); res.Ok || !strings.Contains(res.Error, "https://") {
		t.Fatalf("expected non-HTTPS remote URL rejection, got %+v", res)
	}

	if res := runCheck(`{"base_url":"https://user:pass@mail.example.com"}`, secretVal); res.Ok {
		t.Fatalf("expected URL with userinfo to be rejected")
	}

	// Key without hpcm_ prefix must be rejected without echoing it.
	badPrefix := "raw_not_hpcm_secret_token_999999"
	if res := runCheck(`{"base_url":"`+srv.URL+`"}`, badPrefix); res.Ok || strings.Contains(res.Error, badPrefix) {
		t.Fatalf("expected prefix check failure without secret echo, got %+v", res)
	}

	// Key lacking mail.read scope must be rejected.
	if res := runCheck(`{"base_url":"`+srv.URL+`"}`, "hpcm_missing_scope_123456"); res.Ok || !strings.Contains(res.Error, "mail.read") {
		t.Fatalf("expected missing mail.read rejection, got %+v", res)
	}

	// Unauthorized response echoing secret must scrub the secret from the returned error.
	if res := runCheck(`{"base_url":"`+srv.URL+`"}`, "hpcm_wrong_key_value_999999"); res.Ok || strings.Contains(res.Error, secretVal) {
		t.Fatalf("expected secret redaction in check error, got %+v", res)
	}
}
