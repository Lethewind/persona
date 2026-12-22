package nodecua

// bridge_api.go is the exported surface the node composition root adapts to computerport.CuaBridge and
// computerport.CuaGateBridge. The dispatch here is the exact body the node root's builtin.go "cua" case had before
// the move: same backend selection, same background-job choice, same Chinese errors. The port adapter translates the
// one sentinel (ErrNoMethod) to computerport.ErrNoBuiltinMethod so RPC unknown-method mapping survives the boundary.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// ErrNoMethod is the module's "this built-in method does not exist" sentinel (the LCU backend has no inspect).
// The composition adapter maps it to computerport.ErrNoBuiltinMethod.
var ErrNoMethod = errors.New("no such method")

// Status answers computer.status for the params' selected backend (cua/lcu/auto).
func Status(ctx context.Context, params json.RawMessage) proto.Computer {
	return computerStatusFor(ctx, computerBackend(params))
}

// Inspect runs computer.inspect (Cua Driver only); the LCU backend has no inspect method.
func Inspect(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error) {
	if useLCU(computerBackend(params)) {
		return nil, ErrNoMethod
	}
	return computerInspect(ctx, params)
}

// Install starts an install (method "install") or permission grant (method "grant"), choosing the Cua or LCU runner
// by the selected backend, and returns the new status.
func Install(ctx context.Context, params json.RawMessage, method string) (proto.Computer, error) {
	backend := computerBackend(params) // the plugin's "Control backend": cua, lcu, or auto (lcu_status.go)
	if backend == "lcu" && method == "grant" {
		return proto.Computer{}, fmt.Errorf("LCU 用 ChatGPT 应用自己的权限，第一次使用时在这台 Mac 上允许，不用单独授权")
	}
	var err error
	switch {
	case method == "grant":
		err = startJob(method, grantCua)
	case backend == "lcu":
		// LCU uses the ChatGPT app's permissions. Only Cua Driver needs a follow-up grant.
		err = cuaJob.Start(method, installLCU, nil)
	default:
		err = startJob(method, installCua)
	}
	if err != nil {
		return proto.Computer{}, err
	}
	return computerStatusFor(ctx, backend), nil
}

// Cancel stops the running install/grant job and returns the status for the selected backend.
func Cancel(ctx context.Context, params json.RawMessage) proto.Computer {
	backend := computerBackend(params)
	cancelJob()
	return computerStatusFor(ctx, backend)
}

// Clipboard reads or sets the live screen's clipboard through the node core host.
func Clipboard(ctx context.Context, params json.RawMessage) (any, error) {
	return host.Clipboard(ctx, params)
}

// Cursor toggles the agent cursor overlay.
func Cursor(ctx context.Context, params json.RawMessage) (any, error) {
	return setCursor(ctx, params)
}

// NoLock sets the "do not auto-lock while on" hold through the node core host and reports its state.
func NoLock(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		On bool `json:"on"`
	}
	_ = json.Unmarshal(params, &p)
	return map[string]any{"held": host.SetNoLock(p.On)}, nil
}

// Lock locks the screen through the node core host and returns the status for the selected backend.
func Lock(ctx context.Context, params json.RawMessage) (proto.Computer, error) {
	if err := host.LockScreen(ctx); err != nil {
		return proto.Computer{}, err
	}
	return Status(ctx, params), nil
}

// GateToolOf returns the Cua Driver tool behind an MCP tool name, "" for another server.
func GateToolOf(name string) string { return cuaToolOf(name) }

// GateVerdict returns why a direct Cua Driver tool call is refused, "" to allow it.
func GateVerdict(ctx context.Context, tool string, args json.RawMessage) string {
	return cuaVerdict(ctx, tool, args)
}

// GateBashVerdict returns why a Bash command containing cua-driver calls is refused, "" to allow it.
func GateBashVerdict(ctx context.Context, command string) string {
	return cuaBashVerdict(ctx, command)
}
