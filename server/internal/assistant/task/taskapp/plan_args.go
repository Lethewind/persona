package taskapp

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// planTaskShape is the smallest task_plan task the refusal can show: the schema's required keys.
const planTaskShape = `{"title": "…", "prompt": "…", "role": "worker", "readonly": false, "user_requested": true, "why": "…"}`

// DecodePlanTasks decodes task_plan arguments into input (#36516). A tasks entry that is a JSON-encoded object
// string, or a tasks value that is a JSON-encoded array string, is decoded as what it encodes: the model meant
// it. Any other entry that is not an object is refused with its position, the expected shape and what came
// instead. Every other decoding failure keeps the "tasks: <decoder error>" text.
func DecodePlanTasks(args json.RawMessage, input any) error {
	norm, err := normalizePlanTasks(args)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(norm, input); err != nil {
		return fmt.Errorf("tasks: %v", err)
	}
	return nil
}

func normalizePlanTasks(args json.RawMessage) (json.RawMessage, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(args, &top) != nil {
		return args, nil // not an object: the decoder reports it
	}
	raw, ok := top["tasks"]
	if !ok {
		return args, nil
	}
	if inner, ok := encodedJSON(raw, '['); ok {
		raw = inner
	}
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return args, nil // not an array: the decoder reports it
	}
	for i, entry := range entries {
		entry = bytes.TrimSpace(entry)
		if inner, ok := encodedJSON(entry, '{'); ok {
			entries[i] = inner
			continue
		}
		if len(entry) > 0 && entry[0] == '{' {
			continue
		}
		return nil, fmt.Errorf("tasks[%d] must be an object such as %s; got %s. Nothing was planned", i, planTaskShape, jsonKind(entry))
	}
	tasks, err := json.Marshal(entries)
	if err != nil {
		return args, nil
	}
	top["tasks"] = tasks
	norm, err := json.Marshal(top)
	if err != nil {
		return args, nil
	}
	return norm, nil
}

// encodedJSON is the JSON value a JSON string encodes, when that value starts with open and is valid.
func encodedJSON(raw json.RawMessage, open byte) (json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return nil, false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return nil, false
	}
	inner := bytes.TrimSpace([]byte(s))
	if len(inner) == 0 || inner[0] != open || !json.Valid(inner) {
		return nil, false
	}
	return json.RawMessage(inner), true
}

// jsonKind names the kind of JSON value raw is, for a refusal.
func jsonKind(raw json.RawMessage) string {
	switch {
	case len(raw) == 0:
		return "nothing"
	case raw[0] == 'n':
		return "null"
	case raw[0] == 't' || raw[0] == 'f':
		return "a boolean"
	case raw[0] == '"':
		return "a string"
	case raw[0] == '[':
		return "an array"
	default:
		return "a number"
	}
}
