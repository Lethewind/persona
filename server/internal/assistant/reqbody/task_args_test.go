package reqbody

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestFoldIDAlias(t *testing.T) {
	t.Run("folds alias when canonical absent", func(t *testing.T) {
		norm, err := FoldIDAlias(json.RawMessage(`{"todo_id":"todo_123","view":"full"}`), "id", "todo_id")
		if err != nil {
			t.Fatalf("FoldIDAlias: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(norm, &got); err != nil {
			t.Fatalf("unmarshal normalized: %v", err)
		}
		if got["id"] != "todo_123" || got["view"] != "full" {
			t.Fatalf("unexpected normalized map: %+v", got)
		}
		if _, exists := got["todo_id"]; exists {
			t.Fatalf("alias key must be removed: %+v", got)
		}
	})

	t.Run("folds reverse alias for task_review", func(t *testing.T) {
		norm, err := FoldIDAlias(json.RawMessage(`{"id":"todo_rev","verdict":"accepted"}`), "todo_id", "id")
		if err != nil {
			t.Fatalf("FoldIDAlias: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(norm, &got); err != nil {
			t.Fatalf("unmarshal normalized: %v", err)
		}
		if got["todo_id"] != "todo_rev" || got["verdict"] != "accepted" {
			t.Fatalf("unexpected normalized map: %+v", got)
		}
		if _, exists := got["id"]; exists {
			t.Fatalf("alias key must be removed: %+v", got)
		}
	})

	t.Run("accepts matching canonical and alias values with whitespace", func(t *testing.T) {
		for _, tc := range []struct {
			raw, canon, alias, want string
		}{
			{`{"id":"todo_1","todo_id":"todo_1"}`, "id", "todo_id", "todo_1"},
			{`{"id":" todo_1 ","todo_id":"todo_1"}`, "id", "todo_id", " todo_1 "},
			{`{"ID":"todo_1","todo_id":"todo_1"}`, "id", "todo_id", "todo_1"},
			{`{"todo_id":"todo_2","id":" todo_2 "}`, "todo_id", "id", "todo_2"},
		} {
			norm, err := FoldIDAlias(json.RawMessage(tc.raw), tc.canon, tc.alias)
			if err != nil {
				t.Fatalf("%s: unexpected error: %v", tc.raw, err)
			}
			var got map[string]any
			if err := json.Unmarshal(norm, &got); err != nil {
				t.Fatalf("%s: unmarshal: %v", tc.raw, err)
			}
			if _, exists := got[tc.alias]; exists {
				t.Fatalf("%s: alias key remained: %+v", tc.raw, got)
			}
			matched := false
			for k, v := range got {
				if strings.EqualFold(k, tc.canon) && v == tc.want {
					matched = true
				}
			}
			if !matched {
				t.Fatalf("%s: canonical %q=%q not found in %+v", tc.raw, tc.canon, tc.want, got)
			}
		}
	})

	t.Run("rejects disagreeing canonical and alias values", func(t *testing.T) {
		for _, tc := range []struct {
			raw, canon, alias string
		}{
			{`{"id":"todo_1","todo_id":"todo_2"}`, "id", "todo_id"},
			{`{"id":"","todo_id":"todo_2"}`, "id", "todo_id"},
			{`{"id":null,"todo_id":"todo_2"}`, "id", "todo_id"},
			{`{"ID":"todo_1","todo_id":"todo_2"}`, "id", "todo_id"},
			{`{"todo_id":"todo_1","id":"todo_2"}`, "todo_id", "id"},
		} {
			if _, err := FoldIDAlias(json.RawMessage(tc.raw), tc.canon, tc.alias); err == nil {
				t.Errorf("%s: expected conflict error, got nil", tc.raw)
			} else if !strings.Contains(err.Error(), "must match") {
				t.Errorf("%s: unexpected error text: %v", tc.raw, err)
			}
		}
	})

	t.Run("passes through non-object, empty, malformed, and alias-free JSON", func(t *testing.T) {
		for _, raw := range []string{``, `[]`, `"x"`, `{bad`, `{"id":"todo_1"}`} {
			norm, err := FoldIDAlias(json.RawMessage(raw), "id", "todo_id")
			if err != nil {
				t.Fatalf("%q: unexpected error: %v", raw, err)
			}
			if string(norm) != raw {
				t.Fatalf("%q: mutated to %q", raw, string(norm))
			}
		}
	})
}

func TestDecodeTaskArgsWithAliasAndParamsHint(t *testing.T) {
	type input struct {
		ID   string `json:"id"`
		View string `json:"view"`
	}
	var got input
	if err := DecodeTaskArgsWithAlias(json.RawMessage(`{"todo_id":"todo_9","view":"summary"}`), &got, "id", "todo_id", "id*, view"); err != nil {
		t.Fatalf("DecodeTaskArgsWithAlias: %v", err)
	}
	if got.ID != "todo_9" || got.View != "summary" {
		t.Fatalf("unexpected decoded value: %+v", got)
	}

	var conflict input
	err := DecodeTaskArgsWithAlias(json.RawMessage(`{"id":"todo_1","todo_id":"todo_2"}`), &conflict, "id", "todo_id", "id*, view")
	if err == nil || !strings.HasPrefix(err.Error(), "arguments: ") || !strings.Contains(err.Error(), "params: id*, view") {
		t.Fatalf("conflict error = %v, want arguments prefix and params hint", err)
	}

	var unknown input
	err = DecodeTaskArgsWithAlias(json.RawMessage(`{"todo_id":"todo_1","bogus":true}`), &unknown, "id", "todo_id", "id*, view")
	if err == nil || !strings.Contains(err.Error(), `unknown field "bogus"`) || !strings.Contains(err.Error(), "\nparams: id*, view") {
		t.Fatalf("unknown field error = %v, want unknown field and params hint", err)
	}
}

func TestDecodeTaskListArgsFoldsStatusIntoFilter(t *testing.T) {
	type listIn struct {
		Filter string `json:"filter"`
		Query  string `json:"query"`
	}
	for args, want := range map[string]string{
		`{"status": "open"}`:                       "active",
		`{"state": "done", "query": "x"}`:          "closed",
		`{"phase": "waiting"}`:                     "needs_you",
		`{"status": "closed", "filter": "closed"}`: "closed",
		`{"filter": "all"}`:                        "all",
		`{"status": "mystery"}`:                    "mystery", // left for the page reader to refuse with the four values
	} {
		var in listIn
		if err := DecodeTaskListArgs(json.RawMessage(args), &in, "filter, query"); err != nil || in.Filter != want {
			t.Errorf("%s: filter %q err %v, want %q", args, in.Filter, err, want)
		}
	}
	var in listIn
	if err := DecodeTaskListArgs(json.RawMessage(`{"status": "done", "filter": "active"}`), &in, "filter, query"); err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("disagreeing keys: %v", err)
	}
	if err := DecodeTaskListArgs(json.RawMessage(`{"filter": "active", "owner": "me"}`), &in, "filter, query"); err == nil || !strings.Contains(err.Error(), "params: filter, query") {
		t.Fatalf("unknown field: %v", err)
	}
	if err := TaskListPageError("invalid_task_filter", errors.New("Bad Request")); !strings.Contains(err.Error(), "active, needs_you, closed or all") || !strings.HasPrefix(err.Error(), "invalid_task_filter: ") {
		t.Fatalf("filter refusal: %v", err)
	}
}

func TestAgentReadAliases(t *testing.T) {
	var in struct {
		Session string `json:"session_id"`
		Turns   int    `json:"turns"`
	}
	if err := DecodeAgentReadArgs(json.RawMessage(`{"id":"agent-project","tail":4}`), &in); err != nil || in.Session != "agent-project" || in.Turns != 4 {
		t.Fatalf("agent_read %+v: %v", in, err)
	}
	for key, value := range map[string]any{"session_id": "other", "turns": 2, "typo": true} {
		raw, _ := json.Marshal(map[string]any{"id": "agent-project", "tail": 4, key: value})
		if err := DecodeAgentReadArgs(raw, &in); err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "session_id*") {
			t.Fatalf("%s: %v", key, err)
		}
	}
}
