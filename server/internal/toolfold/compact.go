package toolfold

import "slices"

// MainSOTABudget caps each compact Assistant scene's initial declarations, including meta-tools.
const MainSOTABudget = 20_000

// DeclarationOverhead accounts for the per-function declaration overhead measured by the Antigravity adapter.
const DeclarationOverhead = 256

// DispatchTool and AdvancedSendTool inherit the authority of the operations they adapt.
const (
	DispatchTool     = "task_dispatch"
	AdvancedSendTool = "agent_send_advanced"
)

var sotaAssistantCore = []string{
	"ask_user", "notify_user", DispatchTool, "agent_send", "agent_read", "agents_list",
	"task_list", "task_get",
}

// Conversation tools follow the scene-specific defaults in admission order.
var sotaAssistantConversationTools = []string{
	"conversation_send", "interaction_answer", "schedule_followup", "list_followups",
	"supervision_finish",
}

var sotaAssistantRequired = []string{
	"ask_user", "notify_user", "task_list", "task_get", "agent_read", "supervision_finish",
}

// CanonicalTaskTool returns the atomic compact task tool that owns a legacy to-do name. The four
// names map one to one; any other name comes back unchanged. Legacy names stay callable through
// dispatch for older clients and sessions, but the compact surface and its reports use the
// canonical task_* names.
func CanonicalTaskTool(name string) string {
	switch name {
	case "todo_list":
		return "task_list"
	case "todo_get":
		return "task_get"
	case "todo_create":
		return "task_create"
	case "todo_update":
		return "task_update"
	default:
		return name
	}
}

// LegacyTaskTool reports whether name is a legacy to-do alias of a compact task tool.
func LegacyTaskTool(name string) bool { return CanonicalTaskTool(name) != name }

type sotaSurface struct {
	core     []string
	required []string
}

var sotaSurfaces = map[Scene]sotaSurface{
	SceneMain: {
		core: slices.Concat(sotaAssistantCore, []string{
			"task_create", "task_update", "kb_search", "kb_get", "conversations_list", "conversation_read",
		}, sotaAssistantConversationTools),
		required: sotaAssistantRequired,
	},
	SceneLeader: {
		// Leaders keep progress and the atomic task writes direct. task_list and task_get already
		// arrive with the shared core; the legacy todo_get and todo_list aliases stay callable
		// through dispatch but are not advertised twice on the compact surface.
		core:     slices.Concat(sotaAssistantCore, []string{"leader_progress", "task_create", "task_update"}, sotaAssistantConversationTools),
		required: slices.Concat(sotaAssistantRequired, []string{DispatchTool, "leader_progress"}),
	},
}

// SupportsSOTASurface reports whether the scene has a compact Assistant surface.
func (s Scene) SupportsSOTASurface() bool {
	_, ok := sotaSurfaces[s]
	return ok
}

// SOTACore returns the main surface's direct-connect tools in admission priority order.
func SOTACore() []string { return SOTACoreForScene(SceneMain) }

// SOTACoreForScene returns the scene's direct-connect tools in admission priority order.
func SOTACoreForScene(scene Scene) []string { return slices.Clone(sotaSurfaces[scene].core) }

// SOTARequiredForScene returns the scene's direct-connect tools protected from pinning and discovery.
func SOTARequiredForScene(scene Scene) []string { return slices.Clone(sotaSurfaces[scene].required) }

// SOTABudget caps the compact Assistant budget by a positive limit declared by the client. An optional
// configured startup budget replaces MainSOTABudget; zero or absent keeps the shipped default.
func SOTABudget(clientBytes int, configured ...int) int {
	capacity := MainSOTABudget
	if len(configured) > 0 && configured[0] > 0 {
		capacity = configured[0]
	}
	if clientBytes > 0 {
		return min(clientBytes, capacity)
	}
	return capacity
}

// WeightedDefinitionBytes measures the model-facing name, description and portable input schema, plus declaration overhead.
// JSON's optional HTML escaping makes this a conservative upper bound for clients using JSON.stringify.
func WeightedDefinitionBytes(name, description string, schema []byte) int {
	return DefinitionBytes(name, description, schema) + DeclarationOverhead
}

// SOTAAuthority identifies the existing operation whose visibility and execution guards own an adapter.
func SOTAAuthority(name string) string {
	switch name {
	case DispatchTool:
		return "task_plan"
	case AdvancedSendTool:
		return "agent_send"
	default:
		return name
	}
}

// SOTASensitivityOf applies the stricter class of an adapter and its parent.
func SOTASensitivityOf(name string, declared func(string) Sensitivity) Sensitivity {
	own := SensitivityOf(name, declared)
	if parent := SOTAAuthority(name); parent != name {
		if inherited := SensitivityOf(parent, declared); inherited.Level() > own.Level() {
			return inherited
		}
	}
	return own
}
