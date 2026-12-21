package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
)

// PluginManifest is the .claude-plugin/plugin.json manifest Persona writes for
// its hook plugins. It stays unexported so the application package adds no
// exported-field record.
type pluginManifest struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

// pluginHooksFile is the hooks/hooks.json envelope.
type pluginHooksFile struct {
	Hooks any `json:"hooks"`
}

// PluginFiles builds the two files of a hook plugin named name with the given
// hooks payload: the manifest (its version is a short hash of the hooks) and
// hooks/hooks.json. The returned map is path -> contents. Marshal lets the node
// adapter keep its indented JSON formatting; json.Marshal is the default.
func PluginFiles(name, description string, hooks any, marshal func(any) ([]byte, error)) (map[string][]byte, error) {
	if marshal == nil {
		marshal = json.Marshal
	}
	b, err := json.Marshal(hooks)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	manifest := pluginManifest{Name: name, Version: "1.0.0-" + hex.EncodeToString(sum[:6]), Description: description}
	mb, err := marshal(manifest)
	if err != nil {
		return nil, err
	}
	hb, err := marshal(pluginHooksFile{Hooks: hooks})
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		filepath.Join(".claude-plugin", "plugin.json"): mb,
		filepath.Join("hooks", "hooks.json"):           hb,
	}, nil
}
