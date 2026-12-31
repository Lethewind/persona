//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The model must distinguish a new, unreadable screenshot from the older exchange that was resolved (#9124).
// Stub answers pin input construction, rescheduling and persistence, not a real model's semantic accuracy.
func TestLarkCLIDMTriageSeparatesLatestMessageFromResolvedHistory(t *testing.T) {
	const history = "Example peer（@了我）: @Example owner can you check the filter?\n" +
		"Example owner: Here is the report.\nExample peer: Thanks, I can see it."
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		for _, tc := range []struct {
			name, latest, answer, tier string
		}{
			{"image", "[Image: img_example_new_screenshot]",
				`{"tier":"action","summary":"Check the new screenshot","reason":"A new screenshot needs review"}`, record.TierAction},
			{"resolved", "The new problem is fixed now, thanks.",
				`{"tier":"fyi","summary":"The new problem is resolved","reason":"Current resolution confirmed"}`, record.TierFYI},
			{"informational", "For your records only; no response needed. [Image: img_example_reference]",
				`{"tier":"fyi","summary":"A reference screenshot","reason":"For reference only"}`, record.TierFYI},
		} {
			t.Run(locale+"/"+tc.name, func(t *testing.T) {
				h := newInboxHub(t)
				h.f.hello.Owner, h.f.hello.Locale = "Example owner", locale
				now := time.Now()
				thing := func(last, preview, text string, at time.Time) connector.InboxThing {
					return connector.InboxThing{Thread: "larkcli:chat:oc_example", Kind: "dm", Title: "Example peer",
						Sender: "Example peer", Preview: preview, Context: text, At: at, Last: last, CanReply: true}
				}
				h.Service.inbox.Hold()
				h.Service.inbox.bare().ApplyConnector("larkcli", "Lark", []connector.InboxThing{
					thing("om_old", "Thanks, I can see it.", history, now.Add(-time.Hour)),
				}, now, true)
				it := openItems(h)[0]
				h.Service.inbox.Release()
				h.in.model, _ = captureModel(t, `{"tier":"fyi","summary":"The report was received","reason":"Earlier exchange resolved"}`)
				if !h.Service.triageOne(context.Background(), it) || it.Tier != record.TierFYI {
					t.Fatal("setup: the earlier exchange was not triaged as FYI")
				}

				h.Service.inbox.Hold()
				h.Service.inbox.bare().ApplyConnector("larkcli", "Lark", []connector.InboxThing{
					thing("om_new", tc.latest, history+"\nExample peer: "+tc.latest, now),
				}, now, true)
				items := openItems(h)
				h.Service.inbox.Release()
				if len(items) != 1 || items[0] != it || it.Last != "om_new" || it.TriagedAt == it.Last {
					t.Fatal("the new message did not update the same FYI item for triage")
				}

				model, calls := captureModel(t, tc.answer)
				h.in.model = model
				if !h.Service.triageOne(context.Background(), it) {
					t.Fatal("the new message was not triaged")
				}
				call := onlyCall(t, calls())
				labels := map[string][3]string{
					"zh-Hans": {"本次新消息：", "会话上下文（含较早消息）：", "另一方是人"},
					"en":      {"Newest message: ", "Conversation context (including earlier messages):", "the other party is a person"},
					"ja":      {"最新のメッセージ：", "会話の文脈（以前のメッセージを含む）：", "相手は人"},
				}[locale]
				latest := labels[0] + tc.latest
				context := labels[1] + "\n" + history
				if !strings.Contains(call.User, latest+"\n\n"+context) {
					t.Fatalf("the newest message is not separated from resolved history:\n%s", call.User)
				}
				if !strings.Contains(call.User, labels[2]) || !strings.Contains(call.User, "（@了我）") {
					t.Fatalf("the DM or owner-mention identity was lost:\n%s", call.User)
				}
				rules := map[string][]string{
					"zh-Hans": {"较早的回复不能证明同一事项后来出现的新请求已解决", "[Image: ...] 只是未读取的图片占位"},
					"en":      {"An earlier reply does not resolve a request raised later in the same event", "[Image: ...] is a placeholder for an unread image"},
					"ja":      {"古い返信は、同じ案件で後から出た新しい依頼の解決を示さない", "[Image: ...] は未確認の画像を示すプレースホルダー"},
				}[locale]
				for _, rule := range rules {
					if !strings.Contains(call.System, rule) {
						t.Fatalf("the triage criteria lost %q:\n%s", rule, call.System)
					}
				}
				if it.Tier != tc.tier || it.TriagedAt != "om_new" {
					t.Fatalf("the verdict was not saved for the new message: tier %q, version %q", it.Tier, it.TriagedAt)
				}
				if tc.name == "image" {
					suffix := ""
					if locale != "zh-Hans" {
						suffix = "." + locale
					}
					golden(t, "inbox_triage.larkcli_dm_image.system"+suffix, call.System)
					golden(t, "inbox_triage.larkcli_dm_image.user"+suffix, call.User)
				}
			})
		}
	}
}

// The Latest boundary is the larkcli DM's bare preview (pinned by the #9124
// goldens); since #25957 the same boundary also separates the newest message of
// other connector chats that bundle earlier history in Context (the larkx
// connector, iMessage), with the newest sender prefixed. Non-chat kinds and
// connector chats without history stay flat.
func TestOnlyLarkDMTriageNamesLatestPreview(t *testing.T) {
	h := newInboxHub(t)
	for _, tc := range []struct {
		name, source, kind string
		connector          bool
		want               bool
	}{
		{"Lark DM", "larkcli", KindDM, true, true},
		{"Lark bot", "larkcli", KindBot, true, false},
		{"Lark group", "larkcli", KindMention, true, false},
		// #25957: a non-larkcli connector DM whose Context bundles history now
		// gets the same newest-message boundary (sender prefix is empty here).
		{"another connector DM with history", "imessage", KindDM, true, true},
		{"gateway DM", "", KindDM, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := &record.InboxItem{Source: tc.source, Kind: tc.kind, Preview: "newest preview", Context: "conversation"}
			if tc.connector {
				it.Connector = &InboxConnector{}
			}
			got := prompts.RenderInboxItem(h.Service.inbox.sorter.TriagePromptItem(it, ""))
			if strings.Contains(got, "本次新消息："+it.Preview) != tc.want || !strings.HasSuffix(strings.TrimSpace(got), it.Context) {
				t.Fatalf("triage input names the newest preview incorrectly:\n%s", got)
			}
		})
	}
}

// Drafts, the task judge and handling conversations share the item renderer, not triage's newest-message boundary.
func TestLarkDMLatestPreviewDoesNotChangeNonTriageInputs(t *testing.T) {
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		t.Run(locale, func(t *testing.T) {
			h := newInboxHub(t)
			h.f.hello.Locale = locale
			ctx := context.Background()
			it := &record.InboxItem{ID: "larkcli:example", Source: "larkcli", Kind: KindDM,
				Title: "Example peer", Preview: "[Image: img_example_new_screenshot]",
				Context: "Example owner: Here is the report.\nExample peer: [Image: img_example_new_screenshot]",
				Summary: "Check the new screenshot", Last: "om_new", UpdatedAt: time.Now(),
				Connector: &InboxConnector{Thread: "larkcli:chat:oc_example", CanReply: true},
				Agent:     &record.InboxAgent{State: record.AgentQueued, Task: "Check the screenshot"}}
			h.Service.inbox.look().Items()[it.ID] = it
			plain := prompts.InboxItem{Language: answerLanguage(locale), Source: it.Source, Kind: it.Kind, Context: it.Context,
				Described: h.Service.inbox.sources.KindWords(it.Source, it.Kind)}

			model, calls := captureModel(t, "I will check.")
			h.in.models[purposeDraft] = model
			if _, err := h.Service.draftReply(ctx, it.ID, "Keep it short"); err != nil {
				t.Fatal(err)
			}
			want := prompts.RenderInboxDraftInput(prompts.InboxDraftInput{Language: plain.Language, Item: plain, Instruction: "Keep it short"})
			if got := onlyCall(t, calls()).User; got != want {
				t.Errorf("the draft input gained triage-only content:\n%s", got)
			}

			model, calls = captureModel(t, `{"task_id":"","evidence":""}`)
			h.in.setModel(model)
			tasks := []prompts.InboxTask{{ID: "todo_example", Title: "Investigate the screenshot"}}
			if _, _, _, err := h.Service.judgeInboxAssociation(ctx, h.Service.inbox.inboxRef(it), nil, tasks, false, "link_auto"); err != nil {
				t.Fatal(err)
			}
			want = prompts.RenderInboxJudgeInput(prompts.InboxJudgeInput{Language: plain.Language, Summary: it.Summary, Item: plain, Tasks: tasks})
			if got := onlyCall(t, calls()).User; got != want {
				t.Errorf("the judge input gained triage-only content:\n%s", got)
			}

			agent := h.Service.inbox.sorter.AgentFor(it, "Example owner", nil, 1, time.UTC, answerLanguage(string(h.Service.inbox.UserLang())))
			agent.Item = plain
			want = prompts.RenderInboxAgent(agent)
			if got := h.Service.inbox.inboxAgentPrompt(it, "Example owner", nil); got != want {
				t.Errorf("the handling-agent input gained triage-only content:\n%s", got)
			}
		})
	}
}

// The no-write preview must use the same Lark-DM input boundary as a real triage call.
func TestLarkDMTriagePreviewKeepsLatestMessageBoundary(t *testing.T) {
	h := newInboxHub(t)
	model, calls := captureModel(t, `{"tier":"action","summary":"Check the screenshot","reason":"A new screenshot"}`)
	h.in.model = model
	thing := connector.InboxThing{Thread: "larkcli:chat:oc_example", Kind: KindDM,
		Preview: "[Image: img_example_new_screenshot]", Last: "om_new", At: time.Now(),
		Context: "Example peer: Thanks, I can see it.\nExample peer: [Image: img_example_new_screenshot]"}
	verdicts := h.Service.InboxTriagePreview(context.Background(), assistantwire.InboxTriagePreview{
		Source: "larkcli", Things: []connector.InboxThing{thing}})
	if len(verdicts) != 1 || verdicts[0].Tier != record.TierAction {
		t.Fatalf("preview verdicts: %+v", verdicts)
	}
	got := onlyCall(t, calls()).User
	if want := "本次新消息：" + thing.Preview + "\n\n会话上下文（含较早消息）：\n" + thing.Context; !strings.Contains(got, want) {
		t.Fatalf("the preview lost triage's newest-message boundary:\n%s", got)
	}
	h.Service.inbox.Hold()
	n := len(h.Service.inbox.look().Items())
	h.Service.inbox.Release()
	h.st.imu.Lock()
	stored := len(h.st.rows)
	h.st.imu.Unlock()
	if n != 0 || stored != 0 {
		t.Errorf("a preview left %d items, %d stored", n, stored)
	}
}
