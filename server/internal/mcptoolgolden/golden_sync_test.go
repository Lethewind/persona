package mcptoolgolden_test

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/mcptoolgolden"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestGoldenMCPToolsHaveValidPortableSchemas(t *testing.T) {
	dir := filepath.Join("..", "hub", mcptoolgolden.Dir)
	lists := []string{
		"assistant",
		"agent",
		"assistant_with_github",
		"assistant_with_imessage",
		"assistant_with_meetings",
		"publishing-reviews",
	}

	for _, list := range lists {
		t.Run(list, func(t *testing.T) {
			raw, err := mcptoolgolden.Load(dir, list)
			if err != nil {
				t.Fatalf("Load(%q): %v", list, err)
			}
			var tools []struct {
				Name        string          `json:"name"`
				InputSchema json.RawMessage `json:"input_schema"`
			}
			if err := json.Unmarshal(raw, &tools); err != nil {
				t.Fatalf("unmarshal %s: %v", list, err)
			}
			if len(tools) == 0 {
				t.Fatalf("%s golden list is empty", list)
			}
			for _, tool := range tools {
				if !json.Valid(tool.InputSchema) {
					t.Errorf("%s/%s: input_schema is not valid JSON", list, tool.Name)
					continue
				}
				if probs := toolschema.Problems(tool.InputSchema); len(probs) != 0 {
					t.Errorf("%s/%s: raw schema has toolschema.Problems: %v", list, tool.Name, probs)
				}
			}
		})
	}
}
