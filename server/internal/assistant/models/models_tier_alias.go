package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// SettingsPrefixStore reads every raw setting under prefix. Model migrations require the complete set, including
// records whose purpose is not in the current extension catalog.
type SettingsPrefixStore interface {
	SettingsPrefix(ctx context.Context, prefix string) (map[string]json.RawMessage, error)
}

// apiTierAliases: the Claude Code tier aliases a model field can hold (the picker offers them for a launcher's CLI,
// whose node resolves them through ANTHROPIC_DEFAULT_*_MODEL, node/launcherenv.go resolveTier), and which of a
// launcher's tier fields each runs. As on a computer (node's providerEnv), haiku falls back to the small model and
// best runs what opus does (Claude Code 2.1.321); opusplan is opus's tier too.
var apiTierAliases = map[string]func(StoredLauncher) string{
	"opus":     func(l StoredLauncher) string { return l.OpusModel },
	"best":     func(l StoredLauncher) string { return l.OpusModel },
	"opusplan": func(l StoredLauncher) string { return l.OpusModel },
	"sonnet":   func(l StoredLauncher) string { return l.SonnetModel },
	"haiku":    func(l StoredLauncher) string { return cmp.Or(l.HaikuModel, l.SmallModel) },
	"fable":    func(l StoredLauncher) string { return l.FableModel },
}

// apiTierAliasKey is m's entry in apiTierAliases ("Sonnet", "opus[1m]" alike), and whether it has one.
func apiTierAliasKey(m string) (string, bool) {
	k := strings.ToLower(strings.TrimSpace(m))
	k = strings.TrimSuffix(k, "[1m]")
	_, ok := apiTierAliases[k]
	return k, ok
}

// resolveAPITierAlias is model as a direct API call to l's gateway sends it (#9165): a tier alias becomes the model
// l's tier field names, since no gateway serves a model called "sonnet"; any other model as it is. A tier alias l
// names no model for (or names another alias for) is an error, not a request the gateway refuses with a vague 4xx.
func resolveAPITierAlias(l StoredLauncher, model string) (string, error) {
	if resolved, alias, err := resolveFamilyAlias(l, model); alias {
		return resolved, err
	}
	k, ok := apiTierAliasKey(model)
	if !ok {
		return model, nil
	}
	if v := strings.TrimSpace(apiTierAliases[k](l)); v != "" {
		if resolved, alias, err := resolveFamilyAlias(l, v); alias {
			return resolved, err
		}
		if _, alias := apiTierAliasKey(v); !alias {
			return v, nil
		}
	}
	return "", i18n.Err("assistant-models.err_tier_alias_unresolved", i18n.Args{"model": model, "provider": l.Name})
}

func apiTierAliasTargets(l StoredLauncher) map[string]string {
	var targets map[string]string
	for alias := range apiTierAliases {
		if model, err := resolveAPITierAlias(l, alias); err == nil {
			if targets == nil {
				targets = map[string]string{}
			}
			targets[alias] = model
		}
	}
	return targets
}

var errModelRecordEnumeration = errors.New("the store cannot enumerate model configuration")

type migratedTierAliases struct {
	settings       map[string]any
	profileChanged bool
	active         string
}

type tierAliasMigration struct {
	eval         modelEvaluator
	stored       []StoredLauncher
	before, next StoredLauncher
	moved        map[string]string
}

func modelRecordKeyID(key string) (string, bool) {
	for _, prefix := range []string{ModelOverrideKeyPrefix, ModelKeyPrefix} {
		if id, ok := strings.CutPrefix(key, prefix); ok && id != "" {
			return id, true
		}
	}
	return "", false
}

// persistedModelPurpose uses the same inheritance definitions for dormant records. A disabled extension or a
// deleted task still has a record, even though it no longer appears in the live catalog.
func persistedModelPurpose(id string) (ModelPurpose, bool) {
	if p, ok := builtinModelPurpose(id); ok {
		return p, true
	}
	if taskID, ok := strings.CutPrefix(id, "task."); ok {
		return TaskModelPurpose(taskID, ""), true
	}
	if isExtensionPurpose(id) {
		return extensionModelPurpose(id), true
	}
	if strings.HasPrefix(id, "plugin.") {
		return ModelPurpose{ID: id, Kind: "plugin"}, true
	}
	return ModelPurpose{}, false
}

func (m *tierAliasMigration) binding(eval modelEvaluator, id string, binding assistantwire.ModelBinding, moved map[string]string) (assistantwire.ModelBinding, bool, error) {
	alias, ok := apiTierAliasKey(binding.Model)
	if !ok || moved[alias] == "" {
		return binding, false, nil
	}
	target := LauncherProvider(m.before.Name)
	if binding.Provider != target {
		if binding.Provider != "" {
			return binding, false, nil
		}
		provider, err := eval.inheritedProvider(id)
		if err != nil {
			return binding, false, err
		}
		if provider != target {
			return binding, false, nil
		}
	}
	binding.Model = moved[alias]
	return binding, true, nil
}

// profile migrates a saved profile or rollback delta against the full configuration it would restore.
func (m *tierAliasMigration) profile(image, target ModelProfileImage) (bool, error) {
	name := m.before.Name
	models, hasModels := target.Launchers[name]
	moved := m.moved
	if hasModels {
		moved = movedTierAliases(launcherWithModels(m.before, models), launcherWithModels(m.next, models), moved)
	}
	eval := m.eval.prospective(target.Purposes, profileLauncherSnapshot(m.stored, target.Launchers))
	changed := false
	for id, b := range image.Purposes {
		next, ok, err := m.binding(eval, id, b, moved)
		if err != nil {
			return false, err
		}
		if ok {
			image.Purposes[id] = next
			changed = true
		}
	}
	if models, ok := image.Launchers[name]; ok {
		if next, ok := m.launcherModels(models, moved); ok {
			image.Launchers[name] = next
			changed = true
		}
	}
	return changed, nil
}

func (m *tierAliasMigration) launcherModels(models LauncherModels, moved map[string]string) (LauncherModels, bool) {
	out := models
	changed := false
	for _, field := range LauncherModelFields(&out, nil) {
		if field.Name == "effort" || *field.Set == nil {
			continue
		}
		alias, ok := apiTierAliasKey(**field.Set)
		if !ok || moved[alias] == "" {
			continue
		}
		*field.Set = ProfileValue(moved[alias])
		changed = true
	}
	return out, changed
}

func sameTierAliasTargets(a, b StoredLauncher) bool {
	return a.OpusModel == b.OpusModel && a.SonnetModel == b.SonnetModel && a.HaikuModel == b.HaikuModel &&
		a.SmallModel == b.SmallModel && a.FableModel == b.FableModel
}

// movedTierAliases resolves aliases through the effective old and new launchers. An overlay that was already
// unresolvable keeps the provider-level fallback, preserving the legacy repair behavior for aliases in tier fields.
func movedTierAliases(old, next StoredLauncher, fallback map[string]string) map[string]string {
	moved := map[string]string{}
	maps.Copy(moved, fallback)
	for alias := range apiTierAliases {
		before, err := resolveAPITierAlias(old, alias)
		if err != nil {
			continue
		}
		after, afterErr := resolveAPITierAlias(next, alias)
		if afterErr != nil || after != before {
			moved[alias] = before
		} else {
			delete(moved, alias)
		}
	}
	return moved
}

// migrateTierAliases keeps every persisted binding callable when a Chat save removes the tier fields it uses. Raw
// records, saved profiles and the rollback image are read completely; any failure aborts before the caller's single
// transaction. The caller holds models.mu and supplies the candidate post-save managed-launcher snapshot.
func (c *Component) migrateTierAliases(ctx context.Context, stored []StoredLauncher, old StoredLauncher, next *StoredLauncher) (migratedTierAliases, error) {
	moved := movedTierAliases(old, *next, nil)
	if sameTierAliasTargets(old, *next) {
		// No raw binding or overlaid image can resolve differently when every alias target field stayed unchanged.
		return migratedTierAliases{}, nil
	}
	if alias, ok := apiTierAliasKey(next.Model); ok && moved[alias] != "" {
		next.Model = moved[alias]
	}

	store, ok := c.host.Store().(SettingsPrefixStore)
	if !ok {
		return migratedTierAliases{}, errModelRecordEnumeration
	}
	raw, err := store.SettingsPrefix(ctx, ModelKeyPrefix)
	if err != nil {
		return migratedTierAliases{}, err
	}
	type record struct {
		key, id string
		value   ModelRecord
	}
	records := make([]record, 0, len(raw))
	current := map[string]ModelRecord{}
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		var value ModelRecord
		if err := json.Unmarshal(raw[key], &value); err != nil {
			return migratedTierAliases{}, fmt.Errorf("read %s: %w", key, err)
		}
		id, ok := modelRecordKeyID(key)
		if !ok {
			continue
		}
		records = append(records, record{key: key, id: id, value: value})
		if key == ModelRecordKey(id) {
			current[id] = value
		}
	}

	profiles, _, err := c.ReadModelProfiles(ctx)
	if err != nil {
		return migratedTierAliases{}, err
	}
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return migratedTierAliases{}, err
	}

	eval := c.modelEvaluator(WithManagedSnapshot(ctx, stored))
	eval.persisted = &persistedModelInputs{records: current}
	migration := tierAliasMigration{eval: eval, stored: stored, before: old, next: *next, moved: moved}
	writes := map[string]any{}
	for _, record := range records {
		binding, changed, err := migration.binding(eval, record.id, record.value.Binding, moved)
		if err != nil {
			return migratedTierAliases{}, err
		}
		if changed {
			record.value.Binding = binding
			record.value.Revision++
			writes[record.key] = record.value
		}
	}

	profilesChanged := false
	for i := range profiles.Profiles {
		profile := &profiles.Profiles[i]
		image := ModelProfileImage{Purposes: profile.Purposes, Launchers: profile.Launchers}
		changed, err := migration.profile(image, image)
		if err != nil {
			return migratedTierAliases{}, err
		}
		profilesChanged = profilesChanged || changed
	}
	profileChanged := profilesChanged
	if profilesChanged {
		profiles.Revision++
		writes[ModelProfilesKey] = profiles
	}
	stateChanged := false
	if len(state.Rollbacks) > 0 {
		for i := range state.Rollbacks {
			changed, err := migration.profile(state.Rollbacks[i], composeRollbackImage(state.Rollbacks, i))
			if err != nil {
				return migratedTierAliases{}, err
			}
			stateChanged = stateChanged || changed
		}
		if stateChanged {
			top := cloneProfileImage(state.Rollbacks[len(state.Rollbacks)-1])
			state.Previous = &top
		}
	} else if previous := state.Previous; previous != nil {
		changed, err := migration.profile(*previous, *previous)
		if err != nil {
			return migratedTierAliases{}, err
		}
		stateChanged = changed
	}
	if stateChanged {
		writes[ModelProfileStateKey] = state
		profileChanged = true
	}
	return migratedTierAliases{settings: writes, profileChanged: profileChanged, active: state.Active}, nil
}
