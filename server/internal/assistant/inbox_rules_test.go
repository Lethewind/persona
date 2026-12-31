//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
)

// vetThings is what the hub does to the things before it hands them over: rules trimmed and cut (hub/inbox.go).
func vetThings(things []connector.InboxThing) {
	for i := range things {
		things[i].Rules = clip(strings.TrimSpace(things[i].Rules), 4000)
	}
}

// A thing's own rules replace inbox.rules for its item (the default criteria stay underneath); an item without any
// gets inbox.rules. The rules are kept with the item, trimmed and cut, and never listed.
func TestInboxTriageRulesPerSource(t *testing.T) {
	ctx := context.Background()
	h := newInboxHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Rules = "全局规则：老板找我的都需要我" })
	model, calls := captureModel(t, `{"tier":"fyi","summary":"示例摘要","reason":"示例"}`)
	h.in.model = model
	now := time.Now()
	own, plain := thing("a", now), thing("a", now)
	own.Thread, own.Tier, own.Context, own.Rules = "example-org/example-repo#1", "", "示例：甲来源的一件", "  示例来源的规则：机器人发的都算噪音  "
	plain.Thread, plain.Tier, plain.Context = "example-org/example-repo#2", "", "示例：乙来源的一件"
	things := []connector.InboxThing{own, plain}
	vetThings(things)
	h.Service.inbox.Hold()
	items := h.Service.inbox.bare().ApplyConnector("example", "Example", things, now, false)
	h.Service.inbox.Release()
	for _, it := range items {
		if !h.Service.triageOne(ctx, it) || it.Tier != record.TierFYI {
			t.Fatalf("triage: %+v", it)
		}
	}
	if len(calls()) != 2 {
		t.Fatalf("%d triage calls", len(calls()))
	}
	for _, c := range calls() {
		switch {
		case strings.Contains(c.User, "甲来源"):
			if !strings.Contains(c.System, "用户自己定的规则（优先于上面的默认判断）：\n示例来源的规则：机器人发的都算噪音") ||
				strings.Contains(c.System, "全局规则") || !strings.Contains(c.System, "noise（噪音）") {
				t.Errorf("the source's rules should replace the global ones, over the defaults:\n%s", c.System)
			}
		case strings.Contains(c.User, "乙来源"):
			if !strings.Contains(c.System, "全局规则：老板找我的都需要我") || strings.Contains(c.System, "示例来源的规则") {
				t.Errorf("an item without rules should get the global ones:\n%s", c.System)
			}
		default:
			t.Errorf("unexpected call: %s", c.User)
		}
	}
	for _, it := range items {
		if it.Connector.Thread == own.Thread && it.Rules != "示例来源的规则：机器人发的都算噪音" {
			t.Fatalf("rules kept: %q", it.Rules)
		}
		raw, _ := json.Marshal(it.Listed())
		if strings.Contains(string(raw), `"rules"`) {
			t.Fatalf("rules listed: %s", raw)
		}
	}
	// A migrated connector's things (Feishu through a plugin: they carry extra) bring theirs too, line breaks kept.
	dm := connector.InboxThing{Thread: "chat:10", Kind: KindDM, Title: "Alice", Context: "Alice：在吗", At: now, Last: "5",
		Rules: "示例：私聊都需要我\n示例：机器人都算噪音\n", Extra: &connector.ThingExtra{Source: "lark", LegacyID: "lark:10:5",
			Lark: rawJSON(InboxLark{AccountID: 1, FeedID: "10"})}}
	migrated := []connector.InboxThing{dm}
	vetThings(migrated)
	h.Service.inbox.Hold()
	h.Service.inbox.bare().ApplyMigrated("lark", migrated, now)
	item := h.Service.inbox.look().Items()["lark:10:5"]
	h.Service.inbox.Release()
	if item == nil || item.Rules != "示例：私聊都需要我\n示例：机器人都算噪音" || !h.Service.triageOne(ctx, item) {
		t.Fatalf("migrated item: %+v", item)
	}
	if c := calls()[len(calls())-1]; !strings.Contains(c.System, "示例：私聊都需要我\n示例：机器人都算噪音") || strings.Contains(c.System, "全局规则") {
		t.Fatalf("migrated item's prompt:\n%s", c.System)
	}

}

// A plugin connector's kinds reach the models in its own words (the round says them: InboxSource.Kinds).
func TestExtensionKindDescriptions(t *testing.T) {
	h := newInboxHub(t)
	h.Service.inbox.sources.Read(assistantwire.InboxRound{Replay: true, Sources: []assistantwire.InboxSource{{ID: "examplenotes", Extension: true, Kinds: map[string]string{"shared": "Example Notes 里有人共享了一篇笔记给用户"}}}})
	it := &record.InboxItem{Source: "examplenotes", Kind: "shared", Context: "（正文）", Connector: &InboxConnector{}}
	if got := prompts.RenderInboxItem(h.Service.inbox.sorter.TriagePromptItem(it, "")); !strings.HasPrefix(got, "类型：Example Notes 里有人共享了一篇笔记给用户\n") {
		t.Fatalf("%q", got)
	}
	// From a round: the source's kinds are kept for its items.
	h.in.kinds["example/review_requested"] = "示例：有人请用户 review"
	h.addConnector(&inboxConnector{}, false)
	h.collectInbox(context.Background(), roundPoll)
	if got := h.Service.inbox.sources.KindWords("example", "review_requested"); got != "示例：有人请用户 review" {
		t.Fatalf("from a round: %q", got)
	}
}
