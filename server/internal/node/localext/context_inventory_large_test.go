package localext

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestContextInventoryLargeClaudeConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude.json")
	config := `{"padding":"` + strings.Repeat("x", 256<<10) + `","mcpServers":{"notes":{"command":"example"}}}`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	var inventory ContextInventory
	got := inventory.configuredServers(path, dir)
	want := proto.ContextMCPServer{Name: "notes", ConfiguredOnly: true}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("configuredServers for %d-byte .claude.json = %+v, want [%+v]", len(config), got, want)
	}
}
