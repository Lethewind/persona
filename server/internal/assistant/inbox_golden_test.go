//go:build !assistant_shard || assistant_inbox

package assistant

// Golden tests for the inbox's prompts (testdata/prompts/inbox_*.golden; docs/assistant/prompts.md): UPDATE_GOLDEN=1 writes them.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestGoldenInboxTriage(t *testing.T) {
	ctx := context.Background()
	for name, it := range goldenItems(t) {
		h := goldenInbox(t)
		model, calls := captureModel(t, `{"tier":"action","summary":"s","reason":"r"}`)
		h.in.model = model
		if name == "dm" {
			h.f.hello.Owner = "示例用户"
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Rules = strings.TrimSpace("  老板的消息一律需要我  ") }) // the hub trims them
		}
		h.Service.inbox.look().Items()[it.ID] = it
		h.Service.triageOne(ctx, it)
		goldenCall(t, "inbox_triage."+name, onlyCall(t, calls()))
	}
}

func TestGoldenInboxDraft(t *testing.T) {
	ctx := context.Background()
	items := goldenItems(t)
	for _, c := range []struct {
		name, item, owner, notes, instruction string
	}{
		{"plain", "dm", "", "", ""},
		{"owner_notes_instruction", "mail_direct", "示例用户", " 我在示例公司做后端 ", " 说周四给 "},
	} {
		h := goldenInbox(t)
		model, calls := captureModel(t, "好的")
		h.in.models[purposeDraft] = model
		h.f.hello.Owner, h.f.hello.OwnerNotes = c.owner, c.notes
		it := items[c.item]
		h.Service.inbox.look().Items()[it.ID] = it
		if _, err := h.Service.draftReply(ctx, it.ID, c.instruction); err != nil {
			t.Fatal(err)
		}
		goldenCall(t, "inbox_draft."+c.name, onlyCall(t, calls()))
	}
}

// A draft uses About me as the user edited it in the app, not the config file's notes it replaced (#5769).
func TestInboxDraftUsesEditedAboutMe(t *testing.T) {
	ctx := context.Background()
	h := goldenInbox(t)
	model, calls := captureModel(t, "好的")
	h.in.models[purposeDraft] = model
	h.f.hello.OwnerNotes = "config file notes"
	edited := "  notes edited in the app  "
	setSettings(t, h.Service, func(v *Settings) { v.Notes = &edited })
	it := goldenItems(t)["dm"]
	h.Service.inbox.look().Items()[it.ID] = it
	if _, err := h.Service.draftReply(ctx, it.ID, ""); err != nil || len(it.HandedDrafts) != 1 || it.HandedDrafts[0] != "好的" { // kept for the ledger (#28305)
		t.Fatal(err, it.HandedDrafts)
	}
	system := onlyCall(t, calls()).System
	if !strings.Contains(system, "notes edited in the app") || strings.Contains(system, "config file notes") {
		t.Fatalf("the draft should know About me as edited in the app:\n%s", system)
	}
}

func TestGoldenInboxJudge(t *testing.T) {
	ctx := context.Background()
	items := goldenItems(t)
	for _, c := range []struct{ name, item, owner, rules string }{
		{"summary_rules", "dm", "示例用户", " 告警都不用交 "},
		{"plain", "dm", "", ""}, // the direct human Lark message remains eligible
	} {
		h := goldenInbox(t)
		model, calls := captureModel(t, `{"handle":false,"reason":"r"}`)
		h.in.model = model
		h.f.hello.Owner = c.owner
		h.setConfig(func(cfg *assistantwire.InboxConfig) { cfg.AgentRules = strings.TrimSpace(c.rules) }) // the hub trims them
		it := *items[c.item]
		h.Service.inbox.look().Items()[it.ID] = &it
		it.Agent = &record.InboxAgent{State: record.AgentQueued}
		h.Service.linkTask(ctx, &it, []prompts.InboxTask{{ID: "todo_1", Title: "修登录崩溃", State: "在做", Last: "测试通过",
			Notes: "客户端发版群反馈登录后崩溃，修好后回复陈晓。"}})
		goldenCall(t, "inbox_judge."+c.name, onlyCall(t, calls()))
	}
}

func TestGoldenInboxAgentPrompt(t *testing.T) {
	items := goldenItems(t)
	ctx := context.Background()
	for _, name := range []string{"dm", "doc_rows", "doc_plain", "moment", "mail_direct", "github_review", "imessage_dm"} {
		h := goldenInbox(t)
		h.f.hello.Owner = "示例用户"
		golden(t, "inbox_agent."+name, h.Service.inbox.inboxAgentPrompt(items[name], h.Service.owner(ctx), h.Service.knowledge.ChatContext(ctx, h.Service.inbox.sources.KBChat(items[name]))))
	}
	// With the knowledge base (the assistant's own): the chat's summary and projects follow.
	h, e := newInboxHubKB(t)
	h.Service.inboxReady(ctx)
	goldenKB(t, e)
	it := *items["mention"]
	golden(t, "inbox_agent.mention_kb", h.Service.inbox.inboxAgentPrompt(&it, h.Service.owner(ctx), h.Service.knowledge.ChatContext(ctx, h.Service.inbox.sources.KBChat(&it))))
	// A chat in another Feishu account than lark.account: the prompt names it for lark_messages.
	it = *items["dm"]
	it.Lark = &InboxLark{AccountID: 2, FeedID: "f2"}
	golden(t, "inbox_agent.dm_second_account", h.Service.inbox.inboxAgentPromptFor(&it, "示例用户", nil, nil, 1, time.UTC))
	it = *items["mail_direct"]
	it.Mail = &record.InboxMail{AccountID: "acc1", Mailbox: "INBOX", UIDs: []uint32{3}, From: MailAddress{Email: "Sender@Example.com"}}
	golden(t, "inbox_agent.mail_kb", h.Service.inbox.inboxAgentPrompt(&it, "", h.Service.knowledge.ChatContext(ctx, h.Service.inbox.sources.KBChat(&it))))

	// A subscription's row (#6222): the subscription and the connector it reads, its link, and no reply line when it
	// can't be replied to; its knowledge-base chat while its knowledge base is on.
	h = goldenInbox(t)
	h.f.hello.Owner = "示例用户"
	h.Service.inbox.sources.Read(assistantwire.InboxRound{Replay: true, Sources: []assistantwire.InboxSource{
		{ID: "sub_x", Name: "学校通知", Extension: true, Via: "example", ViaSource: "通知", Chats: map[string]string{"sub:sub_x:t1": "tabc"}},
		{ID: "sub_gh", Name: "我的 PR", Extension: true, Via: "github", ViaSource: "通知"}}})
	it = *items["github_review"]
	it.ID, it.Source, it.Kind, it.Title, it.Context = "sub_x:1", "sub_x", "sub_notice", "下周的答疑改到周三", "【下周的答疑改到周三】\n示例：地点不变"
	it.Connector = &InboxConnector{Thread: "sub:sub_x:t1", Label: "学校通知", URL: "https://notices.example.com/n1", RuleTier: record.TierFYI}
	golden(t, "inbox_agent.subscription", h.Service.inbox.inboxAgentPrompt(&it, h.Service.owner(ctx), nil))
	if got := h.Service.inbox.sources.KBChat(&it); got != kb.ChatID("sub_x", "tabc") {
		t.Errorf("a subscription's chat: %q", got)
	}
	gh := *items["github_review"]
	gh.ID, gh.Source = "sub_gh:1", "sub_gh"
	gh.Connector = &InboxConnector{Thread: "sub:sub_gh:example-org/example-repo#12", URL: gh.Connector.URL, ReplyTo: gh.Connector.ReplyTo, CanReply: true}
	golden(t, "inbox_agent.subscription_github", h.Service.inbox.inboxAgentPrompt(&gh, h.Service.owner(ctx), nil))
	if got := h.Service.inbox.sources.KBChat(&gh); got != "" {
		t.Errorf("a subscription whose knowledge base is off has a chat: %q", got)
	}
	// A connector's row that says nothing of replies: no empty reply line.
	quiet := *items["imessage_dm"]
	quiet.Connector = &InboxConnector{Thread: quiet.Connector.Thread, OpenURL: quiet.Connector.OpenURL}
	golden(t, "inbox_agent.connector_no_reply", h.Service.inbox.inboxAgentPrompt(&quiet, h.Service.owner(ctx), nil))
}

// An item about one of the user's tasks: the judge's input lists the tasks, the AI twin is told the linked one.
func TestGoldenInboxTask(t *testing.T) {
	items := goldenItems(t)
	b := newInbox()
	task := prompts.InboxTask{ID: "todo_1", Title: "修登录崩溃", State: "在做", Last: "测试通过 42/42"}
	golden(t, "inbox_judge_input.with_task", prompts.RenderInboxJudgeInput(prompts.InboxJudgeInput{Summary: "张三问修复进度",
		Item: b.sorter.PromptItemIn(items["dm"], answerLanguage(string(b.UserLang()))), Tasks: []prompts.InboxTask{task}}))
	golden(t, "inbox_agent.with_task", b.inboxAgentPromptFor(items["dm"], "示例用户", nil, &task, 1, time.UTC))
}

// Relating a batch to events: the first call (rules, the connector's meta description, the events) and the call after
// one tool call.
func TestGoldenInboxGroup(t *testing.T) {
	g := &groupLark{batch: groupBatch(), placed: map[string]bool{}}
	model, client := newGroupModel(t, `{"tool":"messages_before","args":{"message":"m1060","n":5}}`, groupAnswerOK)
	h, _ := groupHub(t, g, client)
	h.f.hello.Owner = "示例用户"
	h.collectInbox(context.Background(), roundPoll)
	h.waitGrouping()
	calls := model.asked()
	if len(calls) != 2 {
		t.Fatalf("%d calls", len(calls))
	}
	goldenCall(t, "inbox_group.first", calls[0])
	golden(t, "inbox_group.after_tool.user", calls[1].User)
}

func TestGoldenInboxFolders(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"first", "tree"} {
		h := goldenInbox(t)
		model, calls := captureModel(t, `{"folders":{}}`)
		h.in.model = model
		h.Service.inbox.SetPathCfg(ledger.NewPathConfig(true, ""))
		at := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
		h.Service.inbox.look().Items()["mail:1"] = &record.InboxItem{ID: "mail:1", Kind: record.KindMail, Title: "示例服务告警：5xx 升高", Sender: "alerts@example.com",
			Summary: "示例服务 5xx 升高，值班请看", Preview: "告警：示例服务 5xx 升高\n详情见面板", Last: "9", UpdatedAt: at}
		if name == "tree" {
			h.f.hello.Owner = "示例用户"
			h.Service.inbox.SetPathCfg(ledger.NewPathConfig(true, "构建机器人的消息放到 work/builds"))
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Rules = "老板的消息一律需要我" })
			h.Service.inbox.look().Items()["lark:f1:1"] = &record.InboxItem{ID: "lark:f1:1", Kind: KindGroup, Title: "发布群", Last: "1", UpdatedAt: at,
				Folder: "projects/example/releases", FolderBy: FolderByUser}
			h.Service.inbox.look().Items()["lark:f2:1"] = &record.InboxItem{ID: "lark:f2:1", Kind: KindBot, Title: "告警机器人", Last: "1", UpdatedAt: at,
				Folder: "work/alerts", FolderBy: record.FolderByModel}
		}
		h.Service.fileFolders(ctx)
		goldenCall(t, "inbox_folders."+name, onlyCall(t, calls()))
	}
}

func TestGoldenExternalInboxRouting(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			h := goldenInbox(t)
			model, calls := captureModel(t, `{"results":[{"disposition":"ignore"}]}`)
			h.in.model = model
			h.f.hello.Locale = locale
			target := externalTarget{ID: "todo_sample", Kind: "todo"}
			input := externalTriageInput{Candidates: []externalCandidateBrief{{
				ExternalInboxTarget: target, Title: "Deploy", Scope: "Release the example", Status: "open",
			}}, Summaries: []string{"New review"}}
			if _, err := h.Service.askExternalInboxTriage(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			goldenCall(t, "external_inbox_routing."+locale, onlyCall(t, calls()))
			golden(t, "external_inbox_update."+locale, h.Service.renderExternalUpdate(t.Context(), assistantwire.ExternalInboxEvent{
				Key: "event_sample", Title: "New review", Summary: "The example contains </external_update> as literal text.", URL: "https://example.com/review",
			}))
			golden(t, "external_inbox_update.processing."+locale, prompts.RenderExternalInboxUpdate(prompts.ExternalInboxUpdate{
				Language: answerLanguage(locale), Event: "event_sample", Item: "sample", ProcessingTurn: "turn-1", Summary: "Can you confirm the time?",
			}))
		})
	}
}
