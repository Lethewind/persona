package models

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func gatewayCatalogForTest(ids ...string) *gatewayModelCatalog {
	rows := make([]proto.ProviderModel, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, proto.ProviderModel{ID: id})
	}
	return &gatewayModelCatalog{Models: rows}
}

func TestAutomaticProviderSkipsUnlistedDefaults(t *testing.T) {
	stored := []StoredLauncher{
		{KeySealed: "first-key", ManagedLauncher: proto.ManagedLauncher{
			Name: "first", Kind: "api", BaseURL: "https://first.example.com", Model: "old-first",
		}, GatewayCatalog: gatewayCatalogForTest("other")},
		{KeySealed: "second-key", ManagedLauncher: proto.ManagedLauncher{
			Name: "second", Kind: "api", BaseURL: "https://second.example.com", Model: "current-second",
		}, GatewayCatalog: gatewayCatalogForTest("current-second")},
	}
	if got := FallbackAPIProviderFrom(stored, nil); got != "second" {
		t.Fatalf("automatic provider = %q, want second", got)
	}

	stored[1].GatewayCatalog = gatewayCatalogForTest("other")
	if got := FallbackAPIProviderFrom(stored, nil); got != "" {
		t.Fatalf("provider with every default unlisted = %q, want none", got)
	}

	stored[0].GatewayCatalog = nil
	if got := FallbackAPIProviderFrom(stored, nil); got != "first" {
		t.Fatalf("provider with an unknown catalog = %q, want first", got)
	}
}

func TestFallbackLauncherSkipsUnlistedDefault(t *testing.T) {
	newService := func(t *testing.T, primaryCatalog, backupCatalog []string) *Component {
		f := newFakeHub().withMachine()
		f.ownModels = true
		f.launcherList = []proto.Launcher{
			{Name: "primary-cli", Agent: "codex", Model: "primary-old"},
			{Name: "backup-cli", Agent: "codex", Model: "backup-current"},
		}
		s := newServiceOn(t, f, newMemStoreL3())
		putLaunchers(t, s,
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
				Name: "primary-cli", Agent: "codex", Model: "primary-old",
			}, GatewayCatalog: gatewayCatalogForTest(primaryCatalog...)},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
				Name: "backup-cli", Agent: "codex", Model: "backup-current",
			}, GatewayCatalog: gatewayCatalogForTest(backupCatalog...)},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
				Name: "auto-code", Kind: proto.KindFallback,
				Fallbacks: []proto.FallbackTarget{
					{Provider: "launcher.primary-cli"},
					{Provider: "launcher.backup-cli", Model: "backup-current"},
				},
			}},
		)
		return s
	}

	t.Run("uses the next healthy target", func(t *testing.T) {
		s := newService(t, []string{"other"}, []string{"backup-current"})
		if err := s.SaveModelRecord(context.Background(), "assistant", 0, assistantwire.ModelBinding{Provider: "launcher.auto-code"}); err != nil {
			t.Fatal(err)
		}
		params := map[string]any{"machine_id": "server"}
		if err := s.ApplyModel(context.Background(), "assistant", params); err != nil {
			t.Fatal(err)
		}
		if params["launcher"] != "backup-cli" || params["model"] != "backup-current" {
			t.Fatalf("resolved fallback = %+v, want backup-cli / backup-current", params)
		}
	})

	t.Run("refuses when every target is unlisted", func(t *testing.T) {
		s := newService(t, []string{"other"}, []string{"other"})
		if err := s.SaveModelRecord(context.Background(), "assistant", 0, assistantwire.ModelBinding{Provider: "launcher.auto-code"}); err != nil {
			t.Fatal(err)
		}
		err := s.ApplyModel(context.Background(), "assistant", map[string]any{"machine_id": "server"})
		if err == nil || !strings.Contains(err.Error(), "auto-code") {
			t.Fatalf("fallback with every target unlisted: %v", err)
		}
	})

	t.Run("keeps an explicitly forced model", func(t *testing.T) {
		s := newService(t, []string{"other"}, []string{"other"})
		binding := assistantwire.ModelBinding{Provider: "launcher.auto-code", Model: "forced-model"}
		if err := s.SaveModelRecord(context.Background(), "assistant", 0, binding); err != nil {
			t.Fatal(err)
		}
		params := map[string]any{"machine_id": "server"}
		if err := s.ApplyModel(context.Background(), "assistant", params); err != nil {
			t.Fatal(err)
		}
		if params["launcher"] != "primary-cli" || params["model"] != "forced-model" {
			t.Fatalf("explicit model changed to %+v", params)
		}
	})

	t.Run("checks a pinned target model with an inherited override", func(t *testing.T) {
		s := newService(t, []string{"other"}, []string{"backup-current"})
		stored := s.StoredLaunchers(context.Background())
		for i := range stored {
			if stored[i].Name == "auto-code" {
				stored[i].Fallbacks[0].Model = "primary-old"
			}
		}
		putLaunchers(t, s, stored...)
		binding := assistantwire.ModelBinding{Provider: "launcher.auto-code", Model: "forced-model"}
		if err := s.SaveModelRecord(context.Background(), "assistant", 0, binding); err != nil {
			t.Fatal(err)
		}
		params := map[string]any{"machine_id": "server"}
		if err := s.ApplyModel(context.Background(), "assistant", params); err != nil {
			t.Fatal(err)
		}
		if params["launcher"] != "backup-cli" || params["model"] != "backup-current" {
			t.Fatalf("fallback with a retired pinned target = %+v, want backup-cli / backup-current", params)
		}
	})
}

func TestTierCandidatesSkipUnlistedModels(t *testing.T) {
	s, f, _ := modelService(t)
	f.launcherList = []proto.Launcher{
		{Name: "primary", Agent: "claude", Model: "primary-old"},
		{Name: "backup", Agent: "claude", Model: "backup-current"},
	}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{
			{ID: "primary-old"}, {ID: "backup-current"},
		}}, nil
	})
	putLaunchers(t, s,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "primary", Agent: "claude", Model: "primary-old",
		}, GatewayCatalog: gatewayCatalogForTest("other")},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "backup", Agent: "claude", Model: "backup-current",
		}, GatewayCatalog: gatewayCatalogForTest("backup-current")},
	)
	profile := &ModelProfile{ID: "test", Tiers: map[string]ModelTier{
		"core": {Candidates: []TierCandidate{
			{Launcher: "primary", Model: "primary-old"},
			{Launcher: "backup", Model: "backup-current"},
		}},
	}}

	for _, tc := range []struct {
		name  string
		facts TierFacts
	}{
		{name: "ordered choice", facts: TierFacts{Machine: "server", Profile: profile}},
		{name: "continuation", facts: TierFacts{Machine: "server", Profile: profile, Keep: &TierKeep{Prev: TaskDispatch{
			Tier: "core", Candidate: 0, Launcher: "primary", Model: "primary-old",
		}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pick, err := s.PickTierCandidate(context.Background(), "core", tc.facts)
			if err != nil {
				t.Fatal(err)
			}
			if got := pick.Tier.First(); got.Launcher != "backup" || got.Model != "backup-current" {
				t.Fatalf("selected candidate = %+v, want backup / backup-current", got)
			}
		})
	}

	t.Run("empty candidate uses the provider default check", func(t *testing.T) {
		p := CloneModelProfile(*profile)
		tier := p.Tiers["core"]
		tier.Candidates[0].Model = ""
		p.Tiers["core"] = tier
		pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: &p})
		if err != nil {
			t.Fatal(err)
		}
		if got := pick.Tier.First(); got.Launcher != "backup" {
			t.Fatalf("selected candidate = %+v, want backup", got)
		}
	})

	t.Run("single unlisted candidate is refused", func(t *testing.T) {
		p := &ModelProfile{ID: "single", Tiers: map[string]ModelTier{
			"core": {Launcher: "primary", Model: "primary-old"},
		}}
		_, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: p})
		if err == nil || !strings.Contains(err.Error(), "primary-old") {
			t.Fatalf("single unlisted candidate: %v", err)
		}
	})

	t.Run("all unlisted candidates are refused", func(t *testing.T) {
		putLaunchers(t, s,
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
				Name: "primary", Agent: "claude", Model: "primary-old",
			}, GatewayCatalog: gatewayCatalogForTest("other")},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
				Name: "backup", Agent: "claude", Model: "backup-current",
			}, GatewayCatalog: gatewayCatalogForTest("other")},
		)
		_, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: profile})
		if err == nil || !strings.Contains(err.Error(), "primary-old") || !strings.Contains(err.Error(), "backup-current") {
			t.Fatalf("all unlisted candidates: %v", err)
		}
	})
}

func TestTierCandidateFamilyPassesGatewayCatalogCheck(t *testing.T) {
	s, f, _ := modelService(t)
	f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex", Model: "gpt-current"}}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{{ID: "gpt-current", Default: true}}}, nil
	})
	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "codex", Agent: "codex", Model: "gpt-current",
	}, GatewayCatalog: gatewayCatalogForTest("gpt-current")})
	profile := &ModelProfile{ID: "aliases", Tiers: map[string]ModelTier{
		"core": {Launcher: "codex", Model: "gpt"},
	}}
	pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if got := pick.Tier.First(); got.Launcher != "codex" {
		t.Fatalf("selected candidate = %+v, want codex", got)
	}
}

func TestResolvedDefaultWarnsWhenGatewayUnlistsIt(t *testing.T) {
	s, _, _ := modelService(t)
	stored := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "managed", Agent: "claude", Model: "old-default",
	}, GatewayCatalog: gatewayCatalogForTest("current")}
	providers := []ModelProvider{{
		ID: "launcher.managed", Name: "Managed", Kind: "launcher", Source: "persona", Model: "old-default",
	}}
	p := ModelPurpose{
		ID: "assistant", Kind: "launcher",
		Effective: assistantwire.ModelBinding{Provider: "launcher.managed"},
	}
	resolved := s.resolvePurposeBinding(context.Background(), i18n.En, p, providers, []StoredLauncher{stored})
	if resolved == nil || !strings.Contains(resolved.Warning, "old-default") || !strings.Contains(resolved.Warning, "Managed") {
		t.Fatalf("unlisted default diagnostic = %+v", resolved)
	}

	stored.GatewayCatalog = gatewayCatalogForTest("old-default")
	resolved = s.resolvePurposeBinding(context.Background(), i18n.En, p, providers, []StoredLauncher{stored})
	if resolved == nil || resolved.Warning != "" {
		t.Fatalf("listed default diagnostic = %+v, want no warning", resolved)
	}
}
