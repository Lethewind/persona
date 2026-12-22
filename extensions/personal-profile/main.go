package main

import (
	"context"
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

func main() {
	ext.Main(program())
}

func program() ext.Program {
	return programWithApp(newVaultApp())
}

func programWithApp(app *vaultApp) ext.Program {
	var spec struct {
		ID, Version string
	}
	if err := json.Unmarshal(manifest, &spec); err != nil {
		panic(err)
	}
	return ext.Program{
		ID: spec.ID, Version: spec.Version, Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			if init.Granted.Secrets == nil {
				hub = nil
			}
			app.configure(ctx, init.Info().DataDir, init.Secrets["vault_key"], init.Hub.Locale, hub)
			return nil, nil
		},
		// The navigation page ships a privileged web bundle; fallback_ui routes
		// declarative clients to "declarative".
		UI: map[string]ext.Page{
			spec.ID:       {Render: app.render, Action: app.action, Query: app.bundleQuery, BundleAction: app.bundleAction},
			"declarative": {Render: app.render, Action: app.action},
		},
		Namespaces: map[string]ext.Handler{ext.MCPToolsNamespace: app.mcpTools()},
	}
}

func (app *vaultApp) mcpTools() ext.Handler {
	return ext.Methods{
		"call":     app.callTool,
		"describe": app.describeDraft,
		"do":       app.commitDraft,
	}.For()
}
