//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// The cards the manager makes itself: a TUI dialog read off the screen (fleet_ix_screen.go), the Codex cards a node
// lists (fleet_ix_codex.go), a plan answered in the terminal (fleet_ix_terminal.go). Moved from the hub's tests with them.

// endedCards records the cards the channels are told are over, for a test to ask about.
func endedCards(s *Service) func(id string) bool {
	var mu sync.Mutex
	seen := map[string]bool{}
	s.fleetEnded = func(ix proto.Interaction, _ *proto.Resolution) {
		mu.Lock()
		seen[ix.ID] = true
		mu.Unlock()
	}
	return func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return seen[id]
	}
}

// ---- screen cards ----

// A Claude Code without Persona's hooks (the user's own profile) asks only on the screen: its card is made at once,
// not after the head start a hook's card gets (#751). One with hooks (a hook event came, or Persona started it) waits.
func TestScreenCardWaitsOnlyForHooks(t *testing.T) {
	for _, c := range []struct {
		name  string
		s     proto.Session
		event bool
		min   time.Duration
		max   time.Duration
	}{
		{"no hooks", proto.Session{SessionID: "s1", Agent: "claude"}, false, 0, 300 * time.Millisecond},
		{"a hook event", proto.Session{SessionID: "s1", Agent: "claude"}, true, 1400 * time.Millisecond, 3 * time.Second},
		{"started by Persona", proto.Session{SessionID: "s1", Agent: "claude", StartedByPersona: true}, false, 1400 * time.Millisecond, 3 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // the head start passes on the bubble's clock
				productionWait(t, &screenCardHookWait)
				ft, n := bubbleCardFleet(t)
				n.setScreen(pickModel)
				if c.event {
					ft.event("mac", "hook.event", map[string]any{"session_id": "s1", "event": "UserPromptSubmit"})
				}
				blockSession(ft, c.s)
				got, took := waitCards(ft.s, 1, 5*time.Second)
				if len(got) != 1 || took < c.min || took > c.max {
					t.Fatalf("%v after %v, want one card in [%v, %v]", got, took, c.min, c.max)
				}
			})
		})
	}
}

func TestScreenCardWait(t *testing.T) {
	productionWait(t, &screenCardCodexWait)
	productionWait(t, &screenCardHookWait)
	claude, codex := proto.Session{Agent: "claude"}, proto.Session{Agent: "codex"}
	if screencard.ProbeDelay(claude.Agent, false, screenCardCodexWait, screenCardHookWait) != 0 || screencard.ProbeDelay(claude.Agent, true, screenCardCodexWait, screenCardHookWait) != 1500*time.Millisecond ||
		screencard.ProbeDelay(codex.Agent, false, screenCardCodexWait, screenCardHookWait) != 3*time.Second {
		t.Fatal("waits")
	}
}

func TestScreenCardAfterHookExpires(t *testing.T) {
	for _, tc := range []struct {
		name, kind, tool, status string
		withoutTerminal          bool
		wantScreen               bool
		// reviewer sets up Assistant (its main conversation on the fixture's computer). An Agent's permission is an
		// internal decision for that reviewer (#17347): it waits on it until it expires. With no reviewer it is
		// closed at once with internal_reviewer_unavailable and never reaches its expiry.
		reviewer   bool
		wantReason string
		ownerHad   bool // the owner had the hook card: so has its screen card at once, shown without a second push (#38697)
	}{
		{"blocked permission", proto.IxPermission, "Bash", proto.StatusBlocked, false, true, true, proto.DismissedExpired, false},
		{"blocked question", proto.IxQuestion, "AskUserQuestion", proto.StatusBlocked, false, true, false, proto.DismissedExpired, false},
		{"working again", proto.IxPermission, "Bash", proto.StatusWorking, false, false, true, proto.DismissedExpired, false},
		{"blocked without a terminal", proto.IxQuestion, "AskUserQuestion", proto.StatusBlocked, true, false, false, proto.DismissedExpired, false},
		// Closed unanswered, the dialog stays in the terminal: the owner still gets its screen card.
		{"blocked permission without a reviewer", proto.IxPermission, "Bash", proto.StatusBlocked, false, true, false, "internal_reviewer_unavailable", false},
		{"blocked permission the owner had", proto.IxPermission, "Bash", proto.StatusBlocked, false, true, true, proto.DismissedExpired, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ft, node := bubbleCardFleet(t)
				if tc.reviewer {
					setSettings(t, ft.s, func(v *Settings) { v.Main, v.MachineID, v.MainMachineID = "conv1", "mac", "mac" })
				}
				node.setScreen(dialogScreen)
				ix := proto.Interaction{ID: "ix_hook", MachineID: "mac", SessionID: "s1", Kind: tc.kind, ToolName: tc.tool,
					ExpiresAt: time.Now().Add(time.Minute)}
				ready := make(chan struct{})
				done := make(chan proto.Resolution, 1)
				go func() {
					res, err := ft.s.waitInteractionReady(t.Context(), ix, nil, ready)
					if err != nil {
						t.Errorf("wait for hook: %v", err)
					}
					done <- res
				}()
				<-ready
				if tc.ownerHad {
					ft.s.ringAsks("", []string{ix.ID}, nil, escalation{})
				}
				sess := proto.Session{SessionID: ix.SessionID, Agent: "claude", StartedByPersona: true}
				if tc.withoutTerminal {
					sess.SourceKind = proto.SourceRuntime
					sess.Capabilities = &proto.SessionCapabilities{Approve: true}
				}
				blockSession(ft, sess)
				sess.Status = tc.status
				ft.d.setSessions(ix.MachineID, []proto.Session{sess})

				synctest.Wait()
				pushed := pushCount(ft.f)
				elapse(time.Until(ix.ExpiresAt))
				if res := <-done; !res.Dismiss || res.Reason != tc.wantReason {
					t.Fatalf("hook result %+v, want a %s dismissal", res, tc.wantReason)
				}
				elapse(2 * time.Second)

				cards := pendingIDs(ft.s)
				reads := ft.d.callsTo(ix.MachineID, "session.screen")
				if tc.wantScreen {
					id := "scr_mac_s1_" + screen.ParseDialog(dialogScreen).Rev
					if len(cards) != 1 || cards[id] != proto.IxScreen || len(reads) != 1 {
						t.Fatalf("after hook expiry, cards %v and %d screen reads, want %s", cards, len(reads), id)
					}
					v, _ := ft.s.fleet.cards.View(id)
					told := v.Told()
					if tc.ownerHad && (!told || pushCount(ft.f) != pushed) {
						t.Fatalf("the owner had the hook card, yet its screen card told=%v after %d more pushes", told, pushCount(ft.f)-pushed)
					}
				} else if len(cards) != 0 || len(reads) != 0 {
					t.Fatalf("after hook expiry, cards %v and %d screen reads, want neither", cards, len(reads))
				}
			})
		})
	}
}

// A hook card dismissed as answered in the terminal, while the session stays blocked on a dialog: the terminal is read
// again at once, with no session-list change to start it. The rest of the asking message does not end the card.
func TestScreenCardAfterATerminalEnd(t *testing.T) {
	const hook = "ix_hook"
	dialog := "scr_mac_s1_" + screen.ParseDialog(dialogScreen).Rev
	for _, tc := range []struct {
		name, status, round string // round: of the call written after the card
		nodeDismisses       bool   // the node says it, instead of the transcript
		want                string // the one card left
	}{
		{"a later message, dialog open", proto.StatusBlocked, "round-2", false, dialog},
		{"a later message, working again", proto.StatusWorking, "round-2", false, ""},
		{"a parallel call of the same message", proto.StatusBlocked, "round-1", false, hook},
		{"dismissed by the node, dialog open", proto.StatusBlocked, "round-1", true, dialog},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ft, node := bubbleCardFleet(t)
				node.setScreen(dialogScreen)
				at, input := time.Now(), json.RawMessage(`{"command":"printf example"}`)
				items := append(terminalPermissionItems(at, input)[:1], proto.Item{ID: "call#1", Seq: 11, TS: at.Add(time.Second),
					Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "read-call", AssistantRound: tc.round})
				items[0].AssistantRound = "round-1"
				ft.d.mu.Lock()
				call := ft.d.machines["mac"].call
				ft.d.machines["mac"].call = func(method string, params json.RawMessage) (any, error) {
					if method == "session.items" {
						return map[string]any{"items": items}, nil
					}
					return call(method, params)
				}
				ft.d.mu.Unlock()
				p := pendCard(ft.s, cardbooktest.Card{Ix: proto.Interaction{ID: hook, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash",
					ToolInput: input, CreatedAt: at, ExpiresAt: at.Add(time.Hour), Resumable: true}})
				sess := proto.Session{SessionID: "s1", Agent: "claude", StartedByPersona: true}
				blockSession(ft, sess)
				sess.Status = tc.status
				ft.d.setSessions("mac", []proto.Session{sess})
				elapse(2 * time.Second)
				if tc.nodeDismisses {
					ft.event("mac", "interaction.dismiss", map[string]any{"id": hook, "created_at": at})
				} else if ft.s.checkPlanInteraction("mac", p); tc.want != hook {
					if r := cardbooktest.Answer(t, &ft.s.fleet.cards, p); !r.Dismiss || r.Allow != nil || r.Always {
						t.Fatalf("continued activity must not invent an approval: %+v", r)
					}
				}
				elapse(2 * time.Second)
				if cards := pendingIDs(ft.s); len(cards) > 1 || tc.want == "" && len(cards) != 0 || tc.want != "" && cards[tc.want] == "" {
					t.Fatalf("cards %v, want %q", cards, tc.want)
				}
			})
		})
	}
}

// After a screen card's answer the agent asks again while herdr keeps it blocked: no status change comes, so the
// manager looks at the screen again and the new dialog gets its card. The answered dialog still on screen gets none.
func TestScreenCardAfterAnAnswerWhileStillBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the looks again and the waits pass on the bubble's clock
		ft, n := bubbleCardFleet(t)
		s := ft.s
		n.setScreen(pickModel)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		first := onlyCard(t, s)
		if err := s.resolve(first, proto.Resolution{Option: "1"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(screenRecheckFor + 500*time.Millisecond) // sleep-ok: on the bubble's clock, past the looks again
		if got := pendingIDs(s); len(got) != 0 {
			t.Fatalf("a card again for the answered dialog: %v", got)
		}
		n.setScreen(pickEffort)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		got, took := waitCards(s, 1, 2*time.Second)
		second := ""
		for id := range got {
			second = id
		}
		if second == "" || second == first || took > time.Second {
			t.Fatalf("next dialog: %v after %v", got, took)
		}
		if err := s.resolve(second, proto.Resolution{Option: "2"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond) // sleep-ok: on the bubble's clock, between two looks again (250 ms apart)
		n.setScreen("  ⏺ Thinking…\n")
		time.Sleep(300 * time.Millisecond) // sleep-ok: on the bubble's clock, between two looks again (250 ms apart)
		n.setScreen(pickModel)
		got, took = waitCards(s, 1, 2*time.Second)
		if len(got) != 1 || got[first] == "" || took > 300*time.Millisecond {
			t.Fatalf("after the second answer, with no status change: %v after %v", got, took)
		}
		// The keys went to the node with the card's revision.
		if keys := ft.d.callsTo("mac", "session.keys"); len(keys) != 2 || !strings.Contains(string(keys[0]), `"rev"`) {
			t.Fatalf("session.keys %s", keys)
		}
	})
}

// Blocked a moment before the dialog is drawn: the card made then has no dialog. Once the dialog shows, its card
// replaces that one.
func TestScreenCardUpgradesWhenTheDialogShows(t *testing.T) {
	ft, n := newCardFleet(t, false)
	s := ft.s
	shortScreenUpgrade(s)
	n.setScreen("  ✢ Percolating… (running PreToolUse hooks… 1/2 · 3s)\n")
	blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
	got, _ := waitCards(s, 1, 2*time.Second)
	if len(got) != 1 || got["scr_mac_s1"] == "" {
		t.Fatalf("the card before the dialog: %v", got)
	}
	n.setScreen(pickModel)
	waitReplaced(s, "scr_mac_s1", 2*time.Second)
	list := s.pendingInteractions()
	if len(list) != 1 || list[0].ID == "scr_mac_s1" || list[0].Dialog == nil || len(list[0].Dialog.Options) != 2 {
		t.Fatalf("after the dialog showed: %+v", list)
	}
}

// When a screen card is ended while upgradeScreenCard is polling, the replacement check
// must not re-finish or recreate the card (#5013).
func TestScreenCardUpgradeAbortedWhenCardEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, n := bubbleCardFleet(t)
		s := ft.s
		shortScreenUpgrade(s)
		n.setScreen("  ✢ Percolating…\n")
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		got, _ := waitCards(s, 1, 2*time.Second)
		if len(got) != 1 || got["scr_mac_s1"] == "" {
			t.Fatalf("card before dialog: %v", got)
		}
		// Finish the card before the dialog is parsed.
		s.FinishInteraction("scr_mac_s1")
		n.setScreen(pickModel)
		elapse(100 * time.Millisecond)
		if list := s.pendingInteractions(); len(list) != 0 {
			t.Fatalf("expected no replacement card created after card was ended, got: %+v", list)
		}
	})
}

// Cancellation stops future polls, but an accepted upgrade whose notification window already expired still rings its
// current card once. Earlier cancellation, an earlier ring, or a replaced card stays silent.
func TestScreenCardUpgradeCancellationRingsOnlyDueCurrentCard(t *testing.T) {
	for _, c := range []struct {
		name               string
		window             time.Duration
		announced, current bool
		want               int
	}{
		{"due current card", -time.Second, false, true, 1},
		{"already announced", -time.Second, true, true, 0},
		{"window still open", time.Hour, false, true, 0},
		{"card replaced", -time.Second, false, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			ft, _ := newCardFleet(t, false)
			s := ft.s
			s.fleet.upgradeEvery, s.fleet.upgradeFor = time.Hour, c.window
			runCtx, cancel := context.WithCancel(context.Background())
			s.running.Store(&runCtx)
			ix := proto.Interaction{ID: "scr_mac_s1", MachineID: "mac", SessionID: "s1", Kind: proto.IxScreen}
			p := pendCard(s, cardbooktest.Card{Ix: ix})
			if c.announced {
				s.fleet.cards.Ring(p)
			}
			if !c.current {
				pendCard(s, cardbooktest.Card{Ix: ix})
			}
			cancel()
			s.upgradeScreenCard("mac", "s1", ix, p)
			if got := ft.pushesOf(assistantwire.NotifyInput, c.want, 50*time.Millisecond); len(got) != c.want {
				t.Fatalf("pushes after cancellation = %d, want %d", len(got), c.want)
			}
		})
	}
}

// Another manager's upgrade loop is still running at the default timing, as one an earlier test leaves behind:
// shortening this manager's timing touches nothing that loop reads, so -race has nothing to report (#4554), and this
// manager's card still upgrades.
func TestScreenCardUpgradeTimingIsPerService(t *testing.T) {
	other, on := newCardFleet(t, false)
	on.setScreen("  ✢ Percolating…\n")
	blockSession(other, proto.Session{SessionID: "s1", Agent: "claude"})
	if got, _ := waitCards(other.s, 1, 2*time.Second); len(got) != 1 {
		t.Fatalf("the other card: %v", got)
	}
	t.Cleanup(func() { // its loop ends at its next look
		other.d.setSessions("mac", []proto.Session{{SessionID: "s1", Agent: "claude", Status: proto.StatusWorking}})
	})

	ft, n := newCardFleet(t, false)
	s := ft.s
	shortScreenUpgrade(s)
	n.setScreen("  ✢ Percolating…\n")
	blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
	if got, _ := waitCards(s, 1, 2*time.Second); len(got) != 1 || got["scr_mac_s1"] == "" {
		t.Fatalf("the card before the dialog: %v", got)
	}
	n.setScreen(pickModel)
	// upgradeScreenCard ends the card without a dialog, then makes the dialog's: wait for that one, not for a gap.
	waitReplaced(s, "scr_mac_s1", 2*time.Second)
	if list := s.pendingInteractions(); len(list) != 1 || list[0].ID == "scr_mac_s1" || list[0].Dialog == nil {
		t.Fatalf("after the dialog showed: %+v", list)
	}
}

func waitReplaced(s *Service, oldID string, d time.Duration) (string, bool) {
	for deadline := time.Now().Add(d); time.Now().Before(deadline); {
		if got := pendingIDs(s); len(got) == 1 && got[oldID] == "" {
			for id := range got {
				return id, true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return "", false
}

// noDialogPlaceholder blocks a session whose screen has no dialog yet, in a synctest bubble, with the upgrade loop's
// timing set per Service before the card is made (#4665): the loop reads its timing as it starts.
func noDialogPlaceholder(t *testing.T, screenText string, poll, window time.Duration) (*fleetTest, *cardNode) {
	t.Helper()
	ft, n := bubbleCardFleet(t)
	ft.s.fleet.upgradeEvery, ft.s.fleet.upgradeFor = poll, window
	n.setScreen(screenText)
	blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
	waitCards(ft.s, 1, 2*time.Second)
	return ft, n
}

// A card made while its dialog is not drawn yet goes to the apps but does not ring (#4450: it used to ring twice).
func TestScreenCardWithoutDialogShowsWithoutAPush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the waits pass on the bubble's clock
		ft, n := noDialogPlaceholder(t, "  ✢ Percolating… (running PreToolUse hooks… 1/2 · 3s)\n", 20*time.Millisecond, 600*time.Millisecond)
		ft.waitShown("scr_mac_s1", 2*time.Second)
		// Persona Link's summary lists it, but notifies only the real card, which the phone is pushed for.
		summary := func() link.Attention {
			agents, ixs, told := ft.s.fleetLive().FleetInputs()
			return fleetlive.LinkAttention("en", agents, ixs, told)
		}
		if a := summary(); len(a.Items) != 1 || a.Items[0].InteractionID != "scr_mac_s1" || a.Items[0].Notify {
			t.Fatalf("summary with the placeholder %+v", a)
		}
		n.setScreen(pickModel)
		realID, ok := waitReplaced(ft.s, "scr_mac_s1", 2*time.Second)
		if !ok {
			t.Fatal("no real card")
		}
		waitUntil(t, func() bool {
			a := summary()
			return len(a.Items) == 1 && a.Items[0].InteractionID == realID && a.Items[0].Notify
		})
	})
}

// The dialog shows during the window, after reads failed, or on the poll that crosses the window's end: the
// placeholder never rings; only its replacement card does.
func TestScreenCardDialogRingsOnceForTheRealCard(t *testing.T) {
	for _, c := range []struct {
		name             string
		poll, window, at time.Duration
		failFor          time.Duration
	}{
		{"within the window", 20 * time.Millisecond, 600 * time.Millisecond, 100 * time.Millisecond, 0},
		{"after reads failed for a while", 20 * time.Millisecond, 600 * time.Millisecond, 150 * time.Millisecond, 150 * time.Millisecond},
		{"on the poll crossing the window's end", 400 * time.Millisecond, 600 * time.Millisecond, 450 * time.Millisecond, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // the timing as written, on the bubble's clock
				ft, n := noDialogPlaceholder(t, "  ✢ Percolating…\n", c.poll, c.window)
				if c.failFor > 0 {
					n.setScreen("node-error") // a screen read the node cannot serve
				}
				time.Sleep(c.at) // sleep-ok: on the bubble's clock, where the dialog shows
				n.setScreen(pickModel)
				realID, ok := waitReplaced(ft.s, "scr_mac_s1", 2*time.Second)
				if !ok {
					t.Fatalf("the dialog's card did not replace the placeholder: %v", pendingIDs(ft.s))
				}
				if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, 2*time.Second); len(pushes) != 1 ||
					pushes[0].Interaction == nil || pushes[0].Interaction.ID != realID {
					t.Fatalf("want one push for %s, got %+v", realID, pushes)
				}
			})
		})
	}
}

// Window's end, still blocked and unreadable: the card already on the apps is announced once, not before or again.
func TestScreenCardUnreadableAnnouncedOnceAfterTheWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the window passes on the bubble's clock
		ft, _ := noDialogPlaceholder(t, "  Waiting for something\n", 20*time.Millisecond, 600*time.Millisecond)
		if early := ft.pushesOf(assistantwire.NotifyInput, 1, 300*time.Millisecond); len(early) != 0 {
			t.Fatalf("rang before the window ended: %d pushes", len(early))
		}
		pushes := ft.pushesOf(assistantwire.NotifyInput, 1, 2*time.Second)
		if len(pushes) != 1 || pushes[0].Interaction == nil || pushes[0].Interaction.ID != "scr_mac_s1" {
			t.Fatalf("want one late push for the placeholder, got %+v", pushes)
		}
	})
}

// The dialog answered on the computer: the agent moves on and its screen card goes, cancelled in the history too.
func TestScreenCardGoneWhenTheAgentMovesOnIsRecorded(t *testing.T) {
	ft, n := newCardFleet(t, true)
	s := ft.s
	n.setScreen(pickModel)
	blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
	id := onlyCard(t, s)
	ft.sessions("mac", proto.Session{SessionID: "s1", Agent: "claude", Status: proto.StatusWorking})
	if len(pendingIDs(s)) != 0 {
		t.Fatalf("card still pending: %v", pendingIDs(s))
	}
	if status, _, _ := ft.st.InteractionOutcome(t.Context(), id); status != "cancelled" {
		t.Fatalf("history says %q, want cancelled", status)
	}
}

// The node's connection drops and comes back while the agent still waits on the same dialog: its card comes back on
// the apps without ringing the phone a second time (#4252).
func TestScreenCardBackAfterTheNodeReconnectsIsQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the wait passes on the bubble's clock, once all else in it is idle
		ft, n := bubbleCardFleet(t)
		s := ft.s
		n.setScreen(pickModel)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		id := onlyCard(t, s)
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, time.Second); len(pushes) != 1 {
			t.Fatalf("first: pushed %d times", len(pushes))
		}
		s.NodeDetached("mac") // the session still shows blocked while its node reconnects
		back, _ := waitCards(s, 1, 2*time.Second)
		if len(back) != 1 {
			t.Fatalf("the card did not come back: %v", back)
		}
		if back[id] == "" {
			t.Fatalf("another card came back: %v, had %s", back, id)
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, 300*time.Millisecond); len(pushes) != 1 {
			t.Fatalf("the card that came back was pushed again: %d pushes", len(pushes))
		}
	})
}

// The agent moved on while its node was away and later asks the same dialog again: that is a new question, pushed.
func TestScreenCardAskedAgainAfterTheNodeWasAwayIsPushed(t *testing.T) {
	ft, n := newCardFleet(t, false)
	s := ft.s
	n.setScreen(pickModel)
	blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
	onlyCard(t, s)
	ft.d.setSessions("mac", []proto.Session{{SessionID: "s1", Agent: "claude", Status: proto.StatusUnknown}})
	s.NodeDetached("mac") // gone past the grace: its sessions show unknown, no card is read
	if got := pendingIDs(s); len(got) != 0 {
		t.Fatalf("cards while the node is away: %v", got)
	}
	ft.sessions("mac", proto.Session{SessionID: "s1", Agent: "claude", Status: proto.StatusWorking}) // back, working
	blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
	onlyCard(t, s)
	if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(pushes) != 2 {
		t.Fatalf("asked again after moving on: pushed %d times", len(pushes))
	}
}

// Right after the reconnect the screen is read before the dialog is drawn again: that card, and the one made once the
// dialog shows, are the card that was pushed already (#4252).
func TestScreenCardBackHalfDrawnAfterTheNodeReconnectsIsQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the looks and the wait pass on the bubble's clock
		ft, n := bubbleCardFleet(t)
		s := ft.s
		shortScreenUpgrade(s)
		n.setScreen(pickModel)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		first := onlyCard(t, s)
		n.setScreen("  ✢ Percolating…\n")
		s.NodeDetached("mac")
		if back, _ := waitCards(s, 1, 2*time.Second); len(back) != 1 || back["scr_mac_s1"] == "" {
			t.Fatalf("the card before the dialog: %v", back)
		}
		// Persona Link: the card read before the dialog matched only by its session (an older card's mark matches so too):
		// not the user's; the dialog's card back by its own id is, as it rang before the detach.
		summarized := func() link.AttentionItem {
			agents, ixs, told := s.fleetLive().FleetInputs()
			a := fleetlive.LinkAttention("en", agents, ixs, told)
			if len(a.Items) != 1 {
				t.Fatalf("summary %+v", a)
			}
			return a.Items[0]
		}
		if it := summarized(); it.InteractionID != "scr_mac_s1" || it.Notify {
			t.Fatalf("the card before the dialog in the summary %+v", it)
		}
		n.setScreen(pickModel)
		// upgradeScreenCard ends the card without a dialog, then makes the dialog's: wait for that one, not for a gap.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && pendingIDs(s)[first] == "" {
			time.Sleep(10 * time.Millisecond) // sleep-ok: on the bubble's clock, a poll interval
		}
		if ids := pendingIDs(s); len(ids) != 1 || ids[first] == "" {
			t.Fatalf("the dialog's card did not come back: %v, had %s", ids, first)
		}
		if it := summarized(); it.InteractionID != first || !it.Notify {
			t.Fatalf("the dialog's card back in the summary %+v", it)
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, 300*time.Millisecond); len(pushes) != 1 {
			t.Fatalf("pushed %d times", len(pushes))
		}
	})
}

// A half-drawn reconnect-back card that stays unreadable past the window rang before the detach: no late ring (#4450/#4252).
func TestScreenCardBackHalfDrawnUnreadableStaysQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the window and the waits pass on the bubble's clock
		ft, n := bubbleCardFleet(t)
		s := ft.s
		s.fleet.upgradeEvery, s.fleet.upgradeFor = 20*time.Millisecond, 600*time.Millisecond
		n.setScreen(pickModel)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, time.Second); len(pushes) != 1 {
			t.Fatalf("first: pushed %d times", len(pushes))
		}
		n.setScreen("  Waiting for something\n")
		s.NodeDetached("mac")
		if back, _ := waitCards(s, 1, 2*time.Second); len(back) != 1 || back["scr_mac_s1"] == "" {
			t.Fatalf("the placeholder did not come back: %v", back)
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(pushes) != 1 {
			t.Fatalf("the back placeholder rang past the window: %d pushes", len(pushes))
		}
		// Join the expired quiet loop: equal call counts 100ms apart (20ms polls) are past its last read.
		calls := len(ft.d.callsTo("mac", "session.screen"))
		time.Sleep(100 * time.Millisecond) // sleep-ok: on the bubble's clock, five of the loop's polls
		if got := len(ft.d.callsTo("mac", "session.screen")); got != calls {
			t.Fatalf("the look-again loop kept polling: %d then %d", calls, got)
		}
	})
}

// placeholderBack: a card made with no dialog to read (#4450) whose node detaches inside its look-again window and is
// back within resumeGrace; the card read then is the same id (an exact-id mark, not the session's). Nothing has rung.
// Its callers run in a synctest bubble: the window and the waits pass on the bubble's clock.
func placeholderBack(t *testing.T) (*fleetTest, *cardNode) {
	t.Helper()
	ft, n := noDialogPlaceholder(t, "  ✢ Percolating…\n", 20*time.Millisecond, 600*time.Millisecond)
	s := ft.s
	if got := pendingIDs(s); len(got) != 1 || got["scr_mac_s1"] == "" {
		t.Fatalf("the placeholder: %v", got)
	}
	if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, 100*time.Millisecond); len(pushes) != 0 {
		t.Fatalf("the placeholder rang inside its window: %d pushes", len(pushes))
	}
	s.NodeDetached("mac")
	if back, _ := waitCards(s, 1, 2*time.Second); len(back) != 1 || back["scr_mac_s1"] == "" {
		t.Fatalf("the placeholder did not come back: %v", back)
	}
	return ft, n
}

// A placeholder that never rang, detached inside its window and back, still unreadable when the window ends: it rings
// once, as it would have without the detach (#4979).
func TestScreenCardPlaceholderBackRingsAtTheWindowsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, _ := placeholderBack(t)
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, 2*time.Second); len(pushes) != 1 {
			t.Fatalf("the back placeholder never rang: %d pushes", len(pushes))
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, 300*time.Millisecond); len(pushes) != 1 {
			t.Fatalf("pushed %d times", len(pushes))
		}
	})
}

// The same, but the real dialog shows after the reconnect: its card replaces the placeholder and rings once (#4979).
func TestScreenCardPlaceholderBackThenTheDialogRings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, n := placeholderBack(t)
		s := ft.s
		n.setScreen(pickModel)
		if id, ok := waitReplaced(s, "scr_mac_s1", 2*time.Second); !ok || id == "" {
			t.Fatalf("the dialog's card did not replace the placeholder: %v", pendingIDs(s))
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, time.Second); len(pushes) != 1 {
			t.Fatalf("the dialog's card never rang: %d pushes", len(pushes))
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, 800*time.Millisecond); len(pushes) != 1 {
			t.Fatalf("pushed %d times", len(pushes))
		}
	})
}

// A placeholder that rang at its window's end, detached and back within resumeGrace: the card read again is the one
// that rang, and its window's end is quiet (#4252/#4979).
func TestScreenCardPlaceholderThatRangBackStaysQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the windows and the wait pass on the bubble's clock
		ft, _ := noDialogPlaceholder(t, "  ✢ Percolating…\n", 20*time.Millisecond, 300*time.Millisecond)
		s := ft.s
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, 2*time.Second); len(pushes) != 1 {
			t.Fatalf("the placeholder did not ring at its window's end: %d pushes", len(pushes))
		}
		s.NodeDetached("mac")
		if back, _ := waitCards(s, 1, 2*time.Second); len(back) != 1 || back["scr_mac_s1"] == "" {
			t.Fatalf("the placeholder did not come back: %v", back)
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(pushes) != 1 {
			t.Fatalf("the back placeholder rang again: %d pushes", len(pushes))
		}
	})
}

// Away longer than resumeGrace: the dialog read once the node is back is pushed again.
func TestScreenCardBackAfterTheGraceIsPushed(t *testing.T) {
	shorten(t, &resumeGrace, 50*time.Millisecond)
	synctest.Test(t, func(t *testing.T) {
		ft, n := bubbleCardFleet(t)
		s := ft.s
		n.setScreen(pickModel)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		onlyCard(t, s)
		ft.d.setSessions("mac", []proto.Session{{SessionID: "s1", Agent: "claude", Status: proto.StatusUnknown}})
		s.NodeDetached("mac")
		elapse(2 * resumeGrace)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		onlyCard(t, s)
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(pushes) != 2 {
			t.Fatalf("back after the grace: pushed %d times", len(pushes))
		}
	})
}

// A runtime's session (docs/integrations/runtimes.md) has no terminal: blocked there, no screen is read; a session with a terminal
// still gets its card.
func TestNoScreenCardWithoutATerminal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the wait passes on the bubble's clock, once all else in it is idle
		ft, n := bubbleCardFleet(t)
		n.setScreen(pickModel)
		runtime := proto.Session{SessionID: "session-dsh", Status: proto.StatusBlocked, Agent: "dsh", SourceKind: proto.SourceRuntime,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Approve: true}}
		appServer := proto.Session{SessionID: "session-codex", Status: proto.StatusBlocked, Agent: "codex", SourceKind: "codex_app_server",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Approve: true}}
		ft.d.setSessions("mac", []proto.Session{runtime, appServer})
		ft.s.syncScreenInteractions("mac", []proto.Session{runtime, appServer})
		time.Sleep(500 * time.Millisecond) // sleep-ok: on the bubble's clock, past the screen card's head start
		if got := pendingIDs(ft.s); len(got) != 0 {
			t.Fatalf("a screen card for a session without a terminal: %v", got)
		}
		terminal := proto.Session{SessionID: "s1", Status: proto.StatusBlocked}
		ft.d.setSessions("mac", []proto.Session{runtime, appServer, terminal})
		ft.s.syncScreenInteractions("mac", []proto.Session{runtime, appServer, terminal})
		got, _ := waitCards(ft.s, 1, 5*time.Second)
		if len(got) != 1 || got["scr_mac_s1_"+screen.ParseDialog(pickModel).Rev] != proto.IxScreen {
			t.Fatalf("want one screen card, for the terminal session: %v", got)
		}
	})
}

func TestCodexNativeApprovalOwnsItsScreen(t *testing.T) {
	for _, source := range []string{"root", "child"} {
		t.Run(source, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ft, node := bubbleCardFleet(t)
				s := ft.s
				text, err := os.ReadFile("../screen/testdata/codex-0.163.0-exec-approval-120.txt")
				if err != nil {
					t.Fatal(err)
				}
				node.setScreen(string(text))
				root := proto.Session{SessionID: "root", Agent: "codex", PaneID: "pane", Status: proto.StatusBlocked}
				child := proto.Session{SessionID: "child", Agent: "codex", ParentSessionID: root.SessionID, Status: proto.StatusBlocked,
					SourceKind: "codex_app_server"}
				rows := []proto.Session{root, child}
				ft.d.setSessions("mac", rows)
				s.createScreenInteraction("mac", root)
				screenID := onlyCard(t, s)
				ix := proto.Interaction{ID: "codex-example", MachineID: "mac", SessionID: source, Agent: "codex",
					Kind: proto.IxPermission, ToolName: "Bash", Summary: screen.NativeCodexApproval(string(text)).Command,
					ExpiresAt: time.Now().Add(time.Minute)}
				ready, done := make(chan struct{}), make(chan proto.Resolution, 1)
				go func() {
					r, err := s.waitInteractionReady(t.Context(), ix, nil, ready)
					if err != nil {
						t.Error(err)
					}
					done <- r
				}()
				<-ready
				s.createScreenInteraction("mac", root)
				if got := onlyCard(t, s); got != ix.ID {
					t.Fatalf("want only native approval, got %s (screen %s)", got, screenID)
				}
				yes := true
				if err := s.resolve(ix.ID, proto.Resolution{Allow: &yes}); err != nil {
					t.Fatal(err)
				}
				if r := <-done; r.Allow == nil || !*r.Allow {
					t.Fatalf("native approval returned %+v", r)
				}
				if source == "child" {
					// A capture by an older node may already have left a screen card.
					s.createScreenInteraction("mac", root)
					onlyCard(t, s)
					rows[1].Status = proto.StatusDone
					ft.d.setSessions("mac", rows)
				}
				node.mu.Lock()
				node.owned = true
				node.mu.Unlock()
				s.syncScreenInteractions("mac", rows)
				elapse(2 * screenCardCodexWait)
				if got := pendingIDs(s); len(got) != 0 {
					t.Fatalf("settled approval replayed while the pane was still blocked: %v", got)
				}
				node.mu.Lock()
				node.owned = false
				node.screen = dialogScreen
				node.mu.Unlock()
				s.syncScreenInteractions("mac", rows)
				elapse(2 * screenCardCodexWait)
				if err := s.resolve(onlyCard(t, s), proto.Resolution{Option: "1"}); err != nil {
					t.Fatalf("independent terminal dialog could not be answered: %v", err)
				}
				elapse(screenRecheckFor + screenRecheck)
			})
		})
	}
}

// A pane-less desktop/IDE Claude that is blocked for an ordinary reason (an end-of-turn question, no held message)
// must not get an empty screen placeholder from the #25972 probe: createScreenInteraction reads the screen, finds no
// held payload and returns without a card. The session row itself still carries its normal attention/capabilities.
func TestPaneLessBlockedClaudeWithoutHeldPayloadMakesNoCard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, n := bubbleCardFleet(t)
		n.setScreen("") // empty/offline read, no held map
		sess := proto.Session{
			SessionID: "desk-2", Title: "Desktop Claude", Agent: "claude",
			SourceKind:   proto.SourceClaudeDesktop,
			Status:       proto.StatusBlocked,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		}
		blockSession(ft, sess)
		// Wait on the virtual clock for the async probe goroutine to finish its read and card path.
		elapse(300 * time.Millisecond)
		if cards := pendingIDs(ft.s); len(cards) != 0 {
			t.Fatalf("pane-less blocked Claude without a held payload got a placeholder card: %v", cards)
		}
		if reads := ft.d.callsTo("mac", "session.screen"); len(reads) != 1 {
			t.Fatalf("expected exactly one held-probe screen read, got %d", len(reads))
		}
	})
}

// A message a pane-less Claude (the desktop app / an IDE extension, #25972) holds is projected from the node's
// transcript-backed session.screen fallback as the same read-only held card: sender, full text and cause, no
// Deliver/Deny options. Its only action is Dismiss (hand back to the computer), which presses no keys and suppresses
// the card on the next sync while the session stays blocked.
func TestReadOnlyHeldCardForPaneLessClaude(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, n := bubbleCardFleetWithStore(t, true)
		rev := "ro0123456789abcdef"
		n.dialogRev = &rev
		n.setScreen("") // no readable pane: the node's read is empty/offline
		n.held = map[string]any{
			"cause":        "no_mode",
			"from":         "Release lead",
			"from_runtime": "Antigravity",
			"from_session": "agy-lead",
			"text":         "Pause the migration and wait for my backup confirmation.",
		}
		sess := proto.Session{
			SessionID: "desk-1", Title: "Desktop Claude", Agent: "claude",
			SourceKind:   proto.SourceClaudeDesktop,
			Status:       proto.StatusBlocked,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, // no Terminal: no pane screen/keys
		}
		blockSession(ft, sess)
		got, _ := waitCards(ft.s, 1, 5*time.Second)
		id := "scr_mac_desk-1_" + rev
		if len(got) != 1 || got[id] != proto.IxScreen {
			t.Fatalf("cards %v, want one read-only held card %s", got, id)
		}
		ixs := ft.s.pendingInteractions()
		ix := ixs[0]
		if ix.Dialog == nil || ix.Dialog.Held == nil {
			t.Fatalf("card has no held dialog: %+v", ix)
		}
		d := ix.Dialog
		if d.Rev != rev || d.Held.From != "Release lead" || d.Held.FromRuntime != "Antigravity" ||
			d.Held.FromSession != "agy-lead" || d.Held.Text != "Pause the migration and wait for my backup confirmation." ||
			d.Held.Cause != dialogwire.HeldNoMode || d.Held.Deliver != "" || d.Held.Deny != "" || len(d.Options) != 0 {
			t.Fatalf("read-only held dialog wrong: %+v", d)
		}
		// Dismiss is the card's only action: it is a hand-back, so no session.keys call is made.
		if err := ft.s.resolve(id, proto.Resolution{Dismiss: true}); err != nil {
			t.Fatalf("dismiss: %v", err)
		}
		if keys := ft.d.callsTo("mac", "session.keys"); len(keys) != 0 {
			t.Fatalf("read-only dismiss must press no keys, got %d calls", len(keys))
		}
		if cards := pendingIDs(ft.s); len(cards) != 0 {
			t.Fatalf("dismissed card still pending: %v", cards)
		}
		// The session stays blocked (the owner has not answered on the computer): the hand-back mark suppresses the same
		// occurrence when the next sync's probe runs instead of recreating the card.
		ft.s.syncScreenInteractions("mac", []proto.Session{sess})
		waitFor(t, "the handed-back read-only card stays suppressed", func() bool {
			return len(pendingIDs(ft.s)) == 0
		})
		// Give a wrongly-recreated async card a moment to appear on the bubble's clock, then assert once more.
		elapse(50 * time.Millisecond)
		if cards := pendingIDs(ft.s); len(cards) != 0 {
			t.Fatalf("handed-back read-only card recreated: %v", cards)
		}
		// Once the session moves on (the owner delivered or denied on the computer), the blocked set no longer covers it
		// and the sync cleanup withdraws any card and clears stale hand-back bookkeeping.
		working := sess
		working.Status = proto.StatusWorking
		ft.d.setSessions("mac", []proto.Session{working})
		ft.s.syncScreenInteractions("mac", []proto.Session{working})
	})
}

// A message an outside Claude holds (#25941) is a card naming its sender with all of it, and only its two choices;
// declining it presses Deny and tells the conversation that sent it, once, as Persona's notice.
func TestHeldMessageCardDeclineTellsTheSender(t *testing.T) {
	ft, n := newCardFleet(t, true)
	raw, _ := os.ReadFile("../screen/testdata/claude-2.1.337-held-message-120.txt")
	n.setScreen(string(raw))
	n.held = map[string]any{"from": "Release lead", "from_runtime": "Antigravity", "from_session": "agy-lead", "text": "Pause the migration"}
	blockSession(ft, proto.Session{SessionID: "s1", Title: "Order service"})
	waitCards(ft.s, 1, 5*time.Second)
	ixs := ft.s.pendingInteractions()
	if len(ixs) != 1 || ixs[0].Dialog == nil || ixs[0].Dialog.Held == nil || ixs[0].Dialog.Held.From != "Release lead" ||
		ixs[0].Dialog.Detail != "Pause the migration" || len(ixs[0].Dialog.Options) != 2 {
		t.Fatalf("card %+v", ixs)
	}
	if err := ft.s.resolve(ixs[0].ID, proto.Resolution{Option: ixs[0].Dialog.Held.Deny}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the sender told", func() bool { q, _ := ft.s.queuedRelays(); return len(q["agy-lead"]) == 1 })
}

// #5538: the node refuses an answer because it reads another dialog than the card's (prompt_changed). The card made
// next is named by what the node reads, so it is a new card. Named by the hub's own reading, it came back under the
// old id while the hub still read the old dialog, and every answer to it was refused again.
func TestScreenCardRebuiltAfterPromptChanged(t *testing.T) {
	ft, n := newCardFleet(t, false)
	n.setScreen(pickModel)
	first, second := "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	n.mu.Lock()
	n.dialogRev = &first
	n.keysErr = &rpc.Error{Code: screen.PromptChanged, Message: "变了", Data: json.RawMessage(`{"delivered":"none"}`)}
	n.mu.Unlock()
	blockSession(ft, proto.Session{SessionID: "s1"})
	if got, _ := waitCards(ft.s, 1, 5*time.Second); len(got) != 1 || got["scr_mac_s1_"+first] != proto.IxScreen {
		t.Fatalf("first card %v", got)
	}
	n.mu.Lock()
	n.dialogRev = &second // the node now reads the screen as another dialog
	n.mu.Unlock()
	var re *rpc.Error
	if err := ft.s.resolve("scr_mac_s1_"+first, proto.Resolution{Option: "1"}); !errors.As(err, &re) || re.Code != screen.PromptChanged {
		t.Fatalf("answer: %v", err)
	}
	if got, _ := waitCards(ft.s, 1, 5*time.Second); len(got) != 1 || got["scr_mac_s1_"+second] != proto.IxScreen {
		t.Fatalf("after prompt_changed: %v", got)
	}
}

func TestCodexScreenCardDoesNotReopenAfterReadOnly(t *testing.T) {
	shorten(t, &screenAnsweredQuiet, 0)
	shorten(t, &screenCardCodexWait, 0) // the head start is not what is checked: each look here is called directly
	ft, n := newCardFleet(t, true)
	s := ft.s
	n.setScreen("  Update available\n\n› 1. Update now\n  2. Skip\n  3. Skip until next version\n\n  enter continue · esc skip\n")
	n.keysErr = &rpc.Error{Code: "codex_read_only", Data: json.RawMessage(`{"delivered":"none"}`)}
	row := proto.Session{
		SessionID: "s1", Agent: "codex", Status: proto.StatusBlocked, PaneID: "w1:p1",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Terminal: true},
	}
	ft.d.setSessions("mac", []proto.Session{row})
	s.createScreenInteraction("mac", row)
	id := onlyCard(t, s)
	ended := endedCards(s)
	keysStarted := make(chan struct{})
	waitForReply, reply := context.WithCancel(t.Context())
	defer reply()
	ft.d.mu.Lock()
	call := ft.d.machines["mac"].call
	ft.d.machines["mac"].call = func(method string, params json.RawMessage) (any, error) {
		if method == "session.keys" {
			close(keysStarted)
			<-waitForReply.Done()
		}
		return call(method, params)
	}
	ft.d.mu.Unlock()
	answer := make(chan error, 1)
	go func() { answer <- s.resolve(id, proto.Resolution{Option: "2"}) }()
	select {
	case <-keysStarted:
	case err := <-answer:
		t.Fatalf("answer did not reach session.keys: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("no session.keys call")
	}
	s.createScreenInteraction("mac", row)
	if got := pendingIDs(s); len(got) != 0 {
		t.Errorf("the dialog reopened while the answer was in flight: %v", got)
	}
	reply()
	var refused *rpc.Error
	if err := <-answer; !errors.As(err, &refused) || refused.Code != "codex_read_only" {
		t.Fatalf("the caller should see the node's refusal: %v", err)
	}
	if !ended(id) || len(pendingIDs(s)) != 0 {
		t.Fatalf("the failed card was not withdrawn: %v", pendingIDs(s))
	}
	status, _, err := ft.st.InteractionOutcome(t.Context(), id)
	if err != nil || status != "failed" {
		t.Fatalf("history should record delivery failure: status=%q, error=%v", status, err)
	}
	s.syncScreenInteractions("mac", nil) // an intervening list gap must not forget the hand-back
	s.createScreenInteraction("mac", row)
	if got := pendingIDs(s); len(got) != 0 {
		t.Fatalf("the permanently refused dialog reopened: %v", got)
	}
	n.setScreen(pickModel)
	s.createScreenInteraction("mac", row)
	if next := onlyCard(t, s); next == id {
		t.Fatalf("the next dialog reused the refused card %q", id)
	}
}

// #5265, #5266: Claude Code's safety check with a countdown makes one card, whose dialog says what the apps lay it out
// from: the command, the agent's words for it, what the warning is about, and when the countdown runs out by the hub's
// clock. The countdown moving (and the pane narrowed by a phone) is the same card: no new one, no second push.
func TestScreenCardForASafetyCheckWithACountdown(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("../screen/testdata/claude-2.1.322-danger-shell-" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	ft, n := newCardFleet(t, false)
	n.setScreen(read("120"))
	before := time.Now()
	blockSession(ft, proto.Session{SessionID: "s1"})
	got, _ := waitCards(ft.s, 1, 5*time.Second)
	if len(got) != 1 {
		t.Fatalf("cards %v", got)
	}
	ix := ft.s.pendingInteractions()[0]
	d := ix.Dialog
	if d == nil || !strings.HasPrefix(d.Command, "cd ./dist && F=(") || d.Description != "Count the example names in first-screen chunks" ||
		d.Risk != screen.RiskDelete || d.DeadlineAction != screen.DeadlineDeny {
		t.Fatalf("dialog %+v", d)
	}
	if left := d.DeadlineAt.Sub(before); left < time.Duration(d.DeadlineIn-2)*time.Second || left > time.Duration(d.DeadlineIn+2)*time.Second {
		t.Fatalf("deadline_at %v, %d s left at the read", d.DeadlineAt, d.DeadlineIn)
	}
	b, _ := json.Marshal(d)
	if !strings.Contains(string(b), `"deadline_at":"`) || !strings.Contains(string(b), `"command":"cd ./dist`) {
		t.Fatalf("json %s", b)
	}
	for _, later := range []string{"later-120", "later-57"} {
		n.setScreen(read(later))
		blockSession(ft, proto.Session{SessionID: "s1"})
		if now := pendingIDs(ft.s); len(now) != 1 || now[ix.ID] == "" {
			t.Fatalf("%s: cards %v, want only %s", later, now, ix.ID)
		}
	}
}

// The dialog changed under the answer: nothing pressed, the old card is gone (a new one follows); over the route the
// hub relays, 409 with the code, 410 once gone.
func TestResolveScreenChanged(t *testing.T) {
	ft := newFleetTestNoStore(t)
	s := ft.s
	changed := &rpc.Error{Code: screen.PromptChanged, Message: "变了", Data: json.RawMessage(`{"delivered":"none"}`)}
	put := func(id string) {
		pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: id, Kind: proto.IxScreen}, Local: func(context.Context, proto.Resolution) error { return changed }})
	}
	put("scr_a")
	err := s.resolve("scr_a", proto.Resolution{Option: "1"})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != screen.PromptChanged {
		t.Fatalf("got %v", err)
	}
	if len(s.pendingInteractions()) != 0 {
		t.Fatal("the old card stays gone (a new one follows)")
	}
	if err := s.resolve("scr_a", proto.Resolution{}); !errors.Is(err, cardanswer.ErrNotPending) {
		t.Fatalf("second answer: %v", err)
	}
	put("scr_b")
	h := s.fleetHandler(http.NotFoundHandler())
	for _, want := range []int{http.StatusConflict, http.StatusGone} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/interactions/scr_b/resolve", strings.NewReader(`{"option":"1"}`)))
		if w.Code != want {
			t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body)
		}
		if want == http.StatusConflict && !strings.Contains(w.Body.String(), `"code":"prompt_changed"`) {
			t.Fatal(w.Body.String())
		}
	}
}

// ---- Codex cards ----

func TestCodexCardsFollowTheNodesList(t *testing.T) {
	ft, n := newCardFleet(t, false)
	s := ft.s
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "scr_mac_s1", MachineID: "mac", SessionID: "s1", Kind: proto.IxScreen},
		Local: func(context.Context, proto.Resolution) error { return nil }})
	ended := endedCards(s)
	q := proto.Interaction{ID: "cxq_1", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", ExpiresAt: time.Now().Add(time.Hour),
		Questions: []proto.Question{{Question: "Which color?", Options: []proto.QuestionOption{{Label: "Red"}}}}}
	a := proto.Interaction{ID: "cxa_1", SessionID: "s2", Kind: proto.IxPermission, OutwardWrite: true, Agent: "codex", Summary: "curl -sI https://example.com",
		ExpiresAt: time.Now().Add(time.Hour)}
	listCodex(s, q, a)
	if got := pendingIDs(s); len(got) != 2 || got["cxq_1"] != proto.IxQuestion || got["cxa_1"] != proto.IxPermission {
		t.Fatalf("pending %v", got)
	}
	if !ended("scr_mac_s1") {
		t.Fatal("the replaced screen card was never said to be over (the bot's card for it stays open)")
	}
	listCodex(s, q, a)
	listCodex(s, a)
	if got := pendingIDs(s); len(got) != 1 || got["cxa_1"] == "" {
		t.Fatalf("after the question was answered at the computer: %v", got)
	}
	yes := true
	if err := s.resolve("cxa_1", proto.Resolution{Allow: &yes, Always: true}); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	got := n.answers
	n.mu.Unlock()
	if len(got) != 1 || got[0]["id"] != "cxa_1" || got[0]["session_id"] != "s2" ||
		got[0]["resolution"].(map[string]any)["always"] != true {
		t.Fatalf("node asked %v", got)
	}
	if len(pendingIDs(s)) != 0 {
		t.Fatalf("still pending after the answer: %v", pendingIDs(s))
	}
}

type answerProvenanceDevices struct {
	Devices
	owners []bool
}

func (d *answerProvenanceDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == "codex.answer" {
		d.owners = append(d.owners, devicewire.IsOwnerAnswer(ctx))
	}
	return d.Devices.CallNode(ctx, id, method, params)
}

func TestCodexCardAnswerCarriesBusProvenance(t *testing.T) {
	ft, _ := newCardFleet(t, false)
	d := &answerProvenanceDevices{Devices: ft.s.devs}
	ft.s.devs = d
	handler := ft.s.fleetHandler(http.NotFoundHandler())
	for _, owner := range []bool{true, false} {
		id := fmt.Sprintf("cxq_%t", owner)
		listCodex(ft.s, proto.Interaction{ID: id, SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex",
			ExpiresAt: time.Now().Add(time.Hour)})
		response, err := serveHTTP(context.Background(), handler, assistantwire.HTTPRequest{
			Method: http.MethodPost, Path: "/api/v1/interactions/" + id + "/resolve", OwnerAnswer: owner,
			Header: http.Header{"Owner-Answer": {"true"}},
			Body:   []byte(`{"answers":{"Color?":"Red"},"owner_input":true,"owner_answer":true}`),
		}, nil)
		if err != nil || response.Status != http.StatusOK {
			t.Fatalf("resolve with owner=%t: response %+v, error %v", owner, response, err)
		}
	}
	if !slices.Equal(d.owners, []bool{true, false}) {
		t.Errorf("node call provenance: %v", d.owners)
	}
}

// The node could not type the answer (a draft at the computer): the error reaches the app and the card stays; when the
// node says Codex no longer asks it, the card is gone.
func TestCodexCardAnswerRefused(t *testing.T) {
	ft, n := newCardFleet(t, false)
	s := ft.s
	listCodex(s, proto.Interaction{ID: "cxq_1", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", ExpiresAt: time.Now().Add(time.Hour)})
	n.mu.Lock()
	n.err = &rpc.Error{Code: screen.InputDraft, Message: "draft"}
	n.mu.Unlock()
	err := s.resolve("cxq_1", proto.Resolution{Answers: map[string]string{"Which color?": "Red"}})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != screen.InputDraft {
		t.Fatalf("err %v", err)
	}
	if pendingIDs(s)["cxq_1"] == "" {
		t.Fatal("the card did not come back after a refused answer")
	}
	n.mu.Lock()
	n.err = &rpc.Error{Code: screen.PromptChanged, Message: "gone"}
	n.mu.Unlock()
	_ = s.resolve("cxq_1", proto.Resolution{Answers: map[string]string{"Which color?": "Red"}})
	if len(pendingIDs(s)) != 0 {
		t.Fatalf("a card Codex no longer asks came back: %v", pendingIDs(s))
	}
}

// A refused answer leaves the card on the apps: the last thing the hub hears of it is the card again, not that it is
// over, and the bot's card for it stays open.
func TestCodexCardRefusedStaysOnTheApps(t *testing.T) {
	ft, n := newCardFleet(t, false)
	s := ft.s
	ended := endedCards(s)
	listCodex(s, proto.Interaction{ID: "cxq_1", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", ExpiresAt: time.Now().Add(time.Hour)})
	n.mu.Lock()
	n.err = &rpc.Error{Code: screen.InputDraft, Message: "draft"}
	n.mu.Unlock()
	if err := s.resolve("cxq_1", proto.Resolution{Answers: map[string]string{"Which color?": "Red"}}); err == nil {
		t.Fatal("a refused answer reported no error")
	}
	last := ""
	ft.f.mu.Lock()
	for _, tl := range ft.f.told {
		switch tl.event {
		case assistantwire.EventFleetInteraction:
			if strings.Contains(string(tl.params), `"id":"cxq_1"`) {
				last = "interaction"
			}
		case assistantwire.EventFleetResolved:
			if strings.Contains(string(tl.params), `"id":"cxq_1"`) {
				last = "interaction_resolved"
			}
		}
	}
	ft.f.mu.Unlock()
	if last != "interaction" {
		t.Fatalf("the hub last heard %q of a card that is still open", last)
	}
	if ended("cxq_1") {
		t.Fatal("the bot was told a card that is still open is over")
	}
}

// A node that reconnects lists its open cards again: they come back without ringing the phone a second time.
func TestCodexCardsRelistedQuietly(t *testing.T) {
	ft, _ := newCardFleet(t, false)
	s := ft.s
	q := proto.Interaction{ID: "cxq_1", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", ExpiresAt: time.Now().Add(time.Hour)}
	listCodex(s, q)
	s.NodeDetached("mac") // the node went away
	if len(pendingIDs(s)) != 0 {
		t.Fatal("not cancelled with its node")
	}
	listCodex(s, q)
	if pendingIDs(s)["cxq_1"] == "" {
		t.Fatal("not listed again")
	}
	if got := ft.pushesOf(assistantwire.NotifyInput, 2, 200*time.Millisecond); len(got) != 1 {
		t.Fatalf("pushed %d times", len(got))
	}
}

// An async question is not on the terminal's keyboard: no screen card for the bare input box, one for a real dialog,
// and an existing screen card stays when the question's card comes.
func TestCodexAsyncQuestionLeavesTheTerminalCard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the wait passes on the bubble's clock, once all else in it is idle
		ft, n := bubbleCardFleet(t)
		s := ft.s
		q := proto.Interaction{ID: "cxq_1", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", ToolName: "request_user_input_async",
			ExpiresAt: time.Now().Add(time.Hour)}
		listCodex(s, q)
		blocked := []proto.Session{{SessionID: "s1", Status: proto.StatusBlocked}}
		ft.d.setSessions("mac", blocked)
		s.syncScreenInteractions("mac", blocked)
		time.Sleep(500 * time.Millisecond) // sleep-ok: on the bubble's clock, past the screen card's head start
		if got := pendingIDs(s); len(got) != 1 {
			t.Fatalf("a screen card beside the async question for a bare box: %v", got)
		}
		n.setScreen(pickModel)
		s.syncScreenInteractions("mac", blocked)
		got, _ := waitCards(s, 2, 5*time.Second)
		screens := 0
		for _, kind := range got {
			if kind == proto.IxScreen {
				screens++
			}
		}
		if screens != 1 || got["cxq_1"] == "" {
			t.Fatalf("a dialog on screen beside the async question: %v", got)
		}
		listCodex(s, q, proto.Interaction{ID: "cxq_2", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex",
			ToolName: "request_user_input_async", ExpiresAt: time.Now().Add(time.Hour)})
		if got := pendingIDs(s); len(got) != 3 {
			t.Fatalf("the screen card went: %v", got)
		}
	})
}

// ---- plans answered in the terminal ----

func planItems(at time.Time) []proto.Item {
	return []proto.Item{
		{ID: "call#0", Seq: 10, TS: at.Add(-time.Millisecond), Role: "assistant", Kind: proto.KindToolUse,
			ToolName: "ExitPlanMode", ToolUseID: "plan-call"},
		{ID: "result#0", Seq: 11, TS: at.Add(time.Second), Role: "user", Kind: proto.KindToolResult,
			ToolUseID: "plan-call", Text: "The plan was answered in the terminal."},
	}
}

func TestTerminalDismissalHistoryNamesTerminal(t *testing.T) {
	ft := newFleetTest(t)
	at := time.Now()
	ix := proto.Interaction{ID: "terminal-plan", MachineID: "mac", SessionID: "session", Kind: proto.IxPlan,
		ToolName: "ExitPlanMode", CreatedAt: at, ExpiresAt: at.Add(time.Hour), Resumable: true}
	pendCard(ft.s, cardbooktest.Card{Ix: ix})
	ft.s.record(ix)
	ft.event("mac", "interaction.dismiss", map[string]any{"id": ix.ID})
	status, res, err := ft.st.InteractionOutcome(context.Background(), ix.ID)
	if err != nil {
		t.Fatal(err)
	}
	if status != "dismissed" || res == nil || res.AnsweredBy != "terminal" {
		t.Fatalf("terminal dismissal history = %q %+v, want dismissed with answered_by terminal", status, res)
	}
}

func TestTerminalPlanResultClearsTheCardWithoutApprovingAnything(t *testing.T) {
	for _, trigger := range []string{"sessions", "revs"} {
		t.Run(trigger, func(t *testing.T) {
			at := time.Now()
			ft := planFleet(t, true, func(int) ([]proto.Item, bool, error) { return planItems(at), false, nil })
			s := ft.s
			ix := proto.Interaction{ID: "plan", MachineID: "mac", SessionID: "session", Kind: proto.IxPlan,
				ToolName: "ExitPlanMode", CreatedAt: at, ExpiresAt: at.Add(time.Hour), Resumable: true}
			p := pendCard(s, cardbooktest.Card{Ix: ix})
			s.record(ix)
			if trigger == "sessions" {
				ft.sessions("mac", proto.Session{SessionID: "session", Status: proto.StatusWorking})
			} else {
				ft.d.setSessions("mac", []proto.Session{{SessionID: "session", Status: proto.StatusWorking}})
				if !ft.event("mac", "sessions.revs", map[string]any{"revs": map[string]int{"session": 1234}}) {
					t.Fatal("the hub no longer gets the revs")
				}
			}
			ft.waitPending(0)
			select {
			case r := <-cardbooktest.AnswersTo(t, &s.fleet.cards, p):
				if !r.Dismiss || r.Approve != nil || r.Allow != nil || r.Mode != "" {
					t.Fatalf("external completion must only release the obsolete hook: %+v", r)
				}
			case <-time.After(time.Second):
				t.Fatal("the old hook stayed blocked")
			}
			if sess := s.decorated("mac")[0]; sess.PendingInteractions != 0 || sess.State == proto.StateNeedsYou {
				t.Fatalf("session still asks for approval: %+v", sess)
			}
			status, res, _ := ft.st.InteractionOutcome(context.Background(), ix.ID)
			if status != "dismissed" || res == nil || res.AnsweredBy != "terminal" || res.Approve != nil || res.Mode != "" {
				t.Fatalf("terminal decision must name its source without a made-up phone approval: %s %+v", status, res)
			}
			// finished tells the hub after the hook is released: wait for it rather than look once
			waitFor(t, "the hub to get interaction_resolved", func() bool { return len(ft.toldOf(assistantwire.EventFleetResolved)) > 0 })
		})
	}
}

func TestPlanReconcileCrossesAPageAndKeepsUnrelatedApprovals(t *testing.T) {
	at := time.Now()
	items := planItems(at)
	ft := planFleet(t, false, func(before int) ([]proto.Item, bool, error) {
		if before == 0 {
			return items[1:], true, nil
		}
		return items[:1], false, nil
	})
	s := ft.s
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "old-plan", MachineID: "mac", SessionID: "session", Kind: proto.IxPlan,
		ToolName: "ExitPlanMode", CreatedAt: at}})
	permission := pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "permission", MachineID: "mac", SessionID: "session", Kind: proto.IxPermission}})
	question := pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "question", MachineID: "mac", SessionID: "session", Kind: proto.IxQuestion}})
	s.syncPlanInteractions("mac")
	ft.waitPending(2)
	if !s.fleet.cards.IsCurrent(permission) || !s.fleet.cards.IsCurrent(question) {
		t.Fatal("finishing a plan must not answer unrelated questions or permissions")
	}
}

// #3563: Claude Code does not end a PermissionRequest hook whose dialog was answered in the terminal: the tool's card
// stayed on the phone until the hook's timeout. Its tool call's result ends it, as a plan's does; a permission card
// that names no tool call is never guessed at, and one the phone just answered keeps its answer.
func TestTerminalPermissionResultClearsTheCard(t *testing.T) {
	at := time.Now()
	items := []proto.Item{
		{ID: "call#0", Seq: 10, TS: at.Add(-time.Millisecond), Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "bash-call"},
		{ID: "result#0", Seq: 11, TS: at.Add(time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "bash-call", Text: "ok"},
	}
	ft := planFleet(t, true, func(int) ([]proto.Item, bool, error) { return items, false, nil })
	s := ft.s
	ix := proto.Interaction{ID: "perm", MachineID: "mac", SessionID: "session", Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash",
		ToolUseID: "bash-call", CreatedAt: at, ExpiresAt: at.Add(time.Hour), Resumable: true}
	p := pendCard(s, cardbooktest.Card{Ix: ix})
	s.record(ix)
	noID := pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "perm-no-id", MachineID: "mac", SessionID: "session", Kind: proto.IxPermission, OutwardWrite: true,
		ToolName: "Bash", CreatedAt: at}})
	ft.sessions("mac", proto.Session{SessionID: "session", Status: proto.StatusWorking})
	ft.waitPending(1)
	select {
	case r := <-cardbooktest.AnswersTo(t, &s.fleet.cards, p):
		if !r.Dismiss || r.Allow != nil || r.Always {
			t.Fatalf("a terminal answer must only release the hook: %+v", r)
		}
	case <-time.After(time.Second):
		t.Fatal("the hook stayed blocked")
	}
	if status, res, _ := ft.st.InteractionOutcome(context.Background(), ix.ID); status != "dismissed" || res == nil ||
		res.AnsweredBy != "terminal" || res.Allow != nil || res.Always {
		t.Fatalf("terminal decision must name its source without a made-up phone answer: %s %+v", status, res)
	}
	if !s.fleet.cards.IsCurrent(noID) {
		t.Fatal("a permission card without its tool call's id was dismissed by another call's result")
	}
}

func terminalPermissionItems(at time.Time, input json.RawMessage) []proto.Item {
	return []proto.Item{
		{ID: "call#0", Seq: 10, TS: at.Add(-time.Millisecond), Role: "assistant", Kind: proto.KindToolUse,
			ToolName: "Bash", ToolUseID: "bash-call", ToolInput: input},
		{ID: "result#0", Seq: 11, TS: at.Add(2 * time.Minute), Role: "user", Kind: proto.KindToolResult,
			ToolUseID: "bash-call", IsError: true, Text: "Permission for this command was denied by a built-in Claude Code safety check, not by the user."},
	}
}

func TestTerminalPermissionWithoutIDClearsBuiltInDenial(t *testing.T) {
	at := time.Now()
	input := json.RawMessage(`{"command":"rm -f /tmp/persona-stale-permission-test/*"}`)
	items := terminalPermissionItems(at, input)
	ft := planFleet(t, false, func(int) ([]proto.Item, bool, error) { return items, false, nil })
	s := ft.s
	ix := proto.Interaction{ID: "builtin-denial", MachineID: "mac", SessionID: "session", Kind: proto.IxPermission, OutwardWrite: true,
		ToolName: "Bash", ToolInput: input, CreatedAt: at, ExpiresAt: at.Add(time.Hour), Resumable: true}
	p := pendCard(s, cardbooktest.Card{Ix: ix, Route: cardbooktest.HeldBy("", "", nil, nil, at)})
	ft.d.setSessions("mac", []proto.Session{{MachineID: "mac", SessionID: "session", Status: proto.StatusWorking}})
	s.checkPlanInteraction("mac", p)
	if got := s.pendingInteractions(); len(got) != 0 {
		t.Fatalf("built-in denial left the permission card pending: %+v", got)
	}
	select {
	case r := <-cardbooktest.AnswersTo(t, &s.fleet.cards, p):
		if !r.Dismiss || r.Allow != nil || r.Always {
			t.Fatalf("runtime denial must only dismiss the obsolete card: %+v", r)
		}
	default:
		t.Fatal("the permission hook stayed blocked")
	}
	rows := s.decorated("mac")
	if len(rows) != 1 || rows[0].PendingInteractions != 0 || rows[0].State == proto.StateNeedsYou {
		t.Fatalf("the completed session still needs the owner: %+v", rows)
	}
	before := len(ft.toldOf(assistantwire.EventFleetInteraction))
	s.askTick(at.Add(askHoldFor))
	if got := len(ft.toldOf(assistantwire.EventFleetInteraction)); got != before {
		t.Fatal("the obsolete card escalated after the runtime denied it")
	}
}

func TestTerminalPermissionWithoutIDKeepsWaitingCard(t *testing.T) {
	at := time.Now()
	input := json.RawMessage(`{"command":"rm -f /tmp/persona-stale-permission-test/*"}`)
	items := terminalPermissionItems(at, input)[:1]
	ft := planFleet(t, false, func(int) ([]proto.Item, bool, error) { return items, false, nil })
	ix := proto.Interaction{ID: "really-waiting", MachineID: "mac", SessionID: "session", Kind: proto.IxPermission, OutwardWrite: true,
		ToolName: "Bash", ToolInput: input, CreatedAt: at, ExpiresAt: at.Add(time.Hour), Resumable: true}
	p := pendCard(ft.s, cardbooktest.Card{Ix: ix, Route: cardbooktest.HeldBy("", "", nil, nil, at)})
	ft.s.checkPlanInteraction("mac", p)
	if _, ok := ft.s.pendingIx(ix.ID); !ok {
		t.Fatal("a permission call with no result or later activity was dismissed")
	}
	select {
	case r := <-cardbooktest.AnswersTo(t, &ft.s.fleet.cards, p):
		t.Fatalf("a genuinely pending hook was released: %+v", r)
	default:
	}
	before := len(ft.toldOf(assistantwire.EventFleetInteraction))
	ft.s.askTick(at.Add(askHoldFor))
	if got := len(ft.toldOf(assistantwire.EventFleetInteraction)); got <= before {
		t.Fatal("a genuinely waiting permission card did not escalate at its deadline")
	}
}

func TestTerminalReconcileKeepsAPhoneAnswer(t *testing.T) {
	at := time.Now()
	ft := planFleet(t, false, func(int) ([]proto.Item, bool, error) { return planItems(at), false, nil })
	s := ft.s
	p := pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "plan", MachineID: "mac", SessionID: "session", Kind: proto.IxPlan,
		ToolName: "ExitPlanMode", ToolUseID: "plan-call", CreatedAt: at}, Claimed: true})
	s.checkPlanInteraction("mac", p)
	if !s.fleet.cards.IsCurrent(p) {
		t.Fatal("a card the phone answered was dismissed under its answer")
	}
	select {
	case r := <-cardbooktest.AnswersTo(t, &s.fleet.cards, p):
		t.Fatalf("the hook got a dismiss instead of the phone's answer: %+v", r)
	default:
	}
}

func TestAnInFlightPlanReadDoesNotDismissANewerCard(t *testing.T) {
	at := time.Now()
	started, release := make(chan struct{}), make(chan struct{})
	ft := planFleet(t, false, func(int) ([]proto.Item, bool, error) {
		close(started)
		<-release
		return planItems(at), false, nil
	})
	s := ft.s
	old := pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "plan", Kind: proto.IxPlan, ToolName: "ExitPlanMode", CreatedAt: at}})
	done := make(chan struct{})
	go func() { s.checkPlanInteraction("mac", old); close(done) }()
	<-started
	newer := pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "plan", Kind: proto.IxPlan, ToolName: "ExitPlanMode", CreatedAt: at.Add(time.Minute)}})
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("read did not finish")
	}
	if !s.fleet.cards.IsCurrent(newer) {
		t.Fatal("an old read removed a new pending plan")
	}
}

func TestPlanProbeFailureKeepsTheCardAndIsThrottled(t *testing.T) {
	var calls atomic.Int32
	ft := planFleet(t, false, func(int) ([]proto.Item, bool, error) {
		calls.Add(1)
		return nil, false, fmt.Errorf("node read failed")
	})
	s := ft.s
	p := pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "plan", MachineID: "mac", SessionID: "session", Kind: proto.IxPlan,
		ToolName: "ExitPlanMode", CreatedAt: time.Now()}})
	s.syncPlanInteractions("mac")
	deadline := time.Now().Add(time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		s.syncPlanInteractions("mac")
	}
	if calls.Load() != 1 {
		t.Fatalf("one pending plan read, got %d", calls.Load())
	}
	ft.waitPending(1)
	select {
	case r := <-cardbooktest.AnswersTo(t, &s.fleet.cards, p):
		t.Fatalf("a failed read must not release the hook: %+v", r)
	default:
	}
}

// #2872: Claude's answer above a notice is often a numbered list. Its numbers are the conversation's words, not the
// notice's options: the card for that screen must carry no dialog (it would offer the prose as buttons, and answering
// one types a digit into whatever holds the terminal's keyboard), and it stays a card upgradeScreenCard can improve.
func TestScreenCardIgnoresANumberedAnswer(t *testing.T) {
	const noticeUnderNumberedAnswer = `❯ fix the flaky test

⏺ I'll do three things:
  1. Fix the race in the watcher
  2. Add a regression test
  3. Push the branch

✻ Cooked for 12s
────────────────────────────────────
 We're changing auto mode to no longer charge for classifier requests in Claude Code.

 Enter to continue · Esc to cancel
`
	ft, n := newCardFleet(t, false)
	s := ft.s
	shortScreenUpgrade(s) // the placeholder's look-again loop joined below polls every 50 ms
	n.setScreen(noticeUnderNumberedAnswer)
	blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
	got, _ := waitCards(s, 1, 2*time.Second)
	if _, ok := got["scr_mac_s1"]; !ok {
		t.Fatalf("no card for the notice: %v", got)
	}
	for _, ix := range s.pendingInteractions() {
		if ix.SessionID == "s1" && ix.Dialog != nil {
			t.Fatalf("the answer's numbered list became the card's options: %q %+v", ix.Dialog.Question, ix.Dialog.Options)
		}
	}
	n.setScreen(pickModel) // join the placeholder's look-again loop
	waitReplaced(s, "scr_mac_s1", 2*time.Second)
}

// The same Codex question asked again rings the phone again (#3766): after it was handed back to the computer, and
// after it was answered at the computer and asked again a while later. A reconnect's relisting stays quiet.
func TestCodexCardAskedAgainIsAnnounced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the waits (codexAskedAgain as in the product) pass on the bubble's clock
		ft, _ := bubbleCardFleet(t)
		s := ft.s
		a := proto.Interaction{ID: "cxa_1", SessionID: "s2", Kind: proto.IxPermission, OutwardWrite: true, Agent: "codex", Summary: "send project update",
			ExpiresAt: time.Now().Add(time.Hour)}
		listCodex(s, a)
		if got := ft.pushesOf(assistantwire.NotifyInput, 1, time.Second); len(got) != 1 {
			t.Fatalf("first: pushed %d times", len(got))
		}

		// Handed back to the computer, then asked again: a push.
		if err := s.resolve("cxa_1", proto.Resolution{Dismiss: true}); err != nil {
			t.Fatal(err)
		}
		listCodex(s)
		listCodex(s, a)
		if got := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(got) != 2 {
			t.Fatalf("after the hand-back: pushed %d times", len(got))
		}

		// Gone from the list for a moment (a failed read, a reconnect): listed again quietly.
		listCodex(s)
		listCodex(s, a)
		if got := ft.pushesOf(assistantwire.NotifyInput, 3, 200*time.Millisecond); len(got) != 2 {
			t.Fatalf("a quick relisting pushed: %d", len(got))
		}

		// Answered at the computer, asked again a while later: a push.
		listCodex(s)
		time.Sleep(2 * codexAskedAgain) // sleep-ok: on the bubble's clock, past codexAskedAgain
		listCodex(s, a)
		if got := ft.pushesOf(assistantwire.NotifyInput, 3, time.Second); len(got) != 3 {
			t.Fatalf("asked again later: pushed %d times", len(got))
		}
	})
}

// A Codex approval answered from the phone and asked again later rings again (#4105); listed again at once (the
// screen lagging the answer) it stays quiet.
func TestCodexCardAnsweredOnThePhoneAskedAgainIsAnnounced(t *testing.T) {
	shorten(t, &codexAskedAgain, 50*time.Millisecond)
	synctest.Test(t, func(t *testing.T) {
		ft, _ := bubbleCardFleet(t)
		s := ft.s
		a := proto.Interaction{ID: "cxa_1", SessionID: "s2", Kind: proto.IxPermission, OutwardWrite: true, Agent: "codex", Summary: "send project update",
			ExpiresAt: time.Now().Add(time.Hour)}
		yes := true
		listCodex(s, a)
		if got := ft.pushesOf(assistantwire.NotifyInput, 1, time.Second); len(got) != 1 {
			t.Fatalf("first: pushed %d times", len(got))
		}
		if err := s.resolve("cxa_1", proto.Resolution{Allow: &yes}); err != nil {
			t.Fatal(err)
		}
		listCodex(s)
		elapse(2 * codexAskedAgain)
		listCodex(s, a)
		if got := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(got) != 2 {
			t.Fatalf("asked again later: pushed %d times", len(got))
		}
	})
}

// An approval answered on the phone and asked again at once rings at once (#4585): the node lists it again only after
// it saw the dialog leave the screen. A question card answered and listed again at once (its rollout lagging the
// answer) stays quiet for codexAskedAgain.
func TestCodexApprovalAskedAgainAtOnceIsAnnounced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the wait passes on the bubble's clock, once all else in it is idle
		ft, _ := bubbleCardFleet(t)
		s := ft.s
		a := proto.Interaction{ID: "cxa_1", SessionID: "s2", Kind: proto.IxPermission, OutwardWrite: true, Agent: "codex", Summary: "send project update",
			ExpiresAt: time.Now().Add(time.Hour)}
		q := proto.Interaction{ID: "cxq_1", SessionID: "s3", Kind: proto.IxQuestion, Agent: "codex", ExpiresAt: time.Now().Add(time.Hour),
			Questions: []proto.Question{{Question: "Which?", Options: []proto.QuestionOption{{Label: "A"}}}}}
		yes := true
		listCodex(s, a, q)
		if got := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(got) != 2 {
			t.Fatalf("first: pushed %d times", len(got))
		}
		if err := s.resolve("cxa_1", proto.Resolution{Allow: &yes}); err != nil {
			t.Fatal(err)
		}
		if err := s.resolve("cxq_1", proto.Resolution{Answers: map[string]string{"Which?": "A"}}); err != nil {
			t.Fatal(err)
		}
		listCodex(s, a, q) // within a second: the approval asked again, the question's rollout lagging
		got := ft.pushesOf(assistantwire.NotifyInput, 4, 300*time.Millisecond)
		if len(got) != 3 {
			t.Fatalf("pushed %d times, want the approval again and not the question", len(got))
		}
	})
}

// When a Codex card ended is forgotten on its own time, not with when it was announced: a card listed again rings only
// while its end is remembered, and was long enough ago.
func TestCodexEndedPrunedOnItsOwn(t *testing.T) {
	ft, _ := newCardFleet(t, false)
	s := ft.s
	card := func(id, session string) proto.Interaction {
		return proto.Interaction{ID: id, SessionID: session, Kind: proto.IxPermission, OutwardWrite: true, Agent: "codex", Summary: "send project update",
			ExpiresAt: time.Now().Add(time.Hour)}
	}
	old, fresh := card("cxa_old", "s2"), card("cxa_new", "s3")
	listCodex(s, old, fresh)
	if got := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(got) != 2 {
		t.Fatalf("first: pushed %d times", len(got))
	}
	oldCard, _ := s.fleet.cards.PinNamed(old.ID)
	freshCard, _ := s.fleet.cards.PinNamed(fresh.ID)
	listCodex(s)
	ft.waitPending(0)
	s.fleet.cards.NoteEnded(oldCard, time.Now().Add(-2*codexAnnouncedFor))
	s.fleet.cards.NoteEnded(freshCard, time.Now().Add(-2*codexAskedAgain))
	listCodex(s, old, fresh)
	got := ft.pushesOf(assistantwire.NotifyInput, 4, 300*time.Millisecond)
	if len(got) != 3 || got[2].Interaction == nil || got[2].Interaction.ID != fresh.ID {
		t.Fatalf("pruned wrong: pushed %+v, want only %s again, whose end is still remembered", got, fresh.ID)
	}
}

// bubbleCardFleet is newCardFleet(t, false) for a test in a synctest bubble, on the product's timing. A bubble's
// goroutines must end with its test, a failed one's too (else synctest aborts the whole test binary): when it ends, the
// looks after an answer (recheckScreen, the quiet time's) and at a card without a dialog (upgradeScreenCard) run out on
// the bubble's clock, then the fleet queue (inOrder) ends.
func bubbleCardFleet(t *testing.T) (*fleetTest, *cardNode) {
	return bubbleCardFleetWithStore(t, false)
}

func bubbleCardFleetWithStore(t *testing.T, store bool) (*fleetTest, *cardNode) {
	ft, n := newCardFleet(t, store)
	t.Cleanup(func() {
		time.Sleep(screenAnsweredQuiet + screenRecheckFor) // sleep-ok: on the bubble's clock: a retry and the looks again run out
		// An upgrade is counted under upgradeMu, as in drainFleetBackground.
		ft.s.fleet.upgradeMu.Lock()
		ft.s.fleet.upgradeMu.Unlock()
		ft.s.fleet.upgrades.Wait()
		synctest.Wait()
	})
	return ft, n
}

// onlyCard is the one pending card's id.
func onlyCard(t *testing.T, s *Service) string {
	t.Helper()
	got, _ := waitCards(s, 1, 2*time.Second)
	if len(got) != 1 {
		t.Fatalf("cards %v", got)
	}
	for id := range got {
		return id
	}
	return ""
}

// A screen card answered from a notification while the node's next list still calls the agent blocked and the
// answered dialog is still on screen (the keys not landed yet): no second card for it, no second push. The phone
// would ring again for what was just answered, and answering that card again presses the keys twice (#4391).
func TestScreenCardJustAnsweredIsNotAskedAgain(t *testing.T) {
	for _, c := range []struct{ name, screen string }{
		{"a dialog", pickModel},
		{"no dialog read", "  Waiting for something\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // the windows, the quiet time and the waits pass on the bubble's clock
				ft, n := bubbleCardFleet(t)
				s := ft.s
				if c.screen != pickModel {
					s.fleet.upgradeEvery, s.fleet.upgradeFor = 20*time.Millisecond, 600*time.Millisecond
				}
				n.setScreen(c.screen)
				blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
				id := onlyCard(t, s)
				if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, time.Second); len(pushes) != 1 {
					t.Fatalf("first: pushed %d times", len(pushes))
				}
				if err := s.resolve(id, proto.Resolution{Keys: []string{"enter"}, Option: map[bool]string{true: "1"}[c.screen == pickModel]}); err != nil {
					t.Fatal(err)
				}
				time.Sleep(400 * time.Millisecond)                                // sleep-ok: on the bubble's clock, past the first looks again (recheckScreen)
				blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"}) // still blocked, the same screen
				if got, _ := waitCards(s, 1, 300*time.Millisecond); len(got) != 0 {
					t.Fatalf("the answered dialog got a card again: %v", got)
				}
				if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, 100*time.Millisecond); len(pushes) != 1 {
					t.Fatalf("the answered dialog was pushed again: %d pushes", len(pushes))
				}
				n.setScreen("  ⏺ Thinking…\n") // the answer took
				ft.sessions("mac", proto.Session{SessionID: "s1", Agent: "claude", Status: proto.StatusWorking})
			})
		})
	}
}

// A screen card handed back to the computer ("Hand back to the computer", a dismiss): nothing is pressed and the dialog stays on screen, so
// the node keeps listing the agent blocked. The same dialog gets no new card and no second push, however long it
// stays; once the agent moves on, the next dialog is asked as usual (#4867).
func TestScreenCardHandedBackIsNotAskedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the quiet time and the waits pass on the bubble's clock
		ft, n := bubbleCardFleet(t)
		s := ft.s
		n.setScreen(pickModel)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		id := onlyCard(t, s)
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, time.Second); len(pushes) != 1 {
			t.Fatalf("first: pushed %d times", len(pushes))
		}
		if err := s.resolve(id, proto.Resolution{Dismiss: true}); err != nil {
			t.Fatal(err)
		}
		for range 2 { // still blocked on the same dialog, past the answered quiet time too
			time.Sleep(screenAnsweredQuiet + 100*time.Millisecond) // sleep-ok: on the bubble's clock, past the quiet time
			blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
			if got, _ := waitCards(s, 1, 300*time.Millisecond); len(got) != 0 {
				t.Fatalf("the dialog handed back got a card again: %v", got)
			}
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, 100*time.Millisecond); len(pushes) != 1 {
			t.Fatalf("the dialog handed back was pushed again: %d pushes", len(pushes))
		}
		n.setScreen("  ⏺ Thinking…\n") // handled at the computer: the agent works again
		ft.sessions("mac", proto.Session{SessionID: "s1", Agent: "claude", Status: proto.StatusWorking})
		n.setScreen(pickModel) // and later asks the same thing: a new question
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		if got := onlyCard(t, s); got != id {
			t.Fatalf("the next ask is card %q, want %q", got, id)
		}
	})
}

// A card handed back before its dialog could be read is that dialog once it is drawn; a dialog handed back and then
// a screen with something else on it (no dialog read) is another question, asked (#4867).
func TestScreenCardHandedBackHalfDrawn(t *testing.T) {
	t.Run("handed back before the dialog was drawn", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { // the waits pass on the bubble's clock
			ft, n := bubbleCardFleet(t)
			s := ft.s
			n.setScreen("  Waiting for something\n")
			blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
			if err := s.resolve(onlyCard(t, s), proto.Resolution{Dismiss: true}); err != nil {
				t.Fatal(err)
			}
			n.setScreen(pickModel)
			for range 2 {
				blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
				if got, _ := waitCards(s, 1, 2*screenAnsweredQuiet); len(got) != 0 {
					t.Fatalf("the dialog handed back half drawn got a card: %v", got)
				}
			}
		})
	})
	t.Run("something else after the dialog handed back", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { // the waits pass on the bubble's clock
			ft, n := bubbleCardFleet(t)
			s := ft.s
			n.setScreen(pickModel)
			blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
			first := onlyCard(t, s)
			if err := s.resolve(first, proto.Resolution{Dismiss: true}); err != nil {
				t.Fatal(err)
			}
			n.setScreen("  Waiting for something\n")
			blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
			if got := onlyCard(t, s); got == first {
				t.Fatalf("the next question is the card handed back: %q", got)
			}
		})
	})
}

// The answer did not take: the same dialog still there once the quiet time is over is asked again, once.
func TestScreenCardAnswerThatDidNotTakeIsAskedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the quiet time and the waits pass on the bubble's clock
		ft, n := bubbleCardFleet(t)
		s := ft.s
		n.setScreen(pickModel)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		id := onlyCard(t, s)
		if err := s.resolve(id, proto.Resolution{Option: "1"}); err != nil {
			t.Fatal(err)
		}
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		if got, _ := waitCards(s, 1, screenAnsweredQuiet/3); len(got) != 0 {
			t.Fatalf("a card before the quiet time is over: %v", got)
		}
		if got, _ := waitCards(s, 1, screenAnsweredQuiet+time.Second); got[id] == "" {
			t.Fatalf("the dialog still on screen got no card: %v", got)
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 3, 300*time.Millisecond); len(pushes) != 2 {
			t.Fatalf("pushed %d times, want 2", len(pushes))
		}
	})
}

// The agent worked between two prompts that read the same: the second one is a new question, asked at once.
func TestScreenCardSameDialogAfterWorkingIsAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the looks again pass on the bubble's clock
		ft, n := bubbleCardFleet(t)
		s := ft.s
		n.setScreen(pickModel)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		id := onlyCard(t, s)
		if err := s.resolve(id, proto.Resolution{Option: "1"}); err != nil {
			t.Fatal(err)
		}
		ft.sessions("mac", proto.Session{SessionID: "s1", Agent: "claude", Status: proto.StatusWorking})
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		if got, took := waitCards(s, 1, 2*time.Second); got[id] == "" || took > 500*time.Millisecond {
			t.Fatalf("the prompt asked again: %v after %v", got, took)
		}
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(pushes) != 2 {
			t.Fatalf("pushed %d times, want 2", len(pushes))
		}
	})
}

// An answer the node refuses with prompt_changed ends the card too: the same approval asked again later rings.
func TestCodexCardPromptChangedAskedAgainIsAnnounced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the waits (codexAskedAgain as in the product) pass on the bubble's clock
		ft, n := bubbleCardFleet(t)
		s := ft.s
		a := proto.Interaction{ID: "cxa_1", SessionID: "s2", Kind: proto.IxPermission, OutwardWrite: true, Agent: "codex", Summary: "send project update",
			ExpiresAt: time.Now().Add(time.Hour)}
		listCodex(s, a)
		if got := ft.pushesOf(assistantwire.NotifyInput, 1, time.Second); len(got) != 1 {
			t.Fatalf("first: pushed %d times", len(got))
		}
		n.mu.Lock()
		n.err = &rpc.Error{Code: screen.PromptChanged, Message: "gone"}
		n.mu.Unlock()
		yes := true
		_ = s.resolve("cxa_1", proto.Resolution{Allow: &yes})
		if len(pendingIDs(s)) != 0 {
			t.Fatalf("still pending after prompt_changed: %v", pendingIDs(s))
		}
		n.mu.Lock()
		n.err = nil
		n.mu.Unlock()
		listCodex(s, a) // listed again at once (the screen lagging): quiet
		if got := ft.pushesOf(assistantwire.NotifyInput, 2, 200*time.Millisecond); len(got) != 1 {
			t.Fatalf("listed again at once after prompt_changed: pushed %d times", len(got))
		}
		n.mu.Lock()
		n.err = &rpc.Error{Code: screen.PromptChanged, Message: "gone"}
		n.mu.Unlock()
		_ = s.resolve("cxa_1", proto.Resolution{Allow: &yes})
		n.mu.Lock()
		n.err = nil
		n.mu.Unlock()
		listCodex(s)
		time.Sleep(2 * codexAskedAgain) // sleep-ok: on the bubble's clock, past codexAskedAgain
		listCodex(s, a)
		if got := ft.pushesOf(assistantwire.NotifyInput, 2, time.Second); len(got) != 2 {
			t.Fatalf("asked again after prompt_changed: pushed %d times", len(got))
		}
	})
}

// Claude Code's Bypass Permissions confirmation on a fresh pane (blank rows under it down to the bottom) is a card
// with its two choices, answered with the keys that pick each, and nothing is pressed until the user picks one.
// Before, no dialog was read off that screen, so the card offered nothing to choose.
func TestScreenCardOffersTheBypassConfirmationsChoices(t *testing.T) {
	for _, tc := range []struct {
		file, agent  string
		labels, keys []string
	}{
		{"claude-2.1.322-bypass-confirm-160.txt", "claude", []string{"No, exit", "Yes, I accept"}, []string{"down", "enter"}},
		{"codex-0.175-rate-limit-picker.txt", "codex", []string{"Switch to example-mini", "Keep current model", "Keep current model (never show again)"}, []string{"2"}},
	} {
		b, err := os.ReadFile(filepath.Join("..", "screen", "testdata", tc.file))
		if err != nil {
			t.Fatal(err)
		}
		ft, n := newCardFleet(t, false)
		n.setScreen(string(b))
		blockSession(ft, proto.Session{SessionID: "s1", Agent: tc.agent})
		if got, _ := waitCards(ft.s, 1, 5*time.Second); len(got) != 1 {
			t.Fatalf("cards %v", got)
		}
		ix := ft.s.pendingInteractions()[0]
		if ix.Kind != proto.IxScreen || ix.Dialog == nil || len(ix.Dialog.Options) != len(tc.labels) {
			t.Fatalf("card %+v", ix)
		}
		for i, label := range tc.labels {
			if ix.Dialog.Options[i].Label != label {
				t.Fatalf("option %+v", ix.Dialog.Options[i])
			}
		}
		p, err := screencard.Answer("s1", ix.Dialog, proto.Resolution{Option: ix.Dialog.Options[1].Key})
		if err != nil || !slices.Equal(p["keys"].([]string), tc.keys) {
			t.Fatalf("answer %v %v", p, err)
		}
		if !strings.HasPrefix(ix.ID, "scr_mac_s1_") || ix.Dialog.Rev == "" || ix.DecisionClass != proto.DecisionInPerson {
			t.Errorf("card %+v", ix)
		}
	}
}
