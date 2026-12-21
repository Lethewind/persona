package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// SettingView is one catalog setting with its current value and the localized presentation the app renders. Its fields
// stay unexported like SettingSpec's; the node maps the accessors onto its shared ClaudeSetting record.
type SettingView struct {
	spec         SettingSpec
	value        any
	ignoredValue string
	title        string
	detail       string
}

// Key is the settings.json key (dotted for a nested object leaf).
func (v SettingView) Key() string { return v.spec.key }

// Title is the localized row title.
func (v SettingView) Title() string { return v.title }

// Detail is the localized row detail.
func (v SettingView) Detail() string { return v.detail }

// Type is bool, enum or string.
func (v SettingView) Type() string { return v.spec.typ }

// Options are the enum choices.
func (v SettingView) Options() []string { return v.spec.options }

// Default is the default value (nil when the account/plan decides).
func (v SettingView) Default() any { return v.spec.def }

// Value is the current value (nil when unset or when a legacy ignored value is hidden).
func (v SettingView) Value() any { return v.value }

// IgnoredValue is the stored value Claude Code ignores (e.g. legacy effort "max"), "" otherwise.
func (v SettingView) IgnoredValue() string { return v.ignoredValue }

// SettingSpecByKey returns the catalog entry for key.
func SettingSpecByKey(key string) (SettingSpec, bool) {
	for _, s := range SettingsCatalog() {
		if s.key == key {
			return s, true
		}
	}
	return SettingSpec{}, false
}

// SettingWriteValue applies the write-time normalization shared by every settings path: effortLevel "auto" is stored
// as removal because Claude Code treats an explicit auto as the model default and omits the key.
func SettingWriteValue(key string, value any) any {
	if key == "effortLevel" && value == EffortAuto {
		return nil
	}
	return value
}

// RawSettingValue reads key's value from a settings document decoded as RawMessages: a dotted key names a leaf inside
// an object. A missing parent, a JSON null or a non-object parent yields nil, matching the node's generic-map read.
func RawSettingValue(raw map[string]json.RawMessage, key string) any {
	obj, leaf, nested := strings.Cut(key, ".")
	var msg json.RawMessage
	if nested {
		var parent map[string]json.RawMessage
		if err := json.Unmarshal(raw[obj], &parent); err != nil {
			return nil
		}
		msg = parent[leaf]
	} else {
		msg = raw[key]
	}
	if len(msg) == 0 {
		return nil
	}
	var value any
	if err := json.Unmarshal(msg, &value); err != nil {
		return nil
	}
	return value
}

// SettingViews projects a settings.json document onto the editable catalog with current values and localized title /
// detail. It never touches the filesystem; the node reads the file and supplies the language.
func SettingViews(b []byte, lang i18n.Lang) ([]SettingView, error) {
	raw := map[string]json.RawMessage{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &raw); err != nil {
			return nil, err
		}
	}
	catalog := SettingsCatalog()
	out := make([]SettingView, len(catalog))
	for i, spec := range catalog {
		view := SettingView{spec: spec, value: RawSettingValue(raw, spec.key), title: spec.title, detail: spec.detail}
		if spec.key == proto.ClaudeDefaultModeSetting {
			view.title = i18n.T(lang, "claude-settings.default_mode_title")
			view.detail = i18n.T(lang, "claude-settings.default_mode_detail")
		}
		if spec.key == "effortLevel" {
			view.title = i18n.T(lang, "claude-settings.effort_title")
			view.detail = i18n.T(lang, "claude-settings.effort_detail")
			if ignored, isMax := EffortMaxIgnored(view.value); isMax {
				// Reading must not rewrite the file or present an ignored default as applied.
				view.value = nil
				view.ignoredValue = ignored
				view.detail = i18n.T(lang, "claude-settings.effort_max_ignored")
			}
		}
		out[i] = view
	}
	return out, nil
}

// WriteSettingsFile replaces path with data through a temp file of its own (so two writers never share one), keeping
// the file's mode, or defMode for a new file. It is the typed sink of the node's shared settings writer; the node keeps
// the cross-agent mutex and the read-edit decision.
func WriteSettingsFile(path string, data []byte, defMode os.FileMode) error {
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

// ValidateSettingWrite is the catalog lookup plus value validation for one edit; the returned spec is the catalog row.
func ValidateSettingWrite(key string, value any) (SettingSpec, error) {
	spec, ok := SettingSpecByKey(key)
	if !ok {
		return SettingSpec{}, fmt.Errorf("setting %q is not editable from the app", key)
	}
	if err := ValidateSettingValue(key, spec.typ, spec.options, value); err != nil {
		return SettingSpec{}, err
	}
	return spec, nil
}
