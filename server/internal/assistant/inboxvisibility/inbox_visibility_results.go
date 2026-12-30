package inboxvisibility

import (
	"context"
	"encoding/json"

	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

const inboxVisibilityUnverifiedResult = "The chat visibility boundary could not verify this tool result."

// ToolResult is the manager-side second boundary for global chat/message reads. The provider's existing
// inbox_visibility declaration authorizes the call; the manager independently filters its model-facing result. A fresh
// configuration and capability check close the window where either changes while the provider call is in flight.
func (c *Component) ToolResult(ctx context.Context, machine, session, origin, name string, args json.RawMessage, result proto.ToolResult) proto.ToolResult {
	if _, chat, _, ok := connector.DelegatedReadOf(ctx, name); ok && chat {
		return c.FilterReadResult(ctx, name, args, result)
	}
	if !c.host.IsInboxModelCall(ctx, machine, session, origin) {
		return result
	}
	source, kind, _, _, known := c.Tool(name)
	if known && kind != "search" && kind != "chats" ||
		!known && !strings.HasSuffix(name, "_search") && !strings.HasSuffix(name, "_chats") {
		return result
	}
	denied := func() proto.ToolResult {
		return proto.TextResult(inboxVisibilityUnverifiedResult, true)
	}
	fullCfg, err := c.host.InboxConfigFresh(ctx)
	if err != nil {
		return denied()
	}
	cfg := fullCfg.Visibility
	if cfg == nil || !cfg.DirectChats && len(cfg.Chats) == 0 {
		return result
	}
	// A provider can disappear or restart while its call is in flight. If that makes the source unresolvable, no
	// remaining check can prove a global result is outside every active boundary.
	if !known {
		return denied()
	}
	if !cfg.AppliesTo(source) {
		return result
	}
	resultKind := kind
	if kind == "search" {
		var input struct {
			Kind string `json:"kind"`
		}
		if len(args) == 0 || json.Unmarshal(args, &input) != nil {
			return denied()
		}
		switch strings.TrimSpace(input.Kind) {
		case "", "messages":
			resultKind = "messages"
		case "chats":
			resultKind = "chats"
		default:
			return denied()
		}
	}
	if !c.host.ToolPreflight(name) {
		return denied()
	}
	// Provider errors are not a side channel for upstream response text. Preserve machine-readable retry metadata but
	// replace all content and views with a static failure while a privacy boundary is active.
	if result.IsError {
		result.Content = []proto.Content{{Type: "text", Text: inboxVisibilityUnverifiedResult}}
		result.ToolViews = nil
		return result
	}
	if len(result.Content) != 1 || result.Content[0].Type != "text" {
		return denied()
	}
	filtered, ok := filterInboxVisibilityResult(result.Content[0].Text, resultKind, source, cfg)
	if !ok {
		return denied()
	}
	result.Content = []proto.Content{{Type: "text", Text: filtered}}
	result.ToolViews = nil
	return result
}

// filterInboxVisibilityResult accepts the normalized provider contract: one top-level messages or chats array, with a
// chat_id on every row and chat_type/chat_mode or is_group for direct-chat verification. Unknown top-level metadata is
// discarded. Malformed or unowned rows are removed, while a malformed envelope fails the whole result closed.
func filterInboxVisibilityResult(raw, kind, source string, cfg *assistantwire.InboxVisibilityConfig) (string, bool) {
	return filterRows(raw, kind, source, cfg, nil)
}

func filterRows(raw, kind, source string, cfg *assistantwire.InboxVisibilityConfig, allowed []string) (string, bool) {
	if kind != "messages" && kind != "chats" {
		return "", false
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil || envelope == nil {
		return "", false
	}
	rowsRaw, ok := envelope[kind]
	if !ok || len(rowsRaw) == 0 || string(rowsRaw) == "null" {
		return "", false
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(rowsRaw, &rows); err != nil || rows == nil {
		return "", false
	}
	visible := make([]json.RawMessage, 0, len(rows))
	for _, rowRaw := range rows {
		if len(allowed) > 0 {
			var row struct {
				ChatID string `json:"chat_id"`
			}
			if json.Unmarshal(rowRaw, &row) != nil || !slices.Contains(allowed, row.ChatID) {
				continue
			}
		}
		if !inboxVisibilityResultRowExcluded(rowRaw, source, cfg) {
			visible = append(visible, rowRaw)
		}
	}
	// Rebuild rather than prune the envelope so hidden-chat counts, summaries and provider-specific metadata cannot
	// survive beside the visible rows. Pagination carries no source content and keeps the original tool contract.
	out := map[string]any{kind: visible, "total": len(visible)}
	if value, exists := envelope["has_more"]; exists {
		var hasMore bool
		if err := json.Unmarshal(value, &hasMore); err != nil {
			return "", false
		}
		out["has_more"] = hasMore
	}
	if value, exists := envelope["page_token"]; exists {
		var pageToken string
		if err := json.Unmarshal(value, &pageToken); err != nil {
			return "", false
		}
		out["page_token"] = pageToken
	}
	encoded, err := json.Marshal(out)
	return string(encoded), err == nil
}

func inboxVisibilityResultRowExcluded(raw json.RawMessage, source string, cfg *assistantwire.InboxVisibilityConfig) bool {
	var row struct {
		ChatID   string                `json:"chat_id"`
		ChatType string                `json:"chat_type"`
		ChatMode string                `json:"chat_mode"`
		IsGroup  cliwire.ChatGroupFlag `json:"is_group"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return true
	}
	direct, known := inboxVisibilityDirectChatType(row.ChatType, row.ChatMode)
	switch row.IsGroup {
	case cliwire.ChatGroupUnspecified:
	case cliwire.ChatGroupTrue:
		// Conflicting type signals are not permission to choose the more permissive one.
		if known && direct {
			return true
		}
		direct, known = false, true
	case cliwire.ChatGroupFalse:
		if known && !direct {
			return true
		}
		direct, known = true, true
	default:
		return true
	}
	kind := ""
	if known {
		if direct {
			kind = string(assistantwire.InboxItemKindDM)
		} else {
			kind = string(assistantwire.InboxItemKindGroup)
		}
	}
	// The row reads as a connector item with no Lark block whose one chat tag is the row's chat (as the root's
	// inboxVisibilityMatch reads a stored item).
	return inboxview.VisibilityMatch(cfg, source, kind, false, "", false, true, []connector.Tag{{
		Key: connector.TagChat, Value: row.ChatID,
	}})
}

func inboxVisibilityDirectChatType(chatType, chatMode string) (direct, known bool) {
	values := []string{strings.ToLower(strings.TrimSpace(chatType)), strings.ToLower(strings.TrimSpace(chatMode))}
	for _, kind := range values {
		if kind == "p2p" || kind == "direct" {
			return true, true
		}
	}
	for _, kind := range values {
		switch kind {
		case "group", "topic":
			return false, true
		}
	}
	return false, false
}
