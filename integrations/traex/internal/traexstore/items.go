package traexstore

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/nwverse/persona/integrations/codex-sdk-go/rollout"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

// eventsToItems projects a whole decoded rollout into stable transcript items.
// Sequence numbers are 1-based and advance once per projected item; a single
// rollout line can yield one item (message/tool/lifecycle).
func eventsToItems(events []*rollout.Event) []runtimesdk.SessionItem {
	items := make([]runtimesdk.SessionItem, 0, len(events))
	seq := int64(0)
	for _, ev := range events {
		mapped := eventToItems(ev, seq+1)
		items = append(items, mapped...)
		seq += int64(len(mapped))
	}
	return items
}

// eventToItems maps one rollout event to zero or one wire item. seq is the
// first sequence number to assign; at most one item is emitted per event.
// legacyAgentMessageID builds the stable identity for an id-less agent_message
// record. The physical line offset is the primary discriminator; the turn id
// namespaces it when present. Records without any position signal (synthetic
// callers) return "" so the book falls back to a content fingerprint.
func legacyRoleMessageID(prefix string, ev *rollout.Event) string {
	if ev.Offset <= 0 && ev.Ordinal <= 0 {
		return ""
	}
	pos := strconv.FormatInt(ev.Offset, 10)
	if ev.Offset <= 0 {
		pos = "ord" + strconv.FormatInt(ev.Ordinal, 10)
	}
	if ev.Message != nil && ev.Message.TurnID != "" {
		return prefix + ":" + ev.Message.TurnID + "@" + pos
	}
	return prefix + "@" + pos
}

func legacyAgentMessageID(ev *rollout.Event) string {
	return legacyRoleMessageID("agentmsg", ev)
}

func eventToItems(ev *rollout.Event, seq int64) []runtimesdk.SessionItem {
	if ev == nil {
		return nil
	}
	ts := ""
	if !ev.Timestamp.IsZero() {
		ts = ev.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z07:00")
	}

	// Agent text message lifecycle event. These legacy records carry no item
	// id, so give each physical record a stable position-scoped identity. The
	// byte offset is invariant across repeated scans of the same rollout and
	// differs between two turns that happen to contain identical text, so the
	// sequence book never collapses independent replies (P2-7).
	if ev.PayloadType == rollout.PayloadAgentMessage && ev.Message != nil {
		text := strings.TrimSpace(ev.Message.Message)
		if text == "" {
			text = strings.TrimSpace(ev.Message.LastAgentMessage)
		}
		if text == "" {
			return nil
		}
		return []runtimesdk.SessionItem{{
			ID:        legacyAgentMessageID(ev),
			Seq:       seq,
			Kind:      "text",
			Role:      "assistant",
			Text:      text,
			Timestamp: ts,
		}}
	}

	if ev.PayloadType == "user_message" && ev.Message != nil {
		text := strings.TrimSpace(ev.Message.Message)
		if text == "" {
			return nil
		}
		return []runtimesdk.SessionItem{{
			ID:        legacyRoleMessageID("usermsg", ev),
			Seq:       seq,
			Kind:      "text",
			Role:      "user",
			Text:      text,
			Timestamp: ts,
		}}
	}

	if ev.PayloadType == rollout.PayloadItemStarted {
		return nil
	}

	// Structured response item: user/assistant messages and tool calls.
	if ev.Item != nil {
		it := ev.Item
		if it.Status == "in_progress" || it.Status == "inProgress" {
			return nil
		}
		switch it.Type {
		case "message":
			role := it.Role
			if role == "developer" || role == "system" {
				return nil
			}
			text := strings.TrimSpace(itemText(it))
			if text == "" {
				return nil
			}
			if role == "" {
				role = "assistant"
			}
			return []runtimesdk.SessionItem{{
				ID: it.ID, Seq: seq, Kind: "text", Role: role, Text: text, Timestamp: ts,
			}}
		case "UserMessage", "userMessage", "user_message":
			text := strings.TrimSpace(itemText(it))
			if text == "" {
				return nil
			}
			return []runtimesdk.SessionItem{{
				ID: it.ID, Seq: seq, Kind: "text", Role: "user", Text: text, Timestamp: ts,
			}}
		case "AgentMessage", "agentMessage", rollout.PayloadAgentMessage:
			text := strings.TrimSpace(itemText(it))
			if text == "" {
				return nil
			}
			return []runtimesdk.SessionItem{{
				ID: it.ID, Seq: seq, Kind: "text", Role: "assistant", Text: text, Timestamp: ts,
			}}
		case "reasoning", "Reasoning":
			text := strings.TrimSpace(it.Text)
			if text == "" && len(it.SummaryText) > 0 {
				text = strings.Join(it.SummaryText, "\n")
			}
			if text == "" {
				return nil
			}
			return []runtimesdk.SessionItem{{
				ID: it.ID, Seq: seq, Kind: "thinking", Role: "assistant", Text: text, Timestamp: ts,
			}}
		case "function_call", "custom_tool_call", "local_shell_call":
			name := it.Name
			if name == "" {
				name = it.Tool
			}
			toolInput := normalizeToolInput(it.Input, it.Arguments)
			return []runtimesdk.SessionItem{{
				ID: it.ID, Seq: seq, Kind: "tool_call", Role: "assistant",
				ToolName: name, ToolUseID: it.CallID, ToolInput: toolInput, Timestamp: ts,
			}}
		case "function_call_output", "custom_tool_call_output", "tool":
			text := strings.TrimSpace(it.Text)
			if text == "" && len(it.Result) > 0 {
				text = string(it.Result)
			}
			if text == "" && it.AggregatedOutput != "" {
				text = it.AggregatedOutput
			}
			return []runtimesdk.SessionItem{{
				ID: it.ID, Seq: seq, Kind: "tool_result", Role: "tool",
				ToolUseID: it.CallID, Text: text, IsError: it.IsError, Timestamp: ts,
			}}
		case "command_execution", "CommandExecution", "commandExecution":
			text := commandOutputText(it)
			isErr := it.IsError || strings.EqualFold(it.Status, "failed") || (it.ExitCode != nil && *it.ExitCode != 0)
			toolUseID := it.CallID
			if toolUseID == "" {
				toolUseID = it.ID
			}
			toolInput, _ := json.Marshal(map[string]any{"command": it.Command})
			item := runtimesdk.SessionItem{
				ID: it.ID, Seq: seq, Kind: "tool_call", Role: "assistant",
				ToolName: "shell", ToolUseID: toolUseID, ToolInput: toolInput, Timestamp: ts,
			}
			out := []runtimesdk.SessionItem{item}
			if text != "" || isErr {
				resultID := ""
				if it.ID != "" {
					resultID = it.ID + ":result"
				}
				out = append(out, runtimesdk.SessionItem{
					ID: resultID, Seq: seq + 1, Kind: "tool_result", Role: "tool",
					ToolUseID: toolUseID, Text: text, IsError: isErr, Timestamp: ts,
				})
			}
			return out
		case "file_change", "FileChange", "fileChange":
			toolInput, _ := json.Marshal(it.Changes)
			return []runtimesdk.SessionItem{{
				ID: it.ID, Seq: seq, Kind: "tool_call", Role: "assistant",
				ToolName: "file_change", ToolInput: toolInput, Timestamp: ts,
			}}
		case "mcp_tool_call", "McpToolCall", "mcpToolCall":
			name := it.Tool
			if it.Server != "" && name != "" {
				name = it.Server + ":" + name
			} else if name == "" {
				name = it.Name
			}
			toolUseID := it.CallID
			if toolUseID == "" {
				toolUseID = it.ID
			}
			var toolInput json.RawMessage
			if len(it.Arguments) > 0 && string(it.Arguments) != "null" {
				toolInput = it.Arguments
			}
			out := []runtimesdk.SessionItem{{
				ID: it.ID, Seq: seq, Kind: "tool_call", Role: "assistant",
				ToolName: name, ToolUseID: toolUseID, ToolInput: toolInput, Timestamp: ts,
			}}
			resText := strings.TrimSpace(it.Text)
			if resText == "" {
				if rawRes := strings.TrimSpace(string(it.Result)); rawRes != "" && rawRes != "null" {
					resText = rawRes
				}
			}
			itemErr := mcpItemError(ev)
			isErr := it.IsError || strings.EqualFold(it.Status, "failed") || mcpResultIsError(it.Result) || itemErr != ""
			if resText == "" && itemErr != "" {
				resText = itemErr
			}
			if resText != "" || isErr {
				resultID := ""
				if it.ID != "" {
					resultID = it.ID + ":result"
				}
				out = append(out, runtimesdk.SessionItem{
					ID: resultID, Seq: seq + 1, Kind: "tool_result", Role: "tool",
					ToolUseID: toolUseID, Text: resText, IsError: isErr, Timestamp: ts,
				})
			}
			return out
		}
	}

	// Turn lifecycle markers map to the duration/end items the settlement guard
	// recognizes for Codex-family transcripts. The marker id matches the live
	// turn/completed marker (turn:<turn_id>) so the two sources dedupe.
	if ev.Message != nil {
		switch ev.Message.Type {
		case rollout.PayloadTaskComplete:
			text := strings.TrimSpace(ev.Message.LastAgentMessage)
			id := ""
			if ev.Message.TurnID != "" {
				id = "turn:" + ev.Message.TurnID
			}
			out := make([]runtimesdk.SessionItem, 0, 2)
			if errText := taskCompleteError(ev.Message.Error); errText != "" {
				errID := ""
				if id != "" {
					errID = id + ":error"
				}
				out = append(out, runtimesdk.SessionItem{
					ID: errID, Seq: seq, Kind: "text", Role: "assistant",
					Text: errText, IsError: true, Timestamp: ts,
				})
			}
			out = append(out, runtimesdk.SessionItem{
				ID: id, Seq: seq + int64(len(out)), Kind: "turn_end", Role: "system", Text: text, Timestamp: ts,
			})
			return out
		case rollout.PayloadTurnAborted:
			id := ""
			if ev.Message.TurnID != "" {
				id = "turn:" + ev.Message.TurnID
			}
			return []runtimesdk.SessionItem{{
				ID: id, Seq: seq, Kind: "turn_aborted", Role: "system", Timestamp: ts,
			}}
		}
	}
	return nil
}

// itemText extracts text from an Item, supporting both lowercase ("text",
// "input_text", "output_text") and capitalized ("Text") content blocks emitted
// by Codex/traex event_msg/item_completed records.
func itemText(it *rollout.Item) string {
	if it == nil {
		return ""
	}
	if it.Text != "" {
		return it.Text
	}
	var parts []string
	for _, c := range it.Content {
		switch strings.ToLower(c.Type) {
		case "text", "input_text", "output_text":
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func commandOutputText(it *rollout.Item) string {
	if text := strings.TrimSpace(it.AggregatedOutput); text != "" {
		return text
	}
	stdout := strings.TrimSpace(it.Stdout)
	stderr := strings.TrimSpace(it.Stderr)
	switch {
	case stdout != "" && stderr != "":
		return stdout + "\n" + stderr
	case stdout != "":
		return stdout
	default:
		return stderr
	}
}

func mcpResultIsError(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var res struct {
		IsError bool `json:"isError"`
	}
	return json.Unmarshal(raw, &res) == nil && res.IsError
}

// mcpItemError extracts a non-null "error" field from the raw rollout payload
// of an MCP tool call, matching codex.go when rollout.Item omits the field.
func mcpItemError(ev *rollout.Event) string {
	if ev == nil || len(ev.Payload) == 0 {
		return ""
	}
	var raw json.RawMessage
	switch ev.Type {
	case rollout.TypeResponseItem:
		var item struct {
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(ev.Payload, &item) == nil {
			raw = item.Error
		}
	case rollout.TypeEventMsg:
		var msg struct {
			Item struct {
				Error json.RawMessage `json:"error"`
			} `json:"item"`
		}
		if json.Unmarshal(ev.Payload, &msg) == nil {
			raw = msg.Item.Error
		}
	}
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	return s
}

const apiErrorLocalizedPrefix = "API \u9519\u8bef\uff1a"

func taskCompleteError(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		if s := strings.TrimSpace(plain); s != "" {
			return formatTurnError(s)
		}
		return formatTurnError("Turn failed")
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if s := strings.TrimSpace(obj.Message); s != "" {
			return formatTurnError(s)
		}
	}
	return formatTurnError("Turn failed")
}

// formatTurnError mirrors server/internal/transcript.formatCodexTurnError so
// client APIErrorCard renderers recognize task_complete failures without
// duplicating existing API error prefixes or sealed compaction messages.
func formatTurnError(msg string) string {
	trimmed := strings.TrimSpace(msg)
	if trimmed == "" {
		return ""
	}
	if hasAPIErrorCardPrefix(trimmed) {
		return trimmed
	}
	return "API Error: " + trimmed
}

func hasAPIErrorCardPrefix(trimmed string) bool {
	if strings.HasPrefix(trimmed, "API Error:") || strings.HasPrefix(trimmed, apiErrorLocalizedPrefix) {
		return true
	}
	const sealedPrefix = "this conversation was compacted natively by "
	if len(trimmed) < len(sealedPrefix) || !strings.EqualFold(trimmed[:len(sealedPrefix)], sealedPrefix) {
		return false
	}
	return containsFoldASCII(trimmed, "compacted natively") &&
		containsFoldASCII(trimmed, "compaction is sealed") &&
		containsFoldASCII(trimmed, "to that account")
}

func containsFoldASCII(text, marker string) bool {
	for i := 0; i+len(marker) <= len(text); i++ {
		if (text[i] == marker[0] || text[i] == marker[0]-('a'-'A')) &&
			strings.EqualFold(text[i:i+len(marker)], marker) {
			return true
		}
	}
	return false
}

// Rollouts carry arguments either directly or as a string containing JSON.
func normalizeToolInput(input string, args json.RawMessage) json.RawMessage {
	if input == "" {
		if len(args) == 0 || string(args) == "null" {
			return nil
		}
		if args[0] != '"' {
			return args
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return nil
		}
	}
	if input == "" {
		return nil
	}
	if raw := strings.TrimSpace(input); (strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[")) && json.Valid([]byte(raw)) {
		return json.RawMessage(raw)
	}
	command, _ := json.Marshal(map[string]string{"command": input})
	return command
}
