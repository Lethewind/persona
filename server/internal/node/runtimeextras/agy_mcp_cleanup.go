package runtimeextras

import (
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// DefaultAgyMCPAliasMaxAge is the conservative minimum inactivity window before a stale
// hashed Antigravity MCP alias directory (persona_<8hex> or persona_a2a_<8hex>) is removed.
const DefaultAgyMCPAliasMaxAge = 24 * time.Hour

var staleAgyMCPAliasDirRe = lazyre.New(`^persona(?:_a2a)?_[0-9a-f]{8}$`)

// SweepStaleAgyMCPAliasDirsFor sweeps stale hashed alias directories under <agyDataRoot>/mcp when enabled.
func SweepStaleAgyMCPAliasDirsFor(enabled bool, agyDataRoot string, logf func(string, ...any)) int {
	if !enabled || agyDataRoot == "" {
		return 0
	}
	return SweepStaleAgyMCPAliasDirs(filepath.Join(agyDataRoot, "mcp"), 0, time.Now(), logf)
}

// SweepStaleAgyMCPAliasDirs removes stale hashed Persona MCP server schema directories
// (persona_<8hex> and persona_a2a_<8hex>) accumulated under Antigravity's mcp/ directory.
// Canonical server directories (persona, persona_a2a, persona-desktop, persona-agy), non-Persona servers,
// symlinks, directories containing symlinks, and recently touched directories are left intact.
func SweepStaleAgyMCPAliasDirs(mcpRoot string, maxAge time.Duration, now time.Time, logf func(string, ...any)) int {
	if mcpRoot == "" {
		return 0
	}
	if maxAge <= 0 {
		maxAge = DefaultAgyMCPAliasMaxAge
	}
	if now.IsZero() {
		now = time.Now()
	}
	rootInfo, err := os.Lstat(mcpRoot)
	if err != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return 0
	}
	entries, err := os.ReadDir(mcpRoot)
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if !staleAgyMCPAliasDirRe.MatchString(name) {
			continue
		}
		dir := filepath.Join(mcpRoot, name)
		info, err := os.Lstat(dir)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		latest, safe := latestDirModTime(dir, info.ModTime())
		if !safe || now.Sub(latest) < maxAge {
			continue
		}
		// Re-check right before removal to avoid following a racing symlink swap.
		again, err := os.Lstat(dir)
		if err != nil || again.Mode()&os.ModeSymlink != 0 || !again.IsDir() {
			continue
		}
		if err := os.RemoveAll(dir); err == nil {
			removed++
		}
	}
	if removed > 0 && logf != nil {
		logf("agy mcp: removed %d stale hashed persona alias dir(s) under %s", removed, mcpRoot)
	}
	return removed
}

func latestDirModTime(dir string, base time.Time) (time.Time, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return base, false
	}
	latest := base
	for _, entry := range entries {
		info, err := os.Lstat(filepath.Join(dir, entry.Name()))
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return base, false
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest, true
}
