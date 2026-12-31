//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCardWakeOwnerAnswerRetriesThenNeedsYou(t *testing.T) {
	e := newRouteEnv(t, nil, false)
	ctx := context.Background()
	ix := askQuestion("ix_original_answer", "conv1")
	ix.MachineID, ix.ToolName = "server", "ask_user"
	ix.ToolInput = []byte(`{"decision_scope":"owner","owner_action":"spending"}`)
	q := &question{ix: ix}
	e.s.questions.mu.Lock()
	if e.s.questions.m == nil {
		e.s.questions.m = make(map[string]*question)
	}
	e.s.questions.m[ix.ID] = q
	e.s.questions.mu.Unlock()
	if err := e.s.askLaterEnded(ctx, q, proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "feat/x"}}); err != nil {
		t.Fatal(err)
	}
	first := e.noticeIn("conv1", "feat/x")
	firstID := prompts.RelayMessageID(first)
	if firstID == "" {
		t.Fatal("owner answer sent without turn identity")
	}

	sess := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	placeholder := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."}
	e.f.setItems(cardWakeInput(first), placeholder)
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	retry := e.noticeIn("conv1", "previous turn left this card unhandled")
	if !strings.Contains(retry, "feat/x") || prompts.RelayMessageID(retry) != firstID+"-retry" {
		t.Fatalf("retry lost the answer or its distinct delivery ID: %s", retry)
	}

	e.f.setItems(cardWakeInput(first), placeholder, cardWakeInput(retry), placeholder)
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	e.s.recoverCardWakes(ctx, "server", sess)
	id := "todo_ask_followup_" + ix.ID
	if _, ok := e.s.todoAsks(ctx)[id]; !ok {
		t.Fatalf("review of the unhandled answer is missing from Needs you: %s", id)
	}
	if got := len(e.f.noticesTo("conv1")); got != 2 {
		t.Fatalf("got %d wakeups, want original plus one retry", got)
	}
}

func TestCardWakeOwnerAnswerTextConfirmationDoesNotRetryOrEscalate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply []proto.Item
	}{
		{
			name: "plain_text_noop",
			reply: []proto.Item{
				{Role: "assistant", Kind: proto.KindText, Text: "Okay, I will not add tomorrow's event to reminders."},
			},
		},
		{
			name: "read_only_then_text",
			reply: []proto.Item{
				{Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "r1"},
				{Role: "user", Kind: proto.KindToolResult, ToolUseID: "r1", Text: "no existing reminder"},
				{Role: "assistant", Kind: proto.KindText, Text: "Checked your reminders and left tomorrow's event out as requested."},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRouteEnvWith(t, nil, false, func(convs []proto.Session) {
				convs[1].Title = "Daily reminders"
			})
			ctx := context.Background()
			ix := proto.Interaction{
				ID:        "ix_noop_" + tc.name,
				MachineID: "server",
				SessionID: "lead1",
				Kind:      proto.IxQuestion,
				ToolName:  "ask_user",
				ToolInput: []byte(`{"decision_scope":"owner","owner_action":"personal_action"}`),
				Questions: []proto.Question{{
					Question: "Add tomorrow's event to reminders?",
					Options:  []proto.QuestionOption{{Label: "Add it"}, {Label: "Don't add"}},
				}},
				CreatedAt: time.Now().UTC(),
			}
			q := &question{ix: ix}
			e.s.questions.mu.Lock()
			if e.s.questions.m == nil {
				e.s.questions.m = make(map[string]*question)
			}
			e.s.questions.m[ix.ID] = q
			e.s.questions.mu.Unlock()
			if err := e.s.askLaterEnded(ctx, q, proto.Resolution{
				Answers: map[string]string{"Add tomorrow's event to reminders?": "Don't add"},
			}); err != nil {
				t.Fatal(err)
			}
			first := e.noticeIn("lead1", "Don't add")
			firstID := prompts.RelayMessageID(first)
			if firstID == "" {
				t.Fatal("owner answer sent without turn identity")
			}

			items := append([]proto.Item{cardWakeInput(first)}, tc.reply...)
			e.f.setItems(items...)
			e.s.assistantTurnSettled(ctx, "server", "lead1")

			if got := len(e.f.noticesTo("lead1")); got != 1 {
				t.Fatalf("text confirmation triggered retry: got %d wakeups, want 1", got)
			}
			if got := len(queuedRelays(e.s, "lead1")); got != 0 {
				t.Fatalf("text confirmation queued %d relays, want 0", got)
			}
			id := "todo_ask_followup_" + ix.ID
			if _, ok := e.s.todoAsks(ctx)[id]; ok {
				t.Fatalf("text confirmation unexpectedly escalated to Needs you: %s", id)
			}
			e.s.relays.mu.Lock()
			wake := e.s.relays.st.CardWakes[firstID]
			e.s.relays.mu.Unlock()
			if !wake.Done {
				t.Fatal("text confirmation did not retire the card wake")
			}
		})
	}
}

func TestCardWakeOwnerAnswerNoOutputRetriesAndEscalatesWithContext(t *testing.T) {
	e := newRouteEnvWith(t, nil, false, func(convs []proto.Session) {
		convs[1].Title = "Daily reminders"
	})
	ctx := context.Background()
	ix := proto.Interaction{
		ID:        "ix_silent_answer",
		MachineID: "server",
		SessionID: "lead1",
		Kind:      proto.IxQuestion,
		ToolName:  "ask_user",
		ToolInput: []byte(`{"decision_scope":"owner","owner_action":"personal_action"}`),
		Questions: []proto.Question{{
			Question: "Add tomorrow's event to reminders?",
			Options:  []proto.QuestionOption{{Label: "Add it"}, {Label: "Don't add"}},
		}},
		CreatedAt: time.Now().UTC(),
	}
	q := &question{ix: ix}
	e.s.questions.mu.Lock()
	if e.s.questions.m == nil {
		e.s.questions.m = make(map[string]*question)
	}
	e.s.questions.m[ix.ID] = q
	e.s.questions.mu.Unlock()
	if err := e.s.askLaterEnded(ctx, q, proto.Resolution{
		Answers: map[string]string{"Add tomorrow's event to reminders?": "Add it"},
	}); err != nil {
		t.Fatal(err)
	}
	first := e.noticeIn("lead1", "Add it")
	firstID := prompts.RelayMessageID(first)
	if firstID == "" {
		t.Fatal("owner answer sent without turn identity")
	}

	silentSess := proto.Session{
		SessionID:     "lead1",
		MachineID:     "server",
		Title:         "Daily reminders",
		Assistant:     true,
		Status:        proto.StatusIdle,
		TurnError:     "This turn had no output",
		TurnErrorKind: proto.TurnErrorNoOutput,
	}
	e.f.setItems(cardWakeInput(first))
	e.s.recoverCardWakes(ctx, "server", silentSess)
	retry := e.noticeIn("lead1", "previous turn left this card unhandled")
	if !strings.Contains(retry, "Add it") || prompts.RelayMessageID(retry) != firstID+"-retry" {
		t.Fatalf("retry lost the answer or its distinct delivery ID: %s", retry)
	}

	e.f.setItems(cardWakeInput(first), cardWakeInput(retry))
	e.s.recoverCardWakes(ctx, "server", silentSess)
	if got := len(e.f.noticesTo("lead1")); got != 2 {
		t.Fatalf("got %d wakeups, want original plus one retry", got)
	}
	id := "todo_ask_followup_" + ix.ID
	ask, ok := e.s.todoAsks(ctx)[id]
	if !ok {
		t.Fatalf("escalated review is missing from Needs you: %s", id)
	}
	todo, ok := e.s.todoNow(id)
	if !ok {
		t.Fatalf("escalated to-do is missing: %s", id)
	}
	for _, want := range []string{
		"Add tomorrow's event to reminders?",
		"Add it",
		"Daily reminders",
	} {
		if !strings.Contains(todo.Notes, want) {
			t.Errorf("escalated to-do notes missing %q:\n%s", want, todo.Notes)
		}
	}
	if !strings.Contains(todo.Title, "Add tomorrow's event to reminders?") {
		t.Errorf("escalated to-do title %q does not include the original question", todo.Title)
	}
	if len(ask.Questions) != 1 || len(ask.Questions[0].Options) != 1 || !strings.Contains(ask.Questions[0].Options[0].Description, "Add it") {
		t.Errorf("Needs you option description missing user answer: %+v", ask.Questions)
	}
}

func (e *routeEnv) leaveCardUnhandled(ix proto.Interaction, to, want string) string {
	e.t.Helper()
	done := e.raise(ix)
	e.t.Cleanup(func() {
		_ = e.s.resolve(ix.ID, proto.Resolution{Dismiss: true})
		answerOf(e.t, done)
	})
	settle := func(items ...proto.Item) {
		e.f.setItems(items...)
		e.s.assistantTurnSettled(e.t.Context(), "server", to)
	}
	first := e.noticeIn(to, want)
	if prompts.RelayMessageID(first) == "" {
		e.t.Fatal("forwarded card sent without turn identity")
	}
	placeholder := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."}
	settle(cardWakeInput(first), placeholder)
	retry := e.noticeIn(to, "previous turn left this card unhandled")
	settle(cardWakeInput(first), placeholder, cardWakeInput(retry), placeholder)
	return retry
}

func TestCardWakeSupervisorRetriesThenReleasesPendingCard(t *testing.T) {
	for _, kind := range []string{proto.IxPermission, proto.IxQuestion} {
		t.Run(kind, func(t *testing.T) {
			e := newRouteEnv(t, nil, false)
			ix := askPermission("ix_pending_reviewer", "standalone-agent")
			if kind == proto.IxQuestion {
				ix = askQuestion(ix.ID, ix.SessionID)
				ix.ToolName, ix.ToolInput = "ask_user", []byte(`{"decision_scope":"internal"}`)
			}
			e.leaveCardUnhandled(ix, "conv1", "interaction_id="+ix.ID)
			waitFor(t, "original card visible and answerable", func() bool {
				v, ok := e.s.fleet.cards.View(ix.ID)
				return ok && !v.Routed() && v.Told() && !v.Ix().Delegating
			})
			shown := e.lastShown(ix.ID)
			if e.pushesOf(ix.ID) != 0 || shown.Delegating || kind == proto.IxQuestion && (shown.Delegate == nil || shown.Delegate.Reason == "") {
				t.Errorf("released: delegating=%t delegate=%+v pushes=%d", shown.Delegating, shown.Delegate, e.pushesOf(ix.ID))
			}
			requireSupervisionEqual(t, len(e.f.noticesTo("conv1")), 2, "got %d wakeups, want original plus one retry")
		})
	}
}

func TestCardWakeOnlyUsesItsOwnTurnAndSkipsPossibleActions(t *testing.T) {
	e := newRouteEnv(t, nil, false)
	ctx := context.Background()
	original := relayMsg{From: "ix_action", FromTitle: "Question", Tool: askAnswerTool, Owner: true, At: time.Now(), Text: "The owner chose A."}
	if err := e.s.deliverRelay(ctx, "server", "conv1", original); err != nil {
		t.Fatal(err)
	}
	first := e.noticeIn("conv1", "owner chose A")
	owner := cardWakeInput(first)
	owner.ClientMsgID = "owner-paste"
	e.f.setItems(owner, proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."})
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	if len(queuedRelays(e.s, "conv1")) != 0 {
		t.Fatal("an owner's pasted message was attributed to the card wake")
	}
	// A potentially mutating tool call may have taken effect even if its
	// result was lost. Replaying the user's decision could repeat the action.
	e.f.setItems(cardWakeInput(first), proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "apply"})
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	if len(queuedRelays(e.s, "conv1")) != 0 {
		t.Fatal("the hub retried despite a possible action")
	}
	e.s.relays.mu.Lock()
	wake := e.s.relays.st.CardWakes[relayMsgID("conv1", original)]
	e.s.relays.mu.Unlock()
	if !wake.Done {
		t.Fatal("the possible action did not retire the wake")
	}
	if turnread.ClassifyCardAnswerTurn([]proto.Item{{Kind: proto.KindToolUse, ToolName: "Read"}}) != turnread.CardAnswerReadOnly {
		t.Fatal("a read alone cannot settle an owner answer")
	}
}

func TestCardWakeSupervisionDigestEscalatesToNextRung(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ix := askQuestion("ix_supervision_card", "worker-1")
	retry := e.leaveCardUnhandled(ix, "lead1", ix.ID)
	if !strings.Contains(retry, "interaction_id="+ix.ID) || !strings.Contains(retry, "ask_escalate with todo_id="+e.todo.ID) {
		t.Fatal("retry did not reissue the exact pending card")
	}
	e.noticeWith("conv1", ix.ID)
	if v, ok := e.s.fleet.cards.View(ix.ID); !ok || cardbooktest.RungOf(&e.s.fleet.cards, ix.ID) != "conv1" || v.Told() {
		t.Fatal("the card did not advance to the next reviewer")
	}
}

func TestCardWakeResolvedCardDoesNotRetry(t *testing.T) {
	e := newRouteEnv(t, nil, false)
	ctx := context.Background()
	ix := askPermission("ix_handled_reviewer", "standalone-agent")
	done := e.raise(ix)
	first := e.noticeIn("conv1", "interaction_id="+ix.ID)
	deny := false
	if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &deny}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
	e.f.setItems(cardWakeInput(first), proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."})
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	e.s.relays.mu.Lock()
	wake := e.s.relays.st.CardWakes[prompts.RelayMessageID(first)]
	e.s.relays.mu.Unlock()
	if !wake.Done || len(queuedRelays(e.s, "conv1")) != 0 {
		t.Fatal("an already resolved card was not retired")
	}
}

func TestGoldenCardWakeRetry(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		golden(t, "card_wake_retry_"+lang,
			prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
				Language: lang, Original: "The owner chose A.", OwnerAnswer: true,
			})+"\n\n"+prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
				Language: lang, Original: "interaction_id=ix_example",
			})+"\n\n"+prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
				Language: lang, Original: "interaction_id=ix_example", TodoID: "todo_example",
			}))
	}
}

func TestCardWakeFollowupCopyLocalesAndFallback(t *testing.T) {
	e := newRouteEnvWith(t, nil, false, func(convs []proto.Session) {
		convs[1].Title = "Daily reminders"
	})
	ctx := context.Background()
	wake := cardWake{
		To: "lead1",
		Msg: relayMsg{
			From:         "ix_ctx",
			Tool:         askAnswerTool,
			Owner:        true,
			CardQuestion: "Add tomorrow's event to reminders?",
			CardAnswer:   "Add it.",
		},
	}
	sess := proto.Session{SessionID: "lead1", MachineID: "server", Title: "Daily reminders"}

	for _, tc := range []struct {
		lang       i18n.Lang
		reason     int
		wantTitle  string
		wantParts  []string
		wantMainAs string
	}{
		{
			lang:      i18n.En,
			reason:    turnread.CardAnswerNoReply,
			wantTitle: "Persona did not handle your answer: Add tomorrow's event to reminders?",
			wantParts: []string{
				"Chat: Daily reminders",
				"Original question: Add tomorrow's event to reminders?",
				"Your answer: Add it.",
				"After one retry, the chat still gave no reply and took no action.",
				"Open the chat",
			},
			wantMainAs: "Chat: Main chat",
		},
		{
			lang:      i18n.ZhHans,
			reason:    turnread.CardAnswerReadOnly,
			wantTitle: "Persona 未处理你的回答：Add tomorrow's event to reminders?",
			wantParts: []string{
				"对话：Daily reminders",
				"原问题：Add tomorrow's event to reminders?",
				"你的回答：Add it.",
				"只查看了信息",
				"请打开对话",
			},
			wantMainAs: "对话：主对话",
		},
		{
			lang:      i18n.Ja,
			reason:    turnread.CardAnswerReplyError,
			wantTitle: "Personaが回答を未処理のままです：Add tomorrow's event to reminders?",
			wantParts: []string{
				"チャット：Daily reminders",
				"元の質問：Add tomorrow's event to reminders?",
				"あなたの回答：Add it.",
				"途中で失敗または途切れ",
				"チャットを開いて",
			},
			wantMainAs: "チャット：メインチャット",
		},
	} {
		t.Run(string(tc.lang), func(t *testing.T) {
			title, details := e.s.cardWakeFollowupCopy(ctx, tc.lang, "server", sess, wake, tc.reason)
			if title != tc.wantTitle {
				t.Errorf("title = %q, want %q", title, tc.wantTitle)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(details, part) {
					t.Errorf("details missing %q:\n%s", part, details)
				}
			}
			if strings.HasSuffix(details, "\n") || strings.HasSuffix(details, " ") {
				t.Errorf("details has trailing whitespace when webBase is empty: %q", details)
			}
			mainWake := wake
			mainWake.To = "conv1"
			_, mainDetails := e.s.cardWakeFollowupCopy(ctx, tc.lang, "server", proto.Session{SessionID: "conv1"}, mainWake, tc.reason)
			if !strings.Contains(mainDetails, tc.wantMainAs) {
				t.Errorf("main chat details missing %q:\n%s", tc.wantMainAs, mainDetails)
			}
		})
	}

	// Pre-upgrade wake persisted without CardQuestion / CardAnswer falls back to parsing ask_later text.
	legacyText := prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
		Language: "English",
		Original: prompts.RenderAskLater(prompts.AskLater{
			When:      "12-03 21:00",
			Questions: []string{"Merge the release PR now?", "Tag it?"},
			Answers: []prompts.AskTodoChoice{
				{Question: "Merge the release PR now?", Choice: "Merge"},
				{Question: "Tag it?", Choice: "No"},
			},
		}),
		OwnerAnswer: true,
	})
	legacyWake := cardWake{
		To:  "lead1",
		Msg: relayMsg{From: "ix_legacy", Tool: askAnswerTool, Owner: true, CardRetried: true, Text: legacyText},
	}
	legacyTitle, legacyDetails := e.s.cardWakeFollowupCopy(ctx, i18n.En, "server", sess, legacyWake, turnread.CardAnswerNoReply)
	if !strings.Contains(legacyTitle, "Merge the release PR now? / Tag it?") {
		t.Errorf("legacy title = %q", legacyTitle)
	}
	for _, want := range []string{"Merge the release PR now? → Merge / Tag it? → No", "Chat: Daily reminders"} {
		if !strings.Contains(legacyDetails, want) {
			t.Errorf("legacy details missing %q:\n%s", want, legacyDetails)
		}
	}

	// Unnamed non-main chat without Q/A uses generic title and unnamed chat label without empty lines.
	bareWake := cardWake{
		To:  "conv_unknown",
		Msg: relayMsg{From: "ix_bare", Tool: askAnswerTool, Owner: true, Text: "The owner chose A."},
	}
	bareTitle, bareDetails := e.s.cardWakeFollowupCopy(ctx, i18n.En, "server", proto.Session{SessionID: "conv_unknown"}, bareWake, turnread.CardAnswerNoReply)
	if bareTitle != "Review the answer Persona did not act on" {
		t.Errorf("bare title = %q", bareTitle)
	}
	if !strings.Contains(bareDetails, "Chat: New chat") || strings.Contains(bareDetails, "Original question:") || strings.Contains(bareDetails, "Your answer:") {
		t.Errorf("unexpected bare details:\n%s", bareDetails)
	}
}
