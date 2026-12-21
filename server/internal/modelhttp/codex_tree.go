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
	key, value, ok := strings.Cut(raw, "=")
	if !ok {
		return errors.New("invalid model provider override")
	}
	// Let TOML parse quoted dotted keys, including provider names containing punctuation.
	var path map[string]any
	if err := toml.Unmarshal([]byte(key+"=0"), &path); err != nil {
		return errors.New("invalid model provider override")
	}
	var wrapped struct {
		Value any
	}
	if err := toml.Unmarshal([]byte("Value="+value), &wrapped); err != nil {
		wrapped.Value = value // Codex accepts unquoted strings in -c values.
	}
	current := config
	for {
		for name, entry := range path {
			if nested, ok := entry.(map[string]any); ok {
				next, _ := current[name].(map[string]any)
				if next == nil {
					next = map[string]any{}
					current[name] = next
				}
				current, path = next, nested
			} else {
				current[name] = wrapped.Value
				return nil
			}
			break
		}
	}
}
