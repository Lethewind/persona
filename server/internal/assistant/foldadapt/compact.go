package foldadapt

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func taskPlanOffersRolePipeline(tools []proto.Tool) bool {
	for _, tool := range tools {
		if tool.Name != "task_plan" {
			continue
		}
		var schema struct {
			Properties struct {
				Tasks struct {
					Items struct {
						Properties map[string]json.RawMessage `json:"properties"`
					} `json:"items"`
				} `json:"tasks"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			return false
		}
		return len(schema.Properties.Tasks.Items.Properties["role_pipeline"]) > 0
	}
	return false
}

// MainSurface adapts the catalog for MCP peers that support only the original compact Main schema.
func MainSurface(tools []proto.Tool, lang string, denied ...string) []proto.Tool {
	dispatch := prompts.Tool(toolfold.DispatchTool, lang)
	if taskPlanOffersRolePipeline(tools) {
		dispatch = prompts.RoleDispatchTool(toolfold.DispatchTool, lang)
	}
	return surface(toolfold.SceneMain, tools, lang, dispatch, denied)
}

// Surface adapts the already-authorized catalog, creating adapter tools only when their parent operation is
// visible. The local MCP server makes the budget decision with the final definitions and client's limit.
func Surface(scene toolfold.Scene, tools []proto.Tool, lang string, denied ...string) []proto.Tool {
	return surface(scene, tools, lang, prompts.SOTAToolWithRoles(toolfold.DispatchTool, lang, taskPlanOffersRolePipeline(tools)), denied)
}

func surface(scene toolfold.Scene, tools []proto.Tool, lang string, dispatch prompts.MCPTool, denied []string) []proto.Tool {
	if !scene.SupportsSOTASurface() {
		return tools
	}
	core := toolfold.SOTACoreForScene(scene)
	out := make([]proto.Tool, 0, len(tools)+2)
	language := prompts.MCPLanguageGuidance(lang)
	canFollowup := slices.ContainsFunc(tools, func(tool proto.Tool) bool { return tool.Name == "schedule_followup" })
	appendTool := func(t proto.Tool) {
		if slices.Contains(denied, t.Name) {
			return
		}
		t.DeferLoading = !slices.Contains(core, t.Name)
		if !t.DeferLoading {
			t.Description = strings.TrimSuffix(t.Description, language)
		}
		out = append(out, t)
	}
	for _, tool := range tools {
		if toolfold.LegacyTaskTool(tool.Name) {
			// The compact surface advertises the atomic task_* tools. Older clients and sessions
			// can still call the todo_* aliases through dispatch, but listing both names would
			// spend startup bytes and telemetry rows on the same capability.
			continue
		}
		switch tool.Name {
		case "task_plan":
			appendTool(redefine(tool, dispatch))
		case "agent_send":
			appendTool(redefine(tool, prompts.Tool(toolfold.AdvancedSendTool, lang)))
			tool = redefine(tool, prompts.SOTATool(tool.Name, lang))
		case "schedule_followup":
			tool = redefine(tool, prompts.SOTATool(tool.Name, lang))
		case "schedule_routine":
			if canFollowup {
				tool = redefine(tool, prompts.SOTATool(tool.Name, lang))
			}
		case "leader_progress":
			if scene == toolfold.SceneLeader {
				tool = redefine(tool, prompts.SOTATool(tool.Name, lang))
			}
		case "ask_user", "notify_user", "supervision_finish", "conversations_list", "kb_search", "kb_get", "agents_list", "interaction_answer",
			"agent_read", "conversation_send", "task_list", "task_get", "task_create", "task_update", "list_followups":
			tool = redefine(tool, prompts.SOTATool(tool.Name, lang))
		}
		appendTool(tool)
	}
	return out
}

// SOTAVisibilityAllows applies an adapter's parent authority and any explicit
// denial targeting the adapter itself.
func SOTAVisibilityAllows(decision assistantwire.ToolVisibilityDecision, name string) bool {
	return decision.AllowsAdapter(name, toolfold.SOTAAuthority(name))
}

func redefine(tool proto.Tool, definition prompts.MCPTool) proto.Tool {
	tool.Name, tool.Description, tool.InputSchema = definition.Name, definition.Description, definition.InputSchema
	return tool
}
