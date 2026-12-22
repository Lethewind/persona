package reqbody

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// FoldIDAlias normalizes a deprecated top-level ID alias (such as todo_id -> id or id -> todo_id)
// before strict unknown-field decoding. When both keys are present (including case-insensitive
// matches for the canonical key), matching trimmed values fold to the canonical key and disagreeing
// values return an error. Empty, non-object, or malformed JSON passes through unchanged so the
// caller's decoder reports its normal error.
func FoldIDAlias(args json.RawMessage, canonical, alias string) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return args, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return args, nil
	}
	aliasRaw, hasAlias := top[alias]
	if !hasAlias {
		return args, nil
	}
	canonKey := ""
	if _, ok := top[canonical]; ok {
		canonKey = canonical
	} else {
		for k := range top {
			if k != alias && strings.EqualFold(k, canonical) {
				canonKey = k
				break
			}
		}
	}
	if canonKey != "" {
		if !idValuesEqual(top[canonKey], aliasRaw) {
			return nil, fmt.Errorf("%q and %q must match when both are provided", canonical, alias)
		}
		delete(top, alias)
		return json.Marshal(top)
	}
	top[canonical] = aliasRaw
	delete(top, alias)
	return json.Marshal(top)
}

func idValuesEqual(a, b json.RawMessage) bool {
	var sa, sb string
	if json.Unmarshal(a, &sa) == nil && json.Unmarshal(b, &sb) == nil {
		return strings.TrimSpace(sa) == strings.TrimSpace(sb)
	}
	return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
}

// DecodeTaskArgs strictly decodes task tool JSON arguments into input, rejecting unknown fields.
// When params is non-empty, decoding errors append "\nparams: <params>".
func DecodeTaskArgs(args json.RawMessage, input any, params string) error {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(input); err != nil {
		return FormatTaskArgsError("arguments", err, params)
	}
	return nil
}

// DecodeTaskArgsWithAlias folds alias into canonical before calling DecodeTaskArgs.
func DecodeTaskArgsWithAlias(args json.RawMessage, input any, canonical, alias, params string) error {
	norm, err := FoldIDAlias(args, canonical, alias)
	if err != nil {
		return FormatTaskArgsError("arguments", err, params)
	}
	return DecodeTaskArgs(norm, input, params)
}

// FormatTaskArgsError wraps a task tool argument decoding failure with prefix and an optional params hint.
func FormatTaskArgsError(prefix string, err error, params string) error {
	if params == "" {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	return fmt.Errorf("%s: %w\nparams: %s", prefix, err, params)
}

// taskListFilterKeys are the keys the model sends in place of task_list's filter (#36517).
var taskListFilterKeys = []string{"status", "state", "phase"}

// taskListFilterValues maps the status words sent under those keys onto the filter's values.
var taskListFilterValues = map[string]string{
	"open": "active", "in_progress": "active", "running": "active", "pending": "active", "todo": "active",
	"done": "closed", "completed": "closed", "complete": "closed", "finished": "closed", "cancelled": "closed",
	"waiting": "needs_you", "needs_user": "needs_you", "any": "all",
}

// DecodeTaskListArgs is DecodeTaskArgs for task_list: a status, state or phase key becomes filter, its common
// status words mapped onto the filter's values (open → active, done → closed, waiting → needs_you); a filter
// given as well must agree. filter's own values stay strict.
func DecodeTaskListArgs(args json.RawMessage, input any, params string) error {
	norm, err := foldTaskListFilter(args)
	if err != nil {
		return FormatTaskArgsError("arguments", err, params)
	}
	return DecodeTaskArgs(norm, input, params)
}

func foldTaskListFilter(args json.RawMessage) (json.RawMessage, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(args, &top) != nil {
		return args, nil
	}
	folded := false
	for _, key := range taskListFilterKeys {
		raw, ok := top[key]
		if !ok {
			continue
		}
		var word string
		if json.Unmarshal(raw, &word) != nil {
			continue // not a string: the strict decoder reports the unknown field
		}
		word = strings.ToLower(strings.TrimSpace(word))
		if v, ok := taskListFilterValues[word]; ok {
			word = v
		}
		value, _ := json.Marshal(word)
		if prev, ok := top["filter"]; ok && !bytes.Equal(prev, value) {
			return nil, fmt.Errorf("%q and filter disagree; send filter alone: active, needs_you, closed or all", key)
		}
		top["filter"] = value
		delete(top, key)
		folded = true
	}
	if !folded {
		return args, nil
	}
	return json.Marshal(top)
}

// TaskListPageError is task_list's refusal for a page it cannot read: code first, and for a filter outside the four
// values, the four values.
func TaskListPageError(code string, err error) error {
	if code == "invalid_task_filter" {
		return fmt.Errorf("%s: %w: filter takes active, needs_you, closed or all", code, err)
	}
	return fmt.Errorf("%s: %w", code, err)
}

// DecodeAgentReadArgs resolves the short names before checking the full argument set.
func DecodeAgentReadArgs(args json.RawMessage, input any) error {
	const params = "machine*, session_id*, turns, mode, include_tools, max_bytes, offset"
	norm, err := FoldIDAlias(args, "session_id", "id")
	if err != nil {
		return FormatTaskArgsError("agent_read", err, params)
	}
	return DecodeTaskArgsWithAlias(norm, input, "turns", "tail", params)
}
