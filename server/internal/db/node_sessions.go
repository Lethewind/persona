package db

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/proto"
)

const maxNodeSegmentInputs = 64

func normalizeSegmentInputs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	var out []string
	for _, id := range ids {
		if id == "" || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
	}
	if len(out) > maxNodeSegmentInputs {
		out = out[len(out)-maxNodeSegmentInputs:]
	}
	return out
}

// ---- node sessions ----

// NodeSession is what a node remembers about a session it started (see internal/node).
// Nodes of #3782 also wrote ultracode observations of sessions the user started, as
// rows without a launcher or directory; newer nodes ignore those rows when loading
// and write no rows for sessions they did not start (#5510).
type NodeSession struct {
	CodexGoalPause   json.RawMessage `json:"codex_goal_pause,omitempty"`
	ModelSource      json.RawMessage `json:"model_source,omitempty"`
	CreationID       string          `json:"creation_id,omitempty"`
	TodoCreationID   string          `json:"todo_creation_id,omitempty"`
	Incarnation      string          `json:"incarnation,omitempty"`
	Model            string          `json:"model,omitempty"`
	ModelFingerprint string          `json:"model_fingerprint,omitempty"`
	ModelEffort      string          `json:"model_effort,omitempty"`
	InheritedTitle   string          `json:"inherited_title,omitempty"`
	// SideOf and SidePromoted keep side membership and explicit promotion across node restarts.
	SideOf         string          `json:"side_of,omitempty"`
	SidePromoted   bool            `json:"side_promoted,omitempty"`
	Origin         string          `json:"origin,omitempty"`       // manager-recorded conversation source, for model-call authorization
	OriginKnown    bool            `json:"origin_known,omitempty"` // explicit manager decision; false on pre-upgrade records
	ConfigDir      string          `json:"config_dir,omitempty"`   // the assistant's explicit Claude profile
	Pane           string          `json:"pane,omitempty"`
	OrcaTerminal   json.RawMessage `json:"orca_terminal,omitempty"`
	Launcher       string          `json:"launcher"`
	Cwd            string          `json:"cwd"`
	StartedAt      time.Time       `json:"started_at"`
	ExternalResume bool            `json:"external_resume,omitempty"`
	// startUnknownOverride is private to the state writer: MergeNodeSession sets it so PutNodeSession can keep
	// started_at_unknown for a coalesced legacy observation whose newer complete state no longer carries the
	// UltracodeProcess that normally signals an unknown start. It is never read from JSON.
	startUnknownOverride *bool
	LaunchTranscript     string          `json:"launch_transcript,omitempty"`
	StopCause            proto.StopCause `json:"stop_cause,omitempty"`
	StopCauseAt          int64           `json:"stop_cause_at,omitempty"`
	ReclaimedHerdr       bool            `json:"reclaimed_herdr,omitempty"`
	RanAt                int64           `json:"ran_at,omitempty"` // the node's last sighting of it running (node interrupted.go)
	Tasks                []string        `json:"tasks,omitempty"`  // an assistant conversation's running background tasks
	// The permission mode / effort on an assistant conversation (node/modes.go); kept with the model.
	// AppModeExplicit says the mode was a deliberate conversation choice rather than a legacy/default value.
	AppMode         string `json:"app_mode,omitempty"`
	AppModeExplicit bool   `json:"app_mode_explicit,omitempty"`
	AppModeAt       int64  `json:"app_mode_at,omitempty"`
	AppEffort       string `json:"app_effort,omitempty"`
	// Requested initial Codex App settings still awaiting desktop readback before first-message delivery.
	DesktopPendingModel  string `json:"desktop_pending_model,omitempty"`
	DesktopPendingEffort string `json:"desktop_pending_effort,omitempty"`
	DesktopSeedRetry     *bool  `json:"desktop_seed_retry,omitempty"`
	// Opaque node-owned process observation, not a preference for later starts.
	UltracodeProcess json.RawMessage `json:"ultracode_process,omitempty"`
	// Guest and GuestKind: a guest conversation's tools and kind (node/assistant_guest.go), kept with the model: every
	// process it runs in, a resume after the node started again too, has only those, and a meeting's room none of
	// the owner's Claude Code setup.
	Guest              []string `json:"guest"`
	GuestKind          string   `json:"guest_kind,omitempty"`
	GuestRoomID        string   `json:"guest_room_id,omitempty"`
	RevokedGuestRoomID string   `json:"revoked_guest_room_id,omitempty"`
	// PendingSwitch: a switch to another launcher waiting for the next message (node/sessionexec/switchflow/launcher.go), opaque here
	// like UltracodeProcess, kept with the model so a node restart neither loses it nor carries it out by itself.
	PendingSwitch json.RawMessage `json:"pending_switch,omitempty"`
	// MCPPolicy is the node-owned third-party MCP exposure this Agent started with. It is opaque here like
	// PendingSwitch: an absent value on an older row means legacy inheritance when the node resumes it.
	MCPPolicy json.RawMessage `json:"mcp_policy,omitempty"`
	// PendingModel is the node-owned in-place model queue, including any terminal failure.
	PendingModel json.RawMessage `json:"pending_model,omitempty"`
	// EngineHistory: the conversation's earlier stretches this session continues after a switch between Claude Code
	// and Codex (node/sessionexec/switchflow/move.go), opaque here like PendingSwitch, kept with the model so the session list leaves
	// those sessions out after a node restart too.
	EngineHistory json.RawMessage `json:"engine_history,omitempty"`
	// PendingHandoff: a switch's handoff that waits for the next message to the session (its first one was held back
	// by a dialog, node/sessionexec/switchflow/move.go), opaque here like EngineHistory, kept so a node restart does not lose it.
	PendingHandoff json.RawMessage `json:"pending_handoff,omitempty"`
	// ModelRecovery: the node's own model recovery has the conversation on another model or its chain was exhausted
	// (#7824). Opaque here like PendingSwitch; node-owned state, never a configured-model change.
	ModelRecovery json.RawMessage `json:"model_recovery,omitempty"`
	// IdleCompaction is the main chat's user-idle clock, actual context and attempt latch, owned by the node.
	IdleCompaction json.RawMessage `json:"idle_compaction,omitempty"`
	// AutomaticCompacts is node-owned request/boundary provenance, opaque across state.put and state.load.
	AutomaticCompacts json.RawMessage `json:"automatic_compacts,omitempty"`
	// AgyIdleUncompactable marks an Antigravity session whose idle auto-compaction hit a permanent unreadable/missing
	// session error, owned by the node so restarts do not re-trigger fruitless compactions until activity or reset.
	AgyIdleUncompactable json.RawMessage `json:"agy_idle_uncompactable,omitempty"`
	// AgyIdleCompacted records the last row timestamp at which idle auto-compaction succeeded, so restarts do not
	// re-compact stale sessions whose reported context_tokens stay above threshold.
	AgyIdleCompacted json.RawMessage `json:"agy_idle_compacted,omitempty"`
	// Explicit subagent provenance recorded on session.start, kept across restarts so decoration restores it.
	IsSubagent      bool   `json:"is_subagent,omitempty"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	ParentMachineID string `json:"parent_machine_id,omitempty"`
	SubagentOrigin  string `json:"subagent_origin,omitempty"`
	// FollowsSetting: a leader/supervisor conversation follows the main chat model setting (node/sessionexec/record).
	FollowsSetting bool `json:"follows_setting,omitempty"`
	// An empty assistant start has not delivered its first message or runtime instructions.
	AwaitingFirstMessage bool `json:"awaiting_first_message,omitempty"`
	// FreshFork: a branch (node/fork.go) nothing has started yet, which its first message starts; kept across a node
	// restart so the branch is not taken for a stopped Agent (#23004).
	FreshFork bool `json:"fresh_fork,omitempty"`
	// EngineRuntime: the engine runtime (Paseo, Cindy) whose start wrote the record (node/sessionexec/record), kept with
	// the model: after a node restart too, an extension's resume of such an Agent its computer no longer lists is
	// checked against the record's directory (#10941).
	EngineRuntime string `json:"engine_runtime,omitempty"`
	// StartOpID is the X-Persona-Op-Id that started this session, persisted so reconnect reconciliation after a
	// mid-flight disconnect or node restart can prove the start already ran (#10674).
	StartOpID string `json:"start_op_id,omitempty"`
	// RemoteAgent latches true once a session belongs to a remote assistant runtime (node/sessionexec/record).
	RemoteAgent bool `json:"remote_agent,omitempty"`
	// RuntimeAssistant records a node-owned assistant conversation even when its working directory is a project.
	RuntimeAssistant bool `json:"runtime_assistant,omitempty"`
	// SegmentOperation is the immutable receipt for the operation that allocated this empty segment.
	SegmentOperation string `json:"segment_operation,omitempty"`
	// SegmentInputs holds bounded accepted logical client_msg_id receipts for assistant.segment.input reconciliation.
	SegmentInputs []string `json:"segment_inputs,omitempty"`
	// SegmentRetired marks a physical segment retired by a logical switch so it stops accepting new turns or idle recovery.
	SegmentRetired bool `json:"segment_retired,omitempty"`
	// Older nodes omit the opaque discussion ledger. Preserve it on their writes.
	DiscussionLedger string `json:"discussion_ledger,omitempty"`
	// RecoveryPending / RecoveryHookPending: the compaction checkpoint whose recovery block the conversation's next
	// input still has to carry (node/sessionexec/record), node-owned. Every put carries the node's whole record, so the
	// newest wins and an empty one clears it; kept so a node restart before that input does not drop it (#24652).
	CompactProfile      string `json:"compact_profile,omitempty"`
	CompactInstructions string `json:"compact_instructions,omitempty"`
	RecoveryPending     string `json:"recovery_pending,omitempty"`
	RecoveryHookPending bool   `json:"recovery_hook_pending,omitempty"`
	// ContentTaint records active external content taint provenance persisted across state.put / state.load.
	ContentTaint *proto.ContentTaint `json:"content_taint,omitzero"`
	// BoundaryConstraints holds enforceable structured task boundary constraints persisted across state.put / state.load.
	BoundaryConstraints *proto.BoundaryConstraints `json:"boundary_constraints,omitempty"`
	// SessionProfile, SystemPrompt, and RouterPreassignedID keep manager-attested router isolation,
	// custom instructions, and preassigned-ID correlation across node restarts.
	SessionProfile      string `json:"session_profile,omitempty"`
	SystemPrompt        string `json:"system_prompt,omitempty"`
	RouterPreassignedID string `json:"router_preassigned_id,omitempty"`
	// Visitor marks a private-chat visitor's session. It latches: a node from before it was kept leaves it out of its
	// writes, and none may take it back. VisitorProcess is the process the session last ran in (nodekit.VisitorProcessRunning).
	Visitor        bool   `json:"visitor,omitempty"`
	VisitorProcess string `json:"visitor_process,omitempty"`
	// DispatchReadonly latches like Visitor. The first runtime binding owns its sandbox evidence.
	DispatchReadonly         bool   `json:"dispatch_readonly,omitempty"`
	EnforceReadonlyRuntime   string `json:"enforce_readonly_runtime,omitempty"`
	EnforceReadonlyOSSandbox bool   `json:"enforce_readonly_os_sandbox,omitempty"`
	// The latest snapshot owns main status, post-plan mode, strict execution and the desktop import mode. Older nodes
	// omit a false or empty value, so an omission clears. The two segment epochs only move forward.
	IsMain            bool   `json:"is_main"`
	PlanThen          string `json:"plan_then"`
	TaskExecution     bool   `json:"task_execution"`
	DesktopImportPlan bool   `json:"desktop_import_plan"`
	RetiredAtEpoch    int64  `json:"retired_at_epoch,omitempty"`
	MinSegmentEpoch   int64  `json:"min_segment_epoch,omitempty"`
	// What an assistant conversation's rewinds left (node/sessionexec/record): the one its next message goes on from, the
	// cuts its transcript does not show by itself, and the messages that go in again. Node-owned, the cuts and messages
	// opaque here. Every put carries the whole record, so the newest wins and an omission clears.
	PendingRewindAnchor  string          `json:"pending_rewind_anchor,omitempty"`
	PendingRewindCutUUID string          `json:"pending_rewind_cut_uuid,omitempty"`
	PendingRewindReset   bool            `json:"pending_rewind_reset,omitempty"`
	PendingRewindCut     json.RawMessage `json:"pending_rewind_cut,omitempty"`
	RewindCuts           json.RawMessage `json:"rewind_cuts,omitempty"`
	RewindHeld           json.RawMessage `json:"rewind_held,omitempty"`
	// OpeningFreeze holds the conversation's versioned frozen opening record (fixed instructions,
	// supervision policy, tone card, router prompt). Opaque to storage except for monotonic
	// (revision, needs_refresh) conflict merging.
	OpeningFreeze json.RawMessage `json:"opening_freeze,omitempty"`
}

// startedAtUnknown is the effective unknown-start projection for a state, including the private override set by
// MergeNodeSession for a coalesced legacy observation.
func (s NodeSession) startedAtUnknown() bool {
	if s.startUnknownOverride != nil {
		return *s.startUnknownOverride
	}
	return s.StartedAt.IsZero() && len(s.UltracodeProcess) > 0
}

const putNodeSessionSQL = `WITH saved AS (
		INSERT INTO node_sessions (machine_id, session_id, pane, launcher, cwd, started_at, tasks, updated_at, creation_id, incarnation)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6::timestamptz, now()), $7, now(), $15, $16)
		ON CONFLICT (machine_id, session_id) DO UPDATE SET pane = EXCLUDED.pane,
		launcher = COALESCE(NULLIF(EXCLUDED.launcher, ''), node_sessions.launcher),
		cwd = COALESCE(NULLIF(EXCLUDED.cwd, ''), node_sessions.cwd),
		started_at = COALESCE($6::timestamptz, node_sessions.started_at), tasks = EXCLUDED.tasks, updated_at = now(),
		creation_id = CASE WHEN node_sessions.creation_id = '' THEN EXCLUDED.creation_id ELSE node_sessions.creation_id END,
		incarnation = CASE WHEN node_sessions.incarnation = '' THEN EXCLUDED.incarnation ELSE node_sessions.incarnation END
		RETURNING machine_id, session_id
	) INSERT INTO settings (key, value, updated_at)
		SELECT 'node_model.' || machine_id || '.' || session_id,
		jsonb_build_object('model', $8::text, 'model_fingerprint', $9::text, 'model_effort', $10::text,
			'app_mode', $11::text, 'app_effort', $12::text, 'ultracode_process', $13::jsonb,
			'started_at_unknown', $14::bool, 'guest', $17::jsonb,
			'guest_kind', CASE WHEN jsonb_typeof($17::jsonb) = 'array' AND jsonb_array_length($17::jsonb) = 0
				THEN COALESCE(NULLIF($18::text, ''), 'revoked') ELSE $18::text END, 'config_dir', $19::text,
			'pending_switch', $20::jsonb, 'engine_history', $21::jsonb, 'pending_handoff', $22::jsonb,
			'model_recovery', $23::jsonb, 'follows_setting', $24::boolean,
			'stop_cause', $25::text, 'stop_cause_at', $26::bigint,
			'awaiting_first_message', $27::boolean, 'idle_compaction', $28::jsonb, 'origin', $29::text,
			'origin_known', $30::boolean, 'engine_runtime', $31::text, 'model_source', $32::jsonb,
			'desktop_pending_model', $33::text, 'desktop_pending_effort', $34::text,
			'app_mode_explicit', $35::boolean, 'ran_at', $36::bigint, 'start_op_id', $37::text, 'remote_agent', $38::boolean,
			'segment_inputs', $39::jsonb, 'orca_terminal', $40::jsonb, 'runtime_assistant', $41::boolean,
			'agy_idle_uncompactable', $42::jsonb, 'external_resume', $43::boolean, 'launch_transcript', $44::text,
			'app_mode_at', $45::bigint, 'agy_idle_compacted', $46::jsonb, 'is_subagent', $47::boolean,
			'parent_session_id', $48::text, 'parent_machine_id', $49::text, 'subagent_origin', $50::text,
			'guest_room_id', CASE WHEN jsonb_typeof($17::jsonb) = 'array' AND jsonb_array_length($17::jsonb) = 0
				THEN '' ELSE $51::text END,
			'revoked_guest_room_id', CASE WHEN jsonb_typeof($17::jsonb) = 'array' AND jsonb_array_length($17::jsonb) = 0
				THEN COALESCE(NULLIF($57::text, ''), NULLIF($51::text, ''), '') ELSE $57::text END,
			'segment_operation', $52::text, 'automatic_compacts', $53::jsonb,
			'fresh_fork', $54::boolean, 'inherited_title', $55::text, 'todo_creation_id', $56::text,
			'codex_goal_pause', $58::jsonb)
			-- a function takes at most 100 arguments: fields past that go in a second object.
			|| jsonb_build_object('recovery_pending', $59::text, 'recovery_hook_pending', $60::boolean,
				'segment_retired', $61::boolean) || jsonb_build_object('side_of', $62::text, 'side_promoted', $63::boolean, 'mcp_policy', $64::jsonb,
				'compact_profile', $65::text, 'compact_instructions', $66::text, 'discussion_ledger', NULLIF($67::text, ''),
				'discussion_revision', $68::bigint) || jsonb_build_object('pending_model', $69::jsonb, 'desktop_seed_retry', $70::boolean, 'content_taint', $71::jsonb, 'reclaimed_herdr', $72::boolean,
				'session_profile', $73::text, 'system_prompt', $74::text, 'router_preassigned_id', $75::text)
			|| jsonb_build_object('visitor', $76::boolean, 'visitor_process', $77::text, 'boundary_constraints', $78::jsonb)
			|| jsonb_build_object('pending_rewind_anchor', $79::text, 'pending_rewind_cut_uuid', $80::text, 'pending_rewind_reset', $81::boolean,
				'pending_rewind_cut', $82::jsonb, 'rewind_cuts', $83::jsonb, 'rewind_held', $84::jsonb, 'opening_freeze', $85::jsonb)
			|| jsonb_build_object('dispatch_readonly', $86::boolean, 'enforce_readonly_runtime', $87::text,
				'enforce_readonly_os_sandbox', $88::boolean)
			|| jsonb_build_object('is_main', $89::boolean, 'plan_then', $90::text,
				'task_execution', $91::boolean, 'desktop_import_plan', $92::boolean,
				'retired_at_epoch', $93::bigint, 'min_segment_epoch', $94::bigint), now() FROM saved
		ON CONFLICT (key) DO UPDATE SET value = (CASE
			WHEN COALESCE((settings.value->>'stop_cause_at')::bigint, 0) > $26
				OR (COALESCE((settings.value->>'stop_cause_at')::bigint, 0) = $26
					AND settings.value->>'stop_cause' = 'user' AND $25 <> 'user')
			THEN EXCLUDED.value || jsonb_build_object('stop_cause', settings.value->'stop_cause',
				'stop_cause_at', settings.value->'stop_cause_at')
			ELSE EXCLUDED.value END)
			-- Each segment fence advances independently.
			|| jsonb_build_object('retired_at_epoch', GREATEST($93::bigint, (settings.value->>'retired_at_epoch')::bigint),
				'min_segment_epoch', GREATEST($94::bigint, (settings.value->>'min_segment_epoch')::bigint))
			-- ran_at only moves forward; an older node omitting a role cannot clear it.
			-- automatic_compacts preserves an older node's omission, but accepts explicit JSON null or [].
			|| jsonb_build_object('ran_at', GREATEST(COALESCE((settings.value->>'ran_at')::bigint, 0), $36::bigint),
				'started_at_unknown', CASE WHEN $6::timestamptz IS NULL
					THEN COALESCE(settings.value->'started_at_unknown', 'false'::jsonb) ELSE 'false'::jsonb END,
				'guest', CASE
					WHEN jsonb_typeof(settings.value->'guest') = 'array' AND jsonb_array_length(settings.value->'guest') = 0
						THEN '[]'::jsonb
					WHEN jsonb_typeof($17::jsonb) = 'array'
						THEN $17::jsonb
					WHEN jsonb_typeof(settings.value->'guest') = 'array'
						THEN settings.value->'guest'
					ELSE $17::jsonb END,
				'guest_kind', CASE
					WHEN (jsonb_typeof(settings.value->'guest') = 'array' AND jsonb_array_length(settings.value->'guest') = 0)
						OR (jsonb_typeof($17::jsonb) = 'array' AND jsonb_array_length($17::jsonb) = 0)
						THEN COALESCE(NULLIF(NULLIF(settings.value->>'guest_kind', ''), 'revoked'), NULLIF(NULLIF($18::text, ''), 'revoked'), 'revoked')
					ELSE COALESCE(NULLIF(NULLIF(settings.value->>'guest_kind', ''), 'revoked'), NULLIF($18::text, ''), settings.value->>'guest_kind', '') END,
				'guest_room_id', CASE
					WHEN (jsonb_typeof(settings.value->'guest') = 'array' AND jsonb_array_length(settings.value->'guest') = 0)
						OR (jsonb_typeof($17::jsonb) = 'array' AND jsonb_array_length($17::jsonb) = 0)
						THEN ''
					ELSE COALESCE(NULLIF(settings.value->>'guest_room_id', ''), $51::text, '') END,
				'revoked_guest_room_id', CASE
					WHEN (jsonb_typeof(settings.value->'guest') = 'array' AND jsonb_array_length(settings.value->'guest') = 0)
						OR (jsonb_typeof($17::jsonb) = 'array' AND jsonb_array_length($17::jsonb) = 0)
						THEN COALESCE(NULLIF(settings.value->>'revoked_guest_room_id', ''), NULLIF(settings.value->>'guest_room_id', ''), NULLIF($57::text, ''), NULLIF($51::text, ''), '')
					ELSE COALESCE(NULLIF(settings.value->>'revoked_guest_room_id', ''), $57::text, '') END,
				'remote_agent', COALESCE((settings.value->>'remote_agent')::boolean, false) OR $38::boolean,
				'runtime_assistant', COALESCE((settings.value->>'runtime_assistant')::boolean, false) OR $41::boolean,
				'visitor', COALESCE((settings.value->>'visitor')::boolean, false) OR $76::boolean,
				'dispatch_readonly', COALESCE((settings.value->>'dispatch_readonly')::boolean, false) OR $86::boolean,
				'enforce_readonly_runtime', COALESCE(NULLIF(settings.value->>'enforce_readonly_runtime', ''), $87::text),
				'enforce_readonly_os_sandbox', CASE
					WHEN NULLIF(settings.value->>'enforce_readonly_runtime', '') IS NULL THEN $88::boolean
					ELSE COALESCE((settings.value->>'enforce_readonly_os_sandbox')::boolean, false)
						AND (settings.value->>'enforce_readonly_runtime' <> $87::text OR $88::boolean) END,
				'boundary_constraints', COALESCE($78::jsonb, settings.value->'boundary_constraints'),
				'external_resume', COALESCE((settings.value->>'external_resume')::boolean, $43::boolean),
				'launch_transcript', COALESCE(NULLIF(settings.value->>'launch_transcript', ''), $44::text),
				'is_subagent', COALESCE((settings.value->>'is_subagent')::boolean, false) OR $47::boolean,
				'parent_session_id', COALESCE(NULLIF(settings.value->>'parent_session_id', ''), $48::text),
				'parent_machine_id', COALESCE(NULLIF(settings.value->>'parent_machine_id', ''), $49::text),
				'subagent_origin', COALESCE(NULLIF(settings.value->>'subagent_origin', ''), $50::text),
				'segment_operation', COALESCE(NULLIF(settings.value->>'segment_operation', ''), $52::text),
				'automatic_compacts', COALESCE($53::jsonb, settings.value->'automatic_compacts'),
				'codex_goal_pause', COALESCE($58::jsonb, settings.value->'codex_goal_pause'),
				'side_of', CASE WHEN COALESCE((settings.value->>'side_promoted')::boolean, false) OR COALESCE((EXCLUDED.value->>'side_promoted')::boolean, false)
					THEN '' ELSE COALESCE(NULLIF($62::text, ''), settings.value->>'side_of', '') END,
				'side_promoted', COALESCE((settings.value->>'side_promoted')::boolean, false) OR $63::boolean,
				'inherited_title', COALESCE(NULLIF($55::text, ''), settings.value->>'inherited_title', ''),
				'todo_creation_id', COALESCE(NULLIF(settings.value->>'todo_creation_id', ''), $56::text),
				'mcp_policy', COALESCE($64::jsonb, settings.value->'mcp_policy'),
				'discussion_revision', GREATEST(COALESCE((settings.value->>'discussion_revision')::bigint, 0), $68::bigint),
				'discussion_ledger', CASE
					WHEN $67::text = '' OR COALESCE((settings.value->>'discussion_revision')::bigint, 0) >= GREATEST(1, $68::bigint)
					THEN settings.value->>'discussion_ledger'
					ELSE $67::text END)
			|| CASE WHEN $65::text = '' THEN jsonb_build_object(
    'compact_profile',settings.value->'compact_profile','compact_instructions',settings.value->'compact_instructions')
    ELSE '{}'::jsonb END
   -- start_op_id is immutable once recorded: any later update keeps the original op id.
			|| CASE WHEN COALESCE(settings.value->>'start_op_id', '') <> ''
				THEN jsonb_build_object('start_op_id', settings.value->'start_op_id')
				ELSE '{}'::jsonb END
			-- router session isolation, custom prompt, and preassigned correlation latch once recorded.
			|| jsonb_build_object(
				'session_profile', CASE
					WHEN settings.value->>'session_profile' = 'router' OR $73::text = 'router' THEN 'router'
					ELSE COALESCE(NULLIF(settings.value->>'session_profile', ''), $73::text) END,
				'system_prompt', COALESCE(NULLIF(settings.value->>'system_prompt', ''), $74::text),
				'router_preassigned_id', COALESCE(NULLIF(settings.value->>'router_preassigned_id', ''), $75::text))
			-- segment_inputs are bounded accepted receipts (last 64 kept): merge existing and incoming
			-- so pre-load or partial puts never wipe persisted receipts.
			|| CASE WHEN jsonb_typeof(settings.value->'segment_inputs') = 'array'
				AND jsonb_array_length(settings.value->'segment_inputs') > 0
				THEN jsonb_build_object('segment_inputs', (
					SELECT COALESCE(jsonb_agg(val ORDER BY ord), '[]'::jsonb) FROM (
						SELECT val, ord FROM (
							SELECT val, MAX(ord) AS ord FROM (
								SELECT elem AS val, idx AS ord
								FROM jsonb_array_elements_text(settings.value->'segment_inputs') WITH ORDINALITY AS a(elem, idx)
								UNION ALL
								SELECT elem AS val, 1000000 + idx AS ord
								FROM jsonb_array_elements_text(
									CASE WHEN jsonb_typeof($39::jsonb) = 'array' THEN $39::jsonb ELSE '[]'::jsonb END
								) WITH ORDINALITY AS b(elem, idx)
							) u
							WHERE val <> ''
							GROUP BY val
							ORDER BY ord DESC
							LIMIT 64
						) latest
					) kept
				))
				ELSE '{}'::jsonb END
			-- opening_freeze merges monotonically by (revision, needs_refresh): higher revision wins,
			-- at equal revision needs_refresh=true wins, and an older node omitting it (NULL) keeps existing.
			-- tool_list and skill_list survive a same-revision write from a node older than they are (keepOpeningLists).
			|| jsonb_build_object('opening_freeze', CASE
				WHEN $85::jsonb IS NULL THEN settings.value->'opening_freeze'
				WHEN settings.value->'opening_freeze' IS NULL THEN $85::jsonb
				WHEN COALESCE(($85::jsonb->>'revision')::bigint, 0) > COALESCE((settings.value->'opening_freeze'->>'revision')::bigint, 0)
					THEN $85::jsonb
				WHEN COALESCE(($85::jsonb->>'revision')::bigint, 0) < COALESCE((settings.value->'opening_freeze'->>'revision')::bigint, 0)
					THEN settings.value->'opening_freeze'
				WHEN COALESCE((settings.value->'opening_freeze'->>'needs_refresh')::boolean, false)
					AND NOT COALESCE(($85::jsonb->>'needs_refresh')::boolean, false)
					THEN jsonb_strip_nulls(jsonb_build_object('tool_list', $85::jsonb->'tool_list', 'tool_digest', $85::jsonb->'tool_digest', 'skill_list', $85::jsonb->'skill_list'))
						|| (settings.value->'opening_freeze')
				ELSE jsonb_strip_nulls(jsonb_build_object('tool_list', settings.value->'opening_freeze'->'tool_list',
						'tool_digest', settings.value->'opening_freeze'->'tool_digest',
						'skill_list', settings.value->'opening_freeze'->'skill_list')) || $85::jsonb END),
			updated_at = now()`

func (d *DB) PutNodeSession(ctx context.Context, machine, id string, s NodeSession) error {
	ctx = Background(ctx) // the node state writer's: the background pool (#18578)
	// The table needs a timestamp for retention, but a row stored without a start time
	// next to an ultracode observation returns without one: the node tells the rows
	// #3782 wrote for sessions the user started by that (node.observationOnly).
	unknownStart := s.startedAtUnknown()
	var startedAt *time.Time
	if !s.StartedAt.IsZero() {
		startedAt = &s.StartedAt
	}
	tasks := s.Tasks
	if tasks == nil {
		tasks = []string{}
	}
	guest, err := json.Marshal(s.Guest) // null for none
	if err != nil {
		return err
	}
	// SQL NULL for none: the key holds a JSON null.
	pendingSwitch, engineHistory, pendingHandoff := jsonOrNil(s.PendingSwitch), jsonOrNil(s.EngineHistory), jsonOrNil(s.PendingHandoff)
	modelRecovery := jsonOrNil(s.ModelRecovery)
	var segmentInputs json.RawMessage
	if norm := normalizeSegmentInputs(s.SegmentInputs); len(norm) > 0 {
		segmentInputs, err = json.Marshal(norm)
		if err != nil {
			return err
		}
	}
	var contentTaint json.RawMessage
	if s.ContentTaint.Active() {
		contentTaint, err = json.Marshal(s.ContentTaint.Clone())
		if err != nil {
			return err
		}
	}
	rewindHeld, err := sanitizeSettingJSONB("node_model", jsonOrNil(s.RewindHeld)) // messages as they were typed
	if err != nil {
		return err
	}
	openingFreeze, err := sanitizeSettingJSONB("node_model", jsonOrNil(s.OpeningFreeze))
	if err != nil {
		return err
	}
	var boundaryConstraints json.RawMessage
	if s.BoundaryConstraints.Active() {
		normBC, nerr := s.BoundaryConstraints.Normalize()
		if nerr != nil {
			return nerr
		}
		if normBC.Active() {
			boundaryConstraints, err = json.Marshal(normBC)
			if err != nil {
				return err
			}
		}
	}
	_, err = d.pool.Exec(ctx, putNodeSessionSQL,
		machine, id, s.Pane, s.Launcher, s.Cwd, startedAt, tasks, s.Model, s.ModelFingerprint, s.ModelEffort, s.AppMode, s.AppEffort,
		s.UltracodeProcess, unknownStart, s.CreationID, s.Incarnation, guest, s.GuestKind, s.ConfigDir, pendingSwitch, engineHistory, pendingHandoff,
		modelRecovery, s.FollowsSetting, string(s.StopCause), s.StopCauseAt, s.AwaitingFirstMessage, jsonOrNil(s.IdleCompaction), s.Origin, s.OriginKnown,
		s.EngineRuntime, jsonOrNil(s.ModelSource), s.DesktopPendingModel, s.DesktopPendingEffort, s.AppModeExplicit, s.RanAt, s.StartOpID, s.RemoteAgent,
		jsonOrNil(segmentInputs), jsonOrNil(s.OrcaTerminal), s.RuntimeAssistant, jsonOrNil(s.AgyIdleUncompactable), s.ExternalResume, s.LaunchTranscript, s.AppModeAt,
		jsonOrNil(s.AgyIdleCompacted), s.IsSubagent, s.ParentSessionID, s.ParentMachineID, s.SubagentOrigin, s.GuestRoomID, s.SegmentOperation, s.AutomaticCompacts,
		s.FreshFork, s.InheritedTitle, s.TodoCreationID, s.RevokedGuestRoomID, jsonOrNil(s.CodexGoalPause), s.RecoveryPending,
		s.RecoveryHookPending, s.SegmentRetired, s.SideOf, s.SidePromoted, jsonOrNil(s.MCPPolicy), s.CompactProfile, s.CompactInstructions, s.DiscussionLedger, discussionRevision(s.DiscussionLedger), jsonOrNil(s.PendingModel), s.DesktopSeedRetry, jsonOrNil(contentTaint), s.ReclaimedHerdr && s.Pane == "",
		s.SessionProfile, s.SystemPrompt, s.RouterPreassignedID, s.Visitor, s.VisitorProcess, jsonOrNil(boundaryConstraints),
		s.PendingRewindAnchor, s.PendingRewindCutUUID, s.PendingRewindReset, jsonOrNil(s.PendingRewindCut), jsonOrNil(s.RewindCuts), jsonOrNil(rewindHeld), jsonOrNil(openingFreeze),
		s.DispatchReadonly, s.EnforceReadonlyRuntime, s.EnforceReadonlyOSSandbox,
		s.IsMain, s.PlanThen, s.TaskExecution, s.DesktopImportPlan, s.RetiredAtEpoch, s.MinSegmentEpoch)
	return err
}

// NodeSessionStop reads the committed marker after the state writer has merged pending
// snapshots. Neither an unrelated session nor the age of this session affects the lookup.
func (d *DB) NodeSessionStop(ctx context.Context, machine, id string) (NodeSession, bool, error) {
	var row NodeSession
	err := d.pool.QueryRow(ctx, `SELECT s.value->>'stop_cause', (s.value->>'stop_cause_at')::bigint, s.value->'rewind_held'
		FROM node_sessions n JOIN settings s ON s.key = 'node_model.' || n.machine_id || '.' || n.session_id
		WHERE n.machine_id = $1 AND n.session_id = $2`, machine, id).Scan(&row.StopCause, &row.StopCauseAt, &row.RewindHeld)
	if errors.Is(err, pgx.ErrNoRows) {
		return NodeSession{}, false, nil
	}
	return row, err == nil, err
}

// A user stop or exit can arrive long after launch. Keep it for the same 60-day
// recovery window after the write, or a restart would treat the stop as unknown.
// settings holds a node_model row for every session ever started, so the row is fetched per session through
// settings_pkey: a join on the computed key lets the planner hash all of settings instead. The jsonb comes back
// whole because extracting its fields in an outer SELECT repeats the subquery once per field.
const nodeSessionsSQL = `SELECT n.session_id, n.pane, n.launcher, n.cwd, n.started_at, n.tasks, n.creation_id, n.incarnation,
		COALESCE((SELECT s.value FROM settings s WHERE s.key = 'node_model.' || n.machine_id || '.' || n.session_id), '{}')
		FROM node_sessions n
		WHERE n.machine_id = $1 AND (n.started_at > now() - interval '60 days' OR n.creation_id <> ''
			OR (n.updated_at > now() - interval '60 days' AND
				(SELECT s.value->>'stop_cause' FROM settings s WHERE s.key = 'node_model.' || n.machine_id || '.' || n.session_id)
				IN ('user', 'exit')))`

// nodeModel is the node_model.<machine>.<session> settings value PutNodeSession writes.
type nodeModel struct {
	CodexGoalPause   json.RawMessage `json:"codex_goal_pause"`
	Model            string          `json:"model"`
	TodoCreationID   string          `json:"todo_creation_id"`
	ModelFingerprint string          `json:"model_fingerprint"`
	ModelEffort      string          `json:"model_effort"`
	InheritedTitle   string          `json:"inherited_title"`
	// SideOf and SidePromoted keep side membership and explicit promotion across node restarts.
	SideOf               string          `json:"side_of"`
	SidePromoted         bool            `json:"side_promoted"`
	Origin               string          `json:"origin"`
	OriginKnown          bool            `json:"origin_known"`
	AppMode              string          `json:"app_mode"`
	AppModeExplicit      bool            `json:"app_mode_explicit"`
	AppModeAt            int64           `json:"app_mode_at"`
	AppEffort            string          `json:"app_effort"`
	DesktopPendingModel  string          `json:"desktop_pending_model"`
	DesktopPendingEffort string          `json:"desktop_pending_effort"`
	DesktopSeedRetry     *bool           `json:"desktop_seed_retry"`
	ConfigDir            string          `json:"config_dir"`
	ModelSource          json.RawMessage `json:"model_source"`
	// UltracodeProcess and StartedAtUnknown: the ultracode observation of the session's process, and a row stored
	// without a start time (see PutNodeSession).
	UltracodeProcess     json.RawMessage `json:"ultracode_process"`
	StartedAtUnknown     bool            `json:"started_at_unknown"`
	ExternalResume       bool            `json:"external_resume"`
	LaunchTranscript     string          `json:"launch_transcript"`
	Guest                []string        `json:"guest"`
	GuestKind            string          `json:"guest_kind"`
	GuestRoomID          string          `json:"guest_room_id"`
	RevokedGuestRoomID   string          `json:"revoked_guest_room_id"`
	PendingSwitch        json.RawMessage `json:"pending_switch"`
	MCPPolicy            json.RawMessage `json:"mcp_policy"`
	PendingModel         json.RawMessage `json:"pending_model"`
	EngineHistory        json.RawMessage `json:"engine_history"`
	PendingHandoff       json.RawMessage `json:"pending_handoff"`
	ModelRecovery        json.RawMessage `json:"model_recovery"`
	IdleCompaction       json.RawMessage `json:"idle_compaction"`
	AutomaticCompacts    json.RawMessage `json:"automatic_compacts"`
	AgyIdleUncompactable json.RawMessage `json:"agy_idle_uncompactable"`
	AgyIdleCompacted     json.RawMessage `json:"agy_idle_compacted"`
	IsSubagent           bool            `json:"is_subagent"`
	ParentSessionID      string          `json:"parent_session_id"`
	ParentMachineID      string          `json:"parent_machine_id"`
	SubagentOrigin       string          `json:"subagent_origin"`
	FollowsSetting       bool            `json:"follows_setting"`
	StopCause            proto.StopCause `json:"stop_cause"`
	StopCauseAt          int64           `json:"stop_cause_at"`
	ReclaimedHerdr       bool            `json:"reclaimed_herdr"`
	RanAt                int64           `json:"ran_at"`

	// Kept until the node confirms its first actual message was delivered.
	AwaitingFirstMessage bool `json:"awaiting_first_message"`
	FreshFork            bool `json:"fresh_fork"`
	// EngineRuntime: the engine runtime whose start wrote the record ("" for a terminal's, and for a row written before
	// it was kept).
	EngineRuntime    string          `json:"engine_runtime"`
	StartOpID        string          `json:"start_op_id"`
	RemoteAgent      bool            `json:"remote_agent"`
	RuntimeAssistant bool            `json:"runtime_assistant"`
	SegmentOperation string          `json:"segment_operation"`
	SegmentInputs    []string        `json:"segment_inputs"`
	SegmentRetired   bool            `json:"segment_retired"`
	OrcaTerminal     json.RawMessage `json:"orca_terminal"`
	// The pending compaction checkpoint; a row written before it was kept has none (#24652).
	DiscussionLedger    string                     `json:"discussion_ledger"`
	CompactProfile      string                     `json:"compact_profile"`
	CompactInstructions string                     `json:"compact_instructions"`
	RecoveryPending     string                     `json:"recovery_pending"`
	RecoveryHookPending bool                       `json:"recovery_hook_pending"`
	ContentTaint        *proto.ContentTaint        `json:"content_taint"`
	BoundaryConstraints *proto.BoundaryConstraints `json:"boundary_constraints"`
	SessionProfile      string                     `json:"session_profile"`
	SystemPrompt        string                     `json:"system_prompt"`
	RouterPreassignedID string                     `json:"router_preassigned_id"`
	Visitor             bool                       `json:"visitor"`
	VisitorProcess      string                     `json:"visitor_process"`

	DispatchReadonly         bool   `json:"dispatch_readonly"`
	EnforceReadonlyRuntime   string `json:"enforce_readonly_runtime"`
	EnforceReadonlyOSSandbox bool   `json:"enforce_readonly_os_sandbox"`

	IsMain            bool   `json:"is_main"`
	PlanThen          string `json:"plan_then"`
	TaskExecution     bool   `json:"task_execution"`
	DesktopImportPlan bool   `json:"desktop_import_plan"`
	RetiredAtEpoch    int64  `json:"retired_at_epoch"`
	MinSegmentEpoch   int64  `json:"min_segment_epoch"`

	PendingRewindAnchor  string          `json:"pending_rewind_anchor"`
	PendingRewindCutUUID string          `json:"pending_rewind_cut_uuid"`
	PendingRewindReset   bool            `json:"pending_rewind_reset"`
	PendingRewindCut     json.RawMessage `json:"pending_rewind_cut"`
	RewindCuts           json.RawMessage `json:"rewind_cuts"`
	RewindHeld           json.RawMessage `json:"rewind_held"`
	OpeningFreeze        json.RawMessage `json:"opening_freeze"`
}

// jsonOrNil is raw, or nil when it holds nothing (empty, or a JSON null).
func jsonOrNil(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}

// NodeSessions returns a machine's sessions from the last 60 days.
func (d *DB) NodeSessions(ctx context.Context, machine string) (map[string]NodeSession, error) {
	rows, err := d.pool.Query(ctx, nodeSessionsSQL, machine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]NodeSession{}
	for rows.Next() {
		var id string
		var s NodeSession
		var m nodeModel
		if err := rows.Scan(&id, &s.Pane, &s.Launcher, &s.Cwd, &s.StartedAt, &s.Tasks, &s.CreationID, &s.Incarnation, &m); err != nil {
			return nil, err
		}
		s.Model, s.ModelFingerprint, s.ModelEffort, s.AppMode, s.AppEffort = m.Model, m.ModelFingerprint, m.ModelEffort, m.AppMode, m.AppEffort
		s.TodoCreationID = m.TodoCreationID
		s.InheritedTitle = m.InheritedTitle
		s.AppModeExplicit = m.AppModeExplicit
		s.AppModeAt = m.AppModeAt
		s.DesktopPendingModel, s.DesktopPendingEffort = m.DesktopPendingModel, m.DesktopPendingEffort
		s.DesktopSeedRetry = m.DesktopSeedRetry
		s.Origin = m.Origin
		s.OriginKnown = m.OriginKnown
		s.SideOf, s.SidePromoted = m.SideOf, m.SidePromoted
		s.ExternalResume = m.ExternalResume
		s.LaunchTranscript = m.LaunchTranscript
		s.ModelSource = jsonOrNil(m.ModelSource)
		s.Guest, s.GuestKind, s.GuestRoomID, s.RevokedGuestRoomID = m.Guest, m.GuestKind, m.GuestRoomID, m.RevokedGuestRoomID
		s.ConfigDir = m.ConfigDir
		s.UltracodeProcess, s.PendingSwitch, s.EngineHistory = jsonOrNil(m.UltracodeProcess), jsonOrNil(m.PendingSwitch), jsonOrNil(m.EngineHistory)
		s.MCPPolicy = jsonOrNil(m.MCPPolicy)
		s.PendingHandoff = jsonOrNil(m.PendingHandoff)
		s.PendingModel = jsonOrNil(m.PendingModel)
		s.ModelRecovery = jsonOrNil(m.ModelRecovery)
		s.IdleCompaction = jsonOrNil(m.IdleCompaction)
		s.AutomaticCompacts = jsonOrNil(m.AutomaticCompacts)
		s.CodexGoalPause = jsonOrNil(m.CodexGoalPause)
		s.AgyIdleUncompactable = jsonOrNil(m.AgyIdleUncompactable)
		s.AgyIdleCompacted = jsonOrNil(m.AgyIdleCompacted)
		s.IsSubagent = m.IsSubagent
		s.Visitor, s.VisitorProcess = m.Visitor, m.VisitorProcess
		s.DispatchReadonly = m.DispatchReadonly
		s.EnforceReadonlyRuntime, s.EnforceReadonlyOSSandbox = m.EnforceReadonlyRuntime, m.EnforceReadonlyOSSandbox
		s.IsMain, s.PlanThen = m.IsMain, m.PlanThen
		s.TaskExecution, s.DesktopImportPlan = m.TaskExecution, m.DesktopImportPlan
		s.RetiredAtEpoch, s.MinSegmentEpoch = m.RetiredAtEpoch, m.MinSegmentEpoch
		s.ParentSessionID = m.ParentSessionID
		s.ParentMachineID = m.ParentMachineID
		s.SubagentOrigin = m.SubagentOrigin
		s.FollowsSetting = m.FollowsSetting
		s.AwaitingFirstMessage = m.AwaitingFirstMessage
		s.FreshFork = m.FreshFork
		s.EngineRuntime = m.EngineRuntime
		s.StartOpID = m.StartOpID
		s.RemoteAgent = m.RemoteAgent
		s.RuntimeAssistant = m.RuntimeAssistant
		s.SegmentOperation = m.SegmentOperation
		s.SegmentInputs = m.SegmentInputs
		s.SegmentRetired = m.SegmentRetired
		s.OrcaTerminal = jsonOrNil(m.OrcaTerminal)
		s.CompactProfile, s.CompactInstructions = m.CompactProfile, m.CompactInstructions
		s.DiscussionLedger = m.DiscussionLedger
		s.RecoveryPending, s.RecoveryHookPending = m.RecoveryPending, m.RecoveryHookPending
		s.ContentTaint = m.ContentTaint.Clone()
		s.BoundaryConstraints = m.BoundaryConstraints.Clone()
		s.SessionProfile, s.SystemPrompt, s.RouterPreassignedID = m.SessionProfile, m.SystemPrompt, m.RouterPreassignedID
		s.PendingRewindAnchor, s.PendingRewindCutUUID, s.PendingRewindReset = m.PendingRewindAnchor, m.PendingRewindCutUUID, m.PendingRewindReset
		s.PendingRewindCut, s.RewindCuts, s.RewindHeld = jsonOrNil(m.PendingRewindCut), jsonOrNil(m.RewindCuts), jsonOrNil(m.RewindHeld)
		s.OpeningFreeze = jsonOrNil(m.OpeningFreeze)
		s.StopCause, s.StopCauseAt = m.StopCause, m.StopCauseAt
		s.RanAt = m.RanAt
		s.ReclaimedHerdr = m.ReclaimedHerdr && s.Pane == ""
		if m.StartedAtUnknown {
			s.StartedAt = time.Time{}
		}
		out[id] = s
	}
	return out, rows.Err()
}

// OlderPersonaStarts keeps launch provenance beyond the window for loading full session state.
func (d *DB) OlderPersonaStarts(ctx context.Context, machine string) ([]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT origin.id
		FROM node_sessions n
		LEFT JOIN LATERAL (SELECT s.value FROM settings s
			WHERE s.key = 'node_model.' || n.machine_id || '.' || n.session_id LIMIT 1) model ON true
		CROSS JOIN LATERAL (VALUES (n.session_id), (model.value->>'launch_transcript')) origin(id)
		WHERE n.machine_id = $1 AND n.started_at <= now() - interval '60 days' AND n.creation_id = ''
		AND (model.value->>'external_resume') IS DISTINCT FROM 'true'
		AND (n.launcher <> '' OR n.cwd <> '' OR (model.value->>'started_at_unknown') IS DISTINCT FROM 'true')
		AND origin.id <> ''`, machine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// personaStartedSessionRows joins launch aliases only after selecting bounded session candidates.
//
//go:embed persona_started_session_rows.sql
var personaStartedSessionRows string

var personaStartedSessionsRecentSQL = `WITH candidates AS MATERIALIZED (
		SELECT machine_id, session_id, started_at, launcher, cwd FROM node_sessions
		WHERE machine_id = ANY($1) AND started_at >= $3
		UNION
		SELECT machine_id, session_id, started_at, launcher, cwd FROM node_sessions
		WHERE machine_id = ANY($1) AND updated_at >= $3
		UNION
		SELECT machine_id, session_id, started_at, launcher, cwd FROM node_sessions
		WHERE machine_id = ANY($1) AND session_id = ANY($2)
	) ` + personaStartedSessionRows

var personaStartedSessionsAllSQL = `WITH candidates AS MATERIALIZED (
		SELECT machine_id, session_id, started_at, launcher, cwd FROM node_sessions
		WHERE machine_id = ANY($1)
	) ` + personaStartedSessionRows

// PersonaStartedSessions returns Persona-started sessions and launch aliases on the batch's machines.
// Recent starts and updates use machine-leading indexes; older rows are read only for session IDs in the batch.
// A zero cutoff deliberately reads all sessions on those machines. An empty machine scope reads nothing.
func (d *DB) PersonaStartedSessions(ctx context.Context, since time.Time, machines, sessions []string) (map[[2]string]time.Time, error) {
	ctx = Background(ctx)
	if len(machines) == 0 {
		return map[[2]string]time.Time{}, nil
	}
	query, args := personaStartedSessionsRecentSQL, []any{machines, sessions, since}
	if since.IsZero() {
		query, args = personaStartedSessionsAllSQL, []any{machines}
	}
	rows, err := d.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]string]time.Time{}
	for rows.Next() {
		var key [2]string
		var startedAt time.Time
		var unknown bool
		if err := rows.Scan(&key[0], &key[1], &startedAt, &unknown); err != nil {
			return nil, err
		}
		if unknown {
			startedAt = time.Time{}
		} else {
			startedAt = startedAt.UTC()
		}
		if prev, ok := out[key]; !ok || (!startedAt.IsZero() && (prev.IsZero() || startedAt.Before(prev))) {
			out[key] = startedAt
		}
	}
	return out, rows.Err()
}
