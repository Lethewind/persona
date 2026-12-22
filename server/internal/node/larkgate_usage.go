package node

import (
	"path/filepath"

	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Usage/wrapper rules live in internal/node/larkgate (W10-1d2); the node keeps the
// host-bound wrapper-presence check against the assistant's launch directory.

var (
	gateUsageArgs       = larkgate.GateUsageArgs
	gateUsageRequested  = larkgate.GateUsageRequested
	gateUsage           = larkgate.GateUsageText
	gateCommandWrapper  = larkgate.GateCommandWrapper
	gateUsagePipeline   = larkgate.GateUsagePipeline
	gateUsageLineFilter = larkgate.GateUsageLineFilter
	gateWrapperMark     = larkgate.GateWrapperMark
	legacyWrapperMark   = larkgate.LegacyWrapperMark
)

// hasGateUsageWrapper checks the assistant's launch directory for a wrapper
// that handles usage before loading any extension code.
func (n *Node) hasGateUsageWrapper(launchCwd string, g proto.CommandGate) bool {
	script := n.gateScript(launchCwd, &g)
	if launchCwd == "" || !safeCommandName(g.Command) || script == "" {
		return false
	}
	body, err := larkgate.ReadSafeRegularBodyFile(filepath.Join(n.assistantBin(launchCwd), g.Command))
	return err == nil && string(body) == gateCommandWrapper(g, script)
}
