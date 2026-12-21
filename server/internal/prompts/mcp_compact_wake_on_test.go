package prompts

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// wakeOnSourceEnum is the wake_on.source enum of the first wake_on object found anywhere in a tool's input schema.
func wakeOnSourceEnum(t *testing.T, tool MCPTool) []any {
	t.Helper()
	var schema any
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("%s: schema: %v", tool.Name, err)
	}
	var find func(v any) []any
	find = func(v any) []any {
		switch v := v.(type) {
		case map[string]any:
			if w, ok := v["wake_on"].(map[string]any); ok {
				if props, ok := w["properties"].(map[string]any); ok {
					if src, ok := props["source"].(map[string]any); ok {
						if enum, ok := src["enum"].([]any); ok {
							return enum
						}
					}
				}
			}
			for _, child := range v {
				if enum := find(child); enum != nil {
					return enum
				}
			}
		case []any:
			for _, child := range v {
				if enum := find(child); enum != nil {
					return enum
				}
			}
		}
		return nil
	}
	enum := find(schema)
	if enum == nil {
		t.Fatalf("%s: no wake_on.source enum in its schema", tool.Name)
	}
	return enum
}

// The compact main-conversation (SOTA) surface must offer the same wake_on sources as the default schedule_followup
// schema; it once kept an older list (#29192). schedule_followup and schedule_routine have their own SOTA branch, and
// task_review has none, so SOTATool returns its default schema. The golden pins the SOTA rendering of the two
// branches and task_review's wake_on schema in every language.
func TestSOTAWakeOnSourcesMatchDefault(t *testing.T) {
	var out strings.Builder
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		want := wakeOnSourceEnum(t, mcpForLanguage(lang)["schedule_followup"])
		for _, name := range []string{"schedule_followup", "schedule_routine", "task_review"} {
			tool := SOTATool(name, lang)
			if got := wakeOnSourceEnum(t, tool); !reflect.DeepEqual(got, want) {
				t.Errorf("SOTA %s/%s wake_on.source enum = %v, want the default schedule_followup's %v", name, lang, got, want)
			}
			out.WriteString("[" + name + "/" + lang + "]\n")
			if name == "task_review" {
				enum, _ := json.Marshal(wakeOnSourceEnum(t, tool))
				out.WriteString("wake_on.source enum: " + string(enum) + "\n")
				continue
			}
			var schema bytes.Buffer
			if err := json.Indent(&schema, tool.InputSchema, "", "  "); err != nil {
				t.Fatal(err)
			}
			out.WriteString(tool.Description + "\n" + schema.String() + "\n")
		}
	}
	const path = "testdata/mcp_compact_wake_on.golden"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(out.String()), 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != string(want) {
		t.Fatal("SOTA wake_on golden differs; UPDATE_GOLDEN=1 and review the diff")
	}
}
