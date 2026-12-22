package node

import (
	"context"

	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// The card-context reader is a package variable so tests can substitute a fake.
// Keep the original *Node signature on the node side; the engine accepts the
// narrower RelayPeer, which *Node satisfies via its Call adapter.
var larkContextFromGate = func(ctx context.Context, n *Node, cfg proto.AssistantLark, c larkCall) larkCardContext {
	return larkgate.LarkContextFromGate(ctx, n, cfg, c)
}

var larkContextFromCLI = func(ctx context.Context, n *Node, cfg proto.AssistantLark, c larkCall) larkCardContext {
	return larkgate.LarkContextFromCLI(ctx, n, cfg, c)
}

func init() {
	// The engine resolves the optional lark gate through the node's live module set.
	larkgate.SetModuleSet(nodeModules)
}
