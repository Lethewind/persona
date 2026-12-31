package transcriptindex

import (
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Model context-window resolution from transcript evidence and managed launchers (#2430).

// IsBracketedModel reports a stand-in marker such as "<synthetic>", not a model id.
func IsBracketedModel(id string) bool {
	return strings.HasPrefix(id, "<") && strings.HasSuffix(id, ">")
}

const (
	ClaudeWindow   = 200_000   // a Claude model's window without the 1M variant
	ClaudeWindow1M = 1_000_000 // the [1m] variants, and the models whose window is 1M without it
)

// ContextWindowOf uses the transcript's window when available, then the known model or explicit [1m] variant.
// Claude transcripts can omit the variant: a reply over 200k is evidence that Claude used its 1M window.
func ContextWindowOf(model string, recorded, used int) int {
	if recorded > 0 {
		return recorded
	}
	id := strings.ToLower(strings.TrimSpace(model))
	if strings.Contains(id, "[1m]") {
		return ClaudeWindow1M
	}
	if claude := ClaudeModelAfterRoute(id); claude != "" {
		if used > ClaudeWindow || ClaudeNative1M(claude) {
			return ClaudeWindow1M
		}
		return ClaudeWindow
	}
	id = id[strings.LastIndexByte(id, '/')+1:]
	if base, _, ok := proto.SplitModelEffortSuffix(id); ok {
		id = base
	}
	// agy 1.5.15 reports the active models' capacities in ACP usage_update.size. Older Gemini text
	// models also publish their input limits. Match whole IDs so custom and media variants stay unknown.
	switch id {
	case "gemini-4-neon", "gemini-4-carbon", "gemini-4-argon", "gemini-4-hydrogen", "gemini-helium",
		"gemini-pro-orchestrator", "gemini-pro-orchestrator-neon", "gemini-pro-orchestrator-argon",
		"gemini-3.8-flash", "gemini-3.7-flash", "gemini-3.6-flash", "gemini-3.5-flash",
		"gemini-3.1-pro-preview", "gemini-3-pro-preview", "gemini-3-flash-preview",
		"gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite":
		return 1_048_576
	case "gpt-oss-120b":
		return 131_072
	}
	return 0
}

// LookupProviderModel finds model in l.Models, matching exact base IDs first, then "/" route suffixes from longest to
// shortest, and finally proto.SameLauncherModel (where the declared ID carries a vendor prefix and the transcript
// echoes the bare ID). Bracketed placeholders ("<synthetic>") match nothing.
func LookupProviderModel(l proto.ManagedLauncher, model string) (proto.ProviderModel, bool) {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" || IsBracketedModel(trimmed) {
		return proto.ProviderModel{}, false
	}
	base := proto.TrimModelWindow(trimmed)
	if base == "" || IsBracketedModel(base) {
		return proto.ProviderModel{}, false
	}
	for _, pm := range l.Models {
		if strings.EqualFold(base, proto.TrimModelWindow(pm.ID)) {
			return pm, true
		}
	}
	for i := 0; i < len(base); i++ {
		if base[i] != '/' {
			continue
		}
		suf := base[i+1:]
		if suf == "" {
			continue
		}
		for _, pm := range l.Models {
			if strings.EqualFold(suf, proto.TrimModelWindow(pm.ID)) {
				return pm, true
			}
		}
	}
	for _, pm := range l.Models {
		if proto.SameLauncherModel(trimmed, pm.ID) {
			return pm, true
		}
	}
	return proto.ProviderModel{}, false
}

// LauncherContextWindow resolves the context window a managed launcher declares for a session's model, with the same
// precedence providerEnv uses for CLAUDE_CODE_MAX_CONTEXT_TOKENS: l.MaxContext when > 0, else the first matching
// Models[].ContextWindow > 0. Only a Claude model's 200k entry can stand for its 1M variant.
func LauncherContextWindow(l proto.ManagedLauncher, used int, models ...string) int {
	if l.MaxContext > 0 {
		return l.MaxContext
	}
	for _, m := range models {
		if pm, ok := LookupProviderModel(l, m); ok && pm.ContextWindow > 0 {
			id := strings.ToLower(strings.TrimSpace(m))
			if pm.ContextWindow == ClaudeWindow && ClaudeModelAfterRoute(id) != "" && (used > ClaudeWindow || strings.Contains(id, modelswitch.OneMillionSuffix)) {
				return ClaudeWindow1M
			}
			return pm.ContextWindow
		}
	}
	return 0
}

// ContextWindowWithLauncher resolves a session's context window: a window recorded in the transcript itself (Codex)
// comes first; otherwise a managed launcher's MaxContext or matching model ContextWindow supplies the window, keeping
// 1M promotion when l.MaxContext is unset and an explicit "[1m]" suffix or >200k observed usage exceeds a 200k catalog
// entry; when neither is declared, ContextWindowOf decides.
func ContextWindowWithLauncher(l *proto.ManagedLauncher, model string, recorded, used int, fallbackModels ...string) int {
	if recorded > 0 {
		return recorded
	}
	if l != nil {
		if w := LauncherContextWindow(*l, used, append([]string{model}, fallbackModels...)...); w > 0 {
			return w
		}
	}
	return ContextWindowOf(model, recorded, used)
}

// DifferentClaudeModels reports whether run and said name two distinct Claude models (neither is a dated spelling of
// the other), such as an overload fallback answering in place of the session's configured Claude model.
func DifferentClaudeModels(run, said string) bool {
	r := ClaudeModelAfterRoute(strings.ToLower(proto.TrimModelWindow(run)))
	s := ClaudeModelAfterRoute(strings.ToLower(proto.TrimModelWindow(said)))
	return r != "" && s != "" && !strings.HasPrefix(s, r) && !strings.HasPrefix(r, s)
}

// ClaudeModelAfterRoute is id or, for a gateway's routed name ("passthrough/claude-opus-5-5"), the Claude model after
// its last "/"; "" when neither names a Claude model. id is lower case.
func ClaudeModelAfterRoute(id string) string {
	if strings.HasPrefix(id, "claude-") {
		return id
	}
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		if tail := id[i+1:]; strings.HasPrefix(tail, "claude-") {
			return tail
		}
	}
	return ""
}

// ClaudeNative1M reports a Claude model whose window is 1M without the "[1m]" opt-in, as Claude Code's own model list
// has them (2.1.311, #5758): Opus from 4.7, Sonnet and Haiku from 5, every Fable and Mythos. Opus and Sonnet 4.6 run
// with 200k there unless "[1m]" is chosen, though the API (and the model catalog, models_catalog.json) allows them 1M.
// id is lower case, claude-<family>-<major>[-<minor>], perhaps with a date ("-20250929", or Vertex's "@20250929").
// Older ids that put the version first (claude-3-5-sonnet-…) are 200k.
func ClaudeNative1M(id string) bool {
	id, _, _ = strings.Cut(id, "@")
	parts := strings.Split(strings.TrimPrefix(id, "claude-"), "-")
	if len(parts) < 2 {
		return false
	}
	major, ok := modelVersionPart(parts[1])
	if !ok {
		return false
	}
	minor := 0
	if len(parts) > 2 {
		minor, _ = modelVersionPart(parts[2]) // a date, or no number, is no minor version
	}
	switch parts[0] {
	case "fable", "mythos":
		return true
	case "opus":
		return major > 4 || major == 4 && minor >= 7
	case "sonnet", "haiku":
		return major >= 5
	}
	return false
}

// modelVersionPart is one component of a model's version: one or two digits (a date's eight are not).
func modelVersionPart(s string) (int, bool) {
	if s == "" || len(s) > 2 {
		return 0, false
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}
