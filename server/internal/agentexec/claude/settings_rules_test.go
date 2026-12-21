package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// readSettingsBytes reads settings.json bytes for the view rule.
func readSettingsBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b
}

// settingsView mirrors the node getClaudeSettings projection over one file.
func settingsView(t *testing.T, path string, lang i18n.Lang) []SettingView {
	t.Helper()
	views, err := SettingViews(readSettingsBytes(t, path), lang)
	if err != nil {
		t.Fatal(err)
	}
	return views
}

// setSettingView mirrors the node setClaudeSetting/writeSetting decision for one file: catalog validation, the
// effortLevel auto normalization, the pure JSON merge and the atomic mode-preserving write.
func setSettingView(t *testing.T, path, key string, value any) error {
	t.Helper()
	if _, err := ValidateSettingWrite(key, value); err != nil {
		return err
	}
	value = SettingWriteValue(key, value)
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	out, err := EditSettingJSON(path, b, key, value)
	if err != nil {
		return err
	}
	return WriteSettingsFile(path, append(out, '\n'), 0o644)
}

func findSettingView(t *testing.T, views []SettingView, key string) SettingView {
	t.Helper()
	for _, s := range views {
		if s.Key() == key {
			return s
		}
	}
	t.Fatal("setting " + key + " is missing")
	return SettingView{}
}

func TestClaudeSettingsKeepOtherKeys(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(path, []byte(`{"hooks":{"Stop":[]},"language":"中文"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := setSettingView(t, path, "awaySummaryEnabled", false); err != nil {
		t.Fatal(err)
	}
	if err := setSettingView(t, path, "effortLevel", "nope"); err == nil {
		t.Fatal("invalid enum accepted")
	}
	if err := setSettingView(t, path, "hooks", map[string]any{}); err == nil {
		t.Fatal("non-editable key accepted")
	}
	if err := setSettingView(t, path, "language", nil); err != nil {
		t.Fatal(err)
	}
	if err := setSettingView(t, path, "effortLevel", "xhigh"); err != nil {
		t.Fatal(err)
	}
	if err := setSettingView(t, path, "effortLevel", "auto"); err != nil { // auto is "not set": Claude Code ignores the value
		t.Fatal(err)
	}
	var raw map[string]any
	b, _ := os.ReadFile(path)
	_ = json.Unmarshal(b, &raw)
	if _, ok := raw["effortLevel"]; ok {
		t.Fatalf("auto written as %v", raw["effortLevel"])
	}
	if raw["awaySummaryEnabled"] != false || raw["hooks"] == nil || raw["language"] != nil {
		t.Fatalf("settings = %v", raw)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode changed to %o", st.Mode().Perm())
	}
	list := settingsView(t, path, i18n.En)
	if list[0].Key() != "awaySummaryEnabled" || list[0].Value() != false {
		t.Fatalf("list = %+v", list[0])
	}
}

func TestClaudeWorkflowsSetting(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	read := func() SettingView {
		t.Helper()
		return findSettingView(t, settingsView(t, path, i18n.En), "enableWorkflows")
	}
	setting := read()
	// Claude's schema leaves the default to the account's plan, not a fixed bool.
	if setting.Type() != "bool" || setting.Default() != nil || setting.Value() != nil {
		t.Fatalf("unset setting = %+v", setting)
	}
	if err := setSettingView(t, path, "enableWorkflows", "true"); err == nil {
		t.Fatal("non-boolean workflows value accepted")
	}
	for _, value := range []any{true, false, nil} {
		if err := setSettingView(t, path, "enableWorkflows", value); err != nil {
			t.Fatal(err)
		}
		if got := read().Value(); got != value {
			t.Fatalf("value = %v, want %v", got, value)
		}
	}
}

func TestClaudeSettingsEffortLevels(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	read := func(lang i18n.Lang) SettingView {
		t.Helper()
		return findSettingView(t, settingsView(t, path, lang), "effortLevel")
	}
	setting := read(i18n.En)
	if !slices.Equal(setting.Options(), []string{"auto", "low", "medium", "high", "xhigh"}) || setting.Default() != "auto" || setting.Value() != nil {
		t.Fatalf("unset effort = %+v", setting)
	}
	if !slices.Contains(proto.EffortLevels, "max") {
		t.Fatal("session effort must still support max")
	}
	for _, level := range []string{"low", "medium", "high", "xhigh"} {
		if err := setSettingView(t, path, "effortLevel", level); err != nil {
			t.Fatal(err)
		}
		if got := read(i18n.En); got.Value() != level || got.IgnoredValue() != "" {
			t.Fatalf("saved effort = %+v, want %s", got, level)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := setSettingView(t, path, "effortLevel", "max"); err == nil {
		t.Fatal("settings.json must reject max")
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Fatalf("rejected max changed settings: %s, %v", after, err)
	}

	legacy := []byte(`{"effortLevel":"max","hooks":{"Stop":[]}}`)
	if err := os.WriteFile(path, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja, ""} {
		got := read(lang)
		if got.Value() != nil || got.Default() != "auto" || got.IgnoredValue() != "max" {
			t.Fatalf("legacy max appears applied: %+v", got)
		}
		if got.Detail() != i18n.T(lang, "claude-settings.effort_max_ignored") || !strings.Contains(got.Detail(), "/effort max") {
			t.Fatalf("missing localized session guidance for %s: %q", lang, got.Detail())
		}
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(legacy) {
		t.Fatalf("reading legacy max changed settings: %s, %v", after, err)
	}
	for _, reset := range []any{"auto", nil} {
		if err := os.WriteFile(path, legacy, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := setSettingView(t, path, "effortLevel", reset); err != nil {
			t.Fatal(err)
		}
		raw := map[string]any{}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(b, &raw)
		if raw["effortLevel"] != nil || raw["hooks"] == nil {
			t.Fatalf("reset = %v, %v", raw, err)
		}
		if got := read(i18n.En); got.Value() != nil || got.IgnoredValue() != "" || got.Detail() != i18n.T(i18n.En, "claude-settings.effort_detail") {
			t.Fatalf("reset retains ignored warning: %+v", got)
		}
	}
}

// permissions.defaultMode is one key inside settings.json's permissions object: set and reset without touching the
// rest of it (#3026).
func TestClaudeSettingsDefaultMode(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(path, []byte(`{"permissions":{"allow":["Bash(ls)"]},"language":"中文"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func() SettingView {
		t.Helper()
		return findSettingView(t, settingsView(t, path, i18n.En), proto.ClaudeDefaultModeSetting)
	}
	got := read()
	if got.Value() != nil || got.Default() != "default" || !slices.Equal(got.Options(), proto.PermissionModes) || got.Title() != i18n.T(i18n.En, "claude-settings.default_mode_title") {
		t.Fatalf("unset default mode = %+v", got)
	}
	if err := setSettingView(t, path, proto.ClaudeDefaultModeSetting, "dontAsk"); err == nil {
		t.Fatal("a mode Persona does not know was accepted")
	}
	if err := setSettingView(t, path, proto.ClaudeDefaultModeSetting, "auto"); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Value() != "auto" {
		t.Fatalf("value = %v, want auto", got.Value())
	}
	raw := map[string]any{}
	b, _ := os.ReadFile(path)
	_ = json.Unmarshal(b, &raw)
	perms, _ := raw["permissions"].(map[string]any)
	if perms["defaultMode"] != "auto" || len(perms["allow"].([]any)) != 1 || raw["language"] != "中文" || raw[proto.ClaudeDefaultModeSetting] != nil {
		t.Fatalf("settings = %v", raw)
	}
	if err := setSettingView(t, path, proto.ClaudeDefaultModeSetting, nil); err != nil {
		t.Fatal(err)
	}
	raw = map[string]any{}
	b, _ = os.ReadFile(path)
	_ = json.Unmarshal(b, &raw)
	perms, _ = raw["permissions"].(map[string]any)
	if _, set := perms["defaultMode"]; set || perms["allow"] == nil {
		t.Fatalf("reset = %v", raw)
	}

	// A settings.json without the object gets one; one whose permissions is not an object is left alone.
	_ = os.WriteFile(path, []byte(`{}`), 0o600)
	if err := setSettingView(t, path, proto.ClaudeDefaultModeSetting, "acceptEdits"); err != nil || read().Value() != "acceptEdits" {
		t.Fatalf("set on an empty file: %v, %+v", err, read())
	}
	_ = os.WriteFile(path, []byte(`{"permissions":"odd"}`), 0o600)
	if err := setSettingView(t, path, proto.ClaudeDefaultModeSetting, "plan"); err == nil {
		t.Fatal("overwrote a permissions value that is not an object")
	}
	if b, _ := os.ReadFile(path); string(b) != `{"permissions":"odd"}` {
		t.Fatalf("file changed: %s", b)
	}
}
