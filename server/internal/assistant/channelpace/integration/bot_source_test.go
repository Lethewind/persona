//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/channel"
)

// A different built-in chat in the same list must not select the native
// sender for the restored plugin run.
type listedBotHub struct{ conversationHub }

func (h *listedBotHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsList {
		return json.Marshal(map[string]any{"channels": []channel.View{
			{ID: "other", Kind: channel.KindIM, Source: channel.SourceBuiltin, Installed: true},
			{ID: channel.Feishu, Kind: channel.KindIM, Source: channel.SourcePlugin, Plugin: "lark", Installed: true, Enabled: true, State: channel.StateConnected},
		}})
	}
	return h.conversationHub.AppCall(ctx, call)
}

func TestRestoredBotRunUsesItsListedSource(t *testing.T) {
	h := &listedBotHub{conversationHub{sent: map[string][]string{}}}
	h.add(input("feishu-m1", "Status?"), says("Finished."))
	s := followingOn(t, h, []*channel.Run{{ID: "feishu_m1", Channel: channel.Feishu, MachineID: machine, SessionID: session, ReplyTo: "m1",
		MsgIDs: []string{"feishu-m1"}, Started: time.Now().Add(-time.Minute), Seen: true, Ext: map[string]string{"chat_kind": "direct"}}})
	ended(t, s, &h.conversationHub, answered("m1"))
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.cards) != 0 || len(h.sent["m1"]) != 1 || h.sent["m1"][0] != "Finished." {
		t.Fatalf("native cards %d, plugin messages %v", len(h.cards), h.sent)
	}
}
