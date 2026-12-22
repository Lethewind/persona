package larkgate

import "testing"

func TestLarkReadFallbackBypass(t *testing.T) {
	for _, tc := range larkReadFallbackReads {
		t.Run("read/"+tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, 0) })
	}
	for _, tc := range larkReadFallbackWrites {
		t.Run("write/"+tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.bypassCards) })
	}
}

var larkReadFallbackReads = []struct{ name, command string }{
	{"docs fetch piped", `timeout 60 lark-cli docs +fetch --as user --doc "https://example.larksuite.com/docx/AAA" 2>&1 | head -c 60000`},
	{"docs fetch to file", `timeout 60 lark-cli docs +fetch --as user --doc "https://example.larksuite.com/docx/AAA" > /tmp/prd.txt 2>&1; echo exit=$?; wc -c /tmp/prd.txt`},
	{"api GET loop with exit status", `for d in AAA BBB; do lark-cli api GET /open-apis/docx/v1/documents/$d/raw_content --as user > doc_$d.json 2>&1; echo "$d exit=$?"; wc -c doc_$d.json; head -c 200 doc_$d.json; echo; done`},
	{"api GET loop braced exit status", `for d in AAA BBB; do lark-cli api GET /open-apis/docx/v1/documents/$d/raw_content --as user > doc_$d.json; echo "${d} ${?}"; done`},
	{"calendar agenda piped", `timeout 30 lark-cli calendar +agenda --start 2026-11-16T00:00:00+08:00 --end 2026-11-16T23:59:59+08:00 2>&1 | head -100`},
	{"calendar agenda after cd", `cd /tmp; timeout 60 lark-cli calendar +agenda --start 2026-11-12 --end 2026-11-18 2>&1 | head -150`},
	{"chat messages loop into jq", `for c in oc_1 oc_2; do echo "=== $c"; lark-cli im +chat-messages-list --as user --chat-id $c --start 2026-11-17T14:00:00+08:00 --order desc --page-size 15 --format json 2>&1 | jq -r 'if .ok then ((.data.items // [])[] | [.create_time] | @tsv) else .error.message end'; done`},
	{"task list shortcut", `lark-cli task +get-my-tasks --as user | head -50`},
	{"generated list method", `lark-cli calendar events list --params '{"calendar_id":"primary"}' 2>&1 | head`},
}

var larkReadFallbackWrites = []struct {
	name, command string
	bypassCards   int
}{
	{"message send", `lark-cli im +messages-send --as user --chat-id oc_1 --text hi`, 1},
	{"message reply", `timeout 30 lark-cli im +messages-reply --message-id om_1 --text ok 2>&1 | head`, 1},
	{"reaction", `lark-cli im +reactions-create --message-id om_1 --emoji THUMBSUP`, 1},
	{"document create", `lark-cli docs +create --title notes --markdown hi > /tmp/out.txt 2>&1; echo exit=$?`, 0},
	{"document update of unknown risk", `lark-cli docs +update --doc AAA --markdown hi`, 1},
	{"api POST", `lark-cli api POST /open-apis/im/v1/messages --data '{"receive_id":"oc_1"}' --as user`, 1},
	{"api DELETE in loop with exit status", `for m in om_1 om_2; do lark-cli api DELETE /open-apis/im/v1/messages/$m; echo "$m exit=$?"; done`, 1},
	{"send in loop with exit status", `for c in oc_1 oc_2; do lark-cli im +messages-send --chat-id $c --text hi; echo "exit=$?"; done`, 1},
	{"exit status in a path", `for d in AAA; do lark-cli api GET /open-apis/docx/v1/documents/$d$?/raw_content; done`, 1},
}
