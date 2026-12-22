//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Fail just the first send. A retry must reuse the same delivery identity.
func idleRelayRetryFixture(t *testing.T, first error) (*Service, *fakeHub, *atomic.Int32) {
	t.Helper()
	gap := relayRetryGap
	relayRetryGap = 25 * time.Millisecond
	t.Cleanup(func() { relayRetryGap = gap })
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	var attempts atomic.Int32
	var once string
	f.mu.Lock()
	f.known["conv2"] = true
	f.onAssistantSend = func(fh *fakeHub, p map[string]any) {
		if p["session_id"] != "conv1" {
			return
		}
		fh.failAssistant = nil
		if attempts.Add(1) == 1 {
			once, _ = p["once_id"].(string)
			fh.failAssistant = first
		} else if once == "" || p["once_id"] != once {
			t.Error("retry changed the relay identity")
		}
	}
	f.mu.Unlock()
	return s, f, &attempts
}

func TestConversationSendRetryableDrainFailureSchedulesRetryOnIdleConversation(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"role change busy", &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy"}},
		{"runtime away", &rpc.Error{Code: "runtime_away", Message: "runtime away"}},
		{"transient node error", &rpc.Error{Message: "launcher did not start"}},
		{"writer busy", &rpc.Error{Code: assistantwire.CodeCodexWriterBusy, Data: json.RawMessage(`{"delivered":"none"}`)}},
		{"startup failed", &rpc.Error{Code: assistantwire.CodeAssistantStartFailed, Data: json.RawMessage(`{"delivered":"none"}`)}},
		{"legacy writer", callerror.WithStartupDelivery(&rpc.Error{Message: "codex: thread example already has an active writer (-32600)"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, attempts := idleRelayRetryFixture(t, tc.err)
			s.userSpoke("conv1", "owner")
			s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "retry on idle", At: time.Now().UTC()})
			// Only the failed owner input wakes the relay. No further session list arrives.
			s.logicalHistory().LogicalInputFailed(t.Context(), &memConvSwitchTerminalStore{}, "server", "conv1", "owner")
			waitFor(t, "retry timer delivers queued conversation_send on idle conversation", func() bool {
				return attempts.Load() == 2 && f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0 && drainFinished(s, "conv1")
			})
			if shown, ok := s.queuedRelays(); !ok || len(shown["conv1"]) != 0 {
				t.Fatalf("queuedRelays after recovery = %v (ok=%v), want empty", shown["conv1"], ok)
			}
		})
	}
}

func TestDirectConversationSendRetriesStartupRefusal(t *testing.T) {
	s, f, attempts := idleRelayRetryFixture(t, &rpc.Error{Code: assistantwire.CodeCodexWriterBusy, Data: json.RawMessage(`{"delivered":"none"}`)})
	if _, err := s.toolConversationSend(t.Context(), "conv2", json.RawMessage(`{"id":"conv1","text":"Try once more"}`)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "direct relay retries exactly once", func() bool {
		return attempts.Load() == 2 && f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0 && drainFinished(s, "conv1")
	})
}

func TestExpiredReceiptAllowsDirectAndQueuedConversationSend(t *testing.T) {
	s, f := newQuietService(t)
	stopHolds(t, s)
	ctx := t.Context()
	f.known["conv2"] = true
	failed := []proto.UndeliveredMessage{{ID: "old", Text: "Original input", State: proto.UndeliveredFailed, Reason: proto.UndeliveredReceiptExpired}}
	row := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Undelivered: &failed}
	row.State = logicalDeliveryState(row)
	if row.State != proto.StateIdle {
		t.Fatalf("expired receipt changed idle state to %s", row.State)
	}
	f.setSessions("server", row, proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	if _, err := s.toolConversationSend(ctx, "conv2", json.RawMessage(`{"id":"conv1","text":"New request"}`)); err != nil {
		t.Fatal(err)
	}
	if f.sentTo("conv1") != 1 || s.queuedFor("conv1") != 0 {
		t.Fatal("idle recipient did not receive the relay immediately")
	}
	st := &memConvSwitchTerminalStore{}
	s.userSpoke("conv1", "newer")
	s.queueRelay("conv1", relayMsg{From: "conv2", Tool: "conversation_send", Text: "Next request", At: time.Now().UTC()})
	s.logicalHistory().LogicalInputFailed(ctx, st, "server", "conv1", "old")
	if !drainFinished(s, "conv1") || s.queuedFor("conv1") != 1 {
		t.Fatal("an old failure released a newer owner turn")
	}
	s.logicalHistory().LogicalInputFailed(ctx, st, "server", "conv1", "newer")
	waitFor(t, "relay drains without a turn-end event", func() bool {
		return f.sentTo("conv1") == 2 && s.queuedFor("conv1") == 0 && drainFinished(s, "conv1")
	})
}

// The periodic held-relay sweeper must recover ordinary queued messages (such as conversation_send) stranded on an idle
// conversation with no active owner presence, due time, doubt mark, or in-memory retry timer (for example after a hub
// restart, missed SessionsChanged, or a delivery failure after owner-presence cleanup).
func TestDrainHeldRelaysRecoversIdleConversationQueuedMessages(t *testing.T) {
	for _, tc := range []struct{ name, machine, text string }{
		{"default machine", "server", "stranded on idle"},
		{"main conversation on routed machine", "laptop", "routed main message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			if tc.machine != "server" {
				f.mu.Lock()
				f.hello.Assistant.Machines = []string{"server", tc.machine}
				f.mu.Unlock()
				setSettings(t, s, func(v *Settings) {
					v.MachineID, v.MainMachineID, v.Main = "server", tc.machine, "conv1"
				})
				f.setSessions("server")
			}
			f.setSessions(tc.machine, proto.Session{SessionID: "conv1", MachineID: tc.machine, Assistant: true, Status: proto.StatusIdle})
			queueStrandedRelay(t, s, "Research", tc.text)
			checkStrandedRelay(t, s, f, time.Now())
		})
	}
}

func queueStrandedRelay(t *testing.T, s *Service, title, text string) {
	t.Helper()
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: title, Tool: "conversation_send", Text: text, At: time.Now().UTC()})
	stopRelayTimer(s, "conv1")
}

func checkStrandedRelay(t *testing.T, s *Service, f *fakeHub, now time.Time) {
	t.Helper()
	s.drainHeldRelays(t.Context(), now)
	waitFor(t, "stranded relay delivered exactly once and queue drained", func() bool {
		return f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0 && !drainingNow(s, "conv1")
	})
}

// If the target conversation finishes its turn between toolConversationSend's initial status read and queueRelay, the
// post-enqueue recheck must drain immediately instead of leaving the message stranded on an already-idle conversation.
func TestConversationSendTurningIdleDuringEnqueueDrainsImmediately(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	f.mu.Lock()
	f.known["conv2"] = true
	f.mu.Unlock()
	f.listSession("server", "conv2") // selfSpace needs the caller in the hub session cache, not only the node list (#37646)

	var listCalls atomic.Int32
	f.answerNode(DeviceSessionsList, func(_ string, _ json.RawMessage) (any, error) {
		n := listCalls.Add(1)
		status := proto.StatusIdle
		if n == 1 {
			// First read (ownSpaceConversation) sees conv1 still working; subsequent reads see conv1 already idle.
			status = proto.StatusWorking
		}
		return map[string]any{"sessions": []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: status},
			{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
		}}, nil
	})

	args, _ := json.Marshal(map[string]any{"id": "conv1", "text": "race with turn end"})
	if _, err := s.toolConversationSend(context.Background(), "conv2", args); err != nil {
		t.Fatalf("toolConversationSend: %v", err)
	}

	waitFor(t, "post-enqueue drain delivers when target became idle mid-call", func() bool {
		return f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0 && !drainingNow(s, "conv1")
	})
}

// When a turn starts and finishes while b.draining[id] is still active for the preceding message, the next queued
// message must drain immediately once the in-flight drain finishes rather than waiting forever for another list edge.
func TestFastTurnEndingDuringDrainDrainsNextQueuedMessage(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })

	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	working := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
	done := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusDone}
	f.setSessions("server", idle)

	at := time.Now().UTC()
	s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Research", Tool: "conversation_send", Text: "first", At: at})
	s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Research", Tool: "conversation_send", Text: "second", At: at.Add(time.Second)})

	f.mu.Lock()
	f.beforeAssistantSend = func() {
		// Simulate a fast turn whose Working -> Done session updates arrive before assistant.send returns.
		f.setSessions("server", working)
		s.drainRelays("server", []proto.Session{working})
		f.setSessions("server", done)
		s.drainRelays("server", []proto.Session{done})
	}
	f.mu.Unlock()

	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "second queued message drains after fast turn ended during first drain", func() bool {
		return f.sentTo("conv1") == 2 && s.queuedFor("conv1") == 0 && !drainingNow(s, "conv1")
	})
}

// relayOrQueue must schedule a retry timer when a direct send fails transiently and queues the message on an idle
// conversation.
func TestRelayOrQueueDirectFailureSchedulesRetryOnIdleConversation(t *testing.T) {
	s, f, attempts := idleRelayRetryFixture(t, &rpc.Error{Code: "runtime_away", Message: "runtime away"})
	s.relayOrQueue(t.Context(), "conv1", relayMsg{From: "conv2", FromTitle: "Spawned", Tool: spawnNoticeTool, Text: "spawned notice", At: time.Now().UTC()})

	waitFor(t, "relayOrQueue retries failed direct send on idle conversation", func() bool {
		return attempts.Load() >= 2 && f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0 && !drainingNow(s, "conv1")
	})
}

// If an assistant process exits or is stopped (StatusOffline) after the owner's turn started working, the owner-turn
// gate must release instead of holding queued messages for ownerTurnMax.
func TestOwnerTurnGateReleasesWhenConversationGoesOffline(t *testing.T) {
	ownerTurnTimes(t, time.Hour, time.Hour)
	presenceTimes(t, 0, time.Hour)

	b := relayBook{}
	bindRelayTimings(t, &b)
	now := time.Now().UTC()
	b.ownerSpokeLocked("conv1", now)
	b.ownerRoundsSeenLocked([]proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}}, now.Add(time.Second))
	if _, ok := b.ownerTurns["conv1"]; !ok {
		t.Fatal("owner turn gate dropped while working")
	}
	b.ownerRoundsSeenLocked([]proto.Session{{SessionID: "conv1", Status: proto.StatusOffline}}, now.Add(2*time.Second))
	if _, ok := b.ownerTurns["conv1"]; ok {
		t.Fatal("owner turn gate stayed armed after working conversation went offline")
	}
}

// If a turn-end SessionsChanged event is missed while the owner-turn gate is armed (turn.working == true), the
// periodic drainHeldRelays sweep must refresh ownerRoundsSeen from the current session list, release the gate, and
// deliver queued messages once the conversation is idle.
func TestDrainHeldRelaysReleasesMissedOwnerTurnEnd(t *testing.T) {
	ownerTurnTimes(t, time.Hour, time.Hour)
	presenceTimes(t, 0, time.Hour)

	s, f := newQuietService(t)
	s.UserSpoke(t.Context(), SessionRef{MachineID: "server", SessionID: "conv1"})
	s.ownerRoundsSeen([]proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}})
	queueStrandedRelay(t, s, "Planning", "waiting on missed owner turn end")
	// The node now reports conv1 idle, but no SessionsChanged reached the hub.
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	checkStrandedRelay(t, s, f, time.Now())
}

// Ensure drainConversations refuses to drain when retractConfirmedStartUnknowns cannot read state, so drainHeldRelays
// retains Spoke and retries later.
func TestDrainHeldRelaysPreservesSpokeWhenRetractionUnavailable(t *testing.T) {
	presenceTimes(t, 0, time.Hour)
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})

	ctx := context.Background()
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	queueStrandedRelay(t, s, "Research", "wait")

	st.FailKey(taskTurnsKey, errors.New("db unavailable"))
	s.drainHeldRelays(ctx, time.Now().Add(time.Minute))
	if f.sentTo("conv1") != 0 || s.queuedFor("conv1") != 1 {
		t.Fatalf("drained despite unreadable task turns store: sent=%d queued=%d", f.sentTo("conv1"), s.queuedFor("conv1"))
	}

	st.FailKey(taskTurnsKey, nil)
	checkStrandedRelay(t, s, f, time.Now().Add(time.Minute))
}

// A live timer is not evidence that its original owner-turn deadline still applies.
// In particular, missing a turn-end event must not postpone recovery until the
// 30-minute safety timer fires. Repeated recovery passes must still protect an
// actually running owner turn and a message's own not-before deadline.
func TestDrainHeldRelaysRechecksLiveOwnerHold(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		due    time.Duration
		want   int
	}{
		{"finished owner turn", proto.StatusIdle, 0, 1},
		{"active owner turn", proto.StatusWorking, 0, 0},
		{"future rate limit", proto.StatusIdle, time.Hour, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ownerTurnTimes(t, time.Hour, time.Hour)
			presenceTimes(t, 0, time.Hour)
			s, f := newQuietService(t)
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })
			ctx := context.Background()
			s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
			s.ownerRoundsSeen([]proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}})
			msg := relayMsg{From: "conv2", Tool: "conversation_send", Text: "queued before turn ended", At: time.Now().UTC()}
			if tc.due > 0 {
				msg.Due = time.Now().Add(tc.due)
			}
			s.queueRelay("conv1", msg)
			s.drainAfter("server", "conv1", time.Hour)
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: tc.status})
			for range 3 {
				s.drainHeldRelays(ctx, time.Now())
			}
			if tc.want > 0 {
				waitFor(t, "idle queue recovers despite live owner timer", func() bool {
					return f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0 && !drainingNow(s, "conv1")
				})
			} else if got := f.sentTo("conv1"); got != 0 || s.queuedFor("conv1") != 1 {
				t.Fatalf("sent %d, queued %d; protected message must stay queued", got, s.queuedFor("conv1"))
			}
		})
	}
}

// A digest that restores a revalidation-only signal because the recipient has
// queued input must still advance that input at an observed idle boundary. No
// SessionsChanged callback or periodic sweep is supplied: repeated digests are
// the only observations, as when another supervisor pass is still busy.
func TestDigestRetriesAdvanceIdleRelaysAcrossTurns(t *testing.T) {
	for _, tc := range []struct {
		name      string
		automatic bool
		owner     bool
		quiet     bool
	}{
		{"already idle", false, false, false},
		{"continuous automatic turns", true, false, false},
		{"new owner turns", true, true, false},
		{"owner quiet window remains protected", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			presenceTimes(t, 0, time.Hour)
			if tc.quiet {
				presenceTimes(t, time.Hour, time.Hour)
			}
			s, f, task := newPRConflictTask(t, &memStore{})
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })
			ctx := context.Background()
			row := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
			f.setSessions("server", row)
			if err := s.applyPRStatus(ctx, task, TodoPRStatus{URL: task.PRURL, State: "open", HeadOID: "head-idle-relay", Conflicts: true, CheckedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			g, ok := pendingPRConflict(s, task.ID)
			if !ok {
				t.Fatal("missing revalidation-only signal")
			}
			s.queueRelay("conv1", relayMsg{From: "conv2", Tool: "conversation_send", Text: "original-conversation", At: time.Now()})
			s.queueRelay("conv1", relayMsg{From: "task", Tool: superviseTool, Text: "original-supervision", At: time.Now()})
			if err := s.deliverApprovalResult(t.Context(), approvaldurable.JournalEntry{ID: "approval-idle-relay", MachineID: "server", SessionID: "conv1", Status: "approved", Result: "original-approval"}); err != nil {
				t.Fatal(err)
			}
			// All three have already waited: newly generated automatic traffic
			// must not consume the idle boundaries ahead of the original batch.
			s.relays.mu.Lock()
			for i := range s.relays.st.Queue["conv1"] {
				s.relays.st.Queue["conv1"][i].QueuedAt = time.Now().Add(-6 * time.Minute)
			}
			s.relays.mu.Unlock()
			countOriginal := func() int {
				n := 0
				for _, text := range f.noticesTo("conv1") {
					if strings.Contains(text, "original-") {
						n++
					}
				}
				return n
			}
			for turn := 0; turn < 3 && countOriginal() < 3; turn++ {
				before := countOriginal()
				if tc.automatic {
					row.Status = proto.StatusWorking
					f.setSessions("server", row)
					if tc.owner {
						s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
						s.ownerRoundsSeen([]proto.Session{row})
						s.drainAfter("server", "conv1", time.Hour)
					}
					for range 3 {
						s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{g}, "", time.Now(), time.Time{})
					}
					if countOriginal() != before {
						t.Fatal("queued input interrupted an active turn")
					}
				}
				row.Status = proto.StatusIdle
				f.setSessions("server", row) // no SessionsChanged / ownerRoundsSeen callback
				s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{g}, "", time.Now(), time.Time{})
				if tc.quiet {
					if countOriginal() != 0 {
						t.Fatal("digest bypassed the owner quiet window")
					}
					return
				}
				waitFor(t, "digest retry to advance the idle queue", func() bool { return countOriginal() > before })
				waitFor(t, "idle relay drain to finish", func() bool { return !drainingNow(s, "conv1") })
			}
			for _, marker := range []string{"original-conversation", "original-supervision", "original-approval"} {
				if got := strings.Count(strings.Join(f.noticesTo("conv1"), "\n"), marker); got != 1 {
					t.Fatalf("%s delivered %d times, want once", marker, got)
				}
			}
		})
	}
}

func TestDelayedQueuedReceiptProtectsNewerOwnerTurn(t *testing.T) {
	s, f := newQuietService(t)
	yes := true
	c := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		Queued: []string{"still waiting"}, Capabilities: &proto.SessionCapabilities{QueueSendNow: &yes}}
	f.setSessions("server", c)
	b := &s.relays
	now := b.clock()
	b.mu.Lock()
	b.ownerSpokeLocked("conv1", now, "new")
	b.mu.Unlock()
	check := func(machine string, tried time.Time, want bool) {
		t.Helper()
		s.releaseStaleQueuedOwnerTurn(machine, "conv1", tried)
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.ownerTurns["conv1"]; ok != want {
			t.Fatalf("owner turn present = %v, want %v for receipt at %v", ok, want, tried)
		}
	}
	check("server", now.Add(-time.Second), true)
	check("unknown", now.Add(time.Second), true)
	c.Status = proto.StatusUnknown
	f.setSessions("server", c)
	check("server", now.Add(time.Second), true)
	c.Status = proto.StatusIdle
	f.setSessions("server", c)
	check("server", now.Add(time.Second), false)
}
