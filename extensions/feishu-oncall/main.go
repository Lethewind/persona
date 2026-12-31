package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

func main() {
	if handleCLIArgs(os.Args[1:]) {
		return
	}
	var m struct{ ID, Name, Version string }
	_ = json.Unmarshal(manifest, &m)
	if len(os.Args) == 2 && os.Args[1] == "node" {
		ext.Main(diagnosticNode(m.ID, m.Version))
		return
	}
	a := newExtensionApp(m.Name)
	defer a.close()
	ext.Main(programWithApp(a, m.ID, m.Version))
}

func handleCLIArgs(args []string) bool {
	mcpStdio := false
	sockPath := ""
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Printf("feishu-oncall-mcp (%s): read-only Feishu On-Call MCP client over a private Unix socket\n", manifestVersionString())
			return true
		case arg == "--mcp-stdio":
			mcpStdio = true
		case arg == "--socket" && i+1 < len(args):
			sockPath = strings.TrimSpace(args[i+1])
			i++
		case strings.HasPrefix(arg, "--socket="):
			sockPath = strings.TrimSpace(strings.TrimPrefix(arg, "--socket="))
		}
	}
	if mcpStdio {
		if err := runMCPStdio(sockPath, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "feishu-oncall-mcp error: %v\n", err)
			os.Exit(1)
		}
		return true
	}
	return false
}

func program() ext.Program {
	var m struct{ ID, Name, Version string }
	_ = json.Unmarshal(manifest, &m)
	a := newExtensionApp(m.Name)
	return programWithApp(a, m.ID, m.Version)
}

func programWithApp(a *extensionApp, id, version string) ext.Program {
	return ext.Program{
		ID:       id,
		Version:  version,
		Manifest: manifest,
		Init:     a.init,
		Namespaces: map[string]ext.Handler{
			ext.ConnectorNamespace: a.connectorHandler(),
			"agentsrc":             a.agentSourceHandler(),
			ext.MCPToolsNamespace:  a.mcpToolsHandler(),
		},
		UI: map[string]ext.Page{
			navPageID:      {Render: a.renderHome, Action: a.handleHomeAction},
			overviewCardID: {Render: a.renderOverviewCard},
		},
	}
}

// The connector and MCP tools use separate namespaces. Take the inbox
// connector identity from the same manifest used to notify the hub.
var connectorID = func() string {
	var m struct {
		Contributes struct{ Connectors []struct{ ID string } }
	}
	if err := json.Unmarshal(manifest, &m); err != nil || len(m.Contributes.Connectors) != 1 || m.Contributes.Connectors[0].ID == "" {
		panic("expected one inbox connector")
	}
	return m.Contributes.Connectors[0].ID
}()
