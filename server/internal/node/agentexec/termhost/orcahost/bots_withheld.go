package orcahost

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What the bots' calls say of chats that run in a blocked Agent folder (docs/protocol/protocol.md "Agent directory
// visibility"): a call that lists bots or chats says nothing of them (agents.WithoutBlockedChats has what stays of the
// bot). A call somebody makes for one bot is answered as before: its history, its items, a message to it, and opening or
// starting a chat.

// BlocksChat: the Agent folder rules keep out session, a Persona session of a bot's chat, which runs in folder. Either is
// "" while it is not known.
type BlocksChat func(session, folder string) bool

// BlocksChats is that for a node that knows whether a session which works in a folder is blocked, where some sessions work,
// and whether any folder is blocked. While one is, so is a chat that runs nobody knows where.
func BlocksChats(blocked func(session, folder string) bool, worksIn func(session string) string, any func() bool) BlocksChat {
	return func(session, folder string) bool {
		if !any() {
			return blocked(session, "") // a rule on something else than the folder
		}
		own := worksIn(session)
		return blocked(session, folder) || blocked(session, own) || folder == "" && own == ""
	}
}

// boundChats are the Orca sessions that the manager asking binds by hand (manager.json's bots.endpoints), as far as this node
// knows them. said: the manager has just said them all (proto.OrcaBotRosterRequest). late: an older one has had its time to name
// them.
type boundChats struct {
	chats      []proto.OrcaRef
	said, late bool
}

// managerBinds learns which chats an older manager binds, which does not say so: it reads each of them by its id every minute.
// What is learned is of the manager that asks now, and of no other. Its epoch alone does not tell it: a manager before v0.25.0
// says none, and one that goes on with a database put back may say a lower one, or the last one's again.
type managerBinds struct {
	mu    sync.Mutex
	epoch int64           // of the manager that asks; 0: it says none
	says  bool            // it says what it binds with each roster
	since time.Time       // its first call
	named []proto.OrcaRef // the sessions it has asked for by their id
}

// olderManagerNames is how long an older manager gets to name the chats it binds: that minute, and as long again for what it
// reads before them.
const olderManagerNames = 2 * time.Minute

// asked notes a call of the manager's, and answers what it binds. One whose connection is over notes nothing: a node lets go of a
// connection before it serves the next (node.AttachWithTransport), so another manager may be asking by now.
func (m *managerBinds) asked(ctx context.Context, epoch int64, method string, raw json.RawMessage, now time.Time) boundChats {
	var req struct {
		proto.OrcaBotRosterRequest
		SessionID proto.OrcaRef `json:"session_id"`
		BotID     proto.OrcaRef `json:"bot_id"`
	}
	_ = json.Unmarshal(raw, &req) // a call that cannot be read names nothing
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return boundChats{}
	}
	if says := req.Bound != nil; says || epoch != m.epoch || m.says && method == "agentbot.roster" {
		m.epoch, m.says, m.since, m.named = epoch, says, time.Time{}, nil
	}
	if req.Bound != nil {
		return boundChats{chats: req.Bound, said: true}
	}
	if req.SessionID != "" && req.BotID == "" && !slices.Contains(m.named, req.SessionID) { // beside a bot it is one this node named
		m.named = append(m.named, req.SessionID)
	}
	if m.since.IsZero() {
		m.since = now
	}
	return boundChats{chats: slices.Clone(m.named), late: now.Sub(m.since) >= olderManagerNames}
}

// tell is b as the manager is told of it: without is b without what is blocked. A Home Chat that is withheld is named to the
// manager that binds it, which has named it first, so that it knows the bot for the one it lists already. While an older one
// may still do that it is told nothing of the bot (ok false): it would list it once more.
func (c boundChats) tell(b, without proto.OrcaBot) (told proto.OrcaBot, ok bool) {
	switch {
	case without.HomeSessionID == b.HomeSessionID:
		return without, true
	case slices.Contains(c.chats, b.HomeSessionID):
		without.HomeSessionID = b.HomeSessionID
		return without, true
	}
	return without, c.said || c.late
}

// withoutBlocked is answer, what method came to, without what blocked keeps out. sessions are the Orca chats this computer
// lists, Orca session → Persona session, and bound those the manager binds.
func (n *NodeBots) withoutBlocked(method string, raw json.RawMessage, answer any, sessions map[string]string, blocked BlocksChat, bound boundChats) any {
	if blocked == nil {
		return answer
	}
	switch got := answer.(type) {
	case *proto.OrcaBotRoster:
		bots := make([]proto.OrcaBot, 0, len(got.Bots))
		for _, b := range got.Bots {
			without := agents.WithoutBlockedChats(b, n.roster.folder(b.BotID), func(session wireids.SessionID, folder string) bool { return blocked(session.String(), folder) })
			if told, ok := bound.tell(b, without); ok {
				bots = append(bots, told)
			}
		}
		got.Bots, got.Bound = bots, bound.said
	case *proto.OrcaBotChats:
		var req proto.OrcaBotChatRequest
		_ = json.Unmarshal(raw, &req) // it has been answered
		chats := []proto.OrcaBotChat{}
		for _, c := range got.Chats {
			switch {
			case !blocked(c.SessionID.String(), n.roster.folder(got.BotID)):
				chats = append(chats, c)
			case req.OperationID != "" && !c.Automatic: // for a start, which tells the chat it makes from these
				chats = append(chats, proto.OrcaBotChat{ChatID: c.ChatID})
			}
		}
		got.Chats = chats
	case *agentBotPageWithFence:
		if method != "agentbot.describe" || !blocked(sessions[got.SessionID], got.folder) {
			break
		}
		got.Messages = []agents.Message{}
		var req agents.BotHistoryRequest
		if _ = json.Unmarshal(raw, &req); req.Row {
			got.SessionID = "" // else a send goes to it
		}
	}
	return answer
}

// handedBack has each of roster's chats whose request was handed back, or ran out, say that only Orca takes the answer: its
// card is not put up again.
func (b *Bridge) handedBack(roster *proto.OrcaBotRoster) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	up, back := map[string]bool{}, map[string]bool{}
	for _, a := range b.asks {
		if a.back {
			back[a.orca] = true
		} else {
			up[a.orca] = true
		}
	}
	for _, bot := range roster.Bots {
		for i := range bot.Waiting {
			if chat, ok := strings.CutPrefix(string(bot.Waiting[i].ID), proto.OrcaWaitingChat); ok && back[chat] && !up[chat] {
				bot.Waiting[i].OnlyInOrca = true
			}
		}
	}
}

// folder is the home folder of bot as last read, "" while no read had it.
func (r *BotRoster) folder(bot proto.OrcaRef) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.folders[bot]
}

// noteFolder keeps where b's home folder is: where its Home Chat runs, or the workspace Orca names as its home, which it is
// also while no chat is open there.
func (r *BotRoster) noteFolder(b *proto.OrcaBot, home string, trees []Worktree) {
	folder := b.Folder
	for _, w := range trees {
		if folder == "" && home != "" && w.WorktreeID == home {
			folder = w.Path
		}
	}
	if folder == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.folders == nil {
		r.folders = map[proto.OrcaRef]string{}
	}
	r.folders[b.BotID] = folder
}
