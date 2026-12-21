package nodeclient

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/shellread"
)

// personadRPCDenyReason is model-facing on purpose: the Agent must both stop the bypass and
// report the actual tool-availability state instead of inventing a knowledge-base outage.
func personadRPCDenyReason(ctx context.Context) string {
	return i18n.T(i18n.From(ctx), "node-write-boundary.personad_rpc_bypass")
}

type hookBashInput struct {
	HookEventName string `json:"hook_event_name"`
	ToolName      string `json:"tool_name"`
	ToolInput     struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

func blockedPersonadRPCBash(input json.RawMessage) bool {
	var in hookBashInput
	if json.Unmarshal(input, &in) != nil || in.HookEventName != "PreToolUse" {
		return false
	}
	return personadRPCCommandBlocked(in.ToolName, in.ToolInput.Command)
}

func personadRPCCommandBlocked(tool, command string) bool {
	if tool != "Bash" && tool != "PowerShell" {
		return false
	}
	return shellread.PersonadJSONRPCBypass(command)
}

func personadRPCToolInputBlocked(tool string, raw json.RawMessage) bool {
	var payload struct {
		Command string `json:"command"`
	}
	return json.Unmarshal(raw, &payload) == nil && personadRPCCommandBlocked(tool, payload.Command)
}

func personadRPCDenyOutput(ctx context.Context) json.RawMessage {
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny",
		"permissionDecisionReason": personadRPCDenyReason(ctx),
	}})
	return out
}
