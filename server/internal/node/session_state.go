package node

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/compaction/discussion"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// stateFile remembers which sessions Persona started and with which launcher. It lives in the hub's Postgres:
// loaded with `state.load` when the node starts and written through with `state.put` events. A session in Sessions
// is Persona's (takesReport, close and decorateIn's StartedByPersona go by that): what the node only observes of the
// user's own sessions never goes in (ultracode.go keeps that in memory, #5510).
type stateFile struct {
	// persistMu orders each snapshot and Sessions mutation with its persist callback. Acquire it before mu and release
	// it only after persist returns; neither n.mu nor mu is held across persist. Node recovery/ultracode writers take
	// their own lock (nodeassistant.Owner.RecordMark, ultracodeState.persistMu) before this one (releasing n.mu after their own snapshots),
	// and switchShare.drain releases switchShare.mu before adoptSwitch takes it.
	persistMu             sync.Mutex
	mu                    sync.Mutex
	visitorNotes          sync.Mutex              // noteVisitorProcesses alone, before the others
	Sessions              map[string]sessionState `json:"sessions"`
	olderStarts           map[string]bool
	startAliases          map[string]string
	provisionalGuestRooms record.GuestRoomClaims
	revokedGuests         map[string]revokedGuest
	revokedGuestRooms     map[string]revokedGuest
	// guestRooms indexes Sessions by non-empty GuestRoomID (room id -> session id) for hasGuestRoomID, which the session
	// list and the runtime host's events ask once per session: a scan of every record per call made those O(records x
	// sessions) under mu (#31687). Built by the first lookup; storeLocked and dropLocked set it to nil (rebuild) when a
	// write changes or removes a record's GuestRoomID, which only meeting rooms have.
	guestRooms      map[string]string
	pendingTaint    record.PendingTaintBook
	pendingBoundary record.PendingBoundaryBook
	persist         func(id string, v sessionState)
	onDelete        func(id string)
	// loading: the hub's copy has yet to come (Serve opens it before loadState runs, which closes it). Until then a
	// session missing from Sessions may still be Persona's. Nil once loaded.
	loading chan struct{}
}

type revokedGuest struct {
	kind string
	cwd  string
}

type sessionState struct {
	ModelSource modelhttp.Source `json:"model_source,omitzero"`
	// CodexGoalPause records that Persona, not the user, paused this goal and may resume it.
	CodexGoalPause *codexGoalPauseOwnership `json:"codex_goal_pause,omitempty"`

	VisitorProcess string `json:"visitor_process,omitempty"` // where Pi last ran a visitor's session
	SegmentRetired bool   `json:"segment_retired,omitempty"`
	// RetiredAtEpoch and MinSegmentEpoch are the segment's optional monotonic fence (#18578): the logical epoch its
	// last retirement named, and the lowest epoch a restore or send may still name once an activation sealed it.
	// A manager from before sends no segment_epoch and is never refused by them; neither ever goes down.
	RetiredAtEpoch         int64      `json:"retired_at_epoch,omitempty"`
	MinSegmentEpoch        int64      `json:"min_segment_epoch,omitempty"`
	SegmentOperation       string     `json:"segment_operation,omitempty"`
	SegmentInputs          []string   `json:"segment_inputs,omitempty"`
	TaskInstructions       string     `json:"task_instructions,omitempty"`
	TaskInstructionFile    string     `json:"task_instruction_file,omitempty"`
	TaskInstructionChannel string     `json:"task_instruction_channel,omitempty"`
	CreationID             string     `json:"creation_id,omitempty"`
	Incarnation            string     `json:"incarnation,omitempty"`
	TodoCreationID         string     `json:"todo_creation_id,omitempty"`
	Pane                   string     `json:"pane,omitempty"`
	paneRun                *time.Time // local to this node, a distinct identity per confirmed terminal launch
	ReclaimedHerdr         bool       `json:"reclaimed_herdr,omitempty"` // routing hint only, never a live binding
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
	Opening                 *record.OpeningRecord         `json:"opening_freeze,omitempty"`        // frozen per-conversation opening record; never a guest's or visitor's
	RouterPreassignedID     string                        `json:"router_preassigned_id,omitempty"` // preassigned router session id when runtime chose a different final id
	StartedAt               time.Time                     `json:"started_at"`
	ExternalResume          bool                          `json:"external_resume,omitempty"`
	LaunchTranscript        string                        `json:"launch_transcript,omitempty"`
	StopCause               proto.StopCause               `json:"stop_cause,omitempty"`
	StopCauseAt             int64                         `json:"stop_cause_at,omitempty"`

	// OrcaTerminal records the original terminal receipt for a Persona-opened Agent tab.
	OrcaTerminal *orcaTerminalOwner `json:"orca_terminal,omitempty"`
	// OrcaBackendWorkspace is restored from the node's durable backend session index.
	OrcaBackendWorkspace bool `json:"-"`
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
	// Ultracode: what was last seen of ultracode in the process Persona runs this session in (ultracode.go). Written
	// by setUltracode only, which never makes a record for a session that has none.
	Ultracode *ultracodeRecord `json:"ultracode_process,omitempty"`
	// PendingSwitch: a switch to another launcher waiting for the next message (launcher_switch.go), kept with the
	// record so a node restart neither loses it nor carries it out without the message. Written by queueSwitch,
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
	// and Codex (engine_switch.go, Session.engine_history), oldest first. Only the session running the conversation now
	// has it: the switch that moves the conversation on gives it to the next session and clears it here. A start that
	// resumes the session keeps it.
	EngineHistory []proto.EngineLeg `json:"engine_history,omitempty"`
	// PendingHandoff: the handoff of a switch to this session whose first message a dialog held back (engine_switch.go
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
	contentTaintCleared bool                       `json:"-"`
}

// recordIdentity names the stored pointer instances a clear/retry snapshot must compare by identity.
type recordIdentity struct {
	pendingSwitch *proto.PendingSwitch
	pendingModel  *recordwire.QueuedModel
	ultracode     *ultracodeRecord
}

func newState() *stateFile { return &stateFile{Sessions: map[string]sessionState{}} }

// cloneState deep-copies exported reference members; paneRun stays shallow as an immutable per-launch identity pointer.
func cloneState(v sessionState) sessionState {
	cp := v
	record.DeepCopyExported(&cp)
	return cp
}

// merge adds sessions loaded from the hub without overwriting ones touched since the node started.
// Callers holding persistMu (such as fetchState) invoke merge directly; persist callbacks run after releasing s.mu.
func (s *stateFile) merge(m map[string]sessionState) {
	type pendingWrite struct {
		id string
		v  sessionState
	}
	var overrides []pendingWrite
	s.mu.Lock()
	for id, v := range m {
		if observationOnly(v) {
			continue // not Persona's, and what it says of the user's session is not kept either (observationOnly)
		}
		if rev, revoked := s.revokedGuests[id]; revoked {
			changed := false
			if rev.cwd == "" && strings.TrimSpace(v.Cwd) != "" {
				rev.cwd = strings.TrimSpace(v.Cwd)
				changed = true
			}
			if sk := record.SpecificGuestKind(rev.kind, v.GuestKind); sk != "" && rev.kind != sk {
				rev.kind = sk
				changed = true
			}
			if changed {
				s.revokedGuests[id] = rev
			}
			if rid := cmp.Or(strings.TrimSpace(v.RevokedGuestRoomID), strings.TrimSpace(v.GuestRoomID)); rid != "" {
				if s.revokedGuestRooms == nil {
					s.revokedGuestRooms = map[string]revokedGuest{}
				}
				prevRoom := s.revokedGuestRooms[rid]
				effKind := cmp.Or(record.SpecificGuestKind(prevRoom.kind, rev.kind, v.GuestKind), guestMeeting)
				s.revokedGuestRooms[rid] = revokedGuest{kind: effKind, cwd: cmp.Or(prevRoom.cwd, rev.cwd, strings.TrimSpace(v.Cwd))}
			}
			continue
		}
		if cur, ok := s.Sessions[id]; !ok {
			if len(v.SegmentInputs) > 0 {
				v.SegmentInputs = record.MergeSegmentInputs(nil, v.SegmentInputs)
			}
			if v.Guest != nil && len(v.Guest) == 0 {
				revRoomID := cmp.Or(strings.TrimSpace(v.RevokedGuestRoomID), strings.TrimSpace(v.GuestRoomID))
				effKind := record.SpecificGuestKind(v.GuestKind)
				v.Guest = []string{}
				v.GuestKind = cmp.Or(effKind, "revoked")
				v.GuestRoomID = ""
				v.RevokedGuestRoomID = revRoomID
				if s.revokedGuests == nil {
					s.revokedGuests = map[string]revokedGuest{}
				}
				s.revokedGuests[id] = revokedGuest{kind: v.GuestKind, cwd: strings.TrimSpace(v.Cwd)}
				if revRoomID != "" {
					if s.revokedGuestRooms == nil {
						s.revokedGuestRooms = map[string]revokedGuest{}
					}
					prevRoom := s.revokedGuestRooms[revRoomID]
					s.revokedGuestRooms[revRoomID] = revokedGuest{kind: cmp.Or(record.SpecificGuestKind(prevRoom.kind, effKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, strings.TrimSpace(v.Cwd))}
				}
			}
			if tainted, bounded := s.pendingTaint.Reconcile(id, &v.ContentTaint, &v.contentTaintCleared), s.pendingBoundary.Reconcile(id, &v.BoundaryConstraints); tainted || bounded {
				overrides = append(overrides, pendingWrite{id: id, v: v})
			}
			s.storeLocked(id, v)
		} else {
			cur.keepLaunchMetadata(v)
			cur.DiscussionLedger = discussion.Reconcile(id, v.DiscussionLedger, cur.DiscussionLedger)
			cur.SidePromoted = cur.SidePromoted || v.SidePromoted
			if cur.SidePromoted {
				cur.SideOf = ""
			} else {
				cur.SideOf = cmp.Or(cur.SideOf, v.SideOf)
			}
			if cur.CodexGoalPause == nil {
				cur.CodexGoalPause = v.CodexGoalPause
			}
			cur.SegmentOperation = cmp.Or(cur.SegmentOperation, v.SegmentOperation)
			if len(v.SegmentInputs) > 0 {
				cur.SegmentInputs = record.MergeSegmentInputs(v.SegmentInputs, cur.SegmentInputs)
			}
			cur.LaunchTranscript = cmp.Or(cur.LaunchTranscript, v.LaunchTranscript)
			cur.TodoCreationID = cmp.Or(cur.TodoCreationID, v.TodoCreationID)
			cur.DispatchReadonly = cur.DispatchReadonly || v.DispatchReadonly
			cur.BoundaryConstraints = proto.MergeBoundaryConstraints(cur.BoundaryConstraints, v.BoundaryConstraints)
			record.MergeReadonlyBinding(&cur.EnforceReadonlyRuntime, &cur.EnforceReadonlyOSSandbox, v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox)
			if v.RuntimeAssistant && cur.Pane == "" {
				cur.RuntimeAssistant = true
			}
			if v.Guest != nil && len(v.Guest) == 0 {
				revRoomID := cmp.Or(strings.TrimSpace(cur.RevokedGuestRoomID), strings.TrimSpace(v.RevokedGuestRoomID), strings.TrimSpace(cur.GuestRoomID), strings.TrimSpace(v.GuestRoomID))
				effKind := record.SpecificGuestKind(cur.GuestKind, v.GuestKind)
				cur.Guest = []string{}
				cur.GuestKind = cmp.Or(effKind, "revoked")
				cur.GuestRoomID = ""
				cur.RevokedGuestRoomID = revRoomID
				if s.revokedGuests == nil {
					s.revokedGuests = map[string]revokedGuest{}
				}
				effCwd := cmp.Or(strings.TrimSpace(cur.Cwd), strings.TrimSpace(v.Cwd))
				s.revokedGuests[id] = revokedGuest{kind: cur.GuestKind, cwd: effCwd}
				if revRoomID != "" {
					if s.revokedGuestRooms == nil {
						s.revokedGuestRooms = map[string]revokedGuest{}
					}
					prevRoom := s.revokedGuestRooms[revRoomID]
					s.revokedGuestRooms[revRoomID] = revokedGuest{kind: cmp.Or(record.SpecificGuestKind(prevRoom.kind, effKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, effCwd)}
				}
			} else {
				if cur.Guest == nil && v.Guest != nil {
					cur.Guest = slices.Clone(v.Guest)
				}
				cur.GuestKind = cmp.Or(record.SpecificGuestKind(cur.GuestKind, v.GuestKind), cur.GuestKind, v.GuestKind)
				cur.GuestRoomID = cmp.Or(cur.GuestRoomID, v.GuestRoomID)
				cur.RevokedGuestRoomID = cmp.Or(cur.RevokedGuestRoomID, v.RevokedGuestRoomID)
			}
			cur.RemoteAgent = cur.RemoteAgent || v.RemoteAgent
			if tainted, bounded := s.pendingTaint.Reconcile(id, &cur.ContentTaint, &cur.contentTaintCleared), s.pendingBoundary.Reconcile(id, &cur.BoundaryConstraints); tainted || bounded {
				overrides = append(overrides, pendingWrite{id: id, v: cur})
			}
			s.storeLocked(id, cur)
		}
		s.indexStartAlias(id, s.Sessions[id].LaunchTranscript)
	}
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		for _, ov := range overrides {
			persist(ov.id, ov.v)
		}
	}
}

func recordsMatchRemote(a, b sessionState) bool {
	aj, errA := json.Marshal(a)
	bj, errB := json.Marshal(b)
	return errA == nil && errB == nil && resident.StateMatchesRemote(aj, bj)
}

func (s *stateFile) inspectForLoad(id string) (sessionState, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.Sessions[id]
	_, revoked := s.revokedGuests[id]
	return cloneState(row), ok, revoked
}

// reconcileRemote merges the manager copy with unacknowledged writes under persistMu and resends missing records.
func (s *stateFile) reconcileRemote(remote map[string]sessionState, dirty *resident.StateDirty,
	resend func(id string, v sessionState, version, epoch uint64)) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if dirty == nil {
		s.merge(remote)
		return
	}
	encoded := make(map[string][]byte, len(remote))
	for id, value := range remote {
		if raw, err := json.Marshal(value); err == nil {
			encoded[id] = raw
		}
	}
	record.ReconcileRemote(remote, record.NewRemoteReconcileDeps[sessionState](
		dirty.ReconcileRemote(encoded), dirty.ConnEpoch(), s.merge, s.inspectForLoad,
		func(v sessionState) bool { return v.Guest != nil && len(v.Guest) == 0 },
		recordsMatchRemote, dirty.ClearClean, resend,
	))
}

func (v *sessionState) keepLaunchMetadata(previous sessionState) {
	fields := func(s *sessionState) *record.MetadataFieldSet {
		return record.NewMetadataFieldSet(
			&s.CompactProfile, &s.CompactInstructions, &s.RetiredAtEpoch, &s.MinSegmentEpoch,
			&s.Cwd, &s.Launcher, &s.VisitorProcess, &s.InheritedTitle, &s.Visitor, &s.StartedAt,
			&s.MCPPolicy, &s.ContentTaint, &s.contentTaintCleared, &s.Guest, &s.Opening,
			&s.SessionProfile, &s.SystemPrompt, &s.RouterPreassignedID, &s.StartOpID)
	}
	record.KeepLaunchMetadata(fields(v), fields(&previous))
}

func (s *stateFile) boundaryConstraints(id string) *proto.BoundaryConstraints {
	if s == nil || id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.Sessions[id]; ok {
		return v.BoundaryConstraints.Clone()
	}
	return s.pendingBoundary.Get(id)
}

// setBoundaryConstraints adds bc to what session id is held to: on its record, else pending until it has one.
func (s *stateFile) setBoundaryConstraints(id string, bc *proto.BoundaryConstraints) {
	if s == nil || id == "" || !bc.Active() {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.Sessions[id]
	if !ok {
		s.pendingBoundary.Record(id, bc)
		s.mu.Unlock()
		return
	}
	s.pendingBoundary.Delete(id)
	v.BoundaryConstraints = bc.Clone() // storeLocked adds the record's own
	s.storeAndUnlock(id, v)
}

func (s *stateFile) contentTaint(id string) *proto.ContentTaint {
	if s == nil || id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.Sessions[id]; ok {
		return v.ContentTaint.Clone()
	}
	return s.pendingTaint.Get(id)
}

// setContentTaint adds ct to session id's taint or, without one, clears it: on its record, else pending until it has one.
func (s *stateFile) setContentTaint(id string, ct *proto.ContentTaint, clear bool) {
	if s == nil || id == "" || (!ct.Active() && !clear) {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.Sessions[id]
	if !ok {
		s.pendingTaint.Record(id, ct, clear)
		s.mu.Unlock()
		return
	}
	s.pendingTaint.Delete(id)
	if ct.Active() {
		v.ContentTaint, v.contentTaintCleared = proto.MergeContentTaint(v.ContentTaint, ct), false
	} else {
		v.ContentTaint, v.contentTaintCleared = nil, true
	}
	s.storeAndUnlock(id, v)
}

// adoptPending makes s, which nothing uses yet, the newest connection's store, with what the one before still holds for
// sessions without a record: no hub was sent it. s stays locked until it is filled: the next connection may ask at once.
func (s *stateFile) adoptPending(newest *atomic.Pointer[stateFile]) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last := newest.Swap(s); last != nil {
		last.mu.Lock()
		defer last.mu.Unlock()
		recorded := func(id string) bool { _, ok := last.Sessions[id]; return ok }
		s.pendingTaint, s.pendingBoundary = last.pendingTaint.ForNext(recorded), last.pendingBoundary.ForNext(recorded)
	}
}

// acceptedStart is what a runtime's accepted start says of its session; runtime is the one that enforces read-only, if any.
type acceptedStart struct {
	launcher, cwd, model, effort, insteadModel, runtime string
	taskInstructions, taskInstructionChannel            string
	hasTaskInstructions                                 bool
	dispatch, sandbox, remote, keepDefaultModel         bool
}

// admit tightens v by what an accepted start proves and fills in the launcher and directory v lacks. The accept
// operations below run while the runtime registry is locked: no connection has the session before its record is limited.
func (v *sessionState) admit(st acceptedStart) bool {
	runtime, sandbox := v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox
	record.MergeReadonlyBinding(&runtime, &sandbox, st.runtime, st.sandbox)
	changed := cmp.Or(record.SetIf(&v.EnforceReadonlyRuntime, runtime, true), record.SetIf(&v.EnforceReadonlyOSSandbox, sandbox, true), record.SetIf(&v.DispatchReadonly, true, st.dispatch),
		record.SetIf(&v.RemoteAgent, true, st.remote), record.SetIf(&v.Launcher, st.launcher, v.Launcher == ""), record.SetIf(&v.Cwd, st.cwd, v.Cwd == ""))
	if st.hasTaskInstructions {
		changed = cmp.Or(changed,
			record.SetIf(&v.TaskInstructions, st.taskInstructions, st.taskInstructions != ""),
			record.SetIf(&v.TaskInstructionChannel, st.taskInstructionChannel, true))
	}
	return changed
}

// acceptStart records a runtime's new session: the first transcript it names stays, and engine is for a record made here.
func (s *stateFile) acceptStart(id string, st acceptedStart, transcript, engine string) {
	if s.update(id, func(v *sessionState) bool {
		first := v.LaunchTranscript == ""
		if first {
			s.indexStartAlias(id, transcript)
		}
		clearModel := st.model == "" && (st.keepDefaultModel || st.insteadModel != "")
		modelChanged := record.SetIf(&v.Model, st.model, st.model != "" || clearModel)
		return cmp.Or(v.admit(st), modelChanged, record.SetIf(&v.ModelFingerprint, "", modelChanged), record.SetIf(&v.ModelEffort, st.effort, st.effort != ""), record.SetIf(&v.LaunchTranscript, transcript, first))
	}) {
		return
	}
	v := sessionState{StartedAt: time.Now().UTC(), Model: st.model, ModelEffort: st.effort, EngineRuntime: engine, LaunchTranscript: transcript}
	v.admit(st)
	s.put(id, v)
}

// acceptRemote marks a branch of a remote agent's session, which is one too.
func (s *stateFile) acceptRemote(id string) {
	s.update(id, func(v *sessionState) bool { return record.SetIf(&v.RemoteAgent, true, true) })
}

// acceptAgyStart records a new Antigravity session. A managed launcher replaces the record's unless a runtime is bound.
func (s *stateFile) acceptAgyStart(id string, st acceptedStart, mode string, asked, degraded bool, src modelhttp.Source, managed bool) {
	if s.update(id, func(v *sessionState) bool {
		changed := v.admit(st)
		return cmp.Or(changed, record.SetIf(&v.Model, st.model, st.model != ""), record.SetIf(&v.ModelEffort, st.effort, st.effort != ""),
			record.SetIf(&v.AppMode, mode, mode != ""), record.SetIf(&v.AutoDegraded, degraded, asked),
			record.SetIf(&v.Launcher, st.launcher, managed && v.EnforceReadonlyRuntime == ""), record.SetIf(&v.ModelSource, src, src.Role != ""))
	}) {
		return
	}
	v := sessionState{ModelSource: src, Model: st.model, ModelEffort: st.effort, AppMode: mode, AutoDegraded: degraded, StartedAt: time.Now().UTC()}
	v.admit(st)
	s.put(id, v)
}

// acceptAgyResume records what a resumed Antigravity session proved; one that proved nothing gets no record.
func (s *stateFile) acceptAgyResume(id string, st acceptedStart, src modelhttp.Source) {
	now := time.Now().UTC()
	initial := sessionState{ModelSource: src, Launcher: st.launcher, Cwd: st.cwd, StartedAt: now}
	initial.admit(st)
	s.updateOrCreate(id, initial, func(v *sessionState) bool {
		return cmp.Or(v.admit(st), record.SetIf(&v.ModelSource, src, src.Role != ""), record.SetIf(&v.StartedAt, now, v.StartedAt.IsZero()))
	})
}

// clearTaskInstructionChannel marks formerly dedicated task instructions as folded into conversation history.
func (s *stateFile) clearTaskInstructionChannel(id string) {
	s.update(id, func(v *sessionState) bool {
		return record.SetIf(&v.TaskInstructionChannel, "", v.TaskInstructionChannel != "")
	})
}

// acceptReadonlyAssistant records a read-only assistant's start. An origin the record knows stays.
func (s *stateFile) acceptReadonlyAssistant(id string, st acceptedStart, main bool, origin string, originKnown bool) {
	now := time.Now().UTC()
	s.updateOrCreate(id, sessionState{Origin: origin}, func(v *sessionState) bool {
		learned := originKnown && !v.OriginKnown
		return cmp.Or(v.admit(st), record.SetIf(&v.RuntimeAssistant, true, true), record.SetIf(&v.IsMain, main, true), record.SetIf(&v.Origin, origin, learned),
			record.SetIf(&v.OriginKnown, true, learned), record.SetIf(&v.StartedAt, now, v.StartedAt.IsZero()))
	})
}

// reserveStart records an async start when it is answered: the model it asked for and the policy it will run with. Nothing
// runs yet, so it names no pane.
func (s *stateFile) reserveStart(id string, spec *startSpec, at time.Time, policy recordwire.MCPPolicy, taskHost string) {
	e := spec.execution
	v := sessionState{Launcher: spec.launcher, Cwd: spec.cwd, StartedAt: at, Model: e.Model, Visitor: e.Visitor, MCPPolicy: &policy}
	if ts := e.taskSpace; ts != nil {
		v.TaskID, v.WorkspaceHost, v.WorkspaceID, v.WorkspaceLabel = ts.task, taskHost, ts.id, ts.label
	}
	s.put(id, v)
}

// startPlace is where a terminal start put its Agent, as its host proved it before the record is written (startPlaceOf).
type startPlace struct {
	pane, taskHost   string
	task             *taskSpace // nil without one
	owner            *orcaTerminalOwner
	backend, adopted bool                // adopted: the user's pane, not a tab the start opened
	cleared          *sessionClearLaunch // the conversation Clear Context replaces, nil for none
	retry            *retryStart         // same-id clear/restart credential, nil for ordinary starts
}

// retryStart is the one-shot credential of a same-id clear start and its rollback. It never enters the record or a
// stored field; the address is shared with the start path so it can report the failed model instance it wrote.
type retryStart struct {
	id       string
	previous sessionState
	identity *recordIdentity
	failed   *recordwire.QueuedModel
}

type retryStartKey struct{}

func withRetryStart(ctx context.Context, start *retryStart) context.Context {
	return context.WithValue(ctx, retryStartKey{}, start)
}

func retryStartFrom(ctx context.Context) *retryStart {
	r, _ := ctx.Value(retryStartKey{}).(*retryStart)
	return r
}

// retryGroupOf projects the record groups the retry rule owns into the
// record package's value type.
func retryGroupOf(v sessionState, identity *recordIdentity) record.RetryGroup {
	pendingSwitch, pendingModel := v.PendingSwitch, v.PendingModel
	if identity != nil {
		pendingSwitch, pendingModel = identity.pendingSwitch, identity.pendingModel
	}
	return record.NewRetryGroup(v.Tasks, v.TaskID, v.WorkspaceID, v.WorkspaceHost, v.WorkspaceLabel,
		pendingSwitch, pendingModel)
}

// keepUltracode preserves an ultracode observation written during the retry
// window; the record package cannot name the root-only ultracode type.
func keepUltracode(v *sessionState, cur, before sessionState, identity *recordIdentity) {
	beforeUltracode := before.Ultracode
	if identity != nil {
		beforeUltracode = identity.ultracode
	}
	if cur.Ultracode != beforeUltracode {
		v.Ultracode = cur.Ultracode
	}
}

// keepDuringRetry merges the record-owned groups through the record rule and
// keeps the root-only ultracode observation. Callers hold persistMu and mu.
func (v *sessionState) keepDuringRetry(cur, before sessionState, identity *recordIdentity) {
	record.NewRetryFieldSet(&v.Tasks, &v.TaskID, &v.WorkspaceID, &v.WorkspaceHost, &v.WorkspaceLabel,
		&v.PendingSwitch, &v.PendingModel).Keep(retryGroupOf(cur, nil), retryGroupOf(before, identity))
	keepUltracode(v, cur, before, identity)
}

// clearSnapshot returns a query copy together with the stored pointer instances under one record lock.
func (s *stateFile) clearSnapshot(id string) (sessionState, *recordIdentity, bool) {
	if s == nil {
		return sessionState{}, nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	if !ok {
		return sessionState{}, nil, false
	}
	return cloneState(v), &recordIdentity{v.PendingSwitch, v.PendingModel, v.Ultracode}, true
}

// startTerminal records v, a start that has its pane, under the id its session has now (current), which it returns. The
// record before, of which at keeps what stays, and the write are of that one id, with no move between them.
// resume is non-nil for a resumed Claude start: the fields that belong to a later writer are inherited from the row as
// read under P, and only the pre-tab pick still current is marked failed. The second return reports that the failed pick
// was committed and may be settled out of the switch book.
func (s *stateFile) startTerminal(ctx context.Context, id string, current func(string) string, at startPlace, v sessionState, resume *resumePick) (string, bool) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	id = current(id)
	previous, had := s.readRow(id)
	var failed *recordwire.QueuedModel
	if resume != nil {
		// Inherit the current row's values at write time, not the snapshot read before the tab opened.
		vFields := record.NewResumeFieldSet(&v.StartedAt, &v.Cwd, &v.PendingSwitch, &v.PendingHandoff,
			&v.EngineHistory, &v.FreshFork, &v.PendingModel)
		prevFields := record.NewResumeFieldSet(&previous.StartedAt, &previous.Cwd, &previous.PendingSwitch,
			&previous.PendingHandoff, &previous.EngineHistory, &previous.FreshFork, &previous.PendingModel)
		memoryPick := resume.memoryCurrent != nil
		memoryCurrent := false
		if memoryPick {
			memoryCurrent = resume.memoryCurrent(id)
		}
		failed = record.ResumeInherit(vFields, prevFields, resume.pick, memoryPick, memoryCurrent, modelpool.ErrQueuedModelGone.Error())
		v.Ultracode = previous.Ultracode
	}

	v.Pane, v.OrcaTerminal, v.OrcaBackendWorkspace = at.pane, at.owner, at.backend
	if ts := at.task; ts != nil {
		v.TaskID, v.WorkspaceHost = ts.task, at.taskHost
		same := had && previous.WorkspaceHost == v.WorkspaceHost && previous.TaskID == v.TaskID
		v.WorkspaceID, v.WorkspaceLabel = record.TaskPlace(ts.current(), ts.label, previous.WorkspaceID, previous.WorkspaceLabel, ts.adopted, same)
	}
	if legs, ok := engineHistoryOf(ctx); ok { // a switch from another engine starts it (engine_switch.go)
		v.EngineHistory = legs
	}
	if host.ParsePane(v.Pane).Kind == host.Herdr {
		v.PersonaTab = !at.adopted || previous.PersonaTab && previous.Pane == v.Pane
	}
	v.inheritCleared(at.cleared)
	if at.retry != nil && at.retry.id == id && had {
		// A same-id clear start must not overwrite tasks, placement, the model pick or ultracode edits written
		// between planning the clear and this write.
		v.keepDuringRetry(previous, at.retry.previous, at.retry.identity)
	}
	s.putPersistLocked(id, v)

	clear := false
	if failed != nil {
		if at.retry != nil {
			at.retry.failed = failed
		}
		if cur, ok := s.readRow(id); ok && cur.PendingModel == failed {
			clear = true
		}
	}
	return id, clear
}

// inheritCleared keeps the Agent's identity in Persona without copying conversational state or history.
func (v *sessionState) inheritCleared(p *sessionClearLaunch) {
	if p == nil {
		return
	}
	old := p.previous
	v.InheritedTitle, v.PersonaTab, v.DispatchReadonly, v.SkipLiveReplies = p.title, old.PersonaTab, v.DispatchReadonly || old.DispatchReadonly, v.SkipLiveReplies || old.SkipLiveReplies
	v.BoundaryConstraints = proto.MergeBoundaryConstraints(v.BoundaryConstraints, old.BoundaryConstraints)
	v.TaskID, v.WorkspaceID, v.WorkspaceHost, v.WorkspaceLabel = old.TaskID, old.WorkspaceID, old.WorkspaceHost, old.WorkspaceLabel
	v.SideOf, v.IsSubagent = old.SideOf, old.IsSubagent
	v.ParentSessionID, v.ParentMachineID, v.SubagentOrigin = old.ParentSessionID, old.ParentMachineID, old.SubagentOrigin
}

// claudeStartFacts is what a Claude start settled before it had a tab. resume is the pre-tab pick a resume goes on; nil
// for an ordinary new start.
type claudeStartFacts struct {
	effort, mode, planThen, instructionFile, instructionChannel string
	explicitMode, readonly, visitor, skipLiveReplies            bool
	policy                                                      *recordwire.MCPPolicy
	resume                                                      *resumePick
}

// startClaude records a Claude start and reports whether its captured pick was committed as failed and may be settled
// in the switch book.
func (s *stateFile) startClaude(ctx context.Context, id string, current func(string) string, at startPlace, launcher, cwd string, e modelExecution, c claudeStartFacts) bool {
	v := sessionState{ModelSource: e.Source, Launcher: launcher, ConfigDir: e.ConfigDir, Cwd: cwd, MCPPolicy: recordwire.CloneMCPPolicy(c.policy), StartedAt: time.Now().UTC(), Model: e.Model, ModelEffort: c.effort, ModelFingerprint: e.Fingerprint,
		PlanThen: c.planThen, DispatchReadonly: c.readonly, SkipLiveReplies: c.skipLiveReplies, Visitor: c.visitor, AppMode: c.mode, AppModeExplicit: c.explicitMode, TaskInstructions: e.TaskInstructions, TaskInstructionFile: c.instructionFile, TaskInstructionChannel: c.instructionChannel}
	if c.resume != nil {
		v.ExternalResume = !s.ownsLaunch(id)
	}
	_, clear := s.startTerminal(ctx, id, current, at, v, c.resume)
	return clear
}

// codexStarted is what a Codex start and its waiting row say alike.
func codexStarted(launcher, cwd, mode string, e modelExecution, began time.Time) sessionState {
	v := sessionState{Launcher: launcher, Cwd: cwd, StartedAt: began.UTC(), Model: e.Model, ModelEffort: e.Effort, CodexStartTier: e.ServiceTier, DispatchReadonly: e.EnforceReadonly}
	v.AppMode, v.PlanThen = codex.KeptStartMode(mode, e.PlanThen)
	return v
}

// startCodex records a Codex start whose thread is known. dedicated: its task instructions have a channel of their own.
func (s *stateFile) startCodex(ctx context.Context, id string, current func(string) string, at startPlace, launcher, cwd, mode string, e modelExecution, began time.Time, dedicated bool) {
	v := codexStarted(launcher, cwd, mode, e, began)
	v.Visitor, v.ModelSource, v.TaskInstructions = e.Visitor, e.Source, e.TaskInstructions
	if dedicated {
		v.TaskInstructionChannel = "codex"
	}
	s.startTerminal(ctx, id, current, at, v, nil)
}

// startCodexWait records the waiting row of a Codex opened with no message, for its thread to take.
func (s *stateFile) startCodexWait(id string, at startPlace, launcher, cwd, mode string, e modelExecution, began time.Time) {
	v := codexStarted(launcher, cwd, mode, e, began)
	v.Pane, v.OrcaBackendWorkspace = at.pane, at.backend
	v.inheritCleared(at.cleared)
	if at.retry != nil && at.retry.id == id {
		if cur, had := s.readRow(id); had {
			v.keepDuringRetry(cur, at.retry.previous, at.retry.identity)
		}
	}
	s.put(id, v)
}

// startWorkAgent records a pi, Cursor or Antigravity start; mode is the one its flags started it in.
func (s *stateFile) startWorkAgent(ctx context.Context, id string, current func(string) string, at startPlace, launcher, cwd, model, effort, mode, title string, src modelhttp.Source) string {
	v := sessionState{ModelSource: src, Launcher: launcher, Cwd: cwd, Model: model, ModelEffort: effort, AppMode: mode, StartTitle: title, StartedAt: time.Now().UTC()}
	id, _ = s.startTerminal(ctx, id, current, at, v, nil)
	return id
}

// startOtherAgent records a start the host found by itself. A resume stays in the space it was recorded in.
func (s *stateFile) startOtherAgent(ctx context.Context, id string, current func(string) string, at startPlace, launcher, cwd, model, effort string, resumed bool) string {
	v := sessionState{Launcher: launcher, Cwd: cwd, Model: model, ModelEffort: effort, StartedAt: time.Now().UTC(), ExternalResume: resumed && !s.ownsLaunch(id)}
	if previous, _ := s.get(id); resumed {
		v.Cwd = record.KeepSpaceCwd(previous.Cwd, cwd)
	}
	id, _ = s.startTerminal(ctx, id, current, at, v, nil)
	return id
}

// resumeCodex records what a Codex thread was resumed with, also when the start was not confirmed: it may be up by now.
func (s *stateFile) resumeCodex(id, launcher, cwd, mode, pane string) {
	s.updateOrCreate(id, sessionState{ExternalResume: !s.ownsLaunch(id)}, func(v *sessionState) bool {
		v.Launcher, v.Cwd, v.AppMode, v.Pane = launcher, cwd, mode, pane
		return true
	})
}

// takeOverCodex records a thread another program ran, once its new terminal has it.
func (s *stateFile) takeOverCodex(id, launcher, cwd, pane string) {
	s.put(id, sessionState{Launcher: launcher, Cwd: cwd, Pane: pane})
}

// startAgyCompanion records the companion row of an Antigravity pane that runs as st says, in mode.
func (s *stateFile) startAgyCompanion(id string, st herdr.BackfillState, mode string) {
	s.put(id, sessionState{Launcher: st.Launcher, Cwd: st.Cwd, Model: st.Model, ModelEffort: st.ModelEffort, AppMode: mode, StartedAt: st.StartedAt})
}

// followRename has a title carried over by Clear Context follow a rename the Agent took; one that has none gets none.
func (s *stateFile) followRename(id, title string) {
	s.update(id, func(v *sessionState) bool { return record.SetIf(&v.InheritedTitle, title, v.InheritedTitle != "") })
}

// The operations below say of a session that has started who asked for it. They go to the id it has by then (current): a
// scan may have named it since the start answered.

// startedRow is the record of a started session that has none yet.
func startedRow(started *proto.Session) sessionState {
	return sessionState{Launcher: started.Launcher, Cwd: started.Cwd, StartedAt: time.Now().UTC()}
}

// identifyStart keeps the first op_id of a start, so start.status finds it after a node restart (#10674).
func (s *stateFile) identifyStart(started *proto.Session, current func(string) string, opID string) {
	if started == nil || started.SessionID == "" {
		return
	}
	panes.WriteCurrent(started.SessionID, current, func(id string) {
		s.updateOrCreate(id, startedRow(started), func(v *sessionState) bool { return record.SetIf(&v.StartOpID, opID, v.StartOpID == "") })
	})
}

// confirmCreation records a sharing receipt, when it is whole, and the first to-do in one write. A receipt other than the
// recorded one changes nothing: agreed is false. shown is the creation id to list, sent whether there was a way to send it.
func (s *stateFile) confirmCreation(started *proto.Session, current func(string) string, creation, incarnation, todo string) (shown string, sent, agreed bool) {
	if creation == "" || incarnation == "" {
		creation, incarnation = "", ""
	}
	shown = cmp.Or(todo, legacyTodoCreationID(creation))
	panes.WriteCurrent(started.SessionID, current, func(id string) {
		agreed = true
		s.updateOrCreate(id, startedRow(started), func(v *sessionState) bool {
			if creation != "" {
				if agreed = v.CreationID == "" || v.CreationID == creation && v.Incarnation == incarnation; !agreed {
					return false
				}
				v.CreationID, v.Incarnation = creation, incarnation
			}
			v.TodoCreationID = cmp.Or(v.TodoCreationID, todo)
			shown, sent = cmp.Or(v.TodoCreationID, legacyTodoCreationID(v.CreationID)), s.persist != nil
			return true
		})
	})
	return shown, sent, agreed
}

// attachParent records the Agent a session was started for.
func (s *stateFile) attachParent(started *proto.Session, current func(string) string, parent, machine, origin string) {
	panes.WriteCurrent(started.SessionID, current, func(id string) {
		s.updateOrCreate(id, startedRow(started), func(v *sessionState) bool {
			return cmp.Or(record.SetIf(&v.IsSubagent, true, true), record.SetIf(&v.ParentSessionID, parent, true), record.SetIf(&v.ParentMachineID, machine, true), record.SetIf(&v.SubagentOrigin, origin, true))
		})
	})
}

// observationOnly: a record holding nothing but an ultracode observation, as a node of #3782 wrote for a session the
// user started. Persona's own records always have a directory and a launcher (checkStart fills both in), and the hub
// gives back a zero start time only for a record stored without one next to an ultracode observation
// (db.PutNodeSession's started_at_unknown). Such a record is dropped when loaded, observation and all: nothing would
// ever write it again (the user's sessions get no record), so a resume notice dismissed now, or a value of a process
// long gone, would come back from it with every node restart. What the node sees of the session from then on stays in
// memory, as for any session the user started.
func observationOnly(v sessionState) bool {
	return v.Ultracode != nil && v.StartedAt.IsZero() && v.Launcher == "" && v.Cwd == ""
}

// beginLoad and endLoad bracket loading the hub's copy (loading).
func (s *stateFile) beginLoad() {
	s.mu.Lock()
	if s.loading == nil {
		s.loading = make(chan struct{})
	}
	s.mu.Unlock()
}

func (s *stateFile) endLoad() {
	s.mu.Lock()
	if s.loading != nil {
		close(s.loading)
		s.loading = nil
	}
	s.mu.Unlock()
}

// connect installs the callbacks that persist or delete a row for one hub connection.
func (s *stateFile) connect(persist func(id string, v sessionState), onDelete func(id string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.persist = persist
	s.onDelete = onDelete
}

func (s *stateFile) isLoading() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loading != nil
}

// loaded waits until the hub's copy is loaded (or failed to load: loadState gives up after 20 seconds).
func (s *stateFile) loaded(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	ch := s.loading
	s.mu.Unlock()
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ultracode is the stored ultracode observation of a session Persona started.
func (s *stateFile) ultracode(id string) (ultracodeRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	if !ok || v.Ultracode == nil {
		return ultracodeRecord{}, false
	}
	return *record.CloneDeep(v.Ultracode), true
}

// setUltracode changes the ultracode observation of a session Persona started and nothing else of its record, under
// the lock, so a copy read before another writer's change is never written back over it. A session without a record
// is not Persona's, or not loaded yet: nothing is written for it (false).
func (s *stateFile) setUltracode(id string, rec ultracodeRecord) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.Sessions[id]
	if !ok {
		s.mu.Unlock()
		return false
	}
	v.Ultracode = &rec
	s.storeAndUnlock(id, v)
	return true
}

// queueSwitch records a launcher switch pick (nil cancels it) in the same write; the mutex rule is record.QueueLauncherSwitch.
func (s *stateFile) queueSwitch(id string, ps *proto.PendingSwitch) bool {
	return s.update(id, func(v *sessionState) bool {
		sw, model, changed := record.QueueLauncherSwitch(v.PendingSwitch, v.PendingModel, ps)
		v.PendingSwitch, v.PendingModel = sw, model
		return changed
	})
}

// queueModel records a model queue pick (nil cancels it) in the same write; the mutex rule is record.QueueModel.
func (s *stateFile) queueModel(id string, model *recordwire.QueuedModel) bool {
	return s.update(id, func(v *sessionState) bool {
		sw, queued, changed := record.QueueModel(v.PendingSwitch, v.PendingModel, model)
		v.PendingSwitch, v.PendingModel = sw, queued
		return changed
	})
}

// confirmModelEffort writes a terminal-confirmed effort, syncing AppEffort only when it was set.
func (s *stateFile) confirmModelEffort(id, effort string) {
	s.update(id, func(st *sessionState) bool {
		modelEffort, appEffort, changed := record.ConfirmModelEffort(st.ModelEffort, st.AppEffort, effort)
		st.ModelEffort, st.AppEffort = modelEffort, appEffort
		return changed
	})
}

// retargetStoppedLauncher always persists the stopped-session launcher/model retarget, clearing its fingerprint and pending switch.
func (s *stateFile) retargetStoppedLauncher(id, launcher, model string) {
	s.update(id, func(v *sessionState) bool {
		v.Launcher, v.Model, v.ModelFingerprint, v.PendingSwitch = launcher, model, "", nil
		return true
	})
}

// claimTerminalModel stores the running terminal's confirmed model and clears its fingerprint.
func (s *stateFile) claimTerminalModel(id, model string) bool {
	return s.update(id, func(v *sessionState) bool {
		nextModel, fingerprint, changed := record.ClaimTerminalModel(v.Model, v.ModelFingerprint, model)
		v.Model, v.ModelFingerprint = nextModel, fingerprint
		return changed
	})
}

// recordRuntimeModelEffort records a confirmed runtime session.modes model/effort change on the session record.
func (s *stateFile) recordRuntimeModelEffort(id, agent, reqModel, reqEffort, resModel, resEffort string) bool {
	return s.update(id, func(st *sessionState) bool {
		nextModel, nextEffort, nextFP, changed := modelswitch.RuntimeModeSwitchPatch(agent, st.Model, st.ModelEffort, st.ModelFingerprint, reqModel, reqEffort, resModel, resEffort)
		st.Model, st.ModelEffort, st.ModelFingerprint = nextModel, nextEffort, nextFP
		return changed
	})
}

// recordDesktopStart records a new Claude Desktop chat's startup facts.
func (s *stateFile) recordDesktopStart(id, cwd string, at time.Time, importPlan bool, planThen string) {
	s.put(id, sessionState{Launcher: claudeDesktopLauncher, Cwd: cwd, StartedAt: at, DesktopImportPlan: importPlan, PlanThen: planThen})
}

// confirmDesktopPlan applies a resume import-plan confirmation under the lock.
func (s *stateFile) confirmDesktopPlan(id, askedThen string) {
	s.update(id, func(st *sessionState) bool {
		plan, then, changed := desktop.DesktopNewPlanTransition(st.DesktopImportPlan, st.PlanThen, askedThen)
		st.DesktopImportPlan, st.PlanThen = plan, then
		return changed
	})
}

// confirmDesktopPending clears the Codex App pending pair only while it matches the pair read before settings applied.
func (s *stateFile) confirmDesktopPending(id, model, effort string) {
	s.update(id, func(st *sessionState) bool {
		if st.DesktopPendingModel != model || st.DesktopPendingEffort != effort {
			return false
		}
		st.DesktopPendingModel, st.DesktopPendingEffort = "", ""
		return true
	})
}

// noteDesktopSeed records a seed acknowledgement (false retry flag) or verified readback (clear flag and pair).
func (s *stateFile) noteDesktopSeed(id, model, effort string, confirmed bool) {
	s.update(id, func(st *sessionState) bool {
		if st.DesktopPendingModel != model || st.DesktopPendingEffort != effort {
			return false
		}
		retry := false
		st.DesktopSeedRetry = &retry
		if confirmed {
			st.DesktopSeedRetry = nil
			st.DesktopPendingModel, st.DesktopPendingEffort = "", ""
		}
		return true
	})
}

// recordCodexAppStart records a new Codex App chat's startup facts; seedRetry keeps nil/false/true as three states.
func (s *stateFile) recordCodexAppStart(id, cwd string, startedAt time.Time, model, effort string, seedRetry *bool) {
	s.put(id, sessionState{Launcher: codexAppLauncher, Cwd: cwd, StartedAt: startedAt, DesktopPendingModel: model, DesktopPendingEffort: effort, DesktopSeedRetry: seedRetry})
}

// noteCodexGoalPause stores the goal sync book's ownership proof; a release stays a non-nil record.
func (s *stateFile) noteCodexGoalPause(id string, released bool, generation, digest string) {
	s.updateOrCreate(id, sessionState{Launcher: "codex"}, func(st *sessionState) bool {
		st.CodexGoalPause = &codexGoalPauseOwnership{Released: released, Generation: generation, Digest: digest}
		return true
	})
}

// launchRestoreOf captures the launch fields restored after a failed launcher or mode-restart switch. The MCP policy
// and boundary constraints are copied here so later writes to the row's pointers cannot reach the captured credential.
func launchRestoreOf(v sessionState) *record.LaunchRestore {
	var policy *recordwire.MCPPolicy
	if v.MCPPolicy != nil {
		policy = recordwire.CloneMCPPolicy(v.MCPPolicy)
	}
	var boundaries *proto.BoundaryConstraints
	if v.BoundaryConstraints != nil {
		boundaries = v.BoundaryConstraints.Clone()
	}
	return record.NewLaunchRestore(v.Launcher, v.Cwd, v.StartedAt, v.Model, v.ModelFingerprint, v.ModelEffort, v.ModelSource,
		v.PlanThen, v.EngineRuntime, policy, v.DispatchReadonly, boundaries, v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox)
}

// undoLaunchSwitch rolls back a failed launcher/mode-restart switch: the start overwrote the record and did not come up
// on the requested launcher, so the listed launch fields of restore (the credential captured for this same id) are put
// back onto the row as it is now, restrictions merge, and a failed switch is dropped (PendingSwitch nil). With no record
// before the start, only the original launcher and cleared model/fingerprint are restored.
func (s *stateFile) undoLaunchSwitch(id string, restore *record.LaunchRestore, had bool, launcher string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.Sessions[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	record.RestoreLaunchFields(restore, had, launcher,
		&v.Launcher, &v.Cwd, &v.StartedAt, &v.Model, &v.ModelFingerprint, &v.ModelEffort,
		&v.PlanThen, &v.EngineRuntime, &v.MCPPolicy, &v.DispatchReadonly, &v.BoundaryConstraints,
		&v.EnforceReadonlyRuntime, &v.EnforceReadonlyOSSandbox, &v.PendingSwitch)
	s.storeAndUnlock(id, v)
}

// adoptSwitch takes the immutable handoff of what a launcher switch carried out on another connection wrote of session
// id (switch_share.go), and writes it through this connection's hub: the fields the switch owns (launcher, model,
// directory and the engine runtime whose start it is, start time, plan mode, pane, pending switch, the conversation's
// earlier stretches and a handoff waiting for the next message) over this connection's record, the rest of it as this
// connection has it (an ultracode observation the new claude's hooks made on this connection); the whole copy when there
// is no record.
func (s *stateFile) adoptSwitch(id string, handoff switchHandoff) {
	v := handoff.record
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	if _, revoked := s.revokedGuests[id]; revoked {
		s.mu.Unlock()
		return
	}
	if cur, ok := s.Sessions[id]; ok {
		v.keepLaunchMetadata(cur)
		curFields := record.NewSwitchFieldSet(
			&cur.ModelSource, &cur.Launcher, &cur.Model, &cur.ModelFingerprint, &cur.ModelEffort,
			&cur.Cwd, &cur.PlanThen, &cur.Pane, &cur.EngineRuntime, &cur.StartedAt, &cur.PendingSwitch,
			&cur.DispatchReadonly, &cur.BoundaryConstraints, &cur.EnforceReadonlyRuntime,
			&cur.EnforceReadonlyOSSandbox, &cur.PendingModel, &cur.EngineHistory, &cur.PendingHandoff,
			&cur.MCPPolicy, &cur.RemoteAgent, &cur.Visitor, &cur.ContentTaint, &cur.contentTaintCleared)
		inFields := record.NewSwitchFieldSet(
			&v.ModelSource, &v.Launcher, &v.Model, &v.ModelFingerprint, &v.ModelEffort,
			&v.Cwd, &v.PlanThen, &v.Pane, &v.EngineRuntime, &v.StartedAt, &v.PendingSwitch,
			&v.DispatchReadonly, &v.BoundaryConstraints, &v.EnforceReadonlyRuntime,
			&v.EnforceReadonlyOSSandbox, &v.PendingModel, &v.EngineHistory, &v.PendingHandoff,
			&v.MCPPolicy, &v.RemoteAgent, &v.Visitor, &v.ContentTaint, &v.contentTaintCleared)
		record.MergeSwitchFields(curFields, inFields)
		if len(v.SegmentInputs) > 0 {
			cur.SegmentInputs = record.MergeSegmentInputs(cur.SegmentInputs, v.SegmentInputs)
		}
		v = cur
	}
	s.storeAndUnlock(id, v)
}

// update changes session id's record with change under the lock and writes it through when change says it changed;
// false when the session has no record: nothing is written for it.
func (s *stateFile) update(id string, change func(v *sessionState) bool) bool {
	return s.change(id, nil, change)
}

// assistantLaunch is a conversation and what its process was started with, for a record that names no launch.
type assistantLaunch struct{ id, cwd, launcher string }

// setAssistantTasks puts the background tasks of l's conversation on its record.
func (s *stateFile) setAssistantTasks(l assistantLaunch, tasks []string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.setAssistantTasksPersistLocked(l, tasks)
}

func (s *stateFile) setAssistantTasksPersistLocked(l assistantLaunch, tasks []string) {
	s.updatePersistLocked(l.id, func(st *sessionState) bool {
		cwd, launcher := st.Cwd, st.Launcher
		st.Cwd, st.Launcher = cmp.Or(st.Cwd, l.cwd), cmp.Or(st.Launcher, l.launcher)
		if slices.Equal(st.Tasks, tasks) && st.Cwd == cwd && st.Launcher == launcher {
			return false
		}
		st.Tasks = tasks
		return true
	})
}

// forgetToldTasks clears the lost tasks the conversation was just told about (recoverAssistantTasks), only while the
// record still holds them: what the woken conversation re-armed in the meantime is its new list and stays.
func (s *stateFile) forgetToldTasks(id string, told []string) {
	s.update(id, func(v *sessionState) bool {
		if !slices.Equal(v.Tasks, told) {
			return false
		}
		v.Tasks = nil
		return true
	})
}

// commitAssistantTasks is the only way a process's list reaches its record: commit applies once, on the connection p is on
// (n while none is bound). persistMu comes before every lock the commit takes and is the only one held as the record is
// written, so lists reach the hub in the order they were committed.
func (n *Node) commitAssistantTasks(p *nodeassistant.Process, change nodeassistant.TaskChange) {
	for here := false; !here; {
		o := ownerOf(p, n)
		o.state.persistMu.Lock()
		_, recorded := o.state.get(p.ID())
		o.mu.Lock()
		tasks, save, applied := o.seat().ChangeTasks(p, change, recorded, o.assistantState.recoveryClosed)
		o.mu.Unlock()
		if here = applied; save {
			o.state.setAssistantTasksPersistLocked(launchOf(p, p.ID()), tasks)
		}
		o.state.persistMu.Unlock()
	}
}

// clearStoppedTasks clears the tasks of the conversations stopped before n had their records.
func (n *Node) clearStoppedTasks() {
	n.state.persistMu.Lock()
	defer n.state.persistMu.Unlock()
	for _, stopped := range n.takeStoppedTasks() {
		n.state.setAssistantTasksPersistLocked(stopped, nil)
	}
}

// claimVisitorThread installs the sticky mark before publishing a fresh
// Codex thread. Never rewrite a record that appeared during startup. It keeps
// the Codex-specific empty-id rejection and records only cwd and launcher.
func (s *stateFile) claimVisitorThread(id, cwd, launcher string) bool {
	if s == nil || id == "" {
		return false
	}
	return s.reserveVisitor(id, launcher, cwd, "", "", time.Time{})
}

func (s *stateFile) updateOrCreate(id string, initial sessionState, change func(v *sessionState) bool) {
	s.change(id, &initial, change)
}

func (s *stateFile) change(id string, initial *sessionState, change func(v *sessionState) bool) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.updateRecordPersistLocked(id, initial, change)
}

func (s *stateFile) updatePersistLocked(id string, change func(v *sessionState) bool) bool {
	return s.updateRecordPersistLocked(id, nil, change)
}

func (s *stateFile) updateRecordPersistLocked(id string, initial *sessionState, change func(v *sessionState) bool) bool {
	v, persist, exists := s.updateRecordLocked(id, initial, change)
	if persist != nil {
		persist(id, v)
	}
	return exists
}

// updateRecordLocked changes the local record under persistMu and returns its pending write.
func (s *stateFile) updateRecordLocked(id string, initial *sessionState, change func(v *sessionState) bool) (sessionState, func(string, sessionState), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, revoked := s.revokedGuests[id]; revoked {
		return sessionState{}, nil, false
	}
	v, ok := s.Sessions[id]
	if !ok {
		if initial == nil {
			return sessionState{}, nil, false
		}
		v = *initial
	}
	if !change(&v) {
		return sessionState{}, nil, true
	}
	return s.storeLocked(id, v), s.persist, true
}

// undoEngineSwitch rolls back an engine-switch or Clear Context failure. With a record before the start (had), the
// original row copy is put back through the startup-replacement path, keeping tasks, placement, model pick and
// ultracode edits written meanwhile; without one, history and pending switch are cleared. The retry credential names
// the same-id Clear Context attempt whose own failed model marker is undone with the launch.
func (s *stateFile) undoEngineSwitch(id string, restore switchHandoff, had bool, retry *retryStart) {
	if !had {
		s.update(id, func(v *sessionState) bool {
			return record.ClearEngineSwitchHistory(&v.EngineHistory, &v.PendingSwitch)
		})
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	_, exists := s.Sessions[id]
	merged := restore.record
	merged, ok := s.preserveLocked(id, merged)
	if !ok {
		s.mu.Unlock()
		return
	}
	if exists && retry != nil && retry.id == id {
		cur := s.Sessions[id]
		beforeSwitch, beforeModel := retry.previous.PendingSwitch, retry.previous.PendingModel
		if retry.identity != nil {
			beforeSwitch = retry.identity.pendingSwitch
			beforeModel = retry.identity.pendingModel
		}
		// The failed marker this same start wrote is part of the launch rollback; a newer pick is a later edit and
		// stays. Normalize the current row only for that exact marker so keepDuringRetry sees the snapshot pair.
		if retry.failed != nil && cur.PendingModel == retry.failed && cur.PendingSwitch == beforeSwitch {
			cur.PendingModel = beforeModel
		}
		merged.keepDuringRetry(cur, retry.previous, retry.identity)
	}
	s.indexStartAlias(id, merged.LaunchTranscript)
	s.storeAndUnlock(id, merged)
}

// transferEngineHistory records the stretches a switch hands to a session starting under it (nil withdraws them
// after a certainly failed start); unchanged stretches are skipped.
func (s *stateFile) transferEngineHistory(id string, legs []proto.EngineLeg) {
	s.update(id, func(v *sessionState) bool {
		return record.SetEngineHistory(&v.EngineHistory, legs)
	})
}

// settleEngineSwitchTarget writes the switch outcome onto an existing target row and reports whether it existed.
func (s *stateFile) settleEngineSwitchTarget(c *engineCarry, id string) bool {
	p := c.plan
	return s.update(id, func(v *sessionState) bool {
		record.SettleEngineSwitchTarget(&v.EngineHistory, &v.PendingSwitch, &v.DispatchReadonly,
			&v.BoundaryConstraints, c.legs, c.prev.DispatchReadonly, c.prev.BoundaryConstraints)
		v.Model, v.ModelEffort = modelswitch.CodexStartResumeModel(p.to, c.ps.Model, v.Model, v.ModelEffort, p.fresh.Effort)
		return true
	})
}

// recordSwitchStart stores the switch-start row: directory/time, observed model pair/mode, and a parked resume's instructions/start time.
func (s *stateFile) recordSwitchStart(c *engineCarry, id, cwd, model, effort, mode string, boundaries *proto.BoundaryConstraints, prev sessionState, hadPrev bool) {
	p := c.plan
	startedAt := record.SwitchStartStartedAt(prev.StartedAt, hadPrev, time.Now().UTC())
	appMode, explicit := record.SwitchStartAppMode(mode)
	st := sessionState{Pane: p.a.PaneID, Launcher: c.ps.Launcher, Cwd: cwd, StartedAt: startedAt, Model: model, ModelEffort: effort, EngineHistory: slices.Clone(c.legs), DispatchReadonly: c.prev.DispatchReadonly || prev.DispatchReadonly, BoundaryConstraints: boundaries, TaskInstructions: prev.TaskInstructions, TaskInstructionChannel: prev.TaskInstructionChannel}
	if explicit {
		st.AppMode = appMode
	}
	s.put(id, st)
}

// releaseEngineSession clears the history, switch and handoff of the session switched away from, and its pane only
// while it still names the switch pane; the caller decides the session is still being yielded.
func (s *stateFile) releaseEngineSession(id, pane string) {
	s.update(id, func(v *sessionState) bool {
		record.ReleaseEngineSession(&v.EngineHistory, &v.PendingSwitch, &v.PendingHandoff, &v.Pane, pane)
		return true
	})
}

// rememberAgySwitchLeg stores the start facts of the durable agy conversation leg a switch came from.
func (s *stateFile) rememberAgySwitchLeg(c *engineCarry, id string) {
	s.put(id, sessionState{Launcher: c.plan.own, Cwd: c.plan.cwd, Model: c.prev.Model, ModelEffort: c.prev.ModelEffort, AppMode: c.prev.AppMode, DispatchReadonly: c.prev.DispatchReadonly, BoundaryConstraints: c.prev.BoundaryConstraints.Clone(), StartedAt: c.prev.StartedAt})
}

// handoffClaim is the private stored-instance identity only pendingHandoff issues.
type handoffClaim struct{ h *recordwire.Handoff }

// pendingHandoff returns a content copy of id's held handoff with a claim on the stored instance.
func (s *stateFile) pendingHandoff(id string) (recordwire.Handoff, handoffClaim, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	if !ok || v.PendingHandoff == nil {
		return recordwire.Handoff{}, handoffClaim{}, false
	}
	h := v.PendingHandoff
	return *h, handoffClaim{h: h}, true
}

// holdHandoff stores the content as a new instance; a missing record is left unchanged.
func (s *stateFile) holdHandoff(id string, h recordwire.Handoff) {
	s.update(id, func(v *sessionState) bool {
		v.PendingHandoff = &h
		return true
	})
}

// consumeHandoff clears the exact instance the claim names (a late receipt cannot clear a newer same-text handoff);
// a nil claim clears whichever handoff is current. The pointer is the one stored at read time, so a record restored
// from storage keeps the same identity within the loaded state.
func (s *stateFile) consumeHandoff(id string, claim *handoffClaim) bool {
	var claimed *recordwire.Handoff
	if claim != nil {
		claimed = claim.h
	}
	return s.update(id, func(v *sessionState) bool {
		return record.ConsumeHandoff(&v.PendingHandoff, claimed)
	})
}

// engineHistories are the records that carry earlier stretches, by session id (nil when none does): one look for a
// whole session list (sessions.go).
func (s *stateFile) engineHistories() map[string][]proto.EngineLeg {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out map[string][]proto.EngineLeg
	for id, v := range s.Sessions {
		if len(v.EngineHistory) == 0 {
			continue
		}
		if out == nil {
			out = map[string][]proto.EngineLeg{}
		}
		out[id] = record.CloneSlice(v.EngineHistory)
	}
	return out
}

// The queries down to retained are what code outside this file reads of the records: copies, made under mu and used
// without it. A new reader adds one here (archguard's TestSessionRecordAccess). n.mu may be held.

func (s *stateFile) sessionIDs() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(s.Sessions))
}

func (s *stateFile) queuedModelIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.PendingModel != nil })))
}

func (s *stateFile) compactingIDs() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.Compaction.Running() })))
}

// ownsTaskSpace: a session of task was started in workspace id of this computer's own herdr.
func (s *stateFile) ownsTaskSpace(task, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(nodekit.Select(s.Sessions, func(v sessionState) bool {
		return v.WorkspaceHost == "" && v.TaskID == task && v.WorkspaceID == id
	})) > 0
}

// orcaTaskSpace is the panes of task's sessions in an Orca workspace, and what closing the terminals it opened reads.
func (s *stateFile) orcaTaskSpace(task, workspace string) (members map[string]bool, targets map[string]sessionState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	members, targets = map[string]bool{}, map[string]sessionState{}
	for id, v := range s.Sessions {
		if v.WorkspaceHost != host.Orca || v.TaskID != task || v.WorkspaceID != workspace {
			continue
		}
		members[v.Pane] = true
		if o := v.OrcaTerminal; o != nil && o.TaskID == task && o.Workspace == workspace && o.Pane == v.Pane {
			targets[id] = sessionState{Pane: v.Pane, Cwd: v.Cwd, TaskID: task, WorkspaceID: workspace, OrcaTerminal: record.CloneDeep(o)}
		}
	}
	return members, targets
}

// configDirs are the Claude config directories named by the records, one for each that names one.
func (s *stateFile) configDirs() (dirs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.Sessions {
		if dir := s.Sessions[id].ConfigDir; dir != "" && dir != "default" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// mainRuntimeCwds are the directories of the main conversations a runtime runs.
func (s *stateFile) mainRuntimeCwds() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cwds := map[string]string{}
	for id, v := range s.Sessions {
		if v.IsMain && v.RuntimeAssistant && v.Origin != originInbox && v.Guest == nil && !v.SegmentRetired {
			cwds[id] = v.Cwd
		}
	}
	return cwds
}

// codexAssistantCwds are the directories ("" for one still to be found) of what may be the assistant's Codex sessions.
func (s *stateFile) codexAssistantCwds() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cwds := map[string]string{}
	for id, v := range s.Sessions {
		if validID(id) && (v.Cwd != "" || v.canRestoreCodexAssistant()) {
			cwds[id] = v.Cwd
		}
	}
	return cwds
}

// interruptedWork is the directory and tasks of the sessions with background tasks, and who has messages a rewind took back.
func (s *stateFile) interruptedWork() (lost map[string]sessionState, held []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lost = map[string]sessionState{}
	for id, v := range s.Sessions {
		if len(v.Tasks) > 0 {
			lost[id] = sessionState{Cwd: v.Cwd, Tasks: slices.Clone(v.Tasks)}
		}
		if len(v.RewindHeld) > 0 {
			held = append(held, id)
		}
	}
	return lost, held
}

func (s *stateFile) modelSessions() map[string]nodeassistant.W122ModelSession {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]nodeassistant.W122ModelSession, len(s.Sessions))
	for id, v := range s.Sessions {
		recovery := record.CloneDeep(v.ModelRecovery)
		out[id] = nodeassistant.W122NewModelSession(true, v.IsMain, v.FollowsSetting, v.Launcher, v.ModelFromRecovery, recovery)
	}
	return out
}

// retained returns each record's frozen JSON encoding for update-inventory digesting, and whether the hub's copy is
// loading. The bytes are an independent copy and cannot alias stored reference members.
func (s *stateFile) retained() (map[string]json.RawMessage, bool, error) {
	rows, loading := func() (map[string]sessionState, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		rows := make(map[string]sessionState, len(s.Sessions))
		for id, v := range s.Sessions {
			rows[id] = cloneState(v)
		}
		return rows, s.loading != nil
	}()
	records := make(map[string]json.RawMessage, len(rows))
	for id, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			return nil, loading, err
		}
		records[id] = raw
	}
	return records, loading, nil
}

func (s *stateFile) get(id string) (sessionState, bool) {
	if s == nil {
		return sessionState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	return cloneState(v), ok
}

// readRow returns the stored value without copying reference members. It is only for store-internal identity checks.
func (s *stateFile) readRow(id string) (sessionState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	return v, ok
}

// modelPickCredential names the stored pick instance a resume snapshot observed. It is consumed only by the
// resume/start path and never written back as a general query result.
type modelPickCredential struct {
	pick *recordwire.QueuedModel
}

// resumeRead returns the query copy of a row together with the stored pick identity used by resume settlement.
func (s *stateFile) resumeRead(id string) (sessionState, modelPickCredential, bool) {
	if s == nil {
		return sessionState{}, modelPickCredential{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	return cloneState(v), modelPickCredential{pick: v.PendingModel}, ok
}

func (s *stateFile) personaStart(id string) (sessionState, bool) {
	row, ok := s.get(id)
	if ok && row.Launcher == "" && (isCodexWaitID(id) || cursor.EIsCursorSessionID(id) || row.ExternalResume) {
		return sessionState{}, false // a manually discovered waiting/Cursor pane row or external stopped mode pick
	}
	return row, ok
}

func (s *stateFile) launchOrigin(id string) (owned, known bool) {
	if s == nil {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.olderStarts[id] {
		return true, true
	}
	if row, ok := s.Sessions[id]; ok && (!(isCodexWaitID(id) || cursor.EIsCursorSessionID(id)) || row.Launcher != "") {
		return !row.ExternalResume, true
	}
	if alias := s.startAliases[id]; alias != "" {
		if row, ok := s.Sessions[alias]; ok {
			return !row.ExternalResume, true
		}
	}
	return false, false
}

// indexStartAlias is called with mu held.
func (s *stateFile) indexStartAlias(id, transcript string) {
	if transcript == "" || transcript == id {
		return
	}
	if s.startAliases == nil {
		s.startAliases = make(map[string]string)
	}
	s.startAliases[transcript] = id
}

func (s *stateFile) rememberOlderStarts(ids []string) {
	if len(ids) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A state load that began before a live enable can arrive after its compact provenance.
	if s.olderStarts == nil {
		s.olderStarts = make(map[string]bool, len(ids))
	}
	for _, id := range ids {
		if !isCodexWaitID(id) {
			s.olderStarts[id] = true
		}
	}
}

func (s *stateFile) ownsLaunch(id string) bool {
	owned, _ := s.launchOrigin(id)
	return owned
}

// byStartOp finds the session started with opID, if any (#10674).
func (s *stateFile) byStartOp(opID string) (string, sessionState, bool) {
	if s == nil || opID == "" {
		return "", sessionState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return lowestRecord(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.StartOpID == opID }))
}

// bySegmentOperation finds the session prepared by operation, if any.
func (s *stateFile) bySegmentOperation(operation string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, _, ok := lowestRecord(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.SegmentOperation == operation }))
	return id, ok
}

func lowestRecord(records map[string]sessionState) (string, sessionState, bool) {
	if len(records) == 0 {
		return "", sessionState{}, false
	}
	id := slices.Min(slices.Collect(maps.Keys(records)))
	return id, cloneState(records[id]), true
}

// saveOpeningTools records the first tool list offered against the opening revision the process read. The revision is
// checked against the row current under the store lock: an offer sampled before a compaction refresh cannot replace the
// new record's list.
func (s *stateFile) saveOpeningTools(id string, revision int64, list, digest string) {
	s.update(id, func(v *sessionState) (changed bool) {
		v.Opening, changed = v.Opening.RecordTools(revision, list, digest)
		return changed
	})
}

// prepareSegment records operation as the generation that prepared id's segment. It writes even when the same
// operation is already stored, and reports whether the row exists: a missing or revoked row writes nothing and the
// caller reports a missing generation instead of creating a row.
func (s *stateFile) prepareSegment(id, operation string) bool {
	return s.update(id, func(v *sessionState) bool {
		v.SegmentOperation = operation
		return true
	})
}

// rememberSegmentInput appends one accepted client message id to the segment's input list. An empty or duplicate id
// writes nothing; a new id writes once and the list keeps its newest capped entries.
func (s *stateFile) rememberSegmentInput(id, client string) {
	s.update(id, func(v *sessionState) bool {
		next, changed := record.AppendSegmentInput(v.SegmentInputs, client)
		if !changed {
			return false
		}
		v.SegmentInputs = next
		return true
	})
}

// mergeSegmentInputs unions receipts snapshotted outside the write lock with the list current under it. Merging the
// snapshot into the current value keeps receipts accepted meanwhile instead of overwriting them with a stale snapshot.
func (s *stateFile) mergeSegmentInputs(id string, accepted []string) {
	s.update(id, func(v *sessionState) bool {
		merged := record.MergeSegmentInputs(v.SegmentInputs, accepted)
		if slices.Equal(v.SegmentInputs, merged) {
			return false
		}
		v.SegmentInputs = merged
		return true
	})
}

// SegmentState reads the segment retired flag and epoch fence in one record lock. A missing row returns the zero
// value, whose Found is false.
func (s *stateFile) SegmentState(id string) record.SegmentState {
	if s == nil || id == "" {
		return record.SegmentState{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	if !ok {
		return record.SegmentState{}
	}
	return record.NewSegmentState(true, v.SegmentRetired, v.MinSegmentEpoch, v.RetiredAtEpoch)
}

// SealSegment retires a segment after an activation and raises its minimum epoch. The high-water mark only rises and
// RetiredAtEpoch is untouched; writing the same values still persists once. A missing row is a no-op.
func (s *stateFile) SealSegment(id string, superseded int64) {
	s.update(id, func(v *sessionState) bool {
		v.SegmentRetired = true
		v.MinSegmentEpoch = max(v.MinSegmentEpoch, superseded)
		return true
	})
}

// RetireSegment performs the retirement commit once the caller has verified the idle process under the process
// owner's locks and holds P. whileIdle runs synchronously and calls commit only after that verification; a false
// result means the process was busy or replaced and nothing is written. The fence is rechecked against the row current
// under R inside commit, so a seal that landed first makes it stale. The returned persist callback runs after the
// process and N locks are released but still under P, and the real stored row is notified once.
func (s *stateFile) RetireSegment(id string, epoch int64, whileIdle func(commit func()) bool) (busy, stale bool) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	var (
		v       sessionState
		persist func(string, sessionState)
	)
	commit := func() {
		v, persist, _ = s.updateRecordLocked(id, nil, func(st *sessionState) bool {
			retiredAt, isStale := record.RetireEpoch(epoch, st.MinSegmentEpoch, st.RetiredAtEpoch)
			if isStale {
				stale = true
				return false
			}
			st.SegmentRetired = true
			st.RetiredAtEpoch = retiredAt
			return true
		})
	}
	if !whileIdle(commit) {
		return true, false
	}
	if persist != nil {
		persist(id, v)
	}
	return false, stale
}

// RestoreSegment clears the retired flag when epoch passes the fence current under the write lock. It returns stale
// when the epoch is below the fence and writes nothing then; a missing row or one that is not retired is success with
// no write. Neither epoch mark falls and no notification is emitted.
func (s *stateFile) RestoreSegment(id string, epoch int64) (stale bool) {
	s.update(id, func(v *sessionState) bool {
		state := record.NewSegmentState(true, v.SegmentRetired, v.MinSegmentEpoch, v.RetiredAtEpoch)
		if state.Stale(epoch, true) {
			stale = true
			return false
		}
		if !v.SegmentRetired {
			return false
		}
		v.SegmentRetired = false
		return true
	})
	return stale
}

// saveModelRecovery stores the live recovery marker (nil included) on the record once per call, even when the pointer
// is unchanged. It changes only ModelRecovery; a missing row writes nothing.
func (s *stateFile) saveModelRecovery(id string, marker *proto.ModelRecovery) {
	s.update(id, func(v *sessionState) bool {
		v.ModelRecovery = marker
		return true
	})
}

// ClearStaleModel clears the persisted model only when the current row still names badModel on the same launcher
// (an empty launcher on either side matches). It returns the actual cleared bit, never the row-existence bit.
func (s *stateFile) ClearStaleModel(id, launcher, badModel string) bool {
	if s == nil || id == "" || badModel == "" {
		return false
	}
	cleared := false
	s.update(id, func(v *sessionState) bool {
		if !record.ClearStaleModel(v.Model, launcher, v.Launcher, badModel) {
			return false
		}
		v.Model = ""
		v.ModelEffort = ""
		v.ModelFingerprint = record.StaleModelFingerprint
		v.ModelFromRecovery = false
		cleared = true
		return true
	})
	return cleared
}

// hasGuestRoomID reports whether any session (including one with empty Guest tools or a provisional in-flight
// runtime room start) is bound to deterministic roomID.
func (s *stateFile) hasGuestRoomID(roomID string) (sessionState, bool) {
	if s == nil || roomID == "" {
		return sessionState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guestRooms == nil {
		rooms := map[string]string{}
		for id := range s.Sessions {
			rid := s.Sessions[id].GuestRoomID
			if cur, seen := rooms[rid]; rid != "" && (!seen || id < cur) {
				rooms[rid] = id
			}
		}
		s.guestRooms = rooms
	}
	if id, ok := s.guestRooms[roomID]; ok {
		return cloneState(s.Sessions[id]), true
	}
	if _, ok := s.provisionalGuestRooms.FindRoom(roomID); ok {
		return sessionState{GuestKind: guestMeeting, GuestRoomID: roomID}, true
	}
	if rev, ok := s.revokedGuestRooms[roomID]; ok {
		return sessionState{Guest: []string{}, GuestKind: cmp.Or(rev.kind, guestMeeting), Cwd: rev.cwd, GuestRoomID: roomID}, true
	}
	return sessionState{}, false
}

// keepRestrictions holds v to what old, the record it replaces, already restricts; only dropping the record ends that.
func (v *sessionState) keepRestrictions(old sessionState) {
	record.PreserveReadonlyBinding(&v.DispatchReadonly, &v.EnforceReadonlyRuntime, &v.EnforceReadonlyOSSandbox, old.DispatchReadonly, old.EnforceReadonlyRuntime, old.EnforceReadonlyOSSandbox)
	if !v.BoundaryConstraints.Equal(old.BoundaryConstraints) {
		v.BoundaryConstraints = proto.MergeBoundaryConstraints(v.BoundaryConstraints, old.BoundaryConstraints)
	}
	v.RemoteAgent, v.Visitor, v.GuestKind = v.RemoteAgent || old.RemoteAgent, v.Visitor || old.Visitor, cmp.Or(record.SpecificGuestKind(v.GuestKind, old.GuestKind), v.GuestKind, old.GuestKind)
	if old.Guest != nil && (v.Guest == nil || len(old.Guest) == 0) { // attestSessionGuest may give a live guest other tools
		v.Guest = slices.Clone(old.Guest)
	}
}

// storeLocked writes v, with what was pending for it and what the record already restricts, as session id's record (mu
// held), keeping guestRooms right. It returns the record it stored: persist that one, not v.
func (s *stateFile) storeLocked(id string, v sessionState) sessionState {
	old := s.Sessions[id]
	v.paneRun = nil
	if v.Pane != "" && old.Pane == v.Pane && old.StartedAt.Equal(v.StartedAt) && old.Incarnation == v.Incarnation {
		v.paneRun = old.paneRun
	}
	if old.GuestRoomID != v.GuestRoomID {
		s.guestRooms = nil
	}
	if !v.contentTaintCleared {
		s.pendingTaint.Reconcile(id, &v.ContentTaint, &v.contentTaintCleared)
	}
	s.pendingBoundary.Reconcile(id, &v.BoundaryConstraints)
	v.keepRestrictions(old)
	s.Sessions[id] = v
	return v
}

// storeAndUnlock ends an operation that holds persistMu and mu: it stores v, lets go of mu and sends the hub what it
// stored. It returns whether there was a way to send it.
func (s *stateFile) storeAndUnlock(id string, v sessionState) bool {
	v = s.storeLocked(id, v)
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		persist(id, v)
	}
	return persist != nil
}

// dropLocked removes session id's record (mu held), keeping guestRooms right. It returns the record with what was
// pending for it, to persist as a tombstone; the pending entry stays, for reads of the id now without a record.
func (s *stateFile) dropLocked(id string) sessionState {
	old := s.Sessions[id]
	if old.GuestRoomID != "" {
		s.guestRooms = nil
	}
	delete(s.Sessions, id)
	old.ContentTaint = proto.MergeContentTaint(old.ContentTaint, s.pendingTaint.Get(id))
	old.BoundaryConstraints = proto.MergeBoundaryConstraints(old.BoundaryConstraints, s.pendingBoundary.Get(id))
	return old
}

// revokedGuestKind reports whether id was revoked/aborted/deleted as a guest session in this node process.
func (s *stateFile) revokedGuestKind(id string) (string, bool) {
	kind, _, ok := s.revokedGuestInfo(id)
	return kind, ok
}

// revokedGuestInfo reports whether id was revoked/aborted/deleted as a guest session along with its kind and cwd.
func (s *stateFile) revokedGuestInfo(id string) (string, string, bool) {
	if s == nil || id == "" {
		return "", "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rev, ok := s.revokedGuests[id]
	return rev.kind, rev.cwd, ok
}

// byGuestRoom finds a runtime guest room session previously created for the deterministic manager roomID (#20011).
func (s *stateFile) byGuestRoom(roomID string) (string, sessionState, bool) {
	if s == nil || roomID == "" {
		return "", sessionState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return lowestRecord(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.GuestRoomID == roomID && len(v.Guest) > 0 }))
}

// panes is the session each remembered pane was given to last, to bind it to again after a restart (herdr pane ids are not
// reused while the server lives). A record keeps the pane its session left, so several can name one: the last to start or
// to be seen running there has it.
func (s *stateFile) panes() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for id, v := range s.Sessions {
		cur, had := out[v.Pane], s.Sessions[out[v.Pane]]
		later := nodekit.LastSeen(v.StartedAt, v.RanAt).Compare(nodekit.LastSeen(had.StartedAt, had.RanAt))
		if v.Pane != "" && (cur == "" || cmp.Or(later, v.StartedAt.Compare(had.StartedAt), cmp.Compare(cur, id)) > 0) {
			out[v.Pane] = id
		}
	}
	return out
}

// confirmPaneRun follows actual readiness. Neither a restored binding nor a
// provisional start proves that this node ran the session.
func (s *stateFile) confirmPaneRun(id, pane string, boot time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.Sessions[id]; ok && pane != "" && v.Pane == pane {
		v.paneRun = &boot
		s.Sessions[id] = v
	}
}

// paneReclaim is the identity of a finished run sampled before its pane closes; reclaimPane compares it against the
// row inside the record lock so a late close cannot reclaim a different run.
type paneReclaim struct {
	pane, incarnation, creation string
	started                     time.Time
	ran, stopAt                 int64
	cause                       proto.StopCause
	run                         *time.Time
}

// finishedRun samples the reclaimable run of id from its row: none for a missing row, an empty pane or an Orca receipt.
func (s *stateFile) finishedRun(id string) (paneReclaim, bool) {
	v, ok := s.readRow(id)
	if !ok || v.Pane == "" || v.OrcaTerminal != nil {
		return paneReclaim{}, false
	}
	return paneReclaim{
		pane: v.Pane, incarnation: v.Incarnation, creation: v.CreationID,
		started: v.StartedAt, ran: v.RanAt, stopAt: v.StopCauseAt, cause: v.StopCause, run: v.paneRun,
	}, true
}

// detachable reports whether this run may be reclaimed in pane at the host boot and restart boundary.
func (r paneReclaim) detachable(pane string, boot, boundary time.Time) bool {
	return r.pane == pane && nodekit.CanDetachReclaimedHerdrPane(r.started, r.ran, r.run, r.cause, r.stopAt, boot, boundary)
}

// reclaimPane performs the post-close record check and pane-book release in one record-lock section. finish runs with
// the node lock and calls commit with the host-current check, the pane book and grants; the record lock and book lock
// are taken inside commit. The changed row is sent once after the node lock is released but before the persist lock is.
func (s *stateFile) reclaimPane(ctx context.Context, id string, run paneReclaim,
	finish func(commit func(current func() bool, book *panes.PaneBook, grants panes.GrantStore)),
) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	var (
		saved   sessionState
		persist func(string, sessionState)
	)
	finish(func(current func() bool, book *panes.PaneBook, grants panes.GrantStore) {
		v, p, _ := s.updateRecordLocked(id, nil, func(v *sessionState) bool {
			if ctx.Err() != nil || !current() ||
				v.paneRun != run.run || v.Pane != run.pane || v.OrcaTerminal != nil ||
				v.Incarnation != run.incarnation || v.CreationID != run.creation ||
				!v.StartedAt.Equal(run.started) || v.RanAt != run.ran ||
				v.StopCause != run.cause || v.StopCauseAt != run.stopAt ||
				!book.ReleaseClosed(grants, run.pane, id) {
				return false
			}
			v.Pane, v.ReclaimedHerdr, v.PersonaTab = "", true, false
			return true
		})
		saved, persist = v, p
	})
	if persist != nil {
		persist(id, saved)
	}
}

// detachPane clears the pane binding of id through moveTo(""), which also drops the reclaimed and Orca receipt state;
// no row is created.
func (s *stateFile) detachPane(id string) {
	s.update(id, func(v *sessionState) bool { return v.moveTo("") })
}

// leaveSwitchPane clears only the Pane field of id while it still names the pane a switched-away session left; other
// pane-related state is kept. No row is created.
func (s *stateFile) leaveSwitchPane(id, pane string) {
	s.update(id, func(v *sessionState) bool {
		if v.Pane != pane {
			return false
		}
		v.Pane = ""
		return true
	})
}

// markHerdrTab records that the record at id is the Persona-owned Herdr tab currently bound to pane; no row is created.
func (s *stateFile) markHerdrTab(id, pane string) {
	s.update(id, func(v *sessionState) bool {
		if v.Pane != pane || v.PersonaTab {
			return false
		}
		v.PersonaTab = true
		return true
	})
}

// dropOrcaReceipt clears the Orca terminal receipt of a session that left pane while the record still names that pane;
// the pane itself is kept. No row is created.
func (s *stateFile) dropOrcaReceipt(id, pane string) {
	s.update(id, func(v *sessionState) bool {
		if v.Pane != pane || v.OrcaTerminal == nil {
			return false
		}
		v.OrcaTerminal = nil
		return true
	})
}

// markOrcaTab records the Orca terminal receipt owner for the record at id while it stays bound to pane; the receipt is
// only set once. No row is created.
func (s *stateFile) markOrcaTab(id, pane string, owner orcaTerminalOwner) {
	s.update(id, func(v *sessionState) bool {
		if v.Pane != pane || v.OrcaTerminal != nil {
			return false
		}
		receipt := owner
		v.OrcaTerminal = &receipt
		return true
	})
}

func (v *sessionState) moveTo(pane string) bool {
	if v.Pane == pane {
		return false
	}
	v.Pane, v.ReclaimedHerdr, v.OrcaTerminal = pane, false, nil
	return true
}

// runIn is moveTo for a session seen to run in pane at seen, zero when it was not.
func (v *sessionState) runIn(pane string, seen time.Time) bool {
	changed := v.moveTo(pane) || seen.Unix() > v.RanAt
	v.RanAt = max(v.RanAt, seen.Unix())
	return changed
}

// recordBinding lets the connection perform its pane-book bind under the node lock and record the same run on id's row
// while the persistence lock is held. The connection calls record once inside the node lock with the seen instant
// (zero when the session was not newly seen there); the returned previous binding drives the connection's follow-up.
func (s *stateFile) recordBinding(id, pane string, bind func(record func(time.Time)) string) string {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	var (
		v       sessionState
		persist func(string, sessionState)
	)
	record := func(seenAt time.Time) {
		v, persist, _ = s.updateRecordLocked(id, nil, func(st *sessionState) bool {
			return st.runIn(pane, seenAt)
		})
	}
	previous := bind(record)
	if persist != nil {
		persist(id, v)
	}
	return previous
}

// observePlacement reads the current pane book under the node lock and reports the pane's holder, the pane id's own
// placement and the seen instant to the storage callback, which writes the record while the persistence lock is held.
type observePlacement func(pane, id string, seen func() time.Time, found func(holder, at string, ran time.Time))

// stagePanePlacement writes the record move scan/handover observed: seed (nil for a plain move) is copied onto the
// target row, and each left id loses pane only while it still names it and is not the holder. The pane book is read
// through observe while the persistence lock is held; no node lock or write function escapes the store.
func (s *stateFile) stagePanePlacement(id, pane string, seed *sessionState, transfer bool, left []string,
	seen func() time.Time, observe observePlacement,
) {
	var writes []func()
	stage := func(id string, initial *sessionState, change func(v *sessionState) bool) {
		if v, persist, _ := s.updateRecordLocked(id, initial, change); persist != nil {
			writes = append(writes, func() { persist(id, v) })
		}
	}
	observe(pane, id, seen, func(holder, at string, ran time.Time) {
		if holder != id && !transfer {
			return
		}
		stage(id, &sessionState{}, func(v *sessionState) bool {
			if seed != nil {
				next := *seed
				next.moveTo(at)
				*v, _ = s.preserveLocked(id, next)
				s.indexStartAlias(id, v.LaunchTranscript)
			}
			return v.runIn(at, ran) || seed != nil
		})
		for _, old := range left {
			stage(old, nil, func(v *sessionState) bool {
				gone := old != id && old != holder && v.Pane == pane
				if gone {
					v.Pane = ""
				}
				return gone
			})
		}
	})
	for _, write := range writes {
		write()
	}
}

// recordManualWait persists a user/manual Codex wait row onto the pane it waits in; nothing is written when the pane's
// current holder is another session. No row is created beyond the wait seed.
func (s *stateFile) recordManualWait(w *panes.Wait, seen func() time.Time, observe observePlacement) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	seed := &sessionState{Cwd: w.Cwd(), StartedAt: w.Began()}
	s.stagePanePlacement(w.ID(), w.Pane(), seed, false, nil, seen, observe)
}

// recordPaneMove persists a scan-observed pane move for id; left lists previous ids whose pane clears while it still
// names pane. No row is created when the holder is another session.
func (s *stateFile) recordPaneMove(id, pane string, seen func() time.Time, observe observePlacement, left ...string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.stagePanePlacement(id, pane, nil, false, left, seen, observe)
}

// transferPaneStart hands the start record under from to id on pane when the scan matched at scan time or the source
// row still names pane. It reads the latest source row under the persistence lock, appends from to the left ids, and
// returns false without writing when there is no qualifying source.
func (s *stateFile) transferPaneStart(id, pane, from string, matchedAtScan bool, seen func() time.Time,
	observe observePlacement, left ...string,
) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	start, ok := s.get(from)
	if !ok || pane == "" || (!matchedAtScan && start.Pane != pane) {
		return false
	}
	left = append(left, from)
	s.stagePanePlacement(id, pane, &start, true, left, seen, observe)
	return true
}

// promoteWait turns a waiting row's pane over to thread in the pane book and moves the wait row's record onto the
// thread's id while the persistence lock is held. attach runs once with the node lock and calls promote synchronously;
// promote takes the record lock before the pane-book lock, so readers that see the new binding wait for the row update.
// The thread record is sent first, then the wait row's old pane is cleared, with no other write between them.
func (s *stateFile) promoteWait(w *panes.Wait, thread string,
	attach func(promote func(book *panes.PaneBook, grants panes.GrantStore, now time.Time)),
) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	var attached bool
	var writes []func()
	attach(func(book *panes.PaneBook, grants panes.GrantStore, now time.Time) {
		s.mu.Lock()
		defer s.mu.Unlock()
		persist := s.persist
		if !book.Promote(grants, w, thread, now) {
			return
		}
		attached = true
		waitID, pane, manual := w.ID(), w.Pane(), w.Manual()
		old, had := s.Sessions[waitID]
		if !manual {
			next := old
			next.Pane, next.OrcaTerminal = pane, nil
			if next, ok := s.preserveLocked(thread, next); ok {
				s.indexStartAlias(thread, next.LaunchTranscript)
				next = s.storeLocked(thread, next)
				if persist != nil {
					writes = append(writes, func() { persist(thread, next) })
				}
			}
		}
		if had && old.Pane != "" {
			old.Pane, old.OrcaTerminal = "", nil
			old = s.storeLocked(waitID, old)
			if persist != nil {
				writes = append(writes, func() { persist(waitID, old) })
			}
		}
	})
	for _, write := range writes {
		write()
	}
	return attached
}

// forgetTab takes pane off every record that names it (Node.forgetPane).
func (s *stateFile) forgetTab(pane string) {
	s.mu.Lock()
	bound := nodekit.Select(s.Sessions, func(v sessionState) bool { return v.Pane == pane })
	s.mu.Unlock()
	for id := range bound {
		s.update(id, func(v *sessionState) bool { return v.Pane == pane && v.moveTo("") }) // unless in another pane since
	}
}

// preserveLocked applies state.put's rules for an existing record to v (mu held).
func (s *stateFile) preserveLocked(id string, v sessionState) (sessionState, bool) {
	if _, revoked := s.revokedGuests[id]; revoked {
		return v, false
	}
	if !v.contentTaintCleared {
		s.pendingTaint.Reconcile(id, &v.ContentTaint, &v.contentTaintCleared)
	}
	if old, ok := s.Sessions[id]; ok {
		v.mergeExisting(old)
	} else if len(v.SegmentInputs) > 0 {
		v.SegmentInputs = record.MergeSegmentInputs(nil, v.SegmentInputs)
	}
	return v, true
}
func (v *sessionState) mergeExisting(old sessionState) {
	if old.contentTaintCleared && !v.ContentTaint.Active() {
		v.contentTaintCleared = true
	}
	v.keepLaunchMetadata(old)
	v.ExternalResume = old.ExternalResume
	v.LaunchTranscript = cmp.Or(old.LaunchTranscript, v.LaunchTranscript)
	v.SegmentRetired = old.SegmentRetired
	v.SegmentOperation = cmp.Or(old.SegmentOperation, v.SegmentOperation)
	if len(old.SegmentInputs) > 0 {
		v.SegmentInputs = old.SegmentInputs
	} else if len(v.SegmentInputs) > 0 {
		v.SegmentInputs = record.MergeSegmentInputs(nil, v.SegmentInputs)
	}
	// Owned by state.update: older process snapshots cannot replace the
	// idle clock, the latest compaction result, or the compaction latches.
	v.IdleCompaction, v.Compaction = old.IdleCompaction, old.Compaction
	v.AutomaticCompacts = old.AutomaticCompacts
	v.DiscussionLedger = old.DiscussionLedger
	v.CodexGoalPause = old.CodexGoalPause
	v.AgyIdleUncompactable = old.AgyIdleUncompactable
	v.AgyIdleCompacted = old.AgyIdleCompacted
	if old.IsSubagent && !v.IsSubagent {
		v.IsSubagent = true
		v.ParentSessionID = cmp.Or(v.ParentSessionID, old.ParentSessionID)
		v.ParentMachineID = cmp.Or(v.ParentMachineID, old.ParentMachineID)
		v.SubagentOrigin = cmp.Or(v.SubagentOrigin, old.SubagentOrigin)
	}
	if v.OrcaTerminal == nil && v.Pane == old.Pane {
		v.OrcaTerminal = old.OrcaTerminal
	}
	if v.Pane == old.Pane {
		v.OrcaBackendWorkspace = v.OrcaBackendWorkspace || old.OrcaBackendWorkspace
	}
	if old.CreationID != "" {
		v.CreationID, v.Incarnation = old.CreationID, old.Incarnation
	}
	v.TodoCreationID = cmp.Or(old.TodoCreationID, v.TodoCreationID)
	// A send can save its metadata after an interrupt recorded a newer Stop.
	if v.StopCauseAt < old.StopCauseAt {
		v.StopCause, v.StopCauseAt = old.StopCause, old.StopCauseAt
	}
	if v.RanAt == 0 {
		v.RanAt = old.RanAt // owned by recordRunning and bindPane
	}
	if old.RuntimeAssistant && v.Pane == "" {
		v.RuntimeAssistant = true // latch-only runtime assistant identity unless replaced by a terminal pane
	}
	if old.Guest != nil {
		v.Guest = slices.Clone(old.Guest) // a put does not alter the list either; attestSessionGuest may
	}
	v.GuestKind = cmp.Or(record.SpecificGuestKind(old.GuestKind, v.GuestKind), v.GuestKind)
	if old.GuestWebRead != nil {
		wr := *old.GuestWebRead
		v.GuestWebRead = &wr
	}
	v.GuestRoomID = cmp.Or(old.GuestRoomID, v.GuestRoomID)
	v.RevokedGuestRoomID = cmp.Or(old.RevokedGuestRoomID, v.RevokedGuestRoomID)
}

// put reports only whether its persistence callback was invoked, not whether the
// one-way notification reached durable storage.
func (s *stateFile) put(id string, v sessionState) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.putPersistLocked(id, v)
}

func (s *stateFile) putPersistLocked(id string, v sessionState) bool {
	s.mu.Lock()
	v, ok := s.preserveLocked(id, v)
	if !ok {
		s.mu.Unlock()
		return false
	}
	s.indexStartAlias(id, v.LaunchTranscript)
	return s.storeAndUnlock(id, v)
}

// provisionalGuestRoom reports the in-flight deterministic room id for session id, if any.
func (s *stateFile) provisionalGuestRoom(id string) string {
	if s == nil || id == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.provisionalGuestRooms.Get(id)
}

// guestRevocation is the explicit evidence for revoking a guest session. A
// nil pointer is an ordinary removal (abandoning an unstarted launch or
// deleting a non-guest record), which must not invent guest state or stamp a
// new start time.
type guestRevocation struct {
	kind string
	cwd  string
}

// RevokeGuest permanently revokes guest session id in memory and persists a
// fail-closed empty-tools record when a persisted record or explicit
// revocation evidence exists, preventing aborted/escalated/deleted guest
// sessions from losing isolation. Empty kind and cwd are still explicit
// revocation evidence: the row is tombstoned and a missing row is sent too.
func (s *stateFile) RevokeGuest(id, kind, cwd string) {
	s.removeSession(id, &guestRevocation{kind: kind, cwd: cwd})
}

// abandonStart drops the record of a start that never became a delivered
// session, without treating it as a guest revocation.
func (s *stateFile) abandonStart(id string) {
	s.removeSession(id, nil)
}

// removeSession is the single deletion implementation for explicit guest
// revocation, abandoning a start and ordinary session deletion. The row is
// dropped and the revocation book updated inside one persistMu→mu critical
// section, so a new start cannot claim the id between the drop and the
// tombstone book update. The pending taint/boundary books and the provisional
// room of other ids are left untouched.
func (s *stateFile) removeSession(id string, revoke *guestRevocation) {
	if s == nil || id == "" {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	old, had := s.Sessions[id]
	prevRev := s.revokedGuests[id]
	roomID := cmp.Or(strings.TrimSpace(old.GuestRoomID), strings.TrimSpace(s.provisionalGuestRooms.Take(id)))
	old = s.dropLocked(id)
	wasGuest := revoke != nil || (had && (old.Guest != nil || old.GuestKind != "" || old.GuestRoomID != "")) || roomID != ""
	explicit := revoke != nil
	explicitKind, explicitCwd := "", ""
	if revoke != nil {
		explicitKind, explicitCwd = revoke.kind, revoke.cwd
	}
	effectiveKind := record.GuestRevocationKind(explicit, explicitKind, old.GuestKind, prevRev.kind)
	tombstoneKind := cmp.Or(effectiveKind, "revoked")
	effectiveCwd := record.GuestRevocationCwd(explicit, explicitCwd, old.Cwd, prevRev.cwd)
	if wasGuest {
		if s.revokedGuests == nil {
			s.revokedGuests = map[string]revokedGuest{}
		}
		s.revokedGuests[id] = revokedGuest{kind: tombstoneKind, cwd: effectiveCwd}
		if roomID != "" {
			if s.revokedGuestRooms == nil {
				s.revokedGuestRooms = map[string]revokedGuest{}
			}
			prevRoom := s.revokedGuestRooms[roomID]
			s.revokedGuestRooms[roomID] = revokedGuest{
				kind: record.GuestRevocationRoomKind(prevRoom.kind, effectiveKind),
				cwd:  cmp.Or(prevRoom.cwd, effectiveCwd),
			}
		}
	}
	persist, onDelete := s.persist, s.onDelete
	s.mu.Unlock()
	if wasGuest && persist != nil {
		old.Guest, old.GuestKind, old.GuestRoomID = []string{}, tombstoneKind, ""
		old.RevokedGuestRoomID = cmp.Or(roomID, strings.TrimSpace(old.RevokedGuestRoomID))
		old.Cwd = cmp.Or(old.Cwd, effectiveCwd)
		// Only an explicit revocation stamps a missing/zero-time row; ordinary
		// deletion never backfills a start time, even for a guest row.
		if record.ShouldStampStartedAt(explicit, old.StartedAt.IsZero()) {
			old.StartedAt = time.Now().UTC()
		}
		persist(id, old)
	} else if !wasGuest && onDelete != nil {
		onDelete(id)
	}
}

// reuseCodexDirectory fills an empty Codex assistant directory only while the
// row still carries the identity the offline evidence was gathered for. The
// manager pointer is compared by identity, so a new pointer holding the same
// text still counts as a manager change; the three creation/incarnation ids
// must match as well. Any conflict leaves the row untouched and returns "".
// A directory already equal to cwd is returned without a write.
func (s *stateFile) reuseCodexDirectory(id, cwd, creation, incarnation, todo string, manager *string, current func() *string) (resolved string) {
	s.update(id, func(v *sessionState) bool {
		if current() != manager || !v.canRestoreCodexAssistant() ||
			v.CreationID != creation || v.Incarnation != incarnation || v.TodoCreationID != todo {
			return false
		}
		if v.Cwd != "" {
			if v.Cwd == cwd {
				resolved = cwd
			}
			return false
		}
		v.Cwd = cwd
		resolved = cwd
		return true
	})
	return resolved
}

// ---- compaction, idle and context-recovery operations (#33387) ----

// finishCompaction moves a running compaction record to its terminal state once. It reports
// whether this call wrote that terminal record: a missing row, a revoked guest, a nil or
// already-ended compaction changes nothing, so a concurrent or repeated ending cannot
// overwrite the first terminal result.
func (s *stateFile) finishCompaction(id, failure string) (ended bool) {
	s.update(id, func(v *sessionState) bool {
		ended = record.FinishRunningCompaction(&v.Compaction, time.Now().UTC(), failure)
		return ended
	})
	return
}

// startCompaction records a running in-place compaction generation for an existing or new row. The cwd is only
// filled when the row lacks one; the write always persists when a row exists or is created.
func (s *stateFile) startCompaction(id, cwd string, at time.Time) {
	s.updateOrCreate(id, sessionState{Cwd: cwd}, func(v *sessionState) bool {
		v.Compaction = record.StartRunningCompaction(at)
		v.Cwd = record.FillEmptyCwd(v.Cwd, cwd)
		return true
	})
}

// startIdleCompaction records the idle compaction generation on the current row (it never creates one) and stamps
// the attempt in the same write for a current main or leader conversation that has not attempted yet.
func (s *stateFile) startIdleCompaction(id string, at time.Time) {
	s.update(id, func(v *sessionState) bool {
		v.Compaction = record.StartRunningCompaction(at)
		if next, changed := record.StartIdleAttempt(v.IdleCompaction, v.IsMain || v.IsLeader, at); changed {
			v.IdleCompaction = &next
		}
		return true
	})
}

// attestCompactOrigin records the launch origin and visitor decision a cold compaction resolved, creating the row
// only when it is missing and filling an empty cwd.
func (s *stateFile) attestCompactOrigin(id, launcher, cwd, origin string, known, visitor bool) {
	s.updateOrCreate(id, sessionState{Launcher: launcher, Cwd: cwd, Visitor: visitor}, func(v *sessionState) bool {
		record.ApplyOriginAttestation(&v.Origin, &v.OriginKnown, &v.Visitor, &v.Cwd, origin, known, visitor, cwd)
		return true
	})
}

// saveCompactPolicy stores the supervision instructions, role and style, creating the row when missing.
func (s *stateFile) saveCompactPolicy(id, launcher, cwd, supervision string, role assistantwire.SupervisionRole, style string) {
	s.updateOrCreate(id, sessionState{Launcher: launcher, Cwd: cwd}, func(v *sessionState) bool {
		record.ApplyCompactPolicy(&v.SupervisionInstructions, &v.SupervisionRole, &v.StyleInstructions, &v.Cwd,
			supervision, role, style, cwd)
		return true
	})
}

// healOnlyOverflow settles an overflow-only compaction, touching an existing row only, and returns its cwd.
func (s *stateFile) healOnlyOverflow(id string, now time.Time) (cwd string) {
	s.update(id, func(v *sessionState) bool {
		record.ApplyHealedOverflow(&v.Compaction, now)
		cwd = v.Cwd
		return true
	})
	return
}

// beginAutomaticCompact appends a pending attribution; repeated requests append rather than deduplicating.
func (s *stateFile) beginAutomaticCompact(id string, after int, history string) {
	s.update(id, func(v *sessionState) bool {
		v.AutomaticCompacts = record.AppendPendingAutomaticCompact(v.AutomaticCompacts, after, history)
		return true
	})
}

// bindAutomaticCompact binds every matching pending row in one write; an empty boundary or no match writes nothing.
func (s *stateFile) bindAutomaticCompact(id string, after int, history, boundary string) {
	s.update(id, func(v *sessionState) bool {
		next, changed := record.BindAutomaticCompactBoundary(v.AutomaticCompacts, after, history, boundary)
		if !changed {
			return false
		}
		v.AutomaticCompacts = next
		return true
	})
}

// finishAutomaticCompact drops all unresolved attributions, keeping rows that already bound a boundary.
func (s *stateFile) finishAutomaticCompact(id string) {
	s.update(id, func(v *sessionState) bool {
		v.AutomaticCompacts = record.DropPendingAutomaticCompacts(v.AutomaticCompacts)
		return true
	})
}

// Record user activity on receipt, before typing/lifecycle locks that may be held
// by a background send waiting for compaction. A later replay cannot move it back.
//
// The role is manager-authoritative and persisted (IsMain/IsLeader); a request that merely
// carries an idle_compaction policy never opens the gate for an Inbox or ordinary side
// conversation. Main is admitted even without a policy (legacy managers keep its record).
func (s *stateFile) noteIdleCompactionInput(id string, at time.Time, policy *assistantwire.IdleCompaction, user bool) {
	s.update(id, func(v *sessionState) bool {
		next, changed := record.NoteIdleInput(v.IdleCompaction, at, policy, user, v.IsMain || v.IsLeader)
		if !changed {
			return false
		}
		v.IdleCompaction = &next
		return true
	})
}

// Tokens are the last real main-model request (input plus both cache components),
// never result.usage/modelUsage's cumulative totals. A reduction restarts the idle interval;
// dropping below the threshold also rearms the attempt latch. Negative or implausible counts are
// ignored before taking the store lock.
func (s *stateFile) RecordIdleContext(id string, tokens int) {
	if tokens < 0 || !transcript.PlausibleContext(tokens, 0) {
		return
	}
	s.update(id, func(v *sessionState) bool {
		if v.IdleCompaction == nil {
			return false
		}
		next, changed := record.RecordIdleContext(v.IdleCompaction, tokens, time.Now().UTC(), v.IsMain || v.IsLeader)
		if !changed {
			return false
		}
		v.IdleCompaction = &next
		return true
	})
}

// ClaimIdleAttempt atomically applies the idle attempt latch and reports whether this delivery owns the compaction start.
func (s *stateFile) ClaimIdleAttempt(id string, c *assistantwire.IdleCompaction, now time.Time) bool {
	start := false
	s.update(id, func(v *sessionState) bool {
		if v.IdleCompaction == nil {
			return false
		}
		next, claimed := record.ClaimIdleAttempt(v.IdleCompaction, c, now, v.Compaction, v.IsMain || v.IsLeader)
		if !claimed {
			return false
		}
		v.IdleCompaction = &next
		start = true
		return true
	})
	return start
}

// ObserveAgyIdle applies the agy compactor marker observation to the two persisted watermarks in one
// write. It never creates a row and ignores an empty id or a nil store.
func (s *stateFile) ObserveAgyIdle(id string, sample record.AgyIdleObservation) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(v *sessionState) bool {
		var unreadableAt, compactedAt *time.Time
		if v.AgyIdleUncompactable != nil {
			at := v.AgyIdleUncompactable.RowUpdatedAt
			unreadableAt = &at
		}
		if v.AgyIdleCompacted != nil {
			at := v.AgyIdleCompacted.RowUpdatedAt
			compactedAt = &at
		}
		next, changed := record.NewAgyIdleMarkers(unreadableAt, compactedAt).Observe(sample)
		if !changed {
			return false
		}
		if sample.ClearsUnreadable() || sample.SetsUnreadable() {
			if next.Unreadable() {
				v.AgyIdleUncompactable = &recordwire.AgyIdleMarker{RowUpdatedAt: next.UnreadableAt()}
			} else {
				v.AgyIdleUncompactable = nil
			}
		}
		if sample.ClearsCompacted() || sample.SetsCompacted() {
			if next.Compacted() {
				v.AgyIdleCompacted = &recordwire.AgyIdleMarker{RowUpdatedAt: next.CompactedAt()}
			} else {
				v.AgyIdleCompacted = nil
			}
		}
		return true
	})
}

// saveCompactInstructions stores the hub-attested profile and instructions when they differ.
func (s *stateFile) saveCompactInstructions(id string, profile compaction.CompactionProfile, instructions string) {
	s.update(id, func(v *sessionState) bool {
		return record.SaveCompactInstructions(&v.CompactProfile, &v.CompactInstructions, profile, instructions)
	})
}

// contextCompacted replaces the opening record after compaction and advances the recovery number
// unless a hook-generated recovery is still pending.
func (s *stateFile) contextCompacted(id string, newID func() string) {
	s.update(id, func(v *sessionState) bool {
		opening, recovery, hookPending := record.ContextCompactedNext(
			v.Opening, v.Guest != nil || v.Visitor, v.RecoveryPending, v.RecoveryHookPending, newID)
		v.Opening, v.RecoveryPending, v.RecoveryHookPending = opening, recovery, hookPending
		return true
	})
}

// beginHookRecovery generates a number only while none exists and sets the hook latch in one write.
// Claude can run SessionStart before its compact_boundary reaches the stream reader, so the latch
// records that this number came from the hook ahead of the boundary.
func (s *stateFile) beginHookRecovery(id string, newID func() string) {
	s.update(id, func(v *sessionState) bool {
		next, hookPending, changed := record.BeginHookRecovery(v.RecoveryPending, newID)
		if !changed {
			return false
		}
		v.RecoveryPending, v.RecoveryHookPending = next, hookPending
		return true
	})
}

// hookRecoveryDelivered clears the number only for the matching delivered checkpoint.
func (s *stateFile) hookRecoveryDelivered(id, checkpoint string) {
	s.update(id, func(v *sessionState) bool {
		next, changed := record.DeliverHookRecovery(v.RecoveryPending, checkpoint)
		if !changed {
			return false
		}
		v.RecoveryPending = next
		return true
	})
}

// contextDelivered consumes a matching recovery number and independently clears AwaitingFirstMessage.
func (s *stateFile) contextDelivered(id, recovery, checkpoint string) {
	s.update(id, func(v *sessionState) bool {
		nextRecovery, nextAwaiting, changed := record.DeliverContext(
			v.RecoveryPending, recovery, checkpoint, v.AwaitingFirstMessage)
		if !changed {
			return false
		}
		v.RecoveryPending, v.AwaitingFirstMessage = nextRecovery, nextAwaiting
		return true
	})
}

// recordDiscussion validates and stores a captured discussion ledger; identical content is accepted
// but not written. A missing/revoked row or any mismatch returns false.
func (s *stateFile) recordDiscussion(ctx context.Context, id, prior, next, incarnation string) (accepted bool) {
	s.update(id, func(v *sessionState) bool {
		ok, write := record.DiscussionCommitAllowed(ctx, s.loading != nil, v.DiscussionLedger, prior,
			v.CompactProfile, v.Guest != nil, v.SegmentRetired, v.Incarnation, incarnation, next)
		if !ok {
			return false
		}
		accepted = true
		if !write {
			return false
		}
		v.DiscussionLedger = next
		return true
	})
	return
}

// attestInbox renews an existing inbox-origin record from a consumed origin token. When allowTransition is set it also
// moves a record that left inbox back to inbox and writes even when nothing changed. The room and extension probes are
// only-read functions evaluated against the live row under the record lock. found reports the row; valid reports that
// it passed every inbox boundary check. A missing or revoked row is never created here.
func (s *stateFile) attestInbox(id, launcher, cwd string, allowTransition bool,
	room func(kind, cwd string) bool, extension func(cwd string) bool) (found, valid bool) {
	found = s.update(id, func(st *sessionState) bool {
		if !allowTransition && st.Origin != originInbox {
			return false
		}
		if record.InboxAttestationExcluded(st.Guest, st.GuestKind, func() bool {
			return room(st.GuestKind, st.Cwd) || extension(st.Cwd)
		}) {
			return false
		}
		valid = true
		changed := record.FillAttestedStart(&st.Launcher, &st.Cwd, &st.StartedAt, launcher, cwd, time.Now().UTC())
		if !st.RuntimeAssistant {
			st.RuntimeAssistant = true
			changed = true
		}
		if !st.OriginKnown {
			st.OriginKnown = true
			changed = true
		}
		if allowTransition {
			st.Origin = originInbox
			changed = true
		}
		return changed
	})
	return found, valid
}

// startInbox creates the inbox record for a fresh start or a transition whose row is missing. put rejects a revoked id
// and merges every field an existing row already keeps.
func (s *stateFile) startInbox(id, launcher, cwd string) {
	s.put(id, sessionState{
		Launcher:         launcher,
		Cwd:              cwd,
		StartedAt:        time.Now().UTC(),
		RuntimeAssistant: true,
		Origin:           originInbox,
		OriginKnown:      true,
	})
}

// renewGuest updates an existing guest or visitor row from a consumed guest token. A visitor row must already be marked
// Visitor; an ordinary guest row must name either its room directory or live tools. Valid rows are still reported valid
// when nothing changes and then no write is sent. The room probe is evaluated against the live row under the lock.
func (s *stateFile) renewGuest(id, launcher, cwd, kind, roomSession string, tools []string,
	room func(kind, cwd string) bool) (found, valid bool) {
	found = s.update(id, func(st *sessionState) bool {
		if record.GuestRenewalExcluded(kind == guestVisitor, st.Visitor, st.Guest, st.GuestKind,
			func() bool { return room(st.GuestKind, st.Cwd) }) {
			return false
		}
		valid = true
		changed := record.FillAttestedStart(&st.Launcher, &st.Cwd, &st.StartedAt, launcher, cwd, time.Now().UTC())
		if (!isVisitorKind(kind) || roomSession != guestVisitorAgentRoom) && !st.RuntimeAssistant {
			st.RuntimeAssistant = true
			changed = true
		}
		if !isVisitorKind(kind) {
			if !slices.Equal(st.Guest, tools) {
				st.Guest = slices.Clone(tools)
				changed = true
			}
			if st.GuestKind != kind {
				st.GuestKind = kind
				changed = true
			}
		}
		return changed
	})
	return found, valid
}

func isVisitorKind(kind string) bool { return kind == guestVisitor }

// attestVisitor creates or re-affirms a visitor row for a fresh visitor token. An existing non-visitor row is a conflict
// and is left untouched; an existing visitor row is written once even when its values are unchanged. A revoked id never
// runs the change and therefore never reports a conflict.
func (s *stateFile) attestVisitor(id, launcher, cwd, room string) (conflict bool) {
	initial := sessionState{
		Launcher:         launcher,
		Cwd:              cwd,
		StartedAt:        time.Now().UTC(),
		RuntimeAssistant: room != guestVisitorAgentRoom,
		Visitor:          true,
	}
	s.updateOrCreate(id, initial, func(st *sessionState) bool {
		if !st.Visitor {
			conflict = true
			return false
		}
		return true
	})
	return conflict
}

// startGuest creates the ordinary guest record for a fresh guest token. It never writes GuestRoomID: the deterministic
// room mapping stays provisional until the start reply is verified and confirmGuestRoom promotes it.
func (s *stateFile) startGuest(id, launcher, cwd, kind string, tools []string) {
	s.put(id, sessionState{
		Launcher:         launcher,
		Cwd:              cwd,
		StartedAt:        time.Now().UTC(),
		RuntimeAssistant: true,
		Guest:            slices.Clone(tools),
		GuestKind:        kind,
	})
}

// reserveGuestRoom remembers the deterministic room id for an in-flight guest start in memory only. An empty id or room,
// or a revoked session, creates nothing. It does not notify the hub.
func (s *stateFile) reserveGuestRoom(id, roomID string) {
	if id == "" || roomID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, revoked := s.revokedGuests[id]; revoked {
		return
	}
	s.provisionalGuestRooms.Reserve(id, roomID)
}

// discardGuestRoom drops the provisional room mapping for id, regardless of revocation; the caller performs it after a
// failed or revoked start. It does not notify the hub.
func (s *stateFile) discardGuestRoom(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.provisionalGuestRooms.Discard(id)
}

// confirmGuestRoom promotes the room id of a successful guest start onto the record. It fills Cwd only when missing,
// keeps Launcher for a newly created row, and writes once even when the stored values are unchanged.
func (s *stateFile) confirmGuestRoom(id, roomID, cwd, launcher string) {
	if id == "" || roomID == "" {
		return
	}
	s.updateOrCreate(id, sessionState{Cwd: cwd, Launcher: launcher}, func(st *sessionState) bool {
		st.GuestRoomID = roomID
		if st.Cwd == "" {
			st.Cwd = cwd
		}
		return true
	})
}

// reserveVisitor installs a fresh visitor row from start. It reports whether the id was reserved: an existing row or a
// revoked tombstone fails it. The existence check releases the record lock but keeps persistMu, so a concurrent claim
// waits for the first write to be sent and then fails on the row it sees. Callers reject a nil store or empty id.
func (s *stateFile) reserveVisitor(id, launcher, cwd, engine, process string, began time.Time) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if _, exists := s.get(id); exists {
		return false
	}
	initial := sessionState{
		Visitor:        true,
		Launcher:       launcher,
		Cwd:            cwd,
		EngineRuntime:  engine,
		VisitorProcess: process,
		StartedAt:      began,
	}
	return s.updateRecordPersistLocked(id, &initial, func(*sessionState) bool { return true })
}

// claimVisitor reserves id for a Pi visitor start against the caller's read-only before snapshot.
func (s *stateFile) claimVisitor(id string, before map[string]bool, launcher, cwd, engine, process string, began time.Time) error {
	if s == nil || before == nil || before[id] || !runtimeIDRe.MatchString(id) {
		return nodekit.ErrVisitorMismatch
	}
	if !s.reserveVisitor(id, launcher, cwd, engine, process, began) {
		return nodekit.ErrVisitorMismatch
	}
	return nil
}

// noteVisitorStart marks the resolved session id(s) of an unisolated visitor start. Pane resolution may map the asked
// id to a live placeholder, so WriteCurrent writes the current id and, when resolution changed meanwhile, the new id too.
// A row the before snapshot held as non-visitor conflicts; the conflict accumulates across both writes instead of
// stopping the second one. Revocation rejects the updateOrCreate writes inside the store.
func (s *stateFile) noteVisitorStart(id, cwd, launcher string, before map[string]bool, resolve func(string) string) (conflict bool) {
	if id == "" {
		return false
	}
	panes.WriteCurrent(id, resolve, func(current string) {
		s.updateOrCreate(current, sessionState{Cwd: cwd, Launcher: launcher, Visitor: true}, func(st *sessionState) bool {
			known := !st.Visitor && before[current]
			conflict, st.Visitor = conflict || known, true
			return !known
		})
	})
	return conflict
}

// visitorPresence is the copy of a visitor row the process observer needs: its id, kept process and last stop cause.
type visitorPresence struct {
	id, process string
	cause       proto.StopCause
}

// visitorPresences copies the current visitor rows under the record lock, in map iteration order.
func (s *stateFile) visitorPresences() []visitorPresence {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []visitorPresence
	for id, st := range s.Sessions {
		if st.Visitor {
			out = append(out, visitorPresence{id: id, process: st.VisitorProcess, cause: st.StopCause})
		}
	}
	return out
}

// noteVisitorProcesses refreshes where each visitor session runs. visitorNotes serializes whole rounds; the record lock
// is held only to copy the values and again for each write. runsIn runs outside the record locks. A process string that
// changed since the copy is not overwritten, and a missing, replaced or revoked row writes nothing.
func (s *stateFile) noteVisitorProcesses(runsIn func(id, kept string) string) {
	if s == nil || runsIn == nil {
		return
	}
	s.visitorNotes.Lock()
	defer s.visitorNotes.Unlock()
	for _, presence := range s.visitorPresences() {
		now := runsIn(presence.id, presence.process)
		if now == presence.process {
			continue
		}
		s.update(presence.id, func(st *sessionState) bool {
			if st.VisitorProcess != presence.process {
				return false
			}
			st.VisitorProcess = now
			return true
		})
	}
}

// permission mode, plan, fork, run/stop and clear-context writes. Only these named
// operations change the fields below; callers hand in this call's facts and never
// a row, field pointer, lock or update closure.

// confirmCodexDefault applies a confirmed Codex default permission after the
// settings update, but only while the record still carries the bypass mode the
// confirmation started from: a newer mode wins, and a late confirmation writes nothing.
func (s *stateFile) confirmCodexDefault(id string) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(st *sessionState) bool {
		if st.AppMode != proto.ModeBypass {
			return false
		}
		st.AppMode = proto.ModeDefault
		return true
	})
}

// leaveCodexReadonly records the mode a Codex turn took after leaving read-only,
// judged against the current stored mode rather than the request-time mode.
func (s *stateFile) leaveCodexReadonly(id, after string) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(st *sessionState) bool {
		if !codex.ModeIsReadOnly(st.AppMode) {
			return false
		}
		st.AppMode = after
		return true
	})
}

// setAutoDegraded records the auto mode's degradation flag, writing only on change.
func (s *stateFile) setAutoDegraded(id string, degraded bool) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(st *sessionState) bool {
		if st.AutoDegraded == degraded {
			return false
		}
		st.AutoDegraded = degraded
		return true
	})
}

// confirmRuntimeMode commits the mode and degradation a runtime reply confirmed.
// Either read-only flag blocks the write; a missing record stays unblocked.
func (s *stateFile) confirmRuntimeMode(id, mode string, degraded bool) (blocked bool) {
	if s == nil || id == "" {
		return false
	}
	s.update(id, func(st *sessionState) bool {
		if st.DispatchReadonly || st.EnforceReadonlyRuntime != "" {
			blocked = true
			return false
		}
		if st.AppMode == mode && st.AutoDegraded == degraded {
			return false
		}
		st.AppMode, st.AutoDegraded = mode, degraded
		return true
	})
	return blocked
}

// saveModes records a requested mode/effort pair on the row, creating it with cwd
// when missing. The read-only filter and plan transition are evaluated on the
// current row inside the write; the explicit flag is set only for a non-empty mode.
func (s *stateFile) saveModes(id, cwd, mode, effort, prevMode string, explicit, modelEffort bool) {
	if s == nil || id == "" || (mode == "" && effort == "") {
		return
	}
	s.updateOrCreate(id, sessionState{Cwd: cwd}, func(st *sessionState) bool {
		return record.ApplyModeWrite(&st.AppMode, &st.AppModeExplicit, &st.AppEffort, &st.ModelEffort,
			&st.PlanThen, &st.PlanSelfEntered, st.DispatchReadonly, st.EnforceReadonlyRuntime, &st.Cwd,
			mode, effort, prevMode, cwd, explicit, modelEffort)
	})
}

// preservePlan applies the plan-then transition for a mode write. It returns whether the stored plan fields changed.
func (v *sessionState) preservePlan(fallbackPrev, newMode string, keepSelf bool) bool {
	return record.ApplyPlanThen(&v.AppMode, &v.PlanThen, &v.PlanSelfEntered, fallbackPrev, newMode, v.DispatchReadonly, keepSelf)
}

// PreservePlanThen records the plan transition for a mode change without setting
// the explicit mode flag.
func (s *stateFile) PreservePlanThen(id, prevMode, newMode string) {
	if s == nil || id == "" || newMode == "" {
		return
	}
	s.update(id, func(st *sessionState) bool {
		return st.preservePlan(prevMode, newMode, false)
	})
}

// enterPlanMode records the EnterPlanMode transition, creating an empty row only
// when the session has none.
func (s *stateFile) enterPlanMode(id, prevMode string) {
	if s == nil || id == "" {
		return
	}
	s.updateOrCreate(id, sessionState{}, func(st *sessionState) bool {
		nextThen, nextSelf, changed := record.EnterPlanState(st.AppMode, st.PlanThen, prevMode, st.PlanSelfEntered, st.DispatchReadonly)
		if changed {
			st.PlanThen, st.PlanSelfEntered = nextThen, nextSelf
		}
		return changed
	})
}

// clearPlanSelfEntered clears the self-entered plan mark, writing only when it was set.
func (s *stateFile) clearPlanSelfEntered(id string) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(st *sessionState) bool {
		changed := st.PlanSelfEntered
		st.PlanSelfEntered = false
		return changed
	})
}

// FollowStoredMode follows a Claude resume's mode: a row without a launcher is not
// Persona's and stays untouched. Plan state transitions before the mode is synced.
func (s *stateFile) FollowStoredMode(id, storedMode string) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(st *sessionState) bool {
		if st.Launcher == "" {
			return false
		}
		changed := st.preservePlan("", storedMode, storedMode == proto.ModePlan)
		if st.AppMode != storedMode || !st.AppModeExplicit {
			st.AppMode, st.AppModeExplicit, changed = storedMode, true, true
		}
		return changed
	})
}

// SaveStoppedChoice commits the one stopped-Claude settings write. An existing
// row is updated only while it still exists (false when it vanished); a missing
// row is created with ExternalResume and the requested cwd, and returns true so
// the caller's follow-up continues even when revocation blocked the create.
func (s *stateFile) SaveStoppedChoice(id, cwd string, had bool, mode, prevMode, effort, requestedModel, storedModel string, modeAt int64) bool {
	apply := func(st *sessionState) bool {
		if mode != "" {
			st.preservePlan(prevMode, mode, false)
			st.AppMode, st.AppModeExplicit, st.AppModeAt = mode, true, modeAt
		}
		if effort != "" {
			st.AppEffort, st.ModelEffort = effort, effort
		}
		if requestedModel != "" {
			st.Model, st.ModelFingerprint = storedModel, ""
		}
		return true
	}
	if had {
		return s.update(id, apply)
	}
	s.updateOrCreate(id, sessionState{Cwd: cwd, ExternalResume: true}, apply)
	return true
}

// Fork evidence is the source row's immutable facts a fork copies. It is sampled once at the call and is not attached
// to the Node or the store.
type forkSource struct {
	launcher, cwd, model, fingerprint, effort, config, origin string
	appMode, appEffort, supervision, style                    string
	role                                                      assistantwire.SupervisionRole
	known, follows, explicit, dispatch                        bool
}

type forkLimits struct {
	boundary *proto.BoundaryConstraints
	policy   *recordwire.MCPPolicy
}

// forkSource samples the immutable fork evidence from the row.
func (v sessionState) forkSource() forkSource {
	return forkSource{
		launcher: v.Launcher, cwd: v.Cwd, model: v.Model, fingerprint: v.ModelFingerprint,
		effort: v.ModelEffort, config: v.ConfigDir, origin: v.Origin,
		appMode: v.AppMode, appEffort: v.AppEffort, supervision: v.SupervisionInstructions,
		style: v.StyleInstructions, role: v.SupervisionRole,
		known: v.OriginKnown, follows: v.FollowsSetting, explicit: v.AppModeExplicit,
		dispatch: v.DispatchReadonly,
	}
}

// forkBase is the source facts every fork row shares, with the caller-resolved limits.
func forkBase(from forkSource, limits forkLimits) sessionState {
	return sessionState{
		Launcher: from.launcher, Cwd: from.cwd, Model: from.model,
		ModelFingerprint: from.fingerprint, ModelEffort: from.effort,
		DispatchReadonly: from.dispatch, BoundaryConstraints: limits.boundary, MCPPolicy: limits.policy,
	}
}

// forkAside creates an assistant side-chat branch row with the source execution settings but no conversation roles.
func (s *stateFile) forkAside(id, parent string, from forkSource, mode, effort string, limits forkLimits, at time.Time) {
	v := forkBase(from, limits)
	v.ConfigDir = from.config
	v.Origin, v.OriginKnown, v.SideOf = originAside, true, parent
	v.AppMode, v.AppModeExplicit, v.AppEffort, v.StartedAt = mode, mode != "", effort, at
	s.put(id, v)
}

// forkLocal creates a local (Claude transcript) branch row. assistant rows carry the source supervision identity;
// StartedAt is set only for an ordinary branch without a recorded source row.
func (s *stateFile) forkLocal(id string, from forkSource, assistant bool, guest []string, limits forkLimits, at time.Time) {
	v := forkBase(from, limits)
	v.Guest, v.ConfigDir, v.StartedAt = guest, from.config, at
	if assistant {
		v.Origin, v.OriginKnown = from.origin, from.known
		v.SupervisionInstructions, v.SupervisionRole, v.StyleInstructions, v.FollowsSetting =
			from.supervision, from.role, from.style, from.follows
	}
	s.put(id, v)
}

// forkProfile creates a terminal-profile branch row whose launcher and profile the caller resolved from the source.
func (s *stateFile) forkProfile(id string, from forkSource, launcher, cwd, config, model, mode, effort string, guest []string, limits forkLimits) {
	v := forkBase(from, limits)
	v.Guest = guest
	v.Launcher, v.Cwd, v.ConfigDir, v.Model = launcher, cwd, config, model
	v.AppMode, v.AppModeExplicit, v.AppEffort = mode, mode != "", effort
	s.put(id, v)
}

// forkTranscript creates the offline transcript-copy row for a runtime session that cannot fork itself.
func (s *stateFile) forkTranscript(id, launcher, cwd, model string, dispatch bool, limits forkLimits) {
	s.put(id, sessionState{
		Launcher: launcher, Cwd: cwd, Model: model, DispatchReadonly: dispatch,
		BoundaryConstraints: limits.boundary, MCPPolicy: limits.policy,
	})
}

// forkRuntimeAssistant records a runtime-native fork whose conversation is an assistant session.
func (s *stateFile) forkRuntimeAssistant(id string, from forkSource, launcher, cwd, model, binding string,
	enforced, sandbox, remote bool, limits forkLimits, at time.Time) {
	v := forkBase(from, limits)
	v.Launcher, v.Cwd, v.Model = launcher, cwd, model
	v.AppMode, v.AppModeExplicit, v.AppEffort = from.appMode, from.explicit, from.appEffort
	v.DispatchReadonly = from.dispatch || enforced
	v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox = binding, sandbox
	v.RuntimeAssistant, v.RemoteAgent = true, remote
	v.Origin, v.OriginKnown, v.StartedAt = from.origin, true, at
	s.put(id, v)
}

// forkRound records a background supervision round's branch of base, which keeps the assistant's identity.
func (s *stateFile) forkRound(id, base string, from forkSource, opening *record.OpeningRecord, at time.Time) {
	from.dispatch = false
	v := forkBase(from, forkLimits{})
	v.Origin, v.OriginKnown, v.ConfigDir = from.origin, from.known, from.config
	v.SupervisionInstructions, v.SupervisionRole, v.StyleInstructions = from.supervision, from.role, from.style
	v.Opening, v.FollowsSetting = opening.Clone(), from.follows
	v.AppMode, v.AppModeExplicit, v.AppEffort = from.appMode, from.explicit, from.appEffort
	v.StartedAt, v.RoundForkOf = at, base
	s.put(id, v)
}

// markFreshFork marks an existing branch row as not yet started; it never creates a record.
func (s *stateFile) markFreshFork(id string) {
	s.update(id, func(v *sessionState) bool {
		v.FreshFork = true
		return true
	})
}

// startFreshFork clears a branch's not-yet-started mark once its first run began; a missing row writes nothing.
func (s *stateFile) startFreshFork(id string) {
	s.update(id, func(v *sessionState) bool {
		if !v.FreshFork {
			return false
		}
		v.FreshFork = false
		return true
	})
}

// observeRunning records a run at the sampled time, clearing a stale stop and the fresh-fork mark.
func (s *stateFile) observeRunning(id string, now time.Time) {
	s.update(id, func(v *sessionState) bool {
		changed := v.FreshFork
		v.FreshFork = false
		if v.StopCause != proto.StopUnknown {
			v.advanceStop(proto.StopUnknown, now)
			changed = true
		}
		if now.Unix()-v.RanAt >= int64(ranAtEvery/time.Second) {
			v.RanAt = now.Unix()
			changed = true
		}
		return changed
	})
}

// observeGatewayRun records a gateway error's later run on the same pane, even outside the ranAt frequency window.
func (s *stateFile) observeGatewayRun(id, pane string, updated time.Time) {
	s.update(id, func(st *sessionState) bool {
		if !record.GatewayRunAllowed(string(st.StopCause), st.Pane, pane, st.StopCauseAt, st.RanAt,
			updated.UnixNano(), updated.Unix()) {
			return false
		}
		st.RanAt = time.Now().Unix()
		return true
	})
}

// stopAfterGateway records a gateway stop only while the original pane and the observed run still match the error.
func (s *stateFile) stopAfterGateway(id, pane string, updated time.Time, cause proto.StopCause) {
	s.update(id, func(st *sessionState) bool {
		if !record.GatewayStopAllowed(string(st.StopCause), st.Pane, pane, st.StopCauseAt, st.RanAt,
			updated.UnixNano(), updated.Unix()) {
			return false
		}
		st.advanceStop(cause, time.Now())
		return true
	})
}

// advanceStop writes the next monotonic stop version inside the record lock and returns it.
func (v *sessionState) advanceStop(cause proto.StopCause, now time.Time) int64 {
	nextCause, at := record.AdvanceStop(string(cause), now.UnixNano(), v.StopCauseAt)
	v.StopCause, v.StopCauseAt = proto.StopCause(nextCause), at
	return at
}

// sendOrigin is where a send's conversation comes from.
type sendOrigin struct {
	origin                 string
	known, visitor, router bool
}

// recordSendSource records whose model access a send to an ordinary session uses.
func (s *stateFile) recordSendSource(id string, src modelhttp.Source) {
	s.update(id, func(v *sessionState) bool { v.ModelSource = src.Safe(); return true })
}

// confirmMeetingKind records that guest id was found to be a meeting's room.
func (s *stateFile) confirmMeetingKind(id string) {
	s.update(id, func(v *sessionState) bool { v.GuestKind = guestMeeting; return true })
}

// startLocalGuest records a guest before its process starts, which reads its tools from here.
func (s *stateFile) startLocalGuest(id, launcher, cwd string, e modelExecution, kind string, tools []string, web *bool) {
	s.put(id, sessionState{Launcher: launcher, Cwd: cwd, Model: e.Model, ModelFingerprint: e.Fingerprint, ModelEffort: e.Effort,
		Guest: slices.Clone(tools), GuestKind: kind, GuestWebRead: web})
}

// prepareSend records whose conversation id is before its process starts. It says whether the record took it: the id of
// a removed guest does not.
func (s *stateFile) prepareSend(id, launcher, cwd, fileCwd string, e modelExecution, from sendOrigin, resume bool) (ran bool) {
	s.updateOrCreate(id, sessionState{Launcher: launcher, Cwd: fileCwd, Model: e.Model, ModelFingerprint: e.Fingerprint, ModelEffort: e.Effort, Visitor: from.visitor}, func(v *sessionState) bool {
		ran = true
		v.Origin, v.OriginKnown = from.origin, from.known
		v.Visitor = from.visitor // a visitor's record stays one (storeLocked)
		if from.router {
			v.SessionProfile = string(assistantwire.SessionProfileRouter)
		}
		if (from.origin != "" || from.visitor || from.router) && !e.Supervision {
			v.Launcher, v.Cwd = launcher, cmp.Or(cwd, v.Cwd, fileCwd)
		}
		if !resume {
			v.Model, v.ModelFingerprint, v.ModelEffort = e.Model, e.Fingerprint, e.Effort
		}
		return true
	})
	return ran
}

// rememberSend records what conversation id's process was started with or goes on with, once it is known to run. A record
// that says so already is not written.
func (s *stateFile) rememberSend(id, launcher, cwd string, e modelExecution, fromRecovery, resume, hasInput bool) {
	s.updateOrCreate(id, sessionState{}, func(v *sessionState) bool {
		opening := record.PersistOpening(v.Opening, e.opening, v.Guest != nil || e.Visitor || v.Visitor)
		newLauncher := v.Launcher != launcher
		changed := newLauncher || !v.Opening.Equal(opening) || !fromRecovery && (v.Model != e.Model || v.ModelFingerprint != e.Fingerprint ||
			v.ModelEffort != e.Effort || v.ModelFromRecovery && !e.PersistedModel)
		for _, set := range []bool{
			record.SetIf(&v.Cwd, cwd, cwd != ""),
			record.SetIf(&v.Origin, e.Origin, true),
			record.SetIf(&v.OriginKnown, e.OriginKnown, true),
			record.SetIf(&v.Visitor, true, e.Visitor),
			record.SetIf(&v.ModelSource, e.Source, true),
			record.SetIf(&v.IsMain, e.IsMain, true),
			record.SetIf(&v.IsLeader, e.IsLeader, true),
			record.SetIf(&v.MainCompactWindow, e.MainCompactWindow, true),
			record.SetIf(&v.ConfigDir, e.ConfigDir, true),
			record.SetIf(&v.FollowsSetting, e.FollowsSetting, true),
			record.SetIf(&v.SessionProfile, string(assistantwire.SessionProfileRouter), e.IsRouter()),
			record.SetIf(&v.TaskExecution, e.Strict, hasInput),
			record.SetIf(&v.AwaitingFirstMessage, true, !resume && !hasInput),
			v.takePolicy(runtimePolicy{policy: e.SupervisionInstructions, style: e.StyleInstructions, prompt: e.SystemPrompt, role: e.SupervisionRole, supported: true, roleKnown: true}),
		} {
			changed = changed || set
		}
		if !changed {
			return false
		}
		if v.StartedAt.IsZero() {
			v.StartedAt = time.Now().UTC()
		}
		v.Launcher, v.Opening = launcher, opening
		if !fromRecovery || newLauncher {
			v.Model, v.ModelFingerprint, v.ModelEffort = e.Model, e.Fingerprint, e.Effort
			if fromRecovery || !e.PersistedModel {
				v.ModelFromRecovery = fromRecovery
			}
		}
		return true
	})
}

// startCursor records a new Cursor conversation.
func (s *stateFile) startCursor(id, launcher, cwd, model, effort, mode string, explicit, main bool, from sendOrigin, e modelExecution, opening *record.OpeningRecord) {
	s.put(id, sessionState{Launcher: launcher, Cwd: cwd, Model: model, ModelEffort: effort, ModelSource: e.Source, AppMode: mode, AppModeExplicit: explicit,
		IsMain: main, RuntimeAssistant: true, Origin: from.origin, OriginKnown: from.known, AwaitingFirstMessage: true, FollowsSetting: e.FollowsSetting, Opening: opening})
}

// cursorDelivered records a message Cursor took. It is no acceptInput: a stop before it stays.
func (s *stateFile) cursorDelivered(id, launcher, cwd, mode string, explicit, main bool, opening *record.OpeningRecord) {
	s.update(id, func(v *sessionState) bool {
		v.RuntimeAssistant, v.Launcher, v.Cwd, v.AwaitingFirstMessage = true, cmp.Or(v.Launcher, launcher), cmp.Or(v.Cwd, cwd), false
		if opening != nil {
			v.Opening = record.MergeOpening(v.Opening, opening)
		}
		v.IsMain = v.IsMain || main
		if explicit && mode != "" {
			v.AppMode, v.AppModeExplicit = mode, true
		}
		return true
	})
}

// runtimePolicy is the instructions a runtime conversation goes by, for one that takes them (supported).
type runtimePolicy struct {
	policy, style, prompt        string
	role                         assistantwire.SupervisionRole
	supported, roleKnown, router bool
}

func (v *sessionState) takePolicy(p runtimePolicy) (changed bool) {
	changed = record.SetIf(&v.SupervisionInstructions, p.policy, p.supported)
	changed = record.SetIf(&v.StyleInstructions, p.style, p.supported) || changed
	changed = record.SetIf(&v.SystemPrompt, p.prompt, p.supported) || changed
	changed = record.SetIf(&v.SupervisionRole, p.role, p.supported && p.roleKnown) || changed
	return record.SetIf(&v.SessionProfile, string(assistantwire.SessionProfileRouter), p.router) || changed
}

// runtimeSend is what is known of a runtime conversation before a message goes to it.
type runtimeSend struct {
	launcher, readonlyLauncher, cwd string
	requestedID, startOp            string // what a new conversation was asked for as
	readonlyRuntime                 string // the runtime that keeps a new conversation read-only
	from                            sendOrigin
	policy                          runtimePolicy
	source                          modelhttp.Source
	opening                         *record.OpeningRecord
	guest                           *agentexec.GuestPolicy
	started, known, degraded, main  bool
	remote, remoteBefore            bool
	agy, sandboxed                  bool // with readonlyRuntime
	hasInput, strict                bool
	keepOrigin                      bool // until the message is delivered: a failed send changes no origin
}

// rememberRuntimeSend records send over v, the record as the send read it, and returns v as it now stands. Nothing is
// written when the record says all of it. mismatch: a visitor was given an id that is somebody else's (taken).
func (s *stateFile) rememberRuntimeSend(id string, v sessionState, send runtimeSend, taken func() bool) (_ sessionState, mismatch bool) {
	from := send.from
	if send.started {
		v.AutoDegraded = v.AutoDegraded || send.degraded
		v.AwaitingFirstMessage = true
		if from.router {
			if send.requestedID != "" && send.requestedID != id {
				v.RouterPreassignedID = send.requestedID
			}
			v.StartOpID = cmp.Or(v.StartOpID, send.startOp)
		}
		v.takePolicy(send.policy)
		if send.opening != nil {
			v.Opening = record.MergeOpening(v.Opening, send.opening)
		}
	}
	v.RemoteAgent = v.RemoteAgent || send.remote
	if send.readonlyRuntime != "" {
		v.DispatchReadonly, v.EnforceReadonlyRuntime = true, send.readonlyRuntime
		if send.agy {
			v.EnforceReadonlyOSSandbox = send.sandboxed
		}
	}
	newOrigin := !send.keepOrigin && (v.Origin != from.origin || v.OriginKnown != from.known)
	newSource := send.source.Role != "" && v.ModelSource != send.source
	newGuest := send.guest != nil && (v.Guest == nil || v.GuestKind == "")
	if !send.started && send.known && v.RuntimeAssistant && v.IsMain == send.main && v.Launcher == send.launcher && v.Cwd == send.cwd &&
		(!send.hasInput || v.TaskExecution == send.strict) && (!send.remote || send.remoteBefore) && !newOrigin && !newSource && !newGuest && (!from.visitor || v.Visitor) {
		return v, false
	}
	if v.StartedAt.IsZero() {
		v.StartedAt = time.Now().UTC()
	}
	if v.EnforceReadonlyRuntime == "" {
		v.Launcher = send.launcher
	} else {
		v.Launcher = cmp.Or(v.Launcher, send.readonlyLauncher)
	}
	v.Cwd = send.cwd
	if newSource {
		v.ModelSource = send.source
	}
	if newOrigin {
		v.Origin, v.OriginKnown = from.origin, from.known
	}
	v.RuntimeAssistant, v.IsMain = true, send.main
	if send.guest != nil {
		if v.Guest == nil { // an empty list is one whose tools were taken away
			v.Guest = slices.Clone(send.guest.Tools)
		}
		v.GuestKind = cmp.Or(v.GuestKind, send.guest.Kind)
	}
	if from.visitor {
		if taken() {
			return v, true
		}
		v.Visitor = true
	}
	if send.hasInput {
		v.TaskExecution = send.strict
	}
	s.put(id, v)
	return v, false
}

// confirmRuntimeOrigin records the origin a delivered message gave a runtime conversation (runtimeSend.keepOrigin).
func (s *stateFile) confirmRuntimeOrigin(id, launcher, cwd, origin string, known bool) {
	s.updateOrCreate(id, sessionState{Cwd: cwd, Launcher: launcher}, func(v *sessionState) bool {
		v.Origin, v.OriginKnown, v.RuntimeAssistant = origin, known, true
		v.Launcher, v.Cwd = cmp.Or(v.Launcher, launcher), cmp.Or(v.Cwd, cwd)
		return true
	})
}

// runtimeDelivered records what a delivered message told the runtime: the instructions, and the opening unless nil.
// Nothing is written when sent, the record the message went out on, says so already.
func (s *stateFile) runtimeDelivered(id string, sent sessionState, p runtimePolicy, opening *record.OpeningRecord) {
	if !sent.takePolicy(p) && opening == nil {
		return
	}
	s.update(id, func(v *sessionState) bool {
		v.takePolicy(p)
		if opening != nil && v.Guest == nil && !v.Visitor {
			v.Opening = record.MergeOpening(v.Opening, opening)
		}
		return true
	})
}

// acceptInput records in one write what an input settles by going in: the stop before it, the rewind it went on from
// (rewound) and, when it is a held one, its place among them. Two writes would let a restart between them send it twice.
// An interrupt can be recorded before it takes the typing lock, so a stop newer than previousStopAt stays.
func (s *stateFile) acceptInput(id string, previousStopAt int64, rewound bool, held assistantwire.RewindHeldID) {
	s.update(id, func(v *sessionState) bool {
		stop := v.StopCauseAt == previousStopAt && (v.StopCause.UserStopped() || v.StopCause == proto.StopRestart)
		if stop {
			v.advanceStop(proto.StopUnknown, time.Now())
		}
		if rewound {
			v.RewindCuts = record.SettleCuts(v.RewindCuts, v.PendingRewindCut, v.PendingRewindReset)
			v.PendingRewindAnchor, v.PendingRewindCutUUID, v.PendingRewindReset, v.PendingRewindCut = "", "", false, nil
		}
		var wasHeld bool
		v.RewindHeld, wasHeld = record.DropHeld(v.RewindHeld, held)
		return stop || rewound || wasHeld
	})
}

// saveRewind records the rewind plan describes, from which the next input goes on, and the messages it took back.
func (s *stateFile) saveRewind(id, cwd string, plan transcript.RewindPlan, back []assistantwire.RewindHeld) {
	from, last, keep := plan.Cut()
	s.updateOrCreate(id, sessionState{Cwd: cwd}, func(v *sessionState) bool {
		v.Cwd = cmp.Or(v.Cwd, cwd)
		v.PendingRewindCutUUID, v.PendingRewindReset, v.PendingRewindAnchor = plan.TargetUUID(), plan.FirstMessage(), ""
		if !v.PendingRewindReset {
			v.PendingRewindAnchor = plan.AnchorUUID()
		}
		// An earlier rewind, with no message since: this one need not cover it.
		v.RewindCuts, v.PendingRewindCut = record.SettleCuts(v.RewindCuts, v.PendingRewindCut, false), nil
		if last != "" {
			v.PendingRewindCut = &assistantwire.RewindCut{From: from, Last: last, Keep: keep}
		}
		v.RewindHeld = record.Hold(v.RewindHeld, back, newUUID)
		return true
	})
}

// holdInputs keeps the messages that go in again after a rewind, behind any that still wait for that.
func (s *stateFile) holdInputs(id string, back []assistantwire.RewindHeld) {
	s.update(id, func(v *sessionState) bool {
		v.RewindHeld = record.Hold(v.RewindHeld, back, newUUID)
		return len(back) > 0
	})
}

// The held messages (sessionassistant.HeldRecords). A read waits for a write that is on its way to the hub.

func (s *stateFile) NextHeld(id string) (m assistantwire.RewindHeld, ok bool) {
	s.update(id, func(v *sessionState) (named bool) {
		v.RewindHeld, named = record.NameHeld(v.RewindHeld, newUUID)
		m, ok = record.NextHeld(v.RewindHeld)
		return named
	})
	if ok {
		m.Images = record.CloneSlice(m.Images)
	}
	return m, ok
}

func (s *stateFile) HeldMessages(id string) (held []assistantwire.RewindHeld) {
	s.update(id, func(v *sessionState) bool { held = record.CloneHeldMessages(v.RewindHeld); return false })
	return held
}

func (s *stateFile) FailedHeld(id string, message assistantwire.RewindHeldID, started time.Time, reason string, final bool) (over bool) {
	s.update(id, func(v *sessionState) (changed bool) {
		v.RewindHeld, changed, over = record.FailHeld(v.RewindHeld, message, started, time.Now(), reason, final)
		return changed
	})
	return over
}

func (s *stateFile) DropHeld(id string, message assistantwire.RewindHeldID) {
	s.update(id, func(v *sessionState) (dropped bool) {
		v.RewindHeld, dropped = record.DropHeld(v.RewindHeld, message)
		return dropped
	})
}

// stopped records cause and returns its version and the replaced cause; the version never moves backwards. The clock
// is read inside the write, after the lock wait, so an input queued while waiting lands before the stop version.
func (s *stateFile) stopped(id string, cause proto.StopCause) (at int64, was proto.StopCause) {
	s.update(id, func(v *sessionState) bool {
		was = v.StopCause
		at = v.advanceStop(cause, time.Now())
		return true
	})
	return at, was
}

// restoreStopCause puts cause back over the stop written at the version @at, unless the record moved on; the version
// still advances so the hub keeps the newer value. The clock is read after the match, inside the write.
func (s *stateFile) restoreStopCause(id string, cause, written proto.StopCause, at int64) {
	s.update(id, func(v *sessionState) bool {
		if v.StopCause != written || v.StopCauseAt != at {
			return false
		}
		v.advanceStop(cause, time.Now())
		return true
	})
}

// stopStamp returns only the stop cause, version and existence from the record lock.
func (s *stateFile) stopStamp(id string) (cause proto.StopCause, at int64, found bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	if !ok {
		return "", 0, false
	}
	return v.StopCause, v.StopCauseAt, true
}

// stopReadback is the hub's state.load answer for one stop session: only the id's existence, cause and version are
// retained for the duration of the call.
type stopReadback struct {
	id    string
	cause proto.StopCause
	at    int64
	found bool
}

func (r *stopReadback) UnmarshalJSON(data []byte) error {
	var loaded stateFile
	if err := json.Unmarshal(data, &loaded); err != nil {
		return err
	}
	if v, ok := loaded.Sessions[r.id]; ok {
		r.found = true
		r.cause = v.StopCause
		r.at = v.StopCauseAt
	}
	return nil
}

// linkSide records that id is a side chat of parent, creating the row only when it is missing. Existing side link,
// dispatch-readonly and boundary restrictions are combined only when they add something.
func (s *stateFile) linkSide(id, parent, cwd string, ro bool, bc *proto.BoundaryConstraints, at time.Time) {
	s.updateOrCreate(id, sessionState{Cwd: cwd, DispatchReadonly: ro, BoundaryConstraints: bc, StartedAt: at}, func(st *sessionState) bool {
		if st.SideOf == parent && (!ro || st.DispatchReadonly) &&
			(!bc.Active() || st.BoundaryConstraints.Equal(proto.MergeBoundaryConstraints(st.BoundaryConstraints, bc))) {
			return false
		}
		st.SideOf, st.DispatchReadonly, st.BoundaryConstraints =
			parent, st.DispatchReadonly || ro, proto.MergeBoundaryConstraints(st.BoundaryConstraints, bc)
		return true
	})
}

// promoteSide commits a side-chat promotion in one write: detach the parent and mark promoted; an assistant side also
// becomes a user-origin conversation. It never creates a missing row.
func (s *stateFile) promoteSide(id string, assistant bool) {
	s.update(id, func(st *sessionState) bool {
		st.SideOf, st.SidePromoted = "", true
		if assistant {
			st.Origin, st.OriginKnown = "user", true
		}
		return true
	})
}

// sideLinks returns the non-empty SideOf links by session id, or nil when there are none.
func (s *stateFile) sideLinks() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out map[string]string
	for id, v := range s.Sessions {
		if v.SideOf == "" {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[id] = v.SideOf
	}
	return out
}

// stopForRestart writes the planned Restart revision only when the row still has an unknown stop at the previous
// version and the same incarnation start. A newer explicit stop or generation change is not overwritten.
func (s *stateFile) stopForRestart(id string, started time.Time, previous, at int64) {
	s.update(id, func(v *sessionState) bool {
		if v.StopCause != proto.StopUnknown || v.StopCauseAt != previous || !v.StartedAt.Equal(started) {
			return false
		}
		v.StopCause, v.StopCauseAt = proto.StopRestart, at
		return true
	})
}

// replayRestart applies a restart receipt by its incarnation start (microseconds) and previous revision. It reports
// whether the row was actually written, so a missing/superseded row does not keep the receipt.
func (s *stateFile) replayRestart(id string, startedMicros, previous, at int64) bool {
	applied := false
	s.update(id, func(v *sessionState) bool {
		if v.StopCause != proto.StopUnknown || v.StopCauseAt != previous || v.StartedAt.UnixMicro() != startedMicros {
			return false
		}
		v.StopCause, v.StopCauseAt = proto.StopRestart, at
		applied = true
		return true
	})
	return applied
}

// clearContext clears the compaction marks of a same-id Clear Context success in one write. The start row kept the
// tasks, model pick and ultracode groups of the current row; groups still equal to the clear snapshot are the ones a
// new conversation would reset, so they are cleared here. Groups changed during the window (including a cancellation)
// stay. An all-empty row still writes once; a missing row writes nothing.
func (s *stateFile) clearContext(id string, before sessionState, identity *recordIdentity) {
	s.update(id, func(v *sessionState) bool {
		v.AutomaticCompacts, v.Compaction, v.IdleCompaction = nil, nil, nil
		v.AgyIdleUncompactable, v.AgyIdleCompacted = nil, nil
		record.NewRetryFieldSet(&v.Tasks, &v.TaskID, &v.WorkspaceID, &v.WorkspaceHost, &v.WorkspaceLabel,
			&v.PendingSwitch, &v.PendingModel).ResetUnchanged(retryGroupOf(*v, nil), retryGroupOf(before, identity))
		beforeUltracode := before.Ultracode
		if identity != nil {
			beforeUltracode = identity.ultracode
		}
		if v.Ultracode == beforeUltracode {
			v.Ultracode = nil
		}
		return true
	})
}
