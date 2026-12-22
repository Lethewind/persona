package hubapi

import (
	"time"
)

// Session statuses mirror herdr agent states, plus offline for transcripts with no live agent.
const (
	StatusIdle    = "idle"
	StatusWorking = "working"
	StatusBlocked = "blocked"
	StatusDone    = "done"
	StatusUnknown = "unknown"
	StatusOffline = "offline"
	// StatusInterrupted: it was running in a pane when the node restarted, which took herdr's panes with it. The
	// conversation is still resumable (session.start with resume) but nothing carries it on until the user says so
	// (#1917, interrupted.go in the node).
	StatusInterrupted = "interrupted"
)

// Unified agent states (docs/protocol/agent-states.md).
const (
	StateNeedsYou = "needs_you" // waiting for the user: a question, plan, permission or any TUI dialog
	StateWorking  = "working"
	StateUnread   = "unread" // finished, result not looked at yet
	StateIdle     = "idle"   // finished and seen, ready for input
	StateOffline  = "offline"
	StateUnknown  = "unknown"
)

// Session is one row of a computer's list. Rows are copied one at a time all over the hub, the manager and the node,
// so the size matters: its bools sit next to other bools, several to an 8-byte word, which keeps a row inside Go's
// 1,536-byte size class (TestSessionFitsItsSizeClass). A bool between two wider fields takes a word to itself.
type Session struct {
	MachineID      string               `json:"machine_id"`
	SessionID      string               `json:"session_id"`
	SourceKind     string               `json:"source_kind,omitempty"`
	ReadOnlyReason string               `json:"read_only_reason,omitempty"`
	Capabilities   *SessionCapabilities `json:"capabilities,omitempty"`
	Assistant      bool                 `json:"assistant"` // runs in the assistant directory (the app's "Chat" tab)
	Title          string               `json:"title"`
	Cwd            string               `json:"cwd"`
	Status         string               `json:"status"`
	// Agent is the coding agent in the pane: "claude" (also when empty, from older nodes) or "codex"; for a session a
	// runtime lists (docs/integrations/runtimes.md), the agent it says it runs ("dsh").
	Agent string `json:"agent,omitempty"`
	// AgentLabel is what the apps call the agent when they do not know it themselves: a runtime's own name ("DSH").
	// Empty for the agents the apps know (Claude Code, Codex, a compatible CLI).
	AgentLabel string `json:"agent_label,omitempty"`
	Model      string `json:"model,omitempty"`
	// Origin is who opened an assistant conversation and OriginRef what of (docs/protocol/protocol.md"Assistant conversation origins"):
	// user, channel, inbox, task, spawned, lark_agent, extension; "" is the user's. Set by the manager's fleet from
	// the assistant's snapshot (internal/assistant/fleet.go).
	Origin    string `json:"origin,omitempty"`
	OriginRef string `json:"origin_ref,omitempty"`
	// Compaction describes standalone context maintenance, such as /compact or an idle compaction.
	// The node may retain the completed run after it settles (docs/assistant/assistant.md "Manual compaction").
	Compaction *Compaction `json:"compaction,omitempty"`
	// State is the unified agent state the apps render (needs_you, working, unread, idle, offline, unknown),
	// computed by the hub from the host status, pending interactions and whether the user has seen the result.
	State string `json:"state"`
	// Starting: Persona is opening its tab and waiting for claude (node/starting.go); messages sent now go in once it is
	// ready.
	Starting bool `json:"starting,omitempty"`
	// Quiet: the agent works (or worked) for a quiet task, one the main conversation opened while the user wanted
	// those told only there (#1731): set by the hub, also once the task is done. Clients leave it out of task
	// notifications and global badges; the Agents page shows it as always.
	Quiet bool `json:"quiet,omitempty"`
	// StateSince is when the agent entered its current state, as the hub saw it (the hub restarting resets it):
	// lists sort "Working" by it, since updated_at moves on every step.
	StateSince time.Time `json:"state_since,omitempty"`
	// Queued is input typed while the agent works, waiting to be taken (shown above the composer, not in the chat).
	Queued []string `json:"queued,omitempty"`
	// Background lists commands / agents Claude started in the background that have not reported back yet
	// (the TUI's "2 shells still running").
	Background []BackgroundTask `json:"background,omitempty"`
	// Subagents the agent launched (Agent / Task tool); each one's transcript is the session "<id>@<agent id>".
	Subagents []Subagent `json:"subagents,omitempty"`
	// Goal is the goal the agent works toward, when one is set (Claude Code's /goal, a Codex thread goal; docs/integrations/agent-goal.md).
	Goal *GoalInfo `json:"goal,omitempty"`
	// Plan is the agent's own task list (Claude Code's TodoWrite, or TaskCreate / TaskUpdate), when it keeps one: how far
	// along it is and the step in progress (docs/integrations/agent-goal.md "Plan"). Absent for Codex and for runtimes
	// whose conversation is not a Claude transcript on the node.
	Plan      *PlanInfo `json:"plan,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	LastText  string    `json:"last_text,omitempty"`
	// Asks is what the agent's last reply asks the user, when its closing words put a question or a decision to
	// them (transcript.AskOf, #5096): read by the node off the whole reply, since LastText is only its beginning.
	Asks string `json:"asks,omitempty"`
	// TurnError: the agent's latest turn ended in a model API error (the connection lost mid-response, overloaded,
	// rate limited, the model service down…). The node sets it when the agent's own record says the turn failed
	// (Codex: a rollout's task_complete.error, an app-server's failed turn, #2185); otherwise the hub reads it off the
	// last words, as Claude Code writes them ("API Error: …"). The hub keeps it only while the agent is stopped: empty
	// while it works or when the turn ended normally. The task it works for is interrupted, not done
	// (docs/assistant/todos.md "State calculation rules", #1516).
	TurnError string `json:"turn_error,omitempty"`
	// TurnErrorKind is what the agent's record says of TurnError, when it says (Claude Code's error field, Codex's
	// error kinds): TurnErrorTransient (worth a "Continue"), TurnErrorUser (the user must act), TurnErrorUsageLimit
	// (a subscription's usage limit, until it resets), or TurnErrorUnrecoverable (the conversation is invalid).
	// The hub's permanent-error classification overrides a generic runtime kind; empty: read off the text.
	// Or the hub's own word on a task Agent's turn that had no output at all
	// (SilentTurnKind: TurnErrorNoOutput, TurnErrorStopped), with TurnError
	// the sentence for it in the user's language (#10187).
	TurnErrorKind string `json:"turn_error_kind,omitempty"`
	// TurnErrorCode says what is wrong when the hub or node can tell from TurnError (docs/assistant/onboarding.md 5.2):
	// one of the TurnError* values below, for a client fix card (sign in, the key, the model) or for upstream-stall
	// visibility (TurnErrorUpstreamUnavailable). Empty: not known.
	TurnErrorCode string `json:"turn_error_code,omitempty"`
	// Work is where the session stands in its work (docs/assistant/agent-work.md): working, blocked on a named precondition, or
	// done, with a line saying what it waits for or what it concluded. Set by the hub; absent before the hub has
	// triaged a stopped session's turn.
	Work *WorkState `json:"work,omitempty"`
	// Activity says what the agent is doing when its latest step is a tool call no text came after ("running tests",
	// "reading tasks.go", "waiting for CI", transcript.Activity), and ActivityAt when that call started: while an agent only runs
	// tools its last_text stays put for minutes, and a task card showing it looked stuck. Empty once it writes text.
	Activity string `json:"activity,omitempty"`
	// Rev changes whenever the transcript does (its size): the app pulls new items for every session whose rev
	// differs from what it has, without opening it. Changes travel as the light `revs` event.
	Rev                 int64  `json:"rev,omitempty"`
	PendingInteractions int    `json:"pending_interactions"`
	Topic               string `json:"topic,omitempty"`
	// Host is the engine host the session lives in (#2576): the kind of its pane (herdr, herdr-core, orca, botmux) or
	// paseo for the Paseo runtime's; empty for transcripts with no live host and for other runtimes. The apps label a
	// row with it when the machine enables more than one host.
	Host string `json:"host,omitempty"`
}

// Session.TurnErrorKind values.
const (
	TurnErrorTransient     = "transient"     // the model service failed for a moment: worth a "Continue"
	TurnErrorUser          = "user"          // sign-in, context window, the model…: the user must act
	TurnErrorUsageLimit    = "usage_limit"   // a subscription's usage limit: it goes on once the limit resets (TurnErrorResetsAt)
	TurnErrorUnrecoverable = "unrecoverable" // this conversation cannot continue; start a new one
	// The hub's word on a task Agent's turn that ended with no reply, tool call or image (#2349, #10187): no error the
	// model service reported, and no "Done" either.
	TurnErrorNoOutput = "no_output" // the model service answered nothing: interrupted, worth a "Continue"
	TurnErrorStopped  = "stopped"   // Persona's own Stop interrupted it (its conversation was stopped): the owner's to go on with
)

// SilentTurnKind: kind is the hub's word on a turn with no output (TurnErrorNoOutput, TurnErrorStopped), not an error
// the model service reported: nothing for Session Triage to ask the user about or to continue by itself.
func SilentTurnKind(kind string) bool { return kind == TurnErrorNoOutput || kind == TurnErrorStopped }

// Session.TurnErrorCode values (docs/assistant/onboarding.md 4.6).
const (
	TurnErrorNotLoggedIn              = "not_logged_in"              // Claude Code on that machine is not signed in
	TurnErrorAuthFailed               = "auth_failed"                // the key or token was refused or has expired
	TurnErrorModelRoute               = "model_route"                // the model name is not one the service or gateway knows
	TurnErrorRateLimited              = "rate_limited"               // too many requests, or a usage limit
	TurnErrorModelFallbackUnavailable = "model_fallback_unavailable" // a refusal selected a model the service cannot use
	TurnErrorCompactionSealed         = "compaction_sealed"          // native context is encrypted to another account
	// TurnErrorToolSearchUnsupported: the gateway refused Claude Code's on-demand tool loading (tool search, #10365). The
	// node now starts that launcher and model with every tool loaded, so a retry works: not the user's to fix.
	TurnErrorToolSearchUnsupported = "tool_search_unsupported"
	// TurnErrorUpstreamUnavailable: the model gateway reported an exhausted upstream account pool, or the session hit >= 2
	// consecutive upstream 5xx turns with no assistant progress in between (#13372). Visibility label: TurnErrorKind stays
	// transient unless another rule marks it.
	TurnErrorUpstreamUnavailable = "upstream_unavailable"
	// TurnErrorCapacityUnavailable: the upstream model service temporarily has no capacity for the requested model
	// (such as Antigravity HTTP 503 "No capacity available for model ..."; #26409). TurnErrorKind stays transient;
	// the hub applies short per-model capacity cooldowns, rotates across healthy accounts or candidates, and surfaces
	// a capacity-queued status instead of an unclassified step error.
	TurnErrorCapacityUnavailable = "capacity_unavailable"
	// TurnErrorImagesTooLarge: accumulated pictures in the conversation exceed the model API's size, count or dimension
	// limit (#13045). Compacting the conversation clears older pictures so the failed turn can be sent again.
	TurnErrorImagesTooLarge = "images_too_large"
	// TurnErrorContextTooLong: the conversation's input (prompt, messages or tool history) exceeds the model or
	// gateway's context-length ceiling, including gateway forms such as "prompt length <N> exceeds max length <M>"
	// (#24951). Compacting the conversation or starting a new one is the recovery; the node also heals a trailing
	// overflow turn from the Claude Code transcript before a compaction. Like images_too_large it is a user error
	// with no automatic Continue or retry.
	TurnErrorContextTooLong = "context_too_long"
	// TurnErrorRuntimeStepDesync: the agent runtime itself cancelled the turn's queued tool steps and then failed on them
	// (agy 1.5.19's "expected pending tool step at index N, got status CORTEX_STEP_STATUS_CANCELED" when another agy
	// process revived the running conversation, #18239). The runtime sets it only when it did not cancel the turn itself
	// and the error follows the turn's last input, with TurnErrorKind transient: the cancelled steps never ran, so the
	// manager continues the conversation once per input (docs/assistant/agent-work.md "Runtime step desync").
	TurnErrorRuntimeStepDesync = "runtime_step_desync"
	// TurnErrorUpstreamInvalidArgument: the model service answered the turn with its bare generic HTTP 400 ("Request
	// contains an invalid argument." and nothing naming a cause: no reason, no field violation, no other words), after
	// which none of the turn's planned tool calls ran. The runtime sets it with TurnErrorKind transient: it is nothing
	// the user set up wrong, and the same conversation usually goes on when asked again. The code wins over the
	// permanent words of a 400; readiness ignores it and it never selects a backup launcher. No tier continues it by
	// itself: the turn stops and the apps offer switching the model and retrying (docs/assistant/agent-work.md
	// "Upstream invalid argument").
	TurnErrorUpstreamInvalidArgument = "upstream_invalid_argument"
)
