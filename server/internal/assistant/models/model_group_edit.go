package models

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ModelGroupPreparation is one validated sparse edit of a model-config group at one record revision. The root
// persona_settings binding turns it into an approval card; all validation, resolution and persistence live here so
// the assistant root package keeps shrinking. Fields stay unexported with accessors because the domain ratchet
// counts exported structs with exported fields as app-exported-record.
type ModelGroupPreparation struct {
	purpose                      ModelPurpose
	patch                        ModelPatch
	providerRequired, strictList bool
	digest                       string
	guard                        settings.PayloadGuardVerdict
	binding                      assistantwire.ModelBinding
	before, after                assistantwire.ModelBinding
	inheritedBefore              bool
	inheritedAfter               bool
	unchanged                    bool
	apiWarning                   string
}

func (p ModelGroupPreparation) Purpose() ModelPurpose               { return p.purpose }
func (p ModelGroupPreparation) Digest() string                      { return p.digest }
func (p ModelGroupPreparation) Guard() settings.PayloadGuardVerdict { return p.guard }
func (p ModelGroupPreparation) Binding() assistantwire.ModelBinding { return p.binding }
func (p ModelGroupPreparation) Before() assistantwire.ModelBinding  { return p.before }
func (p ModelGroupPreparation) After() assistantwire.ModelBinding   { return p.after }
func (p ModelGroupPreparation) InheritedBefore() bool               { return p.inheritedBefore }
func (p ModelGroupPreparation) Unchanged() bool                     { return p.unchanged }
func (p ModelGroupPreparation) APIWarning() string                  { return p.apiWarning }
func (p ModelGroupPreparation) Revision() int64                     { return p.purpose.Revision }

// Card renders the localized before → after approval text.
func (p ModelGroupPreparation) Card(l i18n.Lang) string {
	return ModelGroupCardText(l, p.purpose.ID, p.before, p.after, p.inheritedBefore, p.inheritedAfter, p.apiWarning)
}

// BindingOverridden reports whether a stored binding carries any explicit field.
func BindingOverridden(b assistantwire.ModelBinding) bool {
	return b.Provider != "" || b.Model != "" || b.Effort != "" || b.PermissionMode != "" || !b.Orchestrator.Empty()
}

// PrepareModelGroupPatch validates a sparse patch exactly as the HTTP purpose editor does, under the model lock so
// the validated revision and the eventual write cannot drift. providerRequired keeps the original persona_settings
// contract that a provider-only set names a compatible provider. strictList additionally requires a named model and
// effort to be in the selected provider's advertised lists (the four background groups' object contract).
func (c *Component) PrepareModelGroupPatch(ctx context.Context, id string, in ModelPatch, providerRequired, strictList bool) (ModelGroupPreparation, error) {
	c.LockModels()
	defer c.UnlockModels()
	return c.prepareModelGroupPatchLocked(ctx, id, in, providerRequired, strictList)
}

func (c *Component) prepareModelGroupPatchLocked(ctx context.Context, id string, in ModelPatch, providerRequired, strictList bool) (ModelGroupPreparation, error) {
	var out ModelGroupPreparation
	if c.host.Store() == nil {
		return out, i18n.Err("assistant-models.err_no_database")
	}
	ctx = c.freshModelRead(ctx)
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return out, err
	}
	ctx = WithManagedSnapshot(ctx, stored)
	p, err := c.ModelPurposeDef(ctx, id)
	if err != nil {
		return out, err
	}
	basis, result, err := c.modelEvaluator(ctx).bindingSnapshot(p)
	if err != nil {
		return out, err
	}
	providers := c.ModelProviders(ctx)
	p = c.describeModelPurpose(ctx, p, providers, stored, result)
	providerID := p.Override.Provider
	if in.Provider != nil && string(in.Provider) != "null" {
		if err := json.Unmarshal(in.Provider, &providerID); err != nil {
			return out, i18n.Err("assistant-models.err_provider_type")
		}
	}
	if strictList && providerID == "" {
		// A sparse background-group edit may change model/effort while the record inherits its provider; resolve the
		// effective one so provider metadata, the spend guard and default-model display classify the edit correctly.
		providerID = p.Effective.Provider
	}
	var selected ModelProvider
	switch {
	case providerRequired:
		selected, err = ModelGroupProviderChoice(p, providers, providerID)
		if err != nil {
			return out, err
		}
	case strictList && in.Provider != nil && string(in.Provider) != "null":
		// An object that names a provider must satisfy the same compatible-provider contract as the string form.
		selected, err = ModelGroupProviderChoice(p, providers, providerID)
		if err != nil {
			return out, err
		}
	case strictList:
		// A model/effort-only object keeps the current provider; resolve its metadata so the spend/API guard
		// classifies the change and the card can show the provider default.
		for _, candidate := range providers {
			if candidate.ID == providerID {
				selected = candidate
				break
			}
		}
	}
	out.patch, out.providerRequired, out.strictList = in, providerRequired, strictList
	out.purpose, out.before, out.inheritedBefore = p, p.Effective, !BindingOverridden(p.Override)
	b, err := PatchModel(p.Override, in)
	if err != nil {
		return out, err
	}
	// An explicitly named model is a local advertised-list choice: reject it before triage or launcher work and name
	// the valid models. Effort is checked after resolution below, since a provider switch without a model lands on the
	// new provider's default rather than the old effective model.
	if strictList && b != (assistantwire.ModelBinding{}) {
		if err := ValidateBackgroundGroupModel(providers, providerID, in.Model); err != nil {
			return out, err
		}
	}
	effective, err := c.ResolveModelEdit(ctx, p, b)
	if err != nil {
		return out, err
	}
	if b != (assistantwire.ModelBinding{}) {
		if strictList {
			if err := ValidateBackgroundGroupEffort(providers, in, b, effective); err != nil {
				return out, err
			}
		}
		if err := c.ValidateModel(ctx, p, effective, providers); err != nil {
			return out, err
		}
	}
	out.binding, out.after = b, effective
	out.inheritedAfter = !BindingOverridden(b)
	out.apiWarning = c.BindingAPIWarning(ctx, p.Kind, effective)
	if p.Kind == "api" {
		if cfg, err := c.ApiConfig(ctx, effective); err == nil {
			out.after.Model, out.after.Effort = cfg.Model, cfg.ReasoningEffort
		}
	}
	if out.after.Model == "" && selected.Model != "" {
		out.after.Model = selected.Model
	}
	out.unchanged = b == p.Override
	// Decide spend and permission scope on the same provider snapshot as the edit.
	if id == "assistant" {
		name := strings.TrimPrefix(b.Provider, "launcher.")
		out.guard = settings.EvaluateLauncherGuard(c.IsAPILauncher(ctx, name), c.LauncherAPIWarning(ctx, name, ""), effective.PermissionMode)
	} else if providerRequired || strictList {
		kind := selected.Kind
		if kind != "api" && c.IsAPIProvider(ctx, cmp.Or(b.Provider, effective.Provider)) {
			kind = "api"
		}
		warning := out.apiWarning
		if warning == "" {
			warning = c.BindingAPIWarning(ctx, "api", out.after)
		}
		out.guard = settings.EvaluateModelGroupGuard(kind, warning, out.after)
	}
	out.digest = bindingDigest(basis.digest, b, out.before, out.after, out.apiWarning, out.guard.DecisionClass(), c.inheritanceRevisionBinding(ctx, p.MachineID, effective))
	return out, nil
}

// CommitModelGroupPatch revalidates the complete approval, including fields omitted from the
// localized card. A concurrent change requires a new decision, never a rebase of the patch.
func (c *Component) CommitModelGroupPatch(ctx context.Context, approved ModelGroupPreparation) error {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	return c.commitModelGroupPatchLocked(ctx, approved)
}

func (c *Component) commitModelGroupPatchLocked(ctx context.Context, approved ModelGroupPreparation) error {
	id := approved.purpose.ID
	fresh, err := c.prepareModelGroupPatchLocked(ctx, id, approved.patch, approved.providerRequired, approved.strictList)
	if err != nil {
		return fmt.Errorf("%w: revalidate the approved model binding: %w", approvalops.ErrNotApplied, err)
	}
	if fresh.unchanged || fresh.digest != approved.digest {
		return fmt.Errorf("%w: %w", approvalops.ErrStale, ErrModelConflict)
	}
	err = c.SaveModelRecord(ctx, id, fresh.Revision(), fresh.binding)
	if errors.Is(err, ErrModelConflict) {
		return fmt.Errorf("%w: %w", approvalops.ErrStale, err)
	}
	return err
}

// ApplyModelGroupPatch also reads the saved view for the settings tool's receipt.
func (c *Component) ApplyModelGroupPatch(ctx context.Context, approved ModelGroupPreparation) (string, error) {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	if err := c.commitModelGroupPatchLocked(ctx, approved); err != nil {
		return "", err
	}
	id := approved.purpose.ID
	text, err := c.ModelGroupSetting(c.freshModelRead(ctx), id)
	if err != nil {
		return fmt.Sprintf("Saved %s, but reading back the saved view failed: %v", ModelKey(id), err), nil
	}
	return text, nil
}

// PrepareGroupSetting accepts a provider name, a sparse edit or a reset to
// inheritance. The same preparation drives the approval, restore and batch write.
func (c *Component) PrepareGroupSetting(ctx context.Context, id string, value json.RawMessage) (ModelGroupPreparation, string, error) {
	var patch ModelPatch
	var err error
	raw := bytes.TrimSpace(value)
	background := id != PurposeLarkAgent && id != PurposeLarkxGuest
	reset := bytes.Equal(raw, []byte("null"))
	providerOnly := background && (len(raw) > 0 && raw[0] == '"' || reset && id == "kb")
	strict := background && !providerOnly && !reset
	var provider string
	switch {
	case providerOnly:
		provider, err = ModelGroupProviderValue(value)
		patch.Provider, _ = json.Marshal(provider)
	case background && reset:
		clear := json.RawMessage("null")
		patch = ModelPatch{Provider: clear, Model: clear, Effort: clear, Orchestrator: clear}
	default:
		patch, err = ParseModelGroupValue(value, PurposeName(i18n.En, id))
	}
	if err != nil {
		return ModelGroupPreparation{}, "", err
	}
	prep, err := c.PrepareModelGroupPatch(ctx, id, patch, providerOnly, strict)
	if err != nil || !prep.Unchanged() {
		return prep, "", err
	}
	if !providerOnly {
		return prep, fmt.Sprintf("%s is unchanged; nothing to do.", ModelKey(id)), nil
	}
	text := fmt.Sprintf("%s already has provider %s; nothing to change.", ModelKey(id), provider)
	if warning := c.BindingAPIWarning(ctx, prep.purpose.Kind, prep.purpose.Effective); warning != "" {
		text += "\n\n" + warning
	}
	return prep, text, nil
}

func (p ModelGroupPreparation) Guarded() bool { return p.providerRequired || p.strictList }

// Restore binds the exact before and after images and the inverse of the approved patch.
func (prep ModelGroupPreparation) Restore() (json.RawMessage, json.RawMessage, json.RawMessage) {
	id := prep.purpose.ID
	before := prep.Purpose().Override
	var restoreArgs json.RawMessage
	var beforeAudit any
	if prep.providerRequired {
		restoreProvider := before.Provider
		if restoreProvider == "" {
			restoreProvider = prep.Before().Provider
		}
		if restoreProvider != "" {
			restoreArgs = settings.SettingJSON(map[string]any{"action": "set", "key": ModelKey(id), "value": restoreProvider})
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
		restoreArgs = settings.SettingJSON(map[string]any{"action": "set", "key": ModelKey(id), "value": restoreValue})
		beforeAudit = map[string]any{"revision": prep.Revision(), "override": before, "effective": prep.Before(), "inherited": prep.InheritedBefore()}
	}
	after := settings.SettingJSON(map[string]any{"revision": prep.Revision(), "override": prep.Binding(), "effective": prep.After()})
	return settings.SettingJSON(beforeAudit), after, restoreArgs
}
