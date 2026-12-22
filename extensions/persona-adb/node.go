package main

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbnode"
	"github.com/nwverse/persona/sdk/go/ext"
)

// nodeProgram is the LAN-machine side of the extension. The hub starts the
// same binary with args ["node"] via the manifest's node.command; this program
// execs the local adb binary and answers connector.call over the node
// protocol. It opens no listening port and keeps no device state beyond the
// adb server's own.
func nodeProgram() ext.Program {
	var runner *adbnode.Runner
	return ext.Program{
		ID:      about.ID,
		Version: about.Version,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			var cfg struct {
				ADBPath string `json:"adb_path"`
			}
			_ = in.Config(&cfg)
			runner = adbnode.New(cfg.ADBPath)
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				if runner == nil {
					runner = adbnode.New("")
				}
				return adbnode.Serve(ctx, runner, method, params)
			},
		},
	}
}
