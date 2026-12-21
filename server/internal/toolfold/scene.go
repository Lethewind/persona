package toolfold

import "slices"

// Scene is the conversation role a folding decision is made for. The manager derives it from session facts it
// already holds (role, guest, supervise/aside tool set, caller space, Agent leader tools). Compact Assistant
// discovery sends the stable scene name to MCP peers that advertise scene support.
//
// Scene is a closed set of comparable values rather than a string alias: the domain-layer ratchets count named
// primitive types in a new library with zero allowance, and the closed set also makes an unknown scene explicit
// (the zero Scene is "no scene", handled as the safe legacy path).
type Scene struct{ name string }

// Name returns the stable scene name used in logs, tests and the settings/docs vocabulary.
func (s Scene) Name() string { return s.name }

// String implements fmt.Stringer with the stable scene name.
func (s Scene) String() string { return s.name }

// Valid reports whether s is one of the declared scenes.
func (s Scene) Valid() bool {
	switch s {
	case SceneMain, SceneLeader, SceneBackground, SceneOrdinary, SceneSpace, SceneAside,
		SceneAgent, SceneAgentLeader, SceneGuest:
		return true
	default:
		return false
	}
}

// ParseScene returns the declared scene for a stable name. It returns the zero Scene and false for an unknown name.
func ParseScene(name string) (Scene, bool) {
	for _, s := range AllScenes() {
		if s.name == name {
			return s, true
		}
	}
	return Scene{}, false
}

// AllScenes returns every declared scene in a stable order.
func AllScenes() []Scene {
	return []Scene{
		SceneMain, SceneLeader, SceneBackground, SceneOrdinary, SceneSpace,
		SceneAside, SceneAgent, SceneAgentLeader, SceneGuest,
	}
}

// The declared scenes, matching the role table in the #23568 design.
var (
	// SceneMain is the owner's main assistant conversation (toolVisibilityRole == main).
	SceneMain = Scene{name: "main"}
	// SceneLeader is a direction leader conversation (toolVisibilityRole == leader).
	SceneLeader = Scene{name: "leader"}
	// SceneBackground is a background supervisor round (tool_set == supervise); its list is already narrow (roundTools).
	SceneBackground = Scene{name: "background"}
	// SceneOrdinary is an ordinary assistant side conversation outside a Space.
	SceneOrdinary = Scene{name: "ordinary"}
	// SceneSpace is an ordinary assistant conversation whose caller works inside a Space.
	SceneSpace = Scene{name: "space"}
	// SceneAside is a side chat's own call. It has no core: a side chat lists its source conversation's tools, and the
	// assistant adapter folds that listing with the source's scene (#33555), so only calls carry SceneAside.
	SceneAside = Scene{name: "aside"}
	// SceneAgent is a Persona-started coding Agent or other non-assistant session without leader tools.
	SceneAgent = Scene{name: "agent"}
	// SceneAgentLeader is an Agent session that also holds a task leader's plan/review tools.
	SceneAgentLeader = Scene{name: "agent_leader"}
	// SceneGuest is a guest, meeting-room or group-visitor session; it is never folded.
	SceneGuest = Scene{name: "guest"}
)

// Scene byte budgets for the fixed core sets (the #23568 design). The budget test measures the real compact
// definitions with prompts.Tool and fails if a core grows past its cap. The Main, Ordinary and Space caps are
// pinned to the measured totals for the eager task tools (#28419) plus 1,132 B for conversation_send (#28851).
// The AgentLeader cap was re-baselined to
// 28 KiB at merge base 5773b594: its six contract-fixed tools (== assistantwire.AgentOwnTools)
// fit within that baseline; the difference from the earlier estimate is upstream task_plan/task_review schema
// content, not a change to the core list. The cap still blocks growth.
const (
	MainCoreBudget     = 43_424
	LeaderCoreBudget   = 60 * 1024
	OrdinaryCoreBudget = 30_054
	SpaceCoreBudget    = 31_292
	// agent_communication joins the card-free Agent core (#22464). Its real definition measures 12,859 B at this
	// head; the 13 KiB Agent cap is the explicitly approved one-off exception for this addition, not a raise for
	// the other scenes. The matching Agent and AgentLeader review-bound exceptions are pinned in core_budget_test.go.
	AgentCoreBudget       = 13 * 1024
	AgentLeaderCoreBudget = 28 * 1024
	// SupervisingSupplementBudget is what the supervising supplement (SupervisingCoreTools) may add to the Ordinary
	// and Space cores (#36518): the four tools' measured compact definitions (en render), nothing more: agent_read
	// 1,000 + agent_send 4,062 + agents_list 1,523 + supervision_finish 1,227 = 7,812 B at 4e8b8c2070.
	SupervisingSupplementBudget = 7_812
)

// SupervisingCoreBudget is scene's core budget with the supervising supplement, or SceneBudget for a scene that does
// not take it.
func SupervisingCoreBudget(scene Scene) int {
	if SupervisingSupplement(scene) {
		return SceneBudget(scene) + SupervisingSupplementBudget
	}
	return SceneBudget(scene)
}

// SceneBudget returns the pinned core byte budget for a folding scene, or 0 for scenes that do not use a new core
// (Background, Aside, Guest).
func SceneBudget(scene Scene) int {
	switch scene {
	case SceneMain:
		return MainCoreBudget
	case SceneLeader:
		return LeaderCoreBudget
	case SceneOrdinary:
		return OrdinaryCoreBudget
	case SceneSpace:
		return SpaceCoreBudget
	case SceneAgent:
		return AgentCoreBudget
	case SceneAgentLeader:
		return AgentLeaderCoreBudget
	default:
		return 0
	}
}

// foldingScene reports whether the folding policy owns the scene's core set. Background keeps its existing narrow
// list, Guest is never folded (design #23568), and Aside never reaches a listing: a side chat's listing resolves to its
// source's scene (#33555).
func foldingScene(scene Scene) bool {
	return SceneBudget(scene) > 0
}

// Stable role/tool-set string values shared with the assistant adapter (the wire role constants live in
// assistantwire; the adapter passes their string form so this package stays standard-library only).
const (
	roleMain         = "main"
	roleLeader       = "leader"
	roleBackground   = "background"
	toolSetSupervise = "supervise"
	toolSetAside     = "aside"
)

// ResolveScene is the pure scene classification for one mcp.tools reply. The assistant adapter gathers the facts
// from Service state: guest (caller or manager record), assistant (the query flag), asideListing (the aside
// policy), toolSet (the narrowed tool set context), role (the visibility role string, "" when unknown), space (the
// caller Space id, "" outside a Space) and names (the permitted tool names, used to detect a leader Agent's
// plan/review pair). It never reads sessions or imports a contract package. For a side chat's listing the adapter
// passes its source conversation's facts, so the side folds as its source (#33555); a side's own calls still
// resolve to SceneAside.
func ResolveScene(guest, assistant, asideListing bool, toolSet, role, space string, names []string) Scene {
	if guest {
		return SceneGuest
	}
	if !assistant {
		if slices.Contains(names, "task_plan") && slices.Contains(names, "task_review") {
			return SceneAgentLeader
		}
		return SceneAgent
	}
	switch toolSet {
	case toolSetSupervise:
		return SceneBackground
	case toolSetAside:
		return SceneAside
	}
	if asideListing {
		return SceneAside
	}
	switch role {
	case roleLeader:
		return SceneLeader
	case roleBackground:
		return SceneBackground
	case roleMain:
		return SceneMain
	}
	if space != "" {
		return SceneSpace
	}
	return SceneOrdinary
}
