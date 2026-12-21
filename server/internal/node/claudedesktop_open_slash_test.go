//go:build !windows && (!node_shard || node_claude)

package node

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

func TestClaudeDesktopOpenSlashCommands(t *testing.T) {
	testkit.Slow(t, "waits out the desktop open and peer confirm waits in nine cases")
	for _, tc := range []struct {
		name, text, mode       string
		owner, inbox, accepted bool
		opens, pluginGets      int
	}{
		{"native plugin without inbox", "/compact focus on tests", "submit", true, false, true, 1, 1},
		{"inbox ready before native plugin", "/model sonnet", "submit", true, true, true, 1, 1},
		{"custom skill", "/review-code tests", "submit", true, false, true, 1, 1},
		{"blocked command", "/exit", "submit", true, true, false, 0, 0},
		{"interactive command", "/mcp", "submit", true, true, false, 0, 0},
		{"not owner", "/clear", "submit", false, true, false, 0, 0},
		{"no plugin with inbox", "/effort high", "", true, true, false, 1, 0},
		{"no plugin or inbox", "/compact", "", true, false, false, 1, 0},
		{"plugin refused", "/compact", "refuse", true, true, false, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			noPaneEnv(t)
			shortPeerWait(t, time.Second)
			shortPluginWaits(t)
			shortDesktopWaits(t, 2*time.Second, 100*time.Millisecond)
			first, _ := useDesktopDirs(t)
			p := bgTranscript(t, home, home, sidA, "plan")
			writeDesktopEntry(t, first, desktopLocal, sidA, false, nil, "")
			inbox := newFakeInbox(t, p)
			var plugin *fakePlugin
			started := make(chan struct{})
			links := recordDesktopLinks(t, nil, func() {
				var peer *fakeInbox
				if tc.inbox {
					peer = inbox
				}
				writeOutsideClaude(t, home, sidA, "claude-desktop", "idle", peer, nil)
				if tc.mode != "" {
					if tc.inbox && tc.accepted {
						time.Sleep(650 * time.Millisecond) // sleep-ok: allow the node to see the inbox on its first poll
					}
					plugin = startFakePlugin(t, pluginSocket(t, n), sidA, p, tc.mode)
					waitPolling(t, n, sidA)
				}
				close(started)
			})
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			f.reset()
			ctx := context.Background()
			var delivery *ownerDelivery
			if tc.owner {
				ctx, delivery = withOwnerDelivery(ctx)
			}
			done := make(chan error, 1)
			go func() {
				_, err := n.sendThroughDesktopApp(ctx, sidA, tc.text, nil)
				done <- err
			}()
			err := waitSend(t, done)
			if tc.opens > 0 {
				<-started
			}
			if (tc.accepted && err != nil) || (!tc.accepted && !isRefusal(err, peerCommand)) {
				t.Fatalf("send: %v, accepted=%v", err, tc.accepted)
			}
			if tc.accepted && delivery.as != deliveredUserInput {
				t.Errorf("delivery = %+v", delivery)
			}
			if len(links) != tc.opens {
				t.Errorf("opened %d links, want %d", len(links), tc.opens)
			}
			if plugin != nil {
				got := plugin.messages()
				if len(got) != tc.pluginGets || (len(got) > 0 && got[0]["text"] != tc.text) {
					t.Errorf("plugin messages = %v", got)
				}
			}
			if len(inbox.users()) != 0 {
				t.Errorf("command reached inbox: %v", inbox.users())
			}
			if call := herdrAsked(f); call != "" {
				t.Errorf("command reached terminal: %s", call)
			}
		})
	}
}
