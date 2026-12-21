package node

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
)

// claudePolicyPaths are native policy layers whose presence changes what a bounded local integration can establish.
var claudePolicyPaths = func(profile string) []string {
	return claude.PolicyPaths(profile, claudeManagedSettings, claudeManagedSettingsDirs, os.Getenv("ProgramFiles"))
}

// claudeManagedSettingsFiles are the managed-settings.json files an administrator's Claude Code policy may be in
// (Linux and WSL, macOS, Windows: claudePolicyPaths' file-based ones), each with its managed-settings.d beside it.
// A variable for the tests.
var claudeManagedSettingsFiles = func() []string {
	files := append([]string{"/etc/claude-code/managed-settings.json"}, claudeManagedSettings...)
	if programFiles := os.Getenv("ProgramFiles"); programFiles != "" {
		files = append(files, filepath.Join(programFiles, "ClaudeCode", "managed-settings.json"))
	}
	return files
}

// claudeManagedEnvLayers lists the managed settings documents highest-first (drop-ins then the file); the ordering
// and directory scan core is in the sink, the file list stays the test-overridable seam above.
var claudeManagedEnvLayers = func() []string {
	return claude.ManagedEnvLayers(claudeManagedSettingsFiles())
}
