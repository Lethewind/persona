package record

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// wireRow is a session's record as the hub stores it. Its field order, names and tags are the stored format: every node
// since v0.10.1 reads and writes it, so a field is only ever added, at the place its group needs, and never renamed. It
// exists on the stack of encodeRow and decodeRow alone; what a node keeps is a row.
type wireRow struct {
	ModelSource modelhttp.Source `json:"model_source,omitzero"`
	// CodexGoalPause records that Persona, not the user, paused this goal and may resume it.
	CodexGoalPause *recordwire.GoalPause `json:"codex_goal_pause,omitempty"`

	VisitorProcess string `json:"visitor_process,omitempty"` // where Pi last ran a visitor's session
	SegmentRetired bool   `json:"segment_retired,omitempty"`
	// RetiredAtEpoch and MinSegmentEpoch are the segment's optional monotonic fence (#18578): the logical epoch its
	// last retirement named, and the lowest epoch a restore or send may still name once an activation sealed it.
	// A manager from before sends no segment_epoch and is never refused by them; neither ever goes down.
	RetiredAtEpoch         int64    `json:"retired_at_epoch,omitempty"`
	MinSegmentEpoch        int64    `json:"min_segment_epoch,omitempty"`
	SegmentOperation       string   `json:"segment_operation,omitempty"`
	SegmentInputs          []string `json:"segment_inputs,omitempty"`
	TaskInstructions       string   `json:"task_instructions,omitempty"`
	TaskInstructionFile    string   `json:"task_instruction_file,omitempty"`
	TaskInstructionChannel string   `json:"task_instruction_channel,omitempty"`
	CreationID             string   `json:"creation_id,omitempty"`
	Incarnation            string   `json:"incarnation,omitempty"`
	TodoCreationID         string   `json:"todo_creation_id,omitempty"`
	Pane                   string   `json:"pane,omitempty"`
	ReclaimedHerdr         bool     `json:"reclaimed_herdr,omitempty"` // routing hint only, never a live binding
	// PersonaTab reports that Pane was opened by Persona itself (not adopted via Run Agent Here), so a herdr restart
	// that drops pane metadata tokens can safely restore persona_tab while the Agent is live there.
	PersonaTab        bool   `json:"persona_tab,omitempty"`
	Launcher          string `json:"launcher"`
	Model             string `json:"model,omitempty"`
	ModelFingerprint  string `json:"model_fingerprint,omitempty"`
	ModelEffort       string `json:"model_effort,omitempty"`
	CodexStartTier    string `json:"codex_start_tier,omitempty"`
	ModelFromRecovery bool   `json:"model_from_recovery,omitempty"` // Model came from automatic recovery, not an explicit pick (#15622)
	TaskExecution     bool   `json:"task_execution"`                // the last Assistant input used strict scheduled execution
	RuntimeAssistant  bool   `json:"runtime_assistant,omitempty"`   // the node started or addressed it as an assistant conversation
	Origin            string `json:"origin,omitempty"`              // manager-recorded conversation source, for model-call authorization
	OriginKnown       bool   `json:"origin_known,omitempty"`        // manager explicitly decided origin; false on pre-upgrade records
	Visitor           bool   `json:"visitor,omitempty"`             // manager-vouched visitor-tree session; sticky across reloads/restarts
	ConfigDir         string `json:"config_dir,omitempty"`
	Cwd               string `json:"cwd"`
	// MCPPolicy is the third-party MCP exposure this Agent started with. Nil on a row written before the policy keeps
	// the legacy inheritance behavior on resume; a non-nil policy is retained across restarts and launcher switches.
	MCPPolicy      *recordwire.MCPPolicy `json:"mcp_policy,omitempty"`
	TaskID         string                `json:"task_id,omitempty"`
	WorkspaceID    string                `json:"workspace_id,omitempty"`
	WorkspaceHost  string                `json:"workspace_host,omitempty"`
	WorkspaceLabel string                `json:"workspace_label,omitempty"`
	IsMain         bool                  `json:"is_main"`
	// IsLeader attests the conversation is a current direction lead (assistant.leaders) as the
	// manager decides, symmetric with IsMain. It gates the manager's idle/turn-end compaction
	// state on the node; a request that merely carries an idle_compaction policy cannot set it.
	IsLeader                bool                          `json:"is_leader,omitempty"`
	SupervisionInstructions string                        `json:"supervision_instructions,omitempty"`
	SupervisionRole         assistantwire.SupervisionRole `json:"supervision_role,omitempty"`
	StyleInstructions       string                        `json:"style_instructions,omitempty"`    // the tone card it runs with; never a guest's
	SessionProfile          string                        `json:"session_profile,omitempty"`       // manager-attested session profile ("router")
	SystemPrompt            string                        `json:"system_prompt,omitempty"`         // manager-attested router custom prompt; never a guest's
	Opening                 *OpeningRecord                `json:"opening_freeze,omitempty"`        // frozen per-conversation opening record; never a guest's or visitor's
	RouterPreassignedID     string                        `json:"router_preassigned_id,omitempty"` // preassigned router session id when runtime chose a different final id
	StartedAt               time.Time                     `json:"started_at"`
	ExternalResume          bool                          `json:"external_resume,omitempty"`
	LaunchTranscript        string                        `json:"launch_transcript,omitempty"`
	StopCause               proto.StopCause               `json:"stop_cause,omitempty"`
	StopCauseAt             int64                         `json:"stop_cause_at,omitempty"`

	// OrcaTerminal records the original terminal receipt for a Persona-opened Agent tab.
	OrcaTerminal *recordwire.OrcaTerminal `json:"orca_terminal,omitempty"`
	// RanAt: when a node last saw the Agent run (unix seconds), written at most every ranAtEvery and when it takes a pane
	// over. One that ran until shortly before this node started and is gone was stopped by the restart (interrupted.go, #11441).
	RanAt int64 `json:"ran_at,omitempty"`
	// SideOf: this session is a side chat opened from that session (fork_side.go, #19005); the list names it as the
	// row's parent_agent_id while both are listed, so it folds under it.
	SideOf string `json:"side_of,omitempty"`
	// SidePromoted makes an explicit owner promotion retryable without accepting arbitrary ordinary sessions.
	SidePromoted bool `json:"side_promoted,omitempty"`
	// Explicit subagent provenance supplied on session.start (e.g. POST /api/v1/sessions with is_subagent=true).
	IsSubagent      bool   `json:"is_subagent,omitempty"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	ParentMachineID string `json:"parent_machine_id,omitempty"`
	SubagentOrigin  string `json:"subagent_origin,omitempty"`
	// AwaitingFirstMessage: an empty start reserved this conversation without sending
	// a model input. Runtime instructions and the idle state wait for actual delivery.
	AwaitingFirstMessage bool `json:"awaiting_first_message,omitempty"`
	// FreshFork: a branch nothing has started yet (fork.go), which its first message starts (stopped.go). Written
	// through like the rest, so a node restart between the fork and that message does not leave the branch read-only
	// as a stopped Agent (#23004); cleared once it has run.
	FreshFork bool `json:"fresh_fork,omitempty"`
	// MainCompactWindow: the window the main conversation or a leader conversation last ran with
	// (modelExecution.MainCompactWindow). The node keeps it in memory for a start that carries no execution,
	// such as a manual compaction with no process running (assistant_compact.go).
	MainCompactWindow int `json:"main_compact_window,omitempty"`
	// AppMode / AppEffort: the permission mode and effort set on an assistant conversation (modes.go). AppMode
	// also retains a terminal Codex start constraint and an agy start's permission mode for later resumes and restarts.
	// They win over what its transcript recorded and outlive the node: an old "default" there no longer locks it in.
	// AppModeExplicit distinguishes a deliberate per-conversation mode from a legacy/default value; on Claude Code only
	// an explicit one outranks the manager's current default, while other agents always retain their legacy AppMode
	// precedence.
	// PlanThen: the mode this session, started in plan mode, goes on in once its plan is approved (planthen.go).
	PlanThen                 string `json:"plan_then"`
	PlanSelfEntered          bool   `json:"plan_self_entered,omitempty"`
	DispatchReadonly         bool   `json:"dispatch_readonly,omitempty"` // hub-resolved readonly capability; survives resume/switch
	SkipLiveReplies          bool   `json:"skip_live_replies,omitempty"`
	EnforceReadonlyRuntime   string `json:"enforce_readonly_runtime,omitempty"`
	EnforceReadonlyOSSandbox bool   `json:"enforce_readonly_os_sandbox,omitempty"`
	AppMode                  string `json:"app_mode,omitempty"`
	AppModeExplicit          bool   `json:"app_mode_explicit,omitempty"`
	AppModeAt                int64  `json:"app_mode_at,omitempty"`
	AutoDegraded             bool   `json:"auto_degraded,omitempty"`
	AppEffort                string `json:"app_effort,omitempty"`
	// DesktopImportPlan requires a plan-mode transcript before a pending Claude Desktop import.
	DesktopImportPlan bool `json:"desktop_import_plan"`
	// DesktopPendingModel / DesktopPendingEffort: requested initial Codex App settings still awaiting the owning
	// window's readback. They survive partial creation/restarts and must be confirmed before its first message.
	DesktopPendingModel  string `json:"desktop_pending_model,omitempty"`
	DesktopPendingEffort string `json:"desktop_pending_effort,omitempty"`
	// Queue-only seeds may retry a failed write (true) or only verify it (false). Other starts omit the flag.
	DesktopSeedRetry *bool `json:"desktop_seed_retry,omitempty"`
	// Tasks: the assistant conversation's background tasks and monitors running right now (node/assistant.go).
	Tasks []string `json:"tasks,omitempty"`
	// Compaction: the latest reported manual or idle compaction (assistant_compact.go).
	Compaction *proto.Compaction `json:"compaction,omitempty"`
	// AutomaticCompacts binds Persona requests to exact transcript boundary IDs.
	// Emit null when cleared; omission belongs to older nodes and preserves persisted provenance.
	AutomaticCompacts []recordwire.AutomaticCompact `json:"automatic_compacts"`
	// RecoveryPending survives restarts until an input carrying this checkpoint is delivered.
	RecoveryPending     string                       `json:"recovery_pending,omitempty"`
	RecoveryHookPending bool                         `json:"recovery_hook_pending,omitempty"`
	DiscussionLedger    string                       `json:"discussion_ledger,omitempty"`
	CompactProfile      compaction.CompactionProfile `json:"compact_profile,omitzero"`
	CompactInstructions string                       `json:"compact_instructions,omitempty"`
	// IdleCompaction is the main chat's user-idle clock and unattended compaction latch.
	IdleCompaction *recordwire.IdleCompactionState `json:"idle_compaction,omitempty"`
	// AgyIdleUncompactable marks an Antigravity session whose idle auto-compaction hit a permanent unreadable/missing
	// session error, so node restarts do not re-trigger fruitless compactions until the session advances or drops below
	// its token threshold.
	AgyIdleUncompactable *recordwire.AgyIdleMarker `json:"agy_idle_uncompactable,omitempty"`
	// AgyIdleCompacted records the last row timestamp at which idle auto-compaction already succeeded, so node
	// restarts do not immediately re-compact stale sessions whose reported context_tokens stay above threshold.
	AgyIdleCompacted *recordwire.AgyIdleMarker `json:"agy_idle_compacted,omitempty"`
	// Guest: a guest conversation's tools (assistant_guest.go): every process it runs in has no built-in tools and
	// only these of Persona's. Nil is an ordinary conversation; non-nil empty []string{} is a revoked/fail-closed guest.
	Guest []string `json:"guest"`
	// GuestKind is a guest conversation's kind: "" for an extension's, guestMeeting for a meeting's room
	// (assistant_guest.go), whose every process loads none of the owner's setup either.
	GuestKind string `json:"guest_kind,omitempty"`
	// GuestWebRead records whether a meeting room guest was explicitly granted WebFetch in addition to
	// WebSearch by the hub. Absent or false keeps meeting rooms on WebSearch only.
	GuestWebRead *bool `json:"guest_web_read,omitempty"`
	// GuestRoomID records the deterministic new_session_id pre-registered by the manager for a meeting room running
	// on a guest-isolated runtime under a runtime-owned session ID, so MCP calls resolve the room from turn 1.
	GuestRoomID string `json:"guest_room_id,omitempty"`
	// RevokedGuestRoomID is a restart-persistent tombstone for a revoked/deleted/aborted guest meeting room's
	// pre-registered GuestRoomID (while GuestRoomID itself is cleared to "" so byGuestRoom stays clear).
	RevokedGuestRoomID string `json:"revoked_guest_room_id,omitempty"`
	// Ultracode: what was last seen of ultracode in the process Persona runs this session in (agentexec/claude/ultracode). Written
	// by SetUltracode only, which never makes a record for a session that has none.
	Ultracode *recordwire.Ultracode `json:"ultracode_process,omitempty"`
	// PendingSwitch: a switch to another launcher waiting for the next message (switchflow/launcher.go), kept with the
	// record so a node restart neither loses it nor carries it out without the message. Written by QueueLauncher,
	// which never makes a record; cleared by the start that carries it out (which writes a new record).
	PendingSwitch *proto.PendingSwitch    `json:"pending_switch,omitempty"`
	PendingModel  *recordwire.QueuedModel `json:"pending_model,omitempty"`
	// ModelRecovery: the node's own bounded recovery has this protected conversation answering on another model, or
	// its chain was exhausted (#7824). Node-owned state, not a user preference: it never changes the configured model
	// and is cleared once the configured model runs again. Persisted so a node restart keeps the marker.
	ModelRecovery *proto.ModelRecovery `json:"model_recovery,omitempty"`
	// FollowsSetting marks a leader/supervisor conversation the manager sends with the main chat's model setting
	// (assistant/start.go). Together with IsMain it identifies the conversations the owner's recovery rule protects;
	// worker Agent conversations have neither flag.
	FollowsSetting bool `json:"follows_setting,omitempty"`
	// EngineHistory: the conversation's earlier stretches this session continues after a switch between Claude Code
	// and Codex (switchflow/move.go, Session.engine_history), oldest first. Only the session running the conversation now
	// has it: the switch that moves the conversation on gives it to the next session and clears it here. A start that
	// resumes the session keeps it.
	EngineHistory []proto.EngineLeg `json:"engine_history,omitempty"`
	// PendingHandoff: the handoff of a switch to this session whose first message a dialog held back (switchflow/move.go
	// startEngine): put in front of the next message sent to the session, then cleared (send.go).
	PendingHandoff *recordwire.Handoff `json:"pending_handoff,omitempty"`
	// EngineRuntime: the engine runtime (Paseo, Cindy) whose new start wrote this record (recordRuntimeStart). The
	// runtime keeps the Agent and none of its resumes writes the record again, so Cwd is where the Agent started; a
	// terminal start or resume writes a whole new record without it, and a launcher switch carries the switch's. An
	// extension's resume of a conversation its computer does not list passes on such a record alone, with no transcript
	// (resumeOutsideHealth, #10941).
	EngineRuntime string `json:"engine_runtime,omitempty"`
	// RemoteAgent latches true when the session has been associated with a remote assistant runtime
	// (caps.assistant && caps.remote_agent). Once latched, writes always require fresh confirmation across
	// disconnects, ownership changes, and restarts.
	RemoteAgent bool `json:"remote_agent,omitempty"`
	// RoundForkOf names the base background supervisor session when a supervision round's process forked a separate
	// Claude session id (assistant_round.go). Forked round branches inherit assistant identity and stay hidden from
	// the ordinary Agents list across node restarts.
	RoundForkOf string `json:"round_fork_of,omitempty"`
	// StartOpID is the X-Persona-Op-Id that started this session, kept so reconnect reconciliation after a mid-flight
	// disconnect or node restart can prove the start already ran (#10674).
	StartOpID string `json:"start_op_id,omitempty"`
	// StartTitle is the clipped first prompt of a Persona-started work agent pane (agytitle.go), shown before the
	// agent reports its conversation or generates its own title instead of the shell's agent-start-*.sh command.
	StartTitle string `json:"start_title,omitempty"`
	// InheritedTitle is the custom title carried by Clear Context and updated by later renames.
	InheritedTitle string `json:"inherited_title,omitempty"`
	// PendingRewindAnchor, PendingRewindCutUUID, and PendingRewindReset persist an assistant conversation
	// rewind until the next user message opens the replacement branch (assistant_rewind.go, #18238).
	PendingRewindAnchor  string `json:"pending_rewind_anchor,omitempty"`
	PendingRewindCutUUID string `json:"pending_rewind_cut_uuid,omitempty"`
	PendingRewindReset   bool   `json:"pending_rewind_reset,omitempty"`
	// PendingRewindCut is what a rewind waiting for its next message left out; RewindCuts the ones already followed by one
	// whose transcript does not show it by itself (transcript/rewind_point.go).
	PendingRewindCut    *assistantwire.RewindCut   `json:"pending_rewind_cut,omitempty"`
	RewindCuts          []assistantwire.RewindCut  `json:"rewind_cuts,omitempty"`
	RewindHeld          []assistantwire.RewindHeld `json:"rewind_held,omitempty"` // go in again before anything newer (sendHeld)
	ContentTaint        *proto.ContentTaint        `json:"content_taint,omitzero"`
	BoundaryConstraints *proto.BoundaryConstraints `json:"boundary_constraints,omitempty"`
}

func encodeRow(v row) wireRow {
	var w wireRow
	v.launch.encode(&w)
	v.lineage.encode(&w)
	v.pane.encode(&w)
	v.run.encode(&w)
	v.access.encode(&w)
	v.model.encode(&w)
	v.mode.encode(&w)
	v.send.encode(&w)
	v.segment.encode(&w)
	v.rewind.encode(&w)
	v.compact.encode(&w)
	return w
}

func decodeRow(w wireRow) row {
	return row{
		launch: decodeLaunch(w), lineage: decodeLineage(w), pane: decodePane(w), run: decodeRun(w), access: decodeAccess(w),
		model: decodeModel(w), mode: decodeMode(w), send: decodeSend(w), segment: decodeSegment(w), rewind: decodeRewind(w),
		compact: decodeCompact(w),
	}
}

// MarshalJSON encodes v in the stored format.
func (v row) MarshalJSON() ([]byte, error) { return json.Marshal(encodeRow(v)) }

// UnmarshalJSON decodes the stored format. A malformed record leaves v as it is.
func (v *row) UnmarshalJSON(data []byte) error {
	var w wireRow
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	*v = decodeRow(w)
	return nil
}
