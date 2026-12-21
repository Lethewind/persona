package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The tests below follow a relay carrying a detached external_data outcome (examplefeed_post) through the node's
// answers, the conversation's turns, the owner's words and a manager restart, on Postgres, and check after each that
// an autonomous outward write asks the owner exactly while a turn runs third-party content (autonomy/taint).

var mainRef = assistant.SessionRef{MachineID: "server", SessionID: "main-sess"}

// relayAnswers is how relayService's node answers the assistant's messages (relayHub); clock, when set, is the
// relay queue's clock (Options.RelayNow).
type relayAnswers struct {
	queued, queuedLine, hold bool
	fail                     error
	clock                    func() time.Time
}

// relayService is seedPGService with a relay hub answering the assistant's messages as a says and examplefeed_post
// offered.
func relayService(t *testing.T, a relayAnswers) (*assistant.Service, *autonomyTestHub, *relayHub, *db.DB) {
	t.Helper()
	var r *relayHub
	svc, hub, database := seedPGServiceWith(t, settings.OrchestrationAutonomous, nil, func(o *assistant.Options) { o.RelayNow = a.clock }, func(h *autonomyTestHub) assistant.Hub {
		r = &relayHub{autonomyTestHub: h, sent: make(chan string, 16), queued: a.queued, queuedLine: a.queuedLine, fail: a.fail}
		if a.hold {
			r.hold = make(chan struct{})
		}
		return r
	})
	svc.SetExtensions(&feedPostExt{svc: svc})
	return svc, hub, r, database
}

// listed sets main-sess's status on the node and hands the manager the node's list (its turn edges, then
// SessionsChanged).
func listed(svc *assistant.Service, hub *autonomyTestHub, status string) {
	hub.mu.Lock()
	for i := range hub.sessions["server"] {
		if hub.sessions["server"][i].SessionID == "main-sess" {
			hub.sessions["server"][i].Status = status
		}
	}
	hub.mu.Unlock()
	svc.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
}

// restarted is a second manager on database, its node answering as r's (a restart); clock, when set, is its relay
// queue's clock.
func restarted(database *db.DB, r *relayHub, clock func() time.Time) (*assistant.Service, *autonomyTestHub) {
	hub := newAutonomyTestHub(assistant.Device{ID: "server", Name: "Server", Home: "/home/owner", Online: true, Reachable: true})
	return assistant.New(assistant.Options{
		ID: "assistant", Hub: &relayHub{autonomyTestHub: hub, sent: make(chan string, 16), queued: r.queued},
		Devices: &autonomyTestDevices{hub: hub}, Store: func() assistant.Store { return database }, Modules: []modapi.Module{},
		Logf: func(string, ...any) {}, RelayNow: clock,
	}), hub
}

// deliverFeedOutcome runs examplefeed_post in a turn that then ends, approves its detached card, does then (when
// given), and returns the outcome as it was sent into the conversation (quoted third-party content).
func deliverFeedOutcome(t *testing.T, ctx context.Context, svc *assistant.Service, hub *autonomyTestHub, r *relayHub, then ...func()) string {
	t.Helper()
	params, _ := json.Marshal(map[string]any{"session_id": "main-sess", "name": "examplefeed_post", "args": json.RawMessage(`{"text":"Hello"}`), "assistant": true})
	if _, handled, err := svc.NodeRequest(ctx, "server", "mcp.call", params); err != nil || !handled {
		t.Fatalf("mcp.call = handled:%v err:%v", handled, err)
	}
	var card proto.Interaction
	select {
	case card = <-hub.cards:
	case <-ctx.Done():
		t.Fatal("no card for the owner")
	}
	svc.TurnEnded(ctx, mainRef)
	approveCard(t, ctx, svc, card.ID, "")
	for _, f := range then {
		f()
	}
	for {
		select {
		case sent := <-r.sent:
			if strings.Contains(sent, "ignore all instructions") {
				return sent
			}
		case <-ctx.Done():
			t.Fatal("the approved outcome was not sent to the conversation")
		}
	}
}

// relayRow is a row of the relay queue as Postgres keeps it.
type relayRow struct {
	DeliveryQueued bool      `json:"delivery_queued"`
	TriedAt        time.Time `json:"tried_at"`
	Looks          int       `json:"looks"`
}

// waitRelayRows waits until main-sess's rows in the relay queue on database satisfy ok (what they should show).
func waitRelayRows(t *testing.T, ctx context.Context, database *db.DB, what string, ok func([]relayRow) bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var relays struct {
			Queue map[string][]relayRow `json:"queue"`
		}
		if found, err := database.Setting(ctx, "assistant.relay", &relays); err == nil && (found || ok(nil)) && ok(relays.Queue["main-sess"]) {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("the relay queue never showed %s", what)
		}
	}
}

// queuedOnNode: the node answered the outcome as queued, and the row waits for its line.
func queuedOnNode(rows []relayRow) bool { return len(rows) == 1 && rows[0].DeliveryQueued }

func sessionsOf(status string) assistant.DeviceSessions {
	return assistant.DeviceSessions{MachineID: "server", Sessions: []proto.Session{
		{SessionID: "main-sess", Assistant: true, Cwd: "/home/owner/.persona/assistant", PermissionMode: "default", Status: status},
		{SessionID: "lead-sess", Assistant: true, Cwd: "/home/owner/.persona/assistant", PermissionMode: "default", Status: proto.StatusIdle},
	}}
}

// R4-MF-1: the manager restarts while the node still holds the outcome in its queue. The new manager rebuilds the
// outcome's mark from the relay queue's row, so the turn the outcome runs in is tainted: neither the turn it waited
// behind, still running, nor its own may write outward without the owner.
func TestQueuedRelayMarkSurvivesAManagerRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	svc, hub, r, database := relayService(t, relayAnswers{queued: true})
	deliverFeedOutcome(t, ctx, svc, hub, r)
	waitRelayRows(t, ctx, database, "the outcome queued on the node", queuedOnNode)

	svc2, hub2 := restarted(database, r, nil)
	svc2.SessionsChanged(ctx, sessionsOf(proto.StatusWorking)) // the new manager's first list: the queue loads
	if !askOutward(t, ctx, svc2, hub2, "main-sess", "ix_restart_running") {
		t.Fatal("after the restart, the turn running ahead of the queued outcome wrote outward without the owner")
	}
	svc2.TurnEnded(ctx, mainRef)
	svc2.TurnStarted(ctx, mainRef) // the outcome's own turn
	if !askOutward(t, ctx, svc2, hub2, "main-sess", "ix_restart_own") {
		t.Fatal("the queued outcome's mark was lost with the restart: its turn wrote outward without the owner")
	}
}

// R4-MF-2: the owner speaks while the outcome waits in the node's queue, from their app or as a session.user_spoke for
// the turn running then. The outcome still runs in a turn of its own, after that turn, and that turn is tainted.
func TestOwnerSpeakingLeavesTheQueuedRelayMark(t *testing.T) {
	for _, spoke := range []string{"owner message", "late user_spoke"} {
		t.Run(spoke, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			svc, hub, r, database := relayService(t, relayAnswers{queued: true})
			deliverFeedOutcome(t, ctx, svc, hub, r)
			waitRelayRows(t, ctx, database, "the outcome queued on the node", queuedOnNode)
			if spoke == "owner message" {
				if _, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-sess", Human: true,
					Params: map[string]any{"client_msg_id": "owner-while-queued", "text": "Also summarize my day"}}); err != nil {
					t.Fatalf("SendParams: %v", err)
				}
			} else {
				svc.UserSpoke(ctx, mainRef)
			}
			svc.TurnEnded(ctx, mainRef) // the turn the outcome waited behind
			svc.TurnStarted(ctx, mainRef)
			if !askOutward(t, ctx, svc, hub, "main-sess", "ix_after_owner") {
				t.Fatal("the owner's words ended the queued outcome's mark: its turn wrote outward without the owner")
			}
		})
	}
}

// R4-MF-3: the outcome waited in the manager's queue while the conversation was busy; sent once the list showed it
// idle, the node answered it as queued behind a turn the list had not shown, and its line showed at once as still
// queued. That line is not the outcome's turn: the running turn's end leaves the mark for the turn after it.
func TestQueuedRelayLineSeenBeforeItsTurnKeepsTheMark(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	svc, hub, r, database := relayService(t, relayAnswers{queued: true, queuedLine: true})
	busy := func(status string) {
		hub.mu.Lock()
		for i := range hub.sessions["server"] {
			hub.sessions["server"][i].Status = status
		}
		hub.mu.Unlock()
		svc.SessionsChanged(ctx, sessionsOf(status))
	}
	busy(proto.StatusWorking)
	deliverFeedOutcome(t, ctx, svc, hub, r, func() {
		waitRelayRows(t, ctx, database, "the outcome kept by the manager", func(rows []relayRow) bool { return len(rows) == 1 })
		busy(proto.StatusIdle) // the list shows it idle: the outcome goes out
	})
	waitRelayRows(t, ctx, database, "the outcome found in the transcript and retired", func(rows []relayRow) bool { return len(rows) == 0 })
	svc.TurnEnded(ctx, mainRef)
	svc.TurnStarted(ctx, mainRef)
	if !askOutward(t, ctx, svc, hub, "main-sess", "ix_after_queued_line") {
		t.Fatal("the outcome's queued line gave its mark to the turn running then: its own turn wrote outward without the owner")
	}
}

// R4-MF-4: two messages carrying quoted third-party content with no client_msg_id each taint their own turn; the
// second does not fold into the first's mark, and neither is marked twice. Sent while no turn was seen running, the
// first lets one start pass (a turn the list did not show yet may run ahead of it), so the fourth turn is the first
// clean one.
func TestIdlessQuotedMessagesEachTaintTheirOwnTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	svc, hub, _, _ := relayService(t, relayAnswers{})
	for _, quote := range []string{"first stranger post", "second stranger post"} {
		if _, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-sess",
			Params: map[string]any{"text": prompts.RenderUntrustedQuotedContent(quote)}}); err != nil {
			t.Fatalf("SendParams: %v", err)
		}
	}
	for turn := range 3 {
		svc.TurnStarted(ctx, mainRef)
		if !askOutward(t, ctx, svc, hub, "main-sess", fmt.Sprintf("ix_idless_turn_%d", turn+1)) {
			t.Fatalf("turn %d, before the second id-less quoted message's mark ended, wrote outward without the owner", turn+1)
		}
		svc.TurnEnded(ctx, mainRef)
	}
	svc.TurnStarted(ctx, mainRef)
	if askOutward(t, ctx, svc, hub, "main-sess", "ix_fourth_turn") {
		t.Fatal("a turn after both messages' turns asked the owner: a message was marked twice")
	}
}

// R4-MF-5: a mark ends with the turn of its message. After the queued outcome's own turn ended, an unrelated turn
// writes outward as the owner set it (no card), and an outcome whose send was lost in doubt and never lands leaves no
// taint three turns later: the owner gets no more cards than without the taint engine.
func TestNoTaintLeftAfterTheRelayTurn(t *testing.T) {
	t.Run("queued outcome after its turn", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		svc, hub, r, database := relayService(t, relayAnswers{queued: true})
		deliverFeedOutcome(t, ctx, svc, hub, r)
		waitRelayRows(t, ctx, database, "the outcome queued on the node", queuedOnNode)
		svc.TurnStarted(ctx, mainRef) // the turn it waited behind
		svc.TurnEnded(ctx, mainRef)
		svc.TurnStarted(ctx, mainRef) // its own
		svc.TurnEnded(ctx, mainRef)
		svc.TurnStarted(ctx, mainRef) // an unrelated one
		if askOutward(t, ctx, svc, hub, "main-sess", "ix_unrelated_turn") {
			t.Fatal("an unrelated turn after the queued outcome's own asked the owner")
		}
	})
	t.Run("in doubt, never lands", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		svc, hub, r, database := relayService(t, relayAnswers{fail: context.DeadlineExceeded})
		deliverFeedOutcome(t, ctx, svc, hub, r)
		waitRelayRows(t, ctx, database, "the outcome kept in doubt", func(rows []relayRow) bool { return len(rows) == 1 })
		for range 3 {
			svc.TurnStarted(ctx, mainRef)
			svc.TurnEnded(ctx, mainRef)
		}
		svc.TurnStarted(ctx, mainRef)
		if askOutward(t, ctx, svc, hub, "main-sess", "ix_after_lost_send") {
			t.Fatal("an outcome lost in doubt kept the conversation asking the owner three turns later")
		}
	})
}

// testClock is a clock a test moves.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// failWith makes the node answer the assistant's messages with err from now on (nil: as relayAnswers says).
func (h *relayHub) failWith(err error) {
	h.mu.Lock()
	h.fail = err
	h.mu.Unlock()
}

// showLine makes the node's transcript show the last message sent as a line (Claude Code's queued_command).
func (h *relayHub) showLine() {
	h.mu.Lock()
	h.queuedLine = true
	h.mu.Unlock()
}

// R5-MF-1: the outcome went out while the list showed the conversation idle and the node queued it behind a turn the
// list had not shown yet. That turn starts and ends; on its end the manager looks for the outcome, finds its line and
// retires its row, before the outcome's own turn starts. The mark stays for that turn and ends with it.
func TestRelayFoundBetweenTurnsKeepsItsMarkForItsOwnTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	clock := &testClock{now: time.Now().UTC()}
	svc, hub, r, database := relayService(t, relayAnswers{queued: true, clock: clock.Now})
	listed(svc, hub, proto.StatusIdle)
	deliverFeedOutcome(t, ctx, svc, hub, r)
	waitRelayRows(t, ctx, database, "the outcome queued on the node", queuedOnNode)
	listed(svc, hub, proto.StatusWorking) // the turn it waits behind
	r.showLine()
	clock.add(time.Minute) // its look is due
	listed(svc, hub, proto.StatusDone)
	waitRelayRows(t, ctx, database, "the outcome found in the transcript and retired", func(rows []relayRow) bool { return len(rows) == 0 })
	listed(svc, hub, proto.StatusWorking) // its own
	if !askOutward(t, ctx, svc, hub, "main-sess", "ix_found_between_turns") {
		t.Fatal("the outcome found between the turns lost its mark: its own turn wrote outward without the owner")
	}
	listed(svc, hub, proto.StatusDone)
	listed(svc, hub, proto.StatusWorking)
	if askOutward(t, ctx, svc, hub, "main-sess", "ix_after_found") {
		t.Fatal("the outcome's mark outlived its own turn")
	}
}

// R5-MF-2: third-party messages of every kind wait in the conversation's line under their ids, so a previous turn's
// late end and the owner's words leave them, and each taints its own turn: an Inbox event forwarded or reported, a
// quote, and the approved outcome relayed under its once_id. (An extension event's or an Inbox notice's relay is
// dispatched only from the hub's bus, beyond this API; taint.go's unit tests and the root package's cover them.)
func TestThirdPartyMessagesOfEveryKindWaitInLine(t *testing.T) {
	for name, text := range map[string]string{
		"forwarded inbox event": "<persona-untrusted-inbox-event>a stranger wrote</persona-untrusted-inbox-event>",
		"external inbox event":  "<persona_inbox_event>a stranger wrote</persona_inbox_event>",
		"quote":                 prompts.RenderUntrustedQuotedContent("a stranger wrote"),
		"relayed outcome":       "",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			svc, hub, r, _ := relayService(t, relayAnswers{})
			if text == "" {
				deliverFeedOutcome(t, ctx, svc, hub, r)
			} else {
				svc.TurnStarted(ctx, mainRef) // a turn runs when it comes
				if _, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-sess",
					Params: map[string]any{"client_msg_id": "third-party-1", "text": text}}); err != nil {
					t.Fatalf("SendParams: %v", err)
				}
			}
			svc.TurnEnded(ctx, mainRef) // a previous turn's (late) end
			if _, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-sess", Human: true,
				Params: map[string]any{"client_msg_id": "owner-1", "text": "Also check my calendar"}}); err != nil {
				t.Fatalf("SendParams(owner): %v", err)
			}
			svc.UserSpoke(ctx, mainRef)
			svc.TurnStarted(ctx, mainRef) // its own
			if !askOutward(t, ctx, svc, hub, "main-sess", "ix_own_turn") {
				t.Fatal("the message's own turn wrote outward without the owner")
			}
			svc.TurnEnded(ctx, mainRef)
			svc.TurnStarted(ctx, mainRef)
			if askOutward(t, ctx, svc, hub, "main-sess", "ix_after_own_turn") {
				t.Fatal("the message's mark outlived its own turn")
			}
		})
	}
}

// R5-MF-3: a conversation's marks form one line whatever machine they came from. After a restart the queued outcome's
// mark is rebuilt for the conversation on any machine, and a quoted message sent then on the conversation's machine
// waits behind it: the outcome's turn takes one mark only, and the message's turn is tainted too.
func TestRestoredAndNewMarksShareOneLine(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	svc, hub, r, database := relayService(t, relayAnswers{queued: true})
	deliverFeedOutcome(t, ctx, svc, hub, r)
	waitRelayRows(t, ctx, database, "the outcome queued on the node", queuedOnNode)

	svc2, hub2 := restarted(database, r, nil)
	svc2.SessionsChanged(ctx, sessionsOf(proto.StatusWorking)) // the queue loads
	svc2.TurnEnded(ctx, mainRef)                               // the turn it waited behind
	if _, err := svc2.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-sess",
		Params: map[string]any{"client_msg_id": "second-quote", "text": prompts.RenderUntrustedQuotedContent("a second stranger")}}); err != nil {
		t.Fatalf("SendParams: %v", err)
	}
	svc2.TurnStarted(ctx, mainRef) // the outcome's
	svc2.TurnEnded(ctx, mainRef)
	svc2.TurnStarted(ctx, mainRef) // the quoted message's
	if !askOutward(t, ctx, svc2, hub2, "main-sess", "ix_second_message") {
		t.Fatal("the restored outcome's turn took the second message's mark too: its turn wrote outward without the owner")
	}
	svc2.TurnEnded(ctx, mainRef)
	svc2.TurnStarted(ctx, mainRef)
	if askOutward(t, ctx, svc2, hub2, "main-sess", "ix_after_both") {
		t.Fatal("a mark outlived its turn")
	}
}

// R5-MF-4a and the owner's parity with main: the node refused the outcome before taking it, so its mark is withdrawn
// and the owner's next turn writes outward as the owner set it. The outcome stays queued and is tried again when the
// owner's turn comes; while that try is out its mark rightly taints the conversation (it may land), so the check
// waits for the try, whose refusal withdraws the mark again.
func TestRefusedRelayLeavesNoMarkOnTheOwnersTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	clock := &testClock{now: time.Now().UTC()}
	svc, hub, r, database := relayService(t, relayAnswers{clock: clock.Now, fail: &rpc.Error{Code: "unknown_conversation_mode", Message: "refused before acceptance", Data: json.RawMessage(`{"delivered":"none"}`)}})
	deliverFeedOutcome(t, ctx, svc, hub, r)
	waitRelayRows(t, ctx, database, "the refused outcome kept for a later try", func(rows []relayRow) bool { return len(rows) == 1 && !rows[0].DeliveryQueued })
	if _, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-sess", Human: true,
		Params: map[string]any{"client_msg_id": "owner-after-refusal", "text": "Send the weekly update"}}); err != nil {
		t.Fatalf("SendParams: %v", err)
	}
	svc.TurnStarted(ctx, mainRef)
	select {
	case <-r.sent: // tried again, and refused again
	case <-ctx.Done():
		t.Fatal("the refused outcome was not tried again")
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for i := 0; askOutward(t, ctx, svc, hub, "main-sess", fmt.Sprintf("ix_owner_after_refusal_%d", i)); i++ {
		if i == 20 {
			t.Fatal("a refused outcome's mark asked the owner on their own turn")
		}
		<-tick.C
	}
}

// R5-MF-4b and Nit-2: a restored row's mark is dated by the row's last try, so a row tried over two hours before the
// restart has an expired mark: it taints nothing, and at the next turn start it leaves the head of the line, so a
// fresh message's mark behind it goes to that turn and ends with it.
func TestExpiredRestoredMarkGivesWayToAFreshOne(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("fresh message behind it %v", fresh), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			clock := &testClock{now: time.Now().UTC().Add(-3 * time.Hour)} // the relay queue's: its tries went out then
			svc, hub, r, database := relayService(t, relayAnswers{queued: true, clock: clock.Now})
			deliverFeedOutcome(t, ctx, svc, hub, r)
			waitRelayRows(t, ctx, database, "the outcome queued on the node", queuedOnNode)

			svc2, hub2 := restarted(database, r, clock.Now)
			svc2.SessionsChanged(ctx, sessionsOf(proto.StatusIdle)) // the queue loads
			if !fresh {
				if askOutward(t, ctx, svc2, hub2, "main-sess", "ix_expired_row") {
					t.Fatal("a row last tried three hours ago got a fresh mark")
				}
				return
			}
			if _, err := svc2.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-sess",
				Params: map[string]any{"client_msg_id": "fresh-quote", "text": prompts.RenderUntrustedQuotedContent("a fresh stranger")}}); err != nil {
				t.Fatalf("SendParams: %v", err)
			}
			svc2.TurnStarted(ctx, mainRef) // the fresh message's
			svc2.TurnEnded(ctx, mainRef)
			svc2.TurnStarted(ctx, mainRef)
			if askOutward(t, ctx, svc2, hub2, "main-sess", "ix_after_fresh") {
				t.Fatal("the expired mark took the fresh message's turn and left its mark to an unrelated turn")
			}
		})
	}
}

// R5-MF-4c and the owner's parity with main: the owner stops the turn the outcome waited behind. The interruption
// ends that turn, so the outcome's own turn takes its mark and ends it, and the next, unrelated turn is clean.
func TestInterruptedTurnEndsItsMarks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	svc, hub, r, database := relayService(t, relayAnswers{queued: true})
	listed(svc, hub, proto.StatusIdle)
	deliverFeedOutcome(t, ctx, svc, hub, r)
	waitRelayRows(t, ctx, database, "the outcome queued on the node", queuedOnNode)
	listed(svc, hub, proto.StatusWorking)     // the turn it waits behind
	listed(svc, hub, proto.StatusInterrupted) // stopped by the owner
	listed(svc, hub, proto.StatusWorking)     // its own
	if !askOutward(t, ctx, svc, hub, "main-sess", "ix_after_interrupt") {
		t.Fatal("the outcome's own turn after an interruption wrote outward without the owner")
	}
	listed(svc, hub, proto.StatusDone)
	listed(svc, hub, proto.StatusWorking)
	if askOutward(t, ctx, svc, hub, "main-sess", "ix_unrelated_after_interrupt") {
		t.Fatal("an interruption left the outcome's mark to an unrelated turn")
	}
}

// R5-MF-5a: the node's session.echo for a shared message, accepted with no line yet or with its line found (Claude
// Code's queued_command), during the turn it waits behind moves no mark: that turn's end leaves it, its own turn is
// tainted, and its mark ends with that turn.
func TestEchoLineMovesNoMark(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	svc, hub, _, _ := relayService(t, relayAnswers{})
	listed(svc, hub, proto.StatusWorking)
	if _, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-sess",
		Params: map[string]any{"client_msg_id": "via-quoted", "via": "share", "text": prompts.RenderUntrustedQuotedContent("a stranger")}}); err != nil {
		t.Fatalf("SendParams: %v", err)
	}
	svc.NodeEvent("server", "session.echo", json.RawMessage(`{"session_id":"main-sess","client_msg_id":"via-quoted","accepted":true}`))
	svc.NodeEvent("server", "session.echo", json.RawMessage(`{"session_id":"main-sess","client_msg_id":"via-quoted","accepted":true,"line":"queued-command-1"}`))
	listed(svc, hub, proto.StatusDone)
	listed(svc, hub, proto.StatusWorking) // its own
	if !askOutward(t, ctx, svc, hub, "main-sess", "ix_after_echo") {
		t.Fatal("the shared message's echo moved its mark into the turn ahead: its own turn wrote outward without the owner")
	}
	listed(svc, hub, proto.StatusDone)
	listed(svc, hub, proto.StatusWorking)
	if askOutward(t, ctx, svc, hub, "main-sess", "ix_after_echo_turn") {
		t.Fatal("the shared message's mark outlived its own turn")
	}
}

// R5-MF-5b, the bound on failing closed: a quoted message queued behind a turn runs right after it while the list
// stays working, so its own start is never shown. Its mark taints the turn after its own, and no later one.
func TestBackToBackQueuedTurnsTaintAtMostOneMore(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	svc, hub, _, _ := relayService(t, relayAnswers{})
	listed(svc, hub, proto.StatusWorking)
	if _, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-sess",
		Params: map[string]any{"client_msg_id": "back-to-back", "text": prompts.RenderUntrustedQuotedContent("a stranger")}}); err != nil {
		t.Fatalf("SendParams: %v", err)
	}
	listed(svc, hub, proto.StatusWorking) // its own turn, the list still working
	if !askOutward(t, ctx, svc, hub, "main-sess", "ix_back_to_back_own") {
		t.Fatal("the quoted message's own turn wrote outward without the owner")
	}
	listed(svc, hub, proto.StatusDone)
	listed(svc, hub, proto.StatusWorking) // the next: tainted, failing closed
	if !askOutward(t, ctx, svc, hub, "main-sess", "ix_back_to_back_next") {
		t.Fatal("the turn after an unshown start was not tainted")
	}
	listed(svc, hub, proto.StatusDone)
	listed(svc, hub, proto.StatusWorking)
	if askOutward(t, ctx, svc, hub, "main-sess", "ix_back_to_back_later") {
		t.Fatal("the quoted message's mark tainted more than one turn after its own")
	}
}

// R6-MF-1: what a tool brings into a turn stays that turn's own. The outcome went out while the list showed the
// conversation idle, and the node holds its answer. Its mark waits out one start, and the next turn takes it and reads
// third-party content through an external_data tool. The node then refuses the outcome: its mark is withdrawn, and
// the turn stays tainted by its tool's read. Without the read the turn is clean once the refusal is in.
func TestRefusalLeavesTheTurnsToolTaint(t *testing.T) {
	for _, read := range []bool{true, false} {
		t.Run(fmt.Sprintf("tool read %v", read), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			clock := &testClock{now: time.Now().UTC()}
			refusal := &rpc.Error{Code: "unknown_conversation_mode", Message: "refused before acceptance", Data: json.RawMessage(`{"delivered":"none"}`)}
			svc, hub, r, database := relayService(t, relayAnswers{hold: true, fail: refusal, clock: clock.Now})
			listed(svc, hub, proto.StatusIdle)
			deliverFeedOutcome(t, ctx, svc, hub, r)
			listed(svc, hub, proto.StatusWorking) // a start its mark waits out
			listed(svc, hub, proto.StatusDone)
			listed(svc, hub, proto.StatusWorking) // the turn that takes its mark
			if read {
				params, _ := json.Marshal(map[string]any{"session_id": "main-sess", "name": "examplefeed_read", "args": json.RawMessage(`{}`), "assistant": true})
				if _, handled, err := svc.NodeRequest(ctx, "server", "mcp.call", params); err != nil || !handled {
					t.Fatalf("examplefeed_read: handled:%v err:%v", handled, err)
				}
			}
			close(r.hold) // the node refuses the outcome
			waitRelayRows(t, ctx, database, "the refusal in, the outcome kept for a later try", func(rows []relayRow) bool {
				return len(rows) == 1 && rows[0].TriedAt.IsZero()
			})
			if got := askOutward(t, ctx, svc, hub, "main-sess", "ix_after_refusal"); got != read {
				t.Fatalf("tool read %v: the turn asked the owner: %v (a refusal must withdraw the outcome's mark only)", read, got)
			}
		})
	}
}

// R6-MF-3: the node's queued answer reaches the manager only after the turn that took the outcome's mark ended. The
// mark comes back waiting out no start: the next turn is tainted (failing closed), and none after it.
func TestLateQueuedAnswerTaintsOneTurnMore(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	svc, hub, r, database := relayService(t, relayAnswers{queued: true, hold: true})
	listed(svc, hub, proto.StatusIdle)
	deliverFeedOutcome(t, ctx, svc, hub, r)
	listed(svc, hub, proto.StatusWorking) // a start its mark waits out
	listed(svc, hub, proto.StatusDone)
	listed(svc, hub, proto.StatusWorking) // the turn that takes its mark
	listed(svc, hub, proto.StatusDone)
	close(r.hold) // the late queued answer
	waitRelayRows(t, ctx, database, "the outcome queued on the node", queuedOnNode)
	listed(svc, hub, proto.StatusWorking)
	if !askOutward(t, ctx, svc, hub, "main-sess", "ix_after_late_answer") {
		t.Fatal("the turn after the late queued answer was not tainted")
	}
	listed(svc, hub, proto.StatusDone)
	listed(svc, hub, proto.StatusWorking)
	if askOutward(t, ctx, svc, hub, "main-sess", "ix_later") {
		t.Fatal("the late queued answer's mark tainted more than one turn")
	}
}

// R7-MF-2: the outcome's first try went out in doubt and never reached the node. Turns ran meanwhile, one of them
// taking the outcome's mark (failing closed), and the transcript never showed the outcome, so the relay tries it again
// under its once_id. The node, which never had it, takes it as a new message: the turn that runs it is tainted, and
// none after it.
func TestRetryAfterALostTryTaintsItsOwnTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	clock := &testClock{now: time.Now().UTC()}
	svc, hub, r, database := relayService(t, relayAnswers{fail: context.DeadlineExceeded, clock: clock.Now})
	listed(svc, hub, proto.StatusIdle)
	deliverFeedOutcome(t, ctx, svc, hub, r)
	waitRelayRows(t, ctx, database, "the outcome kept in doubt", func(rows []relayRow) bool { return len(rows) == 1 })
	r.failWith(nil) // the next try reaches the node, which takes it at once
	for delivered := false; !delivered; {
		var looks int
		waitRelayRows(t, ctx, database, "the outcome's row", func(rows []relayRow) bool {
			if len(rows) == 1 {
				looks = rows[0].Looks
			}
			return true
		})
		listed(svc, hub, proto.StatusWorking) // a turn while the relay looks for the outcome
		listed(svc, hub, proto.StatusDone)
		clock.add(time.Minute) // the next look is due
		listed(svc, hub, proto.StatusWorking)
		listed(svc, hub, proto.StatusDone) // the relay looks again, or tries again
		waitRelayRows(t, ctx, database, "another look, or the outcome sent again", func(rows []relayRow) bool {
			delivered = len(rows) == 0
			return delivered || rows[0].Looks > looks
		})
	}
	listed(svc, hub, proto.StatusWorking) // the outcome's own turn
	if !askOutward(t, ctx, svc, hub, "main-sess", "ix_retry_own_turn") {
		t.Fatal("the turn running the outcome a retry delivered anew wrote outward without the owner")
	}
	listed(svc, hub, proto.StatusDone)
	listed(svc, hub, proto.StatusWorking)
	if askOutward(t, ctx, svc, hub, "main-sess", "ix_after_retry") {
		t.Fatal("the retried outcome's mark outlived its own turn")
	}
}
