package toolschema

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// SOTADefinition renders the actual portable model declaration for the compact
// Assistant catalog. The same declaration is measured by the manager's settings report.
func SOTADefinition(tool proto.Tool, lang string) proto.Tool {
	tool.Description = strings.TrimSuffix(tool.Description, prompts.MCPLanguageGuidance(lang))
	if len(tool.InputSchema) == 0 {
		tool.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	tool.InputSchema = Portable(tool.InputSchema)
	if tool.Name == "phone_clipboard_set" {
		tool.InputSchema, tool.Description = ClipboardFileDefinition(tool.InputSchema, tool.Description)
	}
	return tool
}

// SOTAMetaDefinitions returns the protocol-level definitions in wire order.
func SOTAMetaDefinitions(lang string) []proto.Tool {
	search := prompts.SOTATool("persona_tools_search", lang)
	call := prompts.Tool("persona_tool_call")
	return []proto.Tool{
		{Name: search.Name, Description: search.Description, InputSchema: Portable(search.InputSchema)},
		{Name: call.Name, Description: call.Description, InputSchema: Portable(call.InputSchema)},
	}
}
