package foldadapt

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestSOTASurfaceBudgetAndSchemas(t *testing.T) {
	for _, scene := range []toolfold.Scene{toolfold.SceneMain, toolfold.SceneLeader} {
		t.Run(scene.Name(), func(t *testing.T) { testSOTASurfaceBudgetAndSchemas(t, scene) })
	}
}

func testSOTASurfaceBudgetAndSchemas(t *testing.T, scene toolfold.Scene) {
	t.Helper()
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		t.Run(lang, func(t *testing.T) {
			legacy := toolfold.Core(scene)
			core := toolfold.SOTACoreForScene(scene)
			names := append(slices.DeleteFunc(slices.Clone(core), func(name string) bool { return name == toolfold.DispatchTool }), "task_plan", "task_review", "schedule_routine")
			original := prompts.LocalizeWireTools(prompts.WireTools(names, true), lang)
			sota := Surface(scene, original, lang)
			var baseline, meta int
			weights := make(map[string]int, len(sota))
			var candidates []toolfold.SOTACandidate
			legacy = append(legacy, "task_list", "task_get", "task_create", "task_update")
			legacyPlan := toolfold.Decide(toolfold.NewInput(scene, legacy, toolfold.WithFolding(true), toolfold.WithTaskKernel(true)))
			for _, name := range legacyPlan.EagerNames() {
				tool := prompts.Tool(name, lang)
				baseline += toolfold.WeightedDefinitionBytes(name, tool.Description, toolschema.Portable(tool.InputSchema))
			}
			for _, name := range []string{"persona_tools_search", "persona_tool_call"} {
				tool := prompts.Tool(name)
				baseline += toolfold.WeightedDefinitionBytes(name, tool.Description, toolschema.Portable(tool.InputSchema))
			}
			for _, tool := range toolschema.SOTAMetaDefinitions(lang) {
				meta += toolfold.WeightedDefinitionBytes(tool.Name, tool.Description, tool.InputSchema)
			}
			for _, tool := range sota {
				definition := toolschema.SOTADefinition(tool, lang)
				weight := toolfold.WeightedDefinitionBytes(tool.Name, definition.Description, definition.InputSchema)
				weights[tool.Name] = weight
				candidates = append(candidates, toolfold.NewSOTACandidate(tool.Name, weight, "", false))
				switch tool.Name {
				case "task_plan":
					if !tool.DeferLoading || !bytes.Equal(tool.InputSchema, prompts.RoleDispatchTool(tool.Name, lang).InputSchema) {
						t.Errorf("task_plan was eager or changed schema")
					}
				case "task_review":
					if !tool.DeferLoading || !bytes.Equal(tool.InputSchema, prompts.Tool(tool.Name, lang).InputSchema) {
						t.Errorf("task_review was eager or changed schema")
					}
				case toolfold.DispatchTool, "agent_send", "schedule_followup":
					var schema struct {
						Properties map[string]json.RawMessage
						Required   []string
					}
					wantFields := 6
					if tool.Name == toolfold.DispatchTool {
						wantFields = 12
					} else if tool.Name == "agent_send" {
						wantFields = 7
					}
					if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || len(schema.Properties) != wantFields || tool.DeferLoading {
						t.Errorf("%s: want %d direct properties, got %d, defer=%v (%v)", tool.Name, wantFields, len(schema.Properties), tool.DeferLoading, err)
					}
					if tool.Name == toolfold.DispatchTool && len(schema.Properties["role_pipeline"]) == 0 {
						t.Errorf("task_dispatch missing role_pipeline with collaboration roles on")
					}
				case toolfold.AdvancedSendTool:
					if !tool.DeferLoading || !bytes.Equal(tool.InputSchema, prompts.Tool("agent_send", lang).InputSchema) {
						t.Errorf("agent_send_advanced was eager or changed schema")
					}
				case "schedule_routine":
					if !tool.DeferLoading || !bytes.Contains(tool.InputSchema, []byte(`"every"`)) {
						t.Errorf("schedule_routine was eager or missing the interval option")
					}
				}
			}
			selected := toolfold.SelectSurface(scene, candidates, 26_000, meta, nil)
			startupBytes := meta
			for _, name := range core {
				startupBytes += weights[name]
				if !selected.Eager(name) {
					t.Errorf("%s (%d B) was not direct", name, weights[name])
				}
			}
			for _, name := range []string{"task_plan", "task_review"} {
				expanded := toolfold.SelectSurface(scene, candidates, 26_000, meta, []string{name})
				t.Logf("full %s expansion: %d weighted B (26000 B limit)", name, expanded.UsedBytes())
				if !slices.Equal(expanded.PromotedNames(), []string{name}) {
					t.Errorf("could not discover full %s under the client budget", name)
				}
				for _, required := range toolfold.SOTARequiredForScene(scene) {
					if !expanded.Eager(required) {
						t.Errorf("discovery of %s evicted required %s", name, required)
					}
				}
			}
			t.Logf("legacy %d B; compact startup %d weighted B (%d declarations)", baseline, startupBytes, len(core)+2)
			if startupBytes > toolfold.MainSOTABudget || selected.UsedBytes() != startupBytes {
				t.Fatalf("budget %d B, expected to advertise all %d B, advertised %d B: %v", toolfold.MainSOTABudget, startupBytes, selected.UsedBytes(), weights)
			}
		})
	}
}

func TestSOTASurfaceOmitsRolePipelineWhenRolesOff(t *testing.T) {
	for _, scene := range []toolfold.Scene{toolfold.SceneMain, toolfold.SceneLeader} {
		for _, lang := range []string{"en", "zh-Hans", "ja"} {
			core := toolfold.SOTACoreForScene(scene)
			names := append(slices.DeleteFunc(slices.Clone(core), func(name string) bool { return name == toolfold.DispatchTool }), "task_plan", "task_review", "schedule_routine")
			original := prompts.LocalizeWireTools(prompts.WireTools(names, false), lang)
			for _, surface := range []struct {
				name string
				want prompts.MCPTool
				list func() []byte
			}{
				{
					name: "Surface",
					want: prompts.SOTATool(toolfold.DispatchTool, lang),
					list: func() []byte {
						for _, tool := range Surface(scene, original, lang) {
							if tool.Name == toolfold.DispatchTool {
								return tool.InputSchema
							}
						}
						return nil
					},
				},
				{
					name: "MainSurface",
					want: prompts.Tool(toolfold.DispatchTool, lang),
					list: func() []byte {
						if scene != toolfold.SceneMain {
							return prompts.Tool(toolfold.DispatchTool, lang).InputSchema
						}
						for _, tool := range MainSurface(original, lang) {
							if tool.Name == toolfold.DispatchTool {
								return tool.InputSchema
							}
						}
						return nil
					},
				},
			} {
				raw := surface.list()
				if !bytes.Equal(raw, surface.want.InputSchema) {
					t.Errorf("%s/%s/%s: dispatch schema changed with collaboration roles off", scene.Name(), lang, surface.name)
				}
				var schema struct{ Properties map[string]json.RawMessage }
				if err := json.Unmarshal(raw, &schema); err != nil {
					t.Fatal(err)
				}
				if _, ok := schema.Properties["role_pipeline"]; ok {
					t.Errorf("%s/%s/%s: role_pipeline leaked with collaboration roles off", scene.Name(), lang, surface.name)
				}
			}
		}
	}
}
