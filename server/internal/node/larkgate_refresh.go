package node

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/node/actionbatchgate"
	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() {
	nodeRPC(nodeproto.InspectBatch, (*Node).inspectActionBatch)
	nodeRPC(nodeproto.ApproveBatch, (*Node).approveActionBatch)
	nodeRPC(assistantwire.MethodAssistantLarkInvalidate, (*Node).invalidateAssistantLark)
}

func (n *Node) invalidateAssistantLark(ctx context.Context, _ buswire.None) (buswire.None, error) {
	_, _ = n.invalidateToolVisibility(ctx, struct{}{})
	n.policy.Invalidate()
	n.actionBatches.Reset()
	if n.runtimeWriteProfilesConnected() {
		go n.assistantLark(context.WithoutCancel(ctx))
	}
	return buswire.None{}, nil
}

func (n *Node) assistantLarkInvalid() bool { return n.policy.Snapshot().Invalid() }

// observeAssistantLarkTransport invalidates on a transport replacement or loss, including a resident connection resumed
// in place. The first observation only establishes the baseline; a new Node already starts with no cached rules.
func (n *Node) observeAssistantLarkTransport() {
	var epoch uint64
	var live bool
	if n.peer != nil {
		epoch, live = n.peer.TransportEpoch()
	}
	n.observeAssistantLarkTransportState(epoch, live)
}

func (n *Node) observeAssistantLarkTransportState(epoch uint64, live bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.larkCfgTransportSeen && (n.larkCfgTransport != epoch || n.larkCfgTransportLive != live) {
		n.policy.Invalidate()
		n.actionBatches.Reset()
	}
	n.larkCfgTransport = epoch
	n.larkCfgTransportLive = live
	n.larkCfgTransportSeen = true
}

func (n *Node) inspectActionBatch(ctx context.Context, b proto.ActionBatch) ([]proto.ActionContext, error) {
	return n.prepareActionBatch(ctx, b, false)
}
func (n *Node) approveActionBatch(ctx context.Context, b proto.ActionBatch) (bool, error) {
	_, err := n.prepareActionBatch(ctx, b, true)
	return err == nil, err
}

// A resident connection can lose its transport without replacing the Node.
func (n *Node) batchOrigin(session string) (string, uint64, bool) {
	if n.peer == nil || session == "" || !n.isAssistantSession(session) || n.isSpaceSession(session) || n.isRemoteRuntimeSession(session) {
		return "", 0, false
	}
	origin, cwd := n.assistantOriginCwd(session)
	guest, _, _, _, _ := n.guestSessionInfo(session, cwd)
	mode, _ := n.modesOf(session)
	epoch, live := n.peer.TransportEpoch()
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.machineID, epoch, live && !guest && origin != originInbox && mode != proto.ModePlan && !n.assistantLarkInvalid()
}

func (n *Node) prepareActionBatch(ctx context.Context, b proto.ActionBatch, approve bool) ([]proto.ActionContext, error) {
	snapshot := n.policySnapshot(ctx)
	cfg, known := snapshot.Config(), snapshot.Verified()
	machine, epoch, local := n.batchOrigin(string(b.SessionID))
	if !known || !local || machine != string(b.MachineID) || len(b.Items) > actionbatch.MaxItems {
		return nil, actionbatchgate.ErrUnavailable
	}
	gates := make([]proto.CommandGate, len(b.Items))
	calls := make([]larkCall, len(b.Items))
	for i, a := range b.Items {
		index := slices.IndexFunc(cfg.Gates, func(g proto.CommandGate) bool { return g.Command == a.Command })
		if index < 0 {
			return nil, actionbatchgate.ErrUnavailable
		}
		g := cfg.Gates[index]
		c := larkCall{Gate: index, Method: a.Method, Path: a.Path, Query: a.Query, Account: normalizeAgentAccount(a.Account), Body: a.Body, BodyLiteral: true}
		if _, ok := gateAgentToken(g); !ok || !larkgate.IsLarkGateTitle(g.Title) || !larkCallUserMessageSend(c) || larkDecision(cfg, c) != "confirm" || larkCallHasVoiceHardBlocks(cfg, c) {
			return nil, actionbatchgate.ErrUnavailable
		}
		gates[i], calls[i] = g, c
	}
	if ctx.Err() != nil || n.actionBatches.Prepare(b, machine, epoch, snapshot.Generation(), gates, approve) != nil {
		return nil, actionbatchgate.ErrUnavailable
	}
	if approve {
		return nil, nil
	}
	meta := make([]proto.ActionContext, len(calls))
	for i, c := range calls {
		bounded, cancel := context.WithTimeout(ctx, larkCardContextTimeout)
		m := larkContextFromGate(bounded, n, cfg, c)
		cancel()
		meta[i] = proto.ActionContext{Chat: larkgate.StripUnsafeDisplay(m.Chat), Sender: larkgate.StripUnsafeDisplay(m.ReplySender), Excerpt: larkgate.StripUnsafeDisplay(m.ReplyText)}
	}
	return meta, nil
}

func (n *Node) matchBatch(ctx context.Context, generation uint64, session string, g proto.CommandGate, c larkCall, consume bool) (proto.LarkLetThrough, bool) {
	if c.Method != "POST" || !larkCallUserMessageSend(c) || !consume && !c.BodyLiteral && strings.Contains(c.Body, "$") {
		return proto.LarkLetThrough{}, false
	}
	machine, epoch, local := n.batchOrigin(session)
	if !local || n.policy.Snapshot().Generation() != generation {
		return proto.LarkLetThrough{}, false
	}
	a := proto.ExternalAction{Connector: actionbatch.Lark, Command: g.Command, Account: cmp.Or(c.Account, "1"), Method: c.Method, Path: c.Path, Query: c.Query, Body: c.Body}
	if consume {
		return n.actionBatches.Consume(machine, session, epoch, generation, a)
	}
	return n.actionBatches.Arm(machine, session, epoch, generation, a, func(card string) bool {
		check, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var received bool
		return n.peer.Call(check, nodeproto.DeliveryConfirmed, card, &received) == nil && received && n.policy.Snapshot().Generation() == generation
	})
}
