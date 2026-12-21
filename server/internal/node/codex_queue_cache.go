package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexQueueCacheTTL bounds how long a projected app-server queue is shown without a
// thread/queue/changed refresh. Session listing reads this cache only (never an RPC on the
// hot path); a queue/add updates it immediately and queue/changed refreshes it async (#21867).
var codexQueueCacheTTL = 30 * time.Second

func (n *Node) rememberCodexQueueTexts(threadID string, texts []string) {
	n.codexQueues.Remember(threadID, texts, time.Now())
}

func (n *Node) appendCodexQueueText(threadID, text string) {
	n.codexQueues.Append(threadID, text, time.Now(), codexQueueCacheTTL)
}

func (n *Node) codexCachedQueue(threadID string) ([]string, bool) {
	return n.codexQueues.Cached(threadID, time.Now(), codexQueueCacheTTL)
}

func (n *Node) codexQueuedTexts(threadID string) []string {
	texts, _ := n.codexCachedQueue(threadID)
	return texts
}

func (n *Node) codexTerminalQueueDispatch(ctx context.Context, id, kind string) (bool, error) {
	return n.cdxDriver().CodexTerminalQueueDispatch(ctx, id, kind)
}

func (n *Node) codexBusyAppServerRoute(id string) bool {
	c, t, err := n.codexOwner(id)
	if err != nil || c == nil || c.wire == nil || t.id == "" {
		return false
	}
	return t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.turn != ""
}

// refreshCodexQueueFromWire lists every queue page for one live remote and replaces the
// cached projection. Called from the queue/changed notification and after queue mutations; it
// coalesces per-thread refreshes and fences stale responses against newer writes/triggers
// without blocking session listing.
func (n *Node) refreshCodexQueueFromWire(c *codexRemote, threadID string) {
	if c == nil || c.wire == nil || threadID == "" {
		return
	}
	n.codexQueues.Refresh(threadID, c, listCodexQueueSnapshot, func(cur *codexRemote, clientIDs []string) {
		home := ""
		if cur != nil {
			home = cur.spec.Home
		}
		n.observeCodexQueueSnapshot(n.codexSessionIDFor(home, threadID), home, threadID, clientIDs, codexqueue.SourceWire, true)
		n.notifySessionsSoon()
	})
}

func listCodexQueueSnapshot(c *codexRemote, threadID string) ([]string, []string, error) {
	if c == nil || c.wire == nil {
		return nil, nil, context.Canceled
	}
	baseCtx := c.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, 8*time.Second)
	defer cancel()
	entries, err := codexQueueListAll(ctx, c, threadID)
	if err != nil {
		return nil, nil, err
	}
	texts, clientIDs := codexqueue.ExtractSnapshot(entries)
	return texts, clientIDs, nil
}
