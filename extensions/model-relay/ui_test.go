package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPackagedManifestShape(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	packaged := packagedManifest(raw)

	var full map[string]json.RawMessage
	if err := json.Unmarshal(raw, &full); err != nil {
		t.Fatal(err)
	}
	var runtime map[string]json.RawMessage
	if err := json.Unmarshal(packaged, &runtime); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"tags", "icon", "replaces"} {
		if _, ok := runtime[key]; ok {
			t.Fatalf("packaged manifest still contains %q", key)
		}
	}
	if _, ok := full["tags"]; !ok {
		t.Fatal("source manifest should keep tags")
	}
	if _, ok := full["icon"]; !ok {
		t.Fatal("source manifest should keep icon")
	}

	// The packaged form must validate against the copied SDK's strict Manifest.
	if err := wire.ValidateJSON("Manifest", packaged); err != nil {
		t.Fatalf("packaged manifest schema: %v", err)
	}

	// The secret name must be present and must never carry a value in manifest.
	var m struct {
		Secrets []struct {
			Name     string `json:"name"`
			Required bool   `json:"required"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(packaged, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Secrets) != 1 || m.Secrets[0].Name != "upstream_api_key" || !m.Secrets[0].Required {
		t.Fatalf("secrets = %+v", m.Secrets)
	}
}

func TestStatusViewRendersAndHidesSecret(t *testing.T) {
	cfg := Config{
		UpstreamBaseURL:        "https://relay-upstream.example.com/v1",
		AuthMode:               "bearer",
		AllowedDevices:         "dev-1, dev-2",
		EnableOpenAIRoutes:     true,
		UpstreamTimeoutSeconds: 120,
	}
	snap := buildSnapshot(cfg, "sk-super-secret-value")
	a := newApp()
	a.mu.Lock()
	a.snap = snap
	a.hubBase = "https://hub.example.com"
	a.mu.Unlock()
	a.counts.requestsTotal.Store(42)
	a.counts.requestsDenied.Store(3)
	a.counts.requestsUpstreamErr.Store(1)

	view, err := a.renderStatus(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(view); err != nil {
		t.Fatalf("status view invalid: %v", err)
	}

	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "sk-super-secret-value") {
		t.Fatal("status view leaked the upstream API key")
	}
	if !strings.Contains(text, "relay-upstream.example.com") {
		t.Fatal("status view should show the sanitized upstream host")
	}
	if !strings.Contains(text, "Bearer") && !strings.Contains(text, "bearer") {
		t.Fatal("status view should show auth mode")
	}
	if !strings.Contains(text, "42") || !strings.Contains(text, "3") {
		t.Fatal("status view should show counters")
	}
	if !strings.Contains(text, extensionPrefix) {
		t.Fatal("status view should show the client endpoint hint")
	}
	if !strings.Contains(text, "ANTHROPIC_BASE_URL") {
		t.Fatal("status view should show the Anthropic client hint")
	}
}

func TestStatusViewNotConfigured(t *testing.T) {
	a := newApp()
	view, err := a.renderStatus(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(view); err != nil {
		t.Fatalf("empty status view invalid: %v", err)
	}
	raw, _ := json.Marshal(view)
	if strings.Contains(string(raw), "sk-") {
		t.Fatal("unconfigured view must not contain key material")
	}
}

// TestConformance runs the SDK protocol check against the program. The
// manifest declares an extension_page contribution, so exttest renders the
// status page through the real ui.render path and validates the View.
func TestConformance(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("empty manifest")
	}
	app := newApp()
	// The harness fills configuration defaults; the secret stays absent, so
	// the page renders the explicit not-ready state, which is also validated.
	cfg := json.RawMessage(`{
		"upstream_base_url": "https://upstream.example.com",
		"auth_mode": "x-api-key",
		"allowed_devices": "",
		"enable_openai_routes": false,
		"upstream_timeout_seconds": 300
	}`)
	exttest.Check(t, manifest, exttest.Serve(t, app.program()), cfg)
}
