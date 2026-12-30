package larkcli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func TestHistoricalSourceAndThreadKeys(t *testing.T) {
	const link = "https://applink.larksuite.com/client/thread/open?z=a%20b&open_chat_id=oc_example&open_thread_id=omt_example&z=%2f#original"
	m := adapter.Message{MessageID: "om_example", ChatID: "oc_example", ChatType: "group", Sender: adapter.Sender{ID: "ou_example_peer"}, ThreadID: "omt_example", MessageAppLink: link}
	group := &inboxGroup{key: messageKey(m), chatID: m.ChatID, threadID: m.ThreadID, latest: m, messages: []adapter.Message{m}}
	c := testConnector(t, "inbox_bot_loop")
	item := c.thingForGroup(context.Background(), group, adapter.AuthStatus{OpenID: "ou_example_user"})
	const key = "larkcli:chat:oc_example:thread:omt_example"
	if item.OpenURL != link || item.Thread != key {
		t.Fatalf("source = %q, thread = %q", item.OpenURL, item.Thread)
	}
	for _, thread := range []string{key, key + ":handoff:om_example"} {
		chat, topic, err := conversationIDs(thread)
		if err != nil || chat != m.ChatID || topic != m.ThreadID {
			t.Fatalf("%q decoded to %q, %q, %v", thread, chat, topic, err)
		}
	}
	if chat, ok := chatIDFromThread(key + ":release:example"); !ok || chat != m.ChatID {
		t.Fatalf("release chat = %q, %t", chat, ok)
	}
}

func TestHistoricalClockFormats(t *testing.T) {
	zone := cliLocation()
	for _, tc := range []struct {
		value  string
		want   time.Time
		minute bool
	}{
		{"2030-01-01 12:34", time.Date(2030, 1, 1, 12, 34, 0, 0, zone), true},
		{"2030-01-01 12:34:56", time.Date(2030, 1, 1, 12, 34, 56, 0, zone), false},
		{"2030-01-01T12:34:56.123-05:00", time.Date(2030, 1, 1, 12, 34, 56, 123000000, time.FixedZone("", -5*3600)), false},
		{"1893456000123", time.UnixMilli(1893456000123).UTC(), false},
	} {
		if got := conversationTime(tc.value); got.Format(time.RFC3339Nano) != tc.want.Format(time.RFC3339Nano) {
			t.Fatalf("thread time for %q = %s", tc.value, got)
		}
		got, minute := parseMessageTime(adapter.Message{CreateTime: " " + tc.value + " "})
		if got != tc.want.UTC() || minute != tc.minute {
			t.Fatalf("inbox time for %q = %s, minute = %t", tc.value, got, minute)
		}
	}
}

func TestHistoricalOptionsJSON(t *testing.T) {
	c := &Connector{}
	const empty = `{"inbox_all_chats":[],"inbox_exclude_chats":[],"inbox_exclude_direct_chats":false,"documents":[],"wiki_spaces":[],"owned_all_comments":false,"triage_rules":""}`
	if got := string(c.Options()); got != empty {
		t.Fatalf("defaults = %s", got)
	}
	initial, err := json.Marshal(InboxOptions{ReleaseCardRules: []ReleaseCardRule{exampleReleaseRule()}, OwnerPromiseGroups: []string{"oc_z", "oc_a"}, OwnerPromiseModel: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetOptions(initial); err != nil {
		t.Fatal(err)
	}
	before := string(c.Options())
	const update = `{"inbox_all_chats":[" z ","a"],"inbox_exclude_chats":["d","c"],"document_links":[{"url":"b"},{"url":"a"}],"wiki_spaces":["z","a","z"],"triage_rules":"  check  ","future":42}`
	const release = `"release_card_rules":[{"bot_id":"cli_example","bot_id_type":"app_id","host":"releases.example.com","path":"/workspaces/{scope}/releases/{id}","platform":"example","site":"region-a"}]`
	const owner = `"owner_promise_groups":["oc_a","oc_z"],"owner_promise_model":true`
	const stored = `{"document_links":[{"url":"b"},{"url":"a"}],"future":42,"inbox_all_chats":[" z ","a"],"inbox_exclude_chats":["d","c"],` + owner + "," + release + `,"triage_rules":"  check  ","wiki_spaces":["z","a","z"]}`
	raw, publish, err := c.PrepareOptions([]byte(update))
	if err != nil || string(raw) != stored || string(c.Options()) != before {
		t.Fatalf("prepared = %s, err = %v, current = %s", raw, err, c.Options())
	}
	publish()
	const want = "{" + release + `,"inbox_all_chats":["a","z"],` + owner + `,"inbox_exclude_chats":["c","d"],"inbox_exclude_direct_chats":false,"documents":["a","b"],"wiki_spaces":["a","z"],"owned_all_comments":false,"triage_rules":"check"}`
	if got := string(c.Options()); got != want {
		t.Fatalf("published = %s", got)
	}
}

// Only a well-formed chat id with a suffix the connector writes is a chat to reply to.
func TestInboxMessageTargetNeedsAWellFormedChat(t *testing.T) {
	long := "oc_" + strings.Repeat("a", 198)
	for thread, want := range map[string]string{
		"larkcli:chat:oc_example":                    "oc_example",
		"larkcli:chat:oc_example:thread:omt_1":       "oc_example",
		"larkcli:chat:oc_example:handoff:om_1":       "oc_example",
		"larkcli:chat:oc_example:release:abc":        "oc_example",
		"larkcli:chat:oc_example:threadish:omt_1":    "",
		"larkcli:chat:oc_example:unknown":            "",
		"larkcli:chat:oc_bad-id":                     "",
		"larkcli:chat:oc_":                           "",
		"larkcli:chat:ou_example":                    "",
		"larkcli:chat:oc_example other:thread:omt_1": "",
		"larkcli:chat:" + long:                       "",
		"larkcli:chat:":                              "",
		"doc:https://docs.example.com/1:2":           "",
		"chat:oc_example":                            "",
	} {
		if got, ok := (&Connector{}).InboxMessageTarget(thread); got != want || ok != (want != "") {
			t.Errorf("InboxMessageTarget(%q) = %q %v, want %q", thread, got, ok, want)
		}
	}
}
