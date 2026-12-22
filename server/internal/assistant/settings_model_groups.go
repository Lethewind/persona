package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/modelprose"
	"github.com/nwverse/persona/server/internal/i18n"
)

// modelGroupOwnSettings exposes the existing model configuration through the same approval gate as other own settings.
// Provider IDs, effective bindings and revisions come from modelPurpose; no credential field is part of either view.
func (s *Service) modelGroupOwnSettings() []ownSetting {
	actions := []string{"get", "set", "test"}
	out := make([]ownSetting, 0, len(models.BackgroundModelGroupIDs))
	for _, id := range append(slices.Clone(models.BackgroundModelGroupIDs), models.PurposeLarkAgent, models.PurposeLarkxGuest) {
		id := id
		larkStyle := id == models.PurposeLarkAgent || id == models.PurposeLarkxGuest
		canFollow := id != "kb"
		about, value := modelprose.CatalogProse(models.PurposeName(i18n.En, id), larkStyle, canFollow)
		out = append(out, ownSetting{
			Setting: Setting{Key: models.ModelKey(id), Title: models.PurposeName(i18n.En, id), Actions: actions, About: about, Value: value},
			get:     func(ctx context.Context) (string, error) { return s.models().ModelGroupSetting(ctx, id) },
			set: func(ctx context.Context, v json.RawMessage) (*ownChange, error) {
				return s.setModelGroupProvider(ctx, id, v)
			},
			change: func(ctx context.Context, action string, v json.RawMessage) (*ownChange, error) {
				return s.testModelGroupProvider(ctx, id, action, v)
			},
			cardTitle: func(l i18n.Lang) string { return models.PurposeName(l, id) },
		})
	}
	return out
}

// testModelGroupProvider is the read-only test action. It uses the existing launcher check and returns an ordinary
// result even when the remote check fails: the structured check, not a tool transport error, is what failed.
func (s *Service) testModelGroupProvider(ctx context.Context, id, action string, v json.RawMessage) (*ownChange, error) {
	if action != "test" {
		return nil, fmt.Errorf("%s does not take %q", models.ModelKey(id), action)
	}
	providerID, err := models.ModelGroupProviderValue(v)
	if err != nil {
		return nil, err
	}
	providers := s.models().ModelProviders(ctx)
	p, err := s.models().ModelPurpose(ctx, id, providers)
	if err != nil {
		return nil, err
	}
	provider, err := models.ModelGroupProviderChoice(p, providers, providerID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, models.LauncherCheckTimeout)
	defer cancel()
	machine, check, err := s.models().CheckModelProvider(ctx, provider, "", "model_run")
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(map[string]any{"key": models.ModelKey(id), "provider": providerID, "machine": machine, "check": check, "api_warning": s.models().BindingAPIWarning(ctx, p.Kind, ModelBinding{Provider: providerID, Model: provider.Model})})
	if err != nil {
		return nil, err
	}
	return &ownChange{summary: string(raw)}, nil
}

// getTerminalCooldown returns the resolved terminal-model cooldown document for persona_settings.
func (s *Service) getTerminalCooldown(ctx context.Context) (string, error) {
	return s.models().TerminalCooldownDocument(ctx)
}

// setTerminalCooldown validates and persists the cooldown document through the models component, sharing the HTTP
// route's parser and limits; the standard owner approval gate wraps the returned proposal.
func (s *Service) setTerminalCooldown(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	change, err := s.models().PrepareTerminalCooldown(ctx, raw)
	if err != nil {
		return nil, err
	}
	if change == nil || change.Unchanged() {
		return &ownChange{summary: "assistant.model_terminal_cooldown is unchanged"}, nil
	}
	return &ownChange{cardText: change.CardText,
		preview: &settingChangePreview{before: change.Before(), after: change.After()}, apply: change.Apply}, nil
}

// setQuotaRouting is setTerminalCooldown for the quota routing document (models.PrepareQuotaRouting).
func (s *Service) setQuotaRouting(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	change, err := s.models().PrepareQuotaRouting(ctx, raw)
	if err != nil {
		return nil, err
	}
	if change.Unchanged() {
		return &ownChange{summary: settings.QuotaRoutingKey + " is unchanged"}, nil
	}
	return &ownChange{cardText: change.CardText,
		preview: &settingChangePreview{before: change.Before(), after: change.After()}, apply: change.Apply}, nil
}

// Bind the same validated model edit to the individual writer and batch transaction.
func (s *Service) setModelGroupProvider(ctx context.Context, id string, v json.RawMessage) (*ownChange, error) {
	prep, unchanged, err := s.models().PrepareGroupSetting(ctx, id, v)
	if err != nil {
		return nil, err
	}
	if unchanged != "" {
		return &ownChange{summary: unchanged}, nil
	}
	revision := prep.Revision()
	ch := &ownChange{
		stage: prep.Stage, cardText: prep.Card, revision: &revision,
		applyChecksProposal: true, proposalDigest: prep.Digest(),
		apply: func(ctx context.Context) (string, error) { return s.models().ApplyModelGroupPatch(ctx, prep) },
	}
	if prep.Guarded() {
		ch.decisionClass = prep.Guard().DecisionClass()
		if prep.Guard().ReversibleOK() {
			before, after, restore := prep.Restore()
			ch.reversible = &reversibleSetting{before: before, after: after, customSave: ch.apply, restoreArgs: restore}
		}
	}
	return ch, nil
}
