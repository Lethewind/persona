package larkgate

import (
	"strings"

	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
)

// A static argument list still has to pass the configured gate's parser,
// route rules and bypass checks before a read-only dispatch can run it.
func ProveGateReadOnlyArgs(cfg proto.AssistantLark, gateIdx int, args []string, cwd string, literal func(int) bool) bool {
	gate := cfg.Gates[gateIdx]
	if !larkgateport.LocalQuery(gate.Command, args, nil, literal) && !larkgateport.StaticReadRequest(args) {
		return false
	}
	c, deny, ok := ParseGateCall(gate, args, nil, nil, cwd, literal)
	if !ok || deny != "" || c.FileBody || c.QueryUnknown || c.DataInQuery {
		return false
	}
	c.Gate = gateIdx
	return LarkCallRead(cfg.Gates, c) && LarkDecision(cfg, c) == "allow" && LarkCallCanBypass(cfg.Gates, c)
}

// Both hook commands and actual runtime argv must prove a read. Preserve the
// distinction between an unproven read and a read refused by the user's rules.
func ProveLarkCLIReadOnlyArgs(cfg proto.AssistantLark, args []string, risk LarkRisk, remote, actual bool) string {
	if !larkgateport.ReadonlyArgs(args, LarkCLIKnownBoolFlags, LarkCLIKnownValueFlags, LarkCLIRead) {
		return "node-larkgate.readonly_required"
	}
	c, deny, ok := ParseLarkCLIArgs(args, risk, remote, actual)
	if !ok || deny != "" || c.Risk == LarkCLIMissing || LarkInvalidClientIDReason(c) != "" ||
		!c.CliRead() || !LarkCallRead(cfg.Gates, c) || c.IsCLIResourceDownload() || LarkDeletionCall(c) ||
		c.Method == "CLI" && LarkCLIKnownWrites[strings.Trim(c.Path, "/")] {
		return "node-larkgate.readonly_required"
	}
	if LarkDecision(cfg, c) != "allow" {
		return "node-larkgate.runtime_denied"
	}
	return ""
}
