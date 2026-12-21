package nodecmd

import (
	"context"
	"log"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

// bindStopLoss registers nodeproto.MethodStopLossSync via node.Bind so the node root's
// handleMethod switch stays frozen (TestNodeHandleMethodFreeze).
func bindStopLoss(methods *node.Methods, _, _ string, _ *log.Logger) {
	BindStopLossWithFence(methods, stoploss.NewFence(), nil)
}

// BindStopLossWithFence registers nodeproto.MethodStopLossSync on methods, delegating first to
// the active Node's context-bound sync handler and falling back to fence/onCancel when invoked standalone.
func BindStopLossWithFence(methods *node.Methods, fence *stoploss.Fence, onCancel func(context.Context, proto.StopLossSnapshot) int) {
	node.Bind(methods, nodeproto.MethodStopLossSync, func(ctx context.Context, p proto.StopLossSyncParams) (proto.StopLossSyncResult, error) {
		if res, ok, err := stoploss.DispatchSync(ctx, p); ok {
			return res, err
		}
		applied, rev := fence.ApplySnapshot(p.Snapshot)
		interrupted := 0
		if applied && onCancel != nil {
			interrupted = onCancel(ctx, p.Snapshot)
		}
		return proto.StopLossSyncResult{AppliedRevision: rev, Interrupted: interrupted}, nil
	})
}
