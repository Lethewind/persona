package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tui"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() { nodeRPC("assistant.cancel_supervision", (*Node).assistantCancelSupervisionRPC) }

// A headless Claude conversation (#4342) follows command_lifecycle: the transcript enqueue has no text.
// Over stream-json (Claude Code 2.1.322), cancel_async_message takes back a waiting command by id.
// A move writes fresh command ids but keeps the delivery ids. Send now interrupts the current action
// with send_now, stopping it or moving it to the background so the queued inputs can start.

// queueNews is what the node does as a queue changes: it lists the sessions, and reads an unsure outcome again.
type queueNews struct{ n *Node }

func (q queueNews) QueueChangesSoon()        { q.n.notifySessionsSoon() }
func (q queueNews) QueueUncertain(id string) { tui.ScheduleReports(q.n.serveCtx, id) }
func (q queueNews) QueueJournal(id string) string {
	return tuisubmit.QueuePath(tui.InputPath(q.n.dir, id))
}

func (q queueNews) QueueChanged(id string, withdrawn []wireids.ClientMsgID) {
	for _, clientID := range withdrawn {
		q.n.echoes.MarkQueuedStatus(id, string(clientID), false, time.Now())
	}
	q.n.notifySessions()
}

func (n *Node) assistantEditQueue(ctx context.Context, id string, keep []int, expected []string) (proto.QueueEdit, error) {
	return n.assistantEditQueueRevision(ctx, id, keep, expected, "")
}

func (n *Node) assistantEditQueueRevision(ctx context.Context, id string, keep []int, expected []string, revision string) (proto.QueueEdit, error) {
	defer n.execution().Writes().Take(id)() // not while a message is on its way in
	// Nor while the process is taken or let go (assistantLife: a round's process retiring, assistant_round.go
	// roundSettled): the messages cancelled would be written into a process let go (Process.EditQueue).
	defer n.assistantExec().Life().Take(id)()
	return n.processes.EditQueue(ctx, id, keep, expected, revision, queueNews{n})
}

// inputWaiting applies the bridge's word on what waits for its typing, and on the message it took back.
func (n *Node) inputWaiting(p *nodeassistant.Process, waiting []string, withdrawn string) {
	n.echoes.MarkQueuedStatus(p.ID(), p.BridgeWaits(waiting, withdrawn), false, time.Now()) // other clients drop their copy of it
	n.notifySessionsSoon()
}

type cancelSupervisionParams struct {
	SessionID string `json:"session_id"`
}

func (n *Node) assistantCancelSupervisionRPC(ctx context.Context, p cancelSupervisionParams) (map[string]any, error) {
	cancelled, err := n.assistantCancelSupervision(ctx, p.SessionID)
	return map[string]any{"cancelled": cancelled}, err
}

// assistantCancelSupervision takes back the supervision messages written to conversation id that have not started
// yet (the manager's switch for automatic supervision messages, assistant.cancel_supervision): the ones Claude Code
// queued and the ones it has not acknowledged yet. cancel_async_message answers whether each was still waiting, so a
// message that started meanwhile stays where it went, and a turn that has started or what a transcript already shows
// is never taken back. It answers how many were cancelled; a conversation with nothing written, no live process or not
// on claude has none.
func (n *Node) assistantCancelSupervision(ctx context.Context, id string) (int, error) {
	defer n.execution().Writes().Take(id)() // not while a message is on its way in
	defer n.assistantExec().Life().Take(id)()
	cancelled, err := n.processes.Session(id).CancelSupervision(ctx)
	if cancelled > 0 {
		n.notifySessions()
	}
	return cancelled, err
}

// assistantSendNow gives claude what waits in its queue now (#4342), with Claude Code's own send-now: an interrupt with
// send_now, which ends nothing outside the turn and cancels nothing queued.
func (n *Node) assistantSendNow(ctx context.Context, id string) error {
	_, err := n.assistantSendNowResult(ctx, id)
	return err
}

func (n *Node) assistantSendNowRPC(ctx context.Context, id string) error {
	sent, err := n.assistantSendNowResult(ctx, id)
	if err == nil && !sent {
		return refusal("queue_reconciled", "Only the previous delivery was checked. No new message was sent.", nil)
	}
	return err
}

func (n *Node) assistantSendNowResult(ctx context.Context, id string) (bool, error) {
	defer n.execution().Writes().Take(id)()
	return n.processes.SendWaitingNow(ctx, id, displayedRevision(ctx), queueNews{n})
}
