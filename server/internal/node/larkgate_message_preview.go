package node

import (
	"context"

	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Inline message-preview rules live in internal/node/larkgate (W10-1d2). The node keeps only the *Node-bound
// verdict entry point, which resolves the call-aligned card metadata through the host context seam.

var (
	larkMessagePreviewForCalls = larkgate.LarkMessagePreviewForCalls
)

// larkMessagePreviewForVerdict previews a whole-command card (a command_gate rule or an unclassified wrapper) only
// when inline preview is enabled and the command is one clean send/reply call. The metadata lookup is the same
// bounded, read-only one the summary uses.
func (n *Node) larkMessagePreviewForVerdict(ctx context.Context, cfg proto.AssistantLark, v larkVerdict) *proto.ApprovalMessagePreview {
	if !larkgate.LarkPreviewEnabled(cfg) || !larkgate.LarkPreviewVerdictEligible(v) || !larkgate.LarkPreviewCallStatic(v.Calls[0]) {
		return nil
	}
	return larkMessagePreviewForCalls(cfg, v.Calls, n.larkCardContexts(ctx, cfg, v.Calls))
}
