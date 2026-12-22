package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

// packagedManifest strips source-only manifest fields (tags, replaces, icon) and validates
// top-level JSON structure before exposing the embedded manifest to Persona Hub.
func packagedManifest(raw []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		panic("invalid embedded extension manifest: expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			panic(fmt.Errorf("invalid embedded extension manifest: %w", err))
		}
		key, ok := tok.(string)
		if !ok {
			panic("invalid embedded extension manifest: expected field name")
		}
		if _, exists := fields[key]; exists {
			panic(fmt.Errorf("invalid embedded extension manifest: duplicate field %q", key))
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			panic(fmt.Errorf("invalid embedded extension manifest: %w", err))
		}
		fields[key] = val
	}
	if tok, err = dec.Token(); err != nil || tok != json.Delim('}') {
		panic("invalid embedded extension manifest: expected object end")
	}
	if _, err := dec.Token(); err != io.EOF {
		panic("invalid embedded extension manifest: trailing JSON data")
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic(fmt.Errorf("cannot encode embedded extension manifest: %w", err))
	}
	return out
}
