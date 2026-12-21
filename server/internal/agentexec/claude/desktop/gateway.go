package desktop

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// profileIDRe accepts the applied profile ids the configLibrary writes.
var profileIDRe = lazyre.New(`^[A-Za-z0-9-]+$`)

// GatewayModelsTimeout bounds the gateway /v1/models fetch. The node kernel
// keeps its own variable for tests and delegates to this default.
const GatewayModelsTimeout = 5 * time.Second

// ConfiguredModel is one inferenceModels entry of an active gateway profile.
// Its fields are unexported so the package adds no exported-field record;
// the JSON wire shape is decoded through a private DTO.
type ConfiguredModel struct {
	id            string
	name          string
	labelOverride string
}

// ID is the model id (or its name when id is empty) used for matching.
func (m ConfiguredModel) ID() string { return cmp.Or(m.id, m.name) }

// LabelOverride is the profile's display-name override.
func (m ConfiguredModel) LabelOverride() string { return m.labelOverride }

type configuredModelWire struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	LabelOverride string `json:"labelOverride"`
}

// UnmarshalJSON decodes the configLibrary entry wire shape.
func (m *ConfiguredModel) UnmarshalJSON(b []byte) error {
	var w configuredModelWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	m.id, m.name, m.labelOverride = w.ID, w.Name, w.LabelOverride
	return nil
}

// AppConfig is the active configLibrary gateway profile.
type AppConfig struct {
	baseURL string
	apiKey  string
	models  []ConfiguredModel
}

// BaseURL is the trimmed inference gateway base URL.
func (c AppConfig) BaseURL() string { return c.baseURL }

// APIKey is the trimmed gateway credential; never logged.
func (c AppConfig) APIKey() string { return c.apiKey }

// Models are the profile's configured inference models.
func (c AppConfig) Models() []ConfiguredModel { return c.models }

// FindModel returns the configured entry whose id or name matches id.
func (c AppConfig) FindModel(id string) (ConfiguredModel, bool) {
	for _, m := range c.models {
		if cmp.Or(m.id, m.name) == id {
			return m, true
		}
	}
	return ConfiguredModel{}, false
}

type configMetaWire struct {
	AppliedID string `json:"appliedId"`
}

type appConfigWire struct {
	BaseURL string            `json:"inferenceGatewayBaseUrl"`
	APIKey  string            `json:"inferenceGatewayApiKey"`
	Models  []ConfiguredModel `json:"inferenceModels"`
}

// UnmarshalJSON decodes the profile wire shape and trims the credential fields.
func (c *AppConfig) UnmarshalJSON(b []byte) error {
	var w appConfigWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	c.baseURL = strings.TrimSpace(w.BaseURL)
	c.apiKey = strings.TrimSpace(w.APIKey)
	c.models = w.Models
	return nil
}

// ActiveAppConfig returns the active configLibrary gateway profile across the
// desktop app directories, preferring the most recently updated _meta.json
// when both Claude and Claude-3p exist. The fingerprint names the winning
// directory/profile and its mtimes for the node launcher-model cache.
func ActiveAppConfig(dirs []string) (cfg AppConfig, fingerprint string, ok bool) {
	var newest time.Time
	for _, dir := range dirs {
		lib := filepath.Join(dir, "configLibrary")
		metaPath := filepath.Join(lib, "_meta.json")
		metaInfo, err := os.Stat(metaPath)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(metaPath)
		if err != nil {
			continue
		}
		var meta configMetaWire
		if json.Unmarshal(b, &meta) != nil || !profileIDRe.MatchString(meta.AppliedID) {
			continue
		}
		cfgPath := filepath.Join(lib, meta.AppliedID+".json")
		cfgInfo, err := os.Stat(cfgPath)
		if err != nil {
			continue
		}
		cb, err := os.ReadFile(cfgPath)
		if err != nil {
			continue
		}
		var parsed AppConfig
		if json.Unmarshal(cb, &parsed) != nil {
			continue
		}
		if parsed.baseURL == "" || parsed.apiKey == "" {
			continue
		}
		modAt := metaInfo.ModTime()
		if cfgInfo.ModTime().After(modAt) {
			modAt = cfgInfo.ModTime()
		}
		if !ok || !modAt.Before(newest) {
			newest = modAt
			cfg = parsed
			fingerprint = fmt.Sprintf("%s:%s:%d:%d", dir, meta.AppliedID, metaInfo.ModTime().UnixNano(), cfgInfo.ModTime().UnixNano())
			ok = true
		}
	}
	return cfg, fingerprint, ok
}

// StaticProfileModels maps the profile's configured inferenceModels to the
// launcher model catalog when the gateway is unreachable.
func StaticProfileModels(cfg AppConfig) []proto.AgentModel {
	out := make([]proto.AgentModel, 0, len(cfg.models))
	seen := map[string]bool{}
	for _, m := range cfg.models {
		id := strings.TrimSpace(cmp.Or(m.id, m.name))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		label := cmp.Or(strings.TrimSpace(m.labelOverride), strings.TrimSpace(m.name), id)
		out = append(out, proto.AgentModel{
			ID:            id,
			Name:          label,
			Efforts:       slices.Clone(proto.EffortLevels),
			DefaultEffort: "high",
		})
	}
	if len(out) > 0 {
		out[0].Default = true
	}
	return out
}

// gatewayModelsBody is the decoded /v1/models payload.
type gatewayModelsBody struct {
	Data []struct {
		ID            string `json:"id"`
		DisplayName   string `json:"display_name"`
		Description   string `json:"description"`
		FamilyDefault bool   `json:"is_family_default"`
		FamilyTier    string `json:"anthropic_family_tier"`
		Reasoning     []struct {
			Effort string `json:"effort"`
		} `json:"supported_reasoning_levels"`
	} `json:"data"`
}

// MapGatewayModels maps a /v1/models response, its first JSON value read from r, against the active profile:
// it filters to configured ids when the profile lists models, applies labels
// and reasoning levels, and marks the opus family default (or the first row).
// It returns nil when the body is unreadable or yields no usable model.
func MapGatewayModels(r io.Reader, cfg AppConfig) []proto.AgentModel {
	var decoded gatewayModelsBody
	if err := json.NewDecoder(r).Decode(&decoded); err != nil {
		return nil
	}
	out := make([]proto.AgentModel, 0, len(decoded.Data))
	defaultIdx := -1
	for _, m := range decoded.Data {
		if m.ID == "" {
			continue
		}
		entry, configured := cfg.FindModel(m.ID)
		if len(cfg.models) > 0 && !configured {
			continue
		}
		var efforts []string
		for _, r := range m.Reasoning {
			if slices.Contains(proto.EffortLevels, r.Effort) && !slices.Contains(efforts, r.Effort) {
				efforts = append(efforts, r.Effort)
			}
		}
		defEffort := ""
		if len(efforts) > 0 {
			defEffort = efforts[0]
			if slices.Contains(efforts, "high") {
				defEffort = "high"
			}
		}
		label := cmp.Or(strings.TrimSpace(entry.LabelOverride()), strings.TrimSpace(m.DisplayName), m.ID)
		if defaultIdx < 0 && m.FamilyDefault && m.FamilyTier == "opus" {
			defaultIdx = len(out)
		}
		out = append(out, proto.AgentModel{
			ID:            m.ID,
			Name:          label,
			Description:   strings.TrimSpace(m.Description),
			Efforts:       efforts,
			DefaultEffort: defEffort,
		})
	}
	if len(out) == 0 {
		return nil
	}
	if defaultIdx < 0 {
		defaultIdx = 0
	}
	out[defaultIdx].Default = true
	return out
}
