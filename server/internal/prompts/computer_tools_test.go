package prompts

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestMCPComputerToolsVisualDiffAndZoomSchema(t *testing.T) {
	for _, lang := range []string{"", "en", "zh-Hans", "ja"} {
		st := Tool("computer_state", lang)
		for _, want := range []string{"diff: true", "zoom_region", "dirty_rect"} {
			if !strings.Contains(st.Description, want) {
				t.Errorf("computer_state/%s description missing %q", lang, want)
			}
		}
		var stSchema struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Type       string   `json:"type"`
				Required   []string `json:"required"`
				Properties map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(st.InputSchema, &stSchema); err != nil {
			t.Fatalf("computer_state/%s schema: %v", lang, err)
		}
		if stSchema.Properties["diff"].Type != "boolean" || slices.Contains(stSchema.Required, "diff") {
			t.Errorf("computer_state/%s diff must be optional boolean", lang)
		}
		zr := stSchema.Properties["zoom_region"]
		if zr.Type != "object" || slices.Contains(stSchema.Required, "zoom_region") {
			t.Errorf("computer_state/%s zoom_region must be optional object", lang)
		}
		for _, field := range []string{"x", "y", "width", "height"} {
			if zr.Properties[field].Type != "integer" || !slices.Contains(zr.Required, field) {
				t.Errorf("computer_state/%s zoom_region.%s must be required integer", lang, field)
			}
		}

		run := Tool("computer_run", lang)
		for _, want := range []string{"observe_diff: true", "element_token", "Illegal return statement", "top-level `return`"} {
			if !strings.Contains(run.Description, want) {
				t.Errorf("computer_run/%s description missing %q", lang, want)
			}
		}
		var runSchema struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(run.InputSchema, &runSchema); err != nil {
			t.Fatalf("computer_run/%s schema: %v", lang, err)
		}
		if runSchema.Properties["observe_diff"].Type != "boolean" || slices.Contains(runSchema.Required, "observe_diff") {
			t.Errorf("computer_run/%s observe_diff must be optional boolean", lang)
		}
	}
}
