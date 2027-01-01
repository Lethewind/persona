// Package toolschema keeps MCP tool input schemas within what every model API Persona's agents use accepts. Gemini
// checks each function declaration more strictly than Claude or Codex: one tool with an empty string in an enum
// ("enum": ["", "recent", "role"]) or a required field missing from that node's properties (such as a oneOf/anyOf
// branch referencing sibling properties) makes every request of the session fail with HTTP 400 / INVALID_ARGUMENT, so
// a Gemini session with Persona's MCP tools cannot call its model at all. Problems names what a schema must not
// contain (the tool tests assert none); Portable removes it from a schema on its way out (internal/mcpserver), so a
// tool an extension or older hub declares this way still cannot take a Gemini session down.
package toolschema

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"sort"
	"sync"
)

// Problems lists the places in schema a Gemini function declaration rejects:
//   - an empty enum, or an enum containing an empty string;
//   - a required field not defined in that schema node's own properties.
//
// A schema that is not JSON is one problem. (A boolean enum such as task_review's ready: [true] is left alone.)
func Problems(schema json.RawMessage) []string {
	if len(schema) == 0 {
		return nil
	}
	v, err := decodeSchema(schema)
	if err != nil {
		return []string{"not JSON: " + err.Error()}
	}
	return schemaProblems(v)
}

// Portable returns schema without what Problems names: empty strings leave an enum (and an enum left empty is dropped),
// undefined keys leave required lists, and incompatible combinators lose the affected constraint. A standalone
// oneOf with weakened branches can become anyOf so a usable input stays usable when it matches an extra branch.
// A schema with nothing to change, or that is not JSON, comes back byte-for-byte as it was.
func Portable(schema json.RawMessage) json.RawMessage {
	digest := sha256.Sum256(schema)
	if cleanSchemas.has(digest) {
		return schema
	}
	v, err := decodeSchema(schema)
	if err != nil || len(schemaProblems(v)) == 0 {
		cleanSchemas.add(digest)
		return schema
	}
	fixSchema(v)
	b, err := json.Marshal(v)
	if err != nil {
		return schema
	}
	return b
}

// cleanSchemas are the schemas Portable found nothing to change in, by the SHA-256 of their bytes: every tools/list and
// meta-tool call brings the whole directory again, nearly all of it clean.
var cleanSchemas digestSet

// cleanSchemasMost bounds the kept digests, all dropped once it is reached.
const cleanSchemasMost = 1024

type digestSet struct {
	mu sync.Mutex
	m  map[[sha256.Size]byte]struct{}
}

func (s *digestSet) has(digest [sha256.Size]byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.m[digest]
	return ok
}

func (s *digestSet) add(digest [sha256.Size]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil || len(s.m) >= cleanSchemasMost {
		s.m = make(map[[sha256.Size]byte]struct{})
	}
	s.m[digest] = struct{}{}
}

func decodeSchema(schema json.RawMessage) (any, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(schema))
	dec.UseNumber() // annotations and constraints can hold integers beyond float64 precision
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if len(bytes.Trim(schema[dec.InputOffset():], " \t\r\n")) != 0 {
		return nil, errors.New("trailing data after schema")
	}
	return v, nil
}

func schemaProblems(v any) []string {
	var out []string
	walkSchema(v, "", &out)
	return out
}

func walkSchema(v any, path string, out *[]string) {
	switch n := v.(type) {
	case map[string]any:
		props, _ := n["properties"].(map[string]any)
		for _, k := range sortedKeys(n) {
			switch k {
			case "enum":
				if list, ok := n[k].([]any); ok {
					if len(list) == 0 {
						*out = append(*out, path+".enum is empty")
					}
					for i, e := range list {
						if s, ok := e.(string); ok && s == "" {
							*out = append(*out, fmt.Sprintf("%s.enum[%d] is an empty string", path, i))
						}
					}
					continue
				}
			case "required":
				if list, ok := n[k].([]any); ok {
					for i, e := range list {
						if name, ok := e.(string); ok {
							if _, defined := props[name]; !defined {
								*out = append(*out, fmt.Sprintf("%s.required[%d] %q is not defined in properties", path, i, name))
							}
						}
					}
					continue
				}
			}
			for suffix, child := range childSchemas(k, n[k]) {
				walkSchema(child, path+suffix, out)
			}
		}
	case []any:
		for i, e := range n {
			walkSchema(e, fmt.Sprintf("%s[%d]", path, i), out)
		}
	}
}

func hasUndefinedRequired(v any) bool {
	switch n := v.(type) {
	case map[string]any:
		props, _ := n["properties"].(map[string]any)
		if list, ok := n["required"].([]any); ok {
			for _, e := range list {
				if name, ok := e.(string); ok {
					if _, defined := props[name]; !defined {
						return true
					}
				}
			}
		}
		for k, child := range n {
			for sub := range sameInstanceSchemas(k, child) {
				if hasUndefinedRequired(sub) {
					return true
				}
			}
		}
	case []any:
		for _, e := range n {
			if hasUndefinedRequired(e) {
				return true
			}
		}
	}
	return false
}

// sameInstanceSchemas visits only combinator subschemas that validate the enclosing object instance itself,
// excluding child-value schemas (properties, items, additionalProperties, etc.) and reusable $defs.
func sameInstanceSchemas(keyword string, value any) iter.Seq[any] {
	return func(yield func(any) bool) {
		switch keyword {
		case "dependentSchemas", "dependencies":
			m, _ := value.(map[string]any)
			for _, name := range sortedKeys(m) {
				if !yield(m[name]) {
					return
				}
			}
		case "allOf", "anyOf", "oneOf", "not", "if", "then", "else":
			yield(value)
		}
	}
}

// childSchemas visits schema-bearing keywords, including the older forms of items and dependencies.
// Values in default, const, examples and other annotations are instance data.
func childSchemas(keyword string, value any) iter.Seq2[string, any] {
	return func(yield func(string, any) bool) {
		switch keyword {
		case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies":
			m, _ := value.(map[string]any)
			for _, name := range sortedKeys(m) {
				if !yield("."+keyword+"."+name, m[name]) {
					return
				}
			}
		case "items", "prefixItems", "additionalItems", "unevaluatedItems", "contains", "additionalProperties",
			"unevaluatedProperties", "propertyNames", "allOf", "anyOf", "oneOf", "not", "if", "then", "else", "contentSchema":
			yield("."+keyword, value)
		}
	}
}

func fixSchema(v any) {
	switch n := v.(type) {
	case map[string]any:
		props, _ := n["properties"].(map[string]any)
		var brokenAnyOf, fallbackOneOf []any
		if list, ok := n["oneOf"].([]any); ok && slices.ContainsFunc(list, hasUndefinedRequired) {
			delete(n, "oneOf")
			if len(props) == 0 {
				fallbackOneOf = list
			}
		}
		if len(props) > 0 {
			for _, comb := range []string{"anyOf", "allOf"} {
				if list, ok := n[comb].([]any); ok && slices.ContainsFunc(list, hasUndefinedRequired) {
					delete(n, comb)
				}
			}
		} else if list, ok := n["anyOf"].([]any); ok && slices.ContainsFunc(list, hasUndefinedRequired) {
			delete(n, "anyOf")
			brokenAnyOf = list
		}
		if notSub, ok := n["not"]; ok && hasUndefinedRequired(notSub) {
			delete(n, "not")
		}
		if ifSub, ok := n["if"]; ok && hasUndefinedRequired(ifSub) {
			delete(n, "if")
			delete(n, "then")
			delete(n, "else")
		} else {
			droppedOutcome := false
			if thenSub, ok := n["then"]; ok && hasUndefinedRequired(thenSub) {
				delete(n, "then")
				droppedOutcome = true
			}
			if elseSub, ok := n["else"]; ok && hasUndefinedRequired(elseSub) {
				delete(n, "else")
				droppedOutcome = true
			}
			if droppedOutcome {
				_, hasThen := n["then"]
				_, hasElse := n["else"]
				if !hasThen && !hasElse {
					delete(n, "if")
				}
			}
		}
		for _, depKey := range []string{"dependentSchemas", "dependencies"} {
			if deps, ok := n[depKey].(map[string]any); ok {
				for propName, sub := range deps {
					if hasUndefinedRequired(sub) {
						delete(deps, propName)
					}
				}
				if len(deps) == 0 {
					delete(n, depKey)
				}
			}
		}
		if list, ok := n["enum"].([]any); ok {
			kept := slices.DeleteFunc(slices.Clone(list), func(e any) bool { s, ok := e.(string); return ok && s == "" })
			if len(kept) == 0 {
				delete(n, "enum")
			} else {
				n["enum"] = kept
			}
		}
		if list, ok := n["required"].([]any); ok {
			kept := slices.DeleteFunc(slices.Clone(list), func(e any) bool {
				name, ok := e.(string)
				if !ok {
					return false
				}
				_, defined := props[name]
				return !defined
			})
			if len(kept) == 0 {
				delete(n, "required")
			} else {
				n["required"] = kept
			}
		}
		for k, child := range n {
			for _, sub := range childSchemas(k, child) {
				fixSchema(sub)
			}
		}
		if len(brokenAnyOf) > 0 {
			fixSchema(brokenAnyOf)
			// An empty branch already matches every input, so the inclusive constraint can be omitted.
			if !slices.ContainsFunc(brokenAnyOf, matchesEverything) {
				n["anyOf"] = brokenAnyOf
			}
		}
		if len(fallbackOneOf) > 0 {
			if _, exists := n["anyOf"]; !exists {
				fixSchema(fallbackOneOf)
				if !slices.ContainsFunc(fallbackOneOf, matchesEverything) {
					n["anyOf"] = fallbackOneOf
				}
			}
		}
	case []any:
		for _, e := range n {
			fixSchema(e)
		}
	}
}

func matchesEverything(v any) bool {
	if schema, ok := v.(map[string]any); ok {
		return len(schema) == 0
	}
	valid, _ := v.(bool)
	return valid
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
