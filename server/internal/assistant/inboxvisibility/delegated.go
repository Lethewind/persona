package inboxvisibility

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// readBoundary is rebuilt before dispatch and after return. A group selector
// never supplies evidence of group membership, even when explicitly allowed.
type readBoundary struct {
	source, kind string
	cfg          assistantwire.InboxVisibilityConfig
	allowed      []string
}

func (c *Component) readBoundary(ctx context.Context, name string, args json.RawMessage) (readBoundary, bool) {
	binding, chat, allowed, marked := connector.DelegatedReadOf(ctx, name)
	source, kind, _, _, known := c.Tool(name)
	var b readBoundary
	if !marked || !chat || !known || binding != "connector:"+source || !c.host.ToolPreflight(name) {
		return b, false
	}
	fresh, err := c.host.InboxConfigFresh(ctx)
	if err != nil {
		return b, false
	}
	b = readBoundary{source: source, kind: kind, allowed: allowed, cfg: assistantwire.InboxVisibilityConfig{Sources: []string{source}, DirectChats: true}}
	if cfg := fresh.Visibility; cfg != nil && (len(cfg.Sources) == 0 || cfg.AppliesTo(source)) {
		b.cfg.Chats = cfg.Chats
	}
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	var fields map[string]json.RawMessage
	if jsonv2.Unmarshal(args, &fields) != nil || fields == nil {
		return b, false
	}
	var target, search string
	var seenKind bool
	for key, raw := range fields {
		var value string
		switch strings.ToLower(key) {
		case "thread", "thread_id", "message_id":
			return b, false
		case "chat_id", "feed_id", "chat":
			if key != strings.ToLower(key) || json.Unmarshal(raw, &value) != nil || value == "" || value != strings.TrimSpace(value) || target != "" && target != value {
				return b, false
			}
			target = value
		case "kind":
			if key != strings.ToLower(key) || seenKind || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &search) != nil || search != strings.TrimSpace(search) {
				return b, false
			}
			seenKind = true
		}
	}
	if target != "" {
		if len(allowed) > 0 && !slices.Contains(allowed, target) || slices.ContainsFunc(b.cfg.Chats, func(id string) bool { return strings.TrimSpace(id) == target }) {
			return b, false
		}
		b.allowed = []string{target}
	}
	switch {
	case kind == "search":
		switch search {
		case "", "messages":
			b.kind = "messages"
		case "chats":
			b.kind = "chats"
		default:
			return b, false
		}
	case kind == "chats":
	case kind == "messages" || strings.HasSuffix(name, "_messages"):
		if target == "" {
			return b, false
		}
		b.kind = "messages"
	default:
		return b, false // opaque routes cannot attest which chat supplied a body
	}
	return b, true
}

func (c *Component) EnforceReadBoundary(ctx context.Context, name string, args json.RawMessage) (proto.ToolResult, bool) {
	if _, ok := c.readBoundary(ctx, name, args); !ok {
		return proto.TextResult("This chat read is excluded or cannot be verified as an allowed group.", true), true
	}
	return proto.ToolResult{}, false
}

func (c *Component) FilterReadResult(ctx context.Context, name string, args json.RawMessage, r proto.ToolResult) proto.ToolResult {
	b, ok := c.readBoundary(ctx, name, args)
	if ok && !r.IsError && len(r.Content) == 1 && r.Content[0].Type == "text" && jsontext.Value(r.Content[0].Text).IsValid() {
		if text, ok := filterRows(r.Content[0].Text, b.kind, b.source, &b.cfg, b.allowed); ok {
			return proto.TextResult(text, false)
		}
	}
	return proto.TextResult(inboxVisibilityUnverifiedResult, true)
}
