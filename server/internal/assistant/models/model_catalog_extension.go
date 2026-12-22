package models

import (
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// extensionModelCatalogView is the complete models.catalog.read snapshot. Dedicated types, rather than filtered
// model-configuration maps, keep future fields out until each is deliberately added to this contract.
type extensionModelCatalogView struct {
	Purposes  []extensionCatalogPurpose `json:"purposes"`
	Tiers     []extensionModelTier      `json:"tiers"`
	Providers []extensionModelProvider  `json:"providers"`
}

type extensionCatalogPurpose struct {
	ID       string `json:"id"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

type extensionModelTier struct {
	ID         string                        `json:"id"`
	Candidates []extensionModelTierCandidate `json:"candidates"`
}

type extensionModelTierCandidate struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

type extensionModelProvider struct {
	ID        string                  `json:"id"`
	Kind      string                  `json:"kind"`
	Model     string                  `json:"model,omitempty"`
	Managed   bool                    `json:"managed"`
	Hidden    bool                    `json:"hidden,omitempty"`
	Models    []extensionCatalogModel `json:"models"`
	ModelSync *extensionModelSync     `json:"model_sync,omitempty"`
}

type extensionModelSync struct {
	State    assistantwire.GatewayModelSyncState `json:"state"`
	SyncedAt time.Time                           `json:"synced_at,omitzero"`
	Unlisted []string                            `json:"unlisted_models"`
}

// extensionCatalogModel is saved model metadata safe for catalog drift checks. Display names, descriptions, pricing,
// provenance and manual-edit metadata are deliberately absent.
type extensionCatalogModel struct {
	ID              string   `json:"id"`
	ContextWindow   int      `json:"context_window,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	Efforts         []string `json:"efforts,omitempty"`
	AllEfforts      []string `json:"all_efforts,omitempty"`
	DefaultEffort   string   `json:"default_effort,omitempty"`
	NoEffort        bool     `json:"no_effort,omitempty"`
	ImageInput      *bool    `json:"image_input,omitempty"`
	ToolCalls       *bool    `json:"tool_calls,omitempty"`
}

func extensionModelCatalogProviders(providers []ModelProvider) []extensionModelProvider {
	out := make([]extensionModelProvider, 0, len(providers))
	for _, p := range providers {
		v := extensionModelProvider{
			ID: p.ID, Kind: p.Kind, Model: p.Model, Managed: p.Source == "persona", Hidden: p.Hidden,
			Models: make([]extensionCatalogModel, 0, len(p.Models)),
		}
		for _, m := range p.Models {
			v.Models = append(v.Models, extensionCatalogModel{
				ID: m.ID, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens,
				Efforts: slices.Clone(m.Efforts), AllEfforts: slices.Clone(m.AllEfforts), DefaultEffort: m.DefaultEffort,
				NoEffort: m.NoEffort, ImageInput: m.ImageInput, ToolCalls: m.ToolCalls,
			})
		}
		if p.ModelSync != nil {
			v.ModelSync = &extensionModelSync{
				State: p.ModelSync.State, SyncedAt: p.ModelSync.SyncedAt,
				Unlisted: append([]string{}, p.ModelSync.Unlisted...),
			}
		}
		out = append(out, v)
	}
	return out
}

func extensionTierCandidateForCatalog(candidate TierCandidate) extensionModelTierCandidate {
	binding := bindingForTierCandidate(candidate)
	if candidate.Launcher == "" {
		binding.Provider = ""
		if name, ok := proto.ShellChannelLauncher(candidate.Channel); ok {
			binding.Provider = LauncherProvider(name)
		}
	}
	return extensionModelTierCandidate{Provider: binding.Provider, Model: binding.Model}
}

// serveExtensionModelCatalog answers the dedicated redacted route without usage, other extensions' purposes, profile
// prose or history. Full credentials receive the same harmless projection; the existing full configuration is unchanged.
func (c *Component) serveExtensionModelCatalog(w http.ResponseWriter, r *http.Request) {
	ctx := withLocalDefaultProbe(c.host.WithRequestDeviceMemo(r.Context()))
	providers := c.ModelProviders(ctx)
	out := extensionModelCatalogView{
		Purposes: []extensionCatalogPurpose{}, Tiers: []extensionModelTier{},
		Providers: extensionModelCatalogProviders(providers),
	}
	for _, id := range ModelConfigIDs {
		p, err := c.ModelPurpose(ctx, id, providers)
		if err != nil {
			writeExtensionModelCatalogError(w, http.StatusInternalServerError)
			return
		}
		out.Purposes = append(out.Purposes, extensionCatalogPurpose{ID: id, Provider: p.Effective.Provider, Model: p.Effective.Model})
	}
	if extensionID := r.Header.Get(assistantwire.ExtensionHeader); extensionID != "" {
		for _, x := range c.ModelExtensions(ctx) {
			if x.ID != extensionID {
				continue
			}
			id := assistantwire.ExtensionPurposePrefix + x.StorageKey()
			p, err := c.ModelPurpose(ctx, id, providers)
			if err != nil {
				writeExtensionModelCatalogError(w, http.StatusInternalServerError)
				return
			}
			out.Purposes = append(out.Purposes, extensionCatalogPurpose{ID: id, Provider: p.Effective.Provider, Model: p.Effective.Model})
			break
		}
	}
	profile, err := c.ActiveTiers(ctx)
	if err != nil {
		writeExtensionModelCatalogError(w, http.StatusInternalServerError)
		return
	}
	if profile != nil {
		for _, id := range slices.Sorted(maps.Keys(profile.Tiers)) {
			tier := extensionModelTier{ID: id, Candidates: []extensionModelTierCandidate{}}
			for _, candidate := range profile.Tiers[id].List() {
				tier.Candidates = append(tier.Candidates, extensionTierCandidateForCatalog(candidate))
			}
			out.Tiers = append(out.Tiers, tier)
		}
	}
	apierr.WriteJSON(w, out)
}

// extensionProviderModelsView is the online half of models.catalog.read: no machine, local default, lock reason,
// custom model, display name, description or agent detail accompanies the provider's model metadata.
type extensionProviderModelsView struct {
	Models []extensionOnlineProviderModel `json:"models"`
}

type extensionOnlineProviderModel struct {
	ID            string   `json:"id"`
	ContextWindow int      `json:"context_window,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	Default       bool     `json:"default,omitempty"`
}

func providerModelsForExtension(res proto.LauncherModels) extensionProviderModelsView {
	out := extensionProviderModelsView{Models: []extensionOnlineProviderModel{}}
	for _, m := range res.Models {
		if m.Custom {
			continue
		}
		out.Models = append(out.Models, extensionOnlineProviderModel{
			ID: m.ID, ContextWindow: m.ContextWindow, Efforts: slices.Clone(m.Efforts),
			DefaultEffort: m.DefaultEffort, Default: m.Default,
		})
	}
	return out
}

// Provider and node failures can contain addresses, credentials or local paths. Extensions receive one safe message.
func writeExtensionModelCatalogError(w http.ResponseWriter, status int) {
	apierr.Write(w, status, i18n.Err("assistant-execution.err_discovery"))
}
