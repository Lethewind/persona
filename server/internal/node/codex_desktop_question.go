package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// codexReplyDesktop answers one Codex question card. The full wait/steer state
// machine lives in the engine Driver; this shell adapts the node card DTO.
func (n *Node) codexReplyDesktop(ctx context.Context, session string, card *codexCard, r proto.Resolution, canWait, allowNative bool) error {
	if card == nil {
		return n.cdxDriver().CodexReplyDesktop(ctx, session, nil, r, canWait, allowNative)
	}
	cdxCard := toCdxCard(card)
	return n.cdxDriver().CodexReplyDesktop(ctx, session, &cdxCard, r, canWait, allowNative)
}
