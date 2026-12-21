package modelswitch

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// Execution is the per-turn execution metadata the switch and recovery
// machines read. It is the same value the node root embeds as modelExecution;
// the root-only process handles (startEcho, taskSpace, launcherGuessed) stay in
// the root struct. The unexported name plus the Execution alias keeps the
// package's exported-record count at zero while field access is unchanged.
type execution struct {
	ModelAliases  *proto.ModelAliases `json:"-"`
	ExplicitModel string              `json:"-"`
	Source        modelhttp.Source    `json:"ModelSource,omitzero"`

	CodexEffortFallback string `json:"-"`
	Strict              bool   `json:",omitempty"` // scheduled execution never substitutes another model or agent
	TaskInstructions    string `json:"-"`
	TaskAttachments     string `json:"-"`
	CompactHandoffID    string `json:"-"`
	Model               string
	Effort              string
	Orchestrator        *proto.OrchestratorConfig `json:"-"`
	// Exec is the spec this turn runs and its wire values (proto.ExecTurn, the send's "exec"), from a hub that sends
	// one; Model and Effort are then its wire values (withExec). Not part of the fingerprint: Model and Effort are.
	Exec *proto.ExecTurn `json:"-"`
	// Speed is a one-shot Agent start choice, resolved only against the actual terminal dispatch. FastMode is the
	// Claude Code form. Neither is kept as process state or included in the execution fingerprint.
	Speed    string `json:"-"`
	FastMode bool   `json:"-"`
	// ServiceTier is a one-shot native speed request for a new Codex conversation or Agent start. It is consumed before
	// the first turn, never kept as process state or included in the execution fingerprint.
	ServiceTier string `json:"-"`
	UseEffort   bool
	Fingerprint string
	// ProcFingerprint is the hub's proc_fingerprint: Fingerprint without the model, the effort and the launcher's
	// model list, what processKey keys a process by ("" from an older hub: Fingerprint). Not in a fingerprint itself.
	ProcFingerprint string `json:"-"`
	Ultracode       *bool  `json:"-"` // explicit TUI start request; never a default or execution fingerprint
	// PlanThen: the permission mode a start in plan mode goes on in once its plan is approved (planthen.go); never
	// part of a fingerprint.
	PlanThen        string `json:"-"`
	EnforceReadonly bool   `json:"-"` // hub-resolved readonly capability; enforced in PreToolUse regardless of mode
	// Runtime preserves an external request's raw value for admission only. Ordinary conversations always use the CLI.
	Runtime string `json:"-"`
	// StartupContext belongs to the current send's startup only and is cleared before recording a process model.
	StartupContext context.Context               `json:"-"`
	CacheKeepalive *assistantwire.CacheKeepalive `json:",omitempty"`
	IsMain         bool                          `json:",omitempty"`
	// IsLeader: the manager attests this is a current direction lead (assistant.leaders). It is
	// the authoritative gate for the lead's idle/unattended-delivery compaction state; unlike a
	// carried policy it cannot be set by a caller. It is role metadata, not a process launch
	// setting, so it never enters the fingerprint (a lead's window already keys the process) and
	// a role change does not restart it; the persisted sessionState.IsLeader survives restarts.
	IsLeader bool `json:"-"`
	// FollowsSetting: a leader/background supervisor conversation the manager sends with the main chat's model
	// setting (#7824). With IsMain it identifies conversations that must keep their configured model;
	// worker Agent conversations have neither flag.
	FollowsSetting     bool   `json:",omitempty"`
	ConfigDir          string `json:"-"` // a conversation's directory, not its model; retained across process restarts
	RequireClaudeHooks bool   `json:"-"` // confirmed takeover must load the managed terminal hooks
	// MainCompactWindow: the compaction window the manager holds the main conversation (sent with is_main) and each leader
	// conversation to (assistant.main_compact_window, #7314, #15318); 0 (another conversation, a guest, an unsupported
	// unmanaged launcher such as Codex or an external adapter, an older manager, the setting at 0) leaves the launcher's
	// (assistantCompactionPolicy). Omitted when 0, so a fingerprint from before it stays the same.
	MainCompactWindow int `json:",omitempty"`
	// SupervisionInstructions is manager-authorized role policy, never task or event data.
	// It changes the execution fingerprint so a role change resumes in a fresh process.
	SupervisionInstructions string                        `json:",omitempty"`
	SupervisionResolved     bool                          `json:"-"`
	SupervisionRole         assistantwire.SupervisionRole `json:"-"`
	SupervisionRoleResolved bool                          `json:"-"`
	// DirectLeader: the manager names this leader for the direct launch (direct_leader; direct_prompt.go directRole).
	DirectLeader bool `json:"-"`
	// StyleInstructions is the manager's tone card block for this conversation (style_instructions): wording only,
	// joined after the supervision policy into the one system-layer text (systemLayer). Omitted when empty, so a
	// conversation without a card keeps every fingerprint it had; a change alone never refuses a send.
	StyleInstructions string `json:",omitempty"`
	StyleResolved     bool   `json:"-"`
	// Origin is the conversation's manager-recorded source. It is authorization metadata, not a model choice, but its
	// Inbox/ordinary class changes Claude's built-in tool list. The fingerprint uses that class so a real policy change
	// gets a new process while ordinary aliases (for example user and empty) do not restart an identical tool policy.
	Origin string `json:",omitempty"`
	// OriginKnown distinguishes a manager's explicit ordinary (empty-origin) decision from a pre-upgrade record whose
	// origin is unknown. It is likewise authorization metadata and never changes the execution fingerprint.
	OriginKnown             bool `json:"-"`
	TurnResumeToolsDisabled bool `json:"-"`
	// InboxPermissionMode is the manager-only AI-twin choice, carried separately from caller-controlled mode. It is
	// per-send authorization metadata, never a model fingerprint or a persisted process setting.
	InboxPermissionMode string `json:"-"`
	// DefaultPermissionMode is the manager's current default, not a per-conversation choice. PermissionModeExplicit
	// distinguishes an explicit generic mode on a start/send; neither changes the execution fingerprint.
	DefaultPermissionMode  string `json:"-"`
	PermissionModeExplicit bool   `json:"-"`
	// OriginDecisionRequired marks the RPC and autonomous-resume entries that must fail closed on a legacy unknown
	// origin. Trusted in-process model plumbing may carry an existing execution without setting this per-entry gate.
	OriginDecisionRequired bool `json:"-"`
	// Public: this message answers in someone else's chat. Per message, never persisted or included in the execution
	// fingerprint; assistantSend leaves the owner's live snapshot out of this input.
	Public bool `json:"-"`
	// Interject: a message this one carries, sent while the conversation answers, moves its foreground work to the
	// background (assistant_interject.go). Per message, never part of the fingerprint.
	Interject bool `json:"-"`
	// Interactive: run a Claude conversation as interactive Claude Code instead of claude -p (assistant_tui.go), the
	// assistant's claude_interactive setting. Part of the fingerprint, so a change resumes an idle conversation in a
	// new process; omitted when off, so fingerprints from before it stay the same.
	Interactive bool `json:",omitempty"`
	// TUISubmitConfirm is the manager's tui_submit_confirm value for the
	// interactive bridge; nil means the default (dual-evidence confirmation on),
	// an explicit false rolls back to the legacy box-only check. Per send.
	TUISubmitConfirm *bool `json:"-"`
	// NewModelChoice classifies this request against the previous recovery chain. It is per-turn provenance, never
	// persisted or included in the execution fingerprint, and is committed only when the input is delivered.
	NewModelChoice bool `json:"-"`
	// PersistedModel marks a model restored from sessionState.Model when the caller supplied no model choice on this
	// turn (for example after cross-engine launcher fallback cleared options). Per-turn provenance only: never
	// persisted or included in the execution fingerprint.
	PersistedModel bool `json:"-"`
	// FromRecovery marks a model chosen by automatic recovery or a temporary fallback hold rather than an explicit
	// user/hub choice. Per-turn provenance only: never persisted or included in the execution fingerprint.
	FromRecovery bool `json:"-"`
	// SecretTicket: the hand-off a new Claude Code start puts in its environment (secretenv.go). Per start, never
	// part of a fingerprint, never kept for a resume.
	SecretTicket string `json:"-"`
	// External is a manager-resolved, explicit main-chat pick. Nil preserves older fingerprints.
	External *proto.ExternalExecution `json:",omitempty"`
	// Goal: a /goal typed after the first message of a new Claude Code or Codex start is in (startgoal.go,
	// codex_start_goal.go). Per start, never part of a fingerprint, never kept for a resume.
	Goal string `json:"-"`
	// InPane is session.start's in_pane: a failed start's kept tab to start in (startremedy.go).
	InPane string `json:"-"`
}

// Execution is the exported alias of execution.
type Execution = execution
