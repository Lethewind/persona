package node

import (
	"context"

	larkgate "github.com/nwverse/persona/server/internal/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Inline message-preview rules live in internal/larkgate (W10-1d2). The node keeps only the *Node-bound
// verdict entry point, which resolves the call-aligned card metadata through the host context seam.

const (
	larkPreviewMaxBodyRunes    = larkgate.LarkPreviewMaxBodyRunes
	larkPreviewMinBodyRunes    = larkgate.LarkPreviewMinBodyRunes
	larkPreviewMaxBodyCapRunes = larkgate.LarkPreviewMaxBodyCapRunes
	larkPreviewMaxMentions     = larkgate.LarkPreviewMaxMentions
	larkPreviewMaxMentionRunes = larkgate.LarkPreviewMaxMentionRunes
)

var (
	larkPreviewVerdictEligible  = larkgate.LarkPreviewVerdictEligible
	larkPreviewEnabled          = larkgate.LarkPreviewEnabled
	larkPreviewMaxRunes         = larkgate.LarkPreviewMaxRunes
	larkMessagePreviewForCalls  = larkgate.LarkMessagePreviewForCalls
	larkPreviewCallStatic       = larkgate.LarkPreviewCallStatic
	larkMessagePreview          = larkgate.LarkMessagePreview
	larkMessagePreviewWithLimit = larkgate.LarkMessagePreviewWithLimit
	larkPreviewBody             = larkgate.LarkPreviewBody
	larkPreviewMentions         = larkgate.LarkPreviewMentions
	larkPreviewContentText      = larkgate.LarkPreviewContentText
	larkCLIMessageParts         = larkgate.LarkCLIMessageParts
)

// larkMessagePreviewForVerdict previews a whole-command card (a command_gate rule or an unclassified wrapper) only
// when inline preview is enabled and the command is one clean send/reply call. The metadata lookup is the same
// bounded, read-only one the summary uses.
func (n *Node) larkMessagePreviewForVerdict(ctx context.Context, cfg proto.AssistantLark, v larkVerdict) *proto.ApprovalMessagePreview {
	if !larkPreviewEnabled(cfg) || !larkPreviewVerdictEligible(v) || !larkPreviewCallStatic(v.Calls[0]) {
		return nil
	}
	return larkMessagePreviewForCalls(cfg, v.Calls, n.larkCardContexts(ctx, cfg, v.Calls))
}
