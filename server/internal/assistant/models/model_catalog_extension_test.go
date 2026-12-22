package models

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var extensionCatalogModelKeys = []string{
	"id", "context_window", "max_output_tokens", "efforts", "all_efforts", "default_effort",
	"no_effort", "image_input", "tool_calls",
}

func requireOnlyJSONKeys(t *testing.T, entry map[string]json.RawMessage, allowed []string) {
	t.Helper()
	for key := range entry {
		if !slices.Contains(allowed, key) {
			t.Errorf("JSON names a key outside the allowlist: %q", key)
		}
	}
}

func requireNoSensitiveJSONKeys(t *testing.T, raw []byte) {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	forbidden := map[string]bool{
		"api_key": true, "token": true, "secret": true, "key_sealed": true, "headers_sealed": true,
		"env_sealed": true, "authorization": true, "auth": true, "base_url": true, "proxy": true,
		"no_proxy": true, "env": true, "headers": true, "machine": true, "machine_id": true,
		"machines": true, "args": true, "config_dir": true, "key_reference": true, "prompt": true,
		"description": true, "price": true, "manual": true, "inherited_from": true, "status": true,
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, child := range v {
				if forbidden[key] {
					t.Errorf("response names sensitive key %q", key)
				}
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(value)
}

func TestExtensionModelCatalogProviderWhitelist(t *testing.T) {
	synced := time.Date(2026, 12, 21, 1, 2, 3, 0, time.UTC)
	providers := extensionModelCatalogProviders([]ModelProvider{{
		ID: "launcher.gw", Name: "Gateway", Kind: "launcher", Source: "persona", Agent: "claude", API: "messages",
		Model: "m1", Machines: []string{"server"}, Hidden: true, HasKey: true,
		Models: []proto.ProviderModel{{
			ID: "m1", Name: "Model One", ContextWindow: 200000, MaxOutputTokens: 8192,
			Efforts: []string{"low", "high"}, AllEfforts: []string{"minimal", "low", "high"}, DefaultEffort: "high",
			ImageInput: new(true), ToolCalls: new(false), InheritedFrom: "old-model", Manual: true,
			Price: &proto.ModelPrice{Input: 3, Output: 15},
		}},
		ModelSync: &gatewayModelSync{State: gatewayReady, SyncedAt: synced, Unlisted: []string{"old-model"}},
		Status:    "https://user:secret@gateway.invalid",
	}})
	if len(providers) != 1 || !providers[0].Managed || !providers[0].Hidden || providers[0].Model != "m1" {
		t.Fatalf("provider facts were not kept: %+v", providers)
	}
	if providers[0].ModelSync == nil || providers[0].ModelSync.Unlisted[0] != "old-model" || !providers[0].ModelSync.SyncedAt.Equal(synced) {
		t.Fatalf("gateway drift facts were not kept: %+v", providers[0].ModelSync)
	}
	raw, err := json.Marshal(providers[0])
	if err != nil {
		t.Fatal(err)
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	requireOnlyJSONKeys(t, entry, []string{"id", "kind", "model", "managed", "hidden", "models", "model_sync"})
	var models []map[string]json.RawMessage
	if err := json.Unmarshal(entry["models"], &models); err != nil || len(models) != 1 {
		t.Fatalf("one saved model: %v %s", err, raw)
	}
	requireOnlyJSONKeys(t, models[0], extensionCatalogModelKeys)
	var sync map[string]json.RawMessage
	if err := json.Unmarshal(entry["model_sync"], &sync); err != nil {
		t.Fatal(err)
	}
	requireOnlyJSONKeys(t, sync, []string{"state", "synced_at", "unlisted_models"})
	requireNoSensitiveJSONKeys(t, raw)
	for _, leaked := range []string{"Gateway", "Model One", "server", "secret", "gateway.invalid", "price", "inherited_from", "manual"} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("provider projection leaks %q: %s", leaked, raw)
		}
	}
}

func TestProviderModelsForExtensionWhitelist(t *testing.T) {
	got := providerModelsForExtension(proto.LauncherModels{
		Agent: "claude", Locked: "https://user:secret@gateway.invalid",
		Models: []proto.AgentModel{{
			ID: "m1", Name: "Model One", Description: "private model prose", OwnedBy: "private owner",
			ContextWindow: 200000, Default: true, Efforts: []string{"low", "high"}, DefaultEffort: "high",
			Resolved: "resolved-model", Aliases: []string{"alias-model"}, Price: &proto.ModelPrice{Input: 3},
		}, {ID: "custom-model", Name: "User typed", Custom: true}},
	})
	if len(got.Models) != 1 || got.Models[0].ID != "m1" || !got.Models[0].Default || got.Models[0].ContextWindow != 200000 {
		t.Fatalf("online model facts were not kept: %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	requireOnlyJSONKeys(t, top, []string{"models"})
	var models []map[string]json.RawMessage
	if err := json.Unmarshal(top["models"], &models); err != nil {
		t.Fatal(err)
	}
	requireOnlyJSONKeys(t, models[0], []string{"id", "context_window", "efforts", "default_effort", "default"})
	requireNoSensitiveJSONKeys(t, raw)
	for _, leaked := range []string{"private", "secret", "gateway.invalid", "custom-model", "resolved-model", "alias-model", "agent", "locked", "price"} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("online projection leaks %q: %s", leaked, raw)
		}
	}
}

func extensionCatalogResponse(s *Component) *httptest.ResponseRecorder {
	return extensionCatalogResponseFor(s, "")
}

func extensionCatalogResponseFor(s *Component, extensionID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/catalog", nil)
	req.Header.Set(assistantwire.RoleHeader, roleExtension)
	if extensionID != "" {
		req.Header.Set(assistantwire.ExtensionHeader, extensionID)
	}
	rec := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(rec, req)
	return rec
}

func requireExtensionCatalogJSONKeys(t *testing.T, raw []byte) {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	requireOnlyJSONKeys(t, top, []string{"purposes", "tiers", "providers"})
	decode := func(data json.RawMessage, out any) {
		t.Helper()
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatal(err)
		}
	}
	var purposes []map[string]json.RawMessage
	decode(top["purposes"], &purposes)
	for _, purpose := range purposes {
		requireOnlyJSONKeys(t, purpose, []string{"id", "provider", "model"})
	}
	var tiers []map[string]json.RawMessage
	decode(top["tiers"], &tiers)
	for _, tier := range tiers {
		requireOnlyJSONKeys(t, tier, []string{"id", "candidates"})
		var candidates []map[string]json.RawMessage
		decode(tier["candidates"], &candidates)
		for _, candidate := range candidates {
			requireOnlyJSONKeys(t, candidate, []string{"provider", "model"})
		}
	}
	var providers []map[string]json.RawMessage
	decode(top["providers"], &providers)
	for _, provider := range providers {
		requireOnlyJSONKeys(t, provider, []string{"id", "kind", "model", "managed", "hidden", "models", "model_sync"})
		var models []map[string]json.RawMessage
		decode(provider["models"], &models)
		for _, model := range models {
			requireOnlyJSONKeys(t, model, extensionCatalogModelKeys)
		}
		if sync, ok := provider["model_sync"]; ok {
			var block map[string]json.RawMessage
			decode(sync, &block)
			requireOnlyJSONKeys(t, block, []string{"state", "synced_at", "unlisted_models"})
		}
	}
}

func readExtensionModelCatalog(t *testing.T, s *Component) (extensionModelCatalogView, []byte) {
	return readExtensionModelCatalogFor(t, s, "")
}

func readExtensionModelCatalogFor(t *testing.T, s *Component, extensionID string) (extensionModelCatalogView, []byte) {
	t.Helper()
	rec := extensionCatalogResponseFor(s, extensionID)
	if rec.Code != http.StatusOK {
		t.Fatalf("extension catalog: %d %s", rec.Code, rec.Body)
	}
	raw := rec.Body.Bytes()
	requireExtensionCatalogJSONKeys(t, raw)
	requireNoSensitiveJSONKeys(t, raw)
	var out extensionModelCatalogView
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out, raw
}

func TestModelCatalogRouteRedactedForExtension(t *testing.T) {
	s, f, st := modelService(t)
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	putLaunchers(t, s, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name: "gw", BaseURL: "https://gw.example.com", Model: "m1", SmallModel: "m1s",
			Args: []string{"--dangerously-skip-permissions"}, Proxy: "http://proxy.example.net:8080",
			Models: []proto.ProviderModel{{
				ID: "m1", Name: "Model One", ContextWindow: 200000, MaxOutputTokens: 8192,
				Efforts: []string{"low", "high"}, Price: &proto.ModelPrice{Input: 3, Output: 15},
			}},
		},
		KeySealed: "sealed-key", HeadersSealed: "sealed-headers", EnvSealed: "sealed-env",
		GatewayCatalog: &gatewayModelCatalog{Models: []proto.ProviderModel{{ID: "other-model"}}, SyncedAt: time.Now().UTC()},
	}, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name: "gw-secondary", BaseURL: "https://secondary.example.com", Model: "secondary-model",
			Models: []proto.ProviderModel{{ID: "secondary-model", ContextWindow: 128000}},
		},
		GatewayCatalog: &gatewayModelCatalog{Models: []proto.ProviderModel{{ID: "secondary-model"}}, SyncedAt: time.Now().UTC()},
	})
	if err := st.PutSetting(t.Context(), ModelRecordKey("assistant"), ModelRecord{
		Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.gw", Model: "m1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), ModelProfilesKey, ModelProfiles{Revision: 1, Profiles: []ModelProfile{{
		ID: "private-profile", Name: "Private profile", Description: "private profile prose",
		Tiers: map[string]ModelTier{"ops": {
			Description: "private tier prose", Prompt: "private prompt", PermissionMode: "bypass",
			Candidates: []TierCandidate{{Launcher: "gw", Model: "m1", Speed: "fast"}},
		}},
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), ModelProfileStateKey, ModelProfileState{Active: "private-profile"}); err != nil {
		t.Fatal(err)
	}

	out, raw := readExtensionModelCatalog(t, s)
	assistant := slices.IndexFunc(out.Purposes, func(p extensionCatalogPurpose) bool { return p.ID == "assistant" })
	if assistant < 0 || out.Purposes[assistant].Provider != "launcher.gw" || out.Purposes[assistant].Model != "m1" {
		t.Fatalf("effective purpose binding missing: %+v", out.Purposes)
	}
	if len(out.Tiers) != 1 || out.Tiers[0].ID != "ops" || len(out.Tiers[0].Candidates) != 1 ||
		out.Tiers[0].Candidates[0].Provider != "launcher.gw" || out.Tiers[0].Candidates[0].Model != "m1" {
		t.Fatalf("active tier binding missing: %+v", out.Tiers)
	}
	provider := slices.IndexFunc(out.Providers, func(p extensionModelProvider) bool { return p.ID == "launcher.gw" })
	if provider < 0 {
		t.Fatalf("managed provider missing: %+v", out.Providers)
	}
	p := out.Providers[provider]
	if !p.Managed || p.Model != "m1" || len(p.Models) != 1 || p.Models[0].ContextWindow != 200000 {
		t.Fatalf("managed default and saved model missing: %+v", p)
	}
	if p.ModelSync == nil || p.ModelSync.State != gatewayReady || !slices.Contains(p.ModelSync.Unlisted, "m1") {
		t.Fatalf("unlisted default model missing: %+v", p.ModelSync)
	}
	secondary := slices.IndexFunc(out.Providers, func(p extensionModelProvider) bool { return p.ID == "launcher.gw-secondary" })
	if secondary < 0 {
		t.Fatalf("second managed provider missing: %+v", out.Providers)
	}
	other := out.Providers[secondary]
	if !other.Managed || other.Model != "secondary-model" || len(other.Models) != 1 || other.Models[0].ID != "secondary-model" ||
		other.ModelSync == nil || len(other.ModelSync.Unlisted) != 0 {
		t.Fatalf("provider facts crossed launchers: %+v", other)
	}
	for _, leaked := range []string{
		"gw.example.com", "secondary.example.com", "proxy.example.net", "sealed-key", "sealed-headers", "sealed-env",
		"private-profile", "Private profile", "private tier", "private prompt", "Model One", "server", "mac", "work",
	} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("catalog response leaks %q: %s", leaked, raw)
		}
	}
}

func TestProviderModelsRouteRedactedForExtension(t *testing.T) {
	s, f := scopeService(t)
	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "gw", BaseURL: "https://gw.example.com", Model: "m1",
	}})
	f.agentModels = map[string][]proto.AgentModel{"gw": {
		{ID: "m1", Name: "Model One", Description: "private model prose", ContextWindow: 200000, Default: true},
		{ID: "custom-model", Custom: true},
	}}
	var readers []string
	f.answerNode(assistantwire.DeviceLaunchersModels, func(device string, _ json.RawMessage) (any, error) {
		readers = append(readers, device)
		return proto.LauncherModels{Agent: "claude", Models: f.agentModels["gw"]}, nil
	})
	get := func(extension bool, path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if extension {
			req.Header.Set(assistantwire.RoleHeader, roleExtension)
		}
		rec := httptest.NewRecorder()
		s.host.(*serviceHost).ServeHTTP(rec, req)
		return rec
	}
	rec := get(true, "/api/v1/model-config/providers/launcher.gw/models?machine=work")
	if rec.Code != http.StatusOK {
		t.Fatalf("extension provider models: %d %s", rec.Code, rec.Body)
	}
	raw := rec.Body.Bytes()
	var out extensionProviderModelsView
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Models) != 1 || out.Models[0].ID != "m1" {
		t.Fatalf("online model projection: %v %s", err, raw)
	}
	requireNoSensitiveJSONKeys(t, raw)
	if len(readers) != 1 || readers[0] != "server" {
		t.Fatalf("extension chose a reader machine: %v", readers)
	}
	for _, leaked := range []string{"machine", "agent", "private model prose", "custom-model", "server", "mac", "work"} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("online response leaks %q: %s", leaked, raw)
		}
	}
	full := get(false, "/api/v1/model-config/providers/launcher.gw/models?machine=work")
	if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), `"machine"`) || !strings.Contains(full.Body.String(), "private model prose") {
		t.Fatalf("full provider models response changed: %d %s", full.Code, full.Body)
	}
	if len(readers) != 2 || readers[1] != "work" {
		t.Fatalf("full credentials lost reader machine selection: %v", readers)
	}

	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, _ json.RawMessage) (any, error) {
		return nil, errors.New("https://user:secret@gateway.invalid/private?token=plain-secret")
	})
	failed := get(true, "/api/v1/model-config/providers/launcher.gw/models?refresh=1")
	if failed.Code != http.StatusBadGateway {
		t.Fatalf("provider failure: %d %s", failed.Code, failed.Body)
	}
	for _, leaked := range []string{"gateway.invalid", "plain-secret", "user:secret", "private"} {
		if strings.Contains(failed.Body.String(), leaked) {
			t.Errorf("provider error leaks %q: %s", leaked, failed.Body)
		}
	}
}
