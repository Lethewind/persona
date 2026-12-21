package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ClaudeSetting is one Claude Code /config option the app may change. Only these keys are read or written;
// everything else in settings.json (of each config directory, claudedirs.go) is preserved as is. The shape is shared
// with the agy/omp/grok/codex catalogs, so the node keeps this exported record; the canonical catalog data and the
// validation/merge cores live in agentexec/claude/runflow_w9b.go.
type ClaudeSetting struct {
	Key          string   `json:"key"`
	Title        string   `json:"title"`
	Detail       string   `json:"detail"`
	Type         string   `json:"type"` // bool | enum | string
	Options      []string `json:"options,omitempty"`
	Default      any      `json:"default"`
	Value        any      `json:"value"`                   // nil when unset (Claude Code uses the default)
	IgnoredValue string   `json:"ignored_value,omitempty"` // stored but not applied by Claude Code
}

// claudeSettings is the node-shaped view of the sink catalog, kept as a package var because launcher model selection
// and the config RPCs iterate it.
var claudeSettings = func() []ClaudeSetting {
	specs := claude.SettingsCatalog()
	out := make([]ClaudeSetting, len(specs))
	for i, s := range specs {
		out[i] = ClaudeSetting{
			Key: s.Key(), Title: s.Title(), Detail: s.Detail(), Type: s.Type(),
			Options: s.Options(), Default: s.Default(),
		}
	}
	return out
}()

// claudeSettingsPath is settings.json of the config directory most running claudes use (claudedirs.go).
func (n *Node) claudeSettingsPath() string { return settingsFile(n.primaryClaudeDir()) }

// claudeSettingsPaths: settings.json of every config directory, each file once. A machine setting applies to all of
// them, whichever profile a claude runs with.
func (n *Node) claudeSettingsPaths() []string {
	var out []string
	for _, d := range n.claudeConfigDirs() {
		if p := settingsFile(d); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func settingsFile(dir string) string {
	p := claude.SettingsFilePath(dir)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real // the file may be a symlink into a dotfiles repo; edit the target
	}
	return p
}

func (n *Node) readClaudeSettings() (map[string]any, error) {
	return readSettingsFile(n.claudeSettingsPath())
}

func readSettingsFile(path string) (map[string]any, error) {
	raw := map[string]any{}
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &raw); err != nil {
			return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
		}
	}
	return raw, nil
}

// getClaudeSettings returns the editable options with their current values. The catalog projection, legacy-effort
// handling and localized copy live in agentexec/claude (settings_view_w10c1.go); this reads the one file and maps the
// typed views onto the shared ClaudeSetting record.
func (n *Node) getClaudeSettings(lang i18n.Lang) ([]ClaudeSetting, error) {
	path := n.claudeSettingsPath()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	views, err := claude.SettingViews(b, lang)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
	}
	out := make([]ClaudeSetting, len(views))
	for i, v := range views {
		out[i] = ClaudeSetting{
			Key: v.Key(), Title: v.Title(), Detail: v.Detail(), Type: v.Type(),
			Options: v.Options(), Default: v.Default(), Value: v.Value(), IgnoredValue: v.IgnoredValue(),
		}
	}
	return out, nil
}

// setClaudeSetting validates and writes one option (value nil removes it, i.e. back to the default).
func (n *Node) setClaudeSetting(key string, value any) error {
	if _, err := claude.ValidateSettingWrite(key, value); err != nil {
		return err
	}
	value = claude.SettingWriteValue(key, value)
	for _, path := range n.claudeSettingsPaths() {
		if err := writeSetting(path, key, value); err != nil {
			return err
		}
	}
	return nil
}

// settingValue is key's value in raw (nil unset); a dotted key is one inside an object. The node keeps this
// map[string]any read helper because several node callers read generic settings maps.
func settingValue(raw map[string]any, key string) any {
	if obj, leaf, nested := strings.Cut(key, "."); nested {
		m, _ := raw[obj].(map[string]any)
		return m[leaf]
	}
	return raw[key]
}

// agentConfigMu serializes every read-edit-write of an agent's own settings file: RPCs are handled concurrently and the
// app lets several saves be in flight, so two unserialized edits of one file would each drop the other's change.
var agentConfigMu sync.Mutex

// writeConfigFile replaces path with data through a temp file of its own (so two writers never share one), keeping the
// file's mode, or defMode for a new file. The atomic write rule lives in agentexec/claude (WriteSettingsFile).
func writeConfigFile(path string, data []byte, defMode os.FileMode) error {
	return claude.WriteSettingsFile(path, data, defMode)
}

// writeSetting locks the shared settings write, reads the current bytes and delegates the pure map/JSON merge to the
// sink, then atomically writes the result. The lock and filesystem IO stay in node because agy/omp/grok share this writer.
func writeSetting(path, key string, value any) error {
	agentConfigMu.Lock()
	defer agentConfigMu.Unlock()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	out, err := claude.EditSettingJSON(path, b, key, value)
	if err != nil {
		return err
	}
	return writeConfigFile(path, append(out, '\n'), 0o644)
}
