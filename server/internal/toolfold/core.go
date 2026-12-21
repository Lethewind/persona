package toolfold

import (
	"encoding/json"
	"slices"
)

// Protocol tool names that carry the existing loading special cases. They are stable wire names; the page feature's
// own constant stays in the views component (assistant/views.PageToolName), while the loading policy's copy lives here
// with the rule.
const (
	// PageToolName is the Dashboards page tool (assistant/views/pages_tool.go). A page routine keeps it direct.
	PageToolName = "page"
	// SettingsToolName is the managed Settings tool (assistant/settings.ToolName). When deferral is active,
	// it is deferred even though the legacy core table lists it.
	SettingsToolName = "persona_settings"
)

// LegacyCoreTools are the tools assistant conversations call often (#7317), less the ones whose every call failed
// for want of setup. The Lark tools are listed under both of their names: the Lark extension's and the lark-cli
// connector's. New tools are deferred by default. The Task Kernel experiment adjusts the eager task tools in Decide.
//
// Moved verbatim from server/internal/assistant/tool_loading.go; the assistant root keeps a package alias so its
// existing call sites and pinned tests reference this single table.
var LegacyCoreTools = []string{
	"agent_archive", "agent_interrupt", "agent_read", "agent_send", "agent_start", "agent_supervise", "agents_list",
	"ask_user", "cancel_followup", "conversation_read", "conversation_send", "conversations_list", "interaction_answer",
	"kb_get", "kb_list", "kb_search", "kb_update", "lark_chats", "lark_image", "lark_messages", "lark_search", "larkcli_chats",
	"larkcli_messages", "larkcli_search", "list_followups", "machines_list", "model_profiles_list", "notify_user",
	"persona_settings", "schedule_followup", "schedule_routine", "supervision_finish", "task_plan", "task_review",
	"task_scope", "todo_get", "todo_list", "todo_update",
}

// LegacyLeaderCoreTools supplement the shared defaults for current direction supervisors. agent_transfer lets a lead
// hand off its own open tasks (#13192); Task Kernel moves it to discovery with the other less frequent tools.
var LegacyLeaderCoreTools = []string{"agent_transfer", "leader_progress", "todo_create", "ask_escalate", "direction_name"}

// WorkGuideTools are the operations taught by persona-work. Match built-in names exactly: an extension sharing a
// prefix must keep its own loading policy.
var WorkGuideTools = []string{
	"machines_list", "agents_list", "agent_read", "agent_send", "agent_start", "agent_interrupt", "agent_modes",
	"agent_switch", "agents_switch", "agent_archive", "agent_unarchive", "agent_autoname", "agent_autoname_receipt",
	"agent_supervise", "agent_transfer", "task_plan", "task_plan_withdraw", "task_scope", "task_retry",
	"task_start_screen", "task_start_keys", "task_review", "task_decided", "task_create", "task_update", "task_list", "task_get", "leader_progress", "direction_name",
	"todo_list", "todo_get", "todo_create", "todo_update", "todo_complete", "todo_reopen", "todo_delete", "concern_report",
	"personal_todo_list", "personal_todo_create", "personal_todo_update", "personal_todo_complete", "personal_todo_delegate",
	"conversations_list", "conversations_switch", "conversation_read", "conversation_rename", "conversation_tags_set", "conversation_new",
	"conversation_send", "conversation_archive", "conversation_unarchive", "repositories_list", "repository_get",
	"repository_add", "todo_repositories_get", "todo_repositories_set", "todo_repository_links_add", "todo_repository_links_set",
	// Agent-to-Agent: a conversation in a space hands work to its own Agents with a2a_sessions (presets) and a2a_send
	// (persona-work's delegate.md); listed only where the session gets them (sessionMCPToolsVisible).
	"a2a_sessions", "a2a_send", "a2a_get", "a2a_cancel", "a2a_read", "a2a_report",
}

// TaskKernelToolNames join the ordinary assistant catalog while the Task Kernel experiment is on. Existing planning,
// review and legacy to-do tools are registered independently.
var TaskKernelToolNames = []string{
	"task_list", "task_get", "task_create", "task_update", "task_complete", "task_reopen", "task_delete",
	"task_gates", "task_links", "task_decisions", "task_external_run",
}

// GrantSafeTools are Persona's own tools a clean scheduled round may call and still use its schedule's grant: each
// reads nothing written outside Persona (no mail, Inbox, web page, chat, agent transcript or file) and only says
// where work can run or plans it. Any other tool, built-in or not, keeps the card.
var GrantSafeTools = map[string]bool{
	"machines_list": true, "repositories_list": true, "repository_get": true, "todo_repositories_get": true, "notify_user": true,
}

// sceneCores are the fixed core sets for protocol-layer folding (#23568). Core returns a sorted copy so the
// advertised list is stable regardless of map or input order.
var sceneCores = map[Scene][]string{
	SceneMain: {
		"ask_user", "notify_user", "agents_list", "agent_read", "agent_send", "task_plan", "task_review",
		"todo_list", "todo_get", "todo_update", "kb_search", "kb_get", "conversations_list",
		"conversation_read", "conversation_send", "interaction_answer", "schedule_followup", "list_followups", "supervision_finish",
	},
	SceneLeader: {
		// Leaders also keep Agent starts, task review, progress, and to-do creation direct.
		"ask_user", "notify_user", "agents_list", "agent_read", "agent_send", "agent_start",
		"todo_list", "todo_get", "todo_update", "kb_search", "kb_get", "conversations_list",
		"conversation_read", "conversation_send", "interaction_answer", "schedule_followup", "list_followups", "supervision_finish",
		"task_plan", "task_review", "leader_progress", "todo_create",
	},
	SceneOrdinary: {
		"ask_user", "notify_user", "kb_search", "kb_get", "todo_list", "todo_get",
		"conversation_read", "conversation_send", "schedule_followup", "task_plan", "task_review",
	},
	SceneSpace: {
		"decisions_query",
		"ask_user", "notify_user", "kb_search", "kb_get", "todo_list", "todo_get",
		"conversation_read", "conversation_send", "schedule_followup", "space_state_update", "task_plan", "task_review",
	},
	SceneAgent: {
		// assistantwire.AgentOwnTools without the leader's task_plan/task_review.
		"report_to_supervisor", "todo_decisions", "todo_decision_add", "todo_bind_thread", "todo_visual",
		"agent_communication",
	},
	SceneAgentLeader: {
		// The full card-free AgentOwnTools set.
		"report_to_supervisor", "todo_decisions", "todo_decision_add", "todo_bind_thread", "todo_visual",
		"agent_communication", "task_plan", "task_review",
	},
}

// SupervisingCoreTools join an ordinary or Space conversation's core while it supervises an open task (#36518): every
// supervision wake-up reads its Agents and ends with supervision_finish, and folded, each call went through
// persona_tool_call, often after a persona_tools_search. Main and Leader cores hold them already.
var SupervisingCoreTools = []string{"agent_read", "agent_send", "agents_list", "supervision_finish"}

// SupervisingSupplement reports whether scene's core takes SupervisingCoreTools while its conversation supervises an
// open task.
func SupervisingSupplement(scene Scene) bool { return scene == SceneOrdinary || scene == SceneSpace }

// CoreFor is Core with SupervisingCoreTools added when supervising and the scene takes the supplement, sorted by name.
func CoreFor(scene Scene, supervising bool) []string {
	out := Core(scene)
	if out == nil || !supervising || !SupervisingSupplement(scene) {
		return out
	}
	for _, name := range SupervisingCoreTools {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// FoldCallableCore reports whether persona_tool_call still dispatches a direct core tool: the supervising supplement
// comes and goes with the conversation's open tasks, and a client that listed tools before it came keeps its list
// (Antigravity refuses a name missing from it), so the fold stays its way to these tools (#36518).
func FoldCallableCore(name string) bool { return slices.Contains(SupervisingCoreTools, name) }

// Core returns the fixed direct-connect core set for a folding scene, sorted by name. It returns nil for scenes
// without a new core (Background, Aside, Guest), whose existing narrow semantics are unchanged (a side chat's listing
// uses its source's scene, #33555).
func Core(scene Scene) []string {
	raw, ok := sceneCores[scene]
	if !ok {
		return nil
	}
	out := slices.Clone(raw)
	slices.Sort(out)
	return out
}

// CoreList returns the scene core in its declared order.
func CoreList(scene Scene) []string {
	return sceneCores[scene]
}

// Input is the facts one folding decision needs. Build it with NewInput and the With* options; the zero value is
// the safe legacy decision with no names.
type Input struct {
	scene        Scene
	names        []string // the session's permitted tool names, in list order (after visibility filtering)
	sizes        map[string]int
	sensitivity  func(string) Sensitivity
	pinOverrides map[string]bool // explicit per-tool eager marks for this scene
	folding      bool            // assistant.tool_folding: false uses the legacy loading policy
	loadAll      bool            // assistant.load_all_tools: force every tool direct
	taskKernel   bool            // Settings.TasksKernel experiment
	pageRoutine  bool            // this session is a Page routine (keeps the page tool direct)
	leader       bool            // this session is a direction leader (legacy leader supplement)
	guide        bool            // the Work Guide lab is active for this reply
	cleanRound   bool            // this is a clean scheduled grant round
	deferring    bool            // legacy rule: the caller's deferring flag after load_all clearing
	supervising  bool            // the conversation supervises an open task (the supervising supplement, #36518)
}

// Option configures an Input.
type Option func(*Input)

// NewInput assembles a decision input. names are the ordered permitted tool names; scene is the derived scene (used
// by the folding path; the legacy path keeps its own role facts).
func NewInput(scene Scene, names []string, opts ...Option) Input {
	in := Input{scene: scene, names: names}
	for _, opt := range opts {
		opt(&in)
	}
	return in
}

// WithFolding selects the scene-core folding policy instead of the legacy rule.
func WithFolding(on bool) Option { return func(in *Input) { in.folding = on } }

// WithLoadAll sets assistant.load_all_tools.
func WithLoadAll(on bool) Option { return func(in *Input) { in.loadAll = on } }

// WithTaskKernel sets the Task Kernel experiment flag.
func WithTaskKernel(on bool) Option { return func(in *Input) { in.taskKernel = on } }

// WithPageRoutine marks a Page routine session.
func WithPageRoutine(on bool) Option { return func(in *Input) { in.pageRoutine = on } }

// WithLeader marks a direction leader session (legacy leader core supplement).
func WithLeader(on bool) Option { return func(in *Input) { in.leader = on } }

// WithGuide sets the active Work Guide marking.
func WithGuide(on bool) Option { return func(in *Input) { in.guide = on } }

// WithCleanRound marks a clean scheduled grant round.
func WithCleanRound(on bool) Option { return func(in *Input) { in.cleanRound = on } }

// WithDeferring sets the legacy caller deferring flag (after load_all clearing, as the old loop used).
func WithDeferring(on bool) Option { return func(in *Input) { in.deferring = on } }

// WithSupervising marks a conversation that supervises at least one open task, as the to-do book's
// OwnsOpenSupervision reports it; a failed read keeps the scene's own core (#36518).
func WithSupervising(owns bool, err error) Option {
	return func(in *Input) { in.supervising = owns && err == nil }
}

// WithSizes supplies per-tool compact definition byte sizes for the folding budget gate.
func WithSizes(sizes map[string]int) Option { return func(in *Input) { in.sizes = sizes } }

// WithSensitivity supplies the extension manifest sensitivity declaration callback (nil means built-in classes only).
func WithSensitivity(f func(string) Sensitivity) Option {
	return func(in *Input) { in.sensitivity = f }
}

// WithPinOverrides changes the scene's default loading marks. A fold wins if both lists name the same tool.
// Overrides apply only to permitted tools in folding scenes and cannot make an S2 tool eager.
func WithPinOverrides(pinned, folded []string) Option {
	return func(in *Input) {
		if len(pinned)+len(folded) == 0 {
			return
		}
		in.pinOverrides = toSet(pinned)
		for _, name := range folded {
			in.pinOverrides[name] = false
		}
	}
}

// Plan is the decision for one ordered tool list. The adapter applies DeferAt/WorkGuideAt to its cloned proto.Tool
// slice; Fold tells the wire layer whether the new folding advertisement is engaged.
type Plan struct {
	fold      bool
	eager     []string // names kept direct (DeferLoading=false), in input order
	folded    []string // names deferred, in input order
	workGuide []string // names flagged WorkGuideTool, in input order
	deferAt   []bool
	guideAt   []bool
	pinAt     []bool
}

// Fold reports whether the folding policy is engaged for this reply. False means the output follows the legacy
// rule (switch off, load_all, or a scene without a new core), or the entire permitted list fits and stays direct.
func (p Plan) Fold() bool { return p.fold }

// EagerNames returns the direct-connect names in input order.
func (p Plan) EagerNames() []string { return slices.Clone(p.eager) }

// FoldedNames returns the deferred names in input order.
func (p Plan) FoldedNames() []string { return slices.Clone(p.folded) }

// WorkGuideNames returns the WorkGuide-flagged names in input order.
func (p Plan) WorkGuideNames() []string { return slices.Clone(p.workGuide) }

// DeferAt reports the DeferLoading mark for the tool at index i (aligned with Input.Names).
func (p Plan) DeferAt(i int) bool { return i >= 0 && i < len(p.deferAt) && p.deferAt[i] }

// WorkGuideAt reports the WorkGuideTool mark for the tool at index i.
func (p Plan) WorkGuideAt(i int) bool { return i >= 0 && i < len(p.guideAt) && p.guideAt[i] }

// PinnedAt reports an explicit eager choice accepted by this scene after the sensitivity check.
func (p Plan) PinnedAt(i int) bool { return i >= 0 && i < len(p.pinAt) && p.pinAt[i] }

// Decide computes the loading marks for one reply. With Folding unset it uses the legacy loading policy;
// with Folding set it applies the scene core sets and the budget/load_all gates (the manager supplies the scene; the protocol
// layer exposes the meta-tools).
func Decide(in Input) Plan {
	n := len(in.names)
	p := Plan{deferAt: make([]bool, n), guideAt: make([]bool, n)}
	if !in.folding {
		for i, name := range in.names {
			eager := legacyBaseEager(name, in)
			eager = applySpecialCases(name, eager, in, in.deferring)
			deferLoading := in.deferring && !eager
			guide := workGuideMark(name, in)
			p.record(i, name, deferLoading, guide)
		}
		return p
	}
	// Folding mode.
	if len(in.pinOverrides) > 0 {
		p.pinAt = make([]bool, n)
	}
	if in.loadAll {
		// assistant.load_all_tools forces every tool direct and never folds.
		for i, name := range in.names {
			p.record(i, name, false, workGuideMark(name, in))
			if in.pinOverrides[name] && SensitivityOf(name, in.sensitivity) != SensitivityHigh {
				p.pinAt[i] = true
			}
		}
		return p
	}
	if !foldingScene(in.scene) {
		// Background/Guest keep their existing narrow/guest semantics: the legacy marks with the derived facts. A side
		// chat's listing arrives with its source's scene (#33555).
		for i, name := range in.names {
			eager := legacyBaseEager(name, in)
			eager = applySpecialCases(name, eager, in, in.deferring)
			p.record(i, name, in.deferring && !eager, workGuideMark(name, in))
		}
		return p
	}
	total, covered := coveredSizes(in.names, in.sizes)
	fits := covered && total <= SceneBudget(in.scene)
	p.fold = !fits
	var core map[string]bool
	if !fits {
		core = toSet(CoreFor(in.scene, in.supervising))
	}
	for i, name := range in.names {
		eager := fits || applySpecialCases(name, core[name] || (in.pageRoutine && name == PageToolName), in, true)
		if override, ok := in.pinOverrides[name]; ok {
			eager = override
		}
		// Keep S2 folded even if it was pinned before a manifest update or the catalog fits the budget.
		if SensitivityOf(name, in.sensitivity) == SensitivityHigh {
			eager = false
		}
		p.fold = p.fold || !eager
		p.record(i, name, !eager, workGuideMark(name, in))
		if eager && in.pinOverrides[name] {
			p.pinAt[i] = true
		}
	}
	return p
}

// record stores one index's marks and appends the name to the matching ordered lists.
func (p *Plan) record(i int, name string, deferLoading, guide bool) {
	p.deferAt[i] = deferLoading
	p.guideAt[i] = guide
	if deferLoading {
		p.folded = append(p.folded, name)
	} else {
		p.eager = append(p.eager, name)
	}
	if guide {
		p.workGuide = append(p.workGuide, name)
	}
}

// legacyBaseEager is the pre-ST1 base eager membership before the Settings and Task Kernel adjustments.
func legacyBaseEager(name string, in Input) bool {
	return slices.Contains(LegacyCoreTools, name) ||
		(in.leader && slices.Contains(LegacyLeaderCoreTools, name)) ||
		(in.pageRoutine && name == PageToolName)
}

// applySpecialCases applies the Settings and Task Kernel adjustments. active is the
// deferral gate the old loop used (the post-loadAll deferring flag on the legacy path; true while a folding plan
// actually marks tools).
func applySpecialCases(name string, eager bool, in Input, active bool) bool {
	if name == SettingsToolName {
		eager = false
	}
	if active && in.taskKernel {
		switch name {
		case "task_list", "task_get", "task_create", "task_update":
			eager = true
		case "agent_archive", "agent_supervise", "agent_transfer", "direction_name",
			"task_scope", "todo_get", "todo_list", "todo_update", "todo_create":
			eager = false
		}
	}
	return eager
}

// workGuideMark is the migrated WorkGuideTool expression.
func workGuideMark(name string, in Input) bool {
	return in.guide &&
		(slices.Contains(WorkGuideTools, name) || (in.taskKernel && slices.Contains(TaskKernelToolNames, name))) &&
		!(in.cleanRound && (name == "task_plan" || GrantSafeTools[name]))
}

// coveredSizes sums per-tool definition bytes and reports whether every name has a positive measured size. The
// folding budget gate only exempts a list when coverage is complete, so a caller that omits sizes cannot accidentally
// disable folding.
func coveredSizes(names []string, sizes map[string]int) (total int, covered bool) {
	if len(sizes) == 0 {
		return 0, false
	}
	for _, name := range names {
		sz, ok := sizes[name]
		if !ok || sz <= 0 {
			return total, false
		}
		total += sz
	}
	return total, true
}

// DefinitionBytes is the compact {"name","description","inputSchema"} JSON size of one tool definition, the same
// unit the scene core byte budgets and the manager's folding budget gate use (the budget tests measure the real
// prompts.Tool definitions with it).
func DefinitionBytes(name, description string, schema []byte) int {
	raw, err := json.Marshal(struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}{Name: name, Description: description, InputSchema: schema})
	if err != nil {
		return len(name) + len(description) + len(schema)
	}
	return len(raw)
}

func toSet(names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[name] = true
	}
	return out
}
