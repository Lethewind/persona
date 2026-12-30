package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
)

// Live rows request renewal before this freshness window closes (#21867).
const codexQueueCacheTTL = 30 * time.Second

type queueRevisionKey struct{}

func displayedRevision(ctx context.Context) string {
	revision, _ := ctx.Value(queueRevisionKey{}).(string)
	return revision
}

// codexTerminalQueueDispatch is whether a message sent to the terminal of a Codex goes to its app-server instead: the
// one that runs the thread there has a turn under way.
func (n *Node) codexTerminalQueueDispatch(ctx context.Context, id string) (bool, error) {
	route, routed := sessionRouteFrom(ctx)
	if !routed || route.Kind != proto.SessionRouteTerminal {
		return false, nil
	}
	if _, err := n.paneForRoute(id, route); err != nil {
		return false, err
	}
	c, t, err := n.codexOwner(id)
	return err == nil && c.wire != nil && t.id != "" &&
		(t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.turn != ""), nil
}

// Registration and inventory removal share c.mu. A late connection can
// only touch its own cache. Refresh callbacks never take the owner lock.
func (c *codexRemote) refreshQueueLocked(t remoteThread) {
	if !c.ready || c.wire == nil || t.id == "" || t.archived || t.queueClosed {
		return
	}
	c.queues.RefreshRevision(t.publicID, c, func(cur *codexRemote, _ string) ([]string, []string, string, error) {
		return codexqueue.NewThread(cur.wire.Call, t.id).Snapshot(cur.ctx)
	}, func(cur *codexRemote, ids []string, ok bool) { cur.queueChanged(t, ids, ok) })
}

func (c *codexRemote) queueChanged(t remoteThread, ids []string, ok bool) {
	if ok {
		c.n.observeCodexQueueSnapshot(t.publicID, c.spec.Home, t.id, ids, codexqueue.SourceWire, true)
	}
	c.n.notifySessionsSoon()
}

func (c *codexRemote) projectQueue(s *proto.Session, source remoteThread) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.threads[source.id]
	if !ok || t.queueEpoch != source.queueEpoch || s.Capabilities == nil || !c.ready || c.wire == nil || t.archived || t.queueClosed || t.publicID != s.SessionID {
		return
	}
	// Discovery alone does not make an idle history row an active owner.
	// A live or resumed top-level thread can inherit a quiet queue.
	if t.parent == "" && t.created.IsZero() && len(s.Queued) == 0 &&
		(t.joined || t.interrupted || t.turn != "" || t.status == proto.StatusWorking || t.status == proto.StatusBlocked) {
		c.queues.BeginThread(t.publicID, true)
	}
	// A native row without Send now needs no wire lookup to be displayed.
	// A clickable row needs a persistent revision before it can be acted on.
	sendNow := s.Capabilities.QueueSendNow
	verify := len(s.Queued) > 0 && sendNow != nil && *sendNow
	texts, revision, unknown := c.queues.Project(t.publicID, codexQueueCacheTTL, verify, func() ([]string, []string, string, error) {
		return codexqueue.NewThread(c.wire.Call, t.id).Snapshot(c.ctx)
	}, func(ids []string, ok bool) { c.queueChanged(t, ids, ok) })
	if texts != nil || unknown {
		s.Queued = texts
		caps := *s.Capabilities
		caps.QueueRevision, caps.QueueUnverified = revision, unknown
		s.Capabilities = &caps
	}
}

// sendNowTurn is the turn of t a queued message can join now, "" when none runs; interrupted is then whether the thread's
// queue waits because its last turn was stopped.
func (c *codexRemote) sendNowTurn(ctx context.Context, t remoteThread) (turn string, interrupted bool) {
	c.mu.Lock()
	if live, ok := c.threads[t.id]; ok {
		t = live
	}
	c.mu.Unlock()
	if t.turn != "" && t.turn != t.ended && (t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.status == "") {
		return t.turn, false
	}
	id, paused, ok := c.turnState(ctx, t.id)
	switch {
	case !ok:
		return "", t.interrupted
	case id != "" && id != t.ended:
		return id, false
	}
	return "", paused
}

// sendCodexQueuedNow delivers the first queued follow-up now. While a turn runs it joins that turn (#21867). After an
// interrupted turn, which stops Codex from draining its queue, it starts the next one (#34268). After a turn that ended
// by itself it is refused: Codex is about to run it.
func (n *Node) sendCodexQueuedNow(ctx context.Context, id string) error {
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	c, t, err := n.codexOwnerCtx(ctx, id)
	if rpcCode(err) == codeRouteUnavailable {
		return err
	}
	if err != nil || c.wire == nil || t.id == "" {
		return refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	want := displayedRevision(ctx)
	queue := codexqueue.NewThread(c.wire.Call, t.id)
	consumed := func(clientID string) { n.markCodexQueuedConsumed(id, clientID) }
	var left []codexqueue.Entry
	switch turn, interrupted := c.sendNowTurn(ctx, t); {
	case turn != "":
		left, err = queue.Steer(ctx, want, turn, consumed)
	case interrupted:
		left, err = queue.Start(ctx, want, func(clientID, turn string) {
			consumed(clientID)
			c.queueStarted(t, turn)
		})
	default:
		err = refusal("send_now_unsupported", "The Codex turn just ended, so Send now cannot steer into it without starting a new turn.", nil)
	}
	if err != nil {
		if rpcCode(err) == "send_now_unrecognized" || rpcCode(err) == "nothing_queued" {
			c.updateQueue(t, nil, true)
		}
		return err
	}
	c.updateQueue(t, left, false)
	n.notifyCodex()
	n.notifySessionsSoon()
	return nil
}

// queueStarted notes the turn a queued message started, before Codex reports it.
func (c *codexRemote) queueStarted(owner remoteThread, turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.threads[owner.id]
	if !ok || t.queueEpoch != owner.queueEpoch || t.queueClosed || t.archived {
		return
	}
	t.interrupted, t.externalTurn, t.status = false, false, proto.StatusWorking
	if turn != "" {
		t.turn, t.personaTurn = turn, turn
	}
	t.revision++
	c.threads[t.id] = t
}

// editCodexQueue takes one entry off the queue: a deletion, or the start of an edit, which puts the entry back in the
// composer at its place in the queue this answers with.
func (n *Node) editCodexQueue(ctx context.Context, id string, keep []int, shown []string) ([]string, error) {
	edit, err := codexqueue.PlanEdit(keep, shown)
	if err != nil {
		return nil, err
	}
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, t, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.wire == nil || t.id == "" || t.parent != "" {
		return nil, refusal("queue_edit_unsupported", "This Codex conversation has no writable app-server queue.", nil)
	}
	queue := codexqueue.NewThread(c.wire.Call, t.id)
	entry, err := edit.Find(ctx, queue)
	if err != nil {
		return nil, err
	}
	if err = queue.Delete(ctx, entry); err == nil {
		c.mu.Lock()
		if cur, ok := c.threads[t.id]; ok && cur.queueEpoch == t.queueEpoch && !cur.queueClosed && !cur.archived {
			c.queues.Remember(id, edit.Left(), time.Now())
		}
		c.mu.Unlock()
		n.markCodexQueuedWithdrawn(id, entry.ClientMsgID(), nil)
	}
	c.updateQueue(t, nil, true)
	if err != nil {
		return nil, err
	}
	n.notifyCodex()
	n.notifySessionsSoon()
	return shown, nil
}

func (c *codexRemote) updateQueue(t remoteThread, left []codexqueue.Entry, refresh bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.threads[t.id]
	if !ok || cur.queueEpoch != t.queueEpoch || cur.queueClosed || cur.archived {
		return
	}
	if refresh {
		c.refreshQueueLocked(cur)
		return
	}
	texts, _ := codexqueue.ExtractSnapshot(left)
	c.queues.RememberRevision(t.publicID, texts, codexqueue.Revision(t.id, left), time.Now())
}
