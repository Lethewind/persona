package projection

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestTaskGetReadsIdsAsCompactRows(t *testing.T) {
	get := func(args json.RawMessage) (string, error) {
		var a struct {
			ID   string `json:"id"`
			View string `json:"view"`
		}
		if err := json.Unmarshal(args, &a); err != nil || a.View != "" {
			t.Fatalf("get got %s", args)
		}
		if a.ID == "todo_gone" {
			return "", errors.New("todo not found")
		}
		return `{"task":{"id":"` + a.ID + `","title":"T","phase":"active","stage":"review","notes":"` + strings.Repeat("n", 3000) +
			`","supervision":{"supervisor":"conv-a","state":"review_pending","done_when":["Build"]},"delivery":{"state":"pr","gate":"merged"}},` +
			`"criteria":[{"criterion":"Build","state":"met","evidence":"long proof"}],"review":{"supervisor":"conv-a","here":true}}`, nil
	}
	out, err := TaskGet(json.RawMessage(`{"ids": ["todo_1", "todo_gone", "todo_1"]}`), get)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"tasks":[{"criteria":[{"criterion":"Build","state":"met"}],"delivery":"pr/merged","id":"todo_1","phase":"active",` +
		`"review":{"supervisor":"conv-a","here":true},"review_state":"review_pending","stage":"review","supervisor":"conv-a","title":"T"},` +
		`{"error":"todo not found","id":"todo_gone"}]}`
	if out != want {
		t.Fatalf("TaskGet ids =\n%s\nwant\n%s", out, want)
	}
	// One id goes to get unchanged; ids with id or view, an empty list or too many are refused.
	if out, err := TaskGet(json.RawMessage(`{"id": "todo_1"}`), func(args json.RawMessage) (string, error) { return string(args), nil }); err != nil || out != `{"id": "todo_1"}` {
		t.Fatalf("single id: %q %v", out, err)
	}
	many := `["` + strings.Repeat(`x", "`, TaskGetBatchMax) + `x"]`
	for _, args := range []string{`{"ids": ["a"], "id": "a"}`, `{"ids": ["a"], "view": "full"}`, `{"ids": []}`, `{"ids": ` + many + `}`, `{"ids": ["a"], "limit": 3}`} {
		if _, err := TaskGet(json.RawMessage(args), get); err == nil {
			t.Errorf("%s: want a refusal", args)
		}
	}
}
