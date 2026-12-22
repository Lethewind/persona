package larkgate

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// LarkCardContexts resolves the call-aligned card metadata for non-CLI calls. It is the engine
// twin of the node's (*Node).larkCardContexts loop: each call gets the gate lookup, falling back
// to the CLI context reader when the gate lookup did not resolve. The peer supplies the relay
// RPC transport; nil is valid for direct HTTP gates.
func LarkCardContexts(ctx context.Context, peer RelayPeer, cfg proto.AssistantLark, calls []LarkCall) []LarkCardContext {
	out := make([]LarkCardContext, len(calls))
	for i, c := range calls {
		if c.CLI {
			continue
		}
		parsed, ok := ParseCleanLarkMessage(c)
		if !ok {
			continue
		}
		if _, _, _, ok := LarkEffectiveTarget(c, parsed); !ok {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, LarkCardContextTimeout)
		meta := LarkContextFromGate(callCtx, peer, cfg, c)
		if !meta.OK {
			meta = LarkContextFromCLI(callCtx, peer, cfg, c)
		}
		cancel()
		out[i] = meta
	}
	return out
}
