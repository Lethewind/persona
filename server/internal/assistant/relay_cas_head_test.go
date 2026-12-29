//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRelayHeadValueSurvivesJSON(t *testing.T) {
	now := time.Now()
	msg := relayMsg{From: "source", Text: "payload", At: now, QueuedAt: now, DecisionAt: now, Due: now, LookBy: now,
		Quote: &relayRequest{BriefRequest: briefs.BriefRequest{Text: "quoted", At: now, Via: []string{"source"}}},
		Chat:  &chatReply{Sent: now, IDs: []string{"message"}}}
	clone := cloneViaJSON(msg)
	failSupervisionIf(t, !sameRelayValue(msg, clone) || !sameRelayHeadContent(msg, clone), "JSON clone changed value identity")
	clone.At = clone.At.In(time.FixedZone("other", 3600))
	clone.LookBy = clone.LookBy.In(time.FixedZone("look-by-zone", -3600))
	failSupervisionIf(t, !sameRelayValue(msg, clone), "equivalent instant changed identity")
	clone.TriedAt = now
	clone.Looks = 2
	clone.LookAfter = now
	clone.DoubtedAt = now
	clone.ConfirmFails = 1
	clone.DeliveryQueued, clone.InterruptAttempted = true, true
	failSupervisionIf(t, sameRelayValue(msg, clone) || !sameRelayHeadContent(msg, clone), "attempt comparison contract changed")
	for _, change := range []struct {
		name  string
		apply func(*relayMsg)
	}{
		{"text", func(m *relayMsg) { m.Text = "replacement" }},
		{"quote", func(m *relayMsg) { m.Quote.Text = "replacement" }},
		{"chat", func(m *relayMsg) { m.Chat.IDs[0] = "replacement" }},
		{"time", func(m *relayMsg) { m.At = m.At.Add(time.Second) }},
		{"look by", func(m *relayMsg) { m.LookBy = m.LookBy.Add(time.Second) }},
		{"nil quote", func(m *relayMsg) { m.Quote = nil }},
		{"nil chat", func(m *relayMsg) { m.Chat = nil }},
	} {
		t.Run(change.name, func(t *testing.T) {
			other := cloneViaJSON(msg)
			change.apply(&other)
			failSupervisionIf(t, sameRelayHeadContent(msg, other), "changed payload matched")
		})
	}
	failSupervisionIf(t, !sameRelayValue(relayMsg{}, cloneViaJSON(relayMsg{})), "zero value changed")
	failSupervisionIf(t, sameRelayValue(relayMsg{}, relayMsg{Quote: &relayRequest{}}), "nil quote matched empty quote")
}

// Uses the production commitRelayLocked path, including its successful-CAS JSON clone, not PutSetting-only fakes.
func TestRelayCASQuotedHeadRetiresAndTenMessageReplay(t *testing.T) {
	st := newCASTestStore()
	s, f := newQuietServiceOn(t, st)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	at := time.Now().UTC()
	for i := range 10 {
		msg := relayMsg{From: fmt.Sprintf("source-%d", i), Tool: "conversation_send", Text: fmt.Sprintf("synthetic report %d", i), At: at.Add(time.Duration(i) * time.Millisecond)}
		if i == 0 {
			msg.Quote = &relayRequest{BriefRequest: briefs.BriefRequest{Text: "synthetic owner request", At: at}}
		}
		if i == 3 {
			msg.Tool = "task_notice"
			msg.State = "failed"
		}
		s.queueRelay("conv1", msg)
	}
	tries := relayTries(f, "conv1")
	echoLostReplies(f, 0)
	for remaining := 9; remaining >= 0; remaining-- {
		drainRelayTest(t, s, idle)
		if got := s.queuedFor("conv1"); got != remaining {
			t.Fatalf("memory queued=%d want %d", got, remaining)
		}
		var durable relayState
		if ok, err := st.Setting(t.Context(), relayKey, &durable); !ok || err != nil {
			t.Fatalf("reload: %v %v", ok, err)
		}
		if got := len(durable.Queue["conv1"]); got != remaining {
			t.Fatalf("durable queued=%d want %d", got, remaining)
		}
	}
	requireSupervisionEqual(t, len(triesOf(f, tries)), 10, "RPC sends=%d want 10")
	puts := st.Puts()
	failSupervisionIf(t, puts > 100, "unbounded CAS writes: %d", puts)
	f.mu.Lock()
	reads := f.itemReads
	f.mu.Unlock()
	failSupervisionIf(t, reads > 40, "unbounded transcript RPCs: %d", reads)
	t.Logf("10 synthetic messages retired, durable queue=0, sends=10, transcript RPCs=%d, CAS writes=%d", reads, puts)
}

// echoLostReplies has every assistant.send land in the chat as the user's item (at seq; 0: the next one) and still
// fail with context.DeadlineExceeded: the message went in, its reply was lost.
func echoLostReplies(f *fakeHub, seq int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		if prev != nil {
			prev(f, p)
		}
		text, _ := p["text"].(string)
		f.items = append(f.items, proto.Item{Seq: cmp.Or(seq, len(f.items)+1), Role: "user", Kind: proto.KindText, Text: text, TS: time.Now()})
	}
	f.failAssistant = context.DeadlineExceeded
}

func TestRelayCASRetirementSaveFailureRecoversWithoutResend(t *testing.T) {
	for _, lostReply := range []bool{false, true} {
		t.Run(fmt.Sprint(lostReply), func(t *testing.T) {
			st, failRemoval := newCASTestStore(), false
			st.compare = func(_ context.Context, key string, rev int64, v any) error {
				if key == relayKey && failRemoval && len(v.(relayState).Queue["conv1"]) == 0 {
					if lostReply {
						_, _, _ = st.compareSettingRevisionWithLease(nil, key, rev, v)
					}
					return errors.New("synthetic retirement write failure")
				}
				return nil
			}
			s, f := newQuietServiceOn(t, st)
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })
			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			// Queued as queueRelay does, without its releaseHeldAsks goroutine: run late, that one reloads the cache the
			// drain below invalidates, and the check after it would read the reload.
			s.relays.mu.Lock()
			queued := s.relayLocked(t.Context())
			if queued {
				s.relays.st.Queue["conv1"] = []relayMsg{{From: "source", Tool: "conversation_send", Text: "synthetic report", At: time.Now().UTC(), Quote: &relayRequest{}, QueuedAt: time.Now().UTC(), Depth: 1}}
				queued = s.saveRelayLocked() == nil
			}
			s.relays.mu.Unlock()
			failSupervisionIf(t, !queued, "could not queue the relay")
			tries := relayTries(f, "conv1")
			echoLostReplies(f, 1)
			failRemoval = true
			drainRelayTest(t, s, idle)
			stopRelayTimer(s, "conv1")
			s.relays.mu.Lock()
			invalidated, retained := !s.relays.loaded, len(s.relays.st.Queue["conv1"])
			s.relays.mu.Unlock()
			failSupervisionIf(t, !invalidated || retained != 1, "uncertain removal announced success or kept a valid cache")
			var durable relayState
			_, _ = st.Setting(t.Context(), relayKey, &durable)
			want := 1
			if lostReply {
				want = 0
			}
			if len(durable.Queue["conv1"]) != want {
				t.Fatalf("failed removal durable queue=%d want %d", len(durable.Queue["conv1"]), want)
			}
			failRemoval = false
			drainRelayTest(t, s, idle)
			failSupervisionIf(t, s.queuedFor("conv1") != 0, "recovery did not retire head")
			failSupervisionIf(t, len(triesOf(f, tries)) != 1, "already delivered message resent")
		})
	}
}

func TestRelayCASChangedHeadBacksOff(t *testing.T) {
	st := newCASTestStore()
	s, f := newQuietServiceOn(t, st)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	s.queueRelay("conv1", relayMsg{From: "source", Tool: "conversation_send", Text: "original", At: time.Now().UTC(), Quote: &relayRequest{}})
	f.mu.Lock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		if prev != nil {
			prev(f, p)
		}
		s.relays.mu.Lock()
		s.relays.st.Queue["conv1"][0].Quote.Text = "replacement"
		if err := s.saveRelayLocked(); err != nil {
			panic(err)
		}
		s.relays.mu.Unlock()
		f.calls = nil // count only work scheduled after the in-flight send
	}
	f.mu.Unlock()
	drainRelayTest(t, s, idle)
	s.relays.mu.Lock()

	timer := s.relays.holds["conv1"]
	replacement := cloneViaJSON(s.relays.st.Queue["conv1"])
	s.relays.mu.Unlock()
	failSupervisionIf(t, len(replacement) != 1 || replacement[0].Quote.Text != "replacement", "replacement head lost")
	failSupervisionIf(t, timer == nil, "replacement retry has no backoff")
	// Give an immediate callback enough time to fire; a bounded retry must still be cancellable.
	<-time.After(75 * time.Millisecond)
	failSupervisionIf(t, !timer.Stop(), "replacement retry fired immediately")
	f.mu.Lock()
	lists := 0
	for _, call := range f.calls {
		if call.Method == DeviceSessionsList {
			lists++
		}
	}
	f.mu.Unlock()
	failSupervisionIf(t, lists != 0, "replacement immediately reselected through %d session-list RPCs", lists)
	// A single completed RPC must not immediately select the replacement again.
	failSupervisionIf(t, relayWriteBackoff <= 0, "replacement retry is immediate")
}

func TestRelayCASConfirmationFailureRetainsHead(t *testing.T) {
	st, failReceipt := newCASTestStore(), false
	st.update = func(key string) error {
		if failReceipt && strings.HasPrefix(key, "assistant.todo_outbox/") {
			return errors.New("synthetic receipt write failure")
		}
		return nil
	}
	s, f := newQuietServiceOn(t, st)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	key := todoruntime.NewKey("synthetic-todo", "round", todoruntime.PRStatusWake())
	box := todoruntime.NewOutbox(st)
	e, _, err := box.Enqueue(t.Context(), key, "synthetic wake")
	requireSupervisionOK(t, err)
	if _, _, err = box.Dispatch(t.Context(), e, todoRelayTransport("delivery")); err != nil {
		t.Fatal(err)
	}
	g := superviseSignal{Todo: "synthetic-todo", Kind: sigReview, Key: "round", Deliveries: []todoruntime.Key{key}}
	s.queueRelay("conv1", relayMsg{From: "source", Tool: "conversation_send", Text: "synthetic report", At: time.Now().UTC(), Quote: &relayRequest{}, TodoDeliveryID: "delivery", Signals: encodeDigestSignals([]superviseSignal{g})})
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	tries := relayTries(f, "conv1")
	echoLostReplies(f, 1)
	failReceipt = true
	drainRelayTest(t, s, idle)
	stopRelayTimer(s, "conv1")
	var durable relayState
	_, _ = st.Setting(t.Context(), relayKey, &durable)
	failSupervisionIf(t, len(durable.Queue["conv1"]) != 1 || s.queuedFor("conv1") != 1, "failed confirmation deleted head")
	failReceipt = false
	s.relays.mu.Lock()
	s.relays.st.Queue["conv1"][0].LookAfter = time.Time{}
	s.relays.mu.Unlock()
	drainRelayTest(t, s, idle)
	failSupervisionIf(t, s.queuedFor("conv1") != 0 || len(triesOf(f, tries)) != 1, "confirmation recovery lost or resent message")
	e, _, err = box.Lookup(t.Context(), key)
	failSupervisionIf(t, err != nil || e.State() != todoruntime.Acked(), "receipt not acked: %v", err)
}

func TestRelayCASConflictPreservesChangedGeneration(t *testing.T) {
	st, replaceOnRemoval := newCASTestStore(), false
	st.compare = func(ctx context.Context, key string, _ int64, v any) error {
		if key == relayKey && replaceOnRemoval && len(v.(relayState).Queue["conv1"]) == 0 {
			replaceOnRemoval = false
			var fresh relayState
			freshRev, _, err := st.SettingWithRevision(ctx, key, &fresh)
			if err != nil {
				return err
			}
			fresh.Queue["conv1"][0].Quote.Text = "changed by competing writer"
			_, _, err = st.compareSettingRevisionWithLease(nil, key, freshRev, fresh)
			return err
		}
		return nil
	}
	s, f := newQuietServiceOn(t, st)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	s.queueRelay("conv1", relayMsg{OnceID: "stable-delivery", From: "source", Tool: "conversation_send", Text: "report", At: time.Now().UTC(), Quote: &relayRequest{}})
	tries := relayTries(f, "conv1")
	replaceOnRemoval = true
	drainRelayTest(t, s, proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	stopRelayTimer(s, "conv1")
	var durable relayState
	_, _ = st.Setting(t.Context(), relayKey, &durable)
	failSupervisionIf(t, len(durable.Queue["conv1"]) != 1 || durable.Queue["conv1"][0].Quote.Text != "changed by competing writer", "CAS replay removed a new content generation")
	failSupervisionIf(t, len(triesOf(f, tries)) != 1, "replacement spun immediately")
}

// Replays the incident's ordering shape with synthetic content: a confirmed quoted head, a newly prepended
// supervision message, then eight ordinary reports. The withdrawn supervision follows the existing stale policy.
func TestRelayCASPreemptedTenMessageReplay(t *testing.T) {
	st := newCASTestStore()
	s, f := newQuietServiceOn(t, st)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	at := time.Now().UTC()
	for i := range 9 {
		m := relayMsg{From: fmt.Sprintf("source-%d", i), Tool: "conversation_send", Text: fmt.Sprintf("synthetic report %d", i), At: at.Add(time.Duration(i) * time.Millisecond)}
		if i == 0 {
			m.Quote = &relayRequest{BriefRequest: briefs.BriefRequest{Text: "synthetic request", At: at}}
		}
		s.queueRelay("conv1", m)
	}
	tries := relayTries(f, "conv1")
	inserted := false
	f.mu.Lock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		if prev != nil {
			prev(f, p)
		}
		text, _ := p["text"].(string)
		f.items = append(f.items, proto.Item{Seq: len(f.items) + 1, Role: "user", Kind: proto.KindText, Text: text, TS: time.Now()})
		if !inserted {
			inserted = true
			s.relays.mu.Lock()
			supervision := relayMsg{From: superviseTool, Tool: superviseTool, Text: "synthetic withdrawn review", At: time.Now().UTC(), Withdrawn: true}
			s.relays.st.Queue["conv1"] = append([]relayMsg{supervision}, s.relays.st.Queue["conv1"]...)
			if err := s.saveRelayLocked(); err != nil {
				panic(err)
			}
			s.relays.mu.Unlock()
		}
	}
	f.failAssistant = context.DeadlineExceeded
	f.mu.Unlock()
	for step := 0; step < 12 && s.queuedFor("conv1") > 0; step++ {
		drainRelayTest(t, s, idle)
		stopRelayTimer(s, "conv1")
	}
	var durable relayState
	_, _ = st.Setting(t.Context(), relayKey, &durable)
	if len(durable.Queue["conv1"]) != 0 {
		t.Fatalf("ten-message replay stuck: %d", len(durable.Queue["conv1"]))
	}
	ids := triesOf(f, tries)
	failSupervisionIf(t, len(ids) != 9, "expected 9 unique sends and stale supervision retirement, got %d", len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		failSupervisionIf(t, seen[id], "confirmed quoted head resent")
		seen[id] = true
	}
	puts := st.Puts()
	failSupervisionIf(t, puts > 100, "unbounded replay writes: %d", puts)
	f.mu.Lock()
	reads := f.itemReads
	f.mu.Unlock()
	failSupervisionIf(t, reads > 40, "unbounded transcript RPCs: %d", reads)
	t.Logf("10-message preemption replay: durable queue=0, unique sends=9, stale supervision=1, transcript RPCs=%d, CAS writes=%d", reads, puts)
}

func TestRelayCASLaterSettlementUsesValues(t *testing.T) {
	st := newCASTestStore()
	s, _ := newQuietServiceOn(t, st)
	msg := relayMsg{From: "source", Tool: "conversation_send", Text: "quiet report", At: time.Now(), QueuedAt: time.Now(), Quote: &relayRequest{}}
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	failSupervisionIf(t, !s.relayLocked(t.Context()), "load relay")
	s.relays.st.Later = map[string][]relayMsg{"conv1": {msg}}
	requireSupervisionOK(t, s.saveRelayLocked())
	// A look-by notice may be saved while the carried copy is in flight. It does not create a new kept message.
	s.relays.st.Later["conv1"][0].LookByTold = true
	requireSupervisionOK(t, s.saveRelayLocked())
	changed, _ := s.settleRelayLaterLocked("conv1", "", []relayMsg{msg})
	failSupervisionIf(t, !changed, "CAS-cloned quiet message did not settle")
	var durable relayState
	_, _ = st.Setting(t.Context(), relayKey, &durable)
	failSupervisionIf(t, len(durable.Later["conv1"]) != 0, "settled quiet message retained after reload")
}
