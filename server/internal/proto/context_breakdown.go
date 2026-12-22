package proto

import (
	"slices"
	"strings"
	"unicode"
)

// Session context details travel only on this single-session read.
const MethodSessionContextDetail = "session.context_detail"
const ContextDetailLimit = 512 << 10

// ContextInventoryLimit bounds each optional inventory on a session row.
const ContextInventoryLimit = 32

// ContextMCPServer describes observed tools. ConfiguredOnly means the runtime
// has no tool catalog for this entry and the numeric fields are unknown.
type ContextMCPServer struct {
	Name            string `json:"name"`
	EagerTools      int    `json:"eager_tools"`
	LazyTools       int    `json:"lazy_tools"`
	EstimatedTokens int    `json:"estimated_tokens"`
	ConfiguredOnly  bool   `json:"configured_only,omitempty"`
}

// ContextRuleSource names a visible instruction source without its directory or contents.
type ContextRuleSource struct {
	Label           string `json:"label"`
	EstimatedTokens int    `json:"estimated_tokens"`
}

// Only short display identifiers belong here, never paths, URLs, arguments or prompts.
func ValidContextIdentifier(s string) bool {
	if len(s) == 0 || len(s) > 80 || strings.Contains(s, "..") || strings.HasPrefix(s, ".") {
		return false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "sk-") || strings.HasPrefix(lower, "ghp_") || strings.HasPrefix(lower, "github_pat_") {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_.-", r) {
			return false
		}
	}
	return true
}

// ContextBreakdown source honesty markers.
const (
	// ContextBreakdownExact indicates category counts reported natively by the engine.
	ContextBreakdownExact = "exact"
	// ContextBreakdownEstimated indicates category counts derived from bounded transcript estimation.
	ContextBreakdownEstimated = "estimated"
)

// ContextBreakdown splits a session's current context window occupancy into structured categories.
// Nil category pointers mean unavailable and are omitted on the wire; non-nil zero means genuinely zero.
// Source is ContextBreakdownExact ("exact") or ContextBreakdownEstimated ("estimated").
type ContextBreakdown struct {
	Source               string `json:"source"`
	SystemAndRules       *int   `json:"system_and_rules,omitempty"`
	ToolsAndMCP          *int   `json:"tools_and_mcp,omitempty"`
	Conversation         *int   `json:"conversation,omitempty"`
	ToolOutputs          *int   `json:"tool_outputs,omitempty"`
	Free                 *int   `json:"free,omitempty"`
	AutoCompactThreshold *int   `json:"auto_compact_threshold,omitempty"`

	MCPServers  []ContextMCPServer  `json:"mcp_servers,omitempty"`
	RuleSources []ContextRuleSource `json:"rule_sources,omitempty"`
}

// Int returns a heap pointer to v for optional integer wire fields.
func Int(v int) *int { return &v }

// Int64 returns a heap pointer to v for optional int64 wire fields.
func Int64(v int64) *int64 { return &v }

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func equalIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func nonNegativeIntPtr(p *int) *int {
	if p == nil || *p < 0 {
		return nil
	}
	v := *p
	return &v
}

// Clone returns a deep copy of b, or nil when b is nil.
func (b *ContextBreakdown) Clone() *ContextBreakdown {
	if b == nil {
		return nil
	}
	return &ContextBreakdown{
		MCPServers:           slices.Clone(b.MCPServers),
		RuleSources:          slices.Clone(b.RuleSources),
		Source:               b.Source,
		SystemAndRules:       cloneIntPtr(b.SystemAndRules),
		ToolsAndMCP:          cloneIntPtr(b.ToolsAndMCP),
		Conversation:         cloneIntPtr(b.Conversation),
		ToolOutputs:          cloneIntPtr(b.ToolOutputs),
		Free:                 cloneIntPtr(b.Free),
		AutoCompactThreshold: cloneIntPtr(b.AutoCompactThreshold),
	}
}

// Equal reports whether b and other hold the exact same source and category values (including nil vs zero).
func (b *ContextBreakdown) Equal(other *ContextBreakdown) bool {
	if b == nil || other == nil {
		return b == other
	}
	return b.Source == other.Source &&
		slices.Equal(b.MCPServers, other.MCPServers) && slices.Equal(b.RuleSources, other.RuleSources) &&
		equalIntPtr(b.SystemAndRules, other.SystemAndRules) &&
		equalIntPtr(b.ToolsAndMCP, other.ToolsAndMCP) &&
		equalIntPtr(b.Conversation, other.Conversation) &&
		equalIntPtr(b.ToolOutputs, other.ToolOutputs) &&
		equalIntPtr(b.Free, other.Free) &&
		equalIntPtr(b.AutoCompactThreshold, other.AutoCompactThreshold)
}

// HasCategory reports whether at least one category field is populated.
func (b *ContextBreakdown) HasCategory() bool {
	if b == nil {
		return false
	}
	return b.SystemAndRules != nil ||
		b.ToolsAndMCP != nil ||
		b.Conversation != nil ||
		b.ToolOutputs != nil ||
		b.Free != nil ||
		b.AutoCompactThreshold != nil
}

// Valid reports whether b has a recognized honesty source, at least one category, nonnegative counts and safe, bounded inventories.
func (b *ContextBreakdown) Valid() bool {
	if b == nil {
		return false
	}
	if b.Source != ContextBreakdownExact && b.Source != ContextBreakdownEstimated {
		return false
	}
	if !b.HasCategory() {
		return false
	}
	for _, p := range []*int{b.SystemAndRules, b.ToolsAndMCP, b.Conversation, b.ToolOutputs, b.Free, b.AutoCompactThreshold} {
		if p != nil && *p < 0 {
			return false
		}
	}
	if len(b.MCPServers)+len(b.RuleSources) > 0 {
		return b.Equal(b.Sanitized())
	}
	return true
}

// Sanitized returns a deep copy of b with unsafe inventory entries and negative categories stripped, or nil if the source is
// unrecognized or no valid category remains.
func (b *ContextBreakdown) Sanitized() *ContextBreakdown {
	if b == nil || (b.Source != ContextBreakdownExact && b.Source != ContextBreakdownEstimated) {
		return nil
	}
	out := &ContextBreakdown{
		Source:               b.Source,
		SystemAndRules:       nonNegativeIntPtr(b.SystemAndRules),
		ToolsAndMCP:          nonNegativeIntPtr(b.ToolsAndMCP),
		Conversation:         nonNegativeIntPtr(b.Conversation),
		ToolOutputs:          nonNegativeIntPtr(b.ToolOutputs),
		Free:                 nonNegativeIntPtr(b.Free),
		AutoCompactThreshold: nonNegativeIntPtr(b.AutoCompactThreshold),
	}
	if !out.HasCategory() {
		return nil
	}
	for _, server := range b.MCPServers[:min(len(b.MCPServers), ContextInventoryLimit)] {
		if ValidContextIdentifier(server.Name) && server.EagerTools >= 0 && server.LazyTools >= 0 && server.EstimatedTokens >= 0 {
			out.MCPServers = append(out.MCPServers, server)
		}
	}
	for _, source := range b.RuleSources[:min(len(b.RuleSources), ContextInventoryLimit)] {
		// Validate the identifier separately so a scope cannot hide a credential prefix.
		if len(source.Label) <= 80 && ValidContextIdentifier(strings.TrimPrefix(source.Label, "global ")) && source.EstimatedTokens >= 0 {
			out.RuleSources = append(out.RuleSources, source)
		}
	}
	return out
}
