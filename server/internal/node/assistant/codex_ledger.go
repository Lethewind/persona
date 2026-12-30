package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// codexLedger keeps what CodexConn.asks does not: the method, parameters and expiry of every request of the
// app-server's own, until an answer to it was written or its turn ended. Its lock is taken last.
type codexLedger struct {
	codexask.Ledger[agentexec.CodexAsk]
	gone atomic.Bool // the process ended or was handed over: a handover has nothing to take from here (any more)
}

func (l *codexLedger) asked(a agentexec.CodexAsk) {
	l.Asked(string(a.ID), json.RawMessage(a.Params), ownAsk(a))
}

// ownAsk is a with bytes of its own.
func ownAsk(a agentexec.CodexAsk) agentexec.CodexAsk {
	a.ID, a.Params = bytes.Clone(a.ID), bytes.Clone(a.Params)
	return a
}

// Unanswered is every request of the app-server's own that still waits for the node's answer, ordered by id.
func (c *CodexConn) Unanswered() []agentexec.CodexAsk {
	if c.ledger.gone.Load() {
		return nil
	}
	out := c.ledger.Pending()
	for i := range out {
		out[i] = ownAsk(out[i])
	}
	return out
}

// HandedOver: the next node process has c's conversation, its unanswered requests included. Nothing of this process
// answers for it any more.
func (c *CodexConn) HandedOver() {
	c.queueCache.Retire()
	c.ledger.gone.Store(true)
}

// AskAgain asks an approval or question the earlier node process had not answered again, as Serve does, but waiting no
// longer than its original expiry: the interaction id is derived from the request, so the hub sees the same card, and
// one that expired during the handover is answered the way an expired wait is. It asks only after replayed returns: the
// output since the saved state can hold the end of the request's turn.
func (c *CodexConn) AskAgain(a agentexec.CodexAsk, replayed func(context.Context), decide CodexDecider) {
	c.ledger.asked(a)
	ctx, cancel := context.WithDeadline(context.Background(), a.ExpiresAt)
	c.Serve(ctx, cancel, agentexec.CodexMessage{ID: a.ID, Method: a.Method, Params: a.Params}, func(ctx context.Context) bool {
		replayed(ctx)
		return c.ledger.Open(string(a.ID))
	}, decide)
}

// noteAsked has a request of the app-server's own in the ledger before it is served, and those of a turn that ended
// out of it before anyone hears of the end.
func (c *CodexConn) noteAsked(m agentexec.CodexMessage) {
	switch {
	case m.Method != "" && len(m.ID) > 0:
		c.ledger.asked(agentexec.CodexAsk{ID: m.ID, Method: m.Method, Params: m.Params, ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC()})
	case m.Method == "turn/completed":
		c.DropAsks(c.ledger.TurnCompleted(json.RawMessage(m.Params)))
	}
}
