package runtimeextras

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	AgyDesktopRuntimeID = "antigravity-desktop"
	AgyDesktopPrefix    = "desktop-agy-"
	AgyDesktopStandIn   = "Antigravity Desktop"
)

// IsAgyDesktopRow reports whether s represents an Antigravity Desktop companion session.
func IsAgyDesktopRow(s proto.Session) bool {
	return s.Agent == AgyDesktopRuntimeID ||
		s.SourceInstanceID == AgyDesktopRuntimeID ||
		strings.HasPrefix(s.SessionID, AgyDesktopPrefix)
}

// AgyDesktopConversation extracts the UUID conversation identifier from a desktop-agy-<uuid> session ID.
func AgyDesktopConversation(sessionID string, isUUID func(string) bool) (string, bool) {
	conv, ok := strings.CutPrefix(sessionID, AgyDesktopPrefix)
	if !ok || !isUUID(conv) {
		return "", false
	}
	return conv, true
}

// AgyDesktopStandInTitle reports whether s.Title is empty or a generic stand-in rather than a conversation title.
func AgyDesktopStandInTitle(s proto.Session, agyStandIn string) bool {
	t := strings.TrimSpace(s.Title)
	if t == "" || t == agyStandIn || t == AgyDesktopStandIn {
		return true
	}
	if s.AgentLabel != "" && t == strings.TrimSpace(s.AgentLabel) {
		return true
	}
	return s.Cwd != "" && t == filepath.Base(s.Cwd)
}

// AgyDesktopFallbackTitle picks a fallback display title from transcript first prompt, system prompt, or last text.
func AgyDesktopFallbackTitle(lastText, first, systemPrompt string, hasMeta bool, promptTitle func(string) string) string {
	if hasMeta {
		if title := promptTitle(first); title != "" {
			return title
		}
		if title := promptTitle(systemPrompt); title != "" {
			return title
		}
	}
	if lastText != "" {
		if title := promptTitle(lastText); title != "" {
			return title
		}
	}
	return ""
}

// ApplyAgyDesktopSpaceAndTitle fills missing SpaceID/SpaceName from Cwd and applies fallback title when needed.
func ApplyAgyDesktopSpaceAndTitle(s *proto.Session, needTitle bool, first, systemPrompt string, hasMeta bool, promptTitle func(string) string) {
	if s.Cwd != "" {
		if s.SpaceID == "" {
			s.SpaceID = s.Cwd
		}
		if s.SpaceName == "" {
			s.SpaceName = filepath.Base(s.Cwd)
		}
	}
	if !needTitle {
		return
	}
	if title := AgyDesktopFallbackTitle(s.LastText, first, systemPrompt, hasMeta, promptTitle); title != "" {
		s.Title = title
		s.TitleManual = false
		s.TitleSource = proto.TitleSourcePrompt
	} else if strings.TrimSpace(s.Title) == "" && s.Cwd != "" {
		s.Title = filepath.Base(s.Cwd)
	}
}

// ApplyAgyDesktopContext fills missing context window, updated timestamp, and context breakdown on a Desktop row.
func ApplyAgyDesktopContext(s *proto.Session, hasMeta bool, modTime time.Time, metaCtxTokens, metaOutTokens int, resolveWin func() int, fillDerived func(*proto.Session, *proto.ContextBreakdown), applyBreakdown func()) {
	if s.ContextTokens > 0 && s.ContextWindow <= 0 {
		s.ContextWindow = proto.Tokens32(resolveWin())
	}
	if s.UpdatedAt.IsZero() && hasMeta && !modTime.IsZero() {
		s.UpdatedAt = modTime
	}
	if bd := s.ContextBreakdown(); bd != nil && (bd.Source == proto.ContextBreakdownExact || s.ContextTokens > 0) {
		fillDerived(s, bd)
		return
	}
	s.SetContextBreakdown(nil)
	if s.ContextTokens <= 0 || !hasMeta {
		return
	}
	if proto.Tokens32(metaCtxTokens) == s.ContextTokens && (s.OutputTokensValue() == 0 || int32(metaOutTokens) == s.OutputTokensValue()) {
		applyBreakdown()
	}
}

var desktopAllowedTools = []string{assistantwire.ArtifactToolName}

// IsDesktopAllowedTool reports whether tool name is on the narrow Antigravity Desktop Phase 1 allowlist.
func IsDesktopAllowedTool(name string) bool {
	return slices.Contains(desktopAllowedTools, compat.MCPToolIdentity(name))
}

// DesktopDisallowedToolMsg formats the refusal message for a tool outside the Antigravity Desktop allowlist.
func DesktopDisallowedToolMsg(tool string) string {
	return fmt.Sprintf(
		"%s is not available in Antigravity Desktop conversations (allowed tools: %s). Use Persona Assistant or a Persona-managed Agent session for this tool.",
		tool, strings.Join(desktopAllowedTools, ", "),
	)
}

// DesktopCompanionOfflineMsg formats the refusal message when the local Antigravity Desktop companion is disconnected.
func DesktopCompanionOfflineMsg(tool string) string {
	return fmt.Sprintf(
		"%s is unavailable in Antigravity Desktop: the Antigravity Desktop companion is not connected to the Persona node on this computer. Check that Persona Link / persona-node is running.",
		tool,
	)
}

// DesktopSessionUnavailableMsg formats the refusal message when a Desktop conversation cannot be uniquely verified.
func DesktopSessionUnavailableMsg(tool string) string {
	return fmt.Sprintf(
		"%s is unavailable: this Antigravity Desktop conversation is no longer active or could not be uniquely identified. Continue the conversation in Antigravity Desktop and try again.",
		tool,
	)
}

// WebPublishVerifiedSessionRequiredMsg returns the verified-session error message for artifact publication.
func WebPublishVerifiedSessionRequiredMsg() string {
	return assistantwire.ArtifactToolName + " requires a verified local Persona session: run it from Persona Assistant, a Persona-managed Agent session, or an active Antigravity Desktop conversation with Persona Link / persona-node running on this computer."
}

// FilterDesktopMCPTools enforces the Desktop tool allowlist and disables folding/deferred loading on allowed tools.
func FilterDesktopMCPTools(res *assistantwire.MCPToolsReply) {
	if res == nil {
		return
	}
	res.Folding = false
	if res.Tools == nil {
		return
	}
	kept := make([]proto.Tool, 0, len(res.Tools))
	for _, t := range res.Tools {
		if !IsDesktopAllowedTool(t.Name) {
			continue
		}
		t.DeferLoading = false
		kept = append(kept, t)
	}
	res.Tools = kept
}

// CanonicalJSONSHA256 hashes JSON arguments after canonicalizing object key order without HTML escaping.
func CanonicalJSONSHA256(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	var v any
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		v = map[string]any{}
	} else {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return ""
		}
		if v == nil {
			v = map[string]any{}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	sum := sha256.Sum256(bytes.TrimRight(buf.Bytes(), "\n"))
	return hex.EncodeToString(sum[:])
}

// CanonicalDesktopSessionCandidate normalizes a Desktop conversation UUID or session ID candidate.
func CanonicalDesktopSessionCandidate(rawOrID string, isUUID, isRuntimeID func(string) bool, uniqueLiveSuffix func(string) string) string {
	rawOrID = strings.TrimSpace(rawOrID)
	if rawOrID == "" {
		return ""
	}
	if isUUID(rawOrID) {
		lower := strings.ToLower(rawOrID)
		if uniqueLiveSuffix != nil {
			if live := uniqueLiveSuffix("-" + lower); live != "" {
				return live
			}
		}
		return AgyDesktopPrefix + lower
	}
	if raw, ok := strings.CutPrefix(rawOrID, AgyDesktopPrefix); ok && isUUID(raw) {
		return AgyDesktopPrefix + strings.ToLower(raw)
	}
	if isRuntimeID(rawOrID) {
		return rawOrID
	}
	return ""
}

// ResolveDesktopCandidate selects the Desktop session candidate and tier from process env, MCP metadata, or resolve_call.
func ResolveDesktopCandidate(runtimeIdx int, transport, envRaw, envSID, metaRaw string, sawAnyEnv, supportsResolve bool,
	canon func(string) string, resolveCall func(kind string) (string, uint64, bool),
) (candidate, tier, failReason string, resolvedGen uint64, resolvedViaCall bool) {
	isDirectMCP := runtimeIdx == 1 && transport == "mcp"
	envTier := "cli_env"
	if isDirectMCP {
		envTier = "mcp_env"
	}
	if envRaw != "" {
		candidate, tier = canon(envRaw), envTier
	} else if envSID != "" {
		candidate, tier = canon(envSID), envTier
	}
	meta := strings.TrimSpace(metaRaw)
	if isDirectMCP {
		if meta != "" {
			metaID := canon(meta)
			if metaID == "" {
				return "", tier, "session_inactive_or_ambiguous", 0, false
			}
			if candidate != "" && candidate != metaID {
				return candidate, tier, "cross_session_spoof", 0, false
			}
			if candidate == "" {
				candidate, tier = metaID, "mcp_meta"
			}
		} else if candidate == "" && supportsResolve {
			tier = "mcp_resolve_call"
			if sid, gen, ok := resolveCall("mcp"); ok {
				candidate, resolvedGen, resolvedViaCall = sid, gen, true
			}
		}
		return candidate, tier, "", resolvedGen, resolvedViaCall
	}
	if meta != "" {
		if candidate == "" || canon(meta) != candidate {
			return candidate, tier, "cross_session_spoof", 0, false
		}
	} else if candidate == "" && !sawAnyEnv && supportsResolve {
		tier = "cli_resolve_call"
		if sid, gen, ok := resolveCall("cli"); ok {
			candidate, resolvedGen, resolvedViaCall = sid, gen, true
		}
	}
	return candidate, tier, "", resolvedGen, resolvedViaCall
}

// EarliestLineageIndex returns the smallest positive index in line matching any pid > 1 in hosts, or -1.
func EarliestLineageIndex(line, hosts []int) int {
	bestIdx := -1
	for _, hp := range hosts {
		if hp <= 1 {
			continue
		}
		if idx := slices.Index(line, hp); idx > 0 && (bestIdx < 0 || idx < bestIdx) {
			bestIdx = idx
		}
	}
	return bestIdx
}

// DesktopResolveCallParams builds the companion session.resolve_call RPC payload.
func DesktopResolveCallParams(kind, toolName string, args json.RawMessage) map[string]any {
	params := map[string]any{"kind": kind, "tool_name": toolName}
	if kind == "mcp" {
		if digest := CanonicalJSONSHA256(args); digest != "" {
			params["args_sha256"] = digest
		}
	}
	return params
}
