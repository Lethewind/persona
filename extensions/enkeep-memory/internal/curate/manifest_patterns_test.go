package curate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// loadExtensionManifest reads the shipped persona-extension.json from the module root
// (the test working directory is the package directory internal/curate).
func loadExtensionManifest(t *testing.T) map[string]any {
	t.Helper()
	path := filepath.Join("..", "..", "persona-extension.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return m
}

// collectPatterns walks a JSON schema tree and returns every "pattern" string.
func collectPatterns(v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		if p, ok := x["pattern"].(string); ok && p != "" {
			*out = append(*out, p)
		}
		for _, val := range x {
			collectPatterns(val, out)
		}
	case []any:
		for _, val := range x {
			collectPatterns(val, out)
		}
	}
}

// TestManifestPatternsCompile verifies that every regex in the shipped manifest
// configuration schema compiles with Go's RE2 engine. The hub's Python form
// checker silently skips patterns it cannot compile, so a typo like a misplaced group
// parenthesis in history_lane.windows.items.pattern would otherwise ship undetected.
func TestManifestPatternsCompile(t *testing.T) {
	m := loadExtensionManifest(t)
	var patterns []string
	collectPatterns(m["configuration"], &patterns)
	if len(patterns) == 0 {
		t.Fatal("no configuration patterns found in manifest")
	}
	for _, p := range patterns {
		if _, err := regexp.Compile(p); err != nil {
			t.Errorf("manifest pattern %q does not compile: %v", p, err)
		}
	}

	// The history_lane windows item pattern must be the corrected HH:MM-HH:MM shape.
	cfg := m["configuration"].(map[string]any)
	props := cfg["properties"].(map[string]any)
	hl := props["history_lane"].(map[string]any)
	hlProps := hl["properties"].(map[string]any)
	windows := hlProps["windows"].(map[string]any)
	items := windows["items"].(map[string]any)
	winPattern, _ := items["pattern"].(string)
	wantWinPattern := `^([01][0-9]|2[0-3]):[0-5][0-9]-([01][0-9]|2[0-3]):[0-5][0-9]$`
	if winPattern != wantWinPattern {
		t.Fatalf("windows pattern = %q, want %q", winPattern, wantWinPattern)
	}
	re := regexp.MustCompile(winPattern)
	for _, ok := range []string{"00:30-02:45", "13:00-17:00", "23:59-00:00", "00:00-23:59"} {
		if !re.MatchString(ok) {
			t.Errorf("windows pattern should accept %q", ok)
		}
	}
	for _, bad := range []string{
		"24:00-25:00", // hour out of range
		"03:30",       // missing the second window
		"ab:cd-ef:gh", // non-digits
		"00:30-02:4",  // minute too short
		"00:3-02:45",  // hour too short
		"00:300-02:45",
		"00:30-02:45-extra",
		"",
	} {
		if re.MatchString(bad) {
			t.Errorf("windows pattern should reject %q", bad)
		}
	}
	// The two shipped default windows must match the form pattern (the semantic
	// end>start check lives in ParseHistoryWindow and is tested separately).
	def, _ := windows["default"].([]any)
	if len(def) != 2 {
		t.Fatalf("windows default = %v, want 2 entries", def)
	}
	for _, d := range def {
		s, _ := d.(string)
		if !re.MatchString(s) {
			t.Errorf("default window %q does not match its own pattern", s)
		}
		if _, _, ok := ParseHistoryWindow(s); !ok {
			t.Errorf("default window %q fails ParseHistoryWindow", s)
		}
	}

	// The previously buggy pattern must remain uncompilable, so the regression
	// cannot silently return.
	buggy := `^([01][0-9]|2[0-3]):[0-5][0-9]-([01][0-9]|2[0-3]):[0-5][0-9)$`
	if _, err := regexp.Compile(buggy); err == nil {
		t.Errorf("the known-buggy windows pattern unexpectedly compiles: %q", buggy)
	}
}
