package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// QueuedTurnStarted: Codex took p's queued input up in a turn of its own.
func (p *Process) QueuedTurnStarted() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.busy, p.turnInterrupted, p.lastActive = true, false, time.Now()
}

// Turns is the thread, the turn that runs and the last one that ended.
func (c *CodexConn) Turns() (thread, turn, ended string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadID, c.turnID, c.endedTurnID
}

// SentNow: the app-server runs turn for a message sent now, whatever it said ended before.
func (c *CodexConn) SentNow(turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turnID, c.endedTurnID = turn, ""
}

// BeginQueue initializes the public session before its thread becomes visible.
func (c *CodexConn) BeginQueue(session string, resumed bool) {
	c.queueCache.BeginThread(session, resumed)
}

// AppendQueuedText projects a locally acknowledged add until the next list.
func (c *CodexConn) AppendQueuedText(text string, ttl time.Duration) {
	c.queueCache.Append(string(c.p.Identity().ID), text, time.Now(), ttl)
}

// RememberQueueSnapshot publishes only to this process's conversation.
func (c *CodexConn) RememberQueueSnapshot(texts []string, revision string, at time.Time) {
	c.queueCache.RememberRevision(string(c.p.Identity().ID), texts, revision, at)
}

// QueueRefreshDone signals completion of the current list and any coalesced read.
func (c *CodexConn) QueueRefreshDone() <-chan struct{} {
	return c.queueCache.ActiveRefreshDone(string(c.p.Identity().ID))
}

// DoubtedSend is the submission of thread a Send now steered whose removal from the queue is not confirmed.
// steerUnknown: whether the steer itself arrived is not known either.
func (c *CodexConn) DoubtedSend(thread string) (submissionID, clientMsgID string, steerUnknown bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if doubt := c.sendNowDoubt; doubt != nil && c.threadID == thread {
		return doubt.submissionID, doubt.clientMsgID, doubt.steerUnknown
	}
	return "", "", false
}

// DoubtSend notes that submission, and "" that none is in doubt any more.
func (c *CodexConn) DoubtSend(thread, submissionID, clientMsgID string, steerUnknown bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.threadID != thread {
		return
	}
	c.sendNowDoubt = nil
	if submissionID != "" {
		c.sendNowDoubt = &codexSendNowDoubt{steerUnknown: steerUnknown, submissionID: submissionID, clientMsgID: clientMsgID}
	}
}

// QueueInput is the assistant's own Codex process's; a connection to an app-server sends through its turns.
func (c *CodexConn) QueueInput(ctx context.Context, thread, clientID string, input []map[string]any) error {
	if clientID == "" {
		clientID = agentutil.NewUUID()
	}
	params := map[string]any{"threadId": thread, "input": input, "clientUserMessageId": clientID}
	var ack struct {
		QueuedSubmission struct {
			ID string `json:"id"`
		} `json:"queuedSubmission"`
	}
	err := c.Call(ctx, "thread/queue/add", params, &ack)
	var rejected *nodekit.CodexError
	if errors.As(err, &rejected) {
		return rejected
	}
	if err != nil {
		return sessionexec.Uncertain(err)
	}
	if ack.QueuedSubmission.ID == "" {
		return sessionexec.Uncertain(errors.New("Codex returned no queued message receipt"))
	}
	sessionexec.MarkQueued(ctx, false)
	return nil
}

// A queue action carries the displayed revision separately from the
// connection's current projection. Both edit and send serialize with repair.
type queueAction struct {
	*CodexConn
	revision string
	notify   func()
	schedule func()
}

func (c *CodexConn) SendQueuedNow(ctx context.Context, revision string) (bool, error) {
	defer c.queueRecovery.Begin()()
	thread, _, _ := c.Turns()
	pending, _, _ := c.DoubtedSend(thread)
	d := queueAction{CodexConn: c, revision: revision}
	err := CodexSendNow(ctx, QueueCall(c.Call), d)
	return err == nil && pending == "", err
}

func (c *CodexConn) EditQueued(ctx context.Context, keep []int, expected []string, revision string, notify, schedule func()) (proto.QueueEdit, error) {
	defer c.queueRecovery.Begin()()
	thread, _, _ := c.Turns()
	if thread == "" {
		return proto.QueueEdit{}, queueRefusal("nothing_queued", "No Codex thread.", nil)
	}
	d := queueAction{CodexConn: c, notify: notify, schedule: schedule}
	return CodexEditQueue(ctx, QueueCall(c.Call), d, thread, keep, expected, revision)
}

func (d queueAction) ThreadSnapshot() (thread, turnID, endedTurn string) {
	return d.Turns()
}

func (d queueAction) TurnStarted(id string) {
	d.SentNow(id)
	d.p.QueuedTurnStarted()
}

func (d queueAction) DisplayedQueue() (string, *QueueRecovery) {
	return d.revision, &d.queueRecovery
}

func (d queueAction) RememberTexts(_ string, texts []string, revision string) {
	d.RememberQueueSnapshot(texts, revision, time.Now())
}

func (d queueAction) EditState(thread string) (string, *QueueRecovery) {
	pending, _, _ := d.SendNowDoubt(thread)
	return pending, &d.queueRecovery
}

func (d queueAction) FinishEdit(ctx context.Context, thread string, failed bool, move *QueueMove) {
	if failed {
		d.queueRecovery.Track(move)
		d.RefreshQueue(thread, d.schedule)
		return
	}
	d.RememberQueue(ctx, thread)
	d.notify()
}

func (d queueAction) SendNowDoubt(thread string) (submissionID, clientMsgID string, steerUnknown bool) {
	return d.DoubtedSend(thread)
}

func (d queueAction) SetSendNowDoubt(thread, submissionID, clientMsgID string, steerUnknown bool) {
	d.DoubtSend(thread, submissionID, clientMsgID, steerUnknown)
}
