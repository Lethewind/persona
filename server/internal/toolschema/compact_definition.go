package toolschema

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// guidances are the rendered language guidance texts by language: a catalog asks for the same one tool after tool.
var guidances sync.Map

func languageGuidance(lang string) string {
	if text, ok := guidances.Load(lang); ok {
		return text.(string)
	}
	text := prompts.MCPLanguageGuidance(lang)
	guidances.Store(lang, text)
	return text
}

// SOTADefinition renders the actual portable model declaration for the compact
// Assistant catalog. The same declaration is measured by the manager's settings report.
func SOTADefinition(tool proto.Tool, lang string) proto.Tool {
	tool.Description = strings.TrimSuffix(tool.Description, languageGuidance(lang))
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
	call := prompts.SOTATool("persona_tool_call", lang)
	return []proto.Tool{
		{Name: search.Name, Description: search.Description, InputSchema: Portable(search.InputSchema)},
		{Name: call.Name, Description: call.Description, InputSchema: Portable(call.InputSchema)},
	}
}
