package tooltelemetry

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestInspectToolUsesFullDefinitionAndUsagePolicy(t *testing.T) {
	tool := proto.Tool{
		Name:        "ask_user",
		Description: "Ask a question.\n" + strings.Repeat("Keep this whole paragraph. ", 12) + "\u65e5",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "description": "Outer <rule>",
  "properties": {
    "note": {"type": ["string", "null"], "description": "\u65e5\nFilter", "anyOf": [{"description": "inner rule"}]},
    "flag": {"type": "boolean"},
    "free": true
  },
  "required": ["note"]
}`),
	}
	tools := []proto.Tool{tool}
	visibility := &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
		assistantwire.ToolRoleOrdinary: {Denylist: []string{tool.Name}},
	}}
	catalog := NewCatalog(tools, tools, visibility, true, false, "exclude", tools)
	p := pins{pinKey{capabilityKey{assistantwire.CapabilityTool, tool.Name}, "main"}: assistantwire.CapabilityFolded}
	for _, sceneName := range []string{"", "all", "main", "space", "leader", "ordinary"} {
		t.Run("scene="+sceneName, func(t *testing.T) {
			now := time.Now()
			window, scope, err := usageWindow("", sceneName, now)
			if err != nil {
				t.Fatal(err)
			}
			var got assistantwire.CapabilityToolInspection
			if scope.all {
				var ok bool
				got, ok, err = catalog.inspectAggregateTool(tool.Name, nil, now)
				if err != nil || !ok {
					t.Fatalf("aggregate inspection: %v, found=%t", err, ok)
				}
			} else {
				got, err = catalog.inspectTool(tool, scope.scene, p, nil, now)
				if err != nil {
					t.Fatal(err)
				}
			}
			usage := summarizeUsage(window, scope, nil, catalog, p, nil, now).Items[0]
			if got.Kind != assistantwire.CapabilityTool || got.Name != tool.Name || got.Source != "extension" ||
				got.LoadingScene != window.LoadingScene || got.DefaultState != usage.DefaultState || got.EffectiveState != usage.EffectiveState ||
				got.PinOverride != usage.PinOverride || got.SensitiveLocked != usage.SensitiveLocked {
				t.Fatalf("inspect loading policy = %+v, usage = %+v", got, usage)
			}
			compact, _ := json.Marshal(tool.InputSchema)
			descriptionBytes := len("Outer <rule>") + len("\u65e5\nFilter") + len("inner rule")
			want := assistantwire.CapabilityToolBytes{
				TotalBytes: foldadapt.Sizes(tools)[tool.Name], DescriptionBytes: len(tool.Description), SchemaBytes: len(compact),
				SchemaDescriptionBytes: descriptionBytes, SchemaStructureBytes: len(compact) - descriptionBytes,
			}
			if got.Breakdown != want || usage.SchemaBytes != want.TotalBytes {
				t.Fatalf("inspect bytes = %+v, usage = %d, want %+v", got.Breakdown, usage.SchemaBytes, want)
			}
			gotCompact, err := json.Marshal(json.RawMessage(got.InputSchema))
			if err != nil || string(gotCompact) != string(compact) || !strings.Contains(got.InputSchema, "\n  \"properties\"") || got.Description != tool.Description {
				t.Fatalf("inspect did not preserve the full definition: %s (%v)\n%q", got.InputSchema, err, got.Description)
			}
			props := got.Properties
			if len(props) != 3 || props[0].Name != "note" || props[0].Type != "string | null" || !props[0].Required ||
				props[0].Description != "\u65e5\nFilter" || props[1].Name != "flag" || props[1].Required || props[1].Type != "boolean" ||
				props[1].Bytes != len(`"flag":{"type":"boolean"}`) || props[2].Name != "free" ||
				props[0].Bytes <= props[1].Bytes || props[1].Bytes <= props[2].Bytes {
				t.Fatalf("inspect properties = %+v", props)
			}
		})
	}
}

func TestInspectCompactToolMatchesTypedSurfaceAndUsage(t *testing.T) {
	now := time.Now()
	tools := prompts.WireTools([]string{"task_plan", "agent_send"}, true)
	visibility := &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
		assistantwire.ToolRoleMain: {Denylist: []string{"agent_send_advanced"}},
	}}
	catalog := NewCatalog(tools, nil, visibility, true, false, "exclude").WithMainSurface(nil, true, "", "en", nil)
	p := pins{pinKey{capabilityKey{assistantwire.CapabilityTool, "task_dispatch"}, "main"}: assistantwire.CapabilityFolded}
	window, scope, err := usageWindow("7d", "main", now)
	if err != nil {
		t.Fatal(err)
	}
	usage := summarizeUsage(window, scope, nil, catalog, p, nil, now)
	items := make(map[string]assistantwire.CapabilityUsageEntry)
	for _, item := range usage.Items {
		items[item.Name] = item
	}
	for _, name := range []string{"task_dispatch", "agent_send", "agent_send_advanced", "task_plan"} {
		t.Run(name, func(t *testing.T) {
			got, ok, err := catalog.inspectCompactTool(name, scope.scene, p, nil, now)
			if err != nil || !ok {
				t.Fatalf("inspect %q: %v, found=%t", name, err, ok)
			}
			entry := items[name]
			if got.EffectiveState != entry.EffectiveState || got.DefaultState != entry.DefaultState || got.LoadingReason != entry.LoadingReason ||
				got.PinOverride != entry.PinOverride || got.Breakdown.TotalBytes != entry.SchemaBytes ||
				got.Breakdown.DeclarationOverheadBytes != toolfold.DeclarationOverhead {
				t.Fatalf("inspection disagrees with usage: inspect %+v, usage %+v", got, entry)
			}
			if (name == "task_dispatch" && len(got.Properties) != 12) || (name == "agent_send" && len(got.Properties) != 7) {
				t.Fatalf("wrong compact schema: %s", got.InputSchema)
			}
		})
	}
	if _, ok := catalog.tool("task_dispatch"); ok {
		t.Fatal("compact alias leaked into the legacy catalog")
	}
}
