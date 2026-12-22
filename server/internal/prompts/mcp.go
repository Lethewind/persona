package prompts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// MCPTool is one MCP tool as the model sees it: what it is for and its arguments (with their descriptions).
type MCPTool struct {
	Name        string
	Description string
	InputSchema json.RawMessage // compact
}

// mcp/<scene>/<tool>.md: the description (one paragraph), an empty line, then the input schema in a ```json block.
// Rendered with the caller's Lang. An empty language uses the zh-Hans catalog.
var mcpTools = sync.OnceValue(func() map[string]MCPTool { return loadMCP("") })
var mcpEnglish = sync.OnceValue(func() map[string]MCPTool { return loadMCP("en") })
var mcpJapanese = sync.OnceValue(func() map[string]MCPTool { return loadMCP("ja") })

// MCPData carries the owner language, never request text or source content.
type MCPData struct {
	Lang                 string
	InheritSpawnDefaults bool
	CollaborationRoles   bool
	ExecutionPools       bool
	Sota                 bool
	// CoveredByTask renders the covered_by_todo_id argument into task_review (#31238). Default false keeps the
	// historical schema byte-for-byte; the assistant passes the owner's covered_by_task setting.
	CoveredByTask           bool
	ExternalDeploymentWaits bool
}

// SOTATool returns the compact Assistant version of a tool with a distinct SOTA surface.
func SOTATool(name, lang string) MCPTool {
	return SOTAToolWithRoles(name, lang, false)
}

// SOTAToolWithRoles returns the compact Assistant version of a tool, enabling collaboration-role fields when roles is true.
func SOTAToolWithRoles(name, lang string, roles bool) MCPTool {
	path := map[string]string{
		"agent_send": "mcp/agents/agent_send", "schedule_followup": "mcp/schedule/schedule_followup",
		"task_dispatch":    "mcp/agents/task_dispatch",
		"schedule_routine": "mcp/schedule/schedule_routine", "persona_tools_search": "mcp/fold/persona_tools_search",
		"ask_user": "mcp/assistant/ask_user", "notify_user": "mcp/assistant/notify_user",
		"supervision_finish": "mcp/assistant/supervision_finish", "conversations_list": "mcp/assistant/conversations_list",
		"kb_search": "mcp/kb/kb_search", "kb_get": "mcp/kb/kb_get",
		"agents_list": "mcp/agents/agents_list", "interaction_answer": "mcp/agents/interaction_answer",
		"agent_read": "mcp/agents/agent_read", "conversation_send": "mcp/assistant/conversation_send",
		"task_list": "mcp/task/task_list", "task_get": "mcp/task/task_get", "task_create": "mcp/task/task_create",
		"task_update":    "mcp/task/task_update",
		"list_followups": "mcp/schedule/list_followups", "leader_progress": "mcp/agents/leader_progress",
	}[name]
	if path == "" {
		return Tool(name, lang)
	}
	tool, err := renderMCPTool(name, path, MCPData{Lang: lang, Sota: true, CollaborationRoles: roles})
	if err != nil {
		panic(err)
	}
	return tool
}

// MCPLanguageGuidance is the shared suffix used by localized tool descriptions.
func MCPLanguageGuidance(lang string) string {
	return render("shared/mcp_language", MCPData{Lang: lang})
}

// MCPBrowserGroupGuidance renders the initialize guidance surfacing folded browser tools.
func MCPBrowserGroupGuidance() string {
	return render("shared/mcp_browser_group_hint", nil)
}

func mcpForLanguage(lang string) map[string]MCPTool {
	switch lang {
	case "", "zh-Hans":
		return mcpTools()
	case "ja":
		return mcpJapanese()
	default:
		return mcpEnglish()
	}
}

var roleTools = map[string]string{
	"task_plan":        "mcp/agents/task_plan",
	"task_dispatch":    "mcp/agents/task_dispatch",
	"agent_start":      "mcp/agents/agent_start",
	"leader_task_plan": "mcp/leader/leader_task_plan",
}

var mcpRoleChinese = sync.OnceValue(func() map[string]MCPTool { return loadRoleTools("") })
var mcpRoleEnglish = sync.OnceValue(func() map[string]MCPTool { return loadRoleTools("en") })
var mcpRoleJapanese = sync.OnceValue(func() map[string]MCPTool { return loadRoleTools("ja") })

func loadRoleTools(lang string) map[string]MCPTool {
	out := make(map[string]MCPTool, len(roleTools))
	for name, path := range roleTools {
		tool, err := renderMCPTool(name, path, MCPData{Lang: lang, CollaborationRoles: true})
		if err != nil {
			panic(err)
		}
		out[name] = tool
	}
	return out
}

func roleToolsForLanguage(lang string) map[string]MCPTool {
	switch lang {
	case "", "zh-Hans":
		return mcpRoleChinese()
	case "ja":
		return mcpRoleJapanese()
	default:
		return mcpRoleEnglish()
	}
}

// RoleDispatchTool returns the role-based variant of a built-in dispatch tool.
func RoleDispatchTool(name, lang string) MCPTool {
	tool, ok := roleToolsForLanguage(lang)[name]
	if !ok {
		panic("prompts: no role dispatch tool " + name)
	}
	tool.InputSchema = bytes.Clone(tool.InputSchema)
	return tool
}

const schemaFence = "\n\n```json\n"

func loadMCP(lang string) map[string]MCPTool {
	out := map[string]MCPTool{}
	err := fs.WalkDir(files, "mcp", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := strings.TrimSuffix(path.Base(p), ".md")
		if _, dup := out[name]; dup {
			return fmt.Errorf("%s: tool %s defined twice", p, name)
		}
		tool, err := renderMCPTool(name, strings.TrimSuffix(p, ".md"), MCPData{Lang: lang})
		if err != nil {
			return err
		}
		out[name] = tool
		return nil
	})
	if err != nil {
		panic("prompts: " + err.Error())
	}
	return out
}

func renderMCPTool(name, p string, data MCPData) (MCPTool, error) {
	raw := render(p, data) + "\n"
	desc, rest, ok := strings.Cut(raw, schemaFence)
	schema, ok2 := strings.CutSuffix(rest, "\n```\n")
	if !ok || !ok2 || desc == "" {
		return MCPTool{}, fmt.Errorf("%s: want the description, an empty line and a ```json block with the input schema", p)
	}
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(schema)); err != nil {
		return MCPTool{}, fmt.Errorf("%s: input schema: %w", p, err)
	}
	return MCPTool{Name: name, Description: desc, InputSchema: b.Bytes()}, nil
}

// InheritedTaskSpawnTool describes a scoped child start with the parent's execution defaults.
func InheritedTaskSpawnTool(lang string) MCPTool {
	tool, err := renderMCPTool("task_spawn", "mcp/agents/task_spawn", MCPData{Lang: lang, InheritSpawnDefaults: true})
	if err != nil {
		panic(err)
	}
	return tool
}

// ToolNames is the name of every built-in MCP tool (mcp/<scene>/<name>.md), sorted: the names extmgr reserves so no
// extension tool takes one.
func ToolNames() []string { return slices.Sorted(maps.Keys(mcpTools())) }

// LookupTool returns the built-in MCP tool named name (mcp/<scene>/<name>.md), if it exists.
func LookupTool(name string, language ...string) (MCPTool, bool) {
	lang := ""
	if len(language) > 0 {
		lang = language[0]
	}
	t, ok := mcpForLanguage(lang)[name]
	if !ok {
		return MCPTool{}, false
	}
	t.InputSchema = bytes.Clone(t.InputSchema)
	return t, true
}

// Tool is the MCP tool named name (mcp/<scene>/<name>.md); an unknown name is a bug and panics.
func Tool(name string, language ...string) MCPTool {
	t, ok := LookupTool(name, language...)
	if !ok {
		panic("prompts: no MCP tool " + name)
	}
	return t
}

// LocalizeTool renders only an unchanged built-in definition. Connector/phone/extension
// authored text, including a tool reusing a built-in name, remains source data.
// Leader tools are exposed under aliases but retain their restricted definitions.
func LocalizeTool(t MCPTool, lang string) MCPTool {
	names := []string{t.Name}
	switch t.Name {
	case "task_plan":
		names = append(names, "leader_task_plan")
	case "task_review":
		names = append(names, "leader_task_review")
	case "delegate_task":
		names = append(names, "meeting_delegate_task")
	}
	for _, name := range names {
		if _, ok := mcpTools()[name]; !ok {
			continue
		}
		for _, source := range []string{"", "en", "ja"} {
			original := mcpForLanguage(source)[name]
			if sameMCPDefinition(t, original) {
				localized := Tool(name, lang)
				localized.Name = t.Name
				return localized
			}
			if _, dispatch := roleTools[name]; dispatch && sameMCPDefinition(t, roleToolsForLanguage(source)[name]) {
				localized := RoleDispatchTool(name, lang)
				localized.Name = t.Name
				return localized
			}
		}
	}
	return t
}

func sameMCPDefinition(a, b MCPTool) bool {
	return a.Description == b.Description && bytes.Equal(a.InputSchema, b.InputSchema)
}

// TaskPlanWithPools includes the pool argument only for a hub with execution pools enabled.
func TaskPlanWithPools(lang string, roles bool) MCPTool {
	if lang == "zh-Hans" {
		lang = "" // Match the canonical Chinese catalog, including shared schema fragments.
	}
	tool, err := renderMCPTool("task_plan", roleTools["task_plan"], MCPData{Lang: lang, CollaborationRoles: roles, ExecutionPools: true})
	if err != nil {
		panic(err)
	}
	return tool
}

// WaitUntilTool exposes external deployment targets only while the Assistant's verifier setting is on.
func WaitUntilTool(lang string, externalDeploy bool) proto.Tool {
	name := "wait_until"
	tool := Tool(name, lang)
	if externalDeploy {
		var err error
		tool, err = renderMCPTool(name, "mcp/supervisor/wait_until", MCPData{Lang: lang, ExternalDeploymentWaits: true})
		if err != nil {
			panic(err)
		}
	}
	return proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema}
}

// TaskReviewTool renders the task_review definition with the covered_by_todo_id argument included only when the
// hub's covered_by_task setting is on (#31238). The default render stays the historical schema.
func TaskReviewTool(lang string, coveredByTask bool) MCPTool {
	name := "task_review"
	if coveredByTask {
		tool, err := renderMCPTool(name, "mcp/agents/task_review", MCPData{Lang: lang, CoveredByTask: true})
		if err != nil {
			panic(err)
		}
		return tool
	}
	return Tool(name, lang)
}

// LeaderTaskReviewTool renders the leader-scoped task_review definition with the covered-by argument gated.
func LeaderTaskReviewTool(lang string, coveredByTask bool) MCPTool {
	if !coveredByTask {
		return Tool("leader_task_review", lang)
	}
	tool, err := renderMCPTool("leader_task_review", "mcp/leader/leader_task_review", MCPData{Lang: lang, CoveredByTask: true})
	if err != nil {
		panic(err)
	}
	return tool
}

// WireTools renders built-in definitions in their canonical language for a tool registry.
func WireTools(names []string, roles bool) []proto.Tool {
	out := make([]proto.Tool, 0, len(names))
	for _, name := range names {
		var tool MCPTool
		if _, dispatch := roleTools[name]; roles && dispatch {
			tool = RoleDispatchTool(name, "")
		} else {
			tool = Tool(name)
		}
		out = append(out, proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	return out
}

// WireToolsWithWorkspaceFork is WireTools plus the workspace_fork tool only while the workspace_checkpoint_rewind
// Labs switch is on. With the switch off it returns exactly WireTools' bytes in the same order.
func WireToolsWithWorkspaceFork(names []string, roles, workspaceFork bool) []proto.Tool {
	out := WireTools(names, roles)
	if workspaceFork {
		tool := Tool("workspace_fork")
		out = append(out, proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	return out
}

// LeaderWireTools exposes the restricted leader tools under the names used in conversation.
func LeaderWireTools(roles bool, lang string) []proto.Tool {
	return LeaderWireToolsGated(roles, lang, false)
}

// LeaderWireToolsGated is LeaderWireTools with the covered_by_todo_id argument rendered into task_review only when
// the owner enabled covered_by_task (#31238).
func LeaderWireToolsGated(roles bool, lang string, coveredByTask bool) []proto.Tool {
	tools := WireTools([]string{"leader_task_plan", "leader_task_review"}, roles)
	tools[0].Name, tools[1].Name = "task_plan", "task_review"
	if coveredByTask {
		review := LeaderTaskReviewTool(lang, true)
		tools[1] = proto.Tool{Name: "task_review", Description: review.Description, InputSchema: review.InputSchema}
	}
	return LocalizeWireTools(tools, lang)
}

// LocalizeWireTools keeps authored tool descriptions and schemas as supplied by their provider.
func LocalizeWireTools(tools []proto.Tool, lang string) []proto.Tool {
	out := slices.Clone(tools)
	for i, tool := range out {
		localized := LocalizeTool(MCPTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema}, lang)
		out[i].Description, out[i].InputSchema = localized.Description, localized.InputSchema
	}
	return out
}
