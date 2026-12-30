package node

import (
	"context"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) refreshAssistantCodexQueue(c *nodeassistant.CodexConn, thread string) {
	if c != nil && thread != "" {
		c.RefreshQueue(thread, func() { n.notifySessionsSoon() })
	}
}

func (n *Node) assistantCodexSendNow(ctx context.Context, p *nodeassistant.Process) (bool, error) {
	c := p.Codex()
	if c == nil {
		return false, refusal("queue_unsupported", "No live Codex connection.", nil)
	}
	sent, err := c.SendQueuedNow(ctx, displayedRevision(ctx))
	if err != nil {
		n.notifySessionsSoon()
	} else {
		n.notifySessions()
	}
	return sent, err
}

func (n *Node) assistantCodexEditQueue(ctx context.Context, p *nodeassistant.Process, keep []int, expected []string, revision string) (proto.QueueEdit, error) {
	c := p.Codex()
	if c == nil {
		return proto.QueueEdit{}, refusal("queue_unsupported", "this conversation's agent takes messages as they come: nothing waits", nil)
	}
	return c.EditQueued(ctx, keep, expected, revision, n.notifySessions, func() { n.notifySessionsSoon() })
}
