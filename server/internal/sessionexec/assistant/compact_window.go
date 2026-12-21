package assistant

import (
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/proto"
)

// StandardWindow is the smallest context window Claude Code holds a current
// model to (200K); it is the fallback behind the idle threshold when no window
// is reported or declared.
const StandardWindow = 200000

// DefaultIdleCompact is 75% of StandardWindow.
const DefaultIdleCompact = StandardWindow / 4 * 3

// IdleThreshold is the idle /compact trigger: 75% of the effective window,
// below where the agent compacts on its own and early enough to stay warm.
func IdleThreshold(window int) int { return window / 4 * 3 }

// SmallerCapacity keeps the smaller positive capacity.
func SmallerCapacity(a, b int) int { return compaction.SmallerCapacity(a, b) }

// ContextLimit parses a context-window env value.
func ContextLimit(s string) int { return compaction.ContextLimit(s) }

// ProviderCapacity is the declared context capacity of a managed launcher for
// model: the smaller of the provider model window, the launcher max and the
// launcher env / Codex config declarations.
func ProviderCapacity(l proto.ManagedLauncher, model string) int {
	if model == "" {
		model = l.Model
	}
	pm, _ := ProviderModel(l, model)
	capacity := SmallerCapacity(pm.ContextWindow, l.MaxContext)
	for _, kv := range LauncherEnvVars(l.Env) {
		if kv[0] == "CLAUDE_CODE_MAX_CONTEXT_TOKENS" {
			capacity = SmallerCapacity(capacity, ContextLimit(kv[1]))
		}
	}
	return SmallerCapacity(capacity, compaction.CodexCapacity(l.Args))
}

// ProviderModel resolves model in a managed launcher's model list, accepting
// the optional [1m] suffix marker.
func ProviderModel(l proto.ManagedLauncher, m string) (proto.ProviderModel, bool) {
	id := TrimOneMSuffix(m)
	for _, pm := range l.Models {
		if pm.ID == m || pm.ID == id {
			return pm, true
		}
	}
	return proto.ProviderModel{}, false
}

// OneMSuffix is the marker Claude Code uses for a 1M context window.
const OneMSuffix = "[1m]"

// TrimOneMSuffix removes the trailing [1m] marker.
func TrimOneMSuffix(m string) string {
	if len(m) > len(OneMSuffix) && m[len(m)-len(OneMSuffix):] == OneMSuffix {
		return m[:len(m)-len(OneMSuffix)]
	}
	return m
}

// CanCapMainCompactWindow reports whether a start on launcher may apply the
// manager's main_compact_window: every managed launcher and every unmanaged
// native Claude Code launcher. Unmanaged Codex, TRAE, runtimes and external
// adapters keep their own compaction behaviour.
func CanCapMainCompactWindow(managed bool, launcher, agent string, agentErr error) bool {
	if managed {
		return true
	}
	if proto.IsExternalLauncher(launcher) {
		return false
	}
	return agentErr == nil && agent == "claude"
}

// ModelUsage is one model's entry in a stream-json result's modelUsage. The
// concrete record is unexported with an exported alias so the library adds no
// exported-field-record ratchet count while node callers keep the shape.
type ModelUsage = modelUsage

type modelUsage struct {
	Input         int `json:"inputTokens"`
	CacheRead     int `json:"cacheReadInputTokens"`
	CacheCreate   int `json:"cacheCreationInputTokens"`
	ContextWindow int `json:"contextWindow"`
}

// ReportedWindow is the context window Claude Code holds the conversation's
// model to: the entry of model when present, otherwise the entry that read the
// most context (a subagent or helper model reads less).
func ReportedWindow(usage map[string]ModelUsage, model string) int {
	if u, ok := usage[model]; ok && model != "" {
		return u.ContextWindow
	}
	most, window := -1, 0
	for _, u := range usage {
		read := u.Input + u.CacheRead + u.CacheCreate
		if read > most || (read == most && u.ContextWindow < window) {
			most, window = read, u.ContextWindow
		}
	}
	return window
}
