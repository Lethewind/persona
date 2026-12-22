package localext

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNodeContextInventory(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	agyRoot := filepath.Join(home, "agy")
	var tools []string
	profiles := map[string]string{"codex": filepath.Join(home, ".codex"), "agy": agyRoot}
	put := func(path, contents string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(workspace, "AGENTS.md"), "12345678")
	put(filepath.Join(workspace, "CLAUDE.md"), "private instructions")
	put(filepath.Join(home, ".codex", "AGENTS.md"), "abcd")
	put(filepath.Join(home, ".codex", "config.toml"), `[mcp_servers.docs]
command = "private-command"
args = ["private-argument"]
[mcp_servers.docs.env]
API_TOKEN = "private-token"
[mcp_servers.ignored]
command = "example"
enabled = false`)
	put(filepath.Join(home, ".claude.json"), `{"mcpServers":{"notes":{"command":"private-command","env":{"SECRET":"private-value"}},"disabled":{"disabled":true,"command":"skip"}}}`)
	dir := filepath.Join(agyRoot, "mcp", "search")
	put(filepath.Join(dir, "find.json"), "private schema")
	put(filepath.Join(dir, "index.txt"), "ignore")
	var pass ContextInventory
	read := func(agent string) *proto.ContextBreakdown {
		row := proto.Session{SessionID: "local", Agent: agent, Cwd: workspace}
		row.SetContextBreakdown(&proto.ContextBreakdown{Source: proto.ContextBreakdownEstimated, SystemAndRules: proto.Int(100)})
		pass.Add(&row, home, profiles[agent], tools, os.Stat)
		wire, err := json.Marshal(row.ContextBreakdown())
		if err != nil {
			t.Fatal(err)
		}
		for _, sensitive := range []string{"private", "SECRET", "API_TOKEN", "find.json", filepath.Base(home), filepath.Base(workspace)} {
			if strings.Contains(string(wire), sensitive) {
				t.Fatalf("%s leaked local metadata into the breakdown", agent)
			}
		}
		return row.ContextBreakdown()
	}
	codex := read("codex")
	if len(codex.RuleSources) != 2 || codex.RuleSources[0] != (proto.ContextRuleSource{Label: "AGENTS.md", EstimatedTokens: 2}) || len(codex.MCPServers) != 1 || codex.MCPServers[0] != (proto.ContextMCPServer{Name: "docs", ConfiguredOnly: true}) {
		t.Fatal(codex)
	}
	claude := read("claude")
	if len(claude.RuleSources) != 1 || claude.RuleSources[0].Label != "CLAUDE.md" || len(claude.MCPServers) != 1 || claude.MCPServers[0].Name != "notes" {
		t.Fatal(claude)
	}
	profile := t.TempDir()
	profiles["claude"] = profile
	put(filepath.Join(profile, ".claude.json"), `{"mcpServers":{"scoped":{"command":"example"}}}`)
	if got := read("claude").MCPServers; len(got) != 1 || got[0].Name != "scoped" {
		t.Fatal(got)
	}
	tools = []string{"Read", "mcp__mail__read", "mcp__mail__send"}
	if got := read("claude").MCPServers; len(got) != 1 || got[0].Name != "mail" || got[0].EagerTools != 2 {
		t.Fatal(got)
	}
	agy := read("agy")
	if len(agy.MCPServers) != 1 || agy.MCPServers[0] != (proto.ContextMCPServer{Name: "search", LazyTools: 1, EstimatedTokens: 2}) {
		t.Fatal(agy)
	}
	put(filepath.Join(dir, "next.json"), "{}")
	if got := read("agy"); !agy.Equal(got) {
		t.Fatalf("re-read same list pass: %+v", got)
	}
	pass = ContextInventory{}
	if got := read("agy"); got.MCPServers[0].LazyTools != 2 {
		t.Fatal(got)
	}
}
