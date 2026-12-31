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

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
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

func checkDesktopAnswerWait(t *testing.T, err error, want string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodexAnswerBusy {
		t.Fatalf("expected a queued desktop answer, got %v", err)
	}
	var data codexask.BusyAnswerData
	if json.Unmarshal(re.Data, &data) != nil || data.Delivered != "none" || data.Reason != want {
		t.Fatalf("wait detail = %s, want delivered=none reason=%s", re.Data, want)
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
	checkDesktopAnswerWait(t, err, "working")
	if len(bus.turns) != 0 {
		t.Fatal("started another turn while Codex was working")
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
	var re *rpc.Error
	if err := <-done; !errors.As(err, &re) || re.Code != proto.CodexAnswerGone {
		t.Fatalf("another answer counted as a receipt: %v", err)
	}
	if len(bus.turns) != 0 {
		t.Fatal("duplicate submission")
	}
}

func TestCodexDesktopQueuedAnswerStopsAfterLocalReply(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	appendLines(t, rollout, cxToday(`{"timestamp":"2026-11-01T13:40:28.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}`), cxToday(cxAsyncItemLine))
	appChatRow(t, n)
	card := onlyCard(t, n)
	question := card.ix.Questions[0].Question
	answer := proto.Resolution{Answers: map[string]string{question: "Blue"}}
	deliver := func() error {
		return n.codexAnswerAtDelivery(t.Context(), id, card.ix.ID, card.ix.CreatedAt, answer, true, true)
	}
	checkDesktopAnswerWait(t, deliver(), "working")
	// The user chooses the same option on the desktop before the next retry.
	reply := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: question, Answer: "Blue"}})
	appendLine(t, rollout, cxUserLine(reply))
	if err := deliver(); refusalCode(err) != proto.CodexAnswerGone || len(bus.turns) != 0 {
		t.Fatalf("retry after local answer = %v, sends = %d", err, len(bus.turns))
	}
}

func TestCodexDesktopWorkingQuestionOwnerRefresh(t *testing.T) {
	n, _, _, rollout := appEffortChat(t)
	appendLines(t, rollout, cxToday(`{"timestamp":"2026-11-01T13:40:28.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}`), cxToday(cxAsyncItemLine))
	appChatRow(t, n)
	card := onlyCard(t, n)
	src := *card.desktop
	_, c := connectRemoteFixture(t, n, src.home, "running-owner", src.thread)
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
}

// ownedAppQuestion is a question of an App chat an app-server also runs, in the state change leaves the thread.
func ownedAppQuestion(t *testing.T, n *Node, change func(*remoteThread)) (codexCard, *remoteFixture) {
	t.Helper()
	appChatRow(t, n)
	src := *onlyCard(t, n).desktop
	f, c := connectRemoteFixture(t, n, src.home, "running-owner", src.thread)
	c.mu.Lock()
	thread := c.threads[src.thread]
	change(&thread)
	c.threads[src.thread] = thread
	c.mu.Unlock()
	appChatRow(t, n)
	return onlyCard(t, n), f
}

func appAnswer(card codexCard, answer string) proto.Resolution {
	return proto.Resolution{Answers: map[string]string{card.ix.Questions[0].Question: answer}}
}

func TestCodexDesktopUnavailablePreflightRetriesWhenQueued(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	appendLines(t, rollout, cxToday(cxAsyncItemLine))
	appChatRow(t, n)
	card := onlyCard(t, n)
	pass := newListRound()
	pass.rollouts.markHomeUnavailable(card.desktop.home, codexhome.HomeFailure{})
	n.codexSessionsIn(map[string]bool{}, pass)
	err := n.answerCodexDesktop(t.Context(), id, &card, appAnswer(card, "Blue"), true, true)
	checkDesktopAnswerWait(t, err, "transcript_unavailable")
	if err := n.answerCodexDesktop(t.Context(), id, &card, appAnswer(card, "Blue"), false, false); refusalCode(err) != "codex_read_only" {
		t.Fatalf("a sender that cannot wait = %v, want codex_read_only", err)
	}
	if len(bus.turns) != 0 {
		t.Fatal("answered a question whose record cannot be read")
	}
}

func TestCodexDesktopQuestionWaitsBehindHeldMessage(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	appendLines(t, rollout, cxToday(cxAsyncItemLine))
	appChatRow(t, n)
	card := onlyCard(t, n)
	thread := codexdesktop.DesktopQueue.ThreadFor(toCdxSource(*card.desktop))
	thread.SeedHeld([]codexdesktop.Message{codexdesktop.NewMessage("", "held", nil, "", "")}, true)
	defer thread.SeedHeld(nil, false)
	err := n.answerCodexDesktop(t.Context(), id, &card, appAnswer(card, "Blue"), true, true)
	checkDesktopAnswerWait(t, err, "delivery_busy")
	if len(thread.Held()) != 1 || len(bus.turns) != 0 {
		t.Fatal("answer bypassed or changed the held message")
	}
}

func TestCodexDesktopQuestionWaitsForOwnerWithoutTurnID(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	appendLines(t, rollout, cxToday(cxAsyncItemLine))
	card, f := ownedAppQuestion(t, n, func(t *remoteThread) { t.status, t.turn = proto.StatusWorking, "" })
	err := n.answerCodexDesktop(t.Context(), id, &card, appAnswer(card, "Blue"), true, true)
	checkDesktopAnswerWait(t, err, "working")
	if f.count("turn/steer")+f.count("turn/start")+f.count("thread/queue/add") != 0 || len(bus.turns) != 0 {
		t.Fatal("submitted an answer without a pinned turn")
	}
}

func TestCodexDesktopWorkingQuestionSteersOnlyOwningTurn(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	appendLines(t, rollout, cxToday(`{"timestamp":"2026-11-01T13:40:28.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}`), cxToday(cxAsyncItemLine))
	card, f := ownedAppQuestion(t, n, func(t *remoteThread) { t.status, t.turn = proto.StatusWorking, "turn-a" })
	var steered map[string]any
	f.mu.Lock()
	f.response = func(method string, p map[string]any) (any, bool) {
		if method != "turn/steer" {
			return nil, false
		}
		steered = p
		appendLine(t, rollout, cxUserLine(p["input"].([]any)[0].(map[string]any)["text"].(string)))
		return map[string]any{"turnId": "turn-a"}, true
	}
	f.mu.Unlock()
	if err := n.answerCodexDesktop(t.Context(), id, &card, appAnswer(card, "Blue"), true, true); err != nil {
		t.Fatal(err)
	}
	if f.count("turn/steer") != 1 || steered["expectedTurnId"] != "turn-a" || steered["threadId"] != card.desktop.thread || steered["clientUserMessageId"] == "" {
		t.Fatalf("wrong delivery: %v", steered)
	}
	if f.count("turn/start")+f.count("thread/queue/add") != 0 || len(bus.turns) != 0 {
		t.Fatal("the answer went in a second way")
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
	pass := newListRound()
	pass.rolloutFacts().markHomeUnavailable(first.desktop.home, codexhome.HomeFailure{})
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
	pass := newListRound()
	pass.rolloutFacts().markHomeUnavailable(first.desktop.home, codexhome.HomeFailure{})
	// A read that started before the latest healthy scan finishes after it.
	r.publishQuestionSources(r.savedSeq-1, pass.codexFacts(), map[string]proto.Session{}, map[string]codexSource{})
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
	n.codexSessionsIn(map[string]bool{}, newListRound())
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
