// Package nodeproto is the node protocol's handshake contract (manager ↔ device, docs/protocol/protocol.md "Node handshake"):
// the protocol version and the capability names a node announces in node.info, and the version a manager speaks.
// It holds only constants and name lists and imports nothing, so the manager, the node and any other implementation
// can share it without depending on each other.
//
// Compatibility is decided by these, not by build strings: a node and a manager built from different commits work
// together as long as their protocol ranges overlap and the node has the capabilities the manager requires. A build
// difference is only an upgrade hint.
package nodeproto

// EventRestarting announces a planned resident exec; CodeRestarting refuses a request before it starts.
// Both are optional: older managers ignore the event and newer managers never replay an ambiguous dropped call.
const (
	EventRestarting       = "node.restarting"
	CodeRestarting        = "node_restarting"
	CodeStaleManagerEpoch = "stale_manager_epoch"
)

// MethodConfigure hands startup settings or a partial update to the node.
const MethodConfigure = "node.configure"

// MethodUpdateCheckIdle verifies a planned handover, then redeems the node's short-lived proof.
const MethodUpdateCheckIdle = "node.update.check_idle"

// MethodUpdateTriggerBundle asks a bundle-managed macOS node to trigger its enclosing Persona Link.app updater.
const MethodUpdateTriggerBundle = "node.update.trigger_bundle"

// RPCReadLimit is the inbound message budget on both ends of an established node RPC connection.
// Whole snapshots can exceed 64 MiB even on a link that splits them into small frames.
const RPCReadLimit = 128 << 20

// TaskInstructions separates delegated framework rules from the first user message.
const TaskInstructions = "task_instructions_v1"

// EventErrorReports carries a node's own error reports to its manager, as {"reports": [ErrorReport…]}
// (internal/errreport/nodeerrors); the manager takes them as source node while an extension takes error reports. An
// older manager forwards the event on to the hub, which drops it.
const EventErrorReports = "node.error_reports"

// EventUpdatePreflightFailed reports a refused resident reload for a committed node update.
const EventUpdatePreflightFailed = "node.update.preflight_failed"

// EventUpdateDraining reports that a committed node update is draining idle work before handover.
const EventUpdateDraining = "node.update.draining"

// PersonaContracts is the optional bidirectional naming capability. It does not
// change the node protocol floor or become a required capability.
const PersonaContracts = "persona_contracts_v1"

// InTurnHook lets the manager signal pending updates for local tool results.
const InTurnHook = "in_turn_hook_v1"

// MCPWait is the additive enum-only wait-update contract. As a hub feature it gates local MCP opt-in; as a manager
// capability it gates hub-mediated relays; as a node capability it promises to preserve call_id across computer.call
// and its nested computer.elicit. An old peer on any hop keeps the conservative unknown fallback.
const MCPWait = "mcp_wait_v1"

// ManagerUpdateInventory is the optional read-only local update.inventory
// contract. A legacy peer remains compatible, but cannot produce idle evidence.
const ManagerUpdateInventory = "manager_update_inventory_v1"

// SessionExists is the additive, read-only sessions.exists inventory probe.
// Older nodes omit the capability and answer the method as unknown.
const SessionExists = "session_exists_v1"

// SessionsSearch is the additive, read-only sessions.search content scan (#757 step 2): a node with it searches
// the Agent sessions it reads locally by keyword and answers redacted snippets, never a transcript or a path.
// Older nodes omit the capability and answer the method as unknown.
const SessionsSearch = "sessions_search_v1"

// StopIfIdle is an additive automatic-stop RPC. Old peers refuse it before
// stopping anything; callers must never fall back to unconditional session.stop.
const StopIfIdle = "session.stop_if_idle"

// RetireGuarded is the guarded retirement RPC with expected_rev / expected_updated_at CAS.
const RetireGuarded = "session.retire_guarded"

// SessionClose is the direct runtime/session close RPC routed on the cancellable retirement channel.
const SessionClose = "session.close"

// SessionArchiveGuarded is the retirement-token-guarded native archive RPC routed on the cancellable retirement channel.
const SessionArchiveGuarded = "session.archive_guarded"

// SupportsRetireCancel reports whether method forwards cancellation over the retirement lane.
func SupportsRetireCancel(method string) bool {
	return method == StopIfIdle || method == RetireGuarded || method == SessionClose || method == SessionArchiveGuarded
}

// FallsBackToLegacyCall reports whether a retirement-lane method may fall back to the legacy device call
// channel when an older hub/manager rejects the expanded retirement lane with invalid_params.
// Autonomous guarded retirement (session.retire_guarded) requires end-to-end cancellation and must never fall back.
func FallsBackToLegacyCall(method string) bool {
	return method == SessionClose
}

// ExternalLauncherInventory is optional source-scoped discovery from a trusted node-local adapter registration.
// It is announced dynamically only while that registration is enabled, never as execution authority.
const ExternalLauncherInventory = "external_launcher_inventory_v1"

// RepoAdapters is announced only by nodes with a valid local repository adapter registration.
const RepoAdapters = "repo_adapters_v1"

// DeliveryEvidence is the additive, read-only PR/gate/commit verification RPC set. Older nodes omit it and answer
// the methods as unknown; the manager records those checks as unverified.
const DeliveryEvidence = "delivery_evidence_v1"

// Version is the node protocol this code speaks. Raise it only for a change an older peer cannot follow (a method
// whose params or results changed meaning); additions go in as capabilities instead.
//
// Protocol 0 is the implicit version of nodes from before the handshake: they leave protocol and capabilities out.
const Version = 2

// MinVersion is the oldest announcing node protocol a manager built from this code still drives. Nodes from before
// the handshake (protocol 0) are not judged by it: the manager keeps working with them as before.
const MinVersion = 1

// MinManagerVersion is what a node built from this code announces as protocol_min: the oldest manager protocol it
// still answers.
const MinManagerVersion = 1

// Capabilities a node announces (stable names: never renamed or reused; a node drops one only with a protocol bump).
const (
	// Sessions: sessions.list / session.watch / session.unwatch / session.start / session.send and the session events.
	Sessions = "sessions"
	// SessionEchoStatus supports checking and conditionally resending a held message by its client_msg_id.
	SessionEchoStatus = "session_echo_status"
	// SessionImagePreview supports the optional preview long edge in session.image.
	SessionImagePreview = "session_image_preview_v1"
	// ModelConfiguration: assistant.send / assistant.warm / session.start / session.send take a launcher's model and
	// model_fingerprint (docs/assistant/model-config.md). Older nodes said so with node.info's model_configuration.
	ModelConfiguration = "model_configuration"
	// AssistantConfigDir: assistant.send / assistant.warm / session.send honor an explicit
	// config_dir and preserve the selected Claude profile when resuming a conversation.
	AssistantConfigDir = "assistant_config_dir"
	// AssistantSupervisionInstructions: per-conversation system policy, including explicit
	// removal, is applied on startup/resume and isolated by the process fingerprint.
	AssistantSupervisionInstructions = "assistant_supervision_instructions"
	// AssistantStyleInstructions: per-conversation tone card text (style_instructions) on the sends that carry
	// supervision_instructions, joined after the policy into the one system-layer text; absent keeps it, "" clears it.
	AssistantStyleInstructions = "assistant_style_instructions"
	// AssistantSegmentClear adds turn inspection and guarded interruption for a segment.
	AssistantSegmentClear = "assistant_segment_clear_v1"
	// SessionSkills: session.skills and validated explicit skill selections on ordinary session.send.
	SessionSkills = "session_skills_v1"
	// TaskExecution validates task directories and refuses execution substitutions.
	TaskExecution = "task_execution"
	// TaskInput validates structured scheduled prompt selections before save and delivery.
	TaskInput = "task_input"
	// OwnerControls separates verified owner actions from legacy RPCs that can carry arbitrary params.
	OwnerControls = "owner_controls_v1"
	// SourcePermissions isolates node-attested Agent messages from caller parameters.
	SourcePermissions = "source_permissions_v1"
	// BrowserSiteAllowlist: browser.call honors internal site_policy and allowed_sites and keeps an extension's
	// browser.run navigation inside its declared HTTPS origins.
	BrowserSiteAllowlist = "browser_site_allowlist_v1"
	// AssistantServiceTier: assistant.send takes service_tier for a new Codex conversation and acknowledges it before
	// the first turn. A node without it would start the conversation and silently drop an explicit, billable choice.
	AssistantServiceTier = "assistant_service_tier"
	// SessionStartSpeed: session.start and session.start.work take speed for a new terminal Codex or Claude Code Agent.
	// A node without it would silently drop the explicit choice and start at the launcher's own speed.
	SessionStartSpeed = "session_start_speed"
	// SessionStartServiceTier lets session.start apply a native Codex service_tier before the first turn.
	SessionStartServiceTier = "session_start_service_tier"
	// SessionStartModelAliases: session.start and session.start.work take model_aliases for a new Claude Code
	// terminal session. A node without it would drop the requested aliases and run the launcher's models.
	SessionStartModelAliases = "session_start_model_aliases"
	// NodeUpdate: the node.update.* methods (docs/operations/node-update.md). Whether an update can run right now is still
	// node.info's node_update / node_update_reason.
	NodeUpdate = "node_update"
	// MacBundleUpdate indicates the macOS resident node runs inside Persona Link.app and updates via the
	// atomic .app bundle updater (Sparkle 2 + node.sock bundle_update.* handover) rather than raw Mach-O RPC push.
	MacBundleUpdate = "mac_bundle_update_v1"
	// Engines: engine.use and node.info's engine / engines (docs/integrations/engines.md).
	Engines = "engines"
	// MachineUID: node.info's machine_uid (docs/server/mesh.md).
	MachineUID = "machine_uid"
	// HerdrServer: herdr.server.status / herdr.server.start and node.info's herdr_running / herdr_running_known.
	HerdrServer = "herdr_server"
	// PluginNodeCall: plugin.node.call for the programs in node.info's builtin_programs.
	PluginNodeCall = "plugin_node_call"
	// Ultracode: session.start takes ultracode and session.ultracode switches it (docs/protocol/protocol.md "Claude Code
	// ultracode"). A node without it would start a session and drop the field without a word.
	Ultracode = "ultracode"
	// StartGoal: session.start takes goal, a Claude Code or Codex /goal typed after the first message is in
	// (docs/integrations/agent-goal.md "A goal set at the start"). A node without it would start the session and drop
	// the goal without a word.
	StartGoal = "start_goal"
	// HealthSpaces: file.upload.begin (dest=health) and health.reports.list / health.reports.delete take health_dir,
	// another manager's health space (health-<id>, docs/assistant/managers.md "Directories on a computer"). A node without it
	// would use the built-in manager's.
	HealthSpaces = "health_spaces"
	// DenyDirs: assistant.prepare takes deny_dirs, the track directories (each with its track's slug) the assistant's
	// other conversations' Read and Edit are denied, and the node tells a conversation in one as that track's
	// (docs/assistant/health.md "Registry and policy"). A node without it knows the health space only: a conversation
	// of another track is not started on it.
	DenyDirs = "deny_dirs_v1"
	// Preview: preview.servers / preview.start / preview.open, dev server previews in a headless browser on the
	// computer (docs/web/preview.md).
	Preview = "preview"
	// SecretRun: secret.run, commands the user approved on the password card run with the password they typed on
	// their stdin (docs/assistant/assistant.md "Password card"). A node on Windows announces it and refuses the run.
	SecretRun = "secret_run"
	// SecretRunEnv: secret.run also accepts explicit delivery=env, putting the password in each approved command's
	// PERSONA_SECRET. An older node would silently ignore the field, so the manager refuses it before the card.
	SecretRunEnv = "secret_run_env"
	// SecretEnv: secret.stage and session.start's secret_ticket, values the user approved on the hand-off card put
	// in one Agent start's environment (docs/extensions/secret-providers.md "The hand-off to one Agent run").
	SecretEnv = "secret_env"
	// SecretEnvLaunchers: a session.start with secret_ticket also takes a Claude Code launcher the computer lists as a
	// wrapper script on PATH or a function or alias of the login shell, not only a Persona-managed provider or plain
	// claude (#20563, docs/extensions/secret-providers.md "The hand-off to one Agent run"). Announced with SecretEnv.
	SecretEnvLaunchers = "secret_env_launchers_v1"
	// BrowserSecretFill: secret.stage takes fill, and browser.call takes secrets: values the user approved on the
	// hand-off card filled into a page by the node itself, never by the assistant's script
	// (docs/extensions/secret-providers.md "Filling a page in the browser"). A resident node's only, as SecretEnv is.
	BrowserSecretFill = "browser_secret_fill_v1"
	// ComputerSecretFill: computer.call's run_steps takes secrets, values the user approved on the hand-off card that
	// the node puts into one app's fields by role and name (docs/extensions/secret-providers.md "Filling an app").
	// Announced with BrowserSecretFill, a resident node's only.
	ComputerSecretFill = "computer_secret_fill_v1"
	// ComputerInspect: computer.inspect (built-in cua inspect), single-hop window resolution, state read, and optional
	// visual diff / ROI zoom crop; computer.call also accepts optional diff and zoom_region. Older nodes omit the
	// capability and fall back to multi-hop computer.call.
	ComputerInspect = "computer_inspect_v1"
	// Clipboard: clipboard.get / clipboard.set and node.info's clipboard (docs/operations/clipboard.md).
	Clipboard = "clipboard"
	// LauncherSwitch: session.modes takes launcher, a switch of a running Claude Code Agent to another launcher that
	// its next session.send carries out (docs/integrations/claude-integration.md "Switching a running Agent to another
	// provider"). A node without it would drop launcher and apply the model on the launcher the Agent runs on.
	LauncherSwitch = "launcher_switch"
	// ModelQueue: session.modes takes queue and cancel_queued_model on eligible Claude Code terminal sessions.
	ModelQueue = "model_queue"
	// ModelHTTP: model.http, a direct-API model request an API connection sends through this computer
	// (docs/assistant/model-config.md "Sending through a computer").
	ModelHTTP = "model_http"
	// EngineSwitch: session.modes takes a launcher of the other engine (Claude Code ↔ Codex) for a running terminal
	// Agent, kept as its pending switch (Session.pending_switch.agent); its next session.send with apply_switch starts
	// that engine in the same terminal with a handoff summary, or resumes the conversation's earlier session of it, and
	// the conversation's earlier sessions are named on the row now running it (engine_history) and left out of the
	// list (docs/protocol/protocol.md "Switching a running Agent to another engine"). A node without it refuses such a
	// pick (switch_unsupported / switch_other_agent).
	EngineSwitch = "engine_switch"
	// ModelRun: model.run, an API purpose's request answered by a launcher's CLI run headless on this computer
	// (docs/assistant/model-config.md "Running API purposes on a launcher").
	ModelRun = "model_run"
	// LauncherSwitchNow: session.send takes switch_now, the assistant's agent_switch (#5973): the switch it picked is
	// carried out with that message now, or the message is refused (switch_busy and the other switch codes) with
	// nothing typed and the switch dropped. A node without it would take the message as apply_switch alone: typed on the
	// launcher the agent runs on while it is busy, with the switch left waiting for the user's next message.
	LauncherSwitchNow = "launcher_switch_now"
	// LauncherSwitchIdle: session.switch, the assistant's batch switch (#6008) of an idle agent: the switch picked a
	// moment before is carried out with no message, or refused (switch_busy and the other switch codes) with nothing
	// done and the switch dropped.
	LauncherSwitchIdle = "launcher_switch_idle"
	// SessionClear restarts an idle terminal Agent with an empty conversation in its existing pane.
	SessionClear = "session_clear"
	// MethodSessionClear is the terminal Agent context reset operation.
	MethodSessionClear = "session.clear"
	// PaneCwd: panes.new takes cwd, a folder to start the new terminal in (the file page's Open Terminal Here, #5832);
	// without it the hub answers node_outdated rather than open the terminal somewhere else.
	PaneCwd = "pane_cwd"
	// PaneNewSpace: panes.new with cwd on a computer whose engine opens tabs but has no workspace opens a new workspace
	// there (#6362). The hub answers node_outdated to a request that asks for this (new_space) when the node lacks it.
	PaneNewSpace = "pane_new_space"
	// NativeIdle advertises node.update.check_idle including the final
	// admission hold. A legacy session list cannot attest to native turns.
	NativeIdle = "native_idle_v1"
	// NodeUpdateIdle is the legacy "wait for the restart not to cut work" handshake: older nodes answer
	// sessions.list with update_busy for busy headless conversations and launches still starting, and the hub's
	// retained legacy deployment path (devices/deploy_legacy.go) waits on it. Current session_host_v1 nodes hand
	// busy sessions over at the exit and no longer emit update_busy; the capability stays in Announced so older
	// managers and the legacy path keep recognizing the protocol.
	NodeUpdateIdle = "node_update_idle"
	// NodeUpdateDrain: a resident node reports node.update.draining and node.info's update_draining while draining
	// active work after node.update.commit, and announces node.restarting when handover begins so the hub can anchor
	// its post-restart confirmation deadline to handover rather than the pre-drain commit reply.
	NodeUpdateDrain = "node_update_drain_v1"
	// MachineDiagnose: machine.diagnose and machine.cleanup, a computer's bounded self-description (largest process
	// groups, folders, rebuildable caches, tools) and the emptying of caches from its own catalog
	// (docs/server/machines.md "Diagnosis and cleanup"). Without it the manager answers node_outdated.
	MachineDiagnose = "machine_diagnose"
	// MachineStorageUsage: machine.storage.usage, .trash, .untrash, .purge and .check, the disk usage map's scan, its
	// guarded move to the trash and the protection rules an offload's paths are checked against
	// (docs/server/machine-usage-map.md). Without it the manager answers node_outdated.
	MachineStorageUsage = "machine_storage_usage"
	// StartContinue: start.continue, an answer to the startup question a start's new tab stopped on (shell_waiting),
	// typed into the kept tab while the question is still there, and the start run again there under the same id
	// (docs/protocol/protocol.md "Answering a start's question"). Without it the manager answers node_outdated.
	StartContinue = "start_continue"
	// LauncherCheckAssistantTurn: launchers.check takes assistant_turn (with conversation, config_dir, model and effort)
	// and runs a Claude Code launcher's check as the assistant runs that conversation's turn: its profile, environment,
	// Persona's MCP server and tool flags (docs/assistant/onboarding.md "Main-chat readiness"). Its answer says so
	// (assistant_turn); an older node runs the plain check, which proves nothing about the main chat's own failure.
	LauncherCheckAssistantTurn = "launcher_check_assistant_turn"
	// StartAnswer: start.answer, the same answer typed into a failed start's kept tab by its pane, for a planned task
	// the hub starts again in that tab itself (docs/protocol/protocol.md "Answering a start's question"). Without it
	// the manager answers node_outdated.
	StartAnswer = "start_answer"
	// AssistantToolSearchFallback: an assistant turn a gateway refused for Claude Code's tool search is resent once with
	// every tool loaded, and that launcher and model start so from then on (docs/integrations/claude-integration.md
	// "Tool search behind a gateway"). Only then do the hub's words for tool_search_unsupported say Persona now sends
	// every tool there; an older node keeps tool search on, and a retry meets the same refusal.
	AssistantToolSearchFallback = "assistant_tool_search_fallback"
	// AgentDirsBlocked: node.configure's agent_dirs_blocked, the Agent folder rules that block (#10053): the node keeps
	// sessions working there out of every list and sends nothing of them. Without it the manager only hides them.
	AgentDirsBlocked = "agent_dirs_blocked"
	// HerdrSessionsBlocked: node.configure's herdr_sessions_blocked and herdr.sessions.list (#14898): named herdr
	// sessions kept out of Persona on this computer.
	HerdrSessionsBlocked = "herdr_sessions_blocked"
	// PersonaStartedSessionsOnly supports filtering current sessions and history by their launch origin.
	PersonaStartedSessionsOnly = "persona_started_sessions_only"
	// NodeLanes: the node answers rpc.lanes and frames its connection when the manager asks, its messages on the lanes of
	// ControlLane and BulkLane (docs/protocol/protocol.md "Lanes"). Without it the manager never asks, and the connection
	// stays JSON lines.
	NodeLanes = "node_lanes_v1"
	// GoalSync: the node answers agent.goal_sync for task-wait-driven Codex goal pause/resume.
	GoalSync = "goal_sync_v1"
	// NodeResume: a resident node keeps a framed connection whose transport ended for ResumeWindow and takes it back
	// when the manager comes again with its token (rpc.Peer.EnableResume, docs/protocol/protocol.md "Resuming"). Only
	// a resident node announces it: one started for the connection ends with it. Without it the manager never asks.
	NodeResume = "node_resume_v1"
	// ResidentPending: the node serves its connection itself (`node --stdio`, not relayed), though a resident node has
	// run on the computer (its attach socket is there) and did not listen when the connection began. Once one listens
	// and ending the connection would cut nothing, the node ends it as a planned restart (EventRestarting and the
	// restart barrier), and the manager's next connection is relayed to the resident node (#24268). A node announcing
	// neither this nor NodeResume serves its connection itself with no resident node installed, or is older.
	ResidentPending = "resident_pending_v1"
	// ResumeOutsideHealth: session.start takes resume_outside_health, the hub's mark on a resume an extension's token
	// asked for of a conversation its computer does not list (#10941): the node resumes it only when it has the
	// conversation and every directory it knows it by (where it started, where it last was, its record's) is outside
	// the health space and the Agent folders kept out of Persona, else refuses resume_unknown before anything else
	// reads the id. Without it the hub refuses such a resume itself: an older node would start a new conversation
	// under an id it has nothing of.
	ResumeOutsideHealth = "resume_outside_health"
	// StartOpID: session.start and session.start.work record op_id on the started session (persisted via state.put)
	// and answer start.status for reconnect reconciliation of held Agent starts (#10674).
	StartOpID = "start_op_id_v1"
	// StartIdempotency reserves session.start's idempotency_key on disk before dispatch.
	StartIdempotency = "start_idempotency_v1"
	// StartSessionID: a new Claude Code start in a terminal (session.start's session_id) and a new headless Claude
	// conversation (assistant.send's new_session_id) run under the id the hub gives. Without it the hub starts no
	// session a private-DM visitor's tree makes there: an older node may pick its own id (docs/assistant/assistant.md).
	StartSessionID = "start_session_id.v1"
	// OrcaBots: the node answers agentbot.roster and agentbot.items, and agentbot.describe / history / send take a
	// bot_id they resolve to the bot's open Home Chat (docs/integrations/orca.md "Bots found on a computer",
	// #16891). Without it the manager finds no bots there; endpoints registered by hand work as before.
	OrcaBots = "orca_bots_v1"
	// MachinesExec: machines.exec, executing one owner-confirmed bounded command on this computer (#16741).
	// Without it the hub answers node_outdated rather than falling back to a shell pane.
	MachinesExec = "machines_exec"
)

// ResumeWindowSeconds is how long the manager tries to resume a dropped connection that can resume, from when it
// noticed the drop: the machine shows as connected meanwhile and its calls wait, as during a reconnect.
const ResumeWindowSeconds = 30

// ResumeKeepSeconds is how long a resident node keeps such a connection for the manager, from when it noticed the drop.
// The node may notice first (it read the end, or its silence check fired) while nothing told the manager: its next
// ping comes up to 30 s later and its silence check takes 15 s more, then it tries. The node keeps it past all that.
const ResumeKeepSeconds = 60

// MethodDebugTraceQuery queries a node's local bounded causal trace ring buffer on the control lane.
const MethodDebugTraceQuery = "debug.trace_query"

// ControlLane and BulkLane say which messages of a framed node connection go on those lanes (rpc.Peer.EnableLanes,
// docs/protocol/protocol.md "Lanes"): a method names a request and its answer, an event itself. Every other request and
// answer goes on the interactive lane, every other event on the events lane, rpc.cancel on control. Both ends use these
// lists; a name one end does not know only changes the order its own side writes in.
var (
	// ControlLane: the heartbeat, trace diagnostics, stop-loss preemption, and the port streams' credit, which bulk waits for.
	ControlLane = []string{"ping", "stream.ack", MethodDebugTraceQuery, MethodStopLossSync, EventStopLossSync}
	// BulkLane: what carries a file's or a package's bytes, and a forwarded port's.
	BulkLane = []string{"file.chunk", "file.read", "file.upload.chunk", "node.update.chunk", "stream.data"}
	// NodeCreditReplies: the node's answers that can run to megabytes (a page of a transcript, an item whole, an
	// image) wait for credit on the interactive lane (rpc.Peer.CreditReplies), ahead of bulk. Its own session.items
	// pushes go on the bulk lane with credit (rpc.Peer.NotifyBulk); a runtime's, forwarded from that runtime's read
	// loop, do not (#13677).
	NodeCreditReplies = []string{"session.items", "session.item", "session.image"}
)

// Error codes in the manager's answers to a resident node's replayed notifications (a notify with spool_id,
// docs/protocol/protocol.md "When the manager is away"). Both mean "not now, through no fault of the notification": the node
// keeps it without counting a try, and only its age limits it.
const (
	// ErrSpoolBusy: the manager is still handing an earlier try of it to the hub.
	ErrSpoolBusy = "spool_busy"
	// ErrHubAway: the manager has no connection to the hub right now.
	ErrHubAway = "hub_away"
)

// Required are the capabilities a manager built from this code cannot drive a node without.
var Required = []string{Sessions}

// The programs a node can run as (node.info's program): personad, everything (it may run a hub or a manager too), or
// persona-node, the device's own (docs/operations/link.md "The device's program"). A node from before program was reported leaves
// it out: it is personad.
const (
	ProgramPersonad    = "personad"
	ProgramPersonaNode = "persona-node"
)

// RestartExitCode is how a resident node on Windows, which has no exec, asks its supervisor to start the installed
// program again at once: it exits with this code after an update or a rollback put another file in place
// (nodeupdate.Restart), and persona-link's scheduled-task supervisor restarts it without its usual delay.
const RestartExitCode = 75

// TaskWorkspace supports explicit backend-created task workspaces.
const TaskWorkspace = "task_workspace_v1"

// ScratchWorkspace supports workspace.scratch.prepare, creating or safely reusing a
// node-managed isolated scratch directory under <persona-data>/scratch/<todo_id> for
// non-repository task_plan dispatches. Older nodes without it fail clearly instead of
// falling back to an arbitrary or assistant directory.
const ScratchWorkspace = "scratch_workspace_v1"

// MethodWorkspaceScratchPrepare is the node RPC method gated by ScratchWorkspace.
const MethodWorkspaceScratchPrepare = "workspace.scratch.prepare"

// SpaceWorkspace supports workspace.space.prepare: a managed isolated execution directory below
// <persona-data>/space-work/<slug>/<todo_id>, sibling to the Space's own directory. The worker can read and,
// unless readonly, write a validated subdirectory of that Space without inheriting its assistant instructions.
const SpaceWorkspace = "space_workspace_v1"

// MethodWorkspaceSpacePrepare is the node RPC method gated by SpaceWorkspace.
const MethodWorkspaceSpacePrepare = "workspace.space.prepare"

// SpaceWorkspaceRequest is the params for workspace.space.prepare.
type SpaceWorkspaceRequest struct {
	TodoID          ScratchID `json:"todo_id"`
	Slug            string    `json:"slug"`
	SpaceDir        string    `json:"space_dir"`
	TargetSubpath   string    `json:"target_subpath,omitempty"`
	Categories      []string  `json:"categories,omitempty"`
	CategoriesKnown bool      `json:"categories_known,omitempty"`
	Readonly        bool      `json:"readonly,omitempty"`
	DryRun          bool      `json:"dry_run,omitempty"`
}

// SpaceWorkspaceResult is the reply to workspace.space.prepare.
type SpaceWorkspaceResult struct {
	Path      string `json:"path"`
	SpaceDir  string `json:"space_dir"`
	TargetDir string `json:"target_dir,omitempty"`
	Created   bool   `json:"created,omitempty"`
	Reused    bool   `json:"reused,omitempty"`
}

// ScratchID is a validated single-segment identifier for a managed scratch directory.
type ScratchID string

// ScratchWorkspaceRequest is the params for workspace.scratch.prepare.
type ScratchWorkspaceRequest struct {
	TodoID ScratchID `json:"todo_id"`
	DryRun bool      `json:"dry_run,omitempty"`
}

// ScratchWorkspaceResult is the reply to workspace.scratch.prepare.
type ScratchWorkspaceResult struct {
	Path    string `json:"path"`
	Created bool   `json:"created,omitempty"`
	Reused  bool   `json:"reused,omitempty"`
}

// ValidScratchID reports whether id is a safe single path segment for a managed scratch
// directory: 1-96 ASCII characters starting with a letter or digit, followed by letters,
// digits, hyphens, or underscores (no dots, separators, whitespace, or control bytes).
func ValidScratchID(id string) bool {
	if len(id) == 0 || len(id) > 96 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlnum {
				return false
			}
			continue
		}
		if !isAlnum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// TaskWorkspaceCapabilities is the reply to task.workspace.capabilities.
type TaskWorkspaceCapabilities struct {
	Capability        string `json:"capability"`
	Start             bool   `json:"start,omitempty"`
	EmptyRepositories bool   `json:"empty_repositories,omitempty"`
	LocalGit          bool   `json:"local_git,omitempty"`
	SafeReclaim       bool   `json:"safe_reclaim,omitempty"`
	// MirrorCacheOnly also advertises budgeted inline refresh and its sync results.
	MirrorCacheOnly bool `json:"mirror_cache_only,omitempty"`
}

// OwnerLines: the node reports its Agent sessions' user lines (assistantwire.MethodOwnerLines, #22405) once its manager
// names the feature in node.configure's manager_features, full or partial. A manager sends a partial node.configure
// with manager_features only to a node announcing this: an older one would take it for an update of nothing else.
const OwnerLines = "owner_lines_v1"

// MarkdownCloseout means the node recognizes the terminal-readable work report as well as archived XML.
const MarkdownCloseout = "closeout.markdown.v1"

// Announced is what a node built from this code announces.
var Announced = []string{MarkdownCloseout, TaskWorkspace, ScratchWorkspace, SpaceWorkspace, TaskInstructions, SourcePermissions, OwnerControls, SessionSkills, ShareProjection, ShareProjectionAgy, CreationReceipt, TodoCreationID, PersonaContracts, ManagerUpdateInventory, MCPWait, InTurnHook, Sessions, SessionExists, SessionsSearch, SessionEchoStatus, SessionImagePreview, ModelConfiguration, AssistantConfigDir, AssistantSupervisionInstructions, AssistantStyleInstructions, AssistantSegmentClear, AssistantServiceTier, SessionStartSpeed, SessionStartServiceTier, SessionStartModelAliases, TaskExecution, TaskInput, NodeUpdate, Engines, MachineUID, HerdrServer, PluginNodeCall, Ultracode, ModelQueue, HealthSpaces, Preview, SecretRun, SecretRunEnv, Clipboard, SecretEnv, LauncherSwitch, ModelHTTP, EngineSwitch, ModelRun, LauncherSwitchNow, LauncherSwitchIdle, SessionClear, PaneCwd, NodeUpdateIdle, NodeUpdateDrain, NativeIdle, PaneNewSpace, MachineDiagnose, MachineStorageUsage, StartGoal, StartContinue, LauncherCheckAssistantTurn, StartAnswer, AssistantToolSearchFallback, AgentDirsBlocked, HerdrSessionsBlocked, PersonaStartedSessionsOnly, NodeLanes, GoalSync, ResumeOutsideHealth, DenyDirs, StartOpID, StartIdempotency, StartSessionID, OrcaBots, NodeInstance, BrowserSiteAllowlist, NetTunnel, BrowserSecretFill, SecretEnvLaunchers, ComputerSecretFill, ComputerInspect, OwnerLines, DeliveryEvidence, MachinesExec, TelemetryRelay, StopLossSync}

// TelemetryRelay: the node answers telemetry.spans (proto.MethodTelemetrySpans) with the spans it kept for its manager,
// and a call keeps it keeping them for a minute (docs/protocol/protocol.md "Spans a node relays"). A manager that
// exports traces asks only a node that announces it.
const TelemetryRelay = "telemetry_relay"

// NodeInstance: node.info's instance, the node process answering now ({id, pid, started_at}; a new id each time the
// process starts, an in-place exec included). Older nodes leave both the capability and the field out.
const NodeInstance = "node_instance_v1"

// Legacy hot-update capability names (docs/operations/node-update.md "Hot update"): NodeRunner marks headless
// conversations hosted by runner processes outside the node's process tree; NodeHotUpdate marks a node that switches
// its control plane and hands those conversations to the new image. Current nodes announce only SessionHost
// ("session_host_v1", see session_host.go); these two names stay defined and in Reserved so older nodes and the hub's
// retained legacy deployment path (devices/deploy_legacy.go, removed with that legacy path) keep negotiating them. They
// are never in Announced or Required, and a manager must not read their absence from a current node as an error.
const (
	NodeRunner    = "node_runner_v1"
	NodeHotUpdate = "node_hot_update_v1"
)

// Reserved are the legacy hot-update capability names, pinned by tests and never in Announced or Required.
var Reserved = []string{NodeRunner, NodeHotUpdate}

// ShareProjection is the bounded complete-source sharing projection, not light Items.
const ShareProjection = "share_projection.v1"

// ShareProjectionAgy announces support for the agy-jsonl.v1 share projection adapter
// (agy CLI, Antigravity Desktop, and live agy panes).
const ShareProjectionAgy = "share_projection_agy.v1"

// CreationReceipt preserves opaque creation IDs on every ordinary new-start path.
const CreationReceipt = "creation_receipt.v1"

// TodoCreationID separates assistant to-do auto-link correlation (todo_creation_id)
// from opaque sharing creation receipts (creation_id/incarnation).
const TodoCreationID = "todo_creation_id.v1"

// These methods are emitted only by the devices manager after owner verification.
const (
	OwnerInterrupt  = "session.owner_interrupt"
	OwnerCardAnswer = "codex.owner_answer"
)

// SourceSend is emitted only by a devices manager holding source provenance.
const SourceSend = "session.source_send"

// ToolVisibility advertises that the manager sends visibility decisions when a node requests them.
const ToolVisibility = "tool_visibility"

// NodeInfoQuery is sent by the manager during connection setup.
type NodeInfoQuery struct {
	ManagerFeatures  []string `json:"manager_features,omitempty"`
	RouteEpochPrefix string   `json:"route_epoch_prefix,omitempty"`
	// Replay: where the last manager's reading of this node's connection stopped, handed over when it stopped
	// (devices/replay.go). A node that still has that connection writes again, before its answer, the events it wrote
	// on it after that point (rpc.Unread); an older node ignores it.
	Replay *ReplayPoint `json:"replay,omitempty"`
	// ManagerEpoch is the manager's monotonic writer lease epoch (>0 when leased; 0 on N-1/unleased).
	ManagerEpoch int64 `json:"manager_epoch,omitempty"`
	// ManagerScope isolates manager epochs per logical manager scope (empty defaults to "assistant").
	ManagerScope string `json:"manager_scope,omitempty"`
	// Probation marks a Stage-A handover probation handshake so the node keeps its handover hold active until Confirm.
	Probation bool `json:"probation,omitempty"`
}

// ReplayPoint is a connection's resume token (rpc.Peer.ResumePoint) and the last frame the manager read on it. The
// token is a credential for that connection: never logged.
type ReplayPoint struct {
	Token string `json:"token"`
	Read  uint64 `json:"read"`
}

// ValidReportOpID checks the UUID shared by the report CLI and the read-only command guard.
func ValidReportOpID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}
