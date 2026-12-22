// Command macro-radar is a Persona extension for macroeconomic calendar subscriptions,
// five-market real-curve directional impact arrow charts (US 10Y Treasury Yield, S&P 500,
// COMEX Gold, Hang Seng Index, Shanghai Composite), inbox reminders, daily routine briefings,
// and assistant read/write tools.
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

func main() { ext.Main(program()) }

func program() ext.Program {
	return programWithApp(newApp())
}

func programWithApp(a *app) ext.Program {
	var m struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	_ = json.Unmarshal(manifest, &m)
	prog := ext.Program{
		ID:       m.ID,
		Version:  m.Version,
		Manifest: manifest,
		Init:     a.init,
		Namespaces: map[string]ext.Handler{
			ext.ConnectorNamespace: a.connectorHandler(),
			"assistant": ext.Methods{
				"credentials": ext.Method(a.handleCredentials),
			}.For(assistantContributionID),
		},
		RoutineFacts: map[string]ext.RoutineFactsCollector{
			routineFactsID: a.collectRoutineFacts,
		},
		UI: map[string]ext.Page{
			uiNavID:      {Render: a.renderHome, Action: a.homeAction, Image: a.serveChartImage},
			uiOverviewID: {Render: a.renderOverviewCard},
		},
	}
	if a.socket != "" {
		prog.HTTP = a.httpHandler()
	}
	return prog
}
