package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// detachAssistantForRestart checks the process, its work and any required inventory revision at removal.
func (n *Node) detachAssistantForRestart(p *nodeassistant.Process, tasksRevision *uint64, recovering bool) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.processes.DetachForRestart(p, tasksRevision, recovering) {
		return false
	}
	p.KeepLaunch(&n.policy)
	n.seat().Forget(p, true) // replacement: retire session only, keep the chain for the successor rebind (#33387 P1)
	return true
}

func (n *Node) codexDecider(c *nodeassistant.CodexConn) nodeassistant.CodexDecider {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return n.decideCodex(ctx, c, method, params)
	}
}

func (n *Node) decideCodex(ctx context.Context, c *nodeassistant.CodexConn, method string, raw json.RawMessage) (any, error) {
	return c.Decide(context.WithValue(ctx, codexApprovalOwner{}, c), codexApprovals{n: n, c: c}, method, raw)
}

func unwrapShell(cmd string) string { return nodekit.UnwrapShell(cmd) }

func codexInteractionID(session, method, item, approval, server string) string {
	return nodekit.CodexInteractionID(session, method, item, approval, server)
}

func (n *Node) assistantTitle(id, cwd string) string {
	if p := n.transcriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			if t := n.meta(p, st).title; t != "" {
				return t
			}
		}
	}
	return filepath.Base(cwd)
}

// codexApprovals answers c's approvals from the records, policy and gates of the node that c's process is on by then.
type codexApprovals struct {
	n *Node
	c *nodeassistant.CodexConn
}

func (g codexApprovals) node() *Node { return ownerOf(g.c.Process(), g.n) }

func (g codexApprovals) Mode(id string) string {
	mode, _ := g.node().modesOf(id)
	return mode
}
func (g codexApprovals) Title(id, cwd string) string { return g.node().assistantTitle(id, cwd) }
func (g codexApprovals) WritePolicy(ctx context.Context) (proto.AssistantWriteBoundary, int64, bool) {
	return g.node().policySnapshot(ctx).Boundary()
}
func (g codexApprovals) Bounded(ctx context.Context, id string, launched proto.AssistantWriteBoundary) bool {
	_, main := g.node().writeBoundaryMain(id)
	return (main || !launched.IsZero()) && g.node().writes().CodexApplies(ctx, launched)
}
func (g codexApprovals) GateFiles(ctx context.Context, cwd string, ix proto.Interaction, targets []string) (proto.Resolution, bool, bool) {
	n := g.node()
	boundary := n.fileBoundaryDecision(ctx, ix.SessionID, cwd, ix.ToolName, ix.ToolInput, targets)
	res, handled, _ := n.resolveWriteBoundary(ctx, ix, boundary)
	return res, handled, boundary.Action() == writeboundary.Allow
}
func (g codexApprovals) GateCommand(ctx context.Context, cwd, command string, ix proto.Interaction) (string, proto.Resolution, error) {
	out, err := g.node().larkCheckOutcome(ctx, ix.SessionID, cwd, command, ix)
	return out.decision, nodeassistant.GateRefusal(out.userNote, out.reason), err
}
func (g codexApprovals) MemoryRefusal(id, origin string, paths []string, grantRoot, cwd, startedIn string) string {
	n := g.node()
	if (origin == originInbox || n.assistantOrigin(id) == originInbox) && n.codexPathsTouchSharedMemory(paths, grantRoot, cwd, startedIn) {
		return inboxMemoryWriteRefusal
	}
	return ""
}
func (g codexApprovals) Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	return g.n.askCodexOwner(ctx, g.c, ix)
}
