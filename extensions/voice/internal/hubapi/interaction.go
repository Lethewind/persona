package hubapi

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Interaction kinds.
const (
	IxQuestion    = "question"
	IxPlan        = "plan"
	IxPermission  = "permission"
	IxScreen      = "screen"
	IxElicitation = "elicitation"
)

// AskedWithoutWaiting: ix is the assistant's ask_user raised with wait false (#4928, docs/assistant/assistant.md
// "Asking without holding the turn"): its turn ended when the card went up, so no turn is held behind it. It is the
// one ask_user card that is Resumable (a waiting one lives in the manager's memory and is not).
func (ix Interaction) AskedWithoutWaiting() bool { return ix.ToolName == "ask_user" && ix.Resumable }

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

// QuestionOptionDefer dismisses a triage question without sending an agent reply.
// Other question runtimes do not interpret this triage-only action.
const QuestionOptionDefer = "defer"

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Action      string `json:"action,omitempty"` // Optional triage intent; empty means a normal answer.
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
}

// ReviewKind distinguishes independent code review cards from plan and decision second-opinion cards.
type ReviewKind string

const (
	ReviewKindCode     ReviewKind = "code"
	ReviewKindPlan     ReviewKind = "plan"
	ReviewKindDecision ReviewKind = "decision"
)

type Interaction struct {
	ID           string     `json:"id"`
	MachineID    string     `json:"machine_id"`
	SessionID    string     `json:"session_id"`
	SessionTitle string     `json:"session_title,omitempty"`
	Cwd          string     `json:"cwd,omitempty"`
	Kind         string     `json:"kind"`
	CreatedAt    time.Time  `json:"created_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	ToolName     string     `json:"tool_name,omitempty"`
	ToolUseID    string     `json:"tool_use_id,omitempty"`
	Questions    []Question `json:"questions,omitempty"`
	Plan         string     `json:"plan,omitempty"`
	// An explicit independent session review (tool persona_session_review) keeps the report beside its ordinary
	// question-card fallback. Older clients ignore these additive fields and retain every other card's decoding.
	ReviewReport      string          `json:"review_report,omitempty"`
	ReviewKind        ReviewKind      `json:"review_kind,omitempty"`
	ReviewContentHash string          `json:"review_content_hash,omitempty"`
	ToolInput         json.RawMessage `json:"tool_input,omitempty"`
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
	// Format is a script ask's opt-in card rendering. Only "markdown" is emitted; absent keeps literal text.
	Format  string `json:"format,omitempty"`
	Summary string `json:"summary,omitempty"`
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
	// Agent is who asks when it is not Claude Code: "codex" or "traex" (a card the node read off a Codex TUI,
	// docs/integrations/codex.md "Questions and approvals").
	Agent string `json:"agent,omitempty"`
	// Reason: why the agent asks for this permission, in its words (Codex's "Reason: …").
	Reason string `json:"reason,omitempty"`
	// AgentLabel is what to call Agent when the apps do not know it (a runtime's own name, "DSH"; docs/integrations/runtimes.md),
	// as proto.Session.AgentLabel.
	AgentLabel string `json:"agent_label,omitempty"`
	// Delegating: the assistant is deciding whether it may answer this question for the user (agents.delegate,
	// docs/assistant/assistant.md "Assistant answers questions first"); nothing was pushed yet. The card shows in the apps meanwhile, and an answer
	// given there wins.
	Delegating bool `json:"delegating,omitempty"`
	// Deadline is when an ask_user's questions take their recommended options by default (when Reversible) or are
	// reminded again (when not); absent without one. Reversible is whether the asker said going ahead can be undone;
	// absent when it did not say. Both are the asker's own words, kept on the card for the history
	// (docs/protocol/protocol.md "Decision fields").
	Deadline *time.Time `json:"deadline,omitempty"`
}

// Field is one input of a card (Interaction.Fields).
type Field struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Secret bool   `json:"secret,omitempty"` // a password: a secure field, redacted in the history
}

// SenderKey identifies one sender option on an outbound approval card ("<connector>:<option_key>").
type SenderKey string

// OutboundIdentity names whether an outbound sender option sends as a bot or as the owner's own account.
type OutboundIdentity string

const (
	OutboundIdentityBot  OutboundIdentity = "bot"
	OutboundIdentityUser OutboundIdentity = "user"
)

// SenderOption is one manager-prepared sender choice shown on an outbound approval card.
type SenderOption struct {
	Key               SenderKey        `json:"key"`
	Label             string           `json:"label"`
	Detail            string           `json:"detail,omitempty"`
	Identity          OutboundIdentity `json:"identity"`
	Disabled          bool             `json:"disabled,omitempty"`
	UnavailableReason string           `json:"unavailable_reason,omitempty"`
}

type Resolution struct {
	// Cancel discards only this question, without supplying answers or interrupting the task.
	Cancel   bool              `json:"cancel,omitempty"`
	Action   string            `json:"action,omitempty"`
	Content  map[string]any    `json:"content,omitempty"`
	Answers  map[string]string `json:"answers,omitempty"`
	Approve  *bool             `json:"approve,omitempty"`
	Mode     string            `json:"mode,omitempty"`
	Feedback string            `json:"feedback,omitempty"`
	Allow    *bool             `json:"allow,omitempty"`
	Message  string            `json:"message,omitempty"`
	Keys     []string          `json:"keys,omitempty"`
	Text     string            `json:"text,omitempty"`
	// Reason is why the assistant answered so (AnsweredByAssistant): the Y of "Answered by the assistant: X, because Y".
	// With Dismiss and no AnsweredBy it is why the card was dismissed (DismissedInChat).
	Reason  string `json:"reason,omitempty"`
	Dismiss bool   `json:"dismiss,omitempty"`
	// Option answers a screen dialog by its option's key (Interaction.Dialog): the keys are worked out where they are
	// pressed, from the screen as it is then (Text goes with a type_something option).
	Option string `json:"option,omitempty"`
	// Options answer a multi-select screen dialog (Dialog.Multi): the keys of the options to have checked when it is
	// sent, the rest unchecked; Text is its free-text field (empty: left unchecked).
	Options []string `json:"options,omitempty"`
	// Values are the card's Fields as filled in on the phone, by key.
	Values map[string]string `json:"values,omitempty"`
}
