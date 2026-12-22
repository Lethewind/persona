package codexmodel

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// CachedModel is one model row decoded from the Desktop models cache or a
// model/list catalog. Both the snake_case and camelCase effort/name aliases are
// retained because historical caches and wire responses use either spelling.
type CachedModel = cachedModel

type cachedModel struct {
	Slug              string              `json:"slug"`
	Model             string              `json:"model"`
	ID                string              `json:"id"`
	DisplayName       string              `json:"display_name"`
	DisplayNameCamel  string              `json:"displayName"`
	Description       string              `json:"description"`
	Visibility        string              `json:"visibility"`
	Hidden            bool                `json:"hidden"`
	DefaultLevel      string              `json:"default_reasoning_level"`
	DefaultLevelCamel string              `json:"defaultReasoningEffort"`
	ServiceTiers      []proto.ServiceTier `json:"service_tiers"`
	ServiceTiersCamel []proto.ServiceTier `json:"serviceTiers"`
	Levels            []struct {
		Effort string `json:"effort"`
	} `json:"supported_reasoning_levels"`
	LevelsCamel []struct {
		Effort string `json:"reasoningEffort"`
	} `json:"supportedReasoningEfforts"`
}

// ModelID returns the canonical model identifier (slug, then model, then id).
func (m cachedModel) ModelID() string {
	return strings.TrimSpace(cmp.Or(m.Slug, m.Model, m.ID))
}

// Visible reports whether the model is not hidden and has a listable visibility.
func (m cachedModel) Visible() bool {
	if m.Hidden {
		return false
	}
	return m.Visibility == "" || m.Visibility == "list"
}

// Efforts returns the deduplicated effort levels, default effort and service
// tiers from either wire spelling.
func (m cachedModel) Efforts() (levels []string, def string, tiers []proto.ServiceTier) {
	levels = []string{}
	for _, x := range m.Levels {
		if e := strings.TrimSpace(x.Effort); e != "" && !slices.Contains(levels, e) {
			levels = append(levels, e)
		}
	}
	for _, x := range m.LevelsCamel {
		if e := strings.TrimSpace(x.Effort); e != "" && !slices.Contains(levels, e) {
			levels = append(levels, e)
		}
	}
	def = strings.TrimSpace(cmp.Or(m.DefaultLevel, m.DefaultLevelCamel))
	if len(levels) == 0 && def == "none" {
		def = ""
	}
	tiers = m.ServiceTiers
	if len(tiers) == 0 {
		tiers = m.ServiceTiersCamel
	}
	return levels, def, tiers
}

// ReadCacheEntries reads the model cache from the configured catalog path (when
// config.toml names one) or <home>/models_cache.json.
func ReadCacheEntries(home string) ([]CachedModel, bool) {
	if home == "" {
		return nil, false
	}
	candidates := make([]string, 0, 2)
	if _, _, catalog := ReadConfigTopLevel(home); catalog != "" {
		if !filepath.IsAbs(catalog) {
			catalog = filepath.Join(home, catalog)
		}
		candidates = append(candidates, catalog)
	}
	candidates = append(candidates, filepath.Join(home, "models_cache.json"))
	for _, path := range candidates {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var doc struct {
			Models []CachedModel `json:"models"`
		}
		if json.Unmarshal(b, &doc) != nil {
			continue
		}
		return doc.Models, true
	}
	return nil, false
}

// ReadConfigDefault reads top-level model and model_reasoning_effort.
func ReadConfigDefault(home string) (model, effort string) {
	model, effort, _ = ReadConfigTopLevel(home)
	return model, effort
}

// ReadConfigTopLevel reads top-level model, model_reasoning_effort and
// model_catalog_json.
func ReadConfigTopLevel(home string) (model, effort, catalog string) {
	model, _, effort, catalog = ReadConfigTopLevelAll(home)
	return model, effort, catalog
}

// ReadConfigRawModel reads the raw top-level model even when it fails ValidModelID.
func ReadConfigRawModel(home string) string {
	_, rawModel, _, _ := ReadConfigTopLevelAll(home)
	return rawModel
}

// ReadConfigTopLevelAll parses only the top-level keys of <home>/config.toml
// (before the first table header), returning the valid model id, the raw model
// string, effort and catalog path.
func ReadConfigTopLevelAll(home string) (model, rawModel, effort, catalog string) {
	if home == "" {
		return "", "", "", ""
	}
	b, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		return "", "", "", ""
	}
	for _, entry := range TomlTopLevelEntries(strings.TrimPrefix(string(b), "\ufeff")) {
		v, ok := entry.Value().(string)
		if !ok {
			continue
		}
		switch entry.Key() {
		case "model":
			rawModel = v
			if proto.ValidModelID(v) {
				model = v
			} else {
				model = ""
			}
		case "model_reasoning_effort":
			effort = v
		case "model_catalog_json":
			catalog = v
		}
	}
	return model, rawModel, effort, catalog
}

// HyphenateSlugKey normalizes a query into a hyphenated slug lookup key.
func HyphenateSlugKey(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), "-")
}

// MatchSlug returns the canonical model id matching query exactly or by
// hyphenated display name.
func MatchSlug(entries []CachedModel, query string, visibleOnly bool) string {
	for _, m := range entries {
		if visibleOnly && !m.Visible() {
			continue
		}
		id := m.ModelID()
		if id == "" || !proto.ValidModelID(id) {
			continue
		}
		if strings.EqualFold(query, id) ||
			strings.EqualFold(query, strings.TrimSpace(m.DisplayName)) ||
			strings.EqualFold(query, strings.TrimSpace(m.DisplayNameCamel)) {
			return id
		}
	}
	key := HyphenateSlugKey(query)
	if key == "" {
		return ""
	}
	for _, m := range entries {
		if visibleOnly && !m.Visible() {
			continue
		}
		id := m.ModelID()
		if id == "" || !proto.ValidModelID(id) {
			continue
		}
		if key == strings.ToLower(id) ||
			key == HyphenateSlugKey(m.DisplayName) ||
			key == HyphenateSlugKey(m.DisplayNameCamel) {
			return id
		}
	}
	return ""
}

// SuggestSlug suggests a valid model ID when raw is a display name or has spaces.
func SuggestSlug(home, raw string) string {
	if raw == "" || proto.ValidModelID(raw) {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if home != "" {
		if entries, ok := ReadCacheEntries(home); ok {
			if hit := MatchSlug(entries, trimmed, true); hit != "" {
				return hit
			}
			if hit := MatchSlug(entries, trimmed, false); hit != "" {
				return hit
			}
		}
	}
	if proto.ValidModelID(trimmed) {
		return trimmed
	}
	cand := HyphenateSlugKey(trimmed)
	if cand != "" && cand != trimmed && proto.ValidModelID(cand) {
		return cand
	}
	return ""
}

// InvalidDetail builds the user-facing diagnostic for an invalid config model.
func InvalidDetail(home, raw string) (detail, sug string) {
	sug = SuggestSlug(home, raw)
	if sug != "" {
		return fmt.Sprintf("Saved model %q in config.toml is invalid and cannot be sent by Codex. Use %q instead, or clear it.", raw, sug), sug
	}
	return fmt.Sprintf("Saved model %q in config.toml is invalid and cannot be sent by Codex. Choose a valid model ID or clear it.", raw), ""
}

// ApplyConfigDefaults overlays top-level model and model_reasoning_effort from
// config.toml onto models without mutating the input slice.
func ApplyConfigDefaults(home string, models []proto.AgentModel) []proto.AgentModel {
	if home == "" || len(models) == 0 {
		return models
	}
	cfgModel, cfgEffort := ReadConfigDefault(home)
	if cfgModel == "" && cfgEffort == "" {
		return models
	}
	out := slices.Clone(models)
	defIdx := -1
	if cfgModel != "" {
		for i := range out {
			if out[i].ID == cfgModel {
				defIdx = i
				break
			}
		}
		if defIdx >= 0 {
			for i := range out {
				out[i].Default = i == defIdx
			}
		}
	}
	if defIdx < 0 {
		for i := range out {
			if out[i].Default {
				defIdx = i
				break
			}
		}
	}
	if defIdx >= 0 && cfgEffort != "" {
		if len(out[defIdx].Efforts) == 0 || slices.Contains(out[defIdx].Efforts, cfgEffort) {
			out[defIdx].DefaultEffort = cfgEffort
		}
	}
	return out
}

// ReadHomeModels reads visible models from the cache and config.toml as a local
// fallback when model/list is unavailable. Full provider-prefixed slugs are kept.
func ReadHomeModels(home string) []proto.AgentModel {
	entries, hasCache := ReadCacheEntries(home)
	cfgModel, cfgEffort := ReadConfigDefault(home)
	if !hasCache && cfgModel == "" {
		return []proto.AgentModel{}
	}
	out := make([]proto.AgentModel, 0, len(entries))
	seen := map[string]bool{}
	hasDefault := false
	for _, m := range entries {
		id := m.ModelID()
		if !m.Visible() || id == "" || !proto.ValidModelID(id) || seen[id] {
			continue
		}
		seen[id] = true
		levels, def, tiers := m.Efforts()
		isDef := cfgModel != "" && id == cfgModel
		if isDef {
			hasDefault = true
		}
		name := strings.TrimSpace(cmp.Or(m.DisplayName, m.DisplayNameCamel, id))
		out = append(out, proto.AgentModel{
			ID:            id,
			Name:          name,
			Description:   strings.TrimSpace(m.Description),
			Default:       isDef,
			Efforts:       levels,
			DefaultEffort: def,
			ServiceTiers:  tiers,
		})
	}
	if cfgModel != "" && !seen[cfgModel] {
		def := cfgEffort
		if def == "" {
			def = "medium"
		}
		out = slices.Insert(out, 0, proto.AgentModel{
			ID:            cfgModel,
			Name:          cfgModel,
			Default:       true,
			Efforts:       slices.Clone(proto.CodexEffortLevels),
			DefaultEffort: def,
		})
		hasDefault = true
	}
	if !hasDefault && len(out) > 0 {
		out[0].Default = true
	}
	return ApplyConfigDefaults(home, out)
}

// Efforts is the typed effort metadata for one model key.
type Efforts = efforts

type efforts struct {
	Levels []string
	Def    string
	Tiers  []proto.ServiceTier
}

// ReadHomeModelEfforts reads effort metadata (including hidden models) keyed by
// each of slug/model/id from models_cache.json.
func ReadHomeModelEfforts(home string) (map[string]Efforts, bool) {
	entries, ok := ReadCacheEntries(home)
	if !ok || len(entries) == 0 {
		return nil, false
	}
	models := make(map[string]Efforts, len(entries))
	for _, m := range entries {
		levels, def, tiers := m.Efforts()
		for _, k := range []string{strings.TrimSpace(m.Slug), strings.TrimSpace(m.Model), strings.TrimSpace(m.ID)} {
			if k != "" {
				models[k] = Efforts{Levels: levels, Def: def, Tiers: tiers}
			}
		}
	}
	return models, len(models) > 0
}

// LocalDefault projects the local config/cache into the CLI default descriptor.
func LocalDefault(home string, models []proto.AgentModel) *proto.LocalCLIDefault {
	if home == "" {
		return nil
	}
	cfgModel, rawModel, cfgEffort, _ := ReadConfigTopLevelAll(home)
	rows := models
	if len(rows) == 0 {
		rows = ReadHomeModels(home)
	} else {
		rows = ApplyConfigDefaults(home, rows)
	}
	var defRow *proto.AgentModel
	if cfgModel != "" {
		for i := range rows {
			if rows[i].ID == cfgModel {
				defRow = &rows[i]
				break
			}
		}
	}
	if defRow == nil {
		for i := range rows {
			if rows[i].Default {
				defRow = &rows[i]
				break
			}
		}
	}
	modelID := cfgModel
	if modelID == "" && defRow != nil {
		modelID = defRow.ID
	}
	modelName := ""
	if defRow != nil && defRow.Name != "" && defRow.Name != modelID {
		modelName = defRow.Name
	}
	effort := cfgEffort
	if defRow != nil {
		if defRow.DefaultEffort != "" {
			effort = defRow.DefaultEffort
		} else if effort != "" && len(defRow.Efforts) > 0 && !slices.Contains(defRow.Efforts, effort) {
			effort = ""
		}
	}
	out := &proto.LocalCLIDefault{
		Model:          modelID,
		ModelName:      modelName,
		Effort:         effort,
		OriginFile:     "~/.codex/config.toml",
		SettingsTarget: "codex",
	}
	if rawModel != "" && cfgModel == "" {
		out.IgnoredModel = rawModel
		out.Warning, out.SuggestedModel = InvalidDetail(home, rawModel)
	}
	return out
}
