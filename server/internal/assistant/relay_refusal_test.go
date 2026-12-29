//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/testkit"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The manager also classifies the hub's bus-shaped refusals.
func TestRelayFailureClassificationFromBus(t *testing.T) {
	for code, want := range map[string]relayFailure{
		CodeNodeClosed: relayFailedInDoubt, CodeMachineOffline: relayFailedNotNow,
		devicewire.CodeNodeReconnecting: relayFailedNotNow, assistantwire.CodeNoDevice: relayFailedSetup,
	} {
		if got := relayFailureOf(busError(&rpc.Error{Code: code})); got != want {
			t.Errorf("bus error %s: got %v, want %v", code, got, want)
		}
	}
}

func (f *fakeHub) pushList() []Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.pushes)
}

// drainSettled drains conversation c and waits until no drain of it runs.
func drainSettled(t *testing.T, s *Service, c proto.Session) {
	t.Helper()
	s.drainRelays(c.MachineID, []proto.Session{c})
	waitFor(t, "the drain to settle", func() bool { return !drainingNow(s, c.SessionID) })
}

// side1 is the side conversation relayRefusalEnv refuses messages in.
var side1 = proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Title: "Research", Status: proto.StatusIdle}

// relayRefusalEnv is a service with the main conversation conv1, side1, which refuses every message with refusal, and
// conv2, which sends; all idle. It returns the once_ids of the tries into side1.
func relayRefusalEnv(t *testing.T, refusal error) (*Service, *fakeHub, *[]string) {
	t.Helper()
	s, f := newQuietService(t)
	f.mu.Lock()
	f.known["side1"], f.known["conv2"] = true, true
	f.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, side1,
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	refuseSendsTo(f, "side1", refusal)
	return s, f, relayTries(f, "side1")
}

// Not-now refusals stay queued and retry after relayRetryGap; the owner hears once of a setup, and the sender of all but the short ones.
func TestQueuedNotNowRefusalWaitsForTheGap(t *testing.T) {
	testkit.Slow(t, "drains every relay failure code through the database (about 10 s)")
	const gap = 100 * time.Millisecond
	oldGap := relayRetryGap
	relayRetryGap = gap
	t.Cleanup(func() { relayRetryGap = oldGap })
	for _, code := range slices.Concat(relayBusyCodes, relaySetupCodes, []string{"agy_mcp_unavailable"}) {
		t.Run(code, func(t *testing.T) {
			s, f := newQuietService(t)
			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			t.Cleanup(func() {
				s.stopping.Store(true)
				stopRelayTimer(s, idle.SessionID)
				waitFor(t, "the relay worker to finish", func() bool { return drainFinished(s, idle.SessionID) })
			})
			s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "status?", At: time.Now().UTC()})
			var at []time.Time
			f.mu.Lock()
			f.failAssistant = &rpc.Error{Code: code, Message: "not now"}
			f.onAssistantSend = func(_ *fakeHub, p map[string]any) {
				if p["session_id"] == "conv1" {
					at = append(at, time.Now())
				}
			}
			f.mu.Unlock()
			tries := func() []time.Time {
				f.mu.Lock()
				defer f.mu.Unlock()
				return slices.Clone(at)
			}
			drainRelayTest(t, s, idle)
			if len(tries()) != 1 || s.queuedFor("conv1") != 1 {
				t.Fatalf("after the first try: %d tries, %d queued", len(tries()), s.queuedFor("conv1"))
			}
			s.drainRelays("server", []proto.Session{idle}) // at once: it waits for the gap, then its timer drains it
			waitFor(t, "the try after the gap", func() bool { return len(tries()) == 2 && drainFinished(s, idle.SessionID) })
			if got := tries(); got[1].Sub(got[0]) < gap {
				t.Fatalf("tried again after %v, sooner than the gap", got[1].Sub(got[0]))
			}
			wantPush, wantTold := map[bool]int{true: 1}[slices.Contains(relaySetupCodes, code)], map[bool]int{false: 1}[slices.Contains([]string{assistantwire.CodeConversationBusy, assistantwire.CodeConversationCompacting, "adapter_busy", "handover", "node_restarting", "deadline", "steer_timeout"}, code)]
			waitFor(t, fmt.Sprintf("the message to wait, the owner told %d times, the sender %d", wantPush, wantTold), func() bool {
				return s.queuedFor("conv1") == 1 && len(f.pushList()) == wantPush && f.sentTo("conv2")+s.queuedFor("conv2") == wantTold
			})
			f.mu.Lock()
			f.failAssistant = nil
			f.mu.Unlock()
			s.drainRelays("server", []proto.Session{idle})
			waitFor(t, "the message to go in", func() bool { return s.queuedFor("conv1") == 0 && f.sentTo("conv1") == 1 })
		})
	}
}

// A role-change refusal holds the whole conversation, not only the message that happened to be picked. Otherwise two
// queued messages take turns being passed over and every drain finds a different one to send before relayRetryGap (#13918).
func TestQueuedRoleChangeRefusalDoesNotRotateAroundRetryGap(t *testing.T) {
	s, f := newQuietService(t)
	gap := relayRetryGap
	relayRetryGap = time.Hour
	t.Cleanup(func() { relayRetryGap = gap })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	at := time.Now().UTC()
	s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "first", At: at})
	s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "second", At: at.Add(time.Second)})
	tries := relayTries(f, "conv1")
	refuseSendsTo(f, "conv1", &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "role changed while working"})

	drainSettled(t, s, idle)
	requireSupervisionEqual(t, len(triesOf(f, tries)), 1, "first drain made %d tries, want 1")
	for i := 0; i < 3; i++ {
		drainSettled(t, s, idle)
	}
	requireSupervisionEqual(t, len(triesOf(f, tries)), 1, "repeated session events made %d tries inside the retry gap, want 1")
	requireSupervisionEqual(t, s.queuedFor("conv1"), 2, "%d messages remain queued, want both")
}

// A role change may be refused while the old process still has a foreground turn or background tasks. Once a list has
// shown that work, repeated lists do not send; the first list with all of it over releases the queue at once, even
// inside the ordinary fallback gap. Each message goes in once, and a duplicate idle event sends nothing more (#13918).
func TestQueuedRoleChangeRefusalWaitsForWorkCompletion(t *testing.T) {
	background := proto.BackgroundTask{ID: "background1", Kind: "shell", Description: "tests"}
	for _, tc := range []struct {
		name   string
		first  proto.Session
		active proto.Session
	}{
		{
			name:   "foreground turn",
			first:  proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			active: proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
		},
		{
			name: "background task",
			first: proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
				Background: []proto.BackgroundTask{background}},
			active: proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
				Background: []proto.BackgroundTask{background}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			gap := relayRetryGap
			relayRetryGap = time.Hour
			t.Cleanup(func() { relayRetryGap = gap })
			at := time.Now().UTC()
			s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "first", At: at})
			s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "second", At: at.Add(time.Second)})
			tries := relayTries(f, "conv1")
			f.mu.Lock()
			f.failAssistant = &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "role changed while working"}
			f.mu.Unlock()

			drainSettled(t, s, tc.first)
			for i := 0; i < 3; i++ {
				drainSettled(t, s, tc.active)
			}
			requireSupervisionEqual(t, len(triesOf(f, tries)), 1, "active work led to %d tries, want only the first")
			requireSupervisionEqual(t, s.queuedFor("conv1"), 2, "%d messages remain queued while work runs, want both")

			f.mu.Lock()
			f.failAssistant = nil
			f.mu.Unlock()
			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			drainSettled(t, s, idle)
			drainSettled(t, s, idle) // the second queued message, after the first delivery's turn ended
			if queued, sent := s.queuedFor("conv1"), f.sentTo("conv1"); queued != 0 || sent != 2 {
				t.Fatalf("after completion: %d queued, %d sent, tries %q, texts %q", queued, sent, triesOf(f, tries), f.sentTexts("conv1"))
			}
			got := f.sentTexts("conv1")
			for i, text := range got {
				got[i] = relayWords(text)
			}
			slices.Sort(got) // the pick deliberately takes the message that was not stuck first
			failSupervisionIf(t, !slices.Equal(got, []string{"first", "second"}), "delivered texts %q, want first and second once each", got)
			drainSettled(t, s, idle) // a repeated completion event has nothing to deliver again
			requireSupervisionEqual(t, len(triesOf(f, tries)), 3, "completion made %d total tries, want one refusal and two deliveries")
		})
	}
}

// A queued message refused for good with a code nobody knows is tried once and ends as its kind says (#11393): a
// supervision message ends in the owner's push and is not moved (decision 2 is open), a card answer moves to the main
// conversation, Persona's own notices end in one push, a message from another conversation leaves with one line to its
// sender. Three more drains send nothing. An approval result stays queued and is tried again.
func TestQueuedRefusalForGoodEndsByKind(t *testing.T) {
	at := time.Now().UTC()
	notice := "assistant-conversations.notice_delivery_refused"
	for _, tc := range []struct {
		name string
		msg  relayMsg
		body string // the push's text key; "" none
	}{
		{"supervision message", relayMsg{From: superviseTool, FromTitle: "督办", Tool: superviseTool, Text: "📋 a task waits for review", At: at},
			"assistant-conversations.supervision_delivery_refused"},
		{"card answer", relayMsg{From: "todo_1", FromTitle: "待办「x」", Tool: askAnswerTool, Text: "the owner chose A", At: at, Owner: true}, ""},
		{"approval result", relayMsg{From: approvalResultFrom + "ix1", FromTitle: "Approval result", Tool: askAnswerTool, Text: "Approval ix1 applied", At: at}, ""},
		{"done notice", relayMsg{From: "todo_1", FromTitle: "任务「x」", Tool: noticeTool, State: "done", Text: "🔔 done", At: at}, notice},
		{"interrupted notice", relayMsg{From: "todo_1", FromTitle: "任务「x」", Tool: noticeTool, State: "interrupted", Text: "🔔 cut off", At: at}, notice},
		{"task end", relayMsg{From: "todo_1", FromTitle: "任务「x」", Tool: taskEndTool, Text: "🔔 accepted", At: at}, notice},
		{"spawn notice", relayMsg{From: "conv9", FromTitle: "Research", Tool: spawnNoticeTool, Text: "🔔 ended", At: at}, notice},
		{"chat reply", relayMsg{From: "thread1", FromTitle: "群「x」", Tool: chatReplyTool, Text: "new messages", At: at}, notice},
		{"conversation_send", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "please check the build", At: at}, ""},
		{"conversation_new", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_new", Text: "please check the build", At: at}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			gap := relayRetryGap
			relayRetryGap = 0 // a message that stays is tried on every drain
			t.Cleanup(func() { relayRetryGap = gap })
			s, f, tries := relayRefusalEnv(t, &rpc.Error{Code: "unheard_of", Message: "this conversation will not take it"})
			setSettings(t, s, func(v *Settings) { on := true; v.ChatReplyRelay = &on }) // a chat_reply is only delivered while the relay is on
			fromConversation := tc.msg.Tool == "conversation_send" || tc.msg.Tool == "conversation_new"
			s.queueRelay("side1", tc.msg)

			drainSettled(t, s, side1)
			switch { // what follows a refusal runs once the drain let go of it
			case tc.body != "":
				waitFor(t, "the owner's push", func() bool { return len(f.pushList()) == 1 })
			case tc.name == "card answer":
				waitFor(t, "the answer in the main conversation", func() bool { return f.sentTo("conv1") == 1 })
			case fromConversation:
				waitFor(t, "the line to the sender", func() bool { return f.sentTo("conv2") == 1 })
			}
			for range 3 {
				drainSettled(t, s, side1)
			}
			got := len(triesOf(f, tries))
			if tc.name == "approval result" {
				if got != 4 || s.queuedFor("side1") != 1 || f.sentTo("conv1") != 0 || len(f.pushList()) != 0 {
					t.Fatalf("an approval result: %d tries, %d queued, %d in the main conversation, %d pushes", got, s.queuedFor("side1"),
						f.sentTo("conv1"), len(f.pushList()))
				}
				return
			}
			if got != 1 || s.queuedFor("side1") != 0 {
				t.Fatalf("%d tries, %d still queued: want one try and none", got, s.queuedFor("side1"))
			}
			pushes := f.pushList()
			failSupervisionIf(t, tc.body == "" && len(pushes) != 0, "pushed %+v", pushes)
			if want := i18n.T(s.lang(ctx), tc.body); tc.body != "" && (len(pushes) != 1 || pushes[0].SessionID != "side1" || pushes[0].Body != want) {
				t.Fatalf("pushes %+v, want one about side1 saying %q", pushes, want)
			}
			if tc.name == "card answer" {
				if texts := f.sentTexts("conv1"); !strings.Contains(texts[0], "the owner chose A") {
					t.Fatalf("the main conversation got %q", texts[0])
				}
			} else if f.sentTo("conv1") != 0 {
				t.Fatal("the main conversation got the refused message: a supervision message is not moved, a notice ends")
			}
			if fromConversation {
				line := f.sentTexts("conv2")[0]
				for _, want := range []string{"side1", "Research", "unheard_of", tc.msg.Tool, "please check the build"} {
					if !strings.Contains(line, want) {
						t.Errorf("the sender's line lacks %q:\n%s", want, line)
					}
				}
			} else if f.sentTo("conv2") != 0 {
				t.Fatal("a line went to a conversation that sent nothing")
			}
			main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			sender := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			for range 3 { // the line, the moved answer and the push are told once
				drainSettled(t, s, side1)
				drainSettled(t, s, sender)
				drainSettled(t, s, main)
			}
			failSupervisionIf(t, len(triesOf(f, tries)) != 1 || len(f.pushList()) != len(pushes) || f.sentTo("conv1") > 1 || f.sentTo("conv2") > 1, "a later drain sent the refused message again or told it twice")
		})
	}
}

// The owner's push for a message refused for good says what the refusal means, word for word (#10338's push kept):
// a supervision message to a runtime without supervision policy asks for a Claude Code or Codex supervisor and any
// other refusal of one says the follow-up was refused; a notice or approval result a runtime cannot take says the
// runtime cannot take Persona's separate instructions, and another refusal of a notice says an update was refused. An
// approval result a runtime cannot take ends with that push, as before; any other refusal keeps it queued (above).
func TestRefusedForGoodPushSaysWhy(t *testing.T) {
	runtime := assistantwire.CodeSupervisionRuntime
	texts := map[string]bool{}
	for _, tc := range []struct {
		name, tool, from, code, body string
	}{
		{"supervision, runtime", superviseTool, superviseTool, runtime, "assistant-conversations.supervision_delivery_failed"},
		{"supervision, account", superviseTool, superviseTool, assistantwire.CodeSupervisionAccount, "rpc-errors.assistant_supervision_account"},
		{"supervision, role overrides", superviseTool, superviseTool, proto.CodeOrchestratorOverrideUnsupported, "rpc-errors.orchestrator_override_unsupported"},
		{"supervision, other", superviseTool, superviseTool, "unheard_of", "assistant-conversations.supervision_delivery_refused"},
		{"task end, runtime", taskEndTool, "todo_1", runtime, "rpc-errors.assistant_supervision_runtime"},
		{"task end, other", taskEndTool, "todo_1", "unheard_of", "assistant-conversations.notice_delivery_refused"},
		{"approval result, runtime", askAnswerTool, approvalResultFrom + "ix1", runtime, "rpc-errors.assistant_supervision_runtime"},
	} {
		for _, path := range []string{"queued", "direct"} {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				ctx := context.Background()
				refusal := &rpc.Error{Code: tc.code, Message: "no"}
				if tc.code == proto.CodeOrchestratorOverrideUnsupported {
					refusal.Data = json.RawMessage(`{"delivered":"none","retryable":false}`)
				}
				s, f, tries := relayRefusalEnv(t, refusal)
				f.mu.Lock()
				f.hello.Locale = "en"
				f.mu.Unlock()
				msg := relayMsg{From: tc.from, FromTitle: "x", Tool: tc.tool, Text: "something to tell", At: time.Now().UTC()}
				if path == "queued" {
					s.queueRelay("side1", msg)
					drainSettled(t, s, side1)
				} else if !s.refusedDirect(ctx, "server", "side1", msg, refusal) {
					t.Fatal("the refusal did not end the message")
				}
				waitFor(t, "the owner's push", func() bool { return len(f.pushList()) == 1 })
				want := i18n.T(i18n.En, tc.body, s.supervisionLauncherArgs(ctx, "server", i18n.En))
				if p := f.pushList()[0]; p.SessionID != "side1" || p.Body != want || p.Title != i18n.T(i18n.En, "assistant-conversations.relay_delivery_failed") {
					t.Fatalf("push %q / %q about %s, want %q about side1", p.Title, p.Body, p.SessionID, want)
				}
				texts[want] = true
				failSupervisionIf(t, s.queuedFor("side1") != 0 || path == "queued" && len(triesOf(f, tries)) != 1, "the message did not end at its one try")
				failSupervisionIf(t, len(laterFor(s, "conv1"))+len(laterFor(s, "side1")) != 0, "a known refusal left an unconfirmed-delivery notice")
			})
		}
	}
	failSupervisionIf(t, len(texts) != 6, "%d different texts, want the six kinds of refusal told apart", len(texts))
}

// A card answer the main conversation refuses as well stays queued there; it is not moved again.
func TestCardAnswerRefusedByTheMainConversationStays(t *testing.T) {
	s, f := newQuietService(t)
	gap := relayRetryGap
	relayRetryGap = 0
	t.Cleanup(func() { relayRetryGap = gap })
	main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	refuseSendsTo(f, "conv1", &rpc.Error{Code: "unheard_of", Message: "no"})
	tries := relayTries(f, "conv1")
	s.queueRelay("conv1", relayMsg{From: "todo_1", FromTitle: "待办「x」", Tool: askAnswerTool, Text: "the owner chose A", At: time.Now().UTC()})
	for range 3 {
		drainSettled(t, s, main)
	}
	if got := len(triesOf(f, tries)); got != 3 || s.queuedFor("conv1") != 1 || len(f.pushList()) != 0 {
		t.Fatalf("%d tries, %d queued: want it kept and tried on each drain", got, s.queuedFor("conv1"))
	}
}

// A card answer moved to the main conversation while the main conversation's turn waits on its own question lets go
// of that turn, as any message queued for it does (ask_release.go), so the owner's answer does not wait behind it.
func TestMovedCardAnswerReleasesTheMainConversationsQuestion(t *testing.T) {
	releaseAfter(t, 0)
	e := newAskTodoEnv(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e.f.mu.Lock()
	e.f.known["side1"] = true
	e.f.mu.Unlock()
	e.sessions("server", proto.Session{SessionID: "m1", Assistant: true, Status: proto.StatusWorking},
		proto.Session{SessionID: "c1x1x1", Title: "Release chat", Assistant: true, Status: proto.StatusIdle}, side1)
	done := make(chan string, 1)
	go func() {
		text, err := e.s.toolAskUser(ctx, "server", "m1", json.RawMessage(strings.Replace(askLaterArgs, `"wait":false,`, "", 1)))
		if err != nil {
			text = "error: " + err.Error()
		}
		done <- text
	}()
	waitFor(t, "the main conversation's question", func() bool { return len(e.s.pendingQuestions()) == 1 })
	refuseSendsTo(e.f, "side1", &rpc.Error{Code: "unheard_of", Message: "no"})
	e.s.queueRelay("side1", relayMsg{From: "todo_1", FromTitle: "待办「x」", Tool: askAnswerTool, Text: "the owner chose A", At: time.Now().UTC(), Owner: true})
	drainSettled(t, e.s, side1)
	if e.s.queuedFor("m1") != 1 {
		t.Fatalf("%d queued for the main conversation, want the moved answer", e.s.queuedFor("m1"))
	}
	select {
	case text := <-done:
		failSupervisionIf(t, !strings.Contains(text, "no longer holds this turn"), "the question's call returned %q", text)
	case <-time.After(5 * time.Second):
		t.Fatal("the main conversation's question still holds its turn with the moved answer waiting")
	}
}

// The direct tries refused for good end the same way: a task's end is not queued and the owner is pushed once, a card
// answer moves to the main conversation, an approval result stays queued for its conversation, and a supervision
// message to a side conversation ends in the owner's push, neither queued nor moved.
func TestDirectRefusalForGoodEndsByKind(t *testing.T) {
	ctx := context.Background()
	refusal := &rpc.Error{Code: "unheard_of", Message: "no"}
	t.Run("task end", func(t *testing.T) {
		s, f, tries := relayRefusalEnv(t, refusal)
		s.relayOrQueue(ctx, "side1", relayMsg{From: "todo_1", FromTitle: "任务「x」", Tool: taskEndTool, Text: "🔔 accepted", At: time.Now().UTC()})
		failSupervisionIf(t, len(triesOf(f, tries)) != 1 || s.queuedFor("side1") != 0 || len(f.pushList()) != 1, "a task's end refused for good was queued, or not told once")
	})
	t.Run("card answer", func(t *testing.T) {
		s, f, tries := relayRefusalEnv(t, refusal)
		requireSupervisionOK(t, s.tellAsker(ctx, askTodo{TodoID: "todo_2", MachineID: "server", SessionID: "side1"}, "y", "the owner chose B"))
		waitFor(t, "the answer in the main conversation", func() bool { return f.sentTo("conv1") == 1 })
		failSupervisionIf(t, len(triesOf(f, tries)) != 1 || s.queuedFor("side1") != 0 || !strings.Contains(f.sentTexts("conv1")[0], "the owner chose B"), "the refused card answer did not move to the main conversation")
	})
	t.Run("approval result", func(t *testing.T) {
		s, f, tries := relayRefusalEnv(t, refusal)
		if err := s.deliverApprovalResult(t.Context(), approvaldurable.JournalEntry{ID: "ix1", MachineID: "server", SessionID: "side1", Status: "resolved",
			Result: "Approval ix1 applied", UpdatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the queue's try", func() bool { return len(triesOf(f, tries)) == 1 && !drainingNow(s, "side1") })
		failSupervisionIf(t, s.queuedFor("side1") != 1 || f.sentTo("conv1") != 0 || len(f.pushList()) != 0, "a refused approval result was not kept for its conversation")
	})
	t.Run("supervision message", func(t *testing.T) {
		s, f, task := newSupervisedService(t)
		f.mu.Lock()
		f.known["side1"] = true
		f.mu.Unlock()
		f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, side1)
		refuseSendsTo(f, "side1", refusal)
		tries, main := relayTries(f, "side1"), f.sentTo("conv1")
		if _, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
			v.State = reviewPending
			return true
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		task = todoNow(s, task.ID)
		failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "side1", watchSignals(task, nil, now), "", now, time.Time{}), "the refused supervision message was not retired")
		waitFor(t, "the owner's push", func() bool {
			return slices.ContainsFunc(f.pushList(), func(p Notification) bool {
				return p.SessionID == "side1" && p.Body == i18n.T(s.lang(ctx), "assistant-conversations.supervision_delivery_refused")
			})
		})
		failSupervisionIf(t, len(triesOf(f, tries)) != 1 || s.queuedFor("side1") != 0 || f.sentTo("conv1") != main, "the refused supervision message was queued or moved")
		if got := todoNow(s, task.ID); got.DoneAt != nil || got.Supervision.State != reviewPending {
			t.Fatalf("the task must stay open for review: %+v", got)
		}
	})
}

// conversation_send queues what a conversation can't take now, whatever has to pass or be put right first, and says so in its
// answer; a computer away in each shape its refusal comes: the node's code, the bus's, and the bare error of the manager's own
// computers.
func TestConversationSendNotNowRefusals(t *testing.T) {
	try := func(t *testing.T, refusal error) (string, error, int) {
		s, f := newQuietService(t)
		f.mu.Lock()
		f.failAssistant = refusal
		f.known["conv2"] = true
		f.mu.Unlock()
		f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
		out, err := s.toolConversationSend(context.Background(), "conv2", []byte(`{"id":"conv1","text":"status?"}`))
		return out, err, s.queuedFor("conv1")
	}
	for _, code := range slices.Concat(relayBusyCodes, relaySetupCodes, []string{"agy_mcp_unavailable"}) {
		if out, err, queued := try(t, &rpc.Error{Code: code, Message: "not now"}); err != nil || queued != 1 || !strings.Contains(out, "could not take the message now") {
			t.Errorf("%s: reported %q, %v, %d queued", code, out, err, queued)
		}
	}
	for name, away := range map[string]error{
		"the node's code":            &rpc.Error{Code: CodeMachineOffline, Message: "machine is offline"},
		"the bus's coded error":      busError(&rpc.Error{Code: CodeMachineOffline, Message: "machine is offline"}),
		"the manager's own computer": fmt.Errorf("%s: %w", "server", apierr.ErrOffline),
	} {
		if out, err, queued := try(t, away); err != nil || queued != 1 || !strings.Contains(out, "could not take the message now") {
			t.Errorf("a computer away, as %s: %q, %v, %d queued", name, out, err, queued)
		}
	}
}

// A quiet task's notice the conversation refuses for good sends the push it stood for: the card that notice stands
// for, not every card of the task (needs); the newest waiting card for a needs notice queued before notices named
// their card; the failed start (failed); and one push saying an update was refused for any other notice (done).
func TestQuietNoticeRefusedForGoodSendsItsPush(t *testing.T) {
	for _, tc := range []string{"needs", "needs queued by an older manager", "failed", "done"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			s, f := newQuietService(t)
			f.mu.Lock()
			f.known["lark1"] = true
			f.mu.Unlock()
			main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			lark := proto.Session{SessionID: "lark1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
			f.setSessions("server", main, lark)
			s.markReporter(ctx, "server", "lark1")
			// Build the legacy unsupervised quiet task directly: new agent_start work is main-supervised (#5732),
			// while this test exercises the refusal fallback for an already-existing legacy notification route.
			todo, err := s.newTodo(ctx, "看看 CI", "看看 CI", "lark1", "", true)
			requireSupervisionOK(t, err)
			requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "box", "s1", todo.Title, "/code/app", ""))
			todo = onlyTodo(s)
			failSupervisionIf(t, !todo.Quiet || todo.Supervision != nil || todo.Origin != "lark1", "not a quiet task told in lark1: %+v", todo)
			refuseSendsTo(f, "lark1", &rpc.Error{Code: "unheard_of", Message: "no"})
			tries := relayTries(f, "lark1")
			// The card the notice stands for was raised first; a newer one of the same agent waits too.
			asked := proto.Interaction{ID: "ix_asked", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion, CreatedAt: time.Now().Add(-time.Minute),
				Questions: []proto.Question{{Question: "用哪个分支？"}}}
			newer := proto.Interaction{ID: "ix_newer", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion, CreatedAt: time.Now(),
				Questions: []proto.Question{{Question: "要不要合并？"}}}
			if strings.HasPrefix(tc, "needs") {
				agentTurn(s, f, proto.StatusBlocked, "", 2)
				pendCard(s, cardbooktest.Card{Ix: asked})
				pendCard(s, cardbooktest.Card{Ix: newer})
			}
			switch tc {
			case "needs":
				s.InteractionRaised(ctx, InteractionRaised{Interaction: asked}) // the notice queues behind lark1's turn
			case "needs queued by an older manager":
				s.queueRelay("lark1", relayMsg{From: todo.ID, FromTitle: "任务「x」", Tool: noticeTool, State: "needs", Text: "🔔 等你", At: time.Now().UTC()})
			default:
				s.queueRelay("lark1", relayMsg{From: todo.ID, FromTitle: "任务「x」", Tool: noticeTool, State: tc, Text: "🔔 " + tc, At: time.Now().UTC()})
			}
			waitFor(t, "the notice to queue", func() bool { return s.queuedFor("lark1") == 1 })
			before := len(f.pushList())
			lark.Status = proto.StatusIdle
			f.setSessions("server", main, lark)
			drainSettled(t, s, lark)
			waitFor(t, "the push", func() bool { return len(f.pushList()) == before+1 })
			p := f.pushList()[before]
			switch tc {
			case "needs":
				failSupervisionIf(t, p.Kind != assistantwire.NotifyInput || p.Interaction == nil || p.Interaction.ID != asked.ID, "push %+v, want the card the notice stood for", p)
			case "needs queued by an older manager":
				failSupervisionIf(t, p.Kind != assistantwire.NotifyInput || p.Interaction == nil || p.Interaction.ID != newer.ID, "push %+v, want the task's newest card", p)
			case "failed":
				failSupervisionIf(t, p.SessionID != "lark1" || !strings.Contains(p.Title, todo.Title), "push %+v, want the failed start's", p)
			case "done":
				failSupervisionIf(t, p.SessionID != "lark1" || p.Body != i18n.T(s.lang(ctx), "assistant-conversations.notice_delivery_refused"), "push %+v, want one saying an update was refused", p)
			}
			drainSettled(t, s, lark)
			failSupervisionIf(t, len(triesOf(f, tries)) != 1 || s.queuedFor("lark1") != 0 || len(f.pushList()) != before+1, "the refused notice was tried or told again")
		})
	}
}

// The line that tells a sender its message was refused for good (prompts/assistant/relay_refused.md) is written in
// the owner's language by the code that sends it (tellRelayRefused), pinned for the three languages.
func TestRelayRefusedLineInTheOwnersLanguage(t *testing.T) {
	for _, tc := range []struct{ locale, golden string }{{"", "relay_refused"}, {"en", "relay_refused.en"}, {"ja", "relay_refused.ja"}} {
		t.Run(tc.golden, func(t *testing.T) {
			s, f, _ := relayRefusalEnv(t, &rpc.Error{Code: "unheard_of", Message: "no"})
			f.mu.Lock()
			f.hello.Locale = tc.locale
			f.mu.Unlock()
			s.queueRelay("side1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "please check\nthe build", At: time.Now().UTC()})
			drainSettled(t, s, side1)
			waitFor(t, "the line to the sender", func() bool { return f.sentTo("conv2") == 1 })
			sent := f.lastSend(t)
			text, id := sent["text"].(string), sent["once_id"].(string)
			failSupervisionIf(t, id == "" || prompts.RelayMessageID(text) != id, "the refusal notice is missing its delivery ID %q", id)
			golden(t, tc.golden, strings.Replace(text, id, "relay-example", 1))
		})
	}
}

// The conversation that raised a card hears why the one it was handed to did not get it (#44214), however the card went
// there: once, with the next message that goes in, and only of a card that still waited there.
func TestCardNotDeliveredTellsWhoRaisedIt(t *testing.T) {
	at := time.Now().UTC()
	ix := proto.Interaction{ID: "ix_refused", MachineID: "server", SessionID: "conv2", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: at, ExpiresAt: at.Add(time.Hour)}
	direct := routedCardRelay(ix, cardAgentPermission, at, prompts.RoutedCard{})
	digest := relayMsg{From: superviseTool, Tool: superviseTool, Text: "📋 a card waits", At: at, Signals: encodeDigestSignals([]superviseSignal{{Todo: "todo_1", Kind: sigAsk, Key: ix.ID + "@0"}})}
	older := direct
	older.CardCreatedAt = at.Add(-time.Minute)
	for name, tc := range map[string]struct {
		msg  relayMsg
		told int
	}{"handed over": {direct, 1}, "in a supervision message": {digest, 1}, "an older card of the same ID": {older, 0}} {
		t.Run(name, func(t *testing.T) {
			s, f, _ := relayRefusalEnv(t, &rpc.Error{Code: "unheard_of", Message: "no"})
			pendCard(s, cardbooktest.Card{Ix: ix, Route: cardbooktest.ReviewedBy("todo_1", "server", "side1", time.Hour, at)})
			if tc.msg.Tool == superviseTool { // a drain drops one whose task is not there
				s.refusedDirect(t.Context(), "server", "side1", tc.msg, &rpc.Error{Code: "unheard_of", Message: "no"})
			} else {
				s.queueRelay("side1", tc.msg)
			}
			for range 2 {
				drainSettled(t, s, side1)
			}
			kept := func() []relayMsg {
				s.relays.mu.Lock()
				defer s.relays.mu.Unlock()
				return slices.Clone(s.relays.st.Later["conv2"])
			}
			if tc.told > 0 {
				waitFor(t, "why, kept for who raised the card", func() bool { return len(kept()) > 0 })
			}
			got := kept()
			if len(got) != tc.told || f.sentTo("conv2") != 0 || s.queuedFor("side1") != 0 {
				t.Fatalf("kept %+v, %d turns started, %d still queued: want %d kept and nothing else", got, f.sentTo("conv2"), s.queuedFor("side1"), tc.told)
			}
			for _, m := range got {
				if !strings.Contains(m.Text, "unheard_of") || !strings.Contains(m.Text, "side1") || !strings.Contains(m.Text, "Bash") {
					t.Errorf("the line does not say which card, to whom and why: %s", m.Text)
				}
			}
		})
	}
}

// A chat whose replies a conversation refuses for good pushes the owner once, not once per batch: the refusal counts
// as the reply having gone for the gap between batches, so the next batch waits the gap and those after it merge into
// it, and a later refusal of that conversation's chat replies pushes nobody again. A chat reply that goes in ends it:
// the next refusal is pushed.
func TestRefusedChatReplyPushesOncePerConversation(t *testing.T) {
	h := newChatReplyHarness(t, replyConv("conv-a"))
	now := time.Now()
	h.wrote(t, "server", "conv-a", replyChat, now.Add(-time.Hour))
	refusing := true
	h.f.mu.Lock()
	h.f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		f.failAssistant = nil
		if p["session_id"] == "conv-a" && refusing {
			f.failAssistant = &rpc.Error{Code: "unheard_of", Message: "this conversation will not take it"}
		}
	}
	h.f.mu.Unlock()
	tries := relayTries(h.f, "conv-a")
	setRefusing := func(on bool) {
		h.f.mu.Lock()
		refusing = on
		h.f.mu.Unlock()
	}
	// dueNow has the chat reply waiting for conv-a go in at once, as when its gap is over.
	dueNow := func() {
		b := &h.s.relays
		b.mu.Lock()
		if q := b.st.Queue["conv-a"]; len(q) == 1 {
			q[0].Due = time.Time{}
		}
		b.mu.Unlock()
		drainSettled(t, h.s, replyConv("conv-a"))
	}

	h.round(migratedConnectorID, replyBatch(replyChat, KindGroup, now.Add(-3*time.Minute), "m1"))
	if got := len(triesOf(h.f, tries)); got != 1 || len(h.f.pushList()) != 1 || len(h.queued("conv-a")) != 0 {
		t.Fatalf("the first batch: %d tries, %d pushes, %d queued; want one try, one push", got, len(h.f.pushList()), len(h.queued("conv-a")))
	}
	h.round(migratedConnectorID, replyBatch(replyChat, KindGroup, now.Add(-2*time.Minute), "m2"))
	h.round(migratedConnectorID, replyBatch(replyChat, KindGroup, now.Add(-time.Minute), "m3"))
	q := h.queued("conv-a")
	if got := len(triesOf(h.f, tries)); got != 1 || len(h.f.pushList()) != 1 || len(q) != 1 || !q[0].Due.After(time.Now()) ||
		!slices.Equal(q[0].Chat.IDs, []string{"m2", "m3"}) {
		t.Fatalf("batches after a refusal: %d tries, %d pushes, queued %+v; want them waiting the gap in one message", got, len(h.f.pushList()), q)
	}
	dueNow() // refused again once the gap is over: it leaves, and the owner was told already
	if got := len(triesOf(h.f, tries)); got != 2 || len(h.f.pushList()) != 1 || len(h.queued("conv-a")) != 0 {
		t.Fatalf("the next refusal: %d tries, %d pushes, %d queued; want no second push", got, len(h.f.pushList()), len(h.queued("conv-a")))
	}

	setRefusing(false) // a chat reply goes in: the conversation takes them again
	h.round(migratedConnectorID, replyBatch(replyChat, KindGroup, now, "m4"))
	dueNow()
	if got := h.told("conv-a"); len(got) != 1 || len(h.queued("conv-a")) != 0 {
		t.Fatalf("the reply that goes in: told %d, queued %d", len(got), len(h.queued("conv-a")))
	}
	setRefusing(true)
	h.round(migratedConnectorID, replyBatch(replyChat, KindGroup, now.Add(time.Second), "m5"))
	dueNow()
	waitFor(t, "a refusal after a reply went in is pushed again", func() bool { return len(h.f.pushList()) == 2 })
}

// When a conversation has multiple queued messages and delivery fails with a retryable error, each message gets one
// try (preserving per-message fairness, #10194), and once all eligible messages have failed within relayRetryGap,
// repeated session lists do not ping-pong between them around the backoff (#17592).
func TestMultiMessageQueueDoesNotPingPongPastRetryGap(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"uncoded node error", &rpc.Error{Message: "the launcher did not start"}},
		{"busy code", &rpc.Error{Code: "runtime_away", Message: "runtime away"}},
		{"local error", errors.New("node unreachable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			gap := relayRetryGap
			relayRetryGap = time.Hour
			t.Cleanup(func() { relayRetryGap = gap })
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })

			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			at := time.Now().UTC()
			s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "first", At: at})
			s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "second", At: at.Add(time.Second)})
			tries := relayTries(f, "conv1")
			refuseSendsTo(f, "conv1", tc.err)

			// Drain 1 tries "first"; drain 2 tries "second" once (per-message fairness).
			drainSettled(t, s, idle)
			drainSettled(t, s, idle)
			requireSupervisionEqual(t, len(triesOf(f, tries)), 2, "after first two drains: %d tries, want 2 (one per message)")

			// Further session lists inside relayRetryGap must not ping-pong between "first" and "second".
			for range 5 {
				drainSettled(t, s, idle)
			}
			requireSupervisionEqual(t, len(triesOf(f, tries)), 2, "repeated session lists ping-ponged to %d tries inside relayRetryGap, want 2")
			requireSupervisionEqual(t, s.queuedFor("conv1"), 2, "queued = %d, want 2")

			// A newly queued third message may still try once; when it succeeds, conversation backoff clears and the
			// previously failed messages deliver immediately on subsequent drains.
			f.mu.Lock()
			f.onAssistantSend = nil
			f.failAssistant = nil
			f.mu.Unlock()
			s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "third", At: at.Add(2 * time.Second)})
			for range 3 {
				drainSettled(t, s, idle)
			}
			if queued, sent := s.queuedFor("conv1"), f.sentTo("conv1"); queued != 0 || sent != 3 {
				t.Fatalf("after recovery: queued=%d sent=%d, want 0 and 3", queued, sent)
			}
		})
	}
}

// Once relayRetryGap elapses for a backed-off multi-message queue, the earliest-failed message becomes eligible again.
func TestMultiMessageQueueRetriesAfterBackoffExpires(t *testing.T) {
	s, f := newQuietService(t)
	gap := relayRetryGap
	relayRetryGap = 80 * time.Millisecond
	t.Cleanup(func() { relayRetryGap = gap })
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })

	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	at := time.Now().UTC()
	s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "first", At: at})
	s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "second", At: at.Add(time.Second)})
	tries := relayTries(f, "conv1")
	refuseSendsTo(f, "conv1", &rpc.Error{Message: "the launcher did not start"})

	drainSettled(t, s, idle)
	drainSettled(t, s, idle)
	requireSupervisionEqual(t, len(triesOf(f, tries)), 2, "initial tries = %d, want 2")

	// Clear the failure and let the backoff timer expire; the next drain delivers.
	f.mu.Lock()
	f.onAssistantSend = nil
	f.failAssistant = nil
	f.mu.Unlock()
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "backed-off queue delivers after relayRetryGap", func() bool { return f.sentTo("conv1") >= 1 && !drainingNow(s, "conv1") })
	drainSettled(t, s, idle)
	if queued, sent := s.queuedFor("conv1"), f.sentTo("conv1"); queued != 0 || sent != 2 {
		t.Fatalf("after backoff expiry: queued=%d sent=%d, want 0 and 2", queued, sent)
	}
}

// RPC not_found is classified as relayFailedGone (#17592): sendNotTaken returns true, queued approval-results and
// main-conversation card answers leave the queue instead of staying forever, side-conversation card answers move to
// the main conversation, conversation_send notifies the sender with handoverGone, and logical placeholders keep their
// transient deferral.
func TestNotFoundClassifiedAsGoneAcrossRelayKinds(t *testing.T) {
	notFound := &rpc.Error{Code: "not_found", Message: "conversation is unreadable"}
	failSupervisionIf(t, !sendNotTaken(notFound), "sendNotTaken(not_found) = false, want true")

	t.Run("approval result leaves queue immediately", func(t *testing.T) {
		s, f, tries := relayRefusalEnv(t, notFound)
		s.queueRelay("side1", relayMsg{From: approvalResultFrom + "ix1", FromTitle: "Approval result", Tool: askAnswerTool, Text: "Approval ix1 applied", At: time.Now().UTC()})
		drainSettled(t, s, side1)
		for range 3 {
			drainSettled(t, s, side1)
		}
		requireSupervisionEqual(t, s.queuedFor("side1"), 0, "approval result remained queued (%d) after not_found")
		requireSupervisionEqual(t, len(triesOf(f, tries)), 1, "tries = %d, want 1")
	})

	t.Run("main conversation card answer leaves queue instead of looping", func(t *testing.T) {
		s, f := newQuietService(t)
		main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		f.setSessions("server", main)
		tries := relayTries(f, "conv1")
		refuseSendsTo(f, "conv1", notFound)

		s.queueRelay("conv1", relayMsg{From: "todo_1", FromTitle: "Todo", Tool: askAnswerTool, Text: "owner chose A", At: time.Now().UTC(), Owner: true})
		drainSettled(t, s, main)
		for range 3 {
			drainSettled(t, s, main)
		}
		requireSupervisionEqual(t, s.queuedFor("conv1"), 0, "main-chat card answer remained queued (%d) after not_found")
		requireSupervisionEqual(t, len(triesOf(f, tries)), 1, "tries = %d, want 1")
	})

	t.Run("side conversation card answer moves to main conversation", func(t *testing.T) {
		s, f, tries := relayRefusalEnv(t, notFound)
		s.queueRelay("side1", relayMsg{From: "todo_1", FromTitle: "Todo", Tool: askAnswerTool, Text: "owner chose B", At: time.Now().UTC(), Owner: true})
		drainSettled(t, s, side1)
		waitFor(t, "card answer delivered to main", func() bool { return f.sentTo("conv1") == 1 })
		requireSupervisionEqual(t, s.queuedFor("side1"), 0, "side1 queued = %d, want 0")
		requireSupervisionEqual(t, len(triesOf(f, tries)), 1, "side1 tries = %d, want 1")
		if texts := f.sentTexts("conv1"); len(texts) != 1 || !strings.Contains(texts[0], "owner chose B") {
			t.Fatalf("main conversation got %q, want card answer", texts)
		}
	})

	t.Run("conversation_send notifies sender with gone", func(t *testing.T) {
		s, f, tries := relayRefusalEnv(t, notFound)
		f.mu.Lock()
		f.hello.Locale = "en"
		f.mu.Unlock()
		s.queueRelay("side1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "status check", At: time.Now().UTC()})
		drainSettled(t, s, side1)
		waitFor(t, "sender notified of gone", func() bool { return f.sentTo("conv2") == 1 })
		if got := s.queuedFor("side1"); got != 0 || len(triesOf(f, tries)) != 1 {
			t.Fatalf("queued=%d tries=%d, want 0 and 1", s.queuedFor("side1"), len(triesOf(f, tries)))
		}
		requireSupervisionText(t, f.sentTexts("conv2")[0], "no longer available (gone)", true, "sender notice = %q, want gone notice")
	})

	t.Run("logical placeholder still defers transient not_found until physical row arrives", func(t *testing.T) {
		gap := relayRetryGap
		relayRetryGap = 10 * time.Second
		t.Cleanup(func() { relayRetryGap = gap })

		s, f := newQuietService(t)
		t.Cleanup(func() { stopRelayTimer(s, "lead1") })
		f.mu.Lock()
		f.known["conv1"] = true
		f.known["lead1"] = true
		f.mu.Unlock()
		main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		placeholder := proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusOffline, LogicalPlaceholder: true}
		physical := proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		f.setSessions("server", main, placeholder)

		s.queueRelay("lead1", relayMsg{From: "conv1", FromTitle: "Main", Tool: "conversation_send", Text: "wait for physical", At: time.Now().UTC()})
		refuseSendsTo(f, "lead1", notFound)
		drainSettled(t, s, placeholder)
		requireSupervisionEqual(t, s.queuedFor("lead1"), 1, "after first not_found on placeholder: queued = %d, want 1")

		f.mu.Lock()
		f.onAssistantSend = nil
		f.failAssistant = nil
		f.mu.Unlock()
		f.setSessions("server", main, physical)
		drainSettled(t, s, physical)
		if got := f.sentTo("lead1"); got != 1 || s.queuedFor("lead1") != 0 {
			t.Fatalf("after physical row listed: sent=%d queued=%d, want 1 and 0", got, s.queuedFor("lead1"))
		}
	})
}
