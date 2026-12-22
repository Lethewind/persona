package imessage

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed manifest.json
var Manifest json.RawMessage

// The rendered MCP descriptions and schemas are checked against the host prompts.
//
//go:embed tools.json
var toolJSON []byte

var (
	contribution wire.ConnectorItem
	tools        struct {
		Read  []wire.ConnectorTool `json:"read"`
		Inbox wire.ConnectorTool   `json:"inbox"`
	}
)

func init() {
	var m wire.Manifest
	if err := json.Unmarshal(Manifest, &m); err != nil {
		panic(err)
	}
	contribution = m.Contributes.Connectors[0]
	if err := json.Unmarshal(toolJSON, &tools); err != nil {
		panic(err)
	}
}

// ConnectorManifest is shared by the built-in adapter and the packaged program.
func ConnectorManifest() wire.ConnectorManifest {
	return wire.ConnectorManifest{Protocol: 2, ID: ID, Name: contribution.Name, Capabilities: contribution.Capabilities, Kinds: contribution.Kinds}
}

// Run serves the same program as the standalone Manager executable.
func Run(ctx context.Context, _ string) error {
	return ext.Serve(ctx, os.Stdin, os.Stdout, ManagerProgram())
}

// ManagerProgram serves the connector namespace. The host owns installation
// identity, machine selection, the permission to read and the archive cursor.
func ManagerProgram() ext.Program {
	var remote *Remote
	var watch sync.Once
	var startWatch func()
	var changed func(string)
	handle := ext.Methods{
		"manifest": ext.Method(func(_ context.Context, _ wire.ConnectorParams) (wire.ConnectorManifest, error) {
			return ConnectorManifest(), nil
		}),
		"status": ext.Method(func(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorStatus, error) {
			remote.Check(ctx)
			st := remote.Status(ctx)
			if st.State == wire.ConnectorStateOk {
				watch.Do(startWatch)
			}
			return st, nil
		}),
		"machines.online": ext.Method(func(ctx context.Context, p wire.ConnectorMachineParams) (wire.Empty, error) {
			if p.Machine == remote.Machine() {
				remote.Check(ctx)
				if remote.Status(ctx).State == wire.ConnectorStateOk {
					// The host caches status. Ask it to refresh and resume the
					// archive even when the newest conversation has not changed.
					started := false
					watch.Do(func() {
						started = true
						startWatch()
					})
					if !started {
						remote.wakeWatch()
					}
					changed(wire.ConnectorScopeChats)
				}
			}
			return wire.Empty{}, nil
		}),
		"tools.list": ext.Method(func(_ context.Context, _ wire.ConnectorParams) (wire.ConnectorTools, error) {
			return wire.ConnectorTools{Tools: remote.Tools()}, nil
		}),
		"tools.call": ext.Method(func(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorCallResult, error) {
			text, err := remote.Call(ctx, p.Name, p.Args)
			return wire.ConnectorCallResult{Text: text}, err
		}),
		"catalog.list": ext.Method(func(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorCatalog, error) {
			sources, err := remote.Catalog(ctx)
			return wire.ConnectorCatalog{Sources: sources}, err
		}),
		"catalog.call": ext.Method(func(ctx context.Context, p wire.ConnectorCatalogCallParams) (wire.ConnectorCallResult, error) {
			if p.Source != ID {
				return wire.ConnectorCallResult{}, ext.NoContribution(p.Source)
			}
			text, err := remote.CatalogCall(ctx, p)
			return wire.ConnectorCallResult{Text: text}, err
		}),
		"archive.changes": ext.Method(func(ctx context.Context, p wire.ConnectorChangesParams) (wire.ConnectorChangesResult, error) {
			batches, next, more, err := remote.Changes(ctx, p.Cursor, p.Limit)
			return wire.ConnectorChangesResult{Batches: batches, Next: next, More: more}, err
		}),
		"inbox.reply": func(context.Context, json.RawMessage) (any, error) {
			return nil, ext.Unsupported(NoReply)
		},
		"inbox.collect": ext.Method(func(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorCollectResult, error) {
			things, err := remote.Collect(ctx)
			return wire.ConnectorCollectResult{Things: things}, err
		}),
	}.For()
	return ext.Program{ID: ID, Version: "1.0.0", Manifest: Manifest,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			var cfg struct {
				Machines []string `json:"machines"`
			}
			if in.Info().ID != ID || !in.On("connectors", ID) || in.Config(&cfg) != nil || len(cfg.Machines) != 1 || strings.TrimSpace(cfg.Machines[0]) == "" {
				return nil, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "Messages requires one selected Mac"}
			}
			if len(in.Secrets) != 0 || in.Granted.Secrets != nil || len(in.Granted.Network) != 0 || in.Granted.HubAPI {
				return nil, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "Messages accepts no secrets or network access"}
			}
			id := cfg.Machines[0]
			// Host calls are available after initialize. A name is display text only.
			remote = NewRemote(id, id, func(ctx context.Context, method string, params, out any) error {
				return hub.Call(ctx, "nodes.call", map[string]any{"machine": id, "method": method, "params": params}, out)
			})
			remote.name = sync.OnceValue(func() string {
				var machine wire.MachinesStatusResult
				if slices.Contains(in.Granted.Hub, "machines.read") && hub.Call(ctx, "machines.status", wire.MachinesStatusParams{MachineID: id}, &machine) == nil && machine.MachineID == id && machine.Name != "" {
					return machine.Name
				}
				return id
			})
			if zone, err := time.LoadLocation(in.Hub.Timezone); err == nil {
				remote.SetZone(func() *time.Location { return zone })
			}
			changed = func(scope string) { _ = hub.ConnectorChanged(ID, scope) }
			startWatch = func() { go remote.Watch(ctx, changed) }
			return map[string]any{"connectors": []wire.ConnectorItem{contribution}}, nil
		},
		Namespaces: map[string]ext.Handler{ext.ConnectorNamespace: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			// The catalog source is a lookup key. No call can supply an archive
			// source or redirect the reader to another computer.
			var target struct{ Contribution, Source, Machine string }
			if err := json.Unmarshal(raw, &target); err != nil {
				return nil, ext.Unsupported("invalid parameters")
			}
			if target.Contribution != ID {
				return nil, ext.NoContribution(target.Contribution)
			}
			if (target.Source != "" && method != "catalog.call") || (target.Machine != "" && method != "machines.online") {
				return nil, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "unexpected source or machine"}
			}
			return handle(ctx, method, raw)
		}},
	}
}
