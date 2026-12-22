//go:build !node_shard || node_codex

package node

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Codex question and approval cards against a fake herdr: what is listed, and the keys and text an answer turns into
// for each state the TUI can be in (docs/integrations/codex.md "Questions and approvals").

func cxUserLine(text string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `{"timestamp":"2026-11-01T13:41:00.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"` + r.Replace(text) + `"}]}}}`
}

func onlyCard(t *testing.T, n *Node) codexCard {
	t.Helper()
	cards := n.codexCardsNow(context.Background(), "")
	if len(cards) != 1 {
		t.Fatalf("cards %+v", cards)
	}
	return cards[0]
}

// codexTUI plays the TUI's box: a paste shows in it, enter submits it (written to the rollout as the user's message).
func codexTUI(t *testing.T, f *fakeHerdr, path string) *[]string {
	var mu sync.Mutex
	var sent []string
	typed := ""
	f.after(func(c herdrCall) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case c.Method == "pane.send_text":
			typed = unpaste(str(c.Params["text"]))
			f.setScreen(cxPane, cxBox(typed))
		case isKeys("enter")(c) && typed != "":
			appendLine(t, path, cxUserLine(typed))
			sent = append(sent, typed)
			typed = ""
			f.setScreen(cxPane, cxEmpty)
		}
	})
	return &sent
}

func TestCodexCardsListed(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusBlocked, cxAsyncCall, cxAsyncOut)
	f.setScreen(cxPane, screenFixture(t, "codex-0.163.0-exec-approval-120.txt"))
	cards := n.codexCardsNow(context.Background(), "")
	if len(cards) != 2 {
		t.Fatalf("cards %+v", cards)
	}
	q, a := cards[0].ix, cards[1].ix
	if q.Kind != proto.IxQuestion || q.Agent != "codex" || q.ToolName != "request_user_input_async" || len(q.Questions) != 1 ||
		q.Questions[0].Question != "Which color should the banner be?" || q.Questions[0].Options[2].Label != "Blue" {
		t.Errorf("question card %+v", q)
	}
	if a.Kind != proto.IxPermission || a.ToolName != "Bash" || a.Summary != "curl -sI https://example.com | head -1" ||
		!strings.HasPrefix(a.Reason, "Allow this command") || a.AlwaysLabel != "以后不再问以 curl -sI https://example.com 开头的命令" {
		t.Errorf("approval card %+v", a)
	}
	// Not blocked: the screen is not read for an approval.
	n.agents[cxID] = host.Agent{Agent: "codex", PaneID: cxPane, AgentStatus: proto.StatusIdle}
	f.reset()
	if cards := n.codexCardsNow(context.Background(), ""); len(cards) != 1 || len(f.trace("pane.read")) != 0 {
		t.Errorf("idle: cards %d, reads %v", len(cards), f.trace("pane.read"))
	}
}

func TestOSC7501GatesPeriodicCodexApprovalReads(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusBlocked, cxAsyncCall, cxAsyncOut)
	f.setScreen(cxPane, screenFixture(t, "codex-0.163.0-exec-approval-120.txt"))
	for _, tc := range []struct {
		name    string
		report  *dialogwire.OSC7501Status
		approve bool
	}{
		{"working", &dialogwire.OSC7501Status{State: dialogwire.OSC7501Working, Authoritative: true}, false},
		{"idle", &dialogwire.OSC7501Status{State: dialogwire.OSC7501Idle, Authoritative: true}, false},
		{"permission", &dialogwire.OSC7501Status{State: dialogwire.OSC7501Blocked, Kind: dialogwire.OSC7501Permission, Authoritative: true}, true},
		{"unverified", &dialogwire.OSC7501Status{State: dialogwire.OSC7501Idle}, true},
		{"cleared", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := n.agents[cxID]
			a.OSC7501 = tc.report
			n.agents[cxID] = a
			f.reset()
			cards := n.codexCardsNow(t.Context(), "")
			if len(cards) == 0 || len(cards[0].ix.Questions) != 1 {
				t.Fatalf("lost rollout question: %+v", cards)
			}
			if tc.approve {
				if len(cards) != 2 || cards[1].approval == nil || len(cards[1].approval.Options) < 2 {
					t.Fatalf("missing screen approval options: %+v", cards)
				}
			} else if reads := f.trace("pane.read"); len(cards) != 1 || len(reads) != 0 {
				t.Fatalf("non-blocked report: cards = %+v, reads = %v", cards, reads)
			}
		})
	}
}

func TestCodexAnswerAsync(t *testing.T) {
	n, f, path := codexNode(t, proto.StatusIdle, cxAsyncCall, cxAsyncOut)
	f.setScreen(cxPane, cxEmpty)
	sent := codexTUI(t, f, path)
	card := onlyCard(t, n)
	err := n.codexAnswer(context.Background(), cxID, card.ix.ID, proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Green"}})
	if err != nil {
		t.Fatal(err)
	}
	want := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: "Which color should the banner be?", Answer: "Green"}})
	if len(*sent) != 1 || (*sent)[0] != want {
		t.Errorf("sent %q, want %q", *sent, want)
	}
	assertTrace(t, f.trace("pane.send_text", "pane.send_keys"), []string{
		call("pane.send_text", map[string]any{"pane_id": cxPane, "text": pasteStart + want + pasteEnd}),
		call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{"enter"}}),
	})
	if cards := n.codexCardsNow(context.Background(), ""); len(cards) != 0 {
		t.Errorf("still listed: %+v", cards)
	}
}

func TestCodexTimestamplessQuestionAnswersOriginalOccurrence(t *testing.T) {
	n, f, path := codexNode(t, proto.StatusIdle, cxTimestamplessAsk)
	f.setScreen(cxPane, cxEmpty)
	sent := codexTUI(t, f, path)
	card := onlyCard(t, n).ix
	answers := map[string]string{"Which color?": "Green"}
	if err := n.codexAnswerAt(context.Background(), cxID, card.ID, card.CreatedAt, proto.Resolution{Answers: answers}); err != nil {
		t.Fatalf("the displayed occurrence could not be answered: %v (code %s)", err, refusalCode(err))
	}
	if len(*sent) != 1 {
		t.Fatalf("answers typed = %q, want exactly one", *sent)
	}
}

func TestCodexTimestamplessQuestionDoesNotReannounce(t *testing.T) {
	n, _, _ := codexNode(t, proto.StatusIdle, cxTimestamplessAsk)
	hub := newScriptHub(t, answerWith(proto.Resolution{}), notifyOK)
	n.peer = hub.n.peer
	n.syncCodexCards(context.Background())
	waitFor(t, "the first timestamp-less Codex interaction list", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.codexLists) == 1
	})
	n.cx.mu.Lock()
	first := n.cx.sentOccurrences
	n.cx.mu.Unlock()
	n.syncCodexCards(context.Background())
	n.cx.mu.Lock()
	second := n.cx.sentOccurrences
	n.cx.mu.Unlock()
	if second != first {
		t.Fatalf("one open question changed occurrence between polls:\nfirst  %q\nsecond %q", first, second)
	}
	hub.mu.Lock()
	lists := len(hub.codexLists)
	hub.mu.Unlock()
	if lists != 1 {
		t.Fatalf("interaction lists after an unchanged poll = %d, want 1", lists)
	}
}

func TestCodexTimestamplessQuestionReplacementGetsANewOccurrence(t *testing.T) {
	n, f, path := codexNode(t, proto.StatusIdle, cxTimestamplessAsk)
	f.setScreen(cxPane, cxEmpty)
	sent := codexTUI(t, f, path)
	first := onlyCard(t, n).ix
	appendLine(t, path, cxUserLine("moving on"))
	if cards := n.codexCardsNow(context.Background(), ""); len(cards) != 0 {
		t.Fatalf("the answered timestamp-less question is still open: %+v", cards)
	}
	appendLine(t, path, cxTimestamplessAsk)
	second := onlyCard(t, n).ix
	if !second.CreatedAt.After(first.CreatedAt) {
		t.Fatalf("a reopened same-ID question kept the old occurrence: first=%s second=%s", first.CreatedAt, second.CreatedAt)
	}
	err := n.codexAnswerAt(context.Background(), cxID, first.ID, first.CreatedAt, proto.Resolution{Answers: map[string]string{"Which color?": "Red"}})
	if refusalCode(err) != screen.PromptChanged || len(*sent) != 0 {
		t.Fatalf("the earlier occurrence answered its replacement: err=%v code=%s typed=%q", err, refusalCode(err), *sent)
	}
}

func TestCodexSkipPublicationRequiresAnAsyncSourceTimestamp(t *testing.T) {
	n, f, path := codexNode(t, proto.StatusIdle, cxAsyncCall, cxAsyncOut, cxTimestamplessAsk, cxSyncCall)
	hub := newScriptHub(t, answerWith(proto.Resolution{}), notifyOK)
	n.peer = hub.n.peer
	n.syncCodexCards(t.Context())
	waitFor(t, "Codex card inventory", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.codexLists) == 1
	})
	hub.mu.Lock()
	cards, skipIDs := hub.codexLists[0], hub.codexSkipLists[0]
	hub.mu.Unlock()
	if len(cards) != 3 || len(skipIDs) != 1 {
		t.Fatalf("want three cards and one skippable card, got %+v, %v", cards, skipIDs)
	}
	for _, card := range cards {
		if card.CanCancel || (card.ToolUseID == "call_a1") != (proto.CodexQuestionID(card.ID) == skipIDs[0]) {
			t.Fatalf("unexpected cancellation capability: %+v (skip IDs %v)", card, skipIDs)
		}
	}
	if err := n.codexAnswer(t.Context(), cxID, string(skipIDs[0]), proto.Resolution{Cancel: true}); err == nil {
		t.Fatal("a direct node cancellation was accepted")
	}
	assertTrace(t, f.trace("pane.send_text", "pane.send_keys"), nil)
	appendLine(t, path, `{"type":"event_msg","payload":{"type":"task_complete"}}`)
	if cards := n.codexCardsNow(t.Context(), cxID); len(cards) != 2 {
		t.Fatalf("turn completion did not withdraw only the blocking question: %+v", cards)
	}
}

func TestCodexAnswerAsyncWithSingleRowFooter(t *testing.T) {
	for _, answer := range []string{"Blue", "Use a custom color"} {
		t.Run(answer, func(t *testing.T) {
			n, f, path := codexNode(t, proto.StatusIdle, cxAsyncCall, cxAsyncOut)
			f.setScreen(cxPane, "• Done.\n\n› Ask Codex to do anything\n  GPT-6-Astra high Fast · ~/project · Review project    ⚠ 1 warning · f2 to view\n")
			sent := codexTUI(t, f, path)
			err := n.codexAnswer(t.Context(), cxID, onlyCard(t, n).ix.ID, proto.Resolution{Answers: map[string]string{"Which color should the banner be?": answer}})
			if err != nil {
				t.Fatal(err)
			}
			want := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: "Which color should the banner be?", Answer: answer}})
			if len(*sent) != 1 || (*sent)[0] != want || len(n.codexCardsNow(t.Context(), "")) != 0 {
				t.Fatalf("answer was not taken once by its conversation: %q", *sent)
			}
		})
	}
}

// The reply's JSON escapes C0 controls but not DEL or C1 ones, and U+009B alone is a CSI to some terminals.
func TestCodexAnswerAsyncControls(t *testing.T) {
	n, f, path := codexNode(t, proto.StatusIdle, cxAsyncCall, cxAsyncOut)
	f.setScreen(cxPane, cxEmpty)
	sent := codexTUI(t, f, path)
	err := n.codexAnswer(context.Background(), cxID, onlyCard(t, n).ix.ID, proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Green\u009b201~\u009bZ\x7f"}})
	if err != nil {
		t.Fatal(err)
	}
	want := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: "Which color should the banner be?", Answer: "Green<U+009B>201~<U+009B>Z<U+007F>"}})
	if len(*sent) != 1 || (*sent)[0] != want {
		t.Errorf("sent %q, want %q", *sent, want)
	}
}

// The states the computer may be in when the answer comes: a draft refuses; the pager and the question pane step aside.
func TestCodexAnswerAsyncStates(t *testing.T) {
	answer := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Red"}}
	t.Run("draft", func(t *testing.T) {
		n, f, _ := codexNode(t, proto.StatusIdle, cxAsyncCall)
		f.setScreen(cxPane, cxBox("half typed"))
		err := n.codexAnswer(context.Background(), cxID, onlyCard(t, n).ix.ID, answer)
		if refusalCode(err) != screen.InputDraft || len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
			t.Errorf("err %v, typed %v", err, f.trace("pane.send_text", "pane.send_keys"))
		}
	})
	t.Run("approval", func(t *testing.T) {
		n, f, _ := codexNode(t, proto.StatusIdle, cxAsyncCall)
		f.setScreen(cxPane, screenFixture(t, "codex-0.163.0-exec-approval-120.txt"))
		err := n.codexAnswer(context.Background(), cxID, onlyCard(t, n).ix.ID, answer)
		if refusalCode(err) != screen.DialogOpen || len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
			t.Errorf("err %v, typed %v", err, f.trace("pane.send_text", "pane.send_keys"))
		}
	})
	for _, c := range []struct{ name, fixture, key string }{
		{"question pane", "codex-0.163.0-async-expanded-120.txt", "shift+right"},
		{"transcript pager", "codex-0.153.4-transcript-pending-approval-120.txt", "q"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, f, path := codexNode(t, proto.StatusIdle, cxAsyncCall)
			f.screenSteps(cxPane, isKeys(c.key), screenFixture(t, c.fixture), cxEmpty)
			sent := codexTUI(t, f, path)
			if err := n.codexAnswer(context.Background(), cxID, onlyCard(t, n).ix.ID, answer); err != nil {
				t.Fatal(err)
			}
			keys := f.trace("pane.send_keys")
			if len(keys) != 2 || keys[0] != call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{c.key}}) || len(*sent) != 1 {
				t.Errorf("keys %v, sent %v", keys, *sent)
			}
		})
	}
	t.Run("answered at the computer", func(t *testing.T) {
		n, f, path := codexNode(t, proto.StatusIdle, cxAsyncCall)
		f.setScreen(cxPane, cxEmpty)
		id := onlyCard(t, n).ix.ID
		appendLine(t, path, cxUserLine("green please"))
		err := n.codexAnswer(context.Background(), cxID, id, answer)
		if refusalCode(err) != screen.PromptChanged || len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
			t.Errorf("err %v, typed %v", err, f.trace("pane.send_text", "pane.send_keys"))
		}
	})
}

func TestCodexAnswerApproval(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		name  string
		r     proto.Resolution
		keys  string
		typed string
	}{
		{"allow", proto.Resolution{Allow: &yes}, "1", ""},
		{"always", proto.Resolution{Allow: &yes, Always: true}, "2", ""},
		{"deny", proto.Resolution{Allow: &no}, "3", ""},
		{"deny with a reason", proto.Resolution{Allow: &no, Message: "use wget instead"}, "3", "use wget instead"},
		{"deny with a reason with controls", proto.Resolution{Allow: &no, Message: "use wget\x1b[201~\x1b[Z\x15 instead"}, "3", "use wget<ESC>[201~<ESC>[Z<U+0015> instead"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, f, path := codexNode(t, proto.StatusBlocked)
			f.screenSteps(cxPane, isKeys(c.keys), screenFixture(t, "codex-0.163.0-exec-approval-120.txt"), cxEmpty)
			sent := codexTUI(t, f, path)
			card := onlyCard(t, n)
			if err := n.codexAnswer(context.Background(), cxID, card.ix.ID, c.r); err != nil {
				t.Fatal(err)
			}
			if keys := f.trace("pane.send_keys"); len(keys) == 0 || keys[0] != call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{c.keys}}) {
				t.Errorf("keys %v", keys)
			}
			if c.typed == "" && len(*sent) != 0 || c.typed != "" && (len(*sent) != 1 || (*sent)[0] != c.typed) {
				t.Errorf("sent %q", *sent)
			}
		})
	}
	t.Run("changed", func(t *testing.T) {
		n, f, _ := codexNode(t, proto.StatusBlocked)
		f.setScreen(cxPane, screenFixture(t, "codex-0.163.0-exec-approval-120.txt"))
		id := onlyCard(t, n).ix.ID
		f.setScreen(cxPane, screenFixture(t, "codex-0.153.4-exec-approval-120.txt")) // another command's approval
		err := n.codexAnswer(context.Background(), cxID, id, proto.Resolution{Allow: &yes})
		if refusalCode(err) != screen.PromptChanged || len(f.trace("pane.send_keys")) != 0 {
			t.Errorf("err %v, keys %v", err, f.trace("pane.send_keys"))
		}
	})
}

func TestCodexAnswerRejectsAnEarlierOccurrence(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusBlocked)
	approval := screenFixture(t, "codex-0.163.0-exec-approval-120.txt")
	f.setScreen(cxPane, approval)
	first := onlyCard(t, n)
	f.setScreen(cxPane, cxEmpty)
	if cards := n.codexCardsNow(context.Background(), cxID); len(cards) != 0 {
		t.Fatalf("empty-screen transition left cards: %+v", cards)
	}
	f.setScreen(cxPane, approval)
	replacement := onlyCard(t, n)
	if replacement.ix.ID != first.ix.ID || !replacement.ix.CreatedAt.After(first.ix.CreatedAt) {
		t.Fatalf("fixture did not create a later same-ID occurrence: first=%+v replacement=%+v", first.ix, replacement.ix)
	}
	allow := true
	_, err := request(t, n, "codex.answer", map[string]any{
		"session_id": cxID, "id": first.ix.ID, "created_at": first.ix.CreatedAt,
		"resolution": proto.Resolution{Allow: &allow},
	})
	if refusalCode(err) != screen.PromptChanged || len(f.trace("pane.send_keys", "pane.send_text")) != 0 {
		t.Fatalf("earlier occurrence answered its replacement: err=%v actions=%v", err, f.trace("pane.send_keys", "pane.send_text"))
	}
}

// cxOverlay is request_user_input's second question, the cursor on option sel, its notes field open with notes.
func cxOverlay(sel int, notes *string) string {
	rows := []string{"Small              one line", "Large              two lines", "None of the above  Optionally, add details in notes (tab)"}
	out := []string{"", "  Question 2/2 (1 unanswered)", "  How tall should it be?", ""}
	for i, r := range rows {
		mark := "   "
		if i+1 == sel {
			mark = "  ›"
		}
		out = append(out, mark+" "+string(rune('1'+i))+". "+r)
	}
	out = append(out, "")
	if notes != nil {
		text := *notes
		if text == "" {
			text = "Add notes"
		}
		out = append(out, "  › "+text, "", "  tab or esc to clear notes | enter to submit all")
	} else {
		out = append(out, "  tab to add notes | enter to submit all | ←/→ to navigate questions | esc to interrupt")
	}
	return strings.Join(out, "\n") + "\n"
}

func TestCodexAnswerOverlay(t *testing.T) {
	n, f, path := codexNode(t, proto.StatusBlocked, cxSyncCall)
	open, typed := "", "Medium"
	steps := []struct {
		after  func(herdrCall) bool
		screen string
	}{
		{isKeys("2"), cxOverlay(1, nil)},
		{isKeys("down", "down", "tab"), cxOverlay(3, &open)},
		{func(c herdrCall) bool { return c.Method == "pane.send_text" }, cxOverlay(3, &typed)},
		{isKeys("enter"), cxEmpty},
	}
	f.setScreen(cxPane, screenFixture(t, "codex-0.163.0-plan-question-120.txt"))
	var mu sync.Mutex
	at := 0
	f.after(func(c herdrCall) {
		mu.Lock()
		defer mu.Unlock()
		if at < len(steps) && steps[at].after(c) {
			f.setScreen(cxPane, steps[at].screen)
			if at == len(steps)-1 {
				appendLine(t, path, cxToday(cxSyncOut))
			}
			at++
		}
	})
	card := onlyCard(t, n)
	if card.ix.Questions[0].Header != "Color" || card.ix.Questions[1].Options[1].Description != "two lines" {
		t.Errorf("card %+v", card.ix)
	}
	err := n.codexAnswer(context.Background(), cxID, card.ix.ID, proto.Resolution{Answers: map[string]string{
		"Which color should the banner be?": "Blue", "How tall should it be?": "Medium\x15",
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertTrace(t, f.trace("pane.send_text", "pane.send_keys"), []string{
		call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{"2"}}),
		call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{"down", "down", "tab"}}),
		call("pane.send_text", map[string]any{"pane_id": cxPane, "text": pasteStart + "Medium<U+0015>" + pasteEnd}),
		call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{"enter"}}),
	})
}

func TestCodexAnswerOverlayBusy(t *testing.T) {
	// Someone is typing notes into the question at the computer: nothing is pressed.
	n, f, _ := codexNode(t, proto.StatusBlocked, cxSyncCall)
	notes := strings.Replace(screenFixture(t, "codex-0.153.4-plan-question-notes-120.txt"), "› Add notes", "› Purp", 1)
	f.setScreen(cxPane, notes)
	err := n.codexAnswer(context.Background(), cxID, onlyCard(t, n).ix.ID, proto.Resolution{Answers: map[string]string{
		"Which color should the banner be?": "Red", "How tall should it be?": "Small",
	}})
	if refusalCode(err) != screen.DialogOpen || len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
		t.Errorf("err %v, typed %v", err, f.trace("pane.send_text", "pane.send_keys"))
	}
}

func TestCodexSend(t *testing.T) {
	compactFooter := "  GPT-6.1-Sol xhigh · ~/project · Main [default]    Goal achieved (30m)\n" +
		"  ← for agents · ? for shortcuts\n"
	t.Run("compact empty composer", func(t *testing.T) {
		n, f, path := codexNode(t, proto.StatusBlocked)
		f.setScreen(cxPane, "• Done.\n\n› Ask Codex to do anything\n"+compactFooter)
		f.reply("agent.prompt", herdrFail{Code: "agent_blocked", Message: "agent is blocked and requires interactive input"})
		sent := codexTUI(t, f, path)
		if _, err := request(t, n, "session.send", map[string]any{"session_id": cxID, "text": "check the current status"}); err != nil {
			t.Fatal(err)
		}
		if len(*sent) != 1 || (*sent)[0] != "check the current status" {
			t.Errorf("sent %q", *sent)
		}
	})
	t.Run("compact genuine draft", func(t *testing.T) {
		n, f, _ := codexNode(t, proto.StatusIdle)
		f.setScreen(cxPane, "• Done.\n\n› half typed\n  keep this line too\n"+compactFooter)
		_, err := request(t, n, "session.send", map[string]any{"session_id": cxID, "text": "hello"})
		if refusalCode(err) != screen.InputDraft || len(f.trace("agent.prompt", "pane.send_text", "pane.send_keys")) != 0 {
			t.Errorf("err %v, calls %v", err, f.trace("agent.prompt", "pane.send_text", "pane.send_keys"))
		}
	})
	t.Run("draft", func(t *testing.T) {
		n, f, _ := codexNode(t, proto.StatusIdle)
		f.setScreen(cxPane, cxBox("half typed"))
		_, err := request(t, n, "session.send", map[string]any{"session_id": cxID, "text": "hello"})
		if refusalCode(err) != screen.InputDraft || len(f.trace("agent.prompt", "pane.send_text")) != 0 {
			t.Errorf("err %v, calls %v", err, f.trace("agent.prompt", "pane.send_text"))
		}
	})
	// herdr will not prompt a Codex with an async question open; its empty box takes the message typed.
	t.Run("blocked", func(t *testing.T) {
		n, f, path := codexNode(t, proto.StatusBlocked)
		f.setScreen(cxPane, cxEmpty)
		f.reply("agent.prompt", herdrFail{Code: "agent_blocked", Message: "agent is blocked and requires interactive input"})
		sent := codexTUI(t, f, path)
		if _, err := request(t, n, "session.send", map[string]any{"session_id": cxID, "text": "hello there"}); err != nil {
			t.Fatal(err)
		}
		if len(*sent) != 1 || (*sent)[0] != "hello there" {
			t.Errorf("sent %q", *sent)
		}
	})
}

// Someone moved on to the second question at the computer: the answer starts by going back to the first.
func TestCodexAnswerOverlayFromLaterQuestion(t *testing.T) {
	n, f, path := codexNode(t, proto.StatusBlocked, cxSyncCall)
	q1 := screenFixture(t, "codex-0.163.0-plan-question-120.txt")
	f.screenSteps(cxPane, func(c herdrCall) bool { return c.Method == "pane.send_keys" }, cxOverlay(1, nil), q1, cxOverlay(1, nil), cxEmpty)
	f.after(func(c herdrCall) {
		if isKeys("1")(c) {
			appendLine(t, path, cxToday(cxSyncOut))
		}
	})
	card := onlyCard(t, n)
	err := n.codexAnswer(context.Background(), cxID, card.ix.ID, proto.Resolution{Answers: map[string]string{
		"Which color should the banner be?": "Red", "How tall should it be?": "Small",
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertTrace(t, f.trace("pane.send_keys"), []string{
		call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{"ctrl+p"}}),
		call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{"1"}}),
		call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{"1"}}),
	})
}

// A thread Persona joined on its app-server gets its approvals and overlay questions from there (codex_remote_asks.go):
// the TUI is not read for those. Its async questions are messages, not requests, and stay cards of the rollout.
func TestCodexCardsOfJoinedThreads(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusBlocked, cxAsyncCall, cxSyncCall)
	f.setScreen(cxPane, screenFixture(t, "codex-0.163.0-exec-approval-120.txt"))
	if cards := n.codexCardsNow(context.Background(), ""); len(cards) != 2 {
		t.Fatalf("to begin with: %+v", cards) // the async and the overlay question (an overlay hides any approval)
	}
	n.codices = newCodexRegistry()
	home := canonicalCodexHome(filepath.Join(n.home, ".codex"), n.home)
	n.codices.config.LegacyHome = home // the default home keeps the thread ids as they are
	if id := n.registerCodex(home, cxID, ""); id != cxID {
		t.Fatalf("registered as %q", id)
	}
	remote := &codexRemote{n: n, spec: proto.CodexServer{ID: "daemon", Home: home}, ready: true,
		threads: map[string]remoteThread{cxID: {id: cxID, publicID: cxID, joined: true}}}
	n.codices.remotes = map[string]*codexRemote{"daemon": remote}
	f.reset()
	cards := n.codexCardsNow(context.Background(), "")
	if len(cards) != 1 || cards[0].ask == nil || !cards[0].ask.Async {
		t.Errorf("joined: %+v", cards)
	}
	if len(f.trace("pane.read")) != 0 {
		t.Errorf("a joined thread's screen was read: %v", f.trace("pane.read"))
	}
	if route, _ := n.codexRoute(cxID); route != codexRouteAppServer {
		t.Errorf("route %q", route)
	}
	remote.threads[cxID] = remoteThread{id: cxID, publicID: cxID}
	if cards := n.codexCardsNow(context.Background(), ""); len(cards) != 2 {
		t.Errorf("seen on an app-server but not joined: %+v", cards)
	}
	if route, note := n.codexRoute(cxID); route != codexRouteTerminal || note == "" {
		t.Errorf("route %q %q", route, note)
	}
}

func TestCodexSyncListsSameIDReplacementWithoutAnEmptySync(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusBlocked)
	hub := newScriptHub(t, answerWith(proto.Resolution{}), notifyOK)
	n.peer = hub.n.peer
	approval := screenFixture(t, "codex-0.163.0-exec-approval-120.txt")
	f.setScreen(cxPane, approval)
	first := onlyCard(t, n).ix
	n.syncCodexCards(context.Background())
	waitFor(t, "the first Codex interaction list", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.codexLists) == 1
	})
	// A targeted answer scan observed A gone, but no empty full sync ran before B
	// appeared. Only A's occurrence cache is cleared; its ID remains in cx.sent.
	n.cx.mu.Lock()
	n.cx.created.ClearID(first.ID)
	n.cx.mu.Unlock()
	f.setScreen(cxPane, approval)
	n.syncCodexCards(context.Background())
	waitFor(t, "the same-ID replacement Codex interaction list", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.codexLists) == 2
	})
	hub.mu.Lock()
	got := append([]proto.Interaction(nil), hub.codexLists[1]...)
	hub.mu.Unlock()
	if len(got) != 1 || got[0].ID != first.ID || !got[0].CreatedAt.After(first.CreatedAt) {
		t.Fatalf("replacement list = %+v, want the same ID with a later occurrence than %s", got, first.CreatedAt)
	}
}

// A card handed back to the computer stays off the phone while Codex asks it, and the same approval asked again
// later is a new card (#3766: the hand-back used to keep it off the phone until the node restarted).
func TestCodexDismissedApprovalComesBack(t *testing.T) {
	old := codexHold
	codexHold = 150 * time.Millisecond
	t.Cleanup(func() { codexHold = old })
	n, f, _ := codexNode(t, proto.StatusBlocked)
	approval := screenFixture(t, "codex-0.163.0-exec-approval-120.txt")
	f.setScreen(cxPane, approval)
	id := onlyCard(t, n).ix.ID
	n.syncCodexCards(context.Background())
	if n.cx.sent != id {
		t.Fatalf("listed %q, want %q", n.cx.sent, id)
	}
	if err := n.codexAnswer(context.Background(), cxID, id, proto.Resolution{Dismiss: true}); err != nil {
		t.Fatal(err)
	}

	// Still asked on the computer for well past codexHold: each sync sees it again, so it stays the computer's.
	for end := time.Now().Add(4 * codexHold); time.Now().Before(end); time.Sleep(codexHold / 5) {
		n.syncCodexCards(context.Background())
		if n.cx.sent != "" {
			t.Fatalf("still asked on the computer but listed: %q", n.cx.sent)
		}
	}

	// Answered at the computer (one screen read without it), then the same approval asked again at once: a new card.
	f.setScreen(cxPane, cxEmpty)
	n.syncCodexCards(context.Background())
	f.setScreen(cxPane, approval)
	n.syncCodexCards(context.Background())
	if n.cx.sent != id {
		t.Fatalf("the same approval asked again: listed %q, want %q", n.cx.sent, id)
	}
}

// A screen read that fails says nothing about the dialog: a handed-back card is not forgotten for it.
func TestCodexDismissedApprovalKeptOverAFailedRead(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusBlocked)
	f.setScreen(cxPane, screenFixture(t, "codex-0.163.0-exec-approval-120.txt"))
	id := onlyCard(t, n).ix.ID
	if err := n.codexAnswer(context.Background(), cxID, id, proto.Resolution{Dismiss: true}); err != nil {
		t.Fatal(err)
	}
	n.agents[cxID] = host.Agent{Agent: "codex", PaneID: cxPane, AgentStatus: proto.StatusWorking, Cwd: "/private/tmp/project"}
	n.syncCodexCards(context.Background()) // not blocked: the screen is not read
	n.agents[cxID] = host.Agent{Agent: "codex", PaneID: cxPane, AgentStatus: proto.StatusBlocked, Cwd: "/private/tmp/project"}
	n.syncCodexCards(context.Background())
	if n.cx.sent != "" {
		t.Fatalf("listed again without the dialog having gone: %q", n.cx.sent)
	}
}

// An approval answered on the phone and asked again right after its dialog left the screen is listed at once, not
// after codexHold (#4585): one screen read with no approval on it ends the hold. A question card keeps its hold.
func TestCodexAnsweredApprovalAskedAgainIsListedAtOnce(t *testing.T) {
	yes := true
	n, f, path := codexNode(t, proto.StatusBlocked)
	approval := screenFixture(t, "codex-0.163.0-exec-approval-120.txt")
	f.screenSteps(cxPane, isKeys("1"), approval, cxEmpty)
	_ = codexTUI(t, f, path)
	id := onlyCard(t, n).ix.ID
	if err := n.codexAnswer(context.Background(), cxID, id, proto.Resolution{Allow: &yes}); err != nil {
		t.Fatal(err)
	}
	n.syncCodexCards(context.Background()) // the dialog is gone: a screen read without it
	if n.cx.sent != "" {
		t.Fatalf("listed with no dialog: %q", n.cx.sent)
	}
	f.setScreen(cxPane, approval) // Codex asks the same approval again
	n.syncCodexCards(context.Background())
	if n.cx.sent != id {
		t.Fatalf("the same approval asked again: listed %q, want %q at once", n.cx.sent, id)
	}

	// Held but never seen gone (the screen not read: the session not blocked), it stays held.
	n.cx.hold(cxID, id)
	n.agents[cxID] = host.Agent{Agent: "codex", PaneID: cxPane, AgentStatus: proto.StatusWorking, Cwd: "/private/tmp/project"}
	n.syncCodexCards(context.Background())
	n.agents[cxID] = host.Agent{Agent: "codex", PaneID: cxPane, AgentStatus: proto.StatusBlocked, Cwd: "/private/tmp/project"}
	n.syncCodexCards(context.Background())
	if n.cx.sent != "" {
		t.Fatalf("listed during its hold without the dialog having gone: %q", n.cx.sent)
	}
}

func TestTerminalCodexAnswerWaitsBeforeTyping(t *testing.T) {
	for name, screenText := range map[string]string{
		"running command": "• Waiting for background terminal (20s • esc to interrupt)\n\n",
		"compaction":      "• Compacting context (20s • esc to interrupt)\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			n, f, path := codexNode(t, proto.StatusIdle, cxAsyncCall, cxAsyncOut)
			f.setScreen(cxPane, screenText+cxEmpty)
			card := onlyCard(t, n).ix
			params := map[string]any{
				"session_id": cxID, "id": card.ID, "created_at": card.CreatedAt, "wait_until_idle": true,
				"resolution": proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Green"}},
			}
			if _, err := request(t, n, "codex.answer", params); refusalCode(err) != "codex_answer_busy" {
				t.Errorf("busy answer = %v (%s), want a safe retry", err, refusalCode(err))
			}
			if got := f.trace("pane.send_text", "pane.send_keys"); len(got) != 0 {
				t.Fatalf("typed into a busy terminal: %v", got)
			}
			f.setScreen(cxPane, cxEmpty)
			sent := codexTUI(t, f, path)
			if _, err := request(t, n, "codex.answer", params); err != nil {
				t.Fatal(err)
			}
			if len(*sent) != 1 || len(n.codexCardsNow(t.Context(), cxID)) != 0 {
				t.Fatalf("expected one confirmed answer, sent %q", *sent)
			}
		})
	}
}

func TestTerminalCodexAnswerRequiresMatchingReceipt(t *testing.T) {
	for _, outcome := range []string{"latency", "unrelated turn", "different answer"} {
		t.Run(outcome, func(t *testing.T) {
			n, f, path := codexNode(t, proto.StatusIdle, cxAsyncCall, cxAsyncOut)
			f.setScreen(cxPane, cxEmpty)
			card := onlyCard(t, n)
			submitted := make(chan string, 1)
			var typed string
			f.after(func(c herdrCall) {
				switch {
				case c.Method == "pane.send_text":
					typed = unpaste(str(c.Params["text"]))
					f.setScreen(cxPane, cxBox(typed))
				case isKeys("enter")(c):
					f.setScreen(cxPane, cxEmpty)
					submitted <- typed
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				result <- n.codexAnswerAtMode(ctx, cxID, card.ix.ID, card.ix.CreatedAt,
					proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Green"}}, true)
			}()
			var reply string
			select {
			case reply = <-submitted:
			case err := <-result:
				t.Fatalf("answer stopped before Enter: %v", err)
			case <-ctx.Done():
				t.Fatal("no Enter")
			}
			select {
			case err := <-result:
				t.Fatalf("answer completed before a receipt: %v", err)
			case <-time.After(3 * codexPoll):
			}

			want := ""
			switch outcome {
			case "unrelated turn":
				reply, want = "A new prompt", proto.CodexAnswerGone
			case "different answer":
				reply, want = strings.Replace(reply, "Green", "Blue", 1), proto.CodexAnswerGone
			}
			appendLine(t, path, cxUserLine(reply))
			select {
			case err := <-result:
				if (want == "" && err != nil) || refusalCode(err) != want {
					t.Fatalf("receipt returned %v (%s), want %q", err, refusalCode(err), want)
				}
			case <-ctx.Done():
				t.Fatal("no answer result")
			}
			if got := f.trace("pane.send_text", "pane.send_keys"); len(got) != 2 {
				t.Fatalf("a delayed receipt must not cause another write: %v", got)
			}
		})
	}
}

func TestTerminalCodexAnswerChecksRolloutWhileScreenLooksIdle(t *testing.T) {
	const start = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"busy"}}`
	const done = `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"busy"}}`
	n, f, path := codexNode(t, proto.StatusIdle, cxAsyncCall, cxAsyncOut, start)
	f.setScreen(cxPane, cxEmpty)
	card := onlyCard(t, n).ix
	answers := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Green"}}
	if err := n.codexAnswerAtMode(t.Context(), cxID, card.ID, card.CreatedAt, answers, true); refusalCode(err) != proto.CodexAnswerBusy {
		t.Fatalf("active rollout answer = %v (%s)", err, refusalCode(err))
	}
	if got := f.trace("pane.send_text", "pane.send_keys"); len(got) != 0 {
		t.Fatalf("typed during a running rollout: %v", got)
	}
	appendLine(t, path, done)
	sent := codexTUI(t, f, path)
	if err := n.codexAnswerAtMode(t.Context(), cxID, card.ID, card.CreatedAt, answers, true); err != nil || len(*sent) != 1 {
		t.Fatalf("idle answer = %v, sent %q", err, *sent)
	}
}

func TestTerminalCodexNativeBusyAnswer(t *testing.T) {
	for _, outcome := range []string{"confirmed", "inline code", "different code", "custom", "wrong question", "unknown pane", "lost receipt", "draft", "custom draft", "compaction", "multiple questions", "legacy manager", "native draft choice"} {
		t.Run(outcome, func(t *testing.T) {
			sourceQuestion := "Which color should the banner be?"
			displayQuestion := sourceQuestion
			if outcome == "inline code" || outcome == "different code" {
				sourceQuestion = "Which color should `palette.go` use for `Accent`?"
				displayQuestion = "Which color should palette.go use for Accent?"
				if outcome == "different code" {
					displayQuestion = strings.Replace(displayQuestion, "Accent", "Accent2", 1)
				}
			}
			call := strings.ReplaceAll(cxAsyncCall, "Which color should the banner be?", sourceQuestion)
			n, f, path := codexNode(t, proto.StatusWorking, call, cxAsyncOut, `{"type":"event_msg","payload":{"type":"task_started","turn_id":"busy"}}`)
			collapsed := "• Working (10s • esc to interrupt)\n• Queued follow-up inputs\n  ? 1 question\n    ⇧← to answer\n\n› Ask Codex to do anything\n\n  GPT-6 low · /private/tmp/project\n"
			if outcome == "multiple questions" {
				appendLine(t, path, cxToday(strings.ReplaceAll(cxAsyncCall, "call_a1", "call_a2")))
			}
			if outcome == "compaction" {
				collapsed = strings.ReplaceAll(collapsed, "Working (10s", "Compacting context (10s")
			}
			if outcome == "draft" {
				collapsed = strings.ReplaceAll(collapsed, "Ask Codex to do anything", "A local draft")
			}
			labels := []string{"Red", "Green", "Blue", "Other"}
			if outcome == "custom draft" || outcome == "native draft choice" {
				labels[3] = "Local native draft"
			}
			selected := 0
			render := func() string {
				title := displayQuestion
				if outcome == "wrong question" {
					title = "An unrelated question?"
				}
				pane := "• Queued follow-up inputs\n\n  " + title + "\n\n"
				for i, label := range labels {
					cursor := "  "
					if i == selected {
						cursor = "› "
					}
					pane += fmt.Sprintf("  %s%d. %s\n", cursor, i+1, label)
				}
				pane += "\n  enter submit   ⌃] skip   ⇧→ main prompt\n"
				if outcome == "unknown pane" {
					return "Unknown native screen"
				}
				return pane
			}
			f.setScreen(cxPane, collapsed)
			card := n.codexCardsNow(t.Context(), cxID)[0]
			answer := "Green"
			if outcome == "custom" || outcome == "custom draft" {
				answer = "Golden kiwi"
			}
			resolution := proto.Resolution{Answers: map[string]string{sourceQuestion: answer}}
			writes, texts := 0, 0
			f.after(func(c herdrCall) {
				switch {
				case isKeys("shift+left")(c):
					f.setScreen(cxPane, render())
				case isKeys("down")(c):
					selected++
					f.setScreen(cxPane, render())
				case c.Method == "pane.send_text":
					texts++
					labels[selected] = unpaste(str(c.Params["text"]))
					f.setScreen(cxPane, render())
				case isKeys("enter")(c):
					writes++
					f.setScreen(cxPane, collapsed)
					if outcome == "confirmed" || outcome == "inline code" || outcome == "custom" {
						msg, err := codexReplyText(&card, resolution)
						if err != nil {
							t.Fatal(err)
						}
						appendLine(t, path, cxUserLine(msg))
					}
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := n.codexAnswerAtDelivery(ctx, cxID, card.ix.ID, card.ix.CreatedAt, resolution, true, outcome != "legacy manager")
			want := ""
			if outcome != "confirmed" && outcome != "inline code" && outcome != "custom" {
				want = proto.CodexAnswerBusy
			}
			if outcome == "lost receipt" {
				want = proto.AnswerUnconfirmed
			}
			if refusalCode(err) != want || (want == "" && err != nil) {
				t.Fatalf("result %v (%s), want %s", err, refusalCode(err), want)
			}
			expected := 1
			if want == proto.CodexAnswerBusy {
				expected = 0
			}
			expectedTexts := 0
			if outcome == "custom" {
				expectedTexts = 1
			}
			if writes != expected || texts != expectedTexts {
				t.Fatalf("submissions=%d, texts=%d", writes, texts)
			}
			if want == "" { // A second delivery for the resolved occurrence cannot type again.
				_ = n.codexAnswerAtDelivery(ctx, cxID, card.ix.ID, card.ix.CreatedAt, resolution, true, outcome != "legacy manager")
				if writes != 1 {
					t.Fatalf("duplicate submission: %d", writes)
				}
			}
		})
	}
}
