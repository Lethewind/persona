package node

// Built-in programs (#1830 steps 5 and 6, docs/plans/plan-extensions.md "Migrating cua / ego" and "How iMessage uses it"): the
// extensions cua (Cua Driver on this Mac), ego (ego lite) and imessage (this Mac's Messages, read-only) are programs on
// computers like any extension's, but they run in this process, not as a package the hub sends. A hub that sees them
// in node.info's builtin_programs asks them over plugin.node.call {id, method, params}; one from before asks by their
// old names (computer.<method>, browser.<method>, and for imessage connector.<method>), which stay. Both go through
// builtinCall: the same code answers either way.
//
// A built-in id in builtinHandoffs may instead be taken over by an installed package of the same id (#16271): the
// node announces it in node.info's builtin_handoffs, plugin.node.start accepts that id, and while the package runs
// with a live lease the calls go to it (plugins_run.go's callHandoff); otherwise the code below answers as before.
// The package is a child of the node, so it runs under the macOS privacy grant the node already has (privacy_env.go).
// Only imessage is handed off; cua, ego and iphone never are.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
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
		if id == imessagewire.ID && imessageport.Serve(enabled) == nil || id == "iphone" && iphoneport.Get(enabled) == nil {
			continue
		}
		out = append(out, id)
	}
	return out
}

// errNoBuiltinMethod is a method the built-in program does not have.
var errNoBuiltinMethod = errors.New("no such method")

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
		backend := computerBackend(params) // the plugin's "Control backend": cua, lcu, or auto (lcu_status.go)
		switch method {
		case "status": // Cua Driver or LCU on this Mac, asked only while the user has it on (computer.go)
			return computerStatusFor(ctx, backend), nil
		case "call":
			if useLCU(backend) {
				if lcu == nil {
					return nil, errors.New("LCU 还没连上 hub，确认卡片发不出去")
				}
				return lcu(ctx, params)
			}
			return computerCall(ctx, params)
		case "inspect":
			if useLCU(backend) {
				return nil, errNoBuiltinMethod
			}
			return computerInspect(ctx, params)
		case "install", "grant": // background jobs; their state comes back with status
			if backend == "lcu" && method == "grant" {
				return nil, fmt.Errorf("LCU 用 ChatGPT 应用自己的权限，第一次使用时在这台 Mac 上允许，不用单独授权")
			}
			run := installCua
			if method == "grant" {
				run = grantCua
			} else if backend == "lcu" {
				run = installLCU
			}
			if err := startJob(method, run); err != nil {
				return nil, err
			}
			return computerStatusFor(ctx, backend), nil
		case "cancel":
			cancelJob()
			return computerStatusFor(ctx, backend), nil
		case "clipboard": // the live screen's clipboard: text RFB cannot carry (Chinese), and reading it (clipboard.go)
			return macClipboard(ctx, params)
		case "cursor": // "Show the agent's cursor": Cua Driver's daemon with or without its cursor overlay (cua_extras.go)
			return setCursor(ctx, params)
		case "nolock": // "Don't auto-lock while the extension is on", said again by the hub every few minutes (awake.go)
			var p struct {
				On bool `json:"on"`
			}
			_ = json.Unmarshal(params, &p)
			noLock.set(p.On)
			return map[string]any{"held": noLock.held()}, nil
		case "lock": // "Lock" from the app, after a one-tap unlock (awake.go)
			if err := lockScreen(ctx); err != nil {
				return nil, err
			}
			return computerStatusFor(ctx, backend), nil
		}
	case "ego":
		switch method {
		case "status": // ego lite on this Mac, asked only while the user has the extension on (browser.go)
			return browserStatus(ctx), nil
		case "install", "open": // background jobs; their state comes back with status
			run := installEgo
			if method == "open" {
				run = openEgo
			}
			if err := egoJob.start(method, run, nil); err != nil {
				return nil, err
			}
			return browserStatus(ctx), nil
		case "cancel":
			egoJob.cancelInstall()
			return browserStatus(ctx), nil
		case "call":
			return browserCall(ctx, params)
		case "download_info":
			return browserDownloadInfo(params)
		case "download_chunk":
			return browserDownloadChunk(params)
		case "cookies.list", "cookies.import", "cookies.clear": // sign-ins in ego's profile (browser_cookies.go)
			return browserCookies(ctx, "browser."+method, params)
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
