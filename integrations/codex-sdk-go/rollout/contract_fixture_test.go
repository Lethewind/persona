package rollout

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRealCodexFixtureContract decodes the canonical Codex 0.163 rollout
// fixture maintained by the server's transcript tests. It is the protocol
// contract: the SDK must read every line and model the event families the
// server depends on. The test skips when the fixture is not present (a
// standalone module checkout consumed via go get).
func TestRealCodexFixtureContract(t *testing.T) {
	// From integrations/codex-sdk-go/rollout the repository root is three
	// levels up.
	candidates := []string{
		filepath.Join("..", "..", "..", "server", "internal", "transcript", "testdata", "codex-0.163.jsonl"),
	}
	path := ""
	for _, c := range candidates {
		if fileExists(c) {
			path = c
			break
		}
	}
	if path == "" {
		t.Skip("server codex-0.163.jsonl fixture not present beside this module")
	}

	events, err := ReadAll(path)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(events) != 74 {
		t.Fatalf("fixture lines = %d, want 74", len(events))
	}

	var (
		sessionMeta, turnContext, taskStarted, taskComplete, turnAborted int
		messages, reasoning, fnCalls, customCalls                        int
		tokenCounts, usageRecords                                        int
		userMsgs, assistantMsgs                                          int
		lastTotal                                                        int64
	)
	for _, ev := range events {
		switch ev.Type {
		case TypeSessionMeta:
			sessionMeta++
		case TypeTurnContext:
			turnContext++
		case TypeTokenUsage:
			usageRecords++
		}
		switch ev.PayloadType {
		case PayloadTaskStarted:
			taskStarted++
		case PayloadTaskComplete:
			taskComplete++
		case "turn_aborted":
			turnAborted++
		case PayloadTokenCount:
			tokenCounts++
			if ev.Message != nil && ev.Message.Info != nil {
				if total := ev.Message.Info.Total.Total; total > lastTotal {
					lastTotal = total
				}
			}
		case PayloadMessage:
			messages++
			if ev.Item != nil {
				switch ev.Item.Role {
				case "user":
					userMsgs++
				case "assistant":
					assistantMsgs++
				}
			}
		case PayloadReasoning:
			reasoning++
		case PayloadFunctionCall:
			fnCalls++
		case PayloadCustomToolCall:
			customCalls++
		}
	}
	if sessionMeta != 1 {
		t.Errorf("session_meta = %d, want 1", sessionMeta)
	}
	if turnContext != 2 {
		t.Errorf("turn_context = %d, want 2", turnContext)
	}
	if taskStarted != 1 {
		t.Errorf("task_started = %d, want 1", taskStarted)
	}
	if taskComplete != 1 {
		t.Errorf("task_complete = %d, want 1", taskComplete)
	}
	if turnAborted != 1 {
		t.Errorf("turn_aborted = %d, want 1", turnAborted)
	}
	if tokenCounts < 8 {
		t.Errorf("token_count payloads = %d, want >= 8", tokenCounts)
	}
	if usageRecords != 8 {
		t.Errorf("token_usage_record = %d, want 8", usageRecords)
	}
	if messages != 9 {
		t.Errorf("message items = %d, want 9", messages)
	}
	if userMsgs != 3 || assistantMsgs != 2 {
		t.Errorf("roles user=%d assistant=%d, want 3/2", userMsgs, assistantMsgs)
	}
	if reasoning == 0 {
		t.Error("expected reasoning items")
	}
	if fnCalls == 0 && customCalls == 0 {
		t.Error("expected tool call items")
	}
	if lastTotal == 0 {
		t.Error("expected a growing token total from token_count")
	}

	// The real Codex 0.163 rollout writes snake_case
	// sandbox_policy.network_access as a boolean. One turn_context carries an
	// explicit false; the danger-full-access context omits the key. The
	// pointer must preserve that distinction.
	var networkAccessPresent, networkAccessFalse int
	for _, ev := range events {
		if ev.Type != TypeTurnContext || ev.Context == nil || ev.Context.SandboxPolicy == nil {
			continue
		}
		na := ev.Context.SandboxPolicy.NetworkAccess
		if na == nil {
			continue
		}
		networkAccessPresent++
		if !*na {
			networkAccessFalse++
		}
	}
	if networkAccessPresent != 1 || networkAccessFalse != 1 {
		t.Fatalf("codex-0.163.jsonl network_access present=%d explicit-false=%d, want 1/1 (snake_case boolean)",
			networkAccessPresent, networkAccessFalse)
	}

	// Every event must retain a start offset and be re-readable by cursor.
	for i, ev := range events {
		if ev.Offset < 0 {
			t.Fatalf("event %d negative offset", i)
		}
	}

	// Real Codex 0.163 AgentMessage items use capitalized "Text" content
	// blocks; Item.TextContent must extract non-empty text for each of them.
	agentMessages := 0
	for _, ev := range events {
		if ev.Item != nil && ev.Item.Type == "AgentMessage" {
			agentMessages++
			if got := ev.Item.TextContent(); got == "" {
				t.Fatalf("AgentMessage %s TextContent() is empty", ev.Item.ID)
			}
		}
	}
	if agentMessages != 2 {
		t.Fatalf("codex-0.163.jsonl AgentMessage count = %d, want 2", agentMessages)
	}
}

func TestRealUsageFixtureContract(t *testing.T) {
	path := filepath.Join("..", "..", "..", "server", "internal", "node", "testdata", "usagewindows", "codex-rollout.jsonl")
	if !fileExists(path) {
		t.Skip("usage windows fixture not present")
	}
	events, err := ReadAll(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 6 {
		t.Fatalf("lines = %d want 6", len(events))
	}
	var sawAgentMessage bool
	for _, ev := range events {
		if ev.PayloadType == PayloadAgentMessage && ev.Message != nil && ev.Message.Message == "done" {
			sawAgentMessage = true
		}
	}
	if !sawAgentMessage {
		t.Error("agent_message done not decoded")
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
