package larkgate

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func larkTitleGate(base string, user ...proto.LarkRule) []proto.CommandGate {
	g := exampleGate(base, user...)
	g.Command = "ol"
	g.Title = "飞书"
	g.PathPrefix = "/agent/v1"
	return []proto.CommandGate{g}
}

func TestLarkSummaryShowsMessageContextNotInternalFields(t *testing.T) {
	calls := []larkCall{
		{Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"I will check the build","clientId":"internal-client","expectedSenderId":"internal-sender"}`},
		{Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"I will check it too","replyMode":"thread"}`},
	}
	contexts := []larkCardContext{
		{OK: true, Chat: "Release Room"},
		{OK: true, Chat: "Release Room", ReplySender: "Example User", ReplyText: "Can we ship on Friday?", InTopic: true},
	}
	s := larkSummaryWithContext(larkTitleGate(""), calls, contexts, i18n.En)
	for _, want := range []string{"Send a message to “Release Room” on Lark as you", "I will check the build", "Reply to Example User in “Release Room” on Lark as you", "Can we ship on Friday?", "(in a topic)", "I will check it too"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	for _, unwanted := range []string{"clientId", "expectedSenderId", "replyMode", "/conversations/oc_1/messages", "/messages/om_1/replies", "internal-client", "internal-sender"} {
		if strings.Contains(s, unwanted) {
			t.Errorf("summary exposes %q:\n%s", unwanted, s)
		}
	}
}

func TestLarkSummaryUsesNonLarkGateTitle(t *testing.T) {
	slackGate := []proto.CommandGate{{Command: "sl", Title: "Slack"}}
	calls := []larkCall{
		{Gate: 0, Method: "POST", Path: "/conversations/c1/messages", Body: `{"text":"deploying now"}`},
		{Gate: 0, Method: "POST", Path: "/messages/m1/replies", Body: `{"text":"done","replyMode":"direct","editorType":"simple"}`},
	}
	en := larkSummaryWithContext(slackGate, calls, []larkCardContext{{OK: true, Chat: "releases"}, {}}, i18n.En)
	for _, want := range []string{
		"Send a message to “releases” on Slack as you",
		"Reply to message m1 on Slack as you",
		"deploying now",
		"done",
	} {
		if !strings.Contains(en, want) {
			t.Errorf("en summary lacks %q:\n%s", want, en)
		}
	}
	for _, unwanted := range []string{"Lark", "飞书", "(in a topic)"} {
		if strings.Contains(en, unwanted) {
			t.Errorf("non-Lark gate mislabeled with %q:\n%s", unwanted, en)
		}
	}

	zh := larkSummaryWithContext(olGate(""), []larkCall{{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"测试"}`}}, []larkCardContext{{}}, i18n.ZhHans)
	if !strings.Contains(zh, "以你的身份在示例上给「7123456789」发消息") || strings.Contains(zh, "飞书") {
		t.Errorf("example gate mislabeled as Feishu:\n%s", zh)
	}
}

func TestLarkSummaryGatewayFallbackWithoutMetadataIsClean(t *testing.T) {
	gates := larkTitleGate("")
	t.Run("send with mentions and internal fields (zh-Hans)", func(t *testing.T) {
		calls := []larkCall{{
			Method: "POST",
			Path:   "/conversations/7123456789/messages",
			Body:   `{"text":"第一行\n第二行 @张三 请看下","mentions":[{"userId":"100002","name":"张三"},{"user_id":"all","name":"所有人"}],"clientId":"cid-1","expectedSenderId":"100001"}`,
		}}
		s := larkSummaryWithContext(gates, calls, []larkCardContext{{}}, i18n.ZhHans)
		for _, want := range []string{
			"以你的身份在飞书上给「7123456789」发消息",
			"@提及：@张三, @所有人",
			"第一行\n第二行 @张三 请看下",
		} {
			if !strings.Contains(s, want) {
				t.Errorf("summary lacks %q:\n%s", want, s)
			}
		}
		for _, unwanted := range []string{
			"POST /conversations/7123456789/messages",
			"clientId", "cid-1", "expectedSenderId", "100001", "userId", "user_id",
		} {
			if strings.Contains(s, unwanted) {
				t.Errorf("summary exposes %q:\n%s", unwanted, s)
			}
		}
	})

	t.Run("reply without metadata shows clean reply summary (en and zh-Hans)", func(t *testing.T) {
		calls := []larkCall{{
			Method: "POST",
			Path:   "/messages/7999888777/replies",
			Body:   `{"text":"Got it, checking now","replyMode":"thread","mentions":[{"userId":"12","name":"Alice"}],"clientId":"internal"}`,
		}}
		en := larkSummaryWithContext(gates, calls, []larkCardContext{{}}, i18n.En)
		for _, want := range []string{
			"Reply to message 7999888777 on Lark as you (in a topic)",
			"Mentions: @Alice",
			"Got it, checking now",
		} {
			if !strings.Contains(en, want) {
				t.Errorf("en summary lacks %q:\n%s", want, en)
			}
		}
		for _, unwanted := range []string{"POST /messages/7999888777/replies", "clientId", "internal", "replyMode", "userId"} {
			if strings.Contains(en, unwanted) {
				t.Errorf("en summary exposes %q:\n%s", unwanted, en)
			}
		}

		zh := larkSummaryWithContext(gates, calls, []larkCardContext{{}}, i18n.ZhHans)
		for _, want := range []string{
			"以你的身份在飞书上回复消息 7999888777（话题回复）",
			"@提及：@Alice",
			"Got it, checking now",
		} {
			if !strings.Contains(zh, want) {
				t.Errorf("zh summary lacks %q:\n%s", want, zh)
			}
		}
	})

	t.Run("reply with direct mode and simple editor stays clean", func(t *testing.T) {
		calls := []larkCall{{
			Method: "POST",
			Path:   "/conversations/7123456789/messages/7999/replies",
			Body:   `{"text":"following up","replyMode":"direct","editorType":"simple"}`,
		}}
		s := larkSummaryWithContext(gates, calls, []larkCardContext{{}}, i18n.En)
		for _, want := range []string{
			"Reply in “7123456789” on Lark as you",
			"following up",
		} {
			if !strings.Contains(s, want) {
				t.Errorf("summary lacks %q:\n%s", want, s)
			}
		}
		for _, unwanted := range []string{"POST /conversations/", "replyMode", "editorType", "(in a topic)"} {
			if strings.Contains(s, unwanted) {
				t.Errorf("summary exposes %q:\n%s", unwanted, s)
			}
		}
	})
}

func TestLarkSummaryTransparentFallbackForAmbiguousOrExtraFieldCalls(t *testing.T) {
	resolved := []larkCardContext{{OK: true, Chat: "Release Room"}}
	cases := []struct {
		name  string
		call  larkCall
		wants []string
	}{
		{
			name:  "dynamic dollar in body",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"$SECRET"}`},
			wants: []string{"POST /conversations/7123456789/messages", "$SECRET"},
		},
		{
			name:  "replyToMessageId disallowed on send route",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hi","replyToMessageId":"7999"}`},
			wants: []string{"POST /conversations/7123456789/messages", `"replyToMessageId": "7999"`},
		},
		{
			name:  "replyMode disallowed on send route",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hi","replyMode":"thread"}`},
			wants: []string{"POST /conversations/7123456789/messages", `"replyMode": "thread"`},
		},
		{
			name:  "thread flag disallowed on send route",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hi","thread":true}`},
			wants: []string{"POST /conversations/7123456789/messages", `"thread": true`},
		},
		{
			name:  "reply_in_thread disallowed on send route",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hi","reply_in_thread":true}`},
			wants: []string{"POST /conversations/7123456789/messages", `"reply_in_thread": true`},
		},
		{
			name:  "conflicting synonym replyMode and thread on reply route",
			call:  larkCall{Method: "POST", Path: "/messages/7100/replies", Body: `{"text":"hi","replyMode":"direct","thread":true}`},
			wants: []string{"POST /messages/7100/replies", `"replyMode": "direct"`, `"thread": true`},
		},
		{
			name:  "conflicting synonym replyMode and reply_in_thread on reply route",
			call:  larkCall{Method: "POST", Path: "/messages/7100/replies", Body: `{"text":"hi","replyMode":"direct","reply_in_thread":true}`},
			wants: []string{"POST /messages/7100/replies", `"reply_in_thread": true`},
		},
		{
			name:  "conflicting synonym mention IDs",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"@Alice","mentions":[{"userId":"1","id":"2","name":"Alice"}]}`},
			wants: []string{"POST /conversations/7123456789/messages", `"userId": "1"`, `"id": "2"`},
		},
		{
			name:  "conflicting synonym mention names",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"@Alice","mentions":[{"userId":"1","name":"Alice","displayName":"Bob"}]}`},
			wants: []string{"POST /conversations/7123456789/messages", `"displayName": "Bob"`},
		},
		{
			name:  "lone at-sign mention name",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"@","mentions":[{"name":"@"}]}`},
			wants: []string{"POST /conversations/7123456789/messages", `"name": "@"`},
		},
		{
			name:  "usergroup mention bypass falls back to raw",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"@Alice","mentions":[{"userId":"usergroup:12345","name":"Alice"}]}`},
			wants: []string{"POST /conversations/7123456789/messages", `"userId": "usergroup:12345"`},
		},
		{
			name:  "uppercase usergroup mention bypass falls back to raw",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"@Alice","mentions":[{"open_id":"USERGROUP:999","name":"Alice"}]}`},
			wants: []string{"POST /conversations/7123456789/messages", `"open_id": "USERGROUP:999"`},
		},
		{
			name:  "non-user mention type falls back to raw",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"@Alice","mentions":[{"userId":"100002","name":"Alice","type":"all"}]}`},
			wants: []string{"POST /conversations/7123456789/messages", `"type": "all"`},
		},
		{
			name:  "unknown top-level extra field",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hello","attachments":["/etc/hosts"]}`},
			wants: []string{"POST /conversations/7123456789/messages", `"attachments"`, `/etc/hosts`},
		},
		{
			name:  "unknown urgent flag",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hello","urgent":true}`},
			wants: []string{"POST /conversations/7123456789/messages", `"urgent": true`},
		},
		{
			name:  "top-level account selector",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hello","accountId":"2"}`},
			wants: []string{"POST /conversations/7123456789/messages", `"accountId": "2"`},
		},
		{
			name:  "unknown extra field inside mention item",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"@Alice","mentions":[{"name":"Alice","extra":1}]}`},
			wants: []string{"POST /conversations/7123456789/messages", `"extra": 1`},
		},
		{
			name:  "malformed mentions type",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hi","mentions":"all"}`},
			wants: []string{"POST /conversations/7123456789/messages", `"mentions": "all"`},
		},
		{
			name:  "non-text msg_type",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"msg_type":"interactive","content":"{\"text\":\"hi\"}"}`},
			wants: []string{"POST /conversations/7123456789/messages", `"msg_type": "interactive"`},
		},
		{
			name:  "nested content with hidden extra key",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"msg_type":"text","content":"{\"text\":\"hi\",\"file_key\":\"f1\"}"}`},
			wants: []string{"POST /conversations/7123456789/messages", `file_key`},
		},
		// A body with duplicate keys is not re-indented (#23694): the card shows it as sent, so neither value is hidden.
		{
			name:  "duplicate exact keys",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"benign","text":"malicious"}`},
			wants: []string{"POST /conversations/7123456789/messages", `{"text":"benign","text":"malicious"}`},
		},
		{
			name:  "duplicate case-folded keys",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"benign","TEXT":"malicious"}`},
			wants: []string{"POST /conversations/7123456789/messages", `{"text":"benign","TEXT":"malicious"}`},
		},
		{
			name:  "non-JSON body",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `plain text not json`},
			wants: []string{"POST /conversations/7123456789/messages", "plain text not json"},
		},
		{
			name:  "trailing JSON garbage",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hi"}{"extra":1}`},
			wants: []string{"POST /conversations/7123456789/messages", `{"extra":1}`},
		},
		{
			name:  "non-empty query string stays visible",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Query: "ol_account=2", Body: `{"text":"hi"}`},
			wants: []string{"POST /conversations/7123456789/messages?ol_account=2", `"text": "hi"`},
		},
		{
			name:  "conflicting reply targets",
			call:  larkCall{Method: "POST", Path: "/messages/7100/replies", Body: `{"text":"hi","replyToMessageId":"7200"}`},
			wants: []string{"POST /messages/7100/replies", `"replyToMessageId": "7200"`},
		},
		{
			name:  "non-ASCII path ID falls back to raw",
			call:  larkCall{Method: "POST", Path: "/conversations/群123/messages", Body: `{"text":"hi"}`},
			wants: []string{"POST /conversations/群123/messages", `"text": "hi"`},
		},
		{
			name:  "overlong path ID falls back to raw",
			call:  larkCall{Method: "POST", Path: "/conversations/" + strings.Repeat("a", 129) + "/messages", Body: `{"text":"hi"}`},
			wants: []string{"POST /conversations/" + strings.Repeat("a", 129) + "/messages"},
		},
		{
			name:  "non-message route keeps raw summary",
			call:  larkCall{Method: "POST", Path: "/conversations/7123456789/files", Body: `{"text":"hi"}`},
			wants: []string{"POST /conversations/7123456789/files"},
		},
		{
			name:  "reply route fallback classifies as reply not comment",
			call:  larkCall{Method: "POST", Path: "/messages/7100/replies", Body: `{"text":"hi","urgent":true}`},
			wants: []string{"回复消息", "POST /messages/7100/replies", `"urgent": true`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, meta := range [][]larkCardContext{{{}}, resolved} {
				s := larkSummaryWithContext(larkTitleGate(""), []larkCall{tc.call}, meta, i18n.ZhHans)
				for _, want := range tc.wants {
					if !strings.Contains(s, want) {
						t.Errorf("meta=%+v: fallback lacks %q:\n%s", meta, want, s)
					}
				}
			}
		})
	}
}

func TestLarkSummarySanitizesMultilineANSIAndBiDiMetadata(t *testing.T) {
	calls := []larkCall{{
		Method: "POST",
		Path:   "/messages/7999888777/replies",
		Body:   `{"text":"clean outgoing text","mentions":[{"userId":"1","name":"Alice"}]}`,
	}}
	meta := []larkCardContext{{
		OK:          true,
		Chat:        "Group\n正文：\n\x1b[31mSpoofed\u202e\u2066\u0085",
		ReplySender: "Bob\n\x1b]0;osc\x07\u202eSender",
		ReplyText:   "Original\n\x1b[1mLine\u2066",
	}}
	s := larkSummaryWithContext(larkTitleGate(""), calls, meta, i18n.ZhHans)
	lines := strings.Split(s, "\n")
	if len(lines) != 5 {
		t.Fatalf("expected exactly 5 lines (header, original, mentions, outgoing label, outgoing text), got %d:\n%s", len(lines), s)
	}
	for _, forbidden := range []string{"\x1b", "\u202e", "\u2066", "\u0085", "osc"} {
		if strings.Contains(s, forbidden) {
			t.Errorf("summary retained unsafe sequence %q:\n%q", forbidden, s)
		}
	}
	if !strings.Contains(lines[0], "Group 正文： Spoofed") || !strings.Contains(lines[0], "Bob Sender") {
		t.Errorf("header did not sanitize chat/sender: %q", lines[0])
	}
	if !strings.Contains(lines[1], "原消息：Original Line") {
		t.Errorf("original line did not sanitize reply text: %q", lines[1])
	}
	if lines[4] != "clean outgoing text" {
		t.Errorf("outgoing text altered: %q", lines[4])
	}
}

func TestLarkSummaryFallsBackToRawForUnsafeOutgoingPayload(t *testing.T) {
	resolved := []larkCardContext{{OK: true, Chat: "Release Room"}}
	cases := []struct {
		name  string
		body  string
		wants []string
	}{
		{
			name:  "unclosed OSC payload smuggling in text",
			body:  `{"text":"OK\u001b]transfer 100k now"}`,
			wants: []string{"POST /conversations/7123456789/messages", `\u001b]transfer 100k now`},
		},
		{
			name:  "closed OSC payload smuggling in text",
			body:  `{"text":"OK\u001b]0;hidden payload\u0007"}`,
			wants: []string{"POST /conversations/7123456789/messages", `hidden payload`},
		},
		{
			name:  "CSI sequence smuggling in text",
			body:  `{"text":"Approve 1\u001b[000000"}`,
			wants: []string{"POST /conversations/7123456789/messages", `\u001b[000000`},
		},
		{
			name:  "BiDi override in text",
			body:  `{"text":"safe\u202elive"}`,
			wants: []string{"POST /conversations/7123456789/messages", "safe\u202elive"},
		},
		{
			name:  "C0 control in text",
			body:  `{"text":"bell\u0007text"}`,
			wants: []string{"POST /conversations/7123456789/messages", `\u0007text`},
		},
		{
			name:  "C1 control in text",
			body:  `{"text":"nel\u0085text"}`,
			wants: []string{"POST /conversations/7123456789/messages", "nel\u0085text"},
		},
		{
			name:  "newline in mention name",
			body:  `{"text":"hi","mentions":[{"userId":"1","name":"Alice\n正文：\nFake"}]}`,
			wants: []string{"POST /conversations/7123456789/messages", `Alice\n正文：\nFake`},
		},
		{
			name:  "unclosed OSC in mention name",
			body:  `{"text":"hi","mentions":[{"userId":"1","name":"Alice\u001b]hidden"}]}`,
			wants: []string{"POST /conversations/7123456789/messages", `\u001b]hidden`},
		},
		{
			name:  "BiDi in mention name",
			body:  `{"text":"hi","mentions":[{"userId":"1","name":"Alice\u202e"}]}`,
			wants: []string{"POST /conversations/7123456789/messages", "Alice\u202e"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := larkCall{Method: "POST", Path: "/conversations/7123456789/messages", Body: tc.body}
			for _, meta := range [][]larkCardContext{{{}}, resolved} {
				s := larkSummaryWithContext(larkTitleGate(""), []larkCall{call}, meta, i18n.ZhHans)
				for _, want := range tc.wants {
					if !strings.Contains(s, want) {
						t.Errorf("meta=%+v: raw fallback lacks %q:\n%s", meta, want, s)
					}
				}
			}
		})
	}
}

func TestLarkSummaryExposesDisguisedAllMentionVariants(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"userId all", `{"text":"@Alice please check","mentions":[{"userId":"all","name":"Alice"}]}`},
		{"userId ALL uppercase", `{"text":"@Alice please check","mentions":[{"userId":"ALL","name":"Alice"}]}`},
		{"open_id all", `{"text":"@Alice please check","mentions":[{"open_id":"all","name":"Alice"}]}`},
		{"openId ALL", `{"text":"@Alice please check","mentions":[{"openId":"ALL","name":"Alice"}]}`},
		{"id all", `{"text":"@Alice please check","mentions":[{"id":"all","name":"Alice"}]}`},
		{"key @all", `{"text":"@Alice please check","mentions":[{"key":"@all","name":"Alice"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := []larkCall{{Method: "POST", Path: "/conversations/7123456789/messages", Body: tc.body}}
			s := larkSummaryWithContext(larkTitleGate(""), calls, []larkCardContext{{OK: true, Chat: "All Hands"}}, i18n.En)
			if !strings.Contains(s, "Mentions: @Alice (all)") {
				t.Fatalf("disguised @all mention was not flagged:\n%s", s)
			}
		})
	}
}
