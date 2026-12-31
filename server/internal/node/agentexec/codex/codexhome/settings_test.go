package codexhome

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
)

const settingsSampleConfig = `# my codex
model = "gpt-old"   # the default one
model_reasoning_effort = 'high'
hide_agent_reasoning = false
notify = ["a", "b"]

[model_providers.example]
name = "example"
model = "not-top-level"

[projects."/home/me/code"]
trust_level = "trusted"
`

// Only top-level strings and bools are read; a key of the same name inside a table is not the setting.
// Setting replaces the line in place, adding goes before the first table, removing drops the line; everything else
// in the file stays byte for byte.
// Reading, writing a value, rejecting one not in the list, and the file's other lines kept.
func TestCodexSettingsOnTheNode(t *testing.T) {
	home := t.TempDir()
	p := filepath.Join(home, "config.toml")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	_ = os.WriteFile(p, []byte(settingsSampleConfig), 0o600)
	if err := SetSetting(home, "model_reasoning_effort", "turbo"); err == nil {
		t.Fatal("an option not in the list was written")
	}
	if err := SetSetting(home, "approval_policy", "never"); err != nil {
		t.Fatal(err)
	}
	list, err := ReadSettings(home)
	if err != nil {
		t.Fatal(err)
	}
	vals := map[string]any{}
	for _, s := range list {
		vals[s.Key()] = s.Value()
	}
	if vals["approval_policy"] != "never" || vals["model"] != "gpt-old" || vals["sandbox_mode"] != nil {
		t.Fatalf("%v", vals)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "[projects.\"/home/me/code\"]\ntrust_level = \"trusted\"") {
		t.Fatalf("the rest of the file changed:\n%s", b)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
}

// The app shows the node's details as written (iOS does not look them up): they say what an option does in plain
// words and never name a config.toml value (#3855).
func TestCodexDetailsNameNoOptionValue(t *testing.T) {
	for _, s := range settingsCatalog {
		for _, o := range s.options {
			if strings.Contains(s.detail, o) {
				t.Errorf("%s: detail %q names the option %q", s.key, s.detail, o)
			}
		}
	}
}

func TestCodexServiceTierSetting(t *testing.T) {
	home := t.TempDir()
	for _, tier := range []string{"fast", "default"} {
		if err := SetSetting(home, "service_tier", tier); err != nil {
			t.Fatal(err)
		}
		settings, err := ReadSettings(home)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, setting := range settings {
			if setting.Key() == "service_tier" {
				found = setting.Value() == tier
			}
		}
		if !found {
			t.Fatalf("speed %q missing from settings", tier)
		}
	}
	if err := SetSetting(home, "service_tier", "invented"); err == nil {
		t.Fatal("invalid speed accepted")
	}
	if err := SetSetting(home, "service_tier", nil); err != nil {
		t.Fatal(err)
	}
}

func TestCodexModelValidationAndDynamicOptions(t *testing.T) {
	home := t.TempDir()
	cache := `{"models":[
		{"slug":"gpt-6.2-sol","display_name":"GPT-6.2 Sol","visibility":"list"},
		{"slug":"gpt-5.4-mini","display_name":"GPT-5.4 Mini","visibility":"list"},
		{"slug":"hidden-model","display_name":"Hidden Model","visibility":"hide"}
	]}`
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(home, "config.toml")
	invalidCfg := "model = \"GPT-6.2 Sol\"\nmodel_reasoning_effort = \"high\"\n"
	if err := os.WriteFile(cfgPath, []byte(invalidCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	settings, err := ReadSettings(home)
	if err != nil {
		t.Fatal(err)
	}
	var modelSetting Setting
	for _, s := range settings {
		if s.Key() == "model" {
			modelSetting = s
			break
		}
	}
	if modelSetting.Type() != "enum" || !slices.Equal(modelSetting.Options(), []string{"gpt-6.2-sol", "gpt-5.4-mini"}) {
		t.Fatalf("unexpected model options: type=%q options=%v", modelSetting.Type(), modelSetting.Options())
	}
	if modelSetting.Default() != nil {
		t.Fatalf("expected nil Default on dynamic model enum, got %#v", modelSetting.Default())
	}
	if modelSetting.Value() != nil || modelSetting.IgnoredValue() != "GPT-6.2 Sol" {
		t.Fatalf("expected IgnoredValue without applied Value, got %+v", modelSetting)
	}
	if !strings.Contains(modelSetting.Detail(), "gpt-6.2-sol") {
		t.Fatalf("expected slug suggestion in detail, got %q", modelSetting.Detail())
	}
	if after, err := os.ReadFile(cfgPath); err != nil || string(after) != invalidCfg {
		t.Fatalf("reading invalid config mutated config.toml: %q, %v", after, err)
	}

	err = SetSetting(home, "model", "GPT-6.2 Sol")
	if err == nil || !strings.Contains(err.Error(), "gpt-6.2-sol") {
		t.Fatalf("expected invalid model error suggesting gpt-6.2-sol, got %v", err)
	}
	if after, err := os.ReadFile(cfgPath); err != nil || string(after) != invalidCfg {
		t.Fatalf("rejected write mutated config.toml: %q, %v", after, err)
	}

	// Custom valid gateway/unlisted slugs are still accepted and prepended to options.
	if err := SetSetting(home, "model", "acme/custom-codex"); err != nil {
		t.Fatalf("valid unlisted model rejected: %v", err)
	}
	settings, err = ReadSettings(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range settings {
		if s.Key() == "model" {
			if s.Value() != "acme/custom-codex" || s.IgnoredValue() != "" {
				t.Fatalf("unexpected custom value: %+v", s)
			}
			if !slices.Contains(s.Options(), "acme/custom-codex") {
				t.Fatalf("custom value missing from options: %v", s.Options())
			}
		}
	}

	// Clearing via "" removes invalid config.toml model as well.
	if err := os.WriteFile(cfgPath, []byte(invalidCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetSetting(home, "model", ""); err != nil {
		t.Fatalf("clear invalid model failed: %v", err)
	}
	if got := codexmodel.ReadConfigRawModel(home); got != "" {
		t.Fatalf("expected model cleared from config.toml, got %q", got)
	}
}
