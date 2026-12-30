package proto

import "github.com/nwverse/persona/server/internal/wireids"

// CodexConfig is the non-secret inventory remembered by the hub. Live owners and connection generations are never persisted.
type CodexConfig struct {
	BlockedIDs []string `json:"blocked_ids,omitempty"`
	Discovery  *bool    `json:"discovery,omitempty"`
	Homes      []string `json:"homes,omitempty"`
	// AutoHomes are the Homes only process discovery added, which the node may retire once idle. A home in Homes alone
	// is configured or of unknown origin (a node or hub from before this field) and is never retired.
	AutoHomes  []string          `json:"auto_homes,omitempty"`
	LegacyHome string            `json:"legacy_home,omitempty"`
	Servers    []CodexServer     `json:"servers,omitempty"`
	Joined     map[string]string `json:"joined,omitempty"` // public session id -> stable instance id
}

type CodexServer struct {
	ID       string `json:"id"`
	Home     string `json:"home"`
	Endpoint string `json:"endpoint"`
	Name     string `json:"name,omitempty"`
}

type SessionCapabilities struct {
	Read      bool `json:"read"`
	Send      bool `json:"send"`
	Interrupt bool `json:"interrupt"`
	Approve   bool `json:"approve"`
	Terminal  bool `json:"terminal"`
	Attach    bool `json:"attach"`
	// PluginInput: a Claude outside Persona's terminals whose Persona plugin polls the node: the owner's own messages
	// go in as their input while it rests, not as another session's through its inbox (docs/integrations/
	// claude-integration.md "Owner input through the Persona plugin"). Absent from older nodes and everywhere else.
	PluginInput bool `json:"plugin_input,omitempty"`
	// PermissionModes are the permission modes session.modes takes for a session whose agent is not Claude Code (Modes
	// is about Claude Code's five), as a runtime's row lists them (#8261): default, the agent's own approval, and
	// bypassPermissions where it has an Allow all (Paseo's Auto Accept and Codex's full-access). The apps offer a
	// switch between them with two or more; its PermissionMode bypassPermissions is Allow all, any other (none too)
	// its own. Here rather than on Session, which has no room left (TestSessionFitsItsSizeClass), in the bools' padding.
	// Absent from older nodes and hubs, and wherever Modes is true.
	PermissionModes PermissionModeSet `json:"permission_modes,omitempty"`
	// StopCause qualifies stopped-session recovery; absent/unknown never permits a supervisor resume.
	StopCause StopCause `json:"stop_cause,omitempty"`
	// RestartInputHash is the SHA-256 of the exact continuation client message
	// ID interrupted at runtime shutdown. Older runtimes omit it.
	RestartInputHash string `json:"restart_input_hash,omitempty"`
	// A2AWakeOnSend lets a runtime accept task updates for an idle-retired session.
	A2AWakeOnSend bool `json:"a2a_wake_on_send,omitempty"`
	// SupervisionPolicy reports that a runtime-hosted session accepts manager-owned supervision_instructions
	// on its own policy channel (separate from user messages) and fails closed if it cannot apply them.
	// Absent/false keeps the conservative non-capable runtime routing and refusal behavior (#10338, #11121).
	SupervisionPolicy bool `json:"supervision_policy,omitempty"`
	Fork              bool `json:"fork,omitempty"`
	// AnswerQuestions permits asynchronous question replies without granting permission approvals.
	AnswerQuestions bool `json:"answer_questions,omitempty"`
	// EditInPlace explicitly advertises in-place message editing with collapsed read-only history branches (#18238).
	EditInPlace bool `json:"edit_in_place,omitempty"`
	// RewindAnyPoint: session.rewind takes any item of the conversation as target_item_id, whoever wrote it, stops a running
	// turn when asked (stop), and answers what a rewind would do first (session.rewind_preview). Absent on older nodes, which
	// take only the owner's own messages of an idle conversation.
	RewindAnyPoint bool `json:"rewind_any_point,omitempty"`
	// IndependentTurn is a runtime's positive assertion that it only observes
	// this working turn and the turn survives disconnection. Rechecked at switch time.
	IndependentTurn bool `json:"independent_turn,omitempty"`
	// IdleCompactIfFull permits a checked compaction before input on this live idle session only.
	IdleCompactIfFull bool `json:"idle_compact_if_full,omitempty"`
	// ModelQueue permits queuing an in-place model change while the session works.
	ModelQueue bool `json:"model_queue,omitempty"`
	// ReversibleClose reports that session.close suppresses the live row without archiving or blocking future sends.
	ReversibleClose bool `json:"reversible_close,omitempty"`
	// Close is independent of terminal access. Absent on older nodes, where clients retain terminal-only closing.
	Close *bool `json:"close,omitempty"`
	// Rename permits session.rename's title without a terminal (a runtime's session, #6294). Absent on older nodes,
	// where clients keep renaming for terminal sessions only.
	Rename *bool `json:"rename,omitempty"`
	// Modes: the apps' permission mode and effort chips can change this session (session.modes). Absent (nil) from a node
	// older than it, where the apps keep guessing from agent and source_kind; false where a change would only be refused
	// (a Claude outside Persona's terminals, a runtime that did not declare caps.modes). A pointer so a hub that decodes
	// an older node's row and encodes it again keeps it absent.
	Modes *bool `json:"modes,omitempty"`
	// Model explicitly permits changing the model through session.modes. Absent preserves older clients' heuristics.
	Model        *bool `json:"model,omitempty"`
	QueueEdit    *bool `json:"queue_edit,omitempty"`
	QueueSendNow *bool `json:"queue_send_now,omitempty"`
	// QueueWithdraw is set, possibly empty, where only single messages can be taken back, by client_msg_id: an
	// interactive Claude Code, for the owner's messages it was not given yet. QueueEdit is false there, for the clients
	// that do not know this field.
	QueueWithdraw *[]QueuedInput `json:"queue_withdraw,omitempty"`
	// Rewind permits returning to before a user message. RewindCode additionally permits restoring files.
	// Absent preserves older clients' Claude terminal behavior.
	Rewind     *bool `json:"rewind,omitempty"`
	RewindCode *bool `json:"rewind_code,omitempty"`
	// QueueExpected: session.queue.edit compares expected_queue with the queue under the lock it edits it with, and
	// refuses with queue_changed. Absent, a message that arrives with the edit can be dropped by its keep list.
	QueueExpected bool `json:"queue_expected,omitempty"`
	// QueueRevision binds an edit or Send now to the ordered submissions displayed in this row.
	QueueRevision string `json:"queue_revision,omitempty"`
	// QueueUnverified distinguishes a failed read from an authoritative dequeue.
	QueueUnverified bool `json:"queue_unverified,omitempty"`
	// Takeover is advertised for eligible local, read-only Codex CLI and idle unowned Codex App threads.
	Takeover *CodexTakeover `json:"takeover,omitempty"`
	// ClaudeTakeover is the opt-in for the signed-in device's Claude takeover route. Older peers omit it.
	ClaudeTakeover *ClaudeTakeover `json:"claude_takeover,omitempty"`
}

// QueuedInput is one message in SessionCapabilities.QueueWithdraw.
type QueuedInput struct {
	ClientMsgID wireids.ClientMsgID `json:"client_msg_id"`
	Text        string              `json:"text"`
}

type CodexTakeover struct {
	Running   bool   `json:"running"`
	CanResume bool   `json:"can_resume"`
	Reason    string `json:"reason,omitempty"`
	AppOwned  bool   `json:"app_owned,omitempty"`
}

// CanModes is a Modes value.
func CanModes(on bool) *bool { return &on }

// Bool returns a pointer to on for optional capability flags.
func Bool(on bool) *bool { return &on }

// CodeCodexEffortTerminal is a pre-launch refusal that tells the hub the start needs the terminal fallback.
const CodeCodexEffortTerminal = "codex_effort_terminal"

// A task start that can ask for approval first asks to be told of the fallback. Only the acknowledged retry
// pins the terminal route, so a change in daemon availability cannot stale the task card's note.
const (
	CodexFallbackNotify    = "notify"
	CodexFallbackAnnounced = "announced"
)
