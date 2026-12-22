package orchestrator

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestReadClaudeLocalPlanAndApply is the filesystem + stat-cache behavior test
// moved verbatim from internal/node/usagewindows_claude_test.go under
// W10-1b6 (#33387). The pure applyClaudeLocalPlan plan/name matrix lives in
// usagequota/claude_plan_apply_rules_test.go (TestApplyClaudeLocalPlanMatrix).
func TestReadClaudeLocalPlanAndApply(t *testing.T) {
	home := t.TempDir()
	custom := filepath.Join(home, "custom-claude")
	if err := os.MkdirAll(custom, 0o700); err != nil {
		t.Fatal(err)
	}
	// Missing file returns empty without error.
	if got := readClaudeLocalPlan(claudeGlobalConfigPath(home, "")); got.plan != "" {
		t.Fatalf("missing file returned %+v", got)
	}
	// Directory in place of .claude.json returns empty without error.
	dirAsFile := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.MkdirAll(dirAsFile, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(dirAsFile); got.plan != "" {
		t.Fatalf("directory path returned %+v", got)
	}

	defaultCfg := claudeGlobalConfigPath(home, "")
	if err := os.WriteFile(defaultCfg, []byte(`{"oauthAccount":{"planDisplayName":"Ultra","organizationType":"claude_max"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(defaultCfg); got.plan != "ultra" || !got.fromDisplayName {
		t.Fatalf("default config plan = %+v, want ultra (display)", got)
	}
	// Updating the file invalidates the stat cache.
	if err := os.WriteFile(defaultCfg, []byte(`{"oauthAccount":{"organizationRateLimitTier":"default_claude_max_20x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(defaultCfg, future, future)
	if got := readClaudeLocalPlan(defaultCfg); got.plan != "max 20x" || got.fromDisplayName {
		t.Fatalf("updated config plan = %+v, want max 20x", got)
	}

	// Custom CLAUDE_CONFIG_DIR reads <configDir>/.claude.json independently of ~/.claude.json.
	customCfg := claudeGlobalConfigPath(home, custom)
	if err := os.WriteFile(customCfg, []byte(`{"oauthAccount":{"organizationType":"claude_team"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(customCfg); got.plan != "team" {
		t.Fatalf("custom config plan = %+v, want team", got)
	}

	// The pure applyClaudeLocalPlan plan/name matrix (empty fill, displayName
	// override, same-family refinement, unrelated-tier preservation and the
	// generic same-family downgrade guard) moved to
	// agentexec/usagequota/claude_plan_apply_rules_test.go as
	// TestApplyClaudeLocalPlanMatrix (W10-1b4, #33387); the filesystem and
	// stat-cache behavior below stays with this host-side reader test.

	// Oversized file beyond claudeLocalPlanMaxBytes degrades cleanly to empty.
	prevMax := claudeLocalPlanMaxBytes
	claudeLocalPlanMaxBytes = 32
	t.Cleanup(func() { claudeLocalPlanMaxBytes = prevMax })
	oversized := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(oversized, []byte(`{"oauthAccount":{"planDisplayName":"Ultra","padding":"1234567890"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(oversized); got.plan != "" {
		t.Fatalf("oversized file returned %+v, want empty", got)
	}
	claudeLocalPlanMaxBytes = prevMax

	// Atomic rename replacement with identical size and timestamp still invalidates cache via os.SameFile.
	sameSizeDir := t.TempDir()
	sameSizePath := filepath.Join(sameSizeDir, ".claude.json")
	fixedTime := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	bodyA := `{"oauthAccount":{"planDisplayName":"Pro"}}`
	bodyB := `{"oauthAccount":{"planDisplayName":"Max"}}`
	if len(bodyA) != len(bodyB) {
		t.Fatalf("fixture bodies differ in size: %d vs %d", len(bodyA), len(bodyB))
	}
	if err := os.WriteFile(sameSizePath, []byte(bodyA), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(sameSizePath, fixedTime, fixedTime)
	if got := readClaudeLocalPlan(sameSizePath); got.plan != "pro" {
		t.Fatalf("initial same-size read = %+v, want pro", got)
	}
	tmpReplacement := filepath.Join(sameSizeDir, ".claude.json.tmp")
	if err := os.WriteFile(tmpReplacement, []byte(bodyB), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(tmpReplacement, fixedTime, fixedTime)
	if err := os.Rename(tmpReplacement, sameSizePath); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(sameSizePath); got.plan != "max" {
		t.Fatalf("post-rename same-size/same-mtime read = %+v, want max", got)
	}
}
