package inboxvisibility

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// Tool classifies built-in Lark tools and resolves extension tools to their source. Result filtering
// uses the same classification as the pre-dispatch veto so no connector-specific spelling bypasses either boundary.
func (c *Component) Tool(name string) (source, kind string, generic, visibilityArgs, known bool) {
	switch name {
	case "lark_messages":
		return "lark", "messages", false, true, true
	case "lark_search":
		return "lark", "search", false, true, true
	case "lark_chats":
		return "lark", "chats", false, true, true
	default:
		var ok bool
		source, visibilityArgs, ok = c.host.ToolSource(name)
		if !ok || source == "" {
			return "", "", false, false, false
		}
		switch {
		case strings.HasSuffix(name, "_search"):
			kind = "search"
		case strings.HasSuffix(name, "_chats"):
			kind = "chats"
		}
		return source, kind, true, visibilityArgs, true
	}
}

// ToolRefusal is the manager-side veto for an explicitly listed target or a read an older provider
// cannot authorize. A provider declaring CapInboxVisibility performs the positive group-type preflight itself; without
// that declaration the all-direct-chats switch fails closed instead of guessing from an unverifiable chat id.
func (c *Component) ToolRefusal(ctx context.Context, machine, session, origin, name string, args json.RawMessage) (proto.ToolResult, bool) {
	if _, chat, _, ok := connector.DelegatedReadOf(ctx, name); ok && chat {
		return c.EnforceReadBoundary(ctx, name, args)
	}
	if !c.host.IsInboxModelCall(ctx, machine, session, origin) {
		return proto.ToolResult{}, false
	}
	source, kind, generic, visibilityArgs, known := c.Tool(name)
	if !known {
		return proto.ToolResult{}, false
	}
	denied := func() (proto.ToolResult, bool) {
		return proto.TextResult("This chat is excluded from AI and knowledge-base reads.", true), true
	}
	// This is an authorization read, not a display read: a newly enabled boundary cannot wait for the cache to expire.
	fullCfg, err := c.host.InboxConfigFresh(ctx)
	if err != nil {
		return denied()
	}
	cfg := fullCfg.Visibility
	if cfg == nil || !cfg.DirectChats && len(cfg.Chats) == 0 {
		return proto.ToolResult{}, false
	}
	if !cfg.AppliesTo(source) {
		return proto.ToolResult{}, false
	}
	providerChecks := c.host.ToolPreflight(name)
	var target struct {
		ChatID string `json:"chat_id"`
		Chat   string `json:"chat"`
		FeedID string `json:"feed_id"`
		Thread string `json:"thread"`
		Filter string `json:"filter"`
		Kind   string `json:"kind"`
	}
	if kind == "search" {
		// The provider's existing capability declares source-side enforcement. The returned rows still pass through the
		// manager's result filter; non-chat search kinds retain their previous conservative refusal.
		if !providerChecks || len(args) == 0 || json.Unmarshal(args, &target) != nil {
			return denied()
		}
		switch strings.TrimSpace(target.Kind) {
		case "", "messages", "chats":
			return proto.ToolResult{}, false
		default:
			return denied()
		}
	}
	if generic && !visibilityArgs {
		// Arbitrary connector ids are supported by visibility.sources. A provider without the positive capability
		// cannot prove that its response omitted an excluded body, whatever its tool is named.
		if !providerChecks {
			return denied()
		}
		return proto.ToolResult{}, false
	}
	if len(args) == 0 || json.Unmarshal(args, &target) != nil {
		return denied()
	}
	if kind == "chats" {
		switch strings.TrimSpace(target.Filter) {
		case "", "recent", "unread":
			// An older provider's list can include an explicitly excluded preview, and cannot establish that every row
			// is a group. Without a provider-side preflight, no chat-list response is authorized under either control.
			if !providerChecks {
				return denied()
			}
			return proto.ToolResult{}, false
		case "at_me":
			// Body-returning search is safe only with the provider declaration and the manager's post-result filter.
			if !providerChecks {
				return denied()
			}
			return proto.ToolResult{}, false
		default:
			if !providerChecks {
				return denied()
			}
			return proto.ToolResult{}, false
		}
	}
	if strings.TrimSpace(target.Thread) != "" {
		// Lark runners prefer thread over chat_id when both are supplied. The allowed chat_id is not evidence about
		// the thread, whose own chat cannot be verified before its bodies are returned.
		return denied()
	}
	chatID := strings.TrimSpace(target.ChatID)
	if chatID == "" {
		chatID = strings.TrimSpace(target.Chat)
	}
	if chatID == "" {
		chatID = strings.TrimSpace(target.FeedID)
	}
	if chatID == "" {
		return denied()
	}
	for _, excluded := range cfg.Chats {
		if chatID == strings.TrimSpace(excluded) {
			return denied()
		}
	}
	if cfg.DirectChats && !providerChecks {
		return denied()
	}
	return proto.ToolResult{}, false
}
