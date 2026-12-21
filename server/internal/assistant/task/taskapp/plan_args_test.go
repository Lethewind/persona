package taskapp

import (
	"encoding/json"
	"strings"
	"testing"
)

type planIn struct {
	Tasks []struct {
		Title string `json:"title"`
		Role  string `json:"role"`
	} `json:"tasks"`
	Supervisor string `json:"supervisor"`
}

func TestDecodePlanTasksUnwrapsEncodedEntries(t *testing.T) {
	for name, args := range map[string]string{
		"object":         `{"tasks": [{"title": "A", "role": "worker"}], "supervisor": "s"}`,
		"encoded object": `{"tasks": ["{\"title\": \"A\", \"role\": \"worker\"}"], "supervisor": "s"}`,
		"encoded array":  `{"tasks": "[{\"title\": \"A\", \"role\": \"worker\"}]", "supervisor": "s"}`,
	} {
		t.Run(name, func(t *testing.T) {
			var in planIn
			if err := DecodePlanTasks(json.RawMessage(args), &in); err != nil {
				t.Fatal(err)
			}
			if len(in.Tasks) != 1 || in.Tasks[0].Title != "A" || in.Tasks[0].Role != "worker" || in.Supervisor != "s" {
				t.Fatalf("decoded %+v", in)
			}
		})
	}
}

func TestDecodePlanTasksNamesTheExpectedShape(t *testing.T) {
	for args, got := range map[string]string{
		`{"tasks": [{"title": "A"}, true]}`: "tasks[1] must be an object such as {\"title\"",
		`{"tasks": [null]}`:                 "got null",
		`{"tasks": [3]}`:                    "got a number",
		`{"tasks": ["write the docs"]}`:     "got a string",
		`{"tasks": [[{"title": "A"}]]}`:     "got an array",
	} {
		var in planIn
		err := DecodePlanTasks(json.RawMessage(args), &in)
		if err == nil || !strings.Contains(err.Error(), got) || !strings.Contains(err.Error(), "Nothing was planned") {
			t.Errorf("%s: err = %v, want %q", args, err, got)
		}
	}
	// Other decoding failures keep the decoder's own text behind the old prefix.
	var in planIn
	if err := DecodePlanTasks(json.RawMessage(`{"tasks": [{"title": 7}]}`), &in); err == nil || !strings.HasPrefix(err.Error(), "tasks: json: cannot unmarshal number") {
		t.Fatalf("type error = %v", err)
	}
	if err := DecodePlanTasks(json.RawMessage(`{"tasks": {"title": "A"}}`), &in); err == nil || !strings.HasPrefix(err.Error(), "tasks: ") {
		t.Fatalf("object tasks = %v", err)
	}
}
