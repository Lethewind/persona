package node

import (
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) policyRecords() execpolicy.Records { return execpolicy.OpenRecords(n.dir, n.logf) }
func (n *Node) seedWriteBoundaryPolicy()          { n.policyRecords().Seed(&n.policy) }
func (n *Node) confirmWriteBoundarySeed(manager string) {
	n.policyRecords().Confirm(&n.policy, manager)
}

func (n *Node) loadWriteBoundaryStarts() { n.policyRecords().LoadStarts(&n.policy) }
func (n *Node) recordWriteBoundaryStart(id string, main, inbox bool, b proto.AssistantWriteBoundary) {
	n.policyRecords().RecordStart(n.policy.Snapshot(), id, main, inbox, b)
}

func (n *Node) noteWriteBoundaryStart(id string, b proto.AssistantWriteBoundary) {
	n.policyRecords().Note(id, b)
}

func (n *Node) recordHeldWriteBoundary() {
	snap := n.policy.Snapshot()
	b, _, _ := snap.Boundary()
	if snap.Sequence() != 0 {
		n.recordWriteBoundary(b, snap.Sequence())
	}
}

func (n *Node) recordWriteBoundary(b proto.AssistantWriteBoundary, seq int64) {
	n.mu.Lock()
	ended := n.recoveryClosed
	n.mu.Unlock()
	if !ended {
		n.policyRecords().Record(n.assistantManagerID.Load(), b, seq)
	}
}
