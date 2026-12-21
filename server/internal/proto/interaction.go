package proto

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Interaction kinds.
const (
	IxQuestion    = "question"
	IxPlan        = "plan"
	IxPermission  = "permission"
	IxScreen      = "screen"
	IxElicitation = "elicitation"
)

// AnsweredByAssistant marks a resolution the assistant gave for the user (Resolution.AnsweredBy).
const AnsweredByAssistant = "assistant"

// AnsweredByTerminal marks a decision made in the terminal rather than on its card (Resolution.AnsweredBy).
const AnsweredByTerminal = "terminal"

// AnsweredByDefault marks a resolution nobody gave: the question's deadline passed unanswered and, as going ahead can
// be undone, its recommended options were taken by default (Resolution.AnsweredBy; docs/protocol/protocol.md "Who
// answered a card"). Only the history carries it, on a card that expired first (Resolution.Late).
const AnsweredByDefault = "default"

// AnsweredByTimeout marks a resolution nobody gave either: an Agent's question waited the owner's question timeout
// (assistant.question_timeout_minutes) unanswered, and the manager told the Agent to go on with its best judgment and
// state the assumption it made (Resolution.AnsweredBy; docs/assistant/agent-work.md "Unanswered questions: go on with
// best judgment"). Reason says how long it waited.
const AnsweredByTimeout = "timeout"

// DismissedInChat is the Reason of a Dismiss for an assistant question taken back because the user wrote in the
// conversation instead of answering it (#9): channels say "replied in the chat" on its card, not "dismissed".
const DismissedInChat = "replied_in_chat"

// DismissedExpired is the Reason of a Dismiss the manager hands one of the assistant's own questions whose card expired
// unanswered (#1617): an ask_user that expires becomes a to-do instead. Only the manager sets it; the apps' answers have
// their Reason dropped (assistant/fleet_routes.go).
const DismissedExpired = "expired"

// DismissedWithdrawn is the Reason of a Dismiss the manager hands the one waiting on a card that ended because the
// asker went away before anyone answered it: its call ended, its hook disconnected and did not come back. Nobody
// answered it: it is no decline (Resolution.Outcome). Only the manager sets it.
const DismissedWithdrawn = "withdrawn"

// DismissedCleared is the Reason of a Dismiss for a card that ended because it was cleared before anyone answered it:
// a newer card replaced it, or it was no longer the one pending under its id. Nobody answered it: it is no decline
// (Resolution.Outcome). Only the manager sets it.
const DismissedCleared = "cleared"

// AskedWithoutWaiting: ix is the assistant's ask_user raised with wait false (#4928, docs/assistant/assistant.md
// "Asking without holding the turn"): its turn ended when the card went up, so no turn is held behind it. It is the
// one ask_user card that is Resumable (a waiting one lives in the manager's memory and is not).
func (ix Interaction) AskedWithoutWaiting() bool { return ix.ToolName == "ask_user" && ix.Resumable }

// UnwaitedAcrossRestart reports whether no live turn is held by ix and restart recovery restores the pending card
// without changing its decision. It includes AskedWithoutWaiting and persistent exact owner-action batch/item
// proposals. NoExpiry is manager-owned and valid only on those proposals, and ApprovalBatchID excludes other
// owner-only cards. Non-persistent proposals, ordinary and detachable approvals, and waiting questions stay false.
// Callers that also protect an executing turn must check the session's working/blocked state separately.
func (ix Interaction) UnwaitedAcrossRestart() bool {
	if ix.AskedWithoutWaiting() {
		return true
	}
	return ix.Kind == IxPermission && ix.OwnerProposal && ix.ApprovalBatchID != "" && ix.Resumable && ix.NoExpiry
}

// OneTapQuestion is the question ix asks when one tap may answer it without opening the app (a notification's
// options, a to-do's row): a question card with exactly one question, options to choose from and no fields or context,
// not raised in a Just me turn (whose push says nothing of what it asks), and whose asker did not say going ahead
// cannot be undone (cannotUndo: an answer that cannot be taken back needs a look first). A space conversation's card
// is never answered so either; only the hub and the manager can tell one (identity.InSpace on its cwd), and each
// checks it beside this. False otherwise.
func (ix Interaction) OneTapQuestion() (Question, bool) {
	if ix.Kind != IxQuestion || ix.ToolName == "persona_session_review" || len(ix.Questions) != 1 || len(ix.Fields) > 0 || len(ix.Questions[0].Options) == 0 ||
		len(ix.ContextView) > 0 || ix.HasQuestionBody() || ix.HasOptionPreview() || ix.HasVoiceLintHardBlocks() || ix.Private || ix.cannotUndo() {
		return Question{}, false
	}
	return ix.Questions[0], true
}

// HasVoiceLintHardBlocks reports whether the card carries at least one deterministic hard-block lint finding.
func (ix Interaction) HasVoiceLintHardBlocks() bool {
	return ix.LintReport != nil && len(ix.LintReport.HardBlocks) > 0
}

// HasQuestionBody reports whether the card carries a non-blank preview to read before answering.
func (ix Interaction) HasQuestionBody() bool {
	return slices.ContainsFunc(ix.Questions, func(q Question) bool { return strings.TrimSpace(q.Body) != "" })
}

// HasOptionPreview reports whether an option of the card shows what it would look like (QuestionOption.Preview):
// like a body, something to look at before answering, so a notification's one tap does not answer it.
func (ix Interaction) HasOptionPreview() bool {
	return slices.ContainsFunc(ix.Questions, func(q Question) bool {
		return slices.ContainsFunc(q.Options, func(o QuestionOption) bool { return strings.TrimSpace(o.Preview) != "" })
	})
}

// WithoutQuestionBodies removes manager-owned previews at an untrusted interaction ingress.
func (ix Interaction) WithoutQuestionBodies() Interaction {
	if slices.ContainsFunc(ix.Questions, func(q Question) bool { return q.Body != "" || q.BodyFormat != "" }) {
		ix.Questions = slices.Clone(ix.Questions)
		for i := range ix.Questions {
			ix.Questions[i].Body, ix.Questions[i].BodyFormat = "", ""
		}
	}
	return ix
}

// cannotUndo: ix's asker said going ahead cannot be undone (an ask_user's reversible false), the card's twin of a
// decision that cannot be undone. A card that said nothing can be.
func (ix Interaction) cannotUndo() bool { return ix.Reversible != nil && !*ix.Reversible }

// QuestionOptionDefer dismisses a triage question without sending an agent reply.
// Other question runtimes do not interpret this triage-only action.
const QuestionOptionDefer = "defer"

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	// GrantsExecute marks an explicit owner choice that unlocks a read-only task's writable continuation.
	// It is honored only for a real owner answer on a task-bound ask_user card that carries no spending,
	// outward-write or irreversible action; ordinary options never grant authority.
	GrantsExecute bool   `json:"grants_execute,omitempty"`
	Action        string `json:"action,omitempty"` // Optional triage intent; empty means a normal answer.
	// Preview is what the option would look like (a mockup, a snippet, a config), as the asker drew it: Claude Code's
	// AskUserQuestion `preview`, which T3 Code passes on too. Plain text the clients show whole, in monospace, under the
	// option; absent when the asker gave none.
	Preview string `json:"preview,omitempty"`
}

type Question struct {
	Question    string           `json:"question"`
	Header      string           `json:"header,omitempty"`
	MultiSelect bool             `json:"multi_select"`
	Options     []QuestionOption `json:"options"`
	// Body is optional manager-owned context displayed before the options. Question alone keys Resolution.Answers.
	Body string `json:"body,omitempty"`
	// BodyFormat opts Body into "markdown"; absent or unrecognized means literal text.
	BodyFormat string `json:"body_format,omitempty"`
	// Recommend is the label of the option the asker recommends (the assistant's ask_user recommend, always one of
	// Options' labels); absent when it recommended none.
	Recommend string `json:"recommend,omitempty"`
}

// QuestionBodyMaxBytes bounds a decoded ask_user body in UTF-8 bytes.
const QuestionBodyMaxBytes = 16 * 1024

// NormalizeQuestionBodyFormat retains the Markdown opt-in and defaults every other format to plain text.
func NormalizeQuestionBodyFormat(format string) string {
	if strings.TrimSpace(format) == "markdown" {
		return "markdown"
	}
	return ""
}

const (
	CodexAnswerBusy   = "codex_answer_busy"
	CodexAnswerGone   = "codex_answer_gone"
	AnswerQueued      = "queued"
	AnswerUnconfirmed = "unconfirmed"
)

// ReviewKind distinguishes independent code review cards from plan and decision second-opinion cards.
type ReviewKind string

const (
	ReviewKindCode     ReviewKind = "code"
	ReviewKindPlan     ReviewKind = "plan"
	ReviewKindDecision ReviewKind = "decision"
)

// GatedCommandRisk is the node's static assessment for display on a permission card.
type GatedCommandRisk string

const (
	GatedCommandRead    GatedCommandRisk = "read"
	GatedCommandWrite   GatedCommandRisk = "write"
	GatedCommandUnknown GatedCommandRisk = "unknown"
)

// ApprovalMessageTargetID is the chat an outward message goes to: a conversation_id or a receive_id.
type ApprovalMessageTargetID string

// ApprovalMessageTargetKind is what kind of chat an outward message goes to. The empty kind is not known.
type ApprovalMessageTargetKind string

const (
	ApprovalMessageTargetGroup ApprovalMessageTargetKind = "group"
	ApprovalMessageTargetDM    ApprovalMessageTargetKind = "dm"
	ApprovalMessageTargetTopic ApprovalMessageTargetKind = "topic"
)

// ApprovalMessagePreview is the human-readable content of one outward message a permission card asks to send.
// Every field is optional; a nil preview means the call could not be parsed unambiguously and the card keeps its
// ordinary detail rendering. It never carries or changes a gate decision.
type ApprovalMessagePreview struct {
	TargetName string                    `json:"target_name,omitempty"` // resolved chat/group/DM name when available
	TargetID   ApprovalMessageTargetID   `json:"target_id,omitempty"`
	TargetKind ApprovalMessageTargetKind `json:"target_kind,omitempty"`
	Mentions   []string                  `json:"mentions,omitempty"`  // extracted @mentions when present
	Body       string                    `json:"body,omitempty"`      // message body preserving newlines
	Truncated  bool                      `json:"truncated,omitempty"` // true only if body exceeded the transport cap
}

// GatedCommandSummary describes the command text examined by a node's command gate. References are clues from
// that text, including mentions in code the gate cannot follow. These fields grant no permission to execute.
type GatedCommandSummary struct {
	Risk         GatedCommandRisk `json:"risk"`
	Script       bool             `json:"script,omitempty"`
	References   []string         `json:"references,omitempty"`
	Interpreters []string         `json:"interpreters,omitempty"`
	LineCount    int              `json:"line_count"`
	LocalFiles   bool             `json:"local_files,omitempty"`
}

type Interaction struct {
	// CanAttachReceipt advertises a tool-result hook for this specific card.
	CanAttachReceipt          bool            `json:"can_attach_receipt,omitempty"`
	TerminalOnly              bool            `json:"terminal_only,omitempty"`
	NodeQuestionID            CodexQuestionID `json:"node_question_id,omitempty"` // hub-assigned original id when two machines report the same native card
	NativeQuestionIndices     []int           `json:"native_question_indices,omitempty"`
	QuestionSourceUnavailable bool            `json:"question_source_unavailable,omitempty"`
	// CanQueueAnswer is advertised by a node that can defer a terminal question without typing.
	CanQueueAnswer bool `json:"can_queue_answer,omitempty"`
	// CanAnswerWorking advertises native question or protocol in-turn delivery.
	CanAnswerWorking bool `json:"can_answer_working,omitempty"`
	// AnswerState owns the delivery phase and its accepted-at timestamp. Its wire adapter preserves the legacy fields.
	AnswerState        AnswerDelivery `json:"-"`
	AnswerWaitReason   string         `json:"answer_wait_reason,omitempty"`
	CanInterruptAnswer bool           `json:"can_interrupt_answer,omitempty"`
	// Manager is the manager it belongs to (docs/assistant/managers.md, "Ownership"); the hub stamps it on what it sends the apps.
	Manager string `json:"manager,omitempty"`
	// Private: a Just me turn raised it (docs/assistant/meeting-minutes.md "Just me"): its push and the Fleet Live
	// Activity say nothing of what it asks, as a health conversation's card, and it never goes to Lark or a channel.
	Private bool   `json:"private,omitempty"`
	ID      string `json:"id"`
	// MirrorOf identifies the authoritative interaction for a display-only copy in another assistant conversation.
	// The hub normalizes its actions to that interaction; it is never a second pending operation or aggregate request.
	MirrorOf string `json:"mirror_of,omitempty"`
	// MirrorMain is manager-owned intent on the authoritative card: it has a main-conversation display copy.
	// It lets reconnects preserve that copy after the preference changes. Nodes cannot declare either mirror field.
	MirrorMain   bool   `json:"mirror_main,omitempty"`
	MachineID    string `json:"machine_id"`
	SessionID    string `json:"session_id"`
	SessionTitle string `json:"session_title,omitempty"`
	TaskTitle    string `json:"task_title,omitempty"` // the task its agent works for (docs/assistant/unified-entry.md), set when sent to clients
	// TodoID is the manager-owned binding of this interaction's creation to a todo. It never follows a later
	// session reassignment; empty on legacy interactions, whose answers cannot be attributed to a todo.
	TodoID    wireids.TodoID `json:"todo_id,omitempty"`
	Cwd       string         `json:"cwd,omitempty"`
	Kind      string         `json:"kind"`
	CreatedAt time.Time      `json:"created_at"`
	ExpiresAt time.Time      `json:"expires_at"`
	// SeenAt is when the user first viewed an owner-only timed card in an app; nil while unseen.
	SeenAt *time.Time `json:"seen_at,omitempty"`
	// SeenTTLSeconds is the countdown length (in seconds) that starts once SeenAt is recorded.
	SeenTTLSeconds int        `json:"seen_ttl_seconds,omitempty"`
	ToolName       string     `json:"tool_name,omitempty"`
	ToolUseID      string     `json:"tool_use_id,omitempty"`
	Questions      []Question `json:"questions,omitempty"`
	Plan           string     `json:"plan,omitempty"`
	// ContextView is optional read-only UI v14 evidence validated and attached by the manager's ask_user tool.
	// Older clients ignore it and still decode the ordinary question and its options.
	ContextView wire.ContextViewJSON `json:"context_view,omitempty"`
	// An explicit independent session review (tool persona_session_review) keeps the report beside its ordinary
	// question-card fallback. Older clients ignore these additive fields and retain every other card's decoding.
	ReviewReport        string          `json:"review_report,omitempty"`
	ReviewCount         *int            `json:"review_count,omitempty"`
	ReviewBlockingCount *int            `json:"blocking_count,omitempty"`
	ReviewerSessionID   string          `json:"reviewer_session_id,omitempty"`
	ReviewerLauncher    string          `json:"reviewer_launcher,omitempty"`
	ReviewerModel       string          `json:"reviewer_model,omitempty"`
	ReviewKind          ReviewKind      `json:"review_kind,omitempty"`
	ReviewContentHash   string          `json:"review_content_hash,omitempty"`
	ToolInput           json.RawMessage `json:"tool_input,omitempty"`
	// GatedCommand is set by the node gate from the submitted command. Runtime-supplied values are discarded.
	GatedCommand *GatedCommandSummary `json:"gated_command,omitempty"`
	// MessagePreview is the outgoing message of a single recognized send/reply call, set by the node gate so the
	// card can show the target, mentions and full body up front. It is display-only and grants nothing; runtime-
	// supplied values are discarded.
	MessagePreview *ApprovalMessagePreview `json:"message_preview,omitempty"`
	// LoopPathsVerified confirms the executing node checked fixed loop operands.
	LoopPathsVerified bool `json:"loop_paths_verified,omitempty"`
	// WorkspaceWriteVerified is set only by the executing node for a native
	// permission request in a writable mode. Older nodes leave it false.
	WorkspaceWriteVerified bool `json:"workspace_write_verified,omitempty"`
	// ReadPathsVerified is set only by the executing node when every path a Bash
	// inspection names stays in its workspace once links resolve. Older nodes leave it false.
	ReadPathsVerified bool `json:"read_paths_verified,omitempty"`
	// ReadOnlyCommand is the manager's proof that the shell command a permission card asks to run only reads
	// (shellread): clients title it as an inspection and allow it in one step. Only the manager sets it, on a node's
	// or Codex's permission card; values from nodes, runtimes and extensions are discarded.
	ReadOnlyCommand bool `json:"read_only_command,omitempty"`
	// ReadPathsUnconfirmed tells the person a card asks that the session level would have allowed this read-only
	// command, but its computer did not confirm every path it reads is in its workspace. Only the manager sets it.
	ReadPathsUnconfirmed bool `json:"read_paths_unconfirmed,omitempty"`
	// PlanThen is the permission mode recorded at a plan-mode start to use after approval; empty on legacy cards.
	PlanThen string `json:"plan_then,omitempty"`
	// EditableText is the outgoing body text an eligible Lark send/reply approval card (Claude Code Bash PreToolUse,
	// a local assistant_environment runtime command gate, or the node's MCP command-gate tool) may let the user edit
	// before allowing. Only those command gates set it; untrusted runtimes and other cards cannot declare it.
	EditableText string `json:"editable_text,omitempty"`
	// SenderOptions lists manager-prepared sender choices for an outbound approval card, and DefaultSender names
	// the initial default matching the owner's configured channel identity (never auto-promoted from bot to user
	// or to another connector's personal option). Only manager-internal outbound send preparation sets these fields;
	// untrusted runtimes, nodes, and hub/extension bridges cannot declare them.
	SenderOptions []SenderOption `json:"sender_options,omitempty"`
	DefaultSender SenderKey      `json:"default_sender,omitempty"`
	// LintReport holds the server-computed deterministic voice and fact lint findings for an outbound approval card.
	// Manager-owned: untrusted runtimes, nodes, and extension bridges cannot declare it.
	LintReport *VoiceLintReport `json:"lint_report,omitempty"`
	// DraftSHA256 is the lowercase hex SHA-256 digest of the canonical outgoing text frozen on this card.
	// Manager-owned: untrusted runtimes, nodes, and extension bridges cannot declare it.
	DraftSHA256 string `json:"draft_sha256,omitempty"`
	// OutwardWrite marks a permission card raised by a trusted connector gate for an outward write acting as
	// the owner (node/larkgate.go). Runtimes cannot declare it (node/runtimes_events.go clears it), and the
	// manager honors it only on permission cards.
	OutwardWrite bool `json:"outward_write,omitempty"`
	// DecisionClass identifies which of the owner's six decision classes this trusted server-produced card
	// belongs to. Runtimes and nodes cannot declare it (node/runtimes_events.go and assistant/fleet_ix.go clear it).
	DecisionClass DecisionClass `json:"decision_class,omitempty"`
	// Format is a script ask's opt-in card rendering. Only "markdown" is emitted; absent keeps literal text.
	Format          string       `json:"format,omitempty"`
	Summary         string       `json:"summary,omitempty"`
	Screen          string       `json:"screen,omitempty"`
	AgentID         string       `json:"agent_id,omitempty"`
	AgentType       string       `json:"agent_type,omitempty"`
	MCPServerName   string       `json:"mcp_server_name,omitempty"`
	MCPConfigSource string       `json:"mcp_config_source,omitempty"`
	Elicitation     *Elicitation `json:"elicitation,omitempty"`
	// CanCancel is advertised when Persona or the runtime can close the question on its own.
	CanCancel bool `json:"can_cancel,omitempty"`
	// CanClarify advertises an assistant-owned prepared approval whose owner may ask a question without resolving it.
	// Only the authoritative creation path sets it; older clients ignore it and keep their existing Allow/Deny behavior.
	CanClarify bool `json:"can_clarify,omitempty"`
	// NoHandBack marks a card that has no interactive computer terminal or UI to hand back to (manager-owned approvals,
	// headless assistant conversations and command gates, and headless ACP companions such as Antigravity (agy),
	// Grok (grok / grok-chat), and the builtin OpenCode companion (opencode, distinct from the opencode-<pid> TUI
	// plugin) where dismiss cancels or denies instead of handing back). Only the manager sets it; absent or false
	// preserves the existing "Leave to computer" action for interactive terminal cards and older hubs.
	NoHandBack bool `json:"no_hand_back,omitempty"`
	// Detachable is a node command gate's request to release its initial hook while the owner decides. The manager
	// honors it only for a permission in one of its assistant conversations with complete input and ExecutionCwd;
	// a later Allow creates a one-time grant for the exact original call rather than executing it in another process.
	Detachable bool `json:"detachable,omitempty"`
	// ContinueApprovalID restricts a fresh command request to the exact one-time grant of this original card.
	ContinueApprovalID ApprovalID `json:"continue_approval_id,omitempty"`
	// WriteOperation is the node command gate's classification for display routing:
	// true only for a known write, never for a GET/HEAD or an unknown command. It
	// does not authorize execution; the ordinary approval path remains the gate.
	WriteOperation bool `json:"write_operation,omitempty"`
	// ExecutionCwd is where this command actually runs, which can differ from the conversation's display directory
	// (Cwd). The node sets it for a detachable command; the manager requires it and includes it in the exact-call grant.
	ExecutionCwd string `json:"execution_cwd,omitempty"`
	// Dialog is the screen's dialog read on the hub (screen interactions); answers name an option and are checked
	// against Dialog.Rev before any key is pressed. Absent when the screen shows no dialog it could read.
	Dialog *dialogwire.Dialog `json:"dialog,omitempty"`
	// Secret: the screen asks for a password. The app takes it in a password field and keeps no copy; the hub never
	// stores what is typed into a terminal card anyway.
	Secret bool `json:"secret,omitempty"`
	// Fields are filled in on the phone before approving (a permission card that needs a password): the values come
	// back in Resolution.Values and never pass through the model. Quick approve (notification buttons, preview
	// cards, the watch, Siri) is off for such cards: they open the form.
	Fields []Field `json:"fields,omitempty"`
	// Resumable: a hook waits on it that reconnects when its node goes away (hub or node restart), so the hub keeps
	// it pending through the gap instead of cancelling it (docs/protocol/protocol.md "Interactions survive restarts").
	Resumable bool `json:"resumable,omitempty"`
	// ApprovalBatchID and ApprovalItemID identify a server-owned exact owner-action proposal. NoExpiry is valid only
	// beside these fields on a resumable proposal created by the manager; it never comes from a node or an app.
	ApprovalBatchID string `json:"approval_batch_id,omitempty"`
	ApprovalItemID  string `json:"approval_item_id,omitempty"`
	OwnerProposal   bool   `json:"owner_proposal,omitempty"`
	NoExpiry        bool   `json:"no_expiry,omitempty"`
	// OwnerApprovalPhrases are display hints for the proposal's reply control.
	// The manager's current settings, not this snapshot, authorize a reply.
	OwnerApprovalPhrases []string `json:"owner_approval_phrases,omitempty"`
	// Agent is who asks when it is not Claude Code: "codex" or "traex" (a card the node read off a Codex TUI,
	// docs/integrations/codex.md "Questions and approvals").
	Agent string `json:"agent,omitempty"`
	// Reason: why the agent asks for this permission, in its words (Codex's "Reason: …").
	Reason string `json:"reason,omitempty"`
	// ContextText is the assistant's own explanation immediately before the call that raised the card
	// (the hook's last_assistant_message), bounded by the node. It lets a detached card show the background
	// without the transcript; clients that have the conversation loaded prefer their own message anchor.
	ContextText string `json:"context_text,omitempty"`
	// AlwaysLabel names what "always allow" does for this request ("don't ask about this command again in this session", in Chinese); a permission card offers it
	// only when set or for Claude.
	AlwaysLabel string `json:"always_label,omitempty"`
	// AgentLabel is what to call Agent when the apps do not know it (a runtime's own name, "DSH"; docs/integrations/runtimes.md),
	// as proto.Session.AgentLabel.
	AgentLabel string `json:"agent_label,omitempty"`
	// AlwaysKeys: what "Always allow in this session" grants on an assistant conversation's permission card, set by the node (a tool,
	// a Codex command or file, a gated write's route). The hub keeps them for the conversation once answered so, and
	// answers a later card whose keys are all kept by itself: the agent's own session rule dies with its process
	// (docs/assistant/assistant.md "Always allow in this session"). Absent on Agents sessions' cards.
	AlwaysKeys []string `json:"always_keys,omitempty"`
	// FamilyKeys are the coarse binary-plus-domain command families the card's "Always allow" grants
	// globally across conversations (for example "lark-cli:base"), set by the node. Unlike AlwaysKeys
	// they are not scoped to this conversation and are checked in assistant_command_families. A message
	// send/reply family is never named here: such calls stay confirmed every time.
	FamilyKeys []string `json:"family_keys,omitempty"`
	// AlwaysHonored is the manager's word on whether an answer of "Always allow" on this permission card is kept
	// (docs/protocol/protocol.md "Always allow"): true when it is (a node's card with AlwaysKeys the manager remembers,
	// a card of its own that says what it keeps in AlwaysLabel), false when nothing would keep it (the manager's other
	// cards: the extensions' tools, persona_settings…), so the apps offer only Allow and Deny. Absent (an older manager,
	// and Agents sessions' cards, whose agent keeps it itself) the apps keep their own rule.
	AlwaysHonored *bool `json:"always_honored,omitempty"`
	// AutoAllowOptions are the "always allow" choices the manager offers on a connector write's card (#30587,
	// docs/protocol/protocol.md "Auto-allow rules"): which scopes and durations an answer with Resolution.AlwaysAllow may
	// pick. Absent: the card offers none, and an AlwaysAllow in the answer is ignored.
	AutoAllowOptions []AutoAllowOption `json:"auto_allow_options,omitempty"`
	// ToolTitle is the tool's name for people in the user's language ("iPhone control" for iphone_do), set by the
	// manager on its own tools' cards and on a node's card for one of Persona's own MCP tools ("Report to supervisor ·
	// Done", #4966); the apps name the tool with it, else with ToolName as before.
	ToolTitle string `json:"tool_title,omitempty"`
	// ToolNameTitle is the tool alone, without what this call does, where ToolTitle says that too ("Report to
	// supervisor" for "Report to supervisor · Done"): what "Always allow" covers, so a line about every call of the
	// tool names it this way. Set by the manager only beside such a ToolTitle; otherwise ToolTitle names the tool.
	ToolNameTitle string `json:"tool_name_title,omitempty"`
	// Delegating: the assistant is deciding whether it may answer this question for the user (agents.delegate,
	// docs/assistant/assistant.md "Assistant answers questions first"); nothing was pushed yet. The card shows in the apps meanwhile, and an answer
	// given there wins.
	Delegating bool `json:"delegating,omitempty"`
	// PushLevel is the hub push-grading urgency for this card ("P0", "P1", "P2"): empty/absent defaults to "P0",
	// while "P1" marks a supervisor-escalated card held for the Needs you list and briefing when grading is on.
	PushLevel string `json:"push_level,omitempty"`
	// Delegate is what the assistant found when it left the question to the user: the context it filled in.
	Delegate *Delegate `json:"delegate,omitempty"`
	// Suggestion: the owner answered this kind of card the same way three times; the card offers a standing rule
	// (rule_suggestion.go). Set by the manager on a question a supervisor passed up; absent otherwise.
	Suggestion *RuleSuggestion `json:"suggestion,omitempty"`
	// Muted says the user muted this agent or its space on the hub. The hub stamps it when answering GET
	// /api/v1/interactions so an answer-only device (the watch) can hide the card and not buzz for it; the phone
	// keeps its own mutes. Absent on older hubs' lists and on the manager's bus copy.
	Muted bool `json:"muted,omitempty"`
	// FoldedUnder is its session's Session.FoldedUnder: the listed session whose chat shows the card when the asking
	// session is a child folded under it (docs/protocol/protocol.md "Session hierarchy"). Set when sent to clients.
	FoldedUnder string `json:"folded_under,omitempty"`
	// FoldedUnderMachineID is its session's Session.FoldedUnderMachineID: the machine of FoldedUnder when the parent
	// lives on another computer; empty when on the same machine. Set beside FoldedUnder when sent to clients.
	FoldedUnderMachineID string `json:"folded_under_machine_id,omitempty"`
	// FoldedAs is its session's Session.FoldedAs: "worker" when the asking session is a tab's worker folded under its
	// lead (#5180), "side" when it is a side session (#7944). Set beside FoldedUnder when sent to clients.
	FoldedAs string `json:"folded_as,omitempty"`
	// FoldedSide is its session's Session.FoldedSide: the side session whose chat the card is in when the asking
	// session folds through one and is not that side (#7944). Set beside FoldedUnder when sent to clients.
	FoldedSide string `json:"folded_side,omitempty"`
	// Deadline is when an ask_user's questions take their recommended options by default (when Reversible) or are
	// reminded again (when not); absent without one. Reversible is whether the asker said going ahead can be undone;
	// absent when it did not say. Both are the asker's own words, kept on the card for the history
	// (docs/protocol/protocol.md "Decision fields").
	Deadline *time.Time `json:"deadline,omitempty"`
	// Reversible: see Deadline.
	Reversible *bool `json:"reversible,omitempty"`
}

// Delegate is the assistant's context on a question it left to the user (Interaction.Delegate): it is a red line or
// about the goal itself, or the assistant could not tell.
type Delegate struct {
	Links     []TodoCardLink `json:"links,omitempty"`
	What      string         `json:"what,omitempty"`      // what this is about, in a line
	WhyNow    string         `json:"why_now,omitempty"`   // why the agent asks now
	Recommend string         `json:"recommend,omitempty"` // the answer it recommends (an option's label when there is one)
	Cost      string         `json:"cost,omitempty"`      // what not taking the recommendation costs
	Reason    string         `json:"reason,omitempty"`    // why it is the user's to answer
	Deadline  *time.Time     `json:"deadline,omitempty"`  // by when: 24 hours, or the card's expiry when that is sooner
}

// Field is one input of a card (Interaction.Fields).
type Field struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Placeholder string `json:"placeholder,omitempty"`
	Secret      bool   `json:"secret,omitempty"` // a password: a secure field, redacted in the history
	Optional    bool   `json:"optional,omitempty"`
}

// SenderKey identifies one sender option on an outbound approval card ("<connector>:<option_key>").
type SenderKey string

// OutboundIdentity names whether an outbound sender option sends as a bot or as the owner's own account.
type OutboundIdentity string

const (
	OutboundIdentityBot  OutboundIdentity = "bot"
	OutboundIdentityUser OutboundIdentity = "user"
)

// OutboundChatScope describes which conversation window an outbound sender option delivers into.
type OutboundChatScope string

const (
	OutboundChatScopeGroup   OutboundChatScope = "group"
	OutboundChatScopeOwnerDM OutboundChatScope = "owner_dm"
	OutboundChatScopeBotDM   OutboundChatScope = "bot_dm"
	OutboundChatScopeUnknown OutboundChatScope = "unknown"
)

// SenderOption is one manager-prepared sender choice shown on an outbound approval card.
type SenderOption struct {
	Key               SenderKey         `json:"key"`
	Label             string            `json:"label"`
	Detail            string            `json:"detail,omitempty"`
	Connector         string            `json:"connector"`
	Identity          OutboundIdentity  `json:"identity"`
	ChatScope         OutboundChatScope `json:"chat_scope,omitempty"`
	Disabled          bool              `json:"disabled,omitempty"`
	UnavailableReason string            `json:"unavailable_reason,omitempty"`
	Hint              string            `json:"hint,omitempty"`
}

// Elicitation carries the hook's original schema or URL without interpreting its fields.
type Elicitation struct {
	Mode            string          `json:"mode"`
	Message         string          `json:"message"`
	RequestedSchema json.RawMessage `json:"requested_schema,omitempty"`
	URL             string          `json:"url,omitempty"`
	ID              string          `json:"elicitation_id,omitempty"`
}

// PlanAfterMode is a valid mode to apply after a plan, or "" when a card from another or older source names no
// supported following mode. In particular plan itself is not a following mode; unknown values keep legacy behavior.
func PlanAfterMode(mode string) string {
	if mode == "plan" || !slices.Contains(PermissionModes, mode) {
		return ""
	}
	return mode
}

// ReasonDetachedApproved marks an original replay with a separately claimable continuation.
const ReasonDetachedApproved = "detached_approved"

// ApprovalID identifies an approval card for detached grant continuation.
type ApprovalID string

type Resolution struct {
	// AttachReceipt confirms the manager left delivery to the advertised result hook.
	AttachReceipt bool `json:"attach_receipt,omitempty"`
	// ModeActor is manager-authenticated display provenance for a plan mode change; callers cannot set it.
	ModeActor *ModeActor `json:"mode_actor,omitempty"`
	// Cancel discards only this question, without supplying answers or interrupting the task.
	Cancel   bool              `json:"cancel,omitempty"`
	Action   string            `json:"action,omitempty"`
	Content  map[string]any    `json:"content,omitempty"`
	Answers  map[string]string `json:"answers,omitempty"`
	Approve  *bool             `json:"approve,omitempty"`
	Mode     string            `json:"mode,omitempty"`
	Feedback string            `json:"feedback,omitempty"`
	Allow    *bool             `json:"allow,omitempty"`
	// ReceiptMessage is the complete, localized, actor-attributed receipt for a card outcome. On a plan or
	// permission denial the node hook feeds it to the child Agent as the tool-error text. Successful answers use the
	// negotiated tool-result hook or a separate manager notice.
	// Absent on resolutions from older managers; newer nodes fall back to their legacy composition.
	ReceiptMessage string `json:"receipt_message,omitempty"`
	Always         bool   `json:"always,omitempty"`
	// AlwaysAllow is the owner's pick of one of the card's AutoAllowOptions on an Allow (#30587): the manager allows
	// this write and makes the auto-allow rule (or, for an extension that keeps its own lease, runs the write with
	// always_allow). Only the owner's own answer on a device carries it.
	AlwaysAllow *AutoAllowChoice `json:"always_allow,omitempty"`
	Message     string           `json:"message,omitempty"`
	// EditedText is the replacement body text on a plain Allow of an editable_text card, and nothing else in the
	// answer: no route, target, recipients, tool or other arguments can be changed from the card.
	EditedText string `json:"edited_text,omitempty"`
	// EditedFrom carries the card's original editable_text when a detached one-shot continuation grant is consumed by
	// an already-substituted retry input, so the node can preserve audit metadata without double-applying the edit.
	// Only the manager sets it; external answer routes clear it.
	EditedFrom string `json:"edited_from,omitempty"`
	// SelectedSender names the SenderOption.Key chosen by the owner when allowing a card with SenderOptions.
	SelectedSender SenderKey `json:"selected_sender,omitempty"`
	// AckHardBlocks records that the owner explicitly acknowledged voice-lint hard blocks before allowing an outbound send.
	AckHardBlocks bool `json:"ack_hard_blocks,omitempty"`
	// ApprovedTextSHA256 is the lowercase hex SHA-256 digest of the exact approved outgoing text shown to the owner.
	ApprovedTextSHA256 string `json:"approved_text_sha256,omitempty"`
	// EditReason optionally classifies why the owner edited or declined an outbound draft.
	EditReason VoiceLintEditReason `json:"edit_reason,omitempty"`
	Keys       []string            `json:"keys,omitempty"`
	Text       string              `json:"text,omitempty"`
	// AnsweredBy is who answered when it was not the user in the app: AnsweredByAssistant for a question the
	// assistant answered on their behalf (docs/assistant/assistant.md), AnsweredByTerminal for a terminal-decided
	// dismissal, and AnsweredByDefault for recommended options taken at a deadline. Absent when the user answered.
	AnsweredBy string `json:"answered_by,omitempty"`
	// Late: the history's record of an answer that came after the card expired: the user's own answer on the to-do the
	// question became, or its recommendation taken at its deadline (AnsweredByDefault). The card stays "expired".
	Late bool `json:"late,omitempty"`
	// Reason is why the assistant answered so (AnsweredByAssistant): the Y of "Answered by the assistant: X, because Y".
	// With Dismiss and no AnsweredBy it is why the card was dismissed (DismissedInChat).
	Reason string `json:"reason,omitempty"`
	// Remembered marks an allow the manager gave from an "Always allow in this session" it had kept (or that a card
	// answered meanwhile covers), not from an answer to this card: the node's sent-as-user ledger records such a write
	// as conversation_always, not as a card (docs/extensions/connectors.md "Sent as the user"). Only the manager sets it; an
	// answer from an app or a channel never carries it. An older manager does not send it.
	Remembered bool `json:"remembered,omitempty"`
	// PreKeys go in before Text (Keys after it): pick "Type something." by its number, type the answer, enter.
	PreKeys []string `json:"pre_keys,omitempty"`
	Dismiss bool     `json:"dismiss,omitempty"`
	// Option answers a screen dialog by its option's key (Interaction.Dialog): the keys are worked out where they are
	// pressed, from the screen as it is then (Text goes with a type_something option).
	Option string `json:"option,omitempty"`
	// Options answer a multi-select screen dialog (Dialog.Multi): the keys of the options to have checked when it is
	// sent, the rest unchecked; Text is its free-text field (empty: left unchecked).
	Options []string `json:"options,omitempty"`
	// Pending marks a non-final dismissal of a detachable command's initial hook: the owner has not decided, nothing
	// ran, and the card remains pending. The originating conversation receives the final outcome separately.
	Pending bool `json:"pending,omitempty"`
	// ApprovalID identifies the authoritative card behind a pending result or a consumed one-time continuation grant.
	// It is empty on an ordinary answer to the card currently being waited on.
	ApprovalID string `json:"approval_id,omitempty"`
	// Values are the card's Fields as filled in on the phone, by key.
	Values map[string]string `json:"values,omitempty"`
}
