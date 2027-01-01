package toolschema

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// realTools are the built-in tools as they are declared in lang.
func realTools(lang string) []proto.Tool {
	var tools []proto.Tool
	for _, name := range prompts.ToolNames() {
		tool := prompts.Tool(name, lang)
		tools = append(tools, proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	return tools
}

// distinctSchemas are 2048 variants of schema. Taken in turn, each comes back only after 2047 others.
func distinctSchemas(schema json.RawMessage) []json.RawMessage {
	out := make([]json.RawMessage, 2048)
	for i := range out {
		out[i] = fmt.Appendf(nil, `{"title":"%d",%s`, i, schema[1:])
	}
	return out
}

// One operation is one schema.
func BenchmarkPortable(b *testing.B) {
	for _, bench := range []struct {
		name    string
		schemas []json.RawMessage
	}{
		{"large", []json.RawMessage{prompts.Tool("task_review", "en").InputSchema}},
		{"needs_fixing", []json.RawMessage{json.RawMessage(linkWithOneOf)}},
		{"distinct", distinctSchemas(prompts.Tool("task_get", "en").InputSchema)},
		{"distinct_small", distinctSchemas(json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`))},
	} {
		b.Run(bench.name, func(b *testing.B) {
			for _, schema := range bench.schemas {
				Portable(schema)
			}
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				Portable(bench.schemas[i%len(bench.schemas)])
			}
		})
	}
}

// One operation is every built-in tool.
func BenchmarkPortableCatalog(b *testing.B) {
	tools := realTools("en")
	catalog := func() {
		for _, tool := range tools {
			Portable(tool.InputSchema)
		}
	}
	b.Run("serial", func(b *testing.B) {
		catalog()
		b.ReportAllocs()
		for b.Loop() {
			catalog()
		}
	})
	b.Run("parallel", func(b *testing.B) {
		catalog()
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				catalog()
			}
		})
	})
}

// One operation is every built-in tool.
func BenchmarkSOTADefinitionCatalog(b *testing.B) {
	tools := realTools("en")
	catalog := func() {
		for _, tool := range tools {
			SOTADefinition(tool, "en")
		}
	}
	catalog()
	b.ReportAllocs()
	for b.Loop() {
		catalog()
	}
}
