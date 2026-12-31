package codexhome

import (
	"slices"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// ListDirs returns every known Codex home: the default, active and remembered
// homes, and running processes seen even while blocked. Blocked homes are
// marked and never scanned for a session count. canonicalize applies the
// node's symlink-aware path resolution, optionally through one list-pass cache.
func ListDirs(nodeHome, def, legacy string, patterns, homes, found []string,
	running map[string]int, threadCounts map[string]int,
	canonicalize func(string) string) []proto.CodexDir {
	def = canonicalize(def)
	defaultHome := firstDirNonEmpty(legacy, def)
	blocker := NewHomeBlocker(nodeHome, func() string { return localpath.RealHome(nodeHome) }, canonicalize)
	var out []proto.CodexDir
	var seen []string
	add := func(dir, source string, isDef bool) {
		canon := canonicalize(dir)
		if canon == "" || slices.Contains(seen, canon) {
			return
		}
		seen = append(seen, canon)
		blocked := !isDef && blocker.Blocked(dir, canon, def, legacy, patterns)
		sessions := 0
		if !blocked {
			sessions = threadCounts[canon]
			if sessions == 0 {
				sessions = CountRolloutFiles(canon)
			}
		}
		out = append(out, proto.CodexDir{
			Path:     canon,
			Default:  isDef,
			Blocked:  blocked,
			Source:   source,
			Running:  running[canon],
			Sessions: sessions,
		})
	}
	if defaultHome != "" {
		add(defaultHome, "default", true)
	}
	for _, h := range homes {
		add(h, "found", IsDefaultHome(canonicalize(h), def, legacy))
	}
	for _, h := range found {
		add(h, "found", IsDefaultHome(canonicalize(h), def, legacy))
	}
	if out == nil {
		return []proto.CodexDir{}
	}
	return out
}

func firstDirNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
