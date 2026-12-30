package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() { nodeRPC("assistant.cancel_supervision", (*Node).assistantCancelSupervisionRPC) }

// A Persona conversation's queue (#4342). A message to a headless claude that is busy waits in Claude Code's own
// queue until its next step takes it in (mid-turn) or its turn ends. Its transcript notes the wait with no words
// (queue-operation enqueue without content, unlike a terminal's), so the node follows its stdout instead: every user
// message goes in with an id of the node's, and Claude Code's command_lifecycle says what became of that id
// (queued, started, cancelled, completed). The ones queued and not started yet are the session's Queued, shown above
// the composer as an Agent's typed-ahead input is (proto.Session.Queued).
//
// The queue strip's actions reach them over stream-json, not keys (an Agent's are keys in its pane, queue.go):
//   - take back, delete, move: cancel_async_message drops a waiting message by its id (cancelled false: it was
//     taken in meanwhile, and stays where it went); moved ones are written again in the new order, with new ids.
//   - send now: an interrupt with send_now, Claude Code's own send-now: the waiting messages reach the model at once,
//     whatever the turn was doing goes to the background or stops ("stopped"), and they start the next request.
//
// Measured on Claude Code 2.1.322. One that sends no command_lifecycle shows no queue, as before; one without these
// control requests answers them with an error, which the strip shows.

// assistantQueueProc is the claude running conversation id, or a refusal saying why its queue can't be changed.
func (n *Node) assistantQueueProc(id string) (*nodeassistant.Process, error) {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || !p.Alive() {
		return nil, refusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	if p.StartedWith().Agent != "claude" && !(p.StartedWith().Agent == "codex" && p.Codex() != nil) {
		return nil, refusal("queue_unsupported", "this conversation's agent takes messages as they come: nothing waits", nil)
	}
	return p, nil
}

// assistantEditQueue leaves the messages listed in keep queued, in that order, and takes the others out (#4342).
// keep indexes the queue as listed (Session.Queued); expected is that list, when the app names it. Only what has to move is touched: when the kept ones stay in
// their order the others are cancelled; otherwise everything from the first moved one on is cancelled and the kept
// ones are written again in the new order. A message taken in meanwhile can't be cancelled: it is not written again,
// and when it was one to take out the answer is a refusal (it went to Persona).
func (n *Node) assistantEditQueue(ctx context.Context, id string, keep []int, expected []string) (proto.QueueEdit, error) {
	return n.assistantEditQueueRevision(ctx, id, keep, expected, "")
}

func (n *Node) assistantEditQueueRevision(ctx context.Context, id string, keep []int, expected []string, revision string) (proto.QueueEdit, error) {
	defer n.execution().Writes().Take(id)() // not while a message is on its way in
	// Nor while the process is taken or let go (assistantLife: a round's process retiring, assistant_round.go
	// roundSettled): the messages cancelled would be written into a process let go (Process.EditQueue).
	defer n.assistantExec().Life().Take(id)()
	p, err := n.assistantQueueProc(id)
	if err != nil {
		return proto.QueueEdit{}, err
	}
	if p.StartedWith().Agent == "codex" {
		return n.assistantCodexEditQueue(ctx, p, keep, expected, revision)
	}
	answer, edited, err := p.EditQueue(ctx, keep, expected, tuisubmit.QueuePath(n.tuiInputPath(id)))
	if err != nil {
		n.scheduleTUIInputReports(id) // Even the first cancellation can leave an uncertain outcome.
	}
	if edited {
		n.notifySessions()
	}
	return answer, err
}

// inputWaiting applies the bridge's word on what waits for its typing, and on the message it took back.
func (n *Node) inputWaiting(p *nodeassistant.Process, waiting []string, withdrawn string) {
	n.echoes.MarkQueuedStatus(p.ID(), p.BridgeWaits(waiting, withdrawn), false, time.Now()) // other clients drop their copy of it
	n.notifySessionsSoon()
}

// assistantWithdraw takes back one message of the owner's by its client_msg_id from an interactive Claude Code.
func (n *Node) assistantWithdraw(ctx context.Context, id, clientMsgID string) (proto.QueueEdit, error) {
	p := n.localSessionProc(id)
	if p == nil {
		p = nodeassistant.NewProcess(agentexec.ProcessStart{}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	}
	written := p.OwnerInputs()
	return tuisubmit.TakeBack(ctx, written, clientMsgID, p.ControlAnswer, func(code, message string) error {
		return refusal(code, message, map[string]any{"reason": code}) // the hub words it by its reason
	})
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
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil {
		return 0, nil
	}
	cancelled, err := p.CancelSupervision(ctx)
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
	p, err := n.assistantQueueProc(id)
	if err != nil {
		return false, err
	}
	if p.StartedWith().Agent == "codex" {
		return n.assistantCodexSendNow(ctx, p)
	}
	return p.SendWaitingNow(ctx)
}
