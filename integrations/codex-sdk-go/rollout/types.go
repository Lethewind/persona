// Package rollout reads Codex-family session rollout JSONL files
// (~/.codex/sessions/YYYY/MM/DD/rollout-<time>-<uuid>.jsonl and compatible
// forks such as the TRAE CLI).
//
// Every rollout line is an envelope
//
//	{"timestamp":"...","type":"session_meta|event_msg|response_item|...", ...}
//
// with the event body in "payload". The package decodes the high-value event
// shapes (session metadata, user/assistant messages, reasoning, tool calls,
// token usage and turn lifecycle) into typed DTOs while retaining the raw
// payload for forward compatibility.
//
// The Reader is offset-accurate and safe for incremental tailing: a line
// without its terminating newline is reported as ErrPartialLine and stays
// buffered, so a persisted byte offset never skips a half-written event.
package rollout

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// Outer envelope type names.
const (
	TypeSessionMeta     = "session_meta"
	TypeEventMsg        = "event_msg"
	TypeResponseItem    = "response_item"
	TypeTurnContext     = "turn_context"
	TypeTokenUsage      = "token_usage_record"
	TypeWorldState      = "world_state"
	TypeCompacted       = "compacted"
	TypeHistoryMutation = "history_mutation"
)

// Payload type discriminators for event_msg / response_item bodies.
const (
	PayloadTaskStarted          = "task_started"
	PayloadTaskComplete         = "task_complete"
	PayloadTurnAborted          = "turn_aborted"
	PayloadTokenCount           = "token_count"
	PayloadAgentMessage         = "agent_message"
	PayloadItemStarted          = "item_started"
	PayloadItemCompleted        = "item_completed"
	PayloadMessage              = "message"
	PayloadReasoning            = "reasoning"
	PayloadFunctionCall         = "function_call"
	PayloadFunctionCallOutput   = "function_call_output"
	PayloadCustomToolCall       = "custom_tool_call"
	PayloadCustomToolCallOutput = "custom_tool_call_output"
	PayloadCommandExecution     = "command_execution"
	PayloadFileChange           = "file_change"
	PayloadMcpToolCall          = "mcp_tool_call"
	PayloadThreadSettings       = "thread_settings_applied"
)

// Event is one decoded rollout line. Offset is the byte offset of the start of
// the line in the underlying file; it is the cursor value to persist.
type Event struct {
	// Offset is the absolute byte offset of this line's first byte.
	Offset int64
	// Timestamp is the envelope timestamp; zero when absent or unparseable.
	Timestamp time.Time
	// Type is the outer envelope type (Type* constants).
	Type string
	// Ordinal is the optional monotonic record number some writers include.
	Ordinal int64

	// PayloadType is the payload's "type" discriminator when present.
	PayloadType string

	// Session is populated for session_meta lines.
	Session *SessionMeta
	// Context is populated for turn_context lines.
	Context *TurnContext
	// Message is populated for event_msg lines carrying a lifecycle or usage
	// payload.
	Message *MessageEvent
	// Item is populated for response_item lines and event_msg item_* lines.
	Item *Item
	// UsageRecord is populated for token_usage_record lines.
	UsageRecord *UsageRecord
	// HistoryMutation is populated for history_mutation lines carrying
	// display_completions.
	HistoryMutation *HistoryMutation

	// Payload is the raw payload JSON, retained for fields this SDK does not
	// model. It is never nil for a line that carried a payload.
	Payload json.RawMessage
}

// DisplayCompletion is one completed display item carried by a
// history_mutation rollout record.
type DisplayCompletion struct {
	TurnID string `json:"turn_id"`
	Item   *Item  `json:"item"`
}

// HistoryMutation models the display fields of a history_mutation rollout
// payload. The raw model-context "items" array is deliberately omitted so
// large post-compaction mutations stay cheap to decode.
type HistoryMutation struct {
	TurnID             string              `json:"turn_id"`
	DisplayCompletions []DisplayCompletion `json:"display_completions"`
}

// SessionMeta is the first line of a rollout: the session identity and cwd.
type SessionMeta struct {
	// ID is the session/thread id (payload.id; some forks also set session_id).
	ID         string    `json:"id"`
	SessionID  string    `json:"session_id"`
	Cwd        string    `json:"cwd"`
	CLIVersion string    `json:"cli_version"`
	Originator string    `json:"originator"`
	Timestamp  time.Time `json:"timestamp"`
}

// TurnContext is the model/settings context attached before a request.
type TurnContext struct {
	Model          string         `json:"model"`
	ApprovalPolicy string         `json:"approval_policy"`
	Effort         string         `json:"effort"`
	SandboxPolicy  *SandboxPolicy `json:"sandbox_policy"`
}

// SandboxPolicy is the turn_context sandbox shape. Codex rollout records use
// snake_case keys and a boolean network_access; the pointer distinguishes an
// omitted key from an explicit false.
type SandboxPolicy struct {
	Type          string `json:"type"`
	NetworkAccess *bool  `json:"network_access,omitempty"`
}

// MessageEvent is an event_msg payload. The fields cover the lifecycle and
// usage events; Item is set for item_started/item_completed.
type MessageEvent struct {
	Type       string `json:"type"`
	TurnID     string `json:"turn_id"`
	RootTurnID string `json:"root_turn_id"`
	ThreadID   string `json:"thread_id"`
	Reason     string `json:"reason"`
	Message    string `json:"message"`
	// LastAgentMessage is task_complete's final assistant text.
	LastAgentMessage string `json:"last_agent_message"`
	// StartedAt/CompletedAt are epoch seconds on lifecycle events.
	StartedAt   int64 `json:"started_at"`
	CompletedAt int64 `json:"completed_at"`
	DurationMS  int64 `json:"duration_ms"`
	// Info is the token_count usage block.
	Info *TokenInfo `json:"info"`
	// Item is the nested item on item_started/item_completed.
	Item *Item `json:"item"`
	// Error is the task_complete error object, retained raw.
	Error json.RawMessage `json:"error"`
}

// ContentPart is one message/content block. Different item kinds use different
// subsets of fields.
type ContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Path     string `json:"path,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// Item is a response_item / event item. It is a deliberately wide DTO over the
// documented Codex item shapes; unknown fields stay in the raw payload.
type Item struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// CallID links a tool call to its output.
	CallID string `json:"call_id"`
	// Role is "user", "assistant" or "developer" on message items.
	Role string `json:"role"`
	// Phase is "commentary", "final_answer" and similar.
	Phase string `json:"phase"`
	// Status is the item status ("completed", "in_progress", ...).
	Status string `json:"status"`
	// Text is the flattened text for agentMessage/plan/reasoning summaries.
	Text string `json:"text"`

	// Content is the typed content blocks of message items.
	Content []ContentPart `json:"content"`
	// Summary holds reasoning summary blocks ("summary": [{"type":"summary_text","text":...}]).
	Summary []ContentPart `json:"summary"`
	// SummaryText is the flattened reasoning summary texts.
	SummaryText []string `json:"summary_text"`

	// CommandExecution.
	Command          []string `json:"command"`
	AggregatedOutput string   `json:"aggregated_output"`
	Stdout           string   `json:"stdout"`
	Stderr           string   `json:"stderr"`
	ExitCode         *int     `json:"exit_code"`

	// FileChange.
	Changes map[string]FileChange `json:"changes"`

	// MCP / custom tool calls.
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Input     string          `json:"input"`
	Output    json.RawMessage `json:"output,omitempty"`
	Result    json.RawMessage `json:"result"`
	IsError   bool            `json:"isError"`

	// Image / extension items.
	Path      string `json:"path"`
	SavedPath string `json:"savedPath"`

	// UsageRecord linkage.
	AgentThreadID string `json:"agent_thread_id"`
}

// FileChange is one changed path in a file_change item.
type FileChange struct {
	Type        string `json:"type"`
	UnifiedDiff string `json:"unified_diff"`
	Content     string `json:"content"`
}

// TokenCounts are the per-request token counters.
type TokenCounts struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_output_tokens"`
	Total      int64 `json:"total_tokens"`
}

// Fresh returns input excluding cached/cache-write parts, matching the host
// token semantics (input already counts cache reads).
func (c TokenCounts) Fresh() int64 {
	v := c.Input - c.Cached - c.CacheWrite
	if v < 0 {
		return 0
	}
	return v
}

// TokenInfo is a token_count payload's info block.
type TokenInfo struct {
	Total              TokenCounts `json:"total_token_usage"`
	Last               TokenCounts `json:"last_token_usage"`
	ModelContextWindow int         `json:"model_context_window"`
}

// UsageRecord is a token_usage_record line: the authoritative per-response
// usage with turn/thread aggregates.
type UsageRecord struct {
	ThreadID         string      `json:"thread_id"`
	TurnID           string      `json:"turn_id"`
	SessionID        string      `json:"session_id"`
	RootTurnID       string      `json:"root_turn_id"`
	ResponseID       string      `json:"response_id"`
	Usage            TokenCounts `json:"usage"`
	TurnTokenUsage   TokenCounts `json:"turn_token_usage"`
	ThreadTokenUsage TokenCounts `json:"thread_token_usage"`
}

// TextContent concatenates the textual content blocks of a message or tool
// output item. Blocks are joined with newlines; a single block is returned
// verbatim.
func (it *Item) TextContent() string {
	if it == nil {
		return ""
	}
	if it.Text != "" {
		return it.Text
	}
	if text := joinContentParts(it.Content); text != "" {
		return text
	}
	if len(it.Output) > 0 {
		return extractOutputText(it.Output)
	}
	return ""
}

func joinContentParts(parts []ContentPart) string {
	var out []string
	for _, c := range parts {
		switch strings.ToLower(c.Type) {
		case "text", "input_text", "output_text":
			if c.Text != "" {
				out = append(out, c.Text)
			}
		}
	}
	return strings.Join(out, "\n")
}

func extractOutputText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if text := extractTextOrParts(trimmed); text != "" {
		return text
	}
	if trimmed[0] == '{' {
		var obj struct {
			Content json.RawMessage `json:"content"`
			Text    string          `json:"text"`
		}
		if json.Unmarshal(trimmed, &obj) == nil {
			if len(obj.Content) > 0 {
				if text := extractTextOrParts(bytes.TrimSpace(obj.Content)); text != "" {
					return text
				}
			}
			if obj.Text != "" {
				return obj.Text
			}
		}
	}
	return ""
}

func extractTextOrParts(trimmed []byte) string {
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	switch trimmed[0] {
	case '"':
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
	case '[':
		var parts []ContentPart
		if json.Unmarshal(trimmed, &parts) == nil {
			return joinContentParts(parts)
		}
	}
	return ""
}

func outputIndicatesError(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var obj struct {
		Success *bool `json:"success"`
		IsError bool  `json:"isError"`
	}
	if json.Unmarshal(trimmed, &obj) != nil {
		return false
	}
	return obj.IsError || (obj.Success != nil && !*obj.Success)
}
