package proto

import (
	"slices"
	"strings"
)

// MaxModelIDLen bounds a model id Persona passes to an agent (a Bedrock inference-profile ARN is under 200).
const MaxModelIDLen = 256

// ModelIDRule says ValidModelID's rule in a tool's error for the model that called it (the apps' users read
// assistant-models.err_model_invalid).
const ModelIDRule = "start with a letter or digit (or ~ and then one), then only letters, digits and . _ - / : @ [ ] (at most 256 bytes)"

// ValidModelID says whether id may be passed to an agent as its model (#1644): `--model <id>` when it starts, `/model
// <id>` typed into a running Claude Code, a Codex app-server's model field. Claude Code and Codex take any string, so
// a typed id is only held to what real ids are made of: a letter or digit first (or a `~` and then one: a gateway's
// "latest" alias such as ~vendor/model-latest), then letters, digits and `. _ - / : @ [ ]`, at most MaxModelIDLen
// bytes. That covers aliases (opus), bracketed variants (opus[1m]), a gateway's vendor/model, tags (qwen3:32b), dated
// ids (claude-x@20250101) and ARNs, and keeps out what could become more than one argument or a flag on the way:
// whitespace, control characters, quotes, `$`, backticks, `;`, `|`, `&`, `*`, a leading `-`. Every place a model goes
// still quotes it (a leading `~` is never expanded); this is the rule all of them share, the same in the hub, the
// manager and the node.
func ValidModelID(id string) bool {
	if id == "" || len(id) > MaxModelIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case alnum(c):
		case i == 0 && c == '~' && len(id) > 1 && alnum(id[1]):
		case i > 0 && (c == '.' || c == '_' || c == '-' || c == '/' || c == ':' || c == '@' || c == '[' || c == ']'):
		default:
			return false
		}
	}
	return true
}

// alnum: an ASCII letter or digit.
func alnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// OneMillionSuffix is the marker a model id carries when it names the 1M context variant ("claude-opus-5-5[1m]").
const OneMillionSuffix = "[1m]"

// TrimModelWindow trims id and drops a trailing 1M marker ("[1m]", any case), so two spellings of one model compare
// equal: the transcript's echo and the launcher's declared id. It is the base model id, not necessarily one the agent
// offers (the marker says how it runs, not which model it is).
func TrimModelWindow(id string) string {
	s := strings.TrimSpace(id)
	if strings.HasSuffix(strings.ToLower(s), OneMillionSuffix) {
		return s[:len(s)-len(OneMillionSuffix)]
	}
	return s
}

// NormalizeSessionModel maps a model id a transcript reported to the launcher's own declared spelling, or hands it back
// unchanged when nothing declared matches. A gateway may echo a routed name ("passthrough/vendor/model", "group/model")
// for a model the launcher was asked for by its clean id; the apps compare the two by the declared id, so the reported
// one is folded back to it where the declaration allows the reading.
//
// declared are the ids the session's launcher offers (its main, small, subagent and tier models, and its own list).
// Matching is tried on the whole id first, with its 1M marker kept: a transcript echo of a 1M model keeps the marker
// only when its own id had one, so a plain echo does not falsely gain "[1m]" while a "[1m]" echo adopts the declared
// spelling. With no whole match, every "/" suffix is tried longest-first: "passthrough/vendor/model" tries
// "vendor/model" before "model", so a declared id that itself contains "/" still wins. Unmatched, the id is returned
// as it came (nothing is stripped blindly, so "group/auto-large" and "gateway/echo" stay whole).
func NormalizeSessionModel(raw string, declared []string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "<") && strings.HasSuffix(raw, ">") {
		return ""
	}
	declared = nonEmptyIDs(declared)
	if len(declared) == 0 {
		return raw
	}
	if got, ok := matchDeclared(raw, declared); ok {
		return got
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '/' {
			continue
		}
		suf := raw[i+1:]
		if suf == "" {
			continue
		}
		if got, ok := matchDeclared(suf, declared); ok {
			return got
		}
	}
	return raw
}

// matchDeclared tries candidate against declared: an exact case-insensitive hit stands for itself; else the base ids
// (TrimModelWindow) are compared. A base hit returns the declared id spelled without its 1M marker, keeping the
// candidate's marker only when the candidate had one, so a "[1m]" candidate keeps "[1m]" and a plain one does not gain
// it, both adopting the declared base spelling.
func matchDeclared(candidate string, declared []string) (string, bool) {
	for _, d := range declared {
		if strings.EqualFold(candidate, d) {
			return d, true
		}
	}
	candBase := TrimModelWindow(candidate)
	candHas1M := !strings.EqualFold(candidate, candBase)
	if candBase == "" {
		return "", false
	}
	for _, d := range declared {
		if strings.EqualFold(candBase, TrimModelWindow(d)) {
			if candHas1M {
				return TrimModelWindow(d) + OneMillionSuffix, true
			}
			return TrimModelWindow(d), true
		}
	}
	return "", false
}

// nonEmptyIDs trims each id and drops the empty ones.
func nonEmptyIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// SameLauncherModel says whether reported (a transcript echo, a gateway's routed name) names the declared model: the
// same id after trimming and dropping 1M markers, or one is the other's "/" suffix at a boundary (a gateway prefixing
// the model it was asked for, or a launcher declaring a "vendor/model" while the gateway echoes the bare id). Both
// empty or a bracketed placeholder ("<synthetic>") name no model.
func SameLauncherModel(reported, declared string) bool {
	r, d := strings.TrimSpace(reported), strings.TrimSpace(declared)
	if r == "" || d == "" || isPlaceholder(r) || isPlaceholder(d) {
		return false
	}
	rBase, dBase := TrimModelWindow(r), TrimModelWindow(d)
	if strings.EqualFold(rBase, dBase) {
		return true
	}
	if hasSuffixAtSlash(rBase, dBase) || hasSuffixAtSlash(dBase, rBase) {
		return true
	}
	return false
}

// hasSuffixAtSlash: s ends with suffix on a "/" boundary and both sides are more than the suffix alone.
func hasSuffixAtSlash(s, suffix string) bool {
	if !strings.Contains(s, "/") || suffix == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '/' && strings.EqualFold(s[i+1:], suffix) {
			return true
		}
	}
	return false
}

// isPlaceholder: a bracketed stand-in such as "<synthetic>" rather than a model id.
func isPlaceholder(s string) bool {
	return strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">")
}

// ResolveEffortVariantModel maps an effort-suffixed model ID (such as "gemini-4-neon-medium" or
// "gemini-4-neon-medium[1m]") together with an explicit effort level in EffortLevels to the concrete sibling variant ID
// ("gemini-4-neon-xhigh" / "gemini-4-neon-xhigh[1m]"). Returns (trimmedModel, false) when model is empty, an
// Orchestrator ID, carries no recognized effort suffix, or effort is not a concrete EffortLevels value.
func ResolveEffortVariantModel(model, effort string) (string, bool) {
	trimmed := strings.TrimSpace(model)
	eff := strings.ToLower(strings.TrimSpace(effort))
	if trimmed == "" || eff == "" || IsOrchestratorModelID(trimmed) || !slices.Contains(EffortLevels, eff) {
		return trimmed, false
	}
	core := TrimModelWindow(trimmed)
	window := trimmed[len(core):]
	base, level, ok := SplitModelEffortSuffix(core)
	if !ok || !slices.Contains(EffortLevels, level) || IsOrchestratorModelID(core) {
		return trimmed, false
	}
	return base + "-" + eff + window, true
}

// CatalogResolveOptions keeps cross-engine carryover separate from explicit choices.
type CatalogResolveOptions struct {
	ClampUnsupported   bool
	AllowDefaultEffort bool
	AllowAliasMatch    bool
}

// CatalogModelMatch describes the offered row and the effort the runtime receives.
type CatalogModelMatch struct {
	Matched           bool
	ConcreteModel     string
	WireEffort        string
	EffectiveEffort   string
	Folded            bool
	EffortUnsupported bool
	SupportedEfforts  []string
}

// SplitModelEffortSuffix recognizes a trailing effort word on a model without its window marker.
func SplitModelEffortSuffix(id string) (base, effort string, ok bool) {
	i := strings.LastIndexByte(id, '-')
	if i > 0 {
		level := strings.ToLower(id[i+1:])
		if level != "none" && slices.Contains(EffortWords, level) {
			return id[:i], level, true
		}
	}
	return "", "", false
}

// CatalogVariantGroups indexes offered variants by lower-case base and level.
// Keep the first advertised spelling and never manufacture a sibling.
func CatalogVariantGroups(catalog []AgentModel) map[string]map[string]string {
	groups := make(map[string]map[string]string)
	for _, row := range catalog {
		core := TrimModelWindow(row.ID)
		base, level, ok := SplitModelEffortSuffix(core)
		if row.Custom || !ok || IsOrchestratorModelID(core) || !slices.Contains(EffortLevels, level) {
			continue
		}
		key := strings.ToLower(base)
		if groups[key] == nil {
			groups[key] = make(map[string]string)
		}
		if groups[key][level] == "" {
			groups[key][level] = strings.TrimSpace(row.ID)
		}
	}
	return groups
}

// ClampEffort picks the strongest supported level no higher than the request,
// falling back to the weakest when all offered levels are higher.
func ClampEffort(effort string, supported []string) string {
	if len(supported) == 0 || slices.Contains(supported, effort) {
		return effort
	}
	at := slices.Index(EffortWords, effort)
	best, bestAt := supported[0], -1
	weakest, weakestAt := "", -1
	for _, level := range supported {
		i := slices.Index(EffortWords, level)
		if i < 0 {
			continue
		}
		if i <= at && i > bestAt {
			best, bestAt = level, i
		}
		if weakestAt < 0 || i < weakestAt {
			weakest, weakestAt = level, i
		}
	}
	if bestAt >= 0 {
		return best
	}
	if weakestAt >= 0 {
		return weakest
	}
	return best
}

// ResolveCatalogModelEffort validates a logical choice against a concrete launcher catalog.
func ResolveCatalogModelEffort(catalog []AgentModel, model, effort string, opts CatalogResolveOptions) CatalogModelMatch {
	model = strings.TrimSpace(model)
	core := TrimModelWindow(model)
	if core == "" {
		return CatalogModelMatch{}
	}
	window := model[len(core):]
	effort = strings.ToLower(strings.TrimSpace(effort))
	explicit := effort != "" && effort != "auto"
	orch := IsOrchestratorModelID(core)
	var row *AgentModel
	for i := range catalog {
		m := &catalog[i]
		if m.Custom || strings.TrimSpace(m.ID) == "" {
			continue
		}
		if strings.EqualFold(TrimModelWindow(m.ID), core) {
			row = m
			break
		}
		if row == nil && !orch && opts.AllowAliasMatch && (SameLauncherModel(core, m.ID) ||
			SameLauncherModel(core, m.Resolved) || slices.ContainsFunc(m.Aliases, func(a string) bool { return SameLauncherModel(core, a) })) {
			row = m
		}
	}
	hasExact := row != nil && strings.EqualFold(TrimModelWindow(row.ID), core)
	base, suffix, hasSuffix := SplitModelEffortSuffix(core)
	if !hasSuffix || !slices.Contains(EffortLevels, suffix) {
		base, suffix, hasSuffix = core, "", false
	}
	var match CatalogModelMatch
	var variants map[string]string
	if !orch && !(hasExact && !hasSuffix && (!explicit || slices.Contains(row.Efforts, effort))) {
		variants = CatalogVariantGroups(catalog)[strings.ToLower(base)]
	}
	if len(variants) > 1 || !hasSuffix && !hasExact && len(variants) == 1 {
		match.Folded = true
		for _, level := range EffortLevels {
			if variants[level] != "" {
				match.SupportedEfforts = append(match.SupportedEfforts, level)
			}
		}
		switch {
		case explicit:
		case hasSuffix:
			effort = suffix
		case opts.AllowDefaultEffort:
			effort = "high"
			if variants[effort] == "" {
				effort = match.SupportedEfforts[len(match.SupportedEfforts)-1]
			}
			for _, m := range catalog {
				if _, level, ok := SplitModelEffortSuffix(TrimModelWindow(m.ID)); ok && m.Default && !m.Custom && variants[level] == strings.TrimSpace(m.ID) {
					effort = level
					break
				}
			}
		default:
			return CatalogModelMatch{}
		}
	} else if row != nil {
		match.SupportedEfforts = row.Efforts
		if orch && explicit {
			if !opts.ClampUnsupported || !slices.Contains(EffortWords, effort) {
				return CatalogModelMatch{EffortUnsupported: true}
			}
			effort = ""
		}
	} else {
		return CatalogModelMatch{}
	}
	if effort != "" && effort != "auto" && (len(match.SupportedEfforts) > 0 && !slices.Contains(match.SupportedEfforts, effort) || !slices.Contains(EffortWords, effort)) {
		if !opts.ClampUnsupported || !slices.Contains(EffortWords, effort) {
			return CatalogModelMatch{EffortUnsupported: true, SupportedEfforts: match.SupportedEfforts}
		}
		effort = ClampEffort(effort, match.SupportedEfforts)
	}
	match.Matched, match.EffectiveEffort = true, effort
	if match.Folded {
		match.ConcreteModel = variants[effort]
	} else {
		match.ConcreteModel, match.WireEffort = strings.TrimSpace(row.ID), effort
	}
	if window != "" && TrimModelWindow(match.ConcreteModel) == match.ConcreteModel {
		match.ConcreteModel += window
	}
	return match
}
