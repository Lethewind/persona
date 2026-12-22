package voice

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
)

// Where a message of the bound conversation came from, by its client_msg_id alone (channels.go): the rule is fixed,
// with no channel list to read. The user's own: no id, an app's UUID, an app's or voice's prefix, a prefix that cannot
// name a channel. From elsewhere: any other prefix, a built-in channel by its name in the call's language, any other
// as "another channel".
func TestChannelOf(t *testing.T) {
	for _, tc := range []struct {
		id      string
		foreign bool
		names   map[i18n.Lang]string
	}{
		{"", false, nil},
		{"typed with no prefix", false, nil},
		{"6f1c2d3e-8a9b-4c5d-9e0f-112233445566", false, nil}, // an app's own (a UUID)
		{"app-1", false, nil},
		{"web-1", false, nil},
		{"watch-1", false, nil},
		{"siri-1", false, nil},
		{"voice-0011223344556677", false, nil},
		{"Feishu-1", false, nil},   // not a channel id: lowercase only
		{"1wechat-1", false, nil},  // a letter first
		{"deadbeef-1", false, nil}, // eight hex digits: how a UUID begins
		{"feishu-om_1", true, map[i18n.Lang]string{i18n.En: "Lark bot", i18n.ZhHans: "飞书机器人", i18n.Ja: "Larkボット"}},
		{"wechat-1", true, map[i18n.Lang]string{i18n.En: "another channel", i18n.ZhHans: "别的渠道", i18n.Ja: "別のチャネル"}},
		{"lark_agent-1", true, map[i18n.Lang]string{i18n.En: "another channel", i18n.ZhHans: "别的渠道", i18n.Ja: "別のチャネル"}},
		{"telegram-42-7", true, map[i18n.Lang]string{i18n.En: "another channel", i18n.ZhHans: "别的渠道", i18n.Ja: "別のチャネル"}},
	} {
		for _, l := range i18n.Langs {
			foreign, name := channelOf(l, tc.id)
			if foreign != tc.foreign || name != tc.names[l] {
				t.Errorf("%q in %s: foreign %v %q, want %v %q", tc.id, l, foreign, name, tc.foreign, tc.names[l])
			}
		}
	}
}
