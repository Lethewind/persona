//go:build !node_shard || node_agy

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAgyLegacyPermissionModeWritesNativeAuto(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", home)
	path := filepath.Join(home, "settings.json")
	initial := `{"agentMode":"bypassPermissions","toolPermission":"always-proceed","custom":{"keep":true}}`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home}
	if err := n.setAgySetting("agentMode", "bypassPermissions"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["agentMode"] != "auto" || got["toolPermission"] != "always-proceed" || got["custom"].(map[string]any)["keep"] != true {
		t.Fatalf("unexpected native settings: %s", data)
	}
	settings, err := n.getAgySettings()
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range settings {
		if setting.Key == "agentMode" && (slices.Contains(setting.Options, "bypassPermissions") || setting.Value != "auto") {
			t.Fatalf("unsupported native mode offered: %+v", setting)
		}
	}
}

func TestAgySettingsReadWrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	n := &Node{home: home}

	list, err := n.getAgySettings()
	if err != nil {
		t.Fatalf("getAgySettings empty: %v", err)
	}
	if len(list) == 0 {
		t.Fatal("expected agy settings list")
	}

	if err := n.setAgySetting("agentMode", "auto"); err != nil {
		t.Fatalf("setAgySetting agentMode: %v", err)
	}
	if err := n.setAgySetting("toolPermission", "always-proceed"); err != nil {
		t.Fatalf("setAgySetting toolPermission: %v", err)
	}
	if err := n.setAgySetting("showFeedbackSurvey", false); err != nil {
		t.Fatalf("setAgySetting showFeedbackSurvey: %v", err)
	}
	if err := n.setAgySetting("agentMode", "invalid-mode"); err == nil {
		t.Fatal("expected invalid enum error for agentMode")
	}

	list, err = n.getAgySettings()
	if err != nil {
		t.Fatalf("getAgySettings after set: %v", err)
	}
	got := map[string]any{}
	for _, s := range list {
		got[s.Key] = s.Value
	}
	if got["agentMode"] != "auto" || got["toolPermission"] != "always-proceed" || got["showFeedbackSurvey"] != false {
		t.Fatalf("unexpected agy settings values: %#v", got)
	}

	// Resetting a key to nil removes it while keeping others.
	if err := n.setAgySetting("agentMode", nil); err != nil {
		t.Fatalf("setAgySetting reset: %v", err)
	}
	list, err = n.getAgySettings()
	if err != nil {
		t.Fatalf("getAgySettings after reset: %v", err)
	}
	for _, s := range list {
		if s.Key == "agentMode" && s.Value != nil {
			t.Fatalf("expected agentMode nil after reset, got %#v", s.Value)
		}
	}
}

func TestOmpSettingsReadWritePreservesUnrelatedYAML(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfgDir := filepath.Join(home, ".omp", "agent")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	initial := `modelRoles:
  default: google-antigravity/gemini-4-argon:high
  fast: gemini-3.8-flash
symbolPreset: unicode
theme:
  dark: titanium
defaultThinkingLevel: auto
computer:
  enabled: true
`
	cfgPath := filepath.Join(cfgDir, "config.yml")
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home}
	list, err := n.getOmpSettings()
	if err != nil {
		t.Fatalf("getOmpSettings: %v", err)
	}
	got := map[string]any{}
	for _, s := range list {
		got[s.Key] = s.Value
	}
	if got["modelRoles.default"] != "google-antigravity/gemini-4-argon:high" {
		t.Fatalf("expected modelRoles.default, got %#v", got["modelRoles.default"])
	}
	if got["defaultThinkingLevel"] != "auto" {
		t.Fatalf("expected defaultThinkingLevel=auto, got %#v", got["defaultThinkingLevel"])
	}
	if got["computer.enabled"] != true {
		t.Fatalf("expected computer.enabled=true, got %#v", got["computer.enabled"])
	}

	if err := n.setOmpSetting("defaultThinkingLevel", "high"); err != nil {
		t.Fatalf("setOmpSetting defaultThinkingLevel: %v", err)
	}
	if err := n.setOmpSetting("modelRoles.default", "claude-opus-5-5"); err != nil {
		t.Fatalf("setOmpSetting modelRoles.default: %v", err)
	}
	if err := n.setOmpSetting("computer.enabled", false); err != nil {
		t.Fatalf("setOmpSetting computer.enabled: %v", err)
	}
	if err := n.setOmpSetting("autolearn.enabled", true); err != nil {
		t.Fatalf("setOmpSetting autolearn.enabled: %v", err)
	}

	list, err = n.getOmpSettings()
	if err != nil {
		t.Fatalf("getOmpSettings after update: %v", err)
	}
	got = map[string]any{}
	for _, s := range list {
		got[s.Key] = s.Value
	}
	if got["defaultThinkingLevel"] != "high" || got["modelRoles.default"] != "claude-opus-5-5" || got["computer.enabled"] != false || got["autolearn.enabled"] != true {
		t.Fatalf("unexpected updated omp settings: %#v", got)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, keep := range []string{"fast: gemini-3.8-flash", "symbolPreset: unicode", "dark: titanium"} {
		if !containsLine(text, keep) {
			t.Fatalf("expected %q preserved in config.yml:\n%s", keep, text)
		}
	}
}

func containsLine(s, sub string) bool {
	return len(s) >= len(sub) && (filepath.Base(s) != "" && stringContains(s, sub))
}

func stringContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestAgyModelSettingsUseNativeCatalog(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := paseoEngineHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["launchers"] = []map[string]any{{"name": "agy", "agent": "agy", "models": []map[string]any{{"id": "future-model", "name": "Future Model"}}}}
	_ = dialRuntime(t, n, hello)
	if err := n.setAgySetting("model", "existing-model"); err != nil {
		t.Fatal(err)
	}
	settings, err := n.getAgySettings()
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range settings {
		if setting.Key == "model" && (setting.Type != "enum" || len(setting.Options) != 2 || setting.Options[0] != "Future Model" || setting.Options[1] != "existing-model" || setting.Default != "") {
			t.Fatalf("native model options: %+v", setting)
		}
	}
}

func TestOmpYAMLCommentedHeaderAndWideIndent(t *testing.T) {
	in := "computer: # desktop control\n  enabled: true # on\ntheme:\n    dark: titanium\n    light: paper\n"
	v := yamlSimpleParse(in)
	if v["computer.enabled"] != true || v["theme.dark"] != "titanium" || v["theme.light"] != "paper" {
		t.Fatalf("%#v", v)
	}
	got := yamlSimpleSet(in, "computer.enabled", false)
	if want := "computer: # desktop control\n  enabled: false\ntheme:\n    dark: titanium\n    light: paper\n"; got != want {
		t.Fatalf("a commented header is the section, not a reason to add a second one:\ngot\n%s\nwant\n%s", got, want)
	}
	got = yamlSimpleSet(in, "theme.dark", "carbon")
	if want := "computer: # desktop control\n  enabled: true # on\ntheme:\n    dark: carbon\n    light: paper\n"; got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	got = yamlSimpleSet(in, "theme.contrast", "high")
	if want := "computer: # desktop control\n  enabled: true # on\ntheme:\n    dark: titanium\n    light: paper\n    contrast: high\n"; got != want {
		t.Fatalf("a new key follows the section's indent:\ngot\n%s\nwant\n%s", got, want)
	}
	if n := strings.Count(yamlSimpleSet(in, "computer.enabled", true), "computer:"); n != 1 {
		t.Fatalf("duplicate computer: section (%d)", n)
	}
}

func TestOmpYAMLQuotedCommentsEscapesAndRoundTrip(t *testing.T) {
	in := strings.Join([]string{
		"modelRoles:",
		`  default: "google/gemini #1" # trailing note`,
		`  single: 'it''s #2' # single quoted`,
		`  escaped: "a\"b\\c\/d\te"`,
		"",
	}, "\n")
	parsed := yamlSimpleParse(in)
	if parsed["modelRoles.default"] != "google/gemini #1" {
		t.Fatalf("quoted hash truncated: got %#v", parsed["modelRoles.default"])
	}
	if parsed["modelRoles.single"] != "it's #2" {
		t.Fatalf("single-quoted escape/hash failed: got %#v", parsed["modelRoles.single"])
	}
	if parsed["modelRoles.escaped"] != "a\"b\\c/d\te" {
		t.Fatalf("double-quoted escapes failed: got %#v", parsed["modelRoles.escaped"])
	}

	// Round-trip values that require quoting/escaping across multiple saves.
	for _, want := range []string{
		"provider/model #1",
		`model "quoted" \ path`,
		"true",
		"false",
		"null",
		"~",
	} {
		text := yamlSimpleSet("", "modelRoles.default", want)
		got := yamlSimpleParse(text)["modelRoles.default"]
		if got != want {
			t.Fatalf("round-trip %q failed: serialized=%q parsed=%#v", want, text, got)
		}
		// A second save of the parsed value must stay identical (no double-escaping).
		text2 := yamlSimpleSet(text, "modelRoles.default", got)
		if text2 != text {
			t.Fatalf("second round-trip drifted for %q:\nfirst:\n%s\nsecond:\n%s", want, text, text2)
		}
	}
}

func TestOmpYAMLEmptyFlowMappingAndCRLF(t *testing.T) {
	in := "computer: {} # empty\r\ndefaultThinkingLevel: auto\r\n"
	got := yamlSimpleSet(in, "computer.enabled", true)
	if strings.Count(got, "computer:") != 1 {
		t.Fatalf("expected single computer section, got:\n%q", got)
	}
	if !strings.Contains(got, "\r\n") || strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\r") || strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
		t.Fatalf("expected consistent CRLF line endings, got:\n%q", got)
	}
	if v := yamlSimpleParse(got); v["computer.enabled"] != true || v["defaultThinkingLevel"] != "auto" {
		t.Fatalf("unexpected parse after expanding flow mapping: %#v", v)
	}
	// Removing from an empty flow mapping should not add a duplicate section.
	removed := yamlSimpleSet("computer: {}\n", "computer.enabled", nil)
	if strings.Count(removed, "computer:") != 1 {
		t.Fatalf("expected single computer line after remove, got:\n%q", removed)
	}

	// Tab-indented child lines must not be overwritten as top-level keys.
	tabbed := "outer:\n\tdefaultThinkingLevel: low\n"
	updated := yamlSimpleSet(tabbed, "defaultThinkingLevel", "high")
	if !strings.Contains(updated, "\tdefaultThinkingLevel: low\n") || !strings.Contains(updated, "\ndefaultThinkingLevel: high\n") {
		t.Fatalf("tab-indented line treated as top-level key:\n%q", updated)
	}
}
