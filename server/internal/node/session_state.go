package node

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/compaction/discussion"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

// stateFile remembers which sessions Persona started and with which launcher. It lives in the hub's Postgres:
// loaded with `state.load` when the node starts and written through with `state.put` events. A session in Sessions
// is Persona's (takesReport, close and decorate's StartedByPersona go by that): what the node only observes of the
// user's own sessions never goes in (ultracode.go keeps that in memory, #5510).
type stateFile struct {
	// persistMu orders each snapshot and Sessions mutation with its persist callback. Acquire it before mu and release
	// it only after persist returns; neither n.mu nor mu is held across persist. Node recovery/ultracode writers take
	// their recoveryPersistMu / ultracodeState.persistMu before this lock (releasing n.mu after their own snapshots),
	// and switchShare.drain releases switchShare.mu before adoptSwitch takes it.
	persistMu             sync.Mutex
	mu                    sync.Mutex
	Sessions              map[string]sessionState `json:"sessions"`
	olderStarts           map[string]bool
	startAliases          map[string]string
	provisionalGuestRooms map[string]string
	revokedGuests         map[string]revokedGuest
	revokedGuestRooms     map[string]revokedGuest
	// guestRooms indexes Sessions by non-empty GuestRoomID (room id -> session id) for hasGuestRoomID, which the session
	// list and the runtime host's events ask once per session: a scan of every record per call made those O(records x
	// sessions) under mu (#31687). Built by the first lookup; storeLocked and dropLocked set it to nil (rebuild) when a
	// write changes or removes a record's GuestRoomID, which only meeting rooms have.
	guestRooms   map[string]string
	pendingTaint nodekit.PendingTaintBook
	persist      func(id string, v sessionState)
	onDelete     func(id string)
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

	SegmentRetired bool `json:"segment_retired,omitempty"`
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
	TaskExecution     bool   `json:"task_execution,omitempty"`      // the last Assistant input used strict scheduled execution
	RuntimeAssistant  bool   `json:"runtime_assistant,omitempty"`   // the node started or addressed it as an assistant conversation
	Origin            string `json:"origin,omitempty"`              // manager-recorded conversation source, for model-call authorization
	OriginKnown       bool   `json:"origin_known,omitempty"`        // manager explicitly decided origin; false on pre-upgrade records
	ConfigDir         string `json:"config_dir,omitempty"`
	Cwd               string `json:"cwd"`
	// MCPPolicy is the third-party MCP exposure this Agent started with. Nil on a row written before the policy keeps
	// the legacy inheritance behavior on resume; a non-nil policy is retained across restarts and launcher switches.
	MCPPolicy      *agentMCPPolicy `json:"mcp_policy,omitempty"`
	TaskID         string          `json:"task_id,omitempty"`
	WorkspaceID    string          `json:"workspace_id,omitempty"`
	WorkspaceHost  string          `json:"workspace_host,omitempty"`
	WorkspaceLabel string          `json:"workspace_label,omitempty"`
	IsMain         bool            `json:"is_main,omitempty"`
	// IsLeader attests the conversation is a current direction lead (assistant.leaders) as the
	// manager decides, symmetric with IsMain. It gates the manager's idle/turn-end compaction
	// state on the node; a request that merely carries an idle_compaction policy cannot set it.
	IsLeader                bool                          `json:"is_leader,omitempty"`
	SupervisionInstructions string                        `json:"supervision_instructions,omitempty"`
	SupervisionRole         assistantwire.SupervisionRole `json:"supervision_role,omitempty"`
	StyleInstructions       string                        `json:"style_instructions,omitempty"` // the tone card it runs with; never a guest's
	StartedAt               time.Time                     `json:"started_at"`
	ExternalResume          bool                          `json:"external_resume,omitempty"`
	LaunchTranscript        string                        `json:"launch_transcript,omitempty"`
	StopCause               proto.StopCause               `json:"stop_cause,omitempty"`
	StopCauseAt             int64                         `json:"stop_cause_at,omitempty"`

	// OrcaTerminal records the original terminal receipt for a Persona-opened Agent tab.
	OrcaTerminal *orcaTerminalOwner `json:"orca_terminal,omitempty"`
	// OrcaBackendWorkspace is restored from the node's durable backend session index.
	OrcaBackendWorkspace bool `json:"-"`
	// RanAt: when a node last saw the Agent run (unix seconds, written at most every ranAtEvery). A session whose agent
	// ran until shortly before this node started and is gone now was stopped by the restart (interrupted.go, #11441).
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
	// (modelExecution.MainCompactWindow), kept like IsMain (the hub's copy keeps neither, so until the node restarts) for
	// a start that carries no execution: a manual compaction with no process running (assistant_compact.go).
	MainCompactWindow int `json:"main_compact_window,omitempty"`
	// AppMode / AppEffort: the permission mode and effort set on an assistant conversation (modes.go). AppMode
	// also retains a terminal Codex start constraint and an agy start's permission mode for later resumes and restarts.
	// They win over what its transcript recorded and outlive the node: an old "default" there no longer locks it in.
	// AppModeExplicit distinguishes a deliberate per-conversation mode from a legacy/default value; on Claude Code only
	// an explicit one outranks the manager's current default, while other agents always retain their legacy AppMode
	// precedence.
	// PlanThen: the mode this session, started in plan mode, goes on in once its plan is approved (planthen.go).
	PlanThen         string `json:"plan_then,omitempty"`
	DispatchReadonly bool   `json:"dispatch_readonly,omitempty"` // hub-resolved readonly capability; survives resume/switch
	AppMode          string `json:"app_mode,omitempty"`
	AppModeExplicit  bool   `json:"app_mode_explicit,omitempty"`
	AppModeAt        int64  `json:"app_mode_at,omitempty"`
	AutoDegraded     bool   `json:"auto_degraded,omitempty"`
	AppEffort        string `json:"app_effort,omitempty"`
	// DesktopImportPlan requires a plan-mode transcript before a pending Claude Desktop import.
	DesktopImportPlan bool `json:"desktop_import_plan,omitempty"`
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
	AutomaticCompacts []automaticCompact `json:"automatic_compacts"`
	// RecoveryPending survives restarts until an input carrying this checkpoint is delivered.
	RecoveryPending     string                       `json:"recovery_pending,omitempty"`
	RecoveryHookPending bool                         `json:"recovery_hook_pending,omitempty"`
	DiscussionLedger    string                       `json:"discussion_ledger,omitempty"`
	CompactProfile      compaction.CompactionProfile `json:"compact_profile,omitzero"`
	CompactInstructions string                       `json:"compact_instructions,omitempty"`
	// IdleCompaction is the main chat's user-idle clock and unattended compaction latch.
	IdleCompaction *idleCompactionState `json:"idle_compaction,omitempty"`
	// AgyIdleUncompactable marks an Antigravity session whose idle auto-compaction hit a permanent unreadable/missing
	// session error, so node restarts do not re-trigger fruitless compactions until the session advances or drops below
	// its token threshold.
	AgyIdleUncompactable *agyIdleUncompactableState `json:"agy_idle_uncompactable,omitempty"`
	// AgyIdleCompacted records the last row timestamp at which idle auto-compaction already succeeded, so node
	// restarts do not immediately re-compact stale sessions whose reported context_tokens stay above threshold.
	AgyIdleCompacted *agyIdleCompactedState `json:"agy_idle_compacted,omitempty"`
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
	// record so a node restart neither loses it nor carries it out without the message. Written by setPendingSwitch,
	// which never makes a record; cleared by the start that carries it out (which writes a new record).
	PendingSwitch *proto.PendingSwitch `json:"pending_switch,omitempty"`
	PendingModel  *queuedModel         `json:"pending_model,omitempty"`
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
	PendingHandoff *pendingHandoff `json:"pending_handoff,omitempty"`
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
	PendingRewindAnchor  string              `json:"pending_rewind_anchor,omitempty"`
	PendingRewindCutUUID string              `json:"pending_rewind_cut_uuid,omitempty"`
	PendingRewindReset   bool                `json:"pending_rewind_reset,omitempty"`
	ContentTaint         *proto.ContentTaint `json:"content_taint,omitzero"`
	contentTaintCleared  bool                `json:"-"`
}

func newState() *stateFile { return &stateFile{Sessions: map[string]sessionState{}} }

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
			if sk := specificGuestKind(rev.kind, v.GuestKind); sk != "" && rev.kind != sk {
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
				effKind := cmp.Or(specificGuestKind(prevRoom.kind, rev.kind, v.GuestKind), guestMeeting)
				s.revokedGuestRooms[rid] = revokedGuest{kind: effKind, cwd: cmp.Or(prevRoom.cwd, rev.cwd, strings.TrimSpace(v.Cwd))}
			}
			continue
		}
		if cur, ok := s.Sessions[id]; !ok {
			if len(v.SegmentInputs) > 0 {
				v.SegmentInputs = assistant.Merge(nil, v.SegmentInputs)
			}
			if v.Guest != nil && len(v.Guest) == 0 {
				revRoomID := cmp.Or(strings.TrimSpace(v.RevokedGuestRoomID), strings.TrimSpace(v.GuestRoomID))
				effKind := specificGuestKind(v.GuestKind)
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
					s.revokedGuestRooms[revRoomID] = revokedGuest{kind: cmp.Or(specificGuestKind(prevRoom.kind, effKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, strings.TrimSpace(v.Cwd))}
				}
			}
			if s.pendingTaint.Reconcile(id, &v.ContentTaint, &v.contentTaintCleared) {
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
				cur.SegmentInputs = assistant.Merge(v.SegmentInputs, cur.SegmentInputs)
			}
			if cur.LaunchTranscript == "" {
				cur.LaunchTranscript = v.LaunchTranscript
			}
			if cur.TodoCreationID == "" {
				cur.TodoCreationID = v.TodoCreationID
			}
			cur.DispatchReadonly = cur.DispatchReadonly || v.DispatchReadonly
			if v.RuntimeAssistant && cur.Pane == "" {
				cur.RuntimeAssistant = true
			}
			if v.Guest != nil && len(v.Guest) == 0 {
				revRoomID := cmp.Or(strings.TrimSpace(cur.RevokedGuestRoomID), strings.TrimSpace(v.RevokedGuestRoomID), strings.TrimSpace(cur.GuestRoomID), strings.TrimSpace(v.GuestRoomID))
				effKind := specificGuestKind(cur.GuestKind, v.GuestKind)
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
					s.revokedGuestRooms[revRoomID] = revokedGuest{kind: cmp.Or(specificGuestKind(prevRoom.kind, effKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, effCwd)}
				}
			} else {
				if cur.Guest == nil && v.Guest != nil {
					cur.Guest = slices.Clone(v.Guest)
				}
				cur.GuestKind = cmp.Or(specificGuestKind(cur.GuestKind, v.GuestKind), cur.GuestKind, v.GuestKind)
				cur.GuestRoomID = cmp.Or(cur.GuestRoomID, v.GuestRoomID)
				cur.RevokedGuestRoomID = cmp.Or(cur.RevokedGuestRoomID, v.RevokedGuestRoomID)
			}
			cur.RemoteAgent = cur.RemoteAgent || v.RemoteAgent
			if s.pendingTaint.Reconcile(id, &cur.ContentTaint, &cur.contentTaintCleared) {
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

func (v *sessionState) keepLaunchMetadata(previous sessionState) {
	if !v.CompactProfile.Known() {
		v.CompactProfile, v.CompactInstructions = previous.CompactProfile, previous.CompactInstructions
	}
	v.Cwd = cmp.Or(v.Cwd, previous.Cwd)
	v.Launcher = cmp.Or(v.Launcher, previous.Launcher)
	v.InheritedTitle = cmp.Or(v.InheritedTitle, previous.InheritedTitle)
	if v.StartedAt.IsZero() {
		v.StartedAt = previous.StartedAt
	}
	if v.MCPPolicy == nil {
		v.MCPPolicy = cloneAgentMCPPolicy(previous.MCPPolicy)
	}
	if !v.contentTaintCleared {
		v.ContentTaint = proto.MergeContentTaint(v.ContentTaint, previous.ContentTaint)
	}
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
	} else if clear {
		v.ContentTaint, v.contentTaintCleared = nil, true
	}
	s.storeLocked(id, v)
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		persist(id, v)
	}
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
	return *v.Ultracode, true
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
	s.storeLocked(id, v)
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		persist(id, v)
	}
	return true
}

// setPendingSwitch changes the pending launcher switch of a session Persona started (nil: none) and nothing else of its
// record, under the lock, as setUltracode does; false when the session has no record (not Persona's, or not loaded
// yet): nothing is written for it.
func (s *stateFile) setPendingSwitch(id string, ps *proto.PendingSwitch) bool {
	return s.update(id, func(v *sessionState) bool {
		if v.PendingSwitch == nil && ps == nil {
			return false
		}
		if ps != nil {
			c := *ps
			ps = &c
			v.PendingModel = nil
		}
		v.PendingSwitch = ps
		return true
	})
}

// setQueuedModel writes the queue and clears a launcher pick in the same record update.
func (s *stateFile) setQueuedModel(id string, model *queuedModel) bool {
	return s.update(id, func(v *sessionState) bool {
		if v.PendingModel == model {
			return false
		}
		v.PendingModel = model
		if model != nil && model.Error == "" {
			v.PendingSwitch = nil
		}
		return true
	})
}

// restoreLaunch puts back what a start that failed to carry out a launcher switch wrote over (start writes a whole new
// record before the agent is up): the launcher, model, directory (and whose start it is), start time and plan mode of
// prev, the record as it was, with the rest as it is now (an ultracode observation made since stays), and no pending
// switch: a failed switch is dropped (launcher_switch.go). launcher is the one to put back when there was no record
// before (the start made one).
func (s *stateFile) restoreLaunch(id string, prev sessionState, had bool, launcher string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.Sessions[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	if had {
		prev.keepLaunchMetadata(v)
		v.Launcher, v.Model, v.ModelFingerprint, v.ModelEffort = prev.Launcher, prev.Model, prev.ModelFingerprint, prev.ModelEffort
		v.Cwd, v.StartedAt, v.PlanThen, v.EngineRuntime = prev.Cwd, prev.StartedAt, prev.PlanThen, prev.EngineRuntime
		v.DispatchReadonly = v.DispatchReadonly || prev.DispatchReadonly
		v.MCPPolicy = cloneAgentMCPPolicy(prev.MCPPolicy)
	} else {
		v.Launcher, v.Model, v.ModelFingerprint = launcher, "", ""
	}
	v.PendingSwitch = nil
	s.storeLocked(id, v)
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		persist(id, v)
	}
}

// adoptSwitch takes v, what a launcher switch carried out on another Node wrote of session id (switch_share.go), and
// writes it through this Node's hub: the fields the switch owns (launcher, model, directory and the engine runtime whose
// start it is, start time, plan mode, pane, pending switch, the conversation's earlier stretches and a handoff waiting
// for the next message) over this Node's record, the rest of it as this Node has it (an ultracode observation the new
// claude's hooks made on this connection); v whole when there is no record.
func (s *stateFile) adoptSwitch(id string, v sessionState) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	if _, revoked := s.revokedGuests[id]; revoked {
		s.mu.Unlock()
		return
	}
	if cur, ok := s.Sessions[id]; ok {
		v.keepLaunchMetadata(cur)
		cur.ModelSource = v.ModelSource
		cur.Launcher, cur.Model, cur.ModelFingerprint, cur.ModelEffort = v.Launcher, v.Model, v.ModelFingerprint, v.ModelEffort
		cur.Cwd, cur.StartedAt, cur.PlanThen, cur.Pane, cur.PendingSwitch = v.Cwd, v.StartedAt, v.PlanThen, v.Pane, v.PendingSwitch
		cur.DispatchReadonly = cur.DispatchReadonly || v.DispatchReadonly
		cur.PendingModel = v.PendingModel
		cur.EngineHistory, cur.PendingHandoff = v.EngineHistory, v.PendingHandoff // a switch to another engine (engine_switch.go)
		cur.MCPPolicy = cloneAgentMCPPolicy(v.MCPPolicy)
		cur.EngineRuntime = v.EngineRuntime
		cur.RemoteAgent = cur.RemoteAgent || v.RemoteAgent
		if len(v.SegmentInputs) > 0 {
			cur.SegmentInputs = assistant.Merge(cur.SegmentInputs, v.SegmentInputs)
		}
		if v.ContentTaint.Active() {
			cur.ContentTaint, cur.contentTaintCleared = proto.MergeContentTaint(cur.ContentTaint, v.ContentTaint), false
		}
		v = cur
	}
	s.storeLocked(id, v)
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		persist(id, v)
	}
}

// update changes session id's record with change under the lock and writes it through when change says it changed;
// false when the session has no record: nothing is written for it.
func (s *stateFile) update(id string, change func(v *sessionState) bool) bool {
	return s.change(id, nil, change)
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
	s.storeLocked(id, v)
	return v, s.persist, true
}

// putBack puts session id's record back as it was (prev) before a start that did not come up wrote over it: a switch
// to the other engine resuming the conversation's earlier session (engine_switch.go). Without a record before (had
// false), the one the start made keeps no history and no switch: it names nothing the list would leave out.
func (s *stateFile) putBack(id string, prev sessionState, had bool) {
	if had {
		s.put(id, prev)
		return
	}
	s.update(id, func(v *sessionState) bool {
		if v.EngineHistory == nil && v.PendingSwitch == nil {
			return false
		}
		v.EngineHistory, v.PendingSwitch = nil, nil
		return true
	})
}

// setEngineHistory sets the conversation's earlier stretches on session id's record (nil: none), when it has one.
func (s *stateFile) setEngineHistory(id string, legs []proto.EngineLeg) {
	s.update(id, func(v *sessionState) bool {
		if proto.SameEngineHistory(v.EngineHistory, legs) {
			return false
		}
		v.EngineHistory = slices.Clone(legs)
		return true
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
		out[id] = v.EngineHistory
	}
	return out
}

func (s *stateFile) get(id string) (sessionState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	return v, ok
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
	var foundID string
	var found sessionState
	for id, v := range s.Sessions {
		if v.StartOpID != opID {
			continue
		}
		if foundID == "" || id < foundID {
			foundID, found = id, v
		}
	}
	return foundID, found, foundID != ""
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
		return s.Sessions[id], true
	}
	for _, rid := range s.provisionalGuestRooms {
		if rid == roomID {
			return sessionState{GuestKind: guestMeeting, GuestRoomID: roomID}, true
		}
	}
	if rev, ok := s.revokedGuestRooms[roomID]; ok {
		return sessionState{Guest: []string{}, GuestKind: cmp.Or(rev.kind, guestMeeting), Cwd: rev.cwd, GuestRoomID: roomID}, true
	}
	return sessionState{}, false
}

// storeLocked writes v as session id's record (mu held), keeping guestRooms right.
func (s *stateFile) storeLocked(id string, v sessionState) {
	if s.Sessions[id].GuestRoomID != v.GuestRoomID {
		s.guestRooms = nil
	}
	if !v.contentTaintCleared {
		s.pendingTaint.Reconcile(id, &v.ContentTaint, &v.contentTaintCleared)
	}
	s.Sessions[id] = v
}

// dropLocked removes session id's record (mu held), keeping guestRooms right.
func (s *stateFile) dropLocked(id string) {
	if s.Sessions[id].GuestRoomID != "" {
		s.guestRooms = nil
	}
	delete(s.Sessions, id)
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
	var foundID string
	var found sessionState
	for id, v := range s.Sessions {
		if v.GuestRoomID != roomID || len(v.Guest) == 0 {
			continue
		}
		if foundID == "" || id < foundID {
			foundID, found = id, v
		}
	}
	return foundID, found, foundID != ""
}

// panes returns the remembered pane of every session (herdr pane ids are not reused while the server lives).
func (s *stateFile) panes() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for id, v := range s.Sessions {
		if v.Pane != "" {
			out[v.Pane] = id
		}
	}
	return out
}

func (s *stateFile) setPane(id, pane string) {
	s.update(id, func(v *sessionState) bool {
		if v.Pane == pane {
			return false
		}
		v.Pane, v.ReclaimedHerdr = pane, false
		v.OrcaTerminal = nil
		return true
	})
}

// forgetPane takes pane off every record that names it (Node.forgetPane).
func (s *stateFile) forgetPane(pane string) {
	s.mu.Lock()
	var ids []string
	for id, v := range s.Sessions {
		if v.Pane == pane {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.update(id, func(v *sessionState) bool {
			if v.Pane != pane {
				return false // bound to another pane since
			}
			v.Pane = ""
			v.OrcaTerminal = nil
			return true
		})
	}
}

// put reports only whether its persistence callback was invoked, not whether the
// one-way notification reached durable storage.
func (s *stateFile) put(id string, v sessionState) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	if _, revoked := s.revokedGuests[id]; revoked {
		s.mu.Unlock()
		return false
	}
	if !v.contentTaintCleared {
		s.pendingTaint.Reconcile(id, &v.ContentTaint, &v.contentTaintCleared)
	}
	if old, ok := s.Sessions[id]; ok {
		if old.contentTaintCleared && !v.ContentTaint.Active() {
			v.contentTaintCleared = true
		}
		v.keepLaunchMetadata(old)
		v.ExternalResume = old.ExternalResume
		if old.LaunchTranscript != "" {
			v.LaunchTranscript = old.LaunchTranscript
		}
		v.SegmentRetired = old.SegmentRetired
		v.RetiredAtEpoch = max(v.RetiredAtEpoch, old.RetiredAtEpoch)
		v.MinSegmentEpoch = max(v.MinSegmentEpoch, old.MinSegmentEpoch)
		if old.SegmentOperation != "" {
			v.SegmentOperation = old.SegmentOperation
		}
		if len(old.SegmentInputs) > 0 {
			v.SegmentInputs = old.SegmentInputs
		} else if len(v.SegmentInputs) > 0 {
			v.SegmentInputs = assistant.Merge(nil, v.SegmentInputs)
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
		if old.TodoCreationID != "" {
			v.TodoCreationID = old.TodoCreationID
		}
		// A send can save its metadata after an interrupt recorded a newer Stop.
		if v.StopCauseAt < old.StopCauseAt {
			v.StopCause, v.StopCauseAt = old.StopCause, old.StopCauseAt
		}
		if v.RanAt == 0 {
			v.RanAt = old.RanAt // owned by recordRunning
		}
		if v.StartOpID == "" && old.StartOpID != "" {
			v.StartOpID = old.StartOpID
		}
		if old.RemoteAgent {
			v.RemoteAgent = true // latch-only security posture: never cleared by later writes
		}
		if old.RuntimeAssistant && v.Pane == "" {
			v.RuntimeAssistant = true // latch-only runtime assistant identity unless replaced by a terminal pane
		}
		if old.Guest != nil {
			v.Guest = slices.Clone(old.Guest) // latch-only security posture: never cleared or altered by later writes
		}
		if k := specificGuestKind(old.GuestKind, v.GuestKind); k != "" {
			v.GuestKind = k
		} else if old.GuestKind != "" {
			v.GuestKind = old.GuestKind
		}
		if old.GuestWebRead != nil {
			wr := *old.GuestWebRead
			v.GuestWebRead = &wr
		}
		if old.GuestRoomID != "" {
			v.GuestRoomID = old.GuestRoomID
		}
		if old.RevokedGuestRoomID != "" {
			v.RevokedGuestRoomID = old.RevokedGuestRoomID
		}
	} else if len(v.SegmentInputs) > 0 {
		v.SegmentInputs = assistant.Merge(nil, v.SegmentInputs)
	}
	s.indexStartAlias(id, v.LaunchTranscript)
	s.storeLocked(id, v)
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		persist(id, v)
		return true
	}
	return false
}

// setProvisionalGuestRoom remembers runtime session id -> deterministic room id in memory only during an in-flight
// guest session.start (before post-start verification promotes it into persisted GuestRoomID).
func (s *stateFile) setProvisionalGuestRoom(id, roomID string) {
	if s == nil || id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if roomID == "" {
		delete(s.provisionalGuestRooms, id)
		return
	}
	if _, revoked := s.revokedGuests[id]; revoked {
		return
	}
	if s.provisionalGuestRooms == nil {
		s.provisionalGuestRooms = map[string]string{}
	}
	s.provisionalGuestRooms[id] = roomID
}

func (s *stateFile) provisionalGuestRoom(id string) string {
	if s == nil || id == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.provisionalGuestRooms[id]
}

// revokeGuest permanently revokes guest session id in memory and persists a fail-closed empty-tools record
// when persisted guest state existed, preventing aborted/escalated/deleted guest sessions from losing isolation.
func (s *stateFile) revokeGuest(id, kind string) {
	s.revokeGuestWithCwd(id, kind, "")
}

func (s *stateFile) revokeGuestWithCwd(id, kind, cwd string) {
	if s == nil || id == "" {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	old := s.Sessions[id]
	prevRev := s.revokedGuests[id]
	roomID := cmp.Or(strings.TrimSpace(old.GuestRoomID), strings.TrimSpace(s.provisionalGuestRooms[id]))
	s.dropLocked(id)
	delete(s.provisionalGuestRooms, id)
	effectiveKind := specificGuestKind(kind, old.GuestKind, prevRev.kind)
	tombstoneKind := cmp.Or(effectiveKind, "revoked")
	effectiveCwd := cmp.Or(strings.TrimSpace(cwd), strings.TrimSpace(old.Cwd), strings.TrimSpace(prevRev.cwd))
	if s.revokedGuests == nil {
		s.revokedGuests = map[string]revokedGuest{}
	}
	s.revokedGuests[id] = revokedGuest{kind: tombstoneKind, cwd: effectiveCwd}
	if roomID != "" {
		if s.revokedGuestRooms == nil {
			s.revokedGuestRooms = map[string]revokedGuest{}
		}
		prevRoom := s.revokedGuestRooms[roomID]
		s.revokedGuestRooms[roomID] = revokedGuest{kind: cmp.Or(specificGuestKind(prevRoom.kind, effectiveKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, effectiveCwd)}
	}
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		old.Guest = []string{}
		old.GuestKind = tombstoneKind
		old.GuestRoomID = ""
		old.RevokedGuestRoomID = cmp.Or(roomID, strings.TrimSpace(old.RevokedGuestRoomID))
		if old.Cwd == "" && effectiveCwd != "" {
			old.Cwd = effectiveCwd
		}
		if old.StartedAt.IsZero() {
			old.StartedAt = time.Now().UTC()
		}
		persist(id, old)
	}
}

// delete removes session id from in-memory state (used when permanently deleting or aborting a guest meeting room).
// When the session carried any guest state (Guest, GuestKind, or GuestRoomID), it is recorded as revoked in memory
// and persisted with empty tools and a non-empty tombstone kind so subsequent RPCs and restarts stay fail-closed.
func (s *stateFile) delete(id string) {
	if s == nil || id == "" {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	old, had := s.Sessions[id]
	prevRev := s.revokedGuests[id]
	roomID := cmp.Or(strings.TrimSpace(old.GuestRoomID), strings.TrimSpace(s.provisionalGuestRooms[id]))
	s.dropLocked(id)
	delete(s.provisionalGuestRooms, id)
	wasGuest := (had && (old.Guest != nil || old.GuestKind != "" || old.GuestRoomID != "")) || roomID != ""
	effKind := specificGuestKind(old.GuestKind, prevRev.kind)
	tombstoneKind := cmp.Or(effKind, "revoked")
	effectiveCwd := cmp.Or(strings.TrimSpace(old.Cwd), strings.TrimSpace(prevRev.cwd))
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
			s.revokedGuestRooms[roomID] = revokedGuest{kind: cmp.Or(specificGuestKind(prevRoom.kind, effKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, effectiveCwd)}
		}
	}
	persist, onDelete := s.persist, s.onDelete
	s.mu.Unlock()
	if wasGuest && persist != nil {
		old.Guest, old.GuestKind, old.GuestRoomID = []string{}, tombstoneKind, ""
		old.RevokedGuestRoomID = cmp.Or(roomID, strings.TrimSpace(old.RevokedGuestRoomID))
		if old.Cwd == "" && effectiveCwd != "" {
			old.Cwd = effectiveCwd
		}
		persist(id, old)
	} else if !wasGuest && onDelete != nil {
		onDelete(id)
	}
}

// specificGuestKind returns the first trimmed non-empty guest kind that is not the generic "revoked" fallback.
func specificGuestKind(kinds ...string) string {
	for _, k := range kinds {
		k = strings.TrimSpace(k)
		if k != "" && k != "revoked" {
			return k
		}
	}
	return ""
}
