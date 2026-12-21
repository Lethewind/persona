package assistant

import (
	"path/filepath"
)

// ClaudeMdExcludeFiles returns the CLAUDE.md/AGENTS.md/rules paths that must
// be excluded from a guest's settings so none of the owner's instructions reach
// the model: every ancestor of cwd (and its real path), the home tree (and its
// real path), and the explicit Claude config dirs. The node shell passes
// CLAUDE_CONFIG_DIR as extraConfigDirs; it is ordered before the profile
// configDir, matching the original []string{CLAUDE_CONFIG_DIR, configDir}.
// The node shell applies the list to the settings map; this rule owns the path
// set and order.
func ClaudeMdExcludeFiles(cwd, home, configDir string, realPath func(string) string, extraConfigDirs ...string) []string {
	var excludes []string
	add := func(f string) {
		if f != "" && !containsString(excludes, f) {
			excludes = append(excludes, f)
		}
	}
	addDirFiles := func(dir string) {
		for _, name := range []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", filepath.Join(".claude", "CLAUDE.md"),
			filepath.Join(".claude", "AGENTS.md"), filepath.Join(".claude", "rules", "**")} {
			add(filepath.Join(dir, name))
		}
	}
	addAncestors := func(start string) {
		if start == "" {
			return
		}
		for dir := filepath.Dir(filepath.Clean(start)); ; dir = filepath.Dir(dir) {
			addDirFiles(dir)
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	addAncestors(cwd)
	if realPath != nil {
		if realCwd := realPath(filepath.Clean(cwd)); realCwd != "" && realCwd != filepath.Clean(cwd) {
			addAncestors(realCwd)
		}
	}
	if home != "" {
		cleanHome := filepath.Clean(home)
		addDirFiles(cleanHome)
		if realPath != nil {
			if realHome := realPath(cleanHome); realHome != "" && realHome != cleanHome {
				addDirFiles(realHome)
			}
		}
	}
	// CLAUDE_CONFIG_DIR entries (extraConfigDirs) come first, then the profile
	// configDir, as the node shell's original traversal ordered them.
	cfgDirs := make([]string, 0, len(extraConfigDirs)+1)
	cfgDirs = append(cfgDirs, extraConfigDirs...)
	cfgDirs = append(cfgDirs, configDir)
	for _, cfg := range cfgDirs {
		if cfg != "" {
			add(filepath.Join(cfg, "CLAUDE.md"))
			add(filepath.Join(cfg, "AGENTS.md"))
			add(filepath.Join(cfg, "rules", "**"))
		}
	}
	return excludes
}

// GuestSettingsKeys are the settings keys a guest's own settings keep from the
// launcher/profile: environment, login and model only.
var GuestSettingsKeys = []string{"env", "model", "apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "forceLoginMethod", "forceLoginOrgUUID", "enableArtifact"}

// MergeGuestEnv merges a source settings env into the destination env map by
// name (Claude Code ranks a settings file's env under another's). It returns the
// merged map. The node shell owns JSON decoding; this rule owns the merge.
func MergeGuestEnv(dst, src map[string]string) map[string]string {
	if dst == nil {
		dst = map[string]string{}
	}
	for name, value := range src {
		dst[name] = value
	}
	return dst
}
