//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestCodexDesktopAsyncQuestionWithoutPane(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	ctx := context.Background()

	appendLines(t, rollout, cxToday(cxAsyncItemLine))
	row := appChatRow(t, n)
	if row.PaneID != "" || row.Capabilities == nil || !row.Capabilities.Send ||
		!row.Capabilities.AnswerQuestions || row.Capabilities.Approve {
		t.Fatalf("expected a writable App chat with question support only: %+v", row.Capabilities)
	}
	wire, err := json.Marshal(row.Capabilities)
	if err != nil || !strings.Contains(string(wire), `"answer_questions":true`) {
		t.Fatalf("question capability missing from the wire: %s (%v)", wire, err)
	}
	cards := n.codexCardsNow(ctx, "")
	if len(cards) != 1 || len(cards[0].ix.Questions) != 1 || len(cards[0].ix.Questions[0].Options) != 3 {
		t.Fatalf("expected the App question and all of its options, got %+v", cards)
	}
	card := cards[0]
	answer := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}}
	if !card.ix.CanQueueAnswer || card.ix.CanInterruptAnswer {
		t.Fatalf("unexpected desktop delivery capabilities: %+v", card.ix)
	}
	done := make(chan error, 1)
	go func() { done <- n.codexAnswer(ctx, id, card.ix.ID, answer) }()
	select {
	case params := <-bus.turns:
		request := params["turnStart"].(map[string]any)["request"].(map[string]any)
		text := request["input"].([]any)[0].(map[string]any)["text"].(string)
		want := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: card.ix.Questions[0].Question, Answer: "Blue"}})
		if text != want {
			t.Fatalf("wrong reply: %s", text)
		}
		select {
		case err := <-done:
			t.Fatalf("bus acknowledgement completed the question: %v", err)
		default:
		}
		appendLine(t, rollout, cxUserLine(text))
	case <-time.After(5 * time.Second):
		t.Fatal("the desktop App did not receive the answer")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := n.codexAnswer(ctx, id, card.ix.ID, answer); err == nil {
		t.Fatal("a second submission of the same answer was accepted")
	}
	if cards := n.codexCardsNow(ctx, ""); len(cards) != 0 {
		t.Fatalf("the answered card remains open: %+v", cards)
	}
}

func TestCodexDesktopQueuedAnswerWaitsForIdleAndExactReceipt(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	appendLines(t, rollout, cxToday(`{"timestamp":"2026-11-01T13:40:28.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}`), cxToday(cxAsyncItemLine))
	appChatRow(t, n)
	card := onlyCard(t, n)
	answer := proto.Resolution{Answers: map[string]string{card.ix.Questions[0].Question: "Green"}}
	ctx := context.Background()
	err := n.codexAnswerAtDelivery(ctx, id, card.ix.ID, card.ix.CreatedAt, answer, true, true)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodexAnswerBusy || len(bus.turns) != 0 {
		t.Fatalf("running turn result %v, sends %d", err, len(bus.turns))
	}
	appendLine(t, rollout, cxToday(`{"timestamp":"2026-11-01T13:40:30.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-a"}}`))
	done := make(chan error, 1)
	go func() { done <- n.codexAnswerAtDelivery(ctx, id, card.ix.ID, card.ix.CreatedAt, answer, true, true) }()
	select {
	case params := <-bus.turns:
		req := params["turnStart"].(map[string]any)["request"].(map[string]any)
		text := req["input"].([]any)[0].(map[string]any)["text"].(string)
		if !strings.Contains(text, `"answer":"Green"`) {
			t.Fatal(text)
		}
		appendLine(t, rollout, cxUserLine(strings.Replace(text, `"answer":"Green"`, `"answer":"Blue"`, 1)))
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery once idle")
	}
	if err := <-done; !errors.As(err, &re) || re.Code != proto.CodexAnswerGone {
		t.Fatalf("another answer counted as a receipt: %v", err)
	}
	if len(bus.turns) != 0 {
		t.Fatal("duplicate submission")
	}
}

func TestCodexDesktopWorkingQuestionSteersOnlyOwningTurn(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	appendLines(t, rollout, cxToday(`{"timestamp":"2026-11-01T13:40:28.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}`), cxToday(cxAsyncItemLine))
	appChatRow(t, n)
	card := onlyCard(t, n)
	src := *card.desktop
	f, c := connectRemoteFixture(t, n, src.home, "running-owner", src.thread)
	c.mu.Lock()
	current := c.threads[src.thread]
	current.turn, current.status = "turn-a", proto.StatusWorking
	c.threads[src.thread] = current
	c.mu.Unlock()
	row := appChatRow(t, n)
	after := onlyCard(t, n)
	if row.SourceKind != "codex_app_server" || !row.Capabilities.AnswerQuestions || after.ix.ID != card.ix.ID ||
		!after.ix.CreatedAt.Equal(card.ix.CreatedAt) || !reflect.DeepEqual(after.ix.Questions, card.ix.Questions) {
		t.Fatalf("owner refresh lost native question or changed its occurrence: %+v", row.Capabilities)
	}
	f.mu.Lock()
	f.response = func(method string, params map[string]any) (any, bool) {
		if method != "turn/steer" {
			return nil, false
		}
		appendLine(t, rollout, cxUserLine(inputText(params)))
		return map[string]any{"turnId": "turn-a"}, true
	}
	f.mu.Unlock()
	r := proto.Resolution{Answers: map[string]string{card.ix.Questions[0].Question: "Blue"}}
	if err := n.codexAnswerAtDelivery(t.Context(), id, card.ix.ID, card.ix.CreatedAt, r, true, true); err != nil {
		t.Fatal(err)
	}
	sent := f.sent("turn/steer")
	if len(sent) != 1 || sent[0]["expectedTurnId"] != "turn-a" || sent[0]["threadId"] != src.thread || len(bus.turns) != 0 || f.count("turn/start") != 0 || f.count("thread/queue/add") != 0 {
		t.Fatalf("wrong desktop delivery: %v, follower starts %d", sent, len(bus.turns))
	}
}

func TestCodexDesktopQuestionSurvivesPartialInventory(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	appendLine(t, rollout, cxToday(cxAsyncItemLine))
	appChatRow(t, n)
	first := onlyCard(t, n)
	check := func(unknown bool) {
		t.Helper()
		card := onlyCard(t, n)
		if card.ix.ID != first.ix.ID || !card.ix.CreatedAt.Equal(first.ix.CreatedAt) ||
			!reflect.DeepEqual(card.ix.Questions, first.ix.Questions) || card.ix.QuestionSourceUnavailable != unknown {
			t.Fatalf("changed occurrence or availability: %+v", card.ix)
		}
		if unknown {
			r := proto.Resolution{Answers: map[string]string{card.ix.Questions[0].Question: "Blue"}}
			err := n.codexAnswerAtDelivery(t.Context(), id, card.ix.ID, card.ix.CreatedAt, r, true, true)
			var e *rpc.Error
			if !errors.As(err, &e) || e.Code != proto.CodexAnswerBusy || len(bus.turns) != 0 {
				t.Fatalf("unreadable source wrote or closed: %v", err)
			}
		}
	}
	pass := newCodexListPass()
	pass.markHomeUnavailable(first.desktop.home, codexHomeFailure{})
	n.codexSessionsIn(map[string]bool{}, pass)
	check(true)
	appChatRow(t, n)
	check(false)
	if err := os.Rename(rollout, rollout+".held"); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := os.Rename(rollout+".held", rollout); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestCodexOlderInventoryCannotHideNewerQuestion(t *testing.T) {
	n, id, _, rollout := appEffortChat(t)
	appendLine(t, rollout, cxToday(cxAsyncItemLine))
	appChatRow(t, n)
	first := onlyCard(t, n)
	r := n.codices
	pass := newCodexListPass()
	pass.markHomeUnavailable(first.desktop.home, codexHomeFailure{})
	// A read that started before the latest healthy scan finishes after it.
	r.publishQuestionSources(r.savedSeq-1, pass, map[string]proto.Session{}, map[string]codexSource{})
	card := onlyCard(t, n)
	if card.ix.QuestionSourceUnavailable || card.ix.ID != first.ix.ID || n.desktopQuestionUnavailable(id) {
		t.Fatal("late partial scan replaced healthy inventory")
	}
}

func TestRestingHerdrCodexHooksReviewIsBlocked(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusIdle)
	f.setScreen(cxPane, codexHooksReviewScreen)
	// Use the normal list. The resting-screen probe is deliberately asynchronous.
	rows := n.sessionList(t.Context(), false)
	n.dialogs.mu.Lock()
	dlg := n.dialogs.m[cxPane]
	if dlg != nil {
		dlg.at = time.Now().Add(-time.Minute)
	}
	n.dialogs.mu.Unlock()
	if dlg == nil {
		t.Fatalf("idle Herdr pane was never scheduled for reading: %d rows", len(rows))
	}
	waitFor(t, "idle Herdr terminal trust review", func() bool {
		for _, row := range n.sessionList(t.Context(), false) {
			if row.SessionID == cxID && row.Status == proto.StatusBlocked && row.AttentionReason == "Hooks need review" {
				return true
			}
		}
		return false
	})
	if !n.waitsOnUser(t.Context(), cxID) {
		t.Fatal("listed hooks review was not recognized by the force-close guard")
	}
}

func TestCodexDesktopQuestionHonorsTheSessionDirectoryBoundary(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)

	original, err := os.ReadFile(rollout)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), ".persona", "health", "topic")
	if err = os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	var meta struct{ Payload struct{ Cwd string } }
	if err = json.Unmarshal([]byte(strings.SplitN(string(original), "\n", 2)[0]), &meta); err != nil || meta.Payload.Cwd == "" {
		t.Fatal("fixture cwd missing")
	}
	if err = os.WriteFile(rollout, []byte(strings.ReplaceAll(string(original), meta.Payload.Cwd, other)), 0600); err != nil {
		t.Fatal(err)
	}
	appendLine(t, rollout, cxToday(cxAsyncItemLine))
	// The source is readable and has a known owner, but the fleet list excludes it.
	n.codexSessionsIn(map[string]bool{}, newCodexListPass())
	for _, s := range n.sessionList(t.Context(), false) {
		if s.SessionID == id {
			t.Fatalf("foreign session shown: cwd %q, expected %q, owned record %v", s.Cwd, other, n.ownsSessionRecord(id))
		}
	}
	if got := n.codexCardsNow(t.Context(), id); len(got) != 0 {
		t.Fatalf("published %d cards for a filtered session", len(got))
	}
	if len(bus.turns) != 0 {
		t.Fatal("foreign owner received input")
	}
}

func TestCodexDesktopUnavailablePreflightRetriesWhenQueued(t *testing.T) {
	n, id, _, rollout := appEffortChat(t)
	appendLines(t, rollout, cxToday(cxAsyncItemLine))
	appChatRow(t, n)
	card := onlyCard(t, n)
	answer := proto.Resolution{Answers: map[string]string{card.ix.Questions[0].Question: "Blue"}}
	n.codices.mu.Lock()
	if n.codices.unknownDesktopAsks == nil {
		n.codices.unknownDesktopAsks = map[string]bool{}
	}
	n.codices.unknownDesktopAsks[id] = true
	n.codices.mu.Unlock()

	err := n.codexReplyDesktop(context.Background(), id, &card, answer, true, true)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodexAnswerBusy {
		t.Fatalf("queued preflight unavailability = %v, want CodexAnswerBusy", err)
	}
	errLegacy := n.codexReplyDesktop(context.Background(), id, &card, answer, false, false)
	if !errors.As(errLegacy, &re) || re.Code != "codex_read_only" {
		t.Fatalf("legacy preflight unavailability = %v, want codex_read_only", errLegacy)
	}
}
