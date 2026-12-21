// The watcher-signal and event-pacing core for the Herdr cluster. It is the
// execution-domain half of the node's event loop: one change signal per watcher
// host, the pane-subscription bookkeeping for the Herdr event stream, and the
// reflect-based turn pacing shared by every host. The node supplies the host
// registry, agent snapshot and logger through the Manager/Deps.
//
// This file is a faithful move of the pure bodies that used to live in
// internal/node/herdrevents.go; timing and channel semantics are unchanged.

package herdr

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"time"
)

// SlowSnapshot is how often the node snapshots a host while its events arrive.
const SlowSnapshot = 10 * time.Second

// ListEvery is the minimum gap between two rebuilt lists on ordinary events. It
// is a variable so tests can shorten the pacing window.
var ListEvery = time.Second

// Settle is how long a burst of events is let arrive before the one snapshot.
const Settle = 50 * time.Millisecond

// WatcherSignals is one watcher host's stream liveness and its change channel
// (buffered 1). Every field is unexported; construct with NewWatcherSignals.
type WatcherSignals struct {
	live   atomic.Int64 // the watcher whose subscription is streaming (watcherID), 0: none
	nextID atomic.Int64
	kick   chan struct{} // something changed: snapshot this host now (buffered 1)
	urgent atomic.Bool   // the change is a card's (an agent started or stopped waiting for the user): no pacing
}

// NewWatcherSignals returns a signal set with its buffered kick channel.
func NewWatcherSignals() *WatcherSignals { return &WatcherSignals{kick: make(chan struct{}, 1)} }

// WatcherID is a new watcher's own id: a watcher that stops clears only its own
// live state, never the one of the watcher that replaced it (an engine switch).
func (s *WatcherSignals) WatcherID() int64 { return s.nextID.Add(1) }

// SetLive marks the streaming watcher id.
func (s *WatcherSignals) SetLive(id int64) { s.live.Store(id) }

// ClearLive clears liveness only when it still holds id.
func (s *WatcherSignals) ClearLive(id int64) { s.live.CompareAndSwap(id, 0) }

// IsLive reports whether some watcher stream is live.
func (s *WatcherSignals) IsLive() bool { return s.live.Load() != 0 }

// Poke announces a change; urgent marks a card change that bypasses pacing.
func (s *WatcherSignals) Poke(urgent bool) {
	if urgent {
		s.urgent.Store(true)
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Drained reports whether the stream announced a change since the last tick,
// clearing the marker either way.
func (s *WatcherSignals) Drained() bool {
	select {
	case <-s.kick:
		return true
	default:
		return false
	}
}

// KickChan exposes the buffered change channel for the reflect select.
func (s *WatcherSignals) KickChan() <-chan struct{} { return s.kick }

// Urgent reports whether an urgent card change is pending.
func (s *WatcherSignals) Urgent() bool { return s.urgent.Load() }

// ClearUrgent clears the urgent marker after a snapshot.
func (s *WatcherSignals) ClearUrgent() { s.urgent.Store(false) }

// Events is the Herdr watcher's signals plus the state of its pane-aware
// subscription. The embedded signal set is reached through Signal so no
// exported field is exposed.
type Events struct {
	sig *WatcherSignals

	mu       sync.Mutex
	panes    string             // the pane set subscribed to, sorted and joined
	resub    context.CancelFunc // ends the current subscription so a new one covers the new pane set
	resubbed bool               // the current subscription was ended by resub, not by Herdr
}

// NewEvents returns an Events value with its signal set.
func NewEvents() *Events { return &Events{sig: NewWatcherSignals()} }

// Signal returns the embedded watcher signal set.
func (e *Events) Signal() *WatcherSignals { return e.sig }

// WatcherID is the embedded signal's new watcher id.
func (e *Events) WatcherID() int64 { return e.sig.WatcherID() }

// SetLive marks the streaming watcher id.
func (e *Events) SetLive(id int64) { e.sig.SetLive(id) }

// ClearLive clears liveness only when it still holds id.
func (e *Events) ClearLive(id int64) { e.sig.ClearLive(id) }

// IsLive reports whether the embedded signal has a live watcher.
func (e *Events) IsLive() bool { return e.sig.IsLive() }

// Poke announces a change on the embedded signal.
func (e *Events) Poke(urgent bool) { e.sig.Poke(urgent) }

// Drained reports whether the embedded signal had a kick, clearing it.
func (e *Events) Drained() bool { return e.sig.Drained() }

// Panes returns the subscribed pane key.
func (e *Events) Panes() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.panes
}

// Resubbed reports whether the current subscription was ended by a resub.
func (e *Events) Resubbed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.resubbed
}

// SetSubscription records the current pane key and its cancel function.
func (e *Events) SetSubscription(panes string, cancel context.CancelFunc) {
	e.mu.Lock()
	e.panes, e.resub, e.resubbed = panes, cancel, false
	e.mu.Unlock()
}

// TakeResubbed returns and clears the resubbed flag.
func (e *Events) TakeResubbed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	v := e.resubbed
	e.resubbed = false
	return v
}

// RequestResubscribe ends the active subscription when key differs from the
// subscribed pane set and marks it resubbed. It reports whether it fired.
func (e *Events) RequestResubscribe(key string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.resub != nil && key != e.panes {
		e.panes, e.resubbed = key, true
		e.resub()
		return true
	}
	return false
}

// NextChange waits for the turn's next change: a tick, or a change a host's
// stream announced. It returns the hosts that announced one (none on a plain
// tick), after pacing them, and false once ctx ends.
func NextChange(ctx context.Context, tick <-chan time.Time, sigs map[string]*WatcherSignals, listed time.Time) (map[string]bool, bool) {
	kinds := make([]string, 0, len(sigs))
	cases := []reflect.SelectCase{
		{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(ctx.Done())},
		{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(tick)},
	}
	for kind, sig := range sigs {
		kinds = append(kinds, kind)
		cases = append(cases, reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(sig.KickChan())})
	}
	chosen, _, _ := reflect.Select(cases)
	if chosen == 0 {
		return nil, false
	}
	kicked := map[string]bool{}
	if chosen > 1 {
		// The select took this host's marker: it is kicked though it has none left to drain (#751).
		kicked[kinds[chosen-2]] = true
		Pace(sigs, listed)
	}
	// What came meanwhile goes into the same snapshot.
	for kind, sig := range sigs {
		if sig.Drained() {
			kicked[kind] = true
		}
	}
	for kind := range kicked {
		sigs[kind].ClearUrgent()
	}
	return kicked, true
}

// Pace waits settle, then until ListEvery after the last rebuild unless a host's
// change is urgent (a card's).
func Pace(sigs map[string]*WatcherSignals, listed time.Time) {
	start := time.Now()
	until := listed.Add(ListEvery)
	if until.Before(start.Add(Settle)) {
		until = start.Add(Settle)
	}
	for {
		now := time.Now()
		if !now.Before(until) || now.Sub(start) >= Settle && AnyUrgent(sigs) {
			return
		}
		time.Sleep(min(until.Sub(now), Settle/2))
	}
}

// AnyUrgent reports whether any host has a pending urgent card change.
func AnyUrgent(sigs map[string]*WatcherSignals) bool {
	for _, sig := range sigs {
		if sig.Urgent() {
			return true
		}
	}
	return false
}
