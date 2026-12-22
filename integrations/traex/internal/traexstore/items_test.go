package traexstore

import (
	"testing"

	"github.com/nwverse/persona/integrations/codex-sdk-go/rollout"
)

// P2-7: id-less legacy agent_message records get distinct position identities
// for distinct records but a stable identity on repeated scans of one record.
func TestRound2LegacyAgentMessageIdentity(t *testing.T) {
	first := legacyAgentMessageID(agentEvent("turn-1", 120, "same reply"))
	second := legacyAgentMessageID(agentEvent("turn-2", 240, "same reply"))
	if first == "" || second == "" {
		t.Fatalf("expected synthetic ids, got %q %q", first, second)
	}
	if first == second {
		t.Fatalf("identical text in different turns collapsed to %q", first)
	}
	// Re-scanning the same physical line is stable.
	if again := legacyAgentMessageID(agentEvent("turn-1", 120, "same reply")); again != first {
		t.Fatalf("same record id unstable: %q vs %q", again, first)
	}

	// eventToItems projects the synthetic id onto the wire item.
	ev := agentEvent("turn-9", 77, "legacy text")
	items := eventToItems(ev, 1)
	if len(items) != 1 || items[0].ID == "" {
		t.Fatalf("expected one id-bearing item, got %+v", items)
	}
}

func decodeRolloutLine(t *testing.T, line string) *rollout.Event {
	t.Helper()
	ev, err := rollout.Decode([]byte(line), 1)
	if err != nil {
		t.Fatalf("rollout.Decode: %v", err)
	}
	return ev
}

func TestEventToItemsProjectsItemCompletedAndSkipsStartedAndDeveloper(t *testing.T) {
	lines := []string{
		// Internal developer instructions must not become visible transcript items.
		`{"timestamp":"2026-12-21T10:00:00Z","type":"response_item","payload":{"type":"message","id":"dev-1","role":"developer","content":[{"type":"input_text","text":"<permissions instructions>"}]}}`,
		// item_started must be ignored so it neither duplicates nor squats on item IDs.
		`{"timestamp":"2026-12-21T10:00:01Z","type":"event_msg","payload":{"type":"item_started","item":{"type":"CommandExecution","id":"cmd-1","command":["go","test"],"status":"in_progress"}}}`,
		// Real Codex/traex item_completed PascalCase records (including capitalized "Text").
		`{"timestamp":"2026-12-21T10:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u-1","content":[{"type":"text","text":"run tests"}]}}}`,
		`{"timestamp":"2026-12-21T10:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning","id":"r-1","summary_text":["check test failures"]}}}`,
		`{"timestamp":"2026-12-21T10:00:04Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a-1","content":[{"type":"Text","text":"Running tests now."}]}}}`,
		`{"timestamp":"2026-12-21T10:00:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"cmd-1","command":["go","test"],"status":"completed","stderr":"FAIL: boom\n","exit_code":1}}}`,
		`{"timestamp":"2026-12-21T10:00:06Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"fc-1","changes":{"a.go":{"type":"update","unified_diff":"@@ -1 +1 @@"}}}}}`,
		`{"timestamp":"2026-12-21T10:00:07Z","type":"response_item","payload":{"type":"mcp_tool_call","id":"mcp-1","server":"docs","tool":"search","arguments":{"q":"paging"},"result":{"hits":2}}}`,
	}

	events := make([]*rollout.Event, 0, len(lines))
	for _, l := range lines {
		events = append(events, decodeRolloutLine(t, l))
	}
	items := eventsToItems(events)

	// Expect: u-1 (user text), r-1 (thinking), a-1 (assistant text),
	// cmd-1 (tool_call) + cmd-1:result (tool_result with IsError=true + stderr),
	// fc-1 (file_change tool_call), mcp-1 (tool_call) + mcp-1:result (tool_result).
	if len(items) != 8 {
		t.Fatalf("projected %d items, want 8: %+v", len(items), items)
	}
	if items[0].ID != "u-1" || items[0].Role != "user" || items[0].Kind != "text" || items[0].Text != "run tests" {
		t.Fatalf("items[0] = %+v, want user text u-1", items[0])
	}
	if items[1].ID != "r-1" || items[1].Kind != "thinking" || items[1].Text != "check test failures" {
		t.Fatalf("items[1] = %+v, want thinking r-1", items[1])
	}
	if items[2].ID != "a-1" || items[2].Role != "assistant" || items[2].Kind != "text" || items[2].Text != "Running tests now." {
		t.Fatalf("items[2] = %+v, want assistant text a-1", items[2])
	}
	if items[3].ID != "cmd-1" || items[3].Kind != "tool_call" || items[3].ToolName != "shell" || items[3].ToolUseID != "cmd-1" {
		t.Fatalf("items[3] = %+v, want shell tool_call cmd-1", items[3])
	}
	if items[4].ID != "cmd-1:result" || items[4].Kind != "tool_result" || items[4].ToolUseID != "cmd-1" || !items[4].IsError || items[4].Text != "FAIL: boom" {
		t.Fatalf("items[4] = %+v, want error tool_result with stderr", items[4])
	}
	if items[5].ID != "fc-1" || items[5].Kind != "tool_call" || items[5].ToolName != "file_change" {
		t.Fatalf("items[5] = %+v, want file_change fc-1", items[5])
	}
	if items[6].ID != "mcp-1" || items[6].Kind != "tool_call" || items[6].ToolName != "docs:search" || items[6].ToolUseID != "mcp-1" {
		t.Fatalf("items[6] = %+v, want mcp tool_call docs:search", items[6])
	}
	if items[7].ID != "mcp-1:result" || items[7].Kind != "tool_result" || items[7].ToolUseID != "mcp-1" || items[7].Text != `{"hits":2}` {
		t.Fatalf("items[7] = %+v, want mcp tool_result", items[7])
	}
}

func TestEventToItemsMcpToolCallErrorDetection(t *testing.T) {
	cases := []struct {
		name       string
		line       string
		wantResult bool
		wantErr    bool
		wantText   string
	}{
		{
			name:       "failed status with nested result.isError",
			line:       `{"timestamp":"2026-12-21T10:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"mcp-failed-res","server":"cua","tool":"js","arguments":{"code":"1"},"status":"failed","result":{"content":[{"type":"text","text":"denied"}],"isError":true}}}}`,
			wantResult: true,
			wantErr:    true,
			wantText:   `{"content":[{"type":"text","text":"denied"}],"isError":true}`,
		},
		{
			name:       "completed status with nested result.isError",
			line:       `{"timestamp":"2026-12-21T10:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"mcp-res-err","server":"docs","tool":"get","arguments":{},"status":"completed","result":{"content":[{"type":"text","text":"not found"}],"isError":true}}}}`,
			wantResult: true,
			wantErr:    true,
			wantText:   `{"content":[{"type":"text","text":"not found"}],"isError":true}`,
		},
		{
			name:       "failed status with item error and no result",
			line:       `{"timestamp":"2026-12-21T10:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"mcp-err-obj","server":"docs","tool":"get","arguments":{},"status":"failed","error":{"message":"boom"}}}}`,
			wantResult: true,
			wantErr:    true,
			wantText:   `{"message":"boom"}`,
		},
		{
			name:       "failed status with empty result and no error payload",
			line:       `{"timestamp":"2026-12-21T10:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"mcp-empty-fail","server":"docs","tool":"get","arguments":{},"status":"failed"}}}`,
			wantResult: true,
			wantErr:    true,
			wantText:   "",
		},
		{
			name:       "top-level isError remains supported",
			line:       `{"timestamp":"2026-12-21T10:00:04Z","type":"response_item","payload":{"type":"mcp_tool_call","id":"mcp-top-err","server":"docs","tool":"get","arguments":{},"isError":true}}`,
			wantResult: true,
			wantErr:    true,
			wantText:   "",
		},
		{
			name:       "completed non-error stays IsError false",
			line:       `{"timestamp":"2026-12-21T10:00:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"mcp-ok","server":"docs","tool":"get","arguments":{},"status":"completed","result":{"content":[{"type":"text","text":"ok"}],"isError":false}}}}`,
			wantResult: true,
			wantErr:    false,
			wantText:   `{"content":[{"type":"text","text":"ok"}],"isError":false}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := eventToItems(decodeRolloutLine(t, tc.line), 1)
			wantLen := 1
			if tc.wantResult {
				wantLen = 2
			}
			if len(items) != wantLen {
				t.Fatalf("got %d items, want %d: %+v", len(items), wantLen, items)
			}
			if !tc.wantResult {
				return
			}
			res := items[1]
			if res.Kind != "tool_result" || res.IsError != tc.wantErr || res.Text != tc.wantText {
				t.Fatalf("tool_result = %+v, want IsError=%v Text=%q", res, tc.wantErr, tc.wantText)
			}
		})
	}
}

func agentEvent(turnID string, offset int64, text string) *rollout.Event {
	return &rollout.Event{Offset: offset, PayloadType: rollout.PayloadAgentMessage,
		Message: &rollout.MessageEvent{Type: rollout.PayloadAgentMessage, TurnID: turnID, Message: text}}
}

func TestEventToItemsTaskCompleteSurfacesTurnErrors(t *testing.T) {
	cases := []struct {
		name     string
		line     string
		wantErr  bool
		wantText string
		wantID   string
	}{
		{
			name:     "structured object error emits API Error prefixed assistant error before turn_end",
			line:     `{"timestamp":"2026-12-21T10:00:00Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-503","last_agent_message":null,"error":{"message":"service returned 503","codex_error_info":{"http_connection_failed":{"http_status_code":503}}}}}`,
			wantErr:  true,
			wantText: "API Error: service returned 503",
			wantID:   "turn:turn-503:error",
		},
		{
			name:     "plain string error emits API Error prefixed assistant error",
			line:     `{"timestamp":"2026-12-21T10:00:01Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-rl","error":"rate limit exceeded"}}`,
			wantErr:  true,
			wantText: "API Error: rate limit exceeded",
			wantID:   "turn:turn-rl:error",
		},
		{
			name:     "object error without message falls back to API Error Turn failed",
			line:     `{"timestamp":"2026-12-21T10:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-ov","error":{"codex_error_info":"server_overloaded"}}}`,
			wantErr:  true,
			wantText: "API Error: Turn failed",
			wantID:   "turn:turn-ov:error",
		},
		{
			name:     "existing API Error prefix is not duplicated",
			line:     `{"timestamp":"2026-12-21T10:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-pre","error":{"message":"API Error: 429 too many requests"}}}`,
			wantErr:  true,
			wantText: "API Error: 429 too many requests",
			wantID:   "turn:turn-pre:error",
		},
		{
			name:     "existing localized API error prefix is not duplicated",
			line:     `{"timestamp":"2026-12-21T10:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-zh","error":{"message":"API \u9519\u8bef\uff1a503 unavailable"}}}`,
			wantErr:  true,
			wantText: "API \u9519\u8bef\uff1a503 unavailable",
			wantID:   "turn:turn-zh:error",
		},
		{
			name:     "sealed native compaction message is not prefixed",
			line:     `{"timestamp":"2026-12-21T10:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-seal","error":{"message":"This conversation was compacted natively by Codex; compaction is sealed to that account."}}}`,
			wantErr:  true,
			wantText: "This conversation was compacted natively by Codex; compaction is sealed to that account.",
			wantID:   "turn:turn-seal:error",
		},
		{
			name:    "null error emits only turn_end",
			line:    `{"timestamp":"2026-12-21T10:00:03Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-ok","last_agent_message":"done","error":null}}`,
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := eventToItems(decodeRolloutLine(t, tc.line), 10)
			if !tc.wantErr {
				if len(items) != 1 || items[0].Kind != "turn_end" || items[0].Seq != 10 {
					t.Fatalf("items = %+v, want single turn_end at seq 10", items)
				}
				return
			}
			if len(items) != 2 {
				t.Fatalf("got %d items, want 2 (error + turn_end): %+v", len(items), items)
			}
			errItem := items[0]
			if errItem.ID != tc.wantID || errItem.Seq != 10 || errItem.Kind != "text" || errItem.Role != "assistant" || !errItem.IsError || errItem.Text != tc.wantText {
				t.Fatalf("errItem = %+v, want ID=%q Seq=10 Kind=text Role=assistant IsError=true Text=%q", errItem, tc.wantID, tc.wantText)
			}
			endItem := items[1]
			if endItem.Kind != "turn_end" || endItem.Seq != 11 {
				t.Fatalf("endItem = %+v, want turn_end at seq 11", endItem)
			}
		})
	}
}

func TestEventToItemsProjectsSnakeCaseUserAndAgentMessages(t *testing.T) {
	lines := []string{
		`{"timestamp":"2026-12-21T10:00:00Z","type":"event_msg","payload":{"type":"user_message","turn_id":"t-legacy","message":"legacy prompt"}}`,
		`{"timestamp":"2026-12-21T10:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"user_message","id":"u-snake","content":[{"type":"text","text":"snake user"}]}}}`,
		`{"timestamp":"2026-12-21T10:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"agent_message","id":"a-snake","content":[{"type":"Text","text":"snake agent"}]}}}`,
		`{"timestamp":"2026-12-21T10:00:03Z","type":"response_item","payload":{"type":"agent_message","id":"a-resp","text":"response agent"}}`,
	}

	events := make([]*rollout.Event, 0, len(lines))
	for i, l := range lines {
		ev, err := rollout.Decode([]byte(l), int64((i+1)*100))
		if err != nil {
			t.Fatalf("Decode[%d]: %v", i, err)
		}
		events = append(events, ev)
	}
	items := eventsToItems(events)
	if len(items) != 4 {
		t.Fatalf("projected %d items, want 4: %+v", len(items), items)
	}
	if items[0].Role != "user" || items[0].Kind != "text" || items[0].Text != "legacy prompt" || items[0].ID == "" {
		t.Fatalf("items[0] = %+v, want legacy user_message with stable id", items[0])
	}
	if items[1].ID != "u-snake" || items[1].Role != "user" || items[1].Text != "snake user" {
		t.Fatalf("items[1] = %+v, want snake user_message item", items[1])
	}
	if items[2].ID != "a-snake" || items[2].Role != "assistant" || items[2].Text != "snake agent" {
		t.Fatalf("items[2] = %+v, want snake agent_message item", items[2])
	}
	if items[3].ID != "a-resp" || items[3].Role != "assistant" || items[3].Text != "response agent" {
		t.Fatalf("items[3] = %+v, want response_item agent_message", items[3])
	}
}

func TestToolArgumentsOnTheWire(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{`"{\"command\":\"ls\"}"`, `{"command":"ls"}`},
		{`{"q":1}`, `{"q":1}`},
		{`"[1,2]"`, `[1,2]`},
		{`"ls -l"`, `{"command":"ls -l"}`},
		{`null`, ""}, {`""`, ""},
	} {
		ev := decodeRolloutLine(t, `{"type":"response_item","payload":{"type":"function_call","name":"shell","arguments":`+tc.args+`}}`)
		items := eventToItems(ev, 1)
		if len(items) != 1 || string(items[0].ToolInput) != tc.want {
			t.Errorf("arguments %s: got %+v, want %s", tc.args, items, tc.want)
		}
	}
}

func TestFailedCommandWithoutExitCode(t *testing.T) {
	ev := decodeRolloutLine(t, `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"cmd","status":"failed"}}}`)
	items := eventToItems(ev, 1)
	if len(items) != 2 || items[1].Kind != "tool_result" || !items[1].IsError {
		t.Fatalf("missing failure: %+v", items)
	}
}
