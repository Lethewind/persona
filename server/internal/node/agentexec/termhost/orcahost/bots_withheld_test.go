package orcahost_test

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// blockingNode is a node around the bridge whose folder rules can block what works in a folder.
type blockingNode struct {
	*nodeOfBridge
	blocked string          // the folder that is; "": none
	kept    map[string]bool // the sessions that never are
}

func (n *blockingNode) ask(method string, req, out any) error {
	n.t.Helper()
	return n.askIn(n.t.Context(), method, req, out)
}

func (n *blockingNode) askIn(ctx context.Context, method string, req, out any) error {
	n.t.Helper()
	raw, _ := json.Marshal(req)
	rows, _ := n.list()
	sessions := map[string]string{orcaisotest.BotHome: orcaisotest.BotHomeUUID, orcaisotest.BotRun: orcaisotest.BotRunUUID}
	pushed := func() <-chan struct{} { done := make(chan struct{}); close(done); return done }
	blocks := orcahost.BlocksChats(
		func(session, folder string) bool {
			return n.blocked != "" && strings.HasPrefix(folder, n.blocked) && !n.kept[session]
		},
		func(session string) string {
			for _, row := range rows {
				if row.SessionID == session {
					return row.Cwd
				}
			}
			return ""
		}, func() bool { return n.blocked != "" })
	got, err := n.bots.Handle(ctx, method, raw, func() *orcahost.Runtime { return &orcart.Client{MetaPath: n.o.Fake.MetaPath} }, sessions, nil, n.list, pushed, blocks)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(got)
	return json.Unmarshal(b, out)
}

func startBlockingNode(t *testing.T) (n *blockingNode, folder string) {
	t.Helper()
	h, o := startBotsBridge(t, nil)
	n = &blockingNode{nodeOfBridge: &nodeOfBridge{t: t, h: h, o: o, bots: new(orcahost.NodeBots)}, kept: map[string]bool{}}
	t.Cleanup(n.bots.Runs(h.bridge))
	waitUntil(t, "the bot's run told as its own", func() bool {
		rows, _ := n.list()
		return slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SessionID == orcaisotest.BotRunUUID && s.ParentAgentID() != "" })
	})
	row, _ := h.row(orcaisotest.BotHomeUUID)
	return n, row.Cwd
}

func (n *blockingNode) helper() proto.OrcaBot {
	n.t.Helper()
	bot, ok := n.told(proto.OrcaBotRosterRequest{Bound: []proto.OrcaRef{}})
	if !ok {
		n.t.Fatal("the bot is not told of")
	}
	return bot
}

// told is the bot as the roster has it that req asks for.
func (n *blockingNode) told(req any) (bot proto.OrcaBot, ok bool) {
	n.t.Helper()
	var roster proto.OrcaBotRoster
	if err := n.ask("agentbot.roster", req, &roster); err != nil || !roster.Chats {
		n.t.Fatalf("roster %+v %v", roster, err)
	}
	if _, current := req.(proto.OrcaBotRosterRequest); roster.Bound != current {
		n.t.Errorf("asked with %+v the node says it went by it: %t", req, roster.Bound)
	}
	i := slices.IndexFunc(roster.Bots, func(b proto.OrcaBot) bool { return b.BotID == orcaisotest.BotID })
	if i < 0 {
		return proto.OrcaBot{}, false
	}
	return roster.Bots[i], true
}

// The roster of a computer that blocks a bot's folder has the bot, how much waits and what it is doing, and nothing its chats
// say or which they are. A rule on another folder changes nothing, and lifting the rule brings it all back.
func TestNodeTellsNothingOfABlockedBotsChats(t *testing.T) {
	n, folder := startBlockingNode(t)
	before := n.helper()
	if before.LastSaid == "" || before.Ask == "" || before.SessionID != orcaisotest.BotHomeUUID || len(before.Waiting) == 0 || before.Folder != folder {
		t.Fatalf("the fake bot has nothing to keep out: %+v", before)
	}
	same := func(what string) {
		t.Helper()
		if got := n.helper(); got.LastSaid != before.LastSaid || got.Ask != before.Ask || got.SessionID != before.SessionID || !slices.Equal(got.Waiting, before.Waiting) {
			t.Errorf("%s: %+v, want %+v", what, got, before)
		}
	}
	n.blocked = "/somewhere/else"
	same("a rule on another folder")
	n.blocked = folder
	got := n.helper()
	raw, _ := json.Marshal(got)
	for _, secret := range []string{before.LastSaid, before.Ask, string(before.HomeSessionID), before.SessionID.String()} {
		if quoted, _ := json.Marshal(secret); strings.Contains(string(raw), strings.Trim(string(quoted), `"`)) {
			t.Errorf("%q is still told: %s", secret, raw)
		}
	}
	if got.HomeSessionID != proto.OrcaHomeWithheld || got.Name != before.Name || got.NeedsYou != before.NeedsYou || got.Open != before.Open || got.State != before.State ||
		got.LastActiveMs != before.LastActiveMs || got.Folder != folder || len(got.Waiting) != len(before.Waiting) || !got.Waiting[0].OnlyInOrca {
		t.Errorf("the bot itself is not told as before:\n%+v\nwant\n%+v", got, before)
	}
	n.kept[orcaisotest.BotHomeUUID] = true
	same("its Home Chat is never kept out")
	n.kept, n.blocked = map[string]bool{}, ""
	same("lifted")
}

// Which Home Chat a blocked bot has is told to the manager that names it, and to no other; what its chats say to none. An older
// manager names a chat when it reads it by its id. Until it has, or had the time to, it hears nothing of the bot, and that goes
// for each start of a manager anew.
func TestNodeNamesABlockedHomeChatToWhoBindsIt(t *testing.T) {
	n, folder := startBlockingNode(t)
	before := n.helper()
	n.blocked = folder
	for _, tc := range []struct {
		bound []proto.OrcaRef
		want  proto.OrcaRef
	}{{[]proto.OrcaRef{}, proto.OrcaHomeWithheld}, {[]proto.OrcaRef{"another", orcaisotest.BotRun}, proto.OrcaHomeWithheld}, {[]proto.OrcaRef{"another", orcaisotest.BotHome}, orcaisotest.BotHome}} {
		got, ok := n.told(proto.OrcaBotRosterRequest{Bound: tc.bound})
		if !ok || got.HomeSessionID != tc.want || got.LastSaid != "" || got.Ask != "" || got.HomeTitle != "" || got.SessionID != "" || got.NeedsYou != before.NeedsYou {
			t.Errorf("bound %v: told %t %+v, want its Home Chat as %q", tc.bound, ok, got, tc.want)
		}
	}
	older := func(what string, want bool) {
		t.Helper()
		if got, ok := n.told(struct{}{}); ok != want || ok && (got.HomeSessionID != orcaisotest.BotHome || got.LastSaid != "" || got.SessionID != "") {
			t.Errorf("an older manager, %s: told %t %+v", what, ok, got)
		}
	}
	older("just started", false)
	var page agents.BotPage
	if err := n.ask("agentbot.describe", agents.BotHistoryRequest{BotID: orcaisotest.BotID, Limit: 1}, &page); err != nil || page.SessionID != orcaisotest.BotHome {
		t.Fatalf("the bot described %+v %v", page, err)
	}
	if err := n.ask("agentbot.send", agents.BotSendRequest{BotID: orcaisotest.BotID, SessionID: page.SessionID, OperationID: "op-1"}, &page); err == nil {
		t.Fatal("a send without a text")
	}
	older("which had the id from this node", false)
	if err := n.ask("agentbot.describe", agents.BotHistoryRequest{SessionID: orcaisotest.BotHome, Limit: 1}, &page); err != nil {
		t.Fatal(err)
	}
	older("which has read the chat", true)
	n.blocked = ""
	if got, ok := n.told(struct{}{}); !ok || got.LastSaid != before.LastSaid || got.HomeSessionID != before.HomeSessionID {
		t.Errorf("lifted: %+v", got)
	}
	n.blocked = folder

	if n.lists(n.connect(t.Context(), 7, n.answers), struct{}{}) { // the next manager to start says an epoch with its calls
		t.Error("the next manager to start is told what the last one named")
	}
}

func (n *blockingNode) answers(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var out json.RawMessage
	err := n.askIn(ctx, method, raw, &out)
	return out, err
}

// connect is a manager's connection to the node, which answers with answers and ends it with ctx. epoch is what the manager says
// with its calls, 0 for none.
func (n *blockingNode) connect(ctx context.Context, epoch int64, answers func(context.Context, string, json.RawMessage) (any, error)) *rpc.Peer {
	near, far := net.Pipe()
	manager, node := rpc.New("m", near), rpc.New("n", far)
	manager.CallEpoch, node.AcceptEpoch, node.OnRequest = func() int64 { return epoch }, true, answers
	go func() { _ = manager.Serve(ctx, near) }()
	go func() { _ = node.Serve(ctx, far) }()
	n.t.Cleanup(func() { _ = near.Close() })
	return manager
}

// lists: the roster that manager asks for with params has the bot.
func (n *blockingNode) lists(manager *rpc.Peer, params any) bool {
	n.t.Helper()
	var roster proto.OrcaBotRoster
	if err := manager.Call(n.t.Context(), "agentbot.roster", params, &roster); err != nil || !roster.Running {
		n.t.Fatalf("roster %+v %v", roster, err)
	}
	return slices.ContainsFunc(roster.Bots, func(b proto.OrcaBot) bool { return b.BotID == orcaisotest.BotID })
}

// A call can still be on its way in the node when the next manager asks, as when a version is taken back. The node has let go of its
// connection by then: what it names or binds does not go to the next manager, and what that one has named stays.
func TestALateCallOfTheLastManagerChangesNothing(t *testing.T) {
	read := agents.BotHistoryRequest{SessionID: orcaisotest.BotHome, Limit: 1}
	n, folder := startBlockingNode(t)
	n.blocked = folder
	for _, tc := range []struct {
		name  string
		late  any
		epoch int64 // the next manager's, the last one's being 7: none, or the same with the database put back
		reads bool  // the next manager has read the chat itself by then
	}{
		{"a read of the chat", read, 0, false}, {"a read of the chat, the same epoch", read, 7, false},
		{"a roster", proto.OrcaBotRosterRequest{Bound: []proto.OrcaRef{}}, 0, true}, {"a roster, the same epoch", proto.OrcaBotRosterRequest{Bound: []proto.OrcaRef{}}, 7, true},
		{"a roster of one that does not say", struct{}{}, 0, true},
	} {
		connection, end := context.WithCancel(t.Context())
		defer end()
		var hold atomic.Bool
		came, let, handled := make(chan struct{}), make(chan struct{}), make(chan struct{})
		last := n.connect(connection, 7, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if hold.Load() {
				defer close(handled)
				close(came)
				<-let
			}
			return n.answers(ctx, method, raw)
		})
		if !n.lists(last, proto.OrcaBotRosterRequest{Bound: []proto.OrcaRef{orcaisotest.BotHome}}) {
			t.Fatalf("%s: the last manager is not told of the bot that it binds", tc.name)
		}
		hold.Store(true)
		method := "agentbot.roster"
		if tc.late == any(read) {
			method = "agentbot.describe"
		}
		go func() { _ = last.Call(connection, method, tc.late, nil) }()
		<-came
		end()
		next := n.connect(t.Context(), tc.epoch, n.answers)
		if n.lists(next, struct{}{}) {
			t.Errorf("%s: the next manager starts with what the last one bound", tc.name)
		}
		if tc.reads {
			if err := next.Call(t.Context(), "agentbot.describe", read, nil); err != nil {
				t.Fatal(err)
			}
		}
		close(let)
		<-handled
		if got := n.lists(next, struct{}{}); got != tc.reads {
			t.Errorf("%s: then the next manager is told of the bot: %t, want %t", tc.name, got, tc.reads)
		}
	}
}

// A list of a blocked bot's chats is empty, and still says that one can be started. What is read for a start names the chats
// there are, and says no more of them; opening and starting go on as they do.
func TestNodeListsNoBlockedChats(t *testing.T) {
	n, folder := startBlockingNode(t)
	list := func(req proto.OrcaBotChatRequest) proto.OrcaBotChats {
		t.Helper()
		var chats proto.OrcaBotChats
		if err := n.ask("agentbot.chats", req, &chats); err != nil {
			t.Fatal(err)
		}
		return chats
	}
	req := proto.OrcaBotChatRequest{BotID: orcaisotest.BotID}
	before := list(req)
	if len(before.Chats) < 2 || !before.CanCreate {
		t.Fatalf("the fake bot has too few chats: %+v", before)
	}
	n.blocked = folder
	if got := list(req); got.Chats == nil || len(got.Chats) != 0 || !got.CanCreate {
		t.Errorf("a blocked bot's chats: %+v", got)
	}
	req.OperationID = "op-1"
	var want []proto.OrcaBotChat
	for _, c := range before.Chats {
		if !c.Automatic {
			want = append(want, proto.OrcaBotChat{ChatID: c.ChatID})
		}
	}
	if got := list(req); !slices.Equal(got.Chats, want) {
		t.Errorf("for a start: %+v, want %+v", got.Chats, want)
	}
	var opened proto.OrcaBotChatOpened
	if err := n.ask("agentbot.chat.start", req, &opened); err != nil || opened.SessionID == "" {
		t.Errorf("a start somebody asks for: %+v %v", opened, err)
	}
}

// What is read of a blocked chat for a row has no words and no session, for a send its session alone. Its history, which
// somebody opens, is as before.
func TestNodeDescribesABlockedChatWithoutItsWords(t *testing.T) {
	n, folder := startBlockingNode(t)
	page := func(method string, row bool) agents.BotPage {
		t.Helper()
		var page agents.BotPage
		if err := n.ask(method, agents.BotHistoryRequest{BotID: orcaisotest.BotID, Limit: 5, Row: row}, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	before := page("agentbot.describe", true)
	if len(before.Messages) == 0 || before.SessionID == "" {
		t.Fatalf("the fake chat has no words: %+v", before)
	}
	n.blocked = folder
	if got := page("agentbot.describe", true); len(got.Messages) != 0 || got.SessionID != "" || got.CanSend != before.CanSend || got.RankTimeMs != before.RankTimeMs {
		t.Errorf("for a row: %+v", got)
	}
	if got := page("agentbot.describe", false); len(got.Messages) != 0 || got.SessionID != before.SessionID {
		t.Errorf("for a send: %+v", got)
	}
	if got := page("agentbot.history", false); len(got.Messages) == 0 || got.SessionID != before.SessionID {
		t.Errorf("its history: %+v", got)
	}
}

// A chat that runs nobody knows where is kept out while some folder is blocked, and only then; a chat the node blocks for
// another reason always is.
func TestBlocksChats(t *testing.T) {
	some := false
	blocks := orcahost.BlocksChats(func(session, folder string) bool { return session == "never" || folder == "/bots" },
		func(session string) string { return map[string]string{"side": "/bots", "other": "/work"}[session] }, func() bool { return some })
	for _, tc := range []struct {
		session, folder string
		without, with   bool
	}{{"side", "", false, true}, {"side", "/work", false, true}, {"other", "/bots", false, true}, {"other", "", false, false}, {"other", "/work", false, false}, {"gone", "", false, true}, {"", "", false, true}, {"never", "/work", true, true}} {
		if some = false; blocks(tc.session, tc.folder) != tc.without {
			t.Errorf("%q in %q, nothing blocked: want %t", tc.session, tc.folder, tc.without)
		}
		if some = true; blocks(tc.session, tc.folder) != tc.with {
			t.Errorf("%q in %q, some folder blocked: want %t", tc.session, tc.folder, tc.with)
		}
	}
}
