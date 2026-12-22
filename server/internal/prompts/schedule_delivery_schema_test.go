package prompts

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestScheduleTagSchemas(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		for _, tool := range []MCPTool{Tool("schedule_followup", lang), Tool("schedule_routine", lang), SOTATool("schedule_routine", lang)} {
			var schema struct {
				Properties struct {
					Tags struct {
						Type     string
						MaxItems int
						Items    struct {
							Type      string
							MaxLength int
						}
					}
				}
			}
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			tags := schema.Properties.Tags
			if tags.Type != "array" || tags.MaxItems != 16 || tags.Items.Type != "string" || tags.Items.MaxLength != 64 {
				t.Errorf("%s/%s: tag constraints changed: %+v", tool.Name, lang, tags)
			}
		}
	}
}

// TestScheduleToolsExposeDeliveryAnchor pins the model-facing contract for the optional Feishu group
// delivery anchor (#25018, follow-up to #17139): the scheduling tool handlers already parse `delivery`,
// but the JSON schemas rendered from mcp/schedule/*.md must advertise it so the model can pass it.
func TestScheduleToolsExposeDeliveryAnchor(t *testing.T) {
	// schedule_routine supports passing an existing id to edit and clearing the anchor with
	// delivery: null (the same null-clear contract as its until/run_if fields); schedule_followup
	// creates a one-off and keeps the object-only contract.
	wantDeliveryType := map[string]any{
		"schedule_followup": "object",
		"schedule_routine":  []any{"object", "null"},
	}
	for _, name := range []string{"schedule_followup", "schedule_routine"} {
		tool := Tool(name)
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s: schema: %v", name, err)
		}
		if schema["type"] != "object" {
			t.Fatalf("%s: root type = %v, want object", name, schema["type"])
		}
		props, _ := schema["properties"].(map[string]any)
		delivery, ok := props["delivery"].(map[string]any)
		if !ok {
			t.Fatalf("%s: input schema does not expose delivery: %s", name, tool.InputSchema)
		}
		if !reflect.DeepEqual(delivery["type"], wantDeliveryType[name]) {
			t.Fatalf("%s: delivery type = %v, want %v", name, delivery["type"], wantDeliveryType[name])
		}
		if !reflect.DeepEqual(delivery["required"], []any{"channel", "chat_id"}) {
			t.Errorf("%s: delivery.required = %v, want only channel and chat_id", name, delivery["required"])
		}
		dprops, _ := delivery["properties"].(map[string]any)
		for _, field := range []string{"channel", "chat_id", "thread_id"} {
			prop, ok := dprops[field].(map[string]any)
			if !ok {
				t.Errorf("%s: delivery.properties missing %q", name, field)
				continue
			}
			if prop["type"] != "string" {
				t.Errorf("%s: delivery.%s type = %v, want string", name, field, prop["type"])
			}
		}
		channel, _ := dprops["channel"].(map[string]any)
		enum, _ := channel["enum"].([]any)
		if len(enum) != 1 || enum[0] != "feishu" {
			t.Errorf("%s: delivery.channel enum = %v, want [feishu]", name, channel["enum"])
		}
		for _, lang := range []string{"en", "ja", "zh-Hans"} {
			for _, variant := range []MCPTool{Tool(name, lang), SOTATool(name, lang)} {
				var got struct {
					Properties map[string]any
				}
				if err := json.Unmarshal(variant.InputSchema, &got); err != nil {
					t.Fatalf("%s/%s: schema: %v", name, lang, err)
				}
				d, _ := got.Properties["delivery"].(map[string]any)
				for _, field := range []string{"type", "required", "properties"} {
					if !reflect.DeepEqual(d[field], delivery[field]) {
						t.Errorf("%s/%s: delivery.%s differs from default: %v", name, lang, field, d[field])
					}
				}
			}
		}
	}
}
