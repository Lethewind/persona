package hooks

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// FileRuleScope is the permission rule content for a file tool's call: its
// file's directory and below ("//abs/dir/**"), or "" for another tool or a path
// that is not absolute.
func FileRuleScope(name string, input json.RawMessage) string {
	switch name {
	case "Read", "Edit", "Write", "MultiEdit", "NotebookEdit":
	default:
		return ""
	}
	var a struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	}
	_ = json.Unmarshal(input, &a)
	p := a.FilePath
	if p == "" {
		p = a.NotebookPath
	}
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	dir := filepath.ToSlash(filepath.Dir(p))
	if !strings.HasPrefix(dir, "/") {
		dir = "/" + dir // a Windows drive path
	}
	return "/" + strings.TrimSuffix(dir, "/") + "/**"
}

// stringField reads a JSON object field as a string when it is one. The tool
// summary only ever displays string arguments.
func stringField(fields map[string]json.RawMessage, key string) string {
	raw, ok := fields[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// ToolSummary returns the short, credential-redacted summary shown on a
// permission card for a tool call.
func ToolSummary(name string, input json.RawMessage) string {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(input, &fields)
	pick := func(keys ...string) string {
		for _, k := range keys {
			if s := stringField(fields, k); s != "" {
				return s
			}
		}
		return ""
	}
	switch name {
	case "Bash":
		return pick("command")
	case "Edit", "Write", "Read", "MultiEdit", "NotebookEdit":
		return pick("file_path", "notebook_path")
	case "WebFetch":
		return pick("url")
	case "WebSearch":
		return pick("query")
	}
	if s := pick("description", "command", "path", "url", "query", "prompt"); s != "" {
		return s
	}
	// The summary is a push's body, shown on the lock screen: never an argument
	// named like a credential (#4734).
	if s := proto.ArgGist(input); s != "" {
		return Snippet(s, 200)
	}
	if s := proto.RedactArgs(input); s != "" && s != "{}" && s != "null" {
		return Snippet(s, 200)
	}
	return name
}
