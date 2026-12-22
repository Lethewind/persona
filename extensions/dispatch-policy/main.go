// Command dispatch-policy is the stateless dispatch policy extension. It
// exposes one read-only MCP tool, dispatchpolicy_decide, implementing the
// logical dispatch.decide call from dispatch-contract.md. The tool returns one
// JSON text proposal; the hub alone owns execution, settings, leases and the
// original dispatch fallback.
package main

import (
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
	var spec struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &spec); err != nil {
		panic(err)
	}
	return ext.Program{
		ID:       spec.ID,
		Version:  spec.Version,
		Manifest: manifest,
		Namespaces: map[string]ext.Handler{
			ext.MCPToolsNamespace: ext.Methods{
				"call": decideTool{}.call,
			}.For(),
		},
	}
}
