package main

// Hub-facing invalidation for this extension's memory_sources contribution.
//
// The hub's memory source cache used to notice changes only on its periodic refresh. A write that
// changes memory.entries can therefore take up to a minute to reach recall. After a durable local
// change the extension sends "memory.changed" with its contribution id and a process-local,
// monotonically increasing generation. The hub deduplicates generations per child process and
// re-reads only the affected source.
//
// Delivery is deliberately best effort: an older hub may not know the event, the peer may be
// closed, and ext.Hub.Notify has no context or timeout. Callers only enqueue a coalesced update;
// the real write runs on a timer goroutine, and a nil or partially initialized hub is contained
// with a panic recover. Notification failures never affect the state write that triggered them.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	memoryChangedEventName = "memory.changed"
	// memoryChangedDefaultReason keeps payloads useful for invalidations whose caller did not
	// identify the write path.
	memoryChangedDefaultReason = "state_changed"
	// memoryChangedDebounce coalesces a burst of cache invalidations (live-delta append, primary
	// save, portrait/ledger propagation) into one hub notification carrying the latest generation.
	memoryChangedDebounce = 120 * time.Millisecond
	// memoryChangedMaxWait bounds how long a continuously refreshed pending event can be delayed.
	memoryChangedMaxWait = time.Second
	// memoryChangedCloseWait bounds the small graceful-shutdown wait for an in-flight notify.
	memoryChangedCloseWait = 150 * time.Millisecond
	memoryChangedReasonMax = 80
)

var errMemoryChangedHubUnavailable = errors.New("memory.changed hub unavailable")

// memoryChangedParams is the wire payload for the hub memory.changed event. Every field is optional on the wire,
// but this extension always names its contribution and sends a positive generation.
type memoryChangedParams struct {
	Contribution   string `json:"contribution,omitempty"`
	DataGeneration uint64 `json:"data_generation,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// memoryChangedSendFunc is the test seam. Production uses sendMemoryChangedToHub below.
type memoryChangedSendFunc func(memoryChangedParams) error

type memoryChangedNotifier struct {
	mu sync.Mutex
	// generation is process-local and starts at 1. The hub tracks the child process generation and
	// resets its last-seen value after a restart, so starting again at 1 is safe.
	generation atomic.Uint64

	enabled  bool          // false until app.init finishes its first publish; setSender enables unit test notifiers
	debounce time.Duration // zero selects memoryChangedDebounce
	maxWait  time.Duration // zero selects memoryChangedMaxWait
	sender   memoryChangedSendFunc

	timer    *time.Timer
	timerSeq uint64

	pending      memoryChangedParams
	pendingSet   bool
	pendingSince time.Time
	hub          *ext.Hub

	inflight     int
	inflightDone chan struct{}
	// redeliver is set when the debounce timer fires during an in-flight send. The current sender
	// immediately continues with the latest pending value instead of polling on a short timer.
	redeliver bool
	closed    bool

	// idleCh is non-nil while an event is pending or being delivered and is closed when the
	// notifier becomes idle again. It gives tests and Close a deterministic wait without polling.
	idleCh chan struct{}
}

type memoryChangedDelivery struct {
	params memoryChangedParams
	hub    *ext.Hub
	sender memoryChangedSendFunc
	done   chan struct{}
}

func normalizeMemoryChangedReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return memoryChangedDefaultReason
	}
	runes := []rune(reason)
	if len(runes) > memoryChangedReasonMax {
		reason = string(runes[:memoryChangedReasonMax])
	}
	return reason
}

// setSender installs the optional test sender and enables the notifier.
func (n *memoryChangedNotifier) setSender(sender memoryChangedSendFunc) {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.sender = sender
	n.enabled = true
	n.mu.Unlock()
}

// enable activates production notifications after the first cold-start publish.
func (n *memoryChangedNotifier) enable(hub *ext.Hub) {
	if n == nil {
		return
	}
	n.mu.Lock()
	if !n.closed {
		n.enabled = true
		if hub != nil {
			n.hub = hub
		}
	}
	n.mu.Unlock()
}

func (n *memoryChangedNotifier) debounceDelayLocked(wasPending bool) time.Duration {
	delay := n.debounce
	if delay <= 0 {
		delay = memoryChangedDebounce
	}
	if !wasPending || n.pendingSince.IsZero() {
		return delay
	}
	maxWait := n.maxWait
	if maxWait <= 0 {
		maxWait = memoryChangedMaxWait
	}
	if remaining := maxWait - time.Since(n.pendingSince); remaining < delay {
		if remaining < 0 {
			remaining = 0
		}
		delay = remaining
	}
	return delay
}

// notify coalesces one state change. It never calls the hub on the caller's goroutine and never
// returns an error: a missing hub or a failed notification cannot roll back or block a local write.
func (n *memoryChangedNotifier) notify(hub *ext.Hub, reason string) {
	if n == nil {
		return
	}
	n.mu.Lock()
	if hub == nil {
		hub = n.hub
	}
	if n.closed || !n.enabled || (n.sender == nil && hub == nil) {
		n.mu.Unlock()
		return
	}
	wasPending := n.pendingSet
	if !wasPending {
		n.pendingSince = time.Now()
	}
	if n.idleCh == nil {
		n.idleCh = make(chan struct{})
	}
	gen := n.generation.Add(1)
	n.pending = memoryChangedParams{
		Contribution:   memorySourceID,
		DataGeneration: gen,
		Reason:         normalizeMemoryChangedReason(reason),
	}
	n.pendingSet = true
	n.hub = hub
	n.timerSeq++
	seq := n.timerSeq
	if n.timer != nil {
		n.timer.Stop()
	}
	delay := n.debounceDelayLocked(wasPending)
	n.timer = time.AfterFunc(delay, func() { n.fire(seq) })
	n.mu.Unlock()
}

// beginDeliveryLocked captures the latest pending event and marks one send in flight.
func (n *memoryChangedNotifier) beginDeliveryLocked() memoryChangedDelivery {
	d := memoryChangedDelivery{
		params: n.pending,
		hub:    n.hub,
		sender: n.sender,
		done:   make(chan struct{}),
	}
	n.pendingSet = false
	n.redeliver = false
	if n.timer != nil {
		n.timer.Stop()
		n.timer = nil
	}
	// Invalidate the AfterFunc token for the pending event now being delivered.
	n.timerSeq++
	n.inflight++
	n.inflightDone = d.done
	return d
}

func (n *memoryChangedNotifier) endDeliveryLocked(d memoryChangedDelivery) {
	n.inflight--
	close(d.done)
	if n.inflightDone == d.done {
		n.inflightDone = nil
	}
}

// fire sends the latest pending event unless a newer notify superseded this timer generation.
// If another send is in flight, it only marks redeliver; the current sender immediately continues
// with the newest pending value after it returns, without polling.
func (n *memoryChangedNotifier) fire(seq uint64) {
	n.mu.Lock()
	if n.closed || seq != n.timerSeq || !n.pendingSet {
		n.mu.Unlock()
		return
	}
	if n.inflight > 0 {
		if n.timer != nil {
			n.timer.Stop()
		}
		n.timer = nil
		n.redeliver = true
		n.mu.Unlock()
		return
	}
	for {
		d := n.beginDeliveryLocked()
		n.mu.Unlock()

		n.deliver(d.sender, d.hub, d.params)

		n.mu.Lock()
		n.endDeliveryLocked(d)
		if !n.closed && n.pendingSet && n.redeliver {
			// A timer fired while the previous send was blocked. Send the newest pending generation
			// immediately and serially in this same goroutine.
			n.redeliver = false
			continue
		}
		n.finishLocked()
		n.mu.Unlock()
		return
	}
}

func (n *memoryChangedNotifier) deliver(sender memoryChangedSendFunc, hub *ext.Hub, p memoryChangedParams) {
	if sender != nil {
		// A test hook is still untrusted at the process boundary: contain a panic just like the
		// production hub wrapper.
		defer func() { _ = recover() }()
		_ = sender(p)
		return
	}
	_ = sendMemoryChangedToHub(hub, p)
}

// sendMemoryChangedToHub contains both a nil hub and an ext.Hub whose peer was never initialized
// (tests and partially constructed runs). ext.Hub.Notify otherwise writes an event and returns
// peer-closed errors once the connection is gone.
func sendMemoryChangedToHub(hub *ext.Hub, p memoryChangedParams) (err error) {
	if hub == nil {
		return errMemoryChangedHubUnavailable
	}
	defer func() {
		if recover() != nil {
			err = errMemoryChangedHubUnavailable
		}
	}()
	return hub.Notify(memoryChangedEventName, p)
}

// finishLocked closes the current idle waiter only after both the pending timer and the in-flight
// send are done. A notify that arrived during the send leaves pendingSet true and keeps it open.
func (n *memoryChangedNotifier) finishLocked() {
	if n.inflight == 0 && !n.pendingSet {
		n.redeliver = false
		n.pendingSince = time.Time{}
		if n.idleCh != nil {
			close(n.idleCh)
			n.idleCh = nil
		}
	}
}

// waitIdle waits until no event is pending or being delivered. It is primarily a deterministic
// test seam; ctx bounds the wait.
func (n *memoryChangedNotifier) waitIdle(ctx context.Context) bool {
	if n == nil {
		return true
	}
	for {
		n.mu.Lock()
		if n.inflight == 0 && !n.pendingSet {
			n.mu.Unlock()
			return true
		}
		ch := n.idleCh
		n.mu.Unlock()
		if ch == nil {
			continue
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		}
	}
}

// flush sends the latest pending event immediately, bypassing the remaining debounce, and then
// waits for quiescence. If a send is in flight it waits for that exact delivery to finish before
// retrying, so concurrent callers cannot sleep until the debounce timer or time out spuriously.
func (n *memoryChangedNotifier) flush(ctx context.Context) bool {
	if n == nil {
		return true
	}
	for {
		n.mu.Lock()
		if n.inflight > 0 {
			done := n.inflightDone
			n.mu.Unlock()
			if done == nil {
				continue
			}
			select {
			case <-done:
			case <-ctx.Done():
				return false
			}
			continue
		}
		if n.closed {
			n.mu.Unlock()
			return true
		}
		if n.pendingSet {
			d := n.beginDeliveryLocked()
			n.mu.Unlock()

			n.deliver(d.sender, d.hub, d.params)

			n.mu.Lock()
			n.endDeliveryLocked(d)
			n.finishLocked()
			n.mu.Unlock()
			continue
		}
		n.mu.Unlock()
		return n.waitIdle(ctx)
	}
}

// close drops a pending coalesced event and prevents later sends. It briefly waits for an
// in-flight write so shutdown and race-enabled tests do not leave a callback using app state.
func (n *memoryChangedNotifier) close() {
	if n == nil {
		return
	}
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return
	}
	n.closed = true
	n.timerSeq++
	if n.timer != nil {
		n.timer.Stop()
		n.timer = nil
	}
	n.pendingSet = false
	n.redeliver = false
	ch := n.idleCh
	idle := n.inflight == 0
	if idle && ch != nil {
		close(ch)
		n.idleCh = nil
	}
	n.mu.Unlock()

	if idle || ch == nil {
		return
	}
	timer := time.NewTimer(memoryChangedCloseWait)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	}
}

// notifyMemoryChanged is the app-level single entry point. Call it only after the durable write
// and local cache invalidation are complete; invalidateMemoryCaches does both in that order.
func (a *app) notifyMemoryChanged(reason string) {
	if a == nil {
		return
	}
	a.memoryNotify.notify(a.hub, reason)
}
