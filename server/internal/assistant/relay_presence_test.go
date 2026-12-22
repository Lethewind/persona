//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisionSignalWaitsOnDecision(t *testing.T) {
	// A signal waits on a decision when somebody waits on its answer: not every signal that is told soon (urgent).
	for _, tc := range []struct {
		g    superviseSignal
		want bool
	}{
		{superviseSignal{Kind: sigNeedsYou}, true},
		{superviseSignal{Kind: sigIdle}, true},
		{superviseSignal{Kind: sigInterrupted}, true},
		{superviseSignal{Kind: sigFailed}, true},
		{superviseSignal{Kind: sigOrphaned}, true},
		{superviseSignal{Kind: sigAsk}, true},
		{superviseSignal{Kind: sigReport, Report: upReportQuestion}, true},
		{superviseSignal{Kind: sigReport, Report: upReportBlocked}, true},
		{superviseSignal{Kind: sigReport, Report: upReportDone}, false},
		{superviseSignal{Kind: sigReport, Report: upReportProgress}, false},
		{superviseSignal{Kind: sigStarted}, false},
		{superviseSignal{Kind: sigReview}, false},
		{superviseSignal{Kind: sigStalled}, false},
	} {
		if got := tc.g.waitsOnDecision(); got != tc.want {
			t.Errorf("%s %s waits on a decision: %v, want %v", tc.g.Kind, tc.g.Report, got, tc.want)
		}
	}
	if !anyDecision([]superviseSignal{{Kind: sigReview}, {Kind: sigNeedsYou}}) || anyDecision([]superviseSignal{{Kind: sigStarted}, {Kind: sigStalled}}) {
		t.Fatal("a supervision message waits on a decision exactly when one of its signals does")
	}
}

func TestFailedStartMayUseAgyQueueDuringUnknownStatus(t *testing.T) {
	var b relayBook
	now := time.Now()
	const id = "lead"
	b.ownerSpokeLocked(id, now)
	msg := digestRelayMsg([]superviseSignal{{Kind: sigFailed}}, now)
	row := proto.Session{SessionID: id, SourceKind: proto.SourceRuntime, SourceInstanceID: proto.HostAgy, Agent: "agy", Status: proto.StatusUnknown}
	b.ownerRoundsSeenLocked([]proto.Session{row}, now)
	if b.holdLocked(id, msg, now, false) <= 0 {
		t.Fatal("the owner's input has not started yet")
	}
	row.Status = proto.StatusWorking
	b.ownerRoundsSeenLocked([]proto.Session{row}, now)
	row.Status = proto.StatusUnknown
	row.SourceInstanceID = "other"
	b.ownerRoundsSeenLocked([]proto.Session{row}, now)
	if b.holdLocked(id, msg, now, false) <= 0 {
		t.Fatal("an unrelated runtime's unknown status must keep the gate")
	}
	row.SourceInstanceID = proto.HostAgy
	b.ownerRoundsSeenLocked([]proto.Session{row}, now)
	if b.holdLocked(id, msg, now, false) != 0 {
		t.Fatal("an actionable failed start can use the companion's own queue")
	}
	if b.holdLocked(id, digestRelayMsg([]superviseSignal{{Kind: sigNeedsYou}}, now), now, false) <= 0 {
		t.Fatal("other supervision still waits for the owner")
	}
	b.ownerSpokeLocked(id, now)
	b.ownerRoundsSeenLocked([]proto.Session{row}, now)
	if b.holdLocked(id, msg, now, false) <= 0 {
		t.Fatal("new owner input must close the gate again")
	}
}

// The supervision message itself (deliverDigest): held for the owner in an idle conversation, it waits on a decision
// exactly when one of its signals does, also once a later signal merged into the one still queued, and its
// relayDecisionMax then counts from that merge.
func TestSupervisionMessageWaitsOnADecisionByItsSignals(t *testing.T) {
	presenceTimes(t, time.Hour, time.Hour)
	s, f := newQuietService(t)
	stopHolds(t, s)
	ctx := context.Background()
	var ids []string
	for _, title := range []string{"one", "two"} {
		todo, err := s.createTodo(ctx, title, "do "+title, "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, todo.ID, "conv1", []string{"merged"}, 0)
		ids = append(ids, todo.ID)
	}
	if _, _, err := s.updateSupervision(ctx, ids[0], func(v *Supervision) bool { v.State = reviewPending; return true }); err != nil {
		t.Fatal(err)
	}
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	s.signal(superviseSignal{Todo: ids[0], Kind: sigReview, Key: "1", Detail: "looks finished"})
	waitFor(t, "the supervision message to queue", func() bool { return s.queuedFor("conv1") == 1 })
	first := queuedRelays(s, "conv1")[0]
	if first.Tool != superviseTool || first.Urgent || first.rank() != relayRankOther || f.sentTo("conv1") != 0 {
		t.Fatalf("a review alone: %+v, %d sent", first, f.sentTo("conv1"))
	}
	s.signal(superviseSignal{Todo: ids[1], Kind: sigFailed, Key: "x", Detail: "its computer is offline"})
	waitFor(t, "the failed start to merge in", func() bool {
		q := queuedRelays(s, "conv1")
		return len(q) == 1 && q[0].Urgent && q[0].At.After(first.QueuedAt)
	})
	merged := queuedRelays(s, "conv1")[0]
	if merged.rank() != relayRankDecision || !merged.decisionSince().After(first.QueuedAt) || !merged.QueuedAt.Equal(first.QueuedAt) || f.sentTo("conv1") != 0 {
		t.Fatalf("merged: rank %d, waits on its decision since %s, queued %s (the first %s), %d sent", merged.rank(), merged.decisionSince(), merged.QueuedAt, first.QueuedAt, f.sentTo("conv1"))
	}
}

// A supervision message with a failed start goes straight to the queue as one that waits on a decision.
func TestSupervisionMessageWithADecisionIsQueuedUrgent(t *testing.T) {
	presenceTimes(t, time.Hour, time.Hour)
	s, f := newQuietService(t)
	stopHolds(t, s)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "one", "do one", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "conv1", []string{"merged"}, 0)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	s.signal(superviseSignal{Todo: todo.ID, Kind: sigFailed, Key: "x", Detail: "its computer is offline"})
	waitFor(t, "the supervision message to queue", func() bool { return s.queuedFor("conv1") == 1 })
	if q := queuedRelays(s, "conv1"); !q[0].Urgent || q[0].rank() != relayRankDecision || f.sentTo("conv1") != 0 {
		t.Fatalf("queued: %+v, %d sent", q[0], f.sentTo("conv1"))
	}
}

// conversation_send to an idle conversation the owner is talking in: queued, the sender is told why, and it goes in
// when the hold ends.
func TestConversationSendWaitsForTheOwner(t *testing.T) {
	presenceTimes(t, 300*time.Millisecond, time.Hour)
	ownerTurnTimes(t, 300*time.Millisecond, time.Hour)
	s, f := newQuietService(t)
	stopHolds(t, s)
	ctx := context.Background()
	f.known["conv2"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking, Title: "Research"})
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	out, err := s.toolConversationSend(ctx, "conv2", json.RawMessage(`{"id":"conv1","text":"the numbers are in"}`))
	if err != nil || !strings.Contains(out, "has messages waiting") || !strings.Contains(out, "queued (1 waiting)") {
		t.Fatalf("result %q, %v", out, err)
	}
	if q, sent := s.queuedFor("conv1"), f.sentTo("conv1"); q != 1 || sent != 0 {
		t.Fatalf("while the owner talks: %d queued, %d sent", q, sent)
	}
	waitFor(t, "the message once the owner is quiet", func() bool { return f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0 })
	if n := f.notices()[0]; !strings.Contains(n, "the numbers are in") {
		t.Fatalf("delivered:\n%s", n)
	}
	// The owner is quiet: the next one goes straight in.
	out, err = s.toolConversationSend(ctx, "conv2", json.RawMessage(`{"id":"conv1","text":"one more"}`))
	if err != nil || strings.Contains(out, "queued") || f.sentTo("conv1") != 2 {
		t.Fatalf("after the hold: %q, %v, %d sent", out, err, f.sentTo("conv1"))
	}
}

// A message that could not go in (its delivery failed) holds up nothing but itself: the next drain takes another one
// first, whatever its rank, and the one after tries it again.
func TestAMessageThatCannotGoDoesNotBlockTheQueue(t *testing.T) {
	s, f := newQuietService(t)
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	at := time.Now().UTC()
	s.queueRelay("conv1", relayMsg{From: "t1", Tool: noticeTool, State: "done", Text: "report-1", At: at})
	s.queueRelay("conv1", relayMsg{From: "t2", Tool: noticeTool, State: "failed", Text: "decision-1", At: at})
	draining := func() bool {
		s.relays.mu.Lock()
		defer s.relays.mu.Unlock()
		return s.relays.draining["conv1"]
	}
	f.mu.Lock()
	f.failAssistant = errors.New("the launcher did not start")
	f.mu.Unlock()
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the failed delivery", func() bool {
		s.relays.mu.Lock()
		defer s.relays.mu.Unlock()
		return s.relays.stuck["conv1"].Text == "decision-1"
	})
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	if s.queuedFor("conv1") != 2 || draining() {
		t.Fatalf("after the failure: %d queued", s.queuedFor("conv1"))
	}
	for i := range 2 {
		s.drainRelays("server", []proto.Session{idle})
		waitFor(t, "the next message", func() bool { return f.sentTo("conv1") == i+1 && !draining() })
	}
	if n := f.notices(); !strings.Contains(n[0], "report-1") || !strings.Contains(n[1], "decision-1") || s.queuedFor("conv1") != 0 {
		t.Fatalf("went in as %q, %d left", n, s.queuedFor("conv1"))
	}
}

// A follow-up or scheduled task that runs in a conversation the owner is talking in waits as well: it stays due,
// nothing of it is consumed or recorded, and it runs when the hold ends. "Run now" and a task's first daily run are
// not held, and no run waits more than relayDecisionMax past its time.
func TestScheduledRunWaitsForTheOwner(t *testing.T) {
	presenceTimes(t, 300*time.Millisecond, time.Hour)
	s, f := newQuietService(t)
	ctx := context.Background()
	due := time.Now().Add(-time.Second)
	setTasks(s, schedule.Task{ID: "fu_1", Title: "look again", Prompt: "look at the build again", Repeat: schedule.RepeatOnce, At: due, Enabled: true,
		MachineID: "server", SessionID: "conv1"})
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	now := time.Now()
	s.schedule().RunDue(ctx, now)
	s.schedule().SchedState().Inflight.Wait()
	if task, _ := taskByID(s, "fu_1"); !task.Enabled || !task.LastRun.IsZero() || f.sentTo("conv1") != 0 {
		t.Fatalf("while the owner talks: %+v, %d sent", task, f.sentTo("conv1"))
	}
	if next := s.schedule().NextDue(ctx, now); !next.After(now) || next.After(now.Add(300*time.Millisecond)) {
		t.Fatalf("looked at again %s after now, want when the hold ends", next.Sub(now))
	}
	s.ownerRoundsSeen([]proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}}) // a running round holds it too (#25748)
	s.ownerRoundsSeen([]proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}})    // until the node shows it ended
	waitFor(t, "the owner's hold to end", func() bool { return len(s.ownersPresent(time.Now())) == 0 })
	s.schedule().RunDue(ctx, time.Now())
	s.schedule().SchedState().Inflight.Wait()
	if task, _ := taskByID(s, "fu_1"); task.Enabled || f.sentTo("conv1") != 1 {
		t.Fatalf("after the hold: %+v, %d sent", task, f.sentTo("conv1"))
	}

	// The hold itself, at the real times.
	presenceTimes(t, 2*time.Minute, 5*time.Minute)
	at := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	present := map[string]time.Time{"conv1": at.Add(-30 * time.Second), "own1": at.Add(-30 * time.Second)}
	for _, tc := range []struct {
		name string
		t    schedule.Task
		due  time.Time
		want time.Duration
	}{
		{"into the conversation the owner talks in", schedule.Task{SessionID: "conv1"}, at, 90 * time.Second},
		{"into its own conversation the owner talks in", schedule.Task{RunSessionID: "own1"}, at, 90 * time.Second},
		{"fresh recurring task does not interrupt its source", schedule.Task{SessionID: "conv1", Repeat: schedule.RepeatInterval, FreshEachRun: true}, at, 0},
		{"one-off still waits for its source", schedule.Task{SessionID: "conv1", Repeat: schedule.RepeatOnce, FreshEachRun: true}, at, 90 * time.Second},
		{"due 4 minutes ago: one more", schedule.Task{SessionID: "conv1"}, at.Add(-4 * time.Minute), time.Minute},
		{"due 5 minutes ago: it runs", schedule.Task{SessionID: "conv1"}, at.Add(-5 * time.Minute), 0},
		{"into another conversation", schedule.Task{SessionID: "conv9"}, at, 0},
		{"into a new conversation", schedule.Task{}, at, 0},
	} {
		if got := s.relays.timings().runHold(present, tc.t, tc.due, at); got != tc.want {
			t.Errorf("%s: held %s, want %s", tc.name, got, tc.want)
		}
	}
}

// Within ownerPresentFor of the owner's message nothing from the system goes into the conversation, idle as it is;
// when the hold ends it goes in on its own, with no change of the machine's list.
func TestSystemMessagesWaitWhileTheOwnerTalks(t *testing.T) {
	presenceTimes(t, 300*time.Millisecond, time.Hour)
	ownerTurnTimes(t, 300*time.Millisecond, time.Hour)
	s, f := newQuietService(t)
	stopHolds(t, s)
	ctx := context.Background()
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	s.relayOrQueue(ctx, "conv1", relayMsg{From: "c2", FromTitle: "Research", Tool: "conversation_send", Text: "from another chat", At: time.Now().UTC()})
	if q, sent := s.queuedFor("conv1"), f.sentTo("conv1"); q != 1 || sent != 0 {
		t.Fatalf("while the owner talks: %d queued, %d sent", q, sent)
	}
	s.drainRelays("server", []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}})
	waitFor(t, "the held message's timer", func() bool {
		s.relays.mu.Lock()
		defer s.relays.mu.Unlock()
		return s.relays.holds["conv1"] != nil
	})
	if sent := f.sentTo("conv1"); sent != 0 {
		t.Fatalf("a change of the list delivered %d held message(s)", sent)
	}
	waitFor(t, "the held message once the owner is quiet", func() bool { return f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0 })
	// The owner is quiet: the next one goes straight in.
	s.relayOrQueue(ctx, "conv1", relayMsg{From: "c2", FromTitle: "Research", Tool: "conversation_send", Text: "again", At: time.Now().UTC()})
	if sent := f.sentTo("conv1"); sent != 2 {
		t.Fatalf("after the hold: %d sent", sent)
	}
}

// A task's message that would have gone straight into the idle main conversation waits for the owner as well: it is
// queued, shown waiting, and goes in when the hold ends.
func TestTaskMessageToAnIdleConversationWaitsForTheOwner(t *testing.T) {
	presenceTimes(t, 400*time.Millisecond, time.Hour)
	ownerTurnTimes(t, 400*time.Millisecond, time.Hour)
	s, f := newQuietService(t)
	stopHolds(t, s)
	f.judge = `{"verdict":"done","reason":"done"}`
	startedTask(t, s, f)
	s.UserSpoke(context.Background(), SessionRef{MachineID: "server", SessionID: "conv1"})
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "finished the work", 0)
	waitFor(t, "the message to queue", func() bool { return s.queuedFor("conv1") == 1 })
	if n := f.notices(); len(n) != 0 {
		t.Fatalf("sent while the owner talks: %q", n)
	}
	waitFor(t, "the message once the owner is quiet", func() bool { return len(f.notices()) == 1 && s.queuedFor("conv1") == 0 })
	if n := f.notices()[0]; !strings.Contains(n, "finished the work") {
		t.Fatalf("message:\n%s", n)
	}
}

// A conversation the owner did not speak in is not held: only the one they talk in.
func TestPresenceHoldsOnlyTheConversationSpokenIn(t *testing.T) {
	presenceTimes(t, time.Hour, time.Hour)
	s, f := newQuietService(t)
	stopHolds(t, s)
	ctx := context.Background()
	f.known["lead1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "lead1"})
	msg := relayMsg{From: "c2", FromTitle: "Research", Tool: "conversation_send", Text: "hello", At: time.Now().UTC()}
	s.relayOrQueue(ctx, "conv1", msg)
	s.relayOrQueue(ctx, "lead1", msg)
	if a, b := f.sentTo("conv1"), f.sentTo("lead1"); a != 1 || b != 0 {
		t.Fatalf("sent %d to the main conversation and %d to the leader the owner talks in", a, b)
	}
}

// Every rank waits for an active owner turn and is eligible immediately after it ends.
func TestRelayHoldEndsWithOwnerTurn(t *testing.T) {
	presenceTimes(t, 2*time.Minute, 5*time.Minute)
	b := &relayBook{st: relayState{Queue: map[string][]relayMsg{}}}
	bindRelayTimings(t, b)
	now := time.Now()
	b.ownerSpokeLocked("conv1", now.Add(-30*time.Second))
	// While the owner's round is on, the gate holds every rank alike until its safety limit; the owner's own answer
	// and another conversation are not held (#6394).
	gateWait := ownerTurnStartWait - 30*time.Second
	for _, tc := range []struct {
		name string
		msg  relayMsg
		want time.Duration
	}{
		{"an ordinary message waits out the owner's round", relayMsg{Tool: "conversation_send", At: now.Add(-10 * time.Minute)}, gateWait},
		{"a fresh decision waits just as long", relayMsg{Tool: superviseTool, Urgent: true, At: now}, gateWait},
		{"a decision past the old five-minute cap still waits", relayMsg{Tool: askAnswerTool, At: now.Add(-5 * time.Minute)}, gateWait},
		{"the owner's own answer is not held", relayMsg{Tool: askAnswerTool, Owner: true, At: now}, 0},
	} {
		if got := b.holdLocked("conv1", tc.msg, now, false); got != tc.want {
			t.Errorf("%s: held %s, want %s", tc.name, got, tc.want)
		}
	}
	if got := b.holdLocked("other", relayMsg{Tool: "conversation_send", At: now}, now, false); got != 0 {
		t.Fatalf("a conversation the owner did not speak in is held %s", got)
	}
	// A round seen working moves the gate to its hard cap; a list showing it stopped releases the gate.
	b.ownerRoundsSeenLocked([]proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}}, now)
	if got := b.holdLocked("conv1", relayMsg{Tool: "conversation_send"}, now, false); got != ownerTurnMax-30*time.Second {
		t.Fatalf("the working round is held %s, want the hard cap", got)
	}
	b.ownerRoundsSeenLocked([]proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}, now)
	if got := b.holdLocked("conv1", relayMsg{Tool: "conversation_send"}, now, false); got != 0 {
		t.Fatalf("after the round a relay is held %s, want no silence delay", got)
	}
	// No rank has a presence hold after the round ends.
	for _, msg := range []relayMsg{
		{Tool: "conversation_send", At: now},
		{Tool: superviseTool, Urgent: true, At: now},
		{Tool: askAnswerTool, At: now},
		{Tool: noticeTool, State: "needs", At: now},
	} {
		if got := b.holdLocked("conv1", msg, now, false); got != 0 {
			t.Errorf("%s: held %s after the round, want 0", msg.Tool, got)
		}
	}
	if got := b.holdLocked("other", relayMsg{Tool: "conversation_send", At: now}, now, false); got != 0 {
		t.Fatalf("a conversation the owner did not speak in is held %s", got)
	}
	// The pick skips what is held and says how long until the first may go.
	b.st.Queue["conv1"] = []relayMsg{
		{Tool: "conversation_send", Text: "other", At: now},
		{Tool: superviseTool, Urgent: true, Text: "soon", At: now.Add(-4 * time.Minute)},
	}
	if i, wait := b.pickLocked("conv1", false, now, false); i != 1 || wait != 0 {
		t.Fatalf("pick %d, wait %s", i, wait)
	}
	if i, wait := b.pickLocked("conv1", false, now.Add(time.Minute), false); i != 1 || wait != 0 {
		t.Fatalf("after the decision's hold: pick %d, wait %s", i, wait)
	}
	b.frontLocked("conv1", 1)
	if q := b.st.Queue["conv1"]; q[0].Text != "soon" || q[1].Text != "other" {
		t.Fatalf("the picked message is not at the head: %+v", q)
	}
}

// End to end: while the owner's round runs, even a decision that has waited its time stays queued; once the round is
// seen over, the decision goes in first by rank and the ordinary message waits (#6394).
func TestDecisionGoesInWhileTheOwnerKeepsTalking(t *testing.T) {
	presenceTimes(t, time.Hour, 150*time.Millisecond)
	ownerTurnTimes(t, time.Hour, time.Hour)
	s, f := newQuietService(t)
	stopHolds(t, s)
	ctx := context.Background()
	session := func(status string) proto.Session {
		return proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: status}
	}
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	s.relayOrQueue(ctx, "conv1", relayMsg{From: "c2", FromTitle: "Research", Tool: "conversation_send", Text: "ordinary", At: time.Now().UTC()})
	s.relayOrQueue(ctx, "conv1", relayMsg{From: "t1", Tool: askAnswerTool, Text: "the late answer", At: time.Now().UTC()})
	if q, sent := s.queuedFor("conv1"), f.sentTo("conv1"); q != 2 || sent != 0 {
		t.Fatalf("at first: %d queued, %d sent", q, sent)
	}
	// Move the queued messages past the old 150 ms decision cap, without a wall-clock sleep. The owner's round must
	// hold both until its own round is seen over.
	s.relays.mu.Lock()
	for i := range s.relays.st.Queue["conv1"] {
		m := &s.relays.st.Queue["conv1"][i]
		m.At = m.At.Add(-time.Second)
		m.QueuedAt = m.QueuedAt.Add(-time.Second)
	}
	s.relays.mu.Unlock()
	s.drainRelays("server", []proto.Session{session(proto.StatusIdle)})
	if sent := f.sentTo("conv1"); sent != 0 {
		t.Fatalf("the gate let %d message(s) in while the owner's round ran", sent)
	}
	// The round runs, then ends: the next drain takes the decision first.
	s.setSessions("server", []proto.Session{session(proto.StatusWorking)})
	waitFor(t, "the round shown working", func() bool {
		s.relays.mu.Lock()
		defer s.relays.mu.Unlock()
		return s.relays.ownerTurns["conv1"].working
	})
	s.setSessions("server", []proto.Session{session(proto.StatusIdle)})
	waitFor(t, "the decision after the round", func() bool {
		return len(f.notices()) == 1 && s.queuedFor("conv1") == 1
	})
	if n := f.notices(); len(n) != 1 || !strings.Contains(n[0], "the late answer") || s.queuedFor("conv1") != 1 {
		t.Fatalf("sent %q, %d still queued", n, s.queuedFor("conv1"))
	}
}

// A supervision message or task notice that takes a queued one's place has waited since the first queued, for its
// hold and for its queue wait alike; one that only now waits on a decision counts its hold from now, and its queue
// wait still from when the first queued.
func TestReplacedQueuedMessageKeepsItsWait(t *testing.T) {
	presenceTimes(t, 2*time.Minute, 5*time.Minute)
	s, _ := newQuietService(t)
	first := time.Now().Add(-4 * time.Minute).UTC()
	s.queueRelay("conv1", relayMsg{From: superviseTool, Tool: superviseTool, Urgent: true, Text: "one"})
	s.queueRelay("conv1", relayMsg{From: "t1", Tool: noticeTool, State: "needs", Text: "needs"})
	s.queueRelay("conv1", relayMsg{From: "t2", Tool: noticeTool, State: "done", Text: "done"})
	s.relays.mu.Lock()
	for i := range s.relays.st.Queue["conv1"] {
		s.relays.st.Queue["conv1"][i].QueuedAt = first // they queued 4 minutes ago
	}
	s.relays.mu.Unlock()
	before := time.Now()
	if !s.replaceQueuedSupervise("conv1", relayMsg{From: superviseTool, Tool: superviseTool, Urgent: true, Text: "both", At: before.UTC()}) {
		t.Fatal("not replaced")
	}
	if !s.replaceQueuedNotice("conv1", relayMsg{From: "t1", Tool: noticeTool, State: "failed", Text: "failed", At: before.UTC()}) {
		t.Fatal("notice not replaced")
	}
	if !s.replaceQueuedNotice("conv1", relayMsg{From: "t2", Tool: noticeTool, State: "needs", Text: "now needs", At: before.UTC()}) {
		t.Fatal("second notice not replaced")
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.st.Queue["conv1"]
	if len(q) != 3 || q[0].Text != "both" || !q[0].Urgent || q[1].Text != "failed" || q[2].Text != "now needs" {
		t.Fatalf("queue: %+v", q)
	}
	for i, m := range q {
		if !m.QueuedAt.Equal(first) || m.Depth != i+1 {
			t.Fatalf("message %d lost when the first queued (its queue wait): %+v", i, m)
		}
	}
	if !q[0].decisionSince().Equal(first) || !q[1].decisionSince().Equal(first) {
		t.Fatalf("a decision that replaced a decision counts from %s and %s, want %s", q[0].decisionSince(), q[1].decisionSince(), first)
	}
	if since := q[2].decisionSince(); since.Before(before.Add(-time.Second)) || since.After(time.Now()) {
		t.Fatalf("a message that only now waits on a decision counts from %s, want now", since)
	}
	// Once the owner turn ends, neither replacement waits for owner silence.
	now := time.Now()
	b.ownerSpokeLocked("conv1", now)
	delete(b.ownerTurns, "conv1")
	if h := b.holdLocked("conv1", q[1], now, false); h != 0 {
		t.Fatalf("the replaced decision is held %s after the turn, want 0", h)
	}
	if h := b.holdLocked("conv1", q[2], now, false); h != 0 {
		t.Fatalf("the new decision is held %s after the turn, want 0", h)
	}
	// A notice that waits on nothing any more takes its place: no decision time is left behind.
	if got := (relayMsg{Tool: noticeTool, State: "done"}).replacing(q[2], now); !got.DecisionAt.IsZero() || !got.QueuedAt.Equal(first) {
		t.Fatalf("an outcome that replaced a decision: %+v", got)
	}
}

func TestUnresolvedSupervisionHeadBlocksLaterReplacement(t *testing.T) {
	for _, tc := range []struct {
		name      string
		doubtful  bool
		withdrawn bool
	}{{"doubtful", true, false}, {"withdrawn", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newQuietService(t)
			head := relayMsg{From: superviseTool, Tool: superviseTool, Text: "original", Withdrawn: tc.withdrawn}
			if tc.doubtful {
				head.DoubtedAt = time.Now().UTC()
			}
			s.queueRelay("conv1", head)
			s.queueRelay("conv1", relayMsg{From: superviseTool, Tool: superviseTool, Text: "later"})
			before := append([]relayMsg(nil), s.relays.st.Queue["conv1"]...)
			if s.replaceQueuedSupervise("conv1", relayMsg{From: superviseTool, Tool: superviseTool, Text: "merged replacement"}) {
				t.Fatal("a later message was replaced while the original send's outcome stayed unresolved")
			}
			got := s.relays.st.Queue["conv1"]
			if len(got) != len(before) || got[0] != before[0] || got[1] != before[1] {
				t.Fatalf("queue changed while the original send's outcome stayed unresolved: %+v", got)
			}
		})
	}
}

// The queue wait (#4924) of a message held for the owner in an idle conversation is the whole hold: from when it
// queued to when it went in.
func TestQueueWaitOfAHeldMessage(t *testing.T) {
	presenceTimes(t, 300*time.Millisecond, time.Hour)
	ownerTurnTimes(t, 300*time.Millisecond, time.Hour)
	s, f := newQuietService(t)
	stopHolds(t, s)
	ctx := context.Background()
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	queued := time.Now()
	s.relayOrQueue(ctx, "conv1", relayMsg{From: "c2", FromTitle: "Research", Tool: "conversation_send", Text: "held", At: queued.Add(-time.Hour).UTC()})
	if q, sent := s.queuedFor("conv1"), f.sentTo("conv1"); q != 1 || sent != 0 {
		t.Fatalf("while the owner talks: %d queued, %d sent", q, sent)
	}
	if len(availEvents(s, availability.QueueWaitEvent)) != 0 {
		t.Fatal("a queue wait recorded before the message went in")
	}
	waitFor(t, "the held message's queue wait", func() bool { return len(availEvents(s, availability.QueueWaitEvent)) == 1 })
	longest := time.Since(queued).Seconds()
	e := availEvents(s, availability.QueueWaitEvent)[0]
	// From the owner's message to the end of the hold it waited ownerPresentFor, less what passed before it queued.
	if wait, _ := e["wait"].(float64); wait < 0.2 || wait > longest || e["kind"] != proto.SourceConversation || e["depth"] != 1 {
		t.Fatalf("queue wait %v, want between 0.2 and %.2f seconds", e, longest)
	}
	// One that goes straight in once the owner is quiet waited in no queue.
	s.relayOrQueue(ctx, "conv1", relayMsg{From: "c2", FromTitle: "Research", Tool: "conversation_send", Text: "straight in", At: time.Now().UTC()})
	if n := len(availEvents(s, availability.QueueWaitEvent)); f.sentTo("conv1") != 2 || n != 1 {
		t.Fatalf("%d sent, %d queue waits", f.sentTo("conv1"), n)
	}
}

// A message that goes in ahead of earlier ones by its rank records its own queue wait and the queue's length when
// it was added; those it passed record theirs when they go in, the longer for it.
func TestQueueWaitOfReRankedMessages(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ages  [3]time.Duration
		order [3]int
	}{
		{"ranked before aging", [3]time.Duration{3 * time.Minute, 2 * time.Minute, time.Minute}, [3]int{2, 1, 0}},
		{"owner answer before aged routine", [3]time.Duration{30 * time.Minute, 20 * time.Minute, 10 * time.Minute}, [3]int{2, 0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			s.queueRelay("conv1", relayMsg{From: "c2", FromTitle: "Research", Tool: "conversation_send", Text: "ordinary"})
			s.queueRelay("conv1", relayMsg{From: "t1", Tool: noticeTool, State: "done", Text: "report"})
			s.queueRelay("conv1", relayMsg{From: "t4", Tool: askAnswerTool, Text: "answer"})
			now := time.Now().UTC()
			s.relays.mu.Lock()
			for i, ago := range tc.ages {
				s.relays.st.Queue["conv1"][i].QueuedAt = now.Add(-ago)
			}
			s.relays.mu.Unlock()
			idle := []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
			for i := range 3 {
				s.drainRelays("server", idle)
				waitFor(t, "the next queue wait", func() bool { return len(availEvents(s, availability.QueueWaitEvent)) == i+1 })
			}
			notices := f.notices()
			if len(notices) != 3 {
				t.Fatalf("went in as %q", notices)
			}
			names := [3]string{"ordinary", "report", "answer"}
			kinds := [3]string{proto.SourceConversation, roundNotice, roundNotice}
			for i, selected := range tc.order {
				if !strings.Contains(notices[i], names[selected]) {
					t.Fatalf("message %d is %q, want %s", i, notices[i], names[selected])
				}
				e := availEvents(s, availability.QueueWaitEvent)[i]
				want := tc.ages[selected].Seconds()
				if wait, _ := e["wait"].(float64); e["kind"] != kinds[selected] || e["depth"] != selected+1 || wait < want || wait > want+30 {
					t.Fatalf("queue wait %d is %v, want kind %s depth %d wait %.0f", i, e, kinds[selected], selected+1, want)
				}
			}
		})
	}
}

// A restart restores the queue and recent activity, but activity alone does not defer delivery.
func TestHeldRelaysSurviveARestart(t *testing.T) {
	presenceTimes(t, time.Hour, time.Hour)
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	stopHolds(t, s)
	ctx := context.Background()
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	s.relayOrQueue(ctx, "conv1", relayMsg{From: "c2", FromTitle: "Research", Tool: "conversation_send", Text: "held", At: time.Now().UTC()})
	if s.queuedFor("conv1") != 1 {
		t.Fatal("not held")
	}
	restarted := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	setSettings(t, restarted, func(v *Settings) { v.Main = "conv1" })
	stopHolds(t, restarted)
	if restarted.queuedFor("conv1") != 1 || restarted.relays.st.Spoke["conv1"].IsZero() {
		t.Fatalf("restored: %d queued, spoke %v", restarted.queuedFor("conv1"), restarted.relays.st.Spoke)
	}
	restarted.drainHeldRelays(ctx, time.Now())
	waitFor(t, "the held message after the restart", func() bool { return f.sentTo("conv1") == 1 && restarted.queuedFor("conv1") == 0 })
}

// The stored shape: what the last version wrote reads as before, a message without the new fields writes none of
// them, and the last version (which does not know them) reads what this one writes.
func TestRelayStateReadsAcrossVersions(t *testing.T) {
	old := `{"queue":{"conv1":[{"from":"c2","from_title":"Research","tool":"conversation_send","text":"hi","hop":1,"at":"2026-11-01T00:00:00Z"}]},"hops":{"conv1":{"hop":1,"at":"2026-11-01T00:00:00Z"}}}`
	var rs relayState
	if err := json.Unmarshal([]byte(old), &rs); err != nil {
		t.Fatal(err)
	}
	if q := rs.Queue["conv1"]; len(q) != 1 || q[0].Text != "hi" || q[0].Urgent || rs.Spoke != nil {
		t.Fatalf("read: %+v", rs)
	}
	out, err := json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"urgent", "spoke", "decision_at", "handover", "answers", "handed"} {
		if strings.Contains(string(out), field) {
			t.Fatalf("new fields written for a queue that has none: %s", out)
		}
	}
	rs.Queue["conv1"][0].Urgent = true
	rs.Queue["conv1"][0].Handover, rs.Queue["conv1"][0].Answers = "handover_2", "handover_1"
	rs.Spoke = map[string]time.Time{"conv1": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	out, err = json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	// The last version's shape: no urgent, no spoke; unknown fields are skipped.
	var prev struct {
		Queue map[string][]struct {
			From, Tool, Text string
			At               time.Time
		} `json:"queue"`
		Hops map[string]relayHop `json:"hops"`
	}
	if err := json.Unmarshal(out, &prev); err != nil {
		t.Fatal(err)
	}
	if q := prev.Queue["conv1"]; len(q) != 1 || q[0].Text != "hi" || q[0].Tool != "conversation_send" || prev.Hops["conv1"].Hop != 1 {
		t.Fatalf("the last version reads: %+v", prev)
	}
	var back relayState
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if m := back.Queue["conv1"][0]; m.Handover != "handover_2" || m.Answers != "handover_1" || m != rs.Queue["conv1"][0] {
		t.Fatalf("read back: %+v", m)
	}
}

// New high-priority automatic messages must not consume every idle boundary
// ahead of an older ordinary relay. Aging changes rank only, never eligibility.
func TestRelayRankAgingPreventsAutomaticMessageStarvation(t *testing.T) {
	now := time.Now().UTC()
	old := relayMsg{Tool: "conversation_send", At: now, QueuedAt: now}
	b := relayBook{st: relayState{Queue: map[string][]relayMsg{}}}
	for minute := range 8 {
		at := now.Add(time.Duration(minute) * time.Minute)
		urgent := relayMsg{Tool: noticeTool, State: "done", At: at, QueuedAt: at}
		b.st.Queue["conv1"] = []relayMsg{urgent, old}
		want := 0
		if minute >= 5 {
			want = 1
		}
		if got, _ := b.pickLocked("conv1", false, at, false); got != want {
			t.Fatalf("minute %d: picked %d, want %d", minute, got, want)
		}
	}
	owner := relayMsg{Tool: askAnswerTool, Owner: true, At: now.Add(8 * time.Minute)}
	b.st.Queue["conv1"] = []relayMsg{old, owner}
	if got, _ := b.pickLocked("conv1", false, now.Add(8*time.Minute), false); got != 1 {
		t.Fatalf("automatic message overtook the owner's answer: picked %d", got)
	}
	b.st.Queue["conv1"] = []relayMsg{{Tool: noticeTool, State: "done", At: now.Add(8 * time.Minute)}, old}
	b.stuck = map[string]relayMsg{"conv1": old}
	if got, _ := b.pickLocked("conv1", false, now.Add(8*time.Minute), false); got != 1 {
		t.Fatalf("previous failure starved aged eligible message: picked %d", got)
	}
	b.stuck = nil
	old.Due = now.Add(time.Hour)
	b.st.Queue["conv1"][1] = old
	if got, _ := b.pickLocked("conv1", false, now.Add(8*time.Minute), false); got != 0 {
		t.Fatalf("aging bypassed future Due: picked %d", got)
	}
	old.Due = time.Time{}
	old.LookAfter = now.Add(time.Hour)
	b.st.Queue["conv1"][1] = old
	if got, _ := b.pickLocked("conv1", false, now.Add(8*time.Minute), false); got != 0 {
		t.Fatalf("aging bypassed delivery reconciliation: picked %d", got)
	}
	old.LookAfter = time.Time{}
	b.st.Queue["conv1"][1] = old
	b.recordMsgFailedLocked("conv1", old, now.Add(8*time.Minute))
	if got, _ := b.pickLocked("conv1", false, now.Add(8*time.Minute), false); got != 0 {
		t.Fatalf("aging bypassed failure backoff: picked %d", got)
	}
}

func urgentRelayFixture(t *testing.T, targetIdle bool) (*Service, *fakeHub, context.Context) {
	t.Helper()
	presenceTimes(t, time.Hour, time.Hour)
	ownerTurnTimes(t, time.Hour, time.Hour)
	s, f := newQuietService(t)
	stopHolds(t, s)
	f.known["conv2"] = true
	status := proto.StatusWorking
	if targetIdle {
		status = proto.StatusIdle
	}
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: status, Title: "Worker"})
	return s, f, context.Background()
}

func TestConversationSendUrgentPriorityAndInterject(t *testing.T) {
	s, f, ctx := urgentRelayFixture(t, true)
	for _, raw := range []string{
		`{"id":"conv1","text":"bad","priority":"critical"}`,
		`{"id":"conv1","text":"no wake","wake":false,"priority":"urgent"}`,
		`{"id":"conv1","text":"spoof p0","priority":"p0"}`,
		`{"id":"conv1","text":"spoof int","priority":"urgent","interrupt":true}`,
	} {
		if _, err := s.toolConversationSend(ctx, "conv2", json.RawMessage(raw)); err == nil {
			t.Fatalf("expected refusal for %s", raw)
		}
	}
	// Default off: urgent has no standing of its own. The owner's turn in conv2 holds it like any other relay (no
	// relay waits for owner silence after the turn since #27788, but the turn itself is still protected).
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv2"})
	if out, err := s.toolConversationSend(ctx, "conv1", json.RawMessage(`{"id":"conv2","text":"off-urgent","priority":"urgent"}`)); err != nil || !strings.Contains(out, "queued") || f.sentTo("conv2") != 0 {
		t.Fatalf("default-off urgent should wait for the owner's turn: out=%q err=%v sent=%d", out, err, f.sentTo("conv2"))
	}
	// Opt-in: urgent jumps the queue, but without the owner's quote it does not cut into the owner's turn.
	setSettings(t, s, func(v *Settings) { v.UrgentRelay = true })
	if out, err := s.toolConversationSend(ctx, "conv1", json.RawMessage(`{"id":"conv2","text":"on-p0","priority":"p0"}`)); err != nil || !strings.Contains(out, "queued") {
		t.Fatalf("on-p0 send: out=%q err=%v", out, err)
	}
	if sent := f.sentTo("conv2"); sent != 0 {
		t.Fatalf("an unquoted p0 went into the owner's turn: sent=%d", sent)
	}
	// The owner's round runs and ends: the p0 goes in first, ahead of the older default-off message.
	ownerRound := func(status string) {
		sessions := []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			{SessionID: "conv2", MachineID: "server", Assistant: true, Status: status, Title: "Worker"},
		}
		f.setSessions("server", sessions...)
		s.setSessions("server", sessions)
	}
	ownerRound(proto.StatusWorking)
	waitFor(t, "the owner's round seen working", func() bool {
		s.relays.mu.Lock()
		defer s.relays.mu.Unlock()
		return s.relays.ownerTurns["conv2"].working
	})
	if sent := f.sentTo("conv2"); sent != 0 {
		t.Fatalf("delivered during the owner's round: sent=%d", sent)
	}
	ownerRound(proto.StatusIdle)
	waitFor(t, "p0 delivered once the owner's round ends", func() bool { return f.sentTo("conv2") >= 1 })
	if got := f.sentTexts("conv2")[0]; !strings.Contains(got, "on-p0") || !strings.Contains(got, "p0") {
		t.Fatalf("first delivered = %q, want on-p0 with priority banner", got)
	}
	// Opt-in interrupt from main reuses native preemption on a busy target.
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking, Title: "Worker"})
	out, err := s.toolConversationSend(ctx, "conv1", json.RawMessage(`{"id":"conv2","text":"stop and answer","priority":"urgent","interrupt":true}`))
	if err != nil || !strings.Contains(out, "interjecting") {
		t.Fatalf("main urgent interrupt: out=%q err=%v", out, err)
	}
	if p := f.lastSend(t); p["interject_background"] != true || !strings.Contains(p["text"].(string), "stop and answer") {
		t.Fatalf("interject params = %v, want interject_background=true", p)
	}
}

func TestRelayQueueTimeoutAlertOnce(t *testing.T) {
	s, f, ctx := urgentRelayFixture(t, false)
	t0 := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	s.queueRelay("conv2", relayMsg{From: "conv1", FromTitle: "Main", Tool: "conversation_send", Text: "check deploy status", At: t0})
	s.relays.mu.Lock()
	s.relays.st.Queue["conv2"][0].QueuedAt = t0
	s.relays.mu.Unlock()
	s.drainHeldRelays(ctx, t0.Add(30*time.Minute))
	if f.sentTo("conv1") != 0 {
		t.Fatalf("default-off sent %d alerts, want 0", f.sentTo("conv1"))
	}
	five := 5
	setSettings(t, s, func(v *Settings) { v.RelayQueueAlertMinutes = &five })
	s.drainHeldRelays(ctx, t0.Add(4*time.Minute))
	if f.sentTo("conv1") != 0 {
		t.Fatalf("before threshold sent %d alerts, want 0", f.sentTo("conv1"))
	}
	s.drainHeldRelays(ctx, t0.Add(5*time.Minute))
	if f.sentTo("conv1") != 1 {
		t.Fatalf("at threshold sent %d alerts, want 1", f.sentTo("conv1"))
	}
	if !strings.Contains(f.notices()[0], "check deploy status") || !strings.Contains(f.notices()[0], "conv2") {
		t.Fatalf("alert body = %q, want excerpt and target id", f.notices()[0])
	}
	s.drainHeldRelays(ctx, t0.Add(20*time.Minute))
	if f.sentTo("conv1") != 1 {
		t.Fatalf("duplicate alert fired: sent=%d, want 1", f.sentTo("conv1"))
	}
	if !sameRelayHeadContent(relayMsg{From: "conv1", Tool: "conversation_send", Text: "x", At: t0}, relayMsg{From: "conv1", Tool: "conversation_send", Text: "x", At: t0, QueueAlerted: true}) {
		t.Fatal("sameRelayHeadContent must ignore QueueAlerted")
	}
}

func TestRelayTimingScopes(t *testing.T) {
	var a, b, bare relayBook
	ownerTurnTimes(t, 0, time.Hour)
	bindRelayTimings(t, &a)
	t.Run("overlap", func(t *testing.T) {
		bindRelayTimings(t, &b)
		presenceTimes(t, 0, 0)
		ownerTurnTimes(t, 0, 0)
		if b.timings() != (relayTimings{}) || a.timings() != (relayTimings{2 * time.Minute, 5 * time.Minute, 0, time.Hour}) {
			t.Fatal("relay overrides crossed fixture boundaries")
		}
	})
	if bare.timings() != (relayTimings{2 * time.Minute, 5 * time.Minute, time.Minute, 30 * time.Minute}) {
		t.Fatal("production relay timing defaults changed")
	}
}
