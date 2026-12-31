// Package assistantwire is what the hub and the assistant (internal/assistant, its own process) say to each other
// over the bus (docs/protocol/protocol.md "Bus", docs/assistant/assistant.md "Boundary with hub"): each method's and event's name, params
// and result, the error codes that cross it, and the routes the hub relays. Both sides import it; neither imports
// the other.
package assistantwire

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Hello is manager.hello's answer, and manager.updated's params (the answer again when it changed): what the hub
// knows that the manager needs (its machines, the cards' switches, the push timings, the user's language). The
// manager's own sections (Owner, OwnerNotes, Agents, KB, the models but Launchers, a card's wait) are not sent by a hub
// that knows config.own: the manager lays its manager.json over the hello (assistant/ownconfig); an older hub still
// sends its hub.json's, which a manager.json section replaces. Its own settings are its own (Profile).
type Hello struct {
	// UIPlacementsOwner is present only on the manager serving the hub's shared Interface Layout.
	UIPlacementsOwner UIPlacementOwnerRef `json:"ui_placements_owner,omitzero"`
	// UIPlacementHubScope binds private usage reads to this Manager connection.
	UIPlacementHubScope string `json:"ui_placement_hub_scope,omitempty"`
	Owner               string `json:"owner"`
	// OwnerNotes is manager.json's assistant.notes: what the assistant knows about the user until "About me" is edited.
	OwnerNotes string `json:"owner_notes"`
	// AssistantName is what the owner calls this assistant (a custom name, else the chosen look's), which its prompts
	// use where they name the assistant itself; "" while it is the default, Persona (and from an older hub).
	AssistantName string `json:"assistant_name,omitempty"`
	// Assistant is where the hub would run the assistant's conversations by default.
	Assistant Placement `json:"assistant"`
	// DoneDelayMS is how long a finished turn stays still before it counts as the end (hub.json notify): a task's
	// agents are followed with the same patience as the hub's own pushes.
	DoneDelayMS int64 `json:"done_delay_ms"`
	// PersonaView and HTMLViews were the switches for the assistant's cards and their HTML bridge. The cards are always
	// on now (#5509): a hub always sends both true, for a manager from before that still reads them; a manager no
	// longer reads them, so an older hub's false (its switch off) changes nothing.
	PersonaView bool `json:"persona_view,omitempty"`
	HTMLViews   bool `json:"html_views,omitempty"`
	// Agents is manager.json's agents section: the triage's limits and default switches (agents.go).
	Agents AgentsConfig `json:"agents,omitzero"`
	// KB is manager.json's kb section: the knowledge base the assistant keeps (kb.go).
	KB *KBSettings `json:"kb,omitempty"`
	// Models is what hub.json says about models (models.go).
	Models HubModels `json:"models,omitzero"`
	// ModelOverrideWrites means this hub relays the two manager-scoped model override commands.
	ModelOverrideWrites bool `json:"model_override_writes,omitempty"`
	// ModelSwitchAll means this hub relays Switch all models to the selected manager.
	ModelSwitchAll    bool `json:"model_switch_all,omitempty"`
	NotifyOccurrences bool `json:"notify_occurrences,omitempty"`
	// Locale is the user's language (zh-Hans / en / ja, docs/protocol/i18n.md): the assistant answers in it. "" (an older hub)
	// is zh-Hans.
	Locale string `json:"locale,omitempty"`
	// PublicURL is the hub's web address as the hub runs with it now (hub.json's public_url, without the trailing
	// slash): what the hub tells the apps its links start with, so a manager writes its links to tasks and
	// conversations from this one, not from the copy it read at its own start (#36081). "" from a hub that has none
	// and from an older hub; the manager then goes by its own copy.
	PublicURL string `json:"public_url,omitempty"`
	// Mutes are the muted spaces / agents (the hub's settings mutes) of the manager's own machines only (as
	// fleet.mutes), so a manager has them before anything it pushes; nil from an older hub or while the hub cannot
	// read them (fleet.mutes brings them later).
	Mutes *Mutes `json:"mutes,omitempty"`
	// Pins are the pinned spaces / agents (the hub's settings pins) of the manager's own machines only (as
	// fleet.pins); nil from an older hub or while the hub cannot read them (fleet.pins brings them later).
	Pins *Pins `json:"pins,omitempty"`
	// DeletedSessions are the hub's session deletion notes (settings sessions.deleted) of the manager's own
	// machines only (as fleet.deleted_sessions, #21216); nil from an older hub or while the hub cannot read them.
	DeletedSessions *DeletedSessions `json:"deleted_sessions,omitempty"`
	// LegacyConfig is what of the hub's hub.json the hello carried before config.own (managerconf.HelloSections:
	// owner, notes, Agents, kb, ai, a card's wait, the inbox's models and AI twin machine), raw. Only in the handshake's
	// answer to a built-in manager the hub did not start (its hello's deploy is not "child"), which takes them over into
	// its manager.json once (managerconf.MoveFrom); the hub's child took them from this hub.json itself.
	LegacyConfig json.RawMessage `json:"legacy_config,omitempty"`
	// Notify is hub.json's notify: the finished push's timings; HookTimeoutMS, how long a hook's card waits by default,
	// is manager.json's hook_timeout_minutes, over the hello (the interactions and the pushes are the manager's).
	Notify NotifyTimings `json:"notify,omitzero"`
	// Todos is manager.json's todos section: optional switches for soft binding, multi-agent reuse, and decision bridge
	// callbacks (todos_config.go). Omitted / nil keeps all switches off.
	Todos *TodosConfig `json:"todos,omitempty"`
	// SecretHandoffGate: the hub lets only a device that may approve a hand-off card say yes to one, and names it in
	// HTTPRequest.HandoffApprover. An older hub never sends it; a manager then shows no hand-off card at all.
	SecretHandoffGate bool `json:"secret_handoff_gate,omitempty"`
	// ArchivedApart: the hub takes a machine's archived rows apart from its list (EventFleetArchived, #6836). An older
	// hub never sends it, and a manager then tells them inside EventFleetSessions as before.
	ArchivedApart bool `json:"archived_apart,omitempty"`
	// SessionsPatch: the hub takes incremental machine lists (EventFleetSessionsPatch, #24003). An older hub
	// omits it, and the manager tells whole lists as before.
	SessionsPatch bool `json:"sessions_patch,omitempty"`
	// SessionsPageBytes is the hub's RPC line limit for resumable whole session lists. Zero means legacy events only.
	SessionsPageBytes int `json:"sessions_page_bytes,omitempty"`
	// IncompleteSessions: the hub merges incomplete machine lists (FleetSessions.Incomplete and
	// FleetArchived.Incomplete) without evicting previously known sessions or dropping muted and space
	// metadata for retained rows. An older hub omits it, and the manager rejects partial replacement
	// snapshots and omits Incomplete as before.
	IncompleteSessions bool `json:"incomplete_sessions,omitempty"`
	// TodosTold: the hub leaves out of what an extension reads the to-dos a list does not name in TodosTold, and takes a patch of
	// that field alone without touching the rows. An older hub never sends it; a manager then does not say which may be named.
	TodosTold bool `json:"todos_told,omitempty"`
	// ApprovalMirrors: the hub validates deterministic display copies, normalizes their actions to the authoritative
	// interaction and withdraws them with it. An older hub omits this; the manager then sends only authoritative cards.
	ApprovalMirrors bool `json:"approval_mirrors,omitempty"`
	// ContextViewPush means input notifications with visual evidence open the question for an answer.
	ContextViewPush bool `json:"context_view_push,omitempty"`
	// QuestionBodyPush means input notifications with a question body open the question for an answer.
	QuestionBodyPush bool `json:"question_body_push,omitempty"`
	// TodoAnswerDelivery means the hub takes EventTodoAnswerDelivery: it settles the receipts of answers the manager
	// answered with delivered "pending" (#25289). An older hub never sends it, and drops the event.
	TodoAnswerDelivery bool `json:"todo_answer_delivery,omitempty"`
	// QuietPush: the hub's push tiering switch (the low-distraction switch, docs/server/server.md) is on. The manager
	// then holds back what is its own to send, by the same levels the hub filters pushes by: a supervised card is not
	// handed to the owner on a timeout, a P1 escalation and conclusion / progress cards post nothing. An older hub never
	// sends it: off. A change of the switch sends manager.updated.
	QuietPush bool `json:"quiet_push,omitempty"`
	// UnverifiedP0Held: the hub enforces the notify_user unverified_p0 marker and holds such a push even when its
	// push grading would push the downgraded P1 level. An older hub ignores the marker and could dispatch it; the
	// manager then holds the notice locally instead of sending it.
	UnverifiedP0Held bool `json:"unverified_p0_held,omitempty"`
	// LookBundles: the hub reads lightweight look descriptors (extwire.Report.LookRefs) and pulls each look's
	// validated files on demand over extwire.HubLookBundle instead of receiving inline file bytes inside every
	// extensions.report. An older hub omits it, and the manager keeps sending inline Report.Looks.
	LookBundles bool `json:"look_bundles,omitempty"`
	// SlimSnapshot: the hub accepts slimmed manager.snapshot payloads containing only the fields keepSnapshot
	// reads (session routing/OpenedBy, profile, todo links, and tasks_kernel), omitting Work, Tasks, Channels,
	// Inbox, Interactions, and unused SessionView/TodoReport fields. An older hub omits it, and the manager
	// keeps sending full snapshots.
	SlimSnapshot bool `json:"slim_snapshot,omitempty"`
	// ArchivedPatch: the hub accepts incremental archived session patches (EventFleetArchivedPatch) after a
	// complete EventFleetArchived baseline and asks for a full baseline via EventFleetArchivedResync if a patch
	// cannot apply. An older hub omits it, and the manager keeps sending whole EventFleetArchived lists.
	ArchivedPatch bool `json:"archived_patch,omitempty"`
	// PushGradingCards is the effective cards section of the hub's push grading configuration for this manager when
	// QuietPush is on. Nil from an older hub or while push grading is off for the manager.
	PushGradingCards *PushGradingCards `json:"push_grading_cards,omitempty"`
	// PushGrading carries the effective and owner-only base rules a manager needs for local notifications to reach
	// the same verdict as notify_user. Nil from an older hub or while push grading is off for the manager.
	PushGrading *PushGradingSnapshot `json:"push_grading,omitempty"`
	// CacheInvalidationEvents means this hub emits EventPhoneToolsChanged and EventDevicesChanged on
	// every mutation that can affect phone.tools or devices.list. Older hubs omit it; managers then fall
	// back to the legacy bounded cache windows.
	CacheInvalidationEvents bool `json:"cache_invalidation_events,omitempty"`
}

// PushGradingSnapshot is the per-manager push grading configuration for local notification decisions. Base excludes
// extension layers so an active owner attention mode cannot be weakened; Effective is the configuration delivery uses.
type PushGradingSnapshot struct {
	Effective PushGradingEffective `json:"effective"`
	Base      PushGradingEffective `json:"base"`
}

// PushGradingAction is the configured delivery action for one urgency level.
type PushGradingAction string

const (
	PushGradingActionPush    PushGradingAction = "push"
	PushGradingActionHold    PushGradingAction = "hold"
	PushGradingActionSilence PushGradingAction = "silence"
)

// PushGradingActions is the effective action for each urgency level.
type PushGradingActions struct {
	P0 PushGradingAction `json:"P0"`
	P1 PushGradingAction `json:"P1"`
	P2 PushGradingAction `json:"P2"`
}

// PushGradingNotifyUser is the effective level derivation for notify_user and its local phone equivalent.
type PushGradingNotifyUser struct {
	Main      string `json:"main"`
	Others    string `json:"others"`
	OthersMax string `json:"others_max,omitempty"`
}

// PushGradingEffective is the part of the hub's resolved configuration needed to agree on a local notification.
// By records whether notify_user level fields are defaults or explicit owner/extension overrides.
type PushGradingEffective struct {
	Enabled    bool                  `json:"enabled"`
	Actions    PushGradingActions    `json:"actions"`
	NotifyUser PushGradingNotifyUser `json:"notify_user"`
	By         map[string]string     `json:"by,omitempty"`
}

// PushGradingCards is the effective cards section of the hub's push grading configuration, delivered per manager
// in Hello and manager.updated.
type PushGradingCards struct {
	SupervisorHold  bool     `json:"supervisor_hold"`
	EscalateReasons []string `json:"escalate_reasons"`
	HoldConclusions bool     `json:"hold_conclusions"`
	HoldAcceptance  bool     `json:"hold_acceptance"`
	DecisionLevel   string   `json:"decision_level"`
	ReportLevel     string   `json:"report_level"`
}

// NotifyTimings are hub.json's notify section, and manager.json's hook_timeout_minutes, in milliseconds (0: the
// default).
type NotifyTimings struct {
	DoneDelayMS      int64 `json:"done_delay_ms,omitempty"`
	LongTurnMS       int64 `json:"long_turn_ms,omitempty"`
	BackgroundHoldMS int64 `json:"background_hold_ms,omitempty"`
	HookTimeoutMS    int64 `json:"hook_timeout_ms,omitempty"`
}

// Placement is the hub's defaults for where the assistant runs.
type Placement struct {
	// MachineID is manager.json's assistant.machine when the hub has it, else the hub's own machine, else the first one;
	// "" when the hub has no machine.
	MachineID string `json:"machine_id"`
	// Launcher is manager.json's assistant.launcher ("" is claude).
	Launcher string `json:"launcher,omitempty"`
	// Machines are the machines the hub has: a machine the assistant saved that is none of them is not used.
	Machines []string `json:"machines,omitempty"`
	// WorkMachines is retired; kept only for wire compatibility with older hubs and ignored.
	WorkMachines []string `json:"work_machines,omitempty"`
	// Standby: this hub is a member of a mesh group, whose center runs the scheduled tasks (docs/server/mesh.md).
	Standby bool `json:"standby,omitempty"`
	// DRQuarantine: this hub is in disaster-recovery quarantine or self-fenced safe mode; managers halt autonomous
	// outbound side effects and outbox delivery until cleared.
	DRQuarantine   bool `json:"dr_quarantine,omitempty"`
	MemoryDreaming bool `json:"memory_dreaming,omitempty"`
	// MemoryDreamingOff: manager.json explicitly set "assistant.memory_dreaming": false. Default (false) leaves
	// memory dreaming on unless a saved setting turns it off. MemoryDreaming above stays for rolling-upgrade wire
	// compatibility with older hubs/managers.
	MemoryDreamingOff    bool                        `json:"memory_dreaming_off,omitempty"`
	OutboundVoiceGate    proto.OutboundVoiceGateMode `json:"outbound_voice_gate,omitempty"`
	OutboundComposeMode  string                      `json:"outbound_compose_mode,omitempty"`
	OutboundDocBriefMode string                      `json:"outbound_doc_brief_mode,omitempty"`
	// CompleteAgentlessTodos lets a supervising conversation complete its own agentless memo without another card.
	CompleteAgentlessTodos bool `json:"complete_agentless_todos,omitempty"`
	// AutoApproveReversibleSettings skips confirmation cards only for the exact, restorable Assistant settings allowlist.
	// It is set only by manager.json, never by persona_settings.
	AutoApproveReversibleSettings bool `json:"auto_approve_reversible_settings,omitempty"`
	// InternalFleetAutonomy enables audited cardless execution for strictly internal, reversible operations across
	// the owner's confirmed paired fleet (allowlisted settings, guarded model profile/config edits, confirmed-fleet
	// task plans, and non-unattended internal schedules/watches without run_if).
	// It is set only by manager.json (read by assistant/ownconfig and toggled via the owner-only settings route), never
	// by hub hello payloads or persona_settings; absent is off.
	InternalFleetAutonomy bool `json:"internal_fleet_autonomy,omitempty"`
	// SupervisionBatchMinutes is manager.json's administrator-pinned routine supervision interval. Nil leaves the
	// assistant's saved setting in effect; an explicit zero pins immediate delivery through the legacy cadence.
	SupervisionBatchMinutes *int `json:"supervision_batch_minutes,omitempty"`
	// TaskExecutionWaitSeconds bounds pre-delivery waits for a node with scheduled execution support (default 600).
	TaskExecutionWaitSeconds *int `json:"task_execution_wait_seconds,omitempty"`
	// TaskExecutionLegacyFallback permits only attested inherited ordinary tasks to omit task_execution on old nodes.
	TaskExecutionLegacyFallback *bool `json:"task_execution_legacy_fallback,omitempty"`
	// NodeUpdateHandoffGraceSeconds bounds natural-idle update waits before new headless turns are refused (default 60).
	NodeUpdateHandoffGraceSeconds *int `json:"node_update_handoff_grace_seconds,omitempty"`
	// InfoTagExitTimeoutSeconds bounds the synchronous info.tag classification of text on its way out (a push, a
	// send, a card), in seconds. Nil keeps the built-in default (3). The short-budget threshold is 10s of remaining
	// deadline: the default stays under it, so a deadline is a best-effort timeout_fallback exempt from failure and
	// circuit accounting; raising the budget to around or above 10s moves timeouts onto the normal failure ledger.
	InfoTagExitTimeoutSeconds *int `json:"info_tag_exit_timeout_seconds,omitempty"`
	// ClosedWorktreeTTLHours is manager.json's assistant.closed_worktree_ttl_hours (#23208): a closed task's own
	// worktree is reclaimed this many hours after the task closed, when nothing in it would be lost. Nil or zero is off.
	ClosedWorktreeTTLHours *int `json:"closed_worktree_ttl_hours,omitempty"`
	// AssistantRewindOff disables Assistant conversation rewind and in-place editing when set to true via
	// manager.json ("assistant_rewind_enabled": false). Default is enabled (false); never disables read-only viewing
	// of already saved historical branches (#18238).
	AssistantRewindOff bool `json:"assistant_rewind_off,omitempty"`
	// AutoMemoryOff: manager.json's "assistant.auto_memory" is false. The assistant's instructions say not to write
	// memory, and the conversations in its own directory start without the shared memory (proto.AssistantLark
	// carries it to the nodes). Default (false) keeps the memory.
	AutoMemoryOff bool `json:"auto_memory_off,omitempty"`
}

// DeviceCall is device.call's params. Device is a machine id, or DeviceAll for DeviceDevicesList and fleet-wide DeviceInteractionsList.
type DeviceCall struct {
	Device          string                             `json:"device"`
	Method          string                             `json:"method"`
	Params          json.RawMessage                    `json:"params,omitempty"`
	ShareDelegation *devicewire.ShareDelegationRequest `json:"share_delegation,omitempty"`
}

// The machine methods the assistant calls. The node's own methods go to the machine's node as they are; the hub
// answers the others from what it holds about the machine.
const (
	// The node's (docs/protocol/protocol.md "hub ↔ node").
	DeviceSessionItems              = "session.items"                 // {session_id, turns} → {items}
	DeviceSessionRename             = "session.rename"                // {session_id, title?, tab_name?} → {ok}
	DeviceAssistantCodexTitle       = "session.name_codex_assistant"  // {session_id, title} → {ok}, only on the creating connection
	DeviceSessionRenameTabIfCurrent = "session.rename_tab_if_current" // {session_id, tab_id, expected_tab_name, tab_name} → {ok}
	DeviceAssistantSend             = "assistant.send"                // {session_id, text, resume_only?, permission_mode?, …model} → {session_id}
	DeviceSessionSend               = "session.send"                  // {session_id, text} → {}
	DeviceSessionStart              = "session.start"                 // {cwd, prompt, launcher?, model?, permission_mode?, tab_name?, workspace_id?, session_id?} → {session}; session_id names the new session (Claude), for an exact reconciliation when the answer is lost
	// DeviceSessionModes: {session_id, launcher?, from?, model?, effort?, permission_mode?} → {}; a launcher other than
	// the session's own is a switch to it, carried out by a session.send with apply_switch (docs/protocol/protocol.md).
	DeviceSessionModes = "session.modes"
	// DeviceSessionSwitch: {session_id} → {}, the switch session.modes just picked carried out now with no message
	// (capability launcher_switch_idle, the assistant's batch switch).
	DeviceSessionSwitch = "session.switch"
	// DeviceWorktreePrepare / DeviceWorktreeCreate: "New worktree…" (docs/integrations/terminal.md), the workspace named by a directory
	// in it: {cwd} → WorktreePrepare; {cwd, branch, path} → WorktreeCreateResult.
	DeviceWorktreePrepare = "worktree.prepare"
	DeviceWorktreeCreate  = "worktree.create"

	// The hub's.
	// DeviceDevicesList (on DeviceAll): {} → {devices: [Device], phone_online, apps: [ClientApp]}, the user's machines
	// and the Persona apps that last said their version (apps: absent from a hub from before).
	DeviceDevicesList = "devices.list"
	// DeviceInteractionsList (on DeviceAll or a machine id): {} → {interactions}, what the machines' agents wait on the user for.
	DeviceInteractionsList = "interactions.list"
	// DeviceSessionsList: {} → {sessions}, the machine's sessions as the apps get them (state, titles).
	DeviceSessionsList = "sessions.list"
	// DeviceSessionGet: {session_id} → {session, ok}, one session as the node listed it.
	DeviceSessionGet = "session.get"
)

// DeviceAll is the device of the calls about every machine.
const DeviceAll = "*"

// Device is one of the user's machines as devices.list has it.
type Device struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind,omitempty"`     // local (the hub's own) | ssh | link …
	SSHHost string `json:"ssh_host,omitempty"` // the hub machine's ssh alias for it
	Home    string `json:"home,omitempty"`     // "" while it has not reported one
	DataDir string `json:"data_dir,omitempty"` // its node's data directory ("" while not reported, or the default)
	Online  bool   `json:"online"`
	// Reachable: a call to it would go out now (its link is up; Online can lag a reconnect).
	Reachable bool `json:"reachable"`
	// StatusTimedOut means the last connection check timed out. Older hubs omit it.
	StatusTimedOut bool `json:"status_timed_out,omitempty"`
	// Version is its node's build ("" while not reported); ModelConfiguration: that node takes a launcher's model
	// (--model) and effort, which "Models" needs of the machine a launcher purpose runs on.
	Version            string `json:"version,omitempty"`
	ModelConfiguration bool   `json:"model_configuration,omitempty"`
	// ExternalInventory is announced only by a node with an enabled, trusted local model adapter.
	ExternalInventory bool `json:"external_inventory,omitempty"`
	// RepoAdapters is announced by an online node with a local repository adapter registration.
	RepoAdapters bool `json:"repo_adapters,omitempty"`
	// TaskInstructions: this node preserves delegated instructions separately, including fallback/resume.
	TaskInstructions bool `json:"task_instructions,omitempty"`
	StartIdempotency bool `json:"start_idempotency,omitempty"`
	// TodoCreationID: this node accepts todo_creation_id separately from sharing creation receipts.
	TodoCreationID bool `json:"todo_creation_id,omitempty"`
	// BoundaryConstraints: this node enforces structured session boundary_constraints locally.
	BoundaryConstraints bool `json:"boundary_constraints,omitempty"`
	// ScratchWorkspace: this node supports managed isolated scratch directories (workspace.scratch.prepare).
	ScratchWorkspace bool `json:"scratch_workspace,omitempty"`
	// SpaceWorkspace: this node supports managed sibling-isolated Space task directories
	// (workspace.space.prepare). An older node still supports same-host scratch fallback.
	SpaceWorkspace bool `json:"space_workspace,omitempty"`
	// ClaudeVersion is Claude Code's version there ("" when it has none or never said): 设置 › 模型供应商's built-in
	// claude lists the machines that have it.
	ClaudeVersion string `json:"claude_version,omitempty"`
	// HomeReal is Home with its links followed, when the node says it is another path (proto.NodeInfo.HomeReal).
	HomeReal string `json:"home_real,omitempty"`
	// Engine is the host its starts open in when they name none, as its node reports it (its default engine host:
	// herdr, orca, paseo…); "" while it has not said. The manager holds a new Agent to what that host can run
	// (launcher_fit.go, #8140).
	Engine string `json:"engine,omitempty"`
	// BrowserDesktop is the macOS console desktop state reported for this machine's browser (active, locked, away),
	// falling back to computer control's desktop state on older nodes. Empty off macOS, on Linux CDP, or when unreported.
	BrowserDesktop string `json:"browser_desktop,omitempty"`
}

// ClientApp is one Persona app as it last described itself in client_hello (docs/protocol/protocol.md "Client
// capabilities and heartbeat"): one per signed-in device, newest first. Platform is ios (an iPad too: its OS says
// iPadOS) | macos | watchos | visionos | android; never the web, which the hub serves (its version is the hub's).
type ClientApp struct {
	Platform       string    `json:"platform"`
	Channel        string    `json:"channel,omitempty"` // the release channel ("beta"); absent for stable or when the app said none
	Version        string    `json:"version"`           // the marketing version (CFBundleShortVersionString, versionName)
	Build          string    `json:"build,omitempty"`   // the build number
	ClientProtocol int       `json:"client_protocol,omitempty"`
	MinHubProtocol int       `json:"min_hub_protocol,omitempty"`
	OS             string    `json:"os,omitempty"` // "iOS 26.1"
	Simulator      bool      `json:"simulator,omitempty"`
	SeenAt         time.Time `json:"seen_at"` // its last client_hello
}

// ErrNoDevice: the hub has no machine by the id a DeviceCall gave.
var ErrNoDevice = errors.New("no such machine")

// AppCall is app.call's params (appkit.RelayParams on the bus).
type AppCall struct {
	AppID  string          `json:"app_id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
	// TimeoutMS is how long the caller waits for the answer (its context's deadline); the hub stops there too. 0: none.
	TimeoutMS int64 `json:"timeout_ms,omitempty"`
}

// The apps the hub runs for the assistant and their methods.
const (
	// AppConnectors is the hub's connectors (docs/extensions/connectors.md).
	AppConnectors = "connectors"
	// ConnectorsSnapshots: {tz} → {snapshots: [connectorwire.SnapshotData]}, the live states of the signed-in connectors
	// that keep one (the chats waiting on the user, today's meetings), those that answered within a few seconds.
	ConnectorsSnapshots = "connectors.snapshots"
	// ConnectorsLarkReply: connectorwire.LarkReplyWatch -> connectorwire.LarkReplyObservation. A narrow read of an
	// explicitly bound Lark topic, through the configured built-in reader; it never sends or changes read state.
	ConnectorsLarkReply = "connectors.lark_reply"
	// ConnectorsLarkTopic: connectorwire.LarkTopicWatch -> connectorwire.LarkTopicObservation.
	// The same configured read-only source, for human activity in an existing task-topic binding.
	ConnectorsLarkTopic = "connectors.lark_topic"

	// AppInteractions is the hub's interaction queue (InteractionsGet, InteractionsAnswer).
	AppInteractions = "interactions"

	// AppInbox is the inbox's sources (inbox.go), answered in the manager's process by the extension manager
	// (internal/extmgr), not the hub; AppSettings is Persona's own settings (persona_settings).
	AppInbox    = "inbox"
	AppSettings = "settings"
	// AgentsDisplayGet reads the default manager's shared Agents display settings for another manager.
	AgentsDisplayGet = "agents.display.get"

	// AppNotify is the hub's push settings: NotifyQuietGet tells whether the user is in their quiet hours now, and
	// NotifyPushReady reports whether at least one registered device or browser currently has a usable push route.
	AppNotify = "notify"
	// NotifyQuietGet: {} → {quiet}: true while any of the user's devices is inside its quiet hours (#5806), read in
	// the hub's clock and the user's time zone. The Lark bot's nudges (#6084) wait for it to turn false.
	NotifyQuietGet = "notify.quiet"
	// NotifyPushReady: {} → NotifyPushReadyResult: read-only push readiness (direct APNs, push relay, or current Web Push).
	NotifyPushReady = "notify.push_ready"

	// AppDevices is the hub's signed-in devices: DevicesDescribeMethod (DevicesDescribe → DevicesDescribed) names the
	// owner's devices by their credential ids, so a call going on now says which device it is on (#21320). An older hub
	// has no such method: the device goes by its id alone.
	AppDevices            = "devices"
	DevicesDescribeMethod = "devices.describe"

	// AppTool: {name, arguments, machine_id, session_id, call_id?} → proto.ToolResult, one of the assistant's tools that
	// is the app's to run (persona_settings).
	AppTool = "app.tool"
)

// What the interaction queue offers the assistant: data in, data out. The tools on it (interaction_answer) are the
// assistant's, with their rules and wording.
const (
	// InteractionsGet: {interaction_id} → {interaction, ok}, the interaction while it is pending; when it is not (ok
	// false), status says how it ended (resolved, dismissed, expired, cancelled; "" when there is no such interaction) and
	// reason why (InteractionResolveReason), e.g. unreadable for a terminal's card that is only put away.
	InteractionsGet = "interactions.get"
	// InteractionsAnswer: {machine_id, session_id, interaction_id, answers: {question: answer}} → {ok, status}: the
	// pending question of that session resolved with answers, answered by the assistant; ok false (with status as
	// InteractionsGet's, or unreadable for a card that is put away) when it is no longer pending. An interaction that is not a question, or not that session's,
	// is an error.
	InteractionsAnswer = "interactions.answer"
)

// ModelBinding is what a purpose runs on: a provider (launcher.<name> for a launcher) with a model and effort. A
// binding an older hub stored with the main chat's "runtime" ("cli" or "agentsdk") reads without it, as the CLI every
// assistant conversation runs on; the key is gone from the next write.
type ModelBinding struct {
	Provider       string `json:"provider,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	// ConfigDir is the main chat's only: the Claude profile its new conversations start in (#4633). None is Persona's
	// own profile (the default); "legacy" is this computer's existing Claude Code setup. Kept across a provider change;
	// an existing conversation keeps the profile it was started in.
	ConfigDir    string                   `json:"config_dir,omitempty"`
	Orchestrator proto.OrchestratorConfig `json:"orchestrator,omitzero"`
}

// NotifyRequest is notify.request's params.
type NotifyRequest struct {
	Notification Notification `json:"notification"`
}

// NotifyResult is notify.request's answer. Held says the hub's grading, attention or structured-dedup policy kept the
// push off the phone; Reason says why. A session mute or keyless notify_user cooldown instead has Held=false and
// Reason="muted" or "ln_notify_cooldown_10m": these delivery drops are not grading holds and create no held-push
// intercept. For an assistant's push or a finished turn the hub also says where it went: Devices, how many device
// routes it was handed to now (APNs, a ws_notify connection or a browser's Web Push; not a delivery receipt), and Kept,
// how many offline devices keep it for their next connection. With Devices 0 and nothing held or dropped, Reason is
// "no_device" or "filtered" (every device that could take it turned it off), as POST /api/v1/notify answers. Devices
// is nil from a hub that does not report it (older, a card's push, or a notification handed over before). Queued is the
// manager's own: its outbox kept the push while the hub is away (never on the wire). The assistant's notify_user tool
// tells the model what happened from it, so the model never assumes the user was alerted when nobody was.
type NotifyResult struct {
	OK           bool   `json:"ok"`
	Held         bool   `json:"held,omitempty"`
	Reason       string `json:"reason,omitempty"`
	GradingBasis string `json:"grading_basis,omitempty"`
	Devices      *int   `json:"devices,omitempty"`
	Kept         int    `json:"kept,omitempty"`
	Queued       bool   `json:"-"`
	// Unknown distinguishes a duplicate whose original outcome is unavailable from an allowed delivery.
	Unknown bool `json:"unknown,omitempty"`
}

// Notification is one notification intent: a push (kind assistant) to every device whose settings take it, like an
// agent's. The hub delivers it as it is: it does not derive what it means.
type Notification struct {
	ID        string `json:"id"` // stable, for deduplication
	Kind      string `json:"kind"`
	Title     string `json:"title,omitempty"`
	Body      string `json:"body,omitempty"`
	Subtitle  string `json:"subtitle,omitempty"`  // the line under the title: where it comes from
	DeviceID  string `json:"device_id,omitempty"` // the machine of the session it opens
	SessionID string `json:"session_id,omitempty"`
	// Asked: the conversation asked for this push itself (notify_user): the conversation's own finished push is left
	// out. (The assistant sends it to the Feishu bot and the channels with pushes on itself.)
	Asked bool `json:"asked,omitempty"`
	// ScheduledBriefing: the push delivers a scheduled briefing: its first-turn notify_user (with Asked), or the routine's
	// own NotifyDone (its counts, or the fallback when the run failed). Honoured only from the assistant while grading is on.
	ScheduledBriefing bool `json:"scheduled_briefing,omitempty"`
	// UnverifiedP0 marks a model-filled P0 notify_user the server could not verify as an owner-subscribed,
	// owner-requested (owner_quote) or urgent-call source. The hub hard-holds it even when grading actions would
	// otherwise push its downgraded P1 level. Older managers omit it and keep the compatibility heuristic.
	UnverifiedP0 bool `json:"unverified_p0,omitempty"`
	// Interaction is a NotifyInput push's card.
	Interaction *proto.Interaction `json:"interaction,omitempty"`
	// TookMS and LongMS are a NotifyDone push's turn: how long it took, and from how long a turn counts as long (the
	// devices' "long turns only").
	TookMS int64 `json:"took_ms,omitempty"`
	LongMS int64 `json:"long_ms,omitempty"`
	// Todo is a NotifyDecide push's to-do and the round of its decision.
	Todo *NotifyTodo `json:"todo,omitempty"`
	// Health is a NotifyHealthWater reminder's button context.
	Health *NotifyHealth `json:"health,omitempty"`
	// LinkCovered: a NotifyInput push's card is what the manager's Persona Link summary shows for its agent and rings
	// for (the card that stands for it, notifying, among the listed items), so a Persona Link desktop of the manager's
	// may stand in for the phone's push ("Phone Muted", docs/operations/link.md "Presence"). Older managers leave it
	// out: the phone is pushed.
	LinkCovered bool `json:"link_covered,omitempty"`
	// RecordingID is the recording a NotifyPush push is about (a meeting's minutes, #3862 phase 6): the push carries it
	// as `recording_id`, and apps that know it open the meeting's thread instead of the session. Older hubs drop it.
	RecordingID string `json:"recording_id,omitempty"`
	// Link is the page a NotifyPush push opens when tapped: an app path ("/reviews/2026-W49", PushLinkOK), which the
	// push carries as `link`; the web opens that path, the apps hand `persona://app<path>` to whichever module claims
	// it. Apps that do not know it open what they open today (the session it names, or the app), and hubs from before
	// the field drop it, so older and newer managers, hubs and apps interoperate (#19126).
	Link string `json:"link,omitempty"`
	// Level is how urgent the push is for the hub's low-distraction (ln) mode: "P0", "P1" or "P2". "" lets the hub
	// derive one from the kind. Hubs from before the field derive the level, so older and newer managers interoperate.
	Level string `json:"level,omitempty"`
	// RelatedKey links the push to what it is about (a to-do id, a PR URL, a subject): in low-distraction mode the same key pushes
	// at most once in 12 hours, and same-minute P1 conclusion pushes with it merge into one intercepted entry.
	RelatedKey string `json:"related_key,omitempty"`
	// Depth is how long the owner needs for it (attention.go): DepthQuick ("" too) or DepthDeep, which fragment mode
	// keeps for a block of time instead of interrupting. Track is the track the push comes from ("" for none), which
	// immersive mode lets through when it is the track in focus. Older hubs drop both.
	Depth string `json:"depth,omitempty"`
	Track string `json:"track,omitempty"`
	// CardID is the card a NotifyPush push stands for (a plan's id) when that card is answered elsewhere: the push
	// carries it as `interaction_id`, and once the manager says the card is over (EventFleetResolved with it) the hub
	// takes the push back from the devices it went to, as an interaction's (#4349). Older hubs drop it.
	CardID string `json:"card_id,omitempty"`
	// ForCard: CardID is a card that the manager reported, and the push goes in the place of that card's own (NotifyInput). It goes to
	// the devices that want cards, without a sound in their quiet hours, and to none once the card is over. Older hubs drop the field:
	// every device gets it.
	ForCard       bool      `json:"for_card,omitempty"`
	CardCreatedAt time.Time `json:"card_created_at,omitzero"`
	// GateClass is the server-determined decision-rights class used when push grading is off (default):
	// decision, subscribed, urgent, or silent. Older hubs drop it; newer hubs ignore it when push grading
	// or an owner attention mode is active.
	GateClass PushGateClass `json:"gate_class,omitempty"`
}

const GradingBasisScheduledBriefing = "scheduled_briefing"

// Push levels a Notification may carry (hub low-distraction mode, docs/server/server.md "Push policy").
const (
	LevelP0 = "P0" // must interrupt: a decision or a card that needs the owner now
	LevelP1 = "P1" // worth knowing: a conclusion, an explicit notify_user; held for the briefing in low-distraction mode
	LevelP2 = "P2" // background news: silent in low-distraction mode
)

// NotifyTodo is the to-do a NotifyDecide push asks about: its id, when the decision now waiting was asked (what
// POST /api/v1/todos/{id}/accept takes, so an OK from an earlier round takes nothing) and the option it recommends.
type NotifyTodo struct {
	ID        string    `json:"id"`
	AskedAt   time.Time `json:"asked_at"`
	Recommend string    `json:"recommend"`
	// Options are the labels of the decision's options, the recommended first, and Responses the fixed answers it takes
	// besides them (decide_yourself, not_what_i_asked, explain_first); the accept route takes either as `option` or
	// `response`. Left out by a hub from before them.
	Options   []string `json:"options,omitempty"`
	Responses []string `json:"responses,omitempty"`
	// Ask is the decision's ask in the to-do's view (OwnerAsk.ID), which an answer from the notification names, and
	// Lockscreen what its push may offer on the lock screen (OwnerAskLockscreen: answer, its options as actions;
	// open_only, none, a tap opens it), from how risky answering it is (#10465). The hub forwards the options only
	// with answer, and sends an older manager's push, which has neither, as before.
	Ask        string `json:"ask,omitempty"`
	Lockscreen string `json:"lockscreen,omitempty"`
	// Link is a validated external http(s) link for the decision, excluding self to-do links; omitted when none or redacted.
	Link string `json:"link,omitempty"`
}

// NotifyPush is the kind of the assistant's pushes.
const NotifyPush = "assistant"

// Broadcast is ws.broadcast's params: a JSON object with a string "type", sent to the apps unchanged.
type Broadcast struct {
	Message json.RawMessage `json:"message"`
}

// Snapshot is manager.snapshot's params. The hub orders reports by Seq within each Epoch.
type Snapshot struct {
	Epoch string    `json:"epoch"` // this run of the assistant
	Seq   uint64    `json:"seq"`   // increasing within Epoch
	At    time.Time `json:"at"`
	// Partial means some state could not be read. Keep the previous session views if available.
	Partial bool `json:"partial,omitempty"`
	// TasksKernel is the manager's current opt-in. An omitted value means it is off.
	TasksKernel bool `json:"tasks_kernel,omitempty"`
	// Sessions are the assistant's conversations it has something to say about.
	Sessions []SessionView `json:"sessions"`
	// Interactions are the questions it asks on the phone (ask_user: headless Claude has no AskUserQuestion), and its
	// cards about agents' turns (WorkCardTool). The hub shows each like any agent's and sends the answer back
	// (Handler.Action); one that leaves the list is withdrawn.
	Interactions []proto.Interaction `json:"interactions"`
	// Tasks are its scheduled tasks; null while they could not be read. The hub no longer keeps them: the model
	// configuration that read them is the manager's own now.
	Tasks []TaskView `json:"tasks"`
	// Todos is which todo each agent works for (TodoReport); null while the todos could not be read.
	Todos *TodoReport `json:"todos"`
	// Profile is its settings as the hub's own features need them; null while they could not be read.
	Profile *Profile `json:"profile"`
	// Work is where the agents stand after their turns (agents.go); null while it could not be read.
	Work *WorkReport `json:"work"`
	// Channels is what the hub shows of the channels (ChannelsReport); null while it could not be read.
	Channels *ChannelsReport `json:"channels"`
	// Inbox is what the hub shows of the inbox (InboxReport, inbox.go); null while it could not be read.
	Inbox *InboxReport `json:"inbox,omitempty"`
}

// TaskView is one scheduled task in the snapshot.
type TaskView struct {
	Tags               []string  `json:"tags,omitempty"`
	ExecutionMachineID string    `json:"execution_machine_id,omitempty"`
	ID                 string    `json:"id"`
	Label              string    `json:"label"`  // its title, or what stands for one
	Repeat             string    `json:"repeat"` // once / daily / interval / cron
	Enabled            bool      `json:"enabled"`
	At                 time.Time `json:"at,omitempty"` // once: when; interval, cron: the next run
	EveryMinutes       int       `json:"every_minutes,omitempty"`
	MachineID          string    `json:"machine_id,omitempty"` // of the conversation it came from
	RunMachineID       string    `json:"run_machine_id,omitempty"`
	RunSessionID       string    `json:"run_session_id,omitempty"` // its own conversation
	// Push is what of a run reaches the phone: "" every run's answer, PushAsked only what the run sends with
	// notify_user (#2396). Such a task always runs in its own conversation, whose finished turns are not pushed.
	Push string `json:"push,omitempty"`
}

// PushAsked is a scheduled task's push that sends only what its runs push themselves (TaskView.Push).
const PushAsked = "asked"

// FinishedText is the words the finished push carries for s's turn, chosen as hub/machine.go notifyFinished chooses
// them: the work line it ended on (done or stuck), else its last words; "" when it said nothing (the push then says a
// localised "done", which is never a cut-off). NormalFinish judges a cut-off on them.
func FinishedText(s proto.Session) string {
	if w := s.Work; w != nil && w.Line != "" && (w.Phase == proto.WorkDone || w.Phase == proto.WorkBlocked) {
		return w.Line
	}
	return s.LastText
}

// RuntimeCapabilities describes the turn-finish reporting capabilities that the manager and hub rely on
// for an agent runtime (proto.Session.Agent). Runtimes not listed here conservatively report zero
// capabilities so quiet-finish and chat-bridge suppression paths stay fail-open (pushing as ever).
type RuntimeCapabilities struct {
	// ReportsTurnErrors is true when the agent or its runtime reliably reports failed turns on the
	// session (via TurnError or a CutOff answer), so NormalFinish can tell "nothing new" from an error.
	ReportsTurnErrors bool
	// ChatBridgeFinish is true when a chat-bridge-hosted session on this agent reports its turn
	// failures on the session and may suppress duplicate completion pushes on a normal finish.
	ChatBridgeFinish bool
}

// RuntimeCapabilitiesOf returns the known turn-finish capabilities for agent (proto.Session.Agent;
// "" is Claude Code). Unknown runtimes return zero capabilities.
func RuntimeCapabilitiesOf(agent string) RuntimeCapabilities {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "", "claude", "codex", "traex", "agy":
		return RuntimeCapabilities{
			ReportsTurnErrors: true,
			ChatBridgeFinish:  true,
		}
	default:
		return RuntimeCapabilities{}
	}
}

// ReportsTurnErrors reports whether agent tells a failed turn on the session (TurnError or CutOff),
// allowing QuietTaskFinish and SupervisedFinish to suppress normal completions safely.
func ReportsTurnErrors(agent string) bool {
	return RuntimeCapabilitiesOf(agent).ReportsTurnErrors
}

// SupportsChatBridgeFinish reports whether agent supports suppressing duplicate completion pushes
// for a chat-bridge-hosted session that ended normally.
func SupportsChatBridgeFinish(agent string) bool {
	return RuntimeCapabilitiesOf(agent).ChatBridgeFinish
}

// NormalFinish: s's turn ended normally, as the finished push would tell it: no model error, no host failure,
// no cut-off answer, not stuck on something. A quiet task's conversation (PushAsked) pushes nothing then; an
// error, a cut-off or a stuck turn is told as ever.
func NormalFinish(s proto.Session) bool {
	return strings.TrimSpace(s.TurnError) == "" && strings.TrimSpace(s.TurnErrorKind) == "" &&
		strings.TrimSpace(s.FailureReason) == "" && !CutOff(FinishedText(s)) &&
		!(s.Work != nil && s.Work.Phase == proto.WorkBlocked)
}

// QuietTaskFinish: s, the own conversation of a task that pushes only what its runs send, may go unpushed now. Only
// when it runs on an agent whose failed turn is told on the session (ReportsTurnErrors), so that NormalFinish can tell
// "nothing new" from an error. Never the main conversation (main: its session id), which the user may have made of
// the task's. And only a normal finish (NormalFinish).
func QuietTaskFinish(s proto.Session, main string) bool {
	return ReportsTurnErrors(s.Agent) && (main == "" || s.SessionID != main) && NormalFinish(s)
}

// SupervisedFinish: s, a conversation whose current turn a supervision message started (SessionView.Supervising), may go
// unpushed now: a normal finish (NormalFinish); an error, a cut-off or a stuck turn is pushed as ever.
func SupervisedFinish(s proto.Session, supervising bool) bool {
	return supervising && ReportsTurnErrors(s.Agent) && NormalFinish(s)
}

// SessionView is what the assistant reports about one of its conversations, put on the session lists the apps get.
type SessionView struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	// Title is "MMDD | kind | topic" or the user's own (titles.go); the main conversation's is always "Persona".
	Title    string `json:"title,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	// Tags are the conversation's user-defined labels (assistant/conversation_tags.go); absent or empty for one without.
	Tags   []string `json:"tags,omitempty"`
	Queued []string `json:"queued,omitempty"` // messages from other conversations waiting for its turn to end
	// Undelivered: the owner's messages it keeps after they could not go in (proto.Session.Undelivered, #10194).
	Undelivered []proto.UndeliveredMessage `json:"undelivered,omitempty"`
	// Origin is who opened the conversation (docs/protocol/protocol.md "Origin of assistant chats": user, channel, inbox, task, spawned,
	// lark_agent, extension) and OriginRef what of (the inbox item, the task, the conversation, the channel, the
	// extension); both "" while it is not known.
	Origin    string `json:"origin,omitempty"`
	OriginRef string `json:"origin_ref,omitempty"`
	// OpenedBy is the extension whose token opened it, by id: noted when it opened (StartParams.OpenedBy), never
	// backfilled, so "" for any other and for one opened before it was noted. Only that extension's token may change
	// its permission mode (hub/extension_modes.go).
	OpenedBy string `json:"opened_by,omitempty"`
	// Supervising: its current turn was started by a supervision message about the tasks it handed out (#3124): the assistant
	// does not push its normal finish (SupervisedFinish); it pushes what the user needs to know (notify_user).
	Supervising bool `json:"supervising,omitempty"`
	// Direction: the conversation is (or was) a leader, one direction of the owner's work (assistant/directions.go,
	// #3484); nil for any other.
	Direction *proto.Direction `json:"direction,omitempty"`
	// ModelPick: what the user set the conversation to run on (assistant/models/model_pick.go, #5033); nil follows the default.
	ModelPick *proto.ModelPick `json:"model_pick,omitempty"`
	// ListedInAgents: an eligible Lark-originated assistant conversation placed in the Agents sidebar section (#37843).
	ListedInAgents bool `json:"listed_in_agents,omitempty"`
	// UpdatesPausedCount is how many messages wait since a safety refusal paused automatic updates there.
	UpdatesPausedCount int `json:"updates_paused_count,omitempty"`
}

// ErrStaleSnapshot is manager.snapshot's stale_snapshot: a newer one came in first (two changes reported at once).
var ErrStaleSnapshot = errors.New("stale_snapshot: a newer snapshot came in")

// SnapshotResult is manager.snapshot's answer.
type SnapshotResult struct {
	OK  bool   `json:"ok"`
	Seq uint64 `json:"seq"`
}

// pushLinkMax bounds a push's link.
const pushLinkMax = 200

// PushLinkOK says whether link is a push's link as Notification.Link allows it: an app path starting with one "/",
// at most pushLinkMax bytes, of letters, digits and "/-_.~" only (nothing to encode, no query, no scheme).
func PushLinkOK(link string) bool {
	if len(link) < 2 || len(link) > pushLinkMax || link[0] != '/' || link[1] == '/' {
		return false
	}
	for i := 0; i < len(link); i++ {
		c := link[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("/-_.~", c) >= 0) {
			return false
		}
	}
	return !strings.Contains(link, "/../") && !strings.HasSuffix(link, "/..")
}
