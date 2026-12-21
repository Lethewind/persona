package readonlycmd

import (
	"encoding/json"
	"testing"
)

func TestPersonadJSONRPCBypassIsDeniedBeforeReadonlyClassification(t *testing.T) {
	raw, err := json.Marshal(map[string]string{
		"command": `printf '%s\n' '{"jsonrpc":"2.0","method":"tools/call"}' | personad mcp`,
	})
	if err != nil {
		t.Fatal(err)
	}
	verdict := Evaluate(raw, t.TempDir(), nil)
	if verdict.Allowed || verdict.Code != "deny_command_unproven" || verdict.Subject != "personad" {
		t.Fatalf("verdict = %+v, want denied raw personad RPC", verdict)
	}
}
