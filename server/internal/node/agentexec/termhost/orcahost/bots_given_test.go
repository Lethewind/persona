package orcahost_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// noRule is a computer on which no folder is blocked.
type noRule struct{}

func (noRule) BlocksAgents() bool           { return false }
func (noRule) AgentPathBlocked(string) bool { return false }

// By a computer's word a chat that Orca has open among the chats of no bot's, in a folder of no bot's, is nobody's. It says so no longer once
// Orca lists it among a bot's, after it was closed too, or once a bot lives in its folder, and has the manager ask again.
func TestAChatThatIsNobodysNoLonger(t *testing.T) {
	const chat, folder = orcaisotest.BotTabHomeUUID, "/work/tree/x"
	tree := func(id, path string, chats ...string) orcarttest.Params {
		agents := []any{}
		for _, chat := range chats {
			agents = append(agents, orcarttest.Params{"paneKey": "structured-agent-session-" + chat + ":dd", "agentType": "claude", "state": "done", "conversationName": "Plain", "updatedAt": 1795751550000})
		}
		return orcarttest.Params{"worktreeId": id, "path": path, "branch": "", "hostId": "local", "agents": agents}
	}
	helper := tree(orcaisotest.BotWorktree, orcaisotest.BotFolder, orcaisotest.BotHome)
	for _, tc := range []struct {
		what        string
		closedFirst bool
		lives       bool                // a bot's Home Chat opens in the folder above, or else the chat is among that bot's
		trees       []orcarttest.Params // Orca's workspaces then
		want        string
	}{
		{"given to a bot", false, false, []orcarttest.Params{helper, tree("w2", folder, orcaisotest.BotTabHome)}, "[b2] [] []"},
		{"given to a bot after it was closed", true, false, []orcarttest.Params{helper}, "[b2] [] []"},
		{"a bot lives in its folder", true, true, []orcarttest.Params{helper, tree("w3", "/work/tree", orcaisotest.BotRun)}, "[] [] [" + chat + "]"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			o := orcaisotest.NewBots(t)
			var then atomic.Bool
			o.Fake.Handle("bots.roster", func(orcarttest.Params) any {
				return map[string]any{"bots": []any{map[string]any{"id": orcaisotest.BotID, "name": "Helper", "agent": "claude"}, map[string]any{"id": "b2", "name": "Second", "agent": "claude"}}}
			})
			o.Fake.Handle("bots.chats", func(p orcarttest.Params) any {
				chats := []any{}
				switch {
				case p["botId"] == orcaisotest.BotID:
					chats = append(chats, map[string]any{"id": orcaisotest.BotHome, "title": "Home", "home": true})
				case !then.Load():
				case tc.lives:
					chats = append(chats, map[string]any{"id": orcaisotest.BotRun, "title": "Home", "home": true})
				case p["all"] == true || !tc.closedFirst:
					chats = append(chats, map[string]any{"id": orcaisotest.BotTabHome, "closed": tc.closedFirst})
				}
				return map[string]any{"chats": chats}
			})
			o.Fake.SetWorktrees(helper, tree("w2", folder, orcaisotest.BotTabHome))
			path := filepath.Join(t.TempDir(), "chats.json")
			local := &bookBridgeLocal{book: orca.OpenBook(path)}
			bridgeEnd, nodeEnd := net.Pipe()
			ctx, cancel := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			node := rpc.New("n", nodeEnd)
			node.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
			wg.Go(func() { _ = node.Serve(ctx, nodeEnd) })
			wg.Go(func() {
				_ = orcahost.NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, bridgeEnd, local, t.Logf).Run(ctx, "test", "inst", 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
			})
			t.Cleanup(func() { cancel(); _ = bridgeEnd.Close(); _ = nodeEnd.Close(); wg.Wait() })
			raw, _ := json.Marshal(proto.SessionsBotsRequest{Sessions: []wireids.SessionID{chat}})
			says := func(want string) {
				t.Helper()
				waitUntil(t, "the computer to say "+want, func() bool {
					answer, _, _ := orca.AboutChats(ctx, proto.MethodSessionsBots, raw, func() string { return path }, nil, func(string) string { return "" }, noRule{})
					got := answer.(proto.SessionsBots)
					bots := []proto.BotID{}
					for _, c := range got.Chats {
						bots = append(bots, c.Bot.ID)
					}
					return fmt.Sprintf("%v %v %v", bots, got.Nobodys, got.Unknown) == want
				})
			}
			says("[] [" + chat + "] []")
			if tc.closedFirst {
				o.Fake.SetWorktrees(helper)
				trees := o.Fake.Count("worktree.ps")
				waitUntil(t, "Orca to be looked at again", func() bool { return o.Fake.Count("worktree.ps") > trees+2 })
				says("[] [" + chat + "] []")
			}
			before := local.told.Load()
			then.Store(true)
			o.Fake.SetWorktrees(tc.trees...)
			says(tc.want)
			waitUntil(t, "the manager to be told", func() bool { return local.told.Load() > before })
		})
	}
}
