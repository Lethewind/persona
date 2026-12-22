package modelhttp

import (
	"errors"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// CodexConfigTree is the open-shaped Codex configuration document: provider
// tables and dotted -c overrides are arbitrary TOML, so the tree stays dynamic.
// It is a named map so execution-domain packages can carry the document without
// spelling an untyped map payload themselves; the dynamic-tree rule lives here,
// in the configuration library that already owns Codex config resolution.
type CodexConfigTree map[string]any

// Tree returns the named nested table for key, or nil when absent/not a table.
func (t CodexConfigTree) Tree(key string) CodexConfigTree {
	next, _ := t[key].(map[string]any)
	return CodexConfigTree(next)
}

// SetDottedOverride applies one `-c key=value` override into the tree, parsing
// dotted keys as TOML paths so provider names containing punctuation work.
func SetDottedOverride(config CodexConfigTree, raw string) error {
	if config == nil {
		return errors.New("invalid model provider override")
	}
	key, value, ok := strings.Cut(raw, "=")
	if !ok || strings.ContainsAny(key, "\r\n") {
		return errors.New("invalid model provider override")
	}
	// Let TOML parse quoted dotted keys, including provider names containing punctuation.
	var path map[string]any
	if err := toml.Unmarshal([]byte(key+"=0"), &path); err != nil {
		return errors.New("invalid model provider override")
	}
	keys := make([]string, 0, 4)
	for {
		if len(path) != 1 {
			return errors.New("invalid model provider override")
		}
		var name string
		var entry any
		for k, v := range path {
			name, entry = k, v
		}
		keys = append(keys, name)
		nested, ok := entry.(map[string]any)
		if !ok {
			break
		}
		path = nested
	}
	var wrapped struct {
		Value any
	}
	if err := toml.Unmarshal([]byte("Value="+value), &wrapped); err != nil {
		wrapped.Value = value // Codex accepts unquoted strings in -c values.
	}
	current := map[string]any(config)
	for _, name := range keys[:len(keys)-1] {
		next, _ := current[name].(map[string]any)
		if next == nil {
			next = map[string]any{}
			current[name] = next
		}
		current = next
	}
	current[keys[len(keys)-1]] = wrapped.Value
	return nil
}
