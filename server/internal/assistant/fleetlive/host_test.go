package fleetlive

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, one machine "mac" listing sessions, the cards
// in cards (told: told), and mutes by session id. It has no hub and no devices, and the fleet is off: a test that
// needs one of those gives this struct the field that says it.
type fakeHost struct {
	*platformtest.FakeBase
	sessions []proto.Session
	cards    []proto.Interaction
	told     map[string]bool
	muted    map[string]bool
	pruned   int
}

func (*fakeHost) Computers() ports.Devices { return nil }

func (h *fakeHost) ReadRound() RoundReader { return h }

func (h *fakeHost) DecoratedInto(machine string, buf []proto.Session) []proto.Session {
	return append(buf[:0], h.sessions...)
}

func (*fakeHost) FleetMachines() []Machine { return []Machine{NewMachine("mac", "Mac")} }

func (*fakeHost) FleetOn() bool { return false }

func (*fakeHost) ForgetCountsTold() {}

func (*fakeHost) HideAgentIntroducedUnread(context.Context) bool { return false }

func (*fakeHost) Hub() ports.Hub { return nil }

func (*fakeHost) MachineName(id string) string { return id }

func (h *fakeHost) MutedAs(_, sessionID, _ string) bool { return h.muted[sessionID] }

func (h *fakeHost) PruneRemovedFoldMachines() { h.pruned++ }

func (*fakeHost) TellCounts(assistantwire.CountsView) {}

func (*fakeHost) TellTrays(_, _ []Input, _ []proto.Interaction) {}

func (*fakeHost) TodoCounts() opt.Option[assistantwire.TodoCounts] {
	return opt.None[assistantwire.TodoCounts]()
}

func (*fakeHost) TurnStarts() func(key string) time.Time {
	return func(string) time.Time { return time.Time{} }
}

func (h *fakeHost) VisiblePendingCards() ([]proto.Interaction, map[string]bool) {
	return h.cards, h.told
}

var _ Host = (*fakeHost)(nil)

// The component is made from a Host alone, and reads the fleet through it: the card of an agent that needs the user,
// told, is what Persona Link's summary rings for, unless the user muted the agent; a card of an agent the machine no
// longer lists is not; and every look prunes the folds of machines that went.
func TestNewTakesNoService(t *testing.T) {
	at := time.Date(2026, 11, 9, 7, 0, 0, 0, time.UTC)
	card := proto.Interaction{ID: "ix-1", MachineID: "mac", SessionID: "s-1", Kind: proto.IxQuestion, CreatedAt: at}
	h := &fakeHost{
		FakeBase: platformtest.NewBase(t),
		sessions: []proto.Session{{MachineID: "mac", SessionID: "s-1", State: proto.StateNeedsYou, UpdatedAt: at}},
		cards:    []proto.Interaction{card},
		told:     map[string]bool{"ix-1": true},
		muted:    map[string]bool{},
	}
	c := New(h)
	if !c.LinkCovers(card) {
		t.Fatal("the told card of an agent that needs the user is not what Persona Link's summary rings for")
	}
	h.muted["s-1"] = true
	if c.LinkCovers(card) {
		t.Fatal("Persona Link's summary rings for a muted agent's card")
	}
	h.muted["s-1"] = false
	h.sessions = nil
	if c.LinkCovers(card) {
		t.Fatal("Persona Link's summary rings for a card of an agent its machine no longer lists")
	}
	if h.pruned != 3 {
		t.Fatalf("pruned the removed machines' folds %d times in 3 looks", h.pruned)
	}
	c.LiveChanged(true) // the fleet is off: nothing to tell, nothing to wait for
}

// A task changes between machine reads. The next round must reflect the change
// even with the same kept arrays. The current round uses one ownership view for
// both lists and the ambient cards.
type changingHost struct {
	*fakeHost
	closed bool
	reads  int
}

func (*changingHost) FleetMachines() []Machine {
	return []Machine{NewMachine("first", "First"), NewMachine("second", "Second")}
}

func (h *changingHost) ReadRound() RoundReader {
	h.reads++
	return changingRead{h, h.closed}
}

type changingRead struct {
	host   *changingHost
	closed bool
}

func (r changingRead) DecoratedInto(machine string, buf []proto.Session) []proto.Session {
	if machine == "first" {
		r.host.closed = !r.host.closed
	}
	row := proto.Session{MachineID: machine, SessionID: "agent", State: proto.StateIdle}
	if !r.closed {
		row.State = proto.StateNeedsYou
	}
	return append(buf[:0], row)
}

func (r changingRead) VisiblePendingCards() ([]proto.Interaction, map[string]bool) {
	if r.closed {
		return nil, nil
	}
	return r.host.VisiblePendingCards()
}

func TestRoundReadsOneOwnershipView(t *testing.T) {
	h := &changingHost{fakeHost: &fakeHost{
		FakeBase: platformtest.NewBase(t),
		cards:    []proto.Interaction{{ID: "card", MachineID: "second", SessionID: "agent", Kind: proto.IxQuestion}},
		told:     map[string]bool{"card": true},
	}}
	c := New(h)
	kept := map[string][]proto.Session{}
	for i, want := range []string{proto.StateNeedsYou, proto.StateIdle, proto.StateNeedsYou} {
		agents, cards, told := c.fleetInputsInto(kept)
		if h.reads != i+1 || len(agents) != 2 {
			t.Fatalf("round %d: %d reads to date, %d agents", i, h.reads, len(agents))
		}
		for _, a := range agents {
			if a.Session.State != want {
				t.Fatalf("round %d, %s: state %q, want %q", i, a.Machine, a.Session.State, want)
			}
		}
		if (len(cards) == 1) != (want == proto.StateNeedsYou) || told["card"] != (want == proto.StateNeedsYou) {
			t.Fatalf("round %d: cards %v told %v, want %q", i, cards, told, want)
		}
	}
}

type stubHub struct {
	ports.Hub
	tells   atomic.Int32
	onFirst func()
}

func (h *stubHub) Tell(event string, _ any) error {
	if event == assistantwire.EventFleetLive {
		if h.tells.Add(1) == 1 && h.onFirst != nil {
			h.onFirst()
		}
	}
	return nil
}

type stubDevices struct {
	ports.Devices
}

func (stubDevices) Usage() assistantwire.UsageSummary { return assistantwire.UsageSummary{} }
func (stubDevices) SetAttention(link.Attention)       {}

type liveTestHost struct {
	*fakeHost
	hub  ports.Hub
	devs ports.Devices
}

func (*liveTestHost) FleetOn() bool              { return true }
func (h *liveTestHost) Hub() ports.Hub           { return h.hub }
func (h *liveTestHost) Computers() ports.Devices { return h.devs }

// A forced LiveChanged(true) arriving while Hub().Tell is in flight must not be erased when
// that Tell returns, so the reconnected hub still receives the next identical EventFleetLive.
func TestTellLiveForceDuringInFlightTellResendsToReconnectedHub(t *testing.T) {
	hub := &stubHub{}
	h := &liveTestHost{
		fakeHost: &fakeHost{FakeBase: platformtest.NewBase(t)},
		hub:      hub,
		devs:     stubDevices{},
	}
	c := New(h)
	hub.onFirst = func() { c.LiveChanged(true) }

	st := assistantwire.FleetState{Phase: assistantwire.FleetPhaseWorking, Working: 1}
	c.tellLive(st)
	c.tellLive(st)
	if got := hub.tells.Load(); got != 2 {
		t.Fatalf("EventFleetLive tells = %d, want 2 after concurrent LiveChanged(true)", got)
	}
}

// Canceling Loop's context during the 100 ms signal debounce must stop immediately without
// waiting out the sleep or running an extra fleet round after shutdown.
func TestLoopStopsPromptlyWhenCanceledDuringSignalDebounce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &stubHub{}
		h := &liveTestHost{
			fakeHost: &fakeHost{
				FakeBase: platformtest.NewBase(t),
				sessions: []proto.Session{{MachineID: "mac", SessionID: "s-1", State: proto.StateWorking}},
			},
			hub:  hub,
			devs: stubDevices{},
		}
		c := New(h)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Loop(ctx)
		}()
		synctest.Wait()

		c.LiveChanged(false)
		<-time.After(50 * time.Millisecond)
		canceledAt := time.Now()
		cancel()
		<-done

		if waited := time.Since(canceledAt); waited != 0 {
			t.Fatalf("Loop waited %v past cancellation", waited)
		}
		if got := hub.tells.Load(); got != 0 {
			t.Fatalf("Loop sent %d EventFleetLive messages after cancellation, want 0", got)
		}
	})
}
