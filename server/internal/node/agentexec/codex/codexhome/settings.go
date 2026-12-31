package codexhome

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

// Setting is one Codex option the app may change. Its values stay private and
// are projected to the node's shared settings wire record by the caller.
type Setting struct {
	key          string
	title        string
	detail       string
	typ          string
	options      []string
	def          any
	value        any
	ignoredValue string
}

func (s Setting) Key() string          { return s.key }
func (s Setting) Title() string        { return s.title }
func (s Setting) Detail() string       { return s.detail }
func (s Setting) Type() string         { return s.typ }
func (s Setting) Options() []string    { return s.options }
func (s Setting) Default() any         { return s.def }
func (s Setting) Value() any           { return s.value }
func (s Setting) IgnoredValue() string { return s.ignoredValue }

var settingsCatalog = []Setting{
	{key: "model", title: "模型", detail: "没指定模型时 Codex 用哪个，比如 gpt-5.5", typ: "string", def: ""},
	{key: "model_reasoning_effort", title: "思考强度", detail: "越高越慢、越仔细", typ: "enum", options: proto.CodexEffortLevels, def: "medium"},
	{key: "service_tier", title: "Speed", detail: "Fast increases usage. Applies to new Codex sessions on supported models.", typ: "enum", options: []string{"default", "fast"}, def: "default"},
	{key: "model_reasoning_summary", title: "思考摘要", detail: "把模型的思考整理成摘要显示，也可以不显示", typ: "enum", options: []string{"auto", "concise", "detailed", "none"}, def: "auto"},
	{key: "model_verbosity", title: "回答详细程度", detail: "回答写多长", typ: "enum", options: []string{"low", "medium", "high"}, def: "medium"},
	{key: "approval_policy", title: "什么时候问你", detail: "执行命令前要不要先问你，也可以一律不问", typ: "enum", options: []string{"untrusted", "on-failure", "on-request", "never"}, def: "on-request"},
	{key: "sandbox_mode", title: "沙箱", detail: "命令能读写哪些地方，也可以完全不设限", typ: "enum", options: []string{"read-only", "workspace-write", "danger-full-access"}, def: "read-only"},
	{key: "hide_agent_reasoning", title: "隐藏思考过程", detail: "不显示模型的思考事件", typ: "bool", def: false},
	{key: "show_raw_agent_reasoning", title: "显示原始思考", detail: "模型给出原始思考内容时照原样显示", typ: "bool", def: false},
}

// ConfigPath is the Codex config.toml to edit: a symlink into a dotfiles
// repository resolves to its target.
func ConfigPath(home string) string {
	p := filepath.Join(home, "config.toml")
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

// ModelOptions lists valid model slugs cached for home, preserving order.
func modelOptions(home string) []string {
	models := codexmodel.ReadHomeModels(home)
	if len(models) == 0 {
		return nil
	}
	opts := make([]string, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		if m.ID != "" && proto.ValidModelID(m.ID) && !seen[m.ID] {
			seen[m.ID] = true
			opts = append(opts, m.ID)
		}
	}
	return opts
}

// ReadSettings returns the editable catalog with config.toml's current values.
// Only these top-level keys are read; invalid model slugs are reported as
// ignored without rewriting the file.
func ReadSettings(home string) ([]Setting, error) {
	b, err := os.ReadFile(ConfigPath(home))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}

	entries := codexmodel.TomlTopLevelEntries(string(b))
	out := make([]Setting, len(settingsCatalog))
	for i, s := range settingsCatalog {
		if s.key == "model" {
			if opts := modelOptions(home); len(opts) > 0 {
				s.typ = "enum"
				s.options = opts
				s.def = nil
			}
		}
		if v, ok := valueOf(entries, s.key); ok {
			// Both spellings occur in native configurations.
			if s.key == "service_tier" && v == "priority" {
				v = "fast"
			}
			if s.key == "model" {
				if raw, isStr := v.(string); isStr && raw != "" {
					if !proto.ValidModelID(raw) {
						// Reading must not rewrite config.toml or present an invalid model slug as applied.
						s.value = nil
						s.ignoredValue = raw
						s.detail, _ = codexmodel.InvalidDetail(home, raw)
						out[i] = s
						continue
					}
					if s.typ == "enum" && !slices.Contains(s.options, raw) {
						s.options = append([]string{raw}, s.options...)
					}
				}
			}
			s.value = v
		}
		out[i] = s
	}
	return out, nil
}

// configWriteMu serializes concurrent read-edit-write updates of config.toml.
var configWriteMu sync.Mutex

// SetSetting validates and writes one catalog value, preserving every other
// config.toml line byte for byte. nil restores the default by removing the key.
func SetSetting(home, key string, value any) error {
	var def *Setting
	for i := range settingsCatalog {
		if settingsCatalog[i].key == key {
			def = &settingsCatalog[i]
		}
	}
	if def == nil {
		return fmt.Errorf("setting %q is not editable from the app", key)
	}
	if key == "model" {
		if value != nil {
			s, ok := value.(string)
			if !ok {
				return fmt.Errorf("%s must be a string", def.key)
			}
			if s != "" && !proto.ValidModelID(s) {
				if sug := codexmodel.SuggestSlug(home, s); sug != "" {
					return fmt.Errorf("invalid model ID %q (use %q): must %s", s, sug, proto.ModelIDRule)
				}
				return fmt.Errorf("invalid model ID %q: must %s", s, proto.ModelIDRule)
			}
		}
	} else if err := validateValue(*def, value); err != nil {
		return err
	}
	path := ConfigPath(home)
	configWriteMu.Lock()
	defer configWriteMu.Unlock()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	text := codexmodel.TomlSet(string(b), key, value)
	return writeConfigFile(path, []byte(text), 0o600)
}

func validateValue(def Setting, value any) error {
	if value == nil {
		return nil
	}
	switch def.typ {
	case "bool":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s must be true or false", def.key)
		}
	case "enum":
		s, _ := value.(string)
		for _, o := range def.options {
			if o == s {
				return nil
			}
		}
		return fmt.Errorf("%s must be one of %v", def.key, def.options)
	case "string":
		if _, ok := value.(string); !ok {
			return fmt.Errorf("%s must be a string", def.key)
		}
	}
	return nil
}

func valueOf(entries []codexmodel.TomlEntry, key string) (any, bool) {
	for _, entry := range entries {
		if entry.Key() == key {
			return entry.Value(), true
		}
	}
	return nil, false
}

func topLevelValue(text, key string) (any, bool) {
	return valueOf(codexmodel.TomlTopLevelEntries(text), key)
}

// TopLevelString reads one scalar from config.toml's top level. It is used by
// the launcher's inherited-effort decision without exposing the TOML parser.
func TopLevelString(text, key string) (string, bool) {
	v, ok := topLevelValue(text, key)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func writeConfigFile(path string, data []byte, defMode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	mode := defMode
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.persona.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
	return err
}
