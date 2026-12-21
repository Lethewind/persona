//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A child's report held behind its parent's owner turn reaches the parent in that turn, at its
// next Persona tool call, without the turn ending first; it is shown once, and not sent again after the turn.
func TestChildReportReachesTheParentAtItsNextToolCallInTheTurn(t *testing.T) {
	s, h, st, cfg, child, parent := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	task, seq := seedChildReport(t, s, st, parent, child.Ref, "inturn-req-1", a2aInput, "Which airport, the city or the coast?")

	s.userSpoke(parent.Session) // the owner is in a turn with the parent: no message can deliver the report now
	sent := len(h.sentCalls())
	task = processMemA2A(t, s, st, cfg, task.ID)
	if got := task.Events[a2aEventIndex(task, seq)].Delivery; got != a2aQueued || len(h.sentCalls()) != sent {
		t.Fatalf("the report went out during the owner's turn: delivery %q, calls %d", got, len(h.sentCalls())-sent)
	}
	if !s.a2aOwnerTurnActive(parent.Session, time.Now()) {
		t.Fatal("the owner's turn ended: the test must show the report inside it")
	}

	large := proto.TextResult(strings.Repeat("x", inturn.MaxInlineToolResultBytes+1), false)
	if out := s.a2aAttachInTurn(ctx, parent.Session, large); len(out.Content) != 1 || a2aDeliveryNow(st, task.ID, seq) != a2aQueued {
		t.Fatal("oversized result changed or claimed a pending report")
	}
	out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("listed", false)) // its next tool call carries it
	if len(out.Content) != 2 || out.Content[0].Text != "listed" || !strings.Contains(out.Content[1].Text, "Which airport") {
		t.Fatalf("the tool call did not carry the child's report: %+v", out.Content)
	}
	if got := a2aDeliveryNow(st, task.ID, seq); got != a2aDelivered {
		t.Fatalf("report delivery %q after the tool call showed it, want delivered", got)
	}
	requireNoneHeld(t, s, parent, "already shown report")
	h.mu.Lock()
	h.sessions[parent.Machine][0].Status = proto.StatusDone
	h.mu.Unlock()
	s.ownerRoundsSeen([]proto.Session{{SessionID: parent.Session, Assistant: true, Status: proto.StatusDone, Agent: "claude"}})
	processMemA2A(t, s, st, cfg, task.ID)
	for _, c := range h.sentCalls()[sent:] {
		if strings.Contains(string(c.Params), "Which airport") {
			t.Fatalf("the report was delivered again after the turn: %s", c.Params)
		}
	}
}

// A report the delivery already sent is not shown again by a tool call.
func TestDeliveredReportIsNotAttachedAgain(t *testing.T) {
	s, _, st, _, child, parent := a2aAssistantWakeFixture(t)
	task, seq := seedChildReport(t, s, st, parent, child.Ref, "inturn-req-2", a2aInput, "Two rooms or one?")
	ctx := t.Context()
	i := a2aEventIndex(task, seq)
	s.a2aHoldInTurn(ctx, task, i, parent, child.Ref, proto.Session{Assistant: true})
	task.Events[i].Delivery = a2aDelivered // the ordinary delivery won the race
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	requireNoneHeld(t, s, parent, "delivered report")
}

// Both senders use the normal authorization path. Only the receiver can consume the persisted queue.
func TestConversationRelayReachesRunningTurnInTurn(t *testing.T) {
	st := &spaceA2AStore{memA2AStore: newMemA2AStore(), rows: []db.Track{{Slug: "qa-notes", Kind: trackKindSpace, Title: "Notes", Template: trackTemplateSpace, Revision: 1}}}
	s, f := newQuietServiceOn(t, st)
	ctx := context.WithValue(t.Context(), ownerConfirmedKey{}, true)
	target := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Agent: "claude", Space: "qa-notes", Status: proto.StatusWorking}
	lead := target
	lead.SessionID, lead.Status = "lead", proto.StatusIdle
	f.setSessions("server", target, lead, proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	for _, from := range []string{"conv1", "lead"} {
		text := "Alert from " + from
		if from == "conv1" {
			text += strings.Repeat("x", 5000)
		}
		args, _ := json.Marshal(map[string]string{"id": "conv2", "text": text})
		if receipt, err := s.toolConversationSend(ctx, from, args); err != nil || !strings.Contains(receipt, "is running") {
			t.Fatalf("send from %s: %q, %v", from, receipt, err)
		}
	}
	if s.queuedFor("conv2") != 2 || f.sentTo("conv2") != 0 {
		t.Fatal("busy receiver should have two pending messages and no new turn")
	}
	// A new manager has no in-memory notes. A failed claim must leave both messages available.
	r, h := newQuietServiceOn(t, st)
	h.mu.Lock()
	h.known[target.SessionID] = true // the turn-end fallback must successfully resume the receiver
	h.mu.Unlock()
	h.setSessions("server", target)
	small := proto.TextResult("ok", false)
	large := proto.TextResult(strings.Repeat("x", inturn.MaxInlineToolResultBytes+1), false)
	if len(r.a2aAttachInTurn(ctx, "lead", small).Content) != 1 || len(r.a2aAttachInTurn(ctx, "conv2", large).Content) != 1 {
		t.Fatal("wrong recipient or oversized result took the messages")
	}
	for _, result := range []proto.ToolResult{proto.TextResult("failed", true), proto.TextResult(strings.Repeat("x", 4096), false)} {
		if len(r.a2aAttachInTurn(ctx, "conv2", result).Content) != 1 || r.queuedFor("conv2") != 2 {
			t.Fatal("error or partial budget let the shorter second message pass the first")
		}
	}
	r.relays.mu.Lock()
	r.relays.draining["conv2"] = true
	r.relays.mu.Unlock()
	during := r.a2aAttachInTurn(ctx, "conv2", small)
	r.relays.mu.Lock()
	delete(r.relays.draining, "conv2")
	r.relays.mu.Unlock()
	if len(during.Content) != 1 || r.queuedFor("conv2") != 2 {
		t.Fatal("ordinary message overtook the draining head")
	}
	st.FailPuts(errors.New("write unavailable"))
	if len(r.a2aAttachInTurn(ctx, "conv2", small).Content) != 1 || r.queuedFor("conv2") != 2 {
		t.Fatal("failed save consumed a message")
	}
	st.FailPuts(nil)
	out := r.a2aAttachInTurn(ctx, "conv2", small)
	if len(out.Content) != 2 || out.Content[0].Text != "ok" || strings.Count(out.Content[1].Text, "Alert from conv1") != 1 ||
		strings.Index(out.Content[1].Text, "Alert from conv1") >= strings.Index(out.Content[1].Text, "Alert from lead") ||
		strings.Count(out.Content[1].Text, "Alert from lead") != 1 || strings.Contains(out.Content[1].Text, inturn.OwnerNoticePrefix) {
		t.Fatalf("expected each ordinary message once after the result: %+v", out.Content)
	}
	if r.queuedFor("conv2") != 0 || len(r.a2aAttachInTurn(ctx, "conv2", small).Content) != 1 {
		t.Fatal("claimed messages still pending")
	}
	target.Status = proto.StatusDone
	h.setSessions("server", target)
	r.ownerRoundsSeen([]proto.Session{target})
	r.drainRelays("server", []proto.Session{target})
	if h.sentTo("conv2") != 0 {
		t.Fatal("claimed relay redelivered by drain")
	}
	r.queueRelay("conv2", relayMsg{From: "lead", Tool: "conversation_send", Text: "Deliver at turn end.", At: time.Now().UTC()})
	if len(r.a2aAttachInTurn(ctx, "conv2", large).Content) != 1 || r.queuedFor("conv2") != 1 {
		t.Fatal("oversized result consumed the fallback relay")
	}
	r.drainRelays("server", []proto.Session{target})
	waitFor(t, "turn-end delivery", func() bool { return h.sentTo("conv2") == 1 && r.queuedFor("conv2") == 0 })
	r.drainRelays("server", []proto.Session{target})
	if h.sentTo("conv2") != 1 {
		t.Fatal("turn-end relay delivered twice")
	}
}

func TestConversationRelayEligibility(t *testing.T) {
	s, _ := newQuietService(t)
	ctx, now := t.Context(), time.Now().UTC()
	for _, m := range []relayMsg{
		{Text: "held for rate", Due: now.Add(time.Minute)},
		{Text: "held for receipt", TriedAt: now},
		{Text: "held downstream", DeliveryQueued: true},
		{Text: "held in doubt", DoubtedAt: now},
		{Text: "held after withdrawal", Withdrawn: true},
		{Text: "released", Due: now.Add(-time.Minute)},
	} {
		m.From, m.Tool, m.At = "lead", "conversation_send", now
		s.queueRelay("conv1", m)
	}
	if got := s.inTurnBlock(ctx, "conv1", true, inturn.MaxInlineToolResultBytes); !strings.Contains(got, "released") || strings.Contains(got, "held") || s.queuedFor("conv1") != 5 {
		t.Fatalf("only the expired rate limit should pass: %q", got)
	}
}

func TestConversationRelayQuietDeadline(t *testing.T) {
	s, _ := newQuietService(t)
	ctx, now := t.Context(), time.Now().UTC()
	m := relayMsg{From: "lead", Tool: "conversation_send", At: now, NoWake: true, Text: "silent"}
	s.keepRelayLater("conv1", m)
	m.NoWake, m.DeferredWake, m.WakeAt, m.Text = false, true, now.Add(time.Minute), "deadline"
	s.keepRelayLater("conv1", m)
	if ok, _, _, _, _ := s.promoteFanoutWake(ctx, "lead", "conv1", now); ok || len(laterFor(s, "conv1")) != 2 || s.inTurnBlock(ctx, "conv1", true, inturn.MaxInlineToolResultBytes) != "" {
		t.Fatal("a quiet or future message entered the turn")
	}
	if ok, _, _, _, _ := s.promoteFanoutWake(ctx, "lead", "conv1", m.WakeAt); !ok {
		t.Fatal("missed wake deadline")
	}
	got := s.inTurnBlock(ctx, "conv1", true, inturn.MaxInlineToolResultBytes)
	if left := laterFor(s, "conv1"); len(left) != 1 || !left[0].NoWake || !strings.Contains(got, "deadline") || strings.Contains(got, "silent") {
		t.Fatalf("deadline delivery %q, remaining %v", got, left)
	}
}

func TestConversationRelayMixedReport(t *testing.T) {
	for _, mode := range []string{"short", "exact", "write failure"} {
		t.Run(mode, func(t *testing.T) {
			s, _, st, _, child, parent := a2aAssistantWakeFixture(t)
			ctx, id := t.Context(), parent.Session
			task, seq := seedHeldChildReport(t, s, st, parent, child.Ref, "mixed", a2aInput, "Need a decision")
			var report string
			s.a2aInTurn.HasMatching(id, func(n inTurnNote) bool {
				report = n.Text
				return true
			})
			m := relayMsg{From: "lead", Tool: "conversation_send", Text: "Next step", At: time.Now().UTC()}
			s.queueRelay(id, m)
			relay := relayText(m, s.quoteWords(ctx, nil))
			both := inturn.Merge([]string{report, relay})
			budget := len(both)
			if mode == "short" {
				budget--
			} else if mode == "write failure" {
				st.FailPuts(errors.New("write unavailable"))
			}
			got := s.inTurnBlock(ctx, id, true, budget)
			st.FailPuts(nil)
			if report == "" || a2aDeliveryNow(st, task.ID, seq) != a2aDelivered {
				t.Fatal("missing child report")
			}
			if mode == "exact" {
				if got != both || s.queuedFor(id) != 0 {
					t.Fatalf("exact fit: %q", got)
				}
			} else if got != report || s.queuedFor(id) != 1 || s.inTurnBlock(ctx, id, true, budget) != relay {
				t.Fatalf("report or deferred relay lost: %q", got)
			}
		})
	}
}

func TestInTurnBlockWakePathLeavesConversationRelays(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := t.Context()
	msg := relayMsg{From: "conv2", FromTitle: "Parent", Tool: "conversation_send", Text: "keep me for a tool call" + strings.Repeat("y", inturn.MaxInlineToolResultBytes+1), At: time.Now().UTC()}
	s.queueRelay("conv1", msg)
	if merged := s.inTurnBlock(ctx, "conv1", false, 1<<20); merged != "" {
		t.Fatalf("inTurnBlock(includeConv=false) must not take conv relays: %q", merged)
	}
	if merged, claim := s.takeInTurnForWake(ctx, nil, "conv1"); merged != "" || !claim.Empty() {
		t.Fatalf("takeInTurnForWake must not take conv relays: merged=%q claim=%+v", merged, claim)
	}
	if out := s.a2aAttachInTurn(ctx, "conv1", proto.TextResult("ok", false)); len(out.Content) != 1 || s.queuedFor("conv1") != 1 {
		t.Fatalf("the oversized merged block consumed the relay: content=%+v queued=%d", out.Content, s.queuedFor("conv1"))
	}
	if merged := s.inTurnBlock(ctx, "conv1", true, 1<<20); !strings.Contains(merged, "keep me for a tool call") || s.queuedFor("conv1") != 0 {
		t.Fatalf("tool path must claim and deliver the relay: %q", merged)
	}
}

// C: receipt events stay in seq order; a later queued event waits while an earlier one is queued/sending.
func TestA2ADeliverySequenceGate(t *testing.T) {
	task := &a2aTask{}
	task.Append(a2aEvent{ID: "e0", Kind: "message", State: a2aSubmitted, Delivery: a2aDelivered})
	task.Append(a2aEvent{ID: "auth", Kind: "status", State: a2aAuth, Delivery: a2aSending})
	task.Append(a2aEvent{ID: "resumed", Kind: "status", State: a2aWorking, Delivery: a2aQueued})
	if !a2aEarlierDeliveryPending(task, 2) || a2aEarlierDeliveryPending(task, 1) {
		t.Fatal("earlier-pending gate wrong")
	}
	s, _ := newQuietService(t)
	changed, err := s.a2aDeliver(t.Context(), nil, assistantwire.A2AConfig{}, task, 2, a2aRef{Machine: "mac", Session: "parent"}, a2aRef{Machine: "box", Session: "child"})
	if err != nil || changed {
		t.Fatalf("gate must defer: changed=%v err=%v", changed, err)
	}
	if task.Events[2].Delivery != a2aQueued {
		t.Fatalf("deferred event must stay queued: %q", task.Events[2].Delivery)
	}
	task.Events[1].Delivery = a2aDelivered
	if a2aEarlierDeliveryPending(task, 2) {
		t.Fatal("delivered earlier event must open the gate")
	}
}

// seedChildReport creates a parent->child task with one queued report event and returns it with the event's seq.
func seedChildReport(t *testing.T, s *Service, st a2aStore, parent, child a2aRef, msgID, state, text string) (*a2aTask, int) {
	t.Helper()
	ctx := t.Context()
	view := sendA2AToolView(t, s, ctx, parent, map[string]any{"machine_id": child.Machine, "session_id": child.Session,
		"message_id": msgID, "text": "Run child task " + msgID})
	task := mustA2A(t, ctx, st, view.ID)
	task.Events[0].Delivery = a2aDelivered
	task.Wake = true
	task.Append(a2aReturn(task, a2aEvent{ID: msgID + "-report", Kind: "status", State: state, Text: text}))
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	return task, task.Events[len(task.Events)-1].Seq
}

func seedHeldChildReport(t *testing.T, s *Service, st a2aStore, parent, child a2aRef, msgID, state, text string) (*a2aTask, int) {
	task, seq := seedChildReport(t, s, st, parent, child, msgID, state, text)
	s.a2aHoldInTurn(t.Context(), task, a2aEventIndex(task, seq), parent, child, proto.Session{SessionID: parent.Session, Assistant: true})
	return task, seq
}

func seedWakePermissionCard(s *Service, id, session string) (proto.Interaction, *pending) {
	now := time.Now()
	ix := proto.Interaction{
		ID: id, MachineID: "box", SessionID: session, Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"go test ./..."}`), CreatedAt: now, ExpiresAt: now.Add(48 * time.Hour),
	}
	p := &pending{ix: ix, done: make(chan proto.Resolution, 1)}
	s.fleet.mu.Lock()
	s.ixMapLocked()[ix.ID] = p
	s.fleet.mu.Unlock()
	return ix, p
}

// seedChainCard holds a chain-relayed permission card for parent, its relay queued durably.
func seedChainCard(t *testing.T, s *Service, id, session, parent string, heldAt time.Time, text string) (proto.Interaction, *pending) {
	ix, p := seedWakePermissionCard(s, id, session)
	p.route = &askRoute{ladder: []string{parent}, onChain: true, routedAt: heldAt, since: heldAt, held: heldAt}
	msg := routedCardRelay(ix, cardAgentPermission, heldAt, prompts.RoutedCard{})
	msg.CardRouted = true
	s.relays.mu.Lock()
	s.relayLocked(t.Context())
	s.relays.st.Queue = map[string][]relayMsg{parent: {msg}}
	s.relays.mu.Unlock()
	s.a2aInTurn.Hold(parent, "card:"+ix.ID, time.Now(), inTurnNote{Card: ix.ID, At: msg.At, Text: text, Relayed: true})
	return ix, p
}

// wakeHubOn answers s's wakes with resp / err; blocking makes the first wake wait in the node call until unblock.
func wakeHubOn(t *testing.T, s *Service, wh *a2aTestHub, blocking bool, resp json.RawMessage, err error) *a2aTestHub {
	wh.sendResp, wh.sendErr = resp, err
	if blocking {
		wh.entered, wh.release, wh.blockOn = make(chan struct{}), make(chan struct{}), 1
	}
	t.Cleanup(wh.unblock)
	s.hub = wh
	return wh
}

// busyWake is the node's refusal of a wake: nothing was delivered (a2aNoDelivery).
func busyWake() error { return &rpc.Error{Code: "a2a_session_busy", Message: "session busy"} }

// startWake starts and processes task id, which wakes parent; with a blocking hub it returns once the wake waits in
// the node call.
func startWake(t *testing.T, s *Service, st a2aStore, cfg assistantwire.A2AConfig, caller a2aCaller, parent a2aRef, wh *a2aTestHub, id, text string) *a2aTask {
	t.Helper()
	task, err := s.a2aStart(t.Context(), st, cfg, caller, parent, id, "", text, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.a2aProcess(t.Context(), st, cfg, task); err != nil {
		t.Fatal(err)
	}
	if wh.entered != nil {
		select {
		case <-wh.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("wake did not enter node call")
		}
	}
	return task
}

// retryWakeOK lets wh accept wakes and processes wake again once the coalesce window has passed.
func retryWakeOK(t *testing.T, s *Service, st a2aStore, cfg assistantwire.A2AConfig, wh *a2aTestHub, wake *a2aTask, now *time.Time, clockMu *sync.Mutex) {
	t.Helper()
	wh.mu.Lock()
	wh.sendErr = nil
	wh.mu.Unlock()
	clockMu.Lock()
	*now = now.Add(a2aWakeCoalesceWindow + time.Second)
	clockMu.Unlock()
	cur, err := decodeA2A(st.A2AGet(t.Context(), wake.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.a2aProcess(t.Context(), st, cfg, cur); err != nil {
		t.Fatal(err)
	}
}

// a2aDeliveryNow is the delivery of task id's event seq (0: its first event, the wake itself); "" when unreadable.
func a2aDeliveryNow(st a2aStore, id string, seq int) string {
	cur, err := decodeA2A(st.A2AGet(context.Background(), id))
	if err != nil || cur == nil {
		return ""
	}
	if seq == 0 {
		return cur.Events[0].Delivery
	}
	return cur.Events[a2aEventIndex(cur, seq)].Delivery
}

// waitWakeDone waits until task id's event seq has delivery want and parent's wake is no longer in flight.
func waitWakeDone(t *testing.T, s *Service, st a2aStore, parent a2aRef, id string, seq int, want string) {
	t.Helper()
	waitFor(t, id+" "+want+" with the wake done", func() bool {
		return a2aDeliveryNow(st, id, seq) == want && !s.a2aWakes.IsInFlight(parent)
	})
}

// requireNoneHeld: parent's in-turn book is empty, so a tool result comes back alone.
func requireNoneHeld(t *testing.T, s *Service, parent a2aRef, what string) {
	t.Helper()
	if out := s.a2aAttachInTurn(t.Context(), parent.Session, proto.TextResult("ok", false)); len(out.Content) != 1 {
		t.Fatalf("%s was resurrected into in-turn book: %+v", what, out.Content)
	}
}

func TestA2AWakeFailurePreservesPiggybackedReportAndCards(t *testing.T) {
	t.Run("no-delivery wake restores held child report, chain card, and supervisory card", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		now, clockMu := a2aVirtualClock(s, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
		wh := wakeHubOn(t, s, baseHub, false, nil, busyWake())

		// 1. Hold a queued child report for the idle-released assistant.
		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-fail-child", a2aComplete, "Child report must survive failed wake.")

		// 2. Hold a chain-relayed card (with durable relay queue entry) and a supervisory card.
		heldAt := time.Now().Add(-2 * time.Minute).UTC()
		_, chainPending := seedChainCard(t, s, "ix_wake_chain", "child-agent", parent.Session, heldAt, "chain card body")
		supIX, supPending := seedWakePermissionCard(s, "ix_wake_sup", "child-agent-2")
		supPending.route = &askRoute{todo: "todo-1", ladder: []string{parent.Session}, routedAt: heldAt, since: heldAt, held: heldAt}
		s.a2aInTurn.Hold(parent.Session, "card:"+supIX.ID, time.Now(), inTurnNote{Card: supIX.ID, At: heldAt, Text: "supervisory card body"})

		// 3. Another task triggers an assistant wake that fails with a2aNoDelivery.
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-fail-primary", "Primary wake request.")
		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, a2aQueued)

		// The failed wake, and the retry below, carried the piggybacked items.
		requireCarried := func(which string, wantCalls int) {
			t.Helper()
			calls := baseHub.sentCalls()
			if len(calls) != wantCalls {
				t.Fatalf("%s: sent calls = %d, want %d", which, len(calls), wantCalls)
			}
			for _, want := range []string{"Child report must survive failed wake.", "chain card body", "supervisory card body"} {
				if params := string(calls[wantCalls-1].Params); !strings.Contains(params, want) {
					t.Fatalf("%s missing piggybacked text %q: %s", which, want, params)
				}
			}
		}
		requireCarried("first rejected wake", 1)

		// Piggybacked child report must be rolled back to queued (never falsely marked delivered).
		if got := a2aDeliveryNow(st, reportTask.ID, reportSeq); got != a2aQueued {
			t.Fatalf("piggybacked child report delivery = %q after no-delivery wake, want %q", got, a2aQueued)
		}

		// Both approval cards must be restored to undelivered with original since/inTurn and chain relay intact.
		for name, p := range map[string]*pending{"chain": chainPending, "supervisory": supPending} {
			s.fleet.mu.Lock()
			delivered, inTurn, since := p.route.delivered, p.route.inTurn, p.route.since
			s.fleet.mu.Unlock()
			if delivered || !inTurn.IsZero() || !since.Equal(heldAt) {
				t.Fatalf("%s card route not restored: delivered=%v inTurn=%v since=%v want false/zero/%v", name, delivered, inTurn, since, heldAt)
			}
		}
		if q := s.queuedFor(parent.Session); q != 1 {
			t.Fatalf("chain card relay queue length = %d after no-delivery wake, want 1", q)
		}

		// A subsequent successful wake carries the restored report and cards and marks the report delivered.
		retryWakeOK(t, s, st, cfg, wh, wakeTask, now, clockMu)
		waitWakeDone(t, s, st, parent, reportTask.ID, reportSeq, a2aDelivered)
		requireCarried("retry wake", 2)
		if q := s.queuedFor(parent.Session); q != 0 {
			t.Fatalf("chain card relay still queued after successful retry wake: %d", q)
		}
	})

	t.Run("card answered while wake is in flight is not resurrected on no-delivery failure", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, true, nil, busyWake())
		_, p := seedChainCard(t, s, "ix_answered_inflight", "child-agent", parent.Session, time.Now().Add(-time.Minute).UTC(), "answered card")
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-answered-card", "Primary wake.")

		// Card is answered while the wake is in flight.
		s.fleet.mu.Lock()
		p.claimed = true
		s.fleet.mu.Unlock()
		wh.unblock()

		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, a2aQueued)
		if q := s.queuedFor(parent.Session); q != 0 {
			t.Fatalf("answered card relay was resurrected into queue: %d", q)
		}
		requireNoneHeld(t, s, parent, "answered card")
	})

	t.Run("superseded input_required report answered while wake is in flight is discarded on no-delivery", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, true, nil, busyWake())
		ctx := t.Context()

		// A queued input_required question held in-turn for parent.
		qTask, qSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-superseded-q-req", a2aInput, "Which branch?")
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-superseded-primary", "Primary wake.")

		// While the wake is in flight, the parent answers the input_required question via a2aContinue.
		if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(parent), qTask.ID, func(cur *a2aTask) (bool, error) {
			return a2aContinue(cur, "parent-answer-1", "Use main.")
		}); err != nil {
			t.Fatalf("a2aContinue: %v", err)
		}
		wh.unblock()

		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, a2aQueued)
		curQ, err := decodeA2A(st.A2AGet(ctx, qTask.ID))
		if err != nil || curQ == nil {
			t.Fatal(err)
		}
		if got := curQ.Events[a2aEventIndex(curQ, qSeq)].Delivery; got != a2aDiscarded {
			t.Fatalf("answered input_required delivery = %q after no-delivery wake, want %q", got, a2aDiscarded)
		}
		if a2aEarlierDeliveryPending(curQ, len(curQ.Events)-1) {
			t.Fatal("discarded input_required event must not block the newer answer behind seq gate (C)")
		}
		requireNoneHeld(t, s, parent, "superseded input_required report")
	})

	t.Run("canceled task report while wake is in flight is discarded on no-delivery", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, true, nil, busyWake())
		ctx := t.Context()

		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-cancel-child", a2aComplete, "Progress before cancel.")
		// Keep reportTask non-terminal (working progress) so a2aCancelReleased cancels it while in flight.
		reportTask, err := decodeA2A(st.A2AGet(ctx, reportTask.ID))
		if err != nil {
			t.Fatal(err)
		}
		reportTask.State = a2aWorking
		reportTask.Events[a2aEventIndex(reportTask, reportSeq)].State = a2aWorking
		if err := s.a2aSave(ctx, st, reportTask); err != nil {
			t.Fatal(err)
		}
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-cancel-primary", "Primary wake.")

		if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(parent), reportTask.ID, a2aCancelReleased); err != nil {
			t.Fatalf("a2aCancelReleased: %v", err)
		}
		wh.unblock()

		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, a2aQueued)
		if got := a2aDeliveryNow(st, reportTask.ID, reportSeq); got != a2aDiscarded {
			t.Fatalf("canceled task report delivery = %q after no-delivery wake, want %q", got, a2aDiscarded)
		}
		requireNoneHeld(t, s, parent, "canceled task report")
	})

	t.Run("supervisory sigAsk defers while wake carrying its card is in flight, restores on no-delivery, and retires on success", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		now, clockMu := a2aVirtualClock(s, time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC))
		wh := wakeHubOn(t, s, baseHub, true, nil, busyWake())
		ctx := t.Context()

		todo := Todo{ID: "todo-wake-ask", Title: "Deploy check", Supervision: &Supervision{Round: 1}}
		s.todos.mu.Lock()
		s.todos.loaded = true
		if s.todos.todos == nil {
			s.todos.todos = map[string]*Todo{}
		}
		s.todos.todos[todo.ID] = &todo
		s.todos.mu.Unlock()

		heldAt := time.Now().Add(-time.Minute).UTC()
		supIX, supPending := seedWakePermissionCard(s, "ix_sup_inflight", "child-agent")
		supPending.route = &askRoute{todo: todo.ID, ladder: []string{parent.Session}, routedAt: heldAt, since: heldAt, held: heldAt}
		s.a2aInTurn.Hold(parent.Session, "card:"+supIX.ID, time.Now(), inTurnNote{Card: supIX.ID, At: heldAt, Text: "sup card in flight"})

		sig := superviseSignal{Todo: todo.ID, Kind: sigAsk, To: parent.Session, Key: supIX.ID + "@0"}
		queuedMsg := relayMsg{Tool: superviseTool, Signals: encodeDigestSignals([]superviseSignal{sig}), At: heldAt}
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-sigask-1", "Primary wake.")

		// While the wake is in flight, both digestEntryChecked and recheckQueuedDigestDetailed must defer (not drop as moot/stale).
		if _, ok, deferRetry := s.digestEntryChecked(ctx, sig, ""); ok || !deferRetry {
			t.Fatalf("digestEntryChecked during in-flight wake = (ok=%v, deferRetry=%v), want (false, true)", ok, deferRetry)
		}
		if _, stale, keep, _ := s.recheckQueuedDigestDetailed(ctx, parent.Session, queuedMsg); stale || !keep {
			t.Fatalf("recheckQueuedDigestDetailed during in-flight wake = (stale=%v, keep=%v), want (false, true)", stale, keep)
		}

		// No-delivery failure restores the supervisory card so digestEntryChecked sees it again immediately.
		wh.unblock()
		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, a2aQueued)
		if e, ok, deferRetry := s.digestEntryChecked(ctx, sig, ""); !ok || deferRetry || len(e.Asks) != 1 || e.Asks[0].ID != supIX.ID {
			t.Fatalf("digestEntryChecked after no-delivery rollback = (ok=%v, deferRetry=%v, asks=%+v), want card %s", ok, deferRetry, e.Asks, supIX.ID)
		}

		// A subsequent successful wake commits the card and clears wakeInFlight so sigAsk retires cleanly as moot.
		retryWakeOK(t, s, st, cfg, wh, wakeTask, now, clockMu)
		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, a2aDelivered)
		if _, ok, deferRetry := s.digestEntryChecked(ctx, sig, ""); ok || deferRetry {
			t.Fatalf("digestEntryChecked after successful wake = (ok=%v, deferRetry=%v), want (false, false)", ok, deferRetry)
		}
	})
}

func TestA2AWakeInFlightAndOutcomesForPiggybackedReport(t *testing.T) {
	t.Run("sending while wake is in flight and delivered on success", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, true, nil, nil)
		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-ok-child", a2aComplete, "In-flight child report.")
		startWake(t, s, st, cfg, caller, parent, wh, "wake-ok-primary", "Wake primary.")

		if got := a2aDeliveryNow(st, reportTask.ID, reportSeq); got != a2aSending {
			t.Fatalf("piggybacked report delivery while wake in flight = %q, want %q", got, a2aSending)
		}
		requireNoneHeld(t, s, parent, "in-flight piggybacked report (shown again by tool call)")
		wh.unblock()
		waitWakeDone(t, s, st, parent, reportTask.ID, reportSeq, a2aDelivered)
	})

	t.Run("queued node response finalizes piggybacked report as delivered", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, false, json.RawMessage(`{"queued":true}`), nil)
		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-queued-child", a2aComplete, "Queued node piggyback.")
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-queued-primary", "Wake queued primary.")
		waitWakeDone(t, s, st, parent, reportTask.ID, reportSeq, a2aDelivered)
		if got := a2aDeliveryNow(st, wakeTask.ID, 0); got != a2aSending {
			t.Fatalf("primary wake delivery after queued node response = %q, want %q", got, a2aSending)
		}
	})

	t.Run("ambiguous error marks piggybacked report uncertain", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, false, nil, errors.New("transport deadline exceeded"))
		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-uncertain-child", a2aComplete, "Uncertain piggyback.")
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-uncertain-primary", "Wake uncertain primary.")
		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, a2aUncertain)
		if got := a2aDeliveryNow(st, reportTask.ID, reportSeq); got != a2aUncertain {
			t.Fatalf("piggybacked report delivery after ambiguous wake error = %q, want %q", got, a2aUncertain)
		}
	})
}

func TestInTurnHookSharesRelayClaim(t *testing.T)       { checkInTurnHook(t, "") }
func TestInTurnHookStartedCustomDirectory(t *testing.T) { checkInTurnHook(t, t.TempDir()) }

func checkInTurnHook(t *testing.T, cwd string) {
	t.Helper()
	d := newFleetDevs()
	d.add("server", "Computer")
	row := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: cwd == "", Cwd: cwd, Agent: "claude", Status: proto.StatusWorking}
	d.setSessions("server", []proto.Session{row})
	s, _ := newQuietServiceWithOpts(t, nil, shortSuperviseTimings, Options{Devices: d})
	stopHolds(t, s)
	ctx := t.Context()
	msg := relayMsg{From: "sender", Tool: "conversation_send", Text: "check the route", At: time.Now().UTC()}
	s.queueRelay("conv1", msg)
	req := assistantwire.InTurnQuery{SessionID: "conv1"}
	if _, err := s.pullInTurn(ctx, "other", req); err == nil {
		t.Fatal("wrong machine claimed relay")
	}
	if cwd != "" {
		if _, err := s.pullInTurn(ctx, "server", req); err == nil {
			t.Fatal("custom directory without manager origin was trusted")
		}
		s.originSet(ctx, "server", row.SessionID, OriginUser, "", "")
	}
	raw, _ := json.Marshal(req)
	out, handled, err := s.NodeRequest(ctx, "server", assistantwire.NodeInTurn, raw)
	if !handled || err != nil {
		t.Fatal(handled, err)
	}
	result := out.(assistantwire.InTurnReply)
	if !strings.Contains(result.Block, msg.Text) || result.Receipt == "" || result.More {
		t.Fatal(result)
	}
	// The hook has not acknowledged. Both competing paths must yield.
	row.Status = proto.StatusDone
	s.ownerRoundsSeen([]proto.Session{row})
	var wg sync.WaitGroup
	wg.Go(func() { s.drainRelays("server", []proto.Session{row}) })
	mcp := s.a2aAttachInTurn(ctx, row.SessionID, proto.TextResult("ok", false))
	wg.Wait()
	if len(mcp.Content) != 1 || s.queuedFor(row.SessionID) != 1 || drainingNow(s, row.SessionID) {
		t.Fatal("MCP or the drain took the pending hook claim")
	}
	req.Receipt = result.Receipt
	if _, err = s.pullInTurn(ctx, "server", req); err != nil || s.queuedFor("conv1") != 0 {
		t.Fatal("ack did not settle", err)
	}
	requireNoneHeld(t, s, a2aRef{Session: row.SessionID}, "acknowledged hook")
}
