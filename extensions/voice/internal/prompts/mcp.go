package prompts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"
)

// MCPTool is one MCP tool as the model sees it: what it is for and its arguments (with their descriptions).
type MCPTool struct {
	Name        string
	Description string
	InputSchema json.RawMessage // compact
}

// mcp/<scene>/<tool>.md: the description (one paragraph), an empty line, then the input schema in a ```json block.
// Rendered with the caller's Lang. An empty language uses the zh-Hans catalog.
var mcpTools = sync.OnceValue(func() map[string]MCPTool { return loadMCP("") })

var mcpEnglish = sync.OnceValue(func() map[string]MCPTool { return loadMCP("en") })

var mcpJapanese = sync.OnceValue(func() map[string]MCPTool { return loadMCP("ja") })

// MCPData carries the owner language, never request text or source content.
type MCPData struct {
	Lang                 string
	InheritSpawnDefaults bool
	CollaborationRoles   bool
	Sota                 bool
}

func mcpForLanguage(lang string) map[string]MCPTool {
	switch lang {
	case "", "zh-Hans":
		return mcpTools()
	case "ja":
		return mcpJapanese()
	default:
		return mcpEnglish()
	}
}

const schemaFence = "\n\n```json\n"

func loadMCP(lang string) map[string]MCPTool {
	out := map[string]MCPTool{}
	err := fs.WalkDir(files, "mcp", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := strings.TrimSuffix(path.Base(p), ".md")
		if _, dup := out[name]; dup {
			return fmt.Errorf("%s: tool %s defined twice", p, name)
		}
		tool, err := renderMCPTool(name, strings.TrimSuffix(p, ".md"), MCPData{Lang: lang})
		if err != nil {
			return err
		}
		out[name] = tool
		return nil
	})
	if err != nil {
		panic("prompts: " + err.Error())
	}
	return out
}

func renderMCPTool(name, p string, data MCPData) (MCPTool, error) {
	raw := render(p, data) + "\n"
	desc, rest, ok := strings.Cut(raw, schemaFence)
	schema, ok2 := strings.CutSuffix(rest, "\n```\n")
	if !ok || !ok2 || desc == "" {
		return MCPTool{}, fmt.Errorf("%s: want the description, an empty line and a ```json block with the input schema", p)
	}
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(schema)); err != nil {
		return MCPTool{}, fmt.Errorf("%s: input schema: %w", p, err)
	}
	return MCPTool{Name: name, Description: desc, InputSchema: b.Bytes()}, nil
}

// LookupTool returns the built-in MCP tool named name (mcp/<scene>/<name>.md), if it exists.
func LookupTool(name string, language ...string) (MCPTool, bool) {
	lang := ""
	if len(language) > 0 {
		lang = language[0]
	}
	t, ok := mcpForLanguage(lang)[name]
	if !ok {
		return MCPTool{}, false
	}
	t.InputSchema = bytes.Clone(t.InputSchema)
	return t, true
}

// Tool is the MCP tool named name (mcp/<scene>/<name>.md); an unknown name is a bug and panics.
func Tool(name string, language ...string) MCPTool {
	t, ok := LookupTool(name, language...)
	if !ok {
		panic("prompts: no MCP tool " + name)
	}
	return t
}
