package node

import (
	"context"
	"slices"
	"strings"
	"time"

	termherdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// Watcher signals, pacing and subscription/backoff loops moved to
// agentexec/termhost/herdr (signals.go, events_run.go). This file keeps the
// Node-bound snapshot/registry methods, the engine lock and historical aliases.

const slowSnapshot = termherdr.SlowSnapshot

type watcherSignals = termherdr.WatcherSignals

func newWatcherSignals() *watcherSignals { return termherdr.NewWatcherSignals() }

// herdrEvents is the Node-local view of the extracted event core. The embedded
// pointer promotes the core methods; isLive keeps the historical unexported
// predicate so the frozen Orca host test stays unchanged.
type herdrEvents struct {
	*termherdr.Events
}

func newHerdrEvents() *herdrEvents { return &herdrEvents{Events: termherdr.NewEvents()} }

func (e *herdrEvents) isLive() bool { return e.Events.IsLive() }

// settle stays as a package name for white-box callers/tests; the pacing test
// that shortens ListEvery lives in package herdr where the live core var is.
const settle = termherdr.Settle

func nextChange(ctx context.Context, tick <-chan time.Time, sigs map[string]*watcherSignals, listed time.Time) (map[string]bool, bool) {
	return termherdr.NextChange(ctx, tick, sigs, listed)
}

func pace(sigs map[string]*watcherSignals, listed time.Time) { termherdr.Pace(sigs, listed) }

// watchHerdr keeps the Herdr event subscription open; the loop is the extracted
// core, the Node supplies hosts/panes/logging.
func (n *Node) watchHerdr(ctx context.Context) {
	termherdr.RunHerdrWatch(ctx, n.events.Events, herdrWatchDeps{n: n})
}

// livePanes are the herdr panes of the last snapshot's agents, sorted.
func (n *Node) livePanes() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	panes := make([]string, 0, len(n.agents))
	for _, a := range n.agents {
		if n.hosts.Ref(a.PaneID).Kind != host.Herdr {
			continue
		}
		if a.PaneID != "" && !slices.Contains(panes, a.PaneID) {
			panes = append(panes, a.PaneID)
		}
	}
	slices.Sort(panes)
	return panes
}

// panesChanged resubscribes when a snapshot shows agents in panes the subscription
// does not cover.
func (n *Node) panesChanged() {
	if n.events == nil {
		return
	}
	n.events.RequestResubscribe(strings.Join(n.livePanes(), " "))
}

// hostDue says whether the host needs a snapshot on this tick.
func (n *Node) hostDue(kind string, last time.Time, kicked bool) bool {
	sig, ok := n.watcherSignal(kind)
	if !ok {
		return true
	}
	return termherdr.HostDue(sig, last, kicked, n.hostHasTraex(kind))
}

// hostHasTraex reports whether the host's last snapshot holds a live compatible
// CLI agent whose spinner title emits no event.
func (n *Node) hostHasTraex(kind string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, a := range n.agents {
		if a.Agent == traexAgent && n.hosts.Ref(a.PaneID).Kind == kind {
			return true
		}
	}
	return false
}

// resetSignals creates one change signal per registered watcher host, reusing
// the herdr event state. It runs with n.eng.mu held (and at construction).
func (n *Node) resetSignals() {
	if n.events == nil { // tests construct bare Nodes; production's New always sets it
		n.events = newHerdrEvents()
	}
	sigs := map[string]*watcherSignals{}
	for _, h := range n.hosts.All() {
		if _, ok := h.(host.Watcher); !ok {
			continue
		}
		if h.Kind() == host.Herdr {
			sigs[host.Herdr] = n.events.Signal()
		} else {
			sigs[h.Kind()] = newWatcherSignals()
		}
	}
	n.hostSig = sigs
}

// watcherSignal is the registered host's change signal, false when none.
func (n *Node) watcherSignal(kind string) (*watcherSignals, bool) {
	n.eng.mu.Lock()
	defer n.eng.mu.Unlock()
	sig, ok := n.hostSig[kind]
	return sig, ok
}

// signalSnapshot is a copy of the watcher signals for one poll tick.
func (n *Node) signalSnapshot() map[string]*watcherSignals {
	n.eng.mu.Lock()
	defer n.eng.mu.Unlock()
	out := make(map[string]*watcherSignals, len(n.hostSig))
	for k, v := range n.hostSig {
		out[k] = v
	}
	return out
}

// watchHost keeps a non-Herdr watcher's stream open; the loop is the core.
func (n *Node) watchHost(ctx context.Context, w host.Watcher, sig *watcherSignals) {
	termherdr.RunHostWatch(ctx, w, sig)
}
