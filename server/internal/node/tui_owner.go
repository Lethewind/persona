package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/devicewire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tui"
)

var _ tui.RecoveryHost = tuiRecoveryHost{}

// tuiRecoveryHost is the node-side implementation of the single narrow port the assistant TUI recovery owner
// needs. It keeps the hub peer, record store, stop-loss gate and admission inside the node root; the owner never
// holds *Node.
type tuiRecoveryHost struct{ n *Node }

func (h tuiRecoveryHost) Logf(format string, args ...any) { h.n.logf(format, args...) }

func (h tuiRecoveryHost) NotifySoon() { h.n.notifySessionsSoon() }

func (h tuiRecoveryHost) ReportModelInput(ctx context.Context, proof devicewire.ModelInputReport) error {
	return h.n.peer.Call(ctx, "session.model_input", proof, nil)
}

func (h tuiRecoveryHost) RememberDeliveryUnknown(session, message string, p *nodeassistant.Process, lookupCurrent bool) {
	if lookupCurrent && p == nil {
		p = h.n.localSessionProc(session)
	}
	h.n.rememberAssistantExitError(session, message, "delivery_unknown", p)
}

func (h tuiRecoveryHost) WaitReady(ctx context.Context) error { return h.n.stopLoss.WaitReady(ctx) }

// RestartForPendingInput runs the hub model decision, origin/category attestation, admission and local-process
// lookup for a pending-input restart, preserving the order and gates of the former recoverTUIInputs.
func (h tuiRecoveryHost) RestartForPendingInput(ctx context.Context, id string) (*nodeassistant.Process, bool) {
	launcher, execution, allowed := h.n.assistantModelDecision(ctx, id)
	if !allowed || !execution.OriginKnown || !execution.Interactive || execution.Visitor || execution.Origin == originInbox {
		return nil, false
	}
	if execution.Categories == nil && !execution.CategoriesUnknown {
		h.n.failClosedUnattestedSessionCategories(id)
	}
	execution.OriginDecisionRequired = true
	if _, err := h.n.admitAssistant(ctx, assistantMessage{id: id, launcher: launcher}, execution); err != nil {
		h.n.logf("assistant %s: could not restart Claude Code for pending input: %v", short(id), err)
		return nil, false
	}
	return h.n.localSessionProc(id), true
}

// newTUIOwner assembles the recovery owner with the node's data dir, record store and host.
func newTUIOwner(n *Node) *tui.Owner {
	owner := tui.New(n.dir, n.state, tuiRecoveryHost{n: n})
	return owner
}

// tuiOwner lazily assembles the owner. Production constructs it on first use; white-box test fixtures that build a
// Node without New get the same host. This is assembly, not a forwarding wrapper: the owner and its state live in
// assistant/tui.
func (n *Node) tuiOwner() *tui.Owner {
	n.tuiOnce.Do(func() { n.tui = newTUIOwner(n) })
	return n.tui
}

// MatchClaudeStartDialog is the node's start-up dialog table for the interactive TUI bridge process
// (`personad assistant-tui`), which cannot import the node root. It returns the dialog name, the keys to send and
// whether it is the Bypass Permissions confirmation.
func MatchClaudeStartDialog(plain string, acceptBypass bool) (string, []string, bool) {
	d, keys := matchStartDialog(claudeStartDialogs, plain, startDialogPolicy{AcceptBypass: acceptBypass})
	if d == nil {
		return "", nil, false
	}
	return d.Name, keys, d.Name == startDialogBypass
}
