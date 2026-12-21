package readonlyguard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadToolMessagesParentAndSubagent(t *testing.T) {
	dir := t.TempDir()
	sessionPath := filepath.Join(dir, "sess-1.jsonl")
	parentTranscript := `{"type":"assistant","message":{"id":"msg-1","content":[{"type":"tool_use","id":"use-1"},{"type":"tool_use","id":"use-2"}]}}` + "\n"
	if err := os.WriteFile(sessionPath, []byte(parentTranscript), 0o600); err != nil {
		t.Fatal(err)
	}
	msgs := ReadToolMessages(sessionPath, "sess-1", "", "use-1")
	if msgs.byUse["use-1"] != "msg-1" || msgs.byUse["use-2"] != "msg-1" || msgs.latest != "msg-1" {
		t.Fatalf("unexpected parent messages: %+v", msgs)
	}

	subDir := filepath.Join(dir, "sess-1", "subagents")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	subPath := filepath.Join(subDir, "agent-child1.jsonl")
	subTranscript := `{"type":"assistant","message":{"id":"sub-msg-1","content":[{"type":"tool_use","id":"sub-use-1"}]}}` + "\n"
	if err := os.WriteFile(subPath, []byte(subTranscript), 0o600); err != nil {
		t.Fatal(err)
	}
	subMsgs := ReadToolMessages(sessionPath, "sess-1", "child1", "sub-use-1")
	if subMsgs.byUse["sub-use-1"] != "sub-msg-1" || subMsgs.latest != "sub-msg-1" {
		t.Fatalf("unexpected subagent messages via session path: %+v", subMsgs)
	}
	directSub := ReadToolMessages(subPath, "sess-1", "agent-child1", "sub-use-1")
	if directSub.byUse["sub-use-1"] != "sub-msg-1" {
		t.Fatalf("unexpected subagent messages via direct path: %+v", directSub)
	}
	if bad := ReadToolMessages(sessionPath, "sess-1", "../escape", "use-1"); bad.latest != "" || len(bad.byUse) != 0 {
		t.Fatalf("expected traversal agent to be rejected, got %+v", bad)
	}
}
