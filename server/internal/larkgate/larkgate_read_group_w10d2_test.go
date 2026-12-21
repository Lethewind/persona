package larkgate

import "testing"

func TestLarkReadGroupCommandsBypass(t *testing.T) {
	for _, tc := range larkReadGroupCommands {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, 0) })
	}
}

var larkReadGroupCommands = []struct{ name, command string }{
	{"list after cd", `mkdir -p ~/.persona/lark-read/om_1 && cd ~/.persona/lark-read/om_1 && lark-cli im +chat-messages-list --chat-id oc_1 --page-size 40 --no-reactions`},
	{"a range, to a file", `mkdir -p ~/.persona/lark-read/om_1 && cd ~/.persona/lark-read/om_1 && lark-cli im +chat-messages-list --chat-id oc_1 --start 2026-11-18T00:00:00+08:00 --order asc --page-all --page-limit 10 --page-size 50 --no-reactions > messages.json`},
	{"a topic's messages", `cd ~/.persona/lark-read/om_1 && lark-cli im +threads-messages-list --thread omt_1 --page-size 50 --no-reactions`},
	{"one image", `cd ~/.persona/lark-read/om_1 && lark-cli im +messages-resources-download --message-id om_2 --file-key img_v3_x --type image --output lark-im-resources/img_v3_x`},
	{"one file", `lark-cli im +messages-resources-download --message-id om_3 --file-key file_v3_y --type file --output=lark-im-resources/file_v3_y`},
}
