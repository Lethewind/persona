package execpolicy

import (
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// GatePathPrefix gives the configured base path one leading slash and no trailing slash.
func GatePathPrefix(raw string) string {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	return "/" + trimmed
}

// Commands and proxy requests must match the same rules. Only strip whole
// path segments so that a prefix ending in /v1 never consumes part of /v10.
func GateRelativePath(path, prefix string) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	prefix = GatePathPrefix(prefix)
	if path == prefix {
		return "/"
	}
	if rest, ok := strings.CutPrefix(path, prefix); ok && strings.HasPrefix(rest, "/") {
		return rest
	}
	return path
}

// Rules may refresh and gates may move while the owner edits a message.
// Recheck those rules only against the original endpoint and credentials.
func EditedGateIndex(old proto.CommandGate, gates []proto.CommandGate) int {
	i := slices.IndexFunc(gates, func(g proto.CommandGate) bool { return g.Command == old.Command && g.Auth != nil })
	if i < 0 || old.Auth == nil {
		return -1
	}
	g := gates[i]
	if old.Plugin != g.Plugin || old.Script != g.Script || old.PathPrefix != g.PathPrefix ||
		old.Relay != g.Relay || old.SocketEnv != g.SocketEnv || old.BaseEnv != g.BaseEnv ||
		*old.Auth != *g.Auth || !maps.Equal(old.Env, g.Env) {
		return -1
	}
	return i
}
