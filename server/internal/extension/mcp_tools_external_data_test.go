package extension

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// TestMCPToolExternalDataField pins contributes.mcp_tools[].external_data: a read or mixed tool may declare that what
// it returns is third-party content (the hub then taints the calling turn), the flag reaches the wire item, and a
// write-only tool, which returns no data, is refused.
func TestMCPToolExternalDataField(t *testing.T) {
	for _, access := range []string{wire.MCPToolAccessRead, wire.MCPToolAccessMixed} {
		raw := mcpToolsManifest(t, "example-notes", []map[string]any{mcpTool(func(it map[string]any) {
			it["access"] = access
			it["external_data"] = true
		})}, nil)
		m, err := Parse(raw)
		if err != nil {
			t.Fatalf("%s external_data: Parse: %v", access, err)
		}
		if tools := m.MCPTools(); len(tools) != 1 || !tools[0].ExternalData {
			t.Fatalf("%s external_data did not reach the wire item: %+v", access, tools)
		}
		if schemaErr := wire.ValidateJSON("Manifest", raw); schemaErr != nil {
			t.Fatalf("%s external_data must pass the manifest schema: %v", access, schemaErr)
		}
	}
	raw := mcpToolsManifest(t, "example-notes", []map[string]any{mcpTool(func(it map[string]any) {
		it["access"] = wire.MCPToolAccessWrite
		it["external_data"] = true
	})}, nil)
	if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), "external_data is for read and mixed tools") {
		t.Fatalf("write tool with external_data: Parse err = %v, want the read-and-mixed refusal", err)
	}
}
