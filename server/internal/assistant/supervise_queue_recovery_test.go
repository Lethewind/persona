//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// When an unconfirmed supervision relay exhausts relayLookLimit and recheckQueuedDigest refuses to rewrite it because
// one of its tasks changed (tried && next.Text != msg.Text), bounded follow-up confirmation checks retire the stuck
// head and unblock later supervision signals instead of deadlocking forever across restarts. The fixture's main
// conversation is conv1 and no background supervisor is set, so the notice is kept there quietly and not pushed.
func TestUnconfirmedSupervisionTriedMismatchRetiresAndUnblocksPending(t *testing.T) {
	oldLimit := supervisionConfirmRetryLimit
	supervisionConfirmRetryLimit = 2
	t.Cleanup(func() { supervisionConfirmRetryLimit = oldLimit })

	store := &memStore{}
	s, f := newQuietServiceOn(t, store)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}

	ctx := context.Background()
	busy := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", busy)

	var tasks []Todo
	var signals []superviseSignal
	for _, title := range []string{"Finished task", "Still open task"} {
		task, err := s.createTodo(ctx, title, "verify "+title, "conv1", "")
		requireSupervisionOK(t, err)
		s.superviseTodo(ctx, task.ID, "conv1", []string{"Verified"}, 0)
		if _, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
			v.State = reviewPending
			return true
		}); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
		g := superviseSignal{Todo: task.ID, Kind: sigReview, Key: "review-" + task.ID, Detail: "Needs review", At: time.Now().UTC()}
		signals = append(signals, g)
	}
	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		for _, g := range signals {
			pending[g.id()] = g
		}
	})
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv1", signals, "", time.Now(), time.Time{}), "initial digest was not queued")

	// Simulate an unconfirmed send whose original transcript entry is no longer visible (e.g. pushed past turns:3)
	// and one of its tasks has closed since the send, so recheckQueuedDigest hits triedMismatch.
	s.relays.mu.Lock()
	head := s.relays.st.Queue["conv1"][0]
	head.TriedAt = time.Now().Add(-5 * time.Minute).UTC()
	head.DoubtedAt = head.TriedAt
	head.Looks = relayLookLimit - 1
	s.relays.st.Queue["conv1"][0] = head
	if err := s.saveRelayLocked(); err != nil {
		s.relays.mu.Unlock()
		t.Fatal(err)
	}
	s.relays.mu.Unlock()
	closeTodo(t, s, tasks[0].ID)
	f.setSessions("server", idle)

	// Pass 1: Looks transitions relayLookLimit-1 -> relayLookLimit, preserving the exact uncertain head.
	drainRelayTest(t, s, idle)
	stopRelayTimer(s, "conv1")
	if got := savedRelay(t, store, "conv1"); got.Looks != relayLookLimit || got.ConfirmFails != 0 {
		t.Fatalf("after first limit hit: got looks=%d confirm_fails=%d, want %d and 0", got.Looks, got.ConfirmFails, relayLookLimit)
	}

	// Pass 2: still unconfirmed after budget; ConfirmFails advances to 1 and persists across restart.
	advanceRelayLook(t, s, "conv1", relayLookLimit)
	drainRelayTest(t, s, idle)
	stopRelayTimer(s, "conv1")
	if got := savedRelay(t, store, "conv1"); got.ConfirmFails != 1 {
		t.Fatalf("after first post-budget miss: confirm_fails=%d, want 1", got.ConfirmFails)
	}

	// Restart manager from durable store (carrying the same task ledger since memStore stores settings only)
	// and run final check: ConfirmFails hits limit (2), retiring the stuck head.
	restarted, f2 := newQuietServiceOn(t, store)
	t.Cleanup(func() { stopRelayTimer(restarted, "conv1") })
	restarted.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	s.todos.mu.RLock()
	restarted.todos.mu.Lock()
	restarted.todos.todos = map[string]*Todo{}
	for id, td := range s.todos.todos {
		cp := copyTodoLocked(td)
		restarted.todos.todos[id] = &cp
	}
	restarted.todos.loaded = true
	restarted.todos.mu.Unlock()
	s.todos.mu.RUnlock()
	f2.setSessions("server", idle)
	advanceRelayLook(t, restarted, "conv1", relayLookLimit)
	drainRelayTest(t, restarted, idle)
	stopRelayTimer(restarted, "conv1")

	if q := restarted.queuedFor("conv1"); q != 0 {
		t.Fatalf("deadlocked supervision head remained queued after retry limit: %d", q)
	}
	failSupervisionIf(t, restarted.relayHasUnresolvedSupervision("conv1"), "unresolved supervision flag stayed true after retiring stuck head")
	assertNoSupervisionUnconfirmedPush(t, restarted.lang(ctx), f2)
	wantBody := i18n.T(restarted.lang(ctx), "assistant-conversations.supervision_delivery_unconfirmed")
	if !hasRelayFrom(restarted, "conv1", "conv1", wantBody) {
		t.Fatalf("unconfirmed notice was not kept for the main conversation: %+v", laterFor(restarted, "conv1"))
	}
	if c := cardsToday(t, restarted)[cardRelayRefusal]; c.N != 0 {
		t.Fatalf("unconfirmed supervision counted a kind-0 card: %+v", c)
	}

	// A new supervision signal for another completed task must now deliver cleanly without being blocked.
	freshTask, err := restarted.createTodo(ctx, "New completed task", "deliver after recovery", "conv1", "")
	requireSupervisionOK(t, err)
	restarted.superviseTodo(ctx, freshTask.ID, "conv1", []string{"Done"}, 0)
	freshSig := superviseSignal{Todo: freshTask.ID, Kind: sigReport, Report: upReportDone, Key: "done-" + freshTask.ID, Detail: "Task finished", At: time.Now().UTC()}
	restarted.updateSupervisePending(func(pending map[string]superviseSignal) { pending[freshSig.id()] = freshSig })
	if !restarted.deliverDigest(ctx, restarted.settings(ctx), "conv1", []superviseSignal{freshSig}, "", time.Now(), time.Time{}) {
		t.Fatal("new supervision digest failed to deliver after stuck head retired")
	}
	if sent := f2.sentTo("conv1"); sent != 1 {
		t.Fatalf("sent %d supervision message(s) after recovery, want 1", sent)
	}
}

func TestQueuedSupervisionAcceptance(t *testing.T) {
	for _, tc := range []struct {
		name             string
		working, durable bool
	}{
		{"direct durable", false, true},
		{"drained durable", true, true},
		{"legacy node", false, false},
		{"volatile hold", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, s, f, ctx, idle := conv2RelayHub(t)
			if tc.working {
				initial := idle
				initial.Status = proto.StatusWorking
				f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, initial)
			}
			_, g := directSupervisionTask(t, s, f, "conv2", "Queued supervision")
			tries := relayTries(f, "conv2")
			f.mu.Lock()
			f.omitSentItems = true
			f.assistantAnswer = func(map[string]any) map[string]any {
				reply := map[string]any{"queued": true}
				if tc.working || tc.durable {
					reply["queued_durable"] = tc.durable
				}
				return reply
			}
			f.mu.Unlock()

			failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "queued supervision acceptance failed")
			if tc.working {
				if got := triesOf(f, tries); len(got) != 0 {
					t.Fatalf("working conversation sent before its drain: %q", got)
				}
				f.setSessions("server", idle)
				drainRelayTest(t, s, idle)
			}
			stopRelayTimer(s, "conv2")
			got := triesOf(f, tries)
			failSupervisionIf(t, len(got) != 1 || got[0] == "", "accepted sends = %q, want one send with once_id", got)
			assertNoSupervisionUnconfirmedPush(t, s.lang(ctx), f)
			if tc.durable {
				failSupervisionIf(t, s.queuedFor("conv2") != 0 || len(laterFor(s, "conv1"))+len(laterFor(s, "conv2")) != 0, "durable send was not settled cleanly")
				return
			}
			msg := savedRelay(t, store, "conv2")
			failSupervisionIf(t, !msg.DeliveryQueued || msg.Looks != 0 || msg.ConfirmFails != 0 || msg.LookAfter.IsZero(), "unsafe queued wait: %+v", msg)
			for range supervisionConfirmRetryLimit + 2 {
				advanceRelayLook(t, s, "conv2", 0)
				drainRelayTest(t, s, idle)
				stopRelayTimer(s, "conv2")
				failSupervisionIf(t, s.queuedFor("conv2") != 1 || len(triesOf(f, tries)) != 1, "volatile send retired or retried prematurely")
			}
			restarted, f2 := newQuietServiceOn(t, store)
			t.Cleanup(func() { stopRelayTimer(restarted, "conv2") })
			restarted.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			f2.mu.Lock()
			f2.known["conv2"] = true
			f2.sentItems = map[string][]proto.Item{"conv2": {{Seq: 1, Role: "user", Kind: proto.KindText, Text: sentRelayText(t, f, "conv2"), TS: time.Now()}}}
			f2.mu.Unlock()
			f2.setSessions("server", idle)
			advanceRelayLook(t, restarted, "conv2", 0)
			drainRelayTest(t, restarted, idle)
			stopRelayTimer(restarted, "conv2")
			failSupervisionIf(t, restarted.queuedFor("conv2") != 0 || f2.sentTo("conv2") != 0, "expected settlement by transcript alone after restart")
			assertNoSupervisionUnconfirmedPush(t, s.lang(ctx), f, f2)
		})
	}
}

func sentRelayText(t *testing.T, f *fakeHub, to string) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.sends {
		if p["session_id"] == to {
			text, _ := p["text"].(string)
			return text
		}
	}
	t.Fatalf("no assistant.send text for %s", to)
	return ""
}

// Repeated unconfirmed retries of an unchanged supervision relay stop after supervisionConfirmRetryLimit cycles,
// retire the stuck head, and never loop indefinitely. The notice goes to the fixture's main conversation (conv1)
// and is not pushed.
func TestUnconfirmedSupervisionRetryLoopBoundsAndAlerts(t *testing.T) {
	oldLimit, oldDelays := supervisionConfirmRetryLimit, supervisionConfirmDelays
	supervisionConfirmRetryLimit, supervisionConfirmDelays = 2, nil
	t.Cleanup(func() {
		supervisionConfirmRetryLimit = oldLimit
		supervisionConfirmDelays = oldDelays
	})

	_, s, f, ctx, conv2 := conv2RelayHub(t)
	_, g := directSupervisionTask(t, s, f, "conv2", "Permanently unconfirmed supervision")
	tries := relayTries(f, "conv2")
	f.mu.Lock()
	f.omitSentItems = true // every send succeeds at RPC level but never appears in transcript
	f.mu.Unlock()

	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "initial unconfirmed supervision was not queued")
	stopRelayTimer(s, "conv2")

	// Run two retry cycles (retry #1 -> ConfirmFails=1, retry #2 -> ConfirmFails=2 == limit -> retired).
	for cycle := range supervisionConfirmRetryLimit {
		advanceRelayLook(t, s, "conv2", 1)
		drainRelayTest(t, s, conv2)
		stopRelayTimer(s, "conv2")
		advanceRelayLook(t, s, "conv2", 2)
		drainRelayTest(t, s, conv2)
		stopRelayTimer(s, "conv2")
		if cycle < supervisionConfirmRetryLimit-1 && s.queuedFor("conv2") != 1 {
			t.Fatalf("cycle %d retired early: queued=%d", cycle+1, s.queuedFor("conv2"))
		}
	}

	if q := s.queuedFor("conv2"); q != 0 {
		t.Fatalf("unconfirmed supervision stayed queued after %d failed retry cycles: queued=%d", supervisionConfirmRetryLimit, q)
	}
	got := triesOf(f, tries)
	wantTries := 1 + supervisionConfirmRetryLimit
	if len(got) != wantTries {
		t.Fatalf("send attempts = %d (%q), want %d (1 direct + %d bounded retries)", len(got), got, wantTries, supervisionConfirmRetryLimit)
	}
	assertNoSupervisionUnconfirmedPush(t, s.lang(ctx), f)
	if !hasRelayFrom(s, "conv1", "conv2", i18n.T(s.lang(ctx), "assistant-conversations.supervision_delivery_unconfirmed")) {
		t.Fatalf("unconfirmed notice was not kept for the main conversation: %+v", laterFor(s, "conv1"))
	}
	if len(laterFor(s, "conv2")) != 0 {
		t.Fatalf("notice stayed on the conversation that failed: %+v", laterFor(s, "conv2"))
	}
	if c := cardsToday(t, s)[cardRelayRefusal]; c.N != 0 {
		t.Fatalf("unconfirmed supervision counted a kind-0 card: %+v", c)
	}
}

func assertNoSupervisionUnconfirmedPush(t *testing.T, lang i18n.Lang, hubs ...*fakeHub) {
	t.Helper()
	want := i18n.T(lang, "assistant-conversations.supervision_delivery_unconfirmed")
	for _, hub := range hubs {
		for _, p := range hub.pushed() {
			failSupervisionIf(t, p.Body == want || strings.Contains(p.Body, want), "unconfirmed supervision was pushed to the owner: %+v", p)
		}
	}
}

// absorbedQueuedCommandItem is the user item a busy Claude Code conversation writes when it absorbs a
// supervision send mid-turn: three prompt blocks, no top-level user line, Item.Queued set.
func absorbedQueuedCommandItem(t *testing.T, sent string, at time.Time) proto.Item {
	t.Helper()
	blocks := []map[string]string{
		{"type": "text", "text": "<persona-context>snapshot</persona-context>"},
		{"type": "text", "text": prompts.RenderInterject(prompts.Interject{})},
		{"type": "text", "text": sent},
	}
	raw, err := json.Marshal(map[string]any{
		"type":      "attachment",
		"uuid":      "absorbed",
		"timestamp": at.UTC().Format(time.RFC3339Nano),
		"attachment": map[string]any{
			"type":        "queued_command",
			"commandMode": "prompt",
			"prompt":      blocks,
		},
	})
	requireSupervisionOK(t, err)
	var meta transcript.Meta
	items := transcript.ParseLine(1, raw, &meta)
	failSupervisionIf(t, len(items) != 1 || items[0].Role != "user" || items[0].Kind != proto.KindText || !items[0].Queued, "absorbed queued_command = %+v", items)
	if prompts.RelayMessageID(items[0].Text) == "" {
		t.Fatalf("absorbed queued_command lost its relay id: %q", items[0].Text)
	}
	return items[0]
}

// A supervision message Claude Code absorbs mid-turn as a queued_command counts as delivered. It does not spend
// another confirmation cycle, does not retire the head as unconfirmed, and does not push the owner.
func TestAbsorbedQueuedCommandSupervisionCountsAsDelivered(t *testing.T) {
	oldDelays := supervisionConfirmDelays
	supervisionConfirmDelays = nil
	t.Cleanup(func() { supervisionConfirmDelays = oldDelays })

	_, s, f, ctx, conv2 := conv2RelayHub(t)
	_, g := directSupervisionTask(t, s, f, "conv2", "Absorbed mid-turn supervision")
	tries := relayTries(f, "conv2")
	f.mu.Lock()
	f.omitSentItems = true // the RPC succeeds and writes no ordinary user line
	f.mu.Unlock()

	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "supervision send was not retained for confirmation")
	stopRelayTimer(s, "conv2")
	if q := s.queuedFor("conv2"); q != 1 {
		t.Fatalf("unconfirmed send was not kept for a later look: queued=%d", q)
	}
	if got := triesOf(f, tries); len(got) != 1 {
		t.Fatalf("sends before the absorbed item = %q, want 1", got)
	}

	// A different relay id on a queued item is not this attempt.
	f.setItems(proto.Item{
		Seq: 1, Role: "user", Kind: proto.KindText, Queued: true, TS: time.Now(),
		Text: prompts.RelayMessageText("other attempt", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-other"),
	})
	advanceRelayLook(t, s, "conv2", 1)
	drainRelayTest(t, s, conv2)
	stopRelayTimer(s, "conv2")
	if q := s.queuedFor("conv2"); q != 1 {
		t.Fatalf("a different relay id settled this attempt: queued=%d", q)
	}
	if got := triesOf(f, tries); len(got) != 1 {
		t.Fatalf("a different relay id resent the attempt: %q", got)
	}

	sent := sentRelayText(t, f, "conv2")
	f.setItems(absorbedQueuedCommandItem(t, sent, time.Now()))
	advanceRelayLook(t, s, "conv2", 2)
	drainRelayTest(t, s, conv2)
	stopRelayTimer(s, "conv2")
	if q := s.queuedFor("conv2"); q != 0 {
		t.Fatalf("absorbed queued_command left the relay queued: %d", q)
	}
	if got := triesOf(f, tries); len(got) != 1 {
		t.Fatalf("absorbed queued_command resent the attempt: %q", got)
	}
	assertNoSupervisionUnconfirmedPush(t, s.lang(ctx), f)
	if c := cardsToday(t, s)[cardRelayRefusal]; c.N != 0 {
		t.Fatalf("absorbed delivery counted a kind-0 card: %+v", c)
	}
}

// A supervision send that never appears in the transcript is retired without a kind-0 owner push. The notice is
// kept for the main conversation, or for the background supervisor when the recipient is the main conversation.
func TestUnconfirmedSupervisionHandsNoticeToAnotherConversation(t *testing.T) {
	oldLimit, oldDelays := supervisionConfirmRetryLimit, supervisionConfirmDelays
	supervisionConfirmRetryLimit, supervisionConfirmDelays = 1, nil
	t.Cleanup(func() {
		supervisionConfirmRetryLimit = oldLimit
		supervisionConfirmDelays = oldDelays
	})

	wantBody := func(s *Service) string {
		return i18n.T(s.lang(context.Background()), "assistant-conversations.supervision_delivery_unconfirmed")
	}
	exhaust := func(t *testing.T, s *Service, f *fakeHub, to string, extra ...proto.Session) {
		t.Helper()
		idle := proto.Session{SessionID: to, MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		f.setSessions("server", append([]proto.Session{idle}, extra...)...)
		advanceRelayLook(t, s, to, 1)
		drainRelayTest(t, s, idle)
		stopRelayTimer(s, to)
		advanceRelayLook(t, s, to, 2)
		drainRelayTest(t, s, idle)
		stopRelayTimer(s, to)
	}

	t.Run("side conversation to main", func(t *testing.T) {
		s, f := newQuietServiceOn(t, &memStore{})
		t.Cleanup(func() { stopRelayTimer(s, "conv2") })
		s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
		setSettings(t, s, func(v *Settings) { v.Main = "main-chat" })
		conv2 := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		f.setSessions("server", conv2)
		_, g := directSupervisionTask(t, s, f, "conv2", "Unconfirmed side supervision")
		f.mu.Lock()
		f.omitSentItems = true
		f.mu.Unlock()
		if !s.deliverDigest(context.Background(), s.settings(context.Background()), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}) {
			t.Fatal("unconfirmed supervision was not queued")
		}
		stopRelayTimer(s, "conv2")
		exhaust(t, s, f, "conv2")
		if q := s.queuedFor("conv2"); q != 0 {
			t.Fatalf("unconfirmed head stayed queued: %d", q)
		}
		assertNoSupervisionUnconfirmedPush(t, s.lang(context.Background()), f)
		if !hasRelayFrom(s, "main-chat", "conv2", wantBody(s)) {
			t.Fatalf("notice was not kept for main: %+v", laterFor(s, "main-chat"))
		}
		if c := cardsToday(t, s)[cardRelayRefusal]; c.N != 0 {
			t.Fatalf("handed notice counted a kind-0 card: %+v", c)
		}
	})

	t.Run("main conversation to background supervisor", func(t *testing.T) {
		s, f := newQuietServiceOn(t, &memStore{})
		s.noBackground = false // the switch is on: a background supervisor is available only then (#34858)
		t.Cleanup(func() { stopRelayTimer(s, "conv2") })
		s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
		setSettings(t, s, func(v *Settings) {
			v.Main = "conv2"
			v.BackgroundSupervisor = "bg-supervisor"
		})
		conv2 := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		bg := proto.Session{SessionID: "bg-supervisor", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		f.setSessions("server", conv2, bg)
		_, g := directSupervisionTask(t, s, f, "conv2", "Unconfirmed main supervision")
		f.mu.Lock()
		f.omitSentItems = true
		f.mu.Unlock()
		if !s.deliverDigest(context.Background(), s.settings(context.Background()), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}) {
			t.Fatal("unconfirmed supervision was not queued")
		}
		stopRelayTimer(s, "conv2")
		exhaust(t, s, f, "conv2", bg)
		if q := s.queuedFor("conv2"); q != 0 {
			t.Fatalf("unconfirmed head stayed queued: %d", q)
		}
		assertNoSupervisionUnconfirmedPush(t, s.lang(context.Background()), f)
		if !hasRelayFrom(s, "bg-supervisor", "conv2", wantBody(s)) {
			t.Fatalf("notice was not kept for the background supervisor: %+v", laterFor(s, "bg-supervisor"))
		}
		if len(laterFor(s, "conv2")) != 0 {
			t.Fatalf("notice stayed on the conversation that failed: %+v", laterFor(s, "conv2"))
		}
		if c := cardsToday(t, s)[cardRelayRefusal]; c.N != 0 {
			t.Fatalf("handed notice counted a kind-0 card: %+v", c)
		}
	})
}

// When direct delivery is blocked (e.g. main conversation is working), a single revalidation-only signal
// (sigPRConflict) in the pending batch must not poison ordinary signals from queueing and merging into one summary.
func TestMixedBusySupervisionQueuesOrdinaryWhileKeepingRevalidationPending(t *testing.T) {
	store := &memStore{}
	s, f, prTask := newPRConflictTask(t, store)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	ctx := context.Background()
	busy := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", busy)

	if err := s.applyPRStatus(ctx, prTask, TodoPRStatus{
		URL: prTask.PRURL, State: "open", HeadOID: "head-mixed-busy", Conflicts: true, CheckedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	prSig, ok := pendingPRConflict(s, prTask.ID)
	failSupervisionIf(t, !ok, "missing pending PR conflict signal")

	doneTask1, err := s.createTodo(ctx, "Completed task A", "ship A", "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, doneTask1.ID, "conv1", []string{"Merged"}, 0)
	doneSig1 := superviseSignal{Todo: doneTask1.ID, Kind: sigReport, Report: upReportDone, Key: "done-a", Detail: "Task A done", At: time.Now().UTC()}

	doneTask2, err := s.createTodo(ctx, "Completed task B", "ship B", "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, doneTask2.ID, "conv1", []string{"Merged"}, 0)
	doneSig2 := superviseSignal{Todo: doneTask2.ID, Kind: sigReport, Report: upReportDone, Key: "done-b", Detail: "Task B done", At: time.Now().UTC()}

	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		pending[doneSig1.id()] = doneSig1
	})

	// First mixed digest while main is working: doneSig1 must queue while prSig stays pending without dedup.
	if !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{prSig, doneSig1}, "", time.Now(), time.Time{}) {
		t.Fatal("mixed busy digest rejected ordinary signal instead of queueing it")
	}
	if q := s.queuedFor("conv1"); q != 1 {
		t.Fatalf("ordinary signal not queued behind busy main: queued=%d", q)
	}
	if _, stillPending := pendingPRConflict(s, prTask.ID); !stillPending {
		t.Fatal("PR conflict signal was dropped instead of staying pending for revalidation")
	}
	if _, ordPending := storedSupervisePending(t, s)[doneSig1.id()]; ordPending {
		t.Fatal("queued ordinary signal remained in SupervisePending")
	}

	// Second mixed digest while main is still working: doneSig2 merges into the single queued summary.
	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		pending[doneSig2.id()] = doneSig2
	})
	if !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{prSig, doneSig2}, "", time.Now(), time.Time{}) {
		t.Fatal("second mixed busy digest did not merge ordinary signal into queued summary")
	}
	q := queuedRelays(s, "conv1")
	if len(q) != 1 || !strings.Contains(q[0].Text, "Completed task A") || !strings.Contains(q[0].Text, "Completed task B") {
		t.Fatalf("want one merged summary with both completed tasks, got %+v", q)
	}
	if strings.Contains(q[0].Text, prTask.Title) {
		t.Fatalf("revalidation-only PR conflict leaked into queued summary: %q", q[0].Text)
	}

	// When main finishes its turn, the merged summary drains as one message, and prSig can still deliver afterwards.
	f.setSessions("server", idle)
	drainRelayTest(t, s, idle)
	if n := f.noticesTo("conv1"); len(n) != 1 || !strings.Contains(n[0], "Completed task A") || !strings.Contains(n[0], "Completed task B") {
		t.Fatalf("merged summary not delivered on idle gap: %q", n)
	}
	if !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{prSig}, "", time.Now(), time.Time{}) {
		t.Fatal("pending PR conflict signal failed to deliver once main became idle (dedup leaked?)")
	}
	waitForTodoRelayDrain(t, s)
	if n := f.noticesTo("conv1"); len(n) != 2 || !strings.Contains(n[1], prTask.Title) {
		t.Fatalf("PR conflict did not deliver after queue drained: %q", n)
	}
}

// Even when the owner keeps chatting continuously (refreshing ownerPresentFor on every turn), a non-decision
// supervision digest (such as completed task reports merged into one summary) is bounded by relaySupervisionMax and
// delivers in the next gap between owner turns once the active owner turn ends.
func TestBusyMainChatDeliversNonDecisionSupervisionInTurnGap(t *testing.T) {
	presenceTimes(t, time.Hour, time.Hour)
	ownerTurnTimes(t, time.Hour, time.Hour)
	oldSupMax := relaySupervisionMax
	relaySupervisionMax = 200 * time.Millisecond
	t.Cleanup(func() { relaySupervisionMax = oldSupMax })

	s, f := newQuietService(t)
	stopHolds(t, s)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	ctx := context.Background()
	session := func(status string) proto.Session {
		return proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: status}
	}
	f.setSessions("server", session(proto.StatusIdle))

	task1, err := s.createTodo(ctx, "Worker report 1", "finish 1", "conv1", "")
	requireSupervisionOK(t, err)
	task2, err := s.createTodo(ctx, "Worker report 2", "finish 2", "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, task1.ID, "conv1", []string{"Done"}, 0)
	s.superviseTodo(ctx, task2.ID, "conv1", []string{"Done"}, 0)

	// Owner starts chatting continuously; two non-decision done reports arrive and merge into one queued summary.
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	sig1 := superviseSignal{Todo: task1.ID, Kind: sigReport, Report: upReportDone, Key: "done-1", Detail: "First finished", At: time.Now().UTC()}
	sig2 := superviseSignal{Todo: task2.ID, Kind: sigReport, Report: upReportDone, Key: "done-2", Detail: "Second finished", At: time.Now().UTC()}
	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		pending[sig1.id()] = sig1
		pending[sig2.id()] = sig2
	})
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{sig1}, "", time.Now(), time.Time{}), "first done report was not queued")
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{sig2}, "", time.Now(), time.Time{}), "second done report did not merge into queued summary")
	q := queuedRelays(s, "conv1")
	if len(q) != 1 || q[0].Urgent || f.sentTo("conv1") != 0 {
		t.Fatalf("want 1 non-urgent merged supervision message queued, got %+v (sent=%d)", q, f.sentTo("conv1"))
	}

	// Age QueuedAt past relaySupervisionMax while owner's turn is still running: must still wait for the owner's turn.
	s.relays.mu.Lock()
	s.relays.st.Queue["conv1"][0].QueuedAt = time.Now().Add(-time.Second).UTC()
	s.relays.mu.Unlock()
	s.setSessions("server", []proto.Session{session(proto.StatusWorking)})
	waitFor(t, "owner turn seen working", func() bool {
		s.relays.mu.Lock()
		defer s.relays.mu.Unlock()
		return s.relays.ownerTurns["conv1"].working
	})
	if sent := f.sentTo("conv1"); sent != 0 {
		t.Fatalf("supervision interrupted active owner turn: sent=%d", sent)
	}

	// Owner's turn ends (turn gap), while ownerPresentFor (1 hour) is still active: merged summary delivers now.
	s.setSessions("server", []proto.Session{session(proto.StatusIdle)})
	waitFor(t, "merged supervision delivered in turn gap", func() bool {
		return f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0
	})
	n := f.noticesTo("conv1")
	failSupervisionIf(t, len(n) != 1 || !strings.Contains(n[0], "Worker report 1") || !strings.Contains(n[0], "Worker report 2"), "unexpected delivered summary: %q", n)

	// Verify ConfirmFails JSON omitempty compatibility for clean messages.
	raw, err := json.Marshal(relayMsg{Tool: superviseTool, Text: "clean"})
	requireSupervisionOK(t, err)
	failSupervisionIf(t, strings.Contains(string(raw), "confirm_fails"), "zero ConfirmFails should be omitted from JSON: %s", raw)
}

// A persisted DeliveryQueued supervision head whose queued acceptance aged past relayDeliveryQueuedMaxWait
// (e.g. lost across a restart or compaction) must self-heal on the very first drain after hub restart: if its
// supervision signals are already stale, it retires silently without resending, alerting, or leaving a poll timer.
func TestDeliveryQueuedExpiredRestartStaleRetiresQuietly(t *testing.T) {
	store, s, f, ctx, idle := conv2RelayHub(t)
	task, g := directSupervisionTask(t, s, f, "conv2", "Zombie queued supervision task")
	f.mu.Lock()
	f.omitSentItems = true
	f.assistantAnswer = func(map[string]any) map[string]any {
		return map[string]any{"queued": true, "delivered": "later"}
	}
	f.mu.Unlock()

	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "initial queued supervision was not persisted")
	stopRelayTimer(s, "conv2")

	// Simulate a 23-hour-old persisted DeliveryQueued head whose task has since closed before a hub restart.
	staleAt := time.Now().Add(-23 * time.Hour).UTC()
	s.relays.mu.Lock()
	head := s.relays.st.Queue["conv2"][0]
	head.TriedAt = staleAt
	head.DoubtedAt = staleAt
	head.LookAfter = time.Now().Add(-time.Second).UTC()
	head.DeliveryQueued = true
	head.Looks = 0
	head.ConfirmFails = 0
	s.relays.st.Queue["conv2"][0] = head
	if err := s.saveRelayLocked(); err != nil {
		s.relays.mu.Unlock()
		t.Fatal(err)
	}
	s.relays.mu.Unlock()
	closeTodo(t, s, task.ID)

	restarted, f2 := newQuietServiceOn(t, store)
	t.Cleanup(func() { stopRelayTimer(restarted, "conv2") })
	restarted.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	s.todos.mu.RLock()
	restarted.todos.mu.Lock()
	restarted.todos.todos = map[string]*Todo{}
	for id, td := range s.todos.todos {
		cp := copyTodoLocked(td)
		restarted.todos.todos[id] = &cp
	}
	restarted.todos.loaded = true
	restarted.todos.mu.Unlock()
	s.todos.mu.RUnlock()
	f2.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		idle,
	)

	// First drain after restart must immediately retire the stale zombie head.
	drainRelayTest(t, restarted, idle)

	if q := restarted.queuedFor("conv2"); q != 0 {
		t.Fatalf("expired stale DeliveryQueued head stayed queued after first restart drain: %d", q)
	}
	failSupervisionIf(t, restarted.relayHasUnresolvedSupervision("conv2"), "unresolved supervision flag remained true after stale zombie retired")
	if sent := f2.sentTo("conv2"); sent != 0 {
		t.Fatalf("stale zombie head resent %d time(s), want 0", sent)
	}
	assertNoSupervisionUnconfirmedPush(t, restarted.lang(ctx), f2)
	if len(laterFor(restarted, "conv1")) != 0 || len(laterFor(restarted, "conv2")) != 0 {
		t.Fatalf("stale zombie retirement unexpectedly kept unconfirmed notice: conv1=%+v conv2=%+v", laterFor(restarted, "conv1"), laterFor(restarted, "conv2"))
	}
	if c := cardsToday(t, restarted)[cardRelayRefusal]; c.N != 0 {
		t.Fatalf("stale zombie retirement counted a kind-0 card: %+v", c)
	}
	restarted.relays.mu.Lock()
	hasTimer := restarted.relays.holds["conv2"] != nil
	restarted.relays.mu.Unlock()
	failSupervisionIf(t, hasTimer, "stale zombie retirement left a relay poll timer armed")

	// Verify fresh supervision for another task delivers cleanly now that the zombie head is gone.
	freshTask, freshSig := directSupervisionTask(t, restarted, f2, "conv2", "Post-recovery fresh supervision")
	_ = freshTask
	if !restarted.deliverDigest(ctx, restarted.settings(ctx), "conv2", []superviseSignal{freshSig}, "", time.Now(), time.Time{}) {
		t.Fatal("fresh supervision failed to deliver after zombie head retired")
	}
	waitFor(t, "fresh supervision relay to drain", func() bool {
		return restarted.queuedFor("conv2") == 0 && drainFinished(restarted, "conv2")
	})
	if sent := f2.sentTo("conv2"); sent != 1 {
		t.Fatalf("post-recovery sends = %d, want 1", sent)
	}
}

// When a queued supervision item is pushed beyond relayArrived's turns:3 window by later conversation turns,
// it backs off while within relayDeliveryQueuedMaxWait without spending Looks/ConfirmFails or resending, then
// releases DeliveryQueued and retires cleanly once the wait window elapses.
func TestDeliveryQueuedPushedPastThreeTurnWindowUnsticks(t *testing.T) {
	oldDelays := supervisionConfirmDelays
	supervisionConfirmDelays = nil
	t.Cleanup(func() { supervisionConfirmDelays = oldDelays })

	store, s, f, ctx, idle := conv2RelayHub(t)
	task, g := directSupervisionTask(t, s, f, "conv2", "Pushed past three turns")
	tries := relayTries(f, "conv2")
	f.mu.Lock()
	f.omitSentItems = true
	f.pageTurns = true
	f.assistantAnswer = func(map[string]any) map[string]any {
		return map[string]any{"queued": true, "delivered": "later"}
	}
	f.mu.Unlock()

	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "queued supervision was not retained")
	stopRelayTimer(s, "conv2")
	sent := sentRelayText(t, f, "conv2")

	// The original supervision turn exists in history, followed by 3 newer turns so turns:3 cannot see it.
	now := time.Now().UTC()
	f.setItems(
		proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: sent, TS: now},
		proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "handled supervision", TS: now},
		proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, Text: "later turn 1", TS: now},
		proto.Item{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "reply 1", TS: now},
		proto.Item{Seq: 5, Role: "user", Kind: proto.KindText, Text: "later turn 2", TS: now},
		proto.Item{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "reply 2", TS: now},
		proto.Item{Seq: 7, Role: "user", Kind: proto.KindText, Text: "later turn 3", TS: now},
		proto.Item{Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "reply 3", TS: now},
	)

	// Within the wait window: backoff steps up (30s after 1m, 60s after 5m) with zero Looks/ConfirmFails/resends.
	for _, tc := range []struct {
		age     time.Duration
		minWait time.Duration
	}{
		{2 * time.Minute, 25 * time.Second},
		{6 * time.Minute, 55 * time.Second},
	} {
		s.relays.mu.Lock()
		q := s.relays.st.Queue["conv2"]
		q[0].TriedAt = time.Now().Add(-tc.age).UTC()
		q[0].DoubtedAt = q[0].TriedAt
		q[0].LookAfter = time.Now().Add(-time.Second).UTC()
		s.relays.mu.Unlock()
		before := time.Now()
		drainRelayTest(t, s, idle)
		stopRelayTimer(s, "conv2")
		msg := savedRelay(t, store, "conv2")
		if !msg.DeliveryQueued || msg.Looks != 0 || msg.ConfirmFails != 0 {
			t.Fatalf("age %s unexpectedly spent confirmation budget: %+v", tc.age, msg)
		}
		if got := msg.LookAfter.Sub(before); got < tc.minWait {
			t.Fatalf("age %s LookAfter backoff = %s, want >= %s", tc.age, got, tc.minWait)
		}
		if got := triesOf(f, tries); len(got) != 1 {
			t.Fatalf("age %s resent accepted relay: %q", tc.age, got)
		}
	}

	// Once the task is resolved and the wait window elapses, the very next drain retires it silently.
	closeTodo(t, s, task.ID)
	s.relays.mu.Lock()
	expired := time.Now().Add(-(relayDeliveryQueuedMaxWait + time.Minute)).UTC()
	s.relays.st.Queue["conv2"][0].TriedAt = expired
	s.relays.st.Queue["conv2"][0].DoubtedAt = expired
	s.relays.st.Queue["conv2"][0].LookAfter = time.Now().Add(-time.Second).UTC()
	s.relays.mu.Unlock()

	drainRelayTest(t, s, idle)
	stopRelayTimer(s, "conv2")
	if q := s.queuedFor("conv2"); q != 0 {
		t.Fatalf("expired relay pushed past turns:3 remained queued: %d", q)
	}
	if got := triesOf(f, tries); len(got) != 1 {
		t.Fatalf("expired stale relay resent: %q", got)
	}
	assertNoSupervisionUnconfirmedPush(t, s.lang(ctx), f)
	if len(laterFor(s, "conv1")) != 0 || len(laterFor(s, "conv2")) != 0 {
		t.Fatalf("expired stale relay kept unconfirmed notice: conv1=%+v conv2=%+v", laterFor(s, "conv1"), laterFor(s, "conv2"))
	}
}

// Once an accepted DeliveryQueued supervision relay ages past relayDeliveryQueuedMaxWait while its signal is
// still live, clearing DeliveryQueued resumes normal bounded confirmation: a late-arriving item settles without
// resending, while persistently missing items (even if retries still answer queued:true or signals partially
// diverge) terminate cleanly at supervisionConfirmRetryLimit instead of spinning forever.
func TestDeliveryQueuedExpiredLiveSignalResumesBoundedConfirmation(t *testing.T) {
	oldLimit, oldDelays := supervisionConfirmRetryLimit, supervisionConfirmDelays
	supervisionConfirmRetryLimit, supervisionConfirmDelays = 2, nil
	t.Cleanup(func() {
		supervisionConfirmRetryLimit = oldLimit
		supervisionConfirmDelays = oldDelays
	})

	t.Run("late transcript settles after expiry without resend", func(t *testing.T) {
		store, s, f, ctx, idle := conv2RelayHub(t)
		_, g := directSupervisionTask(t, s, f, "conv2", "Late flush after long turn")
		tries := relayTries(f, "conv2")
		f.mu.Lock()
		f.omitSentItems = true
		f.assistantAnswer = func(map[string]any) map[string]any {
			return map[string]any{"queued": true, "delivered": "later"}
		}
		f.mu.Unlock()

		failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "initial queued supervision was not persisted")
		stopRelayTimer(s, "conv2")
		sent := sentRelayText(t, f, "conv2")

		// Age past relayDeliveryQueuedMaxWait: first drain clears DeliveryQueued and records Looks=1 without resending.
		s.relays.mu.Lock()
		expired := time.Now().Add(-(relayDeliveryQueuedMaxWait + time.Minute)).UTC()
		s.relays.st.Queue["conv2"][0].TriedAt = expired
		s.relays.st.Queue["conv2"][0].DoubtedAt = expired
		s.relays.st.Queue["conv2"][0].LookAfter = time.Now().Add(-time.Second).UTC()
		s.relays.mu.Unlock()
		drainRelayTest(t, s, idle)
		stopRelayTimer(s, "conv2")

		msg := savedRelay(t, store, "conv2")
		failSupervisionIf(t, msg.DeliveryQueued || msg.Looks != 1 || msg.ConfirmFails != 0, "post-expiry drain state = %+v, want DeliveryQueued=false Looks=1 ConfirmFails=0", msg)
		if got := triesOf(f, tries); len(got) != 1 {
			t.Fatalf("first post-expiry drain resent prematurely: %q", got)
		}

		// Transcript item lands on the follow-up look: settles cleanly with zero duplicate send.
		f.setItems(proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: sent, TS: time.Now()})
		advanceRelayLook(t, s, "conv2", 1)
		drainRelayTest(t, s, idle)
		stopRelayTimer(s, "conv2")
		if q := s.queuedFor("conv2"); q != 0 {
			t.Fatalf("late transcript did not settle relay: queued=%d", q)
		}
		if got := triesOf(f, tries); len(got) != 1 {
			t.Fatalf("late transcript caused duplicate send: %q", got)
		}
	})

	t.Run("lost volatile hold retries after expiry", func(t *testing.T) {
		store, s, f, ctx, idle := conv2RelayHub(t)
		_, g := directSupervisionTask(t, s, f, "conv2", "Perpetually queued runtime")
		tries := relayTries(f, "conv2")
		f.mu.Lock()
		f.omitSentItems = true
		f.assistantAnswer = func(map[string]any) map[string]any { return map[string]any{"queued": true} }
		f.mu.Unlock()

		failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "initial queued supervision was not persisted")
		stopRelayTimer(s, "conv2")
		f.mu.Lock()
		f.assistantAnswer = nil
		f.mu.Unlock()

		s.relays.mu.Lock()
		expired := time.Now().Add(-(relayDeliveryQueuedMaxWait + time.Minute)).UTC()
		s.relays.st.Queue["conv2"][0].TriedAt = expired
		s.relays.st.Queue["conv2"][0].DoubtedAt = expired
		s.relays.st.Queue["conv2"][0].LookAfter = time.Now().Add(-time.Second).UTC()
		s.relays.mu.Unlock()

		// Release DeliveryQueued (Looks: 0 -> 1), then complete remaining looks and bounded retry cycles.
		drainRelayTest(t, s, idle)
		stopRelayTimer(s, "conv2")
		if msg := savedRelay(t, store, "conv2"); msg.DeliveryQueued || msg.Looks != 1 {
			t.Fatalf("after expiry drain: got %+v, want DeliveryQueued=false Looks=1", msg)
		}
		for cycle := range supervisionConfirmRetryLimit {
			advanceRelayLook(t, s, "conv2", 1)
			drainRelayTest(t, s, idle)
			stopRelayTimer(s, "conv2")
			advanceRelayLook(t, s, "conv2", 2)
			drainRelayTest(t, s, idle)
			stopRelayTimer(s, "conv2")
			if cycle < supervisionConfirmRetryLimit-1 {
				msg := savedRelay(t, store, "conv2")
				if msg.DeliveryQueued || msg.ConfirmFails != cycle+1 {
					t.Fatalf("cycle %d state = %+v, want DeliveryQueued=false ConfirmFails=%d", cycle+1, msg, cycle+1)
				}
			}
		}
		if q := s.queuedFor("conv2"); q != 0 {
			t.Fatalf("perpetually queued supervision stayed queued after retry limit: %d", q)
		}
		if got := triesOf(f, tries); len(got) != 1+supervisionConfirmRetryLimit {
			t.Fatalf("send attempts = %d (%q), want %d", len(got), got, 1+supervisionConfirmRetryLimit)
		}
		assertNoSupervisionUnconfirmedPush(t, s.lang(ctx), f)
		if !hasRelayFrom(s, "conv1", "conv2", i18n.T(s.lang(ctx), "assistant-conversations.supervision_delivery_unconfirmed")) {
			t.Fatalf("unconfirmed notice was not kept for main conversation: %+v", laterFor(s, "conv1"))
		}
		if c := cardsToday(t, s)[cardRelayRefusal]; c.N != 0 {
			t.Fatalf("bounded retirement counted a kind-0 card: %+v", c)
		}
	})

	t.Run("partially stale digest bounds via triedMismatch", func(t *testing.T) {
		store, s, f, ctx, idle := conv2RelayHub(t)
		task1, g1 := directSupervisionTask(t, s, f, "conv2", "Closed task in queued digest")
		_, g2 := directSupervisionTask(t, s, f, "conv2", "Still open task in queued digest")
		tries := relayTries(f, "conv2")
		f.mu.Lock()
		f.omitSentItems = true
		f.assistantAnswer = func(map[string]any) map[string]any {
			return map[string]any{"queued": true, "delivered": "later"}
		}
		f.mu.Unlock()

		failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g1, g2}, "", time.Now(), time.Time{}), "initial queued mixed digest was not persisted")
		stopRelayTimer(s, "conv2")

		// Close one task and expire the queued wait so recheckQueuedDigestDetailed hits triedMismatch.
		closeTodo(t, s, task1.ID)
		s.relays.mu.Lock()
		expired := time.Now().Add(-(relayDeliveryQueuedMaxWait + time.Minute)).UTC()
		s.relays.st.Queue["conv2"][0].TriedAt = expired
		s.relays.st.Queue["conv2"][0].DoubtedAt = expired
		s.relays.st.Queue["conv2"][0].LookAfter = time.Now().Add(-time.Second).UTC()
		s.relays.mu.Unlock()

		// Looks: 0 -> 1 (DeliveryQueued cleared), 1 -> 2, 2 -> 3 (first limit hit), then ConfirmFails 1 -> 2 (retired).
		drainRelayTest(t, s, idle)
		stopRelayTimer(s, "conv2")
		if msg := savedRelay(t, store, "conv2"); msg.DeliveryQueued || msg.Looks != 1 {
			t.Fatalf("after expiry drain: got %+v, want DeliveryQueued=false Looks=1", msg)
		}
		for _, wantLooks := range []int{1, 2} {
			advanceRelayLook(t, s, "conv2", wantLooks)
			drainRelayTest(t, s, idle)
			stopRelayTimer(s, "conv2")
		}
		if msg := savedRelay(t, store, "conv2"); msg.Looks != relayLookLimit || msg.ConfirmFails != 0 {
			t.Fatalf("at look limit: got looks=%d confirm_fails=%d, want %d and 0", msg.Looks, msg.ConfirmFails, relayLookLimit)
		}
		for range supervisionConfirmRetryLimit {
			advanceRelayLook(t, s, "conv2", relayLookLimit)
			drainRelayTest(t, s, idle)
			stopRelayTimer(s, "conv2")
		}
		if q := s.queuedFor("conv2"); q != 0 {
			t.Fatalf("partially stale expired DeliveryQueued head remained queued: %d", q)
		}
		if got := triesOf(f, tries); len(got) != 1 {
			t.Fatalf("triedMismatch recovery resent mixed digest: %q", got)
		}
	})
}

// Non-supervision relays that carry DeliveryQueued (from persisted state or future queued-send wiring) share
// the same bounded wait so they can never deadlock the queue head either.
func TestDeliveryQueuedNonSupervisionExpiresAndRetries(t *testing.T) {
	store := &memStore{}
	s, f := newQuietServiceOn(t, store)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", idle)

	tried := time.Now().Add(-30 * time.Second).UTC()
	msg := relayMsg{
		From: "conv2", FromTitle: "Planning", Tool: "conversation_send",
		Text: "non-supervision queued delivery", At: tried, TriedAt: tried,
		LookAfter: time.Now().Add(-time.Second).UTC(), DeliveryQueued: true,
	}
	if n := s.queueRelay("conv1", msg); n != 1 {
		t.Fatalf("queueRelay returned %d, want 1", n)
	}
	tries := relayTries(f, "conv1")

	// Within the wait limit: no Looks spent and no resend.
	drainRelayTest(t, s, idle)
	stopRelayTimer(s, "conv1")
	if got := savedRelay(t, store, "conv1"); !got.DeliveryQueued || got.Looks != 0 {
		t.Fatalf("within grace window: got %+v, want DeliveryQueued=true Looks=0", got)
	}
	if got := triesOf(f, tries); len(got) != 0 {
		t.Fatalf("within grace window: resent %q", got)
	}

	// Past the wait limit: clears DeliveryQueued, exhausts relayLookLimit, retries once, and leaves the queue.
	s.relays.mu.Lock()
	expired := time.Now().Add(-(relayDeliveryQueuedMaxWait + time.Minute)).UTC()
	s.relays.st.Queue["conv1"][0].TriedAt = expired
	s.relays.st.Queue["conv1"][0].LookAfter = time.Now().Add(-time.Second).UTC()
	s.relays.mu.Unlock()

	drainRelayTest(t, s, idle)
	stopRelayTimer(s, "conv1")
	if got := savedRelay(t, store, "conv1"); got.DeliveryQueued || got.Looks != 1 {
		t.Fatalf("after expiry: got %+v, want DeliveryQueued=false Looks=1", got)
	}
	advanceRelayLook(t, s, "conv1", 1)
	drainRelayTest(t, s, idle)
	stopRelayTimer(s, "conv1")
	advanceRelayLook(t, s, "conv1", 2)
	drainRelayTest(t, s, idle)
	stopRelayTimer(s, "conv1")

	if q := s.queuedFor("conv1"); q != 0 {
		t.Fatalf("expired non-supervision DeliveryQueued head stayed queued: %d", q)
	}
	if got := triesOf(f, tries); len(got) != 1 {
		t.Fatalf("expired non-supervision retry count = %d (%q), want 1", len(got), got)
	}
}

func TestSupervisionUnconfirmedNoticeFoldsWithoutEvictingLater(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	ctx := context.Background()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	for range 5 {
		if _, ok := s.keepRelayLater("conv1", relayMsg{From: "conv-other", Tool: "conversation_send", Text: "unrelated", At: time.Now().UTC()}); !ok {
			t.Fatal("failed to seed unrelated later message")
		}
	}
	for range 24 {
		s.reportSupervisionUnconfirmed(ctx, "server", "conv2")
	}
	kept := laterFor(s, "conv1")
	if len(kept) != 6 {
		t.Fatalf("later count = %d, want 6 (5 unrelated + 1 folded); kept=%+v", len(kept), kept)
	}
	last := kept[len(kept)-1]
	if last.FoldCount != 24 || !strings.Contains(last.Text, "24") {
		t.Fatalf("folded notice = %+v, want FoldCount=24 and count in text", last)
	}
}
