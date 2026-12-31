//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Hand to AI with write-back (inbox_handoff.go): the user hands an item to the main conversation, which may write
// back to it with inbox_suggest (item); what the user does with its suggestion is told there.

// notesOf are the texts the manager sent conversation sid with a plain session.send (its notes, not the user's words).
func notesOf(f *fakeHub, sid string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.agentSent {
		if p["session_id"] == sid {
			text, _ := p["text"].(string)
			out = append(out, text)
		}
	}
	return out
}

// toldMain waits for the main conversation to be told something containing want, and returns every note it got.
func toldMain(t *testing.T, h *inboxHub, want string) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := notesOf(h.f, "m1")
		if strings.Contains(strings.Join(got, "\n"), want) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("the main conversation was not told %q:\n%s", want, strings.Join(got, "\n---\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func handedChain(h *inboxHub, it *record.InboxItem) int {
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	n := 0
	for _, e := range it.Chain {
		if e.Kind == ChainHandling && e.Text == "交给了 Persona 主对话" {
			n++
		}
	}
	return n
}

// A hand-off sends the user's text after a block naming the item to the main conversation, once per request: the
// same request again sends nothing more and answers as before; another request to the same conversation is one more
// message, recorded, but one chain entry.
func TestInboxHandoffSendsOnce(t *testing.T) {
	h, _, it := handoffHub(t)
	body := `{"text":"帮我看看怎么回","client_id":"` + strings.ToUpper(handoffClient) + `"}`
	code, out := handoffCall(t, h, it.ID, body)
	session, _ := out["session"].(map[string]any)
	if code != 200 || session["machine_id"] != "server" || session["session_id"] != "m1" {
		t.Fatalf("hand-off: %d %v", code, out)
	}
	item := out["item"].(map[string]any)
	hs, _ := item["handoffs"].([]any)
	if len(hs) != 1 || hs[0].(map[string]any)["session_id"] != "m1" || hs[0].(map[string]any)["op"] != nil || item["handling"] != nil || item["agent"] != nil {
		t.Fatalf("listed: %v", item)
	}
	sent := sendOnces(h.f)
	if len(sent) != 1 || sent[0]["session_id"] != "m1" || sent[0]["client_msg_id"] != handoffClient {
		t.Fatalf("sent: %v", sent)
	}
	text := sent[0]["text"].(string)
	for _, want := range []string{"事件 id：lark:f1:100", `item: "lark:f1:100"`, "收件箱事件 · 张三"} {
		if !strings.Contains(text, want) {
			t.Errorf("the message lacks %q:\n%s", want, text)
		}
	}
	if _, after, _ := strings.Cut(text, "</persona-context>"); after != "\n帮我看看怎么回" {
		t.Errorf("the user's words are not after the block:\n%s", text)
	}

	if code, again := handoffCall(t, h, it.ID, body); code != 200 || again["session"].(map[string]any)["session_id"] != "m1" {
		t.Fatalf("again: %d %v", code, again)
	}
	h.Service.inbox.Hold()
	n := len(it.Handoffs)
	h.Service.inbox.Release()
	if got := len(sendOnces(h.f)); got != 1 || n != 1 || handedChain(h, it) != 1 {
		t.Fatalf("a repeat: %d sent, %d recorded, %d chain entries", got, n, handedChain(h, it))
	}

	// No client id: the item and text make it; another text is another hand-off to the same conversation.
	for range 2 {
		if code, out := handoffCall(t, h, it.ID, `{"text":"再看一眼"}`); code != 200 {
			t.Fatalf("without a client id: %d %v", code, out)
		}
	}
	h.Service.inbox.Hold()
	n = len(it.Handoffs)
	h.Service.inbox.Release()
	if got := len(sendOnces(h.f)); got != 2 || n != 2 || handedChain(h, it) != 1 {
		t.Fatalf("another hand-off: %d sent, %d recorded, %d chain entries", got, n, handedChain(h, it))
	}
	if !h.st.saved(it.ID) {
		t.Fatal("the hand-off was not saved")
	}
}

// An item keeps its latest hand-offs.
func TestInboxHandoffKeepsTheLatest(t *testing.T) {
	h, _, it := handoffHub(t)
	for i := range ledger.HandoffsMax + 2 {
		if code, out := handoffCall(t, h, it.ID, `{"text":"第`+string(rune('a'+i))+`次"}`); code != 200 {
			t.Fatalf("%d: %d %v", i, code, out)
		}
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if len(it.Handoffs) != ledger.HandoffsMax || len(toMain(h.f)) != ledger.HandoffsMax+2 {
		t.Fatalf("%d kept, %d sent", len(it.Handoffs), len(toMain(h.f)))
	}
}

// With no main conversation the hand-off starts one with the message.
func TestInboxHandoffStartsTheMainConversation(t *testing.T) {
	h, _, it := handoffHub(t)
	setSettings(t, h.Service, func(v *Settings) { v.Main = "" })
	code, out := handoffCall(t, h, it.ID, `{"text":"看下这件事","client_id":"`+handoffClient+`"}`)
	session, _ := out["session"].(map[string]any)
	if code != 200 || session["session_id"] != "s1" || h.Service.settings(context.Background()).Main != "s1" {
		t.Fatalf("hand-off: %d %v (main %q)", code, out, h.Service.settings(context.Background()).Main)
	}
	if text, _ := h.f.lastSend(t)["text"].(string); !strings.Contains(text, `item: "lark:f1:100"`) || !strings.HasSuffix(text, "看下这件事") {
		t.Fatalf("the first message:\n%s", text)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if len(it.Handoffs) != 1 || it.Handoffs[0].SessionID != "s1" || len(sendOnces(h.f)) != 0 {
		t.Fatalf("recorded: %+v", it.Handoffs)
	}
}

// A hand-off that does not reach the conversation records nothing; an unknown item is 404, no text 400.
func TestInboxHandoffFailures(t *testing.T) {
	h, _, it := handoffHub(t)
	h.f.mu.Lock()
	h.f.failSendOnce = map[string]error{"server/m1": errors.New("example failure")}
	h.f.mu.Unlock()
	chain := len(it.Chain)
	if code, out := handoffCall(t, h, it.ID, `{"text":"看下这件事","client_id":"`+handoffClient+`"}`); code != 502 {
		t.Fatalf("a failed send: %d %v", code, out)
	}
	h.Service.inbox.Hold()
	n, c := len(it.Handoffs), len(it.Chain)
	h.Service.inbox.Release()
	if n != 0 || c != chain {
		t.Fatalf("a failed hand-off recorded %d, chain %d → %d", n, chain, c)
	}
	// Sent this time: the same request goes out.
	h.f.mu.Lock()
	h.f.failSendOnce = nil
	h.f.mu.Unlock()
	handOff(t, h, it)
	if len(toMain(h.f)) != 2 || handedChain(h, it) != 1 {
		t.Fatalf("after the failure: %d sent", len(toMain(h.f)))
	}
	if code, out := handoffCall(t, h, "lark:f1:nope", `{"text":"看下"}`); code != 404 {
		t.Fatalf("an unknown item: %d %v", code, out)
	}
	if code, out := handoffCall(t, h, it.ID, `{"text":"  "}`); code != 400 {
		t.Fatalf("no text: %d %v", code, out)
	}
}

// The conversation the item was handed to writes back with inbox_suggest (item): the suggestion names it and the
// chain links it; the item's processing conversation and its state are not touched.
func TestInboxSuggestFromAHandoff(t *testing.T) {
	h, lark, it := handledHub(t)
	setSettings(t, h.Service, func(v *Settings) { v.Main = "m1" })
	h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusWorking}, proto.Session{SessionID: "m1", Assistant: true})
	h.Service.inbox.Hold()
	agent, handling := *it.Agent, *it.Handling
	h.Service.inbox.Release()
	handOff(t, h, it)
	out, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"reply","text":"可以，周五上午给你","note":"上次报价 10 月","recap":"张三要报价"}`)
	if err != nil || !strings.Contains(out, "told here") {
		t.Fatalf("suggest: %q %v", out, err)
	}
	h.Service.inbox.Hold()
	g, a, hd, recap := it.Suggestion, *it.Agent, *it.Handling, it.Recap
	e := it.Chain[len(it.Chain)-1]
	l := it.Listed()
	h.Service.inbox.Release()
	if g == nil || g.Version != 1 || g.Kind != record.SuggestReply || g.Conversation == nil || g.Conversation.SessionID != "m1" || recap != "张三要报价" ||
		l.Suggestion.Conversation == nil || l.Status != StatusAction {
		t.Fatalf("suggestion: %+v / %+v", g, l)
	}
	if e.Kind != ChainHandling || e.Link == nil || e.Link.SessionID != "m1" || e.Detail != "可以，周五上午给你" {
		t.Fatalf("chain: %+v", e)
	}
	if a.State != agent.State || a.SessionID != "s1" || a.Draft != "" || hd.State != handling.State || hd.SessionID != "s1" {
		t.Fatalf("the processing conversation's state moved: %+v %+v", a, hd)
	}
	// Confirmed: sent, the item filed as replied, the main conversation told, the processing one only told to stop.
	if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 200 || out["done_by"] != "replied" {
		t.Fatalf("confirm: %d %v", code, out)
	}
	if len(lark.got) != 1 || lark.got[0].Text != "可以，周五上午给你" {
		t.Fatalf("sent: %+v", lark.got)
	}
	told := toldMain(t, h, "已经发出")
	note := told[len(told)-1]
	for _, want := range []string{"📥 收件箱事件「张三」有了下文\n", "这是 Persona 的收件箱通知", `item: "lark:f1:100"`, "对方之后的回复不会转到这里"} {
		if !strings.Contains(note, want) {
			t.Errorf("the note lacks %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "对方回了会发到这里") {
		t.Errorf("the note promises what comes later:\n%s", note)
	}
	// A Persona notice: no message id, so the hub shows the apps one line instead of a bubble of the user's.
	if in := prompts.ParseInjected(note); in == nil || in.State != "inbox" || in.Title != "张三" {
		t.Fatalf("the note is not an injected notice: %+v", in)
	}
	h.f.mu.Lock()
	for _, p := range h.f.agentSent {
		if p["client_msg_id"] != nil {
			t.Errorf("a note sent with a message id: %v", p)
		}
	}
	h.f.mu.Unlock()
	if got := toMain(h.f); len(got) != 1 {
		t.Fatalf("%d once-only sends to the main conversation, want only the hand-off", len(got))
	}
	for _, s := range notesOf(h.f, "s1") {
		if strings.Contains(s, "已经发出") {
			t.Fatalf("the processing conversation was told of the send: %s", s)
		}
	}
}

// Each kind from a hand-off conversation, for an item with no processing conversation: the chain links the
// conversation, a conclusion done files the item.
func TestInboxSuggestFromAHandoffKinds(t *testing.T) {
	h, _, it := handoffHub(t)
	handOff(t, h, it)
	for _, args := range []string{`{"item":"lark:f1:100","kind":"reply","text":"好的"}`, `{"item":"lark:f1:100","kind":"agent","text":"查一下报价单"}`} {
		if _, err := mainSuggest(h, "m1", args); err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		if e := lastChain(h, it); e.Kind != ChainHandling || e.Link == nil || e.Link.SessionID != "m1" {
			t.Fatalf("%s: chain %+v", args, e)
		}
	}
	if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"conclusion","text":"只是通知","outcome":"fyi"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.Hold()
	st, kind, agent, handling := it.Section(), it.Suggestion.Kind, it.Agent, it.Handling
	h.Service.inbox.Release()
	if st != StatusFYI || kind != SuggestConclusion || agent != nil || handling != nil {
		t.Fatalf("fyi: %s %s %+v %+v", st, kind, agent, handling)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":3,"action":"confirm"}`); code != 200 || out["done_by"] != "user" {
		t.Fatalf("got it: %d %v", code, out)
	}

	h2, _, it2 := handoffHub(t)
	handOff(t, h2, it2)
	if _, err := mainSuggest(h2, "m1", `{"item":"lark:f1:100","kind":"conclusion","text":"只是通知","outcome":"done"}`); err != nil {
		t.Fatal(err)
	}
	h2.Service.inbox.Hold()
	defer h2.Service.inbox.Release()
	if it2.Open() || it2.DoneBy != doneByManager || it2.Agent != nil || it2.Handling != nil {
		t.Fatalf("done: %v %q", it2.Open(), it2.DoneBy)
	}
}

// inbox_suggest with item refuses a conversation the item was not handed to, an unknown item and a filed one, and
// changes nothing; without item it is what it was.
func TestInboxSuggestFromAHandoffRefused(t *testing.T) {
	h, _, it := handoffHub(t)
	reply := `{"item":"lark:f1:100","kind":"reply","text":"好的"}`
	if _, err := mainSuggest(h, "m1", reply); err == nil || !strings.Contains(err.Error(), "was not handed to this conversation") {
		t.Fatalf("not handed yet: %v", err)
	}
	handOff(t, h, it)
	h.Service.inbox.Hold()
	chain := len(it.Chain)
	h.Service.inbox.Release()
	if _, err := mainSuggest(h, "other", reply); err == nil || !strings.Contains(err.Error(), "was not handed to this conversation") {
		t.Fatalf("another conversation: %v", err)
	}
	if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:nope","kind":"reply","text":"好的"}`); err == nil || !strings.Contains(err.Error(), "there is no inbox item") {
		t.Fatalf("an unknown item: %v", err)
	}
	if _, err := mainSuggest(h, "m1", `{"kind":"reply","text":"好的"}`); !errors.Is(err, errNotProcessing) {
		t.Fatalf("without item: %v", err)
	}
	h.Service.inbox.Hold()
	g, c := it.Suggestion, len(it.Chain)
	h.Service.inbox.Release()
	if g != nil || c != chain {
		t.Fatalf("a refusal changed the item: %+v, chain %d → %d", g, chain, c)
	}
	if code, _ := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/done", `{"done":true}`); code != 200 {
		t.Fatal(code)
	}
	if _, err := mainSuggest(h, "m1", reply); err == nil || !strings.Contains(err.Error(), "already filed") {
		t.Fatalf("a filed item: %v", err)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if it.Open() || it.Suggestion != nil {
		t.Fatal("a filed item was reopened")
	}
}

// The item's own processing conversation may name it too: that is its suggestion as without item.
func TestInboxSuggestNamingItsOwnItem(t *testing.T) {
	h, _, it := handledHub(t)
	if _, err := suggestTool(t, h, `{"item":"lark:f1:100","kind":"reply","text":"好的"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if it.Suggestion == nil || it.Suggestion.Conversation != nil || it.Handling.State != record.HandlingDone || it.Agent.Draft != "好的" {
		t.Fatalf("%+v %+v", it.Suggestion, it.Handling)
	}
}

// A to-do suggestion from the item's own processing conversation still works when it passes its own item id (including
// with surrounding spaces and processing_turn), while a handed-off or unrelated conversation is refused (#13560).
func TestInboxSuggestTodoWithItem(t *testing.T) {
	t.Run("own processing conversation naming its own item", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.Service.inbox.Hold()
		it.Agent.ProcessingTurn = "turn-1"
		h.Service.inbox.Release()
		// Stale processing_turn is still rejected even when item names the conversation's own item.
		if _, err := h.Service.runTool(t.Context(), "server", "s1", "inbox_suggest",
			json.RawMessage(`{"item":"lark:f1:100","kind":"todo","text":"Send the quote","due":"2026-11-15","processing_turn":"stale-turn"}`)); !errors.Is(err, errStaleInboxTurn) {
			t.Fatalf("stale processing_turn: want errStaleInboxTurn, got %v", err)
		}
		// Matching item + current processing_turn succeeds as if item were omitted.
		if _, err := suggestTool(t, h, `{"item":" lark:f1:100 ","kind":"todo","text":"Send the quote","due":"2026-11-15"}`); err != nil {
			t.Fatalf("own item todo: %v", err)
		}
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		if it.Suggestion == nil || it.Suggestion.Kind != SuggestTodo || it.Suggestion.Text != "Send the quote" ||
			it.Suggestion.Due != "2026-11-15" || it.Suggestion.Conversation != nil || it.Handling.State != record.HandlingDone {
			t.Fatalf("unexpected item state: suggestion=%+v handling=%+v", it.Suggestion, it.Handling)
		}
	})

	t.Run("own processing conversation with whitespace-only item", func(t *testing.T) {
		h, _, it := handledHub(t)
		if _, err := suggestTool(t, h, `{"item":"   ","kind":"todo","text":"Follow up"}`); err != nil {
			t.Fatalf("whitespace-only item todo: %v", err)
		}
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		if it.Suggestion == nil || it.Suggestion.Kind != SuggestTodo || it.Suggestion.Conversation != nil {
			t.Fatalf("unexpected suggestion: %+v", it.Suggestion)
		}
	})

	t.Run("own processing conversation naming its own item while agent is starting", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.Service.inbox.Hold()
		it.Agent.State = record.AgentRunning
		it.Agent.SessionID = ""
		it.Agent.ProcessingTurn = "turn-start"
		h.Service.inbox.Release()
		timer := time.AfterFunc(30*time.Millisecond, func() {
			h.Service.inbox.Hold()
			it.Agent.SessionID = "s1"
			h.Service.inbox.Release()
		})
		defer timer.Stop()
		if _, err := h.Service.runTool(t.Context(), "server", "s1", "inbox_suggest",
			json.RawMessage(`{"item":"lark:f1:100","kind":"todo","text":"Send the quote","processing_turn":"turn-start"}`)); err != nil {
			t.Fatalf("own item todo while starting: %v", err)
		}
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		if it.Suggestion == nil || it.Suggestion.Kind != SuggestTodo || it.Suggestion.Conversation != nil {
			t.Fatalf("unexpected suggestion: %+v", it.Suggestion)
		}
	})

	t.Run("own processing conversation naming a filed item is refused", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.Service.inbox.Hold()
		now := time.Now().UTC()
		it.DoneAt, it.DoneBy = &now, "user"
		h.Service.inbox.Release()
		if _, err := suggestTool(t, h, `{"item":"lark:f1:100","kind":"todo","text":"Send the quote"}`); !errors.Is(err, errSuggestFiled) {
			t.Fatalf("filed own item todo: want errSuggestFiled, got %v", err)
		}
	})

	t.Run("handed-off conversation still refused for todo", func(t *testing.T) {
		h, _, it := handoffHub(t)
		handOff(t, h, it)
		h.Service.inbox.Hold()
		chainBefore := len(it.Chain)
		recapBefore := it.Recap
		h.Service.inbox.Release()
		_, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"todo","text":"Send the quote","recap":"should not save","reported":{"text":"checked","by":"assistant"}}`)
		if err == nil || !strings.Contains(err.Error(), "not one it was handed to") {
			t.Fatalf("handed-off todo: want hand-off refusal, got %v", err)
		}
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		if it.Suggestion != nil || len(it.Chain) != chainBefore || it.Recap != recapBefore {
			t.Fatalf("refused handed-off todo mutated item: suggestion=%+v chain=%d->%d recap=%q", it.Suggestion, chainBefore, len(it.Chain), it.Recap)
		}
	})

	t.Run("processing conversation naming another item handed to it is refused for todo", func(t *testing.T) {
		h, _, _ := handledHub(t)
		now := time.Now()
		other := &record.InboxItem{ID: "lark:f2:200", Source: "lark", Kind: KindDM, Account: "feishu", AccountName: "飞书", Title: "李四", Sender: "李四",
			Last: "200", Count: 1, StartedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute), Tier: record.TierAction, TriagedAt: "200",
			Lark: &InboxLark{AccountID: 1, FeedID: "f2", StartPosition: "200"}}
		h.Service.inbox.Hold()
		h.Service.inbox.look().Items()[other.ID] = other
		h.Service.inbox.noteHandoff(other, SessionRef{MachineID: "server", SessionID: "s1"}, "op-other", now)
		chainBefore := len(other.Chain)
		h.Service.inbox.Release()
		_, err := suggestTool(t, h, `{"item":"lark:f2:200","kind":"todo","text":"Follow up"}`)
		if err == nil || !strings.Contains(err.Error(), "not one it was handed to") {
			t.Fatalf("other handed item todo: want hand-off refusal, got %v", err)
		}
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		if other.Suggestion != nil || len(other.Chain) != chainBefore {
			t.Fatalf("refused other handed item todo mutated item: suggestion=%+v chain=%d->%d", other.Suggestion, chainBefore, len(other.Chain))
		}
	})

	t.Run("unrelated conversation naming an item is refused", func(t *testing.T) {
		h, _, it := handoffHub(t)
		_, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"todo","text":"Send the quote"}`)
		if err == nil || !strings.Contains(err.Error(), "was not handed to this conversation") {
			t.Fatalf("unrelated conversation todo: want not-handed refusal, got %v", err)
		}
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		if it.Suggestion != nil {
			t.Fatalf("refused unrelated todo mutated item: %+v", it.Suggestion)
		}
	})
}

// When a starting item already has a hand-off recorded, suggestFrom treats that hand-off as provisional while
// itemAgentStarting is true so own-item precedence is preserved once Agent.SessionID is populated (#13560).
func TestInboxSuggestTodoStartingItemWithHandoff(t *testing.T) {
	type toolResult struct {
		out string
		err error
	}
	awaitChan := func(t *testing.T, label string, ch <-chan struct{}, done <-chan toolResult) {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-ch:
		case res := <-done:
			t.Fatalf("%s: returned before startup settled: out=%q err=%v", label, res.out, res.err)
		case <-timer.C:
			t.Fatalf("%s: timed out waiting for startup hook", label)
		}
	}
	awaitResult := func(t *testing.T, label string, done <-chan toolResult) toolResult {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case res := <-done:
			return res
		case <-timer.C:
			t.Fatalf("%s: timed out waiting for inbox_suggest result", label)
			return toolResult{}
		}
	}
	installWaitHook := func(t *testing.T, h *inboxHub) (<-chan struct{}, func()) {
		t.Helper()
		waiting := make(chan struct{})
		release := make(chan struct{})
		var waitOnce, releaseOnce sync.Once
		unlock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(unlock)
		h.Service.inbox.Hold()
		h.Service.inbox.waitHook = func() {
			waitOnce.Do(func() { close(waiting) })
			<-release
		}
		h.Service.inbox.Release()
		return waiting, unlock
	}

	t.Run("handoff to future own processing session waits and succeeds", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.Service.inbox.Hold()
		it.Agent.State = record.AgentRunning
		it.Agent.SessionID = ""
		it.Agent.ProcessingTurn = "turn-start"
		h.Service.inbox.noteHandoff(it, SessionRef{MachineID: "server", SessionID: "s1"}, "op-own-handoff", time.Now())
		h.Service.inbox.Release()
		waiting, release := installWaitHook(t, h)

		done := make(chan toolResult, 1)
		go func() {
			out, err := h.Service.runTool(t.Context(), "server", "s1", "inbox_suggest",
				json.RawMessage(`{"item":"lark:f1:100","kind":"todo","text":"Send the quote","due":"2026-11-15","processing_turn":"turn-start"}`))
			done <- toolResult{out: out, err: err}
		}()

		awaitChan(t, "own-session startup wait", waiting, done)
		h.Service.inbox.Hold()
		it.Agent.SessionID = "s1"
		h.Service.inbox.Release()
		release()

		res := awaitResult(t, "own-session todo", done)
		if res.err != nil {
			t.Fatalf("own item todo with prior handoff while starting: %v", res.err)
		}
		if strings.Contains(res.out, "shown in this chat as a card") || !strings.Contains(res.out, "End this turn") {
			t.Fatalf("expected own processing chat response, got %q", res.out)
		}
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		if it.Suggestion == nil || it.Suggestion.Kind != SuggestTodo || it.Suggestion.Text != "Send the quote" ||
			it.Suggestion.Due != "2026-11-15" || it.Suggestion.Conversation != nil ||
			it.Suggestion.Owner == nil || it.Suggestion.Owner.SessionID != "s1" ||
			it.Handling == nil || it.Handling.State != record.HandlingDone {
			t.Fatalf("unexpected item state: suggestion=%+v handling=%+v", it.Suggestion, it.Handling)
		}
	})

	t.Run("handoff to future own processing session enforces processing_turn after startup", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.Service.inbox.Hold()
		it.Agent.State = record.AgentRunning
		it.Agent.SessionID = ""
		it.Agent.ProcessingTurn = "turn-start"
		h.Service.inbox.noteHandoff(it, SessionRef{MachineID: "server", SessionID: "s1"}, "op-own-handoff-stale", time.Now())
		h.Service.inbox.Release()
		waiting, release := installWaitHook(t, h)

		done := make(chan toolResult, 1)
		go func() {
			out, err := h.Service.runTool(t.Context(), "server", "s1", "inbox_suggest",
				json.RawMessage(`{"item":"lark:f1:100","kind":"todo","text":"Send the quote","processing_turn":"stale-turn"}`))
			done <- toolResult{out: out, err: err}
		}()

		awaitChan(t, "stale-turn startup wait", waiting, done)
		h.Service.inbox.Hold()
		it.Agent.SessionID = "s1"
		h.Service.inbox.Release()
		release()

		res := awaitResult(t, "stale-turn todo", done)
		if !errors.Is(res.err, errStaleInboxTurn) {
			t.Fatalf("stale processing_turn after startup: want errStaleInboxTurn, got %v", res.err)
		}
	})

	t.Run("genuine handoff to different session is rejected after startup settles", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.Service.inbox.Hold()
		it.Agent.State = record.AgentRunning
		it.Agent.SessionID = ""
		it.Agent.ProcessingTurn = "turn-start"
		h.Service.inbox.noteHandoff(it, SessionRef{MachineID: "server", SessionID: "m1"}, "op-other-handoff", time.Now())
		chainBefore := len(it.Chain)
		recapBefore := it.Recap
		h.Service.inbox.Release()
		waiting, release := installWaitHook(t, h)

		done := make(chan toolResult, 1)
		go func() {
			out, err := h.Service.runTool(t.Context(), "server", "m1", "inbox_suggest",
				json.RawMessage(`{"item":"lark:f1:100","kind":"todo","text":"Send the quote","recap":"should not save"}`))
			done <- toolResult{out: out, err: err}
		}()

		awaitChan(t, "different-session startup wait", waiting, done)
		h.Service.inbox.Hold()
		it.Agent.SessionID = "s2"
		h.Service.inbox.Release()
		release()

		res := awaitResult(t, "different-session todo", done)
		if !errors.Is(res.err, errTodoFromHandoff) {
			t.Fatalf("handed-off todo after startup settled to different session: want errTodoFromHandoff, got %v", res.err)
		}
		h.Service.inbox.Hold()
		if it.Suggestion != nil || len(it.Chain) != chainBefore || it.Recap != recapBefore {
			h.Service.inbox.Release()
			t.Fatalf("refused handed-off todo mutated item: suggestion=%+v chain=%d->%d recap=%q", it.Suggestion, chainBefore, len(it.Chain), it.Recap)
		}
		// Once startup has settled (Agent.SessionID != ""), a genuine handoff is rejected without waiting.
		var waitCalls atomic.Int32
		h.Service.inbox.waitHook = func() { waitCalls.Add(1) }
		h.Service.inbox.Release()

		_, err := h.Service.runTool(t.Context(), "server", "m1", "inbox_suggest",
			json.RawMessage(`{"item":"lark:f1:100","kind":"todo","text":"Send the quote"}`))
		if !errors.Is(err, errTodoFromHandoff) {
			t.Fatalf("handed-off todo after startup: want errTodoFromHandoff, got %v", err)
		}
		if waitCalls.Load() != 0 {
			t.Fatalf("waited %d times after startup already settled", waitCalls.Load())
		}
	})

	t.Run("genuine handoff reply still succeeds after startup settles to different session", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.Service.inbox.Hold()
		it.Agent.State = record.AgentRunning
		it.Agent.SessionID = ""
		h.Service.inbox.noteHandoff(it, SessionRef{MachineID: "server", SessionID: "m1"}, "op-reply-handoff", time.Now())
		h.Service.inbox.Release()
		h.Service.tonecards().Spoke("m1", proto.ToneCardRef{ID: "tc_00000000000000f5", Version: 1}) // the card m1's prompt carries
		waiting, release := installWaitHook(t, h)

		done := make(chan toolResult, 1)
		go func() {
			out, err := h.Service.runTool(t.Context(), "server", "m1", "inbox_suggest",
				json.RawMessage(`{"item":"lark:f1:100","kind":"reply","text":"周五前给到报价"}`))
			done <- toolResult{out: out, err: err}
		}()

		awaitChan(t, "different-session reply startup wait", waiting, done)
		h.Service.inbox.Hold()
		it.Agent.SessionID = "s2"
		h.Service.inbox.Release()
		release()

		res := awaitResult(t, "different-session reply", done)
		if res.err != nil {
			t.Fatalf("handed-off reply after startup settled to different session: %v", res.err)
		}
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		if it.Suggestion == nil || it.Suggestion.Kind != record.SuggestReply || it.Suggestion.Conversation == nil || it.Suggestion.Conversation.SessionID != "m1" ||
			it.Suggestion.ToneCard != (proto.ToneCardRef{ID: "tc_00000000000000f5", Version: 1}) { // written with m1's card (#28985)
			t.Fatalf("unexpected handoff reply suggestion: %+v", it.Suggestion)
		}
	})
}

// Reject, instruct and handback on a hand-off conversation's suggestion are told there, wrapped to name the item,
// once each; the item's processing conversation hears nothing and keeps its state.
func TestInboxHandedSuggestionNotes(t *testing.T) {
	h, _, it := handledHub(t)
	setSettings(t, h.Service, func(v *Settings) { v.Main = "m1" })
	h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusWorking}, proto.Session{SessionID: "m1", Assistant: true})
	handOff(t, h, it)
	h.Service.inbox.Hold()
	state := it.Handling.State
	h.Service.inbox.Release()
	if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"reply","text":"好的"}`); err != nil {
		t.Fatal(err)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"reject"}`); code != 200 || out["suggestion"] != nil {
		t.Fatalf("reject: %d %v", code, out)
	}
	told := toldMain(t, h, "驳回了你的建议")
	if n := strings.Count(strings.Join(told, "\n"), "驳回了你的建议"); n != 1 || !strings.Contains(told[len(told)-1], `item: "lark:f1:100"`) {
		t.Fatalf("told %d times:\n%s", n, told[len(told)-1])
	}
	if e := lastChain(h, it); e.Kind != ChainRejected {
		t.Fatalf("chain: %+v", e)
	}
	if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"reply","text":"周四"}`); err != nil {
		t.Fatal(err)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":2,"action":"instruct","text":"先问时间"}`); code != 200 {
		t.Fatalf("instruct: %d %v", code, out)
	}
	toldMain(t, h, "先问时间")
	if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"reply","text":"先问张三","handback":true}`); err != nil {
		t.Fatal(err)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":3,"action":"confirm"}`); code != 200 {
		t.Fatalf("handback: %d %v", code, out)
	}
	toldMain(t, h, "交回给你去做")
	if got := notesOf(h.f, "s1"); len(got) != 0 {
		t.Fatalf("the processing conversation was told: %v", got)
	}
	if got := len(toMain(h.f)); got != 1 {
		t.Fatalf("%d once-only sends to the main conversation, want only the hand-off", got)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if it.Handling.State != state || it.Agent.SessionID != "s1" || !it.Open() {
		t.Fatalf("the processing conversation's state moved: %+v", it.Handling)
	}
}

// For an item no processing conversation took, a confirmed agent suggestion from the main conversation starts the
// Agent as that conversation would; the chain links it and the main conversation is told.
func TestInboxHandedAgentSuggestion(t *testing.T) {
	h, _, it := handoffHub(t)
	handOff(t, h, it)
	if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"agent","text":"查一下报价单"}`); err != nil {
		t.Fatal(err)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 200 {
		t.Fatalf("confirm: %d %v", code, out)
	}
	h.f.mu.Lock()
	starts := len(h.f.starts)
	h.f.mu.Unlock()
	if starts != 1 {
		t.Fatalf("%d agents started", starts)
	}
	e := lastChain(h, it)
	if e.Kind != ChainAgent || e.Link == nil || e.Link.SessionID == "" || !strings.Contains(e.Text, "查一下报价单") {
		t.Fatalf("chain: %+v", e)
	}
	note := toldMain(t, h, "Agent 已经开了")
	if last := note[len(note)-1]; !strings.Contains(last, e.Link.SessionID) || !strings.Contains(last, `item: "lark:f1:100"`) {
		t.Fatalf("the note:\n%s", last)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if it.Agent != nil || it.Handling != nil || it.Suggestion != nil || !it.Open() {
		t.Fatalf("after the start: %+v %+v %+v", it.Agent, it.Handling, it.Suggestion)
	}
}

// The AI twin's sweep leaves an item handed to the main conversation as it is: the main conversation is no
// processing conversation, so it never times out or fails there.
func TestInboxSweepLeavesAHandoffAlone(t *testing.T) {
	h, _, it := handoffHub(t)
	handOff(t, h, it)
	if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"reply","text":"好的"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.Hold()
	chain := len(it.Chain)
	h.Service.inbox.Release()
	h.Service.sweepInboxAgents(context.Background(), InboxAgentConfig{Enabled: true}, time.Now().Add(24*time.Hour))
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if it.Agent != nil || it.Handling != nil || it.Suggestion == nil || len(it.Chain) != chain || it.Section() != StatusAction {
		t.Fatalf("the sweep moved it: %+v %+v %v", it.Agent, it.Handling, chainKinds(it))
	}
}

func TestGoldenInboxHandoff(t *testing.T) {
	golden(t, "inbox_handoff.message", prompts.RenderInboxHandoff(prompts.InboxHandoff{ID: "lark:f1:100", Title: "示例客户", Text: "看下这件事，帮我想想怎么回"}))
	for name, n := range map[string]record.InboxNote{
		"sent":          {Name: prompts.NoteSent, Text: "周五上午给你", Edited: true},
		"rejected":      {Name: prompts.NoteRejected, Text: "好的"},
		"instructed":    {Name: prompts.NoteInstructed, Text: "先问时间"},
		"handback":      {Name: prompts.NoteHandback, Text: "先问示例同事"},
		"agent_started": {Name: prompts.NoteAgentStarted, Text: "查一下报价单", Machine: "box", Session: "s-sub"},
	} {
		golden(t, "inbox_handoff.note_"+name, renderHandoffNote(n, "示例用户", "lark:f1:100", "示例客户"))
	}
}

// handoffCards are the write-back cards in conversation sid's feed, oldest first.
func handoffCards(t *testing.T, h *inboxHub, sid string) []assist.HandoffCard {
	t.Helper()
	items, err := h.Service.feedItems(context.Background(), sid, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var out []assist.HandoffCard
	for _, it := range items {
		if it.Kind != feedInboxSuggestion {
			continue
		}
		if it.Ref != "lark:f1:100" {
			t.Fatalf("a card about %q", it.Ref)
		}
		var c assist.HandoffCard
		if err := json.Unmarshal(it.Body, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// A reply or a conclusion from the conversation the item was handed to is also a card there (#5932): one per
// suggestion, carrying its version and the recap. An Agent to start, a handback and a recap alone are not.
func TestInboxHandoffCard(t *testing.T) {
	h, _, it := handoffHub(t)
	handOff(t, h, it)
	steps := []struct{ args, kind string }{
		{`{"item":"lark:f1:100","kind":"reply","text":"可以，周五上午给你","note":"上次报价 10 月","recap":"张三要报价"}`, record.SuggestReply},
		{`{"item":"lark:f1:100","recap":"张三要报价，已定周五"}`, ""},
		{`{"item":"lark:f1:100","kind":"agent","text":"查一下报价单"}`, ""},
		{`{"item":"lark:f1:100","kind":"reply","text":"先问一下示例同事","handback":true}`, ""},
		{`{"item":"lark:f1:100","kind":"reply","text":"周五上午发你报价"}`, record.SuggestReply},
	}
	want := 0
	for _, s := range steps {
		if _, err := mainSuggest(h, "m1", s.args); err != nil {
			t.Fatalf("%s: %v", s.args, err)
		}
		if s.kind != "" {
			want++
		}
		if got := handoffCards(t, h, "m1"); len(got) != want {
			t.Fatalf("after %s: %d cards, want %d", s.args, len(got), want)
		}
	}
	cards := handoffCards(t, h, "m1")
	first, last := cards[0], cards[1]
	if first.Version != 1 || first.Kind != record.SuggestReply || first.Text != "可以，周五上午给你" || first.Note != "上次报价 10 月" ||
		first.Recap != "张三要报价" || first.Title != "张三" || first.Source != "lark" || first.Account != "飞书" || first.Sender != "张三" || first.Outcome != "" {
		t.Fatalf("first card: %+v", first)
	}
	h.Service.inbox.Hold()
	version := it.Suggestion.Version
	h.Service.inbox.Release()
	if last.Version != version || last.Version != 4 || last.Recap != "张三要报价，已定周五" {
		t.Fatalf("last card: %+v, the item's suggestion is version %d", last, version)
	}
	// The card's version confirms the item's suggestion.
	if code, out := suggestionCall(t, h, it.ID, `{"version":4,"action":"confirm"}`); code != 200 || out["done_by"] != "replied" {
		t.Fatalf("confirm: %d %v", code, out)
	}

	h2, _, it2 := handoffHub(t)
	handOff(t, h2, it2)
	if _, err := mainSuggest(h2, "m1", `{"item":"lark:f1:100","kind":"conclusion","text":"只是通知，不用回","outcome":"done"}`); err != nil {
		t.Fatal(err)
	}
	if got := handoffCards(t, h2, "m1"); len(got) != 1 || got[0].Kind != SuggestConclusion || got[0].Outcome != "done" || got[0].Text != "只是通知，不用回" {
		t.Fatalf("conclusion card: %+v", got)
	}
}

// The item's own processing conversation gets no write-back card: its suggestions are the item's alone.
func TestInboxHandoffCardNotForTheProcessingConversation(t *testing.T) {
	h, _, _ := handledHub(t)
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"好的"}`); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"s1", "m1"} {
		if got := handoffCards(t, h, sid); len(got) != 0 {
			t.Fatalf("%s: %+v", sid, got)
		}
	}
}

func TestInboxQueuedHandoffReplacementDuringVisibility(t *testing.T) {
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = &assistantwire.InboxVisibilityConfig{} })

	id := "lark:synthetic-private:queue-replacement"
	original := actionItem(id, time.Now())
	original.Source, original.Lark = "lark", &InboxLark{FeedID: "synthetic-private"}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[id] = original
	h.Service.inbox.Release()

	entered := make(chan struct{})
	release := make(chan struct{})
	h.in.configHook = func() {
		close(entered)
		<-release
	}

	in := queuedInboxHandoff{
		Item:    id,
		Main:    false,
		Session: &SessionRef{MachineID: "other-machine", SessionID: "other-session"},
	}

	done := make(chan error, 1)
	go func() { done <- h.Service.validateQueuedHandoff(context.Background(), in) }()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the fresh configuration read did not start")
	}

	// Replace the same-id object while visibility reads are blocked.
	replaced := *original
	replaced.Title = "replaced while configuration was read"
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[id] = &replaced
	h.Service.inbox.Release()
	close(release)

	select {
	case err := <-done:
		if !errors.Is(err, record.ErrSuggestionStale) {
			t.Fatalf("want ErrSuggestionStale for the replaced object, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("validateQueuedHandoff did not return after the configuration read")
	}

	h.Service.inbox.Hold()
	current := h.Service.inbox.look().Items()[id]
	h.Service.inbox.Release()
	if current == original {
		t.Fatal("the original object was acted on instead of the replacement")
	}
}
