package syncsucc_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extmgr"
)

// The installed successor stays in the registry across both handovers. Its
// reserved channel can only be listed and configured by the saved owner.
func TestBotChannelFollowsSavedOwner(t *testing.T) {
	store := successorStore(t)
	s := startSuccessor(t, store)
	s.program()
	call := func(method string) (json.RawMessage, error) {
		t.Helper()
		raw, handled, err := s.manager.AppCall(t.Context(), assistantwire.AppCall{AppID: assistantwire.AppChannels, Method: method, Params: json.RawMessage(`{"channel":"feishu","on":false}`)})
		if !handled {
			t.Fatalf("unhandled %s", method)
		}
		return raw, err
	}
	check := func(want channel.Source) {
		t.Helper()
		raw, err := call(assistantwire.ChannelsList)
		var list struct {
			Channels []channel.View `json:"channels"`
		}
		if err != nil || json.Unmarshal(raw, &list) != nil {
			t.Fatal("list", err)
		}
		count := 0
		for _, v := range list.Channels {
			if v.ID != channel.Feishu {
				continue
			}
			count++
			if v.Source != want || (v.Plugin == "lark") != (want == channel.SourcePlugin) {
				t.Fatalf("source %s plugin %q, want %s", v.Source, v.Plugin, want)
			}
		}
		if count > 1 || (count == 0) != (want == "") {
			t.Fatalf("listed %d copies for %q", count, want)
		}
	}
	check(channel.SourceBuiltin)
	store.hand(t, capabilitywire.OwnerExtension)
	check(channel.SourcePlugin)
	store.unread.Store(true)
	check("")
	if _, err := call(assistantwire.ChannelsEnable); err == nil {
		t.Error("changed settings with no known owner")
	}
	store.unread.Store(false)
	if _, _, err := s.manager.AppCall(t.Context(), assistantwire.AppCall{AppID: assistantwire.AppFeishu, Method: assistantwire.FeishuConfigure, Params: json.RawMessage(`{"enabled":false}`)}); err == nil {
		t.Error("the native configuration changed after handover")
	}
	if _, err := call(assistantwire.ChannelsUnbind); err == nil {
		t.Error("a channel with no connector changed the bot pairing")
	}
	client := managed{t: t, manager: s.manager}
	if code, _ := client.send("POST", "/api/v1/channels/feishu/bind", map[string]string{}); code < 400 {
		t.Error("started the native pairing flow for a plugin")
	}
	if _, err := call(assistantwire.ChannelsEnable); err != nil {
		t.Fatal(err)
	}
	if rec, ok := installed(t, store.DB, "lark"); !ok || rec.Enabled {
		t.Error("the selected plugin was not disabled")
	}
	var saved extmgr.FeishuBotSettings
	if _, err := store.Setting(t.Context(), "bots.feishu", &saved); err != nil || !saved.Enabled || saved.Owner == nil || saved.Owner.OpenID != "ou_owner" {
		t.Fatal("the native settings changed", err)
	}
	store.hand(t, capabilitywire.OwnerBuiltin)
	check(channel.SourceBuiltin)
}
