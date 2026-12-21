package assistant

import (
	"bytes"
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
				if larkStyle {
					return s.setModelGroupObject(ctx, id, v, false)
				}
				trimmed := bytes.TrimSpace(v)
				if len(trimmed) > 0 && trimmed[0] == '"' {
					return s.setModelGroupProvider(ctx, id, v)
				}
				if bytes.Equal(trimmed, []byte("null")) {
					if !canFollow {
						return s.setModelGroupProvider(ctx, id, v)
					}
					clear := json.RawMessage("null")
					return s.setModelGroupPatch(ctx, id, models.ModelPatch{Provider: clear, Model: clear, Effort: clear, Orchestrator: clear}, false, false)
				}
				return s.setModelGroupObject(ctx, id, v, true)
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

// setModelGroupObject accepts the sparse {"provider"?, "model"?, "effort"?} object (and the parser's provider
// string/null shapes) for the Lark /agent, private-chat guest and background model groups. strictList enforces the
// background groups' advertised model/effort lists. Writes need the owner's approval.
func (s *Service) setModelGroupObject(ctx context.Context, id string, v json.RawMessage, strictList bool) (*ownChange, error) {
	patch, err := models.ParseModelGroupValue(v, models.PurposeName(i18n.En, id))
	if err != nil {
		return nil, err
	}
	return s.setModelGroupPatch(ctx, id, patch, false, strictList)
}

func (s *Service) setModelGroupProvider(ctx context.Context, id string, v json.RawMessage) (*ownChange, error) {
	providerID, err := models.ModelGroupProviderValue(v)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(providerID)
	return s.setModelGroupPatch(ctx, id, models.ModelPatch{Provider: raw}, true, false)
}

// setModelGroupPatch builds the approval proposal for one validated sparse edit. The models component owns
// validation and persistence; this binding owns the assistant tool's card, decision class and exact restore.
func (s *Service) setModelGroupPatch(ctx context.Context, id string, patch models.ModelPatch, providerRequired, strictList bool) (*ownChange, error) {
	prep, err := s.models().PrepareModelGroupPatch(ctx, id, patch, providerRequired, strictList)
	if err != nil {
		return nil, err
	}
	if prep.Unchanged() {
		if providerRequired {
			text := fmt.Sprintf("%s already has provider %s; nothing to change.", models.ModelKey(id), mustProvider(patch))
			if warning := s.models().BindingAPIWarning(ctx, prep.Purpose().Kind, prep.Purpose().Effective); warning != "" {
				text += "\n\n" + warning
			}
			return &ownChange{summary: text}, nil
		}
		return &ownChange{summary: fmt.Sprintf("%s is unchanged; nothing to do.", models.ModelKey(id))}, nil
	}
	revision := prep.Revision()
	applyFn := func(ctx context.Context) (string, error) {
		return s.models().ApplyModelGroupPatch(ctx, prep)
	}
	ch := &ownChange{
		proposalDigest:      prep.Digest(),
		applyChecksProposal: true,
		revision:            &revision,
		cardText:            func(lang i18n.Lang) string { return prep.Card(lang) },
		apply:               applyFn,
	}
	if providerRequired || strictList {
		decorateModelGroupGuard(id, prep, ch, providerRequired)
	}
	return ch, nil
}

func mustProvider(patch models.ModelPatch) string {
	var p string
	_ = json.Unmarshal(patch.Provider, &p)
	return p
}

// decorateModelGroupGuard adds the spend/API-warning decision class and, when reversible, the exact restore
// arguments. Provider-string edits restore the prior provider ID; object edits restore the full prior override so a
// model/effort-only change is undone precisely.
func decorateModelGroupGuard(id string, prep models.ModelGroupPreparation, ch *ownChange, providerRequired bool) {
	verdict := prep.Guard()
	ch.decisionClass = verdict.DecisionClass()
	if !verdict.ReversibleOK() {
		return
	}
	before := prep.Purpose().Override
	var restoreArgs json.RawMessage
	var beforeAudit any
	if providerRequired {
		restoreProvider := before.Provider
		if restoreProvider == "" {
			restoreProvider = prep.Before().Provider
		}
		if restoreProvider != "" {
			restoreArgs = reversibleSettingJSON(map[string]any{"action": "set", "key": models.ModelKey(id), "value": restoreProvider})
		}
		beforeAudit = map[string]any{"revision": prep.Revision(), "provider": restoreProvider, "override": before, "effective": prep.Before(), "inherited": prep.InheritedBefore()}
	} else {
		orNull := func(v string) any {
			if v == "" {
				return nil
			}
			return v
		}
		restoreValue := map[string]any{"provider": orNull(before.Provider), "model": orNull(before.Model), "effort": orNull(before.Effort)}
		restoreArgs = reversibleSettingJSON(map[string]any{"action": "set", "key": models.ModelKey(id), "value": restoreValue})
		beforeAudit = map[string]any{"revision": prep.Revision(), "override": before, "effective": prep.Before(), "inherited": prep.InheritedBefore()}
	}
	ch.reversible = &reversibleSetting{
		before:      reversibleSettingJSON(beforeAudit),
		after:       reversibleSettingJSON(map[string]any{"revision": prep.Revision(), "override": prep.Binding(), "effective": prep.After()}),
		customSave:  ch.apply,
		restoreArgs: restoreArgs,
	}
}
