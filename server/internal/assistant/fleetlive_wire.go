package assistant

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/proto"
)

// The fleet's live content's side of the root package (internal/assistant/fleetlive): the component on first use, its
// Host, what the counts view and the conversations' trays keep between the live loop's rounds, and the root's names
// for what task_close_work.go and fleet_sessions.go call.

// liveState is what the live loop's rounds keep in the root: the counts view's and the trays', and the live content's
// component.
type liveState struct {
	component atomic.Pointer[fleetlive.Component] // the Live Activity's content and Persona Link's summary (fleetLive)

	mu         sync.Mutex
	countsTold bool            // the hub has the counts view the live loop made last (counts_view.go)
	counts     countsTeller    // the live loop's own
	trays      traytell.Teller // the conversations' trays (counts_view.go tellTrays, #25810)
}

// fleetLive is the fleet's live content (internal/assistant/fleetlive). A Service gets it at its first use, a Service
// a test builds as a literal too.
func (s *Service) fleetLive() *fleetlive.Component {
	l := &s.fleet.live
	if c := l.component.Load(); c != nil {
		return c
	}
	l.component.CompareAndSwap(nil, fleetlive.New(fleetLiveHost{s, s}))
	return l.component.Load()
}

// liveChanged: what the fleet is made of may have changed; force: tell the hub even when it did not
// (fleet_sessions.go).
func (s *Service) liveChanged(force bool) { s.fleetLive().LiveChanged(force) }

// sessionTitle is an agent's title for people before it is clipped (task_close_work.go).
var sessionTitle = fleetlive.SessionTitle

// fleetLiveHost is the live content's Host: the Service it forwards to, held in a field (platform_host.go says why).
type fleetLiveHost struct {
	platform.Base
	s *Service
}

var _ fleetlive.Host = fleetLiveHost{}

func (h fleetLiveHost) Computers() ports.Devices { return h.s.devs }

type liveInventory struct {
	s       *Service
	cutoffs map[[2]string]time.Time
}

func (h fleetLiveHost) ReadRound() fleetlive.RoundReader {
	return &liveInventory{h.s, h.s.supersededCutoffs()}
}

func (r *liveInventory) DecoratedInto(machine string, buf []proto.Session) []proto.Session {
	return r.s.decoratedInto(machine, buf, inventoryOption{round: r})
}

func (h fleetLiveHost) FleetMachines() []fleetlive.Machine {
	machines := h.s.fleetMachines()
	out := make([]fleetlive.Machine, len(machines))
	for i, m := range machines {
		out[i] = fleetlive.NewMachine(m.ID, m.Name)
	}
	return out
}

func (h fleetLiveHost) FleetOn() bool { return h.s.fleetOn() }

func (h fleetLiveHost) ForgetCountsTold() {
	l := &h.s.fleet.live
	l.mu.Lock()
	l.countsTold = false
	l.mu.Unlock()
}

func (h fleetLiveHost) HideAgentIntroducedUnread(ctx context.Context) bool {
	return h.s.hideAgentIntroducedUnread(ctx)
}

func (h fleetLiveHost) Hub() ports.Hub { return h.s.hub }

func (h fleetLiveHost) MachineName(id string) string { return h.s.machineName(id) }

func (h fleetLiveHost) MutedAs(machineID, sessionID, space string) bool {
	return h.s.mutedAs(machineID, sessionID, space)
}

func (h fleetLiveHost) PruneRemovedFoldMachines() { h.s.pruneRemovedFoldMachines() }

func (h fleetLiveHost) TellCounts(v assistantwire.CountsView) { h.s.tellCounts(v) }

func (h fleetLiveHost) TellTrays(agents, quiet []fleetlive.Input, ixs []proto.Interaction) {
	h.s.tellTrays(agents, quiet, ixs)
}

func (h fleetLiveHost) TodoCounts() opt.Option[assistantwire.TodoCounts] {
	return h.s.fleet.live.counts.todos.kept()
}

func (h fleetLiveHost) TurnStarts() func(key string) time.Time { return h.s.turnsBook().StartOf }

func (r *liveInventory) VisiblePendingCards() ([]proto.Interaction, map[string]bool) {
	return r.s.visiblePendingCards(inventoryOption{round: r})
}
