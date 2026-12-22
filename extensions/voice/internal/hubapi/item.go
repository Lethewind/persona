package hubapi

import (
	"encoding/json"
	"time"
)

// Item kinds.
const (
	KindText       = "text"
	KindThinking   = "thinking"
	KindToolUse    = "tool_use"
	KindToolResult = "tool_result"
	KindNotice     = "notice"
	KindImage      = "image"
	KindRecap      = "recap" // Claude Code's "while you were away" summary
	// KindVisualization is a Codex visualize reference: a self-contained HTML fragment on the node's disk that the
	// Codex client draws inline. The item carries the node-side path, never the bytes; clients fetch them through the
	// session visualization route.
	KindVisualization = "visualization"
	// KindFold stands for a run of the agent's work left out of a page (Item.Fold); only for callers that ask
	// (fold_work).
	KindFold = "fold"
)

// Fold is what a KindFold item stands for: a run of tool calls with their results and thoughts, from the item it is
// named after ("fold:" + its id, at its seq and time) through ThroughID. A chat shows the run folded into counts;
// opening it fetches the run (session.items with from_seq / through_seq), which replaces the fold.
type Fold struct {
	Items int                `json:"items"`
	Tools int                `json:"tools"`
	Until time.Time          `json:"until"`
	Tasks []FoldTaskSnapshot `json:"tasks,omitempty"`
	// Usage: the tokens of the model requests the folded items stood for, summed per model and speed (TokenUsage), so
	// a chat counts its turn's usage without opening the run. Absent when they carried none and from older nodes.
	Usage []TokenUsage `json:"usage,omitempty"`
	// Sources: the web pages the run's successful web calls used (FoldSource), so a chat shows its reply's sources
	// without opening the run. Absent when it used none, and from older nodes.
	Sources []FoldSource `json:"sources,omitempty"`
}

// FoldSource is one web page a folded run used (docs/protocol/protocol.md "Folded work"): a page it opened (WebFetch,
// Codex's open page) or a result its web search returned, with the result's title when one was given.
type FoldSource struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}

// FoldTaskSnapshot preserves a successful task result without its raw tool payload.
// Replacement boundaries stay ordered so partial updates can inherit older loaded tasks.
type FoldTaskSnapshot struct {
	Replace string `json:"replace,omitempty"`
}

// Item is one content block of a Claude Code transcript.
type Item struct {
	ID        string          `json:"id"`
	Seq       int             `json:"seq"`
	TS        time.Time       `json:"ts,omitzero"`
	Role      string          `json:"role"`
	Kind      string          `json:"kind"`
	Text      string          `json:"text,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	ToolInput json.RawMessage `json:"tool_input,omitempty"`
	Queued    bool            `json:"queued,omitempty"` // user input typed while the agent worked, absorbed mid-turn

	// ClientMsgID: this item came from the message an app sent with this client_msg_id (session.send): its words,
	// its pictures, or the notice it became (/compact). Set by the node, which ties the transcript's line to the send
	// (node/echo.go); absent for anything else and from older nodes. docs/protocol/protocol.md "Matching pending messages".
	ClientMsgID string `json:"client_msg_id,omitempty"`
	// FullSize: Text was cut for pages and pushes (it ends in a "truncated, open for the full text" line, in Chinese); the whole of it, this many
	// bytes, comes from GET /api/v1/sessions/{mid}/{sid}/items/{item id}/full.
	FullSize int `json:"full_size,omitempty"`
	// From names the Claude session that sent this message (cross-session messaging), not the user.
	From string `json:"from,omitempty"`
	// Injected: this user line is a message Persona put into the conversation for the model (a task's notice, a
	// scheduled run, a wake-up…), not something the user wrote. Set by the hub from the line's text
	// (prompts.ParseInjected) on its way to the apps; docs/protocol/protocol.md "Messages injected by Persona".
	Injected *Injected `json:"injected,omitempty"`
	// Source is the author of an automated input, independent of its model role.
	// Unknown nonempty kinds are still not user-authored input.
	Source *MessageSource `json:"source,omitempty"`
	Fold   *Fold          `json:"fold,omitempty"`
	// Task: a background task notice, or a subagent tool result associated with its launching call.
	Task         *TaskNote     `json:"task,omitempty"`
	TurnDuration *TurnDuration `json:"turn_duration,omitempty"`
	// Compact: this notice is where the context was compacted (Claude Code's compact_boundary).
	Compact *Compact `json:"compact,omitempty"`
	// Model is the model that wrote this assistant item as the transcript records it: Claude Code's message.model
	// (never its "<synthetic>" placeholder), a Codex turn's turn_context model. Absent when the transcript does not
	// say, on other roles, and from older nodes. Clients draw a divider where the model of the replies changes.
	Model string `json:"model,omitempty"`
	// TextLang is the language an assistant text item is written in: "zh", "ja" or "en" (textlang.Of). Set by the
	// node on every path that hands items to the hub, which forwards it to the apps; they offer Translate under a reply
	// only when it is not in their language (#21695). Absent when the node can't tell, on other items, and from older
	// nodes and hubs: the apps then offer it.
	TextLang string `json:"text_lang,omitempty"`
	// Usage: the tokens of the model requests this item stands for, one entry per model and speed (TokenUsage, #5426).
	// Claude Code: a request's usage once, on the first item its lines made. Codex: the turn's total, on its
	// turn_duration item (on its interrupted notice when the user stopped it). A finished subagent's result or
	// completion notice: what its own transcript used and what each of its nested subagents used (in-process teammates
	// never), each agent under its own ID "agent:<agent id>"; a finished workflow's report: each of its run's agents the
	// same way. An agent reported on several items counts once in the chat. Absent on anything else and from older
	// nodes. A chat sums a turn's items (folds' Fold.Usage included) into the turn's usage
	// (docs/protocol/protocol.md "Token usage on items").
	Usage []TokenUsage `json:"usage,omitempty"`
}

// TokenUsage is what model requests used, as the transcript records it (#5426): tokens by kind, the way the usage
// meter counts them (UsageBucket: Input excludes the cache). Model is the model the transcript names (never Claude
// Code's "<synthetic>"); empty when it does not say.
type TokenUsage struct {
	// ID: entries with the same ID (and model) are one report, counted once; empty: count it as it is.
	ID     string `json:"id,omitempty"`
	Model  string `json:"model,omitempty"`
	Input  int64  `json:"in,omitempty"`  // input not read from the cache
	Output int64  `json:"out,omitempty"` // Codex: reasoning included
}

// MessageSource preserves an input's provenance without changing the model's role.
// ConversationID is a stable session id, never a peer's display name (Item.From).
type MessageSource struct {
	Kind  string `json:"kind"`
	Title string `json:"title,omitempty"`
	// Push is a scheduled input's delivery mode, persisted with the input so a queued user message cannot change it.
	// "asked" suppresses that run's normal completion; absent keeps the existing every-answer behavior.
	Push string `json:"push,omitempty"`
}

const (
	SegmentOnceIDPrefix = "segment-once:" // Manager-assigned client message IDs for logical once-only delivery.
	A2ADeliveryPrefix   = "persona-a2a-"  // Manager-assigned client message IDs for A2A deliveries.
	SourceConversation  = "conversation"
	SourcePatrol        = "patrol"
	SourceFollowup      = "followup"
	SourceAutoContinue  = "auto-continue" // a hub-generated continuation after a transient error or usage-limit reset
	SourceSupervision   = "supervision"
	SourceNotice        = "notice"         // a notice relayed by Persona
	SourceScheduledTask = "scheduled_task" // a scheduler outside Persona, e.g. a Codex heartbeat
	// SourceMeeting is a batch of a recorded meeting the session attends (docs/assistant/meeting-minutes.md "Feeding
	// the attending session"): other people's words, never the user's; Title is the meeting's name.
	SourceMeeting = "meeting"
	// SourceExtension: an event an extension observed and reported (assistant.event). Title is the extension's name.
	SourceExtension = "extension"
	// SourceSideConversation is an agent_send request wrapped by RenderSideConversation: another conversation's
	// request to an Agent that already holds a task, never the owner answering that task (prompts/assistant/side_conversation.md).
	SourceSideConversation = "side_conversation"
	// SourceWeeklyReview is a weekly review meeting's first message (#19127): the review the call walks through, written
	// by Persona, never the owner's words.
	SourceWeeklyReview = "weekly_review"
	// SourceOwnerWordsProgress is a progress run's brief, the first message of the conversation it starts
	// (docs/assistant/owner-utterances.md "Progress"): written by Persona, never the owner's words.
	SourceOwnerWordsProgress = "owner_words_progress"
)

// Injected says what a message Persona wrote for the model is, for the apps to show one line instead of it.
type Injected struct {
	// Level classifies supervision: info updates only, triage folds the turn, user is visible.
	Level   string `json:"level,omitempty"`
	Kind    string `json:"kind"`              // InjectedTaskNotice | InjectedFollowup | InjectedSystem | InjectedExtensionEvent
	State   string `json:"state,omitempty"`   // task_notice: done|needs|interrupted|failed; followup: once|daily|interval|wake; system: lost_tasks|supervise|inbox|ask_answered|ask_expired|ask_closed|ask_todo_answered|ask_todo_defaulted|ask_todo_dropped; extension_event: info|warning|critical
	Title   string `json:"title,omitempty"`   // the task's, the scheduled task's, the inbox item's, the extension event's, what a woken agent waits for, or a question's answers
	Machine string `json:"machine,omitempty"` // task_notice: where its agent runs (a name)
	Line    string `json:"line"`              // the one line to show
	Detail  string `json:"detail,omitempty"`  // followup once|daily|interval: what the task asks; extension_event: event body/action hint
}

// Injected kinds.
const (
	InjectedTaskNotice     = "task_notice"
	InjectedFollowup       = "followup"
	InjectedSystem         = "system"
	InjectedExtensionEvent = "extension_event"
)

// Compact says how a compaction came about: Trigger "manual" (/compact) or "auto", and the context's size before it.
type Compact struct {
}

// Compaction states.
const (
	CompactionRunning = "running"
	CompactionDone    = "done"
	CompactionFailed  = "failed"
)

// Compaction tracks standalone context maintenance. Compaction within an ordinary turn does not set it.
type Compaction struct {
	State     string    `json:"state"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

// Running reports whether the session is performing standalone context maintenance.
func (c *Compaction) Running() bool { return c != nil && c.State == CompactionRunning }

// TurnDuration preserves a recorded whole-turn duration and its native association.
type TurnDuration struct {
	DurationMS int64  `json:"duration_ms"`
	Source     string `json:"source"`
	UserItemID string `json:"user_item_id,omitempty"`
}

// TaskNote is what a <task-notification> says, read from the notification alone (the call it came from is found by
// the app, through TaskID / ToolUseID): a command run in the background finishing, a Monitor's event or its end, a
// subagent finishing. Title, Detail and Text come decoded (Claude Code writes &gt; &lt; &amp; in them).
type TaskNote struct {
	Kind   string `json:"kind"`             // shell | monitor | agent | workflow | task (anything else)
	Status string `json:"status,omitempty"` // running | completed | failed | killed | stopped | event | ended | waiting
	// Title: the call's description, or the first line of its command when it had none.
	Title     string `json:"title"`
	ToolUseID string `json:"tool_use_id,omitempty"`
	// Detail: a Monitor's event, a subagent's result, or a command's whole text when the title is only its first line.
	Detail string `json:"detail,omitempty"`
}
