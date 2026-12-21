//go:build !windows && (!node_shard || node_claude)

package node

import (
	"context"
	"testing"
	"time"
)

func TestSendOutsideSlashCommands(t *testing.T) {
	for _, entrypoint := range []string{"cli", "claude-desktop"} {
		for _, tc := range []struct {
			name, text, mode, status, forced string
			owner, busyInput, ask, accepted  bool
			pluginGets                       int
		}{
			{name: "compact", text: "/compact", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "clear", text: "/clear", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "model arguments", text: "/model sonnet", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "effort arguments", text: "/effort high", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "compact arguments", text: " /compact focus on tests", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "custom skill", text: "/plugin:review tests", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "busy plugin", text: "/compact", mode: "queue", status: "busy", owner: true, busyInput: true, accepted: true, pluginGets: 1},
			{name: "pending question", text: "/compact", mode: "queue", status: "waiting", owner: true, busyInput: true, ask: true, accepted: true, pluginGets: 1},
			{name: "exit", text: "/exit", mode: "submit", owner: true},
			{name: "interactive", text: "/permissions", mode: "submit", owner: true},
			{name: "malformed skill", text: "/skill.name", mode: "submit", owner: true},
			{name: "no plugin", text: "/model sonnet", owner: true},
			{name: "plugin refused", text: "/compact", mode: "refuse", owner: true, pluginGets: 1},
			{name: "outdated busy plugin", text: "/compact", mode: "submit", status: "busy", owner: true},
			{name: "not owner", text: "/compact", mode: "submit"},
			{name: "forced inbox", text: "/compact", mode: "submit", owner: true, forced: peerNow},
		} {
			t.Run(entrypoint+"/"+tc.name, func(t *testing.T) {
				n, f, home := herdrNode(t)
				noPaneEnv(t)
				shortPeerWait(t, time.Second)
				shortPluginWaits(t)
				p := bgTranscript(t, home, home, sidA, "plan")
				inbox := newFakeInbox(t, p)
				if tc.ask {
					appendLines(t, p, askCall(sidA, "toolu_slash", multiAsk))
				}
				status := tc.status
				if status == "" {
					status = "idle"
				}
				writeOutsideClaude(t, home, sidA, entrypoint, status, inbox, nil)
				f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
				var plugin *fakePlugin
				if tc.mode != "" {
					var caps []string
					if tc.busyInput {
						caps = []string{"busy_input"}
					}
					plugin = startFakePluginAs(t, pluginSocket(t, n), sidA, p, tc.mode, "0.2.0", caps)
					waitPolling(t, n, sidA)
				}
				ctx := context.Background()
				var delivery *ownerDelivery
				if tc.owner {
					ctx, delivery = withOwnerDelivery(ctx)
				}
				handled, err := n.sendOutsidePriority(ctx, sidA, tc.text, nil, tc.forced)
				if !handled || (tc.accepted && err != nil) || (!tc.accepted && !isRefusal(err, peerCommand)) {
					t.Fatalf("send: handled=%v, err=%v, accepted=%v", handled, err, tc.accepted)
				}
				if tc.accepted && delivery.as != deliveredUserInput {
					t.Errorf("delivery = %+v", delivery)
				}
				if plugin != nil {
					got := plugin.messages()
					if len(got) != tc.pluginGets || (len(got) > 0 && got[0]["text"] != tc.text) {
						t.Errorf("plugin messages = %v, want %d with original text", got, tc.pluginGets)
					}
				}
				if len(inbox.users()) != 0 {
					t.Errorf("command reached inbox: %v", inbox.users())
				}
			})
		}
	}
}
