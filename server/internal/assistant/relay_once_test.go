//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Every try of a queued message goes under one once_id (the node sends an id once), and no client_msg_id; another message
// has its own id.
func TestRelayTriesShareOneMessageID(t *testing.T) {
	s, f := newQuietService(t)
	gap := relayRetryGap
	relayRetryGap = 0 // the second try right away; the gap has its own test
	t.Cleanup(func() { relayRetryGap = gap })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	at := time.Now().UTC()
	s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "first", At: at})
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	f.failAssistant = errors.New("the launcher did not start")
	f.mu.Unlock()
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the failed try", func() bool { return len(triesOf(f, tries)) == 1 && !drainingNow(s, "conv1") })
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the second try", func() bool { return f.sentTo("conv1") == 1 && !drainingNow(s, "conv1") })
	got := triesOf(f, tries)
	failSupervisionIf(t, len(got) != 2 || got[0] == "" || got[0] != got[1], "the tries went under %q, want one id twice", got)
	other := relayMsgID("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "second", At: at})
	if other == got[0] || relayMsgID("conv3", relayMsg{From: "conv2", Tool: "conversation_send", Text: "first", At: at}) == got[0] {
		t.Fatalf("another message or conversation shares the id %q", got[0])
	}
}

// The node took the message and wrote it, but answered after the manager stopped waiting (a node slower than the
// send's 90 s): the message is in the conversation, so it is taken as delivered and never sent again. Before, it
// stayed queued and went in once more on every drain while the node stayed slow.
func TestRelayInDoubtButInTheConversationIsNotSentAgain(t *testing.T) {
	s, f := newQuietService(t)
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	msg := relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "please register the lanes", At: time.Now().UTC()}
	s.queueRelay("conv1", msg)
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	f.failAssistant = context.DeadlineExceeded // written, then no answer in time
	f.mu.Unlock()
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.Before != nil && *p.Before == 2 {
			text := prompts.MessageSourceText(relayDeliveryText(msg, quoteWords{}), msg.source())
			return historyPage{Items: []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: text, TS: msg.At}}}, nil
		}
		return historyPage{Items: []proto.Item{{Seq: 2, TS: msg.At}}, HasMore: ptr(true)}, nil
	})

	drainRelayTest(t, s, idle)
	requireSupervisionEqual(t, s.queuedFor("conv1"), 0, "a message found in the conversation is still queued (%d)")
	drainRelayTest(t, s, idle)
	requireSupervisionEqual(t, len(triesOf(f, tries)), 1, "sent %d times, want once")
}

// A try in doubt whose line is not in the conversation stays queued, and the message behind it is not held up by it:
// the next drain sends that one first. The doubtful one is retried under the same id after the look budget.
func TestRelayInDoubtNotFoundStaysQueuedWithoutBlocking(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	at := time.Now().UTC()
	s.queueRelay("conv1", relayMsg{From: "conv2", Tool: "conversation_send", Text: "first", At: at})
	s.queueRelay("conv1", relayMsg{From: "conv3", Tool: "conversation_send", Text: "second", At: at.Add(time.Second)})
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	f.failAssistant = context.DeadlineExceeded // nothing written: the conversation has no such line
	f.mu.Unlock()
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the try in doubt to settle", func() bool { return len(triesOf(f, tries)) == 1 && !drainingNow(s, "conv1") })
	requireSupervisionEqual(t, s.queuedFor("conv1"), 2, "after a try in doubt not found: %d queued, want 2")
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	drainRelayTest(t, s, idle)
	for look := 1; look < relayLookLimit; look++ {
		if got := f.sentTo("conv1"); got != 1 {
			t.Fatalf("after %d checks, %d sends succeeded, want one", look, got)
		}
		advanceRelayLook(t, s, "conv1", look)
		drainRelayTest(t, s, idle)
	}
	n := f.notices()
	failSupervisionIf(t, len(n) != 2 || !strings.Contains(n[0], "second") || !strings.Contains(n[1], "first"), "went in as %q, want the one behind first, then the doubtful one", n)
	got := triesOf(f, tries)
	failSupervisionIf(t, len(got) != 3 || got[0] != got[2] || got[0] == got[1], "tries went under %q, want first, second, then first's id again", got)
}

// An older line with the same words is another message: a try in doubt stays queued when only such a line is there.
func TestRelayInDoubtOlderLineWithTheSameWordsIsNotIt(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	msg := relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "please register the lanes", At: time.Now().UTC()}
	s.queueRelay("conv1", msg)
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		prev(f, p)
		text, _ := p["text"].(string)
		f.items = append(f.items, proto.Item{Seq: len(f.items) + 1, Role: "user", Kind: proto.KindText, Text: text, TS: time.Now().Add(-10 * time.Minute)})
	}
	f.failAssistant = context.DeadlineExceeded
	f.mu.Unlock()
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the try in doubt to settle", func() bool { return len(triesOf(f, tries)) == 1 && !drainingNow(s, "conv1") })
	requireSupervisionEqual(t, s.queuedFor("conv1"), 1, "an older line with its words was taken as the message: %d queued, want 1")
}

// A supervision message in doubt keeps the conversation's pushes held while its line is found (its turn is a side
// exchange), and lets them go when it is not.
func TestSupervisionRelayInDoubtKeepsItsHoldOnlyWhenItWentIn(t *testing.T) {
	for _, wentIn := range []bool{true, false} {
		t.Run(fmt.Sprint("went in ", wentIn), func(t *testing.T) {
			s, f := newQuietService(t)
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })
			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			s.queueRelay("conv1", relayMsg{Tool: superviseTool, Text: "a task waits for your review", At: time.Now().UTC()})
			tries := relayTries(f, "conv1")
			f.mu.Lock()
			prev := f.onAssistantSend
			f.onAssistantSend = func(f *fakeHub, p map[string]any) {
				prev(f, p)
				if wentIn {
					text, _ := p["text"].(string)
					f.items = append(f.items, proto.Item{Seq: len(f.items) + 1, Role: "user", Kind: proto.KindText, Text: text, TS: time.Now()})
				}
			}
			f.failAssistant = context.DeadlineExceeded
			f.mu.Unlock()
			s.drainRelays("server", []proto.Session{idle})
			waitFor(t, "the try in doubt to settle", func() bool { return len(triesOf(f, tries)) == 1 && !drainingNow(s, "conv1") })
			if got := s.supervising("conv1"); got != wentIn {
				t.Fatalf("pushes held %v, want %v", got, wentIn)
			}
		})
	}
}

// A logical relay can reach the model before it appears in the manager's first transcript read.
func TestLogicalSupervisionFinishAfterUnconfirmedSend(t *testing.T) {
	for _, queued := range []bool{false, true} {
		for _, state := range []string{"landed", "legacy_echo", "absent", "other_id", "no_id", "owner_paste", "newer_input", "owner_spoke", "owner_spoke_ended", "owner_spoke_promoted", "turn_ended", "promoted"} {
			t.Run(fmt.Sprintf("queued=%v/%s", queued, state), func(t *testing.T) {
				store := &memStore{}
				s, f := newQuietServiceOn(t, store)
				ctx := context.Background()
				at := time.Now()
				text := prompts.RenderSupervise(prompts.Supervise{Entries: []prompts.SuperviseEntry{{Kind: "review", Title: "Example task"}}})
				msg := relayMsg{Tool: superviseTool, Text: text, At: at}
				relayID := relayMsgID("conv1", msg)
				var sentText string
				f.mu.Lock()
				f.onAssistantSend = func(_ *fakeHub, params map[string]any) {
					if params["once_id"] == relayID {
						sentText, _ = params["text"].(string)
					}
				}
				f.failAssistant = context.DeadlineExceeded
				f.mu.Unlock()
				if queued {
					s.queueRelay("conv1", msg)
					t.Cleanup(func() { stopRelayTimer(s, "conv1") })
					idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
					drainRelayTest(t, s, idle)
					stopRelayTimer(s, "conv1")
				} else if err := s.tryDirectRelay(ctx, "server", "conv1", &msg); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("initial send error = %v", err)
				}
				failSupervisionIf(t, s.supervising("conv1"), "an unconfirmed delivery is still suppressing pushes")
				f.mu.Lock()
				delivered := sentText
				f.mu.Unlock()
				if got := prompts.RelayMessageID(delivered); got != relayID {
					t.Fatalf("sent relay envelope ID = %q, want %q", got, relayID)
				}
				// The node records synthetic IDs as delivery receipts separately
				// and omits them from current runtime transcript items.
				var clientID string
				switch state {
				case "legacy_echo":
					clientID = proto.SegmentOnceIDPrefix + relayID
				case "other_id":
					delivered = prompts.RelayMessageText(text, msg.source(), relayID+"-different")
				case "no_id":
					delivered = prompts.MessageSourceText(text, msg.source())
				case "owner_paste":
					delivered = prompts.ProtectUserMessage(delivered)
				}
				f.mu.Lock()
				if state != "absent" {
					f.items = []proto.Item{
						{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Earlier owner request"},
						{Seq: 2, Role: "user", Kind: proto.KindText, TS: at, ClientMsgID: clientID, Text: delivered},
						{Seq: 3, Role: "system", Kind: proto.KindNotice, Text: "Example runtime notice"},
					}
				}
				if state == "newer_input" {
					f.items = append(f.items, proto.Item{Seq: 4, Role: "user", Kind: proto.KindText, Text: "Next owner request"})
				}
				f.mu.Unlock()
				if state == "other_id" {
					if arrived, err := s.relayArrived("server", "conv1", msg); arrived || err != nil {
						t.Fatalf("a different delivery with the same words confirmed the relay: arrived=%v err=%v", arrived, err)
					}
				}
				spoke := strings.HasPrefix(state, "owner_spoke")
				if spoke {
					s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
				}
				switch state {
				case "turn_ended", "owner_spoke_ended":
					s.endSupervisionTurn(ctx, "conv1", time.Now(), false)
				case "promoted", "owner_spoke_promoted":
					requireSupervisionOK(t, s.promoteSupervision("conv1"))
				}
				receipt, err := s.toolSupervisionFinish(ctx, "conv1", json.RawMessage(`{"visibility":"silent","summary":"Checked the example task."}`))
				if state == "landed" || state == "legacy_echo" || state == "owner_spoke" {
					failSupervisionIf(t, err != nil || !strings.Contains(receipt, `"visibility":"silent"`) || s.supervising("conv1") == spoke, "late delivery did not keep its supervision hold: result %q, error %v", receipt, err)
					restarted, _ := newQuietServiceOn(t, store)
					failSupervisionIf(t, restarted.supervising("conv1") == spoke, "verified supervision push state changed after restart")
				} else if promoted := strings.HasSuffix(state, "promoted"); promoted && !keptVisible(receipt, err) || !promoted && err == nil {
					t.Fatalf("%s allowed a silent finish: %q, %v", state, receipt, err)
				}
			})
		}
	}
}

func TestQueuedOwnerInputSupervisionRelayRetry(t *testing.T) {
	const machine, session = "server", "conv1"
	for _, tc := range []struct {
		name                    string
		confirm, promote, fresh bool
	}{
		{name: "pending"},
		{name: "confirmed before retry", confirm: true},
		{name: "promoted before retry", promote: true},
		{name: "different relay", promote: true, fresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, f := newQuietServiceOn(t, &memStore{})
			msg := relayMsg{Tool: superviseTool, Text: "Check the example task.", At: time.Now()}
			f.mu.Lock()
			f.failAssistant = context.DeadlineExceeded
			f.mu.Unlock()
			if err := s.tryDirectRelay(ctx, machine, session, &msg); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("first delivery should be unconfirmed: %v", err)
			}
			s.UserSpoke(ctx, SessionRef{MachineID: machine, SessionID: session})
			if tc.confirm {
				f.mu.Lock()
				f.items = []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText,
					Text: prompts.RelayMessageText(msg.Text, msg.source(), msg.OnceID)}}
				f.mu.Unlock()
				if _, err := s.toolSupervisionFinish(ctx, session, silentSupervisionFinish); err != nil {
					t.Fatalf("late transcript echo should restore the hold: %v", err)
				}
			}
			if tc.promote {
				requireSupervisionOK(t, s.promoteSupervision(session))
			}
			if tc.fresh {
				msg = relayMsg{Tool: superviseTool, Text: "Check a separate example task.", At: time.Now()}
			}
			requireSupervisionEqual(t, s.queueRelay(session, msg), 1, "queued deliveries = %d, want 1")
			s.relays.mu.Lock()
			head := s.relays.st.Queue[session][0]
			s.relays.mu.Unlock()
			f.mu.Lock()
			f.failAssistant = nil
			f.mu.Unlock()
			if _, wait, err := s.tryQueuedRelay(ctx, machine, session, &head); err != nil || wait != 0 {
				t.Fatalf("queued delivery should be confirmed: wait %v, error %v", wait, err)
			}
			if got := s.supervising(session); got != tc.fresh {
				t.Errorf("conversation-wide push hold after delivery = %t, want %t", got, tc.fresh)
			}
			if receipt, err := s.toolSupervisionFinish(ctx, session, silentSupervisionFinish); err != nil || (tc.promote && !tc.fresh && (!strings.Contains(receipt, `"downgraded":true`) || !strings.Contains(receipt, `"visibility":"user"`) || strings.Contains(receipt, `"visibility":"silent"`))) || (!(tc.promote && !tc.fresh) && !strings.Contains(receipt, `"visibility":"silent"`)) {
				t.Errorf("silent finish of the supervision delivery = %q, %v", receipt, err)
			}
			if tc.fresh {
				return
			}

			// The next input can appear without a stopped row between the two turns.
			f.mu.Lock()
			sent := f.sentItems[session]
			f.items = []proto.Item{sent[len(sent)-1], {Seq: 2, Role: "user", Kind: proto.KindText, Text: "Show my result."}}
			delete(f.sentItems, session)
			f.mu.Unlock()
			if _, err := s.toolSupervisionFinish(ctx, session, silentSupervisionFinish); err == nil {
				t.Error("the retried delivery let the owner turn finish silently")
			}
			end := s.endSupervisionTurn(ctx, session, time.Now(), false)
			if s.endedSupervisionMatches(ctx, session, end) {
				t.Error("the retried delivery could suppress the owner's completion push")
			}
		})
	}
}

// The same words from another conversation are not this relay's line: a try in doubt stays queued.
func TestRelayInDoubtSameWordsFromAnotherConversationIsNotIt(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	msg := relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "please register the lanes", At: time.Now().UTC()}
	other := msg
	other.From, other.FromTitle = "conv9", "Other"
	s.queueRelay("conv1", msg)
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		prev(f, p)
		f.items = append(f.items, proto.Item{Seq: len(f.items) + 1, Role: "user", Kind: proto.KindText,
			Text: prompts.MessageSourceText(relayText(other, quoteWords{}), other.source()), TS: time.Now()})
	}
	f.failAssistant = context.DeadlineExceeded
	f.mu.Unlock()
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the try in doubt to settle", func() bool { return len(triesOf(f, tries)) == 1 && !drainingNow(s, "conv1") })
	requireSupervisionEqual(t, s.queuedFor("conv1"), 1, "another conversation's line with the same words was taken as the message: %d queued, want 1")
}

// A try in doubt whose line came only after the look is not sent again: the next drain looks first (a node restarted in
// between no longer knows the once_id, so its guard would not hold).
func TestRelayInDoubtLooksAgainBeforeSendingAgain(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	msg := relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "please register the lanes", At: time.Now().UTC()}
	s.queueRelay("conv1", msg)
	tries := relayTries(f, "conv1")
	var sent string
	f.mu.Lock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		prev(f, p)
		sent, _ = p["text"].(string) // written, but its line is not in the transcript yet
	}
	f.failAssistant = context.DeadlineExceeded
	f.mu.Unlock()
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the first try in doubt", func() bool { return len(triesOf(f, tries)) == 1 && !drainingNow(s, "conv1") })
	requireSupervisionEqual(t, s.queuedFor("conv1"), 1, "not found yet, it stays queued: %d queued, want 1")
	f.mu.Lock()
	f.items = append(f.items, proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: sent, TS: time.Now()}) // the line lands late
	f.failAssistant = nil
	f.mu.Unlock()
	advanceRelayLook(t, s, "conv1", 1)
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the next drain", func() bool { return s.queuedFor("conv1") == 0 && !drainingNow(s, "conv1") })
	requireSupervisionEqual(t, len(triesOf(f, tries)), 1, "sent %d times, want once: the late line was not looked for first")
}

func TestRelayInDoubtSurvivesManagerAndNodeRestart(t *testing.T) {
	for _, name := range []string{"node restarted", "once_id expired"} {
		t.Run(name, func(t *testing.T) {
			store := &memStore{}
			s, f := newQuietServiceOn(t, store)
			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			s.queueRelay("conv1", relayMsg{From: "conv2", Tool: "conversation_send", Text: "check the schedule", At: time.Now().UTC()})
			tries := relayTries(f, "conv1")
			f.mu.Lock()
			f.failAssistant = context.DeadlineExceeded
			f.mu.Unlock()
			drainRelayTest(t, s, idle)
			stopRelayTimer(s, "conv1")
			msg := savedRelay(t, store, "conv1")
			if got := triesOf(f, tries); len(got) != 1 || msg.TriedAt.IsZero() || msg.Looks != 1 || msg.LookAfter.IsZero() {
				t.Fatalf("want one send and its saved attempt and check schedule, got %v and %+v", got, msg)
			}
			written := msg.TriedAt.Add(time.Second)
			if name == "once_id expired" {
				// Advance the age of the saved attempt and the transcript together past the node's TTL.
				const elapsed = 11 * time.Minute
				msg.TriedAt = msg.TriedAt.Add(-elapsed)
				msg.LookAfter = msg.LookAfter.Add(-elapsed)
				written = written.Add(-elapsed)
				requireSupervisionOK(t, store.PutSetting(t.Context(), relayKey, relayState{Queue: map[string][]relayMsg{"conv1": {msg}}}))
			}
			restarted, node := newQuietServiceOn(t, store)
			t.Cleanup(func() { stopRelayTimer(restarted, "conv1") })
			node.mu.Lock()
			node.items = []proto.Item{{Role: "user", Kind: proto.KindText, Text: relayDeliveryText(msg, quoteWords{}), TS: written}}
			node.mu.Unlock()
			if name == "node restarted" {
				drainRelayTest(t, restarted, idle)
				requireSupervisionEqual(t, savedRelay(t, store, "conv1"), msg, "restart changed a relay before its scheduled check: %+v")
				advanceRelayLook(t, restarted, "conv1", 1)
			}
			// This fake node would accept a resend. The transcript must settle the relay first.
			drainRelayTest(t, restarted, idle)
			if sent, queued := node.sentTo("conv1"), restarted.queuedFor("conv1"); sent != 0 || queued != 0 {
				t.Fatalf("after restart: %d new sends and %d queued, want neither", sent, queued)
			}
		})
	}
}

func TestRelayAttemptIsSavedBeforeSend(t *testing.T) {
	store := &memStore{}
	s, f := newQuietServiceOn(t, store)
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	s.queueRelay("conv1", relayMsg{From: "conv2", Tool: "conversation_send", Text: "check the schedule", At: time.Now().UTC()})
	entered := make(chan string, 1)
	finish := make(chan struct{})
	f.mu.Lock()
	f.onAssistantSend = func(_ *fakeHub, p map[string]any) {
		entered <- p["text"].(string)
		<-finish
	}
	f.mu.Unlock()
	s.drainRelays("server", []proto.Session{idle})
	var line string
	select {
	case line = <-entered:
	case <-time.After(5 * time.Second):
		close(finish)
		t.Fatal("the send did not start")
	}
	var atStop relayState
	ok, err := store.Setting(t.Context(), relayKey, &atStop)
	close(finish)
	waitFor(t, "the old manager's send to finish", func() bool { return !drainingNow(s, "conv1") })
	q := atStop.Queue["conv1"]
	failSupervisionIf(t, !ok || err != nil || len(q) != 1 || q[0].TriedAt.IsZero() || q[0].Looks != 0, "send started without a saved pre-send attempt: found %v, err %v, queue %+v", ok, err, q)
	// Start from the saved state at the interruption, without any of the old manager's later writes.
	afterStop := &memStore{}
	requireSupervisionOK(t, afterStop.PutSetting(t.Context(), relayKey, atStop))
	restarted, node := newQuietServiceOn(t, afterStop)
	node.mu.Lock()
	node.items = []proto.Item{{Role: "user", Kind: proto.KindText, Text: line, TS: q[0].TriedAt}}
	node.mu.Unlock()
	drainRelayTest(t, restarted, idle)
	if sent, queued := node.sentTo("conv1"), restarted.queuedFor("conv1"); sent != 0 || queued != 0 {
		t.Fatalf("after stopping mid-send: %d new sends and %d queued, want neither", sent, queued)
	}
}

func TestRelayUnsavedAttemptDoesNotSend(t *testing.T) {
	store := &memStore{}
	s, f := newQuietServiceOn(t, store)
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	s.queueRelay("conv1", relayMsg{Tool: superviseTool, Text: "review the schedule", At: time.Now().UTC()})
	tries := relayTries(f, "conv1")
	store.FailPuts(errors.New("settings write failed"))
	drainRelayTest(t, s, idle)
	if got := triesOf(f, tries); len(got) != 0 || !savedRelay(t, store, "conv1").TriedAt.IsZero() {
		t.Fatalf("an unsaved attempt was made: %v", got)
	}
	store.FailPuts(nil)
	drainRelayTest(t, s, idle)
	if got := triesOf(f, tries); len(got) != 1 || s.queuedFor("conv1") != 0 {
		t.Fatalf("relay did not go after settings recovered: tries %v, queue depth %d", got, s.queuedFor("conv1"))
	}
}

func TestRelayFailedReadWaitsForLateTranscript(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	msg := relayMsg{From: "conv2", Tool: "conversation_send", Text: "check the schedule", At: time.Now().UTC()}
	s.queueRelay("conv1", msg)
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	f.failAssistant = context.DeadlineExceeded
	f.itemsFail = 1
	f.mu.Unlock()
	drainRelayTest(t, s, idle)

	// An early session list must neither read again ahead of schedule nor resend.
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	drainRelayTest(t, s, idle)
	f.mu.Lock()
	reads := f.itemReads
	f.mu.Unlock()
	if got := triesOf(f, tries); len(got) != 1 || reads != 1 {
		t.Fatalf("before the scheduled check: tries %v, transcript reads %d, want one of each", got, reads)
	}
	advanceRelayLook(t, s, "conv1", 0)
	drainRelayTest(t, s, idle) // readable now, but the line has not been written yet
	if got := triesOf(f, tries); len(got) != 1 {
		t.Fatalf("retried after an early transcript miss: %v", got)
	}
	f.setItems([]proto.Item{{Role: "user", Kind: proto.KindText, Text: relayDeliveryText(msg, quoteWords{}), TS: time.Now()}}...)
	advanceRelayLook(t, s, "conv1", 1)
	drainRelayTest(t, s, idle)
	if got := triesOf(f, tries); len(got) != 1 || s.queuedFor("conv1") != 0 {
		t.Fatalf("late line did not settle the relay: tries %v, queue depth %d", got, s.queuedFor("conv1"))
	}
}

func TestRelayRetriesAfterBoundedUnreadableTranscript(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	s.queueRelay("conv1", relayMsg{Tool: superviseTool, Text: "review the schedule", At: time.Now().UTC()})
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	f.failAssistant = context.DeadlineExceeded
	f.itemsFail = relayLookLimit
	f.mu.Unlock()
	drainRelayTest(t, s, idle)
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	for _, misses := range []int{0, 0, 0, 1, 2} { // two more failed reads, then three complete misses
		failSupervisionIf(t, len(triesOf(f, tries)) != 1, "unreadable transcript counted as a miss")
		advanceRelayLook(t, s, "conv1", misses)
		drainRelayTest(t, s, idle)
	}
	if got := triesOf(f, tries); len(got) != 2 || got[0] == "" || got[0] != got[1] || s.queuedFor("conv1") != 0 {
		t.Fatalf("fallback should send once under the same id: tries %v, queue depth %d", got, s.queuedFor("conv1"))
	}
}

func TestRelayContextOnlyMatchesItsOwnPayload(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	msg := relayMsg{From: "conv2", Tool: "conversation_send", At: time.Now().UTC(),
		Text: `<persona-context kind="context">The relay's only content.</persona-context>`}
	other := msg
	other.Text = `<persona-context kind="context">An unrelated message from the same chat.</persona-context>`
	s.queueRelay("conv1", msg)
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	f.failAssistant = context.DeadlineExceeded
	f.items = []proto.Item{{Role: "user", Kind: proto.KindText, Text: relayDeliveryText(other, quoteWords{}), TS: time.Now()}}
	f.mu.Unlock()
	drainRelayTest(t, s, idle)
	advanceRelayLook(t, s, "conv1", 1) // another context-only line from the same sender did not match
	f.mu.Lock()
	line := prompts.MessageSourceText(relayDeliveryText(msg, quoteWords{}), msg.source())
	f.items = append(f.items, proto.Item{Role: "user", Kind: proto.KindText, Text: line, TS: time.Now()})
	f.mu.Unlock()
	drainRelayTest(t, s, idle)
	if got := triesOf(f, tries); len(got) != 1 || s.queuedFor("conv1") != 0 {
		t.Fatalf("context-only line did not settle the relay: tries %v, queue depth %d", got, s.queuedFor("conv1"))
	}
}

func TestRelayContextOnlySurvivesTranscriptParsing(t *testing.T) {
	for _, codex := range []bool{false, true} {
		t.Run(fmt.Sprintf("codex=%v", codex), func(t *testing.T) {
			s, f := newQuietService(t)
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })
			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			const body = "The only content was in this block."
			msg := relayMsg{From: "conv2", Tool: "conversation_send", At: time.Now().UTC(),
				Text: "<persona-context>" + body + "</persona-context>"}
			s.queueRelay("conv1", msg)
			tries := relayTries(f, "conv1")
			var line string
			f.mu.Lock()
			prev := f.onAssistantSend
			f.onAssistantSend = func(f *fakeHub, p map[string]any) {
				prev(f, p)
				line = p["text"].(string)
			}
			f.failAssistant = context.DeadlineExceeded
			f.mu.Unlock()
			drainRelayTest(t, s, idle)

			chat := newTranscriptChat(t, codex)
			chat.user(line)
			items, _, _ := chat.file.PageTurns(0, 3, 2000)
			failSupervisionIf(t, len(items) != 1 || strings.Contains(items[0].Text, body), "expected one transcript line with the bare context removed, got %+v", items)
			items[0].TS = time.Now() // the transcript fixture uses a fixed timestamp
			f.mu.Lock()
			f.items = items
			f.failAssistant = nil
			f.mu.Unlock()
			advanceRelayLook(t, s, "conv1", 1)
			drainRelayTest(t, s, idle)
			if got := triesOf(f, tries); len(got) != 1 || s.queuedFor("conv1") != 0 {
				t.Fatalf("parsed transcript did not settle the relay: tries %v, queue depth %d", got, s.queuedFor("conv1"))
			}
		})
	}
}

func TestConversationSendReportsNodeReceipt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		interrupt bool
		queued    bool
		err       error
		want      string
	}{
		{name: "older node delivered", want: "Sent to"},
		{name: "node queued", queued: true, want: "Queued for"},
		{name: "interjection queued", interrupt: true, queued: true, want: "Queued for"},
		{name: "interjection refused while busy", interrupt: true, err: &rpc.Error{Code: "busy"}, want: "is queued"},
		{name: "reply lost", err: context.DeadlineExceeded, want: "Waiting to confirm delivery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &memStore{}
			s, f := newQuietServiceOn(t, store)
			ctx := t.Context()
			setSettings(t, s, func(v *Settings) { v.UrgentRelay = true })
			f.setLocale(string(i18n.En))
			status := proto.StatusIdle
			if tc.interrupt {
				status = proto.StatusWorking
			}
			f.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: status})
			f.mu.Lock()
			f.known["conv2"] = true
			f.failAssistant = tc.err
			f.assistantAnswer = func(map[string]any) map[string]any {
				if tc.queued {
					return map[string]any{"queued": true} // no queue diagnostics on older nodes
				}
				return nil
			}
			f.mu.Unlock()
			tries := relayTries(f, "conv2")
			args := fmt.Appendf(nil, `{"id":"conv2","text":"status","priority":"urgent","interrupt":%t}`, tc.interrupt)
			out, err := s.toolConversationSend(ctx, "conv1", args)
			failSupervisionIf(t, err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, "interjecting"), "receipt = %q, %v, want %q", out, err, tc.want)
			q := queuedRelays(s, "conv2")
			ids := triesOf(f, tries)
			failSupervisionIf(t, len(ids) != 1, "sends = %q, want one", ids)
			if tc.queued || tc.err != nil {
				msg := savedRelay(t, store, "conv2")
				if msg.Interject || msg.DeliveryQueued != tc.queued || relayMsgID("conv2", msg) != ids[0] ||
					((tc.queued || relayInDoubt(tc.err)) && msg.TriedAt.IsZero()) {
					t.Fatalf("saved relay = %+v", msg)
				}
				failSupervisionIf(t, relayInDoubt(tc.err) && !msg.LookAfter.IsZero(), "a lost reply should be eligible for an immediate transcript check")
			} else if len(q) != 0 {
				t.Fatalf("delivered relay still queued: %+v", q)
			}
		})
	}
}

func TestRelayMixedNodeReceiptsReconcileByID(t *testing.T) {
	store := &memStore{}
	s, f := newQuietServiceOn(t, store)
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	at := time.Now().UTC()
	index := map[string]int{}
	sent := map[string]proto.Item{}
	pending := map[string]bool{}
	for i := range 9 {
		tool := [3]string{"conversation_send", extensionEventTool, noticeTool}[i/3]
		msg := relayMsg{From: "conv2", Tool: tool, Text: "Same words for every delivery", At: at.Add(time.Duration(i))}
		id := relayMsgID(idle.SessionID, msg)
		index[id] = i
		if i%3 != 0 {
			pending[id] = i%3 == 1 // queued downstream or an ambiguous send
		}
		s.queueRelay(idle.SessionID, msg)
	}
	f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			OnceID string `json:"once_id"`
			Text   string `json:"text"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		i, ok := index[p.OnceID]
		if !ok || sent[p.OnceID].Text != "" || prompts.RelayMessageID(p.Text) != p.OnceID {
			t.Errorf("unexpected send of relay %q", p.OnceID)
		}
		item := proto.Item{Seq: i + 1, Role: "user", Kind: proto.KindText, Text: p.Text, TS: at}
		sent[p.OnceID] = item
		switch i % 3 {
		case 1:
			return map[string]any{"queued": true}, nil
		case 2:
			return nil, context.DeadlineExceeded
		default:
			f.items = append(f.items, item)
			return map[string]any{}, nil
		}
	})
	verifyQueue := func() {
		t.Helper()
		var st relayState
		requireSupervisionOK(t, supervisionEditError(store.Setting(t.Context(), relayKey, &st)))
		q := st.Queue[idle.SessionID]
		failSupervisionIf(t, len(q) != len(pending), "durable queue has %d relays, want %d", len(q), len(pending))
		for _, m := range q {
			id := relayMsgID(idle.SessionID, m)
			if queued, ok := pending[id]; !ok || m.DeliveryQueued != queued || m.TriedAt.IsZero() || m.LookAfter.IsZero() {
				t.Fatalf("unexpected queue state for %s: %+v", id, m)
			}
		}
	}
	for range index {
		drainRelayTest(t, s, idle)
	}
	verifyQueue()
	for id := range pending {
		f.mu.Lock()
		f.items = append(f.items, sent[id])
		f.mu.Unlock()
		s.relays.mu.Lock()
		for i := range s.relays.st.Queue[idle.SessionID] {
			m := &s.relays.st.Queue[idle.SessionID][i]
			if relayMsgID(idle.SessionID, *m) == id {
				m.LookAfter = time.Time{}
			}
		}
		s.relays.mu.Unlock()
		drainRelayTest(t, s, idle)
		delete(pending, id)
		verifyQueue()
	}
}

func retireRelay(s *Service, id string, msg relayMsg, again, ended bool) (bool, []superviseSignal, error) {
	sent := s.sentRelay(id, msg, again, ended)
	left, _, err := relay.Retire(id, msg, sent, sent, &s.relays.tries, &s.relays.sending)
	return left, sent.replay, err
}

// A second exact confirmation can rewrite a withdrawn head while its earlier copy is being drained. The old copy must
// not restore signals from a head it did not actually remove. The head's durable doubt time must also survive restart
// and a landed check that could not remove that changed head, or a later drain replays delivered signals (#5732).
func TestWithdrawnRelayReplayRequiresRemovingSameHead(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	start := superviseSignal{Todo: "todo-b", Kind: sigUnjudged, Key: "start-unknown@todo-b", At: time.Now()}
	other := superviseSignal{Todo: "todo-c", Kind: sigStalled, Key: "still-pending", At: time.Now()}
	oldSignals := []superviseSignal{start, other}
	msg := relayMsg{Tool: superviseTool, Text: "mixed supervision", At: time.Now(), Withdrawn: true, DoubtedAt: time.Now().Add(-time.Second), Signals: encodeDigestSignals(oldSignals)}
	failSupervisionIf(t, s.queueRelay("conv1", msg) != 1, "the withdrawn head was not queued")
	f.setItems(append(f.items, proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: msg.Text, TS: time.Now()})...)
	newSignals := []superviseSignal{other}
	updated := msg
	updated.Signals = encodeDigestSignals(newSignals) // the second confirmation removed start from the durable head, retaining its doubt time
	r := &s.relays
	r.mu.Lock()
	r.st.Queue["conv1"][0] = updated
	r.tries.Settled(relayMsgID("conv1", msg)) // only the durable head survives a real restart
	r.mu.Unlock()
	failSupervisionIf(t, !s.relayLanded("server", "conv1", msg), "the persisted in-doubt original was not recognized after restart")
	r.mu.Lock()
	_, replay, _ := retireRelay(s, "conv1", msg, true, false)
	queued := len(r.st.Queue["conv1"])
	restored := r.st.SupervisePending[start.id()]
	r.mu.Unlock()
	failSupervisionIf(t, len(replay) != 0 || restored.Key != "", "a stale head copy replayed confirmed signals: replay=%+v restored=%+v", replay, restored)
	failSupervisionIf(t, queued != 1, "the changed queue head was removed by an older copy: %d queued", queued)
	failSupervisionIf(t, !s.relayLanded("server", "conv1", updated), "the changed-head check discarded the durable delivery evidence before removal")
	r.mu.Lock()
	_, replay, _ = retireRelay(s, "conv1", updated, false, false)
	queued = len(r.st.Queue["conv1"])
	r.mu.Unlock()
	failSupervisionIf(t, len(replay) != 0 || queued != 0, "the landed updated head was replayed or retained: replay=%+v queued=%d", replay, queued)
}

// A successful original digest covers only signals it actually carried. A concurrently retained new signal must keep
// both its queue head and durable outbox entry even when the narrowed head is withdrawn (#5732).
func TestSuccessfulRelayRemovalRejectsUncoveredSupervisionSignals(t *testing.T) {
	s, _ := newQuietServiceOn(t, &memStore{})
	start := superviseSignal{Todo: "todo-a", Kind: sigUnjudged, Key: "start", At: time.Now()}
	other := superviseSignal{Todo: "todo-b", Kind: sigStalled, Key: "other", At: time.Now()}
	sent := relayMsg{Tool: superviseTool, Text: "mixed supervision", At: time.Now(), Signals: encodeDigestSignals([]superviseSignal{start, other})}
	failSupervisionIf(t, s.queueRelay("conv1", sent) != 1, "the mixed digest was not queued")
	newSignal := superviseSignal{Todo: "todo-c", Kind: sigReview, Key: "new-after-send", At: time.Now()}
	r := &s.relays
	r.mu.Lock()
	r.st.Queue["conv1"][0].Withdrawn = true
	r.st.Queue["conv1"][0].Signals = encodeDigestSignals([]superviseSignal{newSignal})
	r.st.SupervisePending = map[string]superviseSignal{newSignal.id(): newSignal}
	left, replay, err := retireRelay(s, "conv1", sent, true, false)
	queued := len(r.st.Queue["conv1"])
	retained := r.st.SupervisePending[newSignal.id()]
	r.mu.Unlock()
	failSupervisionIf(t, left || err != nil || len(replay) != 0 || queued != 1 || retained.Key != newSignal.Key, "an uncovered new signal was acknowledged: replay=%+v queued=%d retained=%+v", replay, queued, retained)
}

// A manager can stop after the original send lands but before it removes a withdrawn durable head. That head has no
// in-doubt marker, yet its original line is already in the conversation: the remaining signals must not be replayed.
func TestWithdrawnRelayLandedBeforeRestartDoesNotReplayWithoutDoubt(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	start := superviseSignal{Todo: "todo-b", Kind: sigUnjudged, Key: "start-unknown@todo-b", At: time.Now()}
	other := superviseSignal{Todo: "todo-c", Kind: sigStalled, Key: "already-delivered", At: time.Now()}
	signals := []superviseSignal{start, other}
	msg := relayMsg{Tool: superviseTool, Text: "mixed supervision", At: time.Now(), Withdrawn: true, Signals: encodeDigestSignals(signals)}
	failSupervisionIf(t, s.queueRelay("conv1", msg) != 1, "the withdrawn head was not queued")
	f.setItems(append(f.items, proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: msg.Text, TS: time.Now()})...)
	s.drainRelays("server", []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}})
	waitFor(t, "the landed withdrawn head to leave the queue", func() bool { return s.queuedFor("conv1") == 0 })
	if got := storedSupervisePending(t, s); len(got) != 0 {
		t.Fatalf("the landed original left signals for a duplicate after restart: %+v", got)
	}
}

// Selective /stop owns the same doubtful-head boundary as start confirmation. If the original mixed text did not land,
// its stopped task must not be sent again; the remaining task is replayed without the old text (#5732).
func TestStopDoubtfulMixedDigestDoesNotResendStoppedTask(t *testing.T) {
	st := &memOver{memStore: &memStore{}}
	var failing atomic.Bool
	var refused atomic.Int32
	st.putSetting = func(ctx context.Context, key string, v any) error {
		if key == relayKey && failing.Load() {
			refused.Add(1)
			return errors.New("save failed")
		}
		return st.memStore.PutSetting(ctx, key, v)
	}
	s, f := newQuietServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	stopped := superviseSignal{Todo: "stopped-task", Kind: sigReview, Key: "stopped-review", At: time.Now()}
	other := superviseSignal{Todo: "other-task", Kind: sigReview, Key: "other-review", At: time.Now()}
	signals := []superviseSignal{stopped, other}
	msg := relayMsg{Tool: superviseTool, Text: "stopped task\nremaining task", At: time.Now(), DoubtedAt: time.Now().Add(-time.Second), Signals: encodeDigestSignals(signals)}
	s.queueRelay("conv1", msg)
	n, taken := s.dropQueuedSupervisionTasks("conv1", map[string]bool{stopped.Todo: true}, nil)
	failSupervisionIf(t, n != 0 || len(taken) != 1 || taken[0].Key != stopped.Key, "selective stop of a doubtful head = %d, %+v", n, taken)
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	failing.Store(true) // a head whose removal is not saved still holds its signals: nothing is said again yet
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "refused removals", func() bool { return refused.Load() >= 3 })
	s.supervise.mu.Lock()
	again := len(s.supervise.pending)
	s.supervise.mu.Unlock()
	if again != 0 || s.queuedFor("conv1") != 1 {
		t.Fatalf("after refused removals %d signals are to be said again and %d messages are queued, want 0 and 1", again, s.queuedFor("conv1"))
	}
	failing.Store(false)
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the doubtful stopped head to settle", func() bool { return s.queuedFor("conv1") == 0 })
	requireSupervisionText(t, strings.Join(f.noticesTo("conv1"), "\n"), "stopped task", false, "the failed original resent a stopped task: %q")
	if got := storedSupervisePending(t, s)[other.id()]; got.Key != other.Key {
		t.Fatalf("the other mixed signal was not replayed after the doubtful head failed: %+v", got)
	}
}
