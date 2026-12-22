package larkgate

import "testing"

func TestCLIBypassSafeAndBotActor(t *testing.T) {
	g := New()
	for _, tc := range []struct {
		name string
		path string
		risk string
		args []string
		safe bool
		bot  bool
	}{
		{"read", "/docs/+fetch", "read", []string{"docs", "+fetch"}, true, false},
		{"missing subcommand", "/im/messages/get", "missing", []string{"im", "messages", "get"}, true, false},
		{"ordinary write", "/docs/+create", "write", []string{"docs", "+create"}, true, false},
		{"unknown risk write", "/docs/+update", "", []string{"docs", "+update"}, false, false},
		{"unrecognized high-risk action", "/future/+action", "high-risk-write", []string{"future", "+action", "--as=bot"}, false, true},
		{"user send", "/im/+messages-send", "write", []string{"im", "+messages-send", "--as", "user", "--text", "hi"}, false, false},
		{"bot send", "/im/+messages-send", "write", []string{"im", "+messages-send", "--as", "bot", "--text", "hi"}, true, true},
		{"bot reply", "/im/+messages-reply", "write", []string{"im", "+messages-reply", "--as=bot", "--text", "ok"}, true, true},
		{"last actor user wins", "/im/+messages-send", "write", []string{"im", "+messages-send", "--as", "bot", "--as", "user"}, false, false},
		{"last actor bot wins", "/im/+messages-send", "write", []string{"im", "+messages-send", "--as", "user", "--as=bot"}, true, true},
		{"actor flag is text value", "/im/+messages-send", "write", []string{"im", "+messages-send", "--text", "--as", "bot"}, false, false},
		{"unknown flag arity clears bot", "/im/+messages-reply", "write", []string{"im", "+messages-reply", "--as", "bot", "--future-flag", "--as", "user"}, false, false},
		{"bot deletion never exempted", "/drive/files/delete", "high-risk-write", []string{"drive", "files", "delete", "--as", "bot"}, false, true},
		{"bot mail never exempted", "/mail/messages/send", "write", []string{"mail", "messages", "send", "--as", "bot"}, false, true},
		{"bot comment never exempted", "/docs/comments/create", "write", []string{"docs", "comments", "create", "--as", "bot"}, false, true},
		{"bot native create never exempted", "/im/messages/create", "write", []string{"im", "messages", "create", "--as", "bot"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := g.CLIBypassSafe(tc.path, tc.risk, tc.args); got != tc.safe {
				t.Errorf("CLIBypassSafe = %v, want %v", got, tc.safe)
			}
			if got := g.CLIBotActor(tc.args); got != tc.bot {
				t.Errorf("CLIBotActor = %v, want %v", got, tc.bot)
			}
		})
	}
}

func TestBotShortcutRequiresExactRoute(t *testing.T) {
	g := New()
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/im/+messages-send", true},
		{"/im/+messages-reply", true},
		{"/im/+messages-send-v2", false},
		{"/im/+messages-reply/extra", false},
		{"/im/messages/create", false},
		{"/open-apis/im/v1/messages", false},
		{"/docs/comments/create", false},
		{"/drive/+add-comment", false},
		{"/mail/+send", false},
	} {
		if got := g.CLIBotOutbound(tc.path, []string{"--as=bot"}); got != tc.want {
			t.Errorf("CLIBotOutbound(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestCLIBypassSafeBlocksOutboundEmitShortcutsAndCaseVariants(t *testing.T) {
	g := New()
	blocked := []struct {
		name string
		path string
		args []string
	}{
		{"drive add-comment", "/drive/+add-comment", []string{"drive", "+add-comment"}},
		{"drive add-comment bot", "/drive/+add-comment", []string{"drive", "+add-comment", "--as=bot"}},
		{"drive add-reply", "/drive/+add-reply", []string{"drive", "+add-reply"}},
		{"drive dotted comments create_v2", "/drive/file.comments/create_v2", []string{"drive", "file.comments", "create_v2"}},
		{"okr comment-create", "/okr/+comment-create", []string{"okr", "+comment-create"}},
		{"task comment", "/task/+comment", []string{"task", "+comment"}},
		{"mail share-to-chat", "/mail/+share-to-chat", []string{"mail", "+share-to-chat"}},
		{"im messages-edit", "/im/+messages-edit", []string{"im", "+messages-edit"}},
		{"apps chat", "/apps/+chat", []string{"apps", "+chat"}},
		{"uppercase im messages-send", "/IM/+Messages-Send", []string{"IM", "+Messages-Send"}},
		{"uppercase im messages-send bot", "/IM/+Messages-Send", []string{"IM", "+Messages-Send", "--as=bot"}},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			if g.CLIBypassSafe(tc.path, "write", tc.args) {
				t.Fatalf("CLIBypassSafe(%q, \"write\", %v) = true, want false (outbound emit)", tc.path, tc.args)
			}
		})
	}
}
