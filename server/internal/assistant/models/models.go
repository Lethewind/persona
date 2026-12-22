package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistant/models/staleread"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// The model configuration (docs/assistant/model-config.md) is the assistant's: the purpose records (settings
// model_config.<id>), the providers added in Persona with their keys sealed (models_launchers.go), the hidden ~/.zshrc
// launchers. Only the assistant reads and writes them; the hub hands over what the machines and the plugins have, and
// asks only what its plugins need (models_hub.go). Every model call is made from here, with the keys only the
// assistant opens.

// The Claude profiles GET /model-config offers for the main chat's new conversations (#4633): Persona's own profile
// (the default, stored as none) or this computer's existing Claude Code setup, resolved as the node resolves
// config_dir "legacy" (docs/assistant/assistant.md). Selecting one copies nothing between profiles.
const (
	assistantConfigDirPrivate = "private"
	AssistantConfigDirLegacy  = "legacy"
)

var assistantConfigDirs = []string{assistantConfigDirPrivate, AssistantConfigDirLegacy}

type ModelRecord struct {
	Revision int64                      `json:"revision"`
	Binding  assistantwire.ModelBinding `json:"binding"`
	// Candidates is the purpose's optional ordered model fallback setting (model_candidates.go).
	Candidates *CandidateSetting `json:"candidates,omitempty"`
	// Fallbacks is a launcher purpose's optional ordered backup model chain (launcher_fallbacks.go).
	// Stored as a pointer so ModelRecord remains comparable.
	Fallbacks *[]assistantwire.PurposeFallbackBinding `json:"fallbacks,omitempty"`
	// Role holds the supplementary fields of assistant.supervise. Its launch binding is Binding above.
	Role *supervisionRole `json:"role,omitempty"`
	// Pool is an optional node execution pool reference (purpose_pools.go), active when the execution-pools module is on.
	Pool proto.ExecutionPoolID `json:"pool,omitempty"`
}

// ModelProvider is one provider as Settings › Model configuration offers it: never its key.
type ModelProvider struct {
	ID              string                  `json:"id"`
	Name            string                  `json:"name"`
	Kind            string                  `json:"kind"`
	Source          string                  `json:"source,omitempty"`
	Agent           string                  `json:"agent,omitempty"`
	API             string                  `json:"api,omitempty"`
	ChatEffort      bool                    `json:"chat_effort,omitempty"`
	Effort          string                  `json:"effort,omitempty"`
	Model           string                  `json:"model,omitempty"`
	Machines        []string                `json:"machines,omitempty"`
	Hidden          bool                    `json:"hidden,omitempty"`
	HasKey          bool                    `json:"has_key,omitempty"`
	Fallbacks       []proto.FallbackTarget  `json:"fallbacks,omitempty"`
	PermissionModes proto.PermissionModeSet `json:"permission_modes,omitempty"`
	Models          []proto.ProviderModel   `json:"models,omitempty"`
	ModelSync       *gatewayModelSync       `json:"model_sync,omitempty"`
	// ModelEfforts are exact API capabilities known to the request encoder. They can be used before discovery.
	ModelEfforts map[string][]string `json:"model_efforts,omitempty"`
	ModelAliases map[string]string   `json:"model_aliases,omitempty"`
	Status       string              `json:"status,omitempty"`
	// Internal provenance for model.run, assistant, and inbox compatibility checks (never serialized).
	builtinCompanion         bool
	modelRun                 bool // the node answers model.run for this runtime launcher (proto.Launcher.ModelRun)
	companionMachines        []string
	modelRunMachines         []string
	assistantMachines        []string
	assistantCheckedMachines []string
	inboxMachines            []string
	guestMachines            []string
}

type ModelChoice = assistantwire.ModelChoice

type modelUse struct {
	Name string `json:"name"`
}

// ModelPurpose is one purpose (a category, or a use under one) with what it runs on.
type ModelPurpose struct {
	ID         string     `json:"id"`
	CategoryID string     `json:"category_id,omitempty"`
	Uses       []modelUse `json:"uses,omitempty"`
	Name       string     `json:"name"`
	// Description is what the use is for, in a sentence in the request's language (#5086): wording only, it names no
	// model and changes no binding. Built-in uses have one; a scheduled task's own, an extension's and a plugin's do not.
	Description          string                                 `json:"description,omitempty"`
	Group                string                                 `json:"group"`
	Kind                 string                                 `json:"kind"`
	Launch               string                                 `json:"launch,omitempty"` // derived from the purpose, never stored or edited
	Parent               string                                 `json:"parent,omitempty"`
	MachineID            string                                 `json:"machine_id,omitempty"`
	Override             assistantwire.ModelBinding             `json:"override"`
	Effective            assistantwire.ModelBinding             `json:"effective"`
	EffectiveResolved    *resolvedBinding                       `json:"effective_resolved,omitempty"`
	EffectivePermission  *resolvedPermission                    `json:"effective_permission,omitempty"`
	Inheritance          *assistantwire.ModelPurposeInheritance `json:"inheritance,omitempty"`
	Revision             int64                                  `json:"revision"`
	InheritedFrom        string                                 `json:"inherited_from,omitempty"`
	APIWarning           string                                 `json:"api_warning,omitempty"`
	Status               string                                 `json:"status,omitempty"`
	ProviderIncompatible bool                                   `json:"provider_incompatible,omitempty"`
	Limit                *ai.Pause                              `json:"limit,omitempty"` // the connection is held: quota used up or busy (ai/limit.go)
	Fields               []string                               `json:"fields"`
	ProviderIDs          []string                               `json:"provider_ids"`
	ConfigDirs           []string                               `json:"config_dirs,omitempty"` // assistant only: the profiles its new conversations can start in
	// Candidates is an API purpose's ordered fallback editor (model_candidates.go). An extension also sees its
	// recently requested lists; a built-in purpose starts with only its binding.
	Candidates *modelCandidates `json:"candidates,omitempty"`
	// Fallbacks is a launcher purpose's optional ordered backup model chain (launcher_fallbacks.go), omitted when unset.
	Fallbacks []assistantwire.PurposeFallbackBinding `json:"fallbacks,omitempty"`
	// Usage is what the purpose's calls of the last 7 days added up to (model_usage.go); the list only, none without calls.
	Usage *db.ModelUsage `json:"usage,omitempty"`
	// Circuit is the live sliding-window error-rate health of an API purpose (purpose_circuit.go), omitted when untouched.
	Circuit *assistantwire.PurposeModelHealth `json:"circuit,omitempty"`
	// Pool is the node execution pool reference saved on this purpose, omitted when unset or when execution-pools is off.
	Pool proto.ExecutionPoolID `json:"pool,omitempty"`
	// CanDisable: the owner may switch this purpose off on its own (assistantwire.PurposeCanDisable); Disabled: it is.
	// A switched-off purpose makes no calls; its callers go on as they do without a model (triage_operations.go).
	CanDisable bool `json:"can_disable,omitempty"`
	Disabled   bool `json:"disabled,omitempty"`

	// Parent and CategoryID describe the legacy catalog. These are the two edges used to evaluate the model.
	modelParent string
	recordOwner string // empty when the purpose owns its record
}

// LaunchForm is the purpose's execution form, independent of its provider.
// API and plugin purposes never launch a process, even when their parent does.
func (p ModelPurpose) LaunchForm() string {
	if p.Kind != "launcher" {
		return ""
	}
	for _, id := range []string{p.ID, p.Parent} {
		switch id {
		case "assistant", "schedule", "inbox.agent", "lark.agent":
			return "headless"
		case "agent.new", PurposeReviewCode:
			return "engine"
		}
		if strings.HasPrefix(id, "task.") {
			return "headless"
		}
	}
	return ""
}

// ModelCategoryIDs is the legacy catalog and profile order. Membership does not define model inheritance.
var ModelCategoryIDs = []string{"assistant", "agent.new", "kb", "inbox.triage", "agent.delegate", "translate"}

// The catalog also includes the uses set apart from their category: the opt-in overrides of Agents (agentsOverride),
// in the order of Agents' uses, then the background supervisor's (#5806), then the In-meeting conversation's and
// Meeting minutes' (#7980), then Main chat and Code review (review.code), last so the rows the apps drew before each
// was listed keep their order; category-default assignment and model profiles must not write them.
var ModelConfigIDs = append(slices.Clone(ModelCategoryIDs), PurposeAgent, PurposeLarkAgent, PurposeLarkxGuest, PurposeSupervise, kb.PurposeMeetingRoom, kb.PurposeMeetingMinutes, PurposeMain, PurposeReviewCode, PurposeReviewPlan)

// AgentsOverride: a use of Agents the user may set apart (the AI twin, #4232). Lark /agent keeps its own record and
// storage namespace but follows the conversation defaults, so it is not an Agents override.
func AgentsOverride(id string) bool { return id == PurposeAgent }

const PurposeMain = dispatchcap.PurposeMain

// LockModels remains for scheduled task grants and orphan task cleanup. Other callers use
// ReadBinding and conditional edits owned by this component.
func (c *Component) LockModels() { c.models.Mu.Lock() }

// UnlockModels releases the scheduled task configuration lock.
func (c *Component) UnlockModels() { c.models.Mu.Unlock() }

// SetModelsSecret is the key the models seal launcher keys and derive channel key fingerprints with (secret.key).
func (c *Component) SetModelsSecret(k *secretkey.Box) { c.models.secret = k }

// PVactSigningKey derives the Feishu pvact callback HMAC key from the models secret box; nil (fail closed) when
// the box or the derivation is unavailable. Kept here so the assistant root needs no extra Service field.
func (c *Component) PVactSigningKey() []byte {
	if c == nil || c.models.secret == nil {
		return nil
	}
	key, err := c.models.secret.Derive("persona pvact callback v1", 32)
	if err != nil {
		return nil
	}
	return key
}

// SettingsView is what the models read of the assistant's settings (the root's Settings, in effect): the root builds it
// with NewSettingsView (modelSettings). Its fields are the models' own to read.
type SettingsView struct {
	// machineID is the assistant's own computer.
	machineID string
	// main is the main conversation, and mainRouteMachine the computer it runs on.
	main, mainRouteMachine string
	// launcher is the main chat's launcher.
	launcher string
	// defaultPermissionMode is new conversations' permission mode ("": the built-in default).
	defaultPermissionMode string
	// limitFallbacks are the launchers a usage limit falls back to, as saved (CleanLimitFallbacks cleans them).
	limitFallbacks          []string
	automaticLimitFallbacks bool

	collaborationRoles bool
}

// NewSettingsView is the settings the models read: the assistant's own computer, the main conversation and the
// computer it runs on, the main chat's launcher, new conversations' permission mode and the usage-limit fallbacks.
func NewSettingsView(machineID, main, mainRouteMachine, launcher, defaultPermissionMode string, limitFallbacks []string, collaborationRoles bool) SettingsView {
	return SettingsView{machineID: machineID, main: main, mainRouteMachine: mainRouteMachine, launcher: launcher,
		defaultPermissionMode: defaultPermissionMode, limitFallbacks: limitFallbacks, collaborationRoles: collaborationRoles}
}

func (view SettingsView) WithAutomaticLimitFallbacks(enabled bool) SettingsView {
	view.automaticLimitFallbacks = enabled
	return view
}

// The purposes the rest of the assistant runs its models under, declared with the list that names them.
const (
	PurposeAgent = dispatchcap.PurposeAgent // the inbox's model 3: the AI twin's own conversation (a launcher)
	// PurposeTranslate translates mail and short texts (translation, internal/assistant/inboxtranslate).
	PurposeTranslate = "translate"
	// PurposeCaptureSort is the model use that sorts and tags a capture: Sorting's model until it is given its own.
	PurposeCaptureSort = "capture.sort"
	// PurposeInfoTag is the model use that tags: Sorting's model, always.
	PurposeInfoTag = "info.tag"
	// PurposeLarkAgent is the model purpose the Feishu plugin's /agent conversations run under.
	PurposeLarkAgent = "lark.agent"
	// PurposeLarkxGuest is the model purpose the allowlisted private-chat guest research sessions run under.
	// It inherits the conversation defaults but can be set apart so visitor research uses a bounded,
	// cost-appropriate model without changing the owner's main chat.
	PurposeLarkxGuest = "larkx.guest"
	// PurposeSuggestNext is the small model that proposes a next message for a watched chat (suggest_next.go).
	PurposeSuggestNext = "suggest.next"
	// PurposeSupervise is the model purpose the background supervisor runs under; it inherits the main chat's.
	PurposeSupervise = dispatchcap.PurposeSupervise
	// PurposeTimelineImportance judges a chat timeline's highlights (assistant/views/timeline_importance.go).
	PurposeTimelineImportance = "timeline.importance"
	// PurposeOrganize proposes groups for recent Persona chats from their titles (assistant/convorganize, #32854).
	PurposeOrganize = "assistant.organize"
	// PurposeReviewCode is the opt-in model purpose for independent code reviews.
	PurposeReviewCode = "review.code"
	// PurposeReviewPlan is the opt-in direct-API model purpose for second opinions on plans and decisions.
	PurposeReviewPlan = "review.plan"
	// PurposeOutboundCompose is the stateless, tool-free API model purpose for outbound message composition.
	PurposeOutboundCompose = assistantwire.PurposeOutboundCompose
)

// inheritedModelPurpose gives a purpose its own record and the legacy grouping used for this model parent.
func inheritedModelPurpose(p ModelPurpose, parent string) ModelPurpose {
	p.modelParent, p.Parent = parent, parent
	return p
}

// sharedModelPurpose defines a read-only use of a category's record.
func sharedModelPurpose(p ModelPurpose, category string) ModelPurpose {
	p.recordOwner = category
	return inheritedModelPurpose(p, category)
}

// ModelPurposes are the uses; Name, Group and Uses hold catalog names (assistant-models), read in a language by
// localized.
var ModelPurposes = []ModelPurpose{
	{ID: "assistant", Group: "group_default", Kind: "launcher", ConfigDirs: assistantConfigDirs, Uses: []modelUse{{Name: "use_chat"}, {Name: "use_schedule"}, {Name: "use_meeting_room"}, {Name: "use_lark_agent"}}},
	{ID: "agent.new", Group: "group_default", Kind: "launcher", Uses: []modelUse{{Name: "use_new_agent"}, {Name: "use_inbox_agent"}}},
	{ID: "kb", Group: "group_default", Kind: "api", Uses: []modelUse{{Name: "use_draft"}, {Name: "use_knowledge"}, {Name: "use_projects"}, {Name: "use_titles"},
		{Name: "use_meeting_minutes"}, {Name: "use_meeting_answer"}}},
	{ID: "inbox.triage", Group: "group_default", Kind: "api", Uses: []modelUse{{Name: "use_triage"}, {Name: "use_importance"}, {Name: "use_reply_or_agent"}}, modelParent: "kb"},
	// "Answering agents' questions" (delegate.go) is a category of its own, so it can run on a stronger model than the triage's (#3029).
	{ID: "agent.delegate", Group: "group_default", Kind: "api", Uses: []modelUse{{Name: "use_delegate"}}, modelParent: "inbox.triage"},
	{ID: PurposeTranslate, Group: "group_default", Kind: "api", Uses: []modelUse{{Name: "use_translate"}}, modelParent: "inbox.triage"},
	inheritedModelPurpose(ModelPurpose{ID: "inbox.agent", Group: "group_agents", Kind: "launcher"}, "agent.new"),
	// larkx's /agent and self-mention conversations run as ordinary assistant conversations unless this is set apart.
	// It follows the conversation defaults, not interactive Agents: the unified channel pipeline already ran these
	// on assistant before the purpose was connected (#25834).
	inheritedModelPurpose(ModelPurpose{ID: PurposeLarkAgent, Group: "group_agents", Kind: "launcher"}, "assistant"),
	// Allowlisted private-DM visitor research guests run the same isolated Claude Code launcher but may be bound to
	// their own model/effort; empty binding follows Conversation defaults like lark.agent.
	inheritedModelPurpose(ModelPurpose{ID: PurposeLarkxGuest, Group: "group_agents", Kind: "launcher"}, "assistant"),
	sharedModelPurpose(ModelPurpose{ID: "inbox.judge", Group: "group_triage", Kind: "api"}, "inbox.triage"),
	sharedModelPurpose(ModelPurpose{ID: "agent.triage", Group: "group_triage", Kind: "api"}, "inbox.triage"),
	// Tagging what a conversation says with information categories (info_tag.go, #13246): short calls with no tools,
	// always on Sorting's model.
	sharedModelPurpose(ModelPurpose{ID: PurposeInfoTag, Group: "group_triage", Kind: "api"}, "inbox.triage"),
	// Sorting a quick capture into a track and tagging it, in one call (assistant/captures/capture_sort.go, #13502):
	// Sorting's model until it is given its own.
	sharedModelPurpose(ModelPurpose{ID: PurposeCaptureSort, Group: "group_triage", Kind: "api"}, "inbox.triage"),
	// Judging which conversation turns set direction or reach a conclusion for timeline highlights
	// (assistant/views/timeline_importance.go, #18813): short calls with no tools, always on Sorting's model.
	sharedModelPurpose(ModelPurpose{ID: PurposeTimelineImportance, Group: "group_triage", Kind: "api"}, "inbox.triage"),
	// Proposing groups for the recent Persona chats from their titles (assistant/convorganize, #32854): one short call
	// with no tools when the owner asks, always on Sorting's model.
	sharedModelPurpose(ModelPurpose{ID: PurposeOrganize, Group: "group_triage", Kind: "api"}, "inbox.triage"),
	// The owner-words triage (ownerwords/triage): Sorting's model until it is given its own (OwnModelRecord, #28773).
	inheritedModelPurpose(ModelPurpose{ID: assistantwire.PurposeOwnerWordsTriage, Group: "group_triage", Kind: "api"}, "inbox.triage"),
	// Sorting's operations (triage_operations.go): each with its own record and its own count, on Sorting's model
	// until it is given its own.
	triageOperation(assistantwire.PurposeInboxTriageItem),
	triageOperation(assistantwire.PurposeInboxTriageGroup),
	triageOperation(assistantwire.PurposeInboxTriageRecheck),
	triageOperation(assistantwire.PurposeInboxTriagePromise),
	triageOperation(assistantwire.PurposeInboxTriageTitle),
	triageOperation(assistantwire.PurposeInboxTriageRoute),
	triageOperation(assistantwire.PurposeAgentNaming),
	sharedModelPurpose(ModelPurpose{ID: assistantwire.PurposeOwnerWordsProgressRead, Group: "group_processing", Kind: "api"}, "kb"), // ownerwords/progress
	sharedModelPurpose(ModelPurpose{ID: "inbox.draft", Group: "group_processing", Kind: "api"}, "kb"),
	sharedModelPurpose(ModelPurpose{ID: "kb.compress", Group: "group_processing", Kind: "api"}, "kb"),
	sharedModelPurpose(ModelPurpose{ID: "kb.project", Group: "group_processing", Kind: "api"}, "kb"),
	sharedModelPurpose(ModelPurpose{ID: "kb.dedupe", Group: "group_processing", Kind: "api"}, "kb"),
	sharedModelPurpose(ModelPurpose{ID: "kb.items", Group: "group_processing", Kind: "api"}, "kb"),
	sharedModelPurpose(ModelPurpose{ID: "kb.moments", Group: "group_processing", Kind: "api"}, "kb"),
	sharedModelPurpose(ModelPurpose{ID: "kb.topics", Group: "group_processing", Kind: "api"}, "kb"), // knowledge points by topic (kb/topics.go)
	sharedModelPurpose(ModelPurpose{ID: "assistant.title", Group: "group_processing", Kind: "api"}, "kb"),
	sharedModelPurpose(ModelPurpose{ID: "assistant.route", Group: "group_processing", Kind: "api"}, "kb"), // Suggest a supervisor for a new agent (agent_route.go).
	sharedModelPurpose(ModelPurpose{ID: "agent.title", Group: "group_processing", Kind: "api"}, "kb"),
	sharedModelPurpose(ModelPurpose{ID: "todo.title", Group: "group_processing", Kind: "api"}, "kb"), // a task's todo (assistant/todo_titles.go)
	// A meeting or note named while it records (kb/recording_title.go, #8873): a few short calls a recording.
	sharedModelPurpose(ModelPurpose{ID: recordingwire.PurposeMeetingTitle, Group: "group_processing", Kind: "api"}, "kb"),
	// Drafting a source subscription's recipe, called by the manager (models.purpose_complete, #2040).
	sharedModelPurpose(ModelPurpose{ID: assistantwire.PurposeSubscriptionRecipe, Group: "group_processing", Kind: "api"}, "kb"),
	// Answers to the questions asked in an attended meeting (meeting_ask.go): one call with no tools, from meeting material only.
	// A use of Information processing even with the In-meeting conversation set apart: it answers when the room cannot.
	sharedModelPurpose(ModelPurpose{ID: kb.PurposeMeetingAnswer, Group: "group_processing", Kind: "api"}, "kb"),
	// A meeting's minutes (modules/recording/writers/minutes.go, #7980): Information processing's until they are given their own provider,
	// model or effort.
	inheritedModelPurpose(ModelPurpose{ID: kb.PurposeMeetingMinutes, Group: "group_processing", Kind: "api"}, "kb"),
	// The next-message suggestion over an empty composer (suggest_next.go, #4644): one short call with no tools after a turn.
	sharedModelPurpose(ModelPurpose{ID: PurposeSuggestNext, Group: "group_processing", Kind: "api"}, "kb"),
	// Stateless outbound message composer: Processing's model until it is given its own provider, model, or effort.
	inheritedModelPurpose(ModelPurpose{ID: PurposeOutboundCompose, Group: "group_processing", Kind: "api"}, "kb"),
	// Scheduled tasks (the morning briefing…) run in the assistant's directory with its instructions, memory and tools: they are the
	// assistant's conversations, on the main chat's model, not new Agents (#1544; #697 had them under Agents, plain Claude Code
	// by default, which is not logged in on every hub machine).
	sharedModelPurpose(ModelPurpose{ID: "schedule", Group: "group_assistant", Kind: "launcher"}, "assistant"),
	inheritedModelPurpose(ModelPurpose{ID: assistantwire.PurposeOwnerWordsProgress, Group: "group_assistant", Kind: "launcher"}, "assistant"), // ownerwords/progress
	// The background supervisor (supervise_background.go, #4927): the main chat's model until it is given its own, which
	// may be a cheaper or a stronger one. In the catalog the apps list (modelConfigIDs, #5806): each app that asked for
	// it by its own id draws it once, and one from before draws the row with the name sent here.
	inheritedModelPurpose(ModelPurpose{ID: PurposeSupervise, Group: "group_assistant", Kind: "launcher"}, "assistant"),
	// Main execution is independent of the defaults for new side conversations.
	inheritedModelPurpose(ModelPurpose{ID: PurposeMain, Group: "group_assistant", Kind: "launcher"}, "assistant"),
	// The room conversation of a recorded meeting (meeting_room.go, #7980): the main chat's launcher, model and effort
	// until it is given its own, Claude Code only and never a runtime (models_room.go).
	inheritedModelPurpose(ModelPurpose{ID: kb.PurposeMeetingRoom, Group: "group_assistant", Kind: "launcher"}, "assistant"),
	// Independent code reviews: opt-in launcher purpose, cross-machine and read-only compatible only.
	{ID: PurposeReviewCode, Group: "group_agents", Kind: "launcher", Uses: []modelUse{{Name: "use_review_code"}}},
	// Plan & decision second opinion: opt-in direct-API purpose, empty means disabled (never falls back to legacy.ai).
	{ID: PurposeReviewPlan, Group: "group_agents", Kind: "api", Uses: []modelUse{{Name: "use_review_plan"}}},
}

// OwnModelRecord: a use under a category that keeps a record of its own, so it can be set apart from the category:
// the opt-in overrides of Agents, a scheduled task's own use, the background supervisor's, the In-meeting
// conversation's and Meeting minutes' (#7980), and the owner-words triage's under Sorting (#28773: a batch of about
// 50k tokens that a model fit for Sorting's short calls may not answer). With nothing saved it follows its category.
func OwnModelRecord(id string) bool {
	if IsTaskPurpose(id) {
		return true
	}
	p, ok := builtinModelPurpose(id)
	return ok && p.Parent != "" && p.recordOwner == ""
}

// Mc is a assistant-models text in l.
func Mc(l i18n.Lang, name string, args ...i18n.Args) string {
	return i18n.T(l, "assistant-models."+name, args...)
}

// PurposeName is a built-in use's name in l.
func PurposeName(l i18n.Lang, id string) string {
	return Mc(l, "name_"+strings.ReplaceAll(id, ".", "_"))
}

// PurposeDescription is what a built-in use is for, in a sentence in l (assistant-models desc_<id>).
func PurposeDescription(l i18n.Lang, id string) string {
	return Mc(l, "desc_"+strings.ReplaceAll(id, ".", "_"))
}

// Localized is a built-in use's definition with its texts in l.
func (p ModelPurpose) Localized(l i18n.Lang) ModelPurpose {
	p.Name, p.Group, p.Description = PurposeName(l, p.ID), Mc(l, p.Group), PurposeDescription(l, p.ID)
	if len(p.Uses) > 0 {
		uses := make([]modelUse, len(p.Uses))
		for i, u := range p.Uses {
			uses[i] = modelUse{Name: Mc(l, u.Name)}
		}
		p.Uses = uses
	}
	return p
}

// RequestCtxLang is the language of what ctx is answering: the request's (http.go puts it in the context), else the
// user's.
func (c *Component) RequestCtxLang(ctx context.Context) i18n.Lang {
	return i18n.From(ctx).Or(c.host.Lang(ctx))
}

// IsTaskPurpose: a scheduled task's own use (task.<task id>).
func IsTaskPurpose(id string) bool { return strings.HasPrefix(id, "task.") }

// TaskModelPurpose describes a task's own model record and its conversation baseline on the execution machine.
func TaskModelPurpose(taskID, machine string) ModelPurpose {
	return inheritedModelPurpose(ModelPurpose{ID: "task." + taskID, CategoryID: "assistant", Kind: "launcher", MachineID: machine}, "assistant")
}

func extensionModelPurpose(id string) ModelPurpose {
	return inheritedModelPurpose(ModelPurpose{ID: id, CategoryID: "kb", Kind: "api"}, "kb")
}

func ModelCategoryID(id string) string {
	if IsTaskPurpose(id) {
		return "assistant"
	}
	if p, ok := builtinModelPurpose(id); ok && p.Parent != "" {
		return p.Parent
	}
	return id
}

var ErrModelPurposeNotFound = i18n.Err("assistant-models.err_purpose_not_found")

var ErrModelConflict = i18n.Err("assistant-models.err_conflict")

const (
	ModelKeyPrefix         = "model_config."
	ModelOverrideKeyPrefix = ModelKeyPrefix + "overrides.v1."
)

func ModelKey(id string) string { return ModelKeyPrefix + id }

// The AI twin, Lark /agent and a task's own use were retired with category-only settings. A fresh namespace keeps
// dormant records (model_config.inbox.agent, model_config.lark.agent, model_config.task.<id>) inert, including their
// revisions. Only a new user save creates such a record.
func ModelRecordKey(id string) string {
	if AgentsOverride(id) || id == PurposeLarkAgent || IsTaskPurpose(id) {
		return ModelOverrideKeyPrefix + id
	}
	return ModelKey(id)
}

func ModelRecordID(p ModelPurpose) string {
	return cmp.Or(p.recordOwner, p.ID)
}

// modelsState is the model configuration's: one change at a time, the key that seals the providers' keys, the
// launchers' model lists, the machines' ~/.zshrc launchers as last seen.
type modelsState struct {
	Mu sync.Mutex `json:"-"` // one change of the configuration at a time (and the test stores without compare-and-set)

	secret *secretkey.Box              // secret.key; a key made for this run only in tests
	quotas staleread.Cache[quotaEntry] // the launchers' quota (models_quota.go)

	CacheMu          sync.Mutex                        `json:"-"`
	CacheAt          map[string]time.Time              `json:"-"`
	Have             map[string]map[string]bool        `json:"-"` // machine \x00 launcher → its models (ids and what aliases resolve to)
	declared         map[string][]string               // machine \x00 launcher → every id the launcher declared (ids, resolved, aliases)
	aliases          map[string]map[string]string      // machine \x00 launcher → alias id → its resolved id
	defaults         map[string]string                 // machine \x00 launcher → its default model's resolved or own id
	RowsAt           map[string]time.Time              `json:"-"` // machine \x00 launcher (+\x00 purpose) → full row cache timestamp
	Rows             map[string][]proto.AgentModel     `json:"-"`
	modelRowsChanged time.Time                         // discards cache fills started before a gateway catalog change
	LocalDefaultsAt  map[string]time.Time              `json:"-"` // machine \x00 launcher (or \x00 agent:<name>) → LocalCLIDefault cache timestamp
	LocalDefaults    map[string]*proto.LocalCLIDefault `json:"-"`

	customMu     sync.Mutex // one change of the remembered typed ids at a time (models_custom.go)
	requestedMu  sync.Mutex // one change of the extensions' requested candidate lists at a time (model_candidates.go)
	discoveredMu sync.Mutex // serializes first-boot grandfathering and updates of execution.discovered_opt_in

	ZshrcMu           sync.Mutex                           `json:"-"`
	zshrcWrite        sync.Mutex                           // serialize source-scoped snapshot persistence without holding the reader lock
	ExternalRefresh   map[string]*externalDirectoryRefresh `json:"-"`
	Zshrc             map[string][]proto.Launcher          `json:"-"` // machine → its last-seen launchers (nil: no snapshot)
	ZshrcRefreshing   bool                                 `json:"-"` // one background refresh fills the last-seen snapshot at a time
	ZshrcRefreshAgain bool                                 `json:"-"` // a directory change or reconnect came during the refresh
	// ZshrcSync: how each machine's list came in the last time they were asked (设置 › 模型供应商's 各台电脑).
	ZshrcSync           map[string]LauncherSync `json:"-"`
	zshrcGen            uint64
	zshrcMissAt         time.Time
	zshrcMissStore      platform.Store
	zshrcMissComparable bool

	managedCache managedLaunchersCache

	launcherRecoveryAt  map[[2]string]time.Time // machine and launcher, guarded by ZshrcMu
	launcherRecoveryNow func() time.Time

	OwnMu sync.Mutex         `json:"-"`
	Own   map[string]OwnSeen `json:"-"` // machine + "/" + agent → its own service as the node said (models_launchers_scope.go)

	LauncherLists launcherlist.Cache `json:"-"` // per-(machine, host) launchers.list cache (assistant/launcherlist; its Host: models_launchers_list.go)
}

func (c *Component) ModelRecord(ctx context.Context, id string) (ModelRecord, error) {
	var r ModelRecord
	if st := c.host.Store(); st != nil {
		_, err := MemoSetting(ctx, st, ModelRecordKey(id), &r)
		return r, err
	}
	return r, nil
}

// SaveModelRecord writes purpose id's record if it is still at revision (the database compares and sets; the test
// stores without that rely on the caller holding models.mu).
func (c *Component) SaveModelRecord(ctx context.Context, id string, revision int64, b assistantwire.ModelBinding) error {
	return c.WriteModelRecord(ctx, id, revision, b, nil, false)
}

// WriteModelRecord is saveModelRecord that also sets a purpose's candidate setting when setCandidates (nil: no
// fallback list, or the extension's own list); otherwise the stored setting is kept.
func (c *Component) WriteModelRecord(ctx context.Context, id string, revision int64, b assistantwire.ModelBinding, candidates *CandidateSetting, setCandidates bool, pool ...*proto.ExecutionPoolID) error {
	var poolPatch *proto.ExecutionPoolID
	if len(pool) > 0 {
		poolPatch = pool[0]
	}
	return c.writeModelRecordSwitch(ctx, id, revision, b, candidates, setCandidates, nil, false, poolPatch, nil)
}

// writeModelRecordSwitch is WriteModelRecord that, with setFallbacks set, also updates a launcher purpose's ordered
// backup chain and, with disable set, switches purpose id off or back on in the same write (writeRecordAndSwitch).
func (c *Component) writeModelRecordSwitch(ctx context.Context, id string, revision int64, b assistantwire.ModelBinding, candidates *CandidateSetting, setCandidates bool, fallbacks []assistantwire.PurposeFallbackBinding, setFallbacks bool, poolPatch *proto.ExecutionPoolID, disable *bool) error {
	if err := checkExternalPurpose(b); err != nil {
		return err
	}
	st := c.host.Store()
	if st == nil {
		return i18n.Err("assistant-models.err_no_database")
	}
	r := ModelRecord{Revision: revision + 1, Binding: b, Candidates: candidates, Fallbacks: cloneFallbackSlicePtr(fallbacks)}
	if poolPatch != nil {
		r.Pool = *poolPatch
	}
	if id == PurposeSupervise || !setCandidates || !setFallbacks || (poolPatch == nil && poolPurpose(id)) {
		var old ModelRecord
		if _, err := st.Setting(ctx, ModelRecordKey(id), &old); err != nil {
			return err
		}
		if old.Revision != revision {
			return ErrModelConflict
		}
		if poolPatch == nil {
			r.Pool = old.Pool
		}
		if id == PurposeSupervise {
			if old.Role != nil {
				role := *old.Role
				if len(modelOverrideFields(b)) == 0 {
					role.Speed, role.Fallbacks = "", nil
				} else if b.Provider != old.Binding.Provider {
					role.Speed = ""
				}
				r.Role = &role
			}
		} else if !setCandidates {
			r.Candidates = old.Candidates // keep what the user decided about candidates
		}
		if !setFallbacks {
			r.Fallbacks = old.Fallbacks // keep what the user decided about launcher backup fallbacks
		}
	}
	if disable != nil {
		return c.writeRecordAndSwitch(ctx, st, id, revision, r, *disable)
	}
	if cas, ok := st.(interface {
		CompareSetting(context.Context, string, int64, any) (bool, error)
	}); ok {
		updated, err := cas.CompareSetting(ctx, ModelRecordKey(id), revision, r)
		if err != nil {
			return err
		}
		if !updated {
			return ErrModelConflict
		}
		return nil
	}
	var old ModelRecord
	if _, err := st.Setting(ctx, ModelRecordKey(id), &old); err != nil {
		return err
	}
	if old.Revision != revision {
		return ErrModelConflict
	}
	return st.PutSetting(ctx, ModelRecordKey(id), r)
}

// SaveModel is saveModelRecord at r's revision, one change at a time.
func (c *Component) SaveModel(ctx context.Context, id string, r ModelRecord) error {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	return c.SaveModelRecord(ctx, id, r.Revision, r.Binding)
}

func builtinModelPurpose(id string) (ModelPurpose, bool) {
	for _, p := range ModelPurposes {
		if p.ID == id {
			return p, true
		}
	}
	return ModelPurpose{}, false
}

func (c *Component) ModelPurposeDef(ctx context.Context, id string) (ModelPurpose, error) {
	l := c.RequestCtxLang(ctx)
	if p, ok := builtinModelPurpose(id); ok {
		p = p.Localized(l)
		p.CategoryID = cmp.Or(p.Parent, p.ID)
		if p.Kind == "launcher" && p.ID != "agent.new" && p.ID != PurposeReviewCode {
			p.MachineID = c.host.Settings(ctx).machineID
		}
		if p.ID == "inbox.agent" {
			h := c.host.Hello(ctx)
			if m := h.Models.InboxAgentMachine; m != "" && slices.Contains(h.Assistant.Machines, m) {
				p.MachineID = m
			}
		}
		return p, nil
	}
	if IsTaskPurpose(id) {
		tasks := c.host.TaskViews(ctx)
		if tasks == nil {
			return ModelPurpose{}, i18n.Err("assistant-models.err_read_tasks")
		}
		for _, t := range tasks {
			if id == "task."+t.ID {
				return c.catalogTaskPurpose(ctx, t), nil
			}
		}
	}
	if p, ok := c.ExtensionPurposeDef(ctx, id); ok { // an extension's own (model_rpc.go)
		return p, nil
	}
	if strings.HasPrefix(id, "plugin.") {
		for _, p := range c.voicePlugins(ctx) {
			if id == "plugin."+p.ID {
				return catalogPluginPurpose(l, id, p.Name), nil
			}
		}
	}
	return ModelPurpose{}, ErrModelPurposeNotFound
}

func (c *Component) catalogTaskPurpose(ctx context.Context, t assistantwire.TaskView) ModelPurpose {
	// A task's own conversation uses its execution machine. A conversation the task came from keeps its own launcher.
	machine := cmp.Or(t.ExecutionMachineID, c.host.Settings(ctx).machineID, t.MachineID)
	p := TaskModelPurpose(t.ID, machine)
	p.Name, p.Group = t.Label, Mc(c.RequestCtxLang(ctx), "group_assistant")
	return p
}

func catalogPluginPurpose(l i18n.Lang, id, name string) ModelPurpose {
	return ModelPurpose{ID: id, Name: name, Group: Mc(l, "group_extensions"), Kind: "plugin"}
}

// legacyModelConfig reads the connection from the merged manager config and hello, before any purpose overrides.
func (s *Component) legacyModelConfig(ctx context.Context, id string) ai.Config {
	if !fallback.IsKnownLegacyProvider(id) {
		return ai.Config{}
	}
	m := s.host.Hello(ctx).Models
	c := m.AI
	switch id {
	case "legacy.kb":
		if m.KBAI != nil {
			return m.KBAI.Over(c)
		}
		// KB historically falls back to the raw triage connection. Effective triage now follows KB.
		fallthrough
	case "legacy.triage":
		if m.TriageAI != nil {
			c = m.TriageAI.Over(c)
		}
	case "legacy.judge":
		if m.JudgeAI != nil {
			c = m.JudgeAI.Over(c)
		}
	}
	return c
}

// voicePlugins are the voice plugins and their models, as the hub has them (plugins.voice).
func (c *Component) voicePlugins(ctx context.Context) []assistantwire.VoicePlugin {
	var res struct {
		Plugins []assistantwire.VoicePlugin `json:"plugins"`
	}
	if err := c.host.AppCall(ctx, assistantwire.AppPlugins, assistantwire.PluginsVoice, map[string]any{}, &res); err != nil {
		c.host.Logf("assistant: voice plugins: %v", err)
	}
	return res.Plugins
}

// viewAgent is the CLI a launcher runs, its name telling when it says none.
func viewAgent(v LauncherView) string {
	if v.Agent == "" && slices.Contains([]string{"codex", "traex", "agy", "omp", "pi", "cursor"}, v.Name) {
		return v.Name
	}
	return v.Agent
}

func (c *Component) ModelProviders(ctx context.Context) []ModelProvider {
	launchers := c.ZshrcLaunchers(ctx, false)
	out := c.connectionProviders(ctx, launchers)
	if p, ok := c.claudeDesktopProvider(ctx, launchers, out); ok {
		out = append(out, p) // Agents' only (models_desktop.go)
	}
	for _, p := range c.voicePlugins(ctx) {
		models := make([]proto.ProviderModel, len(p.Models))
		for i, m := range p.Models {
			models[i] = proto.ProviderModel{ID: m.ID, Name: m.Name}
		}
		out = append(out, ModelProvider{ID: "plugin." + p.ID, Name: p.Name, Kind: "plugin", Model: p.Default, Models: models, Status: p.Error})
	}
	return out
}

func (s *Component) connectionProviders(ctx context.Context, launchers []ZshrcLaunchers) []ModelProvider {
	l := s.RequestCtxLang(ctx)
	out := []ModelProvider{}
	for _, x := range []struct{ id, name string }{{"legacy.ai", Mc(l, "provider_legacy_ai")}, {"legacy.triage", Mc(l, "provider_legacy_triage")}, {"legacy.judge", Mc(l, "provider_legacy_judge")}, {"legacy.kb", Mc(l, "provider_legacy_kb")}} {
		c := s.legacyModelConfig(ctx, x.id)
		if c.BaseURL == "" {
			continue
		}
		apiName := c.API
		if apiName == "" {
			apiName = "messages"
		}
		out = append(out, ModelProvider{ID: x.id, Name: x.name, Kind: "api", API: apiName, ChatEffort: apiName == "chat", Model: c.Model, HasKey: c.APIKeyFile != "" || c.APIKey != "", ModelEfforts: ai.KnownConnectionEfforts(c.BaseURL, apiName)})
	}
	for _, v := range s.launcherViewsOf(ctx, launchers) {
		kind := v.Kind
		if kind == "" {
			kind = "launcher"
		}
		apiName := v.API
		if kind == "api" && apiName == "" {
			apiName = "messages"
		}
		agent := v.Agent
		if kind == "launcher" {
			agent = viewAgent(v)
		}
		var aliases map[string]string
		if kind == "api" && apiName == "chat" {
			aliases = apiTierAliasTargets(StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
				OpusModel: v.OpusModel, SonnetModel: v.SonnetModel, HaikuModel: v.HaikuModel,
				FableModel: v.FableModel, SmallModel: v.SmallModel,
			}})
		}
		hasKey := v.HasKey
		if kind == proto.KindFallback {
			apiName, agent, hasKey = "", "", len(v.Fallbacks) > 0
		}
		out = append(out, ModelProvider{ID: "launcher." + v.Name, Name: cmp.Or(v.DisplayName, v.Name), Kind: kind, Source: v.Source, Agent: agent, API: apiName, ChatEffort: kind == "api" && apiName == "chat", Effort: v.Effort, Model: v.Model, Machines: v.Machines, Hidden: v.Hidden, HasKey: hasKey, Fallbacks: v.Fallbacks, PermissionModes: v.PermissionModes, Models: v.Models, ModelSync: v.ModelSync, ModelEfforts: ai.KnownConnectionEfforts(v.BaseURL, apiName), ModelAliases: aliases, builtinCompanion: v.builtinCompanion, companionMachines: v.companionMachines, modelRunMachines: v.ModelRunMachines, assistantMachines: v.assistantMachines, assistantCheckedMachines: v.assistantCheckedMachines, inboxMachines: v.inboxMachines, guestMachines: v.guestMachines})
	}
	if !slices.ContainsFunc(out, func(p ModelProvider) bool { return p.ID == "launcher.claude" }) {
		p := ModelProvider{ID: "launcher.claude", Name: Mc(l, "provider_claude_default"), Kind: "launcher", Source: "builtin", Agent: "claude"}
		if b, ok := s.builtinClaude(ctx, launchers); ok {
			p.Machines = b.Machines // where plain claude is: Settings › Model Providers lists it by machine
		}
		out = append(out, p)
	}
	return out
}
