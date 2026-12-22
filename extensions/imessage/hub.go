package main

// hub.go is the hub-side connector program of the official imessage package (nwverse/persona#16271, slice T16271-E2):
// the no-argument default command. The hub starts the manifest's runtime.command (bin/imessage-<platform>, no args);
// the same darwin binaries serve the Mac reader through the manifest's node.command with the "node" argument (see
// node.go). The program reads config.machines[0] (the one picked Mac; none means the setup state), the hub timezone
// and the scoped hub URL/token from initialize, resolves the Mac's display name with machines.read, and runs the
// hubconn status loop. It reaches the Mac only through the hub's nodes.call with connector.list in this slice.

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/hubconn"
	"github.com/nwverse/persona/sdk/go/ext"
)

// hubConfig is the package's configuration schema (persona-extension.json "configuration"): one picked Mac id.
type hubConfig struct {
	Machines []string `json:"machines"`
}

// hubProgram returns the ext.Program the no-argument binary serves. The Conn is created in Init because the hub
// handle and the initialize payload (config, timezone, hub URL/token) arrive there; the SDK answers no namespace
// call before initialize finishes, so the connector closure sees the assigned Conn.
func hubProgram() ext.Program {
	var conn *hubconn.Conn
	return ext.Program{
		ID:      about.ID,
		Version: about.Version,
		// The runtime manifest (source-only icon/tags dropped), so the `manifest` subcommand and the protocol's
		// manifest RPC answer exactly what the hub packaged.
		Manifest: manifest,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			var cfg hubConfig
			if err := in.Config(&cfg); err != nil {
				return nil, err
			}
			machineID := ""
			if len(cfg.Machines) > 0 {
				machineID = cfg.Machines[0] // maxItems 1 in the schema; only the first is read
			}

			zone := time.UTC
			if tz := strings.TrimSpace(in.Hub.Timezone); tz != "" {
				if loc, err := time.LoadLocation(tz); err == nil {
					zone = loc
				}
				// An unknown timezone keeps UTC; status text in E2 is Chinese and does not format times yet.
			}

			// The hub delivers a fresh scoped token in initialize when permissions.hub includes machines.read; the
			// SDK's environment fallback covers launches that carry the variables instead.
			baseURL, token := in.Hub.URL, in.Hub.Token
			if strings.TrimSpace(baseURL) == "" || strings.TrimSpace(token) == "" {
				env := ext.Env()
				if strings.TrimSpace(baseURL) == "" {
					baseURL = env.HubURL
				}
				if strings.TrimSpace(token) == "" {
					token = env.HubToken
				}
			}
			namer := hubconn.NewMachineNamer(baseURL, token)

			conn = hubconn.New(hubconn.Config{
				Machine:     machineID,
				Zone:        zone,
				Now:         time.Now,
				Nodes:       hubconn.HubNodeCaller(hub),
				Name:        func() string { return namer.Name(machineID) },
				ResolveName: namer.Resolve,
				// E3: the Watch loop's connector.changed events reach the hub through the SDK notification;
				// the hub then collects inbox.collect and pulls archive.changes for the scopes.
				Changed: func(scope string) error {
					return hub.ConnectorChanged(about.ID, scope)
				},
			})
			go conn.Run(ctx)
			go conn.Watch(ctx)
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				return conn.Handle(ctx, method, params)
			},
		},
	}
}
