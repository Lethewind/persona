//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// conv2RelayHub is a service whose second assistant conversation conv2 sits idle beside conv1 with every supervision
// timing an hour away: the store, the service, its hub, a context and conv2's session.
func conv2RelayHub(t *testing.T) (*memStore, *Service, *fakeHub, context.Context, proto.Session) {
	store := &memStore{}
	s, f := newQuietServiceOn(t, store)
	t.Cleanup(func() { stopRelayTimer(s, "conv2") })
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	conv2 := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, conv2)
	return store, s, f, context.Background(), conv2
}

func directSupervisionTask(t *testing.T, s *Service, f *fakeHub, supervisor, title string) (Todo, superviseSignal) {
	t.Helper()
	ctx := context.Background()
	f.mu.Lock()
	f.known[supervisor] = true
	f.mu.Unlock()
	// These fixtures exercise push-held supervisor delivery, not ordinary side-conversation notification policy.
	setSettings(t, s, func(v *Settings) { v.Leaders = appendOnce(v.Leaders, supervisor) })
	task, err := s.createTodo(ctx, title, "Verify direct supervision transcript confirmation", supervisor, "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, task.ID, supervisor, []string{"Verified"}, 0)
	if _, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
		v.SupervisorSource = "plan"
		v.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	g := superviseSignal{
		Todo: task.ID, Kind: sigReview, Key: "review-" + task.ID, Detail: "Needs supervisor review",
		To: supervisor, At: time.Now().UTC(),
	}
	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		pending[g.id()] = g
	})
	return task, g
}

func TestDirectSupervisionSendConfirmsMatchingTranscriptItemWithoutDuplicate(t *testing.T) {
	_, s, f, ctx, _ := conv2RelayHub(t)
	_, g := directSupervisionTask(t, s, f, "conv2", "Confirmed direct supervision")
	tries := relayTries(f, "conv2")

	now := time.Now()
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", now, time.Time{}), "confirmed direct supervision digest was not accepted")
	f.mu.Lock()
	reads := f.itemReads
	f.mu.Unlock()
	failSupervisionIf(t, reads == 0, "direct supervision send succeeded without checking the destination transcript")
	directIDs := triesOf(f, tries)
	failSupervisionIf(t, len(directIDs) != 1 || directIDs[0] == "", "direct sends = %q, want one send with once_id", directIDs)
	checkSupervisionQueue(t, s, "conv2", 0)
	failSupervisionIf(t, !s.supervising("conv2"), "confirmed direct supervision did not keep pushes held")
	pending := storedSupervisePending(t, s)
	failSupervisionIf(t, len(pending) != 0, "confirmed direct supervision left pending outbox entries: %+v", pending)

	// Recovery sweep and a repeat within the dedup window must not duplicate the confirmed delivery.
	s.drainHeldRelays(ctx, now.Add(time.Minute))
	s.updateSupervisePending(func(pending map[string]superviseSignal) { pending[g.id()] = g })
	failSupervisionIf(t, s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", now.Add(time.Minute), now), "confirmed direct supervision repeated within dedup window")
	checkRelayTries(t, f, tries, 1)
}

func TestDirectSupervisionSendSuccessWithoutTranscriptItemQueuesAndRetriesUnderSameOnceID(t *testing.T) {
	store, s, f, ctx, conv2 := conv2RelayHub(t)
	_, g := directSupervisionTask(t, s, f, "conv2", "Unconfirmed direct supervision")
	tries := relayTries(f, "conv2")
	omitRoundItems(f, true) // RPC returns success, but no user item lands in conv2's transcript

	now := time.Now()
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", now, time.Time{}), "unconfirmed direct supervision was neither delivered nor queued")
	stopRelayTimer(s, "conv2")

	got := triesOf(f, tries)
	failSupervisionIf(t, len(got) != 1 || got[0] == "", "initial sends = %q, want one send with once_id", got)
	failSupervisionIf(t, s.supervising("conv2"), "unconfirmed direct supervision kept pushes held")
	msg := savedRelay(t, store, "conv2")
	failSupervisionIf(t, msg.OnceID != got[0] || msg.TriedAt.IsZero() || msg.DoubtedAt.IsZero() || msg.Looks != 1 || msg.LookAfter.IsZero(), "persisted unconfirmed relay = %+v, want once_id=%q and attempt state", msg, got[0])

	// Second check still sees no item: stays queued without resending yet.
	recheckSupervisionRelay(t, s, conv2, 1)
	failSupervisionIf(t, len(triesOf(f, tries)) != 1 || s.queuedFor("conv2") != 1, "retried before bounded look budget expired: tries=%q queued=%d", triesOf(f, tries), s.queuedFor("conv2"))

	// Third check sees no item and retries under the same once_id; if the retry RPC also lacks a transcript item,
	// it stays queued instead of dropping delivery.
	recheckSupervisionRelay(t, s, conv2, 2)
	got = triesOf(f, tries)
	failSupervisionIf(t, len(got) != 2 || got[0] != got[1], "retry tries = %q, want same once_id %q twice", got, got[0])
	failSupervisionIf(t, s.queuedFor("conv2") != 1, "unconfirmed queued retry left queue: queued=%d", s.queuedFor("conv2"))

	// Once the runtime writes the user item on the next retry, confirmation completes delivery without another copy.
	recheckSupervisionRelay(t, s, conv2, 1)
	omitRoundItems(f, false)
	recheckSupervisionRelay(t, s, conv2, 2)
	got = triesOf(f, tries)
	failSupervisionIf(t, len(got) != 3 || got[0] != got[2] || s.queuedFor("conv2") != 0, "final confirmed retry: tries=%q queued=%d", got, s.queuedFor("conv2"))
	failSupervisionIf(t, !s.supervising("conv2"), "confirmed retry did not hold pushes")
}

func TestDirectSpecialDigestUnconfirmedStaysQueued(t *testing.T) {
	t.Run("pr_conflict_late_transcript_settles_without_duplicate", func(t *testing.T) {
		store := &memStore{}
		s, f, task := newPRConflictTask(t, store)
		t.Cleanup(func() { stopRelayTimer(s, "conv1") })
		ctx := context.Background()
		idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		requireSupervisionOK(t, s.applyPRStatus(ctx, task, TodoPRStatus{
			URL: task.PRURL, State: "open", HeadOID: "head-direct-unconfirmed-late", Conflicts: true, CheckedAt: time.Now(),
		}))
		g, ok := pendingPRConflict(s, task.ID)
		failSupervisionIf(t, !ok, "no pending PR conflict signal")
		tries := relayTries(f, "conv1")
		var sentText string
		f.mu.Lock()
		prevSend := f.onAssistantSend
		f.onAssistantSend = func(f *fakeHub, p map[string]any) {
			if prevSend != nil {
				prevSend(f, p)
			}
			sentText, _ = p["text"].(string)
		}
		f.omitSentItems = true
		f.mu.Unlock()

		failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{g}, "", time.Now(), time.Time{}), "unconfirmed special digest was not retained in durable queue")
		waitForTodoRelayDrain(t, s)
		stopRelayTimer(s, "conv1")

		queued := queuedRelays(s, "conv1")
		failSupervisionIf(t, len(queued) != 1, "unconfirmed special digest did not retain its attempt: %+v", queued)
		got := triesOf(f, tries)
		msg := savedRelay(t, store, "conv1")
		failSupervisionIf(t, len(got) != 1 || msg.OnceID != got[0] || msg.TriedAt.IsZero() || msg.DoubtedAt.IsZero() || msg.Looks != 1 || msg.LookAfter.IsZero() || msg.Text == "" || !strings.Contains(sentText, msg.Text) || relayWords(msg.Text) != relayWords(sentText), "persisted special digest = %+v, tries=%q, sentText=%q", msg, got, sentText)

		// Late transcript write settles the retained attempt without sending a second copy under a new identity.
		f.mu.Lock()
		f.items = append(f.items, proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: sentText, TS: time.Now()})
		f.omitSentItems = false
		f.mu.Unlock()
		recheckSupervisionRelay(t, s, idle, 1)
		failSupervisionIf(t, len(triesOf(f, tries)) != 1 || s.queuedFor("conv1") != 0, "late transcript item did not settle without duplicate: tries=%q queued=%d", triesOf(f, tries), s.queuedFor("conv1"))
	})

	t.Run("decision_reply_unconfirmed_retries_under_same_once_id", func(t *testing.T) {
		s, f, todo := decisionAgentReplyService(t)
		t.Cleanup(func() { stopRelayTimer(s, "conv1") })
		g := pendingDecisionReply(t, s, todo)
		idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		f.setSessions("server", idle)
		tries := relayTries(f, "conv1")
		omitRoundItems(f, true)

		dispatchSupervisionNow(t, s, g)
		stopRelayTimer(s, "conv1")

		queued := queuedRelays(s, "conv1")
		failSupervisionIf(t, len(queued) != 1, "unconfirmed special digest did not retain its attempt: %+v", queued)
		got := triesOf(f, tries)
		failSupervisionIf(t, len(got) != 1 || queued[0].OnceID != got[0] || queued[0].TriedAt.IsZero() || queued[0].DoubtedAt.IsZero() || queued[0].Interject, "retained decision reply = %+v, tries=%q", queued[0], got)

		// Second look still misses without resending early.
		recheckSupervisionRelay(t, s, idle, 1)
		failSupervisionIf(t, len(triesOf(f, tries)) != 1 || s.queuedFor("conv1") != 1, "decision reply retried early: tries=%q queued=%d", triesOf(f, tries), s.queuedFor("conv1"))

		// Final look retries under the exact same once_id and confirms once the transcript write succeeds.
		omitRoundItems(f, false)
		recheckSupervisionRelay(t, s, idle, 2)
		got = triesOf(f, tries)
		failSupervisionIf(t, len(got) != 2 || got[0] != got[1] || s.queuedFor("conv1") != 0, "decision reply retry after look budget: tries=%q queued=%d", got, s.queuedFor("conv1"))
	})

	t.Run("untried_special_digest_still_restores_for_revalidation", func(t *testing.T) {
		store := &memStore{}
		s, f, task := newPRConflictTask(t, store)
		ctx := context.Background()
		f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
		requireSupervisionOK(t, s.applyPRStatus(ctx, task, TodoPRStatus{
			URL: task.PRURL, State: "open", HeadOID: "head-untried-reval", Conflicts: true, CheckedAt: time.Now(),
		}))
		g, ok := pendingPRConflict(s, task.ID)
		failSupervisionIf(t, !ok, "no pending PR conflict signal")
		now := time.Now()
		failSupervisionIf(t, s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{g}, "", now, time.Time{}), "untried special digest should stay pending for revalidation, not queue")
		checkSupervisionQueue(t, s, "conv1", 0)
		// Held, not due again at once, until the busy recipient is listed out of its turn.
		for _, status := range []string{proto.StatusWorking, proto.StatusIdle} {
			s.drainRelays("server", []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: status}})
			g, pending := pendingPRConflict(s, task.ID)
			wait, _ := digestWait(now, time.Time{}, []superviseSignal{g}, superviseTimings{})
			failSupervisionIf(t, !pending || (wait < supervisequeue.HoldMin) != (status == proto.StatusIdle), "recipient %s: pending=%v, due in %s", status, pending, wait)
		}
		var history map[string]superviseFingerprint
		_, readErr := store.Setting(ctx, superviseDedupKey, &history)
		requireSupervisionOK(t, readErr)
		failSupervisionIf(t, len(history) != 0, "untried special digest retained dedup reservation: %+v", history)
	})
}

func TestDirectDecisionReplyUnresolvedLegacyRelayBlocksInterjection(t *testing.T) {
	for _, tc := range []struct {
		name         string
		durableDoubt bool
		withdrawn    bool
	}{
		{name: "durable_doubt", durableDoubt: true},
		{name: "withdrawn", withdrawn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := decisionAgentReplyService(t)
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })
			s.stopSuperviseTimers() // Both dispatches are explicit. A timer would race the second gather window change.
			g := pendingDecisionReply(t, s, todo)
			setSupervisorWorking(f)
			head := relayMsg{
				From: superviseTool, FromTitle: "督办", Tool: superviseTool,
				Text: "older unresolved supervision", At: time.Now().Add(-time.Minute).UTC(),
				Withdrawn: tc.withdrawn,
			}
			if tc.durableDoubt {
				head.DoubtedAt = time.Now().Add(-30 * time.Second).UTC()
			}
			failSupervisionIf(t, s.queueRelay("conv1", head) != 1, "failed to queue unresolved legacy supervision relay")

			before := f.sent()
			dispatchSupervisionNow(t, s, g)
			beforeDrain := f.sent() - before
			failSupervisionIf(t, beforeDrain != 0, "decision interjection bypassed the unresolved relay with %d direct send(s)", beforeDrain)
			failSupervisionIf(t, !strings.Contains(strings.Join(pendingKinds(s, todo.ID), ","), sigDecisionReply), "blocked decision reply did not remain pending: %v", pendingKinds(s, todo.ID))
			blocked := askOf(s, todo.ID)
			failSupervisionIf(t, blocked == nil || blocked.AgentReply == nil || !blocked.AgentReply.ToldAt.IsZero(), "blocked decision reply was marked told: %+v", blocked)
			remaining := queuedRelays(s, "conv1")
			failSupervisionIf(t, len(remaining) != 1 || remaining[0].Text != head.Text, "unresolved legacy relay was disturbed: %+v", remaining)

			// Once the unresolved legacy relay is confirmed in the transcript and reconciled, the pending decision reply can send.
			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			f.setItems(append(f.items, proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: head.Text, TS: time.Now()})...)
			f.setSessions("server", idle)
			drainRelayTest(t, s, idle)
			stopRelayTimer(s, "conv1")
			checkSupervisionQueue(t, s, "conv1", 0)

			dispatchSupervisionNow(t, s, g)
			afterDrain := f.sent() - before
			failSupervisionIf(t, afterDrain != 1, "decision reply sends after legacy relay reconciliation = %d, want 1", afterDrain)
			reconciled := askOf(s, todo.ID)
			failSupervisionIf(t, reconciled == nil || reconciled.AgentReply == nil || reconciled.AgentReply.ToldAt.IsZero(), "reconciled decision reply was not marked told: %+v", reconciled)
		})
	}
}

func TestDirectSupervisionSendRestartRecoversThroughDurableQueue(t *testing.T) {
	for _, landedLate := range []bool{false, true} {
		name := "absent_item_resends_under_same_once_id"
		if landedLate {
			name = "late_item_settles_without_duplicate"
		}
		t.Run(name, func(t *testing.T) {
			store, s, f, ctx, conv2 := conv2RelayHub(t)
			_, g1 := directSupervisionTask(t, s, f, "conv2", "First restarted task")
			_, g2 := directSupervisionTask(t, s, f, "conv2", "Second restarted task")
			firstTries := relayTries(f, "conv2")
			omitRoundItems(f, true)

			now := time.Now()
			failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g1, g2}, "", now, time.Time{}), "initial direct supervision was not persisted for recovery")
			stopRelayTimer(s, "conv2")
			initialIDs := triesOf(f, firstTries)
			failSupervisionIf(t, len(initialIDs) != 1 || initialIDs[0] == "", "initial sends = %q, want one send", initialIDs)
			persisted := savedRelay(t, store, "conv2")
			failSupervisionIf(t, persisted.OnceID != initialIDs[0] || persisted.TriedAt.IsZero(), "persisted relay = %+v", persisted)

			// Simulate a hub restart 53 seconds later with no in-memory timers or doubt cache.
			const restartDelay = 53 * time.Second
			persisted.TriedAt = persisted.TriedAt.Add(-restartDelay)
			persisted.DoubtedAt = persisted.DoubtedAt.Add(-restartDelay)
			persisted.LookAfter = persisted.LookAfter.Add(-restartDelay)
			var savedState relayState
			ok, readErr := store.Setting(ctx, relayKey, &savedState)
			failSupervisionIf(t, !ok || readErr != nil || len(savedState.Queue["conv2"]) != 1, "load relay state before restart: ok=%v err=%v state=%+v", ok, readErr, savedState)
			savedState.Queue["conv2"][0] = persisted
			requireSupervisionOK(t, store.PutSetting(ctx, relayKey, savedState))

			restarted, node := newQuietServiceOn(t, store)
			// newQuietServiceOn seeds fresh settings; restore the held supervisor identity along with the ledger.
			setSettings(t, restarted, func(v *Settings) { v.Leaders = appendOnce(v.Leaders, "conv2") })
			t.Cleanup(func() { stopRelayTimer(restarted, "conv2") })
			restarted.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			// memStore persists settings (assistant.relay, assistant.supervision_dedup) only; restore the open tasks as Postgres would.
			restoreSupervisionLedger(s, restarted)
			node.mu.Lock()
			node.known["conv2"] = true
			if landedLate {
				node.items = []proto.Item{{Role: "user", Kind: proto.KindText, Text: persisted.Text, TS: persisted.TriedAt.Add(time.Second)}}
			}
			node.mu.Unlock()
			node.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				conv2,
			)
			restartTries := relayTries(node, "conv2")

			restarted.drainHeldRelays(ctx, time.Now())
			waitFor(t, "post-restart reconciliation pass", func() bool {
				if landedLate {
					return restarted.queuedFor("conv2") == 0 && !drainingNow(restarted, "conv2")
				}
				restarted.relays.mu.Lock()
				defer restarted.relays.mu.Unlock()
				q := restarted.relays.st.Queue["conv2"]
				return len(q) == 1 && q[0].Looks == 2 && !restarted.relays.sending.Sending("conv2")
			})
			stopRelayTimer(restarted, "conv2")

			if landedLate {
				landedIDs := triesOf(node, restartTries)
				failSupervisionIf(t, len(landedIDs) != 0 || restarted.queuedFor("conv2") != 0, "late transcript item was resent or left queued: tries=%q queued=%d", landedIDs, restarted.queuedFor("conv2"))
				return
			}

			// Look 2 found no item and kept the relay queued without resending early.
			pendingIDs := triesOf(node, restartTries)
			failSupervisionIf(t, len(pendingIDs) != 0 || restarted.queuedFor("conv2") != 1, "after second check: tries=%q queued=%d", pendingIDs, restarted.queuedFor("conv2"))

			// Look 3 reaches relayLookLimit and resends both signals under the exact same once_id.
			advanceRelayLook(t, restarted, "conv2", 2)
			restarted.drainHeldRelays(ctx, time.Now())
			waitFor(t, "post-restart resend confirmed", func() bool { return restarted.queuedFor("conv2") == 0 && !drainingNow(restarted, "conv2") })
			stopRelayTimer(restarted, "conv2")

			got := triesOf(node, restartTries)
			failSupervisionIf(t, len(got) != 1 || got[0] != initialIDs[0], "post-restart resend ids = %q, want [%q]", got, initialIDs[0])
			sent := strings.Join(node.noticesTo("conv2"), "\n")
			failSupervisionIf(t, !strings.Contains(sent, "First restarted task") || !strings.Contains(sent, "Second restarted task"), "resent digest missing signals: %q", sent)
		})
	}
}

func TestDirectSupervisionSendUnreadableTranscriptPreservesStateForRetry(t *testing.T) {
	for _, itemLanded := range []bool{true, false} {
		name := "unreadable_then_missing_retries"
		if itemLanded {
			name = "unreadable_then_present_settles_without_duplicate"
		}
		t.Run(name, func(t *testing.T) {
			store, s, f, ctx, conv2 := conv2RelayHub(t)
			_, g := directSupervisionTask(t, s, f, "conv2", "Unreadable transcript task")
			tries := relayTries(f, "conv2")
			f.mu.Lock()
			if itemLanded {
				f.itemsFail = 1
			} else {
				f.itemsFail = relayLookLimit
				f.omitSentItems = true
			}
			f.mu.Unlock()

			failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "unreadable transcript did not preserve delivery state")
			stopRelayTimer(s, "conv2")
			msg := savedRelay(t, store, "conv2")
			initial := triesOf(f, tries)
			failSupervisionIf(t, len(initial) != 1 || msg.OnceID != initial[0] || msg.TriedAt.IsZero() || msg.Looks != 0 || msg.ReadFailures != 1, "state after unreadable transcript: tries=%q relay=%+v", initial, msg)

			if itemLanded {
				// Transcript becomes readable on Look 2 and confirms the original send with zero resends.
				recheckSupervisionRelay(t, s, conv2, 0)
				confirmedIDs := triesOf(f, tries)
				failSupervisionIf(t, len(confirmedIDs) != 1 || s.queuedFor("conv2") != 0, "readable transcript did not settle without duplicate: tries=%q queued=%d", confirmedIDs, s.queuedFor("conv2"))
				return
			}

			// Two more failed reads, then two complete misses. None permits a retry.
			for _, misses := range []int{0, 0, 0, 1} {
				recheckSupervisionRelay(t, s, conv2, misses)
				failSupervisionIf(t, len(triesOf(f, tries)) != 1 || s.queuedFor("conv2") != 1, "retried or retired without three complete misses")
			}
			omitRoundItems(f, false)
			recheckSupervisionRelay(t, s, conv2, 2)
			retryIDs := triesOf(f, tries)
			failSupervisionIf(t, len(retryIDs) != 2 || retryIDs[0] != retryIDs[1] || s.queuedFor("conv2") != 0, "bounded unreadable fallback: tries=%q queued=%d", retryIDs, s.queuedFor("conv2"))
		})
	}
}

func TestDirectSupervisionConfirmationPreservesNonSupervisionAndRefusalBehavior(t *testing.T) {
	t.Run("ordinary_conversation_relay_unchanged", func(t *testing.T) {
		s, f := newQuietService(t)
		f.mu.Lock()
		f.known["conv2"] = true
		f.mu.Unlock()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		msg := relayMsg{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "ordinary relay", At: time.Now().UTC()}
		sendErr := s.tryDirectRelay(t.Context(), "server", "conv1", &msg)
		failSupervisionIf(t, sendErr != nil, "ordinary direct relay failed: %v", sendErr)
		f.mu.Lock()
		reads := f.itemReads
		f.mu.Unlock()
		failSupervisionIf(t, reads != 0 || !msg.TriedAt.IsZero(), "ordinary conversation relay checked transcript or set TriedAt: reads=%d msg=%+v", reads, msg)
	})

	t.Run("direct_supervision_refusal_unchanged", func(t *testing.T) {
		store := &memStore{}
		s, f := newQuietServiceOn(t, store)
		s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		_, g := directSupervisionTask(t, s, f, "conv2", "Refused supervision task")
		f.mu.Lock()
		f.failAssistant = &rpc.Error{Code: assistantwire.CodeSupervisionRuntime, Message: "unsupported runtime"}
		f.mu.Unlock()

		failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "refused direct supervision was not retired")
		f.mu.Lock()
		reads := f.itemReads
		pushes := len(f.pushes)
		f.mu.Unlock()
		failSupervisionIf(t, reads != 0 || s.queuedFor("conv2") != 0 || pushes != 1, "refused direct supervision: reads=%d queued=%d pushes=%d", reads, s.queuedFor("conv2"), pushes)
	})
}

func recheckSupervisionRelay(t *testing.T, s *Service, row proto.Session, looks int) {
	t.Helper()
	advanceRelayLook(t, s, row.SessionID, looks)
	drainRelayTest(t, s, row)
	stopRelayTimer(s, row.SessionID)
}

func checkSupervisionQueue(t *testing.T, s *Service, to string, want int) {
	t.Helper()
	got := s.queuedFor(to)
	failSupervisionIf(t, got != want, "queued for %s = %d, want %d", to, got, want)
}

func checkRelayTries(t *testing.T, f *fakeHub, tries *[]string, want int) {
	t.Helper()
	got := triesOf(f, tries)
	failSupervisionIf(t, len(got) != want, "tries = %q, want %d", got, want)
}

func checkNoRelayRefusal(t *testing.T, s *Service) {
	t.Helper()
	counts := cardsToday(t, s)[cardRelayRefusal]
	failSupervisionIf(t, counts.N != 0, "unexpected relay refusals: %+v", counts)
}
