// Command cursor-cloud is the Persona extension for the Cursor Cloud Agents API v1.
package main

import (
	_ "embed"
	"encoding/json"
	"log"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

var about = func() (out struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &out); err != nil {
		panic(err)
	}
	return out
}()

func main() {
	log.SetFlags(0)
	ext.Main(program(newApp()))
}

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI: map[string]ext.Page{
			pageUI: {Render: a.render, Action: a.action},
			cardUI: {Render: a.render},
		},
		Namespaces: map[string]ext.Handler{"connector": a.connector, "settings": a.settings}}
}
