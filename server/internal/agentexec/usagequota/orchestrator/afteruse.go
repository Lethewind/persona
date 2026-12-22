package orchestrator

import (
	"sync"
	"time"
)

// After-use reads of a managed Antigravity profile's quota. The agy runtime reads its own account's quota when a turn
// ends, but skips profile channels, so a profile account that has just worked keeps the reading of the last polling
// round while the manager ranks a cross-account pool by it. The node therefore reads that one account again shortly
// after it was used.
//
// AfterUseQueue owns the deterministic queue part of that state machine: a profile use queues its launcher once,
// uses close together share one read, the entry falls due AfterUseDelay later, and the runner wakes on a coalesced
// signal. The per-launcher probe scheduling map is shared with the regular polling round and stays with the node
// root; the due predicate is the pure AfterUseDue function. The node root binds the live probe, clock and
// persistence around these decisions.
//
// All fields are unexported and every mutation goes through methods so the application exported-record ratchet
// stays at zero. The zero value is ready and uses the historical timings.
type AfterUseQueue struct {
	mu sync.Mutex
	// delay is how long after a use its read runs; zero falls back to AgyAfterUseDelay.
	delay time.Duration

	queued map[string]time.Time // profile launchers queued for an after-use read, by when it falls due
	wake   chan struct{}        // tells the runner the queue changed
	off    bool
}

// NewAfterUseQueue builds the queue with the historical node timings.
func NewAfterUseQueue() *AfterUseQueue {
	return &AfterUseQueue{delay: AgyAfterUseDelay}
}

// AgyAfterUseGap is the least time between two reads of one account when the
// second is an after-use read.
const AgyAfterUseGap = 2 * time.Minute

// AgyAfterUseDelay is how long after a use its read runs: the quota service has
// caught up by then, and uses close together share the read.
const AgyAfterUseDelay = time.Minute

// AgyMinInterval is the minimum interval between probes for one launcher.
const AgyMinInterval = 5 * time.Minute

// AgyErrorBackoff is the backoff after a failed probe.
const AgyErrorBackoff = 30 * time.Minute

// SetOff records whether usage windows are disabled.
func (q *AfterUseQueue) SetOff(off bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.off = off
}

// Off reports whether usage windows are disabled.
func (q *AfterUseQueue) Off() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.off
}

// Reset drops every queued launcher (disable).
func (q *AfterUseQueue) Reset() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.queued = nil
}

// Wake returns the change signal channel, creating it on first use. Sends are
// non-blocking coalescing signals.
func (q *AfterUseQueue) Wake() <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.wake == nil {
		q.wake = make(chan struct{}, 1)
	}
	return q.wake
}

// signalWake notifies a waiting runner without blocking. Callers hold q.mu.
func (q *AfterUseQueue) signalWake() {
	if q.wake == nil {
		q.wake = make(chan struct{}, 1)
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// QueueUse queues an after-use read of launcher when windows are on and the
// launcher is not already queued. The due time is now + the delay. It reports
// whether a new entry was queued.
func (q *AfterUseQueue) QueueUse(launcher string, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.off {
		return false
	}
	if _, ok := q.queued[launcher]; ok {
		return false
	}
	delay := q.delay
	if delay == 0 {
		delay = AgyAfterUseDelay
	}
	if q.queued == nil {
		q.queued = map[string]time.Time{}
	}
	q.queued[launcher] = now.Add(delay)
	q.signalWake()
	return true
}

// QueuedCount returns how many launchers are queued.
func (q *AfterUseQueue) QueuedCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.queued)
}

// QueuedDueAt reports the due time of one queued launcher.
func (q *AfterUseQueue) QueuedDueAt(launcher string) (time.Time, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	due, ok := q.queued[launcher]
	return due, ok
}

// QueuedLaunchers returns the queued launcher names.
func (q *AfterUseQueue) QueuedLaunchers() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]string, 0, len(q.queued))
	for name := range q.queued {
		out = append(out, name)
	}
	return out
}

// TakeDue removes and returns the queued launcher whose read is due at now;
// otherwise it returns the wait until the next due entry and ok=true when
// something is queued but not yet due. It returns ok=false only when the queue
// is empty.
func (q *AfterUseQueue) TakeDue(now time.Time) (launcher string, wait time.Duration, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var first time.Time
	for name, due := range q.queued {
		if launcher == "" || due.Before(first) || due.Equal(first) && name < launcher {
			launcher, first = name, due
		}
	}
	if launcher == "" {
		return "", 0, false
	}
	if wait = first.Sub(now); wait > 0 {
		return "", wait, true
	}
	delete(q.queued, launcher)
	return launcher, 0, true
}

// AfterUseDue reports whether an after-use read may run at now given the
// account's last probe scheduling state: never during its error backoff, and
// never sooner than AgyAfterUseGap after its last successful read (which set
// next to that read's start plus AgyMinInterval). A zero next means never read.
//
// The arithmetic is time-instant based: a successful probe schedules next at
// started + minInterval, and the after-use gate opens at next + gap -
// minInterval, i.e. started + gap. A failed probe schedules next at started +
// errorBackoff and the gate opens at that instant.
func AfterUseDue(next time.Time, failed bool, now time.Time) bool {
	if next.IsZero() {
		return true
	}
	if failed {
		return !now.Before(next)
	}
	return !now.Before(next.Add(AgyAfterUseGap - AgyMinInterval))
}
