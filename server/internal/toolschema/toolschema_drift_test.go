package toolschema_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestAllPromptToolsHaveNoRawSchemaProblems(t *testing.T) {
	langs := []string{"en", "zh-Hans", "ja"}
	names := prompts.ToolNames()
	if len(names) == 0 {
		t.Fatal("prompts.ToolNames() returned no tools")
	}

	for _, lang := range langs {
		for _, name := range names {
			tool := prompts.Tool(name, lang)
			if probs := toolschema.Problems(tool.InputSchema); len(probs) != 0 {
				t.Errorf("prompts.Tool(%q, %q) raw schema problems: %v", name, lang, probs)
			}
			fp1 := toolschema.Fingerprint(tool.InputSchema)
			fp2 := toolschema.Fingerprint(tool.InputSchema)
			if fp1 == "" || fp1 != fp2 {
				t.Errorf("prompts.Tool(%q, %q) non-deterministic or empty fingerprint: %q vs %q", name, lang, fp1, fp2)
			}

			sotaTool := prompts.SOTATool(name, lang)
			if probs := toolschema.Problems(sotaTool.InputSchema); len(probs) != 0 {
				t.Errorf("prompts.SOTATool(%q, %q) raw schema problems: %v", name, lang, probs)
			}

			sotaDef := toolschema.SOTADefinition(proto.Tool{
				Name:        tool.Name,
				Description: tool.Description,
				InputSchema: tool.InputSchema,
			}, lang)
			if probs := toolschema.Problems(sotaDef.InputSchema); len(probs) != 0 {
				t.Errorf("SOTADefinition(%q, %q) schema problems: %v", name, lang, probs)
			}
			if fp := toolschema.Fingerprint(sotaDef.InputSchema); fp == "" {
				t.Errorf("SOTADefinition(%q, %q) empty fingerprint", name, lang)
			}
		}

		for _, meta := range toolschema.SOTAMetaDefinitions(lang) {
			if probs := toolschema.Problems(meta.InputSchema); len(probs) != 0 {
				t.Errorf("SOTAMetaDefinitions(%q)[%q] schema problems: %v", lang, meta.Name, probs)
			}
			fp1 := toolschema.Fingerprint(meta.InputSchema)
			fp2 := toolschema.Fingerprint(meta.InputSchema)
			if fp1 == "" || fp1 != fp2 {
				t.Errorf("SOTAMetaDefinitions(%q)[%q] fingerprint = %q / %q", lang, meta.Name, fp1, fp2)
			}
		}
	}
}
