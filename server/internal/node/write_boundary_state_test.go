package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A conversation started with the write boundary is checked as the main conversation even when this node's session
// state does not say so: it has no state for it yet, or it adopted the conversation without its main mark. Writes
// outside what the boundary allows are refused and a read-only command goes on; since only the hook vouches for it, a
// write the boundary allows gets no explicit allow either (the usual permissions decide), so the hook's word only ever
// tightens. A conversation whose hook does not say so is left as before.
func TestWriteBoundaryAppliesToAProtectedConversationWithoutItsState(t *testing.T) {
	n, _ := runtimeNode(t)
	n.setPolicy(proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}}, n.policy.Snapshot().FetchedAt())
	n.setPolicy(n.policyConfig(), time.Now())
	assistantDir := n.assistantDirOf(".persona/assistant")
	cwd := t.TempDir()
	hook := func(tool string, input map[string]any) json.RawMessage {
		b, _ := json.Marshal(hookInput{HookEventName: "PreToolUse", ToolName: tool, ToolInput: hookFixturePayload(input), SessionID: "wb-unknown-state", Cwd: cwd})
		return b
	}
	// answer is the hook's answer: its permissionDecision, "continue" for {"continue":true}, "" for nothing.
	answer := func(t *testing.T, input json.RawMessage, protected bool) string {
		t.Helper()
		resp, err := n.handleHook(context.Background(), sockRequest{Kind: "hook", Input: input, WriteBoundary: protected})
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Continue bool `json:"continue"`
			Specific struct {
				Decision string `json:"permissionDecision"`
			} `json:"hookSpecificOutput"`
		}
		b, _ := json.Marshal(resp)
		_ = json.Unmarshal(b, &out)
		if out.Specific.Decision == "" && out.Continue {
			return "continue"
		}
		return out.Specific.Decision
	}
	outside := filepath.Join(t.TempDir(), "notes.txt")
	edit := hook("Edit", map[string]any{"file_path": outside, "old_string": "a", "new_string": "b"})
	bashWrite := hook("Bash", map[string]any{"command": "touch " + outside})
	for _, tc := range []struct {
		name      string
		input     json.RawMessage
		protected bool
		want      string
	}{
		{name: "protected Edit outside", input: edit, protected: true, want: "deny"},
		{name: "protected Write in the assistant directory", input: hook("Write", map[string]any{"file_path": filepath.Join(assistantDir, "notes.md"), "content": "x"}), protected: true, want: ""},
		{name: "protected Bash unconfined", input: bashWrite, protected: true, want: "deny"},
		{name: "protected PowerShell unconfined", input: hook("PowerShell", map[string]any{"command": "Set-Content -Path '" + outside + "' -Value x"}), protected: true, want: "deny"},
		{name: "unprotected Edit outside", input: edit, want: ""},
		{name: "unprotected Bash write outside", input: bashWrite, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := answer(t, tc.input, tc.protected); got != tc.want {
				t.Fatalf("answer %q, want %q", got, tc.want)
			}
		})
	}
}
