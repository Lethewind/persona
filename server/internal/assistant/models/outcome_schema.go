package models

import "github.com/nwverse/persona/server/internal/ai"

// TodoOutcomeSchema constrains finished-task outcome extraction to strict JSON,
// matching taskOutcome in server/internal/assistant/todo_outcome.go.
func TodoOutcomeSchema() *ai.Schema {
	return ai.NewSchema("todo_outcome", []byte(`{
		"type":"object","additionalProperties":false,
		"properties":{
			"outcome":{"type":"string"},
			"links":{"type":"array","items":{"type":"string"}},
			"decisions":{"type":"array","items":{
				"type":"object","additionalProperties":false,
				"properties":{
					"question":{"type":"string"},
					"choice":{"type":"string"},
					"reason":{"type":"string"}
				},
				"required":["question","choice","reason"]
			}},
			"pitfalls":{"type":"array","items":{"type":"string"}}
		},
		"required":["outcome","links","decisions","pitfalls"]
	}`))
}
