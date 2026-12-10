//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func inboxTestNotificationText(prompt string) string {
	sourcePrefix := prompts.MessageSourceText("", inboxProcessingSource())
	if i := strings.Index(prompt, ": "+sourcePrefix); i >= 0 {
		prompt = prompt[:i+2] + prompt[i+2+len(sourcePrefix):]
	} else {
		prompt = strings.TrimPrefix(prompt, sourcePrefix)
	}
	text, _, _ := strings.Cut(prompt, "\n\n[Persona Inbox processing turn:")
	return text
}

func lastChain(h *inboxHub, it *InboxItem) InboxChainEntry {
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	return it.Chain[len(it.Chain)-1]
}

func TestInboxSuggestionRejectsSupersededProcessingTurn(t *testing.T) {
	h, _, it := handledHub(t)
	deliver := func() string {
		t.Helper()
		h.Service.inbox.mu.Lock()
		h.Service.inbox.tell(it, inboxNote{Name: prompts.NoteNewMessages, Text: "A new message"}, true, time.Now())
		h.Service.inbox.mu.Unlock()
		h.Service.deliverNotes(t.Context(), it)
		h.Service.inbox.mu.Lock()
		turn := it.Agent.ProcessingTurn
		h.Service.inbox.mu.Unlock()
		if turn == "" || !strings.Contains(strings.Join(h.f.sentToAgents(), "\n"), fmt.Sprintf("processing_turn: %q", turn)) {
			t.Fatal("processing prompt did not carry its write precondition")
		}
		return turn
	}

	first, latest := deliver(), deliver()
	if first == latest {
		t.Fatal("second delivery reused the first processing turn")
	}
	h.Service.inbox.mu.Lock()
	listed := it.listed()
	h.Service.inbox.mu.Unlock()
	if listed.Agent.ProcessingTurn != "" {
		t.Fatal("listed Inbox item exposed the internal processing turn")
	}

	for _, args := range []string{
		fmt.Sprintf(`{"processing_turn":%q,"recap":"Current recap","follow":{"who":"Current contact","next":"Check response","check_in":"1h"}}`, latest),
		fmt.Sprintf(`{"processing_turn":%q,"kind":"reply","text":"Current reply"}`, latest),
	} {
		if _, err := h.Service.runTool(t.Context(), "server", "s1", "inbox_suggest", json.RawMessage(args)); err != nil {
			t.Fatal(err)
		}
	}
	h.Service.inbox.mu.Lock()
	before := string(itemState(it))
	h.Service.inbox.mu.Unlock()
	for _, args := range []string{
		fmt.Sprintf(`{"processing_turn":%q,"kind":"reply","text":"Old reply","recap":"Old recap"}`, first),
		fmt.Sprintf(`{"processing_turn":%q,"recap":"Old recap","follow":{"who":"Old contact","next":"Check again","check_in":"2h"}}`, first),
		`{"recap":"Unidentified recap"}`,
	} {
		if _, err := h.Service.runTool(t.Context(), "server", "s1", "inbox_suggest", json.RawMessage(args)); !errors.Is(err, errStaleInboxTurn) {
			t.Fatalf("expected stale turn refusal for %s, got %v", args, err)
		}
	}
	_, err := h.Service.runTool(t.Context(), "server", "s1", "inbox_draft", json.RawMessage(fmt.Sprintf(`{"processing_turn":%q,"text":"Old legacy draft"}`, first)))
	if !errors.Is(err, errStaleInboxTurn) {
		t.Fatalf("expected legacy draft tool to refuse a stale turn, got %v", err)
	}
	h.Service.inbox.mu.Lock()
	after := string(itemState(it))
	h.Service.inbox.mu.Unlock()
	if after != before {
		t.Fatal("a refused call changed the current Inbox item")
	}
}

// From a suggestion to a confirmed reply: the suggestion has a version, the old apps see it as the draft, a stale
// version is refused, the edited text is what goes out (once), the event stays open waiting for the other side and
// the conversation is told; the source then saying "replied" is Persona's own message, not the user's.
func TestInboxSuggestionConfirmReply(t *testing.T) {
	h, lark, it := handledHub(t)
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"可以，周四给你","note":"上次报价 10 月","recap":"张三要报价，等你定"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	l := it.listed()
	h.Service.inbox.mu.Unlock()
	if l.Suggestion == nil || l.Suggestion.Version != 1 || l.Suggestion.Kind != SuggestReply || l.Status != StatusAction ||
		l.Handling.State != HandlingDone || l.Recap != "张三要报价，等你定" || l.Agent.State != AgentDrafted || l.Agent.Draft != "可以，周四给你" ||
		l.Agent.Note != "上次报价 10 月" {
		t.Fatalf("listed: %+v / %+v / %+v", l.Suggestion, l.Handling, l.Agent)
	}
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"可以，周四下班前给你"}`); err != nil {
		t.Fatal(err)
	}
	code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
	if code != 409 || out["code"] != "suggestion_stale" || out["item"].(map[string]any)["suggestion"].(map[string]any)["version"] != float64(2) {
		t.Fatalf("stale: %d %v", code, out)
	}
	if len(lark.got) != 0 {
		t.Fatal("a stale suggestion went out")
	}
	code, out = suggestionCall(t, h, it.ID, `{"version":2,"action":"confirm","text":"可以，周五上午给你"}`)
	if code != 200 || out["status"] != StatusWorking || out["handling"].(map[string]any)["state"] != HandlingWaiting || out["done_at"] != nil ||
		out["suggestion"] != nil {
		t.Fatalf("confirm: %d %v", code, out)
	}
	if len(lark.got) != 1 || lark.got[0].Text != "可以，周五上午给你" {
		t.Fatalf("sent: %+v", lark.got)
	}
	h.Service.inbox.mu.Lock()
	kinds := chainKinds(it)
	confirmed := it.Chain[len(it.Chain)-3]
	h.Service.inbox.mu.Unlock()
	if kinds[len(kinds)-3] != ChainConfirmed || kinds[len(kinds)-2] != ChainSent || kinds[len(kinds)-1] != ChainWaiting || !confirmed.Edited || confirmed.Detail != "可以，周五上午给你" ||
		confirmed.Text != "你确认了（改过文字）" {
		t.Fatalf("chain: %v %+v", kinds, confirmed)
	}
	toldConv(t, h, "已经发出")
	// The same confirmation again (another device): stale, nothing more goes out.
	if code, _ := suggestionCall(t, h, it.ID, `{"version":2,"action":"confirm"}`); code != 409 || len(lark.got) != 1 {
		t.Fatalf("again: %d, sent %d", code, len(lark.got))
	}

	// The plugin says the chat's newest message is mine: Persona's own, the event waits on.
	done := larkDM("f1", "100", "100", 1, time.Now(), "周五前能给报价吗？")
	done.Done = connector.DoneReplied
	lark.things = []connector.InboxThing{done}
	collectAndAdmit(h)
	h.Service.inbox.mu.Lock()
	open, state := it.open(), it.Handling.State
	h.Service.inbox.mu.Unlock()
	if !open || state != HandlingWaiting {
		t.Fatalf("Persona's own reply filed it: open %v, %s", open, state)
	}

	// The other side answers: one received entry, sent into the same conversation.
	h.Service.inbox.mu.Lock()
	sentBefore := len(h.f.agentSent)
	h.Service.inbox.mu.Unlock()
	lark.things = []connector.InboxThing{larkDM("f1", "100", "102", 2, time.Now(), "周五前能给报价吗？", "好的，等你")}
	collectAndAdmit(h)
	h.Service.handInbox(context.Background())
	all := toldConv(t, h, "好的，等你")
	h.Service.inbox.mu.Lock()
	if it.Handling.State != HandlingLooking || it.Agent.SessionID != "s1" || it.Chain[len(it.Chain)-1].Kind != ChainReceived {
		t.Fatalf("after the other side's answer: %+v %v", it.Handling, chainKinds(it))
	}
	h.Service.inbox.mu.Unlock()
	if strings.Count(all, "有了新消息") != 1 || sentBefore == 0 {
		t.Fatalf("told: %s", all)
	}

	// Now the user replies in Feishu themselves: filed (replied), the conversation told to stop.
	self := larkDM("f1", "100", "102", 2, time.Now(), "好的，等你")
	self.Done = connector.DoneReplied
	lark.things = []connector.InboxThing{self}
	collectAndAdmit(h)
	h.Service.handInbox(context.Background())
	toldConv(t, h, "自己回复了")
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if it.open() || it.DoneBy != "replied" || it.Chain[len(it.Chain)-1].Kind != ChainSelfReplied {
		t.Fatalf("self reply: %v %q %v", it.open(), it.DoneBy, chainKinds(it))
	}
}

// Reject and Say something hand it back to the conversation (a turn); instruct needs words.
func TestInboxSuggestionRejectInstruct(t *testing.T) {
	h, _, it := handledHub(t)
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"好的"}`); err != nil {
		t.Fatal(err)
	}
	code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"reject"}`)
	if code != 200 || out["suggestion"] != nil || out["handling"].(map[string]any)["state"] != HandlingLooking || out["status"] != StatusWorking {
		t.Fatalf("reject: %d %v", code, out)
	}
	if e := lastChain(h, it); e.Kind != ChainRejected {
		t.Fatalf("chain: %+v", e)
	}
	toldConv(t, h, "驳回了你的建议")
	if code, _ := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 409 {
		t.Fatalf("a rejected suggestion confirmed: %d", code)
	}
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"周四"}`); err != nil {
		t.Fatal(err)
	}
	if code, _ := suggestionCall(t, h, it.ID, `{"version":2,"action":"instruct"}`); code != 400 {
		t.Fatalf("instruct without words: %d", code)
	}
	code, out = suggestionCall(t, h, it.ID, `{"version":2,"action":"instruct","text":"别这么回，先问时间"}`)
	if code != 200 || out["suggestion"] != nil {
		t.Fatalf("instruct: %d %v", code, out)
	}
	if e := lastChain(h, it); e.Kind != ChainInstructed || e.Detail != "别这么回，先问时间" || e.Text != "你说：别这么回，先问时间" {
		t.Fatalf("chain: %+v", e)
	}
	toldConv(t, h, "别这么回，先问时间")
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if it.Agent.State != AgentRunning || it.Agent.Wake { // delivered: a turn is on
		t.Fatalf("agent: %+v", it.Agent)
	}
}

// A send that fails leaves the event Needs you with its suggestion and explicit uncertain result, not a false
// not-sent card. This source's unclassified error does not establish that a retry is safe.
func TestInboxSuggestionSendFails(t *testing.T) {
	h, _, it := handledHub(t)
	h.in.mu.Lock()
	h.in.conns = []connector.Connector{&failingReplier{}}
	h.in.mu.Unlock()
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"好的"}`); err != nil {
		t.Fatal(err)
	}
	code, _ := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
	if code == 200 {
		t.Fatal("a failed send answered 200")
	}
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if it.Suggestion == nil || it.Suggestion.Version != 1 || it.Suggestion.Text != "好的" || it.Handling.State != HandlingFailed || it.status() != StatusAction || !it.open() ||
		it.Chain[len(it.Chain)-1].Kind != ChainFailed || it.Handling.Error != "发送没有成功" {
		t.Fatalf("after the failure: %+v %+v %v", it.Suggestion, it.Handling, chainKinds(it))
	}
	if a := suggestionAttempt(it, 1); a == nil || a.Status != suggestionUnknown || a.Retryable {
		t.Fatalf("unclassified failure was treated as safely retryable: %+v", a)
	}
}

type failingReplier struct{ extensionLark }

func (c *failingReplier) Reply(context.Context, connector.InboxReply) error {
	return errors.New("example failure")
}

// An answer-only device (the watch) confirms a reply or a conclusion as text, nothing else.
func TestInboxSuggestionWatch(t *testing.T) {
	h, lark, it := handledHub(t)
	if _, err := suggestTool(t, h, `{"kind":"agent","text":"查一下报价单"}`); err != nil {
		t.Fatal(err)
	}
	if code, _ := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`, roleAnswer); code != 403 {
		t.Fatalf("watch starts an agent: %d", code)
	}
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"好的"}`); err != nil {
		t.Fatal(err)
	}
	if code, _ := suggestionCall(t, h, it.ID, `{"version":2,"action":"reject"}`, roleAnswer); code != 403 {
		t.Fatalf("watch rejects: %d", code)
	}
	if code, _ := suggestionCall(t, h, it.ID, `{"version":2,"action":"confirm","text":"/agent 帮我查"}`, roleAnswer); code != 403 {
		t.Fatalf("watch posts /agent: %d", code)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":2,"action":"confirm"}`, roleAnswer); code != 200 || len(lark.got) != 1 {
		t.Fatalf("watch confirms a reply: %d %v", code, out)
	}
}

func TestInboxChatSuggestionTargetChanged(t *testing.T) {
	h, lark, it := handledHub(t)
	const draft = "I can send the estimate Thursday."
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"`+draft+`"}`); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/inbox/" + it.ID
	_, before := inboxCall(t, h.routes(), "GET", path, "")
	if g := before["suggestion"].(map[string]any); g["target_stale"] == true {
		t.Fatalf("fresh draft marked outdated: %v", g)
	}

	h.Service.inbox.mu.Lock()
	it.Last = "101"
	h.Service.inbox.mu.Unlock()

	checkDraft := func(item map[string]any) {
		t.Helper()
		g := item["suggestion"].(map[string]any)
		if g["version"] != float64(1) || g["text"] != draft || g["target_stale"] != true {
			t.Errorf("outdated draft lost its text, version, or target state: %v", g)
		}
		if _, ok := g["source_of"]; ok {
			t.Error("the public suggestion exposed its private target binding")
		}
		if actions := g["actions"].([]any); len(actions) != 1 || actions[0] != "reject" {
			t.Errorf("outdated draft offers a send action: %v", actions)
		}
	}
	for _, clientID := range []string{"9c965e72-cb2c-46ee-a004-ff884c144a97", "6bc2cbce-6de7-4d25-9e5e-bfe85fb881af"} {
		code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm","client_id":"`+clientID+`"}`)
		if code != 409 || out["code"] != "reply_target_changed" || out["delivered"] != "none" || out["retryable"] != false {
			t.Errorf("confirm after a new chat message: HTTP %d %v", code, out)
		}
		checkDraft(out["item"].(map[string]any))
	}
	_, listed := inboxCall(t, h.routes(), "GET", path, "")
	checkDraft(listed)
	if len(lark.got) != 0 {
		t.Fatalf("outdated confirmations called the connector: %+v", lark.got)
	}

	const second = "I can send the revised estimate Friday."
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"`+second+`"}`); err != nil {
		t.Fatal(err)
	}
	code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
	if code != 409 || out["code"] != "suggestion_stale" || len(lark.got) != 0 {
		t.Fatalf("confirm after genuine replacement: HTTP %d %v, sends %+v", code, out, lark.got)
	}
	if g := out["item"].(map[string]any)["suggestion"].(map[string]any); g["version"] != float64(2) || g["text"] != second || g["target_stale"] == true {
		t.Fatalf("replacement draft: %v", g)
	}
	code, out = suggestionCall(t, h, it.ID, `{"version":2,"action":"confirm"}`)
	if code != 200 || len(lark.got) != 1 || lark.got[0].Text != second {
		t.Fatalf("send the redraft: HTTP %d %v, sends %+v", code, out, lark.got)
	}
}

func TestInboxChatSuggestionTargetChangesWhileConfirming(t *testing.T) {
	h, lark, it := handledHub(t)
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Thursday works for me."}`); err != nil {
		t.Fatal(err)
	}
	// A new message joins after the attempt is reserved and before the reply reaches the connector.
	h.Service.inbox.replies.Store(it.ID, &inboxReply{beforeLock: func() {
		h.Service.inbox.mu.Lock()
		it.Last = "101"
		h.Service.inbox.mu.Unlock()
	}})
	code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm","text":"Thursday morning works for me."}`)
	if code != 409 || out["code"] != "reply_target_changed" || out["delivered"] != "none" || out["retryable"] != false || len(lark.got) != 0 {
		t.Fatalf("confirm during a chat update: HTTP %d %v, sends %+v", code, out, lark.got)
	}
	item := out["item"].(map[string]any)
	if g := item["suggestion"].(map[string]any); g["target_stale"] != true || g["version"] != float64(1) {
		t.Fatalf("same-version draft after the conflict: %v", g)
	}
	if a := item["suggestion_attempts"].([]any)[0].(map[string]any); a["status"] != "failed" || a["code"] != "reply_target_changed" ||
		a["retryable"] != false || a["text"] != "Thursday morning works for me." {
		t.Fatalf("interrupted send attempt: %v", a)
	}
}

// Reading the latest of two unread mails can leave the older one as the item's only unread UID. The suggestion still
// answers the mail it was written for: refuse its confirmation rather than silently replying to the older one (#5471).
func TestInboxMailSuggestionTargetReadRace(t *testing.T) {
	h, _, it := handledHub(t)
	mail := &fakeMail{}
	h.in.mail = mail
	h.Service.inbox.mu.Lock()
	it.Source, it.Account, it.Lark, it.Last = "mail", "a1", nil, "89"
	it.Mail = &InboxMail{AccountID: "a1", Mailbox: "INBOX", UIDs: []uint32{88, 89}, Thread: mailThread("合同续签")}
	h.Service.inbox.mu.Unlock()
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"可以续签"}`); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	h.Service.inbox.applyMail(assistantwire.InboxMailAccount{ID: "a1", Email: "me@example.com"}, []assistantwire.InboxMailSummary{
		{UID: 88, Subject: "合同续签", Date: now.Add(-2 * time.Hour).Format(time.RFC3339)},
		{UID: 89, Subject: "合同续签", Seen: true, Date: now.Add(-time.Hour).Format(time.RFC3339)},
	}, now)
	if got := it.Mail.UIDs; len(got) != 1 || got[0] != 88 {
		t.Fatalf("the read sync did not reduce the thread to the older unread mail: %v", got)
	}
	code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
	if code != 409 || out["code"] != "mail_reply_target_changed" || out["delivered"] != "none" || out["retryable"] != false || len(mail.sent) != 0 {
		t.Fatalf("a changed target: code %d, %v, sends %+v", code, out, mail.sent)
	}
	if g := out["item"].(map[string]any)["suggestion"].(map[string]any); g["target_stale"] == true {
		t.Fatalf("mail conflict was marked as an outdated chat draft: %v", g)
	}
}

// A suggestion stored before reply targets were bound cannot be made safe by looking at the item after a read sync.
// Both the processing conversation's and a handed-off conversation's confirmation refuse it without sending (#5471).
func TestInboxMailPreUpgradeSuggestionTarget(t *testing.T) {
	for _, handed := range []bool{false, true} {
		name := "processing"
		if handed {
			name = "handed off"
		}
		t.Run(name, func(t *testing.T) {
			h, _, it := handledHub(t)
			mail := &fakeMail{}
			h.in.mail = mail
			h.Service.inbox.mu.Lock()
			it.Source, it.Account, it.Lark, it.Last = "mail", "a1", nil, "89"
			it.Mail = &InboxMail{AccountID: "a1", Mailbox: "INBOX", UIDs: []uint32{88, 89}, Thread: mailThread("合同续签")}
			g := &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "可以续签", At: time.Now()} // no MailTarget: stored before the upgrade
			if handed {
				g.Conversation = &SessionRef{MachineID: "server", SessionID: "handoff"}
			}
			it.Suggestion = g
			h.Service.inbox.mu.Unlock()

			now := time.Now()
			h.Service.inbox.applyMail(assistantwire.InboxMailAccount{ID: "a1", Email: "me@example.com"}, []assistantwire.InboxMailSummary{
				{UID: 88, Subject: "合同续签", Date: now.Add(-2 * time.Hour).Format(time.RFC3339)},
				{UID: 89, Subject: "合同续签", Seen: true, Date: now.Add(-time.Hour).Format(time.RFC3339)},
			}, now)
			code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
			if code != 409 || out["code"] != "mail_reply_target_changed" || len(mail.sent) != 0 {
				t.Fatalf("an unbound target: code %d, %v, sends %+v", code, out, mail.sent)
			}
		})
	}
}

// Conclusions: FYI lists it there with the conclusion until Got it; Done files it at once.
func TestInboxSuggestionConclusion(t *testing.T) {
	h, _, it := handledHub(t)
	if _, err := suggestTool(t, h, `{"kind":"conclusion","text":"周报里你的两项都按计划","outcome":"fyi"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	st, tier, last := it.status(), it.Tier, it.Chain[len(it.Chain)-1]
	// One stored with a link before is listed without it: a conclusion expands inline.
	it.Chain = append(it.Chain, InboxChainEntry{Kind: ChainConcluded, Link: &InboxChainLink{Type: LinkSession, SessionID: "s1"}})
	listed := it.listed().Chain
	it.Chain = it.Chain[:len(it.Chain)-1]
	h.Service.inbox.mu.Unlock()
	if st != StatusFYI || tier != TierFYI || last.Kind != ChainConcluded || last.Link != nil || last.Detail != "周报里你的两项都按计划" ||
		listed[len(listed)-1].Link != nil {
		t.Fatalf("fyi: %s %s %+v / %+v", st, tier, last, listed[len(listed)-1])
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 200 || out["done_by"] != "user" {
		t.Fatalf("知道了: %d %v", code, out)
	}

	h2, _, it2 := handledHub(t)
	if _, err := h2.Service.runTool(context.Background(), "server", "s1", "inbox_suggest", json.RawMessage(`{"kind":"conclusion","text":"只是通知","outcome":"done"}`)); err != nil {
		t.Fatal(err)
	}
	h2.Service.inbox.mu.Lock()
	defer h2.Service.inbox.mu.Unlock()
	if it2.open() || it2.DoneBy != doneByManager || it2.Chain[len(it2.Chain)-1].Kind != ChainDone {
		t.Fatalf("done: %v %q %v", it2.open(), it2.DoneBy, chainKinds(it2))
	}
}

// A handback suggestion: confirming runs nothing, it goes back to the conversation as an instruction.
func TestInboxSuggestionHandback(t *testing.T) {
	h, lark, it := handledHub(t)
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"先问张三再回客户","handback":true}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	draft := it.Agent.Draft
	h.Service.inbox.mu.Unlock()
	if draft != "" {
		t.Fatalf("a handback is no draft for the old apps: %q", draft)
	}
	if code, _ := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 200 || len(lark.got) != 0 {
		t.Fatalf("handback: %d, sent %d", code, len(lark.got))
	}
	toldConv(t, h, "交回给你去做")
}

// The suggestion tool only works in an event's conversation, and refuses blanks and unknown kinds.
func TestInboxSuggestionToolRules(t *testing.T) {
	h, _, _ := handledHub(t)
	for _, args := range []string{`{"kind":"reply","text":"【时间】给你"}`, `{"kind":"nope","text":"x"}`, `{"kind":"reply"}`, `{}`,
		`{"kind":"conclusion","text":"x","outcome":"later"}`} {
		if _, err := suggestTool(t, h, args); err == nil {
			t.Errorf("%s accepted", args)
		}
	}
	if _, err := h.Service.runTool(context.Background(), "server", "other", "inbox_suggest", json.RawMessage(`{"kind":"reply","text":"x"}`)); err == nil {
		t.Fatal("another conversation's suggestion accepted")
	}
	if out, err := suggestTool(t, h, `{"recap":"只更新总结"}`); err != nil || !strings.Contains(out, "recap") {
		t.Fatalf("recap only: %s %v", out, err)
	}
}

// A late suggestion on a filed item is refused without changing anything; a recap alone is still kept.
func TestInboxSuggestionOnFiledItem(t *testing.T) {
	h, _, it := handledHub(t)
	done := time.Now().Add(-time.Minute).UTC()
	h.Service.inbox.mu.Lock()
	h.Service.inbox.file(it, done, "user")
	it.Recap = "Before filing"
	before := string(itemState(it))
	h.Service.inbox.mu.Unlock()

	assertUnchanged := func(t *testing.T) {
		t.Helper()
		h.Service.inbox.mu.Lock()
		after := string(itemState(it))
		h.Service.inbox.mu.Unlock()
		if after != before {
			t.Fatalf("the filed item changed:\nbefore: %s\nafter:  %s", before, after)
		}
	}
	for _, kind := range []string{SuggestReply, SuggestAgent, SuggestConclusion} {
		t.Run(kind, func(t *testing.T) {
			args := fmt.Sprintf(`{"kind":%q,"text":"A late suggestion","recap":"Must not replace the recap"}`, kind)
			if _, err := suggestTool(t, h, args); !errors.Is(err, errSuggestFiled) {
				t.Fatalf("filed item accepted %s: %v", kind, err)
			}
			assertUnchanged(t)
		})
	}
	if _, err := h.Service.runTool(context.Background(), "server", "s1", "inbox_draft", json.RawMessage(`{"text":"A late draft"}`)); !errors.Is(err, errSuggestFiled) {
		t.Fatalf("inbox_draft on a filed item: %v", err)
	}
	assertUnchanged(t)

	if out, err := suggestTool(t, h, `{"recap":"After filing"}`); err != nil || out != "The recap is updated." {
		t.Fatalf("recap only on a filed item: %q %v", out, err)
	}
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if it.Recap != "After filing" || it.DoneAt == nil || !it.DoneAt.Equal(done) {
		t.Fatalf("recap only: recap %q, done at %v", it.Recap, it.DoneAt)
	}
}

// An old draft (stored before suggestions) is listed as a reply suggestion, version 1, and can be confirmed.
func TestInboxLegacyDraftIsASuggestion(t *testing.T) {
	h := agentHub(t)
	lark := &extensionLark{}
	h.addConnector(lark, true)
	at := time.Now().Add(-time.Hour)
	it := &InboxItem{ID: "lark:f9:1", Source: "lark", Kind: KindDM, Last: "1", Tier: TierAction, UpdatedAt: at, Lark: &InboxLark{FeedID: "f9"},
		Agent: &InboxAgent{State: AgentDrafted, Draft: "旧草稿", Note: "依据", SessionID: "old", MachineID: "server", DraftedAt: &at}}
	h.Service.inbox.mu.Lock()
	h.Service.inbox.items[it.ID] = it
	l := it.listed()
	h.Service.inbox.mu.Unlock()
	if l.Suggestion == nil || l.Suggestion.Version != 1 || l.Suggestion.Text != "旧草稿" || l.Handling == nil || l.Handling.State != HandlingDone ||
		l.Agent.Draft != "旧草稿" {
		t.Fatalf("listed: %+v %+v", l.Suggestion, l.Handling)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 200 || len(lark.got) != 1 || lark.got[0].Text != "旧草稿" ||
		out["handling"].(map[string]any)["state"] != HandlingWaiting {
		t.Fatalf("confirm: %d %v", code, out)
	}
}

// The manager restarted while a conversation was being started: the event's id finds it, nothing starts again.
// One whose conversation is gone gets a new one that carries the recap and the chain.
func TestInboxConversationResumes(t *testing.T) {
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	// Drive recovery passes explicitly below, including after delivery discovers the missing conversation.
	h.Service.inbox.handing.Lock()
	defer h.Service.inbox.handing.Unlock()
	cfg := InboxAgentConfig{Enabled: true}
	old := time.Now().Add(-10 * time.Minute)
	it := actionItem("lark:f1:11", time.Now())
	it.Agent = &InboxAgent{State: AgentRunning, StartedAt: &old, Task: "看看"}
	h.Service.inbox.items[it.ID] = it
	h.Service.originSet(context.Background(), "server", "s-found", OriginInbox, it.ID, "")
	h.f.setSessions("server", proto.Session{SessionID: "s-found", Status: proto.StatusIdle})
	h.Service.sweepInboxAgents(context.Background(), cfg, time.Now())
	if it.Agent.State != AgentQueued {
		t.Fatalf("an orphaned start: %+v", it.Agent)
	}
	starts := h.f.startCount()
	h.Service.startInboxAgents(context.Background(), cfg)
	if it.Agent.SessionID != "s-found" || h.f.startCount() != starts {
		t.Fatalf("not taken back: %+v (starts %d → %d)", it.Agent, starts, h.f.startCount())
	}

	// Its conversation is gone (the machine answers without it): a waking note starts a new one, with where it got to.
	it.Recap = "已经查到合入了"
	h.Service.inbox.mu.Lock()
	h.Service.inbox.tell(it, inboxNote{Name: prompts.NoteInstructed, Text: "再看看分支"}, true, time.Now())
	h.Service.inbox.mu.Unlock()
	h.f.setSessions("server")
	h.f.mu.Lock()
	h.f.failSend = fmt.Errorf("no such session")
	h.f.mu.Unlock()
	h.Service.deliverNotes(context.Background(), it)
	if it.Agent.SessionID != "" || !it.Agent.lost("s-found") || it.Agent.State != AgentQueued {
		t.Fatalf("gone: %+v", it.Agent)
	}
	h.f.mu.Lock()
	h.f.failSend = nil
	h.f.mu.Unlock()
	h.originsForget(t, "s-found")
	h.Service.startInboxAgents(context.Background(), cfg)
	if it.Agent.SessionID == "" || it.Agent.SessionID == "s-found" {
		t.Fatalf("no new conversation: %+v", it.Agent)
	}
	first := h.f.lastSend(t)["text"].(string)
	for _, want := range []string{"原来处理它的那段对话不在了", "已经查到合入了", "再看看分支"} {
		if !strings.Contains(first, want) {
			t.Errorf("the new conversation's first message lacks %q:\n%s", want, first)
		}
	}
}

// originsForget drops a conversation's origin (it is gone from the machine).
func (h *inboxHub) originsForget(t *testing.T, sid string) {
	t.Helper()
	h.Service.origins.mu.Lock()
	delete(h.Service.origins.m, sid)
	h.Service.origins.mu.Unlock()
}

// An Agent the event's conversation starts: the chain links it, the event is In progress (Agent is working).
func TestInboxConversationStartsAnAgent(t *testing.T) {
	h, _, it := handledHub(t)
	h.Service.inboxAgentStarted(context.Background(), "s1", "box", "s-sub", "查构建失败的原因")
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	e := it.Chain[len(it.Chain)-1]
	if e.Kind != ChainAgent || e.Link == nil || e.Link.SessionID != "s-sub" || e.Link.MachineID != "box" || e.Text != "开了子会话：查构建失败的原因" ||
		it.Handling.State != HandlingAgent || it.status() != StatusWorking {
		t.Fatalf("%+v %+v", e, it.Handling)
	}
}

// Filing an event being handled tells its conversation to stop.
func TestInboxFilingStopsTheConversation(t *testing.T) {
	h, _, it := handledHub(t)
	if code, _ := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/done", `{"done":true}`); code != 200 {
		t.Fatal(code)
	}
	toldConv(t, h, "标了已处理")
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if it.Handling.State != HandlingDone || it.Suggestion != nil {
		t.Fatalf("%+v", it.Handling)
	}
}

// Urgent: Needs you at once while the manager prepares, the suggestion lands on it.
func TestInboxUrgentStaysNeedsYou(t *testing.T) {
	h, _, it := handledHub(t)
	h.Service.inbox.mu.Lock()
	it.Urgent = true
	st := it.status()
	h.Service.inbox.mu.Unlock()
	if st != StatusAction {
		t.Fatalf("urgent while looking: %s", st)
	}
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"马上看"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if it.status() != StatusAction || it.Suggestion == nil {
		t.Fatal("no suggestion on the urgent event")
	}
}

// New messages into an event waiting for the other side: a turn that only updates the recap goes back to waiting; a
// turn that ends with nothing while a suggestion stands keeps the suggestion.
func TestInboxRecapOnlyTurnGoesBack(t *testing.T) {
	h, _, it := handledHub(t)
	now := time.Now()
	h.Service.inbox.mu.Lock()
	h.Service.inbox.setHandling(it, HandlingWaiting, "", now)
	it.Last, it.TriagedAt = "101", "101"
	h.Service.inbox.mu.Unlock()
	h.Service.inbox.escalate(now.Add(-time.Hour), now)
	if _, err := suggestTool(t, h, `{"recap":"对方只说了谢谢"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	state, recap := it.Handling.State, it.Recap
	h.Service.inbox.mu.Unlock()
	if state != HandlingWaiting || recap != "对方只说了谢谢" {
		t.Fatalf("after a recap-only turn: %s %q", state, recap)
	}

	if _, err := suggestTool(t, h, `{"kind":"reply","text":"好的"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	it.Last, it.TriagedAt = "102", "102"
	h.Service.inbox.mu.Unlock()
	h.Service.inbox.escalate(now.Add(-time.Hour), now)
	started := time.Now().Add(-2 * time.Minute)
	h.Service.inbox.mu.Lock()
	it.Agent.StartedAt, it.Agent.Wake, it.Agent.Pending = &started, false, nil
	h.Service.inbox.mu.Unlock()
	h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
	h.Service.sweepInboxAgents(context.Background(), InboxAgentConfig{}, time.Now())
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if it.Suggestion == nil || it.Handling.State != HandlingDone || it.status() != StatusAction {
		t.Fatalf("the standing suggestion was dropped: %+v %+v", it.Suggestion, it.Handling)
	}
}

// tellingLocks counts the per-item delivery locks kept.
func tellingLocks(h *inboxHub) int {
	n := 0
	h.Service.inbox.telling.Range(func(any, any) bool { n++; return true })
	return n
}

// An item delivered to, then forgotten (its source's data deleted, or done past inboxForget), takes its delivery lock
// with it: the locks do not pile up for the life of the hub, and a late delivery to a forgotten item leaves none.
func TestInboxForgottenItemsDropTheirDeliveryLocks(t *testing.T) {
	h := agentHub(t)
	ctx := context.Background()
	const n = 6
	old := time.Now().Add(-inboxForget - time.Hour)
	var items []*InboxItem
	for i := range n {
		it := actionItem(fmt.Sprintf("x%d", i), time.Now())
		it.Source = "gone"
		it.Agent = &InboxAgent{State: AgentRunning, MachineID: "server", SessionID: fmt.Sprintf("s%d", i), Task: "查 1013 是否合入"}
		h.Service.inbox.mu.Lock()
		h.Service.inbox.items[it.ID] = it
		h.Service.inbox.tell(it, inboxNote{Name: prompts.NoteInstructed, Text: "再看看分支"}, false, time.Now())
		h.Service.inbox.mu.Unlock()
		h.Service.deliverNotes(ctx, it)
		items = append(items, it)
	}
	if got := tellingLocks(h); got != n {
		t.Fatalf("%d delivery locks after %d deliveries", got, n)
	}
	// Half are settled long ago (and stored so: their rows stay as history): the next round forgets them.
	h.Service.inbox.mu.Lock()
	for _, it := range items[:n/2] {
		it.Source, it.DoneAt = "kept", &old
	}
	h.Service.inbox.mu.Unlock()
	h.Service.saveInbox(ctx, items[:n/2])
	h.collectInbox(ctx, roundPoll)
	h.Service.inbox.mu.Lock()
	for _, it := range items[:n/2] {
		if h.Service.inbox.items[it.ID] != nil {
			h.Service.inbox.mu.Unlock()
			t.Fatalf("%s not forgotten", it.ID)
		}
	}
	h.Service.inbox.mu.Unlock()
	if got := tellingLocks(h); got != n-n/2 {
		t.Fatalf("%d delivery locks after the round forgot %d of %d", got, n/2, n)
	}
	// The rest go with their source's data.
	if got, err := h.Service.InboxForget(ctx, "gone"); err != nil || got != n-n/2 {
		t.Fatalf("forget: %d %v", got, err)
	}
	if got := tellingLocks(h); got != 0 {
		t.Fatalf("%d delivery locks after every item was forgotten", got)
	}
	// A delivery still on its way to a forgotten item sends nothing and keeps no lock.
	sentCount := func() int { h.f.mu.Lock(); defer h.f.mu.Unlock(); return len(h.f.agentSent) }
	sent := sentCount()
	h.Service.inbox.mu.Lock()
	h.Service.inbox.tell(items[0], inboxNote{Name: prompts.NoteInstructed, Text: "迟到的一条"}, false, time.Now())
	h.Service.inbox.mu.Unlock()
	h.Service.deliverNotes(ctx, items[0])
	if got, now := tellingLocks(h), sentCount(); got != 0 || now != sent {
		t.Fatalf("a late delivery to a forgotten item: %d locks, %d sent (was %d)", got, now, sent)
	}
}

func TestInboxSpawnedTodoAutoSettlesOnReplyArchiveAndGuards(t *testing.T) {
	ctx := context.Background()
	h, _, it := handledHub(t)
	h.Service.originSet(ctx, "server", "s1", OriginInbox, it.ID, "")
	mkTodo := func(title, origin, sid string) Todo {
		td, err := h.Service.createTodo(ctx, title, "prep", origin, "")
		if err != nil {
			t.Fatal(err)
		}
		if err = h.Service.linkTodoAgent(ctx, td.ID, "server", sid, title, "~", "claude"); err != nil {
			t.Fatal(err)
		}
		return td
	}
	prep, working := mkTodo("Draft rollout metrics", "s1", "sub-idle"), mkTodo("Running investigation", "s1", "sub-work")
	prTask, mainTask, shared := mkTodo("Ship hotfix PR", "s1", "sub-pr"), mkTodo("Independent main task", "main", "sub-main"), mkTodo("Shared prep task", "s1", "sub-shared")
	for _, pair := range [][2]string{{prep.ID, "sub-idle"}, {working.ID, "sub-work"}, {prTask.ID, "sub-pr"}, {mainTask.ID, "sub-main"}, {shared.ID, "sub-shared"}} {
		h.Service.inboxAgentStarted(ctx, "s1", "server", pair[1], "prep", pair[0])
	}
	h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle}, proto.Session{SessionID: "sub-idle", Status: proto.StatusIdle}, proto.Session{SessionID: "sub-work", Status: proto.StatusWorking},
		proto.Session{SessionID: "sub-pr", Status: proto.StatusIdle}, proto.Session{SessionID: "sub-main", Status: proto.StatusIdle}, proto.Session{SessionID: "sub-shared", Status: proto.StatusIdle})
	h.Service.todos.mu.Lock()
	h.Service.todos.todos[prep.ID].Supervision, h.Service.todos.todos[prTask.ID].PRStatus = &Supervision{State: reviewUserCheck}, &TodoPRStatus{URL: "https://github.com/org/repo/pull/7", State: "open"}
	h.Service.todos.mu.Unlock()
	other := actionItem("other-open", time.Now())
	other.Agent = &InboxAgent{State: AgentRunning, TodoID: shared.ID}
	h.Service.inbox.mu.Lock()
	h.Service.inbox.items[other.ID] = other
	h.Service.inbox.mu.Unlock()
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Shared the rollout metrics."}`); err != nil {
		t.Fatal(err)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 200 {
		t.Fatalf("confirm reply = %d %v", code, out)
	}
	if gotPrep, _ := h.Service.todoNow(prep.ID); gotPrep.DoneAt == nil || gotPrep.DoneBy != "" || gotPrep.DoneReason == "" || (gotPrep.Supervision != nil && gotPrep.Supervision.State != reviewAccepted) {
		t.Fatalf("exclusive prep todo not cleanly settled: %+v", gotPrep)
	}
	for _, keepID := range []string{working.ID, prTask.ID, mainTask.ID, shared.ID} {
		if td, _ := h.Service.todoNow(keepID); td.DoneAt != nil {
			t.Fatalf("guarded todo %s was wrongly closed: %+v", keepID, td)
		}
	}
	h.Service.inbox.mu.Lock()
	delete(h.Service.inbox.items, other.ID)
	h.Service.inbox.mu.Unlock()
	if _, err := h.Service.setInboxDone(ctx, it.ID, true, false); err != nil {
		t.Fatal(err)
	}
	if gotShared, _ := h.Service.todoNow(shared.ID); gotShared.DoneAt == nil || gotShared.DoneReason == "" {
		t.Fatalf("archive did not settle exclusive prep todo: %+v", gotShared)
	}
}

func TestInboxSuggestLinksAndAutoAgentRichContext(t *testing.T) {
	ctx := context.Background()
	h, _, it := handledHub(t)
	longNote := strings.Repeat("Detailed findings. ", 40) + "[Rollout Sheet](https://docs.example.com/sheet/1) and https://github.com/org/repo/pull/42"
	raw, _ := json.Marshal(map[string]any{"kind": "reply", "text": "Ready.", "note": longNote})
	if _, err := suggestTool(t, h, string(raw)); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	listed := it.listed()
	h.Service.inbox.mu.Unlock()
	if listed.Suggestion == nil || len(listed.Suggestion.Links) != 2 || listed.Suggestion.Links[0].Title != "Rollout Sheet" {
		t.Fatalf("fallback links = %+v", listed.Suggestion)
	}
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Updated.","artifacts":[{"title":"Board","url":"https://board.example.com/1"},{"title":"Bad","url":"javascript:alert(1)"}]}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	listed = it.listed()
	h.Service.inbox.mu.Unlock()
	if len(listed.Suggestion.Links) != 1 || listed.Suggestion.Links[0].URL != "https://board.example.com/1" {
		t.Fatalf("explicit alias links = %+v", listed.Suggestion.Links)
	}
	kh, eng := newInboxHubKB(t)
	kh.enableTwin()
	_ = kh.Service.inboxReady(ctx)
	waitNeedsYouIdle(t, kh.Service)
	goldenKB(t, eng)
	_ = eng.Store.PutPerson(&kb.Person{ID: kb.PersonID("lark", "u_sam"), Source: "lark", SourceID: "u_sam", Name: "Sam", Note: "Release PM", Status: "active"})
	_ = eng.Store.PutSummary(kb.KindPerson, kb.PersonID("lark", "u_sam"), "PRIVATE_DM_SECRET")
	_ = eng.Store.AppendLog("demo-release", time.Now().UTC().Add(-time.Hour), "chat", "Canary rollout passed")
	if td, err := kh.Service.createTaskTodo(ctx, "Publish demo-release rollout metrics", "ready todo_secret7", "main", "", "demo-release"); err != nil || td.ID == "" {
		t.Fatalf("createTaskTodo: %v", err)
	}
	item := *goldenItems(t)["mention"]
	item.Lark.SenderID, item.Agent = "u_sam", &InboxAgent{State: AgentQueued}
	kh.Service.inbox.mu.Lock()
	kh.Service.inbox.items[item.ID] = &item
	kh.Service.inbox.mu.Unlock()
	kh.Service.startInboxAgents(ctx, InboxAgentConfig{Enabled: true})
	if first := kh.f.lastSend(t)["text"].(string); !strings.Contains(first, "Release PM") || !strings.Contains(first, "Canary rollout passed") || !strings.Contains(first, "Publish demo-release rollout metrics") || strings.Contains(first, "PRIVATE_DM_SECRET") || strings.Contains(first, "todo_secret7") {
		t.Fatalf("unexpected first-turn rich context:\n%s", first)
	}
	item2 := *goldenItems(t)["mention"]
	item2.ID, item2.Lark.SenderID, item2.Agent = "lark:f1:2", "u_sam", &InboxAgent{State: AgentQueued}
	kh.Service.inbox.mu.Lock()
	kh.Service.inbox.items[item2.ID] = &item2
	kh.Service.inbox.mu.Unlock()
	kh.setConfig(func(c *assistantwire.InboxConfig) {
		c.Agent.Enabled, c.Agent.Concurrency, c.Agent.ReadProfile = true, 2, "source_only"
	})
	kh.Service.startInboxAgents(ctx, InboxAgentConfig{Enabled: true, Concurrency: 2, ReadProfile: "source_only"})
	if restricted := kh.f.lastSend(t)["text"].(string); !strings.Contains(restricted, "lark:f1:2") || strings.Contains(restricted, "Release PM") || strings.Contains(restricted, "本地补充上下文") {
		t.Fatalf("source_only profile leaked rich context:\n%s", restricted)
	}
}
