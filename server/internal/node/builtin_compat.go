package node

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only hubs predating builtin_programs call these names. Keep their vocabulary
// fixed so adding a program method never exposes another direct RPC.
func legacyBuiltinMethod(name string) (id, method string) {
	switch name {
	case "computer.status", "computer.call", "computer.inspect", "computer.install", "computer.grant", "computer.cancel",
		"computer.clipboard", "computer.cursor", "computer.nolock", "computer.lock":
		return "cua", strings.TrimPrefix(name, "computer.")
	case "browser.status", "browser.install", "browser.open", "browser.cancel", "browser.call",
		"browser.download_info", "browser.download_chunk", "browser.cookies.list", "browser.cookies.import", "browser.cookies.clear":
		return "ego", strings.TrimPrefix(name, "browser.")
	case "connector.list", "connector.chats", "connector.older", "connector.changes", "connector.search":
		return imessagewire.ID, name
	}
	return "", ""
}

func (n *Node) legacyBuiltinCall(ctx context.Context, name string, params json.RawMessage) (any, error) {
	id, method := legacyBuiltinMethod(name)
	if id == "" {
		return nil, fmt.Errorf("unknown method %s", name)
	}
	// A leased package takes precedence for old and current callers alike.
	if builtinHandoffs[id] {
		if ph := n.pluginHostIfAny(); ph != nil {
			call := proto.PluginNodeCall{
				ID:     proto.PluginNodeExtensionID(id),
				Method: method,
				Params: proto.PluginNodeCallParams(params),
			}
			if out, ok, err := ph.callHandoff(ctx, call); ok {
				return out, err
			}
		}
	}
	return builtinCall(ctx, id, method, params, n.lcuComputerCall)
}
