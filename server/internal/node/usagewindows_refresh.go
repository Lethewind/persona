package node

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

// usage.windows.refresh runs one manual polling round. The mode decision lives
// in the orchestrator leaf; this RPC keeps the *Node snapshot/round wiring.
func init() { nodeRPC("usage.windows.refresh", (*Node).usageWindowsRefresh) }

func (n *Node) usageWindowsRefresh(ctx context.Context, _ struct{}) (proto.UsageSnapshot, error) {
	st := &n.usageWin
	st.mu.Lock()
	off := st.off
	st.mu.Unlock()
	if off {
		return n.usageSnapshot(), nil
	}
	n.refreshUsageWindowsMode(ctx, orchestrator.Manual)
	if err := ctx.Err(); err != nil {
		return proto.UsageSnapshot{}, fmt.Errorf("usage windows refresh: %w", err)
	}
	return n.usageSnapshot(), nil
}
