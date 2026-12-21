package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestBlockedPersonadRPCBash(t *testing.T) {
	hookInput := func(tool, command string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{
			"hook_event_name": "PreToolUse",
			"tool_name":       tool,
			"tool_input":      map[string]string{"command": command},
		})
		return raw
	}
	if !blockedPersonadRPCBash(hookInput("Bash", `printf '{"jsonrpc":"2.0"}' | personad mcp`)) {
		t.Fatal("raw MCP pipe was not blocked")
	}
	if !blockedPersonadRPCBash(hookInput("PowerShell", `personad node --stdio < request.json`)) {
		t.Fatal("raw node stdio invocation was not blocked")
	}
	if blockedPersonadRPCBash(hookInput("Bash", `personad tool kb_search '{"query":"meeting"}'`)) {
		t.Fatal("supported personad tool CLI was blocked")
	}
	if blockedPersonadRPCBash(hookInput("Bash", `personad status`)) {
		t.Fatal("personad status was blocked")
	}
	if blockedPersonadRPCBash(hookInput("Read", `personad mcp`)) {
		t.Fatal("non-shell tool was classified as a shell bypass")
	}
}

func TestRunHookDeniesPersonadRPCBeforeDialing(t *testing.T) {
	input, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "Bash",
		"tool_input":      map[string]string{"command": `echo '{"jsonrpc":"2.0","method":"tools/call"}' | personad mcp`},
	})
	var stdout bytes.Buffer
	RunHook(i18n.With(context.Background(), "en"), []string{HomeFlag, t.TempDir()}, bytes.NewReader(input), &stdout)
	var reply struct {
		HookSpecificOutput struct {
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &reply); err != nil {
		t.Fatalf("hook output %q: %v", stdout.String(), err)
	}
	if reply.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatalf("decision = %q, want deny", reply.HookSpecificOutput.PermissionDecision)
	}
	reason := reply.HookSpecificOutput.PermissionDecisionReason
	for _, want := range []string{"knowledge-base tools were not provided", "never claim the knowledge base is unreachable", "personad tool"} {
		if !strings.Contains(reason, want) {
			t.Errorf("denial reason misses %q: %s", want, reason)
		}
	}
}
