package node

// Built-in programs (#1830 steps 5-6): cua, ego and imessage run in-process. Hubs using builtin_programs call
// plugin.node.call {id, method, params}; legacy hubs use computer.*/browser.*/connector.*. Both route here.
// Handoff ids in builtinHandoffs (imessage only) may be taken over by an installed package while its lease is live.

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/node/imessageport"
	"github.com/nwverse/persona/server/internal/node/iphoneport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// builtinHandoffs are the built-in program ids an installed package of the same id may take over (#16271). A package
// of one of these ids is allowed through plugin.node.start and answers calls while it runs; the built-in stays the
// fallback (and the only answer on a build without the reader). cua, ego and iphone are never added.
var builtinHandoffs = map[string]bool{imessagewire.ID: true}

// builtinHandoffsInfo is node.info's builtin_handoffs, in a fixed order. It is the same on every build, including
// persona_without_imessage and persona_core_only: a node built without the reader still lets the official package
// supply Messages through the hand-off.
func builtinHandoffsInfo() []string { return []string{imessagewire.ID} }

// builtinProgramIDs lists the reserved slots in announcement order.
var builtinProgramIDs = []string{"cua", "ego", "imessage", "iphone"}

// Only advertise available readers. A trimmed node still supports package
// handoff, and the reserved IDs keep their N-1 RPC routing.
func builtinProgramsInfo() []string {
	enabled := nodeModules()
	out := make([]string, 0, len(builtinProgramIDs))
	for _, id := range builtinProgramIDs {
		if id == "cua" && cuaBridgeFor(enabled) == nil ||
			id == "ego" && computerport.Browser(enabled) == nil ||
			id == imessagewire.ID && imessageport.Serve(enabled) == nil ||
			id == "iphone" && iphoneport.Get(enabled) == nil {
			continue
		}
		out = append(out, id)
	}
	return out
}

// errNoBuiltinMethod is the shared port sentinel: the module adapter translates its own "no such method" to
// computerport.ErrNoBuiltinMethod, so errors.Is survives the port boundary and callBuiltin maps it to
// CodeUnknownMethod exactly as before.
var errNoBuiltinMethod = computerport.ErrNoBuiltinMethod

// iphoneBridgeFor returns the active phone-extra bridge; tests may override it.
var iphoneBridgeFor = iphoneport.Get

// builtinCall answers method of the built-in program id (cua: status, call, inspect, install, grant, cancel, clipboard, cursor,
// nolock, lock; ego: status, install, open, cancel, call, cookies.list, cookies.import, cookies.clear; iphone: status,
// call, pair, forget, cancel).
// lcuCaller runs one computer.call on LCU, with the node's elicitations going to Persona's confirmation cards (lcu_mcp.go).
type lcuCaller func(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error)

func builtinCall(ctx context.Context, id, method string, params json.RawMessage, lcu lcuCaller) (any, error) {
	switch id {
	case "cua":
		bridge := cuaBridgeFor(nodeModules()) // the computer-use module's CUA/LCU bridge (computerport); none: unavailable
		if bridge == nil {
			return nil, errCuaUnavailable
		}
		switch method {
		case "status": // Cua Driver or LCU on this Mac, asked only while the user has it on (nodecua/lcu_status.go)
			return bridge.Status(ctx, params), nil
		case "call": // routing cua vs LCU happens in the module; lcu is this connection's peer-bound caller
			return bridge.Call(ctx, params, lcu)
		case "inspect": // Cua Driver only; the LCU backend answers "no such method" through the port sentinel
			return bridge.Inspect(ctx, params)
		case "install", "grant": // background jobs; their state comes back with status
			return bridge.Install(ctx, params, method)
		case "cancel":
			return bridge.Cancel(ctx, params), nil
		case "clipboard": // the live screen's clipboard: text RFB cannot carry (Chinese), and reading it (clipboard.go)
			return bridge.Clipboard(ctx, params)
		case "cursor": // "Show the agent's cursor": Cua Driver's daemon with or without its cursor overlay (cua_extras.go)
			return bridge.Cursor(ctx, params)
		case "nolock": // "Don't auto-lock while the extension is on", said again by the hub every few minutes (awake.go)
			return bridge.NoLock(ctx, params)
		case "lock": // "Lock" from the app, after a one-tap unlock (awake.go)
			return bridge.Lock(ctx, params)
		}
	case "ego":
		bridge := browserBridgeFor(nodeModules()) // the computer-use module's bridge (internal/node/computerport); none: unavailable
		if bridge == nil {
			return nil, errBrowserUnavailable
		}
		switch method {
		case "status": // ego lite on this Mac, asked only while the user has the extension on (nodebrowser)
			return enrichBrowserStatus(ctx, bridge.Status(ctx)), nil
		case "install": // background job; its state comes back with status
			b, err := bridge.Install(ctx)
			if err != nil {
				return nil, err
			}
			return enrichBrowserStatus(ctx, b), nil
		case "open": // background job; its state comes back with status
			b, err := bridge.Open(ctx)
			if err != nil {
				return nil, err
			}
			return enrichBrowserStatus(ctx, b), nil
		case "cancel":
			return enrichBrowserStatus(ctx, bridge.Cancel(ctx)), nil
		case "call":
			return bridge.Call(ctx, params)
		case "download_info":
			return bridge.DownloadInfo(params)
		case "download_chunk":
			return bridge.DownloadChunk(params)
		case "cookies.list":
			return bridge.CookiesList(ctx, params)
		case "cookies.import":
			return bridge.CookiesImport(ctx, params)
		case "cookies.clear":
			return bridge.CookiesClear(ctx, params)
		case "cookies.export":
			return bridge.CookiesExport(ctx, params)
		}
	case "iphone":
		iphone := iphoneBridgeFor(nodeModules()) // the phone-extra module's (internal/node/iphoneport); none: no such method
		if iphone == nil {
			break
		}
		switch method {
		case "status": // the iPhones this computer reaches, asked only while the user has the extension on
			var req proto.IPhoneStatusRequest
			if len(params) > 0 {
				_ = json.Unmarshal(params, &req)
			}
			return iphone.Status(ctx, req), nil
		case "call":
			return iphone.Call(ctx, params)
		case "pair", "forget", "prepare": // background jobs; their state comes back with status
			return iphone.Pair(ctx, method, params)
		case "install": // the bridge itself, from the release's build the manager found (#8199)
			return iphone.Install(ctx, params)
		case "cancel":
			iphone.Cancel()
			return iphone.Status(ctx, proto.IPhoneStatusRequest{}), nil
		}
	case "imessage":
		switch method {
		case "connector.list", "connector.chats", "connector.older", "connector.changes", "connector.search": // connectors.go
			return localConnector(ctx, method, params)
		}
	}
	return nil, errNoBuiltinMethod
}

// callBuiltin is plugin.node.call for a built-in program: its answer as the JSON a program's would be.
func callBuiltin(ctx context.Context, id, method string, params json.RawMessage, lcu lcuCaller) (json.RawMessage, error) {
	out, err := builtinCall(ctx, id, method, params, lcu)
	if errors.Is(err, errNoBuiltinMethod) {
		return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: "unknown method " + method + " of the built-in program " + id}
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}
