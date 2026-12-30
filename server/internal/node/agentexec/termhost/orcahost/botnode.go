package orcahost

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// NodeBots answers a node's agentbot calls and remembers between them what BotRoster and BotChats do, over whichever
// bridge runs: a start asked for again after the bridge ended and another began is still found. The zero value is ready.
type NodeBots struct {
	roster BotRoster
	chats  BotChats
	binds  managerBinds
	bridge atomic.Pointer[Bridge]
}

// Runs notes that b runs; the function answered ends that, unless another runs by then.
func (n *NodeBots) Runs(b *Bridge) (ended func()) {
	n.bridge.Store(b)
	return func() { n.bridge.CompareAndSwap(b, nil) }
}

// Handle answers a call. chats are the Orca chats the node lists (Orca session → Persona session) and kept what is kept of
// the bots' questions, for the roster. published are the sessions the hub last got from the node, and push has it sent
// them anew and is done when they were. blocked is asked once the answer is there, of what a list would say.
func (n *NodeBots) Handle(ctx context.Context, method string, raw json.RawMessage, client func() *Runtime, chats map[string]string,
	kept []orcawire.BotQuestion, published func() ([]proto.Session, time.Time), push func() <-chan struct{}, blocked BlocksChat) (any, error) {
	bound := n.binds.asked(ctx, rpc.CallerEpoch(ctx), method, raw, time.Now())
	answer, err := n.answer(ctx, method, raw, client, chats, kept, published, push)
	if err != nil {
		return nil, err
	}
	return n.withoutBlocked(method, raw, answer, chats, blocked, bound), nil
}

func (n *NodeBots) answer(ctx context.Context, method string, raw json.RawMessage, client func() *Runtime, chats map[string]string,
	kept []orcawire.BotQuestion, published func() ([]proto.Session, time.Time), push func() <-chan struct{}) (any, error) {
	now := n.bridge.Load()
	switch method {
	case "agentbot.roster":
		roster, err := n.roster.Read(ctx, client(), chats, kept)
		if err != nil {
			return nil, err
		}
		roster.Chats = roster.Running && now != nil
		now.handedBack(roster)
		return roster, nil
	case "agentbot.chats", "agentbot.chat.open", "agentbot.chat.start":
		rows, _ := published()
		got, err := n.chats.Handle(ctx, method, raw, client(), now, slices.Values(rows))
		if err != nil {
			return nil, err
		}
		if opened, ok := got.(*proto.OrcaBotChatOpened); ok {
			awaitOwnRow(ctx, opened.SessionID.String(), published, push)
		}
		return got, nil
	}
	return HandleAgentBot(ctx, method, raw, client)
}

const (
	botRowShown = 3 * time.Second // how long awaitOwnRow waits
	botRowPause = 50 * time.Millisecond
)

// awaitOwnRow waits until the hub got a list with session as a row of its own. The answer goes out after that, so an app
// that opens the session finds it, neither unknown nor folded under the bot's Home Chat as a run.
func awaitOwnRow(ctx context.Context, session string, published func() ([]proto.Session, time.Time), push func() <-chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, botRowShown)
	defer cancel()
	for {
		select {
		case <-push():
		case <-ctx.Done():
			return
		}
		rows, _ := published()
		if slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SessionID == session && s.ParentAgentID() == "" }) {
			return
		}
		select {
		case <-time.After(botRowPause):
		case <-ctx.Done():
			return
		}
	}
}
