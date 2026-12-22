package models

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func requireCatalogPurposeBinding(t *testing.T, out extensionModelCatalogView, id, provider, model string) {
	t.Helper()
	for _, purpose := range out.Purposes {
		if purpose.ID == id {
			if purpose.Provider != provider || purpose.Model != model {
				t.Fatalf("purpose %s = %s/%s, want %s/%s", id, purpose.Provider, purpose.Model, provider, model)
			}
			return
		}
	}
	t.Fatalf("purpose %s missing: %+v", id, out.Purposes)
}

func requireCatalogTierBinding(t *testing.T, out extensionModelCatalogView, id, provider, model string) {
	t.Helper()
	for _, tier := range out.Tiers {
		if tier.ID == id {
			if len(tier.Candidates) != 1 || tier.Candidates[0].Provider != provider || tier.Candidates[0].Model != model {
				t.Fatalf("tier %s = %+v, want one %s/%s candidate", id, tier.Candidates, provider, model)
			}
			return
		}
	}
	t.Fatalf("tier %s missing: %+v", id, out.Tiers)
}

func TestExtensionCatalogEmptyAndChannelCandidate(t *testing.T) {
	providers := extensionModelCatalogProviders([]ModelProvider{{ID: "launcher.empty", Kind: "launcher", Source: "persona"}})
	raw, err := json.Marshal(providers[0])
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), `{"id":"launcher.empty","kind":"launcher","managed":true,"models":[]}`; got != want {
		t.Fatalf("empty provider = %s, want %s", got, want)
	}
	online, err := json.Marshal(providerModelsForExtension(proto.LauncherModels{}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(online), `{"models":[]}`; got != want {
		t.Fatalf("empty online list = %s, want %s", got, want)
	}
	candidate := extensionTierCandidateForCatalog(TierCandidate{Channel: proto.ShellChannel("gw"), Model: "m1"})
	if candidate.Provider != "launcher.gw" || candidate.Model != "m1" {
		t.Fatalf("shell channel candidate = %+v", candidate)
	}
}

func TestModelCatalogPurposeInheritanceAndOverride(t *testing.T) {
	s, _, st := modelServiceL3(t)
	putLaunchers(t, s, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example.com", Model: "m1"},
		GatewayCatalog:  &gatewayModelCatalog{Models: []proto.ProviderModel{{ID: "m1"}, {ID: "m2"}}, SyncedAt: time.Now().UTC()},
	})
	if err := st.PutSetting(t.Context(), ModelRecordKey("assistant"), ModelRecord{
		Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.gw", Model: "m1"},
	}); err != nil {
		t.Fatal(err)
	}
	out, _ := readExtensionModelCatalog(t, s)
	requireCatalogPurposeBinding(t, out, "assistant", "launcher.gw", "m1")
	requireCatalogPurposeBinding(t, out, PurposeMain, "launcher.gw", "m1")

	if err := st.PutSetting(t.Context(), ModelRecordKey(PurposeMain), ModelRecord{
		Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.gw", Model: "m2"},
	}); err != nil {
		t.Fatal(err)
	}
	out, _ = readExtensionModelCatalog(t, s)
	requireCatalogPurposeBinding(t, out, "assistant", "launcher.gw", "m1")
	requireCatalogPurposeBinding(t, out, PurposeMain, "launcher.gw", "m2")

	if err := st.PutSetting(t.Context(), ModelRecordKey(PurposeMain), ModelRecord{Revision: 2}); err != nil {
		t.Fatal(err)
	}
	out, _ = readExtensionModelCatalog(t, s)
	requireCatalogPurposeBinding(t, out, PurposeMain, "launcher.gw", "m1")
}

func TestModelCatalogIncludesOnlyCallerExtensionPurpose(t *testing.T) {
	s, f, st := modelServiceL3(t)
	f.modelExts = []assistantwire.ModelExtension{
		{ID: "caller", StorageID: "stored", Name: "Private Caller"},
		{ID: "other", Name: "Other Extension"},
	}
	putLaunchers(t, s, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name: "gw", BaseURL: "https://gw.example.com", Model: "own-model",
			Models: []proto.ProviderModel{{ID: "own-model"}},
		},
		GatewayCatalog: &gatewayModelCatalog{Models: []proto.ProviderModel{{ID: "own-model"}, {ID: "other-bound-model"}}, SyncedAt: time.Now().UTC()},
	})
	for id, model := range map[string]string{
		assistantwire.ExtensionPurposePrefix + "stored": "own-model",
		assistantwire.ExtensionPurposePrefix + "other":  "other-bound-model",
	} {
		if err := st.PutSetting(t.Context(), ModelRecordKey(id), ModelRecord{
			Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.gw", Model: model},
		}); err != nil {
			t.Fatal(err)
		}
	}
	out, raw := readExtensionModelCatalogFor(t, s, "caller")
	requireCatalogPurposeBinding(t, out, assistantwire.ExtensionPurposePrefix+"stored", "launcher.gw", "own-model")
	for _, purpose := range out.Purposes {
		if purpose.ID == assistantwire.ExtensionPurposePrefix+"other" {
			t.Fatalf("another extension's purpose is visible: %+v", purpose)
		}
	}
	for _, leaked := range []string{"Private Caller", "Other Extension", "other-bound-model", `"caller"`} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("caller-scoped purpose response leaks %q: %s", leaked, raw)
		}
	}
}

func seedCatalogProfiles(t *testing.T, s *Component, st *platformtest.MemStore) {
	t.Helper()
	putLaunchers(t, s,
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{Name: "gw-a", BaseURL: "https://a.example.com", Model: "model-a"},
			GatewayCatalog:  &gatewayModelCatalog{Models: []proto.ProviderModel{{ID: "model-a"}}, SyncedAt: time.Now().UTC()},
		},
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{Name: "gw-b", BaseURL: "https://b.example.com", Model: "model-b"},
			GatewayCatalog:  &gatewayModelCatalog{Models: []proto.ProviderModel{{ID: "model-b"}}, SyncedAt: time.Now().UTC()},
		},
	)
	profiles := ModelProfiles{Revision: 1, Profiles: []ModelProfile{
		{
			ID: "baseline", Name: "Baseline",
			Purposes: map[string]assistantwire.ModelBinding{"assistant": {Provider: "launcher.gw-a", Model: "model-a"}},
			Tiers:    map[string]ModelTier{"ops": {Candidates: []TierCandidate{{Launcher: "gw-a", Model: "model-a"}}}},
		},
		{
			ID: "performance", Name: "Performance",
			Purposes: map[string]assistantwire.ModelBinding{"assistant": {Provider: "launcher.gw-b", Model: "model-b"}},
			Tiers:    map[string]ModelTier{"ops": {Candidates: []TierCandidate{{Launcher: "gw-b", Model: "model-b"}}}},
		},
	}}
	if err := st.PutSetting(t.Context(), ModelProfilesKey, profiles); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), ModelProfileStateKey, ModelProfileState{Active: "baseline"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), ModelRecordKey("assistant"), ModelRecord{
		Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.gw-a", Model: "model-a"},
	}); err != nil {
		t.Fatal(err)
	}
}

func requireBaselineCatalog(t *testing.T, s *Component) {
	t.Helper()
	out, _ := readExtensionModelCatalog(t, s)
	requireCatalogPurposeBinding(t, out, "assistant", "launcher.gw-a", "model-a")
	requireCatalogTierBinding(t, out, "ops", "launcher.gw-a", "model-a")
}

func TestModelCatalogProfileSwitchAndRollback(t *testing.T) {
	s, _, st := modelServiceL3(t)
	seedCatalogProfiles(t, s, st)
	requireBaselineCatalog(t, s)
	if rec := request(s, http.MethodPost, "/api/v1/model-profiles/performance/apply", ""); rec.Code != http.StatusOK {
		t.Fatalf("apply performance: %d %s", rec.Code, rec.Body)
	}
	out, _ := readExtensionModelCatalog(t, s)
	requireCatalogPurposeBinding(t, out, "assistant", "launcher.gw-b", "model-b")
	requireCatalogTierBinding(t, out, "ops", "launcher.gw-b", "model-b")
	if rec := request(s, http.MethodPost, "/api/v1/model-profiles/rollback", ""); rec.Code != http.StatusOK {
		t.Fatalf("rollback: %d %s", rec.Code, rec.Body)
	}
	requireBaselineCatalog(t, s)
}

func TestModelCatalogConcurrentReadsAndProfileSwitches(t *testing.T) {
	s, _, st := modelServiceL3(t)
	seedCatalogProfiles(t, s, st)
	done := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(done) }) }
	defer stop()
	errs := make(chan error, 4)
	var started, readers sync.WaitGroup
	started.Add(4)
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			first := true
			for {
				rec := extensionCatalogResponse(s)
				if first {
					started.Done()
					first = false
				}
				if rec.Code != http.StatusOK {
					errs <- fmt.Errorf("catalog read: %d %s", rec.Code, rec.Body)
					return
				}
				var out extensionModelCatalogView
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					errs <- fmt.Errorf("catalog JSON: %w", err)
					return
				}
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}
	started.Wait()
	for range 5 {
		for _, id := range []string{"performance", "baseline"} {
			rec := request(s, http.MethodPost, "/api/v1/model-profiles/"+id+"/apply", "")
			if rec.Code != http.StatusOK {
				stop()
				readers.Wait()
				t.Fatalf("apply %s: %d %s", id, rec.Code, rec.Body)
			}
		}
	}
	stop()
	readers.Wait()
	select {
	case err := <-errs:
		t.Fatal(err)
	default:
	}
	requireBaselineCatalog(t, s)
}
