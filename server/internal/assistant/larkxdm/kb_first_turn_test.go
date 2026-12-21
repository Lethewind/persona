package larkxdm

import (
	"slices"
	"testing"
)

// TestLarkFirstTurnReadCatalogExposesKBSearch is the visitor-topic counterpart of the owner
// catalog test: the first-turn persisted allowlist and its wire definitions must include the
// knowledge-base reads, and the reply tool must remain first.
func TestLarkFirstTurnReadCatalogExposesKBSearch(t *testing.T) {
	names := StartToolNames(true, nil)
	if len(names) == 0 || names[0] != ReplyTool {
		t.Fatalf("first-turn allowlist = %v, want %s first", names, ReplyTool)
	}
	for _, want := range []string{"kb_search", "kb_get", "kb_list"} {
		if !slices.Contains(names, want) {
			t.Errorf("first-turn Lark catalog omits %s: %v", want, names)
		}
	}
	tools := ReadOnlyProtoTools()
	byName := make(map[string]bool, len(tools))
	for _, tool := range tools {
		byName[tool.Name] = len(tool.InputSchema) > 0
	}
	for _, want := range []string{"kb_search", "kb_get", "kb_list"} {
		if hasSchema, ok := byName[want]; !ok || !hasSchema {
			t.Errorf("first-turn Lark tool %s missing wire definition/schema", want)
		}
	}
}
